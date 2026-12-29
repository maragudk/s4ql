package main

import (
	"encoding/json/v2"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"maragu.dev/is"
)

func TestStart(t *testing.T) {
	t.Run("should refuse wrong arguments before it runs anything", func(t *testing.T) {
		dir := t.TempDir()
		for _, args := range [][]string{
			nil,
			{"measure"},
			{"report", "-out", dir},
			{"run"},
			{"run", "-out", filepath.Join(dir, "no-such")},
			{"run", "-out", dir, "extra"},
			{"run", "-out", dir, "-repetitions", "0"},
			{"run", "-out", dir, "-one"},
			{"run", "-out", dir, "-one", "-workloads", "cloakroom", "-kinds", "horoscope"},
		} {
			is.True(t, start(t.Context(), args, io.Discard) != nil, strings.Join(args, " "))
		}
	})

	t.Run("should refuse to summarize the profiles of two commits as one", func(t *testing.T) {
		dir := t.TempDir()
		for _, args := range [][]string{{"-kinds", "allocs", "-commit", "hat"}, {"-kinds", "wait", "-commit", "scarf"}} {
			is.NotError(t, start(t.Context(), append([]string{
				"run", "-out", dir, "-dir", t.TempDir(), "-one", "-scale", "tiny", "-workloads", "cloakroom", "-wait-operations", "100", "-alone", "1",
			}, args...), io.Discard))
		}
		is.True(t, start(t.Context(), []string{"report", "-out", dir}, io.Discard) != nil)
	})

	t.Run("should take every kind of profile of a workload, and summarize them", func(t *testing.T) {
		dir := t.TempDir()
		for _, kind := range kinds {
			is.NotError(t, start(t.Context(), []string{
				"run", "-out", dir, "-dir", t.TempDir(), "-one", "-scale", "tiny", "-workloads", "cloakroom", "-kinds", kind, "-commit", "0123456789", "-repetitions", "1", "-wait-operations", "100", "-alone", "2",
			}, io.Discard))
		}
		is.NotError(t, start(t.Context(), []string{"report", "-out", dir}, io.Discard))

		var f facts
		text, err := os.ReadFile(filepath.Join(dir, "cloakroom-wait.json"))
		is.NotError(t, err)
		is.NotError(t, json.Unmarshal(text, &f))
		// Four operations on two engines, of 100 operations on each less the warm-up.
		is.Equal(t, 8, len(f.Waits))
		runs := map[string]int{}
		for _, w := range f.Waits {
			runs[w.Key.Engine] += w.Spans.Count
			isWrite := w.Key.Operation != "cloakroom/find"
			is.Equal(t, isWrite && w.Key.Engine == "s4ql", w.Spans.Store > 0, w.Key.Operation)
		}
		is.Equal(t, 90, runs["s4ql"])
		is.Equal(t, 90, runs["SQLite"])

		found, err := filepath.Glob(filepath.Join(dir, "*-01234567-tiny-profile-*-cloakroom.txt"))
		is.NotError(t, err)
		is.Equal(t, 1, len(found))
		summary, err := os.ReadFile(found[0])
		is.NotError(t, err)
		for _, part := range []string{"Percent of the CPU time", "Where the wall time", "Allocations in Go", "cloakroom/hand-back on s4ql, allocations by site"} {
			is.True(t, strings.Contains(string(summary), part), part)
		}
	})
}
