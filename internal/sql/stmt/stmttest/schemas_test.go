package stmttest_test

import (
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestReadsSchema(t *testing.T) {
	for src, want := range map[string]bool{
		"select name from sqlite_master":                                       true,
		`select name from "SQLITE_Master" m`:                                   true,
		"select 1 from t where a in (select name from sqlite_master)":          true,
		"delete from t where a = (select count(*) from sqlite_master)":         true,
		"with x as (select name from sqlite_master) select name from x":        true,
		"select a from t left join sqlite_master m on m.name = t.a":            true,
		"select a from t union select name from sqlite_master":                 true,
		"select 'sqlite_master' from t":                                        false,
		"select sqlite_master.a from t sqlite_master":                          false,
		"select name from sqlite_schema":                                       false,
		"select name from":                                                     false,
		"create table sqlite_master (a int primary key) strict, without rowid": false,
		"": false,
	} {
		is.Equal(t, want, stmttest.ReadsSchema(src), src)
	}
}

func TestChangesSchema(t *testing.T) {
	for src, want := range map[string]bool{
		"create table t (a int primary key) strict, without rowid": true,
		"create table if not exists t (a int)":                     true,
		"create unique index i on t (a)":                           true,
		"drop table t":                                             true,
		"drop index if exists i":                                   true,
		"alter table t add column b int":                           true,
		"insert into t values (1); drop table t":                   true,
		"insert into t values (1)":                                 false,
		"select name from sqlite_master":                           false,
		"pragma table_list":                                        false,
		"create":                                                   false,
		"":                                                         false,
	} {
		is.Equal(t, want, stmttest.ChangesSchema(src), src)
	}
}

func TestCountSchema(t *testing.T) {
	for _, test := range []struct {
		src  string
		rows int
		want string
	}{
		{"select name from sqlite_master", 1, "select"},
		{"select name from sqlite_master", 0, "select, without a row"},
		{"select name from sqlite_master order by name", 2, "ORDER BY"},
		{"select count(*) from sqlite_master", 1, "aggregate"},
		{"select tbl_name, count(*) from sqlite_master group by tbl_name", 1, "GROUP BY"},
		{"select exists (select 1 from sqlite_master)", 1, "EXISTS alone"},
		{"select a.name from sqlite_master a left join sqlite_master b on b.name = a.name", 1, "left join with itself"},
		{"select name as sql from sqlite_master order by sql", 1, "ORDER BY of an alias that is the name of a column that is not kept"},
		{"select name from sqlite_master m where exists (select 1 from names m where m.name = 't')", 1, "EXISTS of a table with the alias of the table"},
		{"with sqlite_master as (select 1 as a) select a from sqlite_master", 1, "CTE of the name of the table"},
		{"delete from t where a in (select name from sqlite_master)", 0, "delete"},
	} {
		s, err := stmt.Check(test.src)
		is.NotError(t, err, test.src)
		var kinds []string
		stmttest.CountSchema(test.src, s, test.rows, func(kind string) { kinds = append(kinds, kind) })
		is.EqualSlice(t, []string{"read: " + test.want}, kinds, test.src)
	}
}

func TestSequence_schema(t *testing.T) {
	t.Run("should write reads that the statement pass takes, and each refusal with its advice and what follows it", func(t *testing.T) {
		forms, refused, followed := map[string]int{}, map[string]int{}, map[string]int{}
		for k := range uint64(40) {
			q, err := stmttest.NewSequence(stmttest.Schema.Seed(k))
			is.NotError(t, err)
			for range 200 {
				c := q.Next()
				s, err := stmt.Check(c.Src)
				if c.Refusal != "" {
					refused[c.Refusal]++
					is.True(t, err != nil && strings.Contains(err.Error(), c.Advice), c.Src)
					continue
				}
				if c.Follows != "" {
					followed[c.Follows]++
				}
				if c.Names {
					continue
				}
				is.NotError(t, err, c.Src)
				if stmttest.ReadsSchema(c.Src) {
					stmttest.CountSchema(c.Src, s, 1, func(form string) { forms[form]++ })
				}
			}
		}
		for form, n := range forms {
			is.True(t, n >= 10, form)
		}
		is.Equal(t, 21, len(forms))
		is.Equal(t, 15, len(refused))
		is.Equal(t, 12, len(followed))
	})
}
