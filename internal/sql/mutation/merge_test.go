package main

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"
)

// writeShard writes the directory of the results of a shard, with the fingerprint fp, into dir.
func writeShard(t *testing.T, dir, fp string, results ...result) {
	t.Helper()
	is.NotError(t, os.MkdirAll(dir, 0o755))
	is.NotError(t, os.WriteFile(filepath.Join(dir, "fingerprint"), []byte(fp+"\n"), 0o644))
	var lines []byte
	for _, r := range results {
		line, err := json.Marshal(r)
		is.NotError(t, err)
		lines = append(append(lines, line...), '\n')
	}
	is.NotError(t, os.WriteFile(filepath.Join(dir, "results.jsonl"), lines, 0o644))
}

func TestMergeShards(t *testing.T) {
	ms := []mutant{{Key: "a"}, {Key: "b"}, {Key: "c"}}

	t.Run("should merge the results of the shards into the results of the output", func(t *testing.T) {
		shards, out := t.TempDir(), t.TempDir()
		is.NotError(t, os.WriteFile(filepath.Join(out, "fingerprint"), []byte("fp\n"), 0o644))
		writeShard(t, filepath.Join(shards, "shard-1"), "fp", result{Key: "a", Status: statusKilled})
		writeShard(t, filepath.Join(shards, "shard-2"), "fp", result{Key: "b", Status: statusSurvived}, result{Key: "c", Status: statusTimeout})

		is.NotError(t, mergeShards(out, filepath.Join(shards, "*"), ms))
		results, err := readResults(filepath.Join(out, "results.jsonl"))
		is.NotError(t, err)
		is.Equal(t, 3, len(results))
		is.Equal(t, statusKilled, results["a"].Status)
		is.Equal(t, statusSurvived, results["b"].Status)
		is.Equal(t, statusTimeout, results["c"].Status)
	})

	t.Run("should merge a shard that has no results yet, whose mutants then have none", func(t *testing.T) {
		shards, out := t.TempDir(), t.TempDir()
		is.NotError(t, os.WriteFile(filepath.Join(out, "fingerprint"), []byte("fp\n"), 0o644))
		writeShard(t, filepath.Join(shards, "shard-1"), "fp", result{Key: "a", Status: statusKilled})
		is.NotError(t, os.MkdirAll(filepath.Join(shards, "shard-2"), 0o755))
		is.NotError(t, os.WriteFile(filepath.Join(shards, "shard-2", "fingerprint"), []byte("fp\n"), 0o644))

		is.NotError(t, mergeShards(out, filepath.Join(shards, "*"), ms))
		results, err := readResults(filepath.Join(out, "results.jsonl"))
		is.NotError(t, err)
		is.Equal(t, 1, len(results))
	})

	t.Run("should ignore a log alone but require fingerprints for results", func(t *testing.T) {
		shards, out := t.TempDir(), t.TempDir()
		is.NotError(t, os.WriteFile(filepath.Join(out, "fingerprint"), []byte("fp\n"), 0o644))
		writeShard(t, filepath.Join(shards, "shard-1"), "fp", result{Key: "a", Status: statusKilled})
		dir := filepath.Join(shards, "shard-2")
		is.NotError(t, os.Mkdir(dir, 0o755))
		is.NotError(t, os.WriteFile(filepath.Join(dir, "log"), []byte("build failed"), 0o644))
		path := filepath.Join(dir, "results.jsonl")
		is.NotError(t, os.WriteFile(path, nil, 0o644))
		err := mergeShards(out, filepath.Join(shards, "*"), ms)
		is.True(t, err != nil && strings.Contains(err.Error(), "no fingerprint"))
		is.NotError(t, os.Remove(path))
		is.NotError(t, mergeShards(out, filepath.Join(shards, "*"), ms))
		results, err := readResults(filepath.Join(out, "results.jsonl"))
		is.NotError(t, err)
		is.Equal(t, statusKilled, results["a"].Status)
	})

	t.Run("should leave out a last line that a shard did not finish, whose mutant then has no result", func(t *testing.T) {
		shards, out := t.TempDir(), t.TempDir()
		is.NotError(t, os.WriteFile(filepath.Join(out, "fingerprint"), []byte("fp\n"), 0o644))
		dir := filepath.Join(shards, "shard-1")
		writeShard(t, dir, "fp", result{Key: "a", Status: statusKilled})
		f, err := os.OpenFile(filepath.Join(dir, "results.jsonl"), os.O_APPEND|os.O_WRONLY, 0o644)
		is.NotError(t, err)
		_, err = f.WriteString(`{"Key":"b","Sta`)
		is.NotError(t, err)
		is.NotError(t, f.Close())

		is.NotError(t, mergeShards(out, filepath.Join(shards, "*"), ms))
		results, err := readResults(filepath.Join(out, "results.jsonl"))
		is.NotError(t, err)
		is.Equal(t, 1, len(results))
		is.Equal(t, statusKilled, results["a"].Status)
	})

	t.Run("should take shards whose budget ended before any mutant had a result, all of which are then without one", func(t *testing.T) {
		shards, out := t.TempDir(), t.TempDir()
		is.NotError(t, os.WriteFile(filepath.Join(out, "fingerprint"), []byte("fp\n"), 0o644))
		writeShard(t, filepath.Join(shards, "shard-1"), "fp")
		is.NotError(t, os.WriteFile(filepath.Join(shards, "shard-1", "report.txt"), nil, 0o644))
		is.NotError(t, mergeShards(out, filepath.Join(shards, "*"), ms))
		results, err := readResults(filepath.Join(out, "results.jsonl"))
		is.NotError(t, err)
		is.Equal(t, 0, len(results))
	})

	t.Run("should refuse an output that holds results already, which the merge would replace", func(t *testing.T) {
		shards, out := t.TempDir(), t.TempDir()
		is.NotError(t, os.WriteFile(filepath.Join(out, "fingerprint"), []byte("fp\n"), 0o644))
		is.NotError(t, os.WriteFile(filepath.Join(out, "results.jsonl"), nil, 0o644))
		writeShard(t, filepath.Join(shards, "shard-1"), "fp", result{Key: "a", Status: statusKilled})
		err := mergeShards(out, filepath.Join(shards, "*"), ms)
		is.True(t, err != nil && strings.Contains(err.Error(), "holds results already"), "error: "+errString(err))
	})

	tests := []struct {
		name   string
		shards func(t *testing.T, dir string)
		want   string
	}{
		{name: "should fail the round before writing a table when every shard stopped", want: "no shard produced a result", shards: func(t *testing.T, dir string) {
			writeShard(t, filepath.Join(dir, "shard-1"), "fp")
			writeShard(t, filepath.Join(dir, "shard-2"), "fp")
			is.NotError(t, os.WriteFile(filepath.Join(dir, "shard-1", "results.jsonl"), []byte("{"), 0o644))
		}},
		{name: "should refuse two shards with a result of the same mutant, which are not disjoint", want: "more than one shard", shards: func(t *testing.T, dir string) {
			writeShard(t, filepath.Join(dir, "shard-1"), "fp", result{Key: "a", Status: statusKilled})
			writeShard(t, filepath.Join(dir, "shard-2"), "fp", result{Key: "a", Status: statusKilled})
		}},
		{name: "should refuse a shard of other code", want: "other code", shards: func(t *testing.T, dir string) {
			writeShard(t, filepath.Join(dir, "shard-1"), "other", result{Key: "a", Status: statusKilled})
		}},
		{name: "should refuse a result of a mutant that is not in the selection", want: "not in the selection", shards: func(t *testing.T, dir string) {
			writeShard(t, filepath.Join(dir, "shard-1"), "fp", result{Key: "z", Status: statusKilled})
		}},
		{name: "should refuse a pattern that matches no shard", want: "no shard", shards: func(t *testing.T, dir string) {}},
		{name: "should refuse a shard whose results are not JSON", want: "results.jsonl", shards: func(t *testing.T, dir string) {
			writeShard(t, filepath.Join(dir, "shard-1"), "fp")
			is.NotError(t, os.WriteFile(filepath.Join(dir, "shard-1", "results.jsonl"), []byte("{\"Key\": \"a\"\n"), 0o644))
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			shards, out := t.TempDir(), t.TempDir()
			is.NotError(t, os.WriteFile(filepath.Join(out, "fingerprint"), []byte("fp\n"), 0o644))
			test.shards(t, shards)
			err := mergeShards(out, filepath.Join(shards, "*"), ms)
			is.True(t, err != nil && strings.Contains(err.Error(), test.want), "error: "+errString(err))
		})
	}
}

func errString(err error) string {
	if err == nil {
		return "none"
	}
	return err.Error()
}

func TestWriteSummary(t *testing.T) {
	ms := []mutant{
		{Pkg: "internal/engine", File: "internal/engine/a.go", Func: "f", Key: "internal/engine/a.go f operator: x < 1 => x <= 1"},
		{Pkg: "internal/engine", File: "internal/engine/a.go", Key: "internal/engine/a.go f boolean: true => false"},
		{Pkg: "internal/engine", File: "internal/engine/a.go", Key: "internal/engine/a.go g negation: !ok => ok"},
		{Pkg: "internal/sql/stmt", File: "internal/sql/stmt/b.go", Key: "stmt/b.go h constant: 2 => 3"},
		{Pkg: "internal/sql/stmt", File: "internal/sql/stmt/b.go", Key: "stmt/b.go h constant: 2 => 1"},
		{Pkg: "internal/sql/stmt", File: "internal/sql/stmt/b.go", Key: "stmt/b.go h remove statement: x++ =>"},
	}
	results := map[string]result{
		ms[0].Key: {Key: ms[0].Key, File: ms[0].File, Line: 7, Op: "operator", From: "x < 1", To: "x <= 1", Status: statusSurvived,
			Seconds: 30, Build: 12, Stages: []stageSeconds{{Layer: layerHand, Seconds: 10}, {Layer: layerSim, Seconds: 8}}},
		ms[1].Key: {Key: ms[1].Key, File: ms[1].File, Line: 9, Op: "boolean", From: "true", To: "false", Status: statusSurvived,
			Seconds: 30, Build: 12, Stages: []stageSeconds{{Layer: layerHand, Seconds: 10}, {Layer: layerSim, Seconds: 8}}},
		ms[2].Key: {Key: ms[2].Key, File: ms[2].File, Line: 12, Op: "negation", From: "!ok", To: "ok", Status: statusTimeout, Layer: layerHand, Detail: "over the time limit of 1m0s",
			Seconds: 40, Build: 12, Stages: []stageSeconds{{Layer: layerHand, Seconds: 28}}},
		ms[3].Key: {Key: ms[3].Key, File: ms[3].File, Line: 3, Op: "constant", From: "2", To: "3", Status: statusKilled, Layer: layerHand,
			Seconds: 14, Build: 12, Stages: []stageSeconds{{Layer: layerHand, Seconds: 6}}},
		ms[4].Key: {Key: ms[4].Key, File: ms[4].File, Line: 3, Op: "constant", From: "2", To: "1", Status: statusUncompiled, Seconds: 6, Build: 6},
	}
	all := map[string]bool{}
	for _, m := range ms {
		all[m.Key] = true
	}
	eq := map[string]string{ms[1].Key: "because", ms[3].Key: "it was", "stmt/b.go gone constant: 1 => 2": "gone"}

	var b bytes.Buffer
	c := writeSummary(&b, ms, all, results, eq, selection{sample: 1})
	got := b.String()

	t.Run("should first say how many were drawn and what became of them", func(t *testing.T) {
		is.True(t, strings.HasPrefix(got, "6 mutants drawn, 5 with a result: 1 not compiled, 0 not covered, 1 killed, 1 timed out, and 2 survived, 1 of which the list of equivalent mutants explains. 1 have no result.\n"), got)
	})

	t.Run("should say what was left out before the draw, if anything", func(t *testing.T) {
		is.True(t, !strings.Contains(got, "### Left out"), got)
		var b bytes.Buffer
		writeSummary(&b, ms, all, results, eq, selection{sample: 100, of: 6, skip: `bugs\.`, skipped: 7, listed: 8})
		is.True(t, strings.Contains(b.String(), "left out 7 mutants whose key matches `bugs\\.`, and 8 that the list of equivalent mutants explains"), b.String())
		is.True(t, strings.Contains(b.String(), "by the sample 100 and"), b.String())
	})

	t.Run("should count the results", func(t *testing.T) {
		is.Equal(t, 6, c.mutants)
		is.Equal(t, 1, c.pending)
		is.Equal(t, 1, c.unexplained)
		is.Equal(t, 1, c.timeouts)
		is.Equal(t, 2, c.stale)
	})

	t.Run("should give a row of the table for each package and the total", func(t *testing.T) {
		is.True(t, strings.Contains(got, "| `internal/engine` | 3 | 0 | 0 | 1 | 1 | 1 |"), got)
		is.True(t, strings.Contains(got, "| `internal/sql/stmt` | 2 | 1 | 1 | 0 | 0 | 0 |"), got)
		is.True(t, strings.Contains(got, "| total | 5 | 1 | 1 | 1 | 1 | 1 |"), got)
	})

	t.Run("should give each unexplained survivor with its place, key, operator, and code before and after", func(t *testing.T) {
		is.True(t, strings.Contains(got, "`internal/engine/a.go:7`, in `f`, operator `operator`"), got)
		is.True(t, strings.Contains(got, "internal/engine/a.go f operator: x < 1 => x <= 1\n"), got)
		is.True(t, strings.Contains(got, "- x < 1\n+ x <= 1\n"), got)
		is.True(t, !strings.Contains(got, "boolean: true => false\n"), "a listed survivor is unexplained")
	})

	t.Run("should list the mutants that timed out, to run again", func(t *testing.T) {
		is.True(t, strings.Contains(got, "`internal/engine/a.go:12` in hand-written, over the time limit of 1m0s"), got)
	})

	t.Run("should say where the time of the mutants went", func(t *testing.T) {
		is.True(t, strings.Contains(got, "### Where the time went"), got)
		is.True(t, strings.Contains(got, "| mutants that do not compile | 0.1 | 5.0% |"), got)
		is.True(t, strings.Contains(got, "| builds of the mutants that compile | 0.8 | 40.0% |"), got)
		is.True(t, strings.Contains(got, "| stages of the layer hand-written | 0.9 | 45.0% |"), got)
		is.True(t, strings.Contains(got, "| of all that, the mutants that survive every stage | 1.0 | 50.0% |"), got)
		is.Equal(t, 120.0, c.seconds)
	})

	t.Run("should estimate nothing from a sample with mutants without a result, which survive more often than the others", func(t *testing.T) {
		for _, some := range [][]mutant{ms, ms[2:]} {
			var b bytes.Buffer
			c := writeSummary(&b, some, all, results, eq, selection{sample: 0.2, seed: 3, of: 30})
			is.Equal(t, 1, c.pending)
			got := b.String()
			is.True(t, strings.Contains(got, "no estimate for the whole selection"), got)
			is.True(t, !strings.Contains(got, "extrapolate"), got)
			is.True(t, !strings.Contains(got, "confidence"), got)
		}
	})

	t.Run("should extrapolate a sample, and say what it cannot claim", func(t *testing.T) {
		ms := slices.DeleteFunc(slices.Clone(ms), func(m mutant) bool { _, ok := results[m.Key]; return !ok })
		var b bytes.Buffer
		writeSummary(&b, ms, all, results, eq, selection{sample: 0.2, seed: 3, of: 30})
		got := b.String()
		is.True(t, strings.Contains(got, "drew 5 of the 30 mutants of the selection, by the sample 0.2 and the seed 3"), got)
		is.True(t, strings.Contains(got, "Its 1 unexplained survivors among 5 mutants with a result extrapolate to about 6 in the whole selection"), got)
		is.True(t, strings.Contains(got, "cannot say which mutants outside it survive"), got)

		b.Reset()
		writeSummary(&b, ms[2:], all, results, eq, selection{sample: 0.2, seed: 3, of: 30})
		got = b.String()
		is.True(t, strings.Contains(got, "no unexplained survivor among 3 mutants with a result, so the share of unexplained survivors in the whole selection is below 100.0%"), got)
	})

	t.Run("should list the mutants without a result, and the entries of the list that match no survivor", func(t *testing.T) {
		is.True(t, strings.Contains(got, "1 mutants have no result"), got)
		is.True(t, strings.Contains(got, "stmt/b.go h constant: 2 => 3\n"), got)
		is.True(t, strings.Contains(got, "stmt/b.go gone constant: 1 => 2\n"), got)
	})
}

func TestUncovered(t *testing.T) {
	ms := []mutant{{Pkg: "p", File: "p/a.go", Line: 7, Key: "miss"}, {Pkg: "p", Key: "kill"}}
	results := map[string]result{"miss": {Key: "miss", Status: statusUncovered}, "kill": {Key: "kill", Status: statusKilled, Layer: layerHand}}
	all := map[string]bool{"miss": true, "kill": true}
	eq := map[string]string{"miss": "listed"}
	var b bytes.Buffer
	writeReport(&b, ms, all, results, eq)
	for _, want := range []string{"not covered", "p/a.go:7", "miss", "100.00%"} {
		is.True(t, strings.Contains(b.String(), want), b.String())
	}
	dir := t.TempDir()
	is.NotError(t, writeSummaryFiles(dir, ms, all, results, eq, selection{sample: 1}))
	data, err := os.ReadFile(filepath.Join(dir, "counts"))
	is.NotError(t, err)
	for _, want := range []string{"uncovered=1", "unexplained=0", "stale=0", "pending=0"} {
		is.True(t, strings.Contains(string(data), want), string(data))
	}
	data, err = os.ReadFile(filepath.Join(dir, "summary.md"))
	is.NotError(t, err)
	for _, want := range []string{"1 not covered", "p/a.go:7", "miss", "100.00%"} {
		is.True(t, strings.Contains(string(data), want), string(data))
	}
}
