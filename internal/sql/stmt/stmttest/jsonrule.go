package stmttest

import (
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/jsondoc/jsondoctest"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// The rules of the tests for -> and ->>: where s4ql gives an error and SQLite a value, as conditions in SQL.

// JSONKinds are the kinds of the evaluation errors of -> and ->> alone, where SQLite gives a value. A text that
// is no JSON for SQLite either fails in every query that reads it, as abs of the smallest integer does.
var JSONKinds = []error{expr.ErrJSON5, expr.ErrJSONDuplicate, expr.ErrJSONSurrogate, expr.ErrJSONName, expr.ErrJSONType}

// readsJSON reports whether e is a -> or a ->>, or a CAST of a ->>.
func readsJSON(e stmt.Expression) bool {
	return e.Function.ReadsJSON() || castsJSON(e)
}

// castsJSON reports whether e is a CAST of a ->>.
func castsJSON(e stmt.Expression) bool {
	return e.Function.Cast() != 0 && e.Operands[0].Function == stmt.FuncJSONValue
}

// hasJSON reports whether a node of e is a -> or a ->>.
func hasJSON(e stmt.Expression) bool {
	return e.Function.ReadsJSON() || slices.ContainsFunc(e.Operands, hasJSON)
}

// jsonQuirks is [functionQuirks] of n, one of [readsJSON], whose document SQLite judges, and the type of whose
// value it names. The kind [expr.ErrJSONMalformed] comes first, for a document that SQLite fails for.
func jsonQuirks(n stmt.Expression, args []any) []quirk {
	if n.Function.ReadsJSON() {
		doc, bound := ExpressionText(n.Operands[0], args)
		quirks := []quirk{{jsondoctest.Reason(doc) + " = '" + jsondoctest.ReasonMalformed + "'", bound, expr.ErrJSONMalformed}}
		for i, reason := range jsonReasons {
			quirks = append(quirks, quirk{jsondoctest.Reason(doc) + " = '" + reason + "'", bound, JSONKinds[i]})
		}
		return quirks
	}
	field := n.Operands[0]
	doc, docArgs := ExpressionText(field.Operands[0], args)
	path, pathArgs := ExpressionText(field.Operands[1], args)
	value, valueArgs := ExpressionText(field, args)
	typ := "json_type(" + doc + ", " + path + ")"
	other := map[stmt.Type]string{
		stmt.TypeInteger: typ + " not in ('integer', 'true', 'false', 'null') or typeof(" + value + ") = 'real'",
		stmt.TypeReal:    typ + " not in ('integer', 'real', 'null')",
		stmt.TypeText:    typ + " not in ('text', 'null')",
	}[n.Function.Cast()]
	bound := slices.Concat(docArgs, pathArgs)
	if n.Function == stmt.FuncCastInteger {
		bound = slices.Concat(bound, valueArgs)
	}
	var quirks []quirk
	add := func(condition string, bound []any, kind error) {
		// The error of a document comes before that of a value in it.
		condition = "case when " + jsondoctest.Reason(doc) + " is null then " + condition + " end"
		quirks = append(quirks, quirk{condition, slices.Concat(docArgs, bound), kind})
	}
	add(other, bound, expr.ErrJSONType)
	switch n.Function {
	case stmt.FuncCastReal:
		add(value+" in (9e999, -9e999)", valueArgs, expr.ErrNotFinite)
	case stmt.FuncCastText:
		add("instr(cast("+value+" as blob), x'00') > 0", valueArgs, expr.ErrInvalidText)
	}
	return quirks
}

// jsonReasons are the reasons of the kinds of [JSONKinds] that a document has.
var jsonReasons = []string{jsondoctest.ReasonJSON5, jsondoctest.ReasonDuplicate, jsondoctest.ReasonSurrogate, jsondoctest.ReasonNUL}

// documentCode is the text of [walk.quirkCode] of a -> or a ->> of the document doc, which asks for its reason once.
func documentCode(doc string) string {
	text := fmt.Sprintf("case %v when '%v' then %v", jsondoctest.Reason(doc), jsondoctest.ReasonMalformed, malformedCode)
	for i, reason := range jsonReasons {
		text += fmt.Sprintf(" when '%v' then %v", reason, kindCode(JSONKinds[i]))
	}
	return text + " end"
}

// foundText is a text of SQL for what a CAST by the function f finds in the document doc at the path, where it takes
// none of it, as s4ql names it: "a string at $.a".
func foundText(f stmt.Function, doc, path string) string {
	integer := "an integer"
	if f == stmt.FuncCastInteger {
		integer += " beyond 64 bits"
	}
	return fmt.Sprintf("case json_type((%[1]v), (%[2]v)) when 'object' then 'an object' when 'array' then 'an array' when 'text' then 'a string' when 'integer' then '%[3]v' when 'real' then 'a real' else 'a boolean' end || ' at ' || (%[2]v)", doc, path, integer)
}

// castEnd is what stands behind [foundText] in the message of an error of a CAST by the function f at the offset.
func castEnd(f stmt.Function, offset int) string {
	takes := map[stmt.Function]string{
		stmt.FuncCastInteger: "INTEGER, which takes a number of 64 bits without a fraction or an exponent, or a boolean",
		stmt.FuncCastReal:    "REAL, which takes a number",
		stmt.FuncCastText:    "TEXT, which takes a string",
	}[f]
	return fmt.Sprintf(" in a CAST to %v (at offset %v)", takes, offset)
}

// StandIn changes s for a model that holds no operator of JSON and no real, and says what s4ql refuses by the names
// and the keys: another expression of the same type and of the same columns stands for each -> and ->> and for each
// CAST of one, and an integer for each literal that is a real.
func StandIn(s stmt.Statement) {
	eachField(reflect.ValueOf(s), func(v any) {
		switch v := v.(type) {
		case *stmt.Value:
			if _, ok := (*v).(stmt.Real); ok {
				*v = stmt.Integer(1)
			}
		case *stmt.Expression:
			switch {
			case v.Function.ReadsJSON():
				*v = stmt.Expression{Kind: stmt.ExprConcat, Operands: v.Operands, Span: v.Span}
			case v.Function == stmt.FuncCastText && v.Operands[0].Kind == stmt.ExprConcat:
				*v = v.Operands[0]
			case (v.Function == stmt.FuncCastInteger || v.Function == stmt.FuncCastReal) && v.Operands[0].Kind == stmt.ExprConcat:
				v.Function = stmt.FuncLength
			}
		}
	})
}

// eachField calls f with a pointer to each field and element in v, for what it holds first.
func eachField(v reflect.Value, f func(v any)) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			eachField(v.Elem(), f)
		}
	case reflect.Slice:
		for i := range v.Len() {
			eachField(v.Index(i), f)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				eachField(v.Field(i), f)
			}
		}
	}
	if v.CanAddr() {
		f(v.Addr().Interface())
	}
}

// Finds reports whether SQLite gives a row for a query with its arguments, and whether it fails for a text that is no
// JSON, before or after that row.
type Finds func(src string, args []any) (found, malformed bool)

// RowFailure judges the evaluation error got of the select, the update, or the delete s of one table, with the
// arguments args, by its operator, as [JoinFailure] does: SQLite's result of it must show the error for a row
// that WHERE holds for in the select list and in SET, and that a LIMIT leaves, but for what ORDER BY orders by, and in WHERE for some row of the table, whatever the other
// conditions say of that row, or, without a column, for its one value. Where another row has a text that is no JSON,
// which fails WHERE in SQLite, any row of the table will do. It gives what is wrong, or "". An operator of
// RETURNING or of a subquery is none that it takes.
func RowFailure(s stmt.Statement, args []any, got *expr.Error, finds Finds) string {
	var roots []stmt.Expression
	switch s := s.(type) {
	case *stmt.Select:
		for _, r := range s.Results {
			roots = append(roots, r.Value.Expression)
		}
	case *stmt.Update:
		for _, a := range s.Set {
			roots = append(roots, a.Value.Expression)
		}
	}
	var walk func(where []stmt.Condition)
	walk = func(where []stmt.Condition) {
		for _, c := range where {
			roots = append(append(roots, sidesOf(c)...), c.Tested.Expression)
			for _, side := range c.Sides {
				walk(side)
			}
		}
	}
	where, subs := whereOf(s)
	// The first roots are those that WHERE decides the rows of.
	decided := len(roots)
	walk(where)
	held, heldArgs := whereText(where, subs, args)
	// The select list of a table is computed for a row alone, also a constant.
	sel, listed := s.(*stmt.Select)
	listed = listed && sel.HasTable()
	left, leftArgs := held, heldArgs
	if listed {
		left, leftArgs = limitedKeys(sel, held, heldArgs, args)
	}
	at := false
	for i, root := range roots {
		for _, n := range Operators(root) {
			if n.Span.Start != got.Span.Start || n.Kind != got.Op || n.Function != got.Function {
				continue
			}
			at = true
			condition, bound := Quirk(n, got.Kind, args)
			reached, reachedArgs := ComputedWhere(root, n, args)
			condition, bound = condition+reached, slices.Concat(bound, reachedArgs)
			from := ""
			if root.PerRow() || listed && i < decided {
				from = " from " + Quote(tableOf(s).Value)
			}
			held, heldArgs := held, heldArgs
			if !listed || !slices.ContainsFunc(sel.OrderBy, func(c stmt.OrderColumn) bool { return c.Result == i+1 }) {
				held, heldArgs = left, leftArgs
			}
			if i < decided && from != "" && held != "" {
				found, malformed := finds("select 1"+from+held+" and "+condition+" limit 1", slices.Concat(heldArgs, bound))
				if found {
					return ""
				}
				if !malformed {
					continue
				}
			}
			if found, _ := finds("select 1"+from+" where "+condition+" limit 1", bound); found {
				return ""
			}
		}
	}
	if !at {
		return "an error at no operator of the statement"
	}
	return "an error that SQLite's result of its operator shows for no row"
}

// limitedKeys gives the condition, after " where ", that the row of the table docs is one that the LIMIT of the
// select s, with the arguments args, leaves of those that the condition held takes, and its arguments, or held and its
// arguments heldArgs where s has no LIMIT of a number of rows in the order of columns of the table and of results.
func limitedKeys(s *stmt.Select, held string, heldArgs, args []any) (string, []any) {
	limit, ok := s.Limit.Value.(stmt.Integer)
	if !ok || s.OrderBy == nil || s.Distinct || len(s.GroupBy) > 0 {
		return held, heldArgs
	}
	var terms []string
	bound := slices.Clone(heldArgs)
	for _, c := range s.OrderBy {
		term := Quote(c.Name.Value)
		switch {
		case c.Expression.Present() || c.Group > 0 || c.Position != 0:
			return held, heldArgs
		case c.Result > 0:
			var termArgs []any
			term, termArgs = ExpressionText(s.Results[c.Result-1].Value.Expression, args)
			bound = append(bound, termArgs...)
		}
		terms = append(terms, term+map[bool]string{true: " desc", false: ""}[c.Descending])
	}
	return fmt.Sprintf(" where k in (select k from docs%v order by %v limit %v)", held, strings.Join(terms, ", "), limit), bound
}

// JoinFailure judges by the operators and the calls of the join s, of two tables of the columns of tables, whether the
// answer to it with the arguments args can have the evaluation error got, or, for nil, none, and gives what is
// wrong, or "". SQLite's result of the operator of an error must show it for a row of the join in the select
// list, and in a condition for a pair of rows that the first condition of ON takes, or a row of the first
// table alone; in ON of a left join for such a pair, and in its WHERE for a row of the join. Without an error,
// unless a LIMIT ends the rows, no such operator may show one of the select list for a row of the join, of the first condition of WHERE for a pair that ON takes, or of the second of ON
// for a pair that the first takes and WHERE keeps. Where a text that is no JSON fails the conditions in SQLite, such
// a pair will do for the select list too.
func JoinFailure(s *stmt.Select, tables []JoinTable, args []any, got *expr.Error, finds Finds) string {
	names := []string{s.Alias.Value, s.Joins[0].Alias.Value}
	of := func(i int, name stmt.Name) (read, nothing string) {
		var columns, nulls []string
		for _, c := range tables[i].Columns {
			as := " as " + Quote(names[i]+"."+c.Name)
			columns, nulls = append(columns, Quote(c.Name)+as), append(nulls, "null"+as)
		}
		read = "select " + strings.Join(columns, ", ") + " from " + Quote(name.Value)
		return read, "select " + strings.Join(nulls, ", ")
	}
	left, _ := of(0, s.Table)
	right, nothing := of(1, s.Joins[0].Table)
	on, onArgs := whereText(qualified(s.Joins[0].On), nil, args)
	key, keyArgs := whereText(qualified(s.Joins[0].On[:1]), nil, args)
	where, whereArgs := whereText(qualified(s.Where), nil, args)
	joined := " from (" + left + ") " + map[bool]string{true: "left ", false: ""}[s.Joins[0].Left] + "join (" + right + ") on " + strings.TrimPrefix(on, " where ")
	pairs := " from (" + left + ") join (" + right + ") on " + strings.TrimPrefix(key, " where ")
	type site struct {
		root  stmt.Expression
		from  string
		where string
		args  []any
		// result is set for one of the select list.
		result bool
	}
	var sites []site
	for _, r := range s.Results {
		sites = append(sites, site{r.Value.Expression, joined, where, slices.Concat(onArgs, whereArgs), true})
	}
	sides := func(c stmt.Condition) []stmt.Expression { return append(sidesOf(c), c.Tested.Expression) }
	for i, c := range s.Where {
		for _, e := range sides(c) {
			if i == 0 || got != nil {
				sites = append(sites, site{e, joined, "", onArgs, false})
			}
		}
	}
	for i, c := range s.Joins[0].On {
		for _, e := range sides(c) {
			if i == 1 || got != nil {
				sites = append(sites, site{e, pairs, where, slices.Concat(keyArgs, whereArgs), false})
			}
		}
	}
	at := false
	for _, site := range sites {
		root := qualifiedExpression(site.root)
		for _, n := range Operators(root) {
			if got != nil && (n.Span.Start != got.Span.Start || n.Kind != got.Op || n.Function != got.Function) {
				continue
			}
			at = true
			for _, kind := range KindsOf(n) {
				if got != nil && kind != got.Kind || got == nil && s.Limited() {
					continue
				}
				condition, bound := Quirk(n, kind, args)
				if condition == "0" {
					continue
				}
				reached, reachedArgs := ComputedWhere(root, n, args)
				if got != nil {
					condition, bound := condition+reached+" limit 1", slices.Concat(bound, reachedArgs)
					if !root.PerRow() && !site.result {
						// A condition without a column is computed before any row.
						if found, _ := finds("select 1 where "+condition, bound); found {
							return ""
						}
						continue
					}
					// The engine can test a condition of a row of the first table before it looks for one of the second.
					type query struct {
						from string
						args []any
					}
					alone, looked := query{" from (" + left + ") join (" + nothing + ") where ", nil}, query{pairs + " where ", keyArgs}
					var queries []query
					switch {
					case site.result && site.where != "":
						queries = []query{{site.from + site.where + " and ", site.args}}
					case site.result:
						queries = []query{{site.from + " where ", site.args}}
					case !s.Joins[0].Left:
						// ON and WHERE of an inner join are conditions alike, tested in any order.
						queries = []query{looked, alone}
					case site.from == joined:
						queries = []query{{site.from + " where ", site.args}, alone}
					default:
						queries = []query{looked}
					}
					for i := 0; i < len(queries); i++ {
						q := queries[i]
						found, malformed := finds("select 1"+q.from+condition, slices.Concat(q.args, bound))
						if found {
							return ""
						}
						if i == 0 && malformed {
							queries = append(queries, looked, alone)
						}
					}
					continue
				}
				src := "select 1" + site.from
				if site.where == "" {
					src += " where "
				} else {
					src += site.where + " and "
				}
				if found, _ := finds(src+condition+reached+" limit 1", slices.Concat(site.args, bound, reachedArgs)); found {
					return fmt.Sprintf("an answer without an error, where SQLite shows %q of the %v at the offset %v for a row that computes it", kind, n.Kind, n.Span.Start)
				}
			}
		}
	}
	switch {
	case got == nil:
		return ""
	case !at:
		return "an error at no operator of the statement"
	}
	return "an error that SQLite's result of its operator shows for no pair of rows"
}

// qualified gives the conditions with the name x.c for each column c of the table x.
func qualified(where []stmt.Condition) []stmt.Condition {
	term := func(t stmt.Term) stmt.Term {
		t.Expression = qualifiedExpression(t.Expression)
		return t
	}
	var out []stmt.Condition
	for _, c := range where {
		c.Column, c.Expression, c.Tested, c.Value = qualifiedName(c.Column), qualifiedExpression(c.Expression), term(c.Tested), term(c.Value)
		c.List = slices.Clone(c.List)
		for i, t := range c.List {
			c.List[i] = term(t)
		}
		c.Sides = slices.Clone(c.Sides)
		for i, side := range c.Sides {
			c.Sides[i] = qualified(side)
		}
		out = append(out, c)
	}
	return out
}

func qualifiedExpression(e stmt.Expression) stmt.Expression {
	e.Column = qualifiedName(e.Column)
	e.Operands = slices.Clone(e.Operands)
	for i, o := range e.Operands {
		e.Operands[i] = qualifiedExpression(o)
	}
	return e
}

func qualifiedName(n stmt.Name) stmt.Name {
	if n.Qualifier != "" {
		n.Qualifier, n.Value = "", n.Qualifier+"."+n.Value
	}
	return n
}

// The messages of the errors of a document and of a value of another type, as [expr.Error] writes them.
var (
	documentPattern  = regexp.MustCompile(`^(s4ql: document .*) in (->>?) \(at offset (\d+)\)$`)
	jsonTypePattern  = regexp.MustCompile(`^s4ql: (?:an object|an array|a string|an integer|an integer beyond 64 bits|a real|a boolean) at \$(?s:.*) in a CAST to (INTEGER, which takes a number of 64 bits without a fraction or an exponent, or a boolean|REAL, which takes a number|TEXT, which takes a string) \(at offset (\d+)\)$`)
	functionsOfCasts = map[byte]stmt.Function{'I': stmt.FuncCastInteger, 'R': stmt.FuncCastReal, 'T': stmt.FuncCastText}
)

// jsonErrorOf is [EvaluationOf] of the message of an error of the kinds of [JSONKinds], or false.
func jsonErrorOf(message string) (*expr.Error, bool) {
	if m := documentPattern.FindStringSubmatch(message); m != nil {
		i := slices.IndexFunc(JSONKinds, func(k error) bool { return k.Error() == m[1] })
		offset, err := strconv.Atoi(m[3])
		if i < 0 || err != nil {
			return nil, false
		}
		f := map[string]stmt.Function{"->": stmt.FuncJSON, "->>": stmt.FuncJSONValue}[m[2]]
		return &expr.Error{Kind: JSONKinds[i], Op: stmt.ExprCall, Function: f, Span: stmt.Span{Start: offset}}, true
	}
	if m := jsonTypePattern.FindStringSubmatch(message); m != nil {
		offset, err := strconv.Atoi(m[2])
		return &expr.Error{Kind: expr.ErrJSONType, Op: stmt.ExprCall, Function: functionsOfCasts[m[1][0]], Span: stmt.Span{Start: offset}}, err == nil
	}
	return nil, false
}
