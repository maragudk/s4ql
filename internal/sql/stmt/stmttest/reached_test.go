package stmttest_test

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// reachedFiles are the files of a [stmttest.Reached] by their names in its directory.
type reachedFiles map[string]string

// with gives the files with others in place of those of their names, or without a file whose text is "".
func (f reachedFiles) with(others reachedFiles) reachedFiles {
	files := maps.Clone(f)
	maps.Copy(files, others)
	maps.DeleteFunc(files, func(_, text string) bool { return text == "" })
	return files
}

// reachedOf writes the files into a directory of their own, for a test of the profiles a and b,
// each in the environments calm and busy, and of the profile c in the environment busy.
func reachedOf(t *testing.T, files reachedFiles) stmttest.Reached {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		path := filepath.Join(dir, name)
		is.NotError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		is.NotError(t, os.WriteFile(path, []byte(text), 0o644))
	}
	return stmttest.Reached{Dir: dir, Name: "TestFlock", Runs: []string{"calm/a", "calm/b", "busy/a", "busy/b", "busy/c"},
		Exact: func(kind string) bool { return strings.HasPrefix(kind, "excused: ") }}
}

// readReached gives the files of the directory of r.
func readReached(t *testing.T, r stmttest.Reached) reachedFiles {
	t.Helper()
	files := reachedFiles{}
	is.NotError(t, filepath.WalkDir(r.Dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name, err := filepath.Rel(r.Dir, path)
		files[filepath.ToSlash(name)] = string(text)
		return err
	}))
	return files
}

type reachedRuns = map[string]map[string]int

// flock is what the runs reach: "geese" 12 times in all, of which calm 5, and "ducks" of the profile a
// 11 times; and flockFiles are the files that say so.
func flock() reachedRuns {
	return reachedRuns{
		"calm/a": {"geese": 3, "ducks": 9, "excused: swan": 4, "another kind": 100},
		"calm/b": {"geese": 2, "gulls": 3},
		"busy/a": {"geese": 6, "ducks": 2},
		"busy/b": {"geese": 1, "gulls": 1, "storks": 3},
		"busy/c": {"storks": 30, "ducks": 2},
	}
}

var flockFiles = reachedFiles{
	"shared.kinds": "# What must be reached.\n4\tgeese\n",
	"a.kinds":      "3\tducks\n",
	"b.kinds":      "2\tgulls\n",
	"busy.kinds":   "11\tstorks\n",
	"calm/a.tsv":   "# Counts.\n9\t3\tducks\n4\t=\texcused: swan\n3\t1\tgeese\n",
	"calm/b.tsv":   "2\t-\tgeese\n3\t1\tgulls\n",
	"busy/a.tsv":   "2\t-\tducks\n6\t2\tgeese\n",
	"busy/b.tsv":   "1\t-\tgeese\n1\t-\tgulls\n3\t1\tstorks\n",
	"busy/c.tsv":   "30\t10\tstorks\n",
}

// failsWith fails t unless the failures are as many as want, and each has the text of want in its place.
func failsWith(t *testing.T, want, failures []string) {
	t.Helper()
	is.Equal(t, len(want), len(failures), strings.Join(failures, "\n"))
	for i, text := range want {
		is.True(t, strings.Contains(failures[i], text), failures[i])
	}
}

func TestReached_Check(t *testing.T) {
	tests := []struct {
		name string
		// files replace those of flockFiles, and ran are the runs that ran, or nil for all.
		files reachedFiles
		ran   []string
		// change changes the runs of flock.
		change func(runs reachedRuns)
		// failures are a part of each failure, in their order, and err a part of the error.
		failures []string
		err      string
	}{
		{name: "should pass for runs that reach what the files say, and more of a kind that is not exact",
			change: func(runs reachedRuns) { runs["calm/a"]["geese"] = 900 }},
		{name: "should pass for a run that reaches a kind as often as its least number",
			change: func(runs reachedRuns) { runs["busy/a"]["geese"], runs["busy/c"]["storks"] = 2, 10 }},
		{name: "should fail for a run that reaches a kind less often than its least number",
			change:   func(runs reachedRuns) { runs["busy/a"]["geese"] = 1 },
			failures: []string{`busy/a reaches "geese" 1 times, and at least 2 were expected`}},
		{name: "should fail for an exact kind that a run gives more often",
			change:   func(runs reachedRuns) { runs["calm/a"]["excused: swan"] = 5 },
			failures: []string{`calm/a gives "excused: swan" 5 times`}},
		{name: "should fail for an exact kind that a run gives less often",
			change:   func(runs reachedRuns) { delete(runs["calm/a"], "excused: swan") },
			failures: []string{`calm/a gives "excused: swan" 0 times`}},
		{name: "should fail for an exact kind that a run without a row of it gives",
			change:   func(runs reachedRuns) { runs["busy/b"]["excused: swan"] = 1 },
			failures: []string{`busy/b gives "excused: swan" 1 times, and`}},
		{name: "should fail for the runs of an environment that reach a kind together less often than a third of what their files say together",
			files:    reachedFiles{"calm/a.tsv": "9\t3\tducks\n4\t=\texcused: swan\n2\t-\tgeese\n", "calm/b.tsv": "2\t-\tgeese\n3\t1\tgulls\n"},
			change:   func(runs reachedRuns) { runs["calm/a"]["geese"], runs["calm/b"]["geese"] = 0, 0 },
			failures: []string{`the runs of calm reach "geese" 0 times together, and at least 1 were expected, a third of 4: no run reaches it`}},
		{name: "should fail for all runs that reach a kind of all together less often than its least number",
			files:    reachedFiles{"shared.kinds": "13\tgeese\n"},
			failures: []string{`shared.kinds reach "geese" 12 times together, and it requires 13 of them: the runs reach it calm/a 3, calm/b 2, busy/a 6, busy/b 1 times`}},
		{name: "should fail for the runs of a profile that reach a kind of theirs together less often than its least number, and count no other run",
			files:    reachedFiles{"a.kinds": "12\tducks\n"},
			failures: []string{`a.kinds reach "ducks" 11 times together, and it requires 12`}},
		{name: "should fail for the runs of an environment that reach a kind of theirs together less often than its least number",
			files:    reachedFiles{"busy.kinds": "34\tstorks\n"},
			failures: []string{`busy.kinds reach "storks" 33 times together, and it requires 34`}},
		{name: "should fail for the runs of a profile that reach a kind of theirs together less often than a third of what their files say together",
			files: reachedFiles{"a.kinds": "1\tducks\n", "calm/a.tsv": "8\t2\tducks\n4\t=\texcused: swan\n3\t1\tgeese\n", "busy/a.tsv": "2\t-\tducks\n6\t2\tgeese\n"},
			ran:   []string{"calm/a", "busy/a"}, change: func(runs reachedRuns) { runs["calm/a"]["ducks"], runs["busy/a"]["ducks"] = 2, 0 },
			failures: []string{`a.kinds reach "ducks" 2 times together, and at least 3 were expected, a third of 10`}},

		{name: "should check a profile alone, with the kinds of the profile, and no kind of all runs together",
			files: reachedFiles{"shared.kinds": "900\tgeese\n", "a.kinds": "12\tducks\n"}, ran: []string{"calm/a", "busy/a"},
			failures: []string{`a.kinds reach "ducks" 11 times together, and it requires 12`}},
		{name: "should pass for a profile alone whatever the files of another say, or without them",
			files: reachedFiles{"calm/b.tsv": "not a row", "b.kinds": "not a kind", "busy/c.tsv": ""}, ran: []string{"calm/a", "busy/a"}},
		{name: "should check no kind of a profile together of which one run did not run, but the rows of the others",
			files: reachedFiles{"a.kinds": "900\tducks\n"}, ran: []string{"calm/a"},
			change:   func(runs reachedRuns) { runs["calm/a"]["ducks"] = 1 },
			failures: []string{`calm/a reaches "ducks" 1 times`}},
		{name: "should check the kinds of an environment alone",
			files: reachedFiles{"busy.kinds": "34\tstorks\n"}, ran: []string{"busy/a", "busy/b", "busy/c"},
			failures: []string{`busy.kinds reach "storks" 33 times together, and it requires 34`}},

		{name: "should fail for a run that reaches a kind that is required of it three times and has no row of it, as after a recount of another profile for a new kind",
			ran: []string{"busy/c"}, change: func(runs reachedRuns) { runs["busy/c"]["geese"] = 3 },
			failures: []string{`busy/c reaches "geese" 3 times, and `}},
		{name: "should pass for a run that reaches a kind that is required of it twice and has no row of it",
			change: func(runs reachedRuns) { runs["busy/c"]["geese"] = 2 }},
		{name: "should fail for a run that reaches a kind three times that is required of another profile alone",
			change:   func(runs reachedRuns) { runs["busy/c"]["ducks"] = 3 },
			failures: []string{`busy/c reaches "ducks" 3 times, and `}},
		{name: "should fail for a run without a file", files: reachedFiles{"calm/b.tsv": ""},
			failures: []string{`the run "calm/b" of TestFlock has no file of counts`}},
		{name: "should fail for a run without a row that requires something", files: reachedFiles{"calm/b.tsv": "2\t-\tgeese\n"},
			change:   func(runs reachedRuns) { runs["calm/b"]["gulls"], runs["busy/b"]["gulls"] = 1, 2 },
			failures: []string{`the run "calm/b" of TestFlock reaches no required kind three times`, `b.kinds reach "gulls" 1 times together in their files`}},
		{name: "should fail for a required kind that the files say is reached fewer than three times together",
			files: reachedFiles{"shared.kinds": "4\tgeese\n1\tauks\n"}, change: func(runs reachedRuns) { runs["busy/b"]["auks"] = 2 },
			failures: []string{`shared.kinds reach "auks" 0 times together in their files, and a kind that is required needs three: the runs reach it busy/b 2 times`}},
		{name: "should fail for a least number above a third of its count", files: reachedFiles{"calm/a.tsv": "9\t4\tducks\n4\t=\texcused: swan\n3\t1\tgeese\n"},
			failures: []string{`the least number 4 of "ducks", reached 9 times`}},
		{name: "should fail for a least number below a third of its count, as one lowered by hand is", files: reachedFiles{"calm/a.tsv": "9\t2\tducks\n4\t=\texcused: swan\n3\t1\tgeese\n"},
			failures: []string{`the least number 2 of "ducks", reached 9 times`}},
		{name: "should fail for a row that requires nothing of a kind that the run reached three times", files: reachedFiles{"calm/a.tsv": "9\t-\tducks\n4\t=\texcused: swan\n3\t1\tgeese\n"},
			failures: []string{`the least number 0 of "ducks", reached 9 times`}},
		{name: "should fail for a row of a kind that is neither required of the run nor exact", files: reachedFiles{"busy/c.tsv": "2\t-\tducks\n30\t10\tstorks\n"},
			failures: []string{`has a row of "ducks"`}},
		{name: "should fail for a row that is exact of a kind that is not", files: reachedFiles{"busy/c.tsv": "30\t=\tstorks\n"},
			failures: []string{`has a row of "storks" that is exact: true`}},

		{name: "should give an error for a file of kinds without a kind", files: reachedFiles{"a.kinds": "# None.\n"}, err: "holds no kind"},
		{name: "should give an error for a test without a file of kinds", files: reachedFiles{"shared.kinds": "", "a.kinds": "", "b.kinds": "", "busy.kinds": ""}, err: "holds no file of kinds"},
		{name: "should give an error for a required kind that is exact", files: reachedFiles{"a.kinds": "1\texcused: swan\n"}, err: "which is exact"},
		{name: "should give an error for a kind of all runs that is one of a profile too", files: reachedFiles{"a.kinds": "1\tgeese\n"}, err: "which shared.kinds holds for all runs"},
		{name: "should give an error for a kind without a least number", files: reachedFiles{"a.kinds": "ducks\n"}, err: "a.kinds:1: not a least number, a tab, and a kind"},
		{name: "should give an error for a least number of a kind of 0", files: reachedFiles{"a.kinds": "0\tducks\n"}, err: "is not 1 at least"},
		{name: "should give an error for a kind twice", files: reachedFiles{"a.kinds": "1\tducks\n1\tducks\n"}, err: "a.kinds:2: the kind \"ducks\" is there twice"},
		{name: "should give an error for a row that is not three fields", files: reachedFiles{"calm/a.tsv": "9\tducks\n"}, err: "a.tsv:1: not a count, a least number, and a kind"},
		{name: "should give an error for a least number of a row of 0", files: reachedFiles{"calm/a.tsv": "2\t0\tducks\n"}, err: "is not 1 at least"},
		{name: "should give an error for a row twice", files: reachedFiles{"calm/a.tsv": "9\t3\tducks\n9\t3\tducks\n"}, err: "is there twice"},
		{name: "should give an error for a run that the test does not have", change: func(runs reachedRuns) { runs["calm/d"] = map[string]int{} }, err: "are not some of those of TestFlock"},
		{name: "should give an error for no run", ran: []string{}, err: "are not some of those of TestFlock"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv(stmttest.RecountVariable, "")
			runs := flock()
			if test.change != nil {
				test.change(runs)
			}
			failures, err := reachedOf(t, flockFiles.with(test.files)).Check(some(runs, test.ran))
			if test.err != "" {
				is.True(t, err != nil && strings.Contains(err.Error(), test.err), err)
				return
			}
			is.NotError(t, err)
			failsWith(t, test.failures, failures)
		})
	}
}

// some gives the runs of the names, or all for nil.
func some(runs reachedRuns, names []string) reachedRuns {
	if names == nil {
		return runs
	}
	of := reachedRuns{}
	for _, name := range names {
		of[name] = runs[name]
	}
	return of
}

func TestReached_Check_recount(t *testing.T) {
	// kinds are the files of kinds of flockFiles alone.
	kinds := flockFiles.with(reachedFiles{"calm/a.tsv": "", "calm/b.tsv": "", "busy/a.tsv": "", "busy/b.tsv": "", "busy/c.tsv": ""})

	t.Run("should write a file for each run that the check then passes, with a row for each required kind that the run reaches and for each exact kind", func(t *testing.T) {
		t.Setenv(stmttest.RecountVariable, "1")
		r := reachedOf(t, kinds)
		failures, err := r.Check(flock())
		is.NotError(t, err)
		failsWith(t, nil, failures)
		const doc = " of TestFlock reaches: see stmttest.Reached. Written with S4QL_RECOUNT=1. Do not edit it by hand.\n"
		written := readReached(t, r)
		is.Equal(t, len(flockFiles), len(written))
		for _, run := range r.Runs {
			is.Equal(t, "# What "+run+doc+strings.TrimPrefix(flockFiles[run+".tsv"], "# Counts.\n"), written[run+".tsv"])
		}

		t.Setenv(stmttest.RecountVariable, "")
		for _, check := range []func() ([]string, error){func() ([]string, error) { return r.Check(flock()) }, r.Files} {
			failures, err = check()
			is.NotError(t, err)
			failsWith(t, nil, failures)
		}
	})

	t.Run("should write the files of the runs of one profile alone, and leave every other file as it is", func(t *testing.T) {
		t.Setenv(stmttest.RecountVariable, "1")
		r := reachedOf(t, flockFiles.with(reachedFiles{"calm/b.tsv": "2\t-\tgeese\n900\t300\tgulls\n"}))
		before := readReached(t, r)
		runs := some(flock(), []string{"calm/a", "busy/a"})
		runs["calm/a"]["ducks"] = 21
		failures, err := r.Check(runs)
		is.NotError(t, err)
		failsWith(t, nil, failures)
		after := readReached(t, r)
		is.True(t, strings.Contains(after["calm/a.tsv"], "\n21\t7\tducks\n"), after["calm/a.tsv"])
		for _, name := range []string{"calm/a.tsv", "busy/a.tsv"} {
			is.True(t, before[name] != after[name])
			delete(before, name)
			delete(after, name)
		}
		is.Equal(t, len(before), len(after))
		for name, text := range before {
			is.Equal(t, text, after[name])
		}
	})

	t.Run("should write nothing for one profile whose fall takes a total of all runs below its least number, with the counts of the others from their files", func(t *testing.T) {
		t.Setenv(stmttest.RecountVariable, "1")
		// The files of the other runs have 3 geese: 2 of calm/b, and 1 of busy/b.
		r := reachedOf(t, flockFiles)
		runs := some(flock(), []string{"calm/a", "busy/a"})
		runs["busy/a"]["ducks"] = 4
		runs["calm/a"]["geese"], runs["busy/a"]["geese"] = 0, 1
		failures, err := r.Check(runs)
		is.NotError(t, err)
		failsWith(t, nil, failures)

		r = reachedOf(t, flockFiles)
		before := readReached(t, r)
		runs["busy/a"]["geese"] = 0
		failures, err = r.Check(runs)
		is.NotError(t, err)
		failsWith(t, []string{`shared.kinds reach "geese" 3 times together, and it requires 4 of them: the runs reach it calm/b 2, busy/b 1 times`, "no file of counts of TestFlock is written"}, failures)
		is.Equal(t, len(before), len(readReached(t, r)))
		for name, text := range readReached(t, r) {
			is.Equal(t, before[name], text)
		}
	})

	t.Run("should write nothing for a required kind that the runs reach fewer than three times together, and for a run of which nothing would be required", func(t *testing.T) {
		t.Setenv(stmttest.RecountVariable, "1")
		r := reachedOf(t, kinds.with(reachedFiles{"shared.kinds": "4\tgeese\n1\tauks\n"}))
		runs := flock()
		runs["busy/b"]["auks"] = 2
		runs["calm/b"]["gulls"], runs["busy/b"]["gulls"] = 1, 3
		failures, err := r.Check(runs)
		is.NotError(t, err)
		failsWith(t, []string{`the run "calm/b" of TestFlock reaches no required kind three times`, `reach "auks" 2 times together`, "no file of counts of TestFlock is written"}, failures)
		is.Equal(t, 4, len(readReached(t, r)))
	})

	t.Run("should write nothing for a profile that reaches a kind three times that is required of another alone", func(t *testing.T) {
		t.Setenv(stmttest.RecountVariable, "1")
		r := reachedOf(t, flockFiles)
		failures, err := r.Check(reachedRuns{"busy/c": {"storks": 30, "ducks": 3}})
		is.NotError(t, err)
		failsWith(t, []string{`a.kinds requires it of other runs alone: move its line to shared.kinds`, "no file of counts of TestFlock is written"}, failures)
	})

	t.Run("should give an error for a kind with a line break", func(t *testing.T) {
		t.Setenv(stmttest.RecountVariable, "1")
		runs := flock()
		runs["busy/b"]["a\nb"] = 1
		_, err := reachedOf(t, kinds).Check(runs)
		is.True(t, err != nil && strings.Contains(err.Error(), "has a tab or a line break"), err)
	})
}

// recorder is a test that keeps its failures.
type recorder struct {
	testing.TB
	failures []string
}

func (r *recorder) Error(args ...any) { r.failures = append(r.failures, fmt.Sprint(args...)) }

func (r *recorder) Errorf(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

func (r *recorder) Failed() bool { return len(r.failures) > 0 }

func TestReached_Test(t *testing.T) {
	t.Run("should write nothing for a test that has failed", func(t *testing.T) {
		t.Setenv(stmttest.RecountVariable, "1")
		r := reachedOf(t, flockFiles)
		runs := flock()
		runs["calm/a"]["geese"] = 900
		failed := &recorder{TB: t}
		failed.Error("another check")
		r.Test(failed, runs, false)
		failsWith(t, []string{"another check", "no file of counts of TestFlock is written"}, failed.failures)
		is.Equal(t, flockFiles["calm/a.tsv"], readReached(t, r)["calm/a.tsv"])

		passed := &recorder{TB: t}
		r.Test(passed, runs, false)
		failsWith(t, nil, passed.failures)
		is.True(t, strings.Contains(readReached(t, r)["calm/a.tsv"], "900\t300\tgeese"))
	})
}

func TestReached_Least(t *testing.T) {
	t.Run("should check the least numbers and no exact kind, and write nothing with S4QL_RECOUNT=1", func(t *testing.T) {
		t.Setenv(stmttest.RecountVariable, "1")
		r := reachedOf(t, flockFiles)
		runs := flock()
		runs["calm/a"]["excused: swan"], runs["busy/b"]["excused: swan"] = 17, 2
		failures, err := r.Least(runs)
		is.NotError(t, err)
		failsWith(t, nil, failures)
		runs["busy/a"]["geese"], runs["calm/a"]["ducks"], runs["busy/a"]["ducks"] = 1, 3, 0
		failures, err = r.Least(runs)
		is.NotError(t, err)
		failsWith(t, []string{`busy/a reaches "geese" 1 times`}, failures)
		written := readReached(t, r)
		is.Equal(t, len(flockFiles), len(written))
		for name, text := range flockFiles {
			is.Equal(t, text, written[name])
		}
	})
}

func TestReached_Files(t *testing.T) {
	tests := []struct {
		name     string
		files    reachedFiles
		failures []string
	}{
		{name: "should pass for a file of each run whose counts satisfy the kinds"},
		{name: "should fail for a run without a file", files: reachedFiles{"busy/c.tsv": ""}, failures: []string{`the run "busy/c" of TestFlock has no file of counts`}},
		{name: "should fail for the files of a run that the test does not have", files: reachedFiles{"busy/dodo.tsv": "3\t1\tgeese\n", "dodo.kinds": "1\teggs\n", "calm/c.tsv": "3\t1\tgeese\n"},
			failures: []string{"busy/dodo.tsv is of no run of TestFlock", "calm/c.tsv is of no run", "dodo.kinds is of no run"}},
		{name: "should fail for a file that is none of counts or kinds", files: reachedFiles{"calm.tsv": "x", "notes.md": "x"}, failures: []string{"calm.tsv is of no run", "notes.md is of no run"}},
		{name: "should fail for a total below its least number, as after two changes that each lower a part of it", files: reachedFiles{"calm/a.tsv": "9\t3\tducks\n4\t=\texcused: swan\n", "busy/a.tsv": "4\t1\tducks\n"},
			failures: []string{`shared.kinds reach "geese" 3 times together, and it requires 4`}},
		{name: "should fail for a row that was changed by hand", files: reachedFiles{"calm/b.tsv": "2\t-\tgeese\n5\t2\tgulls\n"}, failures: []string{`the least number 2 of "gulls", reached 5 times`}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			failures, err := reachedOf(t, flockFiles.with(test.files)).Files()
			is.NotError(t, err)
			failsWith(t, test.failures, failures)
		})
	}
}
