package stmttest

import (
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// RenameState is what a database holds that decides an ALTER TABLE RENAME, before the statement, for
// [RuleOfRename].
type RenameState struct {
	// Table is the name that the table has, or "" if there is no table.
	Table string
	// Columns are its columns, each with its roles.
	Columns []RenamedColumn
	// Taken are the names of all tables and indexes.
	Taken []string
	// References and Referenced say whether the table has a foreign key, and whether one of a table references it.
	References, Referenced bool
	// ReadOnly is whether the transaction of the statement is read-only.
	ReadOnly bool
}

// RenamedColumn is a column of the table of a [RenameState].
type RenamedColumn struct {
	Name string
	// Roles are what the names of the column stand in beside the column itself, for [RenameRule.Kind].
	Roles []string
}

// RenameRule is what an ALTER TABLE RENAME does by the rules, as [RuleOfRename] gives it.
type RenameRule struct {
	// Err is SQLite's error, as "1: message" with its result code, or "".
	Err string
	// Table is the name of the table after the statement, if there is no error, and Columns those of its columns.
	Table   string
	Columns []string
	// Kind of the statement: what it renames, how, and its outcome.
	Kind string
}

// RuleOfRename gives what s, a [*stmt.RenameColumn] or a [*stmt.RenameTable], does on the state st: the first
// error in SQLite's order, which are those of the table, the column, and the name of a table, that of a
// read-only transaction, and that of the name of a column; and otherwise the names.
func RuleOfRename(s stmt.Statement, st RenameState) RenameRule {
	r := RenameRule{Table: st.Table}
	for _, c := range st.Columns {
		r.Columns = append(r.Columns, c.Name)
	}
	readOnly := func() {
		if st.ReadOnly {
			r.Err = "8: attempt to write a readonly database"
		}
	}
	outcome := "renamed"
	switch s := s.(type) {
	case *stmt.RenameTable:
		r.Kind = "table"
		switch {
		case st.References && st.Referenced:
			r.Kind = "table that references and is referenced"
		case st.References:
			r.Kind = "table that references"
		case st.Referenced:
			r.Kind = "table that is referenced"
		}
		switch {
		case st.Table == "":
			r.Kind, r.Err = "table", "1: no such table: "+s.Table.Value
		case slices.ContainsFunc(st.Taken, func(name string) bool { return sameName(name, s.New.Value) }):
			r.Err = "1: there is already another table or index with this name: " + s.New.Value
		default:
			r.Table = s.New.Value
			readOnly()
		}
	case *stmt.RenameColumn:
		at := slices.IndexFunc(st.Columns, func(c RenamedColumn) bool { return sameName(c.Name, s.Column.Value) })
		r.Kind = "column"
		switch {
		case st.Table == "":
			r.Err = "1: no such table: " + s.Table.Value
		case at < 0:
			r.Err = `1: no such column: "` + s.Column.Raw + `"`
		default:
			if roles := st.Columns[at].Roles; len(roles) > 0 {
				r.Kind += " " + strings.Join(roles, ", ")
			}
			switch old := st.Columns[at].Name; {
			case old == s.New.Value:
				outcome = "given the name that it has"
			case sameName(old, s.New.Value):
				outcome = "renamed to another case"
			}
			r.Columns[at] = s.New.Value
			if readOnly(); r.Err != "" {
				break
			}
			// SQLite names the later of the two columns.
			for i, name := range r.Columns {
				if slices.ContainsFunc(r.Columns[:i], func(before string) bool { return sameName(before, name) }) {
					r.Err = "1: error in table " + st.Table + " after rename: duplicate column name: " + name
					break
				}
			}
		}
	}
	if r.Err != "" {
		_, outcome, _ = strings.Cut(r.Err, ": ")
		if strings.HasPrefix(outcome, "error in table ") {
			outcome = "duplicate column name"
		}
		outcome, _, _ = strings.Cut(outcome, ": ")
	}
	r.Kind += ": " + outcome
	return r
}
