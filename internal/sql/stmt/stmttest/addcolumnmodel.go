package stmttest

import (
	"fmt"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// AddState is what a database holds of the table that an ALTER TABLE ADD COLUMN names, before the
// statement, for [RuleOfAdd].
type AddState struct {
	// Table is the name that the table was created with, or "" if there is no table.
	Table string
	// Columns are the names of its columns.
	Columns []string
	// Rows is whether it holds a row.
	Rows bool
	// Emptied is whether the write transaction of the statement has deleted every row that the table held
	// when it began.
	Emptied bool
	// ReadOnly is whether the transaction of the statement is read-only.
	ReadOnly bool
}

// AddRule is what an ALTER TABLE ADD COLUMN does by the rules, as [RuleOfAdd] gives it.
type AddRule struct {
	// Err is SQLite's error, as "1: message" with its result code, or "".
	Err string
	// Refusal is the message of s4ql's refusal, where SQLite adds the column, or "".
	Refusal string
	// Value is the value of the column in the rows that the table holds, if there is no error, or nil for
	// a table without rows.
	Value stmt.Value
	// kind of the statement, for [AddRule.Kinds].
	kind string
}

// RuleOfAdd gives what s does on the state st: the first error in SQLite's order, which are those of the
// names, those of the column, that of a read-only transaction, and those of the rows; then s4ql's
// refusal for a table that the transaction emptied; and otherwise the column.
func RuleOfAdd(s *stmt.AddColumn, st AddState) AddRule {
	c := s.Column
	name := c.Name.Value
	var null, constant bool
	form := "without a default"
	switch v := c.Default.Value.(type) {
	case nil:
		switch {
		case c.Default.NotConstant:
			form = "with a default of a column"
		case c.Default.Expression.Present():
			form = "with an expression for a default"
		default:
			null, constant = true, true
		}
	case stmt.Null:
		form, null, constant = "with DEFAULT NULL", true, true
	default:
		form, constant = "with a default of "+strings.ToLower(strings.TrimPrefix(fmt.Sprintf("%T", v), "stmt.")), true
	}
	if c.NotNull {
		form += " and NOT NULL"
	}
	r := AddRule{kind: "column " + form + map[bool]string{true: ", on a table with rows", false: ", on a table without rows"}[st.Rows]}
	duplicate := false
	for _, other := range st.Columns {
		duplicate = duplicate || (stmt.Name{Value: other}).Fold() == c.Name.Fold()
	}
	switch {
	case st.Table == "":
		r.kind = "column " + form + ", on no table"
		r.Err = "1: no such table: " + s.Table.Value
	case len(st.Columns) == 2000:
		r.Err = "1: too many columns on sqlite_altertab_" + st.Table
	case duplicate:
		r.Err = "1: duplicate column name: " + name
	case c.Default.NotConstant:
		r.Err = "1: default value of column [" + name + "] is not constant"
	case c.PrimaryKey:
		r.Err = "1: Cannot add a PRIMARY KEY column"
	case st.ReadOnly:
		r.Err = "8: attempt to write a readonly database"
	case st.Rows && c.NotNull && null:
		r.Err = "1: Cannot add a NOT NULL column with default value NULL"
	case st.Rows && !constant:
		r.Err = "1: Cannot add a column with non-constant default"
	case st.Emptied && (c.NotNull && null || !constant):
		r.Refusal = "s4ql: not supported: the column " + name + ", which only a table without rows takes, on the table " + st.Table +
			", whose rows the transaction deleted; add the column in a transaction of its own after this one, or give it a constant default other than NULL"
	case st.Rows:
		r.Value = c.Default.Value
		if r.Value == nil {
			r.Value = stmt.Null{}
		}
	}
	return r
}

// Kinds counts with count what the statement reached: its column and its table, by its outcome.
func (r AddRule) Kinds(count func(kind string)) {
	switch {
	case r.Refusal != "":
		count(r.kind + ": refused, since the transaction emptied the table")
	case r.Err != "":
		_, message, _ := strings.Cut(r.Err, ": ")
		message, _, _ = strings.Cut(message, ": ")
		if strings.HasPrefix(message, "default value of column") {
			message = "default value is not constant"
		}
		count(r.kind + ": " + message)
	default:
		count(r.kind + ": added")
	}
}
