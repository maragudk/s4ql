package stmttest_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// planSelected of the insert src with args into the table b of [joinQuery], in a transaction that is rolled back.
func planSelected(t *testing.T, src string, args ...any) (*stmttest.SelectedPlan, error) {
	t.Helper()
	query := joinQuery(t, "create table c (k int primary key, g int not null default (2 * 3), s text) strict, without rowid", "insert into c values (1, 10, 'a')")
	s, err := stmt.Check(src)
	is.NotError(t, err, src)
	table := func(n stmt.Name) stmttest.JoinTable {
		if n.Value == "c" {
			return stmttest.JoinTable{Columns: []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "g", Type: "INT", Default: "2 * 3"}, {Name: "s", Type: "TEXT", Nullable: true}}}
		}
		return stmttest.JoinTable{
			Columns: []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "g", Type: "INT", Nullable: true}, {Name: "h", Type: "INT"}},
			Indexes: []stmttest.TableIndex{{Name: n.Value + "_g", Columns: []stmttest.IndexKeyColumn{{Position: 1}}}},
		}
	}
	insert := s.(*stmt.Insert)
	return stmttest.PlanSelected(src, insert, args, table, insert.Table.Value, 0, nil, query, query, func(src string, args []any) ([]string, int64, string) {
		rows, err := query(src, args)
		if err != nil {
			return nil, 0, err.Error()
		}
		n, err := query("select changes()", nil)
		is.NotError(t, err)
		changes, err := strconv.ParseInt(n[0], 10, 64)
		is.NotError(t, err)
		return rows, changes, ""
	})
}

func TestSelectedPlan_Judge(t *testing.T) {
	// The table a has the rows 1,1,1 and 2,7,0 and 3,null,2 and 4,1,3, and b the rows 1,1,0 and 2,1,5 and 3,null,6 and 4,3,7.
	for _, test := range []struct {
		name, src string
		args      []any
		right     []stmttest.ValuesAnswer
		wrong     []stmttest.ValuesAnswer
	}{
		{name: "should insert the rows of the select, and count them", src: "insert into b select k + 10, g, h from a",
			right: []stmttest.ValuesAnswer{{Changes: new(int64(4))}},
			wrong: []stmttest.ValuesAnswer{{Changes: new(int64(3))}, {Err: "sqlite: UNIQUE constraint failed: b.k (code 1555)"}, {Err: "s4ql: not supported: anything"}}},
		{name: "should give the rows of RETURNING in the order of the select", src: "insert into b (h, k) select k, k + 10 from a order by k desc limit 2 returning k",
			right: []stmttest.ValuesAnswer{{Read: true, Rows: []string{"14", "13"}}},
			wrong: []stmttest.ValuesAnswer{{Read: true, Rows: []string{"13", "14"}}, {Read: true, Rows: []string{"14"}}, {Read: true}}},
		{name: "should read the table as it was before the statement", src: "insert into b select k + 4, g, h from b order by k returning k",
			right: []stmttest.ValuesAnswer{{Read: true, Rows: []string{"5", "6", "7", "8"}, Changes: new(int64(4))}},
			wrong: []stmttest.ValuesAnswer{{Read: true, Rows: []string{"5", "6", "7", "8", "9"}, Changes: new(int64(5))}}},
		{name: "should give the error of the select before that of a row, and no row that failed", src: "insert into b select 1, 1, 6 / h from a order by k",
			right: []stmttest.ValuesAnswer{{Err: "s4ql: division by zero in / (at offset 27)", Event: map[string]string{"statement.insert.rows": "1"}}},
			wrong: []stmttest.ValuesAnswer{{Err: "sqlite: UNIQUE constraint failed: b.k (code 1555)"}, {}, {Err: "s4ql: division by zero in / (at offset 29)"},
				{Err: "s4ql: division by zero in / (at offset 27)", Event: map[string]string{"statement.insert.failed_row": "2"}}}},
		{name: "should name the first row in the order of the select that violates a constraint", src: "insert into b select k + 1, g, h from a order by k desc",
			right: []stmttest.ValuesAnswer{{Err: "sqlite: UNIQUE constraint failed: b.k (code 1555)", Event: map[string]string{"statement.insert.rows": "4", "statement.insert.failed_row": "2"}}},
			wrong: []stmttest.ValuesAnswer{{Err: "sqlite: UNIQUE constraint failed: b.k (code 1555)", Event: map[string]string{"statement.insert.rows": "4", "statement.insert.failed_row": "1"}}, {}}},
		{name: "should fill in the default of a column that is left out", src: "insert into c (k) select k + 1 from a order by k returning *",
			right: []stmttest.ValuesAnswer{{Read: true, Rows: []string{"2,6,null", "3,6,null", "4,6,null", "5,6,null"}}},
			wrong: []stmttest.ValuesAnswer{{Read: true, Rows: []string{"2,null,null", "3,6,null", "4,6,null", "5,6,null"}}}},
		{name: "should move the offset of an error in DO UPDATE to the text of the insert", src: "insert into b select k, g, h from a where true order by k on conflict (k) do update set h = 1 / (h - 5)",
			right: []stmttest.ValuesAnswer{{Err: "s4ql: division by zero in / (at offset 92)"}},
			wrong: []stmttest.ValuesAnswer{{Err: "s4ql: division by zero in / (at offset 94)"}, {}}},
		{name: "should take the rows of a compound, and of a body with arguments", src: "with x as (select k from a where k > ?) insert into b (k, h) select k + ?, 0 from x union all select k + 20, 1 from x order by 1, 2 on conflict (k) do nothing returning k", args: []any{int64(3), int64(0)},
			right: []stmttest.ValuesAnswer{{Read: true, Rows: []string{"24"}, Changes: new(int64(1))}},
			wrong: []stmttest.ValuesAnswer{{Read: true, Rows: []string{"4", "24"}}}},
		{name: "should take the text around the insert as it is, and the arguments of RETURNING", src: "insert /* insert */ into b select k + 10, g, h from a order by k limit 1 returning k, k + ? as n", args: []any{int64(2)},
			right: []stmttest.ValuesAnswer{{Read: true, Rows: []string{"11,13"}, Changes: new(int64(1))}},
			wrong: []stmttest.ValuesAnswer{{Read: true, Rows: []string{"11,12"}}}},
		{name: "should count the rows that the select gave before its error", src: "insert into b select k + 10, g, 6 / (k - 3) from a order by k",
			right: []stmttest.ValuesAnswer{{Err: "s4ql: division by zero in / (at offset 32)", Event: map[string]string{"statement.insert.rows": "2"}}},
			wrong: []stmttest.ValuesAnswer{{Err: "s4ql: division by zero in / (at offset 32)", Event: map[string]string{"statement.insert.rows": "0"}}}},
		{name: "should do nothing for a select without rows", src: "insert into b select * from a where 1 = 0 order by k returning k",
			right: []stmttest.ValuesAnswer{{Read: true, Changes: new(int64(0)), Event: map[string]string{"statement.insert.rows": "0"}}},
			wrong: []stmttest.ValuesAnswer{{Read: true, Rows: []string{"1"}}, {Changes: new(int64(1))}, {Err: "sqlite: UNIQUE constraint failed: b.k (code 1555)"}, {Event: map[string]string{"statement.insert.rows": "1"}}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			plan, err := planSelected(t, test.src, test.args...)
			is.NotError(t, err)
			for _, right := range test.right {
				_, failure := plan.Judge(stmttest.SelectedAnswer{ValuesAnswer: right})
				is.Equal(t, "", failure, fmt.Sprint(right))
			}
			for _, wrong := range test.wrong {
				outcome, failure := plan.Judge(stmttest.SelectedAnswer{ValuesAnswer: wrong})
				is.True(t, outcome == nil && failure != "", fmt.Sprint(wrong))
			}
		})
	}

	t.Run("should take only the table that the rows leave, of which the first of an ORDER BY stays", func(t *testing.T) {
		plan, err := planSelected(t, "insert into b select 9, k, h from a where k in (1, 4) order by k desc on conflict (k) do nothing")
		is.NotError(t, err)
		is.Equal(t, 1, len(plan.Outcomes))
		before := []string{"1,1,0", "2,1,5", "3,null,6", "4,3,7"}
		for row, ok := range map[string]bool{"9,1,1": false, "9,4,3": true, "9,1,3": false, "9,2,0": false} {
			outcome, failure := plan.Judge(stmttest.SelectedAnswer{Table: append(before[:4:4], row)})
			is.Equal(t, ok, failure == "" && outcome != nil, row)
		}
		_, failure := plan.Judge(stmttest.SelectedAnswer{Table: before})
		is.True(t, failure != "")
	})

	t.Run("should ask for the refusal where two rows of the select meet in an order that nothing decides", func(t *testing.T) {
		plan, err := planSelected(t, "insert into b select 9, k, h from a where k in (1, 4) on conflict (k) do nothing")
		is.NotError(t, err)
		is.Equal(t, 1, len(plan.Refusals))
		is.True(t, strings.HasSuffix(plan.Refusals[0], " (at offset 54)") && stmttest.Meets(plan.Refusals[0]), plan.Refusals[0])
	})

	t.Run("should ask for the refusal where the rows of a compound that meet can have either zero, and for none where they cannot", func(t *testing.T) {
		for src, want := range map[string]int{
			"insert into b (k, h) select g, h * -1.0 from a where g > 0 union all select 1, 0.0 order by 1, 2 on conflict (k) do nothing": 1,
			"insert into b (k, h) select g, h * -1.0 from a where g > 0 union select 1, 0.0 order by 1, 2 on conflict (k) do nothing":     0,
			"insert into b (k, h) select g, h from a where g > 0 union all select 1, 0 order by 1, 2 on conflict (k) do nothing":          0,
		} {
			plan, err := planSelected(t, src)
			if want == 0 && err != nil {
				is.True(t, strings.Contains(err.Error(), "a value of another type than its column"), src+": "+err.Error())
				continue
			}
			is.NotError(t, err, src)
			is.Equal(t, want, len(plan.Refusals), src)
			is.Equal(t, 0, len(plan.Unsure), src)
		}
	})

	t.Run("should leave open the refusal of the order over a body in a body, but for that of the form at its offset alone", func(t *testing.T) {
		plan, err := planSelected(t, "insert into b select k + 10, 1, 2 from (select k from (select k from a)) as x order by k returning k")
		is.NotError(t, err)
		for refusal, want := range map[string]bool{
			"SELECT with an ORDER BY that can tie (at offset 87)":         true,
			"SELECT with an ORDER BY that can tie (at offset 14)":         false,
			"SELECT of more than one row without ORDER BY (at offset 14)": false,
		} {
			_, failure := plan.Judge(stmttest.SelectedAnswer{ValuesAnswer: stmttest.ValuesAnswer{Err: "s4ql: not supported: " + refusal}})
			is.Equal(t, want, failure == "", refusal)
		}
	})

	t.Run("should ask for the refusal of a RETURNING whose rows the select leaves open, at the offset of its order", func(t *testing.T) {
		for src, want := range map[string]string{
			"insert into b select k + 10, g, h from a returning k":                                         "SELECT of more than one row without ORDER BY (at offset 14)",
			"insert into b select k + 10, g, h from a order by g returning k":                              "SELECT with an ORDER BY that can tie (at offset 50)",
			"insert into b select 1, 2, 3 union all select 9, 2, 3 returning k":                            "SELECT of more than one row without ORDER BY (at offset 14)",
			"insert into b select k, g, h from a where true on conflict do nothing":                        "",
			"insert into b select k + 10, g, h from a where k = 3 returning k":                             "",
			"insert into b select max(k) + 10, 1, 2 from a returning k":                                    "",
			"insert into b select k + 10, g, h from a order by g, k returning k":                           "",
			"insert into b select k, 1, 2 from a union select k, 1, 2 from b order by 1, 2, 3 returning k": "",
		} {
			plan, err := planSelected(t, src)
			is.NotError(t, err, src)
			if want == "" {
				is.Equal(t, 0, len(plan.Refusals), src)
				continue
			}
			is.EqualSlice(t, []string{"s4ql: not supported: " + want}, plan.Refusals, src)
		}
	})

	t.Run("should give the insert of the rows as VALUES, and none for one that fails or writes none", func(t *testing.T) {
		for src, want := range map[string]string{
			"insert into b (k, h) select k + 10, h from a where k < 3 order by k returning k": `insert into "b" ("k", "h") values (?, ?), (?, ?) returning k [11 1 12 0]`,
			"insert into b (k, h) select k, h from a":                                         " []",
			"insert into b (k, h) select k, h from a where 1 = 0":                             " []",
		} {
			plan, err := planSelected(t, src)
			is.NotError(t, err)
			text, args := plan.Outcomes[0].Flat()
			is.Equal(t, want, fmt.Sprint(text, " ", args), src)
		}
	})

	t.Run("should ask for the refusal of the select", func(t *testing.T) {
		plan, err := planSelected(t, "insert into b (k, h) select k, h from a where k < 9 order by h limit 2")
		is.NotError(t, err)
		is.Equal(t, 1, len(plan.Refusals))
		_, failure := plan.Judge(stmttest.SelectedAnswer{})
		is.True(t, strings.Contains(failure, "the rules refuse it with"), failure)
		_, failure = plan.Judge(stmttest.SelectedAnswer{ValuesAnswer: stmttest.ValuesAnswer{Err: plan.Refusals[0] + " (at offset 71)"}})
		is.Equal(t, "", failure)
		_, failure = plan.Judge(stmttest.SelectedAnswer{ValuesAnswer: stmttest.ValuesAnswer{Err: plan.Refusals[0] + "; and more"}})
		is.True(t, failure != "")
	})

	t.Run("should ask for the refusal of WHERE TRUE beside a result column named true, also in an arm", func(t *testing.T) {
		for src, want := range map[string]int{
			"insert into b (k, h) select k + 10, h as true from a where true":                                                                 1,
			"insert into b (k, h) select k + 10, h from a union all select k + 20, h as \"TRUE\" from a where true":                           1,
			"insert into b (k, h) select k + 10, h as true from a where true union select k + 20, h from a union all select k + 30, h from a": 1,
			"insert into b (k, h) select k + 10, h as true from (select k, h from a union all select k + 5, h from a) where true":             1,
			"insert into b (k, h) select k + 10, k from (select k, h as true from a where k > 0 union all select k + 5, h from a) where true": 0,
			"insert into b (k, h) select k + 10, h as true from a where k > 0":                                                                0,
			"insert into b (k, h) select k + 10, h as true from a union all select k + 20, h from a where true":                               0,
		} {
			plan, err := planSelected(t, src)
			is.NotError(t, err, src)
			is.Equal(t, want, len(plan.Refusals), src)
		}
	})

	t.Run("should not hold a part of RETURNING that is computed before the select", func(t *testing.T) {
		for src, want := range map[string]error{
			"insert into b (k, h) select k + 10, h from a order by k returning 1 / (1 - 1) as n":                    stmttest.ErrSelectNotHeld,
			"insert into b (k, h) select k + 10, h from a order by k returning k + (1 + 2) as n":                    stmttest.ErrSelectNotHeld,
			"insert into b (k, h) select k + 10, h from a order by k returning case when k = 1 then 1 + 2 end as n": stmttest.ErrSelectNotHeld,
			"insert into b (k, h) select k + 10, h from a order by k returning case when k = 1 then h end as n":     nil,
		} {
			_, err := planSelected(t, src)
			is.Error(t, want, err, src)
		}
	})
}

func TestSelectedPlan_Kinds(t *testing.T) {
	t.Run("should count the form and its outcome, what the select is, and which rows meet", func(t *testing.T) {
		for src, want := range map[string][]string{
			"insert into b (h, k) select h, k + 10 from b where 1 = 1": {"insert: ok", "select: a table: ok", "rows of the table that the insert writes, read in FROM", "columns in another order", "order: none", "rows: several"},
			"insert into c (k) select 1 from a":                        {"insert: UNIQUE constraint failed"},
			"insert into c (k) select 9 from a":                        {"insert: UNIQUE constraint failed", "a later row fails: UNIQUE constraint failed"},
			"insert into b select k + 9, g, 6 / h from a order by k":   {"insert: an evaluation error of the select", "the select fails after a row", "select: a table: fails"},
			"insert into c (k) select k from a union select 7":         {"select: UNION: fails"},
			"insert into c (k) select max(k) + 1 from a group by g":    {"select: GROUP BY: ok"},
			"insert into c (k) select k + 1 from a order by k limit 1": {"a column left out with a default that is an expression", "order: ORDER BY and LIMIT", "rows: one"},
		} {
			plan, err := planSelected(t, src)
			is.NotError(t, err, src)
			got := map[string]int{}
			plan.Kinds(&plan.Outcomes[0], func(n stmt.Name) string { return n.Fold() }, func(kind string) { got[kind]++ })
			for _, kind := range want {
				if kind == "order: ORDER BY and LIMIT" {
					// One row has no order.
					is.Equal(t, 0, got[kind], src)
					continue
				}
				is.True(t, got[kind] > 0, src+": "+kind+": "+fmt.Sprint(got))
			}
		}
	})
}

func TestRowValues(t *testing.T) {
	t.Run("should give the values of a row as the tests write them", func(t *testing.T) {
		got, err := stmttest.RowValues(`1,null,"a, \"b\"",real 1.5,x'00ff',-9223372036854775808`)
		is.NotError(t, err)
		is.Equal(t, `[]interface {}{1, interface {}(nil), "a, \"b\"", 1.5, []uint8{0x0, 0xff}, -9223372036854775808}`, fmt.Sprintf("%#v", got))
		_, err = stmttest.RowValues("1,b")
		is.True(t, err != nil)
	})
}
