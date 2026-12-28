package stmttest

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// CompoundModel is a select with a compound in it, by s4ql's rules: the statement, or a body of it, or of
// one of its arms. The model runs every arm alone, as [BodyModel] writes it for SQLite, in every direction
// that s4ql can draw for it, and puts the rows of the arms together itself: one arm after the other
// up to the first error, each row once for UNION, and in the order of an ORDER BY up to its LIMIT. A select
// around the compound then reads literal rows, as one around a streamed body does. SQLite never sees the
// compound, and so can move nothing into an arm or out of one.
type CompoundModel struct {
	args  []any
	table func(n stmt.Name) JoinTable
	// forced is the access of every arm, or nil.
	forced *Access
	query  JoinQuery
	// sel is the statement, arms its arms in the order of the text, and refusals the messages with one of
	// which s4ql refuses it: one for each select in it that is refused.
	sel      *stmt.Select
	arms     []*stmt.Select
	refusals []string
	// needs and unasked are those of the arms and of the selects around them, as [BodyModel] has them.
	needs   string
	unasked bool
	// drawn is whether every select runs in every direction, also where s4ql reads forward: see
	// [CompoundModel.depends].
	drawn bool
	// inner is whether another select reads the rows of sel.
	inner bool
	// reals is whether a table is one of [JoinTable.Reals].
	reals bool
	// refuses and loose are those of [BodyModel], and mixes whether [BodyModel.mixes] holds, of any select that ran.
	refuses, loose, mixes bool
	// sorted are the arms whose rows SQLite can sort: those of a UNION, of a compound that [mixes], or of one with an
	// ORDER BY, and the arms in them.
	sorted map[*stmt.Select]bool
	// made holds the answers of the selects that are run already: several arms can read one.
	made map[settledSelect]compoundAnswer
	// forward are the common table expressions that run forward for every place that reads them, as [forwardBodies] gives them.
	forward map[*stmt.Select]bool
}

// settledSelect is a select, and whether it runs forward since a select around it settles, as
// [bodySegment.settles] says.
type settledSelect struct {
	sel     *stmt.Select
	settled bool
}

// compoundAnswer is what a select can give: the names of its columns, and an outcome for each set of
// directions that gives another.
type compoundAnswer struct {
	names    []string
	outcomes []compoundRows
	// key, hidden, and alike say what tells the rows apart, as [bodyKey] does, of a select that is no compound.
	key           []int
	hidden, alike bool
	// zeros is that of the [bodySet] of the key, and reals says which columns can have a REAL.
	zeros bool
	reals []bool
}

// uncounted stands for the number of rows of an arm that fails, whose groups the model gives in no certain order.
const uncounted = -2

// compoundRows are the rows of a select up to its error.
type compoundRows struct {
	rows []string
	err  string
	// given is the number of rows of each arm in the select, or -1 where the model does not know that of any arm, or [uncounted], and compared the
	// number of rows of which the UNION that the select is drops the duplicates.
	given    []int
	compared int
	// none is whether no arm in it was asked for a row.
	none bool
	// ends has, while the rows of the arms are put together, how many there are up to the end of each arm.
	ends []int
}

// PlanCompound models the select q, which has a compound in it, with the arguments args, as [PlanBody]
// models one with a body. An error is a statement that it does not model.
func PlanCompound(q *stmt.Select, args []any, table func(n stmt.Name) JoinTable, forced *Access, query JoinQuery) (*CompoundModel, error) {
	m := &CompoundModel{sel: q, args: args, table: table, forced: forced, query: query, arms: Arms(q), made: map[settledSelect]compoundAnswer{}, sorted: map[*stmt.Select]bool{}}
	m.sorts(q)
	m.reals = slices.ContainsFunc(m.arms, func(s *stmt.Select) bool { return s.HasTable() && table(s.Table).Reals })
	return m, nil
}

// sorts puts the arms in the select s, or in its bodies, into [CompoundModel.sorted].
func (m *CompoundModel) sorts(s *stmt.Select) {
	if s.Body == nil {
		return
	}
	for _, arm := range append([]stmt.Arm{{Select: s.Body.Select}}, s.Body.Arms...) {
		m.sorted[arm.Select] = s.Compound && (m.sorted[s] || s.Distinct || s.OrderBy != nil || mixes(s))
		m.sorts(arm.Select)
	}
}

// mixes reports whether the select is a compound with arms after a UNION ALL that comes after a UNION.
func mixes(s *stmt.Select) bool {
	return s.Compound && !s.Distinct && s.Body.Select.Compound
}

// groupsExtremum reports whether the select s, or one in it, groups beside a min or max.
func groupsExtremum(s *stmt.Select) bool {
	return s.GroupBy != nil && s.GroupExtremum.Present() || s.Body != nil && (groupsExtremum(s.Body.Select) || slices.ContainsFunc(s.Body.Arms, func(a stmt.Arm) bool { return groupsExtremum(a.Select) }))
}

// Compounds reports whether the select, or a body in it, is a compound.
func Compounds(s *stmt.Select) bool { return CompoundOf(s) != nil }

// CompoundOf the select s gives s if it is a compound, or the first one in its bodies, or nil.
func CompoundOf(s *stmt.Select) *stmt.Select {
	for !s.Compound {
		if s.Body == nil {
			return nil
		}
		s = s.Body.Select
	}
	return s
}

// Arms of the compound that the select s is or reads, in the order of the text, where an arm that reads another
// compound stands for the arms of that; or s itself for a select without one.
func Arms(s *stmt.Select) []*stmt.Select {
	c := CompoundOf(s)
	if c == nil {
		return []*stmt.Select{s}
	}
	arms := Arms(c.Body.Select)
	for _, a := range c.Body.Arms {
		arms = append(arms, Arms(a.Select)...)
	}
	return arms
}

// ran gives the answer that [CompoundModel.of] gave for the select s.
func (m *CompoundModel) ran(s *stmt.Select) compoundAnswer {
	if a, ok := m.made[settledSelect{s, false}]; ok {
		return a
	}
	return m.made[settledSelect{s, true}]
}

// settles reports whether one of the selects from s to the compound c in its bodies takes its rows forward, as
// [bodySegment.settles] says, or numbers those of a UNION ALL, which can be equal in every column.
func settles(s, c *stmt.Select) bool {
	for ; s != c; s = s.Body.Select {
		g := bodySegment{sel: s}
		if g.settles() || g.numbers() && !c.Distinct {
			return true
		}
	}
	return false
}

// runsForward reports whether one of the bodies from the select s to the compound c in them is one of [CompoundModel.forward].
func (m *CompoundModel) runsForward(s, c *stmt.Select) bool {
	for s != c && !m.forward[s] {
		s = s.Body.Select
	}
	return m.forward[s]
}

// of gives the answer of the select s, all of which runs forward if settled.
func (m *CompoundModel) of(s *stmt.Select, settled bool) (compoundAnswer, error) {
	settled = settled && !m.drawn
	if a, ok := m.made[settledSelect{s, settled}]; ok {
		return a, nil
	}
	c := CompoundOf(s)
	var a compoundAnswer
	var err error
	switch c {
	case nil:
		a, err = m.over(s, nil, nil, compoundRows{given: []int{0}}, settled)
	case s:
		a, err = m.compound(s, settled)
	default:
		var in compoundAnswer
		if in, err = m.of(c, settled || settles(s, c) || m.runsForward(s, c)); err != nil || m.refusals != nil {
			return a, err
		}
		for _, rows := range in.outcomes {
			o, err := m.over(s, in.names, in.reals, rows, settled)
			if err != nil {
				return a, err
			}
			a.names, a.key, a.hidden, a.alike, a.zeros, a.reals = o.names, o.key, o.hidden, o.alike, o.zeros, o.reals
			a.add(o.outcomes...)
		}
	}
	if err == nil && len(a.outcomes) > 400 {
		err = errors.New("a compound with more than 400 outcomes")
	}
	m.made[settledSelect{s, settled}] = a
	return a, err
}

// add the outcomes that are not there yet.
func (a *compoundAnswer) add(outcomes ...compoundRows) {
	for _, o := range outcomes {
		if !slices.ContainsFunc(a.outcomes, func(p compoundRows) bool {
			return p.err == o.err && p.compared == o.compared && p.none == o.none && slices.Equal(p.rows, o.rows) && slices.Equal(p.given, o.given) && slices.Equal(p.ends, o.ends)
		}) {
			a.outcomes = append(a.outcomes, o)
		}
	}
}

// over runs the select s, which has no compound, or whose innermost body is one with the rows given, the
// names, and the columns with a REAL that reals says, in every direction, or forward if settled.
func (m *CompoundModel) over(s *stmt.Select, names []string, reals []bool, given compoundRows, settled bool) (compoundAnswer, error) {
	forced := m.forced
	var before *bodyRows
	if names != nil {
		before = &bodyRows{rows: given.rows, err: given.err}
		forced = nil
	} else if forced != nil && forced.Index != "" {
		innermost := s
		for innermost.Body != nil {
			innermost = innermost.Body.Select
		}
		if !innermost.HasTable() || !slices.ContainsFunc(m.table(innermost.Table).Indexes, func(ix TableIndex) bool { return ix.Name == forced.Index }) {
			forced = nil
		}
	}
	b, err := planBody(s, m.args, m.table, forced, m.query, before, names, reals)
	if err != nil {
		return compoundAnswer{}, err
	}
	a := compoundAnswer{names: b.columns, key: b.key, hidden: b.hidden, alike: b.alike, zeros: b.zeros}
	for _, c := range b.out {
		a.reals = append(a.reals, c.real)
	}
	m.needs, m.unasked = addNeeds(m.needs, b.needs), m.unasked || b.unasked
	if b.refusal != "" {
		m.refusals = append(m.refusals, b.refusal)
		return a, nil
	}
	if c := CompoundOf(s); c != nil {
		b.turns = !c.Distinct && c.OrderBy == nil && !c.Limited()
	}
	b.drawn, b.sorted, b.inner, b.settles = m.drawn, m.sorted[s], m.inner || s != m.sel, settled
	b.forward = m.forward
	loops := len(b.segments[0].tables) - 1
	bits := len(b.segments) + loops
	if settled {
		bits = 0
	}
	word := func(set int, from, n int) []string {
		var words []string
		for i := range n {
			words = append(words, map[bool]string{true: "backward", false: "forward"}[set>>(from+i)&1 == 1])
		}
		return words
	}
	for set := range 1 << bits {
		out, ran, err := b.Outcome(map[string]string{
			"statement.direction":        word(set, 0, 1)[0],
			"statement.bodies.direction": strings.Join(word(set, 1, len(b.segments)-1), ","),
			"statement.join.direction":   strings.Join(word(set, len(b.segments), loops), ","),
		})
		if err != nil {
			return a, err
		}
		m.refuses, m.loose, m.mixes = m.refuses || b.refuses, m.loose || b.loose, m.mixes || b.mixes()
		o := compoundRows{rows: out.Rows, err: out.Err, given: []int{len(out.Rows)}}
		if names != nil {
			o.given = slices.Clone(given.given)
			none := slices.ContainsFunc(ran, func(r *bodyRows) bool { return r.none })
			for i := range o.given {
				switch {
				case none:
					o.given[i] = 0
				case out.Err != given.err || slices.ContainsFunc(ran, func(r *bodyRows) bool { return r.unsure && r.err != "" }):
					o.given[i] = -1
				}
			}
			o.none = none
		}
		if names == nil && settled && out.Err != "" && slices.ContainsFunc(b.segments, func(g *bodySegment) bool { return g.sel.GroupBy != nil }) {
			// How many groups come before the one that fails is a matter of SQLite's order of the groups.
			o.given = []int{uncounted}
		}
		a.add(o)
	}
	return a, nil
}

// compound puts the rows of the arms of s together, which run forward if settled, for a UNION, and for a LIMIT.
func (m *CompoundModel) compound(s *stmt.Select, settled bool) (compoundAnswer, error) {
	a := compoundAnswer{outcomes: []compoundRows{{}}}
	arms := []*stmt.Select{s.Body.Select}
	for _, arm := range s.Body.Arms {
		arms = append(arms, arm.Select)
	}
	// SQLite merges the rows of the arms after a UNION into those of the UNION, each sorted by every column, and a body gives
	// its rows so. The order of those of a statement is open.
	merges := mixes(s) && s.OrderBy == nil && (m.inner || s != m.sel)
	sorted := s.Distinct || s.OrderBy != nil || merges
	for i, arm := range arms {
		next, err := m.of(arm, settled || s.Distinct || s.Limited())
		if err != nil {
			return a, err
		}
		if m.refusals != nil {
			// The others can be refused too, and the model does not say which comes first.
			continue
		}
		if i == 0 {
			a.names, a.reals = next.names, make([]bool, len(next.names))
		}
		if len(next.names) != len(a.names) {
			return a, errors.New("arms with other numbers of columns")
		}
		for k, real := range next.reals {
			a.reals[k] = a.reals[k] || real
		}
		before := a.outcomes
		a.outcomes = nil
		for _, o := range before {
			if o.err != "" {
				o.given = append(slices.Clone(o.given), make([]int, len(Arms(arm)))...)
				a.add(o)
				continue
			}
			for _, p := range next.outcomes {
				a.add(compoundRows{rows: slices.Concat(o.rows, p.rows), err: p.err, given: slices.Concat(o.given, p.given), ends: append(slices.Clone(o.ends), len(o.rows)+len(p.rows))})
			}
		}
		if len(a.outcomes) > 400 {
			return a, errors.New("a compound with more than 400 outcomes")
		}
	}
	if m.refusals != nil {
		return a, nil
	}
	limit := int64(-1)
	if s.Limited() {
		n, ok := BoundValue(s.Limit, m.args).(int64)
		if !ok {
			return a, errors.New("a LIMIT that is no integer")
		}
		limit = n
	}
	by, err := m.order(s, a.names)
	if err != nil {
		return a, err
	}
	if s.Limited() {
		for i := range a.names {
			if !slices.ContainsFunc(by, func(o compoundTerm) bool { return o.column == i }) {
				refusal := "LIMIT on a compound SELECT without ORDER BY"
				if s.OrderBy != nil {
					refusal = "LIMIT on a compound SELECT whose rows can tie in the ORDER BY"
				}
				m.refusals = append(m.refusals, refusal)
				break
			}
		}
	}
	if !sorted {
		return a, nil
	}
	before := a.outcomes
	a.outcomes = nil
	for _, o := range before {
		if limit == 0 {
			a.add(compoundRows{given: make([]int, len(o.given)), none: true})
			continue
		}
		if o.err != "" {
			// Every arm is read before the first row is given.
			o.rows = nil
			a.add(o)
			continue
		}
		if s.Distinct {
			o.compared = len(o.rows)
			o.rows, o.ends = lastArms(s.Body, o), nil
		}
		for _, backward := range []bool{false, true} {
			if backward && (!s.Distinct && !merges || settled || s.Limited() && !m.drawn) {
				break
			}
			terms := slices.Clone(by)
			for i := range a.names {
				if (s.Distinct || merges) && !slices.ContainsFunc(by, func(o compoundTerm) bool { return o.column == i }) {
					// What the ORDER BY leaves open.
					terms = append(terms, compoundTerm{i, backward})
				}
			}
			p := o
			if p.rows, err = m.sort(o.rows, len(a.names), terms); err != nil {
				return a, err
			}
			if limit >= 0 && int64(len(p.rows)) > limit {
				p.rows = p.rows[:limit]
			}
			a.add(p)
		}
	}
	return a, nil
}

// lastArms gives one of the rows of the arms of the UNION b that are equal: that of the last arm after a UNION that
// has one, and else of the first arm, and in an arm the first.
func lastArms(b *stmt.Body, o compoundRows) []string {
	shown, start := map[string]string{}, 0
	for i, end := range o.ends {
		here := map[string]bool{}
		for _, row := range o.rows[start:end] {
			key := withoutZeroSigns(row)
			if _, had := shown[key]; !had || !here[key] && i > 0 && b.Arms[i-1].Union {
				shown[key] = row
			}
			here[key] = true
		}
		start = end
	}
	return slices.Sorted(maps.Values(shown))
}

// withoutZeroSigns gives the row with 0.0 for -0.0, which are equal.
func withoutZeroSigns(row string) string {
	values := strings.Split(row, ",")
	for i, v := range values {
		if v == "real -0" || v == "-0" {
			values[i] = strings.Replace(v, "-", "", 1)
		}
	}
	return strings.Join(values, ",")
}

// equalRows reports whether the rows are the same, or, if loose, but for the signs of zeros.
func equalRows(a, b []string, loose bool) bool {
	return slices.EqualFunc(a, b, func(a, b string) bool {
		return a == b || loose && withoutZeroSigns(a) == withoutZeroSigns(b)
	})
}

// compoundTerm is a term of an ORDER BY: the position of a result column, from 0.
type compoundTerm struct {
	column     int
	descending bool
}

// textArms gives the arms of the compound s as its text has them: those before the last UNION stand in one arm of it, and
// one that reads a compound is an arm itself.
func textArms(s *stmt.Select) []*stmt.Select {
	var arms []*stmt.Select
	for c := s; c.Compound; c = c.Body.Select {
		var here []*stmt.Select
		if !c.Body.Select.Compound {
			here = append(here, c.Body.Select)
		}
		for _, a := range c.Body.Arms {
			here = append(here, a.Select)
		}
		arms = append(here, arms...)
	}
	return arms
}

// order gives the terms of the ORDER BY of the compound s, whose first arm has the names: a position, or the name
// of a result column of the first arm that has it as an alias or from a *, or as the column that it is.
func (m *CompoundModel) order(s *stmt.Select, names []string) ([]compoundTerm, error) {
	var terms []compoundTerm
	arms := textArms(s)
	for _, o := range s.OrderBy {
		at := o.Position - 1
		for n := 0; o.Position == 0 && at < 0 && n < len(arms); n++ {
			var err error
			if at, err = m.resultNamed(arms[n], o.Name); err != nil {
				return nil, err
			}
		}
		if at < 0 || at >= len(names) {
			return nil, fmt.Errorf("an ORDER BY %v that no arm has", o.Name.Raw)
		}
		terms = append(terms, compoundTerm{at, o.Descending})
	}
	return terms, nil
}

// resultNamed gives the position, from 0, of the result column of the arm that the name n of an ORDER BY is, or -1:
// the first with it as an alias or from a *, for a name without its table, or else the first that is the column
// of its tables with the name, which no other of them has.
func (m *CompoundModel) resultNamed(arm *stmt.Select, n stmt.Name) (int, error) {
	type column struct{ table, name string }
	var from []column
	switch {
	case arm.Body != nil:
		a := m.ran(arm.Body.Select)
		if a.names == nil {
			var err error
			if a, err = m.of(arm.Body.Select, true); err != nil {
				return -1, err
			}
		}
		table := arm.Body.Name.Value
		if arm.Alias.Raw != "" {
			table = arm.Alias.Value
		}
		for i, name := range a.names {
			if arm.Body.Columns != nil {
				name = arm.Body.Columns[i].Value
			}
			from = append(from, column{asciiFold(table), asciiFold(name)})
		}
	case arm.HasTable():
		add := func(table, alias stmt.Name) {
			name := table.Value
			if alias.Raw != "" {
				name = alias.Value
			}
			for _, c := range m.table(table).Columns {
				from = append(from, column{asciiFold(name), asciiFold(c.Name)})
			}
		}
		add(arm.Table, arm.Alias)
		for _, j := range arm.Joins {
			add(j.Table, j.Alias)
		}
	}
	// find the one column of the name, or -1.
	find := func(n stmt.Name) int {
		at := -1
		for i, c := range from {
			if c.name != asciiFold(n.Value) || n.Qualifier != "" && c.table != asciiFold(n.Qualifier) {
				continue
			}
			if at >= 0 {
				return -1
			}
			at = i
		}
		return at
	}
	list := slices.Clone(arm.Results)
	for _, c := range arm.Columns {
		list = append(list, stmt.ResultColumn{Column: c})
	}
	if list == nil {
		list = []stmt.ResultColumn{{Star: true}}
	}
	var names []string
	var is []int
	for _, r := range list {
		switch {
		case r.Star:
			for i, c := range from {
				if r.StarTable.Raw == "" || c.table == asciiFold(r.StarTable.Value) {
					names, is = append(names, c.name), append(is, i)
				}
			}
		case r.Column.Raw != "":
			names, is = append(names, asciiFold(r.Alias.Value)), append(is, find(r.Column))
		default:
			names, is = append(names, asciiFold(r.Alias.Value)), append(is, -1)
		}
	}
	if n.Qualifier == "" {
		if at := slices.Index(names, asciiFold(n.Value)); at >= 0 {
			return at, nil
		}
	}
	if at := find(n); at >= 0 {
		return slices.Index(is, at), nil
	}
	return -1, nil
}

// sort the rows of so many columns by the terms, where rows that tie keep their order.
func (m *CompoundModel) sort(rows []string, columns int, terms []compoundTerm) ([]string, error) {
	if len(rows) < 2 {
		return rows, nil
	}
	var by []string
	for _, t := range terms {
		by = append(by, fmt.Sprintf(`+a."c%v"%v`, t.column, map[bool]string{true: " desc"}[t.descending]))
	}
	source, err := literalRows(stagedSegment(columns).tables[0].Columns[1:], rows)
	if err != nil {
		return nil, err
	}
	var list []string
	for i := range columns {
		list = append(list, fmt.Sprintf(`a."c%v"`, i))
	}
	return m.query("select "+strings.Join(list, ", ")+" from "+source+" order by "+strings.Join(append(by, `a."seq"`), ", "), nil)
}

// Refusals are the starts of the messages with one of which s4ql refuses the statement. An error is one of the query.
func (m *CompoundModel) Refusals() ([]string, error) {
	_, err := m.of(m.sel, false)
	return m.refusals, err
}

// Result is an outcome of the statement, one without an error if there is one, and whether every error comes before a
// row is read: as soon as the statement runs.
func (m *CompoundModel) Result() (JoinOutcome, bool, error) {
	a, err := m.of(m.sel, false)
	if err != nil || m.refusals != nil {
		return JoinOutcome{}, false, err
	}
	is := a.outcomes[0]
	for _, o := range a.outcomes {
		if o.err == "" {
			is = o
			break
		}
	}
	return JoinOutcome{Rows: is.rows, Err: is.err}, is.none && is.err != "", nil
}

// Judge compares the outcome got and its event with the model, and counts what the statement reached.
func (m *CompoundModel) Judge(got JoinOutcome, count func(kind string)) (string, error) {
	if count == nil {
		count = func(string) {}
	}
	a, err := m.of(m.sel, false)
	if err != nil {
		return "", err
	}
	if refusesGroups(m.sel, got) {
		count("refused: " + GroupsUnsure)
		return "", nil
	}
	if strings.HasPrefix(got.Refused, MixedZeros) {
		// A select that the rules refuse for another reason too has not run.
		if mixes := m.mixes || m.refusals != nil && groupsExtremum(m.sel); !mixes || len(got.Rows) > 0 {
			return fmt.Sprintf("the engine refuses the compound select with %q after the rows %v, and the model has such a GROUP BY: %v", got.Refused, got.Rows, mixes), nil
		}
		count("refused: " + MixedZeros)
		return "", nil
	}
	if m.refusals != nil || got.Refused != "" {
		at := slices.IndexFunc(m.refusals, func(start string) bool { return refusedWith(got.Refused, start) })
		switch {
		case at < 0:
			return fmt.Sprintf("the engine refuses the compound select with %q, and the rules with %q", got.Refused, m.refusals), nil
		case len(got.Rows) > 0:
			return fmt.Sprintf("the engine refuses the compound select after the rows %v", got.Rows), nil
		}
		count("refused by the rules: " + m.refusals[at])
		return "", nil
	}
	if m.refuses {
		return fmt.Sprintf("a compound that is not refused, a select of which has groups with zeros of both signs: the engine gives the rows %v", got.Rows), nil
	}
	outcomes := a.outcomes
	if got.First {
		outcomes = slices.Clone(outcomes)
		for i, o := range outcomes {
			if len(o.rows) > 0 {
				outcomes[i].rows, outcomes[i].err = o.rows[:1], ""
			}
		}
	}
	var failure string
	var is *compoundRows
	for i, o := range outcomes {
		if o.err != got.Err || !equalRows(o.rows, got.Rows, m.loose) {
			continue
		}
		if failure = m.judgeEvent(got, o); failure == "" {
			is = &outcomes[i]
			break
		}
	}
	switch {
	case failure != "" && is == nil:
		return failure, nil
	case is == nil:
		want, how := m.difference(got, outcomes)
		return fmt.Sprintf("a compound select %v: the engine gives the error %q and the rows %v, and the model, among %v outcomes, the error %q and the rows %v",
			how, got.Err, got.Rows, len(outcomes), want.err, want.rows), nil
	case got.First:
		count("first row over a compound")
		return "", nil
	}
	if err := m.kinds(*is, a, count); err != nil || !m.reals {
		return "", err
	}
	depends, err := m.depends(*is)
	if depends {
		c, form := CompoundOf(m.sel), "no clause"
		if m.sel != c {
			form = (&bodySegment{sel: m.sel, staged: 0}).form()
		}
		count("answer that another order changes: " + form + " over a " + map[bool]string{true: "UNION", false: "UNION ALL"}[c.Distinct])
	}
	return "", err
}

// depends reports whether the statement, whose outcome is o, would give other rows, or an error or none, if its arms ran
// backward, as [BodyModel.depends] does.
func (m *CompoundModel) depends(o compoundRows) (bool, error) {
	turned := *m
	turned.drawn, turned.made = true, map[settledSelect]compoundAnswer{}
	a, err := turned.of(m.sel, false)
	return slices.ContainsFunc(a.outcomes, func(p compoundRows) bool {
		return differ(JoinOutcome{Rows: o.rows, Err: o.err}, JoinOutcome{Rows: p.rows, Err: p.err})
	}), err
}

// difference names how got differs from the nearest of the outcomes, which it gives.
func (m *CompoundModel) difference(got JoinOutcome, outcomes []compoundRows) (compoundRows, string) {
	ways := []string{"with its rows in another order", "with other rows before its error", "with rows too many", "without some rows", "with other rows", "with another error"}
	best, want := len(ways)-1, outcomes[0]
	for _, o := range outcomes {
		lacks, has := without(o.rows, got.Rows), without(got.Rows, o.rows)
		way := 4
		switch {
		case o.err != got.Err:
			way = 5
		case o.err != "":
			way = 1
		case len(lacks) == 0 && len(has) == 0:
			way = 0
		case len(lacks) == 0:
			way = 2
		case len(has) == 0:
			way = 3
		}
		if way < best {
			best, want = way, o
		}
	}
	return want, ways[best]
}

// judgeEvent compares the event with the outcome o: the arms, their tables, and the rows of each.
func (m *CompoundModel) judgeEvent(got JoinOutcome, o compoundRows) string {
	if got.Event == nil {
		return ""
	}
	want := map[string]string{"statement.arms": fmt.Sprint(len(m.arms))}
	if o.none && (o.err != "" || got.Event["statement.arms"] == "") {
		// It fails before it has a source, or a condition without a column is false, and the event says less.
		return ""
	}
	if !got.First && !slices.Contains(o.given, -1) {
		var rows []string
		counted := strings.Split(got.Event["statement.arms.rows"], ",")
		for i, n := range o.given {
			if n == uncounted && i < len(counted) {
				rows = append(rows, counted[i])
				continue
			}
			rows = append(rows, fmt.Sprint(n))
		}
		want["statement.arms.rows"] = strings.Join(rows, ",")
	}
	if got.Err == "" {
		var tables []string
		for _, arm := range m.arms {
			for arm.Body != nil {
				arm = arm.Body.Select
			}
			tables = append(tables, asciiFold(arm.Table.Value))
		}
		if names := got.Event["statement.arms.table"]; asciiFold(names) != strings.Join(tables, ",") {
			return fmt.Sprintf("the event of the compound select has statement.arms.table %q, and the model %q", names, strings.Join(tables, ","))
		}
	}
	if m.sel.Compound && m.sel.Distinct && got.Err == "" && !o.none && !got.First {
		want["statement.distinct.rows"] = fmt.Sprint(o.compared)
	}
	if !m.unasked {
		want["statement.order.unique"] = addNeeds(m.needs, got.Needs)
	}
	for _, k := range []string{"statement.arms", "statement.arms.rows", "statement.distinct.rows", "statement.order.unique"} {
		if v, ok := want[k]; ok && got.Event[k] != v {
			return fmt.Sprintf("the event of the compound select has %v %q, and the model %q", k, got.Event[k], v)
		}
	}
	return ""
}

// kinds counts what the statement reached, whose rows are those of o, one of the outcomes of a.
func (m *CompoundModel) kinds(o compoundRows, a compoundAnswer, count func(string)) error {
	c := CompoundOf(m.sel)
	where := "a statement"
	if c != m.sel {
		where = "a body"
	}
	operators := map[bool]bool{}
	var all []stmt.Arm
	for s := c; ; s = s.Body.Select {
		all = append(all, s.Body.Arms...)
		if !s.Body.Select.Compound {
			break
		}
	}
	for _, arm := range all {
		operators[arm.Union] = true
	}
	words := map[int]string{1: "UNION ALL", 2: "UNION", 3: "UNION ALL and UNION"}
	n := 0
	if operators[false] {
		n++
	}
	if operators[true] {
		n += 2
	}
	count(words[n] + " as " + where)
	count(fmt.Sprintf("compound of %v arms", len(all)+1))
	if len(m.arms) > len(all)+1 {
		count("compound in an arm of another")
	}
	bodies := map[*stmt.Body]int{}
	for _, arm := range m.arms {
		form := "no clause"
		switch s := arm; {
		case s.Distinct:
			form = "DISTINCT"
		case s.GroupBy != nil:
			form = "GROUP BY"
		case s.HasAggregate():
			form = "an aggregate"
		case s.Body != nil:
			form = "a body"
		case !s.HasTable():
			form = "no table"
		case len(s.Joins) > 1:
			form = "a join of three tables"
		case len(s.Joins) > 0:
			form = "a join"
		}
		count("arm with " + form)
		if arm.Body != nil {
			bodies[arm.Body]++
		}
	}
	for _, n := range bodies {
		if n > 1 {
			count("common table expression that several arms read")
			break
		}
	}
	order := "no ORDER BY"
	if c.OrderBy != nil {
		order = "ORDER BY"
	}
	if c.Limited() {
		order += " and LIMIT"
	}
	count("compound with " + order)
	for _, t := range c.OrderBy {
		if t.Name.Qualifier != "" {
			count("ORDER BY of a name with its table")
			break
		}
	}
	for _, t := range c.OrderBy {
		if t.Position > 0 {
			continue
		}
		at, err := m.resultNamed(textArms(c)[0], t.Name)
		if err != nil {
			return err
		}
		if at < 0 {
			count("ORDER BY of a name of a later arm")
			break
		}
	}
	if m.sel != c {
		around := m.sel
		for around.Body.Select != c {
			around = around.Body.Select
		}
		form := "no clause"
		switch {
		case around.Distinct:
			form = "DISTINCT"
		case around.GroupBy != nil:
			form = "GROUP BY"
		case around.HasAggregate():
			form = "an aggregate"
		case around.Limited():
			form = "ORDER BY and LIMIT"
		}
		count("select over a compound with " + form)
		if around.Where != nil {
			count("condition over a compound")
		}
	}
	if len(a.outcomes) > 1 {
		count("compound whose rows can come in several orders")
	}
	if c.Distinct {
		m.duplicates(c, count)
	}
	for i := range m.ran(c).names {
		integers, reals := false, false
		for _, row := range m.ran(c).outcomes[0].rows {
			values, err := splitRow(row)
			if err != nil {
				return err
			}
			switch values[i].(type) {
			case int64:
				integers = true
			case float64:
				reals = true
			}
		}
		if integers && reals {
			count("integers and reals in a column of a compound")
			break
		}
	}
	switch {
	case o.none:
		count("compound that is not run")
	case o.err != "":
		failure, _, _ := strings.Cut(o.err, " in ")
		failure, _, _ = strings.Cut(failure, " (at ")
		count("error in a compound: " + failure)
		if len(o.rows) > 0 {
			count("rows before the error of a compound")
		}
		if later := !slices.Contains(o.given, -1) && slices.ContainsFunc(m.ran(m.arms[len(m.arms)-1]).outcomes, func(p compoundRows) bool { return p.err == o.err }); later && c.Distinct {
			count("error of the last arm of a UNION")
		}
	case c.Limited():
		if limit, _ := BoundValue(c.Limit, m.args).(int64); limit > 0 {
			total := 0
			for _, n := range o.given {
				total += max(n, 0)
			}
			if int64(total) > limit {
				count("LIMIT that cuts a compound")
			}
		}
	}
	return nil
}

// duplicates counts which rows the UNION c drops.
func (m *CompoundModel) duplicates(c *stmt.Select, count func(string)) {
	arms := []*stmt.Select{c.Body.Select}
	for _, a := range c.Body.Arms {
		arms = append(arms, a.Select)
	}
	within, across, null := false, false, false
	// signs has a row of an earlier arm with the signs of its zeros, by the row without them.
	seen, signs := map[string]bool{}, map[string]string{}
	merged, after := map[string]bool{}, ""
	for i, arm := range arms {
		if i > 0 && !c.Body.Arms[i-1].Union {
			after = ", after a UNION ALL"
		}
		outcomes := m.ran(arm).outcomes
		if len(outcomes) == 0 {
			continue
		}
		here, zeros := map[string]bool{}, map[string]string{}
		for _, row := range outcomes[0].rows {
			signed := row
			row = withoutZeroSigns(row)
			if zeros[row] != "" && zeros[row] != signed {
				merged["within an arm"+after] = true
			}
			if signs[row] != "" && signs[row] != signed {
				merged["across arms"+after] = true
			}
			zeros[row] = signed
			across = across || seen[row]
			within = within || here[row]
			null = null || (seen[row] || here[row]) && slices.Contains(strings.Split(row, ","), "null")
			here[row] = true
		}
		for row := range here {
			seen[row] = true
			signs[row] = zeros[row]
		}
	}
	for where := range merged {
		count("zeros of both signs that a UNION merges: " + where)
	}
	what := "none"
	switch {
	case across && within:
		what = "within an arm and across arms"
	case across:
		what = "across arms"
	case within:
		what = "within an arm"
	}
	if null {
		what += ", with NULL"
	}
	count("duplicates that a UNION drops: " + what)
}
