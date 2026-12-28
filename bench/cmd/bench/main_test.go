package main

import (
	"os"
	"path/filepath"
	"testing"

	"maragu.dev/is"
)

func TestStart(t *testing.T) {
	t.Run("should refuse wrong arguments before it runs anything", func(t *testing.T) {
		for _, args := range [][]string{
			nil,
			{"measure"},
			{"compare", "one.json"},
			{"compare", "no-such.json", "no-such.json"},
			{"run", "extra"},
			{"run", "-repetitions", "0"},
			{"run", "-dry-run", "-scale", "huge"},
			{"run", "-dry-run", "-weights", "ranges/no-such=1"},
			{"run", "-weights", "ranges/faint"},
			{"run", "-profile", t.TempDir()},
		} {
			is.True(t, start(t.Context(), args) != nil)
		}
	})

	t.Run("should write profiles of a run that writes no result", func(t *testing.T) {
		dir := t.TempDir()

		is.NotError(t, start(t.Context(), []string{"run", "-dry-run", "-profile", dir, "-scale", "tiny", "-workloads", "cloakroom", "-operations", "20", "-repetitions", "1"}))

		for _, name := range []string{"cpu.pprof", "allocs.pprof"} {
			info, err := os.Stat(filepath.Join(dir, name))
			is.NotError(t, err)
			is.True(t, info.Size() > 0)
		}
	})
}
