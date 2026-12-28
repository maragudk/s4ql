package bench

import (
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"text/tabwriter"
)

// WriteDiff writes how the result b differs from the result a, of an older commit. It refuses two
// results that did not run the same operations on machines of the same kind.
//
// The times are compared by the ratio to SQLite, so that a machine that was slower in one of the two runs
// does not count as a change of s4ql, with the means of the repetitions as the samples: the change is
// that of the median, and is shown only if the Mann-Whitney U test finds the samples different with
// a p-value of at most 0.01. The change of SQLite's own time stands beside it, which says how much the
// machine differed between the runs. The counts do not depend on time, so any difference is one.
func WriteDiff(w io.Writer, a, b Result) error {
	if err := comparable(a, b); err != nil {
		return err
	}
	var out strings.Builder
	for _, r := range []Result{a, b} {
		if warning := r.LoadWarning(); warning != "" {
			fmt.Fprintf(&out, "%v: %v\n", shortCommit(r.Commit), warning)
		}
	}
	for _, d := range []struct{ name, a, b string }{{"Go", a.Go, b.Go}, {"SQLite", a.SQLite, b.SQLite}, {"the system", a.Machine.System, b.Machine.System}} {
		if d.a != d.b {
			fmt.Fprintf(&out, "WARNING: %v changed from %v to %v.\n", d.name, d.a, d.b)
		}
	}
	const significant = 0.01
	if 2*uAtMost(min(a.Repetitions, 10), min(b.Repetitions, 10), 0) > significant {
		out.WriteString("WARNING: with so few repetitions, no difference can be found: run at least five for each result.\n")
	}
	fmt.Fprintf(&out, "%v (%v repetitions) to %v (%v repetitions), scale %v\n\n", shortCommit(a.Commit), a.Repetitions, shortCommit(b.Commit), b.Repetitions, a.Scale)

	t := tabwriter.NewWriter(&out, 0, 0, 2, ' ', tabwriter.AlignRight)
	_, _ = fmt.Fprintln(t, "operation\tx SQLite before\tafter\tchange\tp\ts4ql before\tafter\tSQLite's change\tstore's change\t")
	changeOf := func(x, y *Times) string {
		if x == nil || y == nil {
			return ""
		}
		return percent(median(x.Mean), median(y.Mean))
	}
	line := func(name string, x, y OperationResult) {
		p, change := uTest(x.Ratio, y.Ratio), "~"
		if p <= significant {
			change = percent(median(x.Ratio), median(y.Ratio))
		}
		_, _ = fmt.Fprintf(t, "%v\t%.2f\t%.2f\t%v\t%.3f\t%v\t%v\t%v\t%v\t\n", name, median(x.Ratio), median(y.Ratio), change, p,
			micros(new(median(x.S4QL.Mean))), micros(new(median(y.S4QL.Mean))), changeOf(x.SQLite, y.SQLite), changeOf(x.Store, y.Store))
	}
	for i, x := range a.Workloads {
		y := b.Workloads[i]
		others := append(slices.Clone(y.Results), y.Total)
		for j, p := range append(slices.Clone(x.Results), x.Total) {
			if q := others[j]; len(p.Ratio) > 0 && len(q.Ratio) > 0 {
				line(x.Name+"/"+p.Name, p, q)
			}
		}
	}
	if err := t.Flush(); err != nil {
		return err
	}
	out.WriteString("\n" + countDiff(a, b))
	_, err := io.WriteString(w, out.String())
	return err
}

// comparable fails if the two results did not run the same operations on machines of the same kind.
func comparable(a, b Result) error {
	var errs []error
	differ := func(what string, x, y any) {
		if !reflect.DeepEqual(x, y) {
			errs = append(errs, fmt.Errorf("the results cannot be compared: %v is %v in one and %v in the other", what, x, y))
		}
	}
	differ("the CPU", a.Machine.CPU, b.Machine.CPU)
	differ("the number of cores", a.Machine.Cores, b.Machine.Cores)
	differ("the architecture", a.Machine.Arch, b.Machine.Arch)
	differ("the scale", a.Scale, b.Scale)
	differ("the seed", a.Seed, b.Seed)
	if x, y := work(a), work(b); !slices.Equal(x, y) {
		i := 0
		for i < min(len(x), len(y)) && x[i] == y[i] {
			i++
		}
		x, y = append(x, "nothing"), append(y, "nothing")
		differ("the work", x[i], y[i])
	}
	return errors.Join(errs...)
}

// work that the run did: each workload with its rows, its operations with their counts, and its digest.
func work(r Result) []string {
	var all []string
	for _, w := range r.Workloads {
		all = append(all, fmt.Sprintf("%v: %v rows", w.Name, w.Rows))
		for _, o := range w.Results {
			all = append(all, fmt.Sprintf("%v/%v: %v", w.Name, o.Name, o.Count))
		}
		all = append(all, fmt.Sprintf("%v: statements, arguments, and answers %v", w.Name, w.Work))
	}
	return all
}

// countDiff lists the counts that differ, by the names that they have in the file. Bytes that differ by
// no more than one for each commit do not count, which the times of the commits make: see [Counts].
func countDiff(a, b Result) string {
	var out strings.Builder
	for i, w := range a.Workloads {
		for j, o := range w.Results {
			x, y := reflect.ValueOf(o.Counts), reflect.ValueOf(b.Workloads[i].Results[j].Counts)
			for k := range x.NumField() {
				name := x.Type().Field(k).Tag.Get("json")
				p, q := x.Field(k).Int(), y.Field(k).Int()
				if p == q || (name == "commit_bytes" || name == "store_bytes") && max(p-q, q-p) <= o.Counts.Commits {
					continue
				}
				if (name == "prepared" || name == "c_calls") && (o.Counts.CCalls == 0 || b.Workloads[i].Results[j].Counts.CCalls == 0) {
					// A result from before 2026-12-28 has neither.
					continue
				}
				fmt.Fprintf(&out, "%v/%v: %v went from %v to %v (%v)\n", w.Name, o.Name, name, p, q, percent(float64(p), float64(q)))
			}
		}
	}
	if out.Len() == 0 {
		return "No count changed.\n"
	}
	return out.String()
}

// percent by which b differs from a.
func percent(a, b float64) string {
	if a == 0 {
		return "from none"
	}
	return fmt.Sprintf("%+.1f%%", (b-a)/a*100)
}
