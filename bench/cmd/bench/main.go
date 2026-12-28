// Command bench runs the workloads of the package bench, and compares two results:
//
//	go run ./cmd/bench run -scale medium
//	go run ./cmd/bench compare results/<before>.json results/<after>.json
//
// See the README of the module.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"
	"time"

	"maragu.dev/s4ql/bench"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := start(ctx, os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		_, _ = fmt.Fprintln(os.Stderr, "bench:", err)
		os.Exit(1)
	}
}

func start(ctx context.Context, args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "run":
			return run(ctx, args[1:])
		case "compare":
			return compare(args[1:])
		}
	}
	return errors.New("usage: bench run [flags], or bench compare <before>.json <after>.json")
}

func compare(args []string) error {
	if len(args) != 2 {
		return errors.New("usage: bench compare <before>.json <after>.json")
	}
	before, err := bench.ReadResult(args[0])
	if err != nil {
		return err
	}
	after, err := bench.ReadResult(args[1])
	if err != nil {
		return err
	}
	return bench.WriteDiff(os.Stdout, before, after)
}

// weights is the flag -weights.
type weights map[string]int

func (w weights) String() string { return "" }

func (w weights) Set(text string) error {
	for one := range strings.SplitSeq(text, ",") {
		name, value, ok := strings.Cut(one, "=")
		n, err := strconv.Atoi(value)
		if !ok || err != nil {
			return fmt.Errorf("%q is not <workload>/<operation>=<weight>", one)
		}
		w[name] = n
	}
	return nil
}

func run(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	o := bench.Options{Weights: weights{}, Progress: os.Stderr}
	scale := flags.String("scale", string(bench.ScaleSmall), fmt.Sprint("the size of the tables, one of ", bench.Scales))
	flags.Uint64Var(&o.Seed, "seed", 1, "the seed of everything random")
	names := flags.String("workloads", "", "the workloads to run, separated by commas, of "+strings.Join(bench.Workloads(), ", ")+"; all if empty")
	flags.Var(weights(o.Weights), "weights", "other weights of operations, such as cloakroom/hang=50,cloakroom/hand-back=0")
	flags.IntVar(&o.Operations, "operations", 0, "the number of operations of each workload in a repetition, in place of that of the scale")
	flags.IntVar(&o.Repetitions, "repetitions", 10, "the number of repetitions to measure")
	flags.StringVar(&o.Dir, "dir", "", "the directory for the databases, on the disk to measure")
	out := flags.String("out", "results", "the directory for the result, which must exist")
	maxLoad := flags.Float64("max-load", 1.5, "the load average above which the run warns that its times cannot be trusted")
	dry := flags.Bool("dry-run", false, "print the result and write no file, also with changes in the working tree")
	profiles := flags.String("profile", "", "a directory, which must exist, for profiles of the CPU and of the allocations of the whole run, with the engine and the operation as labels; only with -dry-run, since a profile adds to the times")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *profiles != "" && !*dry {
		return errors.New("-profile adds to the times, so it needs -dry-run")
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unknown argument %q", flags.Arg(0))
	}
	if o.Repetitions < 1 {
		return errors.New("the number of repetitions must be at least 1")
	}
	o.Scale = bench.Scale(*scale)
	if *names != "" {
		o.Workloads = strings.Split(*names, ",")
	}

	r := bench.Result{Started: time.Now().UTC().Truncate(time.Second), Go: runtime.Version(), SQLite: bench.SQLiteVersion(), Scale: o.Scale, Seed: o.Seed, Repetitions: o.Repetitions, MaxLoad: *maxLoad}
	var err error
	r.Commit, err = bench.Commit(ctx)
	switch {
	case *dry && errors.Is(err, bench.ErrDirty):
		r.Commit = "changed"
	case err != nil:
		return err
	}
	if !*dry {
		if info, err := os.Stat(*out); err != nil || !info.IsDir() {
			return fmt.Errorf("the directory for the result, %v, does not exist", *out)
		}
	}
	if r.Machine, err = bench.ThisMachine(ctx); err != nil {
		return err
	}
	if r.LoadAverage, err = bench.LoadAverage(ctx); err != nil {
		return err
	}
	warn(r)
	if *profiles != "" {
		o.Label = true
		// The default samples one allocation for each 512 KiB, which is too few for a small operation.
		runtime.MemProfileRate = 16 << 10
		cpu, err := os.Create(filepath.Join(*profiles, "cpu.pprof"))
		if err != nil {
			return err
		}
		if err := pprof.StartCPUProfile(cpu); err != nil {
			return errors.Join(err, cpu.Close())
		}
		defer func() { _ = cpu.Close() }()
		defer pprof.StopCPUProfile()
	}
	if r.Workloads, err = bench.Run(ctx, o); err != nil {
		return err
	}
	if *profiles != "" {
		pprof.StopCPUProfile()
		if err := writeAllocations(filepath.Join(*profiles, "allocs.pprof")); err != nil {
			return err
		}
	}
	if r.LoadAverageEnd, err = bench.LoadAverage(ctx); err != nil {
		return err
	}
	if err := r.WriteTable(os.Stdout); err != nil {
		return err
	}
	warn(r)
	if *dry {
		return nil
	}
	// The tree may have changed during the run.
	if commit, err := bench.Commit(ctx); err != nil {
		return fmt.Errorf("no result is written: %w", err)
	} else if commit != r.Commit {
		return fmt.Errorf("no result is written: the working tree went from %v to %v during the run", r.Commit, commit)
	}
	path, err := r.Write(*out)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(os.Stderr, "\nwrote %v and its table beside it\n", filepath.Clean(path))
	return nil
}

// writeAllocations of the process since its start to the file at path, as a profile, which has no labels.
func writeAllocations(path string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	return errors.Join(pprof.Lookup("allocs").WriteTo(f, 0), f.Close())
}

// warn if the machine is too busy.
func warn(r bench.Result) {
	warning := r.LoadWarning()
	if warning == "" {
		return
	}
	line := strings.Repeat("!", 72)
	_, _ = fmt.Fprintf(os.Stderr, "\n%v\n%v\n%v\n\n", line, warning, line)
}
