// Package s3store is a [store.Store] on Amazon S3 and on stores that are compatible with it, through
// the AWS SDK for Go, version 2.
//
// A write is sent once, and only once. The SDK retries nothing, and the HTTP transport speaks
// HTTP/1.1, goes through no proxy, and follows no redirect. The client counts how many times the
// transport wrote the request, and takes an answer as one of the errors of [store.Store] that mean
// that the write was not applied only if it wrote it once, because the refusal of a second attempt
// could be caused by the first. Only a retry of net/http on a reused connection can write it twice.
// Content larger than [MaxSize] is refused with [store.ErrTooLarge] before anything is sent.
//
// The error of a write whose outcome is unknown wraps nothing but a [context.Canceled] or
// [context.DeadlineExceeded] that ended it, so that no error from the content, the transport, or
// the SDK can make it look like one of the errors that mean that the write was not applied.
//
// A call whose context has ended by the time the client has its answer takes the answer if it shows
// what happened: a success, or one of the errors of [store.Store]. Any other answer, or none, fails
// the call with an error that wraps the [context.Canceled] or [context.DeadlineExceeded] of the
// context, since the end of the context may be what broke the answer. So does a read of the content
// that fails after the end of the context. As [store.Store] requires, such an error wraps nothing
// else, and its text does not hold the text of the cause of the end, with which the read of an
// answer that the end broke off fails.
//
// A write with a checksum is checked by the store: the request is signed with the checksum as the
// SHA-256 of its payload, which the store compares with the bytes it receives before it stores
// anything, and the checksum also goes with the object as its x-amz-checksum-sha256.
// AWS documents that S3 checks both. Tigris checks the first and stores the second without
// checking it.
//
// A read asks the store for the checksum that it holds, and the SDK compares it with the content
// as the content is read, so that content that does not match it fails at its end.
//
// The client owns the HTTP transport that [New] makes for it, and [Client.Close] closes every
// connection of that transport once the last request of the client has ended. The requests of the
// SDK's default chain for credentials, such as to the endpoint of a container or to STS, go through
// an HTTP client of the SDK's own type, with the same roots, no proxy, and HTTP/1.1 only, and not
// through that transport, so Close does not close their connections.
package s3store

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsmiddleware "github.com/aws/aws-sdk-go-v2/aws/middleware"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	"github.com/aws/smithy-go/logging"
	"github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"maragu.dev/s4ql/internal/store"
)

// MaxSize of the content of one write: 5 GiB, the most that S3 takes in one PutObject. A larger
// write needs a multipart upload, which the client does not make, so it fails with
// [store.ErrTooLarge], and the client sends nothing.
const MaxSize = 5 << 30

// Options of a [Client].
type Options struct {
	// Bucket that holds the objects. It is required.
	Bucket string

	// Endpoint of the store, an http or https URL such as https://t3.storage.dev for Tigris. If it
	// is empty, the SDK's default chain gives it, from AWS_ENDPOINT_URL_S3 or the shared
	// configuration, and otherwise it is AWS S3 in the region.
	Endpoint string

	// Region of the bucket, such as eu-north-1, or auto for Tigris. If it is empty, the SDK's
	// default chain gives it, from AWS_REGION or the shared configuration.
	Region string

	// AccessKeyID and SecretAccessKey are the credentials that sign each request. If both are
	// empty, the SDK's default chain gives the credentials: the environment, the shared
	// configuration, or the role of the machine. One without the other makes [New] fail.
	AccessKeyID     string
	SecretAccessKey string

	// PathStyle puts the bucket into the path of each request instead of into the host name, which
	// some stores need.
	PathStyle bool

	// RootCAs that the store's certificate must chain to. If it is nil, the system's roots are
	// used. The SDK's own setting for this, AWS_CA_BUNDLE or else ca_bundle of the shared
	// configuration, names a PEM file whose certificates are added to a copy of RootCAs, so that
	// both are trusted and RootCAs is not changed. Without RootCAs, the bundle replaces the
	// system's roots, as it does in the SDK's own HTTP client. A bundle that is missing or holds no
	// certificate makes [New] fail.
	RootCAs *x509.CertPool

	// Logger receives one event for each request to the store. If it is nil, the events are
	// discarded.
	Logger *slog.Logger

	// Tracer makes one span for each request to the store, a child of the span that the context of
	// the call carries, if any. The span ends where the request's event is logged, with the same
	// outcome and duration. If it is nil, nothing is traced.
	Tracer trace.Tracer
}

// Client of one bucket. It is safe for concurrent use.
type Client struct {
	s3     *s3.Client
	bucket string
	// region that the configuration gave.
	region string
	log    *slog.Logger
	tracer trace.Tracer

	// transport that the client made, and so owns, whose connections it closes. It is nil for a
	// client on an HTTP client of someone else, whose connections the client leaves alone.
	transport *http.Transport

	mu sync.Mutex
	// closed is set by Close.
	closed bool
	// active is the number of requests that have started and not ended. A read ends when its
	// content is closed.
	active int
}

var (
	_ store.Store = (*Client)(nil)
	_ io.Closer   = (*Client)(nil)
)

// New client with the given options. It sends no request to the store. It needs the permissions
// s3:GetObject, s3:PutObject, and s3:ListBucket on the bucket: without s3:ListBucket, S3 answers a
// read of a missing object with 403 and not 404, which the client cannot tell from a refusal.
func New(ctx context.Context, opts Options) (*Client, error) {
	if opts.Bucket == "" {
		return nil, errors.New("s3store: no bucket")
	}
	if (opts.AccessKeyID == "") != (opts.SecretAccessKey == "") {
		return nil, errors.New("s3store: an access key ID and a secret access key go together, and one is missing")
	}
	if opts.Endpoint != "" {
		u, err := url.Parse(opts.Endpoint)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("s3store: the endpoint %q is not an http or https URL", opts.Endpoint)
		}
	}

	// The SDK adds the certificates of a CA bundle of its configuration to the roots of an HTTP
	// client of its own type alone. It gets one whose roots are a copy of RootCAs, and the roots
	// that come out of the configuration are those of the transport below. The SDK's default
	// chain sends its requests for credentials through that client, which goes through no proxy
	// and speaks HTTP/1.1 only, as the transport below does.
	var roots *x509.CertPool
	if opts.RootCAs != nil {
		roots = opts.RootCAs.Clone()
	}
	sdkClient := awshttp.NewBuildableClient().WithTransportOptions(func(tr *http.Transport) {
		tr.Proxy = nil
		tr.Protocols = new(http.Protocols)
		tr.Protocols.SetHTTP1(true)
		if tr.TLSClientConfig == nil {
			tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		tr.TLSClientConfig.RootCAs = roots
	})

	loads := []func(*config.LoadOptions) error{
		config.WithHTTPClient(sdkClient),
		config.WithLogger(logging.Nop{}),
		config.WithClientLogMode(0),
	}
	if opts.Region != "" {
		loads = append(loads, config.WithRegion(opts.Region))
	}
	if opts.AccessKeyID != "" {
		loads = append(loads, config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(opts.AccessKeyID, opts.SecretAccessKey, "")))
	}
	cfg, err := config.LoadDefaultConfig(ctx, loads...)
	if err != nil {
		return nil, fmt.Errorf("s3store: configuration: %w", err)
	}
	if cfg.Region == "" {
		return nil, errors.New("s3store: no region, in the options or from the SDK's default chain")
	}
	configured, ok := cfg.HTTPClient.(*awshttp.BuildableClient)
	if !ok {
		return nil, fmt.Errorf("s3store: configuration: an HTTP client of the type %T, whose roots are unknown", cfg.HTTPClient)
	}
	if tc := configured.GetTransport().TLSClientConfig; tc != nil {
		roots = tc.RootCAs
	}

	// The transport has no timeout of its own: a call ends when its context does, and every
	// error of a write but those that mean "not applied" means that its outcome is unknown anyway.
	// It speaks HTTP/1.1 only, so that the retries of net/http that can happen are those of
	// HTTP/1.1, and goes through no proxy, which could send a request again.
	c := &Client{bucket: opts.Bucket}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	c.transport = &http.Transport{
		Protocols:             protocols,
		TLSClientConfig:       &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
	httpClient := &http.Client{
		Transport: c.transport,
		// A redirect is answered as it is, as an error, and not followed with a second request.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	c.s3 = s3.NewFromConfig(cfg, func(o *s3.Options) {
		if opts.Endpoint != "" {
			o.BaseEndpoint = aws.String(opts.Endpoint)
		}
		o.UsePathStyle = opts.PathStyle
		o.HTTPClient = httpClient
		// The retries are set after the configuration, so that no setting of the environment, such
		// as AWS_MAX_ATTEMPTS, can turn them on.
		o.Retryer = aws.NopRetryer{}
		o.RetryMaxAttempts = 0
		// A write carries the caller's checksum, and the SDK computes none of its own.
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenSupported
		o.DisableLogOutputChecksumValidationSkipped = true
	})

	c.region = cfg.Region
	c.log = opts.Logger
	if c.log == nil {
		c.log = slog.New(slog.DiscardHandler)
	}
	c.tracer = opts.Tracer
	if c.tracer == nil {
		c.tracer = noop.NewTracerProvider().Tracer("")
	}
	return c, nil
}

// Close the client. It does not wait for the requests that are in flight, which end as they would
// have, and it refuses no request: a call after it, such as one of a close of the instance that
// timed out, still goes to the store. Close closes the idle connections of the transport that the
// client made at once, and again whenever no request is in flight after it: at once, or when the
// last request in flight ends. A read is in flight until its content is closed. It never fails.
//
// The client closes only connections that are idle, through [http.Transport.CloseIdleConnections],
// which takes them out of the transport's pool under the transport's own lock, so that a request
// that starts at the same time never gets a connection that is being closed. A connection in use
// is closed by the transport when its request ends without a complete answer, or is idle when the
// last request ends and closed then: net/http puts it back in the pool before a read of the answer
// returns its end, and the content of a read ends its request after the body is closed. A
// connection that becomes idle later, such as one whose dial ends after the request that it was
// for, is closed by the transport itself, which closes each connection that becomes idle after
// CloseIdleConnections until a request asks for one.
func (c *Client) Close() error {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	if c.transport != nil {
		c.transport.CloseIdleConnections()
	}
	return nil
}

// enter the client for a request, which leaves it with leave, once.
func (c *Client) enter() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.active++
}

// leave the client at the end of a request, and close the idle connections if it was the last
// request in flight of a closed client.
func (c *Client) leave() {
	c.mu.Lock()
	c.active--
	last := c.closed && c.active == 0
	c.mu.Unlock()
	if last && c.transport != nil {
		c.transport.CloseIdleConnections()
	}
}

// Get as [store.Store] describes. Content whose checksum the store holds is compared with it as it
// is read, and fails at its end if it does not match.
func (c *Client) Get(ctx context.Context, key string) (io.ReadCloser, store.Version, error) {
	r := c.start(ctx, opGet, key)
	fail := func(err error) error { return fmt.Errorf("s3store: get %q: %w", key, err) }
	if err := checkKey(key); err != nil {
		return nil, "", r.end(outcomeNotSent, fail(err))
	}
	out, err := c.s3.GetObject(ctx, &s3.GetObjectInput{
		Bucket:       aws.String(c.bucket),
		Key:          aws.String(key),
		ChecksumMode: types.ChecksumModeEnabled,
	}, r.trace)
	if err != nil {
		r.failed(err)
		if r.status == http.StatusNotFound && r.code == "NoSuchKey" {
			return nil, "", r.end(outcomeNotFound, fail(store.ErrNotFound))
		}
		return nil, "", r.end(outcomeFailed, fail(ended(ctx, err)))
	}
	r.succeeded(out.ResultMetadata)

	version := store.Version(aws.ToString(out.ETag))
	var unexpected error
	switch {
	case version == "":
		unexpected = errors.New("the answer has no ETag")
	case out.ContentLength == nil || *out.ContentLength < 0:
		unexpected = errors.New("the answer has no content length")
	}
	if unexpected != nil {
		_ = out.Body.Close()
		if ctx.Err() != nil {
			return nil, "", r.end(outcomeFailed, fail(ended(ctx, unexpected)))
		}
		return nil, "", r.end(outcomeUnexpected, fail(unexpected))
	}
	return &body{r: r, body: out.Body, size: *out.ContentLength}, version, nil
}

// Create as [store.Store] describes. It sends PutObject with If-None-Match: *.
func (c *Client) Create(ctx context.Context, key string, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	return c.put(ctx, opCreate, key, "", content, checksum)
}

// Swap as [store.Store] describes. It sends PutObject with If-Match: from.
func (c *Client) Swap(ctx context.Context, key string, from store.Version, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	return c.put(ctx, opSwap, key, from, content, checksum)
}

// put content at key, with If-None-Match: * for a create and If-Match: from for a swap.
func (c *Client) put(ctx context.Context, op, key string, from store.Version, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	r := c.start(ctx, op, key)
	fail := func(err error) error { return fmt.Errorf("s3store: %v %q: %w", op, key, err) }
	if err := checkKey(key); err != nil {
		return "", r.end(outcomeNotSent, fail(err))
	}
	if op == opSwap && from == "" {
		// An empty If-Match is "create only" on Tigris, so it is never sent.
		return "", r.end(outcomeNotSent, fail(errors.New("a swap from an empty version")))
	}
	size, err := remaining(content)
	if err != nil {
		return "", r.end(outcomeNotSent, fail(err))
	}
	if size > MaxSize {
		return "", r.end(outcomeTooLarge, fail(fmt.Errorf("%v bytes, more than %v: %w", size, MaxSize, store.ErrTooLarge)))
	}
	r.bytes = size

	g := &guard{r: content}
	in := &s3.PutObjectInput{
		Bucket:        aws.String(c.bucket),
		Key:           aws.String(key),
		Body:          g,
		ContentLength: aws.Int64(size),
	}
	if op == opCreate {
		in.IfNoneMatch = aws.String("*")
	} else {
		in.IfMatch = aws.String(string(from))
	}
	fns := []func(*s3.Options){r.trace}
	if checksum != nil {
		in.ChecksumSHA256 = aws.String(base64.StdEncoding.EncodeToString(checksum[:]))
		fns = append(fns, signPayload(hex.EncodeToString(checksum[:])))
	}

	out, err := c.s3.PutObject(ctx, in, fns...)
	// The transport may close the body, and so read it, after the call has returned. The SDK
	// closes it too, but that is not part of its API, so the guard keeps the caller's content,
	// which the caller may use again at once, out of reach.
	g.close()
	if err != nil {
		r.failed(err)
		outcome, refusal := r.refusal()
		if refusal == nil {
			return "", r.end(outcomeUnknown, fail(unknown(ended(ctx, err))))
		}
		return "", r.end(outcome, fail(refusal))
	}
	r.succeeded(out.ResultMetadata)
	version := store.Version(aws.ToString(out.ETag))
	if version == "" {
		if ctx.Err() != nil {
			return "", r.end(outcomeUnknown, fail(unknown(ended(ctx, errors.New("the answer has no ETag")))))
		}
		return "", r.end(outcomeUnexpected, fail(errors.New("outcome unknown: the answer has no ETag")))
	}
	_ = r.end(outcomeOK, nil)
	return version, nil
}

// ended is err, the failure of a call with the context ctx, and if ctx has ended, an error with the
// text of err that wraps the error of the end, ctx.Err, and nothing else, or [context.DeadlineExceeded]
// if that is the cause of the end, which is how a timeout can cancel a context: net/http takes an answer
// that comes in as the context ends, and the end may be what made the answer one that the client
// cannot use, so the call is reported as one whose context ended, and not as one that the store
// failed alone. And the read of an answer that the end broke off fails with the cause of the end,
// which can be any error, such as one that wraps an error of [store.Store] that means "not
// applied", so err is not wrapped, and the text of that cause in it is replaced.
func ended(ctx context.Context, err error) error {
	done := ctx.Err()
	if done == nil {
		return err
	}
	text := err.Error()
	if context.Cause(ctx) == context.DeadlineExceeded {
		done = context.DeadlineExceeded
	}
	if cause := context.Cause(ctx); cause != done && cause.Error() != "" && errors.Is(err, cause) {
		text = strings.ReplaceAll(text, cause.Error(), "the end of the context")
	}
	if !errors.Is(err, done) {
		text += ", after the context ended: " + done.Error()
	}
	return textOf{text: text, err: done}
}

// unknown is the error of a write whose outcome is unknown because of err. It has the text of err,
// and wraps only the error of a context that ended, because err can wrap anything, such as an
// error of the caller's content, which may be one of the errors that mean "not applied".
func unknown(err error) error {
	for _, done := range []error{context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, done) {
			return fmt.Errorf("outcome unknown: %w", textOf{text: err.Error(), err: done})
		}
	}
	return fmt.Errorf("outcome unknown: %v", err)
}

// textOf one error, which wraps another error alone.
type textOf struct {
	text string
	err  error
}

func (e textOf) Error() string {
	return e.text
}

func (e textOf) Unwrap() error {
	return e.err
}

// refusal that the answer to a failed write of r shows, with its outcome, or a nil error if the
// answer does not show that the write was not applied.
func (r *request) refusal() (string, error) {
	if r.attempts.Load() != 1 {
		// The request went out more than once, and the first may have been applied, or the count
		// did not reach the transport, and nothing is known.
		return "", nil
	}
	switch {
	case r.status == http.StatusPreconditionFailed && r.code == "PreconditionFailed":
		if r.op == opCreate {
			return outcomeExists, store.ErrExists
		}
		return outcomeChanged, store.ErrChanged
	case r.status == http.StatusConflict && r.code == "ConditionalRequestConflict" && r.op == opSwap:
		return outcomeChanged, store.ErrChanged
	case r.status == http.StatusNotFound && r.code == "NoSuchKey" && r.op == opSwap:
		return outcomeNotFound, store.ErrNotFound
	case r.status == http.StatusBadRequest && (r.code == "BadDigest" || r.code == "XAmzContentSHA256Mismatch"):
		return outcomeChecksum, store.ErrChecksum
	case r.status == http.StatusBadRequest && r.code == "EntityTooLarge":
		// A store whose limit is below [MaxSize].
		return outcomeTooLarge, store.ErrTooLarge
	}
	return "", nil
}

// signPayload signs the request with hash as the SHA-256 of its payload, in hexadecimal, instead
// of one that the SDK computes. The store compares it with the payload that it receives.
func signPayload(hash string) func(*s3.Options) {
	return func(o *s3.Options) {
		o.APIOptions = append(o.APIOptions, func(s *middleware.Stack) error {
			return s.Finalize.Insert(middleware.FinalizeMiddlewareFunc("s4qlPayloadHash",
				func(ctx context.Context, in middleware.FinalizeInput, next middleware.FinalizeHandler) (middleware.FinalizeOutput, middleware.Metadata, error) {
					return next.HandleFinalize(v4.SetPayloadHash(ctx, hash), in)
				}), (&v4.ComputePayloadSHA256{}).ID(), middleware.Before)
		})
	}
}

// remaining length of content from its current offset, which it is left at.
func remaining(content io.Seeker) (int64, error) {
	at, err := content.Seek(0, io.SeekCurrent)
	if err != nil {
		return 0, fmt.Errorf("offset of the content: %v", err)
	}
	end, err := content.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, fmt.Errorf("length of the content: %v", err)
	}
	if _, err := content.Seek(at, io.SeekStart); err != nil {
		return 0, fmt.Errorf("offset of the content: %v", err)
	}
	if end < at {
		return 0, fmt.Errorf("the content ends at %v, before its offset %v", end, at)
	}
	return end - at, nil
}

// checkKey against the rules of [store.Store] for a key.
func checkKey(key string) error {
	if len(key) == 0 || len(key) > 1024 {
		return fmt.Errorf("a key of %v bytes, not 1 to 1024", len(key))
	}
	if !utf8.ValidString(key) {
		return errors.New("a key that is not valid UTF-8")
	}
	for segment := range strings.SplitSeq(key, "/") {
		if segment == "." || segment == ".." {
			return fmt.Errorf("a key with the path segment %q", segment)
		}
	}
	return nil
}

// request to the store, as its event and its span record it.
type request struct {
	c *Client
	// ctx of the call, which carries the span of the request.
	ctx   context.Context
	span  trace.Span
	op    string
	key   string
	start time.Time
	// bytes of content that the request writes or reads.
	bytes int64
	// attempts at sending the request: the number of times that the HTTP transport wrote its
	// headers.
	attempts  atomic.Int32
	status    int
	code      string
	requestID string

	// mu guards the fields below, which only a span that records sets, from the hooks of the HTTP
	// transport, which may run on goroutines of the transport's own.
	mu sync.Mutex
	// reused and peer are those of the connection of the attempt that comes next.
	reused bool
	peer   string
	// proto is the version of HTTP of the answer, such as 1.1, or empty without one.
	proto string
}

// start a request from a call with the context ctx, and its span, a child of the span of ctx. It
// enters the client.
func (c *Client) start(ctx context.Context, op, key string) *request {
	c.enter()
	start := time.Now()
	ctx, span := c.tracer.Start(ctx, spanName(op), trace.WithSpanKind(trace.SpanKindClient), trace.WithTimestamp(start))
	if span.IsRecording() {
		span.SetAttributes(
			attribute.String("operation", op),
			semconv.AWSS3Bucket(c.bucket),
			// A key that the client refuses may not be valid UTF-8, which an exporter may fail on.
			semconv.AWSS3Key(strings.ToValidUTF8(key, "�")),
			semconv.CloudRegion(c.region),
		)
	}
	return &request{c: c, ctx: ctx, span: span, op: op, key: key, start: start}
}

// spanName of a request of the operation op.
func spanName(op string) string {
	switch op {
	case opGet:
		return "s3.get"
	case opCreate:
		return "s3.create"
	default:
		return "s3.swap"
	}
}

// trace is an option of the SDK's call that counts the attempts of r. It traces only the request
// to the store, after it is signed, and not a request that the SDK makes for credentials. If the
// span of r records, it also gives the span the address of the store and the version of HTTP of
// the answer, and an event for each time that the transport writes the request and for the first
// byte of an answer.
func (r *request) trace(o *s3.Options) {
	o.APIOptions = append(o.APIOptions, func(s *middleware.Stack) error {
		return s.Finalize.Add(middleware.FinalizeMiddlewareFunc("s4qlAttempts",
			func(ctx context.Context, in middleware.FinalizeInput, next middleware.FinalizeHandler) (middleware.FinalizeOutput, middleware.Metadata, error) {
				if !r.span.IsRecording() {
					ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
						WroteHeaders: func() { r.attempts.Add(1) },
					})
					return next.HandleFinalize(ctx, in)
				}
				if req, ok := in.Request.(*smithyhttp.Request); ok {
					r.span.SetAttributes(semconv.ServerAddress(req.URL.Hostname()))
					port := req.URL.Port()
					switch {
					case port == "" && req.URL.Scheme == "https":
						port = "443"
					case port == "" && req.URL.Scheme == "http":
						port = "80"
					}
					if port, err := strconv.Atoi(port); err == nil {
						r.span.SetAttributes(semconv.ServerPort(port))
					}
				}
				ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
					GotConn:              r.gotConn,
					WroteHeaders:         func() { r.sent(r.attempts.Add(1)) },
					GotFirstResponseByte: r.firstByte,
				})
				out, metadata, err := next.HandleFinalize(ctx, in)
				// The SDK puts every answer into the metadata, also one that it fails, and an empty
				// one, without a version, where none came.
				if res, ok := awsmiddleware.GetRawResponse(metadata).(*smithyhttp.Response); ok && res.Response != nil && res.ProtoMajor != 0 {
					r.mu.Lock()
					r.proto = fmt.Sprintf("%v.%v", res.ProtoMajor, res.ProtoMinor)
					r.mu.Unlock()
				}
				return out, metadata, err
			}), middleware.After)
	})
}

// gotConn notes the connection of the attempt that comes next.
func (r *request) gotConn(info httptrace.GotConnInfo) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reused = info.Reused
	r.peer = info.Conn.RemoteAddr().String()
}

// sent adds the event of the attempt n to the span: the transport wrote the request's headers, on
// the connection that [request.gotConn] noted.
func (r *request) sent(n int32) {
	r.mu.Lock()
	reused, peer := r.reused, r.peer
	r.mu.Unlock()
	attrs := []attribute.KeyValue{attribute.Int("attempt", int(n)), attribute.Bool("connection.reused", reused)}
	if host, port, err := net.SplitHostPort(peer); err == nil {
		attrs = append(attrs, semconv.NetworkPeerAddress(host))
		if port, err := strconv.Atoi(port); err == nil {
			attrs = append(attrs, semconv.NetworkPeerPort(port))
		}
	}
	r.span.AddEvent("send", trace.WithAttributes(attrs...))
}

// firstByte adds the event of the first byte of an answer to the span, with the attempt that it
// answers.
func (r *request) firstByte() {
	r.span.AddEvent("first_byte", trace.WithAttributes(attribute.Int("attempt", int(r.attempts.Load()))))
}

// failed records what the error of the SDK says about the answer. An error that wraps the cause of
// the end of the context, when that cause is another error than the end's, says nothing about it:
// the end broke the answer, and the cause, which can be any error, can hold a status or a code of
// its own. [store.ErrCallerClosed] holds none, so what the answer says is kept.
func (r *request) failed(err error) {
	if done := r.ctx.Err(); done != nil {
		if cause := context.Cause(r.ctx); cause != done && cause != store.ErrCallerClosed && errors.Is(err, cause) {
			return
		}
	}
	var re *awshttp.ResponseError
	if errors.As(err, &re) {
		r.status = re.HTTPStatusCode()
		r.requestID = re.ServiceRequestID()
	}
	var ae smithy.APIError
	if errors.As(err, &ae) {
		r.code = ae.ErrorCode()
	}
}

// succeeded records what the metadata of a successful answer says about it.
func (r *request) succeeded(m middleware.Metadata) {
	r.requestID, _ = awsmiddleware.GetRequestIDMetadata(m)
	if res, ok := awsmiddleware.GetRawResponse(m).(*smithyhttp.Response); ok {
		r.status = res.StatusCode
	}
}
