package engine_test

import (
	_ "embed"
	"fmt"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/testshard"
)

//go:embed testdata/replays.tsv
var replayText string

func TestSeedReplays(t *testing.T) {
	rows, err := testshard.Replays(replayText)
	is.NotError(t, err)
	bugs := simulationBugs(t)
	clean := cleanRuns{simulate: simulate}
	// A fixed address per workload and mode lets the clean runs share a
	// result even where the bug now runs in a different mode.
	controls := map[[2]string]*workload{}
	for _, r := range rows {
		key := [2]string{r.Workload, r.Mode}
		if r.Workload != "-" && controls[key] == nil {
			w := replayWork(t, r.Workload)
			w.once = r.Mode == "once" || r.Mode == "once-no-crash"
			if r.Mode == "once-no-crash" {
				w.crashes = 0
			}
			controls[key] = &w
		}
		control := controls[key]
		t.Run(r.Name(), func(t *testing.T) {
			t.Parallel()
			t.Logf("%s #%s (%s): %s", r.Date, r.PR, r.Source, r.Reason)
			found := false
			see := func(src string) {
				if !found && r.SQL != "-" && testshard.Digest(src) == r.Digest() {
					found = true
				}
			}
			if r.Test != "TestDifferential_defaults" {
				is.Equal(t, r.Profile, stmttest.ProfileOf(r.Seed).Name)
			}
			switch r.Test {
			case "TestDifferential", "TestConn_differential":
				replaySequence(t, r.Test, r.Seed, r.SQL, see)
			case "TestDifferential_defaults":
				is.Equal(t, defaultsRuns[r.Seed%2], r.Profile)
				if f := differentialDefaultsSeen(t, r.Seed, tally{}, see); f != "" {
					t.Fatal(f)
				}
			case "TestSimulation", "TestSimulation_plantedBugs":
				w := *control
				if r.Bug != "-" && r.State != "retired" {
					w.bugs = []string{r.Bug}
				}
				s := simulate(t, r.Seed, w)
				if r.Mode == "trace" {
					is.EqualSlice(t, s.lines, simulate(t, r.Seed, w).lines)
				}
				if s.r != nil {
					for _, a := range s.r.attempts {
						see(a.src)
						if a.ran != "" {
							see(a.ran)
						}
					}
				}
				v := s.violations()
				if r.Bug == "-" || r.State == "retired" {
					if len(v) > 0 {
						t.Fatal(v)
					}
					break
				}
				// The seed of a bug that now runs in another workload goes on in its own, where the list of the bug must still hold
				// what it shows.
				j := slices.IndexFunc(bugs, func(b simulationBug) bool {
					name, _, _ := strings.Cut(b.name, " of ")
					return name == r.Bug && b.profile.Name == r.Profile
				})
				if j < 0 {
					t.Fatalf("no matching bug %s", r.Name())
				}
				b := bugs[j]
				if why := clean.violations(t, r.Seed, control); len(why) > 0 {
					t.Fatal(why)
				}
				if b.profile == stmttest.Time || strings.HasPrefix(r.Bug, "valuesTime") {
					for i := range v {
						v[i] += "\n" + shiftOf(v[i])
					}
				}
				switch {
				case s.panicked():
					t.Fatalf("panic: %v", v)
				case len(v) == 0:
					if r.State != "miss" {
						t.Errorf("no detection %s", r.Name())
					} else {
						t.Log("historical seed no longer detects the bug")
					}
				case !slices.ContainsFunc(v, b.matches):
					t.Errorf("unlisted symptom %s: %v", r.Name(), v)
				}
			default:
				t.Fatal("unknown test", r.Test)
			}
			if r.SQL != "-" {
				if found {
					t.Log("original SQL")
				} else {
					t.Logf("changed SQL: no statement has digest %s", r.Digest())
				}
			}
		})
	}
}

func replaySequence(t *testing.T, test string, seed uint64, digest string, see func(string)) tally {
	t.Helper()
	n := 48
	if test == "TestConn_differential" {
		n = 60
	}
	if digest != "-" {
		q := newSequence(t, seed)
		for range max(n, q.OpeningLen()) {
			see(q.Next().Src)
		}
	}
	y := tally{}
	switch test {
	case "TestConn_differential":
		txDifferential(t, seed, n, y)
	case "TestDifferential":
		restarts, limit := variantOf(seed)
		i := newInstanceLimited(t, generatedOptions(), nil, limit)
		defer i.end()
		if f := differentialFind(t, seed, n, restarts, y, i, generatedOptions()); f != "" {
			t.Fatal(f)
		}
	default:
		t.Fatal("unknown test", test)
	}
	return y
}

//go:embed testdata/examples.tsv
var exampleText string

func pinnedExamples(t testing.TB) testshard.Pins {
	t.Helper()
	pins, err := testshard.Examples(exampleText)
	is.NotError(t, err)
	return pins
}

func TestPinnedExamples(t *testing.T) {
	for _, e := range pinnedExamples(t) {
		t.Run(fmt.Sprintf("%s/%s/%d", e.Test, e.Run, e.Seed), func(t *testing.T) {
			t.Parallel()
			p := stmttest.ProfileOf(e.Seed)
			if e.Test == "TestSimulation" {
				env, profile, _ := strings.Cut(e.Run, "/")
				is.Equal(t, profile, p.Name)
				s := simulate(t, e.Seed, replayWork(t, env))
				if v := s.violations(); len(v) > 0 {
					t.Fatal(v)
				}
				e.Check(t, tallyOf(s))
				return
			}
			is.Equal(t, e.Run, p.Name)
			e.Check(t, replaySequence(t, e.Test, e.Seed, "-", nil))
		})
	}
}

func TestReplayDefaults(t *testing.T) {
	var seen []string
	if f := differentialDefaultsSeen(t, 35, tally{}, func(sql string) {
		seen = append(seen, sql)
	}); f != "" {
		t.Fatal(f)
	}
	is.True(t, len(seen) > 1)
	is.True(t, strings.HasPrefix(strings.ToLower(seen[0]), "create table"))
	is.True(t, strings.HasPrefix(strings.ToLower(seen[len(seen)-1]), "insert"))
}
