//go:build unix && cgo

package sqlite

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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
			if err := removeTempFile(dir, name); err != nil {
				return err
			}
		}
	}
}

// Serialize the check and unlink with the VFS's create and unlink, also
// across processes. While a spill is opening, leave the file alone. Any
// leftover still there on the next startup will be checked again.
func removeTempFile(dir *os.File, name string) error {
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil
		}
		return err
	}
	defer func() { _ = syscall.Flock(int(dir.Fd()), syscall.LOCK_UN) }()
	path := filepath.Join(dir.Name(), name)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode().IsRegular() && info.Size() == 0 {
		return os.Remove(path)
	}
	return nil
}
