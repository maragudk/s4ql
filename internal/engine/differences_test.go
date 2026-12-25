package engine_test

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// observe runs src with the arguments of the statement shown, after its set-up, on an instance of its own, whose scans
// take their directions from seed, and in SQLite.
func observe(t *testing.T, seed uint64, shown stmttest.Shown, src string) stmttest.Observed {
	t.Helper()
	var options engine.Options
	options.Seed(seed)
	i := newInstanceLimited(t, options, nil, shown.Limit)
	o := newOracle(t)
	if shown.Limit > 0 {
		o.lengthLimit(t, shown.Limit)
	}
	for _, s := range shown.Setup {
		got := i.execValues(s, nil)
		is.Equal(t, "", got.err, s+": "+got.message)
		is.Equal(t, "", o.run(t, s).err, s)
	}
	inTransaction := shown.Within != nil
	if inTransaction {
		is.NotError(t, i.c.Begin(t.Context()))
		is.Equal(t, "", o.run(t, "begin").err)
		defer func() { _ = i.c.Rollback(t.Context()) }()
	}
	for _, s := range shown.Within {
		got := i.execValues(s, nil)
		is.Equal(t, "", got.err, s+": "+got.message)
		is.Equal(t, "", o.run(t, s).err, s)
	}
	var args []any
	if used := strings.Count(src, "?"); used > 0 {
		args = shown.Args[:min(used, len(shown.Args))]
	}
	bound := oracleArgs(args)
	given := func(a answer, before []string, query func(src string) answer) stmttest.Given {
		g := stmttest.Given{Err: a.err, Message: a.message, Rows: a.rows}
		if shown.Before {
			g.Rows = append(before, g.Rows...)
		}
		if shown.After != "" {
			g.Rows = append(g.Rows, query(shown.After).rows...)
		}
		return g
	}
	var unlimited stmttest.Given
	if shown.Limit > 0 && shown.After == "" && o.prepare(t, src) == nil {
		is.NotError(t, o.c.Exec("savepoint s4ql_unlimited"))
		a := o.unlimited(t, src, bound...)
		unlimited = stmttest.Given{Err: a.err, Rows: a.rows}
		is.NotError(t, o.c.Exec("rollback to s4ql_unlimited"))
		is.NotError(t, o.c.Exec("release s4ql_unlimited"))
	}
	ours, theirs := i.queryValues(src, values(args)), o.runAsWritten(t, src, bound...)
	var before []string
	if shown.Before && theirs.err != "" {
		before = o.before(t, src, bound...)
	}
	return stmttest.Observed{Src: src, Args: args, Limit: shown.Limit, Unlimited: unlimited,
		Ours:   given(ours, ours.before, func(src string) answer { return i.query(src) }),
		Theirs: given(theirs, before, func(src string) answer { return o.run(t, src) })}
}

// observeDifference runs the statement of d, as [observe] does, with the first seed for which it has the difference.
func observeDifference(t *testing.T, d stmttest.Difference) stmttest.Observed {
	t.Helper()
	var o stmttest.Observed
	for seed := range uint64(16) {
		if o = observe(t, seed, d.Shown, d.Shown.Src); d.Holds(o) || d.Class != stmttest.OtherOrder && seed > 0 {
			break
		}
	}
	return o
}

func TestDifferences(t *testing.T) {
	tests := testNames(t)
	excuses := map[string]string{}
	ids := map[string]bool{}
	for _, d := range stmttest.Differences() {
		for _, kind := range slices.Concat(d.Excuses, d.Driver) {
			excuses[kind] = d.ID
		}
		t.Run("should show "+d.ID+" on the pinned SQLite, and none beside it", func(t *testing.T) {
			is.True(t, !ids[d.ID], "the ID is unique")
			ids[d.ID] = true
			is.True(t, d.When != "" && d.Class != "")
			if slices.Contains([]stmttest.DifferenceClass{stmttest.AnswerForError, stmttest.OtherRows, stmttest.OtherState}, d.Class) {
				is.True(t, d.Decided != "" || d.Open != "", "somebody decided it, or it is open")
			}
			record, err := os.ReadFile("../../docs/" + d.Record)
			is.NotError(t, err)
			is.True(t, d.Words != "" && strings.Contains(string(record), d.Words), d.Record+" says "+d.Words)
			is.True(t, d.Test == "" || tests[d.Test], d.Test+" is a test")
			for _, bug := range strings.Fields(d.Planted) {
				is.True(t, engine.Plantable(bug), bug+" is a planted bug")
			}
			if d.Shown.Src == "" {
				is.True(t, d.Test != "", "it names the test that shows it")
				return
			}
			text := stmttest.Given.Unordered
			if d.Class == stmttest.OtherOrder {
				text = stmttest.Given.String
			}
			o := observeDifference(t, d)
			is.Equal(t, d.Shown.Ours, text(o.Ours), d.Shown.Src)
			is.Equal(t, d.Shown.Theirs, text(o.Theirs), d.Shown.Src)
			is.True(t, d.Shown.Ours != d.Shown.Theirs, d.Shown.Src)
			is.True(t, d.Holds(o), "the predicate holds for "+d.Shown.Src)
			near := observe(t, 1, d.Shown, d.Shown.Near)
			is.Equal(t, text(near.Theirs), text(near.Ours), d.Shown.Near)
			is.True(t, !d.Holds(near), "the predicate does not hold for "+d.Shown.Near)
		})
	}

	t.Run("should have a difference for every excuse of the checks, and a check for every excuse of the differences", func(t *testing.T) {
		found := map[string]bool{}
		for _, dir := range []string{".", "../sql/stmt/stmttest", "../sqlite/crosscheck/drivercheck"} {
			for _, file := range goFiles(t, dir) {
				if filepath.Base(file.name) == "differences.go" {
					continue
				}
				ast.Inspect(file.file, func(n ast.Node) bool {
					if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if s, err := strconv.Unquote(lit.Value); err == nil {
							found[s] = true
						}
					}
					spec, ok := n.(*ast.ValueSpec)
					if !ok {
						return true
					}
					for i, name := range spec.Names {
						if i >= len(spec.Values) || !strings.HasPrefix(name.Name, "excused") {
							continue
						}
						lit, ok := spec.Values[i].(*ast.BasicLit)
						is.True(t, ok, name.Name+" is a literal")
						kind, err := strconv.Unquote(lit.Value)
						is.NotError(t, err)
						_, err = stmttest.DifferencesOf(kind)
						is.NotError(t, err, name.Name)
					}
					return true
				})
			}
		}
		for kind, id := range excuses {
			is.True(t, found[strings.TrimSuffix(kind, knownGapSuffix)], fmt.Sprintf("no check has the excuse %q of %v", kind, id))
		}
	})

	t.Run("should have a difference for every excuse that a profile is required to reach", func(t *testing.T) {
		paths, err := filepath.Glob("testdata/reached/*")
		is.NotError(t, err)
		driver, err := filepath.Glob("../sqlite/crosscheck/drivercheck/testdata/reached/*")
		is.NotError(t, err)
		paths = append(paths, driver...)
		is.True(t, len(paths) > 0)
		for _, path := range paths {
			b, err := os.ReadFile(path)
			is.NotError(t, err)
			for line := range strings.Lines(string(b)) {
				if _, kind, ok := strings.Cut(strings.TrimSpace(line), "excused: "); ok && !strings.HasPrefix(line, "#") {
					_, err := stmttest.DifferencesOf(kind)
					is.NotError(t, err, path)
				}
			}
		}
	})

	t.Run("should not count an excuse that is that of no difference", func(t *testing.T) {
		defer func() { is.True(t, recover() != nil) }()
		var y tally
		y.excused("a new excuse")
	})
}

// goFile is a parsed file of Go.
type goFile struct {
	name string
	file *ast.File
}

// goFiles of the directory, also its tests.
func goFiles(t *testing.T, dir string) []goFile {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "*.go"))
	is.NotError(t, err)
	is.True(t, len(names) > 0, dir)
	var files []goFile
	for _, name := range names {
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		is.NotError(t, err)
		files = append(files, goFile{name: name, file: f})
	}
	return files
}

// testNames has the tests of the engine, of the statements, and of the driver, as package.Test.
func testNames(t *testing.T) map[string]bool {
	t.Helper()
	names := map[string]bool{}
	for prefix, dir := range map[string]string{"engine.": ".", "stmttest.": "../sql/stmt/stmttest", "drivercheck.": "../sqlite/crosscheck/drivercheck"} {
		for _, file := range goFiles(t, dir) {
			for _, d := range file.file.Decls {
				if f, ok := d.(*ast.FuncDecl); ok && f.Recv == nil && strings.HasPrefix(f.Name.Name, "Test") {
					names[prefix+f.Name.Name] = true
				}
			}
		}
	}
	return names
}

// The functions TestDifference_ show the differences that no single statement shows.

func TestDifference_timeRange(t *testing.T) {
	t.Run("should fail for a clock past the year 9999, where SQLite gives NULL", func(t *testing.T) {
		d := newDuo(t, 0)
		d.setClock(time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC))
		const src = "select strftime('%Y', 'now')"
		got := d.i.query(src)
		is.Equal(t, evaluationError, got.err)
		is.True(t, errors.Is(got.eval, expr.ErrTimeRange), got.message)
		is.EqualSlice(t, []string{"null"}, d.o.runAsWritten(t, src).rows)

		d.setClock(time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC))
		is.EqualSlice(t, []string{`"9999"`}, d.run(src).got.rows)
	})
}

func TestDifference_clock(t *testing.T) {
	t.Run("should give one time to every row of a statement, where SQLite reads its clock at each step", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, f text) strict, without rowid", "insert into t values (1, '%s'), (2, '%s')")
		const src = "select strftime(f) from t order by k"
		d.i.clock.tick(time.Second)
		got := d.i.query(src)
		is.Equal(t, "", got.err)
		is.Equal(t, 2, len(got.rows))
		is.Equal(t, got.rows[0], got.rows[1])

		s, _, err := d.o.c.PrepareFirst(src)
		is.NotError(t, err)
		defer func() { is.NotError(t, s.Finalize()) }()
		var rows []string
		for i := range 2 {
			d.o.setClock(standing.Add(time.Duration(i) * time.Second))
			ok, err := s.Step()
			is.NotError(t, err)
			is.True(t, ok)
			rows = append(rows, s.ColumnText(0))
		}
		is.True(t, rows[0] != rows[1], fmt.Sprint(rows))
	})
}

func TestDifference_dropCounted(t *testing.T) {
	t.Run("should count no row of a dropped table that references itself, where SQLite counts them", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, up int references t (k)) strict, without rowid", "create table u (k int primary key) strict, without rowid",
			"insert into t values (1, null), (2, 1), (3, 1)", "insert into u values (1)")
		is.Equal(t, "", d.i.exec("drop table t").err)
		is.Equal(t, "", d.o.run(t, "drop table t").err)
		theirs, _ := d.o.changes(t)
		is.Equal(t, 1, d.i.changes)
		is.Equal(t, 3, theirs)
	})
}

func TestDifference_drawnBody(t *testing.T) {
	t.Run("should add the reals of a body in the direction drawn for it, so that two runs give two sums and SQLite one", func(t *testing.T) {
		d := newDuo(t, 0, "create table f (k int primary key, x real) strict, without rowid",
			"insert into f values (1, 0.1), (2, 1e100), (3, 0.3), (4, -1e100), (5, 1e16), (6, 0.7), (7, 1e84), (8, -1e84)")
		const src = "select sum(m) from (select k, max(x) as m from f group by k)"
		sums := map[string]bool{}
		for seed := range uint64(32) {
			d.i.e.SetSeed(seed)
			got := d.i.query(src)
			is.Equal(t, "", got.err)
			sums[got.rows[0]] = true
		}
		is.Equal(t, 2, len(sums), fmt.Sprint(sums))
		want := d.o.run(t, src)
		is.True(t, sums[want.rows[0]], fmt.Sprint(sums, want.rows))
	})
}
