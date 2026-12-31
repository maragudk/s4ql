// Command replay records failures from go test or gh run view --log-failed.
//
//	go run ./internal/testshard/replay add <fix-pr> <run-or-local> <reason> [YYYY-MM-DD] < failure.log
//	go run ./internal/testshard/replay findings < actions.log
//
// Give add the output of the failing test alone. It records every seed in that
// output with the same reason. A GitHub log supplies its date. Otherwise,
// give the date of the failure after the reason. Run at the root of the
// repository. For findings, concatenate
// the output of gh run view <run> --log for the CI and nightly runs of interest.
// A dash means no failure in these logs. A failed check can be an oracle fault.
// The command reads test outcomes only, so a failed build or timeout alone
// never counts as a finding.
package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/testshard"
)

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "replay:", err)
		os.Exit(1)
	}
}

func run(args []string, in io.Reader, out io.Writer) error {
	if len(args) == 1 && args[0] == "findings" {
		return findings(in, out)
	}
	if (len(args) != 4 && len(args) != 5) || args[0] != "add" {
		return fmt.Errorf("give add <fix-pr> <run-or-local> <reason> [YYYY-MM-DD] or findings")
	}
	rows, err := failures(in)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return fmt.Errorf("no failing sequence or replay command")
	}
	var text strings.Builder
	path := ""
	for _, r := range rows {
		file := filepath.Join("internal", "engine", "testdata", "replays.tsv")
		if r.Profile == "-" {
			file = filepath.Join("internal", "core", "testdata", "replays.tsv")
		}
		if path != "" && file != path {
			return fmt.Errorf("give the failures of one package at a time")
		}
		path = file
		r.PR, r.Source, r.Reason = args[1], args[2], args[3]
		if strings.ContainsAny(r.PR+r.Source+r.Reason, "\t\n\r") {
			return fmt.Errorf("give the reason on one line without tabs")
		}
		if r.Date == "" {
			if len(args) != 5 {
				return fmt.Errorf("no date in the log: give YYYY-MM-DD after the reason")
			}
			r.Date = args[4]
		}
		r.State = "active"
		text.WriteString(r.String())
	}
	before, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	data := append(before, text.String()...)
	if _, err := testshard.Replays(string(data)); err != nil {
		return err
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "Added %d replays to %s\n", len(rows), path)
	return err
}

var (
	stamp     = regexp.MustCompile(`(?:^|\t)(\d{4}-\d\d-\d\d)T[0-9:.]+Z `)
	sequence  = regexp.MustCompile(`--- FAIL: (TestDifferential|TestConn_differential|TestDifferential_defaults)/sequences/([[:alnum:]_-]+)-(\d+) `)
	command   = regexp.MustCompile(`replay it with: go test .*\./internal/(engine|core)/? -replay (\d+)(.*)`)
	message   = regexp.MustCompile(`(?:_test.go:\d+: |^\s*)seed (\d+)(?:, after| fails without a planted bug:| finds the bug by another violation:|: )`)
	quotedSQL = regexp.MustCompile(`(?i)"(?:[^"\\]|\\.)*?\b(?:with|select|insert|update|delete|create|drop|alter)\b(?:[^"\\]|\\.)*"`)
)

// failures extracts the seed from the replay command or the failed subtest.
// In particular, "seed N finds:" in a verbose run is a successful detection.
func failures(in io.Reader) ([]testshard.Replay, error) {
	var rows []testshard.Replay
	seen := map[string]bool{}
	digests := map[string]string{}
	var after string
	lines := bufio.NewScanner(in)
	lines.Buffer(nil, 32<<20)
	for lines.Scan() {
		line := lines.Text()
		r := testshard.Replay{Bug: "-", Workload: "-", Mode: "-", SQL: "-"}
		if m := stamp.FindStringSubmatch(line); m != nil {
			r.Date = m[1]
			_, line, _ = strings.Cut(line, m[0])
		}
		if m := message.FindStringSubmatch(line); m != nil {
			after = m[1]
		}
		// The trace before the diagnostic contains unquoted SQL, including
		// quoted identifiers and argument strings. Only the diagnostic quotes
		// the failing statement itself.
		if after != "" && !strings.Contains(line, " -- with []") {
			if q := quotedSQL.FindString(line); q != "" {
				if sql, err := strconv.Unquote(q); err == nil {
					digests[after] = testshard.Digest(sql)
				}
				after = ""
			}
		}
		var number string
		if m := sequence.FindStringSubmatch(line); m != nil {
			r.Test, r.Profile, number = m[1], m[2], m[3]
		} else if m := command.FindStringSubmatch(line); m != nil {
			number = m[2]
			r.Test = "TestSimulation"
			if m[1] == "engine" {
				r.Mode = "both"
			} else {
				r.Profile = "-"
			}
			for flags := strings.Fields(m[3]); len(flags) > 0; flags = flags[1:] {
				switch flags[0] {
				case "-workload", "-bug":
					if len(flags) < 2 {
						return nil, fmt.Errorf("incomplete replay command %q", line)
					}
					if flags[0] == "-bug" {
						r.Test = "TestSimulation_plantedBugs"
						r.Bug = flags[1]
					} else {
						r.Workload = flags[1]
					}
					flags = flags[1:]
				case "-once", "-once=true", "-once=false":
					r.Test = "TestSimulation_plantedBugs"
					if flags[0] != "-once=false" {
						r.Mode = "once"
					}
				case "-clean", "-control":
					r.Mode = flags[0][1:]
				default:
					return nil, fmt.Errorf("unknown replay flag %q", flags[0])
				}
			}
			if strings.Contains(line, "gives two traces; replay it with:") || strings.Contains(line, "gave another trace when run again; replay it with:") {
				r.Mode = "trace"
			}
			// A planted engine bug under the address sanitizer runs without the crasher.
			// Record that difference for both the bug and its control.
			asan := strings.Contains(m[0], "go test -asan ")
			if asan && m[1] == "engine" && r.Mode == "once" && r.Bug != "-" {
				r.Mode = "once-no-crash"
			} else if asan || strings.Contains(m[0], "go test -race ") {
				return nil, fmt.Errorf("instrumented simulation in a plain replay: %s", m[0])
			}
		} else {
			continue
		}
		seed, err := strconv.ParseUint(number, 10, 64)
		if err != nil {
			return nil, err
		}
		r.Seed = seed
		if r.Profile == "" {
			r.Profile = stmttest.ProfileOf(seed).Name
		}
		if digest := digests[number]; digest != "" {
			r.SQL = digest
			delete(digests, number)
		}
		if !seen[r.Name()] {
			rows = append(rows, r)
			seen[r.Name()] = true
		}
		after = ""
	}
	// Without -v, go test prints the failing subtest before its messages.
	// A simulation always prints its own replay command after its messages.
	for i, r := range rows {
		if r.SQL == "-" && r.Workload == "-" && r.Profile != "-" {
			if digest := digests[strconv.FormatUint(r.Seed, 10)]; digest != "" {
				rows[i].SQL = digest
			}
		}
	}
	return rows, lines.Err()
}
