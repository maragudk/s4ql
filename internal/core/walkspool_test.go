package core_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/sqlite/faultvfs"
	"maragu.dev/s4ql/internal/store"
)

// spoolLog writes a log of six commit objects of different sizes and publishes it, and returns their
// names and their sizes, oldest first, and the state after them.
func spoolLog(t *testing.T, w *world) (names []format.Name, sizes []int64, state string) {
	t.Helper()
	l := newHandLog(t, w)
	add := func(write func(cw *format.CommitWriter)) {
		name := l.commit(write)
		data, _, ok := w.store.Object(commitKey("db", name))
		is.True(t, ok)
		names, sizes = append(names, name), append(sizes, int64(len(data)))
	}
	add(func(cw *format.CommitWriter) { is.NotError(t, cw.CreateTable(tableOf("t1", 1, "k", "v"))) })
	var rows []string
	for i, n := range []int{1, 40, 2, 30, 1} {
		add(func(cw *format.CommitWriter) {
			for j := range n {
				is.NotError(t, cw.UpsertRow("t1", []uint32{0, 1}, row(i*100+j, j)))
				rows = append(rows, fmt.Sprint(i*100+j, ",", j))
			}
		})
	}
	l.publish()
	return names, sizes, "t1(k*0,v): " + strings.Join(rows, " | ")
}

func sum(sizes []int64) int64 {
	var n int64
	for _, size := range sizes {
		n += size
	}
	return n
}

// stallStore gives the first bytes of a commit object, as many as after, and then nothing until the
// context of the download ends.
type stallStore struct {
	store.Store
	after int64
}

func (s *stallStore) Get(ctx context.Context, key string) (io.ReadCloser, store.Version, error) {
	body, version, err := s.Store.Get(ctx, key)
	if err != nil || !strings.Contains(key, "commits/") {
		return body, version, err
	}
	return struct {
		io.Reader
		io.Closer
	}{io.MultiReader(io.LimitReader(body, s.after), stalled{ctx}), body}, version, nil
}

// stalled reads nothing until its context ends.
type stalled struct{ ctx context.Context }

func (s stalled) Read([]byte) (int, error) {
	<-s.ctx.Done()
	return 0, s.ctx.Err()
}

func TestDB_catchUp_spool(t *testing.T) {
	// What the spool holds, newest first, for a limit.
	for _, test := range []struct {
		name  string
		limit func(sizes []int64) int64
		// downloads of each commit object, oldest first.
		downloads []int
		spooled   func(sizes []int64) int64
	}{
		{name: "each commit object once under the default limit", limit: func([]int64) int64 { return 0 }, downloads: []int{1, 1, 1, 1, 1, 1}, spooled: sum},
		{name: "each commit object once under a limit of exactly their bytes", limit: sum, downloads: []int{1, 1, 1, 1, 1, 1}, spooled: sum},
		{
			name:  "the oldest twice under a limit of a byte less than all of them",
			limit: func(sizes []int64) int64 { return sum(sizes) - 1 }, downloads: []int{2, 1, 1, 1, 1, 1},
			spooled: func(sizes []int64) int64 { return sum(sizes[1:]) },
		},
		{
			name:      "those that do not fit twice, and the smaller ones before and after them once",
			limit:     func(sizes []int64) int64 { return sizes[5] + sizes[3] + sizes[1] },
			downloads: []int{2, 1, 2, 1, 2, 1},
			spooled:   func(sizes []int64) int64 { return sizes[5] + sizes[3] + sizes[1] },
		},
		{name: "each twice under a limit of one byte", limit: func([]int64) int64 { return 1 }, downloads: []int{2, 2, 2, 2, 2, 2}, spooled: func([]int64) int64 { return 0 }},
	} {
		t.Run("should download "+test.name, func(t *testing.T) {
			bubble(t, func(t *testing.T, w *world) {
				names, sizes, state := spoolLog(t, w)
				s := newScriptStore(w.client())
				events := &recorder{}
				o := core.Options{CatchUpSpoolLimit: test.limit(sizes), Logger: events.logger()}
				spools := failSpools(&o)
				d := w.openOn(t, "a", s, o)
				is.NotError(t, d.Wait(t.Context()))
				is.Equal(t, state, read(t, d))
				var total int
				for i, name := range names {
					is.Equal(t, test.downloads[i], s.count("get", name.String()), fmt.Sprint("commit object ", i))
					total += test.downloads[i]
				}
				event := events.named(core.EventCatchUp)[0]
				is.Equal(t, fmt.Sprint(total), at(event, "catch_up.downloads"))
				is.Equal(t, "6", at(event, "catch_up.commits"))
				is.Equal(t, fmt.Sprint(test.spooled(sizes)), at(event, "catch_up.spooled_bytes"))
				is.Equal(t, fmt.Sprint(sum(sizes)), at(event, "commit.bytes"))
				is.Equal(t, 0, spools.left("walk"))
			})
		})
	}

	t.Run("should refuse a negative limit", func(t *testing.T) {
		w := newWorld(t)
		_, err := core.Open(t.Context(), w.host, w.client(), filepath.Join(w.dir, "a.db"), "db", core.Options{CatchUpSpoolLimit: -1})
		is.True(t, err != nil && strings.Contains(err.Error(), "the catch-up spool limit -1 is negative"), fmt.Sprint(err))
	})

	t.Run("should download a commit object again whose bytes the spool gives back changed, and apply it as it is in the log", func(t *testing.T) {
		// Each read of the file is one commit object here. The first is the oldest one.
		for damaged := range 6 {
			bubble(t, func(t *testing.T, w *world) {
				names, _, state := spoolLog(t, w)
				s := newScriptStore(w.client())
				events := &recorder{}
				o := core.Options{Logger: events.logger()}
				var n int
				failSpools(&o).damage = func(kind string) bool {
					if kind != "walk" {
						return false
					}
					n++
					return n == damaged+1
				}
				d := w.openOn(t, "a", s, o)
				is.NotError(t, d.Wait(t.Context()))
				is.Equal(t, state, read(t, d))
				is.Equal(t, 7, s.count("get", "commits/"))
				is.Equal(t, 2, s.count("get", names[damaged].String()))
				is.Equal(t, "1", at(events.named(core.EventCatchUp)[0], "catch_up.damaged"))
			})
		}
	})

	t.Run("should download a commit object twice more, and stop, when the spool and both downloads do not match its name", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			names, _, _ := spoolLog(t, w)
			s := newScriptStore(w.client())
			s.on("get", "commits/", pass, 6)
			s.on("get", "commits/", corrupt, -1)
			o := core.Options{}
			failSpools(&o).damage = func(kind string) bool { return kind == "walk" }
			d := w.openOn(t, "a", s, o)
			err := d.Wait(t.Context())
			is.Error(t, core.ErrStopped, err)
			is.Error(t, format.ErrNameMismatch, err)
			is.Equal(t, 3, s.count("get", names[0].String()))
			position, state, err := cacheDump(filepath.Join(w.dir, "a.db"))
			is.NotError(t, err)
			is.Equal(t, format.EmptyLog, position)
			is.Equal(t, "", show(state))
		})
	})

	t.Run("should stop with a local failure when a read of the spool fails, keep what it has applied, and walk only the rest after a restart", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			names, _, state := spoolLog(t, w)
			s := newScriptStore(w.client())
			o := core.Options{}
			spools := failSpools(&o)
			// The third commit object, since each is one read.
			spools.failReadAfter("walk", 2)
			d := w.openOn(t, "a", s, o)
			err := d.Wait(t.Context())
			is.Error(t, core.ErrStopped, err)
			is.Error(t, core.ErrLocal, err)
			is.Error(t, syscall.EIO, err)
			is.NotError(t, d.Close(t.Context()))
			is.Equal(t, 0, spools.left("walk"))
			position, _, err := cacheDump(filepath.Join(w.dir, "a.db"))
			is.NotError(t, err)
			is.Equal(t, names[1], position)

			again := newScriptStore(w.client())
			d = w.openOn(t, "a", again, core.Options{})
			is.NotError(t, d.Wait(t.Context()))
			is.Equal(t, state, read(t, d))
			is.Equal(t, 4, again.count("get", "commits/"))
		})
	})

	t.Run("should stop with a local failure when a write of the spool fails, before it applies anything", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			_, _, state := spoolLog(t, w)
			o := core.Options{}
			spools := failSpools(&o)
			spools.failWrite(2)
			d := w.open(t, "a", o)
			err := d.Wait(t.Context())
			is.Error(t, core.ErrStopped, err)
			is.Error(t, core.ErrLocal, err)
			is.Error(t, syscall.EIO, err)
			is.NotError(t, d.Close(t.Context()))
			is.Equal(t, 0, spools.left("walk"))
			position, _, err := cacheDump(filepath.Join(w.dir, "a.db"))
			is.NotError(t, err)
			is.Equal(t, format.EmptyLog, position)
			is.Equal(t, state, read(t, w.serve(t, "a", core.Options{})))
		})
	})

	t.Run("should stop at once when a write of the spool fails, and not wait for the rest of the download", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			l := newHandLog(t, w)
			l.commit(func(cw *format.CommitWriter) {
				is.NotError(t, cw.CreateTable(tableOf("t1", 1, "k", "v")))
				for i := range 20_000 {
					is.NotError(t, cw.UpsertRow("t1", []uint32{0, 1}, row(i, i)))
				}
			})
			l.publish()
			o := core.Options{}
			failSpools(&o).failWrite(0)
			d := w.openOn(t, "a", &stallStore{Store: w.client(), after: 200_000}, o)
			start := time.Now()
			err := d.Wait(t.Context())
			is.Error(t, core.ErrLocal, err)
			is.Error(t, syscall.EIO, err)
			is.True(t, time.Since(start) < time.Minute, fmt.Sprint(time.Since(start)))
		})
	})

	t.Run("should go on without the spool when the disk is full or a quota is used up, give back its space before it applies anything, and download each commit object again", func(t *testing.T) {
		for _, full := range []error{syscall.ENOSPC, syscall.EDQUOT} {
			bubble(t, func(t *testing.T, w *world) {
				_, _, state := spoolLog(t, w)
				s := newScriptStore(w.client())
				events := &recorder{}
				o := core.Options{Logger: events.logger()}
				spools := failSpools(&o)
				spools.writeErr = full
				spools.failWrite(2)
				// The first download after the walk finds no file of the spool.
				var left []int
				d := w.openOn(t, "a", &moveStore{Store: s, key: "commits/", at: 7, move: func() { left = append(left, spools.left("walk")) }}, o)
				is.NotError(t, d.Wait(t.Context()))
				is.Equal(t, state, read(t, d))
				is.EqualSlice(t, []int{0}, left)
				is.Equal(t, 1, spools.failures())
				is.Equal(t, 12, s.count("get", "commits/"))
				event := events.with(core.EventCatchUp, core.AttrOutcome, "caught_up")
				is.Equal(t, 1, len(event))
				is.Equal(t, "true", at(event[0], "catch_up.disk_full"))
				is.Equal(t, "0", at(event[0], "catch_up.damaged"))
			})
		}
	})

	t.Run("should give back the space of the spool when the cache finds the disk full, in a change and in a checkpoint, and go on with downloads", func(t *testing.T) {
		for _, test := range []struct {
			name  string
			files faultvfs.File
			// downloads of the six commit objects: six for the walk, and one for each that the spool
			// no longer holds.
			downloads int
		}{
			{name: "a change", files: faultvfs.WAL, downloads: 12},
			{name: "a checkpoint", files: faultvfs.MainDB, downloads: 11},
		} {
			bubble(t, func(t *testing.T, w *world) {
				_, _, state := spoolLog(t, w)
				vfs, err := faultvfs.New()
				is.NotError(t, err)
				t.Cleanup(func() { is.NotError(t, vfs.Close()) })
				events := &recorder{}
				s := newScriptStore(w.client())
				o := core.Options{Logger: events.logger()}
				o.VFS = vfs.Name()
				o.CheckpointAfter(1)
				spools := failSpools(&o)
				// The disk is full once, for the first write to the cache after the walk.
				d := w.openOn(t, "a", &moveStore{Store: s, key: "commits/", at: 6, move: func() {
					vfs.Fail(faultvfs.Fault{Ops: faultvfs.Write, Files: test.files, Times: 1, Code: 13})
				}}, o)
				is.NotError(t, d.Wait(t.Context()), test.name)
				is.Equal(t, 1, vfs.Failures(), test.name)
				is.Equal(t, state, read(t, d), test.name)
				is.Equal(t, test.downloads, s.count("get", "commits/"), test.name)
				is.Equal(t, 0, spools.left("walk"))
				event := events.with(core.EventCatchUp, core.AttrOutcome, "caught_up")
				is.Equal(t, 1, len(event))
				is.Equal(t, "true", at(event[0], "catch_up.disk_full"))
				is.Equal(t, 0, len(events.with(core.EventCheckpoint, core.AttrOutcome, "failed")), test.name)
			})
		}
	})

	t.Run("should stop with a local failure when the cache finds the disk full and the spool has no space to give back", func(t *testing.T) {
		for _, files := range []faultvfs.File{faultvfs.WAL, faultvfs.MainDB} {
			bubble(t, func(t *testing.T, w *world) {
				spoolLog(t, w)
				vfs, err := faultvfs.New()
				is.NotError(t, err)
				t.Cleanup(func() { is.NotError(t, vfs.Close()) })
				// The first failure takes the spool, and the second stops the instance.
				o := core.Options{}
				o.VFS = vfs.Name()
				o.CheckpointAfter(1)
				d := w.openOn(t, "a", &moveStore{Store: w.client(), key: "commits/", at: 6, move: func() {
					vfs.Fail(faultvfs.Fault{Ops: faultvfs.Write, Files: files, Code: 13})
				}}, o)
				err = d.Wait(t.Context())
				is.Error(t, core.ErrStopped, err)
				is.Error(t, core.ErrLocal, err)
				is.True(t, !errors.Is(err, core.ErrLogBroken))
				is.NotError(t, d.Close(t.Context()))
				vfs.Fail(faultvfs.Fault{})
			})
		}
	})

	t.Run("should keep nothing of a download of the walk that breaks off, or that is damaged on its way", func(t *testing.T) {
		for _, fault := range []what{breakOff, corrupt} {
			for i := range 6 {
				bubble(t, func(t *testing.T, w *world) {
					_, sizes, state := spoolLog(t, w)
					s := newScriptStore(w.client())
					s.on("get", "commits/", pass, i)
					s.on("get", "commits/", fault, 1)
					events := &recorder{}
					d := w.openOn(t, "a", s, core.Options{Logger: events.logger()})
					is.NotError(t, d.Wait(t.Context()))
					is.Equal(t, state, read(t, d))
					is.Equal(t, 7, s.count("get", "commits/"))
					is.Equal(t, fmt.Sprint(sum(sizes)), at(events.named(core.EventCatchUp)[0], "catch_up.spooled_bytes"))
				})
			}
		}
	})

	t.Run("should apply nothing while the chain from the head is not whole, although it holds the commit objects after the gap", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			names, _, state := spoolLog(t, w)
			s := newScriptStore(w.client())
			// The second oldest is not to be had for an hour.
			s.on("get", names[1].String(), drop, -1)
			o := core.Options{}
			spools := failSpools(&o)
			d := w.openOn(t, "a", s, o)
			time.Sleep(time.Hour)
			is.Equal(t, 1, spools.left("walk"))
			position, tables, err := cacheDump(filepath.Join(w.dir, "a.db"))
			is.NotError(t, err)
			is.Equal(t, format.EmptyLog, position)
			is.Equal(t, "", show(tables))
			is.Equal(t, 0, s.count("get", names[0].String()))

			s.clear()
			is.NotError(t, d.Wait(t.Context()))
			is.Equal(t, state, read(t, d))
			is.Equal(t, 0, spools.left("walk"))
		})
	})

	t.Run("should not apply a commit object that a failed commit left behind on the position of the cache", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			l := newHandLog(t, w)
			l.base()
			l.publish()
			is.NotError(t, w.serve(t, "a", core.Options{}).Close(t.Context()))
			base := l.head
			leftover := l.commit(func(cw *format.CommitWriter) {
				is.NotError(t, cw.UpsertRow("t1", []uint32{0, 1}, row(9, 90)))
			})
			l.head = base
			l.commit(func(cw *format.CommitWriter) {
				is.NotError(t, cw.UpsertRow("t1", []uint32{0, 1}, row(3, 30)))
			})
			l.publish()
			s := newScriptStore(w.client())
			d := w.openOn(t, "a", s, core.Options{})
			is.NotError(t, d.Wait(t.Context()))
			is.Equal(t, "t1(k*0,v): 1,10 | 2,20 | 3,30\nt2(a*0,b*1,c): 1,1,100", read(t, d))
			is.Equal(t, 0, s.count("get", leftover.String()))
		})
	})

	t.Run("should close the spool when the instance is closed in the middle of the walk", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			names, _, state := spoolLog(t, w)
			s := newScriptStore(w.client())
			s.on("get", names[0].String(), hang, -1)
			o := core.Options{}
			spools := failSpools(&o)
			d := w.openOn(t, "a", s, o)
			time.Sleep(time.Second)
			is.Equal(t, 1, spools.left("walk"))
			is.NotError(t, d.Close(t.Context()))
			is.Equal(t, 0, spools.left("walk"))
			is.Equal(t, state, read(t, w.serve(t, "a", core.Options{})))
		})
	})
}
