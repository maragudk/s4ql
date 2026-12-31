package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"maragu.dev/is"
)

// TestRunner_run runs mutants of a tiny module through the runner, from the plan of its stages to
// the verdict on each mutant.
func TestRunner_run(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod":                           "module " + module + "\n\ngo 1.24\n",
		"internal/sql/parser/p.go":         "package parser\n\nfunc Add(a, b int) int {\n\treturn a + b\n}\n",
		"internal/sql/parser/p_test.go":    "package parser\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif got := Add(1, 2); got != 3 {\n\t\tt.Errorf(\"Add(1, 2) = %v\", got)\n\t}\n}\n",
		"internal/sql/loop/loop.go":        "package loop\n\nfunc Sum(n int) int {\n\ts := 0\n\tfor i := 0; i < n; i++ {\n\t\ts += i\n\t}\n\treturn s\n}\n",
		"internal/sql/loop/loop_test.go":   "package loop\n\nimport \"testing\"\n\nfunc TestSum(t *testing.T) {\n\tif got := Sum(4); got != 6 {\n\t\tt.Errorf(\"Sum(4) = %v\", got)\n\t}\n}\n",
		"internal/sql/loud/loud.go":        "package loud\n\nimport (\n\t\"fmt\"\n\t\"strings\"\n\t\"time\"\n)\n\nfunc Hang(stop bool) {\n\tif stop {\n\t\treturn\n\t}\n\tfmt.Println(strings.Repeat(\"x\", 80<<10))\n\t<-time.After(time.Hour)\n}\n",
		"internal/sql/loud/loud_test.go":   "package loud\n\nimport \"testing\"\n\nfunc TestHang(t *testing.T) {\n\tHang(true)\n}\n",
		"internal/sql/notests/notests.go":  "package notests\n\nfunc Value() int { return 1 }\n",
		"internal/sql/other/other.go":      "package other\n\nimport \"maragu.dev/s4ql/internal/sql/parser\"\n\nfunc Three() int {\n\treturn parser.Add(1, 2)\n}\n",
		"internal/sql/other/other_test.go": "package other\n\nimport \"testing\"\n\nfunc TestThree(t *testing.T) {\n\tif Three() != 3 {\n\t\tt.Error(\"not 3\")\n\t}\n}\n",
		// The package at the root, with a test that needs a real bucket, which fails here.
		"r.go":      "package root\n\nimport \"maragu.dev/s4ql/internal/sql/parser\"\n\nfunc Four() int {\n\treturn parser.Add(2, 2)\n}\n\nfunc Five() int {\n\treturn 5\n}\n",
		"r_test.go": "package root\n\nimport \"testing\"\n\nfunc TestFour(t *testing.T) {\n\tif Four() != 4 {\n\t\tt.Error(\"not 4\")\n\t}\n}\n\nfunc TestOpen_realBucket(t *testing.T) {\n\tt.Fatal(\"no bucket\")\n}\n",
		// The driver check, in a module of its own that replaces the module with the tree.
		"internal/sqlite/crosscheck/go.mod": "module " + module + "/internal/sqlite/crosscheck\n\ngo 1.24\n\nrequire " + module + " v0.0.0\n\nreplace " + module + " => ../../..\n",
		"internal/sqlite/crosscheck/drivercheck/d_test.go": "package drivercheck\n\nimport (\n\t\"testing\"\n\n\troot \"" + module + "\"\n)\n\n" +
			"func TestGenerated(t *testing.T) {\n\tif root.Five() != 5 {\n\t\tt.Error(\"not 5\")\n\t}\n}\n\nfunc TestSeveral(t *testing.T) {\n\tif root.Four() != 4 {\n\t\tt.Error(\"not 4\")\n\t}\n}\n",
	}
	files["r.go"] += `
func Six() int { return 6 }
func never(func()) error { return nil }
func Called() bool {
	if err := never(func() {
		_ = Four()
	}); err != nil {
		return false
	}
	return true
}
`
	files["r_test.go"] = strings.Replace(files["r_test.go"], "Four() != 4", "Four() != 4 || !Called()", 1)
	for name, text := range files {
		path := filepath.Join(root, name)
		is.NotError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		is.NotError(t, os.WriteFile(path, []byte(text), 0o644))
	}

	// The time limit of a stage is never reached by a mutant that ends, however slow the machine.
	r := &runner{root: root, out: t.TempDir(), factor: 1, minTime: time.Hour, maxTime: time.Hour, baselineTime: time.Hour, memory: 4 << 30, procs: 1, quick: time.Hour}
	is.NotError(t, r.plan([]string{"internal/sql/parser", "internal/sql/loop", "internal/sql/loud", "."}, 2))

	t.Run("should keep an evaluated condition after an uncalled function literal", func(t *testing.T) {
		u := &universe{}
		ms, err := u.generate(root, ".", "r.go")
		is.NotError(t, err)
		for _, m := range ms {
			if m.From == "err != nil" && m.To == "err == nil" {
				res := r.run(t.Context(), m, t.TempDir())
				is.Equal(t, statusKilled, res.Status, res.Detail)
				return
			}
		}
		t.Fatal("no mutant of the error check")
	})

	t.Run("should skip the root binary and kill the mutant in the driver test that calls it", func(t *testing.T) {
		m := mutantOf(t, root, "r.go", "return 5", "return 6")
		m.Line = lineOf([]byte(files["r.go"]), m.edits[0].start)
		m.coverLine = m.Line
		res := r.run(t.Context(), m, t.TempDir())
		is.Equal(t, statusKilled, res.Status, res.Detail)
		is.Equal(t, 1, len(res.Stages))
		is.Equal(t, driverCheckPkg, res.Stages[0].Pkg)
	})
	t.Run("should report a function that no test reaches without building a mutant", func(t *testing.T) {
		m := mutantOf(t, root, "r.go", "return 6", "return 7")
		m.Line = lineOf([]byte(files["r.go"]), m.edits[0].start)
		m.coverLine = m.Line
		res := r.run(t.Context(), m, t.TempDir())
		is.Equal(t, statusUncovered, res.Status, res.Detail)
		is.Equal(t, 0.0, res.Build)
		is.Equal(t, 0, len(res.Stages))
	})

	t.Run("should fail to plan a package with no test stages", func(t *testing.T) {
		r2 := &runner{root: root, out: t.TempDir(), factor: 1, minTime: time.Hour, maxTime: time.Hour, baselineTime: time.Hour, memory: 4 << 30, procs: 1, quick: time.Hour}
		err := r2.plan([]string{"internal/sql/notests"}, 1)
		is.True(t, err != nil && strings.Contains(err.Error(), "no test stages"), "expected 0-stage error, got: "+fmt.Sprint(err))

		err = r2.plan([]string{"./internal/sql/parser"}, 1)
		is.True(t, err != nil && strings.Contains(err.Error(), "no test stages"), "expected 0-stage error for uncleaned path, got: "+fmt.Sprint(err))
	})

	t.Run("should plan a stage for the tests of the package and one for each package that depends on it", func(t *testing.T) {
		var got []string
		for _, s := range r.stages["internal/sql/parser"] {
			got = append(got, s.layer+" "+s.pkg+" "+strings.Join(s.tests, ","))
		}
		is.EqualSlice(t, []string{"hand-written internal/sql/parser TestAdd", "other packages internal/sql/other TestThree"}, got)
		is.Equal(t, 1, len(r.stages["internal/sql/loop"]))
	})

	t.Run("should plan stages for the tests of the package at the root, without those that need a real bucket, and of the driver check", func(t *testing.T) {
		var got []string
		for _, s := range r.stages["."] {
			got = append(got, s.layer+" "+s.pkg+" "+strings.Join(s.tests, ","))
		}
		is.EqualSlice(t, []string{"hand-written . TestFour", "generator " + driverCheckPkg + " TestGenerated",
			"other packages " + driverCheckPkg + " TestSeveral"}, got)
	})

	// A mutant that loops for good is over any time limit, so a short one tells it apart without
	// depending on the speed of the machine.
	limits := runner{factor: 20, maxTime: time.Second}
	limit, err := limits.stageLimit(100 * time.Millisecond)
	is.NotError(t, err)
	r.stages["internal/sql/loop"][0].timeout = limit
	r.stages["internal/sql/loud"][0].timeout = limit

	tests := []struct {
		name, file, from, to string
		status, layer        string
		detail               string
	}{
		{name: "should kill a mutant that a test notices, in the layer of that test", file: "internal/sql/parser/p.go",
			from: "a + b", to: "a - b", status: statusKilled, layer: layerHand, detail: "TestAdd: p_test.go:7: Add(1, 2) = -1"},
		{name: "should let a mutant that no test notices survive", file: "internal/sql/parser/p.go",
			from: "a + b", to: "b + a", status: statusSurvived},
		{name: "should give a mutant that does not compile as uncompiled", file: "internal/sql/parser/p.go",
			from: "a + b", to: `a + "b"`, status: statusUncompiled, detail: "mismatched types"},
		{name: "should give a mutant that runs over the time limit as timed out, in its layer", file: "internal/sql/loop/loop.go",
			from: "i++", to: "i--", status: statusTimeout, layer: layerHand, detail: "over the time limit of 1s"},
		{name: "should classify a timeout after more than 64 KiB of output as timed out", file: "internal/sql/loud/loud.go",
			from: "if stop {", to: "if false {", status: statusTimeout, layer: layerHand, detail: "over the time limit of 1s"},
		{name: "should kill a mutant of the package at the root that its tests notice", file: "r.go",
			from: "2, 2", to: "2, 3", status: statusKilled, layer: layerHand, detail: "TestFour: r_test.go:7: not 4"},
		{name: "should kill a mutant of the package at the root that only the driver check notices, in its layer", file: "r.go",
			from: "return 5", to: "return 6", status: statusKilled, layer: layerGenerator, detail: "TestGenerated: d_test.go:11: not 5"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			m := mutantOf(t, root, test.file, test.from, test.to)
			res := r.run(t.Context(), m, t.TempDir())
			is.Equal(t, test.status, res.Status, res.Detail)
			is.Equal(t, test.layer, res.Layer)
			if test.detail == "" {
				is.Equal(t, "", res.Detail)
			} else {
				is.True(t, strings.Contains(res.Detail, test.detail), res.Detail)
			}
			is.Equal(t, m.Key, res.Key)
			is.True(t, res.Build > 0, "no time of the builds")
			if test.status != statusUncompiled {
				is.True(t, len(res.Stages) > 0 && res.Stages[0].Layer == layerHand, "no time of the stages")
			}
		})
	}

	t.Run("should stop with an error on a mutant of a file that changed since it was made", func(t *testing.T) {
		m := mutantOf(t, root, "internal/sql/parser/p.go", "a + b", "a - b")
		m.sum[0]++
		res := r.run(t.Context(), m, t.TempDir())
		is.Equal(t, statusError, res.Status)
		is.True(t, strings.Contains(res.Detail, "changed since its mutants were made"), res.Detail)
	})

	t.Run("should give no result for a mutant whose run is cancelled in its build or in its tests", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		m := mutantOf(t, root, "internal/sql/loop/loop.go", "i++", "i--")
		is.Equal(t, statusStopped, r.run(ctx, m, t.TempDir()).Status)

		// The first output of the tests says that they run.
		ctx, cancel = context.WithCancel(t.Context())
		defer cancel()
		bin := filepath.Join(t.TempDir(), "loud.test")
		loud := mutantOf(t, root, "internal/sql/loud/loud.go", "if stop {", "if false {")
		src, err := os.ReadFile(filepath.Join(root, loud.File))
		is.NotError(t, err)
		mutated := filepath.Join(t.TempDir(), "loud.go")
		is.NotError(t, os.WriteFile(mutated, loud.apply(src), 0o644))
		overlay := filepath.Join(t.TempDir(), "overlay.json")
		is.NotError(t, os.WriteFile(overlay, fmt.Appendf(nil, `{"Replace": {%q: %q}}`, filepath.Join(root, loud.File), mutated), 0o644))
		msg, err := r.build(t.Context(), "internal/sql/loud", overlay, bin)
		is.NotError(t, err, msg)
		s := stage{layer: layerHand, pkg: "internal/sql/loud", tests: []string{"TestHang"}, verbose: writerFunc(func(p []byte) (int, error) {
			cancel()
			return len(p), nil
		})}
		is.Equal(t, statusStopped, r.runStage(ctx, bin, s, time.Hour).Status)
	})

	t.Run("should run stages normally when memory limit is 0", func(t *testing.T) {
		noMem := *r
		noMem.memory = 0
		m := mutantOf(t, root, "internal/sql/parser/p.go", "a + b", "a - b")
		res := noMem.run(t.Context(), m, t.TempDir())
		is.Equal(t, statusKilled, res.Status, res.Detail)
	})
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestSnapshotCheck(t *testing.T) {
	root := t.TempDir()
	pkg := "internal/snapshotcheck"
	dir := filepath.Join(root, pkg)
	is.NotError(t, os.MkdirAll(dir, 0o755))
	is.NotError(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte("module "+module+"\n\ngo 1.24\n"), 0o644))
	src := `package main
import ("testing";"os")
func TestRun(t *testing.T) {
 t.Run("should check a database in a real bucket",func(t *testing.T){ t.Fatal("no bucket") })
 t.Run("should check a database in a bucket, and only read it",func(t *testing.T){
 if err:=os.WriteFile("checked",nil,0600); err!=nil {t.Fatal(err)}
 })
}
`
	is.NotError(t, os.WriteFile(filepath.Join(dir, "main_test.go"), []byte(src), 0o644))
	r := runner{root: root}
	bin := filepath.Join(root, "snapshot.test")
	msg, err := r.build(t.Context(), pkg, "", bin)
	is.NotError(t, err, msg)
	res := r.runStage(t.Context(), bin, stage{pkg: pkg, tests: []string{"TestRun"}, rank: rankQuick}, time.Hour)
	is.Equal(t, statusSurvived, res.Status, res.Detail)
	_, err = os.Stat(filepath.Join(dir, "checked"))
	is.NotError(t, err)
}

func TestHead(t *testing.T) {
	t.Run("should detect timeout past 64 KiB even when followed by more than 16 KiB of stack traces", func(t *testing.T) {
		var h head
		_, err := h.Write([]byte(strings.Repeat("a", 80<<10)))
		is.NotError(t, err)
		_, err = h.Write([]byte("panic: test timed out after 1s\n"))
		is.NotError(t, err)
		_, err = h.Write([]byte(strings.Repeat("b", 32<<10)))
		is.NotError(t, err)

		is.Equal(t, 64<<10, len(h.String()))
		is.Equal(t, 16<<10, len(h.Tail()))
		is.True(t, h.timedOut)
	})

	t.Run("should detect timeout split across write boundaries", func(t *testing.T) {
		var h head
		_, err := h.Write([]byte(strings.Repeat("x", 70<<10)))
		is.NotError(t, err)
		msg := "panic: test timed out after 5s\n"
		for i := range len(msg) {
			_, err = h.Write([]byte{msg[i]})
			is.NotError(t, err)
		}
		is.True(t, h.timedOut)
	})

	t.Run("should retain trailing failLine past 64 KiB", func(t *testing.T) {
		var h head
		_, err := h.Write([]byte(strings.Repeat("log line\n", 10<<10)))
		is.NotError(t, err)
		_, err = h.Write([]byte("--- FAIL: TestLateFailure (0.10s)\n\tlate_test.go:9: bad\nFAIL\n"))
		is.NotError(t, err)

		is.True(t, !h.timedOut)
		matches := failLine.FindAllStringSubmatch(h.Tail(), -1)
		is.True(t, len(matches) == 1 && matches[0][1] == "TestLateFailure")
	})
}

func TestWatchMemory(t *testing.T) {
	t.Run("should return false immediately when memory limit is disabled", func(t *testing.T) {
		for _, limit := range []int64{0, -1} {
			r := &runner{memory: limit}
			// An unclosed done channel verifies watchMemory does not block or wait for a tick.
			done := make(chan struct{})
			is.True(t, !r.watchMemory(nil, done))
		}
	})
}

// TestEngineLayers checks the layer maps of the parser, the pass after the parser, the engine,
// the driver check, and the evaluator against their test files.
func TestEngineLayers(t *testing.T) {
	root, err := moduleRoot()
	is.NotError(t, err)

	tests := []struct {
		pkg     string
		layers  map[string]string
		targets int
	}{
		{pkg: parserPkg, layers: parserLayers, targets: 2},
		{pkg: stmtPkg, layers: stmtLayers, targets: 5},
		{pkg: enginePkg, layers: engineLayers, targets: 16},
		{pkg: driverCheckPkg, layers: driverCheckLayers, targets: 1},
		{pkg: exprPkg, layers: exprLayers, targets: 1},
	}
	fuzz := regexp.MustCompile(`(?m)^func (Fuzz\w*)\(\w+ \*testing\.F\)`)
	unit := regexp.MustCompile(`(?m)^func (Test\w*)\(\w+ \*testing\.T\)`)
	for _, test := range tests {
		t.Run("should count the seeds of every fuzz target and check every named test of "+test.pkg, func(t *testing.T) {
			files, err := filepath.Glob(filepath.Join(root, test.pkg, "*_test.go"))
			is.NotError(t, err)
			is.True(t, len(files) > 0, "no test files in "+test.pkg)
			targets := map[string]bool{}
			unitTests := map[string]bool{}
			for _, f := range files {
				src, err := os.ReadFile(f)
				is.NotError(t, err)
				for _, m := range fuzz.FindAllStringSubmatch(string(src), -1) {
					targets[m[1]] = true
					is.Equal(t, layerFuzzSeeds, test.layers[m[1]], m[1]+" in "+filepath.Base(f))
				}
				for _, m := range unit.FindAllStringSubmatch(string(src), -1) {
					unitTests[m[1]] = true
				}
			}
			is.True(t, len(targets) >= test.targets, fmt.Sprintf("too few fuzz targets in %v: %v", test.pkg, len(targets)))
			is.True(t, len(unitTests) > 0, "no unit tests in "+test.pkg)
			for name, layer := range test.layers {
				is.True(t, slices.Contains(layers, layer) && layer != layerHand && layer != layerOwnership,
					fmt.Sprintf("unexpected layer %q for %v in %v", layer, name, test.pkg))
				switch {
				case layer == layerFuzzSeeds:
					is.True(t, targets[name], "no fuzz target of "+test.pkg+" is named "+name)
				case strings.HasPrefix(name, "Test"):
					is.True(t, unitTests[name], "no test of "+test.pkg+" is named "+name)
				default:
					t.Errorf("unexpected test name %q in layer %q of %v", name, layer, test.pkg)
				}
			}
		})
	}

	t.Run("should run the differential test of the evaluator in the layer generator", func(t *testing.T) {
		is.Equal(t, layerGenerator, exprLayers["TestDifferential"])
	})

	t.Run("should run the differential test of the split in the layer generator", func(t *testing.T) {
		is.Equal(t, layerGenerator, stmtLayers["TestSplit_differential"])
	})
}

// mutantOf the file in root, relative to it, that changes its one occurrence of from to to.
func mutantOf(t *testing.T, root, file, from, to string) mutant {
	t.Helper()
	src, err := os.ReadFile(filepath.Join(root, file))
	is.NotError(t, err)
	is.Equal(t, 1, strings.Count(string(src), from))
	i := strings.Index(string(src), from)
	return mutant{Pkg: filepath.Dir(file), File: file, Op: "test", From: from, To: to, Key: file + " " + from + " => " + to,
		edits: []edit{{start: i, end: i + len(from), text: to}}, sum: sha256.Sum256(src)}
}

func TestStageLimit(t *testing.T) {
	r := runner{factor: 20, minTime: time.Minute, maxTime: 45 * time.Minute}
	for _, test := range []struct {
		baseline, want time.Duration
	}{
		{time.Millisecond, time.Minute},
		{6 * time.Second, 2 * time.Minute},
		{15 * time.Minute, r.maxTime},
	} {
		got, err := r.stageLimit(test.baseline)
		is.NotError(t, err)
		is.Equal(t, test.want, got)
	}
	r.factor = 1e100
	got, err := r.stageLimit(time.Minute)
	is.NotError(t, err)
	is.Equal(t, r.maxTime, got)
	// A limit near the baseline stops a mutant that no test kills on a machine under load.
	_, err = r.stageLimit(r.maxTime/headroom + time.Nanosecond)
	is.True(t, err != nil && strings.Contains(err.Error(), "is less than 3 times the baseline"))
	r.factor = 1
	got, err = r.stageLimit(r.maxTime)
	is.NotError(t, err)
	is.Equal(t, r.maxTime, got)
}
