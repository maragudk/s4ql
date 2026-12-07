package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"maragu.dev/is"
)

func TestCheckFingerprint(t *testing.T) {
	newRoot := func(t *testing.T) string {
		t.Helper()
		root := t.TempDir()
		files := map[string]string{
			"go.mod":                     "module example.com/mod\n\ngo 1.24\n",
			"go.sum":                     "",
			"root.go":                    "package mod\n\nfunc Value() int { return 1 }\n",
			"root_test.go":               "package mod\n\nimport \"testing\"\n\nfunc TestValue(t *testing.T) {}\n",
			"README.md":                  "# mod\n",
			"internal/pkg/p.go":          "package pkg\n\nfunc Helper() int { return 2 }\n",
			"internal/sql/mutation/m.go": "package main\n",
		}
		for name, content := range files {
			path := filepath.Join(root, name)
			is.NotError(t, os.MkdirAll(filepath.Dir(path), 0o755))
			is.NotError(t, os.WriteFile(path, []byte(content), 0o644))
		}
		return root
	}

	t.Run("should record a fingerprint and accept a repeat run on the same tree", func(t *testing.T) {
		root, out := newRoot(t), t.TempDir()
		is.NotError(t, checkFingerprint(root, out))

		first, err := os.ReadFile(filepath.Join(out, "fingerprint"))
		is.NotError(t, err)
		is.True(t, strings.TrimSpace(string(first)) != "")

		is.NotError(t, checkFingerprint(root, out))
		second, err := os.ReadFile(filepath.Join(out, "fingerprint"))
		is.NotError(t, err)
		is.Equal(t, string(first), string(second))
	})

	t.Run("should refuse an output directory after a root .go file changes", func(t *testing.T) {
		root, out := newRoot(t), t.TempDir()
		is.NotError(t, checkFingerprint(root, out))
		before, err := os.ReadFile(filepath.Join(out, "fingerprint"))
		is.NotError(t, err)

		is.NotError(t, os.WriteFile(filepath.Join(root, "root.go"), []byte("package mod\n\nfunc Value() int { return 2 }\n"), 0o644))

		err = checkFingerprint(root, out)
		is.True(t, err != nil && strings.Contains(err.Error(), "other code"), "error: "+errString(err))

		fresh := t.TempDir()
		is.NotError(t, checkFingerprint(root, fresh))
		after, err := os.ReadFile(filepath.Join(fresh, "fingerprint"))
		is.NotError(t, err)
		is.True(t, string(before) != string(after), "fingerprint did not change after editing root.go")
	})

	t.Run("should refuse an output directory after a root _test.go file changes", func(t *testing.T) {
		root, out := newRoot(t), t.TempDir()
		is.NotError(t, checkFingerprint(root, out))

		is.NotError(t, os.WriteFile(filepath.Join(root, "root_test.go"), []byte("package mod\n\nimport \"testing\"\n\nfunc TestValue(t *testing.T) { _ = Value() }\n"), 0o644))

		err := checkFingerprint(root, out)
		is.True(t, err != nil && strings.Contains(err.Error(), "other code"), "error: "+errString(err))
	})

	t.Run("should refuse an output directory after a root .go file is added or removed", func(t *testing.T) {
		root, out := newRoot(t), t.TempDir()
		is.NotError(t, checkFingerprint(root, out))

		extra := filepath.Join(root, "extra.go")
		is.NotError(t, os.WriteFile(extra, []byte("package mod\n"), 0o644))
		err := checkFingerprint(root, out)
		is.True(t, err != nil && strings.Contains(err.Error(), "other code"), "error: "+errString(err))

		is.NotError(t, os.Remove(extra))
		is.NotError(t, checkFingerprint(root, out))

		is.NotError(t, os.Remove(filepath.Join(root, "root.go")))
		err = checkFingerprint(root, out)
		is.True(t, err != nil && strings.Contains(err.Error(), "other code"), "error: "+errString(err))
	})

	t.Run("should refuse merging a shard built before a root .go file changed", func(t *testing.T) {
		root := newRoot(t)
		shards, out := t.TempDir(), t.TempDir()
		shard := filepath.Join(shards, "shard-1")
		is.NotError(t, os.MkdirAll(shard, 0o755))
		is.NotError(t, checkFingerprint(root, shard))

		line, err := json.Marshal(result{Key: "a", Status: statusKilled})
		is.NotError(t, err)
		is.NotError(t, os.WriteFile(filepath.Join(shard, "results.jsonl"), append(line, '\n'), 0o644))

		is.NotError(t, os.WriteFile(filepath.Join(root, "root.go"), []byte("package mod\n\nfunc Value() int { return 99 }\n"), 0o644))
		is.NotError(t, checkFingerprint(root, out))

		err = mergeShards(out, filepath.Join(shards, "*"), []mutant{{Key: "a"}})
		is.True(t, err != nil && strings.Contains(err.Error(), "other code"), "error: "+errString(err))
	})

	t.Run("should ignore non-.go files, .go directories at the root, and internal/sql/mutation", func(t *testing.T) {
		root, out := newRoot(t), t.TempDir()
		is.NotError(t, checkFingerprint(root, out))

		is.NotError(t, os.WriteFile(filepath.Join(root, "README.md"), []byte("# updated\n"), 0o644))
		is.NotError(t, os.WriteFile(filepath.Join(root, "notes.txt"), []byte("ignore me\n"), 0o644))
		is.NotError(t, os.MkdirAll(filepath.Join(root, "dir.go"), 0o755))
		is.NotError(t, os.WriteFile(filepath.Join(root, "dir.go", "nested.go"), []byte("package nested\n"), 0o644))
		is.NotError(t, os.WriteFile(filepath.Join(root, "internal", "sql", "mutation", "m.go"), []byte("package main\n// edited\n"), 0o644))

		is.NotError(t, checkFingerprint(root, out))
	})

	t.Run("should refuse an output directory after a file under internal or go.mod changes", func(t *testing.T) {
		root, out := newRoot(t), t.TempDir()
		is.NotError(t, checkFingerprint(root, out))

		is.NotError(t, os.WriteFile(filepath.Join(root, "internal", "pkg", "p.go"), []byte("package pkg\n\nfunc Helper() int { return 3 }\n"), 0o644))
		err := checkFingerprint(root, out)
		is.True(t, err != nil && strings.Contains(err.Error(), "other code"), "error: "+errString(err))

		root2, out2 := newRoot(t), t.TempDir()
		is.NotError(t, checkFingerprint(root2, out2))
		is.NotError(t, os.WriteFile(filepath.Join(root2, "go.mod"), []byte("module example.com/mod\n\ngo 1.25\n"), 0o644))
		err = checkFingerprint(root2, out2)
		is.True(t, err != nil && strings.Contains(err.Error(), "other code"), "error: "+errString(err))
	})
}

func TestParsePkgs(t *testing.T) {
	t.Run("should clean relative paths, trailing slashes, whitespace, and duplicates", func(t *testing.T) {
		got, err := parsePkgs(" ./internal/sql/parser , internal/sql/parser/ , ./ , . ")
		is.NotError(t, err)
		is.EqualSlice(t, []string{"internal/sql/parser", "."}, got)
	})

	t.Run("should expand all to listedPkgs", func(t *testing.T) {
		got, err := parsePkgs(" all ")
		is.NotError(t, err)
		is.EqualSlice(t, listedPkgs, got)
	})

	t.Run("should refuse empty package lists", func(t *testing.T) {
		for _, raw := range []string{"", " , "} {
			_, err := parsePkgs(raw)
			is.True(t, err != nil, "expected error for "+raw)
		}
	})
}

func TestValidateFlags(t *testing.T) {
	t.Run("should accept valid boundary values", func(t *testing.T) {
		is.NotError(t, validateFlags(1, 0.1, 0, 0))
		is.NotError(t, validateFlags(4, 20, time.Minute, 4<<30))
	})

	tests := []struct {
		name    string
		jobs    int
		factor  float64
		minTime time.Duration
		memory  int64
	}{
		{name: "zero jobs", jobs: 0, factor: 1},
		{name: "negative jobs", jobs: -2, factor: 1},
		{name: "zero factor", jobs: 1, factor: 0},
		{name: "negative factor", jobs: 1, factor: -1},
		{name: "NaN factor", jobs: 1, factor: math.NaN()},
		{name: "Inf factor", jobs: 1, factor: math.Inf(1)},
		{name: "negative min-time", jobs: 1, factor: 1, minTime: -time.Second},
		{name: "negative memory", jobs: 1, factor: 1, memory: -1},
	}
	for _, test := range tests {
		t.Run("should refuse "+test.name, func(t *testing.T) {
			err := validateFlags(test.jobs, test.factor, test.minTime, test.memory)
			is.True(t, err != nil, "expected error for "+test.name)
		})
	}
}

func TestRunMutants(t *testing.T) {
	t.Run("should cancel in-flight workers and wait for them on statusError", func(t *testing.T) {
		todo := []mutant{{Key: "block"}, {Key: "fail"}, {Key: "never"}}
		started := make(chan struct{})
		var active atomic.Int32
		var canceled atomic.Bool

		err := runMutants(t.Context(), todo, 2, t.TempDir(), func(ctx context.Context, m mutant, _ string) result {
			active.Add(1)
			defer active.Add(-1)
			if m.Key == "block" {
				close(started)
				<-ctx.Done()
				canceled.Store(true)
				return result{Key: m.Key, Status: statusKilled}
			}
			if m.Key == "fail" {
				<-started
				return result{Key: m.Key, Status: statusError, Detail: "boom"}
			}
			return result{Key: m.Key, Status: statusKilled}
		}, func(result) error {
			return nil
		})

		is.True(t, err != nil && strings.Contains(err.Error(), "boom"), "error: "+errString(err))
		is.True(t, canceled.Load(), "in-flight worker was not canceled")
		is.Equal(t, int32(0), active.Load())
	})

	t.Run("should cancel in-flight workers and wait for them on callback error", func(t *testing.T) {
		todo := []mutant{{Key: "block"}, {Key: "ok"}}
		started := make(chan struct{})
		var active atomic.Int32
		var canceled atomic.Bool
		wantErr := errors.New("disk full")

		err := runMutants(t.Context(), todo, 2, t.TempDir(), func(ctx context.Context, m mutant, _ string) result {
			active.Add(1)
			defer active.Add(-1)
			if m.Key == "block" {
				close(started)
				<-ctx.Done()
				canceled.Store(true)
				return result{Key: m.Key, Status: statusKilled}
			}
			<-started
			return result{Key: m.Key, Status: statusKilled}
		}, func(result) error {
			return wantErr
		})

		is.Error(t, wantErr, err)
		is.True(t, canceled.Load(), "in-flight worker was not canceled")
		is.Equal(t, int32(0), active.Load())
	})
}
