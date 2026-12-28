#!/bin/sh
# profiles.sh decides which planted bugs the workflow Premerge runs at the size of a night, for the change from
# the commit BASE to the commit HEAD, which is checked out. It prints lines for $GITHUB_OUTPUT:
#
#	profiles=...: the profiles of stmttest.Profiles whose planted bugs of the engine run, joined by commas,
#	or all, or none.
#	share=...: the most bugs of a share of a shard, S4QL_BUG_SHARE of TestSimulation_plantedBugs.
#	engine=[1,2,...]: the shards of the planted bugs of the engine, and [] for none.
#	core=[1,2,...]: the shards of the planted bugs of the core, and [] for none.
#	summary=...: the decision and its reasons, in Markdown.
#
# Usage: sh profiles.sh BASE HEAD WANTED, where WANTED is all, none, auto or nothing for the rule below, or names
# of profiles and core, joined by commas. An unknown name fails, and so does anything here that cannot be read.
#
# The rule. A profile is chosen if one of these holds:
#
#   - Bug: a planted bug of the profile stands in a function of internal/engine, outside its tests, that the
#     change touches; or it is named on a line of bugs.go, export_test.go, or simulation_test.go that changes; or its
#     entry in TestSimulation_plantedBugs changes. So what a bug breaks, how it is planted, and what must
#     find it each choose its profile.
#   - Generator: the definition of the profile in stmttest/profile.go changes, or the file that says that it
#     "draws the calls of [Profile.X]", with X set in the definition, but for sequence.go, which says so of
#     most, or a file of the list in owners below, for the models that judge the statements of a profile and for the
#     older generators.
#   - Counts: a row of the profile changes in testdata/reached/TestSimulation.tsv, so its seeds run other
#     statements, or run them with another outcome, whichever shared file is the reason.
#
# The planted bugs of the core run if a file of internal/core, internal/sim, internal/store, internal/format,
# internal/s4qlpb, or internal/sqlite changes, but for a Markdown file and the cross-checks.
#
# Other changes choose nothing, such as one of internal/expr that no count shows, and the summary names those files of
# the engine and of the SQL front end. They are no gap of a check that runs elsewhere: CI runs every planted bug
# on up to 100 seeds on each change, Premerge runs the generated checks of every profile whatever is chosen, and the night
# runs every bug at this size. WANTED adds to the rule what someone knows of a change and this does not.
#
# The tests are in profiles_test.sh; run make test-changes.

set -u

sim=internal/engine/simulation_test.go
stmttest=internal/sql/stmt/stmttest
counts=internal/engine/testdata/reached/TestSimulation.tsv

fail() {
	echo "profiles: $1" >&2
	exit 1
}

base=${1:-}
head=${2:-}
wanted=${3:-auto}
git cat-file -e "$base^{commit}" 2>/dev/null || fail "the base '$base' is not a commit in the checkout"
git cat-file -e "$head^{commit}" 2>/dev/null || fail "the head '$head' is not a commit in the checkout"
tmp=$(mktemp -d) || exit 1
trap 'rm -rf "$tmp"' EXIT

# definitions reads profile.go, and prints for each profile its Go name, its name, and its definition on one line,
# split by tabs.
definitions() {
	awk '
		/^\t[A-Z][A-Za-z0-9]* += &Profile\{Name: "/ { go = $1; name = $0; sub(/^[^"]*"/, "", name); sub(/".*/, "", name); text = "" }
		go != "" && !/^\t*\/\// { gsub(/\t/, " "); text = text $0 }
		go != "" && /}$/ { print go "\t" name "\t" text; go = "" }'
}

# entries reads simulation_test.go, and prints for each planted bug the Go name of its profile, its name without
# the profile, its workload, and its entry on one line, split by tabs. It fails if an entry has another form.
entries() {
	awk '
		function flush() { if (text != "") print key "\t" text; text = "" }
		/^\tbugs := \[\]struct \{$/ { table = 1; next }
		table && /^\t}$/ { flush(); table = 0; done = 1 }
		!table || /^\t*\/\// { next }
		/^\t}{$/ { rows = 1; next }
		!rows { next }
		/^\t\t\{/ {
			flush()
			if (!match($0, /^\t\t\{"[A-Za-z0-9 ]+", &?[A-Za-z]+, "[a-z]+", stmttest\.[A-Za-z0-9]+,/)) { print "profiles: not an entry of a planted bug: " $0 > "/dev/stderr"; bad = 1; exit }
			split(substr($0, RSTART, RLENGTH), part, /", |, "|, |,$/)
			name = part[1]; sub(/^.*"/, "", name); sub(/ of .*/, "", name)
			profile = part[4]; sub(/^stmttest\./, "", profile)
			workload = part[2]; sub(/^&/, "", workload); key = profile "\t" name "\t" workload
		}
		{ gsub(/\t/, " "); text = text $0 }
		END { if (bad || !done) exit 1 }'
}

# at prints the file $2 as it is in the commit $1, and nothing if it has none.
at() { git show "$1:$2" 2>/dev/null; }

# touched prints the lines that git diff with the options before -- gives for the paths, without its headers.
touched() { git diff --no-renames "$@" | sed -n '/^[-+ ]/{/^+++ /d;/^--- /d;p;}'; }

# drawn prints the fields of a profile whose calls the file of stmttest draws.
drawn() {
	[ "$1" = $stmttest/sequence.go ] || at "$head" "$1" | sed -n 's/.*draws the calls of \[Profile\.\([A-Za-z0-9]*\)\].*/\1/p'
}

# owners prints the Go names of the profiles that the file of stmttest is of.
owners() {
	case ${1#"$stmttest"/} in
	addcolumnmodel.go) echo AddColumns ;;
	aggregates.go | groups.go | spool.go) echo Aggregates ;;
	arithmetic.go) echo Arithmetic ;;
	bodyjoinmodel.go) echo BodyJoins ;;
	bodymodel.go) echo CTE BodyAnswers ;;
	chains.go) echo Joins3 ;;
	choices.go) echo Conditional ;;
	compoundmodel.go) echo Union UnionOrder ;;
	computed.go) echo Computed ;;
	correlatedmodel.go) echo CorrelatedSubqueries ;;
	countdistinctmodel.go) echo CountDistinct ;;
	distinctmodel.go) echo Distinct ;;
	dropcolumnmodel.go) echo DropColumns ;;
	foreignkeys.go) echo ForeignKeys KeyUpdates ;;
	functions.go) echo TextFns ;;
	insertrows.go) echo Inserts ;;
	insertselectmodel.go) echo InsertSelect InsertOrder ;;
	insubquerymodel.go) echo InSubquery ;;
	joinmodel.go) echo Joins Joins3 ;;
	jsonrule.go) echo JSON ;;
	likemodel.go) echo Like ;;
	limitmodel.go) echo LimitText UniqueOrder ;;
	lookups.go) echo InLookups ;;
	ormodel.go) echo Or ;;
	renamemodel.go) echo AlterRename ;;
	returningmodel.go) echo ReturningExprs ;;
	selectlist.go) echo SelectList ;;
	several.go) echo Several ;;
	text.go) echo TextFunctions ;;
	typed.go) echo Params ;;
	unionjoins.go) echo UnionOrder ;;
	upsert.go) echo Upserts ;;
	valuesmodel.go) echo ValuesExprs ;;
	windowmodel.go) echo Windows ;;
	esac
}

at "$head" $stmttest/profile.go | definitions >"$tmp/definitions"
at "$head" $sim | entries >"$tmp/entries" || fail "the planted bugs of $sim cannot be read"
[ -s "$tmp/definitions" ] && [ -s "$tmp/entries" ] || fail 'the tree has no profiles or no planted bugs'

# The mode owners is for the tests, which check that each file and each profile of the list exists.
if [ "$wanted" = owners ]; then
	git ls-files "$stmttest/*.go" | while read -r file; do
		for go in $(owners "$file"); do echo "$file $go"; done
	done
	exit 0
fi

# choose the profile with the Go name $1 for the reason $2.
choose() {
	name=$(awk -F '\t' -v go="$1" '$1 == go { print $2 }' "$tmp/definitions")
	# A profile that the change takes away has no bugs left to run.
	[ -z "$name" ] || printf '%s\t%s\n' "$name" "$2" >>"$tmp/chosen"
}

core=false
: >"$tmp/chosen"
: >"$tmp/unnamed"
case $wanted in
auto | '')
	git diff --no-renames --name-only "$base" "$head" >"$tmp/files" || fail 'git diff failed'

	# The bugs: every word after a dot in a function of the engine that changes, and every word on a changed line of
	# the files that name the bugs.
	{
		touched -W "$base" "$head" -- 'internal/engine/*.go' ':!internal/engine/*_test.go' ':!internal/engine/bugs.go' | grep -oE '\.[a-z][A-Za-z0-9]*' | cut -c 2-
		touched -U0 "$base" "$head" -- internal/engine/bugs.go internal/engine/export_test.go | grep -oE '[a-z][A-Za-z0-9]*'
		touched -U0 "$base" "$head" -- $sim | grep -oE '"[a-z][A-Za-z0-9]*"' | tr -d '"'
	} | sort -u >"$tmp/words"
	at "$base" $sim >"$tmp/oldsim"
	if [ -s "$tmp/oldsim" ]; then
		entries <"$tmp/oldsim" >"$tmp/oldentries" || fail "the planted bugs of $sim before the change cannot be read"
	else
		: >"$tmp/oldentries"
	fi
	{
		awk -F '\t' 'NR == FNR { word[$1] = 1; next } $2 in word { print $1 }' "$tmp/words" "$tmp/entries"
		cat "$tmp/entries" "$tmp/oldentries" | sort | uniq -u | cut -f 1
	} | sort -u >"$tmp/bugs"
	while read -r go; do choose "$go" bug; done <"$tmp/bugs"

	# The generators.
	at "$base" $stmttest/profile.go | definitions | cat - "$tmp/definitions" | sort | uniq -u | cut -f 1 | sort -u >"$tmp/changed"
	while read -r go; do choose "$go" generator; done <"$tmp/changed"
	while read -r file; do
		case $file in
		*_test.go) continue ;;
		"$stmttest"/*.go) ;;
		*) continue ;;
		esac
		for go in $(owners "$file"); do choose "$go" generator; done
		for field in $(drawn "$file"); do
			for go in $(awk -F '\t' -v field="$field" '$3 ~ "[ {]" field ": true" { print $1 }' "$tmp/definitions"); do choose "$go" generator; done
		done
	done <"$tmp/files"

	# The counts: a row is an environment and a profile, what it reached, the least number, and the kind.
	touched -U0 "$base" "$head" -- $counts | sed -n 's|^[-+][a-z]*/\([a-z0-9]*\)	.*|\1|p' | sort -u | while read -r name; do
		go=$(awk -F '\t' -v name="$name" '$2 == name { print $1 }' "$tmp/definitions")
		[ -z "$go" ] || choose "$go" counts
	done

	while read -r file; do
		case $file in
		*.md | internal/sqlite/crosscheck/* | internal/sql/mutation/*) ;;
		internal/core/* | internal/sim/* | internal/store/* | internal/format/* | internal/s4qlpb/* | internal/sqlite/*) core=true ;;
		*_test.go | */testdata/*) ;;
		internal/engine/bugs.go | $stmttest/profile.go) ;;
		internal/engine/*.go)
			touched -W "$base" "$head" -- "$file" | grep -oE '\.[a-z][A-Za-z0-9]*' | cut -c 2- | sort -u >"$tmp/words"
			awk -F '\t' 'NR == FNR { word[$1] = 1; next } $2 in word { found = 1 } END { exit !found }' "$tmp/words" "$tmp/entries" || echo "$file" >>"$tmp/unnamed"
			;;
		"$stmttest"/*.go) [ -n "$(owners "$file")$(drawn "$file")" ] || echo "$file" >>"$tmp/unnamed" ;;
		internal/sql/*.go | internal/expr/*.go | internal/jsondoc/*.go) echo "$file" >>"$tmp/unnamed" ;;
		esac
	done <"$tmp/files"
	;;
all)
	core=true
	cut -f 1 "$tmp/entries" | sort -u >"$tmp/bugs"
	while read -r go; do choose "$go" asked; done <"$tmp/bugs"
	;;
none) ;;
*)
	for name in $(echo "$wanted" | tr ',' ' '); do
		if [ "$name" = core ]; then
			core=true
			continue
		fi
		go=$(awk -F '\t' -v name="$name" '$2 == name { print $1 }' "$tmp/definitions")
		[ -n "$go" ] || fail "no profile has the name '$name'"
		choose "$go" asked
	done
	;;
esac

# The shares of the bugs of a profile and workload, as nightShares of the test gives them out: with at most the given
# number of bugs in each. A shard for each share is the most that there can be, as one without a bug fails. The test
# also splits the bugs of a workload whose controls differ, as those of forward do, and then a shard has two shares.
shares() {
	cut -f 1 "$tmp/chosen" | sort -u >"$tmp/names"
	awk -F '\t' -v most="$1" '
		FILENAME == ARGV[1] { chosen[$1] = 1; next }
		FILENAME == ARGV[2] { name[$1] = $2; next }
		name[$1] in chosen { n[$1 "/" $3]++ }
		END { for (cell in n) total += int((n[cell] + most - 1) / most); print total + 0 }' "$tmp/names" "$tmp/definitions" "$tmp/entries"
}

# matrix prints the numbers from 1 to $1 as a list in JSON.
matrix() { awk -v n="$1" 'BEGIN { printf "["; for (i = 1; i <= n; i++) printf "%s%d", (i > 1 ? "," : ""), i; print "]" }'; }

# A bug, and the control of a share, runs its 1,000 seeds on one core, in 4 to 20 minutes, and a runner has four. So a share
# of 3 bugs ends with its slowest one. Past the 60 jobs that the account runs at once, more jobs end no sooner and cost more, so a share
# then has 7, and there are at most 100 shards. See docs/todo/ci.md.
share=3
shards=$(shares $share)
if [ "$shards" -gt 60 ]; then
	share=7
	shards=$(shares $share)
	[ "$shards" -le 100 ] || shards=100
fi
coreshards=0
[ "$core" = false ] || coreshards=12

profiles=$(paste -s -d , "$tmp/names")
[ -n "$profiles" ] || profiles=none
[ "$wanted" != all ] || profiles=all
bugs=$(awk -F '\t' 'FILENAME == ARGV[1] { chosen[$1] = 1; next } FILENAME == ARGV[2] { name[$1] = $2; next } name[$1] in chosen { n++ } END { print n + 0 }' "$tmp/names" "$tmp/definitions" "$tmp/entries")
why=$(sort -u "$tmp/chosen" | awk -F '\t' '{ if ($1 != last) printf "%s%s (%s", (last == "" ? "" : "), "), $1, $2; else printf ", %s", $2; last = $1 } END { if (last != "") printf ")" }')
[ "$wanted" != all ] || why='every profile'
summary="Planted bugs of the engine: $bugs in $shards shards${why:+, of $why}. Those of the core: $([ "$core" = true ] && echo "all, in $coreshards shards" || echo none)."
[ ! -s "$tmp/unnamed" ] || summary="$summary These files choose no profile: $(sed 's/.*/`&`/' "$tmp/unnamed" | paste -s -d , - | sed 's/,/, /g')."

echo "profiles=$profiles"
echo "share=$share"
echo "engine=$(matrix "$shards")"
echo "core=$(matrix "$coreshards")"
echo "summary=$summary"
