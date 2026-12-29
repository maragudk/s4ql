//go:build cgo && (amd64 || arm64)

package main

// Two things that only C can do. s4ql_profile_traceback lets Go's CPU profiler see the frames of C, which
// it otherwise shows as one lump for each call from Go. The functions with the names of libc stand
// before libc's for the C code in this program, and count and time the calls of both copies of SQLite to
// the file system, while s4ql_profile_files is set.

/*
#cgo CFLAGS: -O2 -fno-omit-frame-pointer
// Without tail calls, so that a call of the system has the functions below on its stack.
#pragma GCC optimize("no-optimize-sibling-calls")
#define _GNU_SOURCE
#include <fcntl.h>
#include <stdarg.h>
#include <stdint.h>
#include <sys/stat.h>
#include <sys/syscall.h>
#include <sys/types.h>
#include <sys/uio.h>
#include <time.h>
#include <ucontext.h>
#include <unistd.h>

// The text of Go, which the walk stops at.
static uintptr_t s4ql_profile_go_start, s4ql_profile_go_end;

static void s4ql_profile_go_text(uintptr_t start, uintptr_t end) {
	s4ql_profile_go_start = start;
	s4ql_profile_go_end = end;
}

static int s4ql_profile_is_go(uintptr_t pc) {
	return pc >= s4ql_profile_go_start && pc < s4ql_profile_go_end;
}

struct s4ql_profile_arg {
	uintptr_t context, signal;
	uintptr_t *buf;
	uintptr_t max;
};

static uintptr_t s4ql_profile_unsigned(uintptr_t pc) {
#if defined(__aarch64__)
	return pc & ((1UL << 48) - 1);
#else
	return pc;
#endif
}

// s4ql_profile_traceback walks the frame pointers from where a signal came, up to the first frame of Go.
// It runs in the handler of the signal, so it calls nothing but the system. It reads the stack through
// the system too: a function of libc without a frame pointer can leave anything in the register, and a
// bad address then is an error and no fault. libc is built without frame pointers, so a leaf of libc
// lacks its caller in the walk, and the link register of arm64 gives it, or the top of the stack of amd64.
// A return address of arm64 can be
// signed, in the bits above those of an address.
static void s4ql_profile_traceback(void *p) {
	struct s4ql_profile_arg *arg = p;
	uintptr_t n = 0;
	if (arg->max == 0) {
		return;
	}
	arg->buf[0] = 0;
	if (arg->signal == 0) {
		return;
	}
	ucontext_t *uc = (ucontext_t *)arg->signal;
#if defined(__aarch64__)
	uintptr_t pc = uc->uc_mcontext.pc, fp = uc->uc_mcontext.regs[29], lr = s4ql_profile_unsigned(uc->uc_mcontext.regs[30]);
#else
	uintptr_t pc = uc->uc_mcontext.gregs[REG_RIP], fp = uc->uc_mcontext.gregs[REG_RBP], lr = 0;
	struct iovec top = {&lr, sizeof(lr)}, stack = {(void *)uc->uc_mcontext.gregs[REG_RSP], sizeof(lr)};
	if (syscall(SYS_process_vm_readv, syscall(SYS_getpid), &top, 1, &stack, 1, 0) != sizeof(lr)) {
		lr = 0;
	}
#endif
	if (s4ql_profile_is_go(pc)) {
		return;
	}
	arg->buf[n++] = pc;
	pid_t self = syscall(SYS_getpid);
	while (n + 1 < arg->max) {
		uintptr_t frame[2];
		struct iovec to = {frame, sizeof(frame)}, from = {(void *)fp, sizeof(frame)};
		if (fp == 0 || fp % 8 != 0 || syscall(SYS_process_vm_readv, self, &to, 1, &from, 1, 0) != sizeof(frame)) {
			break;
		}
		frame[1] = s4ql_profile_unsigned(frame[1]);
		extern char __executable_start, etext;
		if (n == 1 && lr != 0 && lr != frame[1] && !s4ql_profile_is_go(lr) &&
			!(pc >= (uintptr_t)&__executable_start && pc < (uintptr_t)&etext) &&
			lr >= (uintptr_t)&__executable_start && lr < (uintptr_t)&etext) {
			arg->buf[n++] = lr - 1;
		}
		if (frame[1] == 0 || s4ql_profile_is_go(frame[1])) {
			break;
		}
		arg->buf[n++] = frame[1] - 1;
		if (frame[0] <= fp) {
			break;
		}
		fp = frame[0];
	}
	arg->buf[n] = 0;
}

static void *s4ql_profile_traceback_function(void) { return (void *)s4ql_profile_traceback; }

// The calls of one kind, and their time.
struct s4ql_profile_calls { int64_t calls, ns; };
struct s4ql_profile_calls s4ql_profile_file_calls[7];
int32_t s4ql_profile_files;

__attribute__((noinline, noclone)) static long s4ql_profile_call(int kind, long number, long a, long b, long c, long d) {
	if (!__atomic_load_n(&s4ql_profile_files, __ATOMIC_RELAXED)) {
		return syscall(number, a, b, c, d);
	}
	struct timespec x, y;
	clock_gettime(CLOCK_MONOTONIC, &x);
	long r = syscall(number, a, b, c, d);
	clock_gettime(CLOCK_MONOTONIC, &y);
	__atomic_add_fetch(&s4ql_profile_file_calls[kind].calls, 1, __ATOMIC_RELAXED);
	__atomic_add_fetch(&s4ql_profile_file_calls[kind].ns, (y.tv_sec - x.tv_sec) * 1000000000LL + (y.tv_nsec - x.tv_nsec), __ATOMIC_RELAXED);
	return r;
}

int fsync(int fd) { return s4ql_profile_call(0, SYS_fsync, fd, 0, 0, 0); }
int fdatasync(int fd) { return s4ql_profile_call(0, SYS_fdatasync, fd, 0, 0, 0); }
ssize_t write(int fd, const void *p, size_t n) { return s4ql_profile_call(1, SYS_write, fd, (long)p, n, 0); }
ssize_t pwrite64(int fd, const void *p, size_t n, off64_t at) { return s4ql_profile_call(1, SYS_pwrite64, fd, (long)p, n, at); }
ssize_t read(int fd, void *p, size_t n) { return s4ql_profile_call(2, SYS_read, fd, (long)p, n, 0); }
ssize_t pread64(int fd, void *p, size_t n, off64_t at) { return s4ql_profile_call(2, SYS_pread64, fd, (long)p, n, at); }
off64_t lseek64(int fd, off64_t at, int whence) { return s4ql_profile_call(3, SYS_lseek, fd, at, whence, 0); }
int fcntl64(int fd, int cmd, ...) {
	va_list args;
	va_start(args, cmd);
	long arg = va_arg(args, long);
	va_end(args);
	return s4ql_profile_call(4, SYS_fcntl, fd, cmd, arg, 0);
}
int ftruncate64(int fd, off64_t n) { return s4ql_profile_call(6, SYS_ftruncate, fd, n, 0, 0); }
int open64(const char *path, int flags, ...) {
	va_list args;
	va_start(args, flags);
	int mode = va_arg(args, int);
	va_end(args);
	return s4ql_profile_call(6, SYS_openat, AT_FDCWD, (long)path, flags, mode);
}
int close(int fd) { return s4ql_profile_call(6, SYS_close, fd, 0, 0, 0); }
int unlink(const char *path) { return s4ql_profile_call(6, SYS_unlinkat, AT_FDCWD, (long)path, 0, 0); }
int fstat64(int fd, struct stat64 *st) { return s4ql_profile_call(5, SYS_newfstatat, fd, (long)"", (long)st, AT_EMPTY_PATH); }
int stat64(const char *path, struct stat64 *st) { return s4ql_profile_call(5, SYS_newfstatat, AT_FDCWD, (long)path, (long)st, 0); }
int lstat64(const char *path, struct stat64 *st) { return s4ql_profile_call(5, SYS_newfstatat, AT_FDCWD, (long)path, (long)st, AT_SYMLINK_NOFOLLOW); }
*/
import "C"

import (
	"debug/elf"
	"fmt"
	"runtime"
	"sync/atomic"
)

// framesOfC makes Go's CPU profiler record the frames of C from now on.
func framesOfC() error {
	f, err := elf.Open("/proc/self/exe")
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	symbols, err := f.Symbols()
	if err != nil {
		return err
	}
	var start, end uint64
	for _, s := range symbols {
		switch s.Name {
		case "runtime.text":
			start = s.Value
		case "runtime.etext":
			end = s.Value
		}
	}
	if start == 0 || end == 0 || f.Type != elf.ET_EXEC {
		return fmt.Errorf("the text of Go cannot be found in this program, a %v", f.Type)
	}
	C.s4ql_profile_go_text(C.uintptr_t(start), C.uintptr_t(end))
	runtime.SetCgoTraceback(0, C.s4ql_profile_traceback_function(), nil, nil)
	return nil
}

// countFiles switches the counting of the calls of C to the file system.
func countFiles(on bool) {
	n := int32(0)
	if on {
		n = 1
	}
	atomic.StoreInt32((*int32)(&C.s4ql_profile_files), n)
}

// fileCalls of C since the start, by their kind. It does not cross into C.
func fileCalls() fileCounts {
	var c fileCounts
	for i := range c {
		one := &C.s4ql_profile_file_calls[i]
		c[i] = fileCount{Calls: atomic.LoadInt64((*int64)(&one.calls)), Time: ns(atomic.LoadInt64((*int64)(&one.ns)))}
	}
	return c
}
