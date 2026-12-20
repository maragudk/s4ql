//go:build unix && cgo

package sqlite

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// RemoveTempFiles left by a crash between creating and unlinking a
// temporary file. Only empty files can survive that window. Other opens
// of the same database may be spilling even during startup.
func (c *Conn) RemoveTempFiles() error {
	if c.temp == nil {
		return nil
	}
	path := c.tempPrefix()
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	prefix := filepath.Base(path)
	for {
		names, err := dir.Readdirnames(128)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, name := range names {
			suffix, ok := strings.CutPrefix(name, prefix)
			if !ok || len(suffix) != 32 || strings.Trim(suffix, "0123456789abcdef") != "" {
				continue
			}
			if err := removeTempFile(filepath.Join(dir.Name(), name), os.Remove); err != nil {
				return err
			}
		}
	}
}

// A spill or another sweep may unlink the file before either system call.
func removeTempFile(path string, remove func(string) error) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode().IsRegular() && info.Size() == 0 {
		if err := remove(path); !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
