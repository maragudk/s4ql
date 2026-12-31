package main

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// mergeShards merges the results of the shards in the directories that the pattern matches into the
// results of out, which has none yet and whose fingerprint must be that of every shard. Each result
// must be of a mutant of the selection mutants, and of one shard only. A shard without results
// counts: its mutants are left without a result, which the report shows, and so does the mutant of
// a last line that a shard did not finish, when it was stopped while it wrote.
func mergeShards(out, pattern string, mutants []mutant) error {
	if _, err := os.Stat(filepath.Join(out, "results.jsonl")); err == nil {
		return fmt.Errorf("%v holds results already; merge into a directory without them", out)
	}
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return err
	}
	var dirs []string
	for _, d := range matches {
		if fi, err := os.Stat(d); err == nil && fi.IsDir() {
			dirs = append(dirs, d)
		}
	}
	if len(dirs) == 0 {
		return fmt.Errorf("no shard matches %v", pattern)
	}
	fp, err := os.ReadFile(filepath.Join(out, "fingerprint"))
	if err != nil {
		return err
	}
	selected := map[string]bool{}
	for _, m := range mutants {
		selected[m.Key] = true
	}
	merged := map[string]result{}
	from := map[string]string{}
	// ended is whether a shard came to its end, where it writes its report, and did not fail.
	ended := false
	for _, d := range dirs {
		shardFP, err := os.ReadFile(filepath.Join(d, "fingerprint"))
		// A shard that failed before it started can upload just its log.
		if errors.Is(err, os.ErrNotExist) {
			if files, e := os.ReadDir(d); e == nil && len(files) == 1 && files[0].Name() == "log" {
				continue
			}
		}
		if err != nil {
			return fmt.Errorf("the shard in %v has no fingerprint: %w", d, err)
		}
		if !bytes.Equal(bytes.TrimSpace(shardFP), bytes.TrimSpace(fp)) {
			return fmt.Errorf("the shard in %v ran on other code or another SQLite or Go", d)
		}
		if _, err := os.Stat(filepath.Join(d, "report.txt")); err == nil {
			ended = true
		}
		results, err := readShardResults(filepath.Join(d, "results.jsonl"))
		if err != nil {
			return err
		}
		for k, res := range results {
			if !selected[k] {
				return fmt.Errorf("the shard in %v has a result of a mutant that is not in the selection, so it ran another one: %v", d, k)
			}
			if other, ok := from[k]; ok {
				return fmt.Errorf("the mutant %v has a result in more than one shard: %v and %v", k, other, d)
			}
			from[k] = d
			merged[k] = res
		}
	}
	if len(mutants) > 0 && len(merged) == 0 && !ended {
		return fmt.Errorf("mutation round failed: no shard produced a result for the %v selected mutants", len(mutants))
	}
	var b bytes.Buffer
	for _, k := range slices.Sorted(maps.Keys(merged)) {
		line, err := json.Marshal(merged[k])
		if err != nil {
			return err
		}
		b.Write(append(line, '\n'))
	}
	return os.WriteFile(filepath.Join(out, "results.jsonl"), b.Bytes(), 0o644)
}

// readShardResults reads the results of a shard at path, as [readResults] does, without its last
// line if that does not end in a newline: a shard that was stopped while it wrote a result.
func readShardResults(path string) (map[string]result, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]result{}, nil
	}
	if err != nil {
		return nil, err
	}
	whole := data[:bytes.LastIndexByte(data, '\n')+1]
	if len(whole) < len(data) {
		fmt.Fprintf(os.Stderr, "%v: the last line is not finished, so its mutant has no result\n", path)
	}
	return parseResults(path, whole)
}

// summaryCounts of a report: the mutants of the selection, those without a result, the survivors
// that the list of equivalent mutants does not explain, the mutants that timed out, and the entries
// of the list that match no surviving mutant.
type summaryCounts struct {
	mutants, pending, unexplained, uncovered, timeouts, stale int
	// seconds that the mutants took, summed over the workers.
	seconds float64
}

// writeSummaryFiles writes the summary of the results in Markdown into out/summary.md, and its
// counts into out/counts, one name=value a line, as GitHub Actions reads the outputs of a step.
func writeSummaryFiles(out string, mutants []mutant, all map[string]bool, results map[string]result, eq map[string]string, sel selection) error {
	var b bytes.Buffer
	c := writeSummary(&b, mutants, all, results, eq, sel)
	if err := os.WriteFile(filepath.Join(out, "summary.md"), b.Bytes(), 0o644); err != nil {
		return err
	}
	text := fmt.Sprintf("mutants=%v\npending=%v\nunexplained=%v\nuncovered=%v\ntimeouts=%v\nstale=%v\nseconds=%.0f\n", c.mutants, c.pending, c.unexplained, c.uncovered, c.timeouts, c.stale, c.seconds)
	return os.WriteFile(filepath.Join(out, "counts"), []byte(text), 0o644)
}

// writeSummary of the results of the mutants to w in Markdown, for the summary of a run of GitHub
// Actions and its issue: the counts per package, and what a builder acts on, with what it needs for
// each: the unexplained survivors, the mutants that timed out, which count as killed and may run
// again with a longer limit, the mutants without a result, and the stale entries of the list; then,
// for a sample, what it says about the whole selection, and where the time of the mutants went.
func writeSummary(w io.Writer, mutants []mutant, all map[string]bool, results map[string]result, eq map[string]string, sel selection) summaryCounts {
	t := tally(mutants, all, results, eq)
	c := summaryCounts{
		mutants:     len(mutants),
		pending:     t.pending,
		unexplained: len(t.unexplained),
		uncovered:   len(t.uncovered),
		timeouts:    len(t.timeouts),
		stale:       len(t.stale),
	}

	p := func(format string, args ...any) {
		_, _ = fmt.Fprintf(w, format, args...)
	}
	n := t.total
	p("%v mutants drawn, %v with a result: %v not compiled, %v not covered, %v killed, %v timed out, and %v survived, %v of which the list of equivalent mutants explains. %v have no result.\n\n",
		c.mutants, n.generated, n.uncompiled, n.uncovered, n.killed, n.timeout, n.equivalent+n.unexplained, n.equivalent, c.pending)
	p("| Package | Generated | Not compiled | Killed | Timed out | Equivalent | Unexplained | Not covered | Score w/o equivalent |\n")
	p("| --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	row := func(name string, g counts) {
		_, ne := g.score()
		p("| %v | %v | %v | %v | %v | %v | %v | %v | %.2f%% |\n", name, g.generated, g.uncompiled, g.killed, g.timeout, g.equivalent, g.unexplained, g.uncovered, ne)
	}
	for _, pkg := range sortedKeys(t.byPkg) {
		row("`"+pkg+"`", *t.byPkg[pkg])
	}
	row("total", t.total)
	var killedBy []string
	for _, l := range layers {
		if n := t.total.byLayer[l]; n > 0 {
			killedBy = append(killedBy, fmt.Sprintf("%v %v", l, n))
		}
	}
	if len(killedBy) > 0 {
		p("\nThe layers that killed them first: %v.\n", strings.Join(killedBy, ", "))
	}
	if c.pending > 0 {
		p("\n%v mutants have no result: the shard's budget of time ended, or the shard failed, before they had one. A mutant that survives takes the longest, so the ones without a result hold more survivors than their share.\n", c.pending)
	}

	p("\n### %v unexplained survivors\n", len(t.unexplained))
	if len(t.unexplained) > 0 {
		p("\nKill each with a test, remove the code that nothing needs, or list it in `internal/sql/mutation/equivalent.txt` with the reason. The first line of each block is its key.\n")
	}
	for _, m := range t.unexplained {
		res := results[m.Key]
		p("\n`%v:%v`, in `%v`, operator `%v`:\n\n```text\n%v\n```\n\n```diff\n- %v\n+ %v\n```\n", res.File, res.Line, m.Func, res.Op, m.Key, res.From, res.To)
	}

	if len(t.uncovered) > 0 {
		p("\n### %v not covered\n\nNo test reached these lines during planning.\n\n```text\n", len(t.uncovered))
		for _, m := range t.uncovered {
			p("%v:%v\t%v\n", m.File, m.Line, m.Key)
		}
		p("```\n")
	}
	if len(t.timeouts) > 0 {
		p("\n### %v timed out\n\nThey count as killed. Each may run again alone with a longer limit, with `-run` and its `file:line`.\n\n", len(t.timeouts))
		for _, m := range t.timeouts {
			res := results[m.Key]
			p("- `%v:%v` in %v, %v\n", res.File, res.Line, res.Layer, res.Detail)
		}
		p("\n```text\n")
		for _, m := range t.timeouts {
			p("%v\n", m.Key)
		}
		p("```\n")
	}

	if len(t.stale) > 0 {
		p("\n### %v entries of the list of equivalent mutants match no surviving mutant\n\nIts mutant was killed, or the generator makes no mutant with that key. Remove the entry, or correct its key.\n\n```text\n", len(t.stale))
		for _, k := range t.stale {
			p("%v\n", k)
		}
		p("```\n")
	}

	if sel.skipped+sel.listed > 0 {
		p("\n### Left out\n\nBefore the draw, the run left out %v mutants whose key matches `%v`, and %v that the list of equivalent mutants explains.\n", sel.skipped, sel.skip, sel.listed)
	}

	if sel.sample != 1 {
		p("\n### The sample\n\nThe run drew %v of the %v mutants of the selection, by the sample %v and the seed %v. ", len(mutants), sel.of, sel.sample, sel.seed)
		if run := len(mutants) - c.pending; c.pending > 0 {
			p("Mutants without a result survive more often than the others, so the ones with a result give no estimate for the whole selection. ")
		} else if run > 0 {
			if c.unexplained > 0 {
				p("Its %v unexplained survivors among %v mutants with a result extrapolate to about %.0f in the whole selection. ", c.unexplained, run, float64(c.unexplained)*float64(sel.of)/float64(run))
			} else {
				p("It found no unexplained survivor among %v mutants with a result, so the share of unexplained survivors in the whole selection is below %.1f%%, at 95%% confidence (the rule of three: 3 in %v). ", run, 300/float64(run), run)
			}
		}
		p("A sample cannot say which mutants outside it survive, nor that a declaration without a mutant in it has no survivors; run the whole selection of the declarations where it finds some.\n")
	}

	c.seconds = writeCost(p, mutants, results)
	return c
}

// writeCost of the mutants with a result through p: where their seconds went, summed over the
// workers, which is the compute that they used, without the planning. It gives the total.
func writeCost(p func(format string, args ...any), mutants []mutant, results map[string]result) float64 {
	var total, uncompiled, build, survived float64
	byLayer := map[string]float64{}
	for _, m := range mutants {
		res, ok := results[m.Key]
		if !ok {
			continue
		}
		total += res.Seconds
		switch res.Status {
		case statusUncompiled:
			uncompiled += res.Seconds
			continue
		case statusSurvived:
			survived += res.Seconds
		}
		build += res.Build
		for _, s := range res.Stages {
			byLayer[s.Layer] += s.Seconds
		}
	}
	if total == 0 {
		return 0
	}
	p("\n### Where the time went\n\nThe mutants took %.0f minutes of their workers in all, without the planning.\n\n| Spent on | Minutes | Share |\n| --- | --- | --- |\n", total/60)
	row := func(name string, s float64) {
		p("| %v | %.1f | %.1f%% |\n", name, s/60, 100*s/total)
	}
	row("mutants that do not compile", uncompiled)
	row("builds of the mutants that compile", build)
	for _, l := range layers {
		if s, ok := byLayer[l]; ok {
			row("stages of the layer "+l, s)
		}
	}
	row("of all that, the mutants that survive every stage", survived)
	return total
}
