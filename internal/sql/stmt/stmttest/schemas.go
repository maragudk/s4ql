package stmttest

import (
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/parser"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// SchemaTable is the name of the table of the tables and the indexes.
const SchemaTable = "sqlite_master"

// ReadsSchema reports whether the statement of the text src reads [SchemaTable] in a FROM, at any depth.
func ReadsSchema(src string) bool {
	tree, _, err := parser.Parse(src)
	if err != nil || tree == nil {
		return false
	}
	found := false
	ast.Walk(tree, func(n ast.Node) bool {
		if t, ok := n.(*ast.TableSource); ok && strings.EqualFold(strings.Trim(t.Name.Name.Text, `"`), SchemaTable) {
			found = true
		}
		return !found
	})
	return found
}

// ChangesSchema reports whether a statement of the text src creates, drops, or alters a table or an index.
func ChangesSchema(src string) bool {
	tree, _ := parser.ParseAll(src)
	return slices.ContainsFunc(tree, func(s *ast.Statement) bool {
		switch s.Cmd.(type) {
		case *ast.CreateTable, *ast.CreateIndex, *ast.Drop, *ast.AlterTable:
			return true
		}
		return false
	})
}

// SchemaColumns are the columns of [SchemaTable] that s4ql has, of which the name is the key.
func SchemaColumns() []TableColumn {
	return []TableColumn{{Name: "type", Type: "TEXT"}, {Name: "name", Type: "TEXT", PrimaryKey: true, Place: 1}, {Name: "tbl_name", Type: "TEXT"}}
}

// SchemaIndexes are the indexes by which s4ql looks up a row of [SchemaTable] beside its key.
func SchemaIndexes() []TableIndex {
	return []TableIndex{
		{Name: "sqlite_master_type", Columns: []IndexKeyColumn{{Position: 0}}},
		{Name: "sqlite_master_tbl_name", Columns: []IndexKeyColumn{{Position: 2}}},
	}
}

// schemaSequence draws the calls of [Profile.Schema]: statements that change the schema, of four tables whose
// constraints are drawn anew for each creation and of four indexes, and reads of [SchemaTable] beside a
// table of names that the reads join. It follows which objects there are as if every statement succeeded,
// so most statements name one that is there, and some do not.
type schemaSequence struct {
	tables, indexes []*schemaObject
	// queue holds the setup, and then the calls that follow the advice of a refusal.
	queue []Call
}

// schemaObject is a table or an index of a [schemaSequence].
type schemaObject struct {
	// name as a statement writes it, and value as [SchemaTable] holds it.
	name, value string
	live        bool
	// added is whether a table has the column that an ALTER TABLE adds.
	added bool
}

// schemaDraw draws the parts of one call. Every part writes its arguments in the order of the text.
type schemaDraw struct {
	*timeDraw
	s *schemaSequence
}

func newSchemaSequence(r Rand) *schemaSequence {
	object := func(name, value string) *schemaObject { return &schemaObject{name: name, value: value} }
	s := &schemaSequence{
		tables:  []*schemaObject{object("s1", "s1"), object("S_2", "S_2"), object(`"s 3"`, "s 3"), object(`"it's ""4"""`, `it's "4"`)},
		indexes: []*schemaObject{object("i1", "i1"), object("I_2", "I_2"), object(`"i 3"`, "i 3"), object("s0", "s0")},
	}
	d := schemaDraw{&timeDraw{r: r}, s}
	for range 2 {
		// Twice, for a sequence whose first creation failed.
		s.queue = append(s.queue, Call{Src: "create table if not exists names (name text primary key, kind text, sql int) strict, without rowid", Supported: true})
	}
	s.queue = append(s.queue,
		Call{Src: `insert into names values ('s1', 'table', 1), ('S_2', 'index', 2), ('s 3', 'table', null), ('it''s "4"', null, 4), ('names', 'table', 5), ('i1', 'index', 6), ('nosuch', 'table', 7) on conflict do nothing`, Supported: true})
	for range 3 {
		s.queue = append(s.queue, d.with(schemaDraw.create))
	}
	return s
}

// with gives the call of the text that f draws, with the arguments of f alone.
func (d schemaDraw) with(f func(d schemaDraw) string) Call {
	d.timeDraw = &timeDraw{r: d.r}
	return d.call(f(d))
}

// call of the text src, which gives rows also where a WITH is before its SELECT.
func (d schemaDraw) call(src string) Call {
	c := d.timeDraw.call(src)
	c.Query = c.Query || strings.HasPrefix(src, "with ")
	return c
}

// next call of the sequence.
func (s *schemaSequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	d := schemaDraw{&timeDraw{r: r}, s}
	switch n := r.IntN(40); {
	case n < 6:
		return d.call(d.create())
	case n < 8:
		return d.call(d.drop())
	case n < 12:
		return d.call(d.createIndex())
	case n < 14:
		return d.call(d.dropIndex())
	case n < 15:
		return d.call(d.add())
	case n < 17:
		return d.call(d.write())
	case n < 19:
		return d.refused()
	case n < 20:
		c := d.call(d.misnamed())
		c.Names = true
		return c
	}
	return d.call(d.read())
}

// table draws one of the tables, most often one that is there, or that is not.
func (d schemaDraw) table(live bool) *schemaObject { return d.object(d.s.tables, live) }

func (d schemaDraw) object(of []*schemaObject, live bool) *schemaObject {
	if d.r.IntN(8) > 0 {
		if some := slices.DeleteFunc(slices.Clone(of), func(o *schemaObject) bool { return o.live != live }); len(some) > 0 {
			of = some
		}
	}
	return of[d.r.IntN(len(of))]
}

// spelled gives the name of o as a statement can write it: in another case of its letters now and then.
func (d schemaDraw) spelled(o *schemaObject) string {
	if d.r.IntN(4) == 0 {
		return strings.ToUpper(o.name)
	}
	return o.name
}

// create a table: a key of one column or of two, on a column or as a constraint, among none to four
// constraints of uniqueness, before and after it, which number the indexes that SQLite makes for them. Its
// columns have the same types in every table, so that no write is refused for the type of a value.
func (d schemaDraw) create() string {
	t := d.table(false)
	key := d.pick("a", "a", "a", "a, b", "b, a", "c, a")
	inKey := func(c string) bool { return slices.Contains(strings.Split(key, ", "), c) }
	inline := !strings.Contains(key, ",") && d.r.IntN(3) > 0
	taken := map[string]bool{key: true}
	var parts []string
	for _, c := range []string{"a " + d.pick("int", "integer"), "b int", "c text"} {
		name, _, _ := strings.Cut(c, " ")
		switch {
		case inline && name == key:
			c += " primary key"
		case !taken[name] && d.r.IntN(3) == 0:
			taken[name] = true
			c += " unique"
		}
		if !inKey(name) && d.r.IntN(6) == 0 {
			c += " not null"
		}
		parts = append(parts, c)
	}
	if d.r.IntN(2) == 0 {
		// The columns in another order put a constraint of a column before the key.
		parts[0], parts[1] = parts[1], parts[0]
	}
	var constraints []string
	for range d.r.IntN(4) {
		if set := d.pick("a", "b", "c", "a, b", "b, a", "c, b", "b, c, a"); !taken[set] {
			taken[set] = true
			constraints = append(constraints, "unique ("+set+")")
		}
	}
	if !inline {
		constraints = slices.Insert(constraints, d.r.IntN(len(constraints)+1), "primary key ("+key+")")
	}
	t.live, t.added = true, false
	return "create table " + d.pick("", "", "if not exists ") + d.spelled(t) + " (" + strings.Join(append(parts, constraints...), ", ") + ") strict, without rowid"
}

// drop a table, and with it its indexes.
func (d schemaDraw) drop() string {
	t := d.table(true)
	t.live = false
	return "drop table " + d.pick("", "", "if exists ") + d.spelled(t)
}

// createIndex on a table, now and then a unique one, which can fail for the rows of the table, or one of the
// name of a table.
func (d schemaDraw) createIndex() string {
	t, i := d.table(true), d.object(d.s.indexes, false)
	name := d.spelled(i)
	if d.r.IntN(10) == 0 {
		name = d.table(true).name
	} else {
		i.live = true
	}
	return "create " + d.pick("", "", "unique ") + "index " + d.pick("", "", "if not exists ") + name + " on " + d.spelled(t) + " (" + d.pick("a", "b", "b desc", "c, a desc", "b, c") + ")"
}

// dropIndex drops an index, or fails for one that a constraint made.
func (d schemaDraw) dropIndex() string {
	exists := d.pick("", "", "if exists ")
	if d.r.IntN(8) == 0 {
		return "drop index " + exists + d.pick("sqlite_autoindex_s1_1", "sqlite_autoindex_s1_2", `"sqlite_autoindex_S_2_1"`, `"SQLITE_autoindex_s 3_2"`)
	}
	i := d.object(d.s.indexes, true)
	i.live = false
	return "drop index " + exists + d.spelled(i)
}

// add a column to a table, which changes no object.
func (d schemaDraw) add() string {
	t := d.table(true)
	name := "z"
	if t.added {
		name = d.pick("z", "y")
	}
	t.added = true
	return "alter table " + d.spelled(t) + " add column " + name + " int"
}

// write rows of a table of the sequence or of the table of names, by what the schema holds.
func (d schemaDraw) write() string {
	switch d.r.IntN(5) {
	case 0:
		return "update names set sql = (select count(*) from sqlite_master where " + d.where("") + ")"
	case 1:
		return "delete from names where name not in (select name from sqlite_master where type = 'table') and sql > " + d.param(int64(3+d.r.IntN(6)))
	case 2:
		return "insert into names (name, kind) values (" + d.value() + ", " + d.param(d.pick("table", "index")) + ") on conflict (name) do update set kind = excluded.kind"
	}
	// A row with b twice, for a unique index that the rows break.
	return "insert into " + d.table(true).name + " (a, b, c) values (" + d.pick("1, 1, 'x'", "2, 1, 'y'", "3, 2, 'y'") + ") on conflict do nothing"
}

// maybe gives nothing, or before and what f draws, whose arguments are of the text then.
func (d schemaDraw) maybe(before string, f func() string) string {
	if d.r.IntN(2) == 0 {
		return ""
	}
	return before + f()
}

// value draws a name of an object, as a literal or a parameter: one of the sequence, one of an index that a
// constraint made, one in another case, or none.
func (d schemaDraw) value() string {
	o := d.object(slices.Concat(d.s.tables, d.s.indexes), true).value
	switch d.r.IntN(12) {
	case 0:
		o = strings.ToUpper(o)
	case 1:
		o = "sqlite_autoindex_" + o + d.pick("_1", "_2")
	case 2:
		o = d.pick("nosuch", "", "names", "names", "sqlite_master", "s4ql_cache", "sqlite_autoindex_names_1")
	}
	if d.r.IntN(2) == 0 {
		return d.param(o)
	}
	return "'" + strings.ReplaceAll(o, "'", "''") + "'"
}

// where draws one to three conditions on the columns of the table called ref, or without its name for "".
func (d schemaDraw) where(ref string) string {
	if ref != "" {
		ref += "."
	}
	var terms []string
	for range []int{1, 1, 2, 2, 3}[d.r.IntN(5)] {
		var term string
		switch d.r.IntN(12) {
		case 0, 1, 2:
			term = ref + "type = " + d.pick("'table'", "'table'", "'index'", "'view'", "?")
			if strings.HasSuffix(term, "?") {
				d.param(d.pick("table", "index"))
			}
		case 3, 4, 5:
			term = ref + "name = " + d.value()
		case 6, 7:
			term = ref + "tbl_name = " + d.value()
		case 8:
			term = ref + d.pick("name", "tbl_name") + d.pick(" > ", " <= ", " <> ", " >= ") + d.value()
		case 9:
			term = ref + "name " + d.pick("", "not ") + "like " + d.pick("'s%'", "'sqlite!_%' escape '!'", "'%i%'", "'S_2'")
		case 10:
			term = ref + "name in (" + d.value() + ", " + d.value() + ")"
		case 11:
			term = "(" + ref + "type = 'index' or " + ref + "name = " + d.value() + ")"
		}
		terms = append(terms, term)
	}
	return strings.Join(terms, " and ")
}

// listed draws a select list over the table called ref, or without its name for "".
func (d schemaDraw) listed(ref string) string {
	if ref != "" {
		ref += "."
	}
	return d.pick(ref+"name", ref+"name", ref+"type, "+ref+"name, "+ref+"tbl_name", ref+"tbl_name, "+ref+"NAME", "1", "count(*)", "min("+ref+"name), max("+ref+"tbl_name)", ref+"name || '.' || "+ref+"type as full", "upper("+ref+"name)")
}

// read [SchemaTable] in each form in which an application does.
func (d schemaDraw) read() string {
	from := d.pick("sqlite_master", "sqlite_master", "sqlite_master", "SQLITE_Master", `"sqlite_master"`)
	switch d.r.IntN(22) {
	case 0:
		return "select type, name, tbl_name from " + from
	case 1, 2:
		return "select " + d.listed("") + " from " + from + " where " + d.where("")
	case 3:
		return "select " + d.pick("name", "type, name", "tbl_name, name") + " from " + from + " where " + d.where("") + " order by name" + d.pick("", " desc", " limit 1", " desc limit 2")
	case 4:
		if d.r.IntN(3) == 0 {
			return "select type, name from " + from + " order by " + d.pick("tbl_name", "type", "type desc")
		}
		return "select type, name from " + from + " order by " + d.pick("type, name", "type desc, name", "tbl_name, type desc, name desc") + d.pick("", " limit 3")
	case 5:
		return "select exists (select " + d.pick("1", "*", "name") + " from " + from + " where " + d.where("") + ")"
	case 6:
		return "select tbl_name, count(*) as n from " + from + " where " + d.where("") + " group by tbl_name" + d.pick("", " having count(*) > 1") + " order by " + d.pick("tbl_name", "n desc, tbl_name")
	case 7:
		return "select distinct " + d.pick("tbl_name", "type") + " from " + from + " where " + d.where("") + d.pick("", " order by 1")
	case 8:
		return "select t.name, i.name from " + from + " t " + d.pick("join", "left join") + " " + from + " i on i.tbl_name = t.name and i.type = 'index' where t.type = 'table'" + d.maybe(" and ", func() string { return d.where("t") })
	case 9:
		return "select n.name, m.type from names n " + d.pick("join", "left join") + " " + from + " m on m.name = n.name" + d.pick("", " and m.type = n.kind") + d.pick("", " order by n.name")
	case 10:
		return "select m.name, n.sql from " + from + " m " + d.pick("join", "left join") + " names n on n.name = m." + d.pick("name", "tbl_name") + " where " + d.where("m")
	case 11:
		return "select name, n.sql from names n where " + d.pick("", "not ") + "exists (select 1 from " + from + " m where m.name = n.name" + d.pick("", " and m.type = n.kind") + ")"
	case 12:
		return "select name from names where name " + d.pick("", "not ") + "in (select " + d.pick("name", "tbl_name") + " from " + from + " where " + d.where("") + ")"
	case 13:
		return "select name, (select count(*) from " + from + " i where i.tbl_name = m.name and i.type = 'index') as n from " + from + " m where m.type = 'table'"
	case 14:
		return "select name, sql from names where sql < (select count(*) from " + from + " where " + d.where("") + ")"
	case 15:
		return "with t as (select name, type from " + from + " where " + d.where("") + ") select name from t" + d.pick("", " where type = 'index'", " order by name")
	case 16:
		return "select n from (select name as n from " + from + " where " + d.where("") + ")" + d.pick("", " order by n", " where n > 's'")
	case 17:
		return "select name from " + from + " where " + d.where("") + " union " + d.pick("", "all ") + "select name from names" + d.pick("", " order by name")
	case 18:
		return "with sqlite_master as (select name, sql from names) select sqlite_master.sql, name from sqlite_master" + d.maybe(" where name = ", d.value)
	case 19:
		return "select name as sql, type as rootpage from " + from + d.pick("", " where type = 'index'") + " order by sql" + d.pick("", " desc", ", rootpage")
	case 20:
		return "select name from " + from + " m where " + d.pick("", "not ") + "exists (select 1 from names m where m.name = " + d.value() + " and m.tbl_name " + d.pick("=", "<>") + " m.name)"
	}
	return "select 1 from " + from + " where type = 'table' and name = " + d.value()
}

// misnamed is a read that names a column or a table that is not there.
func (d schemaDraw) misnamed() string {
	return d.pick("select nosuch from sqlite_master", "select name from sqlite_master where nosuch = 1", "select t.name from sqlite_master", "select sqlite_master.name from sqlite_master m",
		"select sqlite_schema.name from sqlite_master m", "select sqlite_master.name from names", "select name from names n join sqlite_master m on m.name = n.name",
		"select x.sql from (select name from sqlite_master) x")
}

// refused gives a read of the schema that s4ql refuses with advice, and puts the call that follows it in the
// queue.
func (d schemaDraw) refused() Call {
	refuse := func(src, why, advice string, then ...string) Call {
		for _, text := range then {
			d.s.queue = append(d.s.queue, Call{Src: text, Supported: true, Query: true, Follows: why})
		}
		return Call{Src: src, Query: !strings.HasPrefix(src, "pragma"), Refusal: why, Advice: advice}
	}
	t, i := *d.object(d.s.tables, true), *d.object(d.s.indexes, true)
	text := func(o schemaObject) string { return "'" + strings.ReplaceAll(o.value, "'", "''") + "'" }
	where := " where type = 'table' and name = " + text(t)
	if d.r.IntN(3) == 0 {
		// A PRAGMA finds them in any case of their letters.
		t.name, t.value, i.name, i.value = strings.ToUpper(t.name), strings.ToUpper(t.value), strings.ToUpper(i.name), strings.ToUpper(i.value)
	}
	const (
		tables = "SELECT name FROM sqlite_master WHERE type = 'table'"
		noKey  = ", which leaves out the index of a primary key"
	)
	switch d.r.IntN(14) {
	case 0:
		return refuse("select * from sqlite_master"+where, "the columns that are kept", "write type, name, tbl_name in its place", "select type, name, tbl_name from sqlite_master"+where)
	case 1:
		return refuse("select m.* from names n join sqlite_master m on m.name = n.name", "the columns that are kept, with their table", "write m.type, m.name, m.tbl_name in its place", "select m.type, m.name, m.tbl_name from names n join sqlite_master m on m.name = n.name")
	case 2:
		return refuse("select "+d.pick("sql", "name, sql", "m.sql")+" from sqlite_master m"+where, "no text of a statement", "column sql of sqlite_master; the text of a statement is not kept")
	case 3:
		return refuse("select name from sqlite_master where "+d.pick("rootpage > 2", "rowid = 1"), "no number of a row", " of sqlite_master; ")
	case 4:
		return refuse("select name from names n join sqlite_master m on m.name = n.name where sql > 1", "the table of a column", "write the name of that table before it", "select n.name from names n join sqlite_master m on m.name = n.name where n.sql > 1")
	case 5:
		return refuse("select name from "+d.pick("sqlite_schema", "SQLITE_schema")+where, "the one name of the table", "sqlite_schema; write sqlite_master", "select name from sqlite_master"+where)
	case 6:
		return refuse("select name from main."+d.pick("sqlite_schema", "sqlite_master")+where, "the name alone", "; write sqlite_master alone", "select name from sqlite_master"+where)
	case 7:
		return refuse("select name from sqlite_temp_master", "no temporary table", "sqlite_temp_master; no table is temporary")
	case 8:
		if d.r.IntN(2) == 0 {
			write := tables + " AND lower(name) = lower(" + text(t) + ")"
			return refuse(d.pick("pragma table_list("+t.name+")", "select name from pragma_table_list("+text(t)+")"), "whether a table exists", "; write "+write, write)
		}
		return refuse(d.pick("pragma table_list", "select name from pragma_table_list"), "the tables", "; write "+tables+", which leaves out the tables of SQLite itself", tables)
	case 9:
		write := "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND lower(name) = lower(" + text(t) + ")"
		return refuse(d.pick("pragma table_info("+t.name+")", "pragma table_xinfo("+text(t)+")", "select name from pragma_table_info("+text(t)+")"), "whether a table exists", "; the columns of a table t are those of the result of SELECT * FROM t WHERE 1 = 0, which gives no row, and its key, NOT NULL, and defaults cannot be read; for whether the table exists, write "+write, write)
	case 10:
		if d.r.IntN(3) == 0 {
			from := "select t.name, i.name from sqlite_master t "
			join := "join sqlite_master i ON i.type = 'index' AND lower(i.tbl_name) = lower(t.name)"
			return refuse(from+"join pragma_index_list(t.name) i where t.type = 'table'", "the indexes of each table", "; "+join+" in its place"+noKey, from+join+" where t.type = 'table'")
		}
		write := "SELECT name FROM sqlite_master WHERE type = 'index' AND lower(tbl_name) = lower(" + text(t) + ")"
		return refuse(d.pick("pragma index_list("+t.name+")", "select name from pragma_index_list("+text(t)+")"), "the indexes of a table", "; write "+write, write)
	case 12:
		return refuse("select name from sqlite_master m where exists (select 1 from names m where m.sql > 1)", "another alias in a subquery", "give that table another alias", "select name from sqlite_master m where exists (select 1 from names n where n.sql > 1)")
	case 13:
		return refuse("select name, 1 as sql from sqlite_master union select name, sql from names order by sql, name", "the position in a compound", "write the position that it has in the list", "select name, 1 as sql from sqlite_master union select name, sql from names order by 2, 1")
	}
	write := "SELECT count(*) FROM sqlite_master WHERE type = 'index' AND lower(name) = lower(" + text(i) + ")"
	return refuse(d.pick("pragma index_info("+i.name+")", "select name from pragma_index_xinfo("+text(i)+")"), "whether an index exists", "; the columns of an index cannot be read; for whether the index exists, write "+write, write)
}

// CountSchema counts with count what a read of [SchemaTable] of the text src reached that gave rows, or not:
// each form in which its select reads the table.
func CountSchema(src string, s stmt.Statement, rows int, count func(kind string)) {
	lower := strings.ToLower(src)
	form := "select"
	sel, isSelect := s.(*stmt.Select)
	switch {
	case !isSelect:
		form = strings.ToLower(strings.TrimPrefix(fmt.Sprintf("%T", s), "*stmt."))
	case strings.HasPrefix(lower, "with sqlite_master"):
		form = "CTE of the name of the table"
	case strings.HasPrefix(lower, "with"):
		form = "CTE"
	case strings.Contains(lower, "union"):
		form = "union"
	case sel.Body != nil:
		form = "subquery in FROM"
	case strings.Contains(lower, " as sql"):
		form = "ORDER BY of an alias that is the name of a column that is not kept"
	case strings.Contains(lower, "from names m where"):
		form = "EXISTS of a table with the alias of the table"
	case strings.HasPrefix(lower, "select exists"):
		form = "EXISTS alone"
	case strings.Contains(lower, "exists ("):
		form = "EXISTS for each row"
	case strings.Contains(lower, " in (select"):
		form = "IN of a subquery"
	case strings.Contains(lower, "(select"):
		form = "scalar subquery"
	case sel.Distinct:
		form = "DISTINCT"
	case len(sel.Joins) > 0 && strings.Contains(lower, "names"):
		form = "join with another table"
	case len(sel.Joins) > 0:
		form = "join with itself"
	case len(sel.GroupBy) > 0:
		form = "GROUP BY"
	case sel.HasAggregate():
		form = "aggregate"
	case sel.OrderBy != nil:
		form = "ORDER BY"
	}
	if isSelect && len(sel.Joins) > 0 && strings.Contains(lower, "left join") {
		form = "left " + form
	}
	if isSelect && rows == 0 {
		form += ", without a row"
	}
	count("read: " + form)
}
