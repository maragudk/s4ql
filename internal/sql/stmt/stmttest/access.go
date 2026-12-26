package stmttest

import (
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// LiteralTerm of the value v as SQLite binds it, an int64, a float64, a string, a []byte, also nil
// for an empty blob, or nil for NULL, as a literal of the statement pass. It panics for a value of
// another type, which is no bound value.
func LiteralTerm(v any) stmt.Term {
	switch v := v.(type) {
	case int64:
		return stmt.Term{Value: stmt.Integer(v)}
	case float64:
		return stmt.Term{Value: stmt.Real(v)}
	case string:
		return stmt.Term{Value: stmt.Text(v)}
	case []byte:
		if v == nil {
			return stmt.Term{Value: stmt.Blob{}}
		}
		return stmt.Term{Value: stmt.Blob(v)}
	case nil:
		return stmt.Term{Value: stmt.Null{}}
	}
	panic(fmt.Sprintf("a bound value of the type %T", v))
}

// Flatten the select, the update, or the delete s, whose subqueries give the values terms, in their
// order, by s4ql's rules of order, which compute every subquery before any row: s without
// subqueries, each scalar subquery replaced by its value, an EXISTS in the select list by 1 or 0, an
// EXISTS of 1 in the WHERE left out, and one of 0 replaced by a test of the column key, of the
// primary key, for NULL, which no row passes, so that the conditions after it are not computed, as
// after any condition that is not true.
func Flatten(s stmt.Statement, terms []stmt.Term, key stmt.Name) stmt.Statement {
	where := func(cs []stmt.Condition) []stmt.Condition {
		var flat []stmt.Condition
		for _, c := range cs {
			switch {
			case c.Operator == stmt.OpExists && terms[c.Value.Subquery-1].Value == stmt.Value(stmt.Integer(1)):
				continue
			case c.Operator == stmt.OpExists:
				c = stmt.Condition{Column: key, Operator: stmt.OpIsNull}
			case c.Value.Subquery > 0:
				c.Value = stmt.Term{Value: terms[c.Value.Subquery-1].Value, Span: c.Value.Span}
			}
			flat = append(flat, c)
		}
		return flat
	}
	switch s := s.(type) {
	case *stmt.Select:
		f := *s
		f.Where, f.Subqueries = where(s.Where), nil
		f.Results = slices.Clone(s.Results)
		for k, r := range f.Results {
			if e := r.Value.Expression; e.Kind == stmt.ExprExists {
				f.Results[k].Value = stmt.Term{Value: terms[e.Subquery-1].Value, Span: r.Value.Span}
			}
		}
		return &f
	case *stmt.Update:
		f := *s
		f.Where, f.Subqueries = where(s.Where), nil
		return &f
	case *stmt.Delete:
		f := *s
		f.Where, f.Subqueries = where(s.Where), nil
		return &f
	}
	return s
}

// AccessKey of the access a to a table of the columns and the indexes, as [ChosenAccess] gives it:
// the columns of the key that it reads by, in its order, those of its index followed by those of the
// primary key that the index does not hold, or the primary key; and false for an index that the
// table does not have.
func AccessKey(columns []TableColumn, indexes []TableIndex, a Access) ([]IndexKeyColumn, bool) {
	var key []IndexKeyColumn
	if a.Index != "" && !a.Get && !a.Full && !a.None {
		i := slices.IndexFunc(indexes, func(ix TableIndex) bool { return ix.Name == a.Index })
		if i < 0 {
			return nil, false
		}
		key = slices.Clone(indexes[i].Columns)
	}
	for _, position := range KeyOf(columns) {
		if !slices.ContainsFunc(key, func(k IndexKeyColumn) bool { return k.Position == position }) {
			key = append(key, IndexKeyColumn{Position: position})
		}
	}
	return key, true
}

// AccessRange of the access a to a table of the columns and the indexes, as [ChosenAccess] gives it:
// conditions of the table with literal values that hold for a row exactly where a reads it, nil for
// every row, and true; or false for an index that the table does not have.
func AccessRange(columns []TableColumn, indexes []TableIndex, a Access) ([]stmt.Condition, bool) {
	key, ok := AccessKey(columns, indexes, a)
	if !ok {
		return nil, false
	}
	name := func(position int) stmt.Name {
		return stmt.Name{Raw: Quote(columns[position].Name), Value: columns[position].Name}
	}
	switch {
	case a.None:
		// The key is never NULL.
		return []stmt.Condition{{Column: name(key[0].Position), Operator: stmt.OpIsNull}}, true
	case a.Full:
		return nil, true
	}
	var guard []stmt.Condition
	for i, pin := range a.Pins {
		if pin == nil {
			guard = append(guard, stmt.Condition{Column: name(key[i].Position), Operator: stmt.OpIsNull})
			continue
		}
		guard = append(guard, stmt.Condition{Column: name(key[i].Position), Operator: stmt.OpEqual, Value: LiteralTerm(pin)})
	}
	if a.Points != nil {
		// An IN of NULL alone holds for no row.
		in := stmt.Condition{Column: name(key[len(a.Pins)].Position), Operator: stmt.OpIn, List: []stmt.Term{LiteralTerm(nil)}}
		if len(a.Points) > 0 {
			in.List = nil
		}
		for _, v := range a.Points {
			in.List = append(in.List, LiteralTerm(v))
		}
		guard = append(guard, in)
		for i, pin := range a.After {
			c := stmt.Condition{Column: name(key[len(a.Pins)+1+i].Position), Operator: stmt.OpIsNull}
			if pin != nil {
				c.Operator, c.Value = stmt.OpEqual, LiteralTerm(pin)
			}
			guard = append(guard, c)
		}
	}
	if a.Lower != nil {
		op := map[bool]stmt.Operator{true: stmt.OpGreater, false: stmt.OpGreaterOrEqual}[a.LowerOpen]
		guard = append(guard, stmt.Condition{Column: name(key[a.Held()].Position), Operator: op, Value: LiteralTerm(a.Lower)})
	}
	if a.Upper != nil {
		op := map[bool]stmt.Operator{true: stmt.OpLess, false: stmt.OpLessOrEqual}[a.UpperOpen]
		guard = append(guard, stmt.Condition{Column: name(key[a.Held()].Position), Operator: op, Value: LiteralTerm(a.Upper)})
	}
	return guard, true
}

// AccessText of the access a, as [ChosenAccess] gives it, to a table of the columns and the indexes,
// read backward if backward, for a query of SQLite that gives the rows that a reads, in the order in
// which it reads them: " where " and its range, as [AccessRange] gives it, or "" where it reads every
// row, and the arguments of the range; " order by " and the columns of its key, as [AccessKey] gives
// them, each in its direction, or each in the other; and false for an index that the table does not
// have.
func AccessText(columns []TableColumn, indexes []TableIndex, a Access, backward bool) (where string, args []any, order string, ok bool) {
	key, ok := AccessKey(columns, indexes, a)
	if !ok {
		return "", nil, "", false
	}
	guard, _ := AccessRange(columns, indexes, a)
	where, args = whereText(guard, nil, nil)
	var by []string
	for _, c := range key {
		term := Quote(columns[c.Position].Name)
		if c.Descending != backward {
			term += " desc"
		}
		by = append(by, term)
	}
	return where, args, " order by " + strings.Join(by, ", "), true
}
