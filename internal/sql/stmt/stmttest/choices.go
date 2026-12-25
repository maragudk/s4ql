package stmttest

import (
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// The rules of the tests for CASE and the functions that give one of their arguments: the text of one for
// SQLite, the types of its values, and the refusals for them. SQLite computes no operand of these that
// s4ql does not, so a text of SQLite whose operators raise s4ql's errors has s4ql's laziness.

// hasChoice reports whether a node of e is a CASE or a function that gives one of its arguments.
func hasChoice(e stmt.Expression) bool {
	return e.Chooses() || slices.ContainsFunc(e.Operands, hasChoice)
}

// site of a choice: an expression of a statement, and the place that it stands in.
type choiceSite struct {
	place string
	root  stmt.Expression
}

// choiceSites of the statement s, outside its subqueries.
func choiceSites(s stmt.Statement) []choiceSite { return expressionSites(s, hasChoice) }

// expressionSites of the statement s, outside its subqueries, of the expressions that holds takes.
func expressionSites(s stmt.Statement, holds func(stmt.Expression) bool) []choiceSite {
	var sites []choiceSite
	add := func(place string, e stmt.Expression) {
		if holds(e) {
			sites = append(sites, choiceSite{place, e})
		}
	}
	where := func(place string, where []stmt.Condition) {
		for _, c := range where {
			add(place, c.Tested.Expression)
			for _, side := range sidesOf(c) {
				add(place, side)
			}
		}
	}
	set := func(place string, set []stmt.Assignment) {
		for _, a := range set {
			add(place, a.Value.Expression)
		}
	}
	switch s := s.(type) {
	case *stmt.Select:
		for _, r := range s.Results {
			add("the select list", r.Value.Expression)
		}
		where("ON", s.On())
		where("WHERE", s.Where)
		for _, g := range s.GroupBy {
			add("GROUP BY", g)
		}
		for _, h := range s.Having {
			add("HAVING", h)
		}
		for _, o := range s.OrderBy {
			e := o.Expression
			if o.Result > 0 {
				e = s.Results[o.Result-1].Value.Expression
			}
			add("ORDER BY", e)
		}
	case *stmt.Update:
		set("SET", s.Set)
		where("WHERE", s.Where)
	case *stmt.Delete:
		where("WHERE", s.Where)
	case *stmt.Insert:
		set("DO UPDATE", s.Conflict.Set)
		where("DO UPDATE", s.Conflict.Where)
	case *stmt.CreateTable:
		for _, c := range s.Columns {
			add("DEFAULT", c.Default.Expression)
		}
	}
	return sites
}

// CountChoices of the statement s, which ran without an error where at is -1, or failed with an error of
// the evaluator at the offset at: each form of a choice in each place, each - before one, and each term of
// GROUP BY in one, of the first, and of the second whether an operand failed that a choice took.
func CountChoices(s stmt.Statement, at int, count func(kind string)) {
	sites := choiceSites(s)
	if at >= 0 {
		for _, site := range sites {
			for _, n := range Operators(site.root) {
				if text, _ := ComputedWhere(site.root, n, make([]any, s.Parameters())); n.Span.Start == at && !n.Chooses() && text != "" {
					count("error in an operand that is taken")
					return
				}
			}
		}
		return
	}
	var forms func(place string, e stmt.Expression)
	forms = func(place string, e stmt.Expression) {
		if e.Kind == stmt.ExprAggregate {
			place = "an aggregate"
		}
		switch {
		case e.Kind == stmt.ExprCase:
			count("CASE in " + place)
		case e.Kind == stmt.ExprMatch:
			count("CASE of a value in " + place)
		case e.Chooses():
			count(e.Function.String() + " in " + place)
		}
		if e.Kind == stmt.ExprNegate && e.Operands[0].Chooses() {
			count("- before a choice")
		}
		for _, o := range e.Operands {
			if o.Group != 0 && (e.Chooses() || e.Kind == stmt.ExprAnd) {
				count("a term of GROUP BY in a choice")
			}
			forms(place, o)
		}
	}
	for _, site := range sites {
		forms(site.place, site.root)
	}
}

// UntakenFailures gives a query for each operator of the select, the update, or the delete s, of one
// table and without parameters, that a choice does not take for each row: it gives a row where SQLite
// shows a quirk of the operator for a row that the choice does not take it for.
func UntakenFailures(s stmt.Statement) []GroupRow {
	if s.Parameters() > 0 {
		return nil
	}
	var queries []GroupRow
	for _, site := range choiceSites(s) {
		if site.root.HasAggregate() {
			continue
		}
		for _, n := range Operators(site.root) {
			reached, reachedArgs := ComputedWhere(site.root, n, nil)
			if reached == "" {
				continue
			}
			for _, kind := range []error{expr.ErrDivisionByZero, expr.ErrOverflow} {
				if quirk, args := Quirk(n, kind, nil); quirk != "0" {
					queries = append(queries, GroupRow{SQL: "select 1 from " + Quote(tableOf(s).Value) + " where " + quirk + " and not (1" + reached + ") limit 1", Args: slices.Concat(args, reachedArgs)})
				}
			}
		}
	}
	return queries
}

// choiceText of e, which gives one of its operands, or is AND, with write for the text of an operand.
func choiceText(e stmt.Expression, write func(stmt.Expression) string) string {
	texts := make([]string, len(e.Operands))
	for i, o := range e.Operands {
		texts[i] = write(o)
	}
	switch e.Kind {
	case stmt.ExprAnd:
		return "(" + strings.Join(texts, " and ") + ")"
	case stmt.ExprCall:
		return e.Function.Call(strings.Join(texts, ", "))
	}
	text := "(case"
	if e.Kind == stmt.ExprMatch {
		text, texts = text+" "+texts[0], texts[1:]
	}
	for ; len(texts) > 1; texts = texts[2:] {
		text += " when " + texts[0] + " then " + texts[1]
	}
	if len(texts) == 1 {
		text += " else " + texts[0]
	}
	return text + " end)"
}

// typeSet is a set of the types of the values of an expression: none for one that is NULL alone.
type typeSet uint8

const (
	typeInteger typeSet = 1 << iota
	typeReal
	typeText
	typeBlob
	// typeArithmetic is arithmetic that an argument makes NULL for every row.
	typeArithmetic
)

const typeNumber = typeInteger | typeReal

func typesOf(class string) typeSet {
	return map[string]typeSet{"integer": typeInteger, "real": typeReal, "text": typeText, "blob": typeBlob, "integer or real": typeNumber}[class]
}

// class of the set, as a message that names an expression has it, and "null" for no value but NULL.
func (s typeSet) class() string {
	if s&typeArithmetic != 0 && s&(typeText|typeBlob) != 0 {
		return severalKinds
	}
	switch s &^ typeArithmetic {
	case 0:
		return "null"
	case typeInteger:
		return "integer"
	case typeReal:
		return "real"
	case typeText:
		return "text"
	case typeBlob:
		return "blob"
	case typeNumber:
		return "integer or real"
	}
	return severalKinds
}

// severalKinds is the class of values of several types that are not all numbers.
const severalKinds = "one of several"

// several reports whether the class is that of values of several types, which meets nothing.
func several(class string) bool {
	return class == "integer or real" || class == severalKinds
}

// oneType gives what the refusal of a class of several types says to write.
func oneType(classes ...string) string {
	if slices.ContainsFunc(classes, several) {
		return expr.OneType
	}
	return ""
}

// severalIn is the refusal of the expression e of several types in what orders or groups by it, or none.
func severalIn(what string, e stmt.Expression, columns []TableColumn, args []any) []string {
	if !typedBySets(e) {
		return nil
	}
	if class, _ := choiceClass(e, "", columns, args); !several(class) {
		return nil
	}
	return []string{fmt.Sprintf("s4ql: not supported: values of several types in %v%v (at offset %v)", what, expr.OneType, e.Span.Start)}
}

// choices holds the columns and the arguments of a statement for the types of its expressions.
type choices struct {
	columns []TableColumn
	args    []any
	// unknown is set where a column of the expression is none of columns.
	unknown bool
}

// kinds of the values of e, and whether an argument makes every one of them NULL.
func (k *choices) kinds(e stmt.Expression) (set typeSet, null bool) {
	switch {
	case e.Kind == stmt.ExprValue, e.Kind == stmt.ExprParameter:
		class := ArgumentClass(BoundValue(stmt.Term{Value: e.Value, Parameter: e.Parameter}, k.args))
		return typesOf(class), class == "null"
	case e.Kind == stmt.ExprColumn:
		i := ColumnOf(k.columns, e.Column)
		if i < 0 {
			k.unknown = true
			return 0, false
		}
		return typesOf(ColumnClass(k.columns[i].Type)), false
	case e.Kind == stmt.ExprAggregate:
		class, sort, _ := aggregateClass(e, k.columns, k.args)
		if sort == "arithmetic of NULL" {
			return typeArithmetic, true
		}
		return typesOf(class), class == "null"
	case e.Function.Computes():
		return k.computed(e)
	case e.Chooses():
		if e.Function == stmt.FuncMin || e.Function == stmt.FuncMax {
			return k.extreme(e)
		}
		null = true
		for _, i := range e.Choices() {
			s, n := k.kinds(e.Operands[i])
			set, null = set|s, null && n
		}
		if set&typeNumber != 0 {
			set &^= typeArithmetic
		}
		return set, null
	case currentClass(e) != "":
		return typesOf(currentClass(e)), false
	case e.Kind == stmt.ExprConcat, e.Kind == stmt.ExprCall:
		if e.Function == stmt.FuncRandomblob {
			return typeBlob, false
		}
		for _, o := range e.Operands {
			_, n := k.kinds(o)
			null = null || n && e.Function != stmt.FuncHex
		}
		return typeText, null
	case e.Kind == stmt.ExprCompare, e.Kind == stmt.ExprIsNull, e.Kind == stmt.ExprIn, e.Kind == stmt.ExprAnd:
		return typeInteger, false
	}
	real := false
	for _, o := range e.Operands {
		s, n := k.kinds(o)
		set, null, real = set|s, null || n, real || s == typeReal
	}
	switch {
	case null:
		return typeArithmetic, true
	case real:
		return typeReal, false
	}
	return set, false
}

// sort of the values of e, as the refusal of a comparison names it.
func (k *choices) sort(e stmt.Expression) (string, typeSet) {
	set, _ := k.kinds(e)
	return map[typeSet]string{0: "NULL", typeInteger: "an integer", typeReal: "a real", typeText: "text", typeBlob: "a blob",
		typeNumber: "integers and reals", typeArithmetic: "arithmetic of NULL"}[set], set
}

// unmet gives the refusal of the comparison of a and b at the offset, or nil for operands whose types
// meet.
func (k *choices) unmet(a, b stmt.Expression, offset int) []string {
	l, left := k.sort(a)
	r, right := k.sort(b)
	one := func(s typeSet) bool { return s&(s-1) == 0 }
	numbers := typeNumber | typeArithmetic
	switch {
	case k.unknown:
		return nil
	case !one(left) || !one(right):
	case left == 0, right == 0, left == right, (left|right)&typeArithmetic != 0 && (left|right)&^numbers == 0:
		return nil
	}
	named := func(s string) string {
		if s == "" {
			return "values of several types"
		}
		return s
	}
	advice := ""
	if !one(left) || !one(right) {
		advice = expr.OneType
	}
	return []string{fmt.Sprintf("s4ql: not supported: %v compared with %v%v (at offset %v)", named(l), named(r), advice, offset)}
}

// refusals of e, which stands in the place: "" where a value of every type may stand, or that of an
// operand as a message names it. They are those of each column, argument, and aggregate of a type that
// its place does not take, and of values of two types that are compared.
func (k *choices) refusals(e stmt.Expression, place string) []string {
	return k.refusalsAt(e, placeOf(place))
}

// choicePlace is a place of an expression: its name in a message, the types that it takes, and the advice
// of a refusal of another.
type choicePlace struct {
	name   string
	takes  typeSet
	advice string
}

// compared gives p for the values that a nullif, min, or max at p compares: a CAST of one alone would
// change what it compares as, so it goes around the call.
func (p choicePlace) compared() choicePlace {
	const around = " around the outermost min, max, or nullif in the argument"
	if p.advice != "" && !strings.HasSuffix(p.advice, around) {
		p.advice += around
	}
	return p
}

// placeOf the name of a place without an advice.
func placeOf(name string) choicePlace {
	return choicePlace{name: name, takes: map[string]typeSet{
		"in arithmetic":               typeNumber,
		"in a concatenation":          typeText,
		"in a call of lower":          typeText,
		"in a call of hex":            typeText | typeBlob,
		"in a call of strftime":       typeText,
		"as the length of randomblob": typeInteger,
		"":                            ^typeSet(0),
	}[name]}
}

// refusalsAt is [choices.refusals] of e in the place p.
func (k *choices) refusalsAt(e stmt.Expression, p choicePlace) []string {
	place, takes := p.name, p.takes
	refuse := func(format string, args ...any) []string {
		return []string{"s4ql: not supported: " + fmt.Sprintf(format, args...) + fmt.Sprintf("%v (at offset %v)", p.advice, e.Span.Start)}
	}
	switch e.Kind {
	case stmt.ExprValue:
		return nil
	case stmt.ExprCall:
		if currentClass(e) != "" {
			return nil
		}
	case stmt.ExprColumn:
		if set, _ := k.kinds(e); set&^takes != 0 {
			return refuse("column of type %v %v", k.columns[ColumnOf(k.columns, e.Column)].Type, place)
		}
		return nil
	case stmt.ExprParameter:
		if set, _ := k.kinds(e); set&^takes != 0 {
			return refuse("argument %v %v, which is %v", e.Parameter, place, map[typeSet]string{typeInteger: "an integer", typeReal: "a real", typeText: "text", typeBlob: "a blob"}[set])
		}
		return nil
	case stmt.ExprAggregate:
		class, _, refusals := aggregateClass(e, k.columns, k.args)
		if len(refusals) == 0 && typesOf(class)&^takes != 0 {
			return refuse("aggregate of type %v %v", class, place)
		}
		return refusals
	}
	of := make([]choicePlace, len(e.Operands))
	for i := range of {
		of[i] = placeOf("")
	}
	var refusals []string
	switch {
	case e.Function.Computes():
		refusals = k.computedRefusals(e, p, of)
	case e.Function == stmt.FuncMin || e.Function == stmt.FuncMax:
		for i := range of {
			of[i] = p.compared()
		}
		refusals = k.extremeRefusals(e)
	case e.Chooses():
		for _, i := range e.Choices() {
			of[i] = p
		}
		if e.Function == stmt.FuncNullif {
			of[0] = p.compared()
			refusals = k.unmet(e.Operands[0], e.Operands[1], e.Span.Start)
		}
		if e.Kind == stmt.ExprMatch {
			for i := 1; i+1 < len(e.Operands); i += 2 {
				refusals = append(refusals, k.unmet(e.Operands[0], e.Operands[i], e.Operands[i].Span.Start)...)
			}
		}
	case e.Kind == stmt.ExprCompare, e.Kind == stmt.ExprIn:
		for _, o := range e.Operands[1:] {
			refusals = append(refusals, k.unmet(e.Operands[0], o, e.Span.Start)...)
		}
	case e.Kind == stmt.ExprIsNull, e.Kind == stmt.ExprAnd:
	case e.Kind == stmt.ExprConcat:
		of[0], of[1] = placeOf("in a concatenation"), placeOf("in a concatenation")
	case e.Kind == stmt.ExprCall && e.Function == stmt.FuncRandomblob:
		of[0] = placeOf("as the length of randomblob")
	case e.Kind == stmt.ExprCall:
		of[0] = placeOf("in a call of " + e.Function.String())
	default:
		for i := range of {
			of[i] = placeOf("in arithmetic")
		}
		if set, _ := k.kinds(e); takes == typeInteger && set&typeReal != 0 {
			refusals = refuse("real %v", place)
		}
	}
	var within []string
	for i, o := range e.Operands {
		within = append(within, k.refusalsAt(o, of[i])...)
	}
	if e.Kind == stmt.ExprCompare || e.Kind == stmt.ExprIn {
		// The operands of a comparison have their types before they are compared.
		return append(within, refusals...)
	}
	return append(refusals, within...)
}

// choiceClass of the expression e, which has a node of [typedBySets], in the
// place, over the columns, with the arguments args: the class of its values, or "" with its refusals or
// for a column that is none of columns.
func choiceClass(e stmt.Expression, place string, columns []TableColumn, args []any) (string, []string) {
	k := &choices{columns: columns, args: args}
	set, _ := k.kinds(e)
	refusals := k.refusals(e, place)
	if k.unknown || len(refusals) > 0 {
		return "", refusals
	}
	return set.class(), nil
}

// arithmeticOf reports whether the values of e, of the class, meet numbers alone: of arithmetic, also
// where each is NULL.
func arithmeticOf(e stmt.Expression, class string) bool {
	if e.Chooses() {
		return class == "null" && slices.ContainsFunc(e.Choices(), func(i int) bool { return arithmeticOf(e.Operands[i], class) && len(e.Operands[i].Operands) > 0 })
	}
	return isArithmetic(e) || e.Function == stmt.FuncAbs && class == "null"
}

// Once reports whether the rule computes the operator n of the expression root once for the statement,
// before any row: where n has no column and no call of randomblob, and is not in an operand that root
// computes for some rows only.
func Once(root, n stmt.Expression) bool {
	if n.PerRow() {
		return false
	}
	for root.PerRow() || root.Kind == stmt.ExprAnd {
		i := slices.IndexFunc(root.Operands, func(o stmt.Expression) bool { return within(o, n) })
		if i < 0 || i >= root.Always() {
			return false
		}
		root = root.Operands[i]
	}
	return true
}

// within reports whether n is a node of e, by its place in the text.
func within(e, n stmt.Expression) bool {
	return e.Kind == n.Kind && e.Span == n.Span || slices.ContainsFunc(e.Operands, func(o stmt.Expression) bool { return within(o, n) })
}

// ComputedWhere gives a condition, after " and ", that SQLite makes true where root computes its operator n,
// with its arguments among args: what the CASE, the functions that give one of their arguments, and the
// AND above n decide before n. It is "" for an operator that root always computes.
func ComputedWhere(root, n stmt.Expression, args []any) (string, []any) {
	var text strings.Builder
	var bound []any
	require := func(format string, operands ...stmt.Expression) {
		var texts []any
		for _, o := range operands {
			t, a := ExpressionText(o, args)
			texts, bound = append(texts, t), append(bound, a...)
		}
		fmt.Fprintf(&text, " and "+format, texts...)
	}
	for root.Kind != n.Kind || root.Span != n.Span {
		at := slices.IndexFunc(root.Operands, func(o stmt.Expression) bool { return within(o, n) })
		if at < 0 {
			break
		}
		if at >= root.Always() {
			first := 0
			switch {
			case root.Kind == stmt.ExprAnd:
				for _, o := range root.Operands[:at] {
					require("(%v) is 1", o)
				}
			case root.Function == stmt.FuncCoalesce || root.Function == stmt.FuncIfnull:
				for _, o := range root.Operands[:at] {
					require("(%v) is null", o)
				}
			case root.Kind == stmt.ExprMatch:
				first = 1
				fallthrough
			default:
				holds := func(i int, how string) {
					if first == 1 {
						require("((%v) = (%v)) is "+how, root.Operands[0], root.Operands[i])
						return
					}
					require("(%v) is "+how, root.Operands[i])
				}
				for i := first; i < at; i += 2 {
					if i+1 == at {
						holds(i, "1")
					} else {
						holds(i, "not 1")
					}
				}
			}
		}
		root = root.Operands[at]
	}
	return text.String(), bound
}

// lazyOperators is [walk.operators] for a node e that does not compute all its operands: a CASE, a
// function that gives one of its arguments, or AND. It adds one WHEN, of the code of the first operator
// that fails among those that are computed.
func (w *walk) lazyOperators(e stmt.Expression, args []any, text *strings.Builder, bound *[]any, intoAgg bool) {
	var inner strings.Builder
	var innerArgs []any
	add := func(format string, operands ...stmt.Expression) {
		var texts []any
		for _, o := range operands {
			t, a := ExpressionText(o, args)
			texts, innerArgs = append(texts, t), append(innerArgs, a...)
		}
		fmt.Fprintf(&inner, format, texts...)
	}
	computes := func(o stmt.Expression) { w.operators(o, args, &inner, &innerArgs, intoAgg) }
	// taken gives the code of the operand o, which is computed where the WHEN before it holds.
	taken := func(o stmt.Expression) {
		var then strings.Builder
		var thenArgs []any
		if w.operators(o, args, &then, &thenArgs, intoAgg); then.Len() == 0 {
			inner.WriteString(" then null")
			return
		}
		inner.WriteString(" then case" + then.String() + " end")
		innerArgs = append(innerArgs, thenArgs...)
	}
	steps := len(w.steps)
	operands := e.Operands
	switch {
	case e.Kind == stmt.ExprAnd:
		for _, o := range operands {
			computes(o)
			add(" when (%v) is not 1 then null", o)
		}
	case e.Kind == stmt.ExprCall && e.Always() == len(operands):
		// nullif, min, and max.
		for _, o := range operands {
			computes(o)
		}
	case e.Kind == stmt.ExprCall && (e.Function == stmt.FuncCoalesce || e.Function == stmt.FuncIfnull):
		for _, o := range operands {
			computes(o)
			add(" when (%v) is not null then null", o)
		}
	default:
		first := 0
		if e.Kind == stmt.ExprMatch {
			first = 1
			computes(operands[0])
		}
		i := first
		for ; i+1 < len(operands); i += 2 {
			computes(operands[i])
			if e.Kind == stmt.ExprMatch {
				add(" when (%v) = (%v)", operands[0], operands[i])
			} else {
				add(" when (%v)", operands[i])
			}
			taken(operands[i+1])
		}
		if i < len(operands) {
			computes(operands[i])
		}
	}
	if len(w.steps) == steps {
		return
	}
	step := "(case" + inner.String() + " end)"
	text.WriteString(" when " + step + " is not null then " + step)
	*bound = slices.Concat(*bound, innerArgs, innerArgs)
}
