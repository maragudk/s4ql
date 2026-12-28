package stmt_test

import (
	"flag"
	"fmt"
	"math/rand/v2"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/parsetest"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// keywords of SQLite, in lower case.
func keywords(testing.TB) []string {
	return stmttest.Keywords()
}

// namePools from [stmttest.NamePools].
func namePools(t testing.TB) [][]string {
	t.Helper()
	pools, err := stmttest.NamePools()
	if err != nil {
		t.Fatal(err)
	}
	return pools
}

// positionTexts are those of [stmttest.PositionTexts].
var positionTexts = stmttest.PositionTexts

// newGenerator of [stmttest] from seed, which writes a plain ? in place of one value of an insert or
// of a condition in four, columns and values of every type, the forms of slice 5 with up to three
// columns, those of slice 6, with a column that takes NULL and a NULL one time in five, those of
// slice 7, with a WHERE of up to four conditions in one select in two, those of slice 8, an update
// or a delete in one statement in three, with a WHERE as a select has one, those of slice 9, a
// create index or a drop index in one statement in four, with up to three columns, an add column in
// one statement in twelve, those of slice 10, IF NOT EXISTS or IF EXISTS in one create or drop in three, those of slice 11, a DEFAULT on
// one column in three of a create table, those of slice 12, the value on the left of one
// comparison in three, those of slice 13, an ORDER BY on one select in three and a LIMIT on one in
// three, those of slice 14, a RETURNING on one insert, update, or delete in three, and those of
// slice 15, a subquery as the value of one comparison in four.
func newGenerator(t testing.TB, seed uint64) *stmttest.Generator {
	g := stmttest.NewGenerator(rand.New(rand.NewPCG(seed, 0x511ce1)), namePools(t))
	g.Parameters = 4
	g.Columns = 3
	g.Nulls = 5
	g.Conditions = 4
	g.Changes = 3
	g.Indexes = 4
	g.Adds = 12
	g.Exists = 3
	g.Defaults = 3
	g.ValueFirst = 3
	g.OrderBy = 3
	g.Returning = 3
	g.Subquery = 4
	g.Expression = 4
	return g
}

var generatedCount = flag.Int("generated", 20000, "statements of the generator of slice 1")

// TestGenerate checks that every statement of the generator of slice 1 is supported, as the statement
// that the generator wrote, and does that in SQLite.
func TestGenerate(t *testing.T) {
	n := *generatedCount
	if slow() {
		n /= 10
	}
	g := newGenerator(t, *seed)
	var before, beforeChanges, beforeReturning [3]int64
	for i := range whereReads {
		before[i] = whereReads[i].Load()
		beforeChanges[i] = changeReads[i].Load()
		beforeReturning[i] = returningReads[i].Load()
	}
	var beforeSubqueries [2]int64
	for i := range subqueryReads {
		beforeSubqueries[i] = subqueryReads[i].Load()
	}
	kinds, written := map[string]int{}, map[string]int{}
	typing := rand.New(rand.NewPCG(*seed, 0x7970ed))
	for range n {
		src, want := g.Statement()
		s, err := stmt.Check(src)
		if err != nil || fmt.Sprintf("%#v", s) != fmt.Sprintf("%#v", want) {
			t.Fatalf("%q: gives %#v %v, want %#v", src, s, err, want)
		}
		verify(t, src)
		kinds[fmt.Sprintf("%T", s)]++
		// The same statement with numbers or names, which can stand in several places.
		y, ok := stmttest.Retype(typing, src, s.Parameters(), func(i, j int) bool { return typing.IntN(2) == 0 }, false)
		if !ok {
			continue
		}
		typed, err := stmt.Check(y.Src)
		if err != nil {
			t.Fatalf("%q: gives %v, and with the parameters as in %q it is supported", y.Src, err, src)
		}
		checkParameters(t, y.Src, typed)
		is.EqualSlice(t, y.Parameters[0], typed.ParameterNames(), y.Src)
		written[y.Kind]++
	}
	t.Logf("statements by the kind of their parameters: %v", written)
	for _, kind := range stmttest.TypedKinds {
		is.True(t, written[kind] >= n/100, "too few statements have parameters written as "+kind)
	}
	for p, pool := range namePools(t) {
		t.Logf("%v names in position %q", len(pool), positionTexts[p])
	}
	t.Logf("statements by kind: %v", kinds)
	// The check of a select, an update, or a delete with WHERE tells its conditions apart only on a
	// table where they choose some rows and not others.
	for _, c := range []struct {
		what   string
		reads  *[3]atomic.Int64
		before [3]int64
	}{{"selects", &whereReads, before}, {"updates and deletes", &changeReads, beforeChanges},
		{"updates and deletes with RETURNING", &returningReads, beforeReturning}} {
		var reads [3]int64
		for i := range c.reads {
			reads[i] = c.reads[i].Load() - c.before[i]
		}
		t.Logf("%v with WHERE that read or changed no row of the table: %v, some: %v, every row: %v", c.what, reads[0], reads[1], reads[2])
		if reads[0]+reads[1]+reads[2] >= 100 {
			is.True(t, reads[1] > (reads[0]+reads[2])/2, "too few "+c.what+" with WHERE read or changed some rows of the table and not others")
		}
	}
	// The check of a subquery tells its value apart from NULL only where the subquery gives a row.
	none, some := subqueryReads[0].Load()-beforeSubqueries[0], subqueryReads[1].Load()-beforeSubqueries[1]
	t.Logf("subqueries that gave no row: %v, a row: %v", none, some)
	if none+some >= 100 {
		is.True(t, none > 0 && some > none, "too few subqueries gave a row, or none gave none")
	}
}

var mutantsEach = flag.Int("mutants", 5, "mutants of each statement in TestGenerate_mutants")

// TestGenerate_mutants checks the pass against SQLite on one-token mutants of statements of the
// generator of slice 1: each is a syntax error as in SQLite, not supported, or supported and does in
// SQLite what it says. It logs the mutants that are still supported, by how they differ from the
// statement they come from.
func TestGenerate_mutants(t *testing.T) {
	n := *generatedCount
	if slow() {
		n /= 10
	}
	g := newGenerator(t, *seed+1)
	c := counts{}
	kinds := map[string][]string{}
	for i := range n {
		src, want := g.Statement()
		for _, m := range parsetest.Mutants(src, *seed+uint64(i), *mutantsEach) {
			o, s := verify(t, m)
			c[o]++
			if o == supported {
				kind := difference(want, s)
				kinds[kind] = append(kinds[kind], fmt.Sprintf("%q from %q", m, src))
			}
		}
	}
	t.Logf("%v mutants: %v", n**mutantsEach, c)
	excused(t, c, 41, 158)
	var names []string
	for k := range kinds {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		t.Logf("supported, %v: %v, for example:", k, len(kinds[k]))
		for _, e := range kinds[k][:min(3, len(kinds[k]))] {
			t.Logf("  %v", e)
		}
	}
}

// difference between the statement a, which a text of the generator holds, and the statement b,
// which a mutant of it holds.
func difference(a, b stmt.Statement) string {
	if fmt.Sprintf("%T", a) != fmt.Sprintf("%T", b) {
		return fmt.Sprintf("another kind of statement, %T", b)
	}
	var diffs []string
	names := func(a, b []stmt.Name, what string) {
		switch {
		case (a == nil) != (b == nil):
			diffs = append(diffs, what+" or none")
		case len(a) != len(b):
			diffs = append(diffs, "number of "+what+"s")
		default:
			for i := range a {
				if a[i].Value != b[i].Value {
					diffs = append(diffs, what+" name")
					break
				}
			}
		}
	}
	foreignKeys := func(a, b []stmt.ForeignKey) {
		if len(a) != len(b) {
			diffs = append(diffs, "number of FOREIGN KEYs")
			return
		}
		for i := range a {
			names(a[i].Columns, b[i].Columns, "column of FOREIGN KEY")
			names([]stmt.Name{a[i].Parent}, []stmt.Name{b[i].Parent}, "parent")
			names(a[i].ParentColumns, b[i].ParentColumns, "column of the parent")
			if a[i].OnDelete != b[i].OnDelete || a[i].OnUpdate != b[i].OnUpdate {
				diffs = append(diffs, "action")
			}
			if a[i].OfColumn != b[i].OfColumn {
				diffs = append(diffs, "place of FOREIGN KEY")
			}
		}
	}
	// values of as many terms, a and b.
	values := func(a, b []stmt.Term) {
		for i := range a {
			a, b := a[i], b[i]
			switch {
			case (a.Subquery == 0) != (b.Subquery == 0):
				diffs = append(diffs, "subquery or none")
			case a.Subquery != b.Subquery:
				diffs = append(diffs, "subquery")
			case a.Parameter != b.Parameter:
				diffs = append(diffs, "parameter")
			case a.Expression.Present() != b.Expression.Present():
				diffs = append(diffs, "expression or none")
			case a.Expression.Present() && !sameExpression(a.Expression, b.Expression):
				diffs = append(diffs, "expression")
			case fmt.Sprintf("%T", a.Value) != fmt.Sprintf("%T", b.Value):
				diffs = append(diffs, "kind of value")
			case a.Value != nil && show(a.Value) != show(b.Value):
				diffs = append(diffs, "value")
			}
		}
	}
	assignments := func(a, b []stmt.Assignment) {
		var ac, bc []stmt.Name
		var av, bv []stmt.Term
		for _, x := range a {
			ac, av = append(ac, x.Column), append(av, x.Value)
		}
		for _, x := range b {
			bc, bv = append(bc, x.Column), append(bv, x.Value)
		}
		names(ac, bc, "assignment")
		if len(av) == len(bv) {
			values(av, bv)
		}
	}
	var conditions func(a, b []stmt.Condition)
	conditions = func(a, b []stmt.Condition) {
		switch {
		case (len(a) == 0) != (len(b) == 0):
			diffs = append(diffs, "condition or none")
			return
		case len(a) != len(b):
			diffs = append(diffs, "number of conditions")
			return
		}
		for i := range a {
			switch {
			case a[i].Expression.Present() != b[i].Expression.Present():
				diffs = append(diffs, "condition expression or none")
			case a[i].Expression.Present():
				if !sameExpression(a[i].Expression, b[i].Expression) {
					diffs = append(diffs, "condition expression")
				}
			case a[i].Column.Value != b[i].Column.Value:
				diffs = append(diffs, "condition name")
			}
			if a[i].Operator != b[i].Operator {
				diffs = append(diffs, "operator")
				continue
			}
			if len(a[i].Sides) != len(b[i].Sides) {
				diffs = append(diffs, "number of sides")
				continue
			}
			for j := range a[i].Sides {
				conditions(a[i].Sides[j], b[i].Sides[j])
			}
			if a[i].ValueFirst != b[i].ValueFirst {
				diffs = append(diffs, "side of a column")
			}
			values([]stmt.Term{a[i].Value}, []stmt.Term{b[i].Value})
		}
	}
	conflict := func(a, b stmt.Conflict) {
		ap := a.Present() || a.Action != 0 || len(a.Target) > 0 || len(a.Set) > 0 || len(a.Where) > 0
		bp := b.Present() || b.Action != 0 || len(b.Target) > 0 || len(b.Set) > 0 || len(b.Where) > 0
		if ap != bp {
			diffs = append(diffs, "conflict or none")
			return
		}
		if !ap {
			return
		}
		names(a.Target, b.Target, "conflict target")
		if a.Action != b.Action {
			diffs = append(diffs, "conflict action")
			return
		}
		assignments(a.Set, b.Set)
		conditions(a.Where, b.Where)
	}
	subqueries := func(a, b []stmt.Select) {
		if len(a) != len(b) {
			diffs = append(diffs, "number of subqueries")
			return
		}
		for i := range a {
			if d := difference(&a[i], &b[i]); d != "the same *stmt.Select" {
				diffs = append(diffs, "subquery")
			}
		}
	}
	var results func(a, b []stmt.ResultColumn)
	returning := func(a, b stmt.Returning) {
		if a.Present() != b.Present() {
			diffs = append(diffs, "returning or none")
			return
		}
		names(a.Columns, b.Columns, "returned column")
		results(a.Results, b.Results)
	}
	results = func(a, b []stmt.ResultColumn) {
		switch {
		case (a == nil) != (b == nil):
			diffs = append(diffs, "results or none")
			return
		case len(a) != len(b):
			diffs = append(diffs, "number of results")
			return
		}
		for i := range a {
			ar, br := a[i], b[i]
			if ar.Star != br.Star {
				diffs = append(diffs, "result star")
			}
			if ar.Column.Value != br.Column.Value {
				diffs = append(diffs, "result column name")
			}
			values([]stmt.Term{ar.Value}, []stmt.Term{br.Value})
			if ar.Alias.Value != br.Alias.Value {
				diffs = append(diffs, "result alias")
			}
			if ar.Text != br.Text {
				diffs = append(diffs, "result text")
			}
		}
	}
	switch a := a.(type) {
	case *stmt.CreateTable:
		b := b.(*stmt.CreateTable)
		if a.IfNotExists != b.IfNotExists {
			diffs = append(diffs, "if not exists")
		}
		if a.Table.Value != b.Table.Value {
			diffs = append(diffs, "table name")
		}
		if len(a.Columns) != len(b.Columns) {
			diffs = append(diffs, "number of columns")
			break
		}
		var an, bn []stmt.Name
		for i := range a.Columns {
			an, bn = append(an, a.Columns[i].Name), append(bn, b.Columns[i].Name)
			if a.Columns[i].Type != b.Columns[i].Type {
				diffs = append(diffs, "type")
			}
			if a.Columns[i].PrimaryKey != b.Columns[i].PrimaryKey || a.Columns[i].NotNull != b.Columns[i].NotNull {
				diffs = append(diffs, "constraint")
			}
			ad, bd := a.Columns[i].Default.Value, b.Columns[i].Default.Value
			switch {
			case (ad == nil) != (bd == nil):
				diffs = append(diffs, "default or none")
			case ad != nil && show(ad) != show(bd):
				diffs = append(diffs, "default")
			}
		}
		names(an, bn, "column")
		names(a.PrimaryKey, b.PrimaryKey, "column of PRIMARY KEY")
		if len(a.Unique) != len(b.Unique) {
			diffs = append(diffs, "number of UNIQUE")
			break
		}
		for i := range a.Unique {
			names(a.Unique[i].Columns, b.Unique[i].Columns, "column of UNIQUE")
			if a.Unique[i].BeforePrimaryKey != b.Unique[i].BeforePrimaryKey {
				diffs = append(diffs, "side of UNIQUE")
			}
		}
		foreignKeys(a.ForeignKeys, b.ForeignKeys)
	case *stmt.Insert:
		b := b.(*stmt.Insert)
		if a.Table.Value != b.Table.Value {
			diffs = append(diffs, "table name")
		}
		names(a.Columns, b.Columns, "column")
		conflict(a.Conflict, b.Conflict)
		returning(a.Returning, b.Returning)
		if len(a.More) != len(b.More) {
			diffs = append(diffs, "number of rows")
			break
		}
		for i, row := range a.Rows() {
			if other := b.Rows()[i]; len(row) == len(other) {
				values(row, other)
				continue
			}
			diffs = append(diffs, "number of values")
			break
		}
	case *stmt.Select:
		b := b.(*stmt.Select)
		if a.Table.Value != b.Table.Value {
			diffs = append(diffs, "table name")
		}
		names(a.Columns, b.Columns, "result column")
		results(a.Results, b.Results)
		conditions(a.Where, b.Where)
		var ao, bo []stmt.Name
		for _, c := range a.OrderBy {
			ao = append(ao, c.Name)
		}
		for _, c := range b.OrderBy {
			bo = append(bo, c.Name)
		}
		names(ao, bo, "ordering column")
		if len(a.OrderBy) == len(b.OrderBy) {
			for i := range a.OrderBy {
				if a.OrderBy[i].Descending != b.OrderBy[i].Descending {
					diffs = append(diffs, "direction")
				}
				if a.OrderBy[i].Result != b.OrderBy[i].Result {
					diffs = append(diffs, "ordering result")
				}
			}
		}
		if a.Limited() != b.Limited() {
			diffs = append(diffs, "limit or none")
		} else if a.Limited() {
			values([]stmt.Term{a.Limit}, []stmt.Term{b.Limit})
		}
		subqueries(a.Subqueries, b.Subqueries)
	case *stmt.Update:
		b := b.(*stmt.Update)
		if a.Table.Value != b.Table.Value {
			diffs = append(diffs, "table name")
		}
		assignments(a.Set, b.Set)
		conditions(a.Where, b.Where)
		subqueries(a.Subqueries, b.Subqueries)
		returning(a.Returning, b.Returning)
	case *stmt.Delete:
		b := b.(*stmt.Delete)
		if a.Table.Value != b.Table.Value {
			diffs = append(diffs, "table name")
		}
		conditions(a.Where, b.Where)
		subqueries(a.Subqueries, b.Subqueries)
		returning(a.Returning, b.Returning)
	case *stmt.DropTable:
		b := b.(*stmt.DropTable)
		if a.IfExists != b.IfExists {
			diffs = append(diffs, "if exists")
		}
		if a.Table.Value != b.Table.Value {
			diffs = append(diffs, "table name")
		}
	case *stmt.CreateIndex:
		b := b.(*stmt.CreateIndex)
		if a.IfNotExists != b.IfNotExists {
			diffs = append(diffs, "if not exists")
		}
		if a.Unique != b.Unique {
			diffs = append(diffs, "unique")
		}
		if a.Index.Value != b.Index.Value {
			diffs = append(diffs, "index name")
		}
		if a.Table.Value != b.Table.Value {
			diffs = append(diffs, "table name")
		}
		var an, bn []stmt.Name
		for _, c := range a.Columns {
			an = append(an, c.Name)
		}
		for _, c := range b.Columns {
			bn = append(bn, c.Name)
		}
		names(an, bn, "index column")
		if len(a.Columns) == len(b.Columns) {
			for i := range a.Columns {
				if a.Columns[i].Descending != b.Columns[i].Descending {
					diffs = append(diffs, "order")
				}
			}
		}
	case *stmt.DropIndex:
		b := b.(*stmt.DropIndex)
		if a.IfExists != b.IfExists {
			diffs = append(diffs, "if exists")
		}
		if a.Index.Value != b.Index.Value {
			diffs = append(diffs, "index name")
		}
	case *stmt.AddColumn:
		b := b.(*stmt.AddColumn)
		if a.Table.Value != b.Table.Value {
			diffs = append(diffs, "table name")
		}
		names([]stmt.Name{a.Column.Name}, []stmt.Name{b.Column.Name}, "column")
		if a.Column.Type != b.Column.Type {
			diffs = append(diffs, "type")
		}
		if a.Column.PrimaryKey != b.Column.PrimaryKey || a.Column.NotNull != b.Column.NotNull {
			diffs = append(diffs, "constraint")
		}
		if columnText(a.Column) != columnText(b.Column) {
			diffs = append(diffs, "column")
		}
		foreignKeys(a.ForeignKeys, b.ForeignKeys)
	case *stmt.DropColumn:
		b := b.(*stmt.DropColumn)
		if a.Table.Value != b.Table.Value {
			diffs = append(diffs, "table name")
		}
		names([]stmt.Name{a.Column}, []stmt.Name{b.Column}, "column")
	case *stmt.RenameColumn:
		b := b.(*stmt.RenameColumn)
		if a.Table.Value != b.Table.Value {
			diffs = append(diffs, "table name")
		}
		names([]stmt.Name{a.Column}, []stmt.Name{b.Column}, "column")
		names([]stmt.Name{a.New}, []stmt.Name{b.New}, "new name")
	case *stmt.RenameTable:
		b := b.(*stmt.RenameTable)
		if a.Table.Value != b.Table.Value {
			diffs = append(diffs, "table name")
		}
		if a.New.Value != b.New.Value {
			diffs = append(diffs, "new name")
		}
	}
	if diffs == nil {
		return fmt.Sprintf("the same %T", a)
	}
	slices.Sort(diffs)
	return fmt.Sprintf("%T with another %v", a, strings.Join(slices.Compact(diffs), " and "))
}

// sameExpression reports whether a and b are the same expression, ignoring spans.
func sameExpression(a, b stmt.Expression) bool {
	if a.Kind != b.Kind || a.Parameter != b.Parameter || a.Column.Value != b.Column.Value ||
		a.Table.Value != b.Table.Value || a.Function != b.Function ||
		a.Operator != b.Operator || a.Subquery != b.Subquery || len(a.Operands) != len(b.Operands) {
		return false
	}
	if (a.Value == nil) != (b.Value == nil) || a.Value != nil && show(a.Value) != show(b.Value) {
		return false
	}
	for i := range a.Operands {
		if !sameExpression(a.Operands[i], b.Operands[i]) {
			return false
		}
	}
	return true
}

func TestDifference(t *testing.T) {
	parse := func(t *testing.T, src string) stmt.Statement {
		t.Helper()
		s, err := stmt.Check(src)
		is.NotError(t, err, src)
		is.True(t, s != nil, src)
		return s
	}

	differs := []struct {
		name string
		a, b string
	}{
		{
			name: "Term.Expression in update assignment",
			a:    "update t set v = v + 1",
			b:    "update t set v = v + 2",
		},
		{
			name: "Term.Expression in condition value",
			a:    "select * from t where v = w + 1",
			b:    "select * from t where v = w * 1",
		},
		{
			name: "Term.Expression vs literal",
			a:    "update t set v = 1",
			b:    "update t set v = v + 1",
		},
		{
			name: "Condition.Expression",
			a:    "select * from t where v + 1 = 2",
			b:    "select * from t where v + 2 = 2",
		},
		{
			name: "Condition.Expression vs column",
			a:    "select * from t where v = 2",
			b:    "select * from t where v + 1 = 2",
		},
		{
			name: "Condition.Expression on excluded in conflict where",
			a:    "insert into t (k, v) values (1, 2) on conflict (k) do update set v = 3 where excluded.v is null",
			b:    "insert into t (k, v) values (1, 2) on conflict (k) do update set v = 3 where excluded.k is null",
		},
		{
			name: "CreateTable.IfNotExists",
			a:    "create table t (k int primary key) strict, without rowid",
			b:    "create table if not exists t (k int primary key) strict, without rowid",
		},
		{
			name: "DropTable.IfExists",
			a:    "drop table t",
			b:    "drop table if exists t",
		},
		{
			name: "CreateIndex.IfNotExists",
			a:    "create index i on t (v)",
			b:    "create index if not exists i on t (v)",
		},
		{
			name: "DropIndex.IfExists",
			a:    "drop index i",
			b:    "drop index if exists i",
		},
		{
			name: "AddColumn.Table",
			a:    "alter table t add v int",
			b:    "alter table u add v int",
		},
		{
			name: "AddColumn.Column name",
			a:    "alter table t add v int",
			b:    "alter table t add w int",
		},
		{
			name: "AddColumn.Column type",
			a:    "alter table t add v int",
			b:    "alter table t add v integer",
		},
		{
			name: "AddColumn.Column not null",
			a:    "alter table t add v int",
			b:    "alter table t add v int not null",
		},
		{
			name: "AddColumn.Column primary key",
			a:    "alter table t add v int",
			b:    "alter table t add v int primary key",
		},
		{
			name: "AddColumn.Column default",
			a:    "alter table t add v int default 1",
			b:    "alter table t add v int default (1 + 0)",
		},
		{
			name: "DropColumn.Table",
			a:    "alter table t drop v",
			b:    "alter table u drop v",
		},
		{
			name: "DropColumn.Column",
			a:    "alter table t drop v",
			b:    "alter table t drop w",
		},
		{
			name: "RenameColumn.Table",
			a:    "alter table t rename v to w",
			b:    "alter table u rename v to w",
		},
		{
			name: "RenameColumn.Column",
			a:    "alter table t rename v to w",
			b:    "alter table t rename x to w",
		},
		{
			name: "RenameColumn.New",
			a:    "alter table t rename v to w",
			b:    "alter table t rename v to W",
		},
		{
			name: "RenameTable.Table",
			a:    "alter table t rename to w",
			b:    "alter table u rename to w",
		},
		{
			name: "RenameTable.New",
			a:    "alter table t rename to w",
			b:    "alter table t rename to x",
		},
		{
			name: "Insert.Conflict presence",
			a:    "insert into t (k, v) values (1, 2)",
			b:    "insert into t (k, v) values (1, 2) on conflict (k) do nothing",
		},
		{
			name: "Insert.Conflict target",
			a:    "insert into t (k, v) values (1, 2) on conflict (k) do nothing",
			b:    "insert into t (k, v) values (1, 2) on conflict (v) do nothing",
		},
		{
			name: "Insert.Conflict action",
			a:    "insert into t (k, v) values (1, 2) on conflict (k) do nothing",
			b:    "insert into t (k, v) values (1, 2) on conflict (k) do update set v = 3",
		},
		{
			name: "Insert.Conflict set",
			a:    "insert into t (k, v) values (1, 2) on conflict (k) do update set v = excluded.v + 1",
			b:    "insert into t (k, v) values (1, 2) on conflict (k) do update set v = excluded.v + 2",
		},
		{
			name: "Insert.Conflict where",
			a:    "insert into t (k, v) values (1, 2) on conflict (k) do update set v = 3 where v = 1",
			b:    "insert into t (k, v) values (1, 2) on conflict (k) do update set v = 3 where v = 2",
		},
		{
			name: "Select.Results presence",
			a:    "select * from t",
			b:    "select *, * from t",
		},
		{
			name: "Select.Results length",
			a:    "select 1 from t",
			b:    "select 1, 2 from t",
		},
		{
			name: "Select.Results star vs value",
			a:    "select *, 1 from t",
			b:    "select 1, * from t",
		},
		{
			name: "Select.Results column name",
			a:    "select v as n from t",
			b:    "select w as n from t",
		},
		{
			name: "Select.Results value",
			a:    "select 1 as n from t",
			b:    "select 2 as n from t",
		},
		{
			name: "Select.Results alias",
			a:    "select v as n from t",
			b:    "select v as m from t",
		},
		{
			name: "Select.Results text",
			a:    "select v + 1 from t",
			b:    "select (v + 1) from t",
		},
		{
			name: "ExprCompare operator",
			a:    "select v = 1 as n from t",
			b:    "select v < 1 as n from t",
		},
		{
			name: "ExprIsNull vs IS NOT NULL",
			a:    "select v is null as n from t",
			b:    "select v is not null as n from t",
		},
	}

	for _, test := range differs {
		t.Run("should report a difference for "+test.name, func(t *testing.T) {
			a, b := parse(t, test.a), parse(t, test.b)
			got := difference(a, b)
			is.True(t, !strings.HasPrefix(got, "the same "), got)
			gotRev := difference(b, a)
			is.True(t, !strings.HasPrefix(gotRev, "the same "), gotRev)
		})
	}

	t.Run("should report a difference for OrderColumn.Result", func(t *testing.T) {
		a := parse(t, "select v + 1 as n from t order by n").(*stmt.Select)
		b := *a
		b.OrderBy = slices.Clone(a.OrderBy)
		b.OrderBy[0].Result = 0
		got := difference(a, &b)
		is.True(t, !strings.HasPrefix(got, "the same "), got)
		gotRev := difference(&b, a)
		is.True(t, !strings.HasPrefix(gotRev, "the same "), gotRev)
	})

	t.Run("should report a difference for ExprExists subquery index", func(t *testing.T) {
		a := parse(t, "select exists (select k from u) as a, exists (select k from w) as b").(*stmt.Select)
		b := *a
		b.Results = slices.Clone(a.Results)
		b.Results[0].Value.Expression.Subquery = 2
		b.Results[1].Value.Expression.Subquery = 1
		got := difference(a, &b)
		is.True(t, !strings.HasPrefix(got, "the same "), got)
		gotRev := difference(&b, a)
		is.True(t, !strings.HasPrefix(gotRev, "the same "), gotRev)
	})

	same := []struct {
		name string
		a, b string
	}{
		{
			name: "create table with if not exists",
			a:    "create table if not exists t (k int primary key) strict, without rowid",
			b:    "CREATE TABLE IF NOT EXISTS t (k INT PRIMARY KEY) STRICT, WITHOUT ROWID",
		},
		{
			name: "drop table with if exists",
			a:    "drop table if exists t",
			b:    "DROP TABLE IF EXISTS t",
		},
		{
			name: "create index with if not exists",
			a:    "create index if not exists i on t (v)",
			b:    "CREATE INDEX IF NOT EXISTS i ON t (v)",
		},
		{
			name: "drop index with if exists",
			a:    "drop index if exists i",
			b:    "DROP INDEX IF EXISTS i",
		},
		{
			name: "update with expressions",
			a:    "update t set v = v + 1 where v + 2 = w * 3",
			b:    "UPDATE t SET v = (v + 1) WHERE (v + 2) = (w * 3)",
		},
		{
			name: "insert with conflict",
			a:    "insert into t (k, v) values (1, 2) on conflict (k) do update set v = excluded.v + 1 where excluded.v is not null",
			b:    "INSERT INTO t (k, v) VALUES (1, 2) ON CONFLICT (k) DO UPDATE SET v = (excluded.v + 1) WHERE excluded.v IS NOT NULL",
		},
		{
			name: "select with results, order by alias, and exists",
			a:    "select v + 1 as n, v is not null as b, exists (select k from u) as e from t order by n",
			b:    "SELECT (v + 1) AS n, v IS NOT NULL AS b, EXISTS (SELECT k FROM u) AS e FROM t ORDER BY n",
		},
	}

	for _, test := range same {
		t.Run("should report the same for identical "+test.name, func(t *testing.T) {
			a, b := parse(t, test.a), parse(t, test.b)
			is.Equal(t, fmt.Sprintf("the same %T", a), difference(a, b))
		})
	}
}

// FuzzGenerate checks the pass against SQLite on a statement of the generator of slice 1 and a
// mutant of it, from seeds that the fuzzer chooses.
func FuzzGenerate(f *testing.F) {
	f.Add(uint64(1), uint64(2))
	f.Fuzz(func(t *testing.T, seed, mutant uint64) {
		src, want := newGenerator(t, seed).Statement()
		s, err := stmt.Check(src)
		if err != nil || fmt.Sprintf("%#v", s) != fmt.Sprintf("%#v", want) {
			t.Fatalf("%q: gives %#v %v, want %#v", src, s, err, want)
		}
		verify(t, src)
		for _, m := range parsetest.Mutants(src, mutant, 1) {
			verify(t, m)
		}
	})
}

// nearMisses of the forms: each is the form with one clause, keyword, or item added or changed, which
// a one-token mutant cannot make, or a literal that is not supported or is a syntax error. %[1]v is
// the table, %[2]v the column, %[3]v the text of the value, and %[4]v the type of the column; for an
// index, %[1]v is the table of a create index, and %[3]v the name of the index.
var nearMisses = map[string][]string{
	"*stmt.CreateTable": {
		"explain create table %[1]v (%[2]v %[4]v primary key) strict, without rowid",
		"explain query plan create table %[1]v (%[2]v %[4]v primary key) strict, without rowid",
		"create temp table %[1]v (%[2]v %[4]v primary key) strict, without rowid",
		"create temporary table %[1]v (%[2]v %[4]v primary key) strict, without rowid",
		"create if not exists table %[1]v (%[2]v %[4]v primary key) strict, without rowid",
		"create table if exists %[1]v (%[2]v %[4]v primary key) strict, without rowid",
		"create table if not %[1]v (%[2]v %[4]v primary key) strict, without rowid",
		"create table if %[1]v (%[2]v %[4]v primary key) strict, without rowid",
		"create table if not exists if not exists %[1]v (%[2]v %[4]v primary key) strict, without rowid",
		"create table if not exists main.%[1]v (%[2]v %[4]v primary key) strict, without rowid",
		"create temp table if not exists %[1]v (%[2]v %[4]v primary key) strict, without rowid",
		"create table if not exists %[1]v (%[2]v %[4]v primary key) strict",
		"create table if not exists %[1]v (%[2]v %[4]v primary key, w int primary key) strict, without rowid",
		"create table if not exists %[1]v as select 1",
		"create table if not exists if (%[2]v %[4]v primary key) strict, without rowid",
		"create table main.%[1]v (%[2]v %[4]v primary key) strict, without rowid",
		"create table temp.%[1]v (%[2]v %[4]v primary key) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v unsigned primary key) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v(10) primary key) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v %[4]v primary key) strict, without rowid",
		`create table %[1]v (%[2]v "%[4]v" primary key) strict, without rowid`,
		"create table %[1]v (%[2]v '%[4]v' primary key) strict, without rowid",
		"create table %[1]v (%[2]v [%[4]v] primary key) strict, without rowid",
		"create table %[1]v (%[2]v any primary key) strict, without rowid",
		"create table %[1]v (%[2]v varchar primary key) strict, without rowid",
		"create table %[1]v (%[2]v double primary key) strict, without rowid",
		"create table %[1]v (%[2]v %[4]vs primary key) strict, without rowid",
		"create table %[1]v (%[2]v primary key) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key null) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key unique) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key check (%[2]v > 0)) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key default ((1))) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key default ((select 1))) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key default +1) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key default +null) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key default -null) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key default - -1) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key default true) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key default false not null) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key default 0x1) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key default 1_0) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key default 9223372036854775808) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key default 1e999) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key default -'a') strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key default -x'01') strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key default \"a\") strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key default a) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key default [a]) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key default +current_time) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key default ?) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key default) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key default (+null)) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key default (?01)) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key default null default null) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v default null primary key default null) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key default null null) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key default null collate binary) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key default 'a' 'b') strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w int default 'a') strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w int not null default 1.5) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w integer default x'01') strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w real default 1) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w real not null default '1.5') strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w text default 1) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w text default -1.5) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w blob default 'a') strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w blob default 0) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w int default 1 default 2) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w int default (1 = 1)) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w int default current_timestamp) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w int default 1 unique unique) strict, without rowid",
		"create table if not exists %[1]v (%[2]v %[4]v primary key default +1) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key collate binary) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key references u) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key references u (x) on delete restrict) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key references u (x) on delete set null) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key references u (x) on update set null) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key references u (x) match full) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key references u (x) not deferrable) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key constraint c references u (x)) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, constraint c foreign key (%[2]v) references u (x)) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, foreign key (%[2]v, %[2]v) references u (x, y)) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key references u deferrable initially deferred) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key asc) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key desc) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key on conflict fail) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key autoincrement) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key generated always as (1)) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key constraint c) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v constraint c primary key) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key not null not null) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v not null primary key null) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key not null on conflict fail) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key primary key) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v, w int) strict, without rowid",
		"create table %[1]v (w int null, %[2]v %[4]v primary key) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w int null) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w int not null null) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w int not null not null) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w int primary key) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w int not null primary key) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v not null, w int not null) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w int not null constraint c unique) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w int not null check (w > 0)) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w int not null collate binary) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w int not null references u) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w int not null on conflict ignore) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w int not null generated always as (1)) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w not null) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w varchar not null) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w int not null, primary key (w)) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, w int not null, unique (w desc)) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key,) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, , w int not null) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, unique (%[2]v)) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key, check (%[2]v > 0)) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v, primary key (%[2]v desc)) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v, primary key (%[2]v, %[2]v)) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v, constraint c primary key (%[2]v)) strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key) strict",
		"create table %[1]v (%[2]v %[4]v primary key) without rowid",
		"create table %[1]v (%[2]v %[4]v primary key)",
		"create table %[1]v (%[2]v %[4]v primary key) strict, without rowid, strict",
		"create table %[1]v (%[2]v %[4]v primary key) strict, strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key), strict, without rowid",
		"create table %[1]v (%[2]v %[4]v primary key) strict, without rowid, foo",
		"create table %[1]v as select 1",
		"create table %[1]v (%[2]v %[4]v primary key) strict, without rowid; select 1",
	},
	"*stmt.Insert": {
		"explain insert into %[1]v (%[2]v) values (%[3]v)",
		"with x as (select 1) insert into %[1]v (%[2]v) values (%[3]v)",
		"replace into %[1]v (%[2]v) values (%[3]v)",
		"insert or replace into %[1]v (%[2]v) values (%[3]v)",
		"insert or ignore into %[1]v (%[2]v) values (%[3]v)",
		"insert or abort into %[1]v (%[2]v) values (%[3]v)",
		"insert into main.%[1]v (%[2]v) values (%[3]v)",
		"insert into %[1]v as x (%[2]v) values (%[3]v)",
		"insert into %[1]v as x values (%[3]v)",
		"insert into main.%[1]v values (%[3]v)",
		"insert into %[1]v (%[2]v, %[2]v) values (%[3]v, %[3]v)",
		"insert into %[1]v (%[2]v, w, %[2]v) values (%[3]v, 1, %[3]v)",
		"insert into %[1]v (w, %[2]v, W) values (1, %[3]v, 2)",
		"insert into %[1]v (%[2]v) values (%[3]v), (%[3]v) union values (%[3]v)",
		"insert into %[1]v values (%[3]v), (%[3]v) union values (%[3]v)",
		"insert into %[1]v values (%[3]v, - null)",
		"insert into %[1]v values (%[3]v, quote(1))",
		"insert into %[1]v values (%[3]v, 1 %% 1)",
		"insert into %[1]v values (%[3]v, ?01)",
		"insert into %[1]v values (?, #a)",
		"insert into %[1]v values (%[3]v, +?)",
		"insert into %[1]v (%[2]v, w) values (%[3]v, (1))",
		"insert into %[1]v (%[2]v,) values (%[3]v)",
		"insert into %[1]v values (%[3]v,)",
		"insert into %[1]v () values (%[3]v)",
		"insert into %[1]v values ()",
		"insert into %[1]v values (%[3]v) returning (%[2]v)",
		"insert into %[1]v values (%[3]v) returning *, (%[3]v)",
		"insert into %[1]v (%[2]v, [w]) values (%[3]v, 1)",
		"insert into %[1]v (%[2]v, '') values (%[3]v, 1)",
		"insert into %[1]v (%[2]v) values ((%[3]v))",
		"insert into %[1]v (%[2]v) values (+%[3]v)",
		"insert into %[1]v (%[2]v) values (%[3]v & 0)",
		"insert into %[1]v (%[2]v) values (- (%[3]v))",
		"insert into %[1]v (%[2]v) values (%[3]v collate binary)",
		"insert into %[1]v (%[2]v) values (cast(%[3]v as bigint))",
		"insert into %[1]v (%[2]v) values (?01)",
		"insert into %[1]v (%[2]v) values (#a)",
		"insert into %[1]v (%[2]v) values (+?)",
		"insert into %[1]v (%[2]v) values (?, ?2)",
		"insert into %[1]v (%[2]v) values (%[3]v) union select 1",
		"insert into %[1]v (%[2]v) values (%[3]v) returning %[2]v as 'x'",
		"insert into %[1]v (%[2]v) values (%[3]v) returning %[2]v x",
		"insert into %[1]v (%[2]v) values (%[3]v) returning main.%[1]v.%[2]v",
		"insert into %[1]v (%[2]v) values (%[3]v) returning %[1]v.*",
		"insert into %[1]v (%[2]v) values (%[3]v) returning *, sign(%[2]v)",
		"insert into %[1]v (%[2]v) values (%[3]v) returning %[2]v, %[1]v.*",
		"insert into %[1]v (%[2]v) values (%[3]v) returning (%[3]v)",
		"insert into %[1]v (%[2]v) values (%[3]v) returning ?01",
		"insert into %[1]v (%[2]v) values (%[3]v) returning",
		"insert into %[1]v (%[2]v) values (%[3]v) returning %[2]v,",
		"insert into %[1]v (%[2]v) values (%[3]v) returning %[2]v returning %[2]v",
		"insert into %[1]v (%[2]v) values (%[3]v), (%[3]v) union values (%[3]v) returning *",
		"insert into %[1]v (%[2]v) values (%[3]v) on conflict do nothing on conflict do nothing returning *",
		"insert into %[1]v default values returning *",
		"insert into %[1]v (%[2]v) values (%[3]v) returning *; select 1",
		"insert into %[1]v (%[2]v) values (%[3]v) on conflict do update set %[2]v = 1",
		"insert into %[1]v (%[2]v) values (%[3]v) on conflict (%[2]v) do update set %[2]v = 1",
		"insert into %[1]v default values",
		"insert into %[1]v (%[2]v) values (%[3]v); select 1",
		"insert into %[1]v (%[2]v) values (%[3]v || quote('a'))",
		"insert into %[1]v (%[2]v) values (%[3]v 'x')",
		"insert into %[1]v (%[2]v) values (%[3]v[x])",
		"insert into %[1]v (%[2]v) values (%[3]v')",
		"insert into %[1]v (%[2]v) values ('a)",
		"insert into %[1]v (%[2]v) values ('a'')",
		"insert into %[1]v (%[2]v) values ('a' 'b')",
		"insert into %[1]v (%[2]v) values (- 'a')",
		"insert into %[1]v (%[2]v) values (-x'01')",
		"insert into %[1]v (%[2]v) values (x'6')",
		"insert into %[1]v (%[2]v) values (x'6g')",
		"insert into %[1]v (%[2]v) values (x '61')",
		"insert into %[1]v (%[2]v) values (1e)",
		"insert into %[1]v (%[2]v) values (1e+)",
		"insert into %[1]v (%[2]v) values (1.5.5)",
		"insert into %[1]v (%[2]v) values (.)",
		"insert into %[1]v (%[2]v) values (1e999)",
		"insert into %[1]v (%[2]v) values (-1e999)",
		"insert into %[1]v (%[2]v) values (1_000.5)",
		"insert into %[1]v (%[2]v) values (0x1p3)",
		"insert into %[1]v (%[2]v) values (+null)",
		"insert into %[1]v (%[2]v) values (-null)",
		"insert into %[1]v (%[2]v) values (%[3]v is null)",
		"insert into %[1]v (%[2]v) values (%[3]v is not null)",
		"insert into %[1]v (%[2]v) values (%[3]v isnull)",
		"insert into %[1]v (%[2]v) values (%[3]v notnull)",
		"insert into %[1]v (%[2]v) values (%[3]v not null)",
		"insert into %[1]v (%[2]v) values (cast(null as numeric))",
		"insert into %[1]v (%[2]v) values (true)",
		"insert into %[1]v (%[2]v) values (- false)",
		`insert into %[1]v (%[2]v) values ([a])`,
		"insert into %[1]v (%[2]v) values (cast('a' as varchar))",
		"insert into %[1]v (%[2]v) values ((select %[2]v from %[1]v))",
		"insert into %[1]v (%[2]v) values (%[3]v) returning (select %[2]v from %[1]v)",
	},
	"*stmt.Select": {
		"explain select * from %[1]v",
		"with recursive x as (select 1) select * from %[1]v",
		"select distinct count(*) from %[1]v",
		"select count(all %[2]v) from %[1]v",
		"select %[2]v x from %[1]v",
		"select main.%[1]v.%[2]v from %[1]v",
		"select (%[2]v) from %[1]v",
		"select %[2]v collate nocase from %[1]v",
		"select %[2]v isnull from %[1]v",
		"select * from %[1]v where %[2]v isnull",
		"select %[2]v from %[1]v where %[2]v not null",
		"select group_concat(%[2]v) from %[1]v",
		"select count(*) over (order by %[2]v) from %[1]v",
		"select count(*) over () + 1 from %[1]v",
		"select sum(%[2]v) over () from %[1]v",
		"select row_number() over () from %[1]v",
		"select row_number() over (order by %[2]v rows unbounded preceding) from %[1]v",
		"select * from %[1]v order by row_number() over (order by %[2]v)",
		"select true from %[1]v",
		"select %[2]v, false from %[1]v",
		"select [%[2]v] from %[1]v",
		"select distinct %[2]v from %[1]v group by %[2]v",
		"select %[2]v from %[1]v where 1",
		"select %[2]v from %[1]v, u",
		"select %[2]v where 1",
		"select %[2]v, from %[1]v",
		"select , %[2]v from %[1]v",
		"select * from main.%[1]v",
		"select * from %[1]v indexed by i",
		"select * from %[1]v not indexed",
		"select * from (%[1]v)",
		"select * from (select * from %[1]v order by %[2]v)",
		"select * from %[1]v, u",
		"select * from %[1]v join u",
		"select * from %[1]v natural join u",
		"select * from %[1]v left join u on 1",
		"select * from %[1]v where 1",
		"select * from %[1]v group by 1",
		"select * from %[1]v group by 1 having 1",
		"select * from %[1]v window w as ()",
		"select * from %[1]v order by 0x1",
		"select * from %[1]v limit 1 offset 1",
		"select * from %[1]v except select * from %[1]v",
		"select * from %[1]v; select 1",
		"select * from %[1]v where 1 is null",
		"select * from %[1]v where ? is ?",
		"select * from %[1]v where -? is null",
		"select * from %[1]v where null is null",
		"select * from %[1]v where ? is not 1",
		"select * from %[1]v where 1 is %[2]v",
		"select * from %[1]v where 1 = %[2]v || 1",
		"select * from %[1]v where %[2]v + 1 is null",
		"select * from %[1]v where 1 + 1 is null",
		"select * from %[1]v where (%[2]v) + 1 = 2",
		"select * from %[1]v where (1) = %[2]v",
		"select * from %[1]v where 1 = (%[2]v)",
		"select * from %[1]v where +1 = %[2]v",
		"select * from %[1]v where - -? = %[2]v",
		"select * from %[1]v where ?01 = %[2]v",
		"select * from %[1]v where true = %[2]v",
		"select * from %[1]v where 0x1 = %[2]v",
		"select * from %[1]v where 1 = %[2]v collate nocase",
		"select * from %[1]v where 1 < %[2]v < 2",
		"select * from %[1]v where 1 = %[2]v or %[2]v",
		"select * from %[1]v where 1 = %[2]v and",
		"select * from %[1]v where 1 =",
		"select * from %[1]v where %[2]v = (%[2]v)",
		"select * from %[1]v where %[2]v = 1 or (%[2]v)",
		"select * from %[1]v where %[2]v = 1 and %[2]v = 2 or not %[2]v = 3",
		"select * from %[1]v where not %[2]v = 1",
		"select * from %[1]v where (%[2]v = 1) = 1",
		"select * from %[1]v where %[2]v = (1)",
		"select * from %[1]v where %[2]v & 1 = 2",
		"select * from %[1]v where quote(%[2]v) = 'a'",
		"select * from %[1]v where %[2]v in (select %[2]v from %[1]v union select %[2]v from %[1]v)",
		"select * from %[1]v where %[2]v between 1 and 2",
		"select * from %[1]v where %[2]v like (select %[2]v from %[1]v)",
		"select * from %[1]v where %[2]v glob 'a'",
		"select * from %[1]v where %[2]v is 1",
		"select * from %[1]v where %[2]v is true",
		"select * from %[1]v where %[2]v is not false",
		"select * from %[1]v where %[2]v is distinct from null",
		"select * from %[1]v where %[2]v is not distinct from null",
		"select * from %[1]v where %[2]v collate nocase = 'a'",
		"select * from %[1]v where %[2]v = 'a' collate nocase",
		"select * from %[1]v where %[2]v = +1",
		"select * from %[1]v where %[2]v = - -?",
		"select * from %[1]v where %[2]v = ?01",
		"select * from %[1]v where %[2]v = true",
		"select * from %[1]v where %[2]v = 1 and",
		"select * from %[1]v where %[2]v",
		"select * from %[1]v where %[2]v = 1 returning *",
		"select %[2]v from %[1]v order by (1)",
		"select * from %[1]v order by +1",
		"select * from %[1]v order by -(1)",
		"select * from %[1]v order by %[2]v + 1",
		"select * from %[1]v order by (%[2]v)",
		"select * from %[1]v order by -%[2]v",
		"select * from %[1]v order by %[2]v collate nocase",
		"select * from %[1]v order by %[2]v asc desc",
		"select * from %[1]v order by %[2]v nulls first",
		"select * from %[1]v order by %[2]v desc nulls last",
		"select * from %[1]v order by %[2]v, %[2]v",
		"select * from %[1]v order by %[2]v asc, %[2]v desc",
		"select * from %[1]v order by '%[2]v'",
		"select * from %[1]v order by [%[2]v]",
		"select * from %[1]v order by ?",
		"select * from %[1]v order by null",
		"select * from %[1]v order by true",
		"select * from %[1]v order by",
		"select * from %[1]v order by %[2]v,",
		"select * from %[1]v order %[2]v",
		"select * from %[1]v order by %[2]v order by %[2]v",
		"select * from %[1]v group by %[2]v order by %[2]v",
		"select %[2]v from %[1]v union select %[2]v from %[1]v order by %[2]v + 1",
		"select * from %[1]v where %[2]v = 1 or not (%[2]v = 2) order by %[2]v",
		"select * from %[1]v order by %[2]v limit",
		"select * from %[1]v limit",
		"select * from %[1]v limit -1",
		"select * from %[1]v limit -0",
		"select * from %[1]v limit +1",
		"select * from %[1]v limit 1.5",
		"select * from %[1]v limit 1.0",
		"select * from %[1]v limit 1e2",
		"select * from %[1]v limit '5'",
		"select * from %[1]v limit x'05'",
		"select * from %[1]v limit null",
		"select * from %[1]v limit 0x5",
		"select * from %[1]v limit 9223372036854775808",
		"select * from %[1]v limit 1_0",
		"select * from %[1]v limit current_time",
		"select * from %[1]v limit true",
		"select * from %[1]v limit %[2]v",
		"select * from %[1]v limit 1 + 1",
		"select * from %[1]v limit (1)",
		"select * from %[1]v limit ?01",
		"select * from %[1]v limit #a",
		"select * from %[1]v limit -?",
		"select * from %[1]v limit 1, 1",
		"select * from %[1]v offset 1",
		"select * from %[1]v limit 1 order by %[2]v",
		"select * from %[1]v limit 1 limit 1",
		"select %[2]v from %[1]v where %[2]v = 1 order by %[2]v nulls first limit 1",
		"select %[2]v from %[1]v order by %[2]v limit 1 offset 0",
		"select * from %[1]v order by %[2]v limit 1; select 1",
		"select * from %[1]v where %[2]v = (select %[2]v from %[1]v where %[2]v = (select %[2]v from %[1]v))",
		"select * from %[1]v where %[2]v = (select %[2]v from %[1]v where (select %[2]v from %[1]v) < %[2]v)",
		"select * from %[1]v where %[2]v = (select %[2]v, %[2]v from %[1]v)",
		"select * from %[1]v where %[2]v = (select %[2]v, * from %[1]v)",
		"select * from %[1]v where %[2]v = (select *, %[2]v from %[1]v)",
		"select * from %[1]v where %[2]v = (select %[2]v + 1 from %[1]v)",
		"select * from %[1]v where %[2]v = (select lower(%[2]v) from %[1]v)",
		"select * from %[1]v where %[2]v = (select %[2]v as x from %[1]v)",
		"select * from %[1]v where %[2]v = (select distinct count(*) from %[1]v)",
		"select * from %[1]v where %[2]v = (select %[2]v from %[1]v union select %[2]v from %[1]v)",
		"select * from %[1]v where %[2]v = (select %[2]v from %[1]v union all select 1)",
		"select * from %[1]v where %[2]v = (select %[2]v from %[1]v group by %[2]v + 1)",
		"select * from %[1]v where %[2]v = (select %[2]v from %[1]v limit 1 offset 1)",
		"select * from %[1]v where %[2]v = (select %[2]v from %[1]v where main.%[1]v.%[2]v = 1)",
		"select * from %[1]v where %[2]v = (select %[2]v from %[1]v where %[2]v = 1 or not %[2]v = 2)",
		"select * from %[1]v where %[2]v = (select %[2]v from (select %[2]v from %[1]v))",
		"select * from %[1]v where %[2]v = (select %[2]v from %[1]v, u)",
		"select * from %[1]v where %[2]v = (select %[2]v from main.%[1]v)",
		"select * from %[1]v where %[2]v = (with x as (select 1) select %[2]v from %[1]v)",
		"select * from %[1]v where %[2]v = (values (1))",
		"select * from %[1]v where %[2]v = (select %[2]v)",
		"select * from %[1]v where %[2]v = (select 1)",
		"select * from %[1]v where %[2]v = ((select %[2]v from %[1]v))",
		"select * from %[1]v where %[2]v = -(select %[2]v from %[1]v)",
		"select * from %[1]v where %[2]v = +(select %[2]v from %[1]v)",
		"select * from %[1]v where %[2]v = (select %[2]v from %[1]v) collate nocase",
		"select * from %[1]v where %[2]v = (select %[2]v from %[1]v) = 1",
		"select * from %[1]v where %[2]v in (select %[2]v from %[1]v union select %[2]v from %[1]v)",
		"select * from %[1]v where %[2]v not in (select %[2]v from %[1]v union select %[2]v from %[1]v)",
		"select * from %[1]v where not (not exists (select %[2]v from %[1]v))",
		"select * from %[1]v where (select %[2]v from %[1]v)",
		"select * from %[1]v where (select %[2]v from %[1]v) is 1",
		"select * from %[1]v where ? is (select %[2]v from %[1]v)",
		"select * from %[1]v where -(select %[2]v from %[1]v) = (select %[2]v from %[1]v)",
		"select * from %[1]v where %[2]v is (select %[2]v from %[1]v)",
		"select * from %[1]v where %[2]v = (select %[2]v from %[1]v",
		"select * from %[1]v where %[2]v = (select %[2]v from %[1]v))",
		"select * from %[1]v where %[2]v = ()",
		"select (select %[2]v from %[1]v) + 1 from %[1]v",
		"select * from %[1]v order by (select %[2]v from %[1]v)",
		"select * from %[1]v limit (select 1)",
		"select * from %[1]v where %[2]v = (select %[2]v from %[1]v) or (%[2]v) = 1",
		"select * from %[1]v where %[2]v = (select %[2]v from %[1]v where %[2]v = ?01)",
	},
	"*stmt.Update": {
		"explain update %[1]v set %[2]v = %[3]v",
		"explain query plan update %[1]v set %[2]v = %[3]v",
		"with x as (select 1) update %[1]v set %[2]v = %[3]v",
		"update or replace %[1]v set %[2]v = %[3]v",
		"update or ignore %[1]v set %[2]v = %[3]v",
		"update or abort %[1]v set %[2]v = %[3]v",
		"update or fail %[1]v set %[2]v = %[3]v",
		"update or rollback %[1]v set %[2]v = %[3]v",
		"update main.%[1]v set %[2]v = %[3]v",
		"update temp.%[1]v set %[2]v = %[3]v",
		"update %[1]v as x set %[2]v = %[3]v",
		"update %[1]v indexed by i set %[2]v = %[3]v",
		"update %[1]v not indexed set %[2]v = %[3]v",
		"update %[1]v set %[2]v = %[3]v, %[2]v = %[3]v",
		"update %[1]v set %[2]v = %[3]v, w = 1, %[2]v = 2",
		"update %[1]v set (%[2]v) = (%[3]v)",
		"update %[1]v set (%[2]v, w) = (%[3]v, 1)",
		"update %[1]v set w = 1, (%[2]v) = %[3]v",
		"update %[1]v set %[2]v = %[3]v from u",
		"update %[1]v set %[2]v = %[3]v from u where u.w = 1",
		"update %[1]v set %[2]v = %[3]v returning %[2]v x",
		"update %[1]v set %[2]v = %[3]v returning sign(%[2]v)",
		"update %[1]v set %[2]v = %[3]v returning (%[2]v)",
		"update %[1]v set %[2]v = %[3]v where %[2]v = 1 returning %[2]v, exists (select %[2]v from %[1]v)",
		"update %[1]v set %[2]v = %[3]v where %[2]v = 1 returning %[2]v = 1 or %[2]v = 2",
		"update %[1]v set %[2]v = %[3]v returning %[2]v where %[2]v = 1",
		"update or replace %[1]v set %[2]v = %[3]v returning *",
		"update %[1]v set %[2]v = %[3]v limit 1",
		"update %[1]v set %[2]v = %[3]v order by %[2]v",
		"update %[1]v set %[2]v = %[3]v where %[2]v = 1 order by %[2]v limit 1",
		"update %[1]v set %[2]v = %[3]v || 1",
		"update %[1]v set %[2]v = %[2]v / 0",
		"update %[1]v set %[2]v = %[2]v + null",
		"update %[1]v set %[2]v = ((%[2]v + 1))",
		"update %[1]v set %[2]v = %[2]v - 9223372036854775808",
		"update %[1]v set %[2]v = (%[3]v)",
		"update %[1]v set %[2]v = - (%[3]v)",
		"update %[1]v set %[2]v = +%[3]v",
		"update %[1]v set %[2]v = (%[2]v)",
		"update %[1]v set %[2]v = %[1]v.%[2]v",
		`update %[1]v set %[2]v = %[1]v."a"`,
		"update %[1]v set %[2]v = ?01",
		"update %[1]v set %[2]v = #a",
		"update %[1]v set %[2]v = - -?",
		"update %[1]v set %[2]v = true",
		"update %[1]v set %[2]v = %[3]v collate binary",
		"update %[1]v set %[2]v = %[3]v || null",
		"update %[1]v set %[2]v = %[3]v is null",
		"update %[1]v set %[2]v = quote(%[3]v)",
		"update %[1]v set %[2]v = (select 1)",
		"update %[1]v set %[2]v = (select %[2]v from %[1]v) + 1",
		"update %[1]v set %[2]v = %[3]v where %[2]v = (select %[2]v from %[1]v where %[2]v = (select 1))",
		"update %[1]v set %[2]v = %[3]v where %[2]v = (select %[2]v, %[2]v from %[1]v)",
		"update %[1]v set %[2]v = %[3]v where %[2]v in (select %[2]v from %[1]v union select %[2]v from %[1]v)",
		"update %[1]v set %[2]v = %[3]v returning (select %[2]v from %[1]v)",
		"update %[1]v set %[2]v = default",
		"update %[1]v set %[2]v <> %[3]v",
		"update %[1]v set %[1]v.%[2]v = %[3]v",
		"update %[1]v set [%[2]v] = %[3]v",
		"update %[1]v set '%[2]v' = %[3]v",
		"update %[1]v set %[2]v = %[3]v,",
		"update %[1]v set , %[2]v = %[3]v",
		"update %[1]v set",
		"update %[1]v %[2]v = %[3]v",
		"update %[1]v set %[2]v = %[3]v where",
		"update %[1]v set %[2]v = %[3]v where %[2]v",
		"update %[1]v set %[2]v = %[3]v where 1",
		"update %[1]v set %[2]v = %[3]v where ? is 1",
		"update %[1]v set %[2]v = %[3]v where 1 is null",
		"update %[1]v set %[2]v = %[3]v where (1) = %[2]v",
		"update %[1]v set %[2]v = %[3]v where 1 = %[1]v.%[2]v",
		"update %[1]v set %[2]v = %[3]v where 1 = %[2]v or %[2]v",
		"update %[1]v set %[2]v = %[3]v where %[2]v = 1 or (%[2]v)",
		"update %[1]v set %[2]v = %[3]v where not %[2]v = 1",
		"update %[1]v set %[2]v = %[3]v where %[1]v.%[2]v = 1",
		"update %[1]v set %[2]v = %[3]v where %[2]v isnull",
		"update %[1]v set %[2]v = %[3]v where %[2]v is 1",
		"update %[1]v set %[2]v = %[3]v where %[2]v in (select %[2]v from %[1]v union select %[2]v from %[1]v)",
		"update %[1]v set %[2]v = %[3]v where %[2]v = (w)",
		"update %[1]v set %[2]v = %[3]v where %[2]v = 1 and",
		"update %[1]v set %[2]v = %[3]v; select 1",
	},
	"*stmt.Delete": {
		"explain delete from %[1]v",
		"explain query plan delete from %[1]v where %[2]v = %[3]v",
		"with x as (select 1) delete from %[1]v",
		"delete from main.%[1]v",
		"delete from temp.%[1]v where %[2]v = %[3]v",
		"delete from %[1]v as x",
		"delete from %[1]v as x where x.%[2]v = %[3]v",
		"delete from %[1]v indexed by i",
		"delete from %[1]v not indexed where %[2]v = %[3]v",
		"delete from %[1]v returning %[1]v.*",
		"delete from %[1]v returning %[2]v collate nocase",
		"delete from %[1]v where %[2]v = %[3]v returning (%[2]v)",
		"delete from %[1]v where %[2]v = %[3]v returning cast(%[3]v as char)",
		"delete from %[1]v returning * where %[2]v = %[3]v",
		"delete from %[1]v returning",
		"delete from %[1]v limit 1",
		"delete from %[1]v order by %[2]v",
		"delete from %[1]v where %[2]v = %[3]v order by %[2]v limit 1",
		"delete %[1]v",
		"delete from %[1]v, u",
		"delete from (%[1]v)",
		"delete from %[1]v where",
		"delete from %[1]v where %[2]v",
		"delete from %[1]v where 1",
		"delete from %[1]v where ? is not 1",
		"delete from %[1]v where 1 + %[3]v is null",
		"delete from %[1]v where -? is null",
		"delete from %[1]v where %[3]v = ~%[2]v",
		"delete from %[1]v where %[3]v = %[2]v or not %[3]v = %[2]v",
		"delete from %[1]v where %[2]v = %[3]v or not %[2]v = %[3]v",
		"delete from %[1]v where not %[2]v = %[3]v",
		"delete from %[1]v where (%[2]v = %[3]v) = 1",
		"delete from %[1]v where %[2]v = %[3]v || 1",
		"delete from %[1]v where %[2]v = +%[3]v",
		"delete from %[1]v where %[2]v = ?01",
		"delete from %[1]v where %[2]v = - -?",
		"delete from %[1]v where %[2]v = true",
		"delete from %[1]v where %[2]v in (select %[2]v from %[1]v union select %[2]v from %[1]v)",
		"delete from %[1]v where %[2]v between %[3]v and %[3]v",
		"delete from %[1]v where %[2]v like 'a' collate nocase",
		"delete from %[1]v where %[2]v = (%[2]v)",
		"delete from %[1]v where %[1]v.%[2]v = %[3]v",
		"delete from %[1]v where %[2]v is %[3]v",
		"delete from %[1]v where %[2]v is distinct from null",
		"delete from %[1]v where %[2]v notnull",
		"delete from %[1]v where %[2]v = %[3]v collate binary",
		"delete from %[1]v where %[2]v = %[3]v and",
		"delete from %[1]v where %[2]v = %[3]v, %[2]v = %[3]v",
		"delete from %[1]v where %[2]v = (select %[2]v from %[1]v where (select 1) = %[2]v)",
		"delete from %[1]v where %[2]v = (select * from %[1]v union select 1)",
		"delete from %[1]v where %[2]v = -(select %[2]v from %[1]v)",
		"delete from %[1]v where not (not exists (select %[2]v from %[1]v))",
		"delete from %[1]v returning (select %[2]v from %[1]v)",
		"delete from %[1]v; select 1",
	},
	"*stmt.DropTable": {
		"explain drop table %[1]v",
		"drop table %[1]v if exists",
		"drop table if not exists %[1]v",
		"drop table if %[1]v",
		"drop table if exists if exists %[1]v",
		"drop table if exists main.%[1]v",
		"drop view if exists %[1]v",
		"explain drop table if exists %[1]v",
		"drop table main.%[1]v",
		"drop table temp.%[1]v",
		"drop view %[1]v",
		"drop trigger %[1]v",
		"drop table %[1]v; select 1",
	},
	"*stmt.CreateIndex": {
		"explain create index %[3]v on %[1]v (%[2]v)",
		"explain query plan create index %[3]v on %[1]v (%[2]v)",
		"create unique index %[3]v on %[1]v (%[2]v) where %[2]v > 0",
		"create if not exists index %[3]v on %[1]v (%[2]v)",
		"create index if exists %[3]v on %[1]v (%[2]v)",
		"create index if not %[3]v on %[1]v (%[2]v)",
		"create index if not exists if not exists %[3]v on %[1]v (%[2]v)",
		"create index if not exists main.%[3]v on %[1]v (%[2]v)",
		"create unique index if not exists %[3]v on %[1]v (%[2]v + 1)",
		"create index if not exists %[3]v on %[1]v (%[2]v) where %[2]v > 0",
		"create index %[3]v on if not exists %[1]v (%[2]v)",
		"create index if not exists if on %[1]v (%[2]v)",
		"create temp index %[3]v on %[1]v (%[2]v)",
		"create index main.%[3]v on %[1]v (%[2]v)",
		"create index temp.%[3]v on %[1]v (%[2]v)",
		"create index %[3]v on main.%[1]v (%[2]v)",
		"create index %[3]v on %[1]v (%[2]v) where %[2]v > 0",
		"create index %[3]v on %[1]v (%[2]v) where %[2]v is not null",
		"create index %[3]v on %[1]v (%[2]v collate nocase)",
		"create index %[3]v on %[1]v (%[2]v collate binary desc)",
		"create index %[3]v on %[1]v (%[2]v nulls first)",
		"create index %[3]v on %[1]v (%[2]v desc nulls last)",
		"create index %[3]v on %[1]v (%[2]v + 1)",
		"create index %[3]v on %[1]v (-%[2]v)",
		"create index %[3]v on %[1]v ((%[2]v))",
		"create index %[3]v on %[1]v (%[1]v.%[2]v)",
		"create index %[3]v on %[1]v (main.%[1]v.%[2]v)",
		"create index %[3]v on %[1]v (lower(%[2]v))",
		"create index %[3]v on %[1]v (%[2]v, %[2]v)",
		"create index %[3]v on %[1]v (%[2]v asc, %[2]v desc)",
		"create index %[3]v on %[1]v ('%[2]v')",
		"create index %[3]v on %[1]v ([%[2]v])",
		"create index %[3]v on %[1]v (1)",
		"create index %[3]v on %[1]v (null)",
		"create index %[3]v on %[1]v (true)",
		"create index %[3]v on %[1]v (?)",
		"create index %[3]v on %[1]v (current_time)",
		"create index %[3]v on %[1]v ()",
		"create index %[3]v on %[1]v",
		"create index %[3]v on %[1]v (%[2]v,)",
		"create index %[3]v on %[1]v (%[2]v) desc",
		"create index %[3]v on %[1]v (%[2]v asc desc)",
		"create index %[3]v (%[2]v)",
		"create index on %[1]v (%[2]v)",
		"create index %[3]v on %[1]v (%[2]v); select 1",
	},
	"*stmt.DropIndex": {
		"explain drop index %[3]v",
		"explain query plan drop index %[3]v",
		"drop index %[3]v if exists",
		"drop index if not exists %[3]v",
		"drop index if %[3]v",
		"drop index if exists if exists %[3]v",
		"drop index if exists main.%[3]v",
		"explain drop index if exists %[3]v",
		"drop index main.%[3]v",
		"drop index temp.%[3]v",
		"drop index %[3]v on %[1]v",
		"drop index %[3]v, %[3]v",
		"drop index",
		"reindex %[3]v",
		"analyze %[3]v",
		"drop index %[3]v; select 1",
	},
	"*stmt.AddColumn": {
		"explain alter table %[1]v add %[2]v int",
		"explain query plan alter table %[1]v add %[2]v int",
		"alter table main.%[1]v add %[2]v int",
		"alter table temp.%[1]v add column %[2]v int",
		"alter table if exists %[1]v add %[2]v int",
		"alter table %[1]v add column if not exists %[2]v int",
		"alter table %[1]v add column %[2]v",
		"alter table %[1]v add column %[2]v any",
		"alter table %[1]v add column %[2]v varchar(10)",
		"alter table %[1]v add column '%[2]v' int",
		"alter table %[1]v add column [%[2]v] int",
		"alter table %[1]v add column %[2]v int unique",
		"alter table %[1]v add column %[2]v int not null unique default 1",
		"alter table %[1]v add column %[2]v int check (%[2]v > 0)",
		"alter table %[1]v add column %[2]v int references %[1]v",
		"alter table %[1]v add column %[2]v int as (1)",
		"alter table %[1]v add column %[2]v int generated always as (1) stored",
		"alter table %[1]v add column %[2]v text collate nocase",
		"alter table %[1]v add column %[2]v int null",
		"alter table %[1]v add column %[2]v int constraint c not null",
		"alter table %[1]v add column %[2]v int not null on conflict ignore",
		"alter table %[1]v add column %[2]v int primary key autoincrement",
		"alter table %[1]v add column %[2]v int primary key desc",
		"alter table %[1]v add column %[2]v int default 'x'",
		"alter table %[1]v add column %[2]v int default +1",
		"alter table %[1]v add column %[2]v int default (- -1)",
		"alter table %[1]v add column %[2]v int default",
		"alter table %[1]v add column %[2]v int, w int",
		"alter table %[1]v add column %[2]v int, add column w int",
		"alter table %[1]v add (%[2]v int)",
		"alter table %[1]v add column",
		"alter table %[1]v add",
		"alter table %[1]v",
		"alter table %[1]v add column %[2]v int -- x",
		"alter table %[1]v add column %[2]v int /* x",
		"alter table %[1]v add column %[2]v int /*;",
		"alter table %[1]v add column %[2]v int -- x\n;",
		"alter table %[1]v add column %[2]v int /* x */ --\n ; ",
		"alter table %[1]v rename to 'u'",
		"alter table %[1]v rename to s4ql_u",
		"alter table %[1]v rename column %[2]v to [w]",
		"alter table %[1]v rename %[2]v to ''",
		"alter table %[1]v drop constraint c",
		"alter table %[1]v alter column %[2]v set not null",
		"alter table %[1]v alter %[2]v drop not null",
		"alter table %[1]v alter column %[2]v set default 1",
		"alter table %[1]v alter column %[2]v type text",
		"alter table %[1]v add constraint c check (%[2]v > 0)",
		"alter table %[1]v add check (%[2]v > 0)",
		"alter table %[1]v add primary key (%[2]v)",
		"alter table %[1]v add constraint c unique (%[2]v)",
		"alter table %[1]v add foreign key (%[2]v) references %[1]v",
		"alter table %[1]v add column %[2]v int; select 1",
	},
}

// TestGenerate_nearMisses checks that no near miss of a statement of the generator of slice 1 is
// supported: each is a syntax error as in SQLite, or not supported.
func TestGenerate_nearMisses(t *testing.T) {
	n := *generatedCount / 10
	if slow() {
		n /= 10
	}
	// The forms of the near misses write the value of an insert themselves, so the generator writes no
	// parameter, and no expression, whose text would be a value of the forms.
	g := newGenerator(t, *seed+3)
	g.Parameters = 0
	g.Expression = 0
	c := counts{}
	for range n {
		src, s := g.Statement()
		// The column of a form is the primary key of a create table, and the first column that an
		// insert or a select names, or v.
		table, column, value, typ := "", "v", "", ""
		switch s := s.(type) {
		case *stmt.CreateTable:
			key := s.Columns[s.Key()[0]]
			table, column, typ = s.Table.Raw, key.Name.Raw, key.Type.String()
		case *stmt.Insert:
			table, value = s.Table.Raw, src[s.Values[0].Span.Start:s.Values[0].Span.End]
			if s.Columns != nil {
				column = s.Columns[0].Raw
			}
		case *stmt.Select:
			table = s.Table.Raw
			if s.Columns != nil {
				column = s.Columns[0].Raw
			}
		case *stmt.Update:
			a := s.Set[0]
			table, column, value = s.Table.Raw, a.Column.Raw, src[a.Value.Span.Start:a.Value.Span.End]
		case *stmt.Delete:
			table, value = s.Table.Raw, "1"
			if s.Where != nil {
				column = s.Where[0].Column.Raw
			}
		case *stmt.DropTable:
			table = s.Table.Raw
		case *stmt.CreateIndex:
			table, column, value = s.Table.Raw, s.Columns[0].Name.Raw, s.Index.Raw
		case *stmt.DropIndex:
			table, value = "t", s.Index.Raw
		case *stmt.AddColumn:
			table, column = s.Table.Raw, s.Column.Name.Raw
		}
		for _, form := range nearMisses[fmt.Sprintf("%T", s)] {
			src := fmt.Sprintf(form, table, column, value, typ)
			o, _ := verify(t, src)
			if o == supported {
				t.Fatalf("%q, a near miss of slice 1, is supported", src)
			}
			c[o]++
		}
	}
	t.Logf("%v near misses: %v", c[syntaxError]+c[notSupported]+c[syntaxNotSaid]+c[notSupportedNotSaid], c)
	excused(t, c, 0, 1970)
}
