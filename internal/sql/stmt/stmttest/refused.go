package stmttest

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/parser"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/token"
)

// Refused is a statement with forms that s4ql refuses and names a rewrite for, as [DrawRefused] draws it.
type Refused struct {
	Src  string
	Args []any
	// Forms are the names of the refused forms in the statement, for counts.
	Forms []string
	// Ordered reports whether the statement is a select whose ORDER BY leaves no two rows tied.
	Ordered bool
	// Table is the table that the statement writes, or "" for a select.
	Table string
}

// FollowStatement reads the message of a refusal of src with the arguments args as an application does: the
// statement that it says to write instead, and its arguments. It gives false for a message that names none.
func FollowStatement(message, src string, args []any) (string, []any, bool) {
	says, rest, ok := strings.Cut(message, ":\n")
	at := strings.LastIndex(says, "write this statement, which gives the same rows")
	if !ok || at < 0 {
		return "", nil, false
	}
	says, rest = says[at:], rest[:strings.LastIndexByte(rest, '\n')]
	if strings.Contains(says, " in place of <primary key>") {
		rest = withKey(rest)
	}
	_, order, ok := strings.Cut(says, ", with the arguments in the order ")
	if !ok {
		return rest, args, true
	}
	order, _, _ = strings.Cut(order, ";")
	if order == "none" {
		return rest, nil, true
	}
	var ordered []any
	for name := range strings.SplitSeq(order, ", ") {
		i, err := strconv.Atoi(name)
		if err != nil {
			i = numberOf(src, name)
		}
		if i < 1 || i > len(args) {
			return "", nil, false
		}
		ordered = append(ordered, args[i-1])
	}
	return rest, ordered, true
}

// NamesMissingTable reports whether failed, the error of SQLite for a statement that the refusal of src says to write,
// is that of a missing table that src reads too. SQLite can run src all the same, as for a subquery beside a constant
// that is false: 0 and exists (select 1 from missing).
func NamesMissingTable(src, failed string) bool {
	_, name, ok := strings.Cut(failed, ": no such table: ")
	if !ok {
		return false
	}
	tree, _, err := parser.Parse(src)
	if err != nil || tree == nil {
		return false
	}
	found := false
	ast.Walk(tree, func(n ast.Node) bool {
		var table ast.QualifiedName
		switch n := n.(type) {
		case *ast.TableSource:
			table = n.Name
		case *ast.TargetTable:
			table = n.Name
		case *ast.InTable:
			table = n.Name
		}
		text := table.Name.Text
		if len(text) > 1 && strings.ContainsRune("\"\x60['", rune(text[0])) {
			text = text[1 : len(text)-1]
		}
		found = found || strings.EqualFold(text, name)
		return true
	})
	return found
}

// numberOf the parameter of the name in src, or 0: SQLite gives a ? and a new name the number after the highest one
// before it, and ?5 its own.
func numberOf(src, name string) int {
	highest := 0
	numbers := map[string]int{}
	for _, t := range token.Tokens(src) {
		text := t.Text(src)
		if t.Kind != token.Variable || numbers[text] != 0 {
			continue
		}
		n := highest + 1
		if i, err := strconv.Atoi(text[1:]); err == nil && text[0] == '?' {
			n = i
		}
		highest = max(highest, n)
		if text == name {
			return n
		}
		if text != "?" {
			numbers[text] = n
		}
	}
	return 0
}

// withKey puts the primary key of the table in place of <primary key> in the statement src, and sets every other column.
func withKey(src string) string {
	// Of the tables of [DrawRefused], and of the examples of [stmt.Refusals].
	keys := map[string][]string{"jobs": {"k"}, "people": {"p"}, "tags": {"id"}}
	columns := map[string][]string{"jobs": {"k", "g", "h", "s", "r", "done"}, "people": {"p", "k", "name", `"order"`}, "tags": {"id", "post_id", "tag"}}
	before, after, _ := strings.Cut(src, " (<primary key>) ")
	table, _, _ := strings.Cut(strings.TrimPrefix(before, "insert into "), " ")
	_, returning, returns := strings.Cut(after, " returning ")
	var set []string
	for _, c := range columns[table] {
		if !slices.Contains(keys[table], c) {
			set = append(set, c+" = excluded."+c)
		}
	}
	src = before + " (" + strings.Join(keys[table], ", ") + ") do update set " + strings.Join(set, ", ")
	if returns {
		src += " returning " + returning
	}
	return src
}

// RefusedSetup draws the statements that make the tables of [DrawRefused] and their rows. The columns hold few
// values, NULL, and texts that differ only in case, so that a wrong rule for one of them changes some row.
func RefusedSetup(r Rand) []string {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	setup := []string{
		"create table if not exists jobs (k int primary key, g int, h int not null, s text, r real, done int) strict, without rowid",
		"create table if not exists people (p int primary key, k int, name text, \"order\" int) strict, without rowid",
		"create index if not exists jobs_g on jobs (g)",
		"create index if not exists people_k on people (k)",
	}
	for k := range 7 + r.IntN(5) {
		setup = append(setup, fmt.Sprintf("insert into jobs values (%v, %v, %v, %v, %v, %v) on conflict (k) do nothing", k+1, pick("1", "2", "3", "null"), pick("0", "1", "2", "3"),
			pick("'a'", "'A'", "'b'", "'Bb'", "'b '", "''", "null"), pick("0.0", "1.5", "-2.0", "null"), pick("0", "1", "1", "null")))
	}
	for p := range 4 + r.IntN(4) {
		setup = append(setup, fmt.Sprintf("insert into people values (%v, %v, %v, %v) on conflict (p) do nothing", p+1, pick("1", "2", "3", "4", "5", "9", "null"), pick("'a'", "'A'", "'b'", "null"), pick("0", "1", "2", "null")))
	}
	return setup
}

// refusedDraw is a statement being drawn. The values of its parameters stand in its text as marks until
// [refusedDraw.finish] numbers them.
type refusedDraw struct {
	r      Rand
	values []any
	// jobs and people are what stands before a column of each table, such as "j.", or "".
	jobs, people string
	// both reports whether the select reads the two tables.
	both bool
	// plain is that no refused form is drawn, for a part that is none.
	plain int
	// writes is that the statement is an UPDATE or a DELETE.
	writes bool
	// using is that the select has a USING.
	using bool
}

func (d *refusedDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

// form is a mark of the refused form of the name, which stands before it in the text.
func (d *refusedDraw) form(name string) string { return "\x01" + name + "\x01" }

// mark of the value v, a parameter.
func (d *refusedDraw) mark(v any) string {
	d.values = append(d.values, v)
	return fmt.Sprintf("\x00%d\x00", len(d.values)-1)
}

// number is a literal or a parameter of an integer. null is whether it can be NULL.
func (d *refusedDraw) number(null bool) string {
	n := d.r.IntN(4)
	switch d.r.IntN(5) {
	case 0, 1:
		if null && d.r.IntN(4) == 0 {
			return d.mark(nil)
		}
		return d.mark(int64(n))
	case 2:
		if n > 0 && d.r.IntN(4) == 0 {
			return d.form("hex literal") + fmt.Sprintf("0x%x", n)
		}
	}
	return fmt.Sprint(n)
}

// text is a literal or a parameter of a text.
func (d *refusedDraw) text(null bool) string {
	s := d.pick("a", "A", "b", "BB", "B", "")
	if d.r.IntN(3) == 0 {
		if null && d.r.IntN(4) == 0 {
			return d.mark(nil)
		}
		return d.mark(s)
	}
	return "'" + s + "'"
}

// column of the statement in the way that it is spelled.
func (d *refusedDraw) column(qualifier, name string) string {
	if d.writes && qualifier != "" {
		qualifier = d.form("qualified name in a write") + qualifier
	}
	if d.r.IntN(14) == 0 {
		if name == `"order"` {
			return d.form("quoted name") + qualifier + d.pick("`order`", "[order]")
		}
		return d.form("quoted name") + qualifier + d.pick("`"+name+"`", "["+name+"]")
	}
	return qualifier + name
}

// integer is a value of an integer.
func (d *refusedDraw) integer(depth int) string {
	options := 8
	if d.both {
		options = 10
	}
	switch n := d.r.IntN(options); {
	case n < 3:
		return d.column(d.jobs, "g")
	case n < 4:
		return d.column(d.jobs, "h")
	case n < 5:
		return d.column(d.jobs, "k")
	case n < 6 && depth > 0:
		return "coalesce(" + d.integer(depth-1) + ", 0)"
	case n < 7 && depth > 0:
		return d.integer(0) + d.pick(" + ", " - ") + "1"
	case n < 8:
		if d.r.IntN(3) == 0 {
			return d.form("unary plus") + "+" + d.column(d.jobs, "g")
		}
		return d.column(d.jobs, "done")
	case n < 9:
		return d.column(d.people, "p")
	}
	return d.column(d.people, `"order"`)
}

// word is a value of a text.
func (d *refusedDraw) word(depth int) string {
	if d.both && d.r.IntN(3) == 0 {
		return d.column(d.people, "name")
	}
	if depth > 0 && d.r.IntN(4) == 0 {
		return d.pick("trim", "upper") + "(" + d.column(d.jobs, "s") + ")"
	}
	return d.column(d.jobs, "s")
}

// condition draws one with refused forms, of at most depth others in each other.
func (d *refusedDraw) condition(depth int) string {
	not := func() string {
		if d.r.IntN(3) == 0 {
			return "not "
		}
		return ""
	}
	n := d.r.IntN(26)
	if depth <= 0 {
		n = 4 + d.r.IntN(22)
	}
	switch n {
	case 0, 1:
		return d.condition(depth-1) + d.pick(" and ", " AND\n  ") + d.condition(depth-1)
	case 2:
		return "(" + d.condition(depth-1) + " or " + d.condition(depth-1) + ")"
	case 3:
		return d.form("NOT") + "not (" + d.condition(depth-1) + d.pick(" and ", " or ") + d.condition(depth-1) + ")"
	case 4, 5, 6:
		if d.r.IntN(3) == 0 {
			return d.form("BETWEEN") + d.word(1) + " " + not() + "between " + d.text(true) + " and " + d.text(true)
		}
		return d.form("BETWEEN") + d.integer(1) + " " + not() + "between " + d.number(true) + " and " + d.number(true)
	case 7, 8:
		is := d.form("IS a value") + d.pick(" is ", " is not ", " is distinct from ", " is not distinct from ")
		switch d.r.IntN(4) {
		case 0:
			return d.word(1) + is + d.text(true)
		case 1:
			return d.integer(0) + is + d.integer(0)
		case 2:
			return d.number(true) + is + d.integer(0)
		}
		return d.integer(1) + is + d.number(true)
	case 9:
		return d.form("NOT") + "not " + d.pick(d.integer(0)+" = "+d.number(true), d.word(0)+" is null", d.integer(0)+" in ("+d.number(true)+", "+d.number(true)+")", d.word(0)+" like 'a%'", d.column(d.jobs, "done"))
	case 10:
		return d.form("ISNULL") + d.pick(d.integer(1), d.word(1)) + d.pick(" isnull", " notnull", " not null")
	case 11:
		return d.form("a value as a condition") + d.pick(d.column(d.jobs, "done"), d.integer(0))
	case 12:
		if d.r.IntN(2) == 0 {
			return d.form("TRUE or FALSE") + d.integer(0) + d.pick(" is ", " is not ", " is distinct from ", " is not distinct from ") + d.pick("true", "FALSE", "(true)", "(false)")
		}
		return d.form("TRUE or FALSE") + d.column(d.jobs, "done") + d.pick(" = ", " <> ", " is ", " is not ") + d.pick("true", "FALSE")
	case 13, 14:
		switch d.r.IntN(4) {
		case 0:
			return d.form("COLLATE") + d.word(1) + " collate nocase " + not() + "in (" + d.text(false) + ", " + d.text(false) + ")"
		case 1:
			return d.form("COLLATE") + d.word(0) + d.pick(" collate binary", " collate rtrim") + d.pick(" = ", " < ") + d.text(true)
		}
		return d.form("COLLATE") + d.word(1) + d.pick(" = ", " <> ", " < ", " >= ") + d.text(true) + " collate nocase"
	case 15:
		x, y := d.integer(0), d.integer(0)
		return d.form("a row") + "(" + x + ", " + y + ")" + d.pick(" = ", " <> ", " < ", " <= ", " > ", " >= ") + "(" + d.number(true) + ", " + d.number(true) + ")"
	case 16:
		return d.form("function like") + "like(" + d.pick("'a%'", "'%b'", "'_'") + ", " + d.word(0) + ")"
	case 17:
		return d.form("empty IN") + d.integer(0) + " " + not() + "in ()"
	case 18:
		return d.form("parentheses") + "(" + d.integer(0) + ") = (" + d.number(true) + ")"
	case 19, 20:
		// EXISTS and NOT EXISTS run, and are to stay as they are in a rewrite.
		if d.jobs == "" || d.both || d.plain > 0 {
			break
		}
		inner := ""
		if d.r.IntN(2) == 0 {
			inner = " and " + d.pick("o.name is not null", "o.p > "+d.number(false), "o.name = "+d.text(false))
		}
		exists := "exists (select 1 from people as o where o.k = " + d.jobs + d.pick("k", "g") + inner + ")"
		if d.r.IntN(2) == 0 {
			return "not " + exists
		}
		return exists
	case 21:
		if d.plain == 0 && d.r.IntN(2) == 0 {
			// The list can give a column the name of another one, by which ORDER BY has the table's name before it.
			return d.form("subquery with the name of its table") + d.column(d.jobs, "k") + d.pick(" in ", " not in ") + "(select o." + d.pick("p", "p as k", "k as p") + " from people as o where o.k > 0 order by o." + d.pick("p", "k desc, o.p") + " limit 3)"
		}
		return "not exists (select 1 from people where p = " + d.number(true) + ")"
	}
	if d.r.IntN(2) == 0 {
		return d.word(0) + d.pick(" = ", " <> ", " > ") + d.text(true)
	}
	return d.integer(1) + d.pick(" = ", " <> ", " > ", " <= ") + d.number(true)
}

// result is a result column with refused forms, or a plain one.
func (d *refusedDraw) result() string {
	d.plain++
	defer func() { d.plain-- }()
	switch d.r.IntN(9) {
	case 0, 1:
		return d.form("a condition as a value") + d.condition(1)
	case 2:
		return d.form("CASE of a refused condition") + "case when " + d.condition(1) + " then " + d.text(true) + " when " + d.condition(0) + " then 'y' else " + d.text(false) + " end"
	case 3:
		return d.form("iif of a refused condition") + "iif(" + d.condition(1) + ", " + d.integer(0) + ", " + d.number(false) + ")"
	case 4:
		return d.integer(1) + " as " + d.pick("'x y'", "`v 1`", "[order]", "w")
	case 5:
		return d.form("alias without AS") + d.integer(1) + " z"
	}
	return d.pick(d.integer(1), d.word(1))
}

// aggregate is an aggregate with refused forms.
func (d *refusedDraw) aggregate() string {
	d.plain++
	defer func() { d.plain-- }()
	switch d.r.IntN(4) {
	case 0:
		return d.form("FILTER") + "count(*) filter (where " + d.condition(1) + ")"
	case 1:
		return d.form("FILTER") + d.pick("sum", "max", "count") + "(" + d.integer(0) + ") filter (where " + d.condition(0) + ")"
	case 2:
		return d.form("a condition as a value") + "sum(" + d.condition(0) + ")"
	}
	return "count(*)"
}

// from draws FROM, with the conditions that a comma join needs in WHERE.
func (d *refusedDraw) from() (from, where string) {
	alias := d.r.IntN(3)
	switch d.r.IntN(12) {
	case 0, 1, 2:
		return " from jobs", ""
	case 3:
		d.jobs = "j."
		return d.form("alias without AS") + " from jobs j", ""
	case 4:
		return d.form("INDEXED BY") + " from jobs " + d.pick("not indexed", "indexed by jobs_g"), ""
	case 5, 6:
		d.jobs = "j."
		return " from jobs as j", ""
	case 7:
		d.jobs = "jobs."
		return " from jobs", ""
	}
	d.both, d.jobs, d.people = true, "jobs.", "people."
	names := []string{"jobs", "people"}
	if alias > 0 {
		d.jobs, d.people, names = "j.", "o.", []string{"jobs as j", "people as o"}
	}
	switch d.r.IntN(4) {
	case 0:
		return d.form("comma join") + " from " + names[0] + d.pick(", ", " , ") + names[1], d.pick(d.jobs+"k = "+d.people+"k", d.people+"k = "+d.jobs+"g", d.jobs+"k = "+d.people+"k and "+d.people+"p > 1")
	case 1:
		d.using = true
		return d.form("USING") + " from " + names[0] + d.pick(" join ", " left join ", " inner join ") + names[1] + " using (k)", ""
	case 2:
		return d.form("RIGHT JOIN") + " from " + names[1] + " right join " + names[0] + " on " + d.jobs + "k = " + d.people + "k", ""
	}
	return d.form("join without ON") + " from " + names[0] + d.pick(" cross join ", " join ", " left join ", " LEFT OUTER JOIN ") + names[1], d.people + "k = " + d.jobs + d.pick("k", "g")
}

// DrawRefused draws a statement with refused forms over the tables of [RefusedSetup].
func DrawRefused(r Rand) Refused {
	for {
		d := &refusedDraw{r: r}
		s := Refused{}
		switch d.r.IntN(12) {
		case 0:
			s.Table = "jobs"
			d.write(&s)
		case 1:
			d.insert(&s)
		default:
			d.selects(&s)
		}
		d.finish(&s)
		// Some of the forms are refused only beside others.
		if _, err := stmt.Check(s.Src); err != nil {
			return s
		}
	}
}

// selects draws a select.
func (d *refusedDraw) selects(s *Refused) {
	from, where := d.from()
	var list []string
	total := d.r.IntN(6) == 0
	switch d.r.IntN(24) {
	case 0, 1:
		d.groups(s, from, where)
		return
	case 2:
		d.compound(s)
		return
	}
	for range 1 + d.r.IntN(3) {
		if total {
			list = append(list, d.aggregate())
		} else {
			list = append(list, d.result())
		}
	}
	if d.both && d.using && !total && d.r.IntN(2) == 0 {
		list = append(list, "k")
	}
	// A result column can have the name of a column of the tables, and ORDER BY can compute one of the list with
	// another argument.
	shadow, computes := "", ""
	if !total && d.r.IntN(4) == 0 {
		shadow = "g"
		if d.using && d.r.IntN(2) == 0 {
			shadow = "k"
		}
		list = append(list, d.integer(0)+" * -1 as "+shadow)
	} else if !total && d.r.IntN(4) == 0 {
		computes = "coalesce(" + d.jobs + "g, "
		list = append(list, computes+d.number(false)+") as c")
	}
	src := "select " + strings.Join(list, d.pick(", ", ", ", ",", " , ")) + from
	if d.r.IntN(5) > 0 {
		c := d.condition(2)
		if where != "" {
			c = d.pick(where+" and "+c, c+" and "+where)
		}
		where = c
	}
	if where != "" {
		src += " where " + where
	}
	if total {
		if d.r.IntN(4) == 0 {
			src += d.form("LIMIT of one row") + " limit 1"
		}
		s.Src = src
		return
	}
	if d.r.IntN(2) == 0 {
		s.Src = src
		return
	}
	// The keys of both tables leave no two rows tied.
	keys := d.jobs + "k"
	if d.both {
		keys += ", " + d.people + "p"
	}
	s.Ordered = true
	var terms string
	switch d.r.IntN(6) {
	case 5:
		terms = d.form("NULLS FIRST or NULLS LAST") + d.pick(d.jobs+"g", d.jobs+"s", "length("+d.word(0)+")") + d.pick("", " asc", " desc") + d.pick(" nulls first", " nulls last") + ", "
	case 0:
		terms = d.form("COLLATE in ORDER BY") + d.word(0) + " collate nocase" + d.pick("", " desc") + ", "
	case 1:
		terms = d.form("expression in ORDER BY") + d.pick("length("+d.word(0)+")", "coalesce("+d.integer(0)+", 2)") + d.pick("", " desc", " asc") + ", "
	case 2:
		terms = d.jobs + d.pick("g", "s") + d.pick(" desc, ", ", ")
	}
	if shadow != "" {
		terms = d.pick(shadow, d.form("unary plus")+"+"+d.jobs+"g") + d.pick(" desc, ", ", ")
	} else if computes != "" {
		terms = d.form("expression in ORDER BY") + computes + d.number(false) + ")" + d.pick(" desc, ", ", ")
	}
	src += " order by " + terms + keys
	switch d.r.IntN(5) {
	case 0:
		src += d.form("OFFSET") + " limit " + d.pick(d.number(false), "-1", "3") + " offset " + d.number(false)
	case 1:
		src += d.form("OFFSET") + " limit " + d.number(false) + ", " + d.number(false)
	case 2:
		src += " limit " + d.pick("1", "2", "5")
	}
	s.Src = src
}

// compound draws a compound select, whose columns are a text and the key of each table.
func (d *refusedDraw) compound(s *Refused) {
	*d = refusedDraw{r: d.r}
	first := "select s, k from jobs" + d.pick("", " as j") + " where " + d.condition(1)
	second := d.form("alias without AS") + "select o.name, o.p from people o where o.p " + d.form("BETWEEN") + "between " + d.number(false) + " and " + d.number(false)
	s.Src = first + d.pick(" union all ", " union ") + second
	if d.r.IntN(2) == 0 {
		s.Ordered = true
		s.Src += " order by 2, 1"
	}
}

// groups draws a select with GROUP BY.
func (d *refusedDraw) groups(s *Refused, from, where string) {
	if d.r.IntN(2) == 0 {
		c := d.condition(1)
		if where != "" {
			c = where + " and " + c
		}
		where = c
	}
	by := d.jobs + d.pick("g", "s", "h")
	s.Src = "select " + by + ", " + d.aggregate() + from
	if where != "" {
		s.Src += " where " + where
	}
	s.Src += " group by " + by
	d.plain++
	if d.r.IntN(2) == 0 {
		s.Src += " having " + d.pick("count(*)", "max("+d.jobs+"k)") + d.form("BETWEEN") + " between " + d.number(false) + " and 9"
	}
	d.plain--
	switch d.r.IntN(3) {
	case 0:
		s.Ordered = true
		s.Src += " order by " + by + d.form("NULLS FIRST or NULLS LAST") + d.pick("", " desc") + d.pick(" nulls first", " nulls last")
	case 1:
		s.Ordered = true
		s.Src += d.form("OFFSET") + " order by count(*) desc, " + by + " limit 2 offset 1"
	}
}

// write draws an UPDATE or a DELETE of jobs.
func (d *refusedDraw) write(s *Refused) {
	d.writes = true
	returning := ""
	name := "jobs"
	switch d.r.IntN(6) {
	case 0, 1:
		d.jobs = "jobs."
	case 2:
		d.jobs, name = "j.", d.form("alias in a write")+"jobs as j"
	}
	if d.r.IntN(3) == 0 {
		s.Src = "delete from " + name + " where " + d.condition(1)
		if d.r.IntN(2) == 0 {
			s.Src += " returning k, s"
		}
		return
	}
	var set string
	d.plain++
	switch d.r.IntN(4) {
	case 0:
		set = d.form("SET of a list") + "(g, s) = (" + d.integer(1) + ", " + d.word(1) + ")"
	case 1:
		set = d.form("NOT") + "done = not " + d.column(d.jobs, "done")
	case 2:
		set = d.form("a condition as a value") + "done = (" + d.condition(0) + "), h = 1"
	default:
		set = d.form("TRUE or FALSE") + "done = " + d.pick("true", "false") + ", g = " + d.integer(1)
	}
	d.plain--
	s.Src = "update " + name + " set " + set + " where " + d.condition(1)
	if d.r.IntN(2) == 0 {
		returning = " returning " + d.pick("k, done", "k, g, s")
	}
	s.Src += returning
}

// insert draws an INSERT OR IGNORE, an INSERT OR REPLACE, or a REPLACE.
func (d *refusedDraw) insert(s *Refused) {
	key := func() string { return d.pick(d.mark(int64(1+d.r.IntN(12))), fmt.Sprint(1+d.r.IntN(12))) }
	rows := 1
	verb := ""
	switch d.r.IntN(4) {
	case 0, 1:
		verb, rows = d.form("INSERT OR IGNORE")+"insert or ignore", 1+d.r.IntN(3)
	case 2:
		verb = d.form("INSERT OR REPLACE") + "insert or replace"
	default:
		verb = d.form("REPLACE") + "replace"
	}
	var values []string
	if d.r.IntN(2) == 0 {
		s.Table = "jobs"
		for range rows {
			values = append(values, "("+key()+", "+d.number(true)+", "+fmt.Sprint(d.r.IntN(4))+", "+d.text(true)+")")
		}
		s.Src = verb + " into jobs (k, g, h, s) values " + strings.Join(values, ", ")
	} else {
		s.Table = "people"
		for range rows {
			values = append(values, "("+key()+", "+d.text(true)+")")
		}
		s.Src = verb + " into people (p, name) values " + strings.Join(values, ", ")
	}
	if d.r.IntN(2) == 0 {
		s.Src += map[string]string{"jobs": " returning k, s", "people": " returning p, name"}[s.Table]
	}
}

// finish takes the marks of the refused forms out of the text, and puts the parameters in the places of theirs:
// ? in the order of the text, ?NNN in any order, or names, one of which can stand for two equal values.
func (d *refusedDraw) finish(s *Refused) {
	var b strings.Builder
	for i, part := range strings.Split(s.Src, "\x01") {
		if i%2 == 0 {
			b.WriteString(part)
		} else if !slices.Contains(s.Forms, part) {
			s.Forms = append(s.Forms, part)
		}
	}
	parts := strings.Split(b.String(), "\x00")
	n := len(parts) / 2
	style := d.r.IntN(5)
	numbers := make([]int, n)
	for i := range numbers {
		numbers[i] = i + 1
	}
	if n > 0 && style == 1 {
		s.Forms = append(s.Forms, "numbered parameter")
		for i := range numbers {
			j := d.r.IntN(i + 1)
			numbers[i], numbers[j] = numbers[j], numbers[i]
		}
		s.Args = make([]any, n)
	}
	if n > 0 && style == 2 {
		s.Forms = append(s.Forms, "named parameter")
	}
	b.Reset()
	for i, part := range parts {
		if i%2 == 0 {
			b.WriteString(part)
			continue
		}
		at, _ := strconv.Atoi(part)
		v := d.values[at]
		switch style {
		case 1:
			fmt.Fprintf(&b, "?%d", numbers[i/2])
			s.Args[numbers[i/2]-1] = v
		case 2:
			k := slices.Index(s.Args, v)
			if k < 0 {
				k = len(s.Args)
				s.Args = append(s.Args, v)
			}
			fmt.Fprintf(&b, ":v%d", k)
		default:
			b.WriteString("?")
			s.Args = append(s.Args, v)
		}
	}
	s.Src = b.String()
}
