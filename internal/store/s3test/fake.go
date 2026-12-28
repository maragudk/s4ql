package s3test

import (
	"bytes"
	"crypto/md5"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Server of objects in memory behind S3's path-style HTTP API on bucket "bucket": it handles
// GetObject and PutObject with If-None-Match: * and If-Match, verifies x-amz-content-sha256 and
// x-amz-checksum-sha256, and returns MD5 ETags and XML error responses.
type Server struct {
	// URL of the underlying [httptest.Server].
	URL string

	srv *httptest.Server

	mu       sync.Mutex
	objects  map[string]Object
	requests map[string]int
	hook     func(w http.ResponseWriter, r *http.Request) bool
}

// Object stored in a [Server].
type Object struct {
	Data     []byte
	ETag     string
	Checksum string
}

// Snapshot of the objects of a [Server], from [Server.Snapshot].
type Snapshot struct {
	// objects by their key, whose data nothing changes: a write puts another object in its place.
	objects map[string]Object
}

// NewServer starts an HTTP [Server] and closes it when t ends.
func NewServer(t testing.TB) *Server {
	t.Helper()
	return newServer(t, false)
}

// StartServer starts an HTTP [Server], which runs until [Server.Close].
func StartServer() *Server {
	return startServer(false)
}

// NewTLSServer starts an HTTPS [Server] and closes it when t ends.
func NewTLSServer(t testing.TB) *Server {
	t.Helper()
	return newServer(t, true)
}

func newServer(t testing.TB, tls bool) *Server {
	t.Helper()
	s := startServer(tls)
	t.Cleanup(s.Close)
	return s
}

func startServer(tls bool) *Server {
	s := &Server{
		objects:  map[string]Object{},
		requests: map[string]int{},
	}
	h := http.HandlerFunc(s.serve)
	if tls {
		s.srv = httptest.NewTLSServer(h)
	} else {
		s.srv = httptest.NewServer(h)
	}
	s.URL = s.srv.URL
	return s
}

// Close the server, and wait for the requests that it is answering.
func (s *Server) Close() {
	s.srv.Close()
}

// CertPool containing the server's TLS certificate, or nil if the server does not use TLS.
func (s *Server) CertPool() *x509.CertPool {
	cert := s.srv.Certificate()
	if cert == nil {
		return nil
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return pool
}

// SetHook for incoming requests. If hook returns true, the server skips its default handling; nil
// clears the hook.
func (s *Server) SetHook(hook func(w http.ResponseWriter, r *http.Request) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hook = hook
}

// Key of a path-style request to bucket "bucket".
func (s *Server) Key(r *http.Request) string {
	return strings.TrimPrefix(r.URL.Path, "/bucket/")
}

// Count of requests received with method and key.
func (s *Server) Count(method, key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests[method+" "+key]
}

// Requests received, keyed by "<method> <key>".
func (s *Server) Requests() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.requests)
}

// Object at key, and whether it exists.
func (s *Server) Object(key string) (Object, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[key]
	if !ok {
		return Object{}, false
	}
	o.Data = bytes.Clone(o.Data)
	return o, true
}

// Put data directly at key without HTTP checks, returning its ETag.
func (s *Server) Put(key string, data []byte) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := Object{Data: bytes.Clone(data), ETag: etag(data)}
	s.objects[key] = o
	return o.ETag
}

// Snapshot of the objects of the server as they are now, for [Server.Restore].
func (s *Server) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Snapshot{objects: maps.Clone(s.objects)}
}

// Restore the objects of the snapshot, in place of all that the server holds. The counts of the
// requests stay. A snapshot can be restored any number of times.
func (s *Server) Restore(snapshot Snapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects = maps.Clone(snapshot.objects)
}

func etag(data []byte) string {
	return fmt.Sprintf(`"%x"`, md5.Sum(data))
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests[r.Method+" "+s.Key(r)]++
	hook := s.hook
	s.mu.Unlock()
	if hook != nil && hook(w, r) {
		return
	}
	key, ok := strings.CutPrefix(r.URL.Path, "/bucket/")
	if !ok {
		Fail(w, http.StatusNotFound, "NoSuchBucket")
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.get(w, r, key)
	case http.MethodPut:
		data, err := io.ReadAll(r.Body)
		if err != nil {
			// A body cut short gets no answer: net/http would answer 200 without an ETag, which S3
			// never sends, and which the client may read before its own error of the body.
			Cut(w)
			return
		}
		s.put(w, r, key, data)
	default:
		Fail(w, http.StatusMethodNotAllowed, "MethodNotAllowed")
	}
}

func (s *Server) get(w http.ResponseWriter, r *http.Request, key string) {
	s.mu.Lock()
	o, ok := s.objects[key]
	s.mu.Unlock()
	if !ok {
		Fail(w, http.StatusNotFound, "NoSuchKey")
		return
	}
	w.Header().Set("ETag", o.ETag)
	w.Header().Set("Content-Length", fmt.Sprint(len(o.Data)))
	if o.Checksum != "" && r.Header.Get("x-amz-checksum-mode") == "ENABLED" {
		w.Header().Set("x-amz-checksum-sha256", o.Checksum)
		w.Header().Set("x-amz-checksum-type", "FULL_OBJECT")
	}
	_, _ = w.Write(o.Data)
}

func (s *Server) put(w http.ResponseWriter, r *http.Request, key string, data []byte) {
	sum := sha256.Sum256(data)
	if h := r.Header.Get("x-amz-content-sha256"); h != "UNSIGNED-PAYLOAD" && h != hex.EncodeToString(sum[:]) {
		Fail(w, http.StatusBadRequest, "XAmzContentSHA256Mismatch")
		return
	}
	if h := r.Header.Get("x-amz-checksum-sha256"); h != "" && h != base64.StdEncoding.EncodeToString(sum[:]) {
		Fail(w, http.StatusBadRequest, "BadDigest")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current, exists := s.objects[key]
	switch match := r.Header.Get("If-Match"); {
	case r.Header.Get("If-None-Match") == "*" && exists:
		Fail(w, http.StatusPreconditionFailed, "PreconditionFailed")
		return
	case match != "" && !exists:
		Fail(w, http.StatusNotFound, "NoSuchKey")
		return
	case match != "" && match != current.ETag:
		Fail(w, http.StatusPreconditionFailed, "PreconditionFailed")
		return
	}
	o := Object{Data: data, ETag: etag(data), Checksum: r.Header.Get("x-amz-checksum-sha256")}
	s.objects[key] = o
	w.Header().Set("ETag", o.ETag)
	w.Header().Set("x-amz-request-id", "fake-request")
	w.WriteHeader(http.StatusOK)
}

// Fail the request with an S3 XML error response, or with status alone if code is empty.
func Fail(w http.ResponseWriter, status int, code string) {
	w.Header().Set("x-amz-request-id", "fake-request")
	if code == "" {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>%v</Code><Message>%v</Message><RequestId>fake-request</RequestId></Error>`, code, code)
}

// Cut the connection of the request without an answer.
func Cut(w http.ResponseWriter) {
	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		panic(err)
	}
	_ = conn.Close()
}
