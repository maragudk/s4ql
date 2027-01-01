package core

import (
	"context"
	"errors"
	"io"
	"log/slog"

	"go.opentelemetry.io/otel/attribute"

	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/store"
)

// snapshotStart is the snapshot from which a catch-up of an empty cache starts, and what the event of the
// catch-up says of it.
type snapshotStart struct {
	d *DB
	// name of its head, and head once it is read, with what it says in last.
	name format.Name
	head *s4qlpb.Snapshot
	last lastSnapshot
	// downloads counts the requests for its objects, and rows and parts what is loaded of it.
	downloads, rows, parts int
	// unusable is why the log takes its place, in a word, or "" while it does not.
	unusable string
	// loaded reports whether the cache holds it.
	loaded bool
}

// fetchHead of the snapshot, and check it. It reports false, without an error, for a snapshot that cannot be
// used, for which it has logged the event. It fails as [DB.fetchObject] does.
func (s *snapshotStart) fetchHead(ctx context.Context) (bool, error) {
	err := s.d.fetchObject(ctx, s.name, &s.downloads, func(body io.Reader) (err error) {
		if s.head, err = format.ReadSnapshot(body, s.name); err != nil {
			return err
		}
		s.last, err = lastSnapshotOf(s.name, s.head)
		return err
	})
	return s.usable(ctx, err)
}

// load the snapshot into the cache, whose position is then the commit of the snapshot. It reports false, without
// an error, for a snapshot that cannot be used, for which it has logged the event, and the cache is then as
// empty as it was. It tries again, as [DB.fetchAgain] does, while the cache is busy, and stops the instance for a
// failure of the cache. It requires what [DB.catchUp] does.
func (s *snapshotStart) load(ctx context.Context) (bool, error) {
	d := s.d
	l := snapshotLoad{c: d.w, name: s.name, head: s.head, tick: func() error {
		// A renewal can run between two batches.
		d.host.Yield(ctx, "core: a load of a snapshot between two batches")
		return d.stillHolds()
	}}
	l.fetch = func(ctx context.Context, name format.Name, use func(body io.Reader) error) error {
		return d.fetchObject(ctx, name, &s.downloads, use)
	}
	err := d.again(ctx, func() error {
		// The lease can be lost while the head is on its way.
		if err := d.stillHolds(); err != nil {
			return err
		}
		return d.cacheError(ctx, "load a snapshot", l.run(ctx))
	}, unusable)
	if err == nil {
		s.loaded = true
		for _, st := range s.head.GetTables() {
			s.rows += int(st.GetRows())
			s.parts += len(st.GetParts())
		}
	}
	return s.usable(ctx, err)
}

// usable reports whether the snapshot can be used after a step of it ended with err, or passes on an error that
// says nothing of the snapshot. Of one that cannot, it logs the event, and the holder of the lease takes the
// manifest as naming no usable snapshot, so that it soon writes another: see [lastSnapshot].
func (s *snapshotStart) usable(ctx context.Context, err error) (bool, error) {
	d := s.d
	last, reason := s.last, ""
	level := slog.LevelError
	switch {
	case err != nil && !unusable(err):
		return false, err
	case errors.Is(err, store.ErrNotFound):
		reason = "missing"
	case damagedObject(err):
		reason = "damaged"
	case errors.Is(err, format.ErrNewerVersion):
		// The snapshot is right, and this build is too old for it.
		reason, level = "newer_version", slog.LevelWarn
	case err != nil:
		reason = "broken"
	}
	if reason != "" {
		last = lastSnapshot{name: s.name}
	}
	d.mu.Lock()
	d.snapshots.last = last
	d.mu.Unlock()
	if reason == "" {
		return true, nil
	}
	s.unusable = reason
	object := s.name
	if part, ok := errors.AsType[*partError](err); ok {
		object = part.name
	}
	d.event(ctx, level, eventSnapshotUnusable, slog.String(attrReason, reason), slog.String(attrSnapshotName, s.name.String()), slog.String(attrSnapshotObject, object.String()), errAttr(err))
	d.spanFacts(ctx, attribute.String(attrSnapshotObject, object.String()))
	return false, nil
}

// attrs of the event of the catch-up: which of the two it started from, and the snapshot if it looked at one, also
// at one that it could not use.
func (s *snapshotStart) attrs() []slog.Attr {
	if s == nil {
		return []slog.Attr{slog.String(attrCatchUpSource, "log")}
	}
	attrs := []slog.Attr{slog.String(attrSnapshotName, s.name.String()), slog.Int(attrSnapshotDownloads, s.downloads)}
	if s.unusable != "" {
		return append(attrs, slog.String(attrCatchUpSource, "log"), slog.String(attrSnapshotUnusable, s.unusable))
	}
	attrs = append(attrs, slog.String(attrCatchUpSource, "snapshot"))
	if !s.loaded {
		return attrs
	}
	return append(attrs, slog.Int(attrSnapshotRows, s.rows), slog.Int(attrSnapshotParts, s.parts), slog.Int64(attrSnapshotBytes, s.last.size))
}

// fetchObject downloads the object of a snapshot with the given name and hands its content to use, and once more if
// the bytes do not match the name or the checksum of the store, as [DB.download] does for the name. It tries
// again, as [DB.fetchAgain] does, after any other error than one that [unusable] reports, or one of the cache that
// stops the instance, both of which it returns. It counts the downloads in downloads. Of the locks, it requires none.
func (d *DB) fetchObject(ctx context.Context, name format.Name, downloads *int, use func(body io.Reader) error) error {
	once := func() error {
		*downloads++
		return d.fetchOnce(ctx, d.snapshotKey(name), use)
	}
	return d.again(ctx, func() error {
		err := once()
		if damagedObject(err) {
			err = once()
		}
		return err
	}, func(err error) bool { return unusable(err) || d.isLocalFailure(err) })
}

// unusable reports whether err says that a snapshot can never be used, by what the store or the bytes of one of
// its objects say: the store does not have the object, it is damaged, it is malformed, it needs a newer version of
// s4ql, or it does not fit the cache. The error of a stopped instance says nothing of the snapshot, although its
// cause can be one of these, of the manifest.
func unusable(err error) bool {
	return !errors.Is(err, ErrStopped) && (errors.Is(err, store.ErrNotFound) || damagedObject(err) || errors.Is(err, format.ErrMalformed) ||
		errors.Is(err, format.ErrNewerVersion) || errors.Is(err, ErrSnapshotBroken))
}

// damagedObject reports whether err says that the bytes of an object are not those that were stored, which the format
// finds by its name, and a store may find first by its checksum.
func damagedObject(err error) bool {
	return errors.Is(err, format.ErrNameMismatch) || errors.Is(err, store.ErrChecksum)
}
