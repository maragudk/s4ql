package stmttest

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// RecountVariable is the environment variable that makes [Reached.Check] write the files of counts
// of the runs that it is given, where it checks the runs against the files otherwise: S4QL_RECOUNT=1.
const RecountVariable = "S4QL_RECOUNT"

// Recounting reports whether [RecountVariable] is set to 1.
func Recounting() bool {
	return os.Getenv(RecountVariable) == "1"
}

// Reached is what the runs of a test must reach: the kinds of outcome that are required, each with
// a least number, in files that are written by hand, and how often each run reached each of them at
// the last count, in files that [Reached.Check] writes. A run is a named set of sequences: those of
// a [Profile], such as json, or those of a profile in an environment, such as busy/json.
//
// Each run has a file of counts of its own, and each profile one of the kinds that it alone is
// required to reach, so that a change of what one profile draws changes the files of that profile,
// and no other. No file holds a sum: what runs reach together is added up when it is checked.
type Reached struct {
	// Dir is the directory of the files, which holds nothing else.
	//
	// The file of the counts of a run is <run>.tsv, such as json.tsv or busy/json.tsv. A row is what
	// the run reached, the least number that is required of it, and the kind. The least number is a
	// third of what the run reached, rounded down; or = for a count that is pinned exactly; or - for a
	// kind that the run reached once or twice, of which nothing is required, and which only adds to
	// what the runs reach together.
	//
	// The files of the required kinds are shared.kinds, for kinds of any run, and <name>.kinds, for
	// kinds of the runs that have the name as a part of theirs: json.kinds is for json, or for
	// calm/json and busy/json, and busy.kinds for busy/json and busy/schema. A line is the
	// least number of what these runs reach of the kind together, a tab, and the kind. A line that
	// begins with # is a comment, and says why a number is what it is. Each least number is 1 at least.
	// Only a builder writes these files, so a least number of a total falls only by hand. A kind of
	// <name>.kinds is counted in the runs of the name alone, and a kind is not in shared.kinds too.
	Dir string
	// Name of the test, for the first line of a file of counts.
	Name string
	// Runs are the names of all runs of the test.
	Runs []string
	// Exact reports whether the kind is pinned exactly: a run must give it as often as its row says,
	// and a run without a row of it not at all. It may be nil, for no such kind.
	Exact func(kind string) bool
}

// sharedKinds is the name of the file of the kinds that are required of all runs together.
const sharedKinds = "shared"

// requiredKind is a line of a file of the kinds of a [Reached]: a kind, and the least number of what
// the runs of the file reach of it together.
type requiredKind struct {
	kind  string
	least int
}

// reachedScope is a file of kinds of a [Reached], and the runs that must reach them together.
type reachedScope struct {
	path  string
	runs  []string
	kinds []requiredKind
}

// reachedRow is a row of the counts of a run of a [Reached].
type reachedRow struct {
	kind           string
	reached, least int
	exact          bool
}

// Test checks what the runs reached with [Reached.Check], or with [Reached.Least] if more is true,
// for runs of more sequences than those of the files, and reports what fails to t. A recount says
// which files it wrote, and writes none if t has failed before it.
func (c Reached) Test(t testing.TB, runs map[string]map[string]int, more bool) {
	t.Helper()
	if !more && Recounting() && t.Failed() {
		t.Errorf("no file of counts of %v is written, as the test has failed", c.Name)
		return
	}
	check := c.Check
	if more {
		check = c.Least
	}
	failures, err := check(runs)
	if err != nil {
		t.Fatal(err)
	}
	for _, failure := range failures {
		t.Error(failure)
	}
	if !more && Recounting() && len(failures) == 0 {
		t.Logf("%v=1 wrote the counts of %v of the %v runs of %v, in %v: %v", RecountVariable, len(runs), len(c.Runs), c.Name, c.Dir, strings.Join(c.ran(runs), ", "))
	}
}

// Check what the runs reached, the counts of each kind by the name of the run, against the files,
// and give what fails, or with [RecountVariable] set to 1 write the files of the counts of these
// runs. The runs may be a part of those of the test, each with all its sequences, and then no file of
// another run is read, but by a recount.
//
// A run must reach each kind of its rows at least as often as the least number of the row, and
// an exact kind exactly as often as the row says. The runs of an environment, those with the same
// name before the slash, must together reach each kind at least a third as often as their files say
// together, and so must the runs of a file of kinds, which must also reach each of its kinds as often
// as its least number there. What is of several runs is checked only if all of them ran.
//
// A row whose least number is not what its count gives fails, and so does one of a kind that is
// neither required nor exact. A kind whose runs reached it fewer than three times together fails, as
// a third of that requires nothing, and so does a run without a row that requires something, and one
// that reaches a required kind three times without a row of it. If all runs ran, a run that reaches a
// kind three times that is required of others alone fails too: the kind belongs in shared.kinds. A
// recount fails where the check would after it, with the counts of the runs that did not run from
// their files, and for a kind of others alone whichever runs ran, and then writes nothing: a total that falls below its least number fails the check and
// the recount until a builder lowers the number by hand.
func (c Reached) Check(runs map[string]map[string]int) ([]string, error) {
	if Recounting() {
		return c.recount(runs)
	}
	return c.check(runs, false)
}

// Least checks the least numbers as [Reached.Check] does, and no exact kind: for runs that hold
// more sequences than those of the files, each of which they hold too, so that they reach each kind
// at least as often, and give an exact kind more often. It never writes a file.
func (c Reached) Least(runs map[string]map[string]int) ([]string, error) {
	return c.check(runs, true)
}

// Files checks the files alone, without a run, and gives what fails: every run must have its file of
// counts, with rows that [Reached.Check] takes, no file may be there of another run or for kinds of
// no run, and the counts of the files must together satisfy the least numbers of the kinds. So a
// profile that is added without a recount fails, and so do the files left over of one that is gone,
// and two changes that each lower a part of a total.
func (c Reached) Files() ([]string, error) {
	failures, err := c.Leftover()
	if err != nil {
		return nil, err
	}
	scopes, err := c.scopes(c.Runs)
	if err != nil {
		return nil, err
	}
	stored := map[string]map[string]int{}
	for _, run := range c.Runs {
		rows, missing, err := c.rows(run)
		if err != nil {
			return nil, err
		}
		if missing != "" {
			failures = append(failures, missing)
			continue
		}
		stored[run] = countsOf(rows)
		failures = append(failures, c.malformed(run, rows, scopes)...)
	}
	if len(stored) < len(c.Runs) {
		return failures, nil
	}
	for _, s := range scopes {
		failures = append(failures, s.totals(stored, stored)...)
	}
	return failures, nil
}

// Leftover gives each file of the directory that is of no run of the test, neither its counts nor
// kinds that it is required to reach, as one is left over of a profile that is gone.
func (c Reached) Leftover() ([]string, error) {
	var failures []string
	err := filepath.WalkDir(c.Dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name, err := filepath.Rel(c.Dir, path)
		if err != nil {
			return err
		}
		name = filepath.ToSlash(name)
		run, counts := strings.CutSuffix(name, ".tsv")
		of, kinds := strings.CutSuffix(name, ".kinds")
		if known := counts && slices.Contains(c.Runs, run) || kinds && len(c.runsOf(of)) > 0; !known {
			failures = append(failures, fmt.Sprintf("%v is of no run of %v: delete it, if its profile is gone", path, c.Name))
		}
		return nil
	})
	return failures, err
}

func (c Reached) check(runs map[string]map[string]int, more bool) ([]string, error) {
	ran := c.ran(runs)
	if len(ran) != len(runs) || len(ran) == 0 {
		return nil, fmt.Errorf("the runs %v are not some of those of %v, %v", slices.Sorted(maps.Keys(runs)), c.Name, c.Runs)
	}
	scopes, err := c.scopes(ran)
	if err != nil {
		return nil, err
	}
	var failures []string
	stored := map[string]map[string]int{}
	for _, run := range ran {
		rows, missing, err := c.rows(run)
		if err != nil {
			return nil, err
		}
		if missing != "" {
			failures = append(failures, missing)
			continue
		}
		stored[run] = countsOf(rows)
		required := requiredOf(run, scopes)
		failures = append(failures, c.malformed(run, rows, scopes)...)
		for _, row := range rows {
			got := runs[run][row.kind]
			switch {
			case row.exact && !more && got != row.reached:
				failures = append(failures, fmt.Sprintf("%v gives %q %v times, and %v pins %v: change a pinned number only on purpose, with %v=1, and say why in the commit", run, row.kind, got, c.counts(run), row.reached, RecountVariable))
			case !row.exact && got < row.least:
				failures = append(failures, fmt.Sprintf("%v reaches %q %v times, and at least %v were expected, a third of %v: something that the run did stopped happening", run, row.kind, got, row.least, row.reached))
			}
		}
		for _, kind := range slices.Sorted(maps.Keys(runs[run])) {
			switch n := runs[run][kind]; {
			case more || stored[run][kind] != 0:
			case n != 0 && c.exact(kind):
				failures = append(failures, fmt.Sprintf("%v gives %q %v times, and %v pins none", run, kind, n, c.counts(run)))
			case n >= 3 && required[kind]:
				failures = append(failures, fmt.Sprintf("%v reaches %q %v times, and %v has no row of it, so nothing would tell if that stopped: write the file again with %v=1", run, kind, n, c.counts(run), RecountVariable))
			}
		}
	}
	if !more && len(ran) == len(c.Runs) {
		failures = append(failures, c.misplaced(ran, runs, scopes)...)
	}
	if len(stored) < len(ran) {
		return failures, nil
	}
	for _, env := range c.environments() {
		if of := c.runsOf(env); !lacks(of, runs) {
			failures = append(failures, c.thirds(env, of, stored, runs)...)
		}
	}
	for _, s := range scopes {
		if !lacks(s.runs, runs) {
			failures = append(failures, s.totals(stored, runs)...)
		}
	}
	return failures, nil
}

// recount writes the files of the counts of the runs, as [Reached.Check] says, or gives what fails
// and writes nothing.
func (c Reached) recount(runs map[string]map[string]int) ([]string, error) {
	ran := c.ran(runs)
	if len(ran) != len(runs) || len(ran) == 0 {
		return nil, fmt.Errorf("the runs %v are not some of those of %v, %v", slices.Sorted(maps.Keys(runs)), c.Name, c.Runs)
	}
	scopes, err := c.scopes(ran)
	if err != nil {
		return nil, err
	}
	all, err := c.scopes(c.Runs)
	if err != nil {
		return nil, err
	}
	failures := c.misplaced(ran, runs, all)
	files := map[string]string{}
	// counts are those of the runs, and of their files for the other runs of the same kinds.
	counts := map[string]map[string]int{}
	for _, run := range ran {
		required := requiredOf(run, scopes)
		var b strings.Builder
		fmt.Fprintf(&b, "# What %v of %v reaches: see stmttest.Reached. Written with %v=1. Do not edit it by hand.\n", run, c.Name, RecountVariable)
		requires := false
		for _, kind := range slices.Sorted(maps.Keys(runs[run])) {
			n := runs[run][kind]
			if strings.ContainsAny(kind, "\t\n") {
				return nil, fmt.Errorf("the kind %q of the run %q has a tab or a line break", kind, run)
			}
			if n == 0 || !c.exact(kind) && !required[kind] {
				continue
			}
			least := c.leastOf(kind, n)
			fmt.Fprintf(&b, "%v\t%v\t%v\n", n, least, kind)
			requires = requires || least != "-"
		}
		if !requires {
			failures = append(failures, c.requiresNothing(run))
		}
		files[c.counts(run)], counts[run] = b.String(), runs[run]
	}
	for _, s := range scopes {
		for _, run := range s.runs {
			if counts[run] == nil {
				// A run without a file adds nothing: Files says that it has none.
				rows, _, err := c.rows(run)
				if err != nil {
					return nil, err
				}
				counts[run] = countsOf(rows)
			}
		}
		failures = append(failures, s.totals(counts, counts)...)
	}
	if len(failures) > 0 {
		return append(failures, fmt.Sprintf("no file of counts of %v is written", c.Name)), nil
	}
	for _, run := range ran {
		if err := os.MkdirAll(filepath.Dir(c.counts(run)), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(c.counts(run), []byte(files[c.counts(run)]), 0o644); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

// malformed gives the rows of the run that check nothing or that no recount writes, and the run
// itself if no row requires anything.
func (c Reached) malformed(run string, rows []reachedRow, scopes []reachedScope) []string {
	required := requiredOf(run, scopes)
	var failures []string
	requires := false
	for _, row := range rows {
		requires = requires || row.exact || row.least > 0
		switch {
		case row.exact != c.exact(row.kind) || !row.exact && !required[row.kind]:
			failures = append(failures, fmt.Sprintf("%v has a row of %q that is exact: %v, where the kind is required: %v, and is exact: %v; write the file again with %v=1", c.counts(run), row.kind, row.exact, required[row.kind], c.exact(row.kind), RecountVariable))
		case row.reached < 1 || !row.exact && row.least != row.reached/3:
			failures = append(failures, fmt.Sprintf("%v: the least number %v of %q, reached %v times, is not a third of it: it was changed by hand", c.counts(run), row.least, row.kind, row.reached))
		}
	}
	if !requires {
		failures = append(failures, c.requiresNothing(run))
	}
	return failures
}

func (c Reached) requiresNothing(run string) string {
	return fmt.Sprintf("the run %q of %v reaches no required kind three times and gives no exact kind, so nothing is required of it", run, c.Name)
}

// misplaced gives the kinds that one of the runs named reaches three times, of which a file of kinds that
// is not for the run requires them of others alone, so that the run would have no row of them.
func (c Reached) misplaced(ran []string, runs map[string]map[string]int, scopes []reachedScope) []string {
	in := map[string]string{}
	for _, s := range scopes {
		for _, k := range s.kinds {
			in[k.kind] = s.path
		}
	}
	var failures []string
	for _, run := range ran {
		required := requiredOf(run, scopes)
		for _, kind := range slices.Sorted(maps.Keys(runs[run])) {
			if n := runs[run][kind]; n >= 3 && in[kind] != "" && !required[kind] {
				failures = append(failures, fmt.Sprintf("%v reaches %q %v times, and %v requires it of other runs alone: move its line to %v.kinds, and write the counts of the run again with %v=1", run, kind, n, in[kind], sharedKinds, RecountVariable))
			}
		}
	}
	return failures
}

// thirds gives the kinds that the runs, those of the environment, reach together less often than a
// third of what their files say together.
func (c Reached) thirds(env string, of []string, stored, runs map[string]map[string]int) []string {
	kinds := map[string]bool{}
	for _, run := range of {
		for kind := range stored[run] {
			kinds[kind] = kinds[kind] || !c.exact(kind)
		}
	}
	var failures []string
	for _, kind := range slices.Sorted(maps.Keys(kinds)) {
		if got, was := totalOf(of, runs, kind), totalOf(of, stored, kind); kinds[kind] && got < was/3 {
			failures = append(failures, fmt.Sprintf("the runs of %v reach %q %v times together, and at least %v were expected, a third of %v: %v; something that they did stopped happening", env, kind, got, was/3, was, reachedBy(of, runs, kind)))
		}
	}
	return failures
}

// totals gives the kinds of the scope that its runs reach too rarely together, where stored are the
// counts of their files.
func (s reachedScope) totals(stored, runs map[string]map[string]int) []string {
	var failures []string
	for _, k := range s.kinds {
		got, was := totalOf(s.runs, runs, k.kind), totalOf(s.runs, stored, k.kind)
		switch {
		case was < 3:
			failures = append(failures, fmt.Sprintf("the runs of %v reach %q %v times together in their files, and a kind that is required needs three: %v", s.path, k.kind, was, reachedBy(s.runs, runs, k.kind)))
		case got < k.least:
			failures = append(failures, fmt.Sprintf("the runs of %v reach %q %v times together, and it requires %v of them: %v; something that the test did stopped happening, or lower the number by hand and say why in the file", s.path, k.kind, got, k.least, reachedBy(s.runs, runs, k.kind)))
		case got < was/3:
			failures = append(failures, fmt.Sprintf("the runs of %v reach %q %v times together, and at least %v were expected, a third of %v: %v; something that the test did stopped happening", s.path, k.kind, got, was/3, was, reachedBy(s.runs, runs, k.kind)))
		}
	}
	return failures
}

// scopes gives the files of kinds that hold any of the runs, in order of their names, after that of
// all runs. No other file is read.
func (c Reached) scopes(runs []string) ([]reachedScope, error) {
	names := map[string]bool{}
	for _, run := range runs {
		for part := range strings.SplitSeq(run, "/") {
			names[part] = true
		}
	}
	if names[sharedKinds] {
		return nil, fmt.Errorf("a run of %v has the name %q, which is that of the kinds of all runs", c.Name, sharedKinds)
	}
	var scopes []reachedScope
	shared := map[string]bool{}
	for _, name := range slices.Insert(slices.Sorted(maps.Keys(names)), 0, sharedKinds) {
		path := filepath.Join(c.Dir, name+".kinds")
		kinds, err := readKinds(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if len(kinds) == 0 {
			return nil, fmt.Errorf("%v holds no kind, so nothing would be required", path)
		}
		for _, k := range kinds {
			if c.exact(k.kind) {
				return nil, fmt.Errorf("%v holds the kind %q, which is exact: an exact kind is pinned for each run that gives it, and is not required", path, k.kind)
			}
			if shared[k.kind] {
				return nil, fmt.Errorf("%v holds the kind %q, which %v.kinds holds for all runs", path, k.kind, sharedKinds)
			}
		}
		if name == sharedKinds {
			for _, k := range kinds {
				shared[k.kind] = true
			}
		}
		scopes = append(scopes, reachedScope{path: path, runs: c.runsOf(name), kinds: kinds})
	}
	if len(scopes) == 0 {
		return nil, fmt.Errorf("%v holds no file of kinds, so nothing would be required", c.Dir)
	}
	return scopes, nil
}

// runsOf gives the runs that the file of kinds of the name is for: those with the name as a part of
// theirs, or all for [sharedKinds].
func (c Reached) runsOf(name string) []string {
	var runs []string
	for _, run := range c.Runs {
		if name == sharedKinds || slices.Contains(strings.Split(run, "/"), name) {
			runs = append(runs, run)
		}
	}
	return runs
}

// environments gives the names before the slash of the runs that have one.
func (c Reached) environments() []string {
	var envs []string
	for _, run := range c.Runs {
		if env, _, ok := strings.Cut(run, "/"); ok && !slices.Contains(envs, env) {
			envs = append(envs, env)
		}
	}
	return envs
}

// ran gives the names of the runs that are of the test, in its order.
func (c Reached) ran(runs map[string]map[string]int) []string {
	var ran []string
	for _, run := range c.Runs {
		if runs[run] != nil {
			ran = append(ran, run)
		}
	}
	return ran
}

// counts is the path of the file of the counts of the run.
func (c Reached) counts(run string) string {
	return filepath.Join(c.Dir, filepath.FromSlash(run)+".tsv")
}

func (c Reached) exact(kind string) bool {
	return c.Exact != nil && c.Exact(kind)
}

// leastOf is the second field of the row of a kind that a run reached n times.
func (c Reached) leastOf(kind string, n int) string {
	switch {
	case c.exact(kind):
		return "="
	case n < 3:
		return "-"
	}
	return fmt.Sprint(n / 3)
}

// rows reads the file of the counts of the run, or says that it is missing.
func (c Reached) rows(run string) (rows []reachedRow, missing string, err error) {
	rows, err = readCounts(c.counts(run))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Sprintf("the run %q of %v has no file of counts %v, so nothing is required of it: write it with %v=1", run, c.Name, c.counts(run), RecountVariable), nil
	}
	return rows, "", err
}

// requiredOf gives the kinds that the scopes require of the run.
func requiredOf(run string, scopes []reachedScope) map[string]bool {
	required := map[string]bool{}
	for _, s := range scopes {
		if slices.Contains(s.runs, run) {
			for _, k := range s.kinds {
				required[k.kind] = true
			}
		}
	}
	return required
}

func countsOf(rows []reachedRow) map[string]int {
	counts := map[string]int{}
	for _, row := range rows {
		counts[row.kind] = row.reached
	}
	return counts
}

// lacks reports whether one of the runs named is not in runs.
func lacks(names []string, runs map[string]map[string]int) bool {
	return slices.ContainsFunc(names, func(name string) bool { return runs[name] == nil })
}

func totalOf(names []string, runs map[string]map[string]int, kind string) int {
	total := 0
	for _, name := range names {
		total += runs[name][kind]
	}
	return total
}

// reachedBy says how often each run reaches the kind.
func reachedBy(names []string, runs map[string]map[string]int, kind string) string {
	var by []string
	for _, name := range names {
		if n := runs[name][kind]; n > 0 {
			by = append(by, fmt.Sprint(name, " ", n))
		}
	}
	if by == nil {
		return "no run reaches it"
	}
	return "the runs reach it " + strings.Join(by, ", ") + " times"
}

// readKinds reads the kinds of the file at path, as [Reached.Dir] says.
func readKinds(path string) ([]requiredKind, error) {
	var kinds []requiredKind
	seen := map[string]bool{}
	err := readLines(path, func(line string) error {
		least, kind, ok := strings.Cut(line, "\t")
		if !ok || kind == "" {
			return errors.New("not a least number, a tab, and a kind")
		}
		n, err := strconv.Atoi(least)
		if err != nil {
			return fmt.Errorf("not a least number, a tab, and a kind: %w", err)
		}
		if n < 1 {
			return fmt.Errorf("the least number %v of %q is not 1 at least, so it would check nothing", n, kind)
		}
		if seen[kind] {
			return fmt.Errorf("the kind %q is there twice", kind)
		}
		seen[kind] = true
		kinds = append(kinds, requiredKind{kind: kind, least: n})
		return nil
	})
	return kinds, err
}

// readCounts reads the rows of the file at path, as [Reached.Dir] says.
func readCounts(path string) ([]reachedRow, error) {
	var rows []reachedRow
	seen := map[string]bool{}
	err := readLines(path, func(line string) error {
		fields := strings.SplitN(line, "\t", 3)
		if len(fields) != 3 {
			return errors.New("not a count, a least number, and a kind")
		}
		row := reachedRow{kind: fields[2], exact: fields[1] == "="}
		var err error
		if row.reached, err = strconv.Atoi(fields[0]); err != nil {
			return err
		}
		if !row.exact && fields[1] != "-" {
			if row.least, err = strconv.Atoi(fields[1]); err != nil {
				return err
			}
			if row.least < 1 {
				return fmt.Errorf("the least number %v of %q is not 1 at least, so it would check nothing", row.least, row.kind)
			}
		}
		if seen[row.kind] {
			return fmt.Errorf("the kind %q is there twice", row.kind)
		}
		seen[row.kind] = true
		rows = append(rows, row)
		return nil
	})
	return rows, err
}

// readLines calls read with each line of the file at path that is neither empty nor a comment.
func readLines(path string, read func(line string) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	lines := bufio.NewScanner(f)
	for n := 1; lines.Scan(); n++ {
		line := lines.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if err := read(line); err != nil {
			return fmt.Errorf("%v:%v: %w", path, n, err)
		}
	}
	return lines.Err()
}
