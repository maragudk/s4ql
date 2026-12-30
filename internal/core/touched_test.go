package core_test

import (
	"bytes"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/coretest"
	"maragu.dev/s4ql/internal/s4qlpb"
)

// touchedDraws are the draws of [coretest.SpoolMemoryOf] for each size that it gives.
const touchedDraws = 4

// withoutHeader is the bytes of a commit object after its header, which holds the time and a random value.
func withoutHeader(t *testing.T, data []byte) []byte {
	t.Helper()
	n := protowire.ConsumeFieldValue(1, protowire.BytesType, data[1:])
	is.True(t, data[0] == 1<<3|byte(protowire.BytesType) && n > 0, "the commit object does not start with its header")
	return data[1+n:]
}

// TestTx_touched_random runs the transactions of [TestTx_Savepoint_random] with each size of what a transaction holds of
// the rows that it touched, and compares their commit objects: all but the header must be the same to the byte.
func TestTx_touched_random(t *testing.T) {
	n := uint64(100)
	if testing.Short() || raceEnabled || asanEnabled {
		n = 10
	}
	for seed := range n {
		var first [][]byte
		for draw := range uint64(touchedDraws) {
			var bodies [][]byte
			randomSavepoints(t, seed, false, coretest.SpoolMemoryOf(core.Options{}, draw), func(data []byte) {
				bodies = append(bodies, withoutHeader(t, data))
			})
			if draw == 0 {
				first = bodies
				continue
			}
			is.True(t, slices.EqualFunc(first, bodies, bytes.Equal), fmt.Sprint("the commit objects of seed ", seed, " differ for draw ", draw))
		}
	}
}

func TestTx_touched(t *testing.T) {
	// run the steps with each size of what a transaction holds, in one transaction after start, and check that each
	// commits the changes in want.
	run := func(t *testing.T, start, steps []step, want ...string) {
		t.Helper()
		for draw := range uint64(touchedDraws) {
			w := newWorld(t)
			d := w.serve(t, "a", coretest.SpoolMemoryOf(core.Options{}, draw))
			transact(t, d, start...)
			before := len(w.commits(t))
			transact(t, d, steps...)
			is.Equal(t, fmt.Sprint([][]string{want}), fmt.Sprint(w.commits(t)[before:]), fmt.Sprint("draw ", draw))
			served := read(t, d)
			is.NotError(t, d.Close(t.Context()))
			is.Equal(t, served, read(t, w.serve(t, "b", core.Options{})))
		}
	}
	remove := func(name string, key ...any) step {
		return func(t *testing.T, tx *core.Tx) {
			t.Helper()
			_, err := tx.Delete(t.Context(), name, row(key...))
			is.NotError(t, err)
		}
	}
	start := []step{create("t1", 1, "k", "v"), upsert("t1", 1, 10), upsert("t1", 2, 20), upsert("t1", 3, 30)}

	t.Run("should commit the last row of each key in the order of the keys, after the deletes of rows that existed", func(t *testing.T) {
		run(t, start, []step{
			upsert("t1", 5, 50), upsert("t1", -4, 40), upsert("t1", 5, 51), remove("t1", 3), remove("t1", 1), upsert("t1", 1, 11), upsert("t1", 7, 70),
			remove("t1", 7), upsert("t1", 2, 21), remove("t1", 2),
		}, "delete t1 2", "delete t1 3", "upsert t1 [0 1] -4,40", "upsert t1 [0 1] 1,11", "upsert t1 [0 1] 5,51")
	})

	t.Run("should take back at a rollback to a savepoint what came after it, and keep it at a release", func(t *testing.T) {
		run(t, start, []step{
			upsert("t1", 1, 11), remove("t1", 2),
			savepoint, upsert("t1", 1, 12), upsert("t1", 2, 22), remove("t1", 3), upsert("t1", 4, 40), upsert("t1", 1, 13), rollbackTo,
			savepoint, upsert("t1", 5, 50), upsert("t1", 1, 14), release,
			savepoint, remove("t1", 1), remove("t1", 5), upsert("t1", 6, 60), rollbackTo,
			savepoint, dropTable("t1"), rollbackTo,
			savepoint, rollbackTo,
			upsert("t1", 6, 61),
		}, "delete t1 2", "upsert t1 [0 1] 1,14", "upsert t1 [0 1] 5,50", "upsert t1 [0 1] 6,61")
	})

	t.Run("should commit the rows of a table that is renamed or whose columns change after it was touched, as the table has them", func(t *testing.T) {
		run(t, start, []step{
			upsert("t1", 1, 11), remove("t1", 2), addColumn("t1", s4qlpb.Column_builder{Name: new("w"), Type: new(s4qlpb.Type_TYPE_INT), Nullable: new(true)}.Build()), upsert("t1", 4, 40, 400), dropColumn("t1", 1), renameTable("t1", "t2"), upsert("t2", 5, 500),
		}, "add t1 w?", "drop column 1 of t1", "rename t1 to t2", "delete t2 2", "upsert t2 [0 1] 1,null", "upsert t2 [0 1] 4,400", "upsert t2 [0 1] 5,500")
	})

	t.Run("should commit the sign of a zero in the key as the row has it, and one without a sign for a delete", func(t *testing.T) {
		minus := math.Copysign(0, -1)
		table := createWith(typedTable("t1", s4qlpb.Type_TYPE_REAL, s4qlpb.Type_TYPE_INT))
		run(t, []step{table, upsert("t1", 0.0, 1), upsert("t1", 1.5, 1)}, []step{upsert("t1", minus, 2)}, "upsert t1 [0 1] r-0,2")
		run(t, []step{table, upsert("t1", minus, 1), upsert("t1", 1.5, 1)}, []step{upsert("t1", minus, 2), remove("t1", minus)}, "delete t1 r0")
	})

	t.Run("should hold up to a number of bytes, and beyond it move the keys of the table being written to temporary tables, and commit the same", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, start...)
		transact(t, d, create("t2", 1, "k", "v"))
		tx, err := d.Begin(t.Context())
		is.NotError(t, err)
		upsert("t2", 1, 10)(t, tx)
		var most int
		n := 0
		for ; tx.KeyTables() == 0; n++ {
			upsert("t1", n, n)(t, tx)
			rows, counted, bytes := tx.Touched()
			is.True(t, counted <= core.TouchedMemory, fmt.Sprint(counted, " bytes are held"))
			is.True(t, bytes+128*rows <= counted, fmt.Sprint(bytes, " bytes of ", rows, " rows are counted as ", counted))
			most = max(most, rows)
		}
		is.Equal(t, n, most)
		is.True(t, n > 1000, fmt.Sprint("only ", n, " rows were held"))
		is.Equal(t, 2, tx.KeyTables())
		rows, _, _ := tx.Touched()
		is.Equal(t, 1, rows)
		// The table t2 stays in memory, and now has room.
		upsert("t2", 2, 20)(t, tx)
		upsert("t1", -1, 0)(t, tx)
		rows, _, _ = tx.Touched()
		is.Equal(t, 2, rows)
		is.NotError(t, tx.Commit(t.Context()))
		commits := w.commits(t)
		last := commits[len(commits)-1]
		is.Equal(t, n+3, len(last))
		is.Equal(t, "upsert t2 [0 1] 2,20", last[1])
		is.Equal(t, "upsert t1 [0 1] -1,0", last[2])
		is.Equal(t, fmt.Sprintf("upsert t1 [0 1] %v,%v", n-1, n-1), last[len(last)-1])
	})

	t.Run("should count every write of a key, so that a row that is written often does not take more", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, start...)
		tx, err := d.Begin(t.Context())
		is.NotError(t, err)
		is.NotError(t, tx.Savepoint(t.Context()))
		for i := range 5_000 {
			upsert("t1", 1, i)(t, tx)
			_, counted, _ := tx.Touched()
			is.True(t, counted <= core.TouchedMemory, fmt.Sprint(counted, " bytes are held"))
		}
		is.Equal(t, 2, tx.KeyTables())
		is.NotError(t, tx.Release(t.Context()))
		is.NotError(t, tx.Commit(t.Context()))
		commits := w.commits(t)
		is.Equal(t, "[upsert t1 [0 1] 1,4999]", fmt.Sprint(commits[len(commits)-1]))
	})

	t.Run("should hold no row that is larger than all that it holds", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, createWith(typedTable("t1", s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_TEXT)))
		long := strings.Repeat("x", core.TouchedMemory)
		tx, err := d.Begin(t.Context())
		is.NotError(t, err)
		upsert("t1", 1, "a")(t, tx)
		is.NotError(t, tx.Savepoint(t.Context()))
		upsert("t1", 2, long)(t, tx)
		rows, counted, _ := tx.Touched()
		is.Equal(t, 0, rows)
		is.Equal(t, 0, counted)
		is.NotError(t, tx.RollbackTo(t.Context()))
		rows, counted, _ = tx.Touched()
		is.Equal(t, 1, rows)
		is.True(t, counted > 0, "nothing is counted")
		upsert("t1", 3, "b")(t, tx)
		is.NotError(t, tx.Commit(t.Context()))
		commits := w.commits(t)
		is.Equal(t, `[upsert t1 [0 1] 1,"a" upsert t1 [0 1] 3,"b"]`, fmt.Sprint(commits[len(commits)-1]))
	})
}

// withoutSign is the text of the key with each -0.0 as 0.0.
func withoutSign(key []*s4qlpb.Value) string {
	values := strings.Split(text(key), ",")
	for i, v := range values {
		if v == "r-0" {
			values[i] = "r0"
		}
	}
	return strings.Join(values, ",")
}

func TestOrderedKey(t *testing.T) {
	t.Run("should order keys as SQLite orders them, and be the same only for the same key", func(t *testing.T) {
		r := rand.New(rand.NewPCG(1, 2))
		values := map[s4qlpb.Type][]any{
			s4qlpb.Type_TYPE_INT:  {math.MinInt64, -256, -1, 0, 1, 255, 256, math.MaxInt64},
			s4qlpb.Type_TYPE_REAL: {-math.MaxFloat64, -1.5, -1.0, -math.SmallestNonzeroFloat64, math.Copysign(0, -1), 0.0, math.SmallestNonzeroFloat64, 1.0, 1e300, math.MaxFloat64},
			s4qlpb.Type_TYPE_TEXT: {"", "\x01", "a", "a\x01", "aa", "ab", "b", "é", "\U0010ffff"},
			s4qlpb.Type_TYPE_BLOB: {[]byte{}, []byte{0}, []byte{0, 0}, []byte{0, 0, 0}, []byte{0, 1}, []byte{0, 255}, []byte{1}, []byte{1, 0}, []byte{1, 0, 2}, []byte{254}, []byte{255}, []byte{255, 0}},
		}
		for _, first := range types {
			for _, second := range types {
				d := newWorld(t).serve(t, "a", core.Options{})
				table := typedTable("t1", first, second)
				table.SetPrimaryKey([]uint32{0, 1})
				var keys [][]*s4qlpb.Value
				for _, a := range values[first] {
					for _, b := range values[second] {
						keys = append(keys, row(a, b))
					}
				}
				r.Shuffle(len(keys), func(i, j int) { keys[i], keys[j] = keys[j], keys[i] })
				steps := []step{createWith(table)}
				for _, key := range keys {
					steps = append(steps, func(t *testing.T, tx *core.Tx) { is.NotError(t, tx.Upsert(t.Context(), "t1", key)) })
				}
				transact(t, d, steps...)

				slices.SortStableFunc(keys, func(a, b []*s4qlpb.Value) int { return bytes.Compare(core.OrderedKey(a), core.OrderedKey(b)) })
				var ours, sqlite []string
				for i, key := range keys {
					if i == 0 || !bytes.Equal(core.OrderedKey(keys[i-1]), core.OrderedKey(key)) {
						ours = append(ours, withoutSign(key))
					}
				}
				transact(t, d, func(t *testing.T, tx *core.Tx) {
					for key, err := range tx.Scan(t.Context(), "t1") {
						is.NotError(t, err)
						sqlite = append(sqlite, withoutSign(key))
					}
				})
				is.Equal(t, strings.Join(sqlite, "\n"), strings.Join(ours, "\n"))
			}
		}
	})
}
