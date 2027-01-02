package engine

import (
	"context"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"

	"maragu.dev/s4ql/internal/sql/token"
)

// The engine makes one span for each event that it logs, statement and transaction, on the tracer of
// its options, and none on an engine without one. A span starts where the duration of its event
// starts, and ends where the event is logged, at the time that its duration ends, on the monotonic
// clock of the host, anchored to its wall clock at the start, so that span and event agree on how
// long the work took. The event is logged with the context that carries the span. A span has the
// attributes of its event under the same keys, but for the text, the duration, and the error, and
// has the status Error, with the error recorded, exactly when its event is at Warn or Error. The
// error of an event at Debug, such as SQLite's syntax error, can quote a literal of the text, so the
// span leaves it out.
//
// The span of a statement, [spanStatement], of the kind client, is a child of the span of the context
// of the call that ran the statement, and the context that the statement hands to the database
// carries it. Each statement of [Conn.ExecAll] has its own. It carries the text of its statement with
// every literal and every parameter that is not plain replaced by ?, as [spanQueryText] gives it, and
// no argument and no value of a row.
//
// The span of a transaction that spans statements, [spanTransaction], of the kind internal, is a child
// of the span of the context of its begin, and the commit or the roll back of the transaction runs
// under it, whatever context the call is given. A statement in the transaction keeps the parent that
// its own context gives it. A statement of its own has no span of a transaction.
const (
	spanStatement   = "s4ql.statement"
	spanTransaction = "s4ql.transaction"
)

// maxQueryText is the most bytes of the text of a statement that its span carries.
const maxQueryText = 1000

// startSpan with the name and the kind, as a child of the span of ctx, at the time start on the
// monotonic clock of the host, and give the context that carries it, and the time on the wall clock
// that start is. It reads the host's wall clock for each span, also of a statement without strftime;
// the time of the statement is its [moment], which is read apart.
func (e *Engine) startSpan(ctx context.Context, name string, kind trace.SpanStartOption, start time.Duration) (context.Context, trace.Span, time.Time) {
	wall := e.host.Wall().Add(start - e.host.Monotonic())
	ctx, span := e.tracer.Start(ctx, name, kind, trace.WithTimestamp(wall), ofSystem)
	return ctx, span, wall
}

// The kinds of the spans, and the attribute that every span has at its start, made once, since each allocates and a
// statement has one span at least.
var (
	kindClient   = trace.WithSpanKind(trace.SpanKindClient)
	kindInternal = trace.WithSpanKind(trace.SpanKindInternal)
	ofSystem     = trace.WithAttributes(semconv.DBSystemNameKey.String("s4ql"))
)

// eventAttrs gives the attributes of an event of a unit of work that ended with err, with its
// outcome, at its level, at the time now on the monotonic clock of the host.
type eventAttrs func(level slog.Level, outcome string, err error, now time.Duration) []slog.Attr

// unit of work of the engine, a statement or a transaction, whose event is logged and whose span
// ends with [Engine.emit].
type unit struct {
	// event is the name of the event, and attrs gives its attributes.
	event string
	attrs eventAttrs
	// span of the unit, or nil on an engine without a tracer, which started at start on the monotonic
	// clock of the host, the time wall on its wall clock.
	span  trace.Span
	start time.Duration
	wall  time.Time
	// extra gives the attributes of the span that its event does not have, or is nil.
	extra func() []attribute.KeyValue
	// panicked is the error of a unit whose event panicked, and failure the text of the status of a
	// span that failed.
	panicked error
	failure  string
}

// emit the event of the unit u, which ended with err, with ctx, if the log takes its level, and end
// its span. A span that does not record ends, and nothing else is done for it. A span that records
// gets the attributes of the event, but for [attrSQL], [attrDuration], and [attrError], and those of
// u.extra, and ends at the time that the event's duration ends; the event is logged with the context
// that carries it. If the event is at Warn or Error, the span records err and has the status Error
// with u.failure. If the attributes or the log panic, the span still ends, as a unit that failed with
// u.panicked, and the panic goes on.
func (e *Engine) emit(ctx context.Context, u unit, err error) {
	if u.span == nil || !u.span.IsRecording() {
		if u.span != nil {
			defer u.span.End()
		}
		outcome, level := outcomeOf(err)
		if !e.log.Enabled(ctx, level) {
			return
		}
		e.log.LogAttrs(ctx, level, u.event, u.attrs(level, outcome, err, e.host.Monotonic())...)
		return
	}
	ctx = trace.ContextWithSpan(ctx, u.span)
	now := e.host.Monotonic()
	outcome, level := outcomeOf(err)
	var attrs []slog.Attr
	built, logged := false, false
	defer func() {
		if !logged {
			// The attributes or the log panicked, and the panic goes on.
			err = u.panicked
			if outcome, level = outcomeOf(err); built {
				attrs = u.attrs(level, outcome, err, now)
			}
		}
		u.endSpan(attrs, level, err, now)
	}()
	attrs = u.attrs(level, outcome, err, now)
	built = true
	if e.log.Enabled(ctx, level) {
		e.log.LogAttrs(ctx, level, u.event, attrs...)
	}
	logged = true
}

// endSpan ends the span of the unit u, which ended with err at the time now on the monotonic clock,
// with the attributes attrs of its event at the level, as [Engine.emit] says. A span that does not
// record just ends.
func (u unit) endSpan(attrs []slog.Attr, level slog.Level, err error, now time.Duration) {
	if !u.span.IsRecording() {
		u.span.End()
		return
	}
	end := u.wall.Add(now - u.start)
	kvs := make([]attribute.KeyValue, 0, len(attrs)+4)
	for _, a := range attrs {
		switch a.Key {
		case attrSQL, attrDuration, attrError:
		default:
			kvs = append(kvs, keyValue(a))
		}
	}
	if u.extra != nil {
		kvs = append(kvs, u.extra()...)
	}
	u.span.SetAttributes(kvs...)
	if level >= slog.LevelWarn {
		u.span.RecordError(err, trace.WithTimestamp(end))
		u.span.SetStatus(codes.Error, u.failure)
	}
	u.span.End(trace.WithTimestamp(end))
}

// keyValue is the attribute of a span of the attribute a of an event.
func keyValue(a slog.Attr) attribute.KeyValue {
	switch v := a.Value; v.Kind() {
	case slog.KindString:
		return attribute.String(a.Key, v.String())
	case slog.KindInt64:
		return attribute.Int64(a.Key, v.Int64())
	case slog.KindBool:
		return attribute.Bool(a.Key, v.Bool())
	default:
		return attribute.String(a.Key, v.String())
	}
}

// spanQueryText of the SQL text src, for the span of its statement: its tokens, as [token.Next] reads
// them, with each literal, as [isLiteral] says, and each parameter that is not plain, as
// [isPlainParameter] says, replaced by ?, without its spaces and its comments, and with one space
// between two tokens where either stood between them, cut to [maxQueryText] bytes on the boundary of
// a character. It reports false for a text that has no text in the span: one without a token, and
// one that the lexer cannot read, because it is not valid UTF-8, or holds a NUL byte or a token that
// is [token.Illegal], such as a string without its end.
func spanQueryText(src string) (string, bool) {
	if !utf8.ValidString(src) {
		return "", false
	}
	var b strings.Builder
	gap := false
	for i := 0; i < len(src); {
		kind, n := token.Next(src[i:])
		switch {
		case kind == token.Illegal:
			return "", false
		case kind == token.Space, kind == token.Comment:
			gap = true
		case b.Len() > maxQueryText:
			// The rest is cut, and only read, so that a text that the lexer cannot read has no text.
		default:
			if gap && b.Len() > 0 {
				b.WriteByte(' ')
			}
			gap = false
			if isLiteral(kind) || kind == token.Variable && !isPlainParameter(src[i:i+n]) {
				b.WriteByte('?')
			} else {
				b.WriteString(src[i : i+n])
			}
		}
		i += n
	}
	s := b.String()
	if len(s) <= maxQueryText {
		return s, s != ""
	}
	cut := maxQueryText
	for !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

// isLiteral reports whether a token of the kind is a literal value, which the text of a span leaves
// out: a number, a string, or a blob. NULL, CURRENT_TIME and its kind, and TRUE and FALSE, which the
// lexer reads as names, are kept: they say what the statement does, and are no data.
func isLiteral(kind token.Kind) bool {
	switch kind {
	case token.Integer, token.Float, token.QNumber, token.String, token.Blob:
		return true
	}
	return false
}

// isPlainParameter reports whether the text of a token of the kind [token.Variable], as [token.Next]
// reads it, is a parameter that the text of a span keeps as it is written: ?, ? and digits, or :, @,
// or $ and a name of ASCII letters, digits, and _. Any other parameter, such as #a, $a::b, :a$b, or
// $a(hunter2), holds more than such a name, up to text in parentheses, and the span replaces it by
// ?. The lexer reads ? only with digits after it, and every other first byte of a parameter only
// with more after it, so a parameter is plain exactly when it does not start with # and has nothing
// but letters, digits, and _ after its first byte.
func isPlainParameter(text string) bool {
	if text[0] == '#' {
		return false
	}
	for _, c := range []byte(text[1:]) {
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', c == '_':
		default:
			return false
		}
	}
	return true
}
