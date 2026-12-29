package main

import (
	"testing"

	"maragu.dev/is"
)

func TestGroupOf(t *testing.T) {
	c := func(name string) frame { return frame{function: name, c: true} }
	g := func(name string) frame { return frame{function: name} }
	step := []frame{c("sqlite3VdbeExec"), c("sqlite3_step"), c("_cgo_1_Cfunc_sqlite3_step"), g("runtime.asmcgocall.abi0"), g("runtime.cgocall"), g("maragu.dev/s4ql/internal/sqlite.(*Stmt).Step")}
	on := func(stack []frame, top ...frame) []frame { return append(top, stack...) }

	tests := []struct {
		name  string
		stack []frame
		group string
	}{
		{"SQLite itself", step, groupC},
		{"libc for SQLite", on(step, c("[/usr/lib/libc.so.6]")), groupC},
		{"a read of a file", on(step, c(kernelFrame), c("syscall"), c("s4ql_profile_call"), c("pread64")), groupFiles},
		{"memory for SQLite", on(step, c(kernelFrame), c("madvise"), c("sqlite3_free")), groupKernel},
		{"what cgo writes for a call", step[2:], groupCrossing},
		{"the runtime's part of a call", step[3:], groupCrossing},
		{"a wake", []frame{c(kernelFrame), g("runtime.futex.abi0"), g("runtime.futexwakeup"), g("runtime.startm"), g("runtime.ready")}, groupKernel},
		{"a hand-over", []frame{g("runtime.casgstatus"), g("runtime.goready"), g("runtime.chansend"), g("maragu.dev/s4ql/internal/host.productionSemaphore.Acquire"), g("maragu.dev/s4ql.(*rows).Next")}, groupSchedule},
		{"an allocation", []frame{g("runtime.nextFreeFast"), g("runtime.mallocgc"), g("runtime.newobject"), g("maragu.dev/s4ql/internal/engine.buildQuery")}, groupAllocate},
		{"an assist in an allocation", []frame{g("runtime.scanobject"), g("runtime.gcAssistAlloc1"), g("runtime.mallocgc"), g("maragu.dev/s4ql/internal/engine.buildQuery")}, groupCollector},
		{"a map", []frame{g("internal/runtime/maps.(*Map).getWithoutKey"), g("runtime.mapaccess1"), g("maragu.dev/s4ql/internal/engine.buildQuery")}, groupRuntime},
		{"a comparison in assembly", []frame{g("cmpbody"), g("maragu.dev/s4ql/internal/engine.compare")}, groupRuntime},
		{"a write barrier", []frame{g("gcWriteBarrier"), g("maragu.dev/s4ql/internal/engine.build.node")}, groupCollector},
		{"the standard library for the engine", []frame{g("strings.ToLower"), g("maragu.dev/s4ql/internal/engine.buildQuery"), g("maragu.dev/s4ql.(*conn).QueryContext")}, groupEngine},
		{"a function with a type of another package", []frame{g("slices.Index[go.shape.[]maragu.dev/s4ql/internal/engine.column]"), g("maragu.dev/s4ql/internal/core.(*Tx).Get")}, groupCore},
		{"the messages for the core", []frame{g("maragu.dev/s4ql/internal/s4qlpb.Column_builder.Build"), g("maragu.dev/s4ql/internal/core.column.data")}, groupCore},
		{"the parser", []frame{g("maragu.dev/s4ql/internal/sql/parser.(*parser).expr")}, groupStmt},
		{"the binding", []frame{g("maragu.dev/s4ql/internal/sqlite.(*Stmt).Row")}, groupBinding},
		{"the driver", []frame{g("maragu.dev/s4ql.(*rows).Next"), g("database/sql.(*Rows).Next")}, groupDriver},
		{"database/sql", []frame{g("sync/atomic.(*Bool).Load"), g("database/sql.(*Rows).Next"), g("maragu.dev/s4ql/bench.readRows")}, groupDriver},
		{"mattn's driver", []frame{g("github.com/mattn/go-sqlite3.(*SQLiteRows).Next")}, groupDriver},
		{"the suite", []frame{g("maragu.dev/s4ql/bench.readRows")}, groupHarness},
		{"the store", []frame{g("runtime.mallocgc"), g("net/textproto.MIMEHeader.Add"), g("net/http.(*Request).write"), g("maragu.dev/s4ql/internal/store/s3store.(*Store).Put"), g("maragu.dev/s4ql/internal/core.(*Tx).Commit")}, groupStore},
		{"nothing known", []frame{g("time.Now")}, groupOther},
		{"no stack", nil, groupOther},
	}
	for _, test := range tests {
		t.Run("should give the group of "+test.name, func(t *testing.T) {
			is.Equal(t, test.group, groupOf(test.stack))
		})
	}
}

func TestSiteOf(t *testing.T) {
	t.Run("should name the function that allocated, and who asked if that is no code of ours", func(t *testing.T) {
		engine := frame{function: "maragu.dev/s4ql/internal/engine.columnsOf"}
		is.Equal(t, "engine.columnsOf", siteOf([]frame{{function: "runtime.makeslice"}, engine}))
		is.Equal(t, "slices.Clone[...] < engine.columnsOf", siteOf([]frame{{function: "slices.Clone[go.shape.[]int]"}, engine}))
		is.Equal(t, "time.Now", siteOf([]frame{{function: "time.Now"}}))
		is.Equal(t, "runtime", siteOf([]frame{{function: "runtime.mallocgc"}}))
	})
}

func TestShort(t *testing.T) {
	t.Run("should leave out the directories and the types", func(t *testing.T) {
		is.Equal(t, "core.(*Tx).Get.func1", short("maragu.dev/s4ql/internal/core.(*Tx).Get.func1"))
		is.Equal(t, "slices.Index[...].func2", short("slices.Index[go.shape.[]a/b.c,go.shape.int].func2"))
		is.Equal(t, kernelFrame, short(kernelFrame))
	})
}
