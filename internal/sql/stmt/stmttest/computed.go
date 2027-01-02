package stmttest

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// The values that a statement of a [Sequence] computes as it runs: the DEFAULT of an expression, which
// [Sequence.defaultExpression] draws from the stream of the area of the defaults, and randomblob in
// the WHERE and the SET, which the hooks that [Sequence.randomHooks] wraps draw from the stream of
// the area of randomblob.

// RandomSites of the statement s: whether it calls randomblob in the SET of an update, and whether
// it calls it on a side or an element of IN of a condition of its WHERE or of the WHERE of a
// subquery.
func RandomSites(s stmt.Statement) (set, where bool) {
	if u, ok := s.(*stmt.Update); ok {
		set = slices.ContainsFunc(u.Set, func(a stmt.Assignment) bool { return a.Value.Expression.Random() })
	}
	conditions, subs := whereOf(s)
	for _, q := range subs {
		conditions = append(conditions[:len(conditions):len(conditions)], q.Where...)
	}
	for _, c := range conditions {
		where = where || c.Expression.Random() || c.Value.Expression.Random() || slices.ContainsFunc(c.List, func(t stmt.Term) bool { return t.Expression.Random() })
	}
	return set, where
}

// RandomLengths of the statement s: the numbers, from 1, of the parameters in the length of a call
// of randomblob in the SET of an update and in the conditions of its WHERE and of the WHERE of its
// subqueries, or nil. A run of the statement again keeps their arguments, since another integer
// could ask both s4ql and SQLite for a blob of up to the length limit, a gigabyte by default, for
// each row.
func RandomLengths(s stmt.Statement) []int {
	var lengths []int
	var walk func(e stmt.Expression, in bool)
	walk = func(e stmt.Expression, in bool) {
		if in && e.Kind == stmt.ExprParameter {
			lengths = append(lengths, e.Parameter)
		}
		in = in || e.Kind == stmt.ExprCall && e.Function == stmt.FuncRandomblob
		for _, o := range e.Operands {
			walk(o, in)
		}
	}
	if sel, ok := s.(*stmt.Select); ok {
		for _, r := range sel.Results {
			walk(r.Value.Expression, false)
		}
	}
	if u, ok := s.(*stmt.Update); ok {
		for _, a := range u.Set {
			walk(a.Value.Expression, false)
		}
	}
	conditions, subs := whereOf(s)
	for _, q := range subs {
		for _, r := range q.Results {
			walk(r.Value.Expression, false)
		}
		conditions = append(conditions[:len(conditions):len(conditions)], q.Where...)
	}
	for _, c := range conditions {
		walk(c.Expression, false)
		walk(c.Value.Expression, false)
		for _, t := range c.List {
			walk(t.Expression, false)
		}
	}
	return lengths
}

// Unserved gives the text src of a statement as SQLite runs it for s4ql's order: with a unary +
// before each column that a condition of its WHERE, or of the WHERE of a subquery, compares with a
// value that calls randomblob, on either side. It also gives a function that turns an offset in that
// text into the offset in src, where an offset of a + is that of the column after it.
//
// s4ql computes such a value anew for each row that reaches it, and it never serves the access, so
// its error comes only where a row reaches the call. SQLite's planner may use the comparison as the
// bound of a search of the key or of an index, and computes the value once for that, before any row,
// so that a length past the length limit fails with `string or blob too big` also on an empty table.
// SQLite uses no comparison of +column for its access, and + changes nothing else that s4ql
// accepts: the collation of the column stays, and its affinity, which + drops, would convert only a
// value of another class than the column's, such as a text compared with a column of a number, which
// s4ql refuses. A list of IN keeps its text: with + SQLite would compare it element by element and
// stop at the first that is equal, where s4ql computes every element. A text that the pass refuses,
// such as one that wraps a statement in a query of SQLite's own, or that has no such condition, is
// src itself.
//
// The subquery of EXISTS in a select list without an alias keeps its text, since SQLite names the
// column of the result after that text: there SQLite's plan may still compute a value once for its
// search.
func Unserved(src string) (string, func(int) int) {
	same := func(n int) int { return n }
	if !strings.Contains(strings.ToLower(src), "randomblob") {
		return src, same
	}
	s, err := stmt.Check(src)
	if err != nil || s == nil {
		return src, same
	}
	conditions, subs := whereOf(s)
	var results []stmt.ResultColumn
	if sel, ok := s.(*stmt.Select); ok {
		results = sel.Results
	}
	for _, q := range subs {
		listed := slices.ContainsFunc(results, func(r stmt.ResultColumn) bool {
			return r.Alias.Raw == "" && r.Value.Span.Start <= q.Span.Start && q.Span.End <= r.Value.Span.End
		})
		if !listed {
			conditions = append(conditions[:len(conditions):len(conditions)], q.Where...)
		}
	}
	var at []int
	for _, c := range conditions {
		if c.Column.Raw != "" && c.Value.Expression.Random() {
			at = append(at, c.Column.Offset)
		}
	}
	if at == nil {
		return src, same
	}
	slices.Sort(at)
	var b strings.Builder
	last := 0
	for _, n := range at {
		b.WriteString(src[last:n])
		b.WriteByte('+')
		last = n
	}
	b.WriteString(src[last:])
	return b.String(), func(n int) int {
		before := 0
		for j, p := range at {
			if p+j < n {
				before++
			}
		}
		return n - before
	}
}

// randomblobNode of the length n.
func randomblobNode(n stmt.Expression) stmt.Expression {
	return callNode(stmt.FuncRandomblob, n)
}

// strftimeNode of the format f.
func strftimeNode(f stmt.Expression) stmt.Expression {
	return callNode(stmt.FuncStrftime, f)
}

// integerNode of n.
func integerNode(n int64) stmt.Expression {
	return valueNode(stmt.Integer(n))
}

// defaultExpression of a column of the type t, for its DEFAULT, drawn from r, of literals that are
// never NULL, zero, or negative, which the generator writes as literals, as
// [Generator.withDefaultExpression] says. Of integers, a sum, a difference, or a product of small
// integers, which meet the keys that an insert gives, a negation of one, the largest integer plus
// one, which overflows, and a division by a difference that is zero. Of reals, the same of reals and
// integers, and a product that is not finite. Of text, a concatenation, lower, hex of a blob, and
// strftime of a format, also one that gives NULL and lower of one, goqite's id
// 'm_' || lower(hex(randomblob(16))), hex of randomblob, hex of strftime, hex of randomblob of a
// length that is not above 0, which fails, and, one time in 24, hex of a randomblob of about half of
// [LengthLimit] bytes, which is too long under that limit. Of a blob, randomblob of a small length, of
// a product, of a difference that is not above 0, which fails, and, one time in ten, of about
// [LengthLimit] bytes. The formats of strftime are goqite's, the specifiers alone and together, and
// three that give NULL: a specifier that SQLite does not have, a % at the end, and one beside it. So each default either fails, gives NULL, or gives a value of the type of its
// column, also on the key, where an insert that computes it twice meets the row of the first.
func (q *Sequence) defaultExpression(r Rand, t stmt.Type) stmt.Expression {
	small := func() stmt.Expression { return integerNode(int64(1 + r.IntN(9))) }
	length := func() stmt.Expression {
		switch r.IntN(10) {
		case 0, 1:
			n := int64(1 + r.IntN(3))
			return operatorNode(stmt.ExprSubtract, integerNode(n), integerNode(n+int64(r.IntN(3))))
		case 2:
			return operatorNode(stmt.ExprMultiply, small(), small())
		}
		return integerNode([]int64{1, 2, 4, 8, 16, 16, 32}[r.IntN(7)])
	}
	switch t {
	case stmt.TypeInt, stmt.TypeInteger:
		switch r.IntN(10) {
		case 0:
			return operatorNode(stmt.ExprAdd, integerNode(math.MaxInt64), small())
		case 1:
			x := small()
			return operatorNode(stmt.ExprDivide, small(), operatorNode(stmt.ExprSubtract, x, x))
		case 2:
			return stmt.Expression{Kind: stmt.ExprNegate, Operands: []stmt.Expression{operatorNode(stmt.ExprMultiply, small(), small())}}
		}
		return operatorNode([]stmt.ExpressionKind{stmt.ExprAdd, stmt.ExprSubtract, stmt.ExprMultiply, stmt.ExprDivide}[r.IntN(4)], small(), small())
	case stmt.TypeReal:
		real := func() stmt.Expression { return valueNode(stmt.Real([]float64{0.5, 1.5, 2.25, 100.125}[r.IntN(4)])) }
		switch r.IntN(10) {
		case 0:
			return operatorNode(stmt.ExprMultiply, valueNode(stmt.Real(1e308)), valueNode(stmt.Real(10)))
		case 1:
			x := real()
			return operatorNode(stmt.ExprDivide, real(), operatorNode(stmt.ExprSubtract, x, x))
		case 2:
			return stmt.Expression{Kind: stmt.ExprNegate, Operands: []stmt.Expression{operatorNode(stmt.ExprAdd, real(), small())}}
		case 3:
			// It is -0.0, which no row can store.
			return operatorNode(stmt.ExprMultiply, valueNode(stmt.Real(0)), integerNode(-1))
		}
		x, y := real(), real()
		if r.IntN(2) == 0 {
			y = small()
		}
		return operatorNode([]stmt.ExpressionKind{stmt.ExprAdd, stmt.ExprSubtract, stmt.ExprMultiply, stmt.ExprDivide}[r.IntN(4)], x, y)
	case stmt.TypeText:
		piece := func() stmt.Expression { return valueNode(stmt.Text(textPieces[r.IntN(len(textPieces))])) }
		formats := []string{"%Y-%m-%dT%H:%M:%fZ", "%Y-%m-%dT%H:%M:%fZ", "%Y", "%s", "%J", "%f", "%j %H:%M", "%G-W%V-%u", "%%", "", "%Q", "%", "%Y %E"}
		format := func() stmt.Expression { return valueNode(stmt.Text(formats[r.IntN(len(formats))])) }
		switch r.IntN(12) {
		case 0:
			return concatNode(piece(), piece())
		case 1:
			return lowerNode(valueNode(stmt.Text(randomCase(r, "AbC"))))
		case 2:
			return hexNode(valueNode(stmt.Blob{byte(r.IntN(256)), byte(r.IntN(256))}))
		case 3, 4, 5:
			return strftimeNode(format())
		case 6:
			return strftimeNode(lowerNode(format()))
		case 7:
			return concatNode(valueNode(stmt.Text("m_")), lowerNode(hexNode(randomblobNode(integerNode(16)))))
		case 8:
			return hexNode(randomblobNode(length()))
		case 9:
			return hexNode(strftimeNode(format()))
		case 10:
			if r.IntN(2) == 0 {
				return hexNode(randomblobNode(integerNode(int64(LengthLimit/2 - 1 + r.IntN(3)))))
			}
		}
		return concatNode(strftimeNode(format()), piece())
	}
	if r.IntN(10) == 0 {
		return randomblobNode(integerNode(int64(LengthLimit - 1 + r.IntN(3))))
	}
	return randomblobNode(length())
}

// draftSequence opens every other sequence of [Profile.MetDefaults] with the table drafts, whose column n has a default that
// fails, or that is NULL where the column does not take it. The inserts after its setup leave n out and give a key that the table
// has, so that both the default and the key are due to fail. A random table rarely has a default that fails and a row beside it.
func draftSequence(r Rand) []Call {
	if r.IntN(2) != 0 {
		return nil
	}
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	n := pick("n int default (6 / (2 - 2))", "n int default (9223372036854775807 + 1)", "n text default (hex(randomblob(1 - 1)))", "n text not null default (strftime('%Q'))")
	value := "'n'"
	if strings.HasPrefix(n, "n int") {
		value = "1"
	}
	setup := []string{"create table if not exists drafts (k int primary key, " + n + ", v int) strict, without rowid"}
	keys := []int{1, 2, 3}
	shuffle(r, keys)
	for _, k := range keys {
		setup = append(setup, fmt.Sprintf("insert into drafts values (%v, %v, %v) on conflict (k) do nothing", k, value, r.IntN(3)))
	}
	again := Call{Src: strings.Join(setup, "; "), Statements: len(setup), Each: true}
	var calls []Call
	for _, src := range setup {
		calls = append(calls, Call{Src: src, Supported: true})
		again.Supports = append(again.Supports, true)
	}
	calls = append(calls, again)
	for range 2 {
		calls = append(calls, Call{Src: fmt.Sprintf("insert into drafts (k, v) values (%v, %v)", 1+r.IntN(3), r.IntN(3)), Supported: true})
	}
	return calls
}

// randomHooks wrap the hooks of the WHERE of a select, of an update, and of a delete, so that their
// conditions and assignments call randomblob, as [Sequence.randomWhere] and [Sequence.randomSet]
// draw it. The assignments are drawn first, then the conditions.
func (q *Sequence) randomHooks() {
	where, update, del := q.g.Where, q.g.Update, q.g.Delete
	q.g.Where = func(table stmt.Name) []stmt.Condition {
		return q.randomWhere(table, where(table))
	}
	q.g.Update = func(table stmt.Name) ([]stmt.Assignment, []stmt.Condition) {
		set, cs := update(table)
		set = q.randomSet(table, set)
		return set, q.randomWhere(table, cs)
	}
	q.g.Delete = func(table stmt.Name) []stmt.Condition {
		return q.randomWhere(table, del(table))
	}
}

// randomLength of a randomblob, drawn from r, in 16 draws: ten times a small integer, which the
// generator writes as a literal or as a ?, as it writes any value; once a product of two; twice a
// difference that is not above 0, which fails with an evaluation error for each row that computes
// it; once a length of the length limit, one byte short of it, or one byte over it, which is too
// long under that limit; and twice, as a fault of the area one time in two, NULL, text, or a blob,
// which the generator writes as a ? and s4ql refuses or fails for, and else a small integer.
func (q *Sequence) randomLength(r Rand) stmt.Expression {
	small := func() stmt.Expression { return integerNode(int64(1 + r.IntN(8))) }
	switch n := r.IntN(16); {
	case n < 10:
		return integerNode([]int64{1, 2, 4, 4, 8, 16, 32}[r.IntN(7)])
	case n < 11:
		return operatorNode(stmt.ExprMultiply, small(), small())
	case n < 13:
		x := int64(1 + r.IntN(4))
		return operatorNode(stmt.ExprSubtract, integerNode(x), integerNode(x+int64(r.IntN(3))))
	case n < 14:
		return integerNode(int64(LengthLimit - 1 + r.IntN(3)))
	case q.fault(r, areaRandom, 2):
		return valueNode([]stmt.Value{stmt.Null{}, stmt.Text("4"), stmt.Blob("4")}[r.IntN(3)])
	}
	return small()
}

// randomOf a column of the class, drawn from r: for a BLOB column randomblob, and for a TEXT column
// hex of randomblob, or one time in four goqite's id 'm_' || lower(hex(randomblob(16))); or, for a column of
// a number, as a fault of the area one time in six, randomblob, which s4ql refuses, and else no
// expression.
func (q *Sequence) randomOf(r Rand, class string) stmt.Expression {
	switch class {
	case classBlob:
		return randomblobNode(q.randomLength(r))
	case classText:
		if r.IntN(4) == 0 {
			return concatNode(valueNode(stmt.Text("m_")), lowerNode(hexNode(randomblobNode(integerNode(16)))))
		}
		return hexNode(randomblobNode(q.randomLength(r)))
	}
	if q.fault(r, areaRandom, 6) {
		return randomblobNode(q.randomLength(r))
	}
	return stmt.Expression{}
}

// randomWhere gives the conditions cs of a WHERE of table, of a select, an update, or a delete, with
// one comparison in [Profile.Random] that is not a test for NULL, has no expression and no subquery,
// and is of a column of the shape, compared with randomblob, as [Sequence.randomOf] draws it for the
// class of the column; for a BLOB column one time in four hex of the column compared with hex of
// randomblob. A comparison that gets no expression stays as it was.
func (q *Sequence) randomWhere(table stmt.Name, cs []stmt.Condition) []stmt.Condition {
	r, p := q.rRandom, q.profile
	if len(cs) == 0 {
		return cs
	}
	shape := q.shapeOf(table)
	cs = slices.Clone(cs)
	for i, c := range cs {
		if !slices.Contains(comparisons, c.Operator) || c.Expression.Present() || c.Value.Expression.Present() || c.Value.Subquery > 0 || r.IntN(p.Random) != 0 {
			continue
		}
		column := columnOfShape(shape, nameOf(c.Column.Raw, 0).Fold())
		if column == nil {
			continue
		}
		class := classOf(column, nil)
		e := q.randomOf(r, class)
		if !e.Present() {
			continue
		}
		if class == classBlob && r.IntN(4) == 0 {
			cs[i].Column, cs[i].Expression = stmt.Name{}, hexNode(columnNode(c.Column.Raw))
			e = hexNode(e)
		}
		cs[i].Value = stmt.Term{Expression: e}
	}
	return cs
}

// randomSet gives the assignments set of an update of table with one in [Profile.Random] that has
// no expression and is of a column of the shape given randomblob, as [Sequence.randomOf] draws it for
// the class of the column. An assignment that gets no expression stays as it was.
func (q *Sequence) randomSet(table stmt.Name, set []stmt.Assignment) []stmt.Assignment {
	r, p := q.rRandom, q.profile
	shape := q.shapeOf(table)
	set = slices.Clone(set)
	for i, a := range set {
		if a.Value.Expression.Present() || r.IntN(p.Random) != 0 {
			continue
		}
		column := columnOfShape(shape, nameOf(a.Column.Raw, 0).Fold())
		if column == nil {
			continue
		}
		if e := q.randomOf(r, classOf(column, nil)); e.Present() {
			set[i].Value = stmt.Term{Expression: e}
		}
	}
	return set
}

// RandomRefused are texts that the statement pass refuses for their randomblob, with %[1]v for the
// name of a table and %[2]v for that of a column, each the refusal of the text that its comment names.
var RandomRefused = []string{
	"select * from %[1]v where %[2]v = randomblob(0)",                                                 // length of randomblob below 1
	"update %[1]v set %[2]v = randomblob(-4)",                                                         // length of randomblob below 1
	"delete from %[1]v where %[2]v = randomblob(1.5)",                                                 // real as the length of randomblob
	"update %[1]v set %[2]v = randomblob('4')",                                                        // text as the length of randomblob
	"select * from %[1]v where %[2]v = randomblob(x'04')",                                             // blob as the length of randomblob
	"update %[1]v set %[2]v = randomblob(null)",                                                       // NULL as the length of randomblob
	"select * from %[1]v where %[2]v = randomblob(randomblob(4))",                                     // blob as the length of randomblob
	"update %[1]v set %[2]v = randomblob(4) || 'a'",                                                   // blob in a concatenation
	"select * from %[1]v where %[2]v = randomblob(4) + 1",                                             // blob in arithmetic
	"update %[1]v set %[2]v = lower(randomblob(4))",                                                   // blob as an argument
	"select * from %[1]v where %[2]v = randomblob()",                                                  // wrong number of arguments
	"update %[1]v set %[2]v = randomblob(4, 4)",                                                       // wrong number of arguments
	"select * from %[1]v where %[2]v = random()",                                                      // random other than randomblob
	"insert into %[1]v values (randomblob(0))",                                                        // length of randomblob below 1
	"delete from %[1]v returning randomblob(4)",                                                       // runs
	"create index r on %[1]v (randomblob(4))",                                                         // index on an expression
	"select * from %[1]v where %[2]v = randomblob((4))",                                               // parentheses
	"create table %[1]v (%[2]v blob primary key default (randomblob(2.5 * 2))) strict, without rowid", // real as the length of randomblob
	"select * from %[1]v where randomblob(4) is null",                                                 // function call
	"create table %[1]v (%[2]v int primary key default (random()))",                                   // random other than randomblob
}
