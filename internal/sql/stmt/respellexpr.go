package stmt

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/token"
)

// formula is a condition: the sides that op, AND or OR, joins, or one that has neither, for which op is 0. Its
// text is true for the same rows as the condition of the refused statement, or as its opposite.
type formula struct {
	op    token.Kind
	sides []formula
	// text without the parentheses around it, if it is wrapped.
	text    spelled
	wrapped bool
	// exact is that its value is that of the condition where that is NULL too, and not only where it is true.
	exact bool
}

// opposites of the operators of [comparisons].
var opposites = map[token.Kind]string{
	token.EQ: "<>", token.NE: "=", token.LT: ">=", token.GE: "<", token.GT: "<=", token.LE: ">",
}

// isLogic reports whether e, without the parentheses around it, is a condition, whose value is 1, 0, or NULL.
func isLogic(e ast.Expr) bool {
	switch e := withoutParentheses(e).(type) {
	case *ast.Is, *ast.NullTest, *ast.Between, *ast.Like, *ast.InList, *ast.InSelect, *ast.InTable, *ast.Exists:
		return true
	case *ast.Unary:
		return e.Op.Kind == token.Not
	case *ast.Binary:
		return e.Op.Kind == token.And || e.Op.Kind == token.Or || comparisons[e.Op.Kind] != 0
	case *ast.FuncCall:
		return likeCall(e)
	}
	return false
}

// likeCall reports whether c is a call of like, which is the operator LIKE.
func likeCall(c *ast.FuncCall) bool {
	return nameKey(c.Name) == "like" && (len(c.Args) == 2 || len(c.Args) == 3) && c.Over == nil && c.Filter == nil && !c.Distinct.Present()
}

// neverNull reports whether the condition e has a value for every row.
func neverNull(e ast.Expr) bool {
	switch e := withoutParentheses(e).(type) {
	case *ast.Is, *ast.NullTest, *ast.Exists:
		return true
	case *ast.Unary:
		return e.Op.Kind == token.Not && neverNull(e.X)
	}
	return false
}

// repeated gives up if e can have another value when it is computed again.
func (r *respeller) repeated(e ast.Expr) {
	ast.Walk(e, func(n ast.Node) bool {
		if c, ok := n.(*ast.FuncCall); ok {
			if name := nameKey(c.Name); name == "random" || name == "randomblob" {
				r.fail()
			}
		}
		return true
	})
}

// within gives what spell gives with the select list that it reads as one whose names nothing reads if inner, and
// else as one whose names something reads.
func (r *respeller) within(inner bool, spell func() spelled) spelled {
	before, nested, target, merged, around := r.inner, r.nested, r.target, r.merged, r.around
	r.enter()
	r.inner, r.nested = inner, true
	out := spell()
	r.inner, r.nested, r.target, r.merged, r.around = before, nested, target, merged, around
	return out
}

// enter a subquery, which reads the names of the select around it only where its tables have none.
func (r *respeller) enter() {
	around := maps.Clone(r.around)
	for key := range r.merged {
		if around == nil {
			around = map[string]bool{}
		}
		around[key] = true
	}
	r.target, r.merged, r.around = "", nil, around
}

// value of the expression e. top is that it is a result column, where a condition can stand as a value, and
// textual that an operator of texts reads it.
func (r *respeller) value(e ast.Expr, top, textual bool) spelled {
	if r.stops() {
		return spelled{}
	}
	x := r.valueOf(e, top, textual)
	if len(x.sql) > maxRewrite {
		// What is around it could double it again.
		return r.fail()
	}
	return x
}

// valueOf is value without its limits.
func (r *respeller) valueOf(e ast.Expr, top, textual bool) spelled {
	if isLogic(e) {
		return r.logicValue(e, top, textual)
	}
	switch e := e.(type) {
	case *ast.Literal:
		return spelled{sql: literalText(e.Value), atom: true}
	case *ast.Variable:
		return spelled{sql: "?", arguments: []parameter{r.numbers[e.Name.Offset]}, atom: true}
	case *ast.ColumnRef:
		return r.column(e)
	case *ast.Paren:
		x := r.value(e.X, false, textual)
		if x.atom {
			return x
		}
		x = join("(", x, ")")
		x.atom = true
		return x
	case *ast.Subquery:
		x := r.within(true, func() spelled { return r.copied(e, nil) })
		x.atom = true
		return x
	case *ast.Unary:
		x := r.value(e.X, false, textual)
		if e.Op.Kind == token.Plus {
			return x
		}
		if strings.HasPrefix(x.sql, "-") {
			return join(e.Op.Text, " ", x)
		}
		return join(e.Op.Text, r.source(e.Op.End(), e.X.Bounds().Start), x)
	case *ast.Binary:
		if e.Op.Kind == token.Ptr && readsJSON(withoutParentheses(e.X)) == nil {
			if p, ok := pathFor(e.Y); ok && len(p) <= maxWrittenPath {
				return r.copied(e, map[ast.Node]spelled{e.X: r.value(e.X, false, false), e.Y: {sql: quoted(p)}})
			}
		}
		textual := e.Op.Kind == token.Concat
		return r.copied(e, map[ast.Node]spelled{e.X: r.value(e.X, false, textual), e.Y: r.value(e.Y, false, textual)})
	case *ast.Collate:
		if isWord(e.Name, "binary") {
			// It holds over any other within it.
			return r.value(uncollated(e.X), top, textual)
		}
	case *ast.Case:
		x := r.caseOf(e)
		x.atom = true
		return x
	case *ast.Cast:
		x := r.copied(e, nil)
		x.atom = true
		return x
	case *ast.FuncCall:
		x := r.call(e)
		x.atom = true
		return x
	}
	return r.copied(e, nil)
}

// literalText of the literal t, without digit separators, and in decimal digits if it is hexadecimal.
func literalText(t ast.Token) string {
	if t.Kind != token.QNumber && t.Kind != token.Integer {
		return t.Text
	}
	text := strings.ReplaceAll(t.Text, "_", "")
	if len(text) > 2 && (text[1] == 'x' || text[1] == 'X') {
		n, err := strconv.ParseInt(text[2:], 16, 64)
		if err != nil {
			return t.Text
		}
		return fmt.Sprint(n)
	}
	return text
}

// column e, or 1 or 0 for TRUE or FALSE.
func (r *respeller) column(e *ast.ColumnRef) spelled {
	if isTrueOrFalse(e) {
		r.truth()
		if isWord(e.Column, "true") {
			return spelled{sql: "1", atom: true}
		}
		return spelled{sql: "0", atom: true}
	}
	name := r.name(e.Column)
	switch key := nameKey(e.Column); {
	case e.Table.Present() && !e.Schema.Present() && r.target != "" && nameKey(e.Table) == r.target:
	case e.Table.Present():
		if !e.Schema.Present() && nameKey(e.Table) == r.dropped && r.dropped != "" {
			return r.fail()
		}
		name = r.table(ast.QualifiedName{Schema: e.Schema, Dot: e.Dot1, Name: e.Table}) + "." + name
	case r.merged[key] != "":
		name = r.merged[key] + "." + name
	case r.around[key]:
		// It is ambiguous without USING, unless a table of the subquery has it.
		return r.fail()
	}
	return spelled{sql: name, atom: true}
}

// truth notes that TRUE or FALSE is read as a number, and gives up if a column of a select has that name.
func (r *respeller) truth() {
	r.given("if no table of it has a column named true or false")
	if r.truthful {
		r.fail()
	}
}

// call of a function: iif with an OR as a CASE, and any other as it is.
func (r *respeller) call(c *ast.FuncCall) spelled {
	name := nameKey(c.Name)
	if name == "min" || name == "max" || name == "nullif" || c.Distinct.Kind == token.Distinct {
		r.unnested(c.Args...)
		if len(c.Args) > 1 && slices.ContainsFunc(c.Args, func(x ast.Expr) bool { return uncollated(x) != x }) {
			// The first collation holds for every value.
			r.fail()
		}
	}
	if c.Over != nil {
		ast.Walk(c.Over, func(n ast.Node) bool {
			if n, ok := n.(*ast.Collate); ok && !isWord(n.Name, "binary") {
				r.fail()
			}
			return true
		})
	}
	if (name == "iif" || name == "if") && len(c.Args) >= 2 && c.Over == nil && c.Filter == nil && !c.Distinct.Present() {
		conditions := map[ast.Node]spelled{}
		or := false
		for i := 0; i+1 < len(c.Args); i += 2 {
			f := r.condition(c.Args[i], true)
			or = or || len(r.alternatives(f)) > 1
			conditions[c.Args[i]] = r.alternatives(f)[0]
		}
		if !or {
			return r.copied(c, conditions)
		}
		out := join(r.word("case"))
		for i := 0; i+1 < len(c.Args); i += 2 {
			out = join(out, r.whens(c.Args[i], true, r.value(c.Args[i+1], false, false), c.Args[i+1]))
		}
		if len(c.Args)%2 == 1 {
			out = join(out, " ", r.word("else"), " ", r.value(c.Args[len(c.Args)-1], false, false))
		}
		return join(out, " ", r.word("end"))
	}
	ignoresNull := slices.Contains([]string{"count", "sum", "avg", "total", "min", "max", "group_concat", "string_agg"}, name)
	if ignoresNull && c.Filter != nil && c.Over == nil && c.OrderBy == nil && !c.Distinct.Present() && (c.Star.Present() || len(c.Args) == 1) {
		yes := spelled{sql: "1"}
		if !c.Star.Present() {
			yes = r.value(c.Args[0], false, false)
			r.repeated(c.Args[0])
		}
		return join(c.Name.Text, "(", r.word("case"), r.whens(c.Filter.X, true, yes, nil), " ", r.word("end"), ")")
	}
	return r.copiedWithout(c, nil, func(from int) bool { return c.Distinct.Kind == token.All && from == c.Distinct.Offset })
}

// caseOf c, with a WHEN for each side of an OR.
func (r *respeller) caseOf(c *ast.Case) spelled {
	if c.Operand != nil {
		r.unnested(c.Operand)
		collations := []string{collation(c.Operand)}
		for _, w := range c.Whens {
			r.unnested(w.Condition)
			collations = append(collations, collation(w.Condition))
		}
		if slices.Contains(collations, "binary") && slices.ContainsFunc(collations, func(c string) bool { return c != "" && c != "binary" }) {
			// Without the BINARY, the other one would hold.
			r.fail()
		}
		return r.copied(c, nil)
	}
	whens := map[ast.Node]spelled{}
	for _, w := range c.Whens {
		f := r.condition(w.Condition, true)
		if len(r.alternatives(f)) == 1 {
			whens[w] = r.copied(w, map[ast.Node]spelled{w.Condition: f.text})
			continue
		}
		all := r.whens(w.Condition, true, r.value(w.Result, false, false), w.Result)
		all.sql = strings.TrimPrefix(all.sql, " ")
		whens[w] = all
	}
	return r.copied(c, whens)
}

// whens gives a WHEN for each way in which the condition e is true, or false if not want, each with a space
// before it and with the result then, which is the text of the expression x, or nil for a constant.
func (r *respeller) whens(e ast.Expr, want bool, then spelled, x ast.Expr) spelled {
	alternatives := r.alternatives(r.condition(e, want))
	if len(alternatives) > 1 {
		r.repeated(e)
		if x != nil {
			r.repeated(x)
		}
	}
	var out spelled
	for _, a := range alternatives {
		out = join(out, " ", r.word("when"), " ", a, " ", r.word("then"), " ", then)
	}
	return out
}

// logicValue is the value of the condition e: e itself where it can stand as one, and else a CASE.
func (r *respeller) logicValue(e ast.Expr, top, textual bool) spelled {
	if top {
		switch x := withoutParentheses(e).(type) {
		case *ast.Is:
			if isNull(x.Y) && !x.Distinct.Present() {
				return join(r.value(x.X, false, false), " ", r.nullWord(!x.Not.Present()))
			}
		case *ast.NullTest:
			return join(r.value(x.X, false, false), " ", r.nullWord(x.Op.Kind == token.IsNull))
		}
		if f := r.condition(e, true); f.op == 0 && f.exact {
			return f.text
		}
	}
	yes, no := spelled{sql: "1"}, spelled{sql: "0"}
	if textual {
		yes, no = spelled{sql: "'1'"}, spelled{sql: "'0'"}
	}
	out := join(r.word("case"), r.whens(e, true, yes, nil))
	if neverNull(e) || r.bug == RewriteConditionElse {
		out = join(out, " ", r.word("else"), " ", no)
	} else {
		r.repeated(e)
		out = join(out, r.whens(e, false, no, nil))
	}
	out = join(out, " ", r.word("end"))
	out.atom = true
	return out
}

// alternatives of f: conditions without an OR, one of which is true where f is.
func (r *respeller) alternatives(f formula) []spelled {
	// Each is a WHEN of its own.
	const most = 12
	switch f.op {
	case token.Or:
		var all []spelled
		for _, s := range f.sides {
			all = append(all, r.alternatives(s)...)
		}
		if len(all) > most {
			r.fail()
			return all[:1]
		}
		return all
	case token.And:
		all := []spelled{{}}
		for _, s := range f.sides {
			side := r.alternatives(s)
			if r.failed {
				return all[:1]
			}
			var next []spelled
			for _, a := range all {
				for _, b := range side {
					if a.sql != "" {
						b = join(a, " ", r.word("and"), " ", b)
					}
					next = append(next, b)
				}
			}
			if len(next) > most {
				r.fail()
				return next[:1]
			}
			all = next
		}
		return all
	}
	return []spelled{f.text}
}

// written is the text of f, in its parentheses if it has some.
func (f formula) written() spelled {
	if f.wrapped {
		return join("(", f.text, ")")
	}
	return f.text
}

// leaf of a formula.
func leaf(exact bool, parts ...any) formula { return formula{text: join(parts...), exact: exact} }

// joined sides of a formula by op, AND or OR.
func (r *respeller) joined(op token.Kind, sides ...formula) formula {
	f := formula{op: op, sides: sides}
	word := r.word("and")
	if op == token.Or {
		word = r.word("or")
	}
	for i, s := range sides {
		if i > 0 {
			f.text = join(f.text, " ", word, " ")
		}
		f.text = join(f.text, s.under(op))
	}
	return f
}

// under is the text of f as a side of op, with parentheses if it needs them: AND binds more tightly than OR.
func (f formula) under(op token.Kind) spelled {
	f.wrapped = f.wrapped || op == token.And && f.op == token.Or
	return f.written()
}

// condition gives a formula that is true for the rows for which e is true, or false if not want.
func (r *respeller) condition(e ast.Expr, want bool) formula {
	if r.stops() {
		return formula{}
	}
	switch e := e.(type) {
	case *ast.Paren:
		f := r.condition(e.X, want)
		f.wrapped = f.wrapped || isLogic(e.X)
		return f
	case *ast.Unary:
		if e.Op.Kind == token.Not {
			return r.condition(e.X, !want)
		}
	case *ast.Binary:
		switch op := e.Op.Kind; {
		case op == token.And || op == token.Or:
			x, y := r.condition(e.X, want), r.condition(e.Y, want)
			if !want {
				if r.bug == RewriteNotKeepsAnd {
					return r.joined(op, x, y)
				}
				if op == token.And {
					op = token.Or
				} else {
					op = token.And
				}
				return r.joined(op, x, y)
			}
			return formula{op: op, sides: []formula{x, y}, text: r.copied(e, map[ast.Node]spelled{e.X: x.under(op), e.Y: y.under(op)})}
		case comparisons[op] != 0:
			return r.comparison(e, want)
		}
	case *ast.Is:
		return r.is(e, want)
	case *ast.NullTest:
		null := (e.Op.Kind == token.IsNull) == want
		return leaf(true, r.nullTest(e.X, null))
	case *ast.Between:
		if e.Not.Present() {
			want = !want
		}
		r.repeated(e.X)
		if want && r.bug == RewriteBetweenOpen {
			return r.joined(token.And, leaf(true, r.compared(e.X, ">=", e.Low)), leaf(true, r.compared(e.X, "<", e.High)))
		}
		if want {
			return r.joined(token.And, leaf(true, r.compared(e.X, ">=", e.Low)), leaf(true, r.compared(e.X, "<=", e.High)))
		}
		return r.joined(token.Or, leaf(true, r.compared(e.X, "<", e.Low)), leaf(true, r.compared(e.X, ">", e.High)))
	case *ast.Like:
		if !isWord(e.Op, "like") {
			break
		}
		x := r.like(e.X, e.Y, e.EscapeX, e.Not.Present() == want)
		if want {
			x = r.copied(e, map[ast.Node]spelled{e.X: r.likeOperand(e.X), e.Y: r.likeOperand(e.Y)})
		}
		return leaf(true, x)
	case *ast.FuncCall:
		if likeCall(e) {
			var escape ast.Expr
			if len(e.Args) == 3 {
				escape = e.Args[2]
			}
			return leaf(true, r.like(e.Args[1], e.Args[0], escape, !want))
		}
	case *ast.InList:
		return r.inList(e, want)
	case *ast.InSelect:
		r.unnested(e.X)
		return leaf(true, r.value(e.X, false, false), " ", r.in(e.Not.Present() == want), " ", r.within(true, func() spelled {
			return join("(", r.node(e.Select), ")")
		}))
	case *ast.InTable:
		if e.LParen.Present() {
			break
		}
		r.unnested(e.X)
		return leaf(true, r.value(e.X, false, false), " ", r.in(e.Not.Present() == want), " (", r.word("select"), " * ", r.word("from"), " ", r.table(e.Name), ")")
	case *ast.Exists:
		return r.exists(e, want)
	case *ast.ColumnRef:
		if isTrueOrFalse(e) {
			r.truth()
			if isWord(e.Column, "true") == want {
				return leaf(true, "1 = 1")
			}
			return leaf(true, "1 = 0")
		}
	}
	if isLogic(e) {
		if !want {
			r.fail()
		}
		return leaf(true, r.copied(e, nil))
	}
	named := e
	if ref, ok := peeled(e).(*ast.ColumnRef); ok && !ref.Table.Present() && r.aliases[nameKey(ref.Column)] != nil {
		named = r.aliases[nameKey(ref.Column)]
	}
	if givesText(named) {
		// SQLite reads a number from the start of a text that stands as a condition, and compares none with one.
		r.fail()
	}
	if _, ok := peeled(e).(*ast.Variable); ok {
		r.given("where an argument that stands alone as a condition is an integer, a real, or NULL")
	}
	zero := "0"
	if givesReal(named) {
		zero = "0.0"
	}
	if want {
		return leaf(false, r.value(e, false, false), " <> ", zero)
	}
	return leaf(true, r.value(e, false, false), " = ", zero)
}

// givesReal reports whether the text of e tells that its value is a real, or NULL.
func givesReal(e ast.Expr) bool {
	switch e := peeled(e).(type) {
	case *ast.Literal:
		return e.Value.Kind == token.Float
	case *ast.Cast:
		return affinityOf(e.Type) == "REAL"
	case *ast.Unary:
		return e.Op.Kind == token.Minus && givesReal(e.X)
	case *ast.Binary:
		return slices.Contains([]token.Kind{token.Plus, token.Minus, token.Star, token.Slash}, e.Op.Kind) && (givesReal(e.X) || givesReal(e.Y))
	case *ast.FuncCall:
		switch nameKey(e.Name) {
		case "avg", "total", "round", "julianday":
			return true
		case "abs", "coalesce", "ifnull", "sum", "min", "max", "nullif":
			return slices.ContainsFunc(e.Args, givesReal)
		}
	}
	return false
}

// givesText reports whether the text of e tells that its value is, or for a ->> can be, a text or a blob, or NULL.
func givesText(e ast.Expr) bool {
	switch e := withoutParentheses(e).(type) {
	case *ast.Literal:
		return e.Value.Kind == token.String || e.Value.Kind == token.Blob
	case *ast.Unary:
		return e.Op.Kind == token.Plus && givesText(e.X)
	case *ast.Collate:
		return givesText(e.X)
	case *ast.Cast:
		to := affinityOf(e.Type)
		return to == "TEXT" || to == "BLOB"
	case *ast.Binary:
		return e.Op.Kind == token.Concat || e.Op.Kind == token.Ptr
	case *ast.Case:
		return slices.ContainsFunc(e.Whens, func(w *ast.When) bool { return givesText(w.Result) }) || e.ElseX != nil && givesText(e.ElseX)
	case *ast.Subquery:
		cores := []ast.SelectCore{e.Select.First}
		for _, c := range e.Select.Compounds {
			cores = append(cores, c.Core)
		}
		return slices.ContainsFunc(cores, func(c ast.SelectCore) bool {
			s, ok := c.(*ast.SimpleSelect)
			return !ok || slices.ContainsFunc(s.Columns, func(c *ast.ResultColumn) bool { return c.Expr != nil && givesText(c.Expr) })
		})
	case *ast.FuncCall:
		name := nameKey(e.Name)
		if strings.HasPrefix(name, "json") {
			return !slices.Contains([]string{"json_valid", "json_array_length", "json_error_position"}, name)
		}
		switch name {
		case "lower", "upper", "trim", "ltrim", "rtrim", "substr", "substring", "replace", "hex", "char", "typeof", "quote", "format", "printf",
			"date", "time", "datetime", "strftime", "group_concat", "string_agg", "concat", "concat_ws", "timediff",
			"unhex", "zeroblob", "randomblob":
			return true
		case "min", "max", "coalesce", "ifnull", "nullif", "iif", "if", "likely", "unlikely", "likelihood":
			return slices.ContainsFunc(e.Args, givesText)
		}
	}
	return false
}

// in gives the operator IN, or NOT IN.
func (r *respeller) in(not bool) string {
	if not {
		return r.word("not in")
	}
	return r.word("in")
}

// nullTest of x for NULL, or for a value if not null: that of an expression by its type, since IS NULL takes
// none in a condition.
func (r *respeller) nullTest(x ast.Expr, null bool) spelled {
	x = collationless(x)
	if c, ok := x.(*ast.Cast); ok && jsonValue(withoutParentheses(c.X)) != nil {
		x = withoutParentheses(c.X)
	}
	value := r.value(x, false, false)
	switch x := x.(type) {
	case *ast.ColumnRef, *ast.Variable, *ast.Subquery, *ast.Literal:
	case *ast.Binary:
		if x.Op.Kind != token.Ptr {
			return typeTest(value, null)
		}
	case *ast.FuncCall:
		if isAggregateName(nameKey(x.Name), len(x.Args)) {
			break
		}
		return typeTest(value, null)
	default:
		return typeTest(value, null)
	}
	return join(value, " ", r.nullWord(null))
}

// nullWord is the test for NULL, or for a value if not null.
func (r *respeller) nullWord(null bool) string {
	if null {
		return r.word("is null")
	}
	return r.word("is not null")
}

// typeTest of the value x for NULL, or for a value if not null.
func typeTest(x spelled, null bool) spelled {
	if null {
		return join("typeof(", x, ") = 'null'")
	}
	return join("typeof(", x, ") <> 'null'")
}

// comparison e, or its opposite if not want: that of rows as one of each column.
func (r *respeller) comparison(e *ast.Binary, want bool) formula {
	op := e.Op.Text
	if !want {
		op = opposites[e.Op.Kind]
	}
	left, ok := withoutParentheses(e.X).(*ast.Row)
	right, both := withoutParentheses(e.Y).(*ast.Row)
	if ok && both && len(left.Exprs) == len(right.Exprs) {
		return r.rows(left.Exprs, op, right.Exprs)
	}
	if collation(e.X) == "" && collation(e.Y) == "" && want {
		r.unnested(e.X, e.Y)
		return leaf(true, r.copied(e, map[ast.Node]spelled{e.X: r.value(e.X, false, false), e.Y: r.value(e.Y, false, false)}))
	}
	return leaf(true, r.compared(e.X, op, e.Y))
}

// rows of values compared by op, one column at a time.
func (r *respeller) rows(x []ast.Expr, op string, y []ast.Expr) formula {
	var sides []formula
	switch op {
	case "=", "==", "<>", "!=":
		for i := range x {
			sides = append(sides, leaf(true, r.compared(x[i], op, y[i])))
		}
		if op == "=" || op == "==" {
			return r.joined(token.And, sides...)
		}
		return r.joined(token.Or, sides...)
	}
	if len(x) == 1 {
		return leaf(true, r.compared(x[0], op, y[0]))
	}
	r.repeated(x[0])
	r.repeated(y[0])
	return r.joined(token.Or, leaf(true, r.compared(x[0], op[:1], y[0])),
		r.joined(token.And, leaf(true, r.compared(x[0], "=", y[0])), r.rows(x[1:], op, y[1:])))
}

// collation that COLLATE gives e, or "" for none.
func collation(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Paren:
		return collation(e.X)
	case *ast.Unary:
		if e.Op.Kind == token.Plus {
			return collation(e.X)
		}
	case *ast.Collate:
		return asciiLower(unquote(e.Name))
	}
	return ""
}

// collated is the value of e with a function that gives equal values, in the same order, for the values that
// the collation takes as equal. No text of s4ql holds the character NUL, at which lower would end it.
func (r *respeller) collated(e ast.Expr, collation string) spelled {
	x := uncollated(e)
	if x == e {
		r.unnested(e)
	}
	named := x
	if ref, ok := peeled(x).(*ast.ColumnRef); ok && !ref.Table.Present() && r.aliases[nameKey(ref.Column)] != nil {
		named = r.aliases[nameKey(ref.Column)]
	}
	if collation != "" && collation != "binary" && (givesNumber(named) || holdsField(named)) {
		// A function of text would change the value, which no collation compares.
		return r.fail()
	}
	switch collation {
	case "", "binary":
		return r.value(x, false, false)
	case "nocase":
		return join("lower(", r.value(x, false, false), ")")
	case "rtrim":
		return join("rtrim(", r.value(x, false, false), ")")
	}
	return r.fail()
}

// holdsField reports whether e has a ->>, a json_extract, or a jsonb_extract outside a CAST, whose value has the type of the field.
func holdsField(e ast.Expr) bool {
	found := false
	ast.Walk(e, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Cast:
			return false
		case *ast.Binary:
			found = found || jsonValue(n) != nil
		case *ast.FuncCall:
			found = found || slices.Contains([]string{"json_extract", "jsonb_extract"}, nameKey(n.Name))
		}
		return true
	})
	return found
}

// givesNumber reports whether e gives a number, a blob, or, beside one, NULL, which no collation changes.
func givesNumber(e ast.Expr) bool {
	if isLogic(e) {
		return true
	}
	switch e := withoutParentheses(e).(type) {
	case *ast.Literal:
		return slices.Contains([]token.Kind{token.Integer, token.Float, token.QNumber, token.Blob}, e.Value.Kind)
	case *ast.Case:
		results := []ast.Expr{e.ElseX}
		for _, w := range e.Whens {
			results = append(results, w.Result)
		}
		return giveNumbers(results)
	case *ast.FuncCall:
		switch nameKey(e.Name) {
		case "coalesce", "ifnull":
			return giveNumbers(e.Args)
		case "iif", "if":
			return len(e.Args) > 1 && giveNumbers(e.Args[1:])
		}
		return slices.Contains([]string{"count", "sum", "avg", "total", "length", "octet_length", "instr", "unicode", "unixepoch", "julianday", "abs", "round"}, nameKey(e.Name))
	case *ast.Cast:
		return affinityOf(e.Type) != "TEXT"
	case *ast.Unary:
		return e.Op.Kind != token.Plus || givesNumber(e.X)
	case *ast.Binary:
		return e.Op.Kind != token.Concat && e.Op.Kind != token.Ptr
	}
	return false
}

// giveNumbers reports whether each of the values that is there and is not NULL gives a number, and one does.
func giveNumbers(values []ast.Expr) bool {
	found := false
	for _, e := range values {
		if e == nil {
			continue
		}
		if l, ok := withoutParentheses(e).(*ast.Literal); ok && l.Value.Kind == token.Null {
			continue
		}
		if !givesNumber(e) {
			return false
		}
		found = true
	}
	return found
}

// unnested fails where one of the values has a COLLATE in it that does not stand around the whole of it: SQLite
// compares, sorts, and groups the value by that collation too.
func (r *respeller) unnested(values ...ast.Expr) {
	for _, e := range values {
		ast.Walk(uncollated(e), func(n ast.Node) bool {
			if _, ok := n.(*ast.Collate); ok {
				r.fail()
			}
			_, inner := n.(*ast.Select)
			return !inner
		})
	}
}

// unsorted is [respeller.unnested] for values that are compared with those of the same expression alone, as a sort
// and groups do: numbers have one order in every collation.
func (r *respeller) unsorted(values ...ast.Expr) {
	r.unnested(slices.DeleteFunc(slices.Clone(values), givesNumber)...)
}

// collationless is e without the COLLATEs and the parentheses around it, with which SQLite reads a name as it reads
// the name alone.
func collationless(e ast.Expr) ast.Expr {
	for {
		switch x := e.(type) {
		case *ast.Paren:
			e = x.X
		case *ast.Collate:
			e = x.X
		default:
			return e
		}
	}
}

// peeled is e without what the rules leave out around a value: COLLATE, parentheses, and a plus.
func peeled(e ast.Expr) ast.Expr {
	for {
		e = collationless(e)
		u, ok := e.(*ast.Unary)
		if !ok || u.Op.Kind != token.Plus {
			return e
		}
		e = u.X
	}
}

// uncollated is e without every COLLATE around it, and without a plus around one.
func uncollated(e ast.Expr) ast.Expr {
	for inner := withoutCollate(e); inner != e; inner = withoutCollate(e) {
		e = inner
	}
	return e
}

// withoutCollate is what is in e, a COLLATE or parentheses around one, or else e.
func withoutCollate(e ast.Expr) ast.Expr {
	if collation(e) == "" {
		return e
	}
	switch e := e.(type) {
	case *ast.Paren:
		return e.X
	case *ast.Unary:
		return e.X
	case *ast.Collate:
		return e.X
	}
	return e
}

// compared x and y by op, with the collation of the one on the left that has one.
func (r *respeller) compared(x ast.Expr, op string, y ast.Expr) spelled {
	c := collation(x)
	if c == "" {
		c = collation(y)
	}
	if r.bug == RewriteCollateOnce {
		return join(r.collated(x, c), " ", op, " ", r.collated(y, ""))
	}
	return join(r.collated(x, c), " ", op, " ", r.collated(y, c))
}

// likeOperand is an operand of LIKE, which compares without a collation.
func (r *respeller) likeOperand(e ast.Expr) spelled {
	if collation(e) != "" {
		return r.collated(e, "binary")
	}
	return r.value(e, false, false)
}

// like x p, with an escape character or nil, or NOT LIKE if not.
func (r *respeller) like(x, p, escape ast.Expr, not bool) spelled {
	word := r.word("like")
	if not {
		word = r.word("not like")
	}
	out := join(r.likeOperand(x), " ", word, " ", r.likeOperand(p))
	if escape != nil {
		out = join(out, " ", r.word("escape"), " ", r.likeOperand(escape))
	}
	return out
}

// inList e, or its opposite if not want.
func (r *respeller) inList(e *ast.InList, want bool) formula {
	not := e.Not.Present() == want
	if len(e.List) == 0 {
		if not {
			return leaf(true, "1 = 1")
		}
		return leaf(true, "1 = 0")
	}
	c := collation(e.X)
	if _, ok := withoutParentheses(e.X).(*ast.Row); ok {
		if !want {
			r.fail()
		}
		return leaf(true, r.copied(e, nil))
	}
	out := join(r.collated(e.X, c), " ", r.in(not), " (")
	for i, x := range e.List {
		if i > 0 {
			out = join(out, ", ")
		}
		if c == "" || c == "binary" {
			out = join(out, r.value(x, false, false))
		} else {
			out = join(out, r.collated(x, c))
		}
	}
	return leaf(true, out, ")")
}

// is gives e, IS or IS NOT and their other spellings, or its opposite if not want.
func (r *respeller) is(e *ast.Is, want bool) formula {
	same := (e.Not.Present() == e.Distinct.Present()) == want
	x, y := e.X, e.Y
	if _, ok := withoutParentheses(x).(*ast.Row); ok {
		r.fail()
		return formula{}
	}
	if isNull(collationless(x)) {
		x, y = y, x
	}
	if isNull(collationless(y)) {
		return leaf(true, r.nullTest(x, same))
	}
	if ref, ok := collationless(y).(*ast.ColumnRef); ok && isTrueOrFalse(ref) {
		return r.truthTest(x, isWord(ref.Column, "true"), same)
	}
	tested, constantly := x, constant(y)
	if constant(x) {
		tested, constantly = y, true
		if collation(x) == "" || collation(y) == "" {
			// Otherwise the collation of the left side is that of the comparison.
			x, y = y, x
		}
	}
	op, null := "=", true
	if !same {
		op = "<>"
	}
	equal := leaf(false, r.compared(x, op, y))
	if r.bug == RewriteIsWithoutNull {
		return equal
	}
	if constantly {
		if same {
			return equal
		}
		r.repeated(tested)
		return r.joined(token.Or, equal, leaf(true, r.nullTest(tested, null)))
	}
	r.repeated(x)
	r.repeated(y)
	if same {
		return r.joined(token.Or, equal, r.joined(token.And, leaf(true, r.nullTest(x, true)), leaf(true, r.nullTest(y, true))))
	}
	return r.joined(token.Or, equal, r.joined(token.And, leaf(true, r.nullTest(x, true)), leaf(true, r.nullTest(y, false))),
		r.joined(token.And, leaf(true, r.nullTest(x, false)), leaf(true, r.nullTest(y, true))))
}

// constant reports whether e is a literal with a value, with a sign or a collation or without.
func constant(e ast.Expr) bool {
	e = collationless(e)
	if u, ok := e.(*ast.Unary); ok && (u.Op.Kind == token.Minus || u.Op.Kind == token.Plus) {
		e = u.X
	}
	l, ok := e.(*ast.Literal)
	return ok && l.Value.Kind != token.Null
}

// truthTest is x IS TRUE, or IS FALSE if not is, or its opposite if not same.
func (r *respeller) truthTest(x ast.Expr, is, same bool) formula {
	r.truth()
	f := r.condition(x, is == same)
	f.exact = false
	if same {
		return f
	}
	// Not true is false or NULL.
	if isLogic(x) {
		r.fail()
	}
	r.repeated(x)
	return r.joined(token.Or, f, leaf(true, r.nullTest(x, true)))
}

// exists e, or its opposite if not want.
func (r *respeller) exists(e *ast.Exists, want bool) formula {
	text := r.within(true, func() spelled { return r.copied(e, nil) })
	if want {
		return leaf(true, text)
	}
	if notExistsRefusal(e) != "" {
		r.fail()
	}
	return leaf(true, r.word("not"), " ", text)
}
