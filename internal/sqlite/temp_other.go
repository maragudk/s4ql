//go:build !unix

package sqlite

// RemoveTempFiles has nothing to do. Windows deletes the file when the
// last handle closes, even at process exit. The browser's in-memory VFS
// gives unnamed files no directory entry.
func (c *Conn) RemoveTempFiles() error { return nil }
