package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
)

// readEquivalent reads the list of equivalent mutants: a key on a line of its own, and the reason
// on the indented line after it. Lines that start with # are comments.
func readEquivalent(p string) (map[string]string, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	eq := map[string]string{}
	key := ""
	s := bufio.NewScanner(f)
	n := 0
	for s.Scan() {
		n++
		line := s.Text()
		switch {
		case strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#"):
		case strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t"):
			if key == "" {
				return nil, fmt.Errorf("%v:%v: a reason without a key", p, n)
			}
			eq[key] = strings.TrimSpace(line)
			key = ""
		default:
			if key != "" {
				return nil, fmt.Errorf("%v:%v: the key %q has no reason", p, n-1, key)
			}
			if _, ok := eq[line]; ok {
				return nil, fmt.Errorf("%v:%v: the key %q is listed twice", p, n, line)
			}
			key = line
		}
	}
	if key != "" {
		return nil, fmt.Errorf("%v: the key %q has no reason", p, key)
	}
	return eq, s.Err()
}

// counts of the results of a group of mutants.
type counts struct {
	generated, uncompiled, killed, timeout, equivalent, unexplained int
	byLayer                                                         map[string]int
}

func (c *counts) add(res result, equivalent bool) {
	if c.byLayer == nil {
		c.byLayer = map[string]int{}
	}
	c.generated++
	switch res.Status {
	case statusUncompiled:
		c.uncompiled++
	case statusKilled:
		c.killed++
		c.byLayer[res.Layer]++
	case statusTimeout:
		c.timeout++
	case statusSurvived:
		if equivalent {
			c.equivalent++
		} else {
			c.unexplained++
		}
	}
}

// score is the share of the mutants that compile that the tests kill or that time out, and the same
// share without the equivalent mutants.
func (c counts) score() (all, nonEquivalent float64) {
	n := c.generated - c.uncompiled
	if n == 0 {
		return 0, 0
	}
	k := float64(c.killed + c.timeout)
	all = 100 * k / float64(n)
	if n-c.equivalent > 0 {
		nonEquivalent = 100 * k / float64(n-c.equivalent)
	}
	return all, nonEquivalent
}

// reportTally holds the results of a set of mutants grouped for [writeReport] and [writeSummary].
type reportTally struct {
	byPkg, byFile         map[string]*counts
	total                 counts
	pending               int
	unexplained, timeouts []mutant
	stale                 []string
}

// tally groups the results of mutants by package and by file, and collects those without a result,
// the unexplained survivors, the mutants that timed out, and the stale entries of eq.
func tally(mutants []mutant, all map[string]bool, results map[string]result, eq map[string]string) reportTally {
	t := reportTally{
		byPkg:  map[string]*counts{},
		byFile: map[string]*counts{},
	}
	for _, m := range mutants {
		res, ok := results[m.Key]
		if !ok {
			t.pending++
			continue
		}
		_, isEq := eq[m.Key]
		isEq = isEq && res.Status == statusSurvived
		for _, c := range []*counts{get(t.byPkg, m.Pkg), get(t.byFile, m.File), &t.total} {
			c.add(res, isEq)
		}
		switch {
		case res.Status == statusSurvived && !isEq:
			t.unexplained = append(t.unexplained, m)
		case res.Status == statusTimeout:
			t.timeouts = append(t.timeouts, m)
		}
	}
	t.stale = staleEntries(mutants, all, results, eq)
	return t
}

// writeReport of the results of the mutants to w: the counts per package and per file, the
// survivors that the list of equivalent mutants does not explain, and the entries of that list that
// match no surviving mutant: an entry whose mutant was run and was not a survivor, or whose key is
// not in all, the keys of every mutant that the generator makes.
func writeReport(w io.Writer, mutants []mutant, all map[string]bool, results map[string]result, eq map[string]string) {
	t := tally(mutants, all, results, eq)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	header := "\tgenerated\tnot compiled\tkilled"
	for _, l := range layers {
		header += "\t" + l
	}
	header += "\ttimed out\tsurvived\tequivalent\tunexplained\tscore\tscore w/o equivalent\t"
	_, _ = fmt.Fprintln(tw, header)
	row := func(name string, c counts) {
		line := fmt.Sprintf("%v\t%v\t%v\t%v", name, c.generated, c.uncompiled, c.killed)
		for _, l := range layers {
			line += fmt.Sprintf("\t%v", c.byLayer[l])
		}
		allScore, ne := c.score()
		line += fmt.Sprintf("\t%v\t%v\t%v\t%v\t%.2f%%\t%.2f%%\t", c.timeout, c.equivalent+c.unexplained, c.equivalent, c.unexplained, allScore, ne)
		_, _ = fmt.Fprintln(tw, line)
	}
	for _, p := range sortedKeys(t.byPkg) {
		row(p, *t.byPkg[p])
		for _, f := range sortedKeys(t.byFile) {
			if path.Dir(f) == p {
				row("  "+path.Base(f), *t.byFile[f])
			}
		}
	}
	row("total", t.total)
	_ = tw.Flush()
	if t.pending > 0 {
		_, _ = fmt.Fprintf(w, "\n%v mutants have no result yet.\n", t.pending)
	}
	_, _ = fmt.Fprintf(w, "\n%v survivors are not in the list of equivalent mutants:\n", len(t.unexplained))
	for _, m := range t.unexplained {
		r := results[m.Key]
		_, _ = fmt.Fprintf(w, "\n%v:%v\n%v\n", r.File, r.Line, r.Key)
	}
	if len(t.stale) > 0 {
		_, _ = fmt.Fprintf(w, "\n%v entries of the list of equivalent mutants match no surviving mutant:\n", len(t.stale))
		for _, k := range t.stale {
			_, _ = fmt.Fprintf(w, "%v\n", k)
		}
	}
}

// staleEntries of the list of equivalent mutants eq, sorted: those whose mutant is among mutants,
// has a result, and did not survive, and those whose key is not in all.
func staleEntries(mutants []mutant, all map[string]bool, results map[string]result, eq map[string]string) []string {
	selected := map[string]bool{}
	for _, m := range mutants {
		selected[m.Key] = true
	}
	var stale []string
	for k := range eq {
		res, ok := results[k]
		if !all[k] || selected[k] && ok && res.Status != statusSurvived {
			stale = append(stale, k)
		}
	}
	slices.Sort(stale)
	return stale
}

// get the counts of the key k of m, made if needed.
func get(m map[string]*counts, k string) *counts {
	if m[k] == nil {
		m[k] = &counts{}
	}
	return m[k]
}

func sortedKeys[V any](m map[string]V) []string {
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// writePlan estimates two scenarios at baseline speed. The first assumes that
// only listed equivalents reach every stage. Both charge planning once per shard.
func (r *runner) writePlan(w io.Writer, ms []mutant, eq map[string]string, jobs, shards int, planned time.Duration) {
	_, _ = fmt.Fprintf(w, "%v mutants (shards=%v, workers per shard=%v)\n", len(ms), shards, jobs)
	count := map[string]int{}
	for _, m := range ms {
		count[m.Pkg]++
	}
	times := map[string]time.Duration{}
	for _, pkg := range pkgsOf(ms) {
		_, _ = fmt.Fprintf(w, "%v (%v mutants)\n", pkg, count[pkg])
		for _, s := range r.stages[pkg] {
			_, _ = fmt.Fprintf(w, "  %v, tests=%v, baseline %v, limit %v\n", s.name(), len(s.tests), s.baseline.Round(time.Millisecond), s.timeout.Round(time.Millisecond))
			times[pkg] += s.baseline
		}
	}
	// Deal the sorted mutants once, in the same order as shardOf.
	order := shardOf(ms, eq, 1, 1)
	estimate := func(full bool) float64 {
		var minutes float64
		for i := range min(shards, len(order)) {
			workers := make([]time.Duration, min(jobs, len(order)))
			for j := i; j < len(order); j += shards {
				m := order[j]
				d := times[m.Pkg]
				if _, listed := eq[m.Key]; !full && !listed {
					d = r.stages[m.Pkg][0].baseline
				}
				workers[slices.Index(workers, slices.Min(workers))] += d
			}
			minutes += (planned + slices.Max(workers)).Minutes()
		}
		return minutes
	}
	_, _ = fmt.Fprintf(w, "Assuming each shard plans the whole selection (%v). Estimates at baseline speed exclude mutant builds and job setup.\n", planned.Round(time.Millisecond))
	_, _ = fmt.Fprintf(w, "First stage only except listed equivalents: %.1f runner-minutes\nAll stages for every mutant: %.1f runner-minutes\n", estimate(false), estimate(true))
}
