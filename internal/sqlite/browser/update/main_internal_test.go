package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha3"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sqlite/internal/vendortool"
)

func TestBrowserUpdate(t *testing.T) {
	files := map[string][]byte{
		"sqlite3.js":   []byte("sqlite3-js"),
		"sqlite3.wasm": []byte("sqlite3-wasm"),
	}

	t.Run("should vendor and verify the jswasm build without source.h", func(t *testing.T) {
		is.Equal(t, "internal/sqlite/browser", target.Dir)
		is.Equal(t, "internal/sqlite/browser/source.json", target.ManifestPath)
		is.Equal(t, "", target.HeaderPath)
		is.EqualSlice(t, []string{"sqlite3.js", "sqlite3.wasm"}, target.Files)
		is.Equal(t, "the WebAssembly build", target.ArchiveDescription)

		root := t.TempDir()
		t.Chdir(root)
		is.NotError(t, os.MkdirAll("internal/sqlite/browser", 0o755))

		archive := zipOf(t, "sqlite-wasm-3540100/jswasm/", files)
		page := productPage("3.54.1", "2026/sqlite-wasm-3540100.zip", archive)

		srv := newServer(t, page, archive)
		var stdout, stderr bytes.Buffer
		runner := vendortool.Runner{
			Target:       target,
			BaseURL:      srv.URL + "/",
			DownloadPage: srv.URL + "/download.html",
			Client:       srv.Client(),
			Stdout:       &stdout,
			Stderr:       &stderr,
		}

		is.NotError(t, runner.Run([]string{"-version", "3.54.1"}))
		is.Equal(t, "Vendored the SQLite 3.54.1 WebAssembly build from "+srv.URL+"/2026/sqlite-wasm-3540100.zip\n", stdout.String())

		for name, want := range files {
			got, err := os.ReadFile(filepath.Join("internal/sqlite/browser", name))
			is.NotError(t, err)
			is.Equal(t, string(want), string(got))
		}
		_, err := os.Stat("internal/sqlite/browser/source.json")
		is.NotError(t, err)
		_, err = os.Stat("internal/sqlite/source.h")
		is.True(t, os.IsNotExist(err))

		stdout.Reset()
		is.NotError(t, runner.Run([]string{"-verify"}))
		is.Equal(t, "Verified the SQLite 3.54.1 WebAssembly build against "+srv.URL+"/2026/sqlite-wasm-3540100.zip\n", stdout.String())
	})
}

func newServer(t *testing.T, page, archive []byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/download.html":
			_, _ = w.Write(page)
		case "/2026/sqlite-wasm-3540100.zip":
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func productPage(version, relPath string, archive []byte) []byte {
	return []byte("PRODUCT," + version + "," + relPath + "," + fmt.Sprint(len(archive)) + "," + sha3Hex(archive) + "\n")
}

func sha3Hex(b []byte) string {
	sum := sha3.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func zipOf(t *testing.T, prefix string, contents map[string][]byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for name, content := range contents {
		f, err := w.Create(prefix + name)
		is.NotError(t, err)
		_, err = f.Write(content)
		is.NotError(t, err)
	}
	is.NotError(t, w.Close())
	return b.Bytes()
}
