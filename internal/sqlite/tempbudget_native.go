//go:build cgo

package sqlite

/*
#include <stdint.h>
*/
import "C"

import (
	"runtime/cgo"
	"sync"
)

// TempBudget shares one limit across connections and sorter threads.
// The budget counts explicit reservations and the sizes of live files.
type TempBudget struct {
	mu                     sync.Mutex
	remaining, files, peak int64
}

// NewTempBudget permits up to limit bytes.
func NewTempBudget(limit int64) *TempBudget { return &TempBudget{remaining: limit} }

// Reserve n logical bytes. A negative n releases space.
func (b *TempBudget) Reserve(n int64) bool { return b.change(n, 0) }

// Remaining number of bytes that can be reserved.
func (b *TempBudget) Remaining() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.remaining
}

// Peak number of bytes held in disposable files at once.
func (b *TempBudget) Peak() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.peak
}

// Reserve growth before calling the lower VFS, but count only
// successful writes in the peak. Shrinks release both counts at once.
func (b *TempBudget) change(reserved, written int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if reserved > b.remaining {
		return false
	}
	b.remaining -= reserved
	b.files += written
	b.peak = max(b.peak, b.files)
	return true
}

// Each temporary file owns a handle until close, even if the statement
// that opened it yields to another statement on the same connection.
//
//export s4qlTempOpen
func s4qlTempOpen(h C.uintptr_t) C.uintptr_t {
	p := cgo.Handle(h).Value().(*progress)
	if p.conn.budget == nil {
		return 0
	}
	return C.uintptr_t(cgo.NewHandle(p.conn.budget))
}

//export s4qlTempChange
func s4qlTempChange(h C.uintptr_t, reserved, written C.int64_t) C.int {
	if cgo.Handle(h).Value().(*TempBudget).change(int64(reserved), int64(written)) {
		return 1
	}
	return 0
}

//export s4qlTempClose
func s4qlTempClose(h C.uintptr_t, size C.int64_t) {
	handle := cgo.Handle(h)
	handle.Value().(*TempBudget).change(-int64(size), -int64(size))
	handle.Delete()
}
