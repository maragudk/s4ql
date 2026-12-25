package sqlite_test

import (
	"path/filepath"
	"runtime"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sqlite"
)

func TestOpenTempVFSAnchor(t *testing.T) {
	for _, path := range []string{"", ":memory:", "cache\x00.db"} {
		c, err := sqlite.OpenTempVFS(path, "")
		is.True(t, err != nil && c == nil)
	}
	c, err := sqlite.OpenTempVFS(filepath.Join(t.TempDir(), "cache.db"), "")
	is.NotError(t, err)
	is.Equal(t, "", c.Filename())
	is.NotError(t, c.Close())
}

func TestConn_Filename(t *testing.T) {
	dir := t.TempDir()
	c := open(t, dir+"/./cache.db")
	is.True(t, filepath.IsAbs(c.Filename()))
	is.Equal(t, filepath.Clean(c.Filename()), c.Filename())
	is.Equal(t, "cache.db", filepath.Base(c.Filename()))
	is.NotError(t, c.Close())
	is.Equal(t, "", c.Filename())
	is.Equal(t, "", open(t, ":memory:").Filename())
}

func TestTempBudget(t *testing.T) {
	c := open(t, filepath.Join(t.TempDir(), "cache.db"))
	for _, q := range []string{
		"pragma cache_size=8", "pragma journal_mode=wal",
		"create table t(k integer primary key,v blob) strict",
		"with recursive n(i) as (values(1) union all select i+1 from n where i<320) insert into t select i,zeroblob(8192) from n",
	} {
		is.NotError(t, c.Exec(q))
	}
	// Ephemeral B-trees get the compile-time cache size, 16 MiB
	// in the browser. The main database's PRAGMA does not change it.
	limited := "select * from t order by v limit 319"
	if runtime.GOARCH == "wasm" {
		limited = "select zeroblob(60000) from t order by v limit 319"
	}
	for _, q := range []string{"select * from t order by v", limited} {
		b := sqlite.NewTempBudget(1 << 30)
		c.SetTempBudget(b)
		is.NotError(t, c.Exec(q))
		peak := b.Peak()
		is.True(t, peak > 0, q)
		for _, delta := range []int64{-1, 0, 1} {
			b = sqlite.NewTempBudget(peak + delta)
			c.SetTempBudget(b)
			is.NotError(t, c.Exec("begin"))
			err := c.Exec(q)
			if delta < 0 {
				is.Error(t, sqlite.ErrTempLimit, err)
			} else {
				is.NotError(t, err)
				is.Equal(t, peak, b.Peak())
			}
			is.True(t, b.Reserve(peak+delta), "closed file still charged")
			is.NotError(t, c.Exec("select * from t where k=1"))
			is.NotError(t, c.Exec("commit"))
		}
	}
	// The TEMP database, its rollback journal, and savepoint subjournal
	// are needed to recover an earlier statement.
	c.SetTempBudget(sqlite.NewTempBudget(1))
	for _, q := range []string{
		"pragma temp.cache_size=8", "create table temp.keys as select * from t",
		"begin", "savepoint s", "update t set v=zeroblob(9000)",
		"update temp.keys set v=zeroblob(9000)", "rollback to s", "commit",
	} {
		is.NotError(t, c.Exec(q), q)
	}
}

func TestTempBudgetChange(t *testing.T) {
	c := open(t, filepath.Join(t.TempDir(), "cache.db"))
	// DISTINCT grows one transient table across steps, even with the
	// browser's 16 MiB page cache.
	s, err := c.Prepare("with recursive n(i) as (values(1) union all select i+1 from n where i<400) select distinct i,zeroblob(60000) from n")
	is.NotError(t, err)
	defer func() { is.NotError(t, s.Finalize()) }()
	const limit = 32 << 20
	b := sqlite.NewTempBudget(limit)
	c.SetTempBudget(b)
	for b.Peak() == 0 {
		ok, err := s.Step()
		is.NotError(t, err)
		is.True(t, ok, "DISTINCT did not spill")
	}
	// The open file still charges b. Its next growth must report a
	// refusal even though new files would have no limit.
	is.True(t, b.Reserve(limit-b.Peak()))
	c.SetTempBudget(nil)
	stepToLimit := func() {
		t.Helper()
		for {
			ok, err := s.Step()
			if !ok {
				is.Error(t, sqlite.ErrTempLimit, err)
				return
			}
		}
	}
	stepToLimit()
	is.Error(t, sqlite.ErrTempLimit, s.Reset())
	c.SetTempBudget(sqlite.NewTempBudget(1))
	stepToLimit()
	is.Error(t, sqlite.ErrTempLimit, s.Finalize())
}

func TestConn_BrokenForeignKeys(t *testing.T) {
	t.Run("should report whether a deferred foreign key is broken, as statements break and mend it and a savepoint rolls back", func(t *testing.T) {
		c, err := sqlite.Open(":memory:")
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, c.Close()) })
		is.True(t, !c.BrokenForeignKeys())
		is.NotError(t, c.Exec("create table p (a integer primary key) strict"))
		is.NotError(t, c.Exec("create table c (a integer primary key, b integer references p (a) deferrable initially deferred) strict"))
		is.NotError(t, c.Exec("begin"))
		for _, step := range []struct {
			sql    string
			broken bool
		}{
			{sql: "insert into c values (1, null)"},
			{sql: "insert into c values (2, 7)", broken: true},
			{sql: "insert into c values (3, 7)", broken: true},
			{sql: "delete from c where a = 2", broken: true},
			{sql: "insert into p values (7)"},
			{sql: "savepoint s"},
			{sql: "delete from p", broken: true},
			{sql: "rollback to s"},
			{sql: "update c set b = 8 where a = 3", broken: true},
			{sql: "update c set b = 7 where a = 3"},
		} {
			is.NotError(t, c.Exec(step.sql), step.sql)
			is.Equal(t, step.broken, c.BrokenForeignKeys(), step.sql)
		}
		is.NotError(t, c.Exec("commit"))
	})

	t.Run("should panic on a closed connection", func(t *testing.T) {
		c, err := sqlite.Open(":memory:")
		is.NotError(t, err)
		is.NotError(t, c.Close())
		defer func() { is.Equal(t, "sqlite: connection is closed", recover().(string)) }()
		c.BrokenForeignKeys()
	})
}
