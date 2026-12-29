package drivercheck_test

import (
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// opens reports whether the outcome is s4ql's refusal of a select whose rows can come in more than one order.
func (o outcome) opens() bool {
	return o.notSupported() && (strings.Contains(o.err, stmttest.OpenUnordered) || strings.Contains(o.err, stmttest.OpenTied))
}

// rowOrder judges the outcome got of a call c of the select src that s4ql refuses for the order of its rows, or gives in a random one, by
// the rule of [stmttest.OpenRefusal] and by SQLite's rows as a multiset, and that of a call with a row_number that [stmttest.NumberedZeros]
// refuses, also in the select of an insert. It gives what is wrong, and whether nothing else judges it.
func (p *pair) rowOrder(src string, c call, runs [][]any, got outcome, o runner) (failure string, decided bool) {
	p.tb.Helper()
	s, err := stmt.Check(src)
	sel, ok := s.(*stmt.Select)
	reads := sel
	if insert, ok := s.(*stmt.Insert); ok {
		reads = insert.Select
	}
	if err != nil || reads == nil || slices.ContainsFunc(runs, func(args []any) bool { return len(args) != s.Parameters() || !reaches(src, args) }) {
		return "", false
	}
	if failure, decided := p.numbered(src, reads, runs, got, o); decided || !ok {
		return failure, decided
	}
	if sel.Random {
		return p.randomOrder(src, c, sel, runs, got, o)
	}
	for i, r := range got.runs() {
		if i >= len(runs) {
			break
		}
		refusal, err := stmttest.OpenRefusal(sel, func(n stmt.Name) stmttest.JoinTable { return p.sideOf(n, o) }, boundArgs(runs[i]))
		fail := func(format string, args ...any) (string, bool) {
			return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and %v", src, runs[i], r, fmt.Sprintf(format, args...)), true
		}
		switch {
		case err != nil && r.opens():
			// The model finds a name that SQLite does not have either, or that it does not hold.
			return fail("the model of its order fails: %v", err)
		case err != nil:
			return "", false
		case r.opens() && refusal == "" && stmttest.ReadsNested(sel):
			p.y.reached("order: open: refused over a body of bodies whose rows the model tells apart")
		case r.opens() && r.err != "s4ql: not supported: "+refusal:
			return fail("the rule %q", refusal)
		case !r.opens() && refusal != "" && !sel.Limited() && r.failed == "":
			return fail("the rule refuses it with %q", refusal)
		case !r.opens():
			return "", false
		default:
			what, _, _ := strings.Cut(refusal, " (at")
			p.y.reached("order: open: " + what)
		}
	}
	p.y.excused(excusedOpen)
	return "", true
}

// numbered is [pair.rowOrder] of a statement that reads by the select s, with a row_number that [stmttest.NumberedZeros] can refuse.
func (p *pair) numbered(src string, s *stmt.Select, runs [][]any, got outcome, o runner) (failure string, decided bool) {
	p.tb.Helper()
	refused := false
	for i, r := range got.runs() {
		if i >= len(runs) {
			break
		}
		refusals, err := stmttest.NumberedZeros(s, func(n stmt.Name) stmttest.JoinTable { return p.sideOf(n, o) }, boundArgs(runs[i]))
		switch {
		case err != nil || len(refusals) == 0:
			return "", false
		case r.failed == "":
			return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and the rules number two zeros with %q", src, runs[i], r, refusals), true
		case !r.notSupported() || !slices.Contains(refusals, r.err):
			// Another error comes first.
			return "", false
		}
		refused = true
	}
	if !refused {
		return "", false
	}
	p.y.reached("order: numbered: refused")
	p.y.excused(excusedOpen)
	return "", true
}

// randomOrder is [pair.rowOrder] of the select s in a random order.
func (p *pair) randomOrder(src string, c call, s *stmt.Select, runs [][]any, got outcome, o runner) (string, bool) {
	p.tb.Helper()
	if !got.ofRow() {
		// The rules of the select itself decide this.
		return "", false
	}
	for i, r := range got.runs() {
		if i >= len(runs) {
			break
		}
		all, plan := runs[i], callQuery
		want := run(p.tb, o, plan, firstStatement(src), [][]any{all}, mattnText)
		rows := r.rows
		has := want.rows
		if other := func(row string) bool { return strings.Contains(row, "float64:-0\"") }; slices.ContainsFunc(slices.Concat(rows, has), other) && (s.Distinct || stmttest.ReadsBody(s) || s.GroupBy != nil) {
			// Of rows that a DISTINCT, a UNION, or a group takes for one, the one that stands for them can hold the other zero.
			whole := func(all []string) []string {
				var out []string
				for _, row := range all {
					out = append(out, strings.ReplaceAll(row, "float64:-0\"", "float64:0\""))
				}
				return out
			}
			rows, has = whole(rows), whole(has)
		} else if len(r.scans) > 0 {
			rows, has = r.pairs(), want.pairs()
		}
		left := slices.Clone(has)
		of := !slices.ContainsFunc(rows, func(row string) bool {
			at := slices.Index(left, row)
			if at >= 0 {
				left = slices.Delete(left, at, at+1)
			}
			return at < 0
		})
		fail := fmt.Sprintf("%q with the arguments %#v: s4ql gives %v in a random order, and SQLite %v", src, all, r, want)
		switch {
		case want.failed != "" && r.failed != "" && r.err != "no rows" && r.ofRow():
			p.y.reached("order: random: fails")
			continue
		case r.failed != "" && r.err != "no rows" && r.ofRow() || want.failed != "":
			// Which rows are computed before a condition leaves them out, and which of two errors comes first, depends on the plan.
			p.y.reached("order: random: an error that the other does not reach")
			continue
		case r.err == "no rows" && c == callQueryRow && len(want.rows) == 0:
		case r.failed != "":
			return fail, true
		case isExecCall(c):
		case s.Limited() || c == callQueryRow:
			if len(rows) != len(has) && c != callQueryRow || c == callQueryRow && !s.Limited() && !of {
				return fail, true
			}
		case !of || len(left) > 0 || r.columns != want.columns || r.types != want.types:
			return fail, true
		}
		p.y.reached("order: random: ok")
	}
	return "", true
}

// ofRow reports whether the outcome has no error, or one that the values of a row give.
func (o outcome) ofRow() bool {
	_, evaluated := stmttest.EvaluationOf(o.err)
	return o.failed == "" || evaluated || slices.ContainsFunc([]string{"no rows", sumOverflow, "string or blob too big", "malformed JSON", "LIKE or GLOB pattern too complex"}, func(err string) bool {
		return strings.HasSuffix(o.err, err)
	})
}

// drawnRows reports whether the rows of src come in an order that s4ql draws, which another run of it gives in another one.
func drawnRows(src string) bool {
	s, err := stmt.Check(src)
	sel, ok := s.(*stmt.Select)
	return err == nil && ok && sel.Random
}
