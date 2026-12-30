package parser

import (
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/token"
)

// ParseForCheck is [ParseAt] with the declaration checks SQLite makes while
// reading the grammar. It also gives the first such error on an empty
// database, if it wins over a grammar error. Keep the tree for a complete
// statement because IF NOT EXISTS can suppress a column error at execution.
func ParseForCheck(src string, at, end int) (*ast.Statement, int, *Error, error) {
	p := newParser(src, at, end)
	p.actions = &actions{}
	tree, tail, err := p.run()
	a := p.actions
	// An illegal token never reaches the grammar. Otherwise the syntax error
	// on the token that triggered an action replaces the action's message.
	if p.err != nil && p.errAt <= a.trigger || p.pending != nil && p.pending.trigger < a.trigger {
		return tree, tail, nil, err
	}
	return tree, tail, a.err, err
}

// actions records the first failure at a reduction, even if a later error
// prevents the parser from returning a tree at all.
type actions struct {
	// stopped means a different action failed first. A later declaration
	// error is then unreachable.
	stopped                        bool
	strict, without, autoincrement bool
	err                            *Error
	trigger                        int
	table                          string
	columns                        map[string]*declaredColumn
	current                        *declaredColumn
	generated                      int
	badType                        bool
	checks                         []ast.Expr
	primary                        bool
}

type declaredColumn struct {
	integer, primary, generated, hasDefault bool
	resolution                              token.Kind
}

func (p *parser) action(message string, offset int) {
	if !p.actions.stopped && p.actions.err == nil {
		p.actions.err = &Error{Message: message, Offset: offset}
		p.actions.trigger = p.i
	}
}

// identifier gives a name as sqlite3NameFromToken reads it.
func identifier(t ast.Token) string {
	s := t.Text
	if len(s) < 2 {
		return s
	}
	switch s[0] {
	case '[':
		return s[1 : len(s)-1]
	case '"', '\'', '`':
		return strings.ReplaceAll(s[1:len(s)-1], s[:1]+s[:1], s[:1])
	}
	return s
}

// foldName changes only ASCII letters, like SQLite's identifier comparison.
func foldName(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}

func (p *parser) database(schema ast.Token) {
	if schema.Present() {
		switch foldName(identifier(schema)) {
		case "main", "temp":
		default:
			p.action("unknown database "+schema.Text, schema.Offset)
		}
	}
}

// startTable runs on the token after create_table or create_vtab, and on
// the final semicolon for a view. A TEMP name can be qualified by temp.
func (p *parser) startTable(q ast.QualifiedName, temp bool) {
	p.database(q.Schema)
	if temp && q.Schema.Present() && foldName(identifier(q.Schema)) != "temp" {
		p.action("temporary table name must be unqualified", -1)
	}
	name := identifier(q.Name)
	if strings.HasPrefix(foldName(name), "sqlite_") {
		p.action("object name reserved for internal use: "+name, -1)
	}
}

// column runs after the complete type, before the first column constraint.
func (p *parser) column(c *ast.ColumnDef) {
	a := p.actions
	name := identifier(c.Name)
	key := foldName(name)
	if len(a.columns) >= 2000 {
		a.stopped = true
		return
	}
	if a.columns[key] != nil {
		p.action("duplicate column name: "+name, -1)
	}
	typ := columnTypeName(c)
	switch typ {
	case "int", "integer", "text", "real", "blob", "any":
	default:
		a.badType = true
	}
	a.current = &declaredColumn{integer: typ == "integer"}
	a.columns[key] = a.current
}

func (p *parser) primaryKey() {
	if p.actions.primary {
		p.action(`table "`+p.actions.table+`" has more than one primary key`, -1)
	}
	p.actions.primary = true
}

// endCommand runs the checks that wait for the statement's end.
func (p *parser) endCommand(cmd ast.Cmd) {
	switch c := cmd.(type) {
	case *ast.CreateView:
		if !earlierAction(c, true, p.lastEnd) {
			p.startTable(c.Name, c.Temp.Present())
		}
	case *ast.CreateTable:
		a := p.actions
		// On the last option, sqlite3EndTable can replace the option
		// error on the very same semicolon.
		if a.trigger == p.i && a.endTableError(c) {
			a.err = nil
		}
	case *ast.CreateIndex:
		for _, term := range c.Columns {
			if term.Nulls.Present() {
				return
			}
		}
		if p.pending == nil && !earlierAction(c, false, 0) {
			p.database(c.Name.Schema)
		}
	case *ast.Pragma:
		p.database(c.Name.Schema)
	case *ast.Analyze:
		p.database(c.Name.Schema)
	case *ast.Reindex:
		p.database(c.Name.Schema)
	case *ast.Vacuum:
		if p.pending == nil && !earlierAction(c.File, false, 0) {
			p.database(c.Schema)
		}
	}
}

// endTableError checks for a replacement message on the last option.
// With an error already pending, CHECK name resolution sees the root
// expression but stops before descending into its operands.
func (a *actions) endTableError(c *ast.CreateTable) bool {
	if a.strict && a.badType || a.without && (!a.primary || a.autoincrement) || a.generated > 0 && a.generated == len(c.Columns) {
		return true
	}
	for _, x := range a.checks {
		if ref, ok := x.(*ast.ColumnRef); ok {
			name := foldName(identifier(ref.Column))
			if a.columns[name] == nil && name != "true" && name != "false" && (a.without || name != "rowid" && name != "oid" && name != "_rowid_") {
				return true
			}
		}
	}
	return false
}

// checkOption compares the spelling itself, with quotes still in place.
func (p *parser) checkOption(o *ast.TableOption) {
	want := "strict"
	if o.Without.Kind == token.Without {
		want = "rowid"
	}
	if foldName(o.Name.Text) != want {
		p.action("unknown table option: "+o.Name.Text, -1)
	} else if o.Without.Present() {
		p.actions.without = true
	} else {
		p.actions.strict = true
	}
}

// columnTypeName gives the single word SQLite compares with its standard
// type names. It strips a trailing GENERATED ALWAYS even without an AS.
func columnTypeName(c *ast.ColumnDef) string {
	if c.Type == nil || c.Type.LParen.Present() {
		return ""
	}
	names := c.Type.Names
	if n := len(names); n >= 2 && names[n-2].Kind == token.Generated && names[n-1].Kind == token.Always {
		names = names[:n-2]
	}
	if len(names) != 1 {
		return ""
	}
	return foldName(identifier(names[0]))
}

// columnAction follows the constraints in declaration order. An earlier
// error that needs a different check must not become a duplicate name.
func (p *parser) columnAction(cc ast.ColumnConstraint) {
	a := p.actions
	col := a.current
	if earlierAction(cc, false, 0) {
		a.stopped = true
	}
	switch x := cc.(type) {
	case *ast.CheckConstraint:
		a.checks = append(a.checks, x.X)
	case *ast.UniqueConstraint:
		if x.Conflict != nil {
			resolution := x.Conflict.Resolution.Kind
			if col.resolution != 0 && col.resolution != resolution {
				a.stopped = true
			}
			col.resolution = resolution
		}
	case *ast.PrimaryKeyConstraint:
		p.primaryKey()
		col.primary = true
		if col.generated {
			a.stopped = true
		}
		if x.Autoincrement.Present() {
			a.autoincrement = true
			if !col.integer || x.Order.Kind == token.Desc {
				a.stopped = true
			}
		}
	case *ast.CollateConstraint:
		if !knownCollation(x.Name) {
			a.stopped = true
		}
	case *ast.ReferencesConstraint:
		if cols := x.References.Columns; cols != nil && len(cols.Columns) != 1 {
			a.stopped = true
		}
	case *ast.GeneratedConstraint:
		storage := foldName(x.Storage.Text)
		if col.hasDefault || col.generated || col.primary || storage != "" && storage != "virtual" && storage != "stored" {
			a.stopped = true
		}
		col.generated = true
		a.generated++
	case *ast.DefaultConstraint:
		col.hasDefault = true
		if col.generated {
			a.stopped = true
		}
		if x.LParen.Present() {
			ast.Walk(x.X, func(n ast.Node) bool {
				switch v := n.(type) {
				case *ast.ColumnRef:
					s := foldName(v.Column.Text)
					if v.Table.Present() || s != "true" && s != "false" {
						a.stopped = true
					}
				case *ast.FuncCall:
					a.stopped = v.Over != nil || v.Filter != nil
				case *ast.InList:
					// SQLite replaces IN () with a constant before
					// checking whether the expression is constant.
					return len(v.List) != 0
				case *ast.Binary:
					if v.Op.Kind == token.And && (literalZero(v.X) || literalZero(v.Y)) {
						return false
					}
				case *ast.Variable, *ast.Select, *ast.InTable, *ast.Raise:
					a.stopped = true
				}
				return !a.stopped
			})
		}
	}
}

func literalZero(x ast.Expr) bool {
	n, ok := x.(*ast.Literal)
	return ok && n.Value.Text == "0"
}

func knownCollation(t ast.Token) bool {
	switch foldName(identifier(t)) {
	case "binary", "nocase", "rtrim":
		return true
	}
	return false
}

func (p *parser) tableAction(tc ast.TableConstraint) {
	a := p.actions
	var terms []*ast.OrderingTerm
	var primary, auto bool
	if earlierAction(tc, false, 0) {
		a.stopped = true
	}
	switch c := tc.(type) {
	case *ast.CheckConstraint:
		a.checks = append(a.checks, c.X)
	case *ast.TablePrimaryKey:
		p.primaryKey()
		primary, auto = true, c.Autoincrement.Present()
		a.autoincrement = a.autoincrement || auto
		terms = c.Columns
	case *ast.TableUnique:
		terms = c.Columns
	case *ast.TableForeignKey:
		if cols := c.References.Columns; cols != nil && len(cols.Columns) != len(c.Columns.Columns) {
			a.stopped = true
		}
		for _, column := range c.Columns.Columns {
			if a.columns[foldName(identifier(column.Name))] == nil {
				a.stopped = true
			}
		}
	}
	for _, term := range terms {
		x := term.X
		for {
			switch v := x.(type) {
			case *ast.Paren:
				x = v.X
				continue
			case *ast.Collate:
				if !knownCollation(v.Name) {
					a.stopped = true
				}
				x = v.X
				continue
			}
			break
		}
		var name ast.Token
		switch v := x.(type) {
		case *ast.ColumnRef:
			if !v.Table.Present() {
				name = v.Column
			}
		case *ast.Literal:
			if v.Value.Kind == token.String {
				name = v.Value
			}
		}
		col := a.columns[foldName(identifier(name))]
		if term.Nulls.Present() || !name.Present() || col == nil || primary && col.generated || auto && (len(terms) != 1 || !col.integer) {
			a.stopped = true
		}
	}
}

// earlierAction checks reductions inside a declaration. A view or trigger
// can replace an error raised on the very token that triggers its name
// lookup. In that case last is the end of the token before the lookup.
func earlierAction(root ast.Node, view bool, last int) bool {
	stopped := false
	ast.Walk(root, func(n ast.Node) bool {
		if stopped {
			return false
		}
		switch x := n.(type) {
		case *ast.Select:
			previous := x.First
			for _, compound := range x.Compounds {
				if sel, ok := previous.(*ast.SimpleSelect); ok && (sel.OrderBy != nil || sel.Limit != nil) {
					stopped = x.Bounds().End != last
					break
				}
				previous = compound.Core
			}
		case *ast.JoinOp:
			var inner, outer, side bool
			for _, word := range x.Words {
				switch foldName(word.Text) {
				case "left", "right", "full":
					outer, side = true, true
				case "outer":
					outer = true
				case "inner", "cross":
					inner = true
				case "natural":
				default:
					stopped = true
					return false
				}
			}
			stopped = outer && (inner || !side)
		case *ast.ColumnName:
			stopped = x.Collate.Present() || x.Order.Present()
		case *ast.With:
			seen := map[string]bool{}
			for _, c := range x.CTEs {
				name := foldName(identifier(c.Name))
				if seen[name] {
					stopped = true
					break
				}
				seen[name] = true
			}
		case *ast.Variable:
			// A #N is a syntax error, never a numbered parameter.
			s := x.Name.Text
			numbered := len(s) > 1 && s[0] == '#' && s[1] >= '0' && s[1] <= '9'
			stopped = view && !numbered
			if len(s) > 1 && s[0] == '?' {
				if i, err := strconv.Atoi(s[1:]); err != nil || i < 1 || i > 32766 {
					stopped = x.Bounds().End != last
				}
			}
		case *ast.FuncCall:
			// SQLite drops ORDER BY for a function with no arguments.
			stopped = x.Bounds().End != last && (len(x.Args) > 1000 || x.Over != nil && (x.OrderBy != nil && len(x.Args) > 0 || x.Distinct.Kind == token.Distinct))
		case *ast.Frame:
			end := token.Current
			if x.End != nil && x.End.Direction.Present() {
				end = x.End.Direction.Kind
			}
			stopped = x.Start.Direction.Kind == token.Following && end != token.Following || x.Start.Current.Present() && end == token.Preceding
		}
		return !stopped
	})
	return stopped
}
