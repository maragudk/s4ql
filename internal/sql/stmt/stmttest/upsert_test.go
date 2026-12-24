package stmttest_test

import (
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestUpsertRefusals(t *testing.T) {
	columns := []stmttest.TableColumn{
		{Name: "k", Type: "INT", PrimaryKey: true},
		{Name: "v", Type: "INT", Nullable: true},
		{Name: "w", Type: "REAL", Nullable: true},
		{Name: "s", Type: "TEXT", Nullable: true},
	}

	t.Run("should give each refusal of the proposed row, of SET, and of WHERE, with excluded.c as a column of its type", func(t *testing.T) {
		for _, c := range []struct {
			src      string
			args     []any
			readOnly bool
			want     []string
		}{
			{"insert into t values (1, 2, 1.5, 'a') on conflict (k) do nothing", nil, false, nil},
			{"insert into t values (1, 2, 1.5, 'a') on conflict (k) do update set v = excluded.v + v, s = excluded.s where excluded.w > w", nil, false, nil},
			{"insert into t values (1, 'x', 1, 'a') on conflict (k) do nothing", nil, false, []string{"s4ql: not supported: a string literal for the column t.v of type INT"}},
			{"insert into t (k, w) values (1, ?) on conflict (k) do update set v = excluded.s, w = excluded.v + 1 where excluded.s = 1", []any{int64(1)}, false, []string{
				"s4ql: not supported: argument 1, which is an integer, for the column t.w of type REAL",
				"s4ql: not supported: the column excluded.s of type TEXT for the column t.v of type INT",
				"s4ql: not supported: an expression of type integer for the column t.w of type REAL",
				"s4ql: not supported: an integer literal compared with the column excluded.s of type TEXT",
			}},
			{"insert into t (k) values (1) on conflict (k) do update set v = excluded.s + 1 where v = excluded.w", nil, false, []string{
				"s4ql: not supported: column of type TEXT in arithmetic (at offset 63)",
				"s4ql: not supported: the column excluded.w of type REAL compared with the column t.v of type INT",
			}},
			{"insert into t (k) values (1) on conflict (k) do update set v = excluded.s", nil, true, nil},
			// Text, with excluded.c as a column of its type, as in an update.
			{"insert into t (k, s) values (1, 'a') on conflict (k) do update set s = s || lower(excluded.s) where hex(excluded.s) = s || 'b'", nil, false, nil},
			{"insert into t (k) values (1) on conflict (k) do update set s = lower(?) || excluded.s where ? = lower(s)", []any{nil, nil}, false, nil},
			{"insert into t (k) values (1) on conflict (k) do update set v = lower(excluded.s), s = excluded.v || 'a'", nil, false, []string{
				"s4ql: not supported: an expression of type text for the column t.v of type INT",
				"s4ql: not supported: column of type INT in a concatenation (at offset 86)",
			}},
			{"insert into t (k) values (1) on conflict (k) do update set s = hex(excluded.w) || ?", []any{int64(1)}, false, []string{
				"s4ql: not supported: column of type REAL in a call of hex (at offset 67)",
				"s4ql: not supported: argument 1 in a concatenation, which is an integer (at offset 82)",
			}},
			{"insert into t (k) values (1) on conflict (k) do update set s = 'a' where lower(excluded.s) = 1 and excluded.v = s || 'a'", nil, false, []string{
				"s4ql: not supported: an integer literal compared with an expression of type text",
				"s4ql: not supported: an expression of type text compared with the column excluded.v of type INT",
			}},
			{"insert into t (k) values (1) on conflict (k) do update set s = 'a' where excluded.s || 'a' = excluded.v + 1", nil, false, []string{
				"s4ql: not supported: an expression of type integer compared with an expression of type text",
			}},
			{"insert into t (k) values (1) on conflict (k) do update set s = lower(excluded.v)", nil, true, nil},
			// Missing RHS columns in DO UPDATE SET are skipped without panicking.
			{"insert into t (k) values (1) on conflict (k) do update set v = excluded.missing", nil, false, nil},
			{"insert into t (k) values (1) on conflict (k) do update set v = missing + 1, w = excluded.v + 1", nil, false, []string{
				"s4ql: not supported: an expression of type integer for the column t.w of type REAL",
			}},
			{"insert into t (k) values (1) on conflict (k) do update set s = lower(excluded.missing)", nil, false, nil},
		} {
			s, err := stmt.Check(c.src)
			is.NotError(t, err, c.src)
			is.EqualSlice(t, c.want, stmttest.UpsertRefusals("t", columns, s.(*stmt.Insert), c.args, c.readOnly), c.src)
		}
	})

	t.Run("should suppress proposed-row type refusals when NOT NULL fails while keeping DO UPDATE refusals", func(t *testing.T) {
		notNullColumns := []stmttest.TableColumn{
			{Name: "k", Type: "INT", PrimaryKey: true},
			{Name: "v", Type: "INT"},
			{Name: "w", Type: "REAL", Nullable: true},
			{Name: "s", Type: "TEXT", Nullable: true},
			{Name: "d", Type: "INT", Default: "0"},
		}
		for _, c := range []struct {
			src  string
			args []any
			want []string
		}{
			// Positive control: omitted NOT NULL column with non-null default does not suppress proposed-row refusal.
			{"insert into t (k, v, w) values (1, 2, 'bad') on conflict (k) do nothing", nil, []string{
				"s4ql: not supported: a string literal for the column t.w of type REAL",
			}},
			// Explicit NULL literal in NOT NULL column alongside mistyped column.
			{"insert into t (k, v, w) values (1, null, 'bad') on conflict (k) do nothing", nil, nil},
			// With DO UPDATE every refusal comes before anything is computed, so the proposed row is refused
			// before its NOT NULL.
			{"insert into t (k, v, w) values (1, null, 'bad') on conflict (k) do update set s = 1 where excluded.s = 1", nil, []string{
				"s4ql: not supported: a string literal for the column t.w of type REAL",
				"s4ql: not supported: an integer literal for the column t.s of type TEXT",
				"s4ql: not supported: an integer literal compared with the column excluded.s of type TEXT",
			}},
			// Explicit NULL argument in NOT NULL column alongside mistyped column.
			{"insert into t (k, v, w) values (1, ?, 'bad') on conflict (k) do nothing", []any{nil}, nil},
			// Primary-key NULL alongside mistyped column.
			{"insert into t (k, v, w) values (null, 1, 'bad') on conflict (k) do nothing", nil, nil},
			{"insert into t (k, v, w) values (?, 1, 'bad') on conflict (k) do update set s = excluded.v", []any{nil}, []string{
				"s4ql: not supported: a string literal for the column t.w of type REAL",
				"s4ql: not supported: the column excluded.v of type INT for the column t.s of type TEXT",
			}},
			// Omitted NOT NULL column without default alongside mistyped column.
			{"insert into t (k, w) values (1, 'bad') on conflict (k) do nothing", nil, nil},
			{"insert into t (k, w) values (1, 'bad') on conflict (k) do update set v = excluded.s where excluded.w = 'x'", nil, []string{
				"s4ql: not supported: a string literal for the column t.w of type REAL",
				"s4ql: not supported: the column excluded.s of type TEXT for the column t.v of type INT",
				"s4ql: not supported: a string literal compared with the column excluded.w of type REAL",
			}},
		} {
			s, err := stmt.Check(c.src)
			is.NotError(t, err, c.src)
			is.EqualSlice(t, c.want, stmttest.UpsertRefusals("t", notNullColumns, s.(*stmt.Insert), c.args, false), c.src)
		}
	})

	t.Run("should return nil without panicking when the argument count does not match the parameters", func(t *testing.T) {
		for _, c := range []struct {
			src  string
			args []any
		}{
			{"insert into t (k, w) values (1, ?) on conflict (k) do nothing", nil},
			{"insert into t (k, w) values (1, ?) on conflict (k) do update set v = ? where w = ?", []any{int64(1)}},
			{"insert into t (k, w) values (1, 'bad') on conflict (k) do update set v = ?", nil},
			{"insert into t (k, w) values (1, 'bad') on conflict (k) do update set v = 1 where w = ?", nil},
			{"insert into t (k, w) values (1, 'bad') on conflict (k) do update set v = excluded.s", []any{int64(1)}},
		} {
			s, err := stmt.Check(c.src)
			is.NotError(t, err, c.src)
			got := stmttest.UpsertRefusals("t", columns, s.(*stmt.Insert), c.args, false)
			is.EqualSlice(t, nil, got, c.src)
			is.True(t, got == nil, c.src)
		}
	})

	t.Run("should give the query of the quirk of an operator of DO UPDATE, on the row of the conflict where the operator has a column", func(t *testing.T) {
		src := "insert into t (k, v) values (?, 3) on conflict (k) do update set v = excluded.v * ? where v > 0 and excluded.v + v < 9"
		s, err := stmt.Check(src)
		is.NotError(t, err)
		insert := s.(*stmt.Insert)
		sites := stmttest.UpsertSites(insert.Conflict)
		is.Equal(t, 2, len(sites))
		q, args := stmttest.UpsertQuirkQuery(insert, src, []string{"k"}, sites[0], sites[0].Root, expr.ErrOverflow, []any{int64(1), int64(2)})
		is.Equal(t, `insert into t (k, v) values (?, 3) on conflict ("k") do update set "k" = "k" where "v" > ? and (excluded."v" + "v") < ? and typeof(excluded."v") = 'integer' and typeof(?) = 'integer' and typeof((excluded."v" * ?)) = 'real' returning 1`, q)
		is.EqualSlice(t, []any{int64(1), int64(0), int64(9), int64(2), int64(2)}, args)
		q, _ = stmttest.UpsertQuirkQuery(insert, src, []string{"k"}, sites[1], sites[1].Root, expr.ErrOverflow, []any{int64(1), int64(2)})
		is.Equal(t, `insert into t (k, v) values (?, 3) on conflict ("k") do update set "k" = "k" where "v" > ? and typeof(excluded."v") = 'integer' and typeof("v") = 'integer' and typeof((excluded."v" + "v")) = 'real' returning 1`, q)
	})
}

func TestUpsertRowRule(t *testing.T) {
	columns := []stmttest.TableColumn{
		{Name: "k", Type: "INT", PrimaryKey: true},
		{Name: "n", Type: "INT"},
		{Name: "v", Type: "INT", Nullable: true},
		{Name: "w", Type: "REAL", Nullable: true},
		{Name: "d", Type: "INT", Default: "7"},
		{Name: "z", Type: "INT", Default: "null"},
	}

	tests := []struct {
		name string
		src  string
		args []any
		want string
	}{
		{
			name: "valid row with DO NOTHING",
			src:  "insert into t (k, n, v, w, z) values (1, 2, null, 1.5, 3) on conflict (k) do nothing",
			want: "",
		},
		{
			name: "valid row with DO UPDATE ignores mistyped DO UPDATE SET",
			src:  "insert into t (k, n, v, w, z) values (1, 2, ?, 1.5, 3) on conflict (k) do update set v = 'bad'",
			args: []any{int64(4)},
			want: "",
		},
		{
			name: "mistyped literal with DO NOTHING and no NOT NULL failure",
			src:  "insert into t (k, n, w, z) values (1, 2, 'bad', 3) on conflict (k) do nothing",
			want: "s4ql: not supported: a string literal for the column t.w of type REAL",
		},
		{
			name: "mistyped argument with DO UPDATE reports first mistyped column in table order",
			src:  "insert into t (w, v, k, n, z) values ('bad', ?, 1, 2, 3) on conflict (k) do update set v = excluded.v",
			args: []any{1.5},
			want: "s4ql: not supported: argument 1, which is a real, for the column t.v of type INT",
		},
		{
			name: "DO NOTHING suppresses proposed-row refusal when explicit NULL hits NOT NULL column",
			src:  "insert into t (k, n, w, z) values (1, null, 'bad', 3) on conflict (k) do nothing",
			want: "",
		},
		{
			name: "DO UPDATE keeps proposed-row refusal when explicit NULL hits NOT NULL column",
			src:  "insert into t (k, n, w, z) values (1, null, 'bad', 3) on conflict (k) do update set v = 1",
			want: "s4ql: not supported: a string literal for the column t.w of type REAL",
		},
		{
			name: "DO NOTHING suppresses proposed-row refusal when nil argument hits NOT NULL column",
			src:  "insert into t (k, n, w, z) values (1, ?, 'bad', 3) on conflict (k) do nothing",
			args: []any{nil},
			want: "",
		},
		{
			name: "DO UPDATE keeps proposed-row refusal when nil argument hits NOT NULL column",
			src:  "insert into t (k, n, w, z) values (1, ?, 'bad', 3) on conflict (k) do update set v = 1",
			args: []any{nil},
			want: "s4ql: not supported: a string literal for the column t.w of type REAL",
		},
		{
			name: "DO NOTHING suppresses proposed-row refusal when primary key is NULL",
			src:  "insert into t (k, n, w, z) values (null, 1, 'bad', 3) on conflict (k) do nothing",
			want: "",
		},
		{
			name: "DO UPDATE keeps proposed-row refusal when primary key is NULL",
			src:  "insert into t (k, n, w, z) values (null, 1, 'bad', 3) on conflict (k) do update set v = 1",
			want: "s4ql: not supported: a string literal for the column t.w of type REAL",
		},
		{
			name: "DO NOTHING suppresses proposed-row refusal when omitted NOT NULL column has no default",
			src:  "insert into t (k, w, z) values (1, 'bad', 3) on conflict (k) do nothing",
			want: "",
		},
		{
			name: "DO UPDATE keeps proposed-row refusal when omitted NOT NULL column has no default",
			src:  "insert into t (k, w, z) values (1, 'bad', 3) on conflict (k) do update set v = 1",
			want: "s4ql: not supported: a string literal for the column t.w of type REAL",
		},
		{
			name: "DO NOTHING suppresses proposed-row refusal when omitted NOT NULL column has DEFAULT NULL",
			src:  "insert into t (k, n, w) values (1, 2, 'bad') on conflict (k) do nothing",
			want: "",
		},
		{
			name: "DO UPDATE keeps proposed-row refusal when omitted NOT NULL column has DEFAULT NULL",
			src:  "insert into t (k, n, w) values (1, 2, 'bad') on conflict (k) do update set v = 1",
			want: "s4ql: not supported: a string literal for the column t.w of type REAL",
		},
		{
			name: "omitted NOT NULL column with non-null default does not suppress refusal for DO NOTHING",
			src:  "insert into t (k, n, w, z) values (1, 2, 1, 3) on conflict (k) do nothing",
			want: "s4ql: not supported: an integer literal for the column t.w of type REAL",
		},
		{
			name: "too few arguments returns empty string without panicking",
			src:  "insert into t (k, n, w, z) values (1, 2, ?, 3) on conflict (k) do nothing",
			args: nil,
			want: "",
		},
		{
			name: "too few arguments across VALUES and DO UPDATE returns empty string without panicking",
			src:  "insert into t (k, n, w, z) values (1, 2, 'bad', 3) on conflict (k) do update set v = ? where w = ?",
			args: []any{int64(1)},
			want: "",
		},
		{
			name: "too many arguments returns empty string without panicking",
			src:  "insert into t (k, n, w, z) values (1, 2, 'bad', 3) on conflict (k) do update set v = 1",
			args: []any{int64(1)},
			want: "",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err, test.src)
			is.Equal(t, test.want, stmttest.UpsertRowRule("t", columns, s.(*stmt.Insert), test.args), test.src)
		})
	}
}

func TestUpsertConflictQuery(t *testing.T) {
	t.Run("should rewrite an upsert with its VALUES arguments as DO NOTHING", func(t *testing.T) {
		src := "insert into t (k, v) values (?, ?) on conflict (k) do update set v = ?"
		s, err := stmt.Check(src)
		is.NotError(t, err)
		q, args := stmttest.UpsertConflictQuery(s.(*stmt.Insert), src, []string{"k"}, []any{int64(1), int64(2), int64(3)})
		is.Equal(t, `insert into t (k, v) values (?, ?) on conflict ("k") do nothing`, q)
		is.EqualSlice(t, []any{int64(1), int64(2)}, args)
	})

	t.Run("should return empty without panicking on a plain insert without ON CONFLICT", func(t *testing.T) {
		for _, src := range []string{
			"insert into t (k, v) values (1, 2)",
			"  insert into t (k, v) values (1, 2)",
		} {
			s, err := stmt.Check(src)
			is.NotError(t, err, src)
			q, args := stmttest.UpsertConflictQuery(s.(*stmt.Insert), src, []string{"k"}, nil)
			is.Equal(t, "", q, src)
			is.True(t, args == nil, src)
		}
	})

	t.Run("should return empty without panicking when args are shorter than the VALUES parameters", func(t *testing.T) {
		src := "insert into t (k, v) values (?, ?) on conflict (k) do nothing"
		s, err := stmt.Check(src)
		is.NotError(t, err)
		q, args := stmttest.UpsertConflictQuery(s.(*stmt.Insert), src, []string{"k"}, []any{int64(1)})
		is.Equal(t, "", q)
		is.True(t, args == nil)
	})
}
