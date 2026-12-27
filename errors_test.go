package s4ql_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql"
	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/refusaltest"
)

func TestError(t *testing.T) {
	t.Run("should give SQLite's error with its result code, its extended result code, and its message, however the statement is run", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t1, insert1)

		cases := []struct {
			name string
			src  string
			want s4ql.Error
			// atPrepare is set for an error that comes when the statement is prepared.
			atPrepare bool
		}{
			{name: "a key that exists", src: insert1,
				want: s4ql.Error{Code: 19, ExtendedCode: 1555, Message: "UNIQUE constraint failed: t1.v1"}},
			{name: "a table that exists", src: `create table "T1" (x int primary key) strict, without rowid`,
				want: s4ql.Error{Code: 1, ExtendedCode: 1, Message: `table "T1" already exists`}},
			{name: "no table to read", src: "select * from t2",
				want: s4ql.Error{Code: 1, ExtendedCode: 1, Message: "no such table: t2"}},
			{name: "no table to write", src: "insert into t2 (v1) values (1)",
				want: s4ql.Error{Code: 1, ExtendedCode: 1, Message: "no such table: t2"}},
			{name: "no table to drop", src: "drop table t2",
				want: s4ql.Error{Code: 1, ExtendedCode: 1, Message: "no such table: t2"}},
			{name: "no column", src: "insert into t1 (v2) values (1)",
				want: s4ql.Error{Code: 1, ExtendedCode: 1, Message: "table t1 has no column named v2"}},
			{name: "a syntax error", src: "select * frm t1", atPrepare: true,
				want: s4ql.Error{Code: 1, ExtendedCode: 1, Message: `near "frm": syntax error`}},
			{name: "a syntax error in SQL that is not supported", src: "select * from t1 where", atPrepare: true,
				want: s4ql.Error{Code: 1, ExtendedCode: 1, Message: "incomplete input"}},
		}
		for _, c := range cases {
			check := func(how string, err error) {
				t.Helper()
				got, ok := errors.AsType[*s4ql.Error](failed(t, err))
				is.True(t, ok, c.name+", "+how+": "+err.Error())
				is.Equal(t, c.want, *got, c.name+", "+how)
				is.Equal(t, c.want.Message, err.Error(), c.name+", "+how)
				for _, sentinel := range []error{s4ql.ErrNotSupported, s4ql.ErrNotServing, s4ql.ErrOutcomeUnknown, s4ql.ErrStopped, s4ql.ErrTooLarge} {
					is.True(t, !errors.Is(err, sentinel), c.name+", "+how+": "+sentinel.Error())
				}
			}
			_, err := db.ExecContext(t.Context(), c.src)
			check("Exec", err)
			_, err = db.QueryContext(t.Context(), c.src)
			check("Query", err)
			check("QueryRow", db.QueryRowContext(t.Context(), c.src).Scan(new(int64)))

			// A syntax error comes when the statement is prepared, and every other error when it is run.
			prepared, err := db.PrepareContext(t.Context(), c.src)
			if c.atPrepare {
				check("Prepare", err)
				continue
			}
			is.NotError(t, err, c.name)
			_, err = prepared.ExecContext(t.Context())
			check("Stmt.Exec", err)
			_, err = prepared.QueryContext(t.Context())
			check("Stmt.Query", err)
			is.NotError(t, prepared.Close())
		}
		is.EqualSlice(t, []int64{1}, values(t, db, select1))
		readersFree(t, db)
	})

	t.Run("should keep an error of the context apart from the errors of the instance", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t1, insert1)

		// The context ends while the rows are read: database/sql gives its error for the rows.
		ctx, cancel := context.WithCancel(t.Context())
		rows, err := db.QueryContext(ctx, select1)
		is.NotError(t, err)
		cancel()
		for rows.Next() {
		}
		err = failed(t, rows.Err())
		is.Error(t, context.Canceled, err)
		for _, sentinel := range []error{s4ql.ErrNotSupported, s4ql.ErrNotServing, s4ql.ErrOutcomeUnknown, s4ql.ErrStopped, s4ql.ErrTooLarge, sql.ErrNoRows} {
			is.True(t, !errors.Is(err, sentinel), sentinel.Error())
		}
		readersFree(t, db)
	})

	t.Run("should give the engine's errors of arguments with their messages, an argument it does not support as not supported", func(t *testing.T) {
		for _, n := range []int{0, 2} {
			err := s4ql.PublicError(engine.Check("insert into t1 (v1) values (?)", n))
			is.Equal(t, engine.Check("insert into t1 (v1) values (?)", n).Error(), err.Error())
			for _, sentinel := range []error{s4ql.ErrNotSupported, s4ql.ErrNotServing, s4ql.ErrOutcomeUnknown, s4ql.ErrStopped, s4ql.ErrTooLarge} {
				is.True(t, !errors.Is(err, sentinel), sentinel.Error())
			}
		}
		cause := fmt.Errorf("%w: argument 1, which is a real that is not a number", stmt.ErrNotSupported)
		err := s4ql.PublicError(cause)
		is.Error(t, s4ql.ErrNotSupported, err)
		is.Error(t, cause, err)
		is.Equal(t, "s4ql: not supported: argument 1, which is a real that is not a number", err.Error())
	})

	t.Run("should give a commit object that is too large and rows that are open in a transaction their public errors", func(t *testing.T) {
		tooLarge := fmt.Errorf("%w: %w", engine.ErrTooLarge, fmt.Errorf("commit: %w", core.ErrTooLarge))
		err := s4ql.PublicError(tooLarge)
		is.Error(t, s4ql.ErrTooLarge, err)
		is.Equal(t, "s4ql: the transaction is too large to commit: commit: the commit object is too large for the store", err.Error())
		for _, sentinel := range []error{s4ql.ErrNotSupported, s4ql.ErrNotServing, s4ql.ErrOutcomeUnknown, s4ql.ErrStopped} {
			is.True(t, !errors.Is(err, sentinel), sentinel.Error())
		}

		err = s4ql.PublicError(engine.ErrRowsOpen)
		is.Equal(t, "a statement while the rows of a query of a transaction on its connection are open", notSupported(t, err))
		is.True(t, !errors.Is(err, s4ql.ErrTooLarge))
	})

	t.Run("should give SQLite's message alone as the text of the error, for an update whose own order of rows meets a unique value and for a foreign key", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, "create table t2 (k int primary key, n int unique) strict, without rowid", "insert into t2 values (1, 1), (2, 2)")
		check := func(db *sql.DB, src string, extended int, message string) {
			t.Helper()
			_, err := db.ExecContext(t.Context(), src)
			got, ok := errors.AsType[*s4ql.Error](failed(t, err))
			is.True(t, ok)
			is.Equal(t, fmt.Sprint("19/", extended, ": ", message), fmt.Sprint(got.Code, "/", got.ExtendedCode, ": ", got.Message))
			is.Equal(t, message, err.Error())
		}
		const failed = "UNIQUE constraint failed: t2.n"
		check(db, "insert into t2 values (3, 1)", 2067, failed)
		check(db, "update t2 set n = n + 1", 2067, failed)
		exec(t, db, "create table t3 (k int primary key, n int references t2 (n)) strict, without rowid", "insert into t3 values (1, 1)")
		check(db, "insert into t3 values (2, 9)", 787, "FOREIGN KEY constraint failed")
		check(db, "delete from t2", 787, "FOREIGN KEY constraint failed")
		exec(t, db, "create unique index t2k on t2 (n desc, k)")
		is.NotError(t, db.Close())

		// An instance that replays the log enforces them too.
		b := w.serve(t, "b")
		check(b, "insert into t2 values (3, 1)", 2067, failed)
		is.Equal(t, "k INT, n INT: 2 2", rowsText(t, b, "select * from t2 where n = 2"))
		exec(t, b, "insert into t2 values (3, 1), (4, 4) on conflict (n) do nothing")
		is.Equal(t, "k INT, n INT: 1 1; 2 2; 4 4", rowsText(t, b, "select * from t2 order by k"))
	})
}

func TestErrNotSupported(t *testing.T) {
	t.Run("should refuse the example of each form in the catalogue with the name of the form alone, over the tables of its page", func(t *testing.T) {
		db := newWorld(t).serve(t, "a")
		exec(t, db, refusaltest.Tables)
		for _, r := range stmt.Refusals {
			if r.Example == "" {
				continue
			}
			var err error
			if r.Name == "second statement" {
				// Exec takes several.
				_, err = db.QueryContext(t.Context(), r.Example)
			} else {
				_, err = db.ExecContext(t.Context(), r.Example)
			}
			is.True(t, err != nil, r.Example)
			what, _, _ := strings.Cut(notSupported(t, err), " (at offset ")
			found := stmt.RefusalOf(what)
			is.True(t, found != nil, r.Example, what)
			is.Equal(t, r.Name, found.Name, r.Example, what)
		}
	})
}
