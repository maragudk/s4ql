package stmttest

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/token"
)

// ReturningWrite is an insert, an update, or a delete whose RETURNING has more than columns, written again
// so that SQLite gives s4ql's answer. SQLite computes a RETURNING after each row that it writes, in the
// order of the text, as s4ql does, but it gives a real or NULL where s4ql has an error of its own. So
// Text has every expression with a test for each such error, which raises it with the operator and the
// offset that s4ql names. SQLite's own answer to Text is then the order of the rows, the values, the first
// error, and what the tables hold.
type ReturningWrite struct {
	// Text of the statement for SQLite, without a parameter.
	Text string
	// Lengths is Text with the length of each value in its place, so that SQLite computes every value and
	// has each error of one, and keeps no row of the values. It has a limit for the length of that row,
	// and s4ql has none.
	Lengths string
	// Early is the error of a value that is computed before the first row, whether there is one or not, or
	// "": an expression of SET or of WHERE without a column, and a part of the RETURNING without a column
	// and without a call, unless SQLite computes what it is inside of whole, with the first row.
	Early string
	// Stricter is set where Early is the error of a value of SET, of a constant of WHERE with a call, in a
	// list, or beside another condition, or of a constant of the RETURNING in a CASE or a function that gives
	// one of its arguments, which SQLite can compute later or not at all.
	Stricter bool
	// Untaken is set where an operand that a CASE or a function takes for some rows only has a concatenation
	// without a column, which SQLite computes for the statement of s4ql before the first row, and s4ql and
	// Text where a row takes the operand. So SQLite can fail there with `string or blob too big` alone.
	Untaken bool

	// lazy is set while the text of such an operand is written.
	lazy    bool
	s       stmt.Statement
	results []stmt.ResultColumn
	args    []any
}

// returningErrorPattern finds an error that [ReturningWrite.raise] writes.
var returningErrorPattern = regexp.MustCompile(`s4ql: [a-zA-Z0-9 ]+ in \S+ \(at offset \d+\)`)

// ReturningError is the text of an error of SQLite of a [ReturningWrite], with those that its text raises
// as the errors of s4ql.
func ReturningError(message string) string {
	if own := returningErrorPattern.FindString(message); own != "" {
		return own
	}
	return message
}

// ReturningOf gives the RETURNING of s, which is not present for a statement without one.
func ReturningOf(s stmt.Statement) stmt.Returning {
	switch s := s.(type) {
	case *stmt.Insert:
		return s.Returning
	case *stmt.Update:
		return s.Returning
	case *stmt.Delete:
		return s.Returning
	}
	return stmt.Returning{}
}

// HoldsReturning reports whether [PlanReturning] holds s: its subqueries give one value whatever the order
// of their rows; no expression is so deep that its text, which repeats an operand for each test of its
// operator, is too long; and nothing without a column that can fail is where s4ql and SQLite compute it at
// different times: in DO UPDATE, in an OR of WHERE, inside an expression with a column of SET or of WHERE;
// nothing reads JSON;
// and in an IN of the RETURNING whose list has a computed element: SQLite can compute the list before what is
// left of it, and stops at an equal element.
func HoldsReturning(s stmt.Statement) bool {
	var all []stmt.Term
	for _, r := range ReturningOf(s).Results {
		all = append(all, r.Value)
	}
	where, subs := whereOf(s)
	if insert, ok := s.(*stmt.Insert); ok {
		where = insert.Conflict.Where
		for _, a := range insert.Conflict.Set {
			all = append(all, a.Value)
		}
		for _, c := range Leaves(where) {
			all = append(all, append([]stmt.Term{c.Tested, c.Value, {Expression: c.Expression}}, c.List...)...)
		}
		for _, t := range all[len(insert.Returning.Results):] {
			if hasPart(t.Expression, func(e stmt.Expression) bool { return !e.HasColumn() }) {
				return false
			}
		}
	}
	if update, ok := s.(*stmt.Update); ok {
		for _, a := range update.Set {
			if e := a.Value.Expression; e.PerRow() && hasPart(e, factored) {
				return false
			}
			all = append(all, a.Value)
		}
	}
	for _, r := range ReturningOf(s).Results {
		if hasPart(r.Value.Expression, func(e stmt.Expression) bool {
			return e.Kind == stmt.ExprIn && slices.ContainsFunc(e.Operands[1:], func(o stmt.Expression) bool { return len(o.Operands) > 0 }) && slices.ContainsFunc(e.Operands, func(o stmt.Expression) bool {
				return hasPart(o, func(e stmt.Expression) bool { return !e.PerRow() })
			})
		}) {
			return false
		}
	}
	for _, c := range where {
		for _, leaf := range Leaves([]stmt.Condition{c}) {
			for _, t := range append([]stmt.Term{leaf.Tested, leaf.Value, {Expression: leaf.Expression}}, leaf.List...) {
				if e := t.Expression; (c.Sides != nil || e.PerRow()) && hasPart(e, factored) {
					return false
				}
			}
		}
	}
	for _, c := range Leaves(where) {
		all = append(all, append([]stmt.Term{c.Tested, c.Value, {Expression: c.Expression}}, c.List...)...)
		if c.Tested.Subquery > 0 && !subs[c.Tested.Subquery-1].HasAggregate() || c.Value.Subquery > 0 && c.Operator != stmt.OpExists && !subs[c.Value.Subquery-1].HasAggregate() {
			return false
		}
	}
	return !slices.ContainsFunc(subs, func(q stmt.Select) bool { return holdsSubquery(q) != nil }) &&
		!slices.ContainsFunc(all, func(t stmt.Term) bool { return leaves(t.Expression) > 200 || hasJSON(t.Expression) })
}

// ReturningDraws is how often the statement s of [ReturningExprs], which succeeds and returns the rows,
// draws random bytes: for each call of randomblob in its RETURNING and in its SET, once for each of them,
// and once for each row of an insert, for the default of its table.
func ReturningDraws(s stmt.Statement, rows int) int {
	draws := 0
	var walk func(e stmt.Expression)
	walk = func(e stmt.Expression) {
		if e.Kind == stmt.ExprCall && e.Function == stmt.FuncRandomblob {
			draws++
		}
		for _, o := range e.Operands {
			walk(o)
		}
	}
	for _, r := range ReturningOf(s).Results {
		walk(r.Value.Expression)
	}
	switch s := s.(type) {
	case *stmt.Insert:
		return draws*rows + len(s.Rows())
	case *stmt.Update:
		for _, a := range s.Set {
			walk(a.Value.Expression)
		}
	}
	return draws * rows
}

// hasPart reports whether is holds for e or for an expression inside it that computes a value.
func hasPart(e stmt.Expression, is func(stmt.Expression) bool) bool {
	return len(e.Operands) > 0 && (is(e) || slices.ContainsFunc(e.Operands, func(o stmt.Expression) bool { return hasPart(o, is) }))
}

// factored reports whether SQLite computes e before the first row where it computes it by itself.
func factored(e stmt.Expression) bool {
	return !e.PerRow() && !e.Calls()
}

// ConditionsCompute reports whether the WHERE of the update or the delete s computes a value, which can
// fail for a row that the rest of the WHERE leaves out.
func ConditionsCompute(s stmt.Statement) bool {
	where, _ := whereOf(s)
	return slices.ContainsFunc(Leaves(where), func(c stmt.Condition) bool {
		return slices.ContainsFunc(append([]stmt.Term{c.Tested, c.Value, {Expression: c.Expression}}, c.List...), func(t stmt.Term) bool {
			return len(t.Expression.Operands) > 0
		})
	})
}

// ReturningRefusals are the messages with which s4ql refuses the RETURNING of s, on a table with the
// columns, for a type that its place does not take, as [SelectListRefusals] says of a select list, and
// that of [WholeRealRule].
func ReturningRefusals(columns []TableColumn, s stmt.Statement, args []any) []string {
	refusals := listRefusals(ReturningOf(s).Results, columns, args)
	if rule := WholeRealRule(columns, s); rule != "" {
		refusals = append(refusals, rule)
	}
	return refusals
}

// givenBy gives the operands of e whose values SQLite gives as that of e: those after THEN and ELSE of a
// CASE, and the arguments of a function that gives one of them.
func givenBy(e stmt.Expression) []stmt.Expression {
	rest := e.Operands
	switch {
	case e.Function == stmt.FuncCoalesce, e.Function == stmt.FuncIfnull, e.Function == stmt.FuncMin, e.Function == stmt.FuncMax:
		return rest
	case e.Function == stmt.FuncNullif:
		return rest[:1]
	case e.Kind == stmt.ExprMatch:
		rest = rest[1:]
	case e.Kind == stmt.ExprCase, e.Function == stmt.FuncIif, e.Function == stmt.FuncIf:
	default:
		return nil
	}
	var values []stmt.Expression
	for ; len(rest) > 1; rest = rest[2:] {
		values = append(values, rest[1])
	}
	return append(values, rest...)
}

// WholeRealRule is s4ql's "not supported" for the first REAL column of the columns whose value a CASE or a
// function gives in the RETURNING of the insert or the update s, or "": SQLite gives a whole number there as
// an integer. A delete gives the real.
func WholeRealRule(columns []TableColumn, s stmt.Statement) string {
	if _, ok := s.(*stmt.Delete); ok {
		return ""
	}
	var given func(e stmt.Expression) *stmt.Expression
	given = func(e stmt.Expression) *stmt.Expression {
		if at := ColumnOf(columns, e.Column); e.Kind == stmt.ExprColumn && at >= 0 && strings.EqualFold(columns[at].Type, "real") {
			return &e
		}
		for _, value := range givenBy(e) {
			if column := given(value); column != nil {
				return column
			}
		}
		return nil
	}
	for _, r := range ReturningOf(s).Results {
		if column := given(r.Value.Expression); column != nil {
			return fmt.Sprintf("s4ql: not supported: REAL column as a value of CASE or of a function in RETURNING, where SQLite gives a whole number as an integer; write r + 0.0 for a column r, which gives a real (at offset %v)", column.Span.Start)
		}
	}
	return ""
}

// PlanReturning writes the statement s of the text src, whose RETURNING has [stmt.Returning.Results], with
// the arguments args. Its names and its types are those that s4ql takes. It computes the constants of the
// RETURNING with query. An error is a statement that it does not hold.
func PlanReturning(src string, s stmt.Statement, args []any, query JoinQuery) (*ReturningWrite, error) {
	w := &ReturningWrite{s: s, results: ReturningOf(s).Results, args: args}
	if w.results == nil {
		return nil, errors.New("a statement whose RETURNING computes nothing")
	}
	var b strings.Builder
	switch s := s.(type) {
	case *stmt.Insert:
		w.insert(&b, s)
	case *stmt.Update:
		b.WriteString("update " + Quote(s.Table.Value) + " set " + w.set(s.Set) + w.where(src, s.Where, s.Subqueries))
	case *stmt.Delete:
		b.WriteString("delete from " + Quote(s.Table.Value) + w.where(src, s.Where, s.Subqueries))
	}
	var values, lengths []string
	for _, r := range w.results {
		switch {
		case r.Star:
			values, lengths = append(values, "*"), append(lengths, "1")
		case r.Column.Raw != "":
			values, lengths = append(values, Quote(r.Column.Value)), append(lengths, "1")
		default:
			// Without an alias, SQLite would name the column by its text, which can be longer than its limit.
			v := w.term(r.Value)
			values, lengths = append(values, v+" as v"), append(lengths, "length("+v+") as v")
		}
	}
	b.WriteString(" returning ")
	w.Text, w.Lengths = b.String()+strings.Join(values, ", "), b.String()+strings.Join(lengths, ", ")
	return w, w.early(query)
}

// early computes the constants of [ReturningWrite.Early], in the order in which s4ql does.
func (w *ReturningWrite) early(query JoinQuery) error {
	var constants []stmt.Term
	where, _ := whereOf(w.s)
	if s, ok := w.s.(*stmt.Update); ok {
		for _, a := range s.Set {
			constants = append(constants, a.Value)
		}
	}
	set := len(constants)
	for _, c := range where {
		// One inside an OR is computed where a row reaches it.
		constants = append(constants, append([]stmt.Term{c.Tested, c.Value}, c.List...)...)
	}
	for i, t := range constants {
		if e := t.Expression; len(e.Operands) > 0 && !e.PerRow() {
			if _, err := query("select "+w.expression(e)+" as v", nil); err != nil {
				w.Early, w.Stricter = ReturningError(err.Error()), i < set || e.Calls() || len(where) > 1 || len(where[0].List) > 0
				return nil
			}
		}
	}
	var compute func(e stmt.Expression) error
	compute = func(e stmt.Expression) error {
		if !e.PerRow() && e.Kind != stmt.ExprAnd {
			if len(e.Operands) == 0 || e.Calls() {
				return nil
			}
			_, err := query("select "+w.expression(e)+" as v", nil)
			return err
		}
		if e.Kind == stmt.ExprIn && (len(e.Operands) > 2 || e.Operands[1].PerRow()) {
			// SQLite computes what is left of IN with the row, and [HoldsReturning] holds no list with a part
			// that can fail.
			return nil
		}
		for _, o := range e.Operands[:e.Always()] {
			if err := compute(o); err != nil {
				return err
			}
		}
		return nil
	}
	for _, r := range w.results {
		if !r.Value.Expression.Present() {
			continue
		}
		if err := compute(r.Value.Expression); err != nil {
			// SQLite computes the first argument of coalesce, and a condition of a CASE, with the first row.
			w.Early, w.Stricter = ReturningError(err.Error()), hasChoice(r.Value.Expression)
			return nil
		}
	}
	return nil
}

func (w *ReturningWrite) insert(b *strings.Builder, s *stmt.Insert) {
	b.WriteString("insert into " + Quote(s.Table.Value))
	if s.Columns != nil {
		b.WriteString(" (" + quoted(s.Columns) + ")")
	}
	b.WriteString(" values ")
	for i, row := range s.Rows() {
		if i > 0 {
			b.WriteString(", ")
		}
		var values []string
		for _, v := range row {
			values = append(values, w.term(v))
		}
		b.WriteString("(" + strings.Join(values, ", ") + ")")
	}
	if !s.Conflict.Present() {
		return
	}
	b.WriteString(" on conflict (" + quoted(s.Conflict.Target) + ") do ")
	if s.Conflict.Action == stmt.DoNothing {
		b.WriteString("nothing")
		return
	}
	b.WriteString("update set " + w.set(s.Conflict.Set) + w.where("", s.Conflict.Where, nil))
}

func quoted(names []stmt.Name) string {
	var all []string
	for _, n := range names {
		all = append(all, Quote(n.Value))
	}
	return strings.Join(all, ", ")
}

func (w *ReturningWrite) set(set []stmt.Assignment) string {
	var all []string
	for _, a := range set {
		all = append(all, Quote(a.Column.Value)+" = "+w.term(a.Value))
	}
	return strings.Join(all, ", ")
}

// where writes the conditions of the statement of the text src, from which it takes the subqueries subs.
func (w *ReturningWrite) where(src string, conditions []stmt.Condition, subs []stmt.Select) string {
	if len(conditions) == 0 {
		return ""
	}
	return " where " + w.conditions(src, conditions, subs)
}

func (w *ReturningWrite) conditions(src string, conditions []stmt.Condition, subs []stmt.Select) string {
	term := func(t stmt.Term) string {
		if t.Subquery > 0 {
			return w.subquery(src, subs[t.Subquery-1])
		}
		return w.term(t)
	}
	var texts []string
	for _, c := range conditions {
		if c.Sides != nil {
			text := "(case"
			for _, side := range c.Sides {
				text += " when " + w.conditions(src, side, subs) + " then 1"
			}
			texts = append(texts, text+" else 0 end)")
			continue
		}
		if c.Operator == stmt.OpExists {
			texts = append(texts, "exists "+w.subquery(src, subs[c.Value.Subquery-1]))
			continue
		}
		var left string
		switch {
		case c.Column.Raw != "":
			left = Quote(c.Column.Value)
		case c.Expression.Present():
			left = w.expression(c.Expression)
		default:
			left = term(c.Tested)
		}
		switch {
		case c.Operator == stmt.OpIsNull || c.Operator == stmt.OpIsNotNull:
			texts = append(texts, left+" "+c.Operator.String())
		case isIn(c), c.Operator == stmt.OpLike, c.Operator == stmt.OpNotLike:
			var list []string
			for _, t := range c.List {
				list = append(list, term(t))
			}
			write := inList
			if c.Operator == stmt.OpLike || c.Operator == stmt.OpNotLike {
				write = likeText
			}
			texts = append(texts, write(left, c.Operator, list, slices.ContainsFunc(c.List, func(t stmt.Term) bool { return computed(t.Expression) })))
		case c.ValueFirst:
			texts = append(texts, term(c.Value)+" "+c.Operator.Swapped().String()+" "+left)
		default:
			texts = append(texts, left+" "+c.Operator.String()+" "+term(c.Value))
		}
	}
	return chain(texts)
}

// subquery writes q as src has it, with a value for each parameter.
func (w *ReturningWrite) subquery(src string, q stmt.Select) string {
	n, text, at := 0, "", q.Span.Start
	for _, tok := range token.Tokens(src) {
		if tok.Kind != token.Variable {
			continue
		}
		if tok.Offset >= q.Span.Start && tok.Offset < q.Span.End {
			text += src[at:tok.Offset] + valueSQL(w.args[n])
			at = tok.Offset + tok.Len
		}
		n++
	}
	return "(" + text + src[at:q.Span.End] + ")"
}

func (w *ReturningWrite) term(t stmt.Term) string {
	if t.Expression.Present() {
		return w.expression(t.Expression)
	}
	return valueSQL(BoundValue(t, w.args))
}

// raise is an expression of SQLite that fails with the error own of the operator, or of the function, of e.
func (w *ReturningWrite) raise(own string, e stmt.Expression) string {
	name := e.Kind.String()
	if e.Kind == stmt.ExprCall {
		name = e.Function.String()
	}
	return fmt.Sprintf("json_extract('{}', '%v in %v (at offset %v)')", own, name, e.Span.Start)
}

// expression writes e, whose operands it computes in the order of the text, as SQLite does.
func (w *ReturningWrite) expression(e stmt.Expression) string {
	if e.Chooses() || e.Kind == stmt.ExprAnd {
		i, lazy := 0, w.lazy
		defer func() { w.lazy = lazy }()
		return choiceText(e, func(o stmt.Expression) string {
			w.lazy = lazy || i >= e.Always()
			i++
			return w.expression(o)
		})
	}
	switch e.Kind {
	case stmt.ExprValue:
		return valueSQL(BoundValue(stmt.Term{Value: e.Value}, w.args))
	case stmt.ExprParameter:
		return valueSQL(w.args[e.Parameter-1])
	case stmt.ExprColumn:
		return Quote(e.Column.Value)
	case stmt.ExprExcluded:
		return "excluded." + Quote(e.Column.Value)
	case stmt.ExprCall:
		if e.Function.Current() {
			return e.Function.String() + "('now')"
		}
		x := w.expression(e.Operands[0])
		if e.Function == stmt.FuncRandomblob {
			return fmt.Sprintf("(case when coalesce(%[1]v, 0) < 1 then %[2]v else randomblob(%[1]v) end)", x, w.raise("s4ql: length of randomblob that is NULL or below 1", e))
		}
		return e.Function.String() + "(" + x + ")"
	case stmt.ExprIsNull:
		return "(" + w.expression(e.Operands[0]) + " " + e.Operator.String() + ")"
	case stmt.ExprIn:
		var list []string
		for _, o := range e.Operands[1:] {
			list = append(list, w.expression(o))
		}
		return "(" + inList(w.expression(e.Operands[0]), e.Operator, list, slices.ContainsFunc(e.Operands[1:], computed)) + ")"
	case stmt.ExprLike:
		var list []string
		for _, o := range e.Operands[1:] {
			list = append(list, w.expression(o))
		}
		return likeText(w.expression(e.Operands[0]), e.Operator, list, slices.ContainsFunc(e.Operands[1:], computed))
	case stmt.ExprNegate:
		x := w.expression(e.Operands[0])
		return fmt.Sprintf("(case when typeof(%[1]v) = 'integer' and typeof(-(%[1]v)) = 'real' then %[2]v else -(%[1]v) end)", x, w.raise(JoinOverflow, e))
	}
	l, r := w.expression(e.Operands[0]), w.expression(e.Operands[1])
	op := e.Kind.String()
	switch e.Kind {
	case stmt.ExprCompare:
		return "(" + l + " " + e.Operator.String() + " " + r + ")"
	case stmt.ExprConcat:
		if w.lazy && factored(e) {
			// SQLite computes a constant inside a call where it reaches the call.
			w.Untaken = true
			return "coalesce(" + l + " || " + r + ", null)"
		}
		return "(" + l + " || " + r + ")"
	}
	text := "(case"
	if e.Kind == stmt.ExprDivide {
		text += fmt.Sprintf(" when %v is not null and %v = 0 then %v", l, r, w.raise(JoinDivision, e))
	}
	return text + fmt.Sprintf(" when typeof(%[1]v) = 'integer' and typeof(%[2]v) = 'integer' and typeof(%[1]v %[3]v %[2]v) = 'real' then %[4]v when (%[1]v %[3]v %[2]v) in (9e999, -9e999) then %[5]v else %[1]v %[3]v %[2]v end)",
		l, r, op, w.raise(JoinOverflow, e), w.raise("s4ql: real result that is not finite", e))
}

// Kinds counts with count what the statement reached, whose answer in SQLite is the error err, as
// [ReturningError] gives it, or the rows.
func (w *ReturningWrite) Kinds(err string, rows []string, count func(kind string)) {
	form := ""
	switch s := w.s.(type) {
	case *stmt.Insert:
		form = map[bool]string{false: "insert", true: "insert of several rows"}[len(s.More) > 0]
		if s.Conflict.Present() {
			form += map[bool]string{false: " or update", true: " or nothing"}[s.Conflict.Action == stmt.DoNothing]
		}
	case *stmt.Update:
		form = "update"
	case *stmt.Delete:
		form = "delete"
	}
	if err != "" {
		if own, _, ok := strings.Cut(err, " in "); ok && strings.HasPrefix(err, "s4ql: ") {
			when := map[bool]string{false: "of a row", true: "before the first row"}[w.Early != ""]
			count(form + " that fails")
			count("error " + when + ": " + strings.TrimPrefix(own, "s4ql: "))
			return
		}
		_, message, _ := strings.Cut(err, ": ")
		message, _, _ = strings.Cut(message, ":")
		count("SQLite's error: " + message)
		return
	}
	count(form + " that returns " + []string{"no row", "a row", "several rows"}[min(len(rows), 2)])
	if len(rows) == 0 {
		return
	}
	set := map[string]bool{}
	if s, ok := w.s.(*stmt.Update); ok {
		for _, a := range s.Set {
			set[a.Column.Fold()] = true
		}
	}
	seen := map[string]bool{}
	see := func(kind string) {
		if !seen[kind] {
			seen[kind] = true
			count(kind)
		}
	}
	var nodes func(e stmt.Expression)
	nodes = func(e stmt.Expression) {
		switch e.Kind {
		case stmt.ExprValue, stmt.ExprParameter:
			see("value")
		case stmt.ExprColumn:
			if set[e.Column.Fold()] {
				see("expression over a column that the update sets")
			}
			if e.Column.Qualifier != "" {
				see("column by the name of its table")
			}
		case stmt.ExprCall:
			see("call of " + e.Function.String())
		case stmt.ExprCompare, stmt.ExprIn, stmt.ExprIsNull, stmt.ExprLike:
			see("result of " + e.Operator.String())
		default:
			see("operator " + e.Kind.String())
		}
		for _, o := range e.Operands {
			nodes(o)
		}
	}
	for _, r := range w.results {
		if r.Alias.Raw != "" {
			see("alias")
		}
		switch {
		case r.Star:
			see("* beside other result columns")
		case r.Column.Raw != "":
			see("column beside an expression")
			if r.Column.Qualifier != "" {
				see("column by the name of its table")
			}
		case r.Value.Expression.Present():
			nodes(r.Value.Expression)
		default:
			see("value alone")
		}
	}
}
