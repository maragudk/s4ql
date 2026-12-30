package main

import (
	"bufio"
	"cmp"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
)

var result = regexp.MustCompile(`^\s*--- (FAIL|PASS): (Test(?:Simulation|Differential)(?:_plantedBugs)?|TestDifferential_defaults|TestConn_differential|TestGenerated)(/[^ ]+)? \(`)

// findings counts a failure only where go test reports one. Jobs that time
// out, cost warnings, and messages about expected detections say nothing
// about the check. A failure may be in the oracle or in what it checks.
func findings(in io.Reader, out io.Writer) error {
	latest := map[string]string{}
	lines := bufio.NewScanner(in)
	lines.Buffer(nil, 32<<20)
	for lines.Scan() {
		line := lines.Text()
		ts := stamp.FindStringSubmatch(line)
		if ts == nil {
			continue
		}
		job, _, _ := strings.Cut(line, "\t")
		_, line, _ = strings.Cut(line, ts[0])
		m := result.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		pkg := "engine"
		switch {
		case strings.Contains(job, "core") || strings.HasPrefix(job, "browser-test"):
			pkg = "core"
		case m[2] == "TestGenerated":
			pkg = "drivercheck"
		case !strings.Contains(job, "engine") && !strings.HasPrefix(job, "differential") && !strings.HasPrefix(job, "simulation") && !strings.HasPrefix(job, "defaults") && !strings.HasPrefix(job, "counts") && !strings.HasPrefix(job, "reached"):
			continue
		}
		sub := strings.Split(strings.TrimPrefix(m[3], "/"), "/")
		name := pkg + "/" + m[2]
		date := ""
		if m[1] == "FAIL" {
			date = ts[1]
		}
		// A count can fail after every sequence has passed. Keep the
		// check itself as well as the profiles named by the log.
		if m[2] != "TestSimulation_plantedBugs" {
			latest[name] = max(latest[name], date)
		}
		switch {
		case m[2] == "TestSimulation_plantedBugs":
			if sub[0] == "" {
				continue
			}
			name += "/" + sub[0]
		case m[2] == "TestDifferential_defaults":
			continue
		case len(sub) >= 2 && sub[len(sub)-2] == "sequences":
			profile, _, _ := strings.Cut(sub[len(sub)-1], "-")
			name += "/" + profile
		case sub[0] == "sequences" || len(sub) > 1 || sub[0] == "":
			continue
		case m[2] == "TestSimulation" && pkg == "engine" && slices.Contains([]string{"hammer", "default", "turns", "idle"}, sub[0]):
			continue
		default:
			name += "/" + sub[0]
		}
		latest[name] = max(latest[name], date)
	}
	if err := lines.Err(); err != nil {
		return err
	}
	if len(latest) == 0 {
		return fmt.Errorf("no generated test results in the GitHub Actions logs")
	}
	if _, err := fmt.Fprintln(out, "check\tlast failure"); err != nil {
		return err
	}
	for _, check := range slices.Sorted(maps.Keys(latest)) {
		if _, err := fmt.Fprintf(out, "%s\t%s\n", check, cmp.Or(latest[check], "-")); err != nil {
			return err
		}
	}
	return nil
}
