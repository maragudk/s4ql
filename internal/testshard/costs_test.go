package testshard_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/testshard"
)

const header = "name\trace\tasan\tplain\tbrowser\tnight\n"

func TestParseCosts(t *testing.T) {
	t.Run("should read what String writes", func(t *testing.T) {
		costs := testshard.Costs{"TestA": {"race": 1.5}, "TestB/a_b": {"asan": 2, "night": 300}, "TestB/none": {}}
		parsed, err := testshard.ParseCosts(costs.String())
		is.NotError(t, err)
		is.Equal(t, costs.String(), parsed.String())
		is.Equal(t, 300.0, parsed["TestB/a_b"]["night"])
		_, ok := parsed["TestB/a_b"]["race"]
		is.True(t, !ok)
	})

	for name, text := range map[string]string{
		"no header":          "# a comment\n",
		"another header":     "name\trace\n",
		"a row of two kinds": header + "TestA\t1\t2\n",
		"a row without name": header + "\t1\t2\t3\t4\t5\n",
		"a name again":       header + "TestA\t1\t-\t-\t-\t-\nTestA\t1\t-\t-\t-\t-\n",
		"a word":             header + "TestA\tslow\t-\t-\t-\t-\n",
		"less than nothing":  header + "TestA\t-1\t-\t-\t-\t-\n",
		"no number":          header + "TestA\tNaN\t-\t-\t-\t-\n",
	} {
		t.Run("should refuse "+name, func(t *testing.T) {
			_, err := testshard.ParseCosts(text)
			is.True(t, err != nil)
		})
	}
}

func TestCosts_Of(t *testing.T) {
	t.Run("should give the median of the other subtests for one without a number, and a second for a test", func(t *testing.T) {
		costs := testshard.Costs{"TestA/a": {"race": 10}, "TestA/b": {"race": 30}, "TestA/c": {"race": 20, "asan": 5}, "TestB": {"race": 50}, "TestAB/a": {"race": 99}}
		is.EqualSlice(t, []float64{30, 20, 50, 1, 1}, costs.Of("race", []string{"TestA/b", "TestA/new", "TestB", "TestC", "TestC/a"}))
		is.EqualSlice(t, []float64{5, 5}, costs.Of("asan", []string{"TestA/c", "TestA/a"}))
	})
}

func TestShard_HoldsByCost(t *testing.T) {
	costs := testshard.Costs{}
	var names []string
	for i := range 50 {
		name := fmt.Sprintf("TestA/%v", i)
		costs[name] = map[string]float64{"race": float64(i * i % 17)}
		names = append(names, name)
	}
	names = append(names, "TestA/new", "TestA/newer")

	t.Run("should put every subtest in exactly one shard, also one without a cost, whatever their order", func(t *testing.T) {
		turned := make([]string, len(names))
		for i, name := range names {
			turned[len(names)-1-i] = name
		}
		for n := 1; n <= 12; n++ {
			held := map[string]int{}
			for i := 1; i <= n; i++ {
				s, err := testshard.Parse(fmt.Sprintf("%v/%v", i, n))
				is.NotError(t, err)
				reversed := s.HoldsByCost(costs, "race", turned)
				for k, holds := range s.HoldsByCost(costs, "race", names) {
					is.Equal(t, holds, reversed[len(names)-1-k])
					if holds {
						held[names[k]]++
					}
				}
			}
			for _, name := range names {
				is.Equal(t, 1, held[name], fmt.Sprintf("%v in %v shards", name, n))
			}
		}
	})
}

func TestCheckCosts(t *testing.T) {
	text := testshard.Costs{"TestA/a": {"race": 10, "asan": 1}, "TestA/b_c": {"race": 30}, "TestA/gone": {"race": 1}, "TestB/x": {"race": 5}}.String()

	t.Run("should fail for each missing cost and each row of no subtest, and for nothing else", func(t *testing.T) {
		t.Setenv(testshard.CostsVariable, "")
		r := &recorder{TB: t, name: "TestA"}
		_, ok := testshard.CheckCosts(r, text, []string{"a", "b c", "new"}, "race", "asan")
		is.True(t, ok)
		got := strings.Join(r.errors, "\n")
		is.Equal(t, 4, len(r.errors), got)
		for _, want := range []string{`"b c" in a run of the kind asan`, `"new" in a run of the kind race`, `"new" in a run of the kind asan`, "TestA/gone, which is no subtest"} {
			is.True(t, strings.Contains(got, want), got)
		}

		r = &recorder{TB: t, name: "TestA"}
		_, ok = testshard.CheckCosts(r, text, []string{"a", "b c", "gone"}, "race")
		is.True(t, ok)
		is.Equal(t, 0, len(r.errors), strings.Join(r.errors, "\n"))
	})

	t.Run("should write the file with an estimate for each missing cost, without the rows of no subtest", func(t *testing.T) {
		t.Chdir(t.TempDir())
		is.NotError(t, os.Mkdir("testdata", 0o755))
		is.NotError(t, os.WriteFile(testshard.CostsPath, []byte(text), 0o644))
		t.Setenv(testshard.CostsVariable, "1")
		r := &recorder{TB: t, name: "TestA"}
		_, ok := testshard.CheckCosts(r, text, []string{"a", "b c", "new"}, "race")
		is.True(t, !ok)

		written, err := os.ReadFile(testshard.CostsPath)
		is.NotError(t, err)
		is.Equal(t, testshard.Costs{"TestA/a": {"race": 10, "asan": 1}, "TestA/b_c": {"race": 30}, "TestA/new": {"race": 10}, "TestB/x": {"race": 5}}.String(), string(written))

		t.Setenv(testshard.CostsVariable, "")
		r = &recorder{TB: t, name: "TestA"}
		_, ok = testshard.CheckCosts(r, string(written), []string{"a", "b c", "new"}, "race")
		is.True(t, ok)
		is.Equal(t, 0, len(r.errors))
	})
}

func TestKind(t *testing.T) {
	t.Run("should be night if the environment sets the number of seeds", func(t *testing.T) {
		t.Setenv("S4QL_SIM_SEEDS", "")
		t.Setenv("S4QL_ENGINE_SIM_SEEDS", "")
		is.True(t, testshard.Kind() != "night")
		t.Setenv("S4QL_ENGINE_SIM_SEEDS", "1000")
		is.Equal(t, "night", testshard.Kind())
	})
}

// ending is a recorder of a test that Fatalf ends, with a panic.
type ending struct{ *recorder }

func (e ending) Fatalf(format string, args ...any) {
	e.Errorf(format, args...)
	panic(e)
}

func TestCheckNight_matrix(t *testing.T) {
	for name, workflow := range map[string]string{
		"without a matrix, before one that has it": "jobs:\n  bugs:\n    steps:\n\n  other:\n    strategy:\n      matrix:\n        shard: [1, 2]\n",
		"with a number twice":                      "jobs:\n  bugs:\n    strategy:\n      matrix:\n        shard: [1, 2, 2]\n",
		"without the first number":                 "jobs:\n  bugs:\n    strategy:\n      matrix:\n        shard: [2, 3]\n",
	} {
		t.Run("should fail for a job "+name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, ".github", "workflows")
			is.NotError(t, os.MkdirAll(dir, 0o755))
			is.NotError(t, os.WriteFile(filepath.Join(dir, "nightly.yml"), []byte(workflow), 0o644))
			r := &recorder{TB: t}
			var ended bool
			func() {
				defer func() { ended = recover() != nil }()
				testshard.CheckNight(ending{r}, root, "bugs", func(int) []float64 { return []float64{1} })
			}()
			is.True(t, ended && len(r.errors) == 1, fmt.Sprint(r.errors))
		})
	}
}

func TestCheckNight(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".github", "workflows")
	is.NotError(t, os.MkdirAll(dir, 0o755))
	is.NotError(t, os.WriteFile(filepath.Join(dir, "nightly.yml"), []byte("jobs:\n  other:\n        shard: [1]\n\n  bugs:\n    strategy:\n      matrix:\n        shard: [1, 2, 3]\n"), 0o644))

	// A shard has 75 minutes on a slow runner, which are 12414 seconds of the four cores of one by the costs.
	for _, test := range []struct {
		name    string
		seconds []float64
		errors  int
	}{
		{"should pass where the longest shard takes under half of the limit", []float64{12000, 6000, 6000, 5000, 5000}, 0},
		{"should fail where it takes more", []float64{12000, 6000, 6000, 6000, 6000, 1000}, 1},
		{"should fail for one part that takes more alone", []float64{13000}, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := &recorder{TB: t}
			testshard.CheckNight(r, root, "bugs", func(shards int) []float64 {
				is.Equal(t, 3, shards)
				return test.seconds
			})
			is.Equal(t, test.errors, len(r.errors), fmt.Sprint(r.errors))
		})
	}
}
