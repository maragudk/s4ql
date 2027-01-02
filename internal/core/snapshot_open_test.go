package core_test

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/coretest"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sim"
	"maragu.dev/s4ql/internal/sqlite"
	"maragu.dev/s4ql/internal/sqlite/faultvfs"
	"maragu.dev/s4ql/internal/store"
	"maragu.dev/s4ql/internal/store/simstore"
)

// getStore calls before with the key of each get.
type getStore struct {
	store.Store
	before func(key string)
}

func (s getStore) Get(ctx context.Context, key string) (io.ReadCloser, store.Version, error) {
	s.before(key)
	return s.Store.Get(ctx, key)
}

// seedSnapshot gives the database a log of two commits, a snapshot of them whose tables have two parts and
// one, and as many commits after it as after says. It returns the state after the last one.
func (w *world) seedSnapshot(t *testing.T, after int) (want string) {
	t.Helper()
	o := core.Options{}
	o.SnapshotPartSize(1)
	d := w.serve(t, "seed", o)
	transact(t, d, create("t1", 1, "k"), upsert("t1", 1), upsert("t1", 2), createIndex("i1", "t1", 0))
	transact(t, d, create("t2", 1, "k", "v"), upsert("t2", 1, 10))
	_, _, err := d.Snapshot(t.Context())
	is.NotError(t, err)
	for i := range after {
		transact(t, d, upsert("t1", i+3), upsert("t2", 1, 11+i))
	}
	want = read(t, d)
	is.NotError(t, d.Close(t.Context()))
	return want
}

func TestDB_catchUp_snapshot(t *testing.T) {
	t.Run("should start an empty cache from the snapshot that the manifest names, and download the commits after it alone", func(t *testing.T) {
		for _, after := range []int{0, 1, 3} {
			bubble(t, func(t *testing.T, w *world) {
				want := w.seedSnapshot(t, after)
				events := &recorder{}
				s := newScriptStore(w.client())
				d := w.openOn(t, "a", s, core.Options{Logger: events.logger()})
				is.NotError(t, waitLong(t, d))
				is.Equal(t, want, read(t, d))
				is.Equal(t, after, s.count("get", "/commits/"))
				is.Equal(t, 4, s.count("get", "/snapshots/"))

				caught := events.named(core.EventCatchUp)
				is.Equal(t, 1, len(caught))
				is.Equal(t, "snapshot", at(caught[0], "catch_up.source"))
				is.Equal(t, fmt.Sprint(after), at(caught[0], "catch_up.commits"))
				is.Equal(t, format.EmptyLog.String(), at(caught[0], "catch_up.from"))
				is.Equal(t, w.manifest(t).Snapshot.String(), at(caught[0], "snapshot.name"))
				is.Equal(t, "3", at(caught[0], "snapshot.rows"))
				is.Equal(t, "3", at(caught[0], "snapshot.parts"))
				is.Equal(t, "4", at(caught[0], "snapshot.downloads"))

				// The cache goes on from there.
				transact(t, d, upsert("t1", 9))
				want = read(t, d)
				is.NotError(t, d.Close(t.Context()))
				is.Equal(t, want, read(t, w.serve(t, "b", core.Options{})))
			})
		}
	})

	t.Run("should have the rows, types, and order of a cache that applied the log, at the limits of the values, a batch, and a part", func(t *testing.T) {
		const mib = 1 << 20
		types := []s4qlpb.Type{s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_REAL, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_BLOB}
		steps := []step{createWith(nullableTable(typedTable("values", types...), 1, 2, 3, 4))}
		for _, vs := range [][]any{
			{int64(math.MinInt64), int64(math.MinInt64), -math.MaxFloat64, "", []byte{}},
			{-1, 0, math.Copysign(0, -1), " ", []byte{0}},
			{0, nil, nil, nil, nil},
			{1, 1, 1.0, "1", []byte("1")},
			{2, 1 << 53, float64(1 << 53), "1.0", []byte{0xff}},
			{3, -128, 5e-324, "\U0010ffff", []byte("é")},
			{int64(math.MaxInt64), int64(math.MaxInt64), math.MaxFloat64, "é", nil},
		} {
			steps = append(steps, upsert("values", vs...))
		}
		// A table by each type of key, in the order of SQLite and not in that of their writes, and one without rows
		// between them.
		steps = append(steps,
			createWith(typedTable("reals", s4qlpb.Type_TYPE_REAL)), upsert("reals", 2.0), upsert("reals", -1.0), upsert("reals", 10.0), upsert("reals", 0.5),
			createWith(typedTable("empty", types...)), createIndex("empty_i", "empty", 1), createIndex("empty_a", "empty", 2),
			createWith(typedTable("texts", s4qlpb.Type_TYPE_TEXT)), upsert("texts", "b"), upsert("texts", ""), upsert("texts", "é"), upsert("texts", "B"), upsert("texts", "a"),
			createWith(typedTable("blobs", s4qlpb.Type_TYPE_BLOB)), upsert("blobs", []byte{1}), upsert("blobs", []byte{}), upsert("blobs", []byte{0xff}), upsert("blobs", []byte{0, 1}))
		for i := range 100 {
			steps = append(steps, create(fmt.Sprint("many", 99-i), 1, "k"), upsert(fmt.Sprint("many", 99-i), i))
		}
		// encoded is the size of a row in a batch.
		encoded := func(values []*s4qlpb.Value) int {
			return 1 + protowire.SizeBytes(proto.Size(s4qlpb.Row_builder{Values: values}.Build()))
		}
		// batches and parts are the rows of each batch of a table and of each part of a mebibyte, for the tables whose rows
		// take the sizes in a batch.
		batches, parts := map[string][]int{}, map[string][]int{}
		sized := func(table string, typ s4qlpb.Type, inBatches, inParts []int, sizes ...int) {
			batches[table], parts[table] = inBatches, inParts
			steps = append(steps, createWith(typedTable(table, s4qlpb.Type_TYPE_INTEGER, typ)))
			for i, size := range sizes {
				value := func(n int) any {
					if typ == s4qlpb.Type_TYPE_TEXT {
						return strings.Repeat("s", n)
					}
					return bytes.Repeat([]byte{byte(i)}, n)
				}
				// What is around the value takes a few bytes, which the first value is too long by.
				vs := row(i+1, value(2*size-encoded(row(i+1, value(size)))))
				is.Equal(t, size, encoded(vs))
				steps = append(steps, func(t *testing.T, tx *core.Tx) {
					t.Helper()
					is.NotError(t, tx.Upsert(t.Context(), table, vs))
				})
			}
		}
		for _, typ := range []s4qlpb.Type{s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_BLOB} {
			name := strings.ToLower(strings.TrimPrefix(typ.String(), "TYPE_"))
			sized(name+"_under", typ, []int{2}, []int{2}, mib/2, mib/2-1)
			sized(name+"_full", typ, []int{2}, []int{2}, mib/2, mib/2)
			sized(name+"_over", typ, []int{1, 1}, []int{2}, mib/2, mib/2+1)
			sized(name+"_alone", typ, []int{1, 1, 1, 1}, []int{2, 1, 1}, mib/2, mib, 3*mib, mib/2)
			// The first two rows make a batch that leaves the part a byte short of its size, takes it there, or a byte beyond.
			for _, end := range []struct {
				name   string
				beyond int
				parts  []int
			}{{"_part_under", -1, []int{3}}, {"_part_full", 0, []int{2, 1}}, {"_part_over", 1, []int{2, 1}}} {
				table := name + end.name
				around := 1 + protowire.SizeVarint(mib) + proto.Size(s4qlpb.UpsertRows_builder{Table: &table, Columns: []uint32{0, 1}}.Build())
				sized(table, typ, []int{2, 1}, end.parts, mib/2, mib/2-around+end.beyond, mib/2)
			}
		}

		for _, partSize := range []int{1, mib, format.SnapshotPartSize} {
			bubble(t, func(t *testing.T, w *world) {
				o := core.Options{}
				o.SnapshotPartSize(partSize)
				d := w.serve(t, "a", o)
				transact(t, d, steps...)
				_, _, err := d.Snapshot(t.Context())
				is.NotError(t, err)
				want := read(t, d)
				objects := storedSnapshots(w.store)
				head := &s4qlpb.Snapshot{}
				is.NotError(t, proto.Unmarshal(objects[w.manifest(t).Snapshot], head))
				checked := 0
				for _, st := range head.GetTables() {
					table := st.GetTable().GetTable()
					inBatches, ok := batches[table]
					if !ok {
						continue
					}
					checked++
					var gotBatches, gotParts []int
					for _, ref := range st.GetParts() {
						part := &s4qlpb.SnapshotPart{}
						is.NotError(t, proto.Unmarshal(objects[format.Name(ref.GetName())], part))
						gotParts = append(gotParts, int(ref.GetRows()))
						for _, batch := range part.GetBatches() {
							gotBatches = append(gotBatches, len(batch.GetRows()))
						}
					}
					inParts := parts[table]
					switch partSize {
					case 1:
						inBatches = slices.Repeat([]int{1}, int(st.GetRows()))
						inParts = inBatches
					case format.SnapshotPartSize:
						inParts = []int{int(st.GetRows())}
					}
					is.EqualSlice(t, inBatches, gotBatches, table)
					is.EqualSlice(t, inParts, gotParts, table)
				}
				is.Equal(t, len(batches), checked)
				is.NotError(t, d.Close(t.Context()))

				// state of an instance with an empty cache: where it started, every value, and the name of a snapshot of it,
				// which also covers the order of the rows, the tables, and the indexes.
				state := func(cache string, s store.Store) (source, rows string, name format.Name) {
					events := &recorder{}
					d := w.openOn(t, cache, s, core.Options{Logger: events.logger()})
					is.NotError(t, waitLong(t, d))
					name, err := snapshotOf(t, d, coretest.SnapshotObjects{}, 1000)
					is.NotError(t, err)
					rows = read(t, d)
					is.NotError(t, d.Close(t.Context()))
					caught := events.named(core.EventCatchUp)
					is.Equal(t, 1, len(caught))
					return at(caught[0], "catch_up.source"), rows, name
				}
				source, logRows, logName := state("log", coretest.LogAlone(w.client(), "db"))
				is.Equal(t, "log", source)
				source, snapRows, snapName := state("snapshot", w.client())
				is.Equal(t, "snapshot", source)
				is.True(t, want == logRows, "the log gives other rows than were written")
				is.True(t, want == snapRows, "the snapshot gives other rows than were written")
				is.Equal(t, logName, snapName)
			})
		}
	})

	t.Run("should give back the disk that the write-ahead log took for the load at the next commit", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			d := w.serve(t, "writer", core.Options{})
			transact(t, d, func(t *testing.T, tx *core.Tx) {
				is.NotError(t, tx.CreateTable(t.Context(), typedTable("big", s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_TEXT)))
			})
			for i := range 5 {
				transact(t, d, upsert("big", i, strings.Repeat("s4ql", 4<<20)))
			}
			_, _, err := d.Snapshot(t.Context())
			is.NotError(t, err)
			is.NotError(t, d.Close(t.Context()))

			d = w.serve(t, "a", core.Options{})
			loaded := sizeOf(filepath.Join(w.dir, "a.db-wal"))
			is.True(t, loaded > 80<<20, fmt.Sprint(loaded))
			transact(t, d, upsert("big", 5, "v"))
			want := read(t, d)
			left := sizeOf(filepath.Join(w.dir, "a.db-wal"))
			is.True(t, left <= 64<<20, fmt.Sprint(left))
			is.NotError(t, d.Close(t.Context()))

			// A failure to do so stops the instance, as any other on the cache, and the commit stands: here
			// that of the log after the snapshot.
			vfs, o := checkpointFaults(t, 1)
			vfs.Fail(faultvfs.Fault{Ops: faultvfs.Truncate, Files: faultvfs.WAL, Times: 1})
			d = w.openOn(t, "b", w.client(), o)
			is.Error(t, core.ErrLocal, waitLong(t, d))
			is.Equal(t, 1, vfs.Failures())
			_ = d.Close(t.Context())
			is.True(t, want == read(t, w.serve(t, "b", o)), "the state is another")
		})
	})

	t.Run("should not look at the snapshot with a cache that has a commit", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			d := w.serve(t, "a", core.Options{})
			transact(t, d, create("t1", 1, "k"))
			is.NotError(t, d.Close(t.Context()))
			d = w.serve(t, "b", core.Options{})
			transact(t, d, upsert("t1", 1))
			_, _, err := d.Snapshot(t.Context())
			is.NotError(t, err)
			want := read(t, d)
			is.NotError(t, d.Close(t.Context()))

			events := &recorder{}
			s := newScriptStore(w.client())
			d = w.openOn(t, "a", s, core.Options{Logger: events.logger()})
			is.NotError(t, waitLong(t, d))
			is.Equal(t, want, read(t, d))
			is.Equal(t, 0, s.count("get", "/snapshots/"))
			caught := events.named(core.EventCatchUp)[0]
			is.Equal(t, "log", at(caught, "catch_up.source"))
			is.True(t, caught["snapshot.name"] == nil, "the event names a snapshot")
		})
	})

	t.Run("should load a part from its start again when its download broke off after some of its rows", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			d := w.serve(t, "seed", core.Options{})
			transact(t, d, createWith(typedTable("t1", s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_TEXT)))
			// The part has far more than a batch before the half after which its download breaks off.
			for i := range 8 {
				transact(t, d, upsert("t1", i, strings.Repeat(fmt.Sprint(i), 700_000)))
			}
			_, _, err := d.Snapshot(t.Context())
			is.NotError(t, err)
			want := read(t, d)
			is.NotError(t, d.Close(t.Context()))

			events := &recorder{}
			s := newScriptStore(w.client())
			s.rules = append(s.rules, &rule{op: "get", key: "/snapshots/", what: breakOff, times: 2, skip: 1})
			d = w.openOn(t, "a", s, core.Options{Logger: events.logger()})
			is.NotError(t, waitLong(t, d))
			is.True(t, want == read(t, d), "the state is another")
			is.Equal(t, 0, len(events.named(core.EventUnusable)))
			is.Equal(t, "4", at(events.named(core.EventCatchUp)[0], "snapshot.downloads"))
		})
	})

	t.Run("should apply the whole log when an object of the snapshot is missing or damaged, say which, and write a new snapshot", func(t *testing.T) {
		for _, fault := range []struct {
			what   what
			times  int
			reason string
		}{{missing, 1, "missing"}, {corrupt, 2, "damaged"}, {unlike, 2, "damaged"}} {
			// The head, and each part.
			for n := range 4 {
				bubble(t, func(t *testing.T, w *world) {
					want := w.seedSnapshot(t, 2)
					named := w.manifest(t).Snapshot
					events := &recorder{}
					s := newScriptStore(w.client())
					s.rules = append(s.rules, &rule{op: "get", key: "/snapshots/", what: fault.what, times: fault.times, skip: n})
					d := w.openOn(t, "a", s, core.Options{Logger: events.logger(), SnapshotCommits: 1})
					is.NotError(t, waitLong(t, d))
					is.Equal(t, want, read(t, d))
					is.Equal(t, 4, s.count("get", "/commits/"))

					var objects []string
					for _, seen := range s.requests() {
						if _, name, ok := strings.Cut(seen, "/snapshots/"); ok && strings.HasPrefix(seen, "get ") {
							objects = append(objects, name[3:])
						}
					}
					unusable := events.named(core.EventUnusable)
					is.Equal(t, 1, len(unusable))
					is.Equal(t, slog.LevelError, levelOf(unusable[0]))
					is.Equal(t, fault.reason, at(unusable[0], "reason"))
					is.Equal(t, named.String(), at(unusable[0], "snapshot.name"))
					is.Equal(t, objects[n], at(unusable[0], "snapshot.object"))
					if n > 0 {
						is.True(t, strings.HasPrefix(at(unusable[0], "error"), fmt.Sprintf("load the snapshot %v: the table ", named)), at(unusable[0], "error"))
					}
					caught := events.named(core.EventCatchUp)[0]
					is.Equal(t, "log", at(caught, "catch_up.source"))
					is.Equal(t, "4", at(caught, "catch_up.commits"))
					is.Equal(t, fault.reason, at(caught, "snapshot.unusable"))
					is.Equal(t, fmt.Sprint(n+fault.times), at(caught, "snapshot.downloads"))

					// The instance has every object again, and the next one starts from the new snapshot.
					synctest.Wait()
					is.NotError(t, d.WaitSnapshot(t.Context()))
					decoded, state := w.named(t)
					is.Equal(t, uint64(4), decoded.Commits)
					is.Equal(t, want, state)
					is.NotError(t, d.Close(t.Context()))
				})
			}
		}
	})

	t.Run("should put an object back that is missing when the new snapshot is of the same commit", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			want := w.seedSnapshot(t, 0)
			// The store has every object but the last part.
			lacking := simstore.New(w.host, simstore.Options{})
			copies := lacking.Client("copy", nil)
			head := &s4qlpb.Snapshot{}
			is.NotError(t, proto.Unmarshal(storedSnapshots(w.store)[w.manifest(t).Snapshot], head))
			lost := format.Name(head.GetTables()[1].GetParts()[0].GetName()).String()
			for _, key := range w.store.Keys() {
				if data, _, _ := w.store.Object(key); !strings.HasSuffix(key, lost) {
					_, err := copies.Create(t.Context(), key, bytes.NewReader(data), nil)
					is.NotError(t, err)
				}
			}
			w.store = lacking
			events := &recorder{}
			o := core.Options{Logger: events.logger(), SnapshotCommits: 1}
			o.SnapshotPartSize(1)
			d := w.serve(t, "a", o)
			is.Equal(t, want, read(t, d))
			is.Equal(t, 1, len(events.named(core.EventUnusable)))
			synctest.Wait()
			is.NotError(t, d.WaitSnapshot(t.Context()))
			_, state := w.named(t)
			is.Equal(t, want, state)
			is.NotError(t, d.Close(t.Context()))
			is.Equal(t, want, read(t, w.serve(t, "b", o)))
			is.Equal(t, 1, len(events.named(core.EventUnusable)))
		})
	})

	t.Run("should apply the whole log when the snapshot needs a newer version, which is a warning, or is malformed", func(t *testing.T) {
		for _, test := range []struct {
			reason string
			level  slog.Level
			change func(head *s4qlpb.Snapshot)
		}{
			{"newer_version", slog.LevelWarn, func(head *s4qlpb.Snapshot) { head.GetHeader().SetVersion(format.SnapshotVersion + 1) }},
			{"broken", slog.LevelError, func(head *s4qlpb.Snapshot) { head.GetHeader().ClearCommits() }},
		} {
			bubble(t, func(t *testing.T, w *world) {
				want := w.seedSnapshot(t, 1)
				m := w.manifest(t)
				head := &s4qlpb.Snapshot{}
				is.NotError(t, proto.Unmarshal(storedSnapshots(w.store)[m.Snapshot], head))
				test.change(head)
				data, err := proto.MarshalOptions{Deterministic: true}.Marshal(head)
				is.NotError(t, err)
				m.Snapshot = sha256.Sum256(data)
				l := newHandLog(t, w)
				_, err = l.s.Create(t.Context(), core.SnapshotKey("db", m.Snapshot), bytes.NewReader(data), nil)
				is.NotError(t, err)
				data, err = m.Marshal()
				is.NotError(t, err)
				l.publishBytes(data)

				events := &recorder{}
				d := w.open(t, "a", core.Options{Logger: events.logger()})
				is.NotError(t, waitLong(t, d))
				is.Equal(t, want, read(t, d))
				unusable := events.named(core.EventUnusable)
				is.Equal(t, 1, len(unusable))
				is.Equal(t, test.level, levelOf(unusable[0]))
				is.Equal(t, test.reason, at(unusable[0], "reason"))
				is.Equal(t, m.Snapshot.String(), at(unusable[0], "snapshot.object"))
			})
		}
	})

	t.Run("should stop when the log does not hold the commit of the snapshot", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			w.seedSnapshot(t, 0)
			m := w.manifest(t)
			l := newHandLog(t, w)
			l.base()
			m.Head = l.head
			data, err := m.Marshal()
			is.NotError(t, err)
			l.publishBytes(data)
			d := w.open(t, "a", core.Options{})
			is.Error(t, core.ErrLogBroken, waitLong(t, d))
			is.Error(t, core.ErrLogBroken, d.Err())
		})
	})

	t.Run("should renew the lease while the parts come slowly", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			want := w.seedSnapshot(t, 1)
			events := &recorder{}
			s := newScriptStore(w.client())
			s.on("get", "/snapshots/", hold, 4, 2*time.Minute)
			d := w.openOn(t, "a", s, core.Options{Logger: events.logger(), ObjectTimeout: 5 * time.Minute})
			start := time.Now()
			is.NotError(t, waitLong(t, d))
			is.True(t, time.Since(start) >= 8*time.Minute, "the parts came at once")
			is.Equal(t, want, read(t, d))
			is.Equal(t, 0, len(events.with(core.EventLease, core.AttrTransition, "lost")))
			is.True(t, len(events.with(core.EventLease, core.AttrTransition, "renewed")) > 8, "the lease was not renewed on the way")
			caught := events.named(core.EventCatchUp)[0]
			is.Equal[any](t, 8*time.Minute, caught["duration.snapshot"])
			is.Equal(t, 0, len(events.named(core.EventUnusable)))
		})
	})

	t.Run("should leave the cache empty when the lease is lost meanwhile, and start again when it is back", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			w.seedSnapshot(t, 1)
			events := &recorder{}
			s := newScriptStore(w.client())
			s.rules = append(s.rules, &rule{op: "get", key: "/snapshots/", what: hold, times: 1, skip: 2, delay: 10 * time.Minute})
			a := w.openOn(t, "a", s, core.Options{Logger: events.logger(), ObjectTimeout: time.Hour})
			synctest.Wait()
			s.on("swap", "", drop, -1)
			s.on("get", "manifest", drop, -1)
			b := w.serve(t, "b", core.Options{})
			transact(t, b, upsert("t2", 7, 7))
			want := read(t, b)
			// The next renewal finds the lease lost, while the part is still on its way.
			s.clear()
			elapse(15 * time.Minute)
			failed := events.with(core.EventCatchUp, core.AttrOutcome, "failed")
			is.Equal(t, 1, len(failed))
			is.Equal(t, 0, len(events.named(core.EventUnusable)))
			is.NotError(t, w.emptied("a"))
			is.NotError(t, b.Close(t.Context()))
			is.NotError(t, waitLong(t, a))
			is.Equal(t, want, read(t, a))
			// What the first load left behind is no fault of the snapshot.
			is.Equal(t, 0, len(events.named(core.EventUnusable)))
		})
	})

	t.Run("should not start the load when the lease is lost while the head is on its way", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			want := w.seedSnapshot(t, 0)
			events := &recorder{}
			s := newScriptStore(w.client())
			s.rules = append(s.rules, &rule{op: "get", key: "/snapshots/", what: hold, times: 1, delay: 10 * time.Minute})
			a := w.openOn(t, "a", s, core.Options{Logger: events.logger(), ObjectTimeout: time.Hour})
			synctest.Wait()
			s.on("swap", "", drop, -1)
			s.on("get", "manifest", drop, -1)
			b := w.serve(t, "b", core.Options{})
			s.clear()
			elapse(15 * time.Minute)
			is.Equal(t, 1, len(events.with(core.EventCatchUp, core.AttrOutcome, "failed")))
			is.Equal(t, 1, s.count("get", "/snapshots/"))
			is.NotError(t, b.Close(t.Context()))
			is.NotError(t, waitLong(t, a))
			is.Equal(t, want, read(t, a))
		})
	})

	t.Run("should end the load at the next batch or index once the lease is lost, whichever that is", func(t *testing.T) {
		// A batch of each of the three parts, the index, and the commit.
		const steps = 5
		for lost := 1; lost <= steps+1; lost++ {
			bubble(t, func(t *testing.T, w *world) {
				want := w.seedSnapshot(t, 1)
				s := newScriptStore(w.client())
				h := &yieldHook{Host: w.host, site: "core: a load of a snapshot between two batches"}
				var seen atomic.Int64
				var other atomic.Pointer[core.DB]
				h.f.Store(new(func() {
					if seen.Add(1) != int64(lost) {
						return
					}
					s.on("swap", "", drop, -1)
					s.on("get", "manifest", drop, -1)
					other.Store(w.serve(t, "b", core.Options{}))
					s.clear()
					// The next renewal finds the lease lost.
					time.Sleep(5 * time.Minute)
				}))
				events := &recorder{}
				d := w.openWith(t, "a", h, s, core.Options{Logger: events.logger()})
				elapse(15 * time.Minute)
				is.Equal(t, int64(min(lost, steps)), seen.Load())
				if lost <= steps {
					is.Equal(t, 1, len(events.with(core.EventCatchUp, core.AttrOutcome, "failed")))
					is.NotError(t, w.emptied("a"))
					is.NotError(t, other.Load().Close(t.Context()))
				}
				is.NotError(t, waitLong(t, d))
				is.Equal(t, want, read(t, d))
				is.Equal(t, 0, len(events.named(core.EventUnusable)))
			})
		}
	})

	t.Run("should stop when the rollback of a load leaves its transaction open, and not take the log for it", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			want := w.seedSnapshot(t, 1)
			events := &recorder{}
			s := newScriptStore(w.client())
			// The second part is not there.
			s.rules = append(s.rules, &rule{op: "get", key: "/snapshots/", what: missing, times: 1, skip: 2})
			h := &yieldHook{Host: w.host, site: "core: a load of a snapshot between two batches"}
			opened := make(chan *core.DB, 1)
			h.f.Store(new(func() { (<-opened).FailWriterRollback() }))
			d := w.openWith(t, "a", h, s, core.Options{Logger: events.logger()})
			opened <- d
			err := waitLong(t, d)
			is.Error(t, core.ErrLocal, err)
			is.Error(t, core.ErrRollbackOpen, err)
			is.True(t, !errors.Is(err, store.ErrNotFound) && strings.Contains(err.Error(), store.ErrNotFound.Error()), err.Error())
			is.Equal(t, 0, len(events.named(core.EventUnusable)))
			_ = d.Close(t.Context())
			is.Equal(t, want, read(t, w.serve(t, "a", core.Options{})))
		})
	})

	t.Run("should stop, and not blame the snapshot, when another process adds a table that s4ql does not make to the cache before the load", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			w.seedSnapshot(t, 0)
			named, added := w.manifest(t).Snapshot, 0
			events := &recorder{}
			d := w.openOn(t, "a", getStore{w.client(), func(key string) {
				if key != core.SnapshotKey("db", named) {
					return
				}
				added++
				c, err := sqlite.Open(filepath.Join(w.dir, "a.db"))
				is.NotError(t, err)
				is.NotError(t, c.Exec("create table t1 (k any primary key) strict, without rowid"))
				is.NotError(t, c.Close())
			}}, core.Options{Logger: events.logger()})
			err := waitLong(t, d)
			is.Equal(t, 1, added)
			is.Error(t, core.ErrStopped, err)
			is.Error(t, core.ErrCacheVersion, err)
			is.True(t, !errors.Is(err, core.ErrSnapshotBroken), err.Error())
			// The stop wakes the wait before the catch-up has ended, which a close waits for.
			_ = d.Close(t.Context())
			is.Equal(t, 0, len(events.named(core.EventUnusable)))
		})
	})

	t.Run("should end as the log alone does when the cache takes no value as long as one of the snapshot", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			d := w.serve(t, "seed", core.Options{})
			transact(t, d, createWith(typedTable("t1", s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_TEXT)), upsert("t1", 1, strings.Repeat("s4ql", 1000)))
			_, _, err := d.Snapshot(t.Context())
			is.NotError(t, err)
			is.NotError(t, d.Close(t.Context()))

			events := &recorder{}
			o := core.Options{Logger: events.logger(), LengthLimit: 1000}
			logged := waitLong(t, w.openOn(t, "b", coretest.LogAlone(w.client(), "db"), o))
			d = w.open(t, "a", o)
			err = waitLong(t, d)
			is.Equal(t, logged.Error(), err.Error())
			unusable := events.named(core.EventUnusable)
			is.Equal(t, 1, len(unusable))
			is.Equal(t, "broken", at(unusable[0], "reason"))
			is.NotError(t, w.emptied("a"))
		})
	})

	t.Run("should not blame the snapshot when the instance stops meanwhile for a manifest of a newer version", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			w.seedSnapshot(t, 1)
			events := &recorder{}
			// Each object of the snapshot takes minutes, and its content comes also after the instance has stopped.
			s := newScriptStore(w.client())
			d := w.openOn(t, "a", slowStore{Store: s, perSecond: 1, key: "/snapshots/"}, core.Options{Logger: events.logger(), ObjectTimeout: time.Hour})
			for s.count("get", "/snapshots/") < 2 {
				elapse(10 * time.Second)
			}
			newHandLog(t, w).publishBytes([]byte(`{"version": 99}`))
			elapse(15 * time.Minute)
			is.Error(t, format.ErrNewerVersion, d.Err())
			is.Equal(t, 0, len(events.named(core.EventUnusable)))
			failed := events.with(core.EventCatchUp, core.AttrOutcome, "failed")
			is.Equal(t, 1, len(failed))
			// Nothing of the snapshot is in the cache.
			for _, attr := range []string{"snapshot.unusable", "snapshot.rows", "snapshot.parts", "snapshot.bytes"} {
				_, ok := failed[0][attr]
				is.True(t, !ok, attr)
			}
		})
	})

	t.Run("should go on from a cache that another instance has loaded meanwhile", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			want := w.seedSnapshot(t, 1)
			events := &recorder{}
			loaded := false
			s := getStore{Store: w.client(), before: func(key string) {
				if loaded || !strings.Contains(key, "/snapshots/") {
					return
				}
				loaded = true
				o := core.Options{}
				o.SyncOffByDefault()
				is.NotError(t, coretest.LoadSnapshot(t.Context(), filepath.Join(w.dir, "a.db"), o, w.manifest(t).Snapshot, storedSnapshots(w.store).Get))
			}}
			d := w.openOn(t, "a", s, core.Options{Logger: events.logger()})
			is.NotError(t, waitLong(t, d))
			is.Equal(t, want, read(t, d))
			caught := events.named(core.EventCatchUp)
			is.Equal(t, 2, len(caught))
			is.Equal(t, "failed", at(caught[0], core.AttrOutcome))
			is.Equal(t, slog.LevelInfo, levelOf(caught[0]))
			is.Equal(t, "log", at(caught[1], "catch_up.source"))
			is.Equal(t, 0, len(events.named(core.EventUnusable)))
		})
	})

	t.Run("should wait for a cache that is busy", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			want := w.seedSnapshot(t, 1)
			events := &recorder{}
			var unlock func()
			s := getStore{Store: w.client(), before: func(key string) {
				if unlock == nil && strings.Contains(key, "/commits/") {
					other, err := sqlite.OpenVFS(filepath.Join(w.dir, "a.db"), "")
					is.NotError(t, err)
					is.NotError(t, other.Exec("begin immediate"))
					unlock = func() { is.NotError(t, other.Close()) }
				}
			}}
			d := w.openOn(t, "a", s, core.Options{Logger: events.logger(), BusyTimeout: time.Millisecond})
			synctest.Wait()
			is.True(t, len(events.named(core.EventBusy)) > 0, "the cache was not busy")
			unlock()
			is.NotError(t, waitLong(t, d))
			is.Equal(t, want, read(t, d))
			is.Equal(t, 1, len(events.named(core.EventCatchUp)))
		})
	})
}

func TestDB_catchUp_snapshot_faults(t *testing.T) {
	// The requests of an open from a snapshot that meets no fault: the manifest, the lease, the head, two commit
	// objects, and three parts.
	var requests int
	var want string
	bubble(t, func(t *testing.T, w *world) {
		want = w.seedSnapshot(t, 2)
		s := newScriptStore(w.client())
		d := w.openOn(t, "a", s, core.Options{})
		is.NotError(t, waitLong(t, d))
		requests = s.total()
		var seen []string
		for _, r := range s.seen {
			op, key, _ := strings.Cut(r, " ")
			seen = append(seen, op+" "+strings.SplitN(key, "/", 3)[1])
		}
		is.Equal(t, "get manifest.json, swap manifest.json, get snapshots, get commits, get commits, get snapshots, get snapshots, get snapshots", strings.Join(seen, ", "))
	})

	for _, fault := range []struct {
		name  string
		what  what
		times int
	}{
		{"refused once as changed", conflict, 1},
		{"lost once on its way", drop, 1},
		{"lost three times on its way", drop, 3},
		{"applied with its answer lost", lose, 1},
		{"without an answer until its timeout", hang, 1},
		{"broken off", breakOff, 1},
		{"broken off three times", breakOff, 3},
		{"stalled in the middle", stall, 1},
		{"damaged once", corrupt, 1},
	} {
		t.Run("should serve the state from the snapshot when a request is "+fault.name, func(t *testing.T) {
			// The first request is that of the manifest, whose damage stops the instance.
			for n := 1; n < requests; n++ {
				bubble(t, func(t *testing.T, w *world) {
					w.seedSnapshot(t, 2)
					events := &recorder{}
					s := newScriptStore(w.client())
					s.after(n, fault.what, fault.times)
					d := w.openOn(t, "a", s, core.Options{Logger: events.logger()})
					is.NotError(t, waitLong(t, d))
					is.Equal(t, want, read(t, d))
					is.Equal(t, 0, len(events.named(core.EventUnusable)))
					caught := events.with(core.EventCatchUp, core.AttrOutcome, "caught_up")
					is.Equal(t, 1, len(caught))
					is.Equal(t, "snapshot", at(caught[0], "catch_up.source"))
					is.Equal(t, "2", at(caught[0], "catch_up.commits"))
				})
			}
		})
	}

	t.Run("should serve the state when the instance is closed at a request, and opened again on its cache", func(t *testing.T) {
		for n := range requests {
			bubble(t, func(t *testing.T, w *world) {
				w.seedSnapshot(t, 2)
				s := newScriptStore(w.client())
				s.after(n, hang, 1)
				d := w.openOn(t, "a", s, core.Options{})
				synctest.Wait()
				start := time.Now()
				is.NotError(t, d.Close(t.Context()))
				is.True(t, time.Since(start) < time.Second, "the close waited for the store")
				is.NotError(t, w.emptied("a"))
				is.Equal(t, want, read(t, w.serve(t, "a", core.Options{})))
			})
		}
	})

	t.Run("should stop with the error of SQLite when the cache fails within a part, and not with that of its download, which breaks off after it", func(t *testing.T) {
		for _, code := range []int{0, 13} {
			bubble(t, func(t *testing.T, w *world) {
				d := w.serve(t, "seed", core.Options{})
				transact(t, d, createWith(typedTable("t1", s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_TEXT)))
				// SQLite writes to the file before the end of the transaction once this is more than its cache in memory.
				for i := range 12 {
					transact(t, d, upsert("t1", i, strings.Repeat(fmt.Sprint(i%10), 700_000)))
				}
				_, _, err := d.Snapshot(t.Context())
				is.NotError(t, err)
				want := read(t, d)
				is.NotError(t, d.Close(t.Context()))

				vfs, o := checkpointFaults(t, 1)
				events := &recorder{}
				o.Logger = events.logger()
				s := newScriptStore(w.client())
				s.rules = append(s.rules, &rule{op: "get", key: "/snapshots/", what: breakOff, times: 1, skip: 1})
				d = w.openOn(t, "a", getStore{Store: s, before: func(key string) {
					if strings.Contains(key, "/snapshots/") && s.count("get", "/snapshots/") == 1 {
						vfs.Fail(faultvfs.Fault{Ops: faultvfs.Write, Files: faultvfs.AnyFile, Times: 1, Code: code})
					}
				}}, o)
				err = waitLong(t, d)
				is.Equal(t, 1, vfs.Failures())
				is.Error(t, core.ErrLocal, err)
				failed, ok := errors.AsType[*sqlite.Error](err)
				is.True(t, ok && failed.Code.Primary() == sqlite.ResultCode(cmp.Or(code, 10)), err.Error())
				is.Equal(t, 2, s.count("get", "/snapshots/"))
				is.Equal(t, 0, len(events.named(core.EventUnusable)))
				_ = d.Close(t.Context())
				is.NotError(t, w.emptied("a"))
				is.True(t, want == read(t, w.serve(t, "a", o)), "the state is another")
			})
		}
	})

	t.Run("should stop when the cache cannot be taken back to the start of a part whose download is damaged", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			o := core.Options{}
			o.SnapshotPartSize(1 << 20)
			d := w.serve(t, "seed", o)
			// The rows of the second part go to pages of the index all over those of the first.
			transact(t, d, createWith(withUnique(typedTable("t1", s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_TEXT), 1, []uint32{1})), func(t *testing.T, tx *core.Tx) {
				for i := range 8000 {
					is.NotError(t, tx.Upsert(t.Context(), "t1", row(i, fmt.Sprintf("%x%0200d", sha256.Sum256([]byte(fmt.Sprint(i))), i))))
				}
			})
			_, _, err := d.Snapshot(t.Context())
			is.NotError(t, err)
			want := read(t, d)
			is.NotError(t, d.Close(t.Context()))

			vfs, o := checkpointFaults(t, 1)
			events := &recorder{}
			o.Logger = events.logger()
			s := newScriptStore(w.client())
			s.rules = append(s.rules, &rule{op: "get", key: "/snapshots/", what: unlike, times: 1, skip: 2})
			d = w.openOn(t, "a", getStore{Store: s, before: func(key string) {
				if strings.Contains(key, "/snapshots/") && s.count("get", "/snapshots/") == 2 {
					// SQLite reads its journal of the savepoint only to roll it back.
					vfs.Fail(faultvfs.Fault{Ops: faultvfs.Read, Files: faultvfs.Temp, Times: 1})
				}
			}}, o)
			err = waitLong(t, d)
			is.Equal(t, 1, vfs.Failures())
			is.Error(t, core.ErrLocal, err)
			is.True(t, strings.Contains(err.Error(), ": the transaction of the cache has ended: sqlite: disk I/O error (code 266), after: scripted"), err.Error())
			is.Equal(t, 0, len(events.named(core.EventUnusable)))
			_ = d.Close(t.Context())
			is.NotError(t, w.emptied("a"))
			is.True(t, want == read(t, w.serve(t, "a", o)), "the state is another")
		})
	})

	for _, fault := range []struct {
		name string
		faultvfs.Fault
	}{
		{"write", faultvfs.Fault{Ops: faultvfs.Write, Files: faultvfs.AnyFile, Times: 1}},
		{"write to a full disk", faultvfs.Fault{Ops: faultvfs.Write, Files: faultvfs.AnyFile, Times: 1, Code: 13}},
		{"sync", faultvfs.Fault{Ops: faultvfs.Sync, Files: faultvfs.AnyFile, Times: 1}},
		{"read", faultvfs.Fault{Ops: faultvfs.Read, Files: faultvfs.AnyFile, Times: 1}},
	} {
		t.Run("should stop when a "+fault.name+" of the cache fails during the load, and serve the state after a reopen", func(t *testing.T) {
			failures, loads := 0, 0
			for n := 0; ; n++ {
				var failed bool
				bubble(t, func(t *testing.T, w *world) {
					w.seedSnapshot(t, 2)
					vfs, o := checkpointFaults(t, 1)
					o.CheckpointAfter(1)
					armed := false
					s := getStore{Store: w.client(), before: func(key string) {
						if !armed && strings.Contains(key, "/snapshots/") {
							armed = true
							// The instance has to read the pages of the cache again after another connection has written to it,
							// which here leaves it as it was.
							other, err := sqlite.OpenVFS(filepath.Join(w.dir, "a.db"), "")
							is.NotError(t, err)
							is.NotError(t, other.Exec("update s4ql_cache set commits = 1"))
							is.NotError(t, other.Exec("update s4ql_cache set commits = 0"))
							is.NotError(t, other.Close())
							f := fault.Fault
							f.After = n
							vfs.Fail(f)
						}
					}}
					d := w.openOn(t, "a", s, o)
					err := waitLong(t, d)
					failed = vfs.Failures() > 0
					vfs.Fail(faultvfs.Fault{})
					if failed {
						failures++
						is.Error(t, core.ErrLocal, err)
						if strings.Contains(err.Error(), ": load a snapshot: ") {
							loads++
						}
					} else {
						is.NotError(t, err)
						is.Equal(t, want, read(t, d))
					}
					_ = d.Close(t.Context())
					is.Equal(t, want, read(t, w.serve(t, "a", o)))
				})
				if !failed {
					break
				}
			}
			is.True(t, loads > 0 && failures > loads, fmt.Sprintf("%v of the %v operations that failed were of the load", loads, failures))
			t.Logf("%v operations of the load and %v after it failed, each in a run of its own", loads, failures-loads)
		})
	}
}

// slowStore answers a get after the time that a round trip takes, and gives its content at no more than perSecond
// bytes a second, or as fast as it comes for 0.
type slowStore struct {
	store.Store
	roundTrip time.Duration
	perSecond int
	// key is what the key of a slow object contains.
	key string
}

func (s slowStore) Get(ctx context.Context, key string) (io.ReadCloser, store.Version, error) {
	time.Sleep(s.roundTrip)
	body, version, err := s.Store.Get(ctx, key)
	if err != nil || s.perSecond == 0 || !strings.Contains(key, s.key) {
		return body, version, err
	}
	return &slowContent{ReadCloser: body, perSecond: s.perSecond, start: time.Now()}, version, nil
}

type slowContent struct {
	io.ReadCloser
	perSecond int
	start     time.Time
	read      int
}

func (b *slowContent) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.read += n
	time.Sleep(time.Until(b.start.Add(time.Duration(float64(b.read) / float64(b.perSecond) * float64(time.Second)))))
	return n, err
}

// dirStore is a store in a directory, for a benchmark whose objects are too large to hold in memory.
type dirStore struct {
	dir string
	mu  sync.Mutex
	// swaps counts the writes, and is the version of the last one.
	swaps int
}

func (s *dirStore) path(key string) string {
	return filepath.Join(s.dir, strings.ReplaceAll(key, "/", "_"))
}

func (s *dirStore) Get(_ context.Context, key string) (io.ReadCloser, store.Version, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.Open(s.path(key))
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", store.ErrNotFound
	}
	return f, store.Version(fmt.Sprint(s.swaps)), err
}

func (s *dirStore) Create(ctx context.Context, key string, content io.ReadSeeker, _ *store.Checksum) (store.Version, error) {
	if _, err := os.Stat(s.path(key)); err == nil {
		return "", store.ErrExists
	}
	return s.write(key, content)
}

func (s *dirStore) Swap(_ context.Context, key string, from store.Version, content io.ReadSeeker, _ *store.Checksum) (store.Version, error) {
	s.mu.Lock()
	changed := from != store.Version(fmt.Sprint(s.swaps))
	s.mu.Unlock()
	if changed {
		return "", store.ErrChanged
	}
	return s.write(key, content)
}

func (s *dirStore) write(key string, content io.Reader) (store.Version, error) {
	data, err := io.ReadAll(content)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.HasSuffix(key, "/manifest.json") {
		s.swaps++
	}
	return store.Version(fmt.Sprint(s.swaps)), os.WriteFile(s.path(key), data, 0o600)
}

// BenchmarkDB_catchUp_snapshot measures an open with an empty cache, with syncs on, from a store that takes 10 ms for
// each round trip: of a log of 2,000 commits of one row each, by the log alone and from a snapshot with
// none, 500, and 1,000 of the commits after it.
func BenchmarkDB_catchUp_snapshot(b *testing.B) {
	const commits = 2000
	for _, after := range []int{-1, 0, 500, 1000} {
		name := "log"
		if after >= 0 {
			name = fmt.Sprint("snapshot and ", after, " commits")
		}
		b.Run(name, func(b *testing.B) {
			h := sim.NewFree(sim.Buggify{})
			st := simstore.New(h, simstore.Options{})
			dir := b.TempDir()
			o := core.Options{SnapshotCommits: -1}
			o.SyncOff()
			d, err := core.Open(b.Context(), h, st.Client("writer", nil), filepath.Join(dir, "writer.db"), "db", o)
			is.NotError(b, err)
			is.NotError(b, d.Wait(b.Context()))
			for i := range commits {
				tx, err := d.Begin(b.Context())
				is.NotError(b, err)
				if i == 0 {
					is.NotError(b, tx.CreateTable(b.Context(), tableOf("t1", 1, "k", "v")))
				}
				is.NotError(b, tx.Upsert(b.Context(), "t1", row(i, i)))
				is.NotError(b, tx.Commit(b.Context()))
				if i == commits-1-after {
					_, _, err := d.Snapshot(b.Context())
					is.NotError(b, err)
				}
			}
			is.NotError(b, d.Close(b.Context()))
			for n := 0; b.Loop(); n++ {
				d, err := core.Open(b.Context(), h, slowStore{Store: st.Client(fmt.Sprint("reader-", n), nil), roundTrip: 10 * time.Millisecond}, filepath.Join(dir, fmt.Sprint(n, ".db")), "db", core.Options{SnapshotCommits: -1})
				is.NotError(b, err)
				is.NotError(b, d.Wait(b.Context()))
				b.StopTimer()
				is.NotError(b, d.Close(b.Context()))
				b.StartTimer()
			}
		})
	}
}

// BenchmarkDB_catchUp_large measures an open with an empty cache, with syncs on, of a database of a gigabyte, whose
// table of rows of about 200 bytes has an index, or of a hundredth of it with -short: by its log of commits of
// 5,000 rows, and from a snapshot in parts of 8 and of 64 MiB, at the speed of the disk and at 100 MB a second.
// It reports the size of the cache in the end, and the most that its file, the write-ahead log, and the two
// together took on the way. The files without a name are not in it: the spool of the log, and those that SQLite
// sorts an index in.
func BenchmarkDB_catchUp_large(b *testing.B) {
	batches := 1000
	if testing.Short() {
		batches = 10
	}
	const perBatch = 5000
	dir := b.TempDir()
	h := sim.NewFree(sim.Buggify{})
	st := &dirStore{dir: filepath.Join(dir, "store")}
	is.NotError(b, os.Mkdir(st.dir, 0o700))
	o := core.Options{SnapshotCommits: -1}
	o.SyncOff()
	writer := func(partSize int) *core.DB {
		o := o
		o.SnapshotPartSize(partSize)
		d, err := core.Open(b.Context(), h, st, filepath.Join(dir, "writer.db"), "db", o)
		is.NotError(b, err)
		is.NotError(b, d.Wait(b.Context()))
		return d
	}
	d := writer(format.SnapshotPartSize)
	filler := strings.Repeat("s4ql", 45)
	for i := range batches {
		tx, err := d.Begin(b.Context())
		is.NotError(b, err)
		if i == 0 {
			is.NotError(b, tx.CreateTable(b.Context(), typedTable("t1", s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_TEXT)))
			is.NotError(b, tx.CreateIndex(b.Context(), s4qlpb.CreateIndex_builder{Index: new("i1"), Table: new("t1"), Columns: []*s4qlpb.IndexColumn{s4qlpb.IndexColumn_builder{Column: new(uint32(1))}.Build()}}.Build()))
		}
		for j := range perBatch {
			k := i*perBatch + j
			is.NotError(b, tx.Upsert(b.Context(), "t1", row(k, k*7919%1_000_003, fmt.Sprint(k, filler))))
		}
		is.NotError(b, tx.Commit(b.Context()))
	}
	is.NotError(b, d.Close(b.Context()))

	for _, test := range []struct {
		name                string
		partSize, perSecond int
	}{
		{"log", 0, 0},
		{"log at 100 MB a second", 0, 100_000_000},
		{"snapshot in parts of 64 MiB", 64 << 20, 0},
		{"snapshot in parts of 64 MiB at 100 MB a second", 64 << 20, 100_000_000},
		{"snapshot in parts of 8 MiB", 8 << 20, 0},
		{"snapshot in parts of 8 MiB at 100 MB a second", 8 << 20, 100_000_000},
	} {
		b.Run(test.name, func(b *testing.B) {
			if test.partSize > 0 {
				// One more commit, since a commit has one snapshot in the manifest.
				d := writer(test.partSize)
				tx, err := d.Begin(b.Context())
				is.NotError(b, err)
				is.NotError(b, tx.Upsert(b.Context(), "t1", row(int(h.Uint64()>>1), 0, "")))
				is.NotError(b, tx.Commit(b.Context()))
				_, _, err = d.Snapshot(b.Context())
				is.NotError(b, err)
				is.NotError(b, d.Close(b.Context()))
			}
			var file, wal, both, end int64
			for n := 0; b.Loop(); n++ {
				path := filepath.Join(dir, "reader.db")
				var s store.Store = slowStore{Store: st, roundTrip: 10 * time.Millisecond, perSecond: test.perSecond}
				if test.partSize == 0 {
					s = coretest.LogAlone(s, "db")
				}
				done, sampled := make(chan struct{}), make(chan struct{})
				go func() {
					defer close(sampled)
					for {
						f, w := sizeOf(path), sizeOf(path+"-wal")
						file, wal, both = max(file, f), max(wal, w), max(both, f+w)
						select {
						case <-done:
							end = f
							return
						case <-time.After(5 * time.Millisecond):
						}
					}
				}()
				d, err := core.Open(b.Context(), h, s, path, "db", core.Options{SnapshotCommits: -1})
				is.NotError(b, err)
				is.NotError(b, d.Wait(b.Context()))
				b.StopTimer()
				is.NotError(b, d.Close(b.Context()))
				close(done)
				<-sampled
				for _, suffix := range []string{"", "-wal", "-shm"} {
					_ = os.Remove(path + suffix)
				}
				b.StartTimer()
			}
			b.ReportMetric(float64(end)/(1<<20), "MiB-cache")
			b.ReportMetric(float64(file)/(1<<20), "MiB-most-file")
			b.ReportMetric(float64(wal)/(1<<20), "MiB-most-wal")
			b.ReportMetric(float64(both)/(1<<20), "MiB-most-both")
		})
	}
}

// sizeOf the file at path, or 0 if it is not there.
func sizeOf(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}
