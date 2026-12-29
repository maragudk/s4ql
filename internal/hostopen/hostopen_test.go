package hostopen_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql"
	"maragu.dev/s4ql/internal/host"
	"maragu.dev/s4ql/internal/hostopen"
	"maragu.dev/s4ql/internal/store/s3test"
)

// standing is the production host with a wall clock that stands at a time.
type standing struct {
	host.Host
	at time.Time
}

func (h standing) Wall() time.Time {
	return h.at
}

func TestOpen(t *testing.T) {
	t.Run("should open the database of the options on the host, whose wall clock strftime reads", func(t *testing.T) {
		s3test.Isolate(t)
		s3 := s3test.NewServer(t)
		at := time.Date(2001, 2, 3, 4, 5, 6, 789_999_999, time.UTC)
		db, err := hostopen.Open(t.Context(), standing{Host: host.New(), at: at}, nil, s4ql.Options{
			Bucket: "bucket", Prefix: "db", Endpoint: s3.URL, Region: "us-east-1", AccessKeyID: "test", SecretAccessKey: "test",
			PathStyle: true, CacheDir: t.TempDir(), CloseTimeout: time.Minute,
		})
		is.NotError(t, err)
		defer func() { is.NotError(t, db.Close()) }()
		is.NotError(t, db.PingContext(t.Context()))

		var now string
		is.NotError(t, db.QueryRowContext(t.Context(), "select strftime('%Y-%m-%dT%H:%M:%fZ')").Scan(&now))
		is.Equal(t, "2001-02-03T04:05:06.789Z", now)
	})

	t.Run("should give each row that one statement changes its own bytes of the production host's randomblob", func(t *testing.T) {
		s3test.Isolate(t)
		s3 := s3test.NewServer(t)
		db, err := hostopen.Open(t.Context(), host.New(), nil, s4ql.Options{
			Bucket: "bucket", Prefix: "db", Endpoint: s3.URL, Region: "us-east-1", AccessKeyID: "test", SecretAccessKey: "test",
			PathStyle: true, CacheDir: t.TempDir(), CloseTimeout: time.Minute,
		})
		is.NotError(t, err)
		defer func() { is.NotError(t, db.Close()) }()
		is.NotError(t, db.PingContext(t.Context()))
		for _, src := range []string{
			"create table goqite (id text primary key, n int not null) strict, without rowid",
			"insert into goqite (id, n) values ('1', 1)",
			"insert into goqite (id, n) values ('2', 2)",
			"update goqite set id = 'm_' || lower(hex(randomblob(16)))",
		} {
			_, err := db.ExecContext(t.Context(), src)
			is.NotError(t, err, src)
		}
		var a, b string
		is.NotError(t, db.QueryRowContext(t.Context(), "select id from goqite where n = 1 order by id").Scan(&a))
		is.NotError(t, db.QueryRowContext(t.Context(), "select id from goqite where n = 2 order by id").Scan(&b))
		is.Equal(t, 34, len(a))
		is.True(t, strings.HasPrefix(a, "m_") && strings.HasPrefix(b, "m_") && a != b, a+" "+b)
	})

	t.Run("should fail for options of another type than s4ql's", func(t *testing.T) {
		_, err := hostopen.Open(t.Context(), host.New(), nil, &s4ql.Options{})
		is.Equal(t, "s4ql: open: options of type *s4ql.Options", err.Error())
	})
}

func TestSet(t *testing.T) {
	t.Run("should panic when called again", func(t *testing.T) {
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			hostopen.Set(func(context.Context, host.Host, *uint64, any) (*sql.DB, error) {
				return nil, nil
			})
		}()
		is.Equal(t, "hostopen: set again", recovered)
	})
}
