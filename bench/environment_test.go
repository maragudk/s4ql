package bench

import (
	"os"
	"path/filepath"
	"runtime/debug"
	"testing"

	sqlite3 "github.com/mattn/go-sqlite3"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sqlite"
)

func TestCommit(t *testing.T) {
	t.Run("should give the commit of a clean tree, and refuse one with changes, but for new results", func(t *testing.T) {
		// The git configuration of the machine, such as hooks, stays out of the repository.
		t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
		t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
		repo := t.TempDir()
		git := func(args ...string) string {
			t.Helper()
			out, err := output(t.Context(), "git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
			is.NotError(t, err)
			return out
		}
		write := func(name string) {
			t.Helper()
			path := filepath.Join(repo, name)
			is.NotError(t, os.MkdirAll(filepath.Dir(path), 0o755))
			is.NotError(t, os.WriteFile(path, []byte(t.Name()), 0o644))
		}
		git("init", "-q")
		write("bench/a.go")
		git("add", ".")
		git("commit", "-q", "-m", "one")
		t.Chdir(filepath.Join(repo, "bench"))

		write("bench/results/r.json")
		commit, err := Commit(t.Context())
		is.NotError(t, err)
		is.Equal(t, git("rev-parse", "HEAD"), commit)

		write("new.go")
		_, err = Commit(t.Context())
		is.Error(t, ErrDirty, err)

		is.NotError(t, os.Remove(filepath.Join(repo, "new.go")))
		is.NotError(t, os.WriteFile(filepath.Join(repo, "bench", "a.go"), []byte("changed"), 0o644))
		_, err = Commit(t.Context())
		is.Error(t, ErrDirty, err)
	})
}

func TestBuiltAt(t *testing.T) {
	t.Run("should fail only for a program that says it was built from another commit", func(t *testing.T) {
		info := &debug.BuildInfo{Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "aaa"}}}
		is.NotError(t, builtAt("aaa", info))
		is.NotError(t, builtAt("aaa", nil))
		is.NotError(t, builtAt("aaa", &debug.BuildInfo{}))
		is.True(t, builtAt("bbb", info) != nil)
	})
}

func TestSQLiteVersion(t *testing.T) {
	t.Run("should be the source code of the SQLite that s4ql pins", func(t *testing.T) {
		is.Equal(t, sqlite.Version(), SQLiteVersion())
		_, _, source := sqlite3.Version()
		is.Equal(t, sqlite.SourceID(), source)
	})
}

func TestThisMachine(t *testing.T) {
	t.Run("should describe the machine and its load", func(t *testing.T) {
		m, err := ThisMachine(t.Context())
		is.NotError(t, err)
		is.True(t, m.CPU != "" && m.System != "" && m.Arch != "" && m.Cores > 0)
		load, err := LoadAverage(t.Context())
		is.NotError(t, err)
		is.True(t, load >= 0)
	})
}
