#!/bin/sh
# Tests of tested.sh: pushes to main in a temporary repository, and what GitHub's API says of the head that each merges, as
# answers in files, with the decision for each. A gh that reads the files comes first in PATH, and knows only the
# requests that the script may make. Run it with make test-changes. It prints each case that fails and exits with 1 if any did.

set -u

# SH is the shell that runs tested.sh, such as SH=dash, the sh of the runners of CI.
SH=${SH:-sh}
script=$(cd "$(dirname "$0")" && pwd)/tested.sh
failed=0
count=0

GIT_CONFIG_GLOBAL=/dev/null
GIT_CONFIG_NOSYSTEM=1
export GIT_CONFIG_GLOBAL GIT_CONFIG_NOSYSTEM
dir=$(mktemp -d) || exit 1
trap 'rm -rf "$dir"' EXIT
repo=$dir/repo
g() { git -C "$repo" -c user.name=test -c user.email=test@example.com -c commit.gpgsign=false -c core.hooksPath=/dev/null "$@"; }
die() {
	echo 'tested_test: cannot make the temporary repository' >&2
	exit 1
}

mkdir -p "$repo/docs" "$repo/site" "$dir/bin" || die
g init -q --template= || die
# commit changes the file $1 and prints the commit.
commit() { echo x >>"$repo/$1" && g add -A && g commit -q -m "$1" && g rev-parse HEAD; }
# merge merges $2 and what follows into $1, and prints the merge.
merge() {
	g checkout -q --detach "$1" && shift && g merge -q --no-ff --no-edit "$@" >/dev/null 2>&1 && g rev-parse HEAD
}
start=$(commit a.go) || die
before=$(commit b.go) || die
head=$(commit c.go) || die
merged=$(merge "$before" "$head") || die
# A push of the merge and a commit after it, and one of a commit before the merge.
more=$(commit d.go) || die
g checkout -q --detach "$before" || die
earlier=$(commit e.go) || die
late=$(merge "$earlier" "$head") || die
# A merge that someone changed, so that its tree is not that of the head.
g checkout -q --detach "$merged" || die
echo x >>"$repo/a.go"
g commit -q --amend -a --no-edit || die
changed=$(g rev-parse HEAD) || die
# A head that main has gone past, with a change that main and it have both, so that only the history tells.
g checkout -q --detach "$start" || die
echo x >>"$repo/b.go"
g add -A
g commit -q -m 'b.go too' || die
behind=$(g rev-parse HEAD) || die
stale=$(merge "$before" "$behind") || die
g checkout -q --detach "$before" || die
second=$(commit f.go) || die
octopus=$(merge "$before" "$head" "$second") || die
g checkout -q --detach "$before" || die
docs=$(commit docs/a.md) || die
docsmerged=$(merge "$before" "$docs") || die
g checkout -q --detach "$before" || die
site=$(commit site/index.html) || die
sitemerged=$(merge "$before" "$site") || die

cat >"$dir/bin/gh" <<'GH'
#!/bin/sh
[ "$#" = 2 ] && [ "$1" = api ] || exit 1
case $2 in
"repos/o/r/actions/workflows/ci.yml/runs?head_sha=$FAKEHEAD&per_page=100") cat "$FAKE/runs" ;;
repos/o/r/actions/runs/*/jobs'?per_page=100')
	id=${2#repos/o/r/actions/runs/}
	cat "$FAKE/jobs-${id%%/*}"
	;;
"repos/o/r/commits/$FAKEHEAD/check-runs?per_page=100") cat "$FAKE/checks" ;;
"repos/o/r/commits/$FAKEHEAD/status?per_page=100") cat "$FAKE/statuses" ;;
'repos/o/r/actions/caches?ref=refs/heads/main&key=go-lint-&sort=created_at&direction=desc&per_page=1') cat "$FAKE/caches" ;;
*) exit 1 ;;
esac
GH
chmod +x "$dir/bin/gh" || die

# list prints a list of the API under the name $1, of the items that follow, each as name=conclusion, or name:status for
# one that has not ended.
list() {
	name=$1
	shift
	printf '%s\n' "$@" | jq -R -n --arg name "$name" '[inputs | select(. != "")
		| if test("=") then split("=") | {name: .[0], status: "completed", conclusion: .[1]} else split(":") | {name: .[0], status: .[1], conclusion: null} end]
		| {total_count: length, ($name): .}'
}
# runs gives the head runs of CI, each as id, conclusion, and event, split by /; without a conclusion it has not ended.
runs() {
	printf '%s\n' "$@" | jq -R -n --arg head "$sha" '[inputs | select(. != "") | split("/")
		| {id: (.[0] | tonumber), head_sha: $head, status: (if .[1] == "" then "in_progress" else "completed" end), conclusion: .[1], event: .[2]}]
		| {total_count: length, workflow_runs: .}' >"$dir/fake/runs"
}
# passed says that everything passed on the head $1.
passed() {
	sha=$1
	rm -rf "$dir/fake"
	mkdir "$dir/fake" || die
	runs 1/success/pull_request
	list jobs changes=success lint=success 'test-engine (1)=success' >"$dir/fake/jobs-1"
	list check_runs changes=success lint=success 'test-engine (1)=success' govulncheck=success sqlite-verify=skipped >"$dir/fake/checks"
	echo '{"state":"pending","total_count":0,"statuses":[]}' >"$dir/fake/statuses"
	echo '{"total_count":3,"actions_caches":[{"key":"go-lint-x","created_at":"2026-12-27T10:00:00.123456Z"}]}' >"$dir/fake/caches"
}

# decide checks the decision for a push of $2 onto $before with code=$3, site=$4, and a summary that holds $5, for the case
# named in $1. $6 sets other variables.
decide() {
	count=$((count + 1))
	got=$(cd "$repo" && env PATH="$dir/bin:$PATH" FAKE="$dir/fake" FAKEHEAD="$sha" GITHUB_REPOSITORY=o/r GITHUB_SERVER_URL=https://github.com GITHUB_RUN_ATTEMPT=1 \
		NOW=2026-12-28T10:00:00Z EVENT=push REF=refs/heads/main FORCED=false BEFORE="$before" HEAD="$2" ${6:-} $SH "$script" 2>"$dir/log")
	status=$?
	if [ "$status" != 0 ] || [ "$(printf '%s\n' "$got" | sed '$d')" != "$(printf 'code=%s\nsite=%s' "$3" "$4")" ] ||
		! printf '%s\n' "$got" | sed -n '$p' | grep '^summary=' | grep -qF -- "$5"; then
		failed=$((failed + 1))
		printf 'FAIL %s\n  want: code=%s site=%s, %s\n  got:  %s\n  log:  %s\n' "$1" "$3" "$4" "$5" "$(echo $got)" "$(cat "$dir/log")"
	fi
}

passed "$head"
decide 'the merge of a head whose checks passed' "$merged" false false "CI passed on this tree in [run 1](https://github.com/o/r/actions/runs/1), on the head $head"

# What the push is.
decide 'a pull request' "$merged" true true 'no push' "EVENT=pull_request BASE=$before"
decide 'a push to another branch' "$merged" true true 'no push to main' REF=refs/heads/other
decide 'a push without a ref' "$merged" true true 'no push to main' REF=
decide 'a forced push' "$merged" true true 'forced' FORCED=true
decide 'a push that does not say whether it was forced' "$merged" true true 'forced' FORCED=
decide 'a run that is started again' "$merged" true true 'started again' GITHUB_RUN_ATTEMPT=2
decide 'a run without the number of its attempt' "$merged" true true 'started again' GITHUB_RUN_ATTEMPT=
decide 'a direct push of the head' "$head" true true 'not a merge'
decide 'a push of the merge and a commit after it' "$more" true true 'not a merge'
decide 'a push of a commit and then the merge' "$late" true true 'more than the merge'
decide 'a merge onto a commit that is not the one before the push' "$merged" true true 'more than the merge' "BEFORE=$start"
decide 'a merge of two heads' "$octopus" true true 'not a merge'
decide 'a merge with another tree than its head' "$changed" true true 'another tree'
decide 'a push whose commit is not in the checkout' 1234567890123456789012345678901234567890 true true 'cannot be read'

passed "$behind"
decide 'the merge of a head that was not up to date, with its tree' "$stale" true true 'not up to date'

# Documents alone need no answer of GitHub.
sha=$docs
rm -rf "$dir/fake"
decide 'the merge of a document' "$docsmerged" false false 'Only documents'
decide 'the merge of a page of the site' "$sitemerged" false true 'Only documents or the site'

# What GitHub says of the head.
passed "$head"
runs 1/failure/pull_request
decide 'the run of CI failed' "$merged" true true 'did not succeed'
runs 1/cancelled/pull_request
decide 'the run of CI was cancelled' "$merged" true true 'did not succeed'
runs 1//pull_request
decide 'the run of CI still runs' "$merged" true true 'did not succeed'
runs 2/success/pull_request 1/failure/pull_request
decide 'an earlier run of CI on the head failed' "$merged" true true 'did not succeed'
runs 1/success/push
decide 'the run of CI was of a push' "$merged" true true 'no run on the head'
runs ''
decide 'CI has not run' "$merged" true true 'no run on the head'
passed "$head"
jq '.total_count = 101' "$dir/fake/runs" >"$dir/fake/x" && mv "$dir/fake/x" "$dir/fake/runs"
decide 'more runs than the answer holds' "$merged" true true 'no run on the head'
passed "$head"
jq '.workflow_runs[0].head_sha = "other"' "$dir/fake/runs" >"$dir/fake/x" && mv "$dir/fake/x" "$dir/fake/runs"
decide 'a run on another head' "$merged" true true 'no run on the head'
passed "$head"
runs 2/success/pull_request 1/success/pull_request
decide 'the jobs of one of two runs cannot be read' "$merged" true true 'jobs of run 2 cannot be read'
list jobs changes=success lint=success >"$dir/fake/jobs-2"
decide 'two runs passed' "$merged" false false '[run 2]'

for conclusion in lint=failure lint=cancelled lint=skipped lint=timed_out lint=neutral lint:queued lint:in_progress; do
	passed "$head"
	list jobs changes=success "$conclusion" >"$dir/fake/jobs-1"
	decide "a job of CI is $conclusion" "$merged" true true 'a job of run 1 did not succeed'
done
passed "$head"
list jobs changes=success >"$dir/fake/jobs-1"
decide 'a run of one job' "$merged" true true 'a job of run 1 did not succeed'
list jobs lint=success test=success >"$dir/fake/jobs-1"
decide 'a run without the job changes' "$merged" true true 'a job of run 1 did not succeed'
list jobs changes=success lint=success | jq '.total_count = 101' >"$dir/fake/jobs-1"
decide 'more jobs than the answer holds' "$merged" true true 'a job of run 1 did not succeed'

for conclusion in govulncheck=failure govulncheck=cancelled govulncheck=action_required govulncheck:in_progress; do
	passed "$head"
	list check_runs changes=success "$conclusion" >"$dir/fake/checks"
	decide "another check is $conclusion" "$merged" true true 'a check on the head'
done
passed "$head"
list check_runs '' >"$dir/fake/checks"
decide 'no check' "$merged" true true 'a check on the head'
list check_runs changes=success | jq '.total_count = 101' >"$dir/fake/checks"
decide 'more checks than the answer holds' "$merged" true true 'a check on the head'

for state in success failure pending error; do
	passed "$head"
	echo "{\"total_count\":1,\"statuses\":[{\"context\":\"premerge\",\"state\":\"$state\"}]}" >"$dir/fake/statuses"
	if [ "$state" = success ]; then
		decide 'a status is a success' "$merged" false false 'CI passed'
	else
		decide "a status is $state" "$merged" true true 'a status of the head'
	fi
done

cache() { echo "{\"actions_caches\":[{\"created_at\":\"$1\"}]}" >"$dir/fake/caches"; }
passed "$head"
cache 2026-12-21T10:00:01Z
decide 'a cache of nearly 7 days' "$merged" false false 'CI passed'
cache 2026-12-21T10:00:00Z
decide 'a cache of 7 days' "$merged" true true 'no build cache'
cache 2026-12-29T10:00:00Z
decide 'a cache of tomorrow' "$merged" true true 'no build cache'
echo '{"total_count":0,"actions_caches":[]}' >"$dir/fake/caches"
decide 'no cache' "$merged" true true 'no build cache'

for file in runs jobs-1 checks statuses caches; do
	for answer in 'not JSON' '{}' '[]' ''; do
		passed "$head"
		printf '%s' "$answer" >"$dir/fake/$file"
		decide "the answer for $file is '$answer'" "$merged" true true 'code changed'
	done
	rm "$dir/fake/$file"
	decide "no answer for $file" "$merged" true true 'code changed'
done

if [ "$failed" != 0 ]; then
	echo "tested_test: $failed of $count cases failed"
	exit 1
fi
echo "tested_test: all $count cases passed"
