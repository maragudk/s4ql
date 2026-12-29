package stmttest_test

import (
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestOrderedAtRandom(t *testing.T) {
	t.Run("should be true of a select whose one term of ORDER BY is random()", func(t *testing.T) {
		for src, want := range map[string]bool{
			"select k from a order by random()":                                     true,
			"with x as (select k from a) select k from x order by RANDOM() limit 2": true,
			"select k from a order by k":                                            false,
			"select k from a order by k, random()":                                  false,
			"select k from a order by random() + 1":                                 false,
			"select 'random()' as s from a order by k":                              false,
			"select k from (select k from a order by random() limit 1)":             false,
			"delete from a where k > random()":                                      false,
			"select from random()":                                                  false,
		} {
			is.Equal(t, want, stmttest.OrderedAtRandom(src), src)
		}
	})
}
