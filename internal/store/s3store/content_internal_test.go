package s3store

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace/noop"
	"maragu.dev/is"
)

// blockingReader signals when a read or seek enters, waits until released, and tracks active and
// finished calls.
type blockingReader struct {
	io.ReadSeeker
	entered  chan struct{}
	release  chan struct{}
	active   atomic.Int32
	finished atomic.Bool
}

func (b *blockingReader) block() {
	b.active.Add(1)
	close(b.entered)
	<-b.release
}

func (b *blockingReader) Read(p []byte) (int, error) {
	b.block()
	defer b.active.Add(-1)
	n, err := b.ReadSeeker.Read(p)
	b.finished.Store(true)
	return n, err
}

func (b *blockingReader) Seek(offset int64, whence int) (int64, error) {
	b.block()
	defer b.active.Add(-1)
	pos, err := b.ReadSeeker.Seek(offset, whence)
	b.finished.Store(true)
	return pos, err
}

func TestGuard(t *testing.T) {
	t.Run("should pass reads and seeks through until it is closed, and none after", func(t *testing.T) {
		g := &guard{r: strings.NewReader("data")}
		_, err := g.Seek(1, io.SeekStart)
		is.NotError(t, err)
		data, err := io.ReadAll(g)
		is.NotError(t, err)
		is.Equal(t, "ata", string(data))

		g.close()
		_, err = g.Seek(0, io.SeekStart)
		is.True(t, errors.Is(err, errReturned))
		_, err = g.Read(make([]byte, 1))
		is.True(t, errors.Is(err, errReturned))
	})

	for _, test := range []struct {
		name string
		op   func(g *guard) error
	}{
		{
			name: "should wait in close for a read that is in progress",
			op: func(g *guard) error {
				buf := make([]byte, 4)
				n, err := g.Read(buf)
				if err != nil {
					return err
				}
				if got := string(buf[:n]); got != "data" {
					return fmt.Errorf("unexpected data: %q", got)
				}
				return nil
			},
		},
		{
			name: "should wait in close for a seek that is in progress",
			op: func(g *guard) error {
				pos, err := g.Seek(2, io.SeekStart)
				if err != nil {
					return err
				}
				if pos != 2 {
					return fmt.Errorf("unexpected seek position: %v", pos)
				}
				return nil
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			entered := make(chan struct{})
			release := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			r := &blockingReader{
				ReadSeeker: strings.NewReader("data"),
				entered:    entered,
				release:    release,
			}
			g := &guard{r: r}

			opDone := make(chan struct{})
			var opErr error
			go func() {
				defer close(opDone)
				opErr = test.op(g)
			}()
			defer func() {
				unblock()
				<-opDone
			}()
			select {
			case <-entered:
			case <-opDone:
				t.Fatalf("operation returned before entering reader: %v", opErr)
			}

			closed := make(chan struct{})
			go func() {
				g.close()
				close(closed)
			}()
			select {
			case <-closed:
				t.Fatal("close returned while an operation was still in progress")
			case <-time.After(10 * time.Millisecond):
			}
			is.Equal(t, int32(1), r.active.Load())
			is.True(t, !r.finished.Load())

			unblock()
			<-closed
			is.Equal(t, int32(0), r.active.Load())
			is.True(t, r.finished.Load())
			<-opDone
			is.NotError(t, opErr)

			_, err := g.Read(make([]byte, 1))
			is.True(t, errors.Is(err, errReturned))
			_, err = g.Seek(0, io.SeekStart)
			is.True(t, errors.Is(err, errReturned))
		})
	}
}

func TestBody(t *testing.T) {
	c := &Client{log: discard(), tracer: noop.NewTracerProvider().Tracer("")}

	t.Run("should fail content that ends before the length of the answer", func(t *testing.T) {
		b := &body{r: c.start(t.Context(), opGet, "k"), body: io.NopCloser(strings.NewReader("short")), size: 10}
		_, err := io.ReadAll(b)
		is.True(t, errors.Is(err, io.ErrUnexpectedEOF), err.Error())
		is.NotError(t, b.Close())
	})

	t.Run("should fail content that is longer than the length of the answer", func(t *testing.T) {
		b := &body{r: c.start(t.Context(), opGet, "k"), body: io.NopCloser(strings.NewReader("longer than five")), size: 5}
		_, err := io.ReadAll(b)
		is.True(t, err != nil)
		is.NotError(t, b.Close())
	})

	t.Run("should end with io.EOF after content of the length of the answer", func(t *testing.T) {
		b := &body{r: c.start(t.Context(), opGet, "k"), body: io.NopCloser(strings.NewReader("exact")), size: 5}
		data, err := io.ReadAll(b)
		is.NotError(t, err)
		is.Equal(t, "exact", string(data))
		_, err = b.Read(make([]byte, 1))
		is.True(t, errors.Is(err, io.EOF))
		is.NotError(t, b.Close())
	})
}
