package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/pprof/profile"
	"maragu.dev/is"
)

func TestShareOf(t *testing.T) {
	const internal = "maragu.dev/s4ql/internal/"
	dir := t.TempDir()
	p := &profile.Profile{SampleType: []*profile.ValueType{{Type: "samples", Unit: "count"}, {Type: "cpu", Unit: "nanoseconds"}}, PeriodType: &profile.ValueType{}}
	functions := map[string]*profile.Location{}
	add := func(engine, operation string, value int64, stack ...string) {
		s := &profile.Sample{Value: []int64{1, value}, Label: map[string][]string{"engine": {engine}, "operation": {operation}}}
		for _, name := range stack {
			if functions[name] == nil {
				id := uint64(len(functions) + 1)
				f := &profile.Function{ID: id, Name: name}
				functions[name] = &profile.Location{ID: id, Line: []profile.Line{{Function: f}}}
				p.Function, p.Location = append(p.Function, f), append(p.Location, functions[name])
			}
			s.Location = append(s.Location, functions[name])
		}
		p.Sample = append(p.Sample, s)
	}
	add("s4ql", "cloakroom/find", 30, "runtime.mallocgc", internal+"engine.build.node", internal+"engine.buildQuery")
	add("s4ql", "cloakroom/find", 70, internal+"engine.(*scan).rows")
	add("s4ql", "cloakroom/find", 900, "net/http.(*Client).Do", internal+"store/s3store.(*Store).Put")
	add("s4ql", "cloakroom/move", 50, internal+"core.(*Tx).Commit")
	add("SQLite", "cloakroom/find", 10, "runtime.mallocgc")
	add("", "", 10, "runtime.mallocgc")
	file, err := os.Create(filepath.Join(dir, "cloakroom-cpu.pprof"))
	is.NotError(t, err)
	is.NotError(t, p.Write(file))
	is.NotError(t, file.Close())

	run := func(args ...string) string {
		var out strings.Builder
		is.NotError(t, start(t.Context(), append([]string{"share", "-out", dir}, args...), &out))
		return strings.Join(strings.Fields(out.String()), " ")
	}

	t.Run("should count a sample once for each column, by the time without the store", func(t *testing.T) {
		is.Equal(t, "names allocate cloakroom/find 30.0 30.0 cloakroom/move . .", run("names=^engine.build", "allocate=mallocgc$"))
	})

	t.Run("should count a function only below a caller where one is given", func(t *testing.T) {
		is.Equal(t, "names all cloakroom/find 30.0 100.0 cloakroom/move . 100.0", run("names=mallocgc$|rows$<^engine.buildQuery$", "all=."))
		is.Equal(t, "names all cloakroom/find . 100.0 cloakroom/move . 100.0", run("names=buildQuery$<^engine.buildQuery$", "all=."))
	})

	t.Run("should leave out the operations below the least share", func(t *testing.T) {
		is.Equal(t, "names cloakroom/find 30.0", run("-least", "5", "names=^engine.build"))
	})

	t.Run("should take the engine", func(t *testing.T) {
		is.Equal(t, "mallocgc cloakroom/find 100.0", run("-engine", "SQLite", "mallocgc"))
	})

	t.Run("should refuse wrong arguments, and a directory without profiles", func(t *testing.T) {
		for _, args := range [][]string{
			{"-out", dir},
			{"-out", dir, "-kind", "wait", "a"},
			{"-out", dir, "-engine", "a", "a"},
			{"-out", dir, "a=("},
			{"-out", dir, "a=b<("},
			{"-out", t.TempDir(), "a"},
		} {
			is.True(t, start(t.Context(), append([]string{"share"}, args...), io.Discard) != nil, strings.Join(args, " "))
		}
	})
}
