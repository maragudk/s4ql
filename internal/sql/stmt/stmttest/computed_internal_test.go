package stmttest

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestSequence_computed(t *testing.T) {
	randomIn := func(s stmt.Statement) bool {
		set, where := RandomSites(s)
		return set || where
	}
	// countsOf the defaults that are expressions and the calls of randomblob of 10 sequences of the
	// profile p, which must each be the statement that the pass gives for its text, by what they have
	// and where.
	countsOf := func(t *testing.T, p *Profile) map[string]int {
		t.Helper()
		counts := map[string]int{}
		calls := func(e stmt.Expression, f stmt.Function) bool {
			var walk func(e stmt.Expression) bool
			walk = func(e stmt.Expression) bool {
				if e.Kind == stmt.ExprCall && e.Function == f {
					return true
				}
				for _, o := range e.Operands {
					if walk(o) {
						return true
					}
				}
				return false
			}
			return walk(e)
		}
		for k := range uint64(10) {
			q, err := newSequence(p.Seed(k), p)
			is.NotError(t, err)
			for range 200 {
				c := q.Next()
				s, err := stmt.Check(c.Src)
				switch {
				case !c.Supported && errors.Is(err, stmt.ErrNotSupported) && strings.Contains(strings.ToLower(c.Src), "random"):
					counts["a text with random that the pass refuses"]++
				case err != nil || s == nil:
				case randomIn(s):
					counts["a call with randomblob"]++
				}
				if insert, ok := s.(*stmt.Insert); ok {
					shape := q.shapeOf(insert.Table)
					for _, sc := range shape {
						if !sc.Default.Expression.Present() {
							continue
						}
						named := insert.Columns == nil
						for _, n := range insert.Columns {
							named = named || n.Fold() == sc.Name.Value
						}
						if !named {
							counts[map[bool]string{false: "an insert that leaves out a column with a default expression", true: "an upsert that leaves out a column with a default expression"}[insert.Conflict.Present()]]++
						}
					}
				}
			}
			for i := range 300 {
				q.step++
				q.inner = nil
				kind := []Kind{KindCreateTable, KindSelect, KindUpdate, KindDelete}[i%4]
				src, s, args := q.g.CallOf(kind)
				got, err := stmt.Check(src)
				is.NotError(t, err, src)
				is.Equal(t, fmt.Sprintf("%#v", s), fmt.Sprintf("%#v", got), src)
				is.Equal(t, got.Parameters(), len(args), src)
				if ct, ok := got.(*stmt.CreateTable); ok {
					for _, c := range ct.Columns {
						e := c.Default.Expression
						if !e.Present() {
							continue
						}
						counts["a default expression"]++
						if c.PrimaryKey {
							counts["a default expression on the key"]++
						}
						if c.NotNull && !c.PrimaryKey {
							counts["a default expression on a column that does not take NULL"]++
						}
						for _, f := range []stmt.Function{stmt.FuncLower, stmt.FuncHex, stmt.FuncStrftime, stmt.FuncRandomblob} {
							if calls(e, f) {
								counts["a default expression that calls "+f.String()]++
							}
						}
						switch e.Kind {
						case stmt.ExprAdd, stmt.ExprSubtract, stmt.ExprMultiply, stmt.ExprDivide, stmt.ExprNegate:
							counts["a default expression of arithmetic"]++
						case stmt.ExprConcat:
							counts["a default expression of a concatenation"]++
						}
					}
				}
				if !randomIn(got) {
					continue
				}
				if u, ok := got.(*stmt.Update); ok {
					for _, a := range u.Set {
						if a.Value.Expression.Random() {
							counts["randomblob in SET"]++
						}
					}
				}
				where, _ := whereOf(got)
				for _, c := range where {
					if c.Value.Expression.Random() {
						counts[fmt.Sprintf("randomblob in the WHERE of a %T", got)]++
					}
				}
				for _, a := range args {
					switch a.(type) {
					case nil:
						counts["an argument NULL"]++
					case string, []byte:
						counts["an argument of text or a blob"]++
					}
				}
			}
		}
		t.Log(counts)
		return counts
	}

	t.Run("should write defaults that are expressions and randomblob in SET and WHERE, which the pass reads as the generator typed them", func(t *testing.T) {
		counts := countsOf(t, Computed)
		for _, kind := range []string{"a default expression", "a default expression on the key", "a default expression on a column that does not take NULL",
			"a default expression that calls lower", "a default expression that calls hex", "a default expression that calls strftime", "a default expression that calls randomblob",
			"a default expression of arithmetic", "a default expression of a concatenation",
			"an insert that leaves out a column with a default expression", "an upsert that leaves out a column with a default expression",
			"a call with randomblob", "a text with random that the pass refuses", "randomblob in SET",
			"randomblob in the WHERE of a *stmt.Select", "randomblob in the WHERE of a *stmt.Update", "randomblob in the WHERE of a *stmt.Delete",
			"an argument NULL", "an argument of text or a blob"} {
			is.True(t, counts[kind] >= 10, kind)
		}
	})

	t.Run("should write them in mixed too", func(t *testing.T) {
		counts := countsOf(t, Mixed)
		for _, kind := range []string{"a default expression", "a call with randomblob", "randomblob in SET"} {
			is.True(t, counts[kind] >= 3, kind)
		}
	})

	t.Run("should refuse each text of RandomRefused in the pass", func(t *testing.T) {
		for _, form := range RandomRefused {
			src := fmt.Sprintf(form, "t", "a")
			_, err := stmt.Check(src)
			is.True(t, errors.Is(err, stmt.ErrNotSupported), src)
		}
	})
}

func TestRandomSites(t *testing.T) {
	t.Run("should find randomblob in the SET of an update and in a WHERE, also in an element of IN and in a subquery, and nowhere else", func(t *testing.T) {
		for _, c := range []struct {
			src        string
			set, where bool
		}{
			{src: "update t set b = randomblob(4)", set: true},
			{src: "update t set b = hex(randomblob(4)) where k = 1", set: true},
			{src: "update t set b = x'00' where b = randomblob(4)", where: true},
			{src: "update t set b = randomblob(4) where hex(b) < hex(randomblob(2))", set: true, where: true},
			{src: "select * from t where b in (x'00', randomblob(4))", where: true},
			{src: "delete from t where k = (select k from t where b = randomblob(4))", where: true},
			{src: "select * from t where b = x'00'"},
			{src: "insert into t (k) values (1)"},
			{src: "create table t (k int primary key, b blob default (randomblob(4))) strict, without rowid"},
		} {
			s, err := stmt.Check(c.src)
			is.NotError(t, err, c.src)
			set, where := RandomSites(s)
			is.Equal(t, c.set, set, c.src)
			is.Equal(t, c.where, where, c.src)
		}
	})
}

func TestRandomLengths(t *testing.T) {
	t.Run("should give the parameters in a length of randomblob in SET and WHERE, also in arithmetic and a subquery, and no other parameter", func(t *testing.T) {
		for _, c := range []struct {
			src  string
			want []int
		}{
			{src: "update t set b = randomblob(?) where k = ?", want: []int{1}},
			{src: "update t set b = ? where b = randomblob(? * 2)", want: []int{2}},
			{src: "update t set b = hex(randomblob(?)) where hex(b) < hex(randomblob(2 - ?))", want: []int{1, 2}},
			{src: "select * from t where b in (?, randomblob(?))", want: []int{2}},
			{src: "delete from t where k = (select k from t where b = randomblob(?))", want: []int{1}},
			{src: "select * from t where k > ? || lower(hex(randomblob(?)))", want: []int{2}},
			{src: "select * from t where b = ? limit ?"},
			{src: "create table t (k int primary key, b blob default (randomblob(4))) strict, without rowid"},
		} {
			s, err := stmt.Check(c.src)
			is.NotError(t, err, c.src)
			is.EqualSlice(t, c.want, RandomLengths(s), c.src)
		}
	})
}
