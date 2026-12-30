package parser

import (
	"strings"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/token"
)

// ParseForCheck is [ParseAt] with the declaration checks SQLite makes while
// reading the grammar. It also gives the first such message on an empty
// database, if it wins over a grammar error. Keep the tree for a complete
// statement because IF NOT EXISTS can suppress a column error at execution.
func ParseForCheck(src string, at, end int) (*ast.Statement, int, string, error) {
	p := newParser(src, at, end)
	p.actions = &actions{}
	tree, tail, err := p.run()
	a := p.actions
	// An illegal token never reaches the grammar. Otherwise the syntax error
	// on the token that triggered an action replaces the action's message.
	if p.err != nil && p.errAt <= a.trigger || p.pending != nil && p.pending.trigger < a.trigger {
		return tree, tail, "", err
	}
	return tree, tail, a.message, err
}

// actions records the first failure at a reduction, even if a later error
// prevents the parser from returning a tree at all.
type actions struct {
	// stopped means a different action failed first. A later declaration
	// error is then unreachable, even for an otherwise unsupported statement.
	stopped                        bool
	strict, without, autoincrement bool
	message                        string
	trigger                        int
	table                          string
	columns                        map[string]bool
	primary                        bool
}

func (p *parser) action(message string) {
	if !p.actions.stopped && p.actions.message == "" {
		p.actions.message = message
		p.actions.trigger = p.i
	}
}

// identifier gives a name as sqlite3NameFromToken reads it, including forms
// that the grammar accepts and the statement pass may refuse.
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
			p.action("unknown database " + schema.Text)
		}
	}
}

// startTable runs on the token after create_table or create_vtab, and on
// the final semicolon for a view. A TEMP name can be qualified by temp.
func (p *parser) startTable(q ast.QualifiedName, temp bool) {
	p.database(q.Schema)
	if temp && q.Schema.Present() && foldName(identifier(q.Schema)) != "temp" {
		p.action("temporary table name must be unqualified")
	}
	name := identifier(q.Name)
	if strings.HasPrefix(foldName(name), "sqlite_") {
		p.action("object name reserved for internal use: " + name)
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
	if a.columns[key] {
		p.action("duplicate column name: " + name)
	}
	a.columns[key] = true
}

func (p *parser) primaryKey() {
	if p.actions.primary {
		p.action(`table "` + p.actions.table + `" has more than one primary key`)
	}
	p.actions.primary = true
}

// endCommand runs the checks that wait for the statement's end.
func (p *parser) endCommand(cmd ast.Cmd) {
	switch c := cmd.(type) {
	case *ast.CreateView:
		if !stopsBeforeName(c, true) {
			p.startTable(c.Name, c.Temp.Present())
		}
	case *ast.CreateTable:
		a := p.actions
		// On the last option, sqlite3EndTable can replace the option
		// error on the very same semicolon.
		if a.trigger == p.i && (a.strict && invalidStrictType(c) || a.without && (!a.primary || a.autoincrement)) {
			a.message = ""
		}
	case *ast.CreateIndex:
		for _, term := range c.Columns {
			if term.Nulls.Present() {
				return
			}
		}
		if p.pending == nil {
			p.database(c.Name.Schema)
		}
	case *ast.Pragma:
		p.database(c.Name.Schema)
	case *ast.Analyze:
		p.database(c.Name.Schema)
	case *ast.Reindex:
		p.database(c.Name.Schema)
	case *ast.Vacuum:
		if p.pending == nil && !stopsBeforeName(c.File, false) {
			p.database(c.Schema)
		}
	}
}

// checkOption compares the spelling itself, with quotes still in place.
func (p *parser) checkOption(o *ast.TableOption) {
	want := "strict"
	if o.Without.Kind == token.Without {
		want = "rowid"
	}
	if foldName(o.Name.Text) != want {
		p.action("unknown table option: " + o.Name.Text)
	} else if o.Without.Present() {
		p.actions.without = true
	} else {
		p.actions.strict = true
	}
}

// invalidStrictType reports whether STRICT will fail at the end of the table.
func invalidStrictType(t *ast.CreateTable) bool {
	for _, c := range t.Columns {
		if c.Type == nil || c.Type.LParen.Present() {
			return true
		}
		names := c.Type.Names
		// GENERATED ALWAYS is part of the type in the grammar. SQLite
		// removes it when AS supplies a generated expression.
		for _, cc := range c.Constraints {
			if g, ok := cc.(*ast.GeneratedConstraint); ok && !g.Generated.Present() {
				if len(names) >= 2 && names[len(names)-2].Kind == token.Generated && names[len(names)-1].Kind == token.Always {
					names = names[:len(names)-2]
				}
			}
		}
		if len(names) != 1 {
			return true
		}
		switch foldName(identifier(names[0])) {
		case "int", "integer", "text", "real", "blob", "any":
		default:
			return true
		}
	}
	return false
}

// columnAction follows the constraints in declaration order. An earlier
// error that needs a different check must not become a duplicate name.
func (p *parser) columnAction(c *ast.ColumnDef, cc ast.ColumnConstraint) {
	a := p.actions
	switch x := cc.(type) {
	case *ast.PrimaryKeyConstraint:
		p.primaryKey()
		if x.Autoincrement.Present() {
			a.autoincrement = true
			if c.Type == nil || len(c.Type.Names) != 1 || c.Type.LParen.Present() || foldName(identifier(c.Type.Names[0])) != "integer" || x.Order.Kind == token.Desc {
				a.stopped = true
			}
		}
	case *ast.CollateConstraint:
		switch foldName(identifier(x.Name)) {
		case "binary", "nocase", "rtrim":
		default:
			a.stopped = true
		}
	case *ast.ReferencesConstraint:
		if cols := x.References.Columns; cols != nil && len(cols.Columns) != 1 {
			a.stopped = true
		}
	case *ast.DefaultConstraint:
		if x.LParen.Present() {
			ast.Walk(x.X, func(n ast.Node) bool {
				switch v := n.(type) {
				case *ast.ColumnRef:
					s := foldName(v.Column.Text)
					if v.Table.Present() || s != "true" && s != "false" {
						a.stopped = true
					}
				case *ast.Variable, *ast.Select:
					a.stopped = true
				}
				return !a.stopped
			})
		}
	}
}

func (p *parser) tableAction(tc ast.TableConstraint) {
	a := p.actions
	var terms []*ast.OrderingTerm
	switch c := tc.(type) {
	case *ast.TablePrimaryKey:
		p.primaryKey()
		terms = c.Columns
	case *ast.TableUnique:
		terms = c.Columns
	case *ast.TableForeignKey:
		if cols := c.References.Columns; cols != nil && len(cols.Columns) != len(c.Columns.Columns) {
			a.stopped = true
		}
		for _, column := range c.Columns.Columns {
			if !a.columns[foldName(identifier(column.Name))] {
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
		if term.Nulls.Present() || !name.Present() || !a.columns[foldName(identifier(name))] {
			a.stopped = true
		}
	}
}

// stopsBeforeName checks reductions inside a view, a trigger's WHEN, or
// VACUUM INTO that can stop SQLite before it checks the database name.
func stopsBeforeName(root ast.Node, view bool) bool {
	stopped := false
	ast.Walk(root, func(n ast.Node) bool {
		if stopped {
			return false
		}
		switch x := n.(type) {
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
			stopped = view && !(len(s) > 1 && s[0] == '#' && s[1] >= '0' && s[1] <= '9')
		case *ast.FuncCall:
			// SQLite drops ORDER BY for a function with no arguments.
			stopped = len(x.Args) > 1000 || x.Over != nil && (x.OrderBy != nil && len(x.Args) > 0 || x.Distinct.Kind == token.Distinct)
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
