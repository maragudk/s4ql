#!/bin/sh
# tested.sh makes the decision of CI's job changes: that of changes.sh, but for a push to main whose tree CI has
# tested already, on the pull request that the push merges. It prints the lines of changes.sh event, code and site, and
#
#	summary=...: the decision and its reason, in Markdown, for the summary of the run.
#
# A merge of a pull request that was up to date with main has the tree of its head, on which CI has run. Such a push
# prints code=false and site=false, so that no job runs, if all of this holds:
#
#   - This is the first attempt of the run. A run of a push that is started again after a job failed must not
#     pass by skipping that job, and one that was skipped is started again to see every job.
#   - The event is a push to main that is not forced, of one commit that merges a second parent, the head, into the
#     commit before the push. So a direct push, and a push of more than the merge, run.
#   - The commit before the push is an ancestor of the head, and the merge has the tree of the head. The run of the
#     pull request then tested this tree, whichever commit of main it was merged with, since main moves forward alone.
#   - CI ran on the head for a pull request to main, every run of it there succeeded, and so did every job of these runs:
#     none failed, was cancelled, was skipped, or still runs.
#   - Every other check on the head succeeded, or was skipped, and every commit status on it is a success, such as
#     that of Premerge.
#   - A run on main that was not skipped saved a build cache less than 7 days ago. Only a push to main saves them, and
#     every pull request restores them. So main runs about every 7 days if anything merges, whatever this script gets
#     wrong, and whatever changes outside the tree, such as the image of the runner.
#
# In every other case, also when something here cannot be read, the decision is that of changes.sh. It is made apart from
# changes.sh, since planted-bugs.sh asks changes.sh what the night has to run, and the night runs more than CI has.
#
# It reads what changes.sh event reads; REF, the ref of the push; GITHUB_REPOSITORY, GITHUB_SERVER_URL, and
# GITHUB_RUN_ATTEMPT, which GitHub sets; and NOW, the time in ISO 8601, for the tests. It needs git with the whole history, jq, and gh with a token that may read
# actions, checks, and statuses. The tests are in tested_test.sh; run make test-changes.

set -u

days=7
decision=$(sh "$(dirname "$0")/changes.sh" event) || exit 1

# full prints the decision of changes.sh with the reason $1, and exits.
full() {
	echo "tested: $1" >&2
	printf '%s\n' "$decision"
	case $decision in
	*code=true*) echo "summary=Every job runs: code changed or may have, and $1." ;;
	*) echo "summary=Only documents or the site changed." ;;
	esac
	exit 0
}

[ "${EVENT:-}" = push ] || full 'this is no push'
[ "${REF:-}" = refs/heads/main ] || full 'this is no push to main'
[ "${FORCED:-}" = false ] || full 'the push may be forced'
[ "${GITHUB_RUN_ATTEMPT:-}" = 1 ] || full 'the run is started again'
case $decision in
*code=true*) ;;
*) full 'no code changed' ;;
esac

parents=$(git rev-list --parents -n 1 "${HEAD:-}" -- 2>/dev/null) || full 'the commit of the push cannot be read'
# Split into the commit and its parents.
set -- $parents
[ $# = 3 ] || full 'the push is not a merge of one head'
[ "$2" = "${BEFORE:-}" ] || full 'the push has more than the merge'
head=$3
git merge-base --is-ancestor "$BEFORE" "$head" || full "the head $head was not up to date with main"
old=$(git rev-parse --verify "$head^{tree}") && new=$(git rev-parse --verify "$HEAD^{tree}") || full 'the trees cannot be read'
[ "$old" = "$new" ] || full "the merge has another tree than the head $head"

api=repos/${GITHUB_REPOSITORY:-}
runs=$(gh api "$api/actions/workflows/ci.yml/runs?head_sha=$head&per_page=100") || full "the runs of CI on the head $head cannot be read"
ids=$(printf '%s' "$runs" | jq -r --arg head "$head" '
	if (.workflow_runs | type) != "array" or (.workflow_runs | length) != .total_count or .total_count == 0 then error("no runs") else .workflow_runs end
	| if any(.[]; .head_sha != $head or .status != "completed" or .conclusion != "success") then error("a run did not succeed") else . end
	| map(select(.event == "pull_request")) | if . == [] then error("no run for a pull request") else .[].id end') ||
	full "CI has no run on the head $head for a pull request, or one that did not succeed"
# An empty answer gives jq nothing to refuse.
[ -n "$ids" ] || full "CI has no run on the head $head"
for id in $ids; do
	jobs=$(gh api "$api/actions/runs/$id/jobs?per_page=100") || full "the jobs of run $id cannot be read"
	printf '%s' "$jobs" | jq -e '(.jobs | type) == "array" and (.jobs | length) == .total_count
		and any(.jobs[]; .name == "changes") and (.jobs | length) > 1 and all(.jobs[]; .status == "completed" and .conclusion == "success")' >/dev/null ||
		full "a job of run $id did not succeed"
done
checks=$(gh api "$api/commits/$head/check-runs?per_page=100") || full "the checks on the head $head cannot be read"
printf '%s' "$checks" | jq -e '(.check_runs | type) == "array" and (.check_runs | length) == .total_count and .total_count > 0
	and all(.check_runs[]; .status == "completed" and (.conclusion == "success" or .conclusion == "skipped"))' >/dev/null ||
	full "a check on the head $head did not succeed"
statuses=$(gh api "$api/commits/$head/status?per_page=100") || full "the statuses of the head $head cannot be read"
printf '%s' "$statuses" | jq -e '(.statuses | type) == "array" and (.statuses | length) == .total_count and all(.statuses[]; .state == "success")' >/dev/null ||
	full "a status of the head $head is no success"

caches=$(gh api "$api/actions/caches?ref=refs/heads/main&key=go-lint-&sort=created_at&direction=desc&per_page=1") || full 'the caches of main cannot be read'
printf '%s' "$caches" | jq -e --arg now "${NOW:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}" --argjson days "$days" '
	(($now | fromdateiso8601) - (.actions_caches[0].created_at | sub("\\.[0-9]+Z$"; "Z") | fromdateiso8601)) as $age
	| $age >= 0 and $age < $days * 86400' >/dev/null || full "main has no build cache that is less than $days days old"

run=$(echo "$ids" | head -n 1)
echo "tested: the tree is that of the head $head, on which CI passed" >&2
echo code=false
echo site=false
echo "summary=No job runs: CI passed on this tree in [run $run]($GITHUB_SERVER_URL/$GITHUB_REPOSITORY/actions/runs/$run), on the head $head of the pull request."
