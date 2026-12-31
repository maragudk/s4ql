package main

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"maragu.dev/is"
)

func TestReadEquivalent(t *testing.T) {
	t.Run("should read keys and reasons, ignoring comments and blank lines", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "eq.txt")
		content := "# header\n\n  \ninternal/engine/a.go f operator: a < b => a <= b\n\t  bounds match  \n"
		is.NotError(t, os.WriteFile(path, []byte(content), 0o644))

		eq, err := readEquivalent(path)
		is.NotError(t, err)
		is.Equal(t, 1, len(eq))
		is.Equal(t, "bounds match", eq["internal/engine/a.go f operator: a < b => a <= b"])
	})

	tests := []struct {
		name    string
		content string
		want    string
	}{
		{name: "should refuse a reason without a key", content: "\treason\n", want: "a reason without a key"},
		{name: "should refuse a key followed by another key", content: "k1\nk2\n\treason\n", want: `the key "k1" has no reason`},
		{name: "should refuse a key at the end without a reason", content: "k1\n", want: `the key "k1" has no reason`},
		{name: "should refuse a duplicate key", content: "k1\n\treason 1\nk1\n\treason 2\n", want: `the key "k1" is listed twice`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "eq.txt")
			is.NotError(t, os.WriteFile(path, []byte(test.content), 0o644))
			_, err := readEquivalent(path)
			is.True(t, err != nil && strings.Contains(err.Error(), test.want), errString(err))
		})
	}
}

func TestCounts_score(t *testing.T) {
	tests := []struct {
		name              string
		c                 counts
		wantAll, wantNoEq float64
	}{
		{name: "should return zero when no mutants exist", c: counts{}, wantAll: 0, wantNoEq: 0},
		{name: "should return zero when no mutant compiles", c: counts{generated: 3, uncompiled: 3}, wantAll: 0, wantNoEq: 0},
		{name: "should give the same score when no survivor is equivalent",
			c: counts{generated: 5, uncompiled: 1, killed: 2, timeout: 1, unexplained: 1}, wantAll: 75, wantNoEq: 75},
		{name: "should exclude equivalent mutants from the second score",
			c: counts{generated: 6, uncompiled: 1, killed: 2, timeout: 1, equivalent: 1, unexplained: 1}, wantAll: 60, wantNoEq: 75},
		{name: "should return zero for the second score when every compiled mutant is equivalent",
			c: counts{generated: 3, uncompiled: 1, equivalent: 2}, wantAll: 0, wantNoEq: 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			gotAll, gotNoEq := test.c.score()
			is.True(t, math.Abs(gotAll-test.wantAll) < 1e-9, fmt.Sprintf("all = %v, want %v", gotAll, test.wantAll))
			is.True(t, math.Abs(gotNoEq-test.wantNoEq) < 1e-9, fmt.Sprintf("noEq = %v, want %v", gotNoEq, test.wantNoEq))
		})
	}
}

func TestWriteReport(t *testing.T) {
	ms := []mutant{
		{Pkg: "internal/engine", File: "internal/engine/a.go", Key: "internal/engine/a.go f operator: x < 1 => x <= 1"},
		{Pkg: "internal/engine", File: "internal/engine/a.go", Key: "internal/engine/a.go f operator: x > 1 => x >= 1"},
		{Pkg: "internal/engine", File: "internal/engine/a.go", Key: "internal/engine/a.go f increment: i++ => i--"},
		{Pkg: "internal/engine", File: "internal/engine/a.go", Key: "internal/engine/a.go f boolean: true => false"},
		{Pkg: "internal/engine", File: "internal/engine/a.go", Key: "internal/engine/a.go g constant: 2 => 3"},
		{Pkg: "internal/engine", File: "internal/engine/a.go", Key: "internal/engine/a.go g constant: 2 => 1"},
		{Pkg: "internal/engine", File: "internal/engine/a.go", Key: "internal/engine/a.go h remove statement: f() =>"},
		{Pkg: "internal/engine", File: "internal/engine/b.go", Key: "internal/engine/b.go k operator: a == b => a != b"},
		{Pkg: "internal/engine", File: "internal/engine/b.go", Key: "internal/engine/b.go k constant: 0 => 1"},
		{Pkg: "internal/sql/stmt", File: "internal/sql/stmt/c.go", Key: "stmt/c.go m boolean: false => true"},
		{Pkg: "internal/sql/stmt", File: "internal/sql/stmt/c.go", Key: "stmt/c.go m constant: 4 => 5"},
	}
	results := map[string]result{
		ms[0].Key:  {Key: ms[0].Key, File: ms[0].File, Line: 10, Status: statusKilled, Layer: layerHand},
		ms[1].Key:  {Key: ms[1].Key, File: ms[1].File, Line: 12, Status: statusKilled, Layer: layerSim},
		ms[2].Key:  {Key: ms[2].Key, File: ms[2].File, Line: 14, Status: statusTimeout, Layer: layerHand},
		ms[3].Key:  {Key: ms[3].Key, File: ms[3].File, Line: 15, Status: statusSurvived},
		ms[4].Key:  {Key: ms[4].Key, File: ms[4].File, Line: 17, Status: statusSurvived},
		ms[5].Key:  {Key: ms[5].Key, File: ms[5].File, Line: 19, Status: statusUncompiled},
		ms[7].Key:  {Key: ms[7].Key, File: ms[7].File, Line: 5, Status: statusKilled, Layer: layerGenerator},
		ms[8].Key:  {Key: ms[8].Key, File: ms[8].File, Line: 6, Status: statusUncompiled},
		ms[9].Key:  {Key: ms[9].Key, File: ms[9].File, Line: 42, Status: statusSurvived},
		ms[10].Key: {Key: ms[10].Key, File: ms[10].File, Line: 44, Status: statusUncompiled},
	}
	unselectedKey := "stmt/d.go n operator: 1 == 1 => 1 != 1"
	all := map[string]bool{unselectedKey: true}
	for _, m := range ms {
		all[m.Key] = true
	}
	goneKey := "internal/engine/gone.go f constant: 1 => 2"
	eq := map[string]string{
		ms[3].Key:     "equivalent survivor",
		ms[0].Key:     "killed so stale",
		ms[6].Key:     "pending so not stale",
		unselectedKey: "outside selection so not stale",
		goneKey:       "not in all so stale",
	}

	var b bytes.Buffer
	writeReport(&b, ms, all, results, eq)
	got := b.String()

	t.Run("should write package, indented file, and total rows with layer counts and scores", func(t *testing.T) {
		table, _, _ := strings.Cut(got, "\n\n")
		lines := strings.Split(table, "\n")
		is.Equal(t, 7, len(lines), table)

		header := lines[0]
		for _, col := range append([]string{"generated", "not compiled", "not covered", "killed"},
			append(slices.Clone(layers), "timed out", "survived", "equivalent", "unexplained", "score", "score w/o equivalent")...) {
			is.True(t, strings.Contains(header, col), header)
		}

		wantRow := func(name string, gen, uncomp, killed int, byLayer map[string]int, timeout, survived, eqCount, unexpl int, score, scoreNoEq string) []string {
			row := []string{name, fmt.Sprint(gen), fmt.Sprint(uncomp), "0", fmt.Sprint(killed)}
			for _, l := range layers {
				row = append(row, fmt.Sprint(byLayer[l]))
			}
			return append(row, fmt.Sprint(timeout), fmt.Sprint(survived), fmt.Sprint(eqCount), fmt.Sprint(unexpl), score, scoreNoEq)
		}

		expected := [][]string{
			wantRow("internal/engine", 8, 2, 3, map[string]int{layerHand: 1, layerGenerator: 1, layerSim: 1}, 1, 2, 1, 1, "66.67%", "80.00%"),
			wantRow("a.go", 6, 1, 2, map[string]int{layerHand: 1, layerSim: 1}, 1, 2, 1, 1, "60.00%", "75.00%"),
			wantRow("b.go", 2, 1, 1, map[string]int{layerGenerator: 1}, 0, 0, 0, 0, "100.00%", "100.00%"),
			wantRow("internal/sql/stmt", 2, 1, 0, nil, 0, 1, 0, 1, "0.00%", "0.00%"),
			wantRow("c.go", 2, 1, 0, nil, 0, 1, 0, 1, "0.00%", "0.00%"),
			wantRow("total", 10, 3, 3, map[string]int{layerHand: 1, layerGenerator: 1, layerSim: 1}, 1, 3, 1, 2, "57.14%", "66.67%"),
		}
		for i, want := range expected {
			is.EqualSlice(t, want, strings.Fields(lines[i+1]))
		}
		for _, base := range []string{"a.go", "b.go", "c.go"} {
			is.True(t, strings.Contains(got, "  "+base+" "), "missing indented file row for "+base)
		}
	})

	t.Run("should report pending mutants, unexplained survivors, and sorted stale entries", func(t *testing.T) {
		_, rest, ok := strings.Cut(got, "\n\n")
		is.True(t, ok, got)
		wantTail := fmt.Sprintf("1 mutants have no result yet.\n\n"+
			"2 survivors are not in the list of equivalent mutants:\n\n"+
			"%s:%d\n%s\n\n"+
			"%s:%d\n%s\n\n"+
			"2 entries of the list of equivalent mutants match no surviving mutant:\n"+
			"%s\n%s\n",
			ms[4].File, 17, ms[4].Key,
			ms[9].File, 42, ms[9].Key,
			ms[0].Key, goneKey)
		is.Equal(t, wantTail, rest)
	})

	t.Run("should not take a listed mutant that timed out for a stale entry", func(t *testing.T) {
		m := mutant{Key: "k"}
		is.Equal(t, 0, len(staleEntries([]mutant{m}, map[string]bool{"k": true}, map[string]result{"k": {Status: statusTimeout}}, map[string]string{"k": "equivalent"})))
	})

	t.Run("should omit pending and stale sections when none apply, and match root files", func(t *testing.T) {
		rootMs := []mutant{
			{Pkg: ".", File: "driver.go", Key: "driver.go Open operator: a == b => a != b"},
			{Pkg: ".", File: "driver.go", Key: "driver.go Open constant: 1 => 2"},
			{Pkg: ".", File: "driver.go", Key: "driver.go Open boolean: true => false"},
		}
		rootResults := map[string]result{
			rootMs[0].Key: {Key: rootMs[0].Key, File: "driver.go", Line: 3, Status: statusTimeout, Layer: layerHand},
			rootMs[1].Key: {Key: rootMs[1].Key, File: "driver.go", Line: 4, Status: statusUncompiled},
			rootMs[2].Key: {Key: rootMs[2].Key, File: "driver.go", Line: 5, Status: statusSurvived},
		}
		rootAll := map[string]bool{
			rootMs[0].Key: true,
			rootMs[1].Key: true,
			rootMs[2].Key: true,
		}
		rootEq := map[string]string{rootMs[2].Key: "equivalent"}

		var out bytes.Buffer
		writeReport(&out, rootMs, rootAll, rootResults, rootEq)
		s := out.String()

		is.True(t, !strings.Contains(s, "no result yet"), s)
		is.True(t, !strings.Contains(s, "match no surviving mutant"), s)
		is.True(t, strings.HasSuffix(s, "\n0 survivors are not in the list of equivalent mutants:\n"), s)

		table, _, _ := strings.Cut(s, "\n\n")
		lines := strings.Split(table, "\n")
		is.Equal(t, 4, len(lines), table)
		is.Equal(t, ".", strings.Fields(lines[1])[0])
		is.Equal(t, 12, strings.Index(lines[1], "."))
		is.True(t, strings.HasPrefix(lines[2], "    driver.go "), lines[2])
		is.Equal(t, "total", strings.Fields(lines[3])[0])
		fields := strings.Fields(lines[3])
		is.Equal(t, "50.00%", fields[len(fields)-2])
		is.Equal(t, "100.00%", fields[len(fields)-1])
	})

	t.Run("should format 0.00% when all mutants fail to compile, all compiled are equivalent, or no mutants exist", func(t *testing.T) {
		edgeMs := []mutant{
			{Pkg: "p1", File: "p1/a.go", Key: "k1"},
			{Pkg: "p2", File: "p2/b.go", Key: "k2"},
		}
		edgeResults := map[string]result{
			"k1": {Key: "k1", File: "p1/a.go", Status: statusUncompiled},
			"k2": {Key: "k2", File: "p2/b.go", Status: statusSurvived},
		}
		edgeAll := map[string]bool{"k1": true, "k2": true}
		edgeEq := map[string]string{"k2": "equivalent"}

		var out bytes.Buffer
		writeReport(&out, edgeMs, edgeAll, edgeResults, edgeEq)
		table, _, _ := strings.Cut(out.String(), "\n\n")
		for _, line := range strings.Split(table, "\n")[1:] {
			fields := strings.Fields(line)
			is.Equal(t, "0.00%", fields[len(fields)-2])
			is.Equal(t, "0.00%", fields[len(fields)-1])
		}

		out.Reset()
		writeReport(&out, nil, map[string]bool{}, map[string]result{}, map[string]string{})
		emptyTable, _, _ := strings.Cut(out.String(), "\n\n")
		emptyLines := strings.Split(emptyTable, "\n")
		is.Equal(t, 2, len(emptyLines), emptyTable)
		fields := strings.Fields(emptyLines[1])
		is.Equal(t, "total", fields[0])
		is.Equal(t, "0", fields[1])
		is.Equal(t, "0.00%", fields[len(fields)-2])
		is.Equal(t, "0.00%", fields[len(fields)-1])
	})
}

func TestWritePlan(t *testing.T) {
	var b strings.Builder
	r := runner{baselines: &baselines{Seconds: 240}, stages: map[string][]stage{
		exprPkg: {
			{layer: layerHand, pkg: exprPkg, baseline: time.Minute, rank: rankOwn},
			{layer: layerOther, pkg: enginePkg, baseline: 2 * time.Minute, rank: rankLong},
		},
	}}
	ms := []mutant{{Pkg: exprPkg, Key: "1"}, {Pkg: exprPkg, Key: "2"}, {Pkg: exprPkg, Key: "3"}, {Pkg: exprPkg, Key: "4"}}
	r.writePlan(&b, ms, nil, 2, 2, 1)
	for _, want := range []string{"4 mutants", "hand-written in internal/expr", "other packages in internal/engine", "2m0s", "Measuring took 4m0s", "equivalents: 2.0 runner-minutes", "every mutant: 6.0 runner-minutes"} {
		is.True(t, strings.Contains(b.String(), want), b.String())
	}

	b.Reset()
	r.writePlan(&b, ms, map[string]string{"4": "listed"}, 2, 1, 1)
	is.True(t, strings.Contains(b.String(), "equivalents: 3.0 runner-minutes"), b.String())
	is.True(t, strings.Contains(b.String(), "every mutant: 6.0 runner-minutes"), b.String())
}
