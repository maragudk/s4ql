package stmttest

import (
	"cmp"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// DistinctModel is a SELECT DISTINCT by s4ql's rules. SQLite gives the rows that the statement visits,
// each with its select list, in the order in which s4ql visits them and with the errors of s4ql, by a
// query without DISTINCT, ORDER BY, and LIMIT. The model drops the duplicates and sorts the rest here,
// so that it shares nothing with the DISTINCT of SQLite or with that of the engine.
type DistinctModel struct {
	q    *stmt.Select
	args []any
	// visits is the statement without DISTINCT, ORDER BY, and LIMIT.
	visits *JoinModel
	joined bool
	// columns are the result columns, with * as the columns that it stands for.
	columns []distinctColumn
	// by holds the terms of the ORDER BY that order something, each a column of the result, once.
	by    []distinctTerm
	limit int64 // -1 for none
	// apart is whether the order under the LIMIT is known to leave no two rows tied.
	apart bool

	refusal string
	// needs are the names of the unique indexes that tell the rows apart under the LIMIT, as [JoinModel.Needs].
	needs string
	// refusedAt is the offset of the refusal, or 0 for that of a join, which has none here.
	refusedAt int
	// delivered is whether equal rows come side by side, and turns whether they do in either direction.
	delivered, turns bool
	// backward is the direction of the scan that delivers the order.
	backward bool
	access   Access
	// from is what the statement reads in place of its table, with the arguments of it, or "".
	from     string
	fromArgs []any
	// arrives is whether the rows come in the order in which the first of each came.
	arrives bool
}

// distinctColumn is a result column: that of the table side at position, or a value for a side of -1.
type distinctColumn struct {
	side, position int
	expression     stmt.Expression
	// resolved is the expression with the place of each of its columns for the name, so that `g + 1` and
	// `a.g + 1` are one value.
	resolved stmt.Expression
	// same is the index of the first result column of the same value in every row, or its own.
	same int
}

type distinctTerm struct {
	column     int
	descending bool
}

// varies reports whether the column can differ from row to row.
func (c distinctColumn) varies() bool { return c.side >= 0 || c.expression.PerRow() }

// PlanDistinct models the SELECT DISTINCT q of the tables, in the order of the text, as [PlanJoin] models
// a join. An error is a statement that it does not model, or one of query.
func PlanDistinct(q *stmt.Select, args []any, tables []JoinTable, forced *Access, query JoinQuery) (*DistinctModel, error) {
	return planDistinct(q, args, tables, forced, query, false)
}

// planDistinct is [PlanDistinct], with apart for a LIMIT whose order is known to leave no two rows tied, as that of
// the rows of a body.
func planDistinct(q *stmt.Select, args []any, tables []JoinTable, forced *Access, query JoinQuery, apart bool) (*DistinctModel, error) {
	q = Named(q, ColumnsOf(tables)...)
	plain := *q
	plain.Distinct, plain.OrderBy, plain.Limit = false, nil, stmt.Term{}
	d := &DistinctModel{q: q, args: args, joined: len(tables) > 1, limit: -1, apart: apart}
	m := newJoinModel(&plain, tables)
	d.visits, m.args, m.query, m.forced = m, args, query, forced != nil && forced.Full
	m.reals = true
	switch {
	case slices.ContainsFunc(tables, func(t JoinTable) bool { return t.Columns == nil }):
		return nil, errors.New("a table that SQLite does not have")
	case !q.Distinct:
		return nil, errors.New("a select without DISTINCT")
	case q.HasAggregate() || q.GroupBy != nil:
		return nil, errors.New("DISTINCT with an aggregate")
	}
	if q.Limited() {
		n, ok := BoundValue(q.Limit, args).(int64)
		if !ok {
			return nil, errors.New("a LIMIT that is no integer")
		}
		if d.limit = n; n == 0 {
			m.limit = 0
		}
	}
	if err := m.holdsPlain(); err != nil {
		return nil, err
	}
	if err := d.result(); err != nil {
		return nil, err
	}
	if err := m.conditions(); err != nil {
		return nil, err
	}
	if d.joined {
		if err := m.lookup(); err != nil {
			return nil, err
		}
	}
	if err := m.plans(); err != nil {
		return nil, err
	}
	if m.wide {
		return d, nil
	}
	if m.refusals != nil {
		d.refusal = m.refusals[0]
		return d, nil
	}
	if d.refuse(); d.refusal == "" && d.joined && !m.Lookup {
		d.refusal = m.Refusal()
	}
	if d.refusal != "" {
		return d, nil
	}
	if err := m.compute(); err != nil || m.Failed != "" {
		return d, err
	}
	if m.limit == 0 {
		m.Empty = true
	}
	if d.joined {
		d.delivered = !slices.ContainsFunc(d.columns, distinctColumn.varies)
		return d, m.access(forced)
	}
	return d, d.choose(forced)
}

// distinctNeeds gives the unique indexes that the LIMIT of the SELECT DISTINCT q of the tables needs, as
// [JoinModel.Needs], or false where the model does not say.
func distinctNeeds(q *stmt.Select, tables []JoinTable) (needs string, ok bool) {
	q = Named(q, ColumnsOf(tables)...)
	plain := *q
	plain.Distinct, plain.OrderBy, plain.Limit = false, nil, stmt.Term{}
	d := &DistinctModel{q: q, visits: newJoinModel(&plain, tables)}
	if q.HasAggregate() || q.GroupBy != nil || d.result() != nil {
		return "", false
	}
	d.refuse()
	return d.needs, d.refusal == ""
}

// result gives the result columns, and the terms of the ORDER BY as columns of the result.
func (d *DistinctModel) result() error {
	m := d.visits
	star := func(table stmt.Name) {
		for side, t := range m.tables {
			for position := range t.Columns {
				if table.Raw == "" || asciiFold(table.Value) == m.names[side] {
					d.columns = append(d.columns, distinctColumn{side: side, position: position})
				}
			}
		}
	}
	named := func(n stmt.Name) error {
		side, position, err := m.resolve(n)
		d.columns = append(d.columns, distinctColumn{side: side, position: position})
		return err
	}
	if d.q.Results == nil && d.q.Columns == nil {
		star(stmt.Name{})
	}
	for _, n := range d.q.Columns {
		if err := named(n); err != nil {
			return err
		}
	}
	// starts are the places in d.columns of the result columns.
	var starts []int
	for _, r := range d.q.Results {
		starts = append(starts, len(d.columns))
		switch {
		case r.Star:
			star(r.StarTable)
		case r.Column.Raw != "":
			if err := named(r.Column); err != nil {
				return err
			}
		default:
			d.columns = append(d.columns, distinctColumn{side: -1, expression: r.Value.Expression, resolved: d.resolved(r.Value.Expression)})
		}
	}
	for i := range d.columns {
		d.columns[i].same = slices.IndexFunc(d.columns, func(c distinctColumn) bool {
			o := d.columns[i]
			return c.side == o.side && c.position == o.position && (c.side >= 0 || c.resolved.Present() && c.resolved.Equal(o.resolved))
		})
		if d.columns[i].same < 0 {
			d.columns[i].same = i
		}
	}
	// terms are the columns of the tables and, on the side -1, the result columns that the ORDER BY names.
	terms := map[[2]int]bool{}
	twice := func(term [2]int, offset int) bool {
		if terms[term] {
			// s4ql says so before it says that another term is outside the list.
			d.refusal, d.refusedAt = "column named twice in ORDER BY", offset
			return true
		}
		terms[term] = true
		return false
	}
	for _, o := range d.q.OrderBy {
		at := o.Result - 1
		if at >= 0 && starts != nil {
			at = starts[at]
		}
		if at < 0 && !o.Expression.Present() {
			side, position, err := m.resolve(o.Name)
			if err != nil {
				return err
			}
			at = slices.IndexFunc(d.columns, func(c distinctColumn) bool { return c.side == side && c.position == position })
			if at < 0 {
				if twice([2]int{side, position}, o.Name.Offset) {
					return nil
				}
				if d.refusal == "" {
					d.refusal, d.refusedAt = outsideDistinct, o.Name.Offset
				}
				continue
			}
		}
		if at < 0 {
			term := d.resolved(o.Expression)
			at = slices.IndexFunc(d.columns, func(c distinctColumn) bool { return c.side < 0 && c.resolved.Equal(term) })
		}
		if at < 0 {
			return errors.New("an ORDER BY of an expression outside the list")
		}
		// One value in two result columns makes two terms, and one column of a table one. s4ql takes a
		// value that is written out again.
		once := [2]int{-1, at}
		if c := d.columns[at]; c.side >= 0 {
			once = [2]int{c.side, c.position}
		}
		if !o.Expression.Present() && twice(once, o.Name.Offset) {
			return nil
		}
		at = d.columns[at].same
		if d.columns[at].varies() && !d.orders(at) {
			d.by = append(d.by, distinctTerm{at, o.Descending})
		}
	}
	return nil
}

// resolved is the expression e with the place of each of its columns in the tables for the name.
func (d *DistinctModel) resolved(e stmt.Expression) stmt.Expression {
	if e.Kind == stmt.ExprColumn {
		if side, position, err := d.visits.resolve(e.Column); err == nil {
			e.Column = stmt.Name{Value: fmt.Sprint(side, ".", position)}
		}
	}
	e.Operands = slices.Clone(e.Operands)
	for i, o := range e.Operands {
		e.Operands[i] = d.resolved(o)
	}
	return e
}

// orders reports whether the ORDER BY names the result column at.
func (d *DistinctModel) orders(at int) bool {
	return slices.ContainsFunc(d.by, func(t distinctTerm) bool { return t.column == at })
}

// rest gives the result columns that can differ and that the ORDER BY does not name, each once.
func (d *DistinctModel) rest() []int {
	var rest []int
	for i, c := range d.columns {
		if c.varies() && c.same == i && !d.orders(i) {
			rest = append(rest, i)
		}
	}
	return rest
}

// refuse decides whether s4ql refuses the LIMIT: rows can tie under the ORDER BY, unless it names
// every result column, or what tells the rows of the tables apart that the other ones are of, as [TellsApart] says, but for
// one that is the same in all rows that tie.
func (d *DistinctModel) refuse() {
	if d.refusal != "" || d.limit < 0 || d.apart {
		return
	}
	none := func(int) bool { return false }
	needs, tied := d.ties(func(int) columnSet { return none }, func(int, int) bool { return false }, d.rest())
	// By the pins and what they fix, unless a REAL of a table whose rows tie shows, which can be either zero.
	pinned := d.visits.pinned
	fixed := func(side, position int) bool { return d.visits.constantUnder(side, d.ordered(side))(position) }
	all := make([]int, len(d.columns))
	for i := range all {
		all[i] = i
	}
	one := func(side, position int) bool {
		t := d.visits.tables[side]
		return !strings.EqualFold(t.Columns[position].Type, "REAL") && !slices.Contains(t.Signed, position)
	}
	given := slices.ContainsFunc(d.visits.tables, func(t JoinTable) bool { return t.Pinned != nil })
	more, open := d.ties(pinned, fixed, d.rest())
	if _, zeros := d.ties(pinned, one, all); !given && !open && !zeros {
		if !tied {
			more = bothNeed(needs, more)
		}
		needs, tied = more, false
	}
	d.needs = addNeeds(d.needs, needs)
	if !tied {
		return
	}
	d.refusal, d.refusedAt = "LIMIT on SELECT DISTINCT without ORDER BY", d.q.Limit.Span.Start
	if len(d.q.OrderBy) > 0 {
		d.refusal = "LIMIT on SELECT DISTINCT under an ORDER BY that can tie"
	}
}

// ordered gives the columns of the table at side that the ORDER BY has.
func (d *DistinctModel) ordered(side int) columnSet {
	return func(position int) bool {
		key := slices.IndexFunc(d.columns, func(c distinctColumn) bool { return c.side == side && c.position == position })
		return key >= 0 && d.orders(key)
	}
}

// ties reports whether the ORDER BY and the pinned columns leave rows tied of a table that one of the result columns reads
// by a column for which same is false, or else gives the unique indexes that they need to tell those apart.
func (d *DistinctModel) ties(pinned func(side int) columnSet, same func(side, position int) bool, columns []int) (needs string, tied bool) {
	m := d.visits
	for _, at := range columns {
		c := d.columns[at]
		sides := map[int]bool{}
		read := func(side, position int) { sides[side] = sides[side] || !same(side, position) }
		if c.side >= 0 {
			read(c.side, c.position)
		}
		var of func(e stmt.Expression)
		of = func(e stmt.Expression) {
			if e.Kind == stmt.ExprColumn {
				side, position, _ := m.resolve(e.Column)
				read(side, position)
			}
			for _, o := range e.Operands {
				of(o)
			}
		}
		of(c.expression)
		for side := range m.tables {
			if !sides[side] {
				continue
			}
			index, ok := m.tables[side].tellsApart(d.ordered(side), pinned(side))
			tied = tied || !ok
			needs = addNeed(needs, index)
		}
	}
	return needs, tied
}

// choose the access to the one table, by the rules of [ChosenAccess], where a key delivers the order if
// it holds equal rows side by side too.
func (d *DistinctModel) choose(forced *Access) error {
	m := d.visits
	columns := m.tables[0].Columns
	conditions, err := m.outerTerms()
	if err != nil {
		return err
	}
	terms := accessTerms(columns, conditions, nil)
	pinned := func(position int) bool {
		_, ok := pinOf(columns, terms, position, true)
		return ok
	}
	d.access, d.delivered = Access{None: true}, true
	if m.none {
		return nil
	}
	for _, t := range terms {
		if forced != nil && forced.Full {
			break
		}
		if t.op == stmt.OpIsNull && columns[t.position].PrimaryKey || t.op != stmt.OpIsNull && t.op != stmt.OpIsNotNull && t.op != stmt.OpIn && t.value == nil {
			return nil
		}
	}
	var get []any
	for _, position := range KeyOf(columns) {
		if v, ok := pinOf(columns, terms, position, false); ok {
			get = append(get, v)
		}
	}
	if len(get) == len(KeyOf(columns)) && forced == nil {
		d.access = Access{Get: true, Pins: get}
		return nil
	}
	best := -1
	names := []string{""}
	for _, ix := range m.tables[0].Indexes {
		names = append(names, ix.Name)
	}
	for _, index := range names {
		if forced != nil && index != forced.Index {
			continue
		}
		key, ok := AccessKey(columns, m.tables[0].Indexes, Access{Index: index})
		if !ok {
			return fmt.Errorf("no index %q", index)
		}
		var positions []int
		for _, k := range key {
			positions = append(positions, k.Position)
		}
		a := Access{Full: true}
		if forced == nil || !forced.Full {
			a = fitAccess(columns, terms, positions)
			a.Index = index
			a.Full = index == "" && a.Held() == 0 && a.Lower == nil && a.Upper == nil
		}
		delivered, backward, turns := d.delivers(key, pinned)
		score := a.held()
		ranged := a.Lower != nil || a.Upper != nil
		for i, holds := range map[bool][2]bool{true: {delivered, ranged}, false: {ranged, delivered}}[d.q.Limited()] {
			if holds {
				score += 2 - i
			}
		}
		if score > best {
			best, d.access, d.delivered, d.backward, d.turns = score, a, delivered, backward, turns
		}
		if index == "" && forced == nil && a.Points != nil && a.Held() == len(key) {
			// The rows of a primary key, whatever the indexes.
			break
		}
	}
	return nil
}

// delivers reports whether a scan by the key gives the rows in the order of the ORDER BY with equal
// ones side by side, the direction that the ORDER BY needs, and whether it needs none.
func (d *DistinctModel) delivers(key []IndexKeyColumn, pinned func(position int) bool) (delivered, backward, turns bool) {
	key = slices.DeleteFunc(slices.Clone(key), func(k IndexKeyColumn) bool { return pinned(k.Position) })
	turns = true
	placed := 0
	for _, t := range d.by {
		c := d.columns[t.column]
		switch {
		case c.side < 0:
			return false, false, false
		case pinned(c.position):
			continue
		case placed == len(key) || key[placed].Position != c.position:
			return false, false, false
		}
		down := key[placed].Descending != t.descending
		if turns {
			backward, turns = down, false
		} else if down != backward {
			return false, false, false
		}
		placed++
	}
	// The key holds equal rows side by side if the columns that it begins with are all listed, and are
	// all that is listed, or hold the primary key.
	unlisted := slices.IndexFunc(key, func(k IndexKeyColumn) bool {
		return !slices.ContainsFunc(d.columns, func(c distinctColumn) bool { return c.side == 0 && c.position == k.Position })
	})
	if unlisted < 0 {
		return true, backward, turns
	}
	begins := key[:unlisted]
	holds := func(position int) bool {
		return pinned(position) || slices.ContainsFunc(begins, func(k IndexKeyColumn) bool { return k.Position == position })
	}
	if !slices.ContainsFunc(KeyOf(d.visits.tables[0].Columns), func(position int) bool { return !holds(position) }) {
		return true, backward, turns
	}
	for _, c := range d.columns {
		if c.varies() && (c.side < 0 || !holds(c.position)) {
			return false, false, false
		}
	}
	return true, backward, turns
}

// outsideDistinct is the refusal of an ORDER BY of another column than those of a SELECT DISTINCT.
const outsideDistinct = "ORDER BY outside the list of SELECT DISTINCT"

// Early reports whether the statement fails before it reads a row that it compares: as soon as it is
// called, where another error comes with the rows.
func (d *DistinctModel) Early() bool { return d.visits.Failed != "" }

// Refusal is the message with which s4ql refuses the statement, or "".
func (d *DistinctModel) Refusal() string { return d.refusal }

// DistinctRefusal reports whether message, of an error of s4ql, is one that [DistinctModel.Refusal]
// gives.
func DistinctRefusal(message string) bool {
	message = strings.TrimPrefix(message, "s4ql: not supported: ")
	return strings.HasPrefix(message, "LIMIT on SELECT DISTINCT ") || strings.HasPrefix(message, "ORDER BY outside the list of SELECT DISTINCT")
}

// visited gives the rows that the statement visits, for the scan backward, and the error that ends them.
func (d *DistinctModel) visited(backward bool) (JoinOutcome, error) {
	m := d.visits
	if d.joined || m.Failed != "" {
		return m.Outcome(nil)
	}
	list, err := m.list()
	if err != nil {
		return JoinOutcome{}, err
	}
	if d.from != "" {
		rows, err := m.query("select "+list+" from "+d.from, d.fromArgs)
		if err != nil {
			return JoinOutcome{Rows: rows, Err: joinError(err)}, nil
		}
		return JoinOutcome{Rows: rows}, nil
	}
	read, args, order, ok := AccessText(m.tables[0].Columns, m.tables[0].Indexes, d.access, backward)
	if !ok {
		return JoinOutcome{}, errors.New("no text of the access")
	}
	where := m.texts(func(*joinCondition) bool { return true })
	if m.Empty {
		where = []string{"0"}
	}
	src := "select " + list + " from (select * from " + Quote(d.q.Table.Value) + read + order + " limit -1) as a" + clause("where", shield(where))
	rows, err := m.query(src, args)
	if err != nil {
		return JoinOutcome{Rows: rows, Err: joinError(err)}, nil
	}
	return JoinOutcome{Rows: rows}, nil
}

// distinctRow is a row of the statement: its text and its values.
type distinctRow struct {
	text   string
	values []any
}

// Outcome of the statement, where drawn is whether the engine drew backward, the number of rows that
// it compares, and the number of those that it keeps, without a LIMIT.
func (d *DistinctModel) Outcome(drawn bool) (o JoinOutcome, compared, kept int, err error) {
	backward := false
	if d.delivered {
		backward = d.backward
		if d.turns {
			backward = drawn
		}
	}
	all, err := d.visited(backward)
	if err != nil || d.limit == 0 && all.Err == "" {
		return JoinOutcome{Err: all.Err}, 0, 0, err
	}
	var rows []distinctRow
	for _, text := range all.Rows {
		compared++
		values, err := splitRow(text)
		if err != nil {
			return o, 0, 0, err
		}
		if slices.ContainsFunc(rows, func(r distinctRow) bool { return slices.CompareFunc(r.values, values, compareDistinct) == 0 }) {
			continue
		}
		rows = append(rows, distinctRow{text, values})
		if d.delivered && int64(len(rows)) == d.limit {
			all.Err = ""
			break
		}
	}
	kept = len(rows)
	if !d.delivered {
		if all.Err != "" {
			return JoinOutcome{Err: all.Err}, compared, kept, nil
		}
		by := slices.Clone(d.by)
		for _, at := range d.rest() {
			by = append(by, distinctTerm{at, drawn})
		}
		if d.arrives {
			by = nil
		}
		slices.SortStableFunc(rows, func(a, b distinctRow) int {
			for _, t := range by {
				if n := compareDistinct(a.values[t.column], b.values[t.column]); n != 0 {
					if t.descending {
						return -n
					}
					return n
				}
			}
			return 0
		})
		if d.limit >= 0 {
			rows = rows[:min(len(rows), int(d.limit))]
		}
	}
	o.Err = all.Err
	for _, r := range rows {
		o.Rows = append(o.Rows, r.text)
	}
	return o, compared, kept, nil
}

// splitRow gives the values of a row as a [JoinQuery] writes it: nil, an int64, a float64, a string,
// or, for a blob, a []byte: its bytes from x'00', and the text of another form, which orders as the blob does.
func splitRow(row string) ([]any, error) {
	var values []any
	for rest := row; ; rest = rest[1:] {
		var field string
		var value any
		if quoted, err := strconv.QuotedPrefix(rest); err == nil {
			field = quoted
			value, _ = strconv.Unquote(quoted)
		} else {
			field, _, _ = strings.Cut(rest, ",")
			number := strings.TrimPrefix(strings.TrimPrefix(field, "real "), "float64:")
			if n, err := strconv.ParseInt(field, 10, 64); err == nil && field != "-0" {
				value = n
			} else if f, err := strconv.ParseFloat(number, 64); err == nil {
				value = f
			} else if digits, ok := strings.CutPrefix(field, "x'"); ok {
				if value, err = hex.DecodeString(strings.TrimRight(digits, "'")); err != nil {
					return nil, fmt.Errorf("the row %v of SQLite: %w", row, err)
				}
			} else if field != "null" {
				value = []byte(field)
			}
		}
		values = append(values, value)
		if rest = rest[len(field):]; rest == "" {
			return values, nil
		}
		if rest[0] != ',' {
			return nil, fmt.Errorf("the row %v of SQLite", row)
		}
	}
}

// compareDistinct orders two values as SQLite does: NULL, the numbers, the texts, and the blobs.
func compareDistinct(a, b any) int {
	class := func(v any) int {
		switch v.(type) {
		case nil:
			return 0
		case int64, float64:
			return 1
		case string:
			return 2
		}
		return 3
	}
	if n := cmp.Compare(class(a), class(b)); n != 0 || a == nil {
		return n
	}
	i, isInt := a.(int64)
	j, isInt2 := b.(int64)
	if class(a) != 1 || isInt == isInt2 {
		return compareValues(a, b)
	}
	// An integer and a real never meet in a column of s4ql beyond the integers that a real holds.
	x, _ := a.(float64)
	y, _ := b.(float64)
	if isInt {
		x = float64(i)
	} else {
		y = float64(j)
	}
	return cmp.Compare(x, y)
}

// Judge compares the outcome got of the engine and its event with the model, as [JoinModel.Judge]
// does, and counts what the statement reached.
func (d *DistinctModel) Judge(got JoinOutcome, count func(kind string)) (string, error) {
	if count == nil {
		count = func(string) {}
	}
	if want := d.visits.setRefusal(d.refusal, got.Refused); want != "" || got.Refused != "" {
		switch {
		case want == "" || !refusedWith(got.Refused, want):
			return fmt.Sprintf("the engine refuses the DISTINCT with %q, and the rules with %q", got.Refused, want), nil
		case d.refusedAt > 0 && !strings.HasSuffix(got.Refused, fmt.Sprintf(" (at offset %v)", d.refusedAt)):
			return fmt.Sprintf("the engine refuses the DISTINCT with %q, and the rules at offset %v", got.Refused, d.refusedAt), nil
		case len(got.Rows) > 0:
			return fmt.Sprintf("the engine refuses the DISTINCT after the rows %v", got.Rows), nil
		}
		kind, _, _ := strings.Cut(refusedOffset.ReplaceAllString(got.Refused, ""), " on items")
		if strings.HasPrefix(kind, "ORDER BY ") {
			kind = "ORDER BY outside the list"
		}
		count("refused by the rules: " + kind)
		return "", nil
	}
	drawn := got.Event["statement.direction"] == "backward" && d.limit < 0
	want, compared, kept, err := d.Outcome(drawn)
	if err != nil {
		return "", err
	}
	if got.First && len(want.Rows) > 0 {
		want.Rows, want.Err = want.Rows[:1], ""
	}
	if got.Err != want.Err || !slices.Equal(got.Rows, want.Rows) {
		return fmt.Sprintf("%v: the engine gives the error %q and the rows %v, and the model the error %q and the rows %v", d.difference(got, want), got.Err, got.Rows, want.Err, want.Rows), nil
	}
	if d.visits.Failed != "" {
		failure, _, _ := strings.Cut(d.visits.Failed, " in ")
		failure, _, _ = strings.Cut(failure, " (at ")
		count("error before any row: " + failure)
		return "", nil
	}
	if failure := d.judgeEvent(got, compared, kept); failure != "" {
		return failure, nil
	}
	if got.First {
		count("first row of a DISTINCT")
		return "", nil
	}
	return "", d.kinds(want, drawn, got.Event != nil, compared, count)
}

// over names what the statement reads.
func (d *DistinctModel) over() string {
	switch {
	case !d.joined:
		return "a table"
	case len(d.q.Joins) > 1:
		return "several joins"
	case d.q.Joins[0].Left:
		return "a left join"
	}
	return "an inner join"
}

func (d *DistinctModel) order() string {
	return map[bool]string{true: "delivered", false: "sorted"}[d.delivered]
}

func (d *DistinctModel) difference(got, want JoinOutcome) string {
	how := "DISTINCT over " + d.over() + " in " + d.order() + " order"
	unsigned := func(rows []string) []string {
		var out []string
		for _, r := range rows {
			values, _ := splitRow(r)
			out = append(out, strings.ReplaceAll(fmt.Sprintf("%#v", values), "-0", "0"))
		}
		return out
	}
	lacks, has := without(want.Rows, got.Rows), without(got.Rows, want.Rows)
	switch {
	case got.Err != want.Err:
		return how + " with another error"
	case want.Err != "":
		return how + " with other rows before its error"
	case len(lacks) == 0 && len(has) == 0:
		return how + " with its rows in another order"
	case slices.Equal(unsigned(got.Rows), unsigned(want.Rows)):
		return how + " with another row of a group"
	case len(lacks) > 0 && len(has) > 0:
		return how + " with other rows"
	case len(lacks) > 0:
		return how + " without some rows"
	}
	return how + " with rows too many"
}

// judgeEvent compares the event with the model: the access to the table, the order, whether the
// direction is there, the rows that were compared, and those of the spool.
func (d *DistinctModel) judgeEvent(got JoinOutcome, compared, kept int) string {
	if got.Event == nil {
		return ""
	}
	unsure := d.visits.Unsure
	scan := d.joined || !d.access.None && !d.access.Get
	drawn := d.limit < 0 && (scan && !d.joined && d.delivered && d.turns || !d.delivered && len(d.rest()) > 0)
	want := map[string]string{"statement.order": d.order(), "statement.direction": map[bool]string{true: "forward or backward"}[drawn], "statement.distinct.rows": fmt.Sprint(compared)}
	if !d.joined {
		want["statement.access"], want["statement.index"] = d.access.kind(), ""
		if d.access.kind() == "index" {
			want["statement.index"] = d.access.Index
		}
	}
	counted := !slices.ContainsFunc(d.q.Subqueries, func(s stmt.Select) bool { return s.Distinct })
	if counted && got.Err == "" && !got.First && d.limit != 0 {
		if d.limit > 0 {
			kept = min(kept, int(d.limit))
		}
		want["statement.spool_rows"] = map[bool]string{false: fmt.Sprint(kept)}[d.delivered]
	}
	want["statement.order.unique"] = addNeeds(d.needs, got.Needs)
	if d.delivered && got.First {
		delete(want, "statement.distinct.rows")
	}
	if unsure {
		// A subquery or LIMIT 0 decides whether anything is read, by which every order is delivered.
		maps.DeleteFunc(want, func(k, _ string) bool { return k != "statement.distinct.rows" })
	}
	if got.Err == "" && !got.First && !unsure {
		d.visits.setEvent(want)
	}
	for _, k := range slices.Sorted(maps.Keys(want)) {
		if either := want[k] == "forward or backward" && (got.Event[k] == "forward" || got.Event[k] == "backward"); !either && got.Event[k] != want[k] {
			return fmt.Sprintf("the event of the DISTINCT has %v %q, and the model %q", k, got.Event[k], want[k])
		}
	}
	return ""
}

// kinds counts what the statement reached, whose rows are those of o, by the rows that it visited.
func (d *DistinctModel) kinds(o JoinOutcome, drawn, known bool, compared int, count func(string)) error {
	over := "DISTINCT over " + d.over()
	count(over)
	if o.Err != "" {
		failure, _, _ := strings.Cut(o.Err, " in ")
		count("DISTINCT that fails: " + failure)
		if len(o.Rows) > 0 {
			count("rows before the error of a DISTINCT")
		}
	}
	if d.limit == 0 {
		count("LIMIT 0")
		return nil
	}
	if err := d.scalars(count); err != nil {
		return err
	}
	all, err := d.visited(d.delivered && (d.turns && drawn || !d.turns && d.backward))
	if err != nil {
		return err
	}
	var rows []distinctRow
	for _, text := range all.Rows[:compared] {
		values, err := splitRow(text)
		if err != nil {
			return err
		}
		rows = append(rows, distinctRow{text, values})
	}
	dropped, distinct, apart := 0, 0, false
	seen := map[string]bool{}
	first := func(kind string) {
		if !seen[kind] {
			seen[kind] = true
			count(kind)
		}
	}
	for i, r := range rows {
		at := slices.IndexFunc(rows[:i], func(other distinctRow) bool { return slices.CompareFunc(r.values, other.values, compareDistinct) == 0 })
		if at < 0 {
			for _, other := range rows[:i] {
				n := len(r.values) - 1
				if n > 0 && slices.CompareFunc(r.values[:n], other.values[:n], compareDistinct) == 0 {
					first("rows that differ in the last column alone")
				}
			}
			distinct++
			continue
		}
		dropped++
		if at == i-1 {
			first("duplicate next to its first row")
		}
		if d.limit > 0 && int64(distinct) >= d.limit {
			first("duplicate in " + d.order() + " order after as many rows as the LIMIT")
		}
		if slices.ContainsFunc(rows[at+1:i], func(other distinctRow) bool { return slices.CompareFunc(r.values, other.values, compareDistinct) != 0 }) {
			apart = true
		}
		if slices.Contains(r.values, nil) {
			first("duplicate with a NULL")
			if slices.ContainsFunc(r.values, func(v any) bool { return v != nil }) {
				first("duplicate with a NULL beside a value")
			}
		}
		if r.text != rows[at].text {
			first("duplicate with a zero of the other sign")
		}
	}
	if dropped == 0 {
		return nil
	}
	count(over + ": duplicates dropped")
	if err := d.unmatched(rows, count); err != nil {
		return err
	}
	if apart {
		count("duplicate apart from its first row")
	}
	switch {
	case o.Err != "":
		count("DISTINCT that fails after a duplicate")
	case d.limit > 0:
		count(d.order() + " order with LIMIT")
	default:
		count(d.order() + " order")
	}
	if known && d.delivered && d.turns && len(o.Rows) > 1 {
		count("delivered " + map[bool]string{true: "backward", false: "forward"}[drawn])
	}
	if known && !d.delivered && len(d.by) > 0 && slices.ContainsFunc(rows, func(r distinctRow) bool {
		return slices.ContainsFunc(rows, func(other distinctRow) bool {
			return !slices.ContainsFunc(d.by, func(t distinctTerm) bool { return compareDistinct(r.values[t.column], other.values[t.column]) != 0 }) && slices.CompareFunc(r.values, other.values, compareDistinct) != 0
		})
	}) {
		count("ties " + map[bool]string{true: "backward", false: "forward"}[drawn])
	}
	return nil
}

// scalars counts the scalar subqueries with DISTINCT, and those that have one row by it alone.
func (d *DistinctModel) scalars(count func(string)) error {
	exists := map[int]bool{}
	for c := range d.visits.each() {
		if c.Operator == stmt.OpExists {
			exists[c.Value.Subquery-1] = true
		}
	}
	for i, s := range d.q.Subqueries {
		if !s.Distinct || s.Set {
			// The model of IN of a subquery plans one of its own.
			continue
		}
		if exists[i] {
			count("DISTINCT in EXISTS")
			continue
		}
		count("DISTINCT in a scalar subquery")
		s.Distinct = false
		text, args := subqueryText(s, d.args)
		rows, err := d.visits.query("select * from "+text, args)
		if err != nil {
			return err
		}
		if len(rows) > 1 {
			count("scalar subquery with one row by its DISTINCT alone")
		}
	}
	return nil
}

// unmatched counts a DISTINCT over a left join with a row of NULLs that equals the row of a match, among
// the rows that it compared.
func (d *DistinctModel) unmatched(rows []distinctRow, count func(string)) error {
	if len(d.q.Joins) != 1 || !d.q.Joins[0].Left || d.q.Results == nil && d.q.Columns == nil {
		return nil
	}
	m, q := *d.visits, *d.visits.q
	key := stmt.Name{Qualifier: m.names[1], Raw: "k", Value: m.tables[1].Columns[m.key(1)].Name}
	if q.Results != nil {
		q.Results = append(slices.Clone(q.Results), stmt.ResultColumn{Column: key})
	} else {
		q.Columns = append(slices.Clone(q.Columns), key)
	}
	m.q = &q
	all, err := m.Outcome(nil)
	if err != nil {
		return err
	}
	for i, r := range rows[:min(len(rows), len(all.Rows))] {
		for j, other := range rows[:i] {
			if slices.CompareFunc(r.values, other.values, compareDistinct) == 0 && strings.HasSuffix(all.Rows[i], ",null") != strings.HasSuffix(all.Rows[j], ",null") {
				count("row of a left join without a match equal to one with a match")
				return nil
			}
		}
	}
	return nil
}
