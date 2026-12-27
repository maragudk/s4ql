package stmttest

import (
	"slices"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// GroupsRepeated reports whether the select q groups by two names that its body gives one value, and numbers nothing.
// SQLite's record of a row then has the value twice. It is the only thing in q that a length can be too long for where
// each value fits, but for the record of a finished group where q has an ORDER BY: see [Unordered].
func GroupsRepeated(q *stmt.Select) bool {
	if q.HasWindow() {
		return false
	}
	var values []string
	for _, e := range q.GroupBy {
		value, _ := valueIn(q, aliased(q, e))
		if slices.Contains(values, value) {
			return true
		}
		values = append(values, value)
	}
	return false
}
