// Package coretest has what tests need of the storage core in [maragu.dev/s4ql/internal/core]
// beyond its API, and is for tests only.
package coretest

import (
	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/internal/testonly"
)

// SyncOff is o with SQLite's syncs of the cache to disk off, as [core.SyncOff] makes it. A test that
// neither fails a sync nor crashes the operating system cannot tell syncs from none, and syncs cost
// time at every commit.
func SyncOff(o core.Options) core.Options {
	return core.SyncOff(o, testonly.Key{})
}

// PlantHandover sets a named handover fault and reports whether it recognized the name.
func PlantHandover(o *core.Options, name string) bool {
	return core.PlantHandover(o, name, testonly.Key{})
}

// PlantReadSpool sets a named read spool fault and reports whether it recognized the name.
func PlantReadSpool(o *core.Options, name string) bool {
	return core.PlantReadSpool(o, name, testonly.Key{})
}
