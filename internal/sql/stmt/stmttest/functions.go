package stmttest

import (
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// The rules of the tests for the functions of [stmt.Function.Computes], among them CAST: the types of
// their values, the refusals of their arguments, and where they fail, as conditions in SQL.

// hasComputed reports whether a node of e is a call of a function of [stmt.Function.Computes].
func hasComputed(e stmt.Expression) bool {
	return e.Function.Computes() || slices.ContainsFunc(e.Operands, hasComputed)
}

// hasAbs reports whether a node of e is a call of abs.
func hasAbs(e stmt.Expression) bool {
	return e.Function == stmt.FuncAbs || slices.ContainsFunc(e.Operands, hasAbs)
}

// typedBySets reports whether the types of e are those of [choices]: whether it has a CASE, a function
// that gives one of its arguments, or a function of [stmt.Function.Computes].
func typedBySets(e stmt.Expression) bool {
	return hasChoice(e) || hasComputed(e)
}

// resultTypes of a function of [stmt.Function.Computes], or none where they are those of its first argument.
func resultTypes(f stmt.Function) typeSet {
	return map[stmt.Type]typeSet{stmt.TypeInteger: typeInteger, stmt.TypeReal: typeReal, stmt.TypeText: typeText, stmt.TypeBlob: typeBlob}[f.Result()]
}

// computed is [choices.kinds] of a call of a function of [stmt.Function.Computes].
func (k *choices) computed(e stmt.Expression) (set typeSet, null bool) {
	for i, o := range e.Operands {
		s, n := k.kinds(o)
		null = null || n && e.Function.GivesNull(i)
		if i == 0 {
			set = s
		}
	}
	if result := resultTypes(e.Function); result != 0 {
		set = result
	}
	if set == 0 && e.Function == stmt.FuncAbs {
		set = typeArithmetic
	}
	return set, null
}

// extreme is [choices.kinds] of a call of min or max, which is NULL where one of its arguments is.
func (k *choices) extreme(e stmt.Expression) (set typeSet, null bool) {
	for _, o := range e.Operands {
		s, n := k.kinds(o)
		set, null = set|s, null || n
	}
	if set&typeNumber != 0 {
		set &^= typeArithmetic
	}
	return set, null
}

// computedRefusals gives the refusals of the call e itself, in the place p, and sets the places of its
// arguments in of.
func (k *choices) computedRefusals(e stmt.Expression, p choicePlace, of []choicePlace) []string {
	var refusals []string
	name := "in a call of " + e.Function.String()
	for i, o := range e.Operands {
		at := choicePlace{name: name}
		switch e.Function.Argument(i) {
		case stmt.ArgText:
			at.takes, at.advice = typeText, "; write CAST(... AS TEXT)"
		case stmt.ArgTextOrBlob:
			at.takes, at.advice = typeText|typeBlob, "; write CAST(... AS TEXT)"
		case stmt.ArgInteger:
			at.takes, at.advice = typeInteger, "; write CAST(... AS INTEGER)"
		case stmt.ArgNumber:
			at.takes, at.advice = typeNumber, "; write CAST(... AS REAL)"
		default:
			at = placeOf("")
		}
		if set, _ := k.kinds(o); at.takes == typeInteger && (o.Function.Computes() || o.Chooses()) && set&typeReal != 0 {
			// The evaluator refuses the value of the whole argument.
			refusals = append(refusals, fmt.Sprintf("s4ql: not supported: real %v%v (at offset %v)", name, at.advice, o.Span.Start))
		}
		of[i] = at
	}
	if resultTypes(e.Function) == 0 && e.Function != stmt.FuncAbs && p.takes&typeBlob == 0 {
		if set, _ := k.kinds(e.Operands[0]); set&typeBlob != 0 {
			refusals = append(refusals, fmt.Sprintf("s4ql: not supported: blob %v%v (at offset %v)", p.name, p.advice, e.Span.Start))
		}
	}
	if e.Function == stmt.FuncInstr {
		x, _ := k.kinds(e.Operands[0])
		y, _ := k.kinds(e.Operands[1])
		if x|y == typeText|typeBlob {
			refusals = append(refusals, fmt.Sprintf("s4ql: not supported: text and a blob in a call of instr; write CAST(... AS TEXT) for the blob (at offset %v)", e.Span.Start))
		}
	}
	return refusals
}

// extremeRefusals gives the refusal of the first argument of the call e of min or max that does not
// compare with those before it, or none.
func (k *choices) extremeRefusals(e stmt.Expression) []string {
	refuse := func(format string, args ...any) []string {
		return []string{"s4ql: not supported: " + fmt.Sprintf(format, args...) + fmt.Sprintf(" (at offset %v)", e.Span.Start)}
	}
	before, named := typeSet(0), "NULL"
	for _, o := range e.Operands {
		name, set := k.sort(o)
		if set&(set-1) != 0 {
			if name == "" {
				name = "values of several types"
			}
			return refuse("%v in a call of %v%v", name, e.Function, expr.OneType)
		}
		numbers := typeNumber | typeArithmetic
		switch {
		case set == 0 || set == before:
			continue
		case before == 0:
		case (before|set)&typeArithmetic != 0 && (before|set)&^numbers == 0:
			if set == typeArithmetic {
				continue
			}
		default:
			return refuse("%v compared with %v in a call of %v; write every argument with one type, such as 0.0 instead of 0 beside a real", named, name, e.Function)
		}
		before, named = set, name
	}
	return nil
}

// quirk of a call: a condition in SQL that is true where s4ql gives an error of the kind and SQLite a value,
// and the arguments of its parameters.
type quirk struct {
	condition string
	bound     []any
	kind      error
}

// functionQuirks of the call n, with the arguments args, in the order in which they are found, or none for a
// function that has none.
func functionQuirks(n stmt.Expression, args []any) []quirk {
	if readsJSON(n) {
		return jsonQuirks(n, args)
	}
	if condition, bound, kind := functionQuirk(n, args); kind != nil {
		return []quirk{{condition, bound, kind}}
	}
	return nil
}

// functionQuirk is [functionQuirks] of a function that does not read JSON, or a nil kind.
func functionQuirk(n stmt.Expression, args []any) (string, []any, error) {
	switch n.Function {
	case stmt.FuncCastReal:
		text, bound := ExpressionText(n, args)
		return text + " in (9e999, -9e999)", bound, expr.ErrNotFinite
	case stmt.FuncCastText:
		text, bound := ExpressionText(n.Operands[0], args)
		return "typeof(" + text + ") = 'blob' and " + invalidText(text), slices.Concat(bound, bound, bound), expr.ErrInvalidText
	case stmt.FuncChar:
		var codes []string
		var bound []any
		for _, o := range n.Operands {
			text, textArgs := ExpressionText(o, args)
			// SQLite reads NULL as 0, and writes a surrogate as it is.
			codes, bound = append(codes, "coalesce("+text+", 0) in (0) or "+text+" between 55296 and 57343"), slices.Concat(bound, textArgs, textArgs)
		}
		return strings.Join(codes, " or "), bound, expr.ErrInvalidText
	}
	return "", nil, nil
}

// invalidText is a condition in SQL that is true where the bytes of the blob x, an expression that it
// has twice, are not valid UTF-8 or have a NUL: where the characters that SQLite reads from them, each
// written again, are not the same bytes.
func invalidText(x string) string {
	return "(instr(" + x + ", x'00') > 0 or (with recursive stmttest_c(i, v, t) as (select 1, '', cast(" + x + " as text) union all select i + 1, v || char(unicode(substr(t, i, 1))), t from stmttest_c where i <= length(t))" +
		" select v is not t from stmttest_c order by i desc limit 1))"
}

// functionTooLong is [walk.tooLong] of the call n of a function of [stmt.Function.Computes], or of min or
// max, whose value is no longer than an argument.
func functionTooLong(n stmt.Expression, limit string, args []any) (string, []any) {
	texts, bounds := make([]string, len(n.Operands)), make([][]any, len(n.Operands))
	for i, o := range n.Operands {
		texts[i], bounds[i] = ExpressionText(o, args)
	}
	bytes := func(text string) string { return "length(cast((" + text + ") as blob))" }
	switch n.Function {
	case stmt.FuncUpper:
		return bytes(texts[0]) + " + 1 > " + limit, bounds[0]
	case stmt.FuncTrim, stmt.FuncLtrim, stmt.FuncRtrim:
		if len(texts) > 1 {
			// SQLite allocates 12 bytes for each character of the set.
			return texts[0] + " is not null and 12 * length(" + texts[1] + ") > " + limit, slices.Concat(bounds...)
		}
	case stmt.FuncReplace:
		s, pattern, with := texts[0], texts[1], texts[2]
		grown := "(" + bytes(with) + " - " + bytes(pattern) + ")"
		found := "((" + bytes(s) + " - " + bytes("replace("+s+", "+pattern+", '')") + ") / " + bytes(pattern) + ")"
		return "case when " + pattern + " is null or " + pattern + " = '' or " + with + " is null then 0 when " + bytes(s) + " + 1 > " + limit + " then 1 when " + grown + " > 0 then " + bytes(s) + " + " + found + " * " + grown + " > " + limit + " else 0 end",
			slices.Concat(bounds[1], bounds[1], bounds[2], bounds[0], bounds[2], bounds[1], bounds[0], bounds[0], bounds[0], bounds[1], bounds[1], bounds[2], bounds[1])
	case stmt.FuncChar:
		var terms []string
		for _, text := range texts {
			terms = append(terms, bytes("char("+text+")"))
		}
		return strings.Join(terms, " + ") + " > " + limit, slices.Concat(bounds...)
	}
	return "", nil
}

// cannotFail reports whether the function f of [stmt.Function.Computes] gives no error of
// s4ql's own, and takes no value and gives none that a [JoinModel] does not have. A text that is too
// long, and abs of the smallest integer, fail in SQLite too.
func cannotFail(f stmt.Function) bool {
	switch f {
	case stmt.FuncChar, stmt.FuncCastReal, stmt.FuncCastBlob, stmt.FuncCastText, stmt.FuncRound, stmt.FuncJSON, stmt.FuncJSONValue:
		return false
	}
	return f.Computes()
}
