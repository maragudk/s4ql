package sqlite_test

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sqlite"
	"maragu.dev/s4ql/internal/sqlite/faultvfs"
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

func TestConn_Checkpoint(t *testing.T) {
	// pragma is what the pragma wal_checkpoint gives on the connection, in the form of [sqlite.Checkpoint].
	pragma := func(t *testing.T, c *sqlite.Conn, mode string) (sqlite.Checkpoint, error) {
		t.Helper()
		s, err := c.Prepare("pragma main.wal_checkpoint(" + mode + ")")
		is.NotError(t, err)
		defer func() { _ = s.Finalize() }()
		if ok, err := s.Step(); !ok || err != nil {
			return sqlite.Checkpoint{}, err
		}
		return sqlite.Checkpoint{Busy: s.ColumnInt64(0) != 0, Log: int(s.ColumnInt64(1)), Copied: int(s.ColumnInt64(2))}, nil
	}

	t.Run("should do and give what the pragma does in the same mode, without a write-ahead log, on a new one, on one that a read holds back, on one that starts again, and in a transaction", func(t *testing.T) {
		// Two databases with the same history, one checkpointed by the call, and one by the pragma.
		byCall, byPragma := filepath.Join(t.TempDir(), "a.db"), filepath.Join(t.TempDir(), "b.db")
		conns := map[string]*sqlite.Conn{}
		readers := map[string]*sqlite.Conn{}
		for _, path := range []string{byCall, byPragma} {
			conns[path] = open(t, path)
			readers[path] = open(t, path)
		}
		modes := map[string]sqlite.CheckpointMode{"noop": sqlite.CheckpointNoop, "passive": sqlite.CheckpointPassive}
		var gave []string
		for _, step := range []struct{ write, read, mode string }{
			{mode: "noop"},
			{mode: "passive"},
			{write: "pragma journal_mode = wal"},
			{write: "pragma wal_autocheckpoint = 0", mode: "noop"},
			{write: "create table t (a integer primary key, b blob) strict", mode: "noop"},
			{write: "insert into t values (1, zeroblob(20000))", mode: "noop"},
			{read: "begin"},
			{read: "select count(*) from t"},
			{write: "insert into t values (2, zeroblob(20000))", mode: "noop"},
			{mode: "passive"},
			{mode: "noop"},
			{read: "commit", mode: "noop"},
			{mode: "passive"},
			{mode: "noop"},
			{write: "delete from t where a = 1", mode: "noop"},
			{write: "begin immediate", mode: "noop"},
			{mode: "passive"},
			{write: "insert into t values (3, null)", mode: "passive"},
			{write: "commit", mode: "passive"},
		} {
			for path, c := range conns {
				if step.write != "" {
					is.NotError(t, c.Exec(step.write), path+": "+step.write)
				}
				if step.read != "" {
					is.NotError(t, readers[path].Exec(step.read), path+": "+step.read)
				}
			}
			if step.mode == "" {
				continue
			}
			got, err := conns[byCall].Checkpoint(modes[step.mode])
			expected, expectedErr := pragma(t, conns[byPragma], step.mode)
			at := fmt.Sprintf("%v after %q and %q", step.mode, step.write, step.read)
			is.Equal(t, expected, got, at)
			is.Equal(t, fmt.Sprint(expectedErr), fmt.Sprint(err), at)
			gave = append(gave, fmt.Sprint(got, err))
		}
		t.Log(strings.Join(gave, "\n"))
		all := strings.Join(gave, "\n")
		for _, seen := range []string{"{false -1 -1} <nil>", "(code 6)"} {
			is.True(t, strings.Contains(all, seen), "no checkpoint gave "+seen)
		}
	})

	t.Run("should fail for a disk that fails its sync, and leave no failure for the next statement", func(t *testing.T) {
		vfs, err := faultvfs.New()
		is.NotError(t, err)
		defer func() { is.NotError(t, vfs.Close()) }()
		c, err := sqlite.OpenVFS(filepath.Join(t.TempDir(), "a.db"), vfs.Name())
		is.NotError(t, err)
		defer func() { is.NotError(t, c.Close()) }()
		is.NotError(t, c.Exec("pragma journal_mode = wal"))
		is.NotError(t, c.Exec("create table t (a integer primary key) strict"))

		vfs.Fail(faultvfs.Fault{Ops: faultvfs.Sync, Files: faultvfs.WAL})
		got, err := c.Checkpoint(sqlite.CheckpointPassive)
		vfs.Fail(faultvfs.Fault{})
		var e *sqlite.Error
		is.True(t, errors.As(err, &e) && e.Code.Primary() == 10, fmt.Sprint(err))
		is.Equal(t, sqlite.Checkpoint{}, got)

		is.NotError(t, c.Exec("insert into t values (1)"))
		got, err = c.Checkpoint(sqlite.CheckpointPassive)
		is.NotError(t, err)
		is.True(t, !got.Busy && got.Log > 0 && got.Copied == got.Log, fmt.Sprint(got))
	})

	t.Run("should refuse a closed connection", func(t *testing.T) {
		c, err := sqlite.Open(":memory:")
		is.NotError(t, err)
		is.NotError(t, c.Close())
		_, err = c.Checkpoint(sqlite.CheckpointNoop)
		var e *sqlite.Error
		is.True(t, errors.As(err, &e) && e.Code == 21, fmt.Sprint(err))
	})
}

func TestConn_KeepPlans(t *testing.T) {
	// again counts how often SQLite prepares a statement again that compares an indexed column with each of
	// the values, between which it is reset and its parameters are cleared.
	again := func(t *testing.T, keep bool, values ...int64) int {
		t.Helper()
		c, err := sqlite.Open(":memory:")
		is.NotError(t, err)
		defer func() { is.NotError(t, c.Close()) }()
		if keep {
			is.NotError(t, c.KeepPlans())
		}
		is.NotError(t, c.Exec("create table t (a integer primary key, b int not null) strict"))
		is.NotError(t, c.Exec("create index i on t (b)"))
		is.NotError(t, c.Exec("insert into t values (1, 0), (2, 1), (3, 7), (4, 7)"))
		s, err := c.Prepare("select a from t indexed by i where b = ?1 order by a")
		is.NotError(t, err)
		defer func() { is.NotError(t, s.Finalize()) }()
		for _, v := range values {
			is.NotError(t, s.BindInt64(1, v))
			var rows []int64
			for {
				ok, err := s.Step()
				is.NotError(t, err)
				if !ok {
					break
				}
				rows = append(rows, s.ColumnInt64(0))
			}
			is.EqualSlice(t, map[int64][]int64{0: {1}, 1: {2}, 7: {3, 4}}[v], rows)
			is.NotError(t, s.Reset())
			s.ClearBindings()
		}
		return s.Reprepared()
	}

	t.Run("should keep SQLite from preparing a statement again for a parameter of 0 or 1", func(t *testing.T) {
		is.Equal(t, 0, again(t, false, 7, 7, 7))
		is.Equal(t, 8, again(t, false, 0, 1, 7, 0, 7, 1, 1, 1))
		is.Equal(t, 0, again(t, true, 0, 1, 7, 0, 7, 1, 1, 1))
	})

	t.Run("should refuse a closed connection", func(t *testing.T) {
		c, err := sqlite.Open(":memory:")
		is.NotError(t, err)
		is.NotError(t, c.Close())
		var e *sqlite.Error
		is.True(t, errors.As(c.KeepPlans(), &e) && e.Code == 21)
	})
}
