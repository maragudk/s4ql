package core

import (
	"context"
	"log/slog"
	"path/filepath"
	"sync/atomic"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sim"
	"maragu.dev/s4ql/internal/store/simstore"
)

func TestSnapshotWork_write(t *testing.T) {
	// Nothing outside the package can stop the instance for certain between the read transaction and the header. The
	// event of the snapshot has the number.
	t.Run("should count no commits since the snapshot before when the instance stops before the header is read", func(t *testing.T) {
		h := sim.NewFree(sim.Buggify{})
		d, err := Open(t.Context(), h, simstore.New(h, simstore.Options{}).Client("a", nil), filepath.Join(t.TempDir(), "a.db"), "db", Options{})
		is.NotError(t, err)
		is.NotError(t, d.Wait(t.Context()))
		tx, err := d.Begin(t.Context())
		is.NotError(t, err)
		is.NotError(t, tx.CreateTable(t.Context(), s4qlpb.CreateTable_builder{Table: new("t1"), PrimaryKey: []uint32{0},
			Columns: []*s4qlpb.Column{s4qlpb.Column_builder{Name: new("k"), Type: new(s4qlpb.Type_TYPE_INT)}.Build()}}.Build()))
		is.NotError(t, tx.Commit(t.Context()))
		reader, err := d.Reader(t.Context())
		is.NotError(t, err)
		r, err := reader.Read(t.Context())
		is.NotError(t, err)
		is.NotError(t, d.Close(t.Context()))

		w := &snapshotWork{d: d, base: lastSnapshot{commits: 5}}
		is.Error(t, ErrStopped, w.write(t.Context(), r))
		is.Equal(t, int64(0), w.since)
		is.NotError(t, reader.Close(t.Context()))
	})
}

func TestSnapshotWork_begin(t *testing.T) {
	t.Run("should ask the store for nothing when the instance has stopped before the snapshot begins", func(t *testing.T) {
		h := sim.NewFree(sim.Buggify{})
		d, err := Open(t.Context(), h, simstore.New(h, simstore.Options{}).Client("a", nil), filepath.Join(t.TempDir(), "a.db"), "db", Options{})
		is.NotError(t, err)
		is.NotError(t, d.Wait(t.Context()))
		is.NotError(t, d.Close(t.Context()))

		// The head of the snapshot that the manifest names is not known, so the task would fetch it.
		d.snapshots.named = format.Name{1}
		w := &snapshotWork{d: d}
		_, _, _, err = w.begin(t.Context(), nil)
		is.Error(t, ErrStopped, err)
		is.Equal(t, 0, w.attempts)
	})
}

// lateHandler counts the events that it is given, and refuses the next level that it is asked about once refuse is set.
type lateHandler struct {
	refuse atomic.Bool
	events atomic.Int64
}

func (h *lateHandler) Enabled(context.Context, slog.Level) bool { return !h.refuse.Swap(false) }

func (h *lateHandler) Handle(context.Context, slog.Record) error {
	h.events.Add(1)
	return nil
}

func (h *lateHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *lateHandler) WithGroup(string) slog.Handler { return h }

func TestSnapshotWork_finish(t *testing.T) {
	t.Run("should log no event when the logger takes its level only after it was asked", func(t *testing.T) {
		h := sim.NewFree(sim.Buggify{})
		handler := &lateHandler{}
		d, err := Open(t.Context(), h, simstore.New(h, simstore.Options{}).Client("a", nil), filepath.Join(t.TempDir(), "a.db"), "db", Options{Logger: slog.New(handler)})
		is.NotError(t, err)
		is.NotError(t, d.Wait(t.Context()))
		is.NotError(t, d.Close(t.Context()))

		clock := d.stopwatch()
		before := handler.events.Load()
		handler.refuse.Store(true)
		(&snapshotWork{d: d}).finish(t.Context(), &clock, nil, nil, nil)
		is.Equal(t, before, handler.events.Load())
		(&snapshotWork{d: d}).finish(t.Context(), &clock, nil, nil, nil)
		is.Equal(t, before+1, handler.events.Load())
	})
}
