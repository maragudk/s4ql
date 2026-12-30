package core_test

import (
	_ "embed"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/testshard"
)

//go:embed testdata/replays.tsv
var replayText string

func TestSeedReplays(t *testing.T) {
	rows, err := testshard.Replays(replayText)
	is.NotError(t, err)
	for _, r := range rows {
		t.Run(r.Name(), func(t *testing.T) {
			t.Parallel()
			t.Logf("%s #%s (%s): %s", r.Date, r.PR, r.Source, r.Reason)
			if r.Test == "TestSimulation" {
				w := replayWork(t, r.Workload)
				first, second := simulate(t, r.Seed, w), simulate(t, r.Seed, w)
				is.Equal(t, first.hash(), second.hash())
				is.EqualSlice(t, nil, first.violations())
				return
			}
			is.Equal(t, "TestSimulation_plantedBugs", r.Test)
			i := slices.IndexFunc(plantedBugs, func(b plantedBug) bool { return b.bug == r.Bug })
			is.True(t, i >= 0, r.Bug)
			bug := plantedBugs[i]
			w := bug.workload
			clean := w
			clean.options = clean.options.Unplanted()
			if v := simulate(t, r.Seed, clean).violations(); len(v) > 0 {
				t.Fatal(v)
			}
			if r.Mode == "control" {
				is.NotNil(t, bug.control)
				if v := simulate(t, r.Seed, *bug.control).violations(); len(v) > 0 {
					t.Fatal(v)
				}
				return
			}
			if r.Mode == "clean" {
				return
			}
			s := simulate(t, r.Seed, w)
			v := s.violations()
			if r.Mode == "trace" {
				for range 2 {
					again := simulate(t, r.Seed, w)
					is.Equal(t, s.hash(), again.hash())
					is.EqualSlice(t, v, again.violations())
				}
			}
			if len(v) == 0 && r.State == "miss" {
				t.Log("historical seed no longer detects the bug")
				return
			}
			if s.panicked() || !slices.ContainsFunc(v, func(v string) bool {
				return slices.ContainsFunc(bug.symptoms, func(symptom string) bool { return strings.Contains(v, symptom) })
			}) {
				t.Errorf("no listed detection %s: %v", r.Name(), v)
			}
		})
	}
}
