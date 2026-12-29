package stmttest_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/testshard"
)

// fatal is a test that records its failure in place of ending.
type fatal struct {
	testing.TB
	message string
}

func (f *fatal) Fatalf(format string, args ...any) {
	f.message = fmt.Sprintf(format, args...)
	panic(f)
}

func TestMergedRuns(t *testing.T) {
	// save what n shards of the test reach, of which each profile reaches a kind once and one more by its place.
	save := func(t *testing.T, n int) string {
		t.Helper()
		dir := t.TempDir()
		t.Setenv(stmttest.SaveVariable, dir)
		for i := 1; i <= n; i++ {
			shard, err := testshard.Parse(fmt.Sprintf("%v/%v", i, n))
			is.NotError(t, err)
			var share []*stmttest.Profile
			runs := map[string]map[string]int{}
			for k, p := range stmttest.Profiles {
				if k%n == i-1 {
					share = append(share, p)
					runs[p.Name] = map[string]int{"insert ok": 1}
					runs["hammer/"+p.Name] = map[string]int{"insert ok": k}
				}
			}
			stmttest.SaveRuns(t, shard, share, runs)
		}
		return dir
	}
	merge := func(t *testing.T, dir, shard string) (runs map[string]map[string]int, message string) {
		t.Helper()
		t.Setenv("S4QL_TEST_SHARD", shard)
		t.Setenv(stmttest.MergeVariable, dir)
		f := &fatal{TB: t}
		defer func() {
			if r := recover(); r != nil {
				is.True(t, r == any(f), fmt.Sprint(r))
				message = f.message
			}
		}()
		runs, ok := stmttest.MergedRuns(f)
		is.True(t, ok)
		return runs, ""
	}

	t.Run("should give what the shards reached together", func(t *testing.T) {
		runs, message := merge(t, save(t, 3), "")
		is.Equal(t, "", message)
		is.Equal(t, 2*len(stmttest.Profiles), len(runs))
		for k, p := range stmttest.Profiles {
			is.Equal(t, 1, runs[p.Name]["insert ok"])
			is.Equal(t, k, runs["hammer/"+p.Name]["insert ok"])
		}
	})

	t.Run("should fail in a shard, which would check its own profiles alone", func(t *testing.T) {
		_, message := merge(t, save(t, 3), "1/3")
		is.True(t, message != "")
	})

	for _, variable := range []string{stmttest.ProfilesVariable, stmttest.RecountVariable} {
		t.Run("should fail with "+variable, func(t *testing.T) {
			dir := save(t, 3)
			t.Setenv(variable, "1")
			_, message := merge(t, dir, "")
			is.True(t, message != "")
		})
	}

	t.Run("should give nothing without the variable", func(t *testing.T) {
		t.Setenv(stmttest.MergeVariable, "")
		_, ok := stmttest.MergedRuns(t)
		is.True(t, !ok)
	})

	file := func(t *testing.T, dir string, shard int) string {
		t.Helper()
		paths, err := filepath.Glob(filepath.Join(dir, fmt.Sprintf("*-%v-of-3.json", shard)))
		is.NotError(t, err)
		is.Equal(t, 1, len(paths))
		return paths[0]
	}
	for name, change := range map[string]func(t *testing.T, dir string){
		"a shard is missing": func(t *testing.T, dir string) {
			t.Helper()
			is.NotError(t, os.Remove(file(t, dir, 3)))
		},
		"a shard is there twice": func(t *testing.T, dir string) {
			t.Helper()
			b, err := os.ReadFile(file(t, dir, 1))
			is.NotError(t, err)
			is.NotError(t, os.WriteFile(file(t, dir, 2), b, 0o644))
		},
		"a shard has no text": func(t *testing.T, dir string) {
			t.Helper()
			is.NotError(t, os.WriteFile(file(t, dir, 2), nil, 0o644))
		},
		"there is none": func(t *testing.T, dir string) {
			t.Helper()
			for i := 1; i <= 3; i++ {
				is.NotError(t, os.Remove(file(t, dir, i)))
			}
		},
	} {
		t.Run("should fail if "+name, func(t *testing.T) {
			dir := save(t, 3)
			change(t, dir)
			_, message := merge(t, dir, "")
			is.True(t, message != "")
		})
	}
}

func TestSaveRuns(t *testing.T) {
	t.Run("should write nothing without the variable", func(t *testing.T) {
		t.Chdir(t.TempDir())
		t.Setenv(stmttest.SaveVariable, "")
		stmttest.SaveRuns(t, testshard.Shard{}, stmttest.Profiles, map[string]map[string]int{})
		entries, err := os.ReadDir(".")
		is.NotError(t, err)
		is.Equal(t, 0, len(entries))
	})
}
