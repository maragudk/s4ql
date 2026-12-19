package stmttest

import (
	"fmt"
	"strings"
)

// groupSequence opens some of the sequences without a totals table. The
// non-NULL keys split the six cancellation inputs from two singleton groups.
// The composite index reads the six rows in reverse primary key order.
func groupSequence(r Rand) []Call {
	if r.IntN(3) != 0 {
		return nil
	}
	setup := []string{
		"create table if not exists batches (k int primary key, g int, j int, h real, s text, b blob, i int, r real, v int) strict, without rowid",
		"create index if not exists rising on batches (g)",
		"create index if not exists falling on batches (h desc)",
		"create index if not exists parts on batches (j desc, g, v desc)",
		"create index if not exists covered on batches (b, v desc, r, i, g, j, h, s)",
		"create index if not exists keyed on batches (s, k desc)",
	}
	rows := []string{
		"1, 1, 1, 1.5, 'a', x'00', 9223372036854775807, -1e100, -3",
		"2, 1, 1, 1.5, 'a', x'00', 1, -2e10, -2",
		"3, 1, 1, 1.5, 'a', x'00', -1, 1.0, -1",
		"4, 1, 1, 1.5, 'a', x'00', null, 0.3, 1",
		"5, 1, 1, 1.5, 'a', x'00', null, 0.1, 2",
		"6, 1, 1, 1.5, 'a', x'00', null, 1e100, 3",
		"7, null, 1, null, null, null, 2, 0.0, 0",
		"8, 2, null, -1.5, 'A', x'ff', 3, -0.0, -1",
	}
	shuffle(r, rows)
	for _, row := range rows {
		setup = append(setup, "insert into batches values ("+row+") on conflict (k) do nothing")
	}
	// A transaction can roll back any part of the opening. Repeat it as a
	// batch so that a later read can still meet the complete table.
	var calls []Call
	batch := Call{Src: strings.Join(setup, "; "), Statements: len(setup), Each: true}
	for _, src := range setup {
		calls = append(calls, Call{Src: src, Supported: true})
		batch.Supports = append(batch.Supports, true)
	}
	calls = append(calls, batch, batch)
	var queries []Call
	add := func(src string) {
		queries = append(queries, Call{Src: src, Supported: true, Query: strings.HasPrefix(src, "select")})
	}
	const values = "count(*), count(i), min(v * 0.0), max(v * 0.0), sum(r), avg(r)"
	for _, key := range []string{"k", "g", "h", "j, g", "b", "s, k", "s, h", "b, s, h, g"} {
		add("select " + key + ", " + values + " from batches group by " + key + " having count(*) > 0")
	}
	for _, tail := range []string{
		"group by j, g order by j desc",
		"group by g, j order by g",
		"where j >= 1 group by g, j order by j desc",
		"where k < 0 group by g",
		"group by g having count(*) > 1 and g is not null and 1 = 1",
		"group by g having count(*) > 0 and null = 1",
		"group by g having 1 = 0 and 1 / (2 - 2) = 0",
		"group by g having 1 / (2 - 2) = 0",
		"group by g having 1 / min(v) <= 0",
		"group by g order by g desc limit 1",
		"group by g order by g limit 0",
	} {
		add("select g, " + values + " from batches " + tail)
	}
	for _, tail := range []string{"g", "j, g", "g having g is null and count(*) > 0", "g having 1 / min(v) <= 0", "g order by g limit 1"} {
		add("select g, sum(i) from batches group by " + tail)
	}
	for _, outer := range []string{"select k from batches", "update batches set i = 4", "delete from batches"} {
		for _, tail := range []string{"g having count(*) > 1", "g", "h order by h desc limit 1"} {
			add(outer + " where k = (select max(k) from batches group by " + tail + ")")
		}
	}
	refused := []string{"select k from batches group by g", "select count(*) from batches group by g + 1", "select g from batches group by g order by count(*)", "select g from batches group by g having g = (select max(g) from batches)", "select s from batches group by s having s collate binary = 'a'"}
	queries = append(queries, Call{Src: refused[r.IntN(len(refused))], Query: true})
	add(fmt.Sprintf("select g, count(*) from batches group by g, j order by g limit %d", r.IntN(3)))
	shuffle(r, queries)
	return append(calls, queries...)
}
