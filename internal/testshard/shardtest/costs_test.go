package main

import (
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/testshard"
)

const jobLog = `2026-12-29T05:00:00.0000000Z --- PASS: TestBefore (9.00s)
2026-12-29T05:00:00.0000000Z shardtest: times of maragu.dev/s4ql/internal/engine, race
2026-12-29T05:00:00.0000000Z --- PASS: TestBugs/a (10.00s)
2026-12-29T05:00:00.0000000Z --- PASS: TestBugs/unknown (10.00s)
2026-12-29T05:00:00.0000000Z --- PASS: TestBugs (20.00s)
2026-12-29T05:00:00.0000000Z --- PASS: TestWhole (30.00s)
2026-12-29T05:00:00.0000000Z --- PASS: TestPlain (60.00s)
2026-12-29T05:00:00.0000000Z --- PASS: TestShort (0.40s)
2026-12-29T05:00:00.0000000Z shardtest: times of maragu.dev/s4ql/internal/engine, night
2026-12-29T05:00:00.0000000Z     --- PASS: TestBugs/a (900.00s)
2026-12-29T05:00:00.0000000Z         --- PASS: TestBugs/b/seeds/0 (300.00s)
2026-12-29T05:00:00.0000000Z         --- PASS: TestBugs/b/seeds/1 (200.00s)
2026-12-29T05:00:00.0000000Z     --- PASS: TestBugs/b (800.00s)
2026-12-29T05:00:00.0000000Z shardtest: times of maragu.dev/s4ql/internal/core, race
2026-12-29T05:00:00.0000000Z --- PASS: TestBugs/a (77.00s)
`

func TestReadLog(t *testing.T) {
	t.Run("should give the mean of the times of each package and kind, and no row for a subtest without one", func(t *testing.T) {
		all := observed{}
		is.NotError(t, readLog(strings.NewReader(jobLog), all))
		is.NotError(t, readLog(strings.NewReader(strings.ReplaceAll(jobLog, "(10.00s)", "(20.00s)")), all))
		costs := testshard.Costs{"TestBugs/a": {"race": 1, "asan": 3}, "TestBugs/b": {"race": 2, "night": 1}, "TestPlain/a": {"plain": 5}}
		n := all.write("maragu.dev/s4ql/internal/engine", costs)
		is.Equal(t, 5, n)
		is.Equal(t, testshard.Costs{"TestBugs/a": {"race": 15, "asan": 3, "night": 900}, "TestBugs/b": {"race": 2, "night": 500}, "TestPlain": {"race": 60}, "TestPlain/a": {"plain": 5}, "TestWhole": {"race": 30}}.String(), costs.String())
	})

	t.Run("should refuse a line that names no kind", func(t *testing.T) {
		is.True(t, readLog(strings.NewReader("2026 shardtest: times of maragu.dev/s4ql/internal/engine, slow\n"), observed{}) != nil)
	})
}
