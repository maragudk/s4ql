#!/bin/sh
# profiles.sh decides which planted bugs the workflow Premerge runs at the size of a night, for the change from
# the commit BASE to the commit HEAD, which is checked out. It prints lines for $GITHUB_OUTPUT:
#
#	profiles=...: the profiles of stmttest.Profiles whose planted bugs of the engine run, joined by commas,
#	or all, or none.
#	engine=[1,2,...]: the shards of the planted bugs of the engine, and [] for none. Their number follows from what
#	the bugs took, in the column night of testdata/costs.tsv, so that each shard ends in about the same time.
#	core=[1,2,...]: the shards of the planted bugs of the core, and [] for none.
#	summary=...: the decision and its reasons, in Markdown.
#
# Usage: sh profiles.sh BASE HEAD WANTED, where WANTED is all, none, auto or nothing for the rule below, or names
# joined by commas: of profiles, core, and auto. Names replace the rule, and auto among them adds it. An unknown or
# empty name fails, and so does anything here that cannot be read.
#
# The rule. A profile is chosen if one of these holds:
#
#   - Bug: one of its planted bugs is in what the change touches. That is a function outside the tests that asks for
#     the bug, or for the fault of internal/expr that it stands for, or that calls a function of bugs.go or a method of
#     the engine's bugs that does, by its name; a function of bugs.go that has it; a changed line of bugs.go, export_test.go, or simulation_test.go that names it;
#     or its entry in TestSimulation_plantedBugs. A changed line of simulation_test.go may also compare
#     the profile of a bug with it.
#   - Generator: the definition of the profile in stmttest/profile.go changes, or the file that says that it
#     "draws the calls of [Profile.X]", with X set in the definition, but for sequence.go, which says so of
#     most, or a file of the list in owners below, for the models that judge the statements of a profile and for the
#     older generators.
#   - Counts: a file of the counts of the profile changes in testdata/reached/TestSimulation, so its seeds run
#     other statements, or run them with another outcome, whichever shared file is the reason. A file that is
#     new is of an environment that did not run the profile before, or of a new profile, which the definition
#     chooses.
#
# The planted bugs of the core run if a file of internal/core, internal/sim, internal/store, internal/format,
# internal/host, internal/s4qlpb, or internal/sqlite changes, but for a Markdown file and the cross-checks.
#
# The summary names each changed file of the engine, the SQL front end, and the generator that chooses nothing, such as
# one of internal/expr that no count shows, but of the tests only those that plant and judge the bugs. These files are
# no gap of a check that runs elsewhere: CI runs every planted bug on fewer seeds on each change, Premerge runs the
# generated checks of every profile whatever is chosen, and the night runs every bug at this size.
#
# The tests are in profiles_test.sh; run make test-changes.

set -u

sim=internal/engine/simulation_test.go
faults=internal/engine/bugs.go
stmttest=internal/sql/stmt/stmttest

# fail ends the script with the message $1. In a pipeline it ends that part alone, so it leaves a file, for which the
# script looks before it prints a decision.
tmp=
fail() {
	echo "profiles: $1" >&2
	[ -z "$tmp" ] || : >"$tmp/failed"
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
at() {
	[ -n "$(git ls-tree "$1" -- "$2")" ] || return 0
	git show "$1:$2" || fail "$2 cannot be read in $1"
}

# touched prints the changed lines of the file $1, and with $2=-W the functions that they are in, without the headers.
touched() {
	git diff --no-renames "${2:--U0}" "$base" "$head" -- "$1" >"$tmp/diff" || fail "the change of $1 cannot be read"
	sed -n '/^[-+ ]/{/^+++ /d;/^--- /d;p;}' "$tmp/diff"
}

# drawn prints the fields of a profile whose calls the file of stmttest draws, before or after the change.
drawn() {
	[ "$1" != $stmttest/sequence.go ] || return 0
	{ at "$base" "$1" && at "$head" "$1"; } | sed -n 's/.*draws the calls of \[Profile\.\([A-Za-z0-9]*\)\].*/\1/p' | sort -u
}

# drawers prints the Go names of the profiles of a generator: those of owners, and those that set a field of drawn.
drawers() {
	owners "$1" | tr ' ' '\n'
	for field in $(drawn "$1"); do
		awk -F '\t' -v field="$field" '$3 ~ "[ {]" field ": true" { print $1 }' "$tmp/definitions"
	done
}

# aliases reads the files of the engine that define its bugs, and prints what else asks for a bug: "name(" for a
# function or a method of the bugs that does, and "FaultX" for a fault of internal/expr that the bug stands for, each
# with the name of the bug. The method fault, which gives all of these faults, is none of its own.
aliases() {
	awk '
		/^func / { method = $0; if (method ~ /^func \([a-z]+ \*?([a-z]+B|b)ugs\) /) sub(/^func \([^)]*\) /, "", method); else sub(/^func /, "", method); if (!match(method, /^[A-Za-z][A-Za-z0-9]*[[(]/)) method = ""; method = substr(method, 1, RLENGTH - 1) }
		/^}/ { method = "" }
		{
			rest = $0
			while (match(rest, /\.[a-z][A-Za-z0-9]*/)) {
				last = substr(rest, RSTART + 1, RLENGTH - 1)
				rest = substr(rest, RSTART + RLENGTH)
				if (method != "" && method != "fault") print method "(\t" last
			}
			if (match($0, /return expr\.Fault[A-Za-z0-9]+/)) print substr($0, RSTART + 12, RLENGTH - 12) "\t" last
		}'
}

# within reads bugs.go as it is on one side of the change, + or -, and prints the names in the functions that the
# change touches. Of the method fault and of what is in no function, touched has the changed lines.
within() {
	git diff --no-renames -U0 "$base" "$head" -- $faults >"$tmp/diff" || fail "the change of $faults cannot be read"
	awk -v side="$1" '
		FILENAME == ARGV[1] {
			if ($1 != "@@") next
			n = split(side == "+" ? $3 : $2, at, ",")
			first = substr(at[1], 2) + 0
			count = n > 1 ? at[2] : 1
			for (i = first; i < first + (count > 1 ? count : 1); i++) changed[i] = 1
			next
		}
		/^func / { body = ""; hit = 0; open = $0 !~ /\) fault\(/ }
		open { body = body "\n" $0; if (FNR in changed) hit = 1 }
		/^}/ { if (open && hit) print body; open = 0 }' "$tmp/diff" "$2"
}

# bugs prints the Go names of the profiles that have a planted bug in what the change does to the file.
bugs() {
	case $1 in
	$faults)
		at "$base" $faults >"$tmp/old"
		at "$head" $faults >"$tmp/new"
		{ touched "$1" | grep -oE '[A-Za-z][A-Za-z0-9]*'; { within - "$tmp/old"; within + "$tmp/new"; } | grep -oE '\.[a-z][A-Za-z0-9]*' | cut -c 2-; }
		;;
	internal/engine/export_test.go) touched "$1" | grep -oE '[a-z][A-Za-z0-9]*' ;;
	"$sim") touched "$1" | grep -oE '"[a-z][A-Za-z0-9]*"|profile [!=]= stmttest\.[A-Z][A-Za-z0-9]*' | sed 's/.* //; s/"//g' ;;
	*_test.go) ;;
	*)
		touched "$1" -W >"$tmp/lines"
		grep -oE 'Fault[A-Z][A-Za-z0-9]*' "$tmp/lines"
		# The name alone tells a call, so one of another method of that name counts too.
		case $1 in internal/engine/*) grep -oE '[A-Za-z][A-Za-z0-9]*\(' "$tmp/lines" ;; esac
		grep -oE '\.[a-z][A-Za-z0-9]*' "$tmp/lines" | cut -c 2-
		;;
	esac | sort -u >"$tmp/words"
	awk -F '\t' '
		FILENAME == ARGV[1] { word[$1] = 1; next }
		FILENAME == ARGV[2] { if ($1 in word) word[$2] = 1; next }
		$2 in word || "stmttest." $1 in word { print $1 }' "$tmp/words" "$tmp/aliases" "$tmp/entries" | sort -u
}

# owners prints the Go names of the profiles that the file of stmttest is of.
owners() {
	case ${1#"$stmttest"/} in
	addcolumnmodel.go) echo AddColumns ;;
	aggregates.go | groups.go | spool.go) echo Aggregates ;;
	arithmetic.go) echo Arithmetic ;;
	bodyjoinmodel.go) echo BodyJoins ;;
	accesses.go) echo Accesses ;;
	bodymodel.go) echo CTE BodyAnswers ;;
	chains.go) echo Joins3 ;;
	choices.go) echo Conditional ;;
	compoundmodel.go) echo Union UnionOrder ;;
	computed.go) echo Computed ;;
	correlatedmodel.go) echo CorrelatedSubqueries ;;
	countdistinctmodel.go) echo CountDistinct ;;
	crossed.go) echo Crossed ;;
	distinctmodel.go) echo Distinct ;;
	dropcolumnmodel.go) echo DropColumns ;;
	foreignkeys.go) echo ForeignKeys KeyUpdates ;;
	functions.go) echo TextFns ;;
	insertrows.go) echo Inserts ;;
	insertselectmodel.go) echo InsertSelect InsertOrder ;;
	insubquerymodel.go) echo InSubquery ;;
	joinmodel.go | joins.go) echo Joins Joins3 ;;
	jsonrule.go) echo JSON ;;
	keys.go) echo Keys InLookups Accesses ;;
	likemodel.go) echo Like ;;
	limitmodel.go) echo LimitText UniqueOrder ;;
	lookups.go) echo InLookups Accesses ;;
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
git grep -lE '^func \([a-z]+ \*?([a-z]+B|b)ugs\) ' "$head" -- internal/engine/ ':!*_test.go' | cut -d : -f 2 >"$tmp/methods"
grep -qxF $faults "$tmp/methods" || fail "$faults has no method of the bugs"
while read -r file; do at "$head" "$file"; done <"$tmp/methods" | aliases >"$tmp/aliases"
[ -s "$tmp/definitions" ] && [ -s "$tmp/entries" ] || fail 'the tree has no profiles or no planted bugs'

# The mode owners is for the tests, which check that each file and each profile of the list exists, and that each field
# that a file says it draws is of a profile or the file is in the list.
if [ "$wanted" = owners ]; then
	git ls-files "$stmttest/*.go" | while read -r file; do
		for go in $(owners "$file"); do echo "$file $go"; done
		[ -z "$(drawn "$file")" ] || [ -n "$(drawers "$file")" ] || echo "$file nothing"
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

# rule chooses by the rule at the top.
rule() {
	git diff --no-renames --name-only "$base" "$head" >"$tmp/files" || fail 'git diff failed'

	# The entries of the planted bugs, and the definitions of the profiles.
	: >"$tmp/oldentries"
	at "$base" $sim >"$tmp/old"
	[ ! -s "$tmp/old" ] || entries <"$tmp/old" >"$tmp/oldentries" || fail "the planted bugs of $sim before the change cannot be read"
	sort "$tmp/entries" "$tmp/oldentries" | uniq -u | cut -f 1 | sort -u >"$tmp/listed"
	while read -r go; do choose "$go" bug; done <"$tmp/listed"
	at "$base" $stmttest/profile.go | definitions | sort - "$tmp/definitions" | uniq -u | cut -f 1 | sort -u >"$tmp/defined"
	while read -r go; do choose "$go" generator; done <"$tmp/defined"

	# The counts: a file for each environment and profile, such as hammer/json.tsv.
	git diff --no-renames --name-only --diff-filter=M "$base" "$head" -- internal/engine/testdata/reached/TestSimulation >"$tmp/counts" || fail 'git diff failed'
	sed -n 's|.*/\([a-z0-9]*\)\.tsv$|\1|p' "$tmp/counts" | sort -u >"$tmp/changed"
	while read -r name; do
		go=$(awk -F '\t' -v name="$name" '$2 == name { print $1 }' "$tmp/definitions")
		[ -z "$go" ] || choose "$go" counts
	done <"$tmp/changed"

	while read -r file; do
		reason=bug
		case $file in
		*.md | internal/sqlite/crosscheck/* | internal/sql/mutation/* | $stmttest/*_test.go) continue ;;
		$stmttest/profile.go) cp "$tmp/defined" "$tmp/found" ;;
		$stmttest/*.go)
			drawers "$file" >"$tmp/found"
			reason=generator
			;;
		internal/*.go) bugs "$file" >"$tmp/found" || exit 1 ;;
		internal/*) : >"$tmp/found" ;;
		*) continue ;;
		esac
		while read -r go; do choose "$go" $reason; done <"$tmp/found"
		case $file in
		internal/core/* | internal/sim/* | internal/store/* | internal/format/* | internal/host/* | internal/s4qlpb/* | internal/sqlite/*) core=true ;;
		"$sim") [ -s "$tmp/found" ] || [ -s "$tmp/listed" ] || echo "$file" >>"$tmp/unnamed" ;;
		internal/engine/export_test.go | internal/engine/oracle_test.go) [ -s "$tmp/found" ] || echo "$file" >>"$tmp/unnamed" ;;
		*_test.go) ;;
		internal/engine/*.go | internal/sql/*.go | internal/expr/*.go | internal/jsondoc/*.go) [ -s "$tmp/found" ] || echo "$file" >>"$tmp/unnamed" ;;
		esac
	done <"$tmp/files"
}

case $wanted in
all)
	core=true
	cut -f 1 "$tmp/entries" | sort -u >"$tmp/changed"
	while read -r go; do choose "$go" asked; done <"$tmp/changed"
	;;
none) ;;
*)
	case ,$wanted, in
	*,,* | *' '*) [ -z "$wanted" ] || fail "'$wanted' has an empty name or a space" ;;
	esac
	for name in $(echo "${wanted:-auto}" | tr ',' ' '); do
		case $name in
		auto) rule ;;
		core) core=true ;;
		*)
			go=$(awk -F '\t' -v name="$name" '$2 == name { print $1 }' "$tmp/definitions")
			[ -n "$go" ] || fail "no profile has the name '$name'"
			choose "$go" asked
			;;
		esac
	done
	;;
esac

# shards prints the number of shards for the planted bugs in $tmp/run, a line for each with its workload and profile, a tab,
# and its name, by what each took in the night by the file of costs $1. A bug, or a control, runs its seeds on the four
# cores of a runner, beside those of the others. So a shard with bugs of 2,700 s ends in about 12 minutes, and on a slow
# runner in under 20. Each workload and profile has a control, which counts as the mean of its bugs, once for each
# shard that it needs; those of the core, with no workload here, have theirs in their own time. A bug without a number counts as 600 s. There are no more shards than bugs, as one without a bug fails, and no more than 150: a matrix has 256 at most, and the
# account runs 60 jobs at once. See docs/todo/ci.md.
shards() {
	at "$head" "$1" | awk -F '\t' '
		FILENAME == ARGV[1] {
			if ($1 == "name") { for (i = 1; i <= NF; i++) if ($i == "night") night = i }
			else if (sub(/^TestSimulation_plantedBugs\//, "", $1) && $night != "-") took[$1] = $night
			next
		}
		{ seconds = $2 in took ? took[$2] : 600; bugs++; n[$1]++; sum[$1] += seconds }
		END {
			for (cell in n) {
				total += sum[cell]
				if (cell == "") continue
				control = sum[cell] / n[cell]
				room = control < 1350 ? 2700 - control : 1350
				parts = int(sum[cell] / room); if (parts < sum[cell] / room) parts++
				total += control * (parts < n[cell] ? parts : n[cell])
			}
			shards = int(total / 2700); if (shards < total / 2700) shards++
			if (shards > 150) shards = 150
			if (shards < 1) shards = 1
			print (shards < bugs ? shards : bugs) + 0
		}' - "$tmp/run"
}

# matrix prints the numbers from 1 to $1 as a list in JSON.
matrix() { awk -v n="$1" 'BEGIN { printf "["; for (i = 1; i <= n; i++) printf "%s%d", (i > 1 ? "," : ""), i; print "]" }'; }

cut -f 1 "$tmp/chosen" | sort -u >"$tmp/names"
awk -F '\t' '
	FILENAME == ARGV[1] { chosen[$1] = 1; next }
	FILENAME == ARGV[2] { name[$1] = $2; next }
	name[$1] in chosen { bug = $4; sub(/^[^"]*"/, "", bug); sub(/".*/, "", bug); gsub(/ /, "_", bug); print $1 "/" $3 "\t" bug }' "$tmp/names" "$tmp/definitions" "$tmp/entries" >"$tmp/run"
bugs=$(awk 'END { print NR }' "$tmp/run")
shards=$(shards internal/engine/testdata/costs.tsv)
coreshards=0
if [ "$core" = true ]; then
	at "$head" internal/core/testdata/costs.tsv | awk -F '\t' 'sub(/^TestSimulation_plantedBugs\//, "", $1) { print "\t" $1 }' >"$tmp/run"
	coreshards=$(shards internal/core/testdata/costs.tsv)
	[ "$coreshards" != 0 ] || fail 'the tree has no costs of the planted bugs of the core'
fi

profiles=$(paste -s -d , "$tmp/names")
[ -n "$profiles" ] || profiles=none
[ "$wanted" != all ] || profiles=all
why=$(sort -u "$tmp/chosen" | awk -F '\t' '{ if ($1 != last) printf "%s%s (%s", (last == "" ? "" : "), "), $1, $2; else printf ", %s", $2; last = $1 } END { if (last != "") printf ")" }')
[ "$wanted" != all ] || why='every profile'
summary="Planted bugs of the engine: $bugs in $shards shards${why:+, of $why}. Those of the core: $([ "$core" = true ] && echo "all, in $coreshards shards" || echo none)."
[ ! -s "$tmp/unnamed" ] || summary="$summary These files choose no profile: $(sed 's/.*/`&`/' "$tmp/unnamed" | paste -s -d , - | sed 's/,/, /g')."

[ ! -e "$tmp/failed" ] || exit 1
echo "profiles=$profiles"
echo "engine=$(matrix "$shards")"
echo "core=$(matrix "$coreshards")"
echo "summary=$summary"
