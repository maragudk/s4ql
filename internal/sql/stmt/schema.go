package stmt

import (
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/token"
)

// schemaTable is the name of the table of the tables and the indexes, which a FROM can read, under this
// name alone.
const schemaTable = "sqlite_master"

// noTemporary is what the refusal of a read of the schema of the temporary tables says.
const noTemporary = "no table is temporary, and every table and index is in sqlite_master, so read that alone"

// schemaPragma says what to write in place of the PRAGMA name about the table or the index of the argument,
// which is as SQL writes it, and "" without one; or is "" for a PRAGMA that does not read the schema. SQLite
// finds the object of a PRAGMA in any case of its letters, so what to write folds them. The schema is the one that
// the PRAGMA names, folded, or "": there is none but main and temp.
func schemaPragma(name, schema, argument string) string {
	is := func(column string) string {
		if argument == "" {
			return "lower(" + column + ") = lower(?)"
		}
		return "lower(" + column + ") = lower(" + argument + ")"
	}
	const noKey = ", which leaves out the index of a primary key"
	var what string
	switch name {
	case "table_list":
		what = "write SELECT name FROM sqlite_master WHERE type = 'table', which leaves out the tables of SQLite itself"
		if argument != "" {
			what = "write SELECT name FROM sqlite_master WHERE type = 'table' AND " + is("name")
		}
	case "table_info", "table_xinfo":
		what = "the columns of a table cannot be read; for whether the table exists, write SELECT count(*) FROM sqlite_master WHERE type = 'table' AND " + is("name")
	case "index_list":
		what = "write SELECT name FROM sqlite_master WHERE type = 'index' AND " + is("tbl_name") + noKey + "; whether an index is unique cannot be read"
	case "index_info", "index_xinfo":
		what = "the columns of an index cannot be read; for whether the index exists, write SELECT count(*) FROM sqlite_master WHERE type = 'index' AND " + is("name") + noKey
	case "foreign_key_list":
		what = "the foreign keys of a table cannot be read"
	default:
		return ""
	}
	switch schema {
	case "", "main":
		return what
	case "temp":
		return noTemporary
	}
	return ""
}

// schemaOf the name q: the name of the schema before it, folded, or "" without one.
func schemaOf(q ast.QualifiedName) string {
	if !q.Schema.Present() {
		return ""
	}
	return asciiLower(dequote(q.Schema))
}

// asText is the value s as a string of SQL.
func asText(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// readName is [recognizer.tableName] of a table that a FROM reads, which can be [schemaTable] too, and which
// refuses the other ways of SQLite to read the schema with what to write instead.
func (r *recognizer) readName(q ast.QualifiedName) Name {
	name := asciiLower(dequote(q.Name))
	if r.isNext(q.Schema) {
		if name == schemaTable || name == "sqlite_schema" {
			if s := asciiLower(dequote(q.Schema)); s == "temp" {
				r.reject("schema name before " + name + "; " + noTemporary)
			}
			r.reject("schema name before " + name + "; write sqlite_master alone" + r.unhidden())
		}
		r.unexpected()
	}
	if !r.isNext(q.Name) {
		r.unexpected()
	}
	switch name {
	case schemaTable:
		return r.name(q.Name)
	case "sqlite_schema":
		r.reject("sqlite_schema; write sqlite_master, which is the same table" + r.unhidden())
	case "sqlite_temp_master", "sqlite_temp_schema":
		r.reject(name + "; " + noTemporary)
	case "sqlite_sequence":
		r.reject("sqlite_sequence; no table has AUTOINCREMENT, so there is no such table, and sqlite_master lists the tables that there are")
	}
	if pragma, ok := strings.CutPrefix(name, "pragma_"); ok {
		if what := schemaPragma(pragma, "", ""); what != "" {
			r.reject(name + "; " + what)
		}
	}
	return r.tableName(q)
}

// schemaFunction refuses the table-valued function f of a PRAGMA that reads the schema with what to write
// instead, and returns for any other.
func (r *recognizer) schemaFunction(f *ast.TableFunction) {
	name := asciiLower(dequote(f.Name.Name))
	pragma, ok := strings.CutPrefix(name, "pragma_")
	if !ok || r.at() != f.Bounds().Start {
		return
	}
	schema := schemaOf(f.Name)
	if len(f.Args) > 1 {
		x, ok := f.Args[1].(*ast.Literal)
		if !ok || x.Value.Kind != token.String {
			return
		}
		schema = asciiLower(unquote(x.Value))
	}
	var argument string
	if len(f.Args) > 0 {
		argument = "?"
		switch x := f.Args[0].(type) {
		case *ast.Literal:
			if x.Value.Kind == token.String {
				argument = asText(unquote(x.Value))
			}
		case *ast.ColumnRef:
			if !x.Table.Present() || x.Schema.Present() {
				break
			}
			// The function reads the schema once for each row beside it, as a join does.
			argument = x.Table.Text + "." + x.Column.Text
			if pragma == "index_list" && (schema == "" || schema == "main") {
				r.reject(name + "; join sqlite_master i ON i.type = 'index' AND lower(i.tbl_name) = lower(" + argument + ") in its place, which leaves out the index of a primary key; whether an index is unique cannot be read")
			}
		}
	}
	if what := schemaPragma(pragma, schema, argument); what != "" {
		r.reject(name + "; " + what)
	}
}

// unhidden says to rename the common table expression that hides [schemaTable] from a FROM of the select
// that the recognizer reads, or is "" without one.
func (r *recognizer) unhidden() string {
	if c, _ := r.scope.find(ast.QualifiedName{Name: ast.Token{Text: schemaTable}}); c == nil {
		return ""
	}
	return ", and give the common table expression of that name another"
}

// pragma refuses the PRAGMA p.
func (r *recognizer) pragma(p *ast.Pragma) {
	if !r.isNext(p.Pragma) {
		return
	}
	name := asciiLower(dequote(p.Name.Name))
	var argument string
	if p.Value != nil && !p.Value.Sign.Present() {
		argument = asText(unquote(p.Value.Value))
	}
	if what := schemaPragma(name, schemaOf(p.Name), argument); what != "" {
		r.reject("PRAGMA " + name + "; " + what)
	}
}

// schemaNames are the names that the FROM of a select gives its tables, as far as they tell which columns
// are of a [schemaTable].
type schemaNames struct {
	// names of its schemaTables, folded, and texts of them as the statement writes them.
	names, texts []string
	// plain reports whether one of them has no alias, so that SQLite takes sqlite_schema before a column
	// for its name too, and aliased, whether another table has that name.
	plain, aliased bool
}

// schemaNames of the FROM of the select core.
func (r *recognizer) schemaNames(core *ast.SimpleSelect) schemaNames {
	var in schemaNames
	if core.From == nil {
		return in
	}
	for _, item := range core.From.Items {
		in.aliased = in.aliased || item.Alias.Present() && nameKey(item.Alias) == "sqlite_schema"
		source, ok := item.Source.(*ast.TableSource)
		if !ok || asciiLower(dequote(source.Name.Name)) != schemaTable {
			continue
		}
		if c, _ := r.scope.find(source.Name); c != nil || source.Name.Schema.Present() {
			continue
		}
		if item.Alias.Present() {
			in.names, in.texts = append(in.names, nameKey(item.Alias)), append(in.texts, item.Alias.Text)
		} else {
			in.names, in.texts, in.plain = append(in.names, schemaTable), append(in.texts, schemaTable), true
		}
	}
	return in
}

// within a subquery of the select core, in without the names that its FROM gives to tables of its own.
func (in schemaNames) within(core *ast.SimpleSelect) schemaNames {
	if core.From == nil {
		return in
	}
	in.names = slices.Clone(in.names)
	for _, item := range core.From.Items {
		name := item.Alias
		if source, ok := item.Source.(*ast.TableSource); ok && !name.Present() {
			name = source.Name.Name
		}
		if !name.Present() {
			continue
		}
		in.names = slices.DeleteFunc(in.names, func(n string) bool { return n == nameKey(name) })
		in.plain = in.plain && nameKey(name) != "sqlite_schema"
	}
	return in
}

// otherName says what to write for a column with sqlite_schema before it, where in is plain.
func (in schemaNames) otherName() string {
	if in.aliased {
		return "alias sqlite_schema beside sqlite_master, which has that name too; write another alias"
	}
	return "sqlite_schema before a column of sqlite_master; write sqlite_master"
}

// checkSchemaOrder refuses a column in the ORDER BY of the compound sel with sqlite_schema before it, where
// SQLite takes that for the name of the [schemaTable] of a select of it.
func (r *recognizer) checkSchemaOrder(sel *ast.Select, orderBy *ast.OrderBy) {
	var in schemaNames
	for i := range len(sel.Compounds) + 1 {
		if core, ok := coreAt(sel, i).(*ast.SimpleSelect); ok {
			of := r.schemaNames(core)
			in.plain, in.aliased = in.plain || of.plain, in.aliased || of.aliased
		}
	}
	if !in.plain {
		return
	}
	ast.Walk(orderBy, func(n ast.Node) bool {
		if n, ok := n.(*ast.ColumnRef); ok && n.Table.Present() && nameKey(n.Table) == "sqlite_schema" {
			r.rejectAt(in.otherName(), n.Table.Offset)
		}
		return true
	})
}

// checkSchemaColumns refuses the first of what the select core names of a [schemaTable] in its FROM and
// s4ql does not have: its columns sql and rootpage, a rowid, and each * that stands for them, but for the only
// column of an EXISTS that nothing counts. A name without a table before it counts, wherever in the select it is,
// as it can be of that table, unless it is an ORDER BY of a result column.
func (r *recognizer) checkSchemaColumns(core *ast.SimpleSelect, exists bool) {
	in := r.schemaNames(core)
	if len(in.names) == 0 {
		return
	}
	at, what := -1, ""
	refuse := func(offset int, message string) {
		if at < 0 || offset < at {
			at, what = offset, message
		}
	}
	if !exists || len(core.Columns) > 1 || len(core.From.Items) > 1 || core.OrderBy != nil || core.GroupBy != nil {
		for _, rc := range core.Columns {
			if !rc.Star.Present() || rc.Table.Present() && !slices.Contains(in.names, nameKey(rc.Table)) {
				continue
			}
			columns := "type, name, tbl_name"
			if rc.Table.Present() {
				columns = columnsOf(rc.Table.Text)
			} else if len(core.From.Items) > 1 {
				var all []string
				for _, text := range in.texts {
					all = append(all, columnsOf(text))
				}
				columns = strings.Join(all, ", ")
				if len(in.texts) < len(core.From.Items) {
					columns += ", and the columns of the other tables,"
				}
			}
			message := "* of sqlite_master; write " + columns + " in its place, since its columns sql and rootpage are not kept"
			if countsColumns(core) {
				message += ", and count the positions in ORDER BY and GROUP BY anew"
			}
			refuse(rc.Bounds().Start, message)
		}
	}
	r.schemaColumns(core, in, refuse)
	if at >= 0 {
		r.rejectAt(what, at)
	}
}

// countsColumns reports whether the ORDER BY or the GROUP BY of the select core has a position in its list.
func countsColumns(core *ast.SimpleSelect) bool {
	position := func(x ast.Expr) bool {
		l, ok := x.(*ast.Literal)
		return ok && l.Value.Kind == token.Integer
	}
	return core.OrderBy != nil && slices.ContainsFunc(core.OrderBy.Terms, func(t *ast.OrderingTerm) bool { return position(t.X) }) ||
		core.GroupBy != nil && slices.ContainsFunc(core.GroupBy.Exprs, position)
}

// schemaColumns gives refuse what the select core, and each subquery in its expressions, names of the tables
// in that s4ql does not have.
func (r *recognizer) schemaColumns(core *ast.SimpleSelect, in schemaNames, refuse func(offset int, message string)) {
	// SQLite takes a whole term of ORDER BY for the alias of a result column before it looks for a column.
	aliases := map[ast.Node]bool{}
	if core.OrderBy != nil {
		for _, term := range core.OrderBy.Terms {
			if x, ok := term.X.(*ast.ColumnRef); ok && !x.Table.Present() {
				aliases[x] = slices.ContainsFunc(core.Columns, func(rc *ast.ResultColumn) bool {
					return rc.Alias.Present() && nameKey(rc.Alias) == nameKey(x.Column)
				})
			}
		}
	}
	ast.Walk(core, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SubquerySource:
			// It sees no table beside it.
			return false
		case *ast.SimpleSelect:
			if n == core {
				return true
			}
			r.schemaColumns(n, in.within(n), refuse)
			return false
		case *ast.ColumnRef:
			if n.Schema.Present() || aliases[n] {
				return true
			}
			if in.plain && n.Table.Present() && nameKey(n.Table) == "sqlite_schema" {
				refuse(n.Table.Offset, in.otherName())
				return true
			}
			if n.Table.Present() && !slices.Contains(in.names, nameKey(n.Table)) {
				return true
			}
			var message string
			switch column := nameKey(n.Column); column {
			case "sql":
				message = "column sql of sqlite_master; the text of a statement is not kept, and type, name, and tbl_name are what can be read"
			case "rootpage":
				message = "column rootpage of sqlite_master; pages are not numbered, and type, name, and tbl_name are what can be read"
			case "rowid", "oid", "_rowid_":
				message = column + " of sqlite_master; its rows have no number, and name is their key"
			default:
				return true
			}
			if !n.Table.Present() {
				message += "; if it is a column of another table, write the name of that table before it"
			}
			refuse(n.Bounds().Start, message)
		}
		return true
	})
}

// columnsOf the [schemaTable] of the name table, which a statement writes in place of a *.
func columnsOf(table string) string {
	return fmt.Sprintf("%[1]v.type, %[1]v.name, %[1]v.tbl_name", table)
}
