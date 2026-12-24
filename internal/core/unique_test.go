package core_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
)

// withUnique gives the table the constraints of uniqueness of the columns of sets, of which the first
// before come before its primary key.
func withUnique(ct *s4qlpb.CreateTable, before int, sets ...[]uint32) *s4qlpb.CreateTable {
	var constraints []*s4qlpb.UniqueConstraint
	for _, columns := range sets {
		constraints = append(constraints, s4qlpb.UniqueConstraint_builder{Columns: columns}.Build())
	}
	ct.SetUnique(constraints)
	if before > 0 {
		ct.SetUniqueBeforePrimaryKey(uint32(before))
	}
	return ct
}

// uniqueOf is [indexOf] for a unique index.
func uniqueOf(name, table string, columns ...any) *s4qlpb.CreateIndex {
	ci := indexOf(name, table, columns...)
	ci.SetUnique(true)
	return ci
}

// notUnique fails the test unless err is a [core.UniqueError] of the primary key or not, for the
// columns.
func notUnique(t *testing.T, err error, primaryKey bool, columns string) {
	t.Helper()
	var duplicate *core.UniqueError
	is.True(t, errors.As(err, &duplicate), fmt.Sprint(err))
	is.Equal(t, primaryKey, duplicate.PrimaryKey)
	is.Equal(t, "UNIQUE constraint failed: "+columns, duplicate.Message)
	is.Equal(t, duplicate.Message, duplicate.Error())
}

func TestTx_CreateTable_unique(t *testing.T) {
	t.Run("should hold the constraints of a table in the cache and in the log, and read them back after a restart and after a replay", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d,
			createWith(withUnique(tableOf("t1", 1, "k", "a", "b"), 0, []uint32{1})),
			createWith(withUnique(tableOf("t2", 1, "k", "a", "b"), 1, []uint32{2, 1}, []uint32{0, 1})),
			createWith(withUnique(nullableTable(tableOf("t3", 2, "k", "a", "b"), 2), 2, []uint32{1, 0}, []uint32{2})),
			createWith(withUnique(typedTable("t4", s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_TEXT), 1, []uint32{1})),
			create("t5", 1, "k", "a"),
			upsert("t1", 1, 2, 3),
		)
		const want = "t1(k*0,a,b) unique[1]: 1,2,3\n" +
			"t2(k*0,a,b) unique[2 1] before unique[0 1]: \n" +
			"t3(k*0,a*1,b?) unique[1 0] before unique[2] before: \n" +
			"t4(c0*0:integer,c1:text) unique[1] before: \n" +
			"t5(k*0,a): "
		is.Equal(t, want, read(t, d))
		is.Equal(t, want, cacheState(t, filepath.Join(w.dir, "a.db")))
		is.Equal(t, want, show(modelOf(t, w).dump()))
		is.NotError(t, d.Close(t.Context()))
		again := w.serve(t, "a", core.Options{})
		is.Equal(t, want, read(t, again), "after a restart")
		is.NotError(t, again.Close(t.Context()))
		is.Equal(t, want, read(t, w.serve(t, "b", core.Options{})), "after a replay into an empty cache")
	})

	t.Run("should give the indexes of the constraints first, under the names of SQLite, and scan by them", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d,
			createWith(withUnique(tableOf("t", 1, "k", "a", "b"), 1, []uint32{1}, []uint32{2, 1})),
			createIndex("i", "t", 1),
			upsert("t", 1, 3, 1), upsert("t", 2, 2, 1), upsert("t", 3, 1, 5),
		)
		write(t, d, func(tx *core.Tx) {
			indexes, err := tx.Indexes(t.Context(), "t")
			is.NotError(t, err)
			var got []string
			for _, ci := range indexes {
				got = append(got, describeIndex(ci))
			}
			is.EqualSlice(t, []string{"unique sqlite_autoindex_t_1 on t(1)", "unique sqlite_autoindex_t_3 on t(2,1)", "i on t(1)"}, got)
			is.EqualSlice(t, []string{"3,1,5", "2,2,1", "1,3,1"}, scanBy(t, tx, "t", core.IndexScan{Index: "sqlite_autoindex_t_1"}))
			is.EqualSlice(t, []string{"2,2,1", "1,3,1"}, scanBy(t, tx, "t", core.IndexScan{Index: "sqlite_autoindex_t_3", Equal: row(1)}))
			// The index of a constraint is none that Index gives or DropIndex drops.
			_, err = tx.Index(t.Context(), "sqlite_autoindex_t_1")
			is.Error(t, core.ErrNoIndex, err)
			is.Error(t, core.ErrNoIndex, tx.DropIndex(t.Context(), "sqlite_autoindex_t_1"))
		})
	})

	t.Run("should refuse constraints that the commit format does not hold", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		write(t, d, func(tx *core.Tx) {
			for _, ct := range []*s4qlpb.CreateTable{
				withUnique(tableOf("t", 1, "k", "a"), 0, nil),
				withUnique(tableOf("t", 1, "k", "a"), 0, []uint32{2}),
				withUnique(tableOf("t", 1, "k", "a"), 0, []uint32{0}),
				withUnique(tableOf("t", 1, "k", "a"), 2, []uint32{1}),
			} {
				is.Error(t, core.ErrInvalid, tx.CreateTable(t.Context(), ct), describe(ct))
			}
			is.NotError(t, tx.CreateTable(t.Context(), withUnique(tableOf("t", 1, "k", "a"), 0, []uint32{1})))
		})
	})

	t.Run("should take a constraint of as many columns as a primary key can have, also in a replay of rows that exchange its values, and refuse a longer one", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		columns := positionsUpTo(252)[1:]
		// wide is the row under the key k with v in every other column.
		wide := func(k, v int) []any {
			values := []any{k}
			for range columns {
				values = append(values, v)
			}
			return values
		}
		write(t, d, func(tx *core.Tx) {
			err := tx.CreateTable(t.Context(), withUnique(tableOf("t", 1, manyColumns(252)...), 0, columns))
			is.Error(t, core.ErrInvalid, err)
			is.True(t, strings.Contains(err.Error(), "a constraint of uniqueness of 251 columns, where the limit is 250"), err.Error())
		})
		transact(t, d, createWith(withUnique(tableOf("t", 1, manyColumns(252)...), 0, columns[:250])), upsert("t", wide(0, 1)...), upsert("t", wide(1, 2)...))
		transact(t, d, upsert("t", wide(0, 3)...), upsert("t", wide(1, 1)...), upsert("t", wide(0, 2)...))
		want := read(t, d)
		is.NotError(t, d.Close(t.Context()))
		is.Equal(t, want, read(t, w.serve(t, "b", core.Options{})))
	})
}

func TestTx_Insert_unique(t *testing.T) {
	// The indexes are made in the order b, the key, and then i on c.
	base := []step{
		createWith(withUnique(nullableTable(tableOf("t", 1, "k", "b", "c"), 1, 2), 1, []uint32{1})),
		func(t *testing.T, tx *core.Tx) { is.NotError(t, tx.CreateIndex(t.Context(), uniqueOf("i", "t", 2))) },
		upsert("t", 1, 10, 100), upsert("t", 2, 20, 200), upsert("t", 3, nil, nil),
	}
	all, key, b, c := core.Conflict{Any: true}, core.Conflict{Target: []int{0}}, core.Conflict{Target: []int{1}}, core.Conflict{Target: []int{2}}
	for _, test := range []struct {
		name string
		row  []any
		on   core.Conflict
		// inserted, or the columns of the constraint that fails.
		inserted   bool
		primaryKey bool
		failed     string
	}{
		{name: "insert a row with new values", row: []any{4, 40, 400}, inserted: true},
		{name: "insert a row with NULLs, which other rows have", row: []any{4, nil, nil}, inserted: true},
		{name: "fail for the primary key", row: []any{1, 40, 400}, primaryKey: true, failed: "t.k"},
		{name: "fail for a constraint", row: []any{4, 10, 400}, failed: "t.b"},
		{name: "fail for a unique index", row: []any{4, 40, 100}, failed: "t.c"},
		{name: "fail for the constraint made last of all three", row: []any{1, 10, 100}, failed: "t.c"},
		{name: "fail for the constraint made last of the key and an earlier one", row: []any{1, 20, 400}, primaryKey: true, failed: "t.k"},
		{name: "do nothing for the primary key", row: []any{1, 40, 400}, on: all},
		{name: "do nothing for a constraint", row: []any{4, 20, 400}, on: all},
		{name: "do nothing for a unique index", row: []any{4, 40, 200}, on: all},
		{name: "insert a row that does not conflict", row: []any{4, 40, 400}, on: all, inserted: true},
		{name: "do nothing for the key as the target", row: []any{1, 40, 400}, on: key},
		{name: "fail for another constraint than the target", row: []any{4, 10, 400}, on: key, failed: "t.b"},
		{name: "do nothing for the target before another constraint fails", row: []any{1, 20, 100}, on: key},
		{name: "do nothing for a constraint as the target", row: []any{1, 20, 100}, on: b},
		{name: "do nothing for a unique index as the target", row: []any{1, 20, 100}, on: c},
		{name: "fail for the key beside the target", row: []any{1, 40, 400}, on: b, primaryKey: true, failed: "t.k"},
		{name: "insert a row with NULL in the target", row: []any{4, nil, 400}, on: b, inserted: true},
	} {
		t.Run("should "+test.name, func(t *testing.T) {
			w := newWorld(t)
			d := w.serve(t, "a", core.Options{})
			transact(t, d, base...)
			write(t, d, func(tx *core.Tx) {
				inserted, err := tx.Insert(t.Context(), "t", row(test.row...), test.on)
				if test.failed != "" {
					notUnique(t, err, test.primaryKey, test.failed)
				} else {
					is.NotError(t, err)
				}
				is.Equal(t, test.inserted, inserted)
				// The transaction goes on.
				inserted, err = tx.Insert(t.Context(), "t", row(9, 90, 900), core.Conflict{})
				is.NotError(t, err)
				is.True(t, inserted)
			})
			want := "t(k*0,b?,c?) unique[1] before ++i(2): 1,10,100 | 2,20,200 | 3,null,null"
			if test.inserted {
				want += " | " + text(row(test.row...))
			}
			is.Equal(t, want+" | 9,90,900", read(t, d))
		})
	}

	t.Run("should refuse a target that is not in the table, and a target beside any", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, base...)
		write(t, d, func(tx *core.Tx) {
			for _, on := range []core.Conflict{{Target: []int{3}}, {Target: []int{-1}}, {Target: []int{0}, Any: true}} {
				_, err := tx.Insert(t.Context(), "t", row(4, 4, 4), on)
				is.Error(t, core.ErrInvalid, err)
			}
		})
	})
}

func TestTx_Upsert_unique(t *testing.T) {
	t.Run("should refuse the unique values of another row, keep that row, and take the values of the row itself", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, createWith(withUnique(tableOf("t", 1, "k", "a", "b"), 0, []uint32{1, 2})),
			upsert("t", 1, 1, 1), upsert("t", 2, 1, 2),
			func(t *testing.T, tx *core.Tx) {
				notUnique(t, tx.Upsert(t.Context(), "t", row(2, 1, 1)), false, "t.a, t.b")
				notUnique(t, tx.Upsert(t.Context(), "t", row(3, 1, 1)), false, "t.a, t.b")
				is.NotError(t, tx.Upsert(t.Context(), "t", row(1, 1, 1)))
				is.NotError(t, tx.Upsert(t.Context(), "t", row(2, 2, 1)))
				is.NotError(t, tx.Upsert(t.Context(), "t", row(3, 1, 2)))
			})
		is.Equal(t, "t(k*0,a,b) unique[1 2]: 1,1,1 | 2,2,1 | 3,1,2", read(t, d))
	})

	t.Run("should upsert into a table whose every column is in its key", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, createWith(withUnique(tableOf("t", 2, "a", "b"), 0, []uint32{1})), upsert("t", 1, 1), upsert("t", 1, 1),
			func(t *testing.T, tx *core.Tx) {
				notUnique(t, tx.Upsert(t.Context(), "t", row(2, 1)), false, "t.b")
			})
		is.Equal(t, "t(a*0,b*1) unique[1]: 1,1", read(t, d))
	})
}

func TestTx_CreateIndex_unique(t *testing.T) {
	t.Run("should refuse a unique index of a table with two rows of the same values, change nothing, and go on", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, createWith(nullableTable(tableOf("t", 1, "k", "a", "b"), 1, 2)),
			upsert("t", 1, 1, 1), upsert("t", 2, 1, 2), upsert("t", 3, nil, nil), upsert("t", 4, nil, nil),
			func(t *testing.T, tx *core.Tx) {
				notUnique(t, tx.CreateIndex(t.Context(), uniqueOf("u", "t", 1)), false, "t.a")
				_, err := tx.Index(t.Context(), "u")
				is.Error(t, core.ErrNoIndex, err)
				is.NotError(t, tx.CreateIndex(t.Context(), uniqueOf("u", "t", 1, desc(2))))
				ci, err := tx.Index(t.Context(), "u")
				is.NotError(t, err)
				is.True(t, ci.GetUnique())
				notUnique(t, tx.Upsert(t.Context(), "t", row(5, 1, 2)), false, "t.a, t.b")
			})
		const want = "t(k*0,a?,b?) ++u(1,2 desc): 1,1,1 | 2,1,2 | 3,null,null | 4,null,null"
		is.Equal(t, want, read(t, d))
		is.Equal(t, want, cacheState(t, filepath.Join(w.dir, "a.db")))
		is.Equal(t, want, read(t, w.serveNext(t, d, "b")))
	})

	t.Run("should take the same values again once the index is dropped", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t", 1, "k", "a"), upsert("t", 1, 1),
			func(t *testing.T, tx *core.Tx) { is.NotError(t, tx.CreateIndex(t.Context(), uniqueOf("u", "t", 1))) })
		transact(t, d, dropIndex("U"), upsert("t", 2, 1))
		is.Equal(t, "t(k*0,a): 1,1 | 2,1", read(t, w.serveNext(t, d, "b")))
	})
}

// serveNext closes d and serves its database from the cache of the given name.
func (w *world) serveNext(t *testing.T, d *core.DB, cache string) *core.DB {
	t.Helper()
	is.NotError(t, d.Close(t.Context()))
	return w.serve(t, cache, core.Options{})
}

func TestTx_Commit_unique(t *testing.T) {
	t.Run("should write the deleted rows of a table before the others, and replay rows that exchange their unique values", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, createWith(withUnique(tableOf("t", 1, "k", "u"), 0, []uint32{1})),
			upsert("t", 1, 1), upsert("t", 2, 2), upsert("t", 3, 3), upsert("t", 4, 4))
		is.NotError(t, d.Close(t.Context()))
		// The cache of b is at this commit when the next comes.
		b := w.serve(t, "b", core.Options{})
		is.NotError(t, b.Close(t.Context()))
		d = w.serve(t, "a", core.Options{})
		transact(t, d,
			upsert("t", 1, 0), upsert("t", 2, 1), upsert("t", 3, 2), upsert("t", 1, 3),
			remove("t", true, 4), upsert("t", 0, 4))
		commits := w.commits(t)
		is.EqualSlice(t, []string{"delete t 4", "upsert t [0 1] 0,4", "upsert t [0 1] 1,3", "upsert t [0 1] 2,1", "upsert t [0 1] 3,2"}, commits[len(commits)-1])
		const want = "t(k*0,u) unique[1]: 0,4 | 1,3 | 2,1 | 3,2"
		is.Equal(t, want, read(t, d))
		is.NotError(t, d.Close(t.Context()))
		b = w.serve(t, "b", core.Options{})
		is.Equal(t, want, read(t, b), "onto a cache of an earlier commit")
		is.NotError(t, b.Close(t.Context()))
		is.Equal(t, want, read(t, w.serve(t, "c", core.Options{})), "into an empty cache")
	})

	t.Run("should replay an exchange of unique values under the length limit that the rows were written under, also of a key with a real of an integer value", func(t *testing.T) {
		w := newWorld(t)
		o := core.Options{LengthLimit: 1000}
		d := w.serve(t, "a", o)
		ct := withUnique(typedTable("t", s4qlpb.Type_TYPE_BLOB, s4qlpb.Type_TYPE_REAL, s4qlpb.Type_TYPE_INT), 0, []uint32{2})
		ct.SetPrimaryKey([]uint32{0, 1})
		// The table keeps a real of an integer value in fewer bytes than what RETURNING gives: a row of the second
		// key fits the limit, and the key that RETURNING gives does not.
		short, long := make([]byte, 4), make([]byte, 993)
		transact(t, d, createWith(ct), upsert("t", short, 1.0, 1), upsert("t", long, 1.0, 2))
		transact(t, d, upsert("t", short, 1.0, 3), upsert("t", long, 1.0, 1), upsert("t", short, 1.0, 2))
		want := read(t, d)
		is.NotError(t, d.Close(t.Context()))
		is.Equal(t, want, read(t, w.serve(t, "b", o)))
	})

	for _, test := range []struct {
		name    string
		changes []*s4qlpb.Change
		why     string
	}{
		{name: "that upserts a row with the unique values of a row that it does not write", changes: []*s4qlpb.Change{upsertRows("t", []uint32{0, 1}, row(3, 20))}, why: `it writes a row of the table "t" with the unique values of another row, which it does not change`},
		{name: "that upserts two rows with the same unique values", changes: []*s4qlpb.Change{upsertRows("t", []uint32{0, 1}, row(3, 30), row(4, 30))}, why: `it writes a row of the table "t" with the unique values of another row`},
		{name: "that upserts a row with the unique values of a row that it deletes later", changes: []*s4qlpb.Change{upsertRows("t", []uint32{0, 1}, row(3, 20)), deleteRows("t", row(2))}, why: `it deletes a row of the table "t" that is not there`},
		{name: "that upserts such a row and then drops the table", changes: []*s4qlpb.Change{upsertRows("t", []uint32{0, 1}, row(3, 20)), dropTableChange("t")}, why: `with the unique values of another row`},
		{name: "that upserts some columns of a table with unique values", changes: []*s4qlpb.Change{upsertRows("t", []uint32{0}, row(1))}, why: `it changes some columns of rows of the table "t", which has unique values`},
		{name: "that creates a unique index on a table with two rows of the same values", changes: []*s4qlpb.Change{createIndexChange(uniqueOf("u", "p", 1))}, why: "UNIQUE constraint failed: p.v"},
	} {
		t.Run("should stop and apply nothing for a commit object "+test.name, func(t *testing.T) {
			w := newWorld(t)
			l := newHandLog(t, w)
			l.commit(func(cw *format.CommitWriter) {
				is.NotError(t, cw.CreateTable(withUnique(tableOf("t", 1, "k", "u"), 0, []uint32{1})))
				is.NotError(t, cw.CreateTable(tableOf("p", 1, "k", "v")))
				is.NotError(t, cw.UpsertRow("p", []uint32{0, 1}, row(1, 1)))
				is.NotError(t, cw.UpsertRow("p", []uint32{0, 1}, row(2, 1)))
				is.NotError(t, cw.UpsertRow("t", []uint32{0, 1}, row(1, 10)))
				is.NotError(t, cw.UpsertRow("t", []uint32{0, 1}, row(2, 20)))
			})
			l.publish()
			const state = "p(k*0,v): 1,1 | 2,1\nt(k*0,u) unique[1]: 1,10 | 2,20"
			d := w.serve(t, "a", core.Options{})
			is.Equal(t, state, read(t, d))
			is.NotError(t, d.Close(t.Context()))
			l.raw(nil, test.changes, nil)
			l.publish()
			d = w.open(t, "a", core.Options{})
			err := d.Wait(t.Context())
			is.Error(t, core.ErrStopped, err)
			is.Error(t, core.ErrLogBroken, err)
			is.True(t, strings.Contains(err.Error(), test.why), err.Error())
			is.NotError(t, d.Close(t.Context()))
			is.Equal(t, state, cacheState(t, filepath.Join(w.dir, "a.db")))
		})
	}

	t.Run("should replay a commit object that deletes rows after it upserts others, as one written before constraints of uniqueness does", func(t *testing.T) {
		w := newWorld(t)
		l := newHandLog(t, w)
		l.base()
		l.raw(nil, []*s4qlpb.Change{upsertRows("t1", []uint32{0, 1}, row(3, 30)), deleteRows("t1", row(1))}, nil)
		l.publish()
		is.Equal(t, "t1(k*0,v): 2,20 | 3,30\nt2(a*0,b*1,c): 1,1,100", read(t, w.serve(t, "a", core.Options{})))
	})
}

// uniqueWork is what a run of [randomUnique] did.
type uniqueWork struct {
	// written counts the rows that were written, refused those that had the unique values of another,
	// and swapped the commits in which a row took values that another row had before the commit and
	// that is still there with others.
	written, refused, swapped int
	// fault is the first difference that it found.
	fault string
}

// randomUnique runs transactions of random writes, drawn from seed, on a table with constraints of
// uniqueness and unique indexes, whose columns have few values, in the core and in the model, and
// compares the table that the instance has after each, that a kept cache has after a replay of every
// few commits, and that an empty cache has after a replay of all.
func randomUnique(t *testing.T, seed uint64, bug string) uniqueWork {
	t.Helper()
	r := rand.New(rand.NewPCG(seed, 0))
	w := newWorld(t)
	var o core.Options
	if bug != "" {
		o = options(bug)
	}
	var work uniqueWork
	ct := nullableTable(tableOf("t", 1+r.IntN(2), "a", "b", "c", "d"), 2, 3)
	sets := [][]uint32{{1}, {2}, {3}, {2, 3}, {1, 3}, {3, 0}}
	r.Shuffle(len(sets), func(i, j int) { sets[i], sets[j] = sets[j], sets[i] })
	sets = sets[:r.IntN(3)]
	withUnique(ct, r.IntN(len(sets)+1), sets...)

	m := newState()
	d := w.serve(t, "a", o)
	kept := "kept"
	commit := func(f func(tx *core.Tx, m *mtx)) {
		tx, err := d.Begin(t.Context())
		is.NotError(t, err)
		mt := newTx(m)
		f(tx, mt)
		is.NotError(t, tx.Commit(t.Context()))
		before := m.tables["t"]
		m = mt.now
		if before == nil || m.tables["t"] == nil {
			return
		}
		for _, set := range before.uniques() {
			for key, values := range m.tables["t"].rows {
				if other := before.duplicate(set, values); other != "" && m.tables["t"].rows[other] != nil && other != key {
					work.swapped++
					return
				}
			}
		}
	}
	commit(func(tx *core.Tx, m *mtx) {
		is.True(t, m.create(ct))
		is.NotError(t, tx.CreateTable(t.Context(), ct))
	})
	differs := func(cache string) bool {
		state, err := func() (string, error) {
			d := w.open(t, cache, o)
			defer func() { _ = d.Close(t.Context()) }()
			if err := d.Wait(t.Context()); err != nil {
				return "", err
			}
			return read(t, d), nil
		}()
		if err != nil {
			work.fault = fmt.Sprint("the cache ", cache, " after a replay: ", err)
		} else if want := show(m.dump()); state != want {
			work.fault = fmt.Sprint("the cache ", cache, " after a replay is\n", state, "\nand the model\n", want)
		}
		return work.fault != ""
	}

	for step := range 12 {
		commit(func(tx *core.Tx, m *mtx) {
			table := m.now.tables["t"]
			value := func() *s4qlpb.Value { return row(r.IntN(5))[0] }
			// holder is whether another row has the unique values of the row in the model.
			holder := func(values []*s4qlpb.Value) bool {
				return slices.ContainsFunc(table.uniques(), func(set []uint32) bool { return table.duplicate(set, values) != "" })
			}
			put := func(values []*s4qlpb.Value) {
				err := tx.Upsert(t.Context(), "t", values)
				var duplicate *core.UniqueError
				if holder(values) {
					work.refused++
					is.True(t, errors.As(err, &duplicate) && !duplicate.PrimaryKey, fmt.Sprint(err))
					return
				}
				work.written++
				is.NotError(t, err)
				m.upsert("t", values)
			}
			for range 1 + r.IntN(12) {
				keys := slices.Sorted(maps.Keys(table.rows))
				switch pick := r.IntN(20); {
				case pick == 0:
					set := [][]any{{1}, {2}, {3, desc(2)}, {0, 3}}[r.IntN(4)]
					ci := uniqueOf([]string{"u", "v"}[r.IntN(2)], "t", set...)
					probe := &mtable{create: table.create, rows: table.rows, indexes: []*s4qlpb.CreateIndex{ci}}
					clash := slices.ContainsFunc(probe.uniques(), func(set []uint32) bool { return table.duplicate(set, nil) != "" })
					err := tx.CreateIndex(t.Context(), ci)
					var duplicate *core.UniqueError
					switch {
					case m.taken(ci.GetIndex()) != nil:
						is.Error(t, core.ErrIndexExists, err)
					case clash:
						is.True(t, errors.As(err, &duplicate), fmt.Sprint(err))
					default:
						is.NotError(t, err)
						is.NotError(t, m.createIndex(ci))
					}
				case pick == 1:
					if m.dropIndex("u") {
						is.NotError(t, tx.DropIndex(t.Context(), "u"))
					}
				case pick < 9 && len(keys) > 1:
					// Two rows exchange the values of a column through one that no row has.
					x, y := slices.Clone(table.rows[keys[r.IntN(len(keys))]]), slices.Clone(table.rows[keys[r.IntN(len(keys))]])
					at := len(table.create.GetPrimaryKey()) + r.IntN(4-len(table.create.GetPrimaryKey()))
					mine, other := x[at], y[at]
					x[at] = row(100 + r.IntN(100))[0]
					put(slices.Clone(x))
					y[at] = mine
					put(y)
					x[at] = other
					put(slices.Clone(x))
				case pick < 13 && len(keys) > 0:
					// A row goes, and often one with another key takes its unique values.
					gone := table.rows[keys[r.IntN(len(keys))]]
					found, err := tx.Delete(t.Context(), "t", table.key(gone))
					is.NotError(t, err)
					is.True(t, found)
					m.remove("t", table.key(gone))
					if r.IntN(3) > 0 {
						moved := slices.Clone(gone)
						moved[0] = value()
						put(moved)
					}
				default:
					values := []*s4qlpb.Value{value(), value(), value(), value()}
					for _, at := range []int{2, 3} {
						if r.IntN(6) == 0 {
							values[at] = row(nil)[0]
						}
					}
					put(values)
				}
			}
		})
		if got := read(t, d); got != show(m.dump()) {
			work.fault = fmt.Sprint("the instance has\n", got, "\nand the model\n", show(m.dump()))
			break
		}
		if step%4 == 3 {
			is.NotError(t, d.Close(t.Context()))
			if differs(kept) {
				return work
			}
			d = w.serve(t, "a", o)
		}
	}
	is.NotError(t, d.Close(t.Context()))
	if work.fault == "" {
		differs("empty")
	}
	if bug == "" && work.fault == "" {
		_ = modelOf(t, w)
	}
	return work
}

func TestTx_Commit_unique_random(t *testing.T) {
	t.Run("should have the same rows as the model in the instance, after replays onto a kept cache, and after one into an empty cache", func(t *testing.T) {
		seeds := 60
		if testing.Short() {
			seeds = 15
		}
		var all uniqueWork
		for seed := range seeds {
			work := randomUnique(t, uint64(seed), "")
			is.Equal(t, "", work.fault, seed)
			all.written += work.written
			all.refused += work.refused
			all.swapped += work.swapped
		}
		t.Logf("%v rows written, %v refused, and %v commits with rows that take values of rows that stay", all.written, all.refused, all.swapped)
		is.True(t, all.refused > 0 && all.swapped > 2*seeds)
	})

	contains := func(symptom string) func(fault string) bool {
		return func(fault string) bool { return strings.Contains(fault, symptom) }
	}
	for _, bug := range []struct {
		name string
		// shows reports whether a fault is one that the bug causes.
		shows func(fault string) bool
	}{
		{"deletesLast", contains("the log is broken: it deletes a row of the table")},
		{"swapRefused", contains("the log is broken: UNIQUE constraint failed")},
		{"uniqueForgotten", func(fault string) bool {
			// The table of a replay has fewer constraints and unique indexes than that of the model.
			got, want, ok := strings.Cut(fault, "\nand the model\n")
			uniques := func(state string) int { return strings.Count(state, " unique[") + strings.Count(state, " ++") }
			return ok && strings.Contains(got, " after a replay is\n") && uniques(got) < uniques(want)
		}},
	} {
		t.Run("should find the planted bug "+bug.name, func(t *testing.T) {
			for seed := range uint64(20) {
				if fault := randomUnique(t, seed, bug.name).fault; fault != "" {
					is.True(t, bug.shows(fault), fault)
					is.Equal(t, "", randomUnique(t, seed, "").fault)
					return
				}
			}
			t.Fatal("no seed found the bug")
		})
	}
}

func TestOpen_unique(t *testing.T) {
	t.Run("should rebuild a cache of the version before constraints of uniqueness from the log, with a new cache", func(t *testing.T) {
		w := newWorld(t)
		l := newHandLog(t, w)
		l.base()
		l.publish()
		d := w.serve(t, "a", core.Options{})
		is.NotError(t, d.Close(t.Context()))
		path := filepath.Join(w.dir, "a.db")
		c, err := sqlite.Open(path)
		is.NotError(t, err)
		is.NotError(t, c.Exec("update s4ql_cache set version = 5"))
		is.NotError(t, c.Close())
		_, err = core.Open(context.WithoutCancel(t.Context()), w.host, w.client(), path, "db", core.Options{})
		is.Error(t, core.ErrCacheVersion, err)
		d = w.serve(t, "new", core.Options{})
		is.Equal(t, baseState, read(t, d))
		// The log goes on with what the version before did not have.
		transact(t, d, func(t *testing.T, tx *core.Tx) {
			is.NotError(t, tx.CreateIndex(t.Context(), uniqueOf("u", "t1", 1)))
			notUnique(t, tx.Upsert(t.Context(), "t1", row(3, 10)), false, "t1.v")
		})
	})
}
