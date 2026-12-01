//go:build !cgo

package core_test

// pageCachePragma reports whether the build of SQLite has the PRAGMA default_cache_size, which
// [shrinkPageCache] sets. The official build of SQLite in a browser, which the build without cgo
// uses, does not.
const pageCachePragma = false
