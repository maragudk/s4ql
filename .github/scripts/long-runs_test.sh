#!/bin/sh
# Tests of long-runs.sh and failures.sh: the command and the settings of each run, against a go that records them in a
# temporary repository; what a run that fails adds to the summary; and that the workflows Nightly and Premerge have no
# sizes of their own. Run it with make test-changes. It prints each case that fails and exits with 1 if any did.

set -u

# SH is the shell that runs the scripts, such as SH=dash, the sh of the runners of CI.
SH=${SH:-sh}
here=$(cd "$(dirname "$0")" && pwd)
script=$here/long-runs.sh
failed=0
count=0

fail() {
	failed=$((failed + 1))
	printf 'FAIL %s\n  want: %s\n  got:  %s\n' "$1" "$2" "$3"
}

GIT_CONFIG_GLOBAL=/dev/null
GIT_CONFIG_NOSYSTEM=1
export GIT_CONFIG_GLOBAL GIT_CONFIG_NOSYSTEM
unset S4QL_PROFILES
dir=$(mktemp -d) || exit 1
trap 'rm -rf "$dir"' EXIT
repo=$dir/repo
engine=internal/engine/testdata/reached
driver=internal/sqlite/crosscheck/drivercheck/testdata/reached
mkdir -p "$repo/$engine/TestSimulation/hammer" "$repo/$driver/TestGenerated" "$dir/bin" || exit 1
for test in TestDifferential TestDifferential_defaults TestConn_differential TestSimulation/hammer; do mkdir -p "$repo/$engine/$test" && echo a >"$repo/$engine/$test/json.tsv"; done
echo a >"$repo/$driver/TestGenerated/json.tsv"
g() { git -C "$repo" -c user.name=test -c user.email=test@example.com -c commit.gpgsign=false -c core.hooksPath=/dev/null "$@"; }
g init -q --template= && g add -A && g commit -q -m start || exit 1

cat >"$dir/bin/go" <<'GO'
#!/bin/sh
echo "$PWD|${S4QL_TEST_SHARD:-}|${S4QL_SIM_SEEDS:-}|${S4QL_ENGINE_SIM_SEEDS:-}|${S4QL_RECOUNT:-}|$*" >"$FAKE/call"
[ ! -f "$FAKE/output" ] || cat "$FAKE/output"
[ -z "${CHANGE:-}" ] || echo b >>"$CHANGE"
exit "${STATUS:-0}"
GO
chmod +x "$dir/bin/go" || exit 1

# long runs the script with the arguments after the settings $1, and leaves its status in $status.
long() {
	settings=$1
	shift
	rm -f "$dir/call"
	: >"$dir/summary"
	(cd "$repo" && env PATH="$dir/bin:$PATH" FAKE="$dir" GITHUB_STEP_SUMMARY="$dir/summary" S4QL_TEST_SHARD=9/9 $settings $SH "$script" "$@") >"$dir/out" 2>&1
	status=$?
}
# runs checks that the run $1, with the settings $2, calls go in the directory $3 with the variables and arguments $4.
runs() {
	count=$((count + 1))
	long "$2" $1
	want="$(cd "$repo/$3" && pwd -P)|$4"
	got=$(sed "s|^$repo|$(cd "$repo" && pwd -P)|" "$dir/call" 2>/dev/null)
	[ "$status" = 0 ] && [ "$got" = "$want" ] && [ ! -s "$dir/summary" ] || fail "$1 $2" "$want" "$got, status $status, $(cat "$dir/summary")"
}

runs 'differential 3/16' '' . "3/16||||test -count=1 -run ^TestDifferential\$ -timeout 40m -v ./internal/engine/ -sequences 400"
runs 'defaults' '' . "||||test -count=1 -run ^TestDifferential_defaults\$ -timeout 20m ./internal/engine/ -defaultseeds 4000"
runs 'simulation 1/4' '' . "1/4||100||test -count=1 -run ^TestSimulation\$ -timeout 20m -v ./internal/engine/"
runs 'simulation 1/4' SEEDS=50 . "1/4||100||test -count=1 -run ^TestSimulation\$ -timeout 20m -v ./internal/engine/"
runs 'simulation-core' '' . "|1000|||test -count=1 -run ^TestSimulation\$ -timeout 150m -v ./internal/core/"
runs 'simulation-core-late' '' . "|1000|||test -count=1 -run ^TestSimulation\$/with_writes_that_land_long_after -timeout 150m -v ./internal/core/"
runs 'simulation-core-rest' '' . "|1000|||test -count=1 -run ^TestSimulation\$ -skip ^TestSimulation\$/with_writes_that_land_long_after -timeout 150m -v ./internal/core/"
count=$((count + 1))
[ "$(grep -c 'with writes that land long after' "$here/../../internal/core/workloads_test.go")" -ge 1 ] || fail 'the longest workload of the core' 'its name in the test' 'none'
runs 'bugs-core 2/4' '' . "2/4|1000|||test -count=1 -run ^TestSimulation_plantedBugs\$ -timeout 150m -v ./internal/core/"
runs 'bugs-core 2/4' SEEDS= . "2/4|1000|||test -count=1 -run ^TestSimulation_plantedBugs\$ -timeout 150m -v ./internal/core/"
runs 'bugs-engine 36/36' '' . "36/36||1000||test -count=1 -run ^TestSimulation_plantedBugs\$ -timeout 150m -v ./internal/engine/"
runs 'bugs-engine 1/1' SEEDS=50 . "1/1||50||test -count=1 -run ^TestSimulation_plantedBugs\$ -timeout 150m -v ./internal/engine/"
# The line under which make test-costs finds what each bug took, for a run of the full number of seeds alone.
for want in 'bugs-core 2/4||shardtest: times of maragu.dev/s4ql/internal/core, night' \
	'bugs-engine 2/4||shardtest: times of maragu.dev/s4ql/internal/engine, night' 'bugs-engine 2/4|SEEDS=50|' 'simulation-core||'; do
	count=$((count + 1))
	long "$(echo "$want" | cut -d '|' -f 2)" ${want%%|*}
	[ "$(grep '^shardtest: ' "$dir/out")" = "${want##*|}" ] || fail "the line of the times, $want" "${want##*|}" "$(cat "$dir/out")"
done
log='||||test -count=1 -run ^TestRealLog$/real_bucket$ -timeout 80m -v ./internal/snapshotcheck/ -commits 3000 -chunk 524288 -snapshotcommits 50 -part 0'
runs 'snapshot-log' '' . "$log"
runs 'snapshot-log' LOGFLAGS= . "$log"
count=$((count + 1))
grep -q 'in a real bucket"' "$here/../../internal/snapshotcheck/reallog_test.go" || fail 'the log of a real bucket' 'its name in the test' 'none'
export LOGFLAGS
LOGFLAGS='-commits 6000 -logseed 2'
runs 'snapshot-log' '' . "$log $LOGFLAGS"
for LOGFLAGS in '$(x)' -short '-count 0' '-commits' '-commits 10 -short' '-commits 10 x'; do
	count=$((count + 1))
	long '' snapshot-log
	[ "$status" = 2 ] && [ ! -f "$dir/call" ] || fail "LOGFLAGS='$LOGFLAGS'" 'a failure without a run' "status $status"
done
unset LOGFLAGS
runs 'counts-differential' '' . "|||1|test -count=1 -timeout 20m -run ^TestDifferential\$ ./internal/engine"
runs 'counts-defaults' '' . "|||1|test -count=1 -timeout 20m -run ^TestDifferential_defaults\$ ./internal/engine"
runs 'counts-transactions' '' . "|||1|test -count=1 -timeout 20m -run ^TestConn_differential\$ ./internal/engine"
runs 'counts-simulation' '' . "|||1|test -count=1 -timeout 20m -run ^TestSimulation\$ ./internal/engine"
for run in 'differential TestDifferential' 'transactions TestConn_differential' 'simulation TestSimulation'; do
	runs "counts-${run% *} 2/9" '' . "2/9|||1|test -count=1 -timeout 20m -run ^${run#* }\$ ./internal/engine"
done
runs 'counts-driver 2/9' '' internal/sqlite/crosscheck "2/9|||1|test -count=1 -timeout 20m -run ^TestGenerated\$ ./drivercheck"
runs 'counts-driver' '' internal/sqlite/crosscheck "|||1|test -count=1 -timeout 20m -run ^TestGenerated\$ ./drivercheck"

count=$((count + 1))
[ "$($SH "$script" seeds)" = 1000 ] || fail 'the number of seeds' 1000 "$($SH "$script" seeds)"

for seeds in '1 true' 1x -1; do
	count=$((count + 1))
	rm -f "$dir/call"
	(cd "$repo" && PATH="$dir/bin:$PATH" FAKE="$dir" SEEDS="$seeds" $SH "$script" bugs-core 1/2) >/dev/null 2>&1 && fail "SEEDS='$seeds'" 'a failure' 'none'
	[ ! -f "$dir/call" ] || fail "SEEDS='$seeds'" 'no run' 'a run'
done

for arguments in '' differential simulation bugs-core bugs-engine 'defaults 1/2' 'snapshot-log 1/2' 'simulation-core 1/2' 'counts-defaults 1/2' other counts-other; do
	count=$((count + 1))
	long '' $arguments
	[ "$status" != 0 ] && [ ! -f "$dir/call" ] || fail "the arguments '$arguments'" 'a failure without a run' "status $status"
done

# fails checks that the run $2, whose go prints $3 and fails, fails with a summary of its name and the lines $4.
fails() {
	count=$((count + 1))
	printf '%s\n' "$3" >"$dir/output"
	long STATUS=1 $2
	want="$(printf '### %s\n\n%s\n' "$2" "$4")"
	[ "$status" = 1 ] && [ "$(cat "$dir/summary")" = "$want" ] && grep -qxF -- "$(printf '%s\n' "$3" | head -n 1)" "$dir/out" ||
		fail "$1" "$want" "status $status, $(cat "$dir/summary")"
	rm "$dir/output"
}

fails 'two sequences' 'differential 1/2' '=== RUN   TestDifferential
    --- FAIL: TestDifferential/sequences/json-300041 (0.10s)
    --- FAIL: TestDifferential/sequences/json-300042 (0.10s)
    --- PASS: TestDifferential/sequences/json-300043 (0.10s)
--- FAIL: TestDifferential/sequences (1.00s)
--- FAIL: TestDifferential (1.00s)
FAIL' "- \`go test -count=1 -run '^TestDifferential\$' -v ./internal/engine/ -seed 300041 -sequences 1\`
- \`go test -count=1 -run '^TestDifferential\$' -v ./internal/engine/ -seed 300042 -sequences 1\`"
fails 'a seed of the defaults' defaults '--- FAIL: TestDifferential_defaults (1.00s)
    --- FAIL: TestDifferential_defaults/sequences (1.00s)
        --- FAIL: TestDifferential_defaults/sequences/default-17 (0.10s)' \
	"- \`go test -count=1 -run '^TestDifferential_defaults\$' -v ./internal/engine/ -defaultseed 17 -defaultseeds 1\`"
fails 'a seed of the simulation' 'bugs-engine 1/2' '=== RUN   TestSimulation_plantedBugs/noRows
    simulation_test.go:1: seed 7 found something; replay it with: go test -run x ./internal/engine/ -replay 7
--- FAIL: TestSimulation_plantedBugs (1.00s)
    --- FAIL: TestSimulation_plantedBugs/noRows (1.00s)
    --- FAIL: TestSimulation_plantedBugs/a_b (1.00s)' \
	"- \`go test -run x ./internal/engine/ -replay 7\`, of TestSimulation_plantedBugs/noRows
- \`S4QL_TEST_SHARD=1/2 env S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -run '^TestSimulation_plantedBugs\$/^a_b\$' -timeout 150m -v ./internal/engine/\`"
fails 'a part of the seeds of a planted bug' 'bugs-engine 1/2' '=== RUN   TestSimulation_plantedBugs/a_b/seeds/3
--- FAIL: TestSimulation_plantedBugs (1.00s)
    --- FAIL: TestSimulation_plantedBugs/a_b (1.00s)
        --- FAIL: TestSimulation_plantedBugs/a_b/seeds (1.00s)
            --- FAIL: TestSimulation_plantedBugs/a_b/seeds/3 (1.00s)' \
	"- \`S4QL_TEST_SHARD=1/2 env S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -run '^TestSimulation_plantedBugs\$/^a_b\$' -timeout 150m -v ./internal/engine/\`"
fails 'a whole test' defaults '--- FAIL: TestDifferential_defaults (1.00s)' \
	"- \`go test -count=1 -run '^TestDifferential_defaults\$' -timeout 20m ./internal/engine/ -defaultseeds 4000\`"
fails 'a whole recount' counts-driver '--- FAIL: TestGenerated (1.00s)' \
	"- \`cd internal/sqlite/crosscheck && env S4QL_RECOUNT=1 go test -count=1 -timeout 20m -run '^TestGenerated\$' ./drivercheck\`"
fails 'a sequence of a recount' counts-driver '    --- FAIL: TestGenerated/sequences/json-1 (1.00s)' \
	"- \`cd internal/sqlite/crosscheck && go test -count=1 -timeout 20m -run '^TestGenerated\$/^sequences\$/^json-1\$' ./drivercheck\`"
export S4QL_PROFILES=json
fails 'a whole recount of one profile' counts-driver '--- FAIL: TestGenerated (1.00s)' \
	"- \`cd internal/sqlite/crosscheck && S4QL_PROFILES=json env S4QL_RECOUNT=1 go test -count=1 -timeout 20m -run '^TestGenerated\$' ./drivercheck\`"
unset S4QL_PROFILES
fails 'a timeout' 'simulation-core' 'panic: test timed out after 2h30m0s' '- `panic: test timed out after 2h30m0s`'
fails 'nothing that is known' 'simulation-core' 'odd' '- No test is named. Read the end of the log.'

# The recounts: one that changes a file, or writes a new one, fails, and says which profiles to count again.
count=$((count + 1))
long "CHANGE=$repo/$engine/TestSimulation/hammer/json.tsv" counts-simulation
[ "$status" = 1 ] && grep -qF "\`S4QL_RECOUNT=1 S4QL_PROFILES=json go test -count=1 -run '^TestSimulation\$' ./internal/engine\`." "$dir/summary" && grep -q '^    .*TestSimulation/hammer/json.tsv$' "$dir/summary" ||
	fail 'a recount that changes a file' 'a failure with the command' "status $status, $(cat "$dir/summary")"
count=$((count + 1))
long "CHANGE=$repo/$engine/TestSimulation/hammer/cte.tsv" 'counts-simulation' 1/2
[ "$status" = 1 ] && grep -qF 'S4QL_PROFILES=cte go' "$dir/summary" && grep -q '### counts-simulation 1/2' "$dir/summary" && grep -q '^    .*TestSimulation/hammer/cte.tsv$' "$dir/summary" ||
	fail 'a recount that writes a new file, where json has changed before' 'a failure with the command' "status $status, $(cat "$dir/summary")"
g checkout -q . && g clean -q -f || exit 1
count=$((count + 1))
long "CHANGE=$repo/$engine/TestDifferential_defaults/json.tsv" counts-defaults
[ "$status" = 1 ] && grep -qF "\`S4QL_RECOUNT=1 go test -count=1 -run '^TestDifferential_defaults\$'" "$dir/summary" ||
	fail 'a recount of a test without profiles' 'a failure with the command' "status $status, $(cat "$dir/summary")"
g checkout -q . || exit 1
count=$((count + 1))
echo b >"$repo/$engine/TestDifferential/shared.kinds"
long '' counts-differential
[ "$status" = 0 ] || fail 'a least number that was changed by hand' 'no failure' "status $status"
g clean -q -f || exit 1
count=$((count + 1))
echo b >>"$repo/$engine/TestDifferential_defaults/json.tsv"
long '' counts-transactions
[ "$status" = 0 ] || fail 'a file that another recount changed' 'no failure' "status $status"
g checkout -q . || exit 1
count=$((count + 1))
long "CHANGE=json.tsv" counts-driver
rm -f "$repo/internal/sqlite/crosscheck/json.tsv"
[ "$status" = 0 ] || fail 'a change elsewhere' 'no failure' "status $status"
count=$((count + 1))
long "CHANGE=drivercheck/testdata/reached/TestGenerated/json.tsv" counts-driver
[ "$status" = 1 ] && grep -qF "\`cd internal/sqlite/crosscheck && S4QL_RECOUNT=1 S4QL_PROFILES=json go test -count=1 -run '^TestGenerated\$' ./drivercheck\`." "$dir/summary" ||
	fail 'a recount of the driver that changes a file' 'a failure with the command' "status $status, $(cat "$dir/summary")"
g checkout -q . || exit 1
count=$((count + 1))
long STATUS=1 counts-driver
[ "$status" = 1 ] && grep -q '### counts-driver' "$dir/summary" || fail 'a recount that fails' 'a failure' "status $status, $(cat "$dir/summary")"

# The workflows take every size from here: a run of a long test in one of them goes through this script.
for workflow in nightly premerge; do
	count=$((count + 1))
	file=$here/../workflows/$workflow.yml
	got=$(grep -nE '^ *(run: |- run: )?.*(-sequences|-defaultseeds|S4QL_SIM_SEEDS|S4QL_ENGINE_SIM_SEEDS|go test)' "$file" | grep -vE '^[0-9]+: *#')
	[ -f "$file" ] && [ -z "$got" ] || fail "the sizes in $workflow.yml" 'none' "$got"
	for what in differential defaults simulation simulation-core bugs-core bugs-engine; do
		count=$((count + 1))
		[ "$workflow $what" != 'premerge simulation-core' ] || what='simulation-core-late simulation-core-rest'
		for part in $what; do grep -vE '^ *#' "$file" | grep -qE "long-runs\.sh $part( |\$)|^ *- run: (.* )?$part( |\$)" || fail "$workflow.yml runs $part" 'a call' 'none'; done
	done
done

count=$((count + 1))
grep -qE '^ *run: sh .github/scripts/long-runs\.sh snapshot-log$' "$here/../workflows/nightly.yml" || fail 'nightly.yml runs snapshot-log' 'a call' 'none'

if [ "$failed" != 0 ]; then
	echo "long-runs_test: $failed of $count cases failed"
	exit 1
fi
echo "long-runs_test: all $count cases passed"
