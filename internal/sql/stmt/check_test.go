package stmt_test

import (
	"errors"
	"flag"
	"fmt"
	"maps"
	"math"
	"os"
	"reflect"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/corpus"
	"maragu.dev/s4ql/internal/sql/oracle"
	"maragu.dev/s4ql/internal/sql/parsetest"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/sql/token"
	"maragu.dev/s4ql/internal/sqlite"
)

// slow reports whether the tests run with -short, the race detector, or the address sanitizer, which
// make them several times slower: the tests on many texts then use a tenth of them.
func slow() bool {
	return testing.Short() || raceEnabled || asanEnabled
}

// every nth of sqls.
func every(sqls []string, n int) []string {
	var some []string
	for i := 0; i < len(sqls); i += n {
		some = append(some, sqls[i])
	}
	return some
}

var seed = flag.Uint64("seed", 0, "seed of the mutants and of the generators")

// outcome of [verify].
type outcome int

const (
	preparse outcome = iota
	syntaxError
	notSupported
	supported
	noStatement
	syntaxNotSaid
	notSupportedNotSaid
)

func (o outcome) String() string {
	return [...]string{"rejected before parsing", "syntax error", "not supported", "supported", "no statement",
		"syntax error where SQLite does not say", "not supported where SQLite does not say"}[o]
}

// aliasedGroups reports whether a select of s names an alias in its GROUP BY.
func aliasedGroups(s stmt.Statement) bool {
	var within func(s *stmt.Select) bool
	within = func(s *stmt.Select) bool {
		return s.AliasedGroups() || slices.ContainsFunc(s.Bodies(), func(b *stmt.Body) bool {
			return b != nil && (within(b.Select) || slices.ContainsFunc(b.Arms, func(a stmt.Arm) bool { return within(a.Select) }))
		}) || slices.ContainsFunc(s.Subqueries, func(s stmt.Select) bool { return within(&s) })
	}
	switch s := s.(type) {
	case *stmt.Select:
		return within(s)
	case *stmt.Update:
		return slices.ContainsFunc(s.Subqueries, func(s stmt.Select) bool { return within(&s) })
	case *stmt.Delete:
		return slices.ContainsFunc(s.Subqueries, func(s stmt.Select) bool { return within(&s) })
	}
	return false
}

// verify the answer of [stmt.Check] on src against SQLite: text that is not UTF-8 or that has a NUL
// byte is not supported, at its first such byte; a syntax error of SQLite is given exactly, with its
// result codes; a text that SQLite parses is never a syntax error; a "not supported" error has the
// form that the README gives, with a name from its vocabulary; a text without a statement holds only
// spaces, comments, and semicolons; and a supported statement does in SQLite what it says.
func verify(t testing.TB, src string) (outcome, stmt.Statement) {
	t.Helper()
	s, err := stmt.Check(src)
	// A select whose GROUP BY names an alias holds a pointer to what is left to do, and a body is one.
	shown := func(s stmt.Statement, err error) string {
		return regexp.MustCompile(`0x[0-9a-f]{6,}`).ReplaceAllString(fmt.Sprint(s, err), "pointer")
	}
	if s2, err2 := stmt.Check(src); shown(s2, err2) != shown(s, err) || !aliasedGroups(s) && !reflect.DeepEqual(s2, s) {
		t.Fatalf("%q: two calls give %v %v and %v %v", src, s, err, s2, err2)
	}
	var se *sqlerr.Error
	var ne *stmt.NotSupportedError
	if errors.As(err, &ne) {
		checkNotSupported(t, src, err, ne)
	}

	if at, what := badText(src); at >= 0 {
		if ne == nil || ne.What != what || ne.Offset != at {
			t.Fatalf("%q: gives %v, want not supported %v at %v", src, err, what, at)
		}
		return preparse, nil
	}
	if ne != nil && (ne.What == "NUL byte" || ne.What == "invalid UTF-8") {
		t.Fatalf("%q: gives %v, but the text is valid UTF-8 without a NUL byte", src, err)
	}

	v := oracle.Judge(src)
	switch {
	case errors.As(err, &se):
		if se.Code != 1 || se.ExtendedCode != 1 || !oracle.IsSyntaxMessage(se.Message) {
			t.Fatalf("%q: gives the syntax error %+v", src, se)
		}
		if v.Kind == oracle.NotSaid && v.Reason != oracle.Unsettled && v.Reason != oracle.NotParsed {
			// An error that one of SQLite's grammar actions or a limit of its parser raised came before
			// the syntax error, or may have replaced it: the known gap of the README.
			return syntaxNotSaid, nil
		}
		if v.Kind != oracle.SyntaxError || v.Message != se.Message || v.Code != 1 {
			t.Fatalf("%q: gives the syntax error %+v, SQLite gives %+v", src, se, v)
		}
		return syntaxError, nil
	case ne != nil:
		if v.Kind == oracle.SyntaxError {
			t.Fatalf("%q: gives %v, SQLite gives the syntax error %q", src, err, v.Message)
		}
		if v.Kind == oracle.NotSaid {
			// SQLite does not say whether the text parses, so nothing holds the answer to SQLite's.
			return notSupportedNotSaid, nil
		}
		return notSupported, nil
	case err != nil:
		t.Fatalf("%q: gives the error %v of type %T", src, err, err)
	case s == nil:
		if v.Kind == oracle.SyntaxError || !onlySpace(src) {
			t.Fatalf("%q: gives no statement, SQLite gives %+v", src, v)
		}
		return noStatement, nil
	}
	// SQLite refuses a table with an error of its columns while it parses, which stops it early.
	if c, ok := s.(*stmt.CreateTable); ok && c.ColumnsError() != nil {
		if v.Kind != oracle.NotSaid || v.Reason != oracle.StoppedEarly || v.Message != c.ColumnsError().Message {
			t.Fatalf("%q: is supported with the error %q of its columns, SQLite gives %+v", src, c.ColumnsError(), v)
		}
	} else if a, ok := s.(*stmt.AddColumn); ok && a.TextError() != nil && v.Kind == oracle.NotSaid && v.Reason == oracle.StoppedEarly {
		// SQLite refuses a default that is not constant, and a REFERENCES with several columns, when it has
		// read what follows it.
		if e := a.TextError(); v.Message != e.Message {
			t.Fatalf("%q: is supported with the error %q of its column, SQLite gives %+v", src, e, v)
		}
	} else if i, ok := s.(*stmt.Insert); ok && i.RowsError() != nil && v.Kind == oracle.NotSaid && v.Reason == oracle.StoppedEarly {
		// SQLite counts the values of rows of literals while it parses, which stops it early too.
		if v.Message != i.RowsError().Message {
			t.Fatalf("%q: is supported with the error %q of its rows, SQLite gives %+v", src, i.RowsError(), v)
		}
	} else if sel, ok := s.(*stmt.Select); ok && sel.WithError() != nil && v.Kind == oracle.NotSaid && v.Reason == oracle.StoppedEarly {
		// SQLite finds two common table expressions of one name while it parses, which stops it early too.
		if v.Message != sel.WithError().Message {
			t.Fatalf("%q: is supported with the error %q of its WITH, SQLite gives %+v", src, sel.WithError(), v)
		}
	} else if v.Kind != oracle.Parses {
		t.Fatalf("%q: is supported, SQLite gives %+v", src, v)
	}
	if schemaWord.MatchString(src) {
		checkSchemaMeaning(t, src, s)
		return supported, s
	}
	checkMeaning(t, src, s)
	return supported, s
}

// badText gives the offset of the first NUL byte or byte that is not valid UTF-8 in src, and which it
// is, or -1.
func badText(src string) (int, string) {
	nul := strings.IndexByte(src, 0)
	if nul < 0 {
		nul = len(src)
	}
	if !utf8.ValidString(src[:nul]) {
		for i, r := range src[:nul] {
			if r == utf8.RuneError {
				if _, n := utf8.DecodeRuneInString(src[i:]); n == 1 {
					return i, "invalid UTF-8"
				}
			}
		}
	}
	if nul < len(src) {
		return nul, "NUL byte"
	}
	return -1, ""
}

// onlySpace reports whether src holds nothing but spaces, comments, and semicolons.
func onlySpace(src string) bool {
	for _, tk := range token.Tokens(src) {
		if tk.Kind != token.Space && tk.Kind != token.Comment && tk.Kind != token.Semi {
			return false
		}
	}
	return true
}

var messageForm = regexp.MustCompile(`(?s)^s4ql: not supported: (.+) \(at offset (\d+)\)$`)

// checkNotSupported: the error matches [stmt.ErrNotSupported], its message has the form of the
// README, its name is in the README's vocabulary, and its offset is where a token starts or ends.
func checkNotSupported(t testing.TB, src string, err error, ne *stmt.NotSupportedError) {
	t.Helper()
	m := messageForm.FindStringSubmatch(err.Error())
	if !errors.Is(err, stmt.ErrNotSupported) || m == nil || m[1] != ne.What || m[2] != fmt.Sprint(ne.Offset) {
		t.Fatalf("%q: the error %q does not have the form of not supported", src, err)
	}
	if !inVocabulary(t, ne.What) {
		t.Fatalf("%q: %q is not in the vocabulary of the README", src, ne.What)
	}
	if _, bad := badText(src); bad != "" {
		return
	}
	for _, tk := range token.Tokens(src) {
		if tk.Kind == token.Comment && (ne.What == "comment /*; at the end of CREATE INDEX" || ne.What == "comment at the end of ALTER TABLE ADD COLUMN; put it after a semicolon") && tk.Offset == ne.Offset {
			return
		}
		if tk.Kind != token.Space && tk.Kind != token.Comment && (tk.Offset == ne.Offset || tk.Offset+tk.Len == ne.Offset) {
			return
		}
	}
	t.Fatalf("%q: the offset %v is neither the start nor the end of a token", src, ne.Offset)
}

// readVocabulary of the "not supported" errors: the names in the first column of the tables of the
// section "Not supported" of the README.
var readVocabulary = sync.OnceValues(func() (map[string]bool, error) {
	b, err := os.ReadFile("README.md")
	if err != nil {
		return nil, err
	}
	_, section, _ := strings.Cut(string(b), "\n## Not supported\n")
	section, _, _ = strings.Cut(section, "\n## ")
	names := map[string]bool{}
	row := regexp.MustCompile("^\\| `([^`]+)` \\|")
	for _, line := range strings.Split(section, "\n") {
		if m := row.FindStringSubmatch(line); m != nil {
			names[m[1]] = true
		}
	}
	return names, nil
})

// vocabulary of the "not supported" errors, from [readVocabulary].
func vocabulary(t testing.TB) map[string]bool {
	t.Helper()
	names, err := readVocabulary()
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// parameterParts of the names of refusals of parameters: what they take from the text, and what the README has
// in its place.
var parameterParts = []struct {
	parts *regexp.Regexp
	name  string
}{
	{regexp.MustCompile(`^parameters of two kinds, \S+ and \S+;`), "parameters of two kinds, ? and :a;"},
	{regexp.MustCompile(`^parameter \S+, which is number \d+ (.*)$`), "parameter $$2, which is number 1 $1"},
	{regexp.MustCompile(`(starts with 0; write \?)\d+$`), "${1}1"},
	{regexp.MustCompile(`write one such as [@$]name`), "write one such as :name"},
}

// writtenPath ends the name of a refusal that writes a path of a JSON document.
var writtenPath = regexp.MustCompile(`(?s)( this path): '\$.*'$`)

// inVocabulary reports whether the README has the name what of a refusal, or has it and, after it, what
// it says that a refusal in VALUES adds. The README has the name of one that writes a path without the
// path, and that of one of the schema as [schemaRefusal] gives it.
func inVocabulary(t testing.TB, what string) bool {
	t.Helper()
	names := vocabulary(t)
	what, _, _ = strings.Cut(what, "; a statement has parameters of one kind, so where ")
	for _, p := range parameterParts {
		what = p.parts.ReplaceAllString(what, p.name)
	}
	what = writtenPath.ReplaceAllString(what, "$1")
	what, instead, _ := strings.Cut(schemaRefusal(what), "; ")
	return names[what+"; "+instead] || names[what] && (instead == "" || names["; "+instead])
}

// counts of outcomes, for the log of a test.
type counts map[outcome]int

func (c counts) String() string {
	var parts []string
	for o := preparse; o <= notSupportedNotSaid; o++ {
		parts = append(parts, fmt.Sprintf("%v %v", c[o], o))
	}
	return strings.Join(parts, ", ")
}

// excused requires, in a run of all the texts with the default flags, that of the counts c exactly
// syntax are syntax errors and exactly notSupported are texts that are not supported, where SQLite
// does not say, which [oracle.Judge] excuses from the comparison with SQLite. A change of the oracle
// or of the pass that excuses more texts, or that moves a text from one outcome to the other, would
// otherwise pass unseen. The run is the same on every machine, so the numbers are exact.
func excused(t *testing.T, c counts, syntax, notSupported int) {
	t.Helper()
	if slow() {
		return
	}
	for _, name := range []string{"seed", "grammar", "generated", "mutants"} {
		if f := flag.Lookup(name); f.Value.String() != f.DefValue {
			return
		}
	}
	for _, e := range []struct {
		what string
		o    outcome
		want int
	}{
		{"syntax errors", syntaxNotSaid, syntax},
		{"not supported", notSupportedNotSaid, notSupported},
	} {
		if got := c[e.o]; got != e.want {
			t.Errorf("%v texts are %v where SQLite does not say, which the tests excuse from the comparison with SQLite, but the test pins %v. The number may be changed only on purpose: find out why it changed, and change it here and in the README of the package, with the reason.", got, e.what, e.want)
		}
	}
}

// verifyAll texts, and log the counts of the outcomes and the supported texts by their kind of
// statement, with a few of each, and give the counts. Of a text that is rejected before it is
// parsed, the part before its first NUL byte or byte that is not UTF-8 is verified too.
func verifyAll(t *testing.T, sqls []string) counts {
	t.Helper()
	c := counts{}
	byKind := map[string][]string{}
	n := 0
	var one func(string)
	one = func(sql string) {
		n++
		o, s := verify(t, sql)
		c[o]++
		if o == supported {
			kind := fmt.Sprintf("%T", s)
			byKind[kind] = append(byKind[kind], sql)
		}
		if at, _ := badText(sql); o == preparse {
			one(sql[:at])
		}
	}
	for _, sql := range sqls {
		one(sql)
	}
	t.Logf("%v texts, and %v with the parts before a byte rejected before parsing: %v", len(sqls), n, c)
	kinds := slices.Sorted(maps.Keys(byKind))
	for _, k := range kinds {
		t.Logf("supported, %v: %v, for example:", k, len(byKind[k]))
		for _, sql := range byKind[k][:min(5, len(byKind[k]))] {
			t.Logf("  %q", sql)
		}
	}
	return c
}

func corpusSQL() []string {
	var sqls []string
	for _, e := range corpus.All() {
		sqls = append(sqls, e.SQL)
	}
	return sqls
}

// TestCheck_corpus checks the pass against SQLite on the corpus.
func TestCheck_corpus(t *testing.T) {
	sqls := corpusSQL()
	if slow() {
		sqls = every(sqls, 10)
	}
	excused(t, verifyAll(t, sqls), 42, 187)
}

// TestCheck_corpusMutants checks the pass against SQLite on one-token mutants of the corpus.
func TestCheck_corpusMutants(t *testing.T) {
	entries := corpusSQL()
	if slow() {
		entries = every(entries, 10)
	}
	var sqls []string
	for i, sql := range entries {
		sqls = append(sqls, parsetest.Mutants(sql, *seed+uint64(i), 1)...)
	}
	excused(t, verifyAll(t, sqls), 66, 165)
}

var grammarCount = flag.Int("grammar", 20000, "sentences of the grammar in TestCheck_grammar")

// readGrammar of SQLite from the parser's copy of parse.y.
func readGrammar(t testing.TB) *parsetest.Grammar {
	t.Helper()
	b, err := os.ReadFile("../parser/testdata/parse.y")
	is.NotError(t, err)
	g, err := parsetest.ParseGrammar(string(b))
	is.NotError(t, err)
	return g
}

// TestCheck_grammar checks the pass against SQLite on random sentences of SQLite's grammar, and a
// mutant of each.
func TestCheck_grammar(t *testing.T) {
	n := *grammarCount
	if slow() {
		n /= 10
	}
	gen := parsetest.NewGenerator(readGrammar(t), *seed)
	var sqls []string
	for i := range n {
		s := gen.Sentence("input", 4+gen.IntN(40))
		sqls = append(sqls, s)
		sqls = append(sqls, parsetest.Mutants(s, *seed+uint64(i), 1)...)
	}
	excused(t, verifyAll(t, sqls), 2356, 1473)
}

// FuzzCheck checks the pass against SQLite on any text.
func FuzzCheck(f *testing.F) {
	// Seed the pass with both grouped openings and their refusals.
	q, err := stmttest.NewSequence(stmttest.Aggregates.Seed(6))
	if err != nil {
		f.Fatal(err)
	}
	for range q.OpeningLen() {
		c := q.Next()
		if strings.Contains(c.Src, " group by ") {
			f.Add(c.Src)
		}
	}
	for i, sql := range corpusSQL() {
		if i%25 == 0 {
			f.Add(sql)
		}
	}
	for _, src := range []string{
		"select sum(i + ?), avg(r) + sum(i), avg(null) from t",
		"select count(*) from t group by k",
		"select g from t group by g having sum(max(k)) > 1",
		"select k from t where count(*)>0 having k=1",
		"select * from t having count(*) > 0",
		"select k from t where k=(select g from u group by g having min(k)>?)",
		"select count(*) from t having count(*) > 1",
		"select g, j + sum(k) from t where k > ? group by g,j having max(k) > ? and g is not null order by j,g limit ?",
		"select g from t group by g having count(*) in (1, 2)",
		"select * from t where k = (select k from u group by k)",
		"select k from t where k = (select count(*) from u group by g having max(j) > ? order by g limit 1)",
		"select sum(9223372036854775807) from t",
		"delete from t where k = (select sum(-9223372036854775808) from u)",
		"select k from t where (select avg(i) + sum(r) from u) > k",
		"select k from t where (select count(*) from u) > k",
		"select max(k) from t where a = (select max(b) + min(c) as m from u where k > ?)",
		"update t set k = ? where a = (select min(lower(s)) from u where b = ?)",
		"delete from t where k < (select count(k) from t where b = ?)",
		"insert into t (a, b, c) values (?3, ?1, ?3) on conflict (a) do update set b = ?2 + excluded.b",
		"select :x, a + :x from t where a = :y and b like :z escape :e order by a limit :n",
		"with x as (select a from t where b = @b), y as (select @c, @b) select a from x where a = @d",
		"select a + $1, count(*) from t group by a + $1 having count(*) > $2",
		"select a from t where b in (:a, @a) or c = $2",
		"select ? as n from t group by 0, 1",
		"select * from t where k = (select count(*) from u where max(b) = 1)",
		"select * from t where k = (select min(count(*)) from u)",
		"alter table t add n int default (cast('12' as int)) not null", "alter table t add n int default (-cast(cast(1.9 as int) as int))", "alter table t add n int default (cast(null as int)) not null", "alter table t add s text default (cast(upper('a') as text))",
		"alter table t add n int default (a) not null",
		`alter table t add "s4ql k" int`,
		"alter table t add b blob default (randomblob(500000000)) not null",
	} {
		f.Add(src)
	}
	for _, c := range insertSelects {
		f.Add(c.src)
	}
	for _, c := range checkCases {
		f.Add(c.src)
	}
	g := newGenerator(f, 1)
	for range 200 {
		src, _ := g.Statement()
		f.Add(src)
	}
	f.Fuzz(func(t *testing.T, src string) {
		verify(t, src)
	})
}

// checkCase is a text and what [stmt.Check] gives for it.
type checkCase struct {
	name string
	src  string
	// want is the statement, or nil.
	want stmt.Statement
	// conditions of the statement, as [conditionTree] writes them, in place of want.
	conditions string
	// err is the message of the error, or "".
	err string
}

func name(raw, value string, offset int) stmt.Name {
	return stmt.Name{Raw: raw, Value: value, Offset: offset}
}

// checkCases pin the definition of slice 1 in the README: each supported form, and the near misses
// with their exact errors.
var checkCases = []checkCase{
	// The supported forms.
	{name: "create table", src: "create table t1 (v1 int primary key) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 58}, Table: name("t1", "t1", 13), Columns: []stmt.Column{{Name: name("v1", "v1", 17), Type: stmt.TypeInt, PrimaryKey: true}}}},
	{name: "create table with the options in the other order, keywords in upper case, and a semicolon",
		src:  `CREATE TABLE "T""1" (V1 INT PRIMARY KEY) WITHOUT ROWID, STRICT;`,
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 63}, Table: name(`"T""1"`, `T"1`, 13), Columns: []stmt.Column{{Name: name("V1", "V1", 21), Type: stmt.TypeInt, PrimaryKey: true}}}},
	{name: "create table with comments in every gap", src: "/*a*/create/*b*/table--c\nt(v/**/Int primary\tkey)strict,without rowid--d",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 5, End: 68}, Table: name("t", "t", 25), Columns: []stmt.Column{{Name: name("v", "v", 27), Type: stmt.TypeInt, PrimaryKey: true}}}},
	{name: "create table named by a keyword", src: "create table abort (key int primary key) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 62}, Table: name("abort", "abort", 13), Columns: []stmt.Column{{Name: name("key", "key", 20), Type: stmt.TypeInt, PrimaryKey: true}}}},
	{name: "create table with a name of non-ASCII letters", src: `create table "é" (été int primary key) strict, without rowid`,
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 63}, Table: name(`"é"`, "é", 13), Columns: []stmt.Column{{Name: name("été", "été", 19), Type: stmt.TypeInt, PrimaryKey: true}}}},
	{name: "insert", src: "insert into t1 (v1) values (1)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 30}, Table: name("t1", "t1", 12), Columns: []stmt.Name{name("v1", "v1", 16)}, Values: []stmt.Term{{Value: stmt.Integer(1), Span: stmt.Span{Start: 28, End: 29}}}}},
	{name: "insert of the largest integer", src: "insert into t (v) values (9223372036854775807)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 46}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Integer(9223372036854775807), Span: stmt.Span{Start: 26, End: 45}}}}},
	{name: "insert of the smallest integer", src: "insert into t (v) values (-9223372036854775808)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 47}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Integer(-9223372036854775808), Span: stmt.Span{Start: 26, End: 46}}}}},
	{name: "insert of a negative integer with a comment after the sign", src: "insert into t (v) values (- /* x */ 5)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 38}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Integer(-5), Span: stmt.Span{Start: 26, End: 37}}}}},
	{name: "insert of an integer with leading zeros", src: `insert into "t" ("v") values (-000000000000000000000000009223372036854775808);`,
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 78}, Table: name(`"t"`, "t", 12), Columns: []stmt.Name{name(`"v"`, "v", 17)}, Values: []stmt.Term{{Value: stmt.Integer(-9223372036854775808), Span: stmt.Span{Start: 30, End: 76}}}}},
	{name: "insert of zero with a sign", src: "insert into t (v) values (-0)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 29}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Integer(0), Span: stmt.Span{Start: 26, End: 28}}}}},
	{name: "insert of a parameter", src: "insert into t1 (v1) values (?)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 30}, Table: name("t1", "t1", 12), Columns: []stmt.Name{name("v1", "v1", 16)}, Values: []stmt.Term{{Parameter: 1, Span: stmt.Span{Start: 28, End: 29}}}}},
	{name: "insert of a parameter with comments around it and a semicolon", src: "INSERT INTO t (v) VALUES (/* a */?--b\n);",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 40}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Parameter: 1, Span: stmt.Span{Start: 33, End: 34}}}}},
	{name: "select", src: "select * from t1",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 16}, Table: name("t1", "t1", 14)}},
	{name: "select with semicolons and a comment after it", src: "SELECT*FROM\"a b\";;; -- end",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 17}, Table: name(`"a b"`, "a b", 11)}},
	{name: "drop table", src: "drop table t1",
		want: &stmt.DropTable{Span: stmt.Span{Start: 0, End: 13}, Table: name("t1", "t1", 11)}},
	{name: "drop table after empty statements", src: " ;; drop table \"sqlite\"",
		want: &stmt.DropTable{Span: stmt.Span{Start: 4, End: 23}, Table: name(`"sqlite"`, "sqlite", 15)}},

	// No statement.
	{name: "empty text", src: ""},
	{name: "spaces, comments, and semicolons", src: " ; /* x */ ;; -- y\n\t"},
	{name: "an unterminated comment", src: "/* x"},

	// Before parsing.
	{name: "NUL byte", src: "select * from t\x00", err: "s4ql: not supported: NUL byte (at offset 15)"},
	{name: "NUL byte before a syntax error", src: "\x00select", err: "s4ql: not supported: NUL byte (at offset 0)"},
	{name: "invalid UTF-8", src: "select * from \"\xff\"", err: "s4ql: not supported: invalid UTF-8 (at offset 15)"},
	{name: "a surrogate in UTF-8", src: "select * from \"\xed\xa0\x80\"", err: "s4ql: not supported: invalid UTF-8 (at offset 15)"},
	{name: "invalid UTF-8 before a NUL byte", src: "selec\xc0\x00 t", err: "s4ql: not supported: invalid UTF-8 (at offset 5)"},
	{name: "invalid UTF-8 in a comment", src: "-- \xff\nselect * from t", err: "s4ql: not supported: invalid UTF-8 (at offset 3)"},

	// Syntax errors.
	{name: "syntax error", src: "selec * from t", err: `near "selec": syntax error`},
	{name: "incomplete input", src: "create table t1 (v1 int primary key) strict, without", err: "incomplete input"},
	{name: "syntax error in a statement that is not supported", src: "create view v as select 1 + where", err: `near "where": syntax error`},
	{name: "syntax error after a statement that is not supported", src: "create table t (v1 int primary key) strict without rowid", err: `near "without": syntax error`},
	{name: "unrecognized token", src: "insert into t (v) values (1_)", err: `unrecognized token: "1_"`},

	// More than one statement.
	{name: "second statement", src: "select * from t; select * from t", err: "s4ql: not supported: second statement (at offset 17)"},
	{name: "second statement with a syntax error", src: "drop table t;selec", err: "s4ql: not supported: second statement (at offset 13)"},
	{name: "second statement after comments", src: "drop table t; -- x\n/* y */ ; begin", err: "s4ql: not supported: second statement (at offset 29)"},
	{name: "first statement not supported before a second one", src: "drop table main.t; drop table t", err: "s4ql: not supported: schema name (at offset 11)"},
	{name: "first statement a syntax error before a second one", src: "drop tabl t; drop table t", err: `near "tabl": syntax error`},
	{name: "the two tokens of /* at the end", src: "drop table t; /*", err: "s4ql: not supported: second statement (at offset 14)"},

	// Commands that are not supported.
	{name: "begin", src: "begin", err: "s4ql: not supported: BEGIN (at offset 0)"},
	{name: "create view", src: "create view v as select 1", err: "s4ql: not supported: CREATE VIEW (at offset 0)"},
	{name: "explain", src: "explain select * from t", err: "s4ql: not supported: EXPLAIN (at offset 0)"},
	{name: "explain query plan", src: "explain query plan select * from t", err: "s4ql: not supported: EXPLAIN QUERY PLAN (at offset 0)"},
	{name: "a statement after spaces nested deeper than the parser's limit", src: " ;\nselect " + strings.Repeat("(", 2500) + "1" + strings.Repeat(")", 2500),
		err: "s4ql: not supported: statement beyond a limit of the parser (at offset 3)"},
	{name: "a statement nested deeper than the parser's limit", src: "select " + strings.Repeat("(", 2500) + "1" + strings.Repeat(")", 2500),
		err: "s4ql: not supported: statement beyond a limit of the parser (at offset 0)"},

	// Names.
	{name: "a name in brackets", src: "select * from [t]", err: "s4ql: not supported: name in brackets (at offset 14)"},
	{name: "a name in backticks", src: "drop table `t`", err: "s4ql: not supported: name in backticks (at offset 11)"},
	{name: "a single-quoted name", src: "create table 't' (v int primary key) strict, without rowid", err: "s4ql: not supported: single-quoted name (at offset 13)"},
	{name: "a single-quoted column name", src: "create table t ('v' int primary key) strict, without rowid", err: "s4ql: not supported: single-quoted name (at offset 16)"},
	{name: "a single-quoted column name in insert", src: "insert into t ('v') values (1)", err: "s4ql: not supported: single-quoted name (at offset 15)"},
	{name: "an empty table name", src: `create table "" (v int primary key) strict, without rowid`, err: "s4ql: not supported: empty name (at offset 13)"},
	{name: "an empty column name", src: `create table t ("" int primary key) strict, without rowid`, err: "s4ql: not supported: empty name (at offset 16)"},
	{name: "an empty table name in insert", src: `insert into "" (v) values (1)`, err: "s4ql: not supported: empty name (at offset 12)"},
	{name: "an empty column name in insert", src: `insert into t ("") values (1)`, err: "s4ql: not supported: empty name (at offset 15)"},
	{name: "an empty table name in select", src: `select * from ""`, err: "s4ql: not supported: empty name (at offset 14)"},
	{name: "an empty table name in drop table", src: `drop table ""`, err: "s4ql: not supported: empty name (at offset 11)"},
	{name: "an empty table name after a schema name", src: `insert into main."" (v) values (1)`, err: "s4ql: not supported: schema name (at offset 12)"},
	{name: "a table name that starts with sqlite_", src: "delete from sqlite_schema", err: "s4ql: not supported: reserved table name (at offset 12)"},
	{name: "a table name that starts with sqlite_ in another case", src: `drop table "SQLite_x"`, err: "s4ql: not supported: reserved table name (at offset 11)"},
	{name: "a table name that starts with s4ql_", src: "insert into S4QL_t (v) values (1)", err: "s4ql: not supported: reserved table name (at offset 12)"},
	{name: "a table name that starts with s4ql_ in create table", src: "create table s4ql_t (v int primary key) strict, without rowid", err: "s4ql: not supported: reserved table name (at offset 13)"},
	{name: "a column name that starts with sqlite_", src: "create table t (sqlite_v int primary key) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 63}, Table: name("t", "t", 13), Columns: []stmt.Column{{Name: name("sqlite_v", "sqlite_v", 16), Type: stmt.TypeInt, PrimaryKey: true}}}},
	{name: "the name of a virtual table of SQLite", src: "select * from json_each", err: "s4ql: not supported: name of a virtual table of SQLite (at offset 14)"},
	{name: "the name of a PRAGMA's virtual table", src: `drop table "PRAGMA_table_list"`, err: "s4ql: not supported: name of a virtual table of SQLite (at offset 11)"},
	{name: "the name of a virtual table of JSONB", src: "insert into JSONB_TREE (v) values (1)", err: "s4ql: not supported: name of a virtual table of SQLite (at offset 12)"},
	{name: "a name with pragma_ that is no PRAGMA", src: "select * from pragma_x", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 22}, Table: name("pragma_x", "pragma_x", 14)}},
	{name: "a schema name", src: "select * from main.t", err: "s4ql: not supported: schema name (at offset 14)"},

	// CREATE TABLE.
	{name: "temp", src: "create temp table t (v int primary key) strict, without rowid", err: "s4ql: not supported: TEMP (at offset 7)"},
	{name: "as select", src: "create table t as select 1", err: "s4ql: not supported: CREATE TABLE AS (at offset 15)"},
	{name: "no options", src: "create table t (v int primary key)", err: "s4ql: not supported: table without STRICT and WITHOUT ROWID (at offset 34)"},
	{name: "strict alone", src: "create table t (v int primary key) strict;", err: "s4ql: not supported: table without WITHOUT ROWID (at offset 41)"},
	{name: "without rowid alone", src: "create table t (v int primary key) without rowid", err: "s4ql: not supported: table without STRICT (at offset 48)"},
	{name: "strict twice", src: "create table t (v int primary key) strict, strict, without rowid", err: "s4ql: not supported: table option (at offset 43)"},
	{name: "without rowid twice", src: "create table t (v int primary key) without rowid, without rowid", err: "s4ql: not supported: table option (at offset 50)"},
	{name: "a third option", src: "create table t (v int primary key) strict, without rowid, strict", err: "s4ql: not supported: table option (at offset 56)"},
	{name: "an empty first option and an unknown option", src: "create table t (v int primary key), foo", err: "s4ql: not supported: empty table option (at offset 34)"},
	{name: "an empty first option", src: "create table t (v int primary key), strict, without rowid", err: "s4ql: not supported: empty table option (at offset 34)"},
	{name: "an unknown option", src: "create table t (v int primary key) strict, without rowid, foo", err: "s4ql: not supported: table option (at offset 56)"},
	{name: "rowid in quotes", src: `create table t (v int primary key) strict, without "rowid"`, err: "s4ql: not supported: table option (at offset 51)"},
	{name: "strict in quotes", src: `create table t (v int primary key) "strict", without rowid`, err: "s4ql: not supported: table option (at offset 35)"},
	{name: "the type integer", src: "create table t (v integer primary key) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 60}, Table: name("t", "t", 13), Columns: []stmt.Column{{Name: name("v", "v", 16), Type: stmt.TypeInteger, PrimaryKey: true}}}},
	{name: "the type real in upper case", src: "CREATE TABLE t (v REAL PRIMARY KEY) STRICT, WITHOUT ROWID",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 57}, Table: name("t", "t", 13), Columns: []stmt.Column{{Name: name("v", "v", 16), Type: stmt.TypeReal, PrimaryKey: true}}}},
	{name: "the type text in mixed case", src: "create table t (v Text primary key) without rowid, strict",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 57}, Table: name("t", "t", 13), Columns: []stmt.Column{{Name: name("v", "v", 16), Type: stmt.TypeText, PrimaryKey: true}}}},
	{name: "the type blob in mixed case", src: "create table t (v bLoB primary key) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 57}, Table: name("t", "t", 13), Columns: []stmt.Column{{Name: name("v", "v", 16), Type: stmt.TypeBlob, PrimaryKey: true}}}},
	{name: "text in quotes", src: `create table t (v "text" primary key) strict, without rowid`, err: "s4ql: not supported: column type other than INT, INTEGER, REAL, TEXT, or BLOB (at offset 18)"},
	{name: "blob in single quotes", src: `create table t (v 'blob' primary key) strict, without rowid`, err: "s4ql: not supported: column type other than INT, INTEGER, REAL, TEXT, or BLOB (at offset 18)"},
	{name: "a text with a size", src: "create table t (v text(10) primary key) strict, without rowid", err: "s4ql: not supported: column type other than INT, INTEGER, REAL, TEXT, or BLOB (at offset 22)"},
	{name: "integer of two words", src: "create table t (v integer unsigned primary key) strict, without rowid", err: "s4ql: not supported: column type other than INT, INTEGER, REAL, TEXT, or BLOB (at offset 26)"},
	{name: "a type that SQLite's STRICT table does not know", src: "create table t (v varchar primary key) strict, without rowid", err: "s4ql: not supported: column type other than INT, INTEGER, REAL, TEXT, or BLOB (at offset 18)"},
	{name: "double", src: "create table t (v double primary key) strict, without rowid", err: "s4ql: not supported: column type other than INT, INTEGER, REAL, TEXT, or BLOB (at offset 18)"},
	{name: "int in quotes", src: `create table t (v "int" primary key) strict, without rowid`, err: "s4ql: not supported: column type other than INT, INTEGER, REAL, TEXT, or BLOB (at offset 18)"},
	{name: "a type of two words", src: "create table t (v int generated always primary key) strict, without rowid", err: "s4ql: not supported: column type other than INT, INTEGER, REAL, TEXT, or BLOB (at offset 22)"},
	{name: "a type with a size", src: "create table t (v int(10) primary key) strict, without rowid", err: "s4ql: not supported: column type other than INT, INTEGER, REAL, TEXT, or BLOB (at offset 21)"},
	{name: "a type of two words that starts with int", src: "create table t (v int unsigned primary key) strict, without rowid", err: "s4ql: not supported: column type other than INT, INTEGER, REAL, TEXT, or BLOB (at offset 22)"},
	{name: "a type of two words that does not start with int", src: "create table t (v big int primary key) strict, without rowid", err: "s4ql: not supported: column type other than INT, INTEGER, REAL, TEXT, or BLOB (at offset 18)"},
	{name: "any", src: "create table t (v any primary key) strict, without rowid", err: "s4ql: not supported: column type other than INT, INTEGER, REAL, TEXT, or BLOB (at offset 18)"},
	{name: "no type", src: "create table t (v primary key) strict, without rowid", err: "s4ql: not supported: column without a type (at offset 18)"},
	{name: "a type with a size and no primary key", src: "create table t (v int(10)) strict, without rowid", err: "s4ql: not supported: column type other than INT, INTEGER, REAL, TEXT, or BLOB (at offset 21)"},
	{name: "a type of two words and no primary key", src: "create table t (v int unsigned) strict, without rowid", err: "s4ql: not supported: column type other than INT, INTEGER, REAL, TEXT, or BLOB (at offset 22)"},
	{name: "a constraint after primary key and a second column", src: "create table t (a int primary key autoincrement, b int) strict, without rowid", err: "s4ql: not supported: AUTOINCREMENT (at offset 34)"},
	{name: "a constraint after primary key and a table constraint", src: "create table t (a int primary key desc, check (a > 0)) strict, without rowid", err: "s4ql: not supported: ASC or DESC (at offset 34)"},
	{name: "no primary key", src: "create table t (v int) strict, without rowid", err: "s4ql: not supported: table without PRIMARY KEY (at offset 21)"},
	{name: "a constraint after primary key", src: "create table t (v int primary key unique) strict, without rowid", err: "s4ql: not supported: UNIQUE on the columns of the PRIMARY KEY; leave it out, since the key is unique (at offset 34)"},
	{name: "a constraint name", src: "create table t (v int constraint pk primary key) strict, without rowid", err: "s4ql: not supported: CONSTRAINT name (at offset 22)"},
	{name: "asc", src: "create table t (v int primary key asc) strict, without rowid", err: "s4ql: not supported: ASC or DESC (at offset 34)"},
	{name: "on conflict", src: "create table t (v int primary key on conflict fail) strict, without rowid", err: "s4ql: not supported: ON CONFLICT clause (at offset 34)"},
	{name: "autoincrement", src: "create table t (v int primary key autoincrement) strict, without rowid", err: "s4ql: not supported: AUTOINCREMENT (at offset 34)"},
	{name: "a second column without NOT NULL, which takes NULL", src: "create table t (v int primary key, w int) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 63}, Table: name("t", "t", 13), Columns: []stmt.Column{
			column("v", "v", 16, stmt.TypeInt, true, false), column("w", "w", 35, stmt.TypeInt, false, false)}}},
	{name: "a table constraint", src: "create table t (v int, primary key (v)) strict, without rowid",
		want: keyed("t", 13, 61, []stmt.Name{name("v", "v", 36)}, column("v", "v", 16, stmt.TypeInt, true, false))},
	{name: "a table constraint after the column", src: "create table t (v int primary key, check (v > 0)) strict, without rowid", err: "s4ql: not supported: table constraint (at offset 33)"},

	// INSERT.
	{name: "replace", src: "replace into t (v) values (1)", err: "s4ql: not supported: REPLACE; write ON CONFLICT (key) DO UPDATE SET, and set every column other than the key to its excluded.column, or DO NOTHING if there is no other column, and before it, for one row at a time and in the same transaction, delete every row with another key that has unique values of it, and delete the rows that reference the row ON DELETE CASCADE, and set the columns of those that do ON DELETE SET NULL to NULL, since REPLACE deletes the row and inserts a new one, which also has the default of a NOT NULL column in place of NULL (at offset 0)"},
	{name: "insert or replace", src: "insert or replace into t (v) values (1)", err: "s4ql: not supported: INSERT OR REPLACE; write ON CONFLICT (key) DO UPDATE SET, and set every column other than the key to its excluded.column, or DO NOTHING if there is no other column, and before it, for one row at a time and in the same transaction, delete every row with another key that has unique values of it, and delete the rows that reference the row ON DELETE CASCADE, and set the columns of those that do ON DELETE SET NULL to NULL, since REPLACE deletes the row and inserts a new one, which also has the default of a NOT NULL column in place of NULL (at offset 7)"},
	{name: "with and replace", src: "with c as (select 1) replace into t (v) values (1)", err: "s4ql: not supported: WITH clause; run its SELECT as a statement of its own and give what it reads as arguments (at offset 0)"},
	{name: "with", src: "with c as (select 1) insert into t (v) values (1)", err: "s4ql: not supported: WITH clause; run its SELECT as a statement of its own and give what it reads as arguments (at offset 0)"},
	{name: "an alias", src: "insert into t as u (v) values (1)", err: "s4ql: not supported: alias (at offset 14)"},
	{name: "an alias and no column list", src: "insert into t as u values (1)", err: "s4ql: not supported: alias (at offset 14)"},
	{name: "default values", src: "insert into t default values", err: "s4ql: not supported: DEFAULT VALUES; name one column and give its default in VALUES, and leave the others out (at offset 14)"},
	{name: "default values with a column list", src: "insert into t (v) default values", err: "s4ql: not supported: DEFAULT VALUES; name one column and give its default in VALUES, and leave the others out (at offset 18)"},
	{name: "two rows", src: "insert into t (v) values (1), (2)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 33}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Integer(1), Span: stmt.Span{Start: 26, End: 27}}}, More: [][]stmt.Term{{{Value: stmt.Integer(2), Span: stmt.Span{Start: 31, End: 32}}}}}},
	{name: "three rows with comments between them and a semicolon", src: "insert into t (v) values (1)/* a */,(2) , --b\n (3);",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 51}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Integer(1), Span: stmt.Span{Start: 26, End: 27}}}, More: [][]stmt.Term{{{Value: stmt.Integer(2), Span: stmt.Span{Start: 37, End: 38}}}, {{Value: stmt.Integer(3), Span: stmt.Span{Start: 48, End: 49}}}}}},
	{name: "rows of different numbers of values, which SQLite refuses before it looks the table up", src: "insert into t values (1, 2), (3), (4, 5, 6)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 43}, Table: name("t", "t", 12), Values: []stmt.Term{{Value: stmt.Integer(1), Span: stmt.Span{Start: 22, End: 23}}, {Value: stmt.Integer(2), Span: stmt.Span{Start: 25, End: 26}}}, More: [][]stmt.Term{{{Value: stmt.Integer(3), Span: stmt.Span{Start: 30, End: 31}}}, {{Value: stmt.Integer(4), Span: stmt.Span{Start: 35, End: 36}}, {Value: stmt.Integer(5), Span: stmt.Span{Start: 38, End: 39}}, {Value: stmt.Integer(6), Span: stmt.Span{Start: 41, End: 42}}}}}},
	{name: "a second row with an expression", src: "insert into t (v) values (1), (1 + 1)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 37}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Integer(1), Span: stmt.Span{Start: 26, End: 27}}},
			More: [][]stmt.Term{{ex(eop(stmt.ExprAdd, 31, 36, ev(stmt.Integer(1), 31, 32), ev(stmt.Integer(1), 35, 36)), 31, 36)}}}},
	{name: "a comma without a row after it", src: "insert into t (v) values (1),", err: "incomplete input"},
	{name: "a second row without values", src: "insert into t (v) values (1), ()", err: "near \")\": syntax error"},
	{name: "rows and a compound", src: "insert into t (v) values (1), (2) union all values (3)", err: "s4ql: not supported: VALUES in a compound SELECT; write SELECT with the values of one row, without FROM, once for each row, with the same operator before each (at offset 34)"},
	{name: "rows and an order", src: "insert into t (v) values (1), (2) order by 1", err: `near "order": syntax error`},
	{name: "insert or ignore", src: "insert or ignore into t (v) values (1)", err: "s4ql: not supported: INSERT OR IGNORE; write ON CONFLICT DO NOTHING, which skips a row for its key and its other unique values, while OR IGNORE also skips a row that has NULL in a NOT NULL column (at offset 7)"},
	{name: "insert or abort", src: "insert or abort into t (v) values (1)", err: "s4ql: not supported: INSERT OR ABORT; leave OR ABORT out, which is what INSERT does (at offset 7)"},
	{name: "insert or fail", src: "insert OR fail into t (v) values (1)", err: "s4ql: not supported: INSERT OR FAIL; if no row references a later one of the INSERT, insert each row in a statement of its own, in one transaction, with each value that a row or a default computes from the current time given as an argument, all from one reading of the clock, and stop at the first error, and then commit for a NOT NULL or a UNIQUE constraint, which keeps the rows before it, and roll back for any other error, such as that of a FOREIGN KEY, for which INSERT OR FAIL keeps no row either (at offset 7)"},
	{name: "insert or rollback", src: "insert or Rollback into t (v) values (1)", err: "s4ql: not supported: INSERT OR ROLLBACK; leave OR ROLLBACK out and roll the transaction back when INSERT fails (at offset 7)"},
	{name: "values with a compound", src: "insert into t (v) values (1) union select 2", err: "s4ql: not supported: VALUES in a compound SELECT; write SELECT with the values of one row, without FROM, once for each row, with the same operator before each (at offset 29)"},
	{name: "an upsert without a target", src: "insert into t (v) values (1) on conflict do nothing",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 51}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Span: stmt.Span{Start: 26, End: 27}, Value: stmt.Integer(1)}},
			Conflict: stmt.Conflict{Span: stmt.Span{Start: 29, End: 51}, Action: stmt.DoNothing}}},
	{name: "a plus sign", src: "insert into t (v) values (+1)", err: "s4ql: not supported: + sign; leave it out, which gives the same value (at offset 26)"},
	{name: "two signs", src: "insert into t (v) values (- -1)", err: "s4ql: not supported: second sign; compute the value in the application and pass it as a ? (at offset 28)"},
	{name: "a minus and a plus", src: "insert into t (v) values (-+1)", err: "s4ql: not supported: second sign; compute the value in the application and pass it as a ? (at offset 27)"},
	{name: "a minus and a bitwise not", src: "insert into t (v) values (-~1)", err: "s4ql: not supported: ~ operator; compute the value in the application and pass it as a ? (at offset 27)"},
	{name: "a minus and not", src: "insert into t (v) values (- not 1)", err: "s4ql: not supported: NOT operator; write the value that it gives, 0, 1, or NULL (at offset 28)"},
	{name: "a bitwise not", src: "insert into t (v) values (~1)", err: "s4ql: not supported: ~ operator; compute the value in the application and pass it as a ? (at offset 26)"},
	{name: "not", src: "insert into t (v) values (not 1)", err: "s4ql: not supported: NOT operator; write the value that it gives, 0, 1, or NULL (at offset 26)"},
	{name: "a hex literal", src: "insert into t (v) values (0x10)", err: "s4ql: not supported: hex literal; compute the value in the application and pass it as a ? (at offset 26)"},
	{name: "a negative hex literal", src: "insert into t (v) values (-0X10)", err: "s4ql: not supported: hex literal; compute the value in the application and pass it as a ? (at offset 27)"},
	{name: "a digit separator", src: "insert into t (v) values (1_000)", err: "s4ql: not supported: number with a digit separator; compute the value in the application and pass it as a ? (at offset 26)"},
	{name: "a number outside 64 bits", src: "insert into t (v) values (9223372036854775808)", err: "s4ql: not supported: integer outside 64 bits; compute the value in the application and pass it as a ? (at offset 26)"},
	{name: "a negative number outside 64 bits", src: "insert into t (v) values (-9223372036854775809)", err: "s4ql: not supported: integer outside 64 bits; compute the value in the application and pass it as a ? (at offset 27)"},
	{name: "a real", src: "insert into t (v) values (1.5)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 30}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Real(1.5), Span: stmt.Span{Start: 26, End: 29}}}}},
	{name: "a real without a digit before the point", src: "insert into t (v) values (.5)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 29}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Real(0.5), Span: stmt.Span{Start: 26, End: 28}}}}},
	{name: "a real without a digit after the point", src: "insert into t (v) values (1.)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 29}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Real(1), Span: stmt.Span{Start: 26, End: 28}}}}},
	{name: "a real with an exponent", src: "insert into t (v) values (1e3)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 30}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Real(1000), Span: stmt.Span{Start: 26, End: 29}}}}},
	{name: "a real with an exponent in upper case and its sign", src: "insert into t (v) values (1E+3)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 31}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Real(1000), Span: stmt.Span{Start: 26, End: 30}}}}},
	{name: "a real with a fraction and a negative exponent", src: "insert into t (v) values (1.5e-3)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 33}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Real(0.0015), Span: stmt.Span{Start: 26, End: 32}}}}},
	{name: "a negative real", src: "insert into t (v) values (-1.5)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 31}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Real(-1.5), Span: stmt.Span{Start: 26, End: 30}}}}},
	{name: "negative zero", src: "insert into t (v) values (-0.0)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 31}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Real(math.Copysign(0, -1)), Span: stmt.Span{Start: 26, End: 30}}}}},
	{name: "a real zero", src: "insert into t (v) values (0.0)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 30}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Real(0), Span: stmt.Span{Start: 26, End: 29}}}}},
	{name: "a negative real with a comment after the sign", src: "insert into t (v) values (- /* x */ 2.5e10)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 43}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Real(-2.5e10), Span: stmt.Span{Start: 26, End: 42}}}}},
	{name: "the largest real", src: "insert into t (v) values (1.7976931348623157e308)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 49}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Real(math.MaxFloat64), Span: stmt.Span{Start: 26, End: 48}}}}},
	{name: "the smallest real above zero", src: "insert into t (v) values (4.9e-324)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 35}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Real(math.SmallestNonzeroFloat64), Span: stmt.Span{Start: 26, End: 34}}}}},
	{name: "a real too small for a float, which is zero", src: "insert into t (v) values (1e-400)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 33}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Real(0), Span: stmt.Span{Start: 26, End: 32}}}}},
	{name: "a real with an exponent of more digits than SQLite reads", src: "insert into t (v) values (0.5e-1000000)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 39}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Real(0), Span: stmt.Span{Start: 26, End: 38}}}}},
	{name: "a real of more digits than SQLite reads, which it rounds otherwise than to the nearest float", src: "insert into t (v) values (3500000000000000.2500001)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 51}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Real(3500000000000000), Span: stmt.Span{Start: 26, End: 50}}}}},
	{name: "a real with leading and trailing zeros", src: "insert into t (v) values (00012.50)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 35}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Real(12.5), Span: stmt.Span{Start: 26, End: 34}}}}},
	{name: "an empty string", src: "insert into t (v) values ('')",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 29}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Text(""), Span: stmt.Span{Start: 26, End: 28}}}}},
	{name: "a string with a quote", src: "insert into t (v) values ('a''b')",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 33}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Text("a'b"), Span: stmt.Span{Start: 26, End: 32}}}}},
	{name: "a string of letters of more than one byte", src: "insert into t (v) values ('été')",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 34}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Text("été"), Span: stmt.Span{Start: 26, End: 33}}}}},
	{name: "a string that looks like a comment", src: "insert into t (v) values ('-- not a comment')",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 45}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Text("-- not a comment"), Span: stmt.Span{Start: 26, End: 44}}}}},
	{name: "a blob", src: "insert into t (v) values (x'6162')",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 34}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Blob("ab"), Span: stmt.Span{Start: 26, End: 33}}}}},
	{name: "a blob in upper and mixed case", src: "insert into t (v) values (X'aBcD')",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 34}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Blob{0xab, 0xcd}, Span: stmt.Span{Start: 26, End: 33}}}}},
	{name: "an empty blob", src: "insert into t (v) values (x'')",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 30}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Blob{}, Span: stmt.Span{Start: 26, End: 29}}}}},
	{name: "a string after a minus", src: "insert into t (v) values (-'a')", err: "s4ql: not supported: string after a sign; compute the value in the application and pass it as a ? (at offset 27)"},
	{name: "a blob after a minus", src: "insert into t (v) values (- x'01')", err: "s4ql: not supported: blob after a sign; compute the value in the application and pass it as a ? (at offset 28)"},
	{name: "a real that SQLite reads as an infinity", src: "insert into t (v) values (1e999)", err: "s4ql: not supported: infinite real number (at offset 26)"},
	{name: "a negative real that SQLite reads as an infinity", src: "insert into t (v) values (-1e999)", err: "s4ql: not supported: infinite real number (at offset 27)"},
	{name: "true", src: "insert into t (v) values (true)", err: "s4ql: not supported: TRUE or FALSE; write 1 or 0 (at offset 26)"},
	{name: "false after a minus", src: "insert into t (v) values (-FALSE)", err: "s4ql: not supported: TRUE or FALSE; write 1 or 0 (at offset 27)"},
	{name: "true in double quotes", src: `insert into t (v) values ("true")`,
		want: insertOf(33, []stmt.Name{name("v", "v", 15)}, ex(eq(`"true"`, "true", "", 26, 32), 26, 32))},
	{name: "true after a table name", src: "insert into t (v) values (t.true)",
		want: insertOf(33, []stmt.Name{name("v", "v", 15)}, ex(eq("t.true", "true", "t", 26, 32), 26, 32))},
	{name: "false after a minus and a table name", src: "insert into t (v) values (-t.false)",
		want: insertOf(35, []stmt.Name{name("v", "v", 15)}, ex(eneg(26, 34, eq("t.false", "false", "t", 27, 34)), 26, 34))},
	{name: "a concatenation", src: "insert into t (v) values ('a' || 'b')",
		want: insertOf(37, []stmt.Name{name("v", "v", 15)}, ex(eop(stmt.ExprConcat, 26, 36, ev(stmt.Text("a"), 26, 29), ev(stmt.Text("b"), 33, 36)), 26, 36))},
	{name: "a cast of a string", src: "insert into t (v) values (cast('1' as int))",
		want: insertOf(43, []stmt.Name{name("v", "v", 15)}, ex(ecall(stmt.FuncCastInteger, 26, 42, ev(stmt.Text("1"), 31, 34)), 26, 42))},
	{name: "a real after two minus signs", src: "insert into t (v) values (- -1.5)", err: "s4ql: not supported: second sign; compute the value in the application and pass it as a ? (at offset 28)"},
	{name: "a real after a plus", src: "insert into t (v) values (+1.5)", err: "s4ql: not supported: + sign; leave it out, which gives the same value (at offset 26)"},
	{name: "a string with a collation", src: "insert into t (v) values ('a' collate nocase)", err: "s4ql: not supported: COLLATE; compute the value in the application and pass it as a ? (at offset 26)"},
	{name: "a real with a digit separator", src: "insert into t (v) values (1_000.5)", err: "s4ql: not supported: number with a digit separator; compute the value in the application and pass it as a ? (at offset 26)"},
	{name: "an unterminated string", src: "insert into t (v) values ('a)", err: `unrecognized token: "'a)"`},
	{name: "a blob of an odd number of digits", src: "insert into t (v) values (x'6')", err: `unrecognized token: "x'6'"`},
	{name: "a blob with a digit that is not hex", src: "insert into t (v) values (x'6g')", err: `unrecognized token: "x'6g'"`},
	{name: "an exponent without digits", src: "insert into t (v) values (1e)", err: `unrecognized token: "1e"`},
	{name: "an exponent with a sign and no digits", src: "insert into t (v) values (1e+)", err: `unrecognized token: "1e"`},
	{name: "a real with two points", src: "insert into t (v) values (1.5.5)", err: `near ".5": syntax error`},
	{name: "a point alone", src: "insert into t (v) values (.)", err: `near ".": syntax error`},
	{name: "null", src: "insert into t (v) values (null)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 31}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{lit(stmt.Null{}, 26, 30)}}},
	{name: "a negative null", src: "insert into t (v) values (-null)", err: "s4ql: not supported: NULL after a sign; compute the value in the application and pass it as a ? (at offset 27)"},
	{name: "current_time", src: "insert into t (v) values (current_time)",
		want: insertOf(39, []stmt.Name{name("v", "v", 15)}, ex(ecurrent(stmt.FuncTime, 26, 38), 26, 38))},
	{name: "parentheses", src: "insert into t (v) values ((1))", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 26)"},
	{name: "a sign before parentheses", src: "insert into t (v) values (-(1))", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 27)"},
	{name: "the parameter ?0, which SQLite refuses", src: "insert into t (v) values (?0)", err: "s4ql: not supported: parameter with a number outside 1 to 32766; number the parameters from ?1 (at offset 26)"},
	{name: "a parameter with a number beyond SQLite's limit", src: "insert into t (v) values (?32767)", err: "s4ql: not supported: parameter with a number outside 1 to 32766; number the parameters from ?1 (at offset 26)"},
	{name: "a parameter with a dollar sign and a suffix of Tcl", src: "insert into t (v) values ($a::b(c))", err: "s4ql: not supported: parameter with another name than ASCII letters, digits, and _; write one such as $name, which no other parameter has (at offset 26)"},
	{name: "a parameter with a hash and a letter", src: "insert into t (v) values (#a)", err: "s4ql: not supported: parameter that starts with #; write : in its place, before a name that no other parameter has (at offset 26)"},
	{name: "a parameter with a hash and a digit", src: "insert into t (v) values (#1)", err: `near "#1": syntax error`},
	{name: "two parameters without a comma", src: "insert into t (v) values (? ?)", err: `near "?": syntax error`},
	{name: "a parameter after a minus", src: "insert into t (v) values (-?)",
		want: insertOf(29, []stmt.Name{name("v", "v", 15)}, ex(eneg(26, 28, ep(1, 27)), 26, 28))},
	{name: "a parameter after a plus", src: "insert into t (v) values (+?)", err: "s4ql: not supported: + sign; leave it out, which gives the same value (at offset 26)"},
	{name: "a parameter after two minus signs", src: "insert into t (v) values (- - ?)", err: "s4ql: not supported: second sign; compute the value in the application and pass it as a ? (at offset 28)"},
	{name: "a sign before parentheses with a sign, which would start a comment", src: "insert into t (v) values (-(-1))", err: "s4ql: not supported: parentheses; compute the value in the application and pass it as a ? (at offset 27)"},
	{name: "a sign before parentheses with 2^63, which would be another literal", src: "insert into t (v) values (-( 9223372036854775808))", err: "s4ql: not supported: parentheses; compute the value in the application and pass it as a ? (at offset 27)"},
	{name: "a sign with a gap before parentheses with a sign", src: "insert into t (v) values (- (-1))", err: "s4ql: not supported: parentheses; compute the value in the application and pass it as a ? (at offset 28)"},
	{name: "a sign and a comment before parentheses with 2^63", src: "insert into t (v) values (-/* - */(/**/09223372036854775808))", err: "s4ql: not supported: parentheses; compute the value in the application and pass it as a ? (at offset 34)"},
	{name: "a string that ends in a sign before parentheses", src: "insert into t (v) values ('-' || ('a'))", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 33)"},
	{name: "a parameter in parentheses", src: "insert into t (v) values ((?))", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 26)"},
	{name: "a parameter in an expression", src: "insert into t (v) values (? + 1)",
		want: insertOf(32, []stmt.Name{name("v", "v", 15)}, ex(eop(stmt.ExprAdd, 26, 31, ep(1, 26), ev(stmt.Integer(1), 30, 31)), 26, 31))},
	{name: "a parameter in a cast", src: "insert into t (v) values (cast(? as int))",
		want: insertOf(41, []stmt.Name{name("v", "v", 15)}, ex(ecall(stmt.FuncCastInteger, 26, 40, ep(1, 31)), 26, 40))},
	{name: "parameters of two rows", src: "insert into t (v) values (?), (?)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 33}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Parameter: 1, Span: stmt.Span{Start: 26, End: 27}}}, More: [][]stmt.Term{{{Parameter: 2, Span: stmt.Span{Start: 31, End: 32}}}}}},
	{name: "parameters of three rows among literals", src: "insert into t values (1, ?), (?, 'a'), (?, ?)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 45}, Table: name("t", "t", 12), Values: []stmt.Term{{Value: stmt.Integer(1), Span: stmt.Span{Start: 22, End: 23}}, {Parameter: 1, Span: stmt.Span{Start: 25, End: 26}}}, More: [][]stmt.Term{{{Parameter: 2, Span: stmt.Span{Start: 30, End: 31}}, {Value: stmt.Text("a"), Span: stmt.Span{Start: 33, End: 36}}}, {{Parameter: 3, Span: stmt.Span{Start: 40, End: 41}}, {Parameter: 4, Span: stmt.Span{Start: 43, End: 44}}}}}},
	{name: "a parameter in a second statement", src: "insert into t (v) values (?); insert into t (v) values (?)", err: "s4ql: not supported: second statement (at offset 30)"},
	{name: "a parameter in an upsert that assigns to its target", src: "insert into t (v) values (?) on conflict (v) do update set v = ?", err: "s4ql: not supported: assignment to a column of the conflict target (at offset 59)"},
	{name: "a parameter as a table", src: "insert into ? (v) values (1)", err: `near "?": syntax error`},
	{name: "a parameter in a select", src: "select ?",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 8}, Results: []stmt.ResultColumn{{Value: param(1, 7), Text: "?"}}}},
	{name: "a parameter in WHERE", src: "select * from t where v = ?",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 27}, Table: name("t", "t", 14), Where: []stmt.Condition{cond(name("v", "v", 22), stmt.OpEqual, param(1, 26))}}},
	{name: "a parameter in LIMIT", src: "select * from t limit ?",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 23}, Table: name("t", "t", 14), Limit: param(1, 22)}},
	{name: "a parameter in a default", src: "create table t (v int primary key default ?) strict, without rowid", err: `near "?": syntax error`},

	// DEFAULT, of slice 11.
	{name: "a default of 0 on a NOT NULL column, as goqite declares it", src: "create table t (k int primary key, v int not null default 0) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 82}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeInt, false, true), stmt.Integer(0), 58, 59)}}},
	{name: "a default before NOT NULL", src: "create table t (k int primary key, v int default 0 not null) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 82}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeInt, false, true), stmt.Integer(0), 49, 50)}}},
	{name: "a default in upper case on a column that takes NULL", src: "create table t (k int primary key, v INTEGER DEFAULT 5) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 77}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeInteger, false, false), stmt.Integer(5), 53, 54)}}},
	{name: "a default with comments around it", src: "create table t (k int primary key, v int/* a */default/* b */7--c\n) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 89}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeInt, false, false), stmt.Integer(7), 61, 62)}}},
	{name: "a default of a negative integer", src: "create table t (k int primary key, v int default -1) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 74}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeInt, false, false), stmt.Integer(-1), 49, 51)}}},
	{name: "a default of a negative integer with a space after the sign", src: "create table t (k int primary key, v int default - 1) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 75}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeInt, false, false), stmt.Integer(-1), 49, 52)}}},
	{name: "a default of a negative integer with a comment after the sign", src: "create table t (k int primary key, v int default - /* c */ 1) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 83}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeInt, false, false), stmt.Integer(-1), 49, 60)}}},
	{name: "a default of the smallest integer", src: "create table t (k int primary key, v int default -9223372036854775808) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 92}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeInt, false, false), stmt.Integer(math.MinInt64), 49, 69)}}},
	{name: "a default of the largest integer", src: "create table t (k int primary key, v int default 9223372036854775807) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 91}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeInt, false, false), stmt.Integer(math.MaxInt64), 49, 68)}}},
	{name: "a default of an integer with leading zeros", src: "create table t (k int primary key, v int default 00012) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 77}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeInt, false, false), stmt.Integer(12), 49, 54)}}},
	{name: "a default of zero with a sign", src: "create table t (k int primary key, v int default -0) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 74}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeInt, false, false), stmt.Integer(0), 49, 51)}}},
	{name: "a default of negative zero", src: "create table t (k int primary key, v real default -0.0) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 77}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeReal, false, false), stmt.Real(math.Copysign(0, -1)), 50, 54)}}},
	{name: "a default of a real", src: "create table t (k int primary key, v real default 1.0) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 76}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeReal, false, false), stmt.Real(1), 50, 53)}}},
	{name: "a default of a real without a whole part", src: "create table t (k int primary key, v real default .5) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 75}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeReal, false, false), stmt.Real(0.5), 50, 52)}}},
	{name: "a default of a real without a fraction", src: "create table t (k int primary key, v real default 1.) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 75}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeReal, false, false), stmt.Real(1), 50, 52)}}},
	{name: "a default of a real with an exponent", src: "create table t (k int primary key, v real default 1e3) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 76}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeReal, false, false), stmt.Real(1000), 50, 53)}}},
	{name: "a default of a real with a signed exponent in upper case", src: "create table t (k int primary key, v real not null default 1E+3) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 86}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeReal, false, true), stmt.Real(1000), 59, 63)}}},
	{name: "a default of a negative real with a negative exponent", src: "create table t (k int primary key, v real default -1.5e-3) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 80}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeReal, false, false), stmt.Real(-0.0015), 50, 57)}}},
	{name: "a default of a real below the smallest float", src: "create table t (k int primary key, v real default 1e-400) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 79}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeReal, false, false), stmt.Real(0), 50, 56)}}},
	{name: "a default of a string", src: "create table t (k int primary key, v text default 'a') strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 76}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeText, false, false), stmt.Text("a"), 50, 53)}}},
	{name: "a default of a string with a quote", src: "create table t (k int primary key, v text not null default 'it''s') strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 89}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeText, false, true), stmt.Text("it's"), 59, 66)}}},
	{name: "a default of the empty string", src: "create table t (k int primary key, v text default '') strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 75}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeText, false, false), stmt.Text(""), 50, 52)}}},
	{name: "a default of a string that looks like SQL", src: "create table t (k int primary key, v text default 'x'' default 1 --') strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 91}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeText, false, false), stmt.Text("x' default 1 --"), 50, 68)}}},
	{name: "a default of a blob", src: "create table t (k int primary key, v blob default x'00') strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 78}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeBlob, false, false), stmt.Blob{0}, 50, 55)}}},
	{name: "a default of a blob in mixed case", src: "create table t (k int primary key, v blob default X'aBcD') strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 80}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeBlob, false, false), stmt.Blob{0xab, 0xcd}, 50, 57)}}},
	{name: "a default of the empty blob", src: "create table t (k int primary key, v blob not null default x'') strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 85}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeBlob, false, true), stmt.Blob{}, 59, 62)}}},
	{name: "a default of NULL", src: "create table t (k int primary key, v text default null) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 77}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeText, false, false), stmt.Null{}, 50, 54)}}},
	{name: "a default of NULL in upper case", src: "create table t (k int primary key, v int default NULL) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 76}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeInt, false, false), stmt.Null{}, 49, 53)}}},
	{name: "a default of NULL on a NOT NULL column", src: "create table t (k int primary key, v int not null default null) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 85}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeInt, false, true), stmt.Null{}, 58, 62)}}},
	{name: "a default of NULL before NOT NULL", src: "create table t (k int primary key, v blob default Null not null) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 86}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false), withDefault(column("v", "v", 35, stmt.TypeBlob, false, true), stmt.Null{}, 50, 54)}}},
	{name: "a default on the primary key", src: "create table t (k int primary key default 1) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 66}, Table: name("t", "t", 13), Columns: []stmt.Column{withDefault(column("k", "k", 16, stmt.TypeInt, true, false), stmt.Integer(1), 42, 43)}}},
	{name: "a default before PRIMARY KEY", src: "create table t (k text default 'a' primary key) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 69}, Table: name("t", "t", 13), Columns: []stmt.Column{withDefault(column("k", "k", 16, stmt.TypeText, true, false), stmt.Text("a"), 31, 34)}}},
	{name: "a default between PRIMARY KEY and NOT NULL", src: "create table t (k real primary key default 2.5 not null) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 78}, Table: name("t", "t", 13), Columns: []stmt.Column{withDefault(column("k", "k", 16, stmt.TypeReal, true, true), stmt.Real(2.5), 43, 46)}}},
	{name: "a default between NOT NULL and PRIMARY KEY", src: "create table t (k blob not null default x'01' primary key) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 80}, Table: name("t", "t", 13), Columns: []stmt.Column{withDefault(column("k", "k", 16, stmt.TypeBlob, true, true), stmt.Blob{1}, 40, 45)}}},
	{name: "a default of NULL on the primary key", src: "create table t (k int primary key default null) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 69}, Table: name("t", "t", 13), Columns: []stmt.Column{withDefault(column("k", "k", 16, stmt.TypeInt, true, false), stmt.Null{}, 42, 46)}}},
	{name: "a default of NULL before PRIMARY KEY", src: "create table t (k int default null primary key) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 69}, Table: name("t", "t", 13), Columns: []stmt.Column{withDefault(column("k", "k", 16, stmt.TypeInt, true, false), stmt.Null{}, 30, 34)}}},
	{name: "a default with a + sign", src: "create table t (k int primary key, v int default +1) strict, without rowid", err: "s4ql: not supported: + sign (at offset 49)"},
	{name: "a default of NULL after a + sign", src: "create table t (k int primary key, v int default +null) strict, without rowid", err: "s4ql: not supported: NULL after a sign (at offset 49)"},
	{name: "a default of NULL after a - sign", src: "create table t (k int primary key, v int default -null) strict, without rowid", err: "s4ql: not supported: NULL after a sign (at offset 50)"},
	{name: "a default of TRUE", src: "create table t (k int primary key, v int default true) strict, without rowid", err: "s4ql: not supported: TRUE or FALSE (at offset 49)"},
	{name: "a default of FALSE in upper case", src: "create table t (k int primary key, v int default FALSE) strict, without rowid", err: "s4ql: not supported: TRUE or FALSE (at offset 49)"},
	{name: "a default of TRUE in double quotes", src: "create table t (k int primary key, v int default \"true\") strict, without rowid", err: "s4ql: not supported: name after DEFAULT (at offset 49)"},
	{name: "a default of a hex integer", src: "create table t (k int primary key, v int default 0x10) strict, without rowid", err: "s4ql: not supported: hex literal (at offset 49)"},
	{name: "a default of a negative hex integer", src: "create table t (k int primary key, v int default -0x10) strict, without rowid", err: "s4ql: not supported: hex literal (at offset 50)"},
	{name: "a default with a digit separator", src: "create table t (k int primary key, v int default 1_000) strict, without rowid", err: "s4ql: not supported: number with a digit separator (at offset 49)"},
	{name: "a default of an integer above 64 bits", src: "create table t (k int primary key, v int default 9223372036854775808) strict, without rowid", err: "s4ql: not supported: integer outside 64 bits (at offset 49)"},
	{name: "a default of an integer below 64 bits", src: "create table t (k int primary key, v int default -9223372036854775809) strict, without rowid", err: "s4ql: not supported: integer outside 64 bits (at offset 50)"},
	{name: "a default of an infinite real", src: "create table t (k int primary key, v real default 1e999) strict, without rowid", err: "s4ql: not supported: infinite real number (at offset 50)"},
	{name: "a default of a negative infinite real", src: "create table t (k int primary key, v real default -1e999) strict, without rowid", err: "s4ql: not supported: infinite real number (at offset 51)"},
	{name: "a default of a string after a sign", src: "create table t (k int primary key, v text default -'a') strict, without rowid", err: "s4ql: not supported: string after a sign (at offset 51)"},
	{name: "a default of a blob after a sign", src: "create table t (k int primary key, v blob default -x'01') strict, without rowid", err: "s4ql: not supported: blob after a sign (at offset 51)"},
	{name: "a default of a double-quoted string", src: "create table t (k int primary key, v text default \"abc\") strict, without rowid", err: "s4ql: not supported: name after DEFAULT (at offset 50)"},
	{name: "a default of a bare word", src: "create table t (k int primary key, v text default abc) strict, without rowid", err: "s4ql: not supported: name after DEFAULT (at offset 50)"},
	{name: "a default of a keyword that is a name", src: "create table t (k int primary key, v text default abort) strict, without rowid", err: "s4ql: not supported: name after DEFAULT (at offset 50)"},
	{name: "a default of a name in brackets", src: "create table t (k int primary key, v text default [abc]) strict, without rowid", err: "s4ql: not supported: name after DEFAULT (at offset 50)"},
	{name: "a default of a name in backticks", src: "create table t (k int primary key, v text default `abc`) strict, without rowid", err: "s4ql: not supported: name after DEFAULT (at offset 50)"},

	// DEFAULT in parentheses: a literal, which is the literal alone, an expression, or what SQLite
	// refuses as not constant.
	{name: "a default of a literal in parentheses", src: "create table t (k int primary key, v int default (1)) strict, without rowid",
		want: defaulted(75, stmt.TypeInt, dvalue(stmt.Integer(1), 50, 51))},
	{name: "a default of a negative literal in parentheses, with spaces", src: "create table t (k int primary key, v int default ( - 1 )) strict, without rowid",
		want: defaulted(79, stmt.TypeInt, dvalue(stmt.Integer(-1), 51, 54))},
	{name: "a default of NULL in parentheses", src: "create table t (k int primary key, v int default (null)) strict, without rowid",
		want: defaulted(78, stmt.TypeInt, dvalue(stmt.Null{}, 50, 54))},
	{name: "a default of a string in parentheses", src: "create table t (k int primary key, v text default ('x')) strict, without rowid",
		want: defaulted(78, stmt.TypeText, dvalue(stmt.Text("x"), 51, 54))},
	{name: "a default of an expression", src: "create table t (k int primary key, v int default (1+1)) strict, without rowid",
		want: defaulted(77, stmt.TypeInt, dexpr(eop(stmt.ExprAdd, 50, 53, ev(stmt.Integer(1), 50, 51), ev(stmt.Integer(1), 52, 53)), 50, 53))},
	{name: "a default of an expression with comments and spaces at its ends", src: "create table t (k int primary key, v int default (/* a */ 1 + 2 * 3 /* b */ )) strict, without rowid",
		want: defaulted(100, stmt.TypeInt, dexpr(eop(stmt.ExprAdd, 58, 67, ev(stmt.Integer(1), 58, 59),
			eop(stmt.ExprMultiply, 62, 67, ev(stmt.Integer(2), 62, 63), ev(stmt.Integer(3), 66, 67))), 50, 75))},
	{name: "a default in parentheses with a trailing vertical tab, which SQLite strips", src: "create table t (k int primary key, v int default (0 \v)) strict, without rowid",
		want: defaulted(77, stmt.TypeInt, stmt.Default{Value: stmt.Integer(0), Span: stmt.Span{Start: 50, End: 51}})},
	{name: "a default in parentheses with a leading vertical tab, which SQLite strips", src: "create table t (k int primary key, v int default ( \v0)) strict, without rowid",
		want: defaulted(77, stmt.TypeInt, stmt.Default{Value: stmt.Integer(0), Span: stmt.Span{Start: 52, End: 53}})},
	{name: "a default in parentheses with UTF-8 byte order marks, which SQLite keeps", src: "create table t (k int primary key, v int default (\xef\xbb\xbf0 \xef\xbb\xbf)) strict, without rowid",
		want: defaulted(82, stmt.TypeInt, stmt.Default{Value: stmt.Integer(0), Span: stmt.Span{Start: 50, End: 58}})},
	{name: "a default of an integer and a real, for a REAL column", src: "create table t (k int primary key, v real default (1+1.0)) strict, without rowid",
		want: defaulted(80, stmt.TypeReal, dexpr(eop(stmt.ExprAdd, 51, 56, ev(stmt.Integer(1), 51, 52), ev(stmt.Real(1), 53, 56)), 51, 56))},
	{name: "a default of a negative real times an integer", src: "create table t (k int primary key, v real default (-1.5 * 2)) strict, without rowid",
		want: defaulted(83, stmt.TypeReal, dexpr(eop(stmt.ExprMultiply, 51, 59, ev(stmt.Real(-1.5), 51, 55), ev(stmt.Integer(2), 58, 59)), 51, 59))},
	{name: "a default of a concatenation", src: "create table t (k int primary key, v text default ('a' || 'b')) strict, without rowid",
		want: defaulted(85, stmt.TypeText, dexpr(eop(stmt.ExprConcat, 51, 61, ev(stmt.Text("a"), 51, 54), ev(stmt.Text("b"), 58, 61)), 51, 61))},
	{name: "a default of lower", src: "create table t (k int primary key, v text default (lower('A'))) strict, without rowid",
		want: defaulted(85, stmt.TypeText, dexpr(ecall(stmt.FuncLower, 51, 61, ev(stmt.Text("A"), 57, 60)), 51, 61))},
	{name: "a default of hex of a blob", src: "create table t (k int primary key, v text default (hex(x'00ff'))) strict, without rowid",
		want: defaulted(87, stmt.TypeText, dexpr(ecall(stmt.FuncHex, 51, 63, ev(stmt.Blob{0, 0xff}, 55, 62)), 51, 63))},
	{name: "a default on the primary key of the form of goqite's id", src: "create table t (k text primary key default ('m_' || lower(hex(x'00ff')))) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 95}, Table: name("t", "t", 13), Columns: []stmt.Column{{Name: name("k", "k", 16), Type: stmt.TypeText, PrimaryKey: true,
			Default: dexpr(eop(stmt.ExprConcat, 44, 71, ev(stmt.Text("m_"), 44, 48),
				ecall(stmt.FuncLower, 52, 71, ecall(stmt.FuncHex, 58, 70, ev(stmt.Blob{0, 0xff}, 62, 69)))), 44, 71)}}}},
	{name: "a default of a negation", src: "create table t (k int primary key, v int default (-(1+2))) strict, without rowid",
		want: defaulted(80, stmt.TypeInt, dexpr(eneg(50, 56, eop(stmt.ExprAdd, 52, 55, ev(stmt.Integer(1), 52, 53), ev(stmt.Integer(2), 54, 55))), 50, 56))},
	{name: "a default of an operator in parentheses of its own", src: "create table t (k int primary key, v int default ((1+2))) strict, without rowid",
		want: defaulted(79, stmt.TypeInt, dexpr(eop(stmt.ExprAdd, 51, 54, ev(stmt.Integer(1), 51, 52), ev(stmt.Integer(2), 53, 54)), 50, 55))},
	{name: "a default that divides by a zero that is no literal", src: "create table t (k int primary key, v int default (1/(1-1))) strict, without rowid",
		want: defaulted(81, stmt.TypeInt, dexpr(eop(stmt.ExprDivide, 50, 57, ev(stmt.Integer(1), 50, 51),
			eop(stmt.ExprSubtract, 53, 56, ev(stmt.Integer(1), 53, 54), ev(stmt.Integer(1), 55, 56))), 50, 57))},
	{name: "a default whose integers overflow", src: "create table t (k int primary key, v int default (9223372036854775807 + 1)) strict, without rowid",
		want: defaulted(97, stmt.TypeInt, dexpr(eop(stmt.ExprAdd, 50, 73, ev(stmt.Integer(math.MaxInt64), 50, 69), ev(stmt.Integer(1), 72, 73)), 50, 73))},
	{name: "a default of strftime", src: "create table t (k int primary key, v text default (strftime('%Y-%m-%dT%H:%M:%fZ'))) strict, without rowid",
		want: defaulted(105, stmt.TypeText, dexpr(ecall(stmt.FuncStrftime, 51, 81, ev(stmt.Text("%Y-%m-%dT%H:%M:%fZ"), 60, 80)), 51, 81))},
	{name: "a default of strftime with 'now'", src: "create table t (k int primary key, v text default (strftime('%Y', 'now'))) strict, without rowid",
		want: defaulted(96, stmt.TypeText, dexpr(ecall(stmt.FuncStrftime, 51, 72, ev(stmt.Text("%Y"), 60, 64)), 51, 72))},
	{name: "a default of strftime of a format with strftime", src: "create table t (k int primary key, v text default (strftime('%Y' || strftime('%m')))) strict, without rowid",
		want: defaulted(107, stmt.TypeText, dexpr(ecall(stmt.FuncStrftime, 51, 83, eop(stmt.ExprConcat, 60, 82, ev(stmt.Text("%Y"), 60, 64),
			ecall(stmt.FuncStrftime, 68, 82, ev(stmt.Text("%m"), 77, 81)))), 51, 83))},
	{name: "a default of hex of strftime", src: "create table t (k int primary key, v text default (hex(strftime('%s')))) strict, without rowid",
		want: defaulted(94, stmt.TypeText, dexpr(ecall(stmt.FuncHex, 51, 70, ecall(stmt.FuncStrftime, 55, 69, ev(stmt.Text("%s"), 64, 68))), 51, 70))},
	{name: "a default of randomblob", src: "create table t (k int primary key, v blob default (randomblob(16))) strict, without rowid",
		want: defaulted(89, stmt.TypeBlob, dexpr(ecall(stmt.FuncRandomblob, 51, 65, ev(stmt.Integer(16), 62, 64)), 51, 65))},
	{name: "a default of randomblob of arithmetic", src: "create table t (k int primary key, v blob default (randomblob(8 * 2))) strict, without rowid",
		want: defaulted(92, stmt.TypeBlob, dexpr(ecall(stmt.FuncRandomblob, 51, 68, eop(stmt.ExprMultiply, 62, 67, ev(stmt.Integer(8), 62, 63), ev(stmt.Integer(2), 66, 67))), 51, 68))},
	{name: "a default on the primary key of goqite's id", src: "create table t (k text primary key default ('m_' || lower(hex(randomblob(16))))) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 102}, Table: name("t", "t", 13), Columns: []stmt.Column{{Name: name("k", "k", 16), Type: stmt.TypeText, PrimaryKey: true,
			Default: dexpr(eop(stmt.ExprConcat, 44, 78, ev(stmt.Text("m_"), 44, 48),
				ecall(stmt.FuncLower, 52, 78, ecall(stmt.FuncHex, 58, 77, ecall(stmt.FuncRandomblob, 62, 76, ev(stmt.Integer(16), 73, 75))))), 44, 78)}}}},
	{name: "a default of an expression before NOT NULL", src: "create table t (k int primary key, v int default (1 + 1) not null) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 88}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false),
			{Name: name("v", "v", 35), Type: stmt.TypeInt, NotNull: true,
				Default: dexpr(eop(stmt.ExprAdd, 50, 55, ev(stmt.Integer(1), 50, 51), ev(stmt.Integer(1), 54, 55)), 50, 55)}}}},
	{name: "a default of a parameter in parentheses", src: "create table t (k int primary key, v int default (?)) strict, without rowid",
		want: defaulted(75, stmt.TypeInt, dnot(1, 50, 51))},
	{name: "a default of a column", src: "create table t (k int primary key, v int default (k)) strict, without rowid",
		want: defaulted(75, stmt.TypeInt, dnot(0, 50, 51))},
	{name: "a default of a name in double quotes in parentheses", src: "create table t (k int primary key, v int default (\"k\")) strict, without rowid",
		want: defaulted(77, stmt.TypeInt, dnot(0, 50, 53))},
	{name: "a default with a name that no column has", src: "create table t (k int primary key, v int default (nosuch + 1)) strict, without rowid",
		want: defaulted(84, stmt.TypeInt, dnot(0, 50, 60))},
	{name: "a default of a negated parameter", src: "create table t (k int primary key, v int default (-?)) strict, without rowid",
		want: defaulted(76, stmt.TypeInt, dnot(1, 50, 52))},
	{name: "two defaults with parameters", src: "create table t (k int primary key, v int default (? + ?), w int default (?)) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 98}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false),
			{Name: name("v", "v", 35), Type: stmt.TypeInt, Default: dnot(2, 50, 55)}, {Name: name("w", "w", 58), Type: stmt.TypeInt, Default: dnot(1, 73, 74)}}}},
	{name: "a default that calls a function on a column", src: "create table t (k int primary key, v text default (lower(k))) strict, without rowid",
		want: defaulted(83, stmt.TypeText, dnot(0, 51, 59))},
	{name: "a default of a column and a parameter of another type than its column", src: "create table t (k int primary key, v blob default (k || ?)) strict, without rowid",
		want: defaulted(81, stmt.TypeBlob, dnot(1, 51, 57))},
	{name: "a default of a subquery with a parameter", src: "create table t (k int primary key, v int default ((select v from u where w = ?))) strict, without rowid",
		want: defaulted(103, stmt.TypeInt, dnot(1, 50, 79))},
	{name: "a default of EXISTS", src: "create table t (k int primary key, v int default (exists (select * from u))) strict, without rowid",
		want: defaulted(98, stmt.TypeInt, dnot(0, 50, 74))},
	{name: "a default of EXISTS with two parameters", src: "create table t (k int primary key, v int default (exists (select * from u where w = ? and x = ?))) strict, without rowid",
		want: defaulted(120, stmt.TypeInt, dnot(2, 50, 96))},
	{name: "a default of a column on the primary key", src: "create table t (k int primary key default (k)) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 68}, Table: name("t", "t", 13), Columns: []stmt.Column{{Name: name("k", "k", 16), Type: stmt.TypeInt, PrimaryKey: true, Default: dnot(0, 43, 44)}}}},
	{name: "a default of a parameter with IF NOT EXISTS", src: "create table if not exists t (k int primary key, v int default (?)) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 89}, IfNotExists: true, Table: name("t", "t", 27), Columns: []stmt.Column{column("k", "k", 30, stmt.TypeInt, true, false),
			{Name: name("v", "v", 49), Type: stmt.TypeInt, Default: dnot(1, 64, 65)}}}},
	{name: "a default of a column after a column of the same name", src: "create table t (k int primary key, k int default (k)) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 75}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false),
			{Name: name("k", "k", 35), Type: stmt.TypeInt, Default: dnot(0, 50, 51)}}}},
	{name: "a default of a column before a column of the same name", src: "create table t (k int primary key, v int default (k), v int) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 82}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeInt, true, false),
			{Name: name("v", "v", 35), Type: stmt.TypeInt, Default: dnot(0, 50, 51)}, column("v", "v", 54, stmt.TypeInt, false, false)}}},
	{name: "a string default of an INT column in parentheses", src: "create table t (k int primary key, v int default ('x')) strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 49)"},
	{name: "a default of integers for a REAL column", src: "create table t (k int primary key, v real default (1+1)) strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 50)"},
	{name: "a default with a real for an INT column", src: "create table t (k int primary key, v int default (1+1.0)) strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 49)"},
	{name: "a default with a real for an INTEGER column", src: "create table t (k int primary key, v integer default (2 * 1.5)) strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 53)"},
	{name: "a default of arithmetic for a TEXT column", src: "create table t (k int primary key, v text default (1+1)) strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 50)"},
	{name: "a default of a concatenation for a BLOB column", src: "create table t (k int primary key, v blob default ('a' || 'b')) strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 50)"},
	{name: "a default of a concatenation for an INT column", src: "create table t (k int primary key, v int default ('1' || '2')) strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 49)"},
	{name: "a default of a call for a REAL column", src: "create table t (k int primary key, v real default (lower('1.5'))) strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 50)"},
	{name: "a default of a literal in two pairs of parentheses", src: "create table t (k int primary key, v int default ((1))) strict, without rowid", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 50)"},
	{name: "a default with a + sign in parentheses", src: "create table t (k int primary key, v int default (+1)) strict, without rowid", err: "s4ql: not supported: + sign (at offset 50)"},
	{name: "a default of a hex literal in parentheses", src: "create table t (k int primary key, v int default (0x10)) strict, without rowid", err: "s4ql: not supported: hex literal (at offset 50)"},
	{name: "a default that divides by the literal zero", src: "create table t (k int primary key, v int default (1/0)) strict, without rowid", err: "s4ql: not supported: division by zero (at offset 52)"},
	{name: "a default of TRUE in parentheses", src: "create table t (k int primary key, v int default (true)) strict, without rowid", err: "s4ql: not supported: TRUE or FALSE (at offset 50)"},
	{name: "a default of a column with the name of its table", src: "create table t (k int primary key, v int default (t.k)) strict, without rowid", err: "s4ql: not supported: column with the name of a table (at offset 50)"},
	{name: "a default of a column in parentheses of its own", src: "create table t (k int primary key, v int default ((k))) strict, without rowid", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 50)"},
	{name: "a default with a subquery as an operand", src: "create table t (k int primary key, v int default (1 + (select v from u))) strict, without rowid", err: "s4ql: not supported: subquery (at offset 54)"},
	{name: "a default of NOT EXISTS", src: "create table t (k int primary key, v int default (not exists (select * from u))) strict, without rowid", err: "s4ql: not supported: NOT operator; write the value that it gives, 0, 1, or NULL (at offset 50)"},
	{name: "a default of randomblob of a parameter", src: "create table t (k int primary key, v blob default (randomblob(?))) strict, without rowid",
		want: defaulted(88, stmt.TypeBlob, dnot(1, 51, 64))},
	{name: "a default of randomblob of a column", src: "create table t (k int primary key, v blob default (randomblob(k))) strict, without rowid",
		want: defaulted(88, stmt.TypeBlob, dnot(0, 51, 64))},
	{name: "a default of strftime of a column", src: "create table t (k text primary key, v text default (strftime(k))) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 87}, Table: name("t", "t", 13), Columns: []stmt.Column{column("k", "k", 16, stmt.TypeText, true, false),
			{Name: name("v", "v", 36), Type: stmt.TypeText, Default: dnot(0, 52, 63)}}}},
	{name: "a default of strftime with a modifier", src: "create table t (k int primary key, v text default (strftime('%Y', 'now', 'utc'))) strict, without rowid", err: "s4ql: not supported: modifier of a date and time function; leave the DEFAULT out, compute the value in the application, and pass it as a ? in each INSERT (at offset 73)"},
	{name: "a default of strftime of a date", src: "create table t (k int primary key, v text default (strftime('%Y', '2026-01-01'))) strict, without rowid", err: "s4ql: not supported: time value other than 'now'; leave the DEFAULT out, compute the value in the application, and pass it as a ? in each INSERT (at offset 66)"},
	{name: "a default of strftime without a format", src: "create table t (k int primary key, v text default (strftime())) strict, without rowid", err: "s4ql: not supported: strftime without a format (at offset 60)"},
	{name: "a default of strftime of a number", src: "create table t (k int primary key, v text default (strftime(1))) strict, without rowid", err: "s4ql: not supported: number as an argument (at offset 60)"},
	{name: "a default of strftime of randomblob", src: "create table t (k int primary key, v text default (strftime(randomblob(4)))) strict, without rowid", err: "s4ql: not supported: blob as an argument (at offset 60)"},
	{name: "a default of strftime for a BLOB column", src: "create table t (k int primary key, v blob default (strftime('%Y'))) strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 50)"},
	{name: "a default of strftime in arithmetic", src: "create table t (k int primary key, v int default (strftime('%s') + 1)) strict, without rowid", err: "s4ql: not supported: text in arithmetic (at offset 50)"},
	{name: "a default of randomblob for a TEXT column", src: "create table t (k int primary key, v text default (randomblob(4))) strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 50)"},
	{name: "a default of randomblob of zero", src: "create table t (k int primary key, v blob default (randomblob(0))) strict, without rowid", err: "s4ql: not supported: length of randomblob below 1 (at offset 62)"},
	{name: "a default of randomblob of a negative length", src: "create table t (k int primary key, v blob default (randomblob(-16))) strict, without rowid", err: "s4ql: not supported: length of randomblob below 1 (at offset 62)"},
	{name: "a default of randomblob of a real", src: "create table t (k int primary key, v blob default (randomblob(1.5))) strict, without rowid", err: "s4ql: not supported: real as the length of randomblob (at offset 62)"},
	{name: "a default of randomblob of text", src: "create table t (k int primary key, v blob default (randomblob('16'))) strict, without rowid", err: "s4ql: not supported: text as the length of randomblob (at offset 62)"},
	{name: "a default of randomblob of NULL", src: "create table t (k int primary key, v blob default (randomblob(null))) strict, without rowid", err: "s4ql: not supported: NULL as the length of randomblob (at offset 62)"},
	{name: "a default of randomblob of arithmetic with a real", src: "create table t (k int primary key, v blob default (randomblob(1 + 0.5))) strict, without rowid", err: "s4ql: not supported: real as the length of randomblob (at offset 62)"},
	{name: "a default of randomblob in a concatenation", src: "create table t (k int primary key, v text default ('m_' || randomblob(4))) strict, without rowid", err: "s4ql: not supported: blob in a concatenation (at offset 59)"},
	{name: "a default of lower of randomblob", src: "create table t (k int primary key, v text default (lower(randomblob(4)))) strict, without rowid", err: "s4ql: not supported: blob as an argument (at offset 57)"},
	{name: "a default of random", src: "create table t (k int primary key, v int default (random())) strict, without rowid", err: "s4ql: not supported: random other than randomblob (at offset 50)"},
	{name: "a default of another function", src: "create table t (k int primary key, v text default (quote('a'))) strict, without rowid", err: "s4ql: not supported: function that s4ql does not have; leave the DEFAULT out, compute the value in the application, and pass it as a ? in each INSERT (at offset 51)"},
	{name: "a default of a comparison", src: "create table t (k int primary key, v int default (1 = 1)) strict, without rowid", err: "s4ql: not supported: comparison in a DEFAULT (at offset 50)"},
	{name: "a default with a comparison as an operand", src: "create table t (k int primary key, v int default (1 + (1 < 2))) strict, without rowid", err: "s4ql: not supported: comparison in a DEFAULT (at offset 55)"},
	{name: "a default of IS NULL", src: "create table t (k int primary key, v int default (1 is null)) strict, without rowid", err: "s4ql: not supported: IS (at offset 50)"},
	{name: "a default of IS NOT NULL", src: "create table t (k int primary key, v int default (null is not null)) strict, without rowid", err: "s4ql: not supported: IS (at offset 50)"},
	{name: "a default of AND", src: "create table t (k int primary key, v int default (1 and 1)) strict, without rowid", err: "s4ql: not supported: AND in a DEFAULT (at offset 50)"},
	{name: "a default of OR", src: "create table t (k int primary key, v int default (1 or 1)) strict, without rowid", err: "s4ql: not supported: OR in a DEFAULT; write the value that it gives, 0, 1, or NULL (at offset 50)"},
	{name: "a default of NOT", src: "create table t (k int primary key, v int default (not 1)) strict, without rowid", err: "s4ql: not supported: NOT operator; write the value that it gives, 0, 1, or NULL (at offset 50)"},
	{name: "a default with a string in arithmetic", src: "create table t (k int primary key, v int default (1 + 'a')) strict, without rowid", err: "s4ql: not supported: string in arithmetic (at offset 54)"},
	{name: "a default with a number in a concatenation", src: "create table t (k int primary key, v text default ('a' || 1)) strict, without rowid", err: "s4ql: not supported: number in a concatenation (at offset 58)"},
	{name: "a default of hex of a number", src: "create table t (k int primary key, v text default (hex(1))) strict, without rowid", err: "s4ql: not supported: number as an argument (at offset 55)"},
	{name: "a default of RAISE", src: "create table t (k int primary key, v int default (raise(abort, 'x'))) strict, without rowid", err: "s4ql: not supported: RAISE (at offset 50)"},
	{name: "a second default after one in parentheses", src: "create table t (k int primary key, v int default (1) default (2)) strict, without rowid", err: "s4ql: not supported: second DEFAULT (at offset 53)"},
	{name: "a second default after an expression", src: "create table t (k int primary key, v int default (1 + 1) default 2) strict, without rowid", err: "s4ql: not supported: second DEFAULT (at offset 57)"},
	{name: "a second default after a column", src: "create table t (k int primary key, v int default (k) default (2)) strict, without rowid", err: "s4ql: not supported: second DEFAULT (at offset 53)"},
	{name: "a default of an expression on a generated column", src: "create table t (k int primary key, v int default (1 + 1) generated always as (1)) strict, without rowid", err: "s4ql: not supported: generated column (at offset 57)"},
	{name: "a default of an operator without its right operand", src: "create table t (k int primary key, v int default (1 +)) strict, without rowid", err: `near ")": syntax error`},
	{name: "a default of two expressions", src: "create table t (k int primary key, v int default (1, 2)) strict, without rowid", err: `near ",": syntax error`},
	{name: "a default of a column before a syntax error", src: "create table t (k int primary key, v int default (k), ) strict, without rowid", err: `near ")": syntax error`},
	{name: "a default of current_time after a sign", src: "create table t (k int primary key, v text default -current_time) strict, without rowid", err: "s4ql: not supported: text in arithmetic (at offset 51)"},
	{name: "a second default", src: "create table t (k int primary key, v int default 1 default 2) strict, without rowid", err: "s4ql: not supported: second DEFAULT (at offset 51)"},
	{name: "a second default of the same value", src: "create table t (k int primary key, v int default 1 not null default 1) strict, without rowid", err: "s4ql: not supported: second DEFAULT (at offset 60)"},
	{name: "a second default after NULL", src: "create table t (k int primary key, v text default null default 'a') strict, without rowid", err: "s4ql: not supported: second DEFAULT (at offset 55)"},
	{name: "ON CONFLICT before a second default", src: "create table t (k int primary key, v int default 1 not null on conflict abort default 2) strict, without rowid", err: "s4ql: not supported: ON CONFLICT clause (at offset 60)"},
	{name: "a default with a collation", src: "create table t (k int primary key, v text default 'a' collate binary) strict, without rowid", err: "s4ql: not supported: COLLATE (at offset 54)"},
	{name: "a default and NULL", src: "create table t (k int primary key, v int default null null) strict, without rowid", err: "s4ql: not supported: NULL constraint (at offset 54)"},
	{name: "a default and UNIQUE", src: "create table t (k int primary key, v int default 1 unique) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 80}, Table: name("t", "t", 13), Columns: []stmt.Column{
			column("k", "k", 16, stmt.TypeInt, true, false),
			{Name: name("v", "v", 35), Type: stmt.TypeInt, Default: stmt.Default{Span: stmt.Span{Start: 49, End: 50}, Value: stmt.Integer(1)}}},
			Unique: []stmt.Unique{{Columns: []stmt.Name{name("v", "v", 35)}}}}},
	{name: "a default and CHECK", src: "create table t (k int primary key, v int not null default 1 check (v > 0)) strict, without rowid", err: "s4ql: not supported: CHECK (at offset 60)"},
	{name: "an integer default of a REAL column", src: "create table t (k int primary key, v real default 1) strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 50)"},
	{name: "a negative integer default of a REAL column", src: "create table t (k int primary key, v real default -1) strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 50)"},
	{name: "an integer default of a TEXT column", src: "create table t (k int primary key, v text default 1) strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 50)"},
	{name: "an integer default of a BLOB column", src: "create table t (k int primary key, v blob not null default 0) strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 59)"},
	{name: "a real default of an INT column", src: "create table t (k int primary key, v int default 1.0) strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 49)"},
	{name: "a real default of an INTEGER column", src: "create table t (k int primary key, v integer default -1.5) strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 53)"},
	{name: "a real default of a TEXT column", src: "create table t (k int primary key, v text default 1.5) strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 50)"},
	{name: "a real default of a BLOB column", src: "create table t (k int primary key, v blob default 0.0) strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 50)"},
	{name: "a text default of an INT column", src: "create table t (k int primary key, v int default '1') strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 49)"},
	{name: "a text default of a REAL column", src: "create table t (k int primary key, v real default '1.5') strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 50)"},
	{name: "a text default of a BLOB column", src: "create table t (k int primary key, v blob default '') strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 50)"},
	{name: "a blob default of an INT column", src: "create table t (k int primary key, v int default x'01') strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 49)"},
	{name: "a blob default of a REAL column", src: "create table t (k int primary key, v real default X'') strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 50)"},
	{name: "a blob default of a TEXT column", src: "create table t (k int primary key, v text default x'31') strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 50)"},
	{name: "a default without a value", src: "create table t (k int primary key, v int default) strict, without rowid", err: "near \")\": syntax error"},
	{name: "a default of two signs", src: "create table t (k int primary key, v int default - -1) strict, without rowid", err: "near \"-\": syntax error"},
	{name: "a default of + and -", src: "create table t (k int primary key, v int default +-1) strict, without rowid", err: "near \"-\": syntax error"},
	{name: "a default of ~", src: "create table t (k int primary key, v int default ~1) strict, without rowid", err: "near \"~\": syntax error"},
	{name: "a default of NOT NULL", src: "create table t (k int primary key, v int default not null) strict, without rowid", err: "near \"not\": syntax error"},
	{name: "a default of a parameter after a sign", src: "create table t (k int primary key, v int default -?) strict, without rowid", err: "near \"?\": syntax error"},
	{name: "a default of a sign before parentheses", src: "create table t (k int primary key, v int default -(1)) strict, without rowid", err: "near \"(\": syntax error"},
	{name: "a default of empty parentheses", src: "create table t (k int primary key, v int default ()) strict, without rowid", err: "near \")\": syntax error"},
	{name: "a default of two strings", src: "create table t (k int primary key, v text default 'x' 'y') strict, without rowid", err: "near \"'y'\": syntax error"},
	{name: "a default of a keyword", src: "create table t (k int primary key, v int default on) strict, without rowid", err: "near \"on\": syntax error"},
	{name: "a default of primary key", src: "create table t (k int primary key, v int default primary key) strict, without rowid", err: "near \"primary\": syntax error"},
	{name: "a default of a real without exponent digits", src: "create table t (k int primary key, v real default 1.5e) strict, without rowid", err: "unrecognized token: \"1.5e\""},
	{name: "a default of a blob of odd digits", src: "create table t (k int primary key, v blob default x'0') strict, without rowid", err: "unrecognized token: \"x'0'\""},
	{name: "an expression", src: "insert into t (v) values (1 + 2)",
		want: insertOf(32, []stmt.Name{name("v", "v", 15)}, ex(eop(stmt.ExprAdd, 26, 31, ev(stmt.Integer(1), 26, 27), ev(stmt.Integer(2), 30, 31)), 26, 31))},
	{name: "a double-quoted string", src: `insert into t (v) values ("1")`,
		want: insertOf(30, []stmt.Name{name("v", "v", 15)}, ex(eq(`"1"`, "1", "", 26, 29), 26, 29))},
	{name: "a function", src: "insert into t (v) values (sign(1))", err: "s4ql: not supported: function that s4ql does not have; compute the value in the application and pass it as a ? (at offset 26)"},

	// SELECT.
	{name: "* twice", src: "select *, * from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 18}, Table: name("t", "t", 17), Results: []stmt.ResultColumn{{Star: true}, {Star: true}}}},
	{name: "distinct and a column", src: "select distinct v from t",
		want: &stmt.Select{Distinct: true, DistinctAt: 7, Span: stmt.Span{Start: 0, End: 24}, Table: name("t", "t", 23), Columns: []stmt.Name{name("v", "v", 16)}}},
	{name: "no from and a semicolon", src: "select * ;", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 10}}},
	{name: "a schema before a reserved name", src: "insert into main.sqlite_schema (name) values (1)", err: "s4ql: not supported: schema name (at offset 12)"},
	{name: "a schema before a name in brackets", src: "select * from main.[t]", err: "s4ql: not supported: schema name (at offset 14)"},
	{name: "distinct", src: "select distinct * from t",
		want: &stmt.Select{Distinct: true, DistinctAt: 7, Span: stmt.Span{Start: 0, End: 24}, Table: name("t", "t", 23)}},
	{name: "all", src: "select all * from t", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 19}, Table: name("t", "t", 18)}},
	{name: "no from", src: "select *", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 8}}},
	{name: "no from but a where", src: "select * where 1", err: "s4ql: not supported: WHERE without FROM (at offset 9)"},
	{name: "where", src: "select * from t where v = 1",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 27}, Table: name("t", "t", 14), Where: []stmt.Condition{cond(name("v", "v", 22), stmt.OpEqual, lit(stmt.Integer(1), 26, 27))}}},
	{name: "order by", src: "select * from t order by v",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 26}, Table: name("t", "t", 14), OrderBy: []stmt.OrderColumn{oc(name("v", "v", 25), false)}}},
	{name: "limit", src: "select * from t limit 1",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 23}, Table: name("t", "t", 14), Limit: lit(stmt.Integer(1), 22, 23)}},
	{name: "a join", src: "select * from t, u", err: "s4ql: not supported: comma join (at offset 15)"},
	{name: "indexed by", src: "select * from t indexed by i", err: "s4ql: not supported: INDEXED BY (at offset 16)"},
	{name: "not indexed", src: "select * from t not indexed", err: "s4ql: not supported: NOT INDEXED (at offset 16)"},
	{name: "a table in parentheses", src: "select * from (t)", err: "s4ql: not supported: join in parentheses; write the tables one after another without them (at offset 14)"},
	{name: "a subquery", src: "select * from (select 1)", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 24}, Body: &stmt.Body{Select: &stmt.Select{Span: stmt.Span{Start: 15, End: 23}, Results: []stmt.ResultColumn{{Value: lit(stmt.Integer(1), 22, 23), Text: "1"}}}}}},
	{name: "a table-valued function", src: "select * from generate_series(1)", err: "s4ql: not supported: table-valued function (at offset 14)"},
	{name: "values", src: "values (1)", err: "s4ql: not supported: VALUES as a statement; write SELECT with the values of one row, without FROM, once for each row, with UNION ALL between them (at offset 0)"},
	{name: "with", src: "with c as (select 1) select * from c", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 36}, Table: name("c", "c", 35), Body: &stmt.Body{Name: name("c", "c", 5), Select: &stmt.Select{Span: stmt.Span{Start: 11, End: 19}, Results: []stmt.ResultColumn{{Value: lit(stmt.Integer(1), 18, 19), Text: "1"}}}}}},
	{name: "on after the table", src: "select * from t on 1", err: "s4ql: not supported: ON clause (at offset 16)"},

	// DROP.
	{name: "drop view", src: "drop view t", err: "s4ql: not supported: DROP VIEW (at offset 5)"},
	{name: "drop index", src: "DROP Index t", want: &stmt.DropIndex{Span: stmt.Span{Start: 0, End: 12}, Index: name("t", "t", 11)}},
	{name: "drop trigger", src: "drop trigger t", err: "s4ql: not supported: DROP TRIGGER (at offset 5)"},
	{name: "a schema", src: "drop table temp.t", err: "s4ql: not supported: schema name (at offset 11)"},

	// Slice 5: CREATE TABLE of several columns.
	{name: "create table of three columns", src: "create table t1 (v1 int primary key, v2 text not null, v3 real not null) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 94}, Table: name("t1", "t1", 13), Columns: []stmt.Column{
			column("v1", "v1", 17, stmt.TypeInt, true, false), column("v2", "v2", 37, stmt.TypeText, false, true), column("v3", "v3", 55, stmt.TypeReal, false, true)}}},
	{name: "a primary key that says NOT NULL before", src: "create table t (v int not null primary key) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 65}, Table: name("t", "t", 13), Columns: []stmt.Column{column("v", "v", 16, stmt.TypeInt, true, true)}}},
	{name: "a primary key that says NOT NULL after", src: "create table t (v int primary key not null) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 65}, Table: name("t", "t", 13), Columns: []stmt.Column{column("v", "v", 16, stmt.TypeInt, true, true)}}},
	{name: "the primary key last, and the options in the other order", src: "create table t (a text not null, b blob not null, k integer primary key) without rowid, strict",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 94}, Table: name("t", "t", 13), Columns: []stmt.Column{
			column("a", "a", 16, stmt.TypeText, false, true), column("b", "b", 33, stmt.TypeBlob, false, true), column("k", "k", 50, stmt.TypeInteger, true, false)}}},
	{name: "a column named twice in another case, which SQLite refuses", src: "create table t (v int primary key, V text not null) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 73}, Table: name("t", "t", 13), Columns: []stmt.Column{
			column("v", "v", 16, stmt.TypeInt, true, false), column("V", "V", 35, stmt.TypeText, false, true)}}},
	{name: "a column named twice, once in quotes, which SQLite refuses", src: `create table t ("a" int primary key, b int not null, A int not null) strict, without rowid`,
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 90}, Table: name("t", "t", 13), Columns: []stmt.Column{
			column(`"a"`, "a", 16, stmt.TypeInt, true, false), column("b", "b", 37, stmt.TypeInt, false, true), column("A", "A", 53, stmt.TypeInt, false, true)}}},
	manyColumns("the most columns that SQLite allows", 2000, ""),
	manyColumns("more columns than SQLite allows, which it refuses", 2001, ""),
	manyColumns("a 2001st column named as an earlier one, which SQLite refuses for the number", 2001, "c0"),
	manyColumns("a 2000th column named as an earlier one, which SQLite refuses for the name", 2000, "C1"),
	{name: "a column that is not the primary key and not NOT NULL, before the primary key", src: "create table t (a int, b int primary key) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 63}, Table: name("t", "t", 13), Columns: []stmt.Column{
			column("a", "a", 16, stmt.TypeInt, false, false), column("b", "b", 23, stmt.TypeInt, true, false)}}},
	{name: "two primary keys", src: "create table t (a int primary key, b int primary key) strict, without rowid", err: "s4ql: not supported: second PRIMARY KEY; write one after the columns, with every column of the key, as in PRIMARY KEY (a, b) (at offset 41)"},
	{name: "primary key twice on a column", src: "create table t (a int primary key primary key) strict, without rowid", err: "s4ql: not supported: second PRIMARY KEY; write one after the columns, with every column of the key, as in PRIMARY KEY (a, b) (at offset 34)"},
	{name: "a constraint before a second primary key", src: "create table t (a int primary key not null on conflict abort, b int primary key) strict, without rowid", err: "s4ql: not supported: ON CONFLICT clause (at offset 43)"},
	{name: "no primary key in columns that say NOT NULL", src: "create table t (a int not null, b int not null) strict, without rowid", err: "s4ql: not supported: table without PRIMARY KEY (at offset 46)"},
	{name: "NOT NULL twice", src: "create table t (a int not null not null primary key) strict, without rowid", err: "s4ql: not supported: NULL or NOT NULL constraint (at offset 31)"},
	{name: "NULL on the primary key", src: "create table t (a int primary key null) strict, without rowid", err: "s4ql: not supported: NULL constraint (at offset 34)"},
	{name: "NULL on a column", src: "create table t (a int primary key, b int null) strict, without rowid", err: "s4ql: not supported: NULL constraint (at offset 41)"},
	{name: "NOT NULL with ON CONFLICT", src: "create table t (a int primary key, b int not null on conflict ignore) strict, without rowid", err: "s4ql: not supported: ON CONFLICT clause (at offset 50)"},
	{name: "NOT NULL with ON CONFLICT in a table without a primary key", src: "create table t (a int, b int not null on conflict abort) strict, without rowid", err: "s4ql: not supported: ON CONFLICT clause (at offset 38)"},
	{name: "ASC before a second primary key on a column", src: "create table t (a int primary key asc primary key) strict, without rowid", err: "s4ql: not supported: ASC or DESC (at offset 34)"},
	{name: "ON CONFLICT before a second primary key on a column", src: "create table t (k int primary key, a int not null on conflict abort primary key) strict, without rowid", err: "s4ql: not supported: ON CONFLICT clause (at offset 50)"},
	{name: "a primary key as a table constraint after the columns", src: "create table t (a int primary key, b int not null, primary key (b)) strict, without rowid", err: "s4ql: not supported: second PRIMARY KEY; write one after the columns, with every column of the key, as in PRIMARY KEY (a, b) (at offset 51)"},
	{name: "a unique table constraint", src: "create table t (a int primary key, b int not null, unique (b)) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 84}, Table: name("t", "t", 13), Columns: []stmt.Column{
			column("a", "a", 16, stmt.TypeInt, true, false), column("b", "b", 35, stmt.TypeInt, false, true)},
			Unique: []stmt.Unique{{Columns: []stmt.Name{name("b", "b", 59)}}}}},
	{name: "unique constraints on both sides of the primary key, without a comma between two", src: `create table t (a int unique, b int, primary key (b), unique ("A", b) unique (b, a)) strict, without rowid`,
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 106}, Table: name("t", "t", 13), Columns: []stmt.Column{
			column("a", "a", 16, stmt.TypeInt, false, false), column("b", "b", 30, stmt.TypeInt, true, false)},
			PrimaryKey: []stmt.Name{name("b", "b", 50)},
			Unique: []stmt.Unique{{Columns: []stmt.Name{name("a", "a", 16)}, BeforePrimaryKey: true},
				{Columns: []stmt.Name{name(`"A"`, "A", 62), name("b", "b", 67)}}, {Columns: []stmt.Name{name("b", "b", 78), name("a", "a", 81)}}}}},
	{name: "a unique constraint after a primary key of the type INTEGER, whose index SQLite makes last", src: "create table t (a integer primary key, b int unique) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 74}, Table: name("t", "t", 13), Columns: []stmt.Column{
			column("a", "a", 16, stmt.TypeInteger, true, false), column("b", "b", 39, stmt.TypeInt, false, false)},
			Unique: []stmt.Unique{{Columns: []stmt.Name{name("b", "b", 39)}, BeforePrimaryKey: true}}}},
	{name: "a unique constraint of a column that the table does not have, which SQLite refuses", src: "create table t (a int primary key, unique (b)) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 68}, Table: name("t", "t", 13), Columns: []stmt.Column{column("a", "a", 16, stmt.TypeInt, true, false)},
			Unique: []stmt.Unique{{Columns: []stmt.Name{name("b", "b", 43)}}}}},
	{name: "unique on the column of the primary key, before it", src: "create table t (a int unique primary key) strict, without rowid", err: "s4ql: not supported: PRIMARY KEY on the columns of a UNIQUE; leave the UNIQUE out, since the key is unique (at offset 29)"},
	{name: "a primary key as a table constraint on the column of a unique constraint", src: "create table t (a int unique, primary key (a)) strict, without rowid", err: "s4ql: not supported: PRIMARY KEY on the columns of a UNIQUE; leave the UNIQUE out, since the key is unique (at offset 30)"},
	{name: "unique twice on a column", src: "create table t (k int primary key, a int unique unique) strict, without rowid", err: "s4ql: not supported: second UNIQUE on the same columns; leave it out, since it changes nothing (at offset 48)"},
	{name: "unique twice on the same columns", src: "create table t (k int primary key, a int, b int, unique (a, b), unique (A, B)) strict, without rowid", err: "s4ql: not supported: second UNIQUE on the same columns; leave it out, since it changes nothing (at offset 64)"},
	{name: "a name of a unique constraint of a column", src: "create table t (k int primary key, a int constraint u unique) strict, without rowid", err: "s4ql: not supported: CONSTRAINT name of a UNIQUE; leave it out, since a name changes nothing (at offset 41)"},
	{name: "a unique constraint of a column with on conflict ignore", src: "create table t (k int primary key, a int unique on conflict ignore) strict, without rowid", err: "s4ql: not supported: ON CONFLICT IGNORE in a UNIQUE; leave it out, and write ON CONFLICT DO NOTHING in the INSERT, with the columns of the UNIQUE as its target (at offset 48)"},
	{name: "a unique constraint with on conflict abort", src: "create table t (k int primary key, a int, unique (a) on conflict abort) strict, without rowid", err: "s4ql: not supported: ON CONFLICT ABORT in a UNIQUE; leave it out, since it changes nothing (at offset 53)"},
	{name: "a unique constraint with on conflict replace", src: "create table t (k int primary key, a int, unique (a) on conflict replace) strict, without rowid", err: "s4ql: not supported: ON CONFLICT REPLACE in a UNIQUE; leave it out, and before the INSERT, for one row at a time and in the same transaction, delete the row with another key that has the values, unless it has other unique values of the new row too (at offset 53)"},
	{name: "a unique constraint with on conflict fail", src: "create table t (k int primary key, a int, unique (a) on conflict fail) strict, without rowid", err: "s4ql: not supported: ON CONFLICT FAIL in a UNIQUE; leave it out, and if no row references a later one of the INSERT, insert each row in a statement of its own, in one transaction, with each value that a row or a default computes from the current time given as an argument, all from one reading of the clock, and stop at the first error, and then commit if it is of the UNIQUE, which keeps the rows before it, and roll back for any other error (at offset 53)"},
	{name: "a unique constraint with on conflict rollback", src: "create table t (k int primary key, a int, unique (a) on conflict rollback) strict, without rowid", err: "s4ql: not supported: ON CONFLICT ROLLBACK in a UNIQUE; leave it out, and roll the transaction back when an INSERT or UPDATE fails for the constraint (at offset 53)"},
	{name: "asc in a unique constraint", src: "create table t (k int primary key, a int, unique (a asc)) strict, without rowid", err: "s4ql: not supported: ASC in a UNIQUE; leave it out, since it changes nothing (at offset 52)"},
	{name: "desc in a unique constraint", src: "create table t (k int primary key, a int, unique (a desc)) strict, without rowid", err: "s4ql: not supported: DESC in a UNIQUE; leave it out, since the same values are unique, and write CREATE UNIQUE INDEX for an index in that order (at offset 52)"},
	{name: "a column twice in a unique constraint", src: "create table t (k int primary key, a int, unique (a, A)) strict, without rowid", err: "s4ql: not supported: column named twice in a UNIQUE; name it once (at offset 53)"},
	{name: "an expression in a unique constraint", src: "create table t (k int primary key, a int, unique (a + 1)) strict, without rowid", err: "s4ql: not supported: expression in a UNIQUE (at offset 50)"},
	{name: "parentheses in a unique constraint", src: "create table t (k int primary key, a int, unique ((a))) strict, without rowid", err: "s4ql: not supported: parentheses around a column of a UNIQUE; write the name without them (at offset 50)"},
	{name: "a single-quoted name in a unique constraint", src: "create table t (k int primary key, a int, unique ('a')) strict, without rowid", err: "s4ql: not supported: single-quoted name in a UNIQUE; write it bare or in double quotes (at offset 50)"},
	{name: "collate nocase in a unique constraint", src: "create table t (k int primary key, a text, unique (a collate nocase)) strict, without rowid", err: "s4ql: not supported: COLLATE NOCASE in a UNIQUE; leave it out, and write lower(?) for every value of the column, with the text as written in another column if you need it (at offset 51)"},
	{name: "collate binary in a unique constraint", src: "create table t (k int primary key, a text, unique (a collate binary)) strict, without rowid", err: "s4ql: not supported: COLLATE BINARY in a UNIQUE; leave it out, since it changes nothing (at offset 51)"},
	{name: "collate rtrim in a unique constraint", src: "create table t (k int primary key, a text, unique (a collate rtrim)) strict, without rowid", err: "s4ql: not supported: COLLATE in a UNIQUE (at offset 51)"},
	{name: "a bare true in a unique constraint", src: "create table t (k int primary key, a text, unique (true)) strict, without rowid", err: "s4ql: not supported: TRUE or FALSE in a UNIQUE; write a column of that name in double quotes (at offset 51)"},
	{name: "a primary key of two columns", src: "create table t (a int not null, b int not null, primary key (a, b)) strict, without rowid",
		want: keyed("t", 13, 89, []stmt.Name{name("a", "a", 61), name("b", "b", 64)}, column("a", "a", 16, stmt.TypeInt, true, true), column("b", "b", 32, stmt.TypeInt, true, true))},
	{name: "a primary key in another order than the columns, in other spellings", src: `create table if not exists t (a int, "b c" text, c blob, primary key ("B C", A)) without rowid, strict;`,
		want: ifNotExists(keyed("t", 27, 103, []stmt.Name{name(`"B C"`, "B C", 70), name("A", "A", 77)}, column("a", "a", 30, stmt.TypeInt, true, false), column(`"b c"`, "b c", 37, stmt.TypeText, true, false), column("c", "c", 49, stmt.TypeBlob, false, false)))},
	{name: "a primary key with a column that the table does not have, which SQLite refuses", src: `create table t (a int, primary key (a, zz, yy)) strict, without rowid`,
		want: keyed("t", 13, 69, []stmt.Name{name("a", "a", 36), name("zz", "zz", 39), name("yy", "yy", 43)}, column("a", "a", 16, stmt.TypeInt, true, false))},
	{name: "a primary key with a column in quotes that the table does not have, which SQLite refuses", src: `create table t (a int, primary key ("zz")) strict, without rowid`,
		want: keyed("t", 13, 64, []stmt.Name{name(`"zz"`, "zz", 36)}, column("a", "a", 16, stmt.TypeInt, false, false))},
	{name: "a column named twice before a missing column of the primary key, which SQLite refuses for the name", src: `create table t (a int, A int, primary key (a, zz)) strict, without rowid`,
		want: keyed("t", 13, 72, []stmt.Name{name("a", "a", 43), name("zz", "zz", 46)}, column("a", "a", 16, stmt.TypeInt, true, false), column("A", "A", 23, stmt.TypeInt, false, false))},
	{name: "a primary key twice as a table constraint", src: "create table t (a int, b int, primary key (a), primary key (b)) strict, without rowid", err: "s4ql: not supported: second PRIMARY KEY; write one after the columns, with every column of the key, as in PRIMARY KEY (a, b) (at offset 47)"},
	{name: "a primary key with a name", src: "create table t (a int, b int, constraint pk primary key (a, b)) strict, without rowid", err: "s4ql: not supported: CONSTRAINT name of a PRIMARY KEY; leave it out, since a name changes nothing (at offset 28)"},
	{name: "a name of another table constraint", src: "create table t (a int primary key, constraint u unique (a)) strict, without rowid", err: "s4ql: not supported: CONSTRAINT name of a UNIQUE; leave it out, since a name changes nothing (at offset 33)"},
	{name: "a name of no table constraint", src: "create table t (a int primary key, constraint u) strict, without rowid", err: "s4ql: not supported: table constraint (at offset 33)"},
	{name: "a table constraint after the primary key", src: "create table t (a int, primary key (a), unique (a)) strict, without rowid", err: "s4ql: not supported: UNIQUE on the columns of the PRIMARY KEY; leave it out, since the key is unique (at offset 40)"},
	{name: "a table constraint after the primary key without a comma", src: "create table t (a int, primary key (a) check (a > 0)) strict, without rowid", err: "s4ql: not supported: table constraint (at offset 39)"},
	{name: "a column twice in the primary key", src: "create table t (a int, b int, primary key (a, b, A)) strict, without rowid", err: "s4ql: not supported: column named twice in a PRIMARY KEY; name it once (at offset 49)"},
	{name: "DESC in the primary key", src: "create table t (a int, b int, primary key (a desc, b)) strict, without rowid", err: "s4ql: not supported: DESC in a PRIMARY KEY; leave it out, since ORDER BY with DESC on every column reads the key backward, and create an index for an order of mixed directions (at offset 45)"},
	{name: "ASC in the primary key", src: "create table t (a int, b int, primary key (a, b asc)) strict, without rowid", err: "s4ql: not supported: ASC in a PRIMARY KEY; leave it out, since it changes nothing (at offset 48)"},
	{name: "NULLS FIRST in the primary key, which SQLite refuses", src: "create table t (a int, b int, primary key (a nulls first, b)) strict, without rowid", err: "s4ql: not supported: NULLS FIRST or NULLS LAST (at offset 45)"},
	{name: "COLLATE BINARY in the primary key", src: "create table t (a text, b int, primary key (a collate \"Binary\", b)) strict, without rowid", err: "s4ql: not supported: COLLATE BINARY in a PRIMARY KEY; leave it out, since it changes nothing (at offset 44)"},
	{name: "COLLATE in the primary key", src: "create table t (a text, b int, primary key (a collate nocase, b)) strict, without rowid", err: "s4ql: not supported: COLLATE NOCASE in a PRIMARY KEY; leave it out, and write lower(?) for every value of the column, with the text as written in another column if you need it (at offset 44)"},
	{name: "parentheses in the primary key", src: "create table t (a int, primary key ((a))) strict, without rowid", err: "s4ql: not supported: parentheses around a column of a PRIMARY KEY; write the name without them (at offset 36)"},
	{name: "an expression in parentheses in the primary key, which SQLite refuses", src: "create table t (a int, primary key ((a + 1))) strict, without rowid", err: "s4ql: not supported: expression in a PRIMARY KEY (at offset 36)"},
	{name: "COLLATE 'BINARY' in the primary key", src: "create table t (a text, b int, primary key (a collate 'BINARY', b)) strict, without rowid", err: "s4ql: not supported: COLLATE BINARY in a PRIMARY KEY; leave it out, since it changes nothing (at offset 44)"},
	{name: "COLLATE [Binary] in the primary key", src: "create table t (a text, b int, primary key (a collate [Binary], b)) strict, without rowid", err: "s4ql: not supported: COLLATE BINARY in a PRIMARY KEY; leave it out, since it changes nothing (at offset 44)"},
	{name: "COLLATE `binary` in the primary key", src: "create table t (a text, b int, primary key (a collate `binary`, b)) strict, without rowid", err: "s4ql: not supported: COLLATE BINARY in a PRIMARY KEY; leave it out, since it changes nothing (at offset 44)"},
	{name: "COLLATE RTRIM in the primary key", src: "create table t (a text, primary key (a collate rtrim)) strict, without rowid", err: "s4ql: not supported: COLLATE in a PRIMARY KEY (at offset 37)"},
	{name: "two pairs of parentheses in the primary key", src: "create table t (a text, primary key (((a)))) strict, without rowid", err: "s4ql: not supported: parentheses around a column of a PRIMARY KEY; write the name without them (at offset 37)"},
	{name: "a string in parentheses in the primary key", src: "create table t (a text, primary key (('a'))) strict, without rowid", err: "s4ql: not supported: parentheses around a column of a PRIMARY KEY; write the name without them (at offset 37)"},
	{name: "a collation in parentheses in the primary key", src: "create table t (a text, primary key ((a collate binary))) strict, without rowid", err: "s4ql: not supported: parentheses around a column of a PRIMARY KEY; write the name without them (at offset 37)"},
	{name: "parentheses in a collation in the primary key", src: "create table t (a text, primary key ((a) collate binary)) strict, without rowid", err: "s4ql: not supported: COLLATE BINARY in a PRIMARY KEY; leave it out, since it changes nothing (at offset 37)"},
	{name: "a string in the primary key, which SQLite reads as a name", src: "create table t (a int, primary key ('a')) strict, without rowid", err: "s4ql: not supported: single-quoted name in a PRIMARY KEY; write it bare or in double quotes (at offset 36)"},
	{name: "a number in the primary key, which SQLite refuses", src: "create table t (a int, primary key (1)) strict, without rowid", err: "s4ql: not supported: expression in a PRIMARY KEY (at offset 36)"},
	{name: "an expression in the primary key, which SQLite refuses", src: "create table t (a int, primary key (a + 1)) strict, without rowid", err: "s4ql: not supported: expression in a PRIMARY KEY (at offset 36)"},
	{name: "a column with its table in the primary key, which SQLite refuses", src: "create table t (a int, primary key (t.a)) strict, without rowid", err: "s4ql: not supported: column with the name of a table (at offset 36)"},
	{name: "TRUE in the primary key", src: "create table t (a int, primary key (true)) strict, without rowid", err: "s4ql: not supported: TRUE or FALSE in a PRIMARY KEY; write a column of that name in double quotes (at offset 36)"},
	{name: "AUTOINCREMENT in the primary key", src: "create table t (a integer, primary key (a autoincrement)) strict, without rowid", err: "s4ql: not supported: AUTOINCREMENT (at offset 42)"},
	{name: "ON CONFLICT REPLACE after the primary key", src: "create table t (a int, b int, primary key (a, b) on conflict replace) strict, without rowid", err: "s4ql: not supported: ON CONFLICT REPLACE in a PRIMARY KEY; leave it out, and in the INSERT write ON CONFLICT (key) DO UPDATE SET, and set every column of the table other than the key to its excluded.column, or DO NOTHING if there is no other column, and before it, for one row at a time and in the same transaction, delete the rows that reference the row ON DELETE CASCADE, and set the columns of those that do ON DELETE SET NULL to NULL (at offset 49)"},
	{name: "ON CONFLICT IGNORE after the primary key", src: "create table t (a int, b int, primary key (a, b) on conflict ignore) strict, without rowid", err: "s4ql: not supported: ON CONFLICT IGNORE in a PRIMARY KEY; leave it out, and write ON CONFLICT (key) DO NOTHING in the INSERT (at offset 49)"},
	{name: "ON CONFLICT ABORT after the primary key", src: "create table t (a int, b int, primary key (a, b) on conflict abort) strict, without rowid", err: "s4ql: not supported: ON CONFLICT ABORT in a PRIMARY KEY; leave it out, since it changes nothing (at offset 49)"},
	{name: "ON CONFLICT FAIL after the primary key", src: "create table t (a int, b int, primary key (a, b) on conflict fail) strict, without rowid", err: "s4ql: not supported: ON CONFLICT FAIL in a PRIMARY KEY; leave it out, and if no row references a later one of the INSERT, insert each row in a statement of its own, in one transaction, with each value that a row or a default computes from the current time given as an argument, all from one reading of the clock, and stop at the first error, and then commit if it is of the key, which keeps the rows before it, and roll back for any other error (at offset 49)"},
	{name: "ON CONFLICT ROLLBACK after the primary key", src: "create table t (a int, b int, primary key (a, b) on conflict rollback) strict, without rowid", err: "s4ql: not supported: ON CONFLICT ROLLBACK in a PRIMARY KEY; leave it out, and roll the transaction back when an INSERT or UPDATE fails for the key (at offset 49)"},
	{name: "a column constraint before the primary key as a table constraint", src: "create table t (a int unique, b int, primary key (a, b)) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 78}, Table: name("t", "t", 13), Columns: []stmt.Column{
			column("a", "a", 16, stmt.TypeInt, true, false), column("b", "b", 30, stmt.TypeInt, true, false)},
			PrimaryKey: []stmt.Name{name("a", "a", 50), name("b", "b", 53)},
			Unique:     []stmt.Unique{{Columns: []stmt.Name{name("a", "a", 16)}, BeforePrimaryKey: true}}}},
	{name: "a column constraint at the end of the last column before the primary key", src: "create table t (a int, b int collate nocase, primary key (a, b)) strict, without rowid", err: "s4ql: not supported: COLLATE (at offset 29)"},
	keyOf("the longest primary key", 250, ""),
	keyOf("a primary key of more columns", 251, "s4ql: not supported: more than 250 columns in a PRIMARY KEY"),
	{name: "a second column without a type", src: "create table t (a int primary key, b) strict, without rowid", err: "s4ql: not supported: column without a type (at offset 36)"},

	// Slice 5: INSERT of several values.
	{name: "insert without a column list", src: "insert into t1 values (1, 'a', 1.5)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 35}, Table: name("t1", "t1", 12), Values: []stmt.Term{
			lit(stmt.Integer(1), 23, 24), lit(stmt.Text("a"), 26, 29), lit(stmt.Real(1.5), 31, 34)}}},
	{name: "insert of a list of columns in another order", src: "insert into t1 (v3, v1, v2) values (2.5, 2, 'b')",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 48}, Table: name("t1", "t1", 12), Columns: []stmt.Name{name("v3", "v3", 16), name("v1", "v1", 20), name("v2", "v2", 24)},
			Values: []stmt.Term{lit(stmt.Real(2.5), 36, 39), lit(stmt.Integer(2), 41, 42), lit(stmt.Text("b"), 44, 47)}}},
	{name: "insert of three parameters", src: "insert into t1 (v1, v2, v3) values (?, ?, ?)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 44}, Table: name("t1", "t1", 12), Columns: []stmt.Name{name("v1", "v1", 16), name("v2", "v2", 20), name("v3", "v3", 24)},
			Values: []stmt.Term{param(1, 36), param(2, 39), param(3, 42)}}},
	{name: "insert of a literal and a parameter", src: "insert into t (v, w) values (-1, ?)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 35}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15), name("w", "w", 18)},
			Values: []stmt.Term{lit(stmt.Integer(-1), 29, 31), param(1, 33)}}},
	{name: "insert of more values than columns, which SQLite refuses", src: "insert into t (v) values (1, 2)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 31}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)},
			Values: []stmt.Term{lit(stmt.Integer(1), 26, 27), lit(stmt.Integer(2), 29, 30)}}},
	{name: "insert of fewer values than columns, which SQLite refuses", src: "insert into t (v, w) values (1)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 31}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15), name("w", "w", 18)},
			Values: []stmt.Term{lit(stmt.Integer(1), 29, 30)}}},
	{name: "insert of a parameter without a column list", src: "insert into t values (?)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 24}, Table: name("t", "t", 12), Values: []stmt.Term{param(1, 22)}}},
	{name: "a column named twice in a list", src: "insert into t1 (v1, v2, v2) values (1, 'a', 'b')", err: "s4ql: not supported: column named twice (at offset 24)"},
	{name: "a column named twice in another case", src: "insert into t (a, A) values (1, 2)", err: "s4ql: not supported: column named twice (at offset 18)"},
	{name: "a column named twice, once in quotes", src: `insert into t (a, "a") values (1, 2)`, err: "s4ql: not supported: column named twice (at offset 18)"},
	{name: "two rows without a column list", src: "insert into t values (1), (2)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 29}, Table: name("t", "t", 12), Values: []stmt.Term{{Value: stmt.Integer(1), Span: stmt.Span{Start: 22, End: 23}}}, More: [][]stmt.Term{{{Value: stmt.Integer(2), Span: stmt.Span{Start: 27, End: 28}}}}}},
	{name: "null as a second value", src: "insert into t values (1, null)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 30}, Table: name("t", "t", 12), Values: []stmt.Term{lit(stmt.Integer(1), 22, 23), lit(stmt.Null{}, 25, 29)}}},
	{name: "a numbered parameter after a plain one", src: "insert into t (a, b) values (?, ?1)", err: "s4ql: not supported: parameters of two kinds, ? and ?1; write every parameter of the statement as one kind, ?, ?1, :name, @name, or $name (at offset 32)"},
	{name: "a second column in brackets", src: "insert into t (a, [b]) values (1, 2)", err: "s4ql: not supported: name in brackets (at offset 18)"},
	{name: "a second column in single quotes", src: "insert into t (a, '') values (1, 2)", err: "s4ql: not supported: single-quoted name (at offset 18)"},

	// Slice 5: SELECT of columns.
	{name: "select of a column", src: "select v from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 15}, Table: name("t", "t", 14), Columns: []stmt.Name{name("v", "v", 7)}}},
	{name: "select of columns in any order, one twice", src: "select v2, v1, v2 from t1",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 25}, Table: name("t1", "t1", 23), Columns: []stmt.Name{name("v2", "v2", 7), name("v1", "v1", 11), name("v2", "v2", 15)}}},
	{name: "select of a column in quotes and in two cases", src: `select "a b", A, a from t`,
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 25}, Table: name("t", "t", 24), Columns: []stmt.Name{name(`"a b"`, "a b", 7), name("A", "A", 14), name("a", "a", 17)}}},
	{name: "select of a column named by a keyword", src: "select abort from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 19}, Table: name("t", "t", 18), Columns: []stmt.Name{name("abort", "abort", 7)}}},
	{name: "select of a column named true in quotes", src: `select "true" from t`,
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 20}, Table: name("t", "t", 19), Columns: []stmt.Name{name(`"true"`, "true", 7)}}},
	{name: "a column and *", src: "select v, * from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 18}, Table: name("t", "t", 17), Results: []stmt.ResultColumn{{Column: name("v", "v", 7)}, {Star: true}}}},
	{name: "* and a column", src: "select *, v from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 18}, Table: name("t", "t", 17), Results: []stmt.ResultColumn{{Star: true}, {Column: name("v", "v", 10)}}}},
	{name: "DISTINCT before * and a column", src: "select distinct *, v from t",
		want: &stmt.Select{Distinct: true, DistinctAt: 7, Span: stmt.Span{Start: 0, End: 27}, Table: name("t", "t", 26), Results: []stmt.ResultColumn{{Star: true}, {Column: name("v", "v", 19)}}}},
	{name: "DISTINCT before TRUE", src: "select distinct true from t", err: "s4ql: not supported: TRUE or FALSE (at offset 16)"},
	{name: "DISTINCT before a literal", src: "select distinct 1 from t",
		want: &stmt.Select{Distinct: true, DistinctAt: 7, Span: stmt.Span{Start: 0, End: 24}, Table: name("t", "t", 23), Results: []stmt.ResultColumn{{Value: lit(stmt.Integer(1), 16, 17), Text: "1"}}}},
	{name: "an alias of a column with as", src: "select v as a from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 20}, Table: name("t", "t", 19), Results: []stmt.ResultColumn{{Column: name("v", "v", 7), Alias: name("a", "a", 12)}}}},
	{name: "an alias of a column", src: "select v a from t", err: "s4ql: not supported: alias without AS (at offset 9)"},
	{name: "a column with its schema and table", src: "select main.t.v from t", err: "s4ql: not supported: column with the name of a table (at offset 7)"},
	{name: "an expression of a column", src: "select v + 1 from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 19}, Table: name("t", "t", 18), Results: []stmt.ResultColumn{
			{Value: ex(eop(stmt.ExprAdd, 7, 12, ec("v", 7), ev(stmt.Integer(1), 11, 12)), 7, 12), Text: "v + 1"}}}},
	{name: "a string in the select list", src: "select 'v' from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 17}, Table: name("t", "t", 16), Results: []stmt.ResultColumn{{Value: lit(stmt.Text("v"), 7, 10), Text: "'v'"}}}},
	{name: "true in the select list", src: "select true from t", err: "s4ql: not supported: TRUE or FALSE (at offset 7)"},
	{name: "false after a column", src: "select v, FALSE from t", err: "s4ql: not supported: TRUE or FALSE (at offset 10)"},
	{name: "a column in brackets", src: "select [v] from t", err: "s4ql: not supported: name in brackets (at offset 7)"},
	{name: "a column in backticks", src: "select `v` from t", err: "s4ql: not supported: name in backticks (at offset 7)"},
	{name: "an empty column name in select", src: `select "" from t`, err: "s4ql: not supported: empty name (at offset 7)"},

	// The select list: expressions and aliases.
	{name: "an alias of an expression, ordered by", src: "select v + ? as n, * from t order by n desc",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 43}, Table: name("t", "t", 26), Results: []stmt.ResultColumn{
			{Value: ex(eop(stmt.ExprAdd, 7, 12, ec("v", 7), ep(1, 11)), 7, 12), Alias: name("n", "n", 16)}, {Star: true}},
			OrderBy: []stmt.OrderColumn{{Name: name("n", "n", 37), Result: 1, Descending: true}}}},
	{name: "an alias with the name of a column of another result column, ordered by", src: "select v as w, w as v from t order by v",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 39}, Table: name("t", "t", 27), Results: []stmt.ResultColumn{
			{Column: name("v", "v", 7), Alias: name("w", "w", 12)}, {Column: name("w", "w", 15), Alias: name("v", "v", 20)}},
			OrderBy: []stmt.OrderColumn{{Name: name("v", "v", 38), Result: 2}}}},
	{name: "a column of ORDER BY that is no alias", src: "select v as n, -w from t order by w",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 35}, Table: name("t", "t", 23), Results: []stmt.ResultColumn{
			{Column: name("v", "v", 7), Alias: name("n", "n", 12)}, {Value: ex(eneg(15, 17, ec("w", 16)), 15, 17), Text: "-w"}},
			OrderBy: []stmt.OrderColumn{{Name: name("w", "w", 34)}}}},
	{name: "a parameter and a comment in the text of a result column", src: "select ? /* c */ , v -- c\n from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 33}, Table: name("t", "t", 32), Results: []stmt.ResultColumn{
			{Value: param(1, 7), Text: "? /* c */"}, {Column: name("v", "v", 19)}}}},
	{name: "a column in parentheses in the select list", src: "select (v) as w from t", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 7)"},
	{name: "an alias in single quotes", src: "select v as 'n' from t", err: "s4ql: not supported: single-quoted name (at offset 12)"},
	{name: "an empty alias", src: `select v as "" from t`, err: "s4ql: not supported: empty name (at offset 12)"},
	{name: "an alias without AS of an expression", src: "select v + 1 n from t", err: "s4ql: not supported: alias without AS (at offset 13)"},
	{name: "AS without an alias", src: "select v as from t", err: `near "from": syntax error`},
	{name: "upper() as a result column", src: "select quote(v) from t", err: "s4ql: not supported: function that s4ql does not have; select the column and compute the value in the application (at offset 7)"},
	{name: "DISTINCT before an expression", src: "select distinct v + 1 from t",
		want: &stmt.Select{Distinct: true, DistinctAt: 7, Span: stmt.Span{Start: 0, End: 28}, Table: name("t", "t", 27), Results: []stmt.ResultColumn{{Value: ex(eop(stmt.ExprAdd, 16, 21, ec("v", 16), ev(stmt.Integer(1), 20, 21)), 16, 21), Text: "v + 1"}}}},
	{name: "an expression without FROM", src: "select 1 + 1",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 12}, Results: []stmt.ResultColumn{
			{Value: ex(eop(stmt.ExprAdd, 7, 12, ev(stmt.Integer(1), 7, 8), ev(stmt.Integer(1), 11, 12)), 7, 12), Text: "1 + 1"}}}},
	{name: "an alias in ORDER BY twice", src: "select v + 1 as n from t order by n, n", err: "s4ql: not supported: column named twice in ORDER BY; leave out the later one (at offset 37)"},
	{name: "an alias of a column and the column in ORDER BY", src: "select v as n from t order by n, v", err: "s4ql: not supported: column named twice in ORDER BY; leave out the later one (at offset 33)"},
	{name: "a column and its alias in ORDER BY", src: "select v as n from t order by v, N", err: "s4ql: not supported: column named twice in ORDER BY; leave out the later one (at offset 33)"},
	{name: "an alias after * in ORDER BY, which a column of * of its name would win over", src: "select *, v + 1 as w from t order by w",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 38}, Table: name("t", "t", 26),
			Results: []stmt.ResultColumn{{Star: true}, {Value: ex(eop(stmt.ExprAdd, 10, 15, ec("v", 10), ev(stmt.Integer(1), 14, 15)), 10, 15), Alias: name("w", "w", 19)}},
			OrderBy: []stmt.OrderColumn{{Name: name("w", "w", 37), Result: 2}}}},
	{name: "an alias of a column after * in ORDER BY", src: "select *, v as w from t order by v, w",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 37}, Table: name("t", "t", 22),
			Results: []stmt.ResultColumn{{Star: true}, {Column: name("v", "v", 10), Alias: name("w", "w", 15)}},
			OrderBy: []stmt.OrderColumn{oc(name("v", "v", 33), false), {Name: name("w", "w", 36), Result: 2}}}},
	{name: "an alias in RETURNING", src: "insert into t values (1) returning v as x",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 41}, Table: name("t", "t", 12), Values: []stmt.Term{lit(stmt.Integer(1), 22, 23)}, Returning: retOf(25, 41, []stmt.ResultColumn{{Column: name("v", "v", 35), Alias: name("x", "x", 40)}})}},
	{name: "an expression in RETURNING", src: "insert into t values (1) returning v + 1",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 40}, Table: name("t", "t", 12), Values: []stmt.Term{lit(stmt.Integer(1), 22, 23)}, Returning: retOf(25, 40, []stmt.ResultColumn{{Value: ex(eop(stmt.ExprAdd, 35, 40, ec("v", 35), ev(stmt.Integer(1), 39, 40)), 35, 40), Text: "v + 1"}})}},
	{name: "a comma before from", src: "select v, from t", err: `near "from": syntax error`},
	{name: "a column without from", src: "select v", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 8}, Columns: []stmt.Name{name("v", "v", 7)}}},

	// The select list, step 2: a select without FROM.
	{name: "a literal without FROM", src: "select 1",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 8}, Results: []stmt.ResultColumn{{Value: lit(stmt.Integer(1), 7, 8), Text: "1"}}}},
	{name: "a string with an alias without FROM", src: "select 'test' as value;",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 23}, Results: []stmt.ResultColumn{{Value: lit(stmt.Text("test"), 7, 13), Alias: name("value", "value", 17)}}}},
	{name: "parameters, a call, and NULL without FROM", src: "select ? + 1 as n, lower(?), null",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 33}, Results: []stmt.ResultColumn{
			{Value: ex(eop(stmt.ExprAdd, 7, 12, ep(1, 7), ev(stmt.Integer(1), 11, 12)), 7, 12), Alias: name("n", "n", 16)},
			{Value: ex(ecall(stmt.FuncLower, 19, 27, ep(2, 25)), 19, 27), Text: "lower(?)"},
			{Value: lit(stmt.Null{}, 29, 33), Text: "null"}}}},
	{name: "a column and * without FROM", src: "select v, *", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 11}, Results: []stmt.ResultColumn{{Column: name("v", "v", 7)}, {Star: true}}}},
	{name: "WHERE without FROM", src: "select 1 where ? > 0", err: "s4ql: not supported: WHERE without FROM (at offset 9)"},
	{name: "WHERE without FROM of a name that SQLite does not find", src: "select 1 where nope = 1", err: "s4ql: not supported: WHERE without FROM (at offset 9)"},
	{name: "ORDER BY without FROM", src: "select 1 as n order by n", err: "s4ql: not supported: ORDER BY without FROM (at offset 14)"},
	{name: "LIMIT without FROM", src: "select 1 limit 1", err: "s4ql: not supported: LIMIT without FROM (at offset 9)"},
	{name: "a refused result column without FROM before its WHERE", src: "select quote('a') where 1", err: "s4ql: not supported: function that s4ql does not have; compute the value in the application and pass it as a ? (at offset 7)"},
	{name: "an alias without AS without FROM", src: "select 1 n", err: "s4ql: not supported: alias without AS (at offset 9)"},
	{name: "DISTINCT without FROM", src: "select distinct 1",
		want: &stmt.Select{Distinct: true, DistinctAt: 7, Span: stmt.Span{Start: 0, End: 17}, Results: []stmt.ResultColumn{{Value: lit(stmt.Integer(1), 16, 17), Text: "1"}}}},
	{name: "a literal in parentheses without FROM", src: "select (1)", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 7)"},
	{name: "GROUP BY without FROM", src: "select 1 group by 1", err: "s4ql: not supported: GROUP BY clause (at offset 9)"},
	{name: "WHERE without FROM and without a condition", src: "select 1 where", err: "incomplete input"},

	// The select list, step 3: a comparison and EXISTS as a value.
	{name: "a comparison as a result column", src: "select v = 1 from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 19}, Table: name("t", "t", 18), Results: []stmt.ResultColumn{
			{Value: ex(ecmp(stmt.OpEqual, 7, 12, ec("v", 7), ev(stmt.Integer(1), 11, 12)), 7, 12), Text: "v = 1"}}}},
	{name: "a test for NULL as a result column", src: "select v is null from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 23}, Table: name("t", "t", 22), Results: []stmt.ResultColumn{
			{Value: ex(eisnull(stmt.OpIsNull, 7, 16, ec("v", 7)), 7, 16), Text: "v is null"}}}},
	{name: "EXISTS as a result column", src: "select exists (select k from u) from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 38}, Table: name("t", "t", 37), Results: []stmt.ResultColumn{
			{Value: ex(eexists(1, 7, 31), 7, 31), Text: "exists (select k from u)"}},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 15, End: 30}, Table: name("u", "u", 29), Columns: []stmt.Name{name("k", "k", 22)}}}}},
	{name: "a comparison without FROM", src: "select 1 = 1",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 12}, Results: []stmt.ResultColumn{
			{Value: ex(ecmp(stmt.OpEqual, 7, 12, ev(stmt.Integer(1), 7, 8), ev(stmt.Integer(1), 11, 12)), 7, 12), Text: "1 = 1"}}}},
	{name: "NULL in a test for NULL and in a comparison", src: "select null is not null, ? <> null",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 34}, Results: []stmt.ResultColumn{
			{Value: ex(eisnull(stmt.OpIsNotNull, 7, 23, ev(stmt.Null{}, 7, 11)), 7, 23), Text: "null is not null"},
			{Value: ex(ecmp(stmt.OpNotEqual, 25, 34, ep(1, 25), ev(stmt.Null{}, 30, 34)), 25, 34), Text: "? <> null"}}}},
	{name: "EXISTS of * without FROM, as glue's migrations ask, with an alias and a comparison", src: "select exists (select * from migrations) as e, k < ? from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 59}, Table: name("t", "t", 58), Results: []stmt.ResultColumn{
			{Value: ex(eexists(1, 7, 40), 7, 40), Alias: name("e", "e", 44)},
			{Value: ex(ecmp(stmt.OpLess, 47, 52, ec("k", 47), ep(1, 51)), 47, 52), Text: "k < ?"}},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 15, End: 39}, Table: name("migrations", "migrations", 29)}}}},
	{name: "EXISTS in WHERE, with an expression in its select list and parameters", src: "select k from t where exists (select v / ?, x from u where x = ?) and k > ?",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 75}, Table: name("t", "t", 14), Columns: []stmt.Name{name("k", "k", 7)},
			Where: []stmt.Condition{condExists(1, 22, 65), cond(name("k", "k", 70), stmt.OpGreater, param(3, 74))},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 30, End: 64}, Table: name("u", "u", 51), Results: []stmt.ResultColumn{
				{Value: ex(eop(stmt.ExprDivide, 37, 42, ec("v", 37), ep(1, 41)), 37, 42), Text: "v / ?"}, {Column: name("x", "x", 44)}},
				Where: []stmt.Condition{cond(name("x", "x", 59), stmt.OpEqual, param(2, 63))}}}}},
	{name: "EXISTS in the WHERE of an update", src: "update t set k = 1 where exists (select x from u)",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 49}, Table: name("t", "t", 7), Set: []stmt.Assignment{{Column: name("k", "k", 13), Value: lit(stmt.Integer(1), 17, 18)}},
			Where:      []stmt.Condition{condExists(1, 25, 49)},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 33, End: 48}, Table: name("u", "u", 47), Columns: []stmt.Name{name("x", "x", 40)}}}}},
	{name: "EXISTS after a scalar subquery in the WHERE of a delete", src: "delete from t where k = (select x from u) and exists (select * from u where x < ?)",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 82}, Table: name("t", "t", 12),
			Where: []stmt.Condition{cond(name("k", "k", 20), stmt.OpEqual, stmt.Term{Subquery: 1, Span: stmt.Span{Start: 24, End: 41}}), condExists(2, 46, 82)},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 25, End: 40}, Table: name("u", "u", 39), Columns: []stmt.Name{name("x", "x", 32)}},
				{Span: stmt.Span{Start: 54, End: 81}, Table: name("u", "u", 68), Where: []stmt.Condition{cond(name("x", "x", 76), stmt.OpLess, param(1, 80))}}}}},
	{name: "EXISTS of a select without FROM", src: "select exists (select 1)", err: "s4ql: not supported: SELECT without FROM (at offset 23)"},
	{name: "NOT EXISTS as a result column", src: "select not exists (select k from u) from t", err: "s4ql: not supported: NOT operator; select EXISTS (...), which is 0 where NOT EXISTS is 1 (at offset 7)"},
	{name: "EXISTS as an operand", src: "select exists (select k from u) + 1 from t", err: "s4ql: not supported: EXISTS as an operand (at offset 7)"},
	{name: "EXISTS compared", src: "select 1 = exists (select k from u) from t", err: "s4ql: not supported: EXISTS as an operand (at offset 11)"},
	{name: "a comparison as the argument of a call", src: "select lower(v = 1) from t", err: "s4ql: not supported: comparison as an operand (at offset 13)"},
	{name: "a comparison compared", src: "select v = 1 = 1 from t", err: "s4ql: not supported: comparison as an operand (at offset 7)"},
	{name: "a comparison tested for NULL", src: "select v = 1 is null from t", err: "s4ql: not supported: comparison as an operand (at offset 7)"},
	{name: "a comparison in parentheses", src: "select (v = 1) from t", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 7)"},
	{name: "a comparison in parentheses in arithmetic", src: "select (v = 1) + 1 from t", err: "s4ql: not supported: value of a condition in parentheses; write CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END in their place (at offset 7)"},
	{name: "EXISTS in parentheses", src: "select (exists (select k from u)) from t", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 7)"},
	{name: "AND of comparisons as a value", src: "select v = 1 and w = 2 from t", err: "s4ql: not supported: AND as a value (at offset 7)"},
	{name: "OR of comparisons as a value", src: "select k, v = 1 or w = 2 from t", err: "s4ql: not supported: OR as a value; select each condition as a result column of its own (at offset 10)"},
	{name: "IS of a value other than NULL as a result column", src: "select v is 1 from t", err: "s4ql: not supported: IS with a value other than NULL (at offset 12)"},
	{name: "IS DISTINCT FROM as a result column", src: "select v is distinct from w from t", err: "s4ql: not supported: IS DISTINCT FROM (at offset 12)"},
	{name: "IN of a subquery as a result column", src: "select v in (select k from u) from t", err: "s4ql: not supported: IN of a subquery as a value; run the subquery as a statement of its own first, and write its values in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments (at offset 7)"},
	{name: "a scalar subquery compared as a result column", src: "select v = (select k from u) from t", err: "s4ql: not supported: subquery in an expression; select it alone, with an alias, in a subquery in FROM, and compute with the alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT v + 1 FROM (SELECT (SELECT ...) AS v FROM ...) AS x (at offset 11)"},
	{name: "an alias in the select list of EXISTS", src: "select exists (select k as n from u) from t", err: "s4ql: not supported: alias in a subquery (at offset 24)"},
	{name: "EXISTS in the subquery of EXISTS", src: "select exists (select k from u where exists (select k from u)) from t", err: "s4ql: not supported: subquery in a subquery, where s4ql runs one level; run the inner SELECT as a statement of its own first, and write what it gives as arguments, or, where it names a column outside it, read the rows of the statement first, without the subquery and any LIMIT, DISTINCT, GROUP BY, or aggregate, and run the SELECT around it for each of them in the same transaction, after any WITH of the statement, and with the columns of the row as arguments (at offset 37)"},
	{name: "a subquery in the subquery of EXISTS", src: "select exists (select k from u where k = (select k from u)) from t", err: "s4ql: not supported: subquery in a subquery, where s4ql runs one level; run the inner SELECT as a statement of its own first, and write what it gives as arguments, or, where it names a column outside it, read the rows of the statement first, without the subquery and any LIMIT, DISTINCT, GROUP BY, or aggregate, and run the SELECT around it for each of them in the same transaction, after any WITH of the statement, and with the columns of the row as arguments (at offset 41)"},
	{name: "EXISTS in a scalar subquery", src: "select * from t where v = (select k from u where exists (select k from u))", err: "s4ql: not supported: subquery in a subquery, where s4ql runs one level; run the inner SELECT as a statement of its own first, and write what it gives as arguments, or, where it names a column outside it, read the rows of the statement first, without the subquery and any LIMIT, DISTINCT, GROUP BY, or aggregate, and run the SELECT around it for each of them in the same transaction, after any WITH of the statement, and with the columns of the row as arguments (at offset 49)"},
	{name: "ORDER BY and LIMIT in EXISTS", src: "select exists (select k from u order by k limit 1) from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 57}, Table: name("t", "t", 56), Results: []stmt.ResultColumn{
			{Value: ex(eexists(1, 7, 50), 7, 50), Text: "exists (select k from u order by k limit 1)"}},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 15, End: 49}, Table: name("u", "u", 29), Columns: []stmt.Name{name("k", "k", 22)},
				OrderBy: []stmt.OrderColumn{{Name: name("k", "k", 40)}}, Limit: lit(stmt.Integer(1), 48, 49)}}}},
	{name: "EXISTS in RETURNING", src: "delete from t returning exists (select k from u)", err: "s4ql: not supported: subquery in RETURNING; return each column of the changed row that it names, and run it as a SELECT of its own after the statement, in the same transaction, with those values as arguments; where it reads the table that the statement changes, change one row with each statement, since SQLite runs it after the change of each row (at offset 24)"},
	{name: "EXISTS in SET", src: "update t set v = exists (select k from u)", err: "s4ql: not supported: EXISTS in SET; select the keys of the rows for each value first, then write one UPDATE for each value, with its keys in WHERE, in one transaction (at offset 17)"},
	{name: "EXISTS in VALUES", src: "insert into t values (exists (select k from u))", err: "s4ql: not supported: EXISTS; run it as the result column of a SELECT of its own, in the same transaction, and pass the value as a ? (at offset 22)"},
	{name: "EXISTS in DO UPDATE", src: "insert into t values (1) on conflict (k) do update set v = 1 where exists (select k from u)", err: "s4ql: not supported: EXISTS in DO UPDATE; write one INSERT for each row, and before each, in the same transaction, run the subquery as a statement of its own, with the values of its row for the columns of excluded and those of the row that it meets, read by its key, for the columns of the table, as arguments, and write ? = 1, with 1 for the parameter if it gives a row, and 0 if not (at offset 67)"},
	{name: "EXISTS in ORDER BY", src: "select k from t order by exists (select k from u)", err: "s4ql: not supported: subquery in ORDER BY; leave out the term, or, if the subquery names a column of the statement, select it with an alias, and order by the alias (at offset 25)"},
	// IN of a list.
	{name: "IN of two parameters, as glue's helpers write it", src: "select name from users where id in (?, ?)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 41}, Table: name("users", "users", 17), Columns: []stmt.Name{name("name", "name", 7)}, Where: []stmt.Condition{condIn(name("id", "id", 29), stmt.OpIn, param(1, 36), param(2, 39))}}},
	{name: "IN in the WHERE of a delete", src: "delete from t where k in (1, 2, 3)",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 34}, Table: name("t", "t", 12), Where: []stmt.Condition{condIn(name("k", "k", 20), stmt.OpIn, lit(stmt.Integer(1), 26, 27), lit(stmt.Integer(2), 29, 30), lit(stmt.Integer(3), 32, 33))}}},
	{name: "IN and a comparison in the WHERE of an update", src: "update t set v = 0 where k in (?, ?) and n > 1",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 46}, Table: name("t", "t", 7), Set: []stmt.Assignment{set(name("v", "v", 13), lit(stmt.Integer(0), 17, 18))}, Where: []stmt.Condition{condIn(name("k", "k", 25), stmt.OpIn, param(1, 31), param(2, 34)), cond(name("n", "n", 41), stmt.OpGreater, lit(stmt.Integer(1), 45, 46))}}},
	{name: "NOT IN of a parameter, NULL, an expression with a column, and text", src: "select k from t where v not in (?, null, w + 1, 'x')",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 52}, Table: name("t", "t", 14), Columns: []stmt.Name{name("k", "k", 7)}, Where: []stmt.Condition{condIn(name("v", "v", 22), stmt.OpNotIn, param(1, 32), lit(stmt.Null{}, 35, 39), ex(eop(stmt.ExprAdd, 41, 46, ec("w", 41), ev(stmt.Integer(1), 45, 46)), 41, 46), lit(stmt.Text("x"), 48, 51))}}},
	{name: "IN of an expression with a column, with a parameter in an element before one after it", src: "select k from t where lower(s) in (lower(?), 'a') and k > ?",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 59}, Table: name("t", "t", 14), Columns: []stmt.Name{name("k", "k", 7)}, Where: []stmt.Condition{condExprIn(ecall(stmt.FuncLower, 22, 30, ec("s", 28)), stmt.OpIn, ex(ecall(stmt.FuncLower, 35, 43, ep(1, 41)), 35, 43), lit(stmt.Text("a"), 45, 48)), cond(name("k", "k", 54), stmt.OpGreater, param(2, 58))}}},
	{name: "IN of a column in parentheses", src: "select k from t where k in (v, (w))", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 31)"},
	{name: "IN of one column", src: "select k from t where k in (v)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 30}, Table: name("t", "t", 14), Columns: []stmt.Name{name("k", "k", 7)}, Where: []stmt.Condition{condIn(name("k", "k", 22), stmt.OpIn, ex(ec("v", 28), 28, 29))}}},
	{name: "IN and NOT IN as result columns", src: "select k, v in (1, ?), v not in (null) from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 45}, Table: name("t", "t", 44), Results: []stmt.ResultColumn{{Column: name("k", "k", 7)}, {Value: ex(ein(stmt.OpIn, 10, 21, ec("v", 10), ev(stmt.Integer(1), 16, 17), ep(1, 19)), 10, 21), Text: "v in (1, ?)"}, {Value: ex(ein(stmt.OpNotIn, 23, 38, ec("v", 23), ev(stmt.Null{}, 33, 37)), 23, 38), Text: "v not in (null)"}}}},
	{name: "IN without FROM, with NULL before IN", src: "select 1 in (1, 2), null in (1)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 31}, Results: []stmt.ResultColumn{{Value: ex(ein(stmt.OpIn, 7, 18, ev(stmt.Integer(1), 7, 8), ev(stmt.Integer(1), 13, 14), ev(stmt.Integer(2), 16, 17)), 7, 18), Text: "1 in (1, 2)"}, {Value: ex(ein(stmt.OpIn, 20, 31, ev(stmt.Null{}, 20, 24), ev(stmt.Integer(1), 29, 30)), 20, 31), Text: "null in (1)"}}}},
	{name: "IN of excluded.c in DO UPDATE", src: "insert into t values (1, 2) on conflict (k) do update set v = 1 where excluded.v in (1, v)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 90}, Table: name("t", "t", 12), Values: []stmt.Term{lit(stmt.Integer(1), 22, 23), lit(stmt.Integer(2), 25, 26)}, Conflict: doUpdate(28, 90, []stmt.Name{name("k", "k", 41)}, []stmt.Assignment{set(name("v", "v", 58), lit(stmt.Integer(1), 62, 63))}, condExprIn(exc(70, "v", 79), stmt.OpIn, lit(stmt.Integer(1), 85, 86), ex(ec("v", 88), 88, 89)))}},
	{name: "IN in the WHERE of EXISTS and of a scalar subquery", src: "select k from t where exists (select * from u where x in (1, ?)) and k = (select x from u where x not in (2))",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 109}, Table: name("t", "t", 14), Columns: []stmt.Name{name("k", "k", 7)}, Where: []stmt.Condition{condExists(1, 22, 64), cond(name("k", "k", 69), stmt.OpEqual, sub(2, 73, 109))}, Subqueries: []stmt.Select{{Span: stmt.Span{Start: 30, End: 63}, Table: name("u", "u", 44), Where: []stmt.Condition{condIn(name("x", "x", 52), stmt.OpIn, lit(stmt.Integer(1), 58, 59), param(1, 61))}}, {Span: stmt.Span{Start: 74, End: 108}, Table: name("u", "u", 88), Columns: []stmt.Name{name("x", "x", 81)}, Where: []stmt.Condition{condIn(name("x", "x", 96), stmt.OpNotIn, lit(stmt.Integer(2), 106, 107))}}}}},
	{name: "an empty IN list", src: "select k from t where k in ()", err: "s4ql: not supported: empty IN list; write 0 for IN and 1 for NOT IN, or as a condition 1 = 0 and 1 = 1 (at offset 28)"},
	{name: "an empty NOT IN list as a result column", src: "select k not in () from t", err: "s4ql: not supported: empty IN list; write 0 for IN and 1 for NOT IN, or as a condition 1 = 0 and 1 = 1 (at offset 17)"},
	{name: "a subquery in an IN list", src: "select k from t where k in ((select x from u), 1)", err: "s4ql: not supported: subquery in an IN list; in a condition, write a = (SELECT ...) OR a IN (...), or, for NOT IN, a <> (SELECT ...) AND a NOT IN (...) (at offset 28)"},
	{name: "a subquery after a sign in an IN list", src: "select k from t where k in (1, -(select x from u))", err: "s4ql: not supported: subquery in an IN list; in a condition, write a = (SELECT ...) OR a IN (...), or, for NOT IN, a <> (SELECT ...) AND a NOT IN (...) (at offset 31)"},
	{name: "a subquery in an IN list of a result column", src: "select k in (1, (select x from u)) from t", err: "s4ql: not supported: subquery in an IN list; in a condition, write a = (SELECT ...) OR a IN (...), or, for NOT IN, a <> (SELECT ...) AND a NOT IN (...) (at offset 16)"},
	{name: "IN of a table", src: "select k from t where k in u", err: "s4ql: not supported: IN of a table; write IN (SELECT ... FROM ...) with the column of the table (at offset 22)"},
	{name: "NOT IN of a table-valued function", src: "select k from t where k not in json_each(1)", err: "s4ql: not supported: IN of a table-valued function; write its values in the list, as in x IN (?, ?) (at offset 22)"},
	{name: "IN of a table as a result column", src: "select k in u from t", err: "s4ql: not supported: IN of a table; run a SELECT of its column as a statement of its own first, and write the values in the list (at offset 7)"},
	{name: "a row value before IN", src: "select k from t where (k, v) in ((1, 2))", err: "s4ql: not supported: row value; compare each column, as in a = 1 AND b = 2, a >= 1 AND (a > 1 OR b > 2) for (a, b) > (1, 2), ((a = 1 AND b = 2) OR (a = 3 AND b = 4)) for IN, or ((a <> 1 OR b <> 2) AND (a <> 3 OR b <> 4)) for NOT IN (at offset 22)"},
	{name: "a row value before IN of VALUES", src: "select k from t where (k, v) in (values (1, 2), (3, 4))", err: "s4ql: not supported: row value; compare each column, as in a = 1 AND b = 2, a >= 1 AND (a > 1 OR b > 2) for (a, b) > (1, 2), ((a = 1 AND b = 2) OR (a = 3 AND b = 4)) for IN, or ((a <> 1 OR b <> 2) AND (a <> 3 OR b <> 4)) for NOT IN (at offset 22)"},
	{name: "a row value before IN of VALUES and a subquery", src: "select k from t where (k, v) in (values (1, 2) except select 1, 2)", err: "s4ql: not supported: row value before IN; run the subquery as a statement of its own first, and compare its columns with those of each row, as in (a = ? AND b = ?) OR (a = ? AND b = ?) (at offset 22)"},
	{name: "a row value before IN of a subquery", src: "select k from t where (k, v) in (select 1, 2)", err: "s4ql: not supported: row value before IN; run the subquery as a statement of its own first, and compare its columns with those of each row, as in (a = ? AND b = ?) OR (a = ? AND b = ?) (at offset 22)"},
	{name: "a row value in an IN list", src: "select k from t where k in ((1, 2))", err: "s4ql: not supported: row value; compare each column, as in a = 1 AND b = 2, a >= 1 AND (a > 1 OR b > 2) for (a, b) > (1, 2), ((a = 1 AND b = 2) OR (a = 3 AND b = 4)) for IN, or ((a <> 1 OR b <> 2) AND (a <> 3 OR b <> 4)) for NOT IN (at offset 28)"},
	{name: "a parameter before IN", src: "select k from t where ? in (k, v)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 33}, Table: name("t", "t", 14), Columns: []stmt.Name{name("k", "k", 7)}, Where: []stmt.Condition{{Tested: param(1, 22), Operator: stmt.OpIn, List: []stmt.Term{ex(ec("k", 28), 28, 29), ex(ec("v", 31), 31, 32)}}}}},
	{name: "an expression without a column before IN", src: "select k from t where 1 + 1 in (k)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 34}, Table: name("t", "t", 14), Columns: []stmt.Name{name("k", "k", 7)}, Where: []stmt.Condition{{Tested: ex(eop(stmt.ExprAdd, 22, 27, ev(stmt.Integer(1), 22, 23), ev(stmt.Integer(1), 26, 27)), 22, 27), Operator: stmt.OpIn, List: []stmt.Term{ex(ec("k", 32), 32, 33)}}}}},
	{name: "a subquery before IN", src: "select k from t where (select x from u) in (k)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 46}, Table: name("t", "t", 14), Columns: []stmt.Name{name("k", "k", 7)}, Where: []stmt.Condition{{Tested: stmt.Term{Subquery: 1, Span: stmt.Span{Start: 22, End: 39}}, Operator: stmt.OpIn, List: []stmt.Term{ex(ec("k", 44), 44, 45)}}}, Subqueries: []stmt.Select{{Span: stmt.Span{Start: 23, End: 38}, Table: name("u", "u", 37), Columns: []stmt.Name{name("x", "x", 30)}}}}},
	{name: "IN as an operand of arithmetic in WHERE", src: "select k from t where (k in (1, 2)) + 1 = 3", err: "s4ql: not supported: IN as an operand (at offset 23)"},
	{name: "IN compared in WHERE", src: "select k from t where k in (1) = 1", err: "s4ql: not supported: IN as an operand (at offset 22)"},
	{name: "IN as an operand of arithmetic in the select list", src: "select k in (1) + 1 from t", err: "s4ql: not supported: IN as an operand (at offset 7)"},
	{name: "IN as the argument of a call", src: "select lower(k in (1)) from t", err: "s4ql: not supported: IN as an operand (at offset 13)"},
	{name: "IN in parentheses in the select list", src: "select (k in (1)) + 1 from t", err: "s4ql: not supported: value of a condition in parentheses; write CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END in their place (at offset 7)"},
	{name: "IN tested for NULL in WHERE", src: "select k from t where k in (1) is null", err: "s4ql: not supported: IN as an operand (at offset 22)"},
	{name: "NOT IN tested for NOT NULL in DO UPDATE", src: "insert into t values (1) on conflict (k) do update set v = 1 where k not in (1) is not null", err: "s4ql: not supported: IN as an operand (at offset 67)"},
	{name: "IN of a subquery tested for NULL in WHERE", src: "select k from t where k in (select x from u) is null", err: "s4ql: not supported: IN as an operand (at offset 22)"},
	{name: "IN in parentheses as an operand in SET", src: "update t set v = (k in (1)) + 1", err: "s4ql: not supported: IN as an operand (at offset 18)"},
	{name: "IN in SET", src: "update t set v = k in (1)", err: "s4ql: not supported: IN (at offset 17)"},
	{name: "IN in parentheses in SET", src: "update t set v = (k in (1))", err: "s4ql: not supported: IN (at offset 18)"},
	{name: "IN of a subquery in parentheses in SET", src: "update t set v = (k in (select x from u))", err: "s4ql: not supported: IN of a subquery in SET; select the keys of the rows for each value first, then write one UPDATE for each value, with its keys in WHERE, in one transaction (at offset 18)"},
	{name: "IN in VALUES", src: "insert into t values (1 in (1))", err: "s4ql: not supported: IN; compute the value in the application and pass it as a ? (at offset 22)"},
	{name: "IN in ORDER BY", src: "select k from t order by k in (1)", err: "s4ql: not supported: expression in ORDER BY; add it to the select list with an alias that is no column, and order by the alias (at offset 25)"},
	{name: "IN in RETURNING", src: "delete from t returning k in (1)",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 32}, Table: name("t", "t", 12), Returning: retOf(14, 32, []stmt.ResultColumn{{Value: ex(ein(stmt.OpIn, 24, 32, ec("k", 24), ev(stmt.Integer(1), 30, 31)), 24, 32), Text: "k in (1)"}})}},

	// Aggregates, step 1: count(*) as a whole result column of a select from one table.
	{name: "count(*) from a table", src: "select count(*) from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 22}, Table: name("t", "t", 21), Results: []stmt.ResultColumn{
			{Value: ex(ecount(name("count", "count", 7), 7, 15), 7, 15), Text: "count(*)"}}}},
	{name: "count(*) with an alias and WHERE with parameters", src: "select count(*) as n from t where a = ? and b >= ?",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 50}, Table: name("t", "t", 26),
			Results: []stmt.ResultColumn{{Value: ex(ecount(name("count", "count", 7), 7, 15), 7, 15), Alias: name("n", "n", 19)}},
			Where:   []stmt.Condition{cond(name("a", "a", 34), stmt.OpEqual, param(1, 38)), cond(name("b", "b", 44), stmt.OpGreaterOrEqual, param(2, 49))}}},
	{name: "count(*) several times, in upper case, in double quotes, with spaces and comments", src: `select COUNT( * ), "count"(*) as c, count( /* c */ * ) /* d */ from t`,
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 69}, Table: name("t", "t", 68), Results: []stmt.ResultColumn{
			{Value: ex(ecount(name("COUNT", "COUNT", 7), 7, 17), 7, 17), Text: "COUNT( * )"},
			{Value: ex(ecount(name(`"count"`, "count", 19), 19, 29), 19, 29), Alias: name("c", "c", 33)},
			{Value: ex(ecount(name("count", "count", 36), 36, 54), 36, 54), Text: "count( /* c */ * ) /* d */"}}}},
	{name: "count(*) with a WHERE using IN, IS NULL, and EXISTS", src: "select count(*) from t where a in (1, ?) and b is null and exists (select k from u)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 83}, Table: name("t", "t", 21),
			Results: []stmt.ResultColumn{{Value: ex(ecount(name("count", "count", 7), 7, 15), 7, 15), Text: "count(*)"}},
			Where: []stmt.Condition{
				condIn(name("a", "a", 29), stmt.OpIn, lit(stmt.Integer(1), 35, 36), param(1, 38)),
				{Column: name("b", "b", 45), Operator: stmt.OpIsNull},
				{Operator: stmt.OpExists, Value: stmt.Term{Subquery: 1, Span: stmt.Span{Start: 59, End: 83}}},
			},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 67, End: 82}, Table: name("u", "u", 81), Columns: []stmt.Name{name("k", "k", 74)}}}}},
	// Refusals: mix in select list (* and bare columns beside an aggregate).
	{name: "column after count(*)", src: "select count(*), a from t", err: "s4ql: not supported: column beside an aggregate (at offset 17)"},
	{name: "column before count(*)", src: "select a, count(*) from t", err: "s4ql: not supported: column beside an aggregate (at offset 10)"},
	{name: "expression with a column after count(*)", src: "select count(*), a + 1 from t", err: "s4ql: not supported: column beside an aggregate (at offset 17)"},
	{name: "expression with a column before count(*)", src: "select a + 1, count(*) from t", err: "s4ql: not supported: column beside an aggregate (at offset 14)"},
	{name: "column inside an aggregate expression after aggregate", src: "select min(a) + b from t", err: "s4ql: not supported: column beside an aggregate (at offset 16)"},
	{name: "column inside an aggregate expression before aggregate", src: "select b + min(a) from t", err: "s4ql: not supported: column beside an aggregate (at offset 11)"},
	{name: "column beside single min", src: "select min(a), b from t", err: "s4ql: not supported: column beside an aggregate (at offset 15)"},
	{name: "star with grouping columns", src: "select *, g from t group by g", err: "s4ql: not supported: * with GROUP BY (at offset 7)"},
	{name: "* after count(*)", src: "select count(*), * from t", err: "s4ql: not supported: * beside an aggregate (at offset 17)"},
	{name: "* before count(*)", src: "select *, count(*) from t", err: "s4ql: not supported: * beside an aggregate (at offset 10)"},
	// Supported: count(x), min(x), max(x), aggregates inside expressions, and values beside aggregates.
	{name: "count with a column", src: "select count(a) from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 22}, Table: name("t", "t", 21), Results: []stmt.ResultColumn{
			{Value: ex(eagg(stmt.AggCount, name("count", "count", 7), 7, 15, ec("a", 13)), 7, 15), Text: "count(a)"}}}},
	{name: "count with a literal, min, and max", src: "select count(1), min(a), max(b) from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 38}, Table: name("t", "t", 37), Results: []stmt.ResultColumn{
			{Value: ex(eagg(stmt.AggCount, name("count", "count", 7), 7, 15, ev(stmt.Integer(1), 13, 14)), 7, 15), Text: "count(1)"},
			{Value: ex(eagg(stmt.AggMin, name("min", "min", 17), 17, 23, ec("a", 21)), 17, 23), Text: "min(a)"},
			{Value: ex(eagg(stmt.AggMax, name("max", "max", 25), 25, 31, ec("b", 29)), 25, 31), Text: "max(b)"}}}},
	{name: "count and min with NULL literal", src: "select count(null), min(null), max(null) from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 47}, Table: name("t", "t", 46), Results: []stmt.ResultColumn{
			{Value: ex(eagg(stmt.AggCount, name("count", "count", 7), 7, 18, ev(stmt.Null{}, 13, 17)), 7, 18), Text: "count(null)"},
			{Value: ex(eagg(stmt.AggMin, name("min", "min", 20), 20, 29, ev(stmt.Null{}, 24, 28)), 20, 29), Text: "min(null)"},
			{Value: ex(eagg(stmt.AggMax, name("max", "max", 31), 31, 40, ev(stmt.Null{}, 35, 39)), 31, 40), Text: "max(null)"}}}},
	{name: "literal, parameter, constant expression, and EXISTS beside count(*)", src: "select 1, count(*), ?, 1 + 2, exists (select k from u) from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 61}, Table: name("t", "t", 60), Results: []stmt.ResultColumn{
			{Value: lit(stmt.Integer(1), 7, 8), Text: "1"},
			{Value: ex(ecount(name("count", "count", 10), 10, 18), 10, 18), Text: "count(*)"},
			{Value: param(1, 20), Text: "?"},
			{Value: ex(eop(stmt.ExprAdd, 23, 28, ev(stmt.Integer(1), 23, 24), ev(stmt.Integer(2), 27, 28)), 23, 28), Text: "1 + 2"},
			{Value: ex(eexists(1, 30, 54), 30, 54), Text: "exists (select k from u)"},
		}, Subqueries: []stmt.Select{{Span: stmt.Span{Start: 38, End: 53}, Table: name("u", "u", 52), Columns: []stmt.Name{name("k", "k", 45)}}}}},
	{name: "aggregates inside arithmetic, negation, text, comparison, IS NULL, and IN", src: "select count(*) + 1, -count(a), lower(min(s)), max(a) = min(a), min(a) is null, count(a) in (0, 1), 1 in (count(*)) from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 122}, Table: name("t", "t", 121), Results: []stmt.ResultColumn{
			{Value: ex(eop(stmt.ExprAdd, 7, 19, ecount(name("count", "count", 7), 7, 15), ev(stmt.Integer(1), 18, 19)), 7, 19), Text: "count(*) + 1"},
			{Value: ex(eneg(21, 30, eagg(stmt.AggCount, name("count", "count", 22), 22, 30, ec("a", 28))), 21, 30), Text: "-count(a)"},
			{Value: ex(ecall(stmt.FuncLower, 32, 45, eagg(stmt.AggMin, name("min", "min", 38), 38, 44, ec("s", 42))), 32, 45), Text: "lower(min(s))"},
			{Value: ex(ecmp(stmt.OpEqual, 47, 62, eagg(stmt.AggMax, name("max", "max", 47), 47, 53, ec("a", 51)), eagg(stmt.AggMin, name("min", "min", 56), 56, 62, ec("a", 60))), 47, 62), Text: "max(a) = min(a)"},
			{Value: ex(eisnull(stmt.OpIsNull, 64, 78, eagg(stmt.AggMin, name("min", "min", 64), 64, 70, ec("a", 68))), 64, 78), Text: "min(a) is null"},
			{Value: ex(ein(stmt.OpIn, 80, 98, eagg(stmt.AggCount, name("count", "count", 80), 80, 88, ec("a", 86)), ev(stmt.Integer(0), 93, 94), ev(stmt.Integer(1), 96, 97)), 80, 98), Text: "count(a) in (0, 1)"},
			{Value: ex(ein(stmt.OpIn, 100, 115, ev(stmt.Integer(1), 100, 101), ecount(name("count", "count", 106), 106, 114)), 100, 115), Text: "1 in (count(*))"}}}},
	{name: "distinct randomblob aggregates are supported", src: "select min(randomblob(4)), max(randomblob(4)) from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 52}, Table: name("t", "t", 51), Results: []stmt.ResultColumn{
			{Value: ex(eagg(stmt.AggMin, name("min", "min", 7), 7, 25, ecall(stmt.FuncRandomblob, 11, 24, ev(stmt.Integer(4), 22, 23))), 7, 25), Text: "min(randomblob(4))"},
			{Value: ex(eagg(stmt.AggMax, name("max", "max", 27), 27, 45, ecall(stmt.FuncRandomblob, 31, 44, ev(stmt.Integer(4), 42, 43))), 27, 45), Text: "max(randomblob(4))"}}}},
	// Refusals: other forms of count, min, max, and other aggregates.
	{name: "count without *", src: "select count() from t", err: "s4ql: not supported: count without * (at offset 13)"},
	{name: "count with two arguments", src: "select count(a, b) from t", err: "s4ql: not supported: wrong number of arguments (at offset 14)"},
	{name: "count with parenthesized argument", src: "select count((a)) from t", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 13)"},
	{name: "min with parenthesized argument", src: "select min((a + 1)) from t", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 11)"},
	{name: "count with DISTINCT", src: "select count(distinct a), COUNT( DISTINCT a+1 ) from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 54}, Table: name("t", "t", 53), Results: []stmt.ResultColumn{
			{Value: ex(eagg(stmt.AggCountDistinct, name("count", "count", 7), 7, 24, ec("a", 22)), 7, 24), Text: "count(distinct a)"},
			{Value: ex(eagg(stmt.AggCountDistinct, name("COUNT", "COUNT", 26), 26, 47, eop(stmt.ExprAdd, 42, 45, ec("a", 42), ev(stmt.Integer(1), 44, 45))), 26, 47), Text: "COUNT( DISTINCT a+1 )"}}}},
	{name: "count with DISTINCT and two arguments", src: "select count(distinct a, 1+b) from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 36}, Table: name("t", "t", 35), Results: []stmt.ResultColumn{
			{Value: ex(func() stmt.Expression {
				e := eagg(stmt.AggCountDistinct, name("count", "count", 7), 7, 29, ec("a", 22))
				e.Operands = append(e.Operands, eop(stmt.ExprAdd, 25, 28, ev(stmt.Integer(1), 25, 26), ec("b", 27)))
				return e
			}(), 7, 29), Text: "count(distinct a, 1+b)"}}}},
	{name: "count with DISTINCT and more arguments than SQLite takes", src: "select count(distinct a" + strings.Repeat(",1", 1000) + ") from t", err: "s4ql: not supported: wrong number of arguments (at offset 2021)"},
	{name: "count with DISTINCT and a parenthesized second argument", src: "select count(distinct a, (b)) from t", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 25)"},
	{name: "count with DISTINCT and none", src: "select count(distinct) from t", err: "s4ql: not supported: count without * (at offset 13)"},
	{name: "count with DISTINCT and *", src: "select count(distinct *) from t", err: `near "*": syntax error`},
	{name: "count with DISTINCT and FILTER", src: "select count(distinct a) filter (where a > 0) from t", err: "s4ql: not supported: FILTER clause (at offset 25)"},
	{name: "count with DISTINCT and OVER", src: "select count(distinct a) over () from t", err: "s4ql: not supported: aggregate over a window; select it in a statement of its own, in the same transaction, with the terms of PARTITION BY in GROUP BY (at offset 7)"},
	{name: "count with DISTINCT and a parenthesized argument", src: "select count(distinct (a)) from t", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 22)"},
	{name: "count with DISTINCT in arithmetic of text", src: "select lower(count(distinct a)) from t", err: "s4ql: not supported: number as an argument (at offset 13)"},
	{name: "count with DISTINCT in EXISTS", src: "select k from t where exists (select count(distinct a) from u)", err: "s4ql: not supported: aggregate in a subquery; write 1 = 1 in place of the EXISTS, since an aggregate without GROUP BY always gives a row, unless the argument of an aggregate has only columns of the statement around the subquery (at offset 37)"},
	{name: "duplicate count with DISTINCT and randomblob", src: "select count(distinct randomblob(4)), count(distinct randomblob(4)) from t", err: "s4ql: not supported: duplicate aggregate with randomblob (at offset 38)"},
	{name: "sum with DISTINCT", src: "select sum(distinct a) from t", err: "s4ql: not supported: DISTINCT in sum or avg; select the values with SELECT DISTINCT, beside any GROUP BY terms, and add or average those that are not NULL in the application (at offset 11)"},
	{name: "total with DISTINCT", src: "select total(distinct a) from t", err: "s4ql: not supported: DISTINCT in total; select the values with SELECT DISTINCT, beside any GROUP BY terms, and add those that are not NULL in the application (at offset 7)"},
	{name: "group_concat with DISTINCT", src: "select group_concat(distinct a) from t", err: "s4ql: not supported: DISTINCT in group_concat or string_agg; select the values with SELECT DISTINCT, beside any GROUP BY terms, and join those that are not NULL in the application (at offset 7)"},
	{name: "string_agg with DISTINCT", src: "select String_Agg(distinct a, ',') from t", err: "s4ql: not supported: DISTINCT in group_concat or string_agg; select the values with SELECT DISTINCT, beside any GROUP BY terms, and join those that are not NULL in the application (at offset 7)"},
	{name: "count with ALL", src: "select count(all a) from t", err: "s4ql: not supported: ALL in a call; leave out ALL (at offset 13)"},
	{name: "min with DISTINCT", src: "select min(distinct a) from t", err: "s4ql: not supported: DISTINCT in a call; leave out DISTINCT (at offset 11)"},
	{name: "max with ALL", src: "select max(all a) from t", err: "s4ql: not supported: ALL in a call; leave out ALL (at offset 11)"},
	{name: "min with ORDER BY inside call", src: "select min(a order by a) from t", err: "s4ql: not supported: ORDER BY clause (at offset 13)"},
	{name: "count(*) with FILTER", src: "select count(*) filter (where a = 1) from t", err: "s4ql: not supported: FILTER clause (at offset 16)"},
	{name: "min of text in arithmetic with FILTER", src: "select 1 + min('a') filter (where a > 0) from t", err: "s4ql: not supported: FILTER clause (at offset 20)"},
	{name: "min with FILTER", src: "select min(a) filter (where a > 0) from t", err: "s4ql: not supported: FILTER clause (at offset 14)"},
	{name: "count(*) with OVER", src: "select count(*) over () from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 30}, Table: name("t", "t", 29), Results: []stmt.ResultColumn{
			{Value: ex(stmt.Expression{Kind: stmt.ExprWindow, Window: stmt.Window{Function: stmt.WindowCount}, Span: stmt.Span{Start: 7, End: 23}}, 7, 23), Text: "count(*) over ()"}}}},
	{name: "row_number with every clause", src: "select k, Row_Number() over (partition by a, b + ? order by c desc, k asc) as n from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 86}, Table: name("t", "t", 85), Results: []stmt.ResultColumn{
			{Column: name("k", "k", 7)},
			{Value: ex(stmt.Expression{Kind: stmt.ExprWindow, Window: stmt.Window{Function: stmt.WindowRowNumber, Partitions: 2, Descending: []bool{true, false}}, Operands: []stmt.Expression{
				ec("a", 42), eop(stmt.ExprAdd, 45, 50, ec("b", 45), ep(1, 49)), ec("c", 60), ec("k", 68),
			}, Span: stmt.Span{Start: 10, End: 74}}, 10, 74), Alias: name("n", "n", 78)}}}},
	{name: "max with OVER", src: "select max(a) over () from t", err: "s4ql: not supported: aggregate over a window; select it in a statement of its own, in the same transaction, with the terms of PARTITION BY in GROUP BY (at offset 7)"},
	{name: "duplicate aggregate with randomblob", src: "select min(randomblob(4)), MIN(randomblob(4)) from t", err: "s4ql: not supported: duplicate aggregate with randomblob (at offset 27)"},
	{name: "duplicate aggregate with randomblob with and without the table", src: "select max(hex(randomblob(4)) || v), max(hex(randomblob(4)) || t.v) from t", err: "s4ql: not supported: duplicate aggregate with randomblob (at offset 37)"},
	{name: "duplicate aggregate with randomblob inside expression", src: "select hex(min(randomblob(4))) || hex(min(randomblob(4))) from t", err: "s4ql: not supported: duplicate aggregate with randomblob (at offset 38)"},
	{name: "second aggregate in WHERE with same name", src: "select min(a) from t where min(a) = 1 and min(a) = 2", err: "s4ql: not supported: second aggregate in WHERE (at offset 42)"},
	{name: "second aggregate in WHERE with different name", src: "select min(a) from t where min(a) = 1 and max(a) = 2", err: "s4ql: not supported: second aggregate in WHERE (at offset 42)"},
	{name: "second aggregate in ON", src: "select count(*) from t join u on min(a) = 1 and max(a) = 2", err: "s4ql: not supported: second aggregate in WHERE and ON (at offset 48)"},
	{name: "second aggregate in WHERE after one in ON", src: "select count(*) from t join u on min(a) = 1 where max(a) = 2", err: "s4ql: not supported: second aggregate in WHERE and ON (at offset 50)"},
	{name: "second aggregate in WHERE in same expression", src: "select count(*) from t where count(*) + count(*) = 2", err: "s4ql: not supported: second aggregate in WHERE (at offset 40)"},
	{name: "second aggregate in WHERE inside IN list", src: "select count(*) from t where k in (count(*), count(*))", err: "s4ql: not supported: second aggregate in WHERE (at offset 45)"},
	{name: "second aggregate in WHERE after IS NULL", src: "select count(*) from t where count(*) is null and count(*) = 1", err: "s4ql: not supported: second aggregate in WHERE (at offset 50)"},
	{name: "second aggregate in WHERE with quoted same name", src: `select count(*) from t where "count"(*) = 1 and count(*) = 2`, err: "s4ql: not supported: second aggregate in WHERE (at offset 48)"},
	{name: "sum and avg", src: "select sum(a), avg(b) from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 28}, Table: name("t", "t", 27), Results: []stmt.ResultColumn{
			{Value: ex(eagg(stmt.AggSum, name("sum", "sum", 7), 7, 13, ec("a", 11)), 7, 13), Text: "sum(a)"},
			{Value: ex(eagg(stmt.AggAvg, name("avg", "avg", 15), 15, 21, ec("b", 19)), 15, 21), Text: "avg(b)"}}}},
	{name: "sum star", src: "select sum(*) from t", err: "s4ql: not supported: wrong number of arguments (at offset 11)"},
	{name: "avg star in a concatenation", src: "select avg(*) || 'a' from t", err: "s4ql: not supported: wrong number of arguments (at offset 11)"},
	{name: "avg empty", src: "select avg() from t", err: "s4ql: not supported: wrong number of arguments (at offset 11)"},
	{name: "ordered sum", src: "select sum(a order by k) from t", err: "s4ql: not supported: ORDER BY clause (at offset 13)"},
	{name: "min of zero arguments is not an aggregate", src: "select min() from t", err: "s4ql: not supported: wrong number of arguments (at offset 11)"},
	{name: "max of zero arguments is not an aggregate", src: "select max() from t", err: "s4ql: not supported: wrong number of arguments (at offset 11)"},
	{name: "min with star is not an aggregate", src: "select min(*) from t", err: "s4ql: not supported: * as an argument (at offset 11)"},
	{name: "total", src: "select total(a) from t", err: "s4ql: not supported: aggregate other than count, min, max, sum, or avg (at offset 7)"},
	{name: "group_concat", src: "select group_concat(a) from t", err: "s4ql: not supported: aggregate other than count, min, max, sum, or avg (at offset 7)"},
	{name: "string_agg", src: "select string_agg(a, ',') from t", err: "s4ql: not supported: aggregate other than count, min, max, sum, or avg (at offset 7)"},
	{name: "count in brackets", src: "select [count](*) from t", err: "s4ql: not supported: name in brackets (at offset 7)"},
	{name: "count in backticks", src: "select `count`(*) from t", err: "s4ql: not supported: name in backticks (at offset 7)"},
	// Refusals: static type mismatches on aggregate results and unsupported positions.
	{name: "min of text in arithmetic", src: "select min('a') + 1 from t", err: "s4ql: not supported: text in arithmetic (at offset 7)"},
	{name: "max of text expression in concatenation", src: "select max(a || a) || 'b' from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 32}, Table: name("t", "t", 31), Results: []stmt.ResultColumn{
			{Value: ex(eop(stmt.ExprConcat, 7, 25, eagg(stmt.AggMax, name("max", "max", 7), 7, 18, eop(stmt.ExprConcat, 11, 17, ec("a", 11), ec("a", 16))), ev(stmt.Text("b"), 22, 25)), 7, 25), Text: "max(a || a) || 'b'"}}}},
	{name: "lower and hex of min of text literal", src: "select lower(min('A')), hex(max('b')), hex(min(x'01')) from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 61}, Table: name("t", "t", 60), Results: []stmt.ResultColumn{
			{Value: ex(ecall(stmt.FuncLower, 7, 22, eagg(stmt.AggMin, name("min", "min", 13), 13, 21, ev(stmt.Text("A"), 17, 20))), 7, 22), Text: "lower(min('A'))"},
			{Value: ex(ecall(stmt.FuncHex, 24, 37, eagg(stmt.AggMax, name("max", "max", 28), 28, 36, ev(stmt.Text("b"), 32, 35))), 24, 37), Text: "hex(max('b'))"},
			{Value: ex(ecall(stmt.FuncHex, 39, 54, eagg(stmt.AggMin, name("min", "min", 43), 43, 53, ev(stmt.Blob{0x01}, 47, 52))), 39, 54), Text: "hex(min(x'01'))"}}}},
	{name: "max of text expression concatenated with number", src: "select max(a || a) || 0 from t", err: "s4ql: not supported: number in a concatenation (at offset 22)"},
	{name: "max of blob in arithmetic", src: "select max(x'01') + 1 from t", err: "s4ql: not supported: blob in arithmetic (at offset 7)"},
	{name: "min of NULL in arithmetic", src: "select min(null) + 1 from t", err: "s4ql: not supported: NULL in arithmetic (at offset 7)"},
	{name: "min of number in concatenation", src: "select min(1) || 'a' from t", err: "s4ql: not supported: number in a concatenation (at offset 7)"},
	{name: "min of real in concatenation", src: "select min(1.5) || 'a' from t", err: "s4ql: not supported: number in a concatenation (at offset 7)"},
	{name: "min of NULL in concatenation", src: "select min(null) || 'a' from t", err: "s4ql: not supported: NULL in a concatenation (at offset 7)"},
	{name: "count(a) in concatenation", src: "select count(a) || 'a' from t", err: "s4ql: not supported: number in a concatenation (at offset 7)"},
	{name: "lower of min of number", src: "select lower(min(1)) from t", err: "s4ql: not supported: number as an argument (at offset 13)"},
	{name: "lower of min of blob", src: "select lower(min(x'01')) from t", err: "s4ql: not supported: blob as an argument (at offset 13)"},
	{name: "hex of min of NULL", src: "select hex(min(null)) from t", err: "s4ql: not supported: NULL as an argument (at offset 11)"},
	{name: "lower of min of randomblob", src: "select lower(min(randomblob(4))) from t", err: "s4ql: not supported: blob as an argument (at offset 13)"},
	{name: "randomblob of min of real", src: "select randomblob(min(1.5)) from t", err: "s4ql: not supported: real as the length of randomblob (at offset 18)"},
	{name: "randomblob of min of text", src: "select randomblob(min('a')) from t", err: "s4ql: not supported: text as the length of randomblob (at offset 18)"},
	{name: "count(*) in parentheses", src: "select (count(*)) from t", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 7)"},
	{name: "min(a) in parentheses", src: "select (min(a)) from t", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 7)"},
	{name: "count(*) in a scalar subquery", src: "select k from t where a = (select count(*) from u)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 50}, Table: name("t", "t", 14), Columns: []stmt.Name{name("k", "k", 7)}, Where: []stmt.Condition{cond(name("a", "a", 22), stmt.OpEqual, sub(1, 26, 50))},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 27, End: 49}, Table: name("u", "u", 48), Results: []stmt.ResultColumn{{Value: ex(ecount(name("count", "count", 34), 34, 42), 34, 42), Text: "count(*)"}}}}}},
	{name: "a comparison between an aggregate subquery and a literal", src: "select * from t where (select count(*) from u) > 0",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 50}, Table: name("t", "t", 14), Where: []stmt.Condition{{Tested: stmt.Term{Subquery: 1, Span: stmt.Span{Start: 22, End: 46}}, Operator: stmt.OpGreater, Value: lit(stmt.Integer(0), 49, 50)}}, Subqueries: []stmt.Select{{Span: stmt.Span{Start: 23, End: 45}, Table: name("u", "u", 44), Results: []stmt.ResultColumn{{Value: ex(ecount(name("count", "count", 30), 30, 38), 30, 38), Text: "count(*)"}}}}}},
	{name: "a limit on an aggregate subquery", src: "select * from t where k = (select max(k) from u limit 1)", err: "s4ql: not supported: LIMIT with an aggregate (at offset 48)"},
	{name: "an order on an aggregate subquery", src: "select * from t where k = (select min(k) from u order by k)", err: "s4ql: not supported: ORDER BY with an aggregate (at offset 48)"},
	{name: "count(*) in EXISTS", src: "select k from t where exists (select count(*) from u)", err: "s4ql: not supported: aggregate in a subquery; write 1 = 1 in place of the EXISTS, since an aggregate without GROUP BY always gives a row, unless the argument of an aggregate has only columns of the statement around the subquery (at offset 37)"},
	{name: "min(a) in EXISTS", src: "select k from t where exists (select min(a) from u)", err: "s4ql: not supported: aggregate in a subquery; write 1 = 1 in place of the EXISTS, since an aggregate without GROUP BY always gives a row, unless the argument of an aggregate has only columns of the statement around the subquery (at offset 37)"},
	{name: "count(*) in EXISTS in select list", src: "select exists (select count(*) from u) from t", err: "s4ql: not supported: aggregate in a subquery; write 1 = 1 in place of the EXISTS, since an aggregate without GROUP BY always gives a row, unless the argument of an aggregate has only columns of the statement around the subquery (at offset 22)"},
	{name: "count(*) in WHERE of a scalar subquery", src: "select k from t where a = (select k from u where count(*) > 1)", err: "s4ql: not supported: aggregate in a subquery (at offset 49)"},
	{name: "min(a) in WHERE of a scalar subquery", src: "select k from t where a = (select k from u where min(a) > 1)", err: "s4ql: not supported: aggregate in a subquery (at offset 49)"},
	{name: "count(*) in WHERE of EXISTS", src: "select k from t where exists (select k from u where count(*) > 1)", err: "s4ql: not supported: aggregate in a subquery (at offset 52)"},
	{name: "count(*) IS NULL in WHERE of EXISTS", src: "select k from t where exists (select k from u where count(*) is null)", err: "s4ql: not supported: aggregate in a subquery (at offset 52)"},
	{name: "count(*) IS NOT NULL in WHERE of scalar subquery", src: "select k from t where a = (select k from u where count(*) is not null)", err: "s4ql: not supported: aggregate in a subquery (at offset 49)"},
	// Refusals: other aggregate forms before IS NULL / IS NOT NULL in WHERE give the same refusal as beside any other operator.
	{name: "count() IS NULL in WHERE", src: "select k from t where count() is null", err: "s4ql: not supported: count without * (at offset 28)"},
	{name: "count(distinct k) IS NULL in WHERE", src: "select k from t where count(distinct k) is null",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 47}, Table: name("t", "t", 14), Columns: []stmt.Name{name("k", "k", 7)},
			Where: []stmt.Condition{{Expression: eagg(stmt.AggCountDistinct, name("count", "count", 22), 22, 39, ec("k", 37)), Operator: stmt.OpIsNull}}}},
	{name: "count(*) FILTER IS NULL in WHERE", src: "select k from t where count(*) filter (where a > 0) is null", err: "s4ql: not supported: FILTER clause (at offset 31)"},
	{name: "count(*) OVER IS NULL in WHERE", src: "select k from t where count(*) over () is null", err: "s4ql: not supported: window function outside the select list; select it, with an alias, beside the primary key and what the rest of the SELECT reads, in a subquery in FROM, and write the SELECT, with the alias in its place, around it (at offset 22)"},
	{name: "quoted sum(k) IS NULL in WHERE", src: `select k from t where "sum"(k) is null`,
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 38}, Table: name("t", "t", 14), Columns: []stmt.Name{name("k", "k", 7)},
			Where: []stmt.Condition{{Expression: eagg(stmt.AggSum, name(`"sum"`, "sum", 22), 22, 30, ec("k", 28)), Operator: stmt.OpIsNull}}}},
	{name: "min() IS NULL in WHERE is not an aggregate", src: "select k from t where min() is null", err: "s4ql: not supported: function call (at offset 22)"},
	{name: "min(a, k) IS NULL in WHERE is not an aggregate", src: "select k from t where min(a, k) is null", err: "s4ql: not supported: function call (at offset 22)"},
	{name: "count(*) without FROM", src: "select count(*)", err: "s4ql: not supported: aggregate without FROM (at offset 15)"},
	{name: "min(1) without FROM", src: "select min(1)", err: "s4ql: not supported: aggregate without FROM (at offset 13)"},
	{name: "count(*) without FROM and with semicolon", src: "select count(*);", err: "s4ql: not supported: aggregate without FROM (at offset 15)"},
	{name: "count(*) with WHERE without FROM", src: "select count(*) where 1", err: "s4ql: not supported: WHERE without FROM (at offset 16)"},
	{name: "count(*) with ORDER BY", src: "select count(*) from t order by k", err: "s4ql: not supported: ORDER BY with an aggregate (at offset 23)"},
	{name: "min(a) with ORDER BY", src: "select min(a) from t order by k", err: "s4ql: not supported: ORDER BY with an aggregate (at offset 21)"},
	{name: "count(*) with LIMIT", src: "select count(*) from t limit 1", err: "s4ql: not supported: LIMIT with an aggregate (at offset 23)"},
	{name: "max(a) with LIMIT", src: "select max(a) from t limit 1", err: "s4ql: not supported: LIMIT with an aggregate (at offset 21)"},
	// Refusals: values, returning, and default keep today's refusals.
	{name: "count(*) in VALUES", src: "insert into t values (count(*))", err: "s4ql: not supported: aggregate in VALUES; select it from its table in a statement of its own, in the same transaction, and pass the value as a ? (at offset 22)"},
	{name: "count(*) in RETURNING", src: "delete from t returning count(*)",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 32}, Table: name("t", "t", 12), Returning: retOf(14, 32, []stmt.ResultColumn{{Value: ex(ecount(name("count", "count", 24), 24, 32), 24, 32), Text: "count(*)"}})}},
	{name: "count(*) in DEFAULT", src: "create table t (k int primary key, v int default (count(*))) strict, without rowid", err: "s4ql: not supported: aggregate in a DEFAULT (at offset 50)"},
	{name: "min(1) in DEFAULT", src: "create table t (k int primary key, v int default (min(1))) strict, without rowid", err: "s4ql: not supported: aggregate in a DEFAULT (at offset 50)"},
	{name: "sum(1) in DEFAULT", src: "create table t (k int primary key, v int default (sum(1))) strict, without rowid", err: "s4ql: not supported: aggregate in a DEFAULT (at offset 50)"},
	// Misuse of aggregate in WHERE, SET, or nested in SELECT: accepted by stmt.Check because SQLite rejects it only after table lookup.
	{name: "nested aggregate in select list", src: "select min(max(a)) from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 25}, Table: name("t", "t", 24), Results: []stmt.ResultColumn{
			{Value: ex(eagg(stmt.AggMin, name("min", "min", 7), 7, 18, eagg(stmt.AggMax, name("max", "max", 11), 11, 17, ec("a", 15))), 7, 18), Text: "min(max(a))"}}}},
	{name: "count(count(*)) in select list", src: "select count(count(*)) from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 29}, Table: name("t", "t", 28), Results: []stmt.ResultColumn{
			{Value: ex(eagg(stmt.AggCount, name("count", "count", 7), 7, 22, ecount(name("count", "count", 13), 13, 21)), 7, 22), Text: "count(count(*))"}}}},
	{name: "count(k) IS NULL in WHERE", src: "select k from t where count(k) is null",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 38}, Table: name("t", "t", 14), Columns: []stmt.Name{name("k", "k", 7)},
			Where: []stmt.Condition{{Expression: eagg(stmt.AggCount, name("count", "count", 22), 22, 30, ec("k", 28)), Operator: stmt.OpIsNull}}}},
	{name: "min(k) IS NOT NULL in WHERE", src: "select k from t where min(k) is not null",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 40}, Table: name("t", "t", 14), Columns: []stmt.Name{name("k", "k", 7)},
			Where: []stmt.Condition{{Expression: eagg(stmt.AggMin, name("min", "min", 22), 22, 28, ec("k", 26)), Operator: stmt.OpIsNotNull}}}},
	{name: "min(a) in WHERE of aggregate select with nested aggregate", src: "select min(a) from t where min(max(a)) > 1",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 42}, Table: name("t", "t", 19),
			Results: []stmt.ResultColumn{{Value: ex(eagg(stmt.AggMin, name("min", "min", 7), 7, 13, ec("a", 11)), 7, 13), Text: "min(a)"}},
			Where:   []stmt.Condition{condExpr(eagg(stmt.AggMin, name("min", "min", 27), 27, 38, eagg(stmt.AggMax, name("max", "max", 31), 31, 37, ec("a", 35))), stmt.OpGreater, lit(stmt.Integer(1), 41, 42), false)}}},
	{name: "max(a) in SET of UPDATE", src: "update t set v = max(a)",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 23}, Table: name("t", "t", 7),
			Set: []stmt.Assignment{set(name("v", "v", 13), ex(eagg(stmt.AggMax, name("max", "max", 17), 17, 23, ec("a", 21)), 17, 23))}}},
	{name: "count(*) in WHERE of non-aggregate select", src: "select k from t where count(*) > 1",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 34}, Table: name("t", "t", 14), Columns: []stmt.Name{name("k", "k", 7)},
			Where: []stmt.Condition{condExpr(ecount(name("count", "count", 22), 22, 30), stmt.OpGreater, lit(stmt.Integer(1), 33, 34), false)}}},
	{name: "count(*) on the right in WHERE", src: "select k from t where 1 < count(*)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 34}, Table: name("t", "t", 14), Columns: []stmt.Name{name("k", "k", 7)},
			Where: []stmt.Condition{condExpr(ecount(name("count", "count", 26), 26, 34), stmt.OpGreater, lit(stmt.Integer(1), 22, 23), true)}}},
	{name: "count(*) in WHERE of aggregate select", src: "select count(*) from t where count(*) > 1",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 41}, Table: name("t", "t", 21),
			Results: []stmt.ResultColumn{{Value: ex(ecount(name("count", "count", 7), 7, 15), 7, 15), Text: "count(*)"}},
			Where:   []stmt.Condition{condExpr(ecount(name("count", "count", 29), 29, 37), stmt.OpGreater, lit(stmt.Integer(1), 40, 41), false)}}},
	{name: "count(*) tested for NULL in WHERE", src: "select k from t where count(*) is null",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 38}, Table: name("t", "t", 14), Columns: []stmt.Name{name("k", "k", 7)},
			Where: []stmt.Condition{{Expression: ecount(name("count", "count", 22), 22, 30), Operator: stmt.OpIsNull}}}},
	{name: "count(*) before IN in WHERE", src: "select k from t where count(*) in (1, 2)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 40}, Table: name("t", "t", 14), Columns: []stmt.Name{name("k", "k", 7)},
			Where: []stmt.Condition{condExprIn(ecount(name("count", "count", 22), 22, 30), stmt.OpIn, lit(stmt.Integer(1), 35, 36), lit(stmt.Integer(2), 38, 39))}}},
	{name: "count(*) in SET of UPDATE", src: "update t set v = count(*)",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 25}, Table: name("t", "t", 7),
			Set: []stmt.Assignment{set(name("v", "v", 13), ex(ecount(name("count", "count", 17), 17, 25), 17, 25))}}},
	{name: "count(*) in WHERE of UPDATE", src: "update t set v = 1 where count(*) > 0",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 37}, Table: name("t", "t", 7),
			Set:   []stmt.Assignment{set(name("v", "v", 13), lit(stmt.Integer(1), 17, 18))},
			Where: []stmt.Condition{condExpr(ecount(name("count", "count", 25), 25, 33), stmt.OpGreater, lit(stmt.Integer(0), 36, 37), false)}}},
	{name: "count(*) in WHERE of DELETE", src: "delete from t where count(*) > 0",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 32}, Table: name("t", "t", 12),
			Where: []stmt.Condition{condExpr(ecount(name("count", "count", 20), 20, 28), stmt.OpGreater, lit(stmt.Integer(0), 31, 32), false)}}},
	{name: "count(*) in DO UPDATE SET", src: "insert into t values (1, 2) on conflict (k) do update set v = count(*)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 70}, Table: name("t", "t", 12),
			Values: []stmt.Term{lit(stmt.Integer(1), 22, 23), lit(stmt.Integer(2), 25, 26)},
			Conflict: doUpdate(28, 70, []stmt.Name{name("k", "k", 41)},
				[]stmt.Assignment{set(name("v", "v", 58), ex(ecount(name("count", "count", 62), 62, 70), 62, 70))})}},
	{name: "count(*) in DO UPDATE WHERE", src: "insert into t values (1, 2) on conflict (k) do update set v = 3 where count(*) > 0",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 82}, Table: name("t", "t", 12),
			Values: []stmt.Term{lit(stmt.Integer(1), 22, 23), lit(stmt.Integer(2), 25, 26)},
			Conflict: doUpdate(28, 82, []stmt.Name{name("k", "k", 41)},
				[]stmt.Assignment{set(name("v", "v", 58), lit(stmt.Integer(3), 62, 63))},
				condExpr(ecount(name("count", "count", 70), 70, 78), stmt.OpGreater, lit(stmt.Integer(0), 81, 82), false))}},
	{name: "count(*) with EXCLUDED column only in DO UPDATE SET", src: "insert into t(k,a) values(1,2) on conflict(k) do update set a=EXCLUDED.b+count(*)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 81}, Table: name("t", "t", 12),
			Columns: []stmt.Name{name("k", "k", 14), name("a", "a", 16)},
			Values:  []stmt.Term{lit(stmt.Integer(1), 26, 27), lit(stmt.Integer(2), 28, 29)},
			Conflict: doUpdate(31, 81, []stmt.Name{name("k", "k", 43)},
				[]stmt.Assignment{set(name("a", "a", 60), ex(eop(stmt.ExprAdd, 62, 81, stmt.Expression{Kind: stmt.ExprExcluded, Table: name("EXCLUDED", "EXCLUDED", 62), Column: name("b", "b", 71), Span: stmt.Span{Start: 62, End: 72}}, ecount(name("count", "count", 73), 73, 81)), 62, 81))})}},
	{name: "count(*) in DO UPDATE SET with implicit columns needing padding", src: "insert into t values(1,2,3) on conflict(k) do update set a=count(*)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 67}, Table: name("t", "t", 12),
			Values: []stmt.Term{lit(stmt.Integer(1), 21, 22), lit(stmt.Integer(2), 23, 24), lit(stmt.Integer(3), 25, 26)},
			Conflict: doUpdate(28, 67, []stmt.Name{name("k", "k", 40)},
				[]stmt.Assignment{set(name("a", "a", 57), ex(ecount(name("count", "count", 59), 59, 67), 59, 67))})}},
	{name: "count(*) before a wide scalar subquery in non-aggregate WHERE", src: "select k from t where count(*) = 1 and a = (select * from u where b = 1 and c = 2)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 82}, Table: name("t", "t", 14), Columns: []stmt.Name{name("k", "k", 7)},
			Where: []stmt.Condition{
				condExpr(ecount(name("count", "count", 22), 22, 30), stmt.OpEqual, lit(stmt.Integer(1), 33, 34), false),
				cond(name("a", "a", 39), stmt.OpEqual, stmt.Term{Subquery: 1, Span: stmt.Span{Start: 43, End: 82}}),
			},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 44, End: 81}, Table: name("u", "u", 58),
				Where: []stmt.Condition{
					cond(name("b", "b", 66), stmt.OpEqual, lit(stmt.Integer(1), 70, 71)),
					cond(name("c", "c", 76), stmt.OpEqual, lit(stmt.Integer(2), 80, 81)),
				}}}}},
	{name: "wide scalar subquery before count(*) in non-aggregate WHERE", src: "select k from t where a = (select * from u where b = 1 and c = 2) and count(*) = 1",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 82}, Table: name("t", "t", 14), Columns: []stmt.Name{name("k", "k", 7)},
			Where: []stmt.Condition{
				cond(name("a", "a", 22), stmt.OpEqual, stmt.Term{Subquery: 1, Span: stmt.Span{Start: 26, End: 65}}),
				condExpr(ecount(name("count", "count", 70), 70, 78), stmt.OpEqual, lit(stmt.Integer(1), 81, 82), false),
			},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 27, End: 64}, Table: name("u", "u", 41),
				Where: []stmt.Condition{
					cond(name("b", "b", 49), stmt.OpEqual, lit(stmt.Integer(1), 53, 54)),
					cond(name("c", "c", 59), stmt.OpEqual, lit(stmt.Integer(2), 63, 64)),
				}}}}},
	{name: "count(*) in a concatenation in WHERE", src: "select k from t where count(*) || 'a' = '1a'", err: "s4ql: not supported: number in a concatenation (at offset 22)"},
	{name: "count(*) as argument of lower in WHERE", src: "select k from t where lower(count(*)) = '1'", err: "s4ql: not supported: number as an argument (at offset 28)"},

	{name: "a column and where", src: "select v from t where v = ?",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 27}, Table: name("t", "t", 14), Columns: []stmt.Name{name("v", "v", 7)}, Where: []stmt.Condition{cond(name("v", "v", 22), stmt.OpEqual, param(1, 26))}}},

	// Slice 6: NULL.
	{name: "a column that takes NULL, as the roadmap writes it", src: "create table t1 (v1 int primary key, v2 text) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 67}, Table: name("t1", "t1", 13), Columns: []stmt.Column{
			column("v1", "v1", 17, stmt.TypeInt, true, false), column("v2", "v2", 37, stmt.TypeText, false, false)}}},
	{name: "columns of every type that take NULL, around the primary key", src: "create table t (a text, b blob, c real, k int primary key, d integer) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 91}, Table: name("t", "t", 13), Columns: []stmt.Column{
			column("a", "a", 16, stmt.TypeText, false, false), column("b", "b", 24, stmt.TypeBlob, false, false), column("c", "c", 32, stmt.TypeReal, false, false),
			column("k", "k", 40, stmt.TypeInt, true, false), column("d", "d", 59, stmt.TypeInteger, false, false)}}},
	{name: "NULL after NOT NULL", src: "create table t (a int primary key, b int not null null) strict, without rowid", err: "s4ql: not supported: NULL constraint (at offset 50)"},
	{name: "NULL before NOT NULL", src: "create table t (a int primary key, b int null not null) strict, without rowid", err: "s4ql: not supported: NULL constraint (at offset 41)"},
	{name: "NULL with ON CONFLICT", src: "create table t (a int primary key, b int null on conflict fail) strict, without rowid", err: "s4ql: not supported: NULL constraint (at offset 41)"},
	{name: "NULL after ASC", src: "create table t (a int primary key asc null) strict, without rowid", err: "s4ql: not supported: ASC or DESC (at offset 34)"},
	{name: "NULL after ON CONFLICT", src: "create table t (a int primary key on conflict abort null) strict, without rowid", err: "s4ql: not supported: ON CONFLICT clause (at offset 34)"},
	{name: "no primary key in columns that take NULL", src: "create table t (a int, b text) strict, without rowid", err: "s4ql: not supported: table without PRIMARY KEY (at offset 29)"},
	{name: "null in upper case", src: "insert into t1 values (1, NULL)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 31}, Table: name("t1", "t1", 12), Values: []stmt.Term{lit(stmt.Integer(1), 23, 24), lit(stmt.Null{}, 26, 30)}}},
	{name: "null in mixed case after a parameter", src: "insert into t (a, b) values (?, nULl)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 37}, Table: name("t", "t", 12), Columns: []stmt.Name{name("a", "a", 15), name("b", "b", 18)},
			Values: []stmt.Term{param(1, 29), lit(stmt.Null{}, 32, 36)}}},
	{name: "null and a comment", src: "insert into t (v) values (/* x */ null -- y\n)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 45}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{lit(stmt.Null{}, 34, 38)}}},
	{name: "null after a plus", src: "insert into t (v) values (+null)", err: "s4ql: not supported: NULL after a sign; compute the value in the application and pass it as a ? (at offset 26)"},
	{name: "null after a minus and a comment", src: "insert into t (v) values (- /* x */ NULL)", err: "s4ql: not supported: NULL after a sign; compute the value in the application and pass it as a ? (at offset 36)"},
	{name: "null after two signs", src: "insert into t (v) values (- -null)", err: "s4ql: not supported: second sign; compute the value in the application and pass it as a ? (at offset 28)"},
	{name: "null after a plus and a minus", src: "insert into t (v) values (+-null)", err: "s4ql: not supported: + sign; leave it out, which gives the same value (at offset 26)"},
	{name: "null after a bitwise not", src: "insert into t (v) values (~null)", err: "s4ql: not supported: ~ operator; compute the value in the application and pass it as a ? (at offset 26)"},
	{name: "not null as a value", src: "insert into t (v) values (not null)", err: "s4ql: not supported: NOT operator; write the value that it gives, 0, 1, or NULL (at offset 26)"},
	{name: "null in double quotes", src: `insert into t (v) values ("null")`,
		want: insertOf(33, []stmt.Name{name("v", "v", 15)}, ex(eq(`"null"`, "null", "", 26, 32), 26, 32))},
	{name: "null in parentheses", src: "insert into t (v) values ((null))", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 26)"},
	{name: "null with a collation", src: "insert into t (v) values (null collate binary)", err: "s4ql: not supported: COLLATE; compute the value in the application and pass it as a ? (at offset 26)"},
	{name: "is null", src: "insert into t (v) values (null is null)", err: "s4ql: not supported: IS; compute the value in the application and pass it as a ? (at offset 26)"},
	{name: "is not null", src: "insert into t (v) values (1 is not null)", err: "s4ql: not supported: IS; compute the value in the application and pass it as a ? (at offset 26)"},
	{name: "isnull", src: "insert into t (v) values (null isnull)", err: "s4ql: not supported: NULL test; compute the value in the application and pass it as a ? (at offset 26)"},
	{name: "notnull", src: "insert into t (v) values (1 notnull)", err: "s4ql: not supported: NULL test; compute the value in the application and pass it as a ? (at offset 26)"},
	{name: "not null after a value", src: "insert into t (v) values (1 not null)", err: "s4ql: not supported: NULL test; compute the value in the application and pass it as a ? (at offset 26)"},
	{name: "a cast of null", src: "insert into t (v) values (cast(null as text))",
		want: insertOf(45, []stmt.Name{name("v", "v", 15)}, ex(ecall(stmt.FuncCastText, 26, 44, ev(stmt.Null{}, 31, 35)), 26, 44))},
	{name: "nullif", src: "insert into t (v) values (nullif(1, 1))",
		want: insertOf(39, []stmt.Name{name("v", "v", 15)}, ex(echoose(stmt.FuncNullif, 26, 38, ev(stmt.Integer(1), 33, 34), ev(stmt.Integer(1), 36, 37)), 26, 38))},
	{name: "null in two rows", src: "insert into t (v) values (null), (null)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 39}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Null{}, Span: stmt.Span{Start: 26, End: 30}}}, More: [][]stmt.Term{{{Value: stmt.Null{}, Span: stmt.Span{Start: 34, End: 38}}}}}},
	{name: "null as a result column", src: "select null from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 18}, Table: name("t", "t", 17), Results: []stmt.ResultColumn{{Value: lit(stmt.Null{}, 7, 11), Text: "null"}}}},
	{name: "null after a column in the select list", src: "select v, NULL from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 21}, Table: name("t", "t", 20), Results: []stmt.ResultColumn{{Column: name("v", "v", 7)}, {Value: lit(stmt.Null{}, 10, 14), Text: "NULL"}}}},
	{name: "is null in where", src: "select * from t where v is null",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 31}, Table: name("t", "t", 14), Where: []stmt.Condition{cond(name("v", "v", 22), stmt.OpIsNull, stmt.Term{})}}},
	{name: "is not null in where", src: "select v from t where v is not null",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 35}, Table: name("t", "t", 14), Columns: []stmt.Name{name("v", "v", 7)}, Where: []stmt.Condition{cond(name("v", "v", 22), stmt.OpIsNotNull, stmt.Term{})}}},
	{name: "null in limit", src: "select * from t limit null", err: "s4ql: not supported: LIMIT other than an integer (at offset 22)"},
	{name: "null in an upsert", src: "insert into t (v) values (1) on conflict (v) do update set w = null", want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 67}, Table: name("t", "t", 12),
		Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{lit(stmt.Integer(1), 26, 27)},
		Conflict: doUpdate(29, 67, []stmt.Name{name("v", "v", 42)}, []stmt.Assignment{set(name("w", "w", 59), lit(stmt.Null{}, 63, 67))})}},

	// Slice 7: WHERE on SELECT.
	{name: "where, as the roadmap writes it", src: "select * from t1 where v1 = 1",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 29}, Table: name("t1", "t1", 14), Where: []stmt.Condition{cond(name("v1", "v1", 23), stmt.OpEqual, lit(stmt.Integer(1), 28, 29))}}},
	{name: "three conditions, as the roadmap writes them", src: "select v2 from t1 where v1 >= 2 and v1 < 10 and v2 is not null",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 62}, Table: name("t1", "t1", 15), Columns: []stmt.Name{name("v2", "v2", 7)}, Where: []stmt.Condition{
			cond(name("v1", "v1", 24), stmt.OpGreaterOrEqual, lit(stmt.Integer(2), 30, 31)), cond(name("v1", "v1", 36), stmt.OpLess, lit(stmt.Integer(10), 41, 43)),
			cond(name("v2", "v2", 48), stmt.OpIsNotNull, stmt.Term{})}}},
	{name: "a parameter, as the roadmap writes it", src: "select * from t1 where v2 = ?",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 29}, Table: name("t1", "t1", 14), Where: []stmt.Condition{cond(name("v2", "v2", 23), stmt.OpEqual, param(1, 28))}}},
	{name: "the other operators, and values of every type", src: "select * from t where a == 'x' and b <> x'00' and c != -1.5 and d <= - 7 and e > .5",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 83}, Table: name("t", "t", 14), Where: []stmt.Condition{
			cond(name("a", "a", 22), stmt.OpEqual, lit(stmt.Text("x"), 27, 30)), cond(name("b", "b", 35), stmt.OpNotEqual, lit(stmt.Blob{0}, 40, 45)),
			cond(name("c", "c", 50), stmt.OpNotEqual, lit(stmt.Real(-1.5), 55, 59)), cond(name("d", "d", 64), stmt.OpLessOrEqual, lit(stmt.Integer(-7), 69, 72)),
			cond(name("e", "e", 77), stmt.OpGreater, lit(stmt.Real(0.5), 81, 83))}}},
	{name: "parameters around a test for NULL, numbered in the order of the text", src: "select * from t where a = ? and b < ? and c is null and d = ?",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 61}, Table: name("t", "t", 14), Where: []stmt.Condition{
			cond(name("a", "a", 22), stmt.OpEqual, param(1, 26)), cond(name("b", "b", 32), stmt.OpLess, param(2, 36)),
			cond(name("c", "c", 42), stmt.OpIsNull, stmt.Term{}), cond(name("d", "d", 56), stmt.OpEqual, param(3, 60))}}},
	{name: "keywords in upper case and a semicolon", src: "SELECT * FROM t WHERE v IS NOT NULL AND w == X'01';",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 51}, Table: name("t", "t", 14), Where: []stmt.Condition{
			cond(name("v", "v", 22), stmt.OpIsNotNull, stmt.Term{}), cond(name("w", "w", 40), stmt.OpEqual, lit(stmt.Blob{1}, 45, 50))}}},
	{name: "a comparison with null, and is null", src: "select * from t where v = null and w is null",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 44}, Table: name("t", "t", 14), Where: []stmt.Condition{
			cond(name("v", "v", 22), stmt.OpEqual, lit(stmt.Null{}, 26, 30)), cond(name("w", "w", 35), stmt.OpIsNull, stmt.Term{})}}},
	{name: "a column named by a keyword", src: "select * from t where abort = 1",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 31}, Table: name("t", "t", 14), Where: []stmt.Condition{cond(name("abort", "abort", 22), stmt.OpEqual, lit(stmt.Integer(1), 30, 31))}}},
	{name: "a column in double quotes twice", src: `select * from t where "a b" = 'x' and "a b" > 'a'`,
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 49}, Table: name("t", "t", 14), Where: []stmt.Condition{
			cond(name(`"a b"`, "a b", 22), stmt.OpEqual, lit(stmt.Text("x"), 30, 33)), cond(name(`"a b"`, "a b", 38), stmt.OpGreater, lit(stmt.Text("a"), 46, 49))}}},
	{name: "a column three times, once in another case", src: "select * from t where v > 1 and v < 5 and V <> 3",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 48}, Table: name("t", "t", 14), Where: []stmt.Condition{
			cond(name("v", "v", 22), stmt.OpGreater, lit(stmt.Integer(1), 26, 27)), cond(name("v", "v", 32), stmt.OpLess, lit(stmt.Integer(5), 36, 37)),
			cond(name("V", "V", 42), stmt.OpNotEqual, lit(stmt.Integer(3), 47, 48))}}},
	{name: "comments in every gap of a where", src: "select/*a*/*/*b*/from/*c*/t/*d*/where/*e*/v/*f*/=/*g*/1/*h*/and--i\nw/*j*/is/*k*/not/*l*/null/*m*/;",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 98}, Table: name("t", "t", 26), Where: []stmt.Condition{
			cond(name("v", "v", 42), stmt.OpEqual, lit(stmt.Integer(1), 54, 55)), cond(name("w", "w", 67), stmt.OpIsNotNull, stmt.Term{})}}},
	{name: "the limits of 64 bits", src: "select * from t where v = 9223372036854775807 and v = -9223372036854775808",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 74}, Table: name("t", "t", 14), Where: []stmt.Condition{
			cond(name("v", "v", 22), stmt.OpEqual, lit(stmt.Integer(9223372036854775807), 26, 45)), cond(name("v", "v", 50), stmt.OpEqual, lit(stmt.Integer(-9223372036854775808), 54, 74))}}},
	{name: "a real below the smallest", src: "select * from t where v = 1e-400",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 32}, Table: name("t", "t", 14), Where: []stmt.Condition{cond(name("v", "v", 22), stmt.OpEqual, lit(stmt.Real(0), 26, 32))}}},
	{name: "a column named true in quotes", src: `select * from t where "true" = 1`,
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 32}, Table: name("t", "t", 14), Where: []stmt.Condition{cond(name(`"true"`, "true", 22), stmt.OpEqual, lit(stmt.Integer(1), 31, 32))}}},
	// SQLite goes on after a test for NULL of a column that the table does not have, and checkWhere
	// checks which name its error gives.
	{name: "tests for NULL of one column before a comparison", src: "select * from t where v is null and V is not null and v = 1",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 59}, Table: name("t", "t", 14), Where: []stmt.Condition{
			cond(name("v", "v", 22), stmt.OpIsNull, stmt.Term{}), cond(name("V", "V", 36), stmt.OpIsNotNull, stmt.Term{}),
			cond(name("v", "v", 54), stmt.OpEqual, lit(stmt.Integer(1), 58, 59))}}},
	{name: "tests for NULL of four columns around a comparison", src: "select a from t where b is null and c is null and d = 1 and e is null",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 69}, Table: name("t", "t", 14), Columns: []stmt.Name{name("a", "a", 7)}, Where: []stmt.Condition{
			cond(name("b", "b", 22), stmt.OpIsNull, stmt.Term{}), cond(name("c", "c", 36), stmt.OpIsNull, stmt.Term{}),
			cond(name("d", "d", 50), stmt.OpEqual, lit(stmt.Integer(1), 54, 55)), cond(name("e", "e", 60), stmt.OpIsNull, stmt.Term{})}}},
	{name: "a value and AND without a gap", src: "select * from t where v=1and w<-1", err: `unrecognized token: "1and"`},
	// Only a sign makes a value of a literal: ~ is an operator of its own.
	{name: "a bitwise not of a number on the left", src: "select * from t where ~1 < v", err: "s4ql: not supported: ~ operator (at offset 22)"},
	{name: "a column on the right", src: "select * from t where v = w", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 27}, Table: name("t", "t", 14),
		Where: []stmt.Condition{cond(name("v", "v", 22), stmt.OpEqual, ex(ec("w", 26), 26, 27))}}},
	{name: "a column in double quotes on the right", src: `select * from t where v = "a"`, want: &stmt.Select{Span: stmt.Span{Start: 0, End: 29}, Table: name("t", "t", 14),
		Where: []stmt.Condition{cond(name("v", "v", 22), stmt.OpEqual, ex(stmt.Expression{Kind: stmt.ExprColumn, Column: name(`"a"`, "a", 26), Span: stmt.Span{Start: 26, End: 29}}, 26, 29))}}},
	{name: "a column with its schema and table in where", src: "select * from t where main.t.v = 1", err: "s4ql: not supported: column with the name of a table (at offset 22)"},
	// OR and parentheses, in every place that takes conditions.
	{name: "or", src: "select * from t where v = 1 or w = 2", conditions: `["v" = 1 | "w" = 2]`},
	{name: "or after and", src: "select * from t where v = 1 and w = 2 or x = 3", conditions: `["v" = 1 & "w" = 2 | "x" = 3]`},
	{name: "or before and", src: "select * from t where v = 1 or w = 2 and x = 3", conditions: `["v" = 1 | "w" = 2 & "x" = 3]`},
	{name: "or twice", src: "select * from t where v = 1 or w = 2 or x = 3", conditions: `["v" = 1 | "w" = 2 | "x" = 3]`},
	{name: "a condition in parentheses", src: "select * from t where (v = 1)", conditions: `"v" = 1`},
	{name: "a condition in three parentheses", src: "select * from t where (( ( v = 1) ))", conditions: `"v" = 1`},
	{name: "a second condition in parentheses", src: "select * from t where v = 1 and (w = 2)", conditions: `"v" = 1 & "w" = 2`},
	{name: "and in parentheses after and", src: "select * from t where v = 1 and (w = 2 and x = 3) and (y is null)", conditions: `"v" = 1 & "w" = 2 & "x" = 3 & "y" IS NULL`},
	{name: "or in parentheses before and", src: "select * from t where (v = 1 or w = 2) and x = 3", conditions: `["v" = 1 | "w" = 2] & "x" = 3`},
	{name: "or in parentheses in or", src: "select * from t where (v = 1 or w = 2) or (x = 3 or y = 4)", conditions: `["v" = 1 | "w" = 2 | "x" = 3 | "y" = 4]`},
	{name: "or in and in or in and", src: "select * from t where v = 1 and (w = 2 or x = 3 and (y = 4 or z = 5))", conditions: `"v" = 1 & ["w" = 2 | "x" = 3 & ["y" = 4 | "z" = 5]]`},
	{name: "or of every condition", src: "select * from t where v in (1, w) or w is null or x + 1 < ? or ? is null or 1 = ? or (v not in (3))",
		conditions: `["v" IN (1, "w") | "w" IS NULL | ("x" + 1) < ? | ? IS NULL | 1 = ? | "v" NOT IN (3)]`},
	{name: "or with values on the left", src: "select * from t where 5 < v or 1 = w", conditions: `[5 < "v" | 1 = "w"]`},
	{name: "or with exists and a scalar subquery", src: "select * from t where exists (select k from u where k = 1 or k = 2) or v = (select k from u where (k = 3))",
		conditions: `[exists (select "k" from "u" where "k" = 1 or "k" = 2) | "v" = (select "k" from "u" where "k" = 3)]`},
	{name: "or before order by and limit", src: "select * from t where v = 1 or v = ? order by v limit ?", conditions: `["v" = 1 | "v" = ?]`},
	{name: "or in the where of an update", src: "update t set v = 1 where v = 1 or w = 2", conditions: `["v" = 1 | "w" = 2]`},
	{name: "or in the where of a delete", src: "delete from t where (v = 1 or w = 2) and v > ? returning v", conditions: `["v" = 1 | "w" = 2] & "v" > ?`},
	{name: "parentheses in the where of DO UPDATE", src: "insert into t values (1) on conflict (k) do update set v = 1 where ((v = 1) and excluded.v = 2)", conditions: `"v" = 1 & excluded."v" = 2`},
	{name: "or in having", src: "select v, count(*) from t group by v having (count(*) > 1 or v = 2 and v > 1) and (max(w) is null)",
		conditions: `; (("count"(*) > 1) OR (("v" = 2) AND ("v" > 1))) & ("max"("w") IS NULL)`},
	{name: "or twice and in parentheses in having", src: "select v from t group by v having (v = 1 or v = 2) or (v = 3 or v = 4)",
		conditions: `; (("v" = 1) OR ("v" = 2) OR ("v" = 3) OR ("v" = 4))`},
	{name: "an operator in parentheses after or", src: "select * from t where v = 1 or (v + 1) = 2", conditions: `["v" = 1 | ("v" + 1) = 2]`},
	{name: "a value in parentheses in or", src: "select * from t where v = 1 or (w)", err: "s4ql: not supported: parentheses (at offset 31)"},
	{name: "a value in or", src: "select * from t where v = 1 or w", err: "s4ql: not supported: column reference (at offset 31)"},
	{name: "or as an operand in where", src: "select * from t where (v = 1 or w = 2) = 1", err: "s4ql: not supported: OR as an operand; write it as a condition of its own, or its opposite where the comparison needs it false (at offset 23)"},
	{name: "or in the arithmetic of set", src: "update t set v = (v = 1 or w = 2) + 1", err: "s4ql: not supported: OR in SET; select the keys of the rows for each value first, then write one UPDATE for each value, with its keys in WHERE, in one transaction (at offset 18)"},
	{name: "or in set", src: "update t set v = w = 1 or x = 2", err: "s4ql: not supported: OR in SET; select the keys of the rows for each value first, then write one UPDATE for each value, with its keys in WHERE, in one transaction (at offset 17)"},
	{name: "or in parentheses in set", src: "update t set v = (w = 1 or x = 2)", err: "s4ql: not supported: OR in SET; select the keys of the rows for each value first, then write one UPDATE for each value, with its keys in WHERE, in one transaction (at offset 17)"},
	{name: "or in parentheses in the select list", src: "select (v = 1 or w = 2) from t", err: "s4ql: not supported: value of a condition in parentheses; write CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END in their place (at offset 7)"},
	{name: "exists in or in having", src: "select v from t group by v having v = 1 or exists (select k from u)", err: "s4ql: not supported: EXISTS in HAVING; write the SELECT with its GROUP BY, without this condition, any window function, DISTINCT, ORDER BY, and LIMIT, as a subquery in FROM, with those in the SELECT around it, as in SELECT * FROM (SELECT ... GROUP BY ...) AS x WHERE EXISTS (...) (at offset 43)"},
	{name: "an aggregate with a group by in exists", src: "select k from t where exists (select max(a) from u group by b)", err: "s4ql: not supported: aggregate in a subquery; write SELECT 1 with the same FROM and WHERE and no other clause, since EXISTS does not compute its list, unless the argument of an aggregate has only columns of the statement around the subquery (at offset 37)"},
	{name: "an aggregate with a group by and a having in exists", src: "select k from t where exists (select max(a) from u group by b having max(a) > 1)", err: "s4ql: not supported: aggregate in a subquery; write (SELECT count(*) FROM ... GROUP BY g HAVING ... ORDER BY g LIMIT 1) IS NOT NULL in place of the EXISTS, or, in the select list, select that subquery alone, with an alias, in a subquery in FROM, and write x.v IS NOT NULL in the SELECT around it, unless the argument of an aggregate has only columns of the statement around the subquery (at offset 37)"},
	{name: "an aggregate with a having in exists", src: "select k from t where exists (select max(a) from u having max(a) > 1)", err: "s4ql: not supported: aggregate in a subquery; read the rows of the subquery in a statement of its own first, in the same transaction, and decide in the application whether it gives one; write ? = 1, with 1 for the parameter if it does, and 0 if not, or, where the subquery has a column of the statement around it, decide it for each row of that, and write the primary keys of the rows that meet the condition in the list of an IN, unless the argument of an aggregate has only columns of the statement around the subquery (at offset 37)"},
	{name: "an aggregate with a limit of zero in exists", src: "select k from t where exists (select max(a) from u limit 0)", err: "s4ql: not supported: aggregate in a subquery; read the rows of the subquery in a statement of its own first, in the same transaction, and decide in the application whether it gives one; write ? = 1, with 1 for the parameter if it does, and 0 if not, or, where the subquery has a column of the statement around it, decide it for each row of that, and write the primary keys of the rows that meet the condition in the list of an IN, unless the argument of an aggregate has only columns of the statement around the subquery (at offset 37)"},
	{name: "an aggregate with an offset in exists", src: "select k from t where exists (select max(a) from u limit 1 offset 1)", err: "s4ql: not supported: aggregate in a subquery; read the rows of the subquery in a statement of its own first, in the same transaction, and decide in the application whether it gives one; write ? = 1, with 1 for the parameter if it does, and 0 if not, or, where the subquery has a column of the statement around it, decide it for each row of that, and write the primary keys of the rows that meet the condition in the list of an IN, unless the argument of an aggregate has only columns of the statement around the subquery (at offset 37)"},
	{name: "an aggregate with a limit above zero in exists", src: "select k from t where exists (select max(a) from u limit 1)", err: "s4ql: not supported: aggregate in a subquery; write 1 = 1 in place of the EXISTS, since an aggregate without GROUP BY always gives a row, unless the argument of an aggregate has only columns of the statement around the subquery (at offset 37)"},
	{name: "an aggregate in a compound in exists", src: "select k from t where exists (select max(a) from u union select 1)", err: "s4ql: not supported: aggregate in a subquery; read the rows of the subquery in a statement of its own first, in the same transaction, and decide in the application whether it gives one; write ? = 1, with 1 for the parameter if it does, and 0 if not, or, where the subquery has a column of the statement around it, decide it for each row of that, and write the primary keys of the rows that meet the condition in the list of an IN, unless the argument of an aggregate has only columns of the statement around the subquery (at offset 37)"},
	{name: "an aggregate of columns outside alone in exists", src: "select k from t where exists (select max(t.k) from u)", err: "s4ql: not supported: aggregate in a subquery (at offset 37)"},
	{name: "an aggregate of columns outside alone with a group by in exists", src: "select k from t where exists (select max(t.k) from u group by u.a)", err: "s4ql: not supported: aggregate in a subquery (at offset 37)"},
	{name: "an aggregate of columns outside alone beside the columns of a table in exists", src: "select k from t where exists (select u.*, max(t.k) from u group by u.a)", err: "s4ql: not supported: * of a table (at offset 37)"},
	{name: "an aggregate of columns outside alone in not exists", src: "select k from t where not exists (select max(t.k) from u)", err: "s4ql: not supported: aggregate in a subquery (at offset 41)"},
	{name: "the columns of a table that the subquery does not read in exists", src: "select k from t where exists (select t.* from u)", err: "s4ql: not supported: * of a table (at offset 37)"},
	{name: "the columns of a table with a having alone in exists", src: "select k from t where exists (select u.* from u having count(*) > 1)", err: "s4ql: not supported: * of a table (at offset 37)"},
	{name: "the columns of a table in exists", src: "select k from t where exists (select u.* from u)", err: "s4ql: not supported: * of a table; write SELECT 1 with the same FROM and WHERE and no other clause, since EXISTS does not compute its list (at offset 37)"},
	{name: "the columns of a table in not exists", src: "select k from t where not exists (select u.* from u)", err: "s4ql: not supported: * of a table; write SELECT 1 with the same FROM and WHERE and no other clause, since EXISTS does not compute its list (at offset 41)"},
	{name: "the columns of a table beside an aggregate in exists", src: "select k from t where exists (select u.*, count(*) from u)", err: "s4ql: not supported: * of a table; write 1 = 1 in place of the EXISTS, since an aggregate without GROUP BY always gives a row, unless the argument of an aggregate has only columns of the statement around the subquery (at offset 37)"},
	{name: "the columns of a table with a limit that is a parameter in exists", src: "select k from t where exists (select u.* from u limit ?)", err: "s4ql: not supported: * of a table; read the rows of the subquery in a statement of its own first, in the same transaction, and decide in the application whether it gives one; write ? = 1, with 1 for the parameter if it does, and 0 if not, or, where the subquery has a column of the statement around it, decide it for each row of that, and write the primary keys of the rows that meet the condition in the list of an IN (at offset 37)"},
	{name: "the columns of a table with a group by and a having in exists", src: "select k from t where exists (select u.* from u group by u.a having count(*) > 1)", err: "s4ql: not supported: * of a table; write (SELECT count(*) FROM ... GROUP BY g HAVING ... ORDER BY g LIMIT 1) IS NOT NULL in place of the EXISTS, or, in the select list, select that subquery alone, with an alias, in a subquery in FROM, and write x.v IS NOT NULL in the SELECT around it, unless the argument of an aggregate has only columns of the statement around the subquery (at offset 37)"},
	{name: "an aggregate as having", src: "select v, count(*) as c from t group by v having count(*)", err: "s4ql: not supported: HAVING other than a condition; write <> 0 after an integer, or <> 0.0 after a real (at offset 49)"},
	{name: "a column as having", src: "select v, count(*) as c from t group by v having v", err: "s4ql: not supported: HAVING other than a condition; write <> 0 after an integer, or <> 0.0 after a real (at offset 49)"},
	{name: "arithmetic as having", src: "select v, count(*) as c from t group by v having count(*) - 1", err: "s4ql: not supported: HAVING other than a condition; write <> 0 after an integer, or <> 0.0 after a real (at offset 49)"},
	{name: "a number as having", src: "select v, count(*) as c from t group by v having 1", err: "s4ql: not supported: HAVING other than a condition; write <> 0 after an integer, or <> 0.0 after a real (at offset 49)"},
	{name: "a signed aggregate as having", src: "select v, count(*) as c from t group by v having -count(*)", err: "s4ql: not supported: HAVING other than a condition; write <> 0 after an integer, or <> 0.0 after a real (at offset 49)"},
	{name: "a case as having", src: "select v, count(*) as c from t group by v having case when v > 1 then 1 end", err: "s4ql: not supported: HAVING other than a condition; write <> 0 after an integer, or <> 0.0 after a real (at offset 49)"},
	{name: "a cast as having", src: "select v, count(*) as c from t group by v having cast(v as int)", err: "s4ql: not supported: HAVING other than a condition; write <> 0 after an integer, or <> 0.0 after a real (at offset 49)"},
	{name: "a name that is an alias as having", src: "select v, count(*) as c from t group by v having c", err: "s4ql: not supported: HAVING other than a condition; write a column of that name with its table before it, which GROUP BY has to have, or, where there is none, the expression that the alias names, and <> 0 after an integer, or <> 0.0 after a real, but nothing after a condition (at offset 49)"},
	{name: "true as having", src: "select v, count(*) as c from t group by v having true", err: "s4ql: not supported: HAVING other than a condition; write 1 = 1 for TRUE and 1 = 0 for FALSE, or \"true\" <> 0 for a column of that name (at offset 49)"},
	{name: "a text as having", src: "select v, count(*) as c from t group by v having 'a'", err: "s4ql: not supported: HAVING other than a condition (at offset 49)"},
	{name: "a parameter as having", src: "select v, count(*) as c from t group by v having ?", err: "s4ql: not supported: HAVING other than a condition (at offset 49)"},
	{name: "a concatenation as having", src: "select v, count(*) as c from t group by v having v || 'a'", err: "s4ql: not supported: HAVING other than a condition (at offset 49)"},
	{name: "an expression of a grouping column in order by", src: "select v, count(*) as c, v + 1 as w from t group by v order by v is null, v", err: "s4ql: not supported: ORDER BY other than a GROUP BY column; add the expression to the end of GROUP BY too, which leaves the groups as they are (at offset 63)"},
	{name: "an alias of an expression of a grouping column in order by", src: "select v, count(*) as c, v + 1 as w from t group by v order by w", err: "s4ql: not supported: ORDER BY other than a GROUP BY column; add the expression to the end of GROUP BY too, which leaves the groups as they are (at offset 63)"},
	{name: "an expression of an alias of an aggregate in order by", src: "select v, count(*) as c, v + 1 as w from t group by v order by c + 1", err: "s4ql: not supported: ORDER BY other than a GROUP BY column (at offset 63)"},
	{name: "an expression of a column outside group by in order by", src: "select v, count(*) as c, v + 1 as w from t group by v order by k + 1", err: "s4ql: not supported: ORDER BY other than a GROUP BY column (at offset 63)"},
	{name: "an expression of a grouping column in the order by of a distinct", src: "select distinct v from t group by v order by v + 1", err: "s4ql: not supported: ORDER BY other than a GROUP BY column (at offset 45)"},
	{name: "a value in parentheses in having", src: "select v from t group by v having (count(*))", err: "s4ql: not supported: HAVING other than a condition; leave out the parentheses, and write <> 0 after an integer, or <> 0.0 after a real (at offset 34)"},
	{name: "not of and", src: "select * from t where v = 1 or not (v = 1 and w = 2)", err: "s4ql: not supported: NOT operator; write the opposite of each condition, with OR for AND and AND for OR (at offset 31)"},
	{name: "not of not of a value", src: "select * from t where not not v", err: "s4ql: not supported: NOT operator; compare the value with 0, as in v <> 0 (at offset 22)"},
	{name: "not of not of a value as a result column", src: "select not not v from t", err: "s4ql: not supported: NOT operator; compare the value with 0, as in v <> 0 (at offset 7)"},
	{name: "or in an aggregate", src: "select sum(v = 1 or w = 2) from t", err: "s4ql: not supported: OR as a value; in a statement of its own, count the rows with the condition in WHERE, which gives 0 where SUM gives NULL, and no group without a row (at offset 11)"},
	{name: "not in an aggregate", src: "select sum(not v = 1) from t", err: "s4ql: not supported: NOT operator; in a statement of its own, count the rows with the condition in WHERE, which gives 0 where SUM gives NULL, and no group without a row (at offset 11)"},
	{name: "or in group by", src: "select count(*) from t group by v = 1 or w = 2", err: "s4ql: not supported: OR as a value; group by each condition as a key of its own, and combine the groups (at offset 32)"},
	{name: "not of or in group by", src: "select count(*) from t group by not (v = 1 or w = 2)", err: "s4ql: not supported: NOT operator; group by each condition as a key of its own, and combine the groups (at offset 32)"},
	{name: "not as an operand in having", src: "select v from t group by v having (not (v = 1 or v = 2)) = 1", err: "s4ql: not supported: NOT operator; write it as a condition of its own, or its opposite where the comparison needs it false (at offset 35)"},
	{name: "or as a result column beside group by and having", src: "select v = 1 or v = 2 from t group by v having v = 1", err: "s4ql: not supported: OR as a value; select each condition as a result column of its own (at offset 7)"},
	{name: "or in another aggregate", src: "select count(v = 1 or w = 2) from t", err: "s4ql: not supported: OR as a value; select each condition as a result column of its own, and group and aggregate the rows outside the statement (at offset 13)"},
	{name: "not in another aggregate", src: "select count(not v = 1) from t", err: "s4ql: not supported: NOT operator; select each condition as a result column of its own, and group and aggregate the rows outside the statement (at offset 13)"},
	{name: "or in a sum of having", src: "select v from t group by v having sum(v = 1 or w = 2) > 1", err: "s4ql: not supported: OR as a value; select each condition as a result column of its own, and group and aggregate the rows outside the statement (at offset 38)"},
	{name: "or in order by beside an aggregate", src: "select v, count(*) from t group by v order by v = 1 or v = 2", err: "s4ql: not supported: OR as a value; select each condition as a result column of its own, and sort by the whole value outside the statement, without LIMIT (at offset 46)"},
	{name: "not of or in order by beside an aggregate", src: "select v, count(*) from t group by v order by not (v = 1 or v = 2)", err: "s4ql: not supported: NOT operator; select each condition as a result column of its own, and sort by the whole value outside the statement, without LIMIT (at offset 46)"},
	{name: "not exists in group by", src: "select count(*) from t group by not exists (select * from t)", err: "s4ql: not supported: EXISTS in a sort key (at offset 32)"},
	{name: "not of a key in having", src: "select count(*) from t group by v is null having not v is null", err: "s4ql: not supported: NOT operator; write the opposite operator: = and <>, < and >=, > and <=, IS NULL and IS NOT NULL, IN and NOT IN are opposites; add the opposite of a key to GROUP BY (at offset 49)"},
	{name: "not of a value as an operand in having", src: "select v from t group by v having v = (not v)", err: "s4ql: not supported: NOT operator; write 1 - v for a value v of 0 or 1 (at offset 39)"},
	{name: "not of not of or as a result column", src: "select not not (v = 1 or w = 2) from t", err: "s4ql: not supported: NOT operator; select each condition as a result column of its own (at offset 7)"},
	{name: "or in set of do update", src: "insert into t values (1) on conflict (k) do update set v = v = 1 or v = 2", err: "s4ql: not supported: OR in SET; compute it from a SELECT of the row of that key, in the same transaction, and write the value, 0, 1, or NULL (at offset 59)"},
	{name: "not in set of do update", src: "insert into t values (1) on conflict (k) do update set v = not v = 1", err: "s4ql: not supported: NOT operator; compute it from a SELECT of the row of that key, in the same transaction, and write the value, 0, 1, or NULL (at offset 59)"},
	{name: "not of a side of an or that is a key in having", src: "select count(*) from t group by v is null having count(*) > 1 or not v  IS null", err: "s4ql: not supported: NOT operator; write the opposite operator: = and <>, < and >=, > and <=, IS NULL and IS NOT NULL, IN and NOT IN are opposites; add the opposite of a key to GROUP BY (at offset 65)"},
	{name: "not of or with a key in having", src: "select count(*) from t group by v = 1 having not (v = 1 or count(*) > 4)", err: "s4ql: not supported: NOT operator; write the opposite of each condition, with OR for AND and AND for OR; add the opposite of a key to GROUP BY (at offset 45)"},
	{name: "not of a condition that differs from a key in the case of a text", src: "select count(*) from t group by v = 'a' having not v = 'A'", err: "s4ql: not supported: NOT operator; write the opposite operator: = and <>, < and >=, > and <=, IS NULL and IS NOT NULL, IN and NOT IN are opposites (at offset 47)"},
	{name: "not of not of a key in having", src: "select count(*) from t group by v = 1 having not not v = 1", err: "s4ql: not supported: NOT operator; leave out both NOTs (at offset 45)"},
	{name: "current_timestamp before IS in having", src: "select count(*) from t having current_timestamp is not null", conditions: "; (datetime('now') IS NOT NULL)"},
	{name: "a literal before IS in having", src: "select count(*) from t having 1 is null and 1 in (select k from missing)", err: "s4ql: not supported: literal before IS in HAVING; write 1 = 1 if it is true, or, if it is false, 1 = 0 in place of it and of each condition that AND joins with it (at offset 30)"},
	{name: "a negative literal before IS in an OR in having", src: "select count(*) from t having count(*) = 0 or -1.5 is not null", err: "s4ql: not supported: literal before IS in HAVING; write 1 = 1 if it is true, or, if it is false, 1 = 0 in place of it and of each condition that AND joins with it (at offset 46)"},
	{name: "not exists in having", src: "select count(*) from t having not exists (select * from t)", err: "s4ql: not supported: NOT EXISTS in HAVING; write the SELECT with its GROUP BY, without this condition, any window function, DISTINCT, ORDER BY, and LIMIT, as a subquery in FROM, with those in the SELECT around it, as in SELECT * FROM (SELECT ... GROUP BY ...) AS x WHERE NOT EXISTS (...) (at offset 30)"},
	{name: "not of an aggregate as an operand in having", src: "select v from t group by v having (not count(*)) = 0", err: "s4ql: not supported: NOT operator; compare the value with 0 in a condition of its own (at offset 35)"},
	{name: "not of a comparison in order by beside an aggregate", src: "select v from t group by v order by not v = 1", err: "s4ql: not supported: NOT operator; select each condition as a result column of its own, and sort by the whole value outside the statement, without LIMIT (at offset 36)"},
	{name: "not in a sum of order by", src: "select v from t group by v order by sum(not v = 1)", err: "s4ql: not supported: NOT operator; select each condition as a result column of its own, and group and aggregate the rows outside the statement (at offset 40)"},
	{name: "not in the product of a sum", src: "select sum(v * (not w = 1)) from t", err: "s4ql: not supported: NOT operator; select each condition as a result column of its own, and group and aggregate the rows outside the statement (at offset 16)"},
	{name: "not of a column in an aggregate", src: "select sum(not v) from t", err: "s4ql: not supported: NOT operator; write 1 - v for a value v of 0 or 1 (at offset 11)"},
	{name: "not of an expression in set", src: "update t set v = not (v + 1)", err: "s4ql: not supported: NOT operator; select the keys of the rows for each value first, then write one UPDATE for each value, with its keys in WHERE, in one transaction (at offset 17)"},
	{name: "not of an expression as an operand in where", src: "select * from t where v = (not (w + 1))", err: "s4ql: not supported: NOT operator; compare the value with 0 in a condition of its own (at offset 27)"},
	{name: "not of not exists in group by", src: "select count(*) from t group by not not exists (select * from t)", err: "s4ql: not supported: EXISTS in a sort key (at offset 32)"},
	{name: "not of not", src: "select * from t where not not v = 1", err: "s4ql: not supported: NOT operator; leave out both NOTs (at offset 22)"},
	{name: "not of a column", src: "select * from t where not v", err: "s4ql: not supported: NOT operator; compare the value with 0, as in v = 0 (at offset 22)"},
	{name: "not of like", src: "select * from t where not v like 'a'", err: "s4ql: not supported: NOT operator; write NOT LIKE for LIKE, and LIKE for NOT LIKE (at offset 22)"},
	{name: "not in having", src: "select v from t group by v having not (count(*) in (1))", err: "s4ql: not supported: NOT operator; write the opposite operator: = and <>, < and >=, > and <=, IS NULL and IS NOT NULL, IN and NOT IN are opposites (at offset 34)"},
	{name: "not of a column in the select list", src: "select not v from t", err: "s4ql: not supported: NOT operator; compare the value with 0, as in v = 0 (at offset 7)"},
	{name: "not of or in the select list", src: "select not (v = 1 or v = 2) from t", err: "s4ql: not supported: NOT operator; select each condition as a result column of its own (at offset 7)"},
	{name: "not of a column in set", src: "update t set v = not v", err: "s4ql: not supported: NOT operator; write 1 - v for a value v of 0 or 1 (at offset 17)"},
	{name: "not of a comparison in set", src: "update t set v = not v = 1", err: "s4ql: not supported: NOT operator; select the keys of the rows for each value first, then write one UPDATE for each value, with its keys in WHERE, in one transaction (at offset 17)"},
	{name: "a function before or", src: "select * from t where quote(v) = 'a' or w = 2", err: "s4ql: not supported: function that s4ql does not have; select the column and compute the value in the application (at offset 22)"},
	{name: "a function after and before or", src: "select * from t where v = 1 and quote(v) = 'a' or w = 2", err: "s4ql: not supported: function that s4ql does not have; select the column and compute the value in the application (at offset 32)"},
	{name: "not", src: "select * from t where not v = 1", err: "s4ql: not supported: NOT operator; write the opposite operator: = and <>, < and >=, > and <=, IS NULL and IS NOT NULL, IN and NOT IN are opposites (at offset 22)"},
	{name: "not after and", src: "select * from t where v = 1 and not w = 2", err: "s4ql: not supported: NOT operator; write the opposite operator: = and <>, < and >=, > and <=, IS NULL and IS NOT NULL, IN and NOT IN are opposites (at offset 32)"},
	{name: "a value in parentheses", src: "select * from t where v = (1)", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 26)"},
	{name: "a function on the left", src: "select * from t where quote(v) = 'a'", err: "s4ql: not supported: function that s4ql does not have; select the column and compute the value in the application (at offset 22)"},
	{name: "a function on the right", src: "select * from t where v = sign(1)", err: "s4ql: not supported: function that s4ql does not have; compute the value in the application and pass it as a ? (at offset 26)"},
	{name: "in", src: "select * from t where v in (1, 2)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 33}, Table: name("t", "t", 14), Where: []stmt.Condition{condIn(name("v", "v", 22), stmt.OpIn, lit(stmt.Integer(1), 28, 29), lit(stmt.Integer(2), 31, 32))}}},
	{name: "not in", src: "select * from t where v not in (1)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 34}, Table: name("t", "t", 14), Where: []stmt.Condition{condIn(name("v", "v", 22), stmt.OpNotIn, lit(stmt.Integer(1), 32, 33))}}},
	{name: "between", src: "select * from t where v between 1 and 2", err: "s4ql: not supported: BETWEEN (at offset 22)"},
	{name: "like", src: "select * from t where v like 'a'",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 32}, Table: name("t", "t", 14), Where: []stmt.Condition{condIn(name("v", "v", 22), stmt.OpLike, lit(stmt.Text("a"), 29, 32))}}},
	{name: "not like with an escape character", src: "select * from t where v NOT Like 'a' escape 'b'",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 47}, Table: name("t", "t", 14), Where: []stmt.Condition{condIn(name("v", "v", 22), stmt.OpNotLike, lit(stmt.Text("a"), 33, 36), lit(stmt.Text("b"), 44, 47))}}},
	{name: "like of a number and null", src: "select * from t where v like 1 escape null",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 42}, Table: name("t", "t", 14), Where: []stmt.Condition{condIn(name("v", "v", 22), stmt.OpLike, lit(stmt.Integer(1), 29, 30), lit(stmt.Null{}, 38, 42))}}},
	{name: "like in a result column", src: "select v like w from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 22}, Table: name("t", "t", 21), Results: []stmt.ResultColumn{{Value: stmt.Term{Expression: stmt.Expression{Kind: stmt.ExprLike, Operator: stmt.OpLike, Operands: []stmt.Expression{ec("v", 7), ec("w", 14)}, Span: stmt.Span{Start: 7, End: 15}}, Span: stmt.Span{Start: 7, End: 15}}, Text: "v like w"}}}},
	{name: "glob", src: "select * from t where v glob 'a'", err: "s4ql: not supported: GLOB; write LIKE with % for *, and _ for ? and for a class such as [a-z], which takes the two cases of an ASCII letter as one, and test the rest in the application, or, for a prefix, write its range, as in v >= 'ab' AND v < 'ac' (at offset 22)"},
	{name: "not glob", src: "select * from t where v not glob 'a'", err: "s4ql: not supported: NOT GLOB; read the rows without the condition, and test it in the application, or, for a prefix, write the texts outside its range, as in v < 'ab' OR v >= 'ac' (at offset 22)"},
	{name: "not of glob", src: "select * from t where not v glob 'a'", err: "s4ql: not supported: NOT GLOB; read the rows without the condition, and test it in the application, or, for a prefix, write the texts outside its range, as in v < 'ab' OR v >= 'ac' (at offset 22)"},
	{name: "not of not glob", src: "select * from t where not v not glob 'a'", err: "s4ql: not supported: GLOB; write LIKE with % for *, and _ for ? and for a class such as [a-z], which takes the two cases of an ASCII letter as one, and test the rest in the application, or, for a prefix, write its range, as in v >= 'ab' AND v < 'ac' (at offset 22)"},
	{name: "glob as a function", src: "select * from t where glob('a', v)", err: "s4ql: not supported: GLOB; write LIKE with % for *, and _ for ? and for a class such as [a-z], which takes the two cases of an ASCII letter as one, and test the rest in the application, or, for a prefix, write its range, as in v >= 'ab' AND v < 'ac' (at offset 22)"},
	{name: "glob as a function in a result column", src: "select glob('a', v) from t", err: "s4ql: not supported: GLOB; write LIKE with % for *, and _ for ? and for a class such as [a-z], which takes the two cases of an ASCII letter as one, and test the rest in the application, or, for a prefix, write its range, as in v >= 'ab' AND v < 'ac' (at offset 7)"},
	{name: "regexp", src: "select * from t where v regexp 'a'", err: "s4ql: not supported: REGEXP, for which SQLite has no function; write LIKE with % and _, which takes the two cases of an ASCII letter as one, and test the rest in the application (at offset 22)"},
	{name: "not regexp", src: "select * from t where v not regexp 'a'", err: "s4ql: not supported: NOT REGEXP, for which SQLite has no function; read the rows without the condition, and test it in the application (at offset 22)"},
	{name: "match", src: "select v match 'a' from t", err: "s4ql: not supported: MATCH, which SQLite has for full-text search only; write LIKE '%word%', which takes the two cases of an ASCII letter as one, and test the rest in the application (at offset 7)"},
	{name: "not match", src: "select * from t where v not match 'a'", err: "s4ql: not supported: NOT MATCH, which SQLite has for full-text search only; read the rows without the condition, and test it in the application (at offset 22)"},
	{name: "glob after an escape", src: "select * from t where v like 'a' escape 'b' glob 'c'", err: "s4ql: not supported: GLOB; write LIKE with % for *, and _ for ? and for a class such as [a-z], which takes the two cases of an ASCII letter as one, and test the rest in the application, or, for a prefix, write its range, as in v >= 'ab' AND v < 'ac' (at offset 22)"},
	{name: "like as a function", src: "select * from t where LIKE('a', v)", err: "s4ql: not supported: function like; write the operator, as in v LIKE p for like(p, v) (at offset 22)"},
	{name: "like as a function compared", src: "select * from t where like('a', v) = 1", err: "s4ql: not supported: function like; write the operator, as in v LIKE p for like(p, v) (at offset 22)"},
	{name: "like as a function in a result column", src: "select like('a', v, 'b') from t", err: "s4ql: not supported: function like; write the operator, as in v LIKE p for like(p, v) (at offset 7)"},
	{name: "a collation of the pattern of like", src: "select * from t where v like 'a' collate nocase", err: "s4ql: not supported: COLLATE beside LIKE; leave it out, since LIKE compares the same with every collation (at offset 29)"},
	{name: "a collation of the operand of like", src: "select * from t where v collate nocase like 'a'", err: "s4ql: not supported: COLLATE beside LIKE; leave it out, since LIKE compares the same with every collation (at offset 22)"},
	{name: "a collation of the escape character of like", src: "select v like 'a' escape 'b' collate nocase from t", err: "s4ql: not supported: COLLATE beside LIKE; leave it out, since LIKE compares the same with every collation (at offset 25)"},
	{name: "a subquery as the pattern of like", src: "select * from t where v like (select v from u)", err: "s4ql: not supported: subquery beside LIKE; run it as a statement of its own first, and give its value as an argument, or, where it names a column of the statement, select it in a subquery in FROM, and compare with its alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT * FROM (SELECT ..., (SELECT ...) AS p FROM ...) AS x WHERE x.s LIKE x.p, which also gives the keys for an UPDATE or a DELETE (at offset 29)"},
	{name: "a subquery before like", src: "select * from t where (select v from u) not like 'a'", err: "s4ql: not supported: subquery beside LIKE; run it as a statement of its own first, and give its value as an argument, or, where it names a column of the statement, select it in a subquery in FROM, and compare with its alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT * FROM (SELECT ..., (SELECT ...) AS p FROM ...) AS x WHERE x.s LIKE x.p, which also gives the keys for an UPDATE or a DELETE (at offset 22)"},
	{name: "a subquery as the escape character of like", src: "select * from t where v like 'a' escape (select v from u)", err: "s4ql: not supported: subquery beside LIKE; run it as a statement of its own first, and give its value as an argument, or, where it names a column of the statement, select it in a subquery in FROM, and compare with its alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT * FROM (SELECT ..., (SELECT ...) AS p FROM ...) AS x WHERE x.s LIKE x.p, which also gives the keys for an UPDATE or a DELETE (at offset 40)"},
	{name: "like compared", src: "select * from t where (v like 'a') = 1", err: "s4ql: not supported: LIKE as an operand; write it as a condition of its own, or its opposite where the comparison needs it false (at offset 23)"},
	{name: "like compared without parentheses", src: "select * from t where v like 'a' = 1", err: "s4ql: not supported: LIKE as an operand; write it as a condition of its own, or its opposite where the comparison needs it false (at offset 22)"},
	{name: "like tested for null", src: "select * from t where v like w is null", err: "s4ql: not supported: LIKE tested for NULL; test each operand, the escape character too, as in v IS NULL OR p IS NULL, or v IS NOT NULL AND p IS NOT NULL (at offset 22)"},
	{name: "not like tested for null", src: "delete from t where v not like w is not null", err: "s4ql: not supported: LIKE tested for NULL; test each operand, the escape character too, as in v IS NULL OR p IS NULL, or v IS NOT NULL AND p IS NOT NULL (at offset 20)"},
	{name: "like in parentheses tested for null", src: "select * from t where (v like w) is null", err: "s4ql: not supported: LIKE tested for NULL; test each operand, the escape character too, as in v IS NULL OR p IS NULL, or v IS NOT NULL AND p IS NOT NULL (at offset 23)"},
	{name: "like tested with is", src: "select * from t where v like w is 1", err: "s4ql: not supported: LIKE as an operand; write it as a condition of its own, or its opposite where the comparison needs it false (at offset 22)"},
	{name: "glob tested for null", src: "select * from t where v glob w is null", err: "s4ql: not supported: GLOB; write LIKE with % for *, and _ for ? and for a class such as [a-z], which takes the two cases of an ASCII letter as one, and test the rest in the application, or, for a prefix, write its range, as in v >= 'ab' AND v < 'ac' (at offset 22)"},
	{name: "like as an element of in", src: "select * from t where w in (v like 'a')", err: "s4ql: not supported: LIKE as an operand; write it as a condition of its own, or its opposite where the comparison needs it false (at offset 28)"},
	{name: "like as an operand in having", src: "select count(*) from t having (count(*) like 'a') + 1 = 1", err: "s4ql: not supported: LIKE as an operand; write it as a condition of its own, or its opposite where the comparison needs it false (at offset 31)"},
	{name: "like as an operand in a result column", src: "select (v like 'a') + 1 from t", err: "s4ql: not supported: LIKE as an operand; select each condition as a result column of its own (at offset 8)"},
	{name: "like in a sum", src: "select sum(v like 'a') from t", err: "s4ql: not supported: LIKE as an operand; in a statement of its own, count the rows with the condition in WHERE, which gives 0 where SUM gives NULL, and no group without a row (at offset 11)"},
	{name: "like in a count", src: "select count(v like 'a') from t", err: "s4ql: not supported: LIKE as an operand; select each condition as a result column of its own, and group and aggregate the rows outside the statement (at offset 13)"},
	{name: "like as an operand in group by", src: "select count(*) from t group by (v like 'a') + 1", err: "s4ql: not supported: LIKE as an operand; group by each condition as a key of its own, and combine the groups (at offset 33)"},
	{name: "like as an operand in order by beside an aggregate", src: "select v from t group by v order by (v like 'a') + 1", err: "s4ql: not supported: LIKE as an operand; select each condition as a result column of its own, and sort by the whole value outside the statement, without LIMIT (at offset 37)"},
	{name: "like in set", src: "update t set v = w like 'a'", err: "s4ql: not supported: LIKE in SET; select the keys of the rows for each value first, then write one UPDATE for each value, with its keys in WHERE, in one transaction (at offset 17)"},
	{name: "like as an operand in set", src: "update t set v = (w not like 'a') + 1", err: "s4ql: not supported: LIKE in SET; select the keys of the rows for each value first, then write one UPDATE for each value, with its keys in WHERE, in one transaction (at offset 18)"},
	{name: "like in the set of do update", src: "insert into t (k) values (1) on conflict (k) do update set v = w like 'a'", err: "s4ql: not supported: LIKE in SET; compute it from a SELECT of the row of that key, in the same transaction, and write the value, 0, 1, or NULL (at offset 63)"},
	{name: "like in values", src: "insert into t values (1, 'a' like 'b')", err: "s4ql: not supported: LIKE in VALUES; select it in a statement of its own first, and pass its value as a ? (at offset 25)"},
	{name: "like in a default", src: "create table t (k int primary key, v int default ('a' like 'b')) strict, without rowid", err: "s4ql: not supported: LIKE in a DEFAULT; write the value that it gives, 0, 1, or NULL (at offset 50)"},
	{name: "like in returning", src: "delete from t returning v like 'a'",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 34}, Table: name("t", "t", 12), Returning: retOf(14, 34, []stmt.ResultColumn{{Value: stmt.Term{Expression: stmt.Expression{Kind: stmt.ExprLike, Operator: stmt.OpLike, Operands: []stmt.Expression{ec("v", 24), ev(stmt.Text("a"), 31, 34)}, Span: stmt.Span{Start: 24, End: 34}}, Span: stmt.Span{Start: 24, End: 34}}, Text: "v like 'a'"}})}},
	{name: "like in order by", src: "select * from t order by v like 'a'", err: "s4ql: not supported: expression in ORDER BY; add it to the select list with an alias that is no column, and order by the alias (at offset 25)"},
	{name: "is and a number", src: "select * from t where v is 1", err: "s4ql: not supported: IS with a value other than NULL (at offset 27)"},
	{name: "is true", src: "select * from t where v is true", err: "s4ql: not supported: IS with a value other than NULL (at offset 27)"},
	{name: "is not and a number", src: "select * from t where v is not 1", err: "s4ql: not supported: IS with a value other than NULL (at offset 31)"},
	{name: "is and a parameter", src: "select * from t where v is ?", err: "s4ql: not supported: IS with a value other than NULL (at offset 27)"},
	{name: "is and a column", src: "select * from t where v is w", err: "s4ql: not supported: IS with a value other than NULL (at offset 27)"},
	{name: "is and a negative number", src: "select * from t where v is -1", err: "s4ql: not supported: IS with a value other than NULL (at offset 27)"},
	{name: "is and null in parentheses", src: "select * from t where v is (null)", err: "s4ql: not supported: parentheses (at offset 27)"},
	{name: "is null with a collation", src: "select * from t where v is null collate binary", err: "s4ql: not supported: COLLATE (at offset 27)"},
	{name: "is distinct from", src: "select * from t where v is distinct from null", err: "s4ql: not supported: IS DISTINCT FROM (at offset 27)"},
	{name: "is not distinct from", src: "select * from t where v is not distinct from 1", err: "s4ql: not supported: IS DISTINCT FROM (at offset 31)"},
	{name: "isnull", src: "select * from t where v isnull", err: "s4ql: not supported: NULL test (at offset 22)"},
	{name: "notnull", src: "select * from t where v notnull", err: "s4ql: not supported: NULL test (at offset 22)"},
	{name: "not null after a column", src: "select * from t where v not null", err: "s4ql: not supported: NULL test (at offset 22)"},
	{name: "a collation on the left", src: "select * from t where v collate nocase = 'a'", err: "s4ql: not supported: COLLATE (at offset 22)"},
	{name: "a collation on the right", src: "select * from t where v = 'a' collate nocase", err: "s4ql: not supported: COLLATE (at offset 26)"},
	{name: "a column alone", src: "select * from t where v", err: "s4ql: not supported: column reference (at offset 22)"},
	{name: "a literal alone", src: "select * from t where 1", err: "s4ql: not supported: literal (at offset 22)"},
	{name: "a parameter alone", src: "select * from t where ?", err: "s4ql: not supported: parameter (at offset 22)"},
	{name: "a column after a sign alone", src: "select * from t where -v", err: "s4ql: not supported: unary operator (at offset 22)"},
	{name: "a bitwise not of a column alone", src: "select * from t where ~v", err: "s4ql: not supported: unary operator (at offset 22)"},
	{name: "true alone", src: "select * from t where true", err: "s4ql: not supported: TRUE or FALSE (at offset 22)"},
	{name: "true on the left", src: "select * from t where true = v", err: "s4ql: not supported: TRUE or FALSE (at offset 22)"},
	{name: "true on the right", src: "select * from t where v = true", err: "s4ql: not supported: TRUE or FALSE (at offset 26)"},
	// With the name of a table, true and false are names of columns, as in SQLite.
	{name: "a column named true with its table alone", src: "select * from t where t.true", err: "s4ql: not supported: column reference (at offset 22)"},
	{name: "false after and", src: "select * from t where v = 1 and false", err: "s4ql: not supported: TRUE or FALSE (at offset 32)"},
	{name: "a literal after and", src: "select * from t where v = 1 and 1", err: "s4ql: not supported: literal (at offset 32)"},
	{name: "a column after and", src: "select * from t where v = 1 and w", err: "s4ql: not supported: column reference (at offset 32)"},
	{name: "order by after where", src: "select * from t where v = 1 order by v",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 38}, Table: name("t", "t", 14), Where: []stmt.Condition{cond(name("v", "v", 22), stmt.OpEqual, lit(stmt.Integer(1), 26, 27))},
			OrderBy: []stmt.OrderColumn{oc(name("v", "v", 37), false)}}},
	{name: "limit after where", src: "select * from t where v = 1 limit 1",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 35}, Table: name("t", "t", 14), Where: []stmt.Condition{cond(name("v", "v", 22), stmt.OpEqual, lit(stmt.Integer(1), 26, 27))},
			Limit: lit(stmt.Integer(1), 34, 35)}},
	{name: "group by after where", src: "select * from t where v = 1 group by v", err: "s4ql: not supported: GROUP BY clause (at offset 28)"},
	{name: "a window after where", src: "select * from t where v = 1 window w as ()", err: "s4ql: not supported: WINDOW clause; leave it out, and write the window in the parentheses of OVER (at offset 28)"},
	{name: "a plus sign in where", src: "select * from t where v = +1", err: "s4ql: not supported: + sign (at offset 26)"},
	{name: "two signs in where", src: "select * from t where v = - -1", err: "s4ql: not supported: second sign (at offset 28)"},
	{name: "a hex literal in where", src: "select * from t where v = 0x10", err: "s4ql: not supported: hex literal (at offset 26)"},
	{name: "an infinite real in where", src: "select * from t where v = 1e999", err: "s4ql: not supported: infinite real number (at offset 26)"},
	{name: "an integer outside 64 bits in where", src: "select * from t where v = 9223372036854775808", err: "s4ql: not supported: integer outside 64 bits (at offset 26)"},
	{name: "a string after a sign in where", src: "select * from t where v = -'a'", err: "s4ql: not supported: string after a sign (at offset 27)"},
	{name: "a blob after a sign in where", src: "select * from t where v = -x'01'", err: "s4ql: not supported: blob after a sign (at offset 27)"},
	{name: "null after a minus in where", src: "select * from t where v = -null", err: "s4ql: not supported: NULL after a sign (at offset 27)"},
	{name: "null after a plus in where", src: "select * from t where v = +null", err: "s4ql: not supported: NULL after a sign (at offset 26)"},
	{name: "a bitwise not in where", src: "select * from t where v = ~1", err: "s4ql: not supported: ~ operator (at offset 26)"},
	{name: "not as a value in where", src: "select * from t where v = not 1", err: "s4ql: not supported: NOT operator; write the value that it gives, 0, 1, or NULL (at offset 26)"},
	{name: "two comparisons in a row", src: "select * from t where v = 1 = 1", err: "s4ql: not supported: binary operator (at offset 22)"},
	{name: "is null and a comparison", src: "select * from t where v is null = 1", err: "s4ql: not supported: IS (at offset 22)"},
	{name: "a comparison and is not null", src: "select * from t where v = 1 is not null", err: "s4ql: not supported: binary operator (at offset 22)"},
	{name: "a JSON operator", src: "select * from t where v -> 'a' = 1", err: "s4ql: not supported: -> compared with another value than a text of JSON in the statement; write CAST(x ->> '$.a' AS TEXT) = 'x', AS INTEGER, or AS REAL, or, for an object, an array, a boolean, or null, its text, as in x -> '$.a' = '[]' or x -> '$.a' = 'true' (at offset 22)"},
	{name: "a column in brackets in where", src: "select * from t where [v] = 1", err: "s4ql: not supported: name in brackets (at offset 22)"},
	{name: "a column in backticks in where", src: "select * from t where `v` = 1", err: "s4ql: not supported: name in backticks (at offset 22)"},
	{name: "an empty name in where", src: `select * from t where "" = 1`, err: "s4ql: not supported: empty name (at offset 22)"},
	{name: "a subquery of a literal in where", src: "select * from t where v = (select 1)", err: "s4ql: not supported: result column other than a column or *; write the value in place of the subquery (at offset 34)"},
	{name: "exists", src: "select * from t where exists (select 1)", err: "s4ql: not supported: SELECT without FROM (at offset 38)"},
	{name: "coalesce of three arguments", src: "select coalesce(v, ?, 1) from t",
		want: resultsOf("select coalesce(v, ?, 1) from t", ex(echoose(stmt.FuncCoalesce, 7, 24, ec("v", 16), ep(1, 19), ev(stmt.Integer(1), 22, 23)), 7, 24))},
	{name: "ifnull with NULL", src: "select ifnull(null, v) from t",
		want: resultsOf("select ifnull(null, v) from t", ex(echoose(stmt.FuncIfnull, 7, 22, ev(stmt.Null{}, 14, 18), ec("v", 20)), 7, 22))},
	{name: "nullif in upper case", src: "select NULLIF(v, 'a') from t",
		want: resultsOf("select NULLIF(v, 'a') from t", ex(echoose(stmt.FuncNullif, 7, 21, ec("v", 14), ev(stmt.Text("a"), 17, 20)), 7, 21))},
	{name: "iif with an else", src: "select iif(v = 1, 2, 3) from t",
		want: resultsOf("select iif(v = 1, 2, 3) from t", ex(echoose(stmt.FuncIif, 7, 23, ecmp(stmt.OpEqual, 11, 16, ec("v", 11), ev(stmt.Integer(1), 15, 16)), ev(stmt.Integer(2), 18, 19), ev(stmt.Integer(3), 21, 22)), 7, 23))},
	{name: "if without an else", src: "select if(v is null, 2) from t",
		want: resultsOf("select if(v is null, 2) from t", ex(echoose(stmt.FuncIf, 7, 23, eisnull(stmt.OpIsNull, 10, 19, ec("v", 10)), ev(stmt.Integer(2), 21, 22)), 7, 23))},
	{name: "a CASE without an else", src: "select case when v = 1 then w end from t",
		want: resultsOf("select case when v = 1 then w end from t", ex(ecase(stmt.ExprCase, 7, 33, ecmp(stmt.OpEqual, 17, 22, ec("v", 17), ev(stmt.Integer(1), 21, 22)), ec("w", 28)), 7, 33))},
	{name: "a CASE with an operand and an else", src: "select case v when 1 then w else null end from t",
		want: resultsOf("select case v when 1 then w else null end from t", ex(ecase(stmt.ExprMatch, 7, 41, ec("v", 12), ev(stmt.Integer(1), 19, 20), ec("w", 26), ev(stmt.Null{}, 33, 37)), 7, 41))},
	{name: "a CASE with AND and IN", src: "select case when v = 1 and w in (2, 3) then 1 end from t",
		want: resultsOf("select case when v = 1 and w in (2, 3) then 1 end from t", ex(ecase(stmt.ExprCase, 7, 49, eand(17, 38, ecmp(stmt.OpEqual, 17, 22, ec("v", 17), ev(stmt.Integer(1), 21, 22)), ein(stmt.OpIn, 27, 38, ec("w", 27), ev(stmt.Integer(2), 33, 34), ev(stmt.Integer(3), 36, 37))), ev(stmt.Integer(1), 44, 45)), 7, 49))},
	{name: "coalesce of one argument", src: "select coalesce(v) from t", err: "s4ql: not supported: wrong number of arguments (at offset 16)"},
	{name: "coalesce of no argument", src: "select coalesce() from t", err: "s4ql: not supported: wrong number of arguments (at offset 16)"},
	{name: "ifnull of three arguments", src: "select ifnull(v, 1, 2) from t", err: "s4ql: not supported: wrong number of arguments (at offset 14)"},
	{name: "ifnull of one argument", src: "select ifnull(v) from t", err: "s4ql: not supported: wrong number of arguments (at offset 14)"},
	{name: "nullif of one argument", src: "select nullif(v) from t", err: "s4ql: not supported: wrong number of arguments (at offset 14)"},
	{name: "nullif of three arguments", src: "select nullif(v, 1, 2) from t", err: "s4ql: not supported: wrong number of arguments (at offset 14)"},
	{name: "iif of one argument", src: "select iif(v = 1) from t", err: "s4ql: not supported: wrong number of arguments (at offset 11)"},
	{name: "if of one argument", src: "select if(v = 1) from t", err: "s4ql: not supported: wrong number of arguments (at offset 10)"},
	{name: "coalesce of distinct", src: "select coalesce(distinct v, 1) from t", err: "s4ql: not supported: DISTINCT in a call; leave out DISTINCT (at offset 16)"},
	{name: "iif of all", src: "select iif(all v = 1, 1, 0) from t", err: "s4ql: not supported: ALL in a call; leave out ALL (at offset 11)"},
	{name: "coalesce of a star", src: "select coalesce(*) from t", err: "s4ql: not supported: * as an argument (at offset 16)"},
	{name: "a subquery in coalesce", src: "select coalesce(v, (select k from u)) from t", err: "s4ql: not supported: subquery in an expression; select it alone, with an alias, in a subquery in FROM, and compute with the alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT v + 1 FROM (SELECT (SELECT ...) AS v FROM ...) AS x (at offset 19)"},
	{name: "a subquery after THEN", src: "select case when v = 1 then (select k from u) end from t", err: "s4ql: not supported: subquery in an expression; select it alone, with an alias, in a subquery in FROM, and compute with the alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT v + 1 FROM (SELECT (SELECT ...) AS v FROM ...) AS x (at offset 28)"},
	{name: "a subquery in the condition of a CASE", src: "select case when v = (select k from u) then 1 end from t", err: "s4ql: not supported: subquery in an expression; select it alone, with an alias, in a subquery in FROM, and compute with the alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT v + 1 FROM (SELECT (SELECT ...) AS v FROM ...) AS x (at offset 21)"},
	{name: "a subquery as the condition of iif", src: "select iif((select k from u), 1, 2) from t", err: "s4ql: not supported: subquery in an expression; select it alone, with an alias, in a subquery in FROM, and compute with the alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT v + 1 FROM (SELECT (SELECT ...) AS v FROM ...) AS x (at offset 11)"},
	{name: "a subquery as the operand of CASE", src: "select case (select k from u) when 1 then 1 end from t", err: "s4ql: not supported: subquery in an expression; select it alone, with an alias, in a subquery in FROM, and compute with the alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT v + 1 FROM (SELECT (SELECT ...) AS v FROM ...) AS x (at offset 12)"},
	{name: "EXISTS in the condition of a CASE", src: "select case when exists (select k from u) then 1 end from t", err: "s4ql: not supported: subquery in an expression; select it alone, with an alias, in a subquery in FROM, and compute with the alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT v + 1 FROM (SELECT (SELECT ...) AS v FROM ...) AS x (at offset 17)"},
	{name: "NOT EXISTS in the condition of a CASE", src: "select case when not exists (select k from u) then 1 end from t", err: "s4ql: not supported: subquery in an expression; select it alone, with an alias, in a subquery in FROM, and compute with the alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT v + 1 FROM (SELECT (SELECT ...) AS v FROM ...) AS x (at offset 17)"},
	{name: "IN of a select in the condition of a CASE", src: "select case when v in (select k from u) then 1 end from t", err: "s4ql: not supported: IN of a subquery or a table in CASE or a function; run a SELECT of the values as a statement of its own first, and write them in the list, or, if it names a column of this statement, run it for each row with the values of the row as arguments, and compute the CASE or the function in the application (at offset 17)"},
	{name: "a comparison as a value of coalesce", src: "select coalesce(v = 1, 0) from t", err: "s4ql: not supported: condition as a value of CASE or a function; write CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END (at offset 16)"},
	{name: "a comparison after THEN", src: "select case when v = 1 then v > 0 end from t", err: "s4ql: not supported: condition as a value of CASE or a function; write CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END (at offset 28)"},
	{name: "a test for NULL after ELSE", src: "select case when v = 1 then 1 else v is null end from t", err: "s4ql: not supported: condition as a value of CASE or a function; write CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END (at offset 35)"},
	{name: "a comparison as an argument of nullif", src: "select nullif(v, v = 1) from t", err: "s4ql: not supported: condition as a value of CASE or a function; write CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END (at offset 17)"},
	{name: "a comparison beside the operand of CASE", src: "select case v when v = 1 then 1 end from t", err: "s4ql: not supported: condition as a value of CASE or a function; write CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END (at offset 19)"},
	{name: "a comparison as the operand of CASE", src: "select case v = 1 when 1 then 1 end from t", err: "s4ql: not supported: condition as a value of CASE or a function; write CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END (at offset 12)"},
	{name: "OR in the condition of a CASE", src: "select case when v = 1 or v = 2 then 1 end from t", err: "s4ql: not supported: OR in a condition of CASE or iif; write a WHEN for each side, with the same THEN (at offset 23)"},
	{name: "OR after AND in the condition of iif", src: "select iif(v = 1 and k = 1 or v = 2, 1, 0) from t", err: "s4ql: not supported: OR in a condition of CASE or iif; write a WHEN for each side, with the same THEN (at offset 27)"},
	{name: "NOT in the condition of a CASE", src: "select case when not v = 1 then 1 end from t", err: "s4ql: not supported: NOT in a condition of CASE or iif; write the opposite condition, such as <> for = (at offset 17)"},
	{name: "BETWEEN in the condition of a CASE", src: "select case when v between 1 and 2 then 1 end from t", err: "s4ql: not supported: BETWEEN in a condition of CASE or iif; write >= and <= with AND (at offset 17)"},
	{name: "NOT BETWEEN in the condition of a CASE", src: "select case when v not between 1 and 2 then 1 end from t", err: "s4ql: not supported: NOT BETWEEN in a condition of CASE or iif; write a WHEN with < and a WHEN with >, with the same THEN (at offset 17)"},
	{name: "EXISTS as a value of coalesce", src: "select coalesce(exists (select k from u), 0) from t", err: "s4ql: not supported: subquery in an expression; select it alone, with an alias, in a subquery in FROM, and compute with the alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT v + 1 FROM (SELECT (SELECT ...) AS v FROM ...) AS x (at offset 16)"},
	{name: "NOT EXISTS as a value of coalesce", src: "select coalesce(not exists (select k from u), 0) from t", err: "s4ql: not supported: subquery in an expression; select it alone, with an alias, in a subquery in FROM, and compute with the alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT v + 1 FROM (SELECT (SELECT ...) AS v FROM ...) AS x (at offset 16)"},
	{name: "IN of a select beside the operand of CASE", src: "select case v when v in (select k from u) then 1 end from t", err: "s4ql: not supported: IN of a subquery or a table in CASE or a function; run a SELECT of the values as a statement of its own first, and write them in the list, with the test as CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END, or, if it names a column of this statement, run it for each row with the values of the row as arguments, and compute the CASE or the function in the application (at offset 19)"},
	{name: "IN of a table in the condition of iif", src: "select iif(v in u, 1, 0) from t", err: "s4ql: not supported: IN of a subquery or a table in CASE or a function; run a SELECT of the values as a statement of its own first, and write them in the list, or, if it names a column of this statement, run it for each row with the values of the row as arguments, and compute the CASE or the function in the application (at offset 11)"},
	{name: "a negated subquery before IS in the condition of a CASE", src: "select case when -(select k from u) is null then 1 end from t", err: "s4ql: not supported: subquery in an expression; select it alone, with an alias, in a subquery in FROM, and compute with the alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT v + 1 FROM (SELECT (SELECT ...) AS v FROM ...) AS x (at offset 18)"},
	{name: "TRUE as the condition of iif", src: "select iif(true, 1, 0) from t", err: "s4ql: not supported: TRUE or FALSE as a condition of CASE or iif; write 1 = 1 or 1 = 0, or \"true\" <> 0 for a column of that name (at offset 11)"},
	{name: "a subquery in a coalesce in a default", src: "create table t (k int primary key, v int default (coalesce((select 1), 1))) strict, without rowid", err: "s4ql: not supported: subquery in a DEFAULT (at offset 59)"},
	{name: "LIKE as a value of coalesce", src: "select coalesce(v like 'a', 0) from t", err: "s4ql: not supported: LIKE as an operand; select each condition as a result column of its own (at offset 16)"},
	{name: "a subquery in an operand of a value of coalesce", src: "select coalesce(v, 1 + (select k from u)) from t", err: "s4ql: not supported: subquery in an expression; select it alone, with an alias, in a subquery in FROM, and compute with the alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT v + 1 FROM (SELECT (SELECT ...) AS v FROM ...) AS x (at offset 23)"},
	{name: "IS of a column after a literal in the condition of iif", src: "select iif(1 is v, 1, 0) from t", err: "s4ql: not supported: IS with a value other than NULL (at offset 16)"},
	{name: "IS DISTINCT FROM after a literal in the condition of iif", src: "select iif(1 is distinct from v, 1, 0) from t", err: "s4ql: not supported: IS DISTINCT FROM (at offset 16)"},
	{name: "ISNULL in the condition of a CASE", src: "select case when v isnull then 1 end from t", err: "s4ql: not supported: NULL test (at offset 17)"},
	{name: "a negative literal before IS in the condition of a CASE", src: "select case when -1 is not null then 1 end from t", err: "s4ql: not supported: literal before IS in a condition of CASE or iif; write 1 = 1 if it is true, or 1 = 0 if it is false (at offset 17)"},
	{name: "a literal before IS in the condition of a CASE", src: "select case when 1 is null then 1 end from t", err: "s4ql: not supported: literal before IS in a condition of CASE or iif; write 1 = 1 if it is true, or 1 = 0 if it is false (at offset 17)"},
	{name: "a column as the condition of a CASE", src: "select case when v then 1 end from t", err: "s4ql: not supported: condition of CASE or iif without a comparison; write <> 0 after an integer, or <> 0.0 after a real (at offset 17)"},
	{name: "a literal as the condition of iif", src: "select iif(1, 1, 2) from t", err: "s4ql: not supported: condition of CASE or iif without a comparison; write <> 0 after an integer, or <> 0.0 after a real (at offset 11)"},
	{name: "a coalesce as the condition of iif", src: "select iif(coalesce(v, 0), 1, 2) from t", err: "s4ql: not supported: condition of CASE or iif without a comparison; write <> 0 after an integer, or <> 0.0 after a real (at offset 11)"},
	{name: "a column after AND in the condition of a CASE", src: "select case when v = 1 and k then 1 end from t", err: "s4ql: not supported: condition of CASE or iif without a comparison; write <> 0 after an integer, or <> 0.0 after a real (at offset 27)"},
	{name: "parentheses around an argument", src: "select coalesce((v), 1) from t", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 16)"},
	{name: "parentheses around a value of CASE", src: "select case when v = 1 then (v) end from t", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 28)"},
	{name: "parentheses around a condition of CASE", src: "select case when (v = 1) then 1 end from t", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 17)"},
	{name: "LIKE in the condition of a CASE", src: "select case when v like 'a' then 1 end from t", err: "s4ql: not supported: LIKE in a condition of CASE or iif; write a statement for each value, with the LIKE in its WHERE (at offset 17)"},
	{name: "NOT LIKE after AND in the condition of iif", src: "select k from t where iif(k = 1 and v not like 'a', 1, 2) = 1", err: "s4ql: not supported: LIKE in a condition of CASE or iif; write a statement for each value, with the LIKE in its WHERE (at offset 36)"},
	{name: "LIKE in the condition of a CASE in SET", src: "update t set v = case when k like 'a' then 1 end", err: "s4ql: not supported: LIKE in SET; select the keys of the rows for each value first, then write one UPDATE for each value, with its keys in WHERE, in one transaction (at offset 27)"},
	{name: "LIKE in the condition of a CASE in VALUES", src: "insert into t values (case when ? like 'a' then 1 end)", err: "s4ql: not supported: LIKE in VALUES; select it in a statement of its own first, and pass its value as a ? (at offset 32)"},
	{name: "length of a column", src: "select length(v) from t",
		want: resultsOf("select length(v) from t", ex(ecall(stmt.FuncLength, 7, 16, ec("v", 14)), 7, 16))},
	{name: "substr of three arguments", src: "select SUBSTR(v, -1, ?) from t",
		want: resultsOf("select SUBSTR(v, -1, ?) from t", ex(echoose(stmt.FuncSubstr, 7, 23, ec("v", 14), ev(stmt.Integer(-1), 17, 19), ep(1, 21)), 7, 23))},
	{name: "trim of a set", src: "select trim(v, 'a') from t",
		want: resultsOf("select trim(v, 'a') from t", ex(echoose(stmt.FuncTrim, 7, 19, ec("v", 12), ev(stmt.Text("a"), 15, 18)), 7, 19))},
	{name: "min of two arguments", src: "select min(v, 1) from t",
		want: resultsOf("select min(v, 1) from t", ex(echoose(stmt.FuncMin, 7, 16, ec("v", 11), ev(stmt.Integer(1), 14, 15)), 7, 16))},
	{name: "a cast to int", src: "select cast(v as Int) from t",
		want: resultsOf("select cast(v as Int) from t", ex(ecall(stmt.FuncCastInteger, 7, 21, ec("v", 12)), 7, 21))},
	{name: "a cast of null to text", src: "select CAST(null AS TEXT) from t",
		want: resultsOf("select CAST(null AS TEXT) from t", ex(ecall(stmt.FuncCastText, 7, 25, ev(stmt.Null{}, 12, 16)), 7, 25))},
	{name: "length of a number", src: "select length(5) from t", err: "s4ql: not supported: number as an argument; write CAST(... AS TEXT) (at offset 14)"},
	{name: "length of a negative real", src: "select length(-5.5) from t", err: "s4ql: not supported: number as an argument; write CAST(... AS TEXT) (at offset 14)"},
	{name: "upper of a blob", src: "update t set v = upper(x'61')", err: "s4ql: not supported: blob as an argument; write CAST(... AS TEXT) (at offset 23)"},
	{name: "upper of arithmetic", src: "update t set v = upper(v + 1)", err: "s4ql: not supported: number as an argument; write CAST(... AS TEXT) (at offset 23)"},
	{name: "a text as the start of substr", src: "select * from t where substr(v, '2') = 'a'", err: "s4ql: not supported: text as an argument; write CAST(... AS INTEGER) (at offset 32)"},
	{name: "a real as the start of substr", src: "select * from t where substr(v, 1.5) = 'a'", err: "s4ql: not supported: real as an argument; write CAST(... AS INTEGER) (at offset 32)"},
	{name: "a negative real as the start of substr", src: "select * from t where substr(v, -1.5) = 'a'", err: "s4ql: not supported: real as an argument; write CAST(... AS INTEGER) (at offset 32)"},
	{name: "a cast to a real as the start of substr", src: "select substr(v, cast(w as real)) from t", err: "s4ql: not supported: real as an argument; write CAST(... AS INTEGER) (at offset 17)"},
	{name: "a blob as the digits of round", src: "select round(v, x'31') from t", err: "s4ql: not supported: blob as an argument; write CAST(... AS INTEGER) (at offset 16)"},
	{name: "a text in char", src: "select char(65, 'a') from t", err: "s4ql: not supported: text as an argument; write CAST(... AS INTEGER) (at offset 16)"},
	{name: "abs of a text", src: "select abs('-5') from t", err: "s4ql: not supported: text as an argument; write CAST(... AS REAL) (at offset 11)"},
	{name: "abs of a concatenation", src: "select abs(v || '5') from t", err: "s4ql: not supported: text as an argument; write CAST(... AS REAL) (at offset 11)"},
	{name: "round of a blob", src: "select round(x'35') from t", err: "s4ql: not supported: blob as an argument; write CAST(... AS REAL) (at offset 13)"},
	{name: "a null in length", src: "select length(null) from t", err: "s4ql: not supported: NULL as an argument; write CAST(NULL AS TEXT) (at offset 14)"},
	{name: "a null as the start of substr", src: "select substr(v, null) from t", err: "s4ql: not supported: NULL as an argument; write CAST(NULL AS INTEGER) (at offset 17)"},
	{name: "a null in abs", src: "select abs(null) from t", err: "s4ql: not supported: NULL as an argument; write CAST(NULL AS REAL), or CAST(NULL AS INTEGER) beside an integer (at offset 11)"},
	{name: "a null in round", src: "select round(null) from t", err: "s4ql: not supported: NULL as an argument; write CAST(NULL AS REAL) (at offset 13)"},
	{name: "a null as the text of substr", src: "select substr(null, 1) from t", err: "s4ql: not supported: NULL as an argument; write CAST(NULL AS TEXT), or CAST(NULL AS BLOB) beside a blob (at offset 14)"},
	{name: "a null in instr", src: "select instr(v, null) from t", err: "s4ql: not supported: NULL as an argument; write CAST(NULL AS TEXT), or CAST(NULL AS BLOB) beside a blob (at offset 16)"},
	{name: "a null in char", src: "select char(65, null) from t", err: "s4ql: not supported: NULL as an argument; SQLite reads it as the character NUL, which no text of s4ql has (at offset 16)"},
	{name: "a null as the last argument of replace", src: "select replace(v, 'a', null) from t", err: "s4ql: not supported: NULL as an argument; write CAST(NULL AS TEXT) (at offset 23)"},
	{name: "a null as the pattern of replace", src: "select replace(v, null, 'a') from t", err: "s4ql: not supported: NULL as an argument; write CAST(NULL AS TEXT) (at offset 18)"},
	{name: "char without an argument", src: "select char() from t", err: "s4ql: not supported: char without an argument; write '' (at offset 12)"},
	{name: "length of a star", src: "select length(*) from t", err: "s4ql: not supported: * as an argument (at offset 14)"},
	{name: "length of distinct", src: "select length(distinct v) from t", err: "s4ql: not supported: DISTINCT in a call; leave out DISTINCT (at offset 14)"},
	{name: "an argument in parentheses", src: "select length((v)) from t", err: "s4ql: not supported: parentheses (at offset 14)"},
	{name: "a subquery beside like in the on of a left join", src: "select t.k from t left join u on u.k = t.k and t.s like (select p.s from u as p where p.k = t.k)", err: "s4ql: not supported: subquery in the ON of a LEFT JOIN in a form that does not run there; no rewrite as one statement is known, so select the rows of each table in a statement of its own, in the same transaction, run the subquery for each pair of them with their values as arguments, and join them in the application (at offset 56)"},
	{name: "a subquery as an operand in the on of a left join", src: "select t.k from t left join u on u.k = t.k and t.k = (select max(p.k) from u as p) + 1", err: "s4ql: not supported: subquery in the ON of a LEFT JOIN in a form that does not run there; no rewrite as one statement is known, so select the rows of each table in a statement of its own, in the same transaction, run the subquery for each pair of them with their values as arguments, and join them in the application (at offset 53)"},
	{name: "a subquery in a subquery in the on of a left join", src: "select t.k from t left join u on u.k = t.k and exists (select 1 from u as p where p.k = (select max(q.k) from u as q))", err: "s4ql: not supported: subquery in the ON of a LEFT JOIN in a form that does not run there; no rewrite as one statement is known, so select the rows of each table in a statement of its own, in the same transaction, run the subquery for each pair of them with their values as arguments, and join them in the application (at offset 88)"},
	{name: "a correlated subquery with a join in the on of a left join", src: "select t.k from t left join u on u.k = t.k and t.k = (select max(p.k) from u as p join u as q on q.k = p.k where p.k = t.k)", err: "s4ql: not supported: subquery in the ON of a LEFT JOIN in a form that does not run there; no rewrite as one statement is known, so select the rows of each table in a statement of its own, in the same transaction, run the subquery for each pair of them with their values as arguments, and join them in the application (at offset 82)"},
	{name: "a subquery as an operand in DO UPDATE SET", src: "insert into t values (1) on conflict (k) do update set v = (select max(k) from u) + 1", err: "s4ql: not supported: subquery in an expression in DO UPDATE; write one INSERT for each row, and before each, in the same transaction, run the subquery as a statement of its own, with the values of its row for the columns of excluded and those of the row that it meets, read by its key, for the columns of the table, as arguments, and write a ? for its value, NULL if it gives no row (at offset 59)"},
	{name: "a subquery in the order by of a select distinct", src: "select distinct v from t order by (select max(k) from u where u.v = t.k)", err: "s4ql: not supported: subquery in ORDER BY of a SELECT DISTINCT; leave out the term, or, if the subquery names a column of the statement, select without LIMIT, run it for each row with the values of the row as arguments, and sort and limit the rows in the application (at offset 34)"},
	{name: "a subquery in the order by of a union", src: "select v from t union select v from u order by (select max(k) from u)", err: "s4ql: not supported: subquery in ORDER BY; leave out the term, or, if the subquery names a column of the statement, select it with an alias, and order by the alias (at offset 47)"},
	{name: "exists in a case in SET", src: "update t set v = case when exists (select k from u) then 1 end", err: "s4ql: not supported: EXISTS in an expression; select the primary keys first, with EXISTS (...) as a result column, in the same transaction, compute in the application, and write the rows by their keys (at offset 27)"},
	{name: "a subquery in a function in HAVING", src: "select v from t group by v having coalesce((select max(k) from u), 0) > 1", err: "s4ql: not supported: subquery in an expression in HAVING; select the groups first, without this condition, any window function, and any LIMIT, run the subquery for each of them in the same transaction, with the values that it names as arguments, and test the condition in the application (at offset 43)"},
	{name: "a subquery in length", src: "select length((select 1)) from t", err: "s4ql: not supported: subquery in an expression; select it alone, with an alias, in a subquery in FROM, and compute with the alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT v + 1 FROM (SELECT (SELECT ...) AS v FROM ...) AS x (at offset 14)"},
	{name: "a condition in typeof", src: "select typeof(v = 1) from t", err: "s4ql: not supported: condition as a value of CASE or a function; write CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END (at offset 14)"},
	{name: "a length in a concatenation", src: "select 'a' || length(v) from t", err: "s4ql: not supported: number in a concatenation (at offset 14)"},
	{name: "a substr in arithmetic", src: "select 1 + substr(v, 1) from t", err: "s4ql: not supported: text in arithmetic (at offset 11)"},
	{name: "a cast to a blob in arithmetic", src: "select 1 + cast(v as blob) from t", err: "s4ql: not supported: blob in arithmetic (at offset 11)"},
	{name: "a substr of a blob in a concatenation", src: "select 'a' || substr(x'61', 1) from t", err: "s4ql: not supported: blob in a concatenation (at offset 14)"},
	{name: "a part of a part of a blob in upper", src: "select upper(substr(substr(x'c3a961', 2), 1)) from t", err: "s4ql: not supported: blob as an argument; write CAST(... AS TEXT) (at offset 13)"},
	{name: "julianday in char", src: "select char(julianday()) from t", err: "s4ql: not supported: real as an argument; write CAST(... AS INTEGER) (at offset 12)"},
	{name: "julianday as the start of substr", src: "select substr(v, julianday()) from t", err: "s4ql: not supported: real as an argument; write CAST(... AS INTEGER) (at offset 17)"},
	{name: "julianday as the digits of round", src: "select round(1.5, julianday()) from t", err: "s4ql: not supported: real as an argument; write CAST(... AS INTEGER) (at offset 18)"},
	{name: "julianday in a coalesce in char", src: "select char(coalesce(julianday(), 1)) from t", err: "s4ql: not supported: real as an argument; write CAST(... AS INTEGER) (at offset 21)"},
	{name: "a number in min in length", src: "select length(min(v, 1)) from t", err: "s4ql: not supported: number as an argument; write CAST(... AS TEXT) around the outermost min, max, or nullif in the argument (at offset 21)"},
	{name: "a blob in nullif in upper", src: "select upper(coalesce(nullif(x'61', x'62'), 'b')) from t", err: "s4ql: not supported: blob as an argument; write CAST(... AS TEXT) around the outermost min, max, or nullif in the argument (at offset 29)"},
	{name: "a text in max in char", src: "select char(max(v, 'a')) from t", err: "s4ql: not supported: text as an argument; write CAST(... AS INTEGER) around the outermost min, max, or nullif in the argument (at offset 19)"},
	{name: "a real in max in char", src: "select char(max(v, 1.5)) from t", err: "s4ql: not supported: real as an argument; write CAST(... AS INTEGER) around the outermost min, max, or nullif in the argument (at offset 19)"},
	{name: "a blob in max in char", src: "select char(max(v, x'01')) from t", err: "s4ql: not supported: blob as an argument; write CAST(... AS INTEGER) around the outermost min, max, or nullif in the argument (at offset 19)"},
	{name: "a text in max in abs", src: "select abs(max(v, '1')) from t", err: "s4ql: not supported: text as an argument; write CAST(... AS REAL) around the outermost min, max, or nullif in the argument (at offset 18)"},
	{name: "a blob in max in abs", src: "select abs(max(v, x'01')) from t", err: "s4ql: not supported: blob as an argument; write CAST(... AS REAL) around the outermost min, max, or nullif in the argument (at offset 18)"},
	{name: "a cast to numeric", src: "select cast(v as numeric) from t", err: "s4ql: not supported: type of CAST other than INTEGER, REAL, TEXT, and BLOB; write INTEGER for digits alone that fit 64 bits, or REAL (at offset 17)"},
	{name: "a cast to decimal(10, 2)", src: "select cast(v as decimal(10, 2)) from t", err: "s4ql: not supported: type of CAST other than INTEGER, REAL, TEXT, and BLOB; write INTEGER for digits alone that fit 64 bits, or REAL (at offset 17)"},
	{name: "a cast to varchar(10)", src: "select cast(v as varchar(10)) from t", err: "s4ql: not supported: type of CAST other than INTEGER, REAL, TEXT, and BLOB; write TEXT (at offset 17)"},
	{name: "a cast to clob", src: "select cast(v as clob) from t", err: "s4ql: not supported: type of CAST other than INTEGER, REAL, TEXT, and BLOB; write TEXT (at offset 17)"},
	{name: "a cast to bigint", src: "select cast(v as bigint) from t", err: "s4ql: not supported: type of CAST other than INTEGER, REAL, TEXT, and BLOB; write INTEGER (at offset 17)"},
	{name: "a cast to double precision", src: "select cast(v as double precision) from t", err: "s4ql: not supported: type of CAST other than INTEGER, REAL, TEXT, and BLOB; write REAL (at offset 17)"},
	{name: "a cast to longblob", src: "select cast(v as longblob) from t", err: "s4ql: not supported: type of CAST other than INTEGER, REAL, TEXT, and BLOB; write BLOB (at offset 17)"},
	{name: "a cast to charint", src: "select cast(v as charint) from t", err: "s4ql: not supported: type of CAST other than INTEGER, REAL, TEXT, and BLOB; write INTEGER (at offset 17)"},
	{name: "a cast to [integer]", src: "select cast(v as [integer]) from t", err: "s4ql: not supported: type of CAST other than INTEGER, REAL, TEXT, and BLOB; write INTEGER (at offset 17)"},
	{name: "a cast to no type", src: "select cast(v as ) from t", err: "s4ql: not supported: type of CAST other than INTEGER, REAL, TEXT, and BLOB; write INTEGER for digits alone that fit 64 bits, or REAL (at offset 17)"},
	{name: "a default of a real as the start of substr", src: "create table t (k int primary key, v text default (substr('a', 0.5 + 1))) strict, without rowid", err: "s4ql: not supported: real as an argument; write CAST(... AS INTEGER) (at offset 63)"},
	{name: "a default of instr of a text and a blob", src: "create table t (k int primary key, v int default (instr('a', x'61'))) strict, without rowid", err: "s4ql: not supported: text and a blob in a call of instr; write CAST(... AS TEXT) for the blob (at offset 50)"},
	{name: "a default of max of several types", src: "create table t (k int primary key, v real default (max(1, 1.5))) strict, without rowid", err: "s4ql: not supported: comparison of values of several types in a DEFAULT; write them with one type, such as 0.0 instead of 0 beside a real (at offset 51)"},
	{name: "a default of length of another type", src: "create table t (k int primary key, v text default (length('a'))) strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 50)"},
	{name: "another function in a CASE", src: "select case when v = 1 then sign(v) end from t", err: "s4ql: not supported: function that s4ql does not have; select the column and compute the value in the application (at offset 28)"},
	{name: "a number of coalesce in a concatenation", src: "select coalesce(v, 1) || 'a' from t", err: "s4ql: not supported: number in a concatenation (at offset 19)"},
	{name: "a text of a CASE in arithmetic", src: "select case when v = 1 then 'a' end + 1 from t", err: "s4ql: not supported: string in arithmetic (at offset 28)"},
	{name: "a text of a CASE in max in arithmetic", src: "select max(case when v = 1 then 'a' end) + 1 from t", err: "s4ql: not supported: text in arithmetic (at offset 7)"},
	{name: "a CASE in VALUES", src: "insert into t values (case when 1 = 1 then 1 end)",
		want: insertOf(49, nil, ex(ecase(stmt.ExprCase, 22, 48, ecmp(stmt.OpEqual, 32, 37, ev(stmt.Integer(1), 32, 33), ev(stmt.Integer(1), 36, 37)), ev(stmt.Integer(1), 43, 44)), 22, 48))},
	{name: "IN of a select in VALUES", src: "insert into t values (1 in (select k from u))", err: "s4ql: not supported: IN of a subquery in VALUES; compute the value in the application and pass it as a ? (at offset 22)"},
	{name: "IN of a select in the condition of a CASE in VALUES", src: "insert into t values (case when 1 in (select k from u) then 1 end)", err: "s4ql: not supported: IN of a subquery or a table in CASE or a function; run a SELECT of the values as a statement of its own, in the same transaction, and write them in the list (at offset 32)"},
	{name: "IN of a table in a coalesce in VALUES", src: "insert into t values (coalesce(1 in u, 2))", err: "s4ql: not supported: IN of a subquery or a table in CASE or a function; run a SELECT of the values as a statement of its own, in the same transaction, and write them in the list, with the test as CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END (at offset 31)"},
	{name: "a subquery in a coalesce in VALUES", src: "insert into t values (coalesce((select 1), 2))", err: "s4ql: not supported: subquery in CASE or a function; run it on its own, in the same transaction, and pass its value as a ? (at offset 31)"},
	{name: "OR in parentheses in a CASE in VALUES", src: "insert into t values (case when 1 = 2 and (1 = 2 or 1 = 1) then 1 end)", err: "s4ql: not supported: OR in a condition of CASE or iif; write a WHEN for each side, with the same THEN (at offset 42)"},
	{name: "a coalesce in VALUES", src: "insert into t values (coalesce(1, 2))",
		want: insertOf(37, nil, ex(echoose(stmt.FuncCoalesce, 22, 36, ev(stmt.Integer(1), 31, 32), ev(stmt.Integer(2), 34, 35)), 22, 36))},
	{name: "a CASE in RETURNING", src: "delete from t returning case when v = 1 then 1 end",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 50}, Table: name("t", "t", 12), Returning: retOf(14, 50, []stmt.ResultColumn{{Value: ex(ecase(stmt.ExprCase, 24, 50, ecmp(stmt.OpEqual, 34, 39, ec("v", 34), ev(stmt.Integer(1), 38, 39)), ev(stmt.Integer(1), 45, 46)), 24, 50), Text: "case when v = 1 then 1 end"}})}},
	{name: "a subquery in a coalesce in RETURNING", src: "delete from t returning coalesce(v, (select 1))", err: "s4ql: not supported: subquery in RETURNING; return each column of the changed row that it names, and run it as a SELECT of its own after the statement, in the same transaction, with those values as arguments; where it reads the table that the statement changes, change one row with each statement, since SQLite runs it after the change of each row (at offset 36)"},
	{name: "a CASE in LIMIT", src: "select * from t limit case when 1 = 1 then 1 end", err: "s4ql: not supported: LIMIT of an expression (at offset 22)"},
	{name: "a default of a comparison of several types", src: "create table t (k int primary key, v int default (nullif(1, 1.5))) strict, without rowid", err: "s4ql: not supported: comparison of values of several types in a DEFAULT; write them with one type, such as 0.0 instead of 0 beside a real (at offset 50)"},
	{name: "a default of a CASE of several types with its operand", src: "create table t (k int primary key, v int default (case 1 when 1.0 then 1 end)) strict, without rowid", err: "s4ql: not supported: comparison of values of several types in a DEFAULT; write them with one type, such as 0.0 instead of 0 beside a real (at offset 50)"},
	{name: "a default of a condition of several types", src: "create table t (k int primary key, v int default (case when 1 = 'a' then 1 end)) strict, without rowid", err: "s4ql: not supported: comparison of values of several types in a DEFAULT; write them with one type, such as 0.0 instead of 0 beside a real (at offset 60)"},
	{name: "a default of IN of several types", src: "create table t (k int primary key, v int default (iif(1 in (1, 2.0), 1, 2))) strict, without rowid", err: "s4ql: not supported: comparison of values of several types in a DEFAULT; write them with one type, such as 0.0 instead of 0 beside a real (at offset 54)"},
	{name: "a default of a CASE of another type", src: "create table t (k int primary key, v int default (case when 1 = 1 then 'a' end)) strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 49)"},
	{name: "a default of a CASE of several types", src: "create table t (k int primary key, v int default (case when 1 = 1 then 1 else 1.5 end)) strict, without rowid", err: "s4ql: not supported: DEFAULT of values of several types; write every one with the type of the column, such as 0.0 instead of 0 for a REAL column (at offset 49)"},
	{name: "case in where", src: "select * from t where v = case when 1 then 1 end", err: "s4ql: not supported: condition of CASE or iif without a comparison; write <> 0 after an integer, or <> 0.0 after a real (at offset 36)"},
	{name: "an in with a parameter after and", src: "select * from t where v = 1 and w in (select v from u where v = ?)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 66}, Table: name("t", "t", 14), Where: []stmt.Condition{
			cond(name("v", "v", 22), stmt.OpEqual, lit(stmt.Integer(1), 26, 27)), condSet(name("w", "w", 32), stmt.OpIn, 1, 37, 66)},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 38, End: 65}, Set: true, Table: name("u", "u", 52), Columns: []stmt.Name{name("v", "v", 45)},
				Where: []stmt.Condition{cond(name("v", "v", 60), stmt.OpEqual, param(1, 64))}}}}},
	{name: "a comma between conditions", src: "select * from t where v = 1, w = 2", err: `near ",": syntax error`},
	{name: "and at the end", src: "select * from t where v = 1 and", err: "incomplete input"},
	{name: "two operators", src: "select * from t where v == == 1", err: `near "==": syntax error`},
	{name: "a join before where", src: "select * from t, u where v = 1", err: "s4ql: not supported: comma join (at offset 15)"},
	{name: "indexed by before where", src: "select * from t indexed by i where v = 1", err: "s4ql: not supported: INDEXED BY (at offset 16)"},
	{name: "a where in a subquery in FROM", src: "select * from (select * from u where v = 1)", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 43},
		Body: &stmt.Body{Select: &stmt.Select{Span: stmt.Span{Start: 15, End: 42}, Table: name("u", "u", 29), Where: []stmt.Condition{{Column: name("v", "v", 37), Operator: stmt.OpEqual, Value: lit(stmt.Integer(1), 41, 42)}}}}}},
	{name: "a where in create table as", src: "create table t as select * from u where v = 1", err: "s4ql: not supported: CREATE TABLE AS (at offset 15)"},

	// Slice 8: UPDATE and DELETE.
	{name: "update, as the roadmap writes it", src: "update t1 set v2 = 'b', v3 = 2.5 where v1 = 1",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 45}, Table: name("t1", "t1", 7),
			Set:   []stmt.Assignment{set(name("v2", "v2", 14), lit(stmt.Text("b"), 19, 22)), set(name("v3", "v3", 24), lit(stmt.Real(2.5), 29, 32))},
			Where: []stmt.Condition{cond(name("v1", "v1", 39), stmt.OpEqual, lit(stmt.Integer(1), 44, 45))}}},
	{name: "update of null without where, as the roadmap writes it", src: "update t1 set v2 = null",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 23}, Table: name("t1", "t1", 7), Set: []stmt.Assignment{set(name("v2", "v2", 14), lit(stmt.Null{}, 19, 23))}}},
	{name: "delete, as the roadmap writes it", src: "delete from t1 where v1 >= 10",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 29}, Table: name("t1", "t1", 12), Where: []stmt.Condition{cond(name("v1", "v1", 21), stmt.OpGreaterOrEqual, lit(stmt.Integer(10), 27, 29))}}},
	{name: "delete without where, as the roadmap writes it", src: "delete from t1",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 14}, Table: name("t1", "t1", 12)}},
	{name: "update with parameters, as the roadmap writes it", src: "update t1 set v2 = ? where v1 = ?",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 33}, Table: name("t1", "t1", 7), Set: []stmt.Assignment{set(name("v2", "v2", 14), param(1, 19))},
			Where: []stmt.Condition{cond(name("v1", "v1", 27), stmt.OpEqual, param(2, 32))}}},
	{name: "parameters of an update, numbered in the order of the text, those of set first", src: "update t set a = ?, b = 1, c = ? where d = ? and e is null and f < ?",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 68}, Table: name("t", "t", 7),
			Set: []stmt.Assignment{set(name("a", "a", 13), param(1, 17)), set(name("b", "b", 20), lit(stmt.Integer(1), 24, 25)), set(name("c", "c", 27), param(2, 31))},
			Where: []stmt.Condition{cond(name("d", "d", 39), stmt.OpEqual, param(3, 43)), cond(name("e", "e", 49), stmt.OpIsNull, stmt.Term{}),
				cond(name("f", "f", 63), stmt.OpLess, param(4, 67))}}},
	{name: "update with keywords in upper case and a semicolon", src: "UPDATE T SET V = X'01' WHERE V IS NOT NULL;",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 43}, Table: name("T", "T", 7), Set: []stmt.Assignment{set(name("V", "V", 13), lit(stmt.Blob{1}, 17, 22))},
			Where: []stmt.Condition{cond(name("V", "V", 29), stmt.OpIsNotNull, stmt.Term{})}}},
	{name: "delete with parameters", src: "delete from t where a = ? and b <> ?",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 36}, Table: name("t", "t", 12),
			Where: []stmt.Condition{cond(name("a", "a", 20), stmt.OpEqual, param(1, 24)), cond(name("b", "b", 30), stmt.OpNotEqual, param(2, 35))}}},
	{name: "update with literals of every form", src: "update t set a = -1, b = - 7, c = .5e1, d = 9223372036854775807, e = -9223372036854775808, f = ''''",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 99}, Table: name("t", "t", 7), Set: []stmt.Assignment{
			set(name("a", "a", 13), lit(stmt.Integer(-1), 17, 19)), set(name("b", "b", 21), lit(stmt.Integer(-7), 25, 28)),
			set(name("c", "c", 30), lit(stmt.Real(5), 34, 38)), set(name("d", "d", 40), lit(stmt.Integer(math.MaxInt64), 44, 63)),
			set(name("e", "e", 65), lit(stmt.Integer(math.MinInt64), 69, 89)), set(name("f", "f", 91), lit(stmt.Text("'"), 95, 99))}}},
	{name: "update with comments in every gap", src: "/*a*/update/*b*/t/*c*/set/*d*/v/*e*/=/*f*/1/*g*/,--h\nw=2/*i*/where/*j*/v=1/*k*/;--l",
		want: &stmt.Update{Span: stmt.Span{Start: 5, End: 80}, Table: name("t", "t", 16),
			Set:   []stmt.Assignment{set(name("v", "v", 30), lit(stmt.Integer(1), 42, 43)), set(name("w", "w", 53), lit(stmt.Integer(2), 55, 56))},
			Where: []stmt.Condition{cond(name("v", "v", 71), stmt.OpEqual, lit(stmt.Integer(1), 73, 74))}}},
	{name: "delete with comments in every gap", src: "delete/**/from/**/t/**/where/**/v/**/is/**/null--x",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 47}, Table: name("t", "t", 18), Where: []stmt.Condition{cond(name("v", "v", 32), stmt.OpIsNull, stmt.Term{})}}},
	{name: "update of a table and columns named by keywords", src: "update abort set key = 1 where abort = 1",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 40}, Table: name("abort", "abort", 7), Set: []stmt.Assignment{set(name("key", "key", 17), lit(stmt.Integer(1), 23, 24))},
			Where: []stmt.Condition{cond(name("abort", "abort", 31), stmt.OpEqual, lit(stmt.Integer(1), 39, 40))}}},
	{name: "delete of a table named by a keyword", src: "delete from abort where key = 1",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 31}, Table: name("abort", "abort", 12), Where: []stmt.Condition{cond(name("key", "key", 24), stmt.OpEqual, lit(stmt.Integer(1), 30, 31))}}},
	{name: "update with names in double quotes", src: `update "a b" set "x""y" = 1 where "x""y" = 2`,
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 44}, Table: name(`"a b"`, "a b", 7), Set: []stmt.Assignment{set(name(`"x""y"`, `x"y`, 17), lit(stmt.Integer(1), 26, 27))},
			Where: []stmt.Condition{cond(name(`"x""y"`, `x"y`, 34), stmt.OpEqual, lit(stmt.Integer(2), 43, 44))}}},
	{name: "update of the column of its where", src: "update t set v = 1 where v = 2",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 30}, Table: name("t", "t", 7), Set: []stmt.Assignment{set(name("v", "v", 13), lit(stmt.Integer(1), 17, 18))},
			Where: []stmt.Condition{cond(name("v", "v", 25), stmt.OpEqual, lit(stmt.Integer(2), 29, 30))}}},
	{name: "update of columns named rowid, oid, and _rowid_", src: "update t set rowid = 1, oid = 2, _rowid_ = 3",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 44}, Table: name("t", "t", 7), Set: []stmt.Assignment{
			set(name("rowid", "rowid", 13), lit(stmt.Integer(1), 21, 22)), set(name("oid", "oid", 24), lit(stmt.Integer(2), 30, 31)),
			set(name("_rowid_", "_rowid_", 33), lit(stmt.Integer(3), 43, 44))}}},
	{name: "update of a column named true", src: "update t set true = 1",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 21}, Table: name("t", "t", 7), Set: []stmt.Assignment{set(name("true", "true", 13), lit(stmt.Integer(1), 20, 21))}}},
	{name: "update after empty statements", src: ";; update t set v = 1;",
		want: &stmt.Update{Span: stmt.Span{Start: 3, End: 22}, Table: name("t", "t", 10), Set: []stmt.Assignment{set(name("v", "v", 16), lit(stmt.Integer(1), 20, 21))}}},
	{name: "delete with a comparison with null", src: "delete from t where v = null and w is not null",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 46}, Table: name("t", "t", 12),
			Where: []stmt.Condition{cond(name("v", "v", 20), stmt.OpEqual, lit(stmt.Null{}, 24, 28)), cond(name("w", "w", 33), stmt.OpIsNotNull, stmt.Term{})}}},
	{name: "an assignment with ==, which SQLite reads as =", src: "update t set v == 1",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 19}, Table: name("t", "t", 7), Set: []stmt.Assignment{set(name("v", "v", 13), lit(stmt.Integer(1), 18, 19))}}},
	{name: "an assignment with <>", src: "update t set v <> 1", err: `near "<>": syntax error`},
	{name: "an assignment of default", src: "update t set v = default", err: `near "default": syntax error`},
	{name: "a column twice in set", src: "update t set v = 1, v = 2", err: "s4ql: not supported: column named twice (at offset 20)"},
	{name: "a column twice in set, in another case", src: "update t set v = 1, w = 2, V = 3", err: "s4ql: not supported: column named twice (at offset 27)"},
	{name: "a column twice in set, once in double quotes", src: `update t set "v" = 1, v = 2`, err: "s4ql: not supported: column named twice (at offset 22)"},
	{name: "a value in parentheses in set", src: "update t set v = (1)", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 17)"},
	{name: "a function in set", src: "update t set v = sign(1)", err: "s4ql: not supported: function that s4ql does not have; compute the value in the application and pass it as a ? (at offset 17)"},
	{name: "a subquery in set", src: "update t set v = (select 1)", err: "s4ql: not supported: result column other than a column or *; write the value in place of the subquery (at offset 25)"},
	{name: "a plus sign in set", src: "update t set v = +1", err: "s4ql: not supported: + sign (at offset 17)"},
	{name: "true in set", src: "update t set v = true", err: "s4ql: not supported: TRUE or FALSE (at offset 17)"},
	{name: "a hex literal in set", src: "update t set v = 0x10", err: "s4ql: not supported: hex literal (at offset 17)"},
	{name: "an infinite real in set", src: "update t set v = -1e999", err: "s4ql: not supported: infinite real number (at offset 18)"},
	{name: "null after a sign in set", src: "update t set v = -null", err: "s4ql: not supported: NULL after a sign (at offset 18)"},
	{name: "update from", src: "update t set v = 1 from u", err: "s4ql: not supported: FROM clause (at offset 19)"},
	{name: "update from with a column of the other table", src: "update t set v = u.v from u where t.w = u.w", err: "s4ql: not supported: column with the name of a table (at offset 17)"},
	{name: "update from with a literal and where", src: "update t set v = 1 from u where w = 1", err: "s4ql: not supported: FROM clause (at offset 19)"},
	{name: "set of a list of columns", src: "update t set (v, w) = (1, 2)", err: "s4ql: not supported: SET of a list of columns (at offset 13)"},
	{name: "set of a list of one column", src: "update t set (v) = 1", err: "s4ql: not supported: SET of a list of columns (at offset 13)"},
	{name: "set of a list of columns after a column", src: "update t set v = 1, (w, x) = (2, 3)", err: "s4ql: not supported: SET of a list of columns (at offset 20)"},
	{name: "update or replace", src: "update or replace t set v = 1", err: "s4ql: not supported: UPDATE OR (at offset 7)"},
	{name: "update or ignore", src: "update or ignore t set v = 1", err: "s4ql: not supported: UPDATE OR (at offset 7)"},
	{name: "update or rollback", src: "update or rollback t set v = 1", err: "s4ql: not supported: UPDATE OR (at offset 7)"},
	{name: "update or abort", src: "update or abort t set v = 1", err: "s4ql: not supported: UPDATE OR (at offset 7)"},
	{name: "update or fail", src: "update or fail t set v = 1", err: "s4ql: not supported: UPDATE OR (at offset 7)"},
	{name: "an alias in an update", src: "update t as u set v = 1", err: "s4ql: not supported: alias (at offset 9)"},
	{name: "an alias in a delete", src: "delete from t as u where u.v = 1", err: "s4ql: not supported: alias (at offset 14)"},
	{name: "indexed by in an update", src: "update t indexed by i set v = 1", err: "s4ql: not supported: INDEXED BY (at offset 9)"},
	{name: "not indexed in an update", src: "update t not indexed set v = 1", err: "s4ql: not supported: NOT INDEXED (at offset 9)"},
	{name: "indexed by in a delete", src: "delete from t indexed by i where v = 1", err: "s4ql: not supported: INDEXED BY (at offset 14)"},
	{name: "not indexed in a delete", src: "delete from t not indexed where v = 1", err: "s4ql: not supported: NOT INDEXED (at offset 14)"},
	{name: "with before an update", src: "with x as (select 1) update t set v = 1", err: "s4ql: not supported: WITH clause; run its SELECT as a statement of its own and give what it reads as arguments (at offset 0)"},
	{name: "with before a delete", src: "with x as (select 1) delete from t", err: "s4ql: not supported: WITH clause; run its SELECT as a statement of its own and give what it reads as arguments (at offset 0)"},
	{name: "explain update", src: "explain update t set v = 1", err: "s4ql: not supported: EXPLAIN (at offset 0)"},
	{name: "explain delete", src: "explain query plan delete from t", err: "s4ql: not supported: EXPLAIN QUERY PLAN (at offset 0)"},
	{name: "a schema in an update", src: "update main.t set v = 1", err: "s4ql: not supported: schema name (at offset 7)"},
	{name: "a schema in a delete", src: "delete from main.t", err: "s4ql: not supported: schema name (at offset 12)"},
	{name: "the temp schema in a delete", src: "delete from temp.t where v = 1", err: "s4ql: not supported: schema name (at offset 12)"},
	{name: "a column in brackets in set", src: "update t set [v] = 1", err: "s4ql: not supported: name in brackets (at offset 13)"},
	{name: "a column in backticks in set", src: "update t set `v` = 1", err: "s4ql: not supported: name in backticks (at offset 13)"},
	{name: "a single-quoted column in set", src: "update t set 'v' = 1", err: "s4ql: not supported: single-quoted name (at offset 13)"},
	{name: "an empty column name in set", src: `update t set "" = 1`, err: "s4ql: not supported: empty name (at offset 13)"},
	{name: "an empty table name in an update", src: `update "" set v = 1`, err: "s4ql: not supported: empty name (at offset 7)"},
	{name: "a table in brackets in a delete", src: "delete from [t]", err: "s4ql: not supported: name in brackets (at offset 12)"},
	{name: "a reserved table in an update", src: "update sqlite_schema set v = 1", err: "s4ql: not supported: reserved table name (at offset 7)"},
	{name: "a reserved table in a delete", src: "delete from S4QL_x", err: "s4ql: not supported: reserved table name (at offset 12)"},
	{name: "a virtual table of SQLite in a delete", src: "delete from json_each", err: "s4ql: not supported: name of a virtual table of SQLite (at offset 12)"},
	{name: "in in the where of an update", src: "update t set v = 1 where v = 1 and w in (1)",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 43}, Table: name("t", "t", 7), Set: []stmt.Assignment{set(name("v", "v", 13), lit(stmt.Integer(1), 17, 18))},
			Where: []stmt.Condition{cond(name("v", "v", 25), stmt.OpEqual, lit(stmt.Integer(1), 29, 30)), condIn(name("w", "w", 35), stmt.OpIn, lit(stmt.Integer(1), 41, 42))}}},
	{name: "a column with its table in the where of a delete", src: "delete from t where t.v = 1", err: "s4ql: not supported: column with the name of a table; write the name of the column alone (at offset 20)"},
	{name: "a numbered parameter in the where of an update", src: "update t set v = ? where w = ?2", err: "s4ql: not supported: parameters of two kinds, ? and ?2; write every parameter of the statement as one kind, ?, ?1, :name, @name, or $name (at offset 29)"},
	{name: "a second statement after an update", src: "update t set v = 1; select 1", err: "s4ql: not supported: second statement (at offset 20)"},
	{name: "a second statement after a delete", src: "delete from t;delete from t", err: "s4ql: not supported: second statement (at offset 14)"},
	{name: "limit on an update", src: "update t set v = 1 limit 1", err: `near "limit": syntax error`},
	{name: "order by on an update", src: "update t set v = 1 where v = 1 order by v", err: `near "order": syntax error`},
	{name: "limit on a delete", src: "delete from t limit 1", err: `near "limit": syntax error`},
	{name: "order by and limit on a delete", src: "delete from t where v = 1 order by v limit 1", err: `near "order": syntax error`},
	{name: "update with where and nothing after it", src: "update t set v = 1 where", err: "incomplete input"},
	{name: "update with where and a semicolon after it", src: "update t set v = 1 where;", err: `near ";": syntax error`},
	{name: "delete with where and nothing after it", src: "delete from t where", err: "incomplete input"},
	{name: "delete with and at the end", src: "delete from t where v = 1 and", err: "incomplete input"},
	{name: "update without set", src: "update t", err: "incomplete input"},
	{name: "update with set and no assignment", src: "update t set;", err: `near ";": syntax error`},
	{name: "update with an assignment without a value", src: "update t set v = ;", err: `near ";": syntax error`},
	{name: "update with a comma at the end of set", src: "update t set v = 1, where v = 1", err: `near "where": syntax error`},
	{name: "update of a column with its table", src: "update t set t.v = 1", err: `near ".": syntax error`},
	{name: "delete without from", src: "delete t", err: `near "t": syntax error`},
	{name: "delete of two tables", src: "delete from t, u", err: `near ",": syntax error`},

	// ALTER TABLE.
	{name: "add column, as the roadmap writes it", src: "alter table t add column c int",
		want: &stmt.AddColumn{Span: stmt.Span{Start: 0, End: 30}, Table: name("t", "t", 12), Column: column("c", "c", 25, stmt.TypeInt, false, false), SQL: "c int"}},
	{name: "add column with a default and NOT NULL, in upper case, and a semicolon", src: "ALTER TABLE T ADD COLUMN C INT DEFAULT 5 NOT NULL;",
		want: &stmt.AddColumn{Span: stmt.Span{Start: 0, End: 50}, Table: name("T", "T", 12), Column: withDefault(column("C", "C", 25, stmt.TypeInt, false, true), stmt.Integer(5), 39, 40), SQL: "C INT DEFAULT 5 NOT NULL"}},
	{name: "add column without COLUMN, of names in double quotes, after empty statements and before a comment", src: ` ;; alter table "a""b" add "c d" text; -- x`,
		want: &stmt.AddColumn{Span: stmt.Span{Start: 4, End: 38}, Table: name(`"a""b"`, `a"b`, 16), Column: column(`"c d"`, "c d", 27, stmt.TypeText, false, false), SQL: `"c d" text`}},
	{name: "add column of the name column", src: "alter table t add column column int",
		want: &stmt.AddColumn{Span: stmt.Span{Start: 0, End: 35}, Table: name("t", "t", 12), Column: column("column", "column", 25, stmt.TypeInt, false, false), SQL: "column int"}},
	{name: "add column of a primary key, which SQLite refuses once it has found the table", src: "alter table t add c int primary key",
		want: &stmt.AddColumn{Span: stmt.Span{Start: 0, End: 35}, Table: name("t", "t", 12), Column: column("c", "c", 18, stmt.TypeInt, true, false), SQL: "c int primary key"}},
	{name: "add column with a closed comment before the semicolon", src: "alter table t add c int -- a\n/* b */;",
		want: &stmt.AddColumn{Span: stmt.Span{Start: 0, End: 37}, Table: name("t", "t", 12), Column: column("c", "c", 18, stmt.TypeInt, false, false), SQL: "c int -- a\n/* b */"}},
	{name: "add column that ends in a line comment", src: "alter table t add c int -- why", err: "s4ql: not supported: comment at the end of ALTER TABLE ADD COLUMN; put it after a semicolon (at offset 24)"},
	{name: "add column that ends in a line comment before a semicolon on the next line", src: "alter table t add c int -- why\n ;", err: "s4ql: not supported: comment at the end of ALTER TABLE ADD COLUMN; put it after a semicolon (at offset 24)"},
	{name: "add column that ends in an open comment", src: "alter table t add c int /* why", err: "s4ql: not supported: comment at the end of ALTER TABLE ADD COLUMN; put it after a semicolon (at offset 24)"},
	{name: "add column that ends in the three-byte comment /*;", src: "alter table t add c int /*;", err: "s4ql: not supported: comment at the end of ALTER TABLE ADD COLUMN; put it after a semicolon (at offset 24)"},
	{name: "add column that is unique", src: "alter table t add c int not null unique default 1", err: "s4ql: not supported: UNIQUE on an added column; add the column without it, without NOT NULL, and without a default, and then write CREATE UNIQUE INDEX on it (at offset 33)"},
	{name: "add column with CONSTRAINT", src: "alter table t add c int constraint n unique", err: "s4ql: not supported: UNIQUE on an added column; add the column without it, without NOT NULL, and without a default, and then write CREATE UNIQUE INDEX on it (at offset 24)"},
	{name: "add column with IF NOT EXISTS, which SQLite does not have", src: "alter table t add column if not exists c int", err: "near \"exists\": syntax error"},
	{name: "add column of two columns", src: "alter table t add c int, add d int", err: "near \",\": syntax error"},
	{name: "add column of a table in main", src: "alter table main.t add c int", err: "s4ql: not supported: schema name (at offset 12)"},
	{name: "explain add column", src: "explain alter table t add c int", err: "s4ql: not supported: EXPLAIN (at offset 0)"},
	{name: "rename a table", src: " alter table t rename to u;",
		want: &stmt.RenameTable{Span: stmt.Span{Start: 1, End: 27}, Table: name("t", "t", 13), New: name("u", "u", 25)}},
	{name: "rename a table to a name in double quotes, in upper case", src: `ALTER TABLE "a b" RENAME TO "a""b"`,
		want: &stmt.RenameTable{Span: stmt.Span{Start: 0, End: 34}, Table: name(`"a b"`, "a b", 12), New: name(`"a""b"`, `a"b`, 28)}},
	{name: "rename a column", src: "alter table t rename column a to b",
		want: &stmt.RenameColumn{Span: stmt.Span{Start: 0, End: 34}, Table: name("t", "t", 12), Column: name("a", "a", 28), New: name("b", "b", 33)}},
	{name: "rename a column without COLUMN, of names in double quotes", src: `alter table t rename "to" to "select"`,
		want: &stmt.RenameColumn{Span: stmt.Span{Start: 0, End: 37}, Table: name("t", "t", 12), Column: name(`"to"`, "to", 21), New: name(`"select"`, "select", 29)}},
	{name: "rename a column named column", src: "alter table t rename column column to rename",
		want: &stmt.RenameColumn{Span: stmt.Span{Start: 0, End: 44}, Table: name("t", "t", 12), Column: name("column", "column", 28), New: name("rename", "rename", 38)}},
	{name: "rename a column to a keyword without quotes", src: "alter table t rename a to select", err: `near "select": syntax error`},
	{name: "rename a table with a schema on the new name", src: "alter table t rename to main.u", err: `near ".": syntax error`},
	{name: "rename a table and a column at once", src: "alter table t rename to u, rename a to b", err: `near ",": syntax error`},
	{name: "rename with IF EXISTS, which SQLite does not have", src: "alter table if exists t rename to u", err: `near "exists": syntax error`},
	{name: "rename a table of a schema", src: "alter table main.t rename to u", err: "s4ql: not supported: schema name (at offset 12)"},
	{name: "rename a table to a reserved name", src: "alter table t rename to sqlite_u", err: "s4ql: not supported: reserved table name (at offset 24)"},
	{name: "rename a table to a name that is reserved for s4ql", src: `alter table t rename to "S4QL_u"`, err: "s4ql: not supported: reserved table name (at offset 24)"},
	{name: "rename a table to the name of a virtual table", src: "alter table t rename to json_each", err: "s4ql: not supported: name of a virtual table of SQLite (at offset 24)"},
	{name: "rename a table to an empty name", src: `alter table t rename to ""`, err: "s4ql: not supported: empty name (at offset 24)"},
	{name: "rename a table to a string", src: "alter table t rename to 'u'", err: "s4ql: not supported: single-quoted name (at offset 24)"},
	{name: "rename a column to a name in brackets", src: "alter table t rename a to [b]", err: "s4ql: not supported: name in brackets (at offset 26)"},
	{name: "rename a column to CAST without quotes", src: "alter table t rename a to cast", err: "s4ql: not supported: new name of a column that is a keyword; write it in double quotes (at offset 26)"},
	{name: "rename a column to CURRENT_TIME without quotes", src: "alter table t rename column a to Current_Time", err: "s4ql: not supported: new name of a column that is a keyword; write it in double quotes (at offset 33)"},
	{name: "rename a column to CURRENT_TIME in double quotes", src: `alter table t rename a to "current_time"`,
		want: &stmt.RenameColumn{Span: stmt.Span{Start: 0, End: 40}, Table: name("t", "t", 12), Column: name("a", "a", 21), New: name(`"current_time"`, "current_time", 26)}},
	{name: "rename a column named CAST without quotes", src: "alter table t rename cast to a",
		want: &stmt.RenameColumn{Span: stmt.Span{Start: 0, End: 30}, Table: name("t", "t", 12), Column: name("cast", "cast", 21), New: name("a", "a", 29)}},
	{name: "rename a column to an empty name", src: `alter table t rename a to ""`, err: "s4ql: not supported: empty name (at offset 26)"},
	{name: "explain a rename", src: "explain alter table t rename to u", err: "s4ql: not supported: EXPLAIN (at offset 0)"},
	{name: "drop column, as the roadmap writes it", src: "alter table t drop column a",
		want: &stmt.DropColumn{Span: stmt.Span{Start: 0, End: 27}, Table: name("t", "t", 12), Column: name("a", "a", 26)}},
	{name: "drop column without COLUMN, in upper case, and a semicolon", src: "ALTER TABLE T DROP A;",
		want: &stmt.DropColumn{Span: stmt.Span{Start: 0, End: 21}, Table: name("T", "T", 12), Column: name("A", "A", 19)}},
	{name: "drop column of names in double quotes, after empty statements and before a comment", src: ` ;; alter table "a""b" drop column "c d" -- x`,
		want: &stmt.DropColumn{Span: stmt.Span{Start: 4, End: 40}, Table: name(`"a""b"`, `a"b`, 16), Column: name(`"c d"`, "c d", 35)}},
	{name: "drop column of the name column", src: "alter table t drop column column",
		want: &stmt.DropColumn{Span: stmt.Span{Start: 0, End: 32}, Table: name("t", "t", 12), Column: name("column", "column", 26)}},
	{name: "drop column of a table in main", src: "alter table main.t drop a", err: "s4ql: not supported: schema name (at offset 12)"},
	{name: "drop column of a name in single quotes", src: "alter table t drop 'a'", err: "s4ql: not supported: single-quoted name (at offset 19)"},
	{name: "drop column of a name in brackets", src: "alter table t drop [a]", err: "s4ql: not supported: name in brackets (at offset 19)"},
	{name: "drop column of a table of SQLite", src: "alter table sqlite_schema drop a", err: "s4ql: not supported: reserved table name (at offset 12)"},
	{name: "drop column if exists, which SQLite does not have", src: "alter table t drop column if exists a", err: `near "exists": syntax error`},
	{name: "drop column cascade, which SQLite does not have", src: "alter table t drop column a cascade", err: `near "cascade": syntax error`},
	{name: "drop column of two columns", src: "alter table t drop a, drop b", err: `near ",": syntax error`},
	{name: "drop column of its table and its column", src: "alter table t drop t.a", err: `near ".": syntax error`},
	{name: "explain drop column", src: "explain alter table t drop a", err: "s4ql: not supported: EXPLAIN (at offset 0)"},
	{name: "set not null", src: "alter table t alter column a set not null", err: "s4ql: not supported: ALTER TABLE ALTER COLUMN SET NOT NULL; in one transaction, create a second table like it but without its foreign keys, copy the rows there with INSERT INTO ... SELECT, drop the table, create it with NOT NULL on the column, copy the rows back, drop the second table, and create its indexes again, and if a FOREIGN KEY of another table references this one, drop that table first and make it again last, in the same way (at offset 0)"},
	{name: "drop not null", src: "alter table t alter a drop not null", err: "s4ql: not supported: ALTER TABLE ALTER COLUMN DROP NOT NULL; in one transaction, create a second table like it but without its foreign keys, copy the rows there with INSERT INTO ... SELECT, drop the table, create it without NOT NULL on the column, copy the rows back, drop the second table, and create its indexes again, and if a FOREIGN KEY of another table references this one, drop that table first and make it again last, in the same way (at offset 0)"},
	{name: "add a check", src: "alter table t add constraint n check (a > 0)", err: "s4ql: not supported: ALTER TABLE ADD CHECK; check the values in the application, those of the rows that the table has and those of each later write (at offset 0)"},
	{name: "drop a constraint", src: "alter table t drop constraint n", err: "s4ql: not supported: ALTER TABLE DROP CONSTRAINT, since no table has a constraint with a name (at offset 0)"},

	// Slice 9: CREATE INDEX and DROP INDEX.
	{name: "create index, as the roadmap writes it", src: "create index i on t (a, b desc)",
		want: &stmt.CreateIndex{Span: stmt.Span{Start: 0, End: 31}, Index: name("i", "i", 13), Table: name("t", "t", 18),
			Columns: []stmt.IndexColumn{ixc(name("a", "a", 21), false), ixc(name("b", "b", 24), true)}}},
	{name: "drop index, as the roadmap writes it", src: "drop index i",
		want: &stmt.DropIndex{Span: stmt.Span{Start: 0, End: 12}, Index: name("i", "i", 11)}},
	{name: "create index with asc, desc, and neither, in upper case, and a semicolon", src: "CREATE INDEX I ON T (A ASC, B DESC, C);",
		want: &stmt.CreateIndex{Span: stmt.Span{Start: 0, End: 39}, Index: name("I", "I", 13), Table: name("T", "T", 18),
			Columns: []stmt.IndexColumn{ixc(name("A", "A", 21), false), ixc(name("B", "B", 28), true), ixc(name("C", "C", 36), false)}}},
	{name: "create index with comments in every gap", src: "/*a*/create/*b*/index/*c*/i/*d*/on/*e*/t/*f*/(/*g*/a/*h*/desc/*i*/,/*j*/b/*k*/)/*l*/;--m",
		want: &stmt.CreateIndex{Span: stmt.Span{Start: 5, End: 85}, Index: name("i", "i", 26), Table: name("t", "t", 39),
			Columns: []stmt.IndexColumn{ixc(name("a", "a", 51), true), ixc(name("b", "b", 72), false)}}},
	{name: "create index of an index, a table, and a column named by keywords", src: "create index abort on action (key)",
		want: &stmt.CreateIndex{Span: stmt.Span{Start: 0, End: 34}, Index: name("abort", "abort", 13), Table: name("action", "action", 22),
			Columns: []stmt.IndexColumn{ixc(name("key", "key", 30), false)}}},
	{name: "create index with names in double quotes", src: `create index "i""x" on "a b" ("x""y" desc)`,
		want: &stmt.CreateIndex{Span: stmt.Span{Start: 0, End: 42}, Index: name(`"i""x"`, `i"x`, 13), Table: name(`"a b"`, "a b", 23),
			Columns: []stmt.IndexColumn{ixc(name(`"x""y"`, `x"y`, 30), true)}}},
	{name: "create index of the name of its table, which SQLite refuses for the database", src: "create index t on t (a)",
		want: &stmt.CreateIndex{Span: stmt.Span{Start: 0, End: 23}, Index: name("t", "t", 13), Table: name("t", "t", 18),
			Columns: []stmt.IndexColumn{ixc(name("a", "a", 21), false)}}},
	{name: "create index of columns named rowid, oid, and _rowid_", src: "create index i on t (rowid, oid, _rowid_)",
		want: &stmt.CreateIndex{Span: stmt.Span{Start: 0, End: 41}, Index: name("i", "i", 13), Table: name("t", "t", 18),
			Columns: []stmt.IndexColumn{ixc(name("rowid", "rowid", 21), false), ixc(name("oid", "oid", 28), false), ixc(name("_rowid_", "_rowid_", 33), false)}}},
	{name: "create index of the name of a virtual table of SQLite", src: "create index json_each on t (a)",
		want: &stmt.CreateIndex{Span: stmt.Span{Start: 0, End: 31}, Index: name("json_each", "json_each", 13), Table: name("t", "t", 26),
			Columns: []stmt.IndexColumn{ixc(name("a", "a", 29), false)}}},
	{name: "create index ending in a block comment whose last byte is a semicolon, which SQLite drops from the kept text",
		src: "create index i on t (a)/*x;",
		want: &stmt.CreateIndex{Span: stmt.Span{Start: 0, End: 23}, Index: name("i", "i", 13), Table: name("t", "t", 18),
			Columns: []stmt.IndexColumn{ixc(name("a", "a", 21), false)}, SQL: "CREATE INDEX i on t (a)/*x"}},
	{name: "create index ending in a line comment whose last byte is a semicolon",
		src: "create index i on t (a)--;",
		want: &stmt.CreateIndex{Span: stmt.Span{Start: 0, End: 23}, Index: name("i", "i", 13), Table: name("t", "t", 18),
			Columns: []stmt.IndexColumn{ixc(name("a", "a", 21), false)}, SQL: "CREATE INDEX i on t (a)--"}},
	{name: "create index ending in a line comment holding /*;",
		src: "create index i on t (a)--/*;",
		want: &stmt.CreateIndex{Span: stmt.Span{Start: 0, End: 23}, Index: name("i", "i", 13), Table: name("t", "t", 18),
			Columns: []stmt.IndexColumn{ixc(name("a", "a", 21), false)}, SQL: "CREATE INDEX i on t (a)--/*"}},
	{name: "create index ending in /*; followed by a space, which keeps the semicolon",
		src: "create index i on t (a)/*; ",
		want: &stmt.CreateIndex{Span: stmt.Span{Start: 0, End: 23}, Index: name("i", "i", 13), Table: name("t", "t", 18),
			Columns: []stmt.IndexColumn{ixc(name("a", "a", 21), false)}, SQL: "CREATE INDEX i on t (a)/*; "}},
	{name: "create index ending in a closed comment and a semicolon token",
		src: "create index i on t (a)/**/;",
		want: &stmt.CreateIndex{Span: stmt.Span{Start: 0, End: 28}, Index: name("i", "i", 13), Table: name("t", "t", 18),
			Columns: []stmt.IndexColumn{ixc(name("a", "a", 21), false)}, SQL: "CREATE INDEX i on t (a)/**/"}},
	{name: "create index ending in the three-byte comment /*;, which SQLite drops the semicolon from and cannot read back",
		src: "create index i on t (a)/*;", err: "s4ql: not supported: comment /*; at the end of CREATE INDEX (at offset 23)"},
	{name: "create index ending in /*; after a space",
		src: "create index i on t (a) /*;", err: "s4ql: not supported: comment /*; at the end of CREATE INDEX (at offset 24)"},
	{name: "create index ending in /*; after a closed comment",
		src: "create index i on t (a)/**//*;", err: "s4ql: not supported: comment /*; at the end of CREATE INDEX (at offset 27)"},
	{name: "create index if not exists ending in /*;",
		src: "create index if not exists i on t (a)/*;", err: "s4ql: not supported: comment /*; at the end of CREATE INDEX (at offset 37)"},
	{name: "drop index of a name in double quotes after empty statements", src: ` ;; drop index "x""y";`,
		want: &stmt.DropIndex{Span: stmt.Span{Start: 4, End: 22}, Index: name(`"x""y"`, `x"y`, 15)}},
	{name: "drop index of a keyword with comments", src: "drop/**/index/*c*/abort",
		want: &stmt.DropIndex{Span: stmt.Span{Start: 0, End: 23}, Index: name("abort", "abort", 18)}},
	{name: "drop index of the name of a virtual table of SQLite", src: "drop index pragma_table_list",
		want: &stmt.DropIndex{Span: stmt.Span{Start: 0, End: 28}, Index: name("pragma_table_list", "pragma_table_list", 11)}},
	{name: "create unique index", src: "create unique index i on t (a)",
		want: &stmt.CreateIndex{Span: stmt.Span{Start: 0, End: 30}, Unique: true, Index: name("i", "i", 20), Table: name("t", "t", 25), Columns: []stmt.IndexColumn{ixc(name("a", "a", 28), false)}, SQL: "CREATE UNIQUE INDEX i on t (a)"}},
	{name: "create unique index of several columns with orders", src: "create unique index i on t (a desc, b asc);",
		want: &stmt.CreateIndex{Span: stmt.Span{Start: 0, End: 43}, Unique: true, Index: name("i", "i", 20), Table: name("t", "t", 25), Columns: []stmt.IndexColumn{ixc(name("a", "a", 28), true), ixc(name("b", "b", 36), false)}, SQL: "CREATE UNIQUE INDEX i on t (a desc, b asc)"}},
	{name: "a partial unique index", src: "create unique index i on t (a) where a > 0", err: "s4ql: not supported: partial UNIQUE INDEX; add a column that has the value where the WHERE holds and NULL elsewhere, and make the unique index on it, since NULLs are never equal (at offset 31)"},
	{name: "a unique index on an expression", src: "create unique index i on t (lower(a))", err: "s4ql: not supported: UNIQUE INDEX on an expression; store the value of the expression in a column of its own, and make the unique index on that (at offset 28)"},
	{name: "a unique index with a collation", src: "create unique index i on t (a collate nocase)", err: "s4ql: not supported: COLLATE in a UNIQUE INDEX; leave it out, and for one that ignores case store lower(?) in a column of its own, and make the unique index on that (at offset 28)"},
	{name: "create index of an index in main", src: "create index main.i on t (a)", err: "s4ql: not supported: schema name (at offset 13)"},
	{name: "create index of an index in temp, which SQLite refuses for a table that is not TEMP", src: "create index temp.i on t (a)", err: "s4ql: not supported: schema name (at offset 13)"},
	{name: "a partial index", src: "create index i on t (a) where a > 0", err: "s4ql: not supported: partial index (at offset 24)"},
	{name: "an index on a sum", src: "create index i on t (a + 1)", err: "s4ql: not supported: index on an expression (at offset 21)"},
	{name: "an index on a function", src: "create index i on t (lower(a))", err: "s4ql: not supported: index on an expression (at offset 21)"},
	{name: "an index on a negated column", src: "create index i on t (-a)", err: "s4ql: not supported: index on an expression (at offset 21)"},
	{name: "an index on null", src: "create index i on t (null)", err: "s4ql: not supported: index on an expression (at offset 21)"},
	{name: "an index on a number", src: "create index i on t (1)", err: "s4ql: not supported: index on an expression (at offset 21)"},
	{name: "an index on a parameter", src: "create index i on t (?)", err: "s4ql: not supported: index on an expression (at offset 21)"},
	{name: "an index on the current time", src: "create index i on t (current_time)", err: "s4ql: not supported: index on an expression (at offset 21)"},
	{name: "an index on a column in parentheses, which SQLite reads as the column", src: "create index i on t ((a))", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 21)"},
	{name: "an index with a collation", src: "create index i on t (a collate nocase)", err: "s4ql: not supported: COLLATE (at offset 21)"},
	{name: "an index on a single-quoted name, which SQLite reads as a name", src: "create index i on t ('a')", err: "s4ql: not supported: single-quoted name (at offset 21)"},
	{name: "an index on a name in brackets", src: "create index i on t ([a])", err: "s4ql: not supported: name in brackets (at offset 21)"},
	{name: "an index on a name in backticks", src: "create index i on t (`a`)", err: "s4ql: not supported: name in backticks (at offset 21)"},
	{name: "an index on an empty name", src: `create index i on t ("")`, err: "s4ql: not supported: empty name (at offset 21)"},
	{name: "an index of an empty name", src: `create index "" on t (a)`, err: "s4ql: not supported: empty name (at offset 13)"},
	{name: "an index on a column with its table", src: "create index i on t (t.a)", err: "s4ql: not supported: column with the name of a table (at offset 21)"},
	{name: "an index on a column with its schema and table", src: "create index i on t (main.t.a)", err: "s4ql: not supported: column with the name of a table (at offset 21)"},
	{name: "an index on true", src: "create index i on t (true)", err: "s4ql: not supported: TRUE or FALSE (at offset 21)"},
	{name: "an index on false after a column", src: "create index i on t (a, false)", err: "s4ql: not supported: TRUE or FALSE (at offset 24)"},
	{name: "an index on a column twice", src: "create index i on t (a, a)", err: "s4ql: not supported: column named twice (at offset 24)"},
	{name: "an index on a column twice, in another case and order", src: "create index i on t (a, b, A desc)", err: "s4ql: not supported: column named twice (at offset 27)"},
	{name: "an index on a column twice, once in double quotes", src: `create index i on t ("a", a)`, err: "s4ql: not supported: column named twice (at offset 26)"},
	{name: "an index on a column twice, once named by a keyword", src: `create index i on t (text desc, "Text")`, err: "s4ql: not supported: column named twice (at offset 32)"},
	{name: "an index with nulls first", src: "create index i on t (a nulls first)", err: "s4ql: not supported: NULLS FIRST or NULLS LAST (at offset 23)"},
	{name: "an index with desc and nulls last", src: "create index i on t (a desc nulls last)", err: "s4ql: not supported: NULLS FIRST or NULLS LAST (at offset 28)"},
	{name: "an index of a name that starts with sqlite_", src: "create index sqlite_i on t (a)", err: "s4ql: not supported: reserved index name (at offset 13)"},
	{name: "an index of a name that starts with s4ql_", src: "create index S4QL_i on t (a)", err: "s4ql: not supported: reserved index name (at offset 13)"},
	{name: "an index of the name of the index of a primary key", src: `create index "sqlite_autoindex_t_1" on t (a)`, err: "s4ql: not supported: reserved index name (at offset 13)"},
	{name: "an index on a reserved table", src: "create index i on sqlite_schema (a)", err: "s4ql: not supported: reserved table name (at offset 18)"},
	{name: "an index on a virtual table of SQLite", src: "create index i on json_each (a)", err: "s4ql: not supported: name of a virtual table of SQLite (at offset 18)"},
	{name: "an index on a table in brackets", src: "create index i on [t] (a)", err: "s4ql: not supported: name in brackets (at offset 18)"},
	{name: "an index on a single-quoted table", src: "create index i on 't' (a)", err: "s4ql: not supported: single-quoted name (at offset 18)"},
	{name: "an index of a single-quoted name", src: "create index 'i' on t (a)", err: "s4ql: not supported: single-quoted name (at offset 13)"},
	{name: "drop index of an index in main", src: "drop index main.i", err: "s4ql: not supported: schema name (at offset 11)"},
	{name: "drop index of an index in temp", src: "drop index temp.i", err: "s4ql: not supported: schema name (at offset 11)"},
	{name: "drop index of a schema before a reserved name", src: "drop index main.sqlite_autoindex_t_1", err: "s4ql: not supported: schema name (at offset 11)"},
	{name: "create index of a schema before a reserved name", src: "create index main.sqlite_i on t (a)", err: "s4ql: not supported: schema name (at offset 13)"},
	{name: "drop index of the index of a primary key", src: "drop index sqlite_autoindex_t_1",
		want: &stmt.DropIndex{Span: stmt.Span{Start: 0, End: 31}, Index: name("sqlite_autoindex_t_1", "sqlite_autoindex_t_1", 11)}},
	{name: "drop index of a name that starts with s4ql_", src: "drop index s4ql_x", err: "s4ql: not supported: reserved index name (at offset 11)"},
	{name: "drop index of an empty name", src: `drop index ""`, err: "s4ql: not supported: empty name (at offset 11)"},
	{name: "drop index of a name in brackets", src: "drop index [i]", err: "s4ql: not supported: name in brackets (at offset 11)"},
	{name: "drop index of a single-quoted name", src: "drop index 'i'", err: "s4ql: not supported: single-quoted name (at offset 11)"},
	{name: "reindex", src: "reindex", err: "s4ql: not supported: REINDEX (at offset 0)"},
	{name: "reindex of an index", src: "reindex i", err: "s4ql: not supported: REINDEX (at offset 0)"},
	{name: "analyze", src: "analyze", err: "s4ql: not supported: ANALYZE (at offset 0)"},
	{name: "analyze of a table", src: "analyze t", err: "s4ql: not supported: ANALYZE (at offset 0)"},
	{name: "explain create index", src: "explain create index i on t (a)", err: "s4ql: not supported: EXPLAIN (at offset 0)"},
	{name: "explain query plan create index", src: "explain query plan create index i on t (a)", err: "s4ql: not supported: EXPLAIN QUERY PLAN (at offset 0)"},
	{name: "explain drop index", src: "explain drop index i", err: "s4ql: not supported: EXPLAIN (at offset 0)"},
	{name: "explain query plan drop index", src: "explain query plan drop index i", err: "s4ql: not supported: EXPLAIN QUERY PLAN (at offset 0)"},
	{name: "a second statement after create index", src: "create index i on t (a); select 1", err: "s4ql: not supported: second statement (at offset 25)"},
	{name: "with before create index", src: "with c as (select 1) create index i on t (a)", err: `near "create": syntax error`},
	{name: "create index of no columns", src: "create index i on t ()", err: `near ")": syntax error`},
	{name: "create index on a table in main", src: "create index i on main.t (a)", err: `near ".": syntax error`},
	{name: "create temp index", src: "create temp index i on t (a)", err: `near "index": syntax error`},
	{name: "create index without columns", src: "create index i on t", err: "incomplete input"},
	{name: "create index with a comma after the last column", src: "create index i on t (a,)", err: `near ")": syntax error`},
	{name: "create index with desc after the columns", src: "create index i on t (a) desc", err: `near "desc": syntax error`},
	{name: "create index with asc and desc", src: "create index i on t (a asc desc)", err: `near "desc": syntax error`},
	{name: "create index without a name", src: "create index on t (a)", err: `near "on": syntax error`},
	{name: "create index without on", src: "create index i (a)", err: `near "(": syntax error`},
	{name: "create index with where and nothing after it", src: "create index i on t (a) where", err: "incomplete input"},
	{name: "create index of two names without a comma", src: "create index i on t (a b)", err: `near "b": syntax error`},
	{name: "drop index without a name", src: "drop index", err: "incomplete input"},
	{name: "drop index of two indexes", src: "drop index i, j", err: `near ",": syntax error`},
	{name: "drop index on a table", src: "drop index i on t", err: `near "on": syntax error`},

	// Slice 10: IF NOT EXISTS and IF EXISTS.
	{name: "create table if not exists, as the roadmap writes it", src: "create table if not exists t1 (v1 int primary key, v2 text) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 81}, IfNotExists: true, Table: name("t1", "t1", 27),
			Columns: []stmt.Column{column("v1", "v1", 31, stmt.TypeInt, true, false), column("v2", "v2", 51, stmt.TypeText, false, false)}}},
	{name: "drop table if exists, as the roadmap writes it", src: "drop table if exists t1",
		want: &stmt.DropTable{Span: stmt.Span{Start: 0, End: 23}, IfExists: true, Table: name("t1", "t1", 21)}},
	{name: "create index if not exists, as the roadmap writes it", src: "create index if not exists i on t1 (v1)",
		want: &stmt.CreateIndex{Span: stmt.Span{Start: 0, End: 39}, IfNotExists: true, Index: name("i", "i", 27), Table: name("t1", "t1", 32),
			Columns: []stmt.IndexColumn{ixc(name("v1", "v1", 36), false)}}},
	{name: "drop index if exists, as the roadmap writes it", src: "drop index if exists i",
		want: &stmt.DropIndex{Span: stmt.Span{Start: 0, End: 22}, IfExists: true, Index: name("i", "i", 21)}},
	{name: "create table if not exists in upper case with comments in every gap and a semicolon",
		src: "CREATE/*a*/TABLE/*b*/IF/*c*/NOT--d\nEXISTS\t\"T\"(V INT PRIMARY KEY)WITHOUT ROWID,STRICT;",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 85}, IfNotExists: true, Table: name(`"T"`, "T", 42),
			Columns: []stmt.Column{column("V", "V", 46, stmt.TypeInt, true, false)}}},
	{name: "create table if not exists in mixed case, whose kept text does not have the clause",
		src: "create table If Not Exists t (v int primary key) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 70}, IfNotExists: true, Table: name("t", "t", 27),
			Columns: []stmt.Column{column("v", "v", 30, stmt.TypeInt, true, false)},
			SQL:     "CREATE TABLE t (v int primary key) strict, without rowid"}},
	{name: "create index if not exists in upper case with comments, whose kept text does not have the clause",
		src: "CREATE INDEX IF/**/NOT EXISTS/* x */I ON T (A DESC);",
		want: &stmt.CreateIndex{Span: stmt.Span{Start: 0, End: 52}, IfNotExists: true, Index: name("I", "I", 36), Table: name("T", "T", 41),
			Columns: []stmt.IndexColumn{ixc(name("A", "A", 44), true)}, SQL: "CREATE INDEX I ON T (A DESC)"}},
	{name: "drop table if exists with comments after empty statements", src: " ; DROP TABLE/**/IF--x\nEXISTS \"a b\";",
		want: &stmt.DropTable{Span: stmt.Span{Start: 3, End: 36}, IfExists: true, Table: name(`"a b"`, "a b", 30)}},
	{name: "drop index if exists in mixed case", src: "Drop Index iF eXiStS i",
		want: &stmt.DropIndex{Span: stmt.Span{Start: 0, End: 22}, IfExists: true, Index: name("i", "i", 21)}},
	{name: "create table if not exists of several columns with a column named twice, which SQLite refuses for a table that does not exist",
		src: "create table if not exists t (a int primary key, A text) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 78}, IfNotExists: true, Table: name("t", "t", 27),
			Columns: []stmt.Column{column("a", "a", 30, stmt.TypeInt, true, false), column("A", "A", 49, stmt.TypeText, false, false)}}},
	{name: "create table if not exists of a table named by keywords", src: "create table if not exists exists_ (not_ int primary key) strict, without rowid",
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 79}, IfNotExists: true, Table: name("exists_", "exists_", 27),
			Columns: []stmt.Column{column("not_", "not_", 36, stmt.TypeInt, true, false)}}},
	{name: "create table if not exists of a table named if in double quotes", src: `create table if not exists "if" (if int primary key) strict, without rowid`,
		want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: 74}, IfNotExists: true, Table: name(`"if"`, "if", 27),
			Columns: []stmt.Column{column("if", "if", 33, stmt.TypeInt, true, false)}}},
	{name: "create index if not exists of an index named if in double quotes on a table and a column named if", src: `create index if not exists "IF" on if (if)`,
		want: &stmt.CreateIndex{Span: stmt.Span{Start: 0, End: 42}, IfNotExists: true, Index: name(`"IF"`, "IF", 27), Table: name("if", "if", 35),
			Columns: []stmt.IndexColumn{ixc(name("if", "if", 39), false)}}},
	{name: "drop table if exists of a table named if", src: "drop table if exists if",
		want: &stmt.DropTable{Span: stmt.Span{Start: 0, End: 23}, IfExists: true, Table: name("if", "if", 21)}},
	{name: "drop index if exists of an index named IF", src: "drop index if exists IF",
		want: &stmt.DropIndex{Span: stmt.Span{Start: 0, End: 23}, IfExists: true, Index: name("IF", "IF", 21)}},
	{name: "create table if not exists of a table named if, which SQLite cannot read again from its schema",
		src: "create table if not exists if (v int primary key) strict, without rowid", err: "s4ql: not supported: bare name IF after IF NOT EXISTS (at offset 27)"},
	{name: "create table if not exists of a table named IF in upper case",
		src: "create table if not exists IF (v int primary key) strict, without rowid", err: "s4ql: not supported: bare name IF after IF NOT EXISTS (at offset 27)"},
	{name: "create index if not exists of an index named if, which SQLite cannot read again from its schema",
		src: "create index if not exists iF on t (v)", err: "s4ql: not supported: bare name IF after IF NOT EXISTS (at offset 27)"},
	{name: "create table if not exists of a table in main", src: "create table if not exists main.t (v int primary key) strict, without rowid", err: "s4ql: not supported: schema name (at offset 27)"},
	{name: "create table if not exists of a table named if in main", src: "create table if not exists main.if (v int primary key) strict, without rowid", err: "s4ql: not supported: schema name (at offset 27)"},
	{name: "create temp table if not exists", src: "create temp table if not exists t (v int primary key) strict, without rowid", err: "s4ql: not supported: TEMP (at offset 7)"},
	{name: "create temporary table if not exists", src: "create temporary table if not exists t (v int primary key) strict, without rowid", err: "s4ql: not supported: TEMP (at offset 7)"},
	{name: "create table if not exists as select", src: "create table if not exists t as select 1", err: "s4ql: not supported: CREATE TABLE AS (at offset 29)"},
	{name: "create table if not exists of a table that is not strict", src: "create table if not exists t (v int primary key) without rowid", err: "s4ql: not supported: table without STRICT (at offset 62)"},
	{name: "create table if not exists with an unknown type", src: "create table if not exists t (v foo primary key) strict, without rowid", err: "s4ql: not supported: column type other than INT, INTEGER, REAL, TEXT, or BLOB (at offset 32)"},
	{name: "create table if not exists with a second primary key", src: "create table if not exists t (v int primary key, w int primary key) strict, without rowid", err: "s4ql: not supported: second PRIMARY KEY; write one after the columns, with every column of the key, as in PRIMARY KEY (a, b) (at offset 55)"},
	{name: "create table if not exists of a reserved name", src: "create table if not exists sqlite_x (v int primary key) strict, without rowid", err: "s4ql: not supported: reserved table name (at offset 27)"},
	{name: "create table if not exists of the name of a virtual table of SQLite", src: "create table if not exists json_each (v int primary key) strict, without rowid", err: "s4ql: not supported: name of a virtual table of SQLite (at offset 27)"},
	{name: "drop table if exists of a table in main", src: "drop table if exists main.t", err: "s4ql: not supported: schema name (at offset 21)"},
	{name: "drop table if exists of a table in a database that does not exist, which SQLite accepts", src: "drop table if exists nosuch.t", err: "s4ql: not supported: schema name (at offset 21)"},
	{name: "drop table if exists of sqlite_schema", src: "drop table if exists sqlite_schema", err: "s4ql: not supported: reserved table name (at offset 21)"},
	{name: "drop table if exists of the name of a virtual table of SQLite", src: "drop table if exists pragma_table_list", err: "s4ql: not supported: name of a virtual table of SQLite (at offset 21)"},
	{name: "drop table if exists of an empty name", src: `drop table if exists ""`, err: "s4ql: not supported: empty name (at offset 21)"},
	{name: "drop table if exists of a name in brackets", src: "drop table if exists [t]", err: "s4ql: not supported: name in brackets (at offset 21)"},
	{name: "create unique index if not exists", src: "create unique index if not exists i on t (v)",
		want: &stmt.CreateIndex{Span: stmt.Span{Start: 0, End: 44}, Unique: true, IfNotExists: true, Index: name("i", "i", 34), Table: name("t", "t", 39), Columns: []stmt.IndexColumn{ixc(name("v", "v", 42), false)}, SQL: "CREATE UNIQUE INDEX i on t (v)"}},
	{name: "create index if not exists of an index in main", src: "create index if not exists main.i on t (v)", err: "s4ql: not supported: schema name (at offset 27)"},
	{name: "create index if not exists of a reserved name", src: "create index if not exists sqlite_autoindex_t_1 on t (v)", err: "s4ql: not supported: reserved index name (at offset 27)"},
	{name: "create index if not exists with a collation", src: "create index if not exists i on t (v collate nocase)", err: "s4ql: not supported: COLLATE (at offset 35)"},
	{name: "create index if not exists, partial", src: "create index if not exists i on t (v) where v > 0", err: "s4ql: not supported: partial index (at offset 38)"},
	{name: "create index if not exists of a column twice", src: "create index if not exists i on t (v, v)", err: "s4ql: not supported: column named twice (at offset 38)"},
	{name: "drop index if exists of an index in main", src: "drop index if exists main.i", err: "s4ql: not supported: schema name (at offset 21)"},
	{name: "drop index if exists of the index of a primary key", src: "drop index if exists sqlite_autoindex_t_1",
		want: &stmt.DropIndex{Span: stmt.Span{Start: 0, End: 41}, IfExists: true, Index: name("sqlite_autoindex_t_1", "sqlite_autoindex_t_1", 21)}},
	{name: "explain create table if not exists", src: "explain create table if not exists t (v int primary key) strict, without rowid", err: "s4ql: not supported: EXPLAIN (at offset 0)"},
	{name: "explain query plan drop table if exists", src: "explain query plan drop table if exists t", err: "s4ql: not supported: EXPLAIN QUERY PLAN (at offset 0)"},
	{name: "drop view if exists", src: "drop view if exists v", err: "s4ql: not supported: DROP VIEW (at offset 5)"},
	{name: "drop trigger if exists", src: "drop trigger if exists r", err: "s4ql: not supported: DROP TRIGGER (at offset 5)"},
	{name: "create view if not exists", src: "create view if not exists v as select 1", err: "s4ql: not supported: CREATE VIEW (at offset 0)"},
	{name: "create virtual table if not exists", src: "create virtual table if not exists v using fts5 (a)", err: "s4ql: not supported: CREATE VIRTUAL TABLE (at offset 0)"},
	{name: "create trigger if not exists", src: "create trigger if not exists r after insert on t begin select 1; end", err: "s4ql: not supported: CREATE TRIGGER (at offset 0)"},
	{name: "a second statement after create table if not exists", src: "create table if not exists t (v int primary key) strict, without rowid; drop table if exists t", err: "s4ql: not supported: second statement (at offset 72)"},
	{name: "create if not exists table", src: "create if not exists table t (v int primary key) strict, without rowid", err: `near "if": syntax error`},
	{name: "drop table with if exists after the name", src: "drop table t if exists", err: `near "if": syntax error`},
	{name: "create table if exists", src: "create table if exists t (v int primary key) strict, without rowid", err: `near "exists": syntax error`},
	{name: "drop table if not exists", src: "drop table if not exists t", err: `near "not": syntax error`},
	{name: "create table if not without exists", src: "create table if not t (v int primary key) strict, without rowid", err: `near "t": syntax error`},
	{name: "create table if without not exists", src: "create table if t (v int primary key) strict, without rowid", err: `near "t": syntax error`},
	{name: "create table of a table named if", src: "create table if (v int primary key) strict, without rowid", err: `near "(": syntax error`},
	{name: "create table if not exists twice", src: "create table if not exists if not exists t (v int primary key) strict, without rowid", err: `near "not": syntax error`},
	{name: "create table if not exists of a table named not", src: "create table if not exists not (v int primary key) strict, without rowid", err: `near "not": syntax error`},
	{name: "create table if not exists of a table named exists", src: "create table if not exists exists (v int primary key) strict, without rowid", err: `near "exists": syntax error`},
	{name: "create table if not exists without a name", src: "create table if not exists (v int primary key) strict, without rowid", err: `near "(": syntax error`},
	{name: "create table if not exists at the end", src: "create table if not exists", err: "incomplete input"},
	{name: "create table if at the end", src: "create table if", err: "incomplete input"},
	{name: "drop table if without exists", src: "drop table if t", err: `near "t": syntax error`},
	{name: "drop table of a table named if", src: "drop table if", err: "incomplete input"},
	{name: "drop table if exists twice", src: "drop table if exists if exists t", err: `near "exists": syntax error`},
	{name: "drop table if exists of a table named exists", src: "drop table if exists exists", err: `near "exists": syntax error`},
	{name: "drop table if exists without a name", src: "drop table if exists", err: "incomplete input"},
	{name: "drop table if exists of two tables", src: "drop table if exists t, u", err: `near ",": syntax error`},
	{name: "create if not exists index", src: "create if not exists index i on t (v)", err: `near "if": syntax error`},
	{name: "create index if exists", src: "create index if exists i on t (v)", err: `near "exists": syntax error`},
	{name: "create index if not without exists", src: "create index if not i on t (v)", err: `near "i": syntax error`},
	{name: "create index if without not exists", src: "create index if i on t (v)", err: `near "i": syntax error`},
	{name: "create index of an index named if", src: "create index if on t (v)", err: `near "on": syntax error`},
	{name: "create index if not exists twice", src: "create index if not exists if not exists i on t (v)", err: `near "not": syntax error`},
	{name: "create index if not exists after on", src: "create index i on if not exists t (v)", err: `near "not": syntax error`},
	{name: "drop index if not exists", src: "drop index if not exists i", err: `near "not": syntax error`},
	{name: "drop index if without exists", src: "drop index if i", err: `near "i": syntax error`},
	{name: "drop index with if exists after the name", src: "drop index i if exists", err: `near "if": syntax error`},
	{name: "drop index if exists twice", src: "drop index if exists if exists i", err: `near "exists": syntax error`},
	{name: "drop index if exists of an index named exists", src: "drop index if exists exists", err: `near "exists": syntax error`},

	// Slice 12: a value on the left of a comparison. A condition reads column, operator, value, with
	// the operator swapped where the text writes the value first.
	{name: "a value on the left, as the roadmap writes it", src: "select v1 from t1 where 5 < v1",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 30}, Table: name("t1", "t1", 15), Columns: []stmt.Name{name("v1", "v1", 7)}, Where: []stmt.Condition{
			condFirst(name("v1", "v1", 28), stmt.OpGreater, lit(stmt.Integer(5), 24, 25))}}},
	{name: "a parameter on the left, as the roadmap writes it", src: "select v1 from t1 where ? >= v2",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 31}, Table: name("t1", "t1", 15), Columns: []stmt.Name{name("v1", "v1", 7)}, Where: []stmt.Condition{
			condFirst(name("v2", "v2", 29), stmt.OpLessOrEqual, param(1, 24))}}},
	{name: "every operator with the value on the left", src: "select * from t where 1 = a and 2 == b and 3 <> c and 4 != d and 5 < e and 6 <= f and 7 > g and 8 >= h",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 102}, Table: name("t", "t", 14), Where: []stmt.Condition{
			condFirst(name("a", "a", 26), stmt.OpEqual, lit(stmt.Integer(1), 22, 23)), condFirst(name("b", "b", 37), stmt.OpEqual, lit(stmt.Integer(2), 32, 33)),
			condFirst(name("c", "c", 48), stmt.OpNotEqual, lit(stmt.Integer(3), 43, 44)), condFirst(name("d", "d", 59), stmt.OpNotEqual, lit(stmt.Integer(4), 54, 55)),
			condFirst(name("e", "e", 69), stmt.OpGreater, lit(stmt.Integer(5), 65, 66)), condFirst(name("f", "f", 80), stmt.OpGreaterOrEqual, lit(stmt.Integer(6), 75, 76)),
			condFirst(name("g", "g", 90), stmt.OpLess, lit(stmt.Integer(7), 86, 87)), condFirst(name("h", "h", 101), stmt.OpLessOrEqual, lit(stmt.Integer(8), 96, 97))}}},
	{name: "values of every type on the left", src: "select * from t where -1.5 < a and 'x' = b and x'00' <> c and - 7 >= d and .5 > e and null = f",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 94}, Table: name("t", "t", 14), Where: []stmt.Condition{
			condFirst(name("a", "a", 29), stmt.OpGreater, lit(stmt.Real(-1.5), 22, 26)), condFirst(name("b", "b", 41), stmt.OpEqual, lit(stmt.Text("x"), 35, 38)),
			condFirst(name("c", "c", 56), stmt.OpNotEqual, lit(stmt.Blob{0}, 47, 52)), condFirst(name("d", "d", 69), stmt.OpLessOrEqual, lit(stmt.Integer(-7), 62, 65)),
			condFirst(name("e", "e", 80), stmt.OpLess, lit(stmt.Real(0.5), 75, 77)), condFirst(name("f", "f", 93), stmt.OpEqual, lit(stmt.Null{}, 86, 90))}}},
	{name: "the limits of 64 bits on the left", src: "select * from t where -9223372036854775808 < a and 9223372036854775807 >= a",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 75}, Table: name("t", "t", 14), Where: []stmt.Condition{
			condFirst(name("a", "a", 45), stmt.OpGreater, lit(stmt.Integer(-9223372036854775808), 22, 42)),
			condFirst(name("a", "a", 74), stmt.OpLessOrEqual, lit(stmt.Integer(9223372036854775807), 51, 70))}}},
	{name: "parameters on both sides of their columns, numbered in the order of the text", src: "select * from t where a = ? and ? < b and c > ?",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 47}, Table: name("t", "t", 14), Where: []stmt.Condition{
			cond(name("a", "a", 22), stmt.OpEqual, param(1, 26)), condFirst(name("b", "b", 36), stmt.OpGreater, param(2, 32)),
			cond(name("c", "c", 42), stmt.OpGreater, param(3, 46))}}},
	{name: "the receive of goqite's queue, as far as slice 12 takes it", src: "select * from goqite where queue = ? and ? >= timeout and received < ?",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 70}, Table: name("goqite", "goqite", 14), Where: []stmt.Condition{
			cond(name("queue", "queue", 27), stmt.OpEqual, param(1, 35)), condFirst(name("timeout", "timeout", 46), stmt.OpLessOrEqual, param(2, 41)),
			cond(name("received", "received", 58), stmt.OpLess, param(3, 69))}}},
	{name: "a value on the left and a test for NULL of its column", src: "select * from t where 5 = a and a is null",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 41}, Table: name("t", "t", 14), Where: []stmt.Condition{
			condFirst(name("a", "a", 26), stmt.OpEqual, lit(stmt.Integer(5), 22, 23)), cond(name("a", "a", 32), stmt.OpIsNull, stmt.Term{})}}},
	{name: "a column in double quotes on the right of a value", src: `select * from t where 'a' < "b c"`,
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 33}, Table: name("t", "t", 14), Where: []stmt.Condition{
			condFirst(name(`"b c"`, "b c", 28), stmt.OpGreater, lit(stmt.Text("a"), 22, 25))}}},
	{name: "a column named by a keyword on the right", src: "select * from t where 1 = abort",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 31}, Table: name("t", "t", 14), Where: []stmt.Condition{
			condFirst(name("abort", "abort", 26), stmt.OpEqual, lit(stmt.Integer(1), 22, 23))}}},
	{name: "comments in every gap of a value on the left", src: "select * from t where/*a*/-/*b*/5/*c*/>=/*d*/a/*e*/;",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 52}, Table: name("t", "t", 14), Where: []stmt.Condition{
			condFirst(name("a", "a", 45), stmt.OpLessOrEqual, lit(stmt.Integer(-5), 26, 33))}}},
	{name: "a value on the left in an update, with parameters in set and where", src: "update t set v = ? where ? > w and 1 = x",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 40}, Table: name("t", "t", 7), Set: []stmt.Assignment{set(name("v", "v", 13), param(1, 17))}, Where: []stmt.Condition{
			condFirst(name("w", "w", 29), stmt.OpLess, param(2, 25)), condFirst(name("x", "x", 39), stmt.OpEqual, lit(stmt.Integer(1), 35, 36))}}},
	{name: "a value on the left in a delete", src: "delete from t where 1 = v",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 25}, Table: name("t", "t", 12), Where: []stmt.Condition{
			condFirst(name("v", "v", 24), stmt.OpEqual, lit(stmt.Integer(1), 20, 21))}}},
	{name: "both orders in a delete", src: "delete from t where 'a' <= v and v < 'b'",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 40}, Table: name("t", "t", 12), Where: []stmt.Condition{
			condFirst(name("v", "v", 27), stmt.OpGreaterOrEqual, lit(stmt.Text("a"), 20, 23)), cond(name("v", "v", 33), stmt.OpLess, lit(stmt.Text("b"), 37, 40))}}},
	{name: "a value on the left without a gap before and", src: "select * from t where 1=v and 2<w and 3>=x",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 42}, Table: name("t", "t", 14), Where: []stmt.Condition{
			condFirst(name("v", "v", 24), stmt.OpEqual, lit(stmt.Integer(1), 22, 23)), condFirst(name("w", "w", 32), stmt.OpGreater, lit(stmt.Integer(2), 30, 31)),
			condFirst(name("x", "x", 41), stmt.OpLessOrEqual, lit(stmt.Integer(3), 38, 39))}}},
	// The value on the left is read as the value on the right is, with the same names.
	{name: "a positive number on the left", src: "select * from t where +1 < v", err: "s4ql: not supported: + sign (at offset 22)"},
	{name: "a hex integer on the left", src: "select * from t where 0x10 < v", err: "s4ql: not supported: hex literal (at offset 22)"},
	{name: "false on the left", src: "select * from t where FALSE < v", err: "s4ql: not supported: TRUE or FALSE (at offset 22)"},
	{name: "null after a minus on the left", src: "select * from t where -null = v", err: "s4ql: not supported: NULL after a sign (at offset 23)"},
	{name: "null after a plus on the left", src: "select * from t where +null = v", err: "s4ql: not supported: NULL after a sign (at offset 22)"},
	{name: "two signs on the left", src: "select * from t where - -5 = v", err: "s4ql: not supported: second sign (at offset 24)"},
	{name: "a string after a sign on the left", src: "select * from t where -'x' = v", err: "s4ql: not supported: string after a sign (at offset 23)"},
	{name: "a blob after a sign on the left", src: "select * from t where - x'00' = v", err: "s4ql: not supported: blob after a sign (at offset 24)"},
	{name: "a number with a digit separator on the left", src: "select * from t where 1_000 = v", err: "s4ql: not supported: number with a digit separator (at offset 22)"},
	{name: "an infinite real on the left", src: "select * from t where 1e999 = v", err: "s4ql: not supported: infinite real number (at offset 22)"},
	{name: "an integer outside 64 bits on the left", src: "select * from t where 9223372036854775808 > v", err: "s4ql: not supported: integer outside 64 bits (at offset 22)"},
	{name: "a value on the left in parentheses", src: "select * from t where (5) < v", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 22)"},
	{name: "a column on the right in parentheses", src: "select * from t where 5 < (v)", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 26)"},
	{name: "a column with its schema and table on the right of a value", src: "select * from t where 5 < main.t.v", err: "s4ql: not supported: column with the name of a table (at offset 26)"},
	{name: "true on the right of a value", src: "select * from t where 5 < true", err: "s4ql: not supported: TRUE or FALSE (at offset 26)"},
	{name: "a column in brackets on the right of a value", src: "select * from t where 5 < [v]", err: "s4ql: not supported: name in brackets (at offset 26)"},
	{name: "a column in backticks on the right of a value", src: "select * from t where 5 < `v`", err: "s4ql: not supported: name in backticks (at offset 26)"},
	{name: "an empty name on the right of a value", src: `select * from t where 5 < ""`, err: "s4ql: not supported: empty name (at offset 26)"},
	{name: "a function on the right of a value", src: "select * from t where 5 < sign(v)", err: "s4ql: not supported: function that s4ql does not have; select the column and compute the value in the application (at offset 26)"},
	{name: "two comparisons in a row", src: "select * from t where 5 < v < 10", err: "s4ql: not supported: binary operator (at offset 22)"},
	{name: "a collation on a value on the left", src: "select * from t where 'a' collate nocase < v", err: "s4ql: not supported: COLLATE (at offset 22)"},
	{name: "a collation on a column on the right", src: "select * from t where 'a' < v collate nocase", err: "s4ql: not supported: COLLATE (at offset 28)"},
	{name: "a hex integer in a later condition after a value on the left", src: "select * from t where 5 = v and w = 0x1", err: "s4ql: not supported: hex literal (at offset 36)"},
	// A value on both sides of a comparison, of which the condition tests the left one.
	{name: "a number on both sides", src: "select * from t where 1 = 1",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 27}, Table: name("t", "t", 14), Where: []stmt.Condition{{Tested: lit(stmt.Integer(1), 22, 23), Operator: stmt.OpEqual, Value: lit(stmt.Integer(1), 26, 27)}}}},
	{name: "a parameter on both sides", src: "select * from t where ? = ?",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 27}, Table: name("t", "t", 14), Where: []stmt.Condition{{Tested: param(1, 22), Operator: stmt.OpEqual, Value: param(2, 26)}}}},
	{name: "a number and a parameter", src: "select * from t where 1 < ?",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 27}, Table: name("t", "t", 14), Where: []stmt.Condition{{Tested: lit(stmt.Integer(1), 22, 23), Operator: stmt.OpLess, Value: param(1, 26)}}}},
	{name: "a string and a number", src: "select * from t where 'v' = 1",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 29}, Table: name("t", "t", 14), Where: []stmt.Condition{{Tested: lit(stmt.Text("v"), 22, 25), Operator: stmt.OpEqual, Value: lit(stmt.Integer(1), 28, 29)}}}},
	{name: "null on both sides", src: "select * from t where null = null",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 33}, Table: name("t", "t", 14), Where: []stmt.Condition{{Tested: lit(stmt.Null{}, 22, 26), Operator: stmt.OpEqual, Value: lit(stmt.Null{}, 29, 33)}}}},
	{name: "a negative number on the right of a value", src: "select * from t where 1 >= -1",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 29}, Table: name("t", "t", 14), Where: []stmt.Condition{{Tested: lit(stmt.Integer(1), 22, 23), Operator: stmt.OpGreaterOrEqual, Value: lit(stmt.Integer(-1), 27, 29)}}}},
	{name: "a string on the right of a value", src: "select * from t where 5 < 'v'",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 29}, Table: name("t", "t", 14), Where: []stmt.Condition{{Tested: lit(stmt.Integer(5), 22, 23), Operator: stmt.OpLess, Value: lit(stmt.Text("v"), 26, 29)}}}},
	{name: "a value on both sides after a condition", src: "select * from t where 5 < v and 1 = 1",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 37}, Table: name("t", "t", 14), Where: []stmt.Condition{condFirst(name("v", "v", 26), stmt.OpGreater, lit(stmt.Integer(5), 22, 23)), {Tested: lit(stmt.Integer(1), 32, 33), Operator: stmt.OpEqual, Value: lit(stmt.Integer(1), 36, 37)}}}},
	{name: "a value on both sides in an update", src: "update t set v = 1 where 2 = 2",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 30}, Table: name("t", "t", 7), Set: []stmt.Assignment{{Column: name("v", "v", 13), Value: lit(stmt.Integer(1), 17, 18)}}, Where: []stmt.Condition{{Tested: lit(stmt.Integer(2), 25, 26), Operator: stmt.OpEqual, Value: lit(stmt.Integer(2), 29, 30)}}}},
	{name: "a value on both sides in a delete", src: "delete from t where 1 = 1",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 25}, Table: name("t", "t", 12), Where: []stmt.Condition{{Tested: lit(stmt.Integer(1), 20, 21), Operator: stmt.OpEqual, Value: lit(stmt.Integer(1), 24, 25)}}}},
	// A call of randomblob is computed for each row, but has no column, so it is a value too.
	{name: "randomblob on both sides", src: "select * from t where randomblob(1) = randomblob(1)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 51}, Table: name("t", "t", 14), Where: []stmt.Condition{{Tested: ex(ecall(stmt.FuncRandomblob, 22, 35, ev(stmt.Integer(1), 33, 34)), 22, 35), Operator: stmt.OpEqual, Value: ex(ecall(stmt.FuncRandomblob, 38, 51, ev(stmt.Integer(1), 49, 50)), 38, 51)}}}},
	{name: "randomblob and a blob", src: "select * from t where randomblob(1) = x'00'",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 43}, Table: name("t", "t", 14), Where: []stmt.Condition{{Tested: ex(ecall(stmt.FuncRandomblob, 22, 35, ev(stmt.Integer(1), 33, 34)), 22, 35), Operator: stmt.OpEqual, Value: lit(stmt.Blob{0}, 38, 43)}}}},
	{name: "a blob and randomblob", src: "select * from t where x'00' < randomblob(1)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 43}, Table: name("t", "t", 14), Where: []stmt.Condition{{Tested: lit(stmt.Blob{0}, 22, 27), Operator: stmt.OpLess, Value: ex(ecall(stmt.FuncRandomblob, 30, 43, ev(stmt.Integer(1), 41, 42)), 30, 43)}}}},
	{name: "randomblob in hex on both sides in an update", src: "update t set v = 1 where hex(randomblob(1)) <> hex(randomblob(2))",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 65}, Table: name("t", "t", 7), Set: []stmt.Assignment{{Column: name("v", "v", 13), Value: lit(stmt.Integer(1), 17, 18)}}, Where: []stmt.Condition{{Tested: ex(ecall(stmt.FuncHex, 25, 43, ecall(stmt.FuncRandomblob, 29, 42, ev(stmt.Integer(1), 40, 41))), 25, 43), Operator: stmt.OpNotEqual, Value: ex(ecall(stmt.FuncHex, 47, 65, ecall(stmt.FuncRandomblob, 51, 64, ev(stmt.Integer(2), 62, 63))), 47, 65)}}}},
	// A form that is not supported on the right of a value, at that form.
	{name: "a string after a sign on the right of a value", src: "select * from t where 1 = -'a'", err: "s4ql: not supported: string after a sign (at offset 27)"},
	{name: "a string after a sign on the right of an expression without a column", src: "select * from t where 1 + 1 = -'a'", err: "s4ql: not supported: string after a sign (at offset 31)"},
	{name: "a subquery that is not supported on the right of a value", src: "select * from t where 1 = (select v from t where v is 1)", err: "s4ql: not supported: IS with a value other than NULL (at offset 54)"},
	// A column on both sides tests the left one, compared with the right one alone.
	{name: "a column on both sides", src: "select * from t where a = b", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 27}, Table: name("t", "t", 14),
		Where: []stmt.Condition{cond(name("a", "a", 22), stmt.OpEqual, ex(ec("b", 26), 26, 27))}}},
	{name: "a column compared with itself", src: "select * from t where a = a", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 27}, Table: name("t", "t", 14),
		Where: []stmt.Condition{cond(name("a", "a", 22), stmt.OpEqual, ex(ec("a", 26), 26, 27))}}},
	{name: "a column in double quotes on both sides", src: `select * from t where "a" < "b"`, want: &stmt.Select{Span: stmt.Span{Start: 0, End: 31}, Table: name("t", "t", 14),
		Where: []stmt.Condition{cond(name(`"a"`, "a", 22), stmt.OpLess, ex(stmt.Expression{Kind: stmt.ExprColumn, Column: name(`"b"`, "b", 28), Span: stmt.Span{Start: 28, End: 31}}, 28, 31))}}},
	// IS NULL and IS NOT NULL take no literal on the left.
	{name: "a number is null", src: "select * from t where 5 is null", err: "s4ql: not supported: value before IS (at offset 22)"},
	{name: "null is null", src: "select * from t where null is null", err: "s4ql: not supported: value before IS (at offset 22)"},
	{name: "a parameter is null", src: "select * from t where ? is null",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 31}, Table: name("t", "t", 14), Where: []stmt.Condition{{Tested: param(1, 22), Operator: stmt.OpIsNull}}}},
	{name: "a number is not null", src: "select * from t where 5 is not null", err: "s4ql: not supported: value before IS (at offset 22)"},
	{name: "a blob is not null", src: "select * from t where x'00' is not null", err: "s4ql: not supported: value before IS (at offset 22)"},
	{name: "a negative number is null", src: "select * from t where -1 is null", err: "s4ql: not supported: value before IS (at offset 22)"},
	{name: "a number is a column", src: "select * from t where 5 is v", err: "s4ql: not supported: value before IS (at offset 22)"},
	{name: "a number is distinct from a column", src: "select * from t where 5 is distinct from v", err: "s4ql: not supported: value before IS (at offset 22)"},
	{name: "a number isnull", src: "select * from t where 5 isnull", err: "s4ql: not supported: NULL test (at offset 22)"},
	{name: "a value before IS in an update", src: "update t set v = 1 where 2 is null", err: "s4ql: not supported: value before IS (at offset 25)"},
	{name: "a value before IS in a delete", src: "delete from t where ? is not null",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 33}, Table: name("t", "t", 12), Where: []stmt.Condition{{Tested: param(1, 20), Operator: stmt.OpIsNotNull}}}},
	{name: "a value on the left and nothing after its operator", src: "select * from t where 5 <", err: "incomplete input"},
	{name: "a value on the left and a keyword after its operator", src: "select * from t where 5 < select", err: `near "select": syntax error`},
	{name: "an operator without a left side", src: "select * from t where < v", err: `near "<": syntax error`},

	// Slice 13: ORDER BY and LIMIT on a select.
	{name: "the first select of the roadmap's slice 13", src: "select v1, v2 from t1 order by v2 desc, v1 limit 10",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 51}, Table: name("t1", "t1", 19), Columns: []stmt.Name{name("v1", "v1", 7), name("v2", "v2", 11)},
			OrderBy: []stmt.OrderColumn{oc(name("v2", "v2", 31), true), oc(name("v1", "v1", 40), false)}, Limit: lit(stmt.Integer(10), 49, 51)}},
	{name: "the second select of the roadmap's slice 13, its ? of LIMIT after that of WHERE", src: "select v1 from t1 where v2 > ? order by v1 limit ?",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 50}, Table: name("t1", "t1", 15), Columns: []stmt.Name{name("v1", "v1", 7)},
			Where: []stmt.Condition{cond(name("v2", "v2", 24), stmt.OpGreater, param(1, 29))}, OrderBy: []stmt.OrderColumn{oc(name("v1", "v1", 40), false)}, Limit: param(2, 49)}},
	{name: "the receive of goqite's queue", src: "select id from goqite where queue = ? and ? >= timeout and received < ? order by priority desc, created limit 1",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 111}, Table: name("goqite", "goqite", 15), Columns: []stmt.Name{name("id", "id", 7)}, Where: []stmt.Condition{
			cond(name("queue", "queue", 28), stmt.OpEqual, param(1, 36)), condFirst(name("timeout", "timeout", 47), stmt.OpLessOrEqual, param(2, 42)),
			cond(name("received", "received", 59), stmt.OpLess, param(3, 70))},
			OrderBy: []stmt.OrderColumn{oc(name("priority", "priority", 81), true), oc(name("created", "created", 96), false)}, Limit: lit(stmt.Integer(1), 110, 111)}},
	{name: "order by and limit in upper case with ASC, a name in double quotes, leading zeros, and comments in every gap",
		src: `SELECT * FROM t ORDER/*a*/BY/*b*/"a b"/*c*/ASC/*d*/,/*e*/v/*f*/DESC/*g*/LIMIT/*h*/007;`,
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 86}, Table: name("t", "t", 14),
			OrderBy: []stmt.OrderColumn{oc(name(`"a b"`, "a b", 33), false), oc(name("v", "v", 57), true)}, Limit: lit(stmt.Integer(7), 82, 85)}},
	{name: "limit 0", src: "select * from t limit 0", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 23}, Table: name("t", "t", 14), Limit: lit(stmt.Integer(0), 22, 23)}},
	{name: "the largest limit of 64 bits", src: "select * from t limit 9223372036854775807",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 41}, Table: name("t", "t", 14), Limit: lit(stmt.Integer(9223372036854775807), 22, 41)}},
	{name: "order by a column named by a keyword", src: "select * from t order by abort desc",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 35}, Table: name("t", "t", 14), OrderBy: []stmt.OrderColumn{oc(name("abort", "abort", 25), true)}}},
	{name: "order by and limit after a where of every form", src: "select a from t where a = 1 and b is null and 2 < c and d is not null and e != ? order by c, a desc limit ?",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 107}, Table: name("t", "t", 14), Columns: []stmt.Name{name("a", "a", 7)}, Where: []stmt.Condition{
			cond(name("a", "a", 22), stmt.OpEqual, lit(stmt.Integer(1), 26, 27)), cond(name("b", "b", 32), stmt.OpIsNull, stmt.Term{}),
			condFirst(name("c", "c", 50), stmt.OpGreater, lit(stmt.Integer(2), 46, 47)), cond(name("d", "d", 56), stmt.OpIsNotNull, stmt.Term{}),
			cond(name("e", "e", 74), stmt.OpNotEqual, param(1, 79))},
			OrderBy: []stmt.OrderColumn{oc(name("c", "c", 90), false), oc(name("a", "a", 93), true)}, Limit: param(2, 106)}},
	{name: "a position in order by", src: "select * from t order by 1",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 26}, Table: name("t", "t", 14), OrderBy: []stmt.OrderColumn{{Name: name("1", "1", 25), Position: 1}}}},
	{name: "a position out of range in order by", src: "select * from t order by 0",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 26}, Table: name("t", "t", 14), OrderBy: []stmt.OrderColumn{{Name: name("0", "0", 25), Position: -1}}}},
	{name: "a large position in order by", src: "select * from t order by 99",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 27}, Table: name("t", "t", 14), OrderBy: []stmt.OrderColumn{{Name: name("99", "99", 25), Position: 99}}}},
	{name: "a negative position in order by", src: "select * from t order by -1",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 27}, Table: name("t", "t", 14), OrderBy: []stmt.OrderColumn{{Name: name("-1", "-1", 26), Position: -1}}}},
	{name: "a position after a column in order by", src: "select * from t order by v, 2",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 29}, Table: name("t", "t", 14), OrderBy: []stmt.OrderColumn{oc(name("v", "v", 25), false), {Name: name("2", "2", 28), Position: 2}}}},
	{name: "a position of a list of columns in order by", src: "select v, w from t order by 2 desc",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 34}, Columns: []stmt.Name{name("v", "v", 7), name("w", "w", 10)}, Table: name("t", "t", 17),
			OrderBy: []stmt.OrderColumn{oc(name("w", "w", 28), true)}}},
	{name: "a position before a * in order by", src: "select v as n, * from t order by 1, 3",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 37}, Results: []stmt.ResultColumn{{Column: name("v", "v", 7), Alias: name("n", "n", 12)}, {Star: true}}, Table: name("t", "t", 22),
			OrderBy: []stmt.OrderColumn{{Name: name("1", "1", 33), Result: 1}, {Name: name("3", "3", 36), Position: 3}}}},
	{name: "a position and its column in order by", src: "select v, w from t order by w, 2", err: "s4ql: not supported: column named twice in ORDER BY; leave out the later one (at offset 31)"},
	{name: "a position twice in order by", src: "select v + 1 from t order by 1, 1", err: "s4ql: not supported: column named twice in ORDER BY; leave out the later one (at offset 32)"},
	{name: "a position after a plus sign in order by", src: "select * from t order by +1", err: "s4ql: not supported: position in ORDER BY other than a decimal number; write the number alone (at offset 25)"},
	{name: "a position in parentheses in order by", src: "select * from t order by (1)", err: "s4ql: not supported: position in ORDER BY other than a decimal number; write the number alone (at offset 25)"},
	{name: "a value of numbers in order by", src: "select * from t order by 1 + 0", err: "s4ql: not supported: value in ORDER BY; leave out the term, which orders nothing (at offset 25)"},
	{name: "a number of more than 32 bits in order by", src: "select * from t order by 2147483648", err: "s4ql: not supported: value in ORDER BY; leave out the term, which orders nothing (at offset 25)"},
	{name: "a position with a collation in order by", src: "select * from t order by 1 collate nocase", err: "s4ql: not supported: COLLATE (at offset 25)"},
	{name: "a position with a digit separator in order by", src: "select * from t order by 0_1", err: "s4ql: not supported: position in ORDER BY other than a decimal number; write the number alone (at offset 25)"},
	{name: "a hex position with a digit separator in order by", src: "select * from t order by 0x0_1", err: "s4ql: not supported: position in ORDER BY other than a decimal number; write the number alone (at offset 25)"},
	{name: "an integer over 32 bits with digit separators in order by", src: "select * from t order by 2_147_483_648", err: "s4ql: not supported: value in ORDER BY; leave out the term, which orders nothing (at offset 25)"},
	{name: "a real with a digit separator in order by", src: "select * from t order by 1_0.0", err: "s4ql: not supported: value in ORDER BY; leave out the term, which orders nothing (at offset 25)"},
	{name: "a hex position in order by", src: "select * from t order by 0x1", err: "s4ql: not supported: position in ORDER BY other than a decimal number; write the number alone (at offset 25)"},
	{name: "a real in order by", src: "select * from t order by 1.5", err: "s4ql: not supported: value in ORDER BY; leave out the term, which orders nothing (at offset 25)"},
	{name: "a string in order by", src: "select * from t order by 'v'", err: "s4ql: not supported: value in ORDER BY; leave out the term, which orders nothing (at offset 25)"},
	{name: "a blob in order by", src: "select * from t order by x'00'", err: "s4ql: not supported: value in ORDER BY; leave out the term, which orders nothing (at offset 25)"},
	{name: "null in order by", src: "select * from t order by null", err: "s4ql: not supported: value in ORDER BY; leave out the term, which orders nothing (at offset 25)"},
	{name: "a parameter in order by", src: "select * from t order by ?", err: "s4ql: not supported: value in ORDER BY; leave out the term, which orders nothing (at offset 25)"},
	{name: "the current time in order by", src: "select * from t order by current_time", err: "s4ql: not supported: value in ORDER BY; leave out the term, which orders nothing (at offset 25)"},
	{name: "an expression in order by", src: "select * from t order by v + 1", err: "s4ql: not supported: expression in ORDER BY; add it to the select list with an alias that is no column, and order by the alias (at offset 25)"},
	{name: "a negated column in order by", src: "select * from t order by -v", err: "s4ql: not supported: expression in ORDER BY; add it to the select list with an alias that is no column, and order by the alias (at offset 25)"},
	{name: "a function in order by", src: "select * from t order by abs(v)", err: "s4ql: not supported: expression in ORDER BY; add it to the select list with an alias that is no column, and order by the alias (at offset 25)"},
	{name: "a cast in order by", src: "select * from t order by cast(v as int)", err: "s4ql: not supported: expression in ORDER BY; add it to the select list with an alias that is no column, and order by the alias (at offset 25)"},
	{name: "a subquery in order by", src: "select * from t order by (select 1)", err: "s4ql: not supported: subquery in ORDER BY; leave out the term, or, if the subquery names a column of the statement, select it with an alias, and order by the alias (at offset 25)"},
	{name: "a column in parentheses in order by", src: "select * from t order by (v)", err: "s4ql: not supported: parentheses in ORDER BY; leave them out (at offset 25)"},
	{name: "a column with its schema and table in order by", src: "select * from t order by main.t.v", err: "s4ql: not supported: column with the name of a table (at offset 25)"},
	{name: "collate in order by", src: "select * from t order by v collate nocase", err: "s4ql: not supported: COLLATE (at offset 25)"},
	{name: "nulls first in order by", src: "select * from t order by v nulls first", err: "s4ql: not supported: NULLS FIRST or NULLS LAST (at offset 27)"},
	{name: "nulls last after desc in order by", src: "select * from t order by v desc nulls last", err: "s4ql: not supported: NULLS FIRST or NULLS LAST (at offset 32)"},
	{name: "nulls first before a second column in order by", src: "select * from t order by v asc nulls first, w", err: "s4ql: not supported: NULLS FIRST or NULLS LAST (at offset 31)"},
	{name: "true in order by", src: "select * from t order by true", err: "s4ql: not supported: TRUE or FALSE (at offset 25)"},
	{name: "false after a column in order by", src: "select * from t order by v, false desc", err: "s4ql: not supported: TRUE or FALSE (at offset 28)"},
	{name: "a column named twice in order by", src: "select * from t order by v, v", err: "s4ql: not supported: column named twice in ORDER BY; leave out the later one (at offset 28)"},
	{name: "a column named twice in order by in another case and direction", src: "select * from t order by v asc, w, V desc", err: "s4ql: not supported: column named twice in ORDER BY; leave out the later one (at offset 35)"},
	{name: "a column named twice in order by, once in double quotes", src: `select * from t order by "v", v`, err: "s4ql: not supported: column named twice in ORDER BY; leave out the later one (at offset 30)"},
	// A name in brackets or backticks is not supported for its quoting, before the pass looks whether
	// the list named it before: SQLite reads [v] as v, and "[v]" as [v].
	{name: "a name in brackets after a name in double quotes with brackets in it in order by", src: `select * from t order by "[v]", [v]`, err: "s4ql: not supported: name in brackets (at offset 32)"},
	{name: "a name in brackets after a name in double quotes with brackets in it in an insert", src: `insert into t ("[v]", [v]) values (1, 2)`, err: "s4ql: not supported: name in brackets (at offset 22)"},
	{name: "a name in backticks after the same name bare in a set", src: "update t set v = 1, `v` = 2", err: "s4ql: not supported: name in backticks (at offset 20)"},
	{name: "a name in brackets after a name in double quotes with brackets in it in a set", src: `update t set "[v]" = 1, [v] = 2`, err: "s4ql: not supported: name in brackets (at offset 24)"},
	{name: "a name in brackets after the same name bare in an index", src: "create index i on t (v, [v])", err: "s4ql: not supported: name in brackets (at offset 24)"},
	{name: "a name in brackets after a name in double quotes with brackets in it in an index", src: `create index i on t ("[v]", [v])`, err: "s4ql: not supported: name in brackets (at offset 28)"},
	{name: "a name in brackets in order by", src: "select * from t order by [v]", err: "s4ql: not supported: name in brackets (at offset 25)"},
	{name: "a name in backticks in order by", src: "select * from t order by `v`", err: "s4ql: not supported: name in backticks (at offset 25)"},
	{name: "an empty name in order by", src: `select * from t order by ""`, err: "s4ql: not supported: empty name (at offset 25)"},
	{name: "order by without a column", src: "select * from t order by", err: "incomplete input"},
	{name: "order by with a comma and no column after it", src: "select * from t order by v,", err: "incomplete input"},
	{name: "asc and desc in order by", src: "select * from t order by v asc desc", err: `near "desc": syntax error`},
	{name: "order by twice", src: "select * from t order by v order by v", err: `near "order": syntax error`},
	{name: "order by after group by", src: "select * from t group by v order by v", err: "s4ql: not supported: GROUP BY clause (at offset 16)"},
	{name: "a negative limit", src: "select * from t limit -1", err: "s4ql: not supported: negative LIMIT (at offset 22)"},
	{name: "a limit of minus zero", src: "select * from t limit -0", err: "s4ql: not supported: negative LIMIT (at offset 22)"},
	{name: "a negative parameter in limit", src: "select * from t limit -?", err: "s4ql: not supported: negative LIMIT (at offset 22)"},
	{name: "a plus sign in limit", src: "select * from t limit +1", err: "s4ql: not supported: + sign (at offset 22)"},
	{name: "null after a plus sign in limit", src: "select * from t limit +null", err: "s4ql: not supported: + sign (at offset 22)"},
	{name: "two minus signs in limit", src: "select * from t limit - -1", err: "s4ql: not supported: negative LIMIT (at offset 22)"},
	{name: "a negative string in limit", src: "select * from t limit -'a'", err: "s4ql: not supported: negative LIMIT (at offset 22)"},
	{name: "an infinite real in limit", src: "select * from t limit 1e999", err: "s4ql: not supported: LIMIT other than an integer (at offset 22)"},
	{name: "not in limit", src: "select * from t limit not 1", err: "s4ql: not supported: LIMIT of an expression (at offset 22)"},
	{name: "a real in limit", src: "select * from t limit 1.5", err: "s4ql: not supported: LIMIT other than an integer (at offset 22)"},
	{name: "a real with an integer value in limit", src: "select * from t limit 1.0", err: "s4ql: not supported: LIMIT other than an integer (at offset 22)"},
	{name: "a real with an exponent in limit", src: "select * from t limit 1e2", err: "s4ql: not supported: LIMIT other than an integer (at offset 22)"},
	{name: "a string in limit", src: "select * from t limit '5'", err: "s4ql: not supported: LIMIT other than an integer (at offset 22)"},
	{name: "a blob in limit", src: "select * from t limit x'05'", err: "s4ql: not supported: LIMIT other than an integer (at offset 22)"},
	{name: "a hex limit", src: "select * from t limit 0x5", err: "s4ql: not supported: hex literal (at offset 22)"},
	{name: "a hex limit with a capital X", src: "select * from t limit 0X5", err: "s4ql: not supported: hex literal (at offset 22)"},
	{name: "a limit outside 64 bits", src: "select * from t limit 9223372036854775808", err: "s4ql: not supported: integer outside 64 bits (at offset 22)"},
	{name: "a limit with a digit separator", src: "select * from t limit 1_0", err: "s4ql: not supported: number with a digit separator (at offset 22)"},
	{name: "the current time in limit", src: "select * from t limit current_time", err: "s4ql: not supported: LIMIT other than an integer (at offset 22)"},
	{name: "true in limit", src: "select * from t limit true", err: "s4ql: not supported: TRUE or FALSE (at offset 22)"},
	{name: "a column in limit", src: "select * from t limit v", err: "s4ql: not supported: LIMIT of an expression (at offset 22)"},
	{name: "a column in double quotes in limit", src: `select * from t limit "v"`, err: "s4ql: not supported: LIMIT of an expression (at offset 22)"},
	{name: "an expression in limit", src: "select * from t limit 1 + 1", err: "s4ql: not supported: LIMIT of an expression (at offset 22)"},
	{name: "a ~ in limit", src: "select * from t limit ~1", err: "s4ql: not supported: LIMIT of an expression (at offset 22)"},
	{name: "a function in limit", src: "select * from t limit abs(1)", err: "s4ql: not supported: LIMIT of an expression (at offset 22)"},
	{name: "a limit in parentheses", src: "select * from t limit (1)", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 22)"},
	{name: "limit with offset", src: "select * from t limit 1 offset 2", err: "s4ql: not supported: OFFSET (at offset 24)"},
	{name: "limit with an offset and a comma", src: "select * from t limit 2, 1", err: "s4ql: not supported: OFFSET (at offset 23)"},
	{name: "limit with an offset and a comma, the offset a string", src: "select * from t limit 'a', 1", err: "s4ql: not supported: LIMIT other than an integer (at offset 22)"},
	{name: "limit with a parameter and offset", src: "select * from t order by v limit ? offset ?", err: "s4ql: not supported: OFFSET (at offset 35)"},
	{name: "offset alone", src: "select * from t offset 2", err: `near "2": syntax error`},
	{name: "limit without a number", src: "select * from t limit", err: "incomplete input"},
	{name: "limit before order by", src: "select * from t limit 1 order by v", err: `near "order": syntax error`},
	{name: "limit twice", src: "select * from t limit 1 limit 2", err: `near "limit": syntax error`},
	{name: "order by and limit and a second statement", src: "select * from t order by v limit 1; select 1", err: "s4ql: not supported: second statement (at offset 36)"},

	// Slice 14: RETURNING on an insert, an update, and a delete.
	{name: "the insert of the roadmap's slice 14", src: "insert into t1 (v1, v2) values (?, ?) returning v1",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 50}, Table: name("t1", "t1", 12), Columns: []stmt.Name{name("v1", "v1", 16), name("v2", "v2", 20)},
			Values: []stmt.Term{param(1, 32), param(2, 35)}, Returning: ret(38, 50, name("v1", "v1", 48))}},
	{name: "the update of the roadmap's slice 14", src: "update t1 set v2 = ? where v1 = ? returning v1, v2",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 50}, Table: name("t1", "t1", 7), Set: []stmt.Assignment{set(name("v2", "v2", 14), param(1, 19))},
			Where: []stmt.Condition{cond(name("v1", "v1", 27), stmt.OpEqual, param(2, 32))}, Returning: ret(34, 50, name("v1", "v1", 44), name("v2", "v2", 48))}},
	{name: "the delete of the roadmap's slice 14", src: "delete from t1 where v1 = ? returning *",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 39}, Table: name("t1", "t1", 12), Where: []stmt.Condition{cond(name("v1", "v1", 21), stmt.OpEqual, param(1, 26))},
			Returning: ret(28, 39)}},
	{name: "the send of goqite's queue", src: "insert into goqite (queue, body, timeout, priority) values (?, ?, ?, ?) returning id",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 84}, Table: name("goqite", "goqite", 12),
			Columns: []stmt.Name{name("queue", "queue", 20), name("body", "body", 27), name("timeout", "timeout", 33), name("priority", "priority", 42)},
			Values:  []stmt.Term{param(1, 60), param(2, 63), param(3, 66), param(4, 69)}, Returning: ret(72, 84, name("id", "id", 82))}},
	{name: "returning in upper case after an insert without a list, with a name in double quotes, comments in every gap, and a semicolon",
		src: `INSERT INTO t VALUES (1)/*a*/RETURNING/*b*/"a b"/*c*/,/*d*/v;`,
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 61}, Table: name("t", "t", 12), Values: []stmt.Term{lit(stmt.Integer(1), 22, 23)},
			Returning: ret(29, 60, name(`"a b"`, "a b", 43), name("v", "v", 59))}},
	{name: "returning * after an insert", src: "insert into t (v) values (1) returning *",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 40}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{lit(stmt.Integer(1), 26, 27)},
			Returning: ret(29, 40)}},
	{name: "returning a column three times, as a select list can name it", src: "insert into t (v) values (1) returning v, V, v",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 46}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{lit(stmt.Integer(1), 26, 27)},
			Returning: ret(29, 46, name("v", "v", 39), name("V", "V", 42), name("v", "v", 45))}},
	{name: "returning a column that the list of the insert does not name", src: "insert into t (v) values (1) returning w",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 40}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{lit(stmt.Integer(1), 26, 27)},
			Returning: ret(29, 40, name("w", "w", 39))}},
	{name: "returning a negative zero, whose sign SQLite keeps in a REAL column", src: "insert into t (v) values (-0.0) returning v",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 43}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{lit(stmt.Real(math.Copysign(0, -1)), 26, 30)},
			Returning: ret(32, 43, name("v", "v", 42))}},
	{name: "returning a column named * in double quotes", src: `insert into t (v) values (1) returning "*"`,
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 42}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{lit(stmt.Integer(1), 26, 27)},
			Returning: ret(29, 42, name(`"*"`, "*", 39))}},
	{name: "returning * after set", src: "update t set v = 1 returning *",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 30}, Table: name("t", "t", 7), Set: []stmt.Assignment{set(name("v", "v", 13), lit(stmt.Integer(1), 17, 18))},
			Returning: ret(19, 30)}},
	{name: "returning after the where of an update", src: "update t set v = 1 where v = 1 returning v",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 42}, Table: name("t", "t", 7), Set: []stmt.Assignment{set(name("v", "v", 13), lit(stmt.Integer(1), 17, 18))},
			Where: []stmt.Condition{cond(name("v", "v", 25), stmt.OpEqual, lit(stmt.Integer(1), 29, 30))}, Returning: ret(31, 42, name("v", "v", 41))}},
	{name: "returning * after a delete", src: "delete from t returning *",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 25}, Table: name("t", "t", 12), Returning: ret(14, 25)}},
	{name: "returning after the where of a delete", src: "delete from t where v = 1 returning *",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 37}, Table: name("t", "t", 12), Where: []stmt.Condition{cond(name("v", "v", 20), stmt.OpEqual, lit(stmt.Integer(1), 24, 25))},
			Returning: ret(26, 37)}},
	{name: "returning after a value on the left in the where of a delete", src: "delete from t where 5 < v returning v",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 37}, Table: name("t", "t", 12), Where: []stmt.Condition{condFirst(name("v", "v", 24), stmt.OpGreater, lit(stmt.Integer(5), 20, 21))},
			Returning: ret(26, 37, name("v", "v", 36))}},
	{name: "returning columns named by keywords and rowid", src: "delete from t returning abort, key, rowid",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 41}, Table: name("t", "t", 12), Returning: ret(14, 41, name("abort", "abort", 24), name("key", "key", 31), name("rowid", "rowid", 36))}},
	{name: "an expression in returning", src: "insert into t (v) values (1) returning v + 1",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 44}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{lit(stmt.Integer(1), 26, 27)}, Returning: retOf(29, 44, []stmt.ResultColumn{{Value: ex(eop(stmt.ExprAdd, 39, 44, ec("v", 39), ev(stmt.Integer(1), 43, 44)), 39, 44), Text: "v + 1"}})}},
	{name: "an expression after a column in returning", src: "insert into t (v) values (1) returning v, v + 1",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 47}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{lit(stmt.Integer(1), 26, 27)}, Returning: retOf(29, 47, []stmt.ResultColumn{{Column: name("v", "v", 39)}, {Value: ex(eop(stmt.ExprAdd, 42, 47, ec("v", 42), ev(stmt.Integer(1), 46, 47)), 42, 47), Text: "v + 1"}})}},
	{name: "a function that is not supported in returning", src: "insert into t (v) values (1) returning sign(v)", err: "s4ql: not supported: function that s4ql does not have; return the column and compute the value in the application (at offset 39)"},
	{name: "a function in returning", src: "insert into t (v) values (1) returning lower(v)",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 47}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{lit(stmt.Integer(1), 26, 27)}, Returning: retOf(29, 47, []stmt.ResultColumn{{Value: ex(ecall(stmt.FuncLower, 39, 47, ec("v", 45)), 39, 47), Text: "lower(v)"}})}},
	{name: "an integer in returning", src: "insert into t (v) values (1) returning 1",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 40}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{lit(stmt.Integer(1), 26, 27)}, Returning: retOf(29, 40, []stmt.ResultColumn{{Value: lit(stmt.Integer(1), 39, 40), Text: "1"}})}},
	{name: "null in returning", src: "insert into t (v) values (1) returning null",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 43}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{lit(stmt.Integer(1), 26, 27)}, Returning: retOf(29, 43, []stmt.ResultColumn{{Value: lit(stmt.Null{}, 39, 43), Text: "null"}})}},
	{name: "a string in returning", src: "insert into t (v) values (1) returning 'v'",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 42}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{lit(stmt.Integer(1), 26, 27)}, Returning: retOf(29, 42, []stmt.ResultColumn{{Value: lit(stmt.Text("v"), 39, 42), Text: "'v'"}})}},
	{name: "a parameter in returning", src: "insert into t (v) values (?) returning ?",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 40}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{param(1, 26)}, Returning: retOf(29, 40, []stmt.ResultColumn{{Value: param(2, 39), Text: "?"}})}},
	{name: "a parameter in returning after a parameter in where", src: "delete from t where v = ? returning ?",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 37}, Table: name("t", "t", 12), Where: []stmt.Condition{cond(name("v", "v", 20), stmt.OpEqual, param(1, 24))}, Returning: retOf(26, 37, []stmt.ResultColumn{{Value: param(2, 36), Text: "?"}})}},
	{name: "an alias with as in returning", src: "insert into t (v) values (1) returning v as x",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 45}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{lit(stmt.Integer(1), 26, 27)}, Returning: retOf(29, 45, []stmt.ResultColumn{{Column: name("v", "v", 39), Alias: name("x", "x", 44)}})}},
	{name: "an alias in returning", src: "insert into t (v) values (1) returning v x", err: "s4ql: not supported: alias without AS in RETURNING; write AS before it (at offset 41)"},
	{name: "a column with its table in returning", src: "update t set v = 1 returning t.v",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 32}, Table: name("t", "t", 7), Set: []stmt.Assignment{set(name("v", "v", 13), lit(stmt.Integer(1), 17, 18))}, Returning: stmt.Returning{Span: stmt.Span{Start: 19, End: 32}, Columns: []stmt.Name{stmt.Name{Raw: "t.v", Value: "v", Offset: 29, Qualifier: "t"}}, Qualified: true}}},
	{name: "the columns of the table with its name in returning", src: "update t set v = 1 returning t.*", err: "s4ql: not supported: * of a table in RETURNING; write * (at offset 29)"},
	{name: "a column with its schema and table in returning", src: "delete from t returning main.t.v", err: "s4ql: not supported: column with the name of a table (at offset 24)"},
	{name: "a column of excluded in returning", src: "delete from t returning excluded.v",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 34}, Table: name("t", "t", 12), Returning: stmt.Returning{Span: stmt.Span{Start: 14, End: 34}, Columns: []stmt.Name{stmt.Name{Raw: "excluded.v", Value: "v", Offset: 24, Qualifier: "excluded"}}, Qualified: true}}},
	{name: "a column in parentheses in returning", src: "delete from t returning (v)", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 24)"},
	{name: "collate in returning", src: "delete from t returning v collate nocase", err: "s4ql: not supported: COLLATE (at offset 24)"},
	{name: "* and a column in returning", src: "delete from t returning *, v",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 28}, Table: name("t", "t", 12), Returning: retOf(14, 28, []stmt.ResultColumn{{Star: true}, {Column: name("v", "v", 27)}})}},
	{name: "a column and * in returning", src: "delete from t returning v, *",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 28}, Table: name("t", "t", 12), Returning: retOf(14, 28, []stmt.ResultColumn{{Column: name("v", "v", 24)}, {Star: true}})}},
	{name: "* twice in returning", src: "delete from t returning *, *",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 28}, Table: name("t", "t", 12), Returning: retOf(14, 28, []stmt.ResultColumn{{Star: true}, {Star: true}})}},
	{name: "true in returning", src: "delete from t returning true", err: "s4ql: not supported: TRUE or FALSE (at offset 24)"},
	{name: "false after a column in returning", src: "delete from t returning v, false", err: "s4ql: not supported: TRUE or FALSE (at offset 27)"},
	{name: "a name in brackets in returning", src: "delete from t returning [v]", err: "s4ql: not supported: name in brackets (at offset 24)"},
	{name: "a name in backticks in returning", src: "delete from t returning `v`", err: "s4ql: not supported: name in backticks (at offset 24)"},
	{name: "an empty name in returning", src: `delete from t returning ""`, err: "s4ql: not supported: empty name (at offset 24)"},
	{name: "returning after an upsert without a target", src: "insert into t (v) values (1) on conflict do nothing returning *",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 63}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Span: stmt.Span{Start: 26, End: 27}, Value: stmt.Integer(1)}},
			Conflict: stmt.Conflict{Span: stmt.Span{Start: 29, End: 51}, Action: stmt.DoNothing}, Returning: stmt.Returning{Span: stmt.Span{Start: 52, End: 63}}}},
	{name: "returning after default values", src: "insert into t default values returning *", err: "s4ql: not supported: DEFAULT VALUES; name one column and give its default in VALUES, and leave the others out (at offset 14)"},
	{name: "returning after a second row", src: "insert into t (v) values (1), (2) returning *",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 45}, Table: name("t", "t", 12), Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{{Value: stmt.Integer(1), Span: stmt.Span{Start: 26, End: 27}}}, More: [][]stmt.Term{{{Value: stmt.Integer(2), Span: stmt.Span{Start: 31, End: 32}}}}, Returning: stmt.Returning{Span: stmt.Span{Start: 34, End: 45}}}},
	{name: "returning after update or replace", src: "update or replace t set v = 1 returning *", err: "s4ql: not supported: UPDATE OR (at offset 7)"},
	{name: "returning after update from", src: "update t set v = 1 from u returning *", err: "s4ql: not supported: FROM clause (at offset 19)"},
	{name: "returning after with", src: "with x as (select 1) delete from t returning *", err: "s4ql: not supported: WITH clause; run its SELECT as a statement of its own and give what it reads as arguments (at offset 0)"},
	{name: "returning after explain", src: "explain delete from t returning *", err: "s4ql: not supported: EXPLAIN (at offset 0)"},
	{name: "returning and a second statement", src: "delete from t returning *; select 1", err: "s4ql: not supported: second statement (at offset 27)"},
	{name: "returning without a column", src: "insert into t (v) values (1) returning", err: "incomplete input"},
	{name: "returning without a column before a semicolon", src: "insert into t (v) values (1) returning;", err: `near ";": syntax error`},
	{name: "returning with a comma and no column after it", src: "delete from t returning v,", err: "incomplete input"},
	{name: "returning twice", src: "delete from t returning v returning w", err: `near "returning": syntax error`},
	{name: "returning distinct", src: "delete from t returning distinct v", err: `near "distinct": syntax error`},
	{name: "returning before the where of an update", src: "update t set v = 1 returning v where v = 1", err: `near "where": syntax error`},
	{name: "returning before the where of a delete", src: "delete from t returning * where v = 1", err: `near "where": syntax error`},
	{name: "order by after returning", src: "update t set v = 1 returning v order by v", err: `near "order": syntax error`},
	{name: "returning after a select", src: "select * from t returning *", err: `near "returning": syntax error`},
	{name: "returning after a create table", src: "create table t (v int primary key) strict, without rowid returning *", err: `near "returning": syntax error`},
	{name: "returning after a drop table", src: "drop table t returning *", err: `near "returning": syntax error`},
	{name: "returning after a create index", src: "create index i on t (v) returning *", err: `near "returning": syntax error`},
	{name: "returning after a drop index", src: "drop index i returning *", err: `near "returning": syntax error`},
	{name: "returning in a trigger", src: "create trigger r after insert on t begin delete from t returning *; end", err: `near "returning": syntax error`},

	// Slice 15: a scalar subquery as the value of a comparison in a WHERE.
	{name: "the receive of goqite's queue without the arithmetic in set", src: "update goqite set timeout = ? where queue = ? and id = (select id from goqite where queue = ? and ? >= timeout and received < ? order by priority desc, created limit 1) returning id, body, received",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 197}, Table: name("goqite", "goqite", 7), Set: []stmt.Assignment{set(name("timeout", "timeout", 18), param(1, 28))},
			Where:     []stmt.Condition{cond(name("queue", "queue", 36), stmt.OpEqual, param(2, 44)), cond(name("id", "id", 50), stmt.OpEqual, sub(1, 55, 168))},
			Returning: ret(169, 197, name("id", "id", 179), name("body", "body", 183), name("received", "received", 189)),
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 56, End: 167}, Table: name("goqite", "goqite", 71), Columns: []stmt.Name{name("id", "id", 63)}, Where: []stmt.Condition{
				cond(name("queue", "queue", 84), stmt.OpEqual, param(3, 92)), condFirst(name("timeout", "timeout", 103), stmt.OpLessOrEqual, param(4, 98)),
				cond(name("received", "received", 115), stmt.OpLess, param(5, 126))},
				OrderBy: []stmt.OrderColumn{oc(name("priority", "priority", 137), true), oc(name("created", "created", 152), false)}, Limit: lit(stmt.Integer(1), 166, 167)}}}},
	{name: "a subquery on the right of a column", src: "select * from t where k = (select k from u)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 43}, Table: name("t", "t", 14), Where: []stmt.Condition{cond(name("k", "k", 22), stmt.OpEqual, sub(1, 26, 43))},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 27, End: 42}, Table: name("u", "u", 41), Columns: []stmt.Name{name("k", "k", 34)}}}}},
	{name: "a subquery on the left of a column, with a parameter", src: "select v from t where (select k from u where x = ?) < k",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 55}, Table: name("t", "t", 14), Columns: []stmt.Name{name("v", "v", 7)}, Where: []stmt.Condition{condFirst(name("k", "k", 54), stmt.OpGreater, sub(1, 22, 51))},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 23, End: 50}, Table: name("u", "u", 37), Columns: []stmt.Name{name("k", "k", 30)}, Where: []stmt.Condition{cond(name("x", "x", 45), stmt.OpEqual, param(1, 49))}}}}},
	{name: "a subquery with every spelling of = and !=", src: "select * from t where a = (select a from u) and b == (select b from u) and c != (select c from u) and d <> (select d from u)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 124}, Table: name("t", "t", 14), Where: []stmt.Condition{
			cond(name("a", "a", 22), stmt.OpEqual, sub(1, 26, 43)), cond(name("b", "b", 48), stmt.OpEqual, sub(2, 53, 70)),
			cond(name("c", "c", 75), stmt.OpNotEqual, sub(3, 80, 97)), cond(name("d", "d", 102), stmt.OpNotEqual, sub(4, 107, 124))},
			Subqueries: []stmt.Select{
				{Span: stmt.Span{Start: 27, End: 42}, Table: name("u", "u", 41), Columns: []stmt.Name{name("a", "a", 34)}},
				{Span: stmt.Span{Start: 54, End: 69}, Table: name("u", "u", 68), Columns: []stmt.Name{name("b", "b", 61)}},
				{Span: stmt.Span{Start: 81, End: 96}, Table: name("u", "u", 95), Columns: []stmt.Name{name("c", "c", 88)}},
				{Span: stmt.Span{Start: 108, End: 123}, Table: name("u", "u", 122), Columns: []stmt.Name{name("d", "d", 115)}}}}},
	{name: "a subquery with every operator of an order in a delete", src: "delete from t where e < (select e from u) and f <= (select f from u) and g > (select g from u) and h >= (select h from u)",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 121}, Table: name("t", "t", 12), Where: []stmt.Condition{
			cond(name("e", "e", 20), stmt.OpLess, sub(1, 24, 41)), cond(name("f", "f", 46), stmt.OpLessOrEqual, sub(2, 51, 68)),
			cond(name("g", "g", 73), stmt.OpGreater, sub(3, 77, 94)), cond(name("h", "h", 99), stmt.OpGreaterOrEqual, sub(4, 104, 121))},
			Subqueries: []stmt.Select{
				{Span: stmt.Span{Start: 25, End: 40}, Table: name("u", "u", 39), Columns: []stmt.Name{name("e", "e", 32)}},
				{Span: stmt.Span{Start: 52, End: 67}, Table: name("u", "u", 66), Columns: []stmt.Name{name("f", "f", 59)}},
				{Span: stmt.Span{Start: 78, End: 93}, Table: name("u", "u", 92), Columns: []stmt.Name{name("g", "g", 85)}},
				{Span: stmt.Span{Start: 105, End: 120}, Table: name("u", "u", 119), Columns: []stmt.Name{name("h", "h", 112)}}}}},
	{name: "the parameters of a subquery numbered with those before and after it, in the order of the text",
		src: "select * from t where a = ? and b = (select b from u where c = ? and ? < d order by e limit ?) and f = ? order by g limit ?",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 123}, Table: name("t", "t", 14), Where: []stmt.Condition{
			cond(name("a", "a", 22), stmt.OpEqual, param(1, 26)), cond(name("b", "b", 32), stmt.OpEqual, sub(1, 36, 94)), cond(name("f", "f", 99), stmt.OpEqual, param(5, 103))},
			OrderBy: []stmt.OrderColumn{oc(name("g", "g", 114), false)}, Limit: param(6, 122),
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 37, End: 93}, Table: name("u", "u", 51), Columns: []stmt.Name{name("b", "b", 44)}, Where: []stmt.Condition{
				cond(name("c", "c", 59), stmt.OpEqual, param(2, 63)), condFirst(name("d", "d", 73), stmt.OpGreater, param(3, 69))},
				OrderBy: []stmt.OrderColumn{oc(name("e", "e", 84), false)}, Limit: param(4, 92)}}}},
	{name: "a parameter after a subquery without one", src: "select * from t where k = (select k from u) and v = ?",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 53}, Table: name("t", "t", 14), Where: []stmt.Condition{
			cond(name("k", "k", 22), stmt.OpEqual, sub(1, 26, 43)), cond(name("v", "v", 48), stmt.OpEqual, param(1, 52))},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 27, End: 42}, Table: name("u", "u", 41), Columns: []stmt.Name{name("k", "k", 34)}}}}},
	{name: "a subquery of *", src: "select * from t where k = (select * from u)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 43}, Table: name("t", "t", 14), Where: []stmt.Condition{cond(name("k", "k", 22), stmt.OpEqual, sub(1, 26, 43))},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 27, End: 42}, Table: name("u", "u", 41)}}}},
	{name: "a subquery in upper case, with names in double quotes, comments in every gap, and a semicolon",
		src: `SELECT * FROM t WHERE "a b" = /*x*/(/*y*/SELECT/*z*/"c d"/**/FROM/**/"U"/*w*/)/*v*/;`,
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 84}, Table: name("t", "t", 14), Where: []stmt.Condition{cond(name(`"a b"`, "a b", 22), stmt.OpEqual, sub(1, 35, 78))},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 41, End: 72}, Table: name(`"U"`, "U", 69), Columns: []stmt.Name{name(`"c d"`, "c d", 52)}}}}},
	{name: "a subquery of the table of a delete", src: "delete from t where k = (select k from t order by k desc limit 1)",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 65}, Table: name("t", "t", 12), Where: []stmt.Condition{cond(name("k", "k", 20), stmt.OpEqual, sub(1, 24, 65))},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 25, End: 64}, Table: name("t", "t", 39), Columns: []stmt.Name{name("k", "k", 32)},
				OrderBy: []stmt.OrderColumn{oc(name("k", "k", 50), true)}, Limit: lit(stmt.Integer(1), 63, 64)}}}},
	{name: "a subquery with tests for NULL in an update", src: "update t set v = 1 where w is null and k = (select k from u where x is not null)",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 80}, Table: name("t", "t", 7), Set: []stmt.Assignment{set(name("v", "v", 13), lit(stmt.Integer(1), 17, 18))},
			Where: []stmt.Condition{cond(name("w", "w", 25), stmt.OpIsNull, stmt.Term{}), cond(name("k", "k", 39), stmt.OpEqual, sub(1, 43, 80))},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 44, End: 79}, Table: name("u", "u", 58), Columns: []stmt.Name{name("k", "k", 51)},
				Where: []stmt.Condition{cond(name("x", "x", 66), stmt.OpIsNotNull, stmt.Term{})}}}}},
	{name: "a subquery with limit 0, which gives NULL", src: "select * from t where k = (select k from u limit 0)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 51}, Table: name("t", "t", 14), Where: []stmt.Condition{cond(name("k", "k", 22), stmt.OpEqual, sub(1, 26, 51))},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 27, End: 50}, Table: name("u", "u", 41), Columns: []stmt.Name{name("k", "k", 34)}, Limit: lit(stmt.Integer(0), 49, 50)}}}},
	{name: "a subquery of names that are keywords, with a negative literal", src: "select * from t where abort = (select key from abort where x = -1)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 66}, Table: name("t", "t", 14), Where: []stmt.Condition{cond(name("abort", "abort", 22), stmt.OpEqual, sub(1, 30, 66))},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 31, End: 65}, Table: name("abort", "abort", 47), Columns: []stmt.Name{name("key", "key", 38)},
				Where: []stmt.Condition{cond(name("x", "x", 59), stmt.OpEqual, lit(stmt.Integer(-1), 63, 65))}}}}},
	{name: "a subquery in the where of a subquery", src: "select * from t where k = (select k from u where x = (select x from w))", err: "s4ql: not supported: subquery in a subquery, where s4ql runs one level; run the inner SELECT as a statement of its own first, and write what it gives as arguments, or, where it names a column outside it, read the rows of the statement first, without the subquery and any LIMIT, DISTINCT, GROUP BY, or aggregate, and run the SELECT around it for each of them in the same transaction, after any WITH of the statement, and with the columns of the row as arguments (at offset 53)"},
	{name: "a subquery on the left in the where of a subquery", src: "select * from t where k = (select k from u where (select x from w) < x)", err: "s4ql: not supported: subquery in a subquery, where s4ql runs one level; run the inner SELECT as a statement of its own first, and write what it gives as arguments, or, where it names a column outside it, read the rows of the statement first, without the subquery and any LIMIT, DISTINCT, GROUP BY, or aggregate, and run the SELECT around it for each of them in the same transaction, after any WITH of the statement, and with the columns of the row as arguments (at offset 49)"},
	{name: "a subquery after a sign in the where of a subquery", src: "select * from t where k = (select k from u where x = -(select x from w))", err: "s4ql: not supported: subquery after a sign (at offset 54)"},
	{name: "a subquery after is in the where of a subquery", src: "select * from t where k = (select k from u where x is (select x from w))", err: "s4ql: not supported: IS with a value other than NULL (at offset 54)"},
	{name: "a subquery in from in a subquery", src: "select * from t where k = (select k from (select k from u))", err: "s4ql: not supported: subquery in FROM of a subquery; run the outer subquery in a statement of its own, and give its value as an argument, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments (at offset 41)"},
	{name: "in with a subquery", src: "select * from t where k in (select k from u)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 44}, Table: name("t", "t", 14), Where: []stmt.Condition{condSet(name("k", "k", 22), stmt.OpIn, 1, 27, 44)},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 28, End: 43}, Set: true, Table: name("u", "u", 42), Columns: []stmt.Name{name("k", "k", 35)}}}}},
	{name: "not in with a subquery", src: "select * from t where k not in (select k from u)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 48}, Table: name("t", "t", 14), Where: []stmt.Condition{condSet(name("k", "k", 22), stmt.OpNotIn, 1, 31, 48)},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 32, End: 47}, Set: true, Table: name("u", "u", 46), Columns: []stmt.Name{name("k", "k", 39)}}}}},
	{name: "in with a subquery of an expression, after an expression, with the parameters of each in the order of the text",
		src: "delete from t where k + ? in (select v + ? from u where w > ?) and k = ?",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 72}, Table: name("t", "t", 12), Where: []stmt.Condition{
			{Expression: eop(stmt.ExprAdd, 20, 25, ec("k", 20), ep(1, 24)), Operator: stmt.OpIn, Value: sub(1, 29, 62)}, cond(name("k", "k", 67), stmt.OpEqual, param(4, 71))},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 30, End: 61}, Set: true, Table: name("u", "u", 48),
				Results: []stmt.ResultColumn{{Value: ex(eop(stmt.ExprAdd, 37, 42, ec("v", 37), ep(2, 41)), 37, 42), Text: "v + ?"}},
				Where:   []stmt.Condition{cond(name("w", "w", 56), stmt.OpGreater, param(3, 60))}}}}},
	{name: "in with a subquery of two columns, which SQLite refuses once it has the names", src: "update t set v = 1 where k in (select k, x from u)",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 50}, Table: name("t", "t", 7), Set: []stmt.Assignment{set(name("v", "v", 13), lit(stmt.Integer(1), 17, 18))},
			Where:      []stmt.Condition{condSet(name("k", "k", 25), stmt.OpIn, 1, 30, 50)},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 31, End: 49}, Set: true, Table: name("u", "u", 48), Columns: []stmt.Name{name("k", "k", 38), name("x", "x", 41)}}}}},
	{name: "in with a subquery in having", src: "select k from t group by k having k in (select k from u where v = ?) or k = ?",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 77}, Table: name("t", "t", 14), Results: []stmt.ResultColumn{{Column: name("k", "k", 7)}}, GroupBy: []stmt.Expression{ec("k", 25)}, GroupOffsets: []int{25}, GroupResults: []int{0},
			Having: []stmt.Expression{{Kind: stmt.ExprOr, Span: stmt.Span{Start: 34, End: 77}, Operands: []stmt.Expression{
				{Kind: stmt.ExprIn, Operator: stmt.OpIn, Subquery: 1, Operands: []stmt.Expression{ec("k", 34)}, Span: stmt.Span{Start: 34, End: 68}},
				{Kind: stmt.ExprCompare, Operator: stmt.OpEqual, Operands: []stmt.Expression{ec("k", 72), ep(2, 76)}, Span: stmt.Span{Start: 72, End: 77}}}}},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 40, End: 67}, Set: true, Table: name("u", "u", 54), Columns: []stmt.Name{name("k", "k", 47)},
				Where: []stmt.Condition{cond(name("v", "v", 62), stmt.OpEqual, param(1, 66))}}}}},
	{name: "a row value before in with a subquery", src: "select * from t where (k, v) in (select k, v from u)", err: "s4ql: not supported: row value before IN; run the subquery as a statement of its own first, and compare its columns with those of each row, as in (a = ? AND b = ?) OR (a = ? AND b = ?) (at offset 22)"},
	{name: "a row value before not in with a subquery", src: "select * from t where (k, v) not in (select k, v from u)", err: "s4ql: not supported: row value before IN; run the subquery as a statement of its own first, and compare its columns with those of each row, as in (a <> ? OR b <> ?) AND (a <> ? OR b <> ?) (at offset 22)"},
	{name: "in with a subquery in a scalar subquery", src: "select * from t where k = (select k from u where x in (select x from w))", err: "s4ql: not supported: IN of a subquery in a subquery; run the inner SELECT as a statement of its own first, and write its values in the list, or, where it names a column outside it, read the rows of the statement first, without the subquery and any LIMIT, DISTINCT, GROUP BY, or aggregate, and run the SELECT around it for each of them in the same transaction, after any WITH of the statement, and with the columns of the row as arguments (at offset 49)"},
	{name: "in with a subquery in exists", src: "select * from t where exists (select k from u where x in (select x from w))", err: "s4ql: not supported: IN of a subquery in a subquery; run the inner SELECT as a statement of its own first, and write its values in the list, or, where it names a column outside it, read the rows of the statement first, without the subquery and any LIMIT, DISTINCT, GROUP BY, or aggregate, and run the SELECT around it for each of them in the same transaction, after any WITH of the statement, and with the columns of the row as arguments (at offset 52)"},
	{name: "in with a subquery in one of in", src: "select * from t where k in (select k from u where x in (select x from w))", err: "s4ql: not supported: IN of a subquery in a subquery; run the inner SELECT as a statement of its own first, and write its values in the list, or, where it names a column outside it, read the rows of the statement first, without the subquery and any LIMIT, DISTINCT, GROUP BY, or aggregate, and run the SELECT around it for each of them in the same transaction, after any WITH of the statement, and with the columns of the row as arguments (at offset 50)"},
	{name: "a scalar subquery in one of in", src: "select * from t where k in (select k from u where x = (select x from w))", err: "s4ql: not supported: subquery in a subquery, where s4ql runs one level; run the inner SELECT as a statement of its own first, and write what it gives as arguments, or, where it names a column outside it, read the rows of the statement first, without the subquery and any LIMIT, DISTINCT, GROUP BY, or aggregate, and run the SELECT around it for each of them in the same transaction, after any WITH of the statement, and with the columns of the row as arguments (at offset 54)"},
	{name: "exists in a subquery of in", src: "select * from t where k in (select k from u where exists (select x from w))", err: "s4ql: not supported: subquery in a subquery, where s4ql runs one level; run the inner SELECT as a statement of its own first, and write what it gives as arguments, or, where it names a column outside it, read the rows of the statement first, without the subquery and any LIMIT, DISTINCT, GROUP BY, or aggregate, and run the SELECT around it for each of them in the same transaction, after any WITH of the statement, and with the columns of the row as arguments (at offset 50)"},
	{name: "in with a subquery in do update", src: "insert into t values (1) on conflict (k) do update set v = 1 where k in (select k from u)", err: "s4ql: not supported: IN of a subquery in DO UPDATE; write one INSERT for each row, and before each, in the same transaction, run the subquery as a statement of its own, with the values of its row for the columns of excluded and those of the row that it meets, read by its key, for the columns of the table, as arguments, and write its values in the list (at offset 67)"},
	{name: "in with a subquery in set", src: "update t set v = k in (select k from u)", err: "s4ql: not supported: IN of a subquery in SET; select the keys of the rows for each value first, then write one UPDATE for each value, with its keys in WHERE, in one transaction (at offset 17)"},
	{name: "in with a union", src: "select * from t where k in (select k from u union all select k from w)", err: "s4ql: not supported: compound SELECT in a subquery of IN; write one IN for each SELECT, joined by OR (at offset 22)"},
	{name: "not in with a union", src: "select * from t where k not in (select k from u union select k from w)", err: "s4ql: not supported: compound SELECT in a subquery of NOT IN; write one NOT IN for each SELECT, joined by AND (at offset 22)"},
	{name: "in with a union and a limit", src: "select * from t where k in (select k from u union select k from w limit 1)", err: "s4ql: not supported: compound SELECT in a subquery of IN; run each SELECT as a statement of its own first, combine their rows in the application, and write the values in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments (at offset 22)"},
	{name: "in with an except", src: "select * from t where k in (select k from u except select k from w)", err: "s4ql: not supported: compound SELECT in a subquery of IN; run each SELECT as a statement of its own first, combine their rows in the application, and write the values in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments (at offset 22)"},
	{name: "in with values", src: "select * from t where k in (values (1), (2))", err: "s4ql: not supported: IN of VALUES; write the values in the list, as in x IN (1, 2) (at offset 22)"},
	{name: "in with a select without from", src: "select * from t where k in (select 1)", err: "s4ql: not supported: IN of a SELECT without FROM; write the value in the list, as in x IN (1) (at offset 22)"},
	{name: "in with a select without from and with where", src: "select * from t where k in (select 1 where 1 = 0)", err: "s4ql: not supported: IN of a SELECT without FROM and with WHERE, GROUP BY, HAVING, or LIMIT; decide in the application whether it gives its value, and write the value, if it does, in the list, as in x IN (1) (at offset 22)"},
	{name: "in with a select without from and with having", src: "select * from t where k in (select 1 having count(*) > 1)", err: "s4ql: not supported: IN of a SELECT without FROM and with WHERE, GROUP BY, HAVING, or LIMIT; decide in the application whether it gives its value, and write the value, if it does, in the list, as in x IN (1) (at offset 22)"},
	{name: "in with a select without from and with limit", src: "select * from t where k in (select 1 limit 0)", err: "s4ql: not supported: IN of a SELECT without FROM and with WHERE, GROUP BY, HAVING, or LIMIT; decide in the application whether it gives its value, and write the value, if it does, in the list, as in x IN (1) (at offset 22)"},
	{name: "in with a table in do update", src: "insert into t values (1) on conflict (k) do update set v = 1 where k in u", err: "s4ql: not supported: IN of a table; run a SELECT of its column as a statement of its own first, and write the values in the list (at offset 67)"},
	{name: "in with a table in a subquery of in", src: "select * from t where k in (select k from u where x in w)", err: "s4ql: not supported: IN of a table; run a SELECT of its column as a statement of its own first, and write the values in the list (at offset 50)"},
	{name: "in with a subquery in having with not", src: "select k from t group by k having not k in (select k from u)", err: "s4ql: not supported: NOT operator; write the opposite operator: = and <>, < and >=, > and <=, IS NULL and IS NOT NULL, IN and NOT IN are opposites (at offset 34)"},
	{name: "in with a subquery that orders by an aggregate without a limit", src: "select * from t where k in (select k from u group by k order by count(*))", err: "s4ql: not supported: ORDER BY an aggregate in a subquery of IN without LIMIT; leave out ORDER BY, which decides nothing there (at offset 55)"},
	{name: "not exists", src: "select * from t where not exists (select k from u)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 50}, Table: name("t", "t", 14),
			Where:      []stmt.Condition{{Operator: stmt.OpExists, Not: true, Value: stmt.Term{Subquery: 1, Span: stmt.Span{Start: 26, End: 50}}}},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 34, End: 49}, Table: name("u", "u", 48), Columns: []stmt.Name{name("k", "k", 41)}}}}},
	{name: "not of exists in parentheses", src: "select * from t where not (exists (select k from u))",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 52}, Table: name("t", "t", 14),
			Where:      []stmt.Condition{{Operator: stmt.OpExists, Not: true, Value: stmt.Term{Subquery: 1, Span: stmt.Span{Start: 27, End: 51}}}},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 35, End: 50}, Table: name("u", "u", 49), Columns: []stmt.Name{name("k", "k", 42)}}}}},
	{name: "not exists in do update", src: "insert into t values (1, 2) on conflict (k) do update set v = 1 where not exists (select k from u)", err: "s4ql: not supported: NOT EXISTS in DO UPDATE; write one INSERT for each row, and before each, in the same transaction, run the subquery as a statement of its own, with the values of its row for the columns of excluded and those of the row that it meets, read by its key, for the columns of the table, as arguments, and write ? = 0, with 1 for the parameter if it gives a row, and 0 if not (at offset 70)"},
	{name: "a subquery in the select list", src: "select (select k from u) from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 31}, Table: name("t", "t", 30),
			Results:    []stmt.ResultColumn{{Value: stmt.Term{Expression: stmt.Expression{Kind: stmt.ExprSubquery, Subquery: 1, Span: stmt.Span{Start: 7, End: 24}}, Span: stmt.Span{Start: 7, End: 24}}, Text: "(select k from u)"}},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 8, End: 23}, Table: name("u", "u", 22), Columns: []stmt.Name{name("k", "k", 15)}}}}},
	{name: "a subquery of a column in set", src: "update t set v = (select k from u)",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 34}, Table: name("t", "t", 7),
			Set:        []stmt.Assignment{set(name("v", "v", 13), stmt.Term{Subquery: 1, Span: stmt.Span{Start: 17, End: 34}})},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 18, End: 33}, Table: name("u", "u", 32), Columns: []stmt.Name{name("k", "k", 25)}}}}},
	{name: "a subquery in values", src: "insert into t (v) values ((select k from u))", err: "s4ql: not supported: subquery; run its SELECT as a statement of its own, in the same transaction, and pass the value as a ? (at offset 26)"},
	{name: "a subquery of a column in order by", src: "select * from t order by (select k from u)", err: "s4ql: not supported: subquery in ORDER BY; leave out the term, or, if the subquery names a column of the statement, select it with an alias, and order by the alias (at offset 25)"},
	{name: "a subquery in limit", src: "select * from t limit (select 1)", err: "s4ql: not supported: LIMIT of an expression (at offset 22)"},
	{name: "a subquery in IN in returning", src: "delete from t returning v in ((select k from u), 2)", err: "s4ql: not supported: subquery in RETURNING; return each column of the changed row that it names, and run it as a SELECT of its own after the statement, in the same transaction, with those values as arguments; where it reads the table that the statement changes, change one row with each statement, since SQLite runs it after the change of each row (at offset 30)"},
	{name: "IN of a subquery in returning", src: "delete from t returning v in (select k from u)", err: "s4ql: not supported: subquery in RETURNING; return each column of the changed row that it names, and run it as a SELECT of its own after the statement, in the same transaction, with those values as arguments; where it reads the table that the statement changes, change one row with each statement, since SQLite runs it after the change of each row (at offset 24)"},
	{name: "a subquery after a sign in returning", src: "delete from t returning -(select k from u)", err: "s4ql: not supported: subquery in RETURNING; return each column of the changed row that it names, and run it as a SELECT of its own after the statement, in the same transaction, with those values as arguments; where it reads the table that the statement changes, change one row with each statement, since SQLite runs it after the change of each row (at offset 25)"},
	{name: "NOT EXISTS in returning", src: "delete from t returning not exists (select k from u)", err: "s4ql: not supported: subquery in RETURNING; return each column of the changed row that it names, and run it as a SELECT of its own after the statement, in the same transaction, with those values as arguments; where it reads the table that the statement changes, change one row with each statement, since SQLite runs it after the change of each row (at offset 24)"},
	{name: "NOT of a subquery in returning", src: "delete from t returning not (select k from u)", err: "s4ql: not supported: subquery in RETURNING; return each column of the changed row that it names, and run it as a SELECT of its own after the statement, in the same transaction, with those values as arguments; where it reads the table that the statement changes, change one row with each statement, since SQLite runs it after the change of each row (at offset 24)"},
	{name: "IN of a subquery in the condition of a CASE in returning", src: "delete from t returning case when v in (select k from u) then 1 end", err: "s4ql: not supported: subquery in RETURNING; return each column of the changed row that it names, and run it as a SELECT of its own after the statement, in the same transaction, with those values as arguments; where it reads the table that the statement changes, change one row with each statement, since SQLite runs it after the change of each row (at offset 34)"},
	{name: "IN of a subquery in a coalesce in returning", src: "delete from t returning coalesce(v in (select k from u), 1)", err: "s4ql: not supported: subquery in RETURNING; return each column of the changed row that it names, and run it as a SELECT of its own after the statement, in the same transaction, with those values as arguments; where it reads the table that the statement changes, change one row with each statement, since SQLite runs it after the change of each row (at offset 33)"},
	{name: "IN of a table in iif in returning", src: "delete from t returning iif(v in u, 1, 2)", err: "s4ql: not supported: subquery in RETURNING; return each column of the changed row that it names, and run it as a SELECT of its own after the statement, in the same transaction, with those values as arguments; where it reads the table that the statement changes, change one row with each statement, since SQLite runs it after the change of each row (at offset 28)"},
	{name: "EXISTS in the condition of a CASE in returning", src: "delete from t returning case when exists (select k from u) then 1 end", err: "s4ql: not supported: subquery in RETURNING; return each column of the changed row that it names, and run it as a SELECT of its own after the statement, in the same transaction, with those values as arguments; where it reads the table that the statement changes, change one row with each statement, since SQLite runs it after the change of each row (at offset 34)"},
	{name: "NOT NOT EXISTS in returning", src: "delete from t returning not not exists (select k from u)", err: "s4ql: not supported: subquery in RETURNING; return each column of the changed row that it names, and run it as a SELECT of its own after the statement, in the same transaction, with those values as arguments; where it reads the table that the statement changes, change one row with each statement, since SQLite runs it after the change of each row (at offset 24)"},
	{name: "NOT of IN of a subquery in returning", src: "delete from t returning not (v in (select k from u))", err: "s4ql: not supported: subquery in RETURNING; return each column of the changed row that it names, and run it as a SELECT of its own after the statement, in the same transaction, with those values as arguments; where it reads the table that the statement changes, change one row with each statement, since SQLite runs it after the change of each row (at offset 24)"},
	{name: "sum of an or in returning", src: "delete from t returning sum(k = 1 or k = 2)", err: "s4ql: not supported: OR as a value; return each condition as a result column of its own (at offset 28)"},
	{name: "min of a not in returning", src: "delete from t returning min(not (k = 1 and k = 2))", err: "s4ql: not supported: NOT operator; return each condition as a result column of its own (at offset 28)"},
	{name: "a subquery as an operand in returning", src: "delete from t returning (select k from u) + 1", err: "s4ql: not supported: subquery in RETURNING; return each column of the changed row that it names, and run it as a SELECT of its own after the statement, in the same transaction, with those values as arguments; where it reads the table that the statement changes, change one row with each statement, since SQLite runs it after the change of each row (at offset 24)"},
	{name: "a comparison as an operand in returning", src: "delete from t returning lower(v = 1)", err: "s4ql: not supported: comparison as an operand; return each condition as a result column of its own, and combine the values in the application (at offset 30)"},
	{name: "IN as an operand in returning", src: "delete from t returning v in (1) + 1", err: "s4ql: not supported: IN as an operand; return each condition as a result column of its own, and combine the values in the application (at offset 24)"},
	{name: "AND in returning", src: "delete from t returning v = 1 and w = 2", err: "s4ql: not supported: AND as a value; return each condition as a result column of its own, and combine the values in the application (at offset 24)"},
	{name: "OR in returning", src: "delete from t returning v = 1 or w = 2", err: "s4ql: not supported: OR as a value; return each condition as a result column of its own (at offset 24)"},
	{name: "NOT of conditions in returning", src: "delete from t returning not (v = 1 or w = 2)", err: "s4ql: not supported: NOT operator; return each condition as a result column of its own (at offset 24)"},
	{name: "date with a modifier and a column in returning", src: "delete from t returning date('now', v)", err: "s4ql: not supported: modifier of a date and time function; return the column and compute the value in the application (at offset 36)"},
	{name: "date of now in returning", src: "delete from t returning date(now)", err: "s4ql: not supported: time value other than 'now'; write 'now' in single quotes, or return the column of that name and compute the value in the application (at offset 29)"},
	{name: "a subquery in returning", src: "delete from t returning (select k from u)", err: "s4ql: not supported: subquery in RETURNING; return each column of the changed row that it names, and run it as a SELECT of its own after the statement, in the same transaction, with those values as arguments; where it reads the table that the statement changes, change one row with each statement, since SQLite runs it after the change of each row (at offset 24)"},
	{name: "a subquery without a table in a default", src: "create table t (v int primary key default ((select 1))) strict, without rowid", err: "s4ql: not supported: result column other than a column or * (at offset 51)"},
	{name: "a select in the parentheses of a default", src: "create table t (v int primary key default (select 1)) strict, without rowid", err: `near "select": syntax error`},
	{name: "a subquery in the limit of a subquery", src: "select * from t where k = (select k from u limit (select 1))", err: "s4ql: not supported: LIMIT of an expression (at offset 49)"},
	{name: "a subquery in the order by of a subquery", src: "select * from t where k = (select k from u order by (select 1))", err: "s4ql: not supported: subquery in a subquery, where s4ql runs one level; run the inner SELECT as a statement of its own first, and write what it gives as arguments, or, where it names a column outside it, read the rows of the statement first, without the subquery and any LIMIT, DISTINCT, GROUP BY, or aggregate, and run the SELECT around it for each of them in the same transaction, after any WITH of the statement, and with the columns of the row as arguments (at offset 52)"},
	{name: "a union in a subquery", src: "select * from t where k = (select k from u union select k from w)", err: "s4ql: not supported: compound SELECT as a value; run it in a statement of its own first, and give its value as an argument, NULL without a row, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments (at offset 43)"},
	{name: "a union all in a subquery", src: "select * from t where k = (select k from u union all select k from w)", err: "s4ql: not supported: compound SELECT as a value; run it in a statement of its own first, and give its value as an argument, NULL without a row, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments (at offset 43)"},
	{name: "an except in a subquery", src: "select * from t where k = (select k from u except select k from w)", err: "s4ql: not supported: compound SELECT as a value; run it in a statement of its own first, and give its value as an argument, NULL without a row, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments (at offset 43)"},
	{name: "an intersect in a subquery", src: "select * from t where k = (select k from u intersect select k from w)", err: "s4ql: not supported: compound SELECT as a value; run it in a statement of its own first, and give its value as an argument, NULL without a row, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments (at offset 43)"},
	{name: "a subquery of two columns", src: "select * from t where k = (select k, x from u)", err: "s4ql: not supported: subquery of more than one column (at offset 37)"},
	{name: "a subquery of * and a column", src: "select * from t where k = (select *, k from u)", err: "s4ql: not supported: * and another result column (at offset 34)"},
	{name: "a subquery of a column and *", src: "select * from t where k = (select k, * from u)", err: "s4ql: not supported: subquery of more than one column (at offset 37)"},
	{name: "a subquery of a scalar function", src: "select * from t where k = (select lower(k) from u)", err: "s4ql: not supported: result column other than a column or *; read the value in a statement of its own, and bind it (at offset 34)"},
	{name: "a subquery after a minus sign", src: "select * from t where k = -(select k from u)", err: "s4ql: not supported: subquery after a sign (at offset 27)"},
	{name: "a subquery after a plus sign", src: "select * from t where k = +(select k from u)", err: "s4ql: not supported: + sign (at offset 26)"},
	{name: "a subquery before is null", src: "select * from t where (select k from u) is null",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 47}, Table: name("t", "t", 14), Where: []stmt.Condition{{Tested: stmt.Term{Subquery: 1, Span: stmt.Span{Start: 22, End: 39}}, Operator: stmt.OpIsNull}}, Subqueries: []stmt.Select{{Span: stmt.Span{Start: 23, End: 38}, Table: name("u", "u", 37), Columns: []stmt.Name{name("k", "k", 30)}}}}},
	{name: "a subquery alone as a condition", src: "select * from t where (select k from u)", err: "s4ql: not supported: subquery (at offset 22)"},
	{name: "a comparison of a comparison with a subquery", src: "select * from t where k = (select k from u) = 1", err: "s4ql: not supported: binary operator (at offset 22)"},
	{name: "a parameter compared with a subquery", src: "select * from t where ? = (select k from u)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 43}, Table: name("t", "t", 14), Where: []stmt.Condition{{Tested: param(1, 22), Operator: stmt.OpEqual, Value: stmt.Term{Subquery: 1, Span: stmt.Span{Start: 26, End: 43}}}}, Subqueries: []stmt.Select{{Span: stmt.Span{Start: 27, End: 42}, Table: name("u", "u", 41), Columns: []stmt.Name{name("k", "k", 34)}}}}},
	{name: "a subquery compared with a literal", src: "select * from t where (select k from u) = 1",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 43}, Table: name("t", "t", 14), Where: []stmt.Condition{{Tested: stmt.Term{Subquery: 1, Span: stmt.Span{Start: 22, End: 39}}, Operator: stmt.OpEqual, Value: lit(stmt.Integer(1), 42, 43)}}, Subqueries: []stmt.Select{{Span: stmt.Span{Start: 23, End: 38}, Table: name("u", "u", 37), Columns: []stmt.Name{name("k", "k", 30)}}}}},
	{name: "a subquery compared with a subquery", src: "select * from t where (select k from u) = (select k from u)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 59}, Table: name("t", "t", 14), Where: []stmt.Condition{{Tested: stmt.Term{Subquery: 1, Span: stmt.Span{Start: 22, End: 39}}, Operator: stmt.OpEqual, Value: stmt.Term{Subquery: 2, Span: stmt.Span{Start: 42, End: 59}}}}, Subqueries: []stmt.Select{{Span: stmt.Span{Start: 23, End: 38}, Table: name("u", "u", 37), Columns: []stmt.Name{name("k", "k", 30)}}, {Span: stmt.Span{Start: 43, End: 58}, Table: name("u", "u", 57), Columns: []stmt.Name{name("k", "k", 50)}}}}},
	{name: "a subquery in parentheses", src: "select * from t where k = ((select k from u))", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 26)"},
	{name: "a subquery with collate", src: "select * from t where k = (select k from u) collate nocase", err: "s4ql: not supported: COLLATE (at offset 26)"},
	{name: "a subquery with with", src: "select * from t where k = (with x as (select 1) select k from u)", err: "s4ql: not supported: WITH clause; run its SELECT as a statement of its own and give what it reads as arguments (at offset 27)"},
	{name: "a subquery with distinct", src: "select * from t where k = (select distinct k from u)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 52}, Table: name("t", "t", 14), Where: []stmt.Condition{cond(name("k", "k", 22), stmt.OpEqual, sub(1, 26, 52))},
			Subqueries: []stmt.Select{{Distinct: true, DistinctAt: 34, Span: stmt.Span{Start: 27, End: 51}, Table: name("u", "u", 50), Columns: []stmt.Name{name("k", "k", 43)}}}}},
	{name: "a subquery without from", src: "select * from t where k = (select k)", err: "s4ql: not supported: SELECT without FROM (at offset 35)"},
	{name: "a subquery of values", src: "select * from t where k = (values (1))", err: "s4ql: not supported: VALUES (at offset 27)"},
	{name: "a subquery with an alias", src: "select * from t where k = (select k as x from u)", err: "s4ql: not supported: alias (at offset 36)"},
	{name: "a subquery of a table with a schema", src: "select * from t where k = (select k from main.u)", err: "s4ql: not supported: schema name (at offset 41)"},
	{name: "a subquery of two tables", src: "select * from t where k = (select k from u, w)", err: "s4ql: not supported: join in a subquery; run the subquery first as a SELECT of its own in the same transaction, and write a parameter for the value of its only row, NULL without a row, or ? = 1 for EXISTS (at offset 42)"},
	{name: "a subquery with offset", src: "select * from t where k = (select k from u limit 1 offset 1)", err: "s4ql: not supported: OFFSET (at offset 51)"},
	{name: "a subquery with a column of the table of the statement", src: "select * from t where k = (select k from u where t.v = x)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 57}, Table: name("t", "t", 14),
			Where: []stmt.Condition{cond(name("k", "k", 22), stmt.OpEqual, stmt.Term{Subquery: 1, Span: stmt.Span{Start: 26, End: 57}})},
			Subqueries: []stmt.Select{{Span: stmt.Span{Start: 27, End: 56}, Table: name("u", "u", 41), Columns: []stmt.Name{name("k", "k", 34)}, Qualified: true,
				Where: []stmt.Condition{cond(stmt.Name{Raw: "t.v", Value: "v", Offset: 49, Qualifier: "t"}, stmt.OpEqual, stmt.Term{Expression: stmt.Expression{Kind: stmt.ExprColumn, Column: name("x", "x", 55), Span: stmt.Span{Start: 55, End: 56}}, Span: stmt.Span{Start: 55, End: 56}})}}}}},
	{name: "a subquery without its closing parenthesis", src: "select * from t where k = (select k from u", err: "incomplete input"},
	{name: "a subquery with a closing parenthesis too many", src: "select * from t where k = (select k from u))", err: `near ")": syntax error`},
	{name: "empty parentheses as a value", src: "select * from t where k = ()", err: `near ")": syntax error`},
	{name: "a subquery of select alone", src: "select * from t where k = (select)", err: `near ")": syntax error`},

	// Arithmetic: +, -, *, and / on literals, parameters, and columns, in SET and on either side of a
	// comparison of WHERE.
	{name: "an expression with a column in set", src: "update t set v = v + 1", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 22}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(eop(stmt.ExprAdd, 17, 22, ec("v", 17), ev(stmt.Integer(1), 21, 22)), 17, 22))}}},
	{name: "an expression without a column in set", src: "update t set v = 1 + 2", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 22}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(eop(stmt.ExprAdd, 17, 22, ev(stmt.Integer(1), 17, 18), ev(stmt.Integer(2), 21, 22)), 17, 22))}}},
	{name: "a column as the value in set", src: "update t set v = w", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 18}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(ec("w", 17), 17, 18))}}},
	{name: "a name in double quotes as the value in set", src: `update t set v = "a b"`, want: &stmt.Update{Span: stmt.Span{Start: 0, End: 22}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(stmt.Expression{Kind: stmt.ExprColumn, Column: name(`"a b"`, "a b", 17), Span: stmt.Span{Start: 17, End: 22}}, 17, 22))}}},
	{name: "a column in double quotes in an expression in set", src: `update t set "v" = "a b" * 2`, want: &stmt.Update{Span: stmt.Span{Start: 0, End: 28}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name(`"v"`, "v", 13), ex(eop(stmt.ExprMultiply, 19, 28, stmt.Expression{Kind: stmt.ExprColumn, Column: name(`"a b"`, "a b", 19), Span: stmt.Span{Start: 19, End: 24}},
			ev(stmt.Integer(2), 27, 28)), 19, 28))}}},
	{name: "a parameter after a sign in set", src: "update t set v = -?", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 19}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(eneg(17, 19, ep(1, 18)), 17, 19))}}},
	{name: "a negated column times a number in set", src: "update t set v = -w * 2", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 23}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(eop(stmt.ExprMultiply, 17, 23, eneg(17, 19, ec("w", 18)), ev(stmt.Integer(2), 22, 23)), 17, 23))}}},
	{name: "divisions, which group to the left", src: "update t set v = 8 / 2 / 2", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 26}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(eop(stmt.ExprDivide, 17, 26, eop(stmt.ExprDivide, 17, 22, ev(stmt.Integer(8), 17, 18), ev(stmt.Integer(2), 21, 22)),
			ev(stmt.Integer(2), 25, 26)), 17, 26))}}},
	{name: "a column minus a negative number", src: "update t set v = a - -5", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 23}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(eop(stmt.ExprSubtract, 17, 23, ec("a", 17), ev(stmt.Integer(-5), 21, 23)), 17, 23))}}},
	{name: "a column minus a negative number on the next line", src: "update t set v = a -\n-5", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 23}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(eop(stmt.ExprSubtract, 17, 23, ec("a", 17), ev(stmt.Integer(-5), 21, 23)), 17, 23))}}},
	{name: "a column and a comment of --", src: "update t set v = v--5", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 18}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(ec("v", 17), 17, 18))}}},
	{name: "the least integer of 64 bits in an expression", src: "update t set v = -9223372036854775808 - a", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 41}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(eop(stmt.ExprSubtract, 17, 41, ev(stmt.Integer(math.MinInt64), 17, 37), ec("a", 40)), 17, 41))}}},
	{name: "the least integer of 64 bits as the right operand", src: "update t set v = v * -9223372036854775808", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 41}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(eop(stmt.ExprMultiply, 17, 41, ec("v", 17), ev(stmt.Integer(math.MinInt64), 21, 41)), 17, 41))}}},
	{name: "an integer with leading zeros in an expression", src: "update t set v = v + 007", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 24}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(eop(stmt.ExprAdd, 17, 24, ec("v", 17), ev(stmt.Integer(7), 21, 24)), 17, 24))}}},
	{name: "reals in an expression", src: "update t set v = 1.5 * a + .5e1", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 31}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(eop(stmt.ExprAdd, 17, 31, eop(stmt.ExprMultiply, 17, 24, ev(stmt.Real(1.5), 17, 20), ec("a", 23)), ev(stmt.Real(5), 27, 31)), 17, 31))}}},
	{name: "comments around an operator", src: "update t set v=v/**/+/* c */1", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 29}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(eop(stmt.ExprAdd, 15, 29, ec("v", 15), ev(stmt.Integer(1), 28, 29)), 15, 29))}}},
	{name: "a comment between a sign and its number", src: "update t set v = - /* c */ 5 * a", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 32}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(eop(stmt.ExprMultiply, 17, 32, ev(stmt.Integer(-5), 17, 28), ec("a", 31)), 17, 32))}}},
	{name: "an expression in parentheses in set", src: "update t set v = (v + 1)", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 24}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(eop(stmt.ExprAdd, 18, 23, ec("v", 18), ev(stmt.Integer(1), 22, 23)), 17, 24))}}},
	{name: "multiplication before addition", src: "select * from t where v = 1 + 2 * 3", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 35}, Table: name("t", "t", 14),
		Where: []stmt.Condition{cond(name("v", "v", 22), stmt.OpEqual, ex(eop(stmt.ExprAdd, 26, 35, ev(stmt.Integer(1), 26, 27),
			eop(stmt.ExprMultiply, 30, 35, ev(stmt.Integer(2), 30, 31), ev(stmt.Integer(3), 34, 35))), 26, 35))}}},
	{name: "subtractions, which group to the left", src: "select * from t where v = 1 - 2 - 3", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 35}, Table: name("t", "t", 14),
		Where: []stmt.Condition{cond(name("v", "v", 22), stmt.OpEqual, ex(eop(stmt.ExprSubtract, 26, 35, eop(stmt.ExprSubtract, 26, 31, ev(stmt.Integer(1), 26, 27), ev(stmt.Integer(2), 30, 31)),
			ev(stmt.Integer(3), 34, 35)), 26, 35))}}},
	{name: "parentheses that group a subtraction first", src: "select * from t where v = (1 - 2) * 3", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 37}, Table: name("t", "t", 14),
		Where: []stmt.Condition{cond(name("v", "v", 22), stmt.OpEqual, ex(eop(stmt.ExprMultiply, 26, 37, eop(stmt.ExprSubtract, 27, 32, ev(stmt.Integer(1), 27, 28), ev(stmt.Integer(2), 31, 32)),
			ev(stmt.Integer(3), 36, 37)), 26, 37))}}},
	{name: "parentheses that group an addition with a column", src: "select * from t where v = 2 * (3 + k)", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 37}, Table: name("t", "t", 14),
		Where: []stmt.Condition{cond(name("v", "v", 22), stmt.OpEqual, ex(eop(stmt.ExprMultiply, 26, 37, ev(stmt.Integer(2), 26, 27),
			eop(stmt.ExprAdd, 31, 36, ev(stmt.Integer(3), 31, 32), ec("k", 35))), 26, 37))}}},
	{name: "a negation of parentheses", src: "select * from t where v > -(k - 1)", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 34}, Table: name("t", "t", 14),
		Where: []stmt.Condition{cond(name("v", "v", 22), stmt.OpGreater, ex(eneg(26, 34, eop(stmt.ExprSubtract, 28, 33, ec("k", 28), ev(stmt.Integer(1), 32, 33))), 26, 34))}}},
	{name: "an expression on the left", src: "select * from t where v + 1 = 2", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 31}, Table: name("t", "t", 14),
		Where: []stmt.Condition{condExpr(eop(stmt.ExprAdd, 22, 27, ec("v", 22), ev(stmt.Integer(1), 26, 27)), stmt.OpEqual, lit(stmt.Integer(2), 30, 31), false)}}},
	{name: "an expression on the right of a value", src: "select * from t where 5 < v + 1", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 31}, Table: name("t", "t", 14),
		Where: []stmt.Condition{condExpr(eop(stmt.ExprAdd, 26, 31, ec("v", 26), ev(stmt.Integer(1), 30, 31)), stmt.OpGreater, lit(stmt.Integer(5), 22, 23), true)}}},
	{name: "an expression without a column on the left of a column", src: "select * from t where 5 + 1 < v", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 31}, Table: name("t", "t", 14),
		Where: []stmt.Condition{condFirst(name("v", "v", 30), stmt.OpGreater, ex(eop(stmt.ExprAdd, 22, 27, ev(stmt.Integer(5), 22, 23), ev(stmt.Integer(1), 26, 27)), 22, 27))}}},
	{name: "a column after a sign", src: "select * from t where -v = 1", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 28}, Table: name("t", "t", 14),
		Where: []stmt.Condition{condExpr(eneg(22, 24, ec("v", 23)), stmt.OpEqual, lit(stmt.Integer(1), 27, 28), false)}}},
	{name: "a parameter after a sign in where", src: "select * from t where v = -?", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 28}, Table: name("t", "t", 14),
		Where: []stmt.Condition{cond(name("v", "v", 22), stmt.OpEqual, ex(eneg(26, 28, ep(1, 27)), 26, 28))}}},
	{name: "a parameter after a sign on the left", src: "select * from t where -? < v", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 28}, Table: name("t", "t", 14),
		Where: []stmt.Condition{condFirst(name("v", "v", 27), stmt.OpGreater, ex(eneg(22, 24, ep(1, 23)), 22, 24))}}},
	{name: "a column compared with an expression with a column", src: "select * from t where a = b + 1", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 31}, Table: name("t", "t", 14),
		Where: []stmt.Condition{cond(name("a", "a", 22), stmt.OpEqual, ex(eop(stmt.ExprAdd, 26, 31, ec("b", 26), ev(stmt.Integer(1), 30, 31)), 26, 31))}}},
	{name: "an expression with a column compared with a column", src: "select * from t where a + 1 = b", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 31}, Table: name("t", "t", 14),
		Where: []stmt.Condition{condFirst(name("b", "b", 30), stmt.OpEqual, ex(eop(stmt.ExprAdd, 22, 27, ec("a", 22), ev(stmt.Integer(1), 26, 27)), 22, 27))}}},
	{name: "two expressions with columns", src: "select * from t where a * 2 < b * 3", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 35}, Table: name("t", "t", 14),
		Where: []stmt.Condition{condExpr(eop(stmt.ExprMultiply, 22, 27, ec("a", 22), ev(stmt.Integer(2), 26, 27)), stmt.OpLess,
			ex(eop(stmt.ExprMultiply, 30, 35, ec("b", 30), ev(stmt.Integer(3), 34, 35)), 30, 35), false)}}},
	{name: "an expression in parentheses on the left and a second condition", src: "select * from t where (k + 1) * 2 = ? and v = 1", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 47}, Table: name("t", "t", 14),
		Where: []stmt.Condition{condExpr(eop(stmt.ExprMultiply, 22, 33, eop(stmt.ExprAdd, 23, 28, ec("k", 23), ev(stmt.Integer(1), 27, 28)), ev(stmt.Integer(2), 32, 33)), stmt.OpEqual, param(1, 36), false),
			cond(name("v", "v", 42), stmt.OpEqual, lit(stmt.Integer(1), 46, 47))}}},
	{name: "an expression in a delete", src: "delete from t where k * 2 > ?", want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 29}, Table: name("t", "t", 12),
		Where: []stmt.Condition{condExpr(eop(stmt.ExprMultiply, 20, 25, ec("k", 20), ev(stmt.Integer(2), 24, 25)), stmt.OpGreater, param(1, 28), false)}}},
	{name: "an expression in the where of a subquery", src: "select * from t where k = (select k from u where x + 1 = 2)", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 59}, Table: name("t", "t", 14),
		Where: []stmt.Condition{cond(name("k", "k", 22), stmt.OpEqual, sub(1, 26, 59))},
		Subqueries: []stmt.Select{{Span: stmt.Span{Start: 27, End: 58}, Table: name("u", "u", 41), Columns: []stmt.Name{name("k", "k", 34)},
			Where: []stmt.Condition{condExpr(eop(stmt.ExprAdd, 49, 54, ec("x", 49), ev(stmt.Integer(1), 53, 54)), stmt.OpEqual, lit(stmt.Integer(2), 57, 58), false)}}}}},
	{name: "the parameters of expressions in the order of the text", src: "update t set v = ? + 1 where ? * k < ? and k = (select k from u where x - ? = ?)", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 80}, Table: name("t", "t", 7),
		Set:   []stmt.Assignment{set(name("v", "v", 13), ex(eop(stmt.ExprAdd, 17, 22, ep(1, 17), ev(stmt.Integer(1), 21, 22)), 17, 22))},
		Where: []stmt.Condition{condExpr(eop(stmt.ExprMultiply, 29, 34, ep(2, 29), ec("k", 33)), stmt.OpLess, param(3, 37), false), cond(name("k", "k", 43), stmt.OpEqual, sub(1, 47, 80))},
		Subqueries: []stmt.Select{{Span: stmt.Span{Start: 48, End: 79}, Table: name("u", "u", 62), Columns: []stmt.Name{name("k", "k", 55)},
			Where: []stmt.Condition{condExpr(eop(stmt.ExprSubtract, 70, 75, ec("x", 70), ep(4, 74)), stmt.OpEqual, param(5, 78), false)}}}}},

	// Arithmetic that is not supported.
	{name: "the remainder", src: "update t set v = v % 2", err: "s4ql: not supported: binary operator (at offset 17)"},
	{name: "the remainder as an operand", src: "update t set v = v + 1 % 2", err: "s4ql: not supported: binary operator (at offset 21)"},
	{name: "a bitwise and", src: "update t set v = v & 1", err: "s4ql: not supported: binary operator (at offset 17)"},
	{name: "a comparison inside a comparison", src: "select * from t where v = 1 + 2 = 3", err: "s4ql: not supported: binary operator (at offset 22)"},
	{name: "a string in arithmetic", src: "update t set v = v + 'a'", err: "s4ql: not supported: string in arithmetic (at offset 21)"},
	{name: "a string on the left in arithmetic", src: "update t set v = '1' * v", err: "s4ql: not supported: string in arithmetic (at offset 17)"},
	{name: "a blob in arithmetic", src: "update t set v = v + x'01'", err: "s4ql: not supported: blob in arithmetic (at offset 21)"},
	{name: "NULL in arithmetic", src: "update t set v = v + null", err: "s4ql: not supported: NULL in arithmetic (at offset 21)"},
	{name: "NULL on the left in arithmetic in where", src: "select * from t where v = null - k", err: "s4ql: not supported: NULL in arithmetic (at offset 26)"},
	{name: "a string after a sign in arithmetic", src: "update t set v = v - -'a'", err: "s4ql: not supported: string after a sign (at offset 22)"},
	{name: "NULL after a sign in arithmetic", src: "update t set v = v - -null", err: "s4ql: not supported: NULL after a sign (at offset 22)"},
	{name: "a + sign in arithmetic", src: "update t set v = v + +1", err: "s4ql: not supported: + sign (at offset 21)"},
	{name: "NULL after a + sign in arithmetic", src: "update t set v = v + +null", err: "s4ql: not supported: NULL after a sign (at offset 21)"},
	{name: "NULL after a ~ in arithmetic", src: "update t set v = v + ~null", err: "s4ql: not supported: ~ operator (at offset 21)"},
	{name: "a ~ after a sign in arithmetic", src: "update t set v = 1 + -~v", err: "s4ql: not supported: ~ operator (at offset 22)"},
	{name: "a second sign in arithmetic", src: "update t set v = 1 + - -v", err: "s4ql: not supported: second sign (at offset 23)"},
	{name: "a + after a sign in arithmetic", src: "update t set v = 1 + -+v", err: "s4ql: not supported: second sign (at offset 22)"},
	{name: "a + sign before a column", src: "update t set v = +v", err: "s4ql: not supported: + sign (at offset 17)"},
	{name: "a second sign before a column", src: "update t set v = - -v", err: "s4ql: not supported: second sign (at offset 19)"},
	{name: "a bitwise not after a sign", src: "update t set v = -~v", err: "s4ql: not supported: ~ operator (at offset 18)"},
	{name: "a bitwise not of a column", src: "update t set v = ~v", err: "s4ql: not supported: ~ operator (at offset 17)"},
	{name: "a division by zero", src: "update t set v = v / 0", err: "s4ql: not supported: division by zero (at offset 21)"},
	{name: "a division by zeros", src: "update t set v = v / 000", err: "s4ql: not supported: division by zero (at offset 21)"},
	{name: "a division by a real zero", src: "update t set v = v / 0.0", err: "s4ql: not supported: division by zero (at offset 21)"},
	{name: "a division by a negative zero", src: "update t set v = v / -0", err: "s4ql: not supported: division by zero (at offset 21)"},
	{name: "a division by a negative real zero", src: "update t set v = v / -0.0", err: "s4ql: not supported: division by zero (at offset 21)"},
	{name: "a division by a real that SQLite reads as zero", src: "select * from t where v = k / 1e-400", err: "s4ql: not supported: division by zero (at offset 30)"},
	{name: "a division by zero in parentheses", src: "update t set v = v / (0)", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 21)"},
	{name: "an integer outside 64 bits as the right operand of a minus", src: "update t set v = v - 9223372036854775808", err: "s4ql: not supported: integer outside 64 bits (at offset 21)"},
	{name: "an integer outside 64 bits after a sign in arithmetic", src: "update t set v = -9223372036854775809 * v", err: "s4ql: not supported: integer outside 64 bits (at offset 18)"},
	{name: "an infinite real in arithmetic", src: "update t set v = v + 1e999", err: "s4ql: not supported: infinite real number (at offset 21)"},
	{name: "a hex literal in arithmetic", src: "update t set v = v + 0x10", err: "s4ql: not supported: hex literal (at offset 21)"},
	{name: "TRUE in arithmetic", src: "update t set v = v + true", err: "s4ql: not supported: TRUE or FALSE (at offset 21)"},
	{name: "a column with the name of its table in arithmetic", src: "update t set v = t.v + 1", err: "s4ql: not supported: column with the name of a table; write the name of the column alone (at offset 17)"},
	{name: "a negative literal in parentheses", src: "update t set v = (-1)", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 17)"},
	{name: "a + sign before a literal in parentheses", src: "update t set v = v * (+1)", err: "s4ql: not supported: + sign (at offset 22)"},
	{name: "a ~ before a literal in parentheses", src: "update t set v = v * (~1)", err: "s4ql: not supported: ~ operator (at offset 22)"},
	{name: "a negated column in parentheses", src: "update t set v = v * (-w)", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 25}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{{Column: name("v", "v", 13), Value: ex(stmt.Expression{Kind: stmt.ExprMultiply, Span: stmt.Span{Start: 17, End: 25}, Operands: []stmt.Expression{
			ec("v", 17), {Kind: stmt.ExprNegate, Span: stmt.Span{Start: 22, End: 24}, Operands: []stmt.Expression{ec("w", 23)}}}}, 17, 25)}}}},
	{name: "a column in parentheses in set", src: "update t set v = (w)", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 17)"},
	{name: "a parameter in parentheses in arithmetic", src: "update t set v = v * (?)", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 21)"},
	{name: "parentheses around parentheses", src: "update t set v = ((v + 1))", err: "s4ql: not supported: parentheses; keep one pair around an operator that is not a condition or the whole argument of a function, and none around anything else, which gives the same value (at offset 17)"},
	{name: "a column in parentheses on the left", src: "select * from t where (v) = 1", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 22)"},
	{name: "a column in parentheses compared with a column", src: "select * from t where v = (w)", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 26)"},
	{name: "a subquery in arithmetic", src: "update t set v = v + (select k from u)", err: "s4ql: not supported: subquery in an expression; compute the value in the list of the subquery, as in (SELECT coalesce(max(c), 0) + 1 FROM ...), where max(c) is the c of its only row, or, if it has GROUP BY, HAVING, or LIMIT, select the primary keys and its value first, in the same transaction, compute in the application, and write the rows by their keys (at offset 21)"},
	{name: "a subquery in arithmetic in where", src: "select * from t where v = (select k from u) + 1", err: "s4ql: not supported: subquery in an expression; select it alone, with an alias, in a subquery in FROM, and compute with the alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT v + 1 FROM (SELECT (SELECT ...) AS v FROM ...) AS x (at offset 26)"},
	// What a negation holds is named for itself.
	{name: "an operator that is not arithmetic in negated parentheses", src: "select * from t where v = -(v % 2)", err: "s4ql: not supported: binary operator (at offset 28)"},
	{name: "a case in set", src: "update t set v = case when v then 1 end", err: "s4ql: not supported: condition of CASE or iif without a comparison; write <> 0 after an integer, or <> 0.0 after a real (at offset 27)"},
	{name: "a collate in arithmetic", src: "update t set v = v + 1 collate nocase", err: "s4ql: not supported: COLLATE (at offset 21)"},
	{name: "the current date in arithmetic", src: "update t set v = current_date + 1", err: "s4ql: not supported: text in arithmetic (at offset 17)"},
	{name: "an expression without a column compared with a value", src: "select * from t where 1 + 1 = 2",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 31}, Table: name("t", "t", 14), Where: []stmt.Condition{{Tested: ex(eop(stmt.ExprAdd, 22, 27, ev(stmt.Integer(1), 22, 23), ev(stmt.Integer(1), 26, 27)), 22, 27), Operator: stmt.OpEqual, Value: lit(stmt.Integer(2), 30, 31)}}}},
	{name: "a value compared with an expression without a column", src: "select * from t where 1 = 2 * 3",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 31}, Table: name("t", "t", 14), Where: []stmt.Condition{{Tested: lit(stmt.Integer(1), 22, 23), Operator: stmt.OpEqual, Value: ex(eop(stmt.ExprMultiply, 26, 31, ev(stmt.Integer(2), 26, 27), ev(stmt.Integer(3), 30, 31)), 26, 31)}}}},
	{name: "two expressions with parameters and no column", src: "select * from t where ? * 2 = 1 + ?",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 35}, Table: name("t", "t", 14), Where: []stmt.Condition{{Tested: ex(eop(stmt.ExprMultiply, 22, 27, ep(1, 22), ev(stmt.Integer(2), 26, 27)), 22, 27), Operator: stmt.OpEqual, Value: ex(eop(stmt.ExprAdd, 30, 35, ev(stmt.Integer(1), 30, 31), ep(2, 34)), 30, 35)}}}},
	{name: "a negated parameter compared with a parameter", src: "select * from t where -? = ?",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 28}, Table: name("t", "t", 14), Where: []stmt.Condition{{Tested: ex(eneg(22, 24, ep(1, 23)), 22, 24), Operator: stmt.OpEqual, Value: param(2, 27)}}}},
	{name: "an expression tested for NULL", src: "select * from t where v + 1 is null", err: "s4ql: not supported: binary operator (at offset 22)"},
	{name: "an expression in values", src: "insert into t values (1 + 1)",
		want: insertOf(28, nil, ex(eop(stmt.ExprAdd, 22, 27, ev(stmt.Integer(1), 22, 23), ev(stmt.Integer(1), 26, 27)), 22, 27))},
	{name: "an expression in returning", src: "update t set v = 1 returning v + 1",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 34}, Table: name("t", "t", 7), Set: []stmt.Assignment{set(name("v", "v", 13), lit(stmt.Integer(1), 17, 18))}, Returning: retOf(19, 34, []stmt.ResultColumn{{Value: ex(eop(stmt.ExprAdd, 29, 34, ec("v", 29), ev(stmt.Integer(1), 33, 34)), 29, 34), Text: "v + 1"}})}},
	{name: "an operator without a right operand", src: "update t set v = v +", err: "incomplete input"},
	{name: "two operators", src: "update t set v = v * * 2", err: `near "*": syntax error`},

	// Text in expressions: || on text, and lower and hex, in SET and on either side of a comparison of
	// WHERE.
	{name: "the id of goqite's queue", src: "update t set v = 'm_' || lower(hex(w))", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 38}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(eop(stmt.ExprConcat, 17, 38, ev(stmt.Text("m_"), 17, 21), ecall(stmt.FuncLower, 25, 38, ecall(stmt.FuncHex, 31, 37, ec("w", 35)))), 17, 38))}}},
	{name: "a call compared with a parameter", src: "select * from t where lower(v) = ?", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 34}, Table: name("t", "t", 14),
		Where: []stmt.Condition{condExpr(ecall(stmt.FuncLower, 22, 30, ec("v", 28)), stmt.OpEqual, param(1, 33), false)}}},
	{name: "concatenations, which group to the left", src: "select * from t where v = 'a' || 'b' || ?", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 41}, Table: name("t", "t", 14),
		Where: []stmt.Condition{cond(name("v", "v", 22), stmt.OpEqual, ex(eop(stmt.ExprConcat, 26, 41, eop(stmt.ExprConcat, 26, 36, ev(stmt.Text("a"), 26, 29), ev(stmt.Text("b"), 33, 36)), ep(1, 40)), 26, 41))}}},
	{name: "hex in a delete", src: "delete from t where hex(v) > 'A'", want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 32}, Table: name("t", "t", 12),
		Where: []stmt.Condition{condExpr(ecall(stmt.FuncHex, 20, 26, ec("v", 24)), stmt.OpGreater, lit(stmt.Text("A"), 29, 32), false)}}},
	{name: "hex of a blob", src: "update t set v = hex(x'00ff')", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 29}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(ecall(stmt.FuncHex, 17, 29, ev(stmt.Blob{0, 0xff}, 21, 28)), 17, 29))}}},
	{name: "a concatenation in parentheses on the right", src: "update t set v = 'a' || (w || 'b')", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 34}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(eop(stmt.ExprConcat, 17, 34, ev(stmt.Text("a"), 17, 20), eop(stmt.ExprConcat, 25, 33, ec("w", 25), ev(stmt.Text("b"), 30, 33))), 17, 34))}}},
	{name: "a name of a function in upper case and one in double quotes", src: `update t set v = LOWER("w") || "hex"(w)`, want: &stmt.Update{Span: stmt.Span{Start: 0, End: 39}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(eop(stmt.ExprConcat, 17, 39,
			ecall(stmt.FuncLower, 17, 27, stmt.Expression{Kind: stmt.ExprColumn, Column: name(`"w"`, "w", 23), Span: stmt.Span{Start: 23, End: 26}}), ecall(stmt.FuncHex, 31, 39, ec("w", 37))), 17, 39))}}},
	{name: "a call on both sides", src: "select * from t where lower(v) = lower(w)", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 41}, Table: name("t", "t", 14),
		Where: []stmt.Condition{condExpr(ecall(stmt.FuncLower, 22, 30, ec("v", 28)), stmt.OpEqual, ex(ecall(stmt.FuncLower, 33, 41, ec("w", 39)), 33, 41), false)}}},
	{name: "a concatenation on the left of a column", src: "select * from t where 'x' || v < w", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 34}, Table: name("t", "t", 14),
		Where: []stmt.Condition{condFirst(name("w", "w", 33), stmt.OpGreater, ex(eop(stmt.ExprConcat, 22, 30, ev(stmt.Text("x"), 22, 25), ec("v", 29)), 22, 30))}}},
	{name: "the parameters of text in the order of the text", src: "update t set v = ? || w where hex(?) = k", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 40}, Table: name("t", "t", 7),
		Set:   []stmt.Assignment{set(name("v", "v", 13), ex(eop(stmt.ExprConcat, 17, 23, ep(1, 17), ec("w", 22)), 17, 23))},
		Where: []stmt.Condition{condFirst(name("k", "k", 39), stmt.OpEqual, ex(ecall(stmt.FuncHex, 30, 36, ep(2, 34)), 30, 36))}}},
	{name: "a call with a comment and spaces", src: "update t set v = lower /* c */ ( w )", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 36}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(ecall(stmt.FuncLower, 17, 36, ec("w", 33)), 17, 36))}}},
	{name: "a call in the where of a subquery", src: "select * from t where k = (select k from u where lower(x) = 'a')", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 64}, Table: name("t", "t", 14),
		Where: []stmt.Condition{cond(name("k", "k", 22), stmt.OpEqual, sub(1, 26, 64))},
		Subqueries: []stmt.Select{{Span: stmt.Span{Start: 27, End: 63}, Table: name("u", "u", 41), Columns: []stmt.Name{name("k", "k", 34)},
			Where: []stmt.Condition{condExpr(ecall(stmt.FuncLower, 49, 57, ec("x", 55)), stmt.OpEqual, lit(stmt.Text("a"), 60, 63), false)}}}}},

	{name: "a call compared with a subquery", src: "select * from t where lower(v) = (select x from u)", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 50}, Table: name("t", "t", 14),
		Where:      []stmt.Condition{condExpr(ecall(stmt.FuncLower, 22, 30, ec("v", 28)), stmt.OpEqual, sub(1, 33, 50), false)},
		Subqueries: []stmt.Select{{Span: stmt.Span{Start: 34, End: 49}, Table: name("u", "u", 48), Columns: []stmt.Name{name("x", "x", 41)}}}}},

	// strftime of the current time, in SET, in WHERE, and in the select list, and its refusals.
	{name: "strftime of a format without FROM", src: "select strftime('%Y-%m-%dT%H:%M:%fZ')",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 37}, Results: []stmt.ResultColumn{{Value: ex(ecall(stmt.FuncStrftime, 7, 37, ev(stmt.Text("%Y-%m-%dT%H:%M:%fZ"), 16, 36)), 7, 37), Text: "strftime('%Y-%m-%dT%H:%M:%fZ')"}}}},
	{name: "strftime with 'now' in set, as goqite sets its timestamps", src: "update t set v = strftime('%Y-%m-%dT%H:%M:%fZ', 'now') where k = ?", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 66}, Table: name("t", "t", 7),
		Set:   []stmt.Assignment{set(name("v", "v", 13), ex(ecall(stmt.FuncStrftime, 17, 54, ev(stmt.Text("%Y-%m-%dT%H:%M:%fZ"), 26, 46)), 17, 54))},
		Where: []stmt.Condition{cond(name("k", "k", 61), stmt.OpEqual, param(1, 65))}}},
	{name: "strftime on the right of a comparison", src: "select * from t where v <= strftime('%f')", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 41}, Table: name("t", "t", 14),
		Where: []stmt.Condition{cond(name("v", "v", 22), stmt.OpLessOrEqual, ex(ecall(stmt.FuncStrftime, 27, 41, ev(stmt.Text("%f"), 36, 40)), 27, 41))}}},
	{name: "strftime of a format of a parameter and a column, with 'now' in upper case, in a concatenation", src: "update t set v = 'x' || strftime(? || w, 'NOW')", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 47}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(eop(stmt.ExprConcat, 17, 47, ev(stmt.Text("x"), 17, 20), ecall(stmt.FuncStrftime, 24, 47, eop(stmt.ExprConcat, 33, 39, ep(1, 33), ec("w", 38)))), 17, 47))}}},
	{name: "strftime in double quotes with 'now' in mixed case, in a call of lower", src: `select * from t where lower("STRFTIME"(v, 'nOw')) = w`, want: &stmt.Select{Span: stmt.Span{Start: 0, End: 53}, Table: name("t", "t", 14),
		Where: []stmt.Condition{condFirst(name("w", "w", 52), stmt.OpEqual, ex(ecall(stmt.FuncLower, 22, 49, ecall(stmt.FuncStrftime, 28, 48, ec("v", 39))), 22, 49))}}},
	// randomblob, in the places of strftime, with a length of arithmetic, and its refusals.
	{name: "randomblob without FROM", src: "select randomblob(16)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 21}, Results: []stmt.ResultColumn{{Value: ex(ecall(stmt.FuncRandomblob, 7, 21, ev(stmt.Integer(16), 18, 20)), 7, 21), Text: "randomblob(16)"}}}},
	{name: "the id of goqite's queue with randomblob", src: "update t set v = 'm_' || lower(hex(randomblob(16)))", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 51}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(eop(stmt.ExprConcat, 17, 51, ev(stmt.Text("m_"), 17, 21),
			ecall(stmt.FuncLower, 25, 51, ecall(stmt.FuncHex, 31, 50, ecall(stmt.FuncRandomblob, 35, 49, ev(stmt.Integer(16), 46, 48))))), 17, 51))}}},
	{name: "randomblob in mixed case with a length of arithmetic on the right of a comparison", src: "select * from t where v = RandomBlob(w + 1)", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 43}, Table: name("t", "t", 14),
		Where: []stmt.Condition{cond(name("v", "v", 22), stmt.OpEqual, ex(ecall(stmt.FuncRandomblob, 26, 43, eop(stmt.ExprAdd, 37, 42, ec("w", 37), ev(stmt.Integer(1), 41, 42))), 26, 43))}}},
	{name: "randomblob in double quotes with a negated parameter as its length", src: `update t set v = "randomblob"(-?) where k = 1`, want: &stmt.Update{Span: stmt.Span{Start: 0, End: 45}, Table: name("t", "t", 7),
		Set:   []stmt.Assignment{set(name("v", "v", 13), ex(ecall(stmt.FuncRandomblob, 17, 33, eneg(30, 32, ep(1, 31))), 17, 33))},
		Where: []stmt.Condition{cond(name("k", "k", 40), stmt.OpEqual, lit(stmt.Integer(1), 44, 45))}}},
	{name: "an alias of randomblob, ordered by", src: "select hex(randomblob(4)) as a from t order by a",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 48}, Table: name("t", "t", 36), Results: []stmt.ResultColumn{
			{Value: ex(ecall(stmt.FuncHex, 7, 25, ecall(stmt.FuncRandomblob, 11, 24, ev(stmt.Integer(4), 22, 23))), 7, 25), Alias: name("a", "a", 29)}},
			OrderBy: []stmt.OrderColumn{{Name: name("a", "a", 47), Result: 1}}}},
	{name: "a length of randomblob of 0", src: "select randomblob(0)", err: "s4ql: not supported: length of randomblob below 1 (at offset 18)"},
	{name: "a negative length of randomblob", src: "select randomblob(-1)", err: "s4ql: not supported: length of randomblob below 1 (at offset 18)"},
	{name: "a length of randomblob of -0 with a space", src: "select randomblob(- 0)", err: "s4ql: not supported: length of randomblob below 1 (at offset 18)"},
	{name: "a real length of randomblob", src: "select randomblob(2.5)", err: "s4ql: not supported: real as the length of randomblob (at offset 18)"},
	{name: "a negative real length of randomblob", src: "select randomblob(-2.5)", err: "s4ql: not supported: real as the length of randomblob (at offset 18)"},
	{name: "an infinite real length of randomblob", src: "select randomblob(1e400)", err: "s4ql: not supported: real as the length of randomblob (at offset 18)"},
	{name: "a string as the length of randomblob", src: "select randomblob('16')", err: "s4ql: not supported: text as the length of randomblob (at offset 18)"},
	{name: "a blob as the length of randomblob", src: "select randomblob(x'10')", err: "s4ql: not supported: blob as the length of randomblob (at offset 18)"},
	{name: "NULL as the length of randomblob", src: "select randomblob(null)", err: "s4ql: not supported: NULL as the length of randomblob (at offset 18)"},
	{name: "a concatenation as the length of randomblob", src: "select randomblob(w || 'a') from t", err: "s4ql: not supported: text as the length of randomblob (at offset 18)"},
	{name: "strftime as the length of randomblob", src: "select randomblob(strftime('%s'))", err: "s4ql: not supported: text as the length of randomblob (at offset 18)"},
	{name: "randomblob as the length of randomblob", src: "select randomblob(randomblob(4))", err: "s4ql: not supported: blob as the length of randomblob (at offset 18)"},
	{name: "a string in arithmetic as the length of randomblob", src: "select randomblob(1 + 'a')", err: "s4ql: not supported: string in arithmetic (at offset 22)"},
	{name: "randomblob without an argument", src: "select randomblob()", err: "s4ql: not supported: wrong number of arguments (at offset 18)"},
	{name: "randomblob with two arguments", src: "select randomblob(1, 2)", err: "s4ql: not supported: wrong number of arguments (at offset 19)"},
	{name: "randomblob of *", src: "select randomblob(*)", err: "s4ql: not supported: * as an argument (at offset 18)"},
	{name: "random", src: "select random()", err: "s4ql: not supported: random other than randomblob (at offset 7)"},
	{name: "random in mixed case in set", src: "update t set v = Random()", err: "s4ql: not supported: random other than randomblob (at offset 17)"},
	{name: "randomblob in arithmetic", src: "select randomblob(4) + 1", err: "s4ql: not supported: blob in arithmetic (at offset 7)"},
	{name: "a negated randomblob", src: "select -randomblob(4)", err: "s4ql: not supported: blob in arithmetic (at offset 8)"},
	{name: "randomblob in a concatenation", src: "select v || randomblob(4) from t", err: "s4ql: not supported: blob in a concatenation (at offset 12)"},
	{name: "randomblob as the argument of lower", src: "select lower(randomblob(4))", err: "s4ql: not supported: blob as an argument (at offset 13)"},
	{name: "randomblob in VALUES", src: "insert into t values (randomblob(4))",
		want: insertOf(36, nil, ex(ecall(stmt.FuncRandomblob, 22, 35, ev(stmt.Integer(4), 33, 34)), 22, 35))},
	{name: "randomblob in RETURNING", src: "update t set v = 1 returning randomblob(4)",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 42}, Table: name("t", "t", 7), Set: []stmt.Assignment{set(name("v", "v", 13), lit(stmt.Integer(1), 17, 18))}, Returning: retOf(19, 42, []stmt.ResultColumn{{Value: ex(ecall(stmt.FuncRandomblob, 29, 42, ev(stmt.Integer(4), 40, 41)), 29, 42), Text: "randomblob(4)"}})}},
	{name: "randomblob in an index", src: "create index i on t (randomblob(4))", err: "s4ql: not supported: index on an expression (at offset 21)"},
	{name: "strftime without a format", src: "select strftime()", err: "s4ql: not supported: strftime without a format (at offset 16)"},
	{name: "strftime with a space and no format", src: "update t set v = strftime( )", err: "s4ql: not supported: strftime without a format (at offset 27)"},
	{name: "strftime with the modifier utc", src: "select strftime('%Y', 'now', 'utc')", err: "s4ql: not supported: modifier of a date and time function; compute the value in the application and pass it as a ? (at offset 29)"},
	{name: "strftime with two modifiers", src: "update t set v = strftime('%Y', 'now', '+1 day', 'localtime')", err: "s4ql: not supported: modifier of a date and time function; compute the value in the application and pass it as a ? (at offset 39)"},
	{name: "strftime with the modifier subsec", src: "select * from t where v = strftime('%f', 'now', 'subsec')", err: "s4ql: not supported: modifier of a date and time function; compute the value in the application and pass it as a ? (at offset 48)"},
	{name: "strftime of a date", src: "select strftime('%Y', '2024-01-01')", err: "s4ql: not supported: time value other than 'now'; compute the value in the application and pass it as a ? (at offset 22)"},
	{name: "strftime of a parameter as the time value", src: "select strftime('%Y', ?)", err: "s4ql: not supported: time value other than 'now'; compute the value in the application and pass it as a ? (at offset 22)"},
	{name: "strftime of a column as the time value", src: "update t set v = strftime('%s', w)", err: "s4ql: not supported: time value other than 'now'; select the column and compute the value in the application (at offset 32)"},
	{name: "strftime of a number as the time value", src: "select strftime('%Y', 1700000000)", err: "s4ql: not supported: time value other than 'now'; compute the value in the application and pass it as a ? (at offset 22)"},
	{name: "strftime of now after a space", src: "select strftime('%Y', ' now')", err: "s4ql: not supported: time value other than 'now'; compute the value in the application and pass it as a ? (at offset 22)"},
	{name: "strftime of now before a space", src: "select strftime('%Y', 'now ')", err: "s4ql: not supported: time value other than 'now'; compute the value in the application and pass it as a ? (at offset 22)"},
	{name: "strftime of now in parentheses", src: "select strftime('%Y', ('now'))", err: "s4ql: not supported: time value other than 'now'; compute the value in the application and pass it as a ? (at offset 22)"},
	{name: "strftime of now in double quotes", src: `select strftime('%Y', "now")`, err: "s4ql: not supported: time value other than 'now'; write 'now' in single quotes, or select the column of that name and compute the value in the application (at offset 22)"},
	{name: "date of a table's column now in double quotes", src: `select date(t."now") from t`, err: "s4ql: not supported: time value other than 'now'; select the column and compute the value in the application (at offset 12)"},
	{name: "strftime of subsec as the time value", src: "select strftime('%f', 'subsec')", err: "s4ql: not supported: time value other than 'now'; compute the value in the application and pass it as a ? (at offset 22)"},
	{name: "strftime of a time value and a modifier", src: "select strftime('%Y', 'now()', 'utc')", err: "s4ql: not supported: time value other than 'now'; compute the value in the application and pass it as a ? (at offset 22)"},
	{name: "strftime of a number as the format", src: "select strftime(1)", err: "s4ql: not supported: number as an argument (at offset 16)"},
	{name: "strftime of NULL as the format", src: "update t set v = strftime(null, 'now')", err: "s4ql: not supported: NULL as an argument (at offset 26)"},
	{name: "strftime of a blob as the format", src: "select strftime(x'2559')", err: "s4ql: not supported: blob as an argument (at offset 16)"},
	{name: "strftime of a format in parentheses", src: "select strftime(('%Y'))", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 16)"},
	{name: "strftime with DISTINCT", src: "select strftime(distinct '%Y')", err: "s4ql: not supported: DISTINCT in a call; leave out DISTINCT (at offset 16)"},
	{name: "strftime in arithmetic", src: "update t set v = strftime('%s') + 1", err: "s4ql: not supported: text in arithmetic (at offset 17)"},
	{name: "datetime with a modifier", src: "select * from t where v < datetime('now', 'utc')", err: "s4ql: not supported: modifier of a date and time function; compute the value in the application and pass it as a ? (at offset 42)"},
	{name: "timediff", src: "select timediff('now', '2024-01-01')", err: "s4ql: not supported: timediff; compute the difference in the application (at offset 7)"},
	// The date and time functions of the current time and its keywords, in each place that takes an
	// expression, and their refusals.
	{name: "current_timestamp without FROM", src: "select current_timestamp",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 24}, Results: []stmt.ResultColumn{{Value: ex(ecurrent(stmt.FuncDatetime, 7, 24), 7, 24), Text: "current_timestamp"}}}},
	{name: "CURRENT_DATE in upper case without FROM", src: "select CURRENT_DATE",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 19}, Results: []stmt.ResultColumn{{Value: ex(ecurrent(stmt.FuncDate, 7, 19), 7, 19), Text: "CURRENT_DATE"}}}},
	{name: "current_time in mixed case without FROM", src: "select Current_Time",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 19}, Results: []stmt.ResultColumn{{Value: ex(ecurrent(stmt.FuncTime, 7, 19), 7, 19), Text: "Current_Time"}}}},
	{name: "date without an argument without FROM", src: "select date()",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 13}, Results: []stmt.ResultColumn{{Value: ex(ecurrent(stmt.FuncDate, 7, 13), 7, 13), Text: "date()"}}}},
	{name: "date of now without FROM", src: "select date('now')",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 18}, Results: []stmt.ResultColumn{{Value: ex(ecurrent(stmt.FuncDate, 7, 18), 7, 18), Text: "date('now')"}}}},
	{name: "time without an argument without FROM", src: "select time()",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 13}, Results: []stmt.ResultColumn{{Value: ex(ecurrent(stmt.FuncTime, 7, 13), 7, 13), Text: "time()"}}}},
	{name: "time of now in upper case without FROM", src: "select time('NOW')",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 18}, Results: []stmt.ResultColumn{{Value: ex(ecurrent(stmt.FuncTime, 7, 18), 7, 18), Text: "time('NOW')"}}}},
	{name: "datetime of now with spaces and a comment without FROM", src: "select datetime ( /* now */ 'now' )",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 35}, Results: []stmt.ResultColumn{{Value: ex(ecurrent(stmt.FuncDatetime, 7, 35), 7, 35), Text: "datetime ( /* now */ 'now' )"}}}},
	{name: "unixepoch in upper case without an argument without FROM", src: "select UNIXEPOCH()",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 18}, Results: []stmt.ResultColumn{{Value: ex(ecurrent(stmt.FuncUnixepoch, 7, 18), 7, 18), Text: "UNIXEPOCH()"}}}},
	{name: "unixepoch of now without FROM", src: "select unixepoch('now')",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 23}, Results: []stmt.ResultColumn{{Value: ex(ecurrent(stmt.FuncUnixepoch, 7, 23), 7, 23), Text: "unixepoch('now')"}}}},
	{name: "julianday in double quotes without FROM", src: `select "julianday"('nOw')`,
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 25}, Results: []stmt.ResultColumn{{Value: ex(ecurrent(stmt.FuncJulianday, 7, 25), 7, 25), Text: `"julianday"('nOw')`}}}},
	{name: "julianday without an argument without FROM", src: "select julianday()",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 18}, Results: []stmt.ResultColumn{{Value: ex(ecurrent(stmt.FuncJulianday, 7, 18), 7, 18), Text: "julianday()"}}}},
	{name: "current_timestamp in set", src: "update t set v = current_timestamp", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 34}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(ecurrent(stmt.FuncDatetime, 17, 34), 17, 34))}}},
	{name: "current_time in a concatenation", src: "update t set v = w || current_time", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 34}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(eop(stmt.ExprConcat, 17, 34, ec("w", 17), ecurrent(stmt.FuncTime, 22, 34)), 17, 34))}}},
	{name: "unixepoch in arithmetic", src: "update t set v = unixepoch() - 86400", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 36}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(eop(stmt.ExprSubtract, 17, 36, ecurrent(stmt.FuncUnixepoch, 17, 28), ev(stmt.Integer(86400), 31, 36)), 17, 36))}}},
	{name: "a negated julianday", src: "update t set v = -julianday('now')", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 34}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(eneg(17, 34, ecurrent(stmt.FuncJulianday, 18, 34)), 17, 34))}}},
	{name: "current_date in hex", src: "update t set v = hex(current_date)", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 34}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(ecall(stmt.FuncHex, 17, 34, ecurrent(stmt.FuncDate, 21, 33)), 17, 34))}}},
	{name: "unixepoch as the length of randomblob", src: "update t set v = randomblob(unixepoch())", want: &stmt.Update{Span: stmt.Span{Start: 0, End: 40}, Table: name("t", "t", 7),
		Set: []stmt.Assignment{set(name("v", "v", 13), ex(ecall(stmt.FuncRandomblob, 17, 40, ecurrent(stmt.FuncUnixepoch, 28, 39)), 17, 40))}}},
	{name: "current_timestamp on the left and date on the right in where", src: "select * from t where current_timestamp >= v and w = date('now')", want: &stmt.Select{Span: stmt.Span{Start: 0, End: 64}, Table: name("t", "t", 14),
		Where: []stmt.Condition{condFirst(name("v", "v", 43), stmt.OpLessOrEqual, ex(ecurrent(stmt.FuncDatetime, 22, 39), 22, 39)), cond(name("w", "w", 49), stmt.OpEqual, ex(ecurrent(stmt.FuncDate, 53, 64), 53, 64))}}},
	{name: "a default of current_timestamp", src: "create table t (k int primary key, v text default current_timestamp) strict, without rowid",
		want: defaulted(90, stmt.TypeText, dexpr(ecurrent(stmt.FuncDatetime, 50, 67), 50, 67))},
	{name: "a default of current_date in upper case", src: "create table t (k int primary key, v text default CURRENT_DATE) strict, without rowid",
		want: defaulted(85, stmt.TypeText, dexpr(ecurrent(stmt.FuncDate, 50, 62), 50, 62))},
	{name: "a default of current_time in parentheses", src: "create table t (k int primary key, v text default (current_time)) strict, without rowid",
		want: defaulted(87, stmt.TypeText, dexpr(ecurrent(stmt.FuncTime, 51, 63), 51, 63))},
	{name: "a default of datetime", src: "create table t (k int primary key, v text default (datetime('now'))) strict, without rowid",
		want: defaulted(90, stmt.TypeText, dexpr(ecurrent(stmt.FuncDatetime, 51, 66), 51, 66))},
	{name: "a default of unixepoch", src: "create table t (k int primary key, v integer default (unixepoch())) strict, without rowid",
		want: defaulted(89, stmt.TypeInteger, dexpr(ecurrent(stmt.FuncUnixepoch, 54, 65), 54, 65))},
	{name: "a default of unixepoch of an INT column", src: "create table t (k int primary key, v int default (unixepoch('now'))) strict, without rowid",
		want: defaulted(90, stmt.TypeInt, dexpr(ecurrent(stmt.FuncUnixepoch, 50, 66), 50, 66))},
	{name: "a default of julianday", src: "create table t (k int primary key, v real default (julianday('now'))) strict, without rowid",
		want: defaulted(91, stmt.TypeReal, dexpr(ecurrent(stmt.FuncJulianday, 51, 67), 51, 67))},
	{name: "a default that concatenates current_timestamp", src: "create table t (k int primary key, v text default (current_timestamp || 'a')) strict, without rowid",
		want: defaulted(99, stmt.TypeText, dexpr(eop(stmt.ExprConcat, 51, 75, ecurrent(stmt.FuncDatetime, 51, 68), ev(stmt.Text("a"), 72, 75)), 51, 75))},
	{name: "a default of current_timestamp for an INT column", src: "create table t (k int primary key, v int default current_timestamp) strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 49)"},
	{name: "a default of unixepoch for a TEXT column", src: "create table t (k int primary key, v text default (unixepoch())) strict, without rowid", err: "s4ql: not supported: DEFAULT of another type than its column (at offset 50)"},
	{name: "a default of current_date after a + sign", src: "create table t (k int primary key, v text default +current_date) strict, without rowid", err: "s4ql: not supported: + sign (at offset 50)"},
	{name: "date with the modifier subsec", src: "select date('now', 'subsec')", err: "s4ql: not supported: modifier of a date and time function; leave it out, which gives the same value (at offset 19)"},
	{name: "julianday with the modifier SUBSECOND", src: "select julianday('now', 'SUBSECOND')", err: "s4ql: not supported: modifier of a date and time function; leave it out, which gives the same value (at offset 24)"},
	{name: "time with the modifier subsec", src: "select time('now', 'subsec')", err: "s4ql: not supported: modifier of a date and time function; write strftime('%H:%M:%f') (at offset 19)"},
	{name: "datetime with the modifier subsecond", src: "select datetime('now', 'subsecond')", err: "s4ql: not supported: modifier of a date and time function; write date() || ' ' || strftime('%H:%M:%f') (at offset 23)"},
	{name: "datetime with subsec and another modifier", src: "select datetime('now', 'subsec', '+1 day')", err: "s4ql: not supported: modifier of a date and time function; compute the value in the application and pass it as a ? (at offset 23)"},
	{name: "unixepoch with subsec and another modifier", src: "select unixepoch('now', 'subsec', '-1 day')", err: "s4ql: not supported: modifier of a date and time function; compute the value in the application and pass it as a ? (at offset 24)"},
	{name: "a length of the greatest julianday", src: "select randomblob(max(julianday())) from t", err: "s4ql: not supported: real as the length of randomblob (at offset 18)"},
	{name: "unixepoch with the modifier subsec", src: "select unixepoch('now', 'subsec')", err: "s4ql: not supported: modifier of a date and time function; compute the value in the application and pass it as a ? (at offset 24)"},
	{name: "unixepoch with a modifier", src: "select unixepoch('now', '-1 day')", err: "s4ql: not supported: modifier of a date and time function; add or subtract seconds, as in unixepoch() - 86400 for '-1 day', or compute the value in the application and pass it as a ? (at offset 24)"},
	{name: "date with a column as a modifier", src: "select date('now', v) from t", err: "s4ql: not supported: modifier of a date and time function; select the column and compute the value in the application (at offset 19)"},
	{name: "unixepoch with a modifier of a column", src: "select unixepoch('now', v || ' day') from t", err: "s4ql: not supported: modifier of a date and time function; select the column and compute the value in the application (at offset 24)"},
	{name: "date of an expression with a column", src: "select date(v || ' 00:00') from t", err: "s4ql: not supported: time value other than 'now'; select the column and compute the value in the application (at offset 12)"},
	{name: "date with a column in the second modifier", src: "select date('now', 'start of month', '-' || k || ' month') from t", err: "s4ql: not supported: modifier of a date and time function; select the column and compute the value in the application (at offset 19)"},
	{name: "strftime of a date with a column as the format", src: "select strftime(v, '2026-12-23') from t", err: "s4ql: not supported: time value other than 'now'; select the column and compute the value in the application (at offset 19)"},
	{name: "a default of timediff", src: "create table t (k int primary key, v text default (timediff('now', '2026-01-01'))) strict, without rowid", err: "s4ql: not supported: timediff; leave the DEFAULT out, compute the value in the application, and pass it as a ? in each INSERT (at offset 51)"},
	{name: "strftime of a deep format in returning", src: "delete from t returning strftime('a'" + strings.Repeat(" || 'a'", 1100) + ", '2026-01-01')", err: "s4ql: not supported: expression deeper than SQLite's limit (at offset 7030)"},
	{name: "date with a parameter as a modifier", src: "select date('now', ?)", err: "s4ql: not supported: modifier of a date and time function; compute the value in the application and pass it as a ? (at offset 19)"},
	{name: "date of a date", src: "select date('2026-12-23')", err: "s4ql: not supported: time value other than 'now'; compute the value in the application and pass it as a ? (at offset 12)"},
	{name: "datetime of a column", src: "select datetime(v) from t", err: "s4ql: not supported: time value other than 'now'; select the column and compute the value in the application (at offset 16)"},
	{name: "date with DISTINCT", src: "select date(distinct 'now')", err: "s4ql: not supported: DISTINCT in a call; leave out DISTINCT (at offset 12)"},
	{name: "date of a star", src: "select date(*)", err: "s4ql: not supported: * as an argument (at offset 12)"},
	{name: "time with FILTER", src: "select time() filter (where 1)", err: "s4ql: not supported: FILTER clause (at offset 14)"},
	{name: "date in brackets", src: "select [date]()", err: "s4ql: not supported: name in brackets (at offset 7)"},
	{name: "current_timestamp in parentheses", src: "update t set v = (current_timestamp)", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 17)"},
	{name: "current_timestamp in arithmetic", src: "update t set v = 1 + current_timestamp", err: "s4ql: not supported: text in arithmetic (at offset 21)"},
	{name: "a negated current_timestamp", src: "update t set v = -current_timestamp", err: "s4ql: not supported: text in arithmetic (at offset 18)"},
	{name: "datetime in arithmetic", src: "update t set v = datetime() * 2", err: "s4ql: not supported: text in arithmetic (at offset 17)"},
	{name: "unixepoch in a concatenation", src: "update t set v = 'a' || unixepoch()", err: "s4ql: not supported: number in a concatenation (at offset 24)"},
	{name: "julianday as an argument", src: "update t set v = lower(julianday())", err: "s4ql: not supported: number as an argument (at offset 23)"},
	{name: "julianday as the length of randomblob", src: "update t set v = randomblob(julianday())", err: "s4ql: not supported: real as the length of randomblob (at offset 28)"},
	{name: "current_date as the length of randomblob", src: "update t set v = randomblob(current_date)", err: "s4ql: not supported: text as the length of randomblob (at offset 28)"},
	{name: "current_date before is null in where", src: "select * from t where current_date is null", err: "s4ql: not supported: value before IS (at offset 22)"},
	{name: "unixepoch in values", src: "insert into t values (1, unixepoch())",
		want: insertOf(37, nil, stmt.Term{Value: stmt.Integer(1), Span: stmt.Span{Start: 22, End: 23}}, ex(ecurrent(stmt.FuncUnixepoch, 25, 36), 25, 36))},
	{name: "current_timestamp in returning", src: "update t set v = 1 returning k, current_timestamp",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 49}, Table: name("t", "t", 7), Set: []stmt.Assignment{set(name("v", "v", 13), lit(stmt.Integer(1), 17, 18))},
			Returning: retOf(19, 49, []stmt.ResultColumn{{Column: name("k", "k", 29)}, {Value: ex(ecurrent(stmt.FuncDatetime, 32, 49), 32, 49), Text: "current_timestamp"}})}},
	{name: "current_timestamp in the select list of a subquery", src: "select * from t where v = (select current_timestamp)", err: "s4ql: not supported: date or time in the select list of a subquery; write it in place of the subquery, or max() of it, without ORDER BY and LIMIT 1, where the subquery has a FROM (at offset 34)"},
	{name: "date in the select list of a subquery with a table", src: "delete from t where v = (select date() from u where k = 1)", err: "s4ql: not supported: date or time in the select list of a subquery; write it in place of the subquery, or max() of it, without ORDER BY and LIMIT 1, where the subquery has a FROM (at offset 32)"},
	{name: "current_date in group by", src: "select count(*) from t group by current_date", err: "s4ql: not supported: value in GROUP BY; leave out GROUP BY, with any DISTINCT, ORDER BY, and LIMIT above zero, and add count(*) > 0 to HAVING (at offset 32)"},
	{name: "current_time with parentheses", src: "select current_time()", err: `near "(": syntax error`},
	{name: "strftime in an index", src: "create index i on t (strftime('%Y', 'now'))", err: "s4ql: not supported: index on an expression (at offset 21)"},
	{name: "strftime in values", src: "insert into t values (strftime('%Y'))",
		want: insertOf(37, nil, ex(ecall(stmt.FuncStrftime, 22, 36, ev(stmt.Text("%Y"), 31, 35)), 22, 36))},
	{name: "strftime in returning", src: "update t set v = 1 returning strftime('%Y')",
		want: &stmt.Update{Span: stmt.Span{Start: 0, End: 43}, Table: name("t", "t", 7), Set: []stmt.Assignment{set(name("v", "v", 13), lit(stmt.Integer(1), 17, 18))},
			Returning: retOf(19, 43, []stmt.ResultColumn{{Value: ex(ecall(stmt.FuncStrftime, 29, 43, ev(stmt.Text("%Y"), 38, 42)), 29, 43), Text: "strftime('%Y')"}})}},
	{name: "current_date in the returning of a delete", src: "delete from t where v = 1 returning v, current_date",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 51}, Table: name("t", "t", 12), Where: []stmt.Condition{cond(name("v", "v", 20), stmt.OpEqual, lit(stmt.Integer(1), 24, 25))},
			Returning: retOf(26, 51, []stmt.ResultColumn{{Column: name("v", "v", 36)}, {Value: ex(ecurrent(stmt.FuncDate, 39, 51), 39, 51), Text: "current_date"}})}},
	{name: "strftime of a column in the returning of a delete", src: "delete from t returning strftime(v)",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 35}, Table: name("t", "t", 12),
			Returning: retOf(14, 35, []stmt.ResultColumn{{Value: ex(ecall(stmt.FuncStrftime, 24, 35, ec("v", 33)), 24, 35), Text: "strftime(v)"}})}},
	{name: "date of a column in returning", src: "update t set v = 1 returning date(w)", err: "s4ql: not supported: time value other than 'now'; return the column and compute the value in the application (at offset 34)"},
	{name: "date with a modifier in returning", src: "delete from t returning date('now', '+1 day')", err: "s4ql: not supported: modifier of a date and time function; compute the value in the application and pass it as a ? (at offset 36)"},
	{name: "strftime without a format in returning", src: "delete from t returning strftime()", err: "s4ql: not supported: strftime without a format (at offset 33)"},
	{name: "date of a date in the select list of a subquery", src: "select * from t where v = (select date('2026-12-23'))", err: "s4ql: not supported: date or time in the select list of a subquery; compute the value in the application, and pass it as a ? in place of the subquery, or as max(?) in it where it has a FROM (at offset 34)"},
	{name: "strftime of a column in the select list of a subquery", src: "select * from t where v = (select strftime(w) from u)", err: "s4ql: not supported: date or time in the select list of a subquery; select the column in a statement of its own, compute the value in the application, and pass it as a ? in place of the subquery (at offset 34)"},
	{name: "strftime of a concatenation in the select list of a subquery", src: "select * from t where v = (select strftime('%Y' || w) from u)", err: "s4ql: not supported: date or time in the select list of a subquery; select the column in a statement of its own, compute the value in the application, and pass it as a ? in place of the subquery (at offset 34)"},
	{name: "strftime of a parameter in the select list of a subquery", src: "select * from t where v = (select strftime(?, 'now') from u)", err: "s4ql: not supported: date or time in the select list of a subquery; write it in place of the subquery, or max() of it, without ORDER BY and LIMIT 1, where the subquery has a FROM (at offset 34)"},
	{name: "strftime of random bytes in the select list of a subquery", src: "select * from t where v = (select strftime(hex(randomblob(1))) from u)", err: "s4ql: not supported: date or time in the select list of a subquery; compute the value in the application, and pass it as a ? in place of the subquery, or as max(?) in it where it has a FROM (at offset 34)"},
	{name: "strftime of random bytes in returning", src: "delete from t returning strftime(hex(randomblob(1)))",
		want: &stmt.Delete{Span: stmt.Span{Start: 0, End: 52}, Table: name("t", "t", 12),
			Returning: retOf(14, 52, []stmt.ResultColumn{{Value: ex(ecall(stmt.FuncStrftime, 24, 52, ecall(stmt.FuncHex, 33, 51, ecall(stmt.FuncRandomblob, 37, 50, ev(stmt.Integer(1), 48, 49)))), 24, 52), Text: "strftime(hex(randomblob(1)))"}})}},
	{name: "date with FILTER in the select list of a subquery", src: "select * from t where v = (select date() filter (where 1) from u)", err: "s4ql: not supported: date or time in the select list of a subquery; compute the value in the application, and pass it as a ? in place of the subquery, or as max(?) in it where it has a FROM (at offset 34)"},
	{name: "strftime without a format in the select list of a subquery", src: "select * from t where v = (select strftime() from u)", err: "s4ql: not supported: date or time in the select list of a subquery; compute the value in the application, and pass it as a ? in place of the subquery, or as max(?) in it where it has a FROM (at offset 34)"},
	{name: "date of a column in the select list of a subquery", src: "select * from t where v = (select date(w) from u)", err: "s4ql: not supported: date or time in the select list of a subquery; select the column in a statement of its own, compute the value in the application, and pass it as a ? in place of the subquery (at offset 34)"},
	{name: "a default of unixepoch with a modifier", src: "create table t (k int primary key, v int default (unixepoch('now', '-1 day'))) strict, without rowid", err: "s4ql: not supported: modifier of a date and time function; add or subtract seconds, as in unixepoch() - 86400 for '-1 day', or leave the DEFAULT out, compute the value in the application, and pass it as a ? in each INSERT (at offset 67)"},
	{name: "strftime without its closing parenthesis", src: "select strftime('%Y', 'now'", err: "incomplete input"},
	{name: "strftime with a comma after now", src: "update t set v = strftime('%Y', 'now',)", err: `near ")": syntax error`},

	// Text that is not supported.
	{name: "a function that s4ql does not have in set", src: "update t set v = sign(w)", err: "s4ql: not supported: function that s4ql does not have; select the column and compute the value in the application (at offset 17)"},
	{name: "upper", src: "update t set v = quote(w)", err: "s4ql: not supported: function that s4ql does not have; select the column and compute the value in the application (at offset 17)"},
	{name: "a function that s4ql does not have in arithmetic", src: "update t set v = w + sign(w)", err: "s4ql: not supported: function that s4ql does not have; select the column and compute the value in the application (at offset 21)"},
	{name: "a negated function that s4ql does not have", src: "update t set v = 1 + -sign(v)", err: "s4ql: not supported: function that s4ql does not have; select the column and compute the value in the application (at offset 22)"},
	{name: "a function that s4ql does not have in a concatenation", src: "update t set v = w || quote(w)", err: "s4ql: not supported: function that s4ql does not have; select the column and compute the value in the application (at offset 22)"},
	{name: "a function that s4ql does not have in where", src: "select * from t where quote(v) = 1", err: "s4ql: not supported: function that s4ql does not have; select the column and compute the value in the application (at offset 22)"},
	{name: "lower without an argument", src: "update t set v = lower()", err: "s4ql: not supported: wrong number of arguments (at offset 23)"},
	{name: "hex without an argument", src: "update t set v = hex( )", err: "s4ql: not supported: wrong number of arguments (at offset 22)"},
	{name: "lower with two arguments", src: "update t set v = lower(w, w)", err: "s4ql: not supported: wrong number of arguments (at offset 24)"},
	{name: "hex with three arguments", src: "select * from t where v = hex(w, 1, 2)", err: "s4ql: not supported: wrong number of arguments (at offset 31)"},
	{name: "hex of *", src: "update t set v = hex(*)", err: "s4ql: not supported: * as an argument (at offset 21)"},
	{name: "lower with DISTINCT", src: "update t set v = lower(distinct w)", err: "s4ql: not supported: DISTINCT in a call; leave out DISTINCT (at offset 23)"},
	{name: "hex with ALL", src: "update t set v = hex(all w)", err: "s4ql: not supported: ALL in a call; leave out ALL (at offset 21)"},
	{name: "lower with ORDER BY", src: "update t set v = lower(w order by w)", err: "s4ql: not supported: ORDER BY clause (at offset 25)"},
	{name: "lower with FILTER", src: "update t set v = lower(w) filter (where 1)", err: "s4ql: not supported: FILTER clause (at offset 26)"},
	{name: "hex with OVER", src: "update t set v = hex(w) over ()", err: "s4ql: not supported: OVER after a function that is no window function; leave out OVER (at offset 17)"},
	{name: "lower in brackets", src: "update t set v = [lower](w)", err: "s4ql: not supported: name in brackets (at offset 17)"},
	{name: "hex in backticks", src: "update t set v = `hex`(w)", err: "s4ql: not supported: name in backticks (at offset 17)"},
	{name: "two numbers in a concatenation", src: "update t set v = 1 || 2", err: "s4ql: not supported: number in a concatenation (at offset 17)"},
	{name: "an integer in a concatenation", src: "update t set v = w || 1", err: "s4ql: not supported: number in a concatenation (at offset 22)"},
	{name: "a negative integer in a concatenation", src: "update t set v = w || -1", err: "s4ql: not supported: number in a concatenation (at offset 22)"},
	{name: "a real in a concatenation", src: "select * from t where v = 1.5 || w", err: "s4ql: not supported: number in a concatenation (at offset 26)"},
	{name: "a hex literal in a concatenation", src: "update t set v = w || 0x10", err: "s4ql: not supported: number in a concatenation (at offset 22)"},
	{name: "NULL in a concatenation", src: "update t set v = w || null", err: "s4ql: not supported: NULL in a concatenation (at offset 22)"},
	{name: "a blob in a concatenation", src: "update t set v = x'01' || w", err: "s4ql: not supported: blob in a concatenation (at offset 17)"},
	{name: "arithmetic in a concatenation", src: "update t set v = w || (w + 1)", err: "s4ql: not supported: number in a concatenation (at offset 23)"},
	{name: "a negation in a concatenation", src: "update t set v = w || -w", err: "s4ql: not supported: number in a concatenation (at offset 22)"},
	{name: "a negated parameter in a concatenation", src: "update t set v = -? || w", err: "s4ql: not supported: number in a concatenation (at offset 17)"},
	{name: "a concatenation in arithmetic, by precedence", src: "update t set v = w + 1 || 'a'", err: "s4ql: not supported: text in arithmetic (at offset 21)"},
	{name: "a concatenation in parentheses in arithmetic", src: "update t set v = (w || 'a') * 2", err: "s4ql: not supported: text in arithmetic (at offset 18)"},
	{name: "lower in arithmetic", src: "update t set v = w * lower(w)", err: "s4ql: not supported: text in arithmetic (at offset 21)"},
	{name: "a negated hex", src: "update t set v = -hex(w)", err: "s4ql: not supported: text in arithmetic (at offset 18)"},
	{name: "hex in a negation of parentheses", src: "select * from t where v = -(1 + hex(w))", err: "s4ql: not supported: text in arithmetic (at offset 32)"},
	{name: "a number as the argument of lower", src: "update t set v = lower(1)", err: "s4ql: not supported: number as an argument (at offset 23)"},
	{name: "a negative number as the argument of hex", src: "update t set v = hex(-1)", err: "s4ql: not supported: number as an argument (at offset 21)"},
	{name: "NULL as the argument of hex", src: "update t set v = hex(null)", err: "s4ql: not supported: NULL as an argument (at offset 21)"},
	{name: "a blob as the argument of lower", src: "update t set v = lower(x'41')", err: "s4ql: not supported: blob as an argument (at offset 23)"},
	{name: "arithmetic as the argument of hex", src: "update t set v = hex(w + 1)", err: "s4ql: not supported: number as an argument (at offset 21)"},
	{name: "a negation as the argument of lower", src: "update t set v = lower(-w)", err: "s4ql: not supported: number as an argument (at offset 23)"},
	{name: "a string after a sign as the argument of lower", src: "update t set v = lower(-'a')", err: "s4ql: not supported: string after a sign (at offset 24)"},
	{name: "a column in parentheses as the argument", src: "update t set v = lower((w))", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 23)"},
	{name: "a concatenation in parentheses as the argument", src: "update t set v = hex((w || 'a'))", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 21)"},
	{name: "a call in parentheses", src: "update t set v = (lower(w))", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 17)"},
	{name: "a call in parentheses in a concatenation", src: "update t set v = 'a' || (hex(w))", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 24)"},
	{name: "a call tested for NULL", src: "select * from t where lower(v) is null", err: "s4ql: not supported: function call (at offset 22)"},
	{name: "a call in the select list", src: "select lower(v) from t",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 22}, Table: name("t", "t", 21), Results: []stmt.ResultColumn{
			{Value: ex(ecall(stmt.FuncLower, 7, 15, ec("v", 13)), 7, 15), Text: "lower(v)"}}}},
	{name: "a call in values", src: "insert into t values (lower('a'))",
		want: insertOf(33, nil, ex(ecall(stmt.FuncLower, 22, 32, ev(stmt.Text("a"), 28, 31)), 22, 32))},
	{name: "a concatenation in values", src: "insert into t values ('a' || 'b')",
		want: insertOf(33, nil, ex(eop(stmt.ExprConcat, 22, 32, ev(stmt.Text("a"), 22, 25), ev(stmt.Text("b"), 29, 32)), 22, 32))},
	{name: "a concatenation without a column compared with a value", src: "select * from t where 'a' || 'b' = 'ab'",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 39}, Table: name("t", "t", 14), Where: []stmt.Condition{{Tested: ex(eop(stmt.ExprConcat, 22, 32, ev(stmt.Text("a"), 22, 25), ev(stmt.Text("b"), 29, 32)), 22, 32), Operator: stmt.OpEqual, Value: lit(stmt.Text("ab"), 35, 39)}}}},
	{name: "a call without a column compared with a value", src: "select * from t where ? = lower(?)",
		want: &stmt.Select{Span: stmt.Span{Start: 0, End: 34}, Table: name("t", "t", 14), Where: []stmt.Condition{{Tested: param(1, 22), Operator: stmt.OpEqual, Value: ex(ecall(stmt.FuncLower, 26, 34, ep(2, 32)), 26, 34)}}}},
	{name: "a concatenation with COLLATE", src: "update t set v = w || 'a' collate nocase", err: "s4ql: not supported: COLLATE (at offset 22)"},
	{name: "a call with COLLATE", src: "update t set v = lower(w) collate nocase", err: "s4ql: not supported: COLLATE (at offset 17)"},
	{name: "a subquery in a concatenation", src: "update t set v = w || (select k from u)", err: "s4ql: not supported: subquery in an expression; compute the value in the list of the subquery, as in (SELECT coalesce(max(c), 0) + 1 FROM ...), where max(c) is the c of its only row, or, if it has GROUP BY, HAVING, or LIMIT, select the primary keys and its value first, in the same transaction, compute in the application, and write the rows by their keys (at offset 22)"},
	{name: "TRUE as the argument of lower", src: "update t set v = lower(true)", err: "s4ql: not supported: TRUE or FALSE (at offset 23)"},
	{name: "a column with the name of a table in a call", src: "update t set v = hex(t.w)", err: "s4ql: not supported: column with the name of a table; write the name of the column alone (at offset 21)"},
	{name: "a number with a digit separator in a concatenation", src: "update t set v = w || 1_000", err: "s4ql: not supported: number in a concatenation (at offset 22)"},
	{name: "the remainder in a concatenation", src: "update t set v = 'a' || (w % 2)", err: "s4ql: not supported: binary operator (at offset 25)"},
	{name: "lower with ORDER BY and no argument", src: "update t set v = lower(order by w)", err: "s4ql: not supported: wrong number of arguments (at offset 23)"},
	{name: "a call alone as a condition", src: "select * from t where lower(v)", err: "s4ql: not supported: function call (at offset 22)"},
	{name: "a call in arithmetic with a refused argument, refused for its place first", src: "update t set v = lower(1) + 2", err: "s4ql: not supported: text in arithmetic (at offset 17)"},
	{name: "a concatenation in arithmetic with a refused operand, refused for its place first", src: "update t set v = 'a' || 1 + 2", err: "s4ql: not supported: text in arithmetic (at offset 17)"},
	{name: "a call without its closing parenthesis", src: "update t set v = lower(w", err: "incomplete input"},
	{name: "a concatenation without a right operand", src: "update t set v = w ||", err: "incomplete input"},
	{name: "a call with an empty second argument", src: "update t set v = lower(w,)", err: `near ")": syntax error`},
	{name: "two concatenations", src: "update t set v = w || || w", err: `near "||": syntax error`},
	{name: "a function with the name of a schema", src: "update t set v = main.lower(w)", err: `near "(": syntax error`},

	// Upserts: ON CONFLICT with a target, and DO NOTHING or DO UPDATE, where excluded.c is the column c
	// of the row of the insert.
	{name: "an upsert that does nothing", src: "insert into t (k, v) values (1, 2) on conflict (k) do nothing", want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 61}, Table: name("t", "t", 12),
		Columns: []stmt.Name{name("k", "k", 15), name("v", "v", 18)}, Values: []stmt.Term{lit(stmt.Integer(1), 29, 30), lit(stmt.Integer(2), 32, 33)},
		Conflict: nothing(35, 61, name("k", "k", 48))}},
	{name: "an upsert that updates with the value of the insert", src: "insert into t (k, v) values (1, 2) on conflict (k) do update set v = excluded.v", want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 79}, Table: name("t", "t", 12),
		Columns: []stmt.Name{name("k", "k", 15), name("v", "v", 18)}, Values: []stmt.Term{lit(stmt.Integer(1), 29, 30), lit(stmt.Integer(2), 32, 33)},
		Conflict: doUpdate(35, 79, []stmt.Name{name("k", "k", 48)}, []stmt.Assignment{set(name("v", "v", 65), ex(exc(69, "v", 78), 69, 79))})}},
	{name: "an upsert with parameters, arithmetic, conditions, and returning, the parameters in the order of the text",
		src: "insert into t (k, v) values (?, ?) on conflict (k) do update set v = excluded.v + v, w = ? where excluded.v > v and w is not null returning *",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 141}, Table: name("t", "t", 12),
			Columns: []stmt.Name{name("k", "k", 15), name("v", "v", 18)}, Values: []stmt.Term{param(1, 29), param(2, 32)},
			Conflict: doUpdate(35, 129, []stmt.Name{name("k", "k", 48)},
				[]stmt.Assignment{set(name("v", "v", 65), ex(eop(stmt.ExprAdd, 69, 83, exc(69, "v", 78), ec("v", 82)), 69, 83)), set(name("w", "w", 85), param(3, 89))},
				condFirst(name("v", "v", 110), stmt.OpLess, ex(exc(97, "v", 106), 97, 107)), cond(name("w", "w", 116), stmt.OpIsNotNull, stmt.Term{})),
			Returning: ret(130, 141)}},
	{name: "a column of excluded tested for NULL", src: "insert into t values (1, 2) on conflict (k) do update set v = 1 where excluded.v is null", want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 88}, Table: name("t", "t", 12),
		Values:   []stmt.Term{lit(stmt.Integer(1), 22, 23), lit(stmt.Integer(2), 25, 26)},
		Conflict: doUpdate(28, 88, []stmt.Name{name("k", "k", 41)}, []stmt.Assignment{set(name("v", "v", 58), lit(stmt.Integer(1), 62, 63))}, condExpr(exc(70, "v", 79), stmt.OpIsNull, stmt.Term{}, false))}},
	{name: "excluded in upper case, in double quotes, and with spaces around the dot", src: `insert into t values (1, 2, 3) on conflict ("k") do update set v = EXCLUDED."v", w = "excluded" . w`,
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 99}, Table: name("t", "t", 12),
			Values: []stmt.Term{lit(stmt.Integer(1), 22, 23), lit(stmt.Integer(2), 25, 26), lit(stmt.Integer(3), 28, 29)},
			Conflict: doUpdate(31, 99, []stmt.Name{name(`"k"`, "k", 44)}, []stmt.Assignment{
				set(name("v", "v", 63), ex(stmt.Expression{Kind: stmt.ExprExcluded, Table: name("EXCLUDED", "EXCLUDED", 67), Column: name(`"v"`, "v", 76), Span: stmt.Span{Start: 67, End: 79}}, 67, 79)),
				set(name("w", "w", 81), ex(stmt.Expression{Kind: stmt.ExprExcluded, Table: name(`"excluded"`, "excluded", 85), Column: name("w", "w", 98), Span: stmt.Span{Start: 85, End: 99}}, 85, 99))})}},
	{name: "a column of excluded compared with another", src: "insert into t values (1, 2, 3) on conflict (k) do update set v = 1 where excluded.v = excluded.w", want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 96}, Table: name("t", "t", 12),
		Values:   []stmt.Term{lit(stmt.Integer(1), 22, 23), lit(stmt.Integer(2), 25, 26), lit(stmt.Integer(3), 28, 29)},
		Conflict: doUpdate(31, 96, []stmt.Name{name("k", "k", 44)}, []stmt.Assignment{set(name("v", "v", 61), lit(stmt.Integer(1), 65, 66))}, condExpr(exc(73, "v", 82), stmt.OpEqual, ex(exc(86, "w", 95), 86, 96), false))}},
	{name: "a value compared with a column of excluded", src: "insert into t values (1, 2) on conflict (k) do update set v = 1 where 1 < excluded.v", want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 84}, Table: name("t", "t", 12),
		Values:   []stmt.Term{lit(stmt.Integer(1), 22, 23), lit(stmt.Integer(2), 25, 26)},
		Conflict: doUpdate(28, 84, []stmt.Name{name("k", "k", 41)}, []stmt.Assignment{set(name("v", "v", 58), lit(stmt.Integer(1), 62, 63))}, condExpr(exc(74, "v", 83), stmt.OpGreater, lit(stmt.Integer(1), 70, 71), true))}},
	{name: "a parameter compared with a column of excluded", src: "insert into t values (1, 2) on conflict (k) do update set v = 1 where ? = excluded.v", want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 84}, Table: name("t", "t", 12),
		Values:   []stmt.Term{lit(stmt.Integer(1), 22, 23), lit(stmt.Integer(2), 25, 26)},
		Conflict: doUpdate(28, 84, []stmt.Name{name("k", "k", 41)}, []stmt.Assignment{set(name("v", "v", 58), lit(stmt.Integer(1), 62, 63))}, condExpr(exc(74, "v", 83), stmt.OpEqual, param(1, 70), true))}},
	{name: "text of a column of excluded", src: "insert into t values (1, 'a') on conflict (k) do update set w = lower(excluded.w) || 'a'", want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 88}, Table: name("t", "t", 12),
		Values: []stmt.Term{lit(stmt.Integer(1), 22, 23), lit(stmt.Text("a"), 25, 28)},
		Conflict: doUpdate(30, 88, []stmt.Name{name("k", "k", 43)}, []stmt.Assignment{
			set(name("w", "w", 60), ex(eop(stmt.ExprConcat, 64, 88, ecall(stmt.FuncLower, 64, 81, exc(70, "w", 79)), ev(stmt.Text("a"), 85, 88)), 64, 88))})}},
	{name: "a negated column of excluded and a test for NULL of the row of the table", src: "insert into t values (1, 2) on conflict (k) do update set v = -excluded.v where v is not null",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 93}, Table: name("t", "t", 12),
			Values: []stmt.Term{lit(stmt.Integer(1), 22, 23), lit(stmt.Integer(2), 25, 26)},
			Conflict: doUpdate(28, 93, []stmt.Name{name("k", "k", 41)}, []stmt.Assignment{set(name("v", "v", 58), ex(eneg(62, 73, exc(63, "v", 72)), 62, 73))},
				cond(name("v", "v", 80), stmt.OpIsNotNull, stmt.Term{}))}},
	{name: "a target of two columns, which no table of s4ql has a key of", src: "insert into t values (1, 2) on conflict (k, v) do nothing", want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 57}, Table: name("t", "t", 12),
		Values: []stmt.Term{lit(stmt.Integer(1), 22, 23), lit(stmt.Integer(2), 25, 26)}, Conflict: nothing(28, 57, name("k", "k", 41), name("v", "v", 44))}},
	{name: "a target of two columns and fewer values than the list", src: "insert into t (k, j) values (1) on conflict (k, j) do nothing", want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 61}, Table: name("t", "t", 12),
		Columns: []stmt.Name{name("k", "k", 15), name("j", "j", 18)}, Values: []stmt.Term{lit(stmt.Integer(1), 29, 30)}, Conflict: nothing(32, 61, name("k", "k", 45), name("j", "j", 48))}},
	{name: "an upsert that does nothing, with returning", src: "insert into t values (1, 2) on conflict (k) do nothing returning k", want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 66}, Table: name("t", "t", 12),
		Values: []stmt.Term{lit(stmt.Integer(1), 22, 23), lit(stmt.Integer(2), 25, 26)}, Conflict: nothing(28, 54, name("k", "k", 41)), Returning: ret(55, 66, name("k", "k", 65))}},
	{name: "a column named excluded", src: "insert into t (k, excluded) values (1, 2) on conflict (k) do update set excluded = excluded.excluded + excluded",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 111}, Table: name("t", "t", 12),
			Columns: []stmt.Name{name("k", "k", 15), name("excluded", "excluded", 18)}, Values: []stmt.Term{lit(stmt.Integer(1), 36, 37), lit(stmt.Integer(2), 39, 40)},
			Conflict: doUpdate(42, 111, []stmt.Name{name("k", "k", 55)}, []stmt.Assignment{
				set(name("excluded", "excluded", 72), ex(eop(stmt.ExprAdd, 83, 111, exc(83, "excluded", 92), ec("excluded", 103)), 83, 111))})}},
	{name: "a parameter in an upsert", src: "insert into t (v) values (?) on conflict (v) do update set w = ?", want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 64}, Table: name("t", "t", 12),
		Columns: []stmt.Name{name("v", "v", 15)}, Values: []stmt.Term{param(1, 26)},
		Conflict: doUpdate(29, 64, []stmt.Name{name("v", "v", 42)}, []stmt.Assignment{set(name("w", "w", 59), param(2, 63))})}},
	{name: "an upsert in upper case, with a comment and a semicolon", src: "INSERT INTO t VALUES (1) ON /*c*/ CONFLICT ( k ) DO NOTHING;", want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 60}, Table: name("t", "t", 12),
		Values: []stmt.Term{lit(stmt.Integer(1), 22, 23)}, Conflict: nothing(25, 59, name("k", "k", 45))}},

	// Upserts that are not supported.
	{name: "an upsert that updates without a target", src: "insert into t values (1) on conflict do update set v = 1", err: "s4ql: not supported: DO UPDATE without a conflict target; name the columns of one key or constraint of uniqueness, as in ON CONFLICT (email) DO UPDATE (at offset 37)"},
	{name: "a target with a WHERE", src: "insert into t values (1) on conflict (k) where k > 0 do nothing", err: "s4ql: not supported: WHERE of a conflict target (at offset 41)"},
	{name: "a target with DESC", src: "insert into t values (1) on conflict (k desc) do nothing", err: "s4ql: not supported: ASC or DESC (at offset 40)"},
	{name: "a target with ASC", src: "insert into t values (1) on conflict (k asc) do nothing", err: "s4ql: not supported: ASC or DESC (at offset 40)"},
	{name: "a target with COLLATE", src: "insert into t values (1) on conflict (k collate nocase) do nothing", err: "s4ql: not supported: COLLATE (at offset 38)"},
	{name: "a target in parentheses", src: "insert into t values (1) on conflict ((k)) do nothing", err: "s4ql: not supported: parentheses; leave them out, which gives the same value (at offset 38)"},
	{name: "a target of an expression", src: "insert into t values (1) on conflict (k + 0) do nothing", err: "s4ql: not supported: conflict target other than a column (at offset 38)"},
	{name: "a target of a number", src: "insert into t values (1) on conflict (1) do nothing", err: "s4ql: not supported: conflict target other than a column (at offset 38)"},
	{name: "a target of a string", src: "insert into t values (1) on conflict ('k') do nothing", err: "s4ql: not supported: conflict target other than a column (at offset 38)"},
	{name: "a target of a parameter", src: "insert into t values (1) on conflict (?) do nothing", err: "s4ql: not supported: conflict target other than a column (at offset 38)"},
	{name: "a target with the name of its table", src: "insert into t values (1) on conflict (t.k) do nothing", err: "s4ql: not supported: column with the name of a table; write the name of the column alone (at offset 38)"},
	{name: "a target of a column of excluded", src: "insert into t values (1) on conflict (excluded.k) do nothing", err: "s4ql: not supported: column with the name of a table (at offset 38)"},
	{name: "a target that names a column twice", src: "insert into t values (1) on conflict (k, K) do nothing", err: "s4ql: not supported: column named twice (at offset 41)"},
	{name: "a target with NULLS FIRST", src: "insert into t values (1) on conflict (k nulls first) do nothing", err: "s4ql: not supported: NULLS FIRST or NULLS LAST (at offset 40)"},
	{name: "a target of TRUE", src: "insert into t values (1) on conflict (true) do nothing", err: "s4ql: not supported: TRUE or FALSE (at offset 38)"},
	{name: "a target in brackets", src: "insert into t values (1) on conflict ([k]) do nothing", err: "s4ql: not supported: name in brackets (at offset 38)"},
	{name: "a second ON CONFLICT clause", src: "insert into t values (1) on conflict (k) do nothing on conflict (k) do nothing", err: "s4ql: not supported: second ON CONFLICT clause; write one ON CONFLICT DO NOTHING if every clause does nothing and together they name the key and every other unique set of the table, and otherwise, for one row at a time and in one transaction, look for the row with the values of each clause, in their order, where one without a target stands for the key and every other unique set, the last declared first, but a key of one INTEGER column before the others of its table, and at the first that there is, run its change as an UPDATE, or nothing for DO NOTHING, and if there is none, the INSERT without a clause (at offset 52)"},
	{name: "a second ON CONFLICT clause without a target", src: "insert into t values (1) on conflict (k) do update set v = 1 on conflict do nothing", err: "s4ql: not supported: second ON CONFLICT clause; write one ON CONFLICT DO NOTHING if every clause does nothing and together they name the key and every other unique set of the table, and otherwise, for one row at a time and in one transaction, look for the row with the values of each clause, in their order, where one without a target stands for the key and every other unique set, the last declared first, but a key of one INTEGER column before the others of its table, and at the first that there is, run its change as an UPDATE, or nothing for DO NOTHING, and if there is none, the INSERT without a clause (at offset 61)"},
	{name: "an assignment to the target in another case", src: "insert into t values (1) on conflict (k) do update set K = 1", err: "s4ql: not supported: assignment to a column of the conflict target (at offset 55)"},
	{name: "an assignment to the target in double quotes", src: `insert into t values (1) on conflict (k) do update set "k" = 1`, err: "s4ql: not supported: assignment to a column of the conflict target (at offset 55)"},
	{name: "a subquery in DO UPDATE SET", src: "insert into t values (1) on conflict (k) do update set v = (select 1)", err: "s4ql: not supported: subquery in DO UPDATE; write one INSERT for each row, and before each, in the same transaction, run the subquery as a statement of its own, with the values of its row for the columns of excluded and those of the row that it meets, read by its key, for the columns of the table, as arguments, and write a ? for its value, NULL if it gives no row (at offset 59)"},
	{name: "a subquery in the where of DO UPDATE", src: "insert into t values (1) on conflict (k) do update set v = 1 where v = (select k from u)", err: "s4ql: not supported: subquery in DO UPDATE; write one INSERT for each row, and before each, in the same transaction, run the subquery as a statement of its own, with the values of its row for the columns of excluded and those of the row that it meets, read by its key, for the columns of the table, as arguments, and write a ? for its value, NULL if it gives no row (at offset 71)"},
	{name: "a subquery on the left in the where of DO UPDATE", src: "insert into t values (1) on conflict (k) do update set v = 1 where (select k from u) = v", err: "s4ql: not supported: subquery in DO UPDATE; write one INSERT for each row, and before each, in the same transaction, run the subquery as a statement of its own, with the values of its row for the columns of excluded and those of the row that it meets, read by its key, for the columns of the table, as arguments, and write a ? for its value, NULL if it gives no row (at offset 67)"},
	{name: "a column of the row of the table with its name", src: "insert into t values (1) on conflict (k) do update set v = t.v", err: "s4ql: not supported: column with the name of a table; write the name of the column alone (at offset 59)"},
	{name: "excluded in an upsert into a table named excluded", src: "insert into excluded values (1) on conflict (k) do update set v = excluded.v", err: "s4ql: not supported: column with the name of a table; write the name of the column alone (at offset 66)"},
	{name: "excluded tested for NULL in an upsert into a table named Excluded", src: `insert into "Excluded" values (1) on conflict (k) do update set v = 1 where excluded.v is null`, err: "s4ql: not supported: column with the name of a table; write the name of the column alone (at offset 76)"},
	{name: "excluded with a schema", src: "insert into t values (1) on conflict (k) do update set v = main.excluded.v", err: "s4ql: not supported: column with the name of a table (at offset 59)"},
	{name: "excluded in single quotes", src: "insert into t values (1) on conflict (k) do update set v = 'excluded'.v", err: "s4ql: not supported: single-quoted name (at offset 59)"},
	{name: "excluded in brackets", src: "insert into t values (1) on conflict (k) do update set v = [excluded].v", err: "s4ql: not supported: name in brackets (at offset 59)"},
	{name: "excluded in backticks", src: "insert into t values (1) on conflict (k) do update set v = `excluded`.v", err: "s4ql: not supported: name in backticks (at offset 59)"},
	{name: "an empty name of a column of excluded", src: `insert into t values (1) on conflict (k) do update set v = excluded.""`, err: "s4ql: not supported: empty name (at offset 68)"},
	{name: "excluded in the values of an upsert", src: "insert into t values (excluded.k) on conflict (k) do nothing",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 60}, Table: name("t", "t", 12), Values: []stmt.Term{ex(eq("excluded.k", "k", "excluded", 22, 32), 22, 32)},
			Conflict: stmt.Conflict{Span: stmt.Span{Start: 34, End: 60}, Target: []stmt.Name{name("k", "k", 47)}, Action: stmt.DoNothing}}},
	{name: "excluded in the returning of an upsert", src: "insert into t values (1) on conflict (k) do update set v = 1 returning excluded.v",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 81}, Table: name("t", "t", 12), Values: []stmt.Term{lit(stmt.Integer(1), 22, 23)},
			Conflict:  doUpdate(25, 60, []stmt.Name{name("k", "k", 38)}, []stmt.Assignment{set(name("v", "v", 55), lit(stmt.Integer(1), 59, 60))}),
			Returning: stmt.Returning{Span: stmt.Span{Start: 61, End: 81}, Columns: []stmt.Name{{Raw: "excluded.v", Value: "v", Offset: 71, Qualifier: "excluded"}}, Qualified: true}}},
	{name: "excluded in an update", src: "update t set v = excluded.v", err: "s4ql: not supported: column with the name of a table (at offset 17)"},
	{name: "excluded tested for NULL in an update", src: "update t set v = 1 where excluded.v is null", err: "s4ql: not supported: column with the name of a table (at offset 25)"},
	{name: "a column named twice in DO UPDATE SET", src: "insert into t values (1) on conflict (k) do update set v = 1, v = 2", err: "s4ql: not supported: column named twice (at offset 62)"},
	{name: "DO UPDATE SET of a list of columns", src: "insert into t values (1) on conflict (k) do update set (v, w) = (1, 2)", err: "s4ql: not supported: SET of a list of columns (at offset 55)"},
	{name: "OR in the where of DO UPDATE", src: "insert into t values (1) on conflict (k) do update set v = 1 where v = 1 or v = 2", err: "s4ql: not supported: OR in DO UPDATE; for each row, write an INSERT of its own with DO NOTHING and, if it inserts no row, an UPDATE of the row of that key with the condition and with the values for excluded, all in one transaction (at offset 73)"},
	{name: "INSERT OR with an upsert", src: "insert or replace into t values (1) on conflict (k) do nothing", err: "s4ql: not supported: INSERT OR REPLACE with ON CONFLICT; leave OR REPLACE out if no row has unique values that another row has in other columns than those of ON CONFLICT, nor NULL in a NOT NULL column, since OR REPLACE then deletes the other row, or gives the column its default (at offset 7)"},
	{name: "INSERT OR IGNORE with an upsert", src: "insert or ignore into t values (1) on conflict (k) do update set v = 1", err: "s4ql: not supported: INSERT OR IGNORE with ON CONFLICT; leave OR IGNORE out if no row has unique values that another row has in other columns than those of ON CONFLICT, nor NULL in a NOT NULL column, since OR IGNORE then skips the row (at offset 7)"},
	{name: "INSERT OR REPLACE with an upsert without a target", src: "insert or replace into t values (1) on conflict do nothing", err: "s4ql: not supported: INSERT OR REPLACE with ON CONFLICT; leave OR REPLACE out if no row has NULL in a NOT NULL column, since OR REPLACE then gives the column its default (at offset 7)"},
	{name: "INSERT OR IGNORE with an upsert that does nothing", src: "insert or ignore into t values (1) on conflict (k) do nothing", err: "s4ql: not supported: INSERT OR IGNORE with ON CONFLICT; write ON CONFLICT DO NOTHING without columns and without OR IGNORE, which skips a row for its key and its other unique values, while OR IGNORE also skips a row that has NULL in a NOT NULL column (at offset 7)"},
	{name: "INSERT OR FAIL with an upsert", src: "insert or fail into t values (1) on conflict (k) do update set v = 1", err: "s4ql: not supported: INSERT OR FAIL with ON CONFLICT DO UPDATE; leave OR FAIL out, which gives the same rows but where a row breaks a NOT NULL or a UNIQUE constraint that ON CONFLICT does not decide for, since OR FAIL then keeps the rows before it (at offset 7)"},
	{name: "INSERT OR FAIL with an upsert before one that does nothing", src: "insert or fail into t values (1) on conflict (k) do update set v = 1 on conflict (v) do nothing", err: "s4ql: not supported: INSERT OR FAIL with ON CONFLICT DO UPDATE; leave OR FAIL out, which gives the same rows but where a row breaks a NOT NULL or a UNIQUE constraint that ON CONFLICT does not decide for, since OR FAIL then keeps the rows before it (at offset 7)"},
	{name: "INSERT OR FAIL with an upsert that does nothing", src: "insert or fail into t values (1) on conflict (k) do nothing", err: "s4ql: not supported: INSERT OR FAIL; if no row references a later one of the INSERT, insert each row in a statement of its own, in one transaction, with each value that a row or a default computes from the current time given as an argument, all from one reading of the clock, and stop at the first error, and then commit for a NOT NULL or a UNIQUE constraint, which keeps the rows before it, and roll back for any other error, such as that of a FOREIGN KEY, for which INSERT OR FAIL keeps no row either (at offset 7)"},
	{name: "REPLACE with an upsert without a target", src: "replace into t values (1) on conflict do nothing", err: "s4ql: not supported: REPLACE with ON CONFLICT; write INSERT if no row has NULL in a NOT NULL column, since REPLACE then gives the column its default (at offset 0)"},
	{name: "REPLACE with an upsert", src: "replace into t values (1) on conflict (k) do nothing", err: "s4ql: not supported: REPLACE with ON CONFLICT; write INSERT if no row has unique values that another row has in other columns than those of ON CONFLICT, nor NULL in a NOT NULL column, since REPLACE then deletes the other row, or gives the column its default (at offset 0)"},
	{name: "a second row of an upsert", src: "insert into t values (1), (2) on conflict (k) do nothing",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 56}, Table: name("t", "t", 12), Values: []stmt.Term{{Value: stmt.Integer(1), Span: stmt.Span{Start: 22, End: 23}}}, More: [][]stmt.Term{{{Value: stmt.Integer(2), Span: stmt.Span{Start: 27, End: 28}}}}, Conflict: stmt.Conflict{Span: stmt.Span{Start: 30, End: 56}, Target: []stmt.Name{name("k", "k", 43)}, Action: stmt.DoNothing}}},
	{name: "an upsert with an alias", src: "insert into t as x values (1) on conflict (k) do update set v = x.v", err: "s4ql: not supported: alias (at offset 14)"},
	{name: "an upsert after WITH", src: "with c as (select 1) insert into t values (1) on conflict (k) do nothing", err: "s4ql: not supported: WITH clause; run its SELECT as a statement of its own and give what it reads as arguments (at offset 0)"},
	{name: "a string in arithmetic with excluded", src: "insert into t values (1) on conflict (k) do update set v = excluded.v + 'a'", err: "s4ql: not supported: string in arithmetic (at offset 72)"},
	{name: "a number in a concatenation with excluded", src: "insert into t values (1) on conflict (k) do update set v = excluded.v || 1", err: "s4ql: not supported: number in a concatenation (at offset 73)"},
	{name: "a function that s4ql does not have of excluded", src: "insert into t values (1) on conflict (k) do update set v = sign(excluded.v)", err: "s4ql: not supported: function that s4ql does not have; select the column and compute the value in the application (at offset 59)"},
	{name: "excluded with COLLATE", src: "insert into t values (1) on conflict (k) do update set v = excluded.v collate nocase", err: "s4ql: not supported: COLLATE (at offset 59)"},
	{name: "a division of excluded by zero", src: "insert into t values (1) on conflict (k) do update set v = excluded . v / 0", err: "s4ql: not supported: division by zero (at offset 74)"},
	{name: "a value compared with a value in the where of DO UPDATE", src: "insert into t values (1) on conflict (k) do update set v = 1 where 1 = 1",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 72}, Table: name("t", "t", 12), Values: []stmt.Term{lit(stmt.Integer(1), 22, 23)},
			Conflict: doUpdate(25, 72, []stmt.Name{name("k", "k", 38)}, []stmt.Assignment{set(name("v", "v", 55), lit(stmt.Integer(1), 59, 60))},
				stmt.Condition{Tested: lit(stmt.Integer(1), 67, 68), Operator: stmt.OpEqual, Value: lit(stmt.Integer(1), 71, 72)})}},
	{name: "a parameter compared with a value in the where of DO UPDATE", src: "insert into t values (1) on conflict (k) do update set v = 1 where ? = 1",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 72}, Table: name("t", "t", 12), Values: []stmt.Term{lit(stmt.Integer(1), 22, 23)},
			Conflict: doUpdate(25, 72, []stmt.Name{name("k", "k", 38)}, []stmt.Assignment{set(name("v", "v", 55), lit(stmt.Integer(1), 59, 60))},
				stmt.Condition{Tested: param(1, 67), Operator: stmt.OpEqual, Value: lit(stmt.Integer(1), 71, 72)})}},
	{name: "an expression without a column compared with a value in the where of DO UPDATE", src: "insert into t values (1) on conflict (k) do update set v = 1 where 1 + 0 = 1",
		want: &stmt.Insert{Span: stmt.Span{Start: 0, End: 76}, Table: name("t", "t", 12), Values: []stmt.Term{lit(stmt.Integer(1), 22, 23)},
			Conflict: doUpdate(25, 76, []stmt.Name{name("k", "k", 38)}, []stmt.Assignment{set(name("v", "v", 55), lit(stmt.Integer(1), 59, 60))},
				stmt.Condition{Tested: ex(eop(stmt.ExprAdd, 67, 72, ev(stmt.Integer(1), 67, 68), ev(stmt.Integer(0), 71, 72)), 67, 72), Operator: stmt.OpEqual, Value: lit(stmt.Integer(1), 75, 76)})}},
	{name: "excluded IS a value other than NULL", src: "insert into t values (1) on conflict (k) do update set v = 1 where excluded.v is 1", err: "s4ql: not supported: IS with a value other than NULL (at offset 81)"},
	{name: "excluded IS DISTINCT FROM", src: "insert into t values (1) on conflict (k) do update set v = 1 where excluded.v is distinct from 1", err: "s4ql: not supported: IS DISTINCT FROM (at offset 81)"},
	{name: "excluded ISNULL", src: "insert into t values (1) on conflict (k) do update set v = 1 where excluded.v isnull", err: "s4ql: not supported: NULL test (at offset 67)"},
	{name: "NOT in the where of DO UPDATE", src: "insert into t values (1) on conflict (k) do update set v = 1 where not excluded.v = 1", err: "s4ql: not supported: NOT operator; write the opposite operator: = and <>, < and >=, > and <=, IS NULL and IS NOT NULL, IN and NOT IN are opposites (at offset 67)"},
	{name: "a column of excluded alone as a condition", src: "insert into t values (1) on conflict (k) do update set v = excluded.v where excluded.v", err: "s4ql: not supported: column reference (at offset 76)"},
	{name: "all columns of excluded", src: "insert into t values (1) on conflict (k) do update set v = excluded.*", err: `near "*": syntax error`},
	{name: "an assignment to a column of excluded", src: "insert into t values (1) on conflict (k) do update set excluded.v = 1", err: `near ".": syntax error`},
	{name: "ON CONFLICT on an update", src: "update t set v = 1 on conflict do nothing", err: `near "on": syntax error`},
	{name: "a clause without a target before another", src: "insert into t values (1) on conflict do update set v = 5 on conflict (k) do nothing", err: `near "on": syntax error`},
	{name: "ON CONFLICT after DEFAULT VALUES", src: "insert into t default values on conflict (k) do nothing", err: `near "on": syntax error`},
	{name: "DO UPDATE without SET", src: "insert into t values (1) on conflict (k) do update", err: "incomplete input"},
}

// nothing is an ON CONFLICT clause at [start, end) of the target and DO NOTHING.
func nothing(start, end int, target ...stmt.Name) stmt.Conflict {
	return stmt.Conflict{Span: stmt.Span{Start: start, End: end}, Target: target, Action: stmt.DoNothing}
}

// doUpdate is an ON CONFLICT clause at [start, end) of the target and DO UPDATE with set and where.
func doUpdate(start, end int, target []stmt.Name, set []stmt.Assignment, where ...stmt.Condition) stmt.Conflict {
	return stmt.Conflict{Span: stmt.Span{Start: start, End: end}, Target: target, Action: stmt.DoUpdate, Set: set, Where: where}
}

// exc is excluded.c, of the bare name excluded at at and the bare name column at columnAt.
func exc(at int, column string, columnAt int) stmt.Expression {
	return stmt.Expression{Kind: stmt.ExprExcluded, Table: name("excluded", "excluded", at), Column: name(column, column, columnAt),
		Span: stmt.Span{Start: at, End: columnAt + len(column)}}
}

// sub is the value of a condition that is the subquery k of its statement, in parentheses at
// [start, end).
func sub(k, start, end int) stmt.Term {
	return stmt.Term{Subquery: k, Span: stmt.Span{Start: start, End: end}}
}

// ret is the RETURNING clause at [start, end) of the columns, or of * without columns.
func ret(start, end int, columns ...stmt.Name) stmt.Returning {
	return stmt.Returning{Span: stmt.Span{Start: start, End: end}, Columns: columns}
}

// retOf is a RETURNING clause of the bytes start to end with the result columns results.
func retOf(start, end int, results []stmt.ResultColumn) stmt.Returning {
	return stmt.Returning{Span: stmt.Span{Start: start, End: end}, Results: results}
}

// oc is a column of an ORDER BY.
func oc(n stmt.Name, descending bool) stmt.OrderColumn {
	return stmt.OrderColumn{Name: n, Descending: descending}
}

// ixc is a column of a CREATE INDEX.
func ixc(n stmt.Name, descending bool) stmt.IndexColumn {
	return stmt.IndexColumn{Name: n, Descending: descending}
}

// cond is a condition of a WHERE on the column, with the operator op and the value v.
func cond(column stmt.Name, op stmt.Operator, v stmt.Term) stmt.Condition {
	return stmt.Condition{Column: column, Operator: op, Value: v}
}

// condFirst is a condition of a WHERE on the column, with the operator op and the value v, whose text
// writes the value on the left, with the operator swapped.
func condFirst(column stmt.Name, op stmt.Operator, v stmt.Term) stmt.Condition {
	return stmt.Condition{Column: column, Operator: op, Value: v, ValueFirst: true}
}

// set is an assignment of an UPDATE of the value v to the column.
func set(column stmt.Name, v stmt.Term) stmt.Assignment {
	return stmt.Assignment{Column: column, Value: v}
}

// keyed is the CREATE TABLE of a text of the length end, with a table constraint PRIMARY KEY of the names key.
func keyed(table string, offset, end int, key []stmt.Name, columns ...stmt.Column) *stmt.CreateTable {
	return &stmt.CreateTable{Span: stmt.Span{Start: 0, End: end}, Table: name(table, table, offset), Columns: columns, PrimaryKey: key}
}

// ifNotExists is s with IF NOT EXISTS.
func ifNotExists(s *stmt.CreateTable) *stmt.CreateTable {
	s.IfNotExists = true
	return s
}

// column of a CREATE TABLE.
func column(raw, value string, offset int, typ stmt.Type, primaryKey, notNull bool) stmt.Column {
	return stmt.Column{Name: name(raw, value, offset), Type: typ, PrimaryKey: primaryKey, NotNull: notNull}
}

// withDefault is the column c with a DEFAULT of the value v, whose literal is at [start, end).
func withDefault(c stmt.Column, v stmt.Value, start, end int) stmt.Column {
	c.Default = stmt.Default{Value: v, Span: stmt.Span{Start: start, End: end}}
	return c
}

// defaulted is the CREATE TABLE of a text of the length end that starts `create table t (k int
// primary key, v`: the table t with the primary key k and the column v of the type typ, which has
// the default d.
func defaulted(end int, typ stmt.Type, d stmt.Default) *stmt.CreateTable {
	return &stmt.CreateTable{Span: stmt.Span{Start: 0, End: end}, Table: name("t", "t", 13), Columns: []stmt.Column{
		column("k", "k", 16, stmt.TypeInt, true, false), {Name: name("v", "v", 35), Type: typ, Default: d}}}
}

// dvalue is the DEFAULT of the literal of the value v, at [start, end).
func dvalue(v stmt.Value, start, end int) stmt.Default {
	return stmt.Default{Value: v, Span: stmt.Span{Start: start, End: end}}
}

// dexpr is the DEFAULT of the expression e, whose parentheses hold [start, end) between the spaces
// at its ends.
func dexpr(e stmt.Expression, start, end int) stmt.Default {
	return stmt.Default{Expression: e, Span: stmt.Span{Start: start, End: end}}
}

// dnot is a DEFAULT that is not constant, with as many parameters, whose parentheses hold [start,
// end) between the spaces at its ends.
func dnot(parameters, start, end int) stmt.Default {
	return stmt.Default{NotConstant: true, Parameters: parameters, Span: stmt.Span{Start: start, End: end}}
}

// lit is a value of an INSERT that is a literal of the value v, at [start, end).
func lit(v stmt.Value, start, end int) stmt.Term {
	return stmt.Term{Value: v, Span: stmt.Span{Start: start, End: end}}
}

// param is a value of an INSERT that is the parameter of the number n, at the offset at.
func param(n, at int) stmt.Term {
	return stmt.Term{Parameter: n, Span: stmt.Span{Start: at, End: at + 1}}
}

// ev is a literal of an expression, of the value v, at [start, end).
func ev(v stmt.Value, start, end int) stmt.Expression {
	return stmt.Expression{Kind: stmt.ExprValue, Value: v, Span: stmt.Span{Start: start, End: end}}
}

// ep is a parameter of an expression, of the number n, at the offset at.
func ep(n, at int) stmt.Expression {
	return stmt.Expression{Kind: stmt.ExprParameter, Parameter: n, Span: stmt.Span{Start: at, End: at + 1}}
}

// ec is a column of an expression, of the bare name raw at the offset at.
func ec(raw string, at int) stmt.Expression {
	return stmt.Expression{Kind: stmt.ExprColumn, Column: name(raw, raw, at), Span: stmt.Span{Start: at, End: at + len(raw)}}
}

// eq is a column of an expression with the text raw, which may have the table qualifier before it, at
// [start, end).
func eq(raw, value, qualifier string, start, end int) stmt.Expression {
	n := name(raw, value, start)
	n.Qualifier = qualifier
	return stmt.Expression{Kind: stmt.ExprColumn, Column: n, Span: stmt.Span{Start: start, End: end}}
}

// insertOf the values into the columns of the table t, which is named at 12, as a text of end bytes.
func insertOf(end int, columns []stmt.Name, values ...stmt.Term) *stmt.Insert {
	return &stmt.Insert{Span: stmt.Span{Start: 0, End: end}, Table: name("t", "t", 12), Columns: columns, Values: values}
}

// ecall is the call of the function f with the argument x, at [start, end).
func ecall(f stmt.Function, start, end int, x stmt.Expression) stmt.Expression {
	return stmt.Expression{Kind: stmt.ExprCall, Function: f, Operands: []stmt.Expression{x}, Span: stmt.Span{Start: start, End: end}}
}

// ecurrent is the call of the function f of the current time, which has no argument, at [start, end).
func ecurrent(f stmt.Function, start, end int) stmt.Expression {
	return stmt.Expression{Kind: stmt.ExprCall, Function: f, Span: stmt.Span{Start: start, End: end}}
}

// echoose is the call of the function f with the arguments x, at [start, end).
func echoose(f stmt.Function, start, end int, x ...stmt.Expression) stmt.Expression {
	return stmt.Expression{Kind: stmt.ExprCall, Function: f, Operands: x, Span: stmt.Span{Start: start, End: end}}
}

// ecase is a CASE of the kind and the operands x, at [start, end).
func ecase(kind stmt.ExpressionKind, start, end int, x ...stmt.Expression) stmt.Expression {
	return stmt.Expression{Kind: kind, Operands: x, Span: stmt.Span{Start: start, End: end}}
}

// eand is AND of the conditions x, at [start, end).
func eand(start, end int, x ...stmt.Expression) stmt.Expression {
	return ecase(stmt.ExprAnd, start, end, x...)
}

// resultsOf is the select src of one result column of the value v from the table t, its last byte.
func resultsOf(src string, v stmt.Term) *stmt.Select {
	return &stmt.Select{Span: stmt.Span{Start: 0, End: len(src)}, Table: name("t", "t", len(src)-1),
		Results: []stmt.ResultColumn{{Value: v, Text: src[v.Span.Start:v.Span.End]}}}
}

// eneg is the negation of x, at [start, end).
func eneg(start, end int, x stmt.Expression) stmt.Expression {
	return stmt.Expression{Kind: stmt.ExprNegate, Operands: []stmt.Expression{x}, Span: stmt.Span{Start: start, End: end}}
}

// eop is the operator of the kind of x and y, at [start, end).
func eop(kind stmt.ExpressionKind, start, end int, x, y stmt.Expression) stmt.Expression {
	return stmt.Expression{Kind: kind, Operands: []stmt.Expression{x, y}, Span: stmt.Span{Start: start, End: end}}
}

// ecmp is the comparison of x and y by the operator op, at [start, end).
func ecmp(op stmt.Operator, start, end int, x, y stmt.Expression) stmt.Expression {
	return stmt.Expression{Kind: stmt.ExprCompare, Operator: op, Operands: []stmt.Expression{x, y}, Span: stmt.Span{Start: start, End: end}}
}

// eisnull is the test for NULL of x by the operator op, at [start, end).
func eisnull(op stmt.Operator, start, end int, x stmt.Expression) stmt.Expression {
	return stmt.Expression{Kind: stmt.ExprIsNull, Operator: op, Operands: []stmt.Expression{x}, Span: stmt.Span{Start: start, End: end}}
}

// eexists is EXISTS of the subquery k, at [start, end).
func eexists(k, start, end int) stmt.Expression {
	return stmt.Expression{Kind: stmt.ExprExists, Subquery: k, Span: stmt.Span{Start: start, End: end}}
}

// condExists is a condition of a WHERE that is EXISTS of the subquery k, at [start, end).
func condExists(k, start, end int) stmt.Condition {
	return stmt.Condition{Operator: stmt.OpExists, Value: stmt.Term{Subquery: k, Span: stmt.Span{Start: start, End: end}}}
}

// ex is the value of the expression e, at [start, end) with the parentheses around it.
func ex(e stmt.Expression, start, end int) stmt.Term {
	return stmt.Term{Expression: e, Span: stmt.Span{Start: start, End: end}}
}

// condExpr is a condition of a WHERE on the expression e, with the operator op and the value v, whose
// text writes the value on the left if valueFirst, with the operator swapped.
func condExpr(e stmt.Expression, op stmt.Operator, v stmt.Term, valueFirst bool) stmt.Condition {
	return stmt.Condition{Expression: e, Operator: op, Value: v, ValueFirst: valueFirst}
}

// conditionTree of the statement s: the conditions of its WHERE, or of its DO UPDATE, joined by " & ",
// each OR as its sides in brackets, joined by " | ", and then "; " and those of its HAVING.
func conditionTree(s stmt.Statement) string {
	var subqueries []stmt.Select
	var tree func(where []stmt.Condition) string
	tree = func(where []stmt.Condition) string {
		var texts []string
		for _, c := range where {
			if c.Operator != stmt.OpOr {
				texts = append(texts, conditionsText([]stmt.Condition{c}, subqueries, parenthesized))
				continue
			}
			var sides []string
			for _, side := range c.Sides {
				sides = append(sides, tree(side))
			}
			texts = append(texts, "["+strings.Join(sides, " | ")+"]")
		}
		return strings.Join(texts, " & ")
	}
	_, where, subs := statementParts(s)
	subqueries = subs
	var having []string
	switch s := s.(type) {
	case *stmt.Insert:
		where = s.Conflict.Where
	case *stmt.Select:
		for _, e := range s.Having {
			having = append(having, parenthesized(e))
		}
	}
	if having == nil {
		return tree(where)
	}
	return tree(where) + "; " + strings.Join(having, " & ")
}

// condIn is a condition of a WHERE that tests the column with IN or NOT IN, op, of the elements of list.
func condIn(column stmt.Name, op stmt.Operator, list ...stmt.Term) stmt.Condition {
	return stmt.Condition{Column: column, Operator: op, List: list}
}

// condSet is a condition of a WHERE that tests the column with IN or NOT IN, op, of the subquery k in
// parentheses at [start, end).
func condSet(column stmt.Name, op stmt.Operator, k, start, end int) stmt.Condition {
	return stmt.Condition{Column: column, Operator: op, Value: sub(k, start, end)}
}

// condExprIn is a condition of a WHERE that tests the expression e with IN or NOT IN, op, of the
// elements of list.
func condExprIn(e stmt.Expression, op stmt.Operator, list ...stmt.Term) stmt.Condition {
	return stmt.Condition{Expression: e, Operator: op, List: list}
}

// ein is IN or NOT IN, op, of x and the elements of list, at [start, end).
func ein(op stmt.Operator, start, end int, x stmt.Expression, list ...stmt.Expression) stmt.Expression {
	return stmt.Expression{Kind: stmt.ExprIn, Operator: op, Operands: append([]stmt.Expression{x}, list...), Span: stmt.Span{Start: start, End: end}}
}

// ecount is count(*), with the function name n, at [start, end).
func ecount(n stmt.Name, start, end int) stmt.Expression {
	return stmt.Expression{Kind: stmt.ExprAggregate, Aggregate: stmt.AggCountStar, Name: n, Span: stmt.Span{Start: start, End: end}}
}

// eagg is a 1-argument aggregate a, with the function name n and argument arg, at [start, end).
func eagg(a stmt.Aggregate, n stmt.Name, start, end int, arg stmt.Expression) stmt.Expression {
	return stmt.Expression{Kind: stmt.ExprAggregate, Aggregate: a, Name: n, Operands: []stmt.Expression{arg}, Span: stmt.Span{Start: start, End: end}}
}

// keyOf is the case of a CREATE TABLE of n columns whose primary key holds all of them, from the last to
// the first, which the pass refuses at the last one with the error err, or takes if err is "".
func keyOf(what string, n int, err string) checkCase {
	var b strings.Builder
	b.WriteString("create table t (")
	var columns []stmt.Column
	for i := range n {
		cn := fmt.Sprint("c", i)
		columns = append(columns, column(cn, cn, b.Len(), stmt.TypeInt, true, false))
		b.WriteString(cn + " int, ")
	}
	b.WriteString("primary key (")
	var key []stmt.Name
	for i := range n {
		if i > 0 {
			b.WriteString(", ")
		}
		cn := fmt.Sprint("c", n-1-i)
		key = append(key, name(cn, cn, b.Len()))
		b.WriteString(cn)
	}
	last := key[n-1].Offset
	b.WriteString(")) strict, without rowid")
	if err != "" {
		return checkCase{name: what, src: b.String(), err: fmt.Sprintf("%v (at offset %v)", err, last)}
	}
	return checkCase{name: what, src: b.String(), want: keyed("t", 13, b.Len(), key, columns...)}
}

// manyColumns is the case of a CREATE TABLE of n columns, c0 to c{n-1}, of which c0 is the primary
// key, and the last is named last if it is not "". SQLite allows 2000 columns.
func manyColumns(what string, n int, last string) checkCase {
	var b strings.Builder
	b.WriteString("create table t (")
	var columns []stmt.Column
	for i := range n {
		if i > 0 {
			b.WriteString(", ")
		}
		cn := fmt.Sprint("c", i)
		if i == n-1 && last != "" {
			cn = last
		}
		c := column(cn, cn, b.Len(), stmt.TypeInt, i == 0, i > 0)
		b.WriteString(cn + " int ")
		if i == 0 {
			b.WriteString("primary key")
		} else {
			b.WriteString("not null")
		}
		columns = append(columns, c)
	}
	b.WriteString(") strict, without rowid")
	return checkCase{name: what, src: b.String(), want: &stmt.CreateTable{Span: stmt.Span{Start: 0, End: b.Len()}, Table: name("t", "t", 13), Columns: columns}}
}

// keywordNames checks every SQLite keyword formatted into form against SQLite on shared (or a
// fresh database with table t when shared is nil) and [verify], returning the sorted keywords for
// which SQLite gives message. When pool is non-nil, each match is also checked against pool.
func keywordNames(t testing.TB, shared *db, form string, message func(string) string, pool []string) []string {
	t.Helper()
	var names []string
	for _, kw := range keywords(t) {
		src := fmt.Sprintf(form, kw)
		if oracle.Judge(src).Kind != oracle.Parses {
			continue
		}
		d := shared
		if d == nil {
			d = open(t)
			d.must("create table t (x int primary key) strict, without rowid")
		}
		match := false
		var e *sqlite.Error
		if err := d.exec(src); errors.As(err, &e) && e.Message == message(kw) {
			match = true
			names = append(names, kw)
		}
		o, _ := verify(t, src)
		// NULL is no name, but a value that a condition compares with a value, and so are the keywords
		// of the current time, which a condition compares with every value. A RETURNING gives either.
		_, condition, _ := strings.Cut(form, " where ")
		null := strings.EqualFold(kw, "null") && (condition == "%v = 1" || strings.HasPrefix(condition, "1 ") || strings.HasPrefix(condition, "? "))
		current := currentKeyword(kw) && condition != "" && !strings.Contains(condition, " is ") && !strings.Contains(condition, "order by") && !strings.Contains(condition, "returning")
		returned := strings.Contains(form, "returning") && (strings.EqualFold(kw, "null") || currentKeyword(kw))
		is.Equal(t, match || null || current || returned, o == supported, src)
		if pool != nil {
			is.Equal(t, match, slices.Contains(pool, kw), src)
		}
	}
	slices.Sort(names)
	return names
}

// currentKeyword reports whether kw is CURRENT_DATE, CURRENT_TIME, or CURRENT_TIMESTAMP, in any case.
func currentKeyword(kw string) bool {
	return slices.Contains([]string{"current_date", "current_time", "current_timestamp"}, strings.ToLower(kw))
}

// TestCheck pins what [stmt.Check] gives on texts that define slice 1, and checks each against SQLite.
func TestCheck(t *testing.T) {
	for _, c := range checkCases {
		t.Run("should give the right answer for "+c.name, func(t *testing.T) {
			s, err := stmt.Check(c.src)
			if c.err != "" {
				is.True(t, err != nil, "want an error")
				is.Equal(t, c.err, err.Error())
			} else {
				is.NotError(t, err)
			}
			if c.conditions != "" {
				is.Equal(t, c.conditions, conditionTree(s))
				verify(t, c.src)
				return
			}
			want := c.want
			if ct, ok := want.(*stmt.CreateTable); ok && ct.SQL == "" {
				// verify checks the text that SQLite keeps against SQLite.
				copied := *ct
				copied.SQL = s.(*stmt.CreateTable).SQL
				want = &copied
			}
			if ci, ok := want.(*stmt.CreateIndex); ok && ci.SQL == "" {
				// verify checks the text that SQLite keeps against SQLite.
				copied := *ci
				copied.SQL = s.(*stmt.CreateIndex).SQL
				want = &copied
			}
			is.True(t, reflect.DeepEqual(want, s), fmt.Sprintf("want %#v, got %#v", want, s))
			verify(t, c.src)
		})
	}

	t.Run("should take a count with DISTINCT and two arguments in every place, and name it as the text does", func(t *testing.T) {
		for _, src := range []string{
			"select COUNT(distinct a, b) from t", "select 1 from t having Count(distinct a, b) > 0", "select a from t group by a having count(distinct a, b) > 0",
			"select a from t group by a order by count(distinct a, b)", "select a from t where a = (select count(distinct a, b, a) from u)",
			"select count(distinct a" + strings.Repeat(",1", 999) + ") from t", "select a from t where count(distinct a, b) = 1", "update t set a = count(distinct a, b)", "insert into t (a, b) values (1, 2) on conflict (a) do update set b = count(distinct a, b)",
		} {
			o, _ := verify(t, src)
			is.Equal(t, supported, o, src)
		}
	})

	t.Run("should take a table with IF NOT EXISTS and two integer columns with DEFAULT 0, as goqite's queue has", func(t *testing.T) {
		src := "create table if not exists goqite (\n  id text primary key,\n  queue text not null,\n  body blob not null,\n" +
			"  timeout text not null,\n  received integer not null default 0,\n  priority integer not null default 0\n) strict, without rowid"
		s, err := stmt.Check(src)
		is.NotError(t, err)
		c := s.(*stmt.CreateTable)
		is.True(t, c.IfNotExists)
		var defaults []string
		for _, column := range c.Columns {
			if column.Default.Value != nil {
				defaults = append(defaults, column.Name.Value+" "+show(column.Default.Value)+" "+src[column.Default.Span.Start:column.Default.Span.End])
			}
		}
		is.EqualSlice(t, []string{"received integer 0 0", "priority integer 0 0"}, defaults)
		o, _ := verify(t, src)
		is.Equal(t, supported, o)
	})

	t.Run("should give no result code for not supported, and SQLite's codes for a syntax error", func(t *testing.T) {
		_, err := stmt.Check("drop view v")
		var ne *stmt.NotSupportedError
		is.True(t, errors.As(err, &ne))
		is.True(t, errors.Is(err, stmt.ErrNotSupported))
		_, err = stmt.Check("drop")
		var se *sqlerr.Error
		is.True(t, errors.As(err, &se))
		is.Equal(t, sqlerr.Error{Code: 1, ExtendedCode: 1, Message: "incomplete input", Offset: -1}, *se)
		is.True(t, !errors.Is(err, stmt.ErrNotSupported))
	})

	t.Run("should list every name of the cases in the vocabulary", func(t *testing.T) {
		for _, c := range checkCases {
			if m := messageForm.FindStringSubmatch(c.err); m != nil {
				is.True(t, inVocabulary(t, m[1]), m[1])
			}
		}
	})

	t.Run("should have unique texts in checkCases", func(t *testing.T) {
		seen := map[string]bool{}
		for _, c := range checkCases {
			is.True(t, !seen[c.src], c.src)
			seen[c.src] = true
		}
	})

	t.Run("should take every keyword of SQLite that the grammar reads as a name", func(t *testing.T) {
		var names []string
		for _, kw := range keywords(t) {
			src := "select * from " + kw
			if oracle.Judge(src).Kind != oracle.Parses {
				continue
			}
			names = append(names, kw)
			o, _ := verify(t, src)
			is.Equal(t, supported, o, src)
		}
		slices.Sort(names)
		is.True(t, len(names) > 80, "too few keywords are names")
		t.Logf("%v keywords are names after FROM: %v", len(names), names)
	})

	t.Run("should take as many parameters as SQLite allows, and not one more", func(t *testing.T) {
		values := func(n int) string {
			return "insert into t values (" + strings.TrimSuffix(strings.Repeat("?, ", n), ", ") + ")"
		}
		// The meaning of so many values is not checked in SQLite, since no table has that many
		// columns: the text parses, and SQLite counts its parameters.
		src := values(32766)
		s, err := stmt.Check(src)
		is.NotError(t, err)
		is.Equal(t, 32766, s.Parameters())
		is.Equal(t, 32766, s.(*stmt.Insert).Values[32765].Parameter)
		is.Equal(t, oracle.Parses, oracle.Judge(src).Kind)

		src = values(32767)
		_, err = stmt.Check(src)
		is.Equal(t, fmt.Sprintf("s4ql: not supported: parameter beyond SQLite's limit; insert the rows in several statements, in one transaction (at offset %v)", len(src)-2), err.Error())
		v := oracle.Judge(src)
		is.Equal(t, "too many SQL variables", v.Message)
		o, _ := verify(t, src)
		is.Equal(t, notSupportedNotSaid, o)

		// The list of IN has no limit of its own: the longest is that of the parameters.
		in := func(n int) string {
			return "select * from t where k in (" + strings.TrimSuffix(strings.Repeat("?, ", n), ", ") + ")"
		}
		src = in(32766)
		s, err = stmt.Check(src)
		is.NotError(t, err)
		is.Equal(t, 32766, s.Parameters())
		is.Equal(t, 32766, len(s.(*stmt.Select).Where[0].List))
		is.Equal(t, oracle.Parses, oracle.Judge(src).Kind)

		src = in(32767)
		_, err = stmt.Check(src)
		is.Equal(t, fmt.Sprintf("s4ql: not supported: parameter beyond SQLite's limit (at offset %v)", len(src)-2), err.Error())
		is.Equal(t, "too many SQL variables", oracle.Judge(src).Message)
	})

	t.Run("should take as many rows of an insert as SQLite, which counts their parameters together and has no limit on the rows", func(t *testing.T) {
		rows := func(row string, n int) string {
			return "insert into t values " + strings.TrimSuffix(strings.Repeat(row+", ", n), ", ")
		}
		src := rows("(?, ?, 1)", 32766/2)
		s, err := stmt.Check(src)
		is.NotError(t, err)
		is.Equal(t, 32766, s.Parameters())
		insert := s.(*stmt.Insert)
		is.Equal(t, 32766/2, len(insert.Rows()))
		is.Equal(t, 32766, insert.More[32766/2-2][1].Parameter)
		is.Equal(t, oracle.Parses, oracle.Judge(src).Kind)

		src += ", (1, 2, ?)"
		_, err = stmt.Check(src)
		is.Equal(t, fmt.Sprintf("s4ql: not supported: parameter beyond SQLite's limit; insert the rows in several statements, in one transaction (at offset %v)", len(src)-2), err.Error())
		is.Equal(t, "too many SQL variables", oracle.Judge(src).Message)

		// SQLITE_MAX_COMPOUND_SELECT is 500.
		for _, row := range []string{"(1, 2)", "(1, ?)"} {
			src = rows(row, 5000)
			_, err = stmt.Check(src)
			is.NotError(t, err)
			is.Equal(t, oracle.Parses, oracle.Judge(src).Kind)
		}
	})

	t.Run("should give SQLite's error for rows of more than 2,000 values before that for rows of different numbers of values", func(t *testing.T) {
		row := func(v string, n int) string {
			return "(" + strings.TrimSuffix(strings.Repeat(v+", ", n), ", ") + ")"
		}
		const many, differ = "too many columns in result set", "all VALUES must have the same number of terms"
		for _, c := range []struct{ rows, want string }{
			{row("1", 2000) + ", " + row("1", 2000), ""},
			{row("1", 2001) + ", " + row("1", 2001), many},
			{row("?", 2001) + ", " + row("1", 2001), many},
			{row("1", 2001) + ", (1)", many},
			{"(1), " + row("?", 2001), differ},
			{"(1, 2), (?, 3), (4)", differ},
			{row("1", 2001), ""},
		} {
			src := "insert into t values " + c.rows
			s, err := stmt.Check(src)
			is.NotError(t, err)
			got := ""
			if err := s.(*stmt.Insert).RowsError(); err != nil {
				got = err.Message
			}
			is.Equal(t, c.want, got)
			if s.(*stmt.Insert).More != nil {
				verify(t, src)
			}
		}
	})

	t.Run("should take expressions, literals, parameters, aliases, and * with other result columns in the select list, as SQLite reads them", func(t *testing.T) {
		var before [3]int64
		for i := range resultsReads {
			before[i] = resultsReads[i].Load()
		}
		for _, src := range []string{
			"select v1 + 1 as n, lower(v2), v1, * from t1 where v1 > ? order by n limit 3",
			"select v + 1, v - 1, v * 2, v / 2, -v, v || 'x', lower(v), hex(v) from t",
			"select ?, ?, v from t where v = ? limit ?",
			"select null, 1, 1.5, 'x', x'ff', -1, -1.5 from t",
			"select v as w, w as v from t order by w desc limit 2",
			"select v + 1 as n from t order by n",
			"select v + 1 as n from t order by n desc limit 3",
			"select v + 1 as N, w from t order by n, w desc",
			"select v * -1 as v from t order by v",
			"select v as a, v as b from t order by b",
			"select v + 1 as n, w + 1 as n from t order by n desc",
			"select *, v from t order by v desc",
			"select v * -1 as v, * from t order by v",
			"select *, v * -1 as w from t order by v",
			"select v, v, v as v, * from t",
			"select v + ? as n from t where w < ? order by n limit ?",
			"select ? as n, v from t order by n, v desc",
			"select 1 as n, v from t order by n, v",
			"select -1 as n, v from t order by n desc, v",
			"select 'x' as n, v from t order by n, v",
			"select v + 1 from t where v = (select k from u where k > ?)",
			"select v || ? from t where v > (select k from t where k < 3) order by v",
			`select lower(v) as "N" from t order by n`,
			"select v1  +  1 /* c */ , v2 -- c\n from t1",
			"select v + 1\t\n, w + 1 -- c\n, x from t",
			"select (v + 1), (v || 'x') as w from t",
			"select v as a from t where a = 1",
			"select v as a from t where v > 0 order by a limit 0",
		} {
			o, s := verify(t, src)
			is.Equal(t, supported, o, src)
			is.True(t, s.(*stmt.Select).Results != nil, src)
		}
		for i, which := range []string{"no row", "some rows", "every row"} {
			is.True(t, resultsReads[i].Load() > before[i], "no select read "+which)
		}
	})

	t.Run("should take a select without FROM of values, which gives one row, and a * or a name in it, for which SQLite gives its error", func(t *testing.T) {
		before := withoutFromReads.Load()
		for _, src := range []string{
			"select 1",
			"select 'test' as value",
			"select ? + 1 as n, lower(?), null",
			"select 1, 1.5, 'x', x'ff', x'', null, -1, -0.0, 9223372036854775807, -9223372036854775808",
			"select 1 + 2 * 3, (1 + 2) * 3, 7 / 2, 7.0 / 2, -(1 - 3), 'a' || 'b' || ?, hex('é'), lower('ÄB')",
			"select ?, ?, ?, ?, ?, ?, ?, ?",
			"select 1 as a, 2 as a, 3 as \"A b\"",
			"select 1  +  1 /* c */ , 2 -- c\n",
			"select 4 /* e */ ",
			"select 4 /* e */ ; -- f",
			"SELECT (1 + 1), ? AS v;",
			"select 1 / (1 - 1)",
			"select 9223372036854775807 + 1",
			"select *",
			"select 1, *",
			"select v, *",
			"select v",
			"select 1, v + 1",
			`select "v"`,
			"select lower(v) as n, w",
			"select abort",
		} {
			o, s := verify(t, src)
			is.Equal(t, supported, o, src)
			is.True(t, !s.(*stmt.Select).HasTable(), src)
		}
		is.True(t, withoutFromReads.Load() > before, "no select without FROM gave its row")
	})

	t.Run("should take every keyword of SQLite that SQLite reads as the name of a column in the select list, NULL, and the current time, and no other", func(t *testing.T) {
		// SQLite reads a keyword as the name of a column if it gives `no such column` for it on a table
		// without a column of that name. It reads others as a value, of which the select list takes NULL,
		// as a literal, and CURRENT_DATE, CURRENT_TIME, and CURRENT_TIMESTAMP.
		d := open(t)
		d.must("create table t (x int primary key) strict, without rowid")
		var names []string
		for _, kw := range keywords(t) {
			src := fmt.Sprintf("select %v from t", kw)
			if oracle.Judge(src).Kind != oracle.Parses {
				continue
			}
			var e *sqlite.Error
			column := errors.As(d.exec(src), &e) && e.Message == "no such column: "+kw
			if column {
				names = append(names, kw)
			}
			o, s := verify(t, src)
			is.Equal(t, column || strings.EqualFold(kw, "null") || currentKeyword(kw), o == supported, src)
			if sel, ok := s.(*stmt.Select); ok && !column {
				is.Equal(t, kw, sel.Results[0].Text, src)
			}
		}
		is.True(t, len(names) > 80, "too few keywords are names")
		t.Logf("%v keywords are names of columns in the select list: %v", len(names), names)
	})

	t.Run("should take every keyword of SQLite that SQLite reads as the name of a column in WHERE, on either side of a comparison, and no other", func(t *testing.T) {
		d := open(t)
		d.must("create table t (x int primary key) strict, without rowid")
		var left []string
		for _, form := range []string{"select * from t where %v = 1", "select * from t where 1 = %v", "select * from t where ? < %v"} {
			names := keywordNames(t, d, form, func(kw string) string { return "no such column: " + kw }, nil)
			is.True(t, len(names) > 80, "too few keywords are names")
			t.Logf("%v keywords are names of columns in %q: %v", len(names), form, names)
			// SQLite reads the same keywords as a column on the right of a comparison as on its left.
			if left == nil {
				left = names
			}
			is.EqualSlice(t, left, names, form)
		}
	})

	t.Run("should take every keyword of SQLite that SQLite reads as the name of a column in ORDER BY, with ASC, DESC, or neither, and no other", func(t *testing.T) {
		d := open(t)
		d.must("create table t (x int primary key) strict, without rowid")
		var first []string
		for _, form := range []string{"select * from t order by %v", "select * from t order by %v desc", "select * from t order by x asc, %v", "select x from t where x = 1 order by %v asc limit 1"} {
			names := keywordNames(t, d, form, func(kw string) string { return "no such column: " + kw }, nil)
			is.True(t, len(names) > 80, "too few keywords are names")
			t.Logf("%v keywords are names of columns in %q: %v", len(names), form, names)
			// SQLite reads the same keywords as a column in each place of ORDER BY.
			if first == nil {
				first = names
			}
			is.EqualSlice(t, first, names, form)
		}
		// They are those of the select list, which the generator draws the columns of ORDER BY from. A
		// keyword of the base pool, such as temp, is in the pool twice.
		pool := slices.DeleteFunc(slices.Clone(namePools(t)[stmttest.SelectColumn]), func(n string) bool {
			return !slices.Contains(keywords(t), n)
		})
		slices.Sort(pool)
		is.EqualSlice(t, first, slices.Compact(pool))
	})

	t.Run("should take every keyword of SQLite that SQLite reads as the name of a table or a column of an update or a delete, and no other", func(t *testing.T) {
		// SQLite reads a keyword as a name if it gives `no such table` or `no such column` for it on a
		// table without a column of that name. The pools of the generator are those of the same names
		// in an insert and in a select.
		d := open(t)
		d.must("create table t (x int primary key) strict, without rowid")
		pools := namePools(t)
		for _, c := range []struct {
			form, message string
			pool          stmttest.Position
		}{
			{"update %v set x = 1", "no such table: ", stmttest.UpdateTable},
			{"delete from %v", "no such table: ", stmttest.DeleteTable},
			{"update t set %v = 1", "no such column: ", stmttest.UpdateColumn},
			{"update t set x = 1 where %v = 1", "no such column: ", stmttest.SelectColumn},
			{"delete from t where %v is null", "no such column: ", stmttest.SelectColumn},
			{"update t set x = 1 where 1 < %v", "no such column: ", stmttest.SelectColumn},
			{"delete from t where ? >= %v", "no such column: ", stmttest.SelectColumn},
		} {
			names := keywordNames(t, d, c.form, func(kw string) string { return c.message + kw }, pools[c.pool])
			is.True(t, len(names) > 80, "too few keywords are names")
			t.Logf("%v keywords are names in %q", len(names), c.form)
		}
	})

	t.Run("should take every keyword of SQLite that SQLite reads as the name of an index, a table, or a column of a create index or a drop index, and no other", func(t *testing.T) {
		// SQLite reads a keyword as a name if it gives an error that names it on a database without an
		// object of that name: `no such table` for the table, `no such column` for a column, and `no
		// such index` for DROP INDEX. The name of a new index is always a name of the grammar, so
		// SQLite reads a keyword there as a name if the text parses, and gives `no such table` for the
		// table after it.
		pools := namePools(t)
		for _, c := range []struct {
			form    string
			message func(kw string) string
			pool    stmttest.Position
		}{
			{"create index %v on u (x)", func(string) string { return "no such table: main.u" }, stmttest.IndexName},
			{"create index i on %v (x)", func(kw string) string { return "no such table: main." + kw }, stmttest.IndexTable},
			{"create index i on t (%v)", func(kw string) string { return "no such column: " + kw }, stmttest.IndexColumn},
			{"create index i on t (x, %v desc)", func(kw string) string { return "no such column: " + kw }, stmttest.IndexColumn},
			{"drop index %v", func(kw string) string { return "no such index: " + kw }, stmttest.DropIndex},
		} {
			// A database of its own for each text, since SQLite creates an index on an expression.
			names := keywordNames(t, nil, c.form, c.message, pools[c.pool])
			is.True(t, len(names) > 80, "too few keywords are names")
			t.Logf("%v keywords are names in %q: %v", len(names), c.form, names)
		}
	})

	t.Run("should take every keyword of SQLite that SQLite reads as the name of a table or an index after IF NOT EXISTS or IF EXISTS, and no other", func(t *testing.T) {
		// SQLite reads a keyword as a name there if the statement creates or drops the object of that
		// name: on a database without it for IF NOT EXISTS, and on one with it, created with the name in
		// double quotes, for IF EXISTS. The names are those of the plain statement, and IF too after IF
		// EXISTS, which starts the clause in the plain statement. After IF NOT EXISTS SQLite cannot read
		// IF again from its schema, and creates nothing.
		pools := namePools(t)
		for _, c := range []struct {
			form, setup, objects string
			pool                 stmttest.Position
			created              bool
		}{
			{"create table if not exists %v (x int primary key) strict, without rowid", "", "table", stmttest.CreateTable, true},
			{"drop table if exists %v", "create table %v (x int primary key) strict, without rowid", "table", stmttest.DropTable, false},
			{"create index if not exists %v on t (x)", "", "index", stmttest.IndexName, true},
			{"drop index if exists %v", "create index %v on t (x)", "index", stmttest.DropIndex, false},
		} {
			var names []string
			for _, kw := range keywords(t) {
				src := fmt.Sprintf(c.form, kw)
				if oracle.Judge(src).Kind != oracle.Parses {
					continue
				}
				d := open(t)
				d.must("create table t (x int primary key) strict, without rowid")
				if c.setup != "" {
					d.must(fmt.Sprintf(c.setup, quote(kw)))
				}
				name := false
				if d.exec(src) == nil {
					_, rows := d.query("select count(*) from sqlite_schema where type = ? and name = ?", c.objects, kw)
					name = fmt.Sprint(rows) == fmt.Sprint([][]string{{map[bool]string{true: "integer:1", false: "integer:0"}[c.created]}})
				}
				if name {
					names = append(names, kw)
				}
				o, _ := verify(t, src)
				is.Equal(t, name, o == supported, src)
				is.Equal(t, name, slices.Contains(pools[c.pool], kw) || kw == "if" && !c.created, src)
			}
			is.True(t, len(names) > 80, "too few keywords are names")
			is.True(t, slices.Contains(names, "if") != c.created, c.form)
			t.Logf("%v keywords are names in %q", len(names), c.form)
		}
	})

	t.Run("should answer for IF NOT EXISTS and IF EXISTS what SQLite does on a database with the object or without it", func(t *testing.T) {
		// What SQLite does with the clauses where the pass's answer and SQLite's differ, or where the
		// engine needs the fact: the database has the table t of the columns v and w, the index i on
		// it, and one row, which sets SQLite's count of changes to 1. Each text runs on a database of
		// its own, under `pragma query_only` too, as s4ql's read-only transaction runs; want is SQLite's
		// error, or "" for none, and with no error the schema stays the same, but for the texts of
		// created, which create their object. pass is the pass's answer: "" for supported, or the name
		// of "not supported".
		many := make([]string, 2001)
		for i := range many {
			many[i] = fmt.Sprint("c", i, " int")
		}
		manyColumns := strings.Replace(strings.Join(many, ", "), "c0 int", "c0 int primary key", 1)
		for _, c := range []struct {
			src, want, readOnly, pass string
			created                   bool
		}{
			// With the table, SQLite reads no more of the declaration than the parser needs.
			{"create table if not exists t (v int primary key) strict, without rowid", "", "", "", false},
			{"create table if not exists T (a text primary key) strict, without rowid", "", "", "", false},
			{"create table if not exists t (a int primary key, a int) strict, without rowid", "", "", "", false},
			{"create table if not exists t (" + manyColumns + ") strict, without rowid", "", "", "", false},
			{"create table if not exists u (a int primary key, a int) strict, without rowid", "duplicate column name: a", "duplicate column name: a", "", false},
			{"create table if not exists u (" + manyColumns + ") strict, without rowid", "too many columns on u", "too many columns on u", "", false},
			{"create table if not exists u (v int primary key) strict, without rowid", "", "attempt to write a readonly database", "", true},
			{"create table if not exists t (a foo primary key) strict, without rowid", "", "", "column type other than INT, INTEGER, REAL, TEXT, or BLOB", false},
			{"create table if not exists t (a int primary key, b int primary key) strict, without rowid", "", "", "second PRIMARY KEY; write one after the columns, with every column of the key, as in PRIMARY KEY (a, b)", false},
			{"create table if not exists t (a int) strict, without rowid", "", "", "table without PRIMARY KEY", false},
			{"create table if not exists t (a int primary key)", "", "", "table without STRICT and WITHOUT ROWID", false},
			{"create table if not exists t (a int primary key autoincrement) strict, without rowid", "", "", "AUTOINCREMENT", false},
			{"create table if not exists t (a int primary key collate nosuch) strict, without rowid", "", "", "COLLATE", false},
			{"create table if not exists t as select 1", "", "", "CREATE TABLE AS", false},
			{"create table if not exists t (a int primary key) strict, without rowid, foo", "unknown table option: foo", "unknown table option: foo", "table option", false},
			{"create table if not exists i (a int primary key) strict, without rowid", "there is already an index named i", "there is already an index named i", "", false},
			{"create table if not exists if (a int primary key) strict, without rowid", `malformed database schema (if) - near "(": syntax error`, "attempt to write a readonly database", "bare name IF after IF NOT EXISTS", false},
			{"create table if not exists sqlite_x (a int primary key) strict, without rowid", "object name reserved for internal use: sqlite_x", "object name reserved for internal use: sqlite_x", "reserved table name", false},
			// With the index, SQLite looks for the table and for a table of the name of the index first.
			{"create index if not exists i on t (v)", "", "", "", false},
			{"create index if not exists I on t (nosuch)", "", "", "", false},
			{"create index if not exists i on nosuch (v)", "no such table: main.nosuch", "no such table: main.nosuch", "", false},
			{"create index if not exists t on t (v)", "there is already a table named t", "there is already a table named t", "", false},
			{"create index if not exists j on t (nosuch)", "no such column: nosuch", "no such column: nosuch", "", false},
			{"create index if not exists j on t (w)", "", "attempt to write a readonly database", "", true},
			{"create index if not exists i on t (v, v)", "", "", "column named twice", false},
			{"create index if not exists i on t (v collate nosuch)", "", "", "COLLATE", false},
			{"create index if not exists i on t (v) where nosuch > 0", "", "", "partial index", false},
			{"create unique index if not exists i on t (v)", "", "", "", false},
			{"create index if not exists i on t (v nulls first)", "unsupported use of NULLS FIRST", "unsupported use of NULLS FIRST", "NULLS FIRST or NULLS LAST", false},
			{"create index if not exists if on t (v)", `malformed database schema (if) - near "on": syntax error`, "attempt to write a readonly database", "bare name IF after IF NOT EXISTS", false},
			{"create index if not exists j on t (v)/*;", `malformed database schema (j) - near "/": syntax error`, "attempt to write a readonly database", "comment /*; at the end of CREATE INDEX", false},
			{"create index if not exists sqlite_x on t (v)", "object name reserved for internal use: sqlite_x", "object name reserved for internal use: sqlite_x", "reserved index name", false},
			// Without the object, IF EXISTS does nothing, also for an object of the other kind.
			{"drop table if exists nosuch", "", "", "", false},
			{"drop table if exists i", "", "", "", false},
			{"drop index if exists nosuch", "", "", "", false},
			{"drop index if exists t", "", "", "", false},
			{"drop table if exists sqlite_x", "", "", "reserved table name", false},
			{"drop table if exists sqlite_schema", "table sqlite_master may not be dropped", "table sqlite_master may not be dropped", "reserved table name", false},
			{"drop table if exists nosuch.t", "", "", "schema name", false},
			{"drop index if exists sqlite_autoindex_t_1", "index associated with UNIQUE or PRIMARY KEY constraint cannot be dropped", "index associated with UNIQUE or PRIMARY KEY constraint cannot be dropped", "", false},
			{"drop table if exists t", "", "attempt to write a readonly database", "", true},
			{"drop index if exists i", "", "attempt to write a readonly database", "", true},
		} {
			for _, readOnly := range []bool{false, true} {
				d := open(t)
				d.must("create table t (v int primary key, w int) strict, without rowid")
				d.must("create index i on t (v)")
				d.must("insert into t values (1, 2)")
				want := c.want
				if readOnly {
					d.must("pragma query_only = 1")
					want = c.readOnly
				}
				before := d.snapshot()
				err := d.exec(c.src)
				if want == "" {
					is.NotError(t, err, c.src)
					is.Equal(t, !c.created || readOnly, d.snapshot() == before, c.src)
				} else {
					var e *sqlite.Error
					is.True(t, errors.As(err, &e), c.src)
					is.Equal(t, want, e.Message, c.src)
					is.Equal(t, before, d.snapshot(), c.src)
				}
				// No statement of the clauses sets the count of changes.
				is.Equal[stmt.Value](t, stmt.Integer(1), d.value("select changes()"), c.src)
			}
			_, err := stmt.Check(c.src)
			if c.pass == "" {
				is.NotError(t, err, c.src)
			} else {
				var ne *stmt.NotSupportedError
				is.True(t, errors.As(err, &ne), c.src)
				is.Equal(t, c.pass, ne.What, c.src)
			}
			verify(t, c.src)
		}
	})

	t.Run("should answer for DEFAULT what SQLite does when an insert, an update, or a select meets it", func(t *testing.T) {
		// What SQLite does with the defaults of a table, for the engine: the database has the tables
		// t, u, x, y, and z below, with the length limit lowered to 1,000 bytes, and t and u have a row
		// each. Each text runs on a database of its own, under `pragma query_only` too; want is SQLite's
		// error, or "" for none, readOnly its error under query_only, and rows the rows of the table
		// of the text afterwards, without query_only.
		x500, y600 := strings.Repeat("x", 500), strings.Repeat("y", 600)
		const readOnly = "attempt to write a readonly database"
		for _, c := range []struct {
			src, want, readOnly, table string
			rows                       []string
		}{
			// The left-out columns get their defaults, NULL, or the error of NOT NULL, which an explicit
			// NULL gets too.
			{"insert into t (k, c) values (1, 1.5)", "", readOnly, "t", []string{"1 0 'x' 1.5 NULL", "5 1 'b' 1.0 X'01'"}},
			{"insert into t (c, k) values (-0.0, 2)", "", readOnly, "t", []string{"2 0 'x' 0.0 NULL", "5 1 'b' 1.0 X'01'"}},
			{"insert into t (k) values (1)", "NOT NULL constraint failed: t.c", readOnly, "t", []string{"5 1 'b' 1.0 X'01'"}},
			{"insert into t (k, a, c) values (1, null, 2.5)", "NOT NULL constraint failed: t.a", readOnly, "t", []string{"5 1 'b' 1.0 X'01'"}},
			{"insert into t (k, b, c) values (1, null, 2.5)", "", readOnly, "t", []string{"1 0 NULL 2.5 NULL", "5 1 'b' 1.0 X'01'"}},
			{"insert into t (k, c) values (5, 1.5)", "UNIQUE constraint failed: t.k", readOnly, "t", []string{"5 1 'b' 1.0 X'01'"}},
			{"insert into t (k, c) values (1, 'a')", "cannot store TEXT value in REAL column t.c", readOnly, "t", []string{"5 1 'b' 1.0 X'01'"}},
			// An insert without a list of columns gives every column a value: the defaults change
			// nothing.
			{"insert into t values (1)", "table t has 5 columns but 1 values were supplied", "table t has 5 columns but 1 values were supplied", "t", []string{"5 1 'b' 1.0 X'01'"}},
			{"insert into t values (1, 2, 'c', 3.5, x'04')", "", readOnly, "t", []string{"1 2 'c' 3.5 X'04'", "5 1 'b' 1.0 X'01'"}},
			{"insert into t (k, nosuch) values (1, 2)", "table t has no column named nosuch", "table t has no column named nosuch", "t", []string{"5 1 'b' 1.0 X'01'"}},
			// The key gets its default, once.
			{"insert into x (v) values (1)", "", readOnly, "x", []string{"9 1"}},
			{"insert into u (v) values (1)", "UNIQUE constraint failed: u.k", readOnly, "u", []string{"7 0"}},
			{"insert into y (v) values (1)", "NOT NULL constraint failed: y.k", readOnly, "y", nil},
			// The record of the row holds the defaults: too big at the lowered limit, after NOT NULL.
			{"insert into z (k, a) values (1, '" + y600 + "')", "NOT NULL constraint failed: z.c", readOnly, "z", nil},
			{"insert into z (k, a, c) values (1, '" + y600 + "', 1)", "string or blob too big", readOnly, "z", nil},
			{"insert into z (k, a, c) values (1, '" + y600 + "', null)", "NOT NULL constraint failed: z.c", readOnly, "z", nil},
			// An update and a select do not meet the defaults.
			{"update t set b = null where k = 5", "", readOnly, "t", []string{"5 1 NULL 1.0 X'01'"}},
			{"update t set a = null where k = 5", "NOT NULL constraint failed: t.a", readOnly, "t", []string{"5 1 'b' 1.0 X'01'"}},
			{"select * from t where a = 0", "", "", "t", []string{"5 1 'b' 1.0 X'01'"}},
		} {
			for _, ro := range []bool{false, true} {
				d := open(t)
				d.must("create table t (k int primary key, a int not null default 0, b text default 'x', c real not null default null, e blob default null) strict, without rowid")
				d.must("create table u (k int primary key default 7, v int) strict, without rowid")
				d.must("create table x (k int primary key default 9, v int) strict, without rowid")
				d.must("create table y (k int primary key default null, v int) strict, without rowid")
				d.must("create table z (k int primary key, a text, b text default '" + x500 + "', c int not null default null) strict, without rowid")
				d.must("insert into t values (5, 1, 'b', 1.0, x'01')")
				d.must("insert into u values (7, 0)")
				is.NotError(t, d.c.SetLengthLimit(1000))
				want := c.want
				if ro {
					d.must("pragma query_only = 1")
					want = c.readOnly
				}
				err := d.exec(c.src)
				if want == "" {
					is.NotError(t, err, c.src)
				} else {
					var e *sqlite.Error
					is.True(t, errors.As(err, &e), c.src)
					is.Equal(t, want, e.Message, c.src)
				}
				if ro {
					continue
				}
				columns := map[string]string{"t": "k, a, b, c, e", "u": "k, v", "x": "k, v", "y": "k, v", "z": "k, a, b, c"}[c.table]
				quoted := "quote(" + strings.ReplaceAll(columns, ", ", ") || ' ' || quote(") + ")"
				_, rows := d.query("select " + quoted + " from " + c.table + " order by k")
				var got []string
				for _, r := range rows {
					got = append(got, strings.TrimPrefix(r[0], "text:"))
				}
				is.EqualSlice(t, c.rows, got, c.src)
			}
		}
	})

	t.Run("should read a value on the left as SQLite does: the rows of its column on the left with the operator swapped, on a column of every type", func(t *testing.T) {
		// What SQLite does with a value on the left, for the engine: on a strict table with a column of
		// each type, and on a table that is not strict, `value op column` gives the rows of `column
		// op' value`, with op' the operator that [stmt.Operator.Swapped] gives, for every operator in
		// every spelling and a value of every type, NULL included, as a literal and as a ?. SQLite
		// applies the affinity of a column to the value on either side, so the two orders also agree
		// where it converts the value, such as '5' compared with an INT column.
		values := []string{"null", "0", "5", "-5", "10", "5.0", "5.5", "-0.0", "1e300", "9223372036854775807", "-9223372036854775808",
			"'5'", "'5.0'", "' 5'", "'x'", "''", "'a'", "x''", "x'05'", "x'35'"}
		spellings := map[string]stmt.Operator{"=": stmt.OpEqual, "==": stmt.OpEqual, "<>": stmt.OpNotEqual, "!=": stmt.OpNotEqual,
			"<": stmt.OpLess, "<=": stmt.OpLessOrEqual, ">": stmt.OpGreater, ">=": stmt.OpGreaterOrEqual}
		compared, some := 0, 0
		for _, options := range []string{" strict, without rowid", ""} {
			for _, typ := range []string{"int", "real", "text", "blob", "any"} {
				if typ == "any" && options == "" {
					continue
				}
				d := open(t)
				d.must("create table c (k int primary key, v " + typ + ")" + options)
				for i, v := range values {
					// A strict table refuses a value that its column does not take, and keeps the others.
					_ = d.exec(fmt.Sprintf("insert into c values (%v, %v)", i, v))
				}
				for _, v := range values {
					arg := d.value("select " + v)
					for spelling, op := range spellings {
						for _, value := range []string{v, "?"} {
							var args []stmt.Value
							if value == "?" {
								args = []stmt.Value{arg}
							}
							left := fmt.Sprintf("select k from c where %v %v v order by k", value, spelling)
							right := fmt.Sprintf("select k from c where v %v %v order by k", op.Swapped(), value)
							_, got, err := d.run(left, args)
							is.NotError(t, err, left)
							_, want, err := d.run(right, args)
							is.NotError(t, err, right)
							is.Equal(t, showRows(want), showRows(got), typ+options+": "+left)
							compared++
							if len(got) > 0 {
								some++
							}
						}
					}
				}
			}
		}
		t.Logf("%v selects with a value on the left gave the rows of the column on the left, %v of them some rows", compared, some)
		is.True(t, some > compared/4, "too few selects gave rows")
	})

	t.Run("should order a column of each type of a strict table as SQLite does: NULL first in ASC and last in DESC, numbers by value, texts and blobs by their bytes", func(t *testing.T) {
		// What the engine of slice 13 has to give. A strict column holds one type and NULL, so values
		// of two types never meet in ORDER BY.
		for _, c := range []struct {
			typ    string
			values []stmt.Value
		}{
			{"int", []stmt.Value{stmt.Integer(5), stmt.Integer(math.MinInt64), stmt.Integer(math.MaxInt64), stmt.Integer(0), stmt.Integer(-1), stmt.Integer(5)}},
			// -0.0 and 0.0 compare equal, so their rows tie.
			{"real", []stmt.Value{stmt.Real(1.5), stmt.Real(math.Copysign(0, -1)), stmt.Real(0), stmt.Real(-math.MaxFloat64), stmt.Real(math.MaxFloat64), stmt.Real(2), stmt.Real(math.SmallestNonzeroFloat64)}},
			// By their bytes, the BINARY collation: an upper-case letter before every lower-case one, and
			// a letter outside ASCII after every ASCII one, É (C3 89) before é (C3 A9).
			{"text", []stmt.Value{stmt.Text("b"), stmt.Text("B"), stmt.Text("a"), stmt.Text("A"), stmt.Text(""), stmt.Text("é"), stmt.Text("É"), stmt.Text("z"), stmt.Text("ab"), stmt.Text("a b"), stmt.Text("😀"), stmt.Text("�")}},
			{"blob", []stmt.Value{stmt.Blob{1}, stmt.Blob{}, stmt.Blob{1, 0}, stmt.Blob{0xff}, stmt.Blob{0}, stmt.Blob{0x7f}, stmt.Blob{0x80}}},
		} {
			d := open(t)
			d.must("create table t (k int primary key, v " + c.typ + ") strict, without rowid")
			rows := [][]stmt.Value{{stmt.Integer(0), stmt.Null{}}}
			for i, v := range c.values {
				rows = append(rows, []stmt.Value{stmt.Integer(i + 1), v})
			}
			rows = append(rows, []stmt.Value{stmt.Integer(len(c.values) + 1), stmt.Null{}})
			d.insert("t", rows)
			for _, desc := range []bool{false, true} {
				sql := "select v from t order by v"
				if desc {
					sql += " desc"
				}
				_, got, err := d.run(sql, nil)
				is.NotError(t, err)
				is.Equal(t, len(rows), len(got), sql)
				nulls := []int{0, 1}
				if desc {
					nulls = []int{len(got) - 2, len(got) - 1}
				}
				for _, i := range nulls {
					is.Equal(t, "null", show(got[i][0]), c.typ, sql)
				}
				for i := 1; i < len(got); i++ {
					cmp := compareValues(got[i-1][0], got[i][0])
					if desc {
						cmp = -cmp
					}
					is.True(t, cmp <= 0, c.typ, sql, showRows(got))
				}
			}
			// A strict column refuses a value of another type, with SQLITE_CONSTRAINT_DATATYPE.
			other := map[string]string{"int": "'x'", "real": "'x'", "text": "x'01'", "blob": "1"}[c.typ]
			sqliteError(t, c.typ, d.exec("insert into t values (99, "+other+")"), 3091, fmt.Sprintf("cannot store %v value in %v column t.v",
				map[string]string{"int": "TEXT", "real": "TEXT", "text": "BLOB", "blob": "INT"}[c.typ], strings.ToUpper(c.typ)))
		}
	})

	t.Run("should limit as SQLite does: to none for 0, to every row for a negative number, and with an argument that holds an integer, and refuse every other argument with datatype mismatch", func(t *testing.T) {
		// What the engine of slice 13 has to give, or refuse in its own way. The driver hands SQLite an
		// argument as an int64, a float64, a string, a []byte, or nil, and refuses a bool or a
		// time.Time before it.
		d := open(t)
		d.must("create table t (k int primary key) strict, without rowid")
		d.must("create table e (k int primary key) strict, without rowid")
		d.insert("t", [][]stmt.Value{{stmt.Integer(1)}, {stmt.Integer(2)}, {stmt.Integer(3)}, {stmt.Integer(4)}})
		for _, c := range []struct {
			arg  stmt.Value
			rows int
		}{
			{stmt.Integer(0), 0}, {stmt.Integer(2), 2}, {stmt.Integer(4), 4}, {stmt.Integer(99), 4}, {stmt.Integer(math.MaxInt64), 4},
			{stmt.Integer(-1), 4}, {stmt.Integer(math.MinInt64), 4},
			{stmt.Real(2), 2}, {stmt.Real(math.Copysign(0, -1)), 0}, {stmt.Real(-1), 4}, {stmt.Real(1.5), -1}, {stmt.Real(1e19), -1},
			{stmt.Real(math.Inf(1)), -1}, {stmt.Real(math.NaN()), -1},
			{stmt.Text("2"), 2}, {stmt.Text("2.0"), 2}, {stmt.Text(" 2 "), 2}, {stmt.Text("-1"), 4}, {stmt.Text("x"), -1}, {stmt.Text(""), -1},
			{stmt.Text("0x2"), -1},
			{stmt.Blob("2"), -1}, {stmt.Blob{2}, -1}, {stmt.Blob{}, -1},
			{stmt.Null{}, -1},
		} {
			for _, table := range []string{"t", "e"} {
				_, got, err := d.run("select k from "+table+" limit ?", []stmt.Value{c.arg})
				switch {
				case c.rows < 0:
					// SQLite refuses the argument when it steps the statement, also on an empty table.
					sqliteError(t, show(c.arg), err, 20, "datatype mismatch")
				case table == "e":
					is.NotError(t, err)
					is.Equal(t, 0, len(got), show(c.arg))
				default:
					is.NotError(t, err)
					is.Equal(t, c.rows, len(got), show(c.arg))
				}
			}
		}
	})

	t.Run("should give SQLite's errors for ORDER BY after those of the select list and of WHERE, in the order of the text", func(t *testing.T) {
		d := open(t)
		d.must("create table t (k int primary key, a int) strict, without rowid")
		for _, c := range []struct{ src, want string }{
			{"select k from t order by nope", "no such column: nope"},
			{"select k from t order by a, nope, nope2", "no such column: nope"},
			{`select k from t order by "nope"`, `no such column: "nope" - should this be a string literal in single-quotes?`},
			{"select nope from t order by nope2", "no such column: nope"},
			{"select k from t where nope = 1 order by nope2", "no such column: nope"},
			// A test for NULL of a missing column does not stop the walk over WHERE, but its error comes
			// before ORDER BY.
			{"select k from t where a = 1 and nope is null order by nope2", "no such column: nope"},
			{"select k from t where nope is null and a = 1 order by nope2", "no such column: nope"},
			{"select k from t where a is null order by nope", "no such column: nope"},
			{"select k from nope order by nope", "no such table: nope"},
			// LIMIT is refused when the statement runs, after the names.
			{"select k from t order by nope limit ?", "no such column: nope"},
		} {
			_, _, err := d.run(c.src, []stmt.Value{stmt.Text("x")}[:strings.Count(c.src, "?")])
			sqliteError(t, c.src, err, 1, c.want)
			o, _ := verify(t, c.src)
			is.Equal(t, supported, o, c.src)
		}
	})

	t.Run("should take every keyword of SQLite that SQLite reads as the name of a column in RETURNING, and no other", func(t *testing.T) {
		d := open(t)
		d.must("create table t (x int primary key) strict, without rowid")
		var first []string
		for _, form := range []string{"insert into t (x) values (1) returning %v", "update t set x = 1 returning %v", "delete from t returning x, %v",
			"delete from t where x = 1 returning %v, x"} {
			names := keywordNames(t, d, form, func(kw string) string { return "no such column: " + kw }, nil)
			is.True(t, len(names) > 80, "too few keywords are names")
			t.Logf("%v keywords are names of columns in %q: %v", len(names), form, names)
			// SQLite reads the same keywords as a column in each place of RETURNING.
			if first == nil {
				first = names
			}
			is.EqualSlice(t, first, names, form)
		}
		// They are those of the select list, which the generator draws the columns of RETURNING from. A
		// keyword of the base pool, such as temp, is in the pool twice.
		pool := slices.DeleteFunc(slices.Clone(namePools(t)[stmttest.SelectColumn]), func(n string) bool {
			return !slices.Contains(keywords(t), n)
		})
		slices.Sort(pool)
		is.EqualSlice(t, first, slices.Compact(pool))
	})

	t.Run("should give SQLite's errors for RETURNING after those of the rest of the statement, in the order of the text", func(t *testing.T) {
		// What SQLite does with the errors of a statement with RETURNING, for the engine: the errors of
		// the table, of the list and the values of an insert, of SET, and of WHERE come first, as without
		// RETURNING, and then the first column of RETURNING that the table does not have. A failure of a
		// constraint comes when the statement runs, after every error of the names, and the statement
		// gives no row then.
		for _, c := range []struct {
			src, want string
			code      sqlite.ResultCode
		}{
			{"insert into t (k) values (1) returning nope", "no such column: nope", 1},
			{"insert into t (k) values (1) returning a, nope, nope2", "no such column: nope", 1},
			{`insert into t (k) values (1) returning "nope"`, `no such column: "nope" - should this be a string literal in single-quotes?`, 1},
			{"insert into nope (k) values (1) returning nope", "no such table: nope", 1},
			{"insert into t (nope) values (1) returning nope2", "table t has no column named nope", 1},
			{"insert into t (k, a) values (1) returning nope", "1 values for 2 columns", 1},
			{"insert into t values (1) returning nope", "table t has 2 columns but 1 values were supplied", 1},
			{"insert into t (k) values (5) returning k", "UNIQUE constraint failed: t.k", 1555},
			{"insert into t (k) values (null) returning k", "NOT NULL constraint failed: t.k", 1299},
			{"insert into t (k) values (null) returning nope", "no such column: nope", 1},
			{"insert into t (k) values (1) returning rowid", "no such column: rowid", 1},
			{"update t set a = 1 returning nope", "no such column: nope", 1},
			{"update t set nope = 1 returning nope2", "no such column: nope", 1},
			{"update t set a = 1 where nope = 1 returning nope2", "no such column: nope", 1},
			// A test for NULL of a missing column does not stop the walk over WHERE, but its error comes
			// before RETURNING.
			{"update t set a = 1 where nope is null returning nope2", "no such column: nope", 1},
			{"update t set k = 5 where k = 6 returning k", "UNIQUE constraint failed: t.k", 1555},
			{"delete from t returning nope", "no such column: nope", 1},
			{"delete from t where nope = 1 returning nope2", "no such column: nope", 1},
			{"delete from t where a is null and nope is null returning nope2", "no such column: nope", 1},
			{"delete from nope returning nope", "no such table: nope", 1},
		} {
			o, _ := verify(t, c.src)
			is.Equal(t, supported, o, c.src)
			d := open(t)
			d.must("create table t (k int primary key, a int) strict, without rowid")
			d.must("insert into t values (5, 1), (6, 2)")
			_, rows, err := d.run(c.src, nil)
			sqliteError(t, c.src, err, c.code, c.want)
			is.Equal(t, 0, len(rows), c.src)
			_, left, err := d.run("select * from t", nil)
			is.NotError(t, err)
			is.Equal(t, "integer 5; integer 1; \ninteger 6; integer 2; \n", showRows(left), c.src)
		}
	})

	t.Run("should give SQLite's errors for a value on the left in the order of the other side", func(t *testing.T) {
		// What SQLite does with the errors of a WHERE with a value on the left, for the engine, with the
		// length limit lowered to 1,000 bytes: the names come first, in the order of the text, as with
		// the column on the left, also when a value before them is too long; then a value that is too
		// long. SQLite never refuses a value for its type, so the engine's refusal of a value of another
		// type than its column comes last, as it does for the other order.
		long := "'" + strings.Repeat("x", 1200) + "'"
		for _, c := range []struct{ src, want string }{
			{"select * from t where " + long + " < a and nope = 1", "no such column: nope"},
			{"select * from t where " + long + " < a and 1 = nope", "no such column: nope"},
			{"select * from t where " + long + " < nope", "no such column: nope"},
			{"select nope from t where " + long + " < a", "no such column: nope"},
			{"select * from nope where " + long + " < a", "no such table: nope"},
			{"select * from t where 'x' < a and 1 = nope", "no such column: nope"},
			{"select * from t where 1 = nope and 2 = nope2", "no such column: nope"},
			{"select * from t where nope is null and 1 = nope2", "no such column: nope"},
			{"select * from t where nope is null and nope2 is null and 1 = nope3", "no such column: nope2"},
			{`select * from t where 5 < "nope"`, `no such column: "nope" - should this be a string literal in single-quotes?`},
			{"select * from t where 'x' < a and " + long + " = b", "string or blob too big"},
			{"select * from t where " + long + " = b and 'x' < a", "string or blob too big"},
			{"update t set a = 1 where " + long + " < a and 1 = nope", "no such column: nope"},
			{"update t set nope = 1 where 1 = nope2", "no such column: nope"},
			{"update t set a = 1 where 1 = nope2", "no such column: nope2"},
			{"update t set b = " + long + " where 'x' > a", "string or blob too big"},
			{"delete from t where " + long + " = b and 1 = nope", "no such column: nope"},
			{"delete from t where " + long + " = b", "string or blob too big"},
		} {
			o, _ := verify(t, c.src)
			is.Equal(t, supported, o, c.src)
			d := open(t)
			d.must("create table t (k int primary key, a int, b text) strict, without rowid")
			d.must("insert into t values (1, 5, 'x')")
			is.NotError(t, d.c.SetLengthLimit(1000))
			var e *sqlite.Error
			err := d.exec(c.src)
			is.True(t, errors.As(err, &e), c.src)
			is.Equal(t, c.want, e.Message, c.src)
		}
	})

	t.Run("should take as many columns of an index as SQLite allows, and not one more", func(t *testing.T) {
		index := func(n int) string {
			var names []string
			for i := range n {
				names = append(names, fmt.Sprint("c", i))
			}
			return "create index i on t (" + strings.Join(names, ", ") + ")"
		}
		// The meaning of so many columns is checked in SQLite on a table of as many columns, the most
		// that SQLite allows, without the check of checkMeaning, whose table has a key of its own.
		var columns []stmt.Column
		for i := range 2000 {
			columns = append(columns, stmt.Column{Name: stmt.Name{Value: fmt.Sprint("c", i)}, Type: stmt.TypeInt, PrimaryKey: i == 0})
		}
		src := index(2000)
		s, err := stmt.Check(src)
		is.NotError(t, err)
		is.Equal(t, 2000, len(s.(*stmt.CreateIndex).Columns))
		is.Equal(t, oracle.Parses, oracle.Judge(src).Kind)
		d := open(t)
		d.must(createColumns("t", columns))
		d.must(src)
		_, n := d.query("select count(*) from pragma_index_xinfo('i') where key")
		is.Equal(t, "[[integer:2000]]", fmt.Sprint(n))

		src = index(2001)
		_, err = stmt.Check(src)
		is.Equal(t, fmt.Sprintf("s4ql: not supported: index beyond SQLite's limit (at offset %v)", strings.LastIndex(src, "c2000")), err.Error())
		d = open(t)
		d.must(createColumns("t", columns))
		sqliteError(t, src, d.exec(src), 1, "too many columns in index")
		verify(t, src)
	})

	t.Run("should take as many assignments as SQLite allows, and not one more", func(t *testing.T) {
		update := func(n int) string {
			var b strings.Builder
			b.WriteString("update t set ")
			for i := range n {
				if i > 0 {
					b.WriteString(", ")
				}
				fmt.Fprintf(&b, "c%v = ?", i)
			}
			return b.String() + " where c0 = ?"
		}
		// The meaning of so many assignments is not checked in SQLite, since that needs a table of as
		// many columns: the text parses, and SQLite counts its parameters.
		src := update(2000)
		s, err := stmt.Check(src)
		is.NotError(t, err)
		is.Equal(t, 2001, s.Parameters())
		is.Equal(t, 2001, s.(*stmt.Update).Where[0].Value.Parameter)
		is.Equal(t, oracle.Parses, oracle.Judge(src).Kind)

		src = update(2001)
		_, err = stmt.Check(src)
		is.Equal(t, fmt.Sprintf("s4ql: not supported: SET beyond SQLite's limit (at offset %v)", strings.LastIndex(src, "c2000")), err.Error())
		is.Equal(t, "too many columns in set list", oracle.Judge(src).Message)
		verify(t, src)

		// SQLite does not count the assignments of DO UPDATE while it parses. No table has more columns
		// than 2,000, so it refuses more once it has found the table, by the name of a column that the
		// table does not have.
		upsert := func(n int) string {
			return strings.Replace(update(n), "update t set ", "insert into t values (?) on conflict (k) do update set ", 1)
		}
		src = upsert(2001)
		s, err = stmt.Check(src)
		is.NotError(t, err)
		is.Equal(t, 2003, s.Parameters())
		is.Equal(t, 2003, s.(*stmt.Insert).Conflict.Where[0].Value.Parameter)
		is.Equal(t, oracle.Parses, oracle.Judge(src).Kind)
		d := open(t)
		d.must("create table t (k int primary key) strict, without rowid")
		sqliteError(t, "the upsert of 2,001 assignments", d.exec(src), 1, "no such column: c0")
		o, _ := verify(t, strings.Replace(src, "insert into t values", "insert into t (k) values", 1))
		is.Equal(t, supported, o)
	})

	t.Run("should take conditions of an update and a delete as deep as SQLite allows, and not one deeper", func(t *testing.T) {
		for _, start := range []string{"update t set v = -1 where ", "delete from t where "} {
			where := func(n int) string {
				return start + "v = 1" + strings.Repeat(" and v = 1", n-1)
			}
			src := where(999)
			_, err := stmt.Check(src)
			is.NotError(t, err)
			is.Equal(t, oracle.Parses, oracle.Judge(src).Kind)
			src = where(1000)
			_, err = stmt.Check(src)
			is.Equal(t, fmt.Sprintf("s4ql: not supported: WHERE deeper than SQLite's limit (at offset %v)", len(src)-len("and v = 1")), err.Error())
			is.Equal(t, "Expression tree is too large (maximum depth 1000)", oracle.Judge(src).Message)
			verify(t, src)
		}
	})

	t.Run("should refuse a chain of operators that is far too long in bounded stack", func(t *testing.T) {
		// A stack that overflows ends the process, and SQLite gives an error of its own.
		defer debug.SetMaxStack(debug.SetMaxStack(32 << 20))
		chain := func(first, more string) string { return first + strings.Repeat(more, 30_000) }
		plus, concat := chain("1", "+1"), chain("'a'", "||'a'")
		const expression, where = "s4ql: not supported: expression deeper than SQLite's limit", "s4ql: not supported: WHERE deeper than SQLite's limit"
		for _, c := range []struct{ src, err string }{
			{"select " + plus, expression},
			{"select " + concat, expression},
			{"select " + plus + " from t", expression},
			{"select -(" + plus + ") from t", expression},
			{"select abs(" + plus + ") from t", expression},
			{"select sum(" + chain("v", "+v") + ") from t", expression},
			{"select k from t where v = " + plus, where},
			{"select k from t where v = " + concat, where},
			{"select k from t where " + chain("v = 1", " and v = 1"), where},
			{"select k from t where " + chain("v = 1", " or v = 1"), where},
			{"insert into t values (" + plus + ")", expression},
			{"insert into t values (" + concat + ")", expression},
			{"update t set v = " + plus, expression},
			{"delete from t where v = " + plus, where},
			{"select row_number() over (order by " + chain("v", "+v") + ") from t", expression},
		} {
			_, err := stmt.Check(c.src)
			is.True(t, err != nil, c.src[:40])
			is.True(t, strings.HasPrefix(err.Error(), c.err), fmt.Sprintf("%v: %v", c.src[:40], err))
			judged := oracle.Judge(c.src)
			is.Equal(t, "Expression tree is too large (maximum depth 1000)", judged.Message, c.src[:40])
		}
	})

	t.Run("should choose the words of a refusal by a chain of conditions that is far too long in bounded stack", func(t *testing.T) {
		defer debug.SetMaxStack(debug.SetMaxStack(8 << 20))
		chain := func(first, more string) string { return first + strings.Repeat(more, 100_000) }
		for _, c := range []struct{ src, err string }{
			{"select v from t group by v having not (" + chain("w = 1", " or w = 1") + ")", "s4ql: not supported: NOT operator; write the opposite of each condition"},
			{"select k from t where not exists (select count(*) from u where " + chain("k", " in (select 1)") + ")", "s4ql: not supported: NOT operator; write 1 = 0 in its place"},
		} {
			_, err := stmt.Check(c.src)
			is.True(t, err != nil && strings.HasPrefix(err.Error(), c.err), fmt.Sprintf("%v: %v", c.src[:40], err))
			is.Equal(t, "Expression tree is too large (maximum depth 1000)", oracle.Judge(c.src).Message, c.src[:40])
		}
	})

	t.Run("should allocate for a long statement in proportion to its text, and no more than a statement needs", func(t *testing.T) {
		// The most bytes that each of the repeated parts may take, which is about a third more than it takes,
		// and well below what it took with a map of the accepted nodes, a list of all tokens, and slices that grew.
		const n = 20_000
		for _, c := range []struct {
			name, first, more, last string
			n                       int
			most                    uint64
		}{
			{"rows", "insert into t values (1)", ",(1)", "", n, 1450},
			{"columns", "select 1", ",1", "", n, 1850},
			{"values of an IN", "select k from t where k in (1", ",1", ")", n, 1300},
			{"values of an IN in the select list", "select k in (1", ",1", ") from t", n, 1700},
			// As deep as SQLite allows, almost. A walk of the whole statement for each takes ten times as much.
			{"conditions of NOT EXISTS", "select k from t where k = 1", " and not exists (select 1 from u where u.k = t.k)", "", 900, 20_000},
		} {
			src := c.first + strings.Repeat(c.more, c.n) + c.last
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			_, err := stmt.Check(src)
			runtime.ReadMemStats(&after)
			is.NotError(t, err)
			each := (after.TotalAlloc - before.TotalAlloc) / uint64(c.n)
			t.Log(c.name, each)
			is.True(t, each <= c.most, fmt.Sprintf("%v: %v bytes each, more than %v", c.name, each, c.most))
		}
	})

	t.Run("should take conditions as deep as SQLite allows, and not one deeper", func(t *testing.T) {
		// SQLite allows an expression of 1000 levels. Each AND is one level more than the deeper of its
		// two sides, a condition is two levels, and three with a sign before its value on either side, so a sign in one
		// of the first two conditions takes a level.
		where := func(first string, n int) string {
			return "select * from t where " + first + strings.Repeat(" and v = 1", n-1)
		}
		for _, c := range []struct {
			first string
			most  int
		}{{"v = 1", 999}, {"v is null", 999}, {"v = -1", 998}, {"1 = v", 999}, {"-1 = v", 998}} {
			src := where(c.first, c.most)
			s, err := stmt.Check(src)
			is.NotError(t, err)
			is.Equal(t, c.most, len(s.(*stmt.Select).Where))
			is.Equal(t, oracle.Parses, oracle.Judge(src).Kind)
			o, _ := verify(t, src)
			is.Equal(t, supported, o)

			src = where(c.first, c.most+1)
			_, err = stmt.Check(src)
			is.Equal(t, fmt.Sprintf("s4ql: not supported: WHERE deeper than SQLite's limit (at offset %v)", len(src)-len("and v = 1")), err.Error())
			is.Equal(t, "Expression tree is too large (maximum depth 1000)", oracle.Judge(src).Message)
			verify(t, src)
		}
		// IS NULL and a column compared with a column are two levels too, also where every condition is
		// one.
		for _, condition := range []string{"v is null", "v = w"} {
			alone := func(n int) string {
				return "select * from t where " + condition + strings.Repeat(" and "+condition, n-1)
			}
			src := alone(999)
			_, err := stmt.Check(src)
			is.NotError(t, err)
			is.Equal(t, oracle.Parses, oracle.Judge(src).Kind)
			src = alone(1000)
			_, err = stmt.Check(src)
			is.Equal(t, fmt.Sprintf("s4ql: not supported: WHERE deeper than SQLite's limit (at offset %v)", len(src)-len("and "+condition)), err.Error())
			is.Equal(t, "Expression tree is too large (maximum depth 1000)", oracle.Judge(src).Message)
			verify(t, src)
		}
		// A sign in the second condition takes a level too, on either side of its column, and in the
		// third none.
		_, err := stmt.Check(where("v = 1 and -1 = v", 998))
		is.True(t, errors.Is(err, stmt.ErrNotSupported))
		_, err = stmt.Check(where("v = 1 and v = -1", 998))
		is.True(t, errors.Is(err, stmt.ErrNotSupported))
		_, err = stmt.Check(where("v = 1 and v = 1 and v = -1", 997))
		is.NotError(t, err)
	})

	t.Run("should take a subquery as deep as SQLite allows, and not one deeper", func(t *testing.T) {
		// A subquery is one level more than its select, whose level is that of its WHERE, and the
		// comparison one more than the subquery. When SQLite resolves the names, once it has found the
		// tables, it counts the level of the WHERE of the statement and that of the WHERE of a subquery
		// in it together. So the WHERE of a subquery in a comparison has at most 498 conditions, and 497
		// when the comparison is in an AND. With one more, the error is at the subquery.
		inner := func(n int) string {
			return "(select k from u where a = 1" + strings.Repeat(" and a = 1", n-1) + ")"
		}
		// tables of the statements, on which SQLite resolves their names.
		tables := func(t *testing.T) *db {
			d := open(t)
			d.must("create table t (k int primary key, v int) strict, without rowid")
			d.must("create table u (k int primary key, a int) strict, without rowid")
			return d
		}
		for _, c := range []struct {
			name string
			src  func(n int) string
			most int
		}{
			{"on the right", func(n int) string { return "select * from t where k = " + inner(n) }, 498},
			{"on the left", func(n int) string { return "delete from t where " + inner(n) + " < k" }, 498},
			{"before an AND", func(n int) string { return "update t set v = 1 where k = " + inner(n) + " and v = 1" }, 497},
			{"after an AND", func(n int) string { return "select * from t where v = -1 and k = " + inner(n) }, 497},
		} {
			src := c.src(c.most)
			_, err := stmt.Check(src)
			is.NotError(t, err, c.name)
			is.Equal(t, oracle.Parses, oracle.Judge(src).Kind, c.name)
			is.NotError(t, tables(t).exec(src), c.name)
			o, _ := verify(t, src)
			is.Equal(t, supported, o, c.name)

			src = c.src(c.most + 1)
			_, err = stmt.Check(src)
			is.Equal(t, fmt.Sprintf("s4ql: not supported: WHERE deeper than SQLite's limit (at offset %v)", strings.Index(src, "(select")), err.Error(), c.name)
			is.Equal(t, oracle.Parses, oracle.Judge(src).Kind, c.name)
			sqliteError(t, src, tables(t).exec(src), 1, "Expression tree is too large (maximum depth 1000)")
			verify(t, src)
		}
		// The select of a subquery without a WHERE is 1 deep, that of its column, and with a LIMIT 2
		// deep, that of the LIMIT, so with a WHERE of the statement of n conditions, of which the last
		// is the comparison with the subquery, SQLite takes 998 conditions and 997 with the LIMIT.
		outer := func(n int, sub string) string {
			return "select * from t where v = 1" + strings.Repeat(" and v = 1", n-2) + " and k = " + sub
		}
		for _, c := range []struct {
			sub  string
			most int
		}{
			{"(select k from u)", 998},
			{"(select k from u limit 1)", 997},
			{"(select k from u order by a)", 998},
		} {
			src := outer(c.most, c.sub)
			_, err := stmt.Check(src)
			is.NotError(t, err, c.sub)
			is.NotError(t, tables(t).exec(src), c.sub)
			verify(t, src)

			src = outer(c.most+1, c.sub)
			_, err = stmt.Check(src)
			is.Equal(t, fmt.Sprintf("s4ql: not supported: WHERE deeper than SQLite's limit (at offset %v)", strings.Index(src, "(select")), err.Error(), c.sub)
			sqliteError(t, src, tables(t).exec(src), 1, "Expression tree is too large (maximum depth 1000)")
			verify(t, src)
		}
		// With 997 conditions in the subquery, SQLite parses the statement and refuses it once it has
		// found the tables, at the subquery, and with 998 already while it parses, as below.
		src := "select * from t where k = " + inner(997)
		_, err := stmt.Check(src)
		is.Equal(t, fmt.Sprintf("s4ql: not supported: WHERE deeper than SQLite's limit (at offset %v)", strings.Index(src, "(select")), err.Error())
		is.Equal(t, oracle.Parses, oracle.Judge(src).Kind)
		verify(t, src)
		// SQLite counts the level of a subquery while it parses too: with 998 conditions, the comparison
		// is too deep, at the token after it, with 999 the subquery, at its closing parenthesis, and with
		// 1000 its WHERE, at the AND that makes it too deep.
		src = "select * from t where k = " + inner(998)
		_, err = stmt.Check(src)
		is.Equal(t, fmt.Sprintf("s4ql: not supported: WHERE deeper than SQLite's limit (at offset %v)", len(src)), err.Error())
		is.Equal(t, "Expression tree is too large (maximum depth 1000)", oracle.Judge(src).Message)
		verify(t, src)
		src = "select * from t where k = " + inner(999)
		_, err = stmt.Check(src)
		is.Equal(t, fmt.Sprintf("s4ql: not supported: WHERE deeper than SQLite's limit (at offset %v)", len(src)-1), err.Error())
		is.Equal(t, "Expression tree is too large (maximum depth 1000)", oracle.Judge(src).Message)
		verify(t, src)
		// A compound select in that subquery is not supported at its UNION, before the closing
		// parenthesis, where SQLite finds the subquery too deep.
		src = strings.TrimSuffix(src, ")") + " union select k from u)"
		_, err = stmt.Check(src)
		is.Equal(t, fmt.Sprintf("s4ql: not supported: compound SELECT as a value; run it in a statement of its own first, and give its value as an argument, NULL without a row, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments (at offset %v)", strings.Index(src, "union")), err.Error())
		verify(t, src)
		src = "select * from t where k = " + inner(1000)
		_, err = stmt.Check(src)
		is.Equal(t, fmt.Sprintf("s4ql: not supported: WHERE deeper than SQLite's limit (at offset %v)", len(src)-len("and a = 1)")), err.Error())
		verify(t, src)
		// A comparison of 1,000 levels on the right of an AND makes the AND too deep while SQLite parses,
		// at the token after the comparison, also before an OR.
		for _, after := range []string{"", " or v = 2"} {
			src = "select * from t where v = 1 and k = " + inner(997) + after
			_, err = stmt.Check(src)
			is.Equal(t, fmt.Sprintf("s4ql: not supported: WHERE deeper than SQLite's limit (at offset %v)", len(src)-len(strings.TrimPrefix(after, " "))), err.Error())
			is.Equal(t, "Expression tree is too large (maximum depth 1000)", oracle.Judge(src).Message)
			verify(t, src)
		}
	})

	t.Run("should take an expression as deep as SQLite allows, and not one deeper", func(t *testing.T) {
		// SQLite allows an expression of 1000 levels. A literal, a column, and a parameter are one
		// level, a literal after a sign two, and an operator one more than its deeper operand. A
		// comparison is one level more than its deeper side, and SQLite checks each value of SET on its
		// own.
		for _, c := range []struct {
			name, start, end string
			most             int
			deep             string
			offset           func(src string) int
			// link of the chain, " + 1" for "".
			link string
		}{
			{"in set", "update t set v = 1", "", 999, "expression", func(src string) int { return len(src) - len("+ 1") }, ""},
			{"in set after a negative literal", "update t set v = -1", "", 998, "expression", func(src string) int { return len(src) - len("+ 1") }, ""},
			{"in set after a column", "update t set v = v", "", 999, "expression", func(src string) int { return len(src) - len("+ 1") }, ""},
			{"in set after a parameter", "update t set v = ?", "", 999, "expression", func(src string) int { return len(src) - len("+ 1") }, ""},
			{"in set after a negated column", "update t set v = -v", "", 998, "expression", func(src string) int { return len(src) - len("+ 1") }, ""},
			{"in set after a negated parameter", "update t set v = -?", "", 998, "expression", func(src string) int { return len(src) - len("+ 1") }, ""},
			{"in set with a where", "update t set v = 1", " where v = 1", 999, "expression", func(src string) int { return len(src) - len("+ 1 where v = 1") }, ""},
			{"on the right of a comparison", "select * from t where v = 1", "", 998, "WHERE", func(src string) int { return len(src) }, ""},
			{"on the left of a comparison", "select * from t where 1", " = v", 998, "WHERE", func(src string) int { return len(src) }, ""},
			{"on the left after a negative literal", "delete from t where -1", " = v", 997, "WHERE", func(src string) int { return len(src) }, ""},
			{"after an and", "select * from t where v = 1 and v = 1", "", 997, "WHERE", func(src string) int { return len(src) }, ""},
			// A concatenation is an operator, and a call one level more than its argument.
			{"of concatenations in set", "update t set v = 'a'", "", 999, "expression", func(src string) int { return len(src) - len("|| 'a'") }, " || 'a'"},
			{"of concatenations on the right of a comparison", "select * from t where v = w", "", 998, "WHERE", func(src string) int { return len(src) }, " || ?"},
			{"of concatenations in a call in set", "update t set v = lower(w", ")", 998, "expression", func(src string) int { return len(src) }, " || 'a'"},
			{"of concatenations in a call on the left of a comparison", "select * from t where hex(v", ") = 'x'", 997, "WHERE", func(src string) int { return len(src) }, " || 'a'"},
			// Each value of DO UPDATE SET and its WHERE have the limits of those of an update, and
			// excluded.c is 2 deep, the dot an operator over two names.
			{"in do update", "insert into t values (1) on conflict (k) do update set v = 1", "", 999, "expression", func(src string) int { return len(src) - len("+ 1") }, ""},
			{"in do update after excluded", "insert into t values (1) on conflict (k) do update set v = excluded.v", "", 998, "expression", func(src string) int { return len(src) - len("+ 1") }, ""},
			{"in do update with a where", "insert into t values (1) on conflict (k) do update set v = 1", " where v = 1", 999, "expression", func(src string) int { return len(src) - len("+ 1 where v = 1") }, ""},
			{"in the where of do update", "insert into t values (1) on conflict (k) do update set v = 1 where v = 1", "", 998, "WHERE", func(src string) int { return len(src) }, ""},
			{"after excluded in the where of do update", "insert into t values (1) on conflict (k) do update set v = 1 where v = excluded.v", "", 997, "WHERE", func(src string) int { return len(src) }, ""},
			{"after an and in the where of do update", "insert into t values (1) on conflict (k) do update set v = 1 where excluded.v is null and v = 1", "", 997, "WHERE", func(src string) int { return len(src) }, ""},
			// IN is one level more than the deepest of its operand and its elements, and NOT IN one more,
			// a NOT of IN. SQLite reads a list of one element without a column, randomblob aside, as
			// `x == +element`, so that element counts one level more.
			{"before IN", "select * from t where v", " in (1, 2)", 998, "WHERE", func(src string) int { return len(src) }, ""},
			{"before NOT IN", "select * from t where v", " not in (1, 2)", 997, "WHERE", func(src string) int { return len(src) }, ""},
			{"in an element of IN", "select * from t where v in (1, 1", ")", 998, "WHERE", func(src string) int { return len(src) }, ""},
			{"in the only element of IN", "select * from t where v in (1", ")", 997, "WHERE", func(src string) int { return len(src) }, ""},
			{"in the only element of NOT IN", "select * from t where v not in (1", ")", 996, "WHERE", func(src string) int { return len(src) }, ""},
			{"in the only element of IN, with a column", "select * from t where v in (w", ")", 998, "WHERE", func(src string) int { return len(src) }, ""},
			{"in the only element of IN, with randomblob", "select * from t where v in (hex(randomblob(1", ")))", 996, "WHERE", func(src string) int { return len(src) }, ""},
			{"in the only element of IN, with hex", "select * from t where v in (hex(hex('a'", ")))", 995, "WHERE", func(src string) int { return len(src) }, " || 'a'"},
			{"in IN after an and", "select * from t where v = 1 and v in (1, 1", ")", 997, "WHERE", func(src string) int { return len(src) }, ""},
			{"in IN of the where of do update", "insert into t values (1) on conflict (k) do update set v = 1 where v in (1, 1", ")", 998, "WHERE", func(src string) int { return len(src) }, ""},
			{"in IN of the select list", "select v in (1, 1", ") from t", 998, "expression", func(src string) int { return len(src) - len("from t") }, ""},
			{"in NOT IN of the select list", "select 1 not in (1", ")", 996, "expression", func(src string) int { return len(src) }, ""},
			{"in count(x) of the select list", "select count(1", ") from t", 998, "expression", func(src string) int { return len(src) - len("from t") }, ""},
			{"in min(x) before IS NULL in WHERE", "select k from t where min(1", ") is null", 997, "WHERE", func(src string) int { return len(src) - len("is null") }, ""},
			{"in the only element of IN of the select list, with min", "select 1 in (min(1", ")) from t", 997, "expression", func(src string) int { return len(src) - len("from t") }, ""},
		} {
			link := c.link
			if link == "" {
				link = " + 1"
			}
			chain := func(n int) string {
				return c.start + strings.Repeat(link, n) + c.end
			}
			src := chain(c.most)
			_, err := stmt.Check(src)
			is.NotError(t, err, c.name)
			is.Equal(t, oracle.Parses, oracle.Judge(src).Kind, c.name)
			o, _ := verify(t, src)
			is.Equal(t, supported, o, c.name)

			src = chain(c.most + 1)
			_, err = stmt.Check(src)
			is.Equal(t, fmt.Sprintf("s4ql: not supported: %v deeper than SQLite's limit (at offset %v)", c.deep, c.offset(src)), err.Error(), c.name)
			is.Equal(t, "Expression tree is too large (maximum depth 1000)", oracle.Judge(src).Message, c.name)
			verify(t, src)
		}
		// The deeper operand may be the right one: * binds more tightly than +, so in `1 + 1 * 1 * ...`
		// the + is one level more than the chain of * on its right, which is refused at its end.
		right := func(n int) string {
			return "update t set v = 1 + 1" + strings.Repeat(" * 1", n)
		}
		src := right(998)
		_, err := stmt.Check(src)
		is.NotError(t, err)
		is.Equal(t, oracle.Parses, oracle.Judge(src).Kind)
		o, _ := verify(t, src)
		is.Equal(t, supported, o)
		src = right(999)
		_, err = stmt.Check(src)
		is.Equal(t, fmt.Sprintf("s4ql: not supported: expression deeper than SQLite's limit (at offset %v)", len(src)), err.Error())
		is.Equal(t, "Expression tree is too large (maximum depth 1000)", oracle.Judge(src).Message)
		verify(t, src)
		// A negation is one level more than its operand, here a chain of * in parentheses, which add
		// none, and is refused after the parenthesis.
		negated := func(n int) string {
			return "update t set v = -(1" + strings.Repeat(" * 1", n) + ")"
		}
		src = negated(998)
		_, err = stmt.Check(src)
		is.NotError(t, err)
		is.Equal(t, oracle.Parses, oracle.Judge(src).Kind)
		o, _ = verify(t, src)
		is.Equal(t, supported, o)
		src = negated(999)
		_, err = stmt.Check(src)
		is.Equal(t, fmt.Sprintf("s4ql: not supported: expression deeper than SQLite's limit (at offset %v)", len(src)), err.Error())
		is.Equal(t, "Expression tree is too large (maximum depth 1000)", oracle.Judge(src).Message)
		verify(t, src)

		// In a subquery, SQLite counts the levels of the WHERE of the statement and those of the WHERE
		// of the subquery together, once it has found the tables, as for a subquery of conditions.
		inner := func(n int) string {
			return "select * from t where k = (select k from u where a = 1" + strings.Repeat(" + 1", n) + ")"
		}
		tables := open(t)
		tables.must("create table t (k int primary key, v int) strict, without rowid")
		tables.must("create table u (k int primary key, a int) strict, without rowid")
		src = inner(497)
		_, err = stmt.Check(src)
		is.NotError(t, err)
		is.NotError(t, tables.exec(src))
		o, _ = verify(t, src)
		is.Equal(t, supported, o)
		src = inner(498)
		_, err = stmt.Check(src)
		is.Equal(t, fmt.Sprintf("s4ql: not supported: WHERE deeper than SQLite's limit (at offset %v)", strings.Index(src, "(select")), err.Error())
		is.Equal(t, oracle.Parses, oracle.Judge(src).Kind)
		sqliteError(t, src, tables.exec(src), 1, "Expression tree is too large (maximum depth 1000)")
		verify(t, src)
	})

	t.Run("should count the select list of EXISTS in the height of its select, as SQLite does", func(t *testing.T) {
		// SQLite counts the select list of a subquery in its height, and adds the height of each
		// expression of the subquery to that of the expression that holds it, once it has found the
		// tables: the result column of EXISTS, or the WHERE of the statement.
		ones := func(n int) string {
			return "1" + strings.Repeat(" + 1", n-1)
		}
		tables := open(t)
		tables.must("create table t (k int primary key, v int) strict, without rowid")
		tables.must("create table u (k int primary key, a int) strict, without rowid")
		for _, c := range []struct {
			name string
			src  func(n int) string
			most int
		}{
			{"the select list of EXISTS in the select list", func(n int) string { return "select exists (select " + ones(n) + " from u) from t" }, 499},
			{"the select list of EXISTS without FROM", func(n int) string { return "select exists (select k, " + ones(n) + " from u)" }, 499},
			{"a comparison in the select list of EXISTS", func(n int) string { return "select exists (select k = " + ones(n) + " from u)" }, 498},
			{"the WHERE of EXISTS in the select list", func(n int) string { return "select exists (select * from u where k = " + ones(n) + ")" }, 498},
			{"the select list of EXISTS in the WHERE", func(n int) string { return "select k from t where exists (select " + ones(n) + " from u)" }, 499},
			{"the select list of EXISTS after an AND", func(n int) string { return "delete from t where v = 1 and exists (select " + ones(n) + " from u)" }, 499},
		} {
			src := c.src(c.most)
			_, err := stmt.Check(src)
			is.NotError(t, err, c.name)
			is.NotError(t, tables.exec(src), c.name)
			verify(t, src)

			src = c.src(c.most + 1)
			_, err = stmt.Check(src)
			is.True(t, err != nil && strings.HasPrefix(err.Error(), "s4ql: not supported: ") && strings.Contains(err.Error(), " deeper than SQLite's limit (at offset "), fmt.Sprint(c.name, ": ", err))
			is.Equal(t, oracle.Parses, oracle.Judge(src).Kind, c.name)
			sqliteError(t, src, tables.exec(src), 1, "Expression tree is too large (maximum depth 1000)")
			verify(t, src)
		}
	})

	t.Run("should take 100 parentheses open at once, and not 101, of which SQLite's parser takes either", func(t *testing.T) {
		// Each level holds as many entries of the stack of SQLite's parser as an expression can: an
		// addition and a multiplication that wait for their right operands, a negation, and a
		// parenthesis. In a subquery after an AND, the statement holds more entries of the stack.
		// The parenthesis of a call counts as one, and a concatenation that waits for its right operand,
		// a call, and a parenthesis hold the most of text. The calls are of lower, since the text of hex
		// is twice as long as its argument, which nested 100 times SQLite cannot hold.
		for _, c := range []struct{ start, open, inner, end string }{
			{"update t set v = ", "a + b * -(", "a + 1", ""},
			{"select * from t where v = 1 and k = (select k from u where a = ", "a + b * -(", "a + 1", ")"},
			{"update t set v = ", "a || lower(", "a", ""},
			{"select * from t where v = 1 and k = (select k from u where a = ", "a || (b || lower(", "a", ")"},
		} {
			nested := func(n int) string {
				return c.start + strings.Repeat(c.open, n) + c.inner + strings.Repeat(")", n*strings.Count(c.open, "(")) + c.end
			}
			n := 100 / strings.Count(c.open, "(")
			src := nested(n)
			_, err := stmt.Check(src)
			is.NotError(t, err)
			is.Equal(t, oracle.Parses, oracle.Judge(src).Kind)
			o, _ := verify(t, src)
			is.Equal(t, supported, o)

			src = nested(n + 1)
			_, err = stmt.Check(src)
			is.Equal(t, fmt.Sprintf("s4ql: not supported: parentheses deeper than 100 (at offset %v)", len(c.start)+n*len(c.open)+strings.Index(c.open, "(")), err.Error())
			is.Equal(t, oracle.Parses, oracle.Judge(src).Kind)
			verify(t, src)
		}
		// Parentheses that are closed count no more, however many come one after the other, those of
		// a call too.
		for _, src := range []string{
			"update t set v = (v + 1)" + strings.Repeat(" * (v - 1)", 150) + " where k = (v + 1)" + strings.Repeat(" * (v - 1)", 150),
			"update t set v = lower(w)" + strings.Repeat(" || lower(w)", 150),
		} {
			_, err := stmt.Check(src)
			is.NotError(t, err)
			is.Equal(t, oracle.Parses, oracle.Judge(src).Kind)
			o, _ := verify(t, src)
			is.Equal(t, supported, o)
		}
		// Where SQLite's parser gives up, the pass has refused the text long before.
		src := "update t set v = " + strings.Repeat("(1 + ", 831) + "1" + strings.Repeat(")", 831)
		_, err := stmt.Check(src)
		is.Equal(t, fmt.Sprintf("s4ql: not supported: parentheses deeper than 100 (at offset %v)", len("update t set v = ")+100*len("(1 + ")), err.Error())
		is.Equal(t, "Recursion limit", oracle.Judge(src).Message)
		verify(t, src)
	})

	t.Run("should count the parentheses of a DEFAULT among the 100 that are open at once", func(t *testing.T) {
		// The parenthesis of the DEFAULT is the first of the 100, so 99 calls fit inside it.
		for _, c := range []struct{ typ, open, inner string }{
			{"text", "lower(", "'a'"},
			{"text", "lower(", "'A'"},
		} {
			start := "create table t (k int primary key, v " + c.typ + " default ("
			nested := func(n int) string {
				return start + strings.Repeat(c.open, n) + c.inner + strings.Repeat(")", n) + ")) strict, without rowid"
			}
			src := nested(99)
			_, err := stmt.Check(src)
			is.NotError(t, err)
			o, _ := verify(t, src)
			is.Equal(t, supported, o)

			src = nested(100)
			_, err = stmt.Check(src)
			is.Equal(t, fmt.Sprintf("s4ql: not supported: parentheses deeper than 100 (at offset %v)", len(start)+99*len(c.open)+strings.Index(c.open, "(")), err.Error())
			is.Equal(t, oracle.Parses, oracle.Judge(src).Kind)
			verify(t, src)
		}

		// Parentheses of arithmetic count in the same way.
		const start = "create table t (k int primary key, v int default ("
		nested := func(n int) string {
			return start + strings.Repeat("-(", n) + "1 + 1" + strings.Repeat(")", n) + ")) strict, without rowid"
		}
		src := nested(99)
		_, err := stmt.Check(src)
		is.NotError(t, err)
		o, _ := verify(t, src)
		is.Equal(t, supported, o)
		src = nested(100)
		_, err = stmt.Check(src)
		is.True(t, err != nil)
		is.Equal(t, fmt.Sprintf("s4ql: not supported: parentheses deeper than 100 (at offset %v)", len(start)+99*len("-(")+1), err.Error())
		verify(t, src)
	})

	t.Run("should take a DEFAULT of 10,000 literals, operators, and calls, and not one of 10,001", func(t *testing.T) {
		// A sum of 50 literals is 99 nodes and 50 deep. Ten of them with a + between them are 999 nodes
		// and 59 deep, and ten of those are 9,999 nodes and 68 deep. A negation of all of it is the
		// 10,000th node.
		sum := "(" + strings.Repeat("1 + ", 49) + "1)"
		tens := "(" + strings.Repeat(sum+" + ", 9) + sum + ")"
		sums := strings.Repeat(tens+" + ", 9) + tens
		create := func(expression string) string {
			return "create table t (k int primary key, v int default (" + expression + ")) strict, without rowid"
		}
		for _, expression := range []string{sums, "-(" + sums + ")"} {
			src := create(expression)
			s, err := stmt.Check(src)
			is.NotError(t, err)
			is.Equal(t, strings.Count(expression, "1")+strings.Count(expression, "+")+strings.Count(expression, "-"), len(nodesOf(s.(*stmt.CreateTable).Columns[1].Default.Expression)))
			o, _ := verify(t, src)
			is.Equal(t, supported, o)
		}
		is.Equal(t, stmt.MaxDefaultNodes, strings.Count(sums, "1")+strings.Count(sums, "+")+1)

		for _, expression := range []string{sums + " + 1", "-(" + sums + ") + 1", "-(" + sums + " + 1)"} {
			src := create(expression)
			_, err := stmt.Check(src)
			is.True(t, err != nil, expression[len(expression)-10:])
			is.Equal(t, "s4ql: not supported: DEFAULT of more than 10,000 literals, operators, and calls (at offset 49)", err.Error())
			is.Equal(t, oracle.Parses, oracle.Judge(src).Kind)
			verify(t, src)
		}
	})

	t.Run("should take a DEFAULT as deep as SQLite allows, and not one deeper, which SQLite refuses", func(t *testing.T) {
		create := func(typ, expression string) string {
			return "create table t (k int primary key, v " + typ + " default (" + expression + ")) strict, without rowid"
		}
		// The token after an operand that makes the expression too deep: the closing parenthesis of the
		// DEFAULT.
		closing := func(src string) int { return strings.LastIndex(src, "))") }
		for _, c := range []struct {
			name, typ string
			// expression that SQLite counts n deep.
			expression func(n int) string
			// depth of the tree of the expression that SQLite counts n deep.
			depth func(n int) int
			// at is the offset of the refusal of a text one deeper than SQLite allows.
			at func(src string) int
		}{
			{"a sum, which is one deeper for each +", "int", func(n int) string { return strings.Repeat("1 + ", n-1) + "1" },
				func(n int) int { return n }, func(src string) int { return strings.LastIndex(src, "+") }},
			{"a sum that begins with a negative literal, which is one node and which SQLite counts two deep", "int", func(n int) string { return "-1" + strings.Repeat(" - 1", n-2) },
				func(n int) int { return n - 1 }, func(src string) int { return strings.LastIndex(src, "-") }},
			{"a concatenation", "text", func(n int) string { return strings.Repeat("'a' || ", n-1) + "'a'" },
				func(n int) int { return n }, func(src string) int { return strings.LastIndex(src, "||") }},
			{"a product of reals under a negation", "real", func(n int) string { return "-(" + strings.Repeat("1.5 * ", n-2) + "1.5)" },
				func(n int) int { return n }, closing},
			{"a sum whose right operand is the deep one", "int", func(n int) string { return "2 * (" + strings.Repeat("1 + ", n-2) + "1)" },
				func(n int) int { return n }, closing},
			{"a call of a concatenation", "text", func(n int) string { return "lower(" + strings.Repeat("'a' || ", n-2) + "'a')" },
				func(n int) int { return n }, closing},
		} {
			src := create(c.typ, c.expression(stmt.MaxDefaultDepth))
			s, err := stmt.Check(src)
			is.NotError(t, err, c.name)
			is.Equal(t, c.depth(stmt.MaxDefaultDepth), depthOf(s.(*stmt.CreateTable).Columns[1].Default.Expression), c.name)
			o, _ := verify(t, src)
			is.Equal(t, supported, o, c.name)

			src = create(c.typ, c.expression(stmt.MaxDefaultDepth+1))
			_, err = stmt.Check(src)
			is.True(t, err != nil, c.name)
			is.Equal(t, fmt.Sprintf("s4ql: not supported: expression deeper than SQLite's limit (at offset %v)", c.at(src)), err.Error(), c.name)
			is.Equal(t, "Expression tree is too large (maximum depth 1000)", oracle.Judge(src).Message, c.name)
			verify(t, src)
		}
		// The type of the default is judged after the depth, since SQLite refuses the depth while it
		// parses.
		src := create("text", strings.Repeat("1 + ", stmt.MaxDefaultDepth)+"1")
		_, err := stmt.Check(src)
		is.True(t, err != nil)
		is.Equal(t, fmt.Sprintf("s4ql: not supported: expression deeper than SQLite's limit (at offset %v)", strings.LastIndex(src, "+")), err.Error())
		_, err = stmt.Check(create("text", strings.Repeat("1 + ", stmt.MaxDefaultDepth-1)+"1"))
		is.True(t, err != nil)
		is.Equal(t, "s4ql: not supported: DEFAULT of another type than its column (at offset 50)", err.Error())
	})

	t.Run("should take the receive of goqite's queue with the arithmetic in set", func(t *testing.T) {
		src := "update goqite set timeout = ?, received = received + 1 where queue = ? and id = (select id from goqite where queue = ? and ? >= timeout and received < ? " +
			"order by priority desc, created limit 1) returning id, body, received"
		s, err := stmt.Check(src)
		is.NotError(t, err)
		u := s.(*stmt.Update)
		is.Equal(t, 5, u.Parameters())
		at := strings.Index(src, "received +")
		is.Equal(t, fmt.Sprintf("%#v", ex(eop(stmt.ExprAdd, at, at+len("received + 1"), ec("received", at), ev(stmt.Integer(1), at+len("received + "), at+len("received + 1"))), at, at+len("received + 1"))),
			fmt.Sprintf("%#v", u.Set[1].Value))
		o, _ := verify(t, src)
		is.Equal(t, supported, o)
	})

	t.Run("should answer for a subquery what SQLite does with its errors, its value, and its LIMIT", func(t *testing.T) {
		// What SQLite does with a statement with a subquery, for the engine. In a select, SQLite finds
		// every table first, that of the statement and then those of its subqueries in the order of the
		// text; in an update and a delete it finds the table of a subquery when its walk over WHERE
		// reaches it. A subquery of * of a table of two columns is `row value misused` in a select, and
		// `sub-select returns 2 columns - expected 1` in an update and a delete, but for != with the
		// subquery on the left, after the names of WHERE and before those of RETURNING. A name of a
		// subquery that its table does not have is that of the table of the statement, where that has
		// it. The value of a subquery is computed once, from the rows before the statement, and only when
		// SQLite needs it. Its LIMIT X is LIMIT (X <> 0), so it gives one row for any value that is not
		// 0 and not NULL, and `datatype mismatch` for NULL.
		for _, c := range []struct {
			src  string
			args []stmt.Value
			// want is SQLite's error, or "".
			want string
			// rows that src gives, as [showRows] shows them, and left in t after it.
			rows, left string
			// empty runs src on a table t without rows.
			empty bool
		}{
			{src: "select * from t where nope = (select k from nope2)", want: "no such table: nope2"},
			{src: "select nope from t where k = (select k from nope2)", want: "no such table: nope2"},
			{src: "select * from nope where k = (select k from nope2)", want: "no such table: nope"},
			{src: "select * from t where k = (select k from u) and v = (select k from nope2)", want: "no such table: nope2"},
			{src: "select * from t where k = (select nope from u) and nope2 = 1", want: "no such column: nope"},
			{src: "select * from t where nope2 = 1 and k = (select nope from u)", want: "no such column: nope2"},
			{src: "select * from t where k = (select k from u order by nope)", want: "no such column: nope"},
			{src: "update t set v = 1 where nope = 1 and k = (select k from nope2)", want: "no such column: nope"},
			{src: "update t set v = 1 where k = (select k from nope2) returning nope", want: "no such table: nope2"},
			{src: "update t set nope = 1 where k = (select nope2 from u)", want: "no such column: nope"},
			{src: "delete from t where k = (select nope from u) returning nope2", want: "no such column: nope"},
			{src: "delete from t where k = (select k from nope)", want: "no such table: nope"},
			{src: "select * from t where k = (select * from u)", want: "row value misused"},
			{src: "select * from t where (select * from u) != k", want: "row value misused"},
			{src: "update t set v = 1 where k = (select * from u)", want: "sub-select returns 2 columns - expected 1"},
			{src: "update t set v = 1 where (select * from u) < k", want: "sub-select returns 2 columns - expected 1"},
			{src: "update t set v = 1 where (select * from u) != k", want: "row value misused"},
			{src: "delete from t where k = (select * from u) and nope = 1", want: "no such column: nope"},
			{src: "update t set v = 1 where k = (select * from u) returning nope", want: "sub-select returns 2 columns - expected 1"},
			{src: "select * from t where k = (select * from one)", rows: "integer 2; integer 0; \n"},
			// v is a column of t and not of u, so the subquery gives the v of each row of t.
			{src: "select * from t where v = (select v from u)", rows: "integer 1; integer 0; \ninteger 2; integer 0; \ninteger 3; integer 0; \n"},
			{src: "select * from t where k = (select k from u order by v)", rows: "integer 1; integer 0; \n"},
			{src: "select * from t where k = (select x from u)", rows: "integer 2; integer 0; \n"},
			{src: "select * from t where k = (select x from u order by x desc)", rows: "integer 3; integer 0; \n"},
			{src: "select * from t where k = (select x from u where x = 9)", rows: ""},
			{src: "select * from t where k = (select x from u limit 0)", rows: ""},
			{src: "select * from t where k = (select k from u order by k desc limit ?)", args: []stmt.Value{stmt.Text("x")}, rows: "integer 2; integer 0; \n"},
			{src: "select * from t where k = (select k from u order by k desc limit ?)", args: []stmt.Value{stmt.Integer(-1)}, rows: "integer 2; integer 0; \n"},
			{src: "select * from t where k = (select k from u order by k desc limit ?)", args: []stmt.Value{stmt.Real(1.5)}, rows: "integer 2; integer 0; \n"},
			{src: "select * from t where k = (select k from u order by k desc limit ?)", args: []stmt.Value{stmt.Real(0)}, rows: ""},
			{src: "select * from t where k = (select k from u order by k desc limit ?)", args: []stmt.Value{stmt.Null{}}, want: "datatype mismatch"},
			{src: "select * from t where v = (select k from u limit ?)", args: []stmt.Value{stmt.Null{}}, empty: true, rows: ""},
			{src: "select * from t where k = (select k from u limit ?)", args: []stmt.Value{stmt.Null{}}, empty: true, want: "datatype mismatch"},
			{src: "update t set v = 9 where v = (select v from t order by k limit 1) returning k", rows: "integer 1; \ninteger 2; \ninteger 3; \n",
				left: "integer 1; integer 9; \ninteger 2; integer 9; \ninteger 3; integer 9; \n"},
			{src: "delete from t where k = (select k from t order by k desc limit 1) returning *", rows: "integer 3; integer 0; \n",
				left: "integer 1; integer 0; \ninteger 2; integer 0; \n"},
		} {
			o, _ := verify(t, c.src)
			is.Equal(t, supported, o, c.src)
			d := open(t)
			d.must("create table t (k int primary key, v int) strict, without rowid")
			d.must("create table u (k int primary key, x int) strict, without rowid")
			d.must("create table one (k int primary key) strict, without rowid")
			d.must("insert into u values (1, 2), (2, 3)")
			d.must("insert into one values (2)")
			if !c.empty {
				d.must("insert into t values (1, 0), (2, 0), (3, 0)")
			}
			_, rows, err := d.run(c.src, c.args)
			if c.want != "" {
				var e *sqlite.Error
				is.True(t, errors.As(err, &e), c.src)
				is.Equal(t, c.want, e.Message, c.src)
				continue
			}
			is.NotError(t, err, c.src)
			is.Equal(t, c.rows, showRows(rows), c.src)
			if c.left != "" {
				_, left, err := d.run("select * from t", nil)
				is.NotError(t, err)
				is.Equal(t, c.left, showRows(left), c.src)
			}
		}
	})

	t.Run("should refuse a statement with more than 1000 aggregates before any search among them", func(t *testing.T) {
		repeatList := func(n int, fn func(int) string) string {
			terms := make([]string, n)
			for i := range n {
				terms[i] = fn(i)
			}
			return "select " + strings.Join(terms, ", ") + " from t"
		}
		// 1,000 aggregates succeed (both identical and distinct, including distinct randomblob).
		for _, src := range []string{
			repeatList(1000, func(int) string { return "min(1)" }),
			repeatList(1000, func(i int) string { return fmt.Sprintf("min(%d)", i) }),
			repeatList(1000, func(i int) string { return fmt.Sprintf("min(randomblob(%d))", i+1) }),
		} {
			s, err := stmt.Check(src)
			is.NotError(t, err)
			is.True(t, s != nil)
		}
		// 1,001 aggregates are refused at the 1,001st aggregate, whether identical, distinct,
		// across SELECT and WHERE, inside an IN list, or containing randomblob.
		inTerms := make([]string, 50000)
		for i := range inTerms {
			inTerms[i] = fmt.Sprintf("min(%d)", i)
		}
		for _, c := range []struct {
			name, src, marker string
		}{
			{"1000 in SELECT plus 1 in an aggregate subquery", repeatList(1000, func(int) string { return "min(1)" }) + " where k = (select max(a) from u)", "max(a)"},
			{"1001 identical in SELECT", repeatList(1001, func(int) string { return "min(1)" }), ""},
			{"1001 distinct in SELECT", repeatList(1001, func(i int) string { return fmt.Sprintf("min(%d)", i) }), "min(1000)"},
			{"1000 in SELECT plus 1 in WHERE", repeatList(1000, func(int) string { return "min(1)" }) + " where max(k) = 1", "max(k)"},
			{"1001 randomblob aggregates", repeatList(1001, func(i int) string { return fmt.Sprintf("min(randomblob(%d))", i+1) }), "min(randomblob(1001))"},
			{"50000 distinct aggregates in an IN list", "select 1 in (" + strings.Join(inTerms, ", ") + ") from t", "min(1000)"},
		} {
			_, err := stmt.Check(c.src)
			is.True(t, errors.Is(err, stmt.ErrNotSupported), c.name)
			if c.marker != "" {
				want := fmt.Sprintf("s4ql: not supported: more than 1000 aggregates (at offset %v)", strings.Index(c.src, c.marker))
				is.Equal(t, want, err.Error(), c.name)
			} else {
				is.True(t, strings.Contains(err.Error(), "more than 1000 aggregates"), c.name+": "+err.Error())
			}
		}
	})
}

// BenchmarkCheck checks every statement of the corpus once per iteration.
func BenchmarkCheck(b *testing.B) {
	sqls := corpusSQL()
	n := 0
	for _, sql := range sqls {
		n += len(sql)
	}
	b.SetBytes(int64(n))
	for b.Loop() {
		for _, sql := range sqls {
			_, _ = stmt.Check(sql)
		}
	}
}

// BenchmarkCheck_long checks long texts: a SELECT with many result columns, an INSERT with many rows,
// both not supported, and a supported statement with a long comment.
func BenchmarkCheck_long(b *testing.B) {
	for _, n := range []int{1000, 10000, 100000} {
		for _, c := range []struct{ name, src string }{
			{"columns", "select " + strings.Repeat("*, ", n) + "* from t"},
			{"rows", "insert into t (v) values " + strings.Repeat("(1), ", n) + "(1)"},
			{"comment", "select * from t /* " + strings.Repeat("x", 10*n) + " */"},
		} {
			b.Run(fmt.Sprintf("%v-%v", c.name, n), func(b *testing.B) {
				b.SetBytes(int64(len(c.src)))
				for b.Loop() {
					_, _ = stmt.Check(c.src)
				}
			})
		}
	}
}
