package drivercheck_test

import (
	"fmt"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// sameSchema gives what differs between s4ql and SQLite in sqlite_master after src, in the transaction if one
// is open, or "". A query between the statements of a sequence must leave the seeded directions of the later ones
// as they were, and one whose groups are all in its ORDER BY does. While rows of the transaction are open, s4ql
// reads nothing else, and it compares nothing.
func (p *pair) sameSchema(src string) string {
	tb := p.tb
	tb.Helper()
	if p.tx != nil && p.tx.sRows != nil {
		return ""
	}
	const q = "select type, name, tbl_name from sqlite_master group by type, name, tbl_name order by name, type, tbl_name"
	s, o, _ := p.where(callQuery, q)
	got, want := run(tb, s, callQuery, q, nil, s4qlText), run(tb, o, callQuery, q, nil, mattnText)
	if got.failed != "" || got.full() != want.full() {
		return fmt.Sprintf("%q: after it, sqlite_master holds in s4ql\n%v\nand in SQLite\n%v", src, got.full(), want.full())
	}
	if p.schemas {
		p.y.reached("schema: listed after a statement that can change it")
	}
	return ""
}

// schemaOutcome judges the run r of the call c of src, the select s of a sequence of [stmttest.Schema], as
// [pair.lateralOutcome] judges one with a correlated subquery, and counts how it reads sqlite_master.
func (p *pair) schemaOutcome(src string, c call, s *stmt.Select, args, raw []any, r outcome, o runner) string {
	p.tb.Helper()
	if failure := p.lateralOutcome(src, c, s, args, raw, r, o); failure != "" {
		return failure
	}
	if r.failed == "" && stmttest.ReadsSchema(src) {
		stmttest.CountSchema(src, s, max(len(r.rows), 1), p.joinReached(src))
	}
	return ""
}

func TestSchema(t *testing.T) {
	t.Run("should answer how the tools for migrations and glue ask whether a table exists as mattn's driver does, before and after its creation and in a transaction", func(t *testing.T) {
		p := newPair(t, newWorld(t), false, nil)
		ask := func() {
			t.Helper()
			for _, src := range []string{
				"select count(*) from sqlite_master where type='table' and name='versions'",
				"select exists (select 1 from sqlite_master where type = 'table' and name = 'versions')",
				"SELECT name FROM sqlite_master WHERE type = 'table'",
				"select type, name, tbl_name from sqlite_master where tbl_name = 'versions' order by name",
				"select name from sqlite_master where type = 'index' and name like 'sqlite!_%' escape '!'",
			} {
				for _, c := range []call{callQuery, callQueryRow, callPrepareQuery} {
					if _, failure := p.step(src, c, false); failure != "" {
						t.Fatalf("%v of %v: %v", c, src, failure)
					}
				}
			}
			is.Equal(t, "", p.sameSchema("ask"))
		}
		must := func(src string, c call) {
			t.Helper()
			got, failure := p.step(src, c, true)
			is.Equal(t, "", failure)
			is.Equal(t, "", got.failed, got.err)
		}
		ask()
		must("create table versions (id integer primary key, version text not null unique) strict, without rowid", callExec)
		ask()
		must("", callBegin)
		must("drop table versions", callExec)
		ask()
		must("create table Versions (id text primary key, version int unique) strict, without rowid", callExec)
		must("create index v on versions (version, id)", callExec)
		ask()
		must("", callRollback)
		ask()
		p.restart(true)
		ask()
		p.close()
	})
}
