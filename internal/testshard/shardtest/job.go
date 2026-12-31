package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"maragu.dev/s4ql/internal/testshard"
)

// job of CI that runs the tests of one package in shards. A shard runs go test once for each group of
// tests that every shard runs a share of, and once for its share of the other tests, each of them
// whole. Its limit holds for each of these.
type job struct {
	name string
	// shards is the size of the matrix of the job in the workflow, which must run every one of them.
	shards int
	// module is the directory of the module of the package, or empty for that of the library, and pkg
	// the package in it.
	module, pkg string
	// kind of the run, of [testshard.Kinds].
	kind string
	// split are the tests that share their subtests out by cost, with [testshard.Shard.HoldsByCost],
	// and run them in parallel, in groups of which each is a go test of its own. The planted bugs are
	// a group alone, since one of them takes long and must not add to the others.
	split [][]string
	// seeded are the fuzz tests that share their seeds out by index, and run them one after another. The
	// few inputs that such a test keeps in testdata/fuzz run in every shard.
	// Where they are not given, they run whole, as every other test.
	seeded []string
	// skip are the tests that the job leaves out, since another runs them.
	skip []string
	// flags of go test, and limit its -timeout.
	flags []string
	limit time.Duration
	// browser reports whether the tests run in headless Chromium, on one core, without those that the
	// environment variable BROWSERSKIP names: see make test-browser.
	browser bool
	// env is added to the environment of go.
	env []string
}

const (
	bugs    = "TestSimulation_plantedBugs"
	replays = "TestSeedReplays"
	pins    = "TestPinnedExamples"
	engine  = "./internal/engine"
	core    = "./internal/core"
	driver  = "internal/sqlite/crosscheck"
)

// generated are the tests of the engine that share their profiles out, and seeded its fuzz tests of many seeds.
var (
	generated = []string{"TestConn_differential", "TestDifferential", "TestSimulation"}
	seeded    = []string{"FuzzTypes", "FuzzTypes_core", "FuzzSQL_core"}
)

// jobs in shards, by their name in the workflow CI. TestJobs fails when the longest go test of one
// would take more than half of its limit on a slow runner: add a shard here and to the matrix then. A
// job has at most as many shards as each of the tests that it shares out has subtests.
// The first shard of sql-engine runs the historical replays of both packages separately.
// The pinned examples run whole once, in sql-engine and crosscheck-drivercheck.
var jobs = []job{
	{name: "test-core", skip: []string{replays}, shards: 2, pkg: core, kind: "race", split: [][]string{{bugs}, {"TestSimulation"}}, flags: race, limit: 20 * time.Minute},
	{name: "test-engine", skip: []string{replays, pins}, shards: 7, pkg: engine, kind: "race", split: [][]string{{bugs}, generated}, seeded: seeded, flags: race, limit: 20 * time.Minute},
	{name: "sql-engine", shards: 5, pkg: engine, kind: "plain", split: [][]string{generated}, skip: []string{bugs, replays}, flags: []string{"-count", "1", "-shuffle", "on"}, limit: 20 * time.Minute},
	{name: "crosscheck-drivercheck", shards: 5, module: driver, pkg: "./drivercheck", kind: "race", split: [][]string{{"TestGenerated"}}, flags: race, limit: 20 * time.Minute},
	{name: "asan-drivercheck", skip: []string{pins}, shards: 6, module: driver, pkg: "./drivercheck", kind: "asan", split: [][]string{{"TestGenerated"}}, flags: asan, limit: 20 * time.Minute},
	{name: "asan-core", skip: []string{replays}, shards: 3, pkg: core, kind: "asan", split: [][]string{{bugs}, {"TestSimulation"}}, flags: asan, limit: 15 * time.Minute},
	{name: "asan-engine", skip: []string{replays, pins}, shards: 14, pkg: engine, kind: "asan", split: [][]string{{bugs}, generated}, seeded: seeded, flags: asan, limit: 20 * time.Minute},
	{name: "browser-test", skip: []string{replays}, shards: 8, pkg: core, kind: "browser", split: [][]string{{bugs}, {"TestSimulation"}}, flags: []string{"-tags", "s4ql_browser", "-shuffle", "on"}, limit: 8 * time.Minute, browser: true},
}

var (
	race = []string{"-race", "-shuffle", "on"}
	asan = []string{"-asan", "-short", "-shuffle", "on"}
)

// part is one go test of a shard.
type part struct {
	what string
	// run is the pattern of the names of the tests, and shard the value of S4QL_TEST_SHARD.
	run, shard string
}

// parts of the shard of a job, of the names of the tests of its package. The parts of all shards
// together run every test but those of skip once, and those of split and seeded once in each shard.
// It gives the tests that the shard runs whole, too.
func (j job) parts(shard testshard.Shard, names []string, costs testshard.Costs) (parts []part, whole []string, err error) {
	// A package and its external tests may both have a test of a name, and -run runs both.
	names = slices.Compact(slices.Sorted(slices.Values(names)))
	named := slices.Concat(j.shared(), j.seeded, j.skip)
	for i, name := range named {
		if !slices.Contains(names, name) {
			return nil, nil, fmt.Errorf("the package %v of the job %v has no test %v", j.pkg, j.name, name)
		}
		if slices.Contains(named[:i], name) {
			return nil, nil, fmt.Errorf("the job %v names the test %v twice", j.name, name)
		}
	}
	for _, tests := range append(slices.Clone(j.split), j.seeded) {
		if len(tests) > 0 {
			parts = append(parts, part{what: "a share of " + strings.Join(tests, ", "), run: pattern(tests), shard: shard.String()})
		}
	}
	others := slices.DeleteFunc(names, func(name string) bool { return slices.Contains(named, name) })
	for i, holds := range shard.HoldsByCost(costs, j.kind, others) {
		if holds {
			whole = append(whole, others[i])
		}
	}
	if len(whole) > 0 {
		parts = append(parts, part{what: fmt.Sprintf("%v whole tests", len(whole)), run: pattern(whole)})
	}
	return parts, whole, nil
}

// shared are the names of the tests that every shard runs a share of the subtests of.
func (j job) shared() []string { return slices.Concat(j.split...) }

// pattern of -run that matches the names of the tests and no other.
func pattern(names []string) string {
	return "^(" + strings.Join(names, "|") + ")$"
}

// estimate is what the longest go test of a shard of the job takes, and the most that one takes on a
// slow runner, by the costs: the subtests of split on every core of the runner, and the others one
// after another.
func (j job) estimate(names []string, costs testshard.Costs) (longest, slow time.Duration, err error) {
	most := 0.0
	for i := 1; i <= j.shards; i++ {
		shard, err := testshard.Parse(fmt.Sprintf("%v/%v", i, j.shards))
		if err != nil {
			return 0, 0, err
		}
		// The names of a group run one after another in one go test.
		groups := make([]float64, len(j.split))
		for g, group := range j.split {
			for _, name := range group {
				var subtests []string
				for other := range costs {
					if strings.HasPrefix(other, name+"/") {
						subtests = append(subtests, other)
					}
				}
				sum, one := 0.0, 0.0
				seconds := costs.Of(j.kind, subtests)
				for k, holds := range shard.HoldsByCost(costs, j.kind, subtests) {
					if holds {
						sum += seconds[k]
						// A planted bug and a workload of the core run their seeds one after another. A bug of the engine
						// runs all but the first 8 in parallel, and a profile its sequences. The costs do not say how much of
						// a bug of the engine the first 8 are, so no bound is set for them.
						if j.pkg == core {
							one = max(one, seconds[k])
						}
					}
				}
				groups[g] += max(sum/j.cores(), one)
			}
		}
		seeded := 0.0
		for _, seconds := range costs.Of(j.kind, j.seeded) {
			seeded += seconds
		}
		_, own, err := j.parts(shard, names, costs)
		if err != nil {
			return 0, 0, err
		}
		whole := 0.0
		for _, seconds := range costs.Of(j.kind, own) {
			whole += seconds
		}
		most = max(most, slices.Max(groups), seeded, whole)
	}
	return time.Duration(most * float64(time.Second)), time.Duration(most * j.slowRunner() * float64(time.Second)), nil
}

// slowRunner is how much longer a go test takes on a slow runner of GitHub than the mean of what was
// read, which the costs hold. The most that a go test of five runs took was 1.44 times that, and 1.25
// times in the browser, which works on one core of the runner.
func (j job) slowRunner() float64 {
	if j.browser {
		return 1.25
	}
	return 1.45
}

// declared gives the names of the tests in the test files of the package of the job, without a build.
func (j job) declared(root string) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(root, j.module, j.pkg, "*_test.go"))
	if err != nil {
		return nil, err
	}
	var names []string
	for _, file := range files {
		text, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		for _, m := range regexp.MustCompile(`(?m)^func ((?:Test|Fuzz)[\pL\pN_]*)\([\pL\pN_]+ \*testing\.[TF]\)`).FindAllStringSubmatch(string(text), -1) {
			names = append(names, m[1])
		}
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("the job %v has no test in %v", j.name, j.pkg)
	}
	return names, nil
}

// costs reads the file of costs of the package of the job.
func (j job) costs(root string) (testshard.Costs, error) {
	path := filepath.Join(root, j.module, j.pkg, testshard.CostsPath)
	text, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	costs, err := testshard.ParseCosts(string(text))
	if err != nil {
		return nil, fmt.Errorf("%v: %w", path, err)
	}
	return costs, nil
}

// cores on which the job runs parallel subtests: those of a runner of GitHub for a public
// repository, or the one of a browser.
func (j job) cores() float64 {
	if j.browser {
		return 1
	}
	return 4
}

// runJob runs the shard of the job, or all of its tests for no shard, and prints to w.
func runJob(name, value string, w io.Writer) error {
	i := slices.IndexFunc(jobs, func(j job) bool { return j.name == name })
	if i == -1 {
		return fmt.Errorf("there is no job %v", name)
	}
	j := jobs[i]
	shard, err := testshard.Parse(value)
	if err != nil {
		return err
	}
	if _, n, _ := strings.Cut(value, "/"); value != "" && n != fmt.Sprint(j.shards) {
		return fmt.Errorf("the job %v has %v shards, and not those of %v: its matrix and the list in internal/testshard/shardtest differ", name, j.shards, value)
	}
	costs, err := j.costs(".")
	if err != nil {
		return err
	}
	if j.browser {
		dir, err := os.MkdirTemp("", "shardtest")
		if err != nil {
			return err
		}
		defer func() { _ = os.RemoveAll(dir) }()
		runner := filepath.Join(dir, "browser")
		if _, err := j.output("build", "-o", runner, "./internal/sqlite/browser"); err != nil {
			return err
		}
		skip := os.Getenv("BROWSERSKIP")
		if skip == "" {
			return errors.New("the environment has no BROWSERSKIP: run make test-browser")
		}
		j.env = []string{"GOOS=js", "GOARCH=wasm"}
		j.flags = slices.Concat(j.flags, []string{"-exec", runner, "-skip", skip})
	}
	path, names, err := j.list()
	if err != nil {
		return err
	}
	parts, _, err := j.parts(shard, names, costs)
	if err != nil {
		return err
	}
	var failed []error
	for _, p := range parts {
		_, _ = fmt.Fprintf(w, "shardtest: %v, shard %v: %v\n", name, shard, p.what)
		if err := j.test(p, path, w); err != nil {
			failed = append(failed, err)
		}
	}
	return errors.Join(failed...)
}

// list the import path and the tests of the package of the job, as go test runs them.
func (j job) list() (string, []string, error) {
	out, err := j.output("list", j.pkg)
	if err != nil {
		return "", nil, err
	}
	path := strings.TrimSpace(out)
	out, err = j.output(slices.Concat([]string{"test"}, j.flags, []string{"-list", ".", j.pkg})...)
	if err != nil {
		return "", nil, err
	}
	names := regexp.MustCompile(`(?m)^(Test|Fuzz|Example)[\pL\pN_]*$`).FindAllString(out, -1)
	if len(names) == 0 {
		return "", nil, fmt.Errorf("the package %v has no tests", path)
	}
	return path, names, nil
}

func (j job) output(args ...string) (string, error) {
	cmd := exec.Command("go", args...)
	cmd.Dir, cmd.Env, cmd.Stderr = j.module, append(os.Environ(), j.env...), os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go %v: %w\n%s", strings.Join(args, " "), err, out)
	}
	return string(out), nil
}

// test runs one go test of a shard, and prints what it says and what its tests took.
func (j job) test(p part, path string, w io.Writer) error {
	args := slices.Concat([]string{"test", "-json"}, j.flags, []string{"-timeout", j.limit.String(), "-run", p.run, j.pkg})
	cmd := exec.Command("go", args...)
	cmd.Dir, cmd.Stderr = j.module, os.Stderr
	cmd.Env = slices.Concat(os.Environ(), j.env, []string{"S4QL_TEST_SHARD=" + p.shard})
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	r, readErr := report(out, w)
	err = cmd.Wait()
	switch {
	case err != nil:
		return fmt.Errorf("go test of %v failed: %w", p.what, err)
	case readErr != nil:
		return readErr
	case !r.passed:
		return fmt.Errorf("go test of %v says neither that the package passed nor that it failed", p.what)
	case r.none:
		return fmt.Errorf("go test of %v ran no test", p.what)
	}
	_, _ = fmt.Fprintf(w, "%v%v, %v\n", timesOf, path, j.kind)
	for _, t := range r.times.long(j.shared(), wholes(r.elapsed, j.cores())) {
		_, _ = fmt.Fprintf(w, "--- PASS: %v (%.2fs)\n", t.name, t.seconds)
	}
	if took := time.Duration(r.seconds * float64(time.Second)); took > j.limit/2 {
		_, _ = fmt.Fprintf(w, "::warning::A go test of %v took %v of its limit of %v. Read the costs of this run with go run ./internal/testshard/shardtest costs, and see whether TestJobs asks for a shard.\n", j.name, took.Round(time.Second), j.limit)
	}
	return nil
}

// timesOf begins the line above the times of the tests of a package, which is followed by its import
// path, a comma, and the kind of the run.
const timesOf = "shardtest: times of "

// times of the tests of a run, in seconds, by the names under which the costs hold them.
type times map[string]*timed

type timed struct {
	// whole is the time of the test itself, and parts the sum of those of its seeds or sequences, of which
	// each ran on a core of its own.
	whole, parts float64
	// group reports whether the subtest is a group of sequences, whose times are those of its sequences.
	group bool
}

func (t *timed) seconds() float64 { return cmp.Or(t.parts, t.whole) }

// add what the test of the name took. A sequence, <test>/.../sequences/<profile>-<seed>, counts for
// <test>/<profile>, and a part of the seeds of a subtest, <test>/<subtest>/seeds/<part>, for the
// subtest.
func (t times) add(name string, seconds float64) {
	parts := strings.Split(name, "/")
	n := len(parts)
	part := false
	timedOf := func(name string) *timed {
		if t[name] == nil {
			t[name] = &timed{}
		}
		return t[name]
	}
	if n >= 2 && slices.Contains(parts[1:], "sequences") {
		timedOf(parts[0] + "/" + parts[1]).group = true
	}
	switch {
	case n >= 3 && parts[n-2] == "sequences":
		if i := strings.LastIndex(parts[n-1], "-"); i > 0 {
			name, part = parts[0]+"/"+parts[n-1][:i], true
		}
	case n == 4 && (parts[2] == "seeds" || strings.HasPrefix(parts[2], "seeds#")):
		name, part = parts[0]+"/"+parts[1], true
	case n > 2:
		return
	}
	if part {
		timedOf(name).parts += seconds
	} else {
		timedOf(name).whole += seconds
	}
}

// testTime is the seconds of a test.
type testTime struct {
	name    string
	seconds float64
}

// long gives the subtests of the tests of split, and the other tests, of which each took what whole says, if that is a
// second and more, the longest first.
func (t times) long(split []string, whole map[string]float64) []testTime {
	var all []testTime
	for name, of := range t {
		test, _, sub := strings.Cut(name, "/")
		seconds := of.seconds()
		if !sub {
			seconds = whole[name]
		}
		if splits := slices.Contains(split, test); sub != splits || !sub && seconds < 1 || of.group {
			continue
		}
		all = append(all, testTime{name, seconds})
	}
	slices.SortFunc(all, func(a, b testTime) int {
		return cmp.Or(cmp.Compare(b.seconds, a.seconds), cmp.Compare(a.name, b.name))
	})
	return all
}

// wholes gives what each test takes that runs whole, from the times of the tests and subtests of a run by their names. The time
// that go test gives for a test leaves out the one in which it waits for parallel subtests, so a test takes at least what its
// subtests take together on that many cores, and what the longest of them takes.
func wholes(elapsed map[string]float64, cores float64) map[string]float64 {
	whole, subtests, longest := map[string]float64{}, map[string]float64{}, map[string]float64{}
	names := slices.Collect(maps.Keys(elapsed))
	// A subtest comes before the test that it is of.
	slices.SortFunc(names, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	for _, name := range names {
		parent := name
		for i := strings.LastIndex(parent, "/"); i != -1; i = strings.LastIndex(parent, "/") {
			// The name of a subtest may have a slash of its own.
			if parent = parent[:i]; hasKey(elapsed, parent) {
				break
			}
		}
		if parent != name {
			subtests[parent] += max(elapsed[name], subtests[name])
			longest[parent] = max(longest[parent], elapsed[name], longest[name])
		}
		if !strings.Contains(name, "/") {
			whole[name] = max(elapsed[name], subtests[name]/cores, longest[name])
		}
	}
	return whole
}

func hasKey(m map[string]float64, key string) bool {
	_, ok := m[key]
	return ok
}
