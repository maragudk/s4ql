package stmttest

import (
	"fmt"
	"regexp"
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

// wordPattern matches the comments, the literals, the parameters, and the names of a statement, and the `*` with what is
// before it where it stands for columns. A byte-order mark before a name is a space.
var wordPattern = regexp.MustCompile("(?is)--[^\n]*|/\\*.*?\\*/|x'[^']*'|\"(?:[^\"]|\"\")*\"|'(?:[^']|'')*'|`(?:[^`]|``)*`|\\[[^\\]]*\\]|[?:@$]\\w*|\\.?[0-9][\\w.]*|[a-z_\\x{80}-\\x{fefe}\\x{ff00}-\\x{10ffff}][\\w$\\x{80}-\\x{10ffff}]*|[,.*]")

// Unnamed gives the columns of the table of the name with those marked that have no name in the text src of a statement,
// whatever the names in it are of. A name can be in quotes of any kind, and a `*` that stands for columns names all of
// them, as does an update or a delete of the table, which needs the whole rows that it changes.
func Unnamed(table string, columns []TableColumn, src string) []TableColumn {
	switch s, _ := stmt.Check(src); s := s.(type) {
	case *stmt.Update:
		if s.Table.Fold() == asciiFold(table) {
			return columns
		}
	case *stmt.Delete:
		if s.Table.Fold() == asciiFold(table) {
			return columns
		}
	}
	names := map[string]bool{}
	before := ""
	for _, word := range wordPattern.FindAllString(src, -1) {
		if strings.HasPrefix(word, "--") || strings.HasPrefix(word, "/*") {
			continue
		}
		name := asciiFold(word)
		if word == "*" && slices.Contains([]string{"select", "distinct", "all", "returning", ",", "."}, before) {
			return columns
		}
		before = name
		if strings.Contains(".0123456789?:@$", word[:1]) || strings.HasPrefix(name, "x'") {
			// A number, a parameter, or a blob, which is the name of no column that is called so.
			continue
		}
		if q := word[:1]; strings.Contains("\"'`", q) {
			name = asciiFold(strings.ReplaceAll(word[1:len(word)-1], q+q, q))
		} else if q == "[" {
			name = asciiFold(word[1 : len(word)-1])
		}
		names[name] = true
	}
	marked := slices.Clone(columns)
	for i, c := range marked {
		marked[i].Unnamed = !names[asciiFold(c.Name)]
	}
	return marked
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

// Covered reports whether the access a to a table of the columns and the indexes reads by an index whose key has every column
// that the statement names, as [Unnamed] marks them.
func Covered(columns []TableColumn, indexes []TableIndex, a Access) bool {
	key, ok := AccessKey(columns, indexes, a)
	var positions []int
	for _, k := range key {
		positions = append(positions, k.Position)
	}
	return ok && a.Index != "" && covers(columns, positions)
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
	case a.None || a.Ranges != nil && len(a.Ranges) == 0:
		// The key is never NULL.
		return []stmt.Condition{{Column: name(key[0].Position), Operator: stmt.OpIsNull}}, true
	case a.Ranges != nil:
		// The sides pin and bound what the access does, too.
		or := stmt.Condition{Operator: stmt.OpOr}
		for _, r := range a.Ranges {
			r.Index = a.Index
			side, _ := AccessRange(columns, indexes, r)
			or.Sides = append(or.Sides, side)
		}
		return []stmt.Condition{or}, true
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
// them, each in its direction, or each in the other, where the rows with NULL come last for a min; and false for an index that the table does not
// have.
func AccessText(columns []TableColumn, indexes []TableIndex, a Access, backward bool) (where string, args []any, order string, ok bool) {
	key, ok := AccessKey(columns, indexes, a)
	if !ok {
		return "", nil, "", false
	}
	guard, _ := AccessRange(columns, indexes, a)
	where, args = whereText(guard, nil, nil)
	var by []string
	if a.End != nil && a.End.Min {
		by = append(by, Quote(columns[a.End.Position].Name)+" is null")
	}
	for _, c := range key {
		term := Quote(columns[c.Position].Name)
		if c.Descending != backward {
			term += " desc"
		}
		by = append(by, term)
	}
	return where, args, " order by " + strings.Join(by, ", "), true
}
