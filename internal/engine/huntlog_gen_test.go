package engine_test

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/coretest"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/sqlite"
	"maragu.dev/s4ql/internal/store/simstore"
)

var hlTypes = []string{"int", "integer", "real", "text", "blob"}

var hlPool = map[string][]string{
	"int":  {"0", "1", "2", "3", "-1", "-2", "9223372036854775807", "-9223372036854775808", "9007199254740993", "255", "256"},
	"real": {"0.0", "-0.0", "1.0", "1.5", "2.0", "-1.0", "1e300", "9007199254740992.0", "4.9e-324", "0.1", "-1.7976931348623157e308", "9223372036854775807.0", "4.0e15", "1e19"},
	"text": {"''", "'a'", "'A'", "'b'", "'\u00e9'", "'e\u0301'", "'a '", "'1'", "'1.0'", "'\U0001F600'", "'it''s'", "'\uffff'", "'null'"},
	"blob": {"x''", "x'00'", "x'61'", "x'6100'", "x'ff'", "x'0000'", "x'31'", "x'fffe'"},
}

type hlCol struct {
	name, typ string
	null, key bool
	dflt      string
}

type hlTable struct {
	name    string
	cols    []hlCol
	key     []string
	uniques [][]string // unique sets beside the key
	rows    int64
}

type hl struct {
	*duo
	r       *rand.Rand
	log     []string
	inTx    bool
	warm    string
	live    string
	names   int
	tally   map[string]int
	refused map[string]int
	at      time.Time
	sim     bool
	old     bool // only what s4ql had before keys of several columns
	odd     bool // odd names
	tight   bool // small integers and unique values
	held    *hlHeld
	queue   []string // statements to run next in the transaction
}

// hlHeld is a read transaction that stays open on a connection of its own.
type hlHeld struct {
	c     *engine.Conn
	src   []string
	wants []string
}

type hlFailure string

func (h *hl) n(n int) int          { return h.r.IntN(n) }
func (h *hl) p(p float64) bool     { return h.r.Float64() < p }
func hlPick[T any](h *hl, s []T) T { return s[h.n(len(s))] }
func (h *hl) fail(f string, a ...any) {
	h.t.Helper()
	if h.sim {
		panic(hlFailure(fmt.Sprintf(f, a...) + "\n--- log:\n" + strings.Join(h.log, "\n")))
	}
	h.t.Fatalf("%v\n--- log:\n%v", fmt.Sprintf(f, a...), strings.Join(h.log, "\n"))
}

func hlBase(typ string) string {
	typ = strings.ToLower(typ)
	if typ == "integer" {
		return "int"
	}
	return typ
}

func (h *hl) literal(typ string) string {
	pool := hlPool[hlBase(typ)]
	if h.tight {
		return pool[h.n(min(6, len(pool)))]
	}
	if h.p(0.01) && hlBase(typ) == "text" {
		return "'" + strings.Repeat("é'' ", 1+h.n(3000)) + "'"
	}
	if h.p(0.01) && hlBase(typ) == "blob" {
		return "x'" + strings.Repeat("ab00", 1+h.n(6000)) + "'"
	}
	if h.p(0.75) {
		return pool[h.n(min(4, len(pool)))]
	}
	return hlPick(h, pool)
}

// tables as SQLite has them.
func (h *hl) tables() []hlTable {
	var ts []hlTable
	a := h.o.run(h.t, "select name from sqlite_schema where type = 'table' order by name")
	for _, q := range a.rows {
		name := unquoted(h.t, q)
		_, cs := h.o.columns(h.t, name)
		t := hlTable{name: id(name)}
		for _, c := range cs {
			t.cols = append(t.cols, hlCol{name: id(c.Name), typ: strings.ToLower(c.Type), null: c.Nullable, key: c.PrimaryKey, dflt: c.Default})
		}
		for _, i := range stmttest.KeyOf(cs) {
			t.key = append(t.key, id(cs[i].Name))
		}
		u := h.o.run(h.t, "select l.name, i.name from pragma_index_list(?) l, pragma_index_info(l.name) i where l.\"unique\" and l.origin <> 'pk' order by l.name, i.seqno", name)
		last := ""
		for _, row := range u.rows {
			ps := strings.SplitN(row, ",", 2)
			if ps[0] != last {
				t.uniques = append(t.uniques, nil)
				last = ps[0]
			}
			t.uniques[len(t.uniques)-1] = append(t.uniques[len(t.uniques)-1], id(unquoted(h.t, ps[1])))
		}
		c := h.o.run(h.t, "select count(*) from "+stmttest.Quote(name))
		t.rows, _ = strconv.ParseInt(c.rows[0], 10, 64)
		ts = append(ts, t)
	}
	return ts
}

var hlPlain = regexp.MustCompile("^[a-zA-Z][a-zA-Z0-9]*$")

// id is the name in SQL.
func id(name string) string {
	if hlPlain.MatchString(name) && !slices.Contains([]string{"select", "order"}, name) {
		return name
	}
	return stmttest.Quote(name)
}

func hlRaw(id string) string {
	if strings.HasPrefix(id, "\"") {
		return strings.ReplaceAll(id[1:len(id)-1], "\"\"", "\"")
	}
	return id
}

func (h *hl) q(name string) string {
	switch h.n(12) {
	case 0:
		return stmttest.Quote(hlRaw(name))
	case 1:
		if hlPlain.MatchString(name) {
			return strings.ToUpper(name)
		}
	}
	return name
}

// cased is the name with another case of its letters, now and then.
func (h *hl) cased(name string) string {
	if h.p(0.2) {
		return strings.ToUpper(name)
	}
	return name
}

func (h *hl) defaultOf(typ string, constant bool) string {
	if constant || h.p(0.6) {
		if h.p(0.1) {
			return "default null"
		}
		l := h.literal(typ)
		if hlBase(typ) == "real" && h.p(0.3) {
			l = hlPick(h, []string{"1", "0", "-3", "9007199254740993", "9223372036854775807", "+1.5", "-0"})
		}
		if h.p(0.2) {
			return "default (" + l + ")"
		}
		return "default " + l
	}
	return "default (" + h.expr(typ, nil, 1) + ")"
}

// expr of the type over columns, without columns if cols is nil.
func (h *hl) expr(typ string, cols []hlCol, depth int) string {
	leaf := func(typ string) string {
		var same []string
		for _, c := range cols {
			if hlBase(c.typ) == hlBase(typ) {
				same = append(same, c.name)
			}
		}
		if len(same) > 0 && h.p(0.6) {
			return hlPick(h, same)
		}
		return h.literal(typ)
	}
	if depth == 0 || h.p(0.3) {
		return leaf(typ)
	}
	sub := func(typ string) string { return h.expr(typ, cols, depth-1) }
	switch h.n(5) {
	case 0:
		return "coalesce(" + sub(typ) + ", " + sub(typ) + ")"
	case 1:
		return "case when " + leaf("int") + " " + hlPick(h, []string{"=", "<", ">", "<>"}) + " " + leaf("int") + " then " + sub(typ) + " else " + sub(typ) + " end"
	case 2:
		return "nullif(" + sub(typ) + ", " + leaf(typ) + ")"
	}
	switch hlBase(typ) {
	case "int":
		return hlPick(h, []func() string{
			func() string { return sub("int") + " + 1" }, func() string { return sub("int") + " - " + leaf("int") }, func() string { return "- " + leaf("int") },
			func() string { return "unixepoch()" }, func() string { return "length(" + leaf("text") + ")" }, func() string { return "octet_length(" + leaf("blob") + ")" },
			func() string { return "abs(" + leaf("int") + ")" }, func() string { return "cast(" + leaf("text") + " as int)" }, func() string { return "cast(" + leaf("real") + " as integer)" },
			func() string { return "max(" + leaf("int") + ", " + leaf("int") + ")" },
		})()
	case "real":
		return hlPick(h, []func() string{
			func() string { return leaf("real") + " * 2.0" }, func() string { return leaf("real") + " + " + leaf("real") }, func() string { return "cast(" + leaf("int") + " as real)" },
			func() string { return "round(" + leaf("real") + ", 1)" }, func() string { return "julianday('now')" }, func() string { return "- " + leaf("real") }, func() string { return "abs(" + leaf("real") + ")" },
			func() string { return leaf("real") + " / 4.0" },
		})()
	case "text":
		return hlPick(h, []func() string{
			func() string { return leaf("text") + " || " + leaf("text") }, func() string { return "lower(" + leaf("text") + ")" }, func() string { return "hex(" + leaf("blob") + ")" },
			func() string { return "current_timestamp" }, func() string { return "strftime('%Y-%m-%dT%H:%M:%fZ')" }, func() string { return "typeof(" + leaf("real") + ")" },
			func() string { return "cast(" + leaf("int") + " as text)" }, func() string { return "cast(" + leaf("real") + " as text)" }, func() string { return "substr(" + leaf("text") + ", 1, 1)" },
			func() string { return "lower(hex(randomblob(2)))" },
		})()
	}
	return hlPick(h, []func() string{func() string { return "randomblob(2)" }, func() string { return "cast(" + leaf("text") + " as blob)" }, func() string { return leaf("blob") }})()
}

func (h *hl) newName(prefix string) string {
	h.names++
	return fmt.Sprint(prefix, h.names)
}

func (h *hl) createTable() string {
	names := []string{"a", "b", "c", "d", "e"}
	if h.p(0.1) {
		names = []string{"select", "é", "x y", "a\"b", "k0"}
		for i := range names {
			names[i] = id(names[i])
		}
	}
	n := 1 + h.n(5)
	if h.old {
		defs := []string{"a " + hlPick(h, hlTypes) + " primary key"}
		for i := 1; i < n; i++ {
			d := names[i] + " " + hlPick(h, hlTypes)
			if h.p(0.4) {
				d += " not null"
			}
			if typ := strings.Fields(d)[len(strings.Fields(names[i]))]; h.p(0.4) {
				d += " " + h.defaultOf(typ, h.p(0.7))
			}
			defs = append(defs, d)
		}
		return "create table " + h.cased(hlPick(h, h.tableNames())) + " (" + strings.Join(defs, ", ") + ") strict, without rowid"
	}
	var cols []hlCol
	var defs []string
	nk := 1 + min(h.n(3), n-1)
	perm := h.r.Perm(n)
	single := nk == 1 && h.p(0.6)
	for i := range n {
		c := hlCol{name: names[i], typ: hlPick(h, hlTypes)}
		if h.tight && h.p(0.8) {
			c.typ = "int"
		}
		c.key = slices.Contains(perm[:nk], i)
		d := c.name + " " + c.typ
		if single && c.key {
			d += " primary key"
		} else if h.p(0.4) {
			d += " not null"
		}
		if h.p(0.4) {
			d += " " + h.defaultOf(c.typ, false)
		}
		if h.p(0.12) && !c.key {
			d += " unique"
		}
		cols = append(cols, c)
		defs = append(defs, d)
	}
	var key []string
	for _, i := range perm[:nk] {
		key = append(key, names[i])
	}
	cons := []string{}
	if !single {
		cons = append(cons, "primary key ("+strings.Join(key, ", ")+")")
	}
	for h.p(0.35) || h.tight && h.p(0.4) {
		p := h.r.Perm(n)[:1+min(h.n(3), n-1)]
		var cs []string
		for _, i := range p {
			cs = append(cs, names[i])
		}
		cons = append(cons, "unique ("+strings.Join(cs, ", ")+")")
	}
	h.r.Shuffle(len(cons), func(i, j int) { cons[i], cons[j] = cons[j], cons[i] })
	return "create table " + h.cased(hlPick(h, h.tableNames())) + " (" + strings.Join(append(defs, cons...), ", ") + ") strict, without rowid"
}

func (h *hl) where(t hlTable) string {
	if h.p(0.2) {
		return ""
	}
	cond := func() string {
		c := hlPick(h, t.cols)
		switch h.n(11) {
		case 9, 10:
			for _, o := range h.tables() {
				if o.name == t.name && h.p(0.7) {
					continue
				}
				for _, oc := range o.cols {
					if hlBase(oc.typ) == hlBase(c.typ) {
						switch h.n(3) {
						case 0:
							return c.name + " not in (select " + oc.name + " from " + o.name + " where " + oc.name + " is not null)"
						case 1:
							return "exists (select 1 from " + o.name + " where " + oc.name + " >= " + h.literal(oc.typ) + ")"
						}
						return c.name + " in (select " + oc.name + " from " + o.name + ")"
					}
				}
			}
		case 0:
			return c.name + " is null"
		case 1:
			return c.name + " is not null"
		case 2:
			return c.name + " in (" + h.literal(c.typ) + ", " + h.literal(c.typ) + ")"
		case 3:
			return c.name + " in (select " + c.name + " from " + t.name + " where " + hlPick(h, t.cols).name + " is not null)"
		case 4:
			return c.name + " = (select max(" + c.name + ") from " + t.name + ")"
		case 5:
			return c.name + " <> " + h.literal(c.typ)
		}
		return c.name + " " + hlPick(h, []string{"=", ">=", "<", ">", "<="}) + " " + h.literal(c.typ)
	}
	w := " where " + cond()
	if h.p(0.3) {
		w += hlPick(h, []string{" and ", " or "}) + cond()
	}
	return w
}

func (h *hl) insert(t hlTable) string {
	cols := t.cols
	list := ""
	if h.p(0.6) {
		var cs []hlCol
		for _, c := range cols {
			if h.p(0.75) || (!c.null && c.dflt == "" && h.p(0.95)) {
				cs = append(cs, c)
			}
		}
		if len(cs) > 0 {
			h.r.Shuffle(len(cs), func(i, j int) { cs[i], cs[j] = cs[j], cs[i] })
			cols = cs
			var ns []string
			for _, c := range cs {
				ns = append(ns, c.name)
			}
			list = " (" + strings.Join(ns, ", ") + ")"
		}
	}
	var rows []string
	for range 1 + h.n(2+h.n(6)) {
		var vs []string
		for _, c := range cols {
			switch {
			case c.null && h.p(0.15):
				vs = append(vs, "null")
			case h.p(0.15):
				vs = append(vs, h.expr(c.typ, nil, 1))
			default:
				vs = append(vs, h.literal(c.typ))
			}
		}
		rows = append(rows, "("+strings.Join(vs, ", ")+")")
	}
	src := "insert into " + h.q(t.name) + list + " values " + strings.Join(rows, ", ")
	if h.p(0.45) {
		switch h.n(5) {
		case 0:
			src += " on conflict do nothing"
		case 1:
			src += " on conflict (" + strings.Join(h.target(t), ", ") + ") do nothing"
		default:
			target := h.target(t)
			var sets []string
			for _, c := range t.cols {
				if slices.Contains(target, c.name) || !h.p(0.5) {
					continue
				}
				e := "excluded." + c.name
				if h.p(0.35) {
					e = h.expr(c.typ, t.cols, 1)
				}
				sets = append(sets, c.name+" = "+e)
			}
			if len(sets) > 0 {
				src += " on conflict (" + strings.Join(target, ", ") + ") do update set " + strings.Join(sets, ", ")
				if h.p(0.2) {
					src += " where " + hlPick(h, t.cols).name + " is not null"
				}
			}
		}
	}
	return src + h.returning(t)
}

func (h *hl) target(t hlTable) []string {
	sets := append([][]string{t.key, t.key}, t.uniques...)
	return hlPick(h, sets)
}

func (h *hl) returning(t hlTable) string {
	switch h.n(6) {
	case 0:
		return " returning *"
	case 1:
		return " returning " + hlPick(h, t.cols).name
	}
	return ""
}

func (h *hl) update(t hlTable) string {
	var sets []string
	for _, i := range h.r.Perm(len(t.cols))[:1+h.n(min(3, len(t.cols)))] {
		c := t.cols[i]
		v := h.literal(c.typ)
		if h.p(0.5) || h.tight && h.p(0.8) {
			sets = append(sets, c.name+" = "+h.shift(c))
			continue
		}
		if c.null && h.p(0.15) {
			v = "null"
		} else if h.p(0.45) {
			v = h.expr(c.typ, t.cols, 1)
		}
		sets = append(sets, c.name+" = "+v)
	}
	return "update " + h.q(t.name) + " set " + strings.Join(sets, ", ") + h.where(t) + h.returning(t)
}

// shift of the values of a column, which often keeps them unique.
func (h *hl) shift(c hlCol) string {
	switch hlBase(c.typ) {
	case "int":
		return fmt.Sprintf(hlPick(h, []string{"%[1]v + 1", "%[1]v - 1", "3 - %[1]v", "1 - %[1]v", "case when %[1]v = 1 then 2 when %[1]v = 2 then 1 else %[1]v end", "coalesce(%[1]v, 0)", "%[1]v"}), c.name)
	case "real":
		return fmt.Sprintf(hlPick(h, []string{"%[1]v + 1.0", "- %[1]v", "1.0 - %[1]v", "%[1]v * 2.0", "case when %[1]v = 0.0 then 1.0 when %[1]v = 1.0 then - 0.0 else %[1]v end"}), c.name)
	case "text":
		return fmt.Sprintf(hlPick(h, []string{"%[1]v || 'a'", "'a' || %[1]v", "case when %[1]v = 'a' then 'A' when %[1]v = 'A' then 'a' else %[1]v end", "nullif(%[1]v, '')", "upper(%[1]v)"}), c.name)
	}
	return fmt.Sprintf(hlPick(h, []string{"case when %[1]v = x'00' then x'61' when %[1]v = x'61' then x'00' else %[1]v end", "nullif(%[1]v, x'')", "%[1]v"}), c.name)
}

// shuffle deletes some rows of a table and writes them again with the values of some columns exchanged,
// so that the commit holds rows that have the unique values that others had.
func (h *hl) shuffle(t hlTable) []string {
	var qs, sets []string
	for _, c := range t.cols {
		qs = append(qs, "quote("+c.name+")")
	}
	moved := make([]bool, len(t.cols))
	for i := range moved {
		moved[i] = h.p(0.6)
	}
	if len(t.uniques) > 0 && h.p(0.6) {
		u := hlPick(h, t.uniques)
		for i, c := range t.cols {
			moved[i] = slices.Contains(u, c.name)
		}
	}
	var rows [][]string
	a := h.o.run(h.t, "select "+strings.Join(qs, " || char(1) || ")+" from "+t.name)
	h.r.Shuffle(len(a.rows), func(i, j int) { a.rows[i], a.rows[j] = a.rows[j], a.rows[i] })
	for _, r := range a.rows[:min(len(a.rows), 2+h.n(6))] {
		rows = append(rows, strings.Split(unquoted(h.t, r), "\x01"))
	}
	if len(rows) < 2 {
		return nil
	}
	at := func(row []string) string {
		var cs []string
		for i, c := range t.cols {
			if c.key {
				cs = append(cs, c.name+" = "+row[i])
			}
		}
		return " where " + strings.Join(cs, " and ")
	}
	turn := 1 + h.n(len(rows)-1)
	var news [][]string
	for i, row := range rows {
		from := rows[(i+turn)%len(rows)]
		n := slices.Clone(row)
		for j := range n {
			if moved[j] {
				n[j] = from[j]
			}
		}
		news = append(news, n)
	}
	var values []string
	for _, n := range news {
		values = append(values, "("+strings.Join(n, ", ")+")")
	}
	// In place where a unique column of integers can step aside.
	if h.p(0.3) {
		for i, c := range t.cols {
			if moved[i] && !c.key && hlBase(c.typ) == "int" {
				src := []string{"update " + t.name + " set " + c.name + " = -1000 - " + c.name}
				for k, n := range news {
					src = append(src, "update "+t.name+" set "+c.name+" = "+n[i]+at(rows[k]))
				}
				return append(src, "update "+t.name+" set "+c.name+" = -1000 - "+c.name+" where "+c.name+" <= -900")
			}
		}
	}
	for _, row := range rows {
		sets = append(sets, "delete from "+t.name+at(row))
	}
	if h.p(0.5) {
		return append(sets, "insert into "+t.name+" values "+strings.Join(values, ", "))
	}
	for _, v := range values {
		sets = append(sets, "insert into "+t.name+" values "+v)
	}
	return sets
}

func (h *hl) statement() string {
	if len(h.queue) > 0 {
		src := h.queue[0]
		h.queue = h.queue[1:]
		return src
	}
	ts := h.tables()
	if h.inTx && len(ts) > 0 && h.p(0.12) {
		if q := h.shuffle(hlPick(h, ts)); len(q) > 0 {
			h.tally["shuffles"]++
			h.queue = q[1:]
			return q[0]
		}
	}
	if len(ts) == 0 || len(ts) < 3 && h.p(0.06) {
		return h.createTable()
	}
	t := hlPick(h, ts)
	if h.tight && t.rows > 1 && h.p(0.5) {
		return h.update(t)
	}
	switch k := h.n(100); {
	case k < 35 || t.rows == 0 && k < 60:
		return h.insert(t)
	case k < 60:
		return h.update(t)
	case k < 70:
		return "delete from " + h.q(t.name) + h.where(t) + h.returning(t)
	case h.old && k < 81:
		return h.insert(t)
	case k < 81:
		typ := hlPick(h, hlTypes)
		s := "alter table " + h.q(t.name) + " add column " + h.newName(hlPick(h, []string{"n", "N", "x"})) + " " + typ
		if h.p(0.3) {
			s += " not null"
		}
		if h.p(0.75) {
			s += " " + h.defaultOf(typ, h.p(0.85))
		}
		return s
	case k < 91:
		var cs []string
		for _, i := range h.r.Perm(len(t.cols))[:1+h.n(min(3, len(t.cols)))] {
			c := t.cols[i].name
			if h.p(0.3) {
				c += " desc"
			}
			cs = append(cs, c)
		}
		u := ""
		if h.p(0.5) && !h.old {
			u = "unique "
		}
		return "create " + u + "index " + h.indexName() + " on " + h.q(t.name) + " (" + strings.Join(cs, ", ") + ")"
	case k < 96:
		a := h.o.run(h.t, "select name from sqlite_schema where type = 'index' and sql is not null order by name")
		if len(a.rows) == 0 {
			return h.insert(t)
		}
		return "drop index " + h.q(id(unquoted(h.t, hlPick(h, a.rows))))
	case k < 98:
		return "drop table " + h.q(t.name)
	}
	return h.createTable()
}

func (h *hl) tableNames() []string {
	if h.odd {
		return []string{"t", id("é t"), id("a\"b)")}
	}
	return []string{"t", "u", "v"}
}

func (h *hl) indexName() string {
	return h.cased(hlPick(h, []string{"i1", "i2", "i3", "i4", "i5", "t", "u", "v", id("ü \"x")}))
}

func hlQuery(src string) bool {
	return strings.HasPrefix(src, "select") || strings.Contains(src, " returning ")
}

// run src on both.
func (h *hl) step(src string) {
	h.at = h.at.Add(time.Duration(1+h.n(5000)) * time.Millisecond)
	h.i.clock.set(h.at)
	h.o.setClock(h.at)
	h.log = append(h.log, src)
	var got answer
	query := hlQuery(src)
	if query {
		got = h.i.queryValues(src, nil)
	} else {
		got = h.i.execValues(src, nil)
	}
	h.judge(src, got, h.i.changes)
}

// judge the answer of the engine to src, and run src on SQLite.
func (h *hl) judge(src string, got answer, engineChanges int64) {
	query := hlQuery(src)
	kind := strings.Join(strings.Fields(src)[:2], " ")
	if strings.HasPrefix(kind, "update") || strings.HasPrefix(kind, "insert") || strings.HasPrefix(kind, "delete") {
		kind = kind[:6]
	}
	switch got.err {
	case "not supported", evaluationError, "1/1: integer overflow":
		h.log[len(h.log)-1] += "   -- refused: " + got.message
		h.refused[kind+": "+hlShape(got.message)]++
		h.tally[kind+" refused"]++
		if engineChanges >= 0 {
			h.o.setChanges(h.t, engineChanges)
		}
		return
	}
	is.Equal(h.t, "", h.o.run(h.t, "savepoint h").err)
	want := h.o.run(h.t, src)
	if !query {
		want.columns, want.rows = "", nil
	}
	changes, _ := h.o.changes(h.t)
	end := func(rollback bool) {
		if rollback {
			is.Equal(h.t, "", h.o.run(h.t, "rollback to h").err)
		}
		is.Equal(h.t, "", h.o.run(h.t, "release h").err)
	}
	if got.err != "" {
		h.log[len(h.log)-1] += "   -- " + got.err
	}
	unique := func(e string) bool { return strings.Contains(e, "UNIQUE constraint failed") }
	switch {
	case got.String() == want.String():
		end(false)
		if got.err == "" {
			h.tally[kind+" ok"]++
		} else {
			h.tally[kind+" error"]++
		}
		if engineChanges >= 0 && changes != engineChanges {
			h.fail("%v: changes %v, SQLite %v", src, engineChanges, changes)
		}
	case kind == "update" && (unique(got.err) && want.err == "" || got.err != "" && want.err != ""):
		// The written order decides.
		end(true)
		h.o.setChanges(h.t, max(0, engineChanges))
		h.tally["update order fails"]++
	case kind == "update" && got.err == "" && unique(want.err):
		end(true)
		h.tally["update order succeeds"]++
		h.byHand(src)
		h.o.setChanges(h.t, max(0, engineChanges))
	default:
		h.fail("%v:\n got %v %q\nwant %v", src, got, got.message, want)
	}
}

func hlShape(m string) string {
	if len(m) > 90 {
		m = m[:90]
	}
	return m
}

// byHand the update whose order SQLite's own fails for: through a copy of the rows.
func (h *hl) byHand(src string) {
	s := src
	if i := strings.LastIndex(s, " returning "); i >= 0 {
		s = s[:i]
	}
	where := ""
	if i := strings.Index(s, " where "); i >= 0 {
		s, where = s[:i], s[i:]
	}
	rest := strings.TrimPrefix(s, "update ")
	name, set, _ := strings.Cut(rest, " set ")
	table := name
	if i := strings.Index(set, " where "); i >= 0 {
		panic(src)
	}
	run := func(q string) {
		if a := h.o.run(h.t, q); a.err != "" {
			h.fail("by hand %q: %v", q, a)
		}
	}
	// A copy without its uniqueness, updated there.
	run("create temp table h_old as select * from main." + table + where)
	_, cs := h.o.columns(h.t, hlRaw(table))
	var ds []string
	for _, c := range cs {
		ds = append(ds, stmttest.Quote(c.Name)+" "+c.Type)
	}
	run("create temp table h_new (" + strings.Join(ds, ", ") + ") strict")
	run("insert into h_new select * from h_old")
	run("update h_new set " + strings.ReplaceAll(set, table+".", "h_new."))
	run("delete from main." + table + where)
	run("insert into main." + table + " select * from h_new")
	run("drop table h_old")
	run("drop table h_new")
}

// raw dump of a cache.
func (h *hl) raw(path string) string {
	c, err := sqlite.OpenExistingVFS(path, "")
	is.NotError(h.t, err)
	defer func() { is.NotError(h.t, c.Close()) }()
	rows := func(q string) []string {
		s, err := c.Prepare(q)
		if err != nil {
			h.fail("%v: %v", q, err)
		}
		defer func() { _ = s.Finalize() }()
		var out []string
		for {
			ok, err := s.Step()
			if err != nil {
				h.fail("%v: %v", q, err)
			}
			if !ok {
				return out
			}
			var vs []string
			for i := range s.ColumnCount() {
				switch s.ColumnType(i) {
				case sqlite.TypeInteger:
					vs = append(vs, fmt.Sprint(s.ColumnInt64(i)))
				case sqlite.TypeFloat:
					vs = append(vs, realText(s.ColumnDouble(i)))
				case sqlite.TypeText:
					vs = append(vs, strconv.Quote(s.ColumnText(i)))
				case sqlite.TypeBlob:
					vs = append(vs, blobText(s.ColumnBlob(i)))
				default:
					vs = append(vs, "null")
				}
			}
			out = append(out, strings.Join(vs, ","))
		}
	}
	if ok := rows("pragma integrity_check"); len(ok) != 1 || ok[0] != `"ok"` {
		h.fail("integrity of %v: %v", path, ok)
	}
	var b strings.Builder
	fmt.Fprintln(&b, rows("select * from s4ql_cache"))
	for _, name := range rows("select name from sqlite_schema where type = 'table' and name not like 's4ql%' order by name") {
		n := unquoted(h.t, name)
		fmt.Fprintln(&b, name, rows("select type, name, sql from sqlite_schema where tbl_name = '"+n+"' order by rowid"))
		fmt.Fprintln(&b, rows("select * from "+stmttest.Quote(n)+" not indexed"))
		for _, ix := range rows("select name from sqlite_schema where type = 'index' and tbl_name = '" + n + "' and sql is not null order by name") {
			fmt.Fprintln(&b, ix, rows("select * from "+stmttest.Quote(n)+" indexed by "+stmttest.Quote(unquoted(h.t, ix))+" order by "+hlOrder(rows("select name, \"desc\" from pragma_index_xinfo('"+unquoted(h.t, ix)+"') where key = 1 order by seqno"))))
		}
	}
	return b.String()
}

func hlOrder(rows []string) string {
	var ts []string
	for _, r := range rows {
		i := strings.LastIndex(r, ",")
		n, _ := strconv.Unquote(r[:i])
		t := stmttest.Quote(n)
		if r[i+1:] == "1" {
			t += " desc"
		}
		ts = append(ts, t)
	}
	return strings.Join(ts, ", ")
}

// four compares the four states.
func (h *hl) four(cold bool) {
	h.t.Helper()
	if h.held != nil {
		h.hold()
	}
	h.log = append(h.log, "-- four")
	want := h.o.state(h.t)
	if got := h.i.state(); got != want {
		h.fail("live differs from SQLite:\n got %v\nwant %v", got, want)
	}
	h.reads("live")
	h.live = h.i.path
	h.i.close()
	live := h.raw(h.live)
	other := func(what string, empty bool, path string) {
		h.i.path = path
		h.i.open(empty, engine.Options{})
		if got := h.i.state(); got != want {
			h.fail("%v differs from SQLite and live:\n got %v\nwant %v", what, got, want)
		}
		h.reads(what)
		p := h.i.path
		h.i.close()
		if got := h.raw(p); got != live {
			h.fail("%v differs from live in the cache:\n got %v\nwant %v", what, got, live)
		}
		if empty && what == "cold" {
			for _, s := range []string{"", "-wal", "-shm"} {
				_ = os.Remove(p + s)
			}
		} else {
			h.warm = p
		}
	}
	other("warm", h.warm == "", h.warm)
	if cold {
		other("cold", true, "")
	}
	if h.p(0.5) {
		// The kept cache goes on as the writer.
		h.live, h.warm = h.warm, h.live
	}
	h.i.path = h.live
	h.i.open(false, engine.Options{})
	h.tally["four"]++
}

// reads of each table on the engine by several conditions.
func (h *hl) reads(what string) {
	for _, t := range h.tables() {
		for range 2 {
			src := "select * from " + t.name + h.where(t)
			got, want := h.i.queryValues(src, nil), h.o.run(h.t, src)
			if got.err == "not supported" {
				h.refused["read: "+hlShape(got.message)]++
				continue
			}
			h.tally["reads"]++
			if got.String() != want.String() {
				h.fail("%v: %v:\n got %v %q\nwant %v", what, src, got, got.message, want)
			}
		}
	}
}

// hold a read transaction, or check and end the one that is held.
func (h *hl) hold() {
	ctx := h.t.Context()
	read := func(c *engine.Conn, src string) string {
		i := *h.i
		i.c = c
		a := i.queryValues(src, nil)
		return a.String()
	}
	if h.held == nil {
		h.log = append(h.log, "-- hold a read transaction")
		x := &hlHeld{c: h.i.e.Conn()}
		for _, t := range h.tables() {
			x.src = append(x.src, "select * from "+t.name)
			x.wants = append(x.wants, h.o.run(h.t, "select * from "+t.name).String())
		}
		if len(x.src) == 0 {
			return
		}
		is.NotError(h.t, x.c.BeginReadOnly(ctx))
		if got := read(x.c, x.src[0]); got != x.wants[0] {
			h.fail("held at once: %v: %v, want %v", x.src[0], got, x.wants[0])
		}
		h.held = x
		return
	}
	x := h.held
	h.held = nil
	h.log = append(h.log, "-- end the read transaction that is held")
	for i, src := range x.src {
		if got := read(x.c, src); got != x.wants[i] {
			h.fail("held: %v: %v, want %v", src, got, x.wants[i])
		}
		h.tally["held reads"]++
	}
	is.NotError(h.t, x.c.Rollback(ctx))
	if !h.inTx {
		// The same connection reads the state of now.
		for _, t := range h.tables() {
			src := "select * from " + t.name + h.where(t)
			if got, want := read(x.c, src), h.o.run(h.t, src).String(); got != want && got != "not supported" {
				h.fail("after held: %v: %v, want %v", src, got, want)
			}
		}
	}
	is.NotError(h.t, x.c.Close(ctx))
}

func (h *hl) sequence(steps int) {
	for range steps {
		if h.p(0.08) && (h.held != nil || !h.inTx) {
			h.hold()
		}
		switch {
		case h.inTx && (len(h.queue) == 0 && h.p(0.12) || h.p(0.01)):
			h.queue = nil
			commit := h.p(0.7)
			h.log = append(h.log, map[bool]string{true: "commit", false: "rollback"}[commit])
			h.end(commit)
			h.inTx = false
			if h.p(0.4) {
				h.four(h.p(0.5))
			}
		case !h.inTx && h.p(0.15):
			h.log = append(h.log, "begin")
			h.begin()
			h.inTx = true
		case !h.inTx && h.p(0.06):
			h.four(h.p(0.5))
		default:
			h.step(h.statement())
			if h.inTx && h.p(0.1) {
				h.reads("in the transaction")
			}
		}
	}
	if h.inTx {
		h.log = append(h.log, "commit")
		h.end(true)
		h.inTx = false
	}
	h.four(true)
}

func hlEnv(name string, dflt int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return dflt
}

func TestHuntLogGen(t *testing.T) {
	tally, refused := map[string]int{}, map[string]int{}
	from, n, steps := hlEnv("HL_SEED", 1), hlEnv("HL_N", 20), hlEnv("HL_STEPS", 60)
	failed := 0
	for seed := from; seed < from+n && failed < 5; seed++ {
		if !t.Run(fmt.Sprint(seed), func(t *testing.T) {
			h := &hl{duo: newDuo(t, 0), r: rand.New(rand.NewPCG(uint64(seed), 7)), tally: tally, refused: refused, at: standing, odd: seed%5 == 0, tight: seed%3 == 0}
			h.i.seed = uint64(seed)
			h.sequence(steps)
		}) {
			failed++
		}
	}
	hlReport(t, tally, refused)
	_ = filepath.Join
}

func hlReport(t *testing.T, tally, refused map[string]int) {
	var ks []string
	for k, v := range tally {
		ks = append(ks, fmt.Sprint(k, ": ", v))
	}
	sort.Strings(ks)
	t.Log(strings.Join(ks, "\n"))
	ks = nil
	for k, v := range refused {
		ks = append(ks, fmt.Sprintf("%6d %v", v, k))
	}
	sort.Sort(sort.Reverse(sort.StringSlice(ks)))
	t.Log("refused:\n" + strings.Join(ks[:min(40, len(ks))], "\n"))
}

func hlFinish(h *hl) {
	if h.held != nil {
		h.hold()
	}
	if h.inTx {
		h.log = append(h.log, "commit")
		h.end(true)
		h.inTx = false
	}
}

// TestHLOldWrite writes files of statements for an older version.
func TestHLOldWrite(t *testing.T) {
	out := os.Getenv("HL_IN")
	for seed := 1; seed <= hlEnv("HL_N", 20); seed++ {
		h := &hl{duo: newDuo(t, 0), r: rand.New(rand.NewPCG(uint64(seed), 77)), tally: map[string]int{}, refused: map[string]int{}, at: standing, old: true, tight: seed%2 == 0, odd: seed%5 == 0}
		for range hlEnv("HL_STEPS", 60) {
			switch {
			case h.inTx && h.p(0.15):
				c := h.p(0.7)
				h.log = append(h.log, map[bool]string{true: "commit", false: "rollback"}[c])
				h.end(c)
				h.inTx = false
			case !h.inTx && h.p(0.15):
				h.log = append(h.log, "begin")
				h.begin()
				h.inTx = true
			default:
				h.step(h.statement())
			}
		}
		hlFinish(h)
		var lines []string
		for _, l := range h.log {
			l, _, _ = strings.Cut(l, "   -- ")
			lines = append(lines, l)
		}
		is.NotError(t, os.WriteFile(filepath.Join(out, fmt.Sprint(seed, ".sql")), []byte(strings.Join(lines, "\n")), 0o644))
	}
}

// TestHLOldRead goes on with the logs of an older version.
func TestHLOldRead(t *testing.T) {
	in := os.Getenv("HL_OUT")
	tally, refused := map[string]int{}, map[string]int{}
	for seed := 1; seed <= hlEnv("HL_N", 20); seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			dump, err := os.ReadFile(filepath.Join(in, fmt.Sprint(seed, ".store")))
			is.NotError(t, err)
			ok, err := os.ReadFile(filepath.Join(in, fmt.Sprint(seed, ".ok")))
			is.NotError(t, err)
			h := &hl{duo: newDuo(t, 0), r: rand.New(rand.NewPCG(uint64(seed), 78)), tally: tally, refused: refused, at: standing, tight: seed%2 == 0, odd: seed%5 == 0}
			h.i.close()
			h.i.store = simstore.New(h.i.host, simstore.Options{})
			c := h.i.store.Client("loader", nil)
			n := 0
			for _, l := range strings.Split(strings.TrimSpace(string(dump)), "\n") {
				k, v, _ := strings.Cut(l, " ")
				b, err := hex.DecodeString(v)
				is.NotError(t, err)
				_, err = c.Create(t.Context(), k, bytes.NewReader(b), nil)
				is.NotError(t, err)
				n++
			}
			h.log = strings.Split(string(ok), "\n")
			for _, src := range h.log {
				if src != "" {
					if a := h.o.run(t, src); a.err != "" {
						h.fail("%v: %v", src, a)
					}
				}
			}
			if want := os.Getenv("HL_REFUSED"); want != "" {
				d, err := core.Open(t.Context(), h.i.host, h.i.store.Client("probe", nil), filepath.Join(t.TempDir(), "probe.db"), "db", coretest.SyncOff(core.Options{BusyTimeout: time.Minute, Lease: time.Hour}))
				is.NotError(t, err)
				err = d.Wait(t.Context())
				_ = d.Close(t.Context())
				if err != nil && strings.Contains(err.Error(), want) {
					tally["old log refused"]++
					return
				}
			}
			h.i.open(true, engine.Options{})
			// changes() is of the connection, which is new.
			h.o.setChanges(t, 0)
			h.four(true)
			tally["old log read"]++
			tally["objects"] += n
			h.log = append(h.log, "-- the new version goes on")
			h.sequence(hlEnv("HL_STEPS", 40))
		})
	}
	hlReport(t, tally, refused)
}
