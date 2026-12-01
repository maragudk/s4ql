// Command update vendors the official SQLite amalgamation into internal/sqlite/c, and verifies it.
//
// Usage, from the repository root:
//
//	go run ./internal/sqlite/update -version 3.54.1
//	go run ./internal/sqlite/update -verify
//
// With -version, the download URL and SHA3-256 checksum are read from the PRODUCT lines of
// https://sqlite.org/download.html, unless -url and -sha3 are given (needed for versions that are
// no longer on that page). The archive is downloaded, its size and SHA3-256 checksum are checked,
// the four files of the amalgamation are written to internal/sqlite/c, internal/sqlite/c/source.json
// records the URL, size, and checksums, and internal/sqlite/source.h records the checksum of each
// file, so that the go command rebuilds the binding when the files change.
//
// With -verify, the recorded URL must be the amalgamation of the recorded version on sqlite.org.
// The archive is downloaded again and checked against the recorded size and checksums, and against
// the download page if the version is still listed there. Every vendored file is compared byte for
// byte with the archive, and source.h with the recorded checksums.
package main

import "maragu.dev/s4ql/internal/sqlite/internal/vendortool"

var target = vendortool.Target{
	Dir:                "internal/sqlite/c",
	ManifestPath:       "internal/sqlite/c/source.json",
	HeaderPath:         "internal/sqlite/source.h",
	GeneratedBy:        "internal/sqlite/update",
	Files:              []string{"sqlite3.c", "sqlite3.h", "sqlite3ext.h", "shell.c"},
	ArchivePrefix:      "sqlite-amalgamation",
	ArchiveDescription: "the amalgamation",
	URLFlagUsage:       "download URL of the amalgamation zip, if not on the download page",
}

func main() {
	vendortool.Main(target)
}
