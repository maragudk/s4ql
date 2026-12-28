package main

import (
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
		} {
			is.True(t, start(t.Context(), args) != nil)
		}
	})
}
