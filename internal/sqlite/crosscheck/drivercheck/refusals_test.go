package drivercheck_test

import (
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// direct judges the outcome got of the call c of src, of the profile of the refusals, on o. The statement that a
// refusal says to write must give what the refused one gives in SQLite. A select, an update, and a delete have
// forms of every feature at once, which no model holds together, so SQLite runs the text, and the two outcomes are
// compared: the error, the columns with their types, and the rows, in order under an ORDER BY, which is total in
// each. It gives false for another statement, and what is wrong, or "".
func (p *pair) direct(src string, c call, runs [][]any, got outcome, o runner) (string, bool) {
	tb := p.tb
	tb.Helper()
	s, err := stmt.Check(src)
	if err != nil {
		return p.followStatement(src, runs[0], got, o), false
	}
	sel, isSelect := s.(*stmt.Select)
	switch s.(type) {
	case *stmt.Select, *stmt.Update, *stmt.Delete:
	default:
		return "", false
	}
	if slices.ContainsFunc(got.runs(), func(r outcome) bool { return strings.HasPrefix(r.err, wrongArguments) }) {
		return p.checkArguments(src, runs, got, o), true
	}
	if slices.ContainsFunc(runs, func(args []any) bool { return !reaches(src, args) }) {
		return "", false
	}
	if got.notSupported() {
		// Without the index that a rollback took away, or without the key of a body in its ORDER BY.
		for _, reason := range []string{" without a lookup on ", " whose rows can tie in the ORDER BY; "} {
			if strings.Contains(got.err, reason) {
				p.y.reached("refusals: refused by the schema:" + strings.TrimRight(reason, "; "))
				return "", true
			}
		}
		return fmt.Sprintf("%q: s4ql refuses it: %v", src, got), true
	}
	first := firstStatement(src)
	want := p.runSQLite(o, c, s, first, runs)
	got, want = p.poolAffected(s, got), p.poolAffected(s, want)
	if isSelect && sel.OrderBy != nil && got.failed == "" && !slices.Equal(got.rows, want.rows) {
		return fmt.Sprintf("%q with the arguments %#v: s4ql gives the rows %v in order, and SQLite %v", src, runs, got.rows, want.rows), true
	}
	if failure := p.matchQueryRow(src, c, s, first, runs, runs, got, &want, o); failure != "" {
		return failure, true
	}
	if got.full() != want.full() && !atPrepare(c, got, want) {
		return fmt.Sprintf("%q with the arguments %#v: s4ql gives\n%v\nand SQLite\n%v", src, runs, got.full(), want.full()), true
	}
	p.y.compared()
	p.y.reached("refusals: compared with SQLite")
	return "", true
}

// followStatement runs the refused statement src and the one that the message of its outcome got says to write
// on o, each on the same tables, and gives what differs in their rows and in the tables that they leave, or "".
func (p *pair) followStatement(src string, args []any, got outcome, o runner) string {
	p.tb.Helper()
	r := p.join.Refused
	if r == nil || src != r.Src || len(args) != len(r.Args) {
		return ""
	}
	if r.Table != "" && p.tx != nil && p.tx.oRows != nil {
		// SQLite aborts the rows that are open when a write is taken back.
		return ""
	}
	rewrite, arguments, ok := stmttest.FollowStatement(got.says, src, args)
	if !ok {
		p.countRefused("no statement: ")
		return ""
	}
	run := func(src string, args []any) (rows, table []string, failed string) {
		if r.Table == "" {
			rows, failed = p.answer(o, src, args)
		} else {
			p.tried(o, func(o runner) {
				if rows, failed = p.answer(o, src, args); failed == "" {
					table, _ = p.answer(o, "select * from "+r.Table, nil)
				}
			})
		}
		if !r.Ordered {
			slices.Sort(rows)
		}
		slices.Sort(table)
		return rows, table, failed
	}
	rows, table, failed := run(src, args)
	if strings.Contains(failed, "no such ") || strings.Contains(failed, "readonly") {
		// A rollback took away what it reads, or the transaction only reads.
		return ""
	}
	newRows, newTable, newFailed := run(rewrite, arguments)
	if failed == "" && stmttest.NamesMissingTable(src, newFailed) {
		return ""
	}
	if failed != newFailed || !slices.Equal(rows, newRows) || !slices.Equal(table, newTable) {
		return fmt.Sprintf("the refusal of %q with %#v says to write %q with %#v, for which SQLite gives %v, %v, %v, and for the refused one %v, %v, %v",
			src, args, rewrite, arguments, newRows, newTable, newFailed, rows, table, failed)
	}
	if strings.Contains(got.says, "; it is refused in turn for ") {
		p.countRefused("refused in turn: ")
	} else {
		p.countRefused("followed: ")
	}
	return ""
}

// countRefused counts the outcome of each form of the refused statement.
func (p *pair) countRefused(outcome string) {
	for _, form := range p.join.Refused.Forms {
		p.y.reached("refusals: " + outcome + form)
	}
}

// answer of SQLite on o to src, with the names of its columns as a row of their own, and its error, or "".
func (p *pair) answer(o runner, src string, args []any) ([]string, string) {
	p.tb.Helper()
	names, rows, err := p.namedRows(o, src, args)
	if err != nil {
		return nil, err.Error()
	}
	return append(rows, fmt.Sprintf("names: %q", names)), ""
}
