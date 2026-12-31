package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/testshard"
)

func TestFailures(t *testing.T) {
	t.Run("should read a sequence and a simulation from the failed job without treating a routine detection as a failure", func(t *testing.T) {
		log := `differential (2)	UNKNOWN STEP	2026-12-29T18:33:58.2164360Z     differential_test.go:101: seed 10377, after
        insert into "t" values (?) -- with []interface {}{"x"}
        "select 1" with []: the engine gives
    --- FAIL: TestDifferential/sequences/arguments-10377 (0.01s)
    simulation_test.go:20: seed 7 finds: a listed symptom
    simulation_test.go:21: seed 19569 fails without a planted bug: the statement 5, "select /* id 5 */  2", failed
        replay it with: go test -run '^TestSimulation$' -v ./internal/engine/ -replay 19569 -workload hammer -once=true
    --- FAIL: TestSimulation_plantedBugs/control_selectlist_hammer (0.01s)
`
		rows, err := failures(strings.NewReader(log))
		is.NotError(t, err)
		is.Equal(t, 2, len(rows))
		is.Equal(t, "arguments", rows[0].Profile)
		is.Equal(t, testshard.Digest("select 1"), rows[0].SQL)
		is.Equal(t, "TestSimulation_plantedBugs", rows[1].Test)
		is.Equal(t, "selectlist", rows[1].Profile)
		is.Equal(t, "once", rows[1].Mode)
		is.Equal(t, testshard.Digest("select 2"), rows[1].SQL)
	})
	t.Run("should accept the names of defaults runs and unplanted core workloads", func(t *testing.T) {
		rows, err := failures(strings.NewReader(`    --- FAIL: TestDifferential_defaults/sequences/lowered-limit-35 (0.01s)
    replay it with: go test -run '^TestSimulation$' -v ./internal/core/ -replay 10 -workload single
`))
		is.NotError(t, err)
		is.Equal(t, 2, len(rows))
		is.Equal(t, "lowered-limit", rows[0].Profile)
		is.Equal(t, "single", rows[1].Workload)
		is.Equal(t, "TestSimulation", rows[1].Test)
	})
	t.Run("should distinguish core controls and retain the whole seed of a planted bug", func(t *testing.T) {
		rows, err := failures(strings.NewReader(`    replay it with: go test -run '^TestSimulation$' -v ./internal/core/ -replay 411 -bug renewOutsideLock -control
    replay it with: go test -run '^TestSimulation$' -v ./internal/engine/ -replay 4611686018427405874 -workload default -bug conditionsAll -once=true
`))
		is.NotError(t, err)
		is.Equal(t, 2, len(rows))
		is.Equal(t, "control", rows[0].Mode)
		is.Equal(t, "renewOutsideLock", rows[0].Bug)
		is.Equal(t, uint64(4611686018427405874), rows[1].Seed)
		is.Equal(t, "conditionsAll", rows[1].Bug)
	})
}

func TestFindings(t *testing.T) {
	t.Run("should keep the latest failure of each check and bug across logs in any order", func(t *testing.T) {
		log := `simulation-engine (1)	Test	2026-12-29T11:00:00Z --- FAIL: TestSimulation_plantedBugs (0.01s)
simulation-engine (1)	Test	2026-12-29T11:00:00Z     --- FAIL: TestSimulation_plantedBugs/conditionsAll (4.95s)
simulation-engine (1)	Test	2026-12-29T11:00:00Z         --- FAIL: TestSimulation_plantedBugs/conditionsAll/seeds/1 (0.01s)
simulation-engine (1)	Test	2026-12-29T11:00:01Z     --- PASS: TestSimulation_plantedBugs/plain (0.32s)
bugs-engine (4)	Test	2026-12-28T11:00:00Z     --- FAIL: TestSimulation_plantedBugs/conditionsAll (4.95s)
sql-engine (1)	Test	2026-12-30T12:00:00Z     --- PASS: TestDifferential/forward (3.00s)
differential (2)	Test	2026-12-29T11:00:00Z         --- FAIL: TestDifferential/sequences/forward-111 (0.44s)
generated-engine (1)	Test	2026-12-24T11:00:01Z --- FAIL: TestDifferential (599.34s)
test-core (2)	Test	2026-12-29T11:00:00Z panic: test timed out after 20m0s
`
		var got strings.Builder
		is.NotError(t, findings(strings.NewReader(log), &got))
		is.Equal(t, "check\tlast failure\nengine/TestDifferential\t2026-12-29\nengine/TestDifferential/forward\t2026-12-29\nengine/TestSimulation_plantedBugs/conditionsAll\t2026-12-29\nengine/TestSimulation_plantedBugs/plain\t-\n", got.String())
	})
}

func TestAdd(t *testing.T) {
	t.Run("should append a nonverbose failure once and leave the file alone on a duplicate", func(t *testing.T) {
		t.Chdir(t.TempDir())
		const path = "internal/engine/testdata/replays.tsv"
		is.NotError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		is.NotError(t, os.WriteFile(path, []byte("# failures\n"), 0o644))
		const log = `sql-engine (2)	Test	2026-12-29T11:00:00Z     --- FAIL: TestDifferential/sequences/arguments-10377 (0.01s)
    differential_test.go:101: seed 10377, after
        insert into "t" values (?) -- with []interface {}{"x"}
        "select 1" with []: the engine gives
`
		args := []string{"add", "458", "local", "A different answer."}
		is.NotError(t, run(args, strings.NewReader(log), io.Discard))
		is.True(t, run(args, strings.NewReader(log), io.Discard) != nil)
		data, err := os.ReadFile(path)
		is.NotError(t, err)
		rows, err := testshard.Replays(string(data))
		is.NotError(t, err)
		is.Equal(t, 1, len(rows))
		is.Equal(t, "2026-12-29", rows[0].Date)
		is.Equal(t, testshard.Digest("select 1"), rows[0].SQL)
	})
}

func TestSimulationFailures(t *testing.T) {
	t.Run("should keep trace failures distinct from ordinary failures", func(t *testing.T) {
		rows, err := failures(strings.NewReader(`    simulation_test.go:7040: seed 10 gives two traces; replay it with: go test -run '^TestSimulation$' -v ./internal/engine/ -replay 10 -workload hammer
    workloads_test.go:2325: seed 12 gave another trace when run again; replay it with: go test -run '^TestSimulation$' -v ./internal/core/ -replay 12 -bug skipUnreadable
`))
		is.NotError(t, err)
		is.Equal(t, 2, len(rows))
		for _, r := range rows {
			is.Equal(t, "trace", r.Mode)
		}
	})
	t.Run("should not reuse the previous failure's SQL for a different bug on the same seed", func(t *testing.T) {
		rows, err := failures(strings.NewReader(`    simulation_test.go:23: seed 30 finds the bug by another violation: the statement 5, "select 2", failed
        replay it with: go test -run '^TestSimulation$' -v ./internal/engine/ -replay 30 -workload hammer -bug a -once=true
    simulation_test.go:23: seed 30 finds the bug by another violation: a commit is missing
        replay it with: go test -run '^TestSimulation$' -v ./internal/engine/ -replay 30 -workload hammer -bug b -once=true
`))
		is.NotError(t, err)
		is.Equal(t, 2, len(rows))
		is.Equal(t, testshard.Digest("select 2"), rows[0].SQL)
		is.Equal(t, "-", rows[1].SQL)
	})
	t.Run("should reproduce an engine bug run under the address sanitizer without a crash", func(t *testing.T) {
		rows, err := failures(strings.NewReader("replay it with: go test -asan -run '^TestSimulation$' -v ./internal/engine/ -replay 363 -workload default -bug returnedByIndex -once=true\n"))
		is.NotError(t, err)
		is.Equal(t, 1, len(rows))
		is.Equal(t, "once-no-crash", rows[0].Mode)
	})
	t.Run("should refuse a replay that needs a different build", func(t *testing.T) {
		for _, command := range []string{
			"-asan ./internal/engine/ -replay 10 -workload hammer",
			"-race ./internal/engine/ -replay 10 -workload hammer",
			"-race ./internal/engine/ -replay 363 -workload default -bug returnedByIndex -once=true",
			"-asan ./internal/core/ -replay 10 -workload single -bug b -once=true",
			"-asan ./internal/engine/ -replay 10 -workload default -once=true",
			"-asan ./internal/engine/ -replay 10 -workload default -bug b -once=false",
		} {
			_, err := failures(strings.NewReader("replay it with: go test " + command + "\n"))
			is.True(t, err != nil, command)
		}
	})
}

func TestAddLocal(t *testing.T) {
	t.Run("should record the day of a local failure only when given", func(t *testing.T) {
		t.Chdir(t.TempDir())
		const path = "internal/core/testdata/replays.tsv"
		is.NotError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		is.NotError(t, os.WriteFile(path, []byte("# failures\n"), 0o644))
		const log = "    replay it with: go test -run '^TestSimulation$' -v ./internal/core/ -replay 10 -workload single\n"
		args := []string{"add", "458", "local", "Different traces."}
		is.True(t, run(args, strings.NewReader(log), io.Discard) != nil)
		is.NotError(t, run(append(args, "2026-12-25"), strings.NewReader(log), io.Discard))
		data, err := os.ReadFile(path)
		is.NotError(t, err)
		rows, err := testshard.Replays(string(data))
		is.NotError(t, err)
		is.Equal(t, "2026-12-25", rows[0].Date)
	})
}
