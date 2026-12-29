package core

import (
	"path/filepath"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
)

// openText opens a connection of an empty cache.
func openText(t *testing.T) *conn {
	t.Helper()
	c, err := openConn(sqlite.OpenVFS, filepath.Join(t.TempDir(), "cache.db"), Options{BusyTimeout: time.Second, LengthLimit: 1 << 20})
	is.NotError(t, err)
	t.Cleanup(func() { is.NotError(t, c.close(false)) })
	return c
}

func TestSqlText(t *testing.T) {
	tb := newTable(s4qlpb.CreateTable_builder{
		Table: new("t"),
		Columns: []*s4qlpb.Column{
			s4qlpb.Column_builder{Name: new("k"), Type: new(s4qlpb.Type_TYPE_INT)}.Build(),
			s4qlpb.Column_builder{Name: new(`a"b`), Type: new(s4qlpb.Type_TYPE_TEXT)}.Build(),
			s4qlpb.Column_builder{Name: new("c"), Type: new(s4qlpb.Type_TYPE_INT)}.Build(),
		},
		PrimaryKey: []uint32{2, 0},
	}.Build())
	for _, test := range []struct {
		expected string
		build    func(q *sqlText) *sqlText
	}{
		{"", func(q *sqlText) *sqlText { return q }},
		{"select 1", func(q *sqlText) *sqlText { return q.add("select", " ", "1") }},
		{`"t"`, func(q *sqlText) *sqlText { return q.name("t") }},
		{`""""""`, func(q *sqlText) *sqlText { return q.name(`""`) }},
		{"-12", func(q *sqlText) *sqlText { return q.number(-12) }},
		{"", func(q *sqlText) *sqlText { return q.parameters(0) }},
		{"?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10", func(q *sqlText) *sqlText { return q.parameters(10) }},
		{"k.k0, k.k1", func(q *sqlText) *sqlText { return q.numbered("k.k", 2) }},
		{`"c", "a""b"`, func(q *sqlText) *sqlText { return q.columns(tb, []int{2, 1}) }},
		{`"k", "a""b", "c"`, func(q *sqlText) *sqlText { return q.allColumns(tb) }},
		{`t."c" = ?1 and t."k" = ?2`, func(q *sqlText) *sqlText { return q.keyIs(tb) }},
		{`t."a""b" = ?1`, func(q *sqlText) *sqlText { return q.columnsAre(tb, []int{1}) }},
		{"values (?1, ?2)", func(q *sqlText) *sqlText { return q.source(2, false) }},
		{"select ?1, ?2 where true", func(q *sqlText) *sqlText { return q.source(2, true) }},
	} {
		t.Run("should build "+test.expected, func(t *testing.T) {
			var q sqlText
			is.Equal(t, test.expected, string(test.build(&q).b))
		})
	}
}

func TestConn_prepareText(t *testing.T) {
	// first gives the first value of the first row of the text.
	first := func(t *testing.T, c *conn, q *sqlText) int64 {
		t.Helper()
		var v int64
		is.NotError(t, c.queryText(q, func(s *sqlite.Stmt) error {
			v = s.ColumnInt64(0)
			return nil
		}))
		return v
	}

	t.Run("should find a statement at rest by its text, and prepare each other text, as long or a part of it", func(t *testing.T) {
		c := openText(t)
		before := c.prepared
		for range 2 {
			is.Equal(t, int64(12), first(t, c, c.text().add("select 12")))
			is.Equal(t, int64(13), first(t, c, c.text().add("select 13")))
			is.Equal(t, int64(1), first(t, c, c.text().add("select 1")))
			is.Equal(t, int64(123), first(t, c, c.text().add("select 123")))
		}
		is.Equal(t, 4, c.prepared-before)
		is.NotError(t, c.exec("select 12"))
		is.Equal(t, 4, c.prepared-before)
	})

	t.Run("should keep a statement by its own text when others are built and run while it gives its rows", func(t *testing.T) {
		c := openText(t)
		before := c.prepared
		for range 2 {
			is.NotError(t, c.queryText(c.text().add("select 1 union all select 2"), func(*sqlite.Stmt) error {
				is.Equal(t, int64(34), first(t, c, c.text().add("select 34")))
				c.text().add("select 1 union all select 5")
				return nil
			}))
		}
		is.Equal(t, 2, c.prepared-before)
		is.Equal(t, 2, len(c.stmts))
		for sql, s := range c.stmts {
			is.Equal(t, sql, s.sql)
		}
		is.True(t, c.stmts["select 1 union all select 2"] != nil)
		is.True(t, c.stmts["select 34"] != nil)
	})

	t.Run("should allocate nothing to build the text of a statement at rest, find it, and give it back", func(t *testing.T) {
		c := openText(t)
		is.NotError(t, c.exec("create table t (k int primary key) strict"))
		lookUp := func() {
			s, err := c.prepareText(c.text().add("select k from main.").name("t").add(" where k in (").parameters(20).add(")"))
			if err != nil {
				panic(err)
			}
			if err := c.rest(s); err != nil {
				panic(err)
			}
		}
		lookUp()
		is.Equal(t, 0.0, testing.AllocsPerRun(100, lookUp))
	})
}
