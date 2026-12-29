package main

import (
	"testing"

	"maragu.dev/is"
)

func TestStageOf(t *testing.T) {
	g := func(name string) frame { return frame{function: name} }
	const internal = "maragu.dev/s4ql/internal/"
	loop := []frame{g(internal + "engine.(*scan).rows.func1"), g(internal + "engine.(*Rows).read"), g("maragu.dev/s4ql.(*rows).start.func1"), g(internal + "host.(*production).Go.func1")}
	query := []frame{g(internal + "engine.(*Conn).QueryNamed"), g("maragu.dev/s4ql.(*conn).QueryContext"), g("database/sql.(*DB).retry")}
	on := func(caller []frame, frames ...frame) []frame { return append(frames, caller...) }

	tests := []struct {
		name  string
		stack []frame
		stage string
	}{
		{"SQLite, for a row", on(loop, frame{function: "sqlite3_step", c: true}, g("runtime.cgocall"), g(internal+"core.(*conn).get"), g(internal+"core.readGet")), "rows read"},
		{"what the engine does with a row", on(loop, g(internal+"engine.(*scan).rows.func1-range1"), g(internal+"core.readScan.func1")), stageEngine},
		{"a larger stack", on(loop, g("runtime.copystack"), g("runtime.newstack"), g(internal+"sql/stmt.asciiLower")), "new stack"},
		{"a wake", on(query[1:], g("runtime.futex"), g("runtime.startm"), g("runtime.wakep"), g("runtime.newproc.func1"), g("runtime.newproc"), g(internal+"host.(*production).Go")), "hand-over"},
		{"a goroutine of database/sql", on(query[2:], g("runtime.futex"), g("runtime.wakep"), g("runtime.newproc"), g("database/sql.(*DB).beginDC")), stageSQL},
		{"a lock of the core", on(query, g("runtime.goready"), g(internal+"host.productionSemaphore.Release"), g(internal+"core.(*Tx).end"), g(internal+"core.(*Tx).Commit")), "rest of commit"},
		{"a scheduler without a caller", []frame{g("runtime.findRunnable"), g("runtime.mcall")}, "hand-over"},
		{"a key that is kept in a loop", on(query, g(internal+"core.(*conn).exec"), g(internal+"core.(*KeySet).Add"), g(internal+"engine.coreKeys.add"), g(internal+"engine.changeRows.func2-range1"), g(internal+"core.(*Tx).keys")), "rows written"},
		{"the first pass over the names", on(query, g("runtime.newobject"), g(internal+"engine.(*Query).resolved")), "names, access"},
		{"the start of a scan", on(loop, g("runtime.newobject"), g(internal+"core.(*ReadTx).ScanIndex"), g(internal+"engine.coreReadTx.scan"), g(internal+"engine.(*scan).rows.1-range1")), "rows read"},
		{"the span of a transaction", on(query, g(internal+"engine.(*Engine).startSpan"), g(internal+"engine.(*transaction).trace")), "telemetry"},
		{"the names", on(query, g("runtime.mallocgc"), g(internal+"core.(*ReadTx).Table"), g(internal+"engine.build.node"), g(internal+"engine.buildQuery")), "names, access"},
		{"a function with the start of the name of another", on(query, g(internal+"engine.prepared")), stageEngine},
		{"the write-ahead log", on(query, g(internal+"core.(*Tx).commitCache"), g(internal+"core.(*Tx).Commit")), "cache commit"},
		{"the position", on(query, g(internal+"core.(*conn).setPosition"), g(internal+"core.(*Tx).Commit")), "rest of commit"},
		{"the span", on(query, g(internal+"engine.(*report).trace")), "telemetry"},
		{"the loop itself", loop, stageEngine},
		{"the driver", query[1:], stageDriver},
		{"database/sql", query[2:], stageSQL},
		{"a goroutine of nothing known", []frame{g("time.Now")}, stageRest},
		{"no stack", nil, stageRest},
	}
	for _, test := range tests {
		t.Run("should give the stage of "+test.name, func(t *testing.T) {
			is.Equal(t, test.stage, stageOf(test.stack))
		})
	}
}
