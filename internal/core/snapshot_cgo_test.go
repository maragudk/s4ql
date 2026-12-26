//go:build cgo

package core_test

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/coretest"
	"maragu.dev/s4ql/internal/format"
)

// TestLoadSnapshot_samples reads the files of another directory, which a browser does not have.
func TestLoadSnapshot_samples(t *testing.T) {
	t.Run("should load the sample objects of the format", func(t *testing.T) {
		objects := coretest.SnapshotObjects{}
		var name format.Name
		for _, file := range []string{"part-1", "part-2", "head"} {
			b, err := os.ReadFile("../format/testdata/snapshot-v0-" + file + ".bin")
			is.NotError(t, err)
			name = sha256.Sum256(b)
			objects[name] = b
		}
		_, want, err := decodedState(objects, name)
		is.NotError(t, err)
		w := newWorld(t)
		is.NotError(t, w.loadInto(t, "a", core.Options{}, name, objects.Get))
		_, state, err := cacheDump(filepath.Join(w.dir, "a.db"))
		is.NotError(t, err)
		is.Equal(t, want.text(), show(state))
	})
}
