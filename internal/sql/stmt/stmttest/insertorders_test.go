package stmttest_test

import (
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestMeetRefusal(t *testing.T) {
	const (
		unordered = "s4ql: not supported: ON CONFLICT in an INSERT of a SELECT without ORDER BY whose rows can meet"
		tied      = "s4ql: not supported: ON CONFLICT in an INSERT of a SELECT whose rows can meet and tie in the ORDER BY"
	)
	m := stmttest.JoinTable{Columns: []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "g", Type: "INT"}, {Name: "z", Type: "REAL"}, {Name: "v", Type: "INT"}}}
	d := stmttest.JoinTable{Columns: []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "v", Type: "INT", Nullable: true}, {Name: "z", Type: "REAL", Nullable: true}}}
	w := stmttest.JoinTable{Columns: []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "v", Type: "INT", Nullable: true}, {Name: "u", Type: "INT", Nullable: true}},
		Indexes: []stmttest.TableIndex{{Name: "sqlite_autoindex_w_2", Unique: true, Columns: []stmttest.IndexKeyColumn{{Position: 2}}}}}
	random := func(dflt string) stmttest.JoinTable {
		return stmttest.JoinTable{Columns: []stmttest.TableColumn{{Name: "id", Type: "TEXT", PrimaryKey: true, Default: dflt}, {Name: "v", Type: "INT", Nullable: true}}}
	}
	query := joinQuery(t, "create table m (k int primary key, g int not null, z real not null, v int not null) strict, without rowid")
	for _, test := range []struct {
		name, src, refusal string
	}{
		{"should take rows of the whole key", "insert into d select k, v, z from m where true on conflict (k) do update set v = excluded.v", ""},
		{"should refuse rows of a column that is no key", "insert into d select g, v, z from m where true on conflict do nothing", unordered},
		{"should refuse rows that tie", "insert into d select g, v, z from m order by v on conflict do nothing", tied},
		{"should take rows whose ORDER BY ends in the key", "insert into d select g, v, z from m order by v, k on conflict do nothing", ""},
		{"should refuse rows that tie in the column that meets", "insert into d select g, v, 0.0 from m order by g on conflict do nothing", tied},
		{"should refuse rows that tie but for the sign of a zero", "insert into d select g, v, z from m order by 1, 2, 3 on conflict do nothing", tied},
		{"should take rows that tie and are the same", "insert into w select g, v, v from m order by 1, 2 on conflict do nothing", ""},
		{"should refuse the rows of a UNION, whose order nothing states", "insert into d select g, v, z from m union select g, v, z from m where true on conflict do nothing", unordered},
		{"should refuse those of a UNION that tie", "insert into d select g, v, z from m union select g, v, z from m order by 1, 2 on conflict do nothing", tied},
		{"should take those of a UNION in an order of every column", "insert into d select g, v, z from m union select g, v, z from m order by 2 desc, 1, 3 on conflict do nothing", ""},
		{"should take groups of the key", "insert into d select g, max(v), 0.0 from m where true group by g on conflict do nothing", ""},
		{"should refuse groups that share a key", "insert into d select g, v, 0.0 from m where true group by g, v on conflict do nothing", unordered},
		{"should refuse any two rows where a unique column is set", "insert into w select k, v, v from m where true on conflict (k) do update set u = 1", unordered},
		{"should refuse rows that meet in a unique column of one value", "insert into w select k, v, 1 from m where true on conflict (k) do nothing", unordered},
		{"should refuse the rows of a DISTINCT that meet in a unique column of one value", "insert into w select distinct g, 7, 1 from m where true on conflict (k) do nothing", unordered},
		{"should refuse groups that meet in a unique column of one value", "insert into w select g, max(v), 1 from m where true group by g on conflict (k) do nothing", unordered},
		{"should take the rows of a DISTINCT in the order of all of them", "insert into d select distinct g, v, z from m order by 1, 2, 3 on conflict do nothing", ""},
		{"should take one row", "insert into w select max(g), 7, 1 from m where true on conflict do nothing", ""},
		{"should refuse a UNION ALL of one row for each arm, whose order nothing states", "insert into w select 1, 2, 3 union all select 1, 3, 3 on conflict (k) do nothing", unordered},
		{"should take a UNION ALL in an order of every column", "insert into w select max(k), count(*), 0 from m union all select 9, 3, 5 order by 1, 2, 3 on conflict (k) do nothing", ""},
		{"should take rows that an equality of the select leaves in one order", "insert into d select v, k, z from m where g = 7 and k = g order by v on conflict do nothing", ""},
		{"should take the groups of an ORDER BY of every term", "insert into d select g, v, 0.0 from m where true group by g, v order by v, g on conflict do nothing", ""},
		{"should refuse rows with a random default that is the same in each", "insert into r (v) select k from m where true on conflict (id) do nothing", unordered},
		{"should take rows with a random default that differs", "insert into b (v) select g from m where true on conflict (id) do nothing", ""},
		{"should refuse rows of a pinned column, which decides nothing here", "insert into d select g, v, 0.0 from m where v = 7 on conflict do nothing", unordered},
		{"should refuse rows whose other columns are computed from the one that meets", "insert into d select g, g + 1, 0.0 from m where true on conflict do nothing", unordered},
		{"should refuse the rows of a DISTINCT with a pinned column", "insert into d select distinct g, v, 0.0 from m where v = 7 on conflict do nothing", unordered},
		{"should refuse the rows of a DISTINCT that are computed from the column that meets", "insert into d select distinct g, g + 1, 0.0 from m where true on conflict do nothing", unordered},
		{"should take rows without ON CONFLICT", "insert into d select g, v, z from m", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			refusal, sure := stmttest.MeetRefusal(s.(*stmt.Insert), nil, func(n stmt.Name) stmttest.JoinTable {
				return map[string]stmttest.JoinTable{"m": m, "d": d, "w": w, "r": random("hex(length(randomblob(4)) || 'x')"), "b": random("'b_' || lower(hex(randomblob(16)))")}[n.Value]
			}, query)
			is.True(t, sure)
			if test.refusal != "" {
				test.refusal = fmt.Sprintf("%v (at offset %v)", test.refusal, strings.Index(test.src, "on conflict"))
				is.True(t, stmttest.Meets(test.refusal))
			}
			is.Equal(t, test.refusal, refusal)
		})
	}
}

func TestSequence_insertOrders(t *testing.T) {
	t.Run("should write statements that the statement pass takes, in each form", func(t *testing.T) {
		forms := map[string]int{}
		for k := range uint64(20) {
			q, err := stmttest.NewSequence(stmttest.InsertOrder.Seed(k))
			is.NotError(t, err)
			for range 200 {
				c := q.Next()
				s, err := stmt.Check(c.Src)
				is.NotError(t, err, c.Src)
				if form := stmttest.InsertOrderForm(s); form != "" {
					forms[form]++
				}
			}
		}
		for form, n := range map[string]int{
			"read": 500, "insert of a table": 200, "insert of a table, ordered": 200, "insert of a UNION": 15, "insert of a UNION, ordered": 100, "insert of a UNION ALL": 5,
			"insert of a UNION ALL, ordered": 40, "insert of a UNION and a UNION ALL, ordered": 15,
			"insert of a UNION and a UNION ALL": 2, "body with a row_number": 100, "body with DISTINCT": 50, "body with GROUP BY": 200, "body of a compound": 50,
		} {
			is.True(t, forms[form] >= n, fmt.Sprint(form, ": ", forms[form]))
			delete(forms, form)
		}
		is.Equal(t, 0, len(forms))
	})
}

func TestGroupsUnsureRefusals(t *testing.T) {
	const over = "select sum(v) from (select max(v) as v from "
	for _, test := range []struct {
		name, src string
		refused   bool
	}{
		{"should refuse the groups of a body with an ORDER BY under a HAVING that says =", over + "(select * from m order by k desc limit 3) group by g, k having g = 1)", true},
		{"should refuse those of a UNION beside an IN", over + "(select k, v from m union select g, v from m) where v in (1) group by k)", true},
		{"should refuse those of a body with a join that has such a body", over + "(select y.k, y.v from (select k, v from m order by k limit 3) as y join d as x on x.k > y.k) group by k)", true},
		{"should refuse those of a join with such a body", over + "(select k, v from m order by k limit 3) as y join d as x on x.k > y.k group by y.k)", true},
		{"should refuse none without an equality", over + "(select k, g, v from m order by k desc limit 3) where g > 1 group by g, k)", false},
		{"should refuse none at the GROUP BY of the statement", "select k, max(v) as v from (select k, v from m order by k desc limit 3) where k = 1 group by k", false},
		{"should refuse those of an insert", "insert into d (k) " + over + "(select k, g, v from m order by k desc limit 3) where g = 1 group by g, k)", true},
		{"should refuse those of a body with a constant", over + "(select k, v, 1 as c from (select k, v from m order by k limit 3)) group by c, k)", true},
		{"should refuse none under a limited ORDER BY by every term", over + "(select * from m order by k desc limit 3) where g = 1 group by g, k order by k, g limit 2)", false},
		{"should refuse those under an ORDER BY by some of the terms", over + "(select * from m order by k desc limit 3) where g = 1 group by g, k order by g limit 2)", true},
		{"should refuse those of the statement that SQLite can read backward", "select y.k, max(y.v) as v from d as x join (select k, v from m order by k desc limit 3) as y on y.k = x.k group by y.k order by y.k", true},
		{"should refuse those of the statement over a join with a body that SQLite can read backward", "select g, sum(v) as s from (select x.g, y.v from (select k, v from m order by v desc, k limit 3) as y join m as x on x.k = y.k) group by g", true},
		{"should refuse none that it cannot", "select k, max(v) as v from (select k, v from m order by k desc limit 3) group by k order by k", false},
		{"should refuse none over a body without an order", over + "(select k + 0 as k, v, g from m) where g = 1 group by g, k)", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			var want []string
			if test.refused {
				want = []string{fmt.Sprintf("s4ql: not supported: %v (at offset %v)", stmttest.GroupsUnsure, strings.LastIndex(test.src, "group by ")+len("group by "))}
			}
			is.EqualSlice(t, want, stmttest.GroupsUnsureRefusals(s))
		})
	}
}
