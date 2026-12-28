package bench

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"maragu.dev/is"
)

// sampleResult whose one operation takes ratio times as long as SQLite, give or take a little.
func sampleResult(commit string, ratio float64) Result {
	s4, lite := &Times{P50: new(ratio * 2000)}, &Times{P50: new(2000.0)}
	var ratios []float64
	for i := range 8 {
		s4.Mean = append(s4.Mean, ratio*2000+float64(i))
		lite.Mean = append(lite.Mean, 2000)
		ratios = append(ratios, ratio+float64(i)/2000)
	}
	one := OperationResult{
		Name: "o", Weight: 1, Count: 5, Counts: Counts{Statements: 5, RowsRead: 50, Commits: 5, CommitBytes: 500, StoreBytes: 900},
		Samples: 40, S4QL: s4, SQLite: lite, Ratio: ratios,
	}
	total := one
	total.Name = "total"
	return Result{
		Commit: commit, Started: time.Date(2026, 12, 28, 9, 30, 0, 0, time.UTC), Machine: Machine{CPU: "a CPU", Cores: 4, System: "an OS 1", Arch: "arm64"},
		Go: "go1", SQLite: "3", Scale: ScaleSmall, Seed: 1, Repetitions: 8, LoadAverage: 0.5, MaxLoad: 1.5,
		Workloads: []WorkloadResult{{Name: "w", Work: "abc", Rows: 10, Operations: 5, Total: total, Results: []OperationResult{one}}},
	}
}

func TestResult_Write(t *testing.T) {
	t.Run("should write files that are named by the date, the commit, and the scale, and never overwrite one", func(t *testing.T) {
		dir := t.TempDir()
		first, second := sampleResult("0123456789abcdef", 2), sampleResult("0123456789abcdef", 3)
		path, err := first.Write(dir)
		is.NotError(t, err)
		is.Equal(t, filepath.Join(dir, "2026-12-28-01234567-small.json"), path)
		path2, err := second.Write(dir)
		is.NotError(t, err)
		is.Equal(t, filepath.Join(dir, "2026-12-28-01234567-small-2.json"), path2)

		for p, want := range map[string]Result{path: first, path2: second} {
			got, err := ReadResult(p)
			is.NotError(t, err)
			is.True(t, reflect.DeepEqual(want, got), "another result came back")
			_, err = os.Stat(strings.TrimSuffix(p, ".json") + ".txt")
			is.NotError(t, err)
		}
	})

	t.Run("should not overwrite a table whose JSON file is gone, nor the other way around", func(t *testing.T) {
		dir := t.TempDir()
		is.NotError(t, os.WriteFile(filepath.Join(dir, "2026-12-28-01234567-small.txt"), []byte("mine"), 0o644))
		is.NotError(t, os.WriteFile(filepath.Join(dir, "2026-12-28-01234567-small-2.json"), []byte("mine"), 0o644))
		path, err := sampleResult("0123456789abcdef", 2).Write(dir)
		is.NotError(t, err)
		is.Equal(t, filepath.Join(dir, "2026-12-28-01234567-small-3.json"), path)
		entries, err := os.ReadDir(dir)
		is.NotError(t, err)
		is.Equal(t, 4, len(entries))
		mine, err := os.ReadFile(filepath.Join(dir, "2026-12-28-01234567-small.txt"))
		is.NotError(t, err)
		is.Equal(t, "mine", string(mine))
	})
}

func TestResult_WriteTable(t *testing.T) {
	t.Run("should warn at the top if the machine was busy", func(t *testing.T) {
		r := sampleResult("0123456789abcdef", 2)
		var quiet, busy strings.Builder
		is.NotError(t, r.WriteTable(&quiet))
		is.True(t, !strings.Contains(quiet.String(), "WARNING"))
		is.True(t, strings.Contains(quiet.String(), "s4ql 01234567"))

		r.LoadAverage = 1.6
		is.NotError(t, r.WriteTable(&busy))
		is.True(t, strings.HasPrefix(busy.String(), "WARNING"))
	})

	t.Run("should warn of work that began during the run, and not of the run itself", func(t *testing.T) {
		r := sampleResult("0123456789abcdef", 2)
		r.LoadAverageEnd = 3
		is.Equal(t, "", r.LoadWarning())
		r.LoadAverageEnd = 4
		is.True(t, strings.Contains(r.LoadWarning(), "4.00 at the end"))
	})
}
