package main

import (
	"bytes"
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
	// Bugs are the subtests of [plantedTest], by the name of the bug.
	Bugs map[string]float64 `json:",omitempty"`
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
	var all []string
	for _, pkg := range pkgs {
		tps, err := r.testPackages(pkg)
		if err != nil {
			return err
		}
		dependents[pkg] = tps
		all = append(all, tps...)
	}
	if r.baselines == nil {
		slices.Sort(all)
		b, err := r.measure(slices.Compact(all), jobs)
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

// measure the tests of the packages in tps on the code as it is, all of which must pass. It runs jobs
// test binaries at once, as many as a run of mutants does, so that the times are those of a machine as
// loaded as the mutants find it.
func (r *runner) measure(tps []string, jobs int) (*baselines, error) {
	start := time.Now()
	dir := filepath.Join(r.out, "baseline")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	b := &baselines{Packages: map[string]testTimes{}}
	// A unit is what one process runs: a test that is known to be long, or the rest of a package.
	type unit struct {
		pkg   string
		tests []string
	}
	var units, rest []unit
	for _, tp := range tps {
		bin := filepath.Join(dir, binName(tp))
		if msg, err := r.build(context.Background(), tp, "", bin); err != nil {
			return nil, fmt.Errorf("building the tests of %v: %w\n%v", tp, err, msg)
		}
		out, err := exec.Command(bin, "-test.list", ".*").Output()
		if err != nil {
			return nil, fmt.Errorf("listing the tests of %v: %w", tp, err)
		}
		b.Packages[tp] = testTimes{Tests: map[string]float64{}, Bugs: map[string]float64{}}
		var others []string
		for _, t := range strings.Fields(string(out)) {
			switch l := layerOf(tp, tp, t); {
			case !strings.HasPrefix(t, "Test") && !strings.HasPrefix(t, "Fuzz") || outside[t]:
			case l == layerGenerator || l == layerSim:
				units = append(units, unit{tp, []string{t}})
			default:
				others = append(others, t)
			}
		}
		if len(others) > 0 {
			rest = append(rest, unit{tp, others})
		}
	}
	units = append(units, rest...)

	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	work := make(chan unit)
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
				s := stage{pkg: u.pkg, tests: u.tests, verbose: &times}
				res := r.runStage(ctx, filepath.Join(dir, binName(u.pkg)), s, r.baselineTime)
				if res.Status != statusSurvived {
					cancel(fmt.Errorf("the tests of %v fail on the code as it is: %v %v", u.pkg, res.Status, res.Detail))
					continue
				}
				took := time.Since(began).Seconds()
				mu.Lock()
				fmt.Fprintf(os.Stderr, "measured %v tests of %v, first %v, in %.1fs\n", len(u.tests), u.pkg, u.tests[0], took)
				tests, bugs := times.times()
				for _, t := range u.tests {
					s, ok := tests[t]
					if !ok {
						// Its line is not its own, such as after output without a newline.
						s = took
					}
					// The time of the process is a bound: parallel subtests that share it sum to more.
					b.Packages[u.pkg].Tests[t] = min(s, took)
				}
				if u.pkg == enginePkg {
					maps.Copy(b.Packages[u.pkg].Bugs, bugs)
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
	// its tests that take up to two minutes, each in a stage of its own. They come before the tests of
	// the other packages, since they are the more likely to fail.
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
		for _, t := range sortedKeys(times.Tests) {
			d := time.Duration(times.Tests[t] * float64(time.Second))
			s := stage{layer: layerOf(pkg, tp, t), pkg: tp, rank: rankLong}
			switch {
			case tp == enginePkg && t == plantedTest:
				s.rank = rankPlanted
				if len(times.Bugs) > 0 {
					stages = append(stages, &stage{layer: s.layer, pkg: tp, tests: []string{t}, rank: rankDeclared, bugs: sortedKeys(times.Bugs)})
				}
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
			key := fmt.Sprint(s.rank, " ", s.layer, " ", tp)
			if s.rank == rankLong || s.rank == rankOwnLong {
				key += " " + t
			}
			g := groups[key]
			if g == nil {
				g = &s
				groups[key] = g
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

// headroom is how many times its baseline a stage may take at the least, unless -factor asks for less. The builds and tests of the
// other mutants share the machine, and a stage that only they slow down past its limit would count as
// a kill that no test made.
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
