package main

import (
	"slices"
	"strings"
)

// stages of a statement on s4ql, in the order of a table. A sample is of the stage of the first of its
// frames, from the one that ran to the root, that one of them names. What none names is of the package
// that it is in: see [stageOf].
var stages = []struct {
	name, holds string
	// functions without their closures where one ends in $, and with them otherwise.
	functions []string
}{
	{"new stack", "Go gives the goroutine a larger stack, and copies the old one", []string{"runtime.newstack"}},
	{stageHandOver, "a goroutine is made, woken, or waited for by s4ql's own package, which starts none for a statement, or by the scheduler of Go", []string{
		"runtime.newproc", "runtime.goready", "runtime.ready", "runtime.mcall", "runtime.gopark", "runtime.goexit0", "runtime.wakep",
		"host.(*production).Go$", "host.(*production).NewSemaphore", "host.productionSemaphore.Acquire", "host.productionSemaphore.Release",
	}},
	{"begin", "the transaction of the cache begins, with the position and the version of the schema", []string{"core.(*Reader).Read", "engine.(*Conn).begin"}},
	{"end of a read", "the read transaction ends", []string{"engine.(*Rows).end"}},
	{"text", "the plan of the text is found, or made", []string{"engine.prepare"}},
	{"names, access", "the names are resolved, and the access is chosen", []string{"engine.(*Query).resolved", "engine.buildQuery", "engine.buildSink"}},
	{"rows read", "the cache gives rows", []string{
		"core.readGet", "core.readScan", "core.readScanIndex", "core.readScanRange",
		"core.(*ReadTx).Get", "core.(*ReadTx).Scan", "core.(*ReadTx).ScanIndex", "core.(*ReadTx).ScanRange",
		"core.(*Tx).Get", "core.(*Tx).Scan", "core.(*Tx).ScanIndex", "core.(*Tx).ScanRange",
	}},
	{"rows written", "the keys to change are kept, and the cache takes the rows", []string{
		"core.(*Tx).Upsert", "core.(*Tx).Insert", "core.(*Tx).Delete", "core.(*Tx).keys", "core.(*KeySet)", "core.(*Tx).Savepoint", "core.(*Tx).Release",
	}},
	{"commit object", "the commit is encoded and spooled", []string{"core.(*Tx).spoolCommit", "engine.coreTx.annotate"}},
	{"cache commit", "SQLite commits the cache", []string{"core.(*Tx).commitCache"}},
	{"checkpoint", "the write-ahead log is written back", []string{"core.(*DB).checkpoint"}},
	{"rest of commit", "the position is written, and the rest", []string{"core.(*Tx).Commit"}},
	{"telemetry", "the span, its attributes, and the times", []string{
		"engine.(*report)", "engine.(*Conn).newReport", "engine.(*Conn).newReportFrom", "engine.(*Engine).startSpan", "engine.(*transaction).trace", "engine.(*transaction).log",
		"core.(*stopwatch)", "core.(*commitReport)", "core.(*DB).stopwatch",
	}},
	{stageEngine, "the operators, their loops over the rows, and the rest of the engine", nil},
	{stageDriver, "s4ql's own package", nil},
	{stageSQL, "", nil},
	{stageRest, "", nil},
}

const (
	stageHandOver = "hand-over"
	stageEngine   = "engine"
	stageDriver   = "driver"
	stageSQL      = "database/sql"
	stageRest     = "rest"
)

// stageOf the statement on s4ql that the sample with the frames is of.
func stageOf(frames []frame) string {
	for i, f := range frames {
		if f.c {
			continue
		}
		name := short(f.function)
		for _, s := range stages {
			if s.name == stageHandOver && !handsOver(frames[i:]) {
				continue
			}
			if slices.ContainsFunc(s.functions, func(function string) bool {
				return name+"$" == function || name == function || strings.HasPrefix(name, function+".")
			}) {
				return s.name
			}
		}
		// The body of a loop over what a stage gives is called by that stage, and is not of it.
		if strings.Contains(name, "-range") && owner([]frame{f}) == groupEngine {
			return stageEngine
		}
	}
	for _, f := range frames {
		switch pkg := packageOf(f.function); {
		case f.c:
		case owner([]frame{f}) == groupEngine:
			return stageEngine
		case pkg == module:
			return stageDriver
		case pkg == "database/sql":
			return stageSQL
		}
	}
	return stageRest
}

// handsOver is whether the goroutine or the wake that the frames are of is of s4ql's own package, or of
// no known caller: the scheduler has a stack of its own, which can also serve another package. database/sql
// starts goroutines too, and the core has locks.
func handsOver(frames []frame) bool {
	for _, f := range frames {
		switch pkg := packageOf(f.function); {
		case f.c, pkg == module+"/internal/host":
		case within(pkg, module, "database/sql"):
			return pkg == module
		}
	}
	return true
}
