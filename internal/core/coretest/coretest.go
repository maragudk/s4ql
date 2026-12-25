// Package coretest has what tests need of the storage core in [maragu.dev/s4ql/internal/core]
// beyond its API, and is for tests only.
package coretest

import (
	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/internal/testonly"
	"maragu.dev/s4ql/internal/s4qlpb"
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

// PlantColumn sets a named fault of adding a column or of a rename and reports whether it recognized the name.
func PlantColumn(o *core.Options, name string) bool {
	return core.PlantColumn(o, name, testonly.Key{})
}

// PlantReadSpool sets a named read spool fault and reports whether it recognized the name.
func PlantReadSpool(o *core.Options, name string) bool {
	return core.PlantReadSpool(o, name, testonly.Key{})
}

// PlantRecompute makes replay change the rows of each change with recompute before it applies them.
func PlantRecompute(o *core.Options, recompute func(annotations []string, rows *s4qlpb.UpsertRows)) {
	core.PlantRecompute(o, recompute, testonly.Key{})
}
