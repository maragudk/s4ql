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
// attributes of its event under the same keys, but for the text and the duration, and has the
// status Error, with the error recorded, exactly when its event is at Warn or Error.
//
// The span of a statement, [spanStatement], of the kind client, is a child of the span of the context
// of the call that ran the statement, and the context that the statement hands to the storage core
// carries it, so that its commit is below it. Each statement of [Conn.ExecAll] has its own. It
// carries the text of its statement with every literal replaced by ?, as [queryText] gives it, and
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
// that start is.
func (e *Engine) startSpan(ctx context.Context, name string, kind trace.SpanKind, start time.Duration) (context.Context, trace.Span, time.Time) {
	wall := e.host.Wall().Add(start - e.host.Monotonic())
	ctx, span := e.tracer.Start(ctx, name, trace.WithSpanKind(kind), trace.WithTimestamp(wall),
		trace.WithAttributes(semconv.DBSystemNameKey.String("s4ql")))
	return ctx, span, wall
}

// endSpan ends span, which started at the time wall on the wall clock, after the duration of its
// event, with the attributes of its event, but for [attrSQL] and [attrDuration], and extra. If
// failed, it records err and has the status Error with the text failure.
func endSpan(span trace.Span, wall time.Time, duration time.Duration, attrs []slog.Attr, extra []attribute.KeyValue, failed bool, err error, failure string) {
	end := wall.Add(duration)
	kvs := make([]attribute.KeyValue, 0, len(attrs)+len(extra))
	for _, a := range attrs {
		if a.Key == attrSQL || a.Key == attrDuration {
			continue
		}
		kvs = append(kvs, keyValue(a))
	}
	span.SetAttributes(append(kvs, extra...)...)
	if failed {
		span.RecordError(err, trace.WithTimestamp(end))
		span.SetStatus(codes.Error, failure)
	}
	span.End(trace.WithTimestamp(end))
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

// queryText of the SQL text src, for the span of its statement: its tokens, as the lexer of package
// token reads them, with each literal replaced by ?, as [isLiteral] says, without its spaces and its
// comments, and with one space between two tokens where either stood between them, cut to
// [maxQueryText] bytes on the boundary of a character. It reports false for a text that the lexer
// cannot read: one that is not valid UTF-8, or that holds a NUL byte or a token that is Illegal, such
// as a string without its end; such a text has no text in the span.
func queryText(src string) (string, bool) {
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
			if isLiteral(kind) {
				b.WriteByte('?')
			} else {
				b.WriteString(src[i : i+n])
			}
		}
		i += n
	}
	s := b.String()
	if len(s) <= maxQueryText {
		return s, true
	}
	cut := maxQueryText
	for !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

// isLiteral reports whether a token of the kind is a literal value, which the text of a span leaves
// out: a number, a string, or a blob. NULL, TRUE, FALSE, and CURRENT_TIME and its kind are kept,
// since they say what the statement does and hold no value of the application's.
func isLiteral(kind token.Kind) bool {
	switch kind {
	case token.Integer, token.Float, token.QNumber, token.String, token.Blob:
		return true
	}
	return false
}
