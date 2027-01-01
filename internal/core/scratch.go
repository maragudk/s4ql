package core

import (
	"context"
	"errors"
	"io"
	"log/slog"

	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/host"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
)

// Scratch is a cache that no instance uses and that knows of no store, lease, or manifest: the log is replayed
// into it, or a snapshot is loaded, and it gives the snapshot of what it holds. It is for a check of a log and
// its snapshots. It is not safe for concurrent use.
type Scratch struct {
	// d has what a read transaction and a spool file need of an instance, and runs no task.
	d *DB
}

// OpenScratch opens the cache in the SQLite database at path, which it creates if there is none, with the
// limits and the faults of the options. SQLite does not sync it to disk, unless a test asks for that: a scratch
// cache that a crash leaves is of no use.
func OpenScratch(h host.Host, path string, options Options) (*Scratch, error) {
	options, err := options.withDefaults()
	if err != nil {
		return nil, err
	}
	if options.syncs == syncsDefault {
		options.syncs = syncsOff
	}
	options.definitions = &definitions{}
	c, err := openConn(sqlite.OpenVFS, path, options)
	if err != nil {
		return nil, openError(err)
	}
	if err := c.setUp(options.syncs == syncsOff, options.Identity); err != nil {
		err = openError(err)
		_ = c.close(errors.Is(err, ErrLocal))
		return nil, err
	}
	return &Scratch{d: &DB{host: h, options: options, bugs: options.bugs, log: slog.New(slog.DiscardHandler), done: make(chan struct{}), path: c.c.Filename(), w: c}}, nil
}

// Replay the commit object with the given name, which body gives. It must be the one after the position of the
// cache. It fails as an instance does that meets the commit object in its log, and the cache then stays as it is.
func (s *Scratch) Replay(ctx context.Context, name format.Name, body io.Reader) error {
	if _, err := replay(s.d.w, name, body, ctx.Err, s.d.bugs, nil); err != nil {
		return s.d.cacheError(ctx, "replay", err)
	}
	return s.d.checkpoint(ctx)
}

// Load the snapshot with the given name into the cache, which must be at [format.EmptyLog], with its objects from
// get. The cache is empty again after an error.
func (s *Scratch) Load(ctx context.Context, name format.Name, get func(ctx context.Context, name format.Name) (io.ReadCloser, error)) error {
	return s.d.cacheError(ctx, "load a snapshot", loadSnapshot(ctx, s.d.w, name, get))
}

// Read the state that the cache holds in a transaction, which the caller closes before the cache changes.
func (s *Scratch) Read(ctx context.Context) (*ReadTx, error) {
	d := s.d
	position, err := d.w.position()
	if err != nil {
		return nil, d.cacheError(ctx, "read", err)
	}
	if err := d.w.exec("begin"); err != nil {
		return nil, d.cacheError(ctx, "read", err)
	}
	// A load can have left the tables that it created, also after its transaction was rolled back.
	d.w.forget()
	rd := &Reader{d: d, c: d.w}
	rd.tx = &ReadTx{d: d, rd: rd, c: d.w, position: position}
	return rd.tx, nil
}

// Snapshot of the state that the cache holds, with its name. Its objects are written to nowhere.
func (s *Scratch) Snapshot(ctx context.Context) (format.Name, *s4qlpb.Snapshot, error) {
	r, err := s.Read(ctx)
	if err != nil {
		return format.Name{}, nil, err
	}
	name, head, err := r.writeSnapshot(ctx, s.d.options.snapshotPart, func(_ format.Name, _ int64, body io.ReadSeeker) error {
		_, err := io.Copy(io.Discard, body)
		return err
	})
	return name, head, errors.Join(err, r.Close(ctx))
}

// Close the cache. Its files stay.
func (s *Scratch) Close() error {
	return s.d.w.close(s.d.failedLocally)
}
