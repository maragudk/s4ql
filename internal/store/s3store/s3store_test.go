package s3store_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/metrics"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/host"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/store"
	"maragu.dev/s4ql/internal/store/s3store"
	"maragu.dev/s4ql/internal/store/s3test"
	"maragu.dev/s4ql/internal/store/storetest"
)

// isUnknown reports whether err is the error of a write whose outcome is unknown: it is none of the
// errors that mean that a write was not applied.
func isUnknown(err error) bool {
	if err == nil {
		return false
	}
	for _, r := range []error{store.ErrNotFound, store.ErrExists, store.ErrChanged, store.ErrChecksum, store.ErrTooLarge} {
		if errors.Is(err, r) {
			return false
		}
	}
	return true
}

func sum(data string) *store.Checksum {
	return new(sha256.Sum256([]byte(data)))
}

func TestClient_answers(t *testing.T) {
	type answer struct {
		status int
		code   string
	}
	tests := []struct {
		name   string
		answer answer
		create error
		swap   error
	}{
		{name: "412 PreconditionFailed", answer: answer{412, "PreconditionFailed"}, create: store.ErrExists, swap: store.ErrChanged},
		{name: "409 ConditionalRequestConflict", answer: answer{409, "ConditionalRequestConflict"}, swap: store.ErrChanged},
		{name: "404 NoSuchKey", answer: answer{404, "NoSuchKey"}, swap: store.ErrNotFound},
		{name: "400 BadDigest", answer: answer{400, "BadDigest"}, create: store.ErrChecksum, swap: store.ErrChecksum},
		{name: "400 XAmzContentSHA256Mismatch", answer: answer{400, "XAmzContentSHA256Mismatch"}, create: store.ErrChecksum, swap: store.ErrChecksum},
		{name: "400 EntityTooLarge", answer: answer{400, "EntityTooLarge"}, create: store.ErrTooLarge, swap: store.ErrTooLarge},
		// Without a body, the SDK takes the code from the status, and a 412 is still a refusal.
		{name: "412 without a body", answer: answer{412, ""}, create: store.ErrExists, swap: store.ErrChanged},
		{name: "412 with another code", answer: answer{412, "SomethingElse"}},
		{name: "500 BadDigest", answer: answer{500, "BadDigest"}},
		{name: "404 without a body", answer: answer{404, ""}},
		{name: "409 OperationAborted", answer: answer{409, "OperationAborted"}},
		{name: "404 NoSuchBucket", answer: answer{404, "NoSuchBucket"}},
		{name: "400 InvalidArgument", answer: answer{400, "InvalidArgument"}},
		{name: "403 AccessDenied", answer: answer{403, "AccessDenied"}},
		{name: "500 InternalError", answer: answer{500, "InternalError"}},
		{name: "503 SlowDown", answer: answer{503, "SlowDown"}},
		{name: "429 TooManyRequests", answer: answer{429, "TooManyRequests"}},
		{name: "307 TemporaryRedirect", answer: answer{307, "TemporaryRedirect"}},
	}

	for _, test := range tests {
		for _, op := range []string{"create", "swap"} {
			want := test.create
			if op == "swap" {
				want = test.swap
			}
			name := fmt.Sprintf("should report %v on a %v as an unknown outcome", test.name, op)
			if want != nil {
				name = fmt.Sprintf("should report %v on a %v as %v", test.name, op, want)
			}
			t.Run(name, func(t *testing.T) {
				f := newFake(t)
				f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
					if r.Method != http.MethodPut {
						return false
					}
					if test.answer.status == 307 {
						w.Header().Set("Location", f.URL+"/bucket/elsewhere")
					}
					s3test.Fail(w, test.answer.status, test.answer.code)
					return true
				})
				c := f.client(t)
				var err error
				if op == "create" {
					_, err = c.Create(t.Context(), "k", strings.NewReader("data"), sum("data"))
				} else {
					_, err = c.Swap(t.Context(), "k", `"v"`, strings.NewReader("data"), sum("data"))
				}
				if want != nil {
					is.True(t, errors.Is(err, want), fmt.Sprint(err))
				} else {
					is.True(t, isUnknown(err), fmt.Sprint(err))
				}
				is.Equal(t, 1, f.Count(http.MethodPut, "k"))
			})
		}
	}

	t.Run("should not follow a redirect of a write, also of empty content", func(t *testing.T) {
		f := newFake(t)
		f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
			if f.Key(r) != "k" {
				return false
			}
			w.Header().Set("Location", f.URL+"/bucket/elsewhere")
			s3test.Fail(w, http.StatusTemporaryRedirect, "TemporaryRedirect")
			return true
		})
		_, err := f.client(t).Create(t.Context(), "k", strings.NewReader(""), nil)
		is.True(t, isUnknown(err), fmt.Sprint(err))
		is.Equal(t, 1, f.Count(http.MethodPut, "k"))
		is.Equal(t, 0, f.Count(http.MethodPut, "elsewhere"))
	})

	t.Run("should report a success without an ETag as an unknown outcome", func(t *testing.T) {
		f := newFake(t)
		f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusOK)
			return true
		})
		_, err := f.client(t).Create(t.Context(), "k", strings.NewReader("data"), nil)
		is.True(t, isUnknown(err), fmt.Sprint(err))
	})

	t.Run("should send a write once also when the environment asks the SDK for retries", func(t *testing.T) {
		t.Setenv("AWS_MAX_ATTEMPTS", "5")
		t.Setenv("AWS_RETRY_MODE", "adaptive")
		f := newFake(t)
		f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
			s3test.Fail(w, http.StatusServiceUnavailable, "SlowDown")
			return true
		})
		c := f.client(t)
		_, err := c.Create(t.Context(), "k", strings.NewReader("data"), nil)
		is.True(t, isUnknown(err), fmt.Sprint(err))
		is.Equal(t, 1, f.Count(http.MethodPut, "k"))
		_, _, err = c.Get(t.Context(), "k")
		is.True(t, err != nil)
		is.Equal(t, 1, f.Count(http.MethodGet, "k"))
	})

	t.Run("should fail a read where no object is with ErrNotFound, and other answers with other errors", func(t *testing.T) {
		f := newFake(t)
		f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
			switch f.Key(r) {
			case "no-bucket":
				s3test.Fail(w, http.StatusNotFound, "NoSuchBucket")
			case "denied":
				s3test.Fail(w, http.StatusForbidden, "AccessDenied")
			case "broken":
				s3test.Fail(w, http.StatusInternalServerError, "InternalError")
			case "no-etag":
				w.Header().Set("Content-Length", "4")
				_, _ = w.Write([]byte("data"))
			case "no-length":
				// Flushed before the content, so that the answer is chunked, without a length.
				w.Header().Set("ETag", `"v"`)
				_ = http.NewResponseController(w).Flush()
				_, _ = w.Write([]byte("data"))
			default:
				return false
			}
			return true
		})
		c := f.client(t)
		_, _, err := c.Get(t.Context(), "missing")
		is.True(t, errors.Is(err, store.ErrNotFound), fmt.Sprint(err))
		for _, k := range []string{"no-bucket", "denied", "broken", "no-etag", "no-length"} {
			_, _, err := c.Get(t.Context(), k)
			is.True(t, err != nil && !errors.Is(err, store.ErrNotFound), k, fmt.Sprint(err))
		}
	})
}

// TestClient_conformanceOnFake runs the conformance suite against the fake, so that what the
// suite checks, such as that a swap is conditional, is checked without a real bucket too.
func TestClient_conformanceOnFake(t *testing.T) {
	storetest.Test(t, func(t *testing.T, f func(t *testing.T, ctx context.Context, env storetest.Env)) {
		c := newFake(t).client(t)
		f(t, t.Context(), storetest.Env{Host: host.New(), Client: func(string) store.Store { return c }})
	})
}

func TestClient_connections(t *testing.T) {
	t.Run("should report a create as an unknown outcome when the connection is cut after the store applied it, and send it once", func(t *testing.T) {
		f := newFake(t)
		c := f.client(t)
		// A read first, so that the write goes out on a connection that is reused, where net/http
		// would send a request again if it could.
		_, _, _ = c.Get(t.Context(), "warm")
		f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != http.MethodPut {
				return false
			}
			data, _ := io.ReadAll(r.Body)
			f.Put(f.Key(r), data)
			s3test.Cut(w)
			return true
		})
		_, err := c.Create(t.Context(), "k", strings.NewReader("data"), sum("data"))
		is.True(t, isUnknown(err), fmt.Sprint(err))
		is.Equal(t, 1, f.Count(http.MethodPut, "k"))
		_, ok := f.Object("k")
		is.True(t, ok)
	})

	t.Run("should report a swap as an unknown outcome when the connection is cut after the store applied it, and send it once", func(t *testing.T) {
		f := newFake(t)
		c := f.client(t)
		v := store.Version(f.Put("k", []byte("one")))
		_, _, _ = c.Get(t.Context(), "warm")
		f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != http.MethodPut {
				return false
			}
			data, _ := io.ReadAll(r.Body)
			f.Put(f.Key(r), data)
			s3test.Cut(w)
			return true
		})
		_, err := c.Swap(t.Context(), "k", v, strings.NewReader("two"), sum("two"))
		is.True(t, isUnknown(err), fmt.Sprint(err))
		is.Equal(t, 1, f.Count(http.MethodPut, "k"))
		o, _ := f.Object("k")
		is.Equal(t, "two", string(o.Data))
	})

	t.Run("should report a write as an unknown outcome when the connection is cut before the store read it", func(t *testing.T) {
		f := newFake(t)
		c := f.client(t)
		_, _, _ = c.Get(t.Context(), "warm")
		f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != http.MethodPut {
				return false
			}
			s3test.Cut(w)
			return true
		})
		_, err := c.Create(t.Context(), "k", strings.NewReader("data"), sum("data"))
		is.True(t, isUnknown(err), fmt.Sprint(err))
		is.Equal(t, 1, f.Count(http.MethodPut, "k"))
		_, ok := f.Object("k")
		is.True(t, !ok)
	})

	t.Run("should let net/http send a read again on a reused connection, and count both attempts, which shows that the writes above would see it", func(t *testing.T) {
		f := newFake(t)
		e := &events{}
		c := f.client(t, func(o *s3store.Options) { o.Logger = slog.New(e) })
		f.Put("k", []byte("data"))
		_, _, _ = c.Get(t.Context(), "warm")
		var cuts atomic.Int32
		f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
			if f.Key(r) == "k" && cuts.Add(1) == 1 {
				s3test.Cut(w)
				return true
			}
			return false
		})
		body, _, err := c.Get(t.Context(), "k")
		is.NotError(t, err)
		data, err := io.ReadAll(body)
		is.NotError(t, err)
		is.NotError(t, body.Close())
		is.Equal(t, "data", string(data))
		is.Equal(t, 2, f.Count(http.MethodGet, "k"))
		_, attrs := e.last()
		is.Equal(t, "2", attrs["attempts"])
	})

	t.Run("should count only the request to the store as an attempt, and not a request for credentials", func(t *testing.T) {
		isolate(t)
		var requests atomic.Int32
		creds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			_, _ = fmt.Fprint(w, `{"AccessKeyId":"a","SecretAccessKey":"s","Token":"t","Expiration":"2099-01-01T00:00:00Z"}`)
		}))
		defer creds.Close()
		t.Setenv("AWS_ACCESS_KEY_ID", "")
		t.Setenv("AWS_SECRET_ACCESS_KEY", "")
		t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", creds.URL+"/credentials")
		f := newFake(t)
		f.Put("k", []byte("data"))
		e := &events{}
		c, err := s3store.New(t.Context(), s3store.Options{
			Bucket: "bucket", Endpoint: f.URL, Region: "us-east-1", PathStyle: true, RootCAs: f.CertPool(), Logger: slog.New(e),
		})
		is.NotError(t, err)
		_, err = c.Create(t.Context(), "k", strings.NewReader("data"), nil)
		is.True(t, errors.Is(err, store.ErrExists), fmt.Sprint(err))
		is.Equal(t, int32(1), requests.Load(), "no request for credentials")
		_, attrs := e.last()
		is.Equal(t, "1", attrs["attempts"])
	})

	t.Run("should not wrap an error of the content in the error of a write whose outcome is unknown", func(t *testing.T) {
		f := newFake(t)
		c := f.client(t)
		for i, sentinel := range []error{store.ErrNotFound, store.ErrExists, store.ErrChanged, store.ErrChecksum, store.ErrTooLarge} {
			content := &failing{r: strings.NewReader("data"), err: fmt.Errorf("a broken disk: %w", sentinel)}
			_, err := c.Create(t.Context(), fmt.Sprint("k", i), content, nil)
			is.True(t, isUnknown(err), fmt.Sprint(err))
			is.True(t, strings.Contains(err.Error(), "a broken disk"), fmt.Sprint(err))
		}
	})

	t.Run("should wrap the error of a context that ended in the error of a write whose outcome is unknown", func(t *testing.T) {
		f := newFake(t)
		c := f.client(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := c.Create(ctx, "k", strings.NewReader("data"), nil)
		is.True(t, isUnknown(err) && errors.Is(err, context.Canceled), fmt.Sprint(err))
	})

	t.Run("should fail a read whose content ends before its length", func(t *testing.T) {
		f := newFake(t)
		f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
			w.Header().Set("ETag", `"v"`)
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte("only half of it"))
			_ = http.NewResponseController(w).Flush()
			s3test.Cut(w)
			return true
		})
		body, _, err := f.client(t).Get(t.Context(), "k")
		is.NotError(t, err)
		_, err = io.ReadAll(body)
		_ = body.Close()
		is.True(t, errors.Is(err, io.ErrUnexpectedEOF), fmt.Sprint(err))
	})

	t.Run("should fail a read whose content does not match the checksum that the store holds", func(t *testing.T) {
		f := newFake(t)
		f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
			w.Header().Set("ETag", `"v"`)
			w.Header().Set("Content-Length", "4")
			w.Header().Set("x-amz-checksum-sha256", base64.StdEncoding.EncodeToString(sum("other")[:]))
			w.Header().Set("x-amz-checksum-type", "FULL_OBJECT")
			_, _ = w.Write([]byte("data"))
			return true
		})
		body, _, err := f.client(t).Get(t.Context(), "k")
		is.NotError(t, err)
		_, err = io.ReadAll(body)
		_ = body.Close()
		is.Error(t, store.ErrChecksum, err)
	})

	t.Run("should end a write and a read whose answer is slow when the context ends", func(t *testing.T) {
		f := newFake(t)
		release := make(chan struct{})
		defer close(release)
		f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
			if f.Key(r) == "slow-body" {
				w.Header().Set("ETag", `"v"`)
				w.Header().Set("Content-Length", "100")
				_, _ = w.Write([]byte("part"))
				_ = http.NewResponseController(w).Flush()
			}
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return true
		})
		c := f.client(t)

		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		_, err := c.Create(ctx, "k", strings.NewReader("data"), sum("data"))
		is.True(t, isUnknown(err) && errors.Is(err, context.DeadlineExceeded), fmt.Sprint(err))

		ctx, cancel = context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		_, _, err = c.Get(ctx, "k")
		is.True(t, errors.Is(err, context.DeadlineExceeded), fmt.Sprint(err))

		// The context ends only once the answer is there, while its content is read.
		ctx, cancel = context.WithCancel(t.Context())
		defer cancel()
		body, _, err := c.Get(ctx, "slow-body")
		is.NotError(t, err)
		time.AfterFunc(50*time.Millisecond, cancel)
		_, err = io.ReadAll(body)
		_ = body.Close()
		is.True(t, errors.Is(err, context.Canceled), fmt.Sprint(err))
	})

	t.Run("should not wrap the cause of a context that ended in the error of a read or a write, before the request and while it is answered", func(t *testing.T) {
		// The cause is one that matches every error that means "not applied", as an error of the
		// caller's that wraps them would.
		cause := fmt.Errorf("another goroutine: %w, %w, %w, %w, %w", store.ErrNotFound, store.ErrExists, store.ErrChanged, store.ErrChecksum, store.ErrTooLarge)
		check := func(t *testing.T, op string, err error) {
			t.Helper()
			is.True(t, err != nil, op+": no error")
			is.True(t, errors.Is(err, context.Canceled), op+": "+fmt.Sprint(err))
			is.True(t, !errors.Is(err, cause), op+": the error wraps the cause: "+fmt.Sprint(err))
			is.True(t, !strings.Contains(err.Error(), "another goroutine"), op+": the text holds the cause: "+fmt.Sprint(err))
		}

		f := newFake(t)
		f.Put("k", []byte("data"))
		arrived := make(chan struct{}, 1)
		release := make(chan struct{})
		defer close(release)
		f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
			if !strings.HasPrefix(f.Key(r), "slow") {
				return false
			}
			if f.Key(r) == "slow-body" {
				w.Header().Set("ETag", `"v"`)
				w.Header().Set("Content-Length", "100")
				_, _ = w.Write([]byte("part"))
				_ = http.NewResponseController(w).Flush()
			}
			arrived <- struct{}{}
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return true
		})
		c := f.client(t)
		_, v, err := c.Get(t.Context(), "k")
		is.NotError(t, err)

		ended, cancel := context.WithCancelCause(t.Context())
		cancel(cause)
		_, _, err = c.Get(ended, "k")
		check(t, "a get after the end", err)
		_, err = c.Create(ended, "new", strings.NewReader("data"), nil)
		check(t, "a create after the end", err)
		_, err = c.Swap(ended, "k", v, strings.NewReader("data"), nil)
		check(t, "a swap after the end", err)

		for _, op := range []string{"get", "create", "swap"} {
			ctx, cancel := context.WithCancelCause(t.Context())
			go func() {
				<-arrived
				cancel(cause)
			}()
			switch op {
			case "get":
				_, _, err = c.Get(ctx, "slow")
			case "create":
				_, err = c.Create(ctx, "slow", strings.NewReader("data"), nil)
			case "swap":
				_, err = c.Swap(ctx, "slow", v, strings.NewReader("data"), nil)
			}
			check(t, "a "+op+" while it is answered", err)
		}

		ctx, cancel := context.WithCancelCause(t.Context())
		body, _, err := c.Get(ctx, "slow-body")
		is.NotError(t, err)
		<-arrived
		cancel(cause)
		_, err = io.ReadAll(body)
		_ = body.Close()
		check(t, "a read of the content", err)
	})
}

// failing content, which fails with err before delivering the bytes of r.
type failing struct {
	r   io.ReadSeeker
	err error
}

func (f *failing) Read([]byte) (int, error) {
	return 0, f.err
}

func (f *failing) Seek(offset int64, whence int) (int64, error) {
	return f.r.Seek(offset, whence)
}

// watched content of a write, which records a read or seek that starts after the test marks the
// write as returned, and how many reads are in progress.
type watched struct {
	r        io.ReadSeeker
	returned atomic.Bool
	late     atomic.Int32
	reading  atomic.Int32
	delay    time.Duration
}

func (w *watched) Read(p []byte) (int, error) {
	w.reading.Add(1)
	defer w.reading.Add(-1)
	if w.returned.Load() {
		w.late.Add(1)
	}
	time.Sleep(w.delay)
	return w.r.Read(p)
}

func (w *watched) Seek(offset int64, whence int) (int64, error) {
	if w.returned.Load() {
		w.late.Add(1)
	}
	return w.r.Seek(offset, whence)
}

// counted counts the bytes that are read of it.
type counted struct {
	io.ReadSeeker
	read atomic.Int64
}

func (c *counted) Read(p []byte) (int, error) {
	n, err := c.ReadSeeker.Read(p)
	c.read.Add(int64(n))
	return n, err
}

func TestClient_content(t *testing.T) {
	t.Run("should read the content of a write only as fast as the store takes it", func(t *testing.T) {
		// The buffers of a connection hold some mebibytes at the most, so most of the content is still to be read when the store has taken a byte of it.
		const size = 64 << 20
		f := newFake(t)
		content := &counted{ReadSeeker: &sized{size: size}}
		var early atomic.Int64
		f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
			if _, err := io.ReadFull(r.Body, make([]byte, 1)); err != nil {
				panic(err)
			}
			early.Store(content.read.Load())
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("ETag", `"v"`)
			return true
		})
		hash := sha256.New()
		_, _ = io.Copy(hash, &sized{size: size})
		sum := store.Checksum(hash.Sum(nil))
		_, err := f.client(t).Create(t.Context(), "k", content, &sum)
		is.NotError(t, err)
		is.True(t, early.Load() < size/2, fmt.Sprint(early.Load(), " bytes were read when the store had taken one"))
		is.Equal(t, int64(size), content.read.Load())
	})

	t.Run("should not read the content after a write has returned, also when the store answered before it read the content", func(t *testing.T) {
		// net/http alone would read on here, and the SDK closes the body after the call, as the
		// guard of the client does too, so this shows the two together.
		f := newFake(t)
		held := make(chan struct{})
		release := sync.OnceFunc(func() { close(held) })
		hijacked := make(chan net.Conn, 1)
		t.Cleanup(func() {
			release()
			select {
			case conn := <-hijacked:
				_ = conn.Close()
			default:
			}
		})
		f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
			// The answer comes before the body is read, and the connection stays open without
			// reading it, so that the transport goes on sending the body after the answer. When the
			// write has returned, the store reads all that comes, so that a transport that goes on
			// reading the content is not held up by a full buffer of the connection, until the
			// transport or the test closes the connection.
			conn, buf, err := http.NewResponseController(w).Hijack()
			if err != nil {
				panic(err)
			}
			hijacked <- conn
			const xml = `<?xml version="1.0" encoding="UTF-8"?><Error><Code>PreconditionFailed</Code></Error>`
			_, _ = fmt.Fprintf(buf, "HTTP/1.1 412 Precondition Failed\r\nContent-Type: application/xml\r\nContent-Length: %v\r\n\r\n%v", len(xml), xml)
			_ = buf.Flush()
			<-held
			_, _ = io.Copy(io.Discard, conn)
			_ = conn.Close()
			return true
		})
		c := f.client(t)
		// Below the size at which the SDK asks for 100-continue, so that the body is sent at once,
		// and slow to read, so that the answer comes while it is being sent.
		content := &watched{r: bytes.NewReader(make([]byte, 2<<20-1)), delay: time.Millisecond}
		// net/http calls WroteRequest when it has written the request with its body, or has given up
		// on that, and never reads the body after it. So once it has been called, no read of the
		// content can come any more, and the test need not wait for one.
		wrote := make(chan struct{})
		ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
			WroteRequest: func(httptrace.WroteRequestInfo) { close(wrote) },
		})
		// The client sends a write once, so WroteRequest is called once, and a second call would
		// panic on the closed channel.
		_, err := c.Create(ctx, "k", content, nil)
		reading := content.reading.Load()
		content.returned.Store(true)
		is.True(t, errors.Is(err, store.ErrExists), fmt.Sprint(err))
		is.Equal(t, int32(0), reading, "a read of the content was in progress when the write returned")
		// The store now reads what comes, so that a transport that would go on reading the content
		// can, and the transport ends the request, by sending the rest of the content or by failing
		// to read it.
		release()
		<-wrote
		is.Equal(t, int32(0), content.late.Load(), "the content was read after the write returned")
	})

	t.Run("should refuse content larger than one PutObject takes without sending anything", func(t *testing.T) {
		f := newFake(t)
		_, err := f.client(t).Create(t.Context(), "k", &sized{size: s3store.MaxSize + 1}, nil)
		is.True(t, errors.Is(err, store.ErrTooLarge), fmt.Sprint(err))
		is.Equal(t, 0, f.Count(http.MethodPut, "k"))
	})

	t.Run("should refuse content whose offset is past its end without sending anything", func(t *testing.T) {
		f := newFake(t)
		r := strings.NewReader("data")
		_, err := r.Seek(10, io.SeekStart)
		is.NotError(t, err)
		_, err = f.client(t).Create(t.Context(), "k", r, nil)
		is.True(t, err != nil)
		is.Equal(t, 0, f.Count(http.MethodPut, "k"))
	})

	t.Run("should write and read a large object with a small heap", func(t *testing.T) {
		const size = 64 << 20
		f := newFake(t)
		var got atomic.Int64
		f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
			switch r.Method {
			case http.MethodPut:
				n, _ := io.Copy(io.Discard, r.Body)
				got.Store(n)
				w.Header().Set("ETag", `"v"`)
			case http.MethodGet:
				w.Header().Set("ETag", `"v"`)
				w.Header().Set("Content-Length", fmt.Sprint(size))
				_, _ = io.Copy(w, &sized{size: size})
			}
			return true
		})
		c := f.client(t)
		hash := sha256.New()
		_, _ = io.Copy(hash, &sized{size: size})
		checksum := store.Checksum(hash.Sum(nil))

		peak := watchHeap(t)
		_, err := c.Create(t.Context(), "k", &sized{size: size}, &checksum)
		is.NotError(t, err)
		is.Equal(t, int64(size), got.Load())
		body, _, err := c.Get(t.Context(), "k")
		is.NotError(t, err)
		n, err := io.Copy(io.Discard, body)
		is.NotError(t, err)
		is.NotError(t, body.Close())
		is.Equal(t, int64(size), n)
		used := peak()
		t.Logf("%v KiB more on the heap at its peak, for %v MiB up and down", used>>10, size>>20)
		is.True(t, used < size/16, fmt.Sprint(used>>20, " MiB more on the heap at its peak"))
	})
}

// watchHeap samples the bytes of live objects on the heap until the returned function is called,
// which returns by how much the highest sample was above the first.
func watchHeap(t *testing.T) func() uint64 {
	t.Helper()
	sample := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	heap := func() uint64 {
		metrics.Read(sample)
		return sample[0].Value.Uint64()
	}
	runtime.GC()
	start := heap()
	var highest atomic.Uint64
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if h := heap(); h > highest.Load() {
				highest.Store(h)
			}
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	return func() uint64 {
		close(stop)
		<-done
		return max(highest.Load(), start) - start
	}
}

// sized content of the given size, made up as it is read, so that it is never in memory.
type sized struct {
	size int64
	at   int64
}

func (s *sized) Read(p []byte) (int, error) {
	if s.at >= s.size {
		return 0, io.EOF
	}
	n := int(min(int64(len(p)), s.size-s.at))
	for i := range n {
		p[i] = byte(s.at + int64(i))
	}
	s.at += int64(n)
	return n, nil
}

func (s *sized) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
		s.at = offset
	case io.SeekCurrent:
		s.at += offset
	case io.SeekEnd:
		s.at = s.size + offset
	}
	return s.at, nil
}

func TestClient_requests(t *testing.T) {
	t.Run("should send no swap from an empty version, and no request for a key that the store does not take", func(t *testing.T) {
		f := newFake(t)
		e := &events{}
		c := f.client(t, func(o *s3store.Options) { o.Logger = slog.New(e) })
		_, err := c.Swap(t.Context(), "k", "", strings.NewReader("data"), nil)
		is.True(t, err != nil)
		level, attrs := e.last()
		is.Equal(t, slog.LevelWarn, level)
		is.Equal(t, "not_sent", attrs["outcome"])
		for _, k := range []string{"", strings.Repeat("k", 1025), "a/../b", "./a", "a/.", "\xff"} {
			_, err := c.Create(t.Context(), k, strings.NewReader("data"), nil)
			is.True(t, err != nil, k)
			_, _, err = c.Get(t.Context(), k)
			is.True(t, err != nil, k)
		}
		is.Equal(t, 0, len(f.Requests()), fmt.Sprint(f.Requests()))
	})

	t.Run("should sign with the access key of the options, and with that of the SDK's default chain without one", func(t *testing.T) {
		f := newFake(t)
		var signed []string
		f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
			signed = append(signed, r.Header.Get("Authorization"))
			return false
		})
		_, err := f.client(t).Create(t.Context(), "a", strings.NewReader("data"), nil)
		is.NotError(t, err)
		c := f.client(t, func(o *s3store.Options) { o.AccessKeyID, o.SecretAccessKey = "AKIDOFOPTIONS", "secret" })
		_, err = c.Create(t.Context(), "b", strings.NewReader("data"), nil)
		is.NotError(t, err)
		is.Equal(t, 2, len(signed))
		is.True(t, strings.Contains(signed[0], "Credential=test/"), signed[0])
		is.True(t, strings.Contains(signed[1], "Credential=AKIDOFOPTIONS/"), signed[1])
	})

	t.Run("should refuse an access key without a secret, and a secret without an access key", func(t *testing.T) {
		isolate(t)
		_, err := s3store.New(t.Context(), s3store.Options{Bucket: "bucket", Region: "us-east-1", AccessKeyID: "id"})
		is.True(t, err != nil)
		_, err = s3store.New(t.Context(), s3store.Options{Bucket: "bucket", Region: "us-east-1", SecretAccessKey: "secret"})
		is.True(t, err != nil)
	})

	t.Run("should take a key of 1024 bytes", func(t *testing.T) {
		f := newFake(t)
		k := strings.Repeat("k", 1024)
		_, err := f.client(t).Create(t.Context(), k, strings.NewReader("data"), nil)
		is.NotError(t, err)
	})

	t.Run("should send a create with If-None-Match: *, a swap with If-Match: its version, and the checksum as the SHA-256 of the signed payload and with the object", func(t *testing.T) {
		f := newFake(t)
		var headers []http.Header
		f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
			headers = append(headers, r.Header.Clone())
			return false
		})
		c := f.client(t)
		v, err := c.Create(t.Context(), "k", strings.NewReader("data"), sum("data"))
		is.NotError(t, err)
		_, err = c.Swap(t.Context(), "k", v, strings.NewReader("more"), nil)
		is.NotError(t, err)

		create, swap := headers[0], headers[1]
		is.Equal(t, "*", create.Get("If-None-Match"))
		is.Equal(t, "", create.Get("If-Match"))
		is.Equal(t, fmt.Sprintf("%x", *sum("data")), create.Get("x-amz-content-sha256"))
		is.Equal(t, base64.StdEncoding.EncodeToString(sum("data")[:]), create.Get("x-amz-checksum-sha256"))
		is.Equal(t, string(v), swap.Get("If-Match"))
		is.Equal(t, "", swap.Get("If-None-Match"))
		is.Equal(t, "", swap.Get("x-amz-checksum-sha256"))
	})

	t.Run("should speak HTTP/1.1 also to a store that offers HTTP/2", func(t *testing.T) {
		isolate(t)
		var proto atomic.Value
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			proto.Store(r.Proto)
			s3test.Fail(w, http.StatusPreconditionFailed, "PreconditionFailed")
		}))
		srv.EnableHTTP2 = true
		srv.StartTLS()
		defer srv.Close()
		pool := x509.NewCertPool()
		pool.AddCert(srv.Certificate())
		c, err := s3store.New(t.Context(), s3store.Options{Bucket: "bucket", Endpoint: srv.URL, Region: "us-east-1", PathStyle: true, RootCAs: pool})
		is.NotError(t, err)
		_, err = c.Create(t.Context(), "k", strings.NewReader("data"), nil)
		is.True(t, errors.Is(err, store.ErrExists), fmt.Sprint(err))
		is.Equal(t, "HTTP/1.1", proto.Load())
	})

	t.Run("should refuse a store whose certificate does not chain to the roots", func(t *testing.T) {
		f := newFake(t)
		_, err := f.client(t, func(o *s3store.Options) { o.RootCAs = x509.NewCertPool() }).Create(t.Context(), "k", strings.NewReader("data"), nil)
		is.True(t, isUnknown(err), fmt.Sprint(err))
		is.Equal(t, 0, f.Count(http.MethodPut, "k"))
	})

	t.Run("should write the content from its current offset", func(t *testing.T) {
		f := newFake(t)
		r := strings.NewReader("skip:keep")
		_, err := r.Seek(5, io.SeekStart)
		is.NotError(t, err)
		_, err = f.client(t).Create(t.Context(), "k", r, sum("keep"))
		is.NotError(t, err)
		o, _ := f.Object("k")
		is.Equal(t, "keep", string(o.Data))
	})

	t.Run("should refuse a write whose checksum does not match, also of empty content", func(t *testing.T) {
		f := newFake(t)
		c := f.client(t)
		for _, data := range []string{"", "data"} {
			_, err := c.Create(t.Context(), "k", strings.NewReader(data), sum("other"))
			is.True(t, errors.Is(err, store.ErrChecksum), fmt.Sprint(err))
		}
		_, ok := f.Object("k")
		is.True(t, !ok)
	})

	t.Run("should need a bucket, a region, and an endpoint that is an http or https URL", func(t *testing.T) {
		isolate(t)
		_, err := s3store.New(t.Context(), s3store.Options{Region: "r"})
		is.True(t, err != nil && strings.Contains(err.Error(), "no bucket"), fmt.Sprint(err))
		_, err = s3store.New(t.Context(), s3store.Options{Bucket: "b"})
		is.True(t, err != nil && strings.Contains(err.Error(), "no region"), fmt.Sprint(err))
		for _, endpoint := range []string{"t3.storage.dev", "ftp://t3.storage.dev", "https://"} {
			_, err = s3store.New(t.Context(), s3store.Options{Bucket: "b", Region: "r", Endpoint: endpoint})
			is.True(t, err != nil && strings.Contains(err.Error(), "endpoint"), endpoint, fmt.Sprint(err))
		}
		_, err = s3store.New(t.Context(), s3store.Options{Bucket: "b", Region: "r", Endpoint: "https://t3.storage.dev"})
		is.NotError(t, err)
	})
}

// events that a test's logger received, with the context of each.
type events struct {
	mu       sync.Mutex
	records  []slog.Record
	contexts []context.Context
}

func (e *events) Enabled(context.Context, slog.Level) bool { return true }
func (e *events) Handle(ctx context.Context, r slog.Record) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.records = append(e.records, r)
	e.contexts = append(e.contexts, ctx)
	return nil
}
func (e *events) WithAttrs([]slog.Attr) slog.Handler { return e }
func (e *events) WithGroup(string) slog.Handler      { return e }

// last event, by its level and attributes.
func (e *events) last() (slog.Level, map[string]string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.records[len(e.records)-1]
	attrs := map[string]string{}
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.String()
		return true
	})
	return r.Level, attrs
}

// lastRecord is the last event, with the context that it was logged with.
func (e *events) lastRecord() (slog.Record, context.Context) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.records[len(e.records)-1], e.contexts[len(e.contexts)-1]
}

func (e *events) len() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.records)
}

func TestClient_events(t *testing.T) {
	t.Run("should log one event for each request, at Debug for normal work and at Warn for an unknown outcome", func(t *testing.T) {
		f := newFake(t)
		e := &events{}
		c := f.client(t, func(o *s3store.Options) { o.Logger = slog.New(e) })

		v, err := c.Create(t.Context(), "k", strings.NewReader("data"), sum("data"))
		is.NotError(t, err)
		is.Equal(t, 1, e.len())
		level, attrs := e.last()
		is.Equal(t, slog.LevelDebug, level)
		is.Equal(t, "create", attrs["operation"])
		is.Equal(t, "k", attrs["store.key"])
		is.Equal(t, "ok", attrs["outcome"])
		is.Equal(t, "4", attrs["store.bytes"])
		is.Equal(t, "200", attrs["http.status_code"])
		is.Equal(t, "fake-request", attrs["store.request_id"])
		is.Equal(t, "1", attrs["attempts"])
		is.True(t, attrs["duration.total"] != "")

		_, err = c.Create(t.Context(), "k", strings.NewReader("data"), nil)
		is.True(t, errors.Is(err, store.ErrExists))
		level, attrs = e.last()
		is.Equal(t, slog.LevelDebug, level)
		is.Equal(t, "exists", attrs["outcome"])
		is.Equal(t, "412", attrs["http.status_code"])

		body, got, err := c.Get(t.Context(), "k")
		is.NotError(t, err)
		is.Equal(t, v, got)
		n := e.len()
		_, _ = io.ReadAll(body)
		is.Equal(t, n, e.len(), "the event of a read came before its content was closed")
		_ = body.Close()
		_ = body.Close()
		is.Equal(t, n+1, e.len())
		level, attrs = e.last()
		is.Equal(t, slog.LevelDebug, level)
		is.Equal(t, "get", attrs["operation"])
		is.Equal(t, "ok", attrs["outcome"])
		is.Equal(t, "4", attrs["store.bytes"])

		f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
			s3test.Fail(w, http.StatusInternalServerError, "InternalError")
			return true
		})
		_, err = c.Swap(t.Context(), "k", v, strings.NewReader("more"), nil)
		is.True(t, isUnknown(err))
		level, attrs = e.last()
		is.Equal(t, slog.LevelWarn, level)
		is.Equal(t, "unknown", attrs["outcome"])
		is.Equal(t, "500", attrs["http.status_code"])
		is.Equal(t, "fake-request", attrs["store.request_id"])
		is.True(t, attrs["error"] != "")

		_, _, err = c.Get(t.Context(), "k")
		is.True(t, err != nil)
		level, attrs = e.last()
		is.Equal(t, slog.LevelWarn, level)
		is.Equal(t, "get", attrs["operation"])
		is.Equal(t, "failed", attrs["outcome"])
	})

	t.Run("should log a checksum that does not match and an answer without an ETag at Warn, and a read closed before its end as incomplete", func(t *testing.T) {
		f := newFake(t)
		e := &events{}
		c := f.client(t, func(o *s3store.Options) { o.Logger = slog.New(e) })

		_, err := c.Create(t.Context(), "k", strings.NewReader("data"), sum("other"))
		is.True(t, errors.Is(err, store.ErrChecksum))
		level, attrs := e.last()
		is.Equal(t, slog.LevelWarn, level)
		is.Equal(t, "checksum", attrs["outcome"])

		f.Put("k", []byte("data"))
		body, _, err := c.Get(t.Context(), "k")
		is.NotError(t, err)
		_ = body.Close()
		level, attrs = e.last()
		is.Equal(t, slog.LevelDebug, level)
		is.Equal(t, "incomplete", attrs["outcome"])

		f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusOK)
			return true
		})
		_, err = c.Create(t.Context(), "other", strings.NewReader("data"), nil)
		is.True(t, isUnknown(err))
		level, attrs = e.last()
		is.Equal(t, slog.LevelWarn, level)
		is.Equal(t, "unexpected", attrs["outcome"])
	})

	// The store takes each request and answers no more than the head of a read, until the context of the
	// call ends.
	calls := []struct {
		operation, outcome string
		call               func(ctx context.Context, c *s3store.Client, held <-chan struct{}, end func()) error
	}{
		{"create", "unknown", func(ctx context.Context, c *s3store.Client, held <-chan struct{}, end func()) error {
			go func() { <-held; end() }()
			_, err := c.Create(ctx, "k", strings.NewReader("data"), nil)
			return err
		}},
		{"swap", "unknown", func(ctx context.Context, c *s3store.Client, held <-chan struct{}, end func()) error {
			go func() { <-held; end() }()
			_, err := c.Swap(ctx, "k", `"v"`, strings.NewReader("data"), nil)
			return err
		}},
		{"get", "failed", func(ctx context.Context, c *s3store.Client, held <-chan struct{}, end func()) error {
			go func() { <-held; end() }()
			_, _, err := c.Get(ctx, "k")
			return err
		}},
		{"get", "failed", func(ctx context.Context, c *s3store.Client, held <-chan struct{}, end func()) error {
			body, _, err := c.Get(ctx, "content")
			if err != nil {
				return err
			}
			defer func() { _ = body.Close() }()
			<-held
			end()
			_, err = io.ReadAll(body)
			return err
		}},
	}
	for _, test := range []struct {
		name  string
		cause error
		level slog.Level
	}{
		{"should log a request that the close of the caller cuts off at Info, and count it as no error on its span", store.ErrCallerClosed, slog.LevelInfo},
		{"should log a request that ends because its caller gives up at Warn, and count it as an error on its span", nil, slog.LevelWarn},
		{"should log a request that ends for its timeout at Warn, and count it as an error on its span", context.DeadlineExceeded, slog.LevelWarn},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, call := range calls {
				f := newFake(t)
				held := make(chan struct{})
				f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
					// The server sees the end of the connection only once the body is read.
					_, _ = io.Copy(io.Discard, r.Body)
					if f.Key(r) == "content" {
						w.Header().Set("ETag", `"v"`)
						w.Header().Set("Content-Length", "100")
						_, _ = io.WriteString(w, "part")
						_ = http.NewResponseController(w).Flush()
					}
					close(held)
					<-r.Context().Done()
					return true
				})
				c, s, e := f.traced(t)
				ctx, p := parent(t, s)
				ctx, cancel := context.WithCancelCause(ctx)
				err := call.call(ctx, c, held, func() { cancel(test.cause) })
				is.True(t, isUnknown(err) && !errors.Is(err, store.ErrCallerClosed), fmt.Sprint(err))
				level, attrs := e.last()
				is.Equal(t, test.level, level, call.operation)
				is.Equal(t, call.operation, attrs["operation"])
				is.Equal(t, call.outcome, attrs["outcome"])
				is.Equal(t, err.Error(), attrs["error"])
				span := requestSpan(t, s, e, p)
				if test.level < slog.LevelWarn {
					is.Equal(t, err.Error(), spanAttributes(span.Attributes())["error"].AsString())
				}
			}
		})
	}

	t.Run("should log a read whose content broke off before the close of the caller at Warn", func(t *testing.T) {
		f := newFake(t)
		f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
			w.Header().Set("ETag", `"v"`)
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, "part")
			_ = http.NewResponseController(w).Flush()
			s3test.Cut(w)
			return true
		})
		c, s, e := f.traced(t)
		ctx, p := parent(t, s)
		ctx, cancel := context.WithCancelCause(ctx)
		body, _, err := c.Get(ctx, "k")
		is.NotError(t, err)
		_, err = io.ReadAll(body)
		is.True(t, err != nil)
		cancel(store.ErrCallerClosed)
		_ = body.Close()
		level, attrs := e.last()
		is.Equal(t, slog.LevelWarn, level)
		is.Equal(t, "failed", attrs["outcome"])
		requestSpan(t, s, e, p)
	})
}

type fake struct {
	*s3test.Server
}

func newFake(t testing.TB) *fake {
	t.Helper()
	return &fake{Server: s3test.NewTLSServer(t)}
}

// isolate the test from the AWS configuration of the machine that runs it, with [s3test.Isolate],
// and give it static credentials.
func isolate(t testing.TB) {
	t.Helper()
	s3test.Isolate(t)
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
}

// client of the fake, in a test that is isolated from the machine's AWS configuration, unless the
// test isolated itself before.
func (f *fake) client(t testing.TB, opts ...func(*s3store.Options)) *s3store.Client {
	t.Helper()
	if os.Getenv("AWS_ACCESS_KEY_ID") != "test" {
		isolate(t)
	}
	o := s3store.Options{
		Bucket:    "bucket",
		Endpoint:  f.URL,
		Region:    "us-east-1",
		PathStyle: true,
		RootCAs:   f.CertPool(),
	}
	for _, opt := range opts {
		opt(&o)
	}
	c, err := s3store.New(t.Context(), o)
	is.NotError(t, err)
	return c
}

// traced client of the fake, whose spans s records, and whose events e receives.
func (f *fake) traced(t *testing.T) (*s3store.Client, *s3test.Spans, *events) {
	t.Helper()
	s := s3test.Trace(t)
	e := &events{}
	c := f.client(t, func(o *s3store.Options) {
		o.Tracer = s.Tracer()
		o.Logger = slog.New(e)
	})
	return c, s, e
}

// parent span of a call, which the test starts on the tracer of s and ends when it ends, and the
// context that carries it.
func parent(t *testing.T, s *s3test.Spans) (context.Context, trace.SpanContext) {
	t.Helper()
	ctx, span := s.Tracer().Start(t.Context(), "parent")
	t.Cleanup(func() { span.End() })
	return ctx, span.SpanContext()
}

// requestSpan is the one span that has ended, that of the last request, which it checks against the
// event of the request: a client span named after the operation, a child of parent, with the
// event's outcome, bytes, attempts, status code, request ID, and duration, and the bucket, the key,
// and the region, whose status is Error, with the error recorded, if and only if the event is at
// Warn. The event was logged with a context that carries the span.
func requestSpan(t *testing.T, s *s3test.Spans, e *events, parent trace.SpanContext) sdktrace.ReadOnlySpan {
	t.Helper()
	ended := s.Ended()
	is.Equal(t, 1, len(ended), "spans that have ended")
	span := ended[0]
	record, ctx := e.lastRecord()
	event := map[string]slog.Value{}
	record.Attrs(func(a slog.Attr) bool {
		event[a.Key] = a.Value
		return true
	})
	attrs := spanAttributes(span.Attributes())

	op := event["operation"].String()
	is.Equal(t, "s3."+op, span.Name())
	is.Equal(t, trace.SpanKindClient, span.SpanKind())
	is.Equal(t, parent.TraceID(), span.SpanContext().TraceID())
	is.Equal(t, parent.SpanID(), span.Parent().SpanID())
	is.Equal(t, span.SpanContext().SpanID(), trace.SpanContextFromContext(ctx).SpanID(), "the event was logged without the span")
	is.Equal(t, event["duration.total"].Duration(), span.EndTime().Sub(span.StartTime()))
	is.Equal(t, op, attrs["operation"].AsString())
	is.Equal(t, "bucket", attrs["aws.s3.bucket"].AsString())
	// The span's key is valid UTF-8 also where the event's is not.
	is.Equal(t, strings.ToValidUTF8(event["store.key"].String(), "�"), attrs["aws.s3.key"].AsString())
	is.Equal(t, "us-east-1", attrs["cloud.region"].AsString())
	is.Equal(t, event["outcome"].String(), attrs["outcome"].AsString())
	is.Equal(t, event["store.bytes"].Int64(), attrs["store.bytes"].AsInt64())
	is.Equal(t, event["attempts"].Int64(), attrs["attempts"].AsInt64())
	status, ok := attrs["http.response.status_code"]
	is.Equal(t, event["http.status_code"].Int64() != 0, ok, "a status code without an answer, or none with one")
	is.Equal(t, event["http.status_code"].Int64(), status.AsInt64())
	id, ok := attrs["aws.request_id"]
	is.Equal(t, event["store.request_id"].String() != "", ok, "a request ID that the event does not have, or none that it has")
	is.Equal(t, event["store.request_id"].String(), id.AsString())

	exceptions := 0
	for _, e := range span.Events() {
		if e.Name == "exception" {
			exceptions++
		}
	}
	if record.Level == slog.LevelWarn {
		is.Equal(t, codes.Error, span.Status().Code)
		is.Equal(t, op+" failed", span.Status().Description)
		is.Equal(t, 1, exceptions)
	} else {
		is.Equal(t, codes.Unset, span.Status().Code)
		is.Equal(t, 0, exceptions)
	}
	return span
}

// spanAttributes by their keys.
func spanAttributes(kvs []attribute.KeyValue) map[attribute.Key]attribute.Value {
	attrs := map[attribute.Key]attribute.Value{}
	for _, kv := range kvs {
		attrs[kv.Key] = kv.Value
	}
	return attrs
}

// sends are the events of span for each time that the request was written, by their attributes.
func sends(span sdktrace.ReadOnlySpan) []map[attribute.Key]attribute.Value {
	var sends []map[attribute.Key]attribute.Value
	for _, e := range span.Events() {
		if e.Name == "send" {
			sends = append(sends, spanAttributes(e.Attributes))
		}
	}
	return sends
}

// firstBytes is the number of events of span for the first byte of an answer.
func firstBytes(span sdktrace.ReadOnlySpan) int {
	n := 0
	for _, e := range span.Events() {
		if e.Name == "first_byte" {
			n++
		}
	}
	return n
}

func TestClient_spans(t *testing.T) {
	// Each name starts with the outcome of the request.
	tests := []struct {
		name string
		// sent is whether the request goes to the store, and answered whether the store answers it.
		sent, answered bool
		call           func(t *testing.T, ctx context.Context, f *fake, c *s3store.Client)
	}{
		{name: "ok on a create", sent: true, answered: true, call: func(t *testing.T, ctx context.Context, f *fake, c *s3store.Client) {
			_, err := c.Create(ctx, "k", strings.NewReader("data"), sum("data"))
			is.NotError(t, err)
		}},
		{name: "exists on a create", sent: true, answered: true, call: func(t *testing.T, ctx context.Context, f *fake, c *s3store.Client) {
			f.Put("k", []byte("one"))
			_, err := c.Create(ctx, "k", strings.NewReader("data"), nil)
			is.True(t, errors.Is(err, store.ErrExists), fmt.Sprint(err))
		}},
		{name: "ok on a swap", sent: true, answered: true, call: func(t *testing.T, ctx context.Context, f *fake, c *s3store.Client) {
			v := f.Put("k", []byte("one"))
			_, err := c.Swap(ctx, "k", store.Version(v), strings.NewReader("data"), sum("data"))
			is.NotError(t, err)
		}},
		{name: "changed on a swap", sent: true, answered: true, call: func(t *testing.T, ctx context.Context, f *fake, c *s3store.Client) {
			f.Put("k", []byte("one"))
			_, err := c.Swap(ctx, "k", `"other"`, strings.NewReader("data"), nil)
			is.True(t, errors.Is(err, store.ErrChanged), fmt.Sprint(err))
		}},
		{name: "not_found on a swap", sent: true, answered: true, call: func(t *testing.T, ctx context.Context, f *fake, c *s3store.Client) {
			_, err := c.Swap(ctx, "k", `"v"`, strings.NewReader("data"), nil)
			is.True(t, errors.Is(err, store.ErrNotFound), fmt.Sprint(err))
		}},
		{name: "checksum on a create", sent: true, answered: true, call: func(t *testing.T, ctx context.Context, f *fake, c *s3store.Client) {
			_, err := c.Create(ctx, "k", strings.NewReader("data"), sum("other"))
			is.True(t, errors.Is(err, store.ErrChecksum), fmt.Sprint(err))
		}},
		{name: "too_large on a create that the store refuses", sent: true, answered: true, call: func(t *testing.T, ctx context.Context, f *fake, c *s3store.Client) {
			f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
				s3test.Fail(w, http.StatusBadRequest, "EntityTooLarge")
				return true
			})
			_, err := c.Create(ctx, "k", strings.NewReader("data"), nil)
			is.True(t, errors.Is(err, store.ErrTooLarge), fmt.Sprint(err))
		}},
		{name: "too_large on a create that is not sent", call: func(t *testing.T, ctx context.Context, f *fake, c *s3store.Client) {
			_, err := c.Create(ctx, "k", &sized{size: s3store.MaxSize + 1}, nil)
			is.True(t, errors.Is(err, store.ErrTooLarge), fmt.Sprint(err))
		}},
		{name: "not_sent on a swap from an empty version", call: func(t *testing.T, ctx context.Context, f *fake, c *s3store.Client) {
			_, err := c.Swap(ctx, "k", "", strings.NewReader("data"), nil)
			is.True(t, err != nil)
		}},
		{name: "not_sent on a get of a key that the store does not take", call: func(t *testing.T, ctx context.Context, f *fake, c *s3store.Client) {
			_, _, err := c.Get(ctx, "a/../b")
			is.True(t, err != nil)
		}},
		{name: "not_sent on a create of a key that is not valid UTF-8", call: func(t *testing.T, ctx context.Context, f *fake, c *s3store.Client) {
			_, err := c.Create(ctx, "k\xff", strings.NewReader("data"), nil)
			is.True(t, err != nil)
		}},
		{name: "unknown on a create that the store fails", sent: true, answered: true, call: func(t *testing.T, ctx context.Context, f *fake, c *s3store.Client) {
			f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
				s3test.Fail(w, http.StatusInternalServerError, "InternalError")
				return true
			})
			_, err := c.Create(ctx, "k", strings.NewReader("data"), nil)
			is.True(t, isUnknown(err), fmt.Sprint(err))
		}},
		{name: "unknown on a create whose connection is cut", sent: true, call: func(t *testing.T, ctx context.Context, f *fake, c *s3store.Client) {
			f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
				s3test.Cut(w)
				return true
			})
			_, err := c.Create(ctx, "k", strings.NewReader("data"), nil)
			is.True(t, isUnknown(err), fmt.Sprint(err))
		}},
		{name: "unexpected on a create whose answer has no ETag", sent: true, answered: true, call: func(t *testing.T, ctx context.Context, f *fake, c *s3store.Client) {
			f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
				_, _ = io.Copy(io.Discard, r.Body)
				w.WriteHeader(http.StatusOK)
				return true
			})
			_, err := c.Create(ctx, "k", strings.NewReader("data"), nil)
			is.True(t, isUnknown(err), fmt.Sprint(err))
		}},
		{name: "ok on a get", sent: true, answered: true, call: func(t *testing.T, ctx context.Context, f *fake, c *s3store.Client) {
			f.Put("k", []byte("data"))
			body, _, err := c.Get(ctx, "k")
			is.NotError(t, err)
			_, err = io.ReadAll(body)
			is.NotError(t, err)
			is.NotError(t, body.Close())
		}},
		{name: "not_found on a get", sent: true, answered: true, call: func(t *testing.T, ctx context.Context, f *fake, c *s3store.Client) {
			_, _, err := c.Get(ctx, "k")
			is.True(t, errors.Is(err, store.ErrNotFound), fmt.Sprint(err))
		}},
		{name: "failed on a get that the store fails", sent: true, answered: true, call: func(t *testing.T, ctx context.Context, f *fake, c *s3store.Client) {
			f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
				s3test.Fail(w, http.StatusInternalServerError, "InternalError")
				return true
			})
			_, _, err := c.Get(ctx, "k")
			is.True(t, err != nil)
		}},
		{name: "failed on a get whose content ends before its length", sent: true, answered: true, call: func(t *testing.T, ctx context.Context, f *fake, c *s3store.Client) {
			f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
				w.Header().Set("ETag", `"v"`)
				w.Header().Set("Content-Length", "100")
				_, _ = w.Write([]byte("only half of it"))
				_ = http.NewResponseController(w).Flush()
				s3test.Cut(w)
				return true
			})
			body, _, err := c.Get(ctx, "k")
			is.NotError(t, err)
			_, err = io.ReadAll(body)
			is.True(t, errors.Is(err, io.ErrUnexpectedEOF), fmt.Sprint(err))
			_ = body.Close()
		}},
		{name: "unexpected on a get whose answer has no ETag", sent: true, answered: true, call: func(t *testing.T, ctx context.Context, f *fake, c *s3store.Client) {
			f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
				w.Header().Set("Content-Length", "4")
				_, _ = w.Write([]byte("data"))
				return true
			})
			_, _, err := c.Get(ctx, "k")
			is.True(t, err != nil)
		}},
		{name: "incomplete on a get whose content is closed before its end", sent: true, answered: true, call: func(t *testing.T, ctx context.Context, f *fake, c *s3store.Client) {
			f.Put("k", []byte("data"))
			body, _, err := c.Get(ctx, "k")
			is.NotError(t, err)
			is.NotError(t, body.Close())
		}},
	}

	for _, test := range tests {
		t.Run("should make one span for a request with the outcome "+test.name+", which agrees with its event", func(t *testing.T) {
			f := newFake(t)
			c, s, e := f.traced(t)
			ctx, p := parent(t, s)
			test.call(t, ctx, f, c)
			span := requestSpan(t, s, e, p)

			attrs := spanAttributes(span.Attributes())
			is.Equal(t, strings.Fields(test.name)[0], attrs["outcome"].AsString())
			sent := sends(span)
			if !test.sent {
				is.Equal(t, 0, len(sent))
				is.Equal(t, int64(0), attrs["attempts"].AsInt64())
				_, ok := attrs["server.address"]
				is.True(t, !ok, "a server address of a request that was not sent")
				return
			}
			u, err := url.Parse(f.URL)
			is.NotError(t, err)
			is.Equal(t, u.Hostname(), attrs["server.address"].AsString())
			is.Equal(t, u.Port(), fmt.Sprint(attrs["server.port"].AsInt64()))
			is.Equal(t, 1, len(sent))
			is.Equal(t, int64(1), sent[0]["attempt"].AsInt64())
			is.Equal(t, false, sent[0]["connection.reused"].AsBool())
			is.Equal(t, u.Hostname(), sent[0]["network.peer.address"].AsString())
			is.Equal(t, u.Port(), fmt.Sprint(sent[0]["network.peer.port"].AsInt64()))
			if test.answered {
				is.Equal(t, "1.1", attrs["network.protocol.version"].AsString())
				is.Equal(t, 1, firstBytes(span))
			} else {
				_, ok := attrs["network.protocol.version"]
				is.True(t, !ok, "a protocol version of a request without an answer")
				is.Equal(t, 0, firstBytes(span))
			}
		})
	}

	t.Run("should record that a request went out on a reused connection, and make a span without a parent for a context without a span", func(t *testing.T) {
		f := newFake(t)
		c, s, _ := f.traced(t)
		_, err := c.Create(t.Context(), "a", strings.NewReader("data"), nil)
		is.NotError(t, err)
		_, err = c.Create(t.Context(), "b", strings.NewReader("data"), nil)
		is.NotError(t, err)
		ended := s.Ended()
		is.Equal(t, 2, len(ended))
		is.Equal(t, false, sends(ended[0])[0]["connection.reused"].AsBool())
		is.Equal(t, true, sends(ended[1])[0]["connection.reused"].AsBool())
		is.True(t, !ended[1].Parent().IsValid(), "a parent of a call whose context carries no span")
	})

	t.Run("should record each send of a read that net/http sent again on a reused connection", func(t *testing.T) {
		f := newFake(t)
		c, s, _ := f.traced(t)
		f.Put("k", []byte("data"))
		_, _, _ = c.Get(t.Context(), "warm")
		var cuts atomic.Int32
		f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
			if f.Key(r) == "k" && cuts.Add(1) == 1 {
				s3test.Cut(w)
				return true
			}
			return false
		})
		body, _, err := c.Get(t.Context(), "k")
		is.NotError(t, err)
		is.NotError(t, body.Close())
		ended := s.Ended()
		is.Equal(t, 2, len(ended))
		span := ended[1]
		is.Equal(t, int64(2), spanAttributes(span.Attributes())["attempts"].AsInt64())
		sent := sends(span)
		is.Equal(t, 2, len(sent))
		is.Equal(t, int64(1), sent[0]["attempt"].AsInt64())
		is.Equal(t, true, sent[0]["connection.reused"].AsBool())
		is.Equal(t, int64(2), sent[1]["attempt"].AsInt64())
		is.Equal(t, 1, firstBytes(span))
	})

	t.Run("should send no trace context to the store", func(t *testing.T) {
		f := newFake(t)
		var headers []http.Header
		f.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
			headers = append(headers, r.Header.Clone())
			return false
		})
		c, s, _ := f.traced(t)
		ctx, _ := parent(t, s)
		_, err := c.Create(ctx, "k", strings.NewReader("data"), nil)
		is.NotError(t, err)
		body, _, err := c.Get(ctx, "k")
		is.NotError(t, err)
		is.NotError(t, body.Close())
		is.Equal(t, 2, len(headers))
		for _, h := range headers {
			for name := range h {
				lower := strings.ToLower(name)
				is.True(t, lower != "traceparent" && lower != "tracestate" && lower != "baggage", name)
			}
		}
	})

	t.Run("should make no span without a tracer, and log the event with the context of the call", func(t *testing.T) {
		f := newFake(t)
		s := s3test.Trace(t)
		e := &events{}
		c := f.client(t, func(o *s3store.Options) { o.Logger = slog.New(e) })
		ctx, p := parent(t, s)
		_, err := c.Create(ctx, "k", strings.NewReader("data"), sum("data"))
		is.NotError(t, err)
		_, err = c.Create(ctx, "k", strings.NewReader("data"), nil)
		is.True(t, errors.Is(err, store.ErrExists), fmt.Sprint(err))
		is.Equal(t, 0, len(s.Ended()))
		is.Equal(t, 1, len(s.Started()), "spans other than the parent")
		_, logged := e.lastRecord()
		is.Equal(t, p.SpanID(), trace.SpanContextFromContext(logged).SpanID())
		_, attrs := e.last()
		is.Equal(t, "exists", attrs["outcome"])
		is.Equal(t, "1", attrs["attempts"])
	})
}

// TestTrace is [s3test.Trace] on the fake: the spans of a test are written to its log if it failed,
// and only then.
func TestTrace(t *testing.T) {
	t.Run("should write the spans of a test that failed to its log, with their attributes and events", func(t *testing.T) {
		f := newFake(t)
		tb := &recordingTB{TB: t}
		s := s3test.Trace(tb)
		c := f.client(t, func(o *s3store.Options) { o.Tracer = s.Tracer() })
		ctx, span := s.Tracer().Start(t.Context(), "parent")
		_, err := c.Create(ctx, "k", strings.NewReader("data"), nil)
		is.NotError(t, err)
		_, err = c.Create(ctx, "k", strings.NewReader("data"), nil)
		is.True(t, errors.Is(err, store.ErrExists), fmt.Sprint(err))

		tb.failed = true
		tb.cleanup()
		span.End()
		is.Equal(t, 1, len(tb.logs))
		log := tb.logs[0]
		lines := strings.Split(strings.TrimSuffix(log, "\n"), "\n")
		is.Equal(t, "the spans of the test:", lines[0], log)
		traceID, spanID := span.SpanContext().TraceID().String(), span.SpanContext().SpanID().String()
		is.True(t, strings.HasPrefix(lines[1], "parent trace="+traceID+" span="+spanID+" parent=0000000000000000 start="), lines[1])
		is.True(t, strings.HasSuffix(lines[1], " duration=not ended status=Unset"), lines[1])
		is.Equal(t, "\tattributes:", lines[2])
		is.True(t, strings.HasPrefix(lines[3], "s3.create trace="+traceID+" span="), lines[3])
		is.True(t, strings.Contains(lines[3], " parent="+spanID+" start="), lines[3])
		is.True(t, strings.HasSuffix(lines[3], " status=Unset"), lines[3])
		is.True(t, strings.Contains(lines[4], ` aws.s3.key="k"`) && strings.Contains(lines[4], ` outcome="ok"`) && strings.Contains(lines[4], " attempts=1"), lines[4])
		is.True(t, strings.HasPrefix(lines[5], "\tevent send at +") && strings.Contains(lines[5], " attempt=1 connection.reused=false"), lines[5])
		is.True(t, strings.HasPrefix(lines[6], "\tevent first_byte at +"), lines[6])
		is.True(t, strings.HasPrefix(lines[7], "s3.create trace="+traceID+" span="), lines[7])
		is.True(t, strings.Contains(lines[8], ` outcome="exists"`) && strings.Contains(lines[8], " http.response.status_code=412"), lines[8])
	})

	t.Run("should write nothing to the log of a test that passed", func(t *testing.T) {
		f := newFake(t)
		tb := &recordingTB{TB: t}
		s := s3test.Trace(tb)
		c := f.client(t, func(o *s3store.Options) { o.Tracer = s.Tracer() })
		_, err := c.Create(t.Context(), "k", strings.NewReader("data"), nil)
		is.NotError(t, err)
		tb.cleanup()
		is.Equal(t, 0, len(tb.logs))
		is.Equal(t, 1, len(s.Ended()))
	})
}

// recordingTB is a test whose cleanups, failure, and log are its own, so that a test can see what a
// helper does when a test that failed ends.
type recordingTB struct {
	testing.TB
	failed   bool
	logs     []string
	cleanups []func()
}

func (r *recordingTB) Helper()          {}
func (r *recordingTB) Failed() bool     { return r.failed }
func (r *recordingTB) Cleanup(f func()) { r.cleanups = append(r.cleanups, f) }
func (r *recordingTB) Log(args ...any)  { r.logs = append(r.logs, fmt.Sprint(args...)) }

// cleanup runs the cleanups, the last first.
func (r *recordingTB) cleanup() {
	for _, f := range slices.Backward(r.cleanups) {
		f()
	}
}

// BenchmarkClient_Get is one read against the fake, whose content is read and closed, without a
// tracer and with the tracer of an SDK provider that records every span and keeps none.
func BenchmarkClient_Get(b *testing.B) {
	for _, bench := range []struct {
		name   string
		tracer trace.Tracer
	}{
		{name: "without a tracer"},
		{name: "with a tracer", tracer: sdktrace.NewTracerProvider().Tracer("maragu.dev/s4ql")},
	} {
		b.Run(bench.name, func(b *testing.B) {
			f := newFake(b)
			f.Put("k", []byte("data"))
			c := f.client(b, func(o *s3store.Options) { o.Tracer = bench.tracer })
			b.ReportAllocs()
			for b.Loop() {
				body, _, err := c.Get(b.Context(), "k")
				if err != nil {
					b.Fatal(err)
				}
				if _, err := io.Copy(io.Discard, body); err != nil {
					b.Fatal(err)
				}
				_ = body.Close()
			}
		})
	}
}

// realBucket gives the options of a real bucket from [s3test.Load], with its credentials. It skips
// the test under -short, and fails it without the settings.
func realBucket(t *testing.T) s3store.Options {
	t.Helper()
	c := s3test.Load(t)
	return s3store.Options{
		Bucket:          c.Bucket,
		Endpoint:        c.Endpoint,
		Region:          c.Region,
		PathStyle:       c.PathStyle,
		AccessKeyID:     c.AccessKeyID,
		SecretAccessKey: c.SecretAccessKey,
	}
}

// realClient of the bucket of opts, and a plain client of the SDK for what the store's interface
// cannot do, such as delete. The spans of the client are written to the log of the test if it
// fails, as [s3test.Trace] does, so that a failure shows what went over the wire. The client is
// closed when the test ends.
func realClient(t *testing.T, opts s3store.Options) (*s3store.Client, *s3.Client) {
	t.Helper()
	opts.Tracer = s3test.Trace(t).Tracer()
	c, err := s3store.New(t.Context(), opts)
	is.NotError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	raw, err := s3test.Config{
		Bucket: opts.Bucket, Endpoint: opts.Endpoint, Region: opts.Region, PathStyle: opts.PathStyle,
		AccessKeyID: opts.AccessKeyID, SecretAccessKey: opts.SecretAccessKey,
	}.Client(t.Context(), func(o *s3.Options) {
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
	})
	is.NotError(t, err)
	return c, raw
}

// newPrefix under which a test writes, and which is deleted with everything under it when the
// test ends.
func newPrefix(t *testing.T, raw *s3.Client, bucket string) string {
	t.Helper()
	return s3test.NewPrefix(t, raw, bucket, "s3store")
}

// prefixed store, which puts a prefix in front of every key.
type prefixed struct {
	c      *s3store.Client
	prefix string
}

func (p prefixed) Get(ctx context.Context, key string) (io.ReadCloser, store.Version, error) {
	return p.c.Get(ctx, p.prefix+key)
}

func (p prefixed) Create(ctx context.Context, key string, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	return p.c.Create(ctx, p.prefix+key, content, checksum)
}

func (p prefixed) Swap(ctx context.Context, key string, from store.Version, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	return p.c.Swap(ctx, p.prefix+key, from, content, checksum)
}

func TestClient_conformance(t *testing.T) {
	opts := realBucket(t)
	storetest.Test(t, func(t *testing.T, f func(t *testing.T, ctx context.Context, env storetest.Env)) {
		// A client for each test, so that the spans that a failure writes are those of the test.
		c, raw := realClient(t, opts)
		prefix := newPrefix(t, raw, opts.Bucket)
		f(t, t.Context(), storetest.Env{
			Host:       host.New(),
			Client:     func(string) store.Store { return prefixed{c: c, prefix: prefix} },
			LongestKey: 1024 - len(prefix),
		})
	})
}

func TestClient_realBucket(t *testing.T) {
	opts := realBucket(t)

	t.Run("should store the checksum with the object", func(t *testing.T) {
		c, raw := realClient(t, opts)
		k := newPrefix(t, raw, opts.Bucket) + "k"
		_, err := c.Create(t.Context(), k, strings.NewReader("data"), sum("data"))
		is.NotError(t, err)
		out, err := raw.GetObject(t.Context(), &s3.GetObjectInput{Bucket: aws.String(opts.Bucket), Key: aws.String(k), ChecksumMode: types.ChecksumModeEnabled})
		is.NotError(t, err)
		_ = out.Body.Close()
		is.Equal(t, base64.StdEncoding.EncodeToString(sum("data")[:]), aws.ToString(out.ChecksumSHA256))
	})

	t.Run("should refuse a wrong checksum of empty content and of a mebibyte, and store nothing", func(t *testing.T) {
		c, raw := realClient(t, opts)
		prefix := newPrefix(t, raw, opts.Bucket)
		for _, data := range []string{"", strings.Repeat("x", 1<<20)} {
			k := fmt.Sprint(prefix, len(data))
			_, err := c.Create(t.Context(), k, strings.NewReader(data), sum("other"))
			is.True(t, errors.Is(err, store.ErrChecksum), fmt.Sprint(err))
			_, _, err = c.Get(t.Context(), k)
			is.True(t, errors.Is(err, store.ErrNotFound), fmt.Sprint(err))
		}
	})

	t.Run("should fail a read of an object whose stored checksum does not match its content, unless the store refused to store it", func(t *testing.T) {
		c, raw := realClient(t, opts)
		k := newPrefix(t, raw, opts.Bucket) + "k"
		// Written past the client, with a checksum header that does not match the content, which
		// Tigris stores without checking it.
		_, err := raw.PutObject(t.Context(), &s3.PutObjectInput{
			Bucket:         aws.String(opts.Bucket),
			Key:            aws.String(k),
			Body:           strings.NewReader("data"),
			ChecksumSHA256: aws.String(base64.StdEncoding.EncodeToString(sum("other")[:])),
		})
		if err != nil {
			// The store refused the checksum header, as AWS documents, so the object is not there.
			t.Log("the store refused a checksum header that does not match the content:", err)
			_, _, err = c.Get(t.Context(), k)
			is.True(t, errors.Is(err, store.ErrNotFound), fmt.Sprint(err))
			return
		}
		body, _, err := c.Get(t.Context(), k)
		is.NotError(t, err)
		_, err = io.ReadAll(body)
		_ = body.Close()
		is.True(t, err != nil, "a read of content that does not match its stored checksum succeeded")
	})

	t.Run("should keep apart keys with characters that have a meaning in a URL or a path", func(t *testing.T) {
		c, raw := realClient(t, opts)
		prefix := newPrefix(t, raw, opts.Bucket)
		keys := []string{
			"q?x", "h#x", "pct%20x", "pct x", "plus+x", "amp&x", "eq=x", "semi;x", "tilde~x", "star*x",
			"quote'x", `dquote"x`, `back\x`, "a//b", "a/b", "/lead", "trail/", "trail", "tab\tx", "nl\nx",
			"emoji😀", "nfc-é", "nfd-é", ".hidden", "...", "a/.../b",
		}
		versions := map[string]store.Version{}
		for _, k := range keys {
			v, err := c.Create(t.Context(), prefix+k, strings.NewReader("content of "+k), nil)
			if err != nil {
				t.Errorf("create %q: %v", k, err)
				continue
			}
			versions[k] = v
		}
		for _, k := range keys {
			body, v, err := c.Get(t.Context(), prefix+k)
			if err != nil {
				t.Errorf("get %q: %v", k, err)
				continue
			}
			data, err := io.ReadAll(body)
			_ = body.Close()
			if err != nil || string(data) != "content of "+k || v != versions[k] {
				t.Errorf("get %q: %q, %q, %v", k, data, v, err)
			}
		}
	})

	t.Run("should take keys of 1024 bytes", func(t *testing.T) {
		c, raw := realClient(t, opts)
		prefix := newPrefix(t, raw, opts.Bucket)
		ascii := prefix + strings.Repeat("k", 1024-len(prefix))
		utf := prefix + strings.Repeat("æ", (1024-len(prefix))/2)
		for _, k := range []string{ascii, utf} {
			_, err := c.Create(t.Context(), k, strings.NewReader("data"), nil)
			is.NotError(t, err, fmt.Sprint(len(k)))
			body, _, err := c.Get(t.Context(), k)
			is.NotError(t, err)
			_ = body.Close()
		}
	})
}

// TestClient_core runs the storage core of internal/core on the client against a real bucket, so
// that the path from a transaction to the bucket and back, which the core's own tests run on
// simulated and local stores, also runs on a real one.
func TestClient_core(t *testing.T) {
	opts := realBucket(t)

	t.Run("should commit rows to the bucket, and replay them into an empty cache", func(t *testing.T) {
		db := newDatabase(t, opts)
		a := db.serve(t, "a")
		commit(t, a, func(tx *core.Tx) {
			is.NotError(t, tx.CreateTable(t.Context(), table("t")))
			is.NotError(t, tx.Upsert(t.Context(), "t", values(1, 10)))
			is.NotError(t, tx.Upsert(t.Context(), "t", values(2, 20)))
		})
		commit(t, a, func(tx *core.Tx) {
			is.NotError(t, tx.Upsert(t.Context(), "t", values(3, 30)))
			deleted, err := tx.Delete(t.Context(), "t", values(1))
			is.NotError(t, err)
			is.True(t, deleted)
		})
		const want = "t: 2,20 | 3,30"
		is.Equal(t, want, rows(t, a))
		is.NotError(t, a.Close(t.Context()))

		// The bucket holds the log: a manifest without a lease, whose head is the second of two
		// commit objects.
		m := db.manifest(t)
		is.True(t, m.Lease == nil, "the manifest names a holder after the close")
		commits := db.commits(t)
		is.Equal(t, 2, len(commits), fmt.Sprint(commits))
		is.True(t, slices.ContainsFunc(commits, func(key string) bool { return strings.HasSuffix(key, "/"+m.Head.String()) }),
			fmt.Sprint("the head ", m.Head, " is not among ", commits))

		b := db.serve(t, "b")
		is.Equal(t, want, rows(t, b), "the empty cache replayed another state")
		is.NotError(t, b.Close(t.Context()))

		a = db.serve(t, "a")
		is.Equal(t, want, rows(t, a), "the cache at the head opened at another state")
	})

	t.Run("should hand the lease to a waiting instance when the holder closes, which then sees every commit", func(t *testing.T) {
		db := newDatabase(t, opts)
		a := db.serve(t, "a")
		b := db.open(t, "b")
		commit(t, a, func(tx *core.Tx) {
			is.NotError(t, tx.CreateTable(t.Context(), table("t")))
			is.NotError(t, tx.Upsert(t.Context(), "t", values(1, 10)))
		})

		// While a holds the lease, b is a spare and serves nothing.
		rd, err := b.Reader(t.Context())
		is.NotError(t, err)
		defer func() { is.NotError(t, rd.Close(context.WithoutCancel(t.Context()))) }()
		_, err = rd.Read(t.Context())
		is.Error(t, core.ErrNoLease, err)
		_, err = b.Begin(t.Context())
		is.Error(t, core.ErrNoLease, err)

		is.NotError(t, a.Close(t.Context()))
		is.NotError(t, b.Wait(t.Context()))
		is.Equal(t, "t: 1,10", rows(t, b))
		commit(t, b, func(tx *core.Tx) {
			is.NotError(t, tx.Upsert(t.Context(), "t", values(2, 20)))
		})
		is.NotError(t, b.Close(t.Context()))

		// The first cache is one commit behind, and catches up.
		a = db.serve(t, "a")
		is.Equal(t, "t: 1,10 | 2,20", rows(t, a))
	})

	t.Run("should refuse a commit whose manifest swap loses to another writer, and keep the other writer's commit", func(t *testing.T) {
		db := newDatabase(t, opts)
		seen := &refusals{Store: db.c}
		a := db.openOn(t, "a", seen)
		is.NotError(t, a.Wait(t.Context()))
		commit(t, a, func(tx *core.Tx) {
			is.NotError(t, tx.CreateTable(t.Context(), table("t")))
			is.NotError(t, tx.Upsert(t.Context(), "t", values(1, 10)))
		})
		tx, err := a.Begin(t.Context())
		is.NotError(t, err)
		is.NotError(t, tx.Upsert(t.Context(), "t", values(2, 20)))

		// No instance takes a lease that is held, so the test releases a's lease by hand, as an
		// operator could, and b takes it and commits while a still holds it as far as a knows.
		db.release(t)
		b := db.serve(t, "b")
		commit(t, b, func(tx *core.Tx) {
			is.NotError(t, tx.Upsert(t.Context(), "t", values(3, 30)))
		})
		is.NotError(t, b.Close(t.Context()))

		// The manifest changed under a, so the store refuses a's swap, and the commit fails with
		// the temporary error of an instance without the lease, and not as an unknown outcome. The
		// refused swap is the commit's, unless a renewal came first, after the lease's two thirds,
		// and was refused itself, so that the commit sent none.
		err = tx.Commit(t.Context())
		is.Error(t, core.ErrNoLease, err)
		is.True(t, !errors.Is(err, core.ErrOutcomeUnknown), fmt.Sprint(err))
		is.True(t, seen.changed.Load() > 0, "the store refused no swap of a")

		// a takes the free lease again, and serves b's commit, without its own.
		is.NotError(t, a.Wait(t.Context()))
		is.Equal(t, "t: 1,10 | 3,30", rows(t, a))
		is.NotError(t, a.Close(t.Context()))
		c := db.serve(t, "c")
		is.Equal(t, "t: 1,10 | 3,30", rows(t, c))
	})
}

// database of the storage core under a new prefix of a real bucket, with its caches in a
// temporary directory.
type database struct {
	c      *s3store.Client
	raw    *s3.Client
	bucket string
	prefix string
	dir    string
	host   host.Host
}

func newDatabase(t *testing.T, opts s3store.Options) *database {
	t.Helper()
	c, raw := realClient(t, opts)
	return &database{
		c:      c,
		raw:    raw,
		bucket: opts.Bucket,
		prefix: newPrefix(t, raw, opts.Bucket) + "db",
		dir:    t.TempDir(),
		host:   host.New(),
	}
}

// open an instance of the database with the cache of the given name, which is closed when the test
// ends. Its lease lasts ten minutes, so that it is renewed only by its commits during a test, and a
// spare watches the manifest four times a second, so that it takes a lease that was released soon.
func (db *database) open(t *testing.T, cache string) *core.DB {
	t.Helper()
	return db.openOn(t, cache, db.c)
}

// openOn opens an instance that reaches the bucket through s.
func (db *database) openOn(t *testing.T, cache string, s store.Store) *core.DB {
	t.Helper()
	d, err := core.Open(t.Context(), db.host, s, filepath.Join(db.dir, cache+".db"), db.prefix,
		core.Options{Lease: 10 * time.Minute, Watch: 250 * time.Millisecond})
	is.NotError(t, err)
	t.Cleanup(func() {
		// The context of the test is done when its cleanup runs.
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_ = d.Close(ctx)
	})
	return d
}

// serve opens an instance, and waits until it serves.
func (db *database) serve(t *testing.T, cache string) *core.DB {
	t.Helper()
	d := db.open(t, cache)
	is.NotError(t, d.Wait(t.Context()))
	return d
}

// manifestKey of the database.
func (db *database) manifestKey() string {
	return db.prefix + "/manifest.json"
}

// manifest of the database, and its version.
func (db *database) manifest(t *testing.T) format.Manifest {
	t.Helper()
	m, _ := db.manifestVersion(t)
	return m
}

func (db *database) manifestVersion(t *testing.T) (format.Manifest, store.Version) {
	t.Helper()
	body, v, err := db.c.Get(t.Context(), db.manifestKey())
	is.NotError(t, err)
	data, err := io.ReadAll(body)
	_ = body.Close()
	is.NotError(t, err)
	m, err := format.ParseManifest(data)
	is.NotError(t, err)
	return m, v
}

// release the lease in the manifest, whoever holds it, with a swap. A renewal that comes between
// the read and the swap makes the swap fail, and the release is tried again, up to ten times.
func (db *database) release(t *testing.T) {
	t.Helper()
	var err error
	for range 10 {
		m, v := db.manifestVersion(t)
		m.Lease = nil
		data, marshalErr := m.Marshal()
		is.NotError(t, marshalErr)
		_, err = db.c.Swap(t.Context(), db.manifestKey(), v, bytes.NewReader(data), new(sha256.Sum256(data)))
		if !errors.Is(err, store.ErrChanged) {
			break
		}
	}
	is.NotError(t, err)
}

// commits are the keys of the commit objects of the database in the bucket.
func (db *database) commits(t *testing.T) []string {
	t.Helper()
	var keys []string
	pages := s3.NewListObjectsV2Paginator(db.raw, &s3.ListObjectsV2Input{Bucket: aws.String(db.bucket), Prefix: aws.String(db.prefix + "/commits/")})
	for pages.HasMorePages() {
		page, err := pages.NextPage(t.Context())
		is.NotError(t, err)
		for _, o := range page.Contents {
			keys = append(keys, aws.ToString(o.Key))
		}
	}
	return keys
}

// refusals of a store: it counts the swaps that the store refused with [store.ErrChanged].
type refusals struct {
	store.Store
	changed atomic.Int32
}

func (r *refusals) Swap(ctx context.Context, key string, from store.Version, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	v, err := r.Store.Swap(ctx, key, from, content, checksum)
	if errors.Is(err, store.ErrChanged) {
		r.changed.Add(1)
	}
	return v, err
}

// commit a write transaction of d that f makes.
func commit(t *testing.T, d *core.DB, f func(tx *core.Tx)) {
	t.Helper()
	tx, err := d.Begin(t.Context())
	is.NotError(t, err)
	f(tx)
	is.NotError(t, tx.Commit(t.Context()))
}

// table of the given name, with the integer columns k and v, of which k is the primary key.
func table(name string) *s4qlpb.CreateTable {
	return s4qlpb.CreateTable_builder{
		Table: new(name),
		Columns: []*s4qlpb.Column{
			s4qlpb.Column_builder{Name: new("k"), Type: new(s4qlpb.Type_TYPE_INT)}.Build(),
			s4qlpb.Column_builder{Name: new("v"), Type: new(s4qlpb.Type_TYPE_INT)}.Build(),
		},
		PrimaryKey: []uint32{0},
	}.Build()
}

// values of integers.
func values(vs ...int64) []*s4qlpb.Value {
	values := make([]*s4qlpb.Value, len(vs))
	for i, v := range vs {
		values[i] = s4qlpb.Value_builder{Integer: new(v)}.Build()
	}
	return values
}

// rows that d serves, as each table's name and its rows in the order of a scan, as in
// "t: 1,10 | 2,20", one table to a line.
func rows(t *testing.T, d *core.DB) string {
	t.Helper()
	rd, err := d.Reader(t.Context())
	is.NotError(t, err)
	defer func() { is.NotError(t, rd.Close(t.Context())) }()
	r, err := rd.Read(t.Context())
	is.NotError(t, err)
	defer func() { is.NotError(t, r.Close(t.Context())) }()
	tables, err := r.Tables(t.Context())
	is.NotError(t, err)
	var lines []string
	for _, ct := range tables {
		var rows []string
		for values, err := range r.Scan(t.Context(), ct.GetTable()) {
			is.NotError(t, err)
			var vs []string
			for _, v := range values {
				vs = append(vs, fmt.Sprint(v.GetInteger()))
			}
			rows = append(rows, strings.Join(vs, ","))
		}
		lines = append(lines, ct.GetTable()+": "+strings.Join(rows, " | "))
	}
	return strings.Join(lines, "\n")
}
