#!/bin/sh
# Resolve the last completed round of each package once for the whole run.
# An artifact holds the packages of a full round on main. Its run supplies
# the commit. Neither an older run nor a run ahead of HEAD can move a base.
set -eu

advance() {
	while IFS='=' read -r pkg base; do
		case ",$pkgs," in
		,all,|*,"$pkg",*)
			if git merge-base --is-ancestor "$base" "$sha"; then base=$sha; fi ;;
		esac
		printf '%s=%s\n' "$pkg" "$base"
	done
}

bases=$(sed -e '/^#/d' -e '/^[[:space:]]*$/d' internal/sql/mutation/round.txt)
runs=$(gh api "repos/$GH_REPO/actions/artifacts?name=mutation-round&per_page=50" \
  --jq '.artifacts[] | select(.expired | not) | select(.workflow_run.head_branch == "main") | [.workflow_run.head_sha, .workflow_run.id] | @tsv')
while read -r sha id; do
	[ -n "$sha" ] || continue
	git merge-base --is-ancestor "$sha" HEAD 2>/dev/null || continue
	dir="$RUNNER_TEMP/round-$id"
	gh run download "$id" --name mutation-round --dir "$dir"
	pkgs=$(cat "$dir/round")
	# Older whole rounds recorded just the commit.
	if [ "$pkgs" = "$sha" ]; then pkgs=all; fi
	bases=$(printf '%s\n' "$bases" | advance)
done <<RUNS
$runs
RUNS
printf '%s\n' "$bases" | paste -sd, -
