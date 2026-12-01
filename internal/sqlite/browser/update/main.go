// Command update vendors the official SQLite WebAssembly build into internal/sqlite/browser, and
// verifies it.
//
// Usage, from the repository root:
//
//	go run ./internal/sqlite/browser/update -version 3.54.1
//	go run ./internal/sqlite/browser/update -verify
//
// With -version, the download URL, size, and SHA3-256 checksum of sqlite-wasm-X.zip are read from
// the PRODUCT lines of https://sqlite.org/download.html, unless -url and -sha3 are given (needed for
// versions that are no longer on that page). The archive is downloaded and checked, its
// jswasm/sqlite3.js and jswasm/sqlite3.wasm are written to internal/sqlite/browser unchanged, and
// internal/sqlite/browser/source.json records the URL, size, and checksums.
//
// With -verify, the archive is downloaded again and checked against source.json, and against the
// download page if the version is still listed there, and the vendored files are compared byte for
// byte with the archive.
package main

import "maragu.dev/s4ql/internal/sqlite/internal/vendortool"

var target = vendortool.Target{
	Dir:                "internal/sqlite/browser",
	ManifestPath:       "internal/sqlite/browser/source.json",
	Files:              []string{"sqlite3.js", "sqlite3.wasm"},
	ArchivePrefix:      "sqlite-wasm",
	InnerDir:           "jswasm/",
	ArchiveDescription: "the WebAssembly build",
	URLFlagUsage:       "download URL of the sqlite-wasm zip, if not on the download page",
	BuildSuffix:        "WebAssembly build",
}

func main() {
	vendortool.Main(target)
}
