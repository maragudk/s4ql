package engine_test

import (
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"maragu.dev/s4ql/internal/engine"
)

// BenchmarkConn_trace measures a read of one row by its key and a write of one row, each a statement
// of its own on the storage core with a store in memory, without a tracer and with an SDK provider
// that records every span and exports none.
func BenchmarkConn_trace(b *testing.B) {
	for _, bench := range []struct {
		name   string
		tracer trace.Tracer
	}{
		{name: "without a tracer"},
		{name: "with a tracer", tracer: sdktrace.NewTracerProvider().Tracer("maragu.dev/s4ql")},
	} {
		b.Run("read, "+bench.name, func(b *testing.B) {
			i := newInstance(b, engine.Options{Tracer: bench.tracer})
			if a := i.exec(t1); a.err != "" {
				b.Fatal(a.err)
			}
			if a := i.exec("insert into t1 (v1) values (1)"); a.err != "" {
				b.Fatal(a.err)
			}
			b.ReportAllocs()
			for b.Loop() {
				rows, err := i.c.Query(b.Context(), "select * from t1 where v1 = 1")
				if err != nil {
					b.Fatal(err)
				}
				for _, err := range rows.All() {
					if err != nil {
						b.Fatal(err)
					}
				}
			}
		})

		b.Run("write, "+bench.name, func(b *testing.B) {
			i := newInstance(b, engine.Options{Tracer: bench.tracer})
			if a := i.exec(t1); a.err != "" {
				b.Fatal(a.err)
			}
			b.ReportAllocs()
			n := int64(0)
			for b.Loop() {
				n++
				if a := i.exec("insert into t1 (v1) values (?)", n); a.err != "" {
					b.Fatal(a.err)
				}
			}
		})
	}
}
