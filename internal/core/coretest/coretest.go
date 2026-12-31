// Package coretest has what tests need of the storage core in [maragu.dev/s4ql/internal/core]
// beyond its API, and is for tests only.
package coretest

import (
	"context"
	"io"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/internal/testonly"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
)

// SyncOff is o with SQLite's syncs of the cache to disk off, as [core.SyncOff] makes it. A test that
// neither fails a sync nor crashes the operating system cannot tell syncs from none, and syncs cost
// time at every commit.
func SyncOff(o core.Options) core.Options {
	return core.SyncOff(o, testonly.Key{})
}

// SpoolMemoryOf a draw is o with a size up to which an instance holds what a transaction spools in memory,
// and beyond which it moves to a file. The same draw bounds touched rows and sets of primary keys separately,
// beyond which each moves to temporary tables. The size is that of an instance in use, or 0, 200 or 800 bytes.
// No answer and no commit may depend on it.
func SpoolMemoryOf(o core.Options, draw uint64) core.Options {
	if n := []int{-1, 0, 200, 800}[draw%4]; n >= 0 {
		return core.WithSpoolMemory(o, n, testonly.Key{})
	}
	return o
}

// SnapshotPart is o with n as the size in bytes at which a part of a snapshot ends.
func SnapshotPart(o core.Options, n int) core.Options {
	return core.WithSnapshotPart(o, n, testonly.Key{})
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

// ReadSets is o with n in place of the most sets of columns of a table that the reads of a transaction ask for as they are.
func ReadSets(o core.Options, n int) core.Options {
	return core.WithReadSets(o, n, testonly.Key{})
}

// PlantSnapshot sets a named fault of a snapshot and reports whether it recognized the name. move gives, for
// a fault of a position, the commit that is recorded for the right one.
func PlantSnapshot(o *core.Options, name string, move func(format.Name) format.Name) bool {
	return core.PlantSnapshot(o, name, move, testonly.Key{})
}

// WriteSnapshot of the state that the read transaction sees, in parts of partSize bytes, and give the name of
// its head, which put gets last.
func WriteSnapshot(ctx context.Context, r *core.ReadTx, partSize int, put func(name format.Name, size int64, body io.Reader) error) (format.Name, error) {
	return core.WriteSnapshot(ctx, r, partSize, put, testonly.Key{})
}

// LoadSnapshot with the given name into the empty cache at path, which no instance uses.
func LoadSnapshot(ctx context.Context, path string, options core.Options, name format.Name, get func(ctx context.Context, name format.Name) (io.ReadCloser, error)) error {
	return core.LoadSnapshot(ctx, path, options, name, get, testonly.Key{})
}
