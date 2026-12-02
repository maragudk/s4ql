package vendortool

import (
	"archive/zip"
	"bytes"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"maragu.dev/is"
)

func amalgamationTarget(dir, manifestPath, headerPath string) Target {
	return Target{
		Dir:                dir,
		ManifestPath:       manifestPath,
		HeaderPath:         headerPath,
		GeneratedBy:        "internal/sqlite/update",
		Files:              []string{"sqlite3.c", "sqlite3.h", "sqlite3ext.h", "shell.c"},
		ArchivePrefix:      "sqlite-amalgamation",
		ArchiveDescription: "the amalgamation",
		URLFlagUsage:       "download URL of the amalgamation zip, if not on the download page",
	}
}

func browserTarget(dir, manifestPath string) Target {
	return Target{
		Dir:                dir,
		ManifestPath:       manifestPath,
		Files:              []string{"sqlite3.js", "sqlite3.wasm"},
		ArchivePrefix:      "sqlite-wasm",
		InnerDir:           "jswasm/",
		ArchiveDescription: "the WebAssembly build",
		URLFlagUsage:       "download URL of the sqlite-wasm zip, if not on the download page",
		BuildSuffix:        "WebAssembly build",
	}
}

func TestVersionNumber(t *testing.T) {
	tests := []struct {
		version  string
		expected int
	}{
		{version: "3.54.1", expected: 3540100},
		{version: "3.8.11", expected: 3081100},
		{version: "3.100.0", expected: 0},
		{version: "3.54", expected: 0},
		{version: "3.54.x", expected: 0},
		{version: "3.-1.0", expected: 0},
	}

	for _, test := range tests {
		t.Run("should encode "+test.version+" as in SQLite file names, or fail", func(t *testing.T) {
			n, err := versionNumber(test.version)
			if test.expected == 0 {
				is.True(t, err != nil)
				return
			}
			is.NotError(t, err)
			is.Equal(t, test.expected, n)
		})
	}
}

func TestFindProduct(t *testing.T) {
	page := []byte(`<!--
Download product data for scripts to read
PRODUCT,VERSION,RELATIVE-URL,SIZE-IN-BYTES,SHA3-HASH
PRODUCT,3.54.1,2026/sqlite-src-3540100.zip,14899528,877c6f4996ce7adb368686bce21638de9e3d91534832ad3d9d119037d1bc22ad
PRODUCT,3.54.1,2026/sqlite-amalgamation-3540100.zip,2990966,92281c86e2957f9b9305890f9ac04204caa7b677cc868dc326d942689df28e30
PRODUCT,3.54.1,2026/sqlite-wasm-3540100.zip,728897,87e24f6a4588692310b7942dc2fa7c7275bb9ba2e01d553e4115aa4a904a0050
-->`)

	t.Run("should find the amalgamation zip of the given version", func(t *testing.T) {
		p, err := amalgamationTarget("", "", "").findProduct(page, "3.54.1", "https://sqlite.org/download.html")
		is.NotError(t, err)
		is.Equal(t, "2026/sqlite-amalgamation-3540100.zip", p.path)
		is.Equal(t, 2990966, p.size)
		is.Equal(t, "92281c86e2957f9b9305890f9ac04204caa7b677cc868dc326d942689df28e30", p.sha3)
	})

	t.Run("should find the wasm zip of the given version", func(t *testing.T) {
		p, err := browserTarget("", "").findProduct(page, "3.54.1", "https://sqlite.org/download.html")
		is.NotError(t, err)
		is.Equal(t, "2026/sqlite-wasm-3540100.zip", p.path)
		is.Equal(t, 728897, p.size)
		is.Equal(t, "87e24f6a4588692310b7942dc2fa7c7275bb9ba2e01d553e4115aa4a904a0050", p.sha3)
	})

	t.Run("should fail for a version not on the page", func(t *testing.T) {
		_, err := amalgamationTarget("", "", "").findProduct(page, "3.54.0", "https://sqlite.org/download.html")
		is.True(t, err != nil)
	})
}

func TestTarget_checkURL(t *testing.T) {
	t.Run("should accept valid URLs for amalgamation and wasm on sqlite.org", func(t *testing.T) {
		is.NotError(t, amalgamationTarget("", "", "").checkURL("https://sqlite.org/2026/sqlite-amalgamation-3540100.zip", "3.54.1", "https://sqlite.org/"))
		is.NotError(t, browserTarget("", "").checkURL("https://sqlite.org/2026/sqlite-wasm-3540100.zip", "3.54.1", "https://sqlite.org/"))
	})

	t.Run("should refuse another host, scheme, version, or file", func(t *testing.T) {
		am := amalgamationTarget("", "", "")
		is.True(t, am.checkURL("https://example.com/2026/sqlite-amalgamation-3540100.zip", "3.54.1", "https://sqlite.org/") != nil)
		is.True(t, am.checkURL("http://sqlite.org/2026/sqlite-amalgamation-3540100.zip", "3.54.1", "https://sqlite.org/") != nil)
		is.True(t, am.checkURL("https://sqlite.org/2026/sqlite-amalgamation-3540000.zip", "3.54.1", "https://sqlite.org/") != nil)
		is.True(t, am.checkURL("https://sqlite.org/2026/sqlite-src-3540100.zip", "3.54.1", "https://sqlite.org/") != nil)

		br := browserTarget("", "")
		is.True(t, br.checkURL("https://sqlite.org/2026/sqlite-amalgamation-3540100.zip", "3.54.1", "https://sqlite.org/") != nil)
		is.True(t, br.checkURL("https://sqlite.org.evil.com/sqlite-wasm-3540100.zip", "3.54.1", "https://sqlite.org/") != nil)
	})
}

func TestCheckArchive(t *testing.T) {
	archive := []byte("archive")
	sha3Sum, sha256Sum := sha3Hex(archive), sha256Hex(archive)

	t.Run("should accept the right size and checksums", func(t *testing.T) {
		is.NotError(t, checkArchive(archive, len(archive), sha3Sum, sha256Sum))
		is.NotError(t, checkArchive(archive, -1, sha3Sum, ""))
	})

	t.Run("should refuse a wrong size or checksum", func(t *testing.T) {
		is.True(t, checkArchive(archive, len(archive)+1, sha3Sum, sha256Sum) != nil)
		is.True(t, checkArchive(archive, len(archive), sha256Sum, sha256Sum) != nil)
		is.True(t, checkArchive(archive, len(archive), sha3Sum, sha3Sum) != nil)
		is.True(t, checkArchive(archive, len(archive), "", "") != nil)
	})
}

func TestTarget_checkVendored(t *testing.T) {
	t.Run("should verify amalgamation files and source.h", func(t *testing.T) {
		contents := map[string][]byte{
			"sqlite3.c":    []byte("c"),
			"sqlite3.h":    []byte("h"),
			"sqlite3ext.h": []byte("ext"),
			"shell.c":      []byte("shell"),
		}
		target := amalgamationTarget("internal/sqlite/c", "internal/sqlite/c/source.json", "internal/sqlite/source.h")
		archive := zipOf(t, "sqlite-amalgamation-3540100/", contents)
		m := manifest{Version: "3.54.1", Files: map[string]string{}}
		for name, b := range contents {
			m.Files[name] = sha256Hex(b)
		}

		is.NotError(t, target.checkVendored(m, archive, contents, target.header(m)))

		local := map[string][]byte{}
		for name, b := range contents {
			local[name] = b
		}
		local["shell.c"] = []byte("changed")
		err := target.checkVendored(m, archive, local, target.header(m))
		is.Equal(t, "shell.c differs from the archive", errorString(t, err))

		wrong := manifest{Version: m.Version, Files: map[string]string{}}
		for name, sum := range m.Files {
			wrong.Files[name] = sum
		}
		wrong.Files["sqlite3.c"] = sha256Hex([]byte("other"))
		err = target.checkVendored(wrong, archive, contents, target.header(wrong))
		is.True(t, strings.HasPrefix(errorString(t, err), "SHA-256 of sqlite3.c is"))

		err = target.checkVendored(m, archive, contents, []byte("#define S4QL_SQLITE_VERSION \"3.54.1\"\n"))
		is.Equal(t, "source.h does not match the manifest; run the update again", errorString(t, err))

		err = target.checkVendored(m, zipOf(t, "other/", contents), contents, target.header(m))
		is.True(t, err != nil)

		err = target.checkVendored(m, []byte("not a zip"), contents, target.header(m))
		is.True(t, err != nil)
	})

	t.Run("should verify browser jswasm files without source.h", func(t *testing.T) {
		contents := map[string][]byte{
			"sqlite3.js":   []byte("js"),
			"sqlite3.wasm": []byte("wasm"),
		}
		target := browserTarget("internal/sqlite/browser", "internal/sqlite/browser/source.json")
		archive := zipOf(t, "sqlite-wasm-3540100/jswasm/", contents)
		m := manifest{Version: "3.54.1", Files: map[string]string{}}
		for name, b := range contents {
			m.Files[name] = sha256Hex(b)
		}

		is.NotError(t, target.checkVendored(m, archive, contents, nil))

		err := target.checkVendored(m, zipOf(t, "sqlite-wasm-3540100/", contents), contents, nil)
		is.Equal(t, "sqlite-wasm-3540100/jswasm/sqlite3.js not in archive", errorString(t, err))

		err = target.checkVendored(m, archive, map[string][]byte{"sqlite3.js": contents["sqlite3.js"]}, nil)
		is.True(t, err != nil)
	})
}

func TestTarget_header(t *testing.T) {
	t.Run("should define the version and the SHA-256 of each vendored file", func(t *testing.T) {
		target := amalgamationTarget("internal/sqlite/c", "internal/sqlite/c/source.json", "internal/sqlite/source.h")
		h := string(target.header(manifest{Version: "3.54.1", Files: map[string]string{
			"sqlite3.c": "a", "sqlite3.h": "b", "sqlite3ext.h": "c", "shell.c": "d",
		}}))
		is.True(t, strings.Contains(h, "** Code generated by internal/sqlite/update. DO NOT EDIT.\n"))
		is.True(t, strings.Contains(h, "#define S4QL_SQLITE_VERSION \"3.54.1\"\n"))
		is.True(t, strings.Contains(h, "#define S4QL_SHA256_SQLITE3_C \"a\"\n"))
		is.True(t, strings.Contains(h, "#define S4QL_SHA256_SQLITE3_H \"b\"\n"))
		is.True(t, strings.Contains(h, "#define S4QL_SHA256_SQLITE3EXT_H \"c\"\n"))
		is.True(t, strings.Contains(h, "#define S4QL_SHA256_SHELL_C \"d\"\n"))
	})
}

func TestWriteAll(t *testing.T) {
	t.Run("should write all files and leave existing files unchanged on error", func(t *testing.T) {
		dir := t.TempDir()
		existing := filepath.Join(dir, "existing.txt")
		is.NotError(t, os.WriteFile(existing, []byte("original"), 0o644))

		err := writeAll(map[string][]byte{
			existing: []byte("updated"),
			filepath.Join(dir, "missing", "nested.txt"): []byte("fail"),
		})
		is.True(t, err != nil)

		got, readErr := os.ReadFile(existing)
		is.NotError(t, readErr)
		is.Equal(t, "original", string(got))
		_, statErr := os.Stat(existing + ".tmp")
		is.True(t, os.IsNotExist(statErr))
	})
}

func TestRunner_Run(t *testing.T) {
	amFiles := map[string][]byte{
		"sqlite3.c":    []byte("sqlite3-c"),
		"sqlite3.h":    []byte("sqlite3-h"),
		"sqlite3ext.h": []byte("sqlite3ext-h"),
		"shell.c":      []byte("shell-c"),
	}
	brFiles := map[string][]byte{
		"sqlite3.js":   []byte("sqlite3-js"),
		"sqlite3.wasm": []byte("sqlite3-wasm"),
	}

	t.Run("should vendor and verify the amalgamation shape with source.h", func(t *testing.T) {
		root := t.TempDir()
		dir := filepath.Join(root, "c")
		manifestPath := filepath.Join(dir, "source.json")
		headerPath := filepath.Join(root, "source.h")
		is.NotError(t, os.MkdirAll(dir, 0o755))

		archive := zipOf(t, "sqlite-amalgamation-3540100/", amFiles)
		page := productPage("3.54.1", "2026/sqlite-amalgamation-3540100.zip", archive)

		srv := newArchiveServer(t, page, map[string][]byte{
			"/2026/sqlite-amalgamation-3540100.zip": archive,
		})
		var stdout, stderr bytes.Buffer
		runner := Runner{
			Target:       amalgamationTarget(dir, manifestPath, headerPath),
			BaseURL:      srv.URL + "/",
			DownloadPage: srv.URL + "/download.html",
			Client:       srv.Client(),
			Stdout:       &stdout,
			Stderr:       &stderr,
		}

		is.NotError(t, runner.Run([]string{"-version", "3.54.1"}))
		is.True(t, strings.Contains(stdout.String(), "Vendored SQLite 3.54.1 from "+srv.URL+"/2026/sqlite-amalgamation-3540100.zip\n"))

		for name, want := range amFiles {
			got, err := os.ReadFile(filepath.Join(dir, name))
			is.NotError(t, err)
			is.Equal(t, string(want), string(got))
		}
		h, err := os.ReadFile(headerPath)
		is.NotError(t, err)
		is.True(t, strings.Contains(string(h), `#define S4QL_SQLITE_VERSION "3.54.1"`))

		stdout.Reset()
		is.NotError(t, runner.Run([]string{"-verify"}))
		is.Equal(t, "Verified SQLite 3.54.1 against "+srv.URL+"/2026/sqlite-amalgamation-3540100.zip\n", stdout.String())

		// Tampered and missing source.h during verify.
		is.NotError(t, os.WriteFile(headerPath, []byte("#define S4QL_SQLITE_VERSION \"3.54.1\"\n"), 0o644))
		is.Equal(t, "source.h does not match the manifest; run the update again", errorString(t, runner.Run([]string{"-verify"})))
		is.NotError(t, os.Remove(headerPath))
		is.True(t, errors.Is(runner.Run([]string{"-verify"}), os.ErrNotExist))
	})

	t.Run("should vendor and verify the browser jswasm shape without source.h", func(t *testing.T) {
		root := t.TempDir()
		dir := filepath.Join(root, "browser")
		manifestPath := filepath.Join(dir, "source.json")
		is.NotError(t, os.MkdirAll(dir, 0o755))

		archive := zipOf(t, "sqlite-wasm-3540100/jswasm/", brFiles)
		page := productPage("3.54.1", "2026/sqlite-wasm-3540100.zip", archive)

		srv := newArchiveServer(t, page, map[string][]byte{
			"/2026/sqlite-wasm-3540100.zip": archive,
		})
		var stdout, stderr bytes.Buffer
		runner := Runner{
			Target:       browserTarget(dir, manifestPath),
			BaseURL:      srv.URL + "/",
			DownloadPage: srv.URL + "/download.html",
			Client:       srv.Client(),
			Stdout:       &stdout,
			Stderr:       &stderr,
		}

		is.NotError(t, runner.Run([]string{"-version", "3.54.1"}))
		is.Equal(t, "Vendored the SQLite 3.54.1 WebAssembly build from "+srv.URL+"/2026/sqlite-wasm-3540100.zip\n", stdout.String())

		for name, want := range brFiles {
			got, err := os.ReadFile(filepath.Join(dir, name))
			is.NotError(t, err)
			is.Equal(t, string(want), string(got))
		}
		_, statErr := os.Stat(filepath.Join(root, "source.h"))
		is.True(t, os.IsNotExist(statErr))

		stdout.Reset()
		is.NotError(t, runner.Run([]string{"-verify"}))
		is.Equal(t, "Verified the SQLite 3.54.1 WebAssembly build against "+srv.URL+"/2026/sqlite-wasm-3540100.zip\n", stdout.String())
	})

	t.Run("should support -url with uppercase -sha3 and verify after version leaves download page", func(t *testing.T) {
		root := t.TempDir()
		dir := filepath.Join(root, "browser")
		manifestPath := filepath.Join(dir, "source.json")
		is.NotError(t, os.MkdirAll(dir, 0o755))

		archive := zipOf(t, "sqlite-wasm-3540100/jswasm/", brFiles)
		srv := newArchiveServer(t, []byte("PRODUCT,3.55.0,2026/sqlite-wasm-3550000.zip,1,"+strings.Repeat("0", 64)+"\n"), map[string][]byte{
			"/2026/sqlite-wasm-3540100.zip": archive,
		})

		var stdout bytes.Buffer
		runner := Runner{
			Target:       browserTarget(dir, manifestPath),
			BaseURL:      srv.URL + "/",
			DownloadPage: srv.URL + "/download.html",
			Stdout:       &stdout,
		}

		err := runner.Run([]string{"-version", "3.54.1", "-url", srv.URL + "/2026/sqlite-wasm-3540100.zip", "-sha3", strings.ToUpper(sha3Hex(archive))})
		is.NotError(t, err)

		stdout.Reset()
		is.NotError(t, runner.Run([]string{"-verify"}))
		is.True(t, strings.Contains(stdout.String(), "SQLite 3.54.1 is no longer on the download page"))
		is.True(t, strings.Contains(stdout.String(), "Verified the SQLite 3.54.1 WebAssembly build against"))
	})

	t.Run("should fail on invalid flags, missing dir, wrong hash, wrong size, missing file, and bad URL", func(t *testing.T) {
		root := t.TempDir()
		dir := filepath.Join(root, "browser")
		manifestPath := filepath.Join(dir, "source.json")
		is.NotError(t, os.MkdirAll(dir, 0o755))

		archive := zipOf(t, "sqlite-wasm-3540100/jswasm/", brFiles)
		page := productPage("3.54.1", "2026/sqlite-wasm-3540100.zip", archive)

		var serveArchive []byte
		var servePage []byte
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/download.html":
				_, _ = w.Write(servePage)
			case "/2026/sqlite-wasm-3540100.zip":
				_, _ = w.Write(serveArchive)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)

		var stdout, stderr bytes.Buffer
		runner := Runner{
			Target:       browserTarget(dir, manifestPath),
			BaseURL:      srv.URL + "/",
			DownloadPage: srv.URL + "/download.html",
			Client:       srv.Client(),
			Stdout:       &stdout,
			Stderr:       &stderr,
		}

		servePage = page
		serveArchive = archive

		missingRunner := runner
		missingRunner.Target.Dir = filepath.Join(root, "nope")
		is.True(t, strings.Contains(errorString(t, missingRunner.Run([]string{"-verify"})), "run from the repository root"))

		is.Error(t, flag.ErrHelp, runner.Run([]string{"-h"}))
		is.True(t, runner.Run([]string{"-verify", "-version", "3.54.1"}) != nil)
		is.True(t, runner.Run([]string{}) != nil)
		is.True(t, runner.Run([]string{"-version", "3.54.1", "-url", srv.URL + "/2026/sqlite-wasm-3540100.zip"}) != nil)
		is.True(t, strings.Contains(errorString(t, runner.Run([]string{"-version", "3.54.1", "-url", "https://evil.example/sqlite-wasm-3540100.zip", "-sha3", sha3Hex(archive)})), "is not the WebAssembly build of SQLite 3.54.1"))
		is.True(t, strings.Contains(errorString(t, runner.Run([]string{"-version", "3.54.1", "-url", srv.URL + "/2026/sqlite-wasm-3540100.zip", "-sha3", strings.Repeat("0", 64)})), "archive SHA3-256 is"))

		// Wrong size on download page vs served archive.
		serveArchive = append(bytes.Clone(archive), 'x')
		is.True(t, strings.Contains(errorString(t, runner.Run([]string{"-version", "3.54.1"})), "archive size is"))

		// Archive missing an expected file.
		missingFileArchive := zipOf(t, "sqlite-wasm-3540100/jswasm/", map[string][]byte{"sqlite3.js": []byte("js")})
		servePage = productPage("3.54.1", "2026/sqlite-wasm-3540100.zip", missingFileArchive)
		serveArchive = missingFileArchive
		is.True(t, strings.Contains(errorString(t, runner.Run([]string{"-version", "3.54.1"})), "not in archive"))

		// Version not on download page without -url/-sha3.
		is.True(t, strings.Contains(errorString(t, runner.Run([]string{"-version", "3.53.0"})), "give -url and -sha3"))

		// Restore valid state for verify failure checks.
		servePage = page
		serveArchive = archive
		is.NotError(t, runner.Run([]string{"-version", "3.54.1"}))

		// Invalid JSON in manifest.
		raw, err := os.ReadFile(manifestPath)
		is.NotError(t, err)
		is.NotError(t, os.WriteFile(manifestPath, []byte("{"), 0o644))
		is.True(t, runner.Run([]string{"-verify"}) != nil)
		is.NotError(t, os.WriteFile(manifestPath, raw, 0o644))

		// Download page mismatch.
		servePage = []byte("PRODUCT,3.54.1,2026/sqlite-wasm-3540100.zip,1," + strings.Repeat("a", 64) + "\n")
		is.True(t, strings.Contains(errorString(t, runner.Run([]string{"-verify"})), "recorded source differs from the download page"))
		servePage = page

		// HTTP 404 on download page during verify.
		brokenPageRunner := runner
		brokenPageRunner.DownloadPage = srv.URL + "/missing.html"
		is.True(t, strings.Contains(errorString(t, brokenPageRunner.Run([]string{"-verify"})), "404 Not Found"))

		// HTTP 404 on archive during verify when version is no longer on download page.
		var m manifest
		is.NotError(t, json.Unmarshal(raw, &m))
		wrongURL := m
		wrongURL.URL = srv.URL + "/missing/sqlite-wasm-3540100.zip"
		b, err := json.Marshal(wrongURL)
		is.NotError(t, err)
		is.NotError(t, os.WriteFile(manifestPath, b, 0o644))
		servePage = []byte{}
		is.True(t, strings.Contains(errorString(t, runner.Run([]string{"-verify"})), "404 Not Found"))

		// Bad URL in manifest.
		badURL := m
		badURL.URL = "https://evil.example/sqlite-wasm-3540100.zip"
		b, err = json.Marshal(badURL)
		is.NotError(t, err)
		is.NotError(t, os.WriteFile(manifestPath, b, 0o644))
		is.True(t, strings.Contains(errorString(t, runner.Run([]string{"-verify"})), "is not the WebAssembly build"))

		// Corrupt SHA-256 of archive in manifest.
		servePage = page
		badHash := m
		badHash.SHA256 = strings.Repeat("0", 64)
		b, err = json.Marshal(badHash)
		is.NotError(t, err)
		is.NotError(t, os.WriteFile(manifestPath, b, 0o644))
		is.True(t, strings.Contains(errorString(t, runner.Run([]string{"-verify"})), "archive SHA-256 is"))

		// Restore manifest and check modified and missing vendored files on disk during verify.
		is.NotError(t, os.WriteFile(manifestPath, raw, 0o644))
		is.NotError(t, os.WriteFile(filepath.Join(dir, "sqlite3.js"), []byte("modified"), 0o644))
		is.Equal(t, "sqlite3.js differs from the archive", errorString(t, runner.Run([]string{"-verify"})))
		is.NotError(t, os.WriteFile(filepath.Join(dir, "sqlite3.js"), brFiles["sqlite3.js"], 0o644))
		is.NotError(t, os.Remove(filepath.Join(dir, "sqlite3.wasm")))
		is.True(t, errors.Is(runner.Run([]string{"-verify"}), os.ErrNotExist))
	})
}

// errorString of an error, failing the test if there is none.
func errorString(t *testing.T, err error) string {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
	return err.Error()
}

func productPage(version, relPath string, archive []byte) []byte {
	return []byte("PRODUCT," + version + "," + relPath + "," +
		fmt.Sprint(len(archive)) + "," + sha3Hex(archive) + "\n")
}

func newArchiveServer(t *testing.T, page []byte, files map[string][]byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/download.html" {
			_, _ = w.Write(page)
			return
		}
		if b, ok := files[r.URL.Path]; ok {
			_, _ = w.Write(b)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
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
