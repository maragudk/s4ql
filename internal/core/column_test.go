package core_test

import (
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite/faultvfs"
)

// column of the given name and type, that takes NULL and has no default.
func column(name string, typ s4qlpb.Type) *s4qlpb.Column {
	return s4qlpb.Column_builder{Name: new(name), Type: &typ, Nullable: new(true)}.Build()
}

// nullColumn is the integer column of the given name that takes NULL and has no default.
func nullColumn(name string) *s4qlpb.Column {
	return column(name, s4qlpb.Type_TYPE_INT)
}

// intColumn is the integer column of the given name that does not take NULL, with the default v.
func intColumn(name string, v int) *s4qlpb.Column {
	return s4qlpb.Column_builder{Name: new(name), Type: new(s4qlpb.Type_TYPE_INT), Default: constant(v)}.Build()
}

// bareColumn is the integer column of the given name that does not take NULL and has no default.
func bareColumn(name string) *s4qlpb.Column {
	return s4qlpb.Column_builder{Name: new(name), Type: new(s4qlpb.Type_TYPE_INT)}.Build()
}

// expressionColumn is the text column of the given name that takes NULL and whose default is e.
func expressionColumn(name string, e *s4qlpb.Expression) *s4qlpb.Column {
	return s4qlpb.Column_builder{Name: new(name), Type: new(s4qlpb.Type_TYPE_TEXT), Nullable: new(true), Default: e}.Build()
}

func addColumnOf(table string, c *s4qlpb.Column) *s4qlpb.AddColumn {
	return s4qlpb.AddColumn_builder{Table: new(table), Column: c}.Build()
}

func addColumn(table string, c *s4qlpb.Column) step {
	return func(t *testing.T, tx *core.Tx) {
		t.Helper()
		is.NotError(t, tx.AddColumn(t.Context(), addColumnOf(table, c)))
	}
}

// refuseColumn is the step of adding a column, which fails with an error that wraps cause.
func refuseColumn(table string, c *s4qlpb.Column, cause error) step {
	return func(t *testing.T, tx *core.Tx) {
		t.Helper()
		is.Error(t, cause, tx.AddColumn(t.Context(), addColumnOf(table, c)))
	}
}

func savepoint(t *testing.T, tx *core.Tx) {
	t.Helper()
	is.NotError(t, tx.Savepoint(t.Context()))
}

func rollbackTo(t *testing.T, tx *core.Tx) {
	t.Helper()
	is.NotError(t, tx.RollbackTo(t.Context()))
}

func release(t *testing.T, tx *core.Tx) {
	t.Helper()
	is.NotError(t, tx.Release(t.Context()))
}

func addColumnChange(table string, c *s4qlpb.Column) *s4qlpb.Change {
	return s4qlpb.Change_builder{AddColumn: addColumnOf(table, c)}.Build()
}

func dropColumn(table string, position int) step {
	return func(t *testing.T, tx *core.Tx) {
		t.Helper()
		is.NotError(t, tx.DropColumn(t.Context(), table, position))
	}
}

// refuseDrop is the step of dropping the column at position, which fails with an error that wraps cause and
// says why.
func refuseDrop(table string, position int, cause error, why string) step {
	return func(t *testing.T, tx *core.Tx) {
		t.Helper()
		err := tx.DropColumn(t.Context(), table, position)
		is.Error(t, cause, err)
		is.True(t, strings.Contains(err.Error(), why), err.Error())
	}
}

func dropColumnChange(table string, position uint32) *s4qlpb.Change {
	return s4qlpb.Change_builder{DropColumn: s4qlpb.DropColumn_builder{Table: new(table), Column: new(position)}.Build()}.Build()
}

func TestTx_AddColumn(t *testing.T) {
	// Each test starts from the table t1 with the rows 1,10 and 2,20 and the index i1 on v, from the
	// table t2 with a primary key of two columns and the row 1,1,100, and from the empty table t0.
	start := []step{
		create("t0", 1, "k", "v"),
		create("t1", 1, "k", "v"), upsert("t1", 1, 10), upsert("t1", 2, 20), createIndex("i1", "t1", 1),
		create("t2", 2, "a", "b", "c"), upsert("t2", 1, 1, 100),
	}
	const t0, t1, t2 = "t0(k*0,v): ", "t1(k*0,v) +i1(1): 1,10 | 2,20", "t2(a*0,b*1,c): 1,1,100"
	negativeZero := s4qlpb.Column_builder{Name: new("w"), Type: new(s4qlpb.Type_TYPE_REAL), Default: constant(math.Copysign(0, -1))}.Build()

	for _, test := range []struct {
		name  string
		steps []step
		// commit is the commit object of the steps, and nil if they leave nothing to commit.
		commit []string
		// state of the database after the steps.
		state string
	}{
		{
			name:   "should add a column without a default, which every older row holds NULL in, and list only the column",
			steps:  []step{addColumn("T1", nullColumn("w"))},
			commit: []string{"add t1 w?"},
			state:  t0 + "\nt1(k*0,v,w?) +i1(1): 1,10,null | 2,20,null\n" + t2,
		},
		{
			name:   "should add a column with a default, which every older row holds, to a table whose primary key has two columns",
			steps:  []step{addColumn("t2", intColumn("d", 7))},
			commit: []string{"add t2 d=7"},
			state:  t0 + "\n" + t1 + "\nt2(a*0,b*1,c,d=7): 1,1,100,7",
		},
		{
			name:   "should store a default of -0.0 with its sign",
			steps:  []step{addColumn("t1", negativeZero)},
			commit: []string{"add t1 w:real=r-0"},
			state:  t0 + "\nt1(k*0,v,w:real=r-0) +i1(1): 1,10,r-0 | 2,20,r-0\n" + t2,
		},
		{
			name:   "should add columns that need a table without rows to one that had none, and take rows of it",
			steps:  []step{addColumn("t0", bareColumn("w")), addColumn("t0", expressionColumn("e", goqiteID())), upsert("t0", 1, 2, 3, "x")},
			commit: []string{"add t0 w", `add t0 e:text?=concatenate("m_",lower(hex(x'00ff')))`, `upsert t0 [0 1 2 3] 1,2,3,"x"`},
			state:  `t0(k*0,v,w,e:text?=concatenate("m_",lower(hex(x'00ff')))): 1,2,3,"x"` + "\n" + t1 + "\n" + t2,
		},
		{
			name:   "should add such a column to a table without rows whose rows the transaction inserted and deleted again",
			steps:  []step{upsert("t0", 1, 2), remove("t0", true, 1), remove("t0", false, 5), addColumn("t0", bareColumn("w"))},
			commit: []string{"add t0 w"},
			state:  "t0(k*0,v,w): \n" + t1 + "\n" + t2,
		},
		{
			name:   "should list the columns before the rows that the transaction changed, whether before or after it added them, each with a value for every column",
			steps:  []step{upsert("t1", 3, 30), addColumn("t1", intColumn("w", 7)), remove("t1", true, 1), addColumn("t1", nullColumn("x")), upsert("t1", 4, 40, 8, 9)},
			commit: []string{"add t1 w=7", "add t1 x?", "delete t1 1", "upsert t1 [0 1 2 3] 3,30,7,null", "upsert t1 [0 1 2 3] 4,40,8,9"},
			state:  t0 + "\nt1(k*0,v,w=7,x?) +i1(1): 2,20,7,null | 3,30,7,null | 4,40,8,9\n" + t2,
		},
		{
			name:   "should list a column that is added to a table that the transaction created after its create, and before its rows",
			steps:  []step{create("t3", 2, "a", "b"), upsert("t3", 1, 2), addColumn("t3", intColumn("w", 7)), upsert("t3", 0, 0, 1)},
			commit: []string{"create t3(a*0,b*1)", "add t3 w=7", "upsert t3 [0 1 2] 0,0,1", "upsert t3 [0 1 2] 1,2,7"},
			state:  t0 + "\n" + t1 + "\n" + t2 + "\nt3(a*0,b*1,w=7): 0,0,1 | 1,2,7",
		},
		{
			name:   "should add a column that needs a table without rows to one that the transaction created and emptied",
			steps:  []step{create("t3", 1, "k"), upsert("t3", 1), remove("t3", true, 1), addColumn("t3", bareColumn("w"))},
			commit: []string{"create t3(k*0)", "add t3 w"},
			state:  t0 + "\n" + t1 + "\n" + t2 + "\nt3(k*0,w): ",
		},
		{
			name:   "should list a column that was added to a table that was then dropped before the drop, and no row",
			steps:  []step{addColumn("t1", nullColumn("w")), upsert("t1", 5, 5, 5), dropTable("t1")},
			commit: []string{"add t1 w?", "drop t1"},
			state:  t0 + "\n" + t2,
		},
		{
			name:   "should list each change in its order for a table that was given a column, dropped, created again, and given one",
			steps:  []step{addColumn("t1", nullColumn("w")), dropTable("t1"), create("t1", 1, "k"), upsert("t1", 1), addColumn("t1", intColumn("W", 3))},
			commit: []string{"add t1 w?", "drop t1", "create t1(k*0)", "add t1 W=3", "upsert t1 [0 1] 1,3"},
			state:  t0 + "\nt1(k*0,W=3): 1,3\n" + t2,
		},
		{
			name:   "should list the drops of indexes before the column and the created indexes after it, also one on the column, and keep the order of the indexes",
			steps:  []step{addColumn("t1", intColumn("w", 7)), createIndex("i2", "t1", desc(2), 1), dropIndex("i1"), createIndex("i3", "t1", 1)},
			commit: []string{"drop index i1", "add t1 w=7", "create index i2 on t1(2 desc,1)", "create index i3 on t1(1)"},
			state:  t0 + "\nt1(k*0,v,w=7) +i2(2 desc,1) +i3(1): 1,10,7 | 2,20,7\n" + t2,
		},
		{
			name:   "should list an index on an older table before nothing else, when the index was created before the column",
			steps:  []step{createIndex("i2", "t1", 1, 0), addColumn("t1", intColumn("w", 7))},
			commit: []string{"add t1 w=7", "create index i2 on t1(1,0)"},
			state:  t0 + "\nt1(k*0,v,w=7) +i1(1) +i2(1,0): 1,10,7 | 2,20,7\n" + t2,
		},
		{
			name: "should go on without a column that it refuses",
			steps: []step{
				refuseColumn("t9", nullColumn("w"), core.ErrNoTable),
				refuseColumn("t1", nullColumn("V"), core.ErrColumnExists),
				refuseColumn("t1", bareColumn("w"), core.ErrTableHasRows),
				refuseColumn("t1", expressionColumn("w", goqiteTime()), core.ErrTableHasRows),
				refuseColumn("t1", nullColumn(""), core.ErrInvalid),
				refuseColumn("t1", nil, core.ErrInvalid),
				refuseColumn("t1", expressionColumn("w", constant(1)), core.ErrInvalid),
				upsert("t1", 1, 11),
			},
			commit: []string{"upsert t1 [0 1] 1,11"},
			state:  t0 + "\nt1(k*0,v) +i1(1): 1,11 | 2,20\n" + t2,
		},
		{
			name: "should refuse a column that needs a table without rows on one that the transaction emptied, and take one that does not",
			steps: []step{
				remove("t2", true, 1, 1),
				refuseColumn("t2", bareColumn("w"), core.ErrTableEmptied),
				refuseColumn("t2", expressionColumn("w", goqiteTime()), core.ErrTableEmptied),
				addColumn("t2", intColumn("w", 7)),
			},
			commit: []string{"add t2 w=7", "delete t2 1,1"},
			state:  t0 + "\n" + t1 + "\nt2(a*0,b*1,c,w=7): ",
		},
		{
			name: "should add a column that needs a table without rows to one that was dropped and created again, whatever the first one held",
			steps: []step{
				remove("t2", true, 1, 1), dropTable("t2"), create("t2", 1, "k"), addColumn("t2", bareColumn("w")),
			},
			commit: []string{"drop t2", "create t2(k*0)", "add t2 w"},
			state:  t0 + "\n" + t1 + "\nt2(k*0,w): ",
		},
		{
			name:  "should leave nothing of a column when the transaction rolls back to a savepoint before it",
			steps: []step{savepoint, addColumn("t1", nullColumn("w")), upsert("t1", 5, 5, 5), rollbackTo},
			state: t0 + "\n" + t1 + "\n" + t2,
		},
		{
			name: "should keep the columns before a savepoint, and none after it, when the transaction rolls back to it and adds others",
			steps: []step{
				addColumn("t1", nullColumn("a")), addColumn("t1", nullColumn("b")), addColumn("t1", nullColumn("c")),
				savepoint, addColumn("t1", intColumn("d", 1)), rollbackTo,
				savepoint, addColumn("t1", intColumn("e", 2)), release,
			},
			commit: []string{"add t1 a?", "add t1 b?", "add t1 c?", "add t1 e=2"},
			state:  t0 + "\nt1(k*0,v,a?,b?,c?,e=2) +i1(1): 1,10,null,null,null,2 | 2,20,null,null,null,2\n" + t2,
		},
		{
			name: "should keep the column of a table that the transaction dropped after a savepoint that it rolls back to",
			steps: []step{
				addColumn("t1", intColumn("w", 7)), savepoint, dropTable("t1"), create("t1", 1, "k"), addColumn("t1", nullColumn("x")), rollbackTo,
			},
			commit: []string{"add t1 w=7"},
			state:  t0 + "\nt1(k*0,v,w=7) +i1(1): 1,10,7 | 2,20,7\n" + t2,
		},
		{
			name: "should leave a created table as it was when the transaction rolls back a column of it",
			steps: []step{
				create("t3", 1, "k"), upsert("t3", 1), savepoint, addColumn("t3", intColumn("w", 7)), rollbackTo, upsert("t3", 2),
			},
			commit: []string{"create t3(k*0)", "upsert t3 [0] 1", "upsert t3 [0] 2"},
			state:  t0 + "\n" + t1 + "\n" + t2 + "\nt3(k*0): 1 | 2",
		},
	} {
		t.Run(test.name+", and replay it to the same state", func(t *testing.T) {
			w := newWorld(t)
			d := w.serve(t, "a", core.Options{})
			transact(t, d, start...)
			before := w.manifest(t).Head

			transact(t, d, test.steps...)
			log := w.commits(t)
			if test.commit == nil {
				is.Equal(t, before, w.manifest(t).Head)
				is.Equal(t, 1, len(log))
			} else {
				is.Equal(t, 2, len(log))
				is.EqualSlice(t, test.commit, log[1])
			}
			is.Equal(t, test.state, read(t, d))
			is.Equal(t, test.state, cacheState(t, filepath.Join(w.dir, "a.db")))
			is.NotError(t, d.Close(t.Context()))

			// The cache opens again with the statement that SQLite keeps for the table, and an empty
			// one replays the log to the same state.
			for _, cache := range []string{"a", "b"} {
				d := w.serve(t, cache, core.Options{})
				is.Equal(t, test.state, read(t, d))
				is.NotError(t, d.Close(t.Context()))
				is.Equal(t, test.state, cacheState(t, filepath.Join(w.dir, cache+".db")))
			}
			is.Equal(t, test.state, modelOf(t, w).text())
		})
	}

	t.Run("should add a column of every type with each of its edges and with NULL as its default, and read it in the older rows and after a replay", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t", 1, "k"), upsert("t", 1))
		want := "1"
		var n int
		add := func(typ s4qlpb.Type, v *s4qlpb.Value) {
			c := column(fmt.Sprint("c", n), typ)
			c.SetDefault(literal(v))
			transact(t, d, addColumn("t", c))
			want += "," + text([]*s4qlpb.Value{v})
			n++
		}
		for _, typ := range types {
			for _, v := range edges[typ] {
				add(typ, v)
			}
			add(typ, row(nil)[0])
		}
		for _, cache := range []string{"a", "b"} {
			if cache != "a" {
				is.NotError(t, d.Close(t.Context()))
				d = w.serve(t, cache, core.Options{})
			}
			r, err := startRead(t, d)
			is.NotError(t, err)
			got, err := r.Get(t.Context(), "t", row(1))
			is.NotError(t, err)
			is.Equal(t, want, text(got))
			is.NotError(t, r.Close(t.Context()))
		}
	})

	t.Run("should take 2,000 columns and refuse one more", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t", 1, manyColumns(1999)...))
		transact(t, d, addColumn("t", nullColumn("x")), func(t *testing.T, tx *core.Tx) {
			err := tx.AddColumn(t.Context(), addColumnOf("t", nullColumn("y")))
			is.Error(t, core.ErrInvalid, err)
			is.True(t, strings.Contains(err.Error(), "a table of 2001 columns, where the limit is 2000"), err.Error())
		})
		is.NotError(t, d.Close(t.Context()))
		r, err := startRead(t, w.serve(t, "b", core.Options{}))
		is.NotError(t, err)
		ct, err := r.Table(t.Context(), "t")
		is.NotError(t, err)
		is.Equal(t, 2000, len(ct.GetColumns()))
		is.NotError(t, r.Close(t.Context()))
	})

	t.Run("should not change the column that it is given", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		given := proto.CloneOf(negativeZero)
		transact(t, d, append(start, addColumn("t1", given))...)
		is.True(t, proto.Equal(negativeZero, given) && math.Signbit(given.GetDefault().GetLiteral().GetReal()))
	})

	t.Run("should keep the constraints of uniqueness of a table and its unique indexes, also of the added column, and replay rows that exchange their values in the same commit", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		unique := func(ci *s4qlpb.CreateIndex) step {
			return func(t *testing.T, tx *core.Tx) { is.NotError(t, tx.CreateIndex(t.Context(), ci)) }
		}
		transact(t, d, createWith(withUnique(tableOf("t", 1, "k", "a", "b"), 1, []uint32{1}, []uint32{2, 1})), upsert("t", 1, 10, 1), upsert("t", 2, 20, 2), upsert("t", 3, 30, 3))
		transact(t, d,
			remove("t", true, 2), addColumn("t", intColumn("c", 7)), upsert("t", 1, 20, 2, 8), upsert("t", 2, 10, 1, 9),
			addColumn("t", nullColumn("d")), unique(uniqueOf("u", "t", 4)),
			createWith(withUnique(tableOf("n", 1, "k", "a"), 0, []uint32{1})), upsert("n", 1, 1), addColumn("n", nullColumn("c")), unique(uniqueOf("v", "n", 2)), upsert("n", 2, 2, 5),
			func(t *testing.T, tx *core.Tx) {
				notUnique(t, tx.Upsert(t.Context(), "t", row(4, 20, 9, 1, nil)), false, "t.a")
				notUnique(t, tx.Upsert(t.Context(), "n", row(3, 3, 5)), false, "n.c")
				is.NotError(t, tx.CreateIndex(t.Context(), uniqueOf("w", "t", 3)))
			},
		)
		want := read(t, d)
		is.True(t, strings.Contains(want, "1,20,2,8,null | 2,10,1,9,null | 3,30,3,7,null"), want)
		is.True(t, strings.Contains(want, "1,1,null | 2,2,5"), want)
		is.Equal(t, want, show(modelOf(t, w).dump()))
		is.NotError(t, d.Close(t.Context()))
		is.Equal(t, want, read(t, w.serve(t, "b", core.Options{})), "after a replay into an empty cache")
	})

	t.Run("should serve the state without the column to a read that began before it, on another connection", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, start...)
		r, err := startRead(t, d)
		is.NotError(t, err)
		// The read has looked the table up.
		_, err = r.Get(t.Context(), "t1", row(1))
		is.NotError(t, err)
		transact(t, d, addColumn("t1", intColumn("w", 7)), upsert("t1", 1, 11, 8))
		state, err := dump(t.Context(), r)
		is.NotError(t, err)
		is.Equal(t, t0+"\n"+t1+"\n"+t2, show(state))
		// The same connection reads the state with the column in its next read.
		is.NotError(t, r.Close(t.Context()))
		is.Equal(t, t0+"\nt1(k*0,v,w=7) +i1(1): 1,11,8 | 2,20,7\n"+t2, read(t, d))
	})

	t.Run("should not commit a write transaction that began before another instance added a column, replay the column under a read that is open, and give the instance the column when it serves again", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			a := w.openOn(t, "a", s, core.Options{})
			is.NotError(t, a.Wait(t.Context()))
			transact(t, a, start...)
			tx, err := a.Begin(t.Context())
			is.NotError(t, err)
			upsert("t1", 3, 30)(t, tx)
			r, err := startRead(t, a)
			is.NotError(t, err)

			// The holder is cut off until the other instance has the lease and has added the column.
			s.on("swap", "", drop, -1)
			s.on("get", "", drop, -1)
			b := w.serve(t, "b", core.Options{})
			transact(t, b, addColumn("t1", intColumn("w", 7)))
			s.clear()
			time.Sleep(6 * time.Second)

			err = tx.Commit(t.Context())
			is.Error(t, core.ErrNoLease, err)
			is.True(t, !errors.Is(err, core.ErrOutcomeUnknown))
			is.NotError(t, b.Close(t.Context()))
			is.NotError(t, a.Wait(t.Context()))
			const want = t0 + "\nt1(k*0,v,w=7) +i1(1): 1,10,7 | 2,20,7\n" + t2
			is.Equal(t, want, read(t, a))
			// The read that began before still has the rows and the columns of its beginning.
			state, err := dump(t.Context(), r)
			is.NotError(t, err)
			is.Equal(t, t0+"\nt1(k*0,v) +i1(1): 1,10 | 2,20\n"+t2, show(state))
			is.NotError(t, r.Close(t.Context()))
			// The instance writes with the column that it replayed into its cache.
			transact(t, a, upsert("t1", 3, 30, 8))
			is.Equal(t, strings.Replace(want, "2,20,7", "2,20,7 | 3,30,8", 1), read(t, a))
		})
	})
}

func TestTx_AddColumn_limit(t *testing.T) {
	const limit = 1000
	options := core.Options{LengthLimit: limit}
	textColumn := func(name string, bytes int) *s4qlpb.Column {
		c := column(name, s4qlpb.Type_TYPE_TEXT)
		if bytes > 0 {
			c.SetDefault(constant(strings.Repeat("d", bytes)))
		}
		return c
	}
	wide := []s4qlpb.Type{s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_TEXT}

	t.Run("should add a column with which the row of the table in the schema is as long as the limit, open the cache again and replay it, and refuse one a byte longer and go on", func(t *testing.T) {
		// 26 bytes are the most that the row has beside the statement for a name of one byte.
		n := limit - 26 - len(`create table "t" ("k" int primary key, "" int) strict, without rowid`)
		w := newWorld(t)
		d := w.serve(t, "a", options)
		transact(t, d, create("t", 1, "k"), upsert("t", 1))
		transact(t, d, func(t *testing.T, tx *core.Tx) {
			err := tx.AddColumn(t.Context(), addColumnOf("t", nullColumn(strings.Repeat("v", n+1))))
			is.Error(t, core.ErrInvalid, err)
			is.Error(t, core.ErrTooLongForCache, err)
			is.True(t, strings.Contains(err.Error(), "975 bytes with the column, in a row of 1001, where the limit is 1000"), err.Error())
		}, upsert("t", 2), addColumn("t", nullColumn(strings.Repeat("v", n))), upsert("t", 3, 4))
		is.NotError(t, d.Close(t.Context()))
		for _, cache := range []string{"a", "b"} {
			d := w.serve(t, cache, options)
			is.Equal(t, "t(k*0,"+strings.Repeat("v", n)+"?): 1,null | 2,null | 3,4", read(t, d))
			is.NotError(t, d.Close(t.Context()))
		}
	})

	t.Run("should count the constraints of uniqueness of the table to that length", func(t *testing.T) {
		// Of the longest table in the test before, with the column "u" and its constraint.
		n := limit - 26 - len(`create table "t" ("k" int primary key, "u" int not null, "" int, unique ("u")) strict, without rowid`)
		w := newWorld(t)
		d := w.serve(t, "a", options)
		transact(t, d, createWith(withUnique(tableOf("t", 1, "k", "u"), 0, []uint32{1})), upsert("t", 1, 1))
		transact(t, d, func(t *testing.T, tx *core.Tx) {
			err := tx.AddColumn(t.Context(), addColumnOf("t", nullColumn(strings.Repeat("v", n+1))))
			is.Error(t, core.ErrInvalid, err)
			is.Error(t, core.ErrTooLongForCache, err)
		}, addColumn("t", nullColumn(strings.Repeat("v", n))), upsert("t", 2, 2, 3))
		is.NotError(t, d.Close(t.Context()))
		is.Equal(t, "t(k*0,u,"+strings.Repeat("v", n)+"?) unique[1]: 1,1,null | 2,2,3", read(t, w.serve(t, "b", options)))
	})

	for _, test := range []struct {
		name string
		// before are the steps of an earlier transaction, and steps those of the one that adds the column.
		before, steps []step
	}{
		{
			name:   "that the transaction changed in an older table",
			before: []step{createWith(typedTable("t", wide...)), upsert("t", 1, "a")},
			steps:  []step{upsert("t", 1, strings.Repeat("x", 600))},
		},
		{
			name:  "of a table that the transaction created",
			steps: []step{createWith(typedTable("t", wide...)), upsert("t", 1, strings.Repeat("x", 600)), upsert("t", 2, "b")},
		},
	} {
		t.Run("should refuse a column that makes a row larger than the limit, "+test.name+", since the commit could not be replayed, and go on without it", func(t *testing.T) {
			w := newWorld(t)
			d := w.serve(t, "a", options)
			transact(t, d, test.before...)
			var want string
			transact(t, d, append(test.steps,
				refuseColumn("t", textColumn("w", 500), core.ErrTooBig),
				func(t *testing.T, tx *core.Tx) {
					state, err := dump(t.Context(), tx)
					is.NotError(t, err)
					want = show(state)
				},
				savepoint, addColumn("t", textColumn("w", 300)), rollbackTo,
				addColumn("t", nullColumn("w")), upsert("t", 3, "c", 5))...)
			is.True(t, strings.HasPrefix(want, "t(c0*0,c1:text): 1,"), want)
			state := read(t, d)
			is.NotError(t, d.Close(t.Context()))
			is.Equal(t, state, read(t, w.serve(t, "b", options)))
		})
	}

	t.Run("should refuse and take a column of a table with a key of two columns, whose row it writes again by both", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", options)
		ct := typedTable("t", s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_TEXT)
		ct.SetPrimaryKey([]uint32{0, 1})
		transact(t, d, createWith(ct), upsert("t", 1, 2, strings.Repeat("x", 600)), upsert("t", 1, 3, "b"),
			refuseColumn("t", textColumn("w", 500), core.ErrTooBig), addColumn("t", textColumn("w", 370)))
		state := read(t, d)
		is.NotError(t, d.Close(t.Context()))
		is.Equal(t, state, read(t, w.serve(t, "b", options)))
	})

	t.Run("should refuse a column that makes a later row larger than the limit where an earlier one is as large as the limit, and replay each commit that it takes", func(t *testing.T) {
		// Beside its two texts, the second row takes 6 bytes of header and 2 of its key.
		const largest = 1000 - 300 - 6 - 2
		for n := largest - 5; n < largest+10; n++ {
			t.Run(fmt.Sprint(n), func(t *testing.T) {
				w := newWorld(t)
				d := w.serve(t, "a", options)
				transact(t, d, createWith(typedTable("t", wide...)), upsert("t", 1, strings.Repeat("x", n)), upsert("t", 1000, strings.Repeat("x", n)), func(t *testing.T, tx *core.Tx) {
					err := tx.AddColumn(t.Context(), addColumnOf("t", textColumn("w", 300)))
					if n > largest {
						is.Error(t, core.ErrTooBig, err)
						return
					}
					is.NotError(t, err)
				})
				state := read(t, d)
				is.NotError(t, d.Close(t.Context()))
				is.Equal(t, state, read(t, w.serve(t, "b", options)))
			})
		}
	})

	t.Run("should add a column that makes a row of an earlier commit larger than the limit, which the log holds without it, and read it", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", options)
		x := strings.Repeat("x", 600)
		transact(t, d, createWith(typedTable("t", wide...)), upsert("t", 1, x), upsert("t", 2, "b"))
		transact(t, d, upsert("t", 2, "c"), addColumn("t", textColumn("w", 500)))
		is.NotError(t, d.Close(t.Context()))
		for _, cache := range []string{"a", "b"} {
			d := w.serve(t, cache, options)
			r, err := startRead(t, d)
			is.NotError(t, err)
			got, err := r.Get(t.Context(), "t", row(1))
			is.NotError(t, err)
			is.Equal(t, text(row(1, x, strings.Repeat("d", 500))), text(got))
			is.NotError(t, r.Close(t.Context()))
			is.NotError(t, d.Close(t.Context()))
		}
	})
}

func TestReplay_addColumn(t *testing.T) {
	t.Run("should read no page of the older rows when a replay adds a column", func(t *testing.T) {
		vfs, err := faultvfs.New()
		is.NotError(t, err)
		w := newWorld(t)
		// The rows take more pages than the open and the replay read.
		const rows = 1000
		a := w.serve(t, "a", core.Options{})
		transact(t, a, func(t *testing.T, tx *core.Tx) {
			is.NotError(t, tx.CreateTable(t.Context(), typedTable("t", s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_INT)))
			for i := range rows {
				is.NotError(t, tx.Upsert(t.Context(), "t", row(fmt.Sprintf("%0900d", i), i)))
			}
		})
		is.NotError(t, a.Close(t.Context()))
		b := w.serve(t, "b", core.Options{})
		is.NotError(t, b.Close(t.Context()))
		a = w.serve(t, "a", core.Options{})
		transact(t, a, addColumn("t", intColumn("w", 7)))
		want := read(t, a)
		is.NotError(t, a.Close(t.Context()))

		vfs.Fail(faultvfs.Fault{Ops: faultvfs.Read, Files: faultvfs.MainDB | faultvfs.WAL, After: 100, Times: 1})
		o := core.Options{}
		o.VFS = vfs.Name()
		b = w.serve(t, "b", o)
		vfs.Fail(faultvfs.Fault{})
		is.Equal(t, 0, vfs.Failures(), "the replay read the older rows")
		is.Equal(t, want, read(t, b))
		is.NotError(t, b.Close(t.Context()))
		is.NotError(t, vfs.Close())
	})

	t.Run("should add a column before and after other changes of its table, also where the core never puts it", func(t *testing.T) {
		w := newWorld(t)
		l := newHandLog(t, w)
		l.base()
		l.commit(func(cw *format.CommitWriter) {
			is.NotError(t, cw.UpsertRow("t1", []uint32{0, 1}, row(3, 30)))
			is.NotError(t, cw.AddColumn(addColumnOf("T1", intColumn("w", 7))))
			is.NotError(t, cw.UpsertRow("t1", []uint32{2, 1, 0}, row(8, 40, 4)))
			is.NotError(t, cw.DeleteRow("t2", row(1, 1)))
			is.NotError(t, cw.AddColumn(addColumnOf("t2", bareColumn("w"))))
		})
		l.publish()
		const want = "t1(k*0,v,w=7): 1,10,7 | 2,20,7 | 3,30,7 | 4,40,8\nt2(a*0,b*1,c,w): "
		is.Equal(t, want, read(t, w.serve(t, "a", core.Options{})))
		is.Equal(t, want, cacheState(t, filepath.Join(w.dir, "a.db")))
	})

	for _, test := range []struct {
		name    string
		changes []*s4qlpb.Change
		cause   error
		why     string
	}{
		{name: "that adds a column to a table that does not exist", changes: []*s4qlpb.Change{addColumnChange("t9", nullColumn("w"))}, cause: core.ErrLogBroken, why: `it adds a column to the table "t9", which does not exist`},
		{name: "that adds a column to a table that it dropped", changes: []*s4qlpb.Change{dropTableChange("t2"), addColumnChange("t2", nullColumn("w"))}, cause: core.ErrLogBroken, why: `"t2", which does not exist`},
		{name: "that adds a column to the cache's own table", changes: []*s4qlpb.Change{addColumnChange("s4ql_cache", nullColumn("w"))}, cause: core.ErrLogBroken, why: `"s4ql_cache", which does not exist`},
		{name: "that adds a column that the table has", changes: []*s4qlpb.Change{addColumnChange("t1", nullColumn("V"))}, cause: core.ErrLogBroken, why: `it adds the column "V" to the table "t1", which has the column "v"`},
		{name: "that adds a column twice", changes: []*s4qlpb.Change{addColumnChange("t1", nullColumn("w")), addColumnChange("t1", nullColumn("w"))}, cause: core.ErrLogBroken, why: `which has the column "w"`},
		{name: "that adds a column that does not take NULL and has no default to a table with rows", changes: []*s4qlpb.Change{addColumnChange("t1", bareColumn("w"))}, cause: core.ErrLogBroken, why: `it adds the column "w" to the table "t1", whose rows have no value for it`},
		{name: "that adds a column whose default is computed to a table with rows", changes: []*s4qlpb.Change{addColumnChange("t1", expressionColumn("w", goqiteTime()))}, cause: core.ErrLogBroken, why: `whose rows have no value for it`},
		{name: "that adds such a column to a table before it deletes its rows", changes: []*s4qlpb.Change{addColumnChange("t2", bareColumn("w")), deleteRows("t2", row(1, 1))}, cause: core.ErrLogBroken, why: `whose rows have no value for it`},
		{name: "that adds a column to a table of as many columns as SQLite takes", changes: []*s4qlpb.Change{createTable(tableOf("wide", 1, manyColumns(2000)...)), addColumnChange("wide", nullColumn("w"))}, cause: core.ErrLogBroken, why: `which has 2000 columns, where the limit is 2000`},
		{name: "that adds a column without a name", changes: []*s4qlpb.Change{addColumnChange("t1", nullColumn(""))}, cause: format.ErrMalformed, why: "empty"},
	} {
		t.Run("should stop and apply nothing for a commit object "+test.name, func(t *testing.T) {
			w := newWorld(t)
			l := newHandLog(t, w)
			l.base()
			l.publish()
			first := w.serve(t, "a", core.Options{})
			is.NotError(t, first.Close(t.Context()))
			base := l.head

			// A change that the cache takes comes first, and must not stay.
			l.raw(nil, append([]*s4qlpb.Change{addColumnChange("t1", intColumn("first", 1))}, test.changes...), nil)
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

func TestTx_DropColumn(t *testing.T) {
	// Each test starts from the table t1 with two rows, an index on its last column, and a column that was
	// added after the first row, and from t2 with a primary key of its last and its second column.
	start := []step{
		create("t1", 1, "k", "a", "b"), upsert("t1", 1, 10, 100), addColumn("t1", intColumn("d", 7)), upsert("t1", 2, 20, 200, 8), createIndex("i1", "t1", desc(3)),
		createWith(s4qlpb.CreateTable_builder{Table: new("t2"), Columns: []*s4qlpb.Column{bareColumn("x"), bareColumn("m"), bareColumn("y"), bareColumn("n")}, PrimaryKey: []uint32{3, 1}}.Build()),
		upsert("t2", 1, 2, 3, 4),
	}
	const t1, t2 = "t1(k*0,a,b,d=7) +i1(3 desc): 1,10,100,7 | 2,20,200,8", "t2(x,m*1,y,n*0): 1,2,3,4"

	for _, test := range []struct {
		name  string
		steps []step
		// commit is the commit object of the steps, and nil if they leave nothing to commit.
		commit []string
		// state of the database after the steps.
		state string
	}{
		{
			name:   "should drop a column with its values, keep the implied default of another in an older row, move the positions of an index, and list only the drop",
			steps:  []step{dropColumn("T1", 1)},
			commit: []string{"drop column 1 of t1"},
			state:  "t1(k*0,b,d=7) +i1(2 desc): 1,100,7 | 2,200,8\n" + t2,
		},
		{
			name:   "should drop the columns before, between, and after those of a primary key in another order",
			steps:  []step{dropColumn("t2", 2), dropColumn("t2", 0), upsert("t2", 5, 6)},
			commit: []string{"drop column 2 of t2", "drop column 0 of t2", "upsert t2 [0 1] 5,6"},
			state:  t1 + "\nt2(m*1,n*0): 2,4 | 5,6",
		},
		{
			name:   "should drop the last columns that are not in the primary key, and keep the rows",
			steps:  []step{dropIndex("i1"), dropColumn("t1", 3), dropColumn("t1", 2), dropColumn("t1", 1), upsert("t1", 3), remove("t1", true, 1)},
			commit: []string{"drop index i1", "drop column 3 of t1", "drop column 2 of t1", "drop column 1 of t1", "delete t1 1", "upsert t1 [0] 3"},
			state:  "t1(k*0): 2 | 3\n" + t2,
		},
		{
			name:   "should give the rows the default of a column that is added under the name of a dropped one, and no value of the dropped one",
			steps:  []step{dropColumn("t1", 1), addColumn("t1", defaultColumn("a", s4qlpb.Type_TYPE_TEXT, "new"))},
			commit: []string{"drop column 1 of t1", `add t1 a:text?="new"`},
			state:  `t1(k*0,b,d=7,a:text?="new") +i1(2 desc): 1,100,7,"new" | 2,200,8,"new"` + "\n" + t2,
		},
		{
			name:   "should list the drop of a column that the transaction added, after it",
			steps:  []step{addColumn("t1", nullColumn("w")), upsert("t1", 1, 11, 101, 9, 5), dropColumn("t1", 4)},
			commit: []string{"add t1 w?", "drop column 4 of t1", "upsert t1 [0 1 2 3] 1,11,101,9"},
			state:  "t1(k*0,a,b,d=7) +i1(3 desc): 1,11,101,9 | 2,20,200,8\n" + t2,
		},
		{
			name:   "should list the drop before the rows that the transaction changed before and after it, each without the column",
			steps:  []step{upsert("t1", 3, 30, 300, 9), remove("t1", true, 1), dropColumn("t1", 1), upsert("t1", 4, 400, 9)},
			commit: []string{"drop column 1 of t1", "delete t1 1", "upsert t1 [0 1 2] 3,300,9", "upsert t1 [0 1 2] 4,400,9"},
			state:  "t1(k*0,b,d=7) +i1(2 desc): 2,200,8 | 3,300,9 | 4,400,9\n" + t2,
		},
		{
			name:   "should list the changes of several tables in the order in which the transaction made them",
			steps:  []step{dropColumn("t2", 0), create("t3", 1, "k", "v"), dropColumn("t1", 1), upsert("t3", 1, 2), dropColumn("t3", 1), dropColumn("t2", 1)},
			commit: []string{"drop column 0 of t2", "create t3(k*0,v)", "drop column 1 of t1", "drop column 1 of t3", "drop column 1 of t2", "upsert t3 [0] 1"},
			state:  "t1(k*0,b,d=7) +i1(2 desc): 1,100,7 | 2,200,8\nt2(m*1,n*0): 2,4\nt3(k*0): 1",
		},
		{
			name:   "should list an index that the transaction created before the drop with the positions after it",
			steps:  []step{createIndex("i2", "t1", 3, 2), dropColumn("t1", 1), dropIndex("i1")},
			commit: []string{"drop index i1", "drop column 1 of t1", "create index i2 on t1(2,1)"},
			state:  "t1(k*0,b,d=7) +i2(2,1): 1,100,7 | 2,200,8\n" + t2,
		},
		{
			name:   "should list the drop of a column of an older table that was then dropped before the drop, and nothing of a table that it created and dropped",
			steps:  []step{dropColumn("t1", 1), dropTable("t1"), create("t3", 1, "k", "v"), dropColumn("t3", 1), dropTable("t3")},
			commit: []string{"drop column 1 of t1", "drop t1"},
			state:  t2,
		},
		{
			name: "should go on without a drop that it refuses",
			steps: []step{
				refuseDrop("t9", 0, core.ErrNoTable, "t9"),
				refuseDrop("t1", 4, core.ErrInvalid, `the column at position 4 of the table "t1", which has 4 columns`),
				refuseDrop("t1", -1, core.ErrInvalid, "position -1"),
				refuseDrop("t1", 0, core.ErrColumnHeld, `the column "k" of the table "t1", by the primary key`),
				refuseDrop("t2", 1, core.ErrColumnHeld, "by the primary key"),
				refuseDrop("t1", 3, core.ErrColumnHeld, `the column "d" of the table "t1", by the index "i1"`),
				upsert("t1", 1, 11, 101, 9),
			},
			commit: []string{"upsert t1 [0 1 2 3] 1,11,101,9"},
			state:  "t1(k*0,a,b,d=7) +i1(3 desc): 1,11,101,9 | 2,20,200,8\n" + t2,
		},
		{
			name:  "should leave nothing of a drop when the transaction rolls back to a savepoint before it",
			steps: []step{savepoint, dropColumn("t1", 1), upsert("t1", 5, 5, 5), rollbackTo},
			state: t1 + "\n" + t2,
		},
		{
			name: "should keep the drops before a savepoint, and none after it, when the transaction rolls back to it",
			steps: []step{
				dropColumn("t2", 0), savepoint, dropColumn("t2", 1), dropColumn("t1", 1), rollbackTo, savepoint, dropColumn("t1", 2), release,
			},
			commit: []string{"drop column 0 of t2", "drop column 2 of t1"},
			state:  "t1(k*0,a,d=7) +i1(2 desc): 1,10,7 | 2,20,8\nt2(m*1,y,n*0): 2,3,4",
		},
	} {
		t.Run(test.name+", and replay it to the same state", func(t *testing.T) {
			w := newWorld(t)
			d := w.serve(t, "a", core.Options{})
			transact(t, d, start...)
			is.Equal(t, t1+"\n"+t2, read(t, d))
			before := w.manifest(t).Head
			// Another instance is behind by the commit of the steps alone when it serves again.
			is.NotError(t, d.Close(t.Context()))
			is.NotError(t, w.serve(t, "warm", core.Options{}).Close(t.Context()))
			d = w.serve(t, "a", core.Options{})

			transact(t, d, test.steps...)
			log := w.commits(t)
			if test.commit == nil {
				is.Equal(t, before, w.manifest(t).Head)
			} else {
				is.Equal(t, 2, len(log))
				is.EqualSlice(t, test.commit, log[1])
			}
			is.Equal(t, test.state, read(t, d))
			is.NotError(t, d.Close(t.Context()))
			for _, cache := range []string{"a", "warm", "empty"} {
				d := w.serve(t, cache, core.Options{})
				is.Equal(t, test.state, read(t, d))
				is.NotError(t, d.Close(t.Context()))
				is.Equal(t, test.state, cacheState(t, filepath.Join(w.dir, cache+".db")))
			}
			is.Equal(t, test.state, modelOf(t, w).text())
		})
	}

	t.Run("should keep the constraints of uniqueness and the foreign keys of the other columns with their actions, drop the keys of the column, and refuse a column that one of them holds", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		parent := withUnique(tableOf("p", 1, "k", "u"), 0, []uint32{1})
		child := withUnique(nullableTable(tableOf("c", 1, "k", "a", "b", "e", "f", "g"), 1, 2, 3, 4, 5), 0, []uint32{3, 5})
		key := func(action s4qlpb.DeleteAction, constraint bool, position uint32, parent, column string) *s4qlpb.ForeignKey {
			k := s4qlpb.ForeignKey_builder{Columns: []uint32{position}, Parent: new(parent), ParentColumns: []string{column}, OnDelete: new(action)}.Build()
			if constraint {
				k.SetTableConstraint(true)
			}
			return k
		}
		child.SetForeignKeys([]*s4qlpb.ForeignKey{
			key(s4qlpb.DeleteAction_DELETE_ACTION_CASCADE, false, 1, "p", "k"),
			key(s4qlpb.DeleteAction_DELETE_ACTION_SET_NULL, false, 2, "p", "u"),
			key(s4qlpb.DeleteAction_DELETE_ACTION_NO_ACTION, true, 4, "c", "k"),
		})
		transact(t, d, createWith(parent), createWith(child), upsert("p", 1, 10), upsert("c", 1, 1, 10, 3, nil, 5), upsert("c", 2, nil, nil, 4, 1, 5))
		transact(t, d,
			refuseDrop("c", 3, core.ErrColumnHeld, "by a constraint of uniqueness"),
			refuseDrop("c", 5, core.ErrColumnHeld, "by a constraint of uniqueness"),
			refuseDrop("c", 4, core.ErrColumnHeld, "by a foreign key of the table"),
			refuseDrop("p", 1, core.ErrColumnHeld, "by a constraint of uniqueness"),
			dropColumn("c", 1),
			func(t *testing.T, tx *core.Tx) {
				references, err := tx.References(t.Context(), "p")
				is.NotError(t, err)
				is.Equal(t, 1, len(references))
				is.Equal(t, "{c [1] [1] DELETE_ACTION_SET_NULL UPDATE_ACTION_UNSPECIFIED}", fmt.Sprint(references[0]))
			},
		)
		want := read(t, d)
		is.True(t, strings.Contains(want, ": 1,10,3,null,5 | 2,null,4,1,5"), want)
		is.Equal(t, want, show(modelOf(t, w).dump()))
		is.NotError(t, d.Close(t.Context()))
		d = w.serve(t, "b", core.Options{})
		is.Equal(t, want, read(t, d))
		// The parent can go once no key references it, although the child does.
		transact(t, d, func(t *testing.T, tx *core.Tx) { is.Error(t, core.ErrReferenced, tx.DropTable(t.Context(), "p")) }, dropColumn("c", 1), dropTable("p"))
		is.Equal(t, "c(k*0,e?,f?,g?) unique[1 3]", strings.Split(read(t, d), " foreign")[0][:len("c(k*0,e?,f?,g?) unique[1 3]")])
		is.NotError(t, d.Close(t.Context()))
	})

	t.Run("should drop the column in a replay, and not in the instance, with the planted fault of a rollback to a savepoint that leaves the drop in the commit", func(t *testing.T) {
		w := newWorld(t)
		var options core.Options
		options.Plant("dropNotRolledBack")
		d := w.serve(t, "a", options)
		transact(t, d, start...)
		transact(t, d, savepoint, dropColumn("t1", 1), rollbackTo, upsert("t2", 9, 9, 9, 9))
		want := read(t, d)
		is.NotError(t, d.Close(t.Context()))
		d = w.serve(t, "empty", core.Options{})
		is.True(t, want != read(t, d))
		is.NotError(t, d.Close(t.Context()))
	})

	t.Run("should refuse a drop after which a row holds a default that makes it larger than the limit, go on, and drop the column once the row is gone, also in a replay of the row", func(t *testing.T) {
		options := core.Options{LengthLimit: 1000}
		w := newWorld(t)
		d := w.serve(t, "a", options)
		added := s4qlpb.Column_builder{Name: new("w"), Type: new(s4qlpb.Type_TYPE_TEXT), Nullable: new(true), Default: constant(strings.Repeat("d", 500))}.Build()
		transact(t, d, createWith(typedTable("t", s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_INT)), upsert("t", 1, strings.Repeat("x", 600), 5), upsert("t", 2, "b", 6))
		transact(t, d, addColumn("t", added))
		// Another instance replays the drop with the row in its cache.
		is.NotError(t, d.Close(t.Context()))
		is.NotError(t, w.serve(t, "warm", options).Close(t.Context()))
		d = w.serve(t, "a", options)
		transact(t, d, refuseDrop("t", 2, core.ErrTooBig, "string or blob too big"), upsert("t", 3, "c", 7, nil))
		transact(t, d, remove("t", true, 1), dropColumn("t", 2))
		want := read(t, d)
		is.True(t, strings.HasSuffix(want, `3,"c",null`), want)
		is.NotError(t, d.Close(t.Context()))
		for _, cache := range []string{"warm", "empty"} {
			d := w.serve(t, cache, options)
			is.Equal(t, want, read(t, d))
			is.NotError(t, d.Close(t.Context()))
		}
	})

	t.Run("should serve the state with the column to a read that began before the drop, on another connection", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, start...)
		r, err := startRead(t, d)
		is.NotError(t, err)
		_, err = r.Get(t.Context(), "t1", row(1))
		is.NotError(t, err)
		transact(t, d, dropColumn("t1", 1), upsert("t1", 1, 101, 9))
		state, err := dump(t.Context(), r)
		is.NotError(t, err)
		is.Equal(t, t1+"\n"+t2, show(state))
		is.NotError(t, r.Close(t.Context()))
		is.Equal(t, "t1(k*0,b,d=7) +i1(2 desc): 1,101,9 | 2,200,8\n"+t2, read(t, d))
	})
}

// defaultColumn is the column of the given name and type that takes NULL and has the default v.
func defaultColumn(name string, typ s4qlpb.Type, v any) *s4qlpb.Column {
	c := column(name, typ)
	c.SetDefault(constant(v))
	return c
}

func TestReplay_dropColumn(t *testing.T) {
	t.Run("should drop columns before and after other changes of tables, also where the core never puts them", func(t *testing.T) {
		w := newWorld(t)
		l := newHandLog(t, w)
		l.base()
		l.commit(func(cw *format.CommitWriter) {
			is.NotError(t, cw.CreateIndex(indexOf("i2", "t2", 1)))
			is.NotError(t, cw.DropColumn("T2", 2))
			is.NotError(t, cw.AddColumn(addColumnOf("t2", intColumn("c", 7))))
			is.NotError(t, cw.DropColumn("t1", 1))
			is.NotError(t, cw.UpsertRow("t1", []uint32{0}, row(3)))
		})
		l.publish()
		const want = "t1(k*0): 1 | 2 | 3\nt2(a*0,b*1,c=7) +i2(1): 1,1,7"
		is.Equal(t, want, read(t, w.serve(t, "a", core.Options{})))
		is.Equal(t, want, cacheState(t, filepath.Join(w.dir, "a.db")))
	})

	for _, test := range []struct {
		name    string
		changes []*s4qlpb.Change
		cause   error
		why     string
	}{
		{name: "that drops a column of a table that does not exist", changes: []*s4qlpb.Change{dropColumnChange("t9", 1)}, cause: core.ErrLogBroken, why: `it drops a column of the table "t9", which does not exist`},
		{name: "that drops a column that the table does not have", changes: []*s4qlpb.Change{dropColumnChange("t1", 3)}, cause: core.ErrLogBroken, why: `it drops column 3 of the table "t1", which has 3 columns`},
		{name: "that drops a column of the primary key", changes: []*s4qlpb.Change{dropColumnChange("t1", 0)}, cause: core.ErrLogBroken, why: `it drops the column "k" of the table "t1", which the primary key holds`},
		{name: "that drops a column of an index", changes: []*s4qlpb.Change{createIndexChange(indexOf("i", "t1", 1)), dropColumnChange("t1", 1)}, cause: core.ErrLogBroken, why: `it drops the column "v" of the table "t1", which the index "i" holds`},
		{name: "that upserts a row with the column that it drops", changes: []*s4qlpb.Change{dropColumnChange("t1", 1), upsertRows("t1", []uint32{0, 1, 2}, row(1, 1, 1))}, cause: core.ErrLogBroken, why: `it upserts column 2 of the table "t1", which has 2 columns`},
		{name: "that drops a column after a row", changes: []*s4qlpb.Change{upsertRows("t1", []uint32{0, 1}, row(1, 1)), dropColumnChange("t1", 1)}, cause: format.ErrMalformed, why: "drop_column comes after a change of rows"},
	} {
		t.Run("should stop and apply nothing for a commit object "+test.name, func(t *testing.T) {
			w := newWorld(t)
			l := newHandLog(t, w)
			l.base()
			l.publish()
			first := w.serve(t, "a", core.Options{})
			is.NotError(t, first.Close(t.Context()))
			base := l.head

			// A change that the cache takes comes first, and must not stay.
			l.raw(nil, append([]*s4qlpb.Change{addColumnChange("t1", intColumn("first", 1))}, test.changes...), nil)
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
