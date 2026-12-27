package stmt_test

import (
	"errors"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestRefusalOf(t *testing.T) {
	for _, test := range []struct{ name, what, want string }{
		{"should give the entry with the name", "BETWEEN", "BETWEEN"},
		{"should give the entry with the name before one with a wildcard", "… in a call of …", "… in a call of …"},
		{"should give the entry with a wildcard for the part of the statement", "a text in sum", "… in sum"},
		{"should give the longest entry of those with wildcards", "row_number over a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window",
			"row_number over a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window"},
		{"should give an entry with two wildcards", "parameters of two kinds, ? and :id", "parameters of two kinds, … and …"},
		{"should count no wildcard in the length of an entry", "left join without a lookup on x for the column y of type z", "left join without a lookup on …"},
		{"should give no entry for a part of a name", "BETWEEN and more", ""},
		{"should give no entry for another text", "no such form of any kind", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := ""
			if r := stmt.RefusalOf(test.what); r != nil {
				got = r.Name
			}
			is.Equal(t, test.want, got)
		})
	}

	t.Run("should give each entry for its own name", func(t *testing.T) {
		for _, r := range stmt.Refusals {
			is.Equal(t, r.Name, stmt.RefusalOf(r.Name).Name)
		}
	})
}

func TestRefusals(t *testing.T) {
	t.Run("should name each form once, in a clause that the page has", func(t *testing.T) {
		seen := map[string]bool{}
		clauses := map[string]bool{}
		for _, clause := range stmt.Clauses {
			clauses[clause] = true
		}
		for _, r := range stmt.Refusals {
			is.True(t, !seen[r.Name], r.Name)
			seen[r.Name] = true
			is.True(t, clauses[r.Clause], r.Clause)
		}
	})
}

func TestNotSupportedError(t *testing.T) {
	t.Run("should match ErrNotSupported and name the form and its offset, and nothing more", func(t *testing.T) {
		_, err := stmt.Check("select id from posts where views between 5 and 20")
		is.True(t, errors.Is(err, stmt.ErrNotSupported))
		is.Equal(t, "s4ql: not supported: BETWEEN (at offset 27)", err.Error())
	})
}
