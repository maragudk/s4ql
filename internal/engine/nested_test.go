package engine_test

import (
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// judgeNested compares the answer got of the engine to the call c, a statement of [stmttest.Nested], with want,
// that of SQLite, and gives what differs, or "": the error with its offset, or the names of the columns and the
// rows, in their order for a select with an ORDER BY, which leaves none open in the profile. event is that of the
// statement, or nil for one whose event is not looked at: it must say how the statement ended, and how many rows
// it gave or changed. It counts with count what the statement reached.
func judgeNested(c stmttest.Call, got, want answer, changes int64, event map[string]string, count func(kind string)) string {
	fail := func(format string, args ...any) string {
		return fmt.Sprintf("%q with %#v: %v", c.Src, c.Args, fmt.Sprintf(format, args...))
	}
	s, _ := stmt.Check(c.Src)
	sel, isSelect := s.(*stmt.Select)
	rows := int64(len(got.rows))
	if !isSelect && (isChange(s) || isUpsert(s)) {
		rows = changes
	}
	switch {
	case got.err == "not supported" || got.err == evaluationError:
		return fail("the engine gives %v (%v), and SQLite %v", got.err, got.message, want)
	case want.err != "" && len(got.before) > 0:
		return fail("the engine gives the rows %q before %v, which SQLite gives before any", got.before, want.err)
	case !c.Query && want.err == "":
		want.columns, want.rows = "", nil
	}
	if got.String() != want.String() || got.offset != want.offset {
		return fail("the engine gives\n%v (%q at %v)\nand SQLite\n%v (at %v)", got, got.message, got.offset, want, want.offset)
	}
	if isSelect && sel.OrderBy != nil && !slices.Equal(got.rows, want.rows) {
		return fail("the engine gives the rows %q in order, and SQLite %q", got.rows, want.rows)
	}
	if event != nil {
		outcome := "ok"
		if want.err != "" {
			outcome, rows = "sqlite_error", 0
		}
		if event[engine.AttrOutcome] != outcome || event[engine.AttrRows] != fmt.Sprint(rows) {
			return fail("the event has the outcome %q and %q rows, for one that ends with %q and %v rows", event[engine.AttrOutcome], event[engine.AttrRows], outcome, rows)
		}
	}
	if c.Follows != "" && want.err == "" {
		count("nested: advice followed: " + c.Follows)
	}
	count("nested: " + c.NestedKind(want.err, rows > 0))
	return ""
}

// checkNested runs the call c of [stmttest.Nested], which is not a text of several statements, on both instances of
// the pair, one of which reads every row, and in SQLite, and compares each answer as [judgeNested] does, and the count
// of changes. A statement that the profile draws for its refusal must be refused with its advice, and no other may be.
func (p *pair) checkNested(c stmttest.Call) string {
	t := p.t
	t.Helper()
	instances := []*instance{p.i, p.other}
	if p.walking {
		// The other instance runs the whole text, after the instance has run its statements.
		instances = instances[:1]
	}
	var want answer
	for n, i := range instances {
		if n == 1 {
			i.e.SetPath(engine.Path{Full: true})
		}
		if i.events != nil {
			i.events.keep(true)
		}
		var got answer
		if c.Query {
			got = i.queryValues(c.Src, values(c.Args))
		} else {
			got = i.execValues(c.Src, values(c.Args))
		}
		var event map[string]string
		if i.events != nil {
			if event = i.events.keep(false); event == nil {
				return fmt.Sprintf("%q logs no event", c.Src)
			}
		}
		count := func(string) {}
		if n == 0 {
			count = p.count
			p.last = got
			p.y.add(c.Src, got)
			if c.Refusal == "" || got.err != "not supported" {
				want = p.o.run(t, c.Src, oracleArgs(c.Args)...)
			}
		}
		if c.Refusal != "" && !strings.Contains(want.err, "no such table: ") {
			if failure := judgeAdvice(c, got, func(kind string) { count("nested: " + kind) }); failure != "" {
				return fmt.Sprintf("%q: %v", c.Src, failure)
			}
			if event != nil && event[engine.AttrOutcome] != "not_supported" {
				return fmt.Sprintf("%q: the event of a refusal has the outcome %q", c.Src, event[engine.AttrOutcome])
			}
			if m := syntaxOfNotSupported(t, p.empty, c.Src); m != "" {
				return fmt.Sprintf("%q: the engine does not support it, and SQLite gives %v", c.Src, m)
			}
			continue
		}
		changes, _ := p.o.changes(t)
		if failure := judgeNested(c, got, want, changes, event, count); failure != "" {
			return failure
		}
		if i.changes != changes {
			return fmt.Sprintf("%q: the engine counts %v changes, and SQLite %v", c.Src, i.changes, changes)
		}
	}
	if c.Refusal != "" && want.err == "" {
		p.y.excused("a statement of the profile of nested names that s4ql refuses with advice")
		return ""
	}
	p.y.compared()
	p.prev, _ = p.o.changes(t)
	return ""
}

// nested checks what the engine gave for the attempt a of the statement s of [stmttest.Nested], with the text src and
// the arguments args, as [judgeNested] does, on the database of o, the state that it saw, where it runs in SQLite.
// An attempt that is nil, or whose outcome is unknown, is one of the log, which succeeded. It gives what is wrong,
// or "".
func (r *run) nested(o *oracle, a *attempt, s stmt.Statement, src string, args []any) string {
	r.t.Helper()
	if a == nil || a.state != succeeded && a.state != sqliteFailed && !a.typeRefused && a.answer.err != evaluationError {
		if want := o.run(r.t, src, args...); want.err != "" {
			return fmt.Sprintf("SQLite gives %v for a statement of the log", want)
		}
		return ""
	}
	r.mu.Lock()
	c, got, event := a.call, a.answer, a.logged
	r.mu.Unlock()
	c.Src, c.Query = src, a.query && !a.partial
	if got.err == "not supported" {
		if len(got.before) > 0 {
			return fmt.Sprintf("the engine refuses it after the rows %q", got.before)
		}
		if c.Refusal == "" {
			return fmt.Sprintf("the engine refuses it: %v", got.message)
		}
		r.event("nested: statements refused, checked against their advice")
		return judgeAdvice(c, got, func(kind string) { r.event("nested: " + kind) })
	}
	want := o.run(r.t, src, args...)
	if c.Refusal != "" && !strings.Contains(want.err, "no such table: ") {
		return judgeAdvice(c, got, nil)
	}
	changes, _ := o.changes(r.t)
	if a.partial && want.err == "" {
		return ""
	}
	if _, isSelect := s.(*stmt.Select); !isSelect && want.err == "" && (isChange(s) || isUpsert(s)) && a.changes != changes {
		return fmt.Sprintf("the engine counts %v changes, and SQLite %v", a.changes, changes)
	}
	r.event("nested: statements compared with SQLite")
	return judgeNested(c, got, want, changes, event, r.event)
}
