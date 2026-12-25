package stmttest

import (
	"fmt"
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
		for i, reason := range []string{jsondoctest.ReasonJSON5, jsondoctest.ReasonDuplicate, jsondoctest.ReasonSurrogate, jsondoctest.ReasonNUL} {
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
	bound := slices.Concat(docArgs, docArgs, pathArgs)
	if n.Function == stmt.FuncCastInteger {
		bound = slices.Concat(bound, valueArgs)
	}
	// SQLite fails for a text that is no JSON, which another row than the one of the error can have.
	of := func(condition string) string {
		return "case when json_valid(" + doc + ", 2) then " + condition + " end"
	}
	quirks := []quirk{{of(other), bound, expr.ErrJSONType}}
	switch bound := slices.Concat(docArgs, valueArgs); n.Function {
	case stmt.FuncCastReal:
		quirks = append(quirks, quirk{of(value + " in (9e999, -9e999)"), bound, expr.ErrNotFinite})
	case stmt.FuncCastText:
		quirks = append(quirks, quirk{of("instr(cast(" + value + " as blob), x'00') > 0"), bound, expr.ErrInvalidText})
	}
	return quirks
}

// RowFailure judges the evaluation error got of the select, the update, or the delete s of one table, with the
// arguments args, by its operator, as [JoinFailure] does: SQLite's result of it must show the error for some row
// of the table, whatever the other conditions say of that row, or, without a column, for its one value. It
// gives what is wrong, or "". An operator of RETURNING or of a subquery is none that it takes.
func RowFailure(s stmt.Statement, args []any, got *expr.Error, rows func(src string, args []any) bool) string {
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
	where, _ := whereOf(s)
	walk(where)
	at := false
	for _, root := range roots {
		for _, n := range Operators(root) {
			if n.Span.Start != got.Span.Start || n.Kind != got.Op || n.Function != got.Function {
				continue
			}
			at = true
			condition, bound := Quirk(n, got.Kind, args)
			reached, reachedArgs := ComputedWhere(root, n, args)
			from := ""
			if root.PerRow() {
				from = " from " + Quote(tableOf(s).Value)
			}
			if rows("select 1"+from+" where "+condition+reached+" limit 1", slices.Concat(bound, reachedArgs)) {
				return ""
			}
		}
	}
	if !at {
		return "an error at no operator of the statement"
	}
	return "an error that SQLite's result of its operator shows for no row"
}

// JoinFailure judges by the operators and the calls of the join s, of two tables of the columns of tables, whether the
// answer to it with the arguments args can have the evaluation error got, or, for nil, none, and gives what is
// wrong, or "". SQLite's result of the operator of an error must show it for a row of the join in the select
// list, and in a condition for some pair of rows, or a row alone. Without an error, unless a LIMIT ends the rows, no such operator may show one of the select list for a
// row of the join, of the first condition of WHERE for a pair that ON takes, or of the second of ON
// for a pair that the first takes and WHERE keeps. rows reports whether SQLite gives a row for a query.
func JoinFailure(s *stmt.Select, tables []JoinTable, args []any, got *expr.Error, rows func(src string, args []any) bool) string {
	names := []string{s.Alias.Value, s.Joins[0].Alias.Value}
	of := func(i int, name stmt.Name) (read, none string) {
		var columns, nulls []string
		for _, c := range tables[i].Columns {
			columns, nulls = append(columns, Quote(c.Name)+" as "+Quote(names[i]+"."+c.Name)), append(nulls, "null")
		}
		read = "select " + strings.Join(columns, ", ") + " from " + Quote(name.Value)
		return read, read + " union all select " + strings.Join(nulls, ", ")
	}
	left, _ := of(0, s.Table)
	right, orNone := of(1, s.Joins[0].Table)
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
					from := ""
					siteArgs := []any(nil)
					switch {
					case !root.PerRow():
						// An expression without a column is computed before any row.
						from = " where "
					case site.result:
						from, siteArgs = site.from+site.where+" and ", site.args
						if site.where == "" {
							from = site.from + " where "
						}
					default:
						from = " from (" + left + ") join (" + orNone + ") where "
					}
					if rows("select 1"+from+condition+reached+" limit 1", slices.Concat(siteArgs, bound, reachedArgs)) {
						return ""
					}
					continue
				}
				src := "select 1" + site.from
				if site.where == "" {
					src += " where "
				} else {
					src += site.where + " and "
				}
				if rows(src+condition+reached+" limit 1", slices.Concat(site.args, bound, reachedArgs)) {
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
