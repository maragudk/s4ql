#!/bin/sh
# long-runs.sh runs the generated checks and the planted bugs at the sizes of a night. It is the one
# definition of these sizes, commands, and timeouts: the workflow Nightly calls it on main, and the
# workflow Premerge on a pull request merged with main, so that a change passes before it lands what the
# night would run after it. The two may differ in how they share a run out alone.
#
# Usage:
#
#	sh long-runs.sh seeds                     print the full number of seeds of a planted bug
#	sh long-runs.sh differential i/n          TestDifferential of the engine, in shards by profile
#	sh long-runs.sh defaults                  TestDifferential_defaults of the engine
#	sh long-runs.sh simulation i/n            TestSimulation of the engine, in shards by profile
#	sh long-runs.sh simulation-core           TestSimulation of the core
#	sh long-runs.sh simulation-core-late      its longest workload alone, whose seeds run one after another
#	sh long-runs.sh simulation-core-rest      every other workload of it
#	sh long-runs.sh bugs-core i/n             the planted bugs of the core
#	sh long-runs.sh bugs-engine i/n           the planted bugs of the engine
#	sh long-runs.sh snapshot-log              TestRealLog of internal/snapshotcheck on the real bucket
#	sh long-runs.sh counts-<run> [i/n]        a recount of the files in testdata/reached, for the runs
#	                                          differential, defaults, transactions, simulation, and driver;
#	                                          all but defaults may run in shards by profile
#
# SEEDS, if set, is another number of seeds for the planted bugs and for simulation-core. bugs-engine passes
# S4QL_BUG_PROFILES on, by which Premerge runs the bugs of some profiles: see TestSimulation_plantedBugs.
#
# LOGFLAGS, if set, are flags of the test for snapshot-log after those of the night, which they win over, such as
# LOGFLAGS='-commits 6000 -logseed 2'. It needs the credentials of the bucket: see internal/store/s3test.
#
# A recount fails if it changes a file of counts: the files are then not those of the tree, as after a change of what
# the profile of the file draws. The new files stay in place. Each profile has files of its own, so a shard
# checks those of its profiles alone, as does a run with S4QL_PROFILES, which names profiles joined by commas:
# make recount writes them without this check. No night runs a recount, and CI checks most numbers against a
# third alone.
#
# A run that fails adds what failed to the summary of the job, with the command that replays each seed: see
# failures.sh. The tests are in long-runs_test.sh; run make test-changes.

set -u

seeds=1000
sequences=400
defaultseeds=4000
simulations=100

dir=$(cd "$(dirname "$0")" && pwd) || exit 1
engine=./internal/engine/
core=./internal/core/

usage() {
	echo "long-runs: $1; see the usage at the top of long-runs.sh" >&2
	exit 2
}

what=${1:-}
shard=${2:-}
case $what in
seeds)
	echo $seeds
	exit 0
	;;
differential | simulation | bugs-core | bugs-engine)
	# internal/testshard refuses a shard that is not i/n, but takes none for all.
	[ -n "$shard" ] || usage "$what needs a shard, such as 1/4"
	;;
counts-differential | counts-transactions | counts-simulation | counts-driver) ;;
defaults | simulation-core* | snapshot-log | counts-*) [ -z "$shard" ] || usage "$what has no shards" ;;
*) usage "no run is named '$what'" ;;
esac

log=$(mktemp) || exit 1
trap 'rm -f "$log" "$log.status" "$log.before" "$log.after"' EXIT
summary=${GITHUB_STEP_SUMMARY:-/dev/null}

# run the command after the package $1, and exit with its status if it fails. failures.sh names it, with the settings
# of the shard, in the command that runs a failed test again.
run() {
	pkg=$1
	shift
	{
		"$@" 2>&1
		echo $? >"$log.status"
	} | tee "$log"
	status=$(cat "$log.status")
	[ "$status" != 0 ] || return 0
	{
		echo "### $what${shard:+ $shard}"
		echo
		sh "$dir/failures.sh" "$pkg" "${before:-}$parts$*" <"$log"
		echo
	} >>"$summary"
	exit "$status"
}

# sums prints the sum, the size, and the name of each file of counts in the directory $1.
sums() { find "$1" -name '*.tsv' -exec cksum {} +; }

# recount the test $2 of the package $1, in the module at $3 if that is another, and fail if that changes a file.
recount() {
	before=${3:+cd $3 && }
	cd "${3:-.}" || exit 1
	# The one directory that the recount writes: another run in the same checkout may have changed its own.
	reached=$1/testdata/reached/$2
	git ls-files --error-unmatch "$reached" >/dev/null || exit 1
	sums "$reached" >"$log.before" || exit 1
	run "$1" env S4QL_RECOUNT=1 go test -count=1 -timeout 20m -run "^$2\$" "$1"
	sums "$reached" >"$log.after" || exit 1
	changed=$(sort "$log.before" "$log.after" | uniq -u | sed 's/^[^ ]* [^ ]* //' | sort -u)
	[ -n "$changed" ] || exit 0
	# No name has a space.
	git --no-pager diff -- $changed
	profiles=$(printf '%s\n' "$changed" | sed 's|.*/||; s|\.tsv$||' | sort -u | paste -s -d , -)
	only="S4QL_PROFILES=$profiles "
	# Its runs are no profiles.
	[ "$2" != TestDifferential_defaults ] || only=
	{
		echo "### $what${shard:+ $shard}"
		echo
		echo "These files of counts are not those of this tree. Commit the ones in the artifact of this job, or write them again"
		echo "with \`${before}S4QL_RECOUNT=1 ${only}go test -count=1 -run '^$2\$' $1\`."
		echo
		printf '%s\n' "$changed" | sed 's/^/    /'
		echo
	} >>"$summary"
	echo "long-runs: files of $reached are not those of this tree: $profiles" >&2
	exit 1
}

seeds=${SEEDS:-$seeds}
case $seeds in
*[!0-9]*) usage "SEEDS is '$seeds', and not a number" ;;
esac
# Any other flag, such as -short, could make a run that checks nothing.
if [ -n "${LOGFLAGS:-}" ] && ! printf '%s\n' "$LOGFLAGS" | grep -qxE '(-(commits|chunk|snapshotcommits|part|logseed) [0-9]+ *)+'; then
	usage "LOGFLAGS is '$LOGFLAGS', and not some of -commits, -chunk, -snapshotcommits, -part, and -logseed, each with a number"
fi
unset S4QL_TEST_SHARD
parts=${S4QL_PROFILES:+S4QL_PROFILES=$S4QL_PROFILES }
if [ -n "$shard" ]; then
	export S4QL_TEST_SHARD="$shard"
	parts="${parts}S4QL_TEST_SHARD=$shard ${S4QL_BUG_PROFILES:+S4QL_BUG_PROFILES=$S4QL_BUG_PROFILES }"
fi
# costs prints the line under which make test-costs finds what each planted bug of the package $1 took.
costs() { [ "$seeds" != 1000 ] || echo "shardtest: times of maragu.dev/s4ql/internal/$1, night"; }
late=^TestSimulation\$/with_writes_that_land_long_after
# simulate runs TestSimulation of the core with the options that choose its workloads.
simulate() { run $core env S4QL_SIM_SEEDS="$seeds" go test -count=1 "$@" -timeout 150m -v $core; }
case $what in
differential) run $engine go test -count=1 -run '^TestDifferential$' -timeout 40m -v $engine -sequences $sequences ;;
defaults) run $engine go test -count=1 -run '^TestDifferential_defaults$' -timeout 20m $engine -defaultseeds $defaultseeds ;;
simulation) run $engine env S4QL_ENGINE_SIM_SEEDS=$simulations go test -count=1 -run '^TestSimulation$' -timeout 20m -v $engine ;;
simulation-core) simulate -run '^TestSimulation$' ;;
# The two leave nothing out whatever late matches, as one skips what the other runs.
simulation-core-late) simulate -run "$late" ;;
simulation-core-rest) simulate -run '^TestSimulation$' -skip "$late" ;;
bugs-core)
	costs core
	run $core env S4QL_SIM_SEEDS="$seeds" go test -count=1 -run '^TestSimulation_plantedBugs$' -timeout 150m -v $core
	;;
bugs-engine)
	costs engine
	run $engine env S4QL_ENGINE_SIM_SEEDS="$seeds" go test -count=1 -run '^TestSimulation_plantedBugs$' -timeout 150m -v $engine
	;;
# About 3,000 commits, and 64 MiB and more in one table, for a snapshot with that table in two parts.
snapshot-log)
	pkg=./internal/snapshotcheck/
	# $LOGFLAGS is split at its spaces.
	run $pkg go test -count=1 -run '^TestRealLog$/real_bucket$' -timeout 80m -v $pkg -commits 3000 -chunk 524288 -snapshotcommits 50 -part 0 ${LOGFLAGS:-}
	;;
counts-differential) recount ./internal/engine TestDifferential ;;
counts-defaults) recount ./internal/engine TestDifferential_defaults ;;
counts-transactions) recount ./internal/engine TestConn_differential ;;
counts-simulation) recount ./internal/engine TestSimulation ;;
counts-driver) recount ./drivercheck TestGenerated internal/sqlite/crosscheck ;;
*) usage "no run is named '$what'" ;;
esac
