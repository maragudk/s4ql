package stmttest

import (
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// DropState is what a database holds of the table that an ALTER TABLE DROP COLUMN names, before the
// statement, for [RuleOfDrop].
type DropState struct {
	// Create is the statement that SQLite keeps for the table, with the columns that were added since and
	// without those that were dropped, or nil if there is no table.
	Create *stmt.CreateTable
	// Indexes are the statements of its indexes, in the order in which they were created, without those of
	// its constraints.
	Indexes []*stmt.CreateIndex
	// Children are the statements of the tables with a foreign key that references it, among them its own.
	Children []*stmt.CreateTable
	// Rows is whether it holds a row.
	Rows bool
	// ReadOnly is whether the transaction of the statement is read-only.
	ReadOnly bool
}

// DropRule is what an ALTER TABLE DROP COLUMN does by the rules, as [RuleOfDrop] gives it.
type DropRule struct {
	// Err is SQLite's error, as "1: message" with its result code, where s4ql gives it too, or "".
	Err string
	// Refusal is what s4ql's refusal says, where SQLite gives the error Held for a column that a constraint
	// or an index of the table holds, or "".
	Refusal, Held string
	// Position of the column in the table, from 0, if the statement drops it.
	Position int
	// kind of the statement, for [DropRule.Kinds].
	kind string
}

// RuleOfDrop gives what s does on the state st: the first error in SQLite's order, for the name of the table,
// that of the column, and the primary key; then s4ql's refusal of a column that a constraint holds, that a
// foreign key references, or that an index holds, of which a read-only transaction gives only that for a
// UNIQUE; then the error of a read-only transaction; and otherwise the drop, with the foreign keys that are
// written on the column.
func RuleOfDrop(s *stmt.DropColumn, st DropState) DropRule {
	if st.Create == nil {
		return DropRule{Err: "1: no such table: " + s.Table.Value, kind: "no such table"}
	}
	create, table := st.Create, st.Create.Table.Value
	is := func(n stmt.Name) bool { return n.Fold() == s.Column.Fold() }
	position := slices.IndexFunc(create.Columns, func(c stmt.Column) bool { return is(c.Name) })
	if position < 0 {
		return DropRule{Err: `1: no such column: "` + s.Column.Raw + `"`, kind: "no such column"}
	}
	if slices.Contains(create.Key(), position) {
		return DropRule{Err: `1: cannot drop PRIMARY KEY column: "` + s.Column.Value + `"`, kind: "column of the primary key"}
	}
	column := create.Columns[position].Name

	var r DropRule
	const noColumn = "no such column: %v"
	// at is the offset of the first constraint after the columns that holds the column.
	at := -1
	inline := false
	hold := func(names []stmt.Name, offset int, held string) bool {
		i := slices.IndexFunc(names, is)
		if i >= 0 && (at < 0 || offset < at) {
			if at = offset; held == noColumn && strings.HasPrefix(names[i].Raw, `"`) {
				held = "expressions prohibited in PRIMARY KEY and UNIQUE constraints"
			}
			r.Held = "1: error in table " + table + " after drop column: " + strings.ReplaceAll(held, "%v", names[i].Value)
		}
		return i >= 0
	}
	constraint := ""
	for _, u := range create.Unique {
		if len(u.Columns) == 1 && u.Columns[0].Offset == column.Offset {
			constraint, inline = "UNIQUE", true
		} else if hold(u.Columns, u.Columns[0].Offset, noColumn) {
			constraint = "UNIQUE"
		}
	}
	keys := 0
	for _, k := range create.ForeignKeys {
		if k.OfColumn && is(k.Columns[0]) {
			keys++
		} else if !k.OfColumn && hold(k.Columns, k.Offset, `unknown column "%v" in foreign key definition`) && constraint == "" {
			constraint = "FOREIGN KEY"
		}
	}
	if inline {
		r.Held = `1: cannot drop UNIQUE column: "` + s.Column.Value + `"`
	}
	if constraint != "" {
		r.Refusal, r.kind = "ALTER TABLE DROP COLUMN of the column "+column.Value+", which a "+constraint+" of the table holds; in one transaction, read all rows, drop the table, create it without the column", "column that a "+constraint+" of the table holds"
	}
	var indexes []string
	for _, ix := range st.Indexes {
		i := slices.IndexFunc(ix.Columns, func(c stmt.IndexColumn) bool { return is(c.Name) })
		if i < 0 {
			continue
		}
		if indexes = append(indexes, ix.Index.Value); r.Held == "" {
			name := ix.Columns[i].Name.Value
			if strings.HasPrefix(ix.Columns[i].Name.Raw, `"`) {
				name = `"` + name + `" - should this be a string literal in single-quotes?`
			}
			r.Held = "1: error in index " + ix.Index.Value + " after drop column: no such column: " + name
		}
	}
	if constraint == "" && len(indexes) > 0 {
		r.Refusal = "ALTER TABLE DROP COLUMN of the column " + column.Value + ", which an index holds; first write DROP INDEX " + strings.Join(indexes, " and DROP INDEX ")
		r.kind = "column that " + map[bool]string{true: "one index holds", false: "several indexes hold"}[len(indexes) == 1]
		if child := childOn(st.Children, create, is); child != "" {
			r.Refusal = "ALTER TABLE DROP COLUMN of the column " + column.Value + ", which a FOREIGN KEY of " + child + " references; in one transaction, read all rows, drop the table, create it without the column"
			r.kind = "column with an index that a FOREIGN KEY references"
		}
	}
	if r.Refusal != "" && (!st.ReadOnly || constraint == "UNIQUE") {
		if st.ReadOnly && !inline {
			// SQLite reads the table again only when it writes, and s4ql does not know where the UNIQUE was written.
			r.Held = "8: attempt to write a readonly database"
		}
		return r
	}
	if st.ReadOnly {
		return DropRule{Err: "8: attempt to write a readonly database", kind: "read-only transaction"}
	}
	r.Position = position
	r.kind = "the last column"
	switch {
	case len(create.Columns) == len(create.Key())+1:
		r.kind = "the only column besides the key"
	case position == 0:
		r.kind = "the first column"
	case position < len(create.Columns)-1:
		r.kind = "a column in the middle"
	}
	if keys > 0 {
		r.kind += ", with its foreign key"
	}
	r.kind += map[bool]string{true: ", on a table with rows", false: ", on a table without rows"}[st.Rows]
	return r
}

// childOn gives the first of the children, in the order of their names in lower case, with a foreign key that
// references the column of the table create for which is reports true, or "".
func childOn(children []*stmt.CreateTable, create *stmt.CreateTable, is func(stmt.Name) bool) string {
	first := ""
	for _, c := range children {
		on := slices.ContainsFunc(c.ForeignKeys, func(k stmt.ForeignKey) bool {
			return k.Parent.Fold() == create.Table.Fold() && slices.ContainsFunc(k.ParentColumns, is)
		})
		if on && (first == "" || strings.ToLower(c.Table.Value) < strings.ToLower(first)) {
			first = c.Table.Value
		}
	}
	return first
}

// Kinds counts with count what the statement reached.
func (r DropRule) Kinds(count func(kind string)) {
	switch {
	case r.Refusal != "":
		count("refused: " + r.kind)
	case r.Err != "":
		count("fails: " + r.kind)
	default:
		count("dropped: " + r.kind)
	}
}
