#!/bin/sh
# Tests of profiles.sh: changes in a temporary repository with a few profiles and planted bugs, and what is chosen for each.
# Then the list of files and profiles in the script against this repository. Run it with make test-changes. It prints
# each case that fails and exits with 1 if any did.

set -u

# SH is the shell that runs profiles.sh, such as SH=dash, the sh of the runners of CI.
SH=${SH:-sh}
here=$(cd "$(dirname "$0")" && pwd)
script=$here/profiles.sh
failed=0
count=0

fail() {
	failed=$((failed + 1))
	printf 'FAIL %s\n  want: %s\n  got:  %s\n' "$1" "$2" "$3"
}

# The list in the script: every file and every profile that it names exists. The files of the arms of owners that do not
# exist would be missing from the output of the mode, which lists the files of the tree.
count=$((count + 2))
root=$(cd "$here/../.." && pwd)
listed=$(cd "$root" && $SH "$script" HEAD HEAD owners) || fail 'the mode owners' 'an answer' 'a failure'
stmttest=internal/sql/stmt/stmttest
arms=$(sed -n '/^owners() {$/,/^}$/p' "$script" | sed -n 's/^	\([a-z0-9_.| ]*\)) echo .*/\1/p' | tr -d ' ' | tr '|' '\n' | sort -u)
got=$(printf '%s\n' "$listed" | sed "s|^$stmttest/||; s/ .*//" | sort -u)
[ -n "$arms" ] && [ "$arms" = "$got" ] || fail 'the files of the list exist' "$arms" "$got"
unknown=$(printf '%s\n' "$listed" | cut -d ' ' -f 2 | sort -u | while read -r go; do
	grep -q "^	$go *= &Profile{Name: " "$root/$stmttest/profile.go" || echo "$go"
done)
[ -z "$unknown" ] || fail 'the profiles of the list exist' 'none unknown' "$unknown"

GIT_CONFIG_GLOBAL=/dev/null
GIT_CONFIG_NOSYSTEM=1
export GIT_CONFIG_GLOBAL GIT_CONFIG_NOSYSTEM
dir=$(mktemp -d) || exit 1
trap 'rm -rf "$dir"' EXIT
repo=$dir/repo
g() { git -C "$repo" -c user.name=test -c user.email=test@example.com -c commit.gpgsign=false -c core.hooksPath=/dev/null "$@"; }
die() {
	echo 'profiles_test: cannot make the temporary repository' >&2
	exit 1
}

mkdir -p "$repo/internal/engine/testdata/reached/TestSimulation/hammer" "$repo/$stmttest" "$repo/internal/core/testdata" "$repo/internal/expr" "$repo/docs" || die
g init -q --template= || die
cat >"$repo/$stmttest/profile.go" <<'GO'
var (
	// Mixed is the first.
	Mixed = &Profile{Name: "mixed", Weights: weights(1, 2),
		Columns: 3}
	Windows = &Profile{Name: "windows", Windows: true}
	Like    = &Profile{Name: "like", Likes: true}
	JSON    = &Profile{Name: "json", JSON: true}
	Empty   = &Profile{Name: "empty"}
	Joins   = &Profile{Name: "joins"}
	Joins3  = &Profile{Name: "joins3"}
)
GO
cat >"$repo/internal/engine/simulation_test.go" <<'GO'
func TestSimulation_plantedBugs(t *testing.T) {
	bugs := []struct {
		name string
	}{
		// The bugs of mixed.
		{"skipRow", hammer, "replay", stmttest.Mixed, []string{"a"}},
		{"keepRow of mixed", hammer, "replay", stmttest.Mixed, []string{
			"a row"}},
		{"keepRow of windows", &hammer, "replay", stmttest.Windows, nil},
		{"windowLate", hammer, "replay", stmttest.Windows, nil},
		{"windowEarly", hammer, "replay", stmttest.Windows, nil},
		{"windowNever", hammer, "replay", stmttest.Windows, nil},
		{"windowAlways", plain, "replay", stmttest.Windows, nil},
		{"likeAll", hammer, "replay", stmttest.Like, nil},
		{"jsonComma", hammer, "replay", stmttest.JSON, nil},
	}
}
GO
cat >"$repo/internal/engine/engine.go" <<'GO'
package engine

func scan() {
	if bugs.skipRow {
		return
	}
	next()
}

func window() {
	a()
	b()
	c()
	d()
	if bugs.windowLate {
		return
	}
}

func other() {
	next()
}
GO
printf 'type bugs struct {\n\tskipRow bool\n\n\n\n\tjsonComma bool\n\twindowNever bool\n}\n' >"$repo/internal/engine/bugs.go"
cat >>"$repo/internal/engine/bugs.go" <<'GO'

func (b *bugs) order(terms int) int {
	if !b.windowNever {
		return terms
	}
	terms++
	return terms
}

func (b *bugs) fault() expr.Fault {
	switch {
	case b.jsonComma:
		return expr.FaultJSONComma
	case b.likeAll:
		return expr.FaultLikeAll
	}
	return 0
}

func (b *keyBugs) checks() bool {
	return b.likeAll
}

func plant(b bugs) {
	b.jsonComma = false
}

func helper() {
	next()
}
GO
printf 'package expr\n\nfunc order() {\n\ta()\n\tc.checks()\n}\n' >"$repo/internal/expr/order.go"
printf 'package engine\n\nfunc order() {\n\ta()\n\tb()\n\tc()\n\td()\n\thow.bugs.order(1)\n}\n\nfunc list() {\n\te()\n\tw()\n\tx()\n\ty()\n\ti.keyBugs.checks()\n}\n\nfunc plan() {\n\tf()\n\tw()\n\tx()\n\ty()\n\tplant(b)\n}\n' >"$repo/internal/engine/order.go"
printf 'package core\n\nfunc spool() {\n\ta()\n\tb()\n\tc()\n\td()\n\tif s.bugs.skipRow {\n\t}\n}\n' >"$repo/internal/core/spool.go"
printf 'package expr\n\nfunc comma() {\n\ta()\n\tb()\n\tc()\n\td()\n\tif f == FaultJSONComma {\n\t}\n}\n' >"$repo/internal/expr/json.go"
printf 'package engine\n' >"$repo/internal/engine/engine_test.go"
printf '// It draws the calls of [Profile.Other].\n' >"$repo/$stmttest/other.go"
printf '// likes draws the calls of [Profile.Likes].\n' >"$repo/$stmttest/likes.go"
printf '// It draws the calls of [Profile.Likes].\n' >"$repo/$stmttest/sequence.go"
printf 'package stmttest\n' >"$repo/$stmttest/windowmodel.go"
printf 'package stmttest\n' >"$repo/$stmttest/shared.go"
printf 'package stmttest\n' >"$repo/$stmttest/joinmodel.go"
for name in json like gone; do echo a >"$repo/internal/engine/testdata/reached/TestSimulation/hammer/$name.tsv"; done
echo a >"$repo/internal/engine/testdata/reached/TestSimulation/json.kinds"
# What the bugs took: windowNever has no number, and likeAll no row.
printf 'name\trace\tnight\nTestDifferential/json\t9000\t-\n' >"$repo/internal/engine/testdata/costs.tsv"
for row in skipRow:100 keepRow_of_mixed:100 keepRow_of_windows:1200 windowLate:1200 windowEarly:1200 windowNever:- windowAlways:300 jsonComma:2700; do
	printf 'TestSimulation_plantedBugs/%s\t9000\t%s\n' "${row%:*}" "${row#*:}" >>"$repo/internal/engine/testdata/costs.tsv"
done
printf 'name\trace\tnight\nTestSimulation/full\t9000\t9000\nTestSimulation_plantedBugs/a_b\t9000\t3000\nTestSimulation_plantedBugs/c,_d\t9000\t3000\nTestSimulation_plantedBugs/e\t9000\t-\n' >"$repo/internal/core/testdata/costs.tsv"
for file in internal/core/core.go internal/core/README.md internal/expr/expr.go docs/a.md; do echo a >"$repo/$file"; done
g add -A && g commit -q -m start || die
base=$(g rev-parse HEAD) || die

# choose checks the lines after the command $2 changed the tree, against the pattern $3 of profiles, core, and the
# numbers of shards, for the case named in $1. $4 is WANTED. $5 is a file that the summary must name, or
# nothing where it must name none.
choose() {
	count=$((count + 1))
	g checkout -q --detach "$base" && (cd "$repo" && eval "$2") && g add -A && g commit -q --allow-empty -m "$1" || die
	got=$(cd "$repo" && $SH "$script" "$base" HEAD "${4:-}" 2>"$dir/log")
	status=$?
	short=$(printf '%s\n' "$got" | sed '$d' | paste -s -d ' ' -)
	[ "$status" = 0 ] && [ "$short" = "$3" ] || fail "$1" "$3" "$short, $(cat "$dir/log")"
	files=$(printf '%s\n' "$got" | sed -n 's/^summary=.*These files choose no profile: \(.*\)\.$/\1/p')
	[ "$files" = "${5:-}" ] || fail "$1, the files that choose nothing" "${5:-}" "$files"
}
# refuse checks that WANTED $2 fails with $3 in its message.
refuse() {
	count=$((count + 1))
	if (cd "$repo" && $SH "$script" "$base" "${4:-$base}" "$2") >/dev/null 2>"$dir/log"; then
		fail "$1" 'a failure' 'none'
	elif ! grep -qF -- "$3" "$dir/log"; then
		fail "$1" "$3" "$(cat "$dir/log")"
	fi
}
# edit replaces $2 with $3 in the file $1.
edit() { sed "s/$2/$3/" "$1" >"$dir/edited" && cat "$dir/edited" >"$1"; }

sim=internal/engine/simulation_test.go
faults=internal/engine/bugs.go
none='profiles=none engine=[] core=[]'
mixed='profiles=mixed engine=[1] core=[]'
windows='profiles=windows engine=[1,2,3] core=[]'
like='profiles=like engine=[1] core=[]'
json='profiles=json engine=[1] core=[]'

choose 'nothing' : "$none"
choose 'a document' 'echo b >>docs/a.md' "$none"

# The bugs.
choose 'a function with a planted bug' 'edit internal/engine/engine.go "next()" "next(1)"; edit internal/engine/engine.go "^func other.*" "&"' "$mixed"
choose 'a line far from the planted bug of its function' 'edit internal/engine/engine.go "	a()" "	a(1)"' "$windows"
choose 'a function without a planted bug' 'printf "\nfunc more() {}\n" >>internal/engine/new.go' "$none" '' '`internal/engine/new.go`'
choose 'the definition of a planted bug' 'edit internal/engine/bugs.go "	jsonComma bool" "	jsonComma int"' "$json"
choose 'a line of a method of the bugs that does not name its bug' "edit $faults 'terms++' 'terms += 2'" "$windows"
choose 'a line that is gone from a method of the bugs' "grep -v 'terms++' $faults >x; mv x $faults" "$windows"
choose 'a line of the method that gives the faults' "edit $faults 'case b.likeAll' 'case !b.likeAll'" "$like"
choose 'the fault that a bug stands for' "edit $faults 'return expr.FaultLikeAll' 'return expr.FaultLikeAll + 1'" "$like"
choose 'a function of the bugs without a planted bug' "edit $faults 'next()' 'next(1)'" "$none" '' "\`$faults\`"
choose 'a function that asks for a method of the bugs' 'edit internal/engine/order.go "a()" "a(1)"' "$windows"
choose 'a function with the fault of a planted bug' 'edit internal/expr/json.go "a()" "a(1)"' "$json"
choose 'a function of the core with a planted bug of the engine' 'edit internal/core/spool.go "a()" "a(1)"' "${mixed%core=*}core=[1,2,3]"
choose 'a condition of the test on the profile of a bug' "printf 'var _ = b.profile == stmttest.Like\n' >>$sim" "$like"
choose 'a list of profiles in the test' "printf 'var _ = []*Profile{stmttest.Like, stmttest.JSON}\n' >>$sim" "$none" '' "\`$sim\`"
choose 'another condition of the test on the profile of a bug' "printf 'var _ = b.profile != stmttest.Like\n' >>$sim" "$like"
choose 'the test that judges the bugs' 'echo "var x = 1" >internal/engine/oracle_test.go' "$none" '' '`internal/engine/oracle_test.go`'
choose 'another test of the engine' 'echo "var x = 1" >>internal/engine/engine_test.go' "$none"
choose 'a function that calls a method of an embedded type of the bugs' 'edit internal/engine/order.go "e()" "e(1)"' "$like"
choose 'a function that calls a function of the bugs' 'edit internal/engine/order.go "f()" "f(1)"' "$json"
choose 'a call of the same name in another package' 'edit internal/expr/order.go "a()" "a(1)"' "$none" '' '`internal/expr/order.go`'
choose 'a line of the test without a name' "printf 'var _ = 1\n' >>$sim" "$none" '' "\`$sim\`"
choose 'the way that bugs are planted, without a name' 'echo "var x = 1" >internal/engine/export_test.go' "$none" '' '`internal/engine/export_test.go`'
choose 'a symptom of a planted bug' "edit $sim '\"a\"' '\"b\"'" "$mixed"
choose 'a symptom on a line below the name of its bug' "edit $sim '\"a row\"' '\"b\"'" "$mixed"
choose 'a new planted bug' "edit $sim '^.*likeAll.*' '&@		{\"likeNone\", hammer, \"replay\", stmttest.Like, nil},'; tr @ '\n' <$sim >x; mv x $sim" "$like"
choose 'a planted bug that is gone' "grep -v likeAll $sim >x; mv x $sim" 'profiles=like engine=[] core=[]'
choose 'a planted bug with another profile' "edit $sim 'stmttest.Like' 'stmttest.JSON'" 'profiles=json,like engine=[1,2] core=[]'
choose 'a comment in the list of the planted bugs' "edit $sim 'The bugs of mixed' 'Bugs'" "$none" '' "\`$sim\`"
choose 'a bug named elsewhere in the test' "printf 'var _ = \"windowLate\"\n' >>$sim" "$windows"

# The generators.
choose 'the definition of a profile, on its second line' "edit $stmttest/profile.go 'Columns: 3' 'Columns: 4'" "$mixed"
choose 'a comment of a profile' "edit $stmttest/profile.go 'is the first' 'comes first'" "$none" '' "\`$stmttest/profile.go\`"
choose 'the file that draws the calls of a profile' "echo b >>$stmttest/likes.go" "$like"
choose 'the file that draws the calls of most profiles' "echo b >>$stmttest/sequence.go" "$none" '' "\`$stmttest/sequence.go\`"
choose 'the file that draws the calls of a profile, gone' "rm $stmttest/likes.go" "$like"
choose 'a file that draws the calls of no profile' "echo b >>$stmttest/other.go" "$none" '' "\`$stmttest/other.go\`"
choose 'the file of a model' "echo b >>$stmttest/windowmodel.go" "$windows"
choose 'the file of a model of two profiles' "echo b >>$stmttest/joinmodel.go" 'profiles=joins,joins3 engine=[] core=[]'
choose 'a shared file of the generator' "echo b >>$stmttest/shared.go" "$none" '' "\`$stmttest/shared.go\`"
choose 'a test of the generator' "echo b >>$stmttest/windowmodel_test.go" "$none"

# The counts.
choose 'the counts of a profile' 'echo b >>internal/engine/testdata/reached/TestSimulation/hammer/json.tsv' "$json"
choose 'the counts of a profile that does not exist' 'echo b >>internal/engine/testdata/reached/TestSimulation/hammer/gone.tsv' "$none"
choose 'the least numbers of a profile' 'echo b >>internal/engine/testdata/reached/TestSimulation/json.kinds' "$none"
choose 'the counts of a profile in another test' 'mkdir internal/engine/testdata/reached/TestDifferential; echo b >internal/engine/testdata/reached/TestDifferential/json.tsv' "$none"
choose 'counts that are new for a profile, as in another environment' 'mkdir internal/engine/testdata/reached/TestSimulation/idle; echo b >internal/engine/testdata/reached/TestSimulation/idle/json.tsv' "$none"

# The core, and other files.
choose 'the core' 'echo b >>internal/core/core.go' 'profiles=none engine=[] core=[1,2,3]'
choose 'the test data of the core' 'mkdir -p internal/format/testdata; echo b >internal/format/testdata/a.bin' 'profiles=none engine=[] core=[1,2,3]'
choose 'a document of the core' 'echo b >>internal/core/README.md' "$none"
choose 'the cross-checks' 'mkdir -p internal/sqlite/crosscheck; echo b >internal/sqlite/crosscheck/a.go' "$none"
choose 'expressions' 'echo b >>internal/expr/expr.go' "$none" '' '`internal/expr/expr.go`'

# What is asked for.
choose 'auto' 'echo b >>internal/core/core.go' 'profiles=none engine=[] core=[1,2,3]' auto
choose 'none, for a change that has some' 'echo b >>internal/core/core.go' "$none" none
choose 'all' : 'profiles=all engine=[1,2,3,4,5,6] core=[1,2,3]' all
choose 'names' : 'profiles=json,windows engine=[1,2,3,4,5] core=[]' windows,json
choose 'a name and the core' : 'profiles=like engine=[1] core=[1,2,3]' core,like
choose 'a name, for a change that has others' 'echo b >>internal/core/core.go' "$like" like
choose 'a name beside the rule' 'echo b >>internal/core/core.go' 'profiles=like engine=[1] core=[1,2,3]' auto,like
choose 'a profile without a planted bug' : 'profiles=empty engine=[] core=[]' empty

# 200 bugs of 600 s, one of 2,700 s, and a control of about 610 s in each of the 59 shards that leave it room.
many=$(awk 'BEGIN { for (i = 0; i < 200; i++) printf "		{\"many%d\", hammer, \"replay\", stmttest.JSON, nil},@", i }')
choose 'more bugs than a shard has the time for' "edit $sim '^.*likeAll.*' '&@$many'; tr @ '\n' <$sim >x; mv x $sim" \
	"profiles=json engine=[$(awk 'BEGIN { for (i = 1; i <= 59; i++) printf "%s%d", (i > 1 ? "," : ""), i }')] core=[]"

refuse 'an unknown name' windows,window "no profile has the name 'window'"
for names in , windows, ,windows windows,,like 'windows, like' ' '; do refuse "the names '$names'" "$names" 'has an empty name or a space'; done
refuse 'a commit that does not exist' auto 'is not a commit in the checkout' 1234567890123456789012345678901234567890
g checkout -q --detach "$base" || die
(cd "$repo" && edit $sim 'stmttest.Like, nil' 'theProfile, nil')
g commit -q -a -m 'another form' || die
refuse 'an entry of another form' auto 'not an entry of a planted bug' HEAD

if [ "$failed" != 0 ]; then
	echo "profiles_test: $failed of $count cases failed"
	exit 1
fi
echo "profiles_test: all $count cases passed"
