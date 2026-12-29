package stmttest

import (
	"testing"

	"maragu.dev/is"
)

func TestFiltersSubtests(t *testing.T) {
	for _, test := range []struct {
		name, test, pattern string
		expected            bool
	}{
		{"should be false without a pattern", "TestDifferential", "", false},
		{"should be false for a pattern of tests", "TestDifferential", "^(TestDifferential|TestSimulation)$", false},
		{"should be true for a pattern of the subtests", "TestDifferential", "TestDifferential/sequences/cte-1", true},
		{"should be false for a pattern that chooses the subtest itself", "TestMergedRuns/should_save", "TestMergedRuns/should", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			is.Equal(t, test.expected, filtersSubtests(test.test, test.pattern))
		})
	}
}
