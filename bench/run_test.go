package bench

import (
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"iter"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql"
	"maragu.dev/s4ql/internal/store/s3test"
)

var update = flag.Bool("update", false, "write the counts of the workloads into testdata/counts.json")

// stopped is a clock that stands still, for a run that measures nothing.
func stopped() time.Duration { return 0 }

// ticking gives a clock that is a microsecond later at each reading, so that a run measures the same
// times on every machine: the number of readings.
func ticking() func() time.Duration {
	var now atomic.Int64
	return func() time.Duration { return time.Duration(now.Add(1)) * time.Microsecond }
}

func TestRun(t *testing.T) {
	t.Run("should get the answers of SQLite from s4ql in every workload, with the counts of testdata/counts.json", func(t *testing.T) {
		results, err := Run(t.Context(), Options{Scale: ScaleTiny, Seed: 1, Dir: t.TempDir(), Clock: stopped})
		is.NotError(t, err)
		is.Equal(t, len(workloads), len(results))
		for i := range results {
			// The arithmetic of reals can differ between machines, and with it the digest.
			is.Equal(t, 16, len(results[i].Work))
			results[i].Work = ""
			of := []*OperationResult{&results[i].Total}
			for j := range results[i].Results {
				of = append(of, &results[i].Results[j])
			}
			for _, o := range of {
				is.True(t, o.Count > 0, results[i].Name+"/"+o.Name+" never ran")
				is.True(t, o.S4QL == nil && o.SQLite == nil && o.Samples == 0, "times without a repetition")
				is.Equal(t, o.Counts.Commits > 0, o.Counts.CommitBytes > 0)
				is.Equal(t, 2*o.Counts.Commits, o.Counts.StoreRequests, results[i].Name+"/"+o.Name)
				// The bytes vary with the time of the commit.
				o.Counts.CommitBytes, o.Counts.StoreBytes = 0, 0
			}
		}

		got, err := json.Marshal(results, jsontext.WithIndent("  "))
		is.NotError(t, err)
		path := filepath.Join("testdata", "counts.json")
		if *update {
			is.NotError(t, os.WriteFile(path, append(got, '\n'), 0o644))
		}
		want, err := os.ReadFile(path)
		is.NotError(t, err)
		wantLines, gotLines := strings.Split(strings.TrimSpace(string(want)), "\n"), strings.Split(string(got), "\n")
		for i := range min(len(wantLines), len(gotLines)) {
			is.Equal(t, wantLines[i], gotLines[i], fmt.Sprintf("line %v of %v", i+1, path))
		}
		is.Equal(t, len(wantLines), len(gotLines))
	})

	t.Run("should do the same work for a workload alone as beside the others", func(t *testing.T) {
		o := Options{Scale: ScaleTiny, Seed: 7, Dir: t.TempDir(), Clock: stopped, Workloads: []string{ranges.name}}
		alone, err := Run(t.Context(), o)
		is.NotError(t, err)
		o.Workloads = []string{ranges.name, aggregates.name}
		beside, err := Run(t.Context(), o)
		is.NotError(t, err)
		is.Equal(t, 1, len(alone))
		is.Equal(t, 2, len(beside))
		is.EqualSlice(t, work(Result{Workloads: alone}), work(Result{Workloads: beside[:1]}))
	})

	t.Run("should observe each operation that it measures on both engines, and none of the pass that counts and of the warm-up", func(t *testing.T) {
		begun, done := map[string]int{}, 0
		results, err := Run(t.Context(), Options{
			Scale: ScaleTiny, Dir: t.TempDir(), Clock: stopped, Workloads: []string{cloakroom.name}, Operations: 100, Repetitions: 2, Label: true,
			Observe: func(engine, operation string) func() {
				begun[engine+" "+operation]++
				return func() { done++ }
			},
		})
		is.NotError(t, err)
		for _, o := range results[0].Results {
			is.Equal(t, o.Samples, begun["s4ql cloakroom/"+o.Name])
			is.Equal(t, o.Samples, begun["SQLite cloakroom/"+o.Name])
		}
		is.Equal(t, 2*2*90, done)
	})

	t.Run("should take the requests to the store out of the time of s4ql, and leave the warm-up out", func(t *testing.T) {
		results, err := Run(t.Context(), Options{
			Scale: ScaleTiny, Dir: t.TempDir(), Clock: ticking(), Workloads: []string{cloakroom.name}, Operations: 200, Repetitions: 3,
			Weights: map[string]int{
				"cloakroom/find": 1, "cloakroom/move": 1, "cloakroom/hang": 0, "cloakroom/hand-back": 0,
			},
		})
		is.NotError(t, err)
		samples := 0
		for _, o := range results[0].Results {
			if o.Weight == 0 {
				is.Equal(t, 0, o.Count)
				is.True(t, o.S4QL == nil)
				continue
			}
			samples += o.Samples
			is.Equal(t, 3, len(o.Ratio))
			// Each engine reads the clock before and after an operation, and a write of s4ql also before and
			// after each of its two requests: five steps in all, of which the requests are two.
			engine := 1000.0
			if o.Name == "move" {
				engine = 3000
				is.Equal(t, 2000, *o.Store.P50)
			} else {
				is.True(t, o.Store == nil, "a read has a time of the store")
			}
			is.Equal(t, engine, *o.S4QL.P50)
			is.Equal(t, 1000, *o.SQLite.P50)
			for i := range 3 {
				is.Equal(t, engine, o.S4QL.Mean[i])
				is.Equal(t, engine/1000, o.Ratio[i])
			}
		}
		is.Equal(t, 3*180, samples)
		// The reads, which wait for no request, are not in the store's time of all operations.
		is.Equal(t, 2000, *results[0].Total.Store.P50)
		for _, mean := range results[0].Total.Store.Mean {
			is.Equal(t, 2000, mean)
		}
	})

	t.Run("should fail if a stream has no row left for an operation", func(t *testing.T) {
		weights := map[string]int{"cloakroom/hand-back": 1}
		for _, o := range cloakroom.operations {
			if o.name != "hand-back" {
				weights["cloakroom/"+o.name] = 0
			}
		}
		o := Options{Scale: ScaleTiny, Dir: t.TempDir(), Clock: stopped, Workloads: []string{cloakroom.name}, Weights: weights, Operations: 100}
		_, err := Run(t.Context(), o)
		is.NotError(t, err)
		o.Operations = 101
		_, err = Run(t.Context(), o)
		is.True(t, err != nil && strings.Contains(err.Error(), "no row is left for hand-back after 100 operations"), fmt.Sprint(err))
	})

	t.Run("should give another digest for another order of the same operations", func(t *testing.T) {
		digests := map[string]bool{}
		for seed := range uint64(3) {
			for range 2 {
				results, err := Run(t.Context(), Options{Scale: ScaleTiny, Seed: seed, Dir: t.TempDir(), Clock: stopped, Workloads: []string{ranges.name}})
				is.NotError(t, err)
				digests[results[0].Work] = true
			}
		}
		is.Equal(t, 3, len(digests))
	})

	t.Run("should give no ratio with a clock that stands still", func(t *testing.T) {
		results, err := Run(t.Context(), Options{Scale: ScaleTiny, Dir: t.TempDir(), Clock: stopped, Workloads: []string{ranges.name}, Repetitions: 1})
		is.NotError(t, err)
		is.Equal(t, 0, len(results[0].Total.Ratio))
		is.True(t, results[0].Total.S4QL != nil)
	})

	t.Run("should refuse what it does not know", func(t *testing.T) {
		for _, o := range []Options{
			{Scale: "huge"},
			{Scale: ScaleTiny, Workloads: []string{"no-such"}},
			{Scale: ScaleTiny, Weights: map[string]int{"ranges/no-such": 1}},
			{Scale: ScaleTiny, Weights: map[string]int{"ranges/faint": -1}},
			{Scale: ScaleTiny, Weights: map[string]int{"ranges/faint": 1<<63 - 1}},
			{Scale: ScaleTiny, Weights: map[string]int{"ladders/challenge": 0, "ladders/player": 0, "ladders/around": 0}},
		} {
			_, err := Run(t.Context(), o)
			is.True(t, err != nil)
		}
	})
}

// planted is a generator for the tests of the comparison: it loads one row, and does one task.
type planted struct {
	task   task
	broken error
	// loaded is a part of the row.
	loaded string
}

var insertPlanted = &statement{sql: `insert into planted (id, v) values (?, ?)`}

func (g planted) load() iter.Seq[task] {
	return insertRows(insertPlanted, func(yield func([]any) bool) { yield([]any{int64(1), "a" + g.loaded}) })
}

func (g planted) next(string) task { return g.task }

func (g planted) check(context.Context, *session) error { return g.broken }

func TestOptions_runWorkload(t *testing.T) {
	result := func(t *testing.T, st *statement, g planted) (WorkloadResult, error) {
		t.Helper()
		w := &workload{
			name: "planted", tables: []string{"planted"}, statements: []*statement{insertPlanted, st},
			schema:   []string{`create table planted (id int primary key, v text) strict, without rowid`},
			generate: func(*rand.Rand, int) generator { return g },
		}
		o := Options{Dir: t.TempDir(), Clock: stopped, Progress: io.Discard, Repetitions: 1}
		result, err := o.runWorkload(t.Context(), plan{workload: w, operations: []operation{{"only", 1}}, size: size{rows: 1, operations: 1}})
		entries, dirErr := os.ReadDir(o.Dir)
		is.NotError(t, dirErr)
		is.Equal(t, 0, len(entries), "the run left its databases behind")
		return result, err
	}
	run := func(t *testing.T, st *statement, g planted) error {
		t.Helper()
		_, err := result(t, st, g)
		return err
	}

	t.Run("should give another digest for another statement, and for other rows", func(t *testing.T) {
		digests := map[string]bool{}
		for _, sql := range []string{`select * from planted order by id`, `select id, v from planted order by id`} {
			for _, loaded := range []string{"", "b"} {
				st := &statement{sql: sql}
				got, err := result(t, st, planted{task: func(ctx context.Context, s *session) error {
					_, err := s.query(ctx, st)
					// The rows stay out of the answer, so that the load alone tells them.
					s.answers[len(s.answers)-1].rows = nil
					return err
				}, loaded: loaded})
				is.NotError(t, err)
				digests[got.Work] = true
			}
		}
		is.Equal(t, 4, len(digests))
	})

	t.Run("should fail on another content of a table after a repetition", func(t *testing.T) {
		st := &statement{sql: `update planted set v = ? where id = 1`}
		runs := 0
		err := run(t, st, planted{task: func(ctx context.Context, s *session) error {
			runs++
			v := "same"
			if runs > 2 && s.name == nameS4QL {
				v = "other"
			}
			_, err := s.exec(ctx, st, v)
			s.answers[len(s.answers)-1].args = nil
			return err
		}})
		is.True(t, err != nil && strings.Contains(err.Error(), "repetition 1: the table planted"), fmt.Sprint(err))
	})

	t.Run("should succeed where the engines agree", func(t *testing.T) {
		st := &statement{sql: `select * from planted where id = ?`}
		is.NotError(t, run(t, st, planted{task: readOne(st, int64(1))}))
	})

	t.Run("should fail on another answer", func(t *testing.T) {
		st := &statement{sql: `select hex(randomblob(8)) as v`}
		err := run(t, st, planted{task: readOne(st)})
		is.True(t, err != nil && strings.Contains(err.Error(), "row 1 is (text"), fmt.Sprint(err))
	})

	t.Run("should fail on another content of a table, where every answer is the same", func(t *testing.T) {
		st := &statement{sql: `update planted set v = hex(randomblob(8)) where id = ?`}
		err := run(t, st, planted{task: writeOne(st, int64(1))})
		is.True(t, err != nil && strings.Contains(err.Error(), "the table planted: row 1"), fmt.Sprint(err))
	})

	t.Run("should fail on another number of changed rows", func(t *testing.T) {
		st := &statement{sql: `delete from planted where id = ?`}
		err := run(t, st, planted{task: func(ctx context.Context, s *session) error {
			id := int64(1)
			if s.name == nameSQLite {
				id = 2
			}
			if _, err := s.exec(ctx, st, id); err != nil {
				return err
			}
			// The same arguments on both, so that the count alone differs.
			s.answers[0].args = nil
			return nil
		}})
		is.True(t, err != nil && strings.Contains(err.Error(), "s4ql changed 1 rows and SQLite changed 0"), fmt.Sprint(err))
	})

	t.Run("should fail on a statement that s4ql refuses", func(t *testing.T) {
		st := &statement{sql: `select id from planted where id between ? and ?`}
		err := run(t, st, planted{task: readOne(st, int64(1), int64(2))})
		is.Error(t, s4ql.ErrNotSupported, err)
	})

	t.Run("should fail on a check of the generator that fails", func(t *testing.T) {
		st := &statement{sql: `select * from planted order by id`}
		broken := errors.New("a point went missing")
		is.Error(t, broken, run(t, st, planted{task: readOne(st), broken: broken}))
	})
}

func TestDatabases_compareStore(t *testing.T) {
	t.Run("should fail if the store does not hold what the commits left in the cache", func(t *testing.T) {
		w := &workload{name: "planted", tables: []string{"planted"}, statements: []*statement{insertPlanted}}
		store := s3test.StartServer()
		defer store.Close()
		d := databases{dir: t.TempDir(), store: store}
		is.NotError(t, d.with(t.Context(), &tracing{now: stopped}, func(s4, lite *sql.DB) error {
			for _, db := range []*sql.DB{s4, lite} {
				if _, err := db.ExecContext(t.Context(), `create table planted (id int primary key, v text) strict, without rowid`); err != nil {
					return err
				}
			}
			return nil
		}))
		before := store.Snapshot()
		is.NotError(t, d.with(t.Context(), &tracing{now: stopped}, func(s4, lite *sql.DB) error {
			return withSessions(t.Context(), w, s4, lite, func(a, b *session) error {
				insert := writeOne(insertPlanted, int64(1), "a")
				return errors.Join(insert(t.Context(), a), insert(t.Context(), b))
			})
		}))

		is.NotError(t, d.dropCache())
		is.NotError(t, d.compareStore(t.Context(), w))

		store.Restore(before)
		is.NotError(t, d.dropCache())
		err := d.compareStore(t.Context(), w)
		is.True(t, err != nil && strings.Contains(err.Error(), "from an empty cache: the table planted"), fmt.Sprint(err))
	})
}
