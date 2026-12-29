// Command profile runs the workloads of the package bench under Go's profilers, and says where the CPU
// time, the allocations, and the waits of each operation go, on s4ql and on SQLite:
//
//	go run ./cmd/profile run -scale medium -out <directory>
//	go run ./cmd/profile report -out <directory>
//	go run ./cmd/profile share -out <directory> 'names=^engine.buildQuery$'
//
// The target bench-profile of the Makefile runs it in a Linux container, which is where the CPU profile
// has the frames of C. See the README of the module.
package main

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/metrics"
	"runtime/pprof"
	rtrace "runtime/trace"
	"strings"
	"syscall"
	"time"

	"github.com/google/pprof/profile"

	"maragu.dev/s4ql/bench"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := start(ctx, os.Args[1:], os.Stdout); err != nil && !errors.Is(err, flag.ErrHelp) {
		_, _ = fmt.Fprintln(os.Stderr, "profile:", err)
		os.Exit(1)
	}
}

func start(ctx context.Context, args []string, w io.Writer) error {
	if len(args) > 0 {
		switch args[0] {
		case "run":
			return run(ctx, args[1:], w)
		case "report":
			flags := flag.NewFlagSet("report", flag.ContinueOnError)
			out := flags.String("out", "", "the directory of the profiles")
			if err := flags.Parse(args[1:]); err != nil {
				return err
			}
			return report(*out)
		case "share":
			return shareOf(args[1:], w)
		}
	}
	return errors.New("usage: profile run -out <directory> [flags], profile report -out <directory>, or profile share -out <directory> [flags] <name>=<functions> and more")
}

// The kinds of a profile. Each runs in a process of its own, so that none adds to another.
const (
	kindCPU    = "cpu"
	kindWait   = "wait"
	kindAllocs = "allocs"
)

var kinds = []string{kindCPU, kindWait, kindAllocs}

// facts of one process under a profiler, beside its profile.
type facts struct {
	Kind   string       `json:"kind"`
	Result bench.Result `json:"result"`
	// Load average of the machine around the container, at the start of the whole run, and how the
	// container was limited.
	MachineLoad float64 `json:"machine_load"`
	Container   string  `json:"container,omitempty"`
	// Sync is the time of a write of 4 KiB with an fsync, on the disk of the databases.
	Sync ns `json:"sync_ns"`
	// Rate of the CPU profile, for each second of CPU time.
	Rate int `json:"rate,omitzero"`
	// FramesOfC says whether the CPU profile has the frames of C.
	FramesOfC bool `json:"frames_of_c,omitzero"`
	// CPU time that the system counted for the whole process while an operation ran, by operation, and Whole
	// for all of the CPU profile.
	CPU   []processCPU `json:"cpu,omitempty"`
	Whole ns           `json:"whole_cpu_ns,omitzero"`
	// Waits by operation, and the calls of C to the file system, of the wait run.
	Waits []waits `json:"waits,omitempty"`
	// Alone is how often each operation ran for the profile of the allocations, by its name.
	Alone map[string]int `json:"alone,omitempty"`
}

// processCPU is the CPU time of the process in all runs of an operation on an engine. It has what a
// profile cannot give to the operation, since Go takes the labels off a thread that looks for work.
type processCPU struct {
	Key  opKey `json:"key"`
	Runs int   `json:"runs"`
	Time ns    `json:"time_ns"`
}

// cpuTime of the process so far.
func cpuTime() ns {
	var u syscall.Rusage
	// It cannot fail for the process itself.
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &u)
	return ns(u.Utime.Nano() + u.Stime.Nano())
}

// waits of an operation on an engine, all together.
type waits struct {
	Key   opKey      `json:"key"`
	Spans spans      `json:"spans"`
	Files fileCounts `json:"files"`
}

func run(ctx context.Context, args []string, w io.Writer) error {
	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	o := bench.Options{Progress: os.Stderr}
	scale := flags.String("scale", string(bench.ScaleSmall), fmt.Sprint("the size of the tables, one of ", bench.Scales))
	flags.Uint64Var(&o.Seed, "seed", 1, "the seed of everything random")
	names := flags.String("workloads", "", "the workloads to run, separated by commas; all if empty")
	flags.IntVar(&o.Operations, "operations", 0, "the number of operations of each workload in a repetition of the CPU profile, in place of that of the scale")
	flags.IntVar(&o.Repetitions, "repetitions", 10, "the number of repetitions of the CPU profile")
	flags.StringVar(&o.Dir, "dir", "", "the directory for the databases, on the disk to measure")
	kindList := flags.String("kinds", strings.Join(kinds, ","), "the kinds of profile to take")
	rate := flags.Int("rate", 500, "the samples of the CPU profile for each second of CPU time")
	alone := flags.Int("alone", 200, "how often each operation runs, at most, for the profile of the allocations")
	waitOperations := flags.Int("wait-operations", 2000, "the number of operations of each workload in the execution trace")
	out := flags.String("out", "", "the directory for the profiles, which must exist")
	commit := flags.String("commit", "unknown", "the commit to name")
	container := flags.String("container", "", "how the container is limited, to name")
	machineLoad := flags.Float64("machine-load", 0, "the load average of the machine around the container")
	maxLoad := flags.Float64("max-load", 1.5, "the load average above which the run warns that its times cannot be trusted")
	one := flags.Bool("one", false, "take the one kind of the one workload in this process")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unknown argument %q", flags.Arg(0))
	}
	if o.Repetitions < 1 || *rate < 1 || *alone < 1 || *waitOperations < 1 {
		return errors.New("each number must be at least 1")
	}
	if info, err := os.Stat(*out); err != nil || !info.IsDir() {
		return fmt.Errorf("the directory for the profiles, %q, does not exist", *out)
	}
	o.Scale = bench.Scale(*scale)
	workloads := bench.Workloads()
	if *names != "" {
		workloads = strings.Split(*names, ",")
	}
	wanted := strings.Split(*kindList, ",")

	if !*one {
		load := *machineLoad
		if load == 0 {
			var err error
			if load, err = bench.LoadAverage(ctx); err != nil {
				return err
			}
		}
		_, _ = fmt.Fprintf(w, "The load average of the machine is %.2f.\n", load)
		if load > *maxLoad {
			_, _ = fmt.Fprintf(w, "!!! It is above %.2f, so the shares of CPU time and the allocations of this run can be used, and its times cannot.\n", *maxLoad)
		}
		self, err := os.Executable()
		if err != nil {
			return err
		}
		for _, name := range workloads {
			// What an earlier run left there is not of this one.
			old, err := filepath.Glob(filepath.Join(*out, name+"-*.json"))
			if err != nil {
				return err
			}
			for _, path := range old {
				if err := os.Remove(path); err != nil {
					return err
				}
			}
			for _, kind := range wanted {
				_, _ = fmt.Fprintf(w, "%v: %v\n", name, kind)
				// The later flags win.
				all := append([]string{"run"}, args...)
				all = append(all, "-one", "-workloads", name, "-kinds", kind, "-machine-load", fmt.Sprint(load))
				cmd := exec.CommandContext(ctx, self, all...)
				cmd.Stdout, cmd.Stderr = w, os.Stderr
				if err := cmd.Run(); err != nil {
					return fmt.Errorf("%v: %v: %w", name, kind, err)
				}
			}
		}
		return report(*out)
	}

	if len(workloads) != 1 || len(wanted) != 1 {
		return errors.New("-one is for one workload and one kind")
	}
	o.Workloads = workloads
	path := func(extension string) string { return filepath.Join(*out, workloads[0]+"-"+wanted[0]+extension) }
	f := facts{Kind: wanted[0], MachineLoad: *machineLoad, Container: *container, Result: bench.Result{
		Started: time.Now().UTC().Truncate(time.Second), Commit: *commit, Go: runtime.Version(), SQLite: bench.SQLiteVersion(),
		Scale: o.Scale, Seed: o.Seed, Repetitions: o.Repetitions, MaxLoad: *maxLoad,
	}}
	var err error
	if f.Result.Machine, err = bench.ThisMachine(ctx); err != nil {
		return err
	}
	if f.Result.LoadAverage, err = bench.LoadAverage(ctx); err != nil {
		return err
	}
	dir := o.Dir
	if dir == "" {
		dir = os.TempDir()
	}
	sync, err := syncTime(dir)
	if err != nil {
		return err
	}
	f.Sync = ns(sync)
	switch f.Kind {
	case kindCPU:
		err = takeCPU(ctx, o, *rate, path(".pprof"), &f)
	case kindWait:
		o.Operations, o.Repetitions = *waitOperations, 1
		err = takeWait(ctx, o, path(".trace"), &f)
	case kindAllocs:
		err = takeAllocs(ctx, o, *alone, path(".pprof"), &f)
	default:
		err = fmt.Errorf("no kind %q: the kinds are %v", f.Kind, strings.Join(kinds, ", "))
	}
	if err != nil {
		return err
	}
	if f.Result.LoadAverageEnd, err = bench.LoadAverage(ctx); err != nil {
		return err
	}
	text, err := json.Marshal(f, jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	return os.WriteFile(path(".json"), append(text, '\n'), 0o644)
}

// takeCPU profiles the CPU time of the repetitions of a run, with the engine and the operation as labels.
func takeCPU(ctx context.Context, o bench.Options, rate int, path string, f *facts) error {
	if err := framesOfC(); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "profile:", err)
	} else {
		f.FramesOfC = true
	}
	f.Rate = rate
	o.Label = true
	var raw bytes.Buffer
	var begun, err error
	var start ns
	used := map[opKey]*processCPU{}
	var keys []opKey
	o.Observe = func(engine, operation string) func() {
		k := opKey{engine, operation}
		if used[k] == nil {
			used[k] = &processCPU{Key: k}
			keys = append(keys, k)
		}
		// The load and the pass that counts are not of interest.
		if len(keys) == 1 && used[k].Runs == 0 {
			start = cpuTime()
			// StartCPUProfile sets a rate of 100, which the runtime refuses, with a line on the terminal, while
			// one is set. The profile states the rate that holds.
			runtime.SetCPUProfileRate(rate)
			begun = pprof.StartCPUProfile(&raw)
		}
		before := cpuTime()
		return func() {
			used[k].Time += cpuTime() - before
			used[k].Runs++
		}
	}
	f.Result.Workloads, err = bench.Run(ctx, o)
	f.Whole = cpuTime() - start
	pprof.StopCPUProfile()
	if err := errors.Join(err, begun); err != nil {
		return err
	}
	for _, k := range keys {
		f.CPU = append(f.CPU, *used[k])
	}
	p, err := profile.Parse(&raw)
	if err != nil {
		return err
	}
	if want := int64(time.Second) / int64(rate); p.Period != want {
		return fmt.Errorf("the profile has a period of %v ns, not %v", p.Period, want)
	}
	if runtime.GOOS == "linux" {
		if err := symbolize(p); err != nil {
			return fmt.Errorf("symbolize: %w", err)
		}
	}
	return writeProfile(p, path)
}

// writeProfile with a third label, "run", which has both the engine and the operation, such as
// "s4ql cloakroom/find", because pprof selects by one label at a time.
func writeProfile(p *profile.Profile, path string) error {
	for _, s := range p.Sample {
		if engine := label(s, "engine"); engine != "" {
			s.Label["run"] = []string{engine + " " + label(s, "operation")}
		}
	}
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	return errors.Join(p.Write(file), file.Close())
}

// takeWait writes an execution trace of one repetition, and adds up where the time of each operation went.
func takeWait(ctx context.Context, o bench.Options, path string, f *facts) error {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	files := map[opKey]*fileCounts{}
	var keys []opKey
	var started error
	o.Observe = func(engine, operation string) func() {
		// The load and the pass that counts are not of interest.
		if !rtrace.IsEnabled() && started == nil {
			started = rtrace.Start(file)
			countFiles(true)
		}
		k := opKey{engine, operation}
		if files[k] == nil {
			files[k] = &fileCounts{}
			keys = append(keys, k)
		}
		before := fileCalls()
		region := rtrace.StartRegion(ctx, regionOf(k))
		return func() {
			region.End()
			files[k].add(before, fileCalls())
		}
	}
	f.Result.Workloads, err = bench.Run(ctx, o)
	rtrace.Stop()
	countFiles(false)
	if err := errors.Join(err, started); err != nil {
		return err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	all, err := spansOf(file)
	if err != nil {
		return err
	}
	for _, k := range keys {
		if all[k] == nil {
			return fmt.Errorf("the execution trace has no %v", k)
		}
		f.Waits = append(f.Waits, waits{Key: k, Spans: *all[k], Files: *files[k]})
	}
	return nil
}

// takeAllocs profiles every allocation of each operation, which runs alone, with the engine and the
// operation as labels.
func takeAllocs(ctx context.Context, o bench.Options, count int, path string, f *facts) error {
	// A profile of every allocation makes one take many times as long, so the load goes without.
	runtime.MemProfileRate = 0
	f.Alone = map[string]int{}
	objects := []metrics.Sample{{Name: "/gc/heap/allocs:objects"}}
	allocated := func() uint64 {
		metrics.Read(objects)
		return objects[0].Value.Uint64()
	}
	snapshot := func() (*profile.Profile, error) {
		// The profile holds what was allocated before the last collection but one.
		runtime.GC()
		runtime.GC()
		var raw bytes.Buffer
		if err := pprof.Lookup("allocs").WriteTo(&raw, 0); err != nil {
			return nil, err
		}
		return profile.Parse(&raw)
	}
	var all []*profile.Profile
	err := bench.Alone(ctx, o, 100, count, func(engine, operation string, run func(func() bool) (int, error)) error {
		before, err := snapshot()
		if err != nil {
			return err
		}
		// The few runs of an operation that allocates for each row of a large table are alike.
		limit := allocated() + 20_000_000
		runtime.MemProfileRate = 1
		f.Alone[operation], err = run(func() bool { return allocated() > limit })
		runtime.MemProfileRate = 0
		if err != nil {
			return err
		}
		after, err := snapshot()
		if err != nil {
			return err
		}
		before.Scale(-1)
		p, err := profile.Merge([]*profile.Profile{after, before})
		if err != nil {
			return err
		}
		for _, s := range p.Sample {
			s.Label = map[string][]string{"engine": {engine}, "operation": {operation}}
		}
		all = append(all, p)
		return nil
	})
	if err != nil {
		return err
	}
	p, err := profile.Merge(all)
	if err != nil {
		return err
	}
	return writeProfile(p, path)
}
