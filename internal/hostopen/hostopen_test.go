package hostopen_test

import (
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
		db, err := hostopen.Open(t.Context(), standing{Host: host.New(), at: at}, s4ql.Options{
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

	t.Run("should fail for options of another type than s4ql's", func(t *testing.T) {
		_, err := hostopen.Open(t.Context(), host.New(), &s4ql.Options{})
		is.Equal(t, "s4ql: open: options of type *s4ql.Options", err.Error())
	})
}
