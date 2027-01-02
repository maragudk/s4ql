package core_test

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/coretest"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
	"maragu.dev/s4ql/internal/sqlite/faultvfs"
	"maragu.dev/s4ql/internal/store"
)

// snapshotOf the state that the instance serves now, in parts of partSize bytes, into objects.
func snapshotOf(t *testing.T, d *core.DB, objects coretest.SnapshotObjects, partSize int) (format.Name, error) {
	t.Helper()
	r, err := startRead(t, d)
	if err != nil {
		return format.Name{}, err
	}
	name, err := objects.Write(t.Context(), r, partSize)
	return name, errors.Join(err, r.Close(t.Context()))
}

// loadInto the cache of the given name in the world, without syncs.
func (w *world) loadInto(t *testing.T, cache string, o core.Options, name format.Name, get func(context.Context, format.Name) (io.ReadCloser, error)) error {
	t.Helper()
	o.SyncOffByDefault()
	return coretest.LoadSnapshot(t.Context(), filepath.Join(w.dir, cache+".db"), o, name, get)
}

// decodedState is what the objects of the snapshot say, by the decoder of the tests, as a state of the model.
func decodedState(objects coretest.SnapshotObjects, name format.Name) (*coretest.DecodedSnapshot, *mstate, error) {
	s, err := objects.Decode(name)
	if err != nil {
		return nil, nil, err
	}
	state := newState()
	for _, st := range s.Tables {
		t := &mtable{create: st.Create, indexes: st.Indexes, rows: map[string][]*s4qlpb.Value{}}
		for _, row := range st.Rows {
			t.rows[text(t.key(row))] = row
		}
		state.tables[foldName(st.Create.GetTable())] = t
	}
	return s, state, nil
}

// emptied is nil if the cache of the given name is at the empty log and holds no table.
func (w *world) emptied(cache string) error {
	position, state, err := cacheDump(filepath.Join(w.dir, cache+".db"))
	if err == nil && (position != format.EmptyLog || len(state) > 0) {
		err = fmt.Errorf("the cache %v is at %v and holds\n%v", cache, position, show(state))
	}
	return err
}

// closing is a body that counts its closes.
type closing struct {
	io.ReadCloser
	closed *int
}

func (c closing) Close() error {
	*c.closed++
	return c.ReadCloser.Close()
}

func TestWriteSnapshot(t *testing.T) {
	t.Run("should detect a NULL in a snapshot key before the model sorts the rows", func(t *testing.T) {
		// In snapshotUnpinned seed 217 the head has the schema of commit 3
		// and the rows are from commit 19, after the table was recreated.
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, createWith(nullableTable(tableOf("t", 2, "a", "b", "v"), 2)), upsert("t", 1, -1, nil), upsert("t", 1, 0, 25))
		objects := coretest.SnapshotObjects{}
		name, err := snapshotOf(t, d, objects, format.SnapshotPartSize)
		is.NotError(t, err)
		_, _, err = decodedState(objects, name)
		is.NotError(t, err)

		head := &s4qlpb.Snapshot{}
		is.NotError(t, proto.Unmarshal(objects[name], head))
		older := tableOf("t", 0, "v", "k2", "k1")
		older.SetPrimaryKey([]uint32{2, 1})
		head.GetTables()[0].SetTable(older)
		var b bytes.Buffer
		name, err = format.WriteSnapshot(&b, head)
		is.NotError(t, err)
		objects[name] = b.Bytes()
		_, _, err = decodedState(objects, name)
		is.True(t, err != nil && strings.Contains(err.Error(), `NULL in primary key column "k1"`), fmt.Sprint(err))
	})

	t.Run("should write the schema and the rows of the commit that the transaction reads, and nothing of a later one", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t2", 1, "k"), create("t1", 2, "a", "b", "c"), createIndex("i2", "t1", 2), createIndex("i1", "t1", 1), upsert("t1", 1, 2, 3), upsert("t1", 1, 1, 9))
		transact(t, d, upsert("t2", 5))
		r, err := startRead(t, d)
		is.NotError(t, err)
		head := w.manifest(t).Head
		transact(t, d, upsert("t2", 6), create("t3", 1, "k"))

		objects := coretest.SnapshotObjects{}
		name, err := objects.Write(t.Context(), r, format.SnapshotPartSize)
		is.NotError(t, err)
		is.NotError(t, r.Close(t.Context()))
		is.Equal(t, 3, len(objects))
		s, state, err := decodedState(objects, name)
		is.NotError(t, err)
		is.Equal(t, "t1(a*0,b*1,c) +i2(2) +i1(1): 1,1,9 | 1,2,3\nt2(k*0): 5", state.text())
		is.Equal(t, head, s.Commit)
		is.Equal(t, uint64(2), s.Commits)
		var size int
		for _, key := range w.store.Keys() {
			if data, _, _ := w.store.Object(key); strings.Contains(key, "/commits/") {
				size += len(data)
			}
		}
		is.True(t, s.LogBytes < uint64(size) && s.LogBytes > 0, "the commit after the snapshot is counted")
	})

	t.Run("should refuse a log without a commit", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		_, err := snapshotOf(t, d, coretest.SnapshotObjects{}, 100)
		is.Error(t, core.ErrInvalid, err)
	})

	t.Run("should refuse a size that no part can have, and not stop the instance", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t", 1, "k"), upsert("t", 1))
		objects := coretest.SnapshotObjects{}
		name, err := snapshotOf(t, d, objects, 0)
		is.Error(t, core.ErrInvalid, err)
		is.Error(t, format.ErrMalformed, err)
		is.True(t, strings.Contains(err.Error(), `a part of the table "t": `), err.Error())
		is.Equal(t, format.Name{}, name)
		is.Equal(t, 0, len(objects))
		is.NotError(t, d.Err())
		transact(t, d, upsert("t", 2))
	})

	t.Run("should hand the head over last, and stop at an error of the sink", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t", 1, "k"), upsert("t", 1), upsert("t", 2))
		full := errors.New("no room")
		for n := range 4 {
			r, err := startRead(t, d)
			is.NotError(t, err)
			var names []format.Name
			name, err := coretest.WriteSnapshot(t.Context(), r, 1, func(name format.Name, _ int64, _ io.Reader) error {
				names = append(names, name)
				if len(names) > n {
					return full
				}
				return nil
			})
			is.NotError(t, r.Close(t.Context()))
			if n < 3 {
				is.Error(t, full, err)
				is.Equal(t, n+1, len(names))
				is.Equal(t, format.Name{}, name)
				continue
			}
			is.NotError(t, err)
			is.Equal(t, name, names[2])
		}
		is.NotError(t, d.Err())
	})

	t.Run("should fail with the error of a transaction that has ended, and of a context that has", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t", 1, "k"), upsert("t", 1))
		r, err := startRead(t, d)
		is.NotError(t, err)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err = coretest.SnapshotObjects{}.Write(ctx, r, 100)
		is.Error(t, context.Canceled, err)
		is.NotError(t, r.Close(t.Context()))
		_, err = coretest.SnapshotObjects{}.Write(t.Context(), r, 100)
		is.Error(t, core.ErrTxDone, err)
		is.NotError(t, d.Err())
	})

	t.Run("should fail with the error of the stop when the instance is closed before a table with a unique set", func(t *testing.T) {
		w := newWorld(t)
		h := &onceHook{Host: w.host}
		d := w.openWith(t, "a", h, w.client(), core.Options{})
		is.NotError(t, d.Wait(t.Context()))
		transact(t, d, createWith(withUnique(tableOf("t", 1, "k", "v"), 0, []uint32{1})), upsert("t", 1, 1))
		r, err := startRead(t, d)
		is.NotError(t, err)
		h.on("core: a snapshot before a table", func() { is.NotError(t, d.Close(t.Context())) })
		_, err = coretest.SnapshotObjects{}.Write(t.Context(), r, 100)
		is.Error(t, core.ErrStopped, err)
		is.Error(t, core.ErrClosed, err)
	})

	t.Run("should hand nothing over after the context has ended", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t", 1, "k"), upsert("t", 1), upsert("t", 2), upsert("t", 3))
		for at := range 3 {
			r, err := startRead(t, d)
			is.NotError(t, err)
			ctx, cancel := context.WithCancel(t.Context())
			puts := 0
			name, err := coretest.WriteSnapshot(ctx, r, 1, func(format.Name, int64, io.Reader) error {
				if puts++; puts == at+1 {
					cancel()
				}
				return nil
			})
			cancel()
			is.Error(t, context.Canceled, err)
			is.Equal(t, format.Name{}, name)
			is.Equal(t, at+1, puts)
			is.NotError(t, r.Close(t.Context()))
		}
		is.NotError(t, d.Err())
	})

	for rows, name := range map[int]string{8: "should stop within a part when the context ends while the part is written", 1: "should not hand a part over when the context ends in its last write"} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			o := core.Options{}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			writes := 0
			o.WrapSpools(func(kind string, f *os.File) core.SpoolFile {
				if kind != "snapshot" {
					return f
				}
				return &notedFile{SpoolFile: f, written: func() { writes++; cancel() }}
			})
			d := w.serve(t, "a", o)
			transact(t, d, func(t *testing.T, tx *core.Tx) {
				ct := tableOf("t", 1, "k", "v")
				ct.GetColumns()[1].SetType(s4qlpb.Type_TYPE_BLOB)
				is.NotError(t, tx.CreateTable(t.Context(), ct))
				for i := range rows {
					is.NotError(t, tx.Upsert(t.Context(), "t", row(i, make([]byte, 700<<10))))
				}
			})
			r, err := startRead(t, d)
			is.NotError(t, err)
			_, err = coretest.WriteSnapshot(ctx, r, format.SnapshotPartSize, func(format.Name, int64, io.Reader) error {
				t.Error("an object is handed over")
				return nil
			})
			is.Error(t, context.Canceled, err)
			is.Equal(t, 1, writes)
			is.NotError(t, r.Close(t.Context()))
		})
	}

	t.Run("should look at no other table once the context has ended, also when none of them has a row", func(t *testing.T) {
		w := newWorld(t)
		h := &yieldHook{Host: w.host, site: "core: a snapshot before a table"}
		d := w.openWith(t, "a", h, w.client(), core.Options{})
		is.NotError(t, d.Wait(t.Context()))
		transact(t, d, create("t1", 1, "k"), create("t2", 1, "k"), create("t3", 1, "k"))
		r, err := startRead(t, d)
		is.NotError(t, err)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		tables := 0
		h.f.Store(new(func() {
			tables++
			cancel()
		}))
		_, err = coretest.SnapshotObjects{}.Write(ctx, r, 100)
		is.Error(t, context.Canceled, err)
		is.Equal(t, 1, tables)
		is.NotError(t, r.Close(t.Context()))
	})

	t.Run("should stop the instance, and hand over no head, when any read of the cache fails", func(t *testing.T) {
		vfs, err := faultvfs.New()
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, vfs.Close()) })
		w := newWorld(t)
		failed := 0
		for n := 0; ; n++ {
			d := w.serve(t, fmt.Sprint("a", n), core.Options{VFS: vfs.Name()})
			if n == 0 {
				// So many tables that their schema takes several pages.
				var tables []step
				for i := range 40 {
					tables = append(tables, create(fmt.Sprint("t", i), 1, "k", "v"), upsert(fmt.Sprint("t", i), 1, i))
				}
				transact(t, d, tables...)
			}
			rd := newReader(t, d)
			r, err := rd.Read(t.Context())
			is.NotError(t, err)
			is.NotError(t, r.Close(t.Context()))
			// The reader has to read the pages of the cache again after a commit.
			transact(t, d, upsert("t0", n, n))
			r, err = rd.Read(t.Context())
			is.NotError(t, err)
			before := vfs.Failures()
			vfs.Fail(faultvfs.Fault{Ops: faultvfs.Read, Files: faultvfs.MainDB | faultvfs.WAL, After: n, Times: 1})
			objects := coretest.SnapshotObjects{}
			name, err := objects.Write(t.Context(), r, 100)
			vfs.Fail(faultvfs.Fault{})
			if vfs.Failures() == before {
				is.NotError(t, err)
				_, state, err := decodedState(objects, name)
				is.NotError(t, err)
				is.Equal(t, read(t, d), state.text())
				break
			}
			failed++
			is.Error(t, core.ErrLocal, err, "read ", n)
			is.Error(t, core.ErrLocal, d.Err(), "read ", n)
			is.Equal(t, format.Name{}, name)
			for object, data := range objects {
				_, err := format.ReadSnapshot(bytes.NewReader(data), object)
				is.Error(t, format.ErrNewerVersion, err, "a head was handed over")
			}
			_ = d.Close(t.Context())
		}
		is.True(t, failed >= 10, fmt.Sprint(failed, " reads"))
		t.Logf("%v reads failed, each in a run of its own", failed)
	})

	t.Run("should stop the instance, and hand over nothing, when it cannot read the size of the log after other reads of the transaction", func(t *testing.T) {
		vfs, err := faultvfs.New()
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, vfs.Close()) })
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{VFS: vfs.Name()})
		// The row is longer than what SQLite keeps of the cache in memory, so the size of the log, which the start of
		// the transaction read beside the position, is no longer there.
		transact(t, d, createWith(typedTable("t", s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_TEXT)), upsert("t", 1, strings.Repeat("s4ql", 1_000_000)))
		r, err := startRead(t, d)
		is.NotError(t, err)
		_, err = r.Get(t.Context(), "t", row(1))
		is.NotError(t, err)
		vfs.Fail(faultvfs.Fault{Ops: faultvfs.Read, Files: faultvfs.MainDB | faultvfs.WAL, Times: 1})
		objects := coretest.SnapshotObjects{}
		name, err := objects.Write(t.Context(), r, 100)
		is.Equal(t, 1, vfs.Failures())
		is.Error(t, core.ErrLocal, err)
		is.Error(t, core.ErrLocal, d.Err())
		is.Equal(t, format.Name{}, name)
		is.Equal(t, 0, len(objects))
		_ = d.Close(t.Context())
	})

	t.Run("should fail without a stop when there is no room for its spool file", func(t *testing.T) {
		for _, full := range []error{syscall.ENOSPC, syscall.EDQUOT} {
			w := newWorld(t)
			o := core.Options{}
			o.WrapSpools(func(kind string, f *os.File) core.SpoolFile {
				if kind != "snapshot" {
					return f
				}
				return &brokenFile{SpoolFile: f, failing: "write", err: full}
			})
			d := w.serve(t, "a", o)
			transact(t, d, create("t", 1, "k"), upsert("t", 1))
			_, err := snapshotOf(t, d, coretest.SnapshotObjects{}, 100)
			is.Error(t, full, err)
			is.True(t, !errors.Is(err, core.ErrLocal), err.Error())
			is.NotError(t, d.Err())
			transact(t, d, upsert("t", 2))
		}
	})

	t.Run("should stop the instance when its spool file fails", func(t *testing.T) {
		for _, failing := range []string{"write", "read"} {
			w := newWorld(t)
			o := core.Options{}
			o.WrapSpools(func(kind string, f *os.File) core.SpoolFile {
				if kind != "snapshot" {
					return f
				}
				return &brokenFile{SpoolFile: f, failing: failing, err: errScripted}
			})
			d := w.serve(t, "a", o)
			transact(t, d, create("t", 1, "k"), upsert("t", 1))
			_, err := snapshotOf(t, d, coretest.SnapshotObjects{}, 100)
			is.Error(t, core.ErrLocal, err, failing)
			is.Error(t, core.ErrLocal, d.Err(), failing)
		}
	})

	t.Run("should stop the instance when it cannot create the spool file of any part", func(t *testing.T) {
		for parts := range 3 {
			w := newWorld(t)
			d := w.serve(t, "a", core.Options{})
			transact(t, d, create("t", 1, "k"), upsert("t", 1), upsert("t", 2), upsert("t", 3))
			r, err := startRead(t, d)
			is.NotError(t, err)
			// The spool files are next to the cache, whose files are open already.
			moved := w.dir + "-moved"
			move := func() { is.NotError(t, os.Rename(w.dir, moved)) }
			if parts == 0 {
				move()
			}
			puts := 0
			name, err := coretest.WriteSnapshot(t.Context(), r, 1, func(format.Name, int64, io.Reader) error {
				if puts++; puts == parts {
					move()
				}
				return nil
			})
			is.NotError(t, os.Rename(moved, w.dir))
			is.Error(t, core.ErrLocal, err)
			is.Error(t, os.ErrNotExist, err)
			is.Error(t, core.ErrLocal, d.Err())
			is.Equal(t, format.Name{}, name)
			is.Equal(t, parts, puts)
			_ = r.Close(t.Context())
			_ = d.Close(t.Context())
		}
	})
}

// brokenFile is a spool file whose reads or writes fail with err.
type brokenFile struct {
	core.SpoolFile
	failing string
	err     error
}

func (f *brokenFile) Read(p []byte) (int, error) {
	if f.failing == "read" {
		return 0, f.err
	}
	return f.SpoolFile.Read(p)
}

func (f *brokenFile) Write(p []byte) (int, error) {
	if f.failing == "write" {
		return 0, f.err
	}
	return f.SpoolFile.Write(p)
}

// notedFile is a spool file that calls written before each write.
type notedFile struct {
	core.SpoolFile
	written func()
}

func (f *notedFile) Write(p []byte) (int, error) {
	f.written()
	return f.SpoolFile.Write(p)
}

func TestLoadSnapshot(t *testing.T) {
	// keyed is a database with everything that the load has a rule for, in parts of a row or two: t has a unique
	// set, an index, and an added column, c references t by the unique index of the table, and itself.
	keyed := func(t *testing.T, w *world, o core.Options) (coretest.SnapshotObjects, format.Name, string) {
		t.Helper()
		d := w.serve(t, "a", o)
		transact(t, d, createWith(withUnique(nullableTable(tableOf("t", 1, "k", "u", "v"), 2), 1, []uint32{1})), upsert("t", 1, 11, nil), upsert("t", 2, 12, 5), upsert("t", 3, 13, 5))
		transact(t, d, addColumn("t", intColumn("w", 7)), upsert("t", 4, 14, 6, 8), func(t *testing.T, tx *core.Tx) {
			t.Helper()
			is.NotError(t, tx.CreateIndex(t.Context(), uniqueOf("tw", "t", 0, 3)))
		}, createIndex("tv", "t", 2))
		transact(t, d, createWith(withKeys(nullableTable(tableOf("c", 1, "k", "a", "b"), 2), keyTo(cascade, []uint32{1}, "t", "u"), keyTo(setNull, []uint32{2}, "c", "k"))),
			upsert("c", 1, 11, 2), upsert("c", 2, 14, 1), upsert("c", 3, 14, nil))
		objects := coretest.SnapshotObjects{}
		name, err := snapshotOf(t, d, objects, 30)
		is.NotError(t, err)
		want := read(t, d)
		is.NotError(t, d.Close(t.Context()))
		return objects, name, want
	}

	t.Run("should close the body of each object that it reads", func(t *testing.T) {
		w := newWorld(t)
		objects, name, _ := keyed(t, w, core.Options{})
		opened, closed := 0, 0
		is.NotError(t, w.loadInto(t, "b", core.Options{}, name, func(ctx context.Context, n format.Name) (io.ReadCloser, error) {
			body, err := objects.Get(ctx, n)
			opened++
			return closing{body, &closed}, err
		}))
		is.Equal(t, len(objects), opened)
		is.Equal(t, opened, closed)
	})

	t.Run("should load a snapshot into an empty cache, from which an instance goes on with the log, enforces the keys, and writes the same snapshot", func(t *testing.T) {
		w := newWorld(t)
		objects, name, want := keyed(t, w, core.Options{})
		is.True(t, len(objects) >= 5, fmt.Sprint(len(objects), " objects"))
		d := w.serve(t, "a", core.Options{})
		transact(t, d, upsert("t", 5, 15, 1, 1), remove("c", true, 3))
		later := read(t, d)
		is.NotError(t, d.Close(t.Context()))

		is.NotError(t, w.loadInto(t, "b", core.Options{}, name, objects.Get))
		_, state, err := cacheDump(filepath.Join(w.dir, "b.db"))
		is.NotError(t, err)
		is.Equal(t, want, show(state))
		d = w.serve(t, "b", core.Options{})
		is.Equal(t, later, read(t, d))
		tx, err := d.Begin(t.Context())
		is.NotError(t, err)
		is.True(t, !mustBroken(t, tx))
		upsert("c", 9, 99, nil)(t, tx)
		is.True(t, mustBroken(t, tx), "the loaded cache does not enforce its keys")
		is.NotError(t, tx.Rollback(t.Context()))
		again, err := snapshotOf(t, d, objects, 30)
		is.NotError(t, err)
		is.NotError(t, d.Close(t.Context()))
		d = w.serve(t, "a", core.Options{})
		live, err := snapshotOf(t, d, objects, 30)
		is.NotError(t, err)
		is.Equal(t, live, again)
	})

	t.Run("should load rows whose values are at the length limit, and one that its added column makes longer than the limit", func(t *testing.T) {
		const limit = 2000
		o := core.Options{LengthLimit: limit}
		w := newWorld(t)
		d := w.serve(t, "a", o)
		ct := tableOf("t", 1, "k", "v", "w")
		ct.GetColumns()[1].SetType(s4qlpb.Type_TYPE_TEXT)
		ct.GetColumns()[2].SetType(s4qlpb.Type_TYPE_BLOB)
		long := strings.Repeat("é", (limit-20)/2)
		added := column("x", s4qlpb.Type_TYPE_TEXT)
		added.SetDefault(constant(strings.Repeat("d", 1000)))
		transact(t, d, createWith(ct), upsert("t", 1, long, []byte{}), upsert("t", 2, "", bytes.Repeat([]byte{0}, limit-20)))
		transact(t, d, addColumn("t", added), upsert("t", 3, "", []byte{0, 1, 0}, nil), upsert("t", 4, "\u00e9'\"", []byte{}, ""))
		objects := coretest.SnapshotObjects{}
		name, err := snapshotOf(t, d, objects, 1000)
		is.NotError(t, err)
		want := read(t, d)
		is.True(t, strings.Contains(want, long+`",x'',"ddd`), "the added column of an older row is not its default")
		is.NotError(t, w.loadInto(t, "b", o, name, objects.Get))
		is.NotError(t, d.Close(t.Context()))
		d = w.serve(t, "b", o)
		is.Equal(t, want, read(t, d))
	})

	t.Run("should fail with the object that is missing, cut short, damaged, or not reached, whichever it is, leave the cache empty, and load it afterwards", func(t *testing.T) {
		w := newWorld(t)
		objects, name, want := keyed(t, w, core.Options{})
		// tables of the parts.
		tables := map[format.Name]string{}
		head := &s4qlpb.Snapshot{}
		is.NotError(t, proto.Unmarshal(objects[name], head))
		for _, st := range head.GetTables() {
			for _, ref := range st.GetParts() {
				tables[format.Name(ref.GetName())] = st.GetTable().GetTable()
			}
		}
		i := 0
		for _, broken := range slices.SortedFunc(maps.Keys(objects), func(a, b format.Name) int { return bytes.Compare(a[:], b[:]) }) {
			whole := objects[broken]
			flipped := slices.Clone(whole)
			flipped[len(whole)-1] ^= 1
			for _, fault := range []struct {
				name string
				body io.Reader
				err  error
				want error
			}{
				{name: "missing", err: fmt.Errorf("%v: %w", broken, store.ErrNotFound), want: store.ErrNotFound},
				{name: "cut short", body: bytes.NewReader(whole[:len(whole)/2]), want: format.ErrNameMismatch},
				{name: "cut by one byte", body: bytes.NewReader(whole[:len(whole)-1]), want: format.ErrNameMismatch},
				{name: "empty", body: bytes.NewReader(nil), want: format.ErrNameMismatch},
				{name: "damaged", body: bytes.NewReader(flipped), want: format.ErrNameMismatch},
				{name: "longer", body: bytes.NewReader(append(slices.Clone(whole), whole...)), want: format.ErrNameMismatch},
				{name: "broken off", body: io.MultiReader(bytes.NewReader(whole[:len(whole)/2]), &errReader{}), want: errScripted},
			} {
				i++
				cache := fmt.Sprint("f", i)
				err := w.loadInto(t, cache, core.Options{}, name, func(ctx context.Context, n format.Name) (io.ReadCloser, error) {
					if n != broken {
						return objects.Get(ctx, n)
					}
					if fault.err != nil {
						return nil, fault.err
					}
					return io.NopCloser(fault.body), nil
				})
				is.Error(t, fault.want, err, fault.name)
				if table, ok := tables[broken]; ok {
					is.True(t, strings.Contains(err.Error(), fmt.Sprintf("load the snapshot %v: the table %q: the part %v: ", name, table, broken)), err.Error())
				} else {
					is.Equal(t, name, broken)
					is.True(t, strings.HasPrefix(err.Error(), fmt.Sprintf("load the snapshot %v: ", name)), err.Error())
				}
				is.NotError(t, w.emptied(cache), fault.name)
				if fault.name != "damaged" {
					continue
				}
				is.NotError(t, w.loadInto(t, cache, core.Options{}, name, objects.Get))
				_, state, err := cacheDump(filepath.Join(w.dir, cache+".db"))
				is.NotError(t, err)
				is.Equal(t, want, show(state))
			}
		}
	})

	t.Run("should leave an empty cache after a crash at any object, and not with the planted bug loadCommitsEarly", func(t *testing.T) {
		for _, bug := range []string{"", "loadCommitsEarly"} {
			w := newWorld(t)
			objects, name, _ := keyed(t, w, core.Options{})
			var o core.Options
			is.Equal(t, bug != "", coretest.PlantSnapshot(&o, bug, nil))
			crashes := 0
			is.NotError(t, w.loadInto(t, "b", o, name, func(ctx context.Context, n format.Name) (io.ReadCloser, error) {
				// What is on the disk now is what a crash leaves.
				crashes++
				for _, suffix := range []string{"", "-wal"} {
					data, err := os.ReadFile(filepath.Join(w.dir, "b.db"+suffix))
					if err != nil {
						return nil, err
					}
					if err := os.WriteFile(filepath.Join(w.dir, fmt.Sprint("crash", crashes, ".db", suffix)), data, 0o600); err != nil {
						return nil, err
					}
				}
				return objects.Get(ctx, n)
			}))
			is.Equal(t, len(objects), crashes)
			half := 0
			for i := range crashes {
				if w.emptied(fmt.Sprint("crash", i+1)) != nil {
					half++
				}
			}
			is.Equal(t, bug != "", half > 0, bug)
		}
	})

	t.Run("should leave the cache empty, or whole, and its write-ahead log for the next open, when any operation on it fails", func(t *testing.T) {
		w := newWorld(t)
		objects, name, want := keyed(t, w, core.Options{})
		for _, op := range []faultvfs.Op{faultvfs.Write, faultvfs.Sync, faultvfs.Read, faultvfs.Open} {
			failed := 0
			for n := 0; ; n++ {
				vfs, err := faultvfs.New()
				is.NotError(t, err)
				cache := fmt.Sprint("v", op, n)
				// The empty cache is there before, so that a fault only hits the load.
				err = w.loadInto(t, cache, core.Options{}, name, func(context.Context, format.Name) (io.ReadCloser, error) { return nil, errScripted })
				is.Error(t, errScripted, err)
				is.NotError(t, w.emptied(cache))
				o := core.Options{VFS: vfs.Name()}
				o.SyncOn()
				vfs.Fail(faultvfs.Fault{Ops: op, Files: faultvfs.AnyFile, After: n, Times: 1})
				err = w.loadInto(t, cache, o, name, objects.Get)
				hit := vfs.Failures() > 0
				is.NotError(t, vfs.Close())
				_, statErr := os.Stat(filepath.Join(w.dir, cache+".db-wal"))
				if !hit {
					is.NotError(t, err)
					is.Error(t, os.ErrNotExist, statErr)
					break
				}
				// An open that fails can come before there is a log.
				if failed++; err != nil && !strings.HasPrefix(err.Error(), "open the cache: ") {
					is.NotError(t, statErr, "the close took the write-ahead log away after the fault ", n, " of ", op)
				}
				position, state, dumpErr := cacheDump(filepath.Join(w.dir, cache+".db"))
				is.NotError(t, dumpErr)
				if err == nil || position != format.EmptyLog {
					is.Equal(t, want, show(state), "after the fault ", n, " of ", op)
					is.Equal(t, w.manifest(t).Head, position)
				} else {
					is.NotError(t, w.emptied(cache))
				}
			}
			is.True(t, failed > 1, fmt.Sprint(failed, " faults of ", op))
		}
	})

	t.Run("should leave a scratch cache without the tables of a load that failed, also for its next read", func(t *testing.T) {
		w := newWorld(t)
		objects, name, _ := keyed(t, w, core.Options{})
		cache, err := core.OpenScratch(w.host, filepath.Join(w.dir, "b.db"), core.Options{})
		is.NotError(t, err)
		defer func() { is.NotError(t, cache.Close()) }()
		table := ""
		err = cache.Load(t.Context(), name, func(ctx context.Context, n format.Name) (io.ReadCloser, error) {
			if n != name {
				return nil, errScripted
			}
			head := &s4qlpb.Snapshot{}
			is.NotError(t, proto.Unmarshal(objects[name], head))
			table = head.GetTables()[0].GetTable().GetTable()
			return objects.Get(ctx, n)
		})
		is.Error(t, errScripted, err)
		r, err := cache.Read(t.Context())
		is.NotError(t, err)
		_, err = r.Table(t.Context(), table)
		is.Error(t, core.ErrNoTable, err)
		is.NotError(t, r.Close(t.Context()))
	})

	t.Run("should leave the cache empty when it cannot read again what the load has written", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		// SQLite keeps 2 MB of the cache in memory. The row of the first table is longer, so the schema of the tables
		// after it, which takes several pages, is in the write-ahead log alone when the load comes to them. The
		// default of the last table is longer too, so the load reads it from there again after the index.
		steps := []step{createWith(typedTable("first", s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_TEXT)), upsert("first", 1, strings.Repeat("s4ql", 1_000_000))}
		for i := range 100 {
			steps = append(steps, create(fmt.Sprint("t", i), 1, "k"))
		}
		long := typedTable("long", s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_TEXT)
		long.GetColumns()[1].SetDefault(constant(strings.Repeat("s4ql", 1_000_000)))
		steps = append(steps, createWith(long), createIndex("i", "long", 0))
		transact(t, d, steps...)
		objects := coretest.SnapshotObjects{}
		name, err := snapshotOf(t, d, objects, format.SnapshotPartSize)
		is.NotError(t, err)
		vfs, err := faultvfs.New()
		is.NotError(t, err)
		defer func() { is.NotError(t, vfs.Close()) }()
		for n := 0; ; n += 200 {
			cache := fmt.Sprint("b", n)
			err := w.loadInto(t, cache, core.Options{VFS: vfs.Name()}, name, func(ctx context.Context, object format.Name) (io.ReadCloser, error) {
				body, err := objects.Get(ctx, object)
				if object == name {
					return body, err
				}
				return &endingBody{ReadCloser: body, ended: func() {
					vfs.Fail(faultvfs.Fault{Ops: faultvfs.Read, Files: faultvfs.WAL, After: n, Times: 1})
				}}, err
			})
			vfs.Fail(faultvfs.Fault{})
			is.True(t, err != nil, "read ", n)
			failure, ok := errors.AsType[*sqlite.Error](err)
			is.True(t, ok && failure.Code.Primary() == 10, err.Error())
			is.NotError(t, w.emptied(cache), "read ", n)
			if !strings.HasPrefix(err.Error(), "load the snapshot ") {
				// The load has read all that it reads, and this is a read of the commit.
				is.True(t, n > 1000, fmt.Sprint("the load ended after ", n, " reads"))
				break
			}
		}
	})

	t.Run("should refuse a cache that has a position, and leave it as it is", func(t *testing.T) {
		w := newWorld(t)
		objects, name, want := keyed(t, w, core.Options{})
		err := w.loadInto(t, "a", core.Options{}, name, objects.Get)
		is.Error(t, core.ErrInvalid, err)
		is.True(t, strings.Contains(err.Error(), "a snapshot is loaded into an empty one"), err.Error())
		_, state, err := cacheDump(filepath.Join(w.dir, "a.db"))
		is.NotError(t, err)
		is.Equal(t, want, show(state))
	})

	t.Run("should stop with the error of the context, and leave the cache empty", func(t *testing.T) {
		w := newWorld(t)
		objects, name, _ := keyed(t, w, core.Options{})
		ctx, cancel := context.WithCancel(t.Context())
		o := core.Options{}
		o.SyncOffByDefault()
		gets := 0
		err := coretest.LoadSnapshot(ctx, filepath.Join(w.dir, "b.db"), o, name, func(ctx context.Context, n format.Name) (io.ReadCloser, error) {
			if gets++; gets == 3 {
				cancel()
			}
			return objects.Get(t.Context(), n)
		})
		is.Error(t, context.Canceled, err)
		is.NotError(t, w.emptied("b"))
	})

	t.Run("should not commit when the context ends in the last object, or was over before, also without a row", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		load := func(cache string, last int) {
			t.Helper()
			objects := coretest.SnapshotObjects{}
			name, err := snapshotOf(t, d, objects, 1)
			is.NotError(t, err)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if last == 0 {
				cancel()
			}
			o := core.Options{}
			o.SyncOffByDefault()
			gets := 0
			err = coretest.LoadSnapshot(ctx, filepath.Join(w.dir, cache+".db"), o, name, func(_ context.Context, n format.Name) (io.ReadCloser, error) {
				if gets++; gets == last {
					cancel()
				}
				return objects.Get(t.Context(), n)
			})
			is.Error(t, context.Canceled, err)
			is.NotError(t, w.emptied(cache))
		}
		transact(t, d, create("t", 1, "k"))
		load("b", 0)
		load("b", 1)
		transact(t, d, upsert("t", 1), upsert("t", 2))
		load("c", 3)
	})

	// The objects here are whole, and no writer makes them: what they say does not fit together.
	two := func() *s4qlpb.CreateTable { return nullableTable(tableOf("t", 1, "k", "v"), 1) }
	for _, test := range []struct {
		name    string
		create  *s4qlpb.CreateTable
		indexes []*s4qlpb.CreateIndex
		parts   [][][]*s4qlpb.Value
		why     string
	}{
		{"a row that is there twice", two(), nil, [][][]*s4qlpb.Value{{row(1, 1)}, {row(1, 2)}}, "UNIQUE constraint failed: t.k"},
		{"a value of another type", two(), nil, [][][]*s4qlpb.Value{{row(1, "x")}}, `the column "v" of the table "t"`},
		{"a NULL in a column that takes none", two(), nil, [][][]*s4qlpb.Value{{row(nil, 1)}}, `column "k" of the table "t"`},
		{"rows that a unique index does not take", two(), []*s4qlpb.CreateIndex{uniqueOf("i", "t", 1)}, [][][]*s4qlpb.Value{{row(1, 1), row(2, 1)}}, "UNIQUE constraint failed: t.v"},
		{"rows that a unique set does not take", withUnique(two(), 0, []uint32{1}), nil, [][][]*s4qlpb.Value{{row(1, 1), row(2, 1)}}, "UNIQUE constraint failed: t.v"},
		{"a foreign key to a table that is not there", withKeys(two(), keyTo(noAction, []uint32{1}, "p", "k")), nil, nil, `to the table "p", which does not exist`},
		{"a foreign key to a column that is not there", withKeys(two(), keyTo(noAction, []uint32{1}, "t", "z")), nil, nil, `to the column "z"`},
		{"a foreign key to columns that are not unique", withKeys(two(), keyTo(noAction, []uint32{1}, "t", "v")), nil, nil, "not unique together"},
		{"a table of a reserved name", tableOf("s4ql_t", 1, "k"), nil, nil, "whose name is reserved"},
		{"an index of a reserved name", two(), []*s4qlpb.CreateIndex{indexOf("sqlite_i", "t", 1)}, nil, "whose name is reserved"},
		{"a primary key of more columns than a table has room for", tableOf("t", 251, manyColumns(251)...), nil, nil, "where the limit is 250"},
	} {
		t.Run("should refuse a snapshot with "+test.name+" as broken, and leave the cache empty", func(t *testing.T) {
			w := newWorld(t)
			objects := coretest.SnapshotObjects{}
			st := s4qlpb.SnapshotTable_builder{Table: test.create, Indexes: test.indexes}
			var rows uint64
			for _, part := range test.parts {
				var b bytes.Buffer
				pw := format.NewSnapshotPartWriter(&b, test.create.GetTable(), len(test.create.GetColumns()), 1000)
				for _, row := range part {
					_, err := pw.Row(row)
					is.NotError(t, err)
					rows++
				}
				ref, err := pw.Close()
				is.NotError(t, err)
				st.Parts = append(st.Parts, ref)
				objects[format.Name(ref.GetName())] = b.Bytes()
			}
			if rows > 0 {
				st.Rows = &rows
			}
			var b bytes.Buffer
			commit := bytes.Repeat([]byte{7}, 32)
			name, err := format.WriteSnapshot(&b, s4qlpb.Snapshot_builder{
				Header: s4qlpb.SnapshotHeader_builder{Version: new(uint32(0)), Commit: commit, Commits: new(uint64(1)), LogBytes: new(uint64(1))}.Build(),
				Tables: []*s4qlpb.SnapshotTable{st.Build()},
			}.Build())
			is.NotError(t, err)
			objects[name] = b.Bytes()
			err = w.loadInto(t, "a", core.Options{}, name, objects.Get)
			is.Error(t, core.ErrSnapshotBroken, err)
			is.True(t, !errors.Is(err, core.ErrLogBroken) && !strings.Contains(err.Error(), core.ErrLogBroken.Error()), err.Error())
			is.True(t, strings.Contains(err.Error(), test.why), err.Error())
			is.NotError(t, w.emptied("a"))
		})
	}
}

// TestSnapshot_memory writes and loads a table that is far larger than what either may hold.
func TestSnapshot_memory(t *testing.T) {
	t.Run("should hold no more than a few batches of a table while it writes and loads it", func(t *testing.T) {
		const rows, size, limit = 3000, 16 << 10, 12 << 20
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, func(t *testing.T, tx *core.Tx) {
			ct := tableOf("t", 1, "k", "v")
			ct.GetColumns()[1].SetType(s4qlpb.Type_TYPE_BLOB)
			is.NotError(t, tx.CreateTable(t.Context(), ct))
			for i := range rows {
				is.NotError(t, tx.Upsert(t.Context(), "t", row(i, bytes.Repeat([]byte{byte(i)}, size))))
			}
		})

		live := func() uint64 {
			runtime.GC()
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			return m.HeapAlloc
		}
		// The objects are files, so that they are not in the memory that is measured.
		dir := t.TempDir()
		r, err := startRead(t, d)
		is.NotError(t, err)
		before, most, parts := live(), uint64(0), 0
		name, err := coretest.WriteSnapshot(t.Context(), r, 8<<20, func(name format.Name, size int64, body io.Reader) error {
			parts++
			most = max(most, live())
			f, err := os.Create(filepath.Join(dir, name.String()))
			if err != nil {
				return err
			}
			_, err = io.Copy(f, body)
			return errors.Join(err, f.Close())
		})
		is.NotError(t, err)
		is.NotError(t, r.Close(t.Context()))
		is.True(t, parts >= 6, fmt.Sprint(parts, " objects"))
		is.True(t, most < before+limit, fmt.Sprintf("%v bytes are live while a snapshot of %v is written, and %v were before", most, rows*size, before))

		before, most = live(), 0
		is.NotError(t, w.loadInto(t, "b", core.Options{}, name, func(_ context.Context, name format.Name) (io.ReadCloser, error) {
			f, err := os.Open(filepath.Join(dir, name.String()))
			return &watchedFile{File: f, at: func() { most = max(most, live()) }}, err
		}))
		is.True(t, most > 0 && most < before+limit, fmt.Sprintf("%v bytes are live while a snapshot of %v is loaded, and %v were before", most, rows*size, before))
	})
}

// endingBody calls ended when it has been read to its end.
type endingBody struct {
	io.ReadCloser
	ended func()
}

func (b *endingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		b.ended()
	}
	return n, err
}

// watchedFile calls at after every MiB that is read from it.
type watchedFile struct {
	*os.File
	at   func()
	read int
}

func (f *watchedFile) Read(p []byte) (int, error) {
	n, err := f.File.Read(p)
	if f.read += n; f.read >= 1<<20 {
		f.read = 0
		f.at()
	}
	return n, err
}

// logWork counts what a random log of [randomLog] did.
type logWork struct {
	commits, refused int
	// seen are the fields and the values of enums that the snapshots of the log set.
	seen map[protoreflect.FullName]bool
	// most is the largest number of parts of a table.
	most int
	// added counts the tables whose last column was added while they held rows.
	added int
}

// randomLog makes transactions of random changes through d, drawn from r: tables of random columns, keys,
// defaults, unique sets, and foreign keys to each other and to themselves, columns that are added, indexes,
// drops of all these, and rows. After each commit it calls each.
func randomLog(t *testing.T, d *core.DB, r *rand.Rand, work *logWork, each func() error) error {
	t.Helper()
	ctx := t.Context()
	taken := map[string]bool{}
	name := func() string {
		if r.IntN(3) == 0 {
			return randomName(r, taken)
		}
		for {
			if n := fmt.Sprint("n", r.IntN(1000)); !taken[n] {
				taken[n] = true
				return n
			}
		}
	}
	value := func(typ s4qlpb.Type) *s4qlpb.Value {
		switch {
		case r.IntN(2) == 0:
		case typ == s4qlpb.Type_TYPE_INT || typ == s4qlpb.Type_TYPE_INTEGER:
			return row(r.IntN(10000) - 5000)[0]
		case typ == s4qlpb.Type_TYPE_REAL:
			return row(float64(r.IntN(100)))[0]
		case typ == s4qlpb.Type_TYPE_TEXT:
			return row(randomText(r, r.IntN(40)))[0]
		case typ == s4qlpb.Type_TYPE_BLOB:
			b := make([]byte, r.IntN(20))
			for i := range b {
				b[i] = byte(r.IntN(3))
			}
			return row(b)[0]
		}
		return randomValue(r, typ)
	}
	// parentKey is a foreign key to a table of cts, or to itself, by a set of columns that is unique there, with
	// the types of its columns.
	parentKey := func(cts []*s4qlpb.CreateTable) (*s4qlpb.ForeignKey, []s4qlpb.Type) {
		p := cts[r.IntN(len(cts))]
		set := p.GetPrimaryKey()
		if u := p.GetUnique(); len(u) > 0 && r.IntN(2) == 0 {
			set = u[r.IntN(len(u))].GetColumns()
		}
		actions := []s4qlpb.DeleteAction{noAction, cascade, setNull}
		k := s4qlpb.ForeignKey_builder{Parent: new(p.GetTable()), OnDelete: new(actions[r.IntN(3)])}
		var types []s4qlpb.Type
		for _, position := range set {
			c := p.GetColumns()[position]
			k.ParentColumns, types = append(k.ParentColumns, c.GetName()), append(types, c.GetType())
		}
		if r.IntN(3) == 0 {
			k.OnUpdate = new(s4qlpb.UpdateAction_UPDATE_ACTION_CASCADE)
		}
		if len(set) > 1 || r.IntN(2) == 0 {
			k.TableConstraint = new(true)
		}
		return k.Build(), types
	}
	rowsOf := func(tx *core.Tx, table string) ([][]*s4qlpb.Value, error) {
		var rows [][]*s4qlpb.Value
		for row, err := range tx.Scan(ctx, table) {
			if err != nil {
				return nil, err
			}
			rows = append(rows, row)
		}
		return rows, nil
	}
	position := func(ct *s4qlpb.CreateTable, name string) int {
		return slices.IndexFunc(ct.GetColumns(), func(c *s4qlpb.Column) bool { return foldName(c.GetName()) == foldName(name) })
	}

	change := func(tx *core.Tx, cts []*s4qlpb.CreateTable) error {
		if len(cts) < 2 || len(cts) < 7 && r.IntN(8) == 0 {
			ct := randomTable(r, name())
			for range r.IntN(3) {
				ct.SetUnique(append(ct.GetUnique(), s4qlpb.UniqueConstraint_builder{Columns: randomColumns(r, ct)}.Build()))
			}
			if n := r.IntN(len(ct.GetUnique()) + 1); n > 0 {
				ct.SetUniqueBeforePrimaryKey(uint32(n))
			}
			for range r.IntN(3) {
				k, types := parentKey(append(slices.Clone(cts), ct))
				for i, typ := range types {
					c := column(fmt.Sprint("fk", len(ct.GetColumns()), i), typ)
					c.SetNullable(k.GetOnDelete() == setNull || r.IntN(3) > 0)
					k.SetColumns(append(k.GetColumns(), uint32(len(ct.GetColumns()))))
					ct.SetColumns(append(ct.GetColumns(), c))
				}
				ct.SetForeignKeys(append(ct.GetForeignKeys(), k))
			}
			return tx.CreateTable(ctx, ct)
		}
		ct := cts[r.IntN(len(cts))]
		switch pick := r.IntN(40); {
		case pick < 2:
			return tx.DropTable(ctx, ct.GetTable())
		case pick < 7:
			c := column(name(), types[r.IntN(len(types))])
			var keys []*s4qlpb.ForeignKey
			switch pick := r.IntN(10); {
			case pick < 2:
			case pick < 3:
				c.SetDefault(constant(nil))
			case pick < 8:
				c.SetDefault(literal(value(c.GetType())))
				c.SetNullable(r.IntN(2) == 0)
			case pick < 9:
				c.SetDefault(trees[c.GetType()][r.IntN(len(trees[c.GetType()]))])
			default:
				if k, types := parentKey(cts); len(types) == 1 {
					c.SetType(types[0])
					keys = append(keys, k)
				}
			}
			err := tx.AddColumn(ctx, s4qlpb.AddColumn_builder{Table: new(ct.GetTable()), Column: c, ForeignKeys: keys}.Build())
			if rows, rowsErr := rowsOf(tx, ct.GetTable()); err == nil && rowsErr == nil && len(rows) > 0 {
				work.added++
			}
			return err
		case pick < 10:
			ci := randomTableIndex(r, name(), ct)
			ci.SetUnique(r.IntN(3) == 0)
			return tx.CreateIndex(ctx, ci)
		case pick < 11:
			cis, err := tx.Indexes(ctx, ct.GetTable())
			if err != nil || len(cis) == 0 {
				return err
			}
			return tx.DropIndex(ctx, cis[r.IntN(len(cis))].GetIndex())
		case pick < 15:
			rows, err := rowsOf(tx, ct.GetTable())
			if err != nil || len(rows) == 0 {
				return err
			}
			_, err = tx.Delete(ctx, ct.GetTable(), (&mtable{create: ct}).key(rows[r.IntN(len(rows))]))
			return err
		}
		rows, err := rowsOf(tx, ct.GetTable())
		if err != nil {
			return err
		}
		for range 1 + r.IntN(8) {
			vs := make([]*s4qlpb.Value, len(ct.GetColumns()))
			for i, c := range ct.GetColumns() {
				if vs[i] = value(c.GetType()); c.GetNullable() && r.IntN(4) == 0 {
					vs[i] = row(nil)[0]
				}
			}
			// Another version of a row that is there.
			if len(rows) > 0 && r.IntN(4) == 0 {
				old := rows[r.IntN(len(rows))]
				for _, position := range ct.GetPrimaryKey() {
					vs[position] = old[position]
				}
			}
			for _, k := range ct.GetForeignKeys() {
				p := cts[slices.IndexFunc(cts, func(p *s4qlpb.CreateTable) bool { return p.GetTable() == k.GetParent() })]
				parents, err := rowsOf(tx, p.GetTable())
				if err != nil {
					return err
				}
				for i, column := range k.GetColumns() {
					switch {
					case len(parents) > 0:
						// The row of the parent is one for all columns of the key.
						vs[column] = parents[len(rows)%len(parents)][position(p, k.GetParentColumns()[i])]
					case ct.GetColumns()[column].GetNullable():
						vs[column] = row(nil)[0]
					case p.GetTable() == ct.GetTable():
						vs[column] = vs[position(p, k.GetParentColumns()[i])]
					default:
						return nil
					}
					if vs[column].HasNull() && !ct.GetColumns()[column].GetNullable() {
						return nil
					}
				}
			}
			if err := tx.Upsert(ctx, ct.GetTable(), vs); err != nil {
				return err
			}
		}
		return nil
	}

	for range 10 {
		tx, err := d.Begin(ctx)
		if err != nil {
			return err
		}
		for range 2 + r.IntN(12) {
			cts, err := tx.Tables(ctx)
			if err != nil {
				return err
			}
			err = change(tx, cts)
			var duplicate *core.UniqueError
			switch {
			case err == nil:
			case errors.As(err, &duplicate), errors.Is(err, core.ErrInvalid), errors.Is(err, core.ErrTableHasRows), errors.Is(err, core.ErrTableEmptied), errors.Is(err, core.ErrReferenced), errors.Is(err, core.ErrNoIndex), errors.Is(err, core.ErrColumnExists):
				work.refused++
			default:
				return err
			}
		}
		broken, err := tx.ForeignKeysBroken(ctx)
		if err != nil {
			return err
		}
		if broken {
			if err := tx.Rollback(ctx); err != nil {
				return err
			}
			continue
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		if err := each(); err != nil {
			return err
		}
	}
	return nil
}

// randomColumns are the positions of one or more columns of the table, in a random order.
func randomColumns(r *rand.Rand, ct *s4qlpb.CreateTable) []uint32 {
	var positions []uint32
	for _, position := range r.Perm(len(ct.GetColumns()))[:1+r.IntN(len(ct.GetColumns()))] {
		positions = append(positions, uint32(position))
	}
	return positions
}

// snapshotSeed makes a random log, and checks what a snapshot promises on it, under the planted bug of the given
// name, if there is one. It gives the first thing that does not hold, or nil:
//
//   - the snapshot of the cache that wrote the log, at every commit, says what the model has at that commit, as
//     the decoder of the tests reads it, and counts the commit objects and their bytes
//   - a cache that replayed the whole log, and one that caught up in pieces, at the end of each, write the same
//     snapshot, bit for bit
//   - a snapshot of any commit, loaded into an empty cache part by part in the order of the head, gives the
//     model's state and position, as SQL reads them, the tables in the order in which they were created, and
//     the same snapshot again
//   - a cache that was loaded goes on with the log, to the state and the snapshot of its end
//   - with an object missing, cut short, or damaged, the load fails, and leaves the cache empty
func snapshotSeed(t *testing.T, seed uint64, bug string, work *logWork) error {
	t.Helper()
	r := rand.New(rand.NewPCG(seed, 1))
	partSize := []int{1, 100, 400, 3000}[r.IntN(4)]
	var heads []format.Name
	// neighbour gives the commit that is so many commits after the given one.
	neighbour := func(by int) func(format.Name) format.Name {
		return func(name format.Name) format.Name {
			i := slices.Index(heads, name) + by
			if i < 0 {
				return format.EmptyLog
			}
			return heads[min(i, len(heads)-1)]
		}
	}
	o := core.Options{}
	switch bug {
	case "":
	case "loadPositionBefore":
		coretest.PlantSnapshot(&o, "loadPosition", neighbour(-1))
	case "loadPositionAfter":
		coretest.PlantSnapshot(&o, "loadPosition", neighbour(1))
	default:
		is.True(t, coretest.PlantSnapshot(&o, bug, neighbour(-1)), "no bug "+bug)
	}

	// The log, with a snapshot of each commit.
	w := newWorld(t)
	d := w.serve(t, "a", o)
	m := newModel(w.store, "db")
	objects := coretest.SnapshotObjects{}
	var names []format.Name
	// created are the names of the tables at each commit, in the order in which they were created.
	var created [][]string
	createdIn := func(d *core.DB) ([]string, error) {
		r, err := startRead(t, d)
		if err != nil {
			return nil, err
		}
		all, err := r.Objects(t.Context())
		var tables []string
		for _, o := range all {
			if !o.Index {
				tables = append(tables, o.Name)
			}
		}
		return tables, errors.Join(err, r.Close(t.Context()))
	}
	var logBytes uint64
	if err := randomLog(t, d, r, work, func() error {
		work.commits++
		head := w.manifest(t).Head
		if slices.Contains(heads, head) || head == format.EmptyLog {
			return nil // The transaction had no effect.
		}
		heads = append(heads, head)
		data, _, _ := w.store.Object(commitKey("db", head))
		logBytes += uint64(len(data))
		name, err := snapshotOf(t, d, objects, partSize)
		if err != nil {
			return fmt.Errorf("a snapshot is not written: %w", err)
		}
		names = append(names, name)
		tables, err := createdIn(d)
		if err != nil {
			return err
		}
		created = append(created, tables)
		s, got, err := decodedState(objects, name)
		if err != nil {
			return fmt.Errorf("a snapshot is not read: %w", err)
		}
		i, want, ok := m.at(s.Commit)
		if !ok {
			return fmt.Errorf("the snapshot is of the commit %v, which the log does not hold: %w", s.Commit, m.broken)
		}
		if got.text() != want.text() {
			return fmt.Errorf("the snapshot says\n%v\nand the model\n%v", got.text(), want.text())
		}
		if s.Commit != head || s.Commits != uint64(i) || s.LogBytes != logBytes {
			return fmt.Errorf("the snapshot is of commit %v, %v, of %v bytes, and not of %v, %v, of %v", s.Commits, s.Commit, s.LogBytes, i, head, logBytes)
		}
		stored := &s4qlpb.Snapshot{}
		if err := proto.Unmarshal(objects[name], stored); err != nil {
			return err
		}
		setIn(stored.ProtoReflect(), work.seen)
		for _, st := range s.Tables {
			work.most = max(work.most, st.Parts)
		}
		return nil
	}); err != nil {
		return err
	}
	if err := d.Close(t.Context()); err != nil {
		return err
	}
	last := len(heads) - 1
	if last < 1 {
		return nil
	}

	// Another copy of the log, whose manifest names any commit of it.
	other := newWorld(t)
	l := newHandLog(t, other)
	for _, head := range heads {
		data, _, _ := w.store.Object(commitKey("db", head))
		l.put(head, data)
	}
	// check that the cache, once it is at the commit, holds the state of the model and gives its snapshot.
	check := func(cache string, commit int) error {
		l.head = heads[commit]
		l.publish()
		d := other.open(t, cache, o)
		defer func() { _ = d.Close(t.Context()) }()
		if err := d.Wait(t.Context()); err != nil {
			return fmt.Errorf("the cache %v does not get to commit %v: %w", cache, commit+1, err)
		}
		_, want, _ := m.at(heads[commit])
		if got := read(t, d); got != want.text() {
			return fmt.Errorf("the cache %v is at commit %v\n%v\nand the model\n%v", cache, commit+1, got, want.text())
		}
		tables, err := createdIn(d)
		if err != nil {
			return err
		}
		if !slices.Equal(tables, created[commit]) {
			return fmt.Errorf("the cache %v has the tables %q at commit %v, which were created in the order %q", cache, tables, commit+1, created[commit])
		}
		again := coretest.SnapshotObjects{}
		name, err := snapshotOf(t, d, again, partSize)
		if err != nil {
			return err
		}
		if name != names[commit] {
			return fmt.Errorf("the cache %v gives another snapshot of commit %v than the one that wrote it", cache, commit+1)
		}
		for name, b := range again {
			if !bytes.Equal(b, objects[name]) {
				return fmt.Errorf("the cache %v gives other bytes of the object %v", cache, name)
			}
		}
		return d.Close(t.Context())
	}
	if err := check("replayed", last); err != nil {
		return err
	}
	for commit := r.IntN(3); commit < last; commit += 1 + r.IntN(6) {
		if err := check("warm", commit); err != nil {
			return err
		}
	}
	if err := check("warm", last); err != nil {
		return err
	}

	// load the snapshot of the commit into the cache, and check what the file then holds.
	load := func(cache string, commit int) error {
		var order []format.Name
		if err := other.loadInto(t, cache, o, names[commit], func(ctx context.Context, name format.Name) (io.ReadCloser, error) {
			order = append(order, name)
			return objects.Get(ctx, name)
		}); err != nil {
			return fmt.Errorf("the snapshot of commit %v is not loaded: %w", commit+1, err)
		}
		position, state, err := cacheDump(filepath.Join(other.dir, cache+".db"))
		if err != nil {
			return err
		}
		if position != heads[commit] {
			return fmt.Errorf("the cache %v is loaded with commit %v, %v, and is at %v", cache, commit+1, heads[commit], position)
		}
		_, want, _ := m.at(heads[commit])
		if show(state) != want.text() {
			return fmt.Errorf("the cache %v holds after the load\n%v\nand the model\n%v", cache, show(state), want.text())
		}
		stored := &s4qlpb.Snapshot{}
		if err := proto.Unmarshal(objects[names[commit]], stored); err != nil {
			return err
		}
		listed := []format.Name{names[commit]}
		for _, st := range stored.GetTables() {
			for _, ref := range st.GetParts() {
				listed = append(listed, format.Name(ref.GetName()))
			}
		}
		if !slices.Equal(listed, order) {
			return fmt.Errorf("the load reads the objects in the order %v, and the head lists %v", order, listed)
		}
		return nil
	}
	commit := r.IntN(last + 1)
	if err := cmp.Or(load("loaded", commit), check("loaded", commit), check("loaded", last), load("end", last), check("end", last)); err != nil {
		return err
	}

	// An object of the last snapshot that is not as it was written.
	var objectsOf []format.Name
	_ = other.loadInto(t, "listed", core.Options{}, names[last], func(ctx context.Context, name format.Name) (io.ReadCloser, error) {
		objectsOf = append(objectsOf, name)
		return objects.Get(ctx, name)
	})
	for i, fault := range []string{"missing", "cut short", "damaged"} {
		broken := objectsOf[r.IntN(len(objectsOf))]
		b := slices.Clone(objects[broken])
		want := format.ErrNameMismatch
		switch at := r.IntN(len(b)); fault {
		case "missing":
			want = store.ErrNotFound
		case "cut short":
			b = b[:at]
		case "damaged":
			b[at] ^= 1 << r.IntN(8)
		}
		damaged := maps.Clone(objects)
		damaged[broken] = b
		if fault == "missing" {
			delete(damaged, broken)
		}
		cache := fmt.Sprint("fault", i)
		if err := other.loadInto(t, cache, o, names[last], damaged.Get); !errors.Is(err, want) || !strings.Contains(err.Error(), broken.String()) {
			return fmt.Errorf("the load of a snapshot with the object %v %v gives: %v", broken, fault, err)
		}
		if err := other.emptied(cache); err != nil {
			return fmt.Errorf("after a load that failed: %w", err)
		}
	}
	return nil
}

// setIn adds to seen the full name of every field that is set in m, at any depth, and of every value of an enum.
func setIn(m protoreflect.Message, seen map[protoreflect.FullName]bool) {
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		seen[fd.FullName()] = true
		each := func(v protoreflect.Value) {
			switch {
			case fd.Message() != nil:
				setIn(v.Message(), seen)
			case fd.Enum() != nil:
				seen[fd.Enum().Values().ByNumber(v.Enum()).FullName()] = true
			}
		}
		if !fd.IsList() {
			each(v)
			return true
		}
		for i := range v.List().Len() {
			each(v.List().Get(i))
		}
		return true
	})
}

// schemaFields are the full names of the fields of the message, at any depth, and of the values of their enums.
func schemaFields(m protoreflect.MessageDescriptor, names map[protoreflect.FullName]bool) {
	for i := range m.Fields().Len() {
		fd := m.Fields().Get(i)
		if names[fd.FullName()] {
			continue
		}
		names[fd.FullName()] = true
		if fd.Message() != nil {
			schemaFields(fd.Message(), names)
		}
		if fd.Enum() != nil {
			for j := range fd.Enum().Values().Len() {
				if v := fd.Enum().Values().Get(j); v.Number() != 0 {
					names[v.FullName()] = true
				}
			}
		}
	}
}

func TestSnapshot_replay(t *testing.T) {
	seeds := uint64(60)
	if testing.Short() {
		seeds = 15
	}

	t.Run("should say what the log says, be the same from every cache at a commit, and load as the state that the log goes on from", func(t *testing.T) {
		work := &logWork{seen: map[protoreflect.FullName]bool{}}
		for seed := range seeds {
			if err := snapshotSeed(t, seed, "", work); err != nil {
				t.Fatalf("seed %v: %v", seed, err)
			}
		}
		t.Logf("%v commits, %v changes refused, %v columns added to a table with rows, and at most %v parts of a table", work.commits, work.refused, work.added, work.most)
		is.True(t, work.commits >= int(seeds)*5, "too few commits")
		is.True(t, work.added >= int(seeds)/2, "too few columns added to a table with rows")
		is.True(t, work.most >= 20, "no table of many parts")

		// A form that a commit object can say about a schema is one that a snapshot of these logs has said, so a
		// field that is new in a create table or a create index needs a change to the logs first.
		fields := map[protoreflect.FullName]bool{}
		schemaFields((&s4qlpb.SnapshotTable{}).ProtoReflect().Descriptor(), fields)
		for name := range fields {
			// Some functions and operators are in no tree of the tests' own.
			if parent := name.Parent(); parent == "s4ql.v1" && (strings.HasPrefix(string(name.Name()), "FUNCTION_") || strings.HasPrefix(string(name.Name()), "OPERATOR_")) {
				continue
			}
			is.True(t, work.seen[name], "no log sets "+string(name))
		}
	})

	for _, bug := range []struct {
		name string
		// symptoms of the bug, of which one is in the error.
		symptoms []string
	}{
		{"snapshotNoTable", []string{"the snapshot says\n"}},
		{"snapshotNoIndex", []string{"the snapshot says\n"}},
		{"snapshotNoUnique", []string{"the snapshot says\n"}},
		{"snapshotNoDefault", []string{"the snapshot says\n"}},
		{"snapshotNoForeignKey", []string{"the snapshot says\n"}},
		{"snapshotNoColumn", []string{"the snapshot says\n"}},
		{"snapshotIntInteger", []string{"the snapshot says\n"}},
		{"snapshotTableOrder", []string{", which were created in the order "}},
		{"snapshotIndexOrder", []string{"the snapshot says\n"}},
		{"snapshotSwapped", []string{"the snapshot says\n", "is not after the one before it in the order of the key"}},
		{"snapshotAddedNull", []string{"the snapshot says\n"}},
		{"snapshotPartCut", []string{"the snapshot says\n"}},
		{"snapshotPartOrder", []string{"is not after the one before it in the order of the key"}},
		{"snapshotStale", []string{"the snapshot says\n", "header.commit is the empty log", "the snapshot is of commit "}},
		{"loadPositionBefore", []string{"is loaded with commit "}},
		{"loadPositionAfter", []string{"is loaded with commit "}},
		{"loadUnchecked", []string{" gives: <nil>"}},
		{"loadReversed", []string{"the load reads the objects in the order "}},
		{"loadCommitsEarly", []string{"after a load that failed: "}},
		{"commitsMiscounted", []string{"the cache replayed gives another snapshot of commit ", "counts 0 commit objects"}},
	} {
		t.Run("should find the planted bug "+bug.name, func(t *testing.T) {
			for seed := range uint64(60) {
				err := snapshotSeed(t, seed, bug.name, &logWork{seen: map[protoreflect.FullName]bool{}})
				if err == nil {
					continue
				}
				is.True(t, slices.ContainsFunc(bug.symptoms, func(s string) bool { return strings.Contains(err.Error(), s) }), err.Error())
				t.Logf("found with seed %v", seed)
				return
			}
			t.Fatal("no seed finds it")
		})
	}
}
