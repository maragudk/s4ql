package main

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
