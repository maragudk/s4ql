package core_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/host"
	"maragu.dev/s4ql/internal/store"
)

// errScripted is the error of a request that a [scriptStore] made fail without an answer, so that
// its outcome is unknown to the caller.
var errScripted = errors.New("scripted fault")

// what a [scriptStore] does to a request.
type what int

const (
	// pass the request on.
	pass what = iota
	// drop the request: it is not applied, and the caller gets an error without an answer.
	drop
	// lose the answer: the request is applied, and the caller gets an error without an answer.
	lose
	// conflict: a swap is not applied, and refused as changed, as a store may refuse one that
	// races another write.
	conflict
	// hang: the request is not applied, and the caller gets no answer until its context ends.
	hang
	// outlast: the request is not applied, and the caller gets no answer until its context ends, and then
	// an error that does not come from that end, as of a request that failed just before it.
	outlast
	// stick: the request is not applied now, the caller gets an error without an answer, and the
	// test applies the request later with [scriptStore.deliver].
	stick
	// hold the answer: the request is applied now, or the object is read now, and the caller gets
	// the answer after a delay.
	hold
	// late: a write arrives after a delay, and is applied or refused then, and answered.
	late
	// corrupt the content of a get: one of its bytes is changed.
	corrupt
	// unlike: the content of a get ends with the error of one that does not match the checksum of the store.
	unlike
	// breakOff the content of a get after half of it, with an error.
	breakOff
	// trickle the content of a get: it comes in eight parts, each after the delay, or not at all once
	// the context of the get has ended.
	trickle
	// stall the content of a get after half of it, until the context of the get ends.
	stall
	// missing: a get finds no object, and a swap finds none to replace.
	missing
	// mismatch: a write is not applied, and refused because its content does not have its checksum.
	mismatch
)

// rule of a [scriptStore]: what to do to the next times requests of the operation op ("get",
// "create", or "swap", or any if it is empty) whose key contains key.
type rule struct {
	op    string
	key   string
	what  what
	times int
	// delay of the answer, for hold, of the request, for late, or of each part of the content, for trickle.
	delay time.Duration
	// skip is the number of matching requests that pass before the rule holds.
	skip int
	// find is what corrupt looks for in the content: it changes the first byte of it. If it is
	// empty, corrupt changes the byte in the middle of the content.
	find string
}

// scriptStore is a store that does to requests what a test tells it, and passes the others on to
// the store behind it. It is for scenarios that a test spells out, where the simulated store
// draws its faults from a seed.
type scriptStore struct {
	store.Store

	mu    sync.Mutex
	rules []*rule
	// seen are the requests, each as its operation and its key.
	seen []string
	// stuck are the requests that stick, each ready to be applied.
	stuck []func() error
	// unchecked are the keys of the writes that came without the checksum of their content.
	unchecked []string
	// swaps are the contents of the swaps of the manifest, in the order in which they were sent.
	swaps []string
	// creates are the contents of the creates, in the order in which they were sent.
	creates []string
}

func newScriptStore(s store.Store) *scriptStore {
	return &scriptStore{Store: s}
}

// on the next times requests of op whose key contains key, do w, with the delay if w is hold, late, or trickle. A
// negative times means every request from now on.
func (s *scriptStore) on(op, key string, w what, times int, delay ...time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := &rule{op: op, key: key, what: w, times: times}
	if len(delay) > 0 {
		r.delay = delay[0]
	}
	s.rules = append(s.rules, r)
}

// after n more requests of any kind, do w to the next times of them, with a delay of a second if w is hold.
func (s *scriptStore) after(n int, w what, times int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rules = append(s.rules, &rule{what: w, times: times, delay: time.Second, skip: n})
}

// total is the number of requests seen.
func (s *scriptStore) total() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.seen)
}

// damage the next times downloads whose key contains key: the first byte of find in the content
// is changed.
func (s *scriptStore) damage(key, find string, times int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rules = append(s.rules, &rule{op: "get", key: key, what: corrupt, times: times, find: find})
}

// check that a write came with the checksum of its content.
func (s *scriptStore) check(key string, data []byte, checksum *store.Checksum) {
	if checksum == nil || *checksum != sha256.Sum256(data) {
		s.mu.Lock()
		s.unchecked = append(s.unchecked, key)
		s.mu.Unlock()
	}
}

// clear the rules.
func (s *scriptStore) clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rules = nil
}

// requests that s has seen so far, each as its operation and its key.
func (s *scriptStore) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.seen)
}

// count the requests seen of op whose key contains key.
func (s *scriptStore) count(op, key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int
	for _, seen := range s.seen {
		if seenOp, seenKey, _ := strings.Cut(seen, " "); seenOp == op && strings.Contains(seenKey, key) {
			n++
		}
	}
	return n
}

// deliver the requests that stuck, in the order in which they were sent, and return the error of
// each.
func (s *scriptStore) deliver() []error {
	s.mu.Lock()
	stuck := s.stuck
	s.stuck = nil
	s.mu.Unlock()
	var errs []error
	for _, apply := range stuck {
		errs = append(errs, apply())
	}
	return errs
}

// match the request with a rule, and use the rule up.
func (s *scriptStore) match(op, key string) rule {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = append(s.seen, op+" "+key)
	for _, r := range s.rules {
		if (r.op == op || r.op == "") && strings.Contains(key, r.key) && r.times != 0 {
			if r.skip > 0 {
				r.skip--
				continue
			}
			if r.times > 0 {
				r.times--
			}
			return *r
		}
	}
	return rule{}
}

// write a create or a swap as its rule says, where apply applies it.
func (s *scriptStore) write(ctx context.Context, r rule, apply func(ctx context.Context) (store.Version, error)) (store.Version, error) {
	switch r.what {
	case drop:
		return "", errScripted
	case lose:
		if _, err := apply(ctx); err != nil && !errors.Is(err, store.ErrChanged) && !errors.Is(err, store.ErrExists) {
			return "", err
		}
		return "", errScripted
	case conflict:
		return "", fmt.Errorf("scripted conflict: %w", store.ErrChanged)
	case mismatch:
		return "", fmt.Errorf("scripted mismatch: %w", store.ErrChecksum)
	case missing:
		return "", fmt.Errorf("scripted: %w", store.ErrNotFound)
	case hang:
		<-ctx.Done()
		return "", fmt.Errorf("%w: %w", errScripted, ctx.Err())
	case outlast:
		<-ctx.Done()
		return "", errScripted
	case stick:
		s.mu.Lock()
		s.stuck = append(s.stuck, func() error {
			_, err := apply(context.WithoutCancel(ctx))
			return err
		})
		s.mu.Unlock()
		return "", errScripted
	case late:
		select {
		case <-time.After(r.delay):
		case <-ctx.Done():
			return "", fmt.Errorf("%w: %w", errScripted, ctx.Err())
		}
	case hold:
		version, err := apply(ctx)
		select {
		case <-time.After(r.delay):
			return version, err
		case <-ctx.Done():
			return "", fmt.Errorf("%w: %w", errScripted, ctx.Err())
		}
	}
	return apply(ctx)
}

func (s *scriptStore) Create(ctx context.Context, key string, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	data, err := io.ReadAll(content)
	if err != nil {
		return "", err
	}
	s.check(key, data, checksum)
	s.mu.Lock()
	s.creates = append(s.creates, string(data))
	s.mu.Unlock()
	return s.write(ctx, s.match("create", key), func(ctx context.Context) (store.Version, error) {
		return s.Store.Create(ctx, key, bytes.NewReader(data), checksum)
	})
}

func (s *scriptStore) Swap(ctx context.Context, key string, from store.Version, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	data, err := io.ReadAll(content)
	if err != nil {
		return "", err
	}
	s.check(key, data, checksum)
	s.mu.Lock()
	s.swaps = append(s.swaps, string(data))
	s.mu.Unlock()
	return s.write(ctx, s.match("swap", key), func(ctx context.Context) (store.Version, error) {
		return s.Store.Swap(ctx, key, from, bytes.NewReader(data), checksum)
	})
}

func (s *scriptStore) Get(ctx context.Context, key string) (io.ReadCloser, store.Version, error) {
	r := s.match("get", key)
	switch r.what {
	case drop:
		return nil, "", errScripted
	case hang:
		<-ctx.Done()
		return nil, "", fmt.Errorf("%w: %w", errScripted, ctx.Err())
	case outlast:
		<-ctx.Done()
		return nil, "", errScripted
	case missing:
		return nil, "", fmt.Errorf("scripted: %w", store.ErrNotFound)
	}
	body, version, err := s.Store.Get(ctx, key)
	if r.what == hold {
		select {
		case <-time.After(r.delay):
		case <-ctx.Done():
			return nil, "", fmt.Errorf("%w: %w", errScripted, ctx.Err())
		}
	}
	if err != nil || !slices.Contains([]what{corrupt, unlike, breakOff, trickle, stall}, r.what) {
		return body, version, err
	}
	data, err := io.ReadAll(body)
	_ = body.Close()
	if err != nil {
		return nil, "", err
	}
	if r.what == corrupt {
		at := len(data) / 2
		if r.find != "" {
			at = bytes.Index(data, []byte(r.find))
		}
		data[at] ^= 0x01
		return io.NopCloser(bytes.NewReader(data)), version, nil
	}
	switch r.what {
	case unlike:
		return io.NopCloser(io.MultiReader(bytes.NewReader(data), errReader{err: fmt.Errorf("scripted: %w", store.ErrChecksum)})), version, nil
	case trickle:
		return &slowBody{ctx: ctx, data: data, part: len(data)/8 + 1, delay: r.delay}, version, nil
	case stall:
		return &slowBody{ctx: ctx, data: data[:len(data)/2+1], part: len(data)/2 + 1, stalls: true}, version, nil
	}
	return io.NopCloser(io.MultiReader(bytes.NewReader(data[:len(data)/2]), errReader{})), version, nil
}

// slowBody is the content of a get that comes in parts, each after a delay. It stalls after the last part,
// if it is told so, and ends otherwise.
type slowBody struct {
	ctx    context.Context
	data   []byte
	part   int
	delay  time.Duration
	stalls bool
}

func (b *slowBody) Read(p []byte) (int, error) {
	arrived := time.After(b.delay)
	if len(b.data) == 0 {
		if !b.stalls {
			return 0, io.EOF
		}
		arrived = nil
	}
	if err := b.ctx.Err(); err != nil {
		return 0, fmt.Errorf("%w: %w", errScripted, err)
	}
	select {
	case <-arrived:
	case <-b.ctx.Done():
		return 0, fmt.Errorf("%w: %w", errScripted, b.ctx.Err())
	}
	n := copy(p[:min(len(p), b.part)], b.data)
	b.data = b.data[n:]
	return n, nil
}

func (b *slowBody) Close() error {
	return nil
}

// errReader fails every read, with err or [errScripted].
type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	return 0, errScripted
}

// hookHost is a host whose wall clock a test moves, and which calls yielding, if it is set, at each yield, with
// its site.
type hookHost struct {
	host.Host
	// ahead is how far the wall clock is ahead of the one behind it.
	ahead    atomic.Int64
	yielding func(site string)
}

func (h *hookHost) Wall() time.Time {
	return h.Host.Wall().Add(time.Duration(h.ahead.Load()))
}

func (h *hookHost) Yield(ctx context.Context, site string) {
	if h.yielding != nil {
		h.yielding(site)
	}
	h.Host.Yield(ctx, site)
}

// lossHandler is a handler of a logger that stands still at the event of the loss of the lease, which closes
// lost, until resume is closed.
type lossHandler struct {
	lost, resume chan struct{}
}

func (h *lossHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *lossHandler) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *lossHandler) WithGroup(string) slog.Handler            { return h }
func (h *lossHandler) Handle(_ context.Context, r slog.Record) error {
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == core.AttrTransition && a.Value.String() == "lost" {
			close(h.lost)
			<-h.resume
		}
		return true
	})
	return nil
}

// bubble runs f in a bubble of testing/synctest, with a calm store and a host with real
// goroutines on the bubble's fake clock, so that a test moves the time by sleeping.
func bubble(t *testing.T, f func(t *testing.T, w *world)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		f(t, newWorld(t))
	})
}

// manifest of the world's database as the store has it now.
func (w *world) manifest(t *testing.T) format.Manifest {
	t.Helper()
	data, _, ok := w.store.Object("db/manifest.json")
	is.True(t, ok, "the store has no manifest")
	m, err := format.ParseManifest(data)
	is.NotError(t, err)
	return m
}
