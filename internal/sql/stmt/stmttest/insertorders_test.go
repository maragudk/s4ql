package stmttest_test

import (
	"fmt"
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
		{"should take the rows of a UNION", "insert into d select g, v, z from m union select g, v, z from m where true on conflict do nothing", ""},
		{"should take groups of the key", "insert into d select g, max(v), 0.0 from m where true group by g on conflict do nothing", ""},
		{"should refuse groups that share a key", "insert into d select g, v, 0.0 from m where true group by g, v on conflict do nothing", unordered},
		{"should refuse any two rows where a unique column is set", "insert into w select k, v, v from m where true on conflict (k) do update set u = 1", unordered},
		{"should refuse rows that meet in a unique column of one value", "insert into w select k, v, 1 from m where true on conflict (k) do nothing", unordered},
		{"should refuse the rows of a DISTINCT that meet in a unique column of one value", "insert into w select distinct g, 7, 1 from m where true on conflict (k) do nothing", unordered},
		{"should refuse groups that meet in a unique column of one value", "insert into w select g, max(v), 1 from m where true group by g on conflict (k) do nothing", unordered},
		{"should take the rows of a DISTINCT in the order of all of them", "insert into d select distinct g, v, z from m order by 1, 2, 3 on conflict do nothing", ""},
		{"should take one row", "insert into w select max(g), 7, 1 from m where true on conflict do nothing", ""},
		{"should take rows without ON CONFLICT", "insert into d select g, v, z from m", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			refusal, sure := stmttest.MeetRefusal(s.(*stmt.Insert), nil, func(n stmt.Name) stmttest.JoinTable {
				return map[string]stmttest.JoinTable{"m": m, "d": d, "w": w}[n.Value]
			}, query)
			is.True(t, sure)
			is.Equal(t, test.refusal, refusal)
			is.True(t, test.refusal == "" || stmttest.Meets(test.refusal+" (at offset 7)"))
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
			"read": 500, "insert of a table": 200, "insert of a table, ordered": 200, "insert of a UNION": 60, "insert of a UNION, ordered": 60, "insert of a UNION ALL": 40,
			"insert of a UNION and a UNION ALL": 15, "body with a row_number": 100, "body with DISTINCT": 50, "body with GROUP BY": 200, "body of a compound": 50,
		} {
			is.True(t, forms[form] >= n, fmt.Sprint(form, ": ", forms[form]))
			delete(forms, form)
		}
		is.Equal(t, 0, len(forms))
	})
}

func TestDecidesOrder(t *testing.T) {
	for _, test := range []struct {
		name, src string
		decides   bool
	}{
		{"should say so of VALUES", "insert into d values (1), (2)", true},
		{"should say so of an ORDER BY", "insert into d select k from m order by k", true},
		{"should not say so of a table", "insert into d select k from m where true on conflict do nothing", false},
		{"should say so of a UNION under ON CONFLICT", "insert into d select k from m union select 1 on conflict do nothing", true},
		{"should not say so of a UNION without ON CONFLICT", "insert into d select k from m union select 1", false},
		{"should say so of a UNION before a UNION ALL under ON CONFLICT", "insert into d select k from m union select 1 union all select 2 on conflict do nothing", true},
		{"should not say so of a UNION ALL", "insert into d select k from m union all select 1 on conflict do nothing", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			is.Equal(t, test.decides, stmttest.DecidesOrder(s.(*stmt.Insert)))
		})
	}
}
