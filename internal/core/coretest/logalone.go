package coretest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/store"
)

// LogAlone is s with a manifest of the database under prefix that names no snapshot, so that an instance with
// an empty cache applies the log from its first commit. What the instance writes to the manifest keeps the
// name that s has.
func LogAlone(s store.Store, prefix string) store.Store {
	return &logAlone{Store: s, manifest: core.ManifestKey(prefix)}
}

type logAlone struct {
	store.Store
	manifest string

	mu sync.Mutex
	// hidden is the name of the snapshot in the manifest that was read last.
	hidden format.Name
}

func (s *logAlone) Get(ctx context.Context, key string) (io.ReadCloser, store.Version, error) {
	body, version, err := s.Store.Get(ctx, key)
	if err != nil || key != s.manifest {
		return body, version, err
	}
	data, err := io.ReadAll(body)
	if err = errors.Join(err, body.Close()); err != nil {
		return nil, "", err
	}
	data, hidden, err := rename(data, format.Name{})
	if err != nil {
		return nil, "", err
	}
	s.mu.Lock()
	s.hidden = hidden
	s.mu.Unlock()
	return io.NopCloser(bytes.NewReader(data)), version, nil
}

func (s *logAlone) Swap(ctx context.Context, key string, from store.Version, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	if key != s.manifest {
		return s.Store.Swap(ctx, key, from, content, checksum)
	}
	data, err := io.ReadAll(content)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	hidden := s.hidden
	s.mu.Unlock()
	if data, _, err = rename(data, hidden); err != nil {
		return "", err
	}
	// The checksum is that of the content without the name.
	return s.Store.Swap(ctx, key, from, bytes.NewReader(data), nil)
}

// rename the snapshot in a manifest, and give the name that it had.
func rename(manifest []byte, name format.Name) (_ []byte, before format.Name, err error) {
	man, err := format.ParseManifest(manifest)
	if err != nil {
		return nil, format.Name{}, err
	}
	before, man.Snapshot = man.Snapshot, name
	manifest, err = man.Marshal()
	return manifest, before, err
}
