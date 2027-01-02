package bench

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	_ "github.com/mattn/go-sqlite3" // the driver sqlite3
	"go.opentelemetry.io/otel/trace"

	"maragu.dev/s4ql"
	"maragu.dev/s4ql/internal/store/s3test"
)

// The names of the engines, in the errors and the results.
const (
	nameS4QL   = "s4ql"
	nameSQLite = "SQLite"
)

// databases of one workload on both engines: a directory with the cache of s4ql and the file of
// SQLite, and the store of s4ql, whose objects can go back to a snapshot.
type databases struct {
	dir   string
	store *s3test.Server
}

// open both, which must both be closed.
func (d databases) open(ctx context.Context, provider trace.TracerProvider) (s4, lite *sql.DB, err error) {
	s4, err = s4ql.Open(ctx, s4ql.Options{
		Bucket: "bucket", Prefix: "bench", Endpoint: d.store.URL, Region: "us-east-1", AccessKeyID: "bench", SecretAccessKey: "bench", PathStyle: true,
		CacheDir: filepath.Join(d.dir, "s4ql"), TracerProvider: provider,
		// A snapshot is written in the background, beside whatever operation runs at the time.
		SnapshotCommits: -1,
	})
	if err != nil {
		return nil, nil, err
	}
	if err := s4.PingContext(ctx); err != nil {
		return nil, nil, errors.Join(fmt.Errorf("s4ql: wait until it serves: %w", err), s4.Close())
	}
	lite, err = openSQLite(ctx, filepath.Join(d.dir, "sqlite.db"))
	if err != nil {
		return nil, nil, errors.Join(err, s4.Close())
	}
	// One client runs one operation at a time, so one connection each, which keeps what was prepared.
	s4.SetMaxOpenConns(1)
	lite.SetMaxOpenConns(1)
	return s4, lite, nil
}

// openSQLite at the path, whose write transactions take the place of the writer when they begin, as
// those of s4ql do, and check its settings.
func openSQLite(ctx context.Context, path string) (*sql.DB, error) {
	name := (&url.URL{Scheme: "file", Opaque: (&url.URL{Path: path}).EscapedPath(), RawQuery: "_txlock=immediate&_foreign_keys=1&_journal_mode=WAL&_synchronous=FULL"}).String()
	db, err := sql.Open("sqlite3", name)
	if err != nil {
		return nil, fmt.Errorf("SQLite: open: %w", err)
	}
	// s4ql syncs every commit to its disk before it acknowledges it, so SQLite must too. The other
	// settings are SQLite's defaults, but for the log and the foreign keys, which s4ql enforces.
	for _, s := range []struct{ pragma, value string }{
		{"journal_mode", "wal"}, {"synchronous", "2"}, {"wal_autocheckpoint", "1000"}, {"foreign_keys", "1"}, {"page_size", "4096"}, {"cache_size", "-2000"},
		{"mmap_size", "0"}, {"fullfsync", "0"},
	} {
		var value string
		if err := db.QueryRowContext(ctx, "pragma "+s.pragma).Scan(&value); err != nil {
			return nil, errors.Join(fmt.Errorf("SQLite: pragma %v: %w", s.pragma, err), db.Close())
		}
		if value != s.value {
			return nil, errors.Join(fmt.Errorf("SQLite: pragma %v is %v, not %v", s.pragma, value, s.value), db.Close())
		}
	}
	return db, nil
}

// copyTo gives the same databases in the directory dir, which must not exist, with the same store.
// Neither engine may have the databases open.
func (d databases) copyTo(dir string) (databases, error) {
	if err := os.CopyFS(dir, os.DirFS(d.dir)); err != nil {
		return databases{}, fmt.Errorf("copy the databases: %w", err)
	}
	return databases{dir: dir, store: d.store}, nil
}
