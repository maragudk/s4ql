package core_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/ctxtest"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
)

const (
	noAction = s4qlpb.DeleteAction_DELETE_ACTION_NO_ACTION
	cascade  = s4qlpb.DeleteAction_DELETE_ACTION_CASCADE
	setNull  = s4qlpb.DeleteAction_DELETE_ACTION_SET_NULL
)

// keyTo is a foreign key of the columns at the positions, none for the key of an added column, to the
// columns of the parent.
func keyTo(action s4qlpb.DeleteAction, columns []uint32, parent string, parentColumns ...string) *s4qlpb.ForeignKey {
	k := s4qlpb.ForeignKey_builder{Columns: columns, Parent: new(parent), ParentColumns: parentColumns, OnDelete: new(action)}.Build()
	if len(columns) > 1 {
		return asConstraint(k)
	}
	return k
}

// updating gives the foreign key k the cascade for an update, and returns k.
func updating(k *s4qlpb.ForeignKey) *s4qlpb.ForeignKey {
	k.SetOnUpdate(s4qlpb.UpdateAction_UPDATE_ACTION_CASCADE)
	return k
}

// asConstraint makes the foreign key k one that was written after the columns, as one of several columns always
// is, and returns k.
func asConstraint(k *s4qlpb.ForeignKey) *s4qlpb.ForeignKey {
	k.SetTableConstraint(true)
	return k
}

// withKeys gives the table the foreign keys, and returns it.
func withKeys(ct *s4qlpb.CreateTable, keys ...*s4qlpb.ForeignKey) *s4qlpb.CreateTable {
	ct.SetForeignKeys(keys)
	return ct
}

// addKeyed column c, with the foreign keys, to the table.
func addKeyed(table string, c *s4qlpb.Column, keys ...*s4qlpb.ForeignKey) step {
	return func(t *testing.T, tx *core.Tx) {
		t.Helper()
		is.NotError(t, tx.AddColumn(t.Context(), s4qlpb.AddColumn_builder{Table: new(table), Column: c, ForeignKeys: keys}.Build()))
	}
}

// broken fails the test unless [core.Tx.ForeignKeysBroken] gives want.
func broken(want bool) step {
	return func(t *testing.T, tx *core.Tx) {
		t.Helper()
		got, err := tx.ForeignKeysBroken(t.Context())
		is.NotError(t, err)
		is.Equal(t, want, got)
	}
}

// family is the table p with the unique column u, and its child c, whose columns a, b, and d reference it.
func family() []step {
	return []step{
		createWith(withUnique(tableOf("p", 1, "k", "u"), 0, []uint32{1})),
		createWith(withKeys(nullableTable(tableOf("c", 1, "k", "a", "b", "d"), 1, 2, 3),
			keyTo(cascade, []uint32{1}, "p", "k"), keyTo(setNull, []uint32{2}, "p", "u"), keyTo(noAction, []uint32{3}, "p", "k"))),
	}
}

func TestTx_CreateTable_foreignKeys(t *testing.T) {
	t.Run("should hold the keys of a table in the cache and in the log, and read them back after a restart and after a replay", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, append(family(),
			createWith(tableOf("q", 2, "x", "y")),
			createWith(withKeys(withUnique(nullableTable(tableOf("e", 1, "k", "a", "b", "up"), 1, 2, 3), 0, []uint32{1}),
				updating(keyTo(cascade, []uint32{1, 2}, "Q", "Y", "x")), keyTo(setNull, []uint32{3}, "E", "K"), updating(keyTo(noAction, []uint32{1}, "p", "k")), keyTo(cascade, []uint32{2, 1}, "q", "x", "y"))),
			upsert("p", 1, 10), upsert("q", 5, 1), upsert("c", 1, 1, 10, nil), upsert("e", 1, 1, 5, 1),
		)...)
		const want = "c(k*0,a?,b?,d?) [1]->p(k) cascade [2]->p(u) set null [3]->p(k): 1,1,10,null\n" +
			"e(k*0,a?,b?,up?) unique[1] [1 2]->q(y,x) cascade on update cascade [1]->p(k) on update cascade [2 1]->q(x,y) cascade [3]->e(k) set null: 1,1,5,1\n" +
			"p(k*0,u) unique[1]: 1,10\n" +
			"q(x*0,y*1): 5,1"
		is.Equal(t, want, read(t, d))
		is.Equal(t, want, cacheState(t, filepath.Join(w.dir, "a.db")))
		is.Equal(t, want, show(modelOf(t, w).dump()))
		is.NotError(t, d.Close(t.Context()))
		again := w.serve(t, "a", core.Options{})
		is.Equal(t, want, read(t, again), "after a restart")
		is.NotError(t, again.Close(t.Context()))
		is.Equal(t, want, read(t, w.serve(t, "b", core.Options{})), "after a replay into an empty cache")
	})

	t.Run("should declare each key in the cache deferred and without its actions, those of one column with their column", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, createWith(tableOf("p", 2, "k", "l")), createWith(withKeys(nullableTable(withUnique(tableOf("c", 1, "k", "a", "b"), 0, []uint32{1}), 1, 2),
			keyTo(cascade, []uint32{1, 2}, "p", "k", "l"), updating(keyTo(setNull, []uint32{2}, "c", "a")), keyTo(cascade, []uint32{2}, "c", "k"))))
		is.NotError(t, d.Close(t.Context()))
		c, err := sqlite.Open(filepath.Join(w.dir, "a.db"))
		is.NotError(t, err)
		defer func() { is.NotError(t, c.Close()) }()
		is.EqualSlice(t, []string{`CREATE TABLE "c" ("k" int primary key, "a" int, "b" int references "c" ("a") deferrable initially deferred references "c" ("k") deferrable initially deferred` +
			`, unique ("a"), foreign key ("a", "b") references "p" ("k", "l") deferrable initially deferred) strict, without rowid`}, rowsOf(t, c, "select sql from sqlite_schema where name = 'c'"))
		is.EqualSlice(t, []string{"c 0 c set null cascade", "c 1 c cascade no action", "c 2 p cascade no action"}, rowsOf(t, c, "select child || ' ' || id || ' ' || parent || ' ' || on_delete || ' ' || on_update from s4ql_foreign_keys order by child, id"))
	})

	t.Run("should refuse a key whose parent, or whose parent columns, are not there, not unique together, or of other types", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		write(t, d, func(tx *core.Tx) {
			is.NotError(t, tx.CreateTable(t.Context(), withUnique(typedTable("p", s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_INTEGER), 0, []uint32{1, 2})))
			for _, test := range []struct {
				key *s4qlpb.ForeignKey
				why string
			}{
				{keyTo(noAction, []uint32{1}, "zz", "k"), `to the table "zz", which does not exist`},
				{keyTo(noAction, []uint32{1}, "p", "zz"), `to the column "zz" of the table "p", which does not have it`},
				{keyTo(noAction, []uint32{1}, "p", "c1"), `which is of another type`},
				{keyTo(noAction, []uint32{1}, "p", "c2"), `that are not unique together`},
				{keyTo(noAction, []uint32{1, 2}, "p", "c0", "c2"), `that are not unique together`},
				{keyTo(noAction, []uint32{1}, "c", "a"), `that are not unique together`},
				{keyTo(noAction, []uint32{7}, "p", "c0"), `column`},
			} {
				err := tx.CreateTable(t.Context(), withKeys(tableOf("c", 1, "k", "a", "b"), test.key))
				is.Error(t, core.ErrInvalid, err, test.why)
				is.True(t, strings.Contains(err.Error(), test.why), err.Error())
			}
			// INT and INTEGER are one type, and a unique index does it as a constraint does, in any order.
			ct := withKeys(typedTable("c", s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_TEXT), keyTo(noAction, []uint32{0}, "p", "c0"), keyTo(noAction, []uint32{1, 2}, "p", "c2", "c1"))
			is.NotError(t, tx.CreateTable(t.Context(), ct))
			is.NotError(t, tx.CreateIndex(t.Context(), uniqueOf("i", "p", 2)))
			is.NotError(t, tx.CreateTable(t.Context(), withKeys(tableOf("c2", 1, "k"), keyTo(noAction, []uint32{0}, "p", "c2"))))
		})
	})
}

// rowsOf the one column of text that the query sql gives on c.
func rowsOf(t *testing.T, c *sqlite.Conn, sql string) []string {
	t.Helper()
	s, err := c.Prepare(sql)
	is.NotError(t, err)
	rows := []string{}
	for {
		ok, err := s.Step()
		is.NotError(t, err)
		if !ok {
			break
		}
		rows = append(rows, s.ColumnText(0))
	}
	is.NotError(t, s.Finalize())
	return rows
}

func TestTx_AddColumn_foreignKeys(t *testing.T) {
	t.Run("should add a column with its keys to a table with others, and replay it", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, createWith(tableOf("p", 1, "k")), createWith(tableOf("q", 2, "k", "l")), upsert("p", 1), upsert("q", 1, 1),
			createWith(withKeys(tableOf("c", 1, "k", "a", "b"), keyTo(cascade, []uint32{1, 2}, "q", "k", "l"), keyTo(noAction, []uint32{1}, "p", "k"))), upsert("c", 1, 1, 1))
		transact(t, d, addKeyed("c", nullColumn("e"), keyTo(setNull, nil, "p", "K"), keyTo(cascade, nil, "C", "k")), upsert("c", 2, 1, 1, 1),
			create("n", 1, "k"), addKeyed("n", nullColumn("e"), updating(keyTo(cascade, nil, "p", "k"))), addColumn("c", nullColumn("f")))
		const want = "c(k*0,a,b,e?,f?) [1 2]->q(k,l) cascade [1]->p(k) [3]->c(k) cascade [3]->p(k) set null: 1,1,1,null,null | 2,1,1,1,null\n" +
			"n(k*0,e?) [1]->p(k) cascade on update cascade: \np(k*0): 1\nq(k*0,l*1): 1,1"
		is.Equal(t, want, read(t, d))
		is.Equal(t, want, cacheState(t, filepath.Join(w.dir, "a.db")))
		is.Equal(t, want, show(modelOf(t, w).dump()))
		is.NotError(t, d.Close(t.Context()))
		again := w.serve(t, "a", core.Options{})
		is.Equal(t, want, read(t, again), "after a restart")
		is.NotError(t, again.Close(t.Context()))
		is.Equal(t, want, read(t, w.serve(t, "b", core.Options{})), "after a replay into an empty cache")
	})

	t.Run("should take a default other than NULL only on a table without rows, also one that the transaction emptied", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("p", 1, "k"), upsert("p", 7), create("c", 1, "k"), upsert("c", 1))
		add := s4qlpb.AddColumn_builder{Table: new("c"), Column: intColumn("a", 7), ForeignKeys: []*s4qlpb.ForeignKey{keyTo(noAction, nil, "p", "k")}}.Build()
		write(t, d, func(tx *core.Tx) {
			is.Error(t, core.ErrTableHasRows, tx.AddColumn(t.Context(), add))
			remove("c", true, 1)(t, tx)
			is.NotError(t, tx.AddColumn(t.Context(), add))
			upsert("c", 2, 7)(t, tx)
		})
		const want = "c(k*0,a=7) [1]->p(k): 2,7\np(k*0): 7"
		is.Equal(t, want, read(t, d))
		is.NotError(t, d.Close(t.Context()))
		is.Equal(t, want, read(t, w.serve(t, "b", core.Options{})))
	})

	t.Run("should refuse a key that Tx.CreateTable refuses, and change nothing", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("p", 1, "k", "v"), create("c", 1, "k"))
		write(t, d, func(tx *core.Tx) {
			for _, k := range []*s4qlpb.ForeignKey{keyTo(noAction, nil, "zz", "k"), keyTo(noAction, nil, "p", "v"), keyTo(noAction, nil, "p", "zz"), keyTo(noAction, nil, "c", "a")} {
				is.Error(t, core.ErrInvalid, tx.AddColumn(t.Context(), s4qlpb.AddColumn_builder{Table: new("c"), Column: nullColumn("a"), ForeignKeys: []*s4qlpb.ForeignKey{k}}.Build()))
			}
		})
		is.Equal(t, "c(k*0): \np(k*0,v): ", read(t, d))
	})
}

func TestTx_DropTable_referenced(t *testing.T) {
	t.Run("should refuse to drop a table that another references, and drop it after its children, and one that references itself", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, append(family(), upsert("p", 1, 1), upsert("c", 1, 1, 1, 1),
			createWith(withKeys(nullableTable(tableOf("s", 1, "k", "up"), 1), keyTo(cascade, []uint32{1}, "s", "k"))), upsert("s", 1, nil), upsert("s", 2, 1), upsert("s", 3, 3))...)
		write(t, d, func(tx *core.Tx) {
			err := tx.DropTable(t.Context(), "P")
			is.Error(t, core.ErrReferenced, err)
			is.True(t, strings.Contains(err.Error(), `the table "p", by the table "c"`), err.Error())
			is.NotError(t, tx.DropTable(t.Context(), "s"))
			is.NotError(t, tx.DropTable(t.Context(), "c"))
			is.NotError(t, tx.DropTable(t.Context(), "p"))
			broken(false)(t, tx)
			is.NotError(t, tx.CreateTable(t.Context(), tableOf("c", 1, "k")))
		})
		is.Equal(t, "c(k*0): ", read(t, d))
		is.NotError(t, d.Close(t.Context()))
		is.Equal(t, "c(k*0): ", read(t, w.serve(t, "b", core.Options{})))
	})
}

func TestTx_DropTable_ended(t *testing.T) {
	// Each row references the row before, by a key of one column and by one of two. No index finds either.
	rows := []step{
		createWith(withKeys(withUnique(nullableTable(tableOf("s", 1, "k", "u", "up", "a", "b"), 2, 3, 4), 0, []uint32{1, 0}),
			keyTo(cascade, []uint32{2}, "s", "k"), keyTo(noAction, []uint32{3, 4}, "s", "u", "k"))),
		upsert("s", 0, 0, nil, nil, nil),
	}
	for k := 1; k < 1000; k++ {
		rows = append(rows, upsert("s", k, 7*k, k-1, 7*(k-1), k-1))
	}

	t.Run("should stop between two steps with the error of a context that ends, and leave the transaction as it was", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, rows...)
		before := read(t, d)
		whole := ctxtest.EndAtErr(t.Context(), math.MaxInt)
		write(t, d, func(tx *core.Tx) {
			is.NotError(t, tx.DropTable(whole, "s"))
			is.NotError(t, tx.CreateTable(t.Context(), tableOf("s", 1, "k")))
			is.NotError(t, tx.DropTable(t.Context(), "s"))
			is.NotError(t, tx.CreateTable(t.Context(), tableOf("gone", 1, "k")))
		})
		is.Equal(t, "gone(k*0): ", read(t, d))
		is.NotError(t, d.Close(t.Context()))
		is.Equal(t, "gone(k*0): ", read(t, w.serve(t, "b", core.Options{})))

		w = newWorld(t)
		d = w.serve(t, "a", core.Options{})
		transact(t, d, rows...)
		within := 0
		for n := 1; n <= whole.Calls(); n++ {
			write(t, d, func(tx *core.Tx) {
				ctx := ctxtest.EndAtErr(t.Context(), n)
				is.Error(t, context.Canceled, tx.DropTable(ctx, "s"))
				if strings.HasSuffix(ctx.EndedBy(), ".emptyBeforeDrop") {
					within++
				}
				// The transaction goes on, with every row, no key broken, and no index that the drop made.
				broken(false)(t, tx)
				upsert("s", 999, 7*999, nil, nil, nil)(t, tx)
				upsert("s", 999, 7*999, 998, 7*998, 998)(t, tx)
			})
		}
		// The rows take ten steps, and the last look finds none.
		is.True(t, within >= 11, fmt.Sprint(within))
		is.Equal(t, before, read(t, d))
		is.NotError(t, d.Close(t.Context()))
		is.Equal(t, before, read(t, w.serve(t, "b", core.Options{})))
	})
}

func TestTx_DropIndex_referenced(t *testing.T) {
	t.Run("should refuse to drop the one unique index with the columns that a key references, and drop it once another has them", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("p", 1, "k", "a", "b"))
		write(t, d, func(tx *core.Tx) {
			is.NotError(t, tx.CreateIndex(t.Context(), uniqueOf("i", "p", 1, 2)))
			is.NotError(t, tx.CreateIndex(t.Context(), uniqueOf("j", "p", 1)))
			is.NotError(t, tx.CreateTable(t.Context(), withKeys(tableOf("c", 1, "k", "x", "y"), keyTo(noAction, []uint32{1, 2}, "p", "b", "a"))))
			is.Error(t, core.ErrReferenced, tx.DropIndex(t.Context(), "I"))
			is.NotError(t, tx.DropIndex(t.Context(), "j"))
			is.NotError(t, tx.CreateIndex(t.Context(), uniqueOf("l", "p", 2, 1)))
			is.NotError(t, tx.DropIndex(t.Context(), "i"))
			is.Error(t, core.ErrReferenced, tx.DropIndex(t.Context(), "l"))
		})
		transact(t, d, upsert("p", 1, 1, 2), upsert("c", 1, 2, 1))
		is.Equal(t, "c(k*0,x,y) [1 2]->p(b,a): 1,2,1\np(k*0,a,b) ++l(2,1): 1,1,2", read(t, d))
	})
}

func TestTx_References(t *testing.T) {
	t.Run("should give the keys to a table from the child that was created last to the first, the one that the child declares last first, and forget them when the schema changes", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, append(family(), createWith(withKeys(nullableTable(tableOf("B", 1, "k", "x"), 1), keyTo(setNull, []uint32{1}, "P", "K"))),
			createWith(withKeys(nullableTable(tableOf("d", 1, "k", "x"), 1), keyTo(setNull, []uint32{1}, "P", "K"))))...)
		write(t, d, func(tx *core.Tx) {
			references := func(table string) []string {
				all, err := tx.References(t.Context(), table)
				is.NotError(t, err)
				texts := []string{}
				for _, r := range all {
					texts = append(texts, fmt.Sprintf("%v%v%v%v", r.Child, r.Columns, r.Parent, deleteText(r.OnDelete)))
				}
				return texts
			}
			is.EqualSlice(t, []string{"d[1][0]set null", "B[1][0]set null", "c[3][0]no action", "c[2][1]set null", "c[1][0]cascade"}, references("p"))
			is.EqualSlice(t, []string{}, references("c"))
			is.NotError(t, tx.DropTable(t.Context(), "b"))
			is.EqualSlice(t, []string{"d[1][0]set null", "c[3][0]no action", "c[2][1]set null", "c[1][0]cascade"}, references("p"))
			_, err := tx.References(t.Context(), "zz")
			is.Error(t, core.ErrNoTable, err)
		})
	})
}

func deleteText(a s4qlpb.DeleteAction) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimPrefix(a.String(), "DELETE_ACTION_"), "_", " "))
}

func TestTx_Children(t *testing.T) {
	t.Run("should give the children of the values one by one, each read as a row, as the transaction changes them, with and without an index", func(t *testing.T) {
		for _, test := range []struct {
			name  string
			index []any
			want  []string
			again bool
		}{
			{"no index", nil, []string{"1,2,1,1", "2,0,1,1", "2,1,1,1"}, false},
			{"an index of the key", []any{2, 3}, []string{"1,2,1,1", "2,0,1,1", "2,1,1,1"}, true},
			{"an index of a part of the key and more", []any{2, 1}, []string{"1,2,1,1", "2,0,1,1", "2,1,1,1"}, false},
			// The children come in the order of the index, so that each is found without a look at the others.
			{"an index of the key and more", []any{3, 2, 1}, []string{"2,0,1,1", "2,1,1,1", "1,2,1,1"}, true},
		} {
			t.Run(test.name, func(t *testing.T) {
				w := newWorld(t)
				d := w.serve(t, "a", core.Options{})
				transact(t, d, createWith(tableOf("p", 2, "k", "l")), upsert("p", 1, 1), upsert("p", 1, 2), upsert("p", 5, 5),
					createWith(withKeys(nullableTable(tableOf("c", 2, "a", "b", "x", "y"), 2, 3), keyTo(cascade, []uint32{3, 2}, "p", "k", "l"))),
					upsert("c", 2, 1, 1, 1), upsert("c", 1, 2, 1, 1), upsert("c", 1, 1, 2, 1), upsert("c", 1, 3, nil, 1), upsert("c", 2, 0, 1, 1), upsert("c", 9, 9, 5, 5))
				if test.index != nil {
					transact(t, d, createIndex("i", "c", test.index...))
				}
				write(t, d, func(tx *core.Tx) {
					all, err := tx.References(t.Context(), "p")
					is.NotError(t, err)
					is.Equal(t, 1, len(all))
					children := func(r core.Reference, of []*s4qlpb.Value, change func(row []*s4qlpb.Value)) ([]string, error) {
						var got []string
						for next, err := range tx.Children(t.Context(), r, of) {
							if err != nil {
								return got, err
							}
							got = append(got, text(next))
							change(next)
						}
						return got, nil
					}
					remove := func(next []*s4qlpb.Value) {
						_, err := tx.Delete(t.Context(), "c", next[:2])
						is.NotError(t, err)
					}
					keep := func([]*s4qlpb.Value) {}

					is.NotError(t, tx.Savepoint(t.Context()))
					before := tx.RowsRead()
					got, err := children(all[0], row(1, 1), remove)
					is.NotError(t, err)
					is.EqualSlice(t, test.want, got)
					is.Equal(t, int64(3), tx.RowsRead()-before)
					got, err = children(all[0], row(1, 2), func(next []*s4qlpb.Value) {
						is.NotError(t, tx.Upsert(t.Context(), "c", row(1, 1, nil, 1)))
					})
					is.NotError(t, err)
					is.EqualSlice(t, []string{"1,1,2,1"}, got)
					got, err = children(all[0], row(1, nil), remove)
					is.NotError(t, err)
					is.Equal(t, 0, len(got))

					// A change of one child can take others, as an action below it does.
					is.NotError(t, tx.RollbackTo(t.Context()))
					got, err = children(all[0], row(1, 1), func([]*s4qlpb.Value) {
						for _, key := range [][]*s4qlpb.Value{row(2, 0), row(1, 2), row(2, 1)} {
							_, err := tx.Delete(t.Context(), "c", key)
							is.NotError(t, err)
						}
					})
					is.NotError(t, err)
					is.EqualSlice(t, test.want[:1], got)

					for next, err := range tx.Children(t.Context(), all[0], row(5, 5)) {
						is.NotError(t, err)
						is.Equal(t, "9,9,5,5", text(next))
						break
					}
					// A child that stays as it is would come again and again by an index.
					_, err = children(all[0], row(5, 5), keep)
					is.Equal(t, test.again, errors.Is(err, core.ErrInvalid))
					_, err = children(all[0], row(1), keep)
					is.Error(t, core.ErrInvalid, err)
					_, err = children(all[0], row("1", 1), keep)
					is.Error(t, core.ErrInvalid, err)
					_, err = children(core.Reference{Child: "zz"}, nil, keep)
					is.Error(t, core.ErrNoTable, err)
				})
			})
		}
	})

	t.Run("should give the keys of the children as they are when it is called, in the order of the primary key, with and without an index", func(t *testing.T) {
		for _, index := range [][]any{nil, {2, 3}, {3, 2, 1}} {
			w := newWorld(t)
			d := w.serve(t, "a", core.Options{})
			transact(t, d, createWith(tableOf("p", 2, "k", "l")), upsert("p", 1, 1), upsert("p", 1, 2),
				createWith(withKeys(nullableTable(tableOf("c", 2, "a", "b", "x", "y"), 2, 3), updating(keyTo(noAction, []uint32{3, 2}, "p", "k", "l")))),
				upsert("c", 2, 1, 1, 1), upsert("c", 1, 2, 1, 1), upsert("c", 1, 1, 2, 1), upsert("c", 1, 3, nil, 1), upsert("c", 2, 0, 1, 1))
			if index != nil {
				transact(t, d, createIndex("i", "c", index...))
			}
			write(t, d, func(tx *core.Tx) {
				all, err := tx.References(t.Context(), "p")
				is.NotError(t, err)
				is.Equal(t, s4qlpb.UpdateAction_UPDATE_ACTION_CASCADE, all[0].OnUpdate)
				var got []string
				is.NotError(t, tx.ChildKeys(t.Context(), all[0], row(1, 1), func(k *core.KeySet) error {
					for key, err := range k.All(t.Context()) {
						is.NotError(t, err)
						got = append(got, text(key))
						// A row that gets the values while the set is read is not in it, and one that goes still is.
						upsert("c", 9, 9, 1, 1)(t, tx)
						if text(key) == "1,2" {
							remove("c", true, 2, 0)(t, tx)
						}
					}
					for _, test := range []struct {
						key  []*s4qlpb.Value
						want bool
					}{{row(2, 0), true}, {row(1, 2), true}, {row(9, 9), false}, {row(1, 1), false}} {
						has, err := k.Has(t.Context(), test.key)
						is.NotError(t, err)
						is.Equal(t, test.want, has, text(test.key))
					}
					_, err := k.Has(t.Context(), row(1))
					is.Error(t, core.ErrInvalid, err)
					return nil
				}))
				is.EqualSlice(t, []string{"1,2", "2,0", "2,1"}, got)
				for _, of := range [][]*s4qlpb.Value{row(7, 7), row(1, nil)} {
					is.NotError(t, tx.ChildKeys(t.Context(), all[0], of, func(*core.KeySet) error { t.Fatal("a set without a key"); return nil }))
				}
				fault := errors.New("the caller's")
				is.Error(t, fault, tx.ChildKeys(t.Context(), all[0], row(1, 1), func(*core.KeySet) error { return fault }))
				is.Error(t, core.ErrInvalid, tx.ChildKeys(t.Context(), all[0], row(1), func(*core.KeySet) error { return nil }))
				var after *core.KeySet
				is.NotError(t, tx.ChildKeys(t.Context(), all[0], row(1, 1), func(k *core.KeySet) error { after = k; return nil }))
				_, err = after.Has(t.Context(), row(1, 1))
				is.Error(t, core.ErrInvalid, err)
			})
		}
	})

	t.Run("should find each child without a look at the others, also where another index has a part of the foreign key", func(t *testing.T) {
		for _, test := range []struct {
			name    string
			key     []uint32
			indexes [][]any
			plan    string
		}{
			// Many rows can have the same value in the first column of the primary key, and in those of i.
			{"no index of the foreign key", []uint32{0, 2}, [][]any{{2, 3}}, "SEARCH t USING PRIMARY KEY (k=? AND id=?)"},
			{"an index of the foreign key", []uint32{0, 2}, [][]any{{2, 0}}, "SEARCH t USING INDEX i (l=? AND k=?)"},
			{"an index that goes on with the primary key", []uint32{0, 2}, [][]any{{2}}, "SEARCH t USING INDEX i (l=? AND k=?)"},
			{"an index of the foreign key and another that has all columns", []uint32{0, 2}, [][]any{{0, 3, 2}, {0, 2}}, "SEARCH t USING INDEX j (k=? AND l=?)"},
			{"a primary key that begins with the foreign key and an index that has all columns", []uint32{0}, [][]any{{0, 3, 2, 1}}, "SEARCH t USING PRIMARY KEY (k=?)"},
		} {
			t.Run(test.name, func(t *testing.T) {
				w := newWorld(t)
				d := w.serve(t, "a", core.Options{})
				transact(t, d, createWith(tableOf("p", len(test.key), []string{"k", "l"}[:len(test.key)]...)),
					createWith(withKeys(tableOf("c", 2, "k", "id", "l", "v"), keyTo(cascade, test.key, "p", []string{"k", "l"}[:len(test.key)]...))))
				for i, columns := range test.indexes {
					transact(t, d, createIndex([]string{"i", "j"}[i], "c", columns...))
				}
				write(t, d, func(tx *core.Tx) {
					all, err := tx.References(t.Context(), "p")
					is.NotError(t, err)
					var plan []string
					is.NotError(t, tx.ChildPlan(all[0], &plan))
					is.EqualSlice(t, []string{test.plan}, plan)
				})
			})
		}
	})

	t.Run("should find the one child by a unique column of the foreign key, as by an index of all of it", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, createWith(tableOf("p", 2, "k", "l")), upsert("p", 1, 1),
			createWith(withKeys(withUnique(tableOf("c", 1, "id", "k", "l"), 0, []uint32{2}), keyTo(cascade, []uint32{1, 2}, "p", "k", "l"))), upsert("c", 7, 1, 1))
		write(t, d, func(tx *core.Tx) {
			all, err := tx.References(t.Context(), "p")
			is.NotError(t, err)
			var got []string
			for next, err := range tx.Children(t.Context(), all[0], row(1, 1)) {
				if err != nil {
					// The index gives the child again, since it is left as it was.
					is.Error(t, core.ErrInvalid, err)
					got = append(got, "again")
					continue
				}
				got = append(got, text(next))
			}
			is.EqualSlice(t, []string{"7,1,1", "again"}, got)
		})
	})

	// SQLite looks at the context after a number of steps, which a short read does not reach.
	for _, period := range []int{0, 1} {
		t.Run(fmt.Sprint("should stop with the error of a context that has ended, and leave the transaction as it was, with the period ", period), func(t *testing.T) {
			w := newWorld(t)
			var o core.Options
			if period > 0 {
				o.ProgressPeriod(period)
			}
			d := w.serve(t, "a", o)
			steps := append(family(), upsert("p", 1, 1))
			for k := range 20 {
				steps = append(steps, upsert("c", k, nil, nil, nil))
			}
			transact(t, d, steps...)
			write(t, d, func(tx *core.Tx) {
				all, err := tx.References(t.Context(), "p")
				is.NotError(t, err)
				r := all[len(all)-1]
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				var got []error
				for next, err := range tx.Children(ctx, r, row(1)) {
					is.Equal(t, 0, len(next))
					got = append(got, err)
				}
				is.Equal(t, 1, len(got))
				is.Error(t, context.Canceled, got[0])

				// The context ends before the keys of the children are read.
				is.Error(t, context.Canceled, tx.Keys(t.Context(), "c", func(k *core.KeySet) error { return k.AddChildren(ctx, r.Columns, row(1)) }))

				// The context ends between two children.
				upsert("c", 5000, 1, nil, nil)(t, tx)
				upsert("c", 5001, 1, nil, nil)(t, tx)
				ctx, cancel = context.WithCancel(t.Context())
				defer cancel()
				var rows []string
				got = nil
				for next, err := range tx.Children(ctx, r, row(1)) {
					if err != nil {
						got = append(got, err)
						continue
					}
					rows = append(rows, text(next))
					remove("c", true, 5000)(t, tx)
					cancel()
				}
				is.EqualSlice(t, []string{"5000,1,null,null"}, rows)
				is.Equal(t, 1, len(got))
				is.Error(t, context.Canceled, got[0])

				// The context ends with the last child.
				ctx, cancel = context.WithCancel(t.Context())
				defer cancel()
				rows, got = nil, nil
				for next, err := range tx.Children(ctx, r, row(1)) {
					if err != nil {
						got = append(got, err)
						continue
					}
					rows = append(rows, text(next))
					remove("c", true, 5001)(t, tx)
					cancel()
				}
				is.EqualSlice(t, []string{"5001,1,null,null"}, rows)
				is.Equal(t, 1, len(got))
				is.Error(t, context.Canceled, got[0])
			})
		})
	}
}

func TestTx_ForeignKeysBroken(t *testing.T) {
	t.Run("should tell a row without its parent, however it came to be, until it is mended or taken back", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, append(family(), upsert("p", 1, 1), upsert("p", 2, 2), upsert("c", 1, 1, nil, nil))...)
		transact(t, d,
			broken(false), upsert("c", 2, nil, nil, nil), broken(false),
			// A child without a parent, and then with one.
			upsert("c", 3, 3, nil, nil), broken(true), upsert("p", 3, 3), broken(false),
			// A child whose key changes, and a parent that goes and comes back.
			upsert("c", 1, 9, nil, nil), broken(true), upsert("c", 1, 1, 2, nil), broken(false),
			remove("p", true, 1), broken(true), upsert("p", 1, 1), broken(false),
			// A parent whose unique column changes, and a parent that is written as it is.
			upsert("p", 2, 5), broken(true), upsert("p", 2, 2), broken(false), upsert("p", 2, 2), broken(false),
			savepoint, remove("p", true, 2), broken(true), rollbackTo, broken(false),
		)
		_ = modelOf(t, w)
		want := read(t, d)
		is.NotError(t, d.Close(t.Context()))
		is.Equal(t, want, read(t, w.serve(t, "b", core.Options{})))
	})

	t.Run("should have a commit with a broken key refused, and nothing committed", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, append(family(), upsert("p", 1, 1), upsert("c", 1, 1, nil, nil))...)
		want, head := read(t, d), w.manifest(t).Head
		tx, err := d.Begin(t.Context())
		is.NotError(t, err)
		remove("p", true, 1)(t, tx)
		err = tx.Commit(t.Context())
		is.Error(t, core.ErrInvalid, err)
		is.True(t, strings.Contains(err.Error(), "a row whose foreign key has no parent"), err.Error())
		is.Equal(t, head, w.manifest(t).Head)
		is.Equal(t, want, read(t, d))
	})
}

func TestTx_Upsert_referenced(t *testing.T) {
	t.Run("should write a row of a parent in place, so that its children stay and no key breaks", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, createWith(tableOf("p", 1, "k", "v")), createWith(withKeys(tableOf("c", 1, "k"), keyTo(cascade, []uint32{0}, "p", "k"))), upsert("p", 1, 1), upsert("c", 1))
		transact(t, d, upsert("p", 1, 2), broken(false), upsert("p", 1, 3), broken(false), upsert("c", 1), broken(false))
		const want = "c(k*0) [0]->p(k) cascade: 1\np(k*0,v): 1,3"
		is.Equal(t, want, read(t, d))
		is.NotError(t, d.Close(t.Context()))
		is.Equal(t, want, read(t, w.serve(t, "b", core.Options{})))
	})

	t.Run("should write a row whose last column a key references and that keeps its value, and one that changes nothing", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, createWith(withKeys(nullableTable(withUnique(tableOf("t", 1, "k", "v", "u"), 0, []uint32{2}), 1, 2), keyTo(cascade, []uint32{2}, "t", "u"))),
			upsert("t", 1, 1, 1), upsert("t", 1, 2, 1), upsert("t", 1, 2, 1), broken(false))
		is.True(t, strings.HasSuffix(read(t, d), ": 1,2,1"), read(t, d))
	})

	t.Run("should refuse a row of an earlier commit that an added column has made larger than the limit, also where every column is referenced and keeps its value, since the commit could not be replayed", func(t *testing.T) {
		w := newWorld(t)
		options := core.Options{LengthLimit: 1000}
		d := w.serve(t, "a", options)
		x, y := strings.Repeat("x", 600), strings.Repeat("d", 500)
		transact(t, d, createWith(typedTable("t", s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_TEXT)), upsert("t", 1, x))
		w500 := column("w", s4qlpb.Type_TYPE_TEXT)
		w500.SetDefault(constant(y))
		transact(t, d, addColumn("t", w500))
		texts := func(name, column string) step {
			return createWith(withKeys(typedTable(name, s4qlpb.Type_TYPE_TEXT), keyTo(noAction, []uint32{0}, "t", column)))
		}
		v := typedTable("t", s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_TEXT).GetColumns()[1].GetName()
		uniques := func(t *testing.T, tx *core.Tx) {
			is.NotError(t, tx.CreateIndex(t.Context(), uniqueOf("tv", "t", 1)))
			is.NotError(t, tx.CreateIndex(t.Context(), uniqueOf("tw", "t", 2)))
		}
		transact(t, d, uniques, texts("a", v), texts("b", "w"), func(t *testing.T, tx *core.Tx) {
			is.Error(t, core.ErrTooBig, tx.Upsert(t.Context(), "t", row(1, x, y)))
		})
	})
}

// TestTx_Upsert_selfReference has rows whose primary key references a unique column of their own table. For an
// update that sets the column alone, SQLite counts the row that then references itself twice, so that its
// count of broken keys hides another row without its parent.
func TestTx_Upsert_selfReference(t *testing.T) {
	t.Run("should tell a row without its parent beside one that comes to reference itself", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, createWith(withKeys(nullableTable(withUnique(tableOf("t", 1, "k", "u", "v"), 0, []uint32{1}), 1), keyTo(noAction, []uint32{0}, "t", "u"))),
			upsert("t", 1, 2, 0), upsert("t", 2, 1, 0), broken(false))
		tx, err := d.Begin(t.Context())
		is.NotError(t, err)
		for _, s := range []step{upsert("t", 1, 9, 0), broken(true), upsert("t", 2, 2, 0), broken(true), upsert("t", 9, 1, 0), broken(false), upsert("t", 9, 1, 1), broken(false), upsert("t", 2, 3, 0), broken(true)} {
			s(t, tx)
		}
		is.NotError(t, tx.Rollback(t.Context()))
	})
}

func TestReplay_foreignKeys(t *testing.T) {
	t.Run("should keep for each key whether it was written after the columns, on a kept cache and in an empty one", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, createWith(tableOf("p", 2, "k", "l")), createWith(withUnique(tableOf("q", 1, "k"), 0)),
			createWith(withKeys(tableOf("c", 1, "k", "a", "b"), keyTo(cascade, []uint32{1}, "q", "k"), asConstraint(keyTo(noAction, []uint32{1}, "q", "k")),
				asConstraint(keyTo(cascade, []uint32{0}, "q", "k")), keyTo(noAction, []uint32{2}, "q", "k"), keyTo(noAction, []uint32{1, 2}, "p", "k", "l"))),
			func(t *testing.T, tx *core.Tx) {
				t.Helper()
				ac := s4qlpb.AddColumn_builder{Table: new("c"), Column: s4qlpb.Column_builder{Name: new("d"), Type: new(s4qlpb.Type_TYPE_INT), Nullable: new(true)}.Build(), ForeignKeys: []*s4qlpb.ForeignKey{keyTo(setNull, nil, "q", "k")}}
				is.NotError(t, tx.AddColumn(t.Context(), ac.Build()))
			})
		const want = " [0]->q(k) constraint cascade [1 2]->p(k,l) [1]->q(k) cascade [1]->q(k) constraint [2]->q(k) [3]->q(k) set null"
		keys := func(d *core.DB) string {
			tx, err := d.Begin(t.Context())
			is.NotError(t, err)
			ct, err := tx.Table(t.Context(), "c")
			is.NotError(t, err)
			is.NotError(t, tx.Rollback(t.Context()))
			return describeKeys(ct.GetForeignKeys())
		}
		is.Equal(t, want, keys(d))
		is.NotError(t, d.Close(t.Context()))
		for _, cache := range []string{"a", "b"} {
			d := w.serve(t, cache, core.Options{})
			is.Equal(t, want, keys(d), cache)
			is.NotError(t, d.Close(t.Context()))
		}
	})

	// log of a parent p with the rows 1 and 2, and its child c with the rows 1,1 and 2,2.
	log := func(t *testing.T, w *world) *handLog {
		l := newHandLog(t, w)
		l.commit(func(cw *format.CommitWriter) {
			is.NotError(t, cw.CreateTable(tableOf("p", 1, "k")))
			is.NotError(t, cw.CreateTable(withKeys(tableOf("c", 1, "k", "a"), keyTo(cascade, []uint32{1}, "p", "k"))))
			for i := range 2 {
				is.NotError(t, cw.UpsertRow("p", []uint32{0}, row(i+1)))
				is.NotError(t, cw.UpsertRow("c", []uint32{0, 1}, row(i+1, i+1)))
			}
		})
		return l
	}

	for _, test := range []struct {
		name    string
		changes []*s4qlpb.Change
		want    string
	}{
		{"that has a child before its parent", []*s4qlpb.Change{upsertRows("c", []uint32{0, 1}, row(3, 3)), upsertRows("p", []uint32{0}, row(3))}, "c(k*0,a) [1]->p(k) cascade: 1,1 | 2,2 | 3,3\np(k*0): 1 | 2 | 3"},
		{"that creates a child before its parent", []*s4qlpb.Change{
			createChange(withKeys(tableOf("d", 1, "k"), keyTo(noAction, []uint32{0}, "q", "k"))), upsertRows("d", []uint32{0}, row(3)),
			createChange(tableOf("q", 1, "k")), upsertRows("q", []uint32{0}, row(3))},
			"c(k*0,a) [1]->p(k) cascade: 1,1 | 2,2\nd(k*0) [0]->q(k): 3\np(k*0): 1 | 2\nq(k*0): 3"},
		{"that drops a parent before its child", []*s4qlpb.Change{dropTableChange("p"), dropTableChange("c")}, ""},
		{"that deletes a parent and keeps its child, as only a wrong writer does, without a check or an action", []*s4qlpb.Change{deleteRows("p", row(1))}, "c(k*0,a) [1]->p(k) cascade: 1,1 | 2,2\np(k*0): 2"},
		{"that writes a child without a parent, as only a wrong writer does", []*s4qlpb.Change{upsertRows("c", []uint32{0, 1}, row(3, 9))}, "c(k*0,a) [1]->p(k) cascade: 1,1 | 2,2 | 3,9\np(k*0): 1 | 2"},
	} {
		t.Run("should apply a commit object "+test.name+", onto a cache and into an empty one, and enforce the keys afterwards", func(t *testing.T) {
			w := newWorld(t)
			l := log(t, w)
			l.publish()
			d := w.serve(t, "a", core.Options{})
			is.NotError(t, d.Close(t.Context()))
			l.raw(nil, test.changes, nil)
			l.publish()
			for _, cache := range []string{"a", "b"} {
				d = w.serve(t, cache, core.Options{})
				is.Equal(t, test.want, read(t, d), cache)
				tx, err := d.Begin(t.Context())
				is.NotError(t, err)
				if test.want != "" {
					broken(false)(t, tx)
					upsert("c", 8, 8)(t, tx)
					broken(true)(t, tx)
				}
				is.NotError(t, tx.Rollback(t.Context()))
				is.NotError(t, d.Close(t.Context()))
			}
		})
	}
}

func TestReplay_foreignKeys_enforced(t *testing.T) {
	// A transaction that makes the parent, a unique index on it, the child, and a row of each: the index comes
	// last in the commit object, so with the enforcement on SQLite refuses the row of the child before it.
	t.Run("should serve a commit object whose parent gets its unique index last, and not with the planted bug keysInReplay", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, createWith(tableOf("p", 1, "k", "u")),
			func(t *testing.T, tx *core.Tx) {
				t.Helper()
				is.NotError(t, tx.CreateIndex(t.Context(), uniqueOf("pu", "p", 1)))
			},
			createWith(withKeys(tableOf("c", 1, "k", "a"), keyTo(noAction, []uint32{1}, "p", "u"))), upsert("p", 1, 7), upsert("c", 1, 7))
		is.NotError(t, d.Close(t.Context()))
		for _, bug := range []string{"", "keysInReplay"} {
			o := core.Options{}
			if bug != "" {
				o = options(bug)
			}
			d := w.open(t, "b"+bug, o)
			err := d.Wait(t.Context())
			_ = d.Close(t.Context())
			if bug == "" {
				is.NotError(t, err)
				continue
			}
			is.Error(t, core.ErrLogBroken, err)
			is.True(t, strings.Contains(err.Error(), "foreign key mismatch"), err.Error())
		}
	})

	t.Run("should not serve a commit object that creates a child before its parent, with the planted bug keysInReplay", func(t *testing.T) {
		for _, bug := range []string{"", "keysInReplay"} {
			w := newWorld(t)
			o := core.Options{}
			if bug != "" {
				o = options(bug)
			}
			l := newHandLog(t, w)
			l.raw(nil, []*s4qlpb.Change{
				createChange(withKeys(tableOf("d", 1, "k"), keyTo(noAction, []uint32{0}, "q", "k"))), upsertRows("d", []uint32{0}, row(3)),
				createChange(tableOf("q", 1, "k")), upsertRows("q", []uint32{0}, row(3))}, nil)
			l.publish()
			d := w.open(t, "a", o)
			err := d.Wait(t.Context())
			_ = d.Close(t.Context())
			is.Equal(t, bug != "", err != nil, bug)
		}
	})
}

// createChange is the change that creates the table.
func createChange(ct *s4qlpb.CreateTable) *s4qlpb.Change {
	return s4qlpb.Change_builder{CreateTable: ct}.Build()
}

// randomKeys runs transactions of random changes, drawn from seed, on tables that reference each other,
// that the test keeps whole itself, and compares the tables that the instance has after each, that a kept
// cache has after a replay of every few commits, and that an empty cache has after a replay of all, with
// the model, which checks each commit object for rows without a parent. It gives the first difference, or
// "", and how many commits it made and how many of them had a table that a later one of the commit object
// references.
func randomKeys(t *testing.T, seed uint64, bug string) (fault string, commits int) {
	t.Helper()
	r := rand.New(rand.NewPCG(seed, 1))
	// written says how a key is written, apart from r, since it changes nothing else.
	written := rand.New(rand.NewPCG(seed, 2))
	w := newWorld(t)
	var o core.Options
	if bug != "" {
		o = options(bug)
	}
	d := w.serve(t, "a", o)
	m := newState()
	actions := []s4qlpb.DeleteAction{noAction, cascade, setNull}
	// updates says which keys have an action for an update, apart from r too.
	updates := rand.New(rand.NewPCG(seed, 3))
	names := []string{"p", "q", "s"}
	// make the table: each has the key k, the unique column u, and the columns a and b, which reference a
	// table that is there or itself, and k can reference u.
	table := func(name string, m *mtx) *s4qlpb.CreateTable {
		ct := withUnique(nullableTable(tableOf(name, 1, "k", "u", "a", "b"), 1, 2, 3), r.IntN(2), []uint32{1})
		for _, column := range []uint32{2, 3} {
			parent := names[r.IntN(len(names))]
			if m.now.tables[parent] != nil || parent == name {
				k := keyTo(actions[r.IntN(3)], []uint32{column}, parent, []string{"k", "u"}[r.IntN(2)])
				if written.IntN(2) == 0 {
					asConstraint(k)
				}
				if updates.IntN(2) == 0 {
					updating(k)
				}
				ct.SetForeignKeys(append(ct.GetForeignKeys(), k))
			}
		}
		if parent := names[r.IntN(len(names))]; r.IntN(4) == 0 && (m.now.tables[parent] != nil || parent == name) {
			ct.SetForeignKeys(append(ct.GetForeignKeys(), keyTo(actions[r.IntN(2)], []uint32{0}, parent, "u")))
		}
		return ct
	}
	referenced := func(m *mtx, name string) bool {
		for other, c := range m.now.tables {
			if other != name && slices.ContainsFunc(c.create.GetForeignKeys(), func(k *s4qlpb.ForeignKey) bool { return k.GetParent() == name }) {
				return true
			}
		}
		return false
	}
	differs := func(cache string) string {
		d := w.open(t, cache, o)
		defer func() { _ = d.Close(t.Context()) }()
		if err := d.Wait(t.Context()); err != nil {
			return fmt.Sprint("the cache ", cache, " after a replay: ", err)
		}
		if got, want := read(t, d), show(m.dump()); got != want {
			return fmt.Sprint("the cache ", cache, " after a replay is\n", got, "\nand the model\n", want)
		}
		return ""
	}
	for step := range 16 {
		tx, err := d.Begin(t.Context())
		is.NotError(t, err)
		mt := newTx(m)
		for range 1 + r.IntN(10) {
			name := names[r.IntN(len(names))]
			now := mt.now.tables[name]
			switch pick := r.IntN(24); {
			case now == nil:
				ct := table(name, mt)
				is.True(t, mt.create(ct))
				is.NotError(t, tx.CreateTable(t.Context(), ct))
			case pick == 0:
				err := tx.DropTable(t.Context(), name)
				if referenced(mt, name) {
					is.Error(t, core.ErrReferenced, err)
					continue
				}
				is.NotError(t, err)
				is.True(t, mt.drop(name))
			case pick < 7 && len(now.rows) > 0:
				keys := now.sorted()
				key := now.key(keys[r.IntN(len(keys))])
				found, err := tx.Delete(t.Context(), name, key)
				is.NotError(t, err)
				if bug != "" && !found {
					return fmt.Sprint("the action of the cache deleted ", text(key)), commits
				}
				is.True(t, found)
				mt.remove(name, key)
			default:
				values := []*s4qlpb.Value{row(r.IntN(6))[0], row(r.IntN(6))[0], row(r.IntN(6))[0], row(r.IntN(6))[0]}
				if r.IntN(2) == 0 {
					values[2+r.IntN(2)] = row(nil)[0]
				}
				if now.duplicate([]uint32{1}, values) != "" {
					values[1] = row(nil)[0]
				}
				is.NotError(t, tx.Upsert(t.Context(), name, values))
				mt.upsert(name, values)
			}
			if bug == "" {
				is.Equal(t, mt.now.orphan() != "", mustBroken(t, tx), mt.now.orphan())
			}
		}
		// The counter agrees with the model, and what is broken goes, until nothing is.
		for {
			orphan := mt.now.orphan()
			if bug != "" && orphan != "" != mustBroken(t, tx) {
				return fmt.Sprint("the action of the cache mended ", orphan), commits
			}
			is.Equal(t, orphan != "", mustBroken(t, tx), orphan)
			if orphan == "" {
				break
			}
			for name, child := range mt.now.tables {
				for _, values := range child.sorted() {
					probe := &mstate{tables: map[string]*mtable{}}
					for other, of := range mt.now.tables {
						probe.tables[other] = of
					}
					// The keys of the one row, with every parent as it is.
					one := &mtable{create: child.create, rows: map[string][]*s4qlpb.Value{text(child.key(values)): values}}
					if lone(probe, name, one) {
						if _, err := tx.Delete(t.Context(), name, child.key(values)); err != nil {
							return err.Error(), commits
						}
						mt.remove(name, child.key(values))
					}
				}
			}
		}
		if err := tx.Commit(t.Context()); err != nil {
			return "the commit: " + err.Error(), commits
		}
		commits++
		m = mt.now
		if got := read(t, d); got != show(m.dump()) {
			return fmt.Sprint("the instance has\n", got, "\nand the model\n", show(m.dump())), commits
		}
		if step%5 == 4 {
			is.NotError(t, d.Close(t.Context()))
			if fault := differs("kept"); fault != "" {
				return fault, commits
			}
			d = w.serve(t, "a", o)
		}
	}
	is.NotError(t, d.Close(t.Context()))
	if bug == "" {
		_ = modelOf(t, w)
	}
	return differs("empty"), commits
}

// lone reports whether the one row of the table one, which has the name, lacks a parent in the state.
func lone(s *mstate, name string, one *mtable) bool {
	for _, row := range one.rows {
		for _, k := range one.create.GetForeignKeys() {
			v := row[k.GetColumns()[0]]
			if isNull(v) {
				continue
			}
			at := 0
			if k.GetParentColumns()[0] == "u" {
				at = 1
			}
			found := false
			for _, other := range s.tables[k.GetParent()].rows {
				found = found || text(other[at:at+1]) == text([]*s4qlpb.Value{v})
			}
			if !found {
				return true
			}
		}
	}
	return false
}

func mustBroken(t *testing.T, tx *core.Tx) bool {
	t.Helper()
	got, err := tx.ForeignKeysBroken(t.Context())
	is.NotError(t, err)
	return got
}

func TestTx_Commit_foreignKeys_random(t *testing.T) {
	t.Run("should count the broken keys as the model does, and have its rows in the instance and after replays onto a kept cache and into an empty one", func(t *testing.T) {
		seeds := 100
		if testing.Short() {
			seeds = 20
		}
		all := 0
		for seed := range seeds {
			fault, commits := randomKeys(t, uint64(seed), "")
			is.Equal(t, "", fault, seed)
			all += commits
		}
		is.Equal(t, 16*seeds, all)
	})

	for _, bug := range []struct{ name, symptom string }{
		{"cacheActs", " after a replay is\n"},
		{"keysForgotten", " after a replay is\n"},
	} {
		t.Run("should find the planted bug "+bug.name, func(t *testing.T) {
			for seed := range uint64(30) {
				if fault, _ := randomKeys(t, seed, bug.name); fault != "" {
					is.True(t, strings.Contains(fault, bug.symptom), fault)
					return
				}
			}
			t.Fatal("no seed found the bug")
		})
	}
}

func TestOpen_foreignKeys(t *testing.T) {
	for _, test := range []struct{ name, statement string }{
		{"has no table of the actions", "drop table s4ql_foreign_keys"},
		{"lacks the action of a key", "delete from s4ql_foreign_keys where id = 1"},
		{"has an action too many", "insert into s4ql_foreign_keys values ('c', 3, 'p', 'cascade', 'cascade', 0)"},
		{"has an action that is none", "update s4ql_foreign_keys set on_delete = 'restrict' where id = 0"},
		{"has an action for an update that is none", "update s4ql_foreign_keys set on_update = 'set null' where id = 0"},
		{"has a key that is written in no way that there is", "update s4ql_foreign_keys set table_constraint = 2 where id = 0"},
		{"has a key to another parent", "update s4ql_foreign_keys set parent = 'q' where id = 0"},
		{"has an action before the first", "insert into s4ql_foreign_keys values ('q', -1, 'p', 'cascade', 'cascade', 0)"},
		{"has a key of a table that is not there", "insert into s4ql_foreign_keys values ('zz', 0, 'p', 'cascade', 'cascade', 0)"},
		{"declares a key with an action", "update sqlite_schema set sql = replace(sql, '(\"k\") def', '(\"k\") on delete cascade def') where name = 'c'"},
	} {
		t.Run("should refuse a cache that "+test.name+", when it opens or when it uses the table", func(t *testing.T) {
			w := newWorld(t)
			d := w.serve(t, "a", core.Options{})
			transact(t, d, append(family(), create("q", 1, "k"))...)
			is.NotError(t, d.Close(t.Context()))
			path := filepath.Join(w.dir, "a.db")
			c, err := sqlite.Open(path)
			is.NotError(t, err)
			is.NotError(t, c.Exec("pragma writable_schema = on"))
			is.NotError(t, c.Exec(test.statement))
			is.NotError(t, c.Close())
			d, err = core.Open(context.WithoutCancel(t.Context()), w.host, w.client(), path, "db", core.Options{})
			if err == nil {
				t.Cleanup(func() { _ = d.Close(context.WithoutCancel(t.Context())) })
				is.NotError(t, d.Wait(t.Context()))
				var tx *core.Tx
				tx, err = d.Begin(t.Context())
				is.NotError(t, err)
				_, err = tx.References(t.Context(), "p")
				is.True(t, errors.Is(err, core.ErrStopped), fmt.Sprint(err))
				_ = tx.Rollback(t.Context())
			}
			is.Error(t, core.ErrCacheVersion, err)
		})
	}
}
