package core_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/sqlite/faultvfs"
	"maragu.dev/s4ql/internal/store"
	"maragu.dev/s4ql/internal/store/s3test"
)

// recorder is a handler that keeps the events of an instance, each as its attributes by name, with
// its name under "event", its level under "level", the value of [callerKey] in its context, if
// there is one, under "caller", and the ID of the span of its context, if there is one, under
// "span".
type recorder struct {
	// minimum level of the events that it takes, or nil for every level.
	minimum slog.Leveler

	mu     sync.Mutex
	events []map[string]any
	attrs  []slog.Attr
	root   *recorder
}

// callerKey is the key of a value that a test puts into the context of a call.
type callerKey struct{}

func (r *recorder) logger() *slog.Logger {
	return slog.New(r)
}

func (r *recorder) rootOf() *recorder {
	if r.root != nil {
		return r.root
	}
	return r
}

func (r *recorder) Enabled(_ context.Context, level slog.Level) bool {
	minimum := r.rootOf().minimum
	return minimum == nil || level >= minimum.Level()
}

func (r *recorder) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &recorder{root: r.rootOf(), attrs: append(slices.Clone(r.attrs), attrs...)}
}

func (r *recorder) WithGroup(string) slog.Handler { return r }

func (r *recorder) Handle(ctx context.Context, record slog.Record) error {
	event := map[string]any{"event": record.Message, "level": record.Level}
	if caller := ctx.Value(callerKey{}); caller != nil {
		event["caller"] = caller
	}
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		event["span"] = sc.SpanID()
	}
	for _, a := range r.attrs {
		event[a.Key] = a.Value.Any()
	}
	record.Attrs(func(a slog.Attr) bool {
		if a.Key != "" {
			event[a.Key] = a.Value.Any()
		}
		return true
	})
	root := r.rootOf()
	root.mu.Lock()
	defer root.mu.Unlock()
	root.events = append(root.events, event)
	return nil
}

// named events, in the order in which they were logged.
func (r *recorder) named(name string) []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	var events []map[string]any
	for _, event := range r.events {
		if event["event"] == name {
			events = append(events, event)
		}
	}
	return events
}

// with the given value of an attribute, among the events of a name.
func (r *recorder) with(name, attr string, value any) []map[string]any {
	var events []map[string]any
	for _, event := range r.named(name) {
		if event[attr] == value {
			events = append(events, event)
		}
	}
	return events
}

// at is the value of the attribute of the event with the given name, as text.
func at(event map[string]any, name string) string {
	return fmt.Sprint(event[name])
}

// levelOf the event.
func levelOf(event map[string]any) slog.Level {
	level, _ := event["level"].(slog.Level)
	return level
}

// all events.
func (r *recorder) all() []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.events)
}

func TestEvents(t *testing.T) {
	t.Run("should log one event for each unit of work, with its outcome and what is known about it", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			events := &recorder{}
			s := newScriptStore(w.client())
			// A refusal for lack of the lease, before the instance has it. The store hangs before the
			// instance opens, so that the lease task cannot read the manifest first.
			s.on("get", "manifest", hang, 1)
			d := w.openOn(t, "a", s, core.Options{Logger: events.logger()})
			is.Error(t, core.ErrNoLease, readErr(t, d))
			refusals := events.named(core.EventRefusal)
			is.Equal(t, 1, len(refusals))
			is.Equal(t, "refused", at(refusals[0], core.AttrOutcome))
			is.Equal(t, "read", at(refusals[0], core.AttrOperation))
			is.Equal(t, "not_holder", at(refusals[0], core.AttrReason))
			is.Equal(t, slog.LevelDebug, levelOf(refusals[0]))

			// The lease is taken.
			is.NotError(t, d.Wait(t.Context()))
			taken := events.with(core.EventLease, core.AttrTransition, "taken")
			is.Equal(t, 1, len(taken))
			is.Equal(t, "taken", at(taken[0], core.AttrOutcome))
			is.Equal(t, fmt.Sprint(d.ID()), at(taken[0], "lease.holder"))
			is.Equal(t, fmt.Sprint(30*time.Second), at(taken[0], "lease.duration"))
			is.Equal(t, slog.LevelInfo, levelOf(taken[0]))

			// A commit, with the name of its commit object, its size, and the time of each phase.
			transact(t, d, create("t1", 1, "k"), upsert("t1", 1), upsert("t1", 2), note("insert"))
			commits := events.named(core.EventCommit)
			is.Equal(t, 1, len(commits))
			is.Equal(t, "committed", at(commits[0], core.AttrOutcome))
			is.Equal(t, slog.LevelDebug, levelOf(commits[0]))
			is.Equal(t, fmt.Sprint(w.manifest(t).Head.String()), at(commits[0], core.AttrCommit))
			is.Equal(t, "0000000000000000000000000000000000000000000000000000000000000000", at(commits[0], "commit.parent"))
			is.Equal(t, fmt.Sprint(int64(3)), at(commits[0], "commit.changes"))
			is.Equal(t, fmt.Sprint(int64(1)), at(commits[0], "commit.annotations"))
			is.Equal(t, fmt.Sprint(int64(2)), at(commits[0], "attempts"))
			is.True(t, commits[0]["commit.bytes"].(int64) > 0)
			for _, phase := range []string{"duration.total", "duration.spool", "duration.upload", "duration.swap", "duration.cache"} {
				_, ok := commits[0][phase].(time.Duration)
				is.True(t, ok, phase)
			}

			// A commit of nothing, and a commit that is refused.
			transact(t, d)
			empty := events.with(core.EventCommit, core.AttrOutcome, "empty")
			is.Equal(t, 1, len(empty))
			is.Equal(t, slog.LevelDebug, levelOf(empty[0]))

			// The lease is renewed.
			time.Sleep(21 * time.Second)
			renewed := events.with(core.EventLease, core.AttrTransition, "renewed")
			is.Equal(t, 1, len(renewed))
			is.Equal(t, "renewed", at(renewed[0], core.AttrOutcome))
			is.Equal(t, fmt.Sprint(int64(1)), at(renewed[0], "attempts"))
			is.Equal(t, slog.LevelDebug, levelOf(renewed[0]))

			// A renewal whose outcome is unknown, and how it was settled.
			s.on("swap", "manifest", lose, 1)
			time.Sleep(22 * time.Second)
			unknownRenewals := events.with(core.EventLease, core.AttrOutcome, "unknown")
			is.Equal(t, 1, len(unknownRenewals))
			is.Equal(t, slog.LevelWarn, levelOf(unknownRenewals[0]))
			unknown := events.named(core.EventUnknown)
			is.Equal(t, 1, len(unknown))
			is.Equal(t, slog.LevelWarn, levelOf(unknown[0]))
			is.Equal(t, "renewal", at(unknown[0], core.AttrUnknownKind))
			is.Equal(t, "renewed", at(unknown[0], core.AttrOutcome))
			is.Equal(t, fmt.Sprint(int64(2)), at(unknown[0], "attempts"))

			// A commit whose outcome is unknown when its caller gives up, and how it was settled.
			tx, err := d.Begin(t.Context())
			is.NotError(t, err)
			upsert("t1", 3)(t, tx)
			s.on("swap", "manifest", stick, 1)
			s.on("swap", "", drop, -1)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			is.Error(t, core.ErrOutcomeUnknown, tx.Commit(ctx))
			cancel()
			unknownCommits := events.with(core.EventCommit, core.AttrOutcome, "unknown")
			is.Equal(t, 1, len(unknownCommits))
			is.Equal(t, slog.LevelWarn, levelOf(unknownCommits[0]))
			is.Error(t, core.ErrNoLease, readErr(t, d))
			is.Equal(t, 1, len(events.with(core.EventRefusal, core.AttrReason, "outcome_unknown")))
			s.clear()
			is.NotError(t, d.Wait(t.Context()))
			settled := events.with(core.EventUnknown, core.AttrUnknownKind, "commit")
			is.Equal(t, 1, len(settled))
			is.Equal(t, "not_committed", at(settled[0], core.AttrOutcome))
			is.Equal(t, slog.LevelWarn, levelOf(settled[0]))
			is.True(t, settled[0][core.AttrCommit] != nil)

			// The lease is lost to another instance, which catches up.
			s.on("swap", "", drop, -1)
			s.on("get", "", drop, -1)
			other := &recorder{}
			b := w.serve(t, "b", core.Options{Logger: other.logger()})
			caught := other.named(core.EventCatchUp)
			is.Equal(t, 1, len(caught))
			is.Equal(t, "caught_up", at(caught[0], core.AttrOutcome))
			is.Equal(t, slog.LevelInfo, levelOf(caught[0]))
			is.Equal(t, fmt.Sprint(int64(1)), at(caught[0], "catch_up.commits"))
			is.Equal(t, fmt.Sprint(w.manifest(t).Head.String()), at(caught[0], "catch_up.to"))
			object, _, ok := w.store.Object(commitKey("db", w.manifest(t).Head))
			is.True(t, ok)
			is.Equal(t, fmt.Sprint(len(object)), at(caught[0], core.AttrBytes))
			is.Equal(t, fmt.Sprint(d.ID()), at(other.with(core.EventLease, core.AttrTransition, "taken")[0], "lease.previous_holder"))
			s.clear()
			time.Sleep(6 * time.Second)
			lost := events.with(core.EventLease, core.AttrTransition, "lost")
			is.Equal(t, 1, len(lost))
			is.Equal(t, "lost", at(lost[0], core.AttrOutcome))
			is.Equal(t, slog.LevelInfo, levelOf(lost[0]))
			is.Equal(t, fmt.Sprint(b.ID()), at(lost[0], "lease.holder"))

			// The lease is released, and the instance stops.
			is.NotError(t, b.Close(t.Context()))
			released := other.with(core.EventLease, core.AttrTransition, "released")
			is.Equal(t, 1, len(released))
			is.Equal(t, "released", at(released[0], core.AttrOutcome))
			is.Equal(t, slog.LevelInfo, levelOf(released[0]))
			stops := other.named(core.EventStop)
			is.Equal(t, 1, len(stops))
			is.Equal(t, "closed", at(stops[0], core.AttrOutcome))
			is.Equal(t, slog.LevelInfo, levelOf(stops[0]))

			// Every event names the database and the instance, and every name is lowercase with dots
			// and underscores.
			name := regexp.MustCompile(`^[a-z_]+(\.[a-z_]+)*$`)
			for _, event := range slices.Concat(events.all(), other.all()) {
				is.Equal(t, "db", at(event, core.AttrPrefix))
				is.True(t, at(event, core.AttrInstance) == d.ID() || at(event, core.AttrInstance) == b.ID())
				is.True(t, event[core.AttrOutcome] != nil, fmt.Sprint(event))
				for attr := range event {
					is.True(t, name.MatchString(attr), attr)
				}
			}
		})
	})

	t.Run("should log nothing at the level Info after it has started, while it is healthy, commits, and renews", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			events := &recorder{minimum: slog.LevelInfo}
			d := w.open(t, "a", core.Options{Logger: events.logger()})
			is.NotError(t, d.Wait(t.Context()))
			is.Equal(t, 1, len(events.with(core.EventLease, core.AttrTransition, "taken")))
			started := len(events.all())

			transact(t, d, create("t1", 1, "k"), upsert("t1", 1))
			for i := range 10 {
				transact(t, d, upsert("t1", i))
				transact(t, d)
				_ = read(t, d)
				// The lease task renews the lease 20 seconds after the last commit.
				time.Sleep(21 * time.Second)
			}
			is.Equal(t, started, len(events.all()), fmt.Sprint(events.all()[started:]))

			// The same instance logs the same work at the level Debug.
			debug := &recorder{minimum: slog.LevelDebug}
			b := w.open(t, "b", core.Options{Logger: debug.logger()})
			is.NotError(t, d.Close(t.Context()))
			is.NotError(t, b.Wait(t.Context()))
			transact(t, b, upsert("t1", 1))
			time.Sleep(25 * time.Second)
			is.Equal(t, 1, len(debug.with(core.EventCommit, core.AttrOutcome, "committed")))
			is.True(t, len(debug.with(core.EventLease, core.AttrTransition, "renewed")) > 0, "no renewal is logged at the level Debug")
		})
	})

	t.Run("should log the events of a call with the context of its caller, and those of the lease task with the context of Open", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			events := &recorder{}
			s := newScriptStore(w.client())
			s.on("get", "manifest", hang, 1)
			opened := context.WithValue(t.Context(), callerKey{}, "open")
			d, err := core.Open(opened, w.host, s, filepath.Join(w.dir, "a.db"), "db", core.Options{Logger: events.logger()})
			is.NotError(t, err)

			is.Error(t, core.ErrNoLease, startErr(context.WithValue(t.Context(), callerKey{}, "read"), d))
			_, err = d.Begin(context.WithValue(t.Context(), callerKey{}, "begin"))
			is.Error(t, core.ErrNoLease, err)
			refusals := events.named(core.EventRefusal)
			is.Equal(t, 2, len(refusals))
			is.Equal(t, "read", at(refusals[0], "caller"))
			is.Equal(t, "begin", at(refusals[1], "caller"))

			is.NotError(t, d.Wait(t.Context()))
			is.Equal(t, "open", at(events.with(core.EventLease, core.AttrTransition, "taken")[0], "caller"))

			tx, err := d.Begin(t.Context())
			is.NotError(t, err)
			create("t1", 1, "k")(t, tx)
			is.NotError(t, tx.Commit(context.WithValue(t.Context(), callerKey{}, "commit")))
			commits := events.named(core.EventCommit)
			is.Equal(t, 1, len(commits))
			is.Equal(t, "commit", at(commits[0], "caller"))

			is.NotError(t, d.Close(context.WithValue(t.Context(), callerKey{}, "close")))
			is.Equal(t, "close", at(events.named(core.EventStop)[0], "caller"))
		})
	})

	t.Run("should log nothing and work when no logger is given", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t1", 1, "k"))
		is.Equal(t, "t1(k*0): ", read(t, d))
	})

	// Each unit is one whose request the test holds until the close of the instance ends its context.
	units := []struct {
		name string
		// start an instance on the store s, which does what to the request of the unit, and return it once the
		// request is held. The database holds a commit.
		start func(t *testing.T, w *world, s *scriptStore, what what, o core.Options) *core.DB
		// span of the unit, and the attributes that tell it from others.
		span  string
		attrs []string
	}{
		{name: "a renewal of the lease", span: core.SpanLease, attrs: []string{core.AttrTransition, "renewed", core.AttrOutcome, "unknown"},
			start: func(t *testing.T, w *world, s *scriptStore, what what, o core.Options) *core.DB {
				d := w.openOn(t, "a", s, o)
				is.NotError(t, d.Wait(t.Context()))
				s.on("swap", "manifest", what, 1)
				elapse(21 * time.Second)
				return d
			}},
		{name: "a renewal of the lease during a catch-up", span: core.SpanLease, attrs: []string{core.AttrTransition, "renewed", core.AttrOutcome, "unknown"},
			start: func(t *testing.T, w *world, s *scriptStore, what what, o core.Options) *core.DB {
				s.on("get", "commits", trickle, 1, 10*time.Second)
				// The first swap takes the lease.
				s.rules = append(s.rules, &rule{op: "swap", key: "manifest", what: what, times: 1, skip: 1})
				d := w.openOn(t, "a", s, o)
				elapse(21 * time.Second)
				return d
			}},
		{name: "the renewal of the lease that names a snapshot", span: core.SpanLease, attrs: []string{core.AttrTransition, "renewed", core.AttrOutcome, "unknown"},
			start: func(t *testing.T, w *world, s *scriptStore, what what, o core.Options) *core.DB {
				o.SnapshotCommits = 1
				s.rules = append(s.rules, &rule{op: "swap", key: "manifest", what: what, times: 1, skip: 1})
				d := w.openOn(t, "a", s, o)
				is.NotError(t, d.Wait(t.Context()))
				synctest.Wait()
				return d
			}},
		{name: "the release of the lease by an instance that has stopped", span: core.SpanLease, attrs: []string{core.AttrTransition, "released", core.AttrOutcome, "failed"},
			start: func(t *testing.T, w *world, s *scriptStore, what what, o core.Options) *core.DB {
				faults := failSpools(&o)
				d := w.openOn(t, "a", s, o)
				is.NotError(t, d.Wait(t.Context()))
				s.on("swap", "manifest", what, 1)
				faults.failReads("commit", 1)
				tx, err := d.Begin(t.Context())
				is.NotError(t, err)
				create("t2", 1, "k")(t, tx)
				is.Error(t, core.ErrStopped, tx.Commit(t.Context()))
				synctest.Wait()
				return d
			}},
		{name: "a read of the manifest", span: core.SpanWatch, attrs: []string{core.AttrOutcome, "failed"},
			start: func(t *testing.T, w *world, s *scriptStore, what what, o core.Options) *core.DB {
				s.on("get", "manifest", what, 1)
				d := w.openOn(t, "a", s, o)
				synctest.Wait()
				return d
			}},
	}
	for _, unit := range units {
		for _, test := range []struct {
			name  string
			what  what
			level slog.Level
			code  codes.Code
		}{
			{name: "at Info, and as no error on its span, when a close cuts its request off", what: hang, level: slog.LevelInfo, code: codes.Unset},
			{name: "at Warn, and as an error on its span, when its request fails for another reason during a close", what: outlast, level: slog.LevelWarn, code: codes.Error},
		} {
			t.Run("should report "+unit.name+" "+test.name, func(t *testing.T) {
				bubble(t, func(t *testing.T, w *world) {
					first := w.serve(t, "first", core.Options{})
					transact(t, first, create("t1", 1, "k"))
					is.NotError(t, first.Close(t.Context()))

					spans := s3test.Trace(t)
					events := &recorder{}
					d := unit.start(t, w, newScriptStore(w.client()), test.what, core.Options{Logger: events.logger(), Tracer: spans.Tracer()})
					before := len(events.all())
					is.NotError(t, d.Close(t.Context()))

					found := spansNamed(spans, unit.span, unit.attrs...)
					is.Equal(t, 1, len(found), "spans of the unit")
					is.Equal(t, test.code, found[0].Status().Code)
					cut := 0
					for _, event := range events.all()[before:] {
						if unit.span == core.SpanLease && event["span"] == found[0].SpanContext().SpanID() {
							cut++
							is.Equal(t, test.level, levelOf(event), fmt.Sprint(event))
							agree(t, event, found[0])
							continue
						}
						is.True(t, levelOf(event) <= slog.LevelInfo, fmt.Sprint(event))
					}
					if unit.span == core.SpanLease {
						is.Equal(t, 1, cut, "events of the unit")
					}
					is.True(t, w.manifest(t).Lease == nil, "the lease is not released")
				})
			})
		}
	}

	for _, test := range []struct {
		name string
		// op and key of the request that the store holds until the close ends its context, and what it gives then.
		op, key string
		err     error
		event   string
		span    string
		level   slog.Level
		code    codes.Code
	}{
		{name: "a catch-up at Info, and as no error on its span, when a close cuts its request off",
			op: "get", key: "/commits/", event: core.EventCatchUp, span: core.SpanCatchUp, level: slog.LevelInfo, code: codes.Unset},
		{name: "a snapshot at Info, and as no error on its span, when a close cuts its request off",
			op: "create", key: "/snapshots/", event: core.EventSnapshot, span: core.SpanSnapshot, level: slog.LevelInfo, code: codes.Unset},
		{name: "a snapshot at Warn, and as an error on its span, when the store refuses its object during a close",
			op: "create", key: "/snapshots/", err: store.ErrTooLarge, event: core.EventSnapshot, span: core.SpanSnapshot, level: slog.LevelWarn, code: codes.Error},
	} {
		t.Run("should report "+test.name, func(t *testing.T) {
			bubble(t, func(t *testing.T, w *world) {
				first := w.serve(t, "first", core.Options{})
				transact(t, first, create("t1", 1, "k"))
				is.NotError(t, first.Close(t.Context()))

				spans := s3test.Trace(t)
				events := &recorder{}
				s := &heldStore{Store: w.client(), op: test.op, key: test.key, err: test.err}
				d := w.openOn(t, "a", s, core.Options{SnapshotCommits: 1, Logger: events.logger(), Tracer: spans.Tracer()})
				synctest.Wait()
				is.NotError(t, d.Close(t.Context()))

				failed := events.with(test.event, core.AttrOutcome, "failed")
				is.Equal(t, 1, len(failed), "events of the unit")
				is.Equal(t, test.level, levelOf(failed[0]), fmt.Sprint(failed[0]))
				found := spansNamed(spans, test.span, core.AttrOutcome, "failed")
				is.Equal(t, 1, len(found), "spans of the unit")
				is.Equal(t, test.code, found[0].Status().Code)
				agree(t, failed[0], found[0])
			})
		})
	}
}

// heldStore gives no answer to a request of the kind op, "get" or "create", for an object whose key contains key,
// until the context of the request ends. The request then fails with err, or with the error of the context if err is
// nil.
type heldStore struct {
	store.Store
	op, key string
	err     error
}

func (s *heldStore) hold(ctx context.Context) error {
	<-ctx.Done()
	if s.err != nil {
		return s.err
	}
	return ctx.Err()
}

func (s *heldStore) Get(ctx context.Context, key string) (io.ReadCloser, store.Version, error) {
	if s.op == "get" && strings.Contains(key, s.key) {
		return nil, "", s.hold(ctx)
	}
	return s.Store.Get(ctx, key)
}

func (s *heldStore) Create(ctx context.Context, key string, content io.ReadSeeker, sum *store.Checksum) (store.Version, error) {
	if s.op == "create" && strings.Contains(key, s.key) {
		return "", s.hold(ctx)
	}
	return s.Store.Create(ctx, key, content, sum)
}

// tracedStore starts a span for each request to the store behind it, as a child of the span of the
// request's context, and ends it when the call returns.
type tracedStore struct {
	store.Store
	tracer trace.Tracer
}

func (s *tracedStore) Get(ctx context.Context, key string) (io.ReadCloser, store.Version, error) {
	ctx, span := s.tracer.Start(ctx, "store.get", trace.WithAttributes(attribute.String("key", key)))
	defer span.End()
	return s.Store.Get(ctx, key)
}

func (s *tracedStore) Create(ctx context.Context, key string, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	ctx, span := s.tracer.Start(ctx, "store.create", trace.WithAttributes(attribute.String("key", key)))
	defer span.End()
	return s.Store.Create(ctx, key, content, checksum)
}

func (s *tracedStore) Swap(ctx context.Context, key string, from store.Version, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	ctx, span := s.tracer.Start(ctx, "store.swap", trace.WithAttributes(attribute.String("key", key)))
	defer span.End()
	return s.Store.Swap(ctx, key, from, content, checksum)
}

// openIn opens an instance as [world.openWith] does, with the context ctx.
func (w *world) openIn(t *testing.T, ctx context.Context, cache string, s store.Store, options core.Options) *core.DB {
	t.Helper()
	options.SyncOffByDefault()
	d, err := core.Open(ctx, w.host, s, filepath.Join(w.dir, cache+".db"), "db", options)
	is.NotError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Minute)
		defer cancel()
		_ = d.Close(ctx)
	})
	return d
}

// attrsOf the span, by key.
func attrsOf(span sdktrace.ReadOnlySpan) map[string]any {
	attrs := map[string]any{}
	for _, kv := range span.Attributes() {
		attrs[string(kv.Key)] = kv.Value.AsInterface()
	}
	return attrs
}

// spansNamed are the ended spans with the name, and with the given values of attributes, as pairs
// of a key and a value.
func spansNamed(spans *s3test.Spans, name string, pairs ...string) []sdktrace.ReadOnlySpan {
	var found []sdktrace.ReadOnlySpan
	for _, span := range spans.Ended() {
		if span.Name() != name {
			continue
		}
		attrs, ok := attrsOf(span), true
		for i := 0; i+1 < len(pairs); i += 2 {
			ok = ok && fmt.Sprint(attrs[pairs[i]]) == pairs[i+1]
		}
		if ok {
			found = append(found, span)
		}
	}
	return found
}

// last of the spans, which the test has found to be there.
func last(t *testing.T, spans []sdktrace.ReadOnlySpan) sdktrace.ReadOnlySpan {
	t.Helper()
	if len(spans) == 0 {
		t.Fatal("no such span")
	}
	return spans[len(spans)-1]
}

// children of the span: the names of the ended spans whose parent it is, in the order in which they
// ended, joined by spaces.
func children(spans *s3test.Spans, parent sdktrace.ReadOnlySpan) string {
	var names []string
	for _, span := range spans.Ended() {
		if span.Parent().SpanID() == parent.SpanContext().SpanID() {
			names = append(names, span.Name())
		}
	}
	return strings.Join(names, " ")
}

// failedWith reports whether the span has the status Error with the text, and has recorded an error.
func failedWith(span sdktrace.ReadOnlySpan, text string) bool {
	recorded := false
	for _, e := range span.Events() {
		recorded = recorded || e.Name == "exception"
	}
	return span.Status().Code == codes.Error && span.Status().Description == text && recorded
}

// elapse lets the time d pass in the bubble, and then waits until every goroutine of the bubble is
// blocked, so that a unit of work that starts at the moment that d ends has ended.
func elapse(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

// agree checks that the span of the core agrees with its event: it has the attributes of the
// event, under the same keys, with each duration but the total as milliseconds under the key with
// the suffix _ms, it lasts as long as the event's total, and it has failed if the event is at Warn
// or above.
func agree(t *testing.T, event map[string]any, span sdktrace.ReadOnlySpan) {
	t.Helper()
	attrs := attrsOf(span)
	for key, value := range event {
		switch key {
		case "event", "level", "span", "caller", "error", "duration.total":
			continue
		}
		if d, ok := value.(time.Duration); ok {
			is.Equal[any](t, float64(d)/float64(time.Millisecond), attrs[key+"_ms"], key)
			continue
		}
		is.Equal(t, fmt.Sprint(value), fmt.Sprint(attrs[key]), key)
	}
	_, total := attrs["duration.total"]
	_, totalMS := attrs["duration.total_ms"]
	is.True(t, !total && !totalMS, "the span has the total duration as an attribute")
	if d, ok := event["duration.total"].(time.Duration); ok {
		is.Equal(t, d, span.EndTime().Sub(span.StartTime()), "the duration of the span")
	}
	if levelOf(event) >= slog.LevelWarn {
		is.Equal(t, codes.Error, span.Status().Code, fmt.Sprint(event))
		is.Equal(t, strings.TrimPrefix(span.Name(), "s4ql.")+" failed", span.Status().Description)
	} else {
		is.Equal(t, codes.Unset, span.Status().Code, fmt.Sprint(event))
	}
}

// unitEvents are the events of the units of work that have a span.
var unitEvents = []string{core.EventCommit, core.EventLease, core.EventCatchUp, core.EventCheckpoint, core.EventSnapshot}

// checkTrace checks what holds for every span and event of a test: each span of the core is of the
// kind internal, names the database and one of the instances, and is not in the trace of the span
// opened; it is a root only if it is a unit of the lease task or a commit whose caller has no span,
// and is otherwise a child of a span that is recorded; each request to the store is a child of a
// span of the core; each event of a unit of work carries the span of the unit, which agrees with
// it; and every span that started has ended, once every goroutine of the bubble is blocked.
func checkTrace(t *testing.T, spans *s3test.Spans, opened trace.SpanContext, instances []string, events []map[string]any) {
	t.Helper()
	synctest.Wait()
	for _, span := range spans.Started() {
		is.True(t, !span.EndTime().IsZero(), span.Name()+" has not ended")
	}
	byID := map[trace.SpanID]sdktrace.ReadOnlySpan{}
	for _, span := range spans.Ended() {
		byID[span.SpanContext().SpanID()] = span
	}
	roots := []string{core.SpanLease, core.SpanWatch, core.SpanSettle, core.SpanCatchUp, core.SpanCommit, core.SpanSnapshot}
	for _, span := range spans.Ended() {
		parent, hasParent := byID[span.Parent().SpanID()]
		switch {
		case strings.HasPrefix(span.Name(), "s4ql."):
			is.Equal(t, trace.SpanKindInternal, span.SpanKind(), span.Name())
			is.True(t, span.SpanContext().TraceID() != opened.TraceID(), span.Name()+" is in the trace of the span of Open")
			attrs := attrsOf(span)
			is.Equal(t, "db", attrs[core.AttrPrefix])
			is.True(t, slices.Contains(instances, fmt.Sprint(attrs[core.AttrInstance])), span.Name())
			if !span.Parent().IsValid() {
				is.True(t, slices.Contains(roots, span.Name()), span.Name()+" is a root")
			} else {
				is.True(t, hasParent, span.Name()+" is a child of a span that is not recorded")
			}
		case strings.HasPrefix(span.Name(), "store."):
			is.True(t, hasParent && strings.HasPrefix(parent.Name(), "s4ql."), span.Name()+" is not a child of a span of the core")
		}
	}
	for _, event := range events {
		name := at(event, "event")
		id, ok := event["span"].(trace.SpanID)
		if slices.Contains(unitEvents, name) {
			is.True(t, ok, "the event has no span: "+fmt.Sprint(event))
		}
		if !ok {
			continue
		}
		span, found := byID[id]
		is.True(t, found, "the span of the event is not recorded: "+fmt.Sprint(event))
		// The loss of the lease has no span of its own.
		if !found || event[core.AttrTransition] == "lost" || !slices.Contains(unitEvents, name) {
			continue
		}
		is.Equal(t, "s4ql."+name, span.Name())
		agree(t, event, span)
	}
}

func TestSpans(t *testing.T) {
	t.Run("should trace a snapshot in a trace of its own, with each request and renewal as a child, and say what it holds", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			spans := s3test.Trace(t)
			tracer := spans.Tracer()
			events := &recorder{}
			s := newScriptStore(w.client())
			o := core.Options{Logger: events.logger(), Tracer: tracer, SnapshotCommits: 2}
			o.SnapshotPartSize(1)
			d := w.openIn(t, t.Context(), "a", &tracedStore{Store: s, tracer: tracer}, o)
			is.NotError(t, d.Wait(t.Context()))
			callerCtx, caller := tracer.Start(t.Context(), "caller")
			for i := range 2 {
				tx, err := d.Begin(callerCtx)
				is.NotError(t, err)
				if i == 0 {
					create("t1", 1, "k")(t, tx)
				}
				upsert("t1", i)(t, tx)
				s.on("create", "/snapshots/", hold, 1, 200*time.Millisecond)
				is.NotError(t, tx.Commit(callerCtx))
			}
			caller.End()
			is.NotError(t, d.WaitSnapshot(t.Context()))
			first := last(t, spansNamed(spans, core.SpanSnapshot, core.AttrOutcome, "written"))
			is.True(t, !first.Parent().IsValid())
			is.Equal(t, "store.create store.create store.create s4ql.lease", children(spans, first))
			is.Equal(t, codes.Unset, first.Status().Code)
			name := w.manifest(t).Snapshot
			attrs := attrsOf(first)
			is.Equal[any](t, name.String(), attrs["snapshot.name"])
			is.Equal[any](t, w.manifest(t).Head.String(), attrs[core.AttrCommit])
			_, previous := attrs["snapshot.previous"]
			is.True(t, !previous, "the first snapshot has one before it")
			size := 0
			for _, object := range storedSnapshots(w.store) {
				size += len(object)
			}
			for key, want := range map[string]int64{
				"snapshot.commits_since": 2, "snapshot.tables": 1, "snapshot.rows": 2, "snapshot.parts": 2, "snapshot.parts_reused": 0,
				"snapshot.bytes": int64(size), "snapshot.uploaded_bytes": int64(size), "attempts": 4,
			} {
				is.Equal[any](t, want, attrs[key], key)
			}
			is.True(t, attrs["duration.upload_ms"].(float64) >= 200, "the upload took no time")
			_, swapped := attrs["duration.swap_ms"].(float64)
			is.True(t, swapped)

			// The next one leaves out the parts that this one has, and its event is only for debugging.
			transact(t, d, upsert("t1", 5))
			transact(t, d, upsert("t1", 6))
			is.NotError(t, d.WaitSnapshot(t.Context()))
			second := last(t, spansNamed(spans, core.SpanSnapshot, "snapshot.previous", name.String()))
			is.Equal(t, "store.create store.create store.create s4ql.lease", children(spans, second))
			is.Equal[any](t, int64(2), attrsOf(second)["snapshot.parts_reused"])
			is.Equal[any](t, int64(4), attrsOf(second)["snapshot.parts"])
			is.Equal[any](t, int64(2), attrsOf(second)["snapshot.commits_since"])
			is.True(t, attrsOf(second)["snapshot.uploaded_bytes"].(int64) < attrsOf(second)["snapshot.bytes"].(int64), "the reused parts count as uploaded")
			written := events.with(core.EventSnapshot, core.AttrOutcome, "written")
			is.Equal(t, 2, len(written))
			is.Equal[any](t, slog.LevelDebug, written[0]["level"])
			is.NotError(t, d.Close(t.Context()))

			// An instance that looks at the head and finds that none is due has a span for it, and no event.
			d = w.openIn(t, t.Context(), "a", &tracedStore{Store: s, tracer: tracer}, o)
			is.NotError(t, d.Wait(t.Context()))
			// The lease task looks for a snapshot that is due after it has said that the instance serves.
			synctest.Wait()
			is.NotError(t, d.WaitSnapshot(t.Context()))
			looked := last(t, spansNamed(spans, core.SpanSnapshot, core.AttrOutcome, "not_due"))
			is.Equal(t, "store.get", children(spans, looked))
			is.Equal[any](t, int64(1), attrsOf(looked)["attempts"])
			is.Equal(t, 2, len(events.named(core.EventSnapshot)))

			// One that fails is an event at Warn, and its span has failed.
			s.on("create", "/snapshots/", lose, 1)
			s.on("get", "/snapshots/", corrupt, -1)
			transact(t, d, upsert("t1", 7))
			transact(t, d, upsert("t1", 8))
			is.NotError(t, d.WaitSnapshot(t.Context()))
			is.True(t, failedWith(last(t, spansNamed(spans, core.SpanSnapshot, core.AttrOutcome, "failed")), "snapshot failed"))
			ids := map[string]bool{}
			for _, span := range spansNamed(spans, core.SpanSnapshot) {
				ids[fmt.Sprint(attrsOf(span)[core.AttrInstance])] = true
			}
			checkTrace(t, spans, trace.SpanContext{}, slices.Collect(maps.Keys(ids)), events.all())
		})
	})

	t.Run("should say on the span of a catch-up that it started from a snapshot, and on that of one that could not use it which object was at fault", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			w.seedSnapshot(t, 2)
			named := w.manifest(t).Snapshot.String()
			size := 0
			for _, object := range storedSnapshots(w.store) {
				size += len(object)
			}
			spans := s3test.Trace(t)
			tracer := spans.Tracer()
			events := &recorder{}
			s := newScriptStore(w.client())
			o := core.Options{Logger: events.logger(), Tracer: tracer}
			serve := func(name string) string {
				d := w.openIn(t, t.Context(), name, &tracedStore{Store: s, tracer: tracer}, o)
				is.NotError(t, d.Wait(t.Context()))
				is.NotError(t, d.Close(t.Context()))
				return d.ID()
			}

			s.on("get", "/snapshots/", hold, 1, 200*time.Millisecond)
			ids := []string{serve("a")}
			loaded := last(t, spansNamed(spans, core.SpanCatchUp))
			is.True(t, !loaded.Parent().IsValid())
			// They are the head of the snapshot, the two commit objects after its commit, and its three parts.
			is.Equal(t, "store.get store.get store.get store.get store.get store.get", children(spans, loaded))
			attrs := attrsOf(loaded)
			for key, want := range map[string]any{
				"catch_up.source": "snapshot", "catch_up.commits": int64(2), "snapshot.name": named, "snapshot.rows": int64(3),
				"snapshot.parts": int64(3), "snapshot.bytes": int64(size), "snapshot.downloads": int64(4),
			} {
				is.Equal(t, want, attrs[key], key)
			}
			is.True(t, attrs["duration.snapshot_ms"].(float64) >= 200, "the load took no time")
			is.True(t, attrs["snapshot.unusable"] == nil && attrs["snapshot.object"] == nil, "the span says that the snapshot could not be used")

			// The catch-up from the log has not failed, and says what was wrong with the snapshot.
			s.rules = append(s.rules, &rule{op: "get", key: "/snapshots/", what: missing, times: 1, skip: 1})
			ids = append(ids, serve("b"))
			fell := last(t, spansNamed(spans, core.SpanCatchUp))
			is.Equal(t, codes.Unset, fell.Status().Code)
			unusable := events.named(core.EventUnusable)
			is.Equal(t, 1, len(unusable))
			is.Equal[any](t, fell.SpanContext().SpanID(), unusable[0]["span"])
			attrs = attrsOf(fell)
			for key, want := range map[string]any{
				"catch_up.source": "log", "catch_up.commits": int64(4), "snapshot.name": named, "snapshot.downloads": int64(2),
				"snapshot.unusable": "missing", "snapshot.object": at(unusable[0], "snapshot.object"),
			} {
				is.Equal(t, want, attrs[key], key)
			}
			is.True(t, attrs["snapshot.rows"] == nil && attrs["snapshot.parts"] == nil, "the span counts what was not loaded")
			checkTrace(t, spans, trace.SpanContext{}, ids, events.all())
		})
	})

	t.Run("should trace each unit of work with a span that agrees with its event, in the trace of its caller or in one of its own", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			spans := s3test.Trace(t)
			tracer := spans.Tracer()
			events := &recorder{}
			s := newScriptStore(w.client())
			o := core.Options{Logger: events.logger(), Tracer: tracer}
			o.CheckpointAfter(1)
			opened, open := tracer.Start(t.Context(), "open")
			d := w.openIn(t, opened, "a", &tracedStore{Store: s, tracer: tracer}, o)
			open.End()
			is.NotError(t, d.Wait(t.Context()))

			// The lease is taken, in a trace of its own, after a watch that read the manifest in
			// another, and that started at the same moment, for the event of the take counts the
			// read.
			taken := last(t, spansNamed(spans, core.SpanLease, core.AttrTransition, "taken"))
			is.True(t, !taken.Parent().IsValid())
			is.Equal(t, 30000.0, attrsOf(taken)["lease.duration_ms"])
			is.Equal(t, "store.create", children(spans, taken))
			taking := last(t, spansNamed(spans, core.SpanWatch, core.AttrOutcome, "taking"))
			is.True(t, !taking.Parent().IsValid())
			is.Equal(t, "store.get", children(spans, taking))
			is.Equal(t, taking.StartTime(), taken.StartTime())
			is.True(t, taking.SpanContext().TraceID() != taken.SpanContext().TraceID())

			// A commit is a child of its caller's span, and its checkpoint a child of it.
			callerCtx, caller := tracer.Start(t.Context(), "caller")
			tx, err := d.Begin(t.Context())
			is.NotError(t, err)
			create("t1", 1, "k")(t, tx)
			upsert("t1", 1)(t, tx)
			note("insert")(t, tx)
			// The upload takes 300 milliseconds, so that the phases and the span have a length.
			s.on("create", "commits", hold, 1, 300*time.Millisecond)
			is.NotError(t, tx.Commit(callerCtx))
			caller.End()
			commit := last(t, spansNamed(spans, core.SpanCommit, core.AttrOutcome, "committed"))
			is.Equal(t, caller.SpanContext().SpanID(), commit.Parent().SpanID())
			is.Equal(t, caller.SpanContext().TraceID(), commit.SpanContext().TraceID())
			is.Equal[any](t, 300.0, attrsOf(commit)["duration.upload_ms"])
			is.Equal(t, 300*time.Millisecond, commit.EndTime().Sub(commit.StartTime()))
			for _, phase := range []string{"duration.spool_ms", "duration.swap_ms", "duration.cache_ms"} {
				_, ok := attrsOf(commit)[phase].(float64)
				is.True(t, ok, phase)
			}
			is.Equal(t, "store.create store.swap s4ql.checkpoint", children(spans, commit))
			is.Equal(t, "checkpointed", attrsOf(last(t, spansNamed(spans, core.SpanCheckpoint)))[core.AttrOutcome])

			// A commit of nothing has not failed, and one that is refused has.
			transact(t, d)
			is.Equal(t, codes.Unset, last(t, spansNamed(spans, core.SpanCommit, core.AttrOutcome, "empty")).Status().Code)
			tx, err = d.Begin(t.Context())
			is.NotError(t, err)
			is.NotError(t, tx.Savepoint(t.Context()))
			is.True(t, tx.Commit(t.Context()) != nil)
			is.True(t, failedWith(last(t, spansNamed(spans, core.SpanCommit, core.AttrOutcome, "not_committed")), "commit failed"))

			// A renewal is a root, with its swap as a child.
			elapse(21 * time.Second)
			renewed := last(t, spansNamed(spans, core.SpanLease, core.AttrTransition, "renewed"))
			is.True(t, !renewed.Parent().IsValid())
			is.Equal(t, "store.swap", children(spans, renewed))
			is.Equal(t, codes.Unset, renewed.Status().Code)

			// A renewal whose outcome is unknown has failed, and the one that settles it carries how.
			s.on("swap", "manifest", lose, 1)
			elapse(22 * time.Second)
			is.True(t, failedWith(last(t, spansNamed(spans, core.SpanLease, core.AttrOutcome, "unknown")), "lease failed"))
			settledRenewal := attrsOf(last(t, spansNamed(spans, core.SpanLease, "unknown.kind", "renewal")))
			is.Equal(t, "renewed", settledRenewal["unknown.outcome"])
			is.Equal(t, "renewed", settledRenewal[core.AttrOutcome])
			is.Equal[any](t, int64(2), settledRenewal["unknown.attempts"])
			settledEvent := events.with(core.EventUnknown, core.AttrUnknownKind, "renewal")
			is.Equal(t, 1, len(settledEvent))
			took := settledEvent[0]["duration.total"].(time.Duration)
			is.True(t, took > 0)
			is.Equal[any](t, float64(took)/float64(time.Millisecond), settledRenewal["unknown.duration_ms"])

			// A commit whose outcome is unknown has failed, and the lease task settles it in a trace
			// of its own, with a renewal as a child.
			tx, err = d.Begin(t.Context())
			is.NotError(t, err)
			upsert("t1", 3)(t, tx)
			s.on("swap", "manifest", stick, 1)
			s.on("swap", "", drop, -1)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			is.Error(t, core.ErrOutcomeUnknown, tx.Commit(ctx))
			cancel()
			is.True(t, failedWith(last(t, spansNamed(spans, core.SpanCommit, core.AttrOutcome, "unknown")), "commit failed"))
			s.clear()
			is.NotError(t, d.Wait(t.Context()))
			settledCommit := last(t, spansNamed(spans, core.SpanLease, "unknown.kind", "commit"))
			is.Equal(t, "not_committed", attrsOf(settledCommit)["unknown.outcome"])
			is.True(t, attrsOf(settledCommit)[core.AttrCommit] != nil)
			var settle sdktrace.ReadOnlySpan
			for _, span := range spansNamed(spans, core.SpanSettle) {
				if span.SpanContext().SpanID() == settledCommit.Parent().SpanID() {
					settle = span
				}
			}
			if settle == nil {
				t.Fatal("the renewal that settles the commit is not a child of a settling")
			}
			is.True(t, !settle.Parent().IsValid())
			is.Equal(t, "unchanged", attrsOf(settle)[core.AttrOutcome])
			is.Equal(t, "store.get s4ql.lease", children(spans, settle))

			// Another instance watches the manifest, takes the lease, and catches up, each in a trace
			// of its own, with a checkpoint as a child of the catch-up.
			s.on("swap", "", drop, -1)
			s.on("get", "", drop, -1)
			other := &recorder{}
			ob := core.Options{Logger: other.logger(), Tracer: tracer}
			ob.CheckpointAfter(1)
			// The first read of the manifest fails, which is a watch that failed.
			sb := newScriptStore(w.client())
			sb.on("get", "manifest", drop, 1)
			b := w.openIn(t, t.Context(), "b", &tracedStore{Store: sb, tracer: tracer}, ob)
			is.NotError(t, b.Wait(t.Context()))
			is.True(t, failedWith(last(t, spansNamed(spans, core.SpanWatch, core.AttrInstance, b.ID(), core.AttrOutcome, "failed")), "watch failed"))
			watched := last(t, spansNamed(spans, core.SpanWatch, core.AttrInstance, b.ID(), core.AttrOutcome, "waiting"))
			is.True(t, !watched.Parent().IsValid())
			is.Equal(t, "waiting", attrsOf(watched)[core.AttrOutcome])
			is.Equal[any](t, d.ID(), attrsOf(watched)["lease.holder"])
			is.Equal(t, "store.get", children(spans, watched))
			is.Equal(t, codes.Unset, watched.Status().Code)
			takenB := last(t, spansNamed(spans, core.SpanLease, core.AttrInstance, b.ID(), core.AttrTransition, "taken"))
			is.Equal[any](t, d.ID(), attrsOf(takenB)["lease.previous_holder"])
			caught := last(t, spansNamed(spans, core.SpanCatchUp))
			is.True(t, !caught.Parent().IsValid())
			is.Equal[any](t, int64(1), attrsOf(caught)["catch_up.commits"])
			is.Equal[any](t, int64(1), attrsOf(caught)["catch_up.downloads"])
			is.True(t, attrsOf(caught)["catch_up.spooled_bytes"].(int64) > 0)
			is.True(t, attrsOf(caught)["duration.walk_ms"].(float64) >= 0)
			is.Equal(t, "store.get s4ql.checkpoint", children(spans, caught))

			// The first instance finds that it has lost the lease when it renews.
			s.clear()
			elapse(6 * time.Second)
			lost := last(t, spansNamed(spans, core.SpanLease, core.AttrInstance, d.ID(), core.AttrTransition, "lost"))
			is.Equal(t, "lost", attrsOf(lost)[core.AttrOutcome])
			is.Equal[any](t, b.ID(), attrsOf(lost)["lease.holder"])
			is.Equal(t, codes.Unset, lost.Status().Code)

			// The release of a close is a child of the span of the close.
			closeCtx, closing := tracer.Start(t.Context(), "close")
			is.NotError(t, b.Close(closeCtx))
			closing.End()
			released := last(t, spansNamed(spans, core.SpanLease, core.AttrTransition, "released"))
			is.Equal(t, closing.SpanContext().SpanID(), released.Parent().SpanID())
			is.Equal(t, "released", attrsOf(released)[core.AttrOutcome])
			is.Equal(t, "store.get store.swap", children(spans, released))

			checkTrace(t, spans, open.SpanContext(), []string{d.ID(), b.ID()}, slices.Concat(events.all(), other.all()))
		})
	})

	t.Run("should run the lease task in traces of its own, none of them in the trace of the span in the context of Open", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			spans := s3test.Trace(t)
			tracer := spans.Tracer()
			events := &recorder{}
			opened, open := tracer.Start(t.Context(), "open")
			d := w.openIn(t, opened, "a", &tracedStore{Store: w.client(), tracer: tracer}, core.Options{Logger: events.logger(), Tracer: tracer})
			is.NotError(t, d.Wait(t.Context()))
			elapse(50 * time.Second)
			open.End()

			is.True(t, len(spansNamed(spans, core.SpanLease, core.AttrTransition, "renewed")) >= 2, "the lease was not renewed")
			for _, span := range spans.Ended() {
				if span.Name() != "open" {
					is.True(t, span.SpanContext().TraceID() != open.SpanContext().TraceID(), span.Name()+" is in the trace of the span of Open")
				}
			}
			checkTrace(t, spans, open.SpanContext(), []string{d.ID()}, events.all())
		})
	})

	t.Run("should trace the release of the lease task after a stop for a local failure in a trace of its own", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			spans := s3test.Trace(t)
			tracer := spans.Tracer()
			events := &recorder{}
			o := core.Options{Logger: events.logger(), Tracer: tracer}
			faults := failSpools(&o)
			d := w.openIn(t, t.Context(), "a", &tracedStore{Store: w.client(), tracer: tracer}, o)
			is.NotError(t, d.Wait(t.Context()))
			faults.failReads("commit", 1)
			tx, err := d.Begin(t.Context())
			is.NotError(t, err)
			create("t1", 1, "k")(t, tx)
			is.Error(t, core.ErrStopped, tx.Commit(t.Context()))
			<-d.Done()
			elapse(time.Second)

			is.True(t, failedWith(last(t, spansNamed(spans, core.SpanCommit)), "commit failed"))
			released := last(t, spansNamed(spans, core.SpanLease, core.AttrTransition, "released"))
			is.True(t, !released.Parent().IsValid())
			is.Equal(t, "released", attrsOf(released)[core.AttrOutcome])
			is.Equal(t, "store.swap", children(spans, released))
			checkTrace(t, spans, trace.SpanContext{}, []string{d.ID()}, events.all())
		})
	})

	t.Run("should give the spans their attributes also when the logger drops their events", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			spans := s3test.Trace(t)
			events := &recorder{minimum: slog.LevelInfo}
			o := core.Options{Logger: events.logger(), Tracer: spans.Tracer()}
			o.CheckpointAfter(1)
			d := w.serve(t, "a", o)
			transact(t, d, create("t1", 1, "k"), upsert("t1", 1))
			elapse(21 * time.Second)

			is.Equal(t, 0, len(events.named(core.EventCommit)))
			commit := attrsOf(last(t, spansNamed(spans, core.SpanCommit)))
			is.Equal(t, "committed", commit[core.AttrOutcome])
			is.Equal(t, fmt.Sprint(w.manifest(t).Head), fmt.Sprint(commit[core.AttrCommit]))
			is.Equal[any](t, int64(2), commit["commit.changes"])
			checkpoint := attrsOf(last(t, spansNamed(spans, core.SpanCheckpoint)))
			is.Equal(t, "checkpointed", checkpoint[core.AttrOutcome])
			is.True(t, checkpoint[core.AttrCheckpointLog] != nil)
			renewed := attrsOf(last(t, spansNamed(spans, core.SpanLease, core.AttrTransition, "renewed")))
			is.Equal(t, "renewed", renewed[core.AttrOutcome])
			is.Equal[any](t, int64(1), renewed["attempts"])
			checkTrace(t, spans, trace.SpanContext{}, []string{d.ID()}, events.all())
		})
	})

	t.Run("should log every event in full when the tracer samples nothing", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			sampled := tracetest.NewSpanRecorder()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample()), sdktrace.WithSpanProcessor(sampled))
			events := &recorder{}
			o := core.Options{Logger: events.logger(), Tracer: provider.Tracer("maragu.dev/s4ql")}
			o.CheckpointAfter(1)
			d := w.serve(t, "a", o)
			transact(t, d, create("t1", 1, "k"), upsert("t1", 1))
			elapse(21 * time.Second)

			is.Equal(t, 0, len(sampled.Started()))
			commits := events.with(core.EventCommit, core.AttrOutcome, "committed")
			is.Equal(t, 1, len(commits))
			is.True(t, commits[0][core.AttrCommit] != nil && commits[0]["duration.upload"] != nil, fmt.Sprint(commits[0]))
			is.Equal(t, 1, len(events.with(core.EventCheckpoint, core.AttrOutcome, "checkpointed")))
			is.Equal(t, 1, len(events.with(core.EventLease, core.AttrTransition, "renewed")))
		})
	})

	t.Run("should not count a watch that a close cuts off as failed, and keep its error as an attribute", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			spans := s3test.Trace(t)
			tracer := spans.Tracer()
			_ = w.serve(t, "a", core.Options{})
			s := newScriptStore(w.client())
			s.on("get", "manifest", hang, 1)
			events := &recorder{}
			b := w.openIn(t, t.Context(), "b", &tracedStore{Store: s, tracer: tracer}, core.Options{Logger: events.logger(), Tracer: tracer})
			synctest.Wait()
			is.NotError(t, b.Close(t.Context()))

			watched := last(t, spansNamed(spans, core.SpanWatch, core.AttrOutcome, "failed"))
			is.Equal(t, codes.Unset, watched.Status().Code)
			is.True(t, attrsOf(watched)["error"] != nil, "the watch has no error")
			checkTrace(t, spans, trace.SpanContext{}, []string{b.ID()}, events.all())
		})
	})

	t.Run("should fail the span of a take that got no answer, in a trace of its own", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			spans := s3test.Trace(t)
			tracer := spans.Tracer()
			events := &recorder{}
			s := newScriptStore(w.client())
			s.on("create", "manifest", drop, 1)
			d := w.openIn(t, t.Context(), "a", &tracedStore{Store: s, tracer: tracer}, core.Options{Logger: events.logger(), Tracer: tracer})
			is.NotError(t, d.Wait(t.Context()))

			unknown := last(t, spansNamed(spans, core.SpanLease, core.AttrTransition, "taken", core.AttrOutcome, "unknown"))
			is.True(t, !unknown.Parent().IsValid())
			is.True(t, failedWith(unknown, "lease failed"))
			is.Equal(t, "store.create", children(spans, unknown))
			// The next try takes the lease.
			taken := last(t, spansNamed(spans, core.SpanLease, core.AttrTransition, "taken", core.AttrOutcome, "taken"))
			is.Equal(t, codes.Unset, taken.Status().Code)
			checkTrace(t, spans, trace.SpanContext{}, []string{d.ID()}, events.all())
		})
	})

	t.Run("should not count a take that a close cuts off as failed, and trace the release of the close that then finds no lease of its own", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			spans := s3test.Trace(t)
			tracer := spans.Tracer()
			events := &recorder{}
			s := newScriptStore(w.client())
			s.on("create", "manifest", hang, 1)
			d := w.openIn(t, t.Context(), "a", &tracedStore{Store: s, tracer: tracer}, core.Options{Logger: events.logger(), Tracer: tracer})
			synctest.Wait()
			closeCtx, closing := tracer.Start(t.Context(), "close")
			is.NotError(t, d.Close(closeCtx))
			closing.End()

			cut := last(t, spansNamed(spans, core.SpanLease, core.AttrTransition, "taken", core.AttrOutcome, "unknown"))
			is.True(t, !cut.Parent().IsValid())
			is.Equal(t, codes.Unset, cut.Status().Code)
			is.True(t, attrsOf(cut)["error"] != nil, "the take has no error")
			is.Equal(t, 0, len(cut.Events()))

			// The take got no answer, so Close reads the manifest, which does not name the instance.
			released := last(t, spansNamed(spans, core.SpanLease, core.AttrTransition, "released", core.AttrOutcome, "not_holder"))
			is.Equal(t, closing.SpanContext().SpanID(), released.Parent().SpanID())
			is.Equal(t, codes.Unset, released.Status().Code)
			is.Equal[any](t, int64(1), attrsOf(released)["attempts"])
			is.Equal(t, "store.get", children(spans, released))
			is.Equal(t, 0, len(events.with(core.EventLease, core.AttrTransition, "released")))
			checkTrace(t, spans, trace.SpanContext{}, []string{d.ID()}, events.all())
		})
	})

	t.Run("should not count a take that the store refuses as failed", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			spans := s3test.Trace(t)
			tracer := spans.Tracer()
			events := &recorder{}
			s := newScriptStore(w.client())
			s.on("create", "manifest", conflict, 1)
			d := w.openIn(t, t.Context(), "a", &tracedStore{Store: s, tracer: tracer}, core.Options{Logger: events.logger(), Tracer: tracer})
			is.NotError(t, d.Wait(t.Context()))

			refused := last(t, spansNamed(spans, core.SpanLease, core.AttrTransition, "taken", core.AttrOutcome, "refused"))
			is.True(t, !refused.Parent().IsValid())
			is.Equal(t, codes.Unset, refused.Status().Code)
			is.Equal(t, "", fmt.Sprint(attrsOf(refused)["lease.previous_holder"]))
			is.Equal(t, "store.create", children(spans, refused))
			is.Equal(t, 1, len(spansNamed(spans, core.SpanLease, core.AttrTransition, "taken", core.AttrOutcome, "taken")))
			checkTrace(t, spans, trace.SpanContext{}, []string{d.ID()}, events.all())
		})
	})

	t.Run("should fail the span of a renewal that the store refuses while the manifest is unchanged", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			spans := s3test.Trace(t)
			tracer := spans.Tracer()
			events := &recorder{}
			s := newScriptStore(w.client())
			d := w.openIn(t, t.Context(), "a", &tracedStore{Store: s, tracer: tracer}, core.Options{Logger: events.logger(), Tracer: tracer})
			is.NotError(t, d.Wait(t.Context()))
			s.on("swap", "manifest", conflict, 1)
			elapse(21 * time.Second)

			conflicted := last(t, spansNamed(spans, core.SpanLease, core.AttrTransition, "renewed", core.AttrOutcome, "conflict"))
			is.True(t, !conflicted.Parent().IsValid())
			is.True(t, failedWith(conflicted, "lease failed"))
			is.Equal(t, "store.swap store.get", children(spans, conflicted))
			// The next try renews the lease.
			renewed := last(t, spansNamed(spans, core.SpanLease, core.AttrTransition, "renewed", core.AttrOutcome, "renewed"))
			is.Equal(t, codes.Unset, renewed.Status().Code)
			checkTrace(t, spans, trace.SpanContext{}, []string{d.ID()}, events.all())
		})
	})

	t.Run("should fail the span of a release that fails, of the lease task in a trace of its own and of Close in the trace of Close", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			spans := s3test.Trace(t)
			tracer := spans.Tracer()
			events := &recorder{}
			s := newScriptStore(w.client())
			o := core.Options{Logger: events.logger(), Tracer: tracer}
			faults := failSpools(&o)
			d := w.openIn(t, t.Context(), "a", &tracedStore{Store: s, tracer: tracer}, o)
			is.NotError(t, d.Wait(t.Context()))
			s.on("swap", "manifest", drop, -1)
			faults.failReads("commit", 1)
			tx, err := d.Begin(t.Context())
			is.NotError(t, err)
			create("t1", 1, "k")(t, tx)
			is.Error(t, core.ErrStopped, tx.Commit(t.Context()))
			<-d.Done()
			elapse(time.Second)

			// The lease task tries once.
			once := last(t, spansNamed(spans, core.SpanLease, core.AttrTransition, "released", core.AttrOutcome, "failed"))
			is.True(t, !once.Parent().IsValid())
			is.True(t, failedWith(once, "lease failed"))
			is.Equal(t, "store.swap", children(spans, once))

			// Close tries until the lease would have run out, and gives up.
			closeCtx, closing := tracer.Start(t.Context(), "close")
			is.True(t, d.Close(closeCtx) != nil)
			closing.End()
			released := spansNamed(spans, core.SpanLease, core.AttrTransition, "released", core.AttrOutcome, "failed")
			is.Equal(t, 2, len(released))
			byClose := released[1]
			is.Equal(t, closing.SpanContext().SpanID(), byClose.Parent().SpanID())
			is.True(t, failedWith(byClose, "lease failed"))
			is.True(t, strings.HasPrefix(children(spans, byClose), "store.get store.swap store.get store.swap"), children(spans, byClose))
			checkTrace(t, spans, trace.SpanContext{}, []string{d.ID()}, events.all())
		})
	})

	t.Run("should not count a catch-up that a close ends as failed, and keep its error as an attribute", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			first := w.serve(t, "first", core.Options{})
			transact(t, first, create("t1", 1, "k"))
			is.NotError(t, first.Close(t.Context()))

			spans := s3test.Trace(t)
			tracer := spans.Tracer()
			events := &recorder{}
			s := newScriptStore(w.client())
			s.on("get", "commits", drop, -1)
			d := w.openIn(t, t.Context(), "a", &tracedStore{Store: s, tracer: tracer}, core.Options{Logger: events.logger(), Tracer: tracer})
			synctest.Wait()
			is.NotError(t, d.Close(t.Context()))

			// The catch-up tries again inside its unit until the close ends it, so it is the only one.
			is.Equal(t, 1, len(spansNamed(spans, core.SpanCatchUp)))
			caught := last(t, spansNamed(spans, core.SpanCatchUp, core.AttrOutcome, "failed"))
			is.True(t, !caught.Parent().IsValid())
			is.Equal(t, codes.Unset, caught.Status().Code)
			is.True(t, attrsOf(caught)["error"] != nil, "the catch-up has no error")
			is.Equal[any](t, int64(0), attrsOf(caught)["catch_up.commits"])
			is.True(t, strings.HasPrefix(children(spans, caught), "store.get"), children(spans, caught))
			checkTrace(t, spans, trace.SpanContext{}, []string{d.ID()}, events.all())
		})
	})

	t.Run("should fail the span of a catch-up that ends because the lease is lost, with the renewal that found the loss as its child", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			first := w.serve(t, "first", core.Options{})
			transact(t, first, create("t1", 1, "k"))
			is.NotError(t, first.Close(t.Context()))

			spans := s3test.Trace(t)
			tracer := spans.Tracer()
			events := &recorder{}
			s := newScriptStore(w.client())
			s.on("get", "commits", drop, -1)
			d := w.openIn(t, t.Context(), "a", &tracedStore{Store: s, tracer: tracer}, core.Options{Logger: events.logger(), Tracer: tracer})
			synctest.Wait()
			// Another holder takes the manifest while the instance catches up, and its next renewal
			// finds it.
			data, err := format.Manifest{Head: w.manifest(t).Head, Lease: &format.Lease{Holder: "another", Duration: time.Hour, Renewed: time.Now(), Salt: 1}}.Marshal()
			is.NotError(t, err)
			newHandLog(t, w).publishBytes(data)
			elapse(25 * time.Second)

			caught := last(t, spansNamed(spans, core.SpanCatchUp, core.AttrOutcome, "failed"))
			is.True(t, !caught.Parent().IsValid())
			is.True(t, failedWith(caught, "catch_up failed"))
			lost := last(t, spansNamed(spans, core.SpanLease, core.AttrTransition, "lost"))
			is.Equal(t, caught.SpanContext().SpanID(), lost.Parent().SpanID())
			is.Equal[any](t, "another", attrsOf(lost)["lease.holder"])
			is.Equal(t, codes.Unset, lost.Status().Code)
			checkTrace(t, spans, trace.SpanContext{}, []string{d.ID()}, events.all())
		})
	})

	t.Run("should fail the span of a checkpoint that fails, as a child of the commit, and log the stop with the span of the commit", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			spans := s3test.Trace(t)
			tracer := spans.Tracer()
			events := &recorder{}
			vfs, o := checkpointFaults(t, 8)
			o.Logger, o.Tracer = events.logger(), tracer
			d := w.openIn(t, t.Context(), "a", &tracedStore{Store: w.client(), tracer: tracer}, o)
			is.NotError(t, d.Wait(t.Context()))
			transact(t, d, create("t1", 1, "k", "v"))
			// As in the test of the checkpoint: the sync of the log at the commit succeeds, and the one
			// of the checkpoint after it fails.
			for commits := 0; !isDone(d); commits++ {
				if commits == 100 {
					t.Fatal("no stop after 100 commits")
				}
				vfs.Fail(faultvfs.Fault{Ops: faultvfs.Sync, Files: faultvfs.WAL, After: 1, Times: 1})
				transact(t, d, rows(commits*500, 500)...)
			}
			vfs.Fail(faultvfs.Fault{})

			failed := last(t, spansNamed(spans, core.SpanCheckpoint, core.AttrOutcome, "failed"))
			is.True(t, failedWith(failed, "checkpoint failed"))
			commit := last(t, spansNamed(spans, core.SpanCommit, core.AttrOutcome, "committed_and_stopped"))
			is.Equal(t, commit.SpanContext().SpanID(), failed.Parent().SpanID())
			is.Equal(t, codes.Error, commit.Status().Code)
			is.Equal(t, "commit failed", commit.Status().Description)
			stops := events.named(core.EventStop)
			is.Equal(t, 1, len(stops))
			is.Equal[any](t, commit.SpanContext().SpanID(), stops[0]["span"])
			checkTrace(t, spans, trace.SpanContext{}, []string{d.ID()}, events.all())
		})
	})

	t.Run("should not count a checkpoint that a read holds back, or that an open statement keeps from running, as failed", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			spans := s3test.Trace(t)
			tracer := spans.Tracer()
			events := &recorder{}
			o := syncing(core.Options{Logger: events.logger(), Tracer: tracer})
			o.CheckpointAfter(1)
			d := w.openIn(t, t.Context(), "a", &tracedStore{Store: w.client(), tracer: tracer}, o)
			is.NotError(t, d.Wait(t.Context()))
			transact(t, d, create("t1", 1, "k", "v"), upsert("t1", 1, 1))

			r, err := startRead(t, d)
			is.NotError(t, err)
			transact(t, d, upsert("t1", 2, 2))
			is.NotError(t, r.Close(t.Context()))
			held := last(t, spansNamed(spans, core.SpanCheckpoint, core.AttrOutcome, "held_back"))
			is.Equal(t, codes.Unset, held.Status().Code)
			is.True(t, attrsOf(held)[core.AttrCheckpointLog] != nil)
			commit := last(t, spansNamed(spans, core.SpanCommit, core.AttrOutcome, "committed"))
			is.Equal(t, commit.SpanContext().SpanID(), held.Parent().SpanID())

			tx, err := d.Begin(t.Context())
			is.NotError(t, err)
			for _, err := range tx.Scan(t.Context(), "t1") {
				is.NotError(t, err)
				is.NotError(t, tx.CreateTable(t.Context(), tableOf("t2", 1, "k")))
				is.NotError(t, tx.Commit(t.Context()))
				break
			}
			locked := last(t, spansNamed(spans, core.SpanCheckpoint, core.AttrOutcome, "locked"))
			is.Equal(t, codes.Unset, locked.Status().Code)
			commit = last(t, spansNamed(spans, core.SpanCommit, core.AttrOutcome, "committed"))
			is.Equal(t, commit.SpanContext().SpanID(), locked.Parent().SpanID())
			is.True(t, !isDone(d))
			checkTrace(t, spans, trace.SpanContext{}, []string{d.ID()}, events.all())
		})
	})

	t.Run("should not count a settling that finds the swap of the commit landed as failed, and fail one whose read fails", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			spans := s3test.Trace(t)
			tracer := spans.Tracer()
			events := &recorder{}
			s := newScriptStore(w.client())
			d := w.openIn(t, t.Context(), "a", &tracedStore{Store: s, tracer: tracer}, core.Options{Logger: events.logger(), Tracer: tracer})
			is.NotError(t, d.Wait(t.Context()))
			tx, err := d.Begin(t.Context())
			is.NotError(t, err)
			create("t1", 1, "k")(t, tx)
			// The swap of the commit sticks, and the reads of the manifest fail, so that the settling
			// cannot read it until the test has applied the swap.
			s.on("swap", "manifest", stick, 1)
			s.on("swap", "", drop, -1)
			s.on("get", "manifest", drop, -1)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			is.Error(t, core.ErrOutcomeUnknown, tx.Commit(ctx))
			cancel()
			synctest.Wait()

			failed := last(t, spansNamed(spans, core.SpanSettle, core.AttrOutcome, "failed"))
			is.True(t, !failed.Parent().IsValid())
			is.True(t, failedWith(failed, "settle failed"))

			for _, err := range s.deliver() {
				is.NotError(t, err)
			}
			s.clear()
			is.NotError(t, d.Wait(t.Context()))
			landed := last(t, spansNamed(spans, core.SpanSettle, core.AttrOutcome, "landed"))
			is.True(t, !landed.Parent().IsValid())
			is.Equal(t, codes.Unset, landed.Status().Code)
			is.Equal[any](t, "commit", attrsOf(landed)[core.AttrUnknownKind])
			is.Equal[any](t, "committed", attrsOf(landed)["unknown.outcome"])
			is.Equal(t, "store.get", children(spans, landed))
			is.Equal(t, "t1(k*0): ", read(t, d))
			checkTrace(t, spans, trace.SpanContext{}, []string{d.ID()}, events.all())
		})
	})

	t.Run("should not count a settling that finds the lease lost as failed, and put the loss on its span", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			spans := s3test.Trace(t)
			tracer := spans.Tracer()
			events := &recorder{}
			s := newScriptStore(w.client())
			d := w.openIn(t, t.Context(), "a", &tracedStore{Store: s, tracer: tracer}, core.Options{Logger: events.logger(), Tracer: tracer})
			is.NotError(t, d.Wait(t.Context()))
			tx, err := d.Begin(t.Context())
			is.NotError(t, err)
			create("t1", 1, "k")(t, tx)
			s.on("swap", "", drop, -1)
			s.on("get", "manifest", drop, -1)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			is.Error(t, core.ErrOutcomeUnknown, tx.Commit(ctx))
			cancel()
			// Another instance takes the lease while the instance cannot read the manifest.
			b := w.serve(t, "b", core.Options{})
			s.clear()
			elapse(6 * time.Second)

			lost := last(t, spansNamed(spans, core.SpanSettle, core.AttrOutcome, "lost"))
			is.True(t, !lost.Parent().IsValid())
			is.Equal(t, codes.Unset, lost.Status().Code)
			is.Equal[any](t, "lost", attrsOf(lost)[core.AttrTransition])
			is.Equal[any](t, b.ID(), attrsOf(lost)["lease.holder"])
			is.Equal[any](t, "lease_lost", attrsOf(lost)["unknown.outcome"])
			is.Equal(t, "store.get", children(spans, lost))
			checkTrace(t, spans, trace.SpanContext{}, []string{d.ID()}, events.all())
		})
	})

	t.Run("should put the loss of the lease that a commit finds on the span of the commit", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			spans := s3test.Trace(t)
			tracer := spans.Tracer()
			events := &recorder{}
			s := newScriptStore(w.client())
			d := w.openIn(t, t.Context(), "a", &tracedStore{Store: s, tracer: tracer}, core.Options{Logger: events.logger(), Tracer: tracer})
			is.NotError(t, d.Wait(t.Context()))
			transact(t, d, create("t1", 1, "k"))
			tx, err := d.Begin(t.Context())
			is.NotError(t, err)
			create("t2", 1, "k")(t, tx)
			// The commit hears nothing from the store until another instance has taken the lease and
			// committed. It holds the lock of the manifest all along, so no renewal finds the loss first.
			s.on("swap", "", drop, -1)
			s.on("get", "", drop, -1)
			callerCtx, caller := tracer.Start(t.Context(), "caller")
			var commitErr error
			committed := make(chan struct{})
			go func() {
				commitErr = tx.Commit(callerCtx)
				close(committed)
			}()
			// If the test fails before it waits, the commit still ends inside the bubble.
			defer func() {
				s.clear()
				<-committed
			}()
			b := w.serve(t, "b", core.Options{})
			transact(t, b, create("t3", 1, "k"))
			s.clear()
			<-committed
			caller.End()
			is.Error(t, core.ErrNoLease, commitErr)

			commit := last(t, spansNamed(spans, core.SpanCommit, core.AttrOutcome, "not_committed"))
			is.Equal(t, caller.SpanContext().SpanID(), commit.Parent().SpanID())
			is.True(t, failedWith(commit, "commit failed"))
			is.Equal[any](t, "lost", attrsOf(commit)[core.AttrTransition])
			is.Equal[any](t, b.ID(), attrsOf(commit)["lease.holder"])
			lost := events.with(core.EventLease, core.AttrTransition, "lost")
			is.Equal(t, 1, len(lost))
			is.Equal[any](t, commit.SpanContext().SpanID(), lost[0]["span"])
			checkTrace(t, spans, trace.SpanContext{}, []string{d.ID()}, events.all())
		})
	})

	t.Run("should make no span, and leave the context of each event as it is but for the span of Open, without a tracer", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			spans := s3test.Trace(t)
			tracer := spans.Tracer()
			events := &recorder{}
			opened, open := tracer.Start(t.Context(), "open")
			d := w.openIn(t, opened, "a", &tracedStore{Store: w.client(), tracer: tracer}, core.Options{Logger: events.logger()})
			open.End()
			is.NotError(t, d.Wait(t.Context()))
			callerCtx, caller := tracer.Start(t.Context(), "caller")
			tx, err := d.Begin(t.Context())
			is.NotError(t, err)
			create("t1", 1, "k")(t, tx)
			is.NotError(t, tx.Commit(callerCtx))
			caller.End()
			elapse(21 * time.Second)

			for _, span := range spans.Ended() {
				is.True(t, !strings.HasPrefix(span.Name(), "s4ql."), span.Name())
				if span.Parent().IsValid() {
					// Only the requests of the commit are in a trace with a parent: the caller's.
					is.Equal(t, caller.SpanContext().SpanID(), span.Parent().SpanID(), span.Name())
				} else if span.Name() != "open" {
					is.True(t, span.SpanContext().TraceID() != open.SpanContext().TraceID(), span.Name())
				}
			}
			commits := events.named(core.EventCommit)
			is.Equal(t, 1, len(commits))
			is.Equal[any](t, caller.SpanContext().SpanID(), commits[0]["span"])
			for _, event := range events.all() {
				if event["event"] != core.EventCommit {
					is.True(t, event["span"] == nil, fmt.Sprint(event))
				}
			}
		})
	})
}
