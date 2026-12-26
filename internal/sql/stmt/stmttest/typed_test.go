package stmttest_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/sql/token"
)

func TestRetype(t *testing.T) {
	equal := func(args ...any) func(i, j int) bool {
		return func(i, j int) bool { return args[i] == args[j] }
	}

	t.Run("should write every kind, with the argument of each ? at each of its parameters", func(t *testing.T) {
		src := "select s || ? as x from t where n = ? and k in (?, ?) or s = '?' limit ?"
		args := []any{"a", 1, 1, 1, 3}
		reached := map[string]int{}
		for seed := range uint64(3000) {
			y, ok := stmttest.Retype(rand.New(rand.NewPCG(seed, 0)), src, len(args), equal(args...), false)
			is.True(t, ok)
			reached[y.Kind]++
			s, err := stmt.Check(y.Src)
			is.NotError(t, err)
			names := s.ParameterNames()
			is.EqualSlice(t, y.Parameters[0], names, y.Src)

			// The value of each parameter in the order of the text, by its number.
			given := map[string]any{}
			for i, take := range y.Takes {
				name := fmt.Sprint(i + 1)
				if y.Names != nil {
					name = y.Names[i]
				}
				given[name] = "gap"
				if take >= 0 {
					given[name] = args[take]
				}
			}
			for at, want := range args {
				text := variables(y.Src)[at].text
				key := fmt.Sprint(slices.Index(names, text) + 1)
				if y.Names != nil {
					key = text[1:]
				}
				is.Equal(t, want, given[key], y.Src)
			}
			is.Equal(t, src, y.Text(y.Src))
			if len(slices.Compact(slices.Sorted(slices.Values(names)))) < len(args) {
				reached["repeated"]++
			}
			is.True(t, len(names)-count(names, "") >= 4, "n and k have a parameter each: "+y.Src)
			if slices.Contains(names, "") {
				reached["sparse"]++
			}
			if y.Names != nil && !slices.IsSorted(y.Takes) {
				reached["by name in another order"]++
			}
			if y.Kind == "numbered" && !slices.IsSorted(y.Takes) {
				reached["numbers in another order"]++
			}
		}
		for _, kind := range append(slices.Clone(stmttest.TypedKinds), "repeated", "sparse", "by name in another order", "numbers in another order") {
			is.True(t, reached[kind] >= 100, fmt.Sprintf("%v: %v", kind, reached))
		}
	})

	t.Run("should not make one parameter of two in terms that SQLite compares, and write each in its place with strict", func(t *testing.T) {
		grouped := "select n + ? from t group by n + ? having count(*) > ? order by n + ?"
		for seed := range uint64(300) {
			r := rand.New(rand.NewPCG(seed, 0))
			y, ok := stmttest.Retype(r, grouped, 4, equal(1, 1, 1, 1), false)
			is.True(t, ok)
			is.Equal(t, 4, len(y.Parameters[0])-count(y.Parameters[0], ""))

			y, ok = stmttest.Retype(r, "select * from t where n = ? and k = ?", 1, equal(1), true)
			is.True(t, ok)
			is.EqualSlice(t, []int{0}, y.Takes)
			is.True(t, y.Names == nil)
			is.Equal(t, 2, len(y.Parameters[0]))
		}
	})

	t.Run("should not make one parameter of two after one name whose refusals differ", func(t *testing.T) {
		for _, src := range []string{
			"update t set n = ? where n = ?",
			"select k from t where n >= ? and n <> /* c */ ? + 1",
			"select k from t where n = ? and n < 1 - ( ?)",
			"select k from t where s = ? and s like ?",
			"select k from t where s like ? escape ?",
			"insert into t values (?), (? * 2)",
			"insert into t values (? || ''), (? + 1)",
			"insert into t values (round(?, (?)))",
			"select k from t where n = ? and n = round (n, ?)",
			"insert into t values (1, ?, 1), (2, lower(?), 1)",
			"select k from t where n = case n when ? then ? end",
			"select k from t where n = (select n from t where k > 1 limit ?) limit ?",
			"select k from t where n > ? and 0.5 >= ?",
			"select k from t where n > ? and 1 + n >= ?",
			"select k from t where n > ? and ? < 2.5",
			"select k from t where n > ? and exists (select 1 from u where n > ?)",
			"select k from t where a.n > ? and b.n > ?",
		} {
			for seed := range uint64(300) {
				y, ok := stmttest.Retype(rand.New(rand.NewPCG(seed, 0)), src, 2, equal(1, 1), false)
				is.True(t, ok)
				vs := variables(y.Src)
				is.True(t, vs[0].text != vs[1].text, y.Src)
			}
		}
	})

	t.Run("should make one parameter of two that are compared with one column, or of one column of an insert", func(t *testing.T) {
		for _, src := range []string{
			"select k from t where n >= ? and (n <> /* c */ ? or k = 1)",
			"select k from t where a.n = ? and a . \"N\" = ?",
			"select k from t where n in (1, ?, 'a', ?)",
			"select k from t where n not between ? and ? limit 1",
			"insert into t values (1, ?), (2, ?) returning k",
		} {
			one := 0
			for seed := range uint64(100) {
				y, ok := stmttest.Retype(rand.New(rand.NewPCG(seed, 0)), src, 2, equal(1, 1), false)
				is.True(t, ok)
				if vs := variables(y.Src); vs[0].text == vs[1].text {
					one++
				}
			}
			is.True(t, one > 20, src)
		}
	})

	t.Run("should give the statements of a text parameters of their own", func(t *testing.T) {
		src := "delete from t where k = ?; select 1; update t set n = ? where k = ?"
		for seed := range uint64(300) {
			y, ok := stmttest.Retype(rand.New(rand.NewPCG(seed, 0)), src, 3, equal(1, 2, 3), false)
			is.True(t, ok)
			is.Equal(t, 2, len(y.Parameters))
			is.Equal(t, 1, len(y.Parameters[0])-count(y.Parameters[0], ""))
			is.Equal(t, src, y.Text(y.Src))
			is.Equal(t, 13, y.Offset(13))
			is.Equal(t, len(src), y.Offset(len(y.Src)))
			is.Equal(t, strings.Index(src, "update"), y.Offset(strings.Index(y.Src, "update")))
		}
	})

	t.Run("should give no text for one without a plain ?, with another, with the name in a literal, with one that ends where a name begins, or that is too long", func(t *testing.T) {
		for _, src := range []string{"select 1", "select ?, ?1", "select ?, :a", "select ?as x", "select?", "select ?é", "select ?$", "select '?1 ?2 ?3 :a', ? where 1 = " + strings.Repeat("1", stmttest.LengthLimit)} {
			_, ok := stmttest.Retype(rand.New(rand.NewPCG(1, 1)), src, strings.Count(src, "?"), func(i, j int) bool { return false }, false)
			is.True(t, !ok, src)
		}
	})
}

type variable struct {
	text string
	at   int
}

// variables of src, in their order.
func variables(src string) []variable {
	var vs []variable
	for _, t := range token.Tokens(src) {
		if t.Kind == token.Variable {
			vs = append(vs, variable{text: src[t.Offset : t.Offset+t.Len], at: t.Offset})
		}
	}
	return vs
}

func count(names []string, name string) int {
	n := 0
	for _, other := range names {
		if other == name {
			n++
		}
	}
	return n
}

func TestTyped_Message(t *testing.T) {
	t.Run("should give the message of the plain text", func(t *testing.T) {
		src := "select * from t where n = ? and s = ?"
		for seed := range uint64(200) {
			y, ok := stmttest.Retype(rand.New(rand.NewPCG(seed, 0)), src, 2, func(i, j int) bool { return false }, false)
			is.True(t, ok)
			names := y.Parameters[0]
			second := variables(y.Src)[1]
			argument := strings.TrimPrefix(second.text, "?")
			const what = "s for t; write s = ? in another statement"
			refused := stmt.InKind(&stmt.NotSupportedError{What: "argument " + argument + " for " + what, Offset: second.at}, names)
			const want = "s4ql: not supported: argument 2 for " + what + " (at offset 36)"
			is.Equal(t, want, y.Message(refused.Error()))

			// What a refusal says wrong of the parameters does not get lost.
			unsaid := &stmt.NotSupportedError{What: "argument " + argument + " for " + what, Offset: second.at}
			is.True(t, y.Message(unsaid.Error()) != want)
			another := strings.Replace(refused.Error(), "such as ", "such as :x", 1)
			if another != refused.Error() {
				is.True(t, y.Message(another) != want)
			}
			if argument[0] > '9' || argument[0] < '0' {
				number := fmt.Sprint("argument ", slices.Index(names, second.text)+1, " for s")
				is.True(t, y.Message(strings.Replace(refused.Error(), "argument "+argument+" for s", number, 1)) != want)
			}
			few := stmttest.WrongCount(1, len(names), names)
			is.Equal(t, stmttest.WrongCount(1, len(names), nil), y.Message(few))
			wrong := strings.Replace(few, "none for ", "none for "+names[len(names)-1][:1]+"9", 1)
			is.True(t, y.Message(wrong) != y.Message(few))
			many := stmttest.WrongCount(len(names)+1, len(names), names)
			is.Equal(t, many, y.Message(many))
			unsaidCount := stmttest.WrongCount(1, len(names), nil)
			is.True(t, y.Message(unsaidCount) != y.Message(few), unsaidCount)
			unknown := strings.Replace(refused.Error(), "argument "+argument+" for s", "argument 9 for s", 1)
			is.Equal(t, 1, strings.Count(y.Message(unknown), "argument 9"))
			is.True(t, strings.Contains(y.Message(unknown), "without"), y.Message(unknown))
			inside := &stmt.NotSupportedError{What: "s", Offset: second.at + 1}
			is.Equal(t, "s4ql: not supported: s (at offset -1)", y.Message(inside.Error()))
		}
	})

	t.Run("should give the refusal of the statement pass, also the order in which a statement of its own takes the arguments", func(t *testing.T) {
		for _, src := range []string{
			"with x as (select k, n from t where k > ?) select ? as a, x.k from u join x on u.k = x.k",
			"with x as (select k, n from t where k > ?) select x.k from x join x as y on y.k = x.k where x.k <> ?",
			"select * from t where k = ? and s glob ?",
			"select * from t where k = ? group by n, k order by random()",
			"insert or replace into t values (?, ?, ?)",
			"select * from t, u where t.k = ? and u.k = ?",
		} {
			_, want := stmt.Check(src)
			is.True(t, want != nil, src)
			n := strings.Count(src, "?")
			for seed := range uint64(100) {
				y, ok := stmttest.Retype(rand.New(rand.NewPCG(seed, 0)), src, n, func(i, j int) bool { return true }, false)
				is.True(t, ok)
				_, err := stmt.Check(y.Src)
				is.True(t, err != nil, y.Src)
				is.Equal(t, want.Error(), y.Message(err.Error()), y.Src)

				// What it adds or writes of the parameters and should not does not get lost.
				at := strings.LastIndex(err.Error(), " (at offset ")
				if strings.Contains(src, "glob") || strings.Contains(src, ") select") {
					added := err.Error()[:at] + "; a statement has parameters of one kind, so where this one keeps its own, write for a ? of this advice " +
						strings.Split(stmt.InKind(&stmt.NotSupportedError{What: "x; ?"}, y.Parameters[0]).Error(), "of this advice ")[1]
					added = strings.TrimSuffix(added, " (at offset 0)") + err.Error()[at:]
					is.True(t, want.Error() != y.Message(added), added)
				}
				if sql := strings.LastIndex(err.Error(), "\nselect"); sql >= 0 {
					first := variables(err.Error()[sql:])[0]
					mixed := err.Error()[:sql+first.at] + "?7" + err.Error()[sql+first.at+len(first.text):]
					is.True(t, want.Error() != y.Message(mixed), mixed)
				}
			}
		}
	})
}
