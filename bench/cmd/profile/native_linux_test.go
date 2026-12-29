//go:build cgo && (amd64 || arm64)

package main

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/pprof/profile"
	_ "github.com/mattn/go-sqlite3" // the driver sqlite3
	"maragu.dev/is"
)

func TestFramesOfC(t *testing.T) {
	t.Run("should show the functions of SQLite between those of Go and the labels", func(t *testing.T) {
		// A program of go test has no symbols, so this builds the command.
		program := filepath.Join(t.TempDir(), "profile")
		out, err := exec.CommandContext(t.Context(), "go", "build", "-buildvcs=false", "-o", program, ".").CombinedOutput()
		is.NotError(t, err, string(out))

		// A profile can miss any piece of work, so this goes on until one shows the frames for both.
		missing := map[string]bool{"s4ql": true, "SQLite": true}
		for len(missing) > 0 {
			dir := t.TempDir()
			out, err := exec.CommandContext(t.Context(), program, "run", "-out", dir, "-dir", t.TempDir(), "-one", "-kinds", "cpu", "-workloads", "aggregates", "-scale", "tiny", "-repetitions", "5").CombinedOutput()
			is.NotError(t, err, string(out))
			f, err := os.Open(filepath.Join(dir, "aggregates-cpu.pprof"))
			is.NotError(t, err)
			p, err := profile.Parse(f)
			is.NotError(t, err)
			is.NotError(t, f.Close())
			for _, s := range p.Sample {
				frames := framesOf(s)
				if groupOf(frames) == groupC &&
					slices.ContainsFunc(frames, func(f frame) bool { return f.c && f.function == "sqlite3VdbeExec" }) &&
					slices.ContainsFunc(frames, func(f frame) bool {
						return strings.HasPrefix(f.function, "database/sql.") || strings.HasPrefix(f.function, module+".")
					}) {
					delete(missing, label(s, "engine"))
				}
			}
		}
	})
}

func TestFileCalls(t *testing.T) {
	t.Run("should count the calls of SQLite to the file system while it is on", func(t *testing.T) {
		db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "coats.db"))
		is.NotError(t, err)
		defer func() { is.NotError(t, db.Close()) }()
		calls := func() (c fileCounts) {
			before := fileCalls()
			_, err := db.ExecContext(t.Context(), "create table coats_"+t.Name()[:4]+" (hook int)")
			is.NotError(t, err)
			_, err = db.ExecContext(t.Context(), "drop table coats_"+t.Name()[:4])
			is.NotError(t, err)
			c.add(before, fileCalls())
			return c
		}

		is.Equal(t, fileCounts{}, calls())
		countFiles(true)
		defer countFiles(false)
		c := calls()
		for _, kind := range []string{"fsync", "write", "lock"} {
			i := slices.Index(fileKinds[:], kind)
			is.True(t, c[i].Calls > 0 && c[i].Time > 0, kind)
		}
	})
}
