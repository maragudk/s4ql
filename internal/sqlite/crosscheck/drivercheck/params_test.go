package drivercheck_test

import (
	"database/sql"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// numberedText is the text src with the arguments of each run as s4ql's side of a generated sequence runs it, with
// its parameters as numbers or names, and what turns its outcome into one of the plain text.
type numberedText struct {
	src   string
	runs  [][]any
	typed *stmttest.Typed
}

// typed gives the text src with the arguments of each run as they are, for a pair that is not one of a
// generated sequence and for one text in four, and otherwise as [stmttest.Retype] writes them, or as the
// generated call says where its arguments fit each run, with arguments of [sql.Named] for those by name.
func (p *pair) typed(src string, runs [][]any) numberedText {
	plain := numberedText{src: src, runs: runs}
	if !p.retypes || len(runs) == 0 || slices.ContainsFunc(runs, func(args []any) bool { return named(args) >= 0 }) {
		return plain
	}
	same := func(i, j int) bool {
		return !slices.ContainsFunc(runs, func(args []any) bool { return !reflect.DeepEqual(args[i], args[j]) })
	}
	var y stmttest.Typed
	if force := p.join.Typed; force != nil && force.Plain == src && !slices.ContainsFunc(runs, func(args []any) bool { return len(args) != force.Arguments() }) && force.Fits(same) {
		y = *force
	} else {
		h := fnv.New64a()
		_, _ = h.Write([]byte(src))
		r := rand.New(rand.NewPCG(h.Sum64(), 2))
		if r.IntN(4) == 0 {
			return plain
		}
		n, strict := len(runs[0]), false
		for _, args := range runs {
			strict = strict || len(args) != n || argumentRefusal(args) != "" || driverRefusal(args) != ""
		}
		var ok bool
		if y, ok = stmttest.Retype(r, src, n, same, strict); !ok {
			return plain
		}
	}
	text := numberedText{src: y.Src, typed: &y}
	for _, args := range runs {
		text.runs = append(text.runs, typedArguments(y, args))
	}
	if slices.ContainsFunc(y.Names, digits) {
		return plain
	}
	p.asDrawn = p.join.Typed != nil && y.Src == p.join.Typed.Src
	p.y.reached("typed: " + y.Kind)
	return text
}

// digits reports whether the name does not begin with a letter, as database/sql needs it.
func digits(name string) bool { return name != "" && name[0]|0x20 < 'a' }

// typedArguments are the arguments of the text of y for the arguments args of its plain one.
func typedArguments(y stmttest.Typed, args []any) []any {
	var given []any
	for i, take := range y.Takes {
		var v any = stmttest.UnreadArgument
		if take >= 0 {
			v = args[take]
		}
		if y.Names != nil {
			v = sql.Named(y.Names[i], v)
		}
		given = append(given, v)
	}
	return given
}

// plain gives the outcome of the typed text as one of the plain text.
func (t numberedText) plain(o outcome) outcome {
	if t.typed == nil {
		return o
	}
	o.columns = t.typed.Text(o.columns)
	if strings.HasPrefix(o.err, "s4ql: ") {
		o.err = t.typed.Message(o.err)
	} else {
		o.err = t.typed.Text(o.err)
	}
	next := slices.Clone(o.next)
	for i := range next {
		next[i] = t.plain(next[i])
	}
	o.next = next
	return o
}

// countParams counts what the call c of [stmttest.Params] reached with the outcome o, if it ran with the
// parameters that c says, as [stmttest.ParamKinds] names it.
func (p *pair) countParams(c stmttest.Call, o outcome) {
	if !p.asDrawn {
		return
	}
	kind := "SQLite's error"
	switch {
	case o.failed == "":
		kind = "ok"
	case o.notSupported():
		kind = "not supported"
	case strings.HasPrefix(o.err, "s4ql: "):
		kind = "evaluation error"
	}
	stmttest.ParamKinds(c, kind, func(kind string) { p.y.reached("params: " + kind) })
}

// failedAt gives, for the outcome o of the typed text of several statements, the function that gives it as one
// of the plain text whose failure is that of the statement of a number, from 0. It is nil for a plain text.
func (t numberedText) failedAt(o outcome) func(i int) outcome {
	if t.typed == nil {
		return nil
	}
	parts, _ := stmt.Split(t.src)
	return func(i int) outcome {
		if i >= 0 && i < len(parts) {
			t.typed.FailedIn(parts[i].Span.Start, parts[i].Span.End)
		}
		return t.plain(o)
	}
}

// params runs the call c, of the profile of parameters, that no plain text judges, on both sides, and gives
// what is wrong, or "", and whether it is such a call: one whose arguments are not one for each parameter,
// which s4ql must refuse as [stmttest.Call.Wrong] says, and one whose terms are the same because their
// parameter is one, whose rows, in order, must be mattn's.
func (p *pair) params(c stmttest.Call) (string, bool) {
	tb := p.tb
	tb.Helper()
	direct := c.Typed != nil && c.Typed.Direct
	if c.Wrong == "" && !direct {
		return "", false
	}
	if slices.ContainsFunc(c.Named, digits) || direct && slices.ContainsFunc(c.Typed.Names, digits) {
		return "", true
	}
	through := callExec
	if c.Query {
		through = callQuery
	}
	s, o, _ := p.where(through, c.Src)
	if p.tx != nil && p.tx.sRows != nil {
		if failure := p.closeRows(); failure != "" {
			return failure, true
		}
	}
	if c.Wrong != "" {
		args := slices.Clone(c.Args)
		for i, name := range c.Named {
			if name != "" {
				args[i] = sql.Named(name, args[i])
			}
		}
		for _, through := range []call{through, map[bool]call{false: callPrepareExec, true: callPrepareQuery}[c.Query]} {
			got := run(tb, s, through, c.Src, [][]any{args}, wrongText)
			if got.err != c.Wrong || got.failed == "prepare" {
				return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and the rule is %v", c.Src, args, got, c.Wrong), true
			}
		}
		p.y.reached("params: wrong arguments: " + c.Fault)
		return p.compareTables(), true
	}
	got := run(tb, s, through, c.Src, [][]any{typedArguments(*c.Typed, c.Args)}, s4qlText)
	want := run(tb, o, through, c.Src, [][]any{c.Args}, mattnText)
	if got.notSupported() {
		// The NULL of a LIMIT.
		checked, err := stmt.Check(c.Src)
		is.NotError(tb, err)
		limit := checked.(*stmt.Select).Limit.Parameter
		if limit == 0 || c.Args[limit-1] != nil || !strings.Contains(got.err, fmt.Sprintf(" argument %v, which is NULL, for LIMIT,", strings.TrimPrefix(checked.ParameterNames()[limit-1], "?"))) {
			return fmt.Sprintf("%q with %#v: s4ql gives %v", c.Src, c.Args, got), true
		}
		return "", true
	}
	if strings.HasPrefix(got.err, "s4ql: integer overflow in ") && slices.ContainsFunc(want.rows, func(row string) bool { return strings.Contains(row, "float64:") }) {
		// SQLite goes on with a real.
		return "", true
	}
	if got.failed == "rows" && want.failed == "query" && len(got.before) == 0 {
		// An error of the first row comes from Query of mattn's driver, and from the first Next of s4ql's.
		want.failed = "rows"
	}
	if got.full() != want.full() || !slices.Equal(got.rows, want.rows) {
		return fmt.Sprintf("%q with %#v: s4ql gives %v, and mattn %v", c.Src, c.Args, got.full(), want.full()), true
	}
	p.y.reached("params: terms that are the same by their parameter")
	return "", true
}

// wrongText is the text of the error err for arguments that are not one for each parameter.
func wrongText(_ testing.TB, err error) string {
	return err.Error()
}
