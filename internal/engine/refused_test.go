package engine_test

import (
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/refusaltest"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/sql/token"
)

var refusals = flag.Int("refusals", 4000, "refused statements whose rewrite TestEngine_refusals follows")

// declared is the declared type of a column in the columns of an [answer].
var declared = regexp.MustCompile(`\b(INTEGER|INT|REAL|TEXT|BLOB)(, |$)`)

// followStatement runs the statement that message, of the refusal of c, says to write instead, on SQLite, and on
// the engine through query, unless that is nil. It gives false if the message names none, whether the engine
// refuses that statement in turn, which the message has to say where it does not take the schema, and what differs
// from what SQLite gives for the refused one, or "". With query, a write is on the tables of both after it, as the
// statement of the message makes it, and without, on none.
func followStatement(t testing.TB, o *oracle, query func(src string, args []any) answer, message string, c stmttest.Refused) (named, again bool, failure string) {
	t.Helper()
	rewrite, args, ok := stmttest.FollowStatement(message, c.Src, c.Args)
	if !ok {
		return false, false, ""
	}
	fail := func(who, failure string) (bool, bool, string) {
		return true, false, fmt.Sprintf("the refusal of %q with %#v says to write %q with %#v, for which %v gives %v", c.Src, c.Args, rewrite, args, who, failure)
	}
	// A value has no declared type, and the column that a + stands before has one.
	untyped := func(a answer) answer {
		a.columns = declared.ReplaceAllString(a.columns, "$2")
		return a
	}
	// run src, and give its answer and the table that it writes after it.
	run := func(query func(src string, args []any) answer, src string, args []any) (answer, answer) {
		a := untyped(query(src, args))
		if c.Table == "" {
			return a, answer{}
		}
		return a, query("select * from "+c.Table, nil)
	}
	sqlite := func(src string, args []any) answer { return o.run(t, src, oracleArgs(args)...) }
	// undone runs a statement on SQLite, and takes back what it wrote.
	undone := func(src string, args []any) (answer, answer) {
		changes, _ := o.changes(t)
		is.Equal(t, "", o.run(t, "savepoint refused").err)
		a, table := run(sqlite, src, args)
		is.Equal(t, "", o.run(t, "rollback to refused").err)
		is.Equal(t, "", o.run(t, "release refused").err)
		if a.err == "" {
			o.setChanges(t, changes)
		}
		return a, table
	}
	if c.Table != "" && o.run(t, "pragma query_only").rows[0] == "1" {
		// A write fails in a transaction that only reads, and sets the count of changes, which nothing takes back.
		return true, strings.Contains(message, "; it is refused in turn for "), ""
	}
	want, after := undone(c.Src, c.Args)
	written, table := undone(rewrite, args)
	if want.err != "" {
		// Without an index, which INDEXED BY alone needs, or without a table, whose error names the first one
		// of the text, a rollback took away what the refused statement reads.
		gone := func(what string, answers ...answer) bool {
			return !slices.ContainsFunc(answers, func(a answer) bool { return !strings.Contains(a.err, ": no such "+what+": ") })
		}
		if written.err != want.err && !gone("index", want) && !gone("table", want, written) {
			return fail("SQLite", written.String()+", and for the refused one "+want.String())
		}
		return true, false, ""
	}
	if stmttest.NamesMissingTable(c.Src, written.err) {
		return true, false, ""
	}
	if failure := sameRows(written, want, c.Ordered); failure != "" {
		return fail("SQLite", failure)
	}
	if failure := sameRows(table, after, false); failure != "" {
		return fail("SQLite", "a table of "+failure)
	}
	says := strings.Contains(message, "; it is refused in turn for ")
	if query == nil {
		return true, says, ""
	}
	got, table := run(query, rewrite, args)
	if got.err == "not supported" {
		if _, err := stmt.Check(rewrite); err != nil && !says {
			return fail("the engine", "a refusal that the message does not name: "+got.says)
		}
		if !strings.Contains(got.says, "; ") {
			return fail("the engine", "a refusal without advice: "+got.says)
		}
		return true, true, ""
	}
	if says {
		return fail("the engine", "no refusal, which the message names")
	}
	if c.Table != "" {
		sqlite(rewrite, args)
	}
	if failure := sameRows(got, want, c.Ordered); failure != "" {
		return fail("the engine", failure)
	}
	if failure := sameRows(table, after, false); failure != "" {
		return fail("the engine", "a table of "+failure)
	}
	return true, false, ""
}

// followText runs the statement that the refusal of the text src says to write, if src is a select, with 1 and NULL
// as its arguments, and gives what differs from what SQLite gives for src, or "". A statement that the engine
// refuses can have rows that SQLite chooses, and one that calls a function of the time or of random bytes has others
// for each run, so neither is compared; and an error can depend on the order in which the two read the rows.
func (p *pair) followText(src string) string {
	p.t.Helper()
	_, err := stmt.Check(src)
	refused, ok := errors.AsType[*stmt.NotSupportedError](err)
	if !ok || refused.Rewrite.SQL == "" || refused.Rewrite.Then != "" || varies.MatchString(src) {
		return ""
	}
	var names []string
	var args []any
	for _, t := range token.Tokens(src) {
		text := t.Text(src)
		switch {
		case t.Kind == token.Insert || t.Kind == token.Update || t.Kind == token.Delete || t.Kind == token.Replace:
			return ""
		case t.Kind != token.Variable || slices.Contains(names, text):
			continue
		case text != "?" && text[0] == '?':
			n, err := strconv.Atoi(text[1:])
			if err != nil || n > 100 {
				return ""
			}
			for len(args) < n {
				args = append(args, []any{int64(1), nil}[len(args)%2])
			}
			continue
		case text != "?":
			names = append(names, text)
		}
		args = append(args, []any{int64(1), nil}[len(args)%2])
	}
	c := stmttest.Refused{Src: src, Args: args}
	rewrite, written, ok := stmttest.FollowStatement(refused.Error(), src, args)
	if !ok {
		return fmt.Sprintf("the refusal of %q names a statement that cannot be followed: %v", src, refused)
	}
	query := func(src string, args []any) answer { return p.i.queryValues(src, values(args)) }
	if query(rewrite, written).err != "" || p.o.run(p.t, src, oracleArgs(args)...).err != "" {
		return ""
	}
	_, _, failure := followStatement(p.t, p.o, query, refused.Error(), c)
	return failure
}

// varies matches a call whose value differs from one run of a statement to the next.
var varies = regexp.MustCompile(`(?i)random|date|time|strftime|unixepoch|julianday|current_|changes|rowid`)

// countFollowed counts with count, for each of the refused forms, what the message of the refusal led to.
func countFollowed(forms []string, named, again bool, count func(string)) {
	outcome := "no statement: "
	switch {
	case again:
		outcome = "refused in turn: "
	case named:
		outcome = "followed: "
	}
	for _, form := range forms {
		count("refusals: " + outcome + form)
	}
}

func TestEngine_refusals(t *testing.T) {
	t.Run("should say to write a statement that gives the rows of the refused one", func(t *testing.T) {
		n := *refusals
		if testing.Short() {
			n = min(n, 1000)
		}
		followed, turned, silent := map[string]int{}, map[string]int{}, map[string]int{}
		failures := 0
		for i := 0; i < n; {
			r := rand.New(rand.NewPCG(uint64(i), 2))
			d := newDuo(t, 0, stmttest.RefusedSetup(r)...)
			query := func(src string, args []any) answer { return d.i.queryValues(src, values(args)) }
			for range 100 {
				c := stmttest.DrawRefused(r)
				i++
				got := query(c.Src, c.Args)
				failure := ""
				if got.err != "not supported" {
					failure = fmt.Sprintf("the engine gives %v (%v) for %q, with %v", got, got.says, c.Src, c.Forms)
				} else if named, again, wrong := followStatement(t, d.o, query, got.says, c); wrong != "" {
					failure = wrong
				} else {
					counts := followed
					if again {
						counts = turned
					}
					if !named {
						counts = silent
						if !strings.Contains(got.says, "; ") {
							failure = fmt.Sprintf("the refusal of %q says nothing to do: %v", c.Src, got.says)
						}
					}
					for _, form := range c.Forms {
						counts[form]++
					}
				}
				if failure != "" {
					t.Error(failure)
					if failures++; failures > 20 {
						t.FailNow()
					}
				}
			}
		}
		for _, form := range keysOf(followed, turned, silent) {
			t.Logf("%-28v followed %5d, refused in turn %5d, no statement %5d", form, followed[form], turned[form], silent[form])
		}
	})
}

// keysOf the maps ms, each once, in order.
func keysOf(ms ...map[string]int) []string {
	var keys []string
	for _, m := range ms {
		keys = append(keys, slices.Collect(maps.Keys(m))...)
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

// argumentsOf an example of [stmt.Refusals]: 1 for one that stands as a condition, and else a key of users.
func argumentsOf(src string) []any {
	var args []any
	for _, t := range token.Tokens(src) {
		if t.Kind == token.Variable {
			if strings.HasSuffix(src[:t.Offset], "where ") {
				args = append(args, int64(1))
				continue
			}
			args = append(args, "u1")
		}
	}
	return args
}

func TestEngine_refusalExamples(t *testing.T) {
	setup := slices.Concat(strings.Split(refusaltest.Tables, ";\n"), strings.Split(refusaltest.Rows, ";\n"))
	contents := func(query func(src string) answer) string {
		return fmt.Sprint(query("select * from users"), query("select * from posts"), query("select * from tags"))
	}
	for _, r := range stmt.Refusals {
		if r.Example == "" {
			continue
		}
		t.Run("should refuse the example of "+r.Name+" with advice that runs", func(t *testing.T) {
			d := newDuo(t, 0, setup...)
			args := argumentsOf(r.Example)
			got := d.i.queryValues(r.Example, values(args))
			is.Equal(t, "not supported", got.err)
			what, _, _ := strings.Cut(strings.TrimPrefix(got.says, "s4ql: not supported: "), " (at offset ")
			named := stmt.RefusalOf(what)
			is.True(t, named != nil, got.says)
			is.Equal(t, r.Name, named.Name, got.says)
			is.True(t, strings.Contains(got.says, "; "), got.says)

			refused := newDuo(t, 0, setup...)
			want := refused.o.run(t, r.Example, oracleArgs(args)...)
			if len(r.Write) == 0 {
				rewrite, args, ok := stmttest.FollowStatement(got.says, r.Example, args)
				if !ok {
					return
				}
				is.Equal(t, "", want.err)
				written := d.o.run(t, rewrite, oracleArgs(args)...)
				ordered := strings.Contains(r.Example, " order by ")
				is.Equal(t, "", sameRows(written, want, ordered), got.says)
				if ran := d.i.queryValues(rewrite, values(args)); ran.err == "not supported" {
					is.True(t, strings.Contains(got.says, "refused in turn"), ran.says)
				} else {
					is.Equal(t, "", sameRows(ran, want, ordered), got.says)
				}
				return
			}
			var written answer
			for _, src := range r.Write {
				written = d.i.query(src)
				is.Equal(t, "", written.err, src+": "+written.says)
				is.Equal(t, "", sameRows(written, d.o.run(t, src), strings.Contains(src, " order by ")), src)
			}
			if len(r.Write) == 1 && want.err == "" {
				is.Equal(t, "", sameRows(rowsOf(written), rowsOf(want), strings.Contains(r.Example, " order by ")), r.Example)
				is.Equal(t, contents(func(src string) answer { return refused.o.run(t, src) }), contents(func(src string) answer { return d.i.query(src) }))
			}
		})
	}
}

func TestEngine_dialect(t *testing.T) {
	b, err := os.ReadFile("../../docs/dialect.md")
	is.NotError(t, err)
	setup := slices.Concat(strings.Split(refusaltest.Tables, ";\n"), strings.Split(refusaltest.Rows, ";\n"))
	generated := regexp.MustCompile(`(?s)<!-- (tables|refused: [^>]*) -->.*?<!-- end -->`)
	for section := range strings.SplitSeq(generated.ReplaceAllString(string(b), ""), "\n## ") {
		name, section, _ := strings.Cut(section, "\n")
		t.Run("should give SQLite's answer for what the page of the dialect says is supported under "+name, func(t *testing.T) {
			d := newDuo(t, 0, setup...)
			for _, block := range regexp.MustCompile("(?s)```sql\n(.*?)\n```").FindAllStringSubmatch(section, -1) {
				for src := range strings.SplitSeq(strings.TrimSuffix(block[1], ";"), ";\n") {
					args := givenArguments(t, src)
					got, want := d.i.queryValues(src, values(args)), d.o.run(t, src, oracleArgs(args)...)
					is.Equal(t, "", got.err, src+": "+got.says)
					is.Equal(t, "", sameRows(got, want, strings.Contains(src, "order by")), src)
				}
			}
		})
	}
}

// givenArguments of a statement of the page of the dialect, which a comment before it gives, as "-- with 1, 'a'".
func givenArguments(t testing.TB, src string) []any {
	t.Helper()
	var args []any
	_, given, ok := strings.Cut(src, "-- with ")
	if !ok {
		return nil
	}
	given, _, _ = strings.Cut(given, "\n")
	for value := range strings.SplitSeq(given, ", ") {
		if text, ok := strings.CutPrefix(value, "'"); ok {
			args = append(args, strings.TrimSuffix(text, "'"))
			continue
		}
		n, err := strconv.ParseInt(value, 10, 64)
		is.NotError(t, err, src)
		args = append(args, n)
	}
	return args
}

// rowsOf a, without the names of its columns.
func rowsOf(a answer) answer { return answer{err: a.err, rows: a.rows} }

// rewrites that messages name, of refused statements over the tables of [rewriteSetup].
var rewrites = []struct {
	form, src string
	args      []any
	want      string
	// wantArgs are nil where they are args.
	wantArgs []any
}{
	{form: "BETWEEN", src: "select k from jobs where g between ? and ? + 1", args: []any{int64(1), int64(2)},
		want: "select k from jobs where g >= ? and g <= ? + 1"},
	{form: "BETWEEN", src: "select k from jobs where h * 2 not between 1 and 4 and g = 1",
		want: "select k from jobs where (h * 2 < 1 or h * 2 > 4) and g = 1"},
	{form: "BETWEEN", src: "select k, g between 1 and 2 from jobs",
		want: `select k, case when g >= 1 and g <= 2 then 1 when g < 1 then 0 when g > 2 then 0 end as "g between 1 and 2" from jobs`},
	{form: "BETWEEN", src: "select k from jobs where s collate nocase between 'a' and 'B'",
		want: "select k from jobs where lower(s) >= lower('a') and lower(s) <= lower('B')"},
	{form: "NOT", src: "select k from jobs where not (g = 1 and s = 'a' or h > 1)",
		want: "select k from jobs where ((g <> 1 or s <> 'a') and h <= 1)"},
	{form: "NOT", src: "select k from jobs where not done",
		want: "select k from jobs where done = 0"},
	{form: "NOT", src: "select k, not done as open from jobs",
		want: "select k, done = 0 as open from jobs"},
	{form: "NOT", src: "update jobs set done = not done where g = 1 returning k, done",
		want: "update jobs set done = case when done = 0 then 1 when done <> 0 then 0 end where g = 1 returning k, done"},
	{form: "NOT", src: "select k from jobs where not (g in (1, null) or s like 'a%')",
		want: "select k from jobs where (g not in (1, null) and s not like 'a%')"},
	{form: "NOT", src: "select k from jobs where not (g is null) and not (s is not null)",
		want: "select k from jobs where (g is not null) and (s is null)"},
	{form: "IS", src: "select k from jobs where g is ?", args: []any{int64(1)},
		want: "select k from jobs where g = ? or g is null and ? is null", wantArgs: []any{int64(1), int64(1)}},
	{form: "IS", src: "select k from jobs where g is ?", args: []any{nil},
		want: "select k from jobs where g = ? or g is null and ? is null", wantArgs: []any{nil, nil}},
	{form: "IS", src: "select k from jobs where g is not ?", args: []any{nil},
		want: "select k from jobs where g <> ? or g is null and ? is not null or g is not null and ? is null", wantArgs: []any{nil, nil, nil}},
	{form: "IS", src: "select k from jobs where g is not ?", args: []any{int64(2)},
		want: "select k from jobs where g <> ? or g is null and ? is not null or g is not null and ? is null", wantArgs: []any{int64(2), int64(2), int64(2)}},
	{form: "IS", src: "select k from jobs where g is 1 or s is not 'a'",
		want: "select k from jobs where g = 1 or s <> 'a' or s is null"},
	{form: "IS", src: "select k from jobs where g is not distinct from h",
		want: "select k from jobs where g = h or g is null and h is null"},
	{form: "IS", src: "select k from jobs where g is distinct from 2",
		want: "select k from jobs where g <> 2 or g is null"},
	{form: "IS", src: "select k, g is h as same from jobs",
		want: "select k, case when g = h then 1 when g is null and h is null then 1 else 0 end as same from jobs"},
	{form: "IS", src: "select k from jobs where done is true",
		want: "select k from jobs where done <> 0"},
	{form: "IS", src: "select k from jobs where done is not true",
		want: "select k from jobs where done = 0 or done is null"},
	{form: "IS", src: "select k from jobs where done is false",
		want: "select k from jobs where done = 0"},
	{form: "a test for NULL", src: "select k from jobs where s isnull or lower(s) notnull",
		want: "select k from jobs where s is null or typeof(lower(s)) <> 'null'"},
	{form: "a test for NULL", src: "select k from jobs where g + 1 is null",
		want: "select k from jobs where typeof(g + 1) = 'null'"},
	{form: "a value as a condition", src: "select k from jobs where done and ?", args: []any{int64(1)},
		want: "select k from jobs where done <> 0 and ? <> 0"},
	{form: "a value as a condition", src: "select k from jobs where length(s)",
		want: "select k from jobs where length(s) <> 0"},
	{form: "a value as a condition", src: "select k from jobs where true and done = false",
		want: "select k from jobs where 1 = 1 and done = 0"},
	{form: "a condition as a value", src: "select k, g = 1 and s = 'a' as v from jobs",
		want: "select k, case when g = 1 and s = 'a' then 1 when g <> 1 then 0 when s <> 'a' then 0 end as v from jobs"},
	{form: "a condition as a value", src: "select k, g = 1 or s is null as v from jobs",
		want: "select k, case when g = 1 then 1 when s is null then 1 when g <> 1 and s is not null then 0 end as v from jobs"},
	{form: "a condition as a value", src: "select count(*), sum(g = 1), sum(s is null) from jobs",
		want: `select count(*), sum(case when g = 1 then 1 when g <> 1 then 0 end) as "sum(g = 1)", sum(case when s is null then 1 else 0 end) as "sum(s is null)" from jobs`},
	{form: "a condition as a value", src: "select k, (s = 'a') || 'x' as v from jobs",
		want: "select k, case when s = 'a' then '1' when s <> 'a' then '0' end || 'x' as v from jobs"},
	{form: "a condition as a value", src: "select iif(g = 1 or s = 'b', h, -1) as v from jobs",
		want: "select case when g = 1 then h when s = 'b' then h else -1 end as v from jobs"},
	{form: "a condition as a value", src: "select case when g between 1 and 2 then 'x' when not (h = 1 and done = 1) then 'y' end as v from jobs",
		want: "select case when g >= 1 and g <= 2 then 'x' when h <> 1 then 'y' when done <> 1 then 'y' end as v from jobs"},
	{form: "COLLATE", src: "select k from jobs where s = ? collate nocase", args: []any{"A"},
		want: "select k from jobs where lower(s) = lower(?)"},
	{form: "COLLATE", src: "select k from jobs where s collate rtrim in ('b', 'x')",
		want: "select k from jobs where rtrim(s) in (rtrim('b'), rtrim('x'))"},
	{form: "COLLATE", src: "select k, s from jobs order by s collate nocase desc, k",
		want: "select k, s from (select k, s, lower(s) as key1 from jobs) as sorted order by key1 desc, k"},
	{form: "COLLATE", src: "select k, s from jobs order by s collate nocase, k limit 3 offset 2",
		want: "select k, s from (select k, s, lower(s) as key1, row_number() over (order by lower(s), k) as place from jobs) as page where place > 2 order by key1, k limit 3"},
	{form: "a row", src: "select k from jobs where (g, k) > (?, ?) order by k", args: []any{int64(1), int64(3)},
		want: "select k from jobs where g > ? or g = ? and k > ? order by k", wantArgs: []any{int64(1), int64(1), int64(3)}},
	{form: "a row", src: "select k from jobs where (g, h) = (1, 2) or (g, h, k) <= (1, 1, 5)",
		want: "select k from jobs where g = 1 and h = 2 or g < 1 or g = 1 and (h < 1 or h = 1 and k <= 5)"},
	{form: "a row", src: "select k from jobs where (g, h) <> (?, ?)", args: []any{nil, int64(1)},
		want: "select k from jobs where g <> ? or h <> ?"},
	{form: "ORDER BY of a subquery", src: "select k from jobs order by exists (select 1 from people where p = jobs.k) desc, k",
		want: "select k from (select k, exists (select 1 from people where p = jobs.k) as key1 from jobs) as sorted order by key1 desc, k"},
	{form: "OFFSET", src: "select k, (select count(*) from people where p < jobs.k) as n from jobs order by n desc, k limit 3 offset 1",
		want: "select k, n from (select k, n, row_number() over (order by n desc, k) as place from (select k, (select count(*) from people where p < jobs.k) as n from jobs) as sorted) as page where place > 1 order by n desc, k limit 3"},
	{form: "OFFSET", src: "select k from jobs order by k limit 3 offset 2",
		want: "select k from (select k, row_number() over (order by k) as place from jobs) as page where place > 2 order by k limit 3"},
	{form: "OFFSET", src: "select k, s from jobs where g = ? order by h desc, k limit ? offset ?", args: []any{int64(1), int64(2), int64(1)},
		want: "select k, s from (select k, s, h as key1, row_number() over (order by h desc, k) as place from jobs where g = ?) as page where place > ? order by key1 desc, k limit ?", wantArgs: []any{int64(1), int64(1), int64(2)}},
	{form: "OFFSET", src: "select k from jobs order by k limit ?, ?", args: []any{int64(2), int64(3)},
		want: "select k from (select k, row_number() over (order by k) as place from jobs) as page where place > ? order by k limit ?"},
	{form: "OFFSET", src: "select k from jobs order by k limit -1 offset 4",
		want: "select k from (select k, row_number() over (order by k) as place from jobs) as page where place > 4 order by k"},
	{form: "OFFSET", src: "select g, count(*) as n from jobs group by g order by n desc, g limit 2 offset 1",
		want: "select g, n from (select g, n, row_number() over (order by n desc, g) as place from (select g, count(*) as n from jobs group by g) as sorted) as page where place > 1 order by n desc, g limit 2"},
	{form: "OFFSET", src: "select k as x, h as x from jobs order by k limit 2 offset 1",
		want: "select value1 as x, value2 as x from (select k as value1, h as value2, row_number() over (order by k) as place from jobs) as page where place > 1 order by value1 limit 2"},
	{form: "a term of ORDER BY", src: "select k, s from jobs order by length(s) desc, k",
		want: "select k, s from (select k, s, length(s) as key1 from jobs) as sorted order by key1 desc, k"},
	{form: "a term of ORDER BY", src: "select k from jobs order by g asc nulls last, k",
		want: "select k from (select k, g as key1, g is null as key2 from jobs) as sorted order by key2 asc, key1 asc, k"},
	{form: "a term of ORDER BY", src: "select k from jobs order by g desc nulls last, k",
		want: "select k from jobs order by g desc, k"},
	{form: "a term of ORDER BY", src: "select g as x, k from jobs order by x desc nulls first, k limit 4",
		want: "select x, k from (select g as x, k, g is null as key1 from jobs) as sorted order by key1 desc, x desc, k limit 4"},
	{form: "a join", src: "select j.k, p.name from jobs j, people p where p.k = j.k and p.p > 1",
		want: "select j.k, p.name from jobs as j join people as p on p.k = j.k where p.p > 1"},
	{form: "a join", src: "select k, name from jobs join people using (k) where k > 1",
		want: "select jobs.k, name from jobs join people on jobs.k = people.k where jobs.k > 1"},
	{form: "a join", src: "select k, name from jobs left join people using (k)",
		want: "select jobs.k, name from jobs left join people on jobs.k = people.k"},
	{form: "a join", src: "select p.p, j.s from people as p right join jobs as j on p.k = j.k",
		want: "select p.p, j.s from jobs as j left join people as p on p.k = j.k"},
	{form: "a join", src: "select jobs.k, p from jobs left join people where jobs.k = people.k",
		want: "select jobs.k, p from jobs join people on jobs.k = people.k"},
	{form: "a join", src: "select jobs.g as k, name from jobs join people using (k) order by k, p",
		want: "select jobs.g as k, name from jobs join people on jobs.k = people.k order by k, p"},
	{form: "a term of ORDER BY", src: "select k, coalesce(g, ?) as x from jobs order by coalesce(g, ?), k limit 5", args: []any{int64(0), int64(9)},
		want: "select k, x from (select k, coalesce(g, ?) as x, coalesce(g, ?) as key1 from jobs) as sorted order by key1, k limit 5"},
	{form: "a term of ORDER BY", src: "select k, coalesce(g, :x) as x from jobs order by coalesce(g, :x), k limit 5", args: []any{int64(9)},
		want: "select k, x from (select k, coalesce(g, ?) as x from jobs) as sorted order by x, k limit 5"},
	{form: "IS", src: "select k from jobs where h is not distinct from true or h is (false)",
		want: "select k from jobs where h <> 0 or h = 0"},
	{form: "IS", src: "select k from jobs where h is distinct from true",
		want: "select k from jobs where h = 0 or h is null"},
	{form: "IS", src: "select k from jobs as j where g is 1 and not exists (select 1 from people as p where p.k = j.g)",
		want: "select k from jobs as j where g = 1 and not exists (select 1 from people as p where k = j.g)"},
	{form: "NOT", src: "select k from jobs where not (g = 1 or exists (select 1 from people where p = ?))", args: []any{int64(1)},
		want: "select k from jobs where (g <> 1 and not exists (select 1 from people where p = ?))"},
	{form: "FILTER", src: "select count(*) filter (where g = 1 or s = 'a') as n, sum(h) filter (where done = 1) as h from jobs",
		want: "select count(case when g = 1 then 1 when s = 'a' then 1 end) as n, sum(case when done = 1 then h end) as h from jobs"},
	{form: "OR IGNORE and REPLACE", src: "insert or ignore into jobs (k, h, s) values (1, 1, 'z'), (90, 2, 'y') returning k",
		want: "insert into jobs (k, h, s) values (1, 1, 'z'), (90, 2, 'y') on conflict do nothing returning k"},
	{form: "OR IGNORE and REPLACE", src: `insert or replace into people (p, k, name, "order") values (?, 7, 'z', null)`, args: []any{int64(2)},
		want: `insert into people (p, k, name, "order") values (?, 7, 'z', null) on conflict (p) do update set k = excluded.k, name = excluded.name, "order" = excluded."order"`},
	{form: "OR IGNORE and REPLACE", src: "replace into jobs (k, h) values (91, 1)",
		want: "insert into jobs (k, h) values (91, 1) on conflict (k) do update set g = excluded.g, h = excluded.h, s = excluded.s, r = excluded.r, done = excluded.done"},
	{form: "an UPDATE and a DELETE", src: "update jobs as j set g = j.h + 1 where j.k in (select o.k from people as o where o.name = 'a')",
		want: "update jobs set g = h + 1 where k in (select k from people as o where name = 'a')"},
	{form: "an UPDATE and a DELETE", src: "delete from jobs where jobs.g = 1 and k between 2 and 9 returning jobs.k",
		want: "delete from jobs where g = 1 and k >= 2 and k <= 9 returning k"},
	{form: "an UPDATE and a DELETE", src: "update jobs set (g, s) = (h, ?) where k = ?", args: []any{"q", int64(2)},
		want: "update jobs set g = h, s = ? where k = ?"},
	{form: "names in other quotes", src: "select `k` as 'key', [s] name from main.jobs indexed by jobs_g where g = 0x1",
		want: `select k as "key", s as name from jobs where g = 1`},
	{form: "parameters with names and numbers", src: "select k from jobs where g = :g or h = :h or k = :g", args: []any{int64(1), int64(2)},
		want: "select k from jobs where g = ? or h = ? or k = ?", wantArgs: []any{int64(1), int64(2), int64(1)}},
	{form: "parameters with names and numbers", src: "select k from jobs where g = ?2 and h >= ?1", args: []any{int64(1), int64(2)},
		want: "select k from jobs where g = ? and h >= ?", wantArgs: []any{int64(2), int64(1)}},
	{form: "parameters with names and numbers", src: "select k from jobs where g between ?2 and ?1", args: []any{int64(3), int64(1)},
		want: "select k from jobs where g >= ? and g <= ?", wantArgs: []any{int64(1), int64(3)}},
	{form: "LIKE", src: "select k from jobs where like('a%', s)",
		want: "select k from jobs where s like 'a%'"},
	{form: "LIKE", src: "select k from jobs where not s like '%b'",
		want: "select k from jobs where s not like '%b'"},
	{form: "an empty IN", src: "select k from jobs where g in ()",
		want: "select k from jobs where 1 = 0"},
	{form: "an empty IN", src: "select k from jobs where g not in () and k < 3",
		want: "select k from jobs where 1 = 1 and k < 3"},
}

// rewriteSetup makes tables with rows that tell a rewrite from a near one: NULL, texts that differ in case and in
// a space at the end, and rows without a partner.
var rewriteSetup = []string{
	"create table jobs (k int primary key, g int, h int not null, s text, r real, done int) strict, without rowid",
	"create table people (p int primary key, k int, name text, \"order\" int) strict, without rowid",
	"create index jobs_g on jobs (g)",
	"create index people_k on people (k)",
	"insert into jobs values (1, 1, 1, 'a', 1.5, 1), (2, 1, 2, 'A', null, 0), (3, 2, 3, 'b ', -2.0, 1), (4, 3, 1, 'Bb', 0.0, null), (5, null, 5, null, 1.5, 1), (6, 2, 2, '', null, 0), (7, null, 0, 'b', 2.5, null)",
	"insert into people values (1, 1, 'a', 1), (2, 3, 'A', null), (3, 3, null, 2), (4, null, 'b', 0), (5, 9, 'c', 1)",
}

func TestEngine_respelled(t *testing.T) {
	for _, tc := range rewrites {
		t.Run("should name a statement that gives the rows of the refused one, for "+tc.form, func(t *testing.T) {
			d := newDuo(t, 0, rewriteSetup...)
			query := func(src string, args []any) answer { return d.i.queryValues(src, values(args)) }
			got := query(tc.src, tc.args)
			is.Equal(t, "not supported", got.err, tc.src)
			rewrite, args, ok := stmttest.FollowStatement(got.says, tc.src, tc.args)
			is.True(t, ok, got.says)
			is.Equal(t, tc.want, rewrite)
			want := tc.wantArgs
			if want == nil {
				want = tc.args
			}
			is.Equal(t, fmt.Sprintf("%#v", want), fmt.Sprintf("%#v", args), tc.src)

			c := stmttest.Refused{Src: tc.src, Args: tc.args, Ordered: strings.Contains(tc.src, " order by ")}
			if !strings.HasPrefix(tc.src, "select ") {
				c.Table = "jobs"
				if strings.Contains(tc.src, "into people") {
					c.Table = "people"
				}
			}
			_, again, failure := followStatement(t, d.o, query, got.says, c)
			is.Equal(t, "", failure)
			is.True(t, !again, got.says)
		})
	}
}

func TestEngine_refusedEvent(t *testing.T) {
	t.Run("should log the form that is not supported, and no literal of the statement but in its text", func(t *testing.T) {
		h := &events{}
		sr := tracetest.NewSpanRecorder()
		i := newInstance(t, engine.Options{Logger: slog.New(h), Tracer: sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr)).Tracer("test")})
		is.Equal(t, "", i.exec("create table jobs (k int primary key, s text) strict, without rowid").err)
		for _, c := range []struct{ src, form, rewrite, message string }{
			{"select k from jobs where s between 'secret' and 'secrets'", "BETWEEN", "true", "s4ql: not supported: BETWEEN (at offset 25)"},
			{"select k from jobs where randomblob(0) = x'5ec4e7'", "length of randomblob below 1", "false", "s4ql: not supported: length of randomblob below 1 (at offset 36)"},
			{"update jobs set k = 'secret'", "… for …", "false", "s4ql: not supported: a string literal for the column jobs.k of type INT"},
			{"select k from jobs", "", "", ""},
		} {
			got := i.query(c.src)
			is.Equal(t, c.message != "", got.err == "not supported", c.src)
			is.Equal(t, c.rewrite == "true", strings.Contains(got.says, "\n"), c.src)
			e, _ := h.last(t)
			is.Equal(t, c.form, e[engine.AttrRefused], c.src)
			is.Equal(t, c.rewrite, e[engine.AttrRefusedRewrite], c.src)
			is.Equal(t, c.message, e[engine.AttrError], c.src)
			ended := sr.Ended()
			attrs := map[string]string{}
			for _, a := range ended[len(ended)-1].Attributes() {
				attrs[string(a.Key)] = a.Value.String()
			}
			is.Equal(t, c.form, attrs[engine.AttrRefused], c.src)
			is.Equal(t, c.rewrite, attrs[engine.AttrRefusedRewrite], c.src)
			is.Equal(t, 0, len(ended[len(ended)-1].Events()), c.src)
			is.True(t, !strings.Contains(fmt.Sprint(attrs), "secret"), c.src)
		}
	})
}
