package stmttest_test

import (
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// planCompound of the text src on the tables of [joinQuery].
func planCompound(t *testing.T, src string, args ...any) *stmttest.CompoundModel {
	t.Helper()
	s, err := stmt.Check(src)
	is.NotError(t, err, src)
	table := func(n stmt.Name) stmttest.JoinTable {
		return stmttest.JoinTable{
			Columns: []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "g", Type: "INT", Nullable: true}, {Name: "h", Type: "INT"}},
			Indexes: []stmttest.TableIndex{{Name: n.Value + "_g", Columns: []stmttest.IndexKeyColumn{{Position: 1}}}},
		}
	}
	m, err := stmttest.PlanCompound(s.(*stmt.Select), args, table, nil, joinQuery(t))
	is.NotError(t, err, src)
	return m
}

func TestCompoundModel_Judge(t *testing.T) {
	event := func(more ...string) map[string]string {
		e := map[string]string{}
		for i := 0; i < len(more); i += 2 {
			e[more[i]] = more[i+1]
		}
		return e
	}
	// h is 1 and 0 in the first two rows of a.
	const all, union = "select k from a where k < 3 union all select h from a where k < 3", "select k from a where k < 3 union select h from a where k < 3"
	const zeros = "select 1.0, 1 union select (h - 1) * 0.0, max(k) from a where k < 3 group by (h - 1) * 0.0"
	allEvent := func(more ...string) map[string]string {
		return event(append([]string{"statement.arms", "2", "statement.arms.table", "a,a", "statement.arms.rows", "2,2"}, more...)...)
	}
	unionEvent := func(more ...string) map[string]string {
		return allEvent(append([]string{"statement.distinct.rows", "4"}, more...)...)
	}
	for _, test := range []struct {
		name, src string
		got       stmttest.JoinOutcome
		want      string
	}{
		{"should take the arms one after the other", all, stmttest.JoinOutcome{Rows: []string{"1", "2", "1", "0"}, Event: allEvent()}, ""},
		{"should take each arm in a direction of its own", all, stmttest.JoinOutcome{Rows: []string{"2", "1", "1", "0"}, Event: allEvent()}, ""},
		{"should find the arms in another order", all, stmttest.JoinOutcome{Rows: []string{"1", "0", "1", "2"}, Event: allEvent()}, "a compound select with its rows in another order: "},
		{"should find a row that UNION ALL drops", all, stmttest.JoinOutcome{Rows: []string{"1", "2", "0"}, Event: allEvent()}, "a compound select without some rows: "},
		{"should take the rows of a UNION once, sorted", union, stmttest.JoinOutcome{Rows: []string{"0", "1", "2"}, Event: unionEvent()}, ""},
		{"should take the rows of a UNION from the last", union, stmttest.JoinOutcome{Rows: []string{"2", "1", "0"}, Event: unionEvent()}, ""},
		{"should find a UNION in no order", union, stmttest.JoinOutcome{Rows: []string{"1", "2", "0"}, Event: unionEvent()}, "a compound select with its rows in another order: "},
		{"should find a row that a UNION keeps", union, stmttest.JoinOutcome{Rows: []string{"0", "1", "1", "2"}, Event: unionEvent()}, "a compound select with rows too many: "},
		{"should find an event without the arms", all, stmttest.JoinOutcome{Rows: []string{"1", "2", "1", "0"}, Event: event()}, `the event of the compound select has statement.arms.table "", and the model "a,a"`},
		{"should find another number of rows of an arm", all, stmttest.JoinOutcome{Rows: []string{"1", "2", "1", "0"}, Event: allEvent("statement.arms.rows", "2,1")}, `the event of the compound select has statement.arms.rows "2,1", and the model "2,2"`},
		{"should find another number of rows that a UNION compares", union, stmttest.JoinOutcome{Rows: []string{"0", "1", "2"}, Event: unionEvent("statement.distinct.rows", "3")}, `the event of the compound select has statement.distinct.rows "3", and the model "4"`},
		{"should find a refusal", all, stmttest.JoinOutcome{Refused: "UNION", Event: event()}, `the engine refuses the compound select with "UNION", and the rules with []`},
		{"should take the refusal of an arm that groups by a term beside a max", zeros, stmttest.JoinOutcome{Refused: stmttest.MixedZeros + ", of which SQLite shows one"}, ""},
		{"should find a row before that refusal", zeros, stmttest.JoinOutcome{Rows: []string{"1,1"}, Refused: stmttest.MixedZeros + ", of which SQLite shows one"}, "the engine refuses the compound select with "},
		{"should ask for that refusal", zeros, stmttest.JoinOutcome{First: true, Rows: []string{"real 0,2"}}, "a compound that is not refused, a select of which has groups with zeros of both signs: "},
		{"should find that refusal of the arm of a UNION ALL, whose rows no one sorts", strings.Replace(zeros, "union", "union all", 1), stmttest.JoinOutcome{Refused: stmttest.MixedZeros + ", of which SQLite shows one"}, "the engine refuses the compound select with "},
		{"should find that refusal beside another", union + " limit 1", stmttest.JoinOutcome{Refused: stmttest.MixedZeros + ", of which SQLite shows one"}, "the engine refuses the compound select with "},
		{"should find that refusal where no arm has groups", all, stmttest.JoinOutcome{Refused: stmttest.MixedZeros + ", of which SQLite shows one"}, "the engine refuses the compound select with "},
		{"should ask for the refusal of a LIMIT that does not decide", union + " limit 1", stmttest.JoinOutcome{Rows: []string{"0"}, Event: unionEvent()}, `the engine refuses the compound select with "", and the rules with ["LIMIT on a compound SELECT"]`},
		{"should take the refusal", union + " limit 1", stmttest.JoinOutcome{Refused: "LIMIT on a compound SELECT without ORDER BY; add ORDER BY 1 (at offset 68)", Event: event()}, ""},
		{"should not take a refusal with more advice", union + " limit 1", stmttest.JoinOutcome{Refused: "LIMIT on a compound SELECT without ORDER BY; add ORDER BY 1 or two (at offset 68)", Event: event()}, "the engine refuses the compound select with "},
		{"should sort by a name of a later arm, and cut the rows", "select k + 0 from a where k < 3 union all select h as n from a where k < 3 order by n desc limit 2", stmttest.JoinOutcome{Rows: []string{"2", "1"}, Event: allEvent()}, ""},
		{"should sort by the column that an alias hides", "select k as n, h as k from a where k < 3 union all select 7, 8 order by a.k desc", stmttest.JoinOutcome{Rows: []string{"7,8", "2,0", "1,1"}, Event: event("statement.arms", "2", "statement.arms.table", "a,", "statement.arms.rows", "2,1")}, ""},
		{"should sort by a column with its table in a later arm", "select 7, 8 union all select h, k from a where k < 3 order by a.h, 2", stmttest.JoinOutcome{Rows: []string{"0,2", "1,1", "7,8"}, Event: event("statement.arms", "2", "statement.arms.table", ",a", "statement.arms.rows", "1,2")}, ""},
		{"should sort by the alias before the column that it hides", "select k as n, h as k from a where k < 3 union all select 7, 8 order by k", stmttest.JoinOutcome{Rows: []string{"2,0", "1,1", "7,8"}, Event: event("statement.arms", "2", "statement.arms.table", "a,", "statement.arms.rows", "2,1")}, ""},
		{"should give the first rows of one direction", all, stmttest.JoinOutcome{Rows: []string{"2"}, First: true, Event: event("statement.arms", "2", "statement.arms.table", "a,a")}, ""},
		{"should run no arm under LIMIT 0", "select k from a union select 6 / h from a order by 1 limit 0", stmttest.JoinOutcome{Event: event("statement.arms", "2", "statement.arms.table", "a,a", "statement.arms.rows", "0,0")}, ""},
		{"should give the zero of the last arm of a UNION", "select 0.0 union select 0.0 * -1", stmttest.JoinOutcome{Rows: []string{"-0"}, Event: event("statement.arms", "2", "statement.arms.table", ",", "statement.arms.rows", "1,1", "statement.distinct.rows", "2")}, ""},
		{"should find a zero that has lost its sign", "select -0.0 union select 2.5", stmttest.JoinOutcome{Rows: []string{"0", "2.5"}, Event: event("statement.arms", "2", "statement.arms.table", ",", "statement.arms.rows", "1,1", "statement.distinct.rows", "2")}, "a compound select with other rows: "},
		{"should read a compound in a body", "select n, count(*) from (select k as n from a where k < 3 union all select h from a where k < 3) as x group by n order by n", stmttest.JoinOutcome{Rows: []string{"0,1", "1,2", "2,1"}, Event: allEvent()}, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := planCompound(t, test.src).Judge(test.got, nil)
			is.NotError(t, err)
			is.True(t, strings.HasPrefix(got, test.want) && (got == "") == (test.want == ""), got)
		})
	}

	t.Run("should give the rows of the arms before an error, and none where they are sorted", func(t *testing.T) {
		const src = "select k from a where k < 3 union all select 6 / h from a where k = 2"
		failure := stmttest.JoinDivision
		for _, test := range []struct {
			src  string
			rows []string
			want string
		}{
			{src, []string{"1", "2"}, ""},
			{src, nil, "a compound select with other rows before its error: "},
			{src + " order by 1", nil, ""},
			{src + " order by 1", []string{"1", "2"}, "a compound select with other rows before its error: "},
			{strings.Replace(src, "union all", "union", 1), nil, ""},
		} {
			m := planCompound(t, test.src)
			// The text of the error has its offset, which the model names.
			difference, err := m.Judge(stmttest.JoinOutcome{Rows: test.rows, Err: failure}, nil)
			is.NotError(t, err)
			at := strings.Index(difference, stmttest.JoinDivision+" ")
			if at < 0 {
				is.Equal(t, test.want, difference)
				continue
			}
			full, _, _ := strings.Cut(difference[strings.LastIndex(difference, "the error \"")+len("the error \""):], "\"")
			difference, err = m.Judge(stmttest.JoinOutcome{Rows: test.rows, Err: full}, nil)
			is.NotError(t, err)
			is.True(t, strings.HasPrefix(difference, test.want) && (difference == "") == (test.want == ""), test.src+": "+difference)
		}
	})

	t.Run("should count what a statement reaches", func(t *testing.T) {
		kinds := map[string]int{}
		const src = "with x as (select k, h from a) select k from x where k < 3 union select h from x where k < 3"
		difference, err := planCompound(t, src).Judge(stmttest.JoinOutcome{Rows: []string{"0", "1", "2"}, Event: unionEvent()}, func(kind string) { kinds[kind]++ })
		is.NotError(t, err)
		is.Equal(t, "", difference)
		for _, kind := range []string{"UNION as a statement", "compound of 2 arms", "common table expression that several arms read", "duplicates that a UNION drops: across arms"} {
			is.Equal(t, 1, kinds[kind], kind)
		}
		is.Equal(t, 2, kinds["arm with a body"])
	})
}
