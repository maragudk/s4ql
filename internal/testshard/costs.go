package testshard

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Kinds are the kinds of run that [Costs] tells apart, since each takes other times: under the race
// detector, under the address sanitizer, without either, in a browser, and at the number of seeds of
// a night.
var Kinds = []string{"race", "asan", "plain", "browser", "night"}

// CostsVariable is the environment variable that makes [CheckCosts] write the file of the costs
// where it checks it otherwise: S4QL_COSTS=1.
const CostsVariable = "S4QL_COSTS"

// CostsPath is the path of the file of the costs of a package, from the directory of the package.
const CostsPath = "testdata/costs.tsv"

// costsDoc is the comment at the top of a file of costs.
const costsDoc = `# What each long test of this package, and each subtest that shards share out, took in CI, in
# seconds of one core, by kind of run: see internal/testshard. Written from the logs of runs with
#
#	go run ./internal/testshard/shardtest costs <run>...
#
# S4QL_COSTS=1 go test -run '^<test>$' adds an estimate for each subtest that has none, and removes
# the rows of those that are gone. A - is no number: no run of the kind that was read has it.
`

// Costs are the seconds that each test took, by its name as go test gives it, such as
// TestSimulation_plantedBugs/pinByPlace, and by the kind of the run. The shards of a run are made
// from them, so that each takes about as long, and [CheckCosts] fails if one is missing.
type Costs map[string]map[string]float64

// ParseCosts from the text of a file of costs.
func ParseCosts(text string) (Costs, error) {
	c := Costs{}
	header := strings.Join(append([]string{"name"}, Kinds...), "\t")
	var seen bool
	n := 0
	for line := range strings.Lines(text) {
		n++
		line = strings.TrimSuffix(line, "\n")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !seen {
			if line != header {
				return nil, fmt.Errorf("line %v of the costs is %q, and not the header %q", n, line, header)
			}
			seen = true
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 1+len(Kinds) || fields[0] == "" {
			return nil, fmt.Errorf("line %v of the costs is not a name and %v numbers", n, len(Kinds))
		}
		if c[fields[0]] != nil {
			return nil, fmt.Errorf("line %v of the costs has the name %v again", n, fields[0])
		}
		c[fields[0]] = map[string]float64{}
		for i, kind := range Kinds {
			if fields[i+1] == "-" {
				continue
			}
			seconds, err := strconv.ParseFloat(fields[i+1], 64)
			if err != nil || !(seconds >= 0 && seconds < 1e6) {
				return nil, fmt.Errorf("line %v of the costs has %q, and not seconds, for %v", n, fields[i+1], kind)
			}
			c[fields[0]][kind] = seconds
		}
	}
	if !seen {
		return nil, fmt.Errorf("the costs have no header %q", header)
	}
	return c, nil
}

// String is the text of the file of the costs, sorted by name.
func (c Costs) String() string {
	var b strings.Builder
	b.WriteString(costsDoc)
	b.WriteString(strings.Join(append([]string{"name"}, Kinds...), "\t") + "\n")
	for _, name := range slices.Sorted(maps.Keys(c)) {
		b.WriteString(name)
		for _, kind := range Kinds {
			if seconds, ok := c[name][kind]; ok {
				fmt.Fprintf(&b, "\t%.1f", seconds)
			} else {
				b.WriteString("\t-")
			}
		}
		b.WriteString("\n")
	}
	return b.String()
}

// Of gives the seconds of each of the names in a run of the kind. A name without a number has the
// median of the subtests of its test that have one, or a second.
func (c Costs) Of(kind string, names []string) []float64 {
	seconds := make([]float64, len(names))
	for i, name := range names {
		var ok bool
		if seconds[i], ok = c[name][kind]; !ok {
			seconds[i] = c.typical(kind, name)
		}
	}
	return seconds
}

// Shared reports whether the costs have subtests of the test for runs of the kind, whose shards share them out.
func (c Costs) Shared(kind, test string) bool {
	for name, of := range c {
		if _, ok := of[kind]; ok && strings.HasPrefix(name, test+"/") {
			return true
		}
	}
	return false
}

// typical is the median of the seconds of the other subtests of the test of the name, or a second.
func (c Costs) typical(kind, name string) float64 {
	test, _, sub := strings.Cut(name, "/")
	var all []float64
	for other, of := range c {
		if seconds, ok := of[kind]; ok && sub && strings.HasPrefix(other, test+"/") {
			all = append(all, seconds)
		}
	}
	if len(all) == 0 {
		return 1
	}
	slices.Sort(all)
	return all[len(all)/2]
}

// Weights are the seconds as weights for [Shard.HoldsByWeight], in tenths, and one at least.
func Weights(seconds []float64) []int {
	weights := make([]int, len(seconds))
	for i, s := range seconds {
		weights[i] = max(1, int(s*10+0.5))
	}
	return weights
}

// CheckNight fails t if one of the shards of the job of the workflow Nightly would take more than half of
// the 150 minutes that .github/scripts/long-runs.sh gives a go test, on a runner as slow as the slowest
// seen, which took 1.45 times the mean that the costs hold. root is the directory of the repository.
// shares gives, for the number of shards, the seconds of each part of the work that one shard runs as a
// whole. The seeds of all of them run on the four cores of the runner.
func CheckNight(t testing.TB, root, job string, shares func(shards int) []float64) {
	t.Helper()
	workflow, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "nightly.yml"))
	if err != nil {
		t.Fatal(err)
	}
	_, text, _ := strings.Cut(string(workflow), "\n  "+job+":\n")
	if next := regexp.MustCompile(`\n  [a-z-]+:\n`).FindStringIndex(text); next != nil {
		text = text[:next[0]]
	}
	m := regexp.MustCompile(`\n        shard: \[([0-9, ]+)\]\n`).FindStringSubmatch(text)
	if m == nil {
		t.Fatalf("nightly.yml has no job %v in shards", job)
	}
	numbers := strings.Split(m[1], ", ")
	n := len(numbers)
	for i, number := range numbers {
		if number != fmt.Sprint(i+1) {
			t.Fatalf("the shards of the job %v of nightly.yml are %v, and not the numbers from 1 to %v", job, m[1], n)
		}
	}
	minutes := longestOf(shares(n), n) / 4 / 60
	slow := minutes * 1.45
	t.Logf("the longest of the %v shards of the job %v of Nightly takes %.0f minutes by %v, and %.0f on a slow runner", n, job, minutes, CostsPath, slow)
	if slow > 75 {
		t.Errorf("the longest of the %v shards of the job %v of Nightly takes %.0f minutes on a slow runner, which is more than half of its limit of 150: add a shard to its matrix", n, job, slow)
	}
}

// longestOf the n shards is the sum of the seconds that it holds by [Shard.HoldsByWeight].
func longestOf(seconds []float64, n int) float64 {
	most := 0.0
	for i := 1; i <= n; i++ {
		sum := 0.0
		for k, holds := range (Shard{i: i, n: n}).HoldsByWeight(Weights(seconds)) {
			if holds {
				sum += seconds[k]
			}
		}
		most = max(most, sum)
	}
	return most
}

// HoldsByCost reports for each of the names, those of the subtests of a test as the costs have them,
// whether the shard holds it, by what each costs in a run of the kind: see [Kind]. The order of the
// names does not matter.
func (s Shard) HoldsByCost(c Costs, kind string, names []string) []bool {
	order := make([]int, len(names))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(names[a], names[b]) })
	sorted := make([]string, len(names))
	for i, of := range order {
		sorted[i] = names[of]
	}
	holds := make([]bool, len(names))
	for i, held := range s.HoldsByWeight(Weights(c.Of(kind, sorted))) {
		holds[order[i]] = held
	}
	return holds
}

// Kind of this run, of [Kinds].
func Kind() string {
	switch {
	case night():
		return "night"
	case raceEnabled:
		return "race"
	case asanEnabled:
		return "asan"
	case runtime.GOOS == "js":
		return "browser"
	default:
		return "plain"
	}
}

// night reports whether the environment sets the number of seeds of the simulations.
func night() bool {
	return os.Getenv("S4QL_SIM_SEEDS") != "" || os.Getenv("S4QL_ENGINE_SIM_SEEDS") != ""
}

// Name of the subtest of the test, as go test gives it and the costs hold it.
func Name(test, subtest string) string {
	return test + "/" + strings.ReplaceAll(subtest, " ", "_")
}

// writing the file of costs, which two tests of a package may do at the same time.
var writing sync.Mutex

// CheckCosts parses the text of [CostsPath] of the package of the test t, and fails t unless the
// costs have a number for each of the subtests that its shards share out, in a run of each of the
// kinds, and none of another subtest of t.
//
// With [CostsVariable] set to 1, it writes the file with an estimate for each number that is missing
// and without the other rows, and gives false: the test then ends, since it has done what it was run for.
func CheckCosts(t testing.TB, text string, subtests []string, kinds ...string) (Costs, bool) {
	t.Helper()
	c, err := ParseCosts(text)
	if err != nil {
		t.Fatal(err)
	}
	test := t.Name()
	how := fmt.Sprintf("with %v=1 go test -run '^%v$' in its package", CostsVariable, test)
	names := make([]string, len(subtests))
	for i, subtest := range subtests {
		names[i] = Name(test, subtest)
	}
	if os.Getenv(CostsVariable) == "1" {
		writing.Lock()
		defer writing.Unlock()
		// The file on the disk, since another test of this run may have written it.
		now, err := os.ReadFile(CostsPath)
		if err != nil {
			t.Fatal(err)
		}
		if c, err = ParseCosts(string(now)); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(CostsPath, []byte(c.with(test, names, kinds).String()), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %v; the test itself did not run", CostsPath)
		return nil, false
	}
	for i, name := range names {
		for _, kind := range kinds {
			if _, ok := c[name][kind]; !ok {
				t.Errorf("%v has no cost of the subtest %q in a run of the kind %v, and the shards of CI are made from it: add an estimate %v", CostsPath, subtests[i], kind, how)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c)) {
		if strings.HasPrefix(name, test+"/") && !slices.Contains(names, name) {
			t.Errorf("%v has a cost of %v, which is no subtest: remove it %v", CostsPath, name, how)
		}
	}
	return c, true
}

// with gives the costs with a number in each of the kinds for each of the names, the subtests of the
// test, and no other subtest of it.
func (c Costs) with(test string, names, kinds []string) Costs {
	fixed := Costs{}
	for name, of := range c {
		if !strings.HasPrefix(name, test+"/") || slices.Contains(names, name) {
			fixed[name] = maps.Clone(of)
		}
	}
	for _, name := range names {
		if fixed[name] == nil {
			fixed[name] = map[string]float64{}
		}
		for _, kind := range kinds {
			if _, ok := fixed[name][kind]; !ok {
				fixed[name][kind] = c.typical(kind, name)
			}
		}
	}
	return fixed
}
