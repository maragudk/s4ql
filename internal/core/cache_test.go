package core_test

import (
	"embed"
	"errors"
	"fmt"
	"iter"
	"maps"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"unicode/utf8"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/coretest"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
	"maragu.dev/s4ql/internal/sqlite/faultvfs"
)

// hostile names of tables and columns: everything that an identifier has to be quoted for, and
// what SQLite or SQL treats specially when it is not.
var hostile = []string{
	`a"b`, `"`, `""`, `"quoted"`, `a'b`, `'`, "a`b", "[a]", `a\b`, `a\`,
	"a b", " ", "  leading", "trailing  ", "tab\there", "line\nbreak", "cr\rhere", "\x01\x02", "\x7f",
	"a;drop table t1", "a--comment", "a/*comment*/", "x); drop table t1; --",
	"select", "table", "primary", "rowid", "_rowid_", "oid", "main", "temp", "null",
	"1", "1a", "-1", "1.5", "?", "?1", ":a", "@a", "$a", "%", "_", "a%b", "*", ".", "a.b", "main.t1",
	"smørrebrød", "日本語", "🥪", "e" + string(rune(0x301)), string(rune(0xe9)), string(rune(0x200b)), string(rune(0xfeff)), string(rune(0x10ffff)),
	strings.Repeat("long", 500),
}

func TestQuote(t *testing.T) {
	t.Run("should quote a name so that SQLite reads it as that name and nothing else", func(t *testing.T) {
		c, err := sqlite.Open(":memory:")
		is.NotError(t, err)
		defer func() { is.NotError(t, c.Close()) }()

		for i, name := range hostile {
			table := fmt.Sprint("t", i)
			is.NotError(t, c.Exec(fmt.Sprint("create table ", table, " (", core.Quote(name), " int primary key) strict, without rowid")), name)
			// The name of the one column, as SQLite read it.
			s, err := c.Prepare(fmt.Sprint("select name from pragma_table_info('", table, "')"))
			is.NotError(t, err)
			ok, err := s.Step()
			is.NotError(t, err)
			is.True(t, ok)
			is.True(t, name == s.ColumnText(0), fmt.Sprintf("%q was read as %q", name, s.ColumnText(0)))
			is.NotError(t, s.Finalize())
		}
	})
}

func TestBind(t *testing.T) {
	t.Run("should bind each argument to its parameter, in order, as its type, and -0.0 with its sign", func(t *testing.T) {
		c, err := sqlite.Open(":memory:")
		is.NotError(t, err)
		defer func() { is.NotError(t, c.Close()) }()
		s, err := c.Prepare("select typeof(?1) || ' ' || ?1, ?2, ?3, quote(?4), quote(?5), ?6 is null, quote(?7), ?8")
		is.NotError(t, err)
		defer func() { is.NotError(t, s.Finalize()) }()
		values := []*s4qlpb.Value{
			s4qlpb.Value_builder{Real: new(1.5)}.Build(), s4qlpb.Value_builder{Text: new("é")}.Build(),
			s4qlpb.Value_builder{Blob: []byte{0, 1}}.Build(), s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build(),
			s4qlpb.Value_builder{Integer: new(int64(-3))}.Build(), s4qlpb.Value_builder{Real: new(math.Copysign(0, -1))}.Build(),
		}
		is.NotError(t, core.Bind(s, values[4], "a", int64(7), values[0], values[2], values[3], values[1], values[5]))
		ok, err := s.Step()
		is.NotError(t, err)
		is.True(t, ok)
		is.Equal(t, "integer -3", s.ColumnText(0))
		is.Equal(t, "a", s.ColumnText(1))
		is.Equal(t, int64(7), s.ColumnInt64(2))
		is.Equal(t, "1.5", s.ColumnText(3))
		is.Equal(t, "X'0001'", s.ColumnText(4))
		is.Equal(t, int64(1), s.ColumnInt64(5))
		is.Equal(t, "'é'", s.ColumnText(6))
		is.True(t, s.ColumnDouble(7) == 0 && math.Signbit(s.ColumnDouble(7)), fmt.Sprint(s.ColumnDouble(7)))
	})

	t.Run("should refuse a value of no kind and an argument of another Go type, and give SQLite's error of a bind", func(t *testing.T) {
		c, err := sqlite.Open(":memory:")
		is.NotError(t, err)
		defer func() { is.NotError(t, c.Close()) }()
		s, err := c.Prepare("select ?")
		is.NotError(t, err)
		defer func() { is.NotError(t, s.Finalize()) }()
		is.Error(t, core.ErrInvalid, core.Bind(s, &s4qlpb.Value{}))
		err = core.Bind(s, 1)
		is.True(t, err != nil && strings.Contains(err.Error(), "cannot bind a int"), fmt.Sprint(err))
		// The statement has one parameter, so SQLite refuses the second.
		err = core.Bind(s, int64(1), int64(2))
		var se *sqlite.Error
		is.True(t, errors.As(err, &se), fmt.Sprint(err))
	})
}

func TestScan(t *testing.T) {
	// unwind runs a loop over the scan that panics, as a caller's loop can, and recovers.
	unwind := func(t *testing.T, scan iter.Seq2[[]*s4qlpb.Value, error]) {
		t.Helper()
		defer func() { is.Equal[any](t, "in the loop over a scan", recover()) }()
		for _, err := range scan {
			is.NotError(t, err)
			panic("in the loop over a scan")
		}
	}

	t.Run("should give back the statement of a read's scan that a panic ends, so that a later read sees a later commit and the instance closes", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t1", 1, "k"), upsert("t1", 1))

		rd := newReader(t, d)
		r, err := rd.Read(t.Context())
		is.NotError(t, err)
		unwind(t, r.Scan(t.Context(), "t1"))
		is.NotError(t, r.Close(t.Context()))

		// The next read of the same reader, on the same connection.
		transact(t, d, upsert("t1", 2))
		r, err = rd.Read(t.Context())
		is.NotError(t, err)
		state, err := dump(t.Context(), r)
		is.NotError(t, err)
		is.Equal(t, "t1(k*0): 1 | 2", show(state))
		is.NotError(t, r.Close(t.Context()))
		is.NotError(t, d.Close(t.Context()))
	})

	t.Run("should give back the statement of a write's scan that a panic ends, so that a later write commits and the instance closes", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t1", 1, "k"), upsert("t1", 1))

		tx, err := d.Begin(t.Context())
		is.NotError(t, err)
		unwind(t, tx.Scan(t.Context(), "t1"))
		is.NotError(t, tx.Rollback(t.Context()))

		transact(t, d, upsert("t1", 2))
		is.Equal(t, "t1(k*0): 1 | 2", read(t, d))
		is.NotError(t, d.Close(t.Context()))
	})

	t.Run("should hold the writer lock until a scan unwinds when the loop ends the write transaction", func(t *testing.T) {
		ordered := core.IndexScan{Order: []core.KeyColumn{{Position: 1, Descending: true}}}
		for _, tc := range []struct {
			name   string
			sorted bool
			commit bool
		}{
			{name: "Scan with Rollback", sorted: false, commit: false},
			{name: "Scan with Commit", sorted: false, commit: true},
			{name: "ScanIndex with Order and Rollback", sorted: true, commit: false},
			{name: "ScanIndex with Order and Commit", sorted: true, commit: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				bubble(t, func(t *testing.T, w *world) {
					d := w.serve(t, "a", core.Options{})
					transact(t, d, create("t1", 1, "k", "v"), upsert("t1", 1, 10), upsert("t1", 2, 20), create("t2", 1, "k"))

					tx1, err := d.Begin(t.Context())
					is.NotError(t, err)
					if tc.commit {
						is.NotError(t, tx1.CreateTable(t.Context(), tableOf("t3", 1, "k")))
					} else {
						is.NotError(t, tx1.Upsert(t.Context(), "t2", row(1)))
					}

					started := make(chan struct{})
					done := make(chan error, 1)
					go func() {
						close(started)
						tx2, err := d.Begin(t.Context())
						if err != nil {
							done <- err
							return
						}
						if _, err := tx2.Get(t.Context(), "t1", row(1)); err != nil {
							_ = tx2.Rollback(t.Context())
							done <- err
							return
						}
						if err := tx2.Upsert(t.Context(), "t2", row(2)); err != nil {
							_ = tx2.Rollback(t.Context())
							done <- err
							return
						}
						done <- tx2.Commit(t.Context())
					}()
					<-started
					synctest.Wait()

					scan := tx1.Scan(t.Context(), "t1")
					if tc.sorted {
						scan = tx1.ScanIndex(t.Context(), "t1", ordered)
					}
					for _, err := range scan {
						is.NotError(t, err)
						if tc.commit {
							is.NotError(t, tx1.Commit(t.Context()))
						} else {
							is.NotError(t, tx1.Rollback(t.Context()))
						}
						synctest.Wait()
						select {
						case err := <-done:
							t.Fatalf("concurrent Begin completed before scan unwound (err=%v)", err)
						default:
						}
						break
					}

					is.NotError(t, <-done)
					is.Equal(t, int64(1), tx1.RowsRead())
					want := "t1(k*0,v): 1,10 | 2,20\nt2(k*0): 2"
					if tc.commit {
						want = "t1(k*0,v): 1,10 | 2,20\nt2(k*0): 2\nt3(k*0): "
					}
					is.Equal(t, want, read(t, d))
					is.NotError(t, d.Close(t.Context()))
				})
			})
		}
	})

	t.Run("should end a scan with ErrTxDone when the loop continues after ending the transaction", func(t *testing.T) {
		ordered := core.IndexScan{Order: []core.KeyColumn{{Position: 1, Descending: true}}}
		for _, tc := range []struct {
			name   string
			kind   string
			sorted bool
			rows   int
		}{
			{name: "Tx.Scan after Rollback with two rows", kind: "rollback", rows: 2},
			{name: "Tx.Scan after Rollback with one row", kind: "rollback", rows: 1},
			{name: "Tx.Scan after Commit with two rows", kind: "commit", rows: 2},
			{name: "Tx.ScanIndex with Order after Rollback", kind: "rollback", sorted: true, rows: 2},
			{name: "Tx.ScanIndex with Order after Commit", kind: "commit", sorted: true, rows: 2},
			{name: "ReadTx.Scan after Close with two rows", kind: "read", rows: 2},
			{name: "ReadTx.Scan after Close with one row", kind: "read", rows: 1},
			{name: "ReadTx.ScanIndex with Order after Close", kind: "read", sorted: true, rows: 2},
		} {
			t.Run(tc.name, func(t *testing.T) {
				w := newWorld(t)
				d := w.serve(t, "a", core.Options{})
				steps := []step{create("t1", 1, "k", "v"), create("t2", 1, "k")}
				for i := 1; i <= tc.rows; i++ {
					steps = append(steps, upsert("t1", i, i*10))
				}
				transact(t, d, steps...)

				var scan iter.Seq2[[]*s4qlpb.Value, error]
				var end func() error
				var rowsRead func() int64
				var rd *core.Reader
				if tc.kind == "read" {
					rd = newReader(t, d)
					r, err := rd.Read(t.Context())
					is.NotError(t, err)
					if tc.sorted {
						scan = r.ScanIndex(t.Context(), "t1", ordered)
					} else {
						scan = r.Scan(t.Context(), "t1")
					}
					end = func() error { return r.Close(t.Context()) }
					rowsRead = r.RowsRead
				} else {
					tx, err := d.Begin(t.Context())
					is.NotError(t, err)
					if tc.kind == "commit" {
						is.NotError(t, tx.CreateTable(t.Context(), tableOf("t3", 1, "k")))
					} else {
						is.NotError(t, tx.Upsert(t.Context(), "t2", row(1)))
					}
					if tc.sorted {
						scan = tx.ScanIndex(t.Context(), "t1", ordered)
					} else {
						scan = tx.Scan(t.Context(), "t1")
					}
					if tc.kind == "commit" {
						end = func() error { return tx.Commit(t.Context()) }
					} else {
						end = func() error { return tx.Rollback(t.Context()) }
					}
					rowsRead = tx.RowsRead
				}

				seen := 0
				var scanErr error
				for _, err := range scan {
					if err != nil {
						scanErr = err
						break
					}
					seen++
					if seen == 1 {
						is.NotError(t, end())
					}
				}
				is.Equal(t, 1, seen)
				is.Error(t, core.ErrTxDone, scanErr)
				is.Equal(t, int64(1), rowsRead())
				is.True(t, !isDone(d))

				if rd != nil {
					r2, err := rd.Read(t.Context())
					is.NotError(t, err)
					is.NotError(t, r2.Close(t.Context()))
					is.NotError(t, rd.Close(t.Context()))
				}
				transact(t, d, upsert("t2", 2))
				is.NotError(t, d.Close(t.Context()))
			})
		}
	})

	t.Run("should keep a reader busy and skip unread count until a ReadTx scan unwinds after Close", func(t *testing.T) {
		ordered := core.IndexScan{Order: []core.KeyColumn{{Position: 1, Descending: true}}}
		for _, sorted := range []bool{false, true} {
			t.Run(fmt.Sprint("sorted ", sorted), func(t *testing.T) {
				w := newWorld(t)
				d := w.serve(t, "a", core.Options{})
				transact(t, d, create("t1", 1, "k", "v"), upsert("t1", 1, 10), upsert("t1", 2, 20), upsert("t1", 3, 30))

				rd := newReader(t, d)
				r, err := rd.Read(t.Context())
				is.NotError(t, err)
				scan := r.Scan(t.Context(), "t1")
				if sorted {
					scan = r.ScanIndex(t.Context(), "t1", ordered)
				}
				for _, err := range scan {
					is.NotError(t, err)
					is.NotError(t, r.Close(t.Context()))
					_, err := rd.Read(t.Context())
					is.Error(t, core.ErrReaderBusy, err)
					is.Error(t, core.ErrReaderInUse, rd.Close(t.Context()))
					break
				}
				is.Equal(t, int64(1), r.RowsRead())

				r2, err := rd.Read(t.Context())
				is.NotError(t, err)
				state, err := dump(t.Context(), r2)
				is.NotError(t, err)
				is.Equal(t, "t1(k*0,v): 1,10 | 2,20 | 3,30", show(state))
				is.NotError(t, r2.Close(t.Context()))
				is.NotError(t, rd.Close(t.Context()))
				is.NotError(t, d.Close(t.Context()))
			})
		}
	})

	t.Run("should keep the writer lock and reader busy until the outermost nested scan unwinds", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			d := w.serve(t, "a", core.Options{})
			transact(t, d, create("t1", 1, "k"), upsert("t1", 1), upsert("t1", 2))

			tx1, err := d.Begin(t.Context())
			is.NotError(t, err)
			started := make(chan struct{})
			gotTx := make(chan *core.Tx, 1)
			go func() {
				close(started)
				tx2, err := d.Begin(t.Context())
				is.NotError(t, err)
				gotTx <- tx2
			}()
			<-started
			synctest.Wait()

			for _, err := range tx1.Scan(t.Context(), "t1") {
				is.NotError(t, err)
				for _, err := range tx1.Scan(t.Context(), "t1") {
					is.NotError(t, err)
					is.NotError(t, tx1.Rollback(t.Context()))
					break
				}
				synctest.Wait()
				select {
				case tx2 := <-gotTx:
					_ = tx2.Rollback(t.Context())
					t.Fatal("Begin returned before outer scan unwound")
				default:
				}
				break
			}
			tx2 := <-gotTx
			is.NotError(t, tx2.Rollback(t.Context()))

			rd := newReader(t, d)
			r, err := rd.Read(t.Context())
			is.NotError(t, err)
			for _, err := range r.Scan(t.Context(), "t1") {
				is.NotError(t, err)
				for _, err := range r.Scan(t.Context(), "t1") {
					is.NotError(t, err)
					is.NotError(t, r.Close(t.Context()))
					break
				}
				_, err := rd.Read(t.Context())
				is.Error(t, core.ErrReaderBusy, err)
				break
			}
			r2, err := rd.Read(t.Context())
			is.NotError(t, err)
			is.NotError(t, r2.Close(t.Context()))
			is.NotError(t, rd.Close(t.Context()))
			is.NotError(t, d.Close(t.Context()))
		})
	})
}

func TestScan_order(t *testing.T) {
	t.Run("should give the rows of a table of each type in the order in which SQLite orders the same keys in a table of its own, which is the order of the model", func(t *testing.T) {
		for _, typ := range types {
			w := newWorld(t)
			d := w.serve(t, "a", core.Options{})
			keys := slices.Clone(edges[typ])
			rand.New(rand.NewPCG(uint64(typ), 1)).Shuffle(len(keys), func(i, j int) { keys[i], keys[j] = keys[j], keys[i] })
			write(t, d, func(tx *core.Tx) {
				is.NotError(t, tx.CreateTable(t.Context(), typedTable("t", typ)))
				for _, k := range keys {
					is.NotError(t, tx.Upsert(t.Context(), "t", []*s4qlpb.Value{k}), text([]*s4qlpb.Value{k}))
				}
			})
			r, err := startRead(t, d)
			is.NotError(t, err)
			var scanned []string
			for row, err := range r.Scan(t.Context(), "t") {
				is.NotError(t, err)
				scanned = append(scanned, text(row))
			}
			is.NotError(t, r.Close(t.Context()))

			// SQLite's own table of the same type, with the same keys, in the same order.
			c, err := sqlite.Open(":memory:")
			is.NotError(t, err)
			is.NotError(t, c.Exec("create table t (k "+typeName(typ)+" primary key) strict, without rowid"))
			s, err := c.Prepare("insert or replace into t (k) values (?)")
			is.NotError(t, err)
			for _, k := range keys {
				is.NotError(t, bindValue(s, 1, k))
				_, err := s.Step()
				is.NotError(t, err)
				is.NotError(t, s.Reset())
			}
			is.NotError(t, s.Finalize())
			var ordered []string
			s, err = c.Prepare("select k from t order by k")
			is.NotError(t, err)
			for {
				ok, err := s.Step()
				is.NotError(t, err)
				if !ok {
					break
				}
				ordered = append(ordered, text([]*s4qlpb.Value{columnValue(s, 0)}))
			}
			is.NotError(t, s.Finalize())
			is.NotError(t, c.Close())

			// The model's order of the keys, each once, with the sign of a zero that was written last.
			last := map[string]string{}
			for _, k := range keys {
				last[keyText([]*s4qlpb.Value{k})] = text([]*s4qlpb.Value{k})
			}
			var model []string
			sorted := slices.Clone(keys)
			slices.SortStableFunc(sorted, func(a, b *s4qlpb.Value) int { return compareKeys([]*s4qlpb.Value{a}, []*s4qlpb.Value{b}) })
			for _, k := range sorted {
				if k := last[keyText([]*s4qlpb.Value{k})]; len(model) == 0 || model[len(model)-1] != k {
					model = append(model, k)
				}
			}

			is.Equal(t, len(edges[typ])-strings.Count(text(edges[typ]), "r-0"), len(ordered), "the keys of "+typeName(typ)+" are not all distinct")
			is.EqualSlice(t, ordered, scanned, typeName(typ))
			is.EqualSlice(t, ordered, model, typeName(typ))
			is.NotError(t, d.Close(t.Context()))
		}
	})
}

func TestScanRange(t *testing.T) {
	t.Run("should give the rows of a table of each type whose key is within the bounds, in the order of the scan, in a read and in a write", func(t *testing.T) {
		for _, typ := range types {
			w := newWorld(t)
			d := w.serve(t, "a", core.Options{})
			write(t, d, func(tx *core.Tx) {
				is.NotError(t, tx.CreateTable(t.Context(), typedTable("t", typ, s4qlpb.Type_TYPE_INT)))
				for i, k := range edges[typ] {
					is.NotError(t, tx.Upsert(t.Context(), "t", []*s4qlpb.Value{k, row(int64(i))[0]}), text([]*s4qlpb.Value{k}))
				}
			})
			r, err := startRead(t, d)
			is.NotError(t, err)
			var all [][]*s4qlpb.Value
			for row, err := range r.Scan(t.Context(), "t") {
				is.NotError(t, err)
				all = append(all, row)
			}
			// want is the rows of the full scan whose key is within the bounds, by the model's order.
			want := func(lower, upper core.Bound) string {
				var rows []string
				for _, row := range all {
					k := row[:1]
					if lower.Value != nil {
						if c := compareKeys(k, []*s4qlpb.Value{lower.Value}); c < 0 || c == 0 && lower.Open {
							continue
						}
					}
					if upper.Value != nil {
						if c := compareKeys(k, []*s4qlpb.Value{upper.Value}); c > 0 || c == 0 && upper.Open {
							continue
						}
					}
					rows = append(rows, text(row))
				}
				return strings.Join(rows, " | ")
			}
			scanned := func(scan iter.Seq2[[]*s4qlpb.Value, error]) string {
				var rows []string
				for row, err := range scan {
					is.NotError(t, err)
					rows = append(rows, text(row))
				}
				return strings.Join(rows, " | ")
			}
			// Every bound of every value of the edges, also -0.0, closed, open, and none.
			bounds := []core.Bound{{}}
			for _, k := range edges[typ] {
				bounds = append(bounds, core.Bound{Value: k}, core.Bound{Value: k, Open: true})
			}
			tx, err := d.Begin(t.Context())
			is.NotError(t, err)
			cases := 0
			for _, lower := range bounds {
				for _, upper := range bounds {
					bound := func(b core.Bound) string {
						if b.Value == nil {
							return "none"
						}
						return fmt.Sprint(text([]*s4qlpb.Value{b.Value}), " open ", b.Open)
					}
					name := fmt.Sprintf("%v from %v to %v", typeName(typ), bound(lower), bound(upper))
					w := want(lower, upper)
					is.Equal(t, w, scanned(r.ScanRange(t.Context(), "t", lower, upper)), name)
					is.Equal(t, w, scanned(tx.ScanRange(t.Context(), "t", lower, upper)), name)
					if w != "" && w != want(core.Bound{}, core.Bound{}) {
						cases++
					}
				}
			}
			is.True(t, cases > len(bounds), "the bounds leave out some rows and not all of them")
			is.NotError(t, tx.Rollback(t.Context()))
			is.NotError(t, r.Close(t.Context()))
			is.NotError(t, d.Close(t.Context()))
		}
	})

	t.Run("should refuse a bound that is no key of the table, and a bound of a table whose key is two columns", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{LengthLimit: 1000})
		transact(t, d, create("t1", 1, "k"), upsert("t1", 1), create("t2", 2, "a", "b"), upsert("t2", 1, 2))
		cases := []struct {
			name  string
			table string
			b     core.Bound
			want  error
		}{
			{name: "NULL", table: "t1", b: core.Bound{Value: s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build()}, want: core.ErrInvalid},
			{name: "text for an INT key", table: "t1", b: core.Bound{Value: row("1")[0]}, want: core.ErrInvalid},
			{name: "a value of no kind", table: "t1", b: core.Bound{Value: &s4qlpb.Value{}}, want: core.ErrInvalid},
			{name: "a key of two columns", table: "t2", b: core.Bound{Value: row(1)[0]}, want: core.ErrInvalid},
			{name: "no table", table: "t3", b: core.Bound{Value: row(1)[0]}, want: core.ErrNoTable},
		}
		r, err := startRead(t, d)
		is.NotError(t, err)
		tx, err := d.Begin(t.Context())
		is.NotError(t, err)
		for _, c := range cases {
			for _, scan := range []func(lower, upper core.Bound) iter.Seq2[[]*s4qlpb.Value, error]{
				func(lower, upper core.Bound) iter.Seq2[[]*s4qlpb.Value, error] {
					return r.ScanRange(t.Context(), c.table, lower, upper)
				},
				func(lower, upper core.Bound) iter.Seq2[[]*s4qlpb.Value, error] {
					return tx.ScanRange(t.Context(), c.table, lower, upper)
				},
			} {
				// The bound is refused alone, and next to a bound that is a key of t1, on either side.
				valid := core.Bound{Value: row(1)[0]}
				for _, bounds := range [][2]core.Bound{{c.b, {}}, {{}, c.b}, {valid, c.b}, {c.b, valid}} {
					n := 0
					for row, err := range scan(bounds[0], bounds[1]) {
						n++
						is.True(t, row == nil, c.name)
						is.True(t, errors.Is(err, c.want), c.name+": "+fmt.Sprint(err))
					}
					is.Equal(t, 1, n, c.name)
				}
			}
		}
		is.NotError(t, tx.Rollback(t.Context()))
		is.NotError(t, r.Close(t.Context()))
		transact(t, d, func(t *testing.T, tx *core.Tx) {
			is.NotError(t, tx.CreateTable(t.Context(), typedTable("t4", s4qlpb.Type_TYPE_TEXT)))
		})
		r, err = startRead(t, d)
		is.NotError(t, err)
		tx, err = d.Begin(t.Context())
		is.NotError(t, err)
		long := core.Bound{Value: row(strings.Repeat("x", 1001))[0]}
		for _, scan := range []iter.Seq2[[]*s4qlpb.Value, error]{
			r.ScanRange(t.Context(), "t4", long, core.Bound{}),
			r.ScanRange(t.Context(), "t4", core.Bound{}, long),
			tx.ScanRange(t.Context(), "t4", long, core.Bound{}),
			tx.ScanRange(t.Context(), "t4", core.Bound{}, long),
		} {
			n := 0
			for _, err := range scan {
				n++
				is.True(t, errors.Is(err, core.ErrTooBig), fmt.Sprint(err))
			}
			is.Equal(t, 1, n)
		}
		// Of two bounds that are refused, the lower one is named.
		invalid := core.Bound{Value: &s4qlpb.Value{}}
		for _, c := range []struct {
			lower, upper core.Bound
			want         error
		}{{invalid, long, core.ErrInvalid}, {long, invalid, core.ErrTooBig}} {
			for _, scan := range []iter.Seq2[[]*s4qlpb.Value, error]{
				r.ScanRange(t.Context(), "t4", c.lower, c.upper),
				tx.ScanRange(t.Context(), "t4", c.lower, c.upper),
			} {
				n := 0
				for row, err := range scan {
					n++
					is.True(t, row == nil)
					is.True(t, errors.Is(err, c.want), fmt.Sprint(err))
				}
				is.Equal(t, 1, n)
			}
		}
		is.NotError(t, tx.Rollback(t.Context()))
		is.NotError(t, r.Close(t.Context()))
		is.NotError(t, d.Close(t.Context()))
	})

	t.Run("should end with a local failure when SQLite cannot read the rows of the scan", func(t *testing.T) {
		vfs, err := faultvfs.New()
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, vfs.Close()) })
		w := newWorld(t)
		o := core.Options{}
		o.VFS = vfs.Name()
		d := w.serve(t, "a", o)
		transact(t, d, create("t1", 1, "k"), upsert("t1", 1), upsert("t1", 2), upsert("t1", 3))
		r, err := startRead(t, d)
		is.NotError(t, err)
		// The look-up of the table reads the schema, and the new connection of the reader has read no
		// page of the table yet, so the scan reads them from the file, and every read of it fails.
		_, err = r.Table(t.Context(), "t1")
		is.NotError(t, err)
		vfs.Fail(faultvfs.Fault{Ops: faultvfs.Read, Files: faultvfs.MainDB | faultvfs.WAL})
		n := 0
		for row, err := range r.ScanRange(t.Context(), "t1", core.Bound{Value: row(2)[0]}, core.Bound{}) {
			n++
			is.True(t, row == nil)
			is.True(t, errors.Is(err, core.ErrLocal), fmt.Sprint(err))
		}
		is.Equal(t, 1, n)
		is.True(t, vfs.Failures() > 0, "no read failed")
		vfs.Fail(faultvfs.Fault{})
		_ = r.Close(t.Context())
		_ = d.Close(t.Context())

		// A new instance on the cache has a new connection for writes, which has read no page of the
		// table yet either.
		d = w.serve(t, "a", o)
		tx, err := d.Begin(t.Context())
		is.NotError(t, err)
		_, err = tx.Table(t.Context(), "t1")
		is.NotError(t, err)
		failed := vfs.Failures()
		vfs.Fail(faultvfs.Fault{Ops: faultvfs.Read, Files: faultvfs.MainDB | faultvfs.WAL})
		n = 0
		for row, err := range tx.ScanRange(t.Context(), "t1", core.Bound{}, core.Bound{Value: row(2)[0]}) {
			n++
			is.True(t, row == nil)
			is.True(t, errors.Is(err, core.ErrLocal), fmt.Sprint(err))
		}
		is.Equal(t, 1, n)
		is.True(t, vfs.Failures() > failed, "no read failed")
		vfs.Fail(faultvfs.Fault{})
		_ = tx.Rollback(t.Context())
		_ = d.Close(t.Context())
	})
}

// utf16Files are files of SQLite in UTF-16, which a build without UTF-16 cannot make, made with
// SQLite's shell: UTF-16le.db by "pragma page_size = 512; pragma encoding = 'UTF-16le'; create table
// x (a); insert into x values ('abc')", UTF-16le-empty.db by the same with "drop table x" in place of
// the insert, and the files of UTF-16be likewise.
//
//go:embed testdata/UTF-16*.db
var utf16Files embed.FS

func TestOpen_cache_foreign(t *testing.T) {
	// utf16 is whether the build of SQLite has UTF-16: the build in a browser has SQLITE_OMIT_UTF16.
	utf16 := !slices.Contains(sqlite.CompileOptions(), "OMIT_UTF16")
	// writeUTF16File of utf16Files with the name to path.
	writeUTF16File := func(t *testing.T, path, name string) {
		t.Helper()
		b, err := utf16Files.ReadFile("testdata/" + name)
		is.NotError(t, err)
		is.NotError(t, os.WriteFile(path, b, 0o600))
	}
	// made is a cache with the table t1 of the columns k and v, with the row 1,1 and the index i1 on
	// v, that the instance closed. It returns the world and the path of the cache.
	made := func(t *testing.T) (*world, string) {
		t.Helper()
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t1", 1, "k", "v"), upsert("t1", 1, 1), createIndex("i1", "t1", 1))
		is.NotError(t, d.Close(t.Context()))
		return w, filepath.Join(w.dir, "a.db")
	}
	// change the cache at path with plain SQLite, by the statements of statements, which a semicolon
	// and a line break separate, and return its main file after.
	change := func(t *testing.T, path, statements string) []byte {
		t.Helper()
		c, err := sqlite.Open(path)
		is.NotError(t, err)
		for statement := range strings.SplitSeq(statements, ";\n") {
			is.NotError(t, c.Exec(statement), statement)
		}
		is.NotError(t, c.Close())
		before, err := os.ReadFile(path)
		is.NotError(t, err)
		return before
	}
	// unchanged fails the test if the main file of the cache at path is not before.
	unchanged := func(t *testing.T, path string, before []byte, what string) {
		t.Helper()
		after, err := os.ReadFile(path)
		is.NotError(t, err)
		is.True(t, string(before) == string(after), "the instance changed the main file of the cache", what)
	}
	const changed = "something other than s4ql has changed the cache"

	t.Run("should refuse at the open a cache that holds a view, a trigger, a table of a reserved name, or an index on one, or another table s4ql_cache, and leave it as it is", func(t *testing.T) {
		for _, test := range []struct {
			statement string
			why       string
		}{
			{statement: "create view v as select 1", why: `it holds the view "v" on the table "v", which s4ql does not make`},
			{statement: "create view t2 as select * from t1", why: `it holds the view "t2"`},
			{statement: "create trigger tr after insert on t1 begin select 1; end", why: `it holds the trigger "tr" on the table "t1"`},
			{statement: "create trigger tr before delete on s4ql_cache begin select 1; end", why: `it holds the trigger "tr" on the table "s4ql_cache"`},
			{statement: "create table s4ql_other (a int)", why: `it holds the table "s4ql_other"`},
			{statement: "create table S4QL_x (a int primary key) strict, without rowid", why: `it holds the table "S4QL_x"`},
			{statement: "create index s on s4ql_cache (head)", why: `it holds the index "s" on the table "s4ql_cache"`},
			{statement: `create table saved as select * from s4ql_cache;
drop table s4ql_cache;
create table s4ql_cache (id integer primary key, version integer not null, head text not null, database text not null, commits integer not null, log_bytes integer not null) strict;
insert into s4ql_cache select * from saved;
drop table saved`, why: `its table "s4ql_cache" is not declared as s4ql declares it`},
			// The adversarial review of 2026-11-26 found that a cache at the empty log was taken with its
			// tables, which replay of the log then put commit objects on.
			{statement: "update s4ql_cache set head = '" + strings.Repeat("0", 64) + "'", why: `it records no commit object, and holds the table "t1"`},
		} {
			w, path := made(t)
			before := change(t, path, test.statement)

			_, err := core.Open(t.Context(), w.host, w.client(), path, "db", core.Options{})
			is.Error(t, core.ErrCacheVersion, err, test.statement)
			is.True(t, strings.Contains(err.Error(), test.why), err.Error())
			is.True(t, strings.Contains(err.Error(), changed), err.Error())
			unchanged(t, path, before, test.statement)
		}
	})

	// The adversarial review of 2026-11-26 found that such a file got the table s4ql_cache and was
	// used, with SQLite's order of text in UTF-16.
	t.Run("should refuse at the open a file whose text is not in UTF-8, and make nothing in it", func(t *testing.T) {
		for _, encoding := range []string{"UTF-16le", "UTF-16be"} {
			w := newWorld(t)
			path := filepath.Join(w.dir, "a.db")
			if utf16 {
				c, err := sqlite.Open(path)
				is.NotError(t, err)
				// The encoding is written to the file with its first table.
				is.NotError(t, c.Exec("pragma encoding = '"+encoding+"'"))
				is.NotError(t, c.Exec("create table x (a)"))
				is.NotError(t, c.Exec("drop table x"))
				is.NotError(t, c.Close())
			} else {
				// A build without UTF-16 cannot make the file, and would write UTF-8 to it.
				writeUTF16File(t, path, encoding+"-empty.db")
			}

			_, err := core.Open(t.Context(), w.host, w.client(), path, "db", core.Options{})
			is.Error(t, core.ErrCacheVersion, err, encoding)
			is.True(t, strings.Contains(err.Error(), "its text is in the encoding "+encoding+", not UTF-8"), err.Error())
			// The open puts the file into the journal mode wal before it looks, and writes nothing else.
			c, err := sqlite.Open(path)
			is.NotError(t, err)
			s, err := c.Prepare("select count(*) from sqlite_schema")
			is.NotError(t, err)
			ok, err := s.Step()
			is.NotError(t, err)
			is.True(t, ok)
			is.Equal(t, int64(0), s.ColumnInt64(0), encoding)
			is.NotError(t, s.Finalize())
			is.NotError(t, c.Close())
		}
	})

	t.Run("should refuse at the open a file whose schema is in UTF-16", func(t *testing.T) {
		for _, encoding := range []string{"UTF-16le", "UTF-16be"} {
			w := newWorld(t)
			path := filepath.Join(w.dir, "a.db")
			writeUTF16File(t, path, encoding+".db")

			_, err := core.Open(t.Context(), w.host, w.client(), path, "db", core.Options{})
			if utf16 {
				is.Error(t, core.ErrCacheVersion, err, encoding)
				is.True(t, strings.Contains(err.Error(), "its text is in the encoding "+encoding+", not UTF-8"), err.Error())
				continue
			}
			// A build without UTF-16 reads the schema as UTF-8, and SQLite itself refuses it.
			is.Error(t, core.ErrLocal, err, encoding)
			is.True(t, strings.Contains(err.Error(), "malformed database schema"), err.Error())
		}
	})

	t.Run("should accept at the open a table of SQLite's own, such as sqlite_stat1", func(t *testing.T) {
		w, path := made(t)
		change(t, path, "analyze")
		d := w.serve(t, "a", core.Options{})
		is.Equal(t, "t1(k*0,v) +i1(1): 1,1", read(t, d))
	})

	t.Run("should refuse at the first look-up a table that s4ql does not make, stop for good, and leave the cache as it is", func(t *testing.T) {
		for _, test := range []struct {
			// statement that makes the table t9 with the columns k and v, of type int, and the key k,
			// which pragma_table_info reports as a table that s4ql makes, so that only the text of the
			// statement tells it from one.
			statement string
		}{
			{statement: `create table t9 (k int primary key not null, v int default 1) strict`},
			{statement: `create table "t9" ("k" int primary key, "v" int not null) strict`},
			{statement: `create table "t9" ("k" text primary key collate nocase, "v" int not null) strict, without rowid`},
			{statement: `create table "t9" ("k" int primary key, "v" int not null, "g" int generated always as ("v" + 1)) strict, without rowid`},
			{statement: `create table "t9" ("k" int primary key, "v" int not null, "g" int as ("v" + 1) stored) strict, without rowid`},
			{statement: `create table "t9" ("k" int primary key, "v" int not null check ("v" > 0)) strict, without rowid`},
			{statement: `create table "t9" ("k" int primary key, "v" int not null, check ("v" > 0)) strict, without rowid`},
			{statement: `create table "t9" ("k" int primary key, "v" int not null default (1)) strict, without rowid`},
			{statement: `create table "t9" ("k" int primary key, "v" int not null) without rowid`},
			{statement: `create table "t9" ("k" int primary key, "v" int not null references "t1" ("k")) strict, without rowid`},
			{statement: `create table "t9" ("k" int primary key, "v" int not null, foreign key ("v") references "t1") strict, without rowid`},
			{statement: `create table "t9" ("k" int primary key on conflict replace, "v" int not null) strict, without rowid`},
			{statement: `create table "t9" ("k" int primary key desc, "v" int not null) strict, without rowid`},
			{statement: `create table "t9" ("k" int, "v" int not null, primary key ("k")) strict, without rowid`},
			{statement: `create table "t9" ("k" int primary key, "v" int not null unique) strict, without rowid`},
			{statement: `create table "t9" ("k" int primary key, "v" int not null collate nocase) strict, without rowid`},
			{statement: `create table "t9" ("k" int primary key, "v" int not null constraint c) strict, without rowid`},
			{statement: `create table t9 (k int primary key, v int not null) strict, without rowid`},
			{statement: `create table "t9" ("k" int primary key, "v" int not null)  strict, without rowid`},
			{statement: `create table "t9" ("k" INT primary key, "v" int not null) strict, without rowid`},
			{statement: `create table "t9" ("k" int PRIMARY KEY, "v" int not null) strict, without rowid`},
			{statement: `create table "t9" ("k" int primary key, "v" int not null) strict,without rowid`},
			{statement: `create table "t9" ("k" int primary key, "v" int not null) without rowid, strict`},
			{statement: `create table if not exists "t9" ("k" int primary key, "v" int not null) strict, without rowid /* a comment */`},
		} {
			w, path := made(t)
			change(t, path, test.statement)
			d := w.serve(t, "a", core.Options{})
			// The instance has opened the cache, and a read of t1 still answers.
			is.Equal(t, "t1(k*0,v) +i1(1)", func() string {
				r, err := startRead(t, d)
				is.NotError(t, err)
				defer func() { is.NotError(t, r.Close(t.Context())) }()
				ct, err := r.Table(t.Context(), "t1")
				is.NotError(t, err)
				indexes, err := r.Indexes(t.Context(), "t1")
				is.NotError(t, err)
				return describe(ct) + describeIndexes(indexes)
			}(), test.statement)
			is.NotError(t, d.Close(t.Context()))
			before, err := os.ReadFile(path)
			is.NotError(t, err)

			for _, write := range []bool{false, true} {
				d := w.serve(t, "a", core.Options{})
				var err error
				if write {
					tx, beginErr := d.Begin(t.Context())
					is.NotError(t, beginErr)
					_, err = tx.Get(t.Context(), "T9", row(1))
					_ = tx.Rollback(t.Context())
				} else {
					r, readErr := startRead(t, d)
					is.NotError(t, readErr)
					_, err = r.Get(t.Context(), "T9", row(1))
					_ = r.Close(t.Context())
				}
				is.Error(t, core.ErrCacheVersion, err, test.statement)
				is.Error(t, core.ErrLocal, err, test.statement)
				why := `its table "t9" is not declared as s4ql declares a table of its columns`
				if strings.Contains(test.statement, `references "t1" ("k")`) {
					why = `it records 0 of the 1 foreign keys of its table "t9"`
				}
				is.True(t, strings.Contains(err.Error(), why), err.Error())
				is.True(t, strings.Contains(err.Error(), changed), err.Error())
				is.True(t, isDone(d), test.statement)
				_ = d.Close(t.Context())
				unchanged(t, path, before, test.statement)
			}
		}
	})

	t.Run("should refuse at the first look-up a virtual table whose module is not there", func(t *testing.T) {
		w, path := made(t)
		before := change(t, path, `pragma writable_schema = on;
insert into sqlite_schema values ('table', 't9', 't9', 0, 'CREATE VIRTUAL TABLE t9 USING nomodule(k, v)')`)
		d := w.serve(t, "a", core.Options{})
		r, err := startRead(t, d)
		is.NotError(t, err)
		_, err = r.Get(t.Context(), "t9", row(1))
		is.Error(t, core.ErrCacheVersion, err)
		is.True(t, strings.Contains(err.Error(), `its table "t9" is not declared as s4ql declares a table`), err.Error())
		_ = r.Close(t.Context())
		is.True(t, isDone(d))
		_ = d.Close(t.Context())
		unchanged(t, path, before, "a virtual table")
	})

	t.Run("should refuse a table that gets a trigger while the instance runs, at its first look-up in the next transaction", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t1", 1, "k", "v"), upsert("t1", 1, 1))
		is.Equal(t, "t1(k*0,v): 1,1", read(t, d))
		change(t, filepath.Join(w.dir, "a.db"), "create trigger tr after insert on t1 begin select 1; end")

		tx, err := d.Begin(t.Context())
		is.NotError(t, err)
		_, err = tx.Get(t.Context(), "t1", row(1))
		is.Error(t, core.ErrCacheVersion, err)
		is.True(t, strings.Contains(err.Error(), `the table "t1" has the trigger "tr"`), err.Error())
		_ = tx.Rollback(t.Context())
		is.True(t, isDone(d))
	})

	t.Run("should refuse at the first scan an index that s4ql does not make, stop for good, and leave the cache as it is", func(t *testing.T) {
		for _, test := range []struct {
			statement string
			// why, unless the reason is that the index is not declared as s4ql declares it.
			why string
		}{
			{statement: `create index "i9" on "t1" ("v" collate binary)`, why: `the index "i9" of its table "t1" has the collation "binary"`},
			{statement: `create index "i9" on "t1" ("v" asc)`},
			{statement: `create index "i9" on "T1" ("v")`},
			{statement: `create index i9 on t1 (v)`},
			{statement: `create index "i9" on "t1" ("v", "k")  `},
			{statement: `create index "i9" on "t1"("v")`},
			{statement: `create index "i9" on "t1" ("V")`},
		} {
			statement, why := test.statement, test.why
			if why == "" {
				why = `the index "i9" of its table "t1" is not declared as s4ql declares an index of its columns`
			}
			w, path := made(t)
			before := change(t, path, statement)
			d := w.serve(t, "a", core.Options{})
			r, err := startRead(t, d)
			is.NotError(t, err)
			got, err := r.Get(t.Context(), "t1", row(1))
			is.NotError(t, err, statement)
			is.Equal(t, "1,1", text(got), statement)
			_, err = r.Indexes(t.Context(), "t1")
			is.Error(t, core.ErrCacheVersion, err, statement)
			is.True(t, strings.Contains(err.Error(), why), err.Error())
			is.True(t, strings.Contains(err.Error(), changed), err.Error())
			_ = r.Close(t.Context())
			is.True(t, isDone(d), statement)
			_ = d.Close(t.Context())
			unchanged(t, path, before, statement)
		}
	})

	t.Run("should accept every table and index that the core makes, of random shapes and names, after a close and an open and after a replay into an empty cache", func(t *testing.T) {
		rounds := 100
		if testing.Short() {
			rounds = 15
		}
		for round := range rounds {
			rng := rand.New(rand.NewPCG(uint64(round), 11))
			w := newWorld(t)
			d := w.serve(t, "a", core.Options{})
			// taken holds the folded names of the tables and indexes, which share their names.
			taken := map[string]bool{}
			for range 1 + rng.IntN(3) {
				write(t, d, func(tx *core.Tx) {
					for range 1 + rng.IntN(4) {
						ct := randomTable(rng, randomName(rng, taken))
						is.NotError(t, tx.CreateTable(t.Context(), ct), describe(ct))
						for range rng.IntN(5) {
							is.NotError(t, tx.Upsert(t.Context(), ct.GetTable(), randomValues(rng, ct)), describe(ct))
						}
						for range rng.IntN(4) {
							ci := randomTableIndex(rng, randomName(rng, taken), ct)
							is.NotError(t, tx.CreateIndex(t.Context(), ci), describeIndex(ci))
						}
					}
				})
			}
			want := read(t, d)
			is.NotError(t, d.Close(t.Context()))
			again := w.serve(t, "a", core.Options{})
			is.Equal(t, want, read(t, again), "after a close and an open, in round", round)
			is.NotError(t, again.Close(t.Context()))
			replayed := w.serve(t, "b", core.Options{})
			is.Equal(t, want, read(t, replayed), "after a replay, in round", round)
			is.NotError(t, replayed.Close(t.Context()))
		}
	})
}

// randomName of a table or an index that taken, the folded names that are in use, does not hold:
// one of [hostile], or random characters, which it adds to taken. The names that start with "s4ql_"
// or "sqlite_" are the core's and SQLite's, and are never drawn.
func randomName(rng *rand.Rand, taken map[string]bool) string {
	for {
		var name string
		if rng.IntN(2) == 0 {
			name = hostile[rng.IntN(len(hostile))]
		} else {
			name = randomText(rng, 1+rng.IntN(12))
		}
		if folded := foldName(name); !taken[folded] && !strings.HasPrefix(folded, "s4ql_") && !strings.HasPrefix(folded, "sqlite_") {
			taken[folded] = true
			return name
		}
	}
}

// randomText of n characters, valid UTF-8 without NUL: mostly printable ASCII, the quotes among it,
// and now and then a control character, a character of several bytes, or the largest one.
func randomText(rng *rand.Rand, n int) string {
	var b strings.Builder
	for range n {
		switch rng.IntN(10) {
		case 0:
			b.WriteRune(rune(1 + rng.IntN(31)))
		case 1:
			b.WriteRune([]rune{'é', '日', '🥪', 0x10ffff, 0x200b, '"', '\''}[rng.IntN(7)])
		default:
			b.WriteRune(rune(' ' + rng.IntN(95)))
		}
	}
	s := b.String()
	if !utf8.ValidString(s) {
		panic("not valid UTF-8")
	}
	return s
}

// randomTable of the given name: one to six columns of random names and types, a primary key of
// some of them in any order, and columns outside it that take NULL or not, each with a default of
// its type, a default of NULL, a default that is an operation or a call of its type, where there is
// one, or none.
func randomTable(rng *rand.Rand, name string) *s4qlpb.CreateTable {
	types := []s4qlpb.Type{s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_REAL, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_BLOB}
	columns := 1 + rng.IntN(6)
	taken := map[string]bool{}
	ct := s4qlpb.CreateTable_builder{Table: new(name)}
	for range columns {
		column := s4qlpb.Column_builder{Name: new(randomName(rng, taken)), Type: new(types[rng.IntN(len(types))])}
		ct.Columns = append(ct.Columns, column.Build())
	}
	positions := rng.Perm(columns)
	for _, position := range positions[:1+rng.IntN(columns)] {
		ct.PrimaryKey = append(ct.PrimaryKey, uint32(position))
	}
	built := ct.Build()
	for i, c := range built.GetColumns() {
		if !slices.Contains(built.GetPrimaryKey(), uint32(i)) && rng.IntN(2) == 0 {
			c.SetNullable(true)
		}
		switch rng.IntN(5) {
		case 0:
			c.SetDefault(literal(row(nil)[0]))
		case 1, 2:
			c.SetDefault(literal(randomValue(rng, c.GetType())))
		case 3:
			if pool := trees[c.GetType()]; len(pool) > 0 {
				c.SetDefault(pool[rng.IntN(len(pool))])
			}
		}
	}
	return built
}

// randomValue of the type: one of its [edges], or for a real now and then random bits that are a
// number.
func randomValue(rng *rand.Rand, typ s4qlpb.Type) *s4qlpb.Value {
	if typ == s4qlpb.Type_TYPE_REAL && rng.IntN(2) == 0 {
		for {
			if r := math.Float64frombits(rng.Uint64()); !math.IsNaN(r) && !math.IsInf(r, 0) {
				return row(r)[0]
			}
		}
	}
	pool := edges[typ]
	return pool[rng.IntN(len(pool))]
}

// randomValues of a row of the table, with NULL now and then in a column that takes it.
func randomValues(rng *rand.Rand, ct *s4qlpb.CreateTable) []*s4qlpb.Value {
	values := make([]*s4qlpb.Value, len(ct.GetColumns()))
	for i, c := range ct.GetColumns() {
		if c.GetNullable() && rng.IntN(4) == 0 {
			values[i] = row(nil)[0]
		} else {
			values[i] = randomValue(rng, c.GetType())
		}
	}
	return values
}

// randomTableIndex with the given name on the table: some of its columns, in any order, each in
// either direction.
func randomTableIndex(rng *rand.Rand, name string, ct *s4qlpb.CreateTable) *s4qlpb.CreateIndex {
	positions := rng.Perm(len(ct.GetColumns()))
	ci := s4qlpb.CreateIndex_builder{Index: new(name), Table: new(ct.GetTable())}
	for _, position := range positions[:1+rng.IntN(len(positions))] {
		column := s4qlpb.IndexColumn_builder{Column: new(uint32(position))}
		if rng.IntN(2) == 0 {
			column.Descending = new(true)
		}
		ci.Columns = append(ci.Columns, column.Build())
	}
	return ci.Build()
}

func TestDB_sync(t *testing.T) {
	t.Run("should stop for good at the commit whose sync of the write-ahead log fails, return nil from that commit, and serve it after a start from the recorded position", func(t *testing.T) {
		w := newWorld(t)
		vfs, options := checkpointFaults(t, 0)
		rec := &recorder{}
		options.Logger = rec.logger()
		d := w.serve(t, "a", options)
		transact(t, d, create("t1", 1, "k", "v"))

		// With synchronous = full, the commit to the cache syncs the log, and that sync fails. The
		// commit to the cache comes after the manifest swap, so the transaction is in the log.
		vfs.Fail(faultvfs.Fault{Ops: faultvfs.Sync, Files: faultvfs.WAL, Times: 1})
		transact(t, d, upsert("t1", 1, 10))
		is.True(t, isDone(d))
		is.Equal(t, 1, vfs.Failures())
		err := d.Err()
		is.Error(t, core.ErrLocal, err)
		is.True(t, strings.Contains(err.Error(), "the commit of the cache after the manifest swap"), err.Error())
		se, ok := errors.AsType[*sqlite.Error](err)
		is.True(t, ok && se.Code == 1034, "not SQLITE_IOERR_FSYNC: "+err.Error())
		commits := rec.named(core.EventCommit)
		is.Equal(t, "committed_and_stopped", commits[len(commits)-1][core.AttrOutcome])
		is.Equal(t, 0, len(rec.named(core.EventCheckpoint)))

		// Whether the transaction reached the cache or not, the next start serves it: from the cache,
		// or by catching up from the position that the cache records.
		is.NotError(t, d.Close(t.Context()))
		again := w.serve(t, "a", core.Options{})
		is.Equal(t, "t1(k*0,v): 1,10", read(t, again))
		is.NotError(t, again.Close(t.Context()))
		is.Equal(t, "t1(k*0,v): 1,10", read(t, w.serve(t, "b", core.Options{})))
	})

	t.Run("should stop at the first commit when every sync fails, where synchronous = normal and SQLite's automatic checkpoint let every commit succeed", func(t *testing.T) {
		w := newWorld(t)
		vfs, options := checkpointFaults(t, 0)
		d := w.serve(t, "a", options)
		transact(t, d, create("t1", 1, "k", "v"))
		vfs.Fail(faultvfs.Fault{Ops: faultvfs.Sync, Files: faultvfs.AnyFile})
		transact(t, d, rows(0, 2000)...)
		is.True(t, isDone(d))
		is.Error(t, core.ErrLocal, d.Err())
		// The sync of the log at the commit is the first that fails, and nothing syncs after the stop.
		is.Equal(t, 1, vfs.Failures())
		vfs.Fail(faultvfs.Fault{})
		is.NotError(t, d.Close(t.Context()))
		is.Equal(t, keyed(2000), read(t, w.serve(t, "a", core.Options{})))
	})
}

func TestReader_Read_kept(t *testing.T) {
	// what a read transaction of rd reads of the table t1: its definition, its indexes, and its rows.
	what := func(t *testing.T, rd *core.Reader) string {
		t.Helper()
		r, err := rd.Read(t.Context())
		is.NotError(t, err)
		defer func() { is.NotError(t, r.Close(t.Context())) }()
		ct, err := r.Table(t.Context(), "t1")
		if errors.Is(err, core.ErrNoTable) {
			return "none"
		}
		is.NotError(t, err)
		cis, err := r.Indexes(t.Context(), "t1")
		is.NotError(t, err)
		var b strings.Builder
		for _, c := range ct.GetColumns() {
			fmt.Fprint(&b, c.GetName(), " ", c.GetType(), ", ")
		}
		for _, ci := range cis {
			fmt.Fprint(&b, "index ", ci.GetIndex(), ", ")
		}
		for row, err := range r.ScanIndex(t.Context(), "t1", core.IndexScan{Lower: core.Bound{Value: row(0)[0]}}) {
			is.NotError(t, err)
			fmt.Fprint(&b, "row ", text(row), ", ")
		}
		return strings.TrimSuffix(b.String(), ", ")
	}

	t.Run("should prepare and read the schema once for transactions that do the same, and read the rows of each", func(t *testing.T) {
		d := newWorld(t).serve(t, "a", core.Options{})
		transact(t, d, create("t1", 1, "k", "v"), createIndex("i1", "t1", 1), upsert("t1", 1, 10))
		rd := newReader(t, d)
		is.Equal(t, "k TYPE_INT, v TYPE_INT, index i1, row 1,10", what(t, rd))
		is.Equal(t, "k TYPE_INT, v TYPE_INT, index i1, row 1,10", what(t, rd))
		r, err := rd.Read(t.Context())
		is.NotError(t, err)
		reads, prepared := r.SchemaReads(), r.Prepared()
		is.NotError(t, r.Close(t.Context()))

		transact(t, d, upsert("t1", 2, 20))
		for range 3 {
			is.Equal(t, "k TYPE_INT, v TYPE_INT, index i1, row 1,10, row 2,20", what(t, rd))
		}

		r, err = rd.Read(t.Context())
		is.NotError(t, err)
		is.Equal(t, reads, r.SchemaReads())
		is.Equal(t, prepared, r.Prepared())
		is.NotError(t, r.Close(t.Context()))
	})

	t.Run("should see each change of the schema since the last transaction of the reader", func(t *testing.T) {
		d := newWorld(t).serve(t, "a", core.Options{})
		rd := newReader(t, d)
		is.Equal(t, "none", what(t, rd))
		for _, test := range []struct {
			steps    []step
			expected string
		}{
			{[]step{create("t1", 1, "k", "v"), upsert("t1", 1, 10)}, "k TYPE_INT, v TYPE_INT, row 1,10"},
			{[]step{createIndex("i1", "t1", 1)}, "k TYPE_INT, v TYPE_INT, index i1, row 1,10"},
			{[]step{addColumn("t1", s4qlpb.Column_builder{Name: new("w"), Type: s4qlpb.Type_TYPE_TEXT.Enum(), Nullable: new(true)}.Build())}, "k TYPE_INT, v TYPE_INT, w TYPE_TEXT, index i1, row 1,10,null"},
			{[]step{dropIndex("i1")}, "k TYPE_INT, v TYPE_INT, w TYPE_TEXT, row 1,10,null"},
			{[]step{dropColumn("t1", 2)}, "k TYPE_INT, v TYPE_INT, row 1,10"},
			{[]step{dropTable("t1"), create("t1", 1, "v", "k"), upsert("t1", 7, 8)}, "v TYPE_INT, k TYPE_INT, row 7,8"},
			{[]step{dropTable("t1")}, "none"},
		} {
			transact(t, d, test.steps...)
			is.Equal(t, test.expected, what(t, rd))
			is.Equal(t, test.expected, what(t, rd))
		}
	})

	t.Run("should not keep a table of a transaction that was rolled back", func(t *testing.T) {
		d := newWorld(t).serve(t, "a", core.Options{})
		transact(t, d, create("t1", 1, "k"))
		// The next change of the schema gives SQLite's schema the version that the rolled back one had.
		for _, columns := range [][]string{{"k", "a"}, {"k", "b", "c"}} {
			tx, err := d.Begin(t.Context())
			is.NotError(t, err)
			dropTable("t1")(t, tx)
			create("t1", 1, columns...)(t, tx)
			_, err = tx.Table(t.Context(), "t1")
			is.NotError(t, err)
			is.NotError(t, tx.Rollback(t.Context()))

			tx, err = d.Begin(t.Context())
			is.NotError(t, err)
			ct, err := tx.Table(t.Context(), "t1")
			is.NotError(t, err)
			is.Equal(t, 1, len(ct.GetColumns()))
			is.NotError(t, tx.Rollback(t.Context()))
		}
	})

	t.Run("should refuse a table that something other than s4ql changed since the last transaction of the reader", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t1", 1, "k", "v"), upsert("t1", 1, 10))
		rd := newReader(t, d)
		is.Equal(t, "k TYPE_INT, v TYPE_INT, row 1,10", what(t, rd))

		c, err := sqlite.Open(filepath.Join(w.dir, "a.db"))
		is.NotError(t, err)
		is.NotError(t, c.Exec("create trigger x1 after insert on t1 begin select 1; end"))
		is.NotError(t, c.Close())

		r, err := rd.Read(t.Context())
		is.NotError(t, err)
		_, err = r.Table(t.Context(), "t1")
		is.Error(t, core.ErrCacheVersion, err)
	})
}

// logPages is the number of frames in the write-ahead log of the cache at path, each of which holds a page.
func logPages(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path + "-wal")
	is.NotError(t, err)
	return (info.Size() - 32) / (24 + 4096)
}

func TestTx_Upsert_keptColumns(t *testing.T) {
	integer := s4qlpb.Type_TYPE_INT
	unique := func(ct *s4qlpb.CreateTable, position uint32) *s4qlpb.CreateTable {
		ct.SetUnique([]*s4qlpb.UniqueConstraint{s4qlpb.UniqueConstraint_builder{Columns: []uint32{position}}.Build()})
		return ct
	}

	t.Run("should write no page of an index for a new value of a column that the index does not hold", func(t *testing.T) {
		const rows = 3000
		// pages that a transaction writes that changes the column at position 2 of ten rows far apart in a table with
		// the given indexes, and in one more, position 1.
		pages := func(t *testing.T, column int, ct *s4qlpb.CreateTable, steps ...step) int64 {
			t.Helper()
			w := newWorld(t)
			var o core.Options
			o.CheckpointAfter(1 << 30)
			d := w.serve(t, "a", o)
			transact(t, d, append([]step{createWith(ct)}, steps...)...)
			transact(t, d, func(t *testing.T, tx *core.Tx) {
				for i := range rows {
					// The entries of an index are in another order than the rows.
					upsert("t1", i, i*7919%rows, 0)(t, tx)
				}
			})
			before := logPages(t, filepath.Join(w.dir, "a.db"))
			transact(t, d, func(t *testing.T, tx *core.Tx) {
				for i := 0; i < rows; i += rows / 10 {
					values := []any{i, i * 7919 % rows, 0}
					values[column] = -1 - i
					upsert("t1", values...)(t, tx)
				}
			})
			return logPages(t, filepath.Join(w.dir, "a.db")) - before
		}
		table := func() *s4qlpb.CreateTable { return typedTable("t1", integer, integer, integer) }
		without := pages(t, 2, table())
		is.True(t, without > 1, fmt.Sprint(without, " pages"))
		is.Equal(t, without, pages(t, 2, table(), createIndex("i1", "t1", 1)))
		is.Equal(t, without, pages(t, 2, table(), createIndex("i1", "t1", 1, 0)))
		is.Equal(t, without, pages(t, 2, unique(table(), 1)))
		// The new value of a column that an index holds is written there.
		is.True(t, pages(t, 1, table(), createIndex("i1", "t1", 1)) > without, "no page of the index was written")
	})

	t.Run("should prepare a bounded number of statements for the updates of a table with many indexes, whichever columns stay", func(t *testing.T) {
		const columns = 8
		d := newWorld(t).serve(t, "a", core.Options{})
		table := typedTable("t1", slices.Repeat([]s4qlpb.Type{integer}, 1+columns)...)
		steps := []step{createWith(table), upsert("t1", slices.Repeat([]any{0}, 1+columns)...)}
		for i := range columns {
			steps = append(steps, createIndex(fmt.Sprint("i", i), "t1", 1+i))
		}
		transact(t, d, steps...)
		transact(t, d, func(t *testing.T, tx *core.Tx) {
			before := tx.Prepared()
			values := slices.Repeat([]any{0}, 1+columns)
			for changes := range 1 << columns {
				for i := range columns {
					if changes&(1<<i) != 0 {
						values[1+i] = values[1+i].(int) + 1
					}
				}
				upsert("t1", values...)(t, tx)
			}
			is.True(t, tx.Prepared()-before <= core.MaxKeptSets+10, fmt.Sprint(tx.Prepared()-before, " statements were prepared"))
			got, err := tx.Get(t.Context(), "t1", row(0))
			is.NotError(t, err)
			is.Equal(t, text(row(values...)), text(got))
		})
	})

	t.Run("should keep the indexes and the values bit for bit for any order of values, as a replay writes them", func(t *testing.T) {
		n := 60
		if testing.Short() || raceEnabled || asanEnabled {
			n = 10
		}
		for seed := range n {
			r := rand.New(rand.NewPCG(uint64(seed), 0x1dea))
			w := newWorld(t)
			d := w.serve(t, "a", coretest.SpoolMemoryOf(core.Options{}, uint64(seed)))
			// A zero of either sign comes often, since the two are equal and are not the same value.
			pick := func(typ s4qlpb.Type) *s4qlpb.Value {
				if typ == s4qlpb.Type_TYPE_REAL && r.IntN(2) == 0 {
					return row(math.Copysign(0, float64(r.IntN(2)*2-1)))[0]
				}
				return edges[typ][r.IntN(len(edges[typ]))]
			}
			a, b, c := types[r.IntN(len(types))], types[r.IntN(len(types))], types[r.IntN(len(types))]
			steps := []step{createWith(nullableTable(typedTable("t1", integer, a, b, c), 1, 2, 3))}
			for i, columns := range [][]any{{1}, {2, desc(1)}, {1, 3}} {
				if r.IntN(2) == 0 {
					steps = append(steps, createIndex(fmt.Sprint("i", i), "t1", columns...))
				}
			}
			transact(t, d, steps...)
			// The rows that the table must hold.
			want := map[int]string{}
			for range 6 {
				transact(t, d, func(t *testing.T, tx *core.Tx) {
					for range 12 {
						key := r.IntN(4)
						values := row(key, nil, nil, nil)
						for i, typ := range []s4qlpb.Type{a, b, c} {
							if r.IntN(5) > 0 {
								values[1+i] = pick(typ)
							}
						}
						is.NotError(t, tx.Upsert(t.Context(), "t1", values))
						want[key] = text(values)
					}
				})
			}
			var rows []string
			for _, key := range slices.Sorted(maps.Keys(want)) {
				rows = append(rows, want[key])
			}
			is.NotError(t, d.Close(t.Context()))
			replayed := w.serve(t, "b", core.Options{})
			is.NotError(t, replayed.Close(t.Context()))
			_, own, err := cacheDump(filepath.Join(w.dir, "a.db"))
			is.NotError(t, err, fmt.Sprint("seed ", seed))
			for _, row := range rows {
				is.True(t, strings.Contains(show(own), row), fmt.Sprint("seed ", seed, ": the cache has no row ", row, " in ", show(own)))
			}
			is.Equal(t, show(own), cacheState(t, filepath.Join(w.dir, "b.db")), fmt.Sprint("seed ", seed))
		}
	})
}
