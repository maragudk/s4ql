package s3test_test

import (
	"crypto/md5"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/store/s3test"
)

func putRequest(t *testing.T, url string, body string, headers map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, url, strings.NewReader(body))
	is.NotError(t, err)
	sum := sha256.Sum256([]byte(body))
	req.Header.Set("x-amz-content-sha256", hex.EncodeToString(sum[:]))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	is.NotError(t, err)
	return res
}

func readBody(t *testing.T, res *http.Response) string {
	t.Helper()
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	is.NotError(t, err)
	return string(b)
}

func TestNewServer(t *testing.T) {
	t.Run("should serve over HTTP with nil CertPool and handle missing bucket, missing key, and unsupported methods", func(t *testing.T) {
		srv := s3test.NewServer(t)
		is.True(t, strings.HasPrefix(srv.URL, "http://"), srv.URL)
		is.Nil(t, srv.CertPool())

		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/other/k", nil)
		is.NotError(t, err)
		res, err := http.DefaultClient.Do(req)
		is.NotError(t, err)
		body := readBody(t, res)
		is.Equal(t, http.StatusNotFound, res.StatusCode)
		is.True(t, strings.Contains(body, "<Code>NoSuchBucket</Code>"), body)

		req, err = http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/bucket/missing", nil)
		is.NotError(t, err)
		res, err = http.DefaultClient.Do(req)
		is.NotError(t, err)
		body = readBody(t, res)
		is.Equal(t, http.StatusNotFound, res.StatusCode)
		is.True(t, strings.Contains(body, "<Code>NoSuchKey</Code>"), body)

		req, err = http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/bucket/k", nil)
		is.NotError(t, err)
		res, err = http.DefaultClient.Do(req)
		is.NotError(t, err)
		body = readBody(t, res)
		is.Equal(t, http.StatusMethodNotAllowed, res.StatusCode)
		is.True(t, strings.Contains(body, "<Code>MethodNotAllowed</Code>"), body)
	})
}

func TestNewTLSServer(t *testing.T) {
	t.Run("should serve over HTTPS and trust only clients configured with its CertPool", func(t *testing.T) {
		srv := s3test.NewTLSServer(t)
		is.True(t, strings.HasPrefix(srv.URL, "https://"), srv.URL)
		pool := srv.CertPool()
		is.NotNil(t, pool)

		srv.Put("k", []byte("hello"))

		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/bucket/k", nil)
		is.NotError(t, err)
		_, err = http.DefaultClient.Do(req)
		is.True(t, err != nil)

		client := &http.Client{
			Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}},
		}
		defer client.CloseIdleConnections()
		res, err := client.Do(req)
		is.NotError(t, err)
		is.Equal(t, http.StatusOK, res.StatusCode)
		is.Equal(t, "hello", readBody(t, res))
	})
}

func TestServer_PutAndGet(t *testing.T) {
	t.Run("should enforce If-None-Match and If-Match, validate hashes, and return ETag and optional checksum", func(t *testing.T) {
		srv := s3test.NewServer(t)
		sum := sha256.Sum256([]byte("one"))
		b64 := base64.StdEncoding.EncodeToString(sum[:])
		wantETag := fmt.Sprintf(`"%x"`, md5.Sum([]byte("one")))

		res := putRequest(t, srv.URL+"/bucket/k", "one", map[string]string{
			"If-None-Match":         "*",
			"x-amz-checksum-sha256": b64,
		})
		_ = readBody(t, res)
		is.Equal(t, http.StatusOK, res.StatusCode)
		is.Equal(t, wantETag, res.Header.Get("ETag"))
		is.Equal(t, "fake-request", res.Header.Get("x-amz-request-id"))

		res = putRequest(t, srv.URL+"/bucket/k", "two", map[string]string{"If-None-Match": "*"})
		body := readBody(t, res)
		is.Equal(t, http.StatusPreconditionFailed, res.StatusCode)
		is.True(t, strings.Contains(body, "<Code>PreconditionFailed</Code>"), body)

		res = putRequest(t, srv.URL+"/bucket/other", "two", map[string]string{"If-Match": wantETag})
		body = readBody(t, res)
		is.Equal(t, http.StatusNotFound, res.StatusCode)
		is.True(t, strings.Contains(body, "<Code>NoSuchKey</Code>"), body)

		res = putRequest(t, srv.URL+"/bucket/k", "two", map[string]string{"If-Match": `"wrong"`})
		body = readBody(t, res)
		is.Equal(t, http.StatusPreconditionFailed, res.StatusCode)
		is.True(t, strings.Contains(body, "<Code>PreconditionFailed</Code>"), body)

		res = putRequest(t, srv.URL+"/bucket/k", "two", map[string]string{
			"If-Match":             wantETag,
			"x-amz-content-sha256": "UNSIGNED-PAYLOAD",
		})
		_ = readBody(t, res)
		is.Equal(t, http.StatusOK, res.StatusCode)
		wantETagTwo := fmt.Sprintf(`"%x"`, md5.Sum([]byte("two")))
		is.Equal(t, wantETagTwo, res.Header.Get("ETag"))

		// Put with checksum and read back without and with checksum mode enabled.
		res = putRequest(t, srv.URL+"/bucket/checked", "one", map[string]string{
			"If-None-Match":         "*",
			"x-amz-checksum-sha256": b64,
		})
		_ = readBody(t, res)
		is.Equal(t, http.StatusOK, res.StatusCode)

		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/bucket/checked", nil)
		is.NotError(t, err)
		res, err = http.DefaultClient.Do(req)
		is.NotError(t, err)
		is.Equal(t, "one", readBody(t, res))
		is.Equal(t, "", res.Header.Get("x-amz-checksum-sha256"))
		is.Equal(t, "", res.Header.Get("x-amz-checksum-type"))

		req.Header.Set("x-amz-checksum-mode", "ENABLED")
		res, err = http.DefaultClient.Do(req)
		is.NotError(t, err)
		is.Equal(t, "one", readBody(t, res))
		is.Equal(t, wantETag, res.Header.Get("ETag"))
		is.Equal(t, "3", res.Header.Get("Content-Length"))
		is.Equal(t, b64, res.Header.Get("x-amz-checksum-sha256"))
		is.Equal(t, "FULL_OBJECT", res.Header.Get("x-amz-checksum-type"))
	})

	t.Run("should reject mismatched content sha256 or checksum sha256", func(t *testing.T) {
		srv := s3test.NewServer(t)

		res := putRequest(t, srv.URL+"/bucket/k", "data", map[string]string{
			"x-amz-content-sha256": "0000",
		})
		body := readBody(t, res)
		is.Equal(t, http.StatusBadRequest, res.StatusCode)
		is.True(t, strings.Contains(body, "<Code>XAmzContentSHA256Mismatch</Code>"), body)

		res = putRequest(t, srv.URL+"/bucket/k", "data", map[string]string{
			"x-amz-checksum-sha256": base64.StdEncoding.EncodeToString(make([]byte, 32)),
		})
		body = readBody(t, res)
		is.Equal(t, http.StatusBadRequest, res.StatusCode)
		is.True(t, strings.Contains(body, "<Code>BadDigest</Code>"), body)
	})

	t.Run("should cut the connection without an answer when the body of a PUT is cut short", func(t *testing.T) {
		srv := s3test.NewServer(t)

		conn, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
		is.NotError(t, err)
		defer func() { _ = conn.Close() }()

		// The headers announce ten bytes, and the client sends three and closes its side, so the
		// server reads an unexpected EOF from the body before it can answer.
		_, err = io.WriteString(conn, "PUT /bucket/k HTTP/1.1\r\nHost: fake\r\nContent-Length: 10\r\n"+
			"x-amz-content-sha256: UNSIGNED-PAYLOAD\r\n\r\nabc")
		is.NotError(t, err)
		is.NotError(t, conn.(*net.TCPConn).CloseWrite())

		answer, err := io.ReadAll(conn)
		is.NotError(t, err)
		is.Equal(t, "", string(answer))
		_, ok := srv.Object("k")
		is.True(t, !ok)
	})

	t.Run("should store and return isolated copies via Put and Object", func(t *testing.T) {
		srv := s3test.NewServer(t)
		_, ok := srv.Object("missing")
		is.True(t, !ok)

		data := []byte("hello")
		etag := srv.Put("k", data)
		data[0] = 'X'
		is.Equal(t, fmt.Sprintf(`"%x"`, md5.Sum([]byte("hello"))), etag)

		obj, ok := srv.Object("k")
		is.True(t, ok)
		is.Equal(t, "hello", string(obj.Data))
		is.Equal(t, etag, obj.ETag)
		obj.Data[0] = 'Y'

		obj2, ok := srv.Object("k")
		is.True(t, ok)
		is.Equal(t, "hello", string(obj2.Data))
	})
}

func TestServer_HookAndCounts(t *testing.T) {
	t.Run("should count requests, allow Hook overrides, and clone Requests", func(t *testing.T) {
		srv := s3test.NewServer(t)
		var keys []string
		srv.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
			keys = append(keys, srv.Key(r))
			if srv.Key(r) == "intercept" {
				s3test.Fail(w, http.StatusServiceUnavailable, "SlowDown")
				return true
			}
			return false
		})

		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/bucket/intercept", nil)
		is.NotError(t, err)
		res, err := http.DefaultClient.Do(req)
		is.NotError(t, err)
		body := readBody(t, res)
		is.Equal(t, http.StatusServiceUnavailable, res.StatusCode)
		is.True(t, strings.Contains(body, "<Code>SlowDown</Code>"), body)

		srv.Put("pass", []byte("ok"))
		req, err = http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/bucket/pass", nil)
		is.NotError(t, err)
		res, err = http.DefaultClient.Do(req)
		is.NotError(t, err)
		is.Equal(t, "ok", readBody(t, res))

		srv.SetHook(nil)
		req, err = http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/bucket/intercept", nil)
		is.NotError(t, err)
		res, err = http.DefaultClient.Do(req)
		is.NotError(t, err)
		_ = readBody(t, res)
		is.Equal(t, http.StatusNotFound, res.StatusCode)

		is.EqualSlice(t, []string{"intercept", "pass"}, keys)
		is.Equal(t, 2, srv.Count(http.MethodGet, "intercept"))
		is.Equal(t, 1, srv.Count(http.MethodGet, "pass"))

		reqs := srv.Requests()
		reqs["PUT forged"] = 99
		is.Equal(t, 0, srv.Count(http.MethodPut, "forged"))
	})
}

func TestFailAndCut(t *testing.T) {
	t.Run("should write XML errors with a code and status alone without a code", func(t *testing.T) {
		rec := httptest.NewRecorder()
		s3test.Fail(rec, http.StatusPreconditionFailed, "")
		is.Equal(t, http.StatusPreconditionFailed, rec.Code)
		is.Equal(t, "fake-request", rec.Header().Get("x-amz-request-id"))
		is.Equal(t, "", rec.Body.String())

		rec = httptest.NewRecorder()
		s3test.Fail(rec, http.StatusBadRequest, "EntityTooLarge")
		is.Equal(t, http.StatusBadRequest, rec.Code)
		is.Equal(t, "application/xml", rec.Header().Get("Content-Type"))
		is.Equal(t, "fake-request", rec.Header().Get("x-amz-request-id"))
		is.Equal(t, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>EntityTooLarge</Code><Message>EntityTooLarge</Message><RequestId>fake-request</RequestId></Error>`, rec.Body.String())
	})

	t.Run("should cut the connection without sending a response", func(t *testing.T) {
		srv := s3test.NewServer(t)
		srv.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
			s3test.Cut(w)
			return true
		})
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/bucket/k", nil)
		is.NotError(t, err)
		_, err = http.DefaultClient.Do(req)
		is.True(t, err != nil)
	})
}

func TestStartServer(t *testing.T) {
	t.Run("should serve until it is closed", func(t *testing.T) {
		srv := s3test.StartServer()
		res := putRequest(t, srv.URL+"/bucket/k", "v", nil)
		_ = readBody(t, res)
		is.Equal(t, http.StatusOK, res.StatusCode)

		srv.Close()
		_, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
		is.True(t, err != nil, "the server still listens")
	})
}

func TestServer_Restore(t *testing.T) {
	t.Run("should bring back the objects of the snapshot each time, with their ETags and checksums, and drop later ones", func(t *testing.T) {
		srv := s3test.NewServer(t)
		sum := sha256.Sum256([]byte("one"))
		_ = readBody(t, putRequest(t, srv.URL+"/bucket/a", "one", map[string]string{"x-amz-checksum-sha256": base64.StdEncoding.EncodeToString(sum[:])}))
		before, ok := srv.Object("a")
		is.True(t, ok)
		snapshot := srv.Snapshot()

		for range 2 {
			_ = readBody(t, putRequest(t, srv.URL+"/bucket/a", "two", nil))
			_ = readBody(t, putRequest(t, srv.URL+"/bucket/b", "later", nil))
			srv.Restore(snapshot)

			after, ok := srv.Object("a")
			is.True(t, ok)
			is.Equal(t, "one", string(after.Data))
			is.Equal(t, before.ETag, after.ETag)
			is.Equal(t, base64.StdEncoding.EncodeToString(sum[:]), after.Checksum)
			_, ok = srv.Object("b")
			is.True(t, !ok, "an object from after the snapshot is there")
		}
	})
}
