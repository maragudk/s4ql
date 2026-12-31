package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// plantedTest is the test of the engine that plants each of its bugs in a subtest named after it.
const plantedTest = "TestSimulation_plantedBugs"

// The tests of a layer run in stages by their time on the code as it is, the short ones first, so
// that most mutants cost no more than the short ones, and so that a mutant that hangs in a short test
// is stopped soon.
//
// quickTest is the most that a test takes that runs with the other quick ones of its layer.
const quickTest = time.Second

// baselines are the times of the tests on the code as it is, by the directory of their package.
type baselines struct {
	// Fingerprint of the code that they were measured on.
	Fingerprint string
	// Seconds that the measuring took, with the builds.
	Seconds  float64
	Packages map[string]testTimes
}

// testTimes of the tests of a package, in seconds.
type testTimes struct {
	Tests map[string]float64
	// Coverage of the mutated packages by top-level test. A stage takes the union of its tests.
	Coverage map[string]coverage `json:",omitempty"`
	// Bugs are the subtests of [plantedTest], by the name of the bug.
	Bugs     map[string]float64 `json:",omitempty"`
	BugShard map[string]string  `json:",omitempty"`
}

// readBaselines from the file at path.
func readBaselines(path string) (*baselines, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var b baselines
	if err := json.Unmarshal(data, &b); err != nil {
		return nil, fmt.Errorf("%v: %w", path, err)
	}
	return &b, nil
}

// write the baselines into the file at path.
func (b *baselines) write(path string) error {
	data, err := json.Marshal(b, json.Deterministic(true))
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

// plan the stages for the mutants of each package in pkgs, by the times of the tests on the code as
// it is: those of r.baselines, or measured now, jobs test binaries at once, if it is nil.
func (r *runner) plan(pkgs []string, jobs int) error {
	dependents := map[string][]string{}
	targets := map[string][]string{}
	for _, pkg := range pkgs {
		tps, err := r.testPackages(pkg)
		if err != nil {
			return err
		}
		dependents[pkg] = tps
		for _, tp := range tps {
			targets[tp] = append(targets[tp], pkg)
		}
	}
	if r.baselines == nil {
		b, err := r.measure(targets, jobs)
		if err != nil {
			return err
		}
		r.baselines = b
	}
	r.stages = map[string][]stage{}
	for _, pkg := range pkgs {
		stages, err := r.stagesOf(pkg, dependents[pkg])
		if err != nil {
			return err
		}
		for _, s := range stages {
			fmt.Fprintf(os.Stderr, "%v: stage %v, tests=%v, %v, time limit %v\n", pkg, s.name(), len(s.tests),
				s.baseline.Round(time.Millisecond), s.timeout.Round(time.Second))
		}
		r.stages[pkg] = stages
	}
	return nil
}

// measure the tests of each package with counters in the targets it depends on. It runs jobs
// test binaries at once, as many as a run of mutants does, so that the times are those of a machine as
// loaded as the mutants find it.
func (r *runner) measure(targets map[string][]string, jobs int) (*baselines, error) {
	start := time.Now()
	dir := filepath.Join(r.out, "baseline")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	b := &baselines{Packages: map[string]testTimes{}}
	// Every test runs once. Keep its counters separate so the same measurements
	// work for stages grouped differently for each dependent package.
	var units, rest []stage
	for _, tp := range sortedKeys(targets) {
		bin := filepath.Join(dir, binName(tp))
		if msg, err := r.build(context.Background(), tp, "", bin, targets[tp]...); err != nil {
			return nil, fmt.Errorf("building the tests of %v: %w\n%v", tp, err, msg)
		}
		out, err := exec.Command(bin, "-test.list", ".*").Output()
		if err != nil {
			return nil, fmt.Errorf("listing the tests of %v: %w", tp, err)
		}
		b.Packages[tp] = testTimes{Tests: map[string]float64{}, Coverage: map[string]coverage{}, Bugs: map[string]float64{}, BugShard: map[string]string{}}

		for _, t := range strings.Fields(string(out)) {
			switch l := layerOf(tp, tp, t); {
			case !strings.HasPrefix(t, "Test") && !strings.HasPrefix(t, "Fuzz") || outside[t]:
			case tp == enginePkg && t == plantedTest && r.bugShards > 1:
				for i := range r.bugShards {
					units = append(units, stage{pkg: tp, tests: []string{t}, shard: fmt.Sprintf("%d/%d", i+1, r.bugShards)})
				}
			case l == layerGenerator || l == layerSim:
				units = append(units, stage{pkg: tp, tests: []string{t}})
			default:
				rest = append(rest, stage{pkg: tp, tests: []string{t}})
			}
		}
	}
	units = append(units, rest...)

	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	work := make(chan stage)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for range min(max(jobs, 1), len(units)) {
		wg.Go(func() {
			for u := range work {
				if ctx.Err() != nil {
					continue
				}
				began := time.Now()
				var times timesWriter
				u.verbose = &times
				c, err := r.measureTest(ctx, dir, u)
				if err != nil {
					cancel(err)
					continue
				}
				took := time.Since(began).Seconds()
				tests, bugs := times.times()
				seconds, ok := tests[u.tests[0]]
				if !ok {
					// Its line is not its own, such as after output without a newline.
					seconds = took
				}
				key := u.testKey(u.tests[0])
				mu.Lock()
				fmt.Fprintf(os.Stderr, "measured %v.%v in %.1fs\n", u.pkg, key, took)
				// Parallel subtests that share the process can sum to more than its time.
				b.Packages[u.pkg].Tests[key] = min(seconds, took)
				b.Packages[u.pkg].Coverage[key] = c
				if u.pkg == enginePkg {
					maps.Copy(b.Packages[u.pkg].Bugs, bugs)
					for bug := range bugs {
						b.Packages[u.pkg].BugShard[bug] = u.shard
					}
				}
				mu.Unlock()
			}
		})
	}
	for _, u := range units {
		work <- u
	}
	close(work)
	wg.Wait()
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	b.Seconds = time.Since(start).Seconds()
	return b, nil
}

// timesWriter reads the time of each test and subtest from the output of a test binary that runs with
// -test.v.
type timesWriter struct {
	line []byte
	// seconds of each test and subtest, by its full name.
	seconds map[string]float64
}

var timeLine = regexp.MustCompile(`--- (?:PASS|SKIP): (\S+) \(([0-9.]+)s\)$`)

func (w *timesWriter) Write(p []byte) (int, error) {
	for rest := p; len(rest) > 0; {
		line, after, whole := bytes.Cut(rest, []byte{'\n'})
		w.line = append(w.line, line...)
		rest = after
		if !whole {
			break
		}
		if m := timeLine.FindSubmatch(w.line); m != nil {
			if s, err := strconv.ParseFloat(string(m[2]), 64); err == nil {
				if w.seconds == nil {
					w.seconds = map[string]float64{}
				}
				w.seconds[string(m[1])] = s
			}
		}
		w.line = w.line[:0]
	}
	return len(p), nil
}

// times of the tests, and of the planted bugs by their names. Go leaves the time of parallel subtests
// out of that of their parent, so a test takes at least the sum of the times of its subtests.
func (w *timesWriter) times() (tests, bugs map[string]float64) {
	names := map[int][]string{}
	deepest := 0
	for name := range w.seconds {
		depth := strings.Count(name, "/")
		names[depth] = append(names[depth], name)
		deepest = max(deepest, depth)
	}
	subtests := map[string]float64{}
	for depth := deepest; depth > 0; depth-- {
		for _, name := range names[depth] {
			// A name can hold a slash of its own, so the parent is the longest prefix that is a test.
			parent := name
			for ok := false; !ok; _, ok = w.seconds[parent] {
				i := strings.LastIndexByte(parent, '/')
				if i < 0 {
					break
				}
				parent = parent[:i]
			}
			subtests[parent] += max(w.seconds[name], subtests[name])
		}
	}
	tests, bugs = map[string]float64{}, map[string]float64{}
	for name := range w.seconds {
		s := max(w.seconds[name], subtests[name])
		test, sub, isSub := strings.Cut(name, "/")
		if !isSub {
			tests[test] = s
		} else if test == plantedTest && !strings.Contains(sub, "/") {
			bugs[sub] = s
		}
	}
	return tests, bugs
}

// layerOf the test t of the package tp against a mutant of the package pkg.
func layerOf(pkg, tp, t string) string {
	of := func(m map[string]string, otherwise string) string {
		if l, ok := m[t]; ok {
			return l
		}
		return otherwise
	}
	switch {
	case tp == parserPkg:
		return of(parserLayers, layerHand)
	case tp == shapePkg:
		return layerShape
	case tp == driverCheckPkg:
		return of(driverCheckLayers, layerOther)
	case tp != pkg:
		return layerOther
	case pkg == stmtPkg:
		return of(stmtLayers, layerHand)
	case pkg == enginePkg:
		return of(engineLayers, layerHand)
	case pkg == exprPkg:
		return of(exprLayers, layerHand)
	}
	return layerHand
}

func durationOf(seconds float64) time.Duration { return time.Duration(seconds * float64(time.Second)) }

// ranks of the stages of a mutant, in their order.
const (
	// rankFirst is of the tests that -first names.
	rankFirst = iota
	// rankOwn is of the quick hand-written tests of the mutated package.
	rankOwn
	// rankDeclared is of the planted bugs that the mutated declaration names.
	rankDeclared
	rankQuick
	// rankOwnSlow is of the other tests of the mutated package that share a stage, and rankOwnLong of
	// its tests that take up to two minutes, each in a stage of its own. These ranks break ties in kill rate.
	rankOwnSlow
	rankOwnLong
	// rankSlow is of the remaining tests that share a stage, and rankLong of each that does not.
	rankSlow
	rankLong
	// rankPlanted is of every planted bug. When a seed finds a bug, its test runs the seed again without
	// the bug, and so may find the mutant. It is last, since it takes longest and mostly finds mutants of
	// the bugs themselves.
	rankPlanted
)

// stagesOf the tests of the packages tps for a mutant of pkg, in the order in which they run, by the
// times of the tests in r.baselines.
func (r *runner) stagesOf(pkg string, tps []string) ([]stage, error) {
	// A test that takes longer than shared has a stage of its own.
	const shared = 10 * time.Second
	groups := map[string]*stage{}
	var stages []*stage
	for _, tp := range tps {
		times, ok := r.baselines.Packages[tp]
		if !ok {
			return nil, fmt.Errorf("no baselines of the tests of %v", tp)
		}
		if tp == enginePkg && len(times.Bugs) > 0 {
			stages = append(stages, &stage{layer: layerOf(pkg, tp, plantedTest), pkg: tp, tests: []string{plantedTest}, rank: rankDeclared, bugs: sortedKeys(times.Bugs)})
		}
		for _, key := range sortedKeys(times.Tests) {
			d := durationOf(times.Tests[key])
			t, shard, _ := strings.Cut(key, "/")
			s := stage{layer: layerOf(pkg, tp, t), pkg: tp, rank: rankLong, shard: shard}
			switch {
			case tp == enginePkg && t == plantedTest:
				s.rank = rankPlanted
				s.tests = []string{t}
				s.baseline = d
				stages = append(stages, &s)
				continue
			case tp == pkg && s.layer == layerHand && r.first != nil && r.first.MatchString(t):
				s.rank = rankFirst
			case d <= r.quick && tp == pkg && s.layer == layerHand:
				s.rank = rankOwn
			case d <= r.quick:
				s.rank = rankQuick
			case d <= shared && tp == pkg:
				s.rank = rankOwnSlow
			case d <= 2*time.Minute && tp == pkg:
				s.rank = rankOwnLong
			case d <= shared:
				s.rank = rankSlow
			}
			group := fmt.Sprint(s.rank, " ", s.layer, " ", tp)
			if s.rank == rankLong || s.rank == rankOwnLong {
				group += " " + t
			}
			g := groups[group]
			if g == nil {
				g = &s
				groups[group] = g
				stages = append(stages, g)
			}
			g.tests = append(g.tests, t)
			g.baseline += d
		}
	}
	if len(stages) == 0 {
		return nil, fmt.Errorf("no test stages found for %v", pkg)
	}
	slices.SortStableFunc(stages, func(a, b *stage) int {
		// Respect -first, the cheap probes and the targeted bugs. Within the
		// quick tests and within the remaining tests prefer first kills per
		// worker-second. Run the full set of planted bugs last.
		if a.priority() != b.priority() {
			return a.priority() - b.priority()
		}
		if order := cmp.Compare(b.killRate(), a.killRate()); order != 0 {
			return order
		}
		if a.rank != b.rank {
			return a.rank - b.rank
		}
		if (a.rank == rankLong || a.rank == rankOwnLong) && a.baseline != b.baseline {
			return int(a.baseline/time.Millisecond) - int(b.baseline/time.Millisecond)
		}
		if a.layer != b.layer {
			return slices.Index(layers, a.layer) - slices.Index(layers, b.layer)
		}
		// Among the hand-written tests, those of the mutated package come first.
		if (a.pkg == pkg) != (b.pkg == pkg) {
			if a.pkg == pkg {
				return -1
			}
			return 1
		}
		return strings.Compare(a.pkg, b.pkg)
	})
	out := make([]stage, len(stages))
	for i, s := range stages {
		out[i] = *s
		if s.rank == rankDeclared {
			continue
		}
		var err error
		if out[i].timeout, err = r.stageLimit(s.baseline); err != nil {
			return nil, fmt.Errorf("%v: %w", s.name(), err)
		}
	}
	return out, nil
}

var word = regexp.MustCompile(`\w+`)

// declared gives the stage s of [rankDeclared] for the mutant m of a file whose text is src: only the
// planted bugs that the declaration of m names, as a field or in a string. It reports whether there are
// any.
func (r *runner) declared(s stage, m mutant, src []byte) (stage, bool, error) {
	named := map[string]bool{}
	n := 0
	for line := range bytes.Lines(src) {
		n++
		if n >= m.declFrom && n <= m.declTo {
			for _, w := range word.FindAll(line, -1) {
				named[string(w)] = true
			}
		}
	}
	var bugs []string
	for _, b := range s.bugs {
		if named[b] {
			bugs = append(bugs, b)
			s.baseline += time.Duration(r.baselines.Packages[s.pkg].Bugs[b] * float64(time.Second))
		}
	}
	s.bugs = bugs
	var err error
	s.timeout, err = r.stageLimit(s.baseline)
	return s, len(bugs) > 0, err
}

// headroom is how many times its baseline a stage may take at the least, unless -factor asks for less.
// The builds and tests of the other mutants share the machine, and a stage that only they slow down past
// its limit would count as a kill that no test made.
const headroom = 3

// stageLimit caps the product before it can overflow a duration.
func (r *runner) stageLimit(baseline time.Duration) (time.Duration, error) {
	if float64(baseline)*min(headroom, r.factor) > float64(r.maxTime) {
		return 0, fmt.Errorf("-max-time %v is less than %v times the baseline %v", r.maxTime, min(headroom, r.factor), baseline)
	}
	scaled := r.factor * float64(baseline)
	if scaled >= float64(r.maxTime) {
		return r.maxTime, nil
	}
	return max(time.Nanosecond, r.minTime, time.Duration(scaled)), nil
}

// checkBaselines of a file against the code in root.
func checkBaselines(b *baselines, root string) error {
	sum, err := fingerprint(root)
	if err != nil {
		return err
	}
	if b.Fingerprint != sum {
		return errors.New("the baselines are of other code or another Go")
	}
	return nil
}

// priority keeps the longer stages together so that their yield can decide their order.
func (s stage) priority() int {
	if s.rank > rankQuick && s.rank < rankPlanted {
		return rankOwnSlow
	}
	return s.rank
}

// killRate uses the six samples in round.txt. The old reports identify
// stages only by test package and layer. Charge the ownership check to the
// stage it ran in. Unobserved stages tie with those with no first kill.
func (s stage) killRate() float64 {
	return killRates[s.pkg][s.layer]
}

var killRates = map[string]map[string]float64{
	".":                {layerHand: 60 / 658.59},
	"internal/core":    {layerHand: 126 / 16507.33},
	enginePkg:          {layerHand: 791 / 174955.99, layerFuzzSeeds: 1 / 28944.88, layerSim: 93 / 303319.11, layerOther: 23 / 227084.94},
	exprPkg:            {layerHand: 191 / 218.64, layerFuzzSeeds: 1 / 2.04, layerGenerator: 4 / 132.12},
	"internal/format":  {layerHand: 10 / 5.15},
	"internal/sql/ast": {layerHand: 8 / 0.052},
	parserPkg:          {layerHand: 1 / 0.516},
	stmtPkg:            {layerHand: 173 / 1559.97, layerFuzzSeeds: 3 / 90.15},
	"internal/sqlite":  {layerHand: 1 / 36.16},
}
