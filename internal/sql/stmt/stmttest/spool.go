package stmttest

import (
	"fmt"
	"slices"
	"strconv"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// spool keeps SQLite's result expressions, literal spelling and aliases
// intact. LIMIT -1 prevents flattening the ordered input. A unary plus
// keeps an added tie-breaker from becoming a matching result expression:
// that would change which row supplies the sign of a zero.
func (p GroupPlan) spool(src string, q *stmt.Select, args []any, cols []TableColumn, back bool, maxRows int, query groupQuery) (GroupResult, error) {
	var r GroupResult
	read := termsSQL(cols, p.Key, len(p.Key))
	input := "(select * from " + Quote(q.Table.Value) + " order by " + read + " limit -1)"
	// The generated spooled queries use literals, including in scalars.
	// Their only strict failures are in grouping expressions. Check them
	// in access order before asking SQLite to aggregate any rows.
	if len(args) != 0 {
		return r, fmt.Errorf("unexpected parameters in spooled query %q", src)
	}
	if slices.ContainsFunc(q.GroupBy, func(e stmt.Expression) bool { return e.Kind == stmt.ExprDivide }) {
		rw := NewRowWalk(1_000_000_000)
		code, params := rw.Values(q.GroupBy, args)
		where, values := whereText(q.Where, nil, args)
		codes, err := query("select coalesce("+code+",0) from "+input+where, slices.Concat(params, values))
		if err != nil {
			return r, err
		}
		for i, s := range codes {
			n, err := strconv.Atoi(s)
			if err != nil {
				return r, err
			}
			if n > 0 {
				f := rw.Failure(n)
				r.KeyFailure = i + 1
				r.Failure = &f
				return r, nil
			}
		}
	}
	sql := src[q.Span.Start:q.Table.Offset] + input + src[q.Table.Offset+len(q.Table.Raw):q.Span.End]
	for i, b := range p.By[p.Explicit:] {
		var term string
		if p.Computed {
			e := q.GroupBy[b.Position]
			term = src[e.Span.Start:e.Span.End]
		} else {
			term = Quote(cols[b.Position].Name)
		}
		if len(q.OrderBy) == 0 && i == 0 {
			sql += " order by "
		} else {
			sql += ", "
		}
		sql += "+(" + term + ")"
		if b.Descending != back {
			sql += " desc"
		}
	}
	if maxRows == 1 && !q.Limited() {
		sql = "select * from (" + sql + ") limit 1"
	}
	sizes, err := query("select count(*) from ("+sql+")", nil)
	if err != nil {
		return r, fmt.Errorf("%s: %w", sql, err)
	}
	r.Rows, err = strconv.Atoi(sizes[0])
	if err != nil {
		return r, err
	}
	if r.Rows > maxRows {
		sql = fmt.Sprintf("select * from (%s) limit %d", sql, maxRows)
		r.Rows = maxRows
	}
	r.Groups = r.Rows
	if r.Rows > 0 {
		r.Queries = []GroupRow{{SQL: sql}}
	}
	return r, nil
}
