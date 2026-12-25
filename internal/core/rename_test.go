package core_test

import (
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
)

func renameColumnOf(table string, position int, name string) *s4qlpb.RenameColumn {
	return s4qlpb.RenameColumn_builder{Table: new(table), Column: new(uint32(position)), Name: new(name)}.Build()
}

func renameTableOf(table, name string) *s4qlpb.RenameTable {
	return s4qlpb.RenameTable_builder{Table: new(table), Name: new(name)}.Build()
}

func renameColumn(table string, position int, name string) step {
	return func(t *testing.T, tx *core.Tx) {
		t.Helper()
		is.NotError(t, tx.RenameColumn(t.Context(), renameColumnOf(table, position, name)))
	}
}

func renameTable(table, name string) step {
	return func(t *testing.T, tx *core.Tx) {
		t.Helper()
		is.NotError(t, tx.RenameTable(t.Context(), renameTableOf(table, name)))
	}
}

func refuseRenameColumn(table string, position int, name string, cause error) step {
	return func(t *testing.T, tx *core.Tx) {
		t.Helper()
		is.Error(t, cause, tx.RenameColumn(t.Context(), renameColumnOf(table, position, name)))
	}
}

func refuseRenameTable(table, name string, cause error) step {
	return func(t *testing.T, tx *core.Tx) {
		t.Helper()
		is.Error(t, cause, tx.RenameTable(t.Context(), renameTableOf(table, name)))
	}
}

func renameColumnChange(table string, position int, name string) *s4qlpb.Change {
	return s4qlpb.Change_builder{RenameColumn: renameColumnOf(table, position, name)}.Build()
}

func renameTableChange(table, name string) *s4qlpb.Change {
	return s4qlpb.Change_builder{RenameTable: renameTableOf(table, name)}.Build()
}

func TestTx_Rename(t *testing.T) {
	// Each test starts from the parent p with the unique column u, its child c, and the index ci on c.
	start := []step{
		createWith(withUnique(tableOf("p", 1, "k", "u"), 1, []uint32{1})), upsert("p", 1, 10), upsert("p", 2, 20),
		createWith(withKeys(nullableTable(tableOf("c", 1, "k", "a", "b"), 1, 2), keyTo(cascade, []uint32{1}, "p", "k"), keyTo(setNull, []uint32{2}, "p", "u"))),
		upsert("c", 1, 1, 20), createIndex("ci", "c", desc(2), 1),
	}
	const (
		p = "p(k*0,u) unique[1] before: 1,10 | 2,20"
		c = "c(k*0,a?,b?) [1]->p(k) cascade [2]->p(u) set null +ci(2 desc,1): 1,1,20"
	)

	for _, test := range []struct {
		name  string
		steps []step
		// commit is the commit object of the steps, and nil if they leave nothing to commit.
		commit []string
		// state of the database after the steps.
		state string
	}{
		{
			name:   "should rename a column in the constraint and in the foreign keys that reference it, and list only the rename",
			steps:  []step{renameColumn("P", 1, "V")},
			commit: []string{"rename p column 1 to V"},
			state:  "c(k*0,a?,b?) [1]->p(k) cascade [2]->p(V) set null +ci(2 desc,1): 1,1,20\np(k*0,V) unique[1] before: 1,10 | 2,20",
		},
		{
			name:   "should rename a column of the primary key, one of an index, and one with a foreign key",
			steps:  []step{renameColumn("p", 0, "id"), renameColumn("c", 1, `x "y`), renameColumn("c", 2, "select")},
			commit: []string{"rename p column 0 to id", `rename c column 1 to x "y`, "rename c column 2 to select"},
			state:  "c(k*0,x \"y?,select?) [1]->p(id) cascade [2]->p(u) set null +ci(2 desc,1): 1,1,20\np(id*0,u) unique[1] before: 1,10 | 2,20",
		},
		{
			name:   "should rename a column to another case of its letters, and do nothing for the name that it has",
			steps:  []step{renameColumn("p", 1, "U"), renameColumn("c", 0, "k")},
			commit: []string{"rename p column 1 to U"},
			state:  "c(k*0,a?,b?) [1]->p(k) cascade [2]->p(U) set null +ci(2 desc,1): 1,1,20\np(k*0,U) unique[1] before: 1,10 | 2,20",
		},
		{
			name:   "should leave nothing for the name that a column has",
			steps:  []step{renameColumn("c", 0, "k")},
			commit: nil,
			state:  c + "\n" + p,
		},
		{
			name:   "should rename a table in the foreign keys that reference it, and write its rows under the new name, also those that it changed before",
			steps:  []step{upsert("p", 3, 30), renameTable("P", "é"), upsert("é", 4, 40), remove("é", false, 9)},
			commit: []string{"rename p to é", "upsert é [0 1] 3,30", "upsert é [0 1] 4,40"},
			state:  "c(k*0,a?,b?) [1]->é(k) cascade [2]->é(u) set null +ci(2 desc,1): 1,1,20\né(k*0,u) unique[1] before: 1,10 | 2,20 | 3,30 | 4,40",
		},
		{
			name:   "should rename a child with its index",
			steps:  []step{renameTable("c", "d"), remove("d", true, 1), createIndex("ck", "d", 0, 1)},
			commit: []string{"rename c to d", "delete d 1", "create index ck on d(0,1)"},
			state:  "d(k*0,a?,b?) [1]->p(k) cascade [2]->p(u) set null +ci(2 desc,1) +ck(0,1): \n" + p,
		},
		{
			name: "should keep the rows of two tables apart when a new one takes the old name of a renamed one",
			steps: []step{
				upsert("c", 5, nil, nil), renameTable("c", "old"), create("c", 1, "x"), upsert("c", 5), upsert("old", 6, nil, nil), remove("old", true, 1),
			},
			commit: []string{"rename c to old", "create c(x*0)", "delete old 1", "upsert old [0 1 2] 5,null,null", "upsert old [0 1 2] 6,null,null", "upsert c [0] 5"},
			state:  "c(x*0): 5\nold(k*0,a?,b?) [1]->p(k) cascade [2]->p(u) set null +ci(2 desc,1): 5,null,null | 6,null,null\n" + p,
		},
		{
			name:   "should list the usual rebuild of a table in its order",
			steps:  []step{create("n", 1, "k"), upsert("n", 1), dropTable("c"), renameTable("n", "c"), upsert("c", 2)},
			commit: []string{"create n(k*0)", "drop c", "rename n to c", "upsert c [0] 1", "upsert c [0] 2"},
			state:  "c(k*0): 1 | 2\n" + p,
		},
		{
			name:   "should swap the names of two columns, and reference the right one from a table that is created then",
			steps:  []step{renameColumn("p", 0, "t"), renameColumn("p", 1, "k"), renameColumn("p", 0, "u"), createWith(withKeys(tableOf("d", 1, "x"), keyTo(noAction, []uint32{0}, "p", "k"))), upsert("d", 20)},
			commit: []string{"rename p column 0 to t", "rename p column 1 to k", "rename p column 0 to u", "create d(x*0) [0]->p(k)", "upsert d [0] 20"},
			state:  "c(k*0,a?,b?) [1]->p(u) cascade [2]->p(k) set null +ci(2 desc,1): 1,1,20\nd(x*0) [0]->p(k): 20\np(u*0,k) unique[1] before: 1,10 | 2,20",
		},
		{
			name:   "should swap the names of two tables, and keep the rows of each",
			steps:  []step{renameTable("p", "x"), renameTable("c", "p"), renameTable("x", "c"), upsert("p", 7, 1, 10), upsert("c", 7, 70)},
			commit: []string{"rename p to x", "rename c to p", "rename x to c", "upsert c [0 1] 7,70", "upsert p [0 1 2] 7,1,10"},
			state:  "c(k*0,u) unique[1] before: 1,10 | 2,20 | 7,70\np(k*0,a?,b?) [1]->c(k) cascade [2]->c(u) set null +ci(2 desc,1): 1,1,20 | 7,1,10",
		},
		{
			name:   "should list both renames of a table that gets its name back",
			steps:  []step{renameTable("c", "d"), renameTable("d", "c")},
			commit: []string{"rename c to d", "rename d to c"},
			state:  c + "\n" + p,
		},
		{
			name:   "should add a column to a renamed table, rename it, and drop the table",
			steps:  []step{renameTable("c", "d"), addColumn("d", nullColumn("w")), renameColumn("d", 3, "v"), dropTable("d")},
			commit: []string{"rename c to d", "add d w?", "rename d column 3 to v", "drop d"},
			state:  p,
		},
		{
			name:   "should leave nothing of a table that it created, renamed, and dropped, also where another took its names",
			steps:  []step{create("n", 1, "k"), renameTable("n", "m"), renameColumn("m", 0, "l"), create("n", 1, "z"), dropTable("m"), renameTable("n", "m")},
			commit: []string{"create n(z*0)", "rename n to m"},
			state:  c + "\nm(z*0): \n" + p,
		},
		{
			name:   "should rename a table to the name of an index that it dropped, and create an index of the old name of the table",
			steps:  []step{dropIndex("ci"), renameTable("c", "ci"), createIndex("c", "ci", 1)},
			commit: []string{"drop index ci", "rename c to ci", "create index c on ci(1)"},
			state:  "ci(k*0,a?,b?) [1]->p(k) cascade [2]->p(u) set null +c(1): 1,1,20\n" + p,
		},
		{
			name:   "should rename a table that references itself",
			steps:  []step{createWith(withKeys(nullableTable(tableOf("s", 1, "k", "up"), 1), keyTo(setNull, []uint32{1}, "s", "k"))), upsert("s", 1, 1), renameTable("s", "r"), renameColumn("r", 0, "id")},
			commit: []string{"create s(k*0,up?) [1]->s(k) set null", "rename s to r", "rename r column 0 to id", "upsert r [0 1] 1,1"},
			state:  c + "\n" + p + "\nr(id*0,up?) [1]->r(id) set null: 1,1",
		},
		{
			name: "should list a table that it created and dropped where a column that it added to an older table referenced it",
			steps: []step{
				createWith(withUnique(tableOf("n", 1, "k", "u"), 0, []uint32{1})), renameTable("n", "m"), upsert("m", 1, 1),
				addKeyed("c", nullColumn("w"), keyTo(cascade, nil, "m", "u")), renameTable("c", "d"), dropTable("d"), dropTable("m"),
			},
			commit: []string{"create n(k*0,u) unique[1]", "rename n to m", "add c w? []->m(u) cascade", "rename c to d", "drop d", "drop m"},
			state:  p,
		},
		{
			name: "should leave nothing of tables that it created and dropped, where the first referenced itself by the name that the second took",
			steps: []step{
				createWith(withKeys(nullableTable(tableOf("s", 1, "k", "up"), 1), keyTo(noAction, []uint32{1}, "s", "k"))), renameTable("s", "r"),
				create("s", 1, "x"), dropTable("s"), dropTable("r"),
			},
			state: c + "\n" + p,
		},
		{
			name: "should go on without a rename that it refuses",
			steps: []step{
				refuseRenameColumn("x", 0, "z", core.ErrNoTable), refuseRenameColumn("p", 0, "U", core.ErrColumnExists),
				refuseRenameColumn("p", 2, "z", core.ErrInvalid), refuseRenameColumn("p", 0, "", core.ErrInvalid),
				refuseRenameTable("x", "z", core.ErrNoTable), refuseRenameTable("p", "C", core.ErrTableExists), refuseRenameTable("p", "P", core.ErrTableExists),
				refuseRenameTable("p", "CI", core.ErrIndexExists), refuseRenameTable("p", "S4QL_x", core.ErrReservedName), refuseRenameTable("p", "sqlite_x", core.ErrReservedName),
				refuseRenameTable("p", "", core.ErrInvalid), refuseRenameTable("p", "a\x00", core.ErrInvalid),
				upsert("p", 3, 30),
			},
			commit: []string{"upsert p [0 1] 3,30"},
			state:  c + "\np(k*0,u) unique[1] before: 1,10 | 2,20 | 3,30",
		},
		{
			name: "should leave nothing of the renames after a savepoint that it rolls back to, and write what follows under the old names",
			steps: []step{
				renameTable("c", "d"), savepoint, renameTable("d", "e"), renameColumn("e", 1, "z"), renameTable("p", "c"), upsert("c", 9, 9), rollbackTo,
				upsert("d", 2, 2, 10), upsert("p", 3, 30),
			},
			commit: []string{"rename c to d", "upsert d [0 1 2] 2,2,10", "upsert p [0 1] 3,30"},
			state:  "d(k*0,a?,b?) [1]->p(k) cascade [2]->p(u) set null +ci(2 desc,1): 1,1,20 | 2,2,10\np(k*0,u) unique[1] before: 1,10 | 2,20 | 3,30",
		},
		{
			name: "should bring back the changes of a created table that it dropped after a savepoint",
			steps: []step{
				create("n", 1, "k"), renameTable("n", "m"), upsert("m", 1), savepoint, dropTable("m"), create("m", 1, "z"), rollbackTo, renameColumn("m", 0, "l"),
			},
			commit: []string{"create n(k*0)", "rename n to m", "rename m column 0 to l", "upsert m [0] 1"},
			state:  c + "\nm(l*0): 1\n" + p,
		},
	} {
		t.Run(test.name+", and replay it to the same state", func(t *testing.T) {
			w := newWorld(t)
			d := w.serve(t, "a", core.Options{})
			transact(t, d, start...)
			is.Equal(t, c+"\n"+p, read(t, d))
			before := w.manifest(t).Head

			transact(t, d, test.steps...)
			log := w.commits(t)
			if test.commit == nil {
				is.Equal(t, before, w.manifest(t).Head)
			} else {
				is.Equal(t, 2, len(log))
				is.EqualSlice(t, test.commit, log[1])
			}
			is.Equal(t, test.state, read(t, d))
			is.Equal(t, test.state, cacheState(t, filepath.Join(w.dir, "a.db")))
			is.NotError(t, d.Close(t.Context()))
			for _, cache := range []string{"a", "b"} {
				d := w.serve(t, cache, core.Options{})
				is.Equal(t, test.state, read(t, d), cache)
				tx, err := d.Begin(t.Context())
				is.NotError(t, err)
				broken(false)(t, tx)
				is.NotError(t, tx.Rollback(t.Context()))
				is.NotError(t, d.Close(t.Context()))
			}
			is.Equal(t, test.state, modelOf(t, w).text())
		})
	}

	t.Run("should serve the old names to a read that began before the renames, and the new ones to the next", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, start...)
		rd, err := d.Reader(t.Context())
		is.NotError(t, err)
		r, err := rd.Read(t.Context())
		is.NotError(t, err)
		transact(t, d, renameTable("c", "d"), renameColumn("p", 1, "v"))
		ct, err := r.Table(t.Context(), "c")
		is.NotError(t, err)
		is.Equal(t, "c(k*0,a?,b?) [1]->p(k) cascade [2]->p(u) set null", describe(ct))
		_, err = r.Table(t.Context(), "d")
		is.Error(t, core.ErrNoTable, err)
		is.NotError(t, r.Close(t.Context()))
		is.Equal(t, "d(k*0,a?,b?) [1]->p(k) cascade [2]->p(v) set null +ci(2 desc,1): 1,1,20\np(k*0,v) unique[1] before: 1,10 | 2,20", read(t, d))
	})
}

func TestTx_Rename_limit(t *testing.T) {
	const limit = 1000
	options := core.Options{LengthLimit: limit}

	t.Run("should refuse a rename that makes the statement of an index or of a child too long for the cache, go on, and take one that is a byte shorter", func(t *testing.T) {
		for _, test := range []struct {
			name   string
			steps  []step
			rename func(tx *core.Tx, name string) error
			// fixed is the length of the longest row of the schema with a name of no byte, without the 24 bytes
			// beside its names and its statement, and times how often it holds the name.
			fixed, times int
		}{
			{"an index", []step{create("t", 1, "k", "v"), createIndex(strings.Repeat("i", 300), "t", 1, 0)},
				func(tx *core.Tx, name string) error { return tx.RenameTable(t.Context(), renameTableOf("t", name)) },
				300 + len(`create index "" on "" ("v", "k")`) + 300, 2},
			{"a child", []step{create("p", 1, "k"), createWith(withKeys(tableOf(strings.Repeat("c", 200), 1, "k"), keyTo(noAction, []uint32{0}, "p", "k")))},
				func(tx *core.Tx, name string) error {
					return tx.RenameColumn(t.Context(), renameColumnOf("p", 0, name))
				},
				3*200 + len(`create table "" ("k" int primary key references "p" ("") deferrable initially deferred) strict, without rowid`), 1},
			{"a table that references itself", []step{createWith(withKeys(nullableTable(tableOf("t", 1, "k", "up"), 1), keyTo(noAction, []uint32{1}, "t", "k")))},
				func(tx *core.Tx, name string) error { return tx.RenameTable(t.Context(), renameTableOf("t", name)) },
				len(`create table "" ("k" int primary key, "up" int references "" ("k") deferrable initially deferred) strict, without rowid`), 4},
		} {
			longest := (limit - 24 - test.fixed) / test.times
			w := newWorld(t)
			d := w.serve(t, "a", options)
			transact(t, d, test.steps...)
			transact(t, d, func(t *testing.T, tx *core.Tx) {
				err := test.rename(tx, strings.Repeat("n", longest+1))
				is.Error(t, core.ErrInvalid, err, test.name)
				is.Error(t, core.ErrTooLongForCache, err, test.name)
				is.Error(t, core.ErrTooLongForCache, test.rename(tx, strings.Repeat("n", limit/2)), test.name)
				is.Error(t, core.ErrTooLongForCache, test.rename(tx, strings.Repeat("n", limit+1)), test.name)
				is.NotError(t, test.rename(tx, strings.Repeat("n", longest)), test.name)
			})
			want := read(t, d)
			is.NotError(t, d.Close(t.Context()))
			d = w.serve(t, "b", options)
			is.Equal(t, want, read(t, d), test.name)
			is.NotError(t, d.Close(t.Context()))
		}
	})
}

func TestReplay_rename(t *testing.T) {
	for _, test := range []struct {
		name    string
		changes []*s4qlpb.Change
		cause   error
		why     string
	}{
		{name: "that renames a column of a table that does not exist", changes: []*s4qlpb.Change{renameColumnChange("t9", 0, "x")}, cause: core.ErrLogBroken, why: `it renames a column of the table "t9", which does not exist`},
		{name: "that renames a column outside the table", changes: []*s4qlpb.Change{renameColumnChange("t1", 2, "x")}, cause: core.ErrLogBroken, why: `it renames column 2 of the table "t1", which has 2 columns`},
		{name: "that renames a column to the name of another", changes: []*s4qlpb.Change{renameColumnChange("t1", 0, "V")}, cause: core.ErrLogBroken, why: `it renames the column "k" of the table "t1" to "V", and the table has the column "v"`},
		{name: "that renames a table twice", changes: []*s4qlpb.Change{renameTableChange("t1", "t3"), renameTableChange("t1", "t3")}, cause: core.ErrLogBroken, why: `it renames the table "t1", which does not exist`},
		{name: "that renames a table to the name of another", changes: []*s4qlpb.Change{renameTableChange("t1", "T2")}, cause: core.ErrLogBroken, why: `it renames the table "t1" to "T2", and the table "t2" exists`},
		{name: "that renames a table to the name of an index", changes: []*s4qlpb.Change{createIndexChange(indexOf("i", "t2", 1)), renameTableChange("t1", "I")}, cause: core.ErrLogBroken, why: `it renames the table "t1" to "I", and the index "i" exists`},
		{name: "that renames a table to a reserved name", changes: []*s4qlpb.Change{renameTableChange("t1", "S4QL_cache")}, cause: core.ErrLogBroken, why: `it renames the table "t1" to "S4QL_cache", which is reserved`},
		{name: "that renames the cache's own table", changes: []*s4qlpb.Change{renameTableChange("s4ql_cache", "x")}, cause: core.ErrLogBroken, why: `it renames the table "s4ql_cache", which does not exist`},
		{name: "that renames a table after it changed a row", changes: []*s4qlpb.Change{upsertRows("t1", []uint32{0, 1}, row(9, 9)), renameTableChange("t1", "t3")}, cause: format.ErrMalformed, why: "renames after a change of a row"},
		{name: "that writes a row under the old name of a table", changes: []*s4qlpb.Change{renameTableChange("t1", "t3"), upsertRows("t1", []uint32{0, 1}, row(9, 9))}, cause: core.ErrLogBroken, why: `it upserts rows of the table "t1", which does not exist`},
	} {
		t.Run("should stop and apply nothing for a commit object "+test.name, func(t *testing.T) {
			w := newWorld(t)
			l := newHandLog(t, w)
			l.base()
			l.publish()
			first := w.serve(t, "a", core.Options{})
			is.NotError(t, first.Close(t.Context()))
			base := l.head

			// A rename that the cache takes comes first, and must not stay.
			l.raw(nil, append([]*s4qlpb.Change{renameColumnChange("t2", 2, "first")}, test.changes...), nil)
			l.publish()
			d := w.open(t, "a", core.Options{})
			err := d.Wait(t.Context())
			is.Error(t, core.ErrStopped, err)
			is.Error(t, test.cause, err)
			is.True(t, strings.Contains(err.Error(), test.why), err.Error())
			position, got, err := cacheDump(filepath.Join(w.dir, "a.db"))
			is.NotError(t, err)
			is.Equal(t, base, position)
			is.Equal(t, baseState, show(got))
			is.NotError(t, d.Close(t.Context()))
		})
	}
}

// randomSchemas runs transactions of random changes of the schema and of rows, drawn from seed, over few
// names so that they collide, with savepoints that are rolled back, and compares each commit object, the
// instance after it, a kept cache that applies every few commits, and an empty cache that applies all, with
// the model. It gives the first difference, or "", and how many commits held each kind of change.
func randomSchemas(t *testing.T, seed uint64, bug string) (fault string, kinds map[string]int) {
	t.Helper()
	r := rand.New(rand.NewPCG(seed, 3))
	w := newWorld(t)
	var o core.Options
	if bug != "" {
		o = options(bug)
	}
	kinds = map[string]int{}
	d := w.serve(t, "a", o)
	defer func() { _ = d.Close(t.Context()) }()
	m := newState()
	tables, columns := []string{"a", "B", "c", "D"}, []string{"a", "u", "v", "W", "x"}
	pick := func(names []string) string { return names[r.IntN(len(names))] }

	// table of two or three columns, with a constraint of uniqueness that a foreign key can reference.
	table := func(name string, m *mtx) *s4qlpb.CreateTable {
		names := slices.Clone(columns)
		r.Shuffle(len(names), func(i, j int) { names[i], names[j] = names[j], names[i] })
		n := 2 + r.IntN(2)
		ct := nullableTable(tableOf(name, 1+r.IntN(n-1), names[:n]...), n-1)
		if r.IntN(2) == 0 {
			ct = withUnique(ct, r.IntN(2), []uint32{uint32(n - 1)})
		}
		for _, folded := range slices.Sorted(maps.Keys(m.now.tables)) {
			parent := m.now.tables[folded]
			if r.IntN(2) == 0 {
				continue
			}
			// The key of the table by its one column, or its constraint.
			at := parent.create.GetPrimaryKey()
			if u := parent.create.GetUnique(); len(u) > 0 && r.IntN(2) == 0 {
				at = u[0].GetColumns()
			}
			if len(at) == 1 {
				ct.SetForeignKeys(append(ct.GetForeignKeys(), keyTo(noAction, []uint32{uint32(n - 1)}, parent.create.GetTable(), parent.create.GetColumns()[at[0]].GetName())))
				break
			}
		}
		return ct
	}
	referenced := func(m *mtx, name string) bool {
		for folded, child := range m.now.tables {
			for _, k := range child.create.GetForeignKeys() {
				if folded != foldName(name) && foldName(k.GetParent()) == foldName(name) {
					return true
				}
			}
		}
		return false
	}
	// state that d serves, or its error.
	state := func(d *core.DB) string {
		r, err := startRead(t, d)
		if err != nil {
			return err.Error()
		}
		state, err := dump(t.Context(), r)
		if err := errors.Join(err, r.Close(t.Context())); err != nil {
			return err.Error()
		}
		return show(state)
	}
	differs := func(cache string) string {
		d := w.open(t, cache, o)
		defer func() { _ = d.Close(t.Context()) }()
		if err := d.Wait(t.Context()); err != nil {
			return fmt.Sprint("the cache ", cache, " after a replay: ", err)
		}
		if got, want := state(d), m.text(); got != want {
			return fmt.Sprint("the cache ", cache, " after a replay is\n", got, "\nand the model\n", want)
		}
		return ""
	}

	for commit := range 10 {
		tx, err := d.Begin(t.Context())
		is.NotError(t, err)
		mt := newTx(m)
		var saved *mtx
		for range 1 + r.IntN(14) {
			name := pick(tables)
			now := mt.now.tables[foldName(name)]
			var err, want error
			switch k := r.IntN(20); {
			case k == 0 && saved == nil:
				err, saved = tx.Savepoint(t.Context()), mt.clone()
			case k == 1 && saved != nil && r.IntN(2) == 0:
				err, saved = tx.Release(t.Context()), nil
			case k <= 2 && saved != nil:
				err = tx.RollbackTo(t.Context())
				mt, saved = saved, nil
			case now == nil:
				ct := table(name, mt)
				if mt.taken(name) == nil {
					want = map[bool]error{false: core.ErrTableExists}[mt.create(ct)]
				} else {
					want = mt.taken(name)
				}
				err = tx.CreateTable(t.Context(), ct)
			case k <= 4:
				err = tx.DropTable(t.Context(), name)
				if referenced(mt, name) {
					want = core.ErrReferenced
				} else {
					is.True(t, mt.drop(name))
				}
			case k <= 7:
				to := pick(tables)
				if r.IntN(8) == 0 {
					to = "i"
				}
				want = mt.renameTable(name, to)
				err = tx.RenameTable(t.Context(), renameTableOf(name, to))
			case k <= 11:
				position := r.IntN(len(now.create.GetColumns()))
				to := pick(columns)
				if r.IntN(2) == 0 {
					to = strings.ToUpper(to)
				}
				want = mt.renameColumn(name, now.create.GetColumns()[position].GetName(), to)
				err = tx.RenameColumn(t.Context(), renameColumnOf(name, position, to))
			case k == 12:
				c := intColumn(pick(columns), r.IntN(5))
				if r.IntN(3) == 0 {
					c = bareColumn(c.GetName())
				}
				var keys []*s4qlpb.ForeignKey
				for _, folded := range slices.Sorted(maps.Keys(mt.now.tables)) {
					parent := mt.now.tables[folded]
					if at := parent.create.GetPrimaryKey(); len(at) == 1 && r.IntN(3) == 0 {
						c = nullColumn(c.GetName())
						keys = append(keys, keyTo(cascade, nil, parent.create.GetTable(), parent.create.GetColumns()[at[0]].GetName()))
						break
					}
				}
				want = mt.addColumn(name, c, keys...)
				err = tx.AddColumn(t.Context(), s4qlpb.AddColumn_builder{Table: new(name), Column: c, ForeignKeys: keys}.Build())
			case k == 13:
				ci := indexOf("i", name, desc(r.IntN(len(now.create.GetColumns()))))
				if mt.dropIndex("i") {
					is.NotError(t, tx.DropIndex(t.Context(), "i"))
				}
				ci.SetTable(now.create.GetTable())
				want = mt.createIndex(ci)
				err = tx.CreateIndex(t.Context(), ci)
			default:
				// A row that breaks no key: NULL in the last column that takes it.
				values := make([]*s4qlpb.Value, len(now.create.GetColumns()))
				for i, c := range now.create.GetColumns() {
					if values[i] = row(r.IntN(6))[0]; c.GetNullable() {
						values[i] = row(nil)[0]
					}
				}
				err = tx.Upsert(t.Context(), name, values)
				if !mt.upsert(name, values) {
					want = core.ErrNoTable
				}
			}
			if (err == nil) != (want == nil) {
				if bug == "" {
					t.Fatalf("seed %v, commit %v: the core gives %v, and the model %v", seed, commit, err, want)
				}
				_ = tx.Rollback(t.Context())
				return fmt.Sprint("a call gives ", err), kinds
			}
			if want != nil {
				is.Error(t, want, err)
			}
		}
		if saved != nil {
			is.NotError(t, tx.Release(t.Context()))
		}
		effect := mt.effect()
		if err := tx.Commit(t.Context()); err != nil {
			return "the commit: " + err.Error(), kinds
		}
		m = mt.now
		if log := w.commits(t); bug == "" && len(effect) > 0 {
			is.EqualSlice(t, effect, log[len(log)-1], seed)
		}
		for _, kind := range []string{"create ", "drop ", "rename ", " column ", "add ", "upsert "} {
			if slices.ContainsFunc(effect, func(line string) bool { return strings.Contains(line, kind) }) {
				kinds[strings.TrimSpace(kind)]++
			}
		}
		if got := state(d); got != m.text() {
			return fmt.Sprint("the instance has\n", got, "\nand the model\n", m.text()), kinds
		}
		if commit%4 == 3 {
			is.NotError(t, d.Close(t.Context()))
			if fault := differs("kept"); fault != "" {
				return fault, kinds
			}
			d = w.serve(t, "a", o)
		}
	}
	is.NotError(t, d.Close(t.Context()))
	if bug == "" {
		is.Equal(t, m.text(), modelOf(t, w).text())
	}
	return differs("empty"), kinds
}

func TestTx_Commit_schemas_random(t *testing.T) {
	t.Run("should write what the model says, and have the model's tables in the instance and after replays onto a kept cache and into an empty one", func(t *testing.T) {
		seeds := 300
		if testing.Short() {
			seeds = 40
		}
		all := map[string]int{}
		for seed := range seeds {
			fault, kinds := randomSchemas(t, uint64(seed), "")
			is.Equal(t, "", fault, seed)
			for kind, n := range kinds {
				all[kind] += n
			}
		}
		for _, kind := range []string{"create", "drop", "rename", "column", "add", "upsert"} {
			is.True(t, all[kind] > seeds, fmt.Sprint(kind, " in ", all[kind], " commits"))
		}
	})

	for _, test := range []struct {
		bug string
		// faults, of which each fault that a seed finds has one.
		faults []string
	}{
		{"schemaPerTable", []string{"after a replay"}},
		{"renameForgotten", []string{"after a replay"}},
		{"renamesReversed", []string{"after a replay"}},
		{"renameUndoneKept", []string{"after a replay"}},
		{"renamedEntryKept", []string{"after a replay", "that the transaction created is gone", "a call gives", "the commit: "}},
		{"renameLegacy", []string{"after a replay", "does not have", "references"}},
		{"parentKept", []string{"its record of foreign key", "after a replay"}},
		{"renamedTwice", []string{"after a replay"}},
	} {
		t.Run("should find the planted bug "+test.bug, func(t *testing.T) {
			for seed := range uint64(300) {
				if fault, _ := randomSchemas(t, seed, test.bug); fault != "" {
					is.True(t, slices.ContainsFunc(test.faults, func(want string) bool { return strings.Contains(fault, want) }), fault)
					return
				}
			}
			t.Fatal("no seed found the bug")
		})
	}
}
