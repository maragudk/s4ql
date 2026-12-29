package stmttest

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// BodyModel is a select whose FROM is a common table expression or a subquery, by s4ql's rules: which
// bodies are merged into the select around them, and which give their rows to it as they come.
//
// The selects that are merged into one are a segment. The model writes each segment again as one select
// over its table, and SQLite gives the rows that it visits, in the order in which s4ql visits them and with
// the errors of s4ql, as for [JoinModel] and [DistinctModel]. The rows of a segment, up to its error, are
// then the literal rows that the next one reads, so that SQLite never sees a body and can move nothing
// into one or out of one. The model shares nothing with [stmt.Select.Merge].
type BodyModel struct {
	statement *stmt.Select
	args      []any
	query     JoinQuery
	forced    *Access
	levels    int
	// merged says for each body, the innermost first, whether it is merged.
	merged   []bool
	segments []*bodySegment
	refusal  string
	// needs are the names of the unique indexes that tell the rows of a body apart in the select around it, as
	// [JoinModel.Needs], and unasked is whether an order of the statement can need others, which the model does not say.
	needs   string
	unasked bool
	// refusedAt is the offset of the refusal, or -1 for one of a join, which [JoinModel] knows none of.
	refusedAt int
	// shadows is whether a common table expression has the name of a table that the chain reads.
	shadows bool
	// renamed is whether a list of names gives a column the name of another column of its select.
	renamed bool
	// given are the rows of the compound that the innermost select reads, or nil without one, and columns the
	// names of the result columns.
	given   *bodyRows
	columns []string
	// turns is whether those rows are of a UNION ALL without an ORDER BY, whose order a row_number over them
	// takes over.
	turns bool
	// drawn is whether every select runs in the direction of the event, also where s4ql reads forward: see
	// [BodyModel.depends].
	drawn bool
	// reals is whether a table is one of [JoinTable.Reals].
	reals bool
	// signs is whether a group beside a min or max has a term of both 0.0 and -0.0.
	signs bool
	// sorted is whether the select is an arm of a compound for which SQLite sorts its rows.
	sorted bool
	// inner is whether another select reads the rows of the select, and settles whether one around it takes them forward.
	inner, settles bool
	// forward are those of [CompoundModel].
	forward map[*stmt.Select]bool
	// refuses is whether SQLite's way to run the statement decides which zero such a group shows, so that s4ql
	// refuses the statement.
	refuses bool
	// loose is whether a group that shows a zero of the two reads a body that SQLite can merge: s4ql shows then what
	// SQLite does or refuses it, and the model does not say which zero.
	loose bool
	// out are the result columns, and key, hidden, and alike say what tells the rows apart, as [bodyKey] does.
	out           []bodyColumn
	key           []int
	hidden, alike bool
	// zeros is that of the [bodySet] of the key.
	zeros bool
}

// bodySegment is the selects of a chain that are merged into one, written as one over its table.
type bodySegment struct {
	// levels are the selects, the innermost first.
	levels []*stmt.Select
	// sel is the select. Its table is that of the innermost, or none for one that reads the rows of the
	// segment before it, or that has no FROM.
	sel    *stmt.Select
	tables []JoinTable
	// staged is the number of the columns of the rows of the segment before it, or -1.
	staged int
	// one is whether it reads one row at the most from the segment before it.
	one bool
	// plan is that of the groups of a table, or nil.
	plan *GroupPlan
	// doubled is whether two of its grouping terms name one value of a merged body, for which a
	// direction can be drawn that decides nothing.
	doubled bool
	// merges is whether SQLite merges the segment before it into it, where s4ql streams its rows.
	merges bool
	// extremum is whether it has a min or max, and whole whether each term of its GROUP BY was seen to be a value
	// other than a real in every row.
	extremum bool
	whole    *bool
	// fewer is whether two of its calls of min and max, or two of its grouping terms, are one in the merged
	// select, and paired whether two of the terms are.
	fewer, paired bool
	// ordered is whether it has an ORDER BY, also one of values alone, which is not in sel.
	ordered bool
	// around is the number of its conditions that come from the selects around the innermost.
	around int
	// offset is the number of the subqueries of sel, for those of the next select.
	offset int
	// latest is whether a condition of its first select compares a row_number of the segment before it, whose
	// window has a PARTITION BY, and counted whether that has a count(*) over ().
	latest, counted bool
	// apart is whether the order of its DISTINCT under a LIMIT tells its rows apart by the keys of its body.
	apart bool
	// carried are the values of the columns of a merged body that the select around it names, which has a window
	// function: in its list outside of an aggregate and a window, in its ORDER BY, and in each window but the last
	// of those that differ, where one that the ORDER BY names differs from the first. SQLite computes them for every row or group before the window functions, and so does s4ql.
	carried []stmt.Expression
}

// bodyColumn is a column of the rows of a body as the select around it can name it.
type bodyColumn struct {
	name string
	// value of the column in the select of its segment.
	value stmt.Expression
	// constant is whether it has no column, and test whether it is a comparison, a test for NULL, or IN.
	constant, test bool
	// at is the position of the column of its own select that it is alone, or -1.
	at int
	// real is whether a value of it can be a REAL.
	real bool
}

// bodyRows are the rows that a segment gives, up to its error.
type bodyRows struct {
	rows []string
	err  string
	// taken is the number of rows that the segment had taken from the one before it when it gave each row,
	// or -1 where the model does not know it, and all the number that it takes in all. unsure is set where the model does not know them.
	taken  []int
	all    int
	unsure bool
	// whole is whether it takes every row before it gives one.
	whole bool
	// none is whether the segment asks for no row at all.
	none bool
	// ended is whether the error is that of the segment before it.
	ended bool

	// order and drawn are what the event says of the segment: how its ORDER BY is served, and whether a
	// draw decides on the order of its rows. access is that to its table.
	order  string
	drawn  bool
	access *Access
	// tied is whether two rows of the segment before it tie in the ORDER BY.
	tied bool
	// dropped is whether a condition of the segment left out a row.
	dropped bool
	// seen is the number of rows that the window functions of the segment see.
	seen int
}

// PlanBody models the select q, which has a body, with the arguments args, as [PlanJoin] models a join.
// The function table gives a table by its name. An error is a statement that it does not model.
func PlanBody(q *stmt.Select, args []any, table func(n stmt.Name) JoinTable, forced *Access, query JoinQuery) (*BodyModel, error) {
	return planBody(q, args, table, forced, query, nil, nil, nil)
}

// planBody is [PlanBody] for a select whose innermost body can be a compound with the rows given, whose
// columns have the names, and of which reals says which can have a REAL.
func planBody(q *stmt.Select, args []any, table func(n stmt.Name) JoinTable, forced *Access, query JoinQuery, given *bodyRows, names []string, reals []bool) (*BodyModel, error) {
	b := &BodyModel{statement: q, args: args, query: query, forced: forced, given: given}
	levels := []*stmt.Select{q}
	for s := q; s.Body != nil && !s.Body.Select.Compound; s = s.Body.Select {
		levels = append(levels, s.Body.Select)
	}
	for _, s := range levels {
		if namesOutside(s, table) {
			return nil, errors.New("a subquery that names a column outside it")
		}
	}
	slices.Reverse(levels)
	b.levels = len(levels)
	var columns []bodyColumn
	// key is what tells the rows of the select before apart, unless hidden, or but for equal rows where they are alike.
	var key bodyKeys
	hidden, alike := false, false
	if given != nil {
		arms := levels[0].Body.Select.Body.Arms
		alike = !arms[len(arms)-1].Union
	}
	for i, s := range levels {
		var from []bodyColumn
		switch {
		case i == 0 && given != nil:
			g := stagedSegment(len(names))
			for c, name := range names {
				if s.Body.Columns != nil {
					if len(s.Body.Columns) != len(names) {
						return nil, errors.New("a list of names of another length")
					}
					name = s.Body.Columns[c].Value
				}
				from = append(from, bodyColumn{name: name, value: columnOf("", fmt.Sprint("c", c)), real: reals[c]})
				// No column of a compound tells its rows apart but all of them together.
				key.tables = append(key.tables, []bodySet{{UniqueSet: UniqueSet{Columns: []int{c}}, zeros: slices.Contains(reals, true)}})
			}
			b.segments = append(b.segments, g)
		case i == 0:
			g := &bodySegment{sel: &stmt.Select{Table: s.Table, Alias: s.Alias, Joins: slices.Clone(s.Joins)}, tables: make([]JoinTable, 1), staged: -1}
			if s.HasTable() {
				g.tables[0] = table(s.Table)
				b.reals = g.tables[0].Reals
				if g.tables[0].Columns == nil {
					return nil, errors.New("a table that SQLite does not have")
				}
			}
			for n, j := range s.Joins {
				g.tables = append(g.tables, table(j.Table))
				if g.tables[n+1].Columns == nil {
					return nil, errors.New("a table that SQLite does not have")
				}
				g.sel.Joins[n].On = nil
			}
			b.segments = append(b.segments, g)
			from = g.columns()
		default:
			if from = columns; s.Body.Columns != nil {
				if len(s.Body.Columns) != len(from) {
					return nil, errors.New("a list of names of another length")
				}
				from = slices.Clone(from)
				for c, n := range s.Body.Columns {
					b.renamed = b.renamed || slices.ContainsFunc(columns, func(o bodyColumn) bool {
						return asciiFold(o.name) == asciiFold(n.Value) && asciiFold(columns[c].name) != asciiFold(n.Value)
					})
					from[c].name = n.Value
				}
			}
			b.shadows = b.shadows || i < len(levels)-1 && s.Body.Name.Raw != "" && table(s.Body.Name).Columns != nil
			merged := mergesBody(levels[i-1], s, from)
			b.merged = append(b.merged, merged)
			if !merged {
				g := stagedSegment(len(from))
				g.one = key.tables == nil && !hidden
				from = slices.Clone(from)
				for c := range from {
					from[c].value, from[c].constant, from[c].test = columnOf("", fmt.Sprint("c", c)), false, false
				}
				for _, c := range Leaves(s.Where) {
					if at := columnAt(from, c.Column); c.Column.Raw != "" && at >= 0 {
						w := columns[at].value
						g.latest = g.latest || w.Kind == stmt.ExprWindow && w.Window.Partitions > 0
					}
				}
				g.counted = slices.ContainsFunc(columns, func(c bodyColumn) bool { return c.value.Window.Function == stmt.WindowCount })
				b.segments = append(b.segments, g)
			}
		}
		if slices.ContainsFunc(from, func(c bodyColumn) bool {
			return slices.ContainsFunc(from, func(o bodyColumn) bool {
				return (i > 0 || given != nil) && o.name != c.name && asciiFold(o.name) == asciiFold(c.name)
			}) || strings.Contains(c.name, ":")
		}) {
			return nil, errors.New("two columns of one name")
		}
		if i > 0 || given != nil {
			seen := map[string]bool{}
			for _, c := range from {
				if seen[asciiFold(c.name)] {
					return nil, errors.New("two columns of one name")
				}
				seen[asciiFold(c.name)] = true
			}
		}
		g := b.segments[len(b.segments)-1]
		g.levels = append(g.levels, s)
		g.extremum = g.extremum || s.GroupExtremum.Present()
		out, err := g.add(s, from, i == 0 && given == nil, args)
		if err == nil && i > 0 && b.merged[len(b.merged)-1] {
			g.paired = g.paired || len(g.sel.GroupBy) < len(s.GroupBy)
			g.fewer = g.fewer || g.paired || len(extrema(g.sel)) < len(extrema(s))
		}
		if err != nil {
			return nil, err
		}
		if b.refusal == "" {
			b.windowTies(s, i, from, key, hidden)
		}
		if (i > 0 || given != nil) && !s.Distinct && s.GroupBy == nil && !s.HasAggregate() && s.Limited() && b.refusal == "" {
			ordered := func(at int) bool {
				return slices.ContainsFunc(s.OrderBy, func(o stmt.OrderColumn) bool {
					n := o.Name
					if o.Result > 0 {
						n = s.Results[o.Result-1].Column
					}
					return n.Raw != "" && columnAt(from, n) == at
				})
			}
			// A number tells the rows of its partition apart.
			numbered := slices.ContainsFunc(s.OrderBy, func(o stmt.OrderColumn) bool {
				if o.Result == 0 {
					return false
				}
				w := s.Results[o.Result-1].Value.Expression
				return w.Kind == stmt.ExprWindow && !slices.ContainsFunc(w.PartitionBy(), func(e stmt.Expression) bool {
					if e.Kind == stmt.ExprColumn {
						return !ordered(columnAt(from, e.Column))
					}
					return !slices.ContainsFunc(s.OrderBy, func(o stmt.OrderColumn) bool {
						return o.Result > 0 && s.Results[o.Result-1].Value.Expression.Equal(e)
					})
				})
			})
			needs, apart := key.apart(ordered, b.pinnedAt(s, from))
			switch {
			case numbered:
			case !hidden && apart:
				b.needs = addNeeds(b.needs, needs)
			default:
				b.refusal, b.refusedAt = "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY", s.Limit.Span.Start
			}
		}
		if s.Limited() && s.Distinct {
			needs, ok := "", false
			switch {
			case i == 0 && given == nil:
				needs, ok = distinctNeeds(s, b.segments[0].tables)
			case b.refusal == "" && !s.HasAggregate() && s.GroupBy == nil && !HasWindow(s):
				needs, ok = b.distinctApart(s, from, key)
				if b.segments[len(b.segments)-1].apart = ok; !ok {
					b.refusal, b.refusedAt = "LIMIT on SELECT DISTINCT without ORDER BY", s.Limit.Span.Start
					if s.OrderBy != nil {
						b.refusal = "LIMIT on SELECT DISTINCT under an ORDER BY that can tie"
					}
				}
			}
			b.needs, b.unasked = addNeeds(b.needs, needs), b.unasked || !ok
		}
		if i == 0 && given == nil {
			g := b.segments[0]
			b.needs = addNeeds(b.needs, orderNeeds(s, g.tables))
			if !g.joined() && s.HasTable() && s.Limited() && !s.Distinct && s.GroupBy == nil && !s.HasAggregate() && !HasWindow(s) && !TotalJoinOrder(s, g.tables) {
				b.refusal, b.refusedAt = "LIMIT under an ORDER BY that can tie", s.Limit.Span.Start
				if s.OrderBy == nil {
					b.refusal = "LIMIT without ORDER BY"
				}
			}
		}
		if i == 0 && given == nil {
			key = keysOf(b.segments[0].tables)
		}
		position := func(n stmt.Name) int { return columnAt(from, n) }
		if g := b.segments[0]; i == 0 && g.joined() {
			position = func(n stmt.Name) int {
				side, at, _ := newJoinModel(s, g.tables).resolve(n)
				return g.width(side) + at
			}
		}
		key, hidden, alike = bodyKey(s, position, out, key, hidden, alike)
		columns = out
	}
	for _, c := range columns {
		b.columns = append(b.columns, c.name)
	}
	b.out, b.hidden, b.alike = columns, hidden, alike
	b.key, b.zeros = key.first()
	for _, g := range b.segments {
		g.whole = new(bool)
	}
	for i, g := range b.segments[1:] {
		in := b.segments[i]
		g.merges = (in.staged >= 0 || in.sel.HasTable()) && !in.grouped() && !in.sel.Distinct && !in.sel.Limited() && !in.windowed()
	}
	if g := b.segments[0]; g.windowed() && g.staged < 0 && b.refusal == "" {
		if w, err := PlanWindow(g.sel, args, g.tables, forced, query); err == nil && w.refusal != "" {
			b.refusal, b.refusedAt = w.refusal, -1
		}
	} else if g.joined() && b.refusal == "" {
		if g.sel.Distinct {
			if d, err := PlanDistinct(g.sel, args, g.tables, forced, query); err == nil && strings.Contains(d.refusal, refusedLookup) {
				b.refusal, b.refusedAt = d.refusal, -1
			}
		} else if m, err := PlanJoin(g.sel, args, g.tables, forced, query); err == nil && !m.Lookup {
			b.refusal, b.refusedAt = m.Refusal(), -1
		}
	}
	return b, nil
}

// stagedSegment reads rows of so many columns from the segment before it.
func stagedSegment(columns int) *bodySegment {
	g := &bodySegment{sel: &stmt.Select{}, tables: make([]JoinTable, 1), staged: columns}
	g.tables[0].Columns, g.tables[0].Reals = []TableColumn{{Name: "seq", Type: "INT", PrimaryKey: true}}, true
	for c := range columns {
		g.tables[0].Columns = append(g.tables[0].Columns, TableColumn{Name: fmt.Sprint("c", c), Type: "INT", Nullable: true})
	}
	return g
}

// windowTies refuses the first row_number of the select s at the level i whose window lacks what key says that it needs
// to tell the rows of its FROM apart, whose columns are from, unless the FROM has them hidden.
// The windows over a table are those of [PlanWindow].
func (b *BodyModel) windowTies(s *stmt.Select, i int, from []bodyColumn, key bodyKeys, hidden bool) {
	for _, r := range s.Results {
		e := r.Value.Expression
		if i == 0 && b.given == nil || e.Window.Function != stmt.WindowRowNumber {
			continue
		}
		has := func(at int) bool {
			return slices.ContainsFunc(e.Operands, func(o stmt.Expression) bool { return o.Kind == stmt.ExprColumn && columnAt(from, o.Column) == at })
		}
		needs, ok := key.apart(has, b.pinnedAt(s, from))
		if b.needs = addNeeds(b.needs, needs); hidden || !ok {
			b.refusal, b.refusedAt = "row_number over a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window", e.Span.Start
			return
		}
	}
}

func (g *bodySegment) windowed() bool { return HasWindow(g.sel) }

// numbers reports whether the segment has a row_number.
func (g *bodySegment) numbers() bool {
	return slices.ContainsFunc(g.sel.Results, func(r stmt.ResultColumn) bool {
		return r.Value.Expression.Kind == stmt.ExprWindow && r.Value.Expression.Window.Function == stmt.WindowRowNumber
	})
}

// settles reports whether the order of the rows that the segment reads can decide more than the order of
// those that it gives: a sum or its error, which of two equal values it gives, or which row it does not
// compute. s4ql then reads them forward, whatever it draws.
func (g *bodySegment) settles() bool { return g.grouped() || g.sel.Distinct || g.sel.Limited() }

// settled reports whether the segment i reads forward, since a LIMIT is its own, or since [BodyModel.around] says so.
func (b *BodyModel) settled(i int) bool {
	return !b.drawn && (b.segments[i].sel.Limited() || b.around(i))
}

// around reports whether a segment around the segment i settles, or whether the segment is part of a common table expression that
// runs forward for another place that reads it.
func (b *BodyModel) around(i int) bool {
	is := func(s *stmt.Select) bool { return b.forward[s] }
	g := b.segments[i]
	own := g.levels
	if g.settles() {
		// Its last select is the one that draws. Those before it run forward for it.
		own = own[len(own)-1:]
	}
	return slices.ContainsFunc(own, is) || slices.ContainsFunc(b.segments[i+1:], func(g *bodySegment) bool {
		return g.settles() || slices.ContainsFunc(g.levels, is)
	})
}

// isRead reports whether another select reads the rows of the segment.
func (b *BodyModel) isRead(g *bodySegment) bool { return b.inner || g != b.segments[len(b.segments)-1] }

// arrives reports whether the rows of the DISTINCT of the segment come as the first of each came, as SQLite gives them: a select
// around it settles, and nothing sorts them.
func (b *BodyModel) arrives(g *bodySegment) bool {
	i := slices.Index(b.segments, g)
	return b.isRead(g) && !g.ordered && (!b.sorted || i != len(b.segments)-1) && (b.settles || b.around(i))
}

// columnOf the name with the name of a table before it, unless that is "".
func columnOf(table, name string) stmt.Expression {
	return stmt.Expression{Kind: stmt.ExprColumn, Column: stmt.Name{Qualifier: table, Raw: Quote(name), Value: name}}
}

// columnAt gives the position in columns of the column that n names.
func columnAt(columns []bodyColumn, n stmt.Name) int {
	return slices.IndexFunc(columns, func(c bodyColumn) bool { return asciiFold(c.name) == asciiFold(n.Value) })
}

// columns of the tables of the segment, those of each table of a join after those of the ones before it.
func (g *bodySegment) columns() []bodyColumn {
	var columns []bodyColumn
	m := newJoinModel(g.sel, g.tables)
	for side, t := range g.tables {
		for position, c := range t.Columns {
			qualifier := ""
			if g.joined() {
				qualifier = m.names[side]
			}
			columns = append(columns, bodyColumn{name: c.Name, value: columnOf(qualifier, c.Name), real: strings.EqualFold(c.Type, "REAL") || slices.Contains(t.Signed, position)})
		}
	}
	return columns
}

func (g *bodySegment) joined() bool { return len(g.tables) > 1 }

// width is the number of the columns before those of the table at side.
func (g *bodySegment) width(side int) int {
	n := 0
	for _, t := range g.tables[:side] {
		n += len(t.Columns)
	}
	return n
}

// place of the column c of [bodySegment.columns]: its table, and its position there.
func (g *bodySegment) place(c int) (side, position int) {
	for c >= len(g.tables[side].Columns) {
		c -= len(g.tables[side].Columns)
		side++
	}
	return side, c
}

// bodyKeys are what tells the rows of a select apart: for each of its tables, the sets of columns of which each
// does, by their places, the primary key first if there is one, and those that would but for their NULLs. A set has the
// name of its unique index. all are the columns of a DISTINCT, which do too, or nil.
type bodyKeys struct {
	tables [][]bodySet
	all    []int
	// zeros is that of a [bodySet], for all.
	zeros bool
}

// bodySet is a unique set of [bodyKeys], and those of its columns that take NULL. zeros is whether the set is of what a
// body gives as values, and not of a table, and one of them can be a REAL: no pin counts then, as 0.0 and -0.0 are equal.
type bodySet struct {
	UniqueSet
	nulls []int
	zeros bool
}

// keysOf the rows of the tables, whose columns follow each other.
func keysOf(tables []JoinTable) bodyKeys {
	var keys bodyKeys
	before := 0
	for _, t := range tables {
		var sets []bodySet
		for _, set := range append([]UniqueSet{{Columns: KeyOf(t.Columns)}}, t.uniqueSets()...) {
			at := bodySet{UniqueSet: UniqueSet{Index: set.Index}}
			for _, position := range set.Columns {
				if takesNull(t.Columns[position]) {
					at.nulls = append(at.nulls, before+position)
				}
				at.Columns = append(at.Columns, before+position)
			}
			sets = append(sets, at)
		}
		keys.tables, before = append(keys.tables, sets), before+len(t.Columns)
	}
	return keys
}

// apart reports whether the columns at the places that ordered or pinned has tell the rows apart, and gives the unique
// indexes that they need for it, as [JoinModel.Needs]. One that is pinned has one value in every row, and not NULL.
func (k bodyKeys) apart(ordered, pinned columnSet) (needs string, ok bool) {
	has := func(zeros bool) columnSet {
		if zeros {
			return ordered
		}
		return ordered.or(pinned)
	}
	if k.all != nil && !slices.ContainsFunc(k.all, func(at int) bool { return !has(k.zeros)(at) }) {
		return "", true
	}
	for _, sets := range k.tables {
		held := slices.DeleteFunc(slices.Clone(sets), func(s bodySet) bool {
			return !s.held(has(s.zeros)) || slices.ContainsFunc(s.nulls, func(at int) bool { return !pinned(at) })
		})
		if len(held) == 0 {
			return "", false
		}
		if len(held) == 1 {
			needs = addNeed(needs, held[0].Index)
		}
		// Without the only set of a body that takes no NULL, nothing says that its rows differ.
		whole := slices.DeleteFunc(slices.Clone(sets), func(s bodySet) bool { return s.nulls != nil })
		if len(whole) == 1 {
			needs = addNeed(needs, whole[0].Index)
		}
	}
	return needs, true
}

// first gives the columns of the first set of each table that takes no NULL.
func (k bodyKeys) first() (all []int, zeros bool) {
	for _, sets := range k.tables {
		if i := slices.IndexFunc(sets, func(s bodySet) bool { return s.nulls == nil }); i >= 0 {
			all, zeros = append(all, sets[i].Columns...), zeros || sets[i].zeros
		}
	}
	return all, zeros
}

// values marks the sets as those of what a body gives in its columns out.
func (k bodyKeys) values(out []bodyColumn) {
	zeros := slices.ContainsFunc(k.tables, func(sets []bodySet) bool {
		return slices.ContainsFunc(sets[0].Columns, func(at int) bool { return at >= 0 && out[at].real })
	})
	for _, sets := range k.tables {
		sets[0].zeros = zeros
	}
}

// canBeReal reports whether a value of the expression e can be a REAL, where column says it of a column.
func canBeReal(e stmt.Expression, args []any, column func(n stmt.Name) bool) bool {
	operand := func(o stmt.Expression) bool { return canBeReal(o, args, column) }
	switch e.Kind {
	case stmt.ExprValue:
		_, ok := e.Value.(stmt.Real)
		return ok
	case stmt.ExprParameter:
		_, ok := args[e.Parameter-1].(float64)
		return ok
	case stmt.ExprColumn:
		return column(e.Column)
	case stmt.ExprNegate, stmt.ExprAdd, stmt.ExprSubtract, stmt.ExprMultiply, stmt.ExprDivide, stmt.ExprCase:
		return slices.ContainsFunc(e.Operands, operand)
	case stmt.ExprAggregate:
		return e.Aggregate == stmt.AggAvg || e.Aggregate == stmt.AggTotal || !slices.Contains([]stmt.Aggregate{stmt.AggCount, stmt.AggCountStar, stmt.AggCountDistinct}, e.Aggregate) && operand(e.Operands[0])
	case stmt.ExprCall:
		switch e.Function {
		case stmt.FuncCastReal, stmt.FuncRound, stmt.FuncJulianday:
			return true
		case stmt.FuncAbs, stmt.FuncCoalesce, stmt.FuncIfnull, stmt.FuncNullif, stmt.FuncIif, stmt.FuncIf, stmt.FuncMin, stmt.FuncMax:
			return slices.ContainsFunc(e.Operands, operand)
		}
	}
	return false
}

// distinctApart reports whether the ORDER BY of the SELECT DISTINCT s, of a body with the columns from and the keys
// key, leaves no two of its rows tied, and gives the unique indexes that it needs for it.
func (b *BodyModel) distinctApart(s *stmt.Select, from []bodyColumn, key bodyKeys) (needs string, ok bool) {
	ordered := func(at int) bool {
		return slices.ContainsFunc(s.OrderBy, func(o stmt.OrderColumn) bool {
			n := o.Name
			if o.Result > 0 {
				n = s.Results[o.Result-1].Column
			}
			return n.Raw != "" && columnAt(from, n) == at
		})
	}
	// reads reports whether the expression reads a column.
	var reads func(e stmt.Expression) bool
	reads = func(e stmt.Expression) bool {
		return e.Kind == stmt.ExprColumn || slices.ContainsFunc(e.Operands, reads)
	}
	star := s.Results == nil && s.Columns == nil || slices.ContainsFunc(s.Results, func(r stmt.ResultColumn) bool { return r.Star })
	left := star && slices.ContainsFunc(from, func(c bodyColumn) bool { return !ordered(columnAt(from, stmt.Name{Value: c.name})) })
	for _, n := range s.Columns {
		left = left || !ordered(columnAt(from, n))
	}
	for _, r := range s.Results {
		value := r.Value.Expression
		if r.Column.Raw != "" {
			left = left || !ordered(columnAt(from, r.Column))
			continue
		}
		// A result that has the value of one that the ORDER BY names is ordered with it.
		left = left || value.Kind == stmt.ExprColumn && !ordered(columnAt(from, value.Column)) || value.Kind != stmt.ExprColumn && reads(value) && !slices.ContainsFunc(s.OrderBy, func(o stmt.OrderColumn) bool {
			return o.Result > 0 && s.Results[o.Result-1].Column.Raw == "" && s.Results[o.Result-1].Value.Expression.Equal(value)
		})
	}
	if !left {
		return "", true
	}
	if slices.ContainsFunc(key.tables, func(sets []bodySet) bool {
		return !slices.ContainsFunc(sets, func(s bodySet) bool { return s.nulls == nil })
	}) {
		// A set that takes NULL counts beside one alone that tells all rows of the body apart.
		return "", false
	}
	return key.apart(ordered, b.pinnedAt(s, from))
}

// held reports whether has is true of every column of the set.
func (s bodySet) held(has func(at int) bool) bool {
	return !slices.ContainsFunc(s.Columns, func(at int) bool { return !has(at) })
}

// bodyKey of the rows of the select s, where position gives the place of a column in its FROM, whose rows come apart by key, unless hidden: what
// tells its rows apart by the columns of its result out, whether it shows too few, and whether two of its rows can be equal although it shows all, as
// they can if those of its FROM are alike.
func bodyKey(s *stmt.Select, position func(n stmt.Name) int, out []bodyColumn, key bodyKeys, hidden, alike bool) (bodyKeys, bool, bool) {
	var shown bodyKeys
	show := func(is func(c bodyColumn) bool) {
		at := slices.IndexFunc(out, is)
		hidden = hidden || at < 0
		shown.tables = append(shown.tables, []bodySet{{UniqueSet: UniqueSet{Columns: []int{at}}}})
	}
	switch {
	case !s.HasTable() && s.Body == nil, s.GroupBy == nil && s.HasAggregate():
		return bodyKeys{}, false, false
	case s.GroupBy != nil:
		hidden = false
		for _, e := range s.GroupBy {
			at := -1
			if e.Kind == stmt.ExprColumn {
				at = position(e.Column)
			}
			i := 0
			show(func(c bodyColumn) bool {
				r := s.Results[i]
				i++
				return at >= 0 && c.at == at || at < 0 && r.Value.Expression.Equal(e)
			})
		}
		shown.values(out)
		return shown, hidden, false
	}
	for _, sets := range key.tables {
		var left []bodySet
		for _, set := range sets {
			to := bodySet{UniqueSet: UniqueSet{Index: set.Index}, zeros: set.zeros}
			for _, k := range set.Columns {
				at := slices.IndexFunc(out, func(c bodyColumn) bool { return c.at == k })
				if to.Columns = append(to.Columns, at); slices.Contains(set.nulls, k) {
					to.nulls = append(to.nulls, at)
				}
			}
			if !slices.Contains(to.Columns, -1) {
				left = append(left, to)
			}
		}
		hidden = hidden || !slices.ContainsFunc(left, func(s bodySet) bool { return s.nulls == nil })
		shown.tables = append(shown.tables, left)
	}
	if key.all != nil {
		shown.all, shown.zeros = []int{}, key.zeros
		for _, k := range key.all {
			shown.all = append(shown.all, slices.IndexFunc(out, func(c bodyColumn) bool { return c.at == k }))
		}
	}
	if s.Distinct && (shown.all == nil || slices.Contains(shown.all, -1)) {
		shown.all = nil
		for i, c := range out {
			shown.all, shown.zeros = append(shown.all, i), shown.zeros || c.real
		}
	}
	if hidden && s.Distinct {
		shown.tables, hidden = nil, false
		for i := range out {
			shown.tables = append(shown.tables, []bodySet{{UniqueSet: UniqueSet{Columns: []int{i}}}})
		}
		shown.values(out)
	} else if alike {
		for i, c := range out {
			if c.at < 0 && c.value.Window.Function == stmt.WindowRowNumber {
				shown.tables, alike = append(shown.tables, []bodySet{{UniqueSet: UniqueSet{Columns: []int{i}}}}), hidden
				break
			}
		}
	}
	return shown, hidden, alike && !s.Distinct
}

// mergesBody reports whether the select s, whose FROM gives the columns from, holds its body. A body is
// merged if it has a table, no aggregate, GROUP BY, DISTINCT, LIMIT, or window function, unless
//
//   - s has DISTINCT or an aggregate and the body a value without a column, or s names one elsewhere than
//     alone in its list, or
//   - s has a comparison, a test for NULL, or IN of the body in a condition, or as an operand outside
//     an aggregate.
func mergesBody(body, s *stmt.Select, from []bodyColumn) bool {
	if !body.HasTable() && body.Body == nil || body.HasAggregate() || body.GroupBy != nil || body.Having != nil || body.Distinct || body.Limited() || HasWindow(body) {
		return false
	}
	is := func(n stmt.Name, what func(c bodyColumn) bool) bool {
		at := columnAt(from, n)
		return n.Raw != "" && at >= 0 && what(from[at])
	}
	constant, test := func(c bodyColumn) bool { return c.constant }, func(c bodyColumn) bool { return c.test }
	special := slices.ContainsFunc(from, func(c bodyColumn) bool { return c.constant || c.test })
	star := body.Results == nil && body.Columns == nil || slices.ContainsFunc(body.Results, func(r stmt.ResultColumn) bool { return r.Star })
	if star && special && s.Body.Columns != nil {
		return false
	}
	if (s.Distinct || s.GroupBy != nil || s.HasAggregate()) && slices.ContainsFunc(from, constant) {
		return false
	}
	var operand func(e stmt.Expression) bool
	operand = func(e stmt.Expression) bool {
		return slices.ContainsFunc(e.Operands, func(o stmt.Expression) bool {
			return is(o.Column, constant) || e.Kind != stmt.ExprAggregate && is(o.Column, test) || operand(o)
		})
	}
	named := func(t stmt.Term) bool {
		return is(t.Expression.Column, constant) || is(t.Expression.Column, test) || operand(t.Expression)
	}
	for _, c := range Leaves(s.Where) {
		if is(c.Column, constant) || is(c.Column, test) || operand(c.Expression) || slices.ContainsFunc(append([]stmt.Term{c.Tested, c.Value}, c.List...), named) {
			return false
		}
	}
	for _, o := range s.OrderBy {
		if o.Result > 0 {
			o.Name = s.Results[o.Result-1].Column
		}
		if is(o.Name, constant) || operand(o.Expression) {
			return false
		}
	}
	for _, r := range s.Results {
		if operand(r.Value.Expression) {
			return false
		}
	}
	return !slices.ContainsFunc(slices.Concat(s.GroupBy, s.Having), operand)
}

// add the select s, whose names are those of the columns from, to the segment, whose select it is around.
// It gives the columns of s, with the arguments args.
func (g *bodySegment) add(s *stmt.Select, from []bodyColumn, innermost bool, args []any) ([]bodyColumn, error) {
	var failed error
	lookup := func(n stmt.Name) int {
		at := -1
		if innermost && g.joined() {
			side, position, err := newJoinModel(s, g.tables).resolve(n)
			if failed = errors.Join(failed, err); err == nil {
				at = g.width(side) + position
			}
		} else {
			at = columnAt(from, n)
		}
		if at < 0 {
			failed = errors.Join(failed, fmt.Errorf("no column %q", n.Raw))
			return 0
		}
		return at
	}
	var write func(e stmt.Expression) stmt.Expression
	write = func(e stmt.Expression) stmt.Expression {
		switch e.Kind {
		case stmt.ExprColumn:
			v := from[lookup(e.Column)].value
			v.FromBody = v.Kind != stmt.ExprColumn
			return v
		case stmt.ExprExists, stmt.ExprSubquery:
			failed = errors.Join(failed, errors.New("a subquery in the select list"))
		}
		e.Operands = slices.Clone(e.Operands)
		for i, o := range e.Operands {
			e.Operands[i] = write(o)
		}
		return e
	}
	if len(from) == 0 && s.HasTable() {
		return nil, errors.New("a table without a column")
	}
	if !innermost && len(s.Joins) > len(g.sel.Joins) {
		return nil, errors.New("a join of a body")
	}
	if !innermost && s.GroupBy != nil {
		s = groupedByValues(s, from)
	}
	term := func(t stmt.Term) stmt.Term {
		if t.Subquery > 0 {
			t.Subquery += g.offset
		}
		if t.Expression.Present() {
			t.Expression = write(t.Expression)
		}
		return t
	}
	var conditions func(cs []stmt.Condition) []stmt.Condition
	conditions = func(cs []stmt.Condition) (out []stmt.Condition) {
		for _, c := range cs {
			if c.Sides != nil {
				// An OR stays one condition.
				c.Sides = slices.Clone(c.Sides)
				for i, side := range c.Sides {
					c.Sides[i] = conditions(side)
				}
				out = append(out, c)
				continue
			}
			c.Tested, c.Value, c.List = term(c.Tested), term(c.Value), slices.Clone(c.List)
			for i, t := range c.List {
				c.List[i] = term(t)
			}
			switch {
			case c.Column.Raw != "":
				if e := from[lookup(c.Column)].value; e.Kind == stmt.ExprColumn {
					c.Column = e.Column
				} else {
					c.Column, c.Expression = stmt.Name{}, e
				}
			case c.Expression.Present():
				c.Expression = write(c.Expression)
			}
			if c.Expression.Kind != 0 && c.Value.Expression.Kind == stmt.ExprColumn && !isIn(c) && c.Operator != stmt.OpIsNull && c.Operator != stmt.OpIsNotNull {
				// The other side is the column alone.
				c.Column, c.Expression, c.Value = c.Value.Expression.Column, stmt.Expression{}, stmt.Term{Expression: c.Expression, Span: c.Expression.Span}
				c.Operator, c.ValueFirst = c.Operator.Swapped(), !c.ValueFirst
			}
			out = append(out, c)
		}
		return out
	}
	sel := g.sel
	if innermost {
		sel.Where = conditions(s.Where)
		for i, j := range s.Joins {
			if j.Left {
				sel.Joins[i].On = conditions(j.On)
				continue
			}
			// Those of an inner join filter after those of WHERE, and before those of the selects around it.
			sel.Where = append(sel.Where, conditions(j.On)...)
		}
	} else {
		sel.Where = append(sel.Where, conditions(s.Where)...)
		g.around += len(s.Where)
		for i, j := range s.Joins {
			sel.Joins[i].On = append(sel.Joins[i].On, conditions(j.On)...)
		}
	}
	sel.Subqueries = append(sel.Subqueries, s.Subqueries...)
	g.offset = len(sel.Subqueries)

	var out []bodyColumn
	column := func(at int) {
		c := from[at]
		c.at = at
		out = append(out, c)
	}
	star := func(table stmt.Name) {
		names := newJoinModel(s, g.tables).names
		for i := range from {
			side := 0
			if innermost {
				side, _ = g.place(i)
			}
			if table.Raw == "" || !innermost || !g.joined() || asciiFold(table.Value) == names[side] {
				column(i)
			}
		}
	}
	named := func(n stmt.Name) {
		at := lookup(n)
		column(at)
		// SQLite takes the name of the column as the text has it.
		out[len(out)-1].name = n.Value
	}
	if s.Results == nil && s.Columns == nil {
		star(stmt.Name{})
	}
	for _, n := range s.Columns {
		named(n)
	}
	for _, r := range s.Results {
		switch {
		case r.Star:
			star(r.StarTable)
			continue
		case r.Column.Raw != "":
			named(r.Column)
		default:
			e := r.Value.Expression
			if !e.Present() {
				e = stmt.Expression{Kind: stmt.ExprValue, Value: r.Value.Value, Parameter: r.Value.Parameter, Span: r.Value.Span}
				if r.Value.Parameter > 0 {
					e.Kind = stmt.ExprParameter
				}
			}
			out = append(out, bodyColumn{name: r.Text, value: write(e), constant: !e.HasColumn() && !e.HasAggregate() && e.Kind != stmt.ExprWindow, at: -1,
				test: slices.Contains([]stmt.ExpressionKind{stmt.ExprCompare, stmt.ExprIsNull, stmt.ExprIn, stmt.ExprLike}, e.Kind),
				real: canBeReal(e, args, func(n stmt.Name) bool { return from[lookup(n)].real })})
		}
		if r.Alias.Raw != "" {
			out[len(out)-1].name = r.Alias.Value
		}
	}

	sel.Distinct, sel.Limit, sel.GroupBy, sel.Having, sel.OrderBy, sel.Results = s.Distinct, s.Limit, nil, nil, nil, nil
	for _, c := range out {
		sel.Results = append(sel.Results, resultOf(c.value))
	}
	places := map[int]int{}
	for i, e := range s.GroupBy {
		e = write(e)
		at := slices.IndexFunc(sel.GroupBy, e.Equal)
		if at < 0 {
			at = len(sel.GroupBy)
			sel.GroupBy = append(sel.GroupBy, e)
		} else {
			g.doubled = true
		}
		places[i+1] = at + 1
	}
	for _, e := range s.Having {
		sel.Having = append(sel.Having, write(e))
	}
	g.ordered = s.OrderBy != nil
	for _, o := range s.OrderBy {
		e := o.Expression
		switch {
		case e.Present():
			e = write(e)
		case o.Result > 0:
			if slices.ContainsFunc(s.Results, func(r stmt.ResultColumn) bool { return r.Star }) {
				return nil, errors.New("an alias beside *")
			}
			e = out[o.Result-1].value
		default:
			e = from[lookup(o.Name)].value
		}
		if !e.HasColumn() && !e.HasAggregate() && e.Kind != stmt.ExprWindow {
			// A constant orders nothing.
			continue
		}
		term := stmt.OrderColumn{Group: places[o.Group], Expression: e, Descending: o.Descending}
		if e.Kind == stmt.ExprColumn {
			term.Name, term.Expression = e.Column, stmt.Expression{}
		} else {
			// Of several equal values, it is the one that it names, or else the last.
			at := o.Result
			for i, c := range out {
				if o.Result == 0 && c.value.Equal(e) {
					at = i + 1
				}
			}
			if at > 0 {
				term.Result, term.Expression = at, stmt.Expression{}
			}
		}
		if !slices.ContainsFunc(sel.OrderBy, func(p stmt.OrderColumn) bool { return g.key(p).Equal(e) }) {
			sel.OrderBy = append(sel.OrderBy, term)
		}
	}
	if !innermost && HasWindow(s) {
		g.carry(s, from)
	}
	return out, failed
}

// groupedByValues gives the select s with the value of each alias of its list in place of a term of its GROUP BY
// that names it alone, and no column of from. A term of the ORDER BY that gives that value is one of the group.
func groupedByValues(s *stmt.Select, from []bodyColumn) *stmt.Select {
	out := *s
	out.GroupBy, out.OrderBy = slices.Clone(s.GroupBy), slices.Clone(s.OrderBy)
	for i, e := range out.GroupBy {
		if e.Kind != stmt.ExprColumn || columnAt(from, e.Column) >= 0 {
			continue
		}
		at := slices.IndexFunc(s.Results, func(r stmt.ResultColumn) bool {
			return asciiFold(r.Alias.Value) == asciiFold(e.Column.Value) && r.Value.Expression.Present()
		})
		if at < 0 {
			continue
		}
		out.GroupBy[i] = s.Results[at].Value.Expression
		for j, o := range out.OrderBy {
			if o.Result == at+1 {
				out.OrderBy[j].Group = i + 1
			}
		}
	}
	return &out
}

// carry finds the values of the segment that the select s, which has a window function and is the last of the
// segment, carries of the columns from.
func (g *bodySegment) carry(s *stmt.Select, from []bodyColumn) {
	name := func(n stmt.Name) {
		at := columnAt(from, n)
		if at < 0 || slices.Contains([]stmt.ExpressionKind{stmt.ExprColumn, stmt.ExprValue, stmt.ExprParameter}, from[at].value.Kind) {
			return
		}
		if e := from[at].value; !slices.ContainsFunc(append(slices.Clone(g.carried), g.sel.GroupBy...), e.Equal) {
			g.carried = append(g.carried, e)
		}
	}
	var walk func(e stmt.Expression)
	walk = func(e stmt.Expression) {
		switch e.Kind {
		case stmt.ExprColumn:
			name(e.Column)
		case stmt.ExprAggregate, stmt.ExprWindow:
			return
		}
		for _, o := range e.Operands {
			walk(o)
		}
	}
	for _, r := range s.Results {
		if r.Star {
			for _, c := range from {
				name(stmt.Name{Value: c.name})
			}
		}
		if r.Column.Raw != "" {
			name(r.Column)
		}
		walk(r.Value.Expression)
	}
	for _, o := range s.OrderBy {
		switch {
		case o.Group > 0:
			walk(s.GroupBy[o.Group-1])
		case o.Result == 0 && o.Name.Raw != "":
			name(o.Name)
		}
		walk(o.Expression)
	}
	for _, w := range windowsAround(s) {
		for _, o := range w.Operands {
			walk(o)
		}
	}
}

// windowsAround gives the windows of s that SQLite computes over the rows of another one: all but the last of the
// different ones of the list and then of the ORDER BY, which computes again one that is the first of the list.
func windowsAround(s *stmt.Select) []stmt.Expression {
	var windows []stmt.Expression
	add := func(e stmt.Expression, after int) {
		if e.Kind == stmt.ExprWindow && !slices.ContainsFunc(windows[min(after, len(windows)):], e.Same) {
			windows = append(windows, e)
		}
	}
	for _, r := range s.Results {
		add(r.Value.Expression, 0)
	}
	for _, o := range s.OrderBy {
		if o.Result > 0 {
			add(s.Results[o.Result-1].Value.Expression, 1)
		}
	}
	return windows[:max(len(windows)-1, 0)]
}

// key is the value that the term o of the ORDER BY of the segment orders by.
func (g *bodySegment) key(o stmt.OrderColumn) stmt.Expression {
	switch {
	case o.Expression.Present():
		return o.Expression
	case o.Result > 0:
		r := g.sel.Results[o.Result-1]
		return r.Value.Expression
	}
	return stmt.Expression{Kind: stmt.ExprColumn, Column: o.Name}
}

func resultOf(e stmt.Expression) stmt.ResultColumn {
	switch e.Kind {
	case stmt.ExprColumn:
		return stmt.ResultColumn{Column: e.Column}
	case stmt.ExprValue, stmt.ExprParameter:
		return stmt.ResultColumn{Value: stmt.Term{Value: e.Value, Parameter: e.Parameter, Span: e.Span}}
	}
	return stmt.ResultColumn{Value: stmt.Term{Expression: e, Span: e.Span}}
}

// Refusal is the start of the message with which s4ql refuses the statement, but for the quotes and the tables of the names in
// it, or "".
func (b *BodyModel) Refusal() string { return b.refusal }

// model of the conditions and the constants of the segment, without its DISTINCT, order, and limit.
func (b *BodyModel) model(g *bodySegment) (*JoinModel, error) {
	plain := *g.sel
	plain.Distinct = false
	m := newJoinModel(&plain, g.tables)
	m.args, m.query, m.reals, m.ranks = b.args, b.query, true, true
	m.forced = b.forced != nil && b.forced.Full || g.staged >= 0
	if g.sel.Limited() {
		n, ok := BoundValue(g.sel.Limit, b.args).(int64)
		if !ok {
			return nil, errors.New("a LIMIT that is no integer")
		}
		m.limit = n
	}
	if err := m.holdsPlain(); err != nil {
		return nil, err
	}
	if err := m.conditions(); err != nil {
		return nil, err
	}
	return m, m.compute()
}

// source writes the rows of before, which the segment reads, as a table a of SQLite.
func (g *bodySegment) source(before *bodyRows) (string, error) {
	return literalRows(g.tables[0].Columns[1:], before.rows)
}

// literalRows writes the rows of a [JoinQuery] as a table a of SQLite with the columns and their number, whose
// LIMIT keeps their order.
func literalRows(columns []TableColumn, rows []string) (string, error) {
	list := []string{`column1 as "seq"`}
	for i, c := range columns {
		list = append(list, fmt.Sprintf("column%v as %v", i+2, Quote(c.Name)))
	}
	var literals []string
	for i, row := range rows {
		values, err := splitRow(row)
		if err != nil {
			return "", err
		}
		texts := []string{fmt.Sprint(i)}
		for _, v := range values {
			if _, ok := v.([]byte); ok {
				return "", errors.New("a blob in the rows of a body")
			}
			texts = append(texts, valueSQL(v))
		}
		literals = append(literals, "("+strings.Join(texts, ", ")+")")
	}
	if literals == nil {
		return "(select " + strings.Join(list, ", ") + " from (values (0" + strings.Repeat(", null", len(columns)) + ")) where 0) as a", nil
	}
	return "(select " + strings.Join(list, ", ") + " from (values " + strings.Join(literals, ", ") + ") order by column1 limit -1) as a", nil
}

// run the segment in the direction of backward, and with each loop of a join after the first in that of inner, over
// the rows of before, or nil for one over a table.
func (b *BodyModel) run(g *bodySegment, before *bodyRows, backward bool, inner []bool) (*bodyRows, error) {
	if g.windowed() && g.staged < 0 {
		return b.runWindow(g, backward)
	}
	if g.joined() {
		return b.runJoin(g, backward, inner)
	}
	plain := g
	if g.windowed() {
		if plain = g.withWindows(stmt.Null{}); !g.grouped() {
			// [WindowModel] has its order.
			plain.sel.OrderBy = nil
		}
	}
	m, err := b.model(plain)
	if err != nil {
		return nil, err
	}
	out := &bodyRows{unsure: m.Unsure && g.staged < 0}
	if m.Failed != "" {
		out.err, out.none = m.Failed, true
		return out, nil
	}
	aggregated := m.aggregated()
	if g.sel.Table.Raw == "" && g.staged < 0 {
		list, err := m.list()
		if err != nil {
			return nil, err
		}
		if out.rows, err = b.query("select "+list, nil); err != nil {
			out.err = joinError(err)
		}
		return out, nil
	}
	var from string
	var args []any
	access := Access{Full: true, Sorted: len(g.sel.OrderBy) > 0}
	if g.staged < 0 {
		if access, err = b.access(g, m); err != nil {
			return nil, err
		}
		if access.Delivered && !aggregated && !g.sel.Distinct {
			// A DISTINCT has its own rule for the direction: it is drawn where no term of ORDER BY needs one.
			backward = access.Backward
		}
		read, bound, order, ok := AccessText(g.tables[0].Columns, g.tables[0].Indexes, access, backward && !aggregated)
		if !ok {
			return nil, errors.New("no text of the access")
		}
		if access.Sorted && !aggregated && len(g.sel.OrderBy) > 0 && g.columnsAlone() {
			_, by := g.ordering(m, backward)
			order = " order by " + strings.Join(by, ", ")
		}
		from, args = "(select * from "+Quote(g.sel.Table.Value)+" as a"+read+order+" limit -1) as a", bound
		out.access = &access
	} else if from, err = g.source(before); err != nil {
		return nil, err
	}
	switch {
	case aggregated:
		out.drawn = m.omits()
	case access.Delivered:
		out.order = "delivered"
	default:
		out.drawn = g.staged < 0
		if access.Sorted && (g.staged >= 0 || g.columnsAlone()) {
			out.order = "sorted"
		}
	}
	if m.limit == 0 || m.Empty && g.staged >= 0 {
		out.none = true
		if before = nil; m.limit == 0 && !g.sel.Distinct {
			return out, nil
		}
	}
	where := m.texts(func(*joinCondition) bool { return true })
	if m.grouped() {
		// A condition of HAVING without an aggregate is one of the rows.
		for _, h := range m.q.Having {
			if !h.HasAggregate() {
				where = append(where, m.expression(h))
			}
		}
	}
	if m.Empty {
		where = []string{"0"}
	}
	from += clause("where", shield(where))
	if g.sel.Distinct {
		return out, b.distinct(g, from, args, before, backward, out)
	}
	list, err := m.list()
	if err != nil {
		return nil, err
	}
	if before != nil {
		out.all = len(before.rows)
	}
	switch {
	case aggregated && g.windowed():
		return out, b.countGroups(g, m, from, where, args, before, backward, out)
	case aggregated:
		return out, b.group(g, m, list, from, where, args, before, backward, out)
	case g.windowed():
		return out, b.window(g, from, args, before, backward, out)
	}
	if access.Sorted && len(g.sel.OrderBy) > 0 && (g.staged >= 0 || !g.columnsAlone()) {
		return out, b.sort(g, m, list, from, args, before, backward, out)
	}
	at := "0"
	if g.staged >= 0 {
		at = `a."seq"`
	}
	src := "select " + at + ", " + list + " from " + from
	if m.limit >= 0 {
		src += fmt.Sprint(" limit ", m.limit)
	}
	rows, err := b.query(src, args)
	for _, text := range rows {
		place, row, _ := strings.Cut(text, ",")
		n, _ := strconv.Atoi(place)
		out.rows, out.taken = append(out.rows, row), append(out.taken, n+1)
	}
	switch {
	case err != nil:
		out.err, out.unsure = joinError(err), true
	case before == nil:
	case m.limit >= 0 && len(rows) == int(m.limit):
		out.all = out.taken[len(rows)-1]
	default:
		out.dropped = len(rows) < len(before.rows)
		out.err, out.ended = before.err, before.err != ""
	}
	return out, nil
}

// columnsAlone is whether the ORDER BY of the segment has columns of its table alone, by which
// the rows are sorted before the conditions and the values are computed, in that order.
func (g *bodySegment) columnsAlone() bool {
	return !slices.ContainsFunc(g.sel.OrderBy, func(o stmt.OrderColumn) bool { return g.key(o).Kind != stmt.ExprColumn })
}

// ordering gives the values of the ORDER BY of the segment, and the terms that sort its rows by them. Rows
// that tie stay in the order in which they come, or else in that of the primary key.
func (g *bodySegment) ordering(m *JoinModel, backward bool) (keys, by []string) {
	down := map[bool]string{true: " desc"}
	for _, o := range g.sel.OrderBy {
		e := g.key(o)
		text := m.expression(e)
		if e.Kind == stmt.ExprColumn {
			// Without the + SQLite could take the order of the rows for the one that it needs.
			text = "+" + text
		}
		keys, by = append(keys, text), append(by, text+down[o.Descending])
	}
	if g.staged >= 0 {
		return keys, append(by, `+a."seq"`)
	}
	for _, position := range KeyOf(g.tables[0].Columns) {
		by = append(by, "+"+m.column(0, position)+down[backward])
	}
	return keys, by
}

// sort runs the segment, whose rows are sorted once all are there: the conditions and the keys of every row are computed
// before the first row is given, and the other values of a row of a table when it is given.
func (b *BodyModel) sort(g *bodySegment, m *JoinModel, list, from string, args []any, before *bodyRows, backward bool, out *bodyRows) error {
	keys, by := g.ordering(m, backward)
	values := slices.Clone(keys)
	for i := range values {
		values[i] += fmt.Sprintf(` as "key%v"`, i)
	}
	sorted := "select *, " + strings.Join(values, ", ") + " from " + from + " order by " + strings.Join(by, ", ")
	if m.limit >= 0 {
		sorted += fmt.Sprint(" limit ", m.limit)
	}
	src := "with s as materialized (" + sorted + ") select " + list + " from s as a"
	if g.staged >= 0 {
		// As for a join, the values of a row are computed with its keys: before them without a LIMIT, and
		// after them for a row that is among the first ones so far with one. So does SQLite.
		src = "select " + list + sorted[strings.Index(sorted, " from (select "):]
	}
	if before != nil && before.err != "" {
		// An error of a row before it comes first.
		if _, err := b.query(src, args); err != nil {
			out.err, out.unsure = joinError(err), true
			return nil
		}
		out.err, out.ended = before.err, true
		return nil
	}
	rows, err := b.query(src, args)
	out.rows, out.whole = rows, true
	for range rows {
		out.taken = append(out.taken, out.all)
	}
	if err != nil {
		out.err, out.unsure = joinError(err), true
		return nil
	}
	if before == nil {
		return nil
	}
	ties, err := b.query("select count(*), count(*) > 1 from "+from+" group by "+strings.Join(keys, ", ")+" order by 1 desc limit 1", args)
	out.tied = err == nil && len(ties) == 1 && strings.HasSuffix(ties[0], ",1")
	return nil
}

// group runs the segment, which has an aggregate, over from. The rows of a table come in the
// order of the groups, unless a term is computed. For every other source, the conditions and the terms of
// every row are computed before the first group. Then the groups come one after the other: the aggregates of one are computed over its rows, and its values
// when it is given, or, for an ORDER BY of an aggregate, before any is.
func (b *BodyModel) group(g *bodySegment, m *JoinModel, list, from string, where []string, args []any, before *bodyRows, backward bool, out *bodyRows) error {
	var having []string
	for _, h := range m.q.Having {
		if h.HasAggregate() {
			having = append(having, m.expression(h))
		}
	}
	having = m.formed(m.q, having)
	calls, extremum := g.calls(m)
	// stop is the error that ends the rows of the scan, and whether it is that of the body.
	stop, ended := "", false
	if before != nil {
		stop, ended = before.err, before.err != ""
	}
	fail := func(failure string, ended bool) error {
		out.err, out.ended = failure, ended
		return b.gave(out)
	}
	if !m.grouped() {
		if stop != "" {
			if failure, err := b.fails(calls, from, args); err != nil || failure != "" {
				return errors.Join(err, fail(failure, false))
			}
			return fail(stop, ended)
		}
		// SQLite reads one row alone for a single min or max, and count(*) keeps it from that.
		rows, err := b.query("select "+list+" from "+from+clause("having", append(having, "count(*) >= 0")), args)
		if out.rows = rows; err != nil {
			return fail(joinError(err), false)
		}
		return b.gave(out)
	}

	names, by := m.groups(backward)
	ranked := slices.ContainsFunc(g.sel.OrderBy, func(o stmt.OrderColumn) bool { return o.Group == 0 })
	streams := g.plan != nil && !g.plan.Computed
	// ends is whether the row at which the scan fails is one of another group than the row before it.
	ends := false
	var keys []string
	for i, e := range m.q.GroupBy {
		keys = append(keys, m.expression(e)+fmt.Sprintf(` as "key%v"`, i))
	}
	// The rows as the scan visits them, with the terms of each.
	src := "select " + strings.Join(append(keys, "a.*"), ", ") + " from " + from
	if streams {
		// The order of the key where it delivers the groups. An ORDER BY of an aggregate reads forward.
		var order []string
		for i, k := range g.plan.By {
			order = append(order, m.sorts(0, k.Position)+map[bool]string{true: " desc"}[k.Descending != (backward && !ranked && i >= g.plan.Explicit)])
		}
		// The rows of a group come in the order of the rest of the key, in every direction of the groups.
		for _, k := range g.plan.Key {
			if !slices.ContainsFunc(g.plan.By, func(b IndexKeyColumn) bool { return b.Position == k.Position }) {
				order = append(order, m.sorts(0, k.Position)+map[bool]string{true: " desc"}[k.Descending])
			}
		}
		// The sort is under the conditions, which are computed in its order.
		table, rest, _ := strings.Cut(from, ") as a")
		ordered := " from (select * from " + table + ") as a order by " + strings.Join(order, ", ") + " limit -1) as a"
		src = "select " + strings.Join(append(keys, "a.*"), ", ") + ordered + rest
		pass := "1"
		for _, w := range slices.Backward(where) {
			pass = "case when " + w + " then " + pass + " else 0 end"
		}
		visited, err := b.query("select "+strings.Join(keys, ", ")+ordered, args)
		if err != nil {
			return err
		}
		tested, err := b.query("select "+pass+` as "pass"`+ordered, args)
		if err != nil {
			last := len(tested) - 1
			for last >= 0 && tested[last] != "1" {
				last--
			}
			ends = last >= 0 && withoutZeroSigns(visited[len(tested)]) != withoutZeroSigns(visited[last])
		}
	}
	rows, err := b.query(src, args)
	if err != nil {
		stop, ended = joinError(err), false
	}
	if stop != "" && !streams {
		return fail(stop, ended)
	}
	if len(rows) == 0 {
		return fail(stop, ended)
	}
	columns := g.tables[0].Columns
	type group struct {
		// signed is the key of the first row.
		key, signed string
		rows        []string
	}
	var groups []group
	// The copy of a segment with a window has the whole of the segment.
	sorts := b.segments[len(b.segments)-1].whole == g.whole && b.sorted
	if extremum {
		var whole []string
		for _, e := range m.q.GroupBy {
			whole = append(whole, "count("+m.expression(e)+") > 0 and max(typeof("+m.expression(e)+") = 'real') = 0")
		}
		seen, err := b.query("select 1 from "+from+" group by 1 having "+strings.Join(append(whole, "1"), " and "), args)
		// An error is one of the rows, which end before it, and leaves the types unknown.
		*g.whole = err == nil && len(seen) == 1
	}
	for _, text := range rows {
		key, row, err := cutRow(text, len(keys))
		if err != nil {
			return err
		}
		// The two zeros are one key.
		signed := key
		key = withoutZeroSigns(key)
		if g.staged >= 0 {
			// Its number comes anew.
			if _, row, err = cutRow(row, 1); err != nil {
				return err
			}
		}
		at := slices.IndexFunc(groups, func(o group) bool { return o.key == key })
		if at < 0 {
			at = len(groups)
			groups = append(groups, group{key: key, signed: signed})
		}
		if signed != groups[at].signed && extremum {
			b.signs = true
			b.loose = b.loose || g.merges || g.fewer
			one, other := signed+",", groups[at].signed+","
			for _, e := range g.sel.GroupBy {
				var before, after string
				before, one, _ = cutRow(one, 1)
				after, other, _ = cutRow(other, 1)
				// A term beside two that are one, or of an arm whose rows SQLite sorts.
				b.refuses = b.refuses || (sorts || g.paired) && before != after && e.Kind != stmt.ExprColumn
			}
		}
		groups[at].rows = append(groups[at].rows, row)
	}
	if g.staged >= 0 {
		columns = columns[1:]
	}
	// arrange the groups by the terms, whose rows are sorted, and those of a group stay in the order in which they came.
	arrange := func(by []string) error {
		var each []string
		for _, gr := range groups {
			each = append(each, gr.rows[0])
		}
		source, err := literalRows(columns, each)
		if err != nil {
			return err
		}
		order, err := b.query("select a.\"seq\" from "+source+" order by "+strings.Join(by, ", "), nil)
		if err != nil {
			return err
		}
		sorted := groups[:0:0]
		for _, text := range order {
			n, err := strconv.Atoi(text)
			if err != nil {
				return err
			}
			sorted = append(sorted, groups[n])
		}
		groups = sorted
		return nil
	}
	// Which row's zero SQLite shows of a term depends on the clauses as they are written, so each query for the rows
	// of one group has both.
	unordered := *m
	unordered.q = &stmt.Select{GroupBy: m.q.GroupBy}
	terms, _ := unordered.groups(false)
	one, sorted := " group by "+strings.Join(terms, ", "), ""
	if n := len(m.q.OrderBy); n > 0 && !ranked {
		sorted = " order by " + strings.Join(by[:n], ", ")
	}
	alone := func(gr group) ([]string, error) {
		source, err := literalRows(columns, gr.rows)
		if err != nil {
			return nil, err
		}
		return b.query("select "+list+" from "+source+one+clause("having", append(slices.Clone(having), "count(*) >= 0"))+sorted, nil)
	}
	if ranked {
		complete := rows[:0:0]
		for i, gr := range groups {
			if stop == "" || ends || i < len(groups)-1 {
				complete = append(complete, gr.rows...)
			}
		}
		source, err := literalRows(columns, complete)
		if err != nil {
			return err
		}
		src := "select " + list + " from " + source + " group by " + strings.Join(names, ", ") + clause("having", having) + " order by " + strings.Join(by, ", ")
		if m.limit >= 0 {
			src += fmt.Sprint(" limit ", m.limit)
		}
		given, err := b.query(src, nil)
		if err != nil {
			// The groups fail in the order in which s4ql reads them, where the terms of GROUP BY have the directions of ORDER BY.
			if !streams {
				terms := by[:0:0]
				for i, term := range by {
					if i >= len(g.sel.OrderBy) || g.sel.OrderBy[i].Group > 0 {
						terms = append(terms, term)
					}
				}
				if err := arrange(terms); err != nil {
					return err
				}
			}
			for i, gr := range groups {
				if stop != "" && !ends && i == len(groups)-1 {
					break
				}
				if _, first := alone(gr); first != nil {
					err = first
					break
				}
			}
			return fail(joinError(err), false)
		}
		if stop == "" || ends {
			out.rows = given
			if stop != "" {
				out.rows = nil
				return fail(stop, ended)
			}
			return b.gave(out)
		}
	} else if !streams {
		if err := arrange(by); err != nil {
			return err
		}
	}
	for i, gr := range groups {
		if stop != "" && !ends && i == len(groups)-1 {
			// The scan fails before the group is whole.
			source, err := literalRows(columns, gr.rows)
			if err != nil {
				return err
			}
			failure, err := b.fails(calls, source, nil)
			if err == nil && failure == "" {
				failure = stop
			}
			return errors.Join(err, fail(failure, ended && failure == stop))
		}
		if ranked {
			continue
		}
		row, err := alone(gr)
		if err != nil {
			return fail(joinError(err), false)
		}
		if out.rows = append(out.rows, row...); m.limit >= 0 && int64(len(out.rows)) == m.limit {
			break
		}
	}
	if stop != "" && (m.limit < 0 || int64(len(out.rows)) < m.limit) {
		out.err, out.ended = stop, ended
	}
	return b.gave(out)
}

// gave notes that the segment took every row for each that it gave.
func (b *BodyModel) gave(out *bodyRows) error {
	out.whole = true
	for range out.rows {
		out.taken = append(out.taken, out.all)
	}
	return nil
}

// calls of aggregates of the segment, as counts of what they take, and whether one is a min or a max.
func (g *bodySegment) calls(m *JoinModel) (calls []string, extremum bool) {
	var walk func(e stmt.Expression)
	walk = func(e stmt.Expression) {
		if e.Kind == stmt.ExprAggregate && len(e.Operands) > 0 {
			extremum = extremum || e.Aggregate == stmt.AggMin || e.Aggregate == stmt.AggMax
			if text := "count(" + m.expression(e.Operands[0]) + ")"; !slices.Contains(calls, text) {
				calls = append(calls, text)
			}
			return
		}
		for _, o := range e.Operands {
			walk(o)
		}
	}
	for _, r := range g.sel.Results {
		walk(r.Value.Expression)
	}
	for _, h := range g.sel.Having {
		walk(h)
	}
	for _, o := range g.sel.OrderBy {
		walk(g.key(o))
	}
	return calls, extremum
}

// fails gives the error of a call over the rows of from, or "".
func (b *BodyModel) fails(calls []string, from string, args []any) (string, error) {
	for i := range calls {
		calls[i] = strings.TrimSuffix(calls[i], fmt.Sprintf(` as "call%v"`, i)) + fmt.Sprintf(` as "call%v"`, i)
	}
	if calls == nil {
		calls = []string{"count(*)"}
	}
	if _, err := b.query("select "+strings.Join(calls, ", ")+" from "+from, args); err != nil {
		return joinError(err), nil
	}
	return "", nil
}

// cutRow gives the first n values of a row as a [JoinQuery] writes it, and the others.
func cutRow(row string, n int) (first, rest string, err error) {
	rest = row
	for range n {
		field, err := strconv.QuotedPrefix(rest)
		if err != nil {
			field, _, _ = strings.Cut(rest, ",")
		}
		if rest = rest[len(field):]; rest == "" {
			return "", "", fmt.Errorf("a row of %q without a value after the first %v", row, n)
		}
		rest = rest[1:]
	}
	return row[:len(row)-len(rest)-1], rest, nil
}

// distinct runs the segment, which has DISTINCT, as [DistinctModel] does.
func (b *BodyModel) distinct(g *bodySegment, from string, args []any, before *bodyRows, backward bool, out *bodyRows) error {
	forced := b.forced
	if g.staged >= 0 {
		forced = nil
	}
	sel := *g.sel
	if g.one {
		// Any LIMIT holds the one row, and needs no ORDER BY.
		sel.Limit = stmt.Term{}
	}
	d, err := planDistinct(&sel, b.args, g.tables, forced, b.query, g.apart)
	switch {
	case err != nil:
		return err
	case d.refusal != "":
		return errors.New("a DISTINCT that s4ql refuses: " + d.refusal)
	}
	d.arrives = b.arrives(g)
	if g.staged >= 0 {
		d.from, d.fromArgs = from, args
		d.access, d.delivered = Access{Full: true}, !g.ordered && !slices.ContainsFunc(d.columns, distinctColumn.varies)
	} else {
		out.access = &d.access
	}
	var o JoinOutcome
	if !out.none {
		if o, _, _, err = d.Outcome(backward); err != nil {
			return err
		}
	}
	scan := g.staged < 0 && !d.access.None && !d.access.Get
	out.rows, out.err = o.Rows, o.Err
	out.order, out.drawn = d.order(), scan && d.delivered && d.turns || !d.delivered && len(d.rest()) > 0
	if before == nil {
		return nil
	}
	out.whole = !d.delivered
	stopped := d.delivered && d.limit >= 0 && int64(len(o.Rows)) == d.limit
	out.all, out.unsure = len(before.rows), out.unsure || stopped || out.err != ""
	for range o.Rows {
		n := out.all
		if d.delivered {
			n = -1
		}
		out.taken = append(out.taken, n)
	}
	if before.err != "" && out.err == "" && !stopped {
		if out.err, out.ended = before.err, true; !d.delivered {
			out.rows = nil
		}
	}
	return nil
}

// runJoin runs the segment, whose innermost select is a join, as [JoinModel] and [DistinctModel] do.
func (b *BodyModel) runJoin(g *bodySegment, backward bool, inner []bool) (*bodyRows, error) {
	out := &bodyRows{unsure: true}
	if g.sel.Distinct {
		d, err := planDistinct(g.sel, b.args, g.tables, b.forced, b.query, g.apart)
		if err != nil {
			return nil, err
		}
		if d.refusal != "" {
			return nil, errors.New("a DISTINCT that s4ql refuses: " + d.refusal)
		}
		d.arrives = b.arrives(g)
		o, _, _, err := d.Outcome(backward)
		out.rows, out.err = o.Rows, o.Err
		return out, err
	}
	m, err := PlanJoin(g.sel, b.args, g.tables, b.forced, b.query)
	if err != nil {
		return nil, err
	}
	if m.Refusal() != "" {
		return nil, errors.New("a join that s4ql refuses: " + m.Refusal())
	}
	o, err := m.Outcome(append([]bool{backward}, inner...))
	out.rows, out.err = o.Rows, o.Err
	return out, err
}

// runWindow runs the segment, which has a window function over a table or a join, as [WindowModel] does.
func (b *BodyModel) runWindow(g *bodySegment, backward bool) (*bodyRows, error) {
	w, err := (&WindowModel{q: g.sel, args: b.args, limit: -1, carried: g.carried, chooses: true}).plan(g.tables, b.forced, b.query)
	if err != nil {
		return nil, err
	}
	if w.refusal != "" {
		return nil, errors.New("a window function that s4ql refuses: " + w.refusal)
	}
	w.body = b.isRead(g)
	out := &bodyRows{unsure: w.visits.Unsure || g.joined()}
	if out.none = w.visits.Failed != "" || w.limit == 0; out.none {
		out.err = w.visits.Failed
		return out, nil
	}
	event := w.Event()
	out.order, out.drawn = event["statement.order"], event["statement.direction"] != ""
	if !g.joined() && w.before == nil {
		out.access = &w.visits.Outer
	}
	return out, b.numbered(w, backward, out)
}

// window runs the segment, which has a window function, over the rows of from, those of before that
// pass its conditions. The rows that tie in its ORDER BY keep their order, but for those of a compound whose
// arms run forward for its row_number, which turn with backward.
func (b *BodyModel) window(g *bodySegment, from string, args []any, before *bodyRows, backward bool, out *bodyRows) error {
	w, err := planWindowOver(g.sel, b.args, g.tables, from, args, b.query)
	if err != nil {
		return err
	}
	if before != nil {
		w.ends = before.err
	}
	w.carried, w.body = g.carried, b.isRead(g)
	if err := b.numbered(w, backward && b.turns && g == b.segments[0] && g.numbers(), out); err != nil {
		return err
	}
	out.ended = out.err != "" && out.err == w.ends
	out.dropped = before != nil && out.err == "" && out.seen < len(before.rows)
	return b.gave(out)
}

// numbered puts what the statement of w gives into out.
func (b *BodyModel) numbered(w *WindowModel, backward bool, out *bodyRows) error {
	o, err := w.outcome(backward)
	out.rows, out.err, out.seen, out.whole = rowTexts(o.rows), o.err, o.seen, true
	return err
}

// countGroups runs the segment, which has a count(*) over () over groups: every group is formed, with every
// aggregate, before the first is given.
func (b *BodyModel) countGroups(g *bodySegment, m *JoinModel, from string, where []string, args []any, before *bodyRows, backward bool, out *bodyRows) error {
	if g.carried != nil {
		return errors.New("groups over the rows of a body that carry a value")
	}
	calls := g.aggregates(m)
	counted := g.withWindows(stmt.Null{})
	for _, o := range g.sel.OrderBy {
		// Those of ORDER BY are formed with the others.
		counted.sel.Results = append(counted.sel.Results, resultOf(g.key(o)))
	}
	counted.sel.OrderBy = nil
	all := *m
	all.limit = -1
	groups := &bodyRows{all: out.all}
	if err := b.group(counted, &all, strings.Join(append(calls, "0"), ", "), from, where, args, before, backward, groups); err != nil {
		return err
	}
	if out.seen = len(groups.rows); groups.err != "" {
		out.err, out.ended = groups.err, groups.ended
		return b.gave(out)
	}
	given := g.withWindows(stmt.Integer(out.seen))
	last, err := b.model(given)
	if err != nil {
		return err
	}
	list, err := last.list()
	if err != nil {
		return err
	}
	return b.group(given, last, list, from, where, args, before, backward, out)
}

// withWindows gives a copy of the segment with the value v for each of its window functions.
func (g *bodySegment) withWindows(v stmt.Value) *bodySegment {
	other, sel := *g, *g.sel
	sel.Results = slices.Clone(sel.Results)
	for i, r := range sel.Results {
		if r.Value.Expression.Kind == stmt.ExprWindow {
			sel.Results[i] = stmt.ResultColumn{Value: stmt.Term{Value: v, Span: r.Value.Span}}
		}
	}
	other.sel = &sel
	return &other
}

// aggregates of the segment as SQLite computes them, each once.
func (g *bodySegment) aggregates(m *JoinModel) []string {
	var calls []string
	var walk func(e stmt.Expression)
	walk = func(e stmt.Expression) {
		if e.Kind == stmt.ExprAggregate {
			if text := m.expression(e); !slices.Contains(calls, text) {
				calls = append(calls, text)
			}
			return
		}
		for _, o := range e.Operands {
			walk(o)
		}
	}
	for _, r := range g.sel.Results {
		walk(r.Value.Expression)
	}
	for _, o := range g.sel.OrderBy {
		walk(g.key(o))
	}
	return calls
}

// access to the table of the segment, as [ChosenAccess] says, or the one that is forced.
func (b *BodyModel) access(g *bodySegment, m *JoinModel) (Access, error) {
	columns, indexes := g.tables[0].Columns, g.tables[0].Indexes
	ordered := len(g.sel.OrderBy) > 0 || m.grouped()
	if m.none {
		return Access{None: true, Delivered: ordered && (m.grouped() || g.columnsAlone())}, nil
	}
	if len(g.sel.Where) == 0 && !ordered {
		// Nothing chooses among the ways to read it, and no path forces one.
		return Access{Full: true}, nil
	}
	conditions, err := m.outerTerms()
	if err != nil {
		return Access{}, err
	}
	s := &stmt.Select{Where: conditions, GroupBy: g.sel.GroupBy, OrderBy: g.sel.OrderBy}
	if g.sel.Limited() {
		s.Limit = stmt.Term{Value: stmt.Integer(1), Span: stmt.Span{End: 1}}
	}
	switch {
	case s.GroupBy != nil:
		s.OrderBy = nil
		for _, o := range g.sel.OrderBy {
			if o.Group > 0 {
				s.OrderBy = append(s.OrderBy, stmt.OrderColumn{Name: s.GroupBy[o.Group-1].Column, Descending: o.Descending})
			}
		}
		if slices.ContainsFunc(s.GroupBy, func(e stmt.Expression) bool { return e.Kind != stmt.ExprColumn }) {
			// No key has the order of an expression.
			s.GroupBy, s.OrderBy, s.Limit = nil, nil, stmt.Term{}
		}
	case !g.columnsAlone():
		s.OrderBy = nil
	}
	a, ok := ChosenAccess(columns, indexes, s, nil)
	if !ok {
		return Access{}, errors.New("no access to the table of a body")
	}
	if b.forced != nil && (b.forced.Full || !a.None) {
		if a, ok = forcedAccess(columns, indexes, s, *b.forced); !ok {
			return Access{}, errors.New("no index of the name that is forced")
		}
	}
	if g.sel.GroupBy != nil {
		p, err := PlanGroups(&stmt.Select{Where: conditions, GroupBy: g.sel.GroupBy, OrderBy: g.sel.OrderBy}, nil, columns, indexes, &a, false)
		if err != nil {
			return Access{}, err
		}
		if g.plan = &p; !p.Computed {
			a.Delivered = p.Access.Delivered
		}
	}
	a.Sorted = ordered && !a.Delivered
	return a, nil
}

// forcedAccess of the select s, whose WHERE has values alone and whose ORDER BY has columns alone, by the
// key of the index that forced names, or by every row in the order of the primary key.
func forcedAccess(columns []TableColumn, indexes []TableIndex, s *stmt.Select, forced Access) (Access, bool) {
	key, ok := AccessKey(columns, indexes, forced)
	if !ok {
		return Access{}, false
	}
	terms := accessTerms(columns, s.Where, nil)
	a := Access{Full: true}
	if !forced.Full {
		var positions []int
		for _, k := range key {
			positions = append(positions, k.Position)
		}
		a = fitAccess(columns, terms, positions)
		a.Index = forced.Index
	}
	pinned := func(position int) bool {
		_, ok := pinOf(columns, terms, position, true)
		return ok
	}
	key = slices.DeleteFunc(slices.Clone(key), func(k IndexKeyColumn) bool { return pinned(k.Position) })
	order := slices.DeleteFunc(slices.Clone(s.OrderBy), func(o stmt.OrderColumn) bool { return pinned(ColumnOf(columns, o.Name)) })
	if len(s.OrderBy) == 0 || s.GroupBy != nil || len(order) > len(key) {
		return a, true
	}
	for i, o := range order {
		turned := o.Descending != key[i].Descending
		if key[i].Position != ColumnOf(columns, o.Name) || i > 0 && turned != a.Backward {
			a.Backward = false
			return a, true
		}
		a.Backward = turned
	}
	a.Delivered = true
	return a, true
}

// Outcome of the statement, with the directions that the event says were drawn for its segments. It
// gives what each segment gives, the innermost first.
func (b *BodyModel) Outcome(event map[string]string) (JoinOutcome, []*bodyRows, error) {
	drawn := make([]string, len(b.segments))
	copy(drawn, strings.Split(event["statement.bodies.direction"], ","))
	drawn[len(drawn)-1] = event["statement.direction"]
	inner := make([]bool, len(b.segments[0].tables)-1)
	for i, d := range strings.Split(event["statement.join.direction"], ",") {
		if i < len(inner) {
			inner[i] = d == "backward" && !b.settled(0)
		}
	}
	var ran []*bodyRows
	before := b.given
	for i, g := range b.segments {
		out, err := b.run(g, before, drawn[i] == "backward" && !b.settled(i), inner)
		if err != nil {
			return JoinOutcome{}, nil, err
		}
		out.drawn = out.drawn && !b.settled(i)
		ran, before = append(ran, out), out
	}
	return JoinOutcome{Rows: before.rows, Err: before.err}, ran, nil
}

// depends reports whether the statement would give other rows, or an error or none, if its bodies ran backward: whether
// its answer shows that s4ql reads them forward.
func (b *BodyModel) depends() (bool, error) {
	forward, _, err := b.Outcome(nil)
	if err != nil {
		return false, err
	}
	turned := *b
	turned.drawn = true
	event := map[string]string{"statement.bodies.direction": strings.Repeat("backward,", len(b.segments)), "statement.join.direction": strings.Repeat("backward,", len(b.segments[0].tables))}
	if b.segments[len(b.segments)-1].sel.Limited() {
		event["statement.direction"] = "backward"
	}
	backward, _, err := turned.Outcome(event)
	return err == nil && differ(forward, backward), err
}

// read names what the last select is and what it reads.
func (b *BodyModel) read() string {
	last := len(b.segments) - 1
	what := " of a table"
	switch {
	case last > 0:
		what = " over a body with " + b.segments[last-1].form()
	case b.segments[0].joined():
		what = " of a join"
	}
	return b.segments[last].form() + what
}

// differ reports whether one of two outcomes has rows that the other lacks, or an error and the other none.
func differ(a, b JoinOutcome) bool {
	if a.Err != "" || b.Err != "" {
		return (a.Err == "") != (b.Err == "")
	}
	return len(without(a.Rows, b.Rows)) > 0 || len(without(b.Rows, a.Rows)) > 0
}

// Result is the outcome of the statement, as [BodyModel.Outcome] gives it for event, and whether its error
// comes before a row is read: as soon as the statement runs.
func (b *BodyModel) Result(event map[string]string) (JoinOutcome, bool, error) {
	want, ran, err := b.Outcome(event)
	if err != nil {
		return want, false, err
	}
	last := ran[len(ran)-1]
	return want, last.none && last.err != "", nil
}

// MixedZeros starts the refusal of a GROUP BY of which s4ql does not know which zero SQLite shows.
const MixedZeros = "GROUP BY of a real that can be both 0.0 and -0.0 beside MIN or MAX"

// mixes reports whether s4ql can refuse the select with [MixedZeros]: where one of its segments groups beside a min or
// max, by a term that is a real in a row or that no row was seen of, and SQLite's plan decides which zero it shows.
func (b *BodyModel) mixes() bool {
	return slices.ContainsFunc(b.segments, func(g *bodySegment) bool {
		if g.sel.GroupBy == nil || !g.extremum || *g.whole {
			return false
		}
		return g.merges || g.windowed() || g.fewer || b.sorts(g)
	})
}

// extrema gives the different calls of min and max of the select s, which reads one table or body, so that a
// column is the same with its table and without.
func extrema(s *stmt.Select) []stmt.Expression {
	var calls []stmt.Expression
	var walk func(e stmt.Expression)
	walk = func(e stmt.Expression) {
		if e.Kind == stmt.ExprAggregate && (e.Aggregate == stmt.AggMin || e.Aggregate == stmt.AggMax) {
			if e = withoutTable(e); !slices.ContainsFunc(calls, e.Equal) {
				calls = append(calls, e)
			}
		}
		for _, o := range e.Operands {
			walk(o)
		}
	}
	for _, r := range s.Results {
		walk(r.Value.Expression)
	}
	for _, h := range s.Having {
		walk(h)
	}
	for _, o := range s.OrderBy {
		walk(o.Expression)
	}
	return calls
}

// withoutTable gives e with the columns of its operands without their tables.
func withoutTable(e stmt.Expression) stmt.Expression {
	e.Column.Qualifier = ""
	e.Operands = slices.Clone(e.Operands)
	for i, o := range e.Operands {
		e.Operands[i] = withoutTable(o)
	}
	return e
}

// sorts reports whether SQLite can sort the rows of the segment g as those of an arm, and then computes the terms again.
func (b *BodyModel) sorts(g *bodySegment) bool {
	return b.sorted && g == b.segments[len(b.segments)-1] && slices.ContainsFunc(g.sel.GroupBy, func(e stmt.Expression) bool { return e.Kind != stmt.ExprColumn })
}

// Judge compares the outcome got and its event with the model, as [JoinModel.Judge]
// does, and counts what the statement reached.
func (b *BodyModel) Judge(got JoinOutcome, count func(kind string)) (string, error) {
	if count == nil {
		count = func(string) {}
	}
	if refusesGroups(b.statement, got) {
		count("refused: " + GroupsUnsure)
		return "", nil
	}
	if strings.HasPrefix(got.Refused, MixedZeros) {
		if _, _, err := b.Outcome(got.Event); err != nil && b.refusal == "" {
			return "", err
		}
		if mixes := b.mixes(); !mixes || len(got.Rows) > 0 {
			return fmt.Sprintf("the engine refuses the select with %q after the rows %v, and the model has such a GROUP BY: %v", got.Refused, got.Rows, mixes), nil
		}
		count("refused: " + MixedZeros)
		return "", nil
	}
	if b.refusal != "" || got.Refused != "" {
		switch {
		case b.refusal == "" || !refusedWith(got.Refused, b.refusal) || b.refusedAt >= 0 && !strings.HasSuffix(got.Refused, fmt.Sprintf(" (at offset %v)", b.refusedAt)):
			return fmt.Sprintf("the engine refuses the select with %q, and the rules with %q at offset %v", got.Refused, b.refusal, b.refusedAt), nil
		case len(got.Rows) > 0:
			return fmt.Sprintf("the engine refuses the select after the rows %v", got.Rows), nil
		}
		switch {
		case strings.HasPrefix(b.refusal, "row_number over "):
			count("refused by the rules: row_number over a body whose rows can tie")
		default:
			count("refused by the rules: " + map[bool]string{true: "LIMIT over a body whose rows can tie", false: "join without a lookup in a body"}[b.refusedAt >= 0])
		}
		return "", nil
	}
	want, ran, err := b.Outcome(got.Event)
	if err != nil {
		return "", err
	}
	if got.First && len(want.Rows) > 0 {
		want.Rows, want.Err = want.Rows[:1], ""
	}
	if got.Err != want.Err || !equalRows(got.Rows, want.Rows, b.loose) {
		return fmt.Sprintf("%v: the engine gives the error %q and the rows %v, and the model the error %q and the rows %v", b.difference(got, want, ran), got.Err, got.Rows, want.Err, want.Rows), nil
	}
	if b.refuses {
		return fmt.Sprintf("a select over a body that is not refused, whose groups have zeros of both signs: the engine gives the rows %v", got.Rows), nil
	}
	if failure := b.judgeEvent(got, ran); failure != "" {
		return failure, nil
	}
	if got.First {
		count("first row over a body")
		return "", nil
	}
	b.kinds(want, ran, got.Event != nil, count)
	if !b.reals {
		return "", nil
	}
	if b.signs {
		count("group with zeros of both signs beside MIN or MAX: " + b.read())
	}
	depends, err := b.depends()
	if depends {
		count("answer that another order changes: " + b.read())
	}
	return "", err
}

// form of the select of the segment, as a kind names it.
func (g *bodySegment) form() string {
	s := g.sel
	var form string
	switch {
	case g.windowed() && s.GroupBy != nil:
		form = "a window function over GROUP BY"
	case g.windowed():
		form = "a window function"
	case s.Distinct:
		form = "DISTINCT"
	case s.GroupBy != nil:
		form = "GROUP BY"
	case s.HasAggregate():
		form = "an aggregate"
	case g.staged < 0 && s.Table.Raw == "":
		form = "no table"
	case s.OrderBy != nil:
		form = "ORDER BY"
	case s.Limited():
		form = "LIMIT alone"
	default:
		form = "no clause"
	}
	if s.Limited() && form != "LIMIT alone" {
		form += " and LIMIT"
	}
	return form
}

// how the statement runs, for the text of a difference.
func (b *BodyModel) how() string {
	switch {
	case !slices.Contains(b.merged, false):
		return "a merged body"
	case !slices.Contains(b.merged, true):
		return "a streamed body"
	}
	return "bodies of both kinds"
}

// difference names how got differs from want.
func (b *BodyModel) difference(got, want JoinOutcome, ran []*bodyRows) string {
	how := "a select over " + b.how()
	lacks, has := without(want.Rows, got.Rows), without(got.Rows, want.Rows)
	switch {
	case got.Err != want.Err:
		return how + " with another error"
	case want.Err != "":
		return how + " with other rows before its error"
	case len(lacks) > 0 && len(has) > 0:
		return how + " with other rows"
	case len(lacks) > 0:
		return how + " without some rows"
	case len(has) > 0:
		return how + " with rows too many"
	}
	return how + " with its rows in another order"
}

// given is the number of rows that each segment gives to the one after it, or -1 where the model does not
// know it, and whether it runs at all.
func given(ran []*bodyRows, first bool) (rows []int, runs []bool) {
	rows, runs = make([]int, len(ran)), make([]bool, len(ran))
	last := len(ran) - 1
	rows[last], runs[last] = len(ran[last].rows), true
	stops := first && len(ran[last].rows) > 0
	if stops {
		rows[last] = 1
	}
	for i := last; i > 0; i-- {
		r := ran[i]
		runs[i-1] = runs[i] && !r.none
		switch {
		case !runs[i-1]:
			rows[i-1] = 0
		case rows[i] < 0 || r.unsure:
			rows[i-1] = -1
		case stops && rows[i] == 0:
			rows[i-1] = 0
		case stops || i < last && rows[i] < len(r.rows):
			rows[i-1] = r.taken[rows[i]-1]
		default:
			rows[i-1] = r.all
			stops = false
			continue
		}
		// Without the row after it, the segment before has given its last row and not read on.
		stops = rows[i-1] >= 0 && (rows[i-1] < len(ran[i-1].rows) || rows[i-1] > 0 && !r.whole)
	}
	return rows, runs
}

// judgeEvent compares the event with the model: how each body runs, the rows that the streamed ones gave,
// the access to the table, the order, and which directions are drawn.
func (b *BodyModel) judgeEvent(got JoinOutcome, ran []*bodyRows) string {
	if got.Event == nil {
		return ""
	}
	last := len(ran) - 1
	want := map[string]string{}
	var how []string
	for _, merged := range b.merged {
		how = append(how, map[bool]string{true: "merged", false: "streamed"}[merged])
	}
	want["statement.bodies"] = strings.Join(how, ",")
	if last == 0 {
		want["statement.bodies.rows"] = ""
	}
	early := ran[last].none && ran[last].err != ""
	if early {
		// It fails before it has a source, whose event says less.
		return differs(want, got.Event)
	}
	rows, runs := given(ran, got.First)
	sum := 0
	for _, n := range rows[:last] {
		if sum += n; n < 0 {
			sum = -1
			break
		}
	}
	if last > 0 && sum >= 0 && got.Err == "" {
		want["statement.bodies.rows"] = fmt.Sprint(sum)
	}
	if a := ran[0].access; a != nil && !ran[0].unsure {
		if want["statement.access"], want["statement.index"] = a.kind(), ""; a.kind() == "index" {
			want["statement.index"] = a.Index
		}
		if !runs[0] {
			want["statement.access"], want["statement.index"] = "none", ""
		}
	}
	functions, seen, carried := 0, 0, 0
	for i, g := range b.segments {
		for _, r := range g.sel.Results {
			if r.Value.Expression.Kind == stmt.ExprWindow {
				functions++
			}
		}
		if runs[i] {
			seen += ran[i].seen
			if ran[i].seen > 0 {
				carried += len(g.carried)
			}
		}
	}
	if want["statement.windows"] = ""; functions > 0 {
		if want["statement.windows"] = fmt.Sprint(functions); got.Err == "" {
			want["statement.windows.rows"] = fmt.Sprint(seen)
			if want["statement.windows.carried"] = ""; carried > 0 {
				want["statement.windows.carried"] = fmt.Sprint(carried)
			}
		}
	}
	if !b.unasked {
		want["statement.order.unique"] = addNeeds(b.needs, got.Needs)
	}
	known := !slices.ContainsFunc(ran, func(r *bodyRows) bool { return r.unsure })
	if known && got.Err == "" && !ran[last].none {
		if b.segments[0].sel.Table.Raw != "" {
			if one := ran[last].access; !b.segments[last].grouped() && (one == nil || !one.None && !one.Get) {
				want["statement.order"] = ran[last].order
			}
			if !b.segments[last].doubled {
				want["statement.direction"] = map[bool]string{true: "forward or backward"}[ran[last].drawn]
			}
		}
		if slices.ContainsFunc(b.segments[:last], func(g *bodySegment) bool { return g.doubled }) {
			return differs(want, got.Event)
		}
		if slices.ContainsFunc(ran[:last], func(r *bodyRows) bool { return r.drawn }) {
			var each []string
			drawn := strings.Split(got.Event["statement.bodies.direction"], ",")
			for i := range last {
				d := ""
				if ran[i].drawn && runs[i] {
					if d = "forward or backward"; i < len(drawn) && (drawn[i] == "forward" || drawn[i] == "backward") {
						d = drawn[i]
					}
				}
				each = append(each, d)
			}
			want["statement.bodies.direction"] = strings.Join(each, ",")
			if strings.Join(each, "") == "" {
				want["statement.bodies.direction"] = ""
			}
		} else {
			want["statement.bodies.direction"] = ""
		}
	}
	return differs(want, got.Event)
}

func (g *bodySegment) grouped() bool { return g.sel.GroupBy != nil || g.sel.HasAggregate() }

// differs gives the first attribute of the event that is not as wanted, or "".
func differs(want, event map[string]string) string {
	for _, k := range slices.Sorted(maps.Keys(want)) {
		if either := k == "statement.direction" && want[k] == "forward or backward" && (event[k] == "forward" || event[k] == "backward"); !either && event[k] != want[k] {
			return fmt.Sprintf("the event of the select over a body has %v %q, and the model %q", k, event[k], want[k])
		}
	}
	return ""
}

// kinds counts what the statement reached, whose rows are those of o.
func (b *BodyModel) kinds(o JoinOutcome, ran []*bodyRows, known bool, count func(string)) {
	last := len(ran) - 1
	for _, merged := range b.merged {
		count(map[bool]string{true: "body merged", false: "body streamed"}[merged])
	}
	count(fmt.Sprint("selects in a chain: ", b.levels))
	count(b.how() + " under " + b.segments[last].form())
	for _, g := range b.segments[:last] {
		count("streamed body with " + g.form())
	}
	if len(b.segments[0].tables) > 2 {
		count("join of three tables or more in " + b.how())
	}
	if b.shadows {
		count("CTE that shadows a table for a later one")
	}
	if b.renamed {
		count("list of names that gives a column the name of another")
	}
	rows, runs := given(ran, false)
	for i, r := range ran[1:] {
		body := ran[i]
		if !runs[i] {
			count("streamed body that is not run")
			if body.err != "" {
				count("error of a streamed body that is not run")
			}
			continue
		}
		if r.dropped {
			count("condition that drops rows of a streamed body with " + b.segments[i].form())
		}
		if r.tied {
			count("rows that tie in the order of a streamed body")
		}
		if n := rows[i]; n >= 0 && n < len(body.rows) {
			count("streamed body stopped by LIMIT")
		}
		if o.Err != "" {
			continue
		}
		g := b.segments[i+1]
		if g.latest && len(body.rows) > 1 && len(r.rows) > 0 {
			count("condition on the number of a row in its partition")
		}
		if g.counted && g.sel.Limited() && len(r.rows) > 0 && len(r.rows) < len(body.rows) {
			count("total of a body whose rows a LIMIT leaves out")
		}
	}
	if known && last > 0 && runs[0] && ran[0].drawn && len(ran[0].rows) > 1 {
		count("streamed body in a drawn direction")
	}
	if a := ran[0].access; a != nil && b.levels > 1 && b.merged[0] && b.segments[0].around > 0 && !b.segments[0].grouped() {
		count("condition over a merged body: " + strings.ReplaceAll(a.kind(), "_", " "))
	}
	if o.Err == "" {
		return
	}
	failure, _, _ := strings.Cut(o.Err, " in ")
	failure, _, _ = strings.Cut(failure, " (at ")
	switch {
	case last > 0 && ran[last].ended:
		count("error of a streamed body: " + failure)
		if len(o.Rows) > 0 {
			count("rows before the error of a streamed body")
		}
	case last > 0:
		count("error over a streamed body: " + failure)
	case b.levels > 1:
		count("error over a merged body: " + failure)
	default:
		count("error without a body: " + failure)
	}
}
