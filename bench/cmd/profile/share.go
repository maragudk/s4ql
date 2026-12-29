package main

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/google/pprof/profile"

	"maragu.dev/s4ql/bench"
)

// shareOf each operation on an engine that some functions are, with all that they called. Each column is a
// name and an expression for the functions, such as read=^core.readRow$, against their names without the
// directories of the package. After a "<", a second expression names a caller that one of them must have, at
// any distance: ^fmt.Sprint$<^core\. is what the core has printed. A sample counts once for a column, however many of the functions are on its
// stack, so that the columns overlap where one function calls another. The store is left out.
func shareOf(args []string, w io.Writer) error {
	flags := flag.NewFlagSet("share", flag.ContinueOnError)
	out := flags.String("out", "", "the directory of the profiles")
	kind := flags.String("kind", kindCPU, "the kind of profile: cpu, for the CPU time, or allocs, for the objects")
	engine := flags.String("engine", engines[0], fmt.Sprint("the engine, one of ", engines))
	least := flags.Float64("least", 0, "leave out the operations without a share of this many percent")
	if err := flags.Parse(args); err != nil {
		return err
	}
	value := map[string]string{kindCPU: "cpu", kindAllocs: "alloc_objects"}[*kind]
	if value == "" || !slices.Contains(engines, *engine) || flags.NArg() == 0 {
		return errors.New("usage: profile share -out <directory> [-kind cpu|allocs] [-engine s4ql|SQLite] <name>=<functions> and more")
	}
	var names []string
	var functions, callers []*regexp.Regexp
	for _, arg := range flags.Args() {
		name, expression, _ := strings.Cut(arg, "=")
		function, caller, _ := strings.Cut(cmp.Or(expression, name), "<")
		re, err := regexp.Compile(function)
		if err != nil {
			return err
		}
		by, err := regexp.Compile(caller)
		if err != nil {
			return err
		}
		if caller == "" {
			by = nil
		}
		names, functions, callers = append(names, name), append(functions, re), append(callers, by)
	}

	rows := [][]string{append([]string{""}, names...)}
	for _, workload := range bench.Workloads() {
		p, err := readProfile(filepath.Join(*out, workload+"-"+*kind+".pprof"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		i, err := valueIndex(p, value)
		if err != nil {
			return err
		}
		all, parts := map[string]int64{}, map[string][]int64{}
		for _, s := range p.Sample {
			frames, operation := framesOf(s), label(s, "operation")
			if label(s, "engine") != *engine || slices.ContainsFunc(frames, isStore) || *kind == kindAllocs && owner(frames) == groupHarness {
				continue
			}
			all[operation] += s.Value[i]
			if parts[operation] == nil {
				parts[operation] = make([]int64, len(functions))
			}
			for j, re := range functions {
				at := slices.IndexFunc(frames, func(f frame) bool { return re.MatchString(short(f.function)) })
				if at >= 0 && (callers[j] == nil || slices.ContainsFunc(frames[at+1:], func(f frame) bool { return callers[j].MatchString(short(f.function)) })) {
					parts[operation][j] += s.Value[i]
				}
			}
		}
		for _, operation := range slices.Sorted(maps.Keys(all)) {
			if float64(slices.Max(parts[operation])) < *least/100*float64(all[operation]) {
				continue
			}
			row := []string{operation}
			for _, v := range parts[operation] {
				row = append(row, share(v, all[operation]))
			}
			rows = append(rows, row)
		}
	}
	if len(rows) == 1 {
		return fmt.Errorf("no such profiles in %q", *out)
	}
	return table(w, func(w io.Writer) {
		for _, row := range rows {
			_, _ = fmt.Fprintf(w, "%v\t\n", strings.Join(row, "\t"))
		}
	})
}

// readProfile from a file.
func readProfile(path string) (*profile.Profile, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	p, err := profile.Parse(file)
	if err := errors.Join(err, file.Close()); err != nil {
		return nil, fmt.Errorf("%v: %w", path, err)
	}
	return p, nil
}
