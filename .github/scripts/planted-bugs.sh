#!/bin/sh
# planted-bugs.sh decides whether the workflow Nightly runs the planted bugs of the core and of the
# engine, the jobs simulation-core and simulation-engine. Their seeds are fixed, so on a tree where
# nothing that they cover has changed they repeat the result of the last run. It prints three lines
# for $GITHUB_OUTPUT:
#
#	run=true or run=false: whether they run.
#	full=true or full=false: whether they run on the full number of seeds, if they run.
#	summary=...: the decision and its reason, in Markdown, for the summary of the run.
#
# They are skipped only if all of this holds, and run in every other case, also when something here
# cannot be read:
#
#   - Nobody asked for them (FORCE), the run has the full number of seeds, and it is not a rerun,
#     whose earlier attempt may have failed.
#   - The last run of them on main passed. GitHub says so: every job of them concluded success, and
#     so did the job planted-bugs-passed, which runs only after all of them passed on the full
#     number of seeds. A night that skipped them says nothing about them, and the search goes on to
#     the run before it. So does a run that passed without that job, such as one on fewer seeds, and
#     one that was cancelled before it had a job. A run in which any of them failed, or was
#     cancelled, as one that runs past its time is, ends the search, even if an earlier run of the
#     same tree passed. So does such a run from before the one that passed, if it was rerun after
#     that one was started.
#   - That run was started less than 14 days ago, counted in days of UTC, so that the planted bugs
#     run at least every 14 days, whatever this script gets wrong, and whatever changes outside the
#     tree, such as the image of the runner.
#   - Its commit is an ancestor of the commit of this run.
#   - Nothing between the two commits is code, by the rule of changes.sh: every path is covered
#     except those that it lists as not code, such as docs/ and site/. No planted bug reads those.
#
# It reads GITHUB_REPOSITORY, GITHUB_SERVER_URL, GITHUB_RUN_ID, and GITHUB_RUN_ATTEMPT, which GitHub
# sets; HEAD, the commit that the run checks; FORCE, true to run them; SEEDS, the seeds of this run,
# and FULLSEEDS, the full number; and NOW, the time in ISO 8601, for the tests. It needs git with the
# whole history, jq, and gh with a token that may read actions. The tests are in
# planted-bugs_test.sh; run make test-changes.
#
# Called as planted-bugs.sh snapshot-log, it decides the same of the job snapshot-log, whose seed is fixed too, by
# the job snapshot-log-passed. That job covers less, so that a change of other code skips it: the paths
# that $covered matches, without those that $uncovered matches.

set -u

days=14
changes=$(dirname "$0")/changes.sh
case ${1:-} in
'')
	label='Planted bugs'
	names='^simulation-(core|engine)( \(|$)'
	mark=planted-bugs-passed
	covered=.
	uncovered='^$'
	;;
snapshot-log)
	label='The log of a real bucket'
	names='^snapshot-log$'
	mark=snapshot-log-passed
	# What writes, stores, and loads a log and its snapshots, and the check itself.
	covered='^(internal/(core|format|s4qlpb|store|snapshotcheck|sqlite|host)/|proto/|go\.(mod|sum)$|\.env\.test$|\.github/(workflows/nightly\.yml|scripts/(long-runs|planted-bugs)\.sh)$)'
	uncovered='^internal/(core|format|s4qlpb|store|sqlite|host)/(.*/)?(testdata/.*|[^/]*_test\.go)$'
	;;
*)
	echo 'usage: planted-bugs.sh, or planted-bugs.sh snapshot-log' >&2
	exit 2
	;;
esac
now=${NOW:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}
full=false
[ -z "${SEEDS:-}" ] || [ "$SEEDS" != "${FULLSEEDS:-}" ] || full=true

# decide prints the decision $1 with the summary $2, and exits.
decide() {
	echo "planted-bugs: $2" >&2
	echo "run=$1"
	echo "full=$full"
	echo "summary=$2"
	exit 0
}

run() { decide true "$label run: $1."; }

case ${FORCE:-} in
'' | false) ;;
*) run 'the run was asked for them' ;;
esac
[ "$full" = true ] || run "the run has ${SEEDS:-no} seeds, and the full number is ${FULLSEEDS:-not set}"
[ "${GITHUB_RUN_ATTEMPT:-}" = 1 ] || run 'this is a rerun'

api=repos/${GITHUB_REPOSITORY:-}/actions
# The newest 100 runs on main are more than those of the days that count, unless someone starts
# dozens by hand. If the run that passed is not among them, the planted bugs run.
runs=$(gh api "$api/workflows/nightly.yml/runs?branch=main&status=completed&per_page=100") ||
	run 'the runs on main cannot be read'
runs=$(printf '%s' "$runs" | jq -r --arg self "${GITHUB_RUN_ID:-}" --arg now "$now" '
	def day: .[0:10] + "T00:00:00Z" | fromdateiso8601;
	if (.workflow_runs | type) != "array" then error("no runs") else .workflow_runs end
	| map(select(.head_branch == "main" and (.event == "schedule" or .event == "workflow_dispatch")
		and (.id | tostring) != $self))
	| sort_by(.created_at) | reverse | .[]
	| "\(.id) \(.head_sha) \(.created_at[0:10]) \((($now | day) - (.created_at | day)) / 86400) \(.created_at | fromdateiso8601) \(.run_started_at | fromdateiso8601)"') ||
	run 'the runs on main cannot be read'

# Find the last run of them that passed: its commit in base, the time of its start in passed, and what
# the summary says of it in since. After it, only the runs before it that were rerun since matter.
base=
while read -r id sha date age created started; do
	[ -n "$id" ] || continue
	if [ -z "$base" ]; then
		[ "$age" -ge 0 ] || run "the date of run $id cannot be read"
		[ "$age" -lt "$days" ] || break
	else
		[ "$started" -gt "$passed" ] || continue
	fi
	jobs=$(gh api "$api/runs/$id/jobs?per_page=100") || run "the jobs of run $id cannot be read"
	result=$(printf '%s' "$jobs" | jq -r --arg names "$names" --arg mark "$mark" '
		if (.jobs | type) != "array" or (.jobs | length) != .total_count then error("not every job") else .jobs end
		| map(select(.name | test($names)) | .conclusion) as $bugs
		| map(select(.name == $mark) | .conclusion) as $marks
		| if . == [] then "silent"
		elif $bugs == [] then "failed"
		elif all($bugs[]; . == "success") then (if $marks == ["success"] then "passed" else "silent" end)
		elif all($bugs[]; . == "skipped") then "silent"
		else "failed" end') || run "the jobs of run $id cannot be read"
	echo "planted-bugs: run $id of $sha, $date: $result" >&2
	case $result in
	silent) ;;
	passed)
		[ -z "$base" ] || continue
		base=$sha
		passed=$created
		since="$base ([run $id]($GITHUB_SERVER_URL/$GITHUB_REPOSITORY/actions/runs/$id), $date)"
		;;
	*) run "run $id of them did not pass" ;;
	esac
done <<EOT
$runs
EOT
[ -n "$base" ] || run "no run of them passed in the last $days days"

git merge-base --is-ancestor "$base" "${HEAD:-}" || run "the commit of the last run that passed, $since, is not an ancestor of this one"

# changes.sh takes an empty list of changed paths for a decision that cannot be made, so the same
# tree is told apart first.
old=$(git rev-parse --verify "$base^{tree}") && new=$(git rev-parse --verify "$HEAD^{tree}") || run 'the trees cannot be read'
[ "$old" != "$new" ] || decide false "$label skipped: unchanged since $since."
log=$(mktemp) || run 'there is no temporary file'
trap 'rm -f "$log"' EXIT
code=$(EVENT=push FORCED=false BEFORE="$base" HEAD="$HEAD" sh "$changes" event 2>"$log" | grep '^code=')
cat "$log" >&2
[ "$code" != code=false ] || decide false "$label skipped: unchanged since $since."
grep -q '^changes: code: ' "$log" || run "what changed since $since cannot be decided"
n=$(sed -n 's/^changes: code: //p' "$log" | grep -E "$covered" | grep -cvE "$uncovered")
case $n in
0) decide false "$label skipped: nothing that it covers has changed since $since." ;;
1) run "1 path changed since $since" ;;
*) run "$n paths changed since $since" ;;
esac
