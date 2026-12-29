#!/bin/sh
# failures.sh reads the output of go test on standard input, and prints as Markdown each test that failed
# and each failing sequence and seed with the command that replays it, for the summary of a job. $1 is
# the package of the tests, as go test takes it, and $2 the whole command that ran, with its settings.
#
# A seed of a simulation prints its own command after "replay it with: ". For a sequence of a generated test,
# the command is made from the name of its subtest, sequences/<profile>-<seed>, and for any other test it
# is the command that ran, with that test alone. A run that names no test, such as one that does not build
# or that ran past its timeout, gives the lines that say so. The tests are in long-runs_test.sh.

set -u

awk -v pkg="${1:?the package of the tests}" -v command="${2:?the command that ran}" '
	# pattern is the -run that runs the test of the name alone.
	function pattern(name,    n, parts, i, p) {
		n = split(name, parts, "/")
		p = ""
		for (i = 1; i <= n; i++) {
			gsub(/[][\\.+*?()|{}^$]/, "\\\\&", parts[i])
			gsub(/\047/, ".", parts[i])
			p = p (i > 1 ? "/" : "") "^" parts[i] "$"
		}
		return "\047" p "\047"
	}
	# alone is the command with the test of the name alone. A recount refuses to run a part of a test.
	function alone(name,    text) {
		text = command
		if (name ~ /\//) {
			sub(/S4QL_RECOUNT=1 /, "", text)
			sub(/env go /, "go ", text)
		}
		if (!match(text, /-run [^ ]+/)) return text
		return substr(text, 1, RSTART - 1) "-run " pattern(name) substr(text, RSTART + RLENGTH)
	}
	function show(line) {
		if (!(line in shown)) {
			shown[line] = 1
			lines[++count] = line
		}
	}
	{ sub(/\r$/, "") }
	match($0, /replay it with: /) {
		show("- `" substr($0, RSTART + RLENGTH) "`" (current == "" ? "" : ", of " current))
		replayed[current] = 1
	}
	# whole is the test that ran the part of its seeds of the name, <test>/seeds/<part>, which says nothing alone.
	function whole(name) {
		sub(/\/seeds(#[0-9]+)?(\/[0-9]+)?$/, "", name)
		return name
	}
	/^=== (RUN|CONT|NAME) / { current = whole($3) }
	/^ *--- FAIL: / {
		name = whole($3)
		current = name
		failed[++tests] = name
		for (parent = name; sub(/\/[^\/]*$/, "", parent);) inner[parent] = 1
	}
	/^panic: |\[build failed\]|\[setup failed\]|^fatal error: |^# / { odd[++odds] = $0 }
	END {
		for (i = 1; i <= tests; i++) {
			name = failed[i]
			if (name in inner || name in replayed) continue
			seed = name
			sub(/.*-/, "", seed)
			if (name ~ /^TestDifferential\/sequences\// && pkg ~ /engine/)
				show("- `go test -count=1 -run \047^TestDifferential$\047 -v " pkg " -seed " seed " -sequences 1`")
			else if (name ~ /^TestDifferential_defaults\/sequences\//)
				show("- `go test -count=1 -run \047^TestDifferential_defaults$\047 -v " pkg " -defaultseed " seed " -defaultseeds 1`")
			else
				show("- `" alone(name) "`")
		}
		for (i = 1; i <= odds; i++) show("- `" odd[i] "`")
		if (count == 0) show("- No test is named. Read the end of the log.")
		for (i = 1; i <= count && i <= 200; i++) print lines[i]
		if (count > 200) print "- and " count - 200 " more, in the log"
	}'
