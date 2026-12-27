package drivercheck_test

import (
	"fmt"
	"slices"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// nestedOutcome judges the outcome got of the call c of the text src, the statement s of [stmttest.Nested], with the
// arguments of each run, on o, by what SQLite gives there: its error, the rows of a select, in their order if it has
// an ORDER BY, which leaves none open in the profile, or the rows and the count of a write. One that the profile
// draws for its refusal is judged by [pair.judgeRefusal]. It gives what is wrong, or "".
func (p *pair) nestedOutcome(src string, c call, s stmt.Statement, runs [][]any, got outcome, o runner) string {
	tb := p.tb
	tb.Helper()
	before, _ := stages(c)
	sel, isSelect := s.(*stmt.Select)
	if len(got.runs()) != len(runs) {
		return fmt.Sprintf("%q with %v runs: s4ql gives %v", src, len(runs), got)
	}
	for i, r := range got.runs() {
		r.next = nil
		wrong := func(format string, args ...any) string {
			return fmt.Sprintf("%q: s4ql gives %v, and %v", src, r.full(), fmt.Sprintf(format, args...))
		}
		want, _ := p.pinnedPrepare(src, o)
		if p.join.Refusal != "" && r.notSupported() {
			p.y.excused(excusedListedRefusal)
			continue
		}
		if want == "" && !isSelect && p.tx != nil && p.tx.readOnly {
			_, err := o.ExecContext(tb.Context(), firstStatement(src), runs[i]...)
			if err == nil {
				return wrong("SQLite runs it in the read-only transaction")
			}
			want = mattnText(tb, err)
		}
		p.y.compared()
		if want != "" {
			if r.failed != before || r.err != want {
				return wrong("SQLite fails it with %q", want)
			}
			p.y.reached("nested: " + p.join.NestedKind(want, false))
			continue
		}
		some := len(r.rows) > 0
		if isSelect {
			if failure := p.unorderedOutcome(src, c, boundArgs(runs[i]), runs[i], r, o, "nested: select compared with SQLite"); failure != "" {
				return wrong("%v", failure)
			}
			if sel.OrderBy != nil && r.affected == "" {
				rows, err := p.joinQuery(o)(firstStatement(src), boundArgs(runs[i]))
				if c == callQueryRow {
					rows = rows[:min(1, len(rows))]
				}
				if err != nil || !slices.Equal(joinTexts(tb, r.rows), rows) {
					return wrong("SQLite gives the rows %q in order (%v)", rows, err)
				}
			}
		} else if failure := p.writeOutcome(src, c, s, runs[i], r, o, nil); failure != "" {
			return wrong("%v", failure)
		}
		p.y.reached("nested: " + p.join.NestedKind("", some))
		if p.join.Follows != "" {
			p.y.reached("nested: follows a refusal: " + p.join.Follows)
		}
	}
	return ""
}
