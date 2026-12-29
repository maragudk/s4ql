package stmt_test

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"math/big"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/oracle"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/sql/token"
	"maragu.dev/s4ql/internal/sqlite"
	"maragu.dev/s4ql/internal/sqlite/clockvfs"
)

// db is a new in-memory database of SQLite, for one check.
type db struct {
	t            testing.TB
	c            *sqlite.Conn
	stepLimit    int
	resultBudget int
	defaultLimit func(col string) int
}

// Memory bounds for one input of the reference checks:
//   - [resultBudget] (4 MiB) caps the Go memory of the rows collected by one [db.run] call
//     (16 bytes per cell plus text/blob payload bytes). When the next cell would exceed it,
//     [db.run] stops stepping and returns the rows read so far with [errBudgetExceeded], so
//     every row within the budget is still compared and only what is over the budget is left out.
//   - [exprStepLimit] sets SQLITE_LIMIT_LENGTH during stepping, which SQLite enforces on both
//     each computed value and each ORDER BY sorter record:
//   - statements calling randomblob use [stmttest.LengthLimit] (1,000 bytes), so one row of
//     up to 2,000 columns is at most 2 MB inside SQLite and an ORDER BY sorter of up to 100
//     rows is at most 100 KB;
//   - statements without randomblob use up to 1 MiB per value, capped at 2 MiB / cols so one
//     computed row inside SQLite is at most 2 MiB (and row 0 fits under [resultBudget]), and
//     capped at 8 MiB / rows so an ORDER BY sorter of up to 100 rows is at most 8 MiB, floored
//     at [stmttest.LengthLimit] (1,000 bytes).
//   - Stored-column queries without expressions run with [resultBudget] alone, stopping mid-row if
//     projected stored literals exceed 4 MiB. Across one check (at most two results in flight plus
//     hex formatting in [showRows]), peak memory for one input stays bounded to ~25 MiB regardless
//     of column count, row count, randomblob length, or nested hex/concatenation depth.
const resultBudget = 4 << 20

var errBudgetExceeded = errors.New("result budget exceeded")

// exprStepLimit gives the SQLITE_LIMIT_LENGTH for stepping a statement or expression of cols
// result columns over at most rows table rows (and whether it has ORDER BY).
func exprStepLimit(random bool, cols, rows int, ordered bool) int {
	if random {
		return stmttest.LengthLimit
	}
	limit := min(1<<20, (2<<20)/max(1, cols))
	if ordered {
		limit = min(limit, (8<<20)/max(1, rows))
	}
	return max(stmttest.LengthLimit, limit)
}

// leaves of the conditions where, in the order of the text: each that is no OR, and those of the sides
// of each OR.
func leaves(where []stmt.Condition) []stmt.Condition {
	var flat []stmt.Condition
	for _, c := range where {
		if c.Operator != stmt.OpOr {
			flat = append(flat, c)
		}
		for _, side := range c.Sides {
			flat = append(flat, leaves(side)...)
		}
	}
	return flat
}

// hasRandomblob reports whether any expression of s (or its subqueries) calls randomblob.
func hasRandomblob(s stmt.Statement) bool {
	inWhere := func(where []stmt.Condition) bool {
		for _, c := range leaves(where) {
			if slices.ContainsFunc(conditionExpressions(c), stmt.Expression.Random) {
				return true
			}
		}
		return false
	}
	inSet := func(set []stmt.Assignment) bool {
		for _, a := range set {
			if a.Value.Expression.Random() {
				return true
			}
		}
		return false
	}
	inSubs := func(subs []stmt.Select) bool {
		for i := range subs {
			if hasRandomblob(&subs[i]) {
				return true
			}
		}
		return false
	}
	if slices.ContainsFunc(returningOf(s).Results, func(r stmt.ResultColumn) bool { return r.Value.Expression.Random() }) {
		return true
	}
	switch s := s.(type) {
	case *stmt.CreateTable:
		for _, c := range s.Columns {
			if c.Default.Expression.Random() {
				return true
			}
		}
	case *stmt.Select:
		for _, r := range s.Results {
			if r.Value.Expression.Random() {
				return true
			}
		}
		for _, c := range s.OrderBy {
			if c.Expression.Random() {
				return true
			}
		}
		return slices.ContainsFunc(s.Having, stmt.Expression.Random) || inWhere(s.Where) || inSubs(s.Subqueries)
	case *stmt.Update:
		return inSet(s.Set) || inWhere(s.Where) || inSubs(s.Subqueries)
	case *stmt.Delete:
		return inWhere(s.Where) || inSubs(s.Subqueries)
	case *stmt.Insert:
		return slices.ContainsFunc(valueExpressions(s), stmt.Expression.Random) || inSet(s.Conflict.Set) || inWhere(s.Conflict.Where)
	}
	return false
}

// isTooBig reports whether err is SQLite's `string or blob too big` (SQLITE_TOOBIG, code 18).
func isTooBig(err error) bool {
	e, ok := errors.AsType[*sqlite.Error](err)
	return ok && e.Code == 18 && e.Message == "string or blob too big"
}

// isStepError reports the stepping error of an integer sum, which abs of the smallest integer has too, of
// LIKE, or of -> and ->> on a text that is no JSON. The checks still require the same error and rows from
// the text and the parsed tree.
func isStepError(err error) bool {
	e, ok := errors.AsType[*sqlite.Error](err)
	return ok && e.Code == 1 && slices.Contains([]string{"integer overflow", "ESCAPE expression must be a single character", "LIKE or GLOB pattern too complex", "malformed JSON"}, e.Message)
}

// withLimit sets SQLITE_LIMIT_LENGTH to limit for stepping, returning a function that restores
// SQLite's default limit of 1,000,000,000 bytes, or a no-op if limit is 0.
func (d *db) withLimit(sql string, limit int) func() {
	if limit == 0 {
		return func() {}
	}
	if err := d.c.SetLengthLimit(limit); err != nil {
		d.t.Fatalf("%q: SetLengthLimit(%v): %v", sql, limit, err)
	}
	return func() {
		if err := d.c.SetLengthLimit(1_000_000_000); err != nil {
			d.t.Fatalf("%q: reset SetLengthLimit: %v", sql, err)
		}
	}
}

// open a new in-memory database, which is closed when the test ends.
func open(t testing.TB) *db {
	t.Helper()
	d := openUnmanaged(t)
	t.Cleanup(func() { _ = d.c.Close() })
	return d
}

// clock of every database of the tests: the name of a VFS whose clock stands still, so that a
// statement that reads 'now' gives the same value whenever it runs. It is never closed.
var clock = sync.OnceValue(func() string {
	v, err := clockvfs.New(time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC))
	if err != nil {
		panic(err)
	}
	return v.Name()
})

// openUnmanaged opens a new in-memory database, which the caller closes. Its randomblob gives bytes
// that are a function of their number, so that a statement and its canonical text give the same
// value.
func openUnmanaged(t testing.TB) *db {
	t.Helper()
	c, err := sqlite.OpenVFS(":memory:", clock())
	is.NotError(t, err)
	is.NotError(t, c.AddTestRandomblob())
	return &db{t: t, c: c}
}

// exec the first statement of sql to its end, as SQLite reads it, with args bound to its parameters
// by position, and give its error.
func (d *db) exec(sql string, args ...int64) error {
	s, _, err := d.c.PrepareFirst(sql)
	if err != nil {
		return err
	}
	if s == nil {
		return errors.New("no statement")
	}
	for i, a := range args {
		if err := s.BindInt64(i+1, a); err != nil {
			_ = s.Finalize()
			return err
		}
	}
	defer d.withLimit(sql, d.stepLimit)()
	for {
		ok, err := s.Step()
		if err != nil {
			_ = s.Finalize()
			return err
		}
		if !ok {
			return s.Finalize()
		}
	}
}

// must exec the first statement of sql, with args, without an error.
func (d *db) must(sql string, args ...int64) {
	d.t.Helper()
	if err := d.exec(sql, args...); err != nil {
		d.t.Fatalf("%q: %v", sql, err)
	}
}

// parameters of the first statement of sql, as SQLite counts them when it prepares the statement on
// this database: the largest index that sqlite3_bind_int64 takes, which refuses the next one with
// SQLITE_RANGE. sqlite3_bind_parameter_count gives the same, and the binding has no call for it.
func (d *db) parameters(sql string) int {
	d.t.Helper()
	s, _, err := d.c.PrepareFirst(sql)
	if err != nil {
		d.t.Fatalf("%q: %v", sql, err)
	}
	defer func() { _ = s.Finalize() }()
	for i := 1; ; i++ {
		err := s.BindInt64(i, 0)
		if err == nil {
			continue
		}
		var e *sqlite.Error
		if !errors.As(err, &e) || e.Code != 25 {
			d.t.Fatalf("%q: bind of parameter %v: %v", sql, i, err)
		}
		return i - 1
	}
}

// query the rows of sql, with args bound as text, each value as its type and its text, and the names
// of the result columns.
func (d *db) query(sql string, args ...string) ([]string, [][]string) {
	d.t.Helper()
	s, _, err := d.c.PrepareFirst(sql)
	if err != nil {
		d.t.Fatalf("%q: %v", sql, err)
	}
	defer func() { _ = s.Finalize() }()
	for i, a := range args {
		is.NotError(d.t, s.BindText(i+1, a))
	}
	var names []string
	for i := range s.ColumnCount() {
		names = append(names, s.ColumnName(i))
	}
	var rows [][]string
	for {
		ok, err := s.Step()
		if err != nil {
			d.t.Fatalf("%q: %v", sql, err)
		}
		if !ok {
			return names, rows
		}
		var row []string
		for i := range s.ColumnCount() {
			row = append(row, fmt.Sprintf("%v:%v", s.ColumnType(i), s.ColumnText(i)))
		}
		rows = append(rows, row)
	}
}

// schema of the database as SQLite records it, apart from the text of each statement: every object
// of sqlite_schema, and of each table its options, its columns, and its indexes and their columns.
// The default of a column is the value that SQLite gives the text it keeps for it, which differs
// from one spelling of the literal to another.
func (d *db) schema() string {
	d.t.Helper()
	var b strings.Builder
	_, objects := d.query("select type, name, tbl_name from sqlite_schema order by name")
	fmt.Fprintln(&b, "objects", objects)
	for _, o := range objects {
		if o[0] != "text:table" {
			continue
		}
		name := strings.TrimPrefix(o[1], "text:")
		_, list := d.query("select * from pragma_table_list where schema = 'main' and name = ?", name)
		_, columns := d.query("select * from pragma_table_xinfo(?)", name)
		for _, c := range columns {
			if text, ok := strings.CutPrefix(c[4], "text:"); ok {
				limit := 0
				if d.defaultLimit != nil {
					limit = d.defaultLimit(strings.TrimPrefix(c[1], "text:"))
				}
				v, err := d.tryValue("select "+text+" as d", limit)
				if isTooBig(err) {
					c[4] = "default " + err.Error()
					continue
				}
				if err != nil {
					d.t.Fatalf("%q: %v", "select "+text, err)
				}
				c[4] = "default " + show(v)
			}
		}
		_, indexes := d.query("select * from pragma_index_list(?)", name)
		fmt.Fprintln(&b, "table", list, "columns", columns, "indexes", indexes)
		for _, ix := range indexes {
			_, cols := d.query("select * from pragma_index_xinfo(?)", strings.TrimPrefix(ix[1], "text:"))
			fmt.Fprintln(&b, "index", ix[1], cols)
		}
		if _, keys := d.query("select * from pragma_foreign_key_list(?)", name); len(keys) > 0 {
			fmt.Fprintln(&b, "foreign keys", keys)
		}
	}
	return b.String()
}

// snapshot of the database: its [db.schema] and the text that sqlite_schema keeps of each object, so
// that two snapshots are the same only if a statement between them changed nothing.
func (d *db) snapshot() string {
	d.t.Helper()
	_, kept := d.query("select type, name, sql from sqlite_schema order by name")
	return d.schema() + fmt.Sprintln("kept", kept)
}

// nothing requires that src runs on d without an error and changes nothing of its schema, as SQLite
// does for IF NOT EXISTS when the object exists and for IF EXISTS when it does not.
func (d *db) nothing(src string) {
	d.t.Helper()
	before := d.snapshot()
	d.must(src)
	if after := d.snapshot(); after != before {
		d.t.Fatalf("%q: SQLite changes\n%v\nto\n%v", src, before, after)
	}
}

// tables of the database: the names of the tables in sqlite_schema, in order.
func (d *db) tables() []string {
	d.t.Helper()
	_, rows := d.query("select name from sqlite_schema where type = 'table' order by name")
	var names []string
	for _, r := range rows {
		names = append(names, strings.TrimPrefix(r[0], "text:"))
	}
	return names
}

// quote a name in double quotes.
func quote(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// swapCase of the ASCII letters of s, which SQLite takes for the same name.
func swapCase(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case 'a' <= r && r <= 'z':
			return r - 'a' + 'A'
		case 'A' <= r && r <= 'Z':
			return r - 'A' + 'a'
		}
		return r
	}, s)
}

// createFor a table named table with a column named column, as slice 1 creates it.
func createFor(table, column string) string {
	return createTyped(table, column, stmt.TypeInt)
}

// createTyped a table named table with a column named column of the type typ.
func createTyped(table, column string, typ stmt.Type) string {
	return createColumns(table, []stmt.Column{{Name: stmt.Name{Value: column}, Type: typ, PrimaryKey: true}})
}

// createColumns of a table named table with the columns, by the values of their names, in the
// canonical form: every name in double quotes, NOT NULL after PRIMARY KEY, and DEFAULT after both,
// with the canonical literal of its value, or with its expression in parentheses, as
// [canonicalExpression] writes it. A default that is not constant is a column that no table has, and
// || ? for each of its parameters, which is not constant either and has as many parameters. Those of keys that
// are of a column stand with it, as [columnText] says.
func createColumns(table string, columns []stmt.Column, keys ...stmt.ForeignKey) string {
	var defs []string
	for _, c := range columns {
		defs = append(defs, columnText(c, keys...))
	}
	return fmt.Sprintf("create table %v (%v) strict, without rowid", quote(table), strings.Join(defs, ", "))
}

// columnText of the column c in the canonical form, as [createColumns] says, with those of the keys that are
// of the column, before its default or after it as in the text, since SQLite gives the first error of the two.
func columnText(c stmt.Column, keys ...stmt.ForeignKey) string {
	references := func(before bool) string {
		text := ""
		for _, k := range keys {
			if k.OfColumn && k.Columns[0] == c.Name && k.Offset < c.Default.Span.Start == before {
				text += referencesText(k)
			}
		}
		return text
	}
	def := quote(c.Name.Value) + " " + c.Type.String()
	if c.PrimaryKey {
		def += " primary key"
	}
	if c.NotNull {
		def += " not null"
	}
	def += references(true)
	switch {
	case c.Default.Value != nil:
		def += " default " + literal(c.Default.Value)
	case c.Default.Expression.Present():
		def += " default (" + canonicalExpression(c.Default.Expression) + ")"
	case c.Default.NotConstant:
		def += ` default ("s4ql no column"` + strings.Repeat(" || ?", c.Default.Parameters) + ")"
	}
	return def + references(false)
}

// referencesText is the part of the canonical form of the key from its REFERENCES on. The name of the parent
// is as it is written, since SQLite's error for a wrong number of columns prints it so.
func referencesText(k stmt.ForeignKey) string {
	return fmt.Sprintf(" references %v (%v) on update %v on delete %v", k.Parent.Raw, quoteNames(k.ParentColumns), strings.ToLower(k.OnUpdate.String()), strings.ToLower(k.OnDelete.String()))
}

// createKeyed is the canonical text of s, as [createColumns] writes one whose key a column says. The names
// of a table constraint PRIMARY KEY and of UNIQUE stay as they are written, since SQLite's error for one
// that the table does not have says whether it has quotes. In a table with a constraint UNIQUE, the key
// and every UNIQUE are constraints of the table, in the order of their indexes. A FOREIGN KEY of the table
// comes before the first of them that is after it in the text, or last.
func createKeyed(s *stmt.CreateTable) string {
	keys := slices.DeleteFunc(slices.Clone(s.ForeignKeys), func(k stmt.ForeignKey) bool { return k.OfColumn })
	foreign := func(before int) string {
		text := ""
		for len(keys) > 0 && keys[0].Offset < before {
			text += ", foreign key (" + quoteNames(keys[0].Columns) + ")" + referencesText(keys[0])
			keys = keys[1:]
		}
		return text
	}
	if s.PrimaryKey == nil && s.Unique == nil {
		return strings.TrimSuffix(createColumns(s.Table.Value, s.Columns, s.ForeignKeys...), ") strict, without rowid") + foreign(math.MaxInt) + ") strict, without rowid"
	}
	columns := slices.Clone(s.Columns)
	key := s.PrimaryKey
	for i, c := range columns {
		if c.PrimaryKey && s.PrimaryKey == nil {
			key = []stmt.Name{c.Name}
		}
		columns[i].PrimaryKey = false
	}
	var before, after string
	constraint := func(what string, columns []stmt.Name) string {
		var names []string
		for _, n := range columns {
			// SQLite's error for a column that is missing depends on the quotes, and a keyword such as CAST that names a
			// column needs them here.
			if slices.ContainsFunc(s.Columns, func(c stmt.Column) bool { return c.Name.Fold() == n.Fold() }) {
				names = append(names, quoteColumn(n))
			} else {
				names = append(names, n.Raw)
			}
		}
		return foreign(columns[0].Offset) + ", " + what + " (" + strings.Join(names, ", ") + ")"
	}
	for _, u := range s.Unique {
		if u.BeforePrimaryKey {
			before += constraint("unique", u.Columns)
		}
	}
	before += constraint("primary key", key)
	for _, u := range s.Unique {
		if !u.BeforePrimaryKey {
			after += constraint("unique", u.Columns)
		}
	}
	return strings.TrimSuffix(createColumns(s.Table.Value, columns, s.ForeignKeys...), ") strict, without rowid") + before + after + foreign(math.MaxInt) + ") strict, without rowid"
}

// quoteColumn of the name n by its value in double quotes, after its qualifier if it has one.
func quoteColumn(n stmt.Name) string {
	if n.Qualifier != "" {
		return quote(n.Qualifier) + "." + quote(n.Value)
	}
	return quote(n.Value)
}

// quoteNames of names, each by its value in double quotes, joined by commas.
func quoteNames(names []stmt.Name) string {
	var quoted []string
	for _, n := range names {
		quoted = append(quoted, quoteColumn(n))
	}
	return strings.Join(quoted, ", ")
}

// typeFor the value v: the type of a column that holds it as it is. A parameter, nil, is bound to an
// integer, and a column of every type holds a NULL.
func typeFor(v stmt.Value) stmt.Type {
	switch v.(type) {
	case stmt.Real:
		return stmt.TypeReal
	case stmt.Text:
		return stmt.TypeText
	case stmt.Blob:
		return stmt.TypeBlob
	}
	return stmt.TypeInt
}

// literal of the value v, in a canonical form: an integer in decimal, a real with an exponent and the
// fewest digits that give it back when they are rounded to the nearest float, a string in single
// quotes, and a blob in hex.
func literal(v stmt.Value) string {
	switch v := v.(type) {
	case stmt.Integer:
		return fmt.Sprint(int64(v))
	case stmt.Real:
		return strconv.FormatFloat(float64(v), 'e', -1, 64)
	case stmt.Text:
		return "'" + strings.ReplaceAll(string(v), "'", "''") + "'"
	case stmt.Blob:
		return "x'" + hex.EncodeToString(v) + "'"
	case stmt.Null:
		return "NULL"
	}
	panic(fmt.Sprintf("%T", v))
}

// show the value v with its type, exactly: a real by its 64 bits, so that two values show the same
// only if they are the same value of the same type.
func show(v stmt.Value) string {
	switch v := v.(type) {
	case stmt.Integer:
		return fmt.Sprintf("integer %v", int64(v))
	case stmt.Real:
		return fmt.Sprintf("real %v (%#016x)", float64(v), math.Float64bits(float64(v)))
	case stmt.Text:
		return fmt.Sprintf("text %q", string(v))
	case stmt.Blob:
		if v == nil {
			return "nil blob"
		}
		return fmt.Sprintf("blob %x", []byte(v))
	case stmt.Null:
		return "null"
	}
	return fmt.Sprintf("%T", v)
}

// value of the first column of the first row of sql, as the type that SQLite gives it, NULL as
// [stmt.Null].
func (d *db) value(sql string) stmt.Value {
	d.t.Helper()
	return d.valueAt(sql, 0)
}

// valueAt gives the value of the column i of the first row of sql, as [db.value] does.
func (d *db) valueAt(sql string, i int) stmt.Value {
	d.t.Helper()
	v, err := d.tryValueAt(sql, i, 0)
	if err != nil {
		d.t.Fatalf("%q: %v", sql, err)
	}
	return v
}

// tryValue evaluates sql under limit during stepping and gives the first column of the first row.
func (d *db) tryValue(sql string, limit int) (stmt.Value, error) {
	d.t.Helper()
	return d.tryValueAt(sql, 0, limit)
}

// tryValueAt evaluates sql under limit during stepping and gives column i of the first row.
func (d *db) tryValueAt(sql string, i, limit int) (stmt.Value, error) {
	d.t.Helper()
	s, _, err := d.c.PrepareFirst(sql)
	if err != nil {
		return nil, err
	}
	defer func() { _ = s.Finalize() }()
	defer d.withLimit(sql, limit)()
	ok, err := s.Step()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("no row")
	}
	switch s.ColumnType(i) {
	case sqlite.TypeInteger:
		return stmt.Integer(s.ColumnInt64(i)), nil
	case sqlite.TypeFloat:
		return stmt.Real(s.ColumnDouble(i)), nil
	case sqlite.TypeText:
		return stmt.Text(s.ColumnText(i)), nil
	case sqlite.TypeBlob:
		return stmt.Blob(s.ColumnBlob(i)), nil
	case sqlite.TypeNull:
		return stmt.Null{}, nil
	}
	return nil, fmt.Errorf("a value of the type %v", s.ColumnType(i))
}

// canonical text of the statement s: the plain form, with every name in double quotes, and IF NOT
// EXISTS or IF EXISTS if s says it.
func canonical(s stmt.Statement) string {
	switch s := s.(type) {
	case *stmt.CreateTable:
		if s.IfNotExists {
			return strings.Replace(createKeyed(s), "create table ", "create table if not exists ", 1)
		}
		return createKeyed(s)
	case *stmt.Insert:
		return insertText(s, canonicalExpression)
	case *stmt.Select:
		if s.Compound {
			// An arm has no WITH of its own, so one that reads a common table expression is in parentheses.
			arm := func(s *stmt.Select) string {
				text := canonical(s)
				if strings.HasPrefix(text, "with ") {
					text = "select * from (" + text + ")"
				}
				return text
			}
			text := arm(s.Body.Select)
			for _, a := range s.Body.Arms {
				text += " " + strings.ToLower(a.Operator()) + " " + arm(a.Select)
			}
			return text + canonicalOrder(s)
		}
		list := "*"
		if s.Columns != nil {
			list = quoteNames(s.Columns)
		}
		if s.Results != nil {
			list = resultList(s.Results, func(v stmt.Term) string { return resultTerm(v, s.Subqueries, canonicalExpression) }, true)
		}
		if s.Distinct {
			list = "distinct " + list
		}
		if !s.HasTable() {
			return "select " + list
		}
		var ctes []string
		item := func(table stmt.Name, b *stmt.Body) string {
			text := quote(table.Value)
			switch {
			case b == nil:
				return text
			case table.Raw == "":
				return "(" + canonical(b.Select) + ")"
			}
			cte := quote(b.Name.Value)
			if b.Columns != nil {
				cte += "(" + quoteNames(b.Columns) + ")"
			}
			// Two tables of a join can read one common table expression.
			if cte += " as (" + canonical(b.Select) + ")"; !slices.Contains(ctes, cte) {
				ctes = append(ctes, cte)
			}
			return text
		}
		from, with := item(s.Table, s.Body), ""
		if s.Alias.Raw != "" {
			from += " as " + quote(s.Alias.Value)
		}
		for _, j := range s.Joins {
			if j.Left {
				from += " left"
			}
			from += " join " + item(j.Table, j.Body)
			if j.Alias.Raw != "" {
				from += " as " + quote(j.Alias.Value)
			}
			from += " on " + strings.TrimPrefix(canonicalWhere(j.On, s.Subqueries), " where ")
		}
		if s.Always {
			from += " where true"
		}
		if ctes != nil {
			with = "with " + strings.Join(ctes, ", ") + " "
		}
		return with + fmt.Sprintf("select %v from %v%v%v", list, from, canonicalWhere(s.Where, s.Subqueries)+groupText(s, canonicalExpression), canonicalOrder(s))
	case *stmt.Update:
		var set []string
		for _, a := range s.Set {
			set = append(set, quote(a.Column.Value)+" = "+resultTerm(a.Value, s.Subqueries, canonicalExpression))
		}
		return fmt.Sprintf("update %v set %v%v%v", quote(s.Table.Value), strings.Join(set, ", "), canonicalWhere(s.Where, s.Subqueries), canonicalReturning(s.Returning, canonicalExpression))
	case *stmt.Delete:
		return fmt.Sprintf("delete from %v%v%v", quote(s.Table.Value), canonicalWhere(s.Where, s.Subqueries), canonicalReturning(s.Returning, canonicalExpression))
	case *stmt.DropTable:
		if s.IfExists {
			return "drop table if exists " + quote(s.Table.Value)
		}
		return "drop table " + quote(s.Table.Value)
	case *stmt.CreateIndex:
		var columns []string
		for _, c := range s.Columns {
			column := quote(c.Name.Value)
			if c.Descending {
				column += " desc"
			}
			columns = append(columns, column)
		}
		clause := ""
		if s.IfNotExists {
			clause = "if not exists "
		}
		unique := ""
		if s.Unique {
			unique = "unique "
		}
		return fmt.Sprintf("create %vindex %v%v on %v (%v)", unique, clause, quote(s.Index.Value), quote(s.Table.Value), strings.Join(columns, ", "))
	case *stmt.DropIndex:
		if s.IfExists {
			return "drop index if exists " + quote(s.Index.Value)
		}
		return "drop index " + quote(s.Index.Value)
	case *stmt.AddColumn:
		return "alter table " + quote(s.Table.Value) + " add column " + columnText(s.Column, s.ForeignKeys...)
	case *stmt.DropColumn:
		return "alter table " + quote(s.Table.Value) + " drop column " + quote(s.Column.Value)
	case *stmt.RenameColumn:
		return "alter table " + quote(s.Table.Value) + " rename column " + quote(s.Column.Value) + " to " + quote(s.New.Value)
	case *stmt.RenameTable:
		return "alter table " + quote(s.Table.Value) + " rename to " + quote(s.New.Value)
	}
	panic(fmt.Sprintf("%T", s))
}

// resultList of the result columns results, joined by ", ": * for *, a column in double quotes, a
// value as term writes it, and with aliases each alias after AS, in double quotes.
func resultList(results []stmt.ResultColumn, term func(stmt.Term) string, aliases bool) string {
	var list []string
	for _, r := range results {
		var c string
		switch {
		case r.Star:
			c = "*"
			if r.StarTable.Raw != "" {
				c = quote(r.StarTable.Value) + ".*"
			}
		case r.Column.Raw != "":
			c = quoteColumn(r.Column)
		default:
			c = term(r.Value)
		}
		if aliases && r.Alias.Raw != "" {
			c += " as " + quote(r.Alias.Value)
		}
		list = append(list, c)
	}
	return strings.Join(list, ", ")
}

// canonicalTerm of a value: a ? for a parameter, the canonical expression of an expression, and the
// canonical literal otherwise.
func canonicalTerm(v stmt.Term) string {
	switch {
	case v.Parameter > 0:
		return "?"
	case v.Expression.Present():
		return canonicalExpression(v.Expression)
	}
	return literal(v.Value)
}

// resultTerm of the value v of a result column or of an assignment of a statement whose subqueries are subqueries, with
// each expression as expression writes it: EXISTS and the canonical text of its subquery in
// parentheses, that text alone for a scalar subquery, or as [canonicalTerm] writes it.
func resultTerm(v stmt.Term, subqueries []stmt.Select, expression func(stmt.Expression) string) string {
	switch {
	case v.Expression.Kind == stmt.ExprExists:
		return "exists (" + canonical(&subqueries[v.Expression.Subquery-1]) + ")"
	case v.Expression.Kind == stmt.ExprSubquery:
		return "(" + canonical(&subqueries[v.Expression.Subquery-1]) + ")"
	case v.Expression.Present():
		return expression(v.Expression)
	case v.Subquery > 0:
		return "(" + canonical(&subqueries[v.Subquery-1]) + ")"
	}
	return canonicalTerm(v)
}

// subqueryNames of the subquery q: the names of its select list, its ORDER BY, and its WHERE, in that
// order.
func subqueryNames(q stmt.Select) []stmt.Name {
	named := slices.Concat(q.Columns, groupNames(&q))
	for _, r := range q.Results {
		if r.Column.Raw != "" {
			named = append(named, r.Column)
		}
		if r.Value.Expression.Present() {
			named = append(named, expressionColumns(r.Value.Expression)...)
		}
	}
	named = append(named, orderNames(q.OrderBy)...)
	for _, c := range leaves(q.Where) {
		if c.Column.Raw != "" {
			named = append(named, c.Column)
		}
		for _, e := range conditionExpressions(c) {
			named = append(named, expressionColumns(e)...)
		}
	}
	return named
}

// columnNames of the columns that the select q reads: those of [subqueryNames] but a term of ORDER BY that
// is a result column.
func columnNames(q stmt.Select) []stmt.Name {
	return slices.DeleteFunc(subqueryNames(q), func(n stmt.Name) bool {
		return slices.ContainsFunc(q.OrderBy, func(c stmt.OrderColumn) bool { return c.Result > 0 && c.Name == n })
	})
}

// changeNames of the columns that an update or a delete s names outside its subqueries.
func changeNames(s stmt.Statement) []stmt.Name {
	var names []stmt.Name
	var set []stmt.Assignment
	switch c := s.(type) {
	case *stmt.Update:
		set = c.Set
	case *stmt.Delete:
	default:
		return nil
	}
	var expressions []stmt.Expression
	for _, a := range set {
		names = append(names, a.Column)
		expressions = append(expressions, a.Value.Expression)
	}
	_, where, _ := statementParts(s)
	for _, c := range leaves(where) {
		if c.Column.Raw != "" {
			names = append(names, c.Column)
		}
		expressions = append(expressions, conditionExpressions(c)...)
	}
	for _, e := range expressions {
		names = append(names, expressionColumns(e)...)
	}
	return append(names, returningOf(s).Columns...)
}

// canonicalExpression of e, with every name in double quotes, and parentheses only around an operand
// that SQLite would otherwise group with another operator: a left operand that binds less tightly than
// its operator, a right operand that binds less tightly or as tightly, and an operator after a
// negation. So the text has no more parentheses open at once than any text of e, but for those of
// [joinConditions].
func canonicalExpression(e stmt.Expression) string {
	group := func(x stmt.Expression, tighter bool) string {
		if x.Operands != nil && (precedence(x) < precedence(e) || !tighter && precedence(x) == precedence(e)) {
			return "(" + canonicalExpression(x) + ")"
		}
		return canonicalExpression(x)
	}
	switch e.Kind {
	case stmt.ExprValue:
		return literal(e.Value)
	case stmt.ExprParameter:
		return "?"
	case stmt.ExprColumn:
		return quoteColumn(e.Column)
	case stmt.ExprExcluded:
		return "excluded." + quote(e.Column.Value)
	case stmt.ExprNegate:
		return "-" + group(e.Operands[0], false)
	case stmt.ExprCall, stmt.ExprCase, stmt.ExprMatch:
		if e.Function.Current() {
			return e.Function.String() + "()"
		}
		if e.Function.ReadsJSON() {
			return group(e.Operands[0], false) + " " + e.Function.String() + " " + canonicalExpression(e.Operands[1])
		}
		return choiceText(e, canonicalExpression)
	case stmt.ExprAggregate:
		if e.Aggregate == stmt.AggCountStar {
			return quote(e.Name.Value) + "(*)"
		}
		return quote(e.Name.Value) + "(" + aggregateArguments(e, canonicalExpression) + ")"
	case stmt.ExprWindow:
		return windowText(e, canonicalExpression)
	case stmt.ExprCompare:
		// The operands of a comparison bind more tightly than it, and are no comparison.
		return canonicalExpression(e.Operands[0]) + " " + e.Operator.String() + " " + canonicalExpression(e.Operands[1])
	case stmt.ExprIsNull:
		return canonicalExpression(e.Operands[0]) + " " + e.Operator.String()
	case stmt.ExprIn:
		// The operands of IN bind more tightly than it, and are no condition.
		var list []string
		for _, x := range e.Operands[1:] {
			list = append(list, canonicalExpression(x))
		}
		return canonicalExpression(e.Operands[0]) + " " + e.Operator.String() + " (" + strings.Join(list, ", ") + ")"
	case stmt.ExprLike:
		return likeText(e, canonicalExpression)
	case stmt.ExprOr, stmt.ExprAnd:
		var list []string
		for _, x := range e.Operands {
			text := canonicalExpression(x)
			if e.Kind == stmt.ExprAnd && x.Kind == stmt.ExprOr {
				text = "(" + text + ")"
			}
			list = append(list, text)
		}
		return joinConditions(e.Kind.String(), list, func(i int) bool { return e.Operands[i].Grouped })
	case stmt.ExprExists, stmt.ExprSubquery:
		panic("canonicalExpression of a subquery, whose subquery resultTerm writes")
	}
	return group(e.Operands[0], true) + " " + e.Kind.String() + " " + group(e.Operands[1], false)
}

// windowText of a function over a window e, with each term as text gives it.
func windowText(e stmt.Expression, text func(stmt.Expression) string) string {
	if e.Window.Function == stmt.WindowCount {
		return "count(*) over ()"
	}
	var partition, order []string
	for _, x := range e.PartitionBy() {
		partition = append(partition, text(x))
	}
	for i, x := range e.OrderBy() {
		order = append(order, text(x))
		if e.Descending[i] {
			order[i] += " desc"
		}
	}
	b := "row_number() over ("
	if partition != nil {
		b += "partition by " + strings.Join(partition, ", ") + " "
	}
	return b + "order by " + strings.Join(order, ", ") + ")"
}

// choiceText of a call, a CASE, or AND e, with each operand as text gives it.
func choiceText(e stmt.Expression, text func(stmt.Expression) string) string {
	var operands []string
	for _, x := range e.Operands {
		operands = append(operands, text(x))
	}
	switch e.Kind {
	case stmt.ExprCall:
		return e.Function.Call(operands...)
	case stmt.ExprAnd:
		return strings.Join(operands, " and ")
	}
	b := "case"
	if e.Kind == stmt.ExprMatch {
		b += " " + operands[0]
		operands = operands[1:]
	}
	for i, x := range operands {
		switch {
		case i%2 == 1:
			b += " then "
		case i == len(operands)-1:
			b += " else "
		default:
			b += " when "
		}
		b += x
	}
	return b + " end"
}

// likeText of the LIKE e, with each operand as operand writes it.
func likeText(e stmt.Expression, operand func(stmt.Expression) string) string {
	text := operand(e.Operands[0]) + " " + e.Operator.String() + " " + operand(e.Operands[1])
	if len(e.Operands) > 2 {
		text += " escape " + operand(e.Operands[2])
	}
	return text
}

// precedence of the operator of e, higher for one that binds more tightly: a negation more tightly than
// ||, -> and ->>, those more tightly than * and /, and those more tightly than + and -. A leaf and a call
// bind most tightly.
func precedence(e stmt.Expression) int {
	if e.Function.ReadsJSON() {
		return 3
	}
	switch e.Kind {
	case stmt.ExprNegate:
		return 4
	case stmt.ExprConcat:
		return 3
	case stmt.ExprMultiply, stmt.ExprDivide:
		return 2
	case stmt.ExprAdd, stmt.ExprSubtract:
		return 1
	}
	return 5
}

// parenthesized expression e, with every name in double quotes and every operator in parentheses of
// its own, so that SQLite reads the tree of e from it whatever the precedence and the grouping of the
// operators.
func parenthesized(e stmt.Expression) string {
	switch e.Kind {
	case stmt.ExprValue, stmt.ExprParameter, stmt.ExprColumn, stmt.ExprExcluded:
		return canonicalExpression(e)
	case stmt.ExprAggregate:
		if e.Aggregate == stmt.AggCountStar {
			return quote(e.Name.Value) + "(*)"
		}
		return quote(e.Name.Value) + "(" + aggregateArguments(e, parenthesized) + ")"
	case stmt.ExprWindow:
		return windowText(e, parenthesized)
	case stmt.ExprNegate:
		return "(-" + parenthesized(e.Operands[0]) + ")"
	case stmt.ExprCall, stmt.ExprCase, stmt.ExprMatch:
		if e.Function.Current() {
			return e.Function.String() + "('now')"
		}
		return choiceText(e, parenthesized)
	case stmt.ExprCompare:
		return "(" + parenthesized(e.Operands[0]) + " " + e.Operator.String() + " " + parenthesized(e.Operands[1]) + ")"
	case stmt.ExprIsNull:
		return "(" + parenthesized(e.Operands[0]) + " " + e.Operator.String() + ")"
	case stmt.ExprIn:
		var list []string
		for _, x := range e.Operands[1:] {
			list = append(list, parenthesized(x))
		}
		return "(" + parenthesized(e.Operands[0]) + " " + e.Operator.String() + " (" + strings.Join(list, ", ") + "))"
	case stmt.ExprLike:
		return "(" + likeText(e, parenthesized) + ")"
	case stmt.ExprOr, stmt.ExprAnd:
		var list []string
		for _, x := range e.Operands {
			list = append(list, parenthesized(x))
		}
		return "(" + strings.Join(list, " "+e.Kind.String()+" ") + ")"
	case stmt.ExprExists, stmt.ExprSubquery:
		panic("parenthesized subquery, whose subquery resultTerm writes")
	}
	return "(" + parenthesized(e.Operands[0]) + " " + e.Kind.String() + " " + parenthesized(e.Operands[1]) + ")"
}

// canonicalWhere of the conditions where, whose subqueries are subqueries: " where " and the
// conditions joined by " and ", each with its two sides in the order of the text, a subquery as its
// canonical select in parentheses, or "" for no conditions.
func canonicalWhere(where []stmt.Condition, subqueries []stmt.Select) string {
	return whereText(where, subqueries, canonicalExpression)
}

// whereText of the conditions where, whose subqueries are subqueries: " where " and the conditions
// joined by " and ", each with its two sides in the order of the text, a subquery as its canonical
// select in parentheses, each expression as expression writes it, and each OR in parentheses, or "" for
// no conditions.
func whereText(where []stmt.Condition, subqueries []stmt.Select, expression func(stmt.Expression) string) string {
	if where == nil {
		return ""
	}
	return " where " + conditionsText(where, subqueries, expression)
}

// joinConditions gives the conditions texts joined by op, AND or OR. One of grouped, by its place, comes after a
// parenthesis that ends after the last: SQLite takes the operators in it before the conditions in it, as in the
// text that the condition is from, whose parenthesis can end earlier. So the parentheses add up, and there are
// none for more than 20 of grouped, since s4ql takes no more than 100 open at once.
func joinConditions(op string, texts []string, grouped func(int) bool) string {
	var b strings.Builder
	end := ""
	groups := 0
	for i := range texts {
		if grouped(i) {
			groups++
		}
	}
	for i, text := range texts {
		if i > 0 {
			b.WriteString(" " + op + " ")
		}
		if grouped(i) && groups <= 20 {
			b.WriteString("(")
			end += ")"
		}
		b.WriteString(text)
	}
	return b.String() + end
}

// conditionsText is the conditions of [whereText], joined by " and ".
func conditionsText(where []stmt.Condition, subqueries []stmt.Select, expression func(stmt.Expression) string) string {
	term := func(v stmt.Term) string {
		if v.Expression.Present() {
			return expression(v.Expression)
		}
		return canonicalTerm(v)
	}
	var conditions []string
	for _, c := range where {
		if c.Operator == stmt.OpOr {
			var sides []string
			for _, side := range c.Sides {
				sides = append(sides, conditionsText(side, subqueries, expression))
			}
			text := joinConditions("or", sides, func(i int) bool { return c.Sides[i][0].Grouped })
			if len(where) > 1 {
				text = "(" + text + ")"
			}
			conditions = append(conditions, text)
			continue
		}
		if c.Operator == stmt.OpExists {
			not := ""
			if c.Not {
				not = "not "
			}
			conditions = append(conditions, not+"exists ("+canonical(&subqueries[c.Value.Subquery-1])+")")
			continue
		}
		side := func(v stmt.Term) string {
			if v.Subquery > 0 {
				return "(" + canonical(&subqueries[v.Subquery-1]) + ")"
			}
			return term(v)
		}
		tested := quoteColumn(c.Column)
		if c.TestsValue() {
			tested = side(c.Tested)
		} else if c.Expression.Present() {
			tested = expression(c.Expression)
		}
		if c.Operator == stmt.OpIsNull || c.Operator == stmt.OpIsNotNull {
			conditions = append(conditions, tested+" "+c.Operator.String())
			continue
		}
		if (c.Operator == stmt.OpIn || c.Operator == stmt.OpNotIn) && c.Value.Subquery == 0 {
			var list []string
			for _, v := range c.List {
				list = append(list, term(v))
			}
			conditions = append(conditions, tested+" "+c.Operator.String()+" ("+strings.Join(list, ", ")+")")
			continue
		}
		if c.Operator == stmt.OpLike || c.Operator == stmt.OpNotLike {
			text := tested + " " + c.Operator.String() + " " + term(c.List[0])
			if len(c.List) > 1 {
				text += " escape " + term(c.List[1])
			}
			conditions = append(conditions, text)
			continue
		}
		value := side(c.Value)
		switch {
		case c.ValueFirst:
			// In the order of the text, so that the parameters of the two sides keep their numbers.
			conditions = append(conditions, value+" "+c.Operator.Swapped().String()+" "+tested)
		default:
			conditions = append(conditions, tested+" "+c.Operator.String()+" "+value)
		}
	}
	return joinConditions("and", conditions, func(i int) bool { return i > 0 && where[i].Grouped })
}

// canonicalConflict of the ON CONFLICT clause c, with each expression as expression writes it: " on
// conflict ", its target in parentheses, and " do nothing", or " do update set " and its assignments
// and its conditions, or "" if the statement has none.
func canonicalConflict(c stmt.Conflict, expression func(stmt.Expression) string) string {
	if !c.Present() {
		return ""
	}
	text := " on conflict"
	if c.Target != nil {
		text += " (" + quoteNames(c.Target) + ")"
	}
	if c.Action == stmt.DoNothing {
		return text + " do nothing"
	}
	var set []string
	for _, a := range c.Set {
		value := canonicalTerm(a.Value)
		if a.Value.Expression.Present() {
			value = expression(a.Value.Expression)
		}
		set = append(set, quote(a.Column.Value)+" = "+value)
	}
	return text + " do update set " + strings.Join(set, ", ") + whereText(c.Where, nil, expression)
}

// returningOf the statement s: its RETURNING clause, or the zero one.
func returningOf(s stmt.Statement) stmt.Returning {
	switch s := s.(type) {
	case *stmt.Insert:
		return s.Returning
	case *stmt.Update:
		return s.Returning
	case *stmt.Delete:
		return s.Returning
	}
	return stmt.Returning{}
}

// canonicalReturning of the RETURNING clause r: " returning " and its columns, or *, or its result
// columns, with each expression as expression writes it, or "" if the statement has none. A value
// without an alias gets its Text as its alias, so that SQLite names the column as it names that of the
// text that r is from.
func canonicalReturning(r stmt.Returning, expression func(stmt.Expression) string) string {
	switch {
	case !r.Present():
		return ""
	case r.Results != nil:
		results := slices.Clone(r.Results)
		for i, c := range results {
			if c.Text != "" {
				results[i].Alias = stmt.Name{Raw: quote(c.Text), Value: c.Text}
			}
		}
		return " returning " + resultList(results, func(v stmt.Term) string { return resultTerm(v, nil, expression) }, true)
	case r.Columns == nil:
		return " returning *"
	}
	var list []string
	for _, n := range r.Columns {
		list = append(list, quoteColumn(n))
	}
	return " returning " + strings.Join(list, ", ")
}

// havingText of the condition e of a HAVING of a statement whose subqueries are subqueries: as expression
// writes it where no subquery is in it, and else each AND and OR in it in parentheses, and IN of a
// subquery with its canonical text.
func havingText(e stmt.Expression, subqueries []stmt.Select, expression func(stmt.Expression) string) string {
	var sets func(e stmt.Expression) bool
	sets = func(e stmt.Expression) bool { return e.Subquery > 0 || slices.ContainsFunc(e.Operands, sets) }
	switch {
	case !sets(e):
		return expression(e)
	case e.Kind == stmt.ExprIn:
		return expression(e.Operands[0]) + " " + e.Operator.String() + " (" + canonical(&subqueries[e.Subquery-1]) + ")"
	}
	var list []string
	for _, o := range e.Operands {
		text := havingText(o, subqueries, expression)
		if o.Kind == stmt.ExprOr || o.Kind == stmt.ExprAnd {
			text = "(" + text + ")"
		}
		list = append(list, text)
	}
	return joinConditions(e.Kind.String(), list, func(i int) bool { return e.Operands[i].Grouped })
}

// byPosition reports whether only the position of its result column can write the term key of a GROUP BY or an
// ORDER BY that stands for one: a second ? would be another parameter, and a value without a column, which is no
// term of its own, has no expression if it is a literal or a parameter alone.
func byPosition(key stmt.Expression) bool {
	return !key.PerRow() || slices.ContainsFunc(nodesOf(key), func(e stmt.Expression) bool { return e.Kind == stmt.ExprParameter })
}

func groupText(s *stmt.Select, expression func(stmt.Expression) string) string {
	var text string
	if len(s.GroupBy) > 0 {
		var keys []string
		for i, key := range s.GroupBy {
			if byPosition(key) && s.GroupResults[i] > 0 {
				keys = append(keys, fmt.Sprint(s.GroupResults[i]))
				continue
			}
			keys = append(keys, expression(key))
		}
		text = " group by " + strings.Join(keys, ", ")
	}
	var conditions []string
	for _, e := range s.Having {
		condition := havingText(e, s.Subqueries, expression)
		if e.Kind == stmt.ExprOr && len(s.Having) > 1 {
			condition = "(" + condition + ")"
		}
		conditions = append(conditions, condition)
	}
	if len(conditions) > 0 {
		text += " having " + joinConditions("and", conditions, func(i int) bool { return s.Having[i].Grouped })
	}
	return text
}

// aggregateArguments is what stands in the parentheses of the aggregate e, with each argument as text writes it.
func aggregateArguments(e stmt.Expression, text func(stmt.Expression) string) string {
	var args []string
	for _, o := range e.Operands {
		args = append(args, text(o))
	}
	if e.Aggregate == stmt.AggCountDistinct {
		return "distinct " + strings.Join(args, ", ")
	}
	if e.Descending != nil {
		for i, descending := range e.Descending {
			if descending {
				args[i+1] += " desc"
			}
		}
		return args[0] + " order by " + strings.Join(args[1:], ", ")
	}
	return strings.Join(args, ", ")
}

// distinctText of the select s: "distinct ", or "" without it.
func distinctText(s *stmt.Select) string {
	if s.Distinct {
		return "distinct "
	}
	return ""
}

func groupNames(s *stmt.Select) []stmt.Name {
	var names []stmt.Name
	for _, key := range s.GroupBy {
		names = append(names, expressionColumns(key)...)
	}
	for _, e := range s.Having {
		names = append(names, expressionColumns(e)...)
	}
	return names
}

// canonicalOrder of the select s: " order by " and its columns, each with " desc" if it is
// descending, and " limit " and its limit, or "" for each that s does not have.
func canonicalOrder(s *stmt.Select) string {
	var b strings.Builder
	for i, c := range s.OrderBy {
		if i == 0 {
			b.WriteString(" order by ")
		} else {
			b.WriteString(", ")
		}
		if c.Expression.Present() {
			b.WriteString(canonicalExpression(c.Expression))
		} else if isPosition(c) {
			b.WriteString(c.Name.Raw)
		} else {
			b.WriteString(quoteColumn(c.Name))
		}
		if c.Descending {
			b.WriteString(" desc")
		}
	}
	if s.Limited() {
		b.WriteString(" limit " + canonicalTerm(s.Limit))
	}
	return b.String()
}

// sqliteError requires that err is an error of SQLite with the result code code and the message
// message.
func sqliteError(t testing.TB, src string, err error, code sqlite.ResultCode, message string) {
	t.Helper()
	var e *sqlite.Error
	if !errors.As(err, &e) || e.Code != code || e.Message != message {
		t.Fatalf("%q: SQLite gives %v, want %v %q", src, err, code, message)
	}
}

// failsWithOne requires that src fails on d with args with one of the messages want, which NUL
// separates, as [firstValueColumn] gives them.
func failsWithOne(t testing.TB, d *db, src string, args []stmt.Value, want string) {
	t.Helper()
	_, _, err := d.run(src, args)
	var e *sqlite.Error
	if !errors.As(err, &e) || e.Code != 1 || !slices.Contains(strings.Split(want, "\x00"), e.Message) {
		t.Fatalf("%q: SQLite gives %v, want one of %q", src, err, want)
	}
}

// checkMeaning of the supported statement s that src holds: that SQLite, when it runs src, does what
// s says, that the canonical text of s does the same, and that the names of s are those that SQLite
// prints in the errors that s can cause.
func checkMeaning(t testing.TB, src string, s stmt.Statement) {
	t.Helper()
	if s.ParameterNames() != nil {
		// What the statement does is what it does with a plain ? for each parameter.
		if src, s = checkParameters(t, src, s); s == nil {
			return
		}
	}
	// The databases of one check are closed when it ends, since a test checks many statements.
	var opened []*db
	defer func() {
		for _, d := range opened {
			_ = d.c.Close()
		}
	}()
	open := func(t testing.TB) *db {
		d := openUnmanaged(t)
		opened = append(opened, d)
		return d
	}
	if sel, ok := s.(*stmt.Select); ok && (sel.Body != nil || sel.JoinsBody() || sel.Unread != nil || sel.WithError() != nil) {
		checkBodies(t, open, src, sel, sel)
		return
	}
	if insert, ok := s.(*stmt.Insert); ok && insert.Select != nil {
		checkInsertSelect(t, open, src, insert)
		return
	}
	checkPositions(t, src, s)
	s, ok := withGroups(s)
	if !ok {
		// Only a table with a column of the name of the alias makes the statement a supported one.
		return
	}

	checkGroupKeys(t, src, s)

	// The canonical text of s is supported and gives the same statement.
	c, err := stmt.Check(canonical(s))
	if err != nil {
		t.Fatalf("%q: the canonical text %q of the statement is not supported: %v", src, canonical(s), err)
	}
	if canonical(c) != canonical(s) {
		t.Fatalf("%q: the canonical text %q gives %q", src, canonical(s), canonical(c))
	}

	if sel, ok := s.(*stmt.Select); ok && (sel.Joins != nil || sel.Qualified || sel.Alias.Raw != "") {
		// The single-table fixture below makes a column for each name. For
		// joins the same name can occur on either or both sides. Check the
		// round trip here. The engine tests compare rows on concrete schemas.
		is.Equal(t, sel.Parameters(), c.Parameters(), src)
		return
	}
	if r := returningOf(s); r.Results != nil || r.Qualified {
		checkReturningResults(t, open, src, s, r)
		return
	}
	if _, _, subqueries := statementParts(s); slices.ContainsFunc(subqueries, func(q stmt.Select) bool {
		return q.Qualified || q.Alias.Raw != "" || q.Set && (q.Joins != nil || len(q.Columns) > 1 || len(q.Results) > 1)
	}) {
		// The same holds for a join in the subquery of IN, and for a subquery that writes a table before a
		// column, which can be that of the statement. SQLite refuses one of several columns.
		is.Equal(t, s.Parameters(), c.Parameters(), src)
		return
	}
	if testsValue(s) || needsTable(s) {
		checkValues(t, open, src, s)
		return
	}
	if checkMisusedAggregate(t, open, src, s) {
		return
	}
	if sel, ok := s.(*stmt.Select); ok && !sel.HasTable() {
		checkWithoutFrom(t, open, src, sel)
		return
	}
	if sel, ok := s.(*stmt.Select); ok && sel.Results != nil {
		checkResults(t, open, src, sel)
		return
	}
	if checkExpressions(t, open, src, s) || checkSubqueries(t, open, src, s) {
		return
	}
	switch s := s.(type) {
	case *stmt.CreateTable:
		checkCreateTable(t, open, src, s)
	case *stmt.Insert:
		if s.Conflict.Present() {
			checkUpsert(t, open, src, s)
			break
		}
		checkInsert(t, open, src, s)
	case *stmt.Select:
		checkSelect(t, open, src, s)
	case *stmt.Update:
		checkChange(t, open, src, s, s.Table, s.Set, s.Where, s.Returning)
	case *stmt.Delete:
		checkChange(t, open, src, s, s.Table, nil, s.Where, s.Returning)
	case *stmt.DropTable:
		drop := func(sql string) []string {
			d := open(t)
			d.must(createFor(swapCase(s.Table.Value), "v"))
			d.must(createFor("other_"+s.Table.Value, "v"))
			is.Equal(t, d.parameters(sql), s.Parameters(), sql)
			d.must(sql)
			return d.tables()
		}
		got := drop(src)
		is.Equal(t, fmt.Sprint([]string{"other_" + s.Table.Value}), fmt.Sprint(got), src)
		is.Equal(t, fmt.Sprint(drop(canonical(s))), fmt.Sprint(got), src)
		if !s.IfExists {
			sqliteError(t, src, open(t).exec(src), 1, "no such table: "+s.Table.Value)
			break
		}
		// Without the table, IF EXISTS does nothing, also when an index has the name.
		open(t).nothing(src)
		d := open(t)
		d.must(createFor("s4ql t", "v"))
		d.must(`create index ` + quote(swapCase(s.Table.Value)) + ` on "s4ql t" ("v")`)
		d.nothing(src)
	case *stmt.CreateIndex:
		checkCreateIndex(t, open, src, s)
	case *stmt.DropIndex:
		checkDropIndex(t, open, src, s)
	case *stmt.AddColumn:
		checkAddColumn(t, open, src, s)
	case *stmt.DropColumn:
		checkDropColumn(t, open, src, s)
	case *stmt.RenameColumn:
		checkRenameColumn(t, open, src, s)
	case *stmt.RenameTable:
		checkRenameTable(t, open, src, s)
	}
}

// checkGroupKeys of the statement s of src: a term of a GROUP BY that is a result column has its expression,
// which the texts of the checks cannot compare for one that they write as a position.
func checkGroupKeys(t testing.TB, src string, s stmt.Statement) {
	t.Helper()
	_, _, selects := statementParts(s)
	if s, ok := s.(*stmt.Select); ok {
		selects = append(slices.Clone(selects), *s)
	}
	for _, q := range selects {
		for i, key := range q.GroupBy {
			n := q.GroupResults[i]
			if !key.Present() || n < 1 || n > len(q.Results) || slices.ContainsFunc(q.Results[:n], func(r stmt.ResultColumn) bool { return r.Star }) {
				continue
			}
			if e := q.Results[n-1].Value.Expression; e.Present() && (key.Span != e.Span || parenthesized(key) != parenthesized(e)) {
				t.Fatalf("%q: the term %+v of GROUP BY for the result column %+v", src, key, e)
			}
		}
	}
}

// withGroups gives the statement s with each alias in a GROUP BY of it resolved as on a table whose columns
// are those that the rest of the statement names, or false if that is not supported, or
// an aggregate, for SQLite's error.
func withGroups(s stmt.Statement) (stmt.Statement, bool) {
	var selects []*stmt.Select
	switch c := s.(type) {
	case *stmt.Select:
		if !c.AliasedGroups() && !slices.ContainsFunc(c.Subqueries, func(q stmt.Select) bool { return q.AliasedGroups() }) {
			return s, true
		}
		clone := *c
		clone.Subqueries = slices.Clone(c.Subqueries)
		selects, s = append(selects, &clone), &clone
		for i := range clone.Subqueries {
			selects = append(selects, &clone.Subqueries[i])
		}
	case *stmt.Update:
		clone := *c
		clone.Subqueries = slices.Clone(c.Subqueries)
		s = &clone
		for i := range clone.Subqueries {
			selects = append(selects, &clone.Subqueries[i])
		}
	case *stmt.Delete:
		clone := *c
		clone.Subqueries = slices.Clone(c.Subqueries)
		s = &clone
		for i := range clone.Subqueries {
			selects = append(selects, &clone.Subqueries[i])
		}
	}
	named := map[string]bool{}
	for _, n := range changeNames(s) {
		named[n.Fold()] = true
	}
	for _, q := range selects {
		rest := *q
		if q.AliasedGroups() {
			rest.GroupBy = slices.DeleteFunc(slices.Clone(q.GroupBy), func(e stmt.Expression) bool {
				return e.Kind == stmt.ExprColumn && slices.ContainsFunc(q.Results, func(r stmt.ResultColumn) bool { return r.Alias.Fold() == e.Column.Fold() })
			})
		}
		for _, n := range columnNames(rest) {
			named[n.Fold()] = true
		}
	}
	for _, q := range selects {
		resolved, err := q.ResolveGroups(func(n stmt.Name) int {
			if named[n.Fold()] {
				return 1
			}
			return 0
		})
		if err != nil || q.AliasedGroups() && slices.ContainsFunc(resolved.GroupBy, stmt.Expression.HasAggregate) {
			return nil, false
		}
		// The canonical text can write an alias as the position of its result column.
		results := slices.Clone(resolved.GroupResults)
		for i, e := range resolved.GroupBy {
			if byPosition(e) && results[i] == 0 && q.GroupBy[i].Kind == stmt.ExprColumn {
				results[i] = 1 + slices.IndexFunc(q.Results, func(r stmt.ResultColumn) bool { return r.Alias.Fold() == q.GroupBy[i].Column.Fold() })
			}
		}
		resolved.GroupResults = results
		*q = *resolved
	}
	return s, true
}

// isPosition reports whether the term c of ORDER BY is a position that no name replaces. No name starts
// with a digit.
func isPosition(c stmt.OrderColumn) bool {
	return c.Name.Raw != "" && strings.ContainsRune("-0123456789", rune(c.Name.Raw[0]))
}

// needsTable reports whether only the table tells what a position of the select s, or of a subquery of the
// statement, stands for, or whether it stands for nothing.
func needsTable(s stmt.Statement) bool {
	var selects []stmt.Select
	switch s := s.(type) {
	case *stmt.Select:
		selects = append(slices.Clone(s.Subqueries), *s)
	case *stmt.Update:
		selects = s.Subqueries
	case *stmt.Delete:
		selects = s.Subqueries
	}
	return slices.ContainsFunc(selects, func(q stmt.Select) bool {
		return slices.ContainsFunc(q.OrderBy, func(c stmt.OrderColumn) bool { return c.Position != 0 }) ||
			slices.ContainsFunc(q.GroupBy, func(e stmt.Expression) bool { return e.Kind == stmt.ExprValue || e.HasAggregate() })
	})
}

// testsValue reports whether the select, the update, the delete, or the upsert s has a condition that
// tests a value without a column, in a WHERE of its own or of a subquery, or in that of DO UPDATE.
func testsValue(s stmt.Statement) bool {
	var where []stmt.Condition
	var subqueries []stmt.Select
	switch s := s.(type) {
	case *stmt.Select:
		where, subqueries = s.Where, s.Subqueries
	case *stmt.Update:
		where, subqueries = s.Where, s.Subqueries
	case *stmt.Delete:
		where, subqueries = s.Where, s.Subqueries
	case *stmt.Insert:
		where = s.Conflict.Where
	}
	return slices.ContainsFunc(leaves(where), stmt.Condition.TestsValue) ||
		slices.ContainsFunc(subqueries, func(q stmt.Select) bool { return slices.ContainsFunc(leaves(q.Where), stmt.Condition.TestsValue) })
}

// checkValues of a statement s with a condition between values: SQLite gives one answer to
// src and to its canonical text, the same rows or the same error, and leaves the same rows, on tables
// of the names of s with a column for every name of s, and three rows of integers. The first column of
// the target of an upsert, or else the first name of s, is the key. The checks of the other statements
// tell their conditions apart by their columns, which these do not have.
func checkValues(t testing.TB, open func(testing.TB) *db, src string, s stmt.Statement) {
	t.Helper()
	text := canonical(s)
	var tables []string
	var key string
	switch s := s.(type) {
	case *stmt.Select:
		tables = append(tables, s.Table.Value)
		for _, q := range s.Subqueries {
			tables = append(tables, q.Table.Value)
		}
	case *stmt.Update:
		tables = append(tables, s.Table.Value)
		for _, q := range s.Subqueries {
			tables = append(tables, q.Table.Value)
		}
	case *stmt.Delete:
		tables = append(tables, s.Table.Value)
		for _, q := range s.Subqueries {
			tables = append(tables, q.Table.Value)
		}
	case *stmt.Insert:
		tables, key = append(tables, s.Table.Value), conflictKey(s).Value
	}
	// An alias is no column of the table, which a term of GROUP BY would be in its place.
	aliases := map[string]bool{}
	_, _, selects := statementParts(s)
	if s, ok := s.(*stmt.Select); ok {
		selects = append(slices.Clone(selects), *s)
	}
	for _, q := range selects {
		for _, r := range q.Results {
			aliases[r.Alias.Fold()] = true
		}
	}
	for _, n := range changeNames(s) {
		delete(aliases, n.Fold())
	}
	for _, q := range selects {
		for _, n := range columnNames(q) {
			delete(aliases, n.Fold())
		}
	}
	tableNames := map[string]int{}
	for _, table := range tables {
		tableNames[(stmt.Name{Value: table}).Fold()]++
	}
	columns := []stmt.Column{{Name: stmt.Name{Value: key}, Type: stmt.TypeInt, PrimaryKey: true}}
	if key == "" {
		columns = nil
	}
	// The names in double quotes, beside the string literals.
	for _, quoted := range regexp.MustCompile(`'(?:[^']|'')*'|"(?:[^"]|"")*"`).FindAllString(text, -1) {
		n := stmt.Name{Value: strings.ReplaceAll(quoted[1:len(quoted)-1], `""`, `"`)}
		if quoted[0] == '"' && tableNames[n.Fold()] > 0 {
			// The text names each table once where it uses it; any more is a column of that name.
			tableNames[n.Fold()]--
			continue
		}
		if quoted[0] == '"' && n.Value != "" && !aliases[n.Fold()] && !slices.ContainsFunc(columns, func(c stmt.Column) bool { return c.Name.Fold() == n.Fold() }) {
			columns = append(columns, stmt.Column{Name: n, Type: stmt.TypeInt, PrimaryKey: columns == nil})
		}
	}
	if columns == nil {
		columns = intColumns([]string{"s4ql c"}, 0)
	}
	if s, ok := s.(*stmt.Insert); ok && s.Columns == nil {
		for i := len(columns); i < len(s.Values); i++ {
			columns = append(columns, stmt.Column{Name: stmt.Name{Value: fmt.Sprint("s4ql c", i+1)}, Type: stmt.TypeInt})
		}
	}
	args := make([]stmt.Value, s.Parameters())
	for i := range args {
		args[i] = stmt.Integer(i % 3)
	}
	filled := func() *db {
		d := open(t)
		made := map[string]bool{}
		for _, table := range tables {
			if fold := (stmt.Name{Value: table}).Fold(); table != "" && !made[fold] {
				made[fold] = true
				d.must(createColumns(table, columns))
				for k := range 3 {
					d.must("insert into " + quote(table) + " values (" + strings.Repeat(fmt.Sprint(k, ", "), len(columns)-1) + fmt.Sprint(k) + ")")
				}
			}
		}
		return d
	}
	if s, ok := s.(*stmt.Insert); ok && s.RowsError() == nil {
		if want := firstValueColumn(s); want != "" {
			// The canonical text has the name in double quotes, which SQLite's message then asks about.
			failsWithOne(t, filled(), src, args, want)
			return
		}
	}
	answer := func(sql string) string {
		d := filled()
		if st, _, err := d.c.PrepareFirst(sql); err == nil {
			_ = st.Finalize()
			is.Equal(t, len(args), d.parameters(sql), sql)
		}
		d.stepLimit = exprStepLimit(hasRandomblob(s), len(columns), 3, true)
		names, rows, err := d.run(sql, args)
		d.stepLimit = 0
		var b strings.Builder
		fmt.Fprintln(&b, len(names), showRows(rows))
		fmt.Fprintln(&b, "error", err)
		for _, table := range d.tables() {
			_, rows := d.query("select * from " + quote(table))
			fmt.Fprintln(&b, rows)
		}
		return b.String()
	}
	is.Equal(t, answer(text), answer(src), src)
}

// indexes of the database: the name of each index in sqlite_schema and the name of its table, in
// order.
func (d *db) indexes() [][]string {
	d.t.Helper()
	_, rows := d.query("select name, tbl_name from sqlite_schema where type = 'index' order by name")
	return rows
}

// noSuchColumn is SQLite's message for a column named n that the table does not have.
func noSuchColumn(n stmt.Name) string {
	if n.Qualifier != "" {
		return "no such column: " + n.Qualifier + "." + n.Value
	}
	if n.Raw[0] == '"' {
		// SQLite asks whether it should be a string, since its build reads double quotes as names only.
		return `no such column: "` + n.Value + `" - should this be a string literal in single-quotes?`
	}
	return "no such column: " + n.Value
}

// checkCreateIndex is [checkMeaning] of a CREATE INDEX. The table has a column for each column of the
// index, of its name with the case swapped, in the other order, and a primary key of its own, "s4ql
// key", first. On it, src makes the index that the canonical text makes: of the name of s, on the
// table, unique if s is and not partial, with the columns of s in their order, each descending if it says
// so, and then the primary key, as SQLite records it; a second run gives `index <Value> already
// exists`, and so does an index of the name with the case swapped on another table. SQLite gives
// `no such table: main.<Value>` without the table, also with a table of the name of the index; `there
// is already a table named <Value>` with a table of the name of the index, with the case swapped,
// which the table of src is when the two names are one name; and `no such column` for the first and
// the last column of s on a table without it, and for the first on a table without any of them, but
// for the error of an index of the name, which comes first. SQLite looks the names up in this order.
// With IF NOT EXISTS, SQLite does nothing where it gives `index <Value> already exists` without it,
// also when the table lacks the columns, and gives every other error as without it.
func checkCreateIndex(t testing.TB, open func(testing.TB) *db, src string, s *stmt.CreateIndex) {
	t.Helper()
	is.Equal(t, 0, s.Parameters(), src)
	table := swapCase(s.Table.Value)
	// with the table of the columns of the index but those of without, by their indexes in s.Columns.
	with := func(without map[int]bool) *db {
		columns := []stmt.Column{{Name: stmt.Name{Value: "s4ql key"}, Type: stmt.TypeInt, PrimaryKey: true}}
		for i := len(s.Columns) - 1; i >= 0; i-- {
			if !without[i] {
				columns = append(columns, stmt.Column{Name: stmt.Name{Value: swapCase(s.Columns[i].Name.Value)}, Type: stmt.TypeInt, NotNull: true})
			}
		}
		d := open(t)
		d.must(createColumns(table, columns))
		return d
	}
	all := map[int]bool{}
	for i := range s.Columns {
		all[i] = true
	}
	alreadyTable := "there is already a table named " + s.Index.Value
	alreadyIndex := "index " + s.Index.Value + " already exists"

	if s.Index.Fold() == s.Table.Fold() {
		// The index has the name of its table, which SQLite never creates.
		sqliteError(t, src, with(nil).exec(src), 1, alreadyTable)
		sqliteError(t, src, with(all).exec(src), 1, alreadyTable)
		sqliteError(t, src, with(nil).exec(canonical(s)), 1, alreadyTable)
	} else {
		d := with(nil)
		is.Equal(t, d.parameters(src), s.Parameters(), src)
		d.must(src)
		want := with(nil)
		want.must(canonical(s))
		if d.schema() != want.schema() {
			t.Fatalf("%q: SQLite records\n%v\nbut for the canonical text\n%v", src, d.schema(), want.schema())
		}
		is.Equal(t, fmt.Sprint([][]string{{"text:" + s.Index.Value, "text:" + table}}), fmt.Sprint(d.indexes()), src)
		_, kept := d.query("select sql from sqlite_schema where type = 'index' and name = ?", s.Index.Value)
		is.Equal(t, fmt.Sprint([][]string{{"text:" + s.SQL}}), fmt.Sprint(kept), src)
		// The index of the primary key, of the origin pk, is the table itself.
		_, list := d.query(`select name, "unique", origin, partial from pragma_index_list(?) where origin <> 'pk'`, table)
		unique := "integer:0"
		if s.Unique {
			unique = "integer:1"
		}
		is.Equal(t, fmt.Sprint([][]string{{"text:" + s.Index.Value, unique, "text:c", "integer:0"}}), fmt.Sprint(list), src)
		var key [][]string
		for _, c := range s.Columns {
			desc := "integer:0"
			if c.Descending {
				desc = "integer:1"
			}
			key = append(key, []string{"text:" + swapCase(c.Name.Value), desc, "text:BINARY", "integer:1"})
		}
		key = append(key, []string{"text:s4ql key", "integer:0", "text:BINARY", "integer:0"})
		_, xinfo := d.query("select name, desc, coll, key from pragma_index_xinfo(?)", s.Index.Value)
		is.Equal(t, fmt.Sprint(key), fmt.Sprint(xinfo), src)
		// already gives SQLite's answer for an index of the name on d: `index <Value> already exists`,
		// or nothing with IF NOT EXISTS.
		already := func(d *db) {
			if s.IfNotExists {
				d.nothing(src)
			} else {
				sqliteError(t, src, d.exec(src), 1, alreadyIndex)
			}
		}
		already(d)

		other := with(all)
		other.must(createFor("s4ql other", "v"))
		other.must(`create index ` + quote(swapCase(s.Index.Value)) + ` on "s4ql other" ("v")`)
		already(other)
		named := with(all)
		named.must(createFor(swapCase(s.Index.Value), "v"))
		sqliteError(t, src, named.exec(src), 1, alreadyTable)
	}

	missingTable := "no such table: main." + s.Table.Value
	sqliteError(t, src, open(t).exec(src), 1, missingTable)
	sqliteError(t, src, open(t).exec(canonical(s)), 1, missingTable)
	if s.Index.Fold() != s.Table.Fold() {
		d := open(t)
		d.must(createFor(swapCase(s.Index.Value), "v"))
		sqliteError(t, src, d.exec(src), 1, missingTable)

		first, last := s.Columns[0].Name, s.Columns[len(s.Columns)-1].Name
		sqliteError(t, src, with(map[int]bool{0: true}).exec(src), 1, noSuchColumn(first))
		sqliteError(t, src, with(map[int]bool{len(s.Columns) - 1: true}).exec(src), 1, noSuchColumn(last))
		sqliteError(t, src, with(all).exec(src), 1, noSuchColumn(first))
	}
}

// checkDropIndex is [checkMeaning] of a DROP INDEX: on a table with an index of the name of s, with
// the case swapped, and another index, src drops the index of the name and leaves the other, as the
// canonical text does. SQLite gives `no such index: <Value>` without the index, also with a table of
// the name of the index. With IF EXISTS, SQLite does nothing there. For a name that starts with
// sqlite_, which no statement gives an index, it gives `no such index` too, and the error of a
// constraint for the index of the primary key of a table, sqlite_autoindex_t_1, also with IF EXISTS.
func checkDropIndex(t testing.TB, open func(testing.TB) *db, src string, s *stmt.DropIndex) {
	t.Helper()
	if strings.HasPrefix(s.Index.Fold(), "sqlite_") {
		d := open(t)
		d.must(createFor("s4ql "+map[bool]string{true: "u", false: "t"}[strings.HasPrefix(s.Index.Fold(), "sqlite_autoindex_s4ql t_")], "v"))
		if s.IfExists {
			d.nothing(src)
		} else {
			sqliteError(t, src, d.exec(src), 1, "no such index: "+s.Index.Value)
		}
		if table, ok := strings.CutPrefix(s.Index.Fold(), "sqlite_autoindex_"); ok && strings.HasSuffix(table, "_1") && len(table) > 2 && !strings.HasPrefix(table, "sqlite_") {
			d.must(createFor(strings.TrimSuffix(table, "_1"), "v"))
			sqliteError(t, src, d.exec(src), 1, "index associated with UNIQUE or PRIMARY KEY constraint cannot be dropped")
			sqliteError(t, src, d.exec(canonical(s)), 1, "index associated with UNIQUE or PRIMARY KEY constraint cannot be dropped")
		}
		return
	}
	other := "other_" + s.Index.Value
	drop := func(sql string) [][]string {
		d := open(t)
		d.must(createFor("s4ql t", "v"))
		d.must(`create index ` + quote(swapCase(s.Index.Value)) + ` on "s4ql t" ("v")`)
		d.must(`create index ` + quote(other) + ` on "s4ql t" ("v")`)
		is.Equal(t, d.parameters(sql), s.Parameters(), sql)
		d.must(sql)
		return d.indexes()
	}
	got := drop(src)
	is.Equal(t, fmt.Sprint([][]string{{"text:" + other, "text:s4ql t"}}), fmt.Sprint(got), src)
	is.Equal(t, fmt.Sprint(drop(canonical(s))), fmt.Sprint(got), src)
	missing := func(d *db) {
		if s.IfExists {
			d.nothing(src)
		} else {
			sqliteError(t, src, d.exec(src), 1, "no such index: "+s.Index.Value)
		}
	}
	missing(open(t))
	d := open(t)
	d.must(createFor(swapCase(s.Index.Value), "v"))
	missing(d)
}

// checkAddColumn is [checkMeaning] of an ALTER TABLE ADD COLUMN, for src and for the canonical text:
// without the table, SQLite gives `no such table: <Value>`; on a table with the name, also in another
// case, the error of [stmt.AddColumn.ColumnError], with its offset, also for a column of the name;
// on such a table with a row, that of [stmt.AddColumn.RowsError]; and otherwise it makes the schema
// of a table that was created with the column after its last one, whose row then holds the default.
func checkAddColumn(t testing.TB, open func(testing.TB) *db, src string, s *stmt.AddColumn) {
	t.Helper()
	c := s.Column
	key := stmt.Column{Name: stmt.Name{Value: c.Name.Value + " s4ql k"}, Type: stmt.TypeInt, PrimaryKey: true}
	other := stmt.Column{Name: stmt.Name{Value: swapCase(c.Name.Value) + " x"}, Type: stmt.TypeText}
	table := swapCase(s.Table.Value)
	// with gives a database that has the table with the columns, and a row in it if row.
	with := func(row bool, columns ...stmt.Column) *db {
		d := open(t)
		d.defaultLimit = func(string) int { return exprStepLimit(c.Default.Expression.Random(), 1, 1, false) }
		d.must(createColumns(table, columns, s.ForeignKeys...))
		if row {
			d.must("insert into " + quote(table) + " (" + quote(key.Name.Value) + ") values (1)")
		}
		return d
	}
	fails := func(sql string, err error, want *sqlerr.Error) {
		t.Helper()
		is.Equal(t, sqlerr.CodeError, want.Code, sql)
		is.Equal(t, sqlerr.CodeError, want.ExtendedCode, sql)
		sqliteError(t, sql, err, 1, want.Message)
		// An offset is one in src, and not in the canonical text.
		if se, _ := errors.AsType[*sqlite.Error](err); se.Offset != want.Offset && (sql == src || want.Offset < 0) {
			t.Fatalf("%q: SQLite gives the offset %v, and the statement %v", sql, se.Offset, want.Offset)
		}
	}
	names := []string{key.Name.Value, other.Name.Value}
	for _, sql := range []string{src, canonical(s)} {
		sqliteError(t, sql, open(t).exec(sql), 1, "no such table: "+s.Table.Value)
		taken := c
		taken.Name = stmt.Name{Raw: quote(swapCase(c.Name.Value)), Value: swapCase(c.Name.Value)}
		taken.PrimaryKey, taken.NotNull, taken.Default = false, false, stmt.Default{}
		fails(sql, with(true, key, taken).exec(sql), s.ColumnError(table, []string{key.Name.Value, taken.Name.Value}))
		if e := s.ColumnError(table, names); e != nil {
			fails(sql, with(false, key, other).exec(sql), e)
			fails(sql, with(true, key, other).exec(sql), e)
			continue
		}
		d := with(false, key, other)
		is.Equal(t, 0, d.parameters(sql), sql)
		d.must(sql)
		if got, want := d.schema(), with(false, key, other, c).schema(); got != want {
			t.Fatalf("%q: SQLite records\n%v\nbut for a table that was created with the column\n%v", sql, got, want)
		}
		d = with(true, key, other)
		if e := s.RowsError(); e != nil {
			fails(sql, d.exec(sql), e)
			continue
		}
		if c.Default.CastOfLiteral() {
			// SQLite computes it.
			d.must(sql)
			continue
		}
		d.must(sql)
		var want stmt.Value = stmt.Null{}
		if c.Default.Value != nil {
			want = c.Default.Value
		}
		is.Equal(t, show(want), show(d.value("select "+quote(c.Name.Value)+" from "+quote(table))), sql)
	}
	is.Equal(t, c.Default.Parameters, s.Parameters(), src)
}

// checkDropColumn is [checkMeaning] of an ALTER TABLE DROP COLUMN, for src and for the canonical text:
// without the table, SQLite gives `no such table: <Value>`; on a table with the name, also in another case,
// `no such column: "<Raw>"` without the column, and `cannot drop PRIMARY KEY column: "<Value>"` for the
// column of the primary key; and otherwise it makes the schema of a table that was created without the
// column, first, in the middle, or last, whose row holds its other values.
func checkDropColumn(t testing.TB, open func(testing.TB) *db, src string, s *stmt.DropColumn) {
	t.Helper()
	table, value := swapCase(s.Table.Value), s.Column.Value
	key := stmt.Column{Name: stmt.Name{Value: value + " s4ql k"}, Type: stmt.TypeInt, PrimaryKey: true}
	other := stmt.Column{Name: stmt.Name{Value: swapCase(value) + " x"}, Type: stmt.TypeText, Default: stmt.Default{Value: stmt.Text("a, b")}}
	dropped := stmt.Column{Name: stmt.Name{Value: swapCase(value)}, Type: stmt.TypeReal, NotNull: true, Default: stmt.Default{Value: stmt.Real(1.5)}}
	with := func(columns ...stmt.Column) *db {
		d := open(t)
		d.must(createColumns(table, columns))
		d.must("insert into " + quote(table) + " (" + quote(columns[0].Name.Value) + ") values (1)")
		return d
	}
	for _, sql := range []string{src, canonical(s)} {
		raw := s.Column.Raw
		if sql != src {
			raw = quote(value)
		}
		sqliteError(t, sql, open(t).exec(sql), 1, "no such table: "+s.Table.Value)
		sqliteError(t, sql, with(key, other).exec(sql), 1, `no such column: "`+raw+`"`)
		first := dropped
		first.PrimaryKey, first.NotNull, first.Type, first.Default = true, false, stmt.TypeInt, stmt.Default{}
		sqliteError(t, sql, with(first, other).exec(sql), 1, `cannot drop PRIMARY KEY column: "`+value+`"`)
		for at := range 3 {
			left := []stmt.Column{key, other}
			d := with(slices.Insert(slices.Clone(left), max(at, 1), dropped)...)
			if at == 0 {
				// The key is last, so that the column is the first.
				d = open(t)
				d.must(createColumns(table, []stmt.Column{dropped, key, other}))
				d.must("insert into " + quote(table) + " (" + quote(key.Name.Value) + ") values (1)")
			}
			is.Equal(t, 0, d.parameters(sql), sql)
			d.must(sql)
			want := with(left...)
			if got, want := d.schema(), want.schema(); got != want {
				t.Fatalf("%q: SQLite records\n%v\nbut for a table that was created without the column\n%v", sql, got, want)
			}
			all := "select * from " + quote(table)
			_, got := d.query(all)
			_, rows := want.query(all)
			is.Equal(t, fmt.Sprint(rows), fmt.Sprint(got), sql)
		}
	}
	is.Equal(t, 0, s.Parameters(), src)
}

// checkRenameColumn is [checkMeaning] of an ALTER TABLE RENAME COLUMN, for src and for the canonical text:
// without the table, SQLite gives `no such table: <Value>`; on a table with the name, also in another
// case, the errors of [stmt.RenameColumn.ColumnError] and [stmt.RenameColumn.NameError], for another
// column of the new name before and after the renamed one; and otherwise it makes the schema of a table that
// was created with the new name.
func checkRenameColumn(t testing.TB, open func(testing.TB) *db, src string, s *stmt.RenameColumn) {
	t.Helper()
	table := swapCase(s.Table.Value)
	column := func(name string) stmt.Column {
		return stmt.Column{Name: stmt.Name{Value: name}, Type: stmt.TypeInt}
	}
	key := column(s.Column.Value + s.New.Value + " s4ql k")
	key.PrimaryKey = true
	old, renamed, other := column(swapCase(s.Column.Value)), column(s.New.Value), column(swapCase(s.New.Value))
	same := s.Column.Fold() == s.New.Fold()
	for _, sql := range []string{src, canonical(s)} {
		s := *s
		if sql != src {
			s.Column.Raw = quote(s.Column.Value)
		}
		fails := func(offset int, columns []stmt.Column, of func(names []string) *sqlerr.Error) {
			t.Helper()
			var names []string
			for _, c := range columns {
				names = append(names, c.Name.Value)
			}
			want := of(names)
			if want == nil {
				t.Fatalf("%q: the statement gives no error on a table of the columns %q", sql, names)
			}
			d := open(t)
			d.must(createColumns(table, columns))
			is.Equal(t, offset, want.Offset, sql)
			err := d.exec(sql)
			sqliteError(t, sql, err, 1, want.Message)
			// An offset is one in src, and not in the canonical text.
			if se, _ := errors.AsType[*sqlite.Error](err); se.Offset != offset && (sql == src || offset < 0) {
				t.Fatalf("%q: SQLite gives the offset %v, and the statement %v", sql, se.Offset, offset)
			}
		}
		sqliteError(t, sql, open(t).exec(sql), 1, "no such table: "+s.Table.Value)
		fails(s.Column.Offset, []stmt.Column{key}, s.ColumnError)
		if !same {
			duplicate := func(names []string) *sqlerr.Error { return s.NameError(table, names) }
			fails(-1, []stmt.Column{key, old, other}, duplicate)
			fails(-1, []stmt.Column{other, key, old}, duplicate)
		}
		d, want := open(t), open(t)
		columns := []stmt.Column{key, old, column(key.Name.Value + "x")}
		d.must(createColumns(table, columns))
		names := []string{key.Name.Value, old.Name.Value, key.Name.Value + "x"}
		is.True(t, s.ColumnError(names) == nil && s.NameError(table, names) == nil, sql)
		is.Equal(t, 0, d.parameters(sql), sql)
		d.must(sql)
		columns[1] = renamed
		want.must(createColumns(table, columns))
		is.Equal(t, want.schema(), d.schema(), sql)
	}
}

// checkRenameTable is [checkMeaning] of an ALTER TABLE RENAME TO, for src and for the canonical text:
// without the table, SQLite gives `no such table: <Value>`; for a new name that the table itself, another
// table, or an index has, in any case, that of [stmt.RenameTable.TakenError]; and otherwise it makes the
// schema of a table that was created with the new name.
func checkRenameTable(t testing.TB, open func(testing.TB) *db, src string, s *stmt.RenameTable) {
	t.Helper()
	table, taken := swapCase(s.Table.Value), swapCase(s.New.Value)
	for _, sql := range []string{src, canonical(s)} {
		sqliteError(t, sql, open(t).exec(sql), 1, "no such table: "+s.Table.Value)
		is.Equal(t, -1, s.TakenError().Offset, sql)
		d := open(t)
		d.must(createFor(table, "v"))
		if s.Table.Fold() == s.New.Fold() {
			sqliteError(t, sql, d.exec(sql), 1, s.TakenError().Message)
			continue
		}
		is.Equal(t, 0, d.parameters(sql), sql)
		d.must(sql)
		want := open(t)
		want.must(createFor(s.New.Value, "v"))
		is.Equal(t, want.schema(), d.schema(), sql)
		for _, take := range []string{createFor(taken, "v"), "create index " + quote(taken) + " on " + quote(table) + " (v)"} {
			d := open(t)
			d.must(createFor(table, "v"))
			d.must(take)
			sqliteError(t, sql, d.exec(sql), 1, s.TakenError().Message)
		}
	}
}

// checkCreateTable is [checkMeaning] of a CREATE TABLE: the schema that SQLite records for src is
// that of the canonical text, with the names, the types, the primary key, and the options of s; a
// second run gives `table <Raw> already exists`. For a statement with an error of its columns, SQLite
// gives that error on a database without the table, for src and for the canonical text, and `table
// <Raw> already exists` on a database with it. With IF NOT EXISTS, SQLite does nothing where it gives
// `already exists` without it, also on a table of the name with other columns, and gives `there is
// already an index named <Value>` on a database with an index of the name.
func checkCreateTable(t testing.TB, open func(testing.TB) *db, src string, s *stmt.CreateTable) {
	t.Helper()
	// already gives SQLite's answer for a table of the name on d.
	already := func(d *db) {
		if s.IfNotExists {
			d.nothing(src)
		} else {
			sqliteError(t, src, d.exec(src), 1, "table "+s.Table.Raw+" already exists")
		}
	}
	if s.IfNotExists {
		d := open(t)
		d.must(createFor("s4ql t", "v"))
		d.must(`create index ` + quote(swapCase(s.Table.Value)) + ` on "s4ql t" ("v")`)
		sqliteError(t, src, d.exec(src), 1, "there is already an index named "+s.Table.Value)
	}
	if e := s.ColumnsError(); e != nil {
		is.Equal(t, sqlerr.CodeError, e.Code, src)
		is.Equal(t, sqlerr.CodeError, e.ExtendedCode, src)
		err := open(t).exec(src)
		sqliteError(t, src, err, 1, e.Message)
		if se, _ := errors.AsType[*sqlite.Error](err); se.Offset != e.Offset {
			t.Fatalf("%q: SQLite gives the offset %v, and ColumnsError %v", src, se.Offset, e.Offset)
		}
		sqliteError(t, src, open(t).exec(canonical(s)), 1, e.Message)
		d := open(t)
		d.must(createFor(swapCase(s.Table.Value), "v"))
		if s.IfNotExists {
			// SQLite prepares the statement where the table exists, with the parameters of its defaults.
			is.Equal(t, d.parameters(src), s.Parameters(), src)
		}
		already(d)
		return
	}
	d := open(t)
	is.Equal(t, d.parameters(src), s.Parameters(), src)
	d.must(src)
	_, kept := d.query("select sql from sqlite_schema where name = ?", s.Table.Value)
	is.Equal(t, fmt.Sprint([][]string{{"text:" + s.SQL}}), fmt.Sprint(kept), src)
	nDefaultExprs := 0
	defaultExpr := map[string]bool{}
	randomDefault := map[string]bool{}
	for _, c := range s.Columns {
		if c.Default.Expression.Present() {
			nDefaultExprs++
			defaultExpr[c.Name.Fold()] = true
			if c.Default.Expression.Random() {
				randomDefault[c.Name.Fold()] = true
			}
		}
	}
	defaultLimit := func(col string) int {
		f := (stmt.Name{Value: col}).Fold()
		if !defaultExpr[f] {
			return 0
		}
		return exprStepLimit(randomDefault[f], nDefaultExprs, 1, false)
	}
	d.defaultLimit = defaultLimit
	got := d.schema()
	want := open(t)
	want.must(canonical(s))
	want.defaultLimit = defaultLimit
	if got != want.schema() {
		t.Fatalf("%q: SQLite records\n%v\nbut for the canonical text\n%v", src, got, want.schema())
	}
	_, list := d.query("select * from pragma_table_list where schema = 'main' and name <> 'sqlite_schema'")
	is.Equal(t, fmt.Sprint([][]string{{"text:main", "text:" + s.Table.Value, "text:table", fmt.Sprint("integer:", len(s.Columns)), "integer:1", "integer:1"}}), fmt.Sprint(list), src)
	// A column is NOT NULL if it says so, and the primary key of a WITHOUT ROWID table is whether it
	// says so or not.
	var columns [][]string
	for i, c := range s.Columns {
		pk, notNull := "integer:0", "integer:0"
		if c.PrimaryKey {
			pk = fmt.Sprint("integer:", slices.Index(s.Key(), i)+1)
		}
		if c.PrimaryKey || c.NotNull {
			notNull = "integer:1"
		}
		// SQLite keeps the text of the literal of a DEFAULT, with its sign, as the default, and of a
		// DEFAULT in parentheses what they hold, without the spaces at its ends.
		dflt := "null:"
		if c.Default.Present() {
			dflt = "text:" + src[c.Default.Span.Start:c.Default.Span.End]
		}
		columns = append(columns, []string{fmt.Sprint("integer:", i), "text:" + c.Name.Value, "text:" + c.Type.String(), notNull, dflt, pk, "integer:0"})
	}
	_, got2 := d.query("select * from pragma_table_xinfo(?)", s.Table.Value)
	is.Equal(t, fmt.Sprint(columns), fmt.Sprint(got2), src)
	checkDefaults(t, open, src, s)
	already(d)
	if s.IfNotExists {
		other := open(t)
		other.must(createFor(swapCase(s.Table.Value), "s4ql other"))
		already(other)
	}
}

// checkDefaults of the create table s, which src holds and which has no error of its columns: on the
// table that src creates, and on the one that its canonical text creates, an insert with a list of
// columns that leaves out a column with a DEFAULT, and gives the other columns a value each, stores
// the value of the DEFAULT, as SQLite gives it to the text of its literal. For DEFAULT NULL, the insert stores NULL, or gives `NOT NULL constraint failed` for a
// column that is NOT NULL or the primary key, as for a column without a DEFAULT; and for a primary
// key with a DEFAULT that is not NULL, a second insert gives `UNIQUE constraint failed`.
//
// The value of a DEFAULT that is an expression is the one that SQLite gives the expression with
// every operator in parentheses of its own, so that SQLite reads the text of src with the tree of s,
// and each of its literals has the value that SQLite gives its text. Where that value is not of the
// type that [stmt.TypeOf] gives the expression, as where SQLite gives a real for integers that
// overflow, or NULL for a division by zero, no insert is checked: SQLite converts or refuses the
// value, which s4ql does not copy.
func checkDefaults(t testing.TB, open func(testing.TB) *db, src string, s *stmt.CreateTable) {
	t.Helper()
	values := map[stmt.Type]string{stmt.TypeInt: "7", stmt.TypeInteger: "8", stmt.TypeReal: "2.5", stmt.TypeText: "'b'", stmt.TypeBlob: "x'02'"}
	nDefaultExprs := 0
	for _, c := range s.Columns {
		if c.Default.Expression.Present() {
			nDefaultExprs++
		}
	}
	for i, c := range s.Columns {
		if c.Default.Value == nil && !c.Default.Expression.Present() {
			continue
		}
		limit := 0
		if c.Default.Expression.Present() {
			limit = exprStepLimit(c.Default.Expression.Random(), nDefaultExprs, 1, false)
		}
		stored := c.Default.Value
		tooBig := false
		if e := c.Default.Expression; e.Present() {
			checkExprLiterals(t, open, src, []stmt.Expression{e})
			v, err := open(t).tryValue("select "+parenthesized(e)+" as d", limit)
			switch {
			case isTooBig(err):
				tooBig = true
			case err != nil:
				t.Fatalf("%q: %v", "select "+parenthesized(e), err)
			default:
				stored = v
				if !sameType(stmt.TypeOf(e), stored) {
					stored = nil
				}
			}
		}
		got, err := open(t).tryValue("select "+src[c.Default.Span.Start:c.Default.Span.End]+" as d", limit)
		if tooBig {
			sqliteError(t, src, err, 18, "string or blob too big")
		} else {
			if err != nil {
				t.Fatalf("%q: %v", "select "+src[c.Default.Span.Start:c.Default.Span.End], err)
			}
			if stored != nil && show(got) != show(stored) {
				t.Fatalf("%q: the default of %v is %v, SQLite gives %v for its text", src, c.Name.Value, show(stored), show(got))
			}
		}
		if !tooBig && stored == nil {
			continue
		}
		var names, given []string
		for j, o := range s.Columns {
			if j != i {
				names, given = append(names, quote(o.Name.Value)), append(given, values[o.Type])
			}
		}
		insert := "insert into " + quote(s.Table.Value) + " default values"
		if names != nil {
			insert = fmt.Sprintf("insert into %v (%v) values (%v)", quote(s.Table.Value), strings.Join(names, ", "), strings.Join(given, ", "))
		}
		tooBigInsert := false
		for _, create := range []string{src, canonical(s)} {
			d := open(t)
			d.must(create)
			if s.ForeignKeys != nil {
				// No parent has a row, or is there.
				d.must("pragma foreign_keys = off")
			}
			d.stepLimit = limit
			if tooBig {
				sqliteError(t, src, d.exec(insert), 18, "string or blob too big")
				continue
			}
			_, null := stored.(stmt.Null)
			if null && (c.PrimaryKey || c.NotNull) {
				sqliteError(t, src, d.exec(insert), 1299, "NOT NULL constraint failed: "+s.Table.Value+"."+c.Name.Value)
				continue
			}
			err := d.exec(insert)
			if isTooBig(err) {
				if create == src {
					tooBigInsert = true
				} else if !tooBigInsert {
					t.Fatalf("%q: %q gives %v for the canonical text, succeeded for src", src, insert, err)
				}
				continue
			}
			if err != nil {
				t.Fatalf("%q: %v", insert, err)
			}
			if create != src && tooBigInsert {
				t.Fatalf("%q: %q gave string or blob too big for src, succeeded for the canonical text", src, insert)
			}
			want := stored
			got := d.value("select " + quote(c.Name.Value) + " from " + quote(s.Table.Value))
			if show(got) != show(want) {
				t.Fatalf("%q: %q stores %v in %v, want %v", src, insert, show(got), c.Name.Value, show(want))
			}
			if c.PrimaryKey {
				var key []string
				for _, i := range s.Key() {
					key = append(key, s.Table.Value+"."+s.Columns[i].Name.Value)
				}
				sqliteError(t, src, d.exec(insert), 1555, "UNIQUE constraint failed: "+strings.Join(key, ", "))
			}
		}
	}
}

// checkInsert is [checkMeaning] of an INSERT: the value of each literal is the one that SQLite gives
// its text; on a table of the columns that src names, created with the case of the names swapped and
// in another order, src stores its values in the columns that it names, as the canonical text does; a
// second run gives `UNIQUE constraint failed` with the names as the table stores them; with a NULL,
// a table whose columns say NOT NULL gives `NOT NULL constraint failed`, as [checkNotNull] says; and
// SQLite gives `no such table`, `has no column named`, a wrong number of values, or `values for` with
// the names and the numbers of s. When every value is NULL, no column can be the primary key of a
// table that holds them, and only the stored values are not checked.
func checkInsert(t testing.TB, open func(testing.TB) *db, src string, s *stmt.Insert) {
	t.Helper()
	if s.More != nil || valueExpressions(s) != nil {
		checkRows(t, open, src, s)
		return
	}
	checkLiterals(t, open, src, s.Values)
	table := swapCase(s.Table.Value)
	sqliteError(t, src, open(t).exec(src, parameterArgs(src, s)...), 1, "no such table: "+s.Table.Value)
	n := len(s.Values)

	// The columns of RETURNING, once each, in the order of the text. Without a list, the table has as
	// many columns as the statement has values, so it holds the columns of RETURNING only if they are
	// not more.
	returned := distinct(s.Returning.Columns)
	unfit := s.Returning.Present() && s.Columns == nil && len(returned) > n

	// The columns of the table, by the values that they get, in the order of the values, with the
	// case of their names swapped. Without a list of columns, they are named c1, c2, and so on, or for
	// a statement with RETURNING, the first by the columns of RETURNING and the others s4ql c2, s4ql c3,
	// and so on.
	var names []string
	if s.Columns == nil {
		for i := range n {
			switch {
			case s.Returning.Present() && !unfit && i < len(returned):
				names = append(names, swapCase(returned[i].Value))
			case s.Returning.Present():
				names = append(names, fmt.Sprint("s4ql c", i+1))
			default:
				names = append(names, fmt.Sprint("c", i+1))
			}
		}
	} else {
		for _, c := range s.Columns {
			names = append(names, swapCase(c.Value))
		}
	}
	if s.Columns != nil && len(s.Columns) != n {
		// SQLite counts the values against the list once it has found the table and its columns.
		d := open(t)
		d.must(createColumns(table, intColumns(names, 0)))
		sqliteError(t, src, d.exec(src, parameterArgs(src, s)...), 1, fmt.Sprintf("%v values for %v columns", n, len(s.Columns)))
		return
	}

	// The values, with a parameter bound to an integer, and the columns of the table, of the type of
	// their value, with the primary key on the first value that is not NULL. A column of a NULL is of
	// any type, and takes NULL; every other column says NOT NULL.
	values, args := s.Values, parameterArgs(src, s)
	stored := make([]stmt.Value, n)
	columns := make([]stmt.Column, n)
	key := -1
	a := 0
	for i, v := range values {
		stored[i] = v.Value
		if v.Parameter > 0 {
			stored[i] = stmt.Integer(args[a])
			a++
		}
		_, null := stored[i].(stmt.Null)
		columns[i] = stmt.Column{Name: stmt.Name{Value: names[i]}, Type: typeFor(v.Value), NotNull: !null}
		if null {
			columns[i].Type = stmttest.Types[(len(src)+i)%len(stmttest.Types)]
		} else if key < 0 {
			key = i
			columns[i].PrimaryKey, columns[i].NotNull = true, false
		}
	}
	// With a list, the table has its columns in the reverse order, so that the values go by name, and
	// after them the columns of RETURNING that the list does not name, each with a DEFAULT of its own,
	// which the insert stores in it.
	tableColumns := slices.Clone(columns)
	if s.Columns != nil {
		slices.Reverse(tableColumns)
		listed := map[string]bool{}
		for _, c := range s.Columns {
			listed[c.Fold()] = true
		}
		for i, r := range returned {
			if !listed[r.Fold()] {
				tableColumns = append(tableColumns, stmt.Column{Name: stmt.Name{Value: swapCase(r.Value)}, Type: stmt.TypeInt,
					Default: stmt.Default{Value: stmt.Integer(1000 + i)}})
			}
		}
	}
	nulls := map[string]bool{}
	for i, v := range stored {
		if _, ok := v.(stmt.Null); ok {
			nulls[names[i]] = true
		}
	}
	// A table that lacks a column of RETURNING gives SQLite's error for it before any other, which
	// checkReturningMissing checks.
	if !unfit {
		checkNotNull(t, open, src, table, tableColumns, nulls, args)
	}
	// When every value is NULL, no column of the table can be its primary key, and no table stores the
	// row.
	if key >= 0 && !unfit {
		read := "select " + strings.Join(quoted(names), ", ") + " from " + quote(table)
		run := func(sql string) *db {
			d := open(t)
			d.must(createColumns(table, tableColumns))
			is.Equal(t, d.parameters(sql), s.Parameters(), sql)
			d.must(sql, args...)
			return d
		}
		d := run(src)
		_, rows := d.query(read)
		want := make([]string, n)
		for i := range n {
			want[i] = show(stored[i])
		}
		got := make([]string, n)
		for i := range n {
			got[i] = show(d.valueAt(read, i))
		}
		is.Equal(t, fmt.Sprint(want), fmt.Sprint(got), src)
		is.Equal(t, 1, len(rows), src)
		sqliteError(t, src, d.exec(src, args...), 1555, "UNIQUE constraint failed: "+table+"."+names[key])
		c := run(canonical(s))
		for i := range n {
			is.Equal(t, got[i], show(c.valueAt(read, i)), src)
		}
		if s.Returning.Present() {
			checkInsertReturning(t, open, src, s, createColumns(table, tableColumns), table, args)
		}
	}
	checkReturningMissing(t, open, src, s, table, names, args)

	// SQLite prints the name of the table as the statement writes it, and the table has it with the
	// case swapped.
	other := open(t)
	if s.Columns == nil {
		// One column more than the values.
		other.must(createColumns(table, intColumns(append(slices.Clone(names), "s4ql extra"), 0)))
		sqliteError(t, src, other.exec(src, args...), 1, fmt.Sprintf("table %v has %v columns but %v values were supplied", s.Table.Value, n+1, n))
		return
	}
	// A table without the first column of the list: SQLite names the first column that it does not
	// find, in the order of the list.
	other.must(createColumns(table, intColumns(append([]string{"s4ql other"}, names[1:]...), 0)))
	sqliteError(t, src, other.exec(src, args...), 1, "table "+s.Table.Value+" has no column named "+s.Columns[0].Value)
}

// conflictExpressions of the ON CONFLICT clause c: the expressions of its assignments and of its
// conditions.
func conflictExpressions(c stmt.Conflict) []stmt.Expression {
	var expressions []stmt.Expression
	for _, a := range c.Set {
		expressions = append(expressions, a.Value.Expression)
	}
	for _, w := range leaves(c.Where) {
		expressions = append(expressions, conditionExpressions(w)...)
	}
	return slices.DeleteFunc(expressions, func(e stmt.Expression) bool { return !e.Present() })
}

// conditionExpressions of the condition c: the expression that it tests, that of its value, and that
// of each element of its list, those that it has.
func conditionExpressions(c stmt.Condition) []stmt.Expression {
	all := []stmt.Expression{c.Expression, c.Tested.Expression, c.Value.Expression}
	for _, v := range c.List {
		all = append(all, v.Expression)
	}
	return slices.DeleteFunc(all, func(e stmt.Expression) bool { return !e.Present() })
}

// checkRows is [checkMeaning] of an INSERT of several rows, or with an expression in its values, with ON
// CONFLICT or without. Each literal has the value that SQLite gives its text. SQLite gives `too many columns in result set` for a first
// row of more than 2,000 values, and `all VALUES must have the same number of terms` for rows that
// differ in number, both before it looks the table up, and then `no such table`, and then the error of
// a name in the values. On a table of a column of the type ANY for each name of the statement, src does
// what its canonical text does, and what the text does in which every operator has parentheses of its
// own, so that SQLite reads the trees of s, and what an insert of each of its rows does, one after the other, in a transaction that ends at the
// first that fails: the same rows of RETURNING, or none and the same error, and the same rows left in
// the table, which are those from before where one fails. The table is empty, or has a row of the key
// of one of the rows of the insert.
func checkRows(t testing.TB, open func(testing.TB) *db, src string, s *stmt.Insert) {
	t.Helper()
	n := len(s.Values)
	args := make([]stmt.Value, s.Parameters())
	for i := range args {
		args[i] = stmt.Integer((i + len(src)) % 7)
	}
	for _, row := range s.Rows() {
		checkLiterals(t, open, src, row)
	}
	checkExprLiterals(t, open, src, slices.Concat(valueExpressions(s), conflictExpressions(s.Conflict)))
	_, _, err := open(t).run(src, args)
	if e := s.RowsError(); e != nil {
		sqliteError(t, src, err, 1, e.Message)
		return
	}
	sqliteError(t, src, err, 1, "no such table: "+s.Table.Value)

	named := slices.Concat(s.Conflict.Target, s.Columns)
	for _, a := range s.Conflict.Set {
		named = append(named, a.Column)
	}
	for _, c := range s.Conflict.Where {
		if c.Column != (stmt.Name{}) {
			named = append(named, c.Column)
		}
	}
	for _, e := range conflictExpressions(s.Conflict) {
		for _, node := range nodesOf(e) {
			if node.Kind == stmt.ExprColumn || node.Kind == stmt.ExprExcluded {
				named = append(named, node.Column)
			}
		}
	}
	var names []string
	for _, c := range distinct(append(named, s.Returning.Columns...)) {
		names = append(names, swapCase(c.Value))
	}
	for i := 1; s.Columns == nil && len(names) < n; i++ {
		pad := fmt.Sprint("s4ql c", i)
		if !slices.ContainsFunc(names, func(name string) bool { return strings.EqualFold(name, pad) }) {
			names = append(names, pad)
		}
	}
	if len(names) > 2000 {
		return
	}
	table := swapCase(s.Table.Value)
	create := "create table " + quote(table) + " (" + strings.Join(quoted(names), " any, ") + " any, primary key (" + quote(names[0]) + ")) strict, without rowid"
	if want := firstValueColumn(s); want != "" {
		d := open(t)
		d.must(create)
		failsWithOne(t, d, src, args, want)
		return
	}
	switch {
	case s.Columns != nil && len(s.Columns) != n:
		d := open(t)
		d.must(create)
		_, _, err := d.run(src, args)
		sqliteError(t, src, err, 1, fmt.Sprintf("%v values for %v columns", n, len(s.Columns)))
		return
	case s.Columns == nil && len(names) != n:
		d := open(t)
		d.must(create)
		_, _, err := d.run(src, args)
		sqliteError(t, src, err, 1, fmt.Sprintf("table %v has %v columns but %v values were supplied", s.Table.Value, len(names), n))
		return
	}

	// Each row as a statement of its own, with its arguments.
	var singles []string
	var singleArgs [][]stmt.Value
	bound := 0
	for _, row := range s.Rows() {
		single := *s
		single.Values, single.More = row, nil
		of := single.Parameters() - (&stmt.Insert{Conflict: s.Conflict}).Parameters()
		singles = append(singles, canonical(&single))
		singleArgs = append(singleArgs, slices.Clone(args[bound:bound+of]))
		bound += of
	}
	for i := range singleArgs {
		singleArgs[i] = append(singleArgs[i], args[bound:]...)
	}
	// The column of the key among the values, or -1.
	key := 0
	if s.Columns != nil {
		key = slices.IndexFunc(s.Columns, func(c stmt.Name) bool { return swapCase(c.Value) == names[0] })
	}
	keys := []stmt.Value{nil}
	for i, row := range s.Rows() {
		if key < 0 {
			break
		}
		v := row[key].Value
		if p := row[key].Parameter; p > 0 {
			v = args[p-1]
		}
		if e := row[key].Expression; e.Present() {
			var own []stmt.Value
			for _, n := range nodesOf(e) {
				if n.Kind == stmt.ExprParameter {
					own = append(own, args[n.Parameter-1])
				}
			}
			d := open(t)
			d.stepLimit = exprStepLimit(e.Random(), 1, 1, false)
			_, rows, err := d.run("select "+canonicalExpression(e), own)
			if err != nil {
				continue
			}
			v = rows[0][0]
		}
		if _, null := v.(stmt.Null); !null && (i < 3 || i == len(s.More)) {
			keys = append(keys, v)
		}
	}
	for _, held := range keys {
		run := func(texts []string, args [][]stmt.Value) (string, string) {
			d := open(t)
			d.must(create)
			if held != nil {
				row := make([]stmt.Value, len(names))
				for i := range row {
					row[i] = expressionSamples[i%len(expressionSamples)]
				}
				row[0] = held
				d.insert(table, [][]stmt.Value{row})
			}
			d.must("begin")
			d.stepLimit = exprStepLimit(hasRandomblob(s), max(len(names), len(s.Returning.Columns)), 3*len(s.Rows()), true)
			var given strings.Builder
			failed := ""
			for i, sql := range texts {
				_, rows, err := d.run(sql, args[i])
				if err != nil {
					failed = err.Error()
					break
				}
				for _, row := range rows {
					fmt.Fprintln(&given, showRows([][]stmt.Value{row}))
				}
			}
			d.stepLimit = 0
			if d.c.Autocommit() {
				// SQLite rolls the transaction back for a value that is too big in a statement of one row.
				is.True(t, strings.Contains(failed, "string or blob too big"), failed)
				given.Reset()
			} else if failed != "" && len(texts) > 1 {
				d.must("rollback")
				given.Reset()
			} else {
				d.must("commit")
			}
			_, left := d.query("select * from " + quote(table))
			return failed, given.String() + fmt.Sprintln(left)
		}
		failed, got := run([]string{src}, [][]stmt.Value{args})
		if strings.Contains(failed, "interrupt") {
			continue
		}
		canonicalFailed, canonicalGot := run([]string{canonical(s)}, [][]stmt.Value{args})
		rowFailed, rowGot := run(singles, singleArgs)
		if failed != rowFailed && slices.ContainsFunc([]string{failed, rowFailed}, func(f string) bool { return strings.Contains(f, "string or blob too big") }) {
			// With RETURNING, SQLite measures the values of every row before it writes the first, so under
			// the step limit of this check the statement can fail there, and its rows for another reason.
			continue
		}
		is.Equal(t, failed, canonicalFailed, src)
		is.Equal(t, failed, rowFailed, src)
		treeFailed, treeGot := run([]string{insertText(s, parenthesized)}, [][]stmt.Value{args})
		is.Equal(t, failed, treeFailed, src)
		if !hasRandomblob(s) {
			is.Equal(t, got, treeGot, src)
			is.Equal(t, got, canonicalGot, src)
			is.Equal(t, got, rowGot, src)
		}
	}
}

// insertText of the insert s, as [canonical] writes it, with each expression of its values and of its
// ON CONFLICT clause as expression writes it.
func insertText(s *stmt.Insert, expression func(stmt.Expression) string) string {
	var rows []string
	for _, row := range s.Rows() {
		var values []string
		for _, v := range row {
			if v.Expression.Present() {
				values = append(values, expression(v.Expression))
			} else {
				values = append(values, canonicalTerm(v))
			}
		}
		rows = append(rows, "("+strings.Join(values, ", ")+")")
	}
	list := ""
	if s.Columns != nil {
		list = " (" + quoteNames(s.Columns) + ")"
	}
	source := "values " + strings.Join(rows, ", ")
	if s.Select != nil {
		source = canonical(s.Select)
	}
	return fmt.Sprintf("insert into %v%v %v%v%v", quote(s.Table.Value), list, source,
		canonicalConflict(s.Conflict, expression), canonicalReturning(s.Returning, canonicalExpression))
}

// valueExpressions of the insert s: the expressions of its values, in the order of the text.
func valueExpressions(s *stmt.Insert) []stmt.Expression {
	var expressions []stmt.Expression
	for _, row := range s.Rows() {
		for _, v := range row {
			if v.Expression.Present() {
				expressions = append(expressions, v.Expression)
			}
		}
	}
	return expressions
}

// firstValueColumn of the insert s: the error of the values of s that SQLite gives on a table that has
// its columns, for a name in them or for the numbers of values, or "".
func firstValueColumn(s *stmt.Insert) string {
	var shapes []stmt.RowShape
	for _, row := range s.Rows() {
		shapes = append(shapes, stmt.ShapeOf(row, func(v stmt.Term) stmt.Expression { return v.Expression }))
	}
	err := stmt.NamesError(shapes, func(row int) error {
		for _, v := range s.Rows()[row] {
			if columns := expressionColumns(v.Expression); len(columns) > 0 {
				// SQLite looks for the arguments of an operator from the left to the right, but not of
				// each: the message is one of those of the value.
				var messages []string
				for _, c := range columns {
					messages = append(messages, noSuchColumn(c))
				}
				return errors.New(strings.Join(messages, "\x00"))
			}
		}
		return nil
	})
	if err == nil {
		return ""
	}
	if e, ok := errors.AsType[*sqlerr.Error](err); ok {
		return e.Message
	}
	return err.Error()
}

// conflictKey is the name of the column that the tables of the checks of s, an insert with ON CONFLICT,
// have as their primary key: the first of its target, and without a target the first of its list, or the
// zero Name without a list.
func conflictKey(s *stmt.Insert) stmt.Name {
	if named := slices.Concat(s.Conflict.Target, s.Columns); len(named) > 0 {
		return named[0]
	}
	return stmt.Name{}
}

// checkUpsert is [checkMeaning] of an INSERT with ON CONFLICT. Each literal has the value that SQLite
// gives its text, and SQLite gives `no such table` for src without the table. On a table of a column
// of the type ANY for each name of the statement, with the column of [conflictKey] as its primary key,
// src does what its canonical text does, and what the text does in which every operator of the clause
// has parentheses of its own, so that SQLite reads the clause with the tree of s: on the empty table,
// which takes the row, and on tables with a row of the key of the row of the insert, with values from
// [expressionSamples], and another row. The three give the same rows of RETURNING, the same error,
// the same count of changes, and the same rows left in the table. Without a list of columns, the
// table has a column for each value, and the check is made only if the statement names no more
// columns than that, and in no case for more than 2,000 names. With a list of another number of
// columns than values, SQLite gives `N values for M columns`, and with a target of more than one
// column, which no index of such a table has, `ON CONFLICT clause does not match any PRIMARY KEY or
// UNIQUE constraint`.
func checkUpsert(t testing.TB, open func(testing.TB) *db, src string, s *stmt.Insert) {
	t.Helper()
	if s.More != nil || valueExpressions(s) != nil {
		checkRows(t, open, src, s)
		return
	}
	checkLiterals(t, open, src, s.Values)
	expressions := conflictExpressions(s.Conflict)
	checkExprLiterals(t, open, src, expressions)
	args := make([]stmt.Value, s.Parameters())
	for i := range args {
		args[i] = expressionSamples[(len(src)+3*i)%len(expressionSamples)]
	}
	_, _, err := open(t).run(src, args)
	sqliteError(t, src, err, 1, "no such table: "+s.Table.Value)

	// The names of the statement, once each, the target first.
	named := slices.Concat(s.Conflict.Target, s.Columns)
	for _, a := range s.Conflict.Set {
		named = append(named, a.Column)
	}
	for _, c := range leaves(s.Conflict.Where) {
		if c.Column != (stmt.Name{}) {
			named = append(named, c.Column)
		}
	}
	for _, e := range expressions {
		for _, n := range nodesOf(e) {
			if n.Kind == stmt.ExprColumn || n.Kind == stmt.ExprExcluded {
				named = append(named, n.Column)
			}
		}
	}
	named = distinct(append(named, s.Returning.Columns...))
	var names []string
	for _, n := range named {
		names = append(names, swapCase(n.Value))
	}
	if len(names) > 2000 {
		// No table has more columns, SQLITE_MAX_COLUMN.
		return
	}
	if s.Columns != nil && len(s.Columns) != len(s.Values) {
		// SQLite counts the values against the list once it has found the table, before the target.
		d := open(t)
		d.must(createColumns(swapCase(s.Table.Value), intColumns(names, 0)))
		_, _, err := d.run(src, args)
		sqliteError(t, src, err, 1, fmt.Sprintf("%v values for %v columns", len(s.Values), len(s.Columns)))
		return
	}
	if s.Columns == nil {
		if len(names) > len(s.Values) {
			return
		}
		for i := len(names); i < len(s.Values); i++ {
			names = append(names, fmt.Sprint("s4ql c", i+1))
		}
	}
	var defs []string
	for i, n := range names {
		if i == 0 {
			defs = append(defs, quote(n)+" any primary key")
		} else {
			defs = append(defs, quote(n)+" any")
		}
	}
	table := swapCase(s.Table.Value)
	create := fmt.Sprintf("create table %v (%v) strict, without rowid", quote(table), strings.Join(defs, ", "))
	if len(s.Conflict.Target) > 1 {
		for _, sql := range []string{src, canonical(s), insertText(s, parenthesized)} {
			d := open(t)
			d.must(create)
			_, _, err := d.run(sql, args)
			sqliteError(t, sql, err, 1, "ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint")
		}
		return
	}

	// The key of the row of the insert, which an argument of NULL would leave without one.
	key := -1
	if s.Columns == nil {
		key = 0
	}
	for i, c := range s.Columns {
		if c.Fold() == conflictKey(s).Fold() {
			key = i
		}
	}
	var keyValue stmt.Value
	if key >= 0 {
		keyValue = s.Values[key].Value
		if p := s.Values[key].Parameter; p > 0 {
			if _, ok := args[p-1].(stmt.Null); ok {
				args[p-1] = stmt.Integer(1)
			}
			keyValue = args[p-1]
		}
	}
	_, null := keyValue.(stmt.Null)
	keyed := keyValue != nil && !null
	states := [][][]stmt.Value{nil}
	if keyed {
		// The value that the insert gives each column of the table, or nil.
		proposed := make([]stmt.Value, len(names))
		for i, v := range s.Values {
			j := i
			if s.Columns != nil {
				j = slices.IndexFunc(named, func(n stmt.Name) bool { return n.Fold() == s.Columns[i].Fold() })
			}
			proposed[j] = v.Value
			if v.Parameter > 0 {
				proposed[j] = args[v.Parameter-1]
			}
		}
		// Each sample in each column, a row with the values of the insert, and rows with one value in
		// every column, so that a condition between two columns holds.
		for k := range len(expressionSamples) + 3 {
			conflicting, other := make([]stmt.Value, len(names)), make([]stmt.Value, len(names))
			conflicting[0], other[0] = keyValue, stmt.Text("s4ql other")
			if show(keyValue) == show(other[0]) {
				other[0] = stmt.Text("s4ql another")
			}
			for i := 1; i < len(names); i++ {
				switch {
				case k == len(expressionSamples) && proposed[i] != nil:
					conflicting[i] = proposed[i]
				case k == len(expressionSamples)+1:
					conflicting[i] = stmt.Integer(7)
				case k == len(expressionSamples)+2:
					conflicting[i] = stmt.Null{}
				default:
					conflicting[i] = expressionSamples[(k+i)%len(expressionSamples)]
				}
				other[i] = expressionSamples[(k+2*i+1)%len(expressionSamples)]
			}
			states = append(states, [][]stmt.Value{conflicting, other})
		}
	}
	// A second set of arguments, with the same key, so that a condition on an argument both holds
	// and does not.
	others := make([]stmt.Value, len(args))
	for i := range others {
		others[i] = expressionSamples[(len(src)+3*i+5)%len(expressionSamples)]
		if key >= 0 && key < len(s.Values) && s.Values[key].Parameter == i+1 {
			others[i] = args[i]
		}
	}
	for i := range 2 * len(states) {
		if i%2 == 1 && len(args) == 0 {
			continue
		}
		rows := states[i/2]
		args := args
		if i%2 == 1 {
			args = others
		}
		limit := exprStepLimit(hasRandomblob(s), max(len(names), len(s.Returning.Columns)), 3, false)
		run := func(sql string) string {
			d := open(t)
			d.must(create)
			if rows != nil {
				d.insert(table, rows)
			}
			d.stepLimit = limit
			d.resultBudget = resultBudget
			returned, got, err := d.run(sql, args)
			d.stepLimit = 0
			d.resultBudget = 0
			if err != nil {
				if keyed && !isTooBig(err) && !isStepError(err) && !errors.Is(err, errBudgetExceeded) {
					t.Fatalf("%q: %v", sql, err)
				}
				return fmt.Sprint(returned, "\n", showRows(got), err.Error())
			}
			is.Equal(t, d.parameters(sql), len(args), sql)
			d.resultBudget = resultBudget
			_, left, err := d.run("select * from "+quote(table), nil)
			d.resultBudget = 0
			if err != nil && !errors.Is(err, errBudgetExceeded) {
				is.NotError(t, err)
			}
			return fmt.Sprint(returned, "\n", showRows(got), show(d.value("select changes()")), "\n", sortedRows(left), err)
		}
		got := run(src)
		is.Equal(t, run(canonical(s)), got, fmt.Sprint(src, " in the state ", i))
		is.Equal(t, run(insertText(s, parenthesized)), got, fmt.Sprint(src, " in the state ", i))
	}
}

// checkNotNull of the insert src, with args, whose values give NULL to the columns of nulls, by the
// values of their names: on a table of the columns, in their order, where each column says NOT NULL
// or is the primary key, the first column if none of them is, SQLite refuses src with `NOT NULL
// constraint failed` for the first column in the order of the table that gets a NULL, with the names
// as the table stores them.
func checkNotNull(t testing.TB, open func(testing.TB) *db, src, table string, columns []stmt.Column, nulls map[string]bool, args []int64) {
	t.Helper()
	columns = slices.Clone(columns)
	if !slices.ContainsFunc(columns, func(c stmt.Column) bool { return c.PrimaryKey }) {
		columns[0].PrimaryKey = true
	}
	first := ""
	for i, c := range columns {
		columns[i].NotNull = !c.PrimaryKey
		if first == "" && nulls[c.Name.Value] {
			first = c.Name.Value
		}
	}
	if first == "" {
		return
	}
	d := open(t)
	d.must(createColumns(table, columns))
	sqliteError(t, src, d.exec(src, args...), 1299, "NOT NULL constraint failed: "+table+"."+first)
}

// distinct names of names, the first of each by its fold, in the order of names.
func distinct(names []stmt.Name) []stmt.Name {
	var once []stmt.Name
	seen := map[string]bool{}
	for _, n := range names {
		if !seen[n.Fold()] {
			seen[n.Fold()] = true
			once = append(once, n)
		}
	}
	return once
}

// returningList of the RETURNING clause r, as a select list of the canonical text writes it: the
// columns by the values of their names in double quotes, or *.
func returningList(r stmt.Returning) string {
	if r.Columns == nil {
		return "*"
	}
	return quoteNames(r.Columns)
}

// checkInsertReturning of the insert s of src with RETURNING, with args, on a new database of the
// table that create creates: src gives one row, with the columns of RETURNING, or every column for *,
// by the names that the table stores and with the values that a select of the same columns reads
// after it, as the canonical text does. So an insert gives the values as the table stores them, and
// its DEFAULT in a column that the list leaves out.
func checkInsertReturning(t testing.TB, open func(testing.TB) *db, src string, s *stmt.Insert, create, table string, args []int64) {
	t.Helper()
	read := func(sql string) (string, string, int) {
		d := open(t)
		d.must(create)
		names, rows, err := d.run(sql, integers(args))
		if err != nil {
			t.Fatalf("%q: %v", sql, err)
		}
		selected, after, err := d.run("select "+returningList(s.Returning)+" from "+quote(table), nil)
		is.NotError(t, err)
		return fmt.Sprint(names, "\n", showRows(rows)), fmt.Sprint(selected, "\n", showRows(after)), len(rows)
	}
	got, want, n := read(src)
	is.Equal(t, 1, n, src)
	is.Equal(t, want, got, src)
	canonicalGot, _, _ := read(canonical(s))
	is.Equal(t, got, canonicalGot, src)
}

// checkReturningMissing of the insert s of src, with args: SQLite looks for the columns of RETURNING
// after the table, the columns of the list, and the number of the values, in the order of the text.
// On a table of the columns of the list, by names, or without a list of as many columns as values,
// none of which RETURNING names, SQLite gives `no such column` for the first column of RETURNING that
// the table does not have, with the question about a string literal for a name in double quotes.
func checkReturningMissing(t testing.TB, open func(testing.TB) *db, src string, s *stmt.Insert, table string, names []string, args []int64) {
	t.Helper()
	if s.Returning.Columns == nil || s.Columns != nil && len(s.Columns) != len(s.Values) {
		return
	}
	columns := names
	if s.Columns == nil {
		columns = nil
		for i := range s.Values {
			columns = append(columns, fmt.Sprint("s4ql c", i+1))
		}
	}
	has := map[string]bool{}
	for _, c := range columns {
		has[stmt.Name{Value: c}.Fold()] = true
	}
	for _, r := range s.Returning.Columns {
		if !has[r.Fold()] {
			d := open(t)
			d.must(createColumns(table, intColumns(columns, 0)))
			_, _, err := d.run(src, integers(args))
			sqliteError(t, src, err, 1, noSuchColumn(r))
			return
		}
	}
}

// checkReturningResults of the statement s of src, whose RETURNING clause r computes a value, gives an
// alias, has * beside another result column, or names a table. SQLite gives one answer to three texts of
// s: src, its canonical text, and the canonical text in which every operator of an expression of r has
// parentheses of its own, so that SQLite reads r with the tree of s. The answer is the names of the
// result columns, the rows, the error, the count of changes, and the rows left in the table. The table
// has a column of the type ANY for each name that the statement says, or for an insert without a list a
// column for each of its values, and is empty or has rows of [expressionSamples], one of them with the
// key of a row of an insert. Each literal of r has the value that SQLite gives its text.
func checkReturningResults(t testing.TB, open func(testing.TB) *db, src string, s stmt.Statement, r stmt.Returning) {
	t.Helper()
	var named []stmt.Name
	var where []stmt.Condition
	var set []stmt.Assignment
	var subqueries []stmt.Select
	var table stmt.Name
	var rows [][]stmt.Term
	least := 0
	switch s := s.(type) {
	case *stmt.Insert:
		table, set, where, rows = s.Table, s.Conflict.Set, s.Conflict.Where, s.Rows()
		named = slices.Concat(s.Conflict.Target, s.Columns)
		if s.Columns == nil {
			least = len(s.Values)
		}
	case *stmt.Update:
		table, set, where, subqueries = s.Table, s.Set, s.Where, s.Subqueries
	case *stmt.Delete:
		table, where, subqueries = s.Table, s.Where, s.Subqueries
	}
	var expressions []stmt.Expression
	for _, a := range set {
		named = append(named, a.Column)
		if a.Value.Expression.Present() {
			expressions = append(expressions, a.Value.Expression)
		}
	}
	for _, c := range leaves(where) {
		if c.Column != (stmt.Name{}) {
			named = append(named, c.Column)
		}
		expressions = append(expressions, conditionExpressions(c)...)
	}
	named = append(named, r.Columns...)
	for _, c := range r.Results {
		if c.Column != (stmt.Name{}) {
			named = append(named, c.Column)
		}
		if c.Value.Expression.Present() {
			expressions = append(expressions, c.Value.Expression)
			checkExprLiterals(t, open, src, []stmt.Expression{c.Value.Expression})
		} else if c.Value.Span != (stmt.Span{}) {
			checkLiterals(t, open, src, []stmt.Term{c.Value})
		}
	}
	for _, e := range expressions {
		named = append(named, expressionColumns(e)...)
	}
	tables := []stmt.Name{table}
	for _, q := range subqueries {
		tables = append(tables, q.Table)
		named = append(named, subqueryNames(q)...)
	}
	var names []string
	for _, n := range named {
		n.Qualifier = ""
		if !slices.ContainsFunc(names, func(name string) bool { return stmt.Name{Value: name}.Fold() == n.Fold() }) {
			names = append(names, swapCase(n.Value))
		}
	}
	for i := 0; len(names) < max(least, 1); i++ {
		names = append(names, fmt.Sprint("s4ql c", i))
	}
	if len(names) > 2000 {
		// No table has more columns, SQLITE_MAX_COLUMN.
		return
	}
	args := make([]stmt.Value, s.Parameters())
	for i := range args {
		args[i] = expressionSamples[(len(src)+3*i)%len(expressionSamples)]
	}
	_, _, err := open(t).run(src, args)
	if i, ok := s.(*stmt.Insert); !ok || i.RowsError() == nil {
		sqliteError(t, src, err, 1, "no such table: "+table.Value)
	}

	tree := canonical(s)
	switch s := s.(type) {
	case *stmt.Insert:
		c := *s
		c.Returning = stmt.Returning{}
		tree = canonical(&c)
	case *stmt.Update:
		c := *s
		c.Returning = stmt.Returning{}
		tree = canonical(&c)
	case *stmt.Delete:
		c := *s
		c.Returning = stmt.Returning{}
		tree = canonical(&c)
	}
	tree += canonicalReturning(r, parenthesized)

	keys := []stmt.Value{stmt.Integer(-1), stmt.Integer(3), stmt.Text("s4ql key"), stmt.Blob("s4ql key")}
	if len(rows) > 0 {
		// The value of the first column of the table in the last row of the insert.
		last := rows[len(rows)-1]
		at := 0
		if i := s.(*stmt.Insert); i.Columns != nil {
			at = slices.IndexFunc(i.Columns, func(n stmt.Name) bool { return n.Fold() == stmt.Name{Value: names[0]}.Fold() })
		}
		if at >= 0 && at < len(last) {
			v := last[at].Value
			if p := last[at].Parameter; p > 0 {
				v = args[p-1]
			}
			if _, null := v.(stmt.Null); v != nil && !null {
				keys = slices.DeleteFunc(keys, func(k stmt.Value) bool {
					// The integer 3 and the real 3.0 are one key.
					i, isInteger := k.(stmt.Integer)
					r, isReal := v.(stmt.Real)
					return show(k) == show(v) || isInteger && isReal && float64(i) == float64(r)
				})
				keys = append(keys, v)
			}
		}
	}
	create := func(d *db, table string) {
		d.must(fmt.Sprintf("create table %v (%v any, primary key (%v)) strict, without rowid", quote(table), strings.Join(quoted(names), " any, "), quote(names[0])))
	}
	if i, ok := s.(*stmt.Insert); ok && i.RowsError() == nil {
		if want := firstValueColumn(i); want != "" {
			// The canonical text has the name in double quotes, which SQLite's message then asks about.
			d := open(t)
			create(d, table.Value)
			failsWithOne(t, d, src, args, want)
			return
		}
	}
	for _, filled := range []bool{false, true} {
		answer := func(sql string) string {
			d := open(t)
			made := map[string]bool{}
			for _, n := range tables {
				if n.Raw == "" || made[n.Fold()] {
					continue
				}
				made[n.Fold()] = true
				create(d, n.Value)
				if !filled {
					continue
				}
				var stored [][]stmt.Value
				for i, k := range keys {
					row := []stmt.Value{k}
					for j := 1; j < len(names); j++ {
						row = append(row, expressionSamples[(i+j)%len(expressionSamples)])
					}
					stored = append(stored, row)
				}
				d.insert(n.Value, stored)
			}
			d.stepLimit = exprStepLimit(hasRandomblob(s), max(len(names)*max(1, len(r.Results)), len(r.Columns)), 3+len(rows), true)
			d.resultBudget = resultBudget
			columns, got, err := d.run(sql, args)
			d.stepLimit = 0
			message := fmt.Sprint(err)
			_, left, err := d.run("select * from "+quote(table.Value), nil)
			d.resultBudget = 0
			if err != nil && !errors.Is(err, errBudgetExceeded) {
				is.NotError(t, err)
			}
			return fmt.Sprintf("%q\n%v\n%v\n%v\n%v", columns, showRows(got), message, show(d.value("select changes()")), showRows(left))
		}
		got := answer(src)
		is.Equal(t, got, answer(canonical(s)), src)
		is.Equal(t, got, answer(tree), src)
	}
}

// integers of args, as values.
func integers(args []int64) []stmt.Value {
	var values []stmt.Value
	for _, a := range args {
		values = append(values, stmt.Integer(a))
	}
	return values
}

// checkSelect is [checkMeaning] of a SELECT: on a table created with the case of its names swapped,
// beside another table, src reads the rows of the named table in key order, with the columns that it
// names, by the names that the table stores, or every column in the order of the table for *, as the
// canonical text does; SQLite gives `no such table` for it without the table, and `no such column`
// for the first name of the list on a table without it.
func checkSelect(t testing.TB, open func(testing.TB) *db, src string, s *stmt.Select) {
	t.Helper()
	if s.Where != nil || s.OrderBy != nil || s.Limited() {
		checkWhere(t, open, src, s)
		return
	}
	table := swapCase(s.Table.Value)
	// The columns of the table: those that s names, once each, as SQLite compares names, with the case
	// of their names swapped, and one more, after them; or for *, three, the key second.
	var names []string
	seen := map[string]int{}
	for _, c := range s.Columns {
		if _, ok := seen[c.Fold()]; !ok {
			seen[c.Fold()] = len(names)
			names = append(names, swapCase(c.Value))
		}
	}
	key := 0
	if s.Columns == nil {
		names = []string{"w", "v"}
		key = 1
	}
	names = append(names, "s4ql extra")
	columns := intColumns(names, key)
	// Three rows, with the keys 3, 1, and 2 inserted in that order, and the value 10 times the key
	// plus its position in every other column.
	valueOf := func(k, column int) int {
		if column == key {
			return k
		}
		return 10*k + column
	}
	var want [][]string
	for _, k := range []int{1, 2, 3} {
		var row []string
		if s.Columns == nil {
			for i := range columns {
				row = append(row, fmt.Sprint("integer:", valueOf(k, i)))
			}
		}
		for _, c := range s.Columns {
			row = append(row, fmt.Sprint("integer:", valueOf(k, seen[c.Fold()])))
		}
		want = append(want, row)
	}
	wantNames := names
	if s.Columns != nil {
		wantNames = nil
		for _, c := range s.Columns {
			wantNames = append(wantNames, names[seen[c.Fold()]])
		}
	}
	read := func(sql string) string {
		d := open(t)
		d.must(createColumns(table, columns))
		d.must(createFor("other_"+s.Table.Value, "v"))
		for _, k := range []int{3, 1, 2} {
			var values []string
			for i := range columns {
				values = append(values, fmt.Sprint(valueOf(k, i)))
			}
			d.must(fmt.Sprintf("insert into %v values (%v)", quote(table), strings.Join(values, ", ")))
		}
		d.must(fmt.Sprintf("insert into %v (v) values (7)", quote("other_"+s.Table.Value)))
		is.Equal(t, d.parameters(sql), s.Parameters(), sql)
		names, rows := d.query(sql)
		if s.Random {
			slices.SortFunc(rows, slices.Compare[[]string])
		}
		return fmt.Sprint(names, rows)
	}
	got := read(src)
	is.Equal(t, fmt.Sprint(wantNames, want), got, src)
	is.Equal(t, read(canonical(s)), got, src)
	sqliteError(t, src, open(t).exec(src), 1, "no such table: "+s.Table.Value)
	if s.Columns != nil {
		d := open(t)
		d.must(createColumns(s.Table.Value, intColumns([]string{"s4ql extra"}, 0)))
		sqliteError(t, src, d.exec(src), 1, noSuchColumn(s.Columns[0]))
	}
}

// whereReads counts the selects with WHERE that [checkWhere] ran, by whether they read no row of the
// table, some, or every row, so that a test can see that the conditions choose rows.
var whereReads [3]atomic.Int64

// changeReads counts the updates and the deletes with WHERE that [checkChange] ran, by whether they
// changed no row of the table, some, or every row, as [whereReads] counts the selects.
var changeReads [3]atomic.Int64

// returningReads counts the updates and the deletes with WHERE and RETURNING that
// [checkChangeReturning] ran, by whether they gave no row, some, or a row for every row of the table,
// so that a test can see that the check compares rows.
var returningReads [3]atomic.Int64

// count in reads a statement that read or changed n of the all rows of a table: none, some, or every
// one.
func count(reads *[3]atomic.Int64, n, all int) {
	switch n {
	case 0:
		reads[0].Add(1)
	case all:
		reads[2].Add(1)
	default:
		reads[1].Add(1)
	}
}

// checkLiteral of src: the value of the literal at span is the one that SQLite gives its text.
func checkLiteral(t testing.TB, open func(testing.TB) *db, src string, span stmt.Span, value stmt.Value) {
	t.Helper()
	lit := src[span.Start:span.End]
	if got, want := show(open(t).value("select "+lit)), show(value); got != want {
		t.Fatalf("%q: the value is %v, SQLite gives %v for %q", src, want, got, lit)
	}
}

// checkLiterals of src: the value of each literal of terms is the one that SQLite gives its text.
func checkLiterals(t testing.TB, open func(testing.TB) *db, src string, terms []stmt.Term) {
	t.Helper()
	for _, v := range terms {
		if v.Parameter == 0 && v.Value != nil {
			checkLiteral(t, open, src, v.Span, v.Value)
		}
	}
}

// checkExprLiterals of src: the value of each literal of expressions is the one that SQLite gives
// its text.
func checkExprLiterals(t testing.TB, open func(testing.TB) *db, src string, expressions []stmt.Expression) {
	t.Helper()
	for _, e := range expressions {
		for _, n := range nodesOf(e) {
			if n.Kind == stmt.ExprValue {
				checkLiteral(t, open, src, n.Span, n.Value)
			}
		}
	}
}

// conditionValues of where: the value of each condition, which is the zero Term for a test for NULL.
func conditionValues(where []stmt.Condition) []stmt.Term {
	var terms []stmt.Term
	for _, c := range leaves(where) {
		terms = append(terms, c.Value)
		terms = append(terms, c.List...)
	}
	return terms
}

// anyTable is a table for the check of a statement with WHERE: a column for each name that the
// statement names, once each as SQLite compares names, with the case of the name swapped, and a
// primary key of its own, "s4ql key", in the middle. The columns are of the type ANY, which SQLite
// compares with a value without converting either, and which stores a value as it is.
type anyTable struct {
	name string
	// names of the columns, in the order of the table, the key at key.
	names []string
	// index of each column in names, by the fold of the name that the statement writes.
	index map[string]int
	key   int
}

// newAnyTable named name, with a column for each of names.
func newAnyTable(name string, names []stmt.Name) anyTable {
	a := anyTable{name: name, index: map[string]int{}}
	for _, n := range names {
		if n.Value == "" {
			panic("newAnyTable: empty column name")
		}
		if _, ok := a.index[n.Fold()]; !ok {
			a.index[n.Fold()] = len(a.names)
			a.names = append(a.names, swapCase(n.Value))
		}
	}
	a.key = len(a.names) / 2
	a.names = slices.Insert(a.names, a.key, "s4ql key")
	for f, i := range a.index {
		if i >= a.key {
			a.index[f] = i + 1
		}
	}
	return a
}

// create the table with the columns of names, which are those of the table or some of them.
func (a anyTable) create(names []string) string {
	var defs []string
	for _, n := range names {
		if n == "s4ql key" {
			defs = append(defs, quote(n)+" int primary key")
		} else {
			defs = append(defs, quote(n)+" any")
		}
	}
	return fmt.Sprintf("create table %v (%v) strict, without rowid", quote(a.name), strings.Join(defs, ", "))
}

// rows of the table for the conditions where of the statement src with args, at least least of them:
// the values of each column of a condition are those of [anyTable.pools], as [whereRows] combines
// them.
func (a anyTable) rows(src string, where []stmt.Condition, args []stmt.Value, least int) [][]stmt.Value {
	return whereRows(src, a.pools(where, args), a.key, least)
}

// pools of the values of the columns of the table for the conditions where with args: for each column
// of a condition, those around the value of each of its conditions, and NULL and the least value of
// each type but the real, and nil for every other column.
func (a anyTable) pools(where []stmt.Condition, args []stmt.Value) [][]stmt.Value {
	pools := make([][]stmt.Value, len(a.names))
	for _, c := range leaves(where) {
		if c.Column.Raw == "" {
			continue
		}
		i := a.index[c.Column.Fold()]
		if pools[i] == nil {
			pools[i] = []stmt.Value{stmt.Null{}, stmt.Integer(math.MinInt64), stmt.Text(""), stmt.Blob{}}
		}
		for _, v := range append([]stmt.Term{c.Value}, c.List...) {
			switch {
			case c.Operator == stmt.OpIsNull || c.Operator == stmt.OpIsNotNull:
			case v.Parameter > 0:
				pools[i] = append(pools[i], around(args[v.Parameter-1])...)
			case v.Value != nil:
				pools[i] = append(pools[i], around(v.Value)...)
			}
		}
	}
	return pools
}

// refuses requires SQLite's error want when src runs with args on the table without the columns of
// missing, by their folds.
func (a anyTable) refuses(t testing.TB, open func(testing.TB) *db, src string, args []stmt.Value, missing map[string]bool, want string) {
	t.Helper()
	var columns []string
	for _, c := range a.names {
		if !missing[stmt.Name{Value: c}.Fold()] {
			columns = append(columns, c)
		}
	}
	d := open(t)
	d.must(a.create(columns))
	_, _, err := d.run(src, args)
	sqliteError(t, src, err, 1, want)
}

// noSuchColumn requires SQLite's error for the name n of the select list or of a condition when src
// runs with args on the table without the columns of missing, by their folds.
func (a anyTable) noSuchColumn(t testing.TB, open func(testing.TB) *db, src string, args []stmt.Value, n stmt.Name, missing map[string]bool) {
	t.Helper()
	a.refuses(t, open, src, args, missing, noSuchColumn(n))
}

// checkMissing of the conditions where of src, with args, on the table: SQLite's error on the table
// without the first column of the conditions that listed does not have, by the folds of their names,
// and on the table without all of them. SQLite looks for the names of the conditions after those of
// listed, and gives the error that [missingError] says.
func (a anyTable) checkMissing(t testing.TB, open func(testing.TB) *db, src string, args []stmt.Value, where []stmt.Condition, listed map[string]bool) {
	t.Helper()
	first, all := map[string]bool{}, map[string]bool{}
	for _, c := range leaves(where) {
		if !listed[c.Column.Fold()] {
			if len(first) == 0 {
				first[c.Column.Fold()] = true
			}
			all[c.Column.Fold()] = true
		}
	}
	if len(first) > 0 {
		a.refuses(t, open, src, args, first, missingError(where, first))
		a.refuses(t, open, src, args, all, missingError(where, all))
	}
}

// missingError is SQLite's error for the first name of the conditions where that it does not find on a
// table without the columns of missing, by their folds, as [nameWalk] says, or "" if it finds every name.
func missingError(where []stmt.Condition, missing map[string]bool) string {
	w := nameWalk{missing: func(n stmt.Name) bool { return missing[n.Fold()] }}
	w.conditions(where)
	return w.failed
}

// nameWalk is the walk of SQLite over the expressions of a statement that looks for their names. It takes
// each operator before its operands, and them in the order of the text. A missing column stops it, but not
// inside an argument of a function or the operand of a test for NULL: there it goes on after the call or
// the test, as it does after an aggregate where none can stand, and stops with the error at the next
// operator, literal, or parameter. That operator can be a CAST, an AND or an OR in parentheses, the AND of
// a later side of an OR, or the NOT of NOT LIKE. A call, a test for NULL, and a column do not stop it, so a
// later error can replace the one before. LIKE is the function like(pattern, tested, escape).
type nameWalk struct {
	// missing reports whether the table lacks a column, or is nil if it has every one.
	missing func(stmt.Name) bool
	// subquery gives the error of the subquery of a condition, or "", or is nil if no subquery has one.
	subquery func(stmt.Condition) string
	// aggregates reports whether an aggregate can stand in the expression.
	aggregates bool
	// failed is the message of the last error, or "".
	failed string
}

// conditions that AND joins: it reports whether the walk goes on after them.
func (w *nameWalk) conditions(where []stmt.Condition) bool {
	return !slices.ContainsFunc(where, func(c stmt.Condition) bool { return !w.condition(c) })
}

// condition c: it reports whether the walk goes on after it.
func (w *nameWalk) condition(c stmt.Condition) bool {
	if c.Grouped && w.failed != "" {
		return false
	}
	// operand v of the condition: its expression, or a leaf for a literal, a parameter, or a subquery.
	operand := func(v stmt.Term) stmt.Expression {
		if v.Expression.Present() {
			return v.Expression
		}
		return stmt.Expression{Kind: stmt.ExprValue}
	}
	tested := c.Expression
	switch {
	case c.TestsValue():
		tested = operand(c.Tested)
	case !tested.Present():
		tested = stmt.Expression{Kind: stmt.ExprColumn, Column: c.Column}
	}
	var list []stmt.Expression
	for _, v := range c.List {
		list = append(list, operand(v))
	}
	switch c.Operator {
	case stmt.OpOr:
		for i, side := range c.Sides {
			if w.failed != "" && (i == 0 || len(side) > 1) || !w.conditions(side) {
				return false
			}
		}
		return true
	case stmt.OpIsNull, stmt.OpIsNotNull:
		return w.expression(stmt.Expression{Kind: stmt.ExprIsNull, Operands: []stmt.Expression{tested}})
	case stmt.OpLike, stmt.OpNotLike:
		return w.expression(stmt.Expression{Kind: stmt.ExprLike, Operator: c.Operator, Operands: append([]stmt.Expression{tested}, list...)})
	case stmt.OpIn, stmt.OpNotIn:
		if c.Value.Subquery > 0 && w.subquery != nil && w.failed == "" {
			// SQLite looks at the subquery before the tested side.
			if w.failed = w.subquery(c); w.failed != "" {
				return false
			}
		}
		return w.expression(stmt.Expression{Kind: stmt.ExprIn, Operands: append([]stmt.Expression{tested}, list...)})
	}
	if w.failed != "" && c.Operator == stmt.OpExists {
		return false
	}
	if w.subquery != nil {
		if e := w.subquery(c); e != "" {
			w.failed = e
			return false
		}
	}
	if c.Operator == stmt.OpExists {
		return true
	}
	sides := []stmt.Expression{tested, operand(c.Value)}
	if c.ValueFirst {
		slices.Reverse(sides)
	}
	return w.expression(stmt.Expression{Kind: stmt.ExprCompare, Operands: sides})
}

// expression e: it reports whether the walk goes on after it.
func (w *nameWalk) expression(e stmt.Expression) bool {
	if e.Grouped && w.failed != "" {
		return false
	}
	// arguments of a function, up to the first that stops the walk over them.
	arguments := func(all []stmt.Expression) {
		for _, e := range all {
			if !w.expression(e) {
				return
			}
		}
	}
	switch e.Kind {
	case stmt.ExprColumn:
		if w.missing != nil && w.missing(e.Column) {
			w.failed = noSuchColumn(e.Column)
			return false
		}
		return true
	case stmt.ExprExcluded:
		return true
	case stmt.ExprAggregate:
		allowed, order := w.aggregates, e.CallOrder()
		if !allowed {
			w.failed = "misuse of aggregate function " + e.Name.Value + "()"
		}
		w.aggregates = false
		arguments(e.Operands[:len(e.Operands)-len(order)])
		if allowed {
			// SQLite does not look at the ORDER BY in a call that cannot stand here.
			arguments(order)
		}
		w.aggregates = allowed
		return true
	case stmt.ExprWindow:
		arguments(e.PartitionBy())
		arguments(e.OrderBy())
		return true
	case stmt.ExprCall, stmt.ExprIsNull, stmt.ExprLike:
		if e.Function.Cast() != 0 || e.Operator == stmt.OpNotLike && w.failed != "" {
			break
		}
		arguments(likeOrder(e))
		return true
	}
	if w.failed != "" {
		return false
	}
	if e.Kind == stmt.ExprIn && e.Subquery > 0 && w.subquery != nil {
		if w.failed = w.subquery(stmt.Condition{Operator: stmt.OpIn, Value: stmt.Term{Subquery: e.Subquery}}); w.failed != "" {
			return false
		}
	}
	for i, o := range e.Operands {
		// The walk stops at the one element of IN where that is a constant, also at a call.
		if e.Kind == stmt.ExprIn && i == 1 && len(e.Operands) == 2 && !o.PerRow() && !o.HasAggregate() && w.failed != "" {
			return false
		}
		if !w.expression(o) {
			return false
		}
	}
	return true
}

// checkWhere is [checkSelect] of a SELECT with WHERE, ORDER BY, or LIMIT. The value of each literal
// of a condition is the one that SQLite gives its text. The table is an [anyTable] of the columns
// that src names, those of the select list first, and holds the values around those of the
// conditions, of every type, and NULL, as [anyTable.rows] gives them, and for a column of ORDER BY
// without a condition those of [orderValues], with ties. On it, src reads the same rows, by the same
// names, as the canonical text does, with the same arguments, which differ from each other, but for
// that of a ? of LIMIT, an integer from [limitArg]; with * and without ORDER BY, in key order. The
// ORDER BY and LIMIT of src mean what the statement says, as [checkOrder] checks. SQLite gives `no
// such table` for src without the table, `no such column` for the first name of the select list on a
// table without it, `no such column` for the columns of the conditions that the list does not name,
// as [anyTable.checkMissing] says, and then for the first column of ORDER BY that neither names.
func checkWhere(t testing.TB, open func(testing.TB) *db, src string, s *stmt.Select) {
	t.Helper()
	checkLiterals(t, open, src, conditionValues(s.Where))
	args := whereArgs(src, s.Parameters())
	if s.Limit.Parameter > 0 {
		args[s.Limit.Parameter-1] = limitArg(src)
	}
	named := slices.Clone(s.Columns)
	for _, c := range leaves(s.Where) {
		named = append(named, c.Column)
	}
	for _, c := range s.OrderBy {
		named = append(named, c.Name)
	}
	a := newAnyTable(swapCase(s.Table.Value), named)
	least := 1
	if s.OrderBy != nil {
		least = 30
	}
	rows := a.orderedRows(src, s, args, least)
	// readWith the arguments of the text sql: its names, its rows within the result budget, and any
	// budget error.
	readWith := func(sql string, args []stmt.Value) ([]string, [][]stmt.Value, error) {
		d := open(t)
		d.must(a.create(a.names))
		d.insert(a.name, rows)
		is.Equal(t, d.parameters(sql), len(args), sql)
		d.resultBudget = resultBudget
		names, got, err := d.run(sql, args)
		if err != nil && !errors.Is(err, errBudgetExceeded) && !isStepError(err) {
			t.Fatalf("%q: %v", sql, err)
		}
		return names, got, err
	}
	read := func(sql string) ([]string, [][]stmt.Value, error) {
		return readWith(sql, args)
	}
	is.Equal(t, s.Parameters(), len(args), src)
	gotNames, got, gotErr := read(src)
	wantNames := a.names
	if s.Columns != nil {
		wantNames = nil
		for _, c := range s.Columns {
			wantNames = append(wantNames, a.names[a.index[c.Fold()]])
		}
	}
	is.Equal(t, fmt.Sprint(wantNames), fmt.Sprint(gotNames), src)
	canonicalNames, want, canonicalErr := read(canonical(s))
	is.Equal(t, fmt.Sprint(gotErr), fmt.Sprint(canonicalErr), src)
	is.Equal(t, fmt.Sprint(gotNames), fmt.Sprint(canonicalNames), src)
	is.Equal(t, showRows(want), showRows(got), src)
	if s.Columns == nil && s.OrderBy == nil {
		for i := 1; i < len(got); i++ {
			if got[i-1][a.key].(stmt.Integer) >= got[i][a.key].(stmt.Integer) {
				t.Fatalf("%q: the rows are not in key order: %v", src, showRows(got))
			}
		}
	}
	if s.Where != nil && gotErr == nil {
		count(&whereReads, len(got), len(rows))
	}
	if gotErr == nil && (s.OrderBy != nil || s.Limited()) {
		checkOrder(t, src, s, a, args, got, func(sql string, args []stmt.Value) ([][]stmt.Value, error) {
			_, rows, err := readWith(sql, args)
			return rows, err
		})
	}

	_, _, err := open(t).run(src, args)
	sqliteError(t, src, err, 1, "no such table: "+s.Table.Value)
	listed := map[string]bool{}
	if s.Columns != nil {
		a.noSuchColumn(t, open, src, args, s.Columns[0], map[string]bool{s.Columns[0].Fold(): true})
		for _, n := range s.Columns {
			listed[n.Fold()] = true
		}
	}
	a.checkMissing(t, open, src, args, s.Where, listed)
	// SQLite looks for the columns of ORDER BY after those of the select list and the conditions, in
	// the order of the text.
	for _, c := range leaves(s.Where) {
		listed[c.Column.Fold()] = true
	}
	var missing []stmt.Name
	for _, c := range s.OrderBy {
		if !listed[c.Name.Fold()] {
			missing = append(missing, c.Name)
		}
	}
	if missing != nil {
		a.noSuchColumn(t, open, src, args, missing[0], map[string]bool{missing[0].Fold(): true})
		all := map[string]bool{}
		for _, n := range missing {
			all[n.Fold()] = true
		}
		a.noSuchColumn(t, open, src, args, missing[0], all)
	}
}

// resultsReads counts the selects with Results that [checkResults] ran, by whether they read no row,
// some, or every row of the table, so that a test can see that the check compares rows.
var resultsReads [3]atomic.Int64

// checkResults is [checkSelect] of a select with Results, a select list with an expression, a
// literal, a ?, an alias, or * with another result column. Each literal has the value that SQLite
// gives its text. The table has a column of the type ANY for each name that src says, but for an
// alias of ORDER BY, and each table of a subquery one for each name of that subquery. The values of
// the columns of the conditions are those around their values, those of the columns of ORDER BY, also
// behind an alias, [orderValues], and those of the other columns [expressionSamples]. On it, with the
// arguments of [whereArgs], src reads the result columns by the names that the statement gives them:
// each column of *, a column by its name in the table, and an alias or the Text of an unaliased value.
// Its rows are those of a text that writes each value with every operator in parentheses, and orders
// by the column or the value of the result column whose alias ORDER BY names, or by the column, so
// that SQLite reads the values of src with the trees of s and resolves ORDER BY as s says. The
// canonical text reads the same rows. SQLite gives `no such table` without the table, and `no such
// column` for a first result column that is a column, without it.
func checkResults(t testing.TB, open func(testing.TB) *db, src string, s *stmt.Select) {
	t.Helper()
	var values []stmt.Term
	expressions, _ := expressionsOf(s)
	listed := groupNames(s)
	expressions = append(expressions, s.Having...)
	for _, r := range s.Results {
		if r.Column.Raw != "" {
			listed = append(listed, r.Column)
		}
		values = append(values, r.Value)
		if r.Value.Expression.Present() {
			expressions = append(expressions, r.Value.Expression)
			listed = append(listed, expressionColumns(r.Value.Expression)...)
		}
	}
	values = append(values, conditionValues(s.Where)...)
	values = append(values, s.Limit)
	for _, q := range s.Subqueries {
		for _, r := range q.Results {
			values = append(values, r.Value)
		}
		values = append(values, conditionValues(q.Where)...)
		values = append(values, q.Limit)
	}
	checkLiterals(t, open, src, values)
	checkExprLiterals(t, open, src, expressions)

	args := whereArgs(src, s.Parameters())
	if s.Limit.Parameter > 0 {
		args[s.Limit.Parameter-1] = limitArg(src)
	}
	for _, q := range s.Subqueries {
		if q.Limit.Parameter > 0 {
			args[q.Limit.Parameter-1] = limitArg(src)
		}
	}
	// ordered are the columns that ORDER BY orders by, also behind an alias.
	var ordered []stmt.Name
	for _, c := range s.OrderBy {
		if c.Expression.Present() {
			ordered = append(ordered, expressionColumns(c.Expression)...)
			continue
		}
		if c.Result == 0 {
			ordered = append(ordered, c.Name)
			continue
		}
		r := s.Results[c.Result-1]
		if r.Column.Raw != "" {
			ordered = append(ordered, r.Column)
		} else if r.Value.Expression.Present() {
			ordered = append(ordered, expressionColumns(r.Value.Expression)...)
		}
	}
	// The tables by the folds of their names, that of the statement first, each with the names that its
	// part of the statement says, and the conditions on it.
	type tableOf struct {
		name  stmt.Name
		named []stmt.Name
		where []stmt.Condition
	}
	var folds []string
	tables := map[string]*tableOf{}
	add := func(table stmt.Name, named []stmt.Name, where []stmt.Condition) {
		f := table.Fold()
		if tables[f] == nil {
			folds = append(folds, f)
			tables[f] = &tableOf{name: table}
		}
		tables[f].named = append(tables[f].named, named...)
		tables[f].where = append(tables[f].where, where...)
	}
	main := append(slices.Clone(listed), ordered...)
	for _, c := range leaves(s.Where) {
		if c.Column.Raw != "" {
			main = append(main, c.Column)
		}
		for _, e := range conditionExpressions(c) {
			main = append(main, expressionColumns(e)...)
		}
	}
	add(s.Table, main, s.Where)
	for _, q := range s.Subqueries {
		add(q.Table, subqueryNames(q), q.Where)
	}
	type filled struct {
		a    anyTable
		rows [][]stmt.Value
	}
	var all []filled
	byFold := map[string]filled{}
	for i, f := range folds {
		tb := tables[f]
		a := newAnyTable(swapCase(tb.name.Value), tb.named)
		pools := a.pools(tb.where, args)
		least := 3
		if i == 0 {
			for _, n := range ordered {
				if j := a.index[n.Fold()]; pools[j] == nil {
					pools[j] = orderValues
				}
			}
			for _, n := range listed {
				if j := a.index[n.Fold()]; pools[j] == nil {
					pools[j] = expressionSamples
				}
			}
			if s.OrderBy != nil {
				least = 30
			}
		}
		item := filled{a: a, rows: whereRows(src, pools, a.key, least)}
		all = append(all, item)
		byFold[f] = item
	}
	a := all[0].a
	starScalar := false
	for _, c := range leaves(s.Where) {
		if c.Value.Subquery == 0 || c.Operator == stmt.OpExists {
			continue
		}
		q := s.Subqueries[c.Value.Subquery-1]
		if q.Columns == nil && q.Results == nil && len(byFold[q.Table.Fold()].a.names) > 1 {
			starScalar = true
			break
		}
	}
	var wantNames []string
	for _, r := range s.Results {
		switch {
		case r.Star:
			wantNames = append(wantNames, a.names...)
		case r.Alias.Raw != "":
			wantNames = append(wantNames, r.Alias.Value)
		case r.Column.Raw != "":
			wantNames = append(wantNames, a.names[a.index[r.Column.Fold()]])
		default:
			wantNames = append(wantNames, r.Text)
		}
	}
	limit := exprStepLimit(hasRandomblob(s), len(wantNames), len(all[0].rows), len(s.OrderBy) > 0)
	readWith := func(sql string, args []stmt.Value) ([]string, [][]stmt.Value, error) {
		d := open(t)
		for _, f := range all {
			d.must(f.a.create(f.a.names))
			d.insert(f.a.name, f.rows)
		}
		if !starScalar && !havesNoAggregate(append(slices.Clone(s.Subqueries), *s)) {
			is.Equal(t, d.parameters(sql), len(args), sql)
		}
		d.stepLimit = limit
		d.resultBudget = resultBudget
		return d.run(sql, args)
	}

	gotNames, got, err := readWith(src, args)
	if havesNoAggregate([]stmt.Select{*s}) || !starScalar && havesNoAggregate(s.Subqueries) {
		// SQLite looks at the HAVING of the select before its WHERE.
		sqliteError(t, src, err, 1, "HAVING clause on a non-aggregate query")
		return
	}
	if starScalar {
		sqliteError(t, src, err, 1, "row value misused")
	} else {
		if err != nil && !isTooBig(err) && !isStepError(err) && !errors.Is(err, errBudgetExceeded) {
			is.NotError(t, err, src)
		}
		is.Equal(t, fmt.Sprint(wantNames), fmt.Sprint(gotNames), src)
	}

	// The text with every operator in parentheses, and ORDER BY by what each column of it orders by.
	// A result column named by its alias is ordered by its 1-based ordinal in the expanded select
	// list, so SQLite evaluates it once and stores it once in the sort record, as for the alias.
	term := func(v stmt.Term) string {
		return resultTerm(v, s.Subqueries, parenthesized)
	}
	var order []string
	for _, c := range s.OrderBy {
		by := quote(c.Name.Value)
		if c.Expression.Present() {
			by = parenthesized(c.Expression)
		}
		after := slices.ContainsFunc(s.Results[:max(c.Result-1, 0)], func(r stmt.ResultColumn) bool { return r.Star })
		if at, column := a.index[c.Name.Fold()]; column && after {
			// A column of the * before the alias.
			for _, r := range s.Results {
				if r.Star {
					break
				}
				at++
			}
			by = fmt.Sprint(at + 1)
		} else if r := s.Results[max(c.Result-1, 0)]; isPosition(c) && r.Column.Raw != "" {
			by = quote(a.name) + "." + quote(r.Column.Value)
		} else if isPosition(c) && r.Value.Expression.Present() && r.Value.Expression.Kind != stmt.ExprExists && r.Value.Expression.Kind != stmt.ExprSubquery && !r.Value.Expression.Random() && !byPosition(r.Value.Expression) {
			by = parenthesized(r.Value.Expression)
		} else if c.Result > 0 {
			ordinal := 1
			for j := range c.Result - 1 {
				if s.Results[j].Star {
					ordinal += len(a.names)
				} else {
					ordinal++
				}
			}
			by = fmt.Sprint(ordinal)
		}
		if c.Descending {
			by += " desc"
		}
		order = append(order, by)
	}
	ref := fmt.Sprintf("select %v%v from %v%v", distinctText(s), resultList(s.Results, term, false), quote(s.Table.Value), whereText(s.Where, s.Subqueries, parenthesized))
	ref += groupText(s, parenthesized)
	if order != nil {
		ref += " order by " + strings.Join(order, ", ")
	}
	if s.Limited() {
		ref += " limit " + canonicalTerm(s.Limit)
	}
	{
		_, want, refErr := readWith(ref, args)
		is.Equal(t, fmt.Sprint(refErr), fmt.Sprint(err), src+"\n"+ref)
		is.Equal(t, showRows(want), showRows(got), src+"\n"+ref)
	}
	_, canonicalRows, canonicalErr := readWith(canonical(s), args)
	is.Equal(t, fmt.Sprint(err), fmt.Sprint(canonicalErr), src)
	is.Equal(t, showRows(got), showRows(canonicalRows), src)
	if err == nil {
		count(&resultsReads, len(got), len(all[0].rows))
	}

	_, _, err = open(t).run(src, args)
	sqliteError(t, src, err, 1, "no such table: "+s.Table.Value)
	if c := s.Results[0].Column; c.Raw != "" && len(folds) == 1 {
		a.noSuchColumn(t, open, src, args, c, map[string]bool{c.Fold(): true})
	}
}

// checkMisusedAggregate checks a statement whose WHERE or SET holds an [stmt.ExprAggregate], or
// whose select list holds a nested [stmt.ExprAggregate], which SQLite refuses when it prepares the
// statement with `misuse of aggregate function <name>()` or `misuse of aggregate: <name>()` once it
// has found the table and every column. A count(distinct x, y) anywhere is refused in the same way, for the
// number of its arguments. It returns false for a statement without such an aggregate.
func checkMisusedAggregate(t testing.TB, open func(testing.TB) *db, src string, s stmt.Statement) bool {
	t.Helper()
	var table stmt.Name
	var results []stmt.ResultColumn
	var set []stmt.Assignment
	var where []stmt.Condition
	var subqueries []stmt.Select
	var extra []stmt.Name
	var aggSelect bool
	switch s := s.(type) {
	case *stmt.Select:
		table, results, where, subqueries, aggSelect = s.Table, s.Results, s.Where, s.Subqueries, s.HasAggregate()
		extra = append(extra, s.Columns...)
		extra = append(extra, groupNames(s)...)
		aggSelect = aggSelect || s.GroupBy != nil
		for _, r := range s.Results {
			if r.Column.Raw != "" {
				extra = append(extra, r.Column)
			}
			if r.Value.Expression.Present() {
				extra = append(extra, expressionColumns(r.Value.Expression)...)
			}
		}
		for _, o := range s.OrderBy {
			if o.Expression.Present() {
				extra = append(extra, expressionColumns(o.Expression)...)
			} else if o.Result == 0 && !isPosition(o) {
				extra = append(extra, o.Name)
			}
		}
	case *stmt.Update:
		table, set, where, subqueries = s.Table, s.Set, s.Where, s.Subqueries
		extra = append(extra, s.Returning.Columns...)
	case *stmt.Delete:
		table, where, subqueries = s.Table, s.Where, s.Subqueries
		extra = append(extra, s.Returning.Columns...)
	case *stmt.Insert:
		if !s.Conflict.Present() || s.RowsError() != nil || firstValueColumn(s) != "" {
			// The error of the values comes before that of the ON CONFLICT clause.
			return false
		}
		table, set, where = s.Table, s.Conflict.Set, s.Conflict.Where
		extra = slices.Concat(s.Conflict.Target, s.Columns, s.Returning.Columns)
	default:
		return false
	}
	hasNestedAgg := false
	if sel, ok := s.(*stmt.Select); ok {
		for _, c := range sel.OrderBy {
			if c.Expression.Present() {
				hasNestedAgg = hasNestedAgg || hasNestedAggregate(c.Expression, false)
			}
		}
		for _, e := range sel.Having {
			hasNestedAgg = hasNestedAgg || hasNestedAggregate(e, false)
		}
	}
	for _, r := range results {
		if r.Value.Expression.Present() && hasNestedAggregate(r.Value.Expression, false) {
			hasNestedAgg = true
		}
	}
	hasAgg := false
	whereAgg := ""
	var firstOuterAgg func(stmt.Expression) string
	firstOuterAgg = func(e stmt.Expression) string {
		if e.Kind == stmt.ExprAggregate {
			return e.Name.Value
		}
		for _, o := range e.Operands {
			if name := firstOuterAgg(o); name != "" {
				return name
			}
		}
		return ""
	}
	for _, a := range set {
		if a.Value.Expression.HasAggregate() {
			hasAgg = true
		}
		extra = append(extra, a.Column)
		if a.Value.Expression.Present() {
			extra = append(extra, expressionColumns(a.Value.Expression)...)
		}
	}
	for _, c := range leaves(where) {
		if c.Column.Raw != "" {
			extra = append(extra, c.Column)
		}
		for _, e := range conditionExpressions(c) {
			if e.HasAggregate() {
				hasAgg = true
				if whereAgg == "" {
					whereAgg = firstOuterAgg(e)
				}
			}
			extra = append(extra, expressionColumns(e)...)
		}
	}
	innerMisuse := false
	for _, q := range subqueries {
		for _, c := range q.OrderBy {
			innerMisuse = innerMisuse || hasNestedAggregate(c.Expression, false)
		}
		for _, e := range q.Having {
			innerMisuse = innerMisuse || hasNestedAggregate(e, false)
		}
		for _, r := range q.Results {
			innerMisuse = innerMisuse || hasNestedAggregate(r.Value.Expression, false)
		}
		for _, c := range leaves(q.Where) {
			for _, e := range conditionExpressions(c) {
				innerMisuse = innerMisuse || e.HasAggregate()
			}
		}
	}
	miscounts := miscountsArguments(set, where, results, nil, nil)
	if sel, ok := s.(*stmt.Select); ok {
		miscounts = miscounts || miscountsArguments(nil, nil, nil, sel.Having, sel.OrderBy)
	}
	for _, q := range subqueries {
		miscounts = miscounts || miscountsArguments(nil, q.Where, q.Results, q.Having, q.OrderBy)
	}
	if !hasAgg && !hasNestedAgg && !innerMisuse && !miscounts {
		return false
	}
	_, _, err := open(t).run(src, nil)
	sqliteError(t, src, err, 1, "no such table: "+table.Value)

	// Build each table that the statement and its subqueries name, with every referenced column
	// (including excluded.c) and enough columns for an implicit-column insert, so SQLite reaches
	// the aggregate misuse check (or a predicted earlier structural error) and gives the same error
	// for src and canonical(s).
	type tbl struct {
		name stmt.Name
		cols []stmt.Name
	}
	var order []string
	byFold := map[string]*tbl{}
	add := func(name stmt.Name, cols []stmt.Name) {
		f := name.Fold()
		if byFold[f] == nil {
			order = append(order, f)
			byFold[f] = &tbl{name: name}
		}
		byFold[f].cols = append(byFold[f].cols, cols...)
	}
	add(table, extra)
	for _, q := range subqueries {
		if q.HasTable() {
			add(q.Table, subqueryNames(q))
		}
	}
	d := open(t)
	colCount := map[string]int{}
	for _, f := range order {
		tb := byFold[f]
		cols := distinct(tb.cols)
		if len(cols) == 0 {
			cols = []stmt.Name{{Value: "k"}}
		}
		var names []string
		seen := map[string]bool{}
		for _, c := range cols {
			names = append(names, swapCase(c.Value))
			seen[c.Fold()] = true
		}
		if ins, ok := s.(*stmt.Insert); ok && f == table.Fold() && ins.Columns == nil && len(names) < len(ins.Values) {
			if len(ins.Values) > 2000 {
				return true
			}
			for n := len(names) + 1; len(names) < len(ins.Values); n++ {
				pad := fmt.Sprint("s4ql c", n)
				for seen[strings.ToLower(pad)] {
					n++
					pad = fmt.Sprint("s4ql c", n)
				}
				seen[strings.ToLower(pad)] = true
				names = append(names, pad)
			}
		}
		if len(names) > 2000 {
			return true
		}
		colCount[f] = len(names)
		d.must(createColumns(swapCase(tb.name.Value), intColumns(names, 0)))
	}
	_, _, gotErr := d.run(src, nil)
	_, _, canonErr := d.run(canonical(s), nil)
	if gotErr == nil {
		t.Fatalf("%q: SQLite accepted a statement with an aggregate in WHERE or SET", src)
	}
	var se, ce *sqlite.Error
	if !errors.As(gotErr, &se) || !errors.As(canonErr, &ce) || se.Code != 1 || ce.Code != 1 || se.Message != ce.Message {
		t.Fatalf("%q: SQLite gives %v, canonical %q gives %v", src, gotErr, canonical(s), canonErr)
	}
	if miscounts {
		// The error is that of the number of arguments, or one of the statement that SQLite finds first.
		// Every table and every column is there.
		if strings.HasPrefix(se.Message, "no such ") {
			t.Fatalf("%q: SQLite gives %q for the wrong number of arguments", src, se.Message)
		}
		return true
	}
	if innerMisuse {
		// The two queries have separate aggregate scopes. Compare the exact
		// prepare error of the original text with that of the tree above.
		return true
	}
	resultCols := func(q *stmt.Select) int {
		if q.Results == nil {
			if q.Columns == nil {
				return colCount[q.Table.Fold()]
			}
			return len(q.Columns)
		}
		n := 0
		for _, r := range q.Results {
			if r.Star {
				n += colCount[q.Table.Fold()]
			} else {
				n++
			}
		}
		return n
	}
	var wantExact string
	isSelect := false
	switch s := s.(type) {
	case *stmt.Insert:
		switch {
		case s.Columns != nil && len(s.Columns) != len(s.Values):
			wantExact = fmt.Sprintf("%v values for %v columns", len(s.Values), len(s.Columns))
		case s.Columns == nil && colCount[table.Fold()] > len(s.Values):
			wantExact = fmt.Sprintf("table %v has %v columns but %v values were supplied", s.Table.Value, colCount[table.Fold()], len(s.Values))
		case len(s.Conflict.Target) > 1:
			wantExact = "ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint"
		}
	case *stmt.Select:
		isSelect = true
		if s.Having != nil && !aggSelect {
			wantExact = "HAVING clause on a non-aggregate query"
		}
		if resultCols(s) > 2000 || slices.ContainsFunc(s.Subqueries, func(q stmt.Select) bool { return resultCols(&q) > 2000 }) {
			wantExact = "too many columns in result set"
		}
	}
	if wantExact == "" {
		// In SELECT, an oversized result list (outer or EXISTS) wins over any WHERE error.
		// Otherwise, in SET the first assignment with an aggregate wins; in WHERE, a multi-column
		// scalar subquery (in SELECT) wins over an earlier aggregate unless an operator, literal,
		// parameter, comparison, or single-element constant IN/NOT IN came between them, an
		// oversized EXISTS (in UPDATE/DELETE) wins if reached before any aggregate, and otherwise
		// the last aggregate reached in text order is named.
		w := nameWalk{aggregates: true, subquery: func(c stmt.Condition) string {
			if c.Value.Subquery == 0 {
				return ""
			}
			q := &subqueries[c.Value.Subquery-1]
			if c.Operator == stmt.OpExists {
				if resultCols(q) > 2000 {
					return "too many columns in result set"
				}
			} else if isSelect && c.Operator != stmt.OpIn && c.Operator != stmt.OpNotIn && q.Columns == nil && q.Results == nil && colCount[q.Table.Fold()] > 1 {
				return "row value misused"
			}
			if havesNoAggregate([]stmt.Select{*q}) {
				return "HAVING clause on a non-aggregate query"
			}
			return ""
		}}
		for _, r := range results {
			if w.failed == "" && r.Value.Expression.Present() {
				w.expression(r.Value.Expression)
			}
		}
		if sel, ok := s.(*stmt.Select); ok && w.failed == "" {
			for _, e := range sel.Having {
				if !w.expression(e) {
					break
				}
			}
		}
		w.aggregates = false
		for _, a := range set {
			if w.failed == "" && a.Value.Expression.Present() {
				w.expression(a.Value.Expression)
			}
		}
		if w.aggregates = isSelect && aggSelect; w.failed == "" {
			w.conditions(where)
		}
		wantExact = w.failed
	}
	if wantExact == "" {
		if whereAgg == "" {
			t.Fatalf("%q: expected an aggregate in WHERE, SQLite gives %q", src, se.Message)
		}
		wantExact = "misuse of aggregate: " + whereAgg + "()"
	}
	if se.Message != wantExact {
		t.Fatalf("%q: SQLite gives %q, want %q", src, se.Message, wantExact)
	}
	return true
}

// miscountsArguments reports whether one of the expressions has a count(distinct x, y), of more arguments
// than SQLite's count takes.
func miscountsArguments(set []stmt.Assignment, where []stmt.Condition, results []stmt.ResultColumn, having []stmt.Expression, order []stmt.OrderColumn) bool {
	all := slices.Clone(having)
	for _, a := range set {
		all = append(all, a.Value.Expression)
	}
	for _, c := range where {
		all = append(all, conditionExpressions(c)...)
	}
	for _, r := range results {
		all = append(all, r.Value.Expression)
	}
	for _, o := range order {
		all = append(all, o.Expression)
	}
	return slices.ContainsFunc(all, func(e stmt.Expression) bool {
		return slices.ContainsFunc(nodesOf(e), func(n stmt.Expression) bool {
			return n.Kind == stmt.ExprAggregate && len(n.Operands)-len(n.CallOrder()) > 1
		})
	})
}

// hasNestedAggregate reports whether e has an [stmt.ExprAggregate] inside another [stmt.ExprAggregate].
func hasNestedAggregate(e stmt.Expression, inside bool) bool {
	if e.Kind == stmt.ExprAggregate {
		if inside {
			return true
		}
		inside = true
	}
	for _, o := range e.Operands {
		if hasNestedAggregate(o, inside) {
			return true
		}
	}
	return false
}

// withoutFromError is SQLite's error for the first name of the result columns results of a select without
// FROM, or "" if they have none: SQLite looks for the names of each with a [nameWalk] of its own.
func withoutFromError(results []stmt.ResultColumn) string {
	for _, r := range results {
		w := nameWalk{missing: func(stmt.Name) bool { return true }}
		if r.Column.Raw != "" {
			return noSuchColumn(r.Column)
		}
		if r.Value.Expression.Present() {
			w.expression(r.Value.Expression)
		}
		if w.failed != "" {
			return w.failed
		}
	}
	return ""
}

// withoutFromReads counts the selects without FROM that [checkWithoutFrom] ran to a row, so that a
// test can see that the check compares a row.
var withoutFromReads atomic.Int64

// checkWithoutFrom is [checkMeaning] of a select without FROM, which reads no table, on a database
// with a table that has a column of each name of src, which SQLite does not look at. SQLite gives `no
// tables specified` for a select list with *, and else `no such column` for its first name, in the
// order of the text. A select list of values alone gives one row, by the names that the statement
// gives the result columns: an alias or the Text of an unaliased value. With the arguments of
// [whereArgs], its row is that of a text that writes each value with every operator in parentheses,
// and of the canonical text, so that SQLite reads the values of src with the trees of s.
func checkWithoutFrom(t testing.TB, open func(testing.TB) *db, src string, s *stmt.Select) {
	t.Helper()
	results := s.Results
	switch {
	case s.Columns != nil:
		for _, c := range s.Columns {
			results = append(results, stmt.ResultColumn{Column: c})
		}
	case results == nil:
		results = []stmt.ResultColumn{{Star: true}}
	}
	var values []stmt.Term
	expressions, _ := expressionsOf(s)
	var named []stmt.Name
	star := false
	for _, r := range results {
		star = star || r.Star
		if r.Column.Raw != "" {
			named = append(named, r.Column)
		}
		values = append(values, r.Value)
		if r.Value.Expression.Present() {
			expressions = append(expressions, r.Value.Expression)
			named = append(named, expressionColumns(r.Value.Expression)...)
		}
	}
	for _, q := range s.Subqueries {
		for _, r := range q.Results {
			values = append(values, r.Value)
		}
		values = append(values, conditionValues(q.Where)...)
		values = append(values, q.Limit)
	}
	checkLiterals(t, open, src, values)
	checkExprLiterals(t, open, src, expressions)

	args := whereArgs(src, s.Parameters())
	for _, q := range s.Subqueries {
		if q.Limit.Parameter > 0 {
			args[q.Limit.Parameter-1] = limitArg(src)
		}
	}
	type tableOf struct {
		name  stmt.Name
		named []stmt.Name
	}
	var folds []string
	tables := map[string]*tableOf{}
	for _, q := range s.Subqueries {
		f := q.Table.Fold()
		if tables[f] == nil {
			folds = append(folds, f)
			tables[f] = &tableOf{name: q.Table}
		}
		tables[f].named = append(tables[f].named, subqueryNames(q)...)
	}
	runWith := func(sql string) ([]string, [][]stmt.Value, error) {
		d := open(t)
		if named != nil {
			cols := slices.Clone(named)
			if tb := tables["t"]; tb != nil {
				cols = append(cols, tb.named...)
			}
			a := newAnyTable("t", cols)
			d.must(a.create(a.names))
		}
		// The tables of the subqueries of EXISTS, each with a row of NULL.
		for _, f := range folds {
			if named != nil && f == "t" {
				continue
			}
			tb := tables[f]
			a := newAnyTable(swapCase(tb.name.Value), tb.named)
			d.must(a.create(a.names))
			d.must(fmt.Sprintf("insert into %v (%v) values (1)", quote(a.name), quote(a.names[a.key])))
		}
		d.stepLimit = exprStepLimit(hasRandomblob(s), len(results), 1, false)
		d.resultBudget = resultBudget
		names, rows, err := d.run(sql, args)
		d.stepLimit = 0
		d.resultBudget = 0
		if err == nil {
			is.Equal(t, d.parameters(sql), len(args), sql)
		}
		return names, rows, err
	}
	gotNames, got, err := runWith(src)
	switch {
	case star:
		sqliteError(t, src, err, 1, "no tables specified")
		return
	case named != nil:
		sqliteError(t, src, err, 1, withoutFromError(results))
		return
	}
	for _, r := range results {
		if r.Value.Expression.Kind != stmt.ExprSubquery {
			continue
		}
		q := s.Subqueries[r.Value.Expression.Subquery-1]
		if q.Columns != nil || q.Results != nil {
			continue
		}
		if n := len(newAnyTable("", tables[q.Table.Fold()].named).names); n > 1 {
			sqliteError(t, src, err, 1, fmt.Sprintf("sub-select returns %v columns - expected 1", n))
			return
		}
	}
	if err != nil && !isTooBig(err) && !isStepError(err) && !errors.Is(err, errBudgetExceeded) {
		is.NotError(t, err, src)
	}
	var wantNames []string
	for _, r := range results {
		if r.Alias.Raw != "" {
			wantNames = append(wantNames, r.Alias.Value)
		} else {
			wantNames = append(wantNames, r.Text)
		}
	}
	is.Equal(t, fmt.Sprint(wantNames), fmt.Sprint(gotNames), src)
	if err == nil {
		is.Equal(t, 1, len(got), src)
		withoutFromReads.Add(1)
	}
	term := func(v stmt.Term) string {
		return resultTerm(v, s.Subqueries, parenthesized)
	}
	ref := "select " + distinctText(s) + resultList(results, term, false)
	_, want, refErr := runWith(ref)
	is.Equal(t, fmt.Sprint(refErr), fmt.Sprint(err), src+"\n"+ref)
	is.Equal(t, showRows(want), showRows(got), src+"\n"+ref)
	_, canonicalRows, canonicalErr := runWith(canonical(s))
	is.Equal(t, fmt.Sprint(err), fmt.Sprint(canonicalErr), src)
	is.Equal(t, showRows(got), showRows(canonicalRows), src)
}

// expressionColumns of e: the names of its columns, including excluded.c, in the order of the text.
func expressionColumns(e stmt.Expression) []stmt.Name {
	var names []stmt.Name
	for _, n := range nodesOf(e) {
		if n.Kind == stmt.ExprColumn || n.Kind == stmt.ExprExcluded {
			names = append(names, n.Column)
		}
	}
	return names
}

// orderValues of a column of ORDER BY without a condition: NULL and values of every type, two of
// which compare equal, so that the rows tie on them.
var orderValues = []stmt.Value{stmt.Null{}, stmt.Integer(math.MinInt64), stmt.Integer(-1), stmt.Integer(2), stmt.Real(-1.5),
	stmt.Real(2), stmt.Real(math.Copysign(0, -1)), stmt.Text(""), stmt.Text("B"), stmt.Text("a"), stmt.Text("é"), stmt.Blob{},
	stmt.Blob{0}, stmt.Blob{0xff}}

// orderedRows of the table for the select s of src with args, at least least of them: those of
// [anyTable.rows], with the values of [orderValues] in each column of ORDER BY that no condition
// tests.
func (a anyTable) orderedRows(src string, s *stmt.Select, args []stmt.Value, least int) [][]stmt.Value {
	tested := map[string]bool{}
	for _, c := range leaves(s.Where) {
		tested[c.Column.Fold()] = true
	}
	pools := a.pools(s.Where, args)
	for _, c := range s.OrderBy {
		if i := a.index[c.Name.Fold()]; !tested[c.Name.Fold()] {
			pools[i] = orderValues
		}
	}
	return whereRows(src, pools, a.key, least)
}

// limitArg of a ? of LIMIT in the statement src: an integer that the length of the text picks, none,
// one, a few, more than any table of the checks has rows, or the largest of 64 bits.
func limitArg(src string) stmt.Value {
	limits := []stmt.Value{stmt.Integer(0), stmt.Integer(1), stmt.Integer(3), stmt.Integer(1000), stmt.Integer(math.MaxInt64)}
	return limits[len(src)%len(limits)]
}

// checkOrder of the select s of src, whose rows with args on the table a are got: the canonical text
// of s with * in place of its select list reads the rows in the order of the columns of ORDER BY,
// each in its direction, as [compareValues] orders values, and as many as LIMIT says, but no more than
// the rows that the text without LIMIT reads; those rows are the first ones of the text without
// LIMIT, by their values in the columns of ORDER BY; and got is those rows with the columns of the
// select list. read reads the rows of a text with the arguments of its parameters.
func checkOrder(t testing.TB, src string, s *stmt.Select, a anyTable, args []stmt.Value, got [][]stmt.Value, read func(string, []stmt.Value) ([][]stmt.Value, error)) {
	t.Helper()
	if s.Distinct {
		checkDistinctOrder(t, src, s, args, got, read)
		return
	}
	star := *s
	star.Columns = nil
	all, starErr := read(canonical(&star), args)
	if starErr != nil && !errors.Is(starErr, errBudgetExceeded) {
		is.NotError(t, starErr, src)
	}
	positions := make([]int, len(s.OrderBy))
	for i, c := range s.OrderBy {
		positions[i] = a.index[c.Name.Fold()]
	}
	keys := func(row []stmt.Value) string {
		var parts []stmt.Value
		for _, p := range positions {
			parts = append(parts, row[p])
		}
		return showRows([][]stmt.Value{parts})
	}
	for i := 1; i < len(all); i++ {
		for j, c := range s.OrderBy {
			cmp := compareValues(all[i-1][positions[j]], all[i][positions[j]])
			if c.Descending {
				cmp = -cmp
			}
			if cmp < 0 {
				break
			}
			if cmp > 0 {
				t.Fatalf("%q: the rows are not in the order of ORDER BY at row %v:\n%v", src, i, showRows(all))
			}
		}
	}
	if starErr != nil {
		// Widening the select list to * hit resultBudget; ordering of the rows read within the
		// budget has been checked above.
		return
	}
	if s.Limited() {
		limit := s.Limit.Value
		if s.Limit.Parameter > 0 {
			limit = args[s.Limit.Parameter-1]
		}
		unlimited := star
		unlimited.Limit = stmt.Term{}
		// The ? of LIMIT is the last parameter.
		every, unlimErr := read(canonical(&unlimited), args[:unlimited.Parameters()])
		if unlimErr != nil && !errors.Is(unlimErr, errBudgetExceeded) {
			is.NotError(t, unlimErr, src)
		}
		if unlimErr == nil {
			n := min(int64(len(every)), int64(limit.(stmt.Integer)))
			if int64(len(all)) != n {
				t.Fatalf("%q: %v rows with LIMIT %v, of %v without it", src, len(all), show(limit), len(every))
			}
		}
		for i := range min(len(all), len(every)) {
			if keys(all[i]) != keys(every[i]) {
				t.Fatalf("%q: the row %v with LIMIT is %v, without it %v", src, i, showRows(all[i:i+1]), showRows(every[i:i+1]))
			}
		}
	}
	if len(got) != len(all) {
		t.Fatalf("%q: %v rows, and %v with *", src, len(got), len(all))
	}
	for i, row := range all {
		want := row
		if s.Columns != nil {
			want = nil
			for _, c := range s.Columns {
				want = append(want, row[a.index[c.Fold()]])
			}
		}
		if showRows([][]stmt.Value{want}) != showRows(got[i:i+1]) {
			t.Fatalf("%q: the row %v is %v, with * %v", src, i, showRows(got[i:i+1]), showRows(all[i:i+1]))
		}
	}
}

// checkDistinctOrder is [checkOrder] of a select with DISTINCT and a list of columns, or of *, which
// has no wider list to compare with: no two rows of got are equal, they come in the order of the
// columns of ORDER BY that the list holds, up to the first that it does not, and as many as LIMIT says
// of those that the text without LIMIT reads.
func checkDistinctOrder(t testing.TB, src string, s *stmt.Select, args []stmt.Value, got [][]stmt.Value, read func(string, []stmt.Value) ([][]stmt.Value, error)) {
	t.Helper()
	compareRows := func(a, b []stmt.Value) int {
		for i := range a {
			if c := compareValues(a[i], b[i]); c != 0 {
				return c
			}
		}
		return 0
	}
	sorted := slices.SortedFunc(slices.Values(got), compareRows)
	for i := 1; i < len(sorted); i++ {
		if compareRows(sorted[i-1], sorted[i]) == 0 {
			t.Fatalf("%q: two equal rows: %v", src, showRows(sorted[i-1:i+1]))
		}
	}
	for i := 1; i < len(got); i++ {
		for _, c := range s.OrderBy {
			at := slices.IndexFunc(s.Columns, func(n stmt.Name) bool { return n.Fold() == c.Name.Fold() })
			if at < 0 {
				break
			}
			cmp := compareValues(got[i-1][at], got[i][at])
			if c.Descending {
				cmp = -cmp
			}
			if cmp < 0 {
				break
			}
			if cmp > 0 {
				t.Fatalf("%q: the rows are not in the order of ORDER BY at row %v:\n%v", src, i, showRows(got))
			}
		}
	}
	if !s.Limited() {
		return
	}
	limit := s.Limit.Value
	if s.Limit.Parameter > 0 {
		limit = args[s.Limit.Parameter-1]
	}
	unlimited := *s
	unlimited.Limit = stmt.Term{}
	every, err := read(canonical(&unlimited), args[:unlimited.Parameters()])
	if errors.Is(err, errBudgetExceeded) {
		return
	}
	is.NotError(t, err, src)
	if n := min(int64(len(every)), int64(limit.(stmt.Integer))); int64(len(got)) != n {
		t.Fatalf("%q: %v rows with LIMIT %v, of %v without it", src, len(got), show(limit), len(every))
	}
}

// compareValues a and b as SQLite orders values without a collation: NULL first, then the numbers,
// an integer and a real by their exact values, then the texts by their bytes, then the blobs by
// their bytes. It gives a negative number if a comes first, a positive one if b does, and 0 if they
// tie.
func compareValues(a, b stmt.Value) int {
	rank := func(v stmt.Value) int {
		switch v.(type) {
		case stmt.Null:
			return 0
		case stmt.Integer, stmt.Real:
			return 1
		case stmt.Text:
			return 2
		}
		return 3
	}
	if ra, rb := rank(a), rank(b); ra != rb {
		return ra - rb
	}
	number := func(v stmt.Value) *big.Float {
		if i, ok := v.(stmt.Integer); ok {
			return new(big.Float).SetInt64(int64(i))
		}
		return big.NewFloat(float64(v.(stmt.Real)))
	}
	switch a := a.(type) {
	case stmt.Integer, stmt.Real:
		return number(a).Cmp(number(b))
	case stmt.Text:
		return strings.Compare(string(a), string(b.(stmt.Text)))
	case stmt.Blob:
		return bytes.Compare(a, b.(stmt.Blob))
	}
	return 0
}

// checkChange is [checkMeaning] of an UPDATE, whose assignments are set, or of a DELETE, for which
// set is nil, of the table with the conditions where. The value of each literal is the one that
// SQLite gives its text. The table is an [anyTable] of the columns that src names, those of the
// assignments first, with the rows of [anyTable.rows], three at least. On it, src leaves the same
// rows as the canonical text does, with the same arguments, which differ from each other, and changes
// as many rows, as SQLite counts them. Each row that is left is the row before, or, for an update,
// the row before with the values of the assignments; an update without WHERE changes every row, and
// a delete without WHERE leaves none. SQLite gives `no such table` for src without the table, `no such
// column` for the first column of the assignments on a table without it, and for the last on a table
// without it and without the columns of the conditions, with the value of the name, also of one in
// double quotes, and `no such column` for the columns of the conditions that no assignment names, as
// [anyTable.checkMissing] says.
func checkChange(t testing.TB, open func(testing.TB) *db, src string, s stmt.Statement, table stmt.Name, set []stmt.Assignment, where []stmt.Condition, returning stmt.Returning) {
	t.Helper()
	var terms []stmt.Term
	var named []stmt.Name
	for _, as := range set {
		terms = append(terms, as.Value)
		named = append(named, as.Column)
	}
	checkLiterals(t, open, src, append(terms, conditionValues(where)...))
	for _, c := range leaves(where) {
		named = append(named, c.Column)
	}
	named = append(named, returning.Columns...)
	args := whereArgs(src, s.Parameters())
	a := newAnyTable(swapCase(table.Value), named)
	rows := a.rows(src, where, args, 3)
	run := func(sql string) (int, [][]stmt.Value, error) {
		d := open(t)
		d.must(a.create(a.names))
		d.insert(a.name, rows)
		is.Equal(t, d.parameters(sql), s.Parameters(), sql)
		if _, _, err := d.run(sql, args); err != nil {
			t.Fatalf("%q: %v", sql, err)
		}
		changes := int(d.value("select changes()").(stmt.Integer))
		d.resultBudget = resultBudget
		_, left, err := d.run("select * from "+quote(a.name), nil)
		d.resultBudget = 0
		if err != nil && !errors.Is(err, errBudgetExceeded) {
			is.NotError(t, err)
		}
		return changes, left, err
	}
	changes, got, leftErr := run(src)
	canonicalChanges, want, canonicalLeftErr := run(canonical(s))
	is.Equal(t, fmt.Sprint(canonicalLeftErr), fmt.Sprint(leftErr), src)
	is.Equal(t, showRows(want), showRows(got), src)
	is.Equal(t, canonicalChanges, changes, src)

	// Each row that is left is the row of its key before, or that row with the values of the
	// assignments.
	before := map[stmt.Integer][]stmt.Value{}
	for _, row := range rows {
		before[row[a.key].(stmt.Integer)] = row
	}
	updated := func(row []stmt.Value) []stmt.Value {
		row = slices.Clone(row)
		for _, as := range set {
			v := as.Value.Value
			if as.Value.Parameter > 0 {
				v = args[as.Value.Parameter-1]
			}
			row[a.index[as.Column.Fold()]] = v
		}
		return row
	}
	differ, could := 0, 0
	for _, row := range got {
		old, ok := before[row[a.key].(stmt.Integer)]
		if !ok {
			t.Fatalf("%q: a row that was not there: %v", src, showRows([][]stmt.Value{row}))
		}
		same := showRows([][]stmt.Value{old}) == showRows([][]stmt.Value{row})
		changed := set != nil && showRows([][]stmt.Value{updated(old)}) == showRows([][]stmt.Value{row})
		if !same && !changed {
			t.Fatalf("%q: the row %vwas %v", src, showRows([][]stmt.Value{row}), showRows([][]stmt.Value{old}))
		}
		if !same {
			differ++
		}
		if changed {
			could++
		}
	}
	if leftErr == nil {
		if set == nil {
			is.Equal(t, len(rows)-len(got), changes, src)
		} else {
			is.Equal(t, len(rows), len(got), src)
			// A row that an update changes can keep its values, if the assignments give it those it had.
			if changes < differ || changes > could {
				t.Fatalf("%q: SQLite changed %v rows, of which %v differ, and %v have the values of the assignments", src, changes, differ, could)
			}
		}
	}
	if where == nil {
		is.Equal(t, len(rows), changes, src)
	} else {
		count(&changeReads, changes, len(rows))
	}

	_, _, err := open(t).run(src, args)
	sqliteError(t, src, err, 1, "no such table: "+table.Value)
	listed := map[string]bool{}
	if set != nil {
		// SQLite looks for the columns of the assignments before those of the conditions, in the
		// order of the text, and prints the value of the name, also of one in double quotes.
		first, last := set[0].Column, set[len(set)-1].Column
		a.refuses(t, open, src, args, map[string]bool{first.Fold(): true}, "no such column: "+first.Value)
		for _, as := range set {
			listed[as.Column.Fold()] = true
		}
		// Without the columns of the conditions too, SQLite names the column of the assignment.
		missing := map[string]bool{last.Fold(): true}
		for _, c := range leaves(where) {
			if !listed[c.Column.Fold()] {
				missing[c.Column.Fold()] = true
			}
		}
		a.refuses(t, open, src, args, missing, "no such column: "+last.Value)
	}
	a.checkMissing(t, open, src, args, where, listed)
	if !returning.Present() {
		return
	}
	checkChangeReturning(t, open, src, s, a, rows, args, set, where, returning)
	// SQLite looks for the columns of RETURNING after those of the assignments and the conditions, in
	// the order of the text.
	for _, c := range leaves(where) {
		listed[c.Column.Fold()] = true
	}
	var missing []stmt.Name
	for _, c := range returning.Columns {
		if !listed[c.Fold()] {
			missing = append(missing, c)
		}
	}
	if missing != nil {
		a.noSuchColumn(t, open, src, args, missing[0], map[string]bool{missing[0].Fold(): true})
		all := map[string]bool{}
		for _, n := range missing {
			all[n.Fold()] = true
		}
		a.noSuchColumn(t, open, src, args, missing[0], all)
	}
}

// checkChangeReturning of the update or the delete s of src with RETURNING, with args, on the table a
// with the rows: src gives a row for each row that the conditions where choose, as many as SQLite
// counts as changed, with the columns of RETURNING, or every column for *, by the names that the
// table stores. An update gives the values of each such row after it, and a delete those before it,
// as a select of the same columns reads them, in some order. The canonical text gives the same rows,
// in the same order.
func checkChangeReturning(t testing.TB, open func(testing.TB) *db, src string, s stmt.Statement, a anyTable, rows [][]stmt.Value, args []stmt.Value, set []stmt.Assignment, where []stmt.Condition, returning stmt.Returning) {
	t.Helper()
	// The arguments of the conditions come after those of the assignments.
	assigned := 0
	for _, as := range set {
		if as.Value.Parameter > 0 {
			assigned++
		}
	}
	read := func(sql string) (string, int, error) {
		d := open(t)
		d.must(a.create(a.names))
		d.insert(a.name, rows)
		_, chosen, err := d.run(`select "s4ql key" from `+quote(a.name)+canonicalWhere(where, nil), args[assigned:])
		is.NotError(t, err)
		var keys []string
		for _, row := range chosen {
			keys = append(keys, literal(row[0]))
		}
		selectChosen := func() (string, error) {
			d.resultBudget = resultBudget
			names, rows, err := d.run("select "+returningList(returning)+" from "+quote(a.name)+` where "s4ql key" in (`+strings.Join(keys, ", ")+")", nil)
			d.resultBudget = 0
			if err != nil && !errors.Is(err, errBudgetExceeded) {
				is.NotError(t, err)
			}
			return fmt.Sprint(names, "\n", sortedRows(rows)), err
		}
		want, wantErr := "", error(nil)
		if set == nil {
			want, wantErr = selectChosen()
		}
		d.resultBudget = resultBudget
		names, got, err := d.run(sql, args)
		d.resultBudget = 0
		if err != nil && !errors.Is(err, errBudgetExceeded) {
			t.Fatalf("%q: %v", sql, err)
		}
		if err == nil {
			is.Equal(t, int(d.value("select changes()").(stmt.Integer)), len(got), sql)
			if set != nil {
				want, wantErr = selectChosen()
			}
			if wantErr == nil {
				is.Equal(t, want, fmt.Sprint(names, "\n", sortedRows(got)), sql)
			}
		}
		return fmt.Sprint(names, "\n", showRows(got), err), len(got), err
	}
	got, n, err := read(src)
	canonicalGot, _, _ := read(canonical(s))
	is.Equal(t, got, canonicalGot, src)
	if where != nil && err == nil {
		count(&returningReads, n, len(rows))
	}
}

// subqueryReads counts the subqueries that [checkSubqueries] ran, by whether they gave no row, and so
// NULL, or a value, so that a test can see that the check compares both.
var subqueryReads [2]atomic.Int64

// checkSubqueries is [checkMeaning] of a select, an update, or a delete with a scalar subquery, and
// reports whether s is one. Each table of the statement is an [anyTable] of the columns that the
// statement names of it, by the fold of the name of the table, so that a subquery of the table of
// the statement reads that table. It holds the values around those of the conditions on it, as
// [anyTable.rows] gives them, and NULL and the least value of each type but the real in a column of
// a condition with a subquery and in the column of a subquery. On it, src does what the text does in
// which each subquery is a ? whose argument is the value that SQLite gives the select of the
// subquery, as the span of the select holds it, run alone with its arguments, on the tables as they
// are before src: of its column in its first row, or NULL without a row. So the parentheses, the
// span of each select, and the numbers of the parameters are those of the text, and the value of a
// subquery is that of its first row before the statement changes any. The subquery of IN is a list of a
// ? for each of its rows there. The canonical text does the same. A select gives the same rows, by the same names, and an update or a delete the same count of
// changes, the same rows of RETURNING, and the same rows left in its table. SQLite gives `no such
// table` for src without any table, and for the table of a subquery that is not the table of the
// statement without that table. A subquery of * of a table of more than one column gives `row value
// misused` in a select, and `sub-select returns 3 columns - expected 1`, with the number of the
// columns, in an update and a delete, but for != with the subquery on the left of its column, which
// gives `row value misused` there too; and the check ends there.
func checkSubqueries(t testing.TB, open func(testing.TB) *db, src string, s stmt.Statement) bool {
	t.Helper()
	var table stmt.Name
	var named []stmt.Name
	var where []stmt.Condition
	var subqueries []stmt.Select
	var terms []stmt.Term
	switch s := s.(type) {
	case *stmt.Select:
		table, where, subqueries = s.Table, s.Where, s.Subqueries
		named = slices.Clone(s.Columns)
		named = append(named, orderNames(s.OrderBy)...)
		terms = append(terms, s.Limit)
	case *stmt.Update:
		table, where, subqueries = s.Table, s.Where, s.Subqueries
		for _, a := range s.Set {
			named = append(named, a.Column)
			terms = append(terms, a.Value)
		}
		named = append(named, s.Returning.Columns...)
	case *stmt.Delete:
		table, where, subqueries = s.Table, s.Where, s.Subqueries
		named = slices.Clone(s.Returning.Columns)
	}
	if subqueries == nil {
		return false
	}
	terms = append(terms, conditionValues(where)...)

	// The tables, the one of the statement first, by the folds of their names.
	type tableOf struct {
		name  stmt.Name
		named []stmt.Name
		where []stmt.Condition
		// selected are the columns of the subqueries of the table.
		selected []stmt.Name
	}
	var folds []string
	tables := map[string]*tableOf{}
	add := func(n stmt.Name, named []stmt.Name, where []stmt.Condition) *tableOf {
		tb := tables[n.Fold()]
		if tb == nil {
			tb = &tableOf{name: n}
			tables[n.Fold()] = tb
			folds = append(folds, n.Fold())
		}
		tb.named = append(tb.named, named...)
		for _, c := range leaves(where) {
			if c.Column.Raw != "" {
				tb.named = append(tb.named, c.Column)
			}
		}
		tb.where = append(tb.where, where...)
		return tb
	}
	add(table, named, where)
	for _, q := range subqueries {
		named := subqueryNames(q)
		tb := add(q.Table, named, q.Where)
		tb.selected = append(tb.selected, q.Columns...)
		for _, r := range q.Results {
			terms = append(terms, r.Value)
		}
		terms = append(terms, q.Limit)
		terms = append(terms, conditionValues(q.Where)...)
	}
	checkLiterals(t, open, src, terms)

	args := whereArgs(src, s.Parameters())
	if sel, ok := s.(*stmt.Select); ok && sel.Limit.Parameter > 0 {
		args[sel.Limit.Parameter-1] = limitArg(src)
	}
	for _, q := range subqueries {
		if q.Limit.Parameter > 0 {
			args[q.Limit.Parameter-1] = limitArg(src)
		}
	}
	type built struct {
		a    anyTable
		rows [][]stmt.Value
	}
	all := map[string]built{}
	for _, f := range folds {
		tb := tables[f]
		a := newAnyTable(swapCase(tb.name.Value), tb.named)
		var plain []stmt.Condition
		for _, c := range leaves(tb.where) {
			if c.Value.Subquery == 0 {
				plain = append(plain, c)
			}
		}
		pools := a.pools(plain, args)
		others := slices.Clone(tb.selected)
		for _, c := range leaves(tb.where) {
			if c.Value.Subquery > 0 && c.Operator != stmt.OpExists {
				others = append(others, c.Column)
			}
		}
		for _, n := range others {
			if i := a.index[n.Fold()]; pools[i] == nil {
				pools[i] = []stmt.Value{stmt.Null{}, stmt.Integer(math.MinInt64), stmt.Text(""), stmt.Blob{}}
			}
		}
		all[f] = built{a: a, rows: whereRows(src+" "+f, pools, a.key, 3)}
	}
	// build a database of the tables, without the one of the fold without.
	build := func(without string) *db {
		d := open(t)
		for _, f := range folds {
			if f != without {
				d.must(all[f].a.create(all[f].a.names))
				d.insert(all[f].a.name, all[f].rows)
			}
		}
		return d
	}
	_, isSelect := s.(*stmt.Select)
	for _, c := range leaves(where) {
		if c.Value.Subquery == 0 || c.Operator == stmt.OpExists {
			continue
		}
		q := subqueries[c.Value.Subquery-1]
		if n := len(all[q.Table.Fold()].a.names); q.Columns == nil && q.Results == nil && n > 1 {
			// SQLite names the fault in a select, and the number of the columns in an update and a
			// delete, but for != with the subquery on the left, where it names the fault too.
			want := "row value misused"
			if q.Set || !isSelect && (!c.ValueFirst || c.Operator != stmt.OpNotEqual) {
				want = fmt.Sprintf("sub-select returns %v columns - expected 1", n)
			}
			_, _, err := build("").run(src, args)
			sqliteError(t, src, err, 1, want)
			return true
		}
	}

	if havesNoAggregate(subqueries) {
		_, _, err := build("").run(src, args)
		sqliteError(t, src, err, 1, "HAVING clause on a non-aggregate query")
		return true
	}

	outer := all[table.Fold()].a
	run := func(sql string, args []stmt.Value) string {
		d := build("")
		is.Equal(t, d.parameters(sql), len(args), sql)
		d.resultBudget = resultBudget
		names, rows, err := d.run(sql, args)
		d.resultBudget = 0
		if errors.Is(err, errBudgetExceeded) || isStepError(err) {
			return fmt.Sprint(names, "\n", showRows(rows), err.Error())
		}
		if err != nil {
			t.Fatalf("%q: %v", sql, err)
		}
		got := fmt.Sprint(names, "\n", sortedRows(rows))
		if !isSelect {
			d.resultBudget = resultBudget
			_, left, err := d.run("select * from "+quote(outer.name), nil)
			d.resultBudget = 0
			if err != nil && !errors.Is(err, errBudgetExceeded) {
				is.NotError(t, err)
			}
			got += fmt.Sprint("\n", show(d.value("select changes()")), "\n", showRows(left), err)
		}
		return got
	}

	// The parameters of the statement, by the offsets of their ?, to find those before a subquery.
	var offsets []int
	for _, tk := range token.Tokens(src) {
		if tk.Kind == token.Variable {
			offsets = append(offsets, tk.Offset)
		}
	}
	is.Equal(t, len(args), len(offsets), src)
	spans := make([]stmt.Span, len(subqueries))
	if u, ok := s.(*stmt.Update); ok {
		for _, a := range u.Set {
			if k := a.Value.Subquery; k > 0 {
				spans[k-1] = a.Value.Span
			}
		}
	}
	for _, c := range leaves(where) {
		if k := c.Value.Subquery; k > 0 {
			spans[k-1] = c.Value.Span
		}
	}
	text, textArgs := src, slices.Clone(args)
	for k := len(subqueries) - 1; k >= 0; k-- {
		q, sp := subqueries[k], spans[k]
		before := 0
		for _, o := range offsets {
			if o < sp.Start {
				before++
			}
		}
		own := q.Parameters()
		sub := build("")
		sub.resultBudget = resultBudget
		_, rows, err := sub.run(src[q.Span.Start:q.Span.End], args[before:before+own])
		if isStepError(err) {
			// The values of the subquery are not known. The statement fails too if it reads them.
			is.Equal(t, run(canonical(s), args), run(src, args), src)
			return true
		}
		if err != nil && (!errors.Is(err, errBudgetExceeded) || len(rows) == 0) {
			t.Fatalf("%q: the subquery %q: %v", src, src[q.Span.Start:q.Span.End], err)
		}
		if q.Set {
			if err != nil {
				// The values are not all read.
				return true
			}
			values := make([]stmt.Value, len(rows))
			for i, row := range rows {
				values[i] = row[0]
			}
			text = text[:sp.Start] + "(" + strings.TrimSuffix(strings.Repeat("?, ", len(rows)), ", ") + ")" + text[sp.End:]
			textArgs = slices.Concat(textArgs[:before], values, textArgs[before+own:])
			subqueryReads[min(len(rows), 1)].Add(1)
			continue
		}
		var v stmt.Value = stmt.Null{}
		if slices.ContainsFunc(leaves(where), func(c stmt.Condition) bool { return c.Value.Subquery == k+1 && c.Operator == stmt.OpExists }) {
			v = stmt.Integer(min(len(rows), 1))
		} else if len(rows) > 0 {
			v = rows[0][0]
			subqueryReads[1].Add(1)
		} else {
			subqueryReads[0].Add(1)
		}
		text = text[:sp.Start] + "?" + text[sp.End:]
		textArgs = slices.Concat(textArgs[:before], []stmt.Value{v}, textArgs[before+own:])
	}

	is.Equal(t, s.Parameters(), len(args), src)
	got := run(src, args)
	is.Equal(t, run(text, textArgs), got, src)
	is.Equal(t, run(canonical(s), args), got, src)

	_, _, err := open(t).run(src, args)
	sqliteError(t, src, err, 1, "no such table: "+table.Value)
	seen := map[string]bool{table.Fold(): true}
	for _, q := range subqueries {
		if !seen[q.Table.Fold()] {
			seen[q.Table.Fold()] = true
			_, _, err := build(q.Table.Fold()).run(src, args)
			sqliteError(t, src, err, 1, "no such table: "+q.Table.Value)
		}
	}
	return true
}

// havesNoAggregate reports whether one of the selects has a HAVING without a GROUP BY and an aggregate,
// which SQLite refuses.
func havesNoAggregate(selects []stmt.Select) bool {
	return slices.ContainsFunc(selects, func(q stmt.Select) bool { return q.Having != nil && q.GroupBy == nil && !q.HasAggregate() })
}

// sortedRows of a result, as [showRows] shows them, in the order of their text.
func sortedRows(rows [][]stmt.Value) string {
	var lines []string
	for _, row := range rows {
		lines = append(lines, showRows([][]stmt.Value{row}))
	}
	slices.Sort(lines)
	return strings.Join(lines, "")
}

// whereArgs gives each of the n parameters of the statement src a value of a type that the length of
// the text and the number of the parameter pick, NULL among them, and the values differ from each
// other, so that a value that goes to the wrong condition or the wrong column is seen.
func whereArgs(src string, n int) []stmt.Value {
	values := []stmt.Value{stmt.Integer(math.MinInt64), stmt.Real(-0.5), stmt.Text("a"), stmt.Blob{1}, stmt.Null{}, stmt.Integer(7), stmt.Text("")}
	var args []stmt.Value
	for i := range n {
		v := values[(len(src)+i)%len(values)]
		if i >= len(values) {
			v = stmt.Integer(int64(i) * 1000)
		}
		args = append(args, v)
	}
	return args
}

// around the value v: v, and the values of its type just below and just above it, which a comparison
// with v tells apart from it. NULL has none.
func around(v stmt.Value) []stmt.Value {
	vs := []stmt.Value{v}
	switch v := v.(type) {
	case stmt.Integer:
		if v > math.MinInt64 {
			vs = append(vs, v-1)
		}
		if v < math.MaxInt64 {
			vs = append(vs, v+1)
		}
	case stmt.Real:
		for _, f := range []float64{math.Nextafter(float64(v), math.Inf(-1)), math.Nextafter(float64(v), math.Inf(1))} {
			if !math.IsInf(f, 0) {
				vs = append(vs, stmt.Real(f))
			}
		}
	case stmt.Text:
		vs = append(vs, v+"a")
		if _, n := utf8.DecodeLastRuneInString(string(v)); n > 0 {
			vs = append(vs, v[:len(v)-n])
		}
	case stmt.Blob:
		vs = append(vs, append(slices.Clone(v), 0))
		if len(v) > 0 {
			vs = append(vs, v[:len(v)-1])
		}
	}
	return vs
}

// whereRows of a table whose columns have the values of pools, and whose primary key is at key: every
// combination of the values of the pools that are not nil, or 100 at random, from a seed of src, if
// they are more, and at least least rows, of which those after the combinations repeat them. A column
// without a pool has a number of its own in each row, and the key counts down from the number of
// rows, so that the rows are inserted in the reverse of key order.
func whereRows(src string, pools [][]stmt.Value, key, least int) [][]stmt.Value {
	n := 1
	for i, p := range pools {
		if i != key && p != nil && n <= 100 {
			n *= len(p)
		}
	}
	random := n > 100
	n = max(min(n, 100), least)
	h := fnv.New64a()
	_, _ = h.Write([]byte(src))
	r := rand.New(rand.NewPCG(h.Sum64(), 0x3a1e))
	var rows [][]stmt.Value
	for k := range n {
		row := make([]stmt.Value, len(pools))
		m := k
		for i, p := range pools {
			switch {
			case i == key:
				row[i] = stmt.Integer(n - k)
			case p == nil:
				row[i] = stmt.Integer(1000*k + i)
			case random:
				row[i] = p[r.IntN(len(p))]
			default:
				row[i] = p[m%len(p)]
				m /= len(p)
			}
		}
		rows = append(rows, row)
	}
	return rows
}

// insert the rows into the table, each value bound as its type.
func (d *db) insert(table string, rows [][]stmt.Value) {
	d.t.Helper()
	sql := fmt.Sprintf("insert into %v values (%v)", quote(table), strings.TrimSuffix(strings.Repeat("?, ", len(rows[0])), ", "))
	s, err := d.c.Prepare(sql)
	is.NotError(d.t, err)
	defer func() { _ = s.Finalize() }()
	for _, row := range rows {
		is.NotError(d.t, bind(s, row))
		_, err := s.Step()
		is.NotError(d.t, err, sql)
		is.NotError(d.t, s.Reset())
	}
}

// bind the values to the parameters of s, by position, each as its type.
func bind(s *sqlite.Stmt, values []stmt.Value) error {
	for i, v := range values {
		var err error
		switch v := v.(type) {
		case stmt.Integer:
			err = s.BindInt64(i+1, int64(v))
		case stmt.Real:
			err = s.BindDouble(i+1, float64(v))
		case stmt.Text:
			err = s.BindText(i+1, string(v))
		case stmt.Blob:
			err = s.BindBlob(i+1, v)
		case stmt.Null:
			err = s.BindNull(i + 1)
		default:
			panic(fmt.Sprintf("bind: %T", v))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// run the first statement of sql with args bound by position, as [bind] binds them, and give the
// names of its result columns, its rows, and its error.
func (d *db) run(sql string, args []stmt.Value) ([]string, [][]stmt.Value, error) {
	s, _, err := d.c.PrepareFirst(sql)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = s.Finalize() }()
	if err := bind(s, args); err != nil {
		return nil, nil, err
	}
	var names []string
	for i := range s.ColumnCount() {
		names = append(names, s.ColumnName(i))
	}
	defer d.withLimit(sql, d.stepLimit)()
	var rows [][]stmt.Value
	used := 0
	for {
		ok, err := s.Step()
		if err != nil || !ok {
			return names, rows, err
		}
		row := make([]stmt.Value, s.ColumnCount())
		rowBytes := 0
		for i := range row {
			rowBytes += 16
			switch s.ColumnType(i) {
			case sqlite.TypeInteger:
				row[i] = stmt.Integer(s.ColumnInt64(i))
			case sqlite.TypeFloat:
				row[i] = stmt.Real(s.ColumnDouble(i))
			case sqlite.TypeText:
				v := s.ColumnText(i)
				rowBytes += len(v)
				row[i] = stmt.Text(v)
			case sqlite.TypeBlob:
				v := s.ColumnBlob(i)
				rowBytes += len(v)
				row[i] = stmt.Blob(v)
			default:
				row[i] = stmt.Null{}
			}
			if d.resultBudget > 0 && used+rowBytes > d.resultBudget {
				return names, rows, errBudgetExceeded
			}
		}
		used += rowBytes
		rows = append(rows, row)
	}
}

// showRows of a result, each value as [show] shows it.
func showRows(rows [][]stmt.Value) string {
	var b strings.Builder
	for _, row := range rows {
		for _, v := range row {
			b.WriteString(show(v) + "; ")
		}
		b.WriteString("\n")
	}
	return b.String()
}

// intColumns of a table: an INT column for each of names, with the primary key at key, and NOT NULL.
func intColumns(names []string, key int) []stmt.Column {
	var columns []stmt.Column
	for i, n := range names {
		columns = append(columns, stmt.Column{Name: stmt.Name{Value: n}, Type: stmt.TypeInt, PrimaryKey: i == key, NotNull: i != key})
	}
	return columns
}

// quoted names, each in double quotes.
func quoted(names []string) []string {
	var q []string
	for _, n := range names {
		q = append(q, quote(n))
	}
	return q
}

// parameterArgs binds each parameter of the insert s of src to an integer at or near the limits of
// 64 bits, which the length of the text and the number of the parameter pick, and the arguments
// differ from each other, so that a value that goes to the wrong column is seen.
func parameterArgs(src string, s *stmt.Insert) []int64 {
	limits := []int64{math.MinInt64, -1, 0, 1, math.MaxInt64}
	var args []int64
	for i := range s.Parameters() {
		v := limits[(len(src)+i)%5]
		if i >= 5 {
			v = int64(i) * 1000
		}
		args = append(args, v)
	}
	return args
}

// checkPositions of the statement s in src: its span, against the tail that SQLite gives, and the raw
// text of its names at their offsets, and the span of each value of an insert.
func checkPositions(t testing.TB, src string, s stmt.Statement) {
	t.Helper()
	b := s.Bounds()
	if b.Start < 0 || b.Start >= b.End || b.End > len(src) || !onlySpace(src[:b.Start]) || !onlySpace(src[b.End:]) {
		t.Fatalf("%q: span %v", src, b)
	}
	// SQLite's tail is after the statement's semicolon, or at the end of the text if it has none. A
	// statement with an error of its columns, or of its rows, stops SQLite's parse before its end.
	ct, table := s.(*stmt.CreateTable)
	insert, rows := s.(*stmt.Insert)
	add, column := s.(*stmt.AddColumn)
	if (!table || ct.ColumnsError() == nil) && (!rows || insert.RowsError() == nil) && (!column || add.TextError() == nil) {
		tail := oracle.Judge(src).Tail
		if src[b.End-1] == ';' && tail != b.End || src[b.End-1] != ';' && tail != len(src) {
			t.Fatalf("%q: span %v, SQLite's tail %v", src, b, tail)
		}
	}
	var names []stmt.Name
	switch s := s.(type) {
	case *stmt.CreateTable:
		names = []stmt.Name{s.Table}
		if len(s.Columns) == 0 {
			t.Fatalf("%q: no column", src)
		}
		keys, parameters := 0, 0
		for _, c := range s.Columns {
			names = append(names, c.Name)
			if c.PrimaryKey {
				keys++
			}
			checkDefault(t, src, b, c)
			parameters += c.Default.Parameters
		}
		if s.PrimaryKey == nil && keys != 1 || s.PrimaryKey != nil && s.ColumnsError() == nil && keys != len(s.PrimaryKey) {
			t.Fatalf("%q: %v primary keys", src, keys)
		}
		names = append(names, s.PrimaryKey...)
		names = append(names, checkForeignKeys(t, src, s.ForeignKeys)...)
		is.Equal(t, parameters, s.Parameters(), src)
	case *stmt.Insert:
		names = append([]stmt.Name{s.Table}, s.Columns...)
		if s.Columns != nil && len(s.Columns) == 0 || (len(s.Values) == 0) != (s.Select != nil) {
			t.Fatalf("%q: %v columns and %v values", src, len(s.Columns), len(s.Values))
		}
		checkOnce(t, src, s.Columns)
		parameters := 0
		end := b.Start
		if s.Select != nil {
			parameters, end = s.Select.Parameters(), s.Select.Span.End
		}
		for _, row := range s.Rows() {
			if len(row) == 0 {
				t.Fatalf("%q: a row of no values", src)
			}
			for _, v := range row {
				names = append(names, checkTerm(t, src, b, &end, &parameters, v, nil)...)
			}
		}
		names = append(names, checkConflict(t, src, b, &end, &parameters, s.Conflict)...)
		names = append(names, checkReturning(t, src, b, end, &parameters, s.Returning)...)
		is.Equal(t, parameters, s.Parameters(), src)
	case *stmt.Select:
		parameters := 0
		names = checkSelectPositions(t, src, b, s, &parameters, &subqueryState{all: s.Subqueries}, false)
	case *stmt.Update:
		names = []stmt.Name{s.Table}
		if len(s.Set) == 0 {
			t.Fatalf("%q: no assignment", src)
		}
		// Each assignment comes after the table and the assignment before it, its column first, and a ?
		// has the number after that of the ? before it, also in the conditions after them.
		var columns []stmt.Name
		parameters := 0
		end := s.Table.Offset + len(s.Table.Raw)
		subs := &subqueryState{all: s.Subqueries}
		for _, a := range s.Set {
			if a.Column.Offset < end {
				t.Fatalf("%q: assignment of %q at %v", src, a.Column.Raw, a.Column.Offset)
			}
			end = a.Column.Offset + len(a.Column.Raw)
			columns = append(columns, a.Column)
			names = append(names, checkTerm(t, src, b, &end, &parameters, a.Value, subs)...)
		}
		checkOnce(t, src, columns)
		names = append(names, columns...)
		names = append(names, checkConditions(t, src, b, end, &parameters, s.Where, subs)...)
		subs.done(t, src)
		names = append(names, checkReturning(t, src, b, conditionsEnd(end, s.Where), &parameters, s.Returning)...)
		is.Equal(t, parameters, s.Parameters(), src)
	case *stmt.Delete:
		parameters := 0
		end := s.Table.Offset + len(s.Table.Raw)
		subs := &subqueryState{all: s.Subqueries}
		names = append([]stmt.Name{s.Table}, checkConditions(t, src, b, end, &parameters, s.Where, subs)...)
		subs.done(t, src)
		names = append(names, checkReturning(t, src, b, conditionsEnd(end, s.Where), &parameters, s.Returning)...)
		is.Equal(t, parameters, s.Parameters(), src)
	case *stmt.DropTable:
		names = []stmt.Name{s.Table}
	case *stmt.CreateIndex:
		// The name of the index comes before the table, and the table before the columns, each after
		// the one before it.
		names = []stmt.Name{s.Index, s.Table}
		if len(s.Columns) == 0 || len(s.Columns) > 2000 {
			t.Fatalf("%q: %v columns", src, len(s.Columns))
		}
		var columns []stmt.Name
		for _, c := range s.Columns {
			columns = append(columns, c.Name)
		}
		checkOnce(t, src, columns)
		names = append(names, columns...)
		for i := 1; i < len(names); i++ {
			if names[i].Offset < names[i-1].Offset+len(names[i-1].Raw) {
				t.Fatalf("%q: name %q at %v", src, names[i].Raw, names[i].Offset)
			}
		}
	case *stmt.DropIndex:
		names = []stmt.Name{s.Index}
	case *stmt.AddColumn:
		names = []stmt.Name{s.Table, s.Column.Name}
		if s.Column.Name.Offset < s.Table.Offset+len(s.Table.Raw) {
			t.Fatalf("%q: column %q at %v", src, s.Column.Name.Raw, s.Column.Name.Offset)
		}
		checkDefault(t, src, b, s.Column)
		names = append(names, checkForeignKeys(t, src, s.ForeignKeys)...)
	case *stmt.DropColumn:
		names = []stmt.Name{s.Table, s.Column}
		if s.Column.Offset < s.Table.Offset+len(s.Table.Raw) {
			t.Fatalf("%q: column %q at %v", src, s.Column.Raw, s.Column.Offset)
		}
	case *stmt.RenameColumn:
		names = []stmt.Name{s.Table, s.Column, s.New}
	case *stmt.RenameTable:
		names = []stmt.Name{s.Table, s.New}
	}
	for _, n := range names {
		if n.Offset < b.Start || n.Offset+len(n.Raw) > b.End || src[n.Offset:n.Offset+len(n.Raw)] != n.Raw {
			t.Fatalf("%q: name %q at %v", src, n.Raw, n.Offset)
		}
	}
}

// checkSelectPositions of the select s of src in the bounds b, after as many parameters, whose
// subqueries are those of subs, or of a subquery, without subqueries of its own, for a nil subs, the
// subquery of EXISTS if exists, or of IN if its Set says so: its select list comes first, with the subqueries of its EXISTS, its
// conditions after its table, the columns of ORDER BY after them, each after the one before it, and
// the LIMIT after them, with a ? numbered after those of the conditions and of their subqueries. A
// subquery has one column, but that of EXISTS, which has any select list. It moves parameters past
// those of s, and gives the names of s, those of its subqueries among them.
func checkSelectPositions(t testing.TB, src string, b stmt.Span, s *stmt.Select, parameters *int, subs *subqueryState, exists bool) []stmt.Name {
	t.Helper()
	start := *parameters
	names := slices.Clone(s.Columns)
	if s.HasTable() {
		names = append([]stmt.Name{s.Table}, names...)
	} else if subs == nil || s.Where != nil || s.OrderBy != nil || s.Limited() {
		t.Fatalf("%q: a select without FROM with a clause, or as a subquery", src)
	}
	if s.Columns != nil && len(s.Columns) == 0 {
		t.Fatalf("%q: an empty list of columns", src)
	}
	if s.Set && subs != nil {
		t.Fatalf("%q: a statement that is the subquery of IN", src)
	}
	if subs == nil && (!exists && !s.Set && (len(s.Columns) > 1 || s.Results != nil && (len(s.Results) != 1 || !s.HasAggregate() && s.GroupBy == nil)) || s.Subqueries != nil) {
		t.Fatalf("%q: a subquery of %v columns, %v result columns, and %v subqueries", src, len(s.Columns), len(s.Results), len(s.Subqueries))
	}
	if s.Distinct && (s.DistinctAt < b.Start || !strings.EqualFold(src[s.DistinctAt:s.DistinctAt+len("distinct")], "distinct")) {
		t.Fatalf("%q: DISTINCT at %v", src, s.DistinctAt)
	}
	names = append(names, checkResultPositions(t, src, b, s, parameters, subs)...)
	if s.Alias.Raw != "" {
		names = append(names, s.Alias)
	}
	for _, j := range s.Joins {
		names = append(names, j.Table)
		if j.Alias.Raw != "" {
			names = append(names, j.Alias)
		}
		names = append(names, checkConditions(t, src, b, j.Table.Offset+len(j.Table.Raw), parameters, j.On, subs)...)
	}
	names = append(names, checkConditions(t, src, b, s.Table.Offset+len(s.Table.Raw), parameters, s.Where, subs)...)
	end := conditionsEnd(s.Table.Offset+len(s.Table.Raw), s.Where)
	for _, key := range s.GroupBy {
		if key.Kind == stmt.ExprValue || slices.ContainsFunc(s.Results, func(r stmt.ResultColumn) bool {
			return r.Column.Offset == key.Span.Start || r.Value.Expression.Span == key.Span
		}) {
			// A position holds the result column that it stands for, or no result column.
			continue
		}
		names = append(names, checkExpression(t, src, b, &end, parameters, key)...)
	}
	for _, e := range s.Having {
		names = append(names, checkHaving(t, src, b, &end, parameters, e, subs)...)
	}
	if subs != nil {
		subs.done(t, src)
	}
	if s.OrderBy != nil && len(s.OrderBy) == 0 {
		t.Fatalf("%q: an empty ORDER BY", src)
	}
	var columns []stmt.Name
	for _, c := range s.OrderBy {
		if c.Expression.Present() {
			names = append(names, checkExpression(t, src, b, &end, parameters, c.Expression)...)
			continue
		}
		if at := c.Name.Offset; at >= end && src[at] >= '0' && src[at] <= '9' {
			digits := src[at:]
			if i := strings.IndexFunc(digits, func(r rune) bool { return r < '0' || r > '9' }); i >= 0 {
				digits = digits[:i]
			}
			p, err := strconv.Atoi(digits)
			is.NotError(t, err, src)
			want := stmt.OrderColumn{Name: c.Name, Descending: c.Descending, Group: c.Group}
			star := slices.IndexFunc(s.Results, func(r stmt.ResultColumn) bool { return r.Star })
			switch {
			case p == 0 || negated(src[:at]):
				want.Position = -1
			case p > max(len(s.Columns), len(s.Results)) || star >= 0 && star < p:
				want.Position = p
			case s.Columns != nil:
				is.Equal(t, s.Columns[p-1].Fold(), c.Name.Fold(), src)
			default:
				want.Result = p
			}
			is.Equal(t, fmt.Sprint(want), fmt.Sprint(c), src)
			end = at + len(digits)
			continue
		}
		if c.Name.Offset < end {
			t.Fatalf("%q: ORDER BY %q at %v", src, c.Name.Raw, c.Name.Offset)
		}
		end = c.Name.Offset + len(c.Name.Raw)
		if c.Result < 0 || c.Result > len(s.Results) {
			t.Fatalf("%q: ORDER BY %q has Result %v for %v result columns", src, c.Name.Raw, c.Result, len(s.Results))
		}
		want := 0
		for i, r := range s.Results {
			if r.Alias.Raw != "" && r.Alias.Fold() == c.Name.Fold() {
				want = i + 1
				break
			}
		}
		if c.Result != want {
			t.Fatalf("%q: ORDER BY %q has Result %v, want %v", src, c.Name.Raw, c.Result, want)
		}
		if c.Result > 0 {
			if s.Results[c.Result-1].Star {
				t.Fatalf("%q: ORDER BY %q points to *", src, c.Name.Raw)
			}
		}
		columns = append(columns, c.Name)
	}
	checkOnce(t, src, columns)
	names = append(names, columns...)
	if s.Limited() {
		checkTerm(t, src, b, &end, parameters, s.Limit, nil)
		if v, ok := s.Limit.Value.(stmt.Integer); s.Limit.Parameter == 0 && (!ok || v < 0) {
			t.Fatalf("%q: LIMIT %v", src, s.Limit.Value)
		}
	} else if fmt.Sprintf("%#v", s.Limit) != fmt.Sprintf("%#v", stmt.Term{}) {
		t.Fatalf("%q: no LIMIT, and the term %+v", src, s.Limit)
	}
	is.Equal(t, *parameters-start, s.Parameters(), src)
	return names
}

// checkResultPositions of the select list of the select s of src in the bounds b, after as many
// parameters: a select of Results has no Columns, and has a result column other than a column alone
// without an alias. Each result column comes after the one before it and before the table, a column,
// a value, or *, and its alias after it. A value has its ? numbered before those of the conditions,
// and an unaliased value has the text of its span, without the spaces at its end, as its Text, and no
// other result column has one. EXISTS takes the next subquery of subs, and a subquery, which has a nil
// subs, has an alias only for an aggregate, but for that of IN. It moves parameters past those of the
// select list, and gives the names of the columns, of the aliases, and of the subqueries of EXISTS.
func checkResultPositions(t testing.TB, src string, b stmt.Span, s *stmt.Select, parameters *int, subs *subqueryState) []stmt.Name {
	t.Helper()
	if s.Results == nil {
		return nil
	}
	end := b.Start
	names := checkResultList(t, src, b, &end, parameters, s.Columns, s.Results, subs, s.GroupBy == nil && s.Having == nil)
	if subs == nil && !s.Set && !s.HasAggregate() && s.GroupBy == nil {
		for _, r := range s.Results {
			if r.Alias.Raw != "" {
				t.Fatalf("%q: the alias %q at %v", src, r.Alias.Raw, r.Alias.Offset)
			}
		}
	}
	if s.HasTable() && end > s.Table.Offset {
		t.Fatalf("%q: the select list ends at %v, after the table at %v", src, end, s.Table.Offset)
	}
	return names
}

// checkResultList of the result columns results of a select list or a RETURNING of src in the bounds b,
// after end and after as many parameters, beside its columns: what [checkResultPositions] says of each,
// and with other that there is a result column other than a column alone. It moves end and parameters
// past the list, and gives the names of the columns, of the aliases, and of the subqueries of EXISTS.
func checkResultList(t testing.TB, src string, b stmt.Span, end, parameters *int, columns []stmt.Name, results []stmt.ResultColumn, subs *subqueryState, other bool) []stmt.Name {
	t.Helper()
	if columns != nil || len(results) == 0 {
		t.Fatalf("%q: %v columns and %v result columns", src, len(columns), len(results))
	}
	plain := true
	for _, r := range results {
		plain = plain && r.Column.Raw != "" && r.Alias.Raw == ""
	}
	if plain && other {
		t.Fatalf("%q: a list of columns alone in Results", src)
	}
	var names []stmt.Name
	for _, r := range results {
		kinds := 0
		if r.Star {
			kinds++
		}
		if r.Column.Raw != "" {
			kinds++
			if r.Column.Offset < *end {
				t.Fatalf("%q: the result column %q at %v", src, r.Column.Raw, r.Column.Offset)
			}
			*end = r.Column.Offset + len(r.Column.Raw)
			names = append(names, r.Column)
		}
		if r.Value.Span != (stmt.Span{}) {
			kinds++
			if r.Value.Subquery > 0 {
				t.Fatalf("%q: a subquery in the select list", src)
			}
			if e := r.Value.Expression; e.Kind == stmt.ExprExists {
				if r.Value.Span != e.Span || r.Value.Value != nil || r.Value.Parameter != 0 || e.Operands != nil || e.Operator != 0 {
					t.Fatalf("%q: EXISTS at %v in the term at %v", src, e.Span, r.Value.Span)
				}
				names = append(names, checkExists(t, src, b, end, parameters, e.Span, e.Subquery, subs)...)
			} else if e.Kind == stmt.ExprSubquery {
				if r.Value.Span != e.Span || r.Value.Value != nil || r.Value.Parameter != 0 || e.Operands != nil || e.Operator != 0 {
					t.Fatalf("%q: the scalar subquery at %v in the term at %v", src, e.Span, r.Value.Span)
				}
				names = append(names, checkTerm(t, src, b, end, parameters, stmt.Term{Subquery: e.Subquery, Span: e.Span}, subs)...)
			} else {
				names = append(names, checkTerm(t, src, b, end, parameters, r.Value, nil)...)
			}
			if text := strings.TrimRight(src[r.Value.Span.Start:nextToken(src, r.Value.Span.End)], " \t\n\v\f\r"); r.Alias.Raw == "" && r.Text != text {
				t.Fatalf("%q: the text %q of the value at %v, want %q", src, r.Text, r.Value.Span, text)
			}
		}
		if kinds != 1 || r.Text != "" && (r.Value.Span == (stmt.Span{}) || r.Alias.Raw != "") {
			t.Fatalf("%q: the result column %+v", src, r)
		}
		if r.Alias.Raw != "" {
			if r.Star || r.Alias.Offset < *end || r.Alias.Value == "" {
				t.Fatalf("%q: the alias %q at %v", src, r.Alias.Raw, r.Alias.Offset)
			}
			*end = r.Alias.Offset + len(r.Alias.Raw)
			names = append(names, r.Alias)
		}
	}
	return names
}

// nextToken in src at or after the offset at: the offset of the first token that is neither a space nor
// a comment, or the length of src.
func nextToken(src string, at int) int {
	for at < len(src) {
		kind, n := token.Next(src[at:])
		if n == 0 || kind != token.Space && kind != token.Comment {
			return at
		}
		at += n
	}
	return at
}

// negated reports whether text ends in a minus, before any spaces and comments.
func negated(text string) bool {
	tokens := slices.DeleteFunc(token.Tokens(text), func(tk token.Token) bool { return tk.Kind == token.Space || tk.Kind == token.Comment })
	return len(tokens) > 0 && tokens[len(tokens)-1].Kind == token.Minus
}

// subqueryState of the subqueries of a statement in [checkPositions]: all of them, and how many of
// them the terms before have named.
type subqueryState struct {
	all  []stmt.Select
	used int
}

// done requires that the terms of the statement named every subquery of it.
func (s *subqueryState) done(t testing.TB, src string) {
	t.Helper()
	if s.used != len(s.all) {
		t.Fatalf("%q: %v subqueries, of which the conditions name %v", src, len(s.all), s.used)
	}
	if s.all != nil && len(s.all) == 0 {
		t.Fatalf("%q: an empty list of subqueries", src)
	}
}

// conditionsEnd gives the end of the conditions where, which come after end, or end if there are
// none.
func conditionsEnd(end int, where []stmt.Condition) int {
	for _, c := range leaves(where) {
		end = max(end, c.Column.Offset+len(c.Column.Raw), c.Expression.Span.End, c.Tested.Span.End, c.Value.Span.End)
		for _, v := range c.List {
			end = max(end, v.Span.End)
		}
	}
	return end
}

// checkReturning of the RETURNING clause r of a statement of src in the bounds b, after the end of
// what comes before it and after as many parameters: a statement without RETURNING has the zero
// Returning. The span of a clause starts at the keyword RETURNING, after end, and ends with its last
// result column, or with its * for a clause of * alone, after which only a semicolon of the statement
// may come. Its columns come after the keyword, each after the one before it, and there is one at least
// if Columns is not nil. Its result columns are as [checkResultList] says. It moves
// parameters past those of r, and gives the names of the columns and of the aliases.
func checkReturning(t testing.TB, src string, b stmt.Span, end int, parameters *int, r stmt.Returning) []stmt.Name {
	t.Helper()
	if !r.Present() {
		if r.Columns != nil || r.Results != nil || r.Qualified {
			t.Fatalf("%q: no RETURNING, and %+v", src, r)
		}
		return nil
	}
	sp := r.Span
	if sp.Start < end || sp.End > b.End || sp.Start+len("returning") > sp.End || !strings.EqualFold(src[sp.Start:sp.Start+len("returning")], "returning") {
		t.Fatalf("%q: RETURNING at %v, after %v", src, sp, end)
	}
	if !onlySpace(src[sp.End:b.End]) {
		t.Fatalf("%q: RETURNING at %v, before %q", src, sp, src[sp.End:b.End])
	}
	end = sp.Start + len("returning")
	var names []stmt.Name
	switch {
	case r.Results != nil:
		names = checkResultList(t, src, b, &end, parameters, r.Columns, r.Results, &subqueryState{}, true)
		if len(r.Results) == 1 && r.Results[0].Star {
			t.Fatalf("%q: RETURNING * in Results", src)
		}
		if last := r.Results[len(r.Results)-1]; last.Star {
			if !strings.HasSuffix(src[:sp.End], "*") || sp.End < end {
				t.Fatalf("%q: RETURNING at %v, without its last *", src, sp)
			}
			return names
		}
	case r.Columns == nil:
		if src[sp.End-1] != '*' || !onlySpace(src[end:sp.End-1]) {
			t.Fatalf("%q: RETURNING * at %v", src, sp)
		}
		return nil
	case len(r.Columns) == 0:
		t.Fatalf("%q: RETURNING of no column", src)
	default:
		for _, c := range r.Columns {
			if c.Offset < end {
				t.Fatalf("%q: RETURNING %q at %v", src, c.Raw, c.Offset)
			}
			end = c.Offset + len(c.Raw)
		}
		names = r.Columns
	}
	if end != sp.End {
		t.Fatalf("%q: RETURNING at %v, its last column ends at %v", src, sp, end)
	}
	return names
}

// checkConflict of the ON CONFLICT clause c of an insert of src in the bounds b, after the end of
// what comes before it and after as many parameters: an insert without the clause has the zero
// Conflict. The span of a clause starts at the keyword ON, after end, and holds its target, one or
// more columns, each after the one before it, and its action. That of DO NOTHING has no assignment
// and no condition and ends at NOTHING; that of DO UPDATE has its assignments after the target, as
// those of an update are, none to a column of the target, and its conditions after them, without a
// subquery, and ends where the last of them ends. A ? has the number after that of the ? before it.
// It moves end and parameters past c, and gives the names of c.
func checkConflict(t testing.TB, src string, b stmt.Span, end, parameters *int, c stmt.Conflict) []stmt.Name {
	t.Helper()
	if !c.Present() {
		if c.Target != nil || c.Action != 0 || c.Set != nil || c.Where != nil {
			t.Fatalf("%q: no ON CONFLICT, and the clause %+v", src, c)
		}
		return nil
	}
	sp := c.Span
	if sp.Start < *end || sp.End > b.End || sp.Start+len("on") > sp.End || !strings.EqualFold(src[sp.Start:sp.Start+len("on")], "on") {
		t.Fatalf("%q: ON CONFLICT at %v, after %v", src, sp, *end)
	}
	if len(c.Target) == 0 && c.Action != stmt.DoNothing {
		t.Fatalf("%q: %v without a target", src, c.Action)
	}
	checkOnce(t, src, c.Target)
	names := slices.Clone(c.Target)
	at := sp.Start + len("on")
	target := map[string]bool{}
	for _, n := range c.Target {
		if n.Offset < at {
			t.Fatalf("%q: the target %q at %v", src, n.Raw, n.Offset)
		}
		at = n.Offset + len(n.Raw)
		target[n.Fold()] = true
	}
	switch c.Action {
	case stmt.DoNothing:
		var words []string
		for _, tk := range token.Tokens(src[at:sp.End]) {
			if tk.Kind != token.Space && tk.Kind != token.Comment {
				words = append(words, strings.ToLower(tk.Text(src[at:sp.End])))
			}
		}
		want := "[) do nothing]"
		if c.Target == nil {
			want = "[conflict do nothing]"
		}
		if c.Set != nil || c.Where != nil || fmt.Sprint(words) != want {
			t.Fatalf("%q: DO NOTHING at %v, with %v after the target", src, sp, words)
		}
	case stmt.DoUpdate:
		if len(c.Set) == 0 {
			t.Fatalf("%q: DO UPDATE without an assignment", src)
		}
		var columns []stmt.Name
		for _, a := range c.Set {
			if a.Column.Offset < at || target[a.Column.Fold()] {
				t.Fatalf("%q: the assignment of %q at %v", src, a.Column.Raw, a.Column.Offset)
			}
			at = a.Column.Offset + len(a.Column.Raw)
			columns = append(columns, a.Column)
			names = append(names, checkTerm(t, src, b, &at, parameters, a.Value, nil)...)
		}
		checkOnce(t, src, columns)
		names = append(names, columns...)
		names = append(names, checkConditions(t, src, b, at, parameters, c.Where, nil)...)
		// After the last name or value come only the closing parentheses of an expression that a
		// condition tests and the words of a test for NULL.
		last := conditionsEnd(at, c.Where)
		if last > sp.End {
			t.Fatalf("%q: DO UPDATE at %v, which ends at %v", src, sp, last)
		}
		for _, tk := range token.Tokens(src[last:sp.End]) {
			switch text := strings.ToLower(tk.Text(src[last:sp.End])); {
			case tk.Kind == token.Space, tk.Kind == token.Comment, text == ")", text == "is", text == "not", text == "null":
			default:
				t.Fatalf("%q: DO UPDATE at %v, with %q after its last value", src, sp, text)
			}
		}
	default:
		t.Fatalf("%q: the action %v", src, c.Action)
	}
	*end = sp.End
	return names
}

// checkOnce that no two of names are one name, as [stmt.Name.Fold] compares them.
func checkOnce(t testing.TB, src string, names []stmt.Name) {
	t.Helper()
	seen := map[string]bool{}
	for _, c := range names {
		if seen[c.Fold()] {
			t.Fatalf("%q: the column %q twice", src, c.Raw)
		}
		seen[c.Fold()] = true
	}
}

// checkTerm v of a statement of src in the bounds b, after the end of what comes before it and after
// as many parameters, where the statement has the subqueries of subs, or none for a nil subs: its
// span is after end and in b, and it is either a ? with the number after parameters, a literal, or
// the next subquery of subs, whose select is inside its parentheses with only spaces and comments
// around it, and whose positions [checkSelectPositions] checks. It moves end and parameters past v,
// and gives the names of its subquery.
func checkTerm(t testing.TB, src string, b stmt.Span, end, parameters *int, v stmt.Term, subs *subqueryState) []stmt.Name {
	t.Helper()
	if v.Span.Start < *end || v.Span.End > b.End || v.Span.Start >= v.Span.End {
		t.Fatalf("%q: value %v at %v", src, v.Value, v.Span)
	}
	*end = v.Span.End
	if v.Subquery > 0 {
		if subs == nil || v.Value != nil || v.Parameter != 0 || v.Subquery != subs.used+1 || v.Subquery > len(subs.all) {
			t.Fatalf("%q: the subquery %v with the value %v and the parameter %v at %v", src, v.Subquery, v.Value, v.Parameter, v.Span)
		}
		subs.used++
		q := &subs.all[v.Subquery-1]
		sp := q.Span
		if src[v.Span.Start] != '(' || src[v.Span.End-1] != ')' || sp.Start <= v.Span.Start || sp.End >= v.Span.End ||
			!onlySpace(src[v.Span.Start+1:sp.Start]) || !onlySpace(src[sp.End:v.Span.End-1]) || !strings.EqualFold(src[sp.Start:sp.Start+len("select")], "select") {
			t.Fatalf("%q: the subquery at %v, its select at %v", src, v.Span, sp)
		}
		return checkSelectPositions(t, src, sp, q, parameters, nil, false)
	}
	if v.Expression.Present() {
		if v.Value != nil || v.Parameter != 0 {
			t.Fatalf("%q: the expression at %v with the value %v and the parameter %v", src, v.Span, v.Value, v.Parameter)
		}
		e := v.Expression
		if !operatorsOnly(src[v.Span.Start:e.Span.Start], "") || !operatorsOnly(src[e.Span.End:v.Span.End], "") {
			t.Fatalf("%q: the expression at %v in the term at %v", src, e.Span, v.Span)
		}
		*end = v.Span.Start
		names := checkExpression(t, src, v.Span, end, parameters, e)
		*end = v.Span.End
		return names
	}
	// The value of a literal at its span is checked against SQLite in checkMeaning.
	if v.Parameter > 0 {
		*parameters++
		if v.Parameter != *parameters || v.Value != nil || src[v.Span.Start:v.Span.End] != "?" {
			t.Fatalf("%q: parameter %v with the value %v at %v", src, v.Parameter, v.Value, v.Span)
		}
	}
	if v.Parameter == 0 && v.Value == nil {
		t.Fatalf("%q: no value and no parameter", src)
	}
	return nil
}

// checkSet of the term v, the subquery of IN, as [checkTerm] checks another subquery.
func checkSet(t testing.TB, src string, b stmt.Span, end, parameters *int, v stmt.Term, subs *subqueryState) []stmt.Name {
	t.Helper()
	if subs == nil || v.Subquery > len(subs.all) || !subs.all[v.Subquery-1].Set {
		t.Fatalf("%q: IN of the subquery %v, which is not one of IN", src, v.Subquery)
	}
	return checkTerm(t, src, b, end, parameters, v, subs)
}

// checkHaving of the condition e of a HAVING, as [checkExpression] checks an expression, with the
// subqueries of IN in it, which are the next ones of subs.
func checkHaving(t testing.TB, src string, b stmt.Span, end, parameters *int, e stmt.Expression, subs *subqueryState) []stmt.Name {
	t.Helper()
	var sets func(e stmt.Expression) bool
	sets = func(e stmt.Expression) bool { return e.Subquery > 0 || slices.ContainsFunc(e.Operands, sets) }
	if !sets(e) {
		return checkExpression(t, src, b, end, parameters, e)
	}
	if e.Span.Start < *end || e.Span.End > b.End || e.Value != nil || e.Parameter != 0 || e.Column != (stmt.Name{}) || e.Function != 0 {
		t.Fatalf("%q: the condition %+v after %v", src, e, *end)
	}
	var names []stmt.Name
	switch e.Kind {
	case stmt.ExprOr, stmt.ExprAnd:
		if len(e.Operands) < 2 {
			t.Fatalf("%q: %v of %v operands", src, e.Kind, len(e.Operands))
		}
		for _, o := range e.Operands {
			names = append(names, checkHaving(t, src, e.Span, end, parameters, o, subs)...)
		}
	case stmt.ExprIn:
		if len(e.Operands) != 1 || e.Operator != stmt.OpIn && e.Operator != stmt.OpNotIn || subs == nil || e.Subquery > len(subs.all) {
			t.Fatalf("%q: IN of the subquery %v of %v operands", src, e.Subquery, len(e.Operands))
		}
		x := e.Operands[0]
		if _, null := x.Value.(stmt.Null); null {
			*end = x.Span.End
		} else {
			names = checkExpression(t, src, e.Span, end, parameters, x)
		}
		q := subs.all[e.Subquery-1].Span
		open := strings.LastIndexByte(src[:q.Start], '(')
		for !onlySpace(src[open+1 : q.Start]) {
			open = strings.LastIndexByte(src[:open], '(')
		}
		names = append(names, checkSet(t, src, b, end, parameters, stmt.Term{Subquery: e.Subquery, Span: stmt.Span{Start: open, End: e.Span.End}}, subs)...)
	default:
		t.Fatalf("%q: a subquery in %v", src, e.Kind)
	}
	*end = e.Span.End
	return names
}

// checkExists of a statement of src in the bounds b, after the end of what comes before it and after
// as many parameters, at the span sp, of the subquery k of subs: EXISTS, a parenthesis, the select of
// the next subquery of subs, and a parenthesis, with only spaces and comments between them. It moves
// end and parameters past it, and gives the names of its subquery.
func checkExists(t testing.TB, src string, b stmt.Span, end, parameters *int, sp stmt.Span, k int, subs *subqueryState) []stmt.Name {
	t.Helper()
	if sp.Start < *end || sp.End > b.End || sp.Start+len("exists") > sp.End {
		t.Fatalf("%q: EXISTS at %v, after %v", src, sp, *end)
	}
	if subs == nil || k != subs.used+1 || k > len(subs.all) {
		t.Fatalf("%q: EXISTS of the subquery %v", src, k)
	}
	subs.used++
	q := &subs.all[k-1]
	open := sp.Start + len("exists")
	if !strings.EqualFold(src[sp.Start:open], "exists") || q.Span.Start <= open || q.Span.End >= sp.End ||
		!oneToken(src[open:q.Span.Start], token.LP) || !oneToken(src[q.Span.End:sp.End], token.RP) ||
		!strings.EqualFold(src[q.Span.Start:q.Span.Start+len("select")], "select") {
		t.Fatalf("%q: EXISTS at %v, its select at %v", src, sp, q.Span)
	}
	names := checkSelectPositions(t, src, q.Span, q, parameters, nil, true)
	*end = sp.End
	return names
}

// checkConditions of a WHERE of a statement of src in the bounds b, after the end of what comes
// before them and after as many parameters, with the subqueries of subs, or none for a nil subs: each
// condition comes after the one before it, its column first, or its value first if it says
// ValueFirst, which only a comparison says, and a ? has the number after that of the ? before it,
// also in a subquery. It gives the names of their columns, and those of their subqueries.
func checkConditions(t testing.TB, src string, b stmt.Span, end int, parameters *int, where []stmt.Condition, subs *subqueryState) []stmt.Name {
	t.Helper()
	if where != nil && len(where) == 0 {
		t.Fatalf("%q: an empty list of conditions", src)
	}
	var names []stmt.Name
	column := func(c stmt.Condition) {
		if c.TestsValue() {
			// A test for NULL tests no literal and no expression but -> and ->>.
			isNull := c.Operator == stmt.OpIsNull || c.Operator == stmt.OpIsNotNull
			if e := c.Tested.Expression; e.HasColumn() || e.HasAggregate() || isNull && (e.Present() && !e.Function.ReadsJSON() || c.Tested.Value != nil) {
				t.Fatalf("%q: the condition on the value %+v, %v", src, c.Tested, c.Operator)
			}
			names = append(names, checkTerm(t, src, b, &end, parameters, c.Tested, subs)...)
			return
		}
		if c.Expression.Present() {
			// A test for NULL tests a column, excluded.c in DO UPDATE, a misused aggregate, or -> or ->>.
			isNull := c.Operator == stmt.OpIsNull || c.Operator == stmt.OpIsNotNull
			if c.Column != (stmt.Name{}) || isNull && c.Expression.Kind != stmt.ExprExcluded && c.Expression.Kind != stmt.ExprAggregate && !c.Expression.Function.ReadsJSON() ||
				!c.Expression.HasColumn() && !c.Expression.HasAggregate() {
				t.Fatalf("%q: the condition on %q and the expression at %v, %v", src, c.Column.Raw, c.Expression.Span, c.Operator)
			}
			names = append(names, checkExpression(t, src, b, &end, parameters, c.Expression)...)
			return
		}
		names = append(names, c.Column)
		if c.Column.Offset < end {
			t.Fatalf("%q: condition on %q at %v", src, c.Column.Raw, c.Column.Offset)
		}
		end = c.Column.Offset + len(c.Column.Raw)
	}
	for _, c := range where {
		if c.Operator == stmt.OpOr {
			// The sides come in the order of the text, each after an OR.
			if len(c.Sides) < 2 || c.Column != (stmt.Name{}) || c.Expression.Present() || c.TestsValue() || c.Value.Span != (stmt.Span{}) || c.List != nil || c.ValueFirst {
				t.Fatalf("%q: OR with %+v", src, c)
			}
			for _, side := range c.Sides {
				if len(side) == 0 || len(side) == 1 && side[0].Operator == stmt.OpOr {
					t.Fatalf("%q: a side of OR of %v conditions", src, len(side))
				}
				names = append(names, checkConditions(t, src, b, end, parameters, side, subs)...)
				end = conditionsEnd(end, side)
			}
			continue
		}
		if c.Sides != nil {
			t.Fatalf("%q: %v with sides", src, c.Operator)
		}
		if c.Operator == stmt.OpExists {
			v := c.Value
			if c.Column != (stmt.Name{}) || c.Expression.Present() || c.ValueFirst || v.Value != nil || v.Parameter != 0 || v.Expression.Present() {
				t.Fatalf("%q: EXISTS with %+v", src, c)
			}
			names = append(names, checkExists(t, src, b, &end, parameters, v.Span, v.Subquery, subs)...)
			continue
		}
		// A condition tests one of a column, an expression with a column or an aggregate, and a value.
		if tested := []bool{c.Column != (stmt.Name{}), c.Expression.Present(), c.TestsValue()}; slices.Index(tested, true) < 0 ||
			slices.Contains(tested[slices.Index(tested, true)+1:], true) || c.TestsValue() && c.ValueFirst {
			t.Fatalf("%q: a condition that tests nothing, or more than one thing, or a value on the right: %+v", src, c)
		}
		if c.Operator != stmt.OpIn && c.Operator != stmt.OpNotIn && c.Operator != stmt.OpLike && c.Operator != stmt.OpNotLike && c.List != nil {
			t.Fatalf("%q: %v with the list %+v", src, c.Operator, c.List)
		}
		switch c.Operator {
		case stmt.OpIsNull, stmt.OpIsNotNull:
			column(c)
			if v := c.Value; v.Value != nil || v.Parameter != 0 || v.Span != (stmt.Span{}) || c.ValueFirst {
				t.Fatalf("%q: %v with the value %+v, value first %v", src, c.Operator, v, c.ValueFirst)
			}
			continue
		case stmt.OpIn, stmt.OpNotIn, stmt.OpLike, stmt.OpNotLike:
			// The tested side, then the elements of the list, each after the one before it, none a
			// subquery. That of LIKE holds the pattern, and the escape character if there is one.
			if v := c.Value; v.Subquery > 0 && c.List == nil && !c.ValueFirst {
				// IN of a subquery, after the tested side.
				column(c)
				names = append(names, checkSet(t, src, b, &end, parameters, v, subs)...)
				continue
			}
			if (c.Operator == stmt.OpLike || c.Operator == stmt.OpNotLike) && len(c.List) > 2 {
				t.Fatalf("%q: %v with %v operands after it", src, c.Operator, len(c.List))
			}
			if v := c.Value; v.Value != nil || v.Parameter != 0 || v.Subquery != 0 || v.Expression.Present() || v.Span != (stmt.Span{}) || c.ValueFirst || len(c.List) == 0 {
				t.Fatalf("%q: %v with the value %+v, value first %v, and %v elements", src, c.Operator, c.Value, c.ValueFirst, len(c.List))
			}
			column(c)
			for _, v := range c.List {
				if v.Subquery > 0 {
					t.Fatalf("%q: a subquery in the list of %v", src, c.Operator)
				}
				names = append(names, checkTerm(t, src, b, &end, parameters, v, nil)...)
			}
			continue
		case stmt.OpEqual, stmt.OpNotEqual, stmt.OpLess, stmt.OpLessOrEqual, stmt.OpGreater, stmt.OpGreaterOrEqual:
		default:
			t.Fatalf("%q: the operator %v", src, c.Operator)
		}
		if c.ValueFirst {
			names = append(names, checkTerm(t, src, b, &end, parameters, c.Value, subs)...)
			column(c)
			continue
		}
		column(c)
		names = append(names, checkTerm(t, src, b, &end, parameters, c.Value, subs)...)
	}
	return names
}

// checkDefault of the column c of a CREATE TABLE of src in the bounds b: it is a literal, an
// expression, not constant, or none, and only one of them, and has parameters only if it is not
// constant. Its span comes after the name of the column, in b. An expression is an operator or a
// call, as [checkExpression] checks it, inside the span, with only parentheses, spaces, and comments
// around it; it has no column and no parameter, at most [stmt.MaxDefaultNodes] nodes, is at most
// [stmt.MaxDefaultDepth] deep, and has the type of
// the column, as [stmt.TypeOf] gives it, and calls only functions that a DEFAULT takes, randomblob
// of an integer. A literal has the type of the column or is NULL.
func checkDefault(t testing.TB, src string, b stmt.Span, c stmt.Column) {
	t.Helper()
	d := c.Default
	set := 0
	for _, is := range []bool{d.Value != nil, d.Expression.Present(), d.NotConstant} {
		if is {
			set++
		}
	}
	if set > 1 || (set == 1) != d.Present() || set == 0 && d.Span != (stmt.Span{}) || !d.NotConstant && d.Parameters != 0 || d.Parameters < 0 {
		t.Fatalf("%q: the default %+v of %v", src, d, c.Name.Value)
	}
	if set == 0 {
		return
	}
	sp := d.Span
	if sp.Start < c.Name.Offset+len(c.Name.Raw) || sp.End > b.End || sp.Start >= sp.End {
		t.Fatalf("%q: the default of %v at %v", src, c.Name.Value, sp)
	}
	integers := c.Type == stmt.TypeInt || c.Type == stmt.TypeInteger
	switch v := d.Value.(type) {
	case stmt.Integer:
		is.True(t, integers, src)
	case stmt.Real:
		is.Equal(t, stmt.TypeReal, c.Type, src)
	case stmt.Text:
		is.Equal(t, stmt.TypeText, c.Type, src)
	case stmt.Blob:
		is.Equal(t, stmt.TypeBlob, c.Type, src)
	case stmt.Null, nil:
	default:
		t.Fatalf("%q: the default %T of %v", src, v, c.Name.Value)
	}
	e := d.Expression
	if !e.Present() {
		return
	}
	end, parameters := sp.Start, 0
	if names := checkExpression(t, src, sp, &end, &parameters, e); names != nil || parameters != 0 {
		t.Fatalf("%q: the default of %v has the columns %v and %v parameters", src, c.Name.Value, names, parameters)
	}
	if !operatorsOnly(src[sp.Start:e.Span.Start], "") || !operatorsOnly(src[e.Span.End:sp.End], "") {
		t.Fatalf("%q: the default of %v at %v, its expression at %v", src, c.Name.Value, sp, e.Span)
	}
	nodes := nodesOf(e)
	if len(nodes) > stmt.MaxDefaultNodes || depthOf(e) > stmt.MaxDefaultDepth || e.Kind == stmt.ExprValue {
		t.Fatalf("%q: the default of %v has %v nodes, is %v deep, and is of the kind %v", src, c.Name.Value, len(nodes), depthOf(e), e.Kind)
	}
	for _, n := range nodes {
		switch n.Kind {
		case stmt.ExprValue, stmt.ExprNegate, stmt.ExprAdd, stmt.ExprSubtract, stmt.ExprMultiply, stmt.ExprDivide, stmt.ExprConcat:
		case stmt.ExprCase, stmt.ExprMatch, stmt.ExprAnd, stmt.ExprCompare, stmt.ExprIsNull, stmt.ExprIn:
		case stmt.ExprCall:
			if !n.Function.InDefault() {
				t.Fatalf("%q: the default of %v calls %v", src, c.Name.Value, n.Function)
			}
			if n.Function == stmt.FuncRandomblob {
				if of := stmt.TypeOf(n.Operands[0]); of != stmt.TypeInteger && (of != 0 || !n.Operands[0].Chooses()) {
					t.Fatalf("%q: the default of %v calls randomblob of the type %v", src, c.Name.Value, of)
				}
			}
		default:
			t.Fatalf("%q: the default of %v has a node of the kind %v", src, c.Name.Value, n.Kind)
		}
	}
	switch of := stmt.TypeOf(e); {
	case of == 0, integers != (of == stmt.TypeInteger), !integers && of != c.Type:
		t.Fatalf("%q: the default of the %v column %v is of the type %v", src, c.Type, c.Name.Value, of)
	}
}

// sameType reports whether the value v is of the type typ, as [stmt.TypeOf] gives the type of an
// expression: an integer for [stmt.TypeInteger], and else the value of the type.
func sameType(typ stmt.Type, v stmt.Value) bool {
	switch v.(type) {
	case stmt.Integer:
		return typ == stmt.TypeInteger
	case stmt.Real:
		return typ == stmt.TypeReal
	case stmt.Text:
		return typ == stmt.TypeText
	case stmt.Blob:
		return typ == stmt.TypeBlob
	}
	return false
}

// checkWindow checks a function over a window e, as [checkExpression] does: the text of its span is the
// call and the clauses of its window around its terms, with only spaces, comments, and parentheses
// between the tokens. It gives the names of its columns.
func checkWindow(t testing.TB, src string, end, parameters *int, e stmt.Expression) []stmt.Name {
	t.Helper()
	sp, w := e.Span, e.Window
	if e.Value != nil || e.Parameter != 0 || e.Column != (stmt.Name{}) || e.Function != 0 || w.Partitions > len(e.Operands) || len(e.OrderBy()) != len(e.Descending) {
		t.Fatalf("%q: the window function %+v", src, e)
	}
	// between gives the texts of the tokens of src from start to end.
	between := func(start, end int) string {
		var texts []string
		for _, tk := range token.Tokens(src[start:end]) {
			if tk.Kind != token.Space && tk.Kind != token.Comment {
				texts = append(texts, strings.ToLower(tk.Text(src[start:end])))
			}
		}
		return strings.Join(texts, " ")
	}
	if w.Function == stmt.WindowCount {
		if text := strings.Replace(between(sp.Start, sp.End), `"count"`, "count", 1); text != "count ( * ) over ( )" || e.Operands != nil {
			t.Fatalf("%q: the window function %q with %v terms", src, text, len(e.Operands))
		}
		*end = sp.End
		return nil
	}
	if w.Function != stmt.WindowRowNumber || len(e.Descending) == 0 {
		t.Fatalf("%q: the window function %+v", src, e)
	}
	var names []stmt.Name
	*end = sp.Start
	var before string
	for _, x := range e.Operands {
		before += " " + between(*end, x.Span.Start)
		names = append(names, checkExpression(t, src, sp, end, parameters, x)...)
		if !x.HasColumn() || x.Random() || x.HasAggregate() {
			t.Fatalf("%q: the term %+v of a window", src, x)
		}
		before += " ?"
	}
	before += " " + between(*end, sp.End)
	// Parentheses around an operator are in no span, so they are left out on both sides.
	want := "row_number over"
	for i := range e.Operands {
		switch {
		case i == w.Partitions && i > 0:
			want += " order by ?"
		case i == 0 && w.Partitions > 0:
			want += " partition by ?"
		case i == 0:
			want += " order by ?"
		default:
			want += " , ?"
		}
		if i >= w.Partitions && e.Descending[i-w.Partitions] {
			want += " desc"
		}
	}
	got := strings.Join(strings.Fields(strings.NewReplacer(" asc", "", "(", "", ")", "", `"row_number"`, "row_number").Replace(before)), " ")
	if got != want {
		t.Fatalf("%q: the window function %q, not %q", src, got, want)
	}
	*end = sp.End
	return names
}

// checkExpression e of a statement of src in the bounds b, after the end of what comes before it and
// after as many parameters: its span is after end and in b, its operands come in the order of the
// text inside its span, with only parentheses, spaces, and comments around them and its operator
// between them, a ? has the number after parameters, and a name has its raw text at its offset. It
// moves end and parameters past e, and gives the names of its columns.
func checkExpression(t testing.TB, src string, b stmt.Span, end, parameters *int, e stmt.Expression) []stmt.Name {
	t.Helper()
	sp := e.Span
	if sp.Start < *end || sp.End > b.End || sp.Start >= sp.End {
		t.Fatalf("%q: the expression %v at %v, after %v", src, e.Kind, sp, *end)
	}
	if e.Kind != stmt.ExprExcluded && e.Table != (stmt.Name{}) {
		t.Fatalf("%q: the expression %v with the table %+v", src, e.Kind, e.Table)
	}
	if e.Kind != stmt.ExprAggregate && (e.Aggregate != 0 || !e.Function.ReadsJSON() && e.Name != (stmt.Name{})) {
		t.Fatalf("%q: the expression %v with the aggregate %v %+v", src, e.Kind, e.Aggregate, e.Name)
	}
	if e.Kind != stmt.ExprWindow && e.Window != (stmt.Window{}) {
		t.Fatalf("%q: the expression %v with the window %+v", src, e.Kind, e.Window)
	}
	if e.Kind != stmt.ExprWindow && e.Kind != stmt.ExprAggregate && e.Descending != nil {
		t.Fatalf("%q: the expression %v with an order %v", src, e.Kind, e.Descending)
	}
	if e.Kind != stmt.ExprCompare && e.Kind != stmt.ExprIsNull && e.Kind != stmt.ExprIn && e.Kind != stmt.ExprLike && e.Operator != 0 || e.Subquery != 0 {
		t.Fatalf("%q: the expression %v with the operator %v and the subquery %v", src, e.Kind, e.Operator, e.Subquery)
	}
	// operand of a comparison or of a test for NULL: any expression but a condition, or NULL.
	operand := func(x stmt.Expression) []stmt.Name {
		switch x.Kind {
		case stmt.ExprCompare, stmt.ExprIsNull, stmt.ExprExists, stmt.ExprIn, stmt.ExprAnd, stmt.ExprLike, stmt.ExprSubquery:
			t.Fatalf("%q: the operand %v of %v", src, x.Kind, e.Kind)
		}
		if _, ok := x.Value.(stmt.Null); ok && x.Kind == stmt.ExprValue {
			if x.Span.Start < *end || x.Operands != nil || x.Parameter != 0 || x.Column != (stmt.Name{}) || x.Function != 0 ||
				!strings.EqualFold(src[x.Span.Start:x.Span.End], "null") {
				t.Fatalf("%q: NULL %+v", src, x)
			}
			*end = x.Span.End
			return nil
		}
		return checkExpression(t, src, sp, end, parameters, x)
	}
	var names []stmt.Name
	if e.Chooses() || e.Kind == stmt.ExprAnd {
		names = checkChoice(t, src, end, e, func(x stmt.Expression, condition bool) []stmt.Name {
			switch {
			case !condition:
				return operand(x)
			case x.Kind != stmt.ExprCompare && x.Kind != stmt.ExprIsNull && x.Kind != stmt.ExprIn && (x.Kind != stmt.ExprAnd || e.Kind == stmt.ExprAnd) &&
				(x.Kind != stmt.ExprLike && x.Kind != stmt.ExprOr || e.Kind != stmt.ExprAnd):
				// LIKE and OR are conditions of an AND of HAVING, and of no CASE.
				t.Fatalf("%q: the condition %v of %v", src, x.Kind, e.Kind)
			case x.Kind == stmt.ExprAnd && slices.ContainsFunc(x.Operands, func(o stmt.Expression) bool { return o.Kind == stmt.ExprLike || o.Kind == stmt.ExprOr }):
				t.Fatalf("%q: LIKE or OR in the AND of %v", src, e.Kind)
			}
			return checkExpression(t, src, sp, end, parameters, x)
		})
		*end = sp.End
		return names
	}
	switch e.Kind {
	case stmt.ExprCompare:
		if len(e.Operands) != 2 || e.Value != nil || e.Parameter != 0 || e.Column != (stmt.Name{}) || e.Function != 0 ||
			e.Operator < stmt.OpEqual || e.Operator > stmt.OpGreaterOrEqual {
			t.Fatalf("%q: the comparison %+v", src, e)
		}
		x, y := e.Operands[0], e.Operands[1]
		var between []string
		for _, tk := range token.Tokens(src[x.Span.End:y.Span.Start]) {
			if tk.Kind != token.Space && tk.Kind != token.Comment && tk.Kind != token.LP && tk.Kind != token.RP {
				between = append(between, tk.Text(src[x.Span.End:y.Span.Start]))
			}
		}
		ops := map[string]stmt.Operator{"=": stmt.OpEqual, "==": stmt.OpEqual, "!=": stmt.OpNotEqual, "<>": stmt.OpNotEqual,
			"<": stmt.OpLess, "<=": stmt.OpLessOrEqual, ">": stmt.OpGreater, ">=": stmt.OpGreaterOrEqual}
		if !operatorsOnly(src[sp.Start:x.Span.Start], "") || !operatorsOnly(src[y.Span.End:sp.End], "") || len(between) != 1 ||
			ops[between[0]] != e.Operator {
			t.Fatalf("%q: the comparison %v at %v of the operands at %v and %v", src, e.Operator, sp, x.Span, y.Span)
		}
		*end = sp.Start
		names = operand(x)
		names = append(names, operand(y)...)
	case stmt.ExprIsNull:
		if len(e.Operands) != 1 || e.Value != nil || e.Parameter != 0 || e.Column != (stmt.Name{}) || e.Function != 0 ||
			e.Operator != stmt.OpIsNull && e.Operator != stmt.OpIsNotNull {
			t.Fatalf("%q: the test for NULL %+v", src, e)
		}
		x := e.Operands[0]
		var words []string
		for _, tk := range token.Tokens(src[x.Span.End:sp.End]) {
			if tk.Kind != token.Space && tk.Kind != token.Comment && tk.Kind != token.LP && tk.Kind != token.RP {
				words = append(words, strings.ToLower(tk.Text(src[x.Span.End:sp.End])))
			}
		}
		want := "[is null]"
		if e.Operator == stmt.OpIsNotNull {
			want = "[is not null]"
		}
		if !operatorsOnly(src[sp.Start:x.Span.Start], "") || fmt.Sprint(words) != want {
			t.Fatalf("%q: %v at %v of the operand at %v", src, e.Operator, sp, x.Span)
		}
		*end = sp.Start
		names = operand(x)
	case stmt.ExprIn:
		if len(e.Operands) < 2 || e.Value != nil || e.Parameter != 0 || e.Column != (stmt.Name{}) || e.Function != 0 ||
			e.Operator != stmt.OpIn && e.Operator != stmt.OpNotIn {
			t.Fatalf("%q: IN %+v", src, e)
		}
		// The operand, IN or NOT IN, and the elements in parentheses, separated by commas.
		x := e.Operands[0]
		var words []string
		between := src[x.Span.End:e.Operands[1].Span.Start]
		for _, tk := range token.Tokens(between) {
			if tk.Kind != token.Space && tk.Kind != token.Comment && tk.Kind != token.LP && tk.Kind != token.RP {
				words = append(words, strings.ToLower(tk.Text(between)))
			}
		}
		want := "[in]"
		if e.Operator == stmt.OpNotIn {
			want = "[not in]"
		}
		if !operatorsOnly(src[sp.Start:x.Span.Start], "") || fmt.Sprint(words) != want || !strings.HasSuffix(strings.TrimRight(src[:sp.End], " \t\n"), ")") {
			t.Fatalf("%q: %v at %v of the operand at %v", src, e.Operator, sp, x.Span)
		}
		*end = sp.Start
		for i, y := range e.Operands {
			if i > 1 && !operatorsOnly(src[e.Operands[i-1].Span.End:y.Span.Start], ",") {
				t.Fatalf("%q: the elements of %v at %v and %v", src, e.Operator, e.Operands[i-1].Span, y.Span)
			}
			names = append(names, operand(y)...)
		}
	case stmt.ExprLike:
		if len(e.Operands) < 2 || len(e.Operands) > 3 || e.Value != nil || e.Parameter != 0 || e.Column != (stmt.Name{}) || e.Function != 0 ||
			e.Operator != stmt.OpLike && e.Operator != stmt.OpNotLike {
			t.Fatalf("%q: LIKE %+v", src, e)
		}
		// The operand, LIKE or NOT LIKE, the pattern, and ESCAPE and the escape character.
		*end = sp.Start
		start := sp.Start
		for i, y := range e.Operands {
			between := src[start:y.Span.Start]
			var words []string
			for _, tk := range token.Tokens(between) {
				if tk.Kind != token.Space && tk.Kind != token.Comment && tk.Kind != token.LP && tk.Kind != token.RP {
					words = append(words, strings.ToUpper(tk.Text(between)))
				}
			}
			if strings.Join(words, " ") != []string{"", e.Operator.String(), "ESCAPE"}[i] {
				t.Fatalf("%q: %v at %v of the operand at %v", src, e.Operator, sp, y.Span)
			}
			names = append(names, operand(y)...)
			start = y.Span.End
		}
		if !operatorsOnly(src[start:sp.End], "") {
			t.Fatalf("%q: %v at %v", src, e.Operator, sp)
		}
	case stmt.ExprOr, stmt.ExprAnd:
		if len(e.Operands) < 2 || e.Value != nil || e.Parameter != 0 || e.Column != (stmt.Name{}) || e.Function != 0 {
			t.Fatalf("%q: %v %+v", src, e.Kind, e)
		}
		*end = sp.Start
		for i, y := range e.Operands {
			switch y.Kind {
			case stmt.ExprCompare, stmt.ExprIsNull, stmt.ExprIn, stmt.ExprLike:
			case stmt.ExprOr, stmt.ExprAnd:
				if y.Kind == e.Kind {
					t.Fatalf("%q: %v is an operand of itself", src, e.Kind)
				}
			default:
				t.Fatalf("%q: the operand %v of %v", src, y.Kind, e.Kind)
			}
			if i > 0 && !operatorsOnly(src[e.Operands[i-1].Span.End:y.Span.Start], e.Kind.String()) {
				t.Fatalf("%q: the operands of %v at %v and %v", src, e.Kind, e.Operands[i-1].Span, y.Span)
			}
			names = append(names, checkExpression(t, src, sp, end, parameters, y)...)
		}
	case stmt.ExprValue:
		// The place of the literal decides its types, which the parent checks.
		switch e.Value.(type) {
		case stmt.Integer, stmt.Real, stmt.Text, stmt.Blob:
		default:
			t.Fatalf("%q: the literal %+v", src, e)
		}
		if e.Operands != nil || e.Parameter != 0 || e.Column != (stmt.Name{}) || e.Function != 0 {
			t.Fatalf("%q: the literal %+v", src, e)
		}
	case stmt.ExprParameter:
		*parameters++
		if e.Parameter != *parameters || src[sp.Start:sp.End] != "?" || e.Operands != nil || e.Value != nil || e.Column != (stmt.Name{}) {
			t.Fatalf("%q: the parameter %+v, after %v", src, e, *parameters-1)
		}
	case stmt.ExprColumn:
		if e.Column.Offset != sp.Start || src[sp.Start:sp.End] != e.Column.Raw || e.Operands != nil || e.Value != nil || e.Parameter != 0 || e.Table != (stmt.Name{}) {
			t.Fatalf("%q: the column %+v", src, e)
		}
		names = append(names, e.Column)
	case stmt.ExprExcluded:
		// The name excluded, a dot, and the column, with spaces and comments between them.
		if e.Table.Offset != sp.Start || src[sp.Start:sp.Start+len(e.Table.Raw)] != e.Table.Raw || !strings.EqualFold(e.Table.Value, "excluded") ||
			!oneToken(src[sp.Start+len(e.Table.Raw):e.Column.Offset], token.Dot) || e.Column.Offset+len(e.Column.Raw) != sp.End ||
			src[e.Column.Offset:sp.End] != e.Column.Raw || e.Operands != nil || e.Value != nil || e.Parameter != 0 || e.Function != 0 {
			t.Fatalf("%q: the column of excluded %+v", src, e)
		}
		names = append(names, e.Table, e.Column)
	case stmt.ExprNegate:
		// A second sign is refused, but a negation in parentheses is an operator, as in `-(-v)`.
		if len(e.Operands) != 1 || e.Value != nil || e.Parameter != 0 || e.Column != (stmt.Name{}) || e.Function != 0 ||
			e.Operands[0].Kind == stmt.ExprValue ||
			e.Operands[0].Kind == stmt.ExprNegate && !slices.ContainsFunc(token.Tokens(src[sp.Start:e.Operands[0].Span.Start]), func(tk token.Token) bool { return tk.Kind == token.LP }) {
			t.Fatalf("%q: the negation %+v", src, e)
		}
		x := e.Operands[0]
		if !operatorsOnly(src[sp.Start:x.Span.Start], "-") || !operatorsOnly(src[x.Span.End:sp.End], "") {
			t.Fatalf("%q: the negation at %v of the operand at %v", src, sp, x.Span)
		}
		*end = sp.Start
		names = checkExpression(t, src, sp, end, parameters, x)
		checkPlace(t, src, e.Kind, 0, x)
	case stmt.ExprCall:
		if e.Function.ReadsJSON() {
			if len(e.Operands) != 2 || e.Value != nil || e.Parameter != 0 || e.Column != (stmt.Name{}) {
				t.Fatalf("%q: the operator %+v", src, e)
			}
			x, y, op := e.Operands[0], e.Operands[1], e.Function.String()
			if _, ok := y.Value.(stmt.Text); !ok {
				t.Fatalf("%q: the path %+v of %v", src, y, op)
			}
			if e.Name != (stmt.Name{Raw: op, Value: op, Offset: e.Name.Offset}) || e.Name.Offset < x.Span.End || e.Name.Offset >= y.Span.Start ||
				!strings.HasPrefix(src[e.Name.Offset:], op) || !operatorsOnly(src[sp.Start:x.Span.Start], "") ||
				!operatorsOnly(src[x.Span.End:y.Span.Start], op) || !operatorsOnly(src[y.Span.End:sp.End], "") {
				t.Fatalf("%q: the operator %+v at %v of the operands at %v and %v", src, e.Name, sp, x.Span, y.Span)
			}
			*end = sp.Start
			names = append(operand(x), checkExpression(t, src, sp, end, parameters, y)...)
			checkPlace(t, src, e.Kind, e.Function, x)
			break
		}
		if e.Function.Computes() {
			names = checkComputed(t, src, e, end, func(x stmt.Expression) []stmt.Name { return operand(x) })
			break
		}
		if e.Function.Current() {
			if e.Operands != nil || e.Value != nil || e.Parameter != 0 || e.Column != (stmt.Name{}) || currentFunction(src[sp.Start:sp.End]) != e.Function {
				t.Fatalf("%q: the call %+v", src, e)
			}
			break
		}
		if len(e.Operands) != 1 || e.Value != nil || e.Parameter != 0 || e.Column != (stmt.Name{}) || e.Function.String() == "" {
			t.Fatalf("%q: the call %+v", src, e)
		}
		x := e.Operands[0]
		var name string
		for _, tk := range token.Tokens(src[sp.Start:x.Span.Start]) {
			if tk.Kind != token.Space && tk.Kind != token.Comment {
				name = tk.Text(src[sp.Start:x.Span.Start])
				break
			}
		}
		if !strings.EqualFold(strings.Trim(name, `"`), e.Function.String()) || src[sp.Start:sp.Start+len(name)] != name ||
			!oneToken(src[sp.Start+len(name):x.Span.Start], token.LP) ||
			!oneToken(src[x.Span.End:sp.End], token.RP) && (e.Function != stmt.FuncStrftime || !nowThenEnd(src[x.Span.End:sp.End])) {
			t.Fatalf("%q: the call of %v at %v of the argument at %v", src, e.Function, sp, x.Span)
		}
		*end = sp.Start
		names = checkExpression(t, src, sp, end, parameters, x)
		checkPlace(t, src, e.Kind, e.Function, x)
	case stmt.ExprWindow:
		names = checkWindow(t, src, end, parameters, e)
	case stmt.ExprAggregate:
		if e.Aggregate.String() == "" || e.Name.Offset != sp.Start || src[sp.Start:sp.Start+len(e.Name.Raw)] != e.Name.Raw ||
			e.Value != nil || e.Parameter != 0 || e.Column != (stmt.Name{}) || e.Function != 0 {
			t.Fatalf("%q: the aggregate %+v", src, e)
		}
		if e.Aggregate == stmt.AggCountStar {
			if !strings.EqualFold(e.Name.Value, "count") || e.Operands != nil {
				t.Fatalf("%q: the aggregate %+v", src, e)
			}
			var kinds []token.Kind
			for _, tk := range token.Tokens(src[sp.Start+len(e.Name.Raw) : sp.End]) {
				if tk.Kind != token.Space && tk.Kind != token.Comment {
					kinds = append(kinds, tk.Kind)
				}
			}
			if !slices.Equal(kinds, []token.Kind{token.LP, token.Star, token.RP}) {
				t.Fatalf("%q: the aggregate %v at %v", src, e.Aggregate, sp)
			}
			names = append(names, e.Name)
		} else {
			if !strings.EqualFold(e.Name.Value, e.Aggregate.String()) || len(e.Descending) != len(e.CallOrder()) || e.Descending != nil && !e.Aggregate.Adds() ||
				len(e.Operands)-len(e.CallOrder()) != 1 && (e.Aggregate != stmt.AggCountDistinct || len(e.Operands) < 2) {
				t.Fatalf("%q: the aggregate %+v", src, e)
			}
			x := e.Operands[0]
			var before []token.Kind
			for _, tk := range token.Tokens(src[sp.Start+len(e.Name.Raw) : x.Span.Start]) {
				if tk.Kind != token.Space && tk.Kind != token.Comment {
					before = append(before, tk.Kind)
				}
			}
			want := []token.Kind{token.LP}
			if e.Aggregate == stmt.AggCountDistinct {
				want = append(want, token.Distinct)
			}
			last := x
			for i, y := range e.Operands[1:] {
				if e.Descending != nil {
					between := tokenKinds(src[last.Span.End:y.Span.Start])
					want := []token.Kind{token.Order, token.By}
					if i > 0 {
						want = []token.Kind{token.Comma}
						if e.Descending[i-1] {
							want = []token.Kind{token.Desc, token.Comma}
						} else if len(between) == 2 {
							want = []token.Kind{token.Asc, token.Comma}
						}
					}
					if !slices.Equal(between, want) {
						t.Fatalf("%q: the aggregate %v at %v of the terms at %v and %v", src, e.Aggregate, sp, last.Span, y.Span)
					}
				} else if !oneToken(src[last.Span.End:y.Span.Start], token.Comma) {
					t.Fatalf("%q: the aggregate %v at %v of the arguments at %v and %v", src, e.Aggregate, sp, last.Span, y.Span)
				}
				last = y
			}
			after := []token.Kind{token.RP}
			if n := len(e.Descending); n > 0 && e.Descending[n-1] {
				after = []token.Kind{token.Desc, token.RP}
			} else if n > 0 && len(tokenKinds(src[last.Span.End:sp.End])) == 2 {
				after = []token.Kind{token.Asc, token.RP}
			}
			if !slices.Equal(before, want) || !slices.Equal(tokenKinds(src[last.Span.End:sp.End]), after) {
				t.Fatalf("%q: the aggregate %v at %v of the argument at %v", src, e.Aggregate, sp, x.Span)
			}
			*end = sp.Start + len(e.Name.Raw)
			names = []stmt.Name{e.Name}
			for _, o := range e.Operands {
				names = append(names, operand(o)...)
			}
		}
	case stmt.ExprAdd, stmt.ExprSubtract, stmt.ExprMultiply, stmt.ExprDivide, stmt.ExprConcat:
		if len(e.Operands) != 2 || e.Value != nil || e.Parameter != 0 || e.Column != (stmt.Name{}) || e.Function != 0 {
			t.Fatalf("%q: the operator %+v", src, e)
		}
		x, y := e.Operands[0], e.Operands[1]
		if !operatorsOnly(src[sp.Start:x.Span.Start], "") || !operatorsOnly(src[x.Span.End:y.Span.Start], e.Kind.String()) ||
			!operatorsOnly(src[y.Span.End:sp.End], "") {
			t.Fatalf("%q: the operator %v at %v of the operands at %v and %v", src, e.Kind, sp, x.Span, y.Span)
		}
		*end = sp.Start
		names = checkExpression(t, src, sp, end, parameters, x)
		names = append(names, checkExpression(t, src, sp, end, parameters, y)...)
		checkPlace(t, src, e.Kind, 0, x)
		checkPlace(t, src, e.Kind, 0, y)
		if e.Kind == stmt.ExprDivide && y.Kind == stmt.ExprValue && compareValues(y.Value, stmt.Integer(0)) == 0 {
			t.Fatalf("%q: a division by zero", src)
		}
	default:
		t.Fatalf("%q: the expression of the kind %v", src, e.Kind)
	}
	*end = sp.End
	return names
}

// currentFunction that text calls: CURRENT_DATE, CURRENT_TIME, or CURRENT_TIMESTAMP alone, or a
// function of [stmt.Function.Current] with no argument or 'now', with spaces and comments between the
// tokens, or 0.
func currentFunction(text string) stmt.Function {
	var words []string
	for _, tk := range token.Tokens(text) {
		if tk.Kind != token.Space && tk.Kind != token.Comment {
			words = append(words, strings.ToLower(tk.Text(text)))
		}
	}
	switch strings.Join(words, " ") {
	case "current_date":
		return stmt.FuncDate
	case "current_time":
		return stmt.FuncTime
	case "current_timestamp":
		return stmt.FuncDatetime
	}
	for f := stmt.FuncDate; f <= stmt.FuncJulianday; f++ {
		if strings.Trim(words[0], `"`) == f.String() && slices.Contains([]string{"( )", "( 'now' )"}, strings.Join(words[1:], " ")) {
			return f
		}
	}
	return 0
}

// checkChoice of e, a CASE, a call of a function that chooses, or AND: the words between its operands
// are those of its kind, with only spaces and comments besides, and parentheses inside operands. It
// checks each operand with check, which it tells whether the operand is a condition, and gives the names
// of their columns.
func checkChoice(t testing.TB, src string, end *int, e stmt.Expression, check func(x stmt.Expression, condition bool) []stmt.Name) []stmt.Name {
	t.Helper()
	n := len(e.Operands)
	least := 2
	if e.Kind == stmt.ExprMatch {
		least = 3
	}
	if n < least || (e.Function == stmt.FuncIfnull || e.Function == stmt.FuncNullif) && n != 2 ||
		e.Value != nil || e.Parameter != 0 || e.Column != (stmt.Name{}) || (e.Kind == stmt.ExprCall) != (e.Function != 0) {
		t.Fatalf("%q: the choice %+v", src, e)
	}
	conditions := e.Kind == stmt.ExprCase || e.Function == stmt.FuncIif || e.Function == stmt.FuncIf
	// before gives the words before operand i, and before the end for i = n.
	before := func(i int) string {
		if e.Kind == stmt.ExprAnd {
			return map[bool]string{true: "and"}[i > 0 && i < n]
		}
		if e.Kind == stmt.ExprCall {
			switch i {
			case 0:
				return e.Function.String() + " ("
			case n:
				return ")"
			}
			return ","
		}
		word := ""
		if i == 0 {
			word = "case "
		}
		if e.Kind == stmt.ExprMatch {
			i--
		}
		m := n
		if e.Kind == stmt.ExprMatch {
			m--
		}
		switch {
		case i < 0:
			return "case"
		case i == m:
			return "end"
		case i%2 == 1:
			return "then"
		case i == m-1:
			return word + "else"
		}
		return word + "when"
	}
	var names []stmt.Name
	*end = e.Span.Start
	for i := range n + 1 {
		from, to := e.Span.Start, e.Span.End
		if i > 0 {
			from = e.Operands[i-1].Span.End
		}
		if i < n {
			to = e.Operands[i].Span.Start
		}
		// The parentheses around an operand of a condition are outside its span.
		var words, parens []string
		for _, tk := range token.Tokens(src[from:to]) {
			switch tk.Kind {
			case token.Space, token.Comment:
			case token.LP, token.RP:
				parens = append(parens, tk.Text(src[from:to]))
			default:
				words = append(words, strings.ToLower(strings.Trim(tk.Text(src[from:to]), `"`)))
			}
		}
		want := before(i)
		if e.Kind == stmt.ExprCall && (i == 0 || i == n) {
			if len(parens) == 0 {
				t.Fatalf("%q: %v at %v without its parentheses", src, e.Function, e.Span)
			}
			want = strings.Trim(want, " ()")
		}
		if got := strings.Join(words, " "); got != want {
			t.Fatalf("%q: %q before the operand %v of %v at %v, want %q", src, got, i, e.Kind, e.Span, want)
		}
		if i == n {
			break
		}
		names = append(names, check(e.Operands[i], e.Kind == stmt.ExprAnd || conditions && i%2 == 0 && i < n-1)...)
	}
	return names
}

// nowThenEnd reports whether text, besides spaces and comments, is a comma, the string 'now' in any
// case of its letters, and a closing parenthesis: the end of a call of strftime with a time value.
func nowThenEnd(text string) bool {
	var kinds []token.Kind
	var now string
	for _, tk := range token.Tokens(text) {
		switch tk.Kind {
		case token.Space, token.Comment:
		case token.String:
			now = tk.Text(text)
			kinds = append(kinds, tk.Kind)
		default:
			kinds = append(kinds, tk.Kind)
		}
	}
	return slices.Equal(kinds, []token.Kind{token.Comma, token.String, token.RP}) && strings.EqualFold(now, "'now'")
}

// oneToken reports whether text holds the one token of the kind k, and spaces and comments.
func oneToken(text string, k token.Kind) bool {
	n := 0
	for _, tk := range token.Tokens(text) {
		switch tk.Kind {
		case token.Space, token.Comment:
		case k:
			n++
		default:
			return false
		}
	}
	return n == 1
}

// checkComputed checks the call or the CAST e of a function that computes its value from all of its
// arguments: the name, the parentheses, and the commas around its arguments, how many they are, and the
// type of a CAST. operand checks an argument.
func checkComputed(t testing.TB, src string, e stmt.Expression, end *int, operand func(stmt.Expression) []stmt.Name) []stmt.Name {
	t.Helper()
	sp := e.Span
	least, most := e.Function.Arguments()
	if n := len(e.Operands); n < least || most > 0 && n > most || e.Value != nil || e.Parameter != 0 || e.Column != (stmt.Name{}) {
		t.Fatalf("%q: the call %+v", src, e)
	}
	words := func(from, to int) string {
		var ws []string
		for _, tk := range token.Tokens(src[from:to]) {
			if tk.Kind != token.Space && tk.Kind != token.Comment {
				ws = append(ws, strings.ToLower(strings.Trim(tk.Text(src[from:to]), `"`)))
			}
		}
		return strings.Join(ws, " ")
	}
	last := ")"
	switch e.Function.Cast() {
	case stmt.TypeInteger:
		last = "as integer )"
		if words(e.Operands[0].Span.End, sp.End) == "as int )" {
			last = "as int )"
		}
	case stmt.TypeReal:
		last = "as real )"
	case stmt.TypeText:
		last = "as text )"
	case stmt.TypeBlob:
		last = "as blob )"
	}
	*end = sp.Start
	var names []stmt.Name
	at, want := sp.Start, e.Function.String()+" ("
	for i, x := range e.Operands {
		if got := words(at, x.Span.Start); got != want {
			t.Fatalf("%q: %q before the argument of %v at %v", src, got, e.Function, x.Span)
		}
		names = append(names, operand(x)...)
		if _, null := x.Value.(stmt.Null); !null {
			checkArgument(t, src, e.Function, i, x)
		} else if e.Function.Argument(i) != stmt.ArgAny {
			t.Fatalf("%q: NULL as an argument of %v", src, e.Function)
		}
		at, want = x.Span.End, ","
	}
	if got := words(at, sp.End); got != last {
		t.Fatalf("%q: %q after the arguments of %v", src, got, e.Function)
	}
	return names
}

// checkArgument checks that the text of x, the argument of f at i, shows no type that f does not take.
func checkArgument(t testing.TB, src string, f stmt.Function, i int, x stmt.Expression) {
	t.Helper()
	takes := map[stmt.Argument][]stmt.Type{
		stmt.ArgText: {stmt.TypeText}, stmt.ArgTextOrBlob: {stmt.TypeText, stmt.TypeBlob}, stmt.ArgInteger: {stmt.TypeInteger},
		stmt.ArgNumber: {stmt.TypeInteger, stmt.TypeReal}, stmt.ArgAny: {stmt.TypeInteger, stmt.TypeReal, stmt.TypeText, stmt.TypeBlob},
	}[f.Argument(i)]
	typ := stmt.TypeOf(x)
	// Such a real shows in no literal, and the pass leaves it to be refused with the types of the columns.
	if typ == stmt.TypeReal && f.Argument(i) == stmt.ArgInteger && x.Kind != stmt.ExprValue {
		return
	}
	if typ != 0 && !slices.Contains(takes, typ) {
		t.Fatalf("%q: %v as an argument of %v", src, typ, f)
	}
}

// checkPlace of the operand x of a node of the kind k, of the function f for a call: arithmetic and
// text never meet. An operand of arithmetic is no concatenation and no call of text, and its literal is a
// number; an operand of || and the argument of a function but randomblob are no arithmetic, and
// their literal is a string, or a blob for hex. The length of randomblob is an operand of
// arithmetic whose literal is an integer from 1, and randomblob is an operand of hex only. A call of
// unixepoch or julianday is a number, and unixepoch alone may be a length.
func checkPlace(t testing.TB, src string, k stmt.ExpressionKind, f stmt.Function, x stmt.Expression) {
	t.Helper()
	if x.Chooses() {
		for _, i := range x.Choices() {
			if _, ok := x.Operands[i].Value.(stmt.Null); !ok {
				checkPlace(t, src, k, f, x.Operands[i])
			}
		}
		return
	}
	length := k == stmt.ExprCall && f == stmt.FuncRandomblob
	text := k == stmt.ExprConcat || k == stmt.ExprCall && !length
	if x.Kind == stmt.ExprCall && x.Function == stmt.FuncRandomblob && (k != stmt.ExprCall || f != stmt.FuncHex) {
		t.Fatalf("%q: randomblob as an operand of %v %v", src, k, f)
	}
	if i, ok := x.Value.(stmt.Integer); ok && length && i < 1 {
		t.Fatalf("%q: the length %v of randomblob", src, i)
	}
	if _, ok := x.Value.(stmt.Real); ok && length {
		t.Fatalf("%q: the real length %v of randomblob", src, x.Value)
	}
	if x.Kind == stmt.ExprCall && (x.Function == stmt.FuncUnixepoch || x.Function == stmt.FuncJulianday) {
		if text || length && x.Function == stmt.FuncJulianday {
			t.Fatalf("%q: %v as an operand of %v %v", src, x.Function, k, f)
		}
		return
	}
	if x.Kind == stmt.ExprCall && x.Function.Computes() {
		typ := stmt.TypeOf(x)
		switch {
		case text && (typ == stmt.TypeInteger || typ == stmt.TypeReal), text && f != stmt.FuncHex && typ == stmt.TypeBlob, !text && (typ == stmt.TypeText || typ == stmt.TypeBlob):
			t.Fatalf("%q: %v of %v as an operand of %v %v", src, typ, x.Function, k, f)
		}
		return
	}
	switch x.Kind {
	case stmt.ExprConcat, stmt.ExprCall:
		if !text && (x.Kind != stmt.ExprCall || x.Function != stmt.FuncRandomblob) {
			t.Fatalf("%q: the operand %v of %v", src, x.Kind, k)
		}
	case stmt.ExprNegate, stmt.ExprAdd, stmt.ExprSubtract, stmt.ExprMultiply, stmt.ExprDivide:
		if text {
			t.Fatalf("%q: the operand %v of %v", src, x.Kind, k)
		}
	case stmt.ExprAggregate:
		if x.Aggregate != stmt.AggMin && x.Aggregate != stmt.AggMax {
			if text {
				t.Fatalf("%q: the operand %v of %v", src, x.Kind, k)
			}
			break
		}
		arg := x.Operands[0]
		if arg.Kind == stmt.ExprValue {
			switch arg.Value.(type) {
			case stmt.Null:
				t.Fatalf("%q: min/max of NULL as an operand of %v", src, k)
			case stmt.Integer:
				if text {
					t.Fatalf("%q: min/max of integer as an operand of %v", src, k)
				}
			case stmt.Real:
				if text || length {
					t.Fatalf("%q: min/max of real as an operand of %v", src, k)
				}
			case stmt.Text:
				if !text {
					t.Fatalf("%q: min/max of text as an operand of %v", src, k)
				}
			case stmt.Blob:
				if f != stmt.FuncHex {
					t.Fatalf("%q: min/max of blob as an operand of %v %v", src, k, f)
				}
			}
			break
		}
		checkPlace(t, src, k, f, arg)
	case stmt.ExprValue:
		switch x.Value.(type) {
		case stmt.Integer, stmt.Real:
			if text {
				t.Fatalf("%q: the number %v as an operand of %v", src, x.Value, k)
			}
		case stmt.Text:
			if !text {
				t.Fatalf("%q: the text %v as an operand of %v", src, x.Value, k)
			}
		case stmt.Blob:
			if f != stmt.FuncHex {
				t.Fatalf("%q: the blob %v as an operand of %v %v", src, x.Value, k, f)
			}
		}
	}
}

// likeOrder of the operands of e as SQLite walks them: for LIKE, which is the call of a function, the
// pattern before the operand that it tests, and in the order of the text otherwise.
func likeOrder(e stmt.Expression) []stmt.Expression {
	if e.Kind != stmt.ExprLike {
		return e.Operands
	}
	order := slices.Clone(e.Operands)
	order[0], order[1] = order[1], order[0]
	return order
}

// operatorsOnly reports whether text, between two operands or around one, holds only parentheses,
// spaces, and comments, and the one token op if it is not "".
func operatorsOnly(text, op string) bool {
	var others []string
	for _, tk := range token.Tokens(text) {
		switch tk.Kind {
		case token.Space, token.Comment, token.LP, token.RP:
		default:
			others = append(others, tk.Text(text))
		}
	}
	if op == "" {
		return others == nil
	}
	return len(others) == 1 && strings.EqualFold(others[0], op)
}

// statementParts of the statement s: its table, its conditions, and its subqueries, for a select, an
// update, or a delete, and nothing for another statement.
func statementParts(s stmt.Statement) (stmt.Name, []stmt.Condition, []stmt.Select) {
	switch s := s.(type) {
	case *stmt.Select:
		return s.Table, s.Where, s.Subqueries
	case *stmt.Update:
		return s.Table, s.Where, s.Subqueries
	case *stmt.Delete:
		return s.Table, s.Where, s.Subqueries
	}
	return stmt.Name{}, nil, nil
}

// expressionsOf the statement s: every expression of its assignments and its conditions, and those of
// the conditions of its subqueries, each with the name of the table whose rows it reads.
func expressionsOf(s stmt.Statement) ([]stmt.Expression, []stmt.Name) {
	table, where, subqueries := statementParts(s)
	var expressions []stmt.Expression
	var tables []stmt.Name
	if u, ok := s.(*stmt.Update); ok {
		for _, a := range u.Set {
			if a.Value.Expression.Present() {
				expressions, tables = append(expressions, a.Value.Expression), append(tables, table)
			}
		}
	}
	add := func(table stmt.Name, where []stmt.Condition) {
		for _, c := range leaves(where) {
			for _, e := range conditionExpressions(c) {
				expressions, tables = append(expressions, e), append(tables, table)
			}
		}
	}
	addOrder := func(q *stmt.Select) {
		for _, c := range q.OrderBy {
			if c.Expression.Present() {
				expressions, tables = append(expressions, c.Expression), append(tables, q.Table)
			}
		}
	}
	add(table, where)
	if q, ok := s.(*stmt.Select); ok {
		addOrder(q)
	}
	for _, q := range subqueries {
		addOrder(&q)
		for _, r := range q.Results {
			if r.Value.Expression.Present() {
				expressions, tables = append(expressions, r.Value.Expression), append(tables, q.Table)
			}
		}
		add(q.Table, q.Where)
		for _, e := range q.Having {
			expressions, tables = append(expressions, e), append(tables, q.Table)
		}
	}
	return expressions, tables
}

// nodesOf e: e and every node under it, each before its operands.
func nodesOf(e stmt.Expression) []stmt.Expression {
	nodes := []stmt.Expression{e}
	for _, o := range e.Operands {
		nodes = append(nodes, nodesOf(o)...)
	}
	return nodes
}

// depthOf e in nodes: 1 for a node without operands, and else one more than that of its deepest
// operand.
func depthOf(e stmt.Expression) int {
	d := 0
	for _, o := range e.Operands {
		d = max(d, depthOf(o))
	}
	return d + 1
}

// expressionSamples are the values of the columns and the parameters in [checkExpressions]: small
// numbers of both types that tell the groupings of the operators apart, zero, an edge of 64 bits,
// NULL, and a text that SQLite reads as a number.
var expressionSamples = []stmt.Value{stmt.Integer(7), stmt.Integer(-3), stmt.Real(2.5), stmt.Integer(11), stmt.Integer(0),
	stmt.Real(-0.25), stmt.Integer(2), stmt.Integer(math.MaxInt64), stmt.Null{}, stmt.Text("12"), stmt.Integer(5), stmt.Text(`{"a":[1,{"b c":"x"}]}`)}

// checkExpressions of the supported statement s that src holds, if it has an arithmetic expression,
// and report whether it has one; such a statement has no other check of its meaning. Each literal of
// an expression has the value that SQLite gives its text. Each expression gives in SQLite, for every
// row of a table of sample values and with sample arguments, what its text gives in which every
// operator has parentheses of its own, so that SQLite reads the expression of src with the tree of s.
// And src gives on such tables the result of the canonical text of s, the same changes, and the same
// rows left in the table of the statement.
func checkExpressions(t testing.TB, open func(testing.TB) *db, src string, s stmt.Statement) bool {
	t.Helper()
	expressions, tables := expressionsOf(s)
	if expressions == nil {
		return false
	}
	checkExprLiterals(t, open, src, expressions)

	// A table for each table that the statement reads, with a column of the type ANY for each name
	// that the statement says anywhere, so that each name is a column of each table.
	table, where, subqueries := statementParts(s)
	all := []stmt.Name{table}
	var named []stmt.Name
	switch s := s.(type) {
	case *stmt.Select:
		named = append(slices.Clone(s.Columns), orderNames(s.OrderBy)...)
	case *stmt.Update:
		for _, a := range s.Set {
			named = append(named, a.Column)
		}
		named = append(named, s.Returning.Columns...)
	case *stmt.Delete:
		named = slices.Clone(s.Returning.Columns)
	}
	conditions := slices.Clone(where)
	for _, q := range subqueries {
		all = append(all, q.Table)
		named = append(named, subqueryNames(q)...)
		conditions = append(conditions, q.Where...)
	}
	for _, c := range leaves(conditions) {
		if c.Column != (stmt.Name{}) {
			named = append(named, c.Column)
		}
	}
	for _, e := range expressions {
		for _, n := range nodesOf(e) {
			if n.Kind == stmt.ExprColumn {
				named = append(named, n.Column)
			}
		}
	}
	type built struct {
		a    anyTable
		rows [][]stmt.Value
	}
	var folds []string
	byFold := map[string]built{}
	for _, tb := range all {
		if _, ok := byFold[tb.Fold()]; ok {
			continue
		}
		a := newAnyTable(swapCase(tb.Value), named)
		pools := make([][]stmt.Value, len(a.names))
		for i := range pools {
			if i != a.key {
				// Each column starts at a sample of its own, so that two columns differ in a row.
				k := i % len(expressionSamples)
				pools[i] = slices.Concat(expressionSamples[k:], expressionSamples[:k])
			}
		}
		folds = append(folds, tb.Fold())
		byFold[tb.Fold()] = built{a: a, rows: whereRows(src+" "+tb.Fold(), pools, a.key, 20)}
	}
	build := func() *db {
		d := open(t)
		for _, f := range folds {
			d.must(byFold[f].a.create(byFold[f].a.names))
			d.insert(byFold[f].a.name, byFold[f].rows)
		}
		return d
	}

	var args []stmt.Value
	for i := range s.Parameters() {
		args = append(args, expressionSamples[(len(src)+3*i)%len(expressionSamples)])
	}
	selects := slices.Clone(subqueries)
	if sel, ok := s.(*stmt.Select); ok {
		selects = append(selects, *sel)
	}
	for _, q := range selects {
		if q.Limit.Parameter > 0 {
			args[q.Limit.Parameter-1] = limitArg(src)
		}
	}

	// The tree: each expression of src and its canonical text give the same value in each row, with
	// the arguments of its own parameters, which come in the same order in the two texts.
	d := build()
	d.resultBudget = resultBudget
	for i, e := range expressions {
		var own []stmt.Value
		for _, n := range nodesOf(e) {
			if n.Kind == stmt.ExprParameter {
				own = append(own, args[n.Parameter-1])
			}
		}
		from := quote(byFold[tables[i].Fold()].a.name)
		d.stepLimit = exprStepLimit(e.Random(), 2, len(byFold[tables[i].Fold()].rows), false)
		sql := fmt.Sprintf("select %v as a, %v as b from %v", src[e.Span.Start:e.Span.End], parenthesized(e), from)
		_, rows, err := d.run(sql, slices.Concat(own, own))
		if isTooBig(err) || isStepError(err) {
			_, textRows, textErr := d.run(fmt.Sprintf("select %v as a from %v", src[e.Span.Start:e.Span.End], from), own)
			_, treeRows, treeErr := d.run(fmt.Sprintf("select %v as a from %v", parenthesized(e), from), own)
			if fmt.Sprint(textErr) != fmt.Sprint(err) || fmt.Sprint(treeErr) != fmt.Sprint(err) {
				t.Fatalf("%q: %q: %v for the text and %v for the tree", src, sql, textErr, treeErr)
			}
			if showRows(textRows) != showRows(treeRows) {
				t.Fatalf("%q: %q: rows before error differ:\ntext (%v rows):\n%v\ntree (%v rows):\n%v",
					src, sql, len(textRows), showRows(textRows), len(treeRows), showRows(treeRows))
			}
			continue
		}
		if err != nil && !errors.Is(err, errBudgetExceeded) {
			t.Fatalf("%q: %q: %v", src, sql, err)
		}
		if len(rows) == 0 {
			t.Fatalf("%q: %q gives no row", src, sql)
		}
		for _, row := range rows {
			if show(row[0]) != show(row[1]) {
				t.Fatalf("%q: %q gives %v for the text and %v for the tree", src, sql, show(row[0]), show(row[1]))
			}
		}
	}

	// The statement and its canonical text, which give the same error for a subquery of *.
	_, isSelect := s.(*stmt.Select)
	star := slices.ContainsFunc(subqueries, func(q stmt.Select) bool { return q.Columns == nil && q.Results == nil })
	stmtCols := len(byFold[table.Fold()].a.names)
	ordered := false
	switch s := s.(type) {
	case *stmt.Select:
		if s.Columns != nil {
			stmtCols = len(s.Columns)
		}
		ordered = len(s.OrderBy) > 0
	case *stmt.Update:
		if s.Returning.Present() && s.Returning.Columns != nil {
			stmtCols = len(s.Returning.Columns)
		}
	case *stmt.Delete:
		if s.Returning.Present() && s.Returning.Columns != nil {
			stmtCols = len(s.Returning.Columns)
		}
	}
	if havesNoAggregate(subqueries) {
		_, _, err := build().run(src, args)
		sqliteError(t, src, err, 1, "HAVING clause on a non-aggregate query")
		return true
	}
	stmtLimit := exprStepLimit(hasRandomblob(s), stmtCols, len(byFold[table.Fold()].rows), ordered)
	run := func(sql string) string {
		d := build()
		if !star {
			is.Equal(t, d.parameters(sql), len(args), sql)
		}
		d.stepLimit = stmtLimit
		d.resultBudget = resultBudget
		names, rows, err := d.run(sql, args)
		d.stepLimit = 0
		d.resultBudget = 0
		if err != nil && star {
			// A subquery of * reads a table of more than one column here.
			return err.Error()
		}
		if isTooBig(err) || isStepError(err) || errors.Is(err, errBudgetExceeded) {
			return fmt.Sprint(names, "\n", showRows(rows), err.Error())
		}
		if err != nil {
			t.Fatalf("%q: %v", sql, err)
		}
		got := fmt.Sprint(names, "\n", sortedRows(rows))
		if !isSelect {
			d.resultBudget = resultBudget
			_, left, err := d.run("select * from "+quote(byFold[table.Fold()].a.name), nil)
			d.resultBudget = 0
			if err != nil && !errors.Is(err, errBudgetExceeded) {
				is.NotError(t, err)
			}
			got += fmt.Sprint("\n", show(d.value("select changes()")), "\n", showRows(left), err)
		}
		return got
	}
	is.Equal(t, run(canonical(s)), run(src), src)
	return true
}

// orderNames of the columns of an ORDER BY.
func orderNames(columns []stmt.OrderColumn) []stmt.Name {
	var names []stmt.Name
	for _, c := range columns {
		if c.Expression.Present() {
			names = append(names, expressionColumns(c.Expression)...)
		} else if !isPosition(c) {
			names = append(names, c.Name)
		}
	}
	return names
}

func TestName_Fold(t *testing.T) {
	t.Run("should fold the ASCII letters only, as SQLite compares names", func(t *testing.T) {
		is.Equal(t, "abc_1ÆØÅé@[z`{", stmt.Name{Value: "AbC_1ÆØÅé@[Z`{"}.Fold())
		is.Equal(t, "\xff\xfe", stmt.Name{Value: "\xff\xfe"}.Fold())

		// SQLite takes ÆØÅ and æøå for two tables, and T1 and t1 for one.
		d := open(t)
		d.must(createFor("ÆØÅ", "v"))
		d.must(createFor("æøå", "v"))
		d.must(createFor("t1", "v"))
		sqliteError(t, "", d.exec("create table T1 (v int primary key) strict, without rowid"), 1, "table T1 already exists")
	})
}

func TestOperator_String(t *testing.T) {
	t.Run("should give each operator as SQL writes it, and nothing for no operator", func(t *testing.T) {
		var got []string
		for o := stmt.Operator(0); o <= stmt.OpNotLike+1; o++ {
			got = append(got, o.String())
		}
		is.Equal(t, fmt.Sprint([]string{"", "=", "!=", "<", "<=", ">", ">=", "IS NULL", "IS NOT NULL", "EXISTS", "IN", "NOT IN", "OR", "LIKE", "NOT LIKE", ""}), fmt.Sprint(got))
	})
}

func TestExpressionKind_String(t *testing.T) {
	t.Run("should give each kind as SQL writes its operator, or its name, and nothing for no kind", func(t *testing.T) {
		var got []string
		for _, k := range []stmt.ExpressionKind{0, stmt.ExprValue, stmt.ExprParameter, stmt.ExprColumn, stmt.ExprNegate, stmt.ExprAdd,
			stmt.ExprSubtract, stmt.ExprMultiply, stmt.ExprDivide, stmt.ExprConcat, stmt.ExprCall, stmt.ExprExcluded, stmt.ExprCompare,
			stmt.ExprIsNull, stmt.ExprExists, stmt.ExprIn, stmt.ExprAggregate, stmt.ExprOr, stmt.ExprAnd, stmt.ExprCase, stmt.ExprMatch, stmt.ExprLike, stmt.ExprSubquery, stmt.ExprWindow, stmt.ExprWindow + 1} {
			got = append(got, k.String())
		}
		is.Equal(t, fmt.Sprint([]string{"", "value", "parameter", "column", "-", "+", "-", "*", "/", "||", "call", "excluded", "comparison", "IS NULL", "EXISTS", "IN", "aggregate", "OR", "AND", "CASE", "CASE", "LIKE", "subquery", "window function", ""}), fmt.Sprint(got))
		is.True(t, !stmt.Expression{}.Present())
	})
}

func TestAggregate_String(t *testing.T) {
	t.Run("should give each aggregate by its name, and nothing for no aggregate", func(t *testing.T) {
		var got []string
		for a := stmt.Aggregate(0); a <= stmt.AggTotal+1; a++ {
			got = append(got, a.String())
		}
		is.Equal(t, fmt.Sprint([]string{"", "count(*)", "count", "min", "max", "sum", "avg", "count", "total", ""}), fmt.Sprint(got))
	})
}

func TestExpression_Equal(t *testing.T) {
	exprOf := func(t *testing.T, sql string) stmt.Expression {
		t.Helper()
		s, err := stmt.Check(sql)
		is.NotError(t, err)
		sel := s.(*stmt.Select)
		return sel.Results[0].Value.Expression
	}

	t.Run("should match identical expressions ignoring spans and identifier case, and distinguish different values", func(t *testing.T) {
		is.True(t, exprOf(t, "select min(a + 1) from t").Equal(exprOf(t, "select MIN(A + 1) from t")))
		is.True(t, exprOf(t, "select min(x'0a') from t").Equal(exprOf(t, "select min(X'0A') from t")))
		is.True(t, exprOf(t, "select min(null) from t").Equal(exprOf(t, "select min(NULL) from t")))
		is.True(t, !exprOf(t, "select min(a + 1) from t").Equal(exprOf(t, "select max(a + 1) from t")))
		is.True(t, !exprOf(t, "select min(a + 1) from t").Equal(exprOf(t, "select min(a - 1) from t")))
		is.True(t, !exprOf(t, "select min(0.0) from t").Equal(exprOf(t, "select min(-0.0) from t")))
		is.True(t, !exprOf(t, "select min('a') from t").Equal(exprOf(t, "select min('A') from t")))
		is.True(t, !exprOf(t, "select min(x'0a') from t").Equal(exprOf(t, "select min(x'0b') from t")))
	})
}

func TestFunction_String(t *testing.T) {
	t.Run("should give each function by its name, and nothing for no function", func(t *testing.T) {
		var got []string
		for f := stmt.Function(0); f <= stmt.FuncMax+1; f++ {
			got = append(got, f.String())
		}
		is.Equal(t, fmt.Sprint([]string{"", "lower", "hex", "strftime", "randomblob", "date", "time", "datetime", "unixepoch", "julianday", "coalesce", "ifnull", "nullif", "iif", "if", "length", "upper", "substr", "substring", "replace", "trim", "ltrim", "rtrim", "instr", "abs", "round", "unicode", "char", "typeof", "octet_length", "cast", "cast", "cast", "cast", "->", "->>", "min", "max", ""}), fmt.Sprint(got))
	})
}

func TestExpression_Choices(t *testing.T) {
	for _, test := range []struct {
		src     string
		choices []int
		always  int
	}{
		{"select coalesce(a, b, c) from t", []int{0, 1, 2}, 1},
		{"select ifnull(a, b) from t", []int{0, 1}, 1},
		{"select nullif(a, b) from t", []int{0}, 2},
		{"select iif(a = 1, b) from t", []int{1}, 1},
		{"select if(a = 1, b, a = 2, c, a) from t", []int{1, 3, 4}, 1},
		{"select case when a = 1 then b when a = 2 then c end from t", []int{1, 3}, 1},
		{"select case when a = 1 then b else c end from t", []int{1, 2}, 1},
		{"select case a when 1 then b when 2 then c end from t", []int{2, 4}, 2},
		{"select case a when 1 then b else c end from t", []int{2, 3}, 2},
	} {
		t.Run("should give the choices of "+test.src, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			e := s.(*stmt.Select).Results[0].Value.Expression
			is.True(t, e.Chooses())
			is.EqualSlice(t, test.choices, e.Choices())
			is.Equal(t, test.always, e.Always())
		})
	}

	t.Run("should say that another expression chooses nothing and computes every operand", func(t *testing.T) {
		s, err := stmt.Check("select a + b from t")
		is.NotError(t, err)
		e := s.(*stmt.Select).Results[0].Value.Expression
		is.True(t, !e.Chooses())
		is.Equal(t, 2, e.Always())
	})
}

func TestExpression_Random(t *testing.T) {
	t.Run("should report a call of randomblob at any depth, and say that it is computed for each row", func(t *testing.T) {
		tests := []struct {
			src            string
			random, perRow bool
		}{
			{src: "update t set v = 'm_' || lower(hex(randomblob(16)))", random: true, perRow: true},
			{src: "update t set v = randomblob(w)", random: true, perRow: true},
			{src: "update t set v = hex(strftime('%s'))"},
			{src: "update t set v = w + 1", perRow: true},
			{src: "update t set v = ? + 1"},
		}
		for _, test := range tests {
			s, err := stmt.Check(test.src)
			is.NotError(t, err, test.src)
			e := s.(*stmt.Update).Set[0].Value.Expression
			is.Equal(t, test.random, e.Random(), test.src)
			is.Equal(t, test.perRow, e.PerRow(), test.src)
		}
	})
}

func TestConflictAction_String(t *testing.T) {
	t.Run("should give each action as SQL writes it, and nothing for no action", func(t *testing.T) {
		var got []string
		for a := stmt.ConflictAction(0); a <= stmt.DoUpdate+1; a++ {
			got = append(got, a.String())
		}
		is.Equal(t, fmt.Sprint([]string{"", "DO NOTHING", "DO UPDATE", ""}), fmt.Sprint(got))
	})
}

func TestConflict_Present(t *testing.T) {
	t.Run("should report a clause by its span, and no clause for the zero Conflict", func(t *testing.T) {
		is.True(t, !stmt.Conflict{}.Present())
		is.True(t, stmt.Conflict{Span: stmt.Span{Start: 30, End: 50}}.Present())
	})
}

func TestOperator_Swapped(t *testing.T) {
	t.Run("should swap < and >, <= and >=, keep = and !=, and give no operator for a test for NULL, EXISTS, IN, OR, LIKE, or no operator", func(t *testing.T) {
		var got []string
		for o := stmt.Operator(0); o <= stmt.OpNotLike+1; o++ {
			got = append(got, o.Swapped().String())
		}
		is.Equal(t, fmt.Sprint([]string{"", "=", "!=", ">", ">=", "<", "<=", "", "", "", "", "", "", "", "", ""}), fmt.Sprint(got))
	})

	t.Run("should give the operator back when swapped twice", func(t *testing.T) {
		for o := stmt.OpEqual; o <= stmt.OpGreaterOrEqual; o++ {
			is.Equal(t, o, o.Swapped().Swapped())
		}
	})
}

func TestCreateTable_Key(t *testing.T) {
	t.Run("should give the index of the primary key", func(t *testing.T) {
		s := &stmt.CreateTable{Columns: []stmt.Column{{NotNull: true}, {PrimaryKey: true}, {NotNull: true}}}
		is.EqualSlice(t, []int{1}, s.Key())
	})

	t.Run("should give the columns of the table constraint in its order, without one that the table does not have", func(t *testing.T) {
		column := func(name string) stmt.Column { return stmt.Column{Name: stmt.Name{Value: name}} }
		s := &stmt.CreateTable{Columns: []stmt.Column{column("a"), column("b"), column("C")}, PrimaryKey: []stmt.Name{{Value: "c"}, {Value: "zz"}, {Value: "A"}}}
		is.EqualSlice(t, []int{2, 0}, s.Key())
	})

	t.Run("should panic for a table without a primary key, which the pass never gives", func(t *testing.T) {
		defer func() {
			is.True(t, recover() != nil)
		}()
		(&stmt.CreateTable{Columns: []stmt.Column{{NotNull: true}}}).Key()
		t.Fatal("no panic")
	})
}

func TestTypeOf(t *testing.T) {
	value := func(v stmt.Value) stmt.Expression { return stmt.Expression{Kind: stmt.ExprValue, Value: v} }
	op := func(k stmt.ExpressionKind, operands ...stmt.Expression) stmt.Expression {
		return stmt.Expression{Kind: k, Operands: operands}
	}
	call := func(f stmt.Function, x stmt.Expression) stmt.Expression {
		return stmt.Expression{Kind: stmt.ExprCall, Function: f, Operands: []stmt.Expression{x}}
	}
	agg := func(a stmt.Aggregate, x stmt.Expression) stmt.Expression {
		return stmt.Expression{Kind: stmt.ExprAggregate, Aggregate: a, Operands: []stmt.Expression{x}}
	}
	choose := func(f stmt.Function, operands ...stmt.Expression) stmt.Expression {
		return stmt.Expression{Kind: stmt.ExprCall, Function: f, Operands: operands}
	}
	integer, real, text, blob, null := value(stmt.Integer(1)), value(stmt.Real(1.5)), value(stmt.Text("a")), value(stmt.Blob{1}), value(stmt.Null{})
	compared := stmt.Expression{Kind: stmt.ExprCompare, Operator: stmt.OpEqual, Operands: []stmt.Expression{integer, integer}}

	t.Run("should give the type that the text of an expression shows", func(t *testing.T) {
		for _, c := range []struct {
			name string
			e    stmt.Expression
			want stmt.Type
		}{
			{"an integer", integer, stmt.TypeInteger},
			{"a real", real, stmt.TypeReal},
			{"a text", text, stmt.TypeText},
			{"a blob", blob, stmt.TypeBlob},
			{"sum of text", agg(stmt.AggSum, text), 0},
			{"sum of blobs", agg(stmt.AggSum, blob), 0},
			{"sum of integers", agg(stmt.AggSum, integer), stmt.TypeInteger},
			{"sum of reals", agg(stmt.AggSum, real), stmt.TypeReal},
			{"average of integers", agg(stmt.AggAvg, integer), stmt.TypeReal},
			{"average of a column", agg(stmt.AggAvg, stmt.Expression{Kind: stmt.ExprColumn}), stmt.TypeReal},
			{"a negated integer", op(stmt.ExprNegate, integer), stmt.TypeInteger},
			{"a negated real", op(stmt.ExprNegate, real), stmt.TypeReal},
			{"a negated sum of a real", op(stmt.ExprNegate, op(stmt.ExprAdd, integer, real)), stmt.TypeReal},
			{"integers added", op(stmt.ExprAdd, integer, integer), stmt.TypeInteger},
			{"integers subtracted", op(stmt.ExprSubtract, integer, integer), stmt.TypeInteger},
			{"integers multiplied", op(stmt.ExprMultiply, integer, integer), stmt.TypeInteger},
			{"integers divided", op(stmt.ExprDivide, integer, integer), stmt.TypeInteger},
			{"a real on the left", op(stmt.ExprAdd, real, integer), stmt.TypeReal},
			{"a real on the right", op(stmt.ExprDivide, integer, real), stmt.TypeReal},
			{"two reals", op(stmt.ExprMultiply, real, real), stmt.TypeReal},
			{"a real deep on the left", op(stmt.ExprSubtract, op(stmt.ExprMultiply, integer, real), integer), stmt.TypeReal},
			{"a concatenation", op(stmt.ExprConcat, text, text), stmt.TypeText},
			{"lower", call(stmt.FuncLower, text), stmt.TypeText},
			{"hex of a blob", call(stmt.FuncHex, blob), stmt.TypeText},
			{"strftime", call(stmt.FuncStrftime, text), stmt.TypeText},
			{"randomblob", call(stmt.FuncRandomblob, integer), stmt.TypeBlob},
			{"date", stmt.Expression{Kind: stmt.ExprCall, Function: stmt.FuncDate}, stmt.TypeText},
			{"time", stmt.Expression{Kind: stmt.ExprCall, Function: stmt.FuncTime}, stmt.TypeText},
			{"datetime", stmt.Expression{Kind: stmt.ExprCall, Function: stmt.FuncDatetime}, stmt.TypeText},
			{"unixepoch", stmt.Expression{Kind: stmt.ExprCall, Function: stmt.FuncUnixepoch}, stmt.TypeInteger},
			{"julianday", stmt.Expression{Kind: stmt.ExprCall, Function: stmt.FuncJulianday}, stmt.TypeReal},
			{"hex of randomblob", call(stmt.FuncHex, call(stmt.FuncRandomblob, integer)), stmt.TypeText},
			{"a sum with NULL", op(stmt.ExprAdd, integer, null), stmt.TypeInteger},
			{"coalesce of a type and NULL", choose(stmt.FuncCoalesce, null, real, real), stmt.TypeReal},
			{"length", call(stmt.FuncLength, text), stmt.TypeInteger},
			{"round of an integer", call(stmt.FuncRound, integer), stmt.TypeReal},
			{"substr of a blob", choose(stmt.FuncSubstr, blob, integer), stmt.TypeBlob},
			{"abs of a real", call(stmt.FuncAbs, real), stmt.TypeReal},
			{"a cast of text to a blob", call(stmt.FuncCastBlob, text), stmt.TypeBlob},
			{"max of texts", choose(stmt.FuncMax, text, text), stmt.TypeText},
			{"ifnull of texts", choose(stmt.FuncIfnull, text, text), stmt.TypeText},
			{"nullif by its first argument", choose(stmt.FuncNullif, blob, text), stmt.TypeBlob},
			{"iif by its values", choose(stmt.FuncIif, compared, text, text), stmt.TypeText},
			{"iif without an else", choose(stmt.FuncIf, compared, integer), stmt.TypeInteger},
			{"a CASE by its values", op(stmt.ExprCase, compared, integer, compared, null, integer), stmt.TypeInteger},
			{"a CASE with an operand by its values", op(stmt.ExprMatch, text, text, real, text, real), stmt.TypeReal},
			{"arithmetic of one number and a choice of numbers", op(stmt.ExprAdd, real, choose(stmt.FuncCoalesce, integer, real)), stmt.TypeReal},
		} {
			is.Equal(t, c.want, stmt.TypeOf(c.e), c.name)
		}
	})

	t.Run("should give no type where the text does not show one", func(t *testing.T) {
		column := stmt.Expression{Kind: stmt.ExprColumn, Column: stmt.Name{Raw: "v", Value: "v"}}
		parameter := stmt.Expression{Kind: stmt.ExprParameter, Parameter: 1}
		for _, c := range []struct {
			name string
			e    stmt.Expression
		}{
			{"no expression", stmt.Expression{}},
			{"NULL", value(stmt.Null{})},
			{"a column", column},
			{"a parameter", parameter},
			{"a negated column", op(stmt.ExprNegate, column)},
			{"a column on the left", op(stmt.ExprAdd, column, integer)},
			{"a parameter on the right", op(stmt.ExprAdd, real, parameter)},
			{"a text in arithmetic", op(stmt.ExprAdd, text, integer)},
			{"a blob in arithmetic", op(stmt.ExprAdd, integer, blob)},
			{"a function without a type", call(stmt.FuncMax+1, text)},
			{"a comparison", stmt.Expression{Kind: stmt.ExprCompare, Operator: stmt.OpEqual, Operands: []stmt.Expression{integer, integer}}},
			{"EXISTS", stmt.Expression{Kind: stmt.ExprExists, Subquery: 1}},
			{"coalesce of two types", choose(stmt.FuncCoalesce, integer, real)},
			{"coalesce of NULLs", choose(stmt.FuncCoalesce, null, null)},
			{"a CASE of a type and a column", op(stmt.ExprCase, compared, integer, column)},
			{"arithmetic of an integer and a choice of numbers", op(stmt.ExprAdd, integer, choose(stmt.FuncCoalesce, integer, real))},
		} {
			is.Equal(t, stmt.Type(0), stmt.TypeOf(c.e), c.name)
		}
	})
}

func TestDefault_Present(t *testing.T) {
	t.Run("should be present for a literal, an expression, and a default that is not constant, and not for none", func(t *testing.T) {
		is.True(t, !stmt.Default{}.Present())
		is.True(t, stmt.Default{Value: stmt.Null{}}.Present())
		is.True(t, stmt.Default{Value: stmt.Integer(0)}.Present())
		is.True(t, stmt.Default{Expression: stmt.Expression{Kind: stmt.ExprNegate}}.Present())
		is.True(t, stmt.Default{NotConstant: true}.Present())
	})
}

func TestCreateTable_ColumnsError(t *testing.T) {
	check := func(src string) *stmt.CreateTable {
		t.Helper()
		s, err := stmt.Check(src)
		is.NotError(t, err)
		return s.(*stmt.CreateTable)
	}
	message := func(src string) string {
		t.Helper()
		e := check(src).ColumnsError()
		is.True(t, e != nil, src)
		is.Equal(t, sqlerr.CodeError, e.Code)
		is.Equal(t, sqlerr.CodeError, e.ExtendedCode)
		is.Equal(t, -1, e.Offset)
		return e.Message
	}

	t.Run("should give no error for a default that is a literal or an expression", func(t *testing.T) {
		is.True(t, check("create table t (k int primary key, v int default 1, w int default (1), x int default (1 + 1), y text default (lower('A'))) strict, without rowid").ColumnsError() == nil)
	})

	t.Run("should give SQLite's error for a default that is not constant, with the value of the name of its column", func(t *testing.T) {
		is.Equal(t, "default value of column [v] is not constant", message("create table t (k int primary key, v int default (k)) strict, without rowid"))
		is.Equal(t, "default value of column [V w] is not constant", message(`create table t (k int primary key, "V w" int default (?)) strict, without rowid`))
		is.Equal(t, "default value of column [k] is not constant", message("create table t (k int primary key default (exists (select * from u))) strict, without rowid"))
	})

	t.Run("should give the error that comes first in the text, of a column before that of its default", func(t *testing.T) {
		is.Equal(t, "default value of column [v] is not constant", message("create table t (k int primary key, v int default (k), w int default (?)) strict, without rowid"))
		is.Equal(t, "default value of column [v] is not constant", message("create table t (k int primary key, v int default (k), K int) strict, without rowid"))
		is.Equal(t, "duplicate column name: K", message("create table t (k int primary key, K int, v int default (k)) strict, without rowid"))
		is.Equal(t, "duplicate column name: K", message("create table t (k int primary key, K int default (k)) strict, without rowid"))
	})

	t.Run("should count the parameters of the defaults that are not constant", func(t *testing.T) {
		is.Equal(t, 0, check("create table t (k int primary key, v int default (k), w int default (1 + 1)) strict, without rowid").Parameters())
		is.Equal(t, 4, check("create table t (k int primary key default (?), v int default (? + ?), w int default (exists (select * from u where a = ?))) strict, without rowid").Parameters())
	})
}

// checkFails requires that src fails on d with the message want, or succeeds if want is "".
func checkFails(t *testing.T, d *db, src, want string) {
	t.Helper()
	if _, _, err := d.run(src, nil); want == "" {
		is.NotError(t, err, src)
	} else {
		sqliteError(t, src, err, 1, want)
	}
}

func TestMissingError(t *testing.T) {
	t.Run("should name the column that SQLite does, for each operator before and after a missing one", func(t *testing.T) {
		d := open(t)
		d.must("create table t (k int primary key)")
		for _, c := range []struct{ where, want string }{
			// The column of a test for NULL or of LIKE is replaced by that of a later test for NULL.
			{"a is null and b is not null", "b"},
			{"a like null and b is not null", "b"},
			{"a not like 'x' and b is null", "b"},
			{"a like 'x' or b is null", "b"},
			{"a like 'x' and k like 'x' and b is null and k is null", "b"},
			// LIKE does not stop the walk either, but its pattern comes before its column.
			{"a is null and b like 'x'", "a"},
			{"a like 'x' and b like 'x' escape 'y'", "a"},
			{"a is null and b like 'x' and c is null", "c"},
			// Any other operator stops the walk, also the NOT of NOT LIKE.
			{"a like 'x' and b not like 'x'", "a"},
			{"a like 'x' and b = 1", "a"},
			{"a like 'x' and 1 < b", "a"},
			{"a like 'x' and b in (1)", "a"},
			{"a like 'x' and b in (1, 2)", "a"},
			{"a like 'x' and b not in (1, 2)", "a"},
			{"a like 'x' and k = 1 and b is null", "a"},
			{"a = 1 and b is null", "a"},
			{"a in (1, 2) and b is null", "a"},
			{"a not in (1) and b is null", "a"},
			// So does an AND or an OR that comes after it: in parentheses, or as a later side of an OR.
			{"a is null and (b is null and c is null)", "a"},
			{"a is null and (b is null or c is null)", "a"},
			{"a is null or (b is null or c is null)", "a"},
			{"a is null or b is null and c is null", "a"},
			{"a is null and b is null or c is null", "c"},
			{"(a is null and b is null) and (c is null)", "c"},
		} {
			src := "select * from t where " + c.where
			o, s := verify(t, src)
			is.Equal(t, supported, o, src)
			missing := map[string]bool{"a": true, "b": true, "c": true}
			is.Equal(t, "no such column: "+c.want, missingError(s.(*stmt.Select).Where, missing), src)
			checkFails(t, d, src, "no such column: "+c.want)
		}
	})

	t.Run("should name the column that SQLite does, for three operators, joined and grouped in every way", func(t *testing.T) {
		operators := []string{"%v is null", "%v is not null", "%v = 1", "1 < %v", "%v in (1)", "%v in (1, 2)", "%v not in (1)", "%v not in (1, 2)",
			"%v like 'x'", "%v like 'x' escape 'y'", "%v not like 'x'"}
		var shapes []string
		for _, first := range []string{"and", "or"} {
			for _, second := range []string{"and", "or"} {
				shapes = append(shapes, "%v "+first+" %v "+second+" %v", "%v "+first+" (%v "+second+" %v)", "(%v "+first+" %v) "+second+" %v")
			}
		}
		// A table that lacks each set of the three columns.
		var tables []*db
		var missing []map[string]bool
		for set := range 8 {
			columns, without := "k int primary key", map[string]bool{}
			for i, c := range []string{"a", "b", "c"} {
				if set&(1<<i) != 0 {
					without[c] = true
				} else {
					columns += ", " + c + " int"
				}
			}
			d := open(t)
			d.must("create table t (" + columns + ")")
			tables, missing = append(tables, d), append(missing, without)
		}
		stride := 1
		if slow() {
			stride = 10
		}
		for _, shape := range shapes {
			for i := 0; i < len(operators)*len(operators)*len(operators); i += stride {
				a, b, c := operators[i%len(operators)], operators[i/len(operators)%len(operators)], operators[i/len(operators)/len(operators)]
				src := "select * from t where " + fmt.Sprintf(shape, fmt.Sprintf(a, "a"), fmt.Sprintf(b, "b"), fmt.Sprintf(c, "c"))
				s, err := stmt.Check(src)
				is.NotError(t, err, src)
				for j, d := range tables {
					checkFails(t, d, src, missingError(s.(*stmt.Select).Where, missing[j]))
				}
			}
		}
	})
}

func TestWithoutFromError(t *testing.T) {
	t.Run("should name the column that SQLite does, for each operator with each two others as its operands", func(t *testing.T) {
		operators := []string{"%v", "-%v", "%v + %v", "%v || %v", "%v = %v", "%v is null", "%v in (%v)", "%v in (lower('x'))", "%v in (1, %v)",
			"%v not in (%v)", "%v not in (%v, %v)", "%v like %v", "%v like %v escape %v", "%v not like %v", "%v -> '$.a'", "lower(%v)",
			"coalesce(%v, %v)", "nullif(%v, %v)", "max(%v, %v)", "substr(%v, 1, %v)", "cast(%v as text)", "case when %v is null then %v else %v end",
			"case when %v is not null and %v = 1 then %v end", "case when %v in (lower('x')) then %v end", "case %v when %v then %v end",
			"iif(%v is null and %v is null, 1, %v)"}
		fill := func(operator string, operand func() string) string {
			for strings.Contains(operator, "%v") {
				operator = strings.Replace(operator, "%v", operand(), 1)
			}
			return operator
		}
		stride := 1
		if slow() {
			stride = 9
		}
		d := open(t)
		supported := map[string]int{}
		for _, outer := range operators {
			for i := 0; i < 4*len(operators)*len(operators); i += stride {
				// The operands in parentheses or without, which not every operator takes, and with columns or calls of them.
				format := []string{"%v", "(%v)"}[i%2]
				leaf := []string{"c%v", "lower(c%v)"}[i/2%2]
				inner := []string{operators[i/4%len(operators)], operators[i/4/len(operators)]}
				if strings.Count(outer, "%v") == 1 && i/4/len(operators) > 0 {
					// The operator has one operand, which is the first.
					break
				}
				columns, operands := 0, 0
				src := "select " + fill(outer, func() string {
					operands++
					return fmt.Sprintf(format, fill(inner[(operands-1)%2], func() string {
						columns++
						return fmt.Sprintf(leaf, columns)
					}))
				})
				s, err := stmt.Check(src)
				if err != nil {
					continue
				}
				results := s.(*stmt.Select).Results
				for _, c := range s.(*stmt.Select).Columns {
					results = append(results, stmt.ResultColumn{Column: c})
				}
				checkFails(t, d, src, withoutFromError(results))
				supported["outer "+outer]++
				supported["inner "+inner[0]]++
			}
		}
		for _, o := range operators {
			is.True(t, slow() || supported["outer "+o] > 0 && supported["inner "+o] > 0, o)
		}
	})
}

func TestCheckMeaning_selectList(t *testing.T) {
	check := func(t *testing.T, sqls ...string) {
		t.Helper()
		for _, sql := range sqls {
			o, s := verify(t, sql)
			is.Equal(t, supported, o, sql)
			is.True(t, s != nil, sql)
		}
	}

	t.Run("should check aggregate sort keys", func(t *testing.T) {
		check(t, "select g from t group by g order by sum(v + ?) + g desc, g limit ?", "select count(*) from t order by sum(i)", "select count(*) as n from t group by g order by n,g",
			"select k from t where k=(select j from u group by j order by sum(v),j limit 1)",
			"delete from t where k=(select j from u group by j order by sum(max(j)),j limit 1)",
			"select g from t group by g order by max(randomblob(1200))")
	})

	t.Run("should check SELECT with EXISTS alias in ORDER BY", func(t *testing.T) {
		check(t,
			"select exists (select * from u) as e from t order by e",
			"select exists (select k from u where x = ?) as e from t order by e",
			"select exists (select k from u where x = ? limit ?) as e from t order by e",
		)
	})

	t.Run("should check SELECT with ORDER BY alias invariants", func(t *testing.T) {
		check(t,
			"select v + 1 as n, w + 1 as n from t order by n",
			"select v + 1 as n, * from t order by n, w",
			"select *, v + 1 as n from t order by w",
		)
	})

	t.Run("should check SELECT with Results and star scalar subquery", func(t *testing.T) {
		check(t,
			"select v + 1 from t where v = (select * from u where x = 1)",
			"select v, 1 from t where v = (select * from t)",
			"select v + 1 from t where v = (select * from u)",
		)
	})

	t.Run("should check SELECT with Results and expression or EXISTS WHERE", func(t *testing.T) {
		check(t,
			"select v + 1 from t where v + 1 = 2",
			"select *, 1 from t where v + 1 = 2",
			"select v + 1 from t where v = w + 1",
			"select v + 1 from t where exists (select k from u)",
			"select * from t where exists (select k from u)",
			"select * from t where exists (select w, v + 1 from u)",
		)
	})

	t.Run("should check SELECT with Results and subquery LIMIT parameter", func(t *testing.T) {
		check(t,
			"select v + 1 from t where v = (select k from u limit ?)",
			"select v + 1 from t where v = (select kkk from u123 limit ?)",
			"select exists (select k from u where x = 1 limit ?)",
			"select exists (select kk from uu where x = 1 limit ?)",
		)
	})

	t.Run("should check SELECT without FROM with two EXISTS subqueries on one table", func(t *testing.T) {
		check(t,
			"select exists (select a from u), exists (select b from u)",
			"select exists (select a from u), exists (select b from U)",
		)
	})

	t.Run("should skip conditions without a column or literal in anyTable.pools", func(t *testing.T) {
		a := newAnyTable("T", []stmt.Name{{Raw: "v", Value: "v"}})
		where := []stmt.Condition{
			{Operator: stmt.OpExists, Value: stmt.Term{Subquery: 1}},
			{
				Expression: stmt.Expression{Kind: stmt.ExprAdd, Operands: []stmt.Expression{
					{Kind: stmt.ExprColumn, Column: stmt.Name{Raw: "v", Value: "v"}},
					{Kind: stmt.ExprValue, Value: stmt.Integer(1)},
				}},
				Operator: stmt.OpEqual,
				Value:    stmt.Term{Value: stmt.Integer(2)},
			},
			{Column: stmt.Name{Raw: "v", Value: "v"}, Operator: stmt.OpEqual, Value: stmt.Term{Subquery: 1}},
			{
				Column:   stmt.Name{Raw: "v", Value: "v"},
				Operator: stmt.OpEqual,
				Value: stmt.Term{Expression: stmt.Expression{Kind: stmt.ExprAdd, Operands: []stmt.Expression{
					{Kind: stmt.ExprColumn, Column: stmt.Name{Raw: "v", Value: "v"}},
					{Kind: stmt.ExprValue, Value: stmt.Integer(1)},
				}}},
			},
		}
		pools := a.pools(where, nil)
		is.True(t, pools[a.key] == nil)
		for _, pool := range pools {
			for _, v := range pool {
				is.True(t, v != nil)
				_ = literal(v)
			}
		}
	})
}

func TestCheckMeaning_randomblobLimit(t *testing.T) {
	check := func(t *testing.T, sqls ...string) {
		t.Helper()
		for _, sql := range sqls {
			o, s := verify(t, sql)
			is.Equal(t, supported, o, sql)
			is.True(t, s != nil, sql)
		}
	}

	t.Run("should bound randomblob and nested hex while checking lengths around the limit, below 1, and of wrong types", func(t *testing.T) {
		nestedHex9 := strings.Repeat("hex(", 9) + "'a'" + strings.Repeat(")", 9)
		nestedHex10 := strings.Repeat("hex(", 10) + "'a'" + strings.Repeat(")", 10)
		nestedHex12 := strings.Repeat("hex(", 12) + "'a'" + strings.Repeat(")", 12)
		nestedHex28 := strings.Repeat("hex(", 28) + "'a'" + strings.Repeat(")", 28)
		check(t,
			"UPDATE t1 SET x = randomblob(220416100)",
			"UPDATE t1 SET x = randomblob(999)",
			"UPDATE t1 SET x = randomblob(1000)",
			"UPDATE t1 SET x = randomblob(1001)",
			"UPDATE t1 SET x = randomblob(1000000000)",
			"UPDATE t1 SET x = randomblob(1000000001)",
			"UPDATE t1 SET x = hex(randomblob(499))",
			"UPDATE t1 SET x = hex(randomblob(500))",
			"UPDATE t1 SET x = randomblob(1 - 2)",
			"UPDATE t1 SET x = randomblob(w)",
			"UPDATE t1 SET x = randomblob(1 + 2 * 3 + v / 5000000000000000)",
			"SELECT randomblob(220416100)",
			"SELECT randomblob(999), randomblob(1000), randomblob(1001)",
			"SELECT randomblob(1 - 2)",
			"SELECT randomblob(220416100) FROM t",
			"SELECT randomblob(220416100) FROM t WHERE 1 = 1",
			"SELECT v FROM t WHERE randomblob(220416100) = randomblob(220416100)",
			"SELECT randomblob(v) FROM t",
			"SELECT randomblob(1 + 2 * 3 + v / 5000000000000000) FROM t",
			"SELECT randomblob(v) AS r FROM t ORDER BY r",
			"SELECT hex(randomblob(300)) || hex(?) AS r FROM t ORDER BY r",
			"SELECT a, hex(randomblob(300)) || hex(?) AS r FROM t ORDER BY r",
			"SELECT hex(randomblob(300)) || hex(?) AS r, * FROM t ORDER BY r",
			"INSERT INTO t (k) VALUES (1) ON CONFLICT (k) DO UPDATE SET v = randomblob(220416100)",
			"INSERT INTO t (k) VALUES (1) ON CONFLICT (k) DO UPDATE SET v = randomblob(v)",
			"CREATE TABLE t (k int primary key, v blob default (randomblob(950))) strict, without rowid",
			"CREATE TABLE t (k int primary key, v blob default (randomblob(1000))) strict, without rowid",
			"CREATE TABLE t (k int primary key, v blob default (randomblob(1001))) strict, without rowid",
			"CREATE TABLE t (k int primary key, v blob default (randomblob(220416100))) strict, without rowid",
			"CREATE TABLE IF NOT EXISTS t (k int primary key, v blob default (randomblob(220416100))) strict, without rowid",
			"CREATE TABLE t (k int primary key, v text default '"+strings.Repeat("a", 70_000)+"') strict, without rowid",
			"CREATE TABLE t (k int primary key, a text default '"+strings.Repeat("a", 70_000)+"', b blob default (randomblob(220416100))) strict, without rowid",
			"SELECT "+nestedHex9,
			"SELECT "+nestedHex10,
			"UPDATE t SET v = "+nestedHex10,
			"SELECT "+nestedHex10+" AS r FROM t ORDER BY r",
			"SELECT "+nestedHex28,
			"UPDATE t SET v = "+nestedHex28,
			// Wide multi-column queries bounded by exprStepLimit or resultBudget, and ORDER BY / LIMIT
			// queries whose widened or unlimited reference checks exceed resultBudget.
			"SELECT a, b"+strings.Repeat(", randomblob(30000)", 1000)+" FROM t",
			"SELECT a, b"+strings.Repeat(", randomblob(1000)", 1000)+" FROM t",
			"SELECT a, b"+strings.Repeat(", "+nestedHex12, 1000)+" FROM t",
			"SELECT a"+strings.Repeat(", a", 1999)+" FROM t WHERE a = '"+strings.Repeat("a", 5000)+"'",
			"SELECT k FROM t WHERE a = '"+strings.Repeat("a", 600_000)+"' ORDER BY b",
			"SELECT * FROM t WHERE a = '"+strings.Repeat("a", 600_000)+"' ORDER BY k LIMIT 1",
		)
	})

	t.Run("should still verify literal refusals of randomblob below 1 and of wrong types against SQLite", func(t *testing.T) {
		for _, sql := range []string{
			"UPDATE t1 SET x = randomblob(0)",
			"UPDATE t1 SET x = randomblob(-1)",
			"UPDATE t1 SET x = randomblob(1.5)",
			"UPDATE t1 SET x = randomblob('16')",
			"UPDATE t1 SET x = randomblob(null)",
			"UPDATE t1 SET x = randomblob(x'10')",
		} {
			o, _ := verify(t, sql)
			is.Equal(t, notSupported, o, sql)
		}
	})

	t.Run("should bound total result memory at resultBudget while preserving preceding rows", func(t *testing.T) {
		d := open(t)
		d.must("create table t (k int primary key, a int, b int) strict, without rowid")
		for i := range 100 {
			d.must("insert into t values (?, ?, ?)", int64(i), int64(i), int64(i))
		}
		d.stepLimit = exprStepLimit(true, 1002, 100, false)
		d.resultBudget = resultBudget
		_, rows, err := d.run("select a, b"+strings.Repeat(", randomblob(1000)", 1000)+" from t", nil)
		is.Error(t, errBudgetExceeded, err)
		is.True(t, len(rows) > 0 && len(rows) < 100)
	})
}

func TestCheckMeaning_names(t *testing.T) {
	for _, test := range []struct {
		name string
		sqls []string
	}{
		{"should take a parameter in a term that stands for a result column", []string{
			"select a * ?, count(0) from t group by 1",
			"select ? as n from t group by 2, n",
			"select a like ?, a * ? from t order by 1 limit 1",
		}},
		{"should take many conditions in parentheses", []string{"select 1 from t where a = 0" + strings.Repeat(" and (a = 1 and a = 2)", 120)}},
		{"should take an alias for no column of the table, but for one that the statement names", []string{
			"select a + 1 as n from t where '1' = nullif('1', '2') group by n order by n",
			"select 1 from t where a in (select lower(b) as n from u order by n)",
			"delete from t where b is null or m = (select max(n) as m from u group by 1 order by m)",
		}},
		{"should take the error of a name in the values of an insert before one of its ON CONFLICT", []string{
			"insert into t (a) values (a) returning ''",
			"insert into t (a, b) values (b + 1, a) on conflict (a) do update set b = ? where 'x' like 'x%'",
			"insert into t (a, b) values (1, b) on conflict (a) do update set b = max(excluded.a) where b = 1",
		}},
		{"should take the error of a subquery of * for its value", []string{
			"select (select * from t where a = 0)",
			"select 1, (select * from t), (select * from u where a = 0 and b = 0)",
			"select (select * from t where a = 0), c",
		}},
		{"should take a name of two lines", []string{"insert into t (a) values (\"x\ny\") returning ''"}},
		{"should take the error of a HAVING without an aggregate in a subquery", []string{
			"update t set b = 1 where a in (select ? as n from t having a in (1, 2))",
			"select a + ? as n from t where a in (select ? from u having b in (1, 2)) group by n",
			"select 1 as n from t where count(*) = ? or b in (select a from u having a is null) group by n",
			"select a from t where count(*) = 1 group by a having a in (select b from u having b is null)",
			"select 1 from t where a = (select * from t) having a is null",
		}},
		{"should take a text that is no JSON in a subquery", []string{
			"delete from t where a in (select b from t where b -> '$' is null) returning a",
			"delete from t where a = 1 or a in (select 'x' -> '$' from t)",
			"delete from t where a in (1, 2) and n in (select ? as n from t group by n -> '$' limit 1) returning n",
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, sql := range test.sqls {
				o, _ := verify(t, sql)
				is.Equal(t, supported, o, sql)
			}
		})
	}
}

func TestCheckMeaning_misusedAggregate(t *testing.T) {
	t.Run("should match SQLite error precedence between misused aggregate and row value misused in WHERE", func(t *testing.T) {
		for _, sql := range []string{
			"seleCt 0 from A where Count(*)=A And A=(seleCt*from A where A=0 And B=0)",
			"select 0 from A where count(distinct A) = 0 and A = (select * from A where A = 0 and B = 0)",
			"select 0 from A where count(*) = 0 and A = (select * from A where A = 0 and B = 0)",
			"select A from A where max(B) in (select * from A)",
			"select A from A where A in (select * from A) and max(B) = 1",
			"select A from A where max(B) not in (select * from A where A = B)",
			"select A from A group by A having max(max(B)) in (select A from B having A is null)",
			"select 0 from A where A = count(*) and A = (select * from A where A = 0 and B = 0)",
			"select 0 from A where count(*) = A and A = 0 and A = (select * from A where A = 0 and B = 0)",
			"select 0 from A where count(*) + 1 = A and A = (select * from A where A = 0 and B = 0)",
			"select 0 from A where count(*) + A = A and A = (select * from A where A = 0 and B = 0)",
			"select 0 from A where count(*) is null and A = (select * from A where A = 0 and B = 0)",
			"select 0 from A where count(*) is null and A is null and A = (select * from A where A = 0 and B = 0)",
			"select 0 from A where count(*) in (A) and A = (select * from A where A = 0 and B = 0)",
			"select 0 from A where count(*) in (0) and A = (select * from A where A = 0 and B = 0)",
			"select 0 from A where count(*) is null and exists (select * from A where B = 0) and A = (select * from A where A = 0 and B = 0)",
			"select 0 from A where randomblob(count(*) + 1) = A and A = (select * from A where A = 0 and B = 0)",
			"select 0 from A where count(*) in (hex('a')) and A = (select * from A where A = 0 and B = 0)",
			"select 0 from A where count(*) in (hex('a'), lower('a')) and A = (select * from A where A = 0 and B = 0)",
			"select 0 from A where count(*) in (randomblob(1)) and A = (select * from A where A = 0 and B = 0)",
			// Exact aggregate spelling precedence across SELECT, UPDATE, DELETE, and DO UPDATE.
			"select 0 from A where count(*) = 1 and COUNT(*) = 2",
			"select 0 from A where count(*) = COUNT(*)",
			"select 0 from A where count(*) = A and COUNT(*) = 2",
			"select 0 from A where count(*) = A and COUNT(*) is null",
			"select 0 from A where count(*) is null and COUNT(*) is null",
			"select 0 from A where count(*) + 1 = COUNT(*)",
			"select 0 from A where 1 + count(*) = COUNT(*)",
			"select 0 from A where count(*) in (hex('a')) and COUNT(*) is null",
			"select 0 from A where count(*) in (randomblob(1)) and COUNT(*) is null",
			"select 0 from A where count(*) in (hex('a'), lower('a')) and COUNT(*) is null",
			"update A set a = count(*), b = COUNT(*)",
			"update A set a = count(*) + COUNT(*)",
			"update A set a = count(*) + 1 + COUNT(*)",
			"update A set a = 1 where count(*) = 1 and COUNT(*) = 2",
			"update A set a = 1 where count(*) = COUNT(*)",
			"delete from A where count(*) = 1 and COUNT(*) = 2",
			"delete from A where count(*) = COUNT(*)",
			"insert into A values (1, 2) on conflict (a) do update set b = count(*) + COUNT(*)",
			"insert into A values (1, 2) on conflict (a) do update set b = 1 where count(*) = 1 and COUNT(*) = 2",
			"insert into A values (1, 2) on conflict (a) do update set b = 1 where count(*) = COUNT(*)",
			"select count(*) from A where count(*) = 1",
			"select min(a) from A where MAX(a) = 1",
			"select min(a) from A where min(max(a)) = 1",
			// The walk stops at a CAST, at an AND or an OR in parentheses, and at the AND of a later side of an OR.
			"update A set a = coalesce(count(*), cast(max(b) as int))",
			"update A set a = coalesce(count(*), abs(max(b)))",
			"update A set a = 1 where count(*) is null and cast(max(b) as int) = 1",
			"update A set a = 1 where count(*) is null and max(b) is null and a is null",
			"update A set a = 1 where count(*) is null and (max(b) is null and a is null)",
			"update A set a = 1 where count(*) is null and (max(b) is null or a is null)",
			"delete from A where count(*) is null or (max(b) is null or a is null)",
			"delete from A where count(*) is null or max(b) is null and a is null",
			"delete from A where count(*) is null or max(b) is null",
			"select a from A where count(*) is null and (max(b) is null and a is null)",
			"select a from A group by a having max(max(b)) is null and (min(max(b)) is null and a is null)",
			"select a from A group by a having max(max(b)) is null and min(max(b)) is null and a is null",
			"select a from A group by a having max(max(b)) in (lower('x')) and min(max(b)) is null",
			"select a from A group by a having max(max(b)) is null or min(max(b)) is null and a is null",
		} {
			o, s := verify(t, sql)
			is.Equal(t, supported, o, sql)
			is.True(t, s != nil, sql)
		}
		for _, sql := range []string{
			"select count(*) from A where count(*) = 1 and COUNT(*) = 2",
			"select min(a) from A where min(a) = 1 and min(a) = 2",
		} {
			o, _ := verify(t, sql)
			is.Equal(t, notSupported, o, sql)
		}
	})

	t.Run("should account for oversized EXISTS result lists in SELECT, UPDATE, and DELETE", func(t *testing.T) {
		var cols []string
		for i := range 45 {
			cols = append(cols, fmt.Sprintf("c%d", i))
		}
		stars := strings.TrimSuffix(strings.Repeat("*, ", 45), ", ")
		colList := strings.Join(cols, ", ")
		setList := strings.Join(cols, " = 0, ") + " = 0"
		for _, sql := range []string{
			fmt.Sprintf("select %s from t where count(*) = 0 and exists (select %s from t)", colList, stars),
			fmt.Sprintf("select %s, exists (select %s from t) from t where count(*) = 0", colList, stars),
			fmt.Sprintf("update t set %s where count(*) = 0 and exists (select %s from t)", setList, stars),
			fmt.Sprintf("update t set %s where count(*) is null and exists (select %s from t)", setList, stars),
			fmt.Sprintf("update t set %s where exists (select %s from t) and count(*) = 0", setList, stars),
			fmt.Sprintf("delete from t where count(*) = 0 and exists (select %s from t) returning %s", stars, colList),
			fmt.Sprintf("delete from t where count(*) is null and exists (select %s from t) returning %s", stars, colList),
			fmt.Sprintf("delete from t where exists (select %s from t) and count(*) = 0 returning %s", stars, colList),
		} {
			o, s := verify(t, sql)
			is.Equal(t, supported, o, sql)
			is.True(t, s != nil, sql)
		}
	})
}

func TestNamesError(t *testing.T) {
	t.Run("should give with RowsError what SQLite gives for each insert of up to four rows of constants, of a value for each row, of a CAST, and of names, of one or two values", func(t *testing.T) {
		values := []string{"1", "lower('a')", "randomblob(1)", "nosuch", "1, 2", "1, randomblob(1)", "nosuch, 2", "cast(1 as int)", "2, cast('a' as blob)", "cast(1 as int) + 1"}
		d, empty := open(t), open(t)
		d.must("create table t (k any primary key, v any) strict, without rowid")
		n := 0
		var visit func(rows []string)
		visit = func(rows []string) {
			if len(rows) > 0 {
				src := "insert into t values (" + strings.Join(rows, "), (") + ")"
				s, err := stmt.Check(src)
				is.NotError(t, err)
				insert := s.(*stmt.Insert)
				d.must("begin")
				_, _, got := d.run(src, nil)
				d.must("rollback")
				want := ""
				if e := insert.RowsError(); e != nil {
					want = e.Message
				} else if want = firstValueColumn(insert); want == "" && len(insert.Values) == 1 {
					want = "table t has 2 columns but 1 values were supplied"
				}
				if want != "" {
					sqliteError(t, src, got, 1, want)
				} else if got != nil && !strings.Contains(got.Error(), "UNIQUE constraint failed") {
					t.Fatalf("%q: %v", src, got)
				}
				// SQLite gives the error of RowsError without the table too.
				_, _, without := empty.run(src, nil)
				if insert.RowsError() == nil {
					want = "no such table: t"
				}
				sqliteError(t, src, without, 1, want)
				n++
			}
			if len(rows) == 4 {
				return
			}
			for _, v := range values {
				visit(append(slices.Clone(rows), v))
			}
		}
		visit(nil)
		is.Equal(t, 10+10*10+10*10*10+10*10*10*10, n)
	})

	t.Run("should give too many columns for a row of more than 2,000 values, as SQLite does", func(t *testing.T) {
		wide := strings.Repeat("1, ", 2000)
		d := open(t)
		d.must("create table t (k any primary key) strict, without rowid")
		for _, c := range []struct {
			rows    string
			rowsErr bool
		}{
			{"(" + wide + "1), (1)", true},
			{"(" + wide + "1), (randomblob(1))", false},
			{"(randomblob(1)), (" + wide + "1)", false},
			{"(randomblob(1)), (" + wide + "1), (" + wide + "1)", true},
			{"(nosuch), (" + wide + "randomblob(1))", false},
		} {
			src := "insert into t values " + c.rows
			s, err := stmt.Check(src)
			is.NotError(t, err)
			insert := s.(*stmt.Insert)
			is.Equal(t, c.rowsErr, insert.RowsError() != nil)
			if !c.rowsErr {
				is.Equal(t, "too many columns in result set", firstValueColumn(insert))
			}
			_, _, got := d.run(src, nil)
			sqliteError(t, c.rows[len(c.rows)-20:], got, 1, "too many columns in result set")
		}
	})
}

// tokenKinds are the kinds of the tokens of src other than spaces and comments.
func tokenKinds(src string) []token.Kind {
	var kinds []token.Kind
	for _, tk := range token.Tokens(src) {
		if tk.Kind != token.Space && tk.Kind != token.Comment {
			kinds = append(kinds, tk.Kind)
		}
	}
	return kinds
}
