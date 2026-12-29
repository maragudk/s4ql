package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"
)

// fileKinds are the kinds of the calls of C to the file system that a run counts, in their order in
// native_linux.go.
var fileKinds = [...]string{"fsync", "write", "read", "lseek", "lock", "stat", "open or close"}

// fileCount of one kind of call, with the time that the calls took.
type fileCount struct {
	Calls int64
	Time  ns
}

type fileCounts [len(fileKinds)]fileCount

// add what came between before and after.
func (c *fileCounts) add(before, after fileCounts) {
	for i := range c {
		c[i].Calls += after[i].Calls - before[i].Calls
		c[i].Time += after[i].Time - before[i].Time
	}
}

// syncTime gives the median time of a write of 4 KiB with an fsync, as at a commit of SQLite, in dir.
func syncTime(dir string) (time.Duration, error) {
	f, err := os.Create(filepath.Join(dir, "sync"))
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close(); _ = os.Remove(f.Name()) }()
	page := make([]byte, 4096)
	times := make([]time.Duration, 200)
	for i := range times {
		start := time.Now()
		if _, err := f.WriteAt(page, int64(i%50)*4096); err != nil {
			return 0, err
		}
		// Not f.Sync, which on macOS asks for a full sync, as SQLite does not.
		if err := syscall.Fsync(int(f.Fd())); err != nil {
			return 0, fmt.Errorf("fsync: %w", err)
		}
		times[i] = time.Since(start)
	}
	slices.Sort(times)
	return times[len(times)/2], nil
}
