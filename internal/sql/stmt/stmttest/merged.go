package stmttest

import (
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// scoped is a table that the names of a select can mean: its alias, or else its name, the name that a refusal has
// before the point of a column of it, and its columns.
type scoped struct {
	name, shown string
	columns     []TableColumn
	// plain is set where a name with the table before it is not one of its columns.
	plain bool
}

// scopedColumn begins the name of a column of a [scoped] table in a merged one, before the alias of that table, and
// ends that alias, so that two of one table are apart.
const scopedColumn = "\x01"

// column gives the name of the column c of the table t in a merged one.
func (t scoped) column(c TableColumn) string {
	shown := t.shown + "."
	if t.shown == "" {
		// A subquery in FROM without an alias.
		shown = ""
	}
	return scopedColumn + strings.ToLower(t.name) + scopedColumn + shown + c.Name
}

// mergedTable stands for the table of a statement whose columns are those of all its tables, each with the name
// of its own before it. No name of a statement holds a NUL.
const mergedTable = "\x00merged"

// scopedAlias matches what [scoped.column] puts before the name that is shown.
var scopedAlias = regexp.MustCompile(scopedColumn + "[^" + scopedColumn + "]*" + scopedColumn)

// MergedRefusals of the select, the update, or the delete s, with the arguments args as SQLite binds them: the
// refusals of the types of its values, as [ArithmeticRefusals] and [SelectListRefusals] give them, where it has
// joins, or subqueries that name its columns. Every name stands for the column that SQLite takes it for, first of
// the tables of its own select. columnsOf is as for those.
func MergedRefusals(s stmt.Statement, args []any, readOnly bool, columnsOf func(name string) (string, []TableColumn)) []string {
	if len(args) != s.Parameters() {
		return nil
	}
	return mergedRefusals(s, args, readOnly, columnsOf)
}

// mergedRefusals is [MergedRefusals] of a statement that can be the body of one with the arguments args.
func mergedRefusals(s stmt.Statement, args []any, readOnly bool, columnsOf func(name string) (string, []TableColumn)) []string {
	var tables [][]TableColumn
	subquery := func(name string) (string, []TableColumn) {
		var i int
		if _, err := fmt.Sscanf(name, mergedTable+"%d", &i); err != nil {
			return columnsOf(name)
		}
		return mergedTable, tables[i]
	}
	// asExpression has the name of each subquery of IN that gives a column of a table around it, and behind it the one of
	// an expression, which a refusal has there. That of a comparison names the column.
	var asExpression []string
	// outside has the column that each name of a subquery means in a table around it, by the offset of the name.
	outside := map[int]TableColumn{}
	// merge gives q with its names resolved in its tables, and then in those around it.
	var merge func(q stmt.Select, around []scoped) stmt.Select
	resolved := func(v any, scopes []scoped, own int) {
		eachColumnName(reflect.ValueOf(v).Elem(), func(n *stmt.Name) {
			for i, t := range scopes {
				if t.has(*n) {
					c := t.columns[ColumnOf(t.columns, *n)]
					c.Name = t.column(c)
					n.Qualifier, n.Value = "", c.Name
					if i >= own {
						outside[n.Offset] = c
					}
					return
				}
			}
		})
	}
	_, isSelect := s.(*stmt.Select)
	merge = func(q stmt.Select, around []scoped) stmt.Select {
		first, joins := q.Body, q.Joins
		q.Body = nil
		// A refusal has the name of the only table of a select as the table stores it, or its alias where the text has
		// that before the column, and in a subquery what the text writes.
		var own, outer []scoped
		add := func(table, alias stmt.Name, body *stmt.Body) {
			t := scopeOf(table, alias, columnsOf)
			if body != nil {
				// A common table expression has its own name in a refusal, and a subquery its alias.
				t = scoped{name: alias.Value, shown: table.Value, columns: bodyColumns(body, args, columnsOf)}
				if table.Raw == "" {
					t.shown = alias.Value
				} else if alias.Raw == "" {
					t.name = table.Value
				}
				own, outer = append(own, t), append(outer, t)
				return
			}
			if around != nil || !isSelect || joins != nil {
				own, outer = append(own, t), append(outer, t)
				return
			}
			outer = append(outer, scoped{name: t.name, shown: t.name, columns: t.columns})
			if alias.Raw != "" {
				// A name with the alias before it is shown with it.
				own = append(own, scoped{name: t.name, shown: t.name, columns: t.columns})
				t.plain = true
			}
			t.shown = stored(table, columnsOf)
			own = append([]scoped{t}, own...)
		}
		add(q.Table, q.Alias, first)
		q.Where = append(q.On(), q.Where...)
		for _, j := range joins {
			add(j.Table, j.Alias, j.Body)
		}
		scopes := append(own, around...)
		q.Joins, q.Alias = nil, stmt.Name{}
		// A comparison names a column of a table around the subquery where the text has it, and one of its own
		// tables before the value.
		q.Where = slices.Clone(Leaves(q.Where))
		for i, c := range q.Where {
			inside := func(n stmt.Name) bool { return slices.ContainsFunc(own, func(t scoped) bool { return t.has(n) }) }
			if !c.ValueFirst || slices.ContainsFunc(append(expressionNames(c.Expression), c.Column), inside) {
				continue
			}
			e := c.Expression
			if !e.Present() {
				e = stmt.Expression{Kind: stmt.ExprColumn, Column: c.Column, Span: stmt.Span{Start: c.Column.Offset, End: c.Column.Offset + len(c.Column.Raw)}}
			}
			c.Tested, c.Value = c.Value, stmt.Term{Expression: e, Span: e.Span}
			c.Column, c.Expression, c.Operator, c.ValueFirst = stmt.Name{}, stmt.Expression{}, c.Operator.Swapped(), false
			q.Where[i] = c
		}
		subs := make([]stmt.Select, len(q.Subqueries))
		for i, sub := range q.Subqueries {
			if n, ok := onlyColumn(sub); ok && !scopeOf(sub.Table, sub.Alias, columnsOf).has(n) && slices.ContainsFunc(q.Where, func(c stmt.Condition) bool { return isIn(c) && c.Value.Subquery == i+1 }) {
				if at := slices.IndexFunc(append(outer, around...), func(t scoped) bool { return t.has(n) }); at >= 0 {
					t := append(outer, around...)[at]
					c := t.columns[ColumnOf(t.columns, n)]
					class := ColumnClass(c.Type)
					c.Name = t.column(c)
					asExpression = append(asExpression, fmt.Sprintf("subquery %v, of %v,", i+1, columnNamed(mergedTable, c)), fmt.Sprintf("subquery %v, of an expression of type %v,", i+1, class))
				}
			}
			subs[i] = merge(sub, append(outer, around...))
		}
		q.Subqueries = nil
		copied := q
		deepen(reflect.ValueOf(&copied).Elem())
		resolved(&copied, scopes, len(own))
		copied.Subqueries = subs
		copied.Table = stmt.Name{Value: fmt.Sprint(mergedTable, len(tables)), Raw: "merged"}
		tables = append(tables, columnsIn(scopes))
		return copied
	}
	var refusals []string
	var all stmt.Statement
	var columns []TableColumn
	name := ""
	switch s := s.(type) {
	case *stmt.Select:
		var own [][]TableColumn
		for _, t := range append([]stmt.Name{s.Table}, joinedTables(s)...) {
			_, columns := columnsOf(t.Value)
			own = append(own, columns)
		}
		q := merge(*Named(s, own...), nil)
		if at := SharesDraw(s); at >= 0 {
			refusals = append(refusals, fmt.Sprintf("s4ql: not supported: duplicate aggregate with randomblob, over a CTE or a subquery in FROM that gives one value two names (at offset %v)", at))
		}
		if s.Body != nil {
			refusals = append(refusals, mergedRefusals(s.Body.Select, args, readOnly, columnsOf)...)
		}
		all, name = &q, q.Table.Value
		refusals = append(refusals, orderedTwice(&q)...)
		for _, c := range Leaves(s.On()) {
			for _, n := range conditionNames(c) {
				_, own := subquery(name)
				if n.Qualifier == "" && !slices.ContainsFunc(own, func(c TableColumn) bool { return strings.HasSuffix(strings.ToLower(c.Name), "."+n.Fold()) }) &&
					slices.ContainsFunc(s.Results, func(r stmt.ResultColumn) bool { return r.Alias.Raw != "" && r.Alias.Fold() == n.Fold() }) {
					refusals = append(refusals, fmt.Sprintf("s4ql: not supported: alias in ON (at offset %v)", n.Offset))
				}
			}
		}
	case *stmt.Update:
		// SET names a column of the table without its name.
		q := merge(stmt.Select{Table: s.Table, Where: s.Where, Subqueries: s.Subqueries}, nil)
		u := *s
		u.Set = nil
		table, own := columnsOf(s.Table.Value)
		for _, a := range s.Set {
			if a.Value.Subquery > 0 {
				if sub := s.Subqueries[a.Value.Subquery-1]; reads(sub, s.Table) && len(outsideNames(sub, columnsOf)) > 0 {
					refusals = append(refusals, fmt.Sprintf("s4ql: not supported: correlated subquery in SET that reads the table of the update (at offset %v)", a.Value.Span.Start))
				}
			}
			deepen(reflect.ValueOf(&a).Elem())
			resolved(&a, []scoped{{name: table, shown: table, columns: own}}, 1)
			u.Set = append(u.Set, a)
		}
		u.Table, u.Where, u.Subqueries, name = q.Table, q.Where, q.Subqueries, q.Table.Value
		all = &u
	case *stmt.Delete:
		q := merge(stmt.Select{Table: s.Table, Where: s.Where, Subqueries: s.Subqueries}, nil)
		d := *s
		d.Table, d.Where, d.Subqueries, name = q.Table, q.Where, q.Subqueries, q.Table.Value
		all = &d
	default:
		return nil
	}
	_, columns = subquery(name)
	refusals = append(append(refusals, typeRefusals(mergedTable, columns, all, args, readOnly, subquery)...), selectListRefusals(mergedTable, columns, all, args, subquery)...)
	named := strings.NewReplacer(asExpression...)
	for i := range refusals {
		refusals[i] = named.Replace(asOutside(refusals[i], outside))
		refusals[i] = scopedAlias.ReplaceAllString(strings.ReplaceAll(refusals[i], mergedTable+".", ""), "")
	}
	// The conditions of ON stand in the WHERE here.
	return slices.DeleteFunc(slices.Compact(refusals), func(r string) bool {
		return slices.Contains(refusals, strings.Replace(r, "alias in WHERE", "alias in ON", 1)) && strings.Contains(r, "alias in WHERE")
	})
}

// operandRefusal matches the refusal of a column as an operand: its type, its place, and its offset.
var operandRefusal = regexp.MustCompile(`^s4ql: not supported: column of type [A-Z]+ (.*) \(at offset ([0-9]+)\)$`)

// asOutside gives the refusal as s4ql has it for an operand that is one of the columns outside, by their offsets, of a
// table around its subquery: that has the value of the row as an argument, so the refusal names the column and the
// kind of its value.
func asOutside(refusal string, outside map[int]TableColumn) string {
	m := operandRefusal.FindStringSubmatch(refusal)
	if m == nil {
		return refusal
	}
	var at int
	if _, err := fmt.Sscan(m[2], &at); err != nil {
		return refusal
	}
	c, ok := outside[at]
	if !ok {
		return refusal
	}
	kind := map[string]string{"integer": "an integer", "real": "a real", "text": "text", "blob": "a blob"}[ColumnClass(c.Type)]
	return fmt.Sprintf("s4ql: not supported: %v %v, which is %v (at offset %v)", columnNamed(mergedTable, c), m[1], kind, at)
}

// onlyColumn gives the name of the column that is the select list of the select q of one table.
func onlyColumn(q stmt.Select) (stmt.Name, bool) {
	switch {
	case q.Joins != nil || q.Body != nil:
	case len(q.Columns) == 1:
		return q.Columns[0], true
	case len(q.Results) == 1 && q.Results[0].Column.Raw != "":
		return q.Results[0].Column, true
	}
	return stmt.Name{}, false
}

// bodyColumns gives the columns that the body b of a statement with the arguments args has, but for those whose type its arms or its select do not say: each
// of the class of its values, and those of a * of its table.
func bodyColumns(b *stmt.Body, args []any, columnsOf func(name string) (string, []TableColumn)) []TableColumn {
	q := b.Select
	var from []TableColumn
	if q.Body != nil {
		from = bodyColumns(q.Body, args, columnsOf)
	} else {
		_, from = columnsOf(q.Table.Value)
	}
	if q.Joins != nil {
		return nil
	}
	var all []TableColumn
	add := func(name, class string) {
		if at := len(all); at < len(b.Columns) {
			name = b.Columns[at].Value
		}
		all = append(all, TableColumn{Name: name, Type: map[string]string{"integer": "INTEGER", "real": "REAL", "text": "TEXT", "blob": "BLOB"}[class]})
	}
	if q.Results == nil && q.Columns == nil {
		for _, c := range from {
			add(c.Name, ColumnClass(c.Type))
		}
	}
	if q.Results == nil {
		for _, n := range q.Columns {
			class := ""
			if at := ColumnOf(from, stmt.Name{Value: n.Value}); at >= 0 {
				class = ColumnClass(from[at].Type)
			}
			add(n.Value, class)
		}
	}
	for _, r := range q.Results {
		e, name := r.Value.Expression, r.Alias.Value
		if r.Column.Raw != "" {
			e = stmt.Expression{Kind: stmt.ExprColumn, Column: r.Column}
		}
		if name == "" && e.Kind == stmt.ExprColumn {
			name = e.Column.Value
		}
		class := ""
		if e.Kind == stmt.ExprColumn {
			if at := ColumnOf(from, stmt.Name{Value: e.Column.Value}); at >= 0 {
				class = ColumnClass(from[at].Type)
			}
		} else if e.Present() && !slices.ContainsFunc(expressionNames(e), func(n stmt.Name) bool { return n.Qualifier != "" }) {
			class, _ = expressionClass(e, from, args)
		}
		add(name, class)
	}
	return slices.DeleteFunc(all, func(c TableColumn) bool { return c.Type == "" || c.Name == "" })
}

// joinedTables gives the tables that q joins to its first.
func joinedTables(q *stmt.Select) []stmt.Name {
	var names []stmt.Name
	for _, j := range q.Joins {
		names = append(names, j.Table)
	}
	return names
}

// orderedTwice refuses a term of the ORDER BY of q, whose names are resolved, that orders by the column of a term
// before it.
func orderedTwice(q *stmt.Select) []string {
	seen := map[string]bool{}
	for _, o := range q.OrderBy {
		n := o.Name
		if o.Result > 0 && len(q.Results) >= o.Result {
			if n = q.Results[o.Result-1].Column; n.Raw == "" {
				// The alias of a value, which can be the name of a column too.
				n = stmt.Name{Value: fmt.Sprint("result ", o.Result)}
			}
		}
		if o.Expression.Present() || n.Value == "" {
			continue
		}
		if seen[n.Fold()] {
			return []string{fmt.Sprintf("s4ql: not supported: column named twice in ORDER BY (at offset %v)", o.Name.Offset)}
		}
		seen[n.Fold()] = true
	}
	return nil
}

// reads reports whether the select q reads the table of the name.
func reads(q stmt.Select, table stmt.Name) bool {
	return q.Table.Fold() == table.Fold() || slices.ContainsFunc(q.Joins, func(j stmt.Join) bool { return j.Table.Fold() == table.Fold() })
}

// outsideNames gives the names of the subquery q that none of its tables has, and that are no alias of its list where
// one can stand.
func outsideNames(q stmt.Select, columnsOf func(name string) (string, []TableColumn)) []stmt.Name {
	own := []scoped{scopeOf(q.Table, q.Alias, columnsOf)}
	for _, j := range q.Joins {
		own = append(own, scopeOf(j.Table, j.Alias, columnsOf))
	}
	var outside []stmt.Name
	q.Subqueries = nil
	aliases := aliasesOf(&q)
	eachColumnName(reflect.ValueOf(&q).Elem(), func(n *stmt.Name) {
		if n.Qualifier == "" && aliases[n.Fold()] {
			return
		}
		if !slices.ContainsFunc(own, func(t scoped) bool { return t.has(*n) }) {
			outside = append(outside, *n)
		}
	})
	return outside
}

// scopeOf the table with the alias, which can have no name.
func scopeOf(table, alias stmt.Name, columnsOf func(name string) (string, []TableColumn)) scoped {
	shown, columns := columnsOf(table.Value)
	t := scoped{name: table.Value, shown: shown, columns: columns}
	if alias.Raw != "" {
		t.name, t.shown = alias.Value, alias.Value
	}
	return t
}

// stored gives the name of the table as the database stores it.
func stored(table stmt.Name, columnsOf func(name string) (string, []TableColumn)) string {
	name, _ := columnsOf(table.Value)
	return name
}

// has reports whether n names a column of the table t.
func (t scoped) has(n stmt.Name) bool {
	return (n.Qualifier == "" || !t.plain && (stmt.Name{Value: n.Qualifier}).Fold() == (stmt.Name{Value: t.name}).Fold()) && ColumnOf(t.columns, n) >= 0
}

// columnsIn the tables, each named as [scoped.column] says.
func columnsIn(tables []scoped) []TableColumn {
	var all []TableColumn
	for _, t := range tables {
		for _, c := range t.columns {
			c.Name = t.column(c)
			all = append(all, c)
		}
	}
	return all
}

// deepen makes what v holds its own, down to its exported fields.
func deepen(v reflect.Value) {
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Field(i).CanSet() {
				deepen(v.Field(i))
			}
		}
	case reflect.Slice:
		if v.IsNil() {
			return
		}
		own := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		reflect.Copy(own, v)
		v.Set(own)
		for i := range v.Len() {
			deepen(v.Index(i))
		}
	case reflect.Pointer:
		if v.IsNil() {
			return
		}
		own := reflect.New(v.Type().Elem())
		own.Elem().Set(v.Elem())
		v.Set(own)
		deepen(own.Elem())
	}
}

// eachColumnName calls f with every name in v that can be one of a column.
func eachColumnName(v reflect.Value, f func(n *stmt.Name)) {
	switch v.Kind() {
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[stmt.Name]() {
			if n := v.Addr().Interface().(*stmt.Name); n.Raw != "" {
				f(n)
			}
			return
		}
		for i := range v.NumField() {
			switch v.Type().Field(i).Name {
			case "Table", "Alias", "StarTable", "Name":
				if v.Type() != reflect.TypeFor[stmt.OrderColumn]() {
					continue
				}
			}
			if v.Field(i).CanSet() {
				eachColumnName(v.Field(i), f)
			}
		}
	case reflect.Slice:
		for i := range v.Len() {
			eachColumnName(v.Index(i), f)
		}
	case reflect.Pointer:
		if !v.IsNil() {
			eachColumnName(v.Elem(), f)
		}
	}
}
