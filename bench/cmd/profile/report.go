package main

import (
	"cmp"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/google/pprof/profile"

	"maragu.dev/s4ql/bench"
)

// The engines, by their names in the labels, in the order of the tables.
var engines = []string{"s4ql", "SQLite"}

// use of a resource by one operation on one engine, all its runs together.
type use struct {
	// samples of the profile, and the values of them.
	samples, value, objects int64
	// groups with their part of the value, own functions with what they used themselves, and cumulative
	// ones with what they and all that they called used.
	groups, own, cumulative map[string]int64
	// stages with their part of the value, without the store.
	stages map[string]int64
	// objects of each own function.
	ownObjects map[string]int64
}

func newUse() *use {
	return &use{groups: map[string]int64{}, stages: map[string]int64{}, own: map[string]int64{}, cumulative: map[string]int64{}, ownObjects: map[string]int64{}}
}

// without the group, the value of the use.
func (u *use) without(groups ...string) int64 {
	v := u.value
	for _, g := range groups {
		v -= u.groups[g]
	}
	return v
}

func label(s *profile.Sample, name string) string {
	if values := s.Label[name]; len(values) > 0 {
		return values[0]
	}
	return ""
}

// valueIndex of the type of sample.
func valueIndex(p *profile.Profile, name string) (int, error) {
	i := slices.IndexFunc(p.SampleType, func(t *profile.ValueType) bool { return t.Type == name })
	if i < 0 {
		return 0, fmt.Errorf("the profile has no %v", name)
	}
	return i, nil
}

// cpuUse by operation, and under the empty key what had no label: the load, the pass that counts, the
// fake store, and the collector in the background.
func cpuUse(p *profile.Profile) (map[opKey]*use, error) {
	count, err := valueIndex(p, "samples")
	if err != nil {
		return nil, err
	}
	value, err := valueIndex(p, "cpu")
	if err != nil {
		return nil, err
	}
	all := map[opKey]*use{}
	for _, s := range p.Sample {
		k := opKey{label(s, "engine"), label(s, "operation")}
		if all[k] == nil {
			all[k] = newUse()
		}
		u, frames := all[k], framesOf(s)
		if len(frames) == 0 {
			frames = []frame{{function: "[unknown]"}}
		}
		u.samples += s.Value[count]
		u.value += s.Value[value]
		group := groupOf(frames)
		u.groups[group] += s.Value[value]
		// The store is reported as a group alone, as the suite leaves its time out.
		if group == groupStore {
			continue
		}
		u.stages[stageOf(frames)] += s.Value[value]
		name := short(frames[0].function)
		switch {
		case name == kernelFrame && len(frames) > 1:
			name += " " + systemCaller(frames[1:])
		case strings.HasPrefix(name, "[/"):
			// A function of a library whose symbols are stripped, such as memcpy.
			i := slices.IndexFunc(frames, func(f frame) bool { return !strings.HasPrefix(f.function, "[/") })
			if i >= 0 {
				name = "libc < " + short(frames[i].function)
			}
		}
		u.own[name] += s.Value[value]
		addCumulative(u, frames, s.Value[value])
	}
	return all, nil
}

// systemCaller is the function that a call of the system was made for: the first that is not one of the
// wrappers of a call.
func systemCaller(frames []frame) string {
	wrappers := []string{"syscall", fileCall}
	for _, f := range frames {
		if !slices.Contains(wrappers, f.function) {
			return short(f.function)
		}
	}
	return short(frames[0].function)
}

func addCumulative(u *use, frames []frame, value int64) {
	seen := map[string]bool{}
	for _, f := range frames {
		// Everything is below the suite, so its functions say nothing.
		if pkg := packageOf(f.function); !f.c && (pkg == "main" || within(pkg, module+"/bench") || f.function == "runtime.main") {
			continue
		}
		if name := short(f.function); !seen[name] {
			seen[name] = true
			u.cumulative[name] += value
		}
	}
}

// allocsUse by operation: the bytes as the value, and the objects.
func allocsUse(p *profile.Profile) (map[opKey]*use, error) {
	objects, err := valueIndex(p, "alloc_objects")
	if err != nil {
		return nil, err
	}
	bytes, err := valueIndex(p, "alloc_space")
	if err != nil {
		return nil, err
	}
	all := map[opKey]*use{}
	for _, s := range p.Sample {
		k := opKey{label(s, "engine"), label(s, "operation")}
		if all[k] == nil {
			all[k] = newUse()
		}
		u, frames := all[k], framesOf(s)
		group := owner(frames)
		if slices.ContainsFunc(frames, isStore) {
			group = groupStore
		}
		u.value += s.Value[bytes]
		u.objects += s.Value[objects]
		u.groups[group] += s.Value[bytes]
		u.ownObjects[group] += s.Value[objects]
		if group == groupStore || group == groupHarness {
			continue
		}
		site := siteOf(frames)
		u.own[site] += s.Value[bytes]
		u.ownObjects[site] += s.Value[objects]
		addCumulative(u, frames, s.Value[objects])
	}
	return all, nil
}

// measured is all that a run found about one workload, from its kinds of profile, each of which can lack.
type measured struct {
	facts  map[string]*facts
	cpu    map[opKey]*use
	allocs map[opKey]*use
}

func (m *measured) any() *facts {
	for _, kind := range kinds {
		if f := m.facts[kind]; f != nil {
			return f
		}
	}
	return nil
}

func readMeasured(dir, workload string) (*measured, error) {
	m := &measured{facts: map[string]*facts{}}
	for _, kind := range kinds {
		path := filepath.Join(dir, workload+"-"+kind)
		text, err := os.ReadFile(path + ".json")
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		f := &facts{}
		if err := json.Unmarshal(text, f); err != nil {
			return nil, fmt.Errorf("%v.json: %w", path, err)
		}
		if g := m.any(); g != nil && (g.Result.Commit != f.Result.Commit || g.Result.Scale != f.Result.Scale || g.Result.Seed != f.Result.Seed || g.Result.Go != f.Result.Go) {
			return nil, fmt.Errorf("%v.json is of another commit, scale, seed, or version of Go than the other profiles of %v beside it", path, workload)
		}
		m.facts[kind] = f
		if kind == kindWait {
			continue
		}
		file, err := os.Open(path + ".pprof")
		if err != nil {
			return nil, err
		}
		p, err := profile.Parse(file)
		if err := errors.Join(err, file.Close()); err != nil {
			return nil, fmt.Errorf("%v.pprof: %w", path, err)
		}
		if kind == kindCPU {
			m.cpu, err = cpuUse(p)
		} else {
			m.allocs, err = allocsUse(p)
		}
		if err != nil {
			return nil, fmt.Errorf("%v.pprof: %w", path, err)
		}
	}
	return m, nil
}

// report writes a summary of each workload that has profiles in dir beside them, whose name has the date
// and the commit.
func report(dir string) error {
	found := false
	for _, workload := range bench.Workloads() {
		m, err := readMeasured(dir, workload)
		if err != nil {
			return err
		}
		f := m.any()
		if f == nil {
			continue
		}
		found = true
		name := fmt.Sprintf("%v-%v-%v-profile-%v-%v.txt", f.Result.Started.Format(time.DateOnly), shortCommit(f.Result.Commit), f.Result.Scale, systemOf(f), workload)
		file, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		if err := errors.Join(m.write(file, workload), file.Close()); err != nil {
			return err
		}
	}
	if !found {
		return fmt.Errorf("no profiles in %q", dir)
	}
	return nil
}

// shortCommit gives the first 8 letters of a commit, and "changed" as it is.
func shortCommit(commit string) string { return commit[:min(8, len(commit))] }

// systemOf the run, in lower case, such as linux.
func systemOf(f *facts) string {
	if len(f.Result.Machine.System) >= 6 && f.Result.Machine.System[:6] == "Darwin" {
		return "macos"
	}
	return "linux"
}

// median of the values, which is what the suite gives for the ratios of the repetitions.
func median(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := slices.Sorted(slices.Values(values))
	middle := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[middle]
	}
	return (sorted[middle-1] + sorted[middle]) / 2
}

func mean(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sum := 0.0
	for _, v := range values {
		sum += v
	}
	return sum / float64(len(values))
}

// table aligns the columns that f writes, separated by tabs, to the right.
func table(w io.Writer, f func(w io.Writer)) error {
	t := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	f(t)
	if err := t.Flush(); err != nil {
		return err
	}
	_, err := fmt.Fprintln(w)
	return err
}

func share(part, whole int64) string {
	if whole == 0 {
		return "-"
	}
	if part == 0 {
		return "."
	}
	return fmt.Sprintf("%.1f", 100*float64(part)/float64(whole))
}

// write the summary of the workload.
func (m *measured) write(w io.Writer, workload string) error {
	p := func(format string, args ...any) { _, _ = fmt.Fprintf(w, format, args...) }
	f := m.any()
	p("%v at the scale %v under profilers, s4ql %v, seed %v\n", workload, f.Result.Scale, shortCommit(f.Result.Commit), f.Result.Seed)
	p("%v, %v cores, %v %v, %v, SQLite %v\n", f.Result.Machine.CPU, f.Result.Machine.Cores, f.Result.Machine.System, f.Result.Machine.Arch, f.Result.Go, f.Result.SQLite)
	if f.Container != "" {
		p("container: %v\n", f.Container)
	}
	for _, kind := range kinds {
		if f := m.facts[kind]; f != nil {
			p("%v: %v UTC, load average %.2f of the machine at the start of the run, and %.2f and %.2f where this ran; write of 4 KiB with fsync %.0f µs\n",
				kind, f.Result.Started.Format("2006-01-02 15:04"), f.MachineLoad, f.Result.LoadAverage, f.Result.LoadAverageEnd, micro(float64(f.Sync)))
		}
	}
	if f.MachineLoad > f.Result.MaxLoad {
		p("!!! The load was above %.2f: do not use the times.\n", f.Result.MaxLoad)
	}
	p("\n")
	var ops []string
	counts := map[string]int{}
	var results []bench.OperationResult
	if c := m.facts[kindCPU]; c != nil {
		results = c.Result.Workloads[0].Results
		for _, r := range results {
			ops = append(ops, r.Name)
			counts[r.Name] = r.Samples
		}
		if err := m.writeCPU(w, workload, c, results, counts); err != nil {
			return err
		}
	}
	if c := m.facts[kindWait]; c != nil {
		if err := writeWaits(w, c); err != nil {
			return err
		}
	}
	if c := m.facts[kindAllocs]; c != nil {
		if len(ops) == 0 {
			for k := range m.allocs {
				if name := k.Operation[len(workload)+1:]; !slices.Contains(ops, name) {
					ops = append(ops, name)
				}
			}
			slices.Sort(ops)
		}
		if err := m.writeAllocs(w, workload, c, ops); err != nil {
			return err
		}
	}
	for _, op := range ops {
		if err := m.writeOperation(w, opKey{"", workload + "/" + op}, counts[op]); err != nil {
			return err
		}
	}
	return nil
}

func micro(ns float64) float64 { return ns / 1000 }

func (m *measured) writeCPU(w io.Writer, workload string, f *facts, results []bench.OperationResult, counts map[string]int) error {
	_, _ = fmt.Fprintf(w, "CPU, at %v samples for each second of CPU time, over %v repetitions without their warm-up; frames of C: %v.\n", f.Rate, f.Result.Repetitions, f.FramesOfC)
	_, _ = fmt.Fprint(w, "Wall and CPU time are means for one operation, without the requests to the store and what the goroutines of the operation used for them, which is the store CPU.\n",
		"process: the CPU time that the system counted for the whole process meanwhile, also for the fake store, the collector in the background, and threads that looked for work, which no sample gives to an operation.\n\n")
	sampled := int64(0)
	for _, u := range m.cpu {
		sampled += u.value
	}
	process := map[opKey]string{}
	for _, c := range f.CPU {
		process[c.Key] = fmt.Sprintf("%.1f", micro(float64(c.Time)/float64(c.Runs)))
	}
	// An operation without a sample used little, and not nothing.
	cpu := func(value int64, u *use, n float64) string {
		if u.samples == 0 {
			return "-"
		}
		return fmt.Sprintf("%.1f", micro(float64(value)/n))
	}
	err := table(w, func(w io.Writer) {
		_, _ = fmt.Fprint(w, "operation\tx SQLite\ts4ql wall µs\tCPU µs\tstore CPU µs\tprocess µs\tsamples\tSQLite wall µs\tCPU µs\tprocess µs\tsamples\t\n")
		for _, r := range results {
			if r.S4QL == nil || r.SQLite == nil {
				continue
			}
			n := float64(counts[r.Name])
			a, b := m.cpu[opKey{engines[0], workload + "/" + r.Name}], m.cpu[opKey{engines[1], workload + "/" + r.Name}]
			if a == nil || b == nil {
				a, b = cmp.Or(a, newUse()), cmp.Or(b, newUse())
			}
			_, _ = fmt.Fprintf(w, "%v\t%.1f\t%.1f\t%v\t%v\t%v\t%v\t%.1f\t%v\t%v\t%v\t\n", r.Name, median(r.Ratio),
				micro(mean(r.S4QL.Mean)), cpu(a.without(groupStore), a, n), cpu(a.groups[groupStore], a, n), process[opKey{engines[0], workload + "/" + r.Name}], a.samples,
				micro(mean(r.SQLite.Mean)), cpu(b.value, b, n), process[opKey{engines[1], workload + "/" + r.Name}], b.samples)
		}
	})
	if err != nil {
		return err
	}
	// percents of each operation on the engine, by the names in their order.
	percents := func(engine string, names []string, of func(u *use) map[string]int64) error {
		return table(w, func(w io.Writer) {
			var uses []*use
			for _, r := range results {
				if u := m.cpu[opKey{engine, workload + "/" + r.Name}]; u != nil {
					uses = append(uses, u)
					_, _ = fmt.Fprintf(w, "\t%v", r.Name)
				}
			}
			_, _ = fmt.Fprintln(w, "\t")
			for _, name := range names {
				if !slices.ContainsFunc(uses, func(u *use) bool { return of(u)[name] > 0 }) {
					continue
				}
				_, _ = fmt.Fprintf(w, "%v\t", name)
				for _, u := range uses {
					_, _ = fmt.Fprintf(w, "%v\t", share(of(u)[name], u.without(groupStore)))
				}
				_, _ = fmt.Fprintln(w)
			}
		})
	}
	var ran, asked []string
	for _, g := range groups {
		if g.name != groupStore {
			ran = append(ran, g.name)
		}
	}
	for _, s := range stages {
		asked = append(asked, s.name)
	}
	for _, engine := range engines {
		_, _ = fmt.Fprintf(w, "Percent of the CPU time of an operation on %v, by what ran:\n\n", engine)
		if err := percents(engine, ran, func(u *use) map[string]int64 { return u.groups }); err != nil {
			return err
		}
	}
	_, _ = fmt.Fprint(w, "Percent of the same CPU time on s4ql, by the stage of the statement that it was for:\n\n")
	if err := percents(engines[0], asked, func(u *use) map[string]int64 { return u.stages }); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(w, "All samples together are %v %% of the %.2f s of CPU time that the system counted.\n", share(sampled, int64(f.Whole)), time.Duration(f.Whole).Seconds())
	if u := m.cpu[opKey{}]; u != nil {
		_, _ = fmt.Fprintf(w, "Outside the operations, %.2f s: the copies of the databases, the warm-up, the comparison of the answers, the fake store, and what belongs to no goroutine of an operation. By what ran, in s:\n\n", time.Duration(u.value).Seconds())
		return table(w, func(w io.Writer) {
			for _, g := range groups {
				if v := u.groups[g.name]; v > 0 {
					_, _ = fmt.Fprintf(w, "%v\t%.2f\t\n", g.name, time.Duration(v).Seconds())
				}
			}
		})
	}
	return nil
}

func writeWaits(w io.Writer, f *facts) error {
	_, _ = fmt.Fprint(w, "Where the wall time of an operation goes, in µs, from an execution trace. The trace adds to every call of C and to every hand-over, in go and in C, so all is longer than the wall time above, and the shares are rough.\n",
		"go: a goroutine of the operation ran Go. C: none did, and one was in C or the kernel. ready: one could run and none did. idle: all waited.\n",
		"files: the time in C that was in calls to the file system, and of it fsync. wakes: how often a goroutine of the operation was woken.\n\n")
	return table(w, func(w io.Writer) {
		_, _ = fmt.Fprint(w, "operation\tengine\truns\tall\tstore\tgo\tC\tready\tidle\tfiles\tfsync\twakes\tgoroutines\t")
		for _, kind := range fileKinds {
			_, _ = fmt.Fprintf(w, "%v\t", kind)
		}
		_, _ = fmt.Fprintln(w)
		sorted := slices.Clone(f.Waits)
		slices.SortStableFunc(sorted, func(a, b waits) int {
			return cmp.Or(cmp.Compare(a.Key.Operation, b.Key.Operation), -cmp.Compare(a.Key.Engine, b.Key.Engine))
		})
		for _, x := range sorted {
			n := float64(x.Spans.Count)
			us := func(d ns) string { return fmt.Sprintf("%.1f", micro(float64(d))/n) }
			var files ns
			for _, c := range x.Files {
				files += c.Time
			}
			_, _ = fmt.Fprintf(w, "%v\t%v\t%v\t%v\t%v\t%v\t%v\t%v\t%v\t%v\t%v\t%.1f\t%.1f\t", filepath.Base(x.Key.Operation), x.Key.Engine, x.Spans.Count,
				us(x.Spans.Total), us(x.Spans.Store), us(x.Spans.Go), us(x.Spans.C), us(x.Spans.Ready), us(x.Spans.Idle), us(files), us(x.Files[0].Time),
				float64(x.Spans.Wakes)/n, float64(x.Spans.Goroutines)/n)
			for _, c := range x.Files {
				_, _ = fmt.Fprintf(w, "%.2f\t", float64(c.Calls)/n)
			}
			_, _ = fmt.Fprintln(w)
		}
	})
}

func (m *measured) writeAllocs(w io.Writer, workload string, f *facts, ops []string) error {
	_, _ = fmt.Fprint(w, "Allocations in Go for one operation, each counted, over the runs of the operation alone. The suite's own and those of the store and its client are left out of the totals. What SQLite allocates in C is not in here. Go puts objects without pointers of less than 16 bytes together, and a block of them counts once.\n\n")
	return table(w, func(w io.Writer) {
		_, _ = fmt.Fprint(w, "operation\truns\ts4ql objects\tbytes\tSQLite objects\tbytes\t")
		shown := []string{groupEngine, groupStmt, groupCore, groupBinding, groupOtherS4QL, groupDriver, groupOther, groupHarness, groupStore}
		for _, g := range shown {
			_, _ = fmt.Fprintf(w, "%v\t", g)
		}
		_, _ = fmt.Fprintln(w, "(objects on s4ql by who asked)\t")
		for _, op := range ops {
			runs := f.Alone[workload+"/"+op]
			n := float64(runs)
			_, _ = fmt.Fprintf(w, "%v\t%v\t", op, runs)
			for _, engine := range engines {
				u := m.allocs[opKey{engine, workload + "/" + op}]
				if u == nil {
					u = newUse()
				}
				_, _ = fmt.Fprintf(w, "%.1f\t%.0f\t", float64(u.objects-u.ownObjects[groupHarness]-u.ownObjects[groupStore])/n, float64(u.without(groupHarness, groupStore))/n)
			}
			if u := m.allocs[opKey{engines[0], workload + "/" + op}]; u != nil {
				for _, g := range shown {
					_, _ = fmt.Fprintf(w, "%.1f\t", float64(u.ownObjects[g])/n)
				}
			}
			_, _ = fmt.Fprintln(w)
		}
	})
}

// top n names by their values.
func top(values map[string]int64, n int) []string {
	names := slices.SortedFunc(maps.Keys(values), func(a, b string) int { return cmp.Or(-cmp.Compare(values[a], values[b]), cmp.Compare(a, b)) })
	return names[:min(n, len(names))]
}

// writeOperation in detail: the functions with the most CPU time and the sites with the most allocations.
func (m *measured) writeOperation(w io.Writer, k opKey, count int) error {
	functions := func(engine, title string, n int, of func(*use) map[string]int64) error {
		u := m.cpu[opKey{engine, k.Operation}]
		if u == nil {
			return nil
		}
		_, _ = fmt.Fprintf(w, "%v on %v, %v:\n\n", k.Operation, engine, title)
		return table(w, func(w io.Writer) {
			whole := u.without(groupStore)
			for _, name := range top(of(u), n) {
				v := of(u)[name]
				_, _ = fmt.Fprintf(w, "%.2f µs\t%v %%\t  %v\n", micro(float64(v)/float64(count)), share(v, whole), name)
			}
		})
	}
	if err := functions(engines[0], "CPU time by own time", 20, func(u *use) map[string]int64 { return u.own }); err != nil {
		return err
	}
	if err := functions(engines[0], "CPU time with what was called", 60, func(u *use) map[string]int64 { return u.cumulative }); err != nil {
		return err
	}
	if err := functions(engines[1], "CPU time by own time", 8, func(u *use) map[string]int64 { return u.own }); err != nil {
		return err
	}
	u := m.allocs[opKey{engines[0], k.Operation}]
	if u == nil {
		return nil
	}
	_, _ = fmt.Fprintf(w, "%v on s4ql, allocations by site:\n\n", k.Operation)
	return table(w, func(w io.Writer) {
		n := float64(m.facts[kindAllocs].Alone[k.Operation])
		sites := map[string]int64{}
		for site := range u.own {
			sites[site] = u.ownObjects[site]
		}
		for _, site := range top(sites, 15) {
			_, _ = fmt.Fprintf(w, "%.1f objects\t%.0f B\t  %v\n", float64(sites[site])/n, float64(u.own[site])/n, site)
		}
	})
}
