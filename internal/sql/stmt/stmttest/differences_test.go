package stmttest_test

import (
	"slices"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// Of the entries that share an excuse, each holds for its own difference alone.
func TestDifference_Holds(t *testing.T) {
	rows := stmttest.Given{Rows: []string{"1"}}
	failed := func(message string) stmttest.Given {
		return stmttest.Given{Err: stmttest.GivenEvaluation, Message: message}
	}
	for _, test := range []struct {
		name, id string
		o        stmttest.Observed
	}{
		{"an overflow of an operator with a column as that of one without", "constants-first",
			stmttest.Observed{Src: "select k + 9223372036854775807 from t", Ours: failed("s4ql: integer overflow in + (at offset 7)"), Theirs: rows}},
		{"an infinite real beside a CAST as a text that is none", "text-that-is-none",
			stmttest.Observed{Src: "select 1e308 * r, cast(k as text) from r", Ours: failed("s4ql: real result that is not finite in * (at offset 7)"), Theirs: rows}},
		{"an error of the columns of an IN for a statement without one", "unread-set-columns",
			stmttest.Observed{Src: "select 1", Ours: stmttest.Given{Err: "1/1: sub-select returns 2 columns - expected 1"}, Theirs: rows}},
		{"an error of a document for a statement without one", "json-by-plan",
			stmttest.Observed{Src: "select 1", Ours: stmttest.Given{Err: "1/1: malformed JSON"}, Theirs: rows}},
		{"an overflow of the select of an insert that SQLite runs", "select-before-write",
			stmttest.Observed{Src: "insert into t select sum(k) from t", Ours: stmttest.Given{Err: stmttest.GivenOverflow}, Theirs: stmttest.Given{}}},
		{"a broken constraint of s4ql's for another one of SQLite's", "select-before-write",
			stmttest.Observed{Src: "insert into t select k from t", Ours: stmttest.Given{Err: "19/1299: NOT NULL constraint failed: t.k"}, Theirs: stmttest.Given{Err: "19/1555: UNIQUE constraint failed: t.k"}}},
	} {
		t.Run("should not take "+test.name, func(t *testing.T) {
			all := stmttest.Differences()
			at := slices.IndexFunc(all, func(d stmttest.Difference) bool { return d.ID == test.id })
			is.True(t, at >= 0, test.id)
			is.True(t, !all[at].Holds(test.o))
		})
	}
}
