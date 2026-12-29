package stmttest

import (
	"encoding/json/v2"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"maragu.dev/s4ql/internal/testshard"
)

// Two environment variables carry what the shards of a generated test reach to a run that checks it
// together. SaveVariable names a directory into which each shard writes its counts, and
// MergeVariable one that holds those of every shard, whose sum the test then checks as the counts of
// a full run, in place of running a sequence.
const (
	SaveVariable  = "S4QL_REACHED_SAVE"
	MergeVariable = "S4QL_REACHED_MERGE"
)

// shardRuns is what a shard of a test reached: the counts of each kind by the name of the run, as
// [Reached.Check] takes them.
type shardRuns struct {
	Test, Shard string
	// Profiles are the names of those that the shard ran.
	Profiles []string
	Runs     map[string]map[string]int
}

// SaveRuns writes what the shard of the test t reached into the directory of [SaveVariable], if that is
// set, for [MergedRuns]. A shard whose sequences failed does not save.
func SaveRuns[M ~map[string]int](t testing.TB, shard testshard.Shard, share []*Profile, runs map[string]M) {
	t.Helper()
	dir := os.Getenv(SaveVariable)
	if dir == "" || t.Failed() {
		return
	}
	for _, name := range []string{"test.run", "test.skip"} {
		if f := flag.Lookup(name); f != nil && filtersSubtests(t.Name(), f.Value.String()) {
			t.Fatalf("%v: -%v %v may leave a sequence out, so this is not what the shard reaches", SaveVariable, name, f.Value)
		}
	}
	s := shardRuns{Test: t.Name(), Shard: shard.String(), Runs: map[string]map[string]int{}}
	for _, p := range share {
		s.Profiles = append(s.Profiles, p.Name)
	}
	for name, counts := range runs {
		s.Runs[name] = counts
	}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	i, n := shard.Numbers()
	if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%v-%v-of-%v.json", fileName(t.Name()), i, n)), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// filtersSubtests reports whether the pattern of -run or -skip may leave out a subtest of the test. The part of a pattern
// after as many slashes as the name has is for its subtests.
func filtersSubtests(test, pattern string) bool {
	return strings.Count(pattern, "/") > strings.Count(test, "/")
}

// MergedRuns gives the sums of what the shards of the test t reached, from the directory of
// [MergeVariable], or false if that is not set. It fails t unless every shard is there once and the
// shards together ran every profile once, and in a run of some profiles alone or one that recounts.
func MergedRuns(t testing.TB) (map[string]map[string]int, bool) {
	t.Helper()
	dir := os.Getenv(MergeVariable)
	if dir == "" {
		return nil, false
	}
	if shard := os.Getenv("S4QL_TEST_SHARD"); shard != "" {
		t.Fatalf("%v: the shard %v would check its own profiles alone: unset S4QL_TEST_SHARD", MergeVariable, shard)
	}
	if profiles := os.Getenv(ProfilesVariable); profiles != "" {
		t.Fatalf("%v: a run of the profiles %v alone would not check the sums: unset %v", MergeVariable, profiles, ProfilesVariable)
	}
	if Recounting() {
		t.Fatalf("%v: a recount would write what the shards reached, and not what a run reaches: unset %v or %v", MergeVariable, MergeVariable, RecountVariable)
	}
	runs, err := mergeRuns(dir, t.Name())
	if err != nil {
		t.Fatalf("%v: %v", MergeVariable, err)
	}
	return runs, true
}

// fileName is the name of a test without the slashes of a subtest.
func fileName(test string) string { return strings.ReplaceAll(test, "/", "_") }

func mergeRuns(dir, test string) (map[string]map[string]int, error) {
	paths, err := filepath.Glob(filepath.Join(dir, fileName(test)+"-*-of-*.json"))
	if err != nil {
		return nil, err
	}
	runs := map[string]map[string]int{}
	var shards, profiles []string
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var s shardRuns
		if err := json.Unmarshal(b, &s); err != nil {
			return nil, fmt.Errorf("%v: %w", path, err)
		}
		if s.Test != test {
			return nil, fmt.Errorf("%v is of the test %v, and not of %v", path, s.Test, test)
		}
		shards, profiles = append(shards, s.Shard), append(profiles, s.Profiles...)
		for name, counts := range s.Runs {
			if runs[name] == nil {
				runs[name] = map[string]int{}
			}
			for kind, n := range counts {
				runs[name][kind] += n
			}
		}
	}
	for i := range paths {
		if want := fmt.Sprintf("%v/%v", i+1, len(paths)); !slices.Contains(shards, want) {
			return nil, fmt.Errorf("the shards of %v are %v, and not each of %v", test, shards, len(paths))
		}
	}
	var all []string
	for _, p := range Profiles {
		all = append(all, p.Name)
	}
	slices.Sort(all)
	slices.Sort(profiles)
	if !slices.Equal(all, profiles) {
		return nil, fmt.Errorf("the %v shards of %v ran the profiles %v, and not each of %v once", len(paths), test, profiles, all)
	}
	return runs, nil
}
