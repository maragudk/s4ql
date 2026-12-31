package main

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"maragu.dev/is"
)

func TestTimesWriter(t *testing.T) {
	out := "=== RUN   TestA\n" +
		"    --- PASS: TestA/should_be_a_subtest (1.00s)\n" +
		"--- PASS: TestA (1.25s)\n" +
		"output without a newline--- PASS: TestB (0.50s)\n" +
		"--- SKIP: TestC (0.00s)\n" +
		"--- PASS: FuzzD (0.02s)\n" +
		"--- PASS: " + plantedTest + " (7.00s)\n" +
		"    --- PASS: " + plantedTest + "/keepValue (2.00s)\n" +
		"        --- PASS: " + plantedTest + "/keepValue/seed (1.00s)\n" +
		"PASS\n"

	t.Run("should read the times of the tests and of the planted bugs, however the output is cut into writes", func(t *testing.T) {
		for _, size := range []int{1, 7, len(out)} {
			var w timesWriter
			for rest := out; rest != ""; {
				n := min(size, len(rest))
				_, err := w.Write([]byte(rest[:n]))
				is.NotError(t, err)
				rest = rest[n:]
			}
			tests, bugs := w.times()
			is.Equal(t, 5, len(tests))
			is.Equal(t, 1.25, tests["TestA"])
			is.Equal(t, 0.5, tests["TestB"])
			is.Equal(t, 0.02, tests["FuzzD"])
			is.Equal(t, 7.0, tests[plantedTest])
			is.Equal(t, 1, len(bugs))
			is.Equal(t, 2.0, bugs["keepValue"])
		}
	})

	t.Run("should give a test with parallel subtests, which Go leaves out of its time, at least the sum of theirs", func(t *testing.T) {
		var w timesWriter
		_, err := w.Write([]byte("--- PASS: TestParallel (0.00s)\n" +
			"    --- PASS: TestParallel/a (2.00s)\n" +
			"    --- PASS: TestParallel/group (0.50s)\n" +
			"        --- PASS: TestParallel/group/b (3.00s)\n" +
			"        --- PASS: TestParallel/group/c (4.00s)\n" +
			"--- PASS: TestSerial (5.00s)\n" +
			"    --- PASS: TestSerial/a (4.99s)\n"))
		is.NotError(t, err)
		tests, _ := w.times()
		is.Equal(t, 2, len(tests))
		is.Equal(t, 9.0, tests["TestParallel"])
		is.Equal(t, 5.0, tests["TestSerial"])
	})
}

func TestRunner_stagesOf(t *testing.T) {
	r := &runner{factor: 20, minTime: time.Minute, maxTime: 2 * time.Hour, quick: quickTest, baselines: &baselines{Packages: map[string]testTimes{
		enginePkg: {
			Tests: map[string]float64{"TestQuick": 0.5, "TestAlso": 1, "TestSlow": 1.5, "TestSlower": 10, "TestLong": 11, "TestDifferential": 200,
				"TestSimulation": 100, "FuzzWhere": 0.1, plantedTest: 700},
			Bugs: map[string]float64{"keepValue": 2, "loseRow": 5, "groupNull": 100},
		},
		"internal/hostopen": {Tests: map[string]float64{"TestOpen": 0.1, "TestOpen_long": 60}},
	}}}
	names := func(stages []stage) []string {
		var got []string
		for _, s := range stages {
			got = append(got, s.layer+" "+s.pkg+" "+strings.Join(s.tests, ",")+" "+s.timeout.String())
		}
		return got
	}

	t.Run("should run the quick tests first, then the planted bugs of the declaration, then the longer tests by their time, and every planted bug last", func(t *testing.T) {
		stages, err := r.stagesOf(enginePkg, []string{enginePkg, "internal/hostopen"})
		is.NotError(t, err)
		is.EqualSlice(t, []string{
			"hand-written internal/engine TestAlso,TestQuick 1m0s",
			"simulation internal/engine " + plantedTest + " 0s",
			"fuzz seeds internal/engine FuzzWhere 1m0s",
			"other packages internal/hostopen TestOpen 1m0s",
			"hand-written internal/engine TestSlow,TestSlower 3m50s",
			"hand-written internal/engine TestLong 3m40s",
			"simulation internal/engine TestSimulation 33m20s",
			"other packages internal/hostopen TestOpen_long 20m0s",
			"generator internal/engine TestDifferential 1h6m40s",
			"simulation internal/engine " + plantedTest + " 2h0m0s",
		}, names(stages))
	})

	t.Run("should prefer stages with first kills, then those with none, retaining the whole set of bugs last", func(t *testing.T) {
		stages, err := r.stagesOf("internal/hostopen", []string{enginePkg, "internal/hostopen"})
		is.NotError(t, err)
		is.EqualSlice(t, []string{
			"hand-written internal/hostopen TestOpen 1m0s",
			"other packages internal/engine " + plantedTest + " 0s",
			"other packages internal/engine FuzzWhere,TestAlso,TestQuick 1m0s",
			"other packages internal/engine TestSlow,TestSlower 3m50s",
			"other packages internal/engine TestLong 3m40s",
			"other packages internal/engine TestSimulation 33m20s",
			"other packages internal/engine TestDifferential 1h6m40s",
			"hand-written internal/hostopen TestOpen_long 20m0s",
			"other packages internal/engine " + plantedTest + " 2h0m0s",
		}, names(stages))
	})

	t.Run("should run the engine's tests as those of another package for a mutant of one that it depends on, and the ones that -first names before them all", func(t *testing.T) {
		first := *r
		first.first = regexp.MustCompile("^TestOpen$")
		stages, err := first.stagesOf("internal/hostopen", []string{enginePkg, "internal/hostopen"})
		is.NotError(t, err)
		got := names(stages)
		is.Equal(t, "hand-written internal/hostopen TestOpen 1m0s", got[0])
		is.Equal(t, "other packages internal/engine "+plantedTest+" 0s", got[1])
		is.Equal(t, "other packages internal/engine FuzzWhere,TestAlso,TestQuick 1m0s", got[2])
	})

	t.Run("should refuse a test whose limit is too near its time", func(t *testing.T) {
		short := *r
		short.maxTime = 30 * time.Minute
		_, err := short.stagesOf(enginePkg, []string{enginePkg})
		is.True(t, err != nil && strings.Contains(err.Error(), "-max-time"), errString(err))
	})

	t.Run("should run only the planted bugs that the declaration of the mutant names, as a field or in a string", func(t *testing.T) {
		src := []byte("package engine\n\nfunc a() {\n\tif bugs.keepValue || name == \"loseRow\" {\n\t}\n}\n\nfunc b() { _ = bugs.groupNull }\n\nfunc c() {}\n")
		stages, err := r.stagesOf(enginePkg, []string{enginePkg})
		is.NotError(t, err)

		s, ok, err := r.declared(stages[1], mutant{declFrom: 3, declTo: 6}, src)
		is.NotError(t, err)
		is.True(t, ok)
		is.Equal(t, "^("+plantedTest+")$/^(keepValue|loseRow)$", s.pattern())
		is.Equal(t, 140*time.Second, s.timeout)

		_, ok, err = r.declared(stages[1], mutant{declFrom: 10, declTo: 10}, src)
		is.NotError(t, err)
		is.True(t, !ok)
	})
}

func TestPlantedShards(t *testing.T) {
	times := testTimes{BugShard: map[string]string{"one": "1/2", "two": "2/2"}, Tests: map[string]float64{plantedTest + "/1/2": 100, plantedTest + "/2/2": 50}, Bugs: map[string]float64{"one": 1, "two": 2}, Coverage: map[string]coverage{
		plantedTest + "/1/2": {"a.go": {0, missed}},
		plantedTest + "/2/2": {"a.go": {0, hit}},
	}}
	r := runner{baselines: &baselines{Packages: map[string]testTimes{enginePkg: times}}, factor: 20, maxTime: time.Hour}
	stages, err := r.stagesOf(enginePkg, []string{enginePkg})
	is.NotError(t, err)
	is.Equal(t, 3, len(stages))
	is.Equal(t, rankDeclared, stages[0].rank)
	m := mutant{File: "a.go", Line: 1, coverLine: 1}
	is.EqualSlice(t, []string{"two"}, r.coveredTests(stages[0], m).bugs)
	var got []string
	for _, s := range stages[1:] {
		is.Equal(t, rankPlanted, s.rank)
		is.Equal(t, "^("+plantedTest+")$", s.pattern())
		if len(r.coveredTests(s, m).tests) != 0 {
			got = append(got, s.shard)
		}
	}
	is.EqualSlice(t, []string{"2/2"}, got)
}

func TestStageOrder(t *testing.T) {
	r := runner{factor: 20, quick: quickTest, maxTime: time.Hour, baselines: &baselines{Packages: map[string]testTimes{
		stmtPkg: {Tests: map[string]float64{"TestCheck_corpus": 0.1, "FuzzCheck": 0.3, "TestCheck": 0.5}},
	}}}
	stages, err := r.stagesOf(stmtPkg, []string{stmtPkg})
	is.NotError(t, err)
	var got []string
	for _, s := range stages {
		got = append(got, s.layer)
	}
	is.EqualSlice(t, []string{layerHand, layerFuzzSeeds, layerCorpus}, got)
}
