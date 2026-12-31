package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

// coverage of a test by file and line. A missing counter cannot rule a test out.
// A line can have several blocks, and any hit wins.
type coverage map[string][]byte

const (
	missed byte = 1
	hit    byte = 2
)

func readCoverage(r io.Reader) (coverage, error) {
	c := coverage{}
	sc := bufio.NewScanner(r)
	if !sc.Scan() || sc.Text() != "mode: set" {
		return nil, fmt.Errorf("expected a set coverage profile")
	}
	for sc.Scan() {
		// A block looks like maragu.dev/s4ql/p/a.go:2.9,5.2 2 0.
		file, rest, _ := strings.Cut(sc.Text(), ":")
		start, rest, _ := strings.Cut(rest, ".")
		_, rest, _ = strings.Cut(rest, ",")
		end, rest, _ := strings.Cut(rest, ".")
		_, rest, _ = strings.Cut(rest, " ")
		_, count, _ := strings.Cut(rest, " ")
		from, err1 := strconv.Atoi(start)
		to, err2 := strconv.Atoi(end)
		if err1 != nil || err2 != nil || from < 1 || to < from || (count != "0" && count != "1") {
			return nil, fmt.Errorf("invalid coverage block %q", sc.Text())
		}
		file, ok := strings.CutPrefix(file, module+"/")
		if !ok {
			continue
		}
		lines := c[file]
		if len(lines) <= to {
			lines = append(lines, make([]byte, to+1-len(lines))...)
		}
		value := missed
		if count == "1" {
			value = hit
		}
		for i := from; i <= to; i++ {
			lines[i] = max(lines[i], value)
		}
		c[file] = lines
	}
	return c, sc.Err()
}

func (c coverage) reaches(m mutant) bool {
	lines := c[m.File]
	if m.coverLine == 0 || m.coverLine >= len(lines) {
		return true
	}
	for i := m.Line; i <= m.coverLine; i++ {
		if lines[i] != missed {
			return true
		}
	}
	return false
}

// coveredTests keeps the tests that can reach m, in the order of the stage.
// The time limit of the full stage still applies.
func (r *runner) coveredTests(s stage, m mutant) stage {
	if m.coverLine == 0 || r.baselines == nil {
		return s
	}
	times := r.baselines.Packages[s.pkg]
	var keep []string
	if s.rank == rankDeclared {
		for _, bug := range s.bugs {
			part := stage{shard: times.BugShard[bug]}
			if times.Coverage[part.testKey(plantedTest)].reaches(m) {
				keep = append(keep, bug)
			}
		}
		s.bugs = keep
		return s
	}
	s.baseline = 0
	for _, t := range s.tests {
		key := s.testKey(t)
		if usesChildren(s.pkg, t) || times.Coverage[key].reaches(m) {
			keep = append(keep, t)
			s.baseline += durationOf(times.Tests[key])
		}
	}
	s.tests = keep
	return s
}

// usesChildren identifies tests that run the binary again without the
// coverage flags. The parent counters cannot rule out a hit in a child.
func usesChildren(pkg, test string) bool {
	return pkg == shapePkg && (test == "TestCheck_corpus" || test == "TestCheck_pairs") ||
		pkg == "internal/sqlite" && test == "TestOpenTempVFS"
}

// testKey distinguishes the shares of the planted bugs in the measurements.
func (s stage) testKey(test string) string {
	if s.shard != "" {
		return test + "/" + s.shard
	}
	return test
}

func (r *runner) measureTest(ctx context.Context, dir string, s stage) (coverage, error) {
	// Test binaries built by go test -c need the directory as well as the profile.
	coverDir, err := os.MkdirTemp(dir, "cover-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(coverDir) }()
	s.coverDir = coverDir
	res := r.runStage(ctx, filepath.Join(dir, binName(s.pkg)), s, r.baselineTime)
	if res.Status != statusSurvived {
		return nil, fmt.Errorf("the tests of %v fail on the code as it is: %v %v", s.pkg, res.Status, res.Detail)
	}
	f, err := os.Open(filepath.Join(coverDir, "profile"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return readCoverage(f)
}

func coverPackages(pkgs []string) string {
	var names []string
	for _, p := range pkgs {
		names = append(names, path.Join(module, p))
	}
	return strings.Join(names, ",")
}
