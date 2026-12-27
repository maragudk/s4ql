package stmt

import (
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/token"
)

// schemaTable is the name of the table of the tables and the indexes, which a FROM can read, under this
// name alone.
const schemaTable = "sqlite_master"

// schemaPragma reports whether the PRAGMA of the name reads the schema that it names, folded, or "" for none. There
// is none but main and temp.
func schemaPragma(name, schema string) bool {
	switch name {
	case "table_list", "table_info", "table_xinfo", "index_list", "index_info", "index_xinfo", "foreign_key_list":
		return schema == "" || schema == "main" || schema == "temp"
	}
	return false
}

// schemaOf the name q: the name of the schema before it, folded, or "" without one.
func schemaOf(q ast.QualifiedName) string {
	if !q.Schema.Present() {
		return ""
	}
	return asciiLower(dequote(q.Schema))
}

// readName is [recognizer.tableName] of a table that a FROM reads, which can be [schemaTable] too, and which
// refuses the other ways of SQLite to read the schema.
func (r *recognizer) readName(q ast.QualifiedName) Name {
	name := asciiLower(dequote(q.Name))
	if r.isNext(q.Schema) {
		if name == schemaTable || name == "sqlite_schema" {
			r.reject("schema name before " + name)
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
		r.reject("sqlite_schema")
	case "sqlite_temp_master":
		r.reject("sqlite_temp_master")
	case "sqlite_temp_schema":
		r.reject("sqlite_temp_schema")
	case "sqlite_sequence":
		r.reject("sqlite_sequence")
	}
	if pragma, ok := strings.CutPrefix(name, "pragma_"); ok && schemaPragma(pragma, "") {
		r.reject("pragma_" + pragma)
	}
	return r.tableName(q)
}

// schemaFunction refuses the table-valued function f of a PRAGMA that reads the schema, and returns for any other.
func (r *recognizer) schemaFunction(f *ast.TableFunction) {
	if r.at() != f.Bounds().Start {
		return
	}
	name := asciiLower(dequote(f.Name.Name))
	pragma, ok := strings.CutPrefix(name, "pragma_")
	if !ok {
		return
	}
	// SQLite finds the function under every schema, and reads the one of its second argument.
	var schema string
	if len(f.Args) > 1 {
		x, ok := f.Args[1].(*ast.Literal)
		if !ok || x.Value.Kind != token.String {
			return
		}
		schema = asciiLower(unquote(x.Value))
	}
	if schemaPragma(pragma, schema) {
		r.reject(name)
	}
}

// fromName is the name before the columns of the item of a FROM, folded, or "" without one.
func fromName(item *ast.FromItem) string {
	if item.Alias.Present() {
		return nameKey(item.Alias)
	}
	if source, ok := item.Source.(*ast.TableSource); ok {
		return nameKey(source.Name.Name)
	}
	return ""
}

// pragma refuses the PRAGMA p.
func (r *recognizer) pragma(p *ast.Pragma) {
	if !r.isNext(p.Pragma) {
		return
	}
	name := asciiLower(dequote(p.Name.Name))
	if schemaPragma(name, schemaOf(p.Name)) {
		r.reject("PRAGMA " + name)
	}
}

// SQLite's sqlite_master has two columns and a name that this one lacks. So a name of these can be of another table
// here where it is ambiguous there, or of a table that SQLite finds later. The pass refuses each of them that a select
// can take for one of sqlite_master, also where it is not.

// schemaNames are the names that the FROM of a select gives to each [schemaTable] in it.
type schemaNames struct {
	// names, folded.
	names []string
	// plain reports whether one has no alias, so that SQLite takes sqlite_schema before a column for its name too.
	plain bool
}

// schemaNames of the FROM of the select core.
func (r *recognizer) schemaNames(core *ast.SimpleSelect) schemaNames {
	var in schemaNames
	if core.From == nil {
		return in
	}
	for _, item := range core.From.Items {
		if r.readsSchema(item) {
			in.names, in.plain = append(in.names, fromName(item)), in.plain || !item.Alias.Present()
		}
	}
	return in
}

// readsSchema reports whether the item of a FROM is the [schemaTable].
func (r *recognizer) readsSchema(item *ast.FromItem) bool {
	source, ok := item.Source.(*ast.TableSource)
	if !ok || asciiLower(dequote(source.Name.Name)) != schemaTable || source.Name.Schema.Present() {
		return false
	}
	c, _ := r.scope.find(source.Name)
	return c == nil
}

// refused names the column n where [schemaNames] are those of the tables around it, or is "" where it names nothing
// that sqlite_master has in SQLite alone.
func (in schemaNames) refused(n *ast.ColumnRef) string {
	if in.plain && n.Table.Present() && nameKey(n.Table) == "sqlite_schema" {
		return otherName
	}
	if n.Table.Present() && !slices.Contains(in.names, nameKey(n.Table)) {
		return ""
	}
	switch column := nameKey(n.Column); column {
	case "sql", "rootpage", "rowid", "oid", "_rowid_":
		return "column " + column + " of sqlite_master"
	}
	return ""
}

// otherName is what the refusal of sqlite_schema before a column says.
const otherName = "sqlite_schema before a column beside sqlite_master"

// checkSchemaOrder refuses a column in the ORDER BY of the compound sel that SQLite can take for one that a
// [schemaTable] of a select of it has there alone.
func (r *recognizer) checkSchemaOrder(sel *ast.Select, orderBy *ast.OrderBy) {
	var in schemaNames
	for i := range len(sel.Compounds) + 1 {
		if core, ok := coreAt(sel, i).(*ast.SimpleSelect); ok {
			of := r.schemaNames(core)
			in.names, in.plain = append(in.names, of.names...), in.plain || of.plain
		}
	}
	if len(in.names) == 0 {
		return
	}
	ast.Walk(orderBy, func(n ast.Node) bool {
		if n, ok := n.(*ast.ColumnRef); ok && in.refused(n) != "" {
			r.rejectAt("name of a column in the ORDER BY of a compound that reads sqlite_master", n.Bounds().Start)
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
			if !rc.Star.Present() {
				continue
			}
			if in.plain && rc.Table.Present() && nameKey(rc.Table) == "sqlite_schema" {
				refuse(rc.Bounds().Start, otherName)
				continue
			}
			if rc.Table.Present() && !slices.Contains(in.names, nameKey(rc.Table)) {
				continue
			}
			refuse(rc.Bounds().Start, "* of sqlite_master")
		}
	}
	r.schemaColumns(core, in, refuse)
	if at >= 0 {
		r.rejectAt(what, at)
	}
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
			r.schemaColumns(n, in, refuse)
			return false
		case *ast.ColumnRef:
			if n.Schema.Present() || aliases[n] {
				return true
			}
			if message := in.refused(n); message != "" {
				refuse(n.Bounds().Start, message)
			}
		}
		return true
	})
}
