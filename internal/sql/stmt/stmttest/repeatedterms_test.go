package stmttest_test

import (
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestGroupsRepeated(t *testing.T) {
	const from = " from (select k, s, s as r, g as c, s || 'a' as p, s || 'a' as q from goods)"
	for src, want := range map[string]bool{
		"select count(*)" + from + " group by s, r":                   true,
		"select count(*)" + from + " group by r, c, s":                true,
		"select s as n, count(*)" + from + " group by n, r":           true,
		"select count(*)" + from + " group by p, q":                   true,
		"select count(*)" + from + " group by s, c":                   false,
		"select count(*)" + from + " group by s":                      false,
		"select count(*)" + from + " group by s, p":                   false,
		"select count(*)" + from + " group by s, r order by s, r":     false,
		"select count(*), count(*) over ()" + from + " group by s, r": false,
	} {
		s, err := stmt.Check(src)
		is.NotError(t, err)
		is.Equal(t, want, stmttest.GroupsRepeated(s.(*stmt.Select)), src)
	}
}
