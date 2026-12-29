package main

import (
	"slices"
	"strings"

	"github.com/google/pprof/profile"
)

// frame of a stack.
type frame struct {
	function string
	// c says that the function is one of C.
	c bool
}

// framesOf the sample, from the one that ran to the root.
func framesOf(s *profile.Sample) []frame {
	var frames []frame
	for _, l := range s.Location {
		for _, line := range l.Line {
			if line.Function != nil {
				frames = append(frames, frame{function: line.Function.Name, c: line.Function.Filename == fileOfC})
			}
		}
	}
	return frames
}

// The groups that a sample can be of. Each is of one, by the frame that ran and what called it.
const (
	groupEngine    = "engine"
	groupStmt      = "stmt"
	groupCore      = "core"
	groupBinding   = "binding"
	groupOtherS4QL = "other s4ql"
	groupDriver    = "sql+driver"
	groupCollector = "collector"
	groupAllocate  = "allocate"
	groupSchedule  = "schedule"
	groupCrossing  = "crossing"
	groupRuntime   = "runtime"
	groupC         = "SQLite's C"
	groupFiles     = "k:files"
	groupKernel    = "k:other"
	groupHarness   = "harness"
	groupStore     = "store"
	groupOther     = "other"
)

// fileCall is the function of native_linux.go through which every call of C to the file system goes.
const fileCall = "s4ql_profile_call"

// groups in the order of a table, with what each holds.
var groups = []struct{ name, holds string }{
	{groupEngine, "s4ql's internal/engine and internal/expr"},
	{groupStmt, "s4ql's internal/sql: the parser and the pass after it"},
	{groupCore, "s4ql's internal/core and internal/format, with protobuf"},
	{groupBinding, "s4ql's internal/sqlite in Go"},
	{groupOtherS4QL, "the other packages of s4ql"},
	{groupDriver, "database/sql, and the driver: s4ql's own package, or mattn's in Go"},
	{groupCollector, "Go's garbage collector: assists, sweeping, write barriers, and outside the operations its marking"},
	{groupAllocate, "Go's allocator"},
	{groupSchedule, "Go's scheduler, with channels, locks, and timers"},
	{groupCrossing, "the way of a call from Go into C and back"},
	{groupRuntime, "the rest of Go's runtime: copying, comparing, maps, stacks"},
	{groupC, "SQLite, and libc under it"},
	{groupFiles, "the kernel, in a call of SQLite to the file system"},
	{groupKernel, "the kernel, in any other call, most to wake or to wait for a thread, and some for memory"},
	{groupHarness, "the suite itself, such as the rows that it keeps"},
	{groupStore, "the client of the store, which the suite's times leave out too"},
	{groupOther, "none of the others"},
}

// packageOf the function of Go, by its full name, such as maragu.dev/s4ql/internal/engine.
func packageOf(function string) string {
	// A type argument can hold a path too.
	name, _, _ := strings.Cut(function, "[")
	slash := strings.LastIndexByte(name, '/') + 1
	dot := strings.IndexByte(name[slash:], '.')
	if dot < 0 {
		return name
	}
	return name[:slash+dot]
}

func within(pkg string, roots ...string) bool {
	for _, root := range roots {
		if pkg == root || strings.HasPrefix(pkg, root+"/") {
			return true
		}
	}
	return false
}

const module = "maragu.dev/s4ql"

func isStore(f frame) bool {
	pkg := packageOf(f.function)
	return !f.c && (within(pkg, module+"/internal/store", "github.com/aws", "net/http") || strings.HasPrefix(f.function, "net/http."))
}

// isRuntime says whether the function of Go is one of the runtime. One without a package is: those are
// local to its assembly, such as cmpbody, which compares texts, and gcWriteBarrier.
func isRuntime(function string) bool {
	pkg := packageOf(function)
	return !strings.Contains(function, ".") || within(pkg, "runtime", "internal/runtime", "internal/abi", "internal/bytealg", "internal/cpu") && !within(pkg, "runtime/pprof", "runtime/trace")
}

// owner is the group of the first frame that belongs to code with an owner, so that the standard
// library and protobuf count for who called them.
func owner(frames []frame) string {
	for _, f := range frames {
		if f.c {
			continue
		}
		pkg := packageOf(f.function)
		switch {
		case within(pkg, module+"/bench"), pkg == "main":
			return groupHarness
		case within(pkg, module+"/internal/engine", module+"/internal/expr", module+"/internal/jsondoc"):
			return groupEngine
		case within(pkg, module+"/internal/sql"):
			return groupStmt
		case within(pkg, module+"/internal/core", module+"/internal/format"):
			return groupCore
		case within(pkg, module+"/internal/sqlite"):
			return groupBinding
		case within(pkg, module+"/internal/s4qlpb"):
			// The messages, which the core and the engine use as the standard library.
		case within(pkg, module+"/internal"):
			return groupOtherS4QL
		case pkg == module, within(pkg, "database/sql", "github.com/mattn/go-sqlite3"):
			return groupDriver
		}
	}
	return groupOther
}

// The functions of the runtime that say what a sample was for, wherever in its stack they are.
var (
	collecting = []string{"runtime.gcBgMarkWorker", "runtime.gcAssistAlloc", "runtime.gcDrain", "runtime.gcStart", "runtime.gcMarkDone", "runtime.gcMarkTermination", "runtime.bgsweep", "runtime.bgscavenge", "runtime.deductSweepCredit", "runtime.wbBufFlush", "runtime.(*mspan).sweep", "runtime.(*sweepLocked).sweep", "runtime.gcWriteBarrier", "gcWriteBarrier", "runtime.GC"}
	allocating = []string{"runtime.mallocgc", "runtime.newobject", "runtime.growslice", "runtime.makeslice", "runtime.(*mcache).refill"}
	crossing   = []string{"runtime.cgocall", "runtime.cgocallbackg", "runtime.asmcgocall", "runtime.entersyscall", "runtime.exitsyscall", "runtime.cgoCheckPointer", "runtime.cgoCheckArg", "runtime.reentersyscall", "runtime.cgoCheckResult"}
	scheduling = []string{
		"runtime.schedule", "runtime.findRunnable", "runtime.park_m", "runtime.gopark", "runtime.goready", "runtime.ready", "runtime.mcall", "runtime.newproc", "runtime.goexit0", "runtime.goexit1", "runtime.gdestroy",
		"runtime.chansend", "runtime.chanrecv", "runtime.selectgo", "runtime.selectnbsend", "runtime.selectnbrecv", "runtime.closechan", "runtime.wakep", "runtime.startm", "runtime.mstart", "runtime.sysmon", "runtime.lock2", "runtime.unlock2",
		"runtime.semacquire", "runtime.semrelease", "runtime.gosched_m", "runtime.goschedImpl", "runtime.stopm", "runtime.retake", "runtime.usleep", "runtime.sellock", "runtime.selunlock", "runtime.futex",
	}
)

func isAny(f frame, names []string) bool {
	return slices.ContainsFunc(names, func(name string) bool {
		// gcAssistAlloc also has gcAssistAlloc1 and closures.
		return strings.HasPrefix(f.function, name)
	})
}

// onRuntime gives the frames of the runtime at the top of the stack, above the first other one.
func onRuntime(frames []frame) []frame {
	i := slices.IndexFunc(frames, func(f frame) bool { return f.function != kernelFrame && (f.c || !isRuntime(f.function)) })
	if i < 0 {
		return frames
	}
	return frames[:i]
}

// groupOf the sample of CPU time with the frames.
func groupOf(frames []frame) string {
	if len(frames) == 0 {
		return groupOther
	}
	if slices.ContainsFunc(frames, isStore) {
		return groupStore
	}
	leaf := frames[0]
	if leaf.function == kernelFrame {
		if slices.ContainsFunc(frames, func(f frame) bool { return f.c && f.function == fileCall }) {
			return groupFiles
		}
		return groupKernel
	}
	if leaf.c {
		if slices.ContainsFunc(frames, func(f frame) bool { return f.c && isSQLite(f.function) }) {
			return groupC
		}
		return groupCrossing
	}
	if !isRuntime(leaf.function) {
		return owner(frames)
	}
	top := onRuntime(frames)
	for _, g := range []struct {
		names []string
		group string
	}{{collecting, groupCollector}, {allocating, groupAllocate}, {crossing, groupCrossing}, {scheduling, groupSchedule}} {
		if slices.ContainsFunc(top, func(f frame) bool { return isAny(f, g.names) }) {
			return g.group
		}
	}
	return groupRuntime
}

// isSQLite says whether the function of C is one of SQLite or of the bindings to it, and not the code
// that cgo writes for a call.
func isSQLite(function string) bool {
	return !strings.HasPrefix(function, "_cgo_") && !strings.HasPrefix(function, "x_cgo_") && !strings.HasPrefix(function, "crosscall") && function != kernelFrame && !strings.HasPrefix(function, "[") &&
		!slices.Contains([]string{"syscall", fileCall, "pthread_mutex_lock", "pthread_mutex_unlock", "threadentry", "pthread_create", "pthread_cond_wait"}, function)
}

// siteOf an allocation: the function that allocated, and with it the first function of an owner, if
// the one that allocated is of the standard library or another module.
func siteOf(frames []frame) string {
	i := slices.IndexFunc(frames, func(f frame) bool { return !isRuntime(f.function) })
	if i < 0 {
		return "runtime"
	}
	site := frames[i].function
	for _, f := range frames[i:] {
		if owner([]frame{f}) != groupOther {
			if f.function != site {
				return short(site) + " < " + short(f.function)
			}
			break
		}
	}
	return short(site)
}

// short name of a function: without the directories of its package.
func short(function string) string {
	if strings.HasPrefix(function, "[") {
		return function
	}
	name, arguments, generic := strings.Cut(function, "[")
	name = name[strings.LastIndexByte(name, '/')+1:]
	if generic {
		return name + "[...]" + arguments[strings.LastIndexByte(arguments, ']')+1:]
	}
	return name
}
