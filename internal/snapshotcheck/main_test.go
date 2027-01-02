package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/coretest"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/host"
	"maragu.dev/s4ql/internal/sim"
	"maragu.dev/s4ql/internal/store"
	"maragu.dev/s4ql/internal/store/s3store"
	"maragu.dev/s4ql/internal/store/s3test"
	"maragu.dev/s4ql/internal/store/simstore"
)

// The statements of the log that the tests check, one commit each. Its tables are not created in the order of their
// names, and neither are the indexes of t1, and the last column of t3 is added after a row is there.
var statements = []string{
	`create table t2 (v1 integer primary key, v2 text not null) strict, without rowid`,
	`create table t1 (v1 text primary key, v2 int, v3 integer, v4 integer, unique (v2)) strict, without rowid`,
	`create index i2 on t1 (v3)`,
	`create index i1 on t1 (v4)`,
	`create table t3 (v1 integer primary key, v2 text references t1 (v1)) strict, without rowid`,
	`insert into t1 (v1, v2, v3, v4) values ('a', 1, 2, 3), ('b', 4, 5, 6)`,
	`insert into t3 (v1, v2) values (1, 'a'), (2, 'b')`,
	`alter table t3 add column v3 integer default 7`,
	`insert into t2 (v1, v2) values (1, 'one'), (2, 'two'), (3, 'three'), (4, 'four')`,
	`update t1 set v3 = 8 where v1 = 'b'`,
}

// world is a store with the log of [writeLog] under the prefix "db", with a snapshot in parts of a row each.
type world struct {
	// options of the caches of the check.
	options core.Options
	host    *sim.Free
	store   *simstore.Store
}

func newWorld(t *testing.T, change func(w *world, o *core.Options)) *world {
	t.Helper()
	h := sim.NewFree(sim.Buggify{})
	w := &world{host: h, store: simstore.New(h, simstore.Options{})}
	o := coretest.SnapshotPart(coretest.SyncOff(core.Options{BusyTimeout: time.Minute, Lease: time.Hour}), 1)
	change(w, &o)
	writeLog(t, h, w.client, "db", o)
	return w
}

// writeLog of [statements] under the prefix to a store, of which client gives a client, and a snapshot of its newest
// commit but one. The cache of the instance that writes the snapshot has commits of its own and some that it replayed.
func writeLog(t *testing.T, h host.Host, client func() store.Store, prefix string, o core.Options) {
	t.Helper()
	exec := func(dir string, snapshot bool, statements ...string) {
		t.Helper()
		d, err := core.Open(t.Context(), h, client(), filepath.Join(dir, "cache.db"), prefix, o)
		is.NotError(t, err)
		is.NotError(t, d.Wait(t.Context()))
		if snapshot {
			_, _, err := d.Snapshot(t.Context())
			is.NotError(t, err)
		}
		c := engine.New(d, h, engine.Options{}).Conn()
		for _, statement := range statements {
			_, err := c.Exec(t.Context(), statement)
			is.NotError(t, err)
		}
		is.NotError(t, c.Close(t.Context()))
		is.NotError(t, d.Close(t.Context()))
	}
	a, b, last := t.TempDir(), t.TempDir(), len(statements)-1
	exec(a, false, statements[:6]...)
	exec(b, false, statements[6:last]...)
	exec(a, true, statements[last])
}

func (w *world) client() store.Store {
	return w.store.Client(fmt.Sprint("client-", w.host.Uint64()), nil)
}

// check the world with the reads of s, and give what the check writes.
func (w *world) check(t *testing.T, s getter) (string, error) {
	t.Helper()
	var b strings.Builder
	err := check(t.Context(), &b, w.host, s, "db", t.TempDir(), w.options)
	return b.String(), err
}

// parent gives the commit before the given one in the log of the world.
func (w *world) parent(name format.Name) format.Name {
	data, _, _ := w.store.Object(core.CommitKey("db", name))
	parent, err := parentOf(name, bytes.NewReader(data))
	if err != nil {
		panic(err)
	}
	return parent
}

// reads is a [getter] of a function.
type reads func(ctx context.Context, key string) (io.ReadCloser, store.Version, error)

func (r reads) Get(ctx context.Context, key string) (io.ReadCloser, store.Version, error) {
	return r(ctx, key)
}

func TestCheck(t *testing.T) {
	t.Run("should say that a snapshot holds what the log gives, also when its parts have another size", func(t *testing.T) {
		w := newWorld(t, func(*world, *core.Options) {})
		out, err := w.check(t, w.client())
		is.NotError(t, err)
		is.True(t, strings.Contains(out, "replayed 9 commits\n"), out)
		is.True(t, strings.Contains(out, "holds what the log gives: 3 tables and 8 rows\n"), out)
		is.True(t, strings.Contains(out, "encodes it in another way"), out)
	})

	t.Run("should say nothing of the encoding when it is that of this version", func(t *testing.T) {
		w := newWorld(t, func(_ *world, o *core.Options) { *o = coretest.SnapshotPart(*o, 0) })
		out, err := w.check(t, w.client())
		is.NotError(t, err)
		is.True(t, !strings.Contains(out, "another way"), out)
	})

	t.Run("should take a snapshot whose parts are listed in another order, whose rows are the same", func(t *testing.T) {
		w := newWorld(t, func(_ *world, o *core.Options) { is.True(t, coretest.PlantSnapshot(o, "snapshotPartOrder", nil)) })
		_, err := w.check(t, w.client())
		is.NotError(t, err)
	})

	for _, test := range []struct {
		bug, want string
		// lacking is the field of a table that the error has for the log alone, if there is one.
		lacking string
	}{
		{"snapshotNoTable", `it lacks the table "t3"`, ""},
		{"snapshotNoIndex", `the table "t1" has the indexes`, ""},
		{"snapshotNoUnique", `the table "t1" is defined as`, "unique:"},
		{"snapshotNoDefault", `the table "t3" is defined as`, "default:"},
		{"snapshotNoForeignKey", `the table "t3" is defined as`, "foreign_keys:"},
		{"snapshotNoColumn", `the table "t2" is defined as`, ""},
		{"snapshotIntInteger", `the table "t1" is defined as`, ""},
		{"snapshotTableOrder", `table 1 in the order of their creation is "t1", and "t2" by the log`, ""},
		{"snapshotIndexOrder", `the table "t1" has the indexes`, ""},
		{"snapshotSwapped", `the table "t1" has at the key ("a") the value 3 in the column "v3", and 2 by the log`, ""},
		{"snapshotAddedNull", `the table "t3" has at the key (1) the value null in the column "v3", and 7 by the log`, ""},
		{"snapshotPartCut", `the table "t2" has a row with the key (3) where the log gives the key (2)`, ""},
		{"snapshotStale", `the table "t2" has a row with the key (1), which the log does not give`, ""},
		{"commitsMiscounted", `its header is`, ""},
	} {
		t.Run("should find the difference of a snapshot with the planted bug "+test.bug, func(t *testing.T) {
			w := newWorld(t, func(w *world, o *core.Options) { is.True(t, coretest.PlantSnapshot(o, test.bug, w.parent)) })
			_, err := w.check(t, w.client())
			is.Error(t, errDiffers, err)
			is.True(t, strings.Contains(err.Error(), test.want), err.Error())
			if test.lacking != "" {
				is.Equal(t, 1, strings.Count(err.Error(), test.lacking), err.Error())
			}
		})
	}

	for _, bug := range []string{"snapshotIndexOrder", "snapshotIntInteger", "snapshotAddedNull"} {
		t.Run("should find the planted bug "+bug+" also when the check writes its snapshots with it", func(t *testing.T) {
			w := newWorld(t, func(w *world, o *core.Options) {
				is.True(t, coretest.PlantSnapshot(o, bug, nil))
				is.True(t, coretest.PlantSnapshot(&w.options, bug, nil))
			})
			_, err := w.check(t, w.client())
			is.Error(t, errDiffers, err)
		})
	}

	t.Run("should read an object again after a failure and after damage on its way", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			w := newWorld(t, func(*world, *core.Options) {})
			client := w.client()
			seen := map[string]int{}
			_, err := w.check(t, reads(func(ctx context.Context, key string) (io.ReadCloser, store.Version, error) {
				seen[key]++
				body, version, err := client.Get(ctx, key)
				switch {
				case err != nil:
				case seen[key] == 1:
					_ = body.Close()
					err = errors.New("no answer")
				case seen[key] == 2 && !strings.Contains(key, "manifest"):
					data, readErr := io.ReadAll(body)
					is.NotError(t, errors.Join(readErr, body.Close()))
					data[len(data)/2] ^= 1
					body = io.NopCloser(bytes.NewReader(data))
				}
				return body, version, err
			}))
			is.NotError(t, err)
		})
	})

	t.Run("should fail for a manifest without a snapshot", func(t *testing.T) {
		w := newWorld(t, func(*world, *core.Options) {})
		client := w.client()
		_, err := w.check(t, reads(func(ctx context.Context, key string) (io.ReadCloser, store.Version, error) {
			body, version, err := client.Get(ctx, key)
			if err != nil || key != core.ManifestKey("db") {
				return body, version, err
			}
			data, err := io.ReadAll(body)
			is.NotError(t, errors.Join(err, body.Close()))
			man, err := format.ParseManifest(data)
			is.NotError(t, err)
			man.Snapshot = format.Name{}
			data, err = man.Marshal()
			is.NotError(t, err)
			return io.NopCloser(bytes.NewReader(data)), version, nil
		}))
		is.True(t, err != nil && err.Error() == "the manifest names no snapshot", fmt.Sprint(err))
	})
}

// opened opens an instance with an empty cache on the database under the prefix, and gives the name of the snapshot
// of what it holds, which is the checksum of all of it, and the event of its catch-up.
func opened(t *testing.T, h host.Host, s store.Store, prefix string) (_ format.Name, caughtUp []string) {
	t.Helper()
	var log bytes.Buffer
	o := coretest.SyncOff(core.Options{BusyTimeout: time.Minute, Lease: time.Minute, Logger: slog.New(slog.NewTextHandler(&log, nil))})
	d, err := core.Open(t.Context(), h, s, filepath.Join(t.TempDir(), "cache.db"), prefix, o)
	is.NotError(t, err)
	is.NotError(t, d.Wait(t.Context()))
	rd, err := d.Reader(t.Context())
	is.NotError(t, err)
	r, err := rd.Read(t.Context())
	is.NotError(t, err)
	name, err := coretest.SnapshotObjects{}.Write(t.Context(), r, 1)
	is.NotError(t, err)
	is.NotError(t, r.Close(t.Context()))
	is.NotError(t, rd.Close(t.Context()))
	// Nothing writes to the log after the close.
	is.NotError(t, d.Close(t.Context()))
	for line := range strings.Lines(log.String()) {
		if strings.Contains(line, "msg=catch_up ") {
			caughtUp = append(caughtUp, line)
		}
	}
	return name, caughtUp
}

func TestRun(t *testing.T) {
	// checked writes a log to the bucket of the options, checks it there, and requires that nothing is written and that
	// nothing is left in the directory. It then opens an instance with an empty cache, which starts from the snapshot
	// that the manifest names, and one that applies the whole log, and requires that they hold the same.
	checked := func(t *testing.T, o s3store.Options, prefix string) {
		t.Helper()
		h := host.New()
		client, err := s3store.New(t.Context(), o)
		is.NotError(t, err)
		defer func() { is.NotError(t, client.Close()) }()
		writeLog(t, h, func() store.Store { return client }, prefix, coretest.SyncOff(core.Options{BusyTimeout: time.Minute, Lease: time.Minute}))
		dir := t.TempDir()
		var b strings.Builder
		is.NotError(t, run(t.Context(), &b, o, prefix, dir, ""))
		is.True(t, strings.Contains(b.String(), "holds what the log gives: 3 tables and 8 rows\n"), b.String())
		entries, err := os.ReadDir(dir)
		is.NotError(t, err)
		is.Equal(t, 0, len(entries))

		fromSnapshot, source := opened(t, h, client, prefix)
		is.Equal(t, 1, len(source))
		is.True(t, strings.Contains(source[0], " outcome=caught_up ") && strings.Contains(source[0], " catch_up.source=snapshot ") && strings.Contains(source[0], " catch_up.commits=1 "), source[0])
		fromLog, source := opened(t, h, coretest.LogAlone(client, prefix), prefix)
		is.Equal(t, 1, len(source))
		is.True(t, strings.Contains(source[0], " outcome=caught_up ") && strings.Contains(source[0], " catch_up.source=log "), source[0])
		is.Equal(t, fromLog, fromSnapshot)
	}

	t.Run("should check a database in a bucket, and only read it", func(t *testing.T) {
		s3test.Isolate(t)
		s := s3test.NewServer(t)
		o := s3store.Options{Bucket: "bucket", Endpoint: s.URL, Region: "auto", AccessKeyID: "id", SecretAccessKey: "secret", PathStyle: true}
		checked(t, o, "p1/db")
		before := s.Requests()
		is.NotError(t, run(t.Context(), io.Discard, o, "p1/db", t.TempDir(), ""))
		for request, n := range s.Requests() {
			is.True(t, n == before[request] || strings.HasPrefix(request, "GET "), "the check sent "+request)
		}
	})

	t.Run("should check a database in a real bucket", func(t *testing.T) {
		c := s3test.Load(t)
		client, err := c.Client(t.Context())
		is.NotError(t, err)
		s3test.Isolate(t)
		checked(t, s3store.Options{
			Bucket: c.Bucket, Endpoint: c.Endpoint, Region: c.Region, AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey, PathStyle: c.PathStyle,
		}, s3test.NewPrefix(t, client, c.Bucket, "snapshotcheck")+"db")
	})

	t.Run("should fail without a bucket, and leave nothing in the directory", func(t *testing.T) {
		dir := t.TempDir()
		is.True(t, run(t.Context(), io.Discard, s3store.Options{Region: "auto"}, "db", dir, "") != nil)
		entries, err := os.ReadDir(dir)
		is.NotError(t, err)
		is.Equal(t, 0, len(entries))
	})
}
