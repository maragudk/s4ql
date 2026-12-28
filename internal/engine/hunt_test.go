package engine_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
)

// huntStep is a statement of a case of [TestHunt], with its arguments, or begin, commit, or rollback.
type huntStep struct {
	src  string
	args []any
	// ordered is set where ORDER BY orders every row, so that the rows are compared in their order.
	ordered bool
	// refused is the start of the message with which the engine refuses the statement, after "s4ql:
	// not supported: ", or "".
	refused string
}

// huntCase is a series of statements in which several features meet, run on tables of its own.
type huntCase struct {
	name  string
	limit int
	steps []huntStep
	// finding is the number of the fault that the last step shows, as
	// docs/research/cross-feature-hunt-2026-12-24.md counts them, or 0. The step then must differ from
	// SQLite, so that the case fails once the fault is fixed and its number is taken away.
	finding int
}

// huntTables are the tables of most cases: with NULL in the columns of every type, keys that no other
// table has, equal values, and an index for each join.
var huntTables = []huntStep{
	{src: "create table u (id int primary key, team int, name text, score real, tag blob, boss int) strict, without rowid"},
	{src: "create table p (id int primary key, owner int, title text, views int not null default 0, rate real, body blob) strict, without rowid"},
	{src: "create table t (post int, tag text, n int, id text primary key) strict, without rowid"},
	{src: "create table e (id int primary key, x int, s text) strict, without rowid"},
	{src: "create index p_owner on p (owner, views desc)"},
	{src: "create index t_post on t (post)"},
	{src: "create index t_tag on t (tag, n)"},
	{src: "create index u_boss on u (boss)"},
	{src: "insert into u values (1, 1, 'ann', 1.5, x'00', null), (2, 1, 'Bob', null, null, 1), (3, 2, '', -0.0, x'', 1), " +
		"(4, null, null, 0.0, x'ff00', 2), (5, 2, 'ann', 1e300, x'00', 9)"},
	{src: "insert into p values (10, 1, 'a', 5, 0.5, null), (11, 1, 'b', 5, null, x'01'), (12, 2, 'a', 0, -0.0, x'01'), " +
		"(13, null, null, 7, 0.0, x''), (14, 7, '', -3, 2.0, null), (15, 3, 'B', 5, 0.5, x'01')"},
	{src: "insert into t values (10, 'x', 1, 'a1'), (10, 'y', null, 'a2'), (11, 'x', 2, 'a3'), (12, null, 3, 'a4'), " +
		"(null, 'x', 1, 'a5'), (99, 'z', 0, 'a6'), (15, 'y', 1, 'a7')"},
}

// after the tables of the hunt, the steps.
func hunted(steps ...huntStep) []huntStep {
	return append(slices.Clone(huntTables), steps...)
}

// huntTakeJob locks the next job of a queue for 30 seconds.
const huntTakeJob = "update jobs set received = received + 1, locked = unixepoch() + 30 where id = (select id from jobs where queue = 'mail' and run_after <= unixepoch() " +
	"and (locked is null or locked < unixepoch()) order by run_after, id limit 1) returning id, received, locked - unixepoch() as left_s"

// huntQuery reports whether src gives rows.
func huntQuery(src string) bool {
	return strings.HasPrefix(src, "select") || strings.HasPrefix(src, "with") || strings.Contains(src, " returning ")
}

// hunt runs the step on both and says how they differ, or gives "". inTx is whether a transaction is
// open, in which the tables are not compared, since they are read outside it.
func (d *duo) hunt(s huntStep, inTx bool) string {
	d.t.Helper()
	query := huntQuery(s.src)
	runs := 1
	if strings.HasPrefix(s.src, "select") || strings.HasPrefix(s.src, "with") {
		runs = 4 // in several directions
	}
	engineRuns := func() answer {
		if query {
			return d.i.queryValues(s.src, values(s.args))
		}
		return d.i.execValues(s.src, values(s.args))
	}
	if s.refused != "" {
		got := engineRuns()
		if got.err != "not supported" || !strings.HasPrefix(got.message, "s4ql: not supported: "+s.refused) {
			return fmt.Sprintf("the engine gives %v %q", got, got.message)
		}
		return ""
	}
	want := d.o.run(d.t, s.src, oracleArgs(s.args)...)
	if !query {
		want.columns, want.rows = "", nil
	}
	for seed := range runs {
		d.i.e.SetSeed(uint64(seed + 1))
		got := engineRuns()
		if got.String() != want.String() {
			return fmt.Sprintf("the engine gives %v %q, and SQLite %v", got, got.message, want)
		}
		if s.ordered && !slices.Equal(got.rows, want.rows) {
			return fmt.Sprintf("the engine gives the rows in the order %v, and SQLite in %v", got.rows, want.rows)
		}
	}
	if runs > 1 {
		return ""
	}
	if changes, _ := d.o.changes(d.t); changes != d.i.changes {
		return fmt.Sprintf("the count of changes is %v, and that of SQLite %v", d.i.changes, changes)
	}
	if inTx {
		return ""
	}
	return d.huntState()
}

// huntState says how the tables of both differ, or gives "".
func (d *duo) huntState() string {
	d.t.Helper()
	if got, want := d.i.state(), d.o.state(d.t); got != want {
		return fmt.Sprintf("the engine holds\n%v\nand SQLite\n%v", got, want)
	}
	return ""
}

func TestHunt(t *testing.T) {
	cases := []huntCase{
		{name: "groups over a left join of three tables with an or in on, count distinct, a case in having, and an aggregate that orders under a limit", steps: hunted(
			huntStep{ordered: true, src: "select u.team, count(distinct p.title), count(*), sum(p.views) from u left join p on p.owner = u.id and (p.views > 1 or p.title is null) " +
				"left join t on t.post = p.id group by u.team having case when count(*) > 1 then 1 else 0 end = 1 order by count(*) desc, u.team limit 2"},
			huntStep{ordered: true, src: "select u.team, count(distinct t.tag) as c from u left join p on p.owner = u.id left join t on t.post = p.id and (t.n = 1 or t.tag = 'y') group by u.team order by c desc, u.team"},
			huntStep{src: "select nullif(u.team, p.views), sum(coalesce(t.n, 0)), avg(p.rate order by p.id, t.id, u.id), min(t.tag), max(u.name) from u left join p on p.owner = u.id left join t on t.post = p.id group by nullif(u.team, p.views)"},
		)},
		{name: "distinct over a left join of three tables with expressions of the side of NULLs", steps: hunted(
			huntStep{src: "select distinct coalesce(p.title, u.name, 'none'), t.tag from u left join p on p.owner = u.id left join t on t.post = p.id"},
			huntStep{ordered: true, src: "select distinct coalesce(t.n, p.views), iif(t.tag is null, u.team, null) from u left join p on p.owner = u.id left join t on t.post = p.id " +
				"order by coalesce(t.n, p.views), iif(t.tag is null, u.team, null)"},
		)},
		{name: "one table three times, with its unmatched rows", steps: hunted(
			huntStep{ordered: true, src: "select a.id, b.id, c.id from u a left join u b on b.id = a.boss left join u c on c.id = b.boss where c.id is null order by a.id"},
			huntStep{src: "select b.*, a.id from u a left join u b on b.id = a.boss"},
			huntStep{ordered: true, src: "select a.id, count(b.id), count(distinct b.team) from u a left join u b on b.boss = a.id group by a.id having count(b.id) = 0 or count(distinct b.team) > 1 order by a.id"},
			huntStep{src: "select count(*) from u a left join u b on b.boss = a.id and (b.team = a.team or b.team is null)"},
		)},
		{name: "NULL in the list of in, beside or, and as a result", steps: hunted(
			huntStep{src: "select u.id, u.team in (1, null), u.team not in (1, null), u.name in ('ann', '', null) from u"},
			huntStep{src: "select u.id from u where team not in (1, null) or name in (null, 'ann') and team is not null"},
			huntStep{src: "select u.id from u where (team = 1 or team is null) and (name = 'ann' or name is null or score = 0.0)"},
			huntStep{src: "select case null when null then 'x' else 'y' end, nullif(null, 1), nullif(1, null), ? in (null), coalesce(null, ?)", args: []any{int64(1), nil}},
		)},
		{name: "aggregates over an empty table, with a function around them and having", steps: hunted(
			huntStep{src: "select count(distinct x), sum(x), min(s), coalesce(max(x), -1), ifnull(sum(x), 0) + count(*) from e"},
			huntStep{src: "select coalesce(max(x), -1) from e having count(*) > 0"},
			huntStep{src: "select x, count(*) from e group by x"},
			huntStep{src: "select max(id), 'x', ?, 1 + 1, exists (select * from u) from e", args: []any{int64(5)}},
		)},
		{name: "a subquery over the table of the statement, beside or", steps: hunted(
			huntStep{src: "select count(*) from p where owner = (select id from u where name = 'Bob') or views = (select min(views) from p)"},
			huntStep{src: "update u set name = name || '!' where name = (select max(name) from u) or name = (select min(name) from u) returning name, id"},
			huntStep{src: "delete from t where n = (select max(n) from t) or tag = (select tag from t order by id desc limit 1) returning id, n + 0.5"},
		)},
		{name: "an update that moves keys through each other", steps: hunted(
			huntStep{src: "update u set id = id + 1"},
			huntStep{src: "update u set id = id - 1"},
			huntStep{src: "update u set id = -id where id > 0 or id = 0 returning id, team"},
			huntStep{src: "update u set id = case when id = 0 then 100 else id end, team = id returning *"},
			huntStep{src: "update u set id = 1 where id in (-1, -2)"},
		)},
		{name: "an upsert of several rows that meet each other, with a case over excluded and expressions in returning", steps: hunted(
			huntStep{src: "insert into t (id, post, tag, n) values ('b' || lower(hex(x'0A')), 10 + 1, nullif('x', 'y'), coalesce(null, 3)), ('a1', 10, 'q', null), ('b0a', 1, 'r', 9) on conflict (id) " +
				"do update set n = case when excluded.n is null then coalesce(n, 0) + 1 else excluded.n end, tag = excluded.tag || coalesce(tag, '-') where n < 4 " +
				"returning id, n * 2 as d, tag || '!', case when n > 1 then 'big' else 'small' end"},
			huntStep{src: "insert into p (id) values (1), (2), (1) on conflict (id) do update set views = views + 1 where excluded.views = views returning *, views + 1"},
			huntStep{src: "insert into p (id, views) values (1, 2), (3, 1), (3, null) on conflict (id) do nothing"},
			huntStep{src: "insert into p (id) values (1), (3) on conflict (id) do update set views = null"},
		)},
		{name: "integers and reals that one count distinct meets", steps: []huntStep{
			{src: "create table m (id int primary key, i int, k real) strict, without rowid"},
			{src: "insert into m values (1, 3, null), (2, null, 3.0), (3, 9007199254740993, null), (4, null, 9007199254740992.0), (5, 9223372036854775807, null), " +
				"(6, null, 9223372036854775807.0), (7, 0, null), (8, null, -0.0), (9, null, 0.5), (10, 9007199254740992, null)"},
			{src: "select count(distinct coalesce(i, k)) from m"},
			{src: "select count(distinct coalesce(i, k)) from m where id in (3, 4, 10)"},
			{src: "select count(distinct coalesce(i, k)) from m where id = 5 or id = 6"},
			{src: "select sum(coalesce(i, k) order by id), avg(coalesce(i, k) order by id desc) from m where id in (1, 2, 9)"},
			{src: "select sum(iif(id = 1, 1, 0.5) order by id), sum(iif(id = 100, 0.5, 1) order by id desc) from m"},
			{src: "select coalesce(i, k) + 1, coalesce(i, k) / 2, coalesce(i, k) * 1.0, -coalesce(i, k) from m where id < 5"},
		}},
		{name: "zeros of both signs, and reals at the ends", steps: []huntStep{
			{src: "create table r (k real primary key, i int) strict, without rowid"},
			{src: "create index r_i on r (i desc, k)"},
			{src: "insert into r values (0.0, 9223372036854775807), (1e308, -9223372036854775808), (-1e308, 0), (5e-324, -1), (0.1, 1), (-0.1, null)"},
			{src: "insert into r values (- 0.0, 1), (3.0, 3) on conflict (k) do update set i = excluded.i returning k, i"},
			{src: "select k from r where k in (-0.0, ?) or k = -0.0", args: []any{0.1}},
			{src: "select k, k = -0.0, -k, k * 0.0, k * -1, 0.0 - k from r"},
			{src: "select k from r where i < -9223372036854775807 or i > 0"},
			{src: "select count(distinct k * 0.0), count(*) from r group by i > 0"},
			{src: "select k, i from r order by i desc, k limit 3", ordered: true},
		}},
		{name: "names of keywords and functions, and aliases that take the names of columns", steps: []huntStep{
			{src: `create table "order" (id int primary key, "select" int, "count" text, lower text, "date" int, key int, "a b" real) strict, without rowid`},
			{src: `insert into "order" values (1, 2, 'x', 'Y', 5, 3, 1.5), (2, null, 'x', null, 5, 3, null), (3, 2, null, 'y', 6, 1, 0.5)`},
			{src: `select "select", count("count"), count(distinct lower), max(lower), "count" from "order" group by "select", "count"`},
			{src: `select lower(lower), lower, "date", date('now'), date, "a b" from "order"`},
			{src: `select id as "select", "select" as id from "order" order by "select", id`, ordered: true},
			{src: `select id as "select", "select" as id from "order" order by "order"."select", "order".id`, ordered: true},
			{src: `select id as "date", max("date") as id from "order" group by id order by id desc, "date"`, ordered: true},
			{src: `select count(*) as "date", "date" from "order" group by "date" order by "date" desc`},
			{src: `select -id as id from "order" order by id, "order".id limit 2`, ordered: true},
			{src: `select a.id as "select", b."select" as id from "order" a join "order" b on b.id = a."select" order by "select"`},
		}},
		{name: "names that two tables have, in every clause", steps: hunted(
			huntStep{src: "select id from u a join u b on b.id = a.boss"},
			huntStep{src: "select a.id from u a join u b on b.id = a.boss where name = 'ann'"},
			huntStep{src: "select a.id from u a join u b on b.id = a.boss order by name"},
			huntStep{src: "select a.id from u a join u b on b.id = boss"},
			huntStep{src: "select a.id from u a join u A on a.id = A.boss"},
			huntStep{src: "select u.id from u a"},
			huntStep{src: "select title, name from u join p on owner = u.id where views > 1 or team = 2"},
		)},
		{name: "one clock for a statement, its defaults, excluded, and returning", steps: []huntStep{
			{src: "create table c (k int primary key, n int default (1 + 2 * 3), at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ')), d text default current_date, e int default (unixepoch())) strict, without rowid"},
			{src: "insert into c (k) values (1), (2) returning *"},
			{src: "insert into c (k, n) values (1, 5), (3, 6) on conflict (k) do update set n = excluded.n + excluded.e - e, d = excluded.d || current_date where e <= excluded.e returning k, n, d = current_date, e = unixepoch()"},
			{src: "select d, count(*), max(unixepoch() - e), min(e) = unixepoch() from c group by d having max(e) <= unixepoch() order by d", ordered: true},
			{src: "select a.k, b.k, current_timestamp from c a left join c b on b.k = a.k and b.d = current_date where b.k is null or a.e = unixepoch()"},
			{src: "delete from c where e <= unixepoch() and at >= current_date returning k, unixepoch() - e, julianday('now') > 2461000.5"},
		}},
		{name: "a text too long for the limit in an operand, a side, or a branch that no row reaches", limit: 1000, steps: []huntStep{
			{src: "create table l (k int primary key, s text, n int) strict, without rowid"},
			{src: "insert into l values (1, ?, 1), (2, 'a', 2)", args: []any{strings.Repeat("x", 600)}},
			{src: "select k, case when k = 2 then s || s else 'no' end, coalesce(s, s || s) from l where k > 1 or n = 1 order by k desc", ordered: true},
			{src: "select a.k, b.k from l a left join l b on b.k = a.k and b.n = 2 and b.s || b.s = 'aa'"},
			{src: "select a.k, b.k from l a left join l b on b.k = a.k and b.s || b.s = 'aa' and b.n = 2"},
			{src: "select n, max(s) || max(s) from l group by n having max(s) = 'a'"},
			{src: "select n, max(s) || max(s) from l group by n"},
			{src: "insert into l values (3, 'q', 1), (1, 'z', 1) on conflict (k) do update set s = s || s"},
			{src: "insert into l values (3, 'q', 1), (1, 'z', 1) on conflict (k) do update set s = s || excluded.s returning hex(s)"},
			{src: "insert into l values (3, 'q', 1), (1, 'z', 1) on conflict (k) do update set s = s || excluded.s returning k"},
			{src: "update l set s = s || s where k = 2 or n = 1"},
			{src: "delete from l where k > 0 returning case when k = 1 then 'x' else s end"},
		}},
		{name: "refusals where NULL decides", steps: hunted(
			huntStep{src: "select id from u where not (team = 1 and name in ('ann', null) or score is null)", refused: "NOT operator"},
			huntStep{src: "select u.id, p.id from u left join p on p.owner = u.id and not exists (select * from t where n = 9)"},
			huntStep{src: "select id, case when team = 1 or name = 'ann' then 'x' else 'y' end from u", refused: "OR in a condition of CASE or iif"},
			huntStep{src: "select id, coalesce(team = 1, 0) from u", refused: "condition as a value of CASE or a function"},
			huntStep{src: "select u.id, p.id from p right join u on p.owner = u.id where p.title is null or p.views > 1", refused: "RIGHT join"},
			huntStep{src: "select u.id, p.id, t.id from u join (p left join t on t.post = p.id) on p.owner = u.id", refused: "join in parentheses"},
			huntStep{src: "select id from p where views = (select distinct views from p order by rate desc limit 1)", refused: "ORDER BY outside the list of SELECT DISTINCT"},
		)},
		{name: "tables whose aliases are the names of each other and of columns", steps: []huntStep{
			{src: "create table t (k int primary key, n int, s text) strict, without rowid"},
			{src: "create table u (k int primary key, n int, t int, u text) strict, without rowid"},
			{src: "create index u_n on u (n, k desc)"},
			{src: "insert into t values (1, 5, 'a'), (2, 0, 'b'), (3, null, 'a'), (4, 5, null)"},
			{src: "insert into u values (1, 2, 3, 't'), (2, null, 1, 'u'), (3, 1, null, 'n'), (5, 4, 4, null)"},
			{src: "select t.n, u.n from t as u join u as t on t.k = u.n"},
			{src: "select t.t, u.u, t.u from u as t join u on u.k = t.t"},
			{src: "select k.k, n.k from t as k join u as n on n.k = k.k"},
			{src: "select k.k, k.n as k from t as k order by k, k.k", ordered: true},
			{src: "select a.n as k, b.k as n from t a join u b on b.k = a.k order by a.k desc, n", ordered: true},
			{src: "select n as k, count(*) as n from t group by n order by n desc, k", ordered: true},
			{src: "select distinct n as s, s as n from t order by n, s", ordered: true},
		}},
		{name: "a queue that takes its next job by a subquery, and gives it up after a time", steps: []huntStep{
			{src: "create table jobs (id int primary key, queue text not null, run_after int not null default (unixepoch()), received int not null default 0, locked int) strict, without rowid"},
			{src: "create index jobs_queue on jobs (queue, run_after, id)"},
			{src: "insert into jobs (id, queue) values (1, 'mail'), (2, 'mail'), (3, 'check')"},
			{src: "insert into jobs (id, queue, run_after) values (4, 'mail', 99999999999) on conflict (id) do nothing"},
			{src: huntTakeJob},
			{src: huntTakeJob},
			{src: huntTakeJob},
			{src: "update jobs set locked = locked - 31 where locked - unixepoch() = 30 returning id, received"},
			{src: huntTakeJob},
			{src: "delete from jobs where received > 1 or id = (select max(id) from jobs where queue = 'mail') returning id, received, run_after > unixepoch()"},
		}},
		{name: "documents of a key of two columns that move past each other, joined on parts of keys", steps: []huntStep{
			{src: "create table m (org text, usr text, role text not null, primary key (org, usr)) strict, without rowid"},
			{src: "create table d (org text, id int, title text, parent int, own text, primary key (org, id)) strict, without rowid"},
			{src: "create table g (org text, doc int, usr text, can text, primary key (usr, org, doc)) strict, without rowid"},
			{src: "create index d_parent on d (org, parent)"},
			{src: "insert into m values ('a', 'u1', 'admin'), ('a', 'u2', 'user'), ('b', 'u1', 'user'), ('b', 'u3', 'admin'), ('c', 'u2', 'user')"},
			{src: "insert into d values ('a', 1, 'root', null, 'u1'), ('a', 2, 'kid', 1, 'u2'), ('a', 3, null, 1, 'u9'), ('b', 1, 'root', null, 'u3'), ('b', 2, 'kid', 1, null), ('c', 7, 'x', 8, 'u2')"},
			{src: "insert into g values ('a', 1, 'u2', 'read'), ('a', 3, 'u2', 'write'), ('b', 1, 'u1', null), ('b', 2, 'u1', 'read'), ('z', 1, 'u1', 'read')"},
			{src: "select d.org, d.id, m.role, g.can from d join m on m.org = d.org and m.usr = 'u1' left join g on g.usr = m.usr and g.org = d.org and g.doc = d.id order by d.org, d.id", ordered: true},
			{src: "select d.org, d.id, count(k.id) as kids, max(k.title) from d left join d k on k.org = d.org and k.parent = d.id group by d.org, d.id having count(k.id) <> 1 order by kids desc, d.org, d.id limit 3", ordered: true},
			{src: "select m.org, m.usr, count(distinct d.id), count(distinct g.doc) from m left join d on d.org = m.org and d.own = m.usr left join g on g.usr = m.usr and g.org = m.org group by m.org, m.usr order by m.usr, m.org", ordered: true},
			{src: "select distinct g.org, m.role from g left join m on m.usr = g.usr and m.org = g.org order by m.role, g.org desc", ordered: true},
			{src: "update d set id = id + 1 where org = 'a' returning id"},
			{src: "update d set id = id - 1, parent = parent - 1 where org = 'a' and id > 1 returning id, parent"},
			{src: "update d set id = id + 10, parent = parent + 10 where org in ('a', 'b') returning *"},
			{src: "update d set org = 'c', id = 7 where org = 'b' and id = 11"},
			{src: "update d set org = 'c', id = id + 0 where org = 'a' and id <> 11"},
			{src: "insert into d (org, id, title) values ('c', 7, 'y'), (lower('D'), 2 - 1, 'n'), ('d', 1, 'm') on conflict (id, org) do update set title = coalesce(title, '') || excluded.title, parent = id returning *"},
			{src: "delete from d where org <> 'zz' and id = (select max(id) from d)"},
			{src: "select org, id from d where org >= 'a' and (org > 'a' or id > 11) order by org, id limit 2", ordered: true},
		}},
		{name: "two columns of one key that trade places, and an index in another order", steps: []huntStep{
			{src: "create table t (n int, a int, s text, b int, primary key (b, a)) strict, without rowid"},
			{src: "create index t_n on t (n desc, b)"},
			{src: "insert into t (a, b, n) values (0, 1, 3), (1, 0, 3), (2, 2, null), (1, 2, 0), (2, 1, 1)"},
			{src: "update t set a = b, b = a returning *"},
			{src: "update t set a = b, b = a where n = 3 returning a, b, a + b"},
			{src: "update t set b = b + 1 where a = 1 or n is null"},
			{src: "update t set b = b - 1 where n > 0 returning b"},
			{src: "update t set b = b - 1, n = b where n > 0 or b = 2 and a in (1, null)"},
			{src: "update t set a = 1"},
			{src: "select b, n from t where a = 2 or n = 3 order by n desc, b, a limit 3", ordered: true},
			{src: "select distinct b from t order by b desc", ordered: true},
			{src: "select b, a, count(*), count(distinct n) from t group by a, b order by b, a desc", ordered: true},
		}},
		{name: "a key of a real and a blob, with zeros of both signs, empty blobs, and prefixes", steps: []huntStep{
			{src: "create table t (r real, b blob, d int, primary key (r, b)) strict, without rowid"},
			{src: "insert into t values (-0.0, x'', 1), (0.0, x'00', 2), (1.0, x'0000', 3), (1e-320, x'', 4)"},
			{src: "insert into t values (0.0, x'', 5)"},
			{src: "insert into t values (0.0, x'', 5) on conflict (b, r) do update set d = excluded.d returning r, d"},
			{src: "select d from t where r = 0.0 and b > x''"},
			{src: "select x.d, y.d from t x left join t y on y.r = x.r and y.b > x.b"},
			{src: "update t set r = -r returning r, hex(b)"},
			{src: "update t set r = r * 0.0 where b = x''"},
			{src: "update t set r = r * 0.0 where d in (2, 3) returning r"},
			{src: "select r, hex(b) from t order by b desc, r limit 3", ordered: true},
			{src: "delete from t where r = -0.0 and b >= x'00' returning d"},
		}},
		{name: "aliases that trade the names of columns, and positions, in groups, having, distinct, and a limit", steps: hunted(
			huntStep{src: "select team as name, name as team, count(*) from u group by team, name order by name, team", ordered: true},
			huntStep{src: "select team as name, name as team, count(*) from u group by 1, 2 order by 2 desc, name limit 3", ordered: true},
			huntStep{src: "select team as name, max(name) as team from u group by team order by team, name", ordered: true},
			huntStep{src: "select u.id as team, boss as id from u order by team desc, 2 limit 2", ordered: true},
			huntStep{src: "select *, 0 - id as id from u order by id", ordered: true},
			huntStep{src: "select *, 0 - id as z from u order by 7, 1 desc limit 2", ordered: true},
			huntStep{src: "select distinct team as id, boss as team from u order by team desc, 1", ordered: true},
			huntStep{src: "select p.title as name, u.name as title, count(t.id) as views from p left join u on u.id = p.owner left join t on t.post = p.id group by 1, u.name order by 3 desc, 1, title limit 4", ordered: true},
			huntStep{src: "select p.*, u.name as views from p left join u on u.id = p.owner order by 7, 4 desc, p.id", ordered: true},
			huntStep{src: "select case when views > ? then ? else ? end as heat, count(distinct coalesce(rate, ?)) as rates from p group by heat having max(id) > ? order by 2 desc, heat", args: []any{int64(4), "hot", "cold", 0.0, int64(10)}, ordered: true},
			huntStep{src: "select n from t where n = (select views from p order by 2 limit 1)"},
			huntStep{src: "select id from u where id < (select max(views) from p group by 2)"},
		)},
		{name: "wrong names, ambiguous names, and positions outside the list, several at once", steps: hunted(
			huntStep{src: "select team, count(*) from u group by 3, 2 order by 4"},
			huntStep{src: "select team, count(*) from u group by 3, 2"},
			huntStep{src: "select team, count(*) as n from u group by n, no1"},
			huntStep{src: "select team, count(*) as n from u group by n, 7"},
			huntStep{src: "select count(*) from u join p on p.owner = u.id group by id"},
			huntStep{src: "select u.name as id, count(*) from u join p on p.owner = u.id group by id"},
			huntStep{src: "select u.name as title from u join p on p.owner = u.id and exists (select no1 from t) where id = 1 order by no2"},
			huntStep{src: "select u.id from u join p on no1 is null left join t on no2 is null where no3 is null"},
			huntStep{src: "select u.id from u join p on no1 is null left join t on no2 is null and t.n = 1 where no3 is null"},
			huntStep{src: "select distinct id from u order by 3, no1"},
			huntStep{src: "update u set team = 1 where id = (select id from p order by 9) returning no1"},
			huntStep{src: "delete from u where no1 = 1 and id = (select id from p order by 9)"},
		)},
		{name: "a column that is grouped by with its table and ordered by an alias of it without", steps: hunted(
			huntStep{src: "select u.name as who, count(*) from u left join p on p.owner = u.id group by who order by 2 desc, who", ordered: true},
			huntStep{src: "select u.name as who, count(*) from u left join p on p.owner = u.id group by name order by 2 desc, who", ordered: true},
		)},
		{name: "like whose escape character is a wildcard, a letter of the pattern, or of several bytes, over texts, blobs, and numbers", steps: []huntStep{
			{src: "create table t (a int, b text, s text, p text, x blob, r real, primary key (b, a)) strict, without rowid"},
			{src: "insert into t values (1, 'x', 'Apple', 'a%', x'4170706c65', 1.0), (2, 'x', '50%', '50!%', x'ff', -0.0), (1, 'y', '', '', x'', 1e16), (3, 'y', null, '%', null, null), (4, 'é', 'a_b', 'a__b', x'c3a9', 1e-5), (15, 'ẞ', 'ÉCLAIR', 'é%', x'e282', 0.30000000000000004)"},
			{src: "select a, b, s like p escape '%', s like p escape '_', s like 'aA%' escape 'a', s like 'éÉ%' escape 'é', x like '_', x like s, s like x from t order by b, a", ordered: true},
			{src: "select a, a like '1%', a like '11%' escape 1, r like '%.0', r like r, r like '1.0e%', r like 0.3, r like '-%' from t order by a, b", ordered: true},
			{src: "select a from t where x like ? or s like ? escape ?", args: []any{[]byte{0xe2, 0x82}, "50%%", []byte("%")}},
			{src: "select a from t where s like ? escape ?", args: []any{"5%", int64(50)}},
			{src: "select a from t where s like null escape 'ab'"},
			{src: "select b, a from t where b like 'X' and (s like '%!%' escape '!' or a like 1) order by a desc, b limit 2", ordered: true},
			{src: "update t set r = r + 1.0 where r like '1.0' or b like 'É' returning r like '2.0', coalesce(r, 0.5) like '2.0', b like 'X'"},
			{src: "insert into t (a, b, r) values (1, 'x', 3.0) on conflict (b, a) do update set s = 'z', r = excluded.r where excluded.r like '3.0' and s not like 'z%' returning s, r like '3.0'"},
			{src: "delete from t where s like '%\\%' escape '\\' or s is null returning a, s like '%'"},
		}},
		{name: "like in or, on, and having, over NULLs, aliases, and three tables", steps: hunted(
			huntStep{src: "select u.id, p.id, t.id from u left join p on p.owner = u.id and (p.title like u.name or p.title not like '_') left join t on t.post = p.id and t.tag like 'X' order by u.id, p.id, t.id", ordered: true},
			huntStep{src: "select u.id, p.id from u left join p on p.owner = u.id and p.title like 'B' where p.id is null or u.name not like '%N%' order by u.id, p.id", ordered: true},
			huntStep{src: "select u.name like p.title as same, count(*), count(distinct t.tag) from u left join p on p.owner = u.id left join t on t.post = p.id group by same order by same", ordered: true},
			huntStep{src: "select team as name, max(name) from u group by team having max(name) like 'B%' or count(*) like '1' order by name", ordered: true},
			huntStep{src: "select distinct name like ? as team, team from u order by team desc, 2 limit 3", args: []any{"a%"}, ordered: true},
			huntStep{src: "select id from u where name like null or null not like name or boss like '1' and name like '%' escape null"},
			huntStep{src: "select id from u where score = 0.0 and score like '-%' or tag like '%' and id in (3, null)"},
			huntStep{src: "select id from u where name like no1 escape no2 and no3 = 1"},
			huntStep{src: "select u.id from u join p on p.owner = u.id and title like no1 where no2 like 'a'"},
			huntStep{src: "select id from u where not (name like 'a%' or team = 2)", refused: "NOT operator"},
			huntStep{src: "select id from u where name like tag is null", refused: "LIKE tested for NULL"},
		)},
		{name: "bodies merged into a select that gives their columns each other's names, with like, or, groups, and hidden terms of the order", steps: hunted(
			huntStep{src: "select a as b, b as a from (select team as a, id as b, boss from u) as x order by b desc, a", ordered: true},
			huntStep{src: "select x + 1 as y, count(*), min(y) from (select team as x, id as y from u) as u group by 1 order by y", ordered: true},
			huntStep{src: "select v, w, count(*) from (select id + 1 as v, id + 1 as w from u) as x group by v, w having w > 2 order by w desc", ordered: true},
			huntStep{src: "select v from (select team + 1 as v, id * 2 as i, id from u) as x order by i desc, id limit 3", ordered: true},
			huntStep{src: "select id, c from (select name like 'a%' as c, id from u) as x where c = 0 or c is null or c like '1'"},
			huntStep{src: "select c, count(*) from (select name like 'a%' as c from u) as x group by c having c in (0, null) or count(*) > 1 order by c", ordered: true},
			huntStep{src: "select v from (select score as v from u) as x where v like '%.0' or v like '-%'"},
			huntStep{src: "select v, e from (select name || '%' as v, name as e, id from u) as x where e like v and v not like e"},
			huntStep{src: "select uid, pid from (select u.id as uid, p.id as pid, t.tag from u left join p on p.owner = u.id and p.title like '%' left join t on t.post = p.id) as x where tag is null or tag like 'x' order by uid, pid", ordered: true},
			huntStep{src: "select ? as a, z from (select ? as z, id from u where id > ?) as x where id < ?", args: []any{int64(9), "y", int64(1), int64(4)}},
			huntStep{src: "with u as (select id as k from p), z as (select nope from u) select k from u where k > 1"},
			huntStep{src: "select nope from (select id from u where id in (select id, owner from p)) as x where also = 1"},
		)},
		{name: "in of a subquery over NULLs, no rows, bodies, groups, and the table that is written", steps: hunted(
			huntStep{src: "select id from u where team in (select owner from p where views = 0) or boss not in (select id from p where id > 99)"},
			huntStep{src: "select id from u where null not in (select id from p where id > 99) and team not in (select owner from p where id <> 13 and owner > 1)"},
			huntStep{src: "select n, team from (select team, count(*) as n from u group by team having count(*) in (select owner from p)) as x where team not in (select owner from p where id = 12) or team is null"},
			huntStep{src: "select id, e, exists (select 1 from p) from (select id, team, exists (select 1 from p where id = 99) as e from u where team in (select team from u where id = 1)) as x where id in (select owner from p where views = 0) and exists (select 1 from t)"},
			huntStep{src: "select team, count(*) from (select id, team from u where id not in (select owner from p where id = 15)) as x where id in (select id from u where id <> 1) group by team having team in (select owner from p) or count(*) in (select n from t where tag = 'y') order by team", ordered: true},
			huntStep{src: "select u.id, p.id from u left join p on p.owner = u.id and p.id not in (select post from t where tag is null) order by u.id, p.id", ordered: true},
			huntStep{src: "update u set team = team + 1 where team in (select team from u where id < 3) returning id, team"},
			huntStep{src: "delete from u where id in (select max(id) from u group by team) and id not in (select boss from u where boss is not null) returning id"},
		)},
		{name: "a value that is not NULL without its row, of a body after a left join", steps: hunted(
			huntStep{src: "with x as (select id, coalesce(title, '-') as title from p) select u.id, x.title from u left join x on x.id = u.id"},
		)},
		{name: "columns added between the statements of a transaction, read by rows older and newer than each, and rolled back", steps: hunted(
			huntStep{src: "begin"},
			huntStep{src: "insert into u values (6, 1, 'new', 3.0, null, 1)"},
			huntStep{src: "update u set name = 'eve' where id = 2"},
			huntStep{src: "alter table u add half real not null default -0.0"},
			huntStep{src: "insert into u (id, half) values (7, 0.5) returning *"},
			huntStep{src: "alter table u add column mark text default 'a%'"},
			huntStep{src: "update u set mark = null, half = 3.0 where id in (select id from u where half = 0.0 and team = 1) returning id, half, mark"},
			huntStep{src: "alter table u add mark int"},
			huntStep{src: "alter table u add must int not null"},
			huntStep{src: "create index u_mark on u (mark desc, half)"},
			huntStep{src: "select half, mark, count(*) from u group by 1, 2 order by 2, 1", ordered: true},
			huntStep{src: "commit"},
			huntStep{src: "begin"},
			huntStep{src: "alter table u add gone int default 5"},
			huntStep{src: "update u set gone = 6, half = 9.0 where id = 1 returning *"},
			huntStep{src: "rollback"},
			huntStep{src: "select gone from u"},
			huntStep{src: "alter table u add gone blob default x'00'"},
			huntStep{src: "select * from u where mark like 'A%' and gone = x'00' order by half desc, id", ordered: true},
			huntStep{src: "select id from u where name like mark or half like '-%' or half like '0.0'"},
			huntStep{src: "insert into u values (1, 1, 'x', 1.0, null, null)"},
			huntStep{src: "insert into u (id, name) values (3, 'three'), (8, 'eight') on conflict (id) do update set half = half + 1.0, mark = excluded.mark, gone = excluded.gone where half <= 0.0 returning *"},
			huntStep{src: "select m, n from (select mark as m, count(*) as n from u group by mark) as x where m in (select mark from u where id = 3) or m is null order by m", ordered: true},
			huntStep{src: "select a.id, b.id from u a left join u b on b.mark = a.mark and b.half = a.half and b.id > a.id order by a.id, b.id", ordered: true},
			huntStep{src: "delete from u where mark = 'a%' and half < 1.0 returning id, gone"},
		)},
		{name: "columns added to a table with a key of several columns, to one without rows, and to one that the transaction emptied", steps: []huntStep{
			{src: "create table t (a int, b text, primary key (b, a)) strict, without rowid"},
			{src: "alter table t add n int not null"},
			{src: "alter table t add w text default (lower(hex(x'ab')) || 'x')"},
			{src: "insert into t (a, b, n) values (1, 'x', 1), (2, 'x', 2)"},
			{src: "alter table t add s text not null default ''"},
			{src: "alter table t add i int default -9223372036854775808"},
			{src: "alter table t add r real default 1e16"},
			{src: "update t set b = b || 'y', a = 3 - a where i < 0 and s = '' returning *"},
			{src: "create index t_i on t (i, r desc, s)"},
			{src: "select r, i, s, w, n, a, b from t where i = -9223372036854775808 and r = 1e16 order by r, b desc, a", ordered: true},
			{src: "begin"},
			{src: "delete from t"},
			{src: "alter table t add z int not null default 4"},
			{src: "insert into t (a, b, n) values (1, 'x', 1) returning *"},
			{src: "commit"},
			{src: "begin"},
			{src: "drop table t"},
			{src: "create table t (k int primary key) strict, without rowid"},
			{src: "insert into t values (1)"},
			{src: "alter table t add v int default 3"},
			{src: "insert into t values (2, null)"},
			{src: "commit"},
			{src: "select * from t"},
		}},
		{name: "unique values that functions compute, with an upsert on each target that moves rows, and joins, bodies, and in over the unique columns", steps: []huntStep{
			{src: "create table t (k int primary key, n int unique, s text, r real, b blob, unique (s, r), unique (b)) strict, without rowid"},
			{src: "insert into t values (1, 1, 'a', 1.0, x'01'), (2, 2, 'a', 2.0, x'02'), (3, null, 'b', -0.0, null), (4, null, 'b', null, null), (5, -5, 'b', null, x'')"},
			{src: "insert into t values (6, 6, 'b', abs(-0.0), null)"},
			{src: "insert into t values (6, length('ab'), null, null, null)"},
			{src: "insert into t values (6, null, trim(' a '), round(1.4), cast('' as blob))"},
			{src: "insert into t values (6, cast('1x' as int), 'a', 1.0, x'01')"},
			{src: "insert into t (k, s, r) values (7, lower('A'), cast('3' as real)), (8, 'a', 3.0), (9, 'a', 3.0) on conflict (r, s) do update set n = k * 10, k = excluded.k, b = cast(excluded.s || 'z' as blob) returning *, typeof(b), length(b)"},
			{src: "insert into t values (100, 1, 'q', 3.0, x'01'), (101, null, 'a', 1.0, null), (102, 102, 'q', 3.0, null) on conflict do nothing returning *"},
			{src: "insert into t (k, n, b) values (103, 102, x'02') on conflict (n) do update set b = excluded.b"},
			{src: "insert into t (k, n, b) values (103, 104, x'02') on conflict (b) do update set k = excluded.k, n = excluded.n where length(s) = 1 returning k, n, hex(b)"},
			{src: "select a.k, b.k, upper(b.s) from t a left join t b on b.s = a.s and b.r = a.r and b.k <> a.k order by 1, 2", ordered: true},
			{src: "with q as (select n as m, count(*) as c from t group by n) select max(m, c), c from q where m in (select n from t where b is not null) or m is null order by 1", ordered: true},
			{src: "update t set r = null, s = 'b' where b > x''"},
			{src: "update t set s = 'b', r = 0.0 returning k"},
		}},
		{name: "an update that collides in the order of its rows, two statements that give the same rows, and commits that exchange unique values", steps: []huntStep{
			{src: "create table t (k int primary key, n int unique, s text, m int not null default 0, unique (m, s)) strict, without rowid"},
			{src: "insert into t values (1, 1, 'a', 0), (2, 2, 'b', 0), (3, 3, 'c', 0), (4, null, 'd', 0)"},
			{src: "update t set n = n + 1"},
			{src: "begin"},
			{src: "update t set n = -1 - (n + 1)"},
			{src: "update t set n = -1 - n where n < 0 returning k, n"},
			{src: "commit"},
			{src: "begin"},
			{src: "update t set n = null, s = 'x' where k = 1"},
			{src: "update t set n = 2, s = 'a' where k = 2"},
			{src: "update t set n = 3, s = 'b' where k = 3"},
			{src: "update t set n = 4, s = 'c' where k = 1 returning *"},
			{src: "commit"},
			{src: "begin"},
			{src: "delete from t where n = 2"},
			{src: "insert into t values (9, 2, 'a', 0)"},
			{src: "update t set k = 2 where k = 3"},
			{src: "update t set k = 3 where k = 9"},
			{src: "alter table t add d int default 7"},
			{src: "create unique index t_d on t (d)"},
			{src: "create unique index t_dn on t (d, n desc)"},
			{src: "update t set d = null where k = 1"},
			{src: "commit"},
			{src: "insert into t (k, n, s) values (10, 3, 'z') on conflict (n, d) do update set s = upper(excluded.s), k = 10 returning *"},
			{src: "drop index sqlite_autoindex_t_1"},
			{src: "select * from t where n > 0 order by n desc, k", ordered: true},
		}},
		{name: "text functions and cast in groups by alias, having, on, in, like, and both kinds of max", steps: hunted(
			huntStep{ordered: true, src: "select upper(substr(title, 1, 1)) as c, max(length(title)), max(max(views), 2), count(distinct cast(rate as text)) from p group by c having max(length(title)) > 0 order by c desc"},
			huntStep{ordered: true, src: "select u.id, coalesce(length(p.title), -1), typeof(p.rate) from u left join p on p.owner = u.id and p.title like '%' || cast(p.views as text) || '%' order by u.id, p.id"},
			huntStep{ordered: true, src: "with q as (select replace(trim(name), 'a', 'é') as n, length(name) as l from u) select n, l, octet_length(n), instr(n, 'é') from q where l in (select length(title) from p) or unicode(n) > 100 order by n, l"},
			huntStep{ordered: true, src: "select typeof(team) as ty, round(avg(cast(id as real) order by id), 1), cast(sum(id) as text) || '!' from u group by 1 order by ty"},
			huntStep{src: "update p set title = substr(title || cast(rate as text), -4), views = max(coalesce(views, 0), cast(title as int)) where typeof(rate) = 'real' returning id, title, views"},
		)},
		{name: "arms that are groups, joins, distinct, and in of a subquery, whose order by takes a name of a later arm, a name with its table, or a position", steps: hunted(
			huntStep{ordered: true, src: "select team, count(*) as c from u group by team having count(*) > 1 union select owner, max(views) from p group by owner order by c desc, 1"},
			huntStep{ordered: true, src: "select u.id, p.title from u left join p on p.owner = u.id union all select n, tag from t where post in (select id from p) order by u.id, tag"},
			huntStep{ordered: true, src: "select team as id, id as team from u union select owner, id from p where title like '%' or title is null order by u.team, 2"},
			huntStep{ordered: true, src: "select distinct upper(name) from u union all select title from p union select tag from t union all select null order by 1 desc limit 4"},
			huntStep{src: "select 1 union all select null union all select 1 union select 1 union all select 1"},
			huntStep{src: "select 1 union all select 'a' union all select x'61' union all select 2.0 union all select null"},
			huntStep{src: "select id from u union select id, team from u order by nosuch"},
			huntStep{src: "select id from u where nosuch = 1 union select id from p where nosuch2 = 1"},
		)},
		{name: "a compound in a body under a group, a second compound, in, and arguments that are numbered across the arms", steps: hunted(
			huntStep{ordered: true, args: []any{1, "q", 0}, src: "with c (v, kind) as (select id, 'u' from u where team = ? union all select owner, ? from p where views > ?) select kind, count(*), sum(v) from c group by kind order by kind"},
			huntStep{ordered: true, src: "with c as (select id from u union select owner from p), d as (select id from c where id > 1 union all select id from c) select id, count(*) from d where id in (select post from t) or id is null group by id order by 2 desc, id"},
			huntStep{ordered: true, args: []any{2}, src: "select * from (select id, name from u order by name desc, id limit ?) as x union all select * from (select id, title from p union select n, tag from t order by 2, 1 limit 3) as y order by 1, 2"},
		)},
		{name: "arms over an added column and a unique column, in a transaction and after it", steps: []huntStep{
			{src: "create table m (id int primary key, a int unique, b text) strict, without rowid"},
			{src: "insert into m values (1, 5, 'x'), (2, null, 'y'), (3, null, 'y'), (4, 1, null)"},
			{src: "begin"},
			{src: "alter table m add c int default 5"},
			{src: "update m set a = c + id where b = 'y'"},
			{ordered: true, src: "select a from m where a >= 5 union select c from m order by 1 desc"},
			{src: "commit"},
			{src: "create unique index m_c on m (c, id)"},
			{ordered: true, src: "select * from m union select * from m order by id"},
			{ordered: true, src: "select c, count(*) from m group by c union all select a, count(*) from m group by a order by 1, 2"},
			{src: "delete from m where id in (select a from m) or a in (select c from m) returning *"},
		}},
		{name: "numbers over a left join, whose partitions are texts in lower case, conditions, and NULL, beside a count, and a limit that they make total", steps: hunted(
			huntStep{ordered: true, src: "select u.id, p.id, row_number() over (partition by lower(u.name), p.views > 0 order by p.rate desc, u.id, p.id) as rn, count(*) over () as n from u left join p on p.owner = u.id order by u.id, p.id"},
			huntStep{ordered: true, src: "select id, lower(title) as l, row_number() over (partition by lower(title) order by views desc, id) as rn from p order by rn desc, l desc limit 4"},
			huntStep{ordered: true, src: "select id, rate, row_number() over (partition by rate order by id desc) as rn from p order by rate, rn limit 5"},
			huntStep{src: "select id, title as owner, row_number() over (partition by owner order by id) as rn from p order by owner, rn limit 5", refused: "LIMIT under an ORDER BY that can tie"},
		)},
		{name: "the latest rows of each group, under a group, in an arm, around a second body with a window, and beside in", steps: hunted(
			huntStep{ordered: true, args: []any{2}, src: "with r as (select p.*, row_number() over (partition by owner order by views desc, id) as rn from p) select rn, count(*), max(title) from r where rn <= ? group by rn having count(*) > 1 order by rn desc"},
			huntStep{ordered: true, src: "with r as (select p.*, row_number() over (partition by owner order by views desc, id) as rn from p) select id, title from r where rn = 1 and id in (select post from t) union all select post, tag from t where n = 1 order by 1, 2"},
			huntStep{ordered: true, src: "with r as (select owner, id, row_number() over (partition by owner order by views, id) as rn, count(*) over () as c from p), q as (select *, row_number() over (order by rn, id desc) as r2 from r where rn > 0) select * from q order by r2 desc, id limit 3"},
			huntStep{ordered: true, src: "select team, c, g, row_number() over (order by c desc, team) as rn from (select team, count(*) as c, count(*) over () as g from u group by team having count(*) > 0) as x order by rn"},
			huntStep{ordered: true, src: "select id, row_number() over (order by id) as rn from (select owner as id from p union select n from t) as x order by rn desc limit 3"},
		)},
		{name: "numbers over an added column named as their alias, and a unique column with several NULL, in a transaction", steps: []huntStep{
			{src: "create table m (id int primary key, a int unique, b text) strict, without rowid"},
			{src: "insert into m values (1, 5, 'x'), (2, null, 'y'), (3, null, 'y'), (4, 1, null)"},
			{src: "begin"},
			{src: "alter table m add rn int default 3"},
			{src: "insert into m values (5, 7, 'x', null)"},
			{ordered: true, src: "select id, row_number() over (partition by rn order by a desc, id) as rn from m order by m.id"},
			{ordered: true, src: "select *, row_number() over (order by a, id) from m where rn = 3 order by id"},
			{src: "commit"},
			{src: "select id, row_number() over (order by a) as x from m", refused: "row_number under an ORDER BY that can tie"},
			{ordered: true, src: "with r as (select m.*, row_number() over (order by id desc) as rn from m) select id, rn from r where rn = 3 order by id"},
		}},
		{name: "one column of a group with its table, without it, by an alias that is another column, and by its position, and reals through functions in returning", steps: hunted(
			huntStep{ordered: true, src: "select t.tag as n, count(distinct t.n) as c from t group by tag having max(t.tag) = tag or t.tag is null order by t.tag desc"},
			huntStep{ordered: true, src: "select u.team, title, max(p.id) from u left join p on p.owner = u.id group by 1, p.title having count(*) > 0 or team = 1 order by u.team, p.title desc"},
			huntStep{src: "update p set rate = 2.0 where id < 12 returning id, coalesce(rate, 0.5)", refused: "REAL column as a value of CASE or of a function in RETURNING"},
			huntStep{src: "update p set rate = 2.0 where id < 12 returning id, coalesce(rate + 0.0, 0.5)"},
			huntStep{src: "delete from p where id < 12 returning id, coalesce(rate, 0.5), nullif(rate, 1.0)"},
		)},
		{name: "correlated subqueries beside windows, over bodies with a window or a union, in ON, by names that both tables have, and with null before not in", steps: hunted(
			huntStep{ordered: true, src: "select id, (select max(id) from p where owner = u.id) as last, row_number() over (partition by team order by id desc) as rn, count(*) over () as n from u where exists (select 1 from p where p.id > u.id + 9 and views > u.id) order by last desc, id limit 3"},
			huntStep{ordered: true, src: "with r as (select id, owner, row_number() over (partition by owner order by views desc, id) as rn from p) select id, rn, (select count(*) from u where u.team <= r.rn) as n from r where rn <= (select count(*) from t where t.post = r.id) order by id"},
			huntStep{ordered: true, src: "select x.i, row_number() over (order by i desc) as rn, (select name from u where id = x.i) as name from (select owner as i from p union select id from u) as x where not exists (select 1 from t where t.n = x.i and t.post = 12) order by i"},
			huntStep{ordered: true, src: "select u.id, p.id from u left join p on p.owner = u.id and p.views = (select max(o.views) from p as o where o.owner = u.id) where p.id not in (select post from t where tag = p.title or n > u.id) or p.id is null order by u.id, p.id"},
			huntStep{src: "select id from u where team not in (select n from t where t.post = u.id + 9 and (n is null or n > 1))"},
			huntStep{src: "select id, (select coalesce(max(t.n), u.team) from t where t.post = u.id + 9) as n, (select u.name from p where p.id = u.id + 9) as name from u where boss is null or boss in (select o.boss from u as o where o.id <> u.id)"},
			huntStep{ordered: true, src: "with x as (select team, (select count(*) from p where owner = u.id) as n from u) select n, count(*), max(team) from x group by n having count(*) > 0 order by 2 desc, 1"},
		)},
		{name: "writes whose correlated subqueries read the table that they change, in a transaction", steps: hunted(
			huntStep{src: "begin"},
			huntStep{src: "update p set views = (select count(*) from t where t.post = p.id), owner = views where owner is null or exists (select 1 from p as o where o.owner = p.owner and o.views > p.views) returning id, owner, views"},
			huntStep{src: "delete from p where id < (select max(o.id) from p as o where o.title = p.title) returning id"},
			huntStep{src: "update u set id = id + 10 where not exists (select 1 from u as o where o.id = u.id + 1) or boss = (select min(o.id) from u as o where o.team = u.team) returning id"},
			huntStep{src: "delete from u where team in (select o.team from u as o where o.id > u.id) returning id, team"},
			huntStep{ordered: true, src: "select id, (select count(*) from p where p.owner = u.id or p.views = u.team) as n, row_number() over (order by team, id) as rn from u order by id"},
			huntStep{src: "commit"},
			huntStep{src: "update p set views = (select max(o.views) from p as o where o.owner = p.owner)", refused: "correlated subquery in SET that reads the table of the update"},
		)},
		{name: "a whole real of a column through a function in returning", steps: []huntStep{
			{src: "create table t (k int primary key, r real) strict, without rowid"},
			{src: "insert into t values (1, 3.0) returning r, r + 0.0, -r"},
			{src: "select coalesce(r, 0.5) from t"},
			{src: "update t set k = k returning coalesce(r, 0.5)", refused: "REAL column as a value of CASE or of a function in RETURNING"},
		}},
		{name: "a grouping column with its table in one place and without it in another", steps: []huntStep{
			{src: "create table t (k int primary key, n int) strict, without rowid"},
			{src: "insert into t values (1, 5), (2, 0), (3, 5)"},
			{src: "select distinct t.n from t order by n", ordered: true},
			{src: "select t.n, count(*) from t group by n"},
		}},
		{name: "groups and having that are refused", steps: hunted(
			huntStep{ordered: true, src: "select team, count(*) from u group by team order by team is null, team", refused: "ORDER BY other than a GROUP BY column"},
			huntStep{ordered: true, src: "select name, count(*), lower(name) as l from u group by name order by l desc, name limit 3", refused: "ORDER BY other than a GROUP BY column"},
			huntStep{ordered: true, src: "select score, count(*) from u group by score order by score * -1.0, score", refused: "ORDER BY other than a GROUP BY column"},
			huntStep{ordered: true, src: "select u.team, p.title, count(*) from u join p on p.owner = u.id group by u.team, p.title order by p.title || 'x' desc, u.team, p.title", refused: "ORDER BY other than a GROUP BY column"},
			huntStep{src: "select id from u where name in (select title from p group by title order by upper(title) desc, title limit 2)", refused: "ORDER BY other than a GROUP BY column"},
			huntStep{src: "select team, count(*) from u group by team having count(*) - 1", refused: "HAVING other than a condition"},
			huntStep{src: "select owner, count(*) from p group by owner having sum(rate) or count(*) > 1", refused: "HAVING other than a condition"},
			huntStep{src: "select views, count(*) from p group by views having views", refused: "HAVING other than a condition"},
			huntStep{src: "select team, count(*) - 1 as c from u group by team having c", refused: "HAVING other than a condition"},
			huntStep{src: "select n, count(*) as n from t group by n having n", refused: "HAVING other than a condition"},
			huntStep{src: "select team, count(*) from u group by team having (count(*) - 1)", refused: "HAVING other than a condition"},
			huntStep{src: "select team, count(*) from u group by team having true", refused: "HAVING other than a condition"},
			huntStep{src: "select team, count(*) from u group by team having false", refused: "HAVING other than a condition"},
		)},
		{name: "exists with an aggregate or the columns of a table, and what is refused of it", steps: hunted(
			huntStep{src: "select id from u where exists (select count(*) from p where p.owner = u.id)", refused: "aggregate in a subquery"},
			huntStep{src: "select id from u where id > 3 or exists (select max(id) from p where owner = 77 limit 1)", refused: "aggregate in a subquery"},
			huntStep{src: "select id, exists (select sum(rate) + 1.0 from p where p.owner = u.id) from u", refused: "aggregate in a subquery"},
			huntStep{src: "select id from u where exists (select p.*, count(*) from p where p.owner = u.id)", refused: "* of a table"},
			huntStep{src: "select id from u where exists (select max(views) from p where p.owner = u.id group by title order by title)", refused: "aggregate in a subquery"},
			huntStep{src: "select id from u where exists (select max(views) from p where p.owner = u.id group by title having count(*) > 1)", refused: "aggregate in a subquery"},
			huntStep{src: "select id from u where id > 4 or exists (select max(views) from p having max(views) > 6)", refused: "aggregate in a subquery"},
			huntStep{src: "select id from u where id > 4 or exists (select count(*) from p limit 0)", refused: "aggregate in a subquery"},
			huntStep{src: "select id from u where exists (select p.* from p where p.owner = u.id order by p.views limit 2)", refused: "* of a table"},
			huntStep{src: "select id, exists (select 1, p.* from p where p.owner = u.id) from u", refused: "* of a table"},
			huntStep{src: "delete from u where not exists (select p.* from p where p.owner = u.id)", refused: "* of a table"},
			// SQLite counts here in the statement around the subquery, so that it has one row.
			huntStep{src: "select id, exists (select max(u.id) from p) from u", refused: "aggregate in a subquery (at offset "},
			huntStep{src: "select id, exists (select count(u.id) from p group by p.title) as v from u", refused: "aggregate in a subquery (at offset "},
			huntStep{src: "select id, exists (select p.*, max(u.id) from p group by p.title) as v from u", refused: "* of a table (at offset "},
			huntStep{src: "select id, exists (select max(u.id) from p limit 0) as v from u", refused: "aggregate in a subquery (at offset "},
			huntStep{src: "select id, exists (select max(views) from p where p.owner = u.id group by title having count(*) > 0) as v from u", refused: "aggregate in a subquery"},
		)},
		{name: "a correlated subquery that reads a column outside the groups", steps: hunted(
			huntStep{src: "select team, (select count(*) from p where p.owner = u.id) from u group by team", refused: "column outside GROUP BY in a correlated subquery (at offset 53)"},
			huntStep{src: "select team, (select count(*) from p where p.owner = team and p.views > id) from u group by team", refused: "correlated subquery in the select list beside an aggregate or a GROUP BY"},
			huntStep{src: "select u.team, (select count(*) from p where p.owner = u.team and p.views > boss) from u group by team", refused: "column outside GROUP BY in a correlated subquery (at offset 76)"},
			huntStep{src: "select max(id), (select count(*) from p where p.owner = u.id) from u", refused: "column beside an aggregate in a correlated subquery (at offset 56)"},
			huntStep{src: "select team from u group by team having team in (select owner from p where p.views > u.id)", refused: "column outside GROUP BY in a correlated subquery (at offset 85)"},
			huntStep{src: "select team from u group by team having team in (select owner from p where p.views > u.team)", refused: "correlated subquery in HAVING"},
			huntStep{src: "select u.id * 2, (select count(*) from p where p.owner = u.id * 2) from u group by id * 2", refused: "correlated subquery in the select list beside an aggregate or a GROUP BY"},
		)},
		{name: "a column of a body that is only null meets every type in a correlated subquery", steps: hunted(
			huntStep{src: "select x.id from (select id, null as c from u) as x where not exists (select 1 from t where t.tag = x.c)"},
			huntStep{src: "select x.id from (select id, null as c from u) as x where not exists (select 1 from t where t.n = x.c)"},
			huntStep{src: "select x.id from (select id, null as c from u) as x where exists (select 1 from p where p.rate > x.c or p.body = x.c or p.owner = x.id)"},
			huntStep{src: "select x.id, (select max(t.tag) from t where t.tag > x.c), (select count(*) from t where x.c is null) from (select id, null as c from u) as x"},
			huntStep{src: "select y.id from (select x.id from (select id, null as c from u) as x where not exists (select 1 from t where t.tag = x.c)) as y"},
			huntStep{src: "with a as (select id, null as c from u), x as (select c, id from a) select x.id from x where not exists (select 1 from t where t.tag = x.c)"},
			huntStep{src: "select x.id from (select id, null as c from u union all select id, null from p) as x where not exists (select 1 from t where t.tag = x.c)"},
			huntStep{src: "select x.id from (select id, null as c from u union all select id, views from p) as x where not exists (select 1 from t where t.tag = x.c)", refused: "the column x.c of type INTEGER compared with the column t.tag of type TEXT"},
		)},
		{name: "exists with a list of 1 would not be the same", steps: hunted(
			huntStep{src: "select id from u where exists (select p.*, json_group_array(p.id) from p where 1 = 0)", refused: "* of a table (at offset 38)"},
			huntStep{src: "select id from u where exists (select p.*, total(p.id) from p where 1 = 0)", refused: "* of a table"},
			huntStep{src: "select id from u where exists (select p.*, views as score from p where score > 100)", refused: "* of a table (at offset 38)"},
			huntStep{src: "select id from u where exists (select title, views as boss, count(*) from p where boss > 8 group by title)", refused: "alias in a subquery (at offset 51)"},
			huntStep{src: "select id from u where not exists (select title, views as boss, count(*) from p where boss > 8 group by title)", refused: "alias in a subquery (at offset 55)"},
			huntStep{src: "select id from u where not exists (select title, max(views) as boss from p group by title having boss > 8)", refused: "aggregate in a subquery (at offset 49)"},
			huntStep{src: "select id from u where exists (select row_number() over (order by title), views as boss from p where boss > 8 group by title)", refused: "window function in the list of EXISTS (at offset 38)"},
			huntStep{src: "select id, exists (select t.* from t union all select max(u.id), 1, 1, 1 from p) as v from u", refused: "* of a table (at offset "},
			huntStep{src: "select id, exists (select p.*, (select max(u.id) from t) from p group by title) as v from u", refused: "* of a table (at offset "},
			huntStep{src: "select id, exists (select count(*) over () from p union all select max(u.id) from p) as v from u", refused: "window function in the list of EXISTS (at offset "},
			huntStep{src: "select id from u where exists (select max(u.id) from p where p.owner = u.id)", refused: "aggregate in a subquery (at offset "},
			huntStep{src: "select id from u where exists (select p.*, (select max(p.views) from t) from p where p.owner = u.id)", refused: "* of a table (at offset "},
			huntStep{src: "select id, (select count(*) from p where not exists (select max(u.id) from t)) as v from u", refused: "aggregate of columns outside a subquery alone"},
			huntStep{src: "select id from u where not exists (select title from p union all select json_group_array(u.id) from p)", refused: "compound SELECT in EXISTS"},
			huntStep{src: "select id from u where exists (select p.*, [count](*) from p where 1 = 0)", refused: "* of a table (at offset "},
			huntStep{src: "select id from u where exists (select title, count(*) from p where p.owner = u.id group by 1)", refused: "aggregate in a subquery"},
			huntStep{src: "delete from u where not exists (select max(u.id) from p where p.owner = u.id)", refused: "aggregate in a subquery (at offset "},
			huntStep{src: "select id, exists (select p.*, json_group_array(u.id) from p group by p.title) as v from u", refused: "* of a table (at offset 26)"},
			huntStep{src: "select id from u where not exists (select title, json_group_array(views) from p group by title)", refused: "json_group_array or json_group_object"},
			huntStep{src: "select id, exists (select count(*), json_group_array(u.id) from p) as v from u", refused: "aggregate in a subquery (at offset 26)"},
			huntStep{src: "select id, exists (select count((select u.id + v.id from t as v limit 1)) from p) as v from u", refused: "aggregate in a subquery (at offset 26)"},
			huntStep{src: "select id from u where not exists (select title from p group by 1 having count(*) > 1)", refused: "GROUP BY clause (at offset 55)"},
			huntStep{src: "select id, exists (select count(*) over () from p group by title having count(*) > 1) as v from u", refused: "window function in the list of EXISTS"},
			huntStep{src: "select count(*) > 1 as enough from u having enough", refused: "HAVING other than a condition"},
			huntStep{src: "select id from u where exists (select max(views) as views from p where p.owner = u.id group by title order by views)", refused: "aggregate in a subquery"},
			huntStep{src: "select id, exists (select count(*) over (), max(name) from p) as v from u", refused: "window function in the list of EXISTS"},
			huntStep{src: "select id, exists (select count(*) over (), max(u.id) from p) as v from u", refused: "window function in the list of EXISTS (at offset "},
		)},
		{name: "an aggregate of another subquery decides no refusal", steps: hunted(
			huntStep{src: "select id from u where not exists (select title from p group by title) and id = (select max(u.id) from p)", refused: "GROUP BY clause"},
		)},
		{name: "having an alias that is named false", steps: hunted(
			huntStep{src: "select count(*) as false from u having false", refused: "HAVING other than a condition"},
		)},
		{name: "the numbers of a partition by an expression that ORDER BY has in another spelling", steps: hunted(
			huntStep{ordered: true, src: "select lower(name) as l, id, row_number() over (partition by lower(u.name) order by id) as r from u order by l, r limit 4"},
			huntStep{ordered: true, src: "select lower(u.name) as l, id, row_number() over (partition by lower(name) order by id) as r from u order by r, l limit 4"},
			huntStep{src: "select upper(u.name) as l, id, row_number() over (partition by lower(name) order by id) as r from u order by r, l limit 4", refused: "LIMIT under an ORDER BY that can tie"},
		)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := newDuo(t, c.limit)
			inTx := false
			for i, s := range c.steps {
				if s.src == "begin" || s.src == "commit" || s.src == "rollback" {
					inTx = s.src == "begin"
					do, both := d.i.c.Begin, oracleBegin(false)
					switch s.src {
					case "commit":
						do, both = d.i.c.Commit, oracleEnd(false, true)
					case "rollback":
						do, both = d.i.c.Rollback, oracleEnd(false, false)
					}
					is.NotError(t, do(t.Context()))
					for _, src := range both {
						is.Equal(t, "", d.o.run(t, src).err)
					}
					if !inTx {
						is.Equal(t, "", d.huntState(), s.src)
					}
					continue
				}
				differs := d.hunt(s, inTx)
				if c.finding > 0 && i == len(c.steps)-1 {
					is.True(t, differs != "", fmt.Sprintf("finding %v is fixed: take its number away from this case, and mark it in docs/research/cross-feature-hunt-2026-12-24.md: %v", c.finding, s.src))
					return
				}
				is.Equal(t, "", differs, s.src)
			}
			d.i.restart(true, engine.Options{})
			is.Equal(t, d.o.state(t), d.i.state(), "after a replay of the log")
		})
	}
}
