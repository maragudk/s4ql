package drivercheck_test

import (
	_ "embed"
	"fmt"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/testshard"
)

//go:embed testdata/examples.tsv
var exampleText string

func pinnedExamples(t testing.TB) testshard.Pins {
	t.Helper()
	pins, err := testshard.Examples(exampleText)
	is.NotError(t, err)
	return pins
}

func TestPinnedExamples(t *testing.T) {
	w := newWorld(t)
	for _, e := range pinnedExamples(t) {
		t.Run(fmt.Sprintf("%s/%d", e.Run, e.Seed), func(t *testing.T) {
			t.Parallel()
			is.Equal(t, "TestGenerated", e.Test)
			is.Equal(t, e.Run, stmttest.ProfileOf(e.Seed).Name)
			y := tally{}
			generated(t, w, e.Seed, 48, y)
			e.Check(t, y)
		})
	}
}
