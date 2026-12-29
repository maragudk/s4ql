package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
	"hegel.dev/go/hegel"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/host"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/token"
)

func TestSpanQueryText(t *testing.T) {
	long := "select " + strings.Repeat("c, ", 400) + "c from t"
	cases := []struct {
		name, src, want string
		ok              bool
	}{
		{"should keep a text without literals as it is", "select c1 from t1 where c1 = ?", "select c1 from t1 where c1 = ?", true},
		{"should replace an integer, a string, a real, and a blob each by ?", "insert into t values (1, 'a''b', 1.5e3, x'0aff')", "insert into t values (?, ?, ?, ?)", true},
		{"should replace a hexadecimal integer and a number with digit separators", "select 0x1F, 1_000, .5 from t", "select ?, ?, ? from t", true},
		{"should replace a position in GROUP BY and in ORDER BY, which is a literal too", "select g, count(*) from t group by 1 order by 2 desc, 1", "select g, count(*) from t group by ? order by ? desc, ?", true},
		{"should keep the sign of a number in front of its ?", "update t set c = -5 where k = +7", "update t set c = -? where k = +?", true},
		{"should keep NULL, TRUE, FALSE, and the keywords of the clock", "select null, true, false, current_timestamp from t where c is not null", "select null, true, false, current_timestamp from t where c is not null", true},
		{"should keep the parameters of every plain form", "select ?, ?0, ?90, :azAZ09_, @_, $C3 from t", "select ?, ?0, ?90, :azAZ09_, @_, $C3 from t", true},
		{"should replace a parameter in the form of Tcl, whose parentheses can hold any text, by ?", "select $a(hunter2), :b(x'00'), @c(--) from t", "select ?, ?, ? from t", true},
		{"should replace a parameter with :: in its name by ?", "select $a::hunter2, :b::c from t", "select ?, ? from t", true},
		{"should replace a parameter that starts with # by ?", "select #hunter2 from t", "select ? from t", true},
		{"should replace a parameter with a $ or a character beyond ASCII in its name by ?", "select :a$hunter2, $é, @x_é from t", "select ?, ?, ? from t", true},
		{"should keep names, also quoted ones that look like literals", `select "1", [x'00'], ` + "`'a'`" + ` from "t 1"`, `select "1", [x'00'], ` + "`'a'`" + ` from "t 1"`, true},
		{"should collapse whitespace between tokens to one space, and drop it at the ends", "  select\n\tc1 ,c2\r\n  from   t1  ", "select c1 ,c2 from t1", true},
		{"should keep tokens that touch without a space", "select f(c1)||'x' from t1", "select f(c1)||? from t1", true},
		{"should drop comments, with a space where one stood between two tokens", "select/* a 'secret' */c1 -- 42\nfrom t1;", "select c1 from t1;", true},
		{"should drop a comment at the end of the text", "select 1 -- the end", "select ?", true},
		{"should give nothing for a text of only whitespace and comments", " /* x */ -- y", "", false},
		{"should give nothing for the empty text", "", "", false},
		{"should give nothing for a long text that the lexer cannot read after the cut", long + " 'unterminated", "", false},
		{"should give nothing for an unterminated string", "select 'abc", "", false},
		{"should give nothing for an unterminated quoted name", `select "abc`, "", false},
		{"should give nothing for a byte that is no token", "select c1 from t1 where c1 = 1 !", "", false},
		{"should give nothing for a NUL byte", "select 1\x00 from t", "", false},
		{"should give nothing for text that is not UTF-8", "select '\xff' from t", "", false},
		{"should give nothing for a number followed by a letter", "select 1a from t", "", false},
		{"should cut a long text to 1000 bytes", long, long[:1000], true},
		{"should cut on a rune boundary", strings.Repeat("a", 999) + "é", strings.Repeat("a", 999), true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := spanQueryText(c.src)
			is.Equal(t, c.ok, ok)
			is.Equal(t, c.want, got)
		})
	}
}

// TestHegel_spanQueryText checks the laws of [spanQueryText] for the texts that [drawSQL] writes, which are
// mostly tokens that the lexer reads, and now and then a text of any characters: for a text that the
// lexer reads, the result lexes again, holds no token that can hold data, as [heldData] says, and has
// the tokens of the text that are not spaces or comments, in their order, with a ? in the place of
// each literal and of each parameter that is not plain; for any other text, there is no result.
func TestHegel_spanQueryText(t *testing.T) {
	hegel.Test(t, func(ht *hegel.T) {
		src := drawSQL(ht)
		got, ok := spanQueryText(src)
		want, readable := placeheld(src)
		if !readable || len(want) == 0 {
			if ok {
				ht.Fatalf("a result %q for the text %q, which the lexer cannot read or which has no token", got, src)
			}
			return
		}
		if !ok {
			ht.Fatalf("no result for the text %q, which the lexer reads", src)
		}
		if len(got) > maxQueryText {
			ht.Fatalf("a result of %v bytes for %q", len(got), src)
		}
		if len(strings.Join(want, " ")) > maxQueryText {
			// The result may be cut, and its last token with it: only its length is a law then.
			return
		}
		again, readable := placeheld(got)
		if !readable {
			ht.Fatalf("the result %q of %q does not lex", got, src)
		}
		if tk, held := heldData(got); held {
			ht.Fatalf("the result %q of %q holds the token %q, which can hold data", got, src, tk)
		}
		if strings.Join(again, "\x00") != strings.Join(want, "\x00") {
			ht.Fatalf("the result %q of %q has the tokens %q, not %q", got, src, again, want)
		}
	}, hegelOptions(1000)...)
}

// FuzzSpanQueryText checks the laws of [TestHegel_spanQueryText] for any text.
func FuzzSpanQueryText(f *testing.F) {
	for _, s := range []string{strings.Repeat("select c1, ", 100) + "'a", strings.Repeat("x'00', ", 200), "select 1", "insert into t values (1, 'a', x'00', 1.5, 1_0)", "select/**/c -- x\nfrom t", "select 'a", "\xff", "?'a'", ":a'b'", "x'00'x'00'", "select $a(hunter2) from t", "select :a::b, #c, @d$e"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		got, ok := spanQueryText(src)
		want, readable := placeheld(src)
		is.Equal(t, readable && len(want) > 0, ok, src)
		if !ok {
			return
		}
		is.True(t, len(got) <= maxQueryText && utf8.ValidString(got), got)
		if len(strings.Join(want, " ")) > maxQueryText {
			return
		}
		again, readable := placeheld(got)
		is.True(t, readable, got)
		tk, held := heldData(got)
		is.True(t, !held, fmt.Sprintf("the result %q holds the token %q, which can hold data", got, tk))
		is.Equal(t, strings.Join(want, "\x00"), strings.Join(again, "\x00"), got)
	})
}

// hegelOptions of the property-based checks of this file: the same cases on every run and every
// machine, and no directory of failing examples written beside the package.
func hegelOptions(cases int) []hegel.Option {
	return []hegel.Option{hegel.WithTestCases(cases), hegel.WithDerandomize(true), hegel.WithDatabase("")}
}

// placeheld gives the texts of the tokens of src, as the lexer reads them, without spaces and
// comments, and with ? for each literal and for each parameter that [plainParameter] does not match,
// and reports whether the lexer reads src: whether it is valid UTF-8 and every token of it is legal.
func placeheld(src string) ([]string, bool) {
	if !utf8.ValidString(src) {
		return nil, false
	}
	var texts []string
	end := 0
	for _, tk := range token.Tokens(src) {
		end = tk.Offset + tk.Len
		switch {
		case tk.Kind == token.Illegal:
			return nil, false
		case tk.Kind == token.Space, tk.Kind == token.Comment:
		case literalKinds[tk.Kind], tk.Kind == token.Variable && !plainParameter.MatchString(tk.Text(src)):
			texts = append(texts, "?")
		default:
			texts = append(texts, tk.Text(src))
		}
	}
	return texts, end == len(src)
}

// literalKinds are the kinds of the tokens that are literal values, which the text of a span
// replaces: numbers, strings, and blobs.
var literalKinds = map[token.Kind]bool{token.Integer: true, token.Float: true, token.QNumber: true, token.String: true, token.Blob: true}

// plainParameter matches the text of a parameter that the text of a span keeps as it is written: ?,
// ? and digits, or :, @, or $ and a name of ASCII letters, digits, and _.
var plainParameter = regexp.MustCompile(`^(\?[0-9]*|[:@$][A-Za-z0-9_]+)$`)

// heldData gives the first token of src that can hold data of the application's, and reports whether
// there is one: a token that is not a keyword, a name, an operator, a punctuation mark, a space, a
// comment, or a parameter that [plainParameter] matches. A literal is such a token, and so is a
// parameter such as $a(hunter2), $a::b, or #a, and every kind that this list does not name.
func heldData(src string) (string, bool) {
	for _, tk := range token.Tokens(src) {
		switch {
		case tk.Kind.IsKeyword(), tk.Kind == token.ID, tk.Kind == token.Space, tk.Kind == token.Comment:
		case token.Semi <= tk.Kind && tk.Kind <= token.GE:
			// An operator or a punctuation mark.
		case tk.Kind == token.Variable && plainParameter.MatchString(tk.Text(src)):
		default:
			return tk.Text(src), true
		}
	}
	return "", false
}

// drawSQL draws a text: one time in ten, any characters, and otherwise a series of tokens of every
// kind that the lexer reads, with nothing, whitespace, or a comment between two of them.
func drawSQL(tc hegel.TestCase) string {
	if hegel.Draw(tc, hegel.WeightedBooleans(0.1)) {
		return hegel.Draw(tc, hegel.Text().MaxSize(40))
	}
	pieces := hegel.OneOf(
		hegel.SampledFrom([]string{"select", "from", "where", "insert", "into", "values", "update", "set", "delete", "and", "or", "not",
			"null", "true", "false", "is", "in", "current_date", "returning", "on", "conflict", "do", "nothing", "order", "by", "limit"}),
		hegel.SampledFrom([]string{"t1", "c1", "_x", "é", `"a b"`, `"x""y"`, "[q]", "`b`", `"1"`, "[x'00']"}),
		hegel.SampledFrom([]string{"0", "7", "123", "0x1f", "0XAB", "1.5", ".5", "5.", "1e3", "1.5E-7", "1_000", "0x1_f", "9223372036854775808"}),
		hegel.SampledFrom([]string{"''", "'a'", "'it''s'", "'é'", "' '", "'--'", "'/*'", "x''", "X'0aFF'", "x'00'"}),
		hegel.SampledFrom([]string{"?", "?1", "?12", ":a", "@b", "$c", ":_1", "@B9", "$d::e", "$f(g)", "#h", "$a(hunter2)", ":b(x'00')",
			"@c(--)", "$x(/*)", "$é", ":a$b", "@a::b::c", "#1"}),
		hegel.SampledFrom([]string{";", "(", ")", ",", ".", "+", "-", "*", "/", "%", "||", "->", "->>", "&", "|", "~", "<<", ">>",
			"=", "==", "<>", "!=", "<", "<=", ">", ">="}),
	)
	gaps := hegel.SampledFrom([]string{"", "", "", " ", "  ", "\n", "\t", "\r\n", "/* c */", "/**/", "-- c\n", "/* '1' */"})
	n := hegel.Draw(tc, hegel.Integers(0, 12))
	var b strings.Builder
	if hegel.Draw(tc, hegel.WeightedBooleans(0.05)) {
		// A text longer than the most that a span carries, whose end is cut.
		b.WriteString(strings.Repeat("select c1, ", 100))
	}
	b.WriteString(hegel.Draw(tc, gaps))
	for range n {
		b.WriteString(hegel.Draw(tc, pieces))
		b.WriteString(hegel.Draw(tc, gaps))
	}
	if hegel.Draw(tc, hegel.WeightedBooleans(0.1)) {
		b.WriteString("-- the end")
	}
	return b.String()
}

func TestReport_span(t *testing.T) {
	newTable := func() *fake {
		return newFake().with("t", []string{"k", "w"}, []int64{1, 10}, []int64{2, 20}).index("i", "t", 1)
	}

	t.Run("should make one span of each statement, as a child of the caller's span, with the attributes, the duration, and the context of its event", func(t *testing.T) {
		for _, c := range []struct {
			src, text, kind, table, outcome string
			query                           bool
		}{
			{src: "create table u (k int primary key) strict, without rowid", text: "create table u (k int primary key) strict, without rowid", kind: "create_table", table: "u", outcome: "ok"},
			{src: "drop table t", text: "drop table t", kind: "drop_table", table: "t", outcome: "ok"},
			{src: "create index j on t (w)", text: "create index j on t (w)", kind: "create_index", table: "t", outcome: "ok"},
			{src: "drop index i", text: "drop index i", kind: "drop_index", outcome: "ok"},
			{src: "alter table t add column c text not null default 'a secret'", text: "alter table t add column c text not null default ?", kind: "add_column", table: "t", outcome: "ok"},
			{src: "alter table t drop column w", text: "alter table t drop column w", kind: "drop_column", table: "t", outcome: "not_supported"},
			{src: "alter table t rename column w to c", text: "alter table t rename column w to c", kind: "rename_column", table: "t", outcome: "ok"},
			{src: "alter table t rename to u", text: "alter table t rename to u", kind: "rename_table", table: "t", outcome: "ok"},
			{src: "insert into t values (5, 'a secret')", text: "insert into t values (?, ?)", kind: "insert", table: "t", outcome: "not_supported"},
			{src: "insert into t values (5, 50) returning *", text: "insert into t values (?, ?) returning *", kind: "insert", table: "t", outcome: "ok", query: true},
			{src: "insert into t values (1, 50)", text: "insert into t values (?, ?)", kind: "insert", table: "t", outcome: "sqlite_error"},
			{src: "update t set w = 50 where k = 2", text: "update t set w = ? where k = ?", kind: "update", table: "t", outcome: "ok"},
			{src: "delete from t where w = 20", text: "delete from t where w = ?", kind: "delete", table: "t", outcome: "ok"},
			{src: "select * from t where k > 1 order by k -- a comment", text: "select * from t where k > ? order by k", kind: "select", table: "t", outcome: "ok", query: true},
			{src: "select * from t where k > 1 order by k", text: "select * from t where k > ? order by k", kind: "select", table: "t", outcome: "ok"},
			{src: "select * from nosuch", text: "select * from nosuch", kind: "select", table: "nosuch", outcome: "sqlite_error"},
			{src: "select * from t where k = ?", text: "select * from t where k = ?", kind: "select", table: "t", outcome: "wrong_arguments"},
			{src: "delete from t where 10 / (w - 10) > 0", text: "delete from t where ? / (w - ?) > ?", kind: "delete", table: "t", outcome: "evaluation_error"},
			{src: "delete from t where k = (select k from t where w > 0)", text: "delete from t where k = (select k from t where w > ?)", kind: "delete", table: "t", outcome: "evaluation_error"},
			{src: "select * from t where k = (select k from t)", text: "select * from t where k = (select k from t)", kind: "select", table: "t", outcome: "evaluation_error"},
			{src: "selec 1", text: "selec ?", outcome: "sqlite_error"},
			{src: "select 'a secret", outcome: "sqlite_error"},
			{src: " -- nothing", outcome: "no_statement"},
		} {
			t.Run(c.src, func(t *testing.T) {
				d := &spied{fake: newTable()}
				tr := newTraced(t, d)
				ctx, caller := tr.tracer.Start(t.Context(), "caller")
				if c.query {
					rows, err := tr.conn.Query(ctx, c.src)
					is.NotError(t, err)
					if c.kind == "select" {
						is.Equal(t, 0, len(tr.statements()), "the span ends with the rows")
					}
					is.NotError(t, rows.Close())
				} else {
					_, _ = tr.conn.Exec(ctx, c.src)
				}
				spans := tr.statements()
				is.Equal(t, 1, len(spans))
				e := tr.events.last(t)
				is.Equal(t, c.outcome, e.attrs[attrOutcome])
				tr.check(t, spans[0], e, caller.SpanContext(), c.kind, c.table, c.text, c.text != "")
				_, ok := e.attrs[attrSQL]
				is.True(t, ok, "the event keeps its text")
				is.Equal(t, 0, len(tr.named(spanTransaction)), "a statement of its own has no span of a transaction")
				is.Equal(t, c.kind != "" && c.outcome != "wrong_arguments", len(d.calls) > 0, "the statement reaches the database")
				for _, call := range d.calls {
					is.True(t, spans[0].SpanContext().Equal(call), "the database is called in the span of the statement")
				}
			})
		}
	})

	t.Run("should give a statement that failed with an error of the core the status Error, with the error", func(t *testing.T) {
		f := newTable()
		tr := newTraced(t, f)
		f.beginFails = core.ErrBusy
		_, err := tr.conn.Exec(t.Context(), "insert into t values (5, 50)")
		is.True(t, errors.Is(err, core.ErrBusy))
		e := tr.events.last(t)
		is.Equal(t, slog.LevelWarn, e.level)
		tr.check(t, tr.statements()[0], e, trace.SpanContext{}, "insert", "t", "insert into t values (?, ?)", true)
	})

	t.Run("should give a statement whose context ended no status, as its event is at Debug", func(t *testing.T) {
		tr := newTraced(t, newTable())
		is.NotError(t, tr.conn.Begin(t.Context()))
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := tr.conn.Exec(ctx, "insert into t values (5, 50)")
		is.True(t, errors.Is(err, context.Canceled))
		e := tr.events.last(t)
		is.Equal(t, "canceled", e.attrs[attrOutcome])
		tr.check(t, tr.statements()[0], e, trace.SpanContext{}, "insert", "t", "insert into t values (?, ?)", true)
	})

	t.Run("should end the span of a statement that panicked with the status Error, also for the rows of a query", func(t *testing.T) {
		for _, c := range []struct {
			name, src, kind string
			set             func(f *fake)
			query           bool
		}{
			{name: "write", src: "insert into t values (5, 50)", kind: "insert", set: func(f *fake) { f.insertPanics = true }},
			{name: "scan, through Exec", src: "select * from t order by k", kind: "select", set: func(f *fake) { f.scanPanics = 1 }},
			{name: "scan, through Query", src: "select * from t order by k", kind: "select", set: func(f *fake) { f.scanPanics = 1 }, query: true},
		} {
			t.Run(c.name, func(t *testing.T) {
				f := newTable()
				tr := newTraced(t, f)
				c.set(f)
				func() {
					defer func() { is.True(t, recover() != nil) }()
					if !c.query {
						_, _ = tr.conn.Exec(t.Context(), c.src)
						return
					}
					rows, err := tr.conn.Query(t.Context(), c.src)
					is.NotError(t, err)
					for _, err := range rows.All() {
						is.NotError(t, err)
					}
				}()
				e := tr.events.last(t)
				is.Equal(t, "internal_error", e.attrs[attrOutcome])
				tr.check(t, tr.statements()[0], e, trace.SpanContext{}, c.kind, "t", mustSpanQueryText(t, c.src), true)
			})
		}
	})

	t.Run("should end the span of a statement whose log panics, with the status Error", func(t *testing.T) {
		tr := newTraced(t, newTable())
		tr.events.panics = true
		func() {
			defer func() { is.Equal(t, any(errLogPanics), recover()) }()
			_, _ = tr.conn.Exec(t.Context(), "insert into t values (5, 50)")
		}()
		spans := tr.statements()
		is.Equal(t, 1, len(spans))
		is.Equal(t, codes.Error, spans[0].Status().Code)
		is.Equal(t, "statement failed", spans[0].Status().Description)
		is.Equal(t, "internal_error", attributesOf(spans[0])[attrOutcome])
		is.Equal(t, errPanicked.Error(), exceptionOf(spans[0]))
	})

	t.Run("should make one span for each statement of a text of several, each with its own text, and one for a statement that Split refused", func(t *testing.T) {
		d := &spied{fake: newTable()}
		tr := newTraced(t, d)
		ctx, caller := tr.tracer.Start(t.Context(), "caller")
		_, err := tr.conn.ExecAll(ctx, "insert into t values (5, 50); update t set w = 7 where k = 5;\nselect * from t order by k; select 'a secret")
		is.True(t, err != nil)
		spans := tr.statements()
		is.Equal(t, 4, len(spans))
		texts := []string{"insert into t values (?, ?);", "update t set w = ? where k = ?;", "select * from t order by k;", ""}
		kinds := []string{"insert", "update", "select", ""}
		for i, s := range spans {
			table := "t"
			if kinds[i] == "" {
				table = ""
			}
			tr.check(t, s, tr.events.events[i], caller.SpanContext(), kinds[i], table, texts[i], texts[i] != "")
		}
		// Each of the three statements that ran called the database in its own span, and only there.
		called := map[trace.SpanID]bool{}
		for _, call := range d.calls {
			called[call.SpanID()] = true
		}
		is.Equal(t, 3, len(called))
		for _, s := range spans[:3] {
			is.True(t, called[s.SpanContext().SpanID()])
		}
	})

	t.Run("should make a span of a text that fails before any statement runs", func(t *testing.T) {
		tr := newTraced(t, newTable())
		_, err := tr.conn.ExecAll(t.Context(), "select * from t; select * from t", s4qlpb.Value_builder{Integer: new(int64(1))}.Build())
		is.True(t, errors.Is(err, ErrArguments))
		spans := tr.statements()
		is.Equal(t, 1, len(spans))
		tr.check(t, spans[0], tr.events.last(t), trace.SpanContext{}, "", "", "select * from t; select * from t", true)
	})

	t.Run("should make no span, and log each event with the caller's context, on an engine without a tracer or with the no-op tracer", func(t *testing.T) {
		for _, tracer := range []trace.Tracer{nil, noop.NewTracerProvider().Tracer("")} {
			sr := tracetest.NewSpanRecorder()
			caller := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr)).Tracer("test")
			h := &spanEvents{}
			e := newEngine(newTable(), noWall{T: t, Host: host.New()}, Options{Logger: slog.New(h), Tracer: tracer})
			is.True(t, e.tracer == nil)
			conn := e.Conn()
			ctx, span := caller.Start(t.Context(), "caller")
			_, err := conn.Exec(ctx, "insert into t values (5, 50)")
			is.NotError(t, err)
			is.NotError(t, conn.Begin(ctx))
			is.NotError(t, conn.Commit(ctx))
			span.End()
			is.Equal(t, 1, len(sr.Ended()))
			is.Equal(t, 2, len(h.events))
			for _, e := range h.events {
				is.True(t, span.SpanContext().Equal(e.span))
			}
		}
	})

	t.Run("should end a span that does not record, and log each event once with the context that carries it", func(t *testing.T) {
		sr := tracetest.NewSpanRecorder()
		tracer := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample()), sdktrace.WithSpanProcessor(sr)).Tracer("maragu.dev/s4ql")
		h := &spanEvents{}
		conn := newEngine(newTable(), host.New(), Options{Logger: slog.New(h), Tracer: tracer}).Conn()
		_, err := conn.Exec(t.Context(), "insert into t values (5, 50)")
		is.NotError(t, err)
		is.NotError(t, conn.Begin(t.Context()))
		is.NotError(t, conn.Rollback(t.Context()))
		is.Equal(t, 0, len(sr.Started()))
		is.Equal(t, 2, len(h.events))
		for _, e := range h.events {
			is.True(t, e.span.IsValid() && !e.span.IsSampled())
		}
		is.True(t, h.events[0].span.SpanID() != h.events[1].span.SpanID())
	})

	t.Run("should start the spans of a statement and of a transaction on the wall clock at the start of their events", func(t *testing.T) {
		sr := tracetest.NewSpanRecorder()
		tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr)).Tracer("maragu.dev/s4ql")
		wall := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
		h := &walled{ticking: ticking{Host: host.New()}, wall: wall}
		conn := newEngine(newTable(), h, Options{Logger: slog.New(&spanEvents{}), Tracer: tracer}).Conn()
		// The statement starts at 1s on the monotonic clock, and its span reads the clocks at 2s, when
		// the wall clock is wall: the statement started a second before.
		_, err := conn.Exec(t.Context(), "insert into t values (5, 50)")
		is.NotError(t, err)
		spans := sr.Ended()
		is.Equal(t, 1, len(spans))
		is.True(t, spans[0].StartTime().Equal(wall.Add(-time.Second)), fmt.Sprint(spans[0].StartTime()))
		is.True(t, spans[0].EndTime().After(spans[0].StartTime()))

		// So does a transaction, whose begin waits for nothing on the fake.
		h.now = 0
		is.NotError(t, conn.Begin(t.Context()))
		is.NotError(t, conn.Rollback(t.Context()))
		spans = sr.Ended()
		is.Equal(t, 2, len(spans))
		is.True(t, spans[1].StartTime().Equal(wall.Add(-time.Second)), fmt.Sprint(spans[1].StartTime()))
	})

	t.Run("should keep the numbers and the names of parameters in the text of a span, and put neither their count nor the names of arguments in it", func(t *testing.T) {
		text := func(src string, names []string, args ...int64) (string, int) {
			tr := newTraced(t, newTable())
			values := make([]*s4qlpb.Value, len(args))
			for i, a := range args {
				values[i] = s4qlpb.Value_builder{Integer: new(a)}.Build()
			}
			_, _ = tr.conn.ExecNamed(t.Context(), src, names, values...)
			spans := tr.statements()
			is.Equal(t, 1, len(spans))
			attributes := map[string]string{}
			for _, kv := range spans[0].Attributes() {
				attributes[string(kv.Key)] = kv.Value.String()
			}
			return attributes["db.query.text"], len(attributes)
		}
		plain, count := text("insert into t values (?, ?)", nil, 1, 2)
		is.Equal(t, "insert into t values (?, ?)", plain)
		for _, src := range []string{"insert into t values (?2, ?1)", "insert into t values (:a, :b)", "insert into t values (@a, @b)", "insert into t values ($a, $b)"} {
			got, n := text(src, nil, 1, 2)
			is.Equal(t, src, got)
			is.Equal(t, count, n)
			if !strings.Contains(src, "?") {
				got, n = text(src, []string{"b", "a"}, 2, 1)
				is.Equal(t, src, got)
				is.Equal(t, count, n)
			}
		}
	})

	t.Run("should put no argument and no literal of a statement in its span, also when the statement fails", func(t *testing.T) {
		secret := "hunter2"
		for _, src := range []string{
			"insert into t values (?, 'hunter2')",
			"update t set w = ? where k = 'hunter2'",
			"select * from t where k = 'x' 'hunter2'",
			"select * from t where k = 12345 'hunter2'",
			"select 'hunter2",
			"insert into t values (1 x'68756e74657232')",
			"select * from t where k = $a(hunter2)",
			"select * from t where k = :a::hunter2",
		} {
			t.Run(src, func(t *testing.T) {
				tr := newTraced(t, newTable())
				_, _ = tr.conn.Exec(t.Context(), src, s4qlpb.Value_builder{Text: new(secret)}.Build())
				spans := tr.statements()
				is.Equal(t, 1, len(spans))
				var b strings.Builder
				for _, kv := range spans[0].Attributes() {
					b.WriteString(kv.Value.String())
				}
				for _, ev := range spans[0].Events() {
					for _, kv := range ev.Attributes {
						b.WriteString(kv.Value.String())
					}
				}
				b.WriteString(spans[0].Status().Description)
				is.True(t, !strings.Contains(b.String(), secret) && !strings.Contains(b.String(), "12345") && !strings.Contains(b.String(), "68756e"), b.String())
			})
		}
	})
}

// noWall is a host whose wall clock fails the test when it is read.
type noWall struct {
	host.Host
	T *testing.T
}

func (h noWall) Wall() time.Time {
	h.T.Error("the wall clock is read")
	return h.Host.Wall()
}

// walled is a [ticking] host whose wall clock stands at wall.
type walled struct {
	ticking
	wall time.Time
}

func (h *walled) Wall() time.Time {
	return h.wall
}

func TestTransaction_span(t *testing.T) {
	newTable := func() *spied {
		return &spied{fake: newFake().with("t", []string{"k", "w"}, []int64{1, 10})}
	}

	t.Run("should make one span of a write transaction, a child of the span of its begin, under which it commits, and leave its statements under their own parents", func(t *testing.T) {
		d := newTable()
		tr := newTraced(t, d)
		begin, caller := tr.tracer.Start(t.Context(), "begin")
		is.NotError(t, tr.conn.Begin(begin))
		other, statement := tr.tracer.Start(t.Context(), "statement")
		_, err := tr.conn.Exec(other, "insert into t values (5, 50)")
		is.NotError(t, err)
		is.Equal(t, 0, len(tr.named(spanTransaction)))
		is.NotError(t, tr.conn.Commit(t.Context()))

		statements := tr.statements()
		is.Equal(t, 1, len(statements))
		is.Equal(t, statement.SpanContext().SpanID(), statements[0].Parent().SpanID())
		is.Equal(t, "write", attributesOf(statements[0])[attrTxKind])
		spans := tr.named(spanTransaction)
		is.Equal(t, 1, len(spans))
		e := tr.events.last(t)
		is.Equal(t, eventTransaction, e.msg)
		tr.checkTx(t, spans[0], e, caller.SpanContext())
		is.Equal(t, "commit", attributesOf(spans[0])[attrTxEnd])
		is.Equal(t, "1", attributesOf(spans[0])[attrTxWrites])
		is.Equal(t, 1, len(d.ends))
		is.True(t, spans[0].SpanContext().Equal(d.ends[0]))
	})

	t.Run("should give a roll back that the caller asked for no status, and roll back under the span", func(t *testing.T) {
		d := newTable()
		tr := newTraced(t, d)
		is.NotError(t, tr.conn.Begin(t.Context()))
		is.NotError(t, tr.conn.Rollback(t.Context()))
		spans := tr.named(spanTransaction)
		is.Equal(t, 1, len(spans))
		tr.checkTx(t, spans[0], tr.events.last(t), trace.SpanContext{})
		is.Equal(t, "rollback", attributesOf(spans[0])[attrTxEnd])
		is.True(t, spans[0].SpanContext().Equal(d.ends[0]))
	})

	t.Run("should give a transaction whose commit failed with an error of the core the status Error", func(t *testing.T) {
		d := newTable()
		tr := newTraced(t, d)
		is.NotError(t, tr.conn.Begin(t.Context()))
		_, err := tr.conn.Exec(t.Context(), "insert into t values (5, 50)")
		is.NotError(t, err)
		d.commitFails = core.ErrOutcomeUnknown
		is.True(t, errors.Is(tr.conn.Commit(t.Context()), core.ErrOutcomeUnknown))
		e := tr.events.last(t)
		is.Equal(t, slog.LevelWarn, e.level)
		tr.checkTx(t, tr.named(spanTransaction)[0], e, trace.SpanContext{})
	})

	t.Run("should make one span of a read-only transaction, and none of a begin that fails", func(t *testing.T) {
		d := newTable()
		tr := newTraced(t, d)
		is.NotError(t, tr.conn.BeginReadOnly(t.Context()))
		is.NotError(t, tr.conn.Commit(t.Context()))
		spans := tr.named(spanTransaction)
		is.Equal(t, 1, len(spans))
		tr.checkTx(t, spans[0], tr.events.last(t), trace.SpanContext{})
		is.Equal(t, "read_only", attributesOf(spans[0])[attrTxKind])

		d.beginFails = core.ErrBusy
		is.True(t, errors.Is(tr.conn.Begin(t.Context()), core.ErrBusy))
		is.Equal(t, 1, len(tr.named(spanTransaction)))
	})

	t.Run("should end the span of a transaction whose end waits for a loop over its rows when the loop ends", func(t *testing.T) {
		d := newTable()
		tr := newTraced(t, d)
		is.NotError(t, tr.conn.Begin(t.Context()))
		rows, err := tr.conn.Query(t.Context(), "select * from t order by k")
		is.NotError(t, err)
		sawErr := false
		for _, err := range rows.All() {
			if err != nil {
				is.Error(t, ErrTxDone, err)
				sawErr = true
				continue
			}
			is.NotError(t, tr.conn.Rollback(t.Context()))
			is.Equal(t, 0, len(tr.named(spanTransaction)))
		}
		is.True(t, sawErr)
		spans := tr.named(spanTransaction)
		is.Equal(t, 1, len(spans))
		var e spanEvent
		for _, ev := range tr.events.events {
			if ev.msg == eventTransaction {
				e = ev
			}
		}
		tr.checkTx(t, spans[0], e, trace.SpanContext{})
		is.True(t, spans[0].SpanContext().Equal(d.ends[0]))
	})

	t.Run("should end the span of a transaction whose log panics, with the status Error", func(t *testing.T) {
		tr := newTraced(t, newTable())
		is.NotError(t, tr.conn.Begin(t.Context()))
		tr.events.panics = true
		func() {
			defer func() { is.Equal(t, any(errLogPanics), recover()) }()
			_ = tr.conn.Rollback(t.Context())
		}()
		spans := tr.named(spanTransaction)
		is.Equal(t, 1, len(spans))
		is.Equal(t, codes.Error, spans[0].Status().Code)
		is.Equal(t, "transaction failed", spans[0].Status().Description)
		is.Equal(t, errTxPanicked.Error(), exceptionOf(spans[0]))
	})

	t.Run("should end the span of a transaction whose commit or roll back panics, with the status Error, and log no event of it", func(t *testing.T) {
		for _, c := range []struct {
			name string
			end  func(tr *traced, d *spied)
		}{
			{name: "commit", end: func(tr *traced, d *spied) { _ = tr.conn.Commit(t.Context()) }},
			{name: "roll back", end: func(tr *traced, d *spied) { _ = tr.conn.Rollback(t.Context()) }},
			{name: "roll back at the end of a loop over the rows", end: func(tr *traced, d *spied) {
				rows, err := tr.conn.Query(t.Context(), "select * from t order by k")
				is.NotError(t, err)
				d.panics = false
				for _, err := range rows.All() {
					if err == nil {
						d.panics = true
						is.NotError(t, tr.conn.Rollback(t.Context()))
					}
				}
			}},
		} {
			t.Run(c.name, func(t *testing.T) {
				d := newTable()
				tr := newTraced(t, d)
				is.NotError(t, tr.conn.Begin(t.Context()))
				d.panics = true
				func() {
					defer func() { is.Equal(t, any(errEndPanics), recover()) }()
					c.end(tr, d)
				}()
				spans := tr.named(spanTransaction)
				is.Equal(t, 1, len(spans))
				is.Equal(t, codes.Error, spans[0].Status().Code)
				is.Equal(t, "transaction failed", spans[0].Status().Description)
				is.Equal(t, errTxPanicked.Error(), exceptionOf(spans[0]))
				is.Equal(t, "internal_error", attributesOf(spans[0])[attrOutcome])
				for _, e := range tr.events.events {
					is.True(t, e.msg != eventTransaction, "no event of the transaction")
				}
			})
		}
	})
}

// traced is a connection of an engine whose events are recorded with the span of their context, and
// whose spans are recorded by an SDK provider of its own.
type traced struct {
	conn     *Conn
	events   *spanEvents
	recorder *tracetest.SpanRecorder
	tracer   trace.Tracer
}

// newTraced connection of an engine on d.
func newTraced(t *testing.T, d database) *traced {
	t.Helper()
	sr := tracetest.NewSpanRecorder()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr)).Tracer("maragu.dev/s4ql")
	h := &spanEvents{}
	return &traced{conn: newEngine(d, host.New(), Options{Logger: slog.New(h), Tracer: tracer}).Conn(), events: h, recorder: sr, tracer: tracer}
}

// named spans that have ended, with the name.
func (tr *traced) named(name string) []sdktrace.ReadOnlySpan {
	var spans []sdktrace.ReadOnlySpan
	for _, s := range tr.recorder.Ended() {
		if s.Name() == name {
			spans = append(spans, s)
		}
	}
	return spans
}

// statements are the spans of statements that have ended.
func (tr *traced) statements() []sdktrace.ReadOnlySpan {
	return tr.named(spanStatement)
}

// check the span s of a statement of the kind on the table, with the text if hasText, against its
// event e: a child of parent, or a root if parent is not valid, with what the event says.
func (tr *traced) check(t *testing.T, s sdktrace.ReadOnlySpan, e spanEvent, parent trace.SpanContext, kind, table, text string, hasText bool) {
	t.Helper()
	is.Equal(t, spanStatement, s.Name())
	is.Equal(t, trace.SpanKindClient, s.SpanKind())
	is.Equal(t, "maragu.dev/s4ql", s.InstrumentationScope().Name)
	want := maps.Clone(e.attrs)
	delete(want, attrSQL)
	delete(want, attrDuration)
	delete(want, attrError)
	want["db.system.name"] = "s4ql"
	if kind != "" {
		want["db.operation.name"] = kind
	}
	if table != "" {
		want["db.collection.name"] = table
	}
	if hasText {
		want["db.query.text"] = text
	}
	tr.checkSpan(t, s, e, parent, want, "statement failed")
}

// checkTx is [traced.check] of the span s of a transaction.
func (tr *traced) checkTx(t *testing.T, s sdktrace.ReadOnlySpan, e spanEvent, parent trace.SpanContext) {
	t.Helper()
	is.Equal(t, spanTransaction, s.Name())
	is.Equal(t, trace.SpanKindInternal, s.SpanKind())
	want := maps.Clone(e.attrs)
	delete(want, attrDuration)
	delete(want, attrError)
	want["db.system.name"] = "s4ql"
	tr.checkSpan(t, s, e, parent, want, "transaction failed")
}

// checkSpan checks what the spans of statements and of transactions share: the parent, the context
// of the event, the attributes want, the duration, and the status, Error with failure and the error
// recorded for an event at Warn or above.
func (tr *traced) checkSpan(t *testing.T, s sdktrace.ReadOnlySpan, e spanEvent, parent trace.SpanContext, want map[string]string, failure string) {
	t.Helper()
	if parent.IsValid() {
		is.Equal(t, parent.TraceID(), s.SpanContext().TraceID())
		is.Equal(t, parent.SpanID(), s.Parent().SpanID())
	} else {
		is.True(t, !s.Parent().IsValid(), "a root span")
	}
	is.True(t, s.SpanContext().Equal(e.span), "the event is logged with the context of its span")
	is.Equal(t, fmt.Sprint(want), fmt.Sprint(attributesOf(s)))
	types := map[slog.Kind]attribute.Type{slog.KindString: attribute.STRING, slog.KindInt64: attribute.INT64, slog.KindBool: attribute.BOOL}
	for _, kv := range s.Attributes() {
		if kind, ok := e.kinds[string(kv.Key)]; ok {
			is.Equal(t, types[kind], kv.Value.Type(), string(kv.Key))
		}
	}
	d, err := time.ParseDuration(e.attrs[attrDuration])
	is.NotError(t, err)
	is.Equal(t, d, s.EndTime().Sub(s.StartTime()))
	if e.level >= slog.LevelWarn {
		is.Equal(t, codes.Error, s.Status().Code)
		is.Equal(t, failure, s.Status().Description)
		is.Equal(t, 1, len(s.Events()))
		is.Equal(t, "exception", s.Events()[0].Name)
		is.True(t, s.Events()[0].Time.Equal(s.EndTime()))
		is.Equal(t, e.attrs[attrError], exceptionOf(s))
		return
	}
	is.Equal(t, codes.Unset, s.Status().Code)
	is.Equal(t, 0, len(s.Events()))
}

// exceptionOf the span s: the message of the error that it recorded, or "".
func exceptionOf(s sdktrace.ReadOnlySpan) string {
	for _, ev := range s.Events() {
		for _, kv := range ev.Attributes {
			if kv.Key == "exception.message" {
				return kv.Value.AsString()
			}
		}
	}
	return ""
}

// attributesOf the span s, each as the text of its value.
func attributesOf(s sdktrace.ReadOnlySpan) map[string]string {
	m := map[string]string{}
	for _, kv := range s.Attributes() {
		m[string(kv.Key)] = kv.Value.String()
	}
	return m
}

// queryTextOf src, which the lexer reads.
func mustSpanQueryText(t *testing.T, src string) string {
	t.Helper()
	text, ok := spanQueryText(src)
	is.True(t, ok)
	return text
}

// spanEvents records events, each with its attributes and the span of its context, and panics at
// each while panics is set.
type spanEvents struct {
	events []spanEvent
	panics bool
}

type spanEvent struct {
	msg   string
	level slog.Level
	attrs map[string]string
	kinds map[string]slog.Kind
	span  trace.SpanContext
}

// errLogPanics is the value of the panics of [spanEvents].
var errLogPanics = errors.New("the log panics")

func (h *spanEvents) Enabled(context.Context, slog.Level) bool { return true }
func (h *spanEvents) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *spanEvents) WithGroup(string) slog.Handler            { return h }

func (h *spanEvents) Handle(ctx context.Context, r slog.Record) error {
	if h.panics {
		panic(errLogPanics)
	}
	e := spanEvent{msg: r.Message, level: r.Level, attrs: map[string]string{}, kinds: map[string]slog.Kind{}, span: trace.SpanContextFromContext(ctx)}
	r.Attrs(func(a slog.Attr) bool {
		e.attrs[a.Key], e.kinds[a.Key] = a.Value.String(), a.Value.Kind()
		return true
	})
	h.events = append(h.events, e)
	return nil
}

// last event.
func (h *spanEvents) last(t *testing.T) spanEvent {
	t.Helper()
	is.True(t, len(h.events) > 0)
	return h.events[len(h.events)-1]
}

// spied is the fake whose write transactions record the span of the context of each commit and roll
// back, in ends, and which records the span of the context of each begin, each commit and roll
// back, and each read transaction and its end, in calls.
type spied struct {
	*fake
	ends, calls []trace.SpanContext
	// panics makes each commit and roll back panic with [errEndPanics].
	panics bool
}

// errEndPanics is the value of the panics of the commits and roll backs of [spied].
var errEndPanics = errors.New("the end panics")

func (s *spied) begin(ctx context.Context) (writeTx, error) {
	s.calls = append(s.calls, trace.SpanContextFromContext(ctx))
	w, err := s.fake.begin(ctx)
	if err != nil {
		return nil, err
	}
	return spiedTx{writeTx: w, s: s}, nil
}

func (s *spied) reader(ctx context.Context) (readConn, error) {
	r, err := s.fake.reader(ctx)
	if err != nil {
		return nil, err
	}
	return spiedReader{readConn: r, s: s}, nil
}

type spiedReader struct {
	readConn
	s *spied
}

func (r spiedReader) read(ctx context.Context) (readTx, error) {
	r.s.calls = append(r.s.calls, trace.SpanContextFromContext(ctx))
	rt, err := r.readConn.read(ctx)
	if err != nil {
		return nil, err
	}
	return spiedRead{readTx: rt, s: r.s}, nil
}

type spiedRead struct {
	readTx
	s *spied
}

func (r spiedRead) end(ctx context.Context) error {
	r.s.calls = append(r.s.calls, trace.SpanContextFromContext(ctx))
	return r.readTx.end(ctx)
}

type spiedTx struct {
	writeTx
	s *spied
}

func (x spiedTx) commit(ctx context.Context) error {
	x.s.ends = append(x.s.ends, trace.SpanContextFromContext(ctx))
	x.s.calls = append(x.s.calls, trace.SpanContextFromContext(ctx))
	if x.s.panics {
		panic(errEndPanics)
	}
	return x.writeTx.commit(ctx)
}

func (x spiedTx) rollback(ctx context.Context) error {
	x.s.ends = append(x.s.ends, trace.SpanContextFromContext(ctx))
	x.s.calls = append(x.s.calls, trace.SpanContextFromContext(ctx))
	if x.s.panics {
		panic(errEndPanics)
	}
	return x.writeTx.rollback(ctx)
}
