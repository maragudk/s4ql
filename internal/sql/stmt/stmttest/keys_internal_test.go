package stmttest

import (
	"testing"

	"maragu.dev/is"
)

func TestGathered(t *testing.T) {
	t.Run("should put the rows of the inserts that follow each other into one table in one insert", func(t *testing.T) {
		is.EqualSlice(t, []string{
			"create table if not exists a (k int primary key, s text) strict, without rowid",
			"insert into a values (1, ') on '), (2, null), (3, 'c') on conflict (k) do nothing",
			"insert into b values (1) on conflict (k) do nothing",
			"create index if not exists a_s on a (s)",
			"insert into a values (4, 'd') on conflict (k) do nothing",
			"insert into a values (5, 'e') on conflict do nothing",
		}, gathered([]string{
			"create table if not exists a (k int primary key, s text) strict, without rowid",
			"insert into a values (1, ') on ') on conflict (k) do nothing",
			"insert into a values (2, null) on conflict (k) do nothing",
			"insert into a values (3, 'c') on conflict (k) do nothing",
			"insert into b values (1) on conflict (k) do nothing",
			"create index if not exists a_s on a (s)",
			"insert into a values (4, 'd') on conflict (k) do nothing",
			"insert into a values (5, 'e') on conflict do nothing",
		}))
	})

	t.Run("should leave an insert alone that has no ON CONFLICT or columns of its own", func(t *testing.T) {
		srcs := []string{"insert into a values (1)", "insert into a values (2)", "insert into a (k) values (3) on conflict do nothing", "insert into a values (4) on conflict do nothing"}
		is.EqualSlice(t, srcs, gathered(srcs))
	})
}
