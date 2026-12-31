package stmttest_test

import (
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestHasLike(t *testing.T) {
	for _, test := range []struct {
		src        string
		like, both bool
		word       string
	}{
		{"select k from a where g like '1'", true, true, "like"},
		{"select k from a where k = 1 or g not like '1'", true, true, "like"},
		{"select k from a where k = 1 or g = 1", false, true, "or"},
		{"select k from a where k = 1 and g = 1", false, false, "or"},
		{"select k, g like '1' from a", true, true, "like"},
		{"select 'a' like 'b'", true, true, "like"},
		{"select g like '1', count(*) from a group by g like '1'", true, true, "like"},
		{"select g, count(*) from a group by g having g like '1'", true, true, "like"},
		{"select a.k from a join b on b.k = a.k and b.g like '1'", true, true, "like"},
		{"select k from a where exists (select * from b where g like '1')", true, true, "like"},
		{"update a set g = 1 where g like '1'", true, true, "like"},
		{"delete from a where k = (select max(k) from b where g like '1')", true, true, "like"},
		{"insert into a values (1, 2, 3) on conflict (k) do update set g = 1 where g like '1'", true, true, "like"},
		{"insert into a values (1, 2, 3)", false, false, "or"},
	} {
		t.Run("should tell whether the statement has a LIKE or an OR: "+test.src, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			is.Equal(t, test.like, stmttest.HasLike(s))
			is.Equal(t, test.both, stmttest.HasFilter(s))
			is.Equal(t, test.word, stmttest.FilterWord(s))
		})
	}
}

// likeColumns gives the columns k and s, for every table.
func likeColumns(stmt.Name) []stmttest.TableColumn {
	return []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "s", Type: "TEXT"}}
}

func TestLikeConstants(t *testing.T) {
	for _, test := range []struct {
		src  string
		want []string
	}{
		{"select k from a where g like '1' escape 'a'", []string{"null like ? escape ?"}},
		{"select k from a where g like h escape 'a' and k = 1", []string{"null like null escape ?"}},
		{"select k from a where g like '1' or k = 1", nil},
		{"select k from a where g like '1' order by k limit 0", []string{"null like ?"}},
		{"select a.k from a join b on b.k = a.k and b.g like lower('A') where a.g not like ?", []string{"null like ?", "null like lower(?)"}},
		{"select k from a where k = (select k from b where g like '1')", []string{"null like ?"}},
		{"select k from a where exists (select * from b where g like '1')", []string{"null like ?"}},
		{"select k, exists (select * from b where g like '1') from a", []string{"null like ?"}},
		{"select k, exists (select * from b where g like '1') from a order by k limit 0", nil},
		{"select k from a where exists (select * from b where b.k = a.k and s like '1')", nil},
		{"update a set k = 1 where exists (select * from b where b.k = a.k and s like '1')", nil},
		{"delete from a where exists (select * from b where b.k = a.k and s like '1')", nil},
		{"select k from (select k from a) as x where exists (select * from b where b.k = x.k and s like '1')", nil},
		{"select k from (select k from a) as x where exists (select * from b where b.k = 1 and s like '1')", []string{"null like ?"}},
		{"select k from (select k from a where s like '1') as x where k = 1", []string{"null like ?"}},
		{"select k from (select k from a where s like '1' or k = 1) as x where k = 1", nil},
		{"select k from (select k from a where s like '1') as x order by k limit 0", []string{"null like ?"}},
		{"select k from (select distinct k from a where s like '1') as x order by k limit 0", nil},
		{"select k from (select k from (select distinct k from a where s like '1') as y) as x order by k limit 0", nil},
		{"select k from (select k, h + 1 as n from a where s like '1') as x order by k limit 0", nil},
		{"select x.k from (select y.k, y.c from (select k, 1 as c from a) as y where y.k like '1') as x where x.c = 1 order by x.k limit 0", nil},
		{"select k from (select k from a where s like '1') as x where exists (select * from b where b.k = x.k) order by k limit 0", nil},
		{"select k from (select k from a where s like '1' and exists (select * from b where b.k = a.k)) as x order by k limit 0", []string{"null like ?"}},
		{"select k from a where k = 1 or k = (select k from b where g like '1')", nil},
		{"select k from a where k = 1 or exists (select * from b where g like '1')", nil},
		{"select k from a where k = (select k from b where g like '1') order by k limit 0", nil},
		{"select k from a where k = (select k from b where g like '1' order by k limit 0)", nil},
		{"select k, g like '1' from a", nil},
		{"select g, count(*) from a group by g having g like '1'", nil},
		{"update a set g = 1 where g like '1'", []string{"null like ?"}},
		{"delete from a where g like h", []string{"null like null"}},
		{"insert into a values (1, 2, 3) on conflict (k) do update set g = 1 where g like '1'", []string{"null like ?"}},
		{"select k from a", nil},
	} {
		t.Run("should give the patterns and escapes that s4ql checks whatever the rows are: "+test.src, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			texts, bound := stmttest.LikeConstants(s, []any{"1"}, false, likeColumns)
			is.EqualSlice(t, test.want, texts)
			is.Equal(t, len(texts), len(bound))
		})
	}
}

func TestMergedLikeConstants(t *testing.T) {
	for _, test := range []struct {
		src  string
		want []string
	}{
		{"select k from (select k, h + 1 as n from a where s like '1') as x order by k limit 0", []string{"null like ?"}},
		{"select a.k from a join (select k from b where s like '1') as x on x.k = a.k order by a.k limit 0", []string{"null like ?"}},
		{"select k from (select k from (select k from a where s like '1') as y where k like '2') as x order by k limit 0", []string{"null like ?", "null like ?"}},
		{"select k from (select distinct k from a where s like '1') as x order by k limit 0", nil},
		{"select k from (select k from a where s like '1' union all select k from b) as x order by k limit 0", nil},
		{"select k from (select k from a where s like '1' or k = 1) as x order by k limit 0", nil},
		{"select k from a where s like '1' order by k limit 0", nil},
	} {
		t.Run("should give those of the bodies that s4ql can merge: "+test.src, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			texts, bound := stmttest.MergedLikeConstants(s, nil)
			is.EqualSlice(t, test.want, texts)
			is.Equal(t, len(texts), len(bound))
		})
	}
}

func TestLikeConstants_later(t *testing.T) {
	t.Run("should give those of a subquery in an OR alone", func(t *testing.T) {
		s, err := stmt.Check("select k from a where g like '1' and (k = 1 or h like '2' or exists (select * from b where g like '1' escape 'a')) and k = (select k from b where g like '1')")
		is.NotError(t, err)
		texts, bound := stmttest.LikeConstants(s, nil, true, likeColumns)
		is.EqualSlice(t, []string{"null like ? escape ?"}, texts)
		is.EqualSlice(t, []any{"1", "a"}, bound[0])
	})
}

func TestLikeInOr(t *testing.T) {
	for _, test := range []struct {
		src  string
		want bool
	}{
		{"select k from a where k = 1 or exists (select * from b where g like '1')", true},
		{"delete from a where k = 1 or g like h", true},
		{"delete from a where (k = 1 or k = (select max(k) from b where g like '1')) and exists (select * from b)", true},
		{"select k from a where (k = 1 or g like '1') and g like '1' escape 'a'", true},
		{"select k from a where (k = 1 or g like '1') and g like '1' escape h", false},
		{"update a set g = 1 where (k = 1 or k = 2) and k = (select max(k) from b where g like '1' escape h)", false},
		{"delete from a where k = 1 and g like '1' escape h and (k = 1 or exists (select * from b))", false},
		{"select k from a where k = 1 or exists (select * from b)", false},
		{"select k from a", false},
	} {
		t.Run("should tell whether an error of LIKE can be of an OR alone: "+test.src, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			is.Equal(t, test.want, stmttest.LikeInOr(s))
		})
	}
}

func TestJoinModel_Judge_like(t *testing.T) {
	// The rows of a are (1, 1, 1), (2, 7, 0), (3, null, 2), (4, 1, 3), and those of b (1, 1, 0), (2, 1, 5),
	// (3, null, 6), (4, 3, 7).
	const (
		// The error of LIKE for an escape that is not one character names no operator.
		notOneCharacter = "sqlite: ESCAPE expression must be a single character (code 1)"

		filter = "select k from a where g like '%1' order by k"
		not    = "select k from a where g not like '7' order by k"
		escape = "select k from a where k > 1 and g like 1 escape h + 10 order by k"
		pairs  = "select a.k, b.k from a left join b on b.g = a.g and b.h like '5' order by a.k"
		fails  = "select a.k, b.k from a left join b on b.k = a.h and 'x' like 'x' escape '' order by a.k"
		empty  = "select k from a where k > 100 and g like '1' escape 'ab'"
		either = "select k from a where k > 100 or g like '1' escape 'ab'"
		inside = "select k from a where k = (select k from b where k > 100 and g like '1' escape 'ab')"
		never  = "select k from a where k = (select k from b where g like '1' escape 'ab' order by k limit 0)"
		ties   = "select k, h not like '9' as m from a where g >= 1 order by m"
		listed = "select k, g not like '1' from a order by k"
		groups = "select g, count(*) from a group by g having g like '_' order by g"
	)
	for _, test := range []struct {
		name, src, err string
		rows           []string
		ok             bool
	}{
		{"should take the rows that LIKE lets through", filter, "", []string{"1", "4"}, true},
		{"should report a row that LIKE leaves out", filter, "", []string{"1", "2", "4"}, false},
		{"should report a row that is missing", filter, "", []string{"1"}, false},
		{"should report an error where SQLite gives none", filter, notOneCharacter, nil, false},
		{"should leave NULL out of NOT LIKE", not, "", []string{"1", "4"}, true},
		{"should report NULL let through by NOT LIKE", not, "", []string{"1", "3", "4"}, false},
		{"should take the pairs that LIKE in ON lets match", pairs, "", []string{"1,2", "2,null", "3,null", "4,2"}, true},
		{"should report a row that LIKE in ON leaves out as WHERE does", pairs, "", []string{"1,2", "4,2"}, false},
		{"should take the error of a LIKE between values in ON", fails, notOneCharacter, nil, true},
		{"should take the error of an escape that no row reaches", empty, notOneCharacter, nil, true},
		{"should report no error of an escape that no row reaches", empty, "", nil, false},
		{"should take the error of an escape in an OR where a row reaches it", either, notOneCharacter, nil, true},
		{"should take the error of an escape in a subquery that no row reaches", inside, notOneCharacter, nil, true},
		{"should take no error of an escape in a subquery with LIMIT 0", never, "", nil, true},
		{"should report the error of an escape in a subquery with LIMIT 0", never, notOneCharacter, nil, false},
		{"should break the ties of a LIKE by the primary key on a scan of an index", ties, "", []string{"1,1", "2,1", "4,1"}, true},
		{"should report the ties of a LIKE in the order of the index", ties, "", []string{"1,1", "4,1", "2,1"}, false},
		{"should report the rows of a statement whose LIKE fails", fails, "", []string{"1,null", "2,null", "3,null", "4,null"}, false},
		{"should take the value of a LIKE in the select list", listed, "", []string{"1,0", "2,1", "3,null", "4,0"}, true},
		{"should report another value in the select list", listed, "", []string{"1,0", "2,1", "3,1", "4,0"}, false},
		{"should take the groups that LIKE in HAVING lets through", groups, "", []string{"1,2", "7,1"}, true},
		{"should report the group of NULL let through", groups, "", []string{"null,1", "1,2", "7,1"}, false},
		{"should take the error of a row that reaches the escape", escape, notOneCharacter, nil, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			failure, err := planJoin(t, test.src, nil, joinQuery(t)).Judge(stmttest.JoinOutcome{Rows: test.rows, Err: test.err}, nil)
			is.NotError(t, err)
			is.Equal(t, test.ok, failure == "", failure)
		})
	}

	t.Run("should take the second row of a subquery before the error of its third", func(t *testing.T) {
		query := joinQuery(t, "update b set h = 10 where k = 3")
		for _, order := range []string{"", " order by k desc"} {
			m := planJoin(t, "select k from a where k = (select k from b where h like '%' escape h"+order+")", nil, query)
			failure, err := m.Judge(stmttest.JoinOutcome{Err: stmttest.JoinTwoRows + " (at offset 26)"}, nil)
			is.NotError(t, err)
			is.Equal(t, "", failure)
		}
	})

	t.Run("should take the rows of a subquery by the primary key where an index has its columns", func(t *testing.T) {
		query := joinQuery(t, "update b set g = -1 where k = 3")
		const notOneCharacter = "sqlite: ESCAPE expression must be a single character (code 1)"
		for _, test := range []struct {
			src, err string
			rows     []string
		}{
			{"select k from a where k = (select k from b where g like '%' escape g)", stmttest.JoinTwoRows + " (at offset 26)", nil},
			{"select k from a where k = (select k from b where g like '%' escape g order by k)", stmttest.JoinTwoRows + " (at offset 26)", nil},
			{"select k from a where k = (select k from b where g like '%' escape g and 1 = 1)", stmttest.JoinTwoRows + " (at offset 26)", nil},
			{"select k from a where k = (select k from b where g like '%' escape g or g like '1')", stmttest.JoinTwoRows + " (at offset 26)", nil},
			{"select k from a where k = (select max(k) from b where g like '%' escape g)", notOneCharacter, nil},
			{"select k from a where exists (select k from b where g like '%' escape g order by k limit 1)", "", []string{"1", "2", "3", "4"}},
		} {
			m := planJoin(t, test.src, nil, query)
			failure, err := m.Judge(stmttest.JoinOutcome{Err: test.err, Rows: test.rows}, nil)
			is.NotError(t, err)
			is.Equal(t, "", failure, test.src)
		}
	})

	t.Run("should count what the LIKEs of a statement reach", func(t *testing.T) {
		var kinds []string
		failure, err := planJoin(t, not, nil, joinQuery(t)).Judge(stmttest.JoinOutcome{Rows: []string{"1", "4"}}, func(kind string) { kinds = append(kinds, kind) })
		is.NotError(t, err)
		is.Equal(t, "", failure)
		for _, kind := range []string{"not like", "like in WHERE", "tested value of a column of int", "pattern as a literal: text", "row that not like lets through, in WHERE", "NULL that not like leaves out, in WHERE", "row that not like alone leaves out, in WHERE"} {
			is.True(t, slices.Contains(kinds, kind), kind, strings.Join(kinds, "; "))
		}
	})

	t.Run("should refuse to hold a real outside of LIKE", func(t *testing.T) {
		table := stmttest.JoinTable{Columns: []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "r", Type: "REAL", Nullable: true}}}
		for src, ok := range map[string]bool{
			"select k, r from a where r like '1.5'":             true,
			"select k from a where r = 1.5 and k like '1'":      false,
			"select k from a where k like '1' order by r":       true,
			"select k, r + 1.0 from a where k like '1'":         false,
			"select max(r) from a having max(r) like '1%'":      false,
			"select count(*) from a having max(r) like '1%'":    true,
			"select k from a where r + 1.0 like '2%' and k = 1": false,
		} {
			s, err := stmt.Check(src)
			is.NotError(t, err)
			_, err = stmttest.PlanJoin(s.(*stmt.Select), nil, []stmttest.JoinTable{table}, nil, joinQuery(t))
			is.Equal(t, ok, err == nil, src)
		}
	})
}
