package sqlite_test

import (
	"context"
	"errors"
	"fmt"
	"math"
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

// slowRun is what [sqlite.Stmt.Run] says that it is, by a call for each of its parts.
func slowRun(s *sqlite.Stmt, args, first []sqlite.Value) (rows int, err error) {
	if err := bindAll(s, args); err != nil {
		return 0, err
	}
	for {
		ok, err := s.Step()
		if err != nil {
			return 0, err
		}
		if !ok {
			break
		}
		if rows++; rows == 1 {
			s.Row(0, first)
		}
	}
	err = s.Reset()
	s.ClearBindings()
	return rows, err
}

func bindAll(s *sqlite.Stmt, args []sqlite.Value) error {
	for i, v := range args {
		var err error
		switch v.Type {
		case sqlite.TypeInteger:
			err = s.BindInt64(i+1, v.Integer)
		case sqlite.TypeFloat:
			err = s.BindDouble(i+1, v.Real)
		case sqlite.TypeText:
			err = s.BindText(i+1, v.Text)
		case sqlite.TypeBlob:
			err = s.BindBlob(i+1, v.Blob)
		case sqlite.TypeNull:
			err = s.BindNull(i + 1)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// slowStart is what [sqlite.Stmt.Start] says that it is.
func slowStart(ctx context.Context, s *sqlite.Stmt, args, row []sqlite.Value) (bool, error) {
	if err := bindAll(s, args); err != nil {
		return false, err
	}
	ok, err := s.StepContext(ctx)
	if ok {
		s.Row(0, row)
	}
	if !ok && err == nil {
		err = s.Reset()
		s.ClearBindings()
	}
	return ok, err
}

func TestStmt_Run(t *testing.T) {
	integer := func(n int64) sqlite.Value { return sqlite.Value{Type: sqlite.TypeInteger, Integer: n} }
	text := func(s string) sqlite.Value { return sqlite.Value{Type: sqlite.TypeText, Text: s} }
	blob := func(b []byte) sqlite.Value { return sqlite.Value{Type: sqlite.TypeBlob, Blob: b} }
	many := make([]sqlite.Value, 40)
	places := make([]string, len(many))
	for i := range many {
		many[i], places[i] = text(strings.Repeat("x", i)), "?"
	}
	// Texts of 4 KiB together, and of one byte more.
	half, most, more := strings.Repeat("a", 2048), strings.Repeat("b", 4096), strings.Repeat("c", 4097)
	const all = "select ?1, ?2, ?3"
	tests := []struct {
		name, sql string
		args      []sqlite.Value
		columns   int
	}{
		{"every type", "select ?1, ?2, ?3, ?4, ?5", []sqlite.Value{integer(math.MinInt64), {Type: sqlite.TypeFloat, Real: math.Copysign(0, -1)}, text("a\x00å"), blob([]byte{0, 255}), {Type: sqlite.TypeNull}}, 5},
		{"empty values", all, []sqlite.Value{text(""), blob(nil), blob([]byte{})}, 3},
		{"only some of the columns", all, []sqlite.Value{text("a"), integer(1), text("b")}, 2},
		{"no value of the row", all, []sqlite.Value{text("a")}, 0},
		{"no row", "select ?1 where ?2", []sqlite.Value{integer(1), integer(0)}, 1},
		{"several rows", "select ?1 union all select 2 union all select 3", []sqlite.Value{text("first")}, 1},
		{"bytes that fill the room", all, []sqlite.Value{text(half), blob([]byte(half)), text("")}, 3},
		{"bytes of arguments beyond the room", all, []sqlite.Value{text(most), blob([]byte("x")), integer(7)}, 3},
		{"one long argument", all, []sqlite.Value{integer(7), text(more), blob([]byte(more))}, 3},
		{"bytes of a row beyond the room", "select ?1, ?1 || 'x', ?1 union all select 1, 2, 3", []sqlite.Value{text(half)}, 3},
		{"a row that just does not fit", "select ?1, 'x'", []sqlite.Value{text(most)}, 2},
		{"more than sixteen values", "select " + strings.Join(places, ", "), many, len(many)},
		{"a number that is no number", "select ?1", []sqlite.Value{{Type: sqlite.TypeFloat, Real: math.NaN()}}, 1},
		{"an argument beyond the parameters", "select ?1", []sqlite.Value{integer(1), integer(2)}, 1},
		{"a text beyond the limit", all, []sqlite.Value{integer(1), text(strings.Repeat("d", 20_001))}, 1},
		{"a failure of the first step", "select abs(?1)", []sqlite.Value{integer(math.MinInt64)}, 1},
		{"a failure of a later step", "select 1 union all select abs(?1)", []sqlite.Value{integer(math.MinInt64)}, 1},
		{"a constraint", "insert into t values (?1)", []sqlite.Value{integer(1)}, 0},
		{"a write", "insert into t values (?1) returning a, a + 1", []sqlite.Value{integer(2)}, 2},
	}

	// connect gives a connection with a table of one row, and the statement.
	connect := func(t *testing.T, sql string) *sqlite.Stmt {
		t.Helper()
		c, err := sqlite.Open(":memory:")
		is.NotError(t, err)
		is.NotError(t, c.SetLengthLimit(20_000))
		is.NotError(t, c.Exec("create table t (a int primary key) strict, without rowid"))
		is.NotError(t, c.Exec("insert into t values (1)"))
		s, err := c.Prepare(sql)
		is.NotError(t, err)
		t.Cleanup(func() {
			_ = s.Finalize()
			is.NotError(t, c.Close())
		})
		return s
	}
	say := func(values []sqlite.Value, rest ...any) string { return fmt.Sprintf("%#v %v", values, rest) }

	for _, test := range tests {
		t.Run("should give what the single calls give for "+test.name, func(t *testing.T) {
			a, b := connect(t, test.sql), connect(t, test.sql)
			for run := range 2 {
				// A row that is not there leaves what was in its place, and the second run finds no value of the first.
				got, expected := make([]sqlite.Value, test.columns), make([]sqlite.Value, test.columns)
				args := test.args
				if run == 1 {
					args = args[:len(args)-1]
				}
				rows, err := a.Run(args, got)
				expectedRows, expectedErr := slowRun(b, args, expected)
				if err != nil {
					// What is in place of the row then is not said.
					is.Equal(t, fmt.Sprint(expectedRows, expectedErr), fmt.Sprint(rows, err))
					is.Equal(t, fmt.Sprint(b.Finalize()), fmt.Sprint(a.Finalize()))
					return
				}
				is.Equal(t, say(expected, expectedRows, expectedErr), say(got, rows, err))
			}
		})

		t.Run("should start and go on as the single calls do for "+test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			for _, ctx := range []context.Context{context.Background(), ctx} {
				a, b := connect(t, test.sql), connect(t, test.sql)
				for run := range 2 {
					args := test.args
					if run == 1 {
						args = args[:len(args)-1]
					}
					for step := 0; ; step++ {
						got, expected := make([]sqlite.Value, test.columns), make([]sqlite.Value, test.columns)
						var ok, expectedOK bool
						var err, expectedErr error
						if step == 0 {
							ok, err = a.Start(ctx, args, got)
							expectedOK, expectedErr = slowStart(ctx, b, args, expected)
						} else {
							ok, err = a.StepRow(got)
							if expectedOK, expectedErr = b.Step(); expectedOK {
								b.Row(0, expected)
							}
						}
						is.Equal(t, say(expected, expectedOK, expectedErr), say(got, ok, err))
						if err != nil {
							return
						}
						if !ok {
							break
						}
					}
					is.NotError(t, b.Reset())
					b.ClearBindings()
				}
			}
		})
	}

	for _, test := range append(tests, []struct {
		name    string
		sql     string
		args    []sqlite.Value
		columns int
	}{
		{"no column", "select ?1 union all select 2", []sqlite.Value{integer(1)}, 0},
		{"rows of more bytes than the room together", "with recursive n(i) as (select 1 union all select i + 1 from n where i < 90) select i, printf('%0*d', i * 37 % 700, i), ?1 from n", []sqlite.Value{text("same")}, 3},
		{"long rows among short ones", "with recursive n(i) as (select 1 union all select i + 1 from n where i < 40) select i, iif(i % 7 in (0, 1), printf('%05000d', i), 'short') from n where i > ?1", []sqlite.Value{integer(6)}, 2},
		{"a failure after many rows", "with recursive n(i) as (select 1 union all select i + 1 from n where i < 50) select abs(iif(i = ?1, -9223372036854775808, i)) from n", []sqlite.Value{integer(20)}, 1},
	}...) {
		t.Run("should give the rows several at a time as one by one for "+test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			for _, ctx := range []context.Context{context.Background(), ctx} {
				for _, most := range []int{1, 2, 3, 8, sqlite.MaxBatch, 1000} {
					a, b := connect(t, test.sql), connect(t, test.sql)
					batch := sqlite.NewBatch()
				runs:
					for run := range 2 {
						args := test.args
						if run == 1 {
							args = args[:len(args)-1]
						}
						more, err := a.StartRows(ctx, args, batch, test.columns, most)
						for step, inBatch := 0, 0; ; step++ {
							got, expected := make([]sqlite.Value, test.columns), make([]sqlite.Value, test.columns)
							ok := batch.Next(got)
							for !ok && err == nil && more {
								inBatch = 0
								more, err = a.StepRows(batch, test.columns, most)
								ok = batch.Next(got)
							}
							if inBatch++; ok {
								is.True(t, inBatch <= min(most, sqlite.MaxBatch), fmt.Sprint(inBatch))
							}
							var expectedOK bool
							var expectedErr error
							if step == 0 {
								expectedOK, expectedErr = slowStart(ctx, b, args, expected)
							} else if expectedOK, expectedErr = b.Step(); expectedOK {
								b.Row(0, expected)
							}
							if ok {
								is.Equal(t, say(expected, expectedOK, expectedErr), say(got, ok, nil))
								continue
							}
							is.Equal(t, fmt.Sprint(expectedOK, expectedErr), fmt.Sprint(ok, err))
							if err != nil {
								break runs
							}
							break
						}
						is.NotError(t, b.Reset())
						b.ClearBindings()
					}
				}
			}
		})
	}

	t.Run("should keep the rows of a batch while its statement starts again with another", func(t *testing.T) {
		s := connect(t, "select 1, 'one' union all select 2, 'two'")
		batch := sqlite.NewBatch()
		more, err := s.StartRows(t.Context(), nil, batch, 2, 1)
		is.NotError(t, err)
		is.True(t, more)
		is.NotError(t, s.Reset())
		other, row := sqlite.NewBatch(), make([]sqlite.Value, 2)
		_, err = s.StartRows(t.Context(), nil, other, 2, 1)
		is.NotError(t, err)
		_, err = s.StepRows(other, 2, 1)
		is.NotError(t, err)
		is.True(t, batch.Next(row))
		is.Equal(t, "one", row[1].Text)
		is.True(t, !batch.Next(row))
	})

	t.Run("should read the rows after the first of a statement into a batch that another has left", func(t *testing.T) {
		left := connect(t, "select 1 union all select '"+strings.Repeat("x", 5000)+"' union all select 3")
		batch := sqlite.NewBatch()
		more, err := left.StartRows(t.Context(), nil, batch, 1, 4)
		is.NotError(t, err)
		is.True(t, more)
		// The second row, which does not fit in the batch, is still to be read.
		batch.Clear()
		s, row := connect(t, "select 1 union all select 2 union all select 3"), make([]sqlite.Value, 1)
		more, err = s.Start(t.Context(), nil, row)
		is.NotError(t, err)
		var got []int64
		for more {
			more, err = s.StepRows(batch, 1, 4)
			is.NotError(t, err)
			for batch.Next(row) {
				got = append(got, row[0].Integer)
			}
		}
		is.EqualSlice(t, []int64{2, 3}, got)
	})

	t.Run("should refuse a finalized statement", func(t *testing.T) {
		s := connect(t, "select 1")
		is.NotError(t, s.Finalize())
		var e *sqlite.Error
		_, err := s.Run(nil, nil)
		is.True(t, errors.As(err, &e) && e.Code == 21, fmt.Sprint(err))
		_, err = s.Start(t.Context(), nil, nil)
		is.True(t, errors.As(err, &e) && e.Code == 21, fmt.Sprint(err))
		_, err = s.StartRows(t.Context(), nil, sqlite.NewBatch(), 0, 1)
		is.True(t, errors.As(err, &e) && e.Code == 21, fmt.Sprint(err))
		_, err = s.StepRows(sqlite.NewBatch(), 0, 1)
		is.True(t, errors.As(err, &e) && e.Code == 21, fmt.Sprint(err))
	})
}

func TestConn_RunAll(t *testing.T) {
	long := strings.Repeat("x", 3000)
	tests := []struct {
		name    string
		sql     []string
		columns []int
		// until is that of each statement, and 0 for none.
		until []int64
	}{
		{"no statement", nil, nil, nil},
		{"a transaction", []string{"begin", "select 7, 'seven', x'07' from t", "pragma schema_version", "rollback"}, []int{0, 3, 1, 0}, nil},
		{"texts of several rows", []string{"select 'a', 'bb'", "select 'ccc' union all select 'd'", "select null, '', 'e'"}, []int{2, 1, 3}, nil},
		{"a row that is not there", []string{"select 1", "select 2 where 0", "select 3"}, []int{1, 1, 1}, nil},
		{"texts that fit only one by one", []string{"select '" + long + "', 1", "select '" + long + "', 2", "select 'x', 3"}, []int{2, 2, 2}, nil},
		{"a text that fits nowhere", []string{"select 1", "select '" + long + long + "' union all select 2", "select 'x'"}, []int{1, 1, 1}, nil},
		{"a failure in the middle", []string{"begin", "insert into t values (1)", "insert into t values (2)"}, []int{0, 0, 0}, nil},
		{"a failure of a later row", []string{"select 1", "select 1 union all select abs(-9223372036854775808)", "insert into t values (2)"}, []int{1, 1, 0}, nil},
		{"many statements", []string{"select 1", "select 2", "select 3", "select 4", "select 5", "select 6"}, []int{1, 1, 1, 1, 1, 1}, nil},
		{"a statement that is the last by its first value", []string{"begin", "select 7, 8", "insert into t values (2)"}, []int{0, 2, 0}, []int64{7, 7, 0}},
		{"a last statement of several rows", []string{"select 7 union all select 8", "insert into t values (2)"}, []int{1, 0}, []int64{7, 0}},
		{"the last statement of all", []string{"select 1", "select 7"}, []int{1, 1}, []int64{0, 7}},
		{"values that end nothing", []string{"select 8", "select 8, 7", "select 7.0", "select '7'", "select 7 where 0", "select 7", "select -7", "insert into t values (2)"}, []int{1, 2, 1, 1, 1, 0, 1, 0}, []int64{7, 7, 7, 7, 7, 7, 7, 0}},
		{"a last statement after a text that fits nowhere", []string{"select '" + long + long + "'", "select 7", "insert into t values (2)"}, []int{1, 1, 0}, []int64{7, 7, 0}},
		{"a last statement whose text fits nowhere", []string{"select 7, '" + long + long + "'", "insert into t values (2)"}, []int{2, 0}, []int64{7, 0}},
		{"a failure of the last statement", []string{"select 7 union all select abs(-9223372036854775808)", "insert into t values (2)"}, []int{1, 0}, []int64{7, 0}},
	}
	for _, test := range tests {
		t.Run("should give what the runs one by one give for "+test.name, func(t *testing.T) {
			var all [2]string
			for i := range all {
				c, err := sqlite.Open(":memory:")
				is.NotError(t, err)
				is.NotError(t, c.Exec("create table t (a int primary key) strict, without rowid"))
				is.NotError(t, c.Exec("insert into t values (1)"))
				runs := make([]sqlite.Run, len(test.sql))
				for j, sql := range test.sql {
					runs[j].First = make([]sqlite.Value, test.columns[j])
					if test.until != nil && test.until[j] != 0 {
						runs[j].Ends, runs[j].Until = true, test.until[j]
					}
					runs[j].Stmt, err = c.Prepare(sql)
					is.NotError(t, err)
				}
				var n int
				if i == 0 {
					n, err = c.RunAll(runs)
				} else {
					for n < len(runs) {
						run := &runs[n]
						if run.Rows, err = slowRun(run.Stmt, nil, run.First); err != nil {
							break
						}
						n++
						if run.Ends && run.Rows > 0 && len(run.First) > 0 && run.First[0].Type == sqlite.TypeInteger && run.First[0].Integer == run.Until {
							break
						}
					}
				}
				var b strings.Builder
				_, _ = fmt.Fprintln(&b, n, err, c.Autocommit())
				for _, run := range runs[:n] {
					_, _ = fmt.Fprintf(&b, "%v %#v\n", run.Rows, run.First)
				}
				for _, run := range runs {
					_, _ = fmt.Fprintln(&b, run.Stmt.Finalize())
				}
				s, err := c.Prepare("select count(*) from t")
				is.NotError(t, err)
				row := make([]sqlite.Value, 1)
				_, err = s.Run(nil, row)
				is.NotError(t, err)
				_, _ = fmt.Fprintln(&b, row[0].Integer)
				is.NotError(t, s.Finalize())
				is.NotError(t, c.Close())
				all[i] = b.String()
			}
			is.Equal(t, all[1], all[0])
		})
	}

	t.Run("should run the statements before a finalized one and refuse that", func(t *testing.T) {
		c, err := sqlite.Open(":memory:")
		is.NotError(t, err)
		defer func() { is.NotError(t, c.Close()) }()
		begin, err := c.Prepare("begin")
		is.NotError(t, err)
		gone, err := c.Prepare("select 1")
		is.NotError(t, err)
		is.NotError(t, gone.Finalize())
		n, err := c.RunAll([]sqlite.Run{{Stmt: begin}, {Stmt: gone}})
		var e *sqlite.Error
		is.True(t, errors.As(err, &e) && e.Code == 21, fmt.Sprint(err))
		is.Equal(t, 1, n)
		is.True(t, !c.Autocommit())
		// It is not reached after one that is the last.
		one, err := c.Prepare("select 1")
		is.NotError(t, err)
		n, err = c.RunAll([]sqlite.Run{{Stmt: one, First: make([]sqlite.Value, 1), Ends: true, Until: 1}, {Stmt: gone}})
		is.NotError(t, err)
		is.Equal(t, 1, n)
		is.NotError(t, one.Finalize())
		is.NotError(t, begin.Finalize())
	})
}

// The number tells whether another connection committed between two transactions only as long as this holds of SQLite: the
// pragma fixes the state whose number it gives.
func TestConn_dataVersion(t *testing.T) {
	for _, mode := range []string{"wal", "delete"} {
		t.Run("should fix the state of a transaction with the pragma as its first statement, and give another number after each commit of another connection, in the mode "+mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "test.db")
			one := func(c *sqlite.Conn, sql string) int64 {
				t.Helper()
				s, err := c.Prepare(sql)
				is.NotError(t, err)
				row := make([]sqlite.Value, 1)
				_, err = s.Run(nil, row)
				is.NotError(t, err)
				is.NotError(t, s.Finalize())
				return row[0].Integer
			}
			var conns [2]*sqlite.Conn
			for i := range conns {
				var err error
				conns[i], err = sqlite.Open(path)
				is.NotError(t, err)
				defer func() { is.NotError(t, conns[i].Close()) }()
				is.NotError(t, conns[i].Exec("pragma journal_mode = "+mode))
			}
			reads, writes := conns[0], conns[1]
			is.NotError(t, writes.Exec("create table t (a int) strict"))
			// The pragma is prepared once, before every transaction.
			kept, err := reads.Prepare("pragma main.data_version")
			is.NotError(t, err)
			defer func() { is.NotError(t, kept.Finalize()) }()
			number := func() int64 {
				t.Helper()
				row := make([]sqlite.Value, 1)
				_, err := kept.Run(nil, row)
				is.NotError(t, err)
				return row[0].Integer
			}
			const rows = "select count(*) from t"

			last := int64(-1)
			for i := range int64(5) {
				is.NotError(t, reads.Exec("begin"))
				n := number()
				is.True(t, n != last, "the number stayed after a commit")
				if mode == "wal" {
					is.NotError(t, writes.Exec("insert into t values (1)"))
				} else {
					// The transaction holds the lock of a reader, which keeps every commit out.
					var e *sqlite.Error
					err := writes.Exec("insert into t values (1)")
					is.True(t, errors.As(err, &e) && e.Code == 5, fmt.Sprint(err))
				}
				is.Equal(t, i, one(reads, rows))
				is.Equal(t, n, number())
				is.NotError(t, reads.Exec("commit"))
				if mode != "wal" {
					is.Equal(t, n, number())
					is.NotError(t, writes.Exec("insert into t values (1)"))
				}
				last = n
			}
		})
	}
}

func TestStmt_Run_failures(t *testing.T) {
	// A check of the older rows of a new column reads the file, and SQLite does not report a read of it that fails.
	for name, run := range map[string]func(c *sqlite.Conn, s *sqlite.Stmt) error{
		"run":  func(_ *sqlite.Conn, s *sqlite.Stmt) error { _, err := s.Run(nil, nil); return err },
		"all":  func(c *sqlite.Conn, s *sqlite.Stmt) error { _, err := c.RunAll([]sqlite.Run{{Stmt: s}}); return err },
		"step": func(_ *sqlite.Conn, s *sqlite.Stmt) error { _, err := s.StepRow(nil); return err },
		"start": func(_ *sqlite.Conn, s *sqlite.Stmt) error {
			_, err := s.Start(context.Background(), nil, nil)
			return err
		},
		"start with a context": func(_ *sqlite.Conn, s *sqlite.Stmt) error {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			_, err := s.Start(ctx, nil, nil)
			return err
		},
		"rows": func(_ *sqlite.Conn, s *sqlite.Stmt) error {
			_, err := s.StartRows(context.Background(), nil, sqlite.NewBatch(), 0, sqlite.MaxBatch)
			return err
		},
		"further rows": func(_ *sqlite.Conn, s *sqlite.Stmt) error {
			_, err := s.StepRows(sqlite.NewBatch(), 0, sqlite.MaxBatch)
			return err
		},
	} {
		t.Run("should give a failure of the disk that SQLite did not report, by "+name, func(t *testing.T) {
			v, err := faultvfs.New()
			is.NotError(t, err)
			defer func() { is.NotError(t, v.Close()) }()
			path := filepath.Join(t.TempDir(), "test.db")
			c, err := sqlite.OpenVFS(path, v.Name())
			is.NotError(t, err)
			for _, sql := range []string{
				"create table t1 (k int primary key, v text not null) strict",
				"insert into t1 with recursive n(i) as (select 1 union all select i + 1 from n where i < 100) select i, printf('%01024d', i) from n",
				"pragma wal_checkpoint(truncate)",
			} {
				is.NotError(t, c.Exec(sql))
			}
			is.NotError(t, c.Close())
			c, err = sqlite.OpenVFS(path, v.Name())
			is.NotError(t, err)
			defer func() { is.NotError(t, c.Close()) }()
			s, err := c.Prepare("alter table t1 add column w int not null default 7 check (w > 0)")
			is.NotError(t, err)
			v.Fail(faultvfs.Fault{Ops: faultvfs.Read, Files: faultvfs.MainDB, After: 8, Times: 1})
			err = run(c, s)
			is.Equal(t, 1, v.Failures())
			is.True(t, err != nil && strings.Contains(err.Error(), "which SQLite did not report"), fmt.Sprint(err))
			is.NotError(t, s.Finalize())
		})
	}
}
