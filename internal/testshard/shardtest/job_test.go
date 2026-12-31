package main

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/testshard"
)

const root = "../../.."

func TestJobs(t *testing.T) {
	workflow, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "ci.yml"))
	is.NotError(t, err)
	for _, j := range jobs {
		names, err := j.declared(root)
		is.NotError(t, err)
		names = slices.Compact(slices.Sorted(slices.Values(names)))
		costs, err := j.costs(root)
		is.NotError(t, err)

		t.Run(j.name+" should take at most half of its limit on a slow runner", func(t *testing.T) {
			longest, slow, err := j.estimate(names, costs)
			is.NotError(t, err)
			t.Logf("the longest go test takes %v, and %v on a slow runner", longest, slow)
			is.True(t, slow <= j.limit/2, fmt.Sprintf("the longest go test of the job %v takes %v, and up to %v on a slow runner, which is more than half of its limit of %v: add a shard to jobs in this directory and to the matrix in ci.yml, or shorten the test if it is one that takes this long", j.name, longest, slow, j.limit))
		})

		t.Run(j.name+" should give each shard a subtest of every test that it shares out", func(t *testing.T) {
			for _, name := range j.shared() {
				subtests := slices.DeleteFunc(slices.Collect(maps.Keys(costs)), func(other string) bool { return !strings.HasPrefix(other, name+"/") })
				for i := 1; i <= j.shards; i++ {
					shard, err := testshard.Parse(fmt.Sprintf("%v/%v", i, j.shards))
					is.NotError(t, err)
					is.True(t, slices.Contains(shard.HoldsByCost(costs, j.kind, subtests), true), fmt.Sprintf("the shard %v holds nothing of the %v subtests of %v: take a shard away, or give that test a job of its own", shard, len(subtests), name))
				}
			}
		})

		t.Run(j.name+" should have a matrix of as many shards in the workflow", func(t *testing.T) {
			_, text, ok := strings.Cut(string(workflow), "\n  "+j.name+":\n")
			is.True(t, ok)
			if next := regexp.MustCompile(`\n  [a-z0-9-]+:\n`).FindStringIndex(text); next != nil {
				text = text[:next[0]]
			}
			m := regexp.MustCompile(`\n        shard: \[([0-9, ]+)\]\n`).FindStringSubmatch(text)
			is.True(t, m != nil)
			var want []string
			for i := range j.shards {
				want = append(want, fmt.Sprint(i+1))
			}
			is.Equal(t, strings.Join(want, ", "), m[1])
			is.True(t, strings.Contains(text, "SHARD=${{ matrix.shard }}/${{ strategy.job-total }}"))
		})

		t.Run(j.name+" should run every test but those that it leaves out in one shard, and those that it shares out in each", func(t *testing.T) {
			ran := map[string]int{}
			for i := 1; i <= j.shards; i++ {
				shard, err := testshard.Parse(fmt.Sprintf("%v/%v", i, j.shards))
				is.NotError(t, err)
				parts, whole, err := j.parts(shard, names, costs)
				is.NotError(t, err)
				for _, p := range parts {
					run := regexp.MustCompile(p.run)
					for _, name := range names {
						if !run.MatchString(name) {
							continue
						}
						ran[name]++
						is.Equal(t, slices.Contains(whole, name), !slices.Contains(slices.Concat(j.shared(), j.seeded), name))
						want := shard.String()
						if slices.Contains(whole, name) {
							want = ""
						}
						is.Equal(t, want, p.shard, "a test that is not shared out runs whole")
					}
				}
			}
			for _, name := range names {
				want := 1
				switch {
				case slices.Contains(j.skip, name):
					want = 0
				case slices.Contains(j.shared(), name), slices.Contains(j.seeded, name):
					want = j.shards
				}
				is.Equal(t, want, ran[name], name)
			}
		})
	}
}

func TestJob_parts(t *testing.T) {
	t.Run("should run a name once that two packages of the directory have", func(t *testing.T) {
		n := 0
		for i := 1; i <= 2; i++ {
			shard, err := testshard.Parse(fmt.Sprintf("%v/2", i))
			is.NotError(t, err)
			_, whole, err := (job{split: [][]string{{"TestA"}}, kind: "race"}).parts(shard, []string{"TestB", "TestA", "TestB"}, testshard.Costs{})
			is.NotError(t, err)
			n += len(whole)
		}
		is.Equal(t, 1, n)
	})

	for name, j := range map[string]job{
		"that the package does not have": {split: [][]string{{"TestGone"}}},
		"that the job names twice":       {split: [][]string{{"TestA"}}, skip: []string{"TestA"}},
	} {
		t.Run("should refuse a test "+name, func(t *testing.T) {
			_, _, err := j.parts(testshard.Shard{}, []string{"TestA", "TestB"}, testshard.Costs{})
			is.True(t, err != nil)
		})
	}
}

func TestRunJob(t *testing.T) {
	for name, args := range map[string][2]string{
		"an unknown job":        {"test-everything", ""},
		"another number":        {"test-core", "1/9"},
		"a shard that is none":  {"test-core", "0/2"},
		"a shard without a job": {"", "1/2"},
	} {
		t.Run("should refuse "+name, func(t *testing.T) {
			var out strings.Builder
			is.True(t, runJob(args[0], args[1], &out) != nil)
			is.Equal(t, "", out.String())
		})
	}
}

func TestTimes(t *testing.T) {
	t.Run("should count the parts of a subtest for it, and leave out the time in which it waited for them", func(t *testing.T) {
		of := times{}
		for name, seconds := range map[string]float64{
			"TestBugs/a/seeds/0": 3, "TestBugs/a/seeds/1": 4, "TestBugs/a/seeds": 0.1, "TestBugs/a": 90, "TestBugs/b": 2, "TestBugs": 99,
			"TestBugs/c": 30, "TestBugs/c/seeds": 1, "TestBugs/c/seeds/0": 1, "TestBugs/c/seeds#01": 1, "TestBugs/c/seeds#01/1": 2,
			"TestRuns/sequences/cte-7": 5, "TestRuns/sequences/cte-8": 6, "TestRuns/sequences": 1, "TestRuns/late/sequences/cte-9": 1, "TestRuns": 50,
			"TestWhole": 7, "TestWhole/deep/er": 6, "TestWhole/deep": 6, "TestShort": 0.4,
		} {
			of.add(name, seconds)
		}
		is.Equal(t, "[{TestRuns/cte 12} {TestBugs/a 7} {TestWhole 7} {TestBugs/c 3} {TestBugs/b 2}]", fmt.Sprint(of.long([]string{"TestBugs", "TestRuns"}, map[string]float64{"TestWhole": 7, "TestShort": 0.4})))
	})
}

func TestWholes(t *testing.T) {
	t.Run("should count the parallel subtests of a test on the cores, at any depth, and those in a row once", func(t *testing.T) {
		is.Equal(t, "map[TestDeep:160 TestParallel:30 TestRow:9 TestSlash:20]", fmt.Sprint(wholes(map[string]float64{
			"TestRow": 9, "TestRow/a": 4, "TestRow/b": 5,
			"TestParallel": 0.1, "TestParallel/a": 30, "TestParallel/b": 30,
			"TestDeep": 0.1, "TestDeep/sequences": 0.2, "TestDeep/sequences/a": 160, "TestDeep/sequences/b": 160,
			"TestSlash": 1, "TestSlash/a/b": 20,
		}, 4)))
	})
}

func TestReplayJob(t *testing.T) {
	workflow, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "ci.yml"))
	is.NotError(t, err)
	is.Equal(t, 1, strings.Count(string(workflow), "if: ${{ !cancelled() && matrix.shard == 1 }}\n        run: go test -count=1 -v -run '^TestSeedReplays$' ./internal/engine ./internal/core"))
	for _, j := range jobs {
		if j.pkg == core || j.pkg == engine {
			is.True(t, slices.Contains(j.skip, "TestSeedReplays"), j.name)
		}
	}
}
