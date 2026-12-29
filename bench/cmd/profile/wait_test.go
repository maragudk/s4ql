package main

import (
	"bytes"
	"runtime/trace"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/bench"
)

func TestSpansOf(t *testing.T) {
	t.Run("should divide the time of an operation among what its goroutines did", func(t *testing.T) {
		key := opKey{"s4ql", "cloakroom/find"}
		var b bytes.Buffer
		is.NotError(t, trace.Start(&b))
		for range 3 {
			region := trace.StartRegion(t.Context(), regionOf(key))
			coat, ticket := make(chan int), make(chan int)
			go func() {
				coat <- <-ticket
			}()
			ticket <- 7
			<-coat
			trace.Log(t.Context(), bench.TraceStore, bench.TraceBegin)
			trace.Log(t.Context(), bench.TraceStore, bench.TraceEnd)
			region.End()
		}
		trace.Stop()

		all, err := spansOf(&b)
		is.NotError(t, err)
		is.Equal(t, 1, len(all))
		s := all[key]
		is.True(t, s != nil)
		is.Equal(t, 3, s.Count)
		is.Equal(t, 3, s.Goroutines)
		is.True(t, s.Total > 0 && s.Go > 0 && s.Store > 0)
		is.Equal(t, s.Total, s.Store+s.Go+s.C+s.Ready+s.Idle)
	})

	t.Run("should fail on what is no trace", func(t *testing.T) {
		_, err := spansOf(bytes.NewBufferString("a hat"))
		is.True(t, err != nil)
	})
}
