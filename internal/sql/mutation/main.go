// Command mutation runs mutation testing of the SQL tokenizer, syntax tree, parser, the pass after
// the parser, and the engine: it changes their code on purpose, one small change at a time, runs the
// tests against each change, and reports the changes that no test notices.
//
// Usage, from the root of the module:
//
//	go run ./internal/sql/mutation -out DIR
//	go run ./internal/sql/mutation -out DIR -pkgs internal/sql/parser -run 'expr.go'
//	go run ./internal/sql/mutation -plan -pkgs internal/sql/stmt -sample 100 -j 3
//	go run ./internal/sql/mutation -list
//	go run ./internal/sql/mutation -out DIR -report
//
// Each mutant is a copy of one file with one change, which the go command compiles in place of the
// file through -overlay, so the repository is never changed and mutants run in parallel. The tests
// run in stages, in an order that puts the fast layers first. Each stage has a bounded time limit
// based on its time on the unchanged code. The results go to DIR/results.jsonl, and a run with
// the same DIR skips the mutants that already have a result. The report, in DIR/report.txt, counts the mutants by package and by file,
// and lists each survivor that is not in the list of equivalent mutants in equivalent.txt.
//
// The README next to this file describes the operators, the stages, and the list.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

func main() {
	if err := start(); err != nil {
		fmt.Fprintln(os.Stderr, "mutation:", err)
		os.Exit(1)
	}
}

// allPkgs are the packages that the command mutates by default.
var allPkgs = []string{"internal/sql/token", "internal/sql/ast", "internal/sql/parser", "internal/sql/stmt", "internal/engine"}

// listedPkgs are the packages whose mutants the list of equivalent mutants names: those of
// [allPkgs], and the evaluator, the core, the storage formats, the binding of SQLite, and the driver
// at the root, which a run mutates only when -pkgs names them.
var listedPkgs = append(slices.Clone(allPkgs), "internal/expr", "internal/core", "internal/format", "internal/sqlite", ".")

func start() error {
	pkgs := flag.String("pkgs", strings.Join(allPkgs, ","), "packages to mutate, separated by commas")
	out := flag.String("out", "", "directory of the results (required, unless -list or -plan)")
	jobs := flag.Int("j", runtime.NumCPU(), "mutants to run at once")
	match := flag.String("run", "", "run only the mutants whose key or file:line matches this regular expression")
	listPkgs := flag.Bool("list-pkgs", false, "print the selected package directories and exit")
	list := flag.Bool("list", false, "list the mutants and exit")
	planOnly := flag.Bool("plan", false, "measure the tests on the code as it is and estimate runner-minutes without running mutants")
	baselinesPath := flag.String("baselines", "", "file of the times of the tests on the code as it is: -plan writes it, and a run reads it instead of measuring")
	budget := flag.Duration("budget", 0, "stop after this time and report what has a result, or 0 to run every mutant")
	bugShards := flag.Int("bug-shards", 1, "shares of the engine’s planted bugs to measure as separate stages")
	planShards := flag.Int("plan-shards", 1, "number of shards to estimate with -plan")
	baselineTime := flag.Duration("baseline-time", 30*time.Minute, "time limit of each test process that measures the code as it is")
	maxTime := flag.Duration("max-time", 2*time.Hour, "largest time limit of a mutant stage")
	reportOnly := flag.Bool("report", false, "write the report of the results in -out and exit")
	factor := flag.Float64("factor", 20, "time limit of each stage, as a multiple of its time on the code as it is")
	minTime := flag.Duration("min-time", time.Minute, "smallest time limit of a stage")
	memory := flag.Int64("memory", 4<<30, "limit in bytes of the resident memory of a test binary, or 0 for no limit")
	procs := flag.Int("procs", 2, "GOMAXPROCS of each test binary, or 0 to leave it unset")
	gocache := flag.String("gocache", "", "GOCACHE for the builds of the mutants, or empty for the usual one; each mutant adds about 3 MB to it")
	equivalent := flag.String("equivalent", "internal/sql/mutation/equivalent.txt", "the list of equivalent mutants")
	first := flag.String("first", "", "a regular expression of the hand-written tests of the mutated package that run first, in a stage of their own")
	changedTests := flag.Bool("changed-tests", false, "with -since, include every mutant of packages whose own tests changed")
	since := flag.String("since", "", "run only the mutants of the declarations that changed since this commit, or since that of "+roundFile+" with round")
	shard := flag.String("shard", "", "run only the share i/n of the mutants, the i-th of n shards")
	merge := flag.String("merge", "", "a pattern of the directories of the results of shards to merge into -out, which then gets the report")
	skip := flag.String("skip", "", "leave out the mutants whose key matches this regular expression")
	listed := flag.Bool("listed", true, "run the mutants in the list of equivalent mutants too, which survive every stage")
	sample := flag.Float64("sample", 1, "run only this many of the mutants, drawn by -seed: a fraction up to 1, or a number from 2")
	seed := flag.Uint64("seed", 1, "the seed of the draw of -sample")
	flag.Parse()
	began := time.Now()

	if err := validateFlags(*jobs, *factor, *minTime, *memory, *baselineTime, *maxTime, *budget); err != nil {
		return err
	}
	if *planOnly && (*list || *reportOnly || *merge != "") {
		return fmt.Errorf("-plan cannot be combined with -list, -report or -merge")
	}
	if *bugShards < 1 || *bugShards > 256 {
		return fmt.Errorf("-bug-shards must be 1 to 256")
	}
	if *planShards < 1 || *planShards > 256 || (*planShards != 1 && (!*planOnly || *shard != "")) {
		return fmt.Errorf("-plan-shards must be 1 to 256 and requires -plan without -shard")
	}
	root, err := moduleRoot()
	if err != nil {
		return err
	}
	dirs, err := parsePkgs(*pkgs)
	if err != nil {
		return err
	}
	if *listPkgs {
		fmt.Println(strings.Join(dirs, ","))
		return nil
	}
	u, err := newUniverse(root, append(slices.Clone(listedPkgs), dirs...))
	if err != nil {
		return err
	}
	var re *regexp.Regexp
	if *match != "" {
		if re, err = regexp.Compile(*match); err != nil {
			return err
		}
	}
	// all holds the keys of the mutants of every package, which the report needs to tell an entry of
	// the list of equivalent mutants that names no mutant from one outside the selection.
	var mutants []mutant
	all := map[string]bool{}
	for _, d := range slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(listedPkgs), dirs...)))) {
		selected := slices.Contains(dirs, d)
		files, err := goFiles(filepath.Join(root, d))
		if err != nil {
			return err
		}
		for _, f := range files {
			rel, _ := filepath.Rel(root, f)
			ms, err := u.generate(root, d, rel)
			if err != nil {
				return err
			}
			for _, m := range ms {
				all[m.Key] = true
				if selected && (re == nil || re.MatchString(m.Key) || re.MatchString(fmt.Sprintf("%v:%v", m.File, m.Line))) {
					mutants = append(mutants, m)
				}
			}
		}
	}
	eq, err := readEquivalent(filepath.Join(root, *equivalent))
	if err != nil {
		return err
	}
	var sel selection
	c := choice{since: *since, changedTests: *changedTests, listed: *listed, sample: *sample, seed: *seed, shard: *shard}
	if *skip != "" {
		if c.skip, err = regexp.Compile(*skip); err != nil {
			return err
		}
	}
	if mutants, sel, err = narrow(root, mutants, eq, c); err != nil {
		return err
	}
	if *list {
		for _, m := range mutants {
			fmt.Printf("%v:%v\t%v\n", m.File, m.Line, m.Key)
		}
		fmt.Fprintf(os.Stderr, "%v mutants\n", len(mutants))
		return nil
	}
	r := &runner{root: root, bugShards: *bugShards, factor: *factor, minTime: *minTime, maxTime: *maxTime, baselineTime: *baselineTime, memory: *memory, procs: *procs, gocache: *gocache, quick: quickTest}
	if *first != "" {
		if r.first, err = regexp.Compile(*first); err != nil {
			return err
		}
	}
	if *planOnly {
		r.out, err = os.MkdirTemp("", "mutation-plan-")
		if err != nil {
			return err
		}
		defer func() { _ = os.RemoveAll(r.out) }()
		sum, err := fingerprint(root)
		if err != nil {
			return err
		}
		if err := r.plan(pkgsOf(mutants), *jobs); err != nil {
			return err
		}
		if *baselinesPath != "" {
			r.baselines.Fingerprint = sum
			if err := r.baselines.write(*baselinesPath); err != nil {
				return err
			}
		}
		r.writePlan(os.Stdout, mutants, eq, *jobs, *planShards, *seed)
		return nil
	}
	if *out == "" {
		return fmt.Errorf("-out is required")
	}
	if *out, err = filepath.Abs(*out); err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	if err := checkFingerprint(root, *out); err != nil {
		return err
	}
	if *merge != "" {
		if err := mergeShards(*out, *merge, mutants); err != nil {
			return err
		}
	}
	resultsPath := filepath.Join(*out, "results.jsonl")
	results, err := readResults(resultsPath)
	if err != nil {
		return err
	}
	writeReportFile := func() error {
		f, err := os.Create(filepath.Join(*out, "report.txt"))
		if err != nil {
			return err
		}
		writeReport(f, mutants, all, results, eq)
		if err := f.Close(); err != nil {
			return err
		}
		writeReport(os.Stdout, mutants, all, results, eq)
		return writeSummaryFiles(*out, mutants, all, results, eq, sel)
	}
	if *reportOnly || *merge != "" {
		return writeReportFile()
	}

	var todo []mutant
	for _, m := range mutants {
		if _, ok := results[m.Key]; !ok {
			todo = append(todo, m)
		}
	}
	fmt.Fprintf(os.Stderr, "%v mutants, %v with a result already, %v to run with %v at once\n",
		len(mutants), len(mutants)-len(todo), len(todo), *jobs)
	r.out = *out
	if *baselinesPath != "" {
		if r.baselines, err = readBaselines(*baselinesPath); err != nil {
			return err
		}
		if err := checkBaselines(r.baselines, root); err != nil {
			return err
		}
	}
	if err := r.plan(pkgsOf(todo), *jobs); err != nil {
		return err
	}
	planned := time.Since(began)
	fmt.Fprintf(os.Stderr, "planned in %v\n", planned.Round(time.Second))

	rf, err := os.OpenFile(resultsPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = rf.Close() }()
	n := 0
	ctx := context.Background()
	if *budget > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, began.Add(*budget))
		defer cancel()
	}
	err = runMutants(ctx, todo, *jobs, filepath.Join(*out, "work"), r.run, func(res result) error {
		n++
		results[res.Key] = res
		line, err := json.Marshal(res)
		if err != nil {
			return err
		}
		if _, err := rf.Write(append(line, '\n')); err != nil {
			return err
		}
		if res.Status == statusSurvived || res.Status == statusUncovered || n%50 == 0 {
			fmt.Fprintf(os.Stderr, "%v/%v %v: %v %v:%v %v\n", n, len(todo), time.Since(began).Round(time.Second),
				res.Status, res.File, res.Line, res.Key)
		}
		return nil
	})
	if errors.Is(err, context.DeadlineExceeded) && *budget > 0 {
		fmt.Fprintf(os.Stderr, "stopped after the budget of %v, with %v mutants without a result\n", *budget, len(todo)-n)
	} else if err != nil {
		return err
	}
	if err := rf.Close(); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "ran %v mutants in %v\n", n, time.Since(began).Round(time.Second))
	return writeReportFile()
}

// validateFlags for numeric bounds before running.
func validateFlags(jobs int, factor float64, minTime time.Duration, memory int64, baselineTime, maxTime, budget time.Duration) error {
	if jobs < 1 {
		return fmt.Errorf("-j must be at least 1, got %v", jobs)
	}
	if !(factor > 0) || math.IsInf(factor, 0) {
		return fmt.Errorf("-factor must be positive and finite, got %v", factor)
	}
	if minTime < 0 {
		return fmt.Errorf("-min-time must be non-negative, got %v", minTime)
	}
	if baselineTime <= 0 {
		return fmt.Errorf("-baseline-time must be positive, got %v", baselineTime)
	}
	if maxTime <= 0 || maxTime < minTime {
		return fmt.Errorf("-max-time must be positive and at least -min-time, got %v", maxTime)
	}
	if budget < 0 {
		return fmt.Errorf("-budget must be non-negative, got %v", budget)
	}
	if memory < 0 {
		return fmt.Errorf("-memory must be non-negative, got %v", memory)
	}
	return nil
}

// parsePkgs from the comma-separated -pkgs flag, normalizing paths and deduplicating entries.
func parsePkgs(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "all" {
		return slices.Clone(listedPkgs), nil
	}
	var dirs []string
	seen := map[string]bool{}
	for p := range strings.SplitSeq(raw, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		p = path.Clean(p)
		if !seen[p] {
			seen[p] = true
			dirs = append(dirs, p)
		}
	}
	if len(dirs) == 0 {
		return nil, fmt.Errorf("-pkgs must name at least one package")
	}
	return dirs, nil
}

// runMutants across jobs workers using per-worker directories under workRoot, calling onResult for
// each completed mutant. On any statusError result or onResult error, or when ctx ends, it cancels
// in-flight workers and waits for all workers to exit before returning. A mutant whose run was
// cancelled has no result.
func runMutants(ctx context.Context, todo []mutant, jobs int, workRoot string, run func(context.Context, mutant, string) result, onResult func(result) error) error {
	dirs := make([]string, jobs)
	for w := range jobs {
		dir := filepath.Join(workRoot, fmt.Sprint(w))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		dirs[w] = dir
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	work := make(chan mutant)
	done := make(chan result)
	var wg sync.WaitGroup
	for _, dir := range dirs {
		wg.Go(func() {
			for m := range work {
				if runCtx.Err() != nil {
					return
				}
				res := run(runCtx, m, dir)
				if res.Status == statusStopped {
					return
				}
				select {
				case done <- res:
				case <-runCtx.Done():
					return
				}
			}
		})
	}
	feederDone := make(chan struct{})
	go func() {
		defer close(feederDone)
		defer close(done)
		defer wg.Wait()
		defer close(work)
		for _, m := range todo {
			select {
			case work <- m:
			case <-runCtx.Done():
				return
			}
		}
	}()
	defer func() {
		cancel()
		<-feederDone
	}()
	for res := range done {
		if res.Status == statusError {
			return fmt.Errorf("%v: %v", res.Key, res.Detail)
		}
		if err := onResult(res); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// moduleRoot is the directory of the go.mod of the module in which the command runs.
func moduleRoot() (string, error) {
	out, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		return "", err
	}
	gomod := strings.TrimSpace(string(out))
	if gomod == "" || gomod == os.DevNull {
		return "", fmt.Errorf("not in a module")
	}
	return filepath.Dir(gomod), nil
}

// fingerprint of what the results of the module in root depend on: the .go files at the root, the
// files under internal but this command, among them the binding of SQLite in internal/sqlite, which
// judges, go.mod, go.sum, and the version of Go.
func fingerprint(root string) (string, error) {
	h := sha256.New()
	version, err := exec.Command("go", "env", "GOVERSION").Output()
	if err != nil {
		return "", err
	}
	_, _ = h.Write(version)
	add := func(path string) error {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		_, _ = fmt.Fprintf(h, "%v %v\n", rel, len(data))
		_, _ = h.Write(data)
		return nil
	}
	for _, name := range []string{"go.mod", "go.sum"} {
		if err := add(filepath.Join(root, name)); err != nil {
			return "", err
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		if err := add(filepath.Join(root, e.Name())); err != nil {
			return "", err
		}
	}
	err = filepath.WalkDir(filepath.Join(root, "internal"), func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && path == filepath.Join(root, "internal", "sql", "mutation"):
			return filepath.SkipDir
		case d.IsDir():
			return nil
		}
		return add(path)
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// checkFingerprint of the module in root against the one that the results in out were made with, and
// record it if out has none, so that results of other code are never reused.
func checkFingerprint(root, out string) error {
	sum, err := fingerprint(root)
	if err != nil {
		return err
	}
	path := filepath.Join(out, "fingerprint")
	old, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return os.WriteFile(path, []byte(sum+"\n"), 0o644)
	case err != nil:
		return err
	case strings.TrimSpace(string(old)) != sum:
		return fmt.Errorf("the results in %v are of other code or another SQLite or Go; remove the directory or use another -out", out)
	}
	return nil
}
