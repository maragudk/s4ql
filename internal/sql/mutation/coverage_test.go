package main

import (
	"strings"
	"testing"

	"maragu.dev/is"
)

func TestCoverage(t *testing.T) {
	profile := "mode: set\n" +
		module + "/p/a.go:2.9,5.2 2 0\n" +
		module + "/p/a.go:5.3,7.2 1 1\n" +
		module + "/p/a.go:7.3,9.2 2 0\n"
	c, err := readCoverage(strings.NewReader(profile))
	is.NotError(t, err)
	for _, tc := range []struct {
		line int
		want bool
	}{{1, true}, {2, false}, {4, false}, {5, true}, {6, true}, {7, true}, {8, false}, {10, true}} {
		m := mutant{File: "p/a.go", Line: tc.line, coverLine: tc.line}
		is.Equal(t, tc.want, c.reaches(m))
		m.File = "other/a.go"
		is.True(t, c.reaches(m))
	}
	is.True(t, c.reaches(mutant{File: "p/a.go", Line: 3}))
	_, err = readCoverage(strings.NewReader("mode: set\ninvalid\n"))
	is.True(t, err != nil)
}

func TestCoverageEdits(t *testing.T) {
	src := `package parser
var N = 1
func choose(x int) int {
 switch x {
 case 2:
  return 3
 default:
  return 4
 }
}
`
	root := newTestModule(t, src)
	u, err := newUniverse(root, []string{parserPkg})
	is.NotError(t, err)
	ms, err := u.generate(root, parserPkg, parserPkg+"/p.go")
	is.NotError(t, err)
	got := map[int]int{}
	for _, m := range ms {
		if m.Op == "constant" {
			got[m.Line] = m.coverLine
		}
	}
	is.Equal(t, 4, len(got))
	is.Equal(t, 0, got[2])
	is.Equal(t, 0, got[5])
	is.Equal(t, 6, got[6])
	is.Equal(t, 8, got[8])
}

func TestChildCoverage(t *testing.T) {
	for _, tc := range []struct{ pkg, name string }{
		{shapePkg, "TestCheck_corpus"},
		{shapePkg, "TestCheck_pairs"},
		{"internal/sqlite", "TestOpenTempVFS"},
	} {
		c := coverage{"a.go": {0, missed}}
		r := runner{baselines: &baselines{Packages: map[string]testTimes{tc.pkg: {Coverage: map[string]coverage{tc.name: c, "TestLocal": c}}}}}
		s := stage{pkg: tc.pkg, tests: []string{tc.name, "TestLocal"}, rank: rankQuick}
		got := r.coveredTests(s, mutant{File: "a.go", Line: 1, coverLine: 1})
		is.EqualSlice(t, []string{tc.name}, got.tests)
	}
}
