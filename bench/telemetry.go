package bench

import (
	"context"
	rtrace "runtime/trace"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/embedded"
	"go.opentelemetry.io/otel/trace/noop"
)

// Counts of the work that s4ql did, from the attributes of its spans. None depends on how long
// anything took. All are the same in each run of the same commit, but for CommitBytes and StoreBytes,
// which differ by about a byte for each commit, since what s4ql writes holds the time.
type Counts struct {
	// Statements that ran, and RowsRead by them, in which a row can count more than once.
	Statements int64 `json:"statements"`
	RowsRead   int64 `json:"rows_read"`
	// KeyReads, IndexReads, and FullScans are the statements that read their first table by its
	// primary key, by another index, and whole.
	KeyReads   int64 `json:"key_reads"`
	IndexReads int64 `json:"index_reads"`
	FullScans  int64 `json:"full_scans"`
	// JoinLookups in the later tables of joins.
	JoinLookups int64 `json:"join_lookups"`
	// SpoolBytes of the rows that statements held back, to sort or group them in s4ql, and SortBytes
	// of the temporary files of the cache's SQLite.
	SpoolBytes int64 `json:"spool_bytes"`
	SortBytes  int64 `json:"sort_bytes"`
	// Commits that changed something, the tables and rows that they changed, and the bytes of their
	// commit objects.
	Commits       int64 `json:"commits"`
	CommitChanges int64 `json:"commit_changes"`
	CommitBytes   int64 `json:"commit_bytes"`
	// StoreRequests that the operations waited for, and the bytes that they wrote or read. The
	// renewals of the lease in the background, which depend on time, are not among them.
	StoreRequests int64 `json:"store_requests"`
	StoreBytes    int64 `json:"store_bytes"`
	// Prepared statements of s4ql's SQLite, of the cache and of its temporary databases, and CCalls of Go into C,
	// nearly all into it.
	Prepared int64 `json:"prepared"`
	CCalls   int64 `json:"c_calls"`
}

func (c *Counts) add(d Counts) {
	c.Statements += d.Statements
	c.RowsRead += d.RowsRead
	c.KeyReads += d.KeyReads
	c.IndexReads += d.IndexReads
	c.FullScans += d.FullScans
	c.JoinLookups += d.JoinLookups
	c.SpoolBytes += d.SpoolBytes
	c.SortBytes += d.SortBytes
	c.Commits += d.Commits
	c.CommitChanges += d.CommitChanges
	c.CommitBytes += d.CommitBytes
	c.StoreRequests += d.StoreRequests
	c.StoreBytes += d.StoreBytes
	c.Prepared += d.Prepared
	c.CCalls += d.CCalls
}

// spent is what one operation cost beside the time of its call. The context of the operation carries
// it, and with it every span that the operation starts, so what s4ql does in the background goes to no
// operation.
type spent struct {
	mu sync.Mutex
	// store is the time that the requests to the store took, as their sender saw it.
	store  time.Duration
	counts Counts
}

type spentKey struct{}

func withSpent(ctx context.Context, s *spent) context.Context {
	return context.WithValue(ctx, spentKey{}, s)
}

// spentOf the operation that ctx belongs to, or nil.
func spentOf(ctx context.Context) *spent {
	s, _ := ctx.Value(spentKey{}).(*spent)
	return s
}

// tracing is the [trace.TracerProvider] that s4ql gets, whose one tracer is [tracer]. With count, its spans
// record, and it adds up the [Counts] of each operation. Without, no span records, which would add
// to the times, and only the requests to the store are timed.
type tracing struct {
	embedded.TracerProvider
	now   func() time.Duration
	count bool
}

func (t *tracing) Tracer(string, ...trace.TracerOption) trace.Tracer { return &tracer{tracing: t} }

// tracer of a [tracing].
type tracer struct {
	embedded.Tracer
	*tracing
}

// TraceStore is the category of the two messages that a run writes into an execution trace of the
// process for each request to the store that an operation waits for, TraceBegin and TraceEnd.
const (
	TraceStore = "store"
	TraceBegin = "begin"
	TraceEnd   = "end"
)

// storeSpans is the prefix of the names of the spans of requests to the store.
const storeSpans = "s3."

func (t *tracer) Start(ctx context.Context, name string, _ ...trace.SpanStartOption) (context.Context, trace.Span) {
	spent := spentOf(ctx)
	switch {
	case spent == nil:
		return ctx, noop.Span{}
	case t.count:
		s := &countingSpan{name: name, spent: spent, attrs: map[attribute.Key]attribute.Value{}}
		return trace.ContextWithSpan(ctx, s), s
	case strings.HasPrefix(name, storeSpans):
		rtrace.Log(ctx, TraceStore, TraceBegin)
		return ctx, &timingSpan{spent: spent, now: t.now, start: t.now()}
	default:
		return ctx, noop.Span{}
	}
}

// timingSpan of a request to the store, which does not record.
type timingSpan struct {
	noop.Span
	spent *spent
	now   func() time.Duration
	start time.Duration
}

func (s *timingSpan) End(...trace.SpanEndOption) {
	rtrace.Log(context.Background(), TraceStore, TraceEnd)
	d := s.now() - s.start
	s.spent.mu.Lock()
	defer s.spent.mu.Unlock()
	s.spent.store += d
}

// countingSpan records its attributes, and adds what they say to the counts when it ends.
type countingSpan struct {
	noop.Span
	name  string
	spent *spent

	mu    sync.Mutex
	attrs map[attribute.Key]attribute.Value
}

func (s *countingSpan) IsRecording() bool { return true }

func (s *countingSpan) SetAttributes(attrs ...attribute.KeyValue) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range attrs {
		s.attrs[a.Key] = a.Value
	}
}

func (s *countingSpan) End(...trace.SpanEndOption) {
	s.mu.Lock()
	c := countsOf(s.name, s.attrs)
	s.mu.Unlock()
	s.spent.mu.Lock()
	defer s.spent.mu.Unlock()
	s.spent.counts.add(c)
}

// countsOf a span of s4ql, by its name and its attributes.
func countsOf(name string, attrs map[attribute.Key]attribute.Value) Counts {
	n := func(key attribute.Key) int64 { return attrs[key].AsInt64() }
	var c Counts
	switch {
	case name == "s4ql.statement":
		c = Counts{
			Statements: 1, RowsRead: n("statement.rows_read"), JoinLookups: n("statement.join.lookups"),
			SpoolBytes: n("statement.spool_bytes"), SortBytes: n("statement.sort_bytes"),
		}
		switch attrs["statement.access"].AsString() {
		case "primary_key":
			c.KeyReads = 1
		case "index":
			c.IndexReads = 1
		case "full_scan":
			c.FullScans = 1
		}
	case name == "s4ql.commit" && attrs["outcome"].AsString() == "committed":
		c = Counts{Commits: 1, CommitChanges: n("commit.changes"), CommitBytes: n("commit.bytes")}
	case strings.HasPrefix(name, storeSpans):
		c = Counts{StoreRequests: 1, StoreBytes: n("store.bytes")}
	}
	return c
}
