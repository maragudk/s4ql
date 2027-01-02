#!/bin/sh
# Tests of planted-bugs.sh: a table of histories of the workflow Nightly on main, as answers of
# GitHub's API in files, and the decision for each, against commits in a temporary repository. A gh
# that reads the files comes first in PATH, and knows only the two requests that the script may
# make. Run it with make test-changes. It prints each case that fails and exits with 1 if any did.

set -u

# SH is the shell that runs planted-bugs.sh, such as SH=dash, the sh of the runners of CI.
SH=${SH:-sh}
script=$(cd "$(dirname "$0")" && pwd)/planted-bugs.sh
failed=0
count=0
# job is the argument of the script.
job=

GIT_CONFIG_GLOBAL=/dev/null
GIT_CONFIG_NOSYSTEM=1
export GIT_CONFIG_GLOBAL GIT_CONFIG_NOSYSTEM
dir=$(mktemp -d) || exit 1
trap 'rm -rf "$dir"' EXIT
repo=$dir/repo
g() { git -C "$repo" -c user.name=test -c user.email=test@example.com -c commit.gpgsign=false -c core.hooksPath=/dev/null "$@"; }
commit() { g add -A && g commit -q -m "$1" && g rev-parse HEAD; }
die() {
	echo 'planted-bugs_test: cannot make the temporary repository' >&2
	exit 1
}

mkdir -p "$repo/docs" "$repo/site" "$repo/internal/engine" "$repo/.github/workflows" "$dir/bin" || die
g init -q --template= || die
echo a >"$repo/docs/a.md"
echo a >"$repo/site/index.html"
echo a >"$repo/go.mod"
echo a >"$repo/.github/workflows/nightly.yml"
echo a >"$repo/internal/engine/engine.go"
base=$(commit 'the start') || die
g commit -q --allow-empty -m 'nothing' || die
same=$(g rev-parse HEAD) || die
echo b >>"$repo/docs/a.md"
echo b >>"$repo/site/index.html"
docs=$(commit 'documents and the site') || die
echo b >>"$repo/internal/engine/engine.go"
engine=$(commit 'the engine') || die
g revert --no-edit HEAD >/dev/null || die
reverted=$(g rev-parse HEAD) || die

# branch makes a commit on the start that changes the file $1, and prints it.
branch() {
	g checkout -q --detach "$base" && mkdir -p "$(dirname "$repo/$1")" && echo c >>"$repo/$1" && commit "$1"
}
gomod=$(branch go.mod) || die
workflow=$(branch .github/workflows/nightly.yml) || die
core=$(branch internal/core/snapshot.go) || die
coretest=$(branch internal/core/snapshot_test.go) || die
new=$(branch internal/new/testdata/a.txt) || die
other=$(branch docs/b.md) || die

cat >"$dir/bin/gh" <<'GH'
#!/bin/sh
[ "$#" = 2 ] && [ "$1" = api ] || exit 1
case $2 in
'repos/o/r/actions/workflows/nightly.yml/runs?branch=main&status=completed&per_page=100') cat "$FAKE/runs" ;;
repos/o/r/actions/runs/*/jobs'?per_page=100')
	id=${2#repos/o/r/actions/runs/}
	cat "$FAKE/jobs-${id%%/*}"
	;;
*) exit 1 ;;
esac
GH
chmod +x "$dir/bin/gh" || die

# history starts a history without a run.
history() {
	rm -rf "$dir/fake"
	mkdir "$dir/fake" || die
	runs=
	echo '{"total_count":0,"workflow_runs":[]}' >"$dir/fake/runs"
}

# run adds the run $1 of the commit $2 on the day $3, with the jobs of $4, each as name=conclusion,
# where an underscore stands for a space. $5 and $6 are its branch and its event, and $7 is the day
# of its last attempt, if it was rerun.
run() {
	runs="$runs${runs:+,}{\"id\":$1,\"head_sha\":\"$2\",\"created_at\":\"$3T02:25:51Z\",\"head_branch\":\"${5:-main}\",\"event\":\"${6:-schedule}\",\"run_started_at\":\"${7:-$3}T02:25:51Z\"}"
	echo "{\"total_count\":1,\"workflow_runs\":[$runs]}" >"$dir/fake/runs"
	printf '%s\n' $4 | jq -R -n '[inputs | select(. != "") | split("=") | {name: (.[0] | gsub("_"; " ")), conclusion: .[1]}]
		| {total_count: length, jobs: .}' >"$dir/fake/jobs-$1"
}

# The jobs of a run whose planted bugs passed, had a failure, had a shard that ran past its time, or
# were skipped, as GitHub lists them: a matrix that is skipped is one job without its shard.
rest='planted-bugs=success fuzz=success generated-engine_(1)=success workloads-core=success report=skipped'
passed="$rest simulation-core_(1)=success simulation-engine_(1)=success simulation-engine_(2)=success planted-bugs-passed=success"
broken="$rest simulation-core_(1)=success simulation-engine_(1)=success simulation-engine_(2)=failure planted-bugs-passed=skipped"
corebroken="$rest simulation-core_(1)=failure simulation-engine_(1)=success simulation-engine_(2)=success planted-bugs-passed=skipped"
timedout="$rest simulation-core_(1)=success simulation-engine_(1)=success simulation-engine_(2)=cancelled planted-bugs-passed=skipped"
skipped="$rest simulation-core=skipped simulation-engine=skipped planted-bugs-passed=skipped"
fewseeds="$rest simulation-core_(1)=success simulation-engine_(1)=success simulation-engine_(2)=success planted-bugs-passed=skipped"
unmarked="$rest simulation-core_(1)=success simulation-engine_(1)=success simulation-engine_(2)=success"

# decide checks that the decision for the commit $2 is run=$3 with a summary that holds $4, for the
# case named in $1. The night is 2026-12-27, unless $5 sets other variables.
decide() {
	count=$((count + 1))
	# The night has the jobs of both decisions, and no result of one counts for the other.
	got=$(cd "$repo" && env PATH="$dir/bin:$PATH" FAKE="$dir/fake" GITHUB_REPOSITORY=o/r GITHUB_SERVER_URL=https://github.com \
		GITHUB_RUN_ID=99 GITHUB_RUN_ATTEMPT=1 NOW=2026-12-27T02:25:51Z FORCE= SEEDS=1000 FULLSEEDS=1000 HEAD="$2" ${5:-} $SH "$script" $job 2>"$dir/log")
	status=$?
	ok=true
	[ "$status" = 0 ] || ok=false
	[ "$(printf '%s\n' "$got" | grep '^run=')" = "run=$3" ] || ok=false
	[ "$(printf '%s\n' "$got" | grep '^full=')" = "full=${6:-true}" ] || ok=false
	printf '%s\n' "$got" | grep '^summary=' | grep -qF -- "$4" || ok=false
	[ "$(printf '%s\n' "$got" | wc -l | tr -d ' ')" = 3 ] || ok=false
	if [ "$ok" = false ]; then
		failed=$((failed + 1))
		printf 'FAIL %s\n  want: run=%s, %s\n  got:  %s\n  log:  %s\n' "$1" "$3" "$4" "$(echo $got)" "$(cat "$dir/log")"
	fi
}

history
decide 'no run' "$base" true 'no run of them passed'
run 1 "$base" 2026-12-26 "$broken"
decide 'the only run failed' "$base" true 'run 1 of them did not pass'
history
run 1 "$base" 2026-12-26 "$unmarked"
decide 'a run without the job that says that they passed' "$base" true 'no run of them passed'

history
run 1 "$base" 2026-12-26 "$passed"
decide 'the same commit' "$base" false "unchanged since $base ([run 1](https://github.com/o/r/actions/runs/1), 2026-12-26)"
decide 'the same tree in another commit' "$same" false "unchanged since $base"
decide 'only documents and the site changed' "$docs" false "unchanged since $base"
decide 'the engine changed' "$engine" true "1 path changed since $base"
decide 'the engine changed and changed back' "$reverted" false "unchanged since $base"
decide 'go.mod changed' "$gomod" true "1 path changed since $base"
decide 'the workflow changed' "$workflow" true "1 path changed since $base"
decide 'a file of a new package' "$new" true "1 path changed since $base"
decide 'forced' "$base" true 'asked for' FORCE=true
decide 'not forced' "$base" false 'unchanged' FORCE=false
decide 'other seeds than the full number' "$base" true '200 seeds' SEEDS=200 false
decide 'more seeds than the full number' "$base" true '5000 seeds' SEEDS=5000 false
decide 'forced with other seeds' "$base" true 'asked for' 'FORCE=true SEEDS=200' false
decide 'a rerun of this run, whose first attempt may have failed' "$base" true 'a rerun' GITHUB_RUN_ATTEMPT=2
decide 'no commit to decide for' '' true 'not an ancestor'
decide 'another repository, whose runs cannot be listed' "$base" true 'cannot be read' GITHUB_REPOSITORY=o/other

history
run 1 "$engine" 2026-12-26 "$passed"
decide 'the run that passed is of a commit that comes later' "$base" true 'not an ancestor'
history
run 1 "$other" 2026-12-26 "$passed"
decide 'the run that passed is of a commit on another branch, which changes only documents' "$docs" true 'not an ancestor'
history
run 1 1234567890123456789012345678901234567890 2026-12-26 "$passed"
decide 'the run that passed is of a commit that the checkout lacks' "$base" true 'not an ancestor'

history
run 3 "$docs" 2026-12-26 "$skipped"
run 2 "$same" 2026-12-25 "$skipped"
run 1 "$base" 2026-12-24 "$passed"
decide 'two nights skipped after the run that passed' "$docs" false "unchanged since $base ([run 1]"
decide 'two nights skipped, and the engine changed since the run that passed' "$engine" true "1 path changed since $base"
history
run 1 "$base" 2026-12-26 "$skipped"
decide 'only a skipped night' "$base" true 'no run of them passed'
history
run 2 "$engine" 2026-12-26 "$skipped"
run 1 "$base" 2026-12-25 "$passed"
decide 'a skipped night on a changed tree does not count as one that passed' "$engine" true "1 path changed since $base"

history
run 2 "$base" 2026-12-26 "$broken"
run 1 "$base" 2026-12-25 "$passed"
decide 'a later run of the same commit failed' "$base" true 'run 2 of them did not pass'
history
run 2 "$base" 2026-12-26 "$corebroken"
run 1 "$base" 2026-12-25 "$passed"
decide 'a later run of the same commit failed in the core only' "$base" true 'run 2 of them did not pass'
history
run 3 "$base" 2026-12-26 "$skipped"
run 2 "$base" 2026-12-25 "$timedout"
run 1 "$base" 2026-12-24 "$passed"
decide 'a later run ran past its time, and a night was skipped after it' "$base" true 'run 2 of them did not pass'
history
run 2 "$engine" 2026-12-26 "$broken planted-bugs-passed=success"
run 1 "$base" 2026-12-25 "$passed"
decide 'a run that says that they passed, with a shard that failed' "$engine" true 'run 2 of them did not pass'
history
run 2 "$base" 2026-12-26 "$rest"
run 1 "$base" 2026-12-25 "$passed"
decide 'a run without any job of the planted bugs' "$base" true 'run 2 of them did not pass'
history
run 2 "$base" 2026-12-26 ''
run 1 "$base" 2026-12-25 "$passed"
decide 'a run that was cancelled before it had a job' "$base" false "unchanged since $base ([run 1]"
history
run 2 "$engine" 2026-12-26 "$fewseeds"
run 1 "$base" 2026-12-25 "$passed"
decide 'a run on few seeds passed after the engine changed' "$engine" true "1 path changed since $base"

history
run 2 "$base" 2026-12-24 "$passed"
run 1 "$base" 2026-12-23 "$broken" main schedule 2026-12-25
decide 'an older run was rerun after the one that passed, and failed' "$base" true 'run 1 of them did not pass'
history
run 2 "$base" 2026-12-24 "$passed"
run 1 "$base" 2026-12-02 "$broken" main schedule 2026-12-25
decide 'a run older than 14 days was rerun after the one that passed, and failed' "$base" true 'run 1 of them did not pass'
history
run 2 "$base" 2026-12-24 "$passed"
run 1 "$base" 2026-12-22 "$broken" main schedule 2026-12-23
decide 'an older run was rerun before the one that passed, and failed' "$base" false "unchanged since $base ([run 2]"
history
run 2 "$base" 2026-12-24 "$passed"
run 1 "$gomod" 2026-12-23 "$passed" main schedule 2026-12-25
decide 'an older run was rerun after the one that passed, and passed' "$base" false "unchanged since $base ([run 2]"

history
run 1 "$base" 2026-12-14 "$passed"
decide 'the run that passed is 13 days old' "$base" false 'unchanged'
history
run 1 "$base" 2026-12-13 "$passed"
decide 'the run that passed is 14 days old' "$base" true 'no run of them passed in the last 14 days'
history
run 2 "$base" 2026-12-26 "$skipped"
run 1 "$base" 2026-11-20 "$passed"
decide 'the run that passed is older than 14 days, with a skipped night since' "$base" true 'no run of them passed in the last 14 days'
history
run 1 "$base" 2026-12-28 "$passed"
decide 'the run that passed is of tomorrow' "$base" true 'cannot be read'

history
run 1 "$base" 2026-12-26 "$passed" test-debt workflow_dispatch
decide 'the run that passed is of another branch' "$base" true 'no run of them passed'
history
run 1 "$base" 2026-12-26 "$passed" main workflow_dispatch
decide 'the run that passed was started by hand on main' "$base" false 'unchanged'
history
run 1 "$base" 2026-12-26 "$passed" main pull_request
decide 'the run that passed is of an event that the workflow does not have' "$base" true 'no run of them passed'
history
run 99 "$base" 2026-12-26 "$passed"
decide 'the run that passed is this run' "$base" true 'no run of them passed'
history
run 1 "$base" 2026-12-24 "$passed"
run 2 "$base" 2026-12-26 "$broken"
decide 'the runs are not listed in their order' "$base" true 'run 2 of them did not pass'
history
run 1 "$base" 2026-11-20 "$passed"
run 2 "$base" 2026-12-26 "$passed"
decide 'an old run is listed before the one that passed' "$base" false "unchanged since $base ([run 2]"

history
run 1 "$base" 2026-12-26 "$passed"
rm "$dir/fake/jobs-1"
decide 'the jobs of a run cannot be listed' "$base" true 'cannot be read'
echo '{"total_count":101,"jobs":[]}' >"$dir/fake/jobs-1"
decide 'more jobs than the answer holds' "$base" true 'cannot be read'
echo 'not JSON' >"$dir/fake/jobs-1"
decide 'the jobs are not JSON' "$base" true 'cannot be read'
echo '{}' >"$dir/fake/jobs-1"
decide 'an answer without jobs' "$base" true 'cannot be read'
echo 'not JSON' >"$dir/fake/runs"
decide 'the runs are not JSON' "$base" true 'cannot be read'
echo '{}' >"$dir/fake/runs"
decide 'an answer without runs' "$base" true 'cannot be read'

job=snapshot-log
logged="$rest snapshot-log=success snapshot-log-passed=success"
history
run 1 "$base" 2026-12-26 "$passed"
decide 'log: a run without the job' "$base" true 'run 1 of them did not pass'
history
run 1 "$base" 2026-12-26 "$rest snapshot-log=success snapshot-log-passed=skipped"
decide 'log: a run of another size' "$base" true 'no run of them passed'
history
run 1 "$base" 2026-12-26 "$logged"
decide 'log: the same commit' "$base" false "The log of a real bucket skipped: unchanged since $base"
decide 'log: only documents and the site changed' "$docs" false 'unchanged since'
decide 'log: the core changed' "$core" true "1 path changed since $base"
decide 'log: only a test of the core changed' "$coretest" false 'nothing that it covers has changed'
decide 'log: only the engine changed' "$engine" false 'nothing that it covers has changed'
decide 'log: go.mod changed' "$gomod" true '1 path changed'
decide 'log: the workflow changed' "$workflow" true '1 path changed'
decide 'log: a commit that cannot be compared' 1234567890123456789012345678901234567890 true 'not an ancestor'
run 2 "$base" 2026-12-26 "$rest snapshot-log=failure snapshot-log-passed=skipped"
decide 'log: a later run failed' "$base" true 'run 2 of them did not pass'
history
run 2 "$base" 2026-12-26 "$passed snapshot-log=skipped snapshot-log-passed=skipped"
run 1 "$base" 2026-12-25 "$logged"
decide 'log: a night that skipped it' "$docs" false "unchanged since $base ([run 1]"
job=
decide 'the planted bugs, which a run of the log alone skipped' "$base" false "unchanged since $base ([run 2]"

if [ "$failed" != 0 ]; then
	echo "planted-bugs_test: $failed of $count cases failed"
	exit 1
fi
echo "planted-bugs_test: all $count cases passed"
