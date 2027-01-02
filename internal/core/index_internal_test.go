package core

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
	"maragu.dev/s4ql/internal/sqlite/faultvfs"
)

func TestTable_checkIndexed(t *testing.T) {
	t.Run("should refuse to read the indexes of a table, to scan it, and to write a row of it before its indexes are read", func(t *testing.T) {
		// A table as a look-up without its indexes gives it. Each call refuses it before it uses its
		// connection or its transaction, which are empty here.
		tb := newTable(s4qlpb.CreateTable_builder{
			Table:      new("t1"),
			Columns:    []*s4qlpb.Column{s4qlpb.Column_builder{Name: new("k"), Type: new(s4qlpb.Type_TYPE_INT)}.Build()},
			PrimaryKey: []uint32{0},
		}.Build())
		key := []*s4qlpb.Value{s4qlpb.Value_builder{Integer: new(int64(1))}.Build()}
		c := &conn{}

		for name, call := range map[string]func() error{
			"index": func() error {
				_, err := tb.index("i")
				return err
			},
			"create indexes": func() error {
				_, err := c.indexMessages(tb)
				return err
			},
			"forget indexes": func() error {
				return (&Tx{}).forgetIndexes(tb)
			},
			"scan statement": func() error {
				_, _, err := tb.scanSQL(&sqlText{}, nil, IndexScan{}, bugs{})
				return err
			},
			"scan": func() error {
				for _, err := range c.scan(t.Context(), tb) {
					return err
				}
				return nil
			},
			"upsert": func() error {
				return c.upsert(tb, key, false, nil)
			},
			"insert": func() error {
				_, err := c.insert(tb, key, Conflict{})
				return err
			},
			"delete": func() error {
				_, err := c.delete(tb, key)
				return err
			},
		} {
			err := call()
			is.Error(t, ErrCacheVersion, err, name)
			is.Equal(t, `the cache is not one that this version of s4ql reads: the indexes of its table "t1" are used before they are read`, err.Error(), name)
		}

		// The same table with its indexes read, of which it has none.
		tb.primary, tb.indexed = "sqlite_autoindex_t1_1", true
		ix, err := tb.index("i")
		is.NotError(t, err)
		is.True(t, ix == nil)
		cis, err := c.indexMessages(tb)
		is.NotError(t, err)
		is.Equal(t, 0, len(cis))
		var q sqlText
		_, _, err = tb.scanSQL(&q, nil, IndexScan{}, bugs{})
		is.NotError(t, err)
		is.Equal(t, `select * from main."t1" indexed by "sqlite_autoindex_t1_1" order by "k"`, string(q.b))
	})
}

func TestTable_scanSQL(t *testing.T) {
	tb := newTable(s4qlpb.CreateTable_builder{
		Table: new("t"),
		Columns: []*s4qlpb.Column{
			s4qlpb.Column_builder{Name: new("k"), Type: new(s4qlpb.Type_TYPE_INT)}.Build(),
			s4qlpb.Column_builder{Name: new("a"), Type: new(s4qlpb.Type_TYPE_TEXT), Nullable: new(true)}.Build(),
			s4qlpb.Column_builder{Name: new("b"), Type: new(s4qlpb.Type_TYPE_INT)}.Build(),
		},
		PrimaryKey: []uint32{0},
	}.Build())
	tb.primary, tb.indexed = "sqlite_autoindex_t_1", true
	ix := &index{
		name:    "i",
		columns: []KeyColumn{{Position: 1, Descending: true}, {Position: 2}},
	}
	nullVal := s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build()
	v1 := s4qlpb.Value_builder{Integer: new(int64(1))}.Build()
	v9 := s4qlpb.Value_builder{Integer: new(int64(9))}.Build()
	va := s4qlpb.Value_builder{Text: new("a")}.Build()
	vz := s4qlpb.Value_builder{Text: new("z")}.Build()

	tests := []struct {
		name      string
		ix        *index
		scan      IndexScan
		bugs      bugs
		scanSQL   string
		countSQL  string
		args      []any
		wantSorts bool
	}{
		{
			name:     "should emit select and count SQL for a full scan by the primary key",
			scanSQL:  `select * from main."t" indexed by "sqlite_autoindex_t_1" order by "k"`,
			countSQL: `select count("k") from main."t" indexed by "sqlite_autoindex_t_1"`,
		},
		{
			name:     "should emit matching where clauses and args for an index scan with null equality, bounds, and backward",
			ix:       ix,
			scan:     IndexScan{Equal: []*s4qlpb.Value{nullVal}, Lower: Bound{Value: v1}, Upper: Bound{Value: v9, Open: true}, Backward: true},
			scanSQL:  `select * from main."t" indexed by "i" where "a" is null and "b" >= ?1 and "b" < ?2 order by "b" desc, "k" desc`,
			countSQL: `select count("k") from main."t" indexed by "i" where "a" is null and "b" >= ?1 and "b" < ?2`,
			args:     []any{v1, v9},
		},
		{
			name:     "should turn descending bounds in both select and count SQL under turnDescBound",
			ix:       ix,
			scan:     IndexScan{Lower: Bound{Value: va}, Upper: Bound{Value: vz, Open: true}},
			bugs:     bugs{turnDescBound: true},
			scanSQL:  `select * from main."t" indexed by "i" where "a" > ?1 and "a" <= ?2 order by "a" desc, "b", "k"`,
			countSQL: `select count("k") from main."t" indexed by "i" where "a" > ?1 and "a" <= ?2`,
			args:     []any{vz, va},
		},
		{
			name:      "should emit unary-plus select and order terms while count SQL keeps the index filter",
			ix:        ix,
			scan:      IndexScan{Equal: []*s4qlpb.Value{va}, Backward: true, Order: []KeyColumn{{Position: 2, Descending: true}}},
			scanSQL:   `select "k", "a", +"b" from main."t" indexed by "i" where "a" = ?1 order by +"b" desc, "k" desc`,
			countSQL:  `select count("k") from main."t" indexed by "i" where "a" = ?1`,
			args:      []any{va},
			wantSorts: true,
		},
		{
			name:     "should omit order by when Equal pins every column of the key",
			ix:       ix,
			scan:     IndexScan{Equal: []*s4qlpb.Value{va, v1, v9}},
			scanSQL:  `select * from main."t" indexed by "i" where "a" = ?1 and "b" = ?2 and "k" = ?3`,
			countSQL: `select count("k") from main."t" indexed by "i" where "a" = ?1 and "b" = ?2 and "k" = ?3`,
			args:     []any{va, v1, v9},
		},
		{
			name:     "should omit trailing primary key columns from order by under shortKey",
			ix:       ix,
			scan:     IndexScan{Equal: []*s4qlpb.Value{va}},
			bugs:     bugs{shortKey: true},
			scanSQL:  `select * from main."t" indexed by "i" where "a" = ?1 order by "b"`,
			countSQL: `select count("k") from main."t" indexed by "i" where "a" = ?1`,
			args:     []any{va},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var q sqlText
			args, sorts, err := tb.scanSQL(&q, test.ix, test.scan, test.bugs)
			is.NotError(t, err)
			is.Equal(t, test.scanSQL, string(q.b))
			is.Equal(t, test.wantSorts, sorts)
			is.EqualSlice(t, test.args, args)

			var count sqlText
			cargs := tb.countSQL(&count, test.ix, test.scan, test.bugs)
			is.Equal(t, test.countSQL, string(count.b))
			is.EqualSlice(t, test.args, cargs)
		})
	}

	t.Run("should fill a list of values up to a power of two with NULL, and with none of the values, which can be long", func(t *testing.T) {
		for n, want := range map[int]string{1: "9", 2: "1 9", 3: "1 2 9 null", 5: "1 2 3 4 9 null null null"} {
			scan := IndexScan{Order: []KeyColumn{{Position: 1}}}
			for i := range n - 1 {
				scan.In = append(scan.In, s4qlpb.Value_builder{Integer: new(int64(i + 1))}.Build())
			}
			scan.In = append(scan.In, v9)
			args, _, err := tb.scanSQL(&sqlText{}, nil, scan, bugs{})
			is.NotError(t, err)
			var got []string
			for _, a := range args {
				if v := a.(*s4qlpb.Value); v.HasNull() {
					got = append(got, "null")
				} else {
					got = append(got, fmt.Sprint(v.GetInteger()))
				}
			}
			is.Equal(t, want, strings.Join(got, " "))
		}
	})
}

// stepSort opens a connection of the cache through a VFS of faultvfs, with a length limit of 1000
// bytes and a table of 5,000 rows, and gives a function that runs the step of a sort of the table with
// ctx while the VFS fails as fault, checks that the limit of the connection is back after it, and
// gives the error of the step.
func stepSort(t *testing.T) func(ctx context.Context, fault faultvfs.Fault) error {
	t.Helper()
	vfs, err := faultvfs.New()
	is.NotError(t, err)
	t.Cleanup(func() { is.NotError(t, vfs.Close()) })
	c, err := openConn(sqlite.OpenVFS, filepath.Join(t.TempDir(), "cache.db"), Options{VFS: vfs.Name(), BusyTimeout: time.Second, LengthLimit: 1000})
	is.NotError(t, err)
	t.Cleanup(func() { is.NotError(t, c.close(false)) })
	// 5,000 rows of 900 bytes each are 4.5 MB, and SQLite sorts up to 2 MB, the size of its page
	// cache, in memory, and the rest in temporary files.
	is.NotError(t, c.exec("create table t (k int primary key, v int, b blob) strict, without rowid"))
	is.NotError(t, c.exec("with recursive c (x) as (select 0 union all select x + 1 from c where x < 4999) insert into t select x, (x * 7919) % 5000, randomblob(900) from c"))
	// tooLong makes a blob that is longer than the limit of the connection, and shorter than
	// SQLite's largest limit.
	tooLong := func() error {
		return c.query("select zeroblob(2000)", func(*sqlite.Stmt) error { return nil })
	}
	is.True(t, isTooBig(tooLong()))

	return func(ctx context.Context, fault faultvfs.Fault) error {
		t.Helper()
		s, err := c.prepare("select k, +v, b from t order by +v")
		is.NotError(t, err)
		vfs.Fail(fault)
		_, err = c.start(ctx, s.Stmt, nil, true, make([]sqlite.Value, 3))
		vfs.Fail(faultvfs.Fault{})
		_ = s.Finalize()
		is.True(t, isTooBig(tooLong()), "the limit of the connection is back")
		return err
	}
}

func TestConn_start(t *testing.T) {
	t.Run("should put the length limit of the connection back after the step of a sort, when it gives a row, and when SQLite cannot write the files of the sort", func(t *testing.T) {
		step := stepSort(t)
		is.NotError(t, step(t.Context(), faultvfs.Fault{}))
		err := step(t.Context(), faultvfs.Fault{Ops: faultvfs.Write, Files: faultvfs.Temp})
		is.True(t, classify(err) == kindLocal, fmt.Sprint(err))
	})
}
