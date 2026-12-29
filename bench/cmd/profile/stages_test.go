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
