package stmttest_test

import (
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// notOneCharacter is the error of LIKE for an escape that is not one character, as the SQLite of these
// tests writes it. It names no operator.
const notOneCharacter = "sqlite: ESCAPE expression must be a single character (code 1)"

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

func TestJoinModel_Judge_like(t *testing.T) {
	// The rows of a are (1, 1, 1), (2, 7, 0), (3, null, 2), (4, 1, 3), and those of b (1, 1, 0), (2, 1, 5),
	// (3, null, 6), (4, 3, 7).
	const (
		filter = "select k from a where g like '%1' order by k"
		not    = "select k from a where g not like '7' order by k"
		escape = "select k from a where k > 1 and g like 1 escape case_h order by k"
		pairs  = "select a.k, b.k from a left join b on b.g = a.g and b.h like '5' order by a.k"
		fails  = "select a.k, b.k from a left join b on b.k = a.h and 'x' like 'x' escape '' order by a.k"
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
		{"should take the error of a LIKE between values in ON where the first pair reaches it", fails, notOneCharacter, nil, true},
		{"should report the rows of a statement whose LIKE fails", fails, "", []string{"1,null", "2,null", "3,null", "4,null"}, false},
		{"should take the value of a LIKE in the select list", listed, "", []string{"1,0", "2,1", "3,null", "4,0"}, true},
		{"should report another value in the select list", listed, "", []string{"1,0", "2,1", "3,1", "4,0"}, false},
		{"should take the groups that LIKE in HAVING lets through", groups, "", []string{"1,2", "7,1"}, true},
		{"should report the group of NULL let through", groups, "", []string{"null,1", "1,2", "7,1"}, false},
		{"should take the error of a row that reaches the escape", strings.Replace(escape, "case_h", "h || h", 1), notOneCharacter, nil, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			failure, err := planJoin(t, test.src, nil, joinQuery(t)).Judge(stmttest.JoinOutcome{Rows: test.rows, Err: test.err}, nil)
			is.NotError(t, err)
			is.Equal(t, test.ok, failure == "", failure)
		})
	}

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
			"select k from a where k like '1' order by r":       false,
			"select k, r + 1.0 from a where k like '1'":         false,
			"select max(r) from a having max(r) like '1%'":      false,
			"select count(*) from a having max(r) like '1%'":    true,
			"select k from a where r + 1.0 like '2%' and k = 1": false,
		} {
			s, err := stmt.Check(src)
			is.NotError(t, err)
			_, err = stmttest.PlanJoin(s.(*stmt.Select), nil, table, stmttest.JoinTable{}, nil, joinQuery(t))
			is.Equal(t, ok, err == nil, src)
		}
	})
}
