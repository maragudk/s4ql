package engine

import (
	"context"
	"fmt"
	"iter"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// An insert of the rows of a select: `insert into t (a, b) select ...`.
//
// The select runs first, whole, on the state before the statement: [insert.selectRows] computes its rows into a spool
// under the budget of the statement, and only then does the insert write the first of them. So the select never reads a
// row that the statement wrote, also where it reads the table that the insert writes, and an error of the select
// comes before every error of a row. The rows are then inserted, or upserted, in the order in which the select gave
// them: that of its ORDER BY, and otherwise the one that the engine draws for it, as for a select that is a statement.
//
// SQLite does the same where the select reads the table of the insert, and where the statement has a RETURNING. In
// every other statement it inserts each row before it computes the next, so a row that violates a constraint
// wins there over a later one that the select cannot compute.

// selected are the rows that the select of an insert gives.
type selected struct {
	// source of the rows, which starts when its first row is asked for.
	source *lazy
	// positions of the columns that the result columns give, in the order of the select list.
	positions []int
	// template is a row of the table with the literal of the default of each column that the statement leaves out, or
	// NULL without a default, and with nil for every column that is given or computed.
	template []*s4qlpb.Value
	// spool holds the rows once they are computed, or data for an engine without one, and given is their number.
	spool *core.ReadSpool
	data  [][]*s4qlpb.Value
	given int
	// reader is what the select reads, and before the number of rows that it had read before the select.
	reader reader
	before int64
	// bugs planted in the insert, for the tests of this package.
	bugs selectedBugs
}

// buildInsertSelect is [buildSink] of the insert p of the rows of a select. SQLite's errors come in this order: that of
// the text of the select, [Insert.ParseError]; those of the table and of the column list; every other error of the names of the
// select; the number of its result columns; and those of the names of ON CONFLICT and of RETURNING. Then comes `string or
// blob too big` for an argument, and then "not supported": for what the select does not do as a statement, for a
// result column of another type than its column, as [insert.checkSelected] says, and for the rest of the statement.
// Nothing of the select is computed here.
func buildInsertSelect(ctx context.Context, w writer, p *Insert, args []*s4qlpb.Value, b bugs, limit int, env expr.Env, how reading) (sink, error) {
	if p.ParseError != nil {
		return nil, p.ParseError
	}
	t, key, positions, _, missing, err := insertTarget(ctx, w, p, b, how, nil)
	if err != nil {
		return nil, err
	}
	if missing != nil {
		// insertListLast and insertListLate give the error of a missing column late.
		return nil, missing
	}
	if p.Query.WithError != nil {
		return nil, p.Query.WithError
	}
	_, lookups := w.(readOnly)
	r := how.bugs.reader(w)
	q, err := b.plantOrder(p.Query).resolved(ctx, r, how.bugs.nameBugs)
	if err != nil {
		return nil, err
	}
	reads := how
	if how.e != nil && !lookups {
		reads = how.e.queryReading(q)
		reads.usage, reads.sets, reads.ordered = how.usage, how.sets, how.ordered
		reads.outside, reads.aggSubOutside = how.outside, how.aggSubOutside
	}
	from := build{r: r, args: args, limit: limit, env: env, how: reads, unread: q.Unread}
	root, err := from.prepareLevels(ctx, q)
	if err != nil {
		return nil, err
	}
	width := len(t.GetColumns())
	switch n := len(root.columns); {
	case p.Columns == nil && n != width:
		return nil, valuesSupplied(p.Table.Value, width, n)
	case p.Columns == nil:
		for i := range width {
			positions = append(positions, i)
		}
	case n != len(p.Columns):
		return nil, valuesForColumns(n, len(p.Columns))
	}
	var set []int
	var target uniqueSet
	if p.Conflict != nil {
		if set, target, err = conflictNames(ctx, w, t, p.Conflict, b); err != nil {
			return nil, err
		}
	}
	rb := build{r: w, args: args, limit: limit, env: env, how: how, bugs: b}
	ret, err := buildReturning(ctx, rb, t, p.Returning)
	if err != nil {
		return nil, err
	}
	if ret != nil {
		ret.turned = b.selectedReturningTurned
	}
	for _, a := range args {
		if err := checkLength(a, limit); err != nil {
			return nil, err
		}
	}
	i := &insert{w: w, table: t, key: key, src: &values{}, positions: positions, args: args, limit: limit, env: env, ret: ret, planted: b.rowBugs, keyBugs: b.keyBugs, skipUnique: b.skipUnique,
		defaultErrorNull: b.defaultErrorNull, operandsReversed: b.operandsReversed}
	i.query = &selected{positions: positions, reader: w, bugs: b.selectedBugs}
	if lookups {
		// SQLite refuses the write before it computes or compares a value.
		return i, nil
	}
	if err := from.checkLevels(ctx, root); err != nil {
		return nil, err
	}
	if err := i.checkSelected(root); err != nil {
		return nil, err
	}
	if err := ret.lengths(rb); err != nil {
		return nil, err
	}
	i.plantPositions(root.columns)
	from.unread = nil
	bodies := root.bodies()
	segments, err := from.planLevels(ctx, root, true)
	if err != nil {
		return nil, err
	}
	i.query.source = &lazy{how: reads, build: func(ctx context.Context) (source, error) { return from.streamPlanned(ctx, root, segments, bodies) }}
	i.query.template = make([]*s4qlpb.Value, width)
	i.defaults = make([]*s4qlpb.Expression, width)
	for position, c := range t.GetColumns() {
		switch {
		case slices.Contains(positions, position):
		case b.selectedDefaultNull && c.GetNullable():
			// The planted bug.
			i.query.template[position] = null()
		case c.GetDefault().HasLiteral():
			i.query.template[position] = c.GetDefault().GetLiteral()
		case c.HasDefault():
			i.defaults[position] = c.GetDefault()
		default:
			i.query.template[position] = null()
		}
	}
	return i.sink(ctx, rb, p, set, target)
}

// selectedOf is the plan of the select s of an insert, as [NewPlan] gives that of a select that is a statement.
func selectedOf(s *stmt.Select) *Query {
	q := selectOf(s)
	q.Select, q.Unread, q.WithError = s, s.Unread, s.WithError()
	return q
}

// checkSelected refuses, from the types alone, a result column of the levels in root that can give a value of another
// type than its column, as an insert of VALUES refuses it, with the CAST that converts it. It also refuses WHERE TRUE where a
// column of the tables or the alias of a result column has that name, which SQLite tests there.
func (i *insert) checkSelected(root *level) error {
	for _, l := range root.each() {
		if !l.query.Select.Always || l.compound() {
			continue
		}
		if slices.ContainsFunc(l.table.GetColumns(), func(c *s4qlpb.Column) bool { return fold(displayName(c.GetName())) == "true" }) {
			return &stmt.NotSupportedError{What: "WHERE TRUE on a table with a column named true; write WHERE 1 = 1", Offset: l.query.Select.Span.Start}
		}
		if slices.ContainsFunc(l.query.Select.Results, func(c stmt.ResultColumn) bool { return fold(c.Alias.Value) == "true" }) {
			return &stmt.NotSupportedError{What: "WHERE TRUE beside a result column named true; write WHERE 1 = 1", Offset: l.query.Select.Span.Start}
		}
	}
	if len(root.columns) != len(i.positions) || len(root.list.items) < len(i.positions) {
		return internalError("an insert of %v result columns into %v columns", len(root.columns), len(i.positions))
	}
	of := root.table
	if a, _ := root.query.aggregate(); a != nil {
		// The items have places in the row of a group.
		of = nil
	}
	for k, position := range i.positions {
		typ := i.table.GetColumns()[position].GetType()
		types := root.typesOf(root.list.items[k], of)
		if types == 0 || columnClass(types.column()) == columnClass(typ) {
			continue
		}
		cast := fmt.Sprintf("write CAST(x AS %v) for its expression x", typeName(typ))
		offset := root.query.Select.Span.Start
		switch it := root.list.items[k]; {
		case root.compound():
			cast = fmt.Sprintf("write CAST(x AS %v) for the expression x that each SELECT has there", typeName(typ))
		case it.subquery != nil || it.window != nil:
			// A subquery, or a window function.
			cast = fmt.Sprintf("name it x and read the SELECT as a subquery in FROM, with CAST(x AS %v) in the list around it", typeName(typ))
		}
		return &stmt.NotSupportedError{Offset: offset, What: fmt.Sprintf("result column %v of the SELECT, of %v, for %v; %v", k+1, types, columnName(i.table, position), cast+types.lossIn(typ))}
	}
	return nil
}

// lossIn says what a CAST of values of the types c to typ makes of those that SQLite refuses to store in a column of
// that type or stores as another value, or is "" where SQLite stores the same.
func (c columnTypes) lossIn(typ s4qlpb.Type) string {
	var parts []string
	integer := columnClass(typ) == classInteger
	if integer && c&reals != 0 {
		parts = append(parts, "cuts 1.5 to 1")
	}
	if columnClass(typ) == classBlob {
		parts = append(parts, "stores the bytes of its text")
	}
	if columnClass(typ) == classText && c&blobs != 0 {
		blob := "a blob"
		if c == integers|reals|texts|blobs {
			// The expression may have none.
			blob = "a blob, if there is one,"
		}
		parts = append(parts, "reads the bytes of "+blob+" as text")
	}
	if c&(texts|blobs) != 0 {
		switch {
		case integer:
			parts = append(parts, "reads '1e3' as 1 and 'x' as 0")
		case typ == s4qlpb.Type_TYPE_REAL:
			parts = append(parts, "reads '1x' as 1.0 and 'x' as 0.0")
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return ", which " + strings.Join(parts, ", and ")
}

// String of the types c, as a message names them: "integers and reals", or "several types" for those of an expression
// that are not numbers alone.
func (c columnTypes) String() string {
	if c == integers|reals|texts|blobs {
		return "several types"
	}
	var names []string
	for i, name := range []string{"integers", "reals", "texts", "blobs"} {
		if c&(1<<i) != 0 {
			names = append(names, name)
		}
	}
	return strings.Join(names, " and ")
}

// selectRows computes every row of the select, before the insert writes the first, and holds them in the spool of the
// statement. SQLite computes a default that is an expression without randomblob, and the parts of RETURNING without a
// column and a call, once and before that, also where the select gives no row, so those come first here for every
// default. A row whose record is longer than the length limit gets SQLite's `string or blob too big`.
func (i *insert) selectRows(ctx context.Context) (err error) {
	q := i.query
	sealed := false
	defer func() {
		// Also when the select panics.
		if !sealed {
			i.discardHeld(ctx)
		}
	}()
	if err := i.computeFirst(); err != nil {
		return err
	}
	if err := i.ret.before(); err != nil {
		return err
	}
	q.before = q.reader.rowsRead()
	if q.bugs.selectedReadsOwn {
		sealed = true
		return nil
	}
	for row, err := range q.source.rows(ctx) {
		if err != nil && q.bugs.selectedPartial && q.given > 0 {
			// The planted bug.
			break
		}
		if err != nil {
			return err
		}
		if err := i.checkRow(row); err != nil {
			return err
		}
		if err := q.hold(ctx, i, slices.Clone(row)); err != nil {
			return err
		}
	}
	if q.spool != nil {
		if err := q.spool.SealReturning(ctx, false); err != nil {
			return err
		}
	}
	sealed = true
	return nil
}

// checkRow of the select: its length, and that its values have the types that [insert.checkSelected] found.
func (i *insert) checkRow(row []*s4qlpb.Value) error {
	if len(row) != len(i.positions) {
		return internalError("a row of %v values for %v columns", len(row), len(i.positions))
	}
	for k, position := range i.positions {
		if c := i.table.GetColumns()[position]; !row[k].HasNull() && valueClass(row[k]) != columnClass(c.GetType()) {
			return internalError("%v for the column %v of type %v", kindName(row[k]), c.GetName(), typeName(c.GetType()))
		}
	}
	if sorterLength(nil, row, nil, false, 0) > int64(i.limit) {
		return tooBig()
	}
	return nil
}

// hold the row of the select until [selected.rows] gives it.
func (s *selected) hold(ctx context.Context, i *insert, row []*s4qlpb.Value) error {
	if i.e == nil || i.e.newReturning == nil {
		s.data = append(s.data, row)
		s.given++
		return nil
	}
	if s.spool == nil {
		usage := i.usage
		if s.bugs.selectedUncharged {
			// The planted bug.
			usage = &core.SpoolUsage{}
		}
		spool, err := i.e.newReturning(usage, i.e.returningMemory)
		if err != nil {
			return err
		}
		s.spool = spool
	}
	if err := s.spool.Put(ctx, nil, row); err != nil {
		return err
	}
	s.given++
	return nil
}

// discard the rows.
func (s *selected) discard(ctx context.Context) {
	if s.spool != nil {
		_ = s.spool.Close(ctx)
	}
	s.data = nil
}

// rows of the insert, in the order in which it writes them: those of VALUES, in the order of the text, or those of its
// select, in the order in which it gave them.
func (i *insert) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	if i.query == nil {
		return i.src.rows(ctx)
	}
	return i.plantSelected(ctx, func(yield func([]*s4qlpb.Value, error) bool) {
		for n := range i.query.given {
			var row []*s4qlpb.Value
			var err error
			if i.query.spool == nil {
				row = i.query.data[n]
			} else {
				row, err = i.query.spool.Next(ctx)
			}
			if !yield(row, err) || err != nil {
				return
			}
		}
	})
}

// completeSelected gives the n-th row that the insert writes, from the values that the select gave for it: with the
// defaults of the columns that the statement leaves out, computed for each row, and with the NOT NULL of every column
// checked, as [insert.complete] does for a row of VALUES.
func (i *insert) completeSelected(n int, values []*s4qlpb.Value) ([]*s4qlpb.Value, error) {
	template := i.query.template
	if i.first != nil && (n == 0 || i.planted.rowsDefaultOnce) {
		template = i.first
	}
	if len(values) != len(i.positions) {
		return nil, internalError("a row of %v values for %v columns", len(values), len(i.positions))
	}
	row := slices.Clone(template)
	for k, position := range i.positions {
		row[position] = values[k]
	}
	row, err := i.compute(row)
	if err != nil {
		return nil, err
	}
	if i.query.bugs.selectedUnchecked {
		// The planted bug.
		return row, nil
	}
	return row, i.checkNotNull(n, row)
}
