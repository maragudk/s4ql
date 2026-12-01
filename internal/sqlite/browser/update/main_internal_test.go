package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha3"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
		root := t.TempDir()
		t.Chdir(root)
		is.NotError(t, os.MkdirAll(target.Dir, 0o755))

		archive := zipOf(t, "sqlite-wasm-3540100/jswasm/", files)
		page := productPage("3.54.1", "2026/sqlite-wasm-3540100.zip", archive)

		srv := newServer(t, &page, &archive)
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
			got, err := os.ReadFile(filepath.Join(target.Dir, name))
			is.NotError(t, err)
			is.Equal(t, string(want), string(got))
		}
		_, err := os.Stat("internal/sqlite/source.h")
		is.True(t, os.IsNotExist(err))

		stdout.Reset()
		is.NotError(t, runner.Run([]string{"-verify"}))
		is.Equal(t, "Verified the SQLite 3.54.1 WebAssembly build against "+srv.URL+"/2026/sqlite-wasm-3540100.zip\n", stdout.String())
	})

	t.Run("should fail on wrong hash, wrong size, missing file, modified file, and bad URL", func(t *testing.T) {
		root := t.TempDir()
		t.Chdir(root)
		is.NotError(t, os.MkdirAll(target.Dir, 0o755))

		archive := zipOf(t, "sqlite-wasm-3540100/jswasm/", files)
		page := productPage("3.54.1", "2026/sqlite-wasm-3540100.zip", archive)
		srvPage := page
		srvArchive := archive

		srv := newServer(t, &srvPage, &srvArchive)
		var stdout, stderr bytes.Buffer
		runner := vendortool.Runner{
			Target:       target,
			BaseURL:      srv.URL + "/",
			DownloadPage: srv.URL + "/download.html",
			Client:       srv.Client(),
			Stdout:       &stdout,
			Stderr:       &stderr,
		}

		// Bad URL.
		err := runner.Run([]string{"-version", "3.54.1", "-url", "https://example.com/sqlite-wasm-3540100.zip", "-sha3", sha3Hex(archive)})
		is.True(t, strings.Contains(err.Error(), "is not the WebAssembly build of SQLite 3.54.1"))

		// Wrong hash.
		err = runner.Run([]string{"-version", "3.54.1", "-url", srv.URL + "/2026/sqlite-wasm-3540100.zip", "-sha3", strings.Repeat("0", 64)})
		is.True(t, strings.Contains(err.Error(), "archive SHA3-256 is"))

		// Wrong size.
		srvArchive = append(bytes.Clone(archive), 'x')
		err = runner.Run([]string{"-version", "3.54.1"})
		is.True(t, strings.Contains(err.Error(), "archive size is"))

		// Missing file in archive.
		srvArchive = zipOf(t, "sqlite-wasm-3540100/jswasm/", map[string][]byte{"sqlite3.js": files["sqlite3.js"]})
		srvPage = productPage("3.54.1", "2026/sqlite-wasm-3540100.zip", srvArchive)
		err = runner.Run([]string{"-version", "3.54.1"})
		is.True(t, strings.Contains(err.Error(), "sqlite-wasm-3540100/jswasm/sqlite3.wasm not in archive"))

		// Vendor valid files, then verify failures.
		srvArchive = archive
		srvPage = page
		is.NotError(t, runner.Run([]string{"-version", "3.54.1"}))

		// Modified vendored file.
		is.NotError(t, os.WriteFile(filepath.Join(target.Dir, "sqlite3.js"), []byte("modified"), 0o644))
		err = runner.Run([]string{"-verify"})
		is.Equal(t, "sqlite3.js differs from the archive", err.Error())

		// Missing vendored file.
		is.NotError(t, os.Remove(filepath.Join(target.Dir, "sqlite3.js")))
		err = runner.Run([]string{"-verify"})
		is.True(t, errors.Is(err, os.ErrNotExist))

		// Tampered manifest checksum.
		is.NotError(t, os.WriteFile(filepath.Join(target.Dir, "sqlite3.js"), files["sqlite3.js"], 0o644))
		raw, readErr := os.ReadFile(target.ManifestPath)
		is.NotError(t, readErr)
		var m map[string]any
		is.NotError(t, json.Unmarshal(raw, &m))
		m["sha256"] = strings.Repeat("f", 64)
		b, marshalErr := json.Marshal(m)
		is.NotError(t, marshalErr)
		is.NotError(t, os.WriteFile(target.ManifestPath, b, 0o644))
		err = runner.Run([]string{"-verify"})
		is.True(t, strings.Contains(err.Error(), "archive SHA-256 is"))
	})
}

func newServer(t *testing.T, page, archive *[]byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/download.html":
			_, _ = w.Write(*page)
		case "/2026/sqlite-wasm-3540100.zip":
			_, _ = w.Write(*archive)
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
