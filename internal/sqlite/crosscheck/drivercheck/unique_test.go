package drivercheck_test

import (
	"regexp"
	"slices"
	"strings"

	"maragu.dev/is"

	"maragu.dev/s4ql"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// inOrder is the update s of the text first, a statement alone, for SQLite to run on o with the arguments of the
// runs, made to change its rows in the order in which s4ql does: an update that sets a column of a unique set
// can fail in one order of its rows and not in another, and s4ql's is that of the access that its rules
// choose, where SQLite's planner chooses for itself. INDEXED BY makes it take the same. The
// order has nothing to say for another statement, whose text stays as it is.
func (p *pair) inOrder(s stmt.Statement, first string, runs [][]any, o runner) string {
	tb := p.tb
	tb.Helper()
	u, ok := s.(*stmt.Update)
	if !ok || !p.uniques || u.Subqueries != nil {
		return first
	}
	table, columns := p.columnsIn(o, u.Table.Value)
	if columns == nil || !stmttest.SetsUnique(u, columns, p.uniqueSets(table, columns, o)) {
		return first
	}
	// NOT INDEXED does nothing in a table without a rowid, whose key is an index that has a name.
	var key string
	is.NotError(tb, o.QueryRowContext(tb.Context(), "select name from pragma_index_list(?) where origin = 'pk'", table).Scan(&key))
	index, how := key, "of the key"
	for _, args := range runs {
		if u.Where == nil {
			break
		}
		// Of several runs, any that finds a row says which index it is, since their conditions are the same.
		sel, selArgs := stmttest.SelectOf(u, boundArgs(args))
		if sel == nil {
			continue
		}
		if a, ok := p.listedAccess(sel, selArgs, o); ok && a.Index != "" {
			index, how = a.Index, "of an index"
			break
		}
	}
	p.y.reached("unique: update run in the order of s4ql, by the access " + how)
	at := u.Table.Offset + len(u.Table.Raw)
	return first[:at] + " indexed by " + stmttest.Quote(index) + first[at:]
}

// orderedText is a text of several statements, of the given parts, some of which stand in another form than
// that of the text that they come from.
type orderedText struct {
	src   string
	parts []stmt.Part
	// failedAt gives the outcome of s4ql as that of the statement of a number, from 0, by which the error of a
	// text with numbers or names in place of a plain ? says which argument it is of. It is nil for a plain text.
	failedAt func(i int) outcome
}

// replace the text of the part at i, and move the spans of the parts after it.
func (t *orderedText) replace(i int, text string) {
	span := t.parts[i].Span
	t.src = t.src[:span.Start] + text + t.src[span.End:]
	more := len(text) - (span.End - span.Start)
	t.parts[i].Span.End += more
	for j := i + 1; j < len(t.parts); j++ {
		t.parts[j].Span.Start += more
		t.parts[j].Span.End += more
	}
}

// uniqueSets of the table of the name with the columns on o: its primary key, and then those of its
// constraints and unique indexes, in the order in which they were made.
func (p *pair) uniqueSets(table string, columns []stmttest.TableColumn, o runner) []stmttest.UniqueSet {
	tb := p.tb
	tb.Helper()
	sets := []stmttest.UniqueSet{{Columns: stmttest.KeyOf(columns)}}
	rows, err := o.QueryContext(tb.Context(), `select l.name, x.cid from sqlite_schema m, pragma_index_list(?1) l, pragma_index_info(l.name) x
		where m.name = l.name and l."unique" and l.origin <> 'pk' order by m.rowid, x.seqno`, table)
	is.NotError(tb, err)
	defer func() { is.NotError(tb, rows.Close()) }()
	for rows.Next() {
		var name string
		var position int
		is.NotError(tb, rows.Scan(&name, &position))
		if sets[len(sets)-1].Index != name {
			sets = append(sets, stmttest.UniqueSet{Index: name})
		}
		sets[len(sets)-1].Columns = append(sets[len(sets)-1].Columns, position)
	}
	is.NotError(tb, rows.Err())
	return sets
}

// uniqueOn gives the unique sets of a table on o beside its primary key, as [stmttest.OrderRule] asks for them.
func (p *pair) uniqueOn(o runner) func(table string, columns []stmttest.TableColumn) []stmttest.UniqueSet {
	return func(table string, columns []stmttest.TableColumn) []stmttest.UniqueSet {
		return p.uniqueSets(table, columns, o)[1:]
	}
}

// reachUnique counts what the write s, whose outcome is got, did with the unique sets of its table on o, as
// [stmttest.UniqueWrite] names it.
func (p *pair) reachUnique(s stmt.Statement, got outcome, o runner) {
	p.tb.Helper()
	name, _ := tableWhere(s)
	switch s := s.(type) {
	case *stmt.CreateIndex:
		if s.Unique {
			p.y.reached("unique: create unique index" + uniqueOutcome(got))
		}
		return
	case *stmt.Insert:
		name = s.Table
	}
	if name.Raw == "" {
		return
	}
	table, columns := p.columnsIn(o, name.Value)
	if columns == nil {
		return
	}
	if what := stmttest.UniqueWrite(s, columns, p.uniqueSets(table, columns, o)); what != "" {
		p.y.reached("unique: " + what + uniqueOutcome(got))
	}
}

// uniqueOutcome names how the outcome of a write ended.
func uniqueOutcome(got outcome) string {
	switch {
	case got.failed == "":
		return ""
	case strings.HasPrefix(got.err, "19/2067: "):
		return " that fails: UNIQUE constraint failed of a unique set"
	case strings.HasPrefix(got.err, "19/1555: "):
		return " that fails: UNIQUE constraint failed of the key"
	}
	return " that fails"
}

// advised reports whether err, an error of s4ql with SQLite's message and codes, may give the text of its
// error, which is the message and after it the advice for an update whose own order of rows made it fail, the
// foreign keys that the statement breaks and what mends them, or that for the ON CONFLICT of an insert of the rows
// of a select, and nothing else.
func advised(err error, e *s4ql.Error) bool {
	if err.Error() == e.Message {
		return true
	}
	if e.ExtendedCode == 787 {
		return advisedKeys.MatchString(err.Error())
	}
	if err.Error() == e.Message+"; write WHERE TRUE before the ON CONFLICT of an INSERT with SELECT, since an ON after the FROM is read as that of a join" {
		return e.ExtendedCode == 1 && strings.EqualFold(e.Message, `near "do": syntax error`)
	}
	if !slices.Contains([]int{1555, 2067}, e.ExtendedCode) {
		return false
	}
	if advice, ok := strings.CutPrefix(err.Error(), e.Message+"; the UPDATE changes the row that has these values after this one, and a foreign key holds for them at the end of each statement; "); ok {
		return advice == "no rewrite as one statement is known, as the table has no other primary key or unique NOT NULL column by which an INSERT with ON CONFLICT finds the row" || advisedUpsert.MatchString(advice)
	}
	advice, ok := strings.CutPrefix(err.Error(), e.Message+"; the UPDATE changes the row that has these values after this one; ")
	return ok && slices.Contains([]string{
		"write two in one transaction: where no value is negative before or after, SET n = -1 - (n + 1) in place of SET n = n + 1, and then SET n = -1 - n WHERE n < 0; otherwise give each row values that no row has, and then each row its new values, by its key",
		"write one in a transaction that gives each row values that no row has, and then one for each row, by its key, with its new values",
	}, advice)
}

// advisedUpsert is the advice for an update of a column of a foreign key whose own order of rows made it fail,
// where an upsert finds the row by another key.
var advisedUpsert = regexp.MustCompile(`(?s)^write INSERT with every column of each row and its new values, ON CONFLICT \(.+\) DO UPDATE SET .+ = excluded\..+, and put a row that gives values up before the one that takes them; where rows exchange values, put each of them first once more, with values that no row has$`)
