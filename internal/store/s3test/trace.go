package s3test

import (
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// Spans of one test, which an SDK provider of its own records, with no global state, so that tests
// that record spans can run in parallel.
type Spans struct {
	// Provider whose spans are recorded.
	Provider *sdktrace.TracerProvider
	recorder *tracetest.SpanRecorder
}

// Trace the test: the spans of the provider of the returned [Spans] are recorded, and written to the
// test's log with [WriteSpans] if the test has failed when it ends, so that a failure leaves a
// record of what went over the wire. The cleanup that writes them runs after those that the test
// registers later, such as the close of a client, so the spans that those end are written ended.
func Trace(t testing.TB) *Spans {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	s := &Spans{Provider: sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)), recorder: recorder}
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		var b strings.Builder
		WriteSpans(&b, s.Started())
		t.Log("the spans of the test:\n" + b.String())
	})
	return s
}

// Tracer of the provider, with the instrumentation scope of s4ql.
func (s *Spans) Tracer() trace.Tracer {
	return s.Provider.Tracer("maragu.dev/s4ql")
}

// Started spans, in the order in which they started, also those that have not ended.
func (s *Spans) Started() []sdktrace.ReadOnlySpan {
	started := s.recorder.Started()
	spans := make([]sdktrace.ReadOnlySpan, len(started))
	for i, span := range started {
		spans[i] = span
	}
	return spans
}

// Ended spans, in the order in which they ended.
func (s *Spans) Ended() []sdktrace.ReadOnlySpan {
	return s.recorder.Ended()
}

// WriteSpans to w, one block for each: a line with its name, its trace and span IDs and its
// parent's, its start in UTC, its duration or "not ended", and its status, then a line with its
// attributes, and a line for each of its events, with the time since the start of the span. It
// writes nothing for no spans.
func WriteSpans(w io.Writer, spans []sdktrace.ReadOnlySpan) {
	for _, s := range spans {
		duration := "not ended"
		if !s.EndTime().IsZero() {
			duration = fmt.Sprint(s.EndTime().Sub(s.StartTime()))
		}
		status := s.Status().Code.String()
		if s.Status().Description != "" {
			status += fmt.Sprintf(" %q", s.Status().Description)
		}
		_, _ = fmt.Fprintf(w, "%v trace=%v span=%v parent=%v start=%v duration=%v status=%v\n", s.Name(),
			s.SpanContext().TraceID(), s.SpanContext().SpanID(), s.Parent().SpanID(), s.StartTime().UTC().Format(time.RFC3339Nano), duration, status)
		_, _ = fmt.Fprintf(w, "\tattributes:%v\n", attributes(s.Attributes()))
		for _, e := range s.Events() {
			_, _ = fmt.Fprintf(w, "\tevent %v at +%v:%v\n", e.Name, e.Time.Sub(s.StartTime()), attributes(e.Attributes))
		}
	}
}

// attributes as " key=value" for each, with a value of a string quoted.
func attributes(kvs []attribute.KeyValue) string {
	var b strings.Builder
	for _, kv := range kvs {
		value := kv.Value.String()
		if kv.Value.Type() == attribute.STRING {
			value = fmt.Sprintf("%q", value)
		}
		b.WriteString(" " + string(kv.Key) + "=" + value)
	}
	return b.String()
}
