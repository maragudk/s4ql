package storetest_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sim"
	"maragu.dev/s4ql/internal/store"
	"maragu.dev/s4ql/internal/store/simstore"
	"maragu.dev/s4ql/internal/store/storetest"
)

// recorder is a [storetest.T] that records failures instead of reporting them.
type recorder struct {
	mu       sync.Mutex
	failures []string
}

func (r *recorder) Helper() {}

func (r *recorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

// wrongStore wraps a correct client and breaks it in one way.
type wrongStore struct {
	name string
	wrap func(c store.Store) store.Store
	// finds is the case of the suite that must find it, among any others that do.
	finds string
}

func TestCases(t *testing.T) {
	t.Run("should pass every case against a correct store", func(t *testing.T) {
		found := failures(t, 5, func(c store.Store) store.Store { return c })
		is.Equal(t, 0, len(found), fmt.Sprint(found))
	})

	t.Run("should pass every case against a store that applies writes on an ended context and fails a get of a missing key with ErrNotFound", func(t *testing.T) {
		found := failures(t, 5, func(c store.Store) store.Store { return &appliesEnded{Store: c} })
		is.Equal(t, 0, len(found), fmt.Sprint(found))
	})

	const endedCause = "should not wrap the cause of the end of a context in the error of a call or of a read of its content"

	for _, wrong := range []wrongStore{
		{
			name:  "a swap that ignores the version it is from",
			wrap:  func(c store.Store) store.Store { return &ignoreVersion{Store: c} },
			finds: "should fail a swap from an older version with ErrChanged, and keep the object",
		},
		{
			name:  "a create that overwrites an object that is there",
			wrap:  func(c store.Store) store.Store { return &overwrite{Store: c} },
			finds: "should fail a create where an object is with ErrExists, and keep the object",
		},
		{
			name:  "a read that serves what it read first",
			wrap:  func(c store.Store) store.Store { return &stale{Store: c, seen: map[string]seen{}} },
			finds: "should reflect in a read of any client every write that returned before it",
		},
		{
			name:  "a write that drops its checksum",
			wrap:  func(c store.Store) store.Store { return &dropChecksum{Store: c} },
			finds: "should refuse a create and a swap whose content does not match its checksum with ErrChecksum",
		},
		{
			name:  "a swap that creates where no object is",
			wrap:  func(c store.Store) store.Store { return &swapCreates{Store: c} },
			finds: "should fail a swap where no object is with ErrNotFound, and create nothing",
		},
		{
			name:  "keys that differ only in the case of their letters taken as one",
			wrap:  func(c store.Store) store.Store { return &renamed{Store: c, rename: strings.ToLower} },
			finds: identity,
		},
		{
			name: "keys that differ only in a doubled slash taken as one",
			wrap: func(c store.Store) store.Store {
				return &renamed{Store: c, rename: func(key string) string {
					for strings.Contains(key, "//") {
						key = strings.ReplaceAll(key, "//", "/")
					}
					return key
				}}
			},
			finds: identity,
		},
		{
			name: "long keys cut short",
			wrap: func(c store.Store) store.Store {
				return &renamed{Store: c, rename: func(key string) string { return key[:min(len(key), 1000)] }}
			},
			finds: identity,
		},
		{
			name:  "errors that wrap the cause of the end of the context",
			wrap:  func(c store.Store) store.Store { return &wrapsCause{Store: c} },
			finds: endedCause,
		},
		{
			name:  "content reads that wrap the cause of the end of the context",
			wrap:  func(c store.Store) store.Store { return &wrapsBodyCause{Store: c} },
			finds: endedCause,
		},
		{
			name:  "a get that succeeds on a context that is already canceled",
			wrap:  func(c store.Store) store.Store { return &ignoresCanceled{Store: c} },
			finds: endedCause,
		},
		{
			name:  "errors that leak ErrNotFound from the cause of the end of the context",
			wrap:  func(c store.Store) store.Store { return &leaksSentinel{Store: c, sentinel: store.ErrNotFound} },
			finds: endedCause,
		},
		{
			name:  "errors that leak ErrExists from the cause of the end of the context",
			wrap:  func(c store.Store) store.Store { return &leaksSentinel{Store: c, sentinel: store.ErrExists} },
			finds: endedCause,
		},
		{
			name:  "errors that leak ErrChanged from the cause of the end of the context",
			wrap:  func(c store.Store) store.Store { return &leaksSentinel{Store: c, sentinel: store.ErrChanged} },
			finds: endedCause,
		},
		{
			name:  "errors that leak ErrChecksum from the cause of the end of the context",
			wrap:  func(c store.Store) store.Store { return &leaksSentinel{Store: c, sentinel: store.ErrChecksum} },
			finds: endedCause,
		},
		{
			name:  "errors that leak ErrTooLarge from the cause of the end of the context",
			wrap:  func(c store.Store) store.Store { return &leaksSentinel{Store: c, sentinel: store.ErrTooLarge} },
			finds: endedCause,
		},
		{
			name:  "a swap that returns an empty version",
			wrap:  func(c store.Store) store.Store { return &emptySwapVersion{Store: c} },
			finds: "should give each read its own content, unchanged by a later write",
		},
	} {
		t.Run("should fail for "+wrong.name, func(t *testing.T) {
			found := failures(t, 5, wrong.wrap)
			var names []string
			for name, failures := range found {
				names = append(names, name)
				t.Logf("%v: %v", name, failures[0])
			}
			slices.Sort(names)
			is.True(t, slices.Contains(names, wrong.finds), fmt.Sprint("the cases that failed: ", names))
		})
	}
}

// ignoreVersion swaps from whatever version is there.
type ignoreVersion struct{ store.Store }

func (s *ignoreVersion) Swap(ctx context.Context, key string, _ store.Version, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	for {
		body, v, err := s.Get(ctx, key)
		if err != nil {
			return "", err
		}
		_ = body.Close()
		next, err := s.Store.Swap(ctx, key, v, content, checksum)
		if !errors.Is(err, store.ErrChanged) {
			return next, err
		}
		if _, err := content.Seek(0, io.SeekStart); err != nil {
			return "", err
		}
	}
}

// overwrite swaps where a create finds an object.
type overwrite struct{ store.Store }

func (s *overwrite) Create(ctx context.Context, key string, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	start, err := content.Seek(0, io.SeekCurrent)
	if err != nil {
		return "", err
	}
	v, err := s.Store.Create(ctx, key, content, checksum)
	if !errors.Is(err, store.ErrExists) {
		return v, err
	}
	body, from, err := s.Get(ctx, key)
	if err != nil {
		return "", err
	}
	_ = body.Close()
	if _, err := content.Seek(start, io.SeekStart); err != nil {
		return "", err
	}
	return s.Swap(ctx, key, from, content, checksum)
}

// stale serves the first content it read of a key from then on.
type stale struct {
	store.Store
	mu   sync.Mutex
	seen map[string]seen
}

type seen struct {
	content []byte
	version store.Version
}

func (s *stale) Get(ctx context.Context, key string) (io.ReadCloser, store.Version, error) {
	s.mu.Lock()
	old, ok := s.seen[key]
	s.mu.Unlock()
	if ok {
		return io.NopCloser(bytes.NewReader(old.content)), old.version, nil
	}
	body, v, err := s.Store.Get(ctx, key)
	if err != nil {
		return nil, "", err
	}
	data, err := io.ReadAll(body)
	_ = body.Close()
	if err != nil {
		return nil, "", err
	}
	s.mu.Lock()
	s.seen[key] = seen{content: data, version: v}
	s.mu.Unlock()
	return io.NopCloser(bytes.NewReader(data)), v, nil
}

// dropChecksum writes without the checksum it is given.
type dropChecksum struct{ store.Store }

func (s *dropChecksum) Create(ctx context.Context, key string, content io.ReadSeeker, _ *store.Checksum) (store.Version, error) {
	return s.Store.Create(ctx, key, content, nil)
}

func (s *dropChecksum) Swap(ctx context.Context, key string, from store.Version, content io.ReadSeeker, _ *store.Checksum) (store.Version, error) {
	return s.Store.Swap(ctx, key, from, content, nil)
}

// swapCreates creates the object that a swap finds missing.
type swapCreates struct{ store.Store }

func (s *swapCreates) Swap(ctx context.Context, key string, from store.Version, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	start, err := content.Seek(0, io.SeekCurrent)
	if err != nil {
		return "", err
	}
	v, err := s.Store.Swap(ctx, key, from, content, checksum)
	if !errors.Is(err, store.ErrNotFound) {
		return v, err
	}
	if _, err := content.Seek(start, io.SeekStart); err != nil {
		return "", err
	}
	return s.Create(ctx, key, content, checksum)
}

// identity is the name of the case of the suite that tells keys apart that stores may take as one.
const identity = "should keep apart keys that differ only in the case of a letter, in a doubled slash, or in their last byte at the longest length"

// renamed passes on each call with the key that rename makes of it, as a store does that takes some
// keys as one.
type renamed struct {
	store.Store
	rename func(key string) string
}

func (s *renamed) Get(ctx context.Context, key string) (io.ReadCloser, store.Version, error) {
	return s.Store.Get(ctx, s.rename(key))
}

func (s *renamed) Create(ctx context.Context, key string, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	return s.Store.Create(ctx, s.rename(key), content, checksum)
}

func (s *renamed) Swap(ctx context.Context, key string, from store.Version, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	return s.Store.Swap(ctx, s.rename(key), from, content, checksum)
}

// failures of each case of the suite against the simulated store under seeds, with each client
// wrapped by wrap, by the name of the case.
func failures(t *testing.T, seeds int, wrap func(store.Store) store.Store) map[string][]string {
	t.Helper()
	found := map[string][]string{}
	for _, c := range storetest.Cases() {
		r := &recorder{}
		for seed := range uint64(seeds) {
			synctest.Test(t, func(t *testing.T) {
				s := sim.New(seed, sim.Options{Jitter: 10 * time.Millisecond})
				st := simstore.New(s, simstore.Options{Latency: 50 * time.Millisecond})
				err := s.Run(func(ctx context.Context) {
					c.Run(r, ctx, storetest.Env{
						Host:   s,
						Client: func(name string) store.Store { return wrap(st.Client(name, nil)) },
					})
				})
				is.NotError(t, err)
			})
		}
		if len(r.failures) > 0 {
			found[c.Name] = r.failures
		}
	}
	return found
}

// wrapsCause wraps the cause of the end of a call's context in the error of the call, as net/http
// can.
type wrapsCause struct{ store.Store }

func (s *wrapsCause) Get(ctx context.Context, key string) (io.ReadCloser, store.Version, error) {
	body, v, err := s.Store.Get(ctx, key)
	return body, v, s.wrap(ctx, err)
}

func (s *wrapsCause) Create(ctx context.Context, key string, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	v, err := s.Store.Create(ctx, key, content, checksum)
	return v, s.wrap(ctx, err)
}

func (s *wrapsCause) Swap(ctx context.Context, key string, from store.Version, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	v, err := s.Store.Swap(ctx, key, from, content, checksum)
	return v, s.wrap(ctx, err)
}

func (s *wrapsCause) wrap(ctx context.Context, err error) error {
	if err == nil || ctx.Err() == nil {
		return err
	}
	return fmt.Errorf("%w: %w", err, context.Cause(ctx))
}

// wrapsBodyCause wraps the cause of the end of a read's context in the error of reading its
// content, while leaving the errors of calls alone.
type wrapsBodyCause struct{ store.Store }

func (s *wrapsBodyCause) Get(ctx context.Context, key string) (io.ReadCloser, store.Version, error) {
	body, v, err := s.Store.Get(ctx, key)
	if err != nil {
		return nil, "", err
	}
	return &bodyWithCause{ReadCloser: body, ctx: ctx}, v, nil
}

type bodyWithCause struct {
	io.ReadCloser
	ctx context.Context
}

func (b *bodyWithCause) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && b.ctx.Err() != nil {
		return n, fmt.Errorf("%w: %w", err, context.Cause(b.ctx))
	}
	return n, err
}

// ignoresCanceled serves a get whose context is already canceled, with content that can be read,
// instead of failing it. A get that would fail anyway still falls through with ctx, so that only
// the demand that such a get fails catches this wrapper.
type ignoresCanceled struct{ store.Store }

func (s *ignoresCanceled) Get(ctx context.Context, key string) (io.ReadCloser, store.Version, error) {
	if ctx.Err() != nil {
		if body, v, err := s.Store.Get(context.WithoutCancel(ctx), key); err == nil {
			return body, v, nil
		}
	}
	return s.Store.Get(ctx, key)
}

// appliesEnded applies a create or a swap whose context has already ended and reports its outcome,
// and fails a get of a key with no object with [store.ErrNotFound] whatever its context, all of
// which the contract allows.
type appliesEnded struct{ store.Store }

func (s *appliesEnded) Get(ctx context.Context, key string) (io.ReadCloser, store.Version, error) {
	if ctx.Err() != nil {
		body, _, err := s.Store.Get(context.WithoutCancel(ctx), key)
		if errors.Is(err, store.ErrNotFound) {
			return nil, "", err
		}
		if err == nil {
			_ = body.Close()
		}
	}
	return s.Store.Get(ctx, key)
}

func (s *appliesEnded) Create(ctx context.Context, key string, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	if ctx.Err() != nil {
		ctx = context.WithoutCancel(ctx)
	}
	return s.Store.Create(ctx, key, content, checksum)
}

func (s *appliesEnded) Swap(ctx context.Context, key string, from store.Version, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	if ctx.Err() != nil {
		ctx = context.WithoutCancel(ctx)
	}
	return s.Store.Swap(ctx, key, from, content, checksum)
}

// leaksSentinel returns sentinel, without wrapping the cause or its text, when the cause of the end
// of a call's context matches sentinel.
type leaksSentinel struct {
	store.Store
	sentinel error
}

func (s *leaksSentinel) Get(ctx context.Context, key string) (io.ReadCloser, store.Version, error) {
	body, v, err := s.Store.Get(ctx, key)
	return body, v, s.leak(ctx, err)
}

func (s *leaksSentinel) Create(ctx context.Context, key string, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	v, err := s.Store.Create(ctx, key, content, checksum)
	return v, s.leak(ctx, err)
}

func (s *leaksSentinel) Swap(ctx context.Context, key string, from store.Version, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	v, err := s.Store.Swap(ctx, key, from, content, checksum)
	return v, s.leak(ctx, err)
}

func (s *leaksSentinel) leak(ctx context.Context, err error) error {
	if err == nil || ctx.Err() == nil || !errors.Is(context.Cause(ctx), s.sentinel) {
		return err
	}
	return fmt.Errorf("leaked: %w", s.sentinel)
}

// emptySwapVersion returns an empty version on a swap that succeeds.
type emptySwapVersion struct{ store.Store }

func (s *emptySwapVersion) Swap(ctx context.Context, key string, from store.Version, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	// simstore panics on a swap from an empty version, so pass a non-empty version onward.
	if from == "" {
		from = "empty"
	}
	_, err := s.Store.Swap(ctx, key, from, content, checksum)
	return "", err
}
