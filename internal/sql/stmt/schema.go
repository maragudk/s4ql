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

// indexesLeftOut is what the indexes of a table in [schemaTable] do not say, and those of PRAGMA index_list do.
const indexesLeftOut = ", which leaves out the index of a primary key; whether an index is unique cannot be read"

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
	var what string
	switch name {
	case "table_list":
		what = "write SELECT name FROM sqlite_master WHERE type = 'table'"
		if argument != "" {
			what += " AND " + is("name")
		}
		what += ", which leaves out the tables of SQLite itself"
	case "table_info", "table_xinfo":
		what = "the columns of a table t are those of the result of SELECT * FROM t WHERE 1 = 0, which gives no row, and its key, NOT NULL, and defaults cannot be read; for whether the table exists, write SELECT count(*) FROM sqlite_master WHERE type = 'table' AND " + is("name")
	case "index_list":
		what = "write SELECT name FROM sqlite_master WHERE type = 'index' AND " + is("tbl_name") + indexesLeftOut
	case "index_info", "index_xinfo":
		what = "the columns of an index cannot be read; for whether the index exists, write SELECT count(*) FROM sqlite_master WHERE type = 'index' AND " + is("name") + ", which leaves out the index of a primary key"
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

// schemaFunction refuses the table-valued function of a PRAGMA that reads the schema, the item i of a FROM,
// with what to write instead, and returns for any other.
func (r *recognizer) schemaFunction(from *ast.From, i int) {
	item := from.Items[i]
	f, ok := item.Source.(*ast.TableFunction)
	if !ok || r.at() != f.Bounds().Start {
		return
	}
	name := asciiLower(dequote(f.Name.Name))
	pragma, ok := strings.CutPrefix(name, "pragma_")
	if !ok {
		return
	}
	// SQLite finds the function under every schema, and reads the one of its second argument.
	var schema, argument string
	if len(f.Args) > 1 {
		x, ok := f.Args[1].(*ast.Literal)
		if !ok || x.Value.Kind != token.String {
			return
		}
		schema = asciiLower(unquote(x.Value))
	}
	if len(f.Args) > 0 {
		argument = "?"
		switch x := f.Args[0].(type) {
		case *ast.Literal:
			if x.Value.Kind == token.String {
				argument = asText(unquote(x.Value))
			}
		case *ast.ColumnRef:
			// The indexes of the table of each row before it are a join.
			alias := "i"
			if item.Alias.Present() {
				alias = item.Alias.Text
			}
			taken := slices.ContainsFunc(from.Items, func(other *ast.FromItem) bool {
				return other != item && fromName(other) == asciiLower(alias)
			})
			if pragma == "index_list" && schema != "temp" && i > 0 && !taken && x.Table.Present() && !x.Schema.Present() {
				join := "join"
				if hasWord(item.Join, "left") {
					join = "left join"
				}
				own := ""
				if item.Constraint != nil {
					own = ", with AND and the condition that it has now in brackets, where only the name of the index can be read"
				}
				r.reject(fmt.Sprintf("%v; %v sqlite_master %v ON %[3]v.type = 'index' AND lower(%[3]v.tbl_name) = lower(%v.%v) in its place%v%v; write the name of the table before each column of the statement", name, join, alias, x.Table.Text, x.Column.Text, own, indexesLeftOut))
			}
		}
	}
	if what := schemaPragma(pragma, schema, argument); what != "" {
		r.reject(name + "; " + what)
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
	if p.Value != nil {
		argument = "?"
		if !p.Value.Sign.Present() {
			argument = asText(unquote(p.Value.Value))
		}
	}
	if what := schemaPragma(name, schemaOf(p.Name), argument); what != "" {
		r.reject("PRAGMA " + name + "; " + what)
	}
}

// SQLite's sqlite_master has two columns and a name that this one lacks. So a name of these can be of another table
// here where it is ambiguous there, or of a table that SQLite finds later. The pass refuses each of them that a select
// can take for one of sqlite_master, also where it is not.

// schemaNames are the names that the FROM of a select gives to each [schemaTable] in it.
type schemaNames struct {
	// names, folded.
	names []string
	// shadowed are those of the names that a subquery gives to a table of its own. SQLite takes a column that this
	// table lacks for one of the table around it.
	shadowed []string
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

// within a subquery of the select core.
func (in schemaNames) within(core *ast.SimpleSelect) schemaNames {
	if core.From == nil {
		return in
	}
	in.shadowed = slices.Clone(in.shadowed)
	for _, item := range core.From.Items {
		in.shadowed = append(in.shadowed, fromName(item))
	}
	return in
}

// refused gives what to say of the column n where [schemaNames] are those of the tables around it, or "" where
// it names nothing that sqlite_master has in SQLite alone.
func (in schemaNames) refused(n *ast.ColumnRef) string {
	if in.plain && n.Table.Present() && nameKey(n.Table) == "sqlite_schema" {
		return otherName
	}
	if n.Table.Present() && !slices.Contains(in.names, nameKey(n.Table)) {
		return ""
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
		return ""
	}
	if !n.Table.Present() {
		message += "; if it is a column of another table, write the name of that table before it"
	} else if slices.Contains(in.shadowed, nameKey(n.Table)) {
		message += "; if it is a column of a table in the subquery, give that table another alias"
	}
	return message
}

// otherName is what the refusal of sqlite_schema before a column says.
const otherName = "sqlite_schema before a column beside sqlite_master; give each table an alias of its own, and write that before the column"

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
			r.rejectAt("name of a column in the ORDER BY of a compound that reads sqlite_master; write the position that it has in the list, as in ORDER BY 2", n.Bounds().Start)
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
			columns := "type, name, tbl_name"
			if rc.Table.Present() {
				columns = columnsOf(rc.Table.Text)
			} else if len(core.From.Items) > 1 {
				var all []string
				for _, item := range core.From.Items {
					all = append(all, r.starOf(item))
				}
				columns = strings.Join(all, ", ")
				if slices.Contains(all, "") {
					all = slices.DeleteFunc(all, func(s string) bool { return s == "" })
					columns = strings.Join(all, ", ") + ", and the columns of the subquery or the function without an alias,"
				}
			}
			message := "* of sqlite_master; write " + columns + " in its place, since its columns sql and rootpage are not kept"
			if core.OrderBy != nil || core.GroupBy != nil || r.arm {
				message += ", and count each position in ORDER BY and GROUP BY anew"
			}
			refuse(rc.Bounds().Start, message)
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
			r.schemaColumns(n, in.within(n), refuse)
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

// starOf the item of a FROM is what a * gives of it, as a statement writes it beside others, or "" where the item has
// no name.
func (r *recognizer) starOf(item *ast.FromItem) string {
	source, ok := item.Source.(*ast.TableSource)
	switch {
	case r.readsSchema(item) && item.Alias.Present():
		return columnsOf(item.Alias.Text)
	case r.readsSchema(item):
		return columnsOf(schemaTable)
	case item.Alias.Present():
		return item.Alias.Text + ".*"
	case ok:
		return source.Name.Name.Text + ".*"
	}
	return ""
}

// columnsOf the [schemaTable] of the name table, which a statement writes in place of a *.
func columnsOf(table string) string {
	return fmt.Sprintf("%[1]v.type, %[1]v.name, %[1]v.tbl_name", table)
}
