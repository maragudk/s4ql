package stmttest

import (
	"testing"

	"maragu.dev/is"
)

func TestSignedReads(t *testing.T) {
	tables := map[string]string{"m": "z", "p": "r"}
	for _, test := range []struct{ name, src, want string }{
		{"should name a column of the list", "select k, z, r from m", "select k, z * sg as z, r from m"},
		{"should keep an alias, and the conditions and the names of an ORDER BY", "select z as y, k from m where z <= 0.0 order by z, k", "select z * sg as y, k from m where z <= 0.0 order by z, k"},
		{"should read a column with the name of its table", "select a.z, max(a.z + 1), b.r from m as a join p as b on b.r = a.z order by a.z, a.k", "select a.z * a.sg as z, max((a.z * a.sg) + 1), b.r * b.sg as r from m as a join p as b on b.r = a.z order by a.z * a.sg, a.k"},
		{"should read those of groups", "select z, min(z) as x from m group by z having max(z) > 0.0", "select z * sg as z, min(z * sg) as x from m group by z * sg having max(z * sg) > 0.0"},
		{"should read those of each select, and leave what a body gives", "with c as (select z from m) select z from (select z from m union all select z from c)", "with c as (select z * sg as z from m) select z from (select z * sg as z from m union all select z from c)"},
		{"should leave another table", "select z from d", "select z from d"},
		{"should read those of an insert of a select", "insert into d select k, z from m where true on conflict (k) do update set z = excluded.z", "insert into d select k, z * sg as z from m where true on conflict (k) do update set z = excluded.z"},
	} {
		t.Run(test.name, func(t *testing.T) {
			is.Equal(t, test.want, signedReads(test.src, tables))
		})
	}
}
