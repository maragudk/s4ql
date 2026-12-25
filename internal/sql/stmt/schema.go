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

// schemaPragma says what to write in place of the PRAGMA name about the table or the index of the argument,
// which is a value as SQL writes it, or empty for a parameter; or is "" for a PRAGMA that does not read the
// schema.
func schemaPragma(name, argument string) string {
	if argument == "" {
		argument = "?"
	}
	switch name {
	case "table_list":
		return "write SELECT name FROM sqlite_master WHERE type = 'table'"
	case "table_info", "table_xinfo":
		return "the columns of a table cannot be read; for whether the table exists, write SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = " + argument
	case "index_list":
		return "write SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = " + argument + ", which leaves out the index of a primary key; whether an index is unique cannot be read"
	case "index_info", "index_xinfo":
		return "the columns of an index cannot be read; for whether the index exists, write SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = " + argument
	case "foreign_key_list":
		return "the foreign keys of a table cannot be read"
	}
	return ""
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
				r.reject("schema name before " + name + "; no table is temporary, and every table and index is in sqlite_master, so read that alone")
			}
			r.reject("schema name before " + name + "; write sqlite_master alone")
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
		r.reject("sqlite_schema; write sqlite_master, which is the same table")
	case "sqlite_temp_master", "sqlite_temp_schema":
		r.reject(name + "; no table is temporary, and every table and index is in sqlite_master, so read that alone")
	case "sqlite_sequence":
		r.reject("sqlite_sequence; no table has AUTOINCREMENT, so there is no such table, and sqlite_master lists the tables that there are")
	}
	if pragma, ok := strings.CutPrefix(name, "pragma_"); ok {
		if what := schemaPragma(pragma, ""); what != "" {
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
	var argument string
	if len(f.Args) > 0 {
		if x, ok := f.Args[0].(*ast.Literal); ok && x.Value.Kind == token.String {
			argument = asText(unquote(x.Value))
		}
	}
	if what := schemaPragma(pragma, argument); what != "" {
		r.reject(name + "; " + what)
	}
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
	if what := schemaPragma(name, argument); what != "" {
		r.reject("PRAGMA " + name + "; " + what)
	}
}

// checkSchemaColumns refuses the first of what the select core names of a [schemaTable] in its FROM and
// s4ql does not have: its columns sql and rootpage, a rowid, and each * but that of EXISTS, which stands for
// them. A name without a table before it counts, wherever in the select it is, as it can be of that table.
func (r *recognizer) checkSchemaColumns(core *ast.SimpleSelect, exists bool) {
	if core.From == nil {
		return
	}
	// names of the tables, folded, and texts of them as a statement writes them.
	var names, texts []string
	var plain bool
	for _, item := range core.From.Items {
		source, ok := item.Source.(*ast.TableSource)
		if !ok || asciiLower(dequote(source.Name.Name)) != schemaTable {
			continue
		}
		if c, _ := r.scope.find(source.Name); c != nil || source.Name.Schema.Present() {
			continue
		}
		if item.Alias.Present() {
			names, texts = append(names, nameKey(item.Alias)), append(texts, item.Alias.Text)
		} else {
			names, texts, plain = append(names, schemaTable), append(texts, schemaTable), true
		}
	}
	if len(names) == 0 {
		return
	}
	of := func(table ast.Token) bool { return !table.Present() || slices.Contains(names, nameKey(table)) }
	at, what := -1, ""
	refuse := func(offset int, message string) {
		if at < 0 || offset < at {
			at, what = offset, message
		}
	}
	if !exists {
		for _, rc := range core.Columns {
			if !rc.Star.Present() || !of(rc.Table) {
				continue
			}
			columns := "type, name, tbl_name"
			if rc.Table.Present() {
				columns = columnsOf(rc.Table.Text)
			} else if len(core.From.Items) > 1 {
				var all []string
				for _, text := range texts {
					all = append(all, columnsOf(text))
				}
				columns = strings.Join(all, ", ")
				if len(texts) < len(core.From.Items) {
					columns += ", and the columns of the other tables,"
				}
			}
			refuse(rc.Bounds().Start, "* of sqlite_master; write "+columns+" in its place, since its columns sql and rootpage are not kept")
		}
	}
	ast.Walk(core, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SubquerySource:
			// It sees no table beside it.
			return false
		case *ast.ColumnRef:
			if n.Schema.Present() {
				return true
			}
			if plain && n.Table.Present() && nameKey(n.Table) == "sqlite_schema" && !slices.Contains(names, "sqlite_schema") {
				refuse(n.Table.Offset, "sqlite_schema before a column of sqlite_master; write sqlite_master")
			}
			if !of(n.Table) {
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
	if at >= 0 {
		r.rejectAt(what, at)
	}
}

// columnsOf the [schemaTable] of the name table, which a statement writes in place of a *.
func columnsOf(table string) string {
	return fmt.Sprintf("%[1]v.type, %[1]v.name, %[1]v.tbl_name", table)
}
