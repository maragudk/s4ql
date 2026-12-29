package stmt_test

import (
	"cmp"
	"errors"
	"reflect"
	"strings"
	"testing"

	"maragu.dev/is"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/token"
	"maragu.dev/s4ql/internal/sqlite"
)

// insertSelects are inserts of the rows of a select that s4ql supports, with the number of their parameters.
var insertSelects = []struct {
	src        string
	parameters int
}{
	{"insert into t (v) select 1", 0},
	{"insert into t (v) select null", 0},
	{"insert into t select * from u where v = 1", 0},
	{"insert into t (v) select 1 returning *", 0},
	{"insert into t select * from u where true on conflict (k) do nothing", 0},
	{"INSERT INTO t (v) SELECT k + ? FROM u WHERE TRUE ON CONFLICT (v) DO UPDATE SET w = excluded.v + ? RETURNING v, ?;", 3},
	{"insert into t (v) select u.k from u join w on w.k = u.v and w.v = ? where true on conflict do nothing", 1},
	{"insert into t (v) select u.k from u left join w on w.k = u.v where u.v = ? order by u.k limit ?", 2},
	{"insert into t (v) select u.k from u join w on w.k = u.v on conflict do nothing", 0},
	{"insert into t (v, w) select v, count(*) from u group by v having count(*) > ? on conflict (v) do update set w = excluded.w", 1},
	{"insert into t (v) select count(*) from u returning v", 0},
	{"insert into t (v) select count(*) from u where true on conflict do nothing", 0},
	{"insert into t (v) select distinct v from u order by v limit 3 on conflict do nothing", 0},
	{"insert into t (v) select k from u union all select v from u where true on conflict (v) do nothing", 0},
	{"insert into t (v) select k from u where true union select v from u where v > ? order by 1 limit ? returning v", 2},
	{"insert into t (v) select k from (select k from u) where true on conflict do nothing", 0},
	{"with c as (select k from u where v = ?) insert into t (v) select k + ? from c returning v + ?", 3},
	{"insert into t (v) with c as (select k from u where v = ?) select k + ? from c", 2},
	{"with c as (select k from u) insert into t (v) with c as (select v from u) select * from c", 0},
	{"with c as (select k from u), d as (select ? as a) insert into t (v) with e as (select * from c where k > ?) select * from e where k < ?", 3},
	{"with t as (select k from u) insert into t (v) select k from t", 0},
	{"insert into t (v) select row_number() over (order by k) from u", 0},
	{"insert into t (v) select (select v from w where w.k = u.k) from u where exists (select 1 from w where w.k = u.v)", 0},
	{"insert into t (v) select v from t where v in (select k from u)", 0},
	{"insert into t select randomblob(16) from u", 0},
	{"with a as (select * from b), b as (select * from a) insert into t (v) select * from a", 0},
	{"with a as (select ?), a as (select ?) insert into t (v) select * from a returning v", 2},
	{"insert into t (v) select 1 order by 1 union select ? returning ?", 2},
	{"insert into t (v) with a as (select 1), a as (select 2) select * from a", 0},
}

func TestCheck_insertSelect(t *testing.T) {
	for _, c := range insertSelects {
		t.Run("should read the select of "+c.src, func(t *testing.T) {
			s, err := stmt.Check(c.src)
			is.NotError(t, err)
			insert := s.(*stmt.Insert)
			is.True(t, insert.Select != nil && insert.Values == nil && insert.Rows() == nil)
			is.Equal(t, c.parameters, insert.Parameters())
			o, _ := verify(t, c.src)
			is.Equal(t, supported, o)
		})
	}

	t.Run("should give SQLite's error for its select that comes before the table", func(t *testing.T) {
		for _, c := range []struct{ src, err string }{
			{"insert into nope select 1 limit 1 union all select 2", "LIMIT clause should come after UNION ALL not before"},
			{"with a as (select 1), A as (select 2) insert into nope select 1", "duplicate WITH table name: A"},
			{"with a as (select 1), a as (select 2 limit 1 union select 3) insert into nope select 1", "LIMIT clause should come after UNION not before"},
		} {
			s, err := stmt.Check(c.src)
			is.NotError(t, err, c.src)
			is.Equal(t, c.err, s.(*stmt.Insert).RowsError().Message, c.src)
			verify(t, c.src)
		}
		s, err := stmt.Check("with a as (select * from b), b as (select * from a) insert into t (v) select * from a")
		is.NotError(t, err)
		is.True(t, s.(*stmt.Insert).RowsError() == nil)
		is.Equal(t, "circular reference: a", s.(*stmt.Insert).Select.WithError().Message)
	})

	t.Run("should give SQLite's error where ON CONFLICT is read as the ON of a join", func(t *testing.T) {
		for _, c := range []struct{ src, err string }{
			{"insert into t select * from u on conflict do nothing", `near "do": syntax error`},
			{"insert into t select * from u on conflict (a, b) do nothing", `near "do": syntax error`},
			{"with c as (select 1) insert into t select * from (select * from c) as d on conflict do nothing", `near "do": syntax error`},
			{"select * from u on conflict do nothing", `near "do": syntax error`},
			{"insert into t select * from u on a do nothing", `near "do": syntax error`},
			{"insert into t values (1) on conflict nothing do", `near "nothing": syntax error`},
		} {
			_, err := stmt.Check(c.src)
			is.True(t, err != nil, c.src)
			is.Equal(t, c.err, err.Error())
			verify(t, c.src)
		}
	})

	t.Run("should name a value by its text up to the token after the select, as SQLite does", func(t *testing.T) {
		for _, c := range []struct{ src, alone, name string }{
			{"insert into t select randomblob(5)---andomblob(5) from t", "select randomblob(5)---andomblob(5) from t", "randomblob(5)---andomblob(5) from t"},
			{"insert into t select 1 -- one", "select 1 -- one", "1 -- one"},
			{"insert into t select 1 -- one\n ", "select 1 -- one\n ", "1 -- one"},
			{"insert into t select 1 /* one", "select 1 /* one", "1 /* one"},
			{"insert into t select 1 /* one */ ; -- two", "select 1 /* one */ ; -- two", "1 /* one */"},
			{"insert into t select 2, 1 /* one */ -- two\n on conflict do nothing -- three", "select 2, 1 /* one */ -- two\n;", "1 /* one */ -- two"},
			{"insert into t select 1 /* one */ returning * /* two */", "select 1 /* one */;", "1 /* one */"},
			{"insert into t select 1 as a /* one */", "select 1 as a /* one */", "a"},
			{"insert into t select 1 from u /* one */", "select 1 from (select 2) /* one */", "1"},
			{"with u as (select 1) insert into t select 1 /* one */ from u /* two */", "with u as (select 1) select 1 /* one */ from u /* two */", "1 /* one */"},
		} {
			names, _, err := open(t).run(c.alone, nil)
			is.NotError(t, err, c.alone)
			is.Equal(t, c.name, names[len(names)-1], c.alone)
			s, err := stmt.Check(c.src)
			is.NotError(t, err, c.src)
			results := s.(*stmt.Insert).Select.Results
			last := results[len(results)-1]
			is.Equal(t, c.name, cmp.Or(last.Text, last.Alias.Value), c.src)
			verify(t, c.src)
		}
		verify(t, "insert into t select 2 union select 1 /* one */ returning *")
	})

	t.Run("should refuse what no select of an insert can be", func(t *testing.T) {
		for _, c := range []struct{ src, err string }{
			{"insert into t (v) select k from (select k from u where true) where true", "TRUE or FALSE (at offset 55)"},
			{"insert into t (v) select k from u where false", "TRUE or FALSE (at offset 40)"},
			{"insert into t (v) select k from u where true and k = 1", "TRUE or FALSE (at offset 40)"},
			{"insert into t (v) values (1), (2) union select 3", "VALUES in a compound SELECT (at offset 34)"},
			{"insert into t (v) select 1 union values (3)", "VALUES in a compound SELECT (at offset 33)"},
			{"with c as (select 1) insert into t (v) values (1)", "WITH clause (at offset 0)"},
			{"insert into t (v) select count(*) on conflict do nothing", "aggregate without FROM (at offset 34)"},
			{"insert or ignore into t (v) select k from u", "INSERT OR IGNORE (at offset 7)"},
			{"insert into t (v) select k from u where k = :a and v = ?", "parameters of two kinds, :a and ? (at offset 55)"},
			{"with a as (select :b, ?), a as (select 2) insert into t (v) select * from a", "parameters of two kinds, :b and ? (at offset 22)"},
		} {
			_, err := stmt.Check(c.src)
			is.True(t, err != nil, c.src)
			is.Equal(t, "s4ql: not supported: "+c.err, err.Error())
			verify(t, c.src)
		}
	})
}

// checkInsertSelect is [checkMeaning] of an insert of the rows of a select. The select is the one that the text
// holds: the rest of the text blanked out, it is a statement that means the same alone. SQLite gives one answer to
// the text and to its canonical text, as [checkBodies] says, and an error that comes before the table is SQLite's.
func checkInsertSelect(t testing.TB, open func(testing.TB) *db, src string, s *stmt.Insert) {
	t.Helper()
	if e := s.RowsError(); e != nil {
		var got *sqlite.Error
		if err := open(t).exec(src); !errors.As(err, &got) || got.Message != e.Message || got.Offset != e.Offset || int(got.Code) != e.Code {
			t.Fatalf("%q: gives %v, SQLite gives %v", src, e, err)
		}
		return
	}
	checkPositions(t, src, s)
	if text, always, ok := selectAlone(src, s); ok {
		alone, err := stmt.Check(text)
		is.NotError(t, err, src, text)
		got, want := *alone.(*stmt.Select), *s.Select
		if want.WithError() == nil {
			is.Equal(t, strings.ReplaceAll(canonical(&got), " where true", ""), strings.ReplaceAll(canonical(&want), " where true", ""), src)
		}
		if got.Span = want.Span; !always && !want.AliasedGroups() && !reflect.DeepEqual(got, want) {
			t.Fatalf("%q: the select is %+v, and alone it is %+v", src, want, got)
		}
		checkMeaning(t, text, alone)
	}
	if s.Select.WithError() != nil {
		d := open(t)
		d.must(createFor(s.Table.Value, "s4ql c"))
		var got *sqlite.Error
		if err := d.exec(src); s.Columns == nil && (!errors.As(err, &got) || got.Message != s.Select.WithError().Message) {
			t.Fatalf("%q: gives %v, SQLite gives %v", src, s.Select.WithError(), err)
		}
		return
	}
	checkBodies(t, open, src, s, s.Select)
}

// selectAlone is the text src of the insert s with spaces for all but its select, the WITH before it or before the
// INSERT, and WHERE TRUE, of which it reports whether there is one, or false for a text with a WITH in both places.
// The comments between the select and the token after it stay, since SQLite names a last value without an alias by
// the text up to that token.
func selectAlone(src string, s *stmt.Insert) (text string, always, ok bool) {
	b := []byte(src)
	blank := func(from, to int) {
		for i := from; i < to; i++ {
			b[i] = ' '
		}
	}
	end := len(b)
	for _, tk := range token.Tokens(src[s.Select.Span.End:]) {
		if tk.Kind != token.Space && tk.Kind != token.Comment {
			end = s.Select.Span.End + tk.Offset
			break
		}
	}
	blank(end, len(b))
	depth, inserted, last := 0, -1, token.Token{}
	withs := 0
	for _, tk := range token.Tokens(src[:s.Select.Span.End]) {
		switch tk.Kind {
		case token.Space, token.Comment:
			continue
		case token.LP:
			depth++
		case token.RP:
			depth--
		case token.Insert:
			inserted = tk.Offset
		case token.With:
			if depth == 0 {
				withs++
			}
		}
		if inserted >= 0 && depth == 0 && tk.Offset > s.Table.Offset && (tk.Kind == token.With || tk.Kind == token.Select) {
			blank(inserted, tk.Offset)
			inserted = -1
		}
		if depth == 0 && strings.EqualFold(tk.Text(src), "true") && last.Kind == token.Where {
			always = true
			blank(last.Offset, tk.Offset+len(tk.Text(src)))
		}
		last = tk
	}
	return string(b), always, withs < 2
}
