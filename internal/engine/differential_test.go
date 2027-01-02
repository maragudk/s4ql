package engine_test

import (
	"cmp"
	"context"
	"database/sql"
	_ "embed"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"hash/crc32"
	"hash/fnv"
	"io"
	"log/slog"
	"maps"
	"math"
	"math/rand/v2"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/coretest"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/host"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sim"
	"maragu.dev/s4ql/internal/sql/corpus"
	sqloracle "maragu.dev/s4ql/internal/sql/oracle"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/sqlite"
	"maragu.dev/s4ql/internal/sqlite/clockvfs"
	"maragu.dev/s4ql/internal/sqlite/fixedrandom"
	"maragu.dev/s4ql/internal/store"
	"maragu.dev/s4ql/internal/store/simstore"
	"maragu.dev/s4ql/internal/testshard"
)

var (
	seed      = flag.Uint64("seed", 0, "first seed of the sequences of statements of TestDifferential, each with the profile of its seed, in place of the seeds of each profile")
	sequences = flag.Int("sequences", 40, "sequences of statements of each profile of TestDifferential, and twice as many of some: see sequencesOf")
	length    = flag.Int("length", 48, "statements in each sequence of TestDifferential")
	scanAll   = flag.Bool("scanall", false, "read every row of its table in each query of TestDifferential and FuzzDifferential_core, and not the rows by the key")
	// buffers replays a failure that depends on where an instance holds its rows: a test that fails
	// logs the seed of each of its instances.
	buffers = flag.Uint64("buffers", 0, "seed of the sizes of the buffers of every instance of the tests, or 0 for a seed that each instance draws")
)

// atDefault reports whether each flag of names has its default value, for which the pinned numbers
// hold.
func atDefault(names ...string) bool {
	for _, name := range names {
		if f := flag.Lookup(name); f.Value.String() != f.DefValue {
			return false
		}
	}
	return true
}

// slow reports whether the tests run with -short, the race detector, or the address sanitizer, which
// make them several times slower: the tests of many sequences then run a tenth of them.
func slow() bool {
	return testing.Short() || raceEnabled || asanEnabled
}

// answer of a statement: what is compared between the engine and SQLite.
type answer struct {
	// err is SQLite's error as "code/extended: message", "not supported", "no statement",
	// [wrongArguments], or "".
	err string
	// message of the engine's error, which is not compared with SQLite.
	message string
	// offset of SQLite's error, or of the engine's, as [sqlerr.Error] has it, and 0 for another
	// error. It is not in the text of the answer: SQLite does not give the same offset on every
	// connection, so only the tests that know it compare it, such as pin, which compares the
	// answers of a fresh connection to SQLite and of the engine after the same statements.
	offset int
	// columns of a query, each as its name and declared type, and its rows, each as its values.
	columns string
	rows    []string
	// null reports whether a value of the rows is NULL. It is not in the text of the answer, which
	// holds each NULL.
	null bool
	// access of the rows of a query of the engine, as [engine.Rows.Access] gives it, or nil. It is not in
	// the text of the answer.
	access *engine.Access
	// eval is the engine's evaluation error of arithmetic, or nil. It is not in the text of the answer.
	eval *expr.Error
	// dflt is the engine's evaluation error of the default of a column that an insert leaves out, or
	// nil. It is not in the text of the answer.
	dflt *engine.DefaultError
	// result is the engine's result of the statement, or the zero value. It is not in the text of the
	// answer.
	result engine.Result
	// open is whether the statement leaves the order of its rows open, as [stmttest.OrderedAtRandom] says.
	open bool
	// before holds the rows that a query of the engine gave before it failed, each as its values, and
	// is nil for every other answer. It is not in the text of the answer.
	before []string
}

// String of the answer, which is what the tests compare between the engine and SQLite: its error, or
// its columns and its rows in their order, each in quotes. The rows of a statement that leaves their
// order open come in the order of their texts instead: so two answers of it have one text only if they
// have the same rows the same number of times.
func (a answer) String() string {
	if a.err != "" {
		return a.err
	}
	rows := a.rows
	if a.open {
		rows = slices.Sorted(slices.Values(rows))
	}
	return fmt.Sprintf("columns %q, rows %q", a.columns, slices.Concat([]string{}, rows))
}

// standing is the time at which the clock of every instance and of every oracle of the tests stands
// until a test sets it, so that strftime of 'now' gives one text in both.
var standing = time.Date(2026, 12, 3, 12, 34, 56, 789_000_000, time.UTC)

// clock of the tests, which stands at the time that a test sets, or moves by step after each read,
// and counts its reads. A clock that moves within statements gives at at the first read of each
// statement, and a millisecond more at each later read of the statement, without moving at, so that
// a statement that reads the clock twice gives two times where SQLite, whose clock stands at at,
// gives one.
type clock struct {
	mu    sync.Mutex
	at    time.Time
	step  time.Duration
	reads int
	// within makes the clock move within statements, and later counts the reads of the statement
	// after its first, or is -1 before its first.
	within bool
	later  int
}

// moveWithin statements from now on: see [clock].
func (c *clock) moveWithin() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.within, c.later = true, -1
}

// statement starts, which [engine.Options.OnStatement] calls.
func (c *clock) statement() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.later = -1
}

// tick the clock by step after each read from now on.
func (c *clock) tick(step time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.step = step
}

// set the clock to at.
func (c *clock) set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = at
}

// read the clock.
func (c *clock) read() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads++
	if c.within {
		c.later++
		return c.at.Add(time.Duration(c.later) * time.Millisecond)
	}
	at := c.at
	c.at = c.at.Add(c.step)
	return at
}

// count of the reads of the clock.
func (c *clock) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads
}

// randomness of the tests, which gives the bytes of [fixedrandom.Fill], those of the randomblob of
// every oracle, until it counts: then the bytes of each draw are its number, little-endian, over and
// over, so that two draws differ. It counts its draws and the bytes that they gave.
type randomness struct {
	mu       sync.Mutex
	counting bool
	draws    int
	bytes    int
	// panics is the number of the draw that panics, or 0.
	panics int
}

// count the draws from now on, with bytes of their number: see [randomness].
func (r *randomness) count() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.counting = true
}

// fill p with the bytes of the next draw.
func (r *randomness) fill(p []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.draws++
	r.bytes += len(p)
	if r.draws == r.panics {
		panic("the draw that the test panics at")
	}
	if !r.counting {
		fixedrandom.Fill(p)
		return
	}
	for i := range p {
		p[i] = byte(uint64(r.draws) >> (8 * (i % 8)))
	}
}

// drawn is the number of draws and of their bytes.
func (r *randomness) drawn() (int, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.draws, r.bytes
}

// clocked is a host whose wall clock is c, and whose random bytes r gives.
type clocked struct {
	host.Host
	c *clock
	r *randomness
}

func (h clocked) Wall() time.Time {
	return h.c.read()
}

func (h clocked) Random(p []byte) {
	h.r.fill(p)
}

// oracle is SQLite, on a database in memory, which runs the statements that the engine runs.
type oracle struct {
	c *sqlite.Conn
	// vfs of c, whose clock gives SQLite's 'now', which stands at [standing] until a test sets it.
	vfs *clockvfs.VFS
	// counts gives SQLite's count of changes and its last insert rowid.
	counts *sqlite.Stmt
	// limit is the length limit of c, 0 for SQLite's default.
	limit int
	// filled holds the tables, folded, that held a row when the write transaction that is open began,
	// and that it has not dropped since, for [oracle.addState].
	filled map[string]bool
	// ran holds the statements of the transaction that is open, each with the time of its run, for
	// [oracle.restore].
	ran []ranStatement
	// now is the time of the clock of vfs.
	now time.Time
	// judged is the text of the statement that is judged, whose names decide which columns a scan can do without, or "".
	judged string
	// unnamed holds the marks for the text unnamedIn, reusable by [oracle.markUnnamed] while the column names match.
	unnamedIn string
	unnamed   map[string][]stmttest.TableColumn
	// twin, if not nil, runs every statement too, on tables that were created with every column that c
	// added: see [oracle.follow].
	twin *oracle
	// reals makes the models hold the columns of type REAL, as [stmttest.JoinTable.Reals] says.
	reals bool
	// asIntegers is set while a model reads a REAL or a BLOB column as one of integers: see [modelRefuses].
	asIntegers bool
	// asked is set while a test asks the models about a refusal that s4ql did not give: see [stmttest.JoinOutcome.Asked].
	asked bool
	// y counts the excuses of [judgeText], and is nil where nothing counts them.
	y tally
	// unknown is what [oracle.disagrees] says of the last answer that a model judged.
	unknown string
	// planned has a sum of integers overflow in SQLite's order of the rows alone, and not in any as [stmttest.AnyOrder]
	// writes it.
	planned bool
	// plain has SQLite store a -0.0 in a REAL column, as it does itself.
	plain bool
	// tied are the offsets of the sums of the text tiedIn whose ORDER BY in the call can tie: see [oracle.sumsOf].
	tied   map[int]bool
	tiedIn string
	// zeroed is the statement whose zeros [pair.step] or [run.sums] has judged, or "", and engine the last answer of the engine to it.
	zeroed string
	engine *answer
}

// ranStatement is a statement that an [oracle] ran, with its arguments and the time of its clock.
type ranStatement struct {
	src  string
	args []any
	at   time.Time
}

// lengthLimit of SQLite, n bytes, 0 for SQLite's default.
func (o *oracle) lengthLimit(t testing.TB, n int) {
	t.Helper()
	o.limit = n
	if n == 0 {
		n = math.MaxInt32
	}
	is.NotError(t, o.c.SetLengthLimit(n))
	if o.twin != nil {
		o.twin.lengthLimit(t, o.limit)
	}
}

// unlimited runs src with args as [oracle.run] does, without the length limit, for a query of a test
// itself, such as the rows of a select in another order, which SQLite sorts with a record of its own
// under the limit.
func (o *oracle) unlimited(t testing.TB, src string, args ...any) answer {
	t.Helper()
	if o.limit == 0 {
		return o.run(t, src, args...)
	}
	limit := o.limit
	o.lengthLimit(t, 0)
	defer o.lengthLimit(t, limit)
	return o.run(t, src, args...)
}

func newOracle(t testing.TB) *oracle {
	t.Helper()
	vfs, err := clockvfs.New(standing)
	is.NotError(t, err)
	c, err := sqlite.OpenVFS(":memory:", vfs.Name())
	is.NotError(t, err)
	is.NotError(t, c.AddTestRandomblob())
	counts, err := c.Prepare("select changes(), last_insert_rowid()")
	is.NotError(t, err)
	o := &oracle{c: c, vfs: vfs, counts: counts, now: standing}
	testshard.Cleanup(t, o.close)
	return o
}

// close the database of the oracle. Closing it again does nothing.
func (o *oracle) close() {
	if o.twin != nil {
		o.twin.close()
	}
	_ = o.counts.Finalize()
	// A connection that does not close may still read the clock of its VFS, which is then kept.
	if o.c.Close() == nil {
		_ = o.vfs.Close()
	}
}

// setClock of SQLite to at, which its 'now' gives from the next step of a statement.
func (o *oracle) setClock(at time.Time) {
	o.vfs.Set(at)
	o.now = at
	if o.twin != nil {
		o.twin.setClock(at)
	}
}

// changes is SQLite's count of changes, and rowid its last insert rowid.
func (o *oracle) changes(t testing.TB) (changes, rowid int64) {
	t.Helper()
	ok, err := o.counts.Step()
	is.NotError(t, err)
	is.True(t, ok)
	changes, rowid = o.counts.ColumnInt64(0), o.counts.ColumnInt64(1)
	is.NotError(t, o.counts.Reset())
	return changes, rowid
}

// setChanges of SQLite to n without changing its last insert rowid: by an insert of n rows into a
// temporary table WITHOUT ROWID, after a delete of its rows, also in a read-only transaction.
func (o *oracle) setChanges(t testing.TB, n int64) {
	t.Helper()
	if changes, _ := o.changes(t); changes == n {
		return
	}
	if only := o.unlimited(t, "pragma query_only"); slices.Equal(only.rows, []string{"1"}) {
		is.NotError(t, o.c.Exec("pragma query_only = 0"))
		defer func() { is.NotError(t, o.c.Exec("pragma query_only = 1")) }()
	}
	is.Equal(t, "", o.unlimited(t, "create temp table if not exists s4ql_changes (x int primary key) without rowid").err)
	is.Equal(t, "", o.unlimited(t, "delete from temp.s4ql_changes").err)
	q := "with recursive c(x) as (select 1 union all select x + 1 from c where x < ?1) insert into temp.s4ql_changes select x from c where ?1 > 0"
	is.Equal(t, "", o.unlimited(t, q, n).err, q)
	changes, _ := o.changes(t)
	is.Equal(t, n, changes, "SQLite's count of changes")
}

// prepare src, and finalize its statement without a step, so that nothing changes. It gives SQLite's
// error, or nil. Any other error fails the test.
func (o *oracle) prepare(t testing.TB, src string) *sqlite.Error {
	t.Helper()
	s, _, err := o.c.PrepareFirst(src)
	var se *sqlite.Error
	if errors.As(err, &se) {
		return se
	}
	if err != nil {
		t.Fatalf("%q: SQLite gives %v, which is not one of its errors", src, err)
	}
	if s != nil {
		_ = s.Finalize()
	}
	return nil
}

// sqliteText of an error of the binding.
func sqliteText(t testing.TB, err error) string {
	t.Helper()
	var se *sqlite.Error
	if !errors.As(err, &se) {
		t.Fatalf("SQLite gives %v, which is not one of its errors", err)
	}
	return fmt.Sprint(se.Code.Primary(), "/", int(se.Code), ": ", se.Message)
}

// sqliteAnswer of an error of the binding, with its offset.
func sqliteAnswer(t testing.TB, err error) answer {
	t.Helper()
	a := answer{err: sqliteText(t, err)}
	var se *sqlite.Error
	if errors.As(err, &se) {
		a.offset = se.Offset
	}
	return a
}

// run the statement of src for s4ql's order, as [stmttest.Unserved] writes it, so that a comparison
// that calls randomblob serves SQLite's access no more than s4ql's, and computes its value for each
// row that reaches it: as [oracle.runAsWritten] runs it, with the offset of an error in src. A statement in which the order
// of the rows decides the sign of a zero has s4ql's error, and does not run.
func (o *oracle) run(t testing.TB, src string, args ...any) answer {
	t.Helper()
	if o.opensZero(t, src, args) {
		return answer{err: openZero}
	}
	text, at := stmttest.Unserved(src)
	a := o.runAsWritten(t, text, args...)
	if a.offset > 0 {
		a.offset = at(a.offset)
	}
	o.follow(t, src, args, a)
	return a
}

// runAsWritten runs the statement of src, as sqlite3_prepare_v2 and sqlite3_step run it, with args
// bound to its parameters by position: each an int64, a float64, a string, a []byte, or nil. SQLite can
// roll a transaction back with a write of a row that is too big, where s4ql takes back the statement
// alone, and [oracle.restore] then brings the transaction back.
func (o *oracle) runAsWritten(t testing.TB, src string, args ...any) answer {
	t.Helper()
	open := !o.c.Autocommit()
	a := o.step(t, src, args)
	switch {
	case open && a.err == tooBig && o.c.Autocommit():
		o.restore(t)
	case o.c.Autocommit():
		o.ran = nil
	case a.err == "":
		o.ran = append(o.ran, ranStatement{src: src, args: args, at: o.now})
	}
	return a
}

// restore the transaction that SQLite rolled back with a statement that failed: run its statements again,
// each at its time and without a length limit, under which they all ran, and set the count of changes to what it was after the failure. The bytes of randomblob
// are the same for every call.
func (o *oracle) restore(t testing.TB) {
	t.Helper()
	changes, _ := o.changes(t)
	now, limit := o.now, o.limit
	o.limit = 0
	is.NotError(t, o.c.SetLengthLimit(math.MaxInt32))
	for _, r := range o.ran {
		o.vfs.Set(r.at)
		if a := o.step(t, r.src, r.args); a.err != "" {
			t.Fatalf("%q: SQLite gives %v when it runs the transaction again", r.src, a)
		}
	}
	o.vfs.Set(now)
	o.limit = limit
	is.NotError(t, o.c.SetLengthLimit(cmp.Or(limit, math.MaxInt32)))
	is.True(t, !o.c.Autocommit(), "the transaction is open again")
	o.setChanges(t, changes)
}

// step is [oracle.runAsWritten] without the restoring of a transaction. A sum of integers whose order nothing settles
// overflows where it does in some order of its rows, unless planned is set.
//
// SQLite refuses a -0.0 in a REAL column of a table that it creates here, as s4ql does: see
// [stmttest.NegativeZeroChecks]. The error is s4ql's own, so it leaves the count of changes as it was.
func (o *oracle) step(t testing.TB, src string, args []any) (a answer) {
	t.Helper()
	written := src
	before, _ := o.changes(t)
	if text := stmttest.NegativeZeroChecks(src); !o.plain && text != src && o.prepare(t, src) == nil {
		src = text
		is.NotError(t, o.c.SetLengthLimit(math.MaxInt32))
		defer func() { is.NotError(t, o.c.SetLengthLimit(cmp.Or(o.limit, math.MaxInt32))) }()
	}
	s, _, err := o.c.PrepareFirst(src)
	if err != nil {
		return sqliteAnswer(t, err)
	}
	if s == nil {
		return answer{err: "no statement"}
	}
	var columns []string
	for i := range s.ColumnCount() {
		columns = append(columns, s.ColumnName(i)+" "+s.ColumnDeclType(i))
	}
	tied := o.tied
	if src != o.tiedIn {
		tied = nil
	}
	if text := stmttest.AnyOrder(src, tied); !o.planned && text != src {
		// The text can have too many columns or parameters then, and runs as it is.
		if summed, _, err := o.c.PrepareFirst(text); err == nil {
			_ = s.Finalize()
			s = summed
		}
	}
	defer func() { _ = s.Finalize() }()
	for j, a := range args {
		var err error
		switch a := a.(type) {
		case int64:
			err = s.BindInt64(j+1, a)
		case float64:
			err = s.BindDouble(j+1, a)
		case string:
			err = s.BindText(j+1, a)
		case []byte:
			err = s.BindBlob(j+1, a)
		case nil:
			err = s.BindNull(j + 1)
		default:
			t.Fatalf("%q: an argument of type %T for SQLite", src, a)
		}
		if err != nil {
			return sqliteAnswer(t, err)
		}
	}
	a.columns, a.open = strings.Join(columns, ", "), stmttest.OrderedAtRandom(src)
	for {
		ok, err := s.Step()
		if se, failed := errors.AsType[*sqlite.Error](err); failed {
			if column, ok := stmttest.NegativeZeroColumn(se.Message); ok {
				_ = s.Finalize()
				o.setChanges(t, before)
				table, _ := o.columns(t, stmttest.WrittenTable(written))
				return answer{err: fmt.Sprintf("%v for the REAL column %v.%v", engine.ErrNegativeZero, table, column)}
			}
		}
		if err != nil {
			return sqliteAnswer(t, err)
		}
		if !ok {
			return a
		}
		values := make([]string, s.ColumnCount())
		for i := range values {
			switch typ := s.ColumnType(i); typ {
			case sqlite.TypeInteger:
				values[i] = fmt.Sprint(s.ColumnInt64(i))
			case sqlite.TypeFloat:
				values[i] = realText(s.ColumnDouble(i))
			case sqlite.TypeText:
				values[i] = strconv.Quote(stmttest.WithoutNegativeZeroChecks(s.ColumnText(i)))
			case sqlite.TypeBlob:
				values[i] = blobText(s.ColumnBlob(i))
			case sqlite.TypeNull:
				values[i], a.null = "null", true
			default:
				t.Fatalf("SQLite gives a value of type %v", typ)
			}
		}
		a.rows = append(a.rows, strings.Join(values, ","))
	}
}

// state of the database in SQLite: each table, in the order of the names as bytes, with its
// columns, as [columnText] gives them, and its rows in the order of its primary key.
func (o *oracle) state(t testing.TB) string {
	t.Helper()
	s, err := o.c.Prepare("select name from sqlite_schema where type = 'table' order by name collate binary")
	is.NotError(t, err)
	var names []string
	for {
		ok, err := s.Step()
		is.NotError(t, err)
		if !ok {
			break
		}
		names = append(names, s.ColumnText(0))
	}
	is.NotError(t, s.Finalize())
	var b strings.Builder
	for _, name := range names {
		_, columns := o.columns(t, name)
		var cs, key []string
		for _, c := range columns {
			cs = append(cs, columnText(c.Name, c.Type, c.Nullable, o.defaultText(t, c.Type, c.Default)))
		}
		var names []string
		for _, i := range stmttest.KeyOf(columns) {
			key, names = append(key, stmttest.Quote(columns[i].Name)), append(names, columns[i].Name)
		}
		cs = append(cs, keyText(names)...)
		// In the order of the key, as the state of the engine is: without ORDER BY, SQLite reads the
		// rows in the order of an index, where one holds every column of the table.
		a := o.run(t, "select * from "+stmttest.Quote(name)+" order by "+strings.Join(key, ", "))
		fmt.Fprintf(&b, "%v (%v): %v\n", name, strings.Join(cs, ", "), strings.Join(a.rows, " "))
	}
	b.WriteString(o.indexes(t))
	for _, name := range names {
		b.WriteString(o.foreignKeys(t, name))
	}
	return b.String()
}

// foreignKeys of the table in SQLite, as [engine.ForeignKeysText] writes them, with the names of the parent
// and its columns as the parent has them.
func (o *oracle) foreignKeys(t testing.TB, table string) string {
	t.Helper()
	s, err := o.c.Prepare(`select f.id, f."from", p.name, c.name, f.on_delete, f.on_update from pragma_foreign_key_list(?1) f, sqlite_schema p, pragma_table_info(p.name) c
		where p.type = 'table' and p.name = f."table" collate nocase and c.name = f."to" collate nocase order by f.id, f.seq`)
	is.NotError(t, err)
	defer func() { is.NotError(t, s.Finalize()) }()
	is.NotError(t, s.BindText(1, table))
	var lines, from, to []string
	last, end := int64(-1), ""
	add := func() {
		if last >= 0 {
			lines = append(lines, fmt.Sprintf("%v (%v) references "+end, table, strings.Join(from, ", "), strings.Join(to, ", ")))
		}
	}
	for {
		ok, err := s.Step()
		is.NotError(t, err)
		if !ok || s.ColumnInt64(0) != last {
			add()
			from, to = nil, nil
		}
		if !ok {
			slices.Sort(lines)
			return strings.Join(lines, "")
		}
		last, end = s.ColumnInt64(0), strings.ReplaceAll(s.ColumnText(2), "%", "%%")+" (%v) "+s.ColumnText(4)
		if s.ColumnText(5) != "NO ACTION" {
			end += " ON UPDATE " + s.ColumnText(5)
		}
		end += "\n"
		from, to = append(from, s.ColumnText(1)), append(to, s.ColumnText(3))
	}
}

// keyText of a table in the text of a state: the names of the columns of its primary key, in the order
// of the key, or nothing for a key of one column.
func keyText(names []string) []string {
	if len(names) < 2 {
		return nil
	}
	return []string{"KEY " + strings.Join(names, " ")}
}

// keyNames of the table: the names of the columns of its primary key, in the order of the key.
func keyNames(ct *s4qlpb.CreateTable) []string {
	var names []string
	for _, i := range ct.GetPrimaryKey() {
		names = append(names, ct.GetColumns()[i].GetName())
	}
	return names
}

// columnText of a column of a table in the text of a state: its name and its declared type, NULL
// after them if it takes NULL, and DEFAULT and the text of the value of its default, dflt, as
// [valueText] writes it, if it has one, where dflt is not "".
func columnText(name, typ string, nullable bool, dflt string) string {
	text := name + " " + typ
	if nullable {
		text += " NULL"
	}
	if dflt != "" {
		text += " DEFAULT " + dflt
	}
	return text
}

// defaultText of a column of the declared type typ whose default SQLite keeps as the text dflt, or ""
// for none: the value that SQLite gives the literal, as [oracle.run] writes it, which is what an
// insert that leaves the column out stores. A default that is an expression, which SQLite keeps as the text between its
// parentheses, is the tree that the statement pass reads from that text, as [stmttest.DefaultExpression] gives it and [expressionTree] writes
// it, and not its value: the values that it gives are those of the rows of a state.
func (o *oracle) defaultText(t testing.TB, typ, dflt string) string {
	t.Helper()
	if dflt == "" {
		return ""
	}
	if e, ok := stmttest.DefaultExpression(typ, dflt); ok {
		return expressionTree(t, e)
	}
	a := o.run(t, "select "+dflt)
	if a.err != "" || len(a.rows) != 1 {
		t.Fatalf("SQLite gives %v for the default %q", a, dflt)
	}
	return a.rows[0]
}

// defaultOf a column of the commit format: the text of its default, a literal as [valueText] writes
// it and the tree of an expression as [engine.TreeText] does, or "" if it has none.
func defaultOf(t testing.TB, c *s4qlpb.Column) string {
	t.Helper()
	return engine.DefaultText(c, func(v *s4qlpb.Value) string { return valueText(t, v) })
}

// expressionTree of the expression e of a default, as the statement pass gives it, in the text that
// [engine.TreeText] gives the tree of the commit format for it.
func expressionTree(t testing.TB, e stmt.Expression) string {
	t.Helper()
	of := make([]string, len(e.Operands))
	for i, o := range e.Operands {
		of[i] = expressionTree(t, o)
	}
	switch e.Kind {
	case stmt.ExprValue:
		switch v := e.Value.(type) {
		case stmt.Integer:
			return fmt.Sprint(int64(v))
		case stmt.Real:
			return realText(float64(v))
		case stmt.Text:
			return strconv.Quote(string(v))
		case stmt.Blob:
			return blobText(v)
		case stmt.Null:
			return "null"
		}
		t.Fatalf("a default with a literal of type %T", e.Value)
	case stmt.ExprNegate:
		return "-(" + of[0] + ")"
	case stmt.ExprCall:
		if e.Function.Current() {
			return e.Function.String() + "()"
		}
		return e.Function.Call(of...)
	case stmt.ExprAdd, stmt.ExprSubtract, stmt.ExprMultiply, stmt.ExprDivide, stmt.ExprConcat:
		return "(" + of[0] + " " + e.Kind.String() + " " + of[1] + ")"
	case stmt.ExprCompare:
		return of[0] + " " + e.Operator.String() + " " + of[1]
	case stmt.ExprIsNull:
		return of[0] + " " + e.Operator.String()
	case stmt.ExprIn:
		return of[0] + " " + e.Operator.String() + " (" + strings.Join(of[1:], ", ") + ")"
	case stmt.ExprAnd:
		return strings.Join(of, " and ")
	case stmt.ExprCase:
		return engine.CaseText("case", of)
	case stmt.ExprMatch:
		return engine.CaseText("case "+of[0], of[1:])
	}
	t.Fatalf("a default with a node of kind %v", int(e.Kind))
	return ""
}

// errText of an error of the engine, as [answer] has it. Any other error fails the test.
func errText(t testing.TB, src string, err error) string {
	t.Helper()
	var se *sqlerr.Error
	switch {
	case err == nil:
		return ""
	case errors.As(err, &se):
		return fmt.Sprint(se.Code, "/", se.ExtendedCode, ": ", se.Message)
	case errors.Is(err, stmt.ErrNotSupported):
		return "not supported"
	case errors.Is(err, engine.ErrNoStatement):
		return "no statement"
	case errors.Is(err, engine.ErrArguments):
		return wrongArguments
	case errors.Is(err, engine.ErrNegativeZero):
		// The oracle gives this one with its message.
		return err.Error()
	case errors.Is(err, engine.ErrOpenZero):
		// The oracle does not say where the zero shows, which the message does.
		return openZero
	case errors.Is(err, expr.ErrEvaluation):
		return evaluationError
	}
	t.Fatalf("%q: the engine gives %v", src, err)
	return ""
}

// wrongArguments is the err of an [answer] of the engine's error of another number of arguments
// than the statement has parameters.
const wrongArguments = "wrong number of arguments"

// evaluationError is the err of an [answer] of the engine's error of an arithmetic expression whose
// value s4ql does not give, an [*expr.Error], whose message says its kind and its operator, and of
// its error of a subquery that found a second row, [engine.ErrSubqueryRows].
const evaluationError = "evaluation error"

// errAnswer of an error of the engine, with its message. The error of a subquery that found a second
// row has the eval that [stmttest.EvaluationOf] reads from its message, of the kind
// [stmttest.ErrSubqueryRows].
func errAnswer(t testing.TB, src string, err error) answer {
	t.Helper()
	a := answer{err: errText(t, src, err), message: err.Error()}
	var se *sqlerr.Error
	if errors.As(err, &se) {
		a.offset = se.Offset
	}
	a.eval, _ = errors.AsType[*expr.Error](err)
	a.dflt, _ = errors.AsType[*engine.DefaultError](err)
	if errors.Is(err, engine.ErrSubqueryRows) {
		ee, ok := stmttest.EvaluationOf(err.Error())
		if !ok || ee.Kind != stmttest.ErrSubqueryRows {
			t.Fatalf("%q: the engine gives %q, which stmttest does not read as the error of a subquery", src, err)
		}
		a.eval = ee
	}
	return a
}

// integers as values of the engine.
func integers(vs []int64) []*s4qlpb.Value {
	var values []*s4qlpb.Value
	for _, v := range vs {
		values = append(values, s4qlpb.Value_builder{Integer: new(v)}.Build())
	}
	return values
}

// values of the arguments args of a call of [stmttest.Sequence] for the engine: an integer for a Go integer
// that fits a signed 64-bit integer, a real for a float32, the value of a [sql.NamedArg], without its name,
// text, a real, and a blob as they are, NULL for nil, and a value of no kind for a type that has no value of
// the engine and for a nil []byte.
func values(args []any) []*s4qlpb.Value {
	var vs []*s4qlpb.Value
	for _, a := range unnamed(args) {
		if v, ok := stmttest.Integers([]any{a}); ok {
			vs = append(vs, s4qlpb.Value_builder{Integer: new(v[0])}.Build())
			continue
		}
		var b s4qlpb.Value_builder
		switch a := converted(a).(type) {
		case string:
			b.Text = new(a)
		case float64:
			b.Real = new(a)
		case []byte:
			b.Blob = a
		case nil:
			b.Null = &s4qlpb.Null{}
		}
		vs = append(vs, b.Build())
	}
	return vs
}

// converted argument a, as the driver converts a float32 to a float64. Every other argument is as
// the driver hands it to the engine, or one that it refuses by its type.
func converted(a any) any {
	if f, ok := a.(float32); ok {
		return float64(f)
	}
	return a
}

// unnamed args: the value of each [sql.NamedArg] in its place.
func unnamed(args []any) []any {
	var as []any
	for _, a := range args {
		if n, ok := a.(sql.NamedArg); ok {
			a = n.Value
		}
		as = append(as, a)
	}
	return as
}

// valueText of a value of the engine, as [oracle.run] writes SQLite's. It fails the test for a blob
// that is nil and for a value of no kind.
func valueText(t testing.TB, v *s4qlpb.Value) string {
	t.Helper()
	if v.HasBlob() && v.GetBlob() == nil {
		t.Fatal("the engine gives a blob that is nil")
	}
	text, ok := valueString(v)
	if !ok {
		t.Fatalf("the engine gives a value of kind %v", v.WhichKind())
	}
	return text
}

// valueString of a value of the engine, as [oracle.run] writes SQLite's, and whether it has a kind.
func valueString(v *s4qlpb.Value) (string, bool) {
	switch v.WhichKind() {
	case s4qlpb.Value_Integer_case:
		return fmt.Sprint(v.GetInteger()), true
	case s4qlpb.Value_Real_case:
		return realText(v.GetReal()), true
	case s4qlpb.Value_Text_case:
		return strconv.Quote(v.GetText()), true
	case s4qlpb.Value_Blob_case:
		return blobText(v.GetBlob()), true
	case s4qlpb.Value_Null_case:
		return "null", true
	}
	return fmt.Sprint("a value of kind ", v.WhichKind()), false
}

// realText of a real: "real " and the shortest digits that give it, so that two reals have the same
// text only if they have the same bits, and -0.0 is "real -0".
func realText(r float64) string {
	return "real " + strconv.FormatFloat(r, 'g', -1, 64)
}

// blobText of a blob, as a blob literal.
func blobText(b []byte) string {
	return "x'" + hex.EncodeToString(b) + "'"
}

// declType of a column of the type t, as SQLite reports it.
func declType(t s4qlpb.Type) string {
	return map[s4qlpb.Type]string{
		s4qlpb.Type_TYPE_INT: "INT", s4qlpb.Type_TYPE_INTEGER: "INTEGER", s4qlpb.Type_TYPE_REAL: "REAL",
		s4qlpb.Type_TYPE_TEXT: "TEXT", s4qlpb.Type_TYPE_BLOB: "BLOB",
	}[t]
}

// instance of the engine on a database of the storage core: a store in memory, and an instance on
// a host with real goroutines.
type instance struct {
	t    testing.TB
	host *sim.Free
	// lends is whether the last query let its rows overwrite each other, as every second one does.
	lends bool
	// clock is the wall clock of the engines of the instance, which [instance.clocked] makes, and
	// random their random bytes.
	clock  *clock
	random *randomness
	store  *simstore.Store
	dir    string
	// caches counts the caches made, each a file of its own.
	caches int
	path   string
	d      *core.DB
	e      *engine.Engine
	// c is the connection of the engine that the statements of the instance run on.
	c *engine.Conn
	// changes is SQLite's count of changes on the connection, as the results of the engine give it.
	changes int64
	// sets counts the results of [instance.execValues] that set the count of changes.
	sets int
	// memory is the state of an engine on a database in memory, which has no core, with each value
	// as its argument writes it, or nil.
	memory func(text func(*s4qlpb.Value) string) string
	// coreLog is the logger of the core, or nil.
	coreLog *slog.Logger
	// limit is the length limit of the cache, 0 for SQLite's default.
	limit int
	// spoolLimit is the limit on the spools of a statement, 0 for the core's default.
	spoolLimit int64
	// partSize is the size of a part of the snapshots of the instance from the next open on, or 0 for the
	// default.
	partSize int
	// start is what the last open says of the start of its cache, without a coreLog.
	start openStart
	// logAlone hides the snapshot that the manifest names from the next open.
	logAlone bool
	// seed of the orders in which the engines of the instance give the rows of RETURNING, for options
	// that have none of their own: the engine of the n-th open has the seed plus n.
	seed  uint64
	opens uint64
	// planted is set for an instance whose engine has a planted bug, which can cause an internal error.
	planted bool
	// force is the typed text that the instance runs for its plain one, or nil.
	force *stmttest.Typed
	// salt draws the kinds of the parameters of the statements, with their text, and names is SQLite with the
	// tables of the instance, which gives the names of the parameters, or nil.
	salt uint64
	// asWritten runs every statement with the parameters that its text has, for a test of what holds the text.
	asWritten bool
	names     *oracle
	// coreBugs are the planted bugs of the core of the instance from the next open on.
	coreBugs []string
	// events records the events of the statements of the engines of the instance whose options have
	// no logger of their own, while it is on, or is nil before the first such engine.
	events *recorder
	// forms of the rows of the queries of the engines of the instance.
	forms *engine.Forms
	// overlay, if not nil, gives the answer that the instance reports for the statement src instead of
	// got, so that a test shows what the oracle says of a wrong answer. See [instance.overlaid].
	overlay func(src string, got answer) answer
	// last is the last answer that the instance reported.
	last answer
}

// seeded gives the instance the seed of the flag -buffers, or one that it draws, and logs it if
// the test fails, so that the buffers of the failure can be had again.
func (i *instance) seeded() {
	i.seed = *buffers
	if i.seed == 0 {
		i.seed = sim.NewFree(sim.Buggify{}).Uint64()
	}
	testshard.Cleanup(i.t, func() {
		if i.t.Failed() {
			i.t.Logf("an instance of the engine drew the sizes of its buffers from the seed %v: run the test again with -buffers=%v", i.seed, i.seed)
		}
	})
}

// opening is options of the next engine of the instance, with the logger of [instance.events], unless
// they have one, and with the start of each statement given to the clock of the instance.
func (i *instance) opening(options engine.Options) engine.Options {
	if i.clock == nil {
		i.clock = &clock{at: standing}
	}
	options.OnStatement(i.clock.statement)
	if i.forms == nil {
		i.forms = &engine.Forms{Seed: i.seed}
	}
	options.Forms(i.forms)
	if options.Logger == nil {
		if i.events == nil {
			i.events = &recorder{}
		}
		options.Logger = slog.New(i.events)
	}
	i.opens++
	return options
}

// newMemoryInstance of the engine on a database in memory.
func newMemoryInstance(t testing.TB) *instance {
	i := &instance{t: t}
	i.seeded()
	i.openMemory()
	return i
}

// openMemory opens a real core only if a query needs a temporary spool.
// All table reads and writes still use the in-memory database.
func (i *instance) openMemory() {
	spoolDB := sync.OnceValue(func() *core.DB { return newInstance(i.t, engine.Options{}).d })
	i.e, i.memory = engine.NewMemory(i.clocked(sim.NewFree(sim.Buggify{})), i.opening(engine.Options{}), spoolDB)
	i.e.SetSortBuffer(engine.SortBufferOf(i.seed + i.opens))
	i.c = i.e.Conn()
}

// clocked gives h with the wall clock of the instance, which stands at [standing] until a test sets
// it, and its random bytes, those of SQLite's randomblob of the oracle until a test counts them, for
// the engine of the instance: the core keeps the clock of h.
func (i *instance) clocked(h host.Host) host.Host {
	if i.clock == nil {
		i.clock = &clock{at: standing}
	}
	if i.random == nil {
		i.random = &randomness{}
	}
	return clocked{Host: h, c: i.clock, r: i.random}
}

func newInstance(t testing.TB, options engine.Options) *instance {
	t.Helper()
	return newInstanceLogged(t, options, nil)
}

// newInstanceLogged is [newInstance] with a logger of the core.
func newInstanceLogged(t testing.TB, options engine.Options, coreLog *slog.Logger) *instance {
	t.Helper()
	return newInstanceLimited(t, options, coreLog, 0)
}

// newInstanceLimited is [newInstanceLogged] with the length limit of the cache limit, 0 for SQLite's
// default.
func newInstanceLimited(t testing.TB, options engine.Options, coreLog *slog.Logger, limit int) *instance {
	t.Helper()
	return newInstanceSeeded(t, options, coreLog, limit, 0)
}

// newInstanceSeeded is [newInstanceLimited] whose engines draw the sizes of their buffers from
// seed, unless it is 0 or the flag -buffers gives one, as [instance.seeded] says.
func newInstanceSeeded(t testing.TB, options engine.Options, coreLog *slog.Logger, limit int, seed uint64) *instance {
	t.Helper()
	h := sim.NewFree(sim.Buggify{})
	i := &instance{t: t, host: h, store: simstore.New(h, simstore.Options{}), dir: t.TempDir(), coreLog: coreLog, limit: limit}
	i.seeded()
	if seed != 0 && *buffers == 0 {
		i.seed = seed
	}
	i.open(true, options)
	testshard.Cleanup(t, i.end)
	return i
}

// newInstanceBuffered is [newInstanceLimited] whose engines draw the sizes of their buffers from
// a seed that the seed of a sequence gives, unless the flag -buffers gives one, so that what a
// generated test counts is a function of the seeds of its sequences, as every other count is.
func newInstanceBuffered(t testing.TB, options engine.Options, limit int, seed uint64) *instance {
	t.Helper()
	return newInstanceSeeded(t, options, nil, limit, seed*0x9e3779b97f4a7c15+0x5ca1ab1e)
}

// open an instance of the database, with an empty cache if empty, and with the last one otherwise.
func (i *instance) open(empty bool, options engine.Options) {
	i.t.Helper()
	if empty || i.path == "" {
		i.newCache()
	}
	ctx := context.WithoutCancel(i.t.Context())
	var s store.Store = i.store.Client(fmt.Sprint("client-", i.host.Uint64()), nil)
	if i.logAlone {
		s = coretest.LogAlone(s, "db")
	}
	i.start = openStart{}
	d, err := core.Open(ctx, i.host, s, i.path, "db", i.coreOptions())
	is.NotError(i.t, err)
	is.NotError(i.t, d.Wait(ctx))
	// The connection of the instance that was closed before, if there was one, is closed after its
	// instance, which has closed the reader of the connection.
	if i.c != nil {
		is.NotError(i.t, i.c.Close(ctx))
	}
	i.d, i.e = d, engine.New(d, i.clocked(i.host), i.opening(options))
	i.e.SetSortBuffer(engine.SortBufferOf(i.seed + i.opens))
	i.e.SetReturningMemory(engine.ReturningMemoryOf(i.seed + i.opens))
	i.c = i.e.Conn()
}

// newCache gives the instance the path of a cache that is not there, for its next open.
func (i *instance) newCache() {
	i.caches++
	i.path = filepath.Join(i.dir, fmt.Sprint("cache", i.caches, ".db"))
}

// coreOptions of the core of the instance.
func (i *instance) coreOptions() core.Options {
	// A slow machine must not make the cache busy or the lease run out: the waits for both are far
	// longer than any statement takes. No sync fails and no crash loses what the operating system
	// holds, so syncs of the cache would check nothing.
	options := coretest.SyncOff(core.Options{BusyTimeout: time.Minute, Lease: time.Hour, Logger: i.coreLog, LengthLimit: i.limit, SpoolLimit: i.spoolLimit})
	if _, ok := i.t.(*testing.B); !ok {
		options = coretest.SpoolMemoryOf(options, i.seed/9+i.opens)
		// A few sets, so that most transactions pass them.
		options = coretest.ReadSets(options, int((i.seed/27+i.opens)%4))
	} else {
		// A snapshot in the background would be in the time of some statements and not of others.
		options.SnapshotCommits = -1
	}
	if i.partSize > 0 {
		options = coretest.SnapshotPart(options, i.partSize)
	}
	if i.coreLog == nil {
		options.Logger = slog.New(startHandler{&i.start})
	}
	for _, bug := range i.coreBugs {
		is.True(i.t, coretest.PlantHandover(&options, bug), bug)
	}
	return options
}

// openStart is what the events of an open say of the start of its cache: the source, "log" or "snapshot", how
// many commit objects it applied, and why a snapshot could not be used, if one could not.
type openStart struct {
	source, unusable string
	commits          int64
}

// startHandler keeps in start what the events of the core say of the start of a cache.
type startHandler struct {
	start *openStart
}

func (h startHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelInfo
}
func (h startHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h startHandler) WithGroup(string) slog.Handler      { return h }

func (h startHandler) Handle(_ context.Context, rec slog.Record) error {
	rec.Attrs(func(a slog.Attr) bool {
		switch {
		case rec.Message == "catch_up" && a.Key == "catch_up.source":
			h.start.source = a.Value.String()
		case rec.Message == "catch_up" && a.Key == "catch_up.commits":
			h.start.commits = a.Value.Int64()
		case rec.Message == "snapshot_unusable" && a.Key == "error":
			h.start.unusable = a.Value.String()
		}
		return true
	})
	return nil
}

// close the instance, which releases the lease. Its connection stays, for the statements that a
// test runs on an instance that is closed.
func (i *instance) close() {
	if i.e != nil && !i.planted {
		// A planted bug can keep what the check refuses.
		is.NotError(i.t, i.e.CheckTexts())
	}
	if i.d == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(i.t.Context()), time.Minute)
	defer cancel()
	is.NotError(i.t, i.d.Close(ctx))
	i.d = nil
}

// end the instance, which runs nothing after it. The test holds the instance to its own end, so what the
// instance holds goes: a generated test ends thousands.
func (i *instance) end() {
	if i.c == nil {
		return
	}
	i.close()
	is.NotError(i.t, i.c.Close(context.WithoutCancel(i.t.Context())))
	i.c, i.e, i.store, i.names = nil, nil, nil, nil
}

// restart the instance: close it, and open a new one, with an empty cache if empty.
func (i *instance) restart(empty bool, options engine.Options) {
	i.t.Helper()
	i.close()
	i.open(empty, options)
}

// query src with args through [engine.Conn.Query].
func (i *instance) query(src string, args ...int64) answer {
	i.t.Helper()
	return i.queryValues(src, integers(args))
}

// queryValues is [instance.query] with values of the engine.
func (i *instance) queryValues(src string, args []*s4qlpb.Value) answer {
	i.t.Helper()
	return i.overlaid(src, i.queryEngine(src, args))
}

// overlaid gives the answer that the instance reports for src, where the engine gives got: got itself,
// unless a test has set an overlay, whose count of changes is then that of the instance.
func (i *instance) overlaid(src string, got answer) answer {
	i.last = got
	if i.overlay == nil {
		return got
	}
	i.last = i.overlay(src, got)
	if i.last.result.SetsChanges {
		i.changes = i.last.result.Changes
	}
	return i.last
}

// queryEngine is [instance.queryValues] without the overlay. One select in eight, by its text, runs three times, since the
// second run of a text leaves what the later ones take, which the generated texts, of which few come again, would hardly
// reach. The last two read its rows by a cursor and by a loop, where it has a cursor. All of its runs give one answer.
func (i *instance) queryEngine(src string, args []*s4qlpb.Value) answer {
	i.t.Helper()
	call := i.typed(src, args)
	a := i.queryCall(src, call)
	low := strings.ToLower(src)
	// A write, and a select that reads the clock or random bytes, can give another answer each time.
	differs := func(word string) bool { return strings.Contains(low, word) }
	if i.planted || crc32.ChecksumIEEE([]byte(src))%8 != 0 || !strings.HasPrefix(low, "select") && !strings.HasPrefix(low, "with") ||
		slices.ContainsFunc([]string{"insert", "update", "delete", "random", "now", "date", "time", "current"}, differs) {
		return a
	}
	defer i.forms.Force(nil)
	for _, loop := range []bool{false, true} {
		i.forms.Force(&loop)
		if again := i.queryCall(src, call); !reflect.DeepEqual(a, again) {
			i.t.Errorf("%q with %v gives %+v, and then %+v, by a loop: %v", call.src, call.args, a, again, loop)
		}
	}
	return a
}

// queryCall runs the call of src.
func (i *instance) queryCall(src string, call typedCall) answer {
	i.t.Helper()
	rows, err := i.c.QueryNamed(i.t.Context(), call.src, call.names, call.args...)
	var res engine.Result
	if rows != nil {
		res = rows.Result()
		if res.SetsChanges {
			i.changes = res.Changes
		}
	}
	if err != nil {
		a := i.errAnswer(src, call.err(err))
		a.result = res
		return a
	}
	a := answer{result: res, open: stmttest.OrderedAtRandom(src)}
	var columns []string
	for _, c := range rows.Columns() {
		columns = append(columns, c.Name+" "+c.DeclType)
	}
	a.columns = strings.Join(columns, ", ")
	if call.typed != nil {
		a.columns = call.typed.Text(a.columns)
	}
	if access, ok := rows.Access(); ok {
		a.access = &access
	}
	show := func(row []*s4qlpb.Value) {
		values := make([]string, len(row))
		for j, v := range row {
			values[j] = valueText(i.t, v)
			a.null = a.null || v.HasNull()
		}
		a.rows = append(a.rows, strings.Join(values, ","))
	}
	// Rows that are lent are shown before the next one, and the others after the last, since they stay the caller's.
	var kept [][]*s4qlpb.Value
	if i.lends = !i.lends; i.lends {
		rows.Lend()
	}
	var failed error
	for row, err := range rows.All() {
		if err != nil {
			failed = err
			break
		}
		if i.lends {
			show(row)
		} else {
			kept = append(kept, row)
		}
	}
	for _, row := range kept {
		show(row)
	}
	if failed != nil {
		e := i.errAnswer(src, call.err(failed))
		e.result, e.access, e.before = res, a.access, a.rows
		return e
	}
	return a
}

// exec src with args through [engine.Conn.Exec], and keep SQLite's count of changes as its result
// says.
func (i *instance) exec(src string, args ...int64) answer {
	i.t.Helper()
	return i.execValues(src, integers(args))
}

// execValues is [instance.exec] with values of the engine.
func (i *instance) execValues(src string, args []*s4qlpb.Value) answer {
	i.t.Helper()
	return i.overlaid(src, i.execEngine(src, args))
}

// execEngine is [instance.execValues] without the overlay.
func (i *instance) execEngine(src string, args []*s4qlpb.Value) answer {
	i.t.Helper()
	call := i.typed(src, args)
	res, err := i.c.ExecNamed(i.t.Context(), call.src, call.names, call.args...)
	if res.SetsChanges {
		i.changes = res.Changes
		i.sets++
	}
	if err != nil {
		a := i.errAnswer(src, call.err(err))
		a.result = res
		return a
	}
	return answer{result: res}
}

// typed is the call of src with args as the instance runs it, as [typedOf] says, by the salt of the instance.
func (i *instance) typed(src string, args []*s4qlpb.Value) typedCall {
	i.t.Helper()
	call := typedCall{src: src, args: args}
	if !i.asWritten {
		call = typedOf(src, args, i.salt)
	}
	if i.force != nil && src == i.force.Plain && len(args) == i.force.Arguments() {
		call = forcedCall(*i.force, args)
	}
	if call.typed != nil && i.names != nil {
		if failure := i.names.checkTyped(i.t, call.typed); failure != "" {
			i.t.Fatal(failure)
		}
	}
	return call
}

// errAnswer of the engine's error err for src, as [errAnswer] gives it, or, for an instance with a
// planted bug, an answer of the internal error that the bug can cause.
func (i *instance) errAnswer(src string, err error) answer {
	i.t.Helper()
	_, cached := errors.AsType[*sqlite.Error](err)
	if i.planted && (errors.Is(err, engine.ErrInternal) || cached && i.coreBugs != nil) {
		// A cache that runs the actions itself can fail for one.
		return answer{err: "internal error", message: err.Error()}
	}
	return errAnswer(i.t, src, err)
}

// state of the database in the engine's instance, as [oracle.state] gives it, read from the core.
func (i *instance) state() string {
	i.t.Helper()
	if i.memory != nil {
		return i.memory(func(v *s4qlpb.Value) string { return valueText(i.t, v) })
	}
	ctx := i.t.Context()
	rd, err := i.d.Reader(ctx)
	is.NotError(i.t, err)
	defer func() { is.NotError(i.t, rd.Close(ctx)) }()
	r, err := rd.Read(ctx)
	is.NotError(i.t, err)
	defer func() { is.NotError(i.t, r.Close(ctx)) }()
	tables, err := r.Tables(ctx)
	is.NotError(i.t, err)
	var b strings.Builder
	for _, ct := range tables {
		var columns []string
		for _, c := range ct.GetColumns() {
			columns = append(columns, columnText(c.GetName(), declType(c.GetType()), c.GetNullable(), defaultOf(i.t, c)))
		}
		columns = append(columns, keyText(keyNames(ct))...)
		var rows []string
		for row, err := range r.Scan(ctx, ct.GetTable()) {
			is.NotError(i.t, err)
			values := make([]string, len(row))
			for j, v := range row {
				values[j] = valueText(i.t, v)
			}
			rows = append(rows, strings.Join(values, ","))
		}
		fmt.Fprintf(&b, "%v (%v): %v\n", ct.GetTable(), strings.Join(columns, ", "), strings.Join(rows, " "))
	}
	indexes, err := indexesText(tables, func(table string) ([]*s4qlpb.CreateIndex, error) { return r.Indexes(ctx, table) })
	is.NotError(i.t, err)
	b.WriteString(indexes)
	for _, ct := range tables {
		b.WriteString(engine.ForeignKeysText(ct))
	}
	return b.String()
}

// sequence of random statements of slice 1, as [stmttest.Sequence] gives them.
type sequence = stmttest.Sequence

func newSequence(t testing.TB, seed uint64) *sequence {
	t.Helper()
	q, err := stmttest.NewSequence(seed)
	is.NotError(t, err)
	return q
}

// tally of the outcomes of the statements of a differential test, which counts nothing if it is
// nil.
type tally map[string]int

func (y tally) add(src string, a answer) {
	if y == nil {
		return
	}
	kind := "other"
	if s, _ := stmt.Check(src); s != nil {
		kind = strings.ToLower(strings.TrimPrefix(fmt.Sprintf("%T", s), "*stmt."))
		if insert, ok := s.(*stmt.Insert); ok && insert.Conflict.Present() {
			kind = "upsert"
		}
		if s.Parameters() > 0 {
			kind += " with a parameter"
		}
	}
	switch {
	case a.err == "":
		y[kind+" ok"]++
	case strings.Contains(a.err, ": "):
		y[kind+" "+messageKind(a.err)]++
	default:
		y[kind+" "+a.err]++
	}
}

// excused counts a text of the kind that the tests excuse from the comparison with SQLite, under
// "excused: " and the kind.
//
// The kind is that of a difference of [stmttest.Differences]: an answer that differs from SQLite's for no reason that
// is recorded there is a fault of the engine or of the check.
func (y tally) excused(kind string) {
	if _, err := stmttest.DifferencesOf(kind); err != nil {
		panic(err)
	}
	if y != nil {
		y["excused: "+kind]++
	}
}

// comparedWithSQLite is the kind under which a tally counts the calls that ran in SQLite, whose
// answers [pair.step] compared with the engine's. Each profile has a floor of its own, as the kind is a required one of testdata/reached.
const comparedWithSQLite = "compared with SQLite"

// compared counts a call that runs in SQLite, under [comparedWithSQLite].
func (y tally) compared() {
	if y != nil {
		y[comparedWithSQLite]++
	}
}

// The kinds under which a tally counts the queries by what gave their rows.
const (
	readByCursor = "read by a cursor"
	readByLoop   = "read by a loop in place of a cursor"
	// readFrom begins, and byCursor and byLoop end, the kind of the queries whose rows come from an operator as they are read.
	readFrom, byCursor, byLoop = "rows as they come from a ", ", by a cursor", ", by a loop"
)

// forms counts the queries of f.
func (y tally) forms(f *engine.Forms) {
	if y != nil {
		y[readByCursor] += int(f.Cursors.Load())
		y[readByLoop] += int(f.Loops.Load())
		f.Streams(func(operator string, cursors, loops int) {
			y[readFrom+operator+byCursor] += cursors
			y[readFrom+operator+byLoop] += loops
		})
	}
}

// checkForms requires of each run that it read its queries both by a cursor and by a loop, also those whose rows come from
// each operator as they are read. It logs how many, and takes these counts out of the tallies.
func checkForms(t *testing.T, runs map[string]tally) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(runs)) {
		y := runs[name]
		cursors, loops := y[readByCursor], y[readByLoop]
		t.Logf("%v reads %v queries by a cursor, and %v by a loop", name, cursors, loops)
		if cursors+loops >= 40 && (cursors == 0 || loops == 0) {
			t.Errorf("%v reads its queries in one form alone: %v by it and %v by a loop", name, cursors, loops)
		}
		for _, operator := range []string{"join", "body", "union all", "window"} {
			cursors, loops := y[readFrom+operator+byCursor], y[readFrom+operator+byLoop]
			if cursors+loops > 0 {
				t.Logf("%v reads %v of them from a %v by a cursor, and %v by a loop", name, cursors, operator, loops)
			}
			if cursors+loops >= 40 && (cursors == 0 || loops == 0) {
				t.Errorf("%v reads the rows of a %v in one form alone: %v by a cursor and %v by a loop", name, operator, cursors, loops)
			}
		}
		maps.DeleteFunc(y, func(kind string, _ int) bool {
			return kind == readByCursor || kind == readByLoop || strings.HasPrefix(kind, readFrom)
		})
	}
}

// acceptedStartedTable is the kind of a text that [startedTable] accepts, and knownGapSuffix ends the
// kind of a text of a [knownGap], after the gap.
const (
	acceptedStartedTable = "already exists after the start of a table, accepted"
	knownGapSuffix       = ", a known gap"
)

// The kinds of the calls that the tests do not run in SQLite, because s4ql refuses them by an
// agreed rule where SQLite runs them, and whose answer they check against that rule instead, by
// [checkArguments].
const (
	// excusedArguments is a call with another number of arguments than its statement has
	// parameters: SQLite binds NULL to a parameter without an argument, and refuses an argument for
	// a parameter that the statement does not have only when it is bound.
	excusedArguments = "the wrong number of arguments, checked against s4ql's rule"
	// excusedArgument is a call with an argument that no column holds, which SQLite binds: NULL, and
	// a value of no kind, for a Go type that the driver does not convert.
	excusedArgument = "an argument that no column holds, checked against s4ql's rule"
	// excusedType is an insert of a value of another type than its column, which SQLite converts or
	// refuses with an error of its own.
	excusedType = "a value of another type than its column, checked against s4ql's rule"
	// excusedLong is an insert of a literal that is longer than the length limit, which SQLite meets
	// only with a limit below the length of its text, and then refuses later or turns into NULL.
	excusedLong = "a literal longer than the length limit, checked against s4ql's rule"
	// excusedLongChange is an update or a delete with a literal longer than the length limit, in SET
	// or in a condition, which s4ql refuses with SQLite's `string or blob too big` after the errors of
	// the names, whether the statement finds a row or not, where SQLite gives the error only when it
	// changes a row, and turns a blob literal into NULL: the known difference of docs/todo/sql-front-end.md. See
	// [pair.checkLength].
	excusedLongChange = "an update or a delete with a literal longer than the length limit, checked against s4ql's rule"
	// excusedRecordSlip is an update of two rows or more that s4ql refuses with SQLite's `string or
	// blob too big` for a record of a row, longer than the length limit by SQLite's measure of that row
	// alone, with no error of an earlier row, which SQLite stores where its allocator leaves room: the
	// known difference of
	// docs/todo/sql-front-end.md. See [pair.recordSlips]. Its count depends on the platform, so no test pins it.
	excusedRecordSlip = "an update of rows of which SQLite does not measure every record, checked by an update of each row alone"
	// excusedRowsSlip is the same of an insert of several rows. See [pair.rowsSlip].
	excusedRowsSlip = "an insert of rows of which SQLite does not measure every record, checked by an insert of each row alone"
	// excusedLongCondition is a select with a literal in a condition that is longer than the length
	// limit, which s4ql refuses with SQLite's `string or blob too big`, and for which SQLite gives
	// rows: no rows for a blob literal, which it turns into NULL, and for a string literal on the
	// upper bound of the key whose search reaches no row. See [pair.longCondition].
	excusedLongCondition = "a literal in a condition longer than the length limit, for which SQLite gives rows, checked against s4ql's rule"
	// excusedCacheLimit is a create table that SQLite takes under the length limit and whose
	// statement in the cache is longer than the limit, which s4ql refuses as not supported. See
	// [pair.tooLongForCache].
	excusedCacheLimit = "a create table whose statement in the cache is longer than the length limit, checked against the length of that statement"
	// excusedUpsertType is an upsert that the engine refuses by s4ql's rules of its types, of the
	// proposed row and of DO UPDATE, also of its arithmetic and its text, checked against
	// [stmttest.UpsertRefusals]. See [pair.checkUpsert].
	excusedUpsertType = "an upsert refused by the rule of exact types, checked against s4ql's rules"
	// excusedSortTooBig is a select with ORDER BY that SQLite refuses under the length limit with
	// `string or blob too big`, for the record of what it sorts of a row, and that s4ql answers with
	// rows: the known difference of slice 13, by the decision of the lead in docs/todo/slice-13.md.
	// The rows of s4ql must be SQLite's for the same select without the length limit. See
	// [pair.sortTooBig].
	excusedSortTooBig = "a sorted select that SQLite refuses for the length of what it sorts, checked against SQLite without the length limit"
	// excusedPlannerOrder is an update whose rows fail with different errors, which SQLite changes in
	// the order of an access that its planner chooses by its estimate of costs, other than the access
	// that the rules choose, in whose order the engine changes them, or which SQLite runs with the
	// values of its subqueries in their place, in one pass, where the engine changes the rows of the
	// statement with subqueries in the order of the key: SQLite's error and the engine's must each be
	// that of the first row that fails in its order, changed one at a time. See
	// [pair.checkUpdateOrder] and docs/todo/update-order.md.
	excusedPlannerOrder = "an update whose rows SQLite's planner reads by another access than the rules, checked row by row in each order"
	// excusedGroupTooBig is a grouped select whose record of a row is longer than the lowered length limit.
	// See [pair.groupTooBig].
	excusedGroupTooBig = "a grouped select whose record is longer than the length limit, checked against SQLite and the length of the rows"
	// excusedUniqueOrder is an update of a unique column whose order of rows decides whether it fails, or
	// with which error, and which SQLite changes in another order than s4ql, as [pair.runUpdate] says.
	excusedUniqueOrder = "an update of a unique column that the order of its rows decides, checked row by row in each order"
	// excusedRefusal is a refusal of a statement that a model judges, or the rules by their whole messages.
	excusedRefusal = "a refusal, judged by the model of the statement or by the rules, where SQLite answers"
	// excusedError is an error of a statement that a model judges, or its text, where SQLite has another answer: one
	// that an operator has where s4ql computes it.
	excusedError = "an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer"
	// excusedRows are the rows of a statement that a model judges, or its text, where SQLite has an error of a value:
	// SQLite's without the length limit, or in the order of the text.
	excusedRows = "rows, judged by the model of the statement or by SQLite without the limit and in the order of the text, where SQLite fails"
	// excusedEmptied is an ADD COLUMN of a column that only an empty table takes, on a table that the transaction
	// emptied, which SQLite allows.
	excusedEmptied = "a column that only a table without rows takes, on one that the transaction emptied, checked against s4ql's rule"
	// excusedDrop is the drop of a column that a constraint or an index of its table holds, where SQLite gives an
	// error of its own.
	excusedDrop = "a column that a constraint or an index holds, checked against s4ql's rule"
	// excusedReturningTooBig is an insert, an update, or a delete with RETURNING, which SQLite refuses
	// with `string or blob too big` under a lowered length limit, where s4ql gives the rows: SQLite
	// writes each row of RETURNING into a record of its own, which can be longer than the row's record
	// in the table, as where RETURNING names a column twice, or where a REAL column holds an integral
	// value, which the table's record holds as an integer, in no byte for 0 and 1, and that of
	// RETURNING in eight. It is the known difference of slice 14, kept, in docs/todo/slice-14.md. The
	// statement without RETURNING must succeed in SQLite under the limit, and s4ql's rows must be
	// SQLite's without the limit. See [pair.returningTooBig].
	excusedReturningTooBig = "a statement with RETURNING, which SQLite refuses for the length of a row of RETURNING, checked against SQLite without the length limit"
)

// knownGap of the pass after the parser, as [stmttest.KnownGap] gives it, that the engine's answer
// got and SQLite's answer want for the text src fall in, or "". Its tests excuse such a text in the
// same way.
func knownGap(src string, got, want answer) string {
	prefix := fmt.Sprint(sqlerr.CodeError, "/", sqlerr.CodeError, ": ")
	m, ok := strings.CutPrefix(got.err, prefix)
	w, wok := strings.CutPrefix(want.err, prefix)
	if !ok || !wok {
		return ""
	}
	return stmttest.KnownGap(src, m, w)
}

// startedTable reports whether the engine's answer got and SQLite's answer want for the text src
// differ in the one way that the tests accept, which [stmttest.ExistsAfterStart] describes: SQLite
// gives that a table exists, and the engine gives what SQLite gives for src on the empty database
// empty.
func startedTable(t testing.TB, empty *oracle, src string, got, want answer) bool {
	t.Helper()
	w, ok := strings.CutPrefix(want.err, fmt.Sprint(sqlerr.CodeError, "/", sqlerr.CodeError, ": "))
	if !ok || !stmttest.ExistsAfterStart(src, w) {
		return false
	}
	return got.String() == empty.run(t, src).String()
}

// messageKind of an error's text: its message without the names.
func messageKind(err string) string {
	for _, kind := range []string{
		"already exists", "no such table", "has no column named", "no such column", "values were supplied", " values for ", "duplicate column name",
		"too many columns on", "UNIQUE constraint failed", "NOT NULL constraint failed", "syntax error", "incomplete input", "string or blob too big",
		"attempt to write a readonly database", "unrecognized token",
	} {
		if strings.Contains(err, kind) {
			return kind
		}
	}
	return err
}

// differential runs the sequence of n statements from seed on the engine and on SQLite, and compares
// after each statement what each gives, the count of changes, and the last insert rowid, and at the
// end, and after each restart, every table. With restarts, the instance is closed and opened again
// at random points, with an empty cache or with its cache. The cache and SQLite have the length
// limit limit, or SQLite's default for 0.
func differential(t testing.TB, seed uint64, n int, restarts bool, limit int, y tally) {
	t.Helper()
	// The instance closes at the end of the sequence, so that a test of many sequences does not keep
	// the files of each open until it ends.
	i := newInstanceBuffered(t, generatedOptions(), limit, seed)
	defer i.close()
	differentialOn(t, seed, n, restarts, y, i)
}

// generatedOptions of the engine of the generated tests: every query reads every row of its table
// with -scanall, and the rows by the key otherwise.
func generatedOptions() engine.Options {
	var o engine.Options
	if *scanAll {
		o.ScanAll()
	}
	return o
}

// differentialOn runs the sequence of n statements from seed on the instance i, as [differential]
// does.
func differentialOn(t testing.TB, seed uint64, n int, restarts bool, y tally, i *instance) {
	t.Helper()
	if failure := differentialFind(t, seed, n, restarts, y, i, generatedOptions()); failure != "" {
		t.Fatal(failure)
	}
}

// differentialFind runs the sequence of n statements from seed on the instance i, as [differential]
// does, with the options of the engine options after each restart, and gives the first difference
// from SQLite, with the statements before it, or "".
func differentialFind(t testing.TB, seed uint64, n int, restarts bool, y tally, i *instance, options engine.Options) (failure string) {
	t.Helper()
	q := newSequence(t, seed)
	// The restarts draw from a stream of their own, so that they move no statement.
	r := q.Stream("restarts")
	p := newPairWith(t, i, y, options)
	p.rnd = rand.New(rand.NewPCG(seed, 0x9a7))
	p.of(q.Profile())
	p.returnings = q.Profile() == stmttest.ReturningExprs
	p.exprs, p.windows = q.Profile() == stmttest.ValuesExprs, q.Profile() == stmttest.Windows || p.uniqueOrders
	p.addsColumns(q.Profile())
	p.dropsColumns(q.Profile())
	// The other instance ends with the sequence.
	defer p.other.end()
	defer func() {
		y.forms(i.forms)
		y.forms(p.other.forms)
	}()
	// A sequence of the profile of snapshots writes them of its cache, and starts from one of the last at every
	// second restart.
	var snaps *snapshots
	if q.Profile() == stmttest.Snapshots && i.memory == nil {
		snaps = p.startSnapshots(r.Uint64(), options)
	}
	var log []string
	fail := func(format string, args ...any) string {
		return fmt.Sprintf("seed %v, after\n%v\n%v", seed, strings.Join(log, "\n"), fmt.Sprintf(format, args...))
	}
	// Include the full opening at the default length. Fuzz inputs
	// and non-default replay lengths still control how many calls run.
	if y != nil && atDefault("length") {
		n = max(n, q.OpeningLen())
	}
	for range n {
		if snaps != nil && r.IntN(12) == 0 {
			log = append(log, "-- write a snapshot")
			if _, failure := p.takeSnapshot(snaps, "the instance"); failure != "" {
				return fail("%v", failure)
			}
		}
		if snaps != nil && restarts && len(snaps.taken) > 0 && r.IntN(15) == 0 {
			taken := snaps.taken[len(snaps.taken)-1-r.IntN(min(3, len(snaps.taken)))].name
			log = append(log, fmt.Sprint("-- restart from the snapshot ", taken))
			if failure := p.restartFromSnapshot(snaps, taken, options, r.Uint64()); failure != "" {
				return fail("%v", failure)
			}
			p.count("snapshots: restart from a snapshot")
			if got, want := i.state(), p.o.state(t); got != want {
				return fail("after the restart from a snapshot the engine holds\n%v\nand SQLite\n%v", got, want)
			}
		}
		if restarts && r.IntN(10) == 0 {
			empty := r.IntN(2) == 0
			log = append(log, fmt.Sprint("-- restart, with an empty cache: ", empty))
			if p.o.indexes(t) != "" {
				p.count(map[bool]string{true: "replay of indexes into an empty cache", false: "restart with indexes in the cache"}[empty])
			}
			if snaps != nil && empty {
				if failure := p.restartOnEmpty(snaps, options); failure != "" {
					return fail("%v", failure)
				}
			} else {
				i.restart(empty, options)
			}
			if got, want := i.state(), p.o.state(t); got != want {
				return fail("after the restart the engine holds\n%v\nand SQLite\n%v", got, want)
			}
		}
		c := q.Next()
		log = append(log, fmt.Sprintf("%v -- with %#v%v", c.Src, c.Args, atTime(c)))
		if failure := p.stepAt(c); failure != "" {
			return fail("%v", failure)
		}
		if failure := p.determined(c); failure != "" {
			return fail("%v", failure)
		}
		if failure := p.reachForms(c); failure != "" {
			return fail("%v", failure)
		}
	}
	if crossed := i.forms.Crossed.Load() + p.other.forms.Crossed.Load(); crossed > 0 {
		return fail("%v scans of a join ended before one that started after them", crossed)
	}
	want := p.o.state(t)
	if got := i.state(); got != want {
		return fail("at the end the engine holds\n%v\nand SQLite\n%v", got, want)
	}
	if got := p.other.state(); got != want {
		return fail("at the end the other engine, which reads the rows the other way, holds\n%v\nand SQLite\n%v", got, want)
	}
	if snaps != nil {
		if failure := p.replaysAlike(snaps, options); failure != "" {
			return fail("%v", failure)
		}
	}
	return ""
}

// determined runs the query of the call c, whose answer of the engine is that of the last step, again on the
// instance, with every scan forward and then with every one backward, and gives what [differentAnswers] says of the
// three answers, or "". The runs are in the state in which the step left the tables, and count nothing but
// themselves, for a sequence of [stmttest.Forward].
func (p *pair) determined(c stmttest.Call) string {
	p.t.Helper()
	s, promises := determinedSelect(c)
	if s == nil || p.last.err == "not supported" || p.i.e.Directed() {
		return ""
	}
	path, computed := p.i.e.ForcedPath(), p.computed
	p.i.force = c.Typed
	defer func() {
		p.i.force = nil
		p.i.e.SetPath(path)
		p.computed = computed
	}()
	answers := []answer{p.last}
	for _, backward := range []bool{false, true} {
		if !c.At.IsZero() {
			p.i.clock.set(c.At)
			p.i.clock.moveWithin()
		}
		again := path
		again.Forward, again.Backward = !backward, backward
		p.i.e.SetPath(again)
		answers = append(answers, p.i.queryValues(c.Src, values(c.Args)))
	}
	if failure := differentAnswers(answers, promises); failure != "" {
		return fmt.Sprintf("%q with %#v: %v", c.Src, c.Args, failure)
	}
	if p.forward {
		p.count("forward: select run again in each direction")
	}
	return ""
}

// determinedSelect gives the select of the call c if two runs of it in one state must give one answer, whichever way
// they read, and nil for any other text: one that calls randomblob or has a random order, one that does not run
// through Query, and one whose arguments are not one for each parameter. promises is whether the direction does not
// decide which error comes first either: under a LIMIT, and for the one row of an aggregate.
func determinedSelect(c stmttest.Call) (s *stmt.Select, promises bool) {
	parsed, err := stmt.Check(c.Src)
	s, ok := parsed.(*stmt.Select)
	if err != nil || !ok || !c.Query || c.Wrong != "" || c.Statements > 0 || strings.Contains(strings.ToLower(c.Src), "randomblob") || s.Random {
		return nil, false
	}
	return s, s.Limited() || s.HasAggregate() && s.GroupBy == nil
}

// differentAnswers says how the answers of runs of one select in one state differ in more than the direction in which
// they read may decide, or gives "". It decides which of several errors comes first and the rows before it, unless the
// select promises one, and nothing else.
func differentAnswers(answers []answer, promises bool) string {
	first := answers[0]
	for _, a := range answers[1:] {
		same := (a.err == "") == (first.err == "")
		switch {
		case same && promises:
			same = a.err == first.err && a.message == first.message && slices.Equal(a.rows, first.rows) && slices.Equal(a.before, first.before)
		case same && a.err == "":
			same = slices.Equal(a.rows, first.rows)
		}
		if !same {
			return fmt.Sprintf("the answer depends on the direction of the scans: one run gives %v (%v), and another %v (%v)", first, first.message, a, a.message)
		}
	}
	return ""
}

func TestDifferentAnswers(t *testing.T) {
	value, overflow := answer{rows: []string{"9223372036854775807"}}, answer{err: "1/1: integer overflow", message: "integer overflow"}
	for _, test := range []struct {
		name     string
		answers  []answer
		promises bool
		differ   bool
	}{
		{"should refuse a value in one direction and an overflow in the other", []answer{value, value, overflow}, true, true},
		{"should refuse an overflow in one direction and a value in the other", []answer{overflow, value}, true, true},
		{"should refuse them where the select promises no first error too", []answer{value, overflow}, false, true},
		{"should refuse a zero of the other sign", []answer{{rows: []string{"real 0"}}, {rows: []string{"real -0"}}}, false, true},
		{"should refuse another order of the rows", []answer{{rows: []string{"1", "2"}}, {rows: []string{"2", "1"}}}, false, true},
		{"should refuse other rows before the error under a LIMIT", []answer{{err: "e", before: []string{"1"}}, {err: "e"}}, true, true},
		{"should take one overflow", []answer{overflow, overflow}, true, false},
		{"should take other rows before an error where the select promises none", []answer{{err: "e", before: []string{"1"}}, {err: "e"}}, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			is.Equal(t, test.differ, differentAnswers(test.answers, test.promises) != "")
		})
	}
}

// isForward reports whether s is a select of [stmttest.Forward] that [pair.checkBodyModel] judges without a body.
func isForward(t testing.TB, o *oracle, s stmt.Statement) bool {
	t.Helper()
	sel, ok := s.(*stmt.Select)
	return ok && sel.HasTable() && !lateral(t, o, s)
}

// reachForms counts what the call c, whose answer of the engine is that of the last step, reaches of CASE
// and the functions that give one of their arguments, or of the functions that compute their value from
// all of them, for the sequences that are of either, as [stmttest.FormsOf] says, and gives what is
// wrong with a refusal, as [judgeRefusal] says, or "".
func (p *pair) reachForms(c stmttest.Call) string {
	p.t.Helper()
	forms := stmttest.FormsOf(p.prefix)
	if forms == nil || c.Statements > 0 {
		return ""
	}
	if p.readOnly && strings.Contains(p.last.err, "attempt to write a readonly database") || strings.Contains(p.last.err, "no such table") {
		// The statement fails before the types of its values are looked at. A table is missing where the
		// transaction that created it was rolled back.
		return ""
	}
	count := func(kind string) { p.count(p.prefix + kind) }
	if failure := judgeForm(c, p.last, count); failure != "" {
		return fmt.Sprintf("%q, which gives %q: %v", c.Src, p.last.err, failure)
	}
	s, _ := stmt.Check(c.Src)
	if s == nil {
		return ""
	}
	if c.Follows != "" && p.last.err == "" {
		count("follows a refusal: " + c.Follows)
	}
	switch got := p.last; {
	case got.eval != nil:
		forms(s, got.eval.Span.Start, count)
	case got.err == "":
		forms(s, -1, count)
		if sel, ok := s.(*stmt.Select); ok && !joins(s) && sel.HasTable() && slices.ContainsFunc(stmttest.UntakenFailures(s), func(q stmttest.GroupRow) bool { return p.rows(q.SQL, q.Args) }) {
			count("an operand that would fail, and that no choice takes")
		}
	}
	return ""
}

// pair of the engine's instance i and SQLite o, which run the same statements.
type pair struct {
	t testing.TB
	i *instance
	o *oracle
	// empty is SQLite on an empty database, which prepares each text that the engine does not
	// support, and changes nothing.
	empty *oracle
	// prev is SQLite's count of changes after the statement before.
	prev int64
	// readOnly is set while the statements run in a read-only transaction.
	readOnly bool
	// other is a second instance of the engine, of the kind of i, that runs every call of the pair and
	// reads the rows another way: by a path that [otherPaths] gives where the engine of i reads as the
	// rules choose, and as the rules choose where it reads every row. See [pair.bothWays]. A statement
	// that [pair.checkListed] judges runs on it by the rules' path.
	other *instance
	// listedTooBig is set by [pair.listedOutcome] where a write gave `string or blob too big` that the
	// walk does not decide, which [pair.checkListed] then compares with SQLite's answer.
	listedTooBig bool
	// aggSubEmpty and aggSubIndex are set by [pair.listedOutcome] on the primary instance for a
	// statement with an aggregate scalar subquery, and counted only after the statement's answer is
	// read and compared with SQLite.
	aggSubEmpty bool
	aggSubIndex bool
	// aggOverflow records a checked SQLite error during aggregate finalization.
	aggOverflow bool
	// aggMatched is the count of passing rows of the last compared aggregate select on the primary
	// instance.
	aggMatched int64
	// ways counts the calls of [pair.bothWays], which takes the paths of the other instance in turn.
	ways int
	// last is the engine's answer of the last call of [pair.step].
	last answer

	// otherOrdered is the answer of the other instance to the query of the call of [pair.bothWays], if
	// it is a select with ORDER BY or LIMIT, or a write with RETURNING, that gives rows on both, which
	// [pair.step] compares with SQLite in order, or nil.
	otherOrdered *answer
	// rnd draws the candidates of [pair.everyPath], from a seed of the pair's own, so that the
	// sequence draws as it would without them.
	rnd *rand.Rand
	// inTx is set while the statements run in a transaction.
	inTx bool
	// evaluatedInTx is set after a statement with arithmetic failed with an evaluation error in the
	// write transaction that is open, until a later statement of it succeeds, for
	// [pair.reachOfArithmetic].
	evaluatedInTx bool
	// allPaths is set for a pair whose [pair.everyPath] runs each WHERE by every candidate, and not by
	// [pathSample] of them.
	allPaths bool
	// wrote is set while the statements run in a write transaction in which a statement changed
	// rows.
	wrote bool
	// found holds the tables, folded, that a create table if not exists of the sequence found, and
	// that no drop table dropped since, for [pair.reach].
	found map[string]bool
	y     tally
	// computed holds the values of the subqueries that the instance computed for the call of
	// [pair.step], or nil; see [subqueryCall].
	computed []*s4qlpb.Value
	// sub is what the pair knows of the subqueries of the call of [pair.step], or nil.
	sub *subqueryCall
	// ran holds the texts of the statements with subqueries that the pair ran, for [pair.reachSubquery].
	ran map[string]bool
	// walking is set while [pair.several] runs the statements of a text of several statements one
	// after another on the instance, which the other instance runs in one call.
	walking bool
	// severalFailed is set after a text of several statements failed in the transaction that is open.
	severalFailed bool
	// lastText is the text of the last call with text of ||, lower, or hex, for [pair.reachOfText].
	lastText string
	// joins is set for a sequence whose joins [pair.checkJoinModel] judges, as
	// [stmttest.Profile.DrawsJoins] says, and prefix is the start of the kinds of its refusals.
	joins bool
	// sets is set for one of [stmttest.InSubquery].
	sets   bool
	prefix string
	// inserting is set for one of [stmttest.InsertSelect], for the names of what it counts.
	inserting bool
	// repaired is whether [pair.checkInsertSelect] gave the other instance the rows of the instance, in statements of its
	// own, after an insert that no model holds. The two logs then differ, as they may.
	repaired bool
	// correlated is set for one of [stmttest.CorrelatedSubqueries], whose statements [pair.checkLateral] judges.
	correlated bool
	// filters is what [filtersOf] gives for the profile of the sequence, whose statements with an OR, a LIKE,
	// or IN of a subquery [pair.checkFilter] judges by the model, or "".
	filters string
	// returnings is set for a sequence of [stmttest.ReturningExprs], whose statements
	// [pair.checkReturning] judges by the model alone.
	returnings bool
	// distinct is set for a sequence of [stmttest.Distinct], as joins is, for [pair.checkDistinctModel].
	distinct bool
	// countDistinct is set for a sequence of [stmttest.CountDistinct], for [pair.checkCountDistinctModel].
	countDistinct bool
	// keys is set for a sequence of [stmttest.Keys], [stmttest.Unique], or [stmttest.InLookups], each select
	// of which a model judges, uniques for one of the second, whose updates [pair.runUpdate] runs in SQLite,
	// and lookups for one of the third, whose events [pair.reachLookups] reads.
	keys, uniques, lookups bool
	// accesses is set for a sequence of [stmttest.Accesses], whose events [pair.reachAccess] reads.
	accesses bool
	// event is that of the last write of a sequence of [stmttest.InLookups] or of [stmttest.Accesses].
	event map[string]string
	// foreigns is set for a sequence of [stmttest.Profile.HasForeignKeys], whose statements other than selects
	// [pair.checkKeyed] judges.
	foreigns bool
	// nested is set for a sequence of [stmttest.Nested], whose statements [pair.checkNested] judges.
	nested bool
	// fuzzed is set for the texts of [FuzzSQL], which meet tables with foreign keys in no profile.
	fuzzed bool
	// bodies is set for a sequence of [stmttest.CTE], as joins is, for [pair.checkBodyModel], and unions with it
	// for one of [stmttest.Union].
	bodies, unions bool
	// bodyJoins is set for a sequence of [stmttest.BodyJoins].
	bodyJoins bool
	// answers is set for a sequence of [stmttest.BodyAnswers], with bodies.
	answers bool
	// json is set for a sequence of [stmttest.JSON], for [pair.stepJSON].
	json bool
	// exprs is set for a sequence of [stmttest.ValuesExprs].
	exprs bool
	// insertErrors is set for a sequence of [stmttest.InsertErrors].
	insertErrors bool
	// params is set for a sequence of [stmttest.Params], each call of which [pair.checkParams] judges.
	params bool
	// adds is set for a sequence of [stmttest.AddColumns], whose statements SQLite runs on a twin too, as
	// [pair.addsColumns] sets it.
	adds bool
	// drops is set for a sequence of [stmttest.DropColumns]. freed holds the types of the columns that were
	// dropped, as [pair.dropReached] says, and dropping that of the column of the statement.
	drops    bool
	freed    map[string]string
	dropping string
	// renames is set for a sequence of [stmttest.AlterRename].
	renames bool
	// windows is set for a sequence of [stmttest.Windows], for [pair.checkWindowModel].
	windows bool
	// schemas is set for a sequence of [stmttest.Schema], for [pair.checkSchema].
	schemas bool
	// uniqueOrders is set for a sequence of [stmttest.UniqueOrder] or [stmttest.LimitText], with keys and windows.
	uniqueOrders bool
	// forward is set for a sequence of [stmttest.Forward], every select of which [pair.checkBodyModel] judges, but for
	// those with a correlated subquery.
	forward bool
	// crosses is the profile of a sequence whose statements their text judges, which [pair.crossed] counts, or nil.
	crosses *stmttest.Profile
	// orders is set for a sequence of [stmttest.Ordered], whose statements [orderedReached] judges and counts.
	orders bool
}

// newPair of the instance i and SQLite, with the length limit of i, and a second instance of the
// engine of the kind of i, on a database in memory or on the core with the length limit of i and with
// buffers that follow from the seed of i.
func newPair(t testing.TB, i *instance, y tally) *pair {
	t.Helper()
	return newPairWith(t, i, y, engine.Options{})
}

// newPairWith is [newPair] with the options of the other instance on the core, options.
func newPairWith(t testing.TB, i *instance, y tally, options engine.Options) *pair {
	t.Helper()
	p := &pair{t: t, i: i, o: newOracle(t), empty: newOracle(t), found: map[string]bool{}, ran: map[string]bool{}, y: y, rnd: rand.New(rand.NewPCG(0, 0x9a7))}
	if i.memory != nil {
		p.other = newMemoryInstance(t)
	} else {
		// Its seed follows from that of i, since the tests count what it reads too, such as the row at which it
		// fails first.
		p.other = newInstanceSeeded(t, options, nil, i.limit, ^i.seed)
		p.other.planted = i.planted
	}
	p.i.names, p.other.names, p.other.salt = p.o, p.o, 1
	testshard.Cleanup(t, p.o.close)
	testshard.Cleanup(t, p.empty.close)
	p.o.y = y
	if i.limit > 0 {
		p.o.lengthLimit(t, i.limit)
	}
	return p
}

// beginTx begins a transaction on both instances of the pair and on SQLite, read-only if readOnly.
func (p *pair) beginTx(readOnly bool) {
	p.t.Helper()
	for _, c := range []*engine.Conn{p.i.c, p.other.c} {
		if readOnly {
			is.NotError(p.t, c.BeginReadOnly(p.t.Context()))
		} else {
			is.NotError(p.t, c.Begin(p.t.Context()))
		}
	}
	for _, src := range oracleBegin(readOnly) {
		is.Equal(p.t, "", p.o.run(p.t, src).err, src)
	}
	p.inTx, p.readOnly = true, readOnly
}

// endTx ends the open transaction on both instances of the pair and on SQLite, with a commit if
// commit and with a roll back otherwise.
func (p *pair) endTx(commit bool) {
	p.t.Helper()
	for _, c := range []*engine.Conn{p.i.c, p.other.c} {
		if commit {
			is.NotError(p.t, c.Commit(p.t.Context()))
		} else {
			is.NotError(p.t, c.Rollback(p.t.Context()))
		}
	}
	for _, src := range oracleEnd(p.readOnly, commit) {
		is.Equal(p.t, "", p.o.run(p.t, src).err, src)
	}
	p.inTx, p.readOnly = false, false
	is.Equal(p.t, "", p.sameSchema(map[bool]string{true: "commit", false: "rollback"}[commit]))
}

// runTxCommand runs src on the pair if it is "begin", "begin read only", "commit", or "rollback",
// and reports whether it ran one.
func (p *pair) runTxCommand(src string) bool {
	p.t.Helper()
	switch src {
	case "begin", "begin read only":
		p.beginTx(src != "begin")
		return true
	case "commit", "rollback":
		p.endTx(src == "commit")
		return true
	default:
		return false
	}
}

// atTime is the time at which the call c runs, for the log of its statements.
func atTime(c stmttest.Call) string {
	if c.At.IsZero() {
		return ""
	}
	return " at " + c.At.Format(time.RFC3339Nano)
}

// stepInsertError is [pair.step] for the call c of a sequence of [stmttest.InsertErrors]. It also requires an
// event of the call, and that an error of the text has the offset of SQLite's: two names in one text can give
// one message.
func (p *pair) stepInsertError(c stmttest.Call) string {
	p.t.Helper()
	if p.i.events != nil {
		p.i.events.start()
	}
	failure := p.step(c)
	if p.i.events != nil {
		if events := p.i.events.stop(); failure == "" && len(events) == 0 {
			return fmt.Sprintf("%q: the statement logs no event", c.Src)
		}
	}
	if failure != "" {
		return failure
	}
	if se := p.o.prepare(p.t, c.Src); se != nil && p.last.err != "not supported" && p.last.offset != se.Offset {
		return fmt.Sprintf("%q: the engine gives %v at the offset %v, and SQLite %v at %v", c.Src, p.last, p.last.offset, se.Message, se.Offset)
	}
	stmttest.InsertErrorKinds(c, p.last.err, func(kind string) { p.count("insert errors: " + kind) })
	return ""
}

// stepAt is [pair.step] at the time of the call c, if it has one: SQLite's clock stands at it, and that of
// each instance gives it at its first read by a statement and a later time at every other read, as
// [clock] says. It counts what the call reached of the time.
func (p *pair) stepAt(c stmttest.Call) string {
	p.t.Helper()
	p.last = answer{}
	defer func() {
		if zero := zeroFailure(c.Src, p.last); p.y != nil && zero != "" {
			p.count("zeros: " + zero)
		}
	}()
	if p.params {
		return p.checkParams(c)
	}
	if c.At.IsZero() {
		if p.insertErrors {
			return p.stepInsertError(c)
		}
		failure := p.step(c)
		if failure == "" && p.adds {
			addReached(c, p.last.err, func(kind string) { p.count("addcolumn: " + kind) })
		}
		if failure == "" && p.drops && p.last.err == "" {
			p.dropReached(c, func(kind string) { p.count("alterdrop: " + kind) })
		}
		if failure == "" && p.renames {
			renameReached(c, p.last.err, func(kind string) { p.count("renames: " + kind) })
		}
		return failure
	}
	for _, i := range []*instance{p.i, p.other} {
		i.clock.set(c.At)
		i.clock.moveWithin()
	}
	p.o.setClock(c.At)
	failure := p.step(c)
	if failure != "" {
		return failure
	}
	if p.exprs {
		return ""
	}
	timeReached(c, p.last, func(kind string) { p.count("time: " + kind) })
	return ""
}

// timeReached counts with count what the call c of the profile of the time reached, whose answer is a:
// each form that reads the time in its place, the edge of the calendar at which the statement ran, a
// default that an insert computed, the errors of an expression with the time, and what follows a refusal.
func timeReached(c stmttest.Call, a answer, count func(kind string)) {
	s, _ := stmt.Check(c.Src)
	if s == nil {
		return
	}
	kinds := stmttest.TimeKinds(s)
	switch {
	case a.err == "":
		for _, kind := range kinds {
			count(kind)
		}
		insert, ok := s.(*stmt.Insert)
		if ok {
			// Each column of the two tables that holds the time has a default that reads it, and no insert
			// gives all of them a value.
			count("default computed by an insert into " + insert.Table.Value)
		}
		if edge := stmttest.InstantKind(c.At); edge != "" && (ok || len(kinds) > 0) {
			count("statement at " + edge)
		}
		if c.Follows != "" {
			count("follows a refusal: " + c.Follows)
		}
	case a.eval != nil && len(kinds) > 0:
		count("evaluation error: " + a.eval.Kind.Error())
	}
}

// of sets what the pair judges by a model for the statements of the profile.
func (p *pair) of(profile *stmttest.Profile) {
	p.sets, p.filters = profile == stmttest.InSubquery, filtersOf(profile)
	p.correlated = profile == stmttest.CorrelatedSubqueries
	p.joins, p.prefix = profile.DrawsJoins(), profile.RefusalKind()
	p.distinct, p.countDistinct = profile == stmttest.Distinct, profile == stmttest.CountDistinct
	p.bodies, p.uniques = profile == stmttest.CTE || profile == stmttest.Union || profile == stmttest.BodyAnswers, profile == stmttest.Unique
	p.accesses = profile == stmttest.Accesses
	p.lookups, p.uniqueOrders = profile == stmttest.InLookups, profile == stmttest.UniqueOrder || profile == stmttest.LimitText
	// The text judges the writes of chains of bodies.
	p.foreigns, p.renames = profile.HasForeignKeys() && !profile.BodyChains, profile == stmttest.AlterRename
	p.keys = profile == stmttest.Keys || p.uniques || p.lookups || p.accesses || profile.OfForeignKeys() || p.renames || p.uniqueOrders
	p.unions, p.bodyJoins = profile == stmttest.Union, profile == stmttest.BodyJoins
	if p.crosses, p.orders = nil, profile == stmttest.Ordered; profile.JudgedByText() {
		p.crosses = profile
	}
	p.schemas = profile == stmttest.Schema
	p.params, p.nested = profile == stmttest.Params, profile == stmttest.Nested
	p.inserting = profile == stmttest.InsertSelect
	p.json, p.answers = profile == stmttest.JSON, profile == stmttest.BodyAnswers
	p.insertErrors = profile == stmttest.InsertErrors
	p.forward = profile == stmttest.Forward
	p.o.reals = p.forward || p.orders || profile == stmttest.LimitText || profile == stmttest.Like
}

// orderedReached gives count what the answer a to the call c of [stmttest.Ordered] reached: its form with the outcome,
// how many rows it has, also before an error. A
// refusal must be one that the call was drawn for. It gives what is wrong, or "".
func orderedReached(c stmttest.Call, a answer, count func(kind string)) string {
	s, _ := stmt.Check(c.Src)
	form := stmttest.OrderedForm(s)
	if form == "" {
		return ""
	}
	if strings.HasPrefix(a.err, "1/1: no such table: ") {
		// The transaction that created the table was rolled back, and SQLite gives the error too.
		return ""
	}
	if a.err == "not supported" && c.Unserved(a.message) {
		count("ordered: " + form + ": refused without its index")
		return ""
	}
	if opens(a) {
		// [openOrder.judge] says whether the order of the rows is open.
		return ""
	}
	if a.err == "not supported" && c.Refusal == "" {
		return fmt.Sprintf("%q with %#v: the engine refuses it: %v", c.Src, c.Args, a.message)
	}
	if failure := judgeForm(c, a, func(kind string) { count("ordered: " + kind) }); failure != "" || a.err == "not supported" {
		return failure
	}
	rows := func(n int) string {
		switch n {
		case 0:
			return "no row"
		case 1:
			return "one row"
		}
		return "several rows"
	}
	switch {
	case a.eval != nil:
		count("ordered: " + form + ": " + a.eval.Kind.Error() + " after " + rows(len(a.before)))
		return ""
	case a.err != "":
		count("ordered: " + form + ": " + a.err)
		return ""
	}
	count("ordered: " + form + ": " + rows(len(a.rows)))
	if _, ok := s.(*stmt.Select); ok && slices.ContainsFunc(a.rows, func(row string) bool { return strings.Contains(row, "real ") }) {
		count("ordered: " + form + ": rows with a real")
	}
	if c.Follows != "" {
		count("ordered: follows a refusal: " + c.Follows)
	}
	return ""
}

// crossed counts the outcome of the last call, of the statement s of the profile that its text judges, by its form.
func (p *pair) crossed(s stmt.Statement) {
	if s == nil {
		return
	}
	if form := p.crosses.TextForm(s); form != "" {
		p.count(p.crosses.Name + ": " + form + ": " + crossedOutcome(p.last))
	}
}

// crossedOutcome names the outcome a of a statement that its text judges.
func crossedOutcome(a answer) string {
	switch {
	case a.eval != nil:
		return a.eval.Kind.Error()
	case a.err == "" && len(a.rows) > 0:
		return "rows"
	case a.err == "":
		return "ran"
	case a.err == tooBig:
		return "too big"
	case a.err == "not supported":
		return "refused"
	}
	return a.err
}

// refusalKindOf names the kind of a refusal of the call c by its profile.
func (p *pair) refusalKindOf(c stmttest.Call) string {
	switch {
	case p.uniqueOrders:
		return p.prefix
	case p.inserting:
		return "insertselect: "
	case p.forward:
		return "forward: "
	case p.correlated:
		return "correlated: "
	case p.distinct:
		return "distinct: "
	case p.countDistinct:
		return "countdistinct: "
	case p.unions:
		return "union: "
	case p.bodyJoins:
		return "bodyjoins: "
	case p.answers:
		return "answers: "
	case p.bodies:
		return "cte: "
	case p.returnings:
		return "returning: "
	case p.windows:
		return "windows: "
	case p.exprs:
		return "values: "
	case p.insertErrors:
		return "insert errors: "
	case p.params:
		return "params: "
	case p.adds:
		return "addcolumn: "
	case p.schemas:
		return "schema: "
	case p.drops:
		return "alterdrop: "
	case !c.At.IsZero():
		return "time: "
	case p.filters != "":
		return p.filters + ": "
	case p.uniques:
		return "unique: "
	case p.renames:
		return "renames: "
	case p.foreigns:
		return p.prefix
	case p.lookups:
		return "inlookup: "
	case p.accesses:
		return "access: "
	case p.nested:
		return "nested: "
	case p.orders:
		return "ordered: "
	case p.keys:
		return "keys: "
	}
	return "joins: "
}

// step runs the call c on the engine, through Query if c.Query and through Exec otherwise, with the
// values of its arguments, and on SQLite, and compares what each gives, the count of changes, and the
// last insert rowid. A text that the engine does not support is not run in SQLite: it must not be a
// statement of slices 1 and 2, which c.Supported says it is, and SQLite must prepare it on an empty
// database without a syntax error. A call that the engine refuses for its arguments is not run in
// SQLite either, and must be refused as s4ql's rule says, which [checkArguments] checks. A text of
// several statements through Exec runs as [pair.several] says. step gives what differs, or "".
//
// An insert of several rows must also do what the inserts of its rows do, as [pair.checkWalk] says. After a
// statement that can change the schema, sqlite_master must hold what it does in SQLite, as [pair.sameSchema] says.
func (p *pair) step(c stmttest.Call) string {
	p.t.Helper()
	p.last = answer{}
	if c.Statements == 0 && !p.walking {
		failure, done := p.judgeZeros(c)
		if done {
			return failure
		}
		p.o.zeroed, p.o.engine = c.Src, &p.i.last
		defer func() { p.o.zeroed, p.o.engine = "", nil }()
	}
	p.o.judged = c.Src
	open, ok := p.o.opened(p.t, c.Src, c.Args)
	if ok && c.Statements == 0 && !p.walking {
		// The select is judged before it runs, since no model holds one whose rows are left open. One of a text of several runs once,
		// as its events are counted.
		run := p.i.execValues
		if c.Query {
			run = p.i.queryValues
		}
		if open.random || open.refusal != "" {
			got := run(c.Src, values(c.Args))
			if failure, done := open.judge(p.t, p.o, c, got, p.count); done {
				p.last = got
				p.y.add(c.Src, got)
				return failure
			}
		}
	}
	failure := p.stepOf(c)
	if ok && c.Statements == 0 && (opens(p.last) || p.walking && open.random) {
		failure, _ = open.judge(p.t, p.o, c, p.last, p.count)
	}
	return failure
}

// stepOf is [pair.step] of a call that is no select whose rows are left open.
func (p *pair) stepOf(c stmttest.Call) string {
	p.t.Helper()
	compared := func(failure string) string {
		if failure == "" && !p.walking && stmttest.ChangesSchema(c.Src) {
			return p.sameSchema(c.Src)
		}
		return failure
	}
	if s, _ := stmt.Check(c.Src); s != nil {
		if _, _, _, ok := renames(s); ok {
			return compared(p.checkRename(c, s))
		}
	}
	rules, adds := p.o.sumsOf(p.t, c.Src, c.Args)
	if adds {
		if failure, done := p.checkSums(c, rules); done {
			return failure
		}
	}
	if p.foreigns && (c.Query || c.Statements == 0) {
		s, _ := stmt.Check(c.Src)
		if _, ok := s.(*stmt.Select); !ok {
			return compared(p.checkKeyed(c))
		}
	}
	if p.drops && (c.Query || c.Statements == 0) {
		if s, _ := stmt.Check(c.Src); keyedSchema(s) {
			return compared(p.checkKeyed(c))
		}
	}
	if p.nested && (c.Query || c.Statements == 0) {
		return p.checkNested(c)
	}
	if p.fuzzed {
		if failure, held := p.fuzzKeyed(c); held {
			return compared(failure)
		}
	}
	if s, err := stmt.Check(c.Src); err == nil && stmttest.HasValueExpressions(s) {
		return p.checkInsertValues(c, s.(*stmt.Insert))
	} else if err == nil && insertsSelect(s) {
		return p.checkInsertSelect(c, s.(*stmt.Insert))
	}
	var walk *insertWalk
	if !p.drops {
		// Rows that reference each other come in one statement, and one of them alone breaks its key.
		walk = p.walkInsert(c)
	}
	p.o.unknown = ""
	step := p.stepAlone
	if p.json {
		step = p.stepJSON
	}
	failure := step(c)
	if failure != "" && len(rules.strict) > 0 && c.Query {
		rules.answered(p.last)
		if s, _ := stmt.Check(c.Src); p.last.err == "1/1: integer overflow" && p.o.trial(p.t, c.Src, oracleArgs(c.Args), false).err == p.last.err {
			p.count("adding: overflows in another order than SQLite's")
			failure = judgeText(p.t, p.o, c, s, p.last)
			if failure == "" && p.other != nil {
				failure = judgeText(p.t, p.o, c, s, p.other.queryValues(c.Src, values(c.Args)))
			}
		}
	}
	if failure == "" {
		failure = p.o.unknown
	}
	if failure == "" && p.last.err == "not supported" && len(p.last.before) > 0 {
		failure = fmt.Sprintf("%q with %#v: the engine refuses it after the rows %q", c.Src, c.Args, p.last.before)
	}
	if failure == "" && adds && c.Query {
		s, _ := stmt.Check(c.Src)
		if failure = p.o.tiedSums(p.t, c.Src, s, oracleArgs(c.Args), rules.tied, p.last); failure == "" {
			p.o.bySums(p.t, c.Src, oracleArgs(c.Args), rules, p.last, p.count)
		}
	}
	if failure == "" && walk != nil {
		failure = p.checkWalk(c, walk)
	}
	if p.crosses != nil && failure == "" {
		s, _ := stmt.Check(c.Src)
		p.crossed(s)
	}
	if p.orders && failure == "" {
		failure = orderedReached(c, p.last, p.count)
	}
	if judged, done := rules.judge(c.Src, c.Args, p.last); adds && done {
		// No model says whether the order can tie, and the ones of the statement know no such refusal.
		return judged
	}
	if s, _ := stmt.Check(c.Src); adds && c.Query && failure == "" {
		if _, ok := s.(*stmt.Select); ok {
			failure = p.o.sumsMove(p.t, c.Src, oracleArgs(c.Args), p.last)
		}
	}
	return compared(failure)
}

// aliased reports whether s is a select of one table with an alias.
func aliased(s stmt.Statement) bool {
	sel, ok := s.(*stmt.Select)
	return ok && sel.HasTable() && sel.Joins == nil && sel.Alias.Raw != ""
}

// stepAlone is [pair.step] but for the walk of an insert of several rows.
func (p *pair) stepAlone(c stmttest.Call) string {
	t, i, o := p.t, p.i, p.o
	t.Helper()
	o.judged = c.Src
	if c.Statements > 0 && !c.Query {
		return p.several(c)
	}
	src := c.Src
	if s, err := stmt.Check(src); err == nil {
		if add, ok := s.(*stmt.AddColumn); ok {
			return p.checkAddColumn(c, add)
		}
		if sel, ok := s.(*stmt.Select); ok && p.schemas {
			return p.checkSchema(c, sel)
		}
		if p.schemas && isChange(s) && len(subqueriesIn(s)) > 0 {
			return p.checkFilterWrite(c, s)
		}
		if drop, ok := s.(*stmt.DropColumn); ok {
			return p.checkDropColumn(c, drop)
		}
	}
	if s, err := stmt.Check(src); err == nil && joinsBodies(s) {
		if p.bodyJoins || p.bodies {
			return p.checkBodyJoin(c, s.(*stmt.Select))
		}
		return p.checkBody(c, s.(*stmt.Select))
	}
	if s, err := stmt.Check(src); err == nil && (bodies(s) || p.forward && isForward(t, o, s)) {
		if p.bodies || p.windows || p.forward {
			return p.checkBodyModel(c, s.(*stmt.Select))
		}
		return p.checkBody(c, s.(*stmt.Select))
	}
	if s, err := stmt.Check(src); err == nil && returnsMore(s) {
		return p.checkReturning(c, s)
	}
	if s, err := stmt.Check(src); err == nil && hasWindow(s) {
		if p.windows {
			return p.checkWindowModel(c, s.(*stmt.Select))
		}
		return p.checkWindow(c, s.(*stmt.Select))
	}
	if s, err := stmt.Check(src); err == nil && lateral(t, o, s) && (p.correlated || o.prepare(t, src) == nil) {
		return p.checkLateral(c, s)
	}
	if s, err := stmt.Check(src); err == nil && stmttest.FormOf(s) != "" && !distincts(s) {
		return p.checkFilter(c, s)
	}
	if s, err := stmt.Check(src); err == nil && (p.joins && (joins(s) && !distincts(s) || p.filters == "" && stmttest.FormsOf(p.prefix) == nil && ordersStar(s)) || p.keys && stmttest.Keyed(s)) {
		return p.checkJoinModel(c, s.(*stmt.Select))
	}
	if s, err := stmt.Check(src); err == nil && (p.countDistinct || p.keys) && countsDistinct(s) {
		return p.checkCountDistinctModel(c, s.(*stmt.Select))
	}
	if s, err := stmt.Check(src); err == nil && distincts(s) {
		if p.distinct || p.keys || p.params {
			return p.checkDistinctModel(c, s.(*stmt.Select))
		}
		return p.checkDistinct(c, s.(*stmt.Select))
	}
	// The rules below, and those of [pair.checkListed], know one table.
	if s, err := stmt.Check(src); err == nil && joins(s) {
		if failure := p.checkValues(c, s); failure != "" {
			return failure
		}
		if sel := s.(*stmt.Select); !p.modelled(c, sel) {
			return p.beyondModel(c)
		}
		return p.checkJoinModel(c, s.(*stmt.Select))
	} else if err == nil && p.namedTwice(c, s) {
		return ""
	} else if err == nil && (testsValue(s) || p.crosses != nil && aliased(s)) {
		return p.checkValues(c, s)
	} else if err == nil && listedStatement(s) {
		return p.checkListed(c, s)
	}
	// What SQLite gives for the subqueries of the call, before it runs, and the values that the
	// instance computes for them; see [subqueryCall].
	p.sub, p.computed = p.subqueriesOf(c), nil
	i.e.ObserveSubqueries(func(_ context.Context, vs []*s4qlpb.Value) []*s4qlpb.Value {
		p.computed = slices.Clone(vs)
		return vs
	})
	p.event = nil
	// An insert of several rows keeps its event itself, and looks nothing up.
	looks := (p.lookups || p.accesses) && i.events != nil && !strings.HasPrefix(src, "insert ")
	if looks {
		i.events.keep(true)
	}
	var got answer
	if c.Query {
		got = i.queryValues(src, values(c.Args))
	} else {
		got = i.execValues(src, values(c.Args))
	}
	if looks {
		p.event = i.events.keep(false)
	}
	p.last = got
	p.y.add(src, got)
	p.reach(c, got)
	// [pair.reachForms] judges the refusals of the profiles of forms.
	// A roll back can take a table back, whose error comes before a refusal.
	if missing := p.uniqueOrders && strings.Contains(got.err, "no such table: "); stmttest.FormsOf(p.prefix) == nil && !missing {
		if failure := judgeForm(c, got, func(kind string) { p.count(c.RefusalKind(p.refusalKindOf(c), kind)) }); failure != "" {
			return fmt.Sprintf("%q: %v", src, failure)
		}
	}
	if c.Decided != "" && got.err == "" {
		p.count(p.prefix + c.Decided)
	}
	if p.filters != "" && c.Follows != "" && got.err == "" {
		p.count(p.refusalKindOf(c) + "follows a refusal: " + c.Follows)
	}
	if failure := p.sub.check(t, "the engine", p.computed, p.count); failure != "" {
		return failure
	}
	if failure := p.bothWays(c, got); failure != "" {
		return failure
	}
	// Query checks one statement. An error in its declaration comes before the
	// refusal of a second statement, even when IF NOT EXISTS would hide the
	// error on the populated database. Exec checks each statement in [pair.several].
	if c.Query && c.Statements > 0 && utf8.ValidString(src) && !strings.ContainsRune(src, 0) {
		if err := p.empty.prepare(t, src); err != nil && sqloracle.IsActionMessage(err.Message) {
			p.y.compared()
			want := sqliteAnswer(t, err)
			if got.err != want.err || got.offset != want.offset {
				return fmt.Sprintf("%q: the engine gives %v at %d, and SQLite on an empty database %v at %d", src, got, got.offset, want, want.offset)
			}
			if i.changes != p.prev {
				return fmt.Sprintf("%q: the engine counts %v changes after the declaration error, and %v before", src, i.changes, p.prev)
			}
			return ""
		}
	}
	if kind, failure := checkArguments(c, got); kind != "" {
		if failure == "" {
			p.y.excused(kind)
		}
		return failure
	}
	// What is left has a value that a column can hold for each parameter, or a text that the engine
	// refuses before its arguments, a syntax error or no statement, which SQLite refuses before it
	// binds them, so that it runs in SQLite without them.
	args := oracleArgs(c.Args)
	s, err := stmt.Check(src)
	if err != nil || s == nil {
		args = nil
	}
	upsert, _ := s.(*stmt.Insert)
	if upsert != nil && !upsert.Conflict.Present() {
		upsert = nil
	}
	if kind, failure := p.checkLength(c, got); kind != "" {
		if failure == "" {
			p.y.excused(kind)
		}
		return failure
	}
	// An insert that computes a default has the order of [pair.checkDefault], which comes before the
	// rules of an insert and of an upsert.
	if insert, ok := s.(*stmt.Insert); ok {
		if kind, failure := p.checkDefault(c, insert, args, got); kind != "" {
			if failure == "" {
				p.y.excused(kind)
			}
			return failure
		}
	}
	// A statement with arithmetic has rules of its own for its types and its evaluation errors, as
	// [pair.checkArithmetic] says.
	check := p.checkType
	switch {
	case upsert != nil:
		check = func(c stmttest.Call, args []any, got answer) (string, string) {
			return p.checkUpsert(c, upsert, args, got)
		}
	case s != nil && expressed(s):
		check = func(c stmttest.Call, args []any, got answer) (string, string) {
			return p.checkArithmetic(c, s, args, got)
		}
	}
	if kind, failure := check(c, args, got); kind != "" || failure != "" {
		if failure == "" {
			if kind == excusedUpsertPart && got.err == tooBig {
				// A text of DO UPDATE that is too long sets the count of changes to 0 in the engine,
				// and the call did not run in SQLite, so SQLite's count is set to 0 to match.
				if !got.result.SetsChanges || got.result.Changes != 0 || i.changes != 0 {
					return fmt.Sprintf("%q: the engine's result is %+v (changes %v) after a text of DO UPDATE that is too long, and SQLite sets changes to 0", src, got.result, i.changes)
				}
				o.setChanges(t, 0)
				p.prev = 0
			}
			p.y.excused(kind)
		}
		return failure
	}
	if subqueryRowsOf(got) {
		// A statement without arithmetic whose subquery found a second row, where SQLite gives the value
		// of its first; one with arithmetic is judged by [pair.checkArithmetic].
		if why := p.justify(s, args, got.eval); why != "" {
			return fmt.Sprintf("%q with the arguments %#v: the engine gives %q, which %v", src, args, got.message, why)
		}
		p.y.excused(excusedSubqueryRows)
		return ""
	}
	if got.err == "not supported" && p.tooLongForCache(src, got.message) {
		p.y.excused(excusedCacheLimit)
		return ""
	}
	if got.err == "not supported" {
		// A statement of the generator and every statement that the pass supports are supported, but
		// for the refusals of their arguments and of the types of their values, which are checked
		// above, and a text that is not supported is one that SQLite accepts: SQLite prepares it on an
		// empty database without a syntax error.
		// The refusal is that of the pass.
		s, err := stmt.Check(src)
		if c.Supported || err == nil && s != nil {
			return fmt.Sprintf("%q: the engine does not support a statement that the pass supports: %v", src, got.message)
		}
		if err == nil || err.Error() != got.message {
			return fmt.Sprintf("%q: the engine refuses it with %q, and the pass with %v", src, got.message, err)
		}
		if m := syntaxOfNotSupported(t, p.empty, src); m != "" {
			return fmt.Sprintf("%q: the engine does not support it, and SQLite gives %v", src, m)
		}
		p.y.excused(excusedRefusal)
		return ""
	}
	if got.err == wrongArguments {
		return fmt.Sprintf("%q with %v arguments: the engine gives %q", src, len(c.Args), got.message)
	}
	before := p.prev
	if p.computed != nil {
		// SQLite runs the statement with the values of the subqueries that the instance computed, which
		// [pair.subqueriesOf] has checked, and every comparison below reads that statement.
		src, args = p.sub.flatten(p.computed)
	}
	// An update or an insert of several rows that the engine refuses for a record that is too long runs
	// in SQLite in a savepoint, which is rolled back, since SQLite does not measure every record of a
	// statement that writes many rows: see [pair.recordSlips] and [pair.rowsSlip].
	u, _ := stmt.Check(src)
	update, mayslip := u.(*stmt.Update)
	rows, ok := u.(*stmt.Insert)
	mayslip = (mayslip || ok && rows.More != nil) && got.err == tooBig && p.i.limit > 0
	if mayslip {
		is.Equal(t, "", o.run(t, "savepoint s4ql_record").err)
	}
	p.y.compared()
	inOrder := p.returnedInOrder(u, args)
	var want answer
	byRule := false
	if update != nil && p.uniques {
		var failure string
		if want, byRule, failure = p.runUpdate(update, src, args); failure != "" {
			return failure
		}
	} else {
		want = o.run(t, src, args...)
	}
	if want.err == tooBig && got.err != tooBig {
		// The engine succeeds, or fails as SQLite does without RETURNING; see [pair.returningTooBig].
		if unlimited, ok := p.returningTooBig(u, src, args); ok {
			// SQLite's rows without the limit, which the comparison below compares with the engine's.
			want = unlimited
			if want.String() == got.String() {
				p.y.excused(excusedReturningTooBig)
			}
		}
	}
	if mayslip {
		is.Equal(t, "", o.run(t, "rollback to s4ql_record").err)
		is.Equal(t, "", o.run(t, "release s4ql_record").err)
		if rows != nil && want.err != tooBig && p.rowsSlip(rows, src, args) {
			o.setChanges(t, i.changes)
			p.prev = i.changes
			p.y.excused(excusedRowsSlip)
			return ""
		}
		if update != nil && (want.err == "" || strings.Contains(want.err, "UNIQUE constraint failed")) && p.recordSlips(update, args, p.computed != nil) {
			p.y.excused(excusedRecordSlip)
			return ""
		}
	}
	if !c.Query {
		want.columns, want.rows = "", nil
	}
	plannerOrder := update != nil && !byRule && rowFailure(want.err) && p.checkUpdateOrder(update, args, p.computed != nil, got, want)
	if p.longCondition(src) && want.err == "" && got.err != tooBig {
		// Where SQLite gives rows, as it does for a blob literal, which it turns into NULL, the rule
		// decides alone.
		return fmt.Sprintf("%q with the arguments %v: a literal of a condition is longer than the length limit, and the engine gives %v, and the rule %q", src, args, got, tooBig)
	}
	// A statement that still has its subqueries here and did not fail is one whose subqueries the
	// engine did not compute, which it may only for a select of LIMIT 0, as [computesNone] says: it
	// must give no row, and SQLite runs its text, so that the rows of SQLite say whether the engine was
	// right. The comparisons of its order and its access below read a statement without a subquery, and
	// a select without a row has nothing for them. It is counted only through Query, where its rows
	// are compared. An update or a delete computes its subqueries whenever it does not fail.
	sel, isSelect := u.(*stmt.Select)
	uncomputed := isSelect && subqueried(sel) && got.err == ""
	if u != nil && subqueried(u) && got.err == "" && !computesNone(u, args) {
		return fmt.Sprintf("%q with the arguments %v: the engine gives %v without computing its subqueries, of a statement that is no select of LIMIT 0", src, args, got)
	}
	if uncomputed && c.Query {
		p.count("subquery that the engine did not compute, of a select that gave no row")
		if len(got.rows) > 0 {
			return fmt.Sprintf("%q with the arguments %v: the engine gives the rows %v without computing its subqueries", src, args, got.rows)
		}
	}
	// The rows of a query are compared in sequence, those of the instance and those of the other instance.
	differs := got.String() != want.String()
	if isSelect && !uncomputed && c.Query && got.err == "" && want.err == "" {
		if how := rowsDiffer(got, want); how != "" {
			return fmt.Sprintf("%q with the arguments %v: %v", src, args, how)
		}
		if p.otherOrdered != nil {
			if how := rowsDiffer(*p.otherOrdered, want); how != "" {
				return fmt.Sprintf("%q with the arguments %v: by the path of the other instance, %v", src, args, how)
			}
		}
		differs = false
	}
	if byRule && !differs {
		p.y.excused(excusedUniqueOrder)
		p.count("unique: update that the order of s4ql decides, and not that of SQLite, which " + map[bool]string{true: "succeeds", false: "fails"}[got.err == ""])
	}
	if differs {
		gap := knownGap(src, got, want)
		textGap := p.textDifference(c, got, want)
		switch {
		case textGap != "":
			p.y.excused(textGap)
		case startedTable(t, p.empty, src, got, want):
			p.y.excused(acceptedStartedTable)
		case want.err == tooBig && got.err == "" && (c.Query && p.sortTooBig(src, args, got) || !c.Query && isSelect && p.sortTooBig(src, args, i.queryValues(src, values(args)))):
			// A select through Exec gives no rows, so the engine gives them for this.
			p.y.excused(excusedSortTooBig)
		case got.err == tooBig && p.longCondition(src) && (want.err == "" || want.err == "20/20: datatype mismatch" && limitRefused(u, args)):
			// SQLite turns a blob literal that is too long into NULL, and then gives its error of an
			// argument of LIMIT that s4ql refuses after the length of the literal.
			p.y.excused(excusedLongCondition)
		case gap != "":
			p.y.excused(gap + knownGapSuffix)
		case plannerOrder:
			p.y.excused(excusedPlannerOrder)
		default:
			if failure := returnedAs(got, want); stmttest.ReturningOf(u).Present() && failure != "" {
				return fmt.Sprintf("%q with the arguments %v: %v", src, args, failure)
			}
			return fmt.Sprintf("%q with the arguments %v: the engine gives\n%v\nand SQLite\n%v", src, args, got, want)
		}
	}
	if isSelect && !uncomputed && c.Query && got.err == "" && want.err == "" {
		// The access of a select with arithmetic is that of its conditions that are not computed for
		// each row, which checkAccess compares with the model's choice for its reduced select.
		if failure := p.checkAccess(sel, args, got); failure != "" {
			return fmt.Sprintf("%q with the arguments %v: %v", src, args, failure)
		}
	}
	if c.Query && got.err == "" && want.err == "" {
		if failure := p.checkReturned(u, got, inOrder); failure != "" {
			return fmt.Sprintf("%q with the arguments %v: %v", src, args, failure)
		}
		if stmttest.ReturningOf(u).Present() {
			answers := []answer{got}
			if p.otherOrdered != nil {
				answers = append(answers, *p.otherOrdered)
			}
			for n, a := range answers {
				if failure := returnedAs(a, want); failure != "" {
					return fmt.Sprintf("%q with the arguments %v: %v%v", src, args, []string{"", "by the path of the other instance, "}[n], failure)
				}
			}
		}
	}
	// SQLite's count of changes: the engine's result sets it, and a statement that fails keeps it,
	// except one that fails while SQLite steps it, which sets it to 0: a broken constraint, an insert,
	// an update, or a delete in a read-only transaction, a change that computes abs of the smallest
	// integer or reads a text that is no JSON, and an insert or an update of a row whose record is too long, while its value, which
	// SQLite would refuse when it binds it, is not.
	changes, rowid := o.changes(t)
	p.prev = changes
	recordTooBig := want.err == tooBig && changesRows(src) && !slices.ContainsFunc(args, func(a any) bool { return byteLength(a) > p.i.limit })
	// A create of a unique index that rows break leaves the count, as every statement that writes no rows does.
	switch {
	case changesRows(src) && strings.HasPrefix(want.err, fmt.Sprint(sqlerr.CodeConstraint, "/")), strings.HasPrefix(want.err, fmt.Sprint(sqlerr.CodeReadOnly, "/")) && changesRows(src),
		(want.err == "1/1: integer overflow" || want.err == malformedJSON) && changesRows(src), recordTooBig:
		if changes != 0 {
			return fmt.Sprintf("%q: SQLite counts %v changes after a broken constraint, a refused change, an overflow, a text that is no JSON, or a record that is too long", src, changes)
		}
	case want.err != "" && changes != before:
		return fmt.Sprintf("%q: SQLite counts %v changes after its error, and %v before", src, changes, before)
	}
	if changes != i.changes {
		return fmt.Sprintf("%q: SQLite counts %v changes, and the engine's results %v", src, changes, i.changes)
	}
	if rowid != 0 {
		return fmt.Sprintf("%q: SQLite's last insert rowid is %v", src, rowid)
	}
	return ""
}

// sortTooBig reports whether the call of the query src, with the arguments args, whose answer of
// the engine is got, is the known difference of slice 13 under a length limit: a select with ORDER
// BY, which SQLite refuses with `string or blob too big` for the record of what it sorts of a row,
// and whose rows of s4ql are those that SQLite gives for it without the length limit, in order, as
// [ordered.compare] says. A select with a literal in a condition that is longer than the limit is
// not, as [pair.longCondition] says: the rule of the length of a literal refuses it in s4ql.
func (p *pair) sortTooBig(src string, args []any, got answer) bool {
	t, o := p.t, p.o
	t.Helper()
	s, _ := stmt.Check(src)
	sel, ok := s.(*stmt.Select)
	if !ok || sel.OrderBy == nil || p.i.limit == 0 || len(args) != sel.Parameters() || p.longCondition(src) ||
		slices.ContainsFunc(args, func(a any) bool { return byteLength(a) > p.i.limit }) {
		return false
	}
	want := o.unlimited(t, src, args...)
	return want.err == "" && rowsDiffer(got, want) == ""
}

// returningTooBig reports whether the call of src, the statement s, with the arguments args, which
// SQLite has just refused with `string or blob too big`, may be the known difference of slice 14
// under a lowered length limit, and gives SQLite's answer without the limit then: an insert, an
// update, or a delete with RETURNING, which SQLite refuses for the record of a row of RETURNING,
// longer than the row's record in the table, and which SQLite runs without RETURNING under the
// limit, in a savepoint that is rolled back, with success, or with the error that SQLite gives with
// RETURNING without the limit, of no length, as UNIQUE of a later row of an update gives it. The run
// without the limit changes SQLite's database,
// so the caller compares its answer with the engine's in place of the refusal.
func (p *pair) returningTooBig(s stmt.Statement, src string, args []any) (answer, bool) {
	t, o := p.t, p.o
	t.Helper()
	var r stmt.Returning
	switch s := s.(type) {
	case *stmt.Insert:
		r = s.Returning
	case *stmt.Update:
		r = s.Returning
	case *stmt.Delete:
		r = s.Returning
	}
	if !r.Present() || p.i.limit == 0 || len(args) != s.Parameters() || p.longCondition(src) {
		return answer{}, false
	}
	is.Equal(t, "", o.run(t, "savepoint s4ql_returning").err)
	without := o.run(t, src[:r.Span.Start]+src[r.Span.End:], args...)
	is.Equal(t, "", o.run(t, "rollback to s4ql_returning").err)
	is.Equal(t, "", o.run(t, "release s4ql_returning").err)
	if without.err == "" {
		return o.unlimited(t, src, args...), true
	}
	// An update of several rows builds the row of RETURNING of a row before it checks the constraints
	// of a later row, so a statement that fails on a later row without RETURNING, as on its key, fails
	// for the length of RETURNING with it. Under the difference s4ql gives the error without RETURNING,
	// which must be no error of a length and must be the one that SQLite gives without the limit.
	if strings.HasSuffix(without.err, "string or blob too big") {
		return answer{}, false
	}
	unlimited := o.unlimited(t, src, args...)
	if unlimited.err != without.err {
		return answer{}, false
	}
	return unlimited, true
}

// returnedInOrder of the update or the delete s with RETURNING, with the arguments args as SQLite
// binds them, before SQLite runs it: the rows that the statement gives, in the order in which the
// engine changes them, which is the order of the primary key of the rows that its WHERE finds. They
// are the rows of a select of the columns of RETURNING with the WHERE of s, before the change, in
// the order of the key, where a column that an update sets is its value, which the update gives
// every row that it finds. It gives nil for another statement, and where SQLite fails the select.
func (p *pair) returnedInOrder(s stmt.Statement, args []any) []string {
	t, o := p.t, p.o
	t.Helper()
	var (
		table stmt.Name
		where []stmt.Condition
		set   []stmt.Assignment
		r     stmt.Returning
	)
	switch s := s.(type) {
	case *stmt.Update:
		table, where, set, r = s.Table, s.Where, s.Set, s.Returning
	case *stmt.Delete:
		table, where, r = s.Table, s.Where, s.Returning
	default:
		return nil
	}
	// A statement with a subquery is flattened by [pair.step] once the engine has computed it, so one
	// that is not has failed before it changed a row, or can change none, and has no order of RETURNING
	// to check.
	if !r.Present() || len(args) != s.Parameters() || subqueried(s) {
		return nil
	}
	_, columns := o.columns(t, table.Value)
	if columns == nil {
		return nil
	}
	var names []string
	for _, c := range columns {
		if r.Columns == nil {
			names = append(names, c.Name)
		}
	}
	for _, c := range r.Columns {
		names = append(names, c.Value)
	}
	var list []string
	var bound []any
	for _, name := range names {
		term := stmttest.Quote(name)
		for _, a := range set {
			if a.Column.Fold() != fold(name) {
				continue
			}
			if a.Value.Expression.Present() {
				// SQLite computes the arithmetic on the row as it is, before the update, as the update
				// does.
				text, valueArgs := stmttest.TermText(a.Value, nil, args)
				term = text
				bound = append(bound, valueArgs...)
				continue
			}
			term = "?"
			bound = append(bound, termArg(a.Value, args))
		}
		list = append(list, term)
	}
	whole, whereArgs := stmttest.SelectText(&stmt.Select{Table: table, Where: where}, args, " order by "+p.keyOrder(table))
	src := "select " + strings.Join(list, ", ") + strings.TrimPrefix(whole, "select *")
	rows := o.unlimited(t, src, append(bound, whereArgs...)...)
	if rows.err != "" {
		return nil
	}
	return rows.rows
}

// termArg is the value of the term, a literal or the argument of args for its parameter, as SQLite
// binds it.
func termArg(term stmt.Term, args []any) any {
	switch v := term.Value.(type) {
	case stmt.Integer:
		return int64(v)
	case stmt.Real:
		return float64(v)
	case stmt.Text:
		return string(v)
	case stmt.Blob:
		return []byte(v)
	case stmt.Null:
		return nil
	}
	return args[term.Parameter-1]
}

// checkReturned of the rows got of the engine of s, an update or a delete with RETURNING, which
// SQLite gives as well: they must be inOrder, the rows of [pair.returnedInOrder]. It counts by the
// kind of s those of several rows whose order shows, and gives what differs, or "".
func (p *pair) checkReturned(s stmt.Statement, got answer, inOrder []string) string {
	if inOrder == nil || len(got.rows) < 2 {
		return ""
	}
	if !slices.Equal(got.rows, inOrder) {
		return fmt.Sprintf("the engine gives the rows of RETURNING\n%v\nand SQLite, in the order of the key,\n%v", got.rows, inOrder)
	}
	kind := "update"
	if _, ok := s.(*stmt.Delete); ok {
		kind = "delete"
	}
	if slices.ContainsFunc(inOrder, func(row string) bool { return row != inOrder[0] }) {
		p.count(kind + " with RETURNING whose rows came in the order of the key")
	}
	return ""
}

// returnedAs says that the engine gives the rows of a write with RETURNING, got, in another order than SQLite, or
// gives "". It leaves rows that are not those of want to the comparison of the two answers. Both give the rows of an update and of a delete in the order of the primary
// key of the rows as they were, those of VALUES in the order of the text, and those of an insert with a select
// in the order of its ORDER BY.
func returnedAs(got, want answer) string {
	sorted := func(a answer) []string { return slices.Sorted(slices.Values(a.rows)) }
	if got.err != "" || want.err != "" || slices.Equal(got.rows, want.rows) || !slices.Equal(sorted(got), sorted(want)) {
		return ""
	}
	return fmt.Sprintf("the engine gives the rows\n%v\nand SQLite, in the order of its writes,\n%v", got.rows, want.rows)
}

// checkAccess of the rows got of the engine of the select s with the arguments args, which SQLite
// gives as well: the access that the run reports, as [engine.Rows.Access] gives it, must be the
// model's choice, as [stmttest.ChosenAccess] gives it for the indexes of the table as SQLite lists
// them: the same candidate, the same pins and bounds, and delivered, in the same direction, or
// sorted alike. [checkChoice] checks the rules on the indexes that SQLite lists, and this the choice
// that the run made on the indexes that it read itself. An engine that forces a path is not checked.
// It gives what differs, or "".
func (p *pair) checkAccess(s *stmt.Select, args []any, got answer) string {
	t, o := p.t, p.o
	t.Helper()
	if got.access == nil || p.i.e == nil || p.i.e.Forced() {
		return ""
	}
	table, columns := o.columns(t, s.Table.Value)
	if columns == nil {
		return ""
	}
	_, indexes := o.tableIndexes(t, table, columns)
	chosen, chosenArgs := s, args
	if expressed(s) || hasIn(s) || len(args) != s.Parameters() || s.Results != nil {
		// The access of a select with arithmetic, with IN of a list, with a select list, or whose
		// subqueries were replaced is that of its conditions that are not computed for each row and
		// are not IN, each constant with its value, as [pair.reducedSelect] gives them.
		reduced, ok := p.reducedSelect(s, args, true)
		if !ok {
			return ""
		}
		chosen, chosenArgs = reduced, nil
	}
	want, ok := stmttest.ChosenAccess(columns, indexes, chosen, chosenArgs, stmttest.Ends(columns, s, len(chosen.Where))...)
	if !ok {
		return ""
	}
	if a := accessOf(*got.access); !a.Same(want) {
		return fmt.Sprintf("the run reads the rows by %v, and the model chooses %v", a, want)
	}
	if expressed(s) {
		p.count("select with arithmetic read by the access that the model chooses")
		p.reachServed(s, args, columns, indexes, want)
		return ""
	}
	p.count("select read by the access that the model chooses")
	return ""
}

// createDefaults are the kinds of the defaults of slice 11 of the create table s, each once, for a
// count of what a test reaches: "create table with a default of integer" (of real, of text, or of
// blob), "create table with DEFAULT NULL on a column that takes NULL", "create table with DEFAULT
// NULL on a column that does not take NULL", "create table with a default on the key", and "create
// table with a default of [stmttest.LongDefault] bytes or more".
func createDefaults(s *stmt.CreateTable) []string {
	seen := map[string]bool{}
	var kinds []string
	add := func(kind string) {
		if !seen[kind] {
			seen[kind] = true
			kinds = append(kinds, kind)
		}
	}
	for _, c := range s.Columns {
		switch v := c.Default.Value.(type) {
		case nil:
			continue
		case stmt.Null:
			add(map[bool]string{true: "create table with DEFAULT NULL on a column that takes NULL", false: "create table with DEFAULT NULL on a column that does not take NULL"}[!c.PrimaryKey && !c.NotNull])
		default:
			add("create table with a default of " + map[string]string{"stmt.Integer": "integer", "stmt.Real": "real", "stmt.Text": "text", "stmt.Blob": "blob"}[fmt.Sprintf("%T", v)])
		}
		if c.PrimaryKey {
			add("create table with a default on the key")
		}
		if c.Default.Span.End-c.Default.Span.Start >= stmttest.LongDefault {
			add("create table with a default of " + fmt.Sprint(stmttest.LongDefault) + " bytes or more")
		}
	}
	return kinds
}

// cacheStatementLength of the create table s: the length of its statement as the storage core keeps
// it in the cache under the length limit, without "main.", written again here apart from the core,
// so that the excuse of [pair.tooLongForCache] holds only where the cache's statement is longer than
// the limit: every name in double quotes with each double quote doubled, the declared type in lower
// case, PRIMARY KEY after the key, or the names of a key of several columns last, NOT NULL after every
// other column that does not take NULL, and each default in the core's canonical form, an integer in
// decimal, a real in the shortest exponent form, text in single quotes with each
// doubled, a blob as x and its lower-case hex digits in single quotes, and null. A default that is an
// expression is, in parentheses, the call `abs(-9223372036854775808)` concatenated with a blob literal
// of the bytes of its tree as a commit object holds them, which [treeOf] and
// [format.MarshalExpression] give, in lower-case hex digits.
func cacheStatementLength(s *stmt.CreateTable) int {
	quote := func(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }
	var b strings.Builder
	b.WriteString("create table " + quote(s.Table.Value) + " (")
	for i, c := range s.Columns {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(quote(c.Name.Value) + " " + strings.ToLower(c.Type.String()))
		switch {
		case c.PrimaryKey && len(s.Key()) > 1:
		case c.PrimaryKey:
			b.WriteString(" primary key")
		case c.NotNull:
			b.WriteString(" not null")
		}
		switch v := c.Default.Value.(type) {
		case nil:
		case stmt.Integer:
			b.WriteString(" default " + fmt.Sprint(int64(v)))
		case stmt.Real:
			b.WriteString(" default " + strconv.FormatFloat(float64(v), 'e', -1, 64))
		case stmt.Text:
			b.WriteString(" default '" + strings.ReplaceAll(string(v), "'", "''") + "'")
		case stmt.Blob:
			b.WriteString(" default x'" + hex.EncodeToString(v) + "'")
		case stmt.Null:
			b.WriteString(" default null")
		}
		if e := c.Default.Expression; e.Present() {
			tree, err := format.MarshalExpression(treeOf(e))
			if err != nil {
				panic(err)
			}
			b.WriteString(" default (abs(-9223372036854775808) || x'" + hex.EncodeToString(tree) + "')")
		}
	}
	if key := s.Key(); len(key) > 1 {
		b.WriteString(", primary key (")
		for i, position := range key {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(quote(s.Columns[position].Name.Value))
		}
		b.WriteString(")")
	}
	b.WriteString(") strict, without rowid")
	return b.Len()
}

// treeOf the expression e of a default, as the statement pass gives it: the tree that a commit object
// holds for it, written here apart from the engine. It panics for a node that no default has.
func treeOf(e stmt.Expression) *s4qlpb.Expression {
	var operands []*s4qlpb.Expression
	for _, o := range e.Operands {
		operands = append(operands, treeOf(o))
	}
	operation := func(o s4qlpb.Operator) *s4qlpb.Expression {
		return s4qlpb.Expression_builder{Operation: s4qlpb.Operation_builder{Operator: new(o), Operands: operands}.Build()}.Build()
	}
	call := func(f s4qlpb.Function) *s4qlpb.Expression {
		return s4qlpb.Expression_builder{Call: s4qlpb.Call_builder{Function: new(f), Arguments: operands}.Build()}.Build()
	}
	switch {
	case e.Kind == stmt.ExprValue:
		var v s4qlpb.Value_builder
		switch l := e.Value.(type) {
		case stmt.Integer:
			v.Integer = new(int64(l))
		case stmt.Real:
			v.Real = new(float64(l))
		case stmt.Text:
			v.Text = new(string(l))
		case stmt.Blob:
			v.Blob = l
			if l == nil {
				v.Blob = []byte{}
			}
		case stmt.Null:
			v.Null = &s4qlpb.Null{}
		default:
			panic(fmt.Sprintf("a default with a literal of type %T", e.Value))
		}
		return s4qlpb.Expression_builder{Literal: v.Build()}.Build()
	case e.Kind == stmt.ExprNegate:
		return operation(s4qlpb.Operator_OPERATOR_NEGATE)
	case e.Kind == stmt.ExprAdd:
		return operation(s4qlpb.Operator_OPERATOR_ADD)
	case e.Kind == stmt.ExprSubtract:
		return operation(s4qlpb.Operator_OPERATOR_SUBTRACT)
	case e.Kind == stmt.ExprMultiply:
		return operation(s4qlpb.Operator_OPERATOR_MULTIPLY)
	case e.Kind == stmt.ExprDivide:
		return operation(s4qlpb.Operator_OPERATOR_DIVIDE)
	case e.Kind == stmt.ExprConcat:
		return operation(s4qlpb.Operator_OPERATOR_CONCATENATE)
	case e.Kind == stmt.ExprCall && e.Function == stmt.FuncLower:
		return call(s4qlpb.Function_FUNCTION_LOWER)
	case e.Kind == stmt.ExprCall && e.Function == stmt.FuncHex:
		return call(s4qlpb.Function_FUNCTION_HEX)
	case e.Kind == stmt.ExprCall && e.Function == stmt.FuncStrftime:
		return call(s4qlpb.Function_FUNCTION_STRFTIME)
	case e.Kind == stmt.ExprCall && e.Function == stmt.FuncRandomblob:
		return call(s4qlpb.Function_FUNCTION_RANDOMBLOB)
	case e.Kind == stmt.ExprCall && e.Function.Current():
		return call(map[stmt.Function]s4qlpb.Function{stmt.FuncDate: s4qlpb.Function_FUNCTION_DATE, stmt.FuncTime: s4qlpb.Function_FUNCTION_TIME,
			stmt.FuncDatetime: s4qlpb.Function_FUNCTION_DATETIME, stmt.FuncUnixepoch: s4qlpb.Function_FUNCTION_UNIXEPOCH,
			stmt.FuncJulianday: s4qlpb.Function_FUNCTION_JULIANDAY}[e.Function])
	case e.Kind == stmt.ExprCall && e.Function == stmt.FuncCoalesce:
		return call(s4qlpb.Function_FUNCTION_COALESCE)
	case e.Kind == stmt.ExprCall && e.Function == stmt.FuncIfnull:
		return call(s4qlpb.Function_FUNCTION_IFNULL)
	case e.Kind == stmt.ExprCall && e.Function == stmt.FuncNullif:
		return call(s4qlpb.Function_FUNCTION_NULLIF)
	case e.Kind == stmt.ExprCall && e.Function == stmt.FuncIif:
		return call(s4qlpb.Function_FUNCTION_IIF)
	case e.Kind == stmt.ExprCall && e.Function == stmt.FuncIf:
		return call(s4qlpb.Function_FUNCTION_IF)
	case e.Function.Computes() || e.Function == stmt.FuncMin || e.Function == stmt.FuncMax:
		name := strings.ToUpper(e.Function.String())
		if e.Function.Cast() != 0 {
			name = map[stmt.Type]string{stmt.TypeInteger: "CAST_INTEGER", stmt.TypeReal: "CAST_REAL", stmt.TypeText: "CAST_TEXT", stmt.TypeBlob: "CAST_BLOB"}[e.Function.Cast()]
		}
		f, ok := s4qlpb.Function_value["FUNCTION_"+name]
		if !ok {
			panic("a default with a call of " + e.Function.String())
		}
		return call(s4qlpb.Function(f))
	case e.Kind == stmt.ExprCompare && e.Operator >= stmt.OpEqual && e.Operator <= stmt.OpGreaterOrEqual:
		return operation(map[stmt.Operator]s4qlpb.Operator{
			stmt.OpEqual:          s4qlpb.Operator_OPERATOR_EQUAL,
			stmt.OpNotEqual:       s4qlpb.Operator_OPERATOR_NOT_EQUAL,
			stmt.OpLess:           s4qlpb.Operator_OPERATOR_LESS,
			stmt.OpLessOrEqual:    s4qlpb.Operator_OPERATOR_LESS_OR_EQUAL,
			stmt.OpGreater:        s4qlpb.Operator_OPERATOR_GREATER,
			stmt.OpGreaterOrEqual: s4qlpb.Operator_OPERATOR_GREATER_OR_EQUAL,
		}[e.Operator])
	case e.Kind == stmt.ExprIsNull && e.Operator == stmt.OpIsNull:
		return operation(s4qlpb.Operator_OPERATOR_IS_NULL)
	case e.Kind == stmt.ExprIsNull:
		return operation(s4qlpb.Operator_OPERATOR_IS_NOT_NULL)
	case e.Kind == stmt.ExprIn && e.Operator == stmt.OpIn:
		return operation(s4qlpb.Operator_OPERATOR_IN)
	case e.Kind == stmt.ExprIn:
		return operation(s4qlpb.Operator_OPERATOR_NOT_IN)
	case e.Kind == stmt.ExprAnd:
		return operation(s4qlpb.Operator_OPERATOR_AND)
	case e.Kind == stmt.ExprCase:
		return operation(s4qlpb.Operator_OPERATOR_CASE)
	case e.Kind == stmt.ExprMatch:
		return operation(s4qlpb.Operator_OPERATOR_CASE_OF)
	}
	panic(fmt.Sprintf("a default with a node of kind %v", int(e.Kind)))
}

// tooLongForCache reports whether message is the engine's refusal of the create table of the text
// src as one whose statement in the cache is longer than the length limit, where that statement, as
// [cacheStatementLength] measures it, is longer than the limit, and SQLite takes the text: SQLite
// runs it in a savepoint, which is rolled back.
func (p *pair) tooLongForCache(src, message string) bool {
	t := p.t
	t.Helper()
	s, _ := stmt.Check(src)
	c, ok := s.(*stmt.CreateTable)
	if !ok || p.i.limit == 0 || message != "s4ql: not supported: the table "+c.Table.Value+", whose statement in the cache is longer than the length limit" {
		return false
	}
	if cacheStatementLength(c) <= p.i.limit {
		return false
	}
	is.Equal(t, "", p.o.run(t, "savepoint s4ql_cache").err)
	defer func() {
		is.Equal(t, "", p.o.run(t, "rollback to s4ql_cache").err)
		is.Equal(t, "", p.o.run(t, "release s4ql_cache").err)
	}()
	return p.o.run(t, src).err == ""
}

// otherPaths are the paths that the other instance of a [pair] runs the calls by, in turn, where the
// instance reads as the rules choose: every row of the table, and the primary key, which scans with
// the key pinned where the rules get one row, each forward and backward, and then each index of the
// names, forward and backward. A path of an index that the table of a statement does not have reads
// as the rules choose.
func otherPaths(indexes ...string) []engine.Path {
	paths := []engine.Path{{Full: true, Forward: true}, {Full: true, Backward: true}, {Primary: true, Forward: true}, {Primary: true, Backward: true}}
	for _, name := range indexes {
		paths = append(paths, engine.Path{Index: name, Forward: true}, engine.Path{Index: name, Backward: true})
	}
	return paths
}

// candidate is a path that can serve a select, and the access that the engine reads by on it.
type candidate struct {
	path   engine.Path
	access engine.Access
}

// candidates of the select src, with the arguments args, on the table ct with the indexes cis, in
// the order in which they were created: every path that can serve it, each once for what it reads
// and its direction. They are every row, the primary key, and each index, each with every number of
// pinned columns that it can have, of which the most bounds the next column if the conditions bound
// it, and each forward and backward, and for a select with ORDER BY each also with a sort, as
// [engine.Path] has Sort.
func candidates(src string, ct *s4qlpb.CreateTable, cis []*s4qlpb.CreateIndex, args []*s4qlpb.Value) []candidate {
	var cs []candidate
	seen := map[string]bool{}
	add := func(p engine.Path) (engine.Access, bool) {
		a, ok := engine.PathAccessOf(src, ct, cis, args, p)
		if !ok {
			return a, false
		}
		if key := fmt.Sprint(a.String(), a.Index, a.Equal, a.Points, a.After, a.Lower, a.LowerOpen, a.Upper, a.UpperOpen, a.Backward); !seen[key] {
			seen[key] = true
			cs = append(cs, candidate{path: p, access: a})
		}
		return a, true
	}
	names := []string{""}
	for _, ci := range cis {
		names = append(names, ci.GetIndex())
	}
	// A select with ORDER BY is also read by each path with a sort, where the key delivers the order.
	sorts := []bool{false}
	if s, _ := stmt.Check(src); s != nil {
		if sel, ok := s.(*stmt.Select); ok && sel.OrderBy != nil {
			sorts = append(sorts, true)
		}
	}
	for _, sort := range sorts {
		for _, backward := range []bool{false, true} {
			add(engine.Path{Full: true, Forward: !backward, Backward: backward, Sort: sort})
			for _, name := range names {
				p := engine.Path{Primary: name == "", Index: name, Forward: !backward, Backward: backward, Sort: sort}
				a, ok := add(p)
				if !ok {
					continue
				}
				for pins := range a.Pinned() {
					p.Limited, p.Pins = true, pins
					add(p)
				}
			}
		}
	}
	return cs
}

// keyColumn of the key that a scan reads in the order of: the name of its column as the table stores
// it, and whether the key holds it in descending order.
type keyColumn struct {
	name       string
	descending bool
}

// accessKey of the access a on the table ct with the indexes cis: the key of the index of a, its columns and
// then those of the primary key that it does not hold, or the primary key.
func accessKey(a engine.Access, ct *s4qlpb.CreateTable, cis []*s4qlpb.CreateIndex) []keyColumn {
	var key []keyColumn
	held := map[uint32]bool{}
	for _, ci := range cis {
		if a.Index == "" || fold(ci.GetIndex()) != fold(a.Index) {
			continue
		}
		for _, c := range ci.GetColumns() {
			key = append(key, keyColumn{name: ct.GetColumns()[c.GetColumn()].GetName(), descending: c.GetDescending()})
			held[c.GetColumn()] = true
		}
	}
	for _, position := range ct.GetPrimaryKey() {
		if !held[position] {
			key = append(key, keyColumn{name: ct.GetColumns()[position].GetName()})
		}
	}
	return key
}

// orderOf the key: the ORDER BY that gives the rows in the order of the key, or in its reverse if
// backward.
func orderOf(key []keyColumn, backward bool) string {
	var terms []string
	for _, c := range key {
		term := stmttest.Quote(c.name)
		if c.descending != backward {
			term += " desc"
		}
		terms = append(terms, term)
	}
	return " order by " + strings.Join(terms, ", ")
}

// pathKinds of the candidate k, whose key is key, for the tally: whether it reads no row or every
// row, else by the primary key or by an index, with how many columns pinned and whether with a
// range, and whether backward, with a pin of NULL, with a range on a column that the key holds in
// descending order, by an index of a descending column, and by an index that holds the primary key.
func pathKinds(k candidate, key []keyColumn, ct *s4qlpb.CreateTable) []string {
	a := k.access
	var kinds []string
	if a.Backward {
		kinds = append(kinds, "path backward")
	} else {
		kinds = append(kinds, "path forward")
	}
	switch {
	case a.None:
		return append(kinds, "path that reads no row")
	case a.Full:
		return append(kinds, "path of every row")
	}
	by := "the primary key"
	if a.Index != "" {
		by = "an index"
	}
	ranged := ""
	if a.Lower != nil || a.Upper != nil {
		ranged = " and a range"
		if key[a.Pinned()].descending {
			kinds = append(kinds, "path with a range on a descending column")
		}
	}
	looked := ""
	if a.Points != nil {
		looked = " by the values of IN"
	}
	kinds = append(kinds, fmt.Sprint("path of ", by, " with ", a.Pinned(), " pinned", looked, ranged))
	if slices.ContainsFunc(append(slices.Clone(a.Equal), a.After...), (*s4qlpb.Value).HasNull) {
		kinds = append(kinds, "path with a pin of NULL")
	}
	if a.Index != "" {
		if slices.ContainsFunc(key, func(c keyColumn) bool { return c.descending }) {
			kinds = append(kinds, "path of an index of a descending column")
		}
		if len(key) > 0 && len(key) == len(ct.GetColumns()) {
			kinds = append(kinds, "path of an index that holds every column")
		}
	}
	return kinds
}

// pathSample is the number of candidates, as [candidates] gives them, that [pair.everyPath] runs for
// each select with WHERE, and for the WHERE of each update and delete, beside the access of the
// rules.
const pathSample = 4

// everyPath runs the WHERE of the statement s of the call c, a select with WHERE or ORDER BY or the
// select of the WHERE of an update or a delete, as [stmttest.SelectOf] gives it, on the other instance
// of the pair, before the call changes anything, with the ORDER BY and the LIMIT of a select: by the
// access of the rules, and by [pathSample] candidates of [candidates] at random, or by each if there
// are no more or the pair has allPaths. Each must give the rows that SQLite gives, and a candidate, whose path is
// forced, the rows in the order in which its access gives them, as [ordered.inOrderOf] says, which is
// the order of its key where nothing sorts. One candidate in four, and the access of the rules, run
// outside a transaction on the core, also go through [core.ReadTx.ScanPlan], and SQLite must search
// the index and the bounds that the engine asked for, as [wantPlan] says, and sort exactly where the
// access is sorted. A select that s4ql refuses, or SQLite, or that has an argument that no column
// holds, is left to the comparison of the call. The candidates that it runs are counted in the
// tally, by [pathKinds]. It gives what differs, or "".
func (p *pair) everyPath(s stmt.Statement, c stmttest.Call) string {
	t, o, other := p.t, p.o, p.other
	t.Helper()
	if s != nil && expressed(s) {
		// Which rows a statement with arithmetic computes depends on its path, which may stop an
		// evaluation error, so its paths are not compared; [pair.bothWays] reads a select by another.
		return ""
	}
	if s != nil && subqueried(s) {
		// The select of an update or a delete would leave its subqueries out; the pair runs every path
		// of the statement with the values of its subqueries in their place.
		return ""
	}
	var sel *stmt.Select
	args := c.Args
	switch s := s.(type) {
	case *stmt.Select:
		sel = s
	case *stmt.Update, *stmt.Delete:
		sel, args = stmttest.SelectOf(s, c.Args)
	}
	if sel == nil || sel.Where == nil && sel.OrderBy == nil || len(args) != sel.Parameters() || slices.ContainsFunc(args, func(a any) bool { return refusal(a) != "" }) || p.longCondition(c.Src) {
		return ""
	}
	table, columns := o.columns(t, sel.Table.Value)
	if columns == nil {
		return ""
	}
	if s, ok := s.(*stmt.Select); ok {
		sel = o.named(t, s)
	}
	if len(sel.OrderBy) == 0 {
		for _, c := range columns {
			if c.PrimaryKey {
				sel.OrderBy = append(sel.OrderBy, stmt.OrderColumn{Name: stmt.Name{Raw: stmttest.Quote(c.Name), Value: c.Name}})
			}
		}
	}
	q := orderedOf(sel, oracleArgs(args))
	src, bound := q.src(), q.args
	want := o.run(t, src, bound...)
	if want.err != "" {
		return ""
	}
	vals := values(bound)
	defer other.e.SetPath(engine.Path{})
	other.e.SetPath(engine.Path{})
	rules := other.queryValues(src, vals)
	if rules.err == "not supported" {
		// s4ql's refusal of a value of another type than its column, which the comparison of the call
		// checks against s4ql's rule.
		return ""
	}
	if how := rowsDiffer(rules, want); how != "" {
		return fmt.Sprintf("%q with %#v: the select, as %q with %#v, as the rules choose: %v", c.Src, c.Args, src, bound, how)
	}
	ct := createTableOf(table, columns)
	cis, _ := o.tableIndexes(t, table, columns)
	if a, ok := engine.AccessOf(src, ct, cis, vals); ok && p.rnd.IntN(4) == 0 {
		if failure := p.checkPlan(src, table, a, ct, cis); failure != "" {
			return failure
		}
	}
	cs := candidates(src, ct, cis, vals)
	if sel.Where != nil {
		p.count("WHERE run by every path")
		if len(cis) > 0 {
			p.count("WHERE run by every path on a table with an index")
		}
	}
	if sel.OrderBy != nil {
		p.count("ORDER BY run by every path")
	}
	if sel.Limited() {
		p.count("LIMIT run by every path")
	}
	// A WHERE with a value on the left, which src writes as the text does.
	valueFirst := slices.ContainsFunc(sel.Where, func(c stmt.Condition) bool { return c.ValueFirst })
	if valueFirst {
		p.count("WHERE with a value on the left run by every path")
		if len(cis) > 0 {
			p.count("WHERE with a value on the left run by every path on a table with an index")
		}
	}
	if !p.allPaths && len(cs) > pathSample {
		for j := range pathSample {
			k := j + p.rnd.IntN(len(cs)-j)
			cs[j], cs[k] = cs[k], cs[j]
		}
		cs = cs[:pathSample]
		if sel.Where != nil {
			p.count("WHERE run by a sample of its paths")
		}
	}
	for _, k := range cs {
		other.e.SetPath(k.path)
		got := other.queryValues(src, vals)
		if how := rowsDiffer(got, want); how != "" {
			return fmt.Sprintf("%q with %#v: the select, as %q with %#v, by the path %+v, which reads by %v: %v", c.Src, c.Args, src, bound, k.path, k.access, how)
		}
		key := accessKey(k.access, ct, cis)
		inOrder := q.inOrderOf(sel, k.access, key, ct)
		in := o.unlimited(t, inOrder.src(), inOrder.args...)
		if in.err != "" {
			t.Fatalf("%v: SQLite gives %v", inOrder.src(), in.err)
		}
		if !k.access.None && !slices.Equal(got.rows, in.rows) {
			return fmt.Sprintf("%q with %#v: the select gives the rows\n%v\nby the path %+v, which reads by %v, and SQLite, as %q,\n%v", c.Src, c.Args, got.rows, k.path, k.access, inOrder.src(), in.rows)
		}
		if k.access.Delivered {
			p.count("path that delivers the order")
		}
		if k.access.Sorted {
			p.count("path that sorts")
		}
		for _, kind := range pathKinds(k, key, ct) {
			p.count(kind)
			if valueFirst && strings.HasSuffix(kind, " and a range") {
				p.count(kind + " of a WHERE with a value on the left")
			}
		}
		if p.rnd.IntN(4) == 0 {
			if failure := p.checkPlan(src, table, k.access, ct, cis); failure != "" {
				return failure
			}
		}
	}
	return ""
}

// checkPlan of the select src on the table of the name, which reads by the access a, on the table ct
// with the indexes cis: on the other instance of the pair, outside a transaction and on the core, the
// plan of SQLite for the scan of a, as [core.ReadTx.ScanPlan] gives it, must be the row that
// [wantPlan] gives, and then SQLite's sort exactly where a is sorted. An access that reads no row, or
// one row by a get, has no scan, and nor has one of sqlite_master, which the engine computes. It gives what differs, or "".
func (p *pair) checkPlan(src, table string, a engine.Access, ct *s4qlpb.CreateTable, cis []*s4qlpb.CreateIndex) string {
	other := p.other
	if other.d == nil || p.inTx || a.None || a.Point != nil || table == stmttest.SchemaTable {
		return ""
	}
	for _, scan := range a.Scans {
		sql, plan := scanPlan(p.t, other, table, scan)
		want := wantPlans(scan, ct, cis)
		if !slices.Equal(plan, want) {
			return fmt.Sprintf("%q: the cache runs %q for the access %v, and SQLite's plan for it is %q, where it must be %q", src, sql, a, plan, want)
		}
	}
	p.count("plan of the cache checked")
	return ""
}

// wantPlans are the rows of SQLite's plan of the statement of the cache for the scan a
// on the table ct with the indexes cis: the row of [wantPlan], and then SQLite's sort exactly where a
// is sorted and can read more than one row. A scan that pins every column of a unique index to one
// value other than NULL reads one row at most, and so does a scan of a list of one value that pins every
// column of the primary key. SQLite plans no sort for these. Of a scan with ranges they are the search of each.
func wantPlans(a core.IndexScan, ct *s4qlpb.CreateTable, cis []*s4qlpb.CreateIndex) []string {
	if len(a.Ranges) > 0 {
		var plan []string
		for _, r := range a.Ranges {
			plan = append(plan, wantPlan(core.IndexScan{Index: a.Index, Equal: r.Equal, Lower: r.Lower, Upper: r.Upper, Columns: a.Columns}, ct, cis))
		}
		return plan
	}
	plan := []string{wantPlan(a, ct, cis)}
	oneRow := slices.ContainsFunc(cis, func(ci *s4qlpb.CreateIndex) bool {
		n := len(ci.GetColumns())
		return ci.GetIndex() == a.Index && ci.GetUnique() && len(a.Equal) >= n && (len(a.In) == 0 || a.InAt >= n) && !slices.ContainsFunc(a.Equal[:n], (*s4qlpb.Value).HasNull)
	})
	if held := len(a.Equal) + min(len(a.In), 1); len(a.In) == 1 {
		oneRow = oneRow || a.Index == "" && held == len(ct.GetPrimaryKey()) || slices.ContainsFunc(cis, func(ci *s4qlpb.CreateIndex) bool {
			n := len(ci.GetColumns())
			return ci.GetIndex() == a.Index && ci.GetUnique() && held >= n && a.InAt < n && !slices.ContainsFunc(a.Equal[:n-1], (*s4qlpb.Value).HasNull)
		})
	}
	if len(a.Order) > 0 && !oneRow {
		plan = append(plan, "USE TEMP B-TREE FOR ORDER BY")
	}
	return plan
}

// scanPlan of the scan a of the table of the name in the instance i, outside a
// transaction: the statement that the cache runs, and SQLite's plan for it, as
// [core.ReadTx.ScanPlan] gives them.
func scanPlan(t testing.TB, i *instance, table string, a core.IndexScan) (string, []string) {
	t.Helper()
	ctx := t.Context()
	rd, err := i.d.Reader(ctx)
	is.NotError(t, err)
	defer func() { is.NotError(t, rd.Close(ctx)) }()
	r, err := rd.Read(ctx)
	is.NotError(t, err)
	defer func() { is.NotError(t, r.Close(ctx)) }()
	sql, plan, err := r.ScanPlan(ctx, table, a)
	is.NotError(t, err)
	if len(a.Ranges) > 0 {
		// SQLite merges the rows of the ranges, as it sorts each or finds it in order.
		plan = slices.DeleteFunc(plan, func(row string) bool { return !strings.HasPrefix(row, "SEARCH ") && !strings.HasPrefix(row, "SCAN ") })
	}
	return sql, plan
}

// wantPlan is the one row of SQLite's plan of the statement of the cache for the scan
// a on the table ct with the indexes cis: a search of the index of a, or of the primary key, with a
// constraint for each pinned column and for each bound of the next, or a scan of the index or of the
// table where a pins and bounds nothing, and no sort, since the statement orders by the key that the
// index holds. An index whose key holds every column of the table, or every one that the scan asks for, covers it, but SQLite does not see that of the
// index of a UNIQUE constraint that has them only with the columns of the primary key behind its own.
func wantPlan(a core.IndexScan, ct *s4qlpb.CreateTable, cis []*s4qlpb.CreateIndex) string {
	key := accessKey(engine.Access{Index: a.Index}, ct, cis)
	var constraints []string
	held := len(a.Equal) + min(len(a.In), 1)
	for i := range held {
		constraints = append(constraints, key[i].name+"=?")
	}
	if a.Lower.Value != nil {
		constraints = append(constraints, key[held].name+">?")
	}
	if a.Upper.Value != nil {
		constraints = append(constraints, key[held].name+"<?")
	}
	by := "PRIMARY KEY"
	if a.Index != "" {
		by = "INDEX " + a.Index
		appended := slices.ContainsFunc(cis, func(ci *s4qlpb.CreateIndex) bool {
			return ci.GetIndex() == a.Index && strings.HasPrefix(a.Index, "sqlite_autoindex_") && len(ci.GetColumns()) < len(key)
		})
		covered := a.Columns != nil && !slices.ContainsFunc(a.Columns, func(position int) bool {
			return !slices.ContainsFunc(key, func(k keyColumn) bool { return k.name == ct.GetColumns()[position].GetName() })
		})
		if (len(key) == len(ct.GetColumns()) || covered) && !appended {
			by = "COVERING " + by
		}
	}
	switch {
	case len(constraints) > 0:
		return fmt.Sprint("SEARCH main.", ct.GetTable(), " USING ", by, " (", strings.Join(constraints, " AND "), ")")
	case a.Index != "":
		return fmt.Sprint("SCAN main.", ct.GetTable(), " USING ", by)
	}
	return "SCAN main." + ct.GetTable()
}

// tableIndexes of the table of the name and the columns in SQLite's database, in the order in which
// they were created: as the engine's definitions, and as those of [stmttest.ChosenAccess].
func (o *oracle) tableIndexes(t testing.TB, table string, columns []stmttest.TableColumn) ([]*s4qlpb.CreateIndex, []stmttest.TableIndex) {
	t.Helper()
	if table == stmttest.SchemaTable {
		return nil, stmttest.SchemaIndexes()
	}
	list := o.run(t, `select m.name from sqlite_schema m join pragma_index_list(?) l on l.name = m.name where l.origin <> 'pk' order by m.rowid`, table)
	is.Equal(t, "", list.err)
	var cis []*s4qlpb.CreateIndex
	var model []stmttest.TableIndex
	for _, quoted := range list.rows {
		name := unquoted(t, quoted)
		xinfo := o.run(t, `select cid, "desc" from pragma_index_xinfo(?) where key = 1 order by seqno`, name)
		is.Equal(t, "", xinfo.err)
		ci := s4qlpb.CreateIndex_builder{Index: new(name), Table: new(table)}
		if o.run(t, `select "unique" from pragma_index_list(?) where name = ?`, table, name).rows[0] == "1" {
			ci.Unique = new(true)
		}
		ix := stmttest.TableIndex{Name: name, Unique: ci.Unique != nil}
		for _, row := range xinfo.rows {
			cid, desc, _ := strings.Cut(row, ",")
			position, err := strconv.Atoi(cid)
			is.NotError(t, err)
			column := s4qlpb.IndexColumn_builder{Column: new(uint32(position))}
			if desc == "1" {
				column.Descending = new(true)
			}
			ci.Columns = append(ci.Columns, column.Build())
			ix.Columns = append(ix.Columns, stmttest.IndexKeyColumn{Position: position, Descending: desc == "1"})
		}
		cis = append(cis, ci.Build())
		model = append(model, ix)
	}
	return cis, model
}

// indexNames of the table of the select, the update, or the delete s, in SQLite's database, in the
// order in which they were created, or nil for another statement.
func (p *pair) indexNames(s stmt.Statement) []string {
	var table stmt.Name
	switch s := s.(type) {
	case *stmt.Select:
		table = s.Table
	case *stmt.Update:
		table = s.Table
	case *stmt.Delete:
		table = s.Table
	default:
		return nil
	}
	name, columns := p.o.columns(p.t, table.Value)
	if columns == nil {
		return nil
	}
	cis, _ := p.o.tableIndexes(p.t, name, columns)
	var names []string
	for _, ci := range cis {
		names = append(names, ci.GetIndex())
	}
	return names
}

// bothWays runs the call c, whose answer of the engine of the instance is got, on the other instance
// of the pair, through the same method, by the next of the paths of [otherPaths] for the indexes of
// the table of c, as [engine.Engine.SetPath] forces it, where the engine of the instance reads the
// rows as the rules choose, and as the rules choose where it reads every row, as an engine of
// -scanall does. Before that, for a WHERE or an ORDER BY, it runs [pair.everyPath]. The two must give the same answer, message, and count of changes, and after an update
// or a delete with WHERE the same rows of its table, as a select of * gives them on each, so that each
// test that compares the instance with SQLite compares the ways of reading rows, of a select and of
// the rows that an update or a delete changes, also in transactions. The other instance runs every
// call, so that it holds what the instance holds. A second instance, and not a second run on the
// instance, because an update or a delete changes what a second run would find. bothWays counts a
// select with WHERE in the tally under "reached: read both ways", and an update or a delete with
// WHERE under "reached: changed both ways", each also with " in a read-only transaction" in one, and
// gives what differs, or "".
func (p *pair) bothWays(c stmttest.Call, got answer) string {
	i, other := p.i, p.other
	p.otherOrdered = nil
	if p.walking {
		// The other instance runs the whole text, after the instance has run its statements.
		return ""
	}
	byKey := !i.e.ScansAll()
	s, _ := stmt.Check(c.Src)
	every, everyCall := s, c
	if p.computed != nil {
		// Every path of the statement with the values of its subqueries in their place.
		everyCall.Src, everyCall.Args = p.sub.flatten(p.computed)
		every, _ = stmt.Check(everyCall.Src)
	}
	if failure := p.everyPath(every, everyCall); failure != "" {
		return failure
	}
	var otherComputed []*s4qlpb.Value
	other.e.ObserveSubqueries(func(_ context.Context, vs []*s4qlpb.Value) []*s4qlpb.Value {
		otherComputed = slices.Clone(vs)
		return vs
	})
	path := engine.Path{}
	// The rows that a write with arithmetic computes depend on its access, which may stop an
	// evaluation error, so the other instance changes them by the rules too, and stays in the state of
	// the instance.
	_, isSelect := s.(*stmt.Select)
	if byKey && (s == nil || !expressed(s) || isSelect) {
		paths := otherPaths(p.indexNames(s)...)
		path = paths[p.ways%len(paths)]
		p.ways++
	}
	other.e.SetPath(path)
	var all answer
	if c.Query {
		all = other.queryValues(c.Src, values(c.Args))
	} else {
		all = other.execValues(c.Src, values(c.Args))
	}
	changes, allChanges := i.changes, other.changes
	if failure := p.sub.check(p.t, "the other instance", otherComputed, func(string) {}); failure != "" {
		return failure
	}
	same := all.String() == got.String()
	p.otherOrdered = nil
	if failure := p.walked(c, s, got, p.computed, false); failure != "" {
		return failure
	}
	if failure := p.walked(c, s, all, otherComputed, true); failure != "" {
		return fmt.Sprintf("by the path %+v: %v", path, failure)
	}
	if sel, ok := s.(*stmt.Select); c.Query && (ok && (sel.OrderBy != nil || sel.Limited()) || stmttest.ReturningOf(s).Present()) && all.err == "" && got.err == "" {
		otherAnswer := all
		p.otherOrdered = &otherAnswer
	}
	if isSelect && expressed(s) && (got.err == evaluationError || all.err == evaluationError) && all.message != got.message {
		// Which rows a select with arithmetic computes depends on its access, which may stop an
		// evaluation error: an error of the other instance must be justified as [pair.justify] says, and
		// one of the instance is, by [pair.step].
		if all.err == evaluationError {
			if why := p.justify(s, oracleArgs(c.Args), all.eval); why != "" {
				return fmt.Sprintf("%q with %#v: by the path %+v, the engine gives %q, which %v", c.Src, c.Args, path, all.message, why)
			}
			p.count("evaluation error by one path and not by another")
		}
		return ""
	}
	if isSelect && textIn(s) && (got.err == tooBig || all.err == tooBig) && all.err != got.err {
		// Which rows a select with text computes depends on its access too, and a text that is too
		// long by one path may be on a row that the other does not read: a text too long of the other
		// instance must be one that SQLite finds too long for a row that the rule may evaluate, as
		// [pair.textTooLong] says, and one of the instance is judged by [pair.step], where the other
		// instance must give no error and SQLite's rows without the limit.
		if all.err != tooBig {
			// The other instance read no row whose text is too long: it gives no error, and SQLite's
			// answer without the length limit.
			if all.err != "" {
				return fmt.Sprintf("%q with %#v: by the path %+v, the engine gives %q, where it gives %q as the rules choose", c.Src, c.Args, path, all.message, got.message)
			}
			want := p.o.unlimited(p.t, c.Src, oracleArgs(c.Args)...)
			bad := want.err != ""
			if !bad && c.Query {
				bad = rowsDiffer(all, want) != ""
			}
			if bad {
				return fmt.Sprintf("%q with %#v: by the path %+v, the engine gives\n%v\nand SQLite without the length limit\n%v", c.Src, c.Args, path, all, want)
			}
			p.count("text too long by one path and not by another")
			return ""
		}
		if !p.textTooLong(s, oracleArgs(c.Args)) {
			return fmt.Sprintf("%q with %#v: by the path %+v, the engine gives %q, and SQLite finds no text of it too long for a row that the rule may evaluate", c.Src, c.Args, path, all.message)
		}
		p.count("text too long by one path and not by another")
		return ""
	}
	if !byKey {
		// The instance read every row, as -scanall makes it, and the other instance by the key.
		got, all, changes, allChanges = all, got, allChanges, changes
	}
	if !same || all.message != got.message || allChanges != changes {
		return fmt.Sprintf("%q with %#v: the engine gives\n%v (%q)\nas the rules choose, and\n%v (%q)\nby the path %+v, with %v changes as the rules choose and %v by the path", c.Src, c.Args, got, got.message, all, all.message, path, changes, allChanges)
	}
	var table *stmt.Name
	what := ""
	switch s := s.(type) {
	case *stmt.Select:
		if s.Where != nil {
			what = "read both ways"
		}
	case *stmt.Update:
		if s.Where != nil {
			what, table = "changed both ways", &s.Table
		}
	case *stmt.Delete:
		if s.Where != nil {
			what, table = "changed both ways", &s.Table
		}
	}
	if what == "" {
		return ""
	}
	if p.y != nil {
		p.y["reached: "+what]++
		if p.readOnly {
			p.y["reached: "+what+" in a read-only transaction"]++
		}
	}
	if table == nil {
		return ""
	}
	src := p.o.tableRows(p.t, table.Value)
	if rows, allRows := i.queryValues(src, nil), other.queryValues(src, nil); rows.String() != allRows.String() {
		if !byKey {
			rows, allRows = allRows, rows
		}
		return fmt.Sprintf("%q with %#v: after it, the table holds\n%v\nby the key, and\n%v\nwith every row read", c.Src, c.Args, rows, allRows)
	}
	return ""
}

// walked judges the answer a, of the other instance if other, to the call c of the select s, which computes a value
// in its WHERE, by the walk of the rows of the access that the answer reports, as [pair.listedOutcome] says: its
// rows, or its error of a value and the rows before it. Each instance can have the error at another row, or not at
// all, since each reads by an access of its own. It gives what is wrong, or "", also for a statement that SQLite or
// the rules refuse, and for any other error, which it does not judge.
func (p *pair) walked(c stmttest.Call, s stmt.Statement, a answer, computed []*s4qlpb.Value, other bool) string {
	p.t.Helper()
	sel, ok := s.(*stmt.Select)
	args := oracleArgs(c.Args)
	if !ok || !sel.HasTable() || !expressed(s) || a.err != "" && a.err != evaluationError && a.err != tooBig || len(args) != s.Parameters() || p.o.prepare(p.t, c.Src) != nil {
		return ""
	}
	if kind, _ := checkArguments(c, a); kind != "" || len(arithmeticRefusals(p.t, p.o, s, args, p.readOnly)) > 0 {
		return ""
	}
	// The kinds of the walk are those of the statements of the select list.
	y := p.y
	p.y = nil
	defer func() { p.y = y }()
	if why := p.listedOutcome(c, s, args, a, computed, other); why != "" {
		return fmt.Sprintf("%q with %#v: the engine gives %v (%v) after the rows %v, and %v", c.Src, c.Args, a, a.message, a.before, why)
	}
	return ""
}

// count the kind under "reached: " in the tally of the pair, if it has one.
func (p *pair) count(kind string) {
	if p.y != nil {
		p.y["reached: "+kind]++
	}
}

// reach counts in the tally what the call c, whose answer of the engine is got, reaches, under
// "reached: ", on the database of SQLite before the call, as [reach] says.
func (p *pair) reach(c stmttest.Call, got answer) {
	p.t.Helper()
	// A write transaction stays usable after an evaluation error of a statement of it: a later
	// statement of it succeeds, and the state at its end is SQLite's.
	if !p.inTx {
		p.evaluatedInTx = false
	}
	if p.inTx && p.evaluatedInTx && got.err == "" {
		p.count("statement that succeeded in a write transaction after an evaluation error in it")
		p.evaluatedInTx = false
	}
	s, _ := stmt.Check(c.Src)
	if p.y != nil && p.uniques {
		p.reachUnique(s, got)
	} else if p.y != nil && p.lookups {
		p.reachLookups(s, c, got, p.event)
	} else if p.y != nil && p.accesses {
		p.reachAccess(s, got, p.event)
	} else if p.y != nil && p.keys {
		p.reachKeyWrite(s, got)
	}
	if p.y != nil {
		// What a statement reaches of a default that is an expression and of randomblob is counted
		// apart from the other kinds, also for an upsert and a statement with arithmetic.
		p.reachComputed(c, s, got)
		p.reachRandom(c, s, got)
		if s == nil || !listedStatement(s) {
			p.reachAggregate(c, s, got)
		}
	}
	if insert, ok := s.(*stmt.Insert); p.y != nil && ok && insert.Conflict.Present() {
		// What an upsert reaches is counted as an upsert, by [pair.reachUpsert].
		p.reachUpsert(c, insert, got)
		return
	}
	if p.y != nil && s != nil && expressed(s) {
		// What a statement with arithmetic reaches is counted as arithmetic, by [pair.reachOfArithmetic],
		// also in its subqueries.
		p.reachOfArithmetic(c, s, got)
		return
	}
	if p.y != nil {
		found := false
		// A statement with subqueries counts what it reaches as the statement with the values that the
		// instance computed in their place, or NULL for those that it did not compute, as
		// [subqueryCall.flatten] writes it, and what its subqueries reach as [reachSubquery] says.
		flat := c
		if p.sub != nil {
			values := p.computed
			if values == nil {
				values = make([]*s4qlpb.Value, len(p.sub.subs))
				for i := range values {
					values[i] = s4qlpb.Value_builder{}.Build()
				}
			}
			flat.Src, flat.Args = p.sub.flatten(values)
			p.reachSubquery(c, got)
		}
		reach(p.t, p.o, flat, got, p.i.changes, func(what string) {
			p.y["reached: "+what]++
			found = found || what == "create table if not exists did nothing: a table of the name exists"
			// The statements of slice 10 count again by the transaction that they ran in.
			if p.inTx && slices.ContainsFunc([]string{"create table if not exists ", "drop table if exists ", "create index if not exists ", "drop index if exists "}, func(k string) bool { return strings.HasPrefix(what, k) }) {
				p.y["reached: "+what+map[bool]string{true: " in a read-only transaction", false: " in a write transaction"}[p.readOnly]]++
			}
			// So do the defaults of slice 11, the statements with a value on the left of slice 12, and
			// those with RETURNING of slice 14.
			if p.inTx && (strings.Contains(what, " default") || strings.Contains(what, "DEFAULT NULL") || strings.Contains(what, "with a value on the left ") || strings.Contains(what, " with RETURNING ")) {
				p.y["reached: "+what+map[bool]string{true: " in a read-only transaction", false: " in a write transaction"}[p.readOnly]]++
			}
		})
		if p.longCondition(c.Src) {
			p.y["reached: WHERE with a literal longer than the length limit"]++
		}
		kind, in := p.longChange(c.Src)
		if kind != "" {
			p.y["reached: "+kind+" with a literal longer than the length limit in "+in]++
		}
		if _, ok := s.(*stmt.Update); ok && kind == "" && got.err == tooBig && !slices.ContainsFunc(c.Args, func(a any) bool { return byteLength(a) > p.i.limit }) {
			p.y["reached: update of a row whose record is too long"]++
		}
		// A value on the left, of slice 12, on a table that a create table if not exists, of slice 10,
		// found: a meeting of two areas that only the mixed profile has on.
		switch s := s.(type) {
		case *stmt.CreateTable:
			if found {
				p.found[s.Table.Fold()] = true
			}
		case *stmt.DropTable:
			if got.err == "" {
				delete(p.found, s.Table.Fold())
			}
		case *stmt.Select, *stmt.Update, *stmt.Delete:
			if table, where := tableWhere(s); p.found[table.Fold()] && slices.ContainsFunc(where, func(c stmt.Condition) bool { return c.ValueFirst }) {
				p.y["reached: value on the left on a table that a create table if not exists found"]++
			}
		}
		if sel, ok := s.(*stmt.Select); ok && sel.OrderBy != nil && c.Query && got.err == "" && len(got.rows) > 0 && p.wrote {
			p.y["reached: ORDER BY that gives rows in a write transaction after a change of rows"]++
		}
	}
}

// tableWhere gives the table and the WHERE of the select, the update, or the delete s.
func tableWhere(s stmt.Statement) (stmt.Name, []stmt.Condition) {
	switch s := s.(type) {
	case *stmt.Select:
		return s.Table, s.Where
	case *stmt.Update:
		return s.Table, s.Where
	case *stmt.Delete:
		return s.Table, s.Where
	}
	return stmt.Name{}, nil
}

// namedTwice runs the call c of the select s on the instances of the pair and reports whether both refuse
// it by [stmttest.TwiceRule], which it counts. Where that rule refuses s, another refusal may come first,
// which the other rules judge.
func (p *pair) namedTwice(c stmttest.Call, s stmt.Statement) bool {
	p.t.Helper()
	sel, ok := s.(*stmt.Select)
	if !ok || !sel.HasTable() || len(c.Args) != s.Parameters() || p.o.prepare(p.t, c.Src) != nil {
		return false
	}
	_, columns := p.o.tableOf(p.t, sel)
	rule := stmttest.TwiceRule(columns, sel)
	if rule == "" {
		return false
	}
	var a answer
	for _, i := range []*instance{p.other, p.i} {
		if c.Query {
			a = i.queryValues(c.Src, values(c.Args))
		} else {
			a = i.execValues(c.Src, values(c.Args))
		}
		if a.err != "not supported" || a.message != rule {
			return false
		}
	}
	p.last = a
	p.y.excused(excusedListedRefusal)
	return true
}

// reachKeyWrite counts what the write s, whose answer of the engine is got, did with the primary key of
// several columns of its table, as [stmttest.KeyWrite] names it, and its outcome.
func (p *pair) reachKeyWrite(s stmt.Statement, got answer) {
	p.t.Helper()
	table, _ := tableWhere(s)
	if insert, ok := s.(*stmt.Insert); ok {
		table = insert.Table
	}
	if table.Raw == "" {
		return
	}
	_, columns := p.o.columns(p.t, table.Value)
	what := stmttest.KeyWrite(s, columns)
	if what == "" {
		return
	}
	switch {
	case strings.Contains(got.err, ": "):
		what += " that fails: " + messageKind(got.err)
	case got.err != "":
		what += " that fails: " + got.err
	case p.i.changes == 0:
		what += " that changes no row"
	default:
		what += " that changes rows"
	}
	p.y["reached: keys: "+what]++
}

// tableOf gives the name and the columns of the table of s, as the refusals name it: by its alias in a
// select that writes a column with its table, and otherwise as [oracle.columns] gives it.
func (o *oracle) tableOf(t testing.TB, s stmt.Statement) (string, []stmttest.TableColumn) {
	t.Helper()
	table, _ := tableWhere(s)
	name, columns := o.columns(t, table.Value)
	if sel, ok := s.(*stmt.Select); ok && sel.Qualified && sel.Alias.Raw != "" {
		name = sel.Alias.Value
	}
	return name, columns
}

// onAndWhere gives the conditions of ON of the statement s, if it has any, and then those of its WHERE.
func onAndWhere(s stmt.Statement) []stmt.Condition {
	_, where := tableWhere(s)
	if sel, ok := s.(*stmt.Select); ok {
		return slices.Concat(sel.On(), where)
	}
	return where
}

// reach counts with count what the call c, whose answer of the engine is got, reaches on the
// database of o. For an insert: each argument by its kind, as [stmttest.ArgumentKind] names it, each
// literal by its kind, as [stmttest.LiteralKind] names it, a text or a blob of more than 900 bytes,
// and, for an insert into a table that SQLite has, the outcome: for one that SQLite prepares by the
// type of the key column, also for -0.0 in the key that meets a key that exists; what it reaches of
// NULL, as [stmttest.NullCases] gives it; and for a table of several columns by the form of the insert, without
// a list or with a list in the order of the table or in another, and by its faults, as
// [stmttest.Faults] gives them, one or two. For a create table that SQLite prepares, the outcome by
// its number of columns, by the position of its key, for one with two columns of a type and one of
// mixed types, and for one of several columns by whether none, all, or some of the columns outside
// the key take NULL. For a select of a table that SQLite has, the outcome by its form: * by the
// number of columns, names, names in another order than the table's, a name twice, and a name that
// the table does not have, as written and in double quotes; and of * and of names with NULL among
// the values of its rows. For an update or a delete, what [reachChange] counts, with the count of
// changes of the engine after the call, changes.
func reach(t testing.TB, o *oracle, c stmttest.Call, got answer, changes int64, count func(string)) {
	t.Helper()
	o.judged = c.Src
	outcome := "ok"
	switch {
	case got.err == "not supported" && typeRefusal(c.Src, got.message):
		outcome = "a value of another type"
	case got.err != "":
		outcome = messageKind(got.err)
	}
	s, _ := stmt.Check(c.Src)
	if s != nil && subqueried(s) {
		// The kinds of what a statement reaches read no subquery: [subqueryCall.check] counts what a
		// subquery reaches.
		return
	}
	if reachExists(t, o, s, c, got, count) {
		return
	}
	reachReturning(t, o, s, c, got, outcome, count)
	switch s := s.(type) {
	case *stmt.Insert:
		reachInsert(t, o, s, c, outcome, count)
	case *stmt.CreateTable:
		if o.prepare(t, c.Src) != nil {
			return
		}
		count(fmt.Sprint("create table of ", len(s.Columns), " columns ", outcome))
		count(fmt.Sprint("create table with the key at ", s.Key()[0], " ", outcome))
		kinds := map[string]int{}
		for _, col := range s.Columns {
			kinds[map[stmt.Type]string{stmt.TypeInt: "integer", stmt.TypeInteger: "integer", stmt.TypeReal: "real", stmt.TypeText: "text", stmt.TypeBlob: "blob"}[col.Type]]++
		}
		if len(kinds) > 1 {
			count("create table of mixed types " + outcome)
		}
		if slices.ContainsFunc(slices.Collect(maps.Values(kinds)), func(n int) bool { return n > 1 }) {
			count("create table with two columns of a type " + outcome)
		}
		if len(s.Columns) > 1 {
			nullable := 0
			for _, col := range s.Columns {
				if !col.PrimaryKey && !col.NotNull {
					nullable++
				}
			}
			switch nullable {
			case 0:
				count("create table of which no column takes NULL " + outcome)
			case len(s.Columns) - 1:
				count("create table of which every column outside the key takes NULL " + outcome)
			default:
				count("create table of which some columns outside the key take NULL " + outcome)
			}
		}
		for _, what := range createDefaults(s) {
			count(what + " " + outcome)
		}
	case *stmt.Update, *stmt.Delete:
		reachChange(t, o, s, c, got, outcome, changes, count)
	case *stmt.CreateIndex, *stmt.DropIndex:
		reachIndex(t, o, s, c, got, count)
	case *stmt.Select:
		table, columns := o.columns(t, s.Table.Value)
		if columns == nil {
			return
		}
		reachWhere(t, o, s, c, got, outcome, table, columns, count)
		reachOrder(t, o, s, c, got, outcome, table, columns, count)
		if got.null {
			count(map[bool]string{true: "select * with NULL ", false: "select of names with NULL "}[s.Columns == nil] + outcome)
		}
		if s.Columns == nil {
			count(fmt.Sprint("select * of ", len(columns), " columns ", outcome))
			return
		}
		var positions []int
		for _, name := range s.Columns {
			position := stmttest.ColumnOf(columns, name)
			if position < 0 {
				count(map[bool]string{false: "select of a name that the table does not have ", true: "select of a name in double quotes that the table does not have "}[name.Raw[0] == '"'] + outcome)
				return
			}
			positions = append(positions, position)
		}
		count("select of names " + outcome)
		if !slices.IsSorted(positions) {
			count("select of names in another order " + outcome)
		}
		if len(slices.Compact(slices.Sorted(slices.Values(positions)))) < len(positions) {
			count("select of a name twice " + outcome)
		}
	}
}

// reachWhere counts what the select s of the call c, whose answer of the engine is got and whose
// outcome in the engine is outcome, reaches of WHERE on the database of o, where its table has the
// name table and the columns, as [reach] says: for a select with WHERE, one whose arguments the
// engine refuses, for their number or for one that no column holds; and otherwise each case of
// [stmttest.WhereCases], and for a query that succeeds on a table with rows, whether it gives none,
// some, or all of them.
func reachWhere(t testing.TB, o *oracle, s *stmt.Select, c stmttest.Call, got answer, outcome, table string, columns []stmttest.TableColumn, count func(string)) {
	t.Helper()
	if s.Where == nil {
		return
	}
	args := oracleArgs(c.Args)
	reachValueFirst(s, args, c, got, "select", outcome, count)
	switch {
	case len(args) != s.Parameters():
		count("WHERE with the wrong number of arguments " + outcome)
		return
	case slices.ContainsFunc(args, func(a any) bool { return refusal(a) != "" }):
		count("WHERE with an argument that no column holds " + outcome)
		return
	}
	for _, what := range stmttest.WhereCases(columns, s, args) {
		count(what + " " + outcome)
	}
	if c.Query && got.err == "" {
		n, err := strconv.Atoi(o.run(t, "select count(*) from "+stmttest.Quote(table)).rows[0])
		is.NotError(t, err)
		switch {
		case n == 0:
		case len(got.rows) == 0:
			count("WHERE that gives no row of a table with rows")
		case len(got.rows) == n:
			count("WHERE that gives every row of a table with rows")
		default:
			count("WHERE that gives some rows of a table")
		}
	}
	if s.OrderBy != nil || limitRule(s, args) != "" || orderRule(t, o, s, args) != "" {
		// The rule of the key chooses an access for the conditions alone, and an ORDER BY takes part in
		// the choice, which [reachOrder] checks against the model. An argument of LIMIT that s4ql
		// refuses, and a LIMIT without ORDER BY, leave the select without an access.
		return
	}
	// The plan reads the rows by the key as the rule says, which the comparison of the rows cannot see
	// where it reads more rows than it needs.
	if want := stmttest.KeyAccess(columns, s, args); want != "" && got.err != tooBig {
		want = strings.TrimSuffix(want, " that hold no key")
		var access string
		if a, ok := engine.AccessOf(c.Src, createTableOf(table, columns), nil, values(c.Args)); ok {
			// The end of the key for a min or a max alone, whose rule is [stmttest.Ends], is not in this one.
			a.Full = a.Full || a.End && a.String() == "a scan"
			access = a.String()
		}
		if access != want {
			t.Errorf("%q with %#v: the plan reads %q, and the rule %q", c.Src, c.Args, access, want)
		}
	}
	if got.err != tooBig {
		checkChoice(t, o, s, args, c, table, columns, count)
	}
}

// reachOrder counts what the select s with ORDER BY or LIMIT, of slice 13, of the call c, whose answer
// of the engine is got and whose outcome in the engine is outcome, reaches on the database of o,
// where its table has the name table and the columns, as [reach] says: a select with arguments that
// s4ql refuses, for their number or for one that no column holds, and one with an argument of LIMIT
// that s4ql refuses, by its kind; a LIMIT by an argument; a column of ORDER BY that the table does
// not have; the ORDER BY by its form, by the type and the NULL of each of its columns, by its
// directions, with a column that the WHERE pins, and without WHERE; for a query that succeeds, its
// LIMIT by what it keeps of the rows of the select without it, 0, all, more than all, or a part; and
// for one that SQLite and s4ql take,
// the choice of its access against the model, as [checkChoice] checks it, and an access that delivers
// the order with a LIMIT where without the LIMIT the model would choose a range, which is the shape
// of goqite's receive with goqite's index beside one on the queue and the timeout.
func reachOrder(t testing.TB, o *oracle, s *stmt.Select, c stmttest.Call, got answer, outcome, table string, columns []stmttest.TableColumn, count func(string)) {
	t.Helper()
	if s.OrderBy == nil && !s.Limited() {
		return
	}
	args := oracleArgs(c.Args)
	if len(args) != s.Parameters() || slices.ContainsFunc(args, func(a any) bool { return refusal(a) != "" }) {
		count("ORDER BY or LIMIT with arguments that s4ql refuses " + outcome)
		return
	}
	if rule := limitRule(s, args); rule != "" {
		count("LIMIT with an argument that is " + limitKind(args[s.Limit.Parameter-1]) + " " + outcome)
		return
	}
	if s.Limit.Parameter > 0 {
		count("LIMIT by an argument " + outcome)
	}
	if s.Limited() && o.prepare(t, c.Src) == nil {
		// A LIMIT without ORDER BY, or under one that can tie, is refused, and leaves the select
		// without an access.
		switch rule := orderRule(t, o, s, args); {
		case strings.Contains(rule, ": LIMIT without ORDER BY ("):
			count("LIMIT without ORDER BY " + outcome)
			return
		case rule != "":
			count("LIMIT under an ORDER BY that can tie " + outcome)
			return
		default:
			count("LIMIT under an ORDER BY that holds the key " + outcome)
		}
	}
	if ordersStar(s) {
		s = o.named(t, s)
	}
	for _, oc := range s.OrderBy {
		if stmttest.ColumnOf(columns, oc.Name) < 0 {
			count("ORDER BY of a column that the table does not have " + outcome)
			return
		}
	}
	q := orderedOf(s, args)
	if s.OrderBy != nil {
		count(fmt.Sprint("ORDER BY of ", len(s.OrderBy), " columns ", outcome))
		if s.Where == nil {
			count("ORDER BY without WHERE " + outcome)
		}
		descending := 0
		for _, oc := range s.OrderBy {
			column := columns[stmttest.ColumnOf(columns, oc.Name)]
			count("ORDER BY of a column of type " + column.Type + " " + outcome)
			if column.Nullable {
				count("ORDER BY of a column that takes NULL " + outcome)
			}
			if oc.Descending {
				descending++
			}
			if slices.ContainsFunc(s.Where, func(w stmt.Condition) bool {
				return stmttest.ColumnOf(columns, w.Column) == stmttest.ColumnOf(columns, oc.Name) && (w.Operator == stmt.OpEqual || w.Operator == stmt.OpIsNull && column.Nullable)
			}) {
				count("ORDER BY of a column that the WHERE pins " + outcome)
			}
		}
		switch descending {
		case 0:
			count("ORDER BY ascending " + outcome)
		case len(s.OrderBy):
			count("ORDER BY descending " + outcome)
		default:
			count("ORDER BY of mixed directions " + outcome)
		}
	}
	if s.OrderBy != nil {
		// An alias after a * can have the name of a column of the *, which is the term then.
		s = o.named(t, s)
	}
	if s.OrderBy != nil && got.err != tooBig {
		checkChoice(t, o, s, args, c, table, columns, count)
	}
	if s.OrderBy != nil && s.Where != nil && got.err != tooBig {
		_, indexes := o.tableIndexes(t, table, columns)
		unlimited := *s
		unlimited.Limit = stmt.Term{}
		if with, ok := stmttest.ChosenAccess(columns, indexes, s, args); ok && s.Limited() && with.Delivered && with.Index != "" {
			if without, ok := stmttest.ChosenAccess(columns, indexes, &unlimited, slices.Clip(args[:len(args)-map[bool]int{true: 1, false: 0}[s.Limit.Parameter > 0]])); ok && !without.Same(with) && (without.Lower != nil || without.Upper != nil) && len(without.Pins) == len(with.Pins) {
				count("ORDER BY with LIMIT read by an index that delivers the order beside one that narrows a range")
				if without.Index != "" && len(with.Pins) > 0 {
					count("ORDER BY with LIMIT read by an index that delivers the order with a pin beside an index that narrows a range")
				}
			}
		}
	}
	if s.OrderBy != nil && got.err != tooBig {
		reachKeyShapes(t, o, s, args, c, got, columns, count)
	}
	if !c.Query || got.err != "" {
		return
	}
	if s.OrderBy != nil {
		var nulls []string
		for _, term := range orderTerms(s.OrderBy) {
			nulls = append(nulls, strings.TrimSuffix(term, " desc")+" is null")
		}
		src := "select count(*) from " + q.table + " where (" + strings.Join(nulls, " or ") + ")"
		if q.where != "" {
			src += " and " + q.where
		}
		if n := o.unlimited(t, src, q.unlimited().args...); n.err == "" && n.rows[0] != "0" {
			count("ORDER BY over rows with NULL in its columns")
		}
	}
	if s.Limited() {
		limit := int64(0)
		if s.Limit.Parameter > 0 {
			limit = args[s.Limit.Parameter-1].(int64)
		} else {
			limit = int64(s.Limit.Value.(stmt.Integer))
		}
		all := q.unlimited()
		counted := "select 1 from " + all.table
		if all.where != "" {
			counted += " where " + all.where
		}
		rows := o.unlimited(t, counted, all.args...)
		if rows.err != "" {
			t.Fatalf("%v: SQLite gives %v", counted, rows.err)
		}
		n := int64(len(rows.rows))
		switch {
		case limit == 0:
			count("LIMIT 0")
		case n == 0:
		case limit > n:
			count("LIMIT above the number of rows")
		case limit == n:
			count("LIMIT of the number of rows")
		default:
			count("LIMIT that cuts")
		}
	}
}

// reachKeyShapes counts the shapes of the ORDER BY of the select s, with the arguments args, of the
// call c, whose answer of the engine is got, against the keys of the indexes of its table, of the
// columns in o, where a column that the WHERE pins, with = or with IS NULL on a column that takes
// NULL, is taken out of the ORDER BY and of each key, as the rules take it out:
//
//   - "ORDER BY delivered around a pinned column", where the model's access delivers the order by a
//     key of which the WHERE pins a column after one that it does not pin, and before one that the
//     ORDER BY names;
//   - for a query that gives two rows or more, "ORDER BY of the key of an index with a gap, over rows
//     that the gap orders", where the ORDER BY names the first column of the key of an index and
//     then later ones, in the directions of the key or all turned, but leaves out a column between
//     them, and the rows of the select in the order of that key, up to the last column that the
//     ORDER BY names, differ in the columns of the ORDER BY from SQLite's rows for the ORDER BY: so
//     that a key that took the ORDER BY for its own order would give the rows in another order.
func reachKeyShapes(t testing.TB, o *oracle, s *stmt.Select, args []any, c stmttest.Call, got answer, columns []stmttest.TableColumn, count func(string)) {
	t.Helper()
	table, _ := o.columns(t, s.Table.Value)
	_, indexes := o.tableIndexes(t, table, columns)
	pinned := map[int]bool{}
	for _, w := range s.Where {
		if at := stmttest.ColumnOf(columns, w.Column); at >= 0 && (w.Operator == stmt.OpEqual || w.Operator == stmt.OpIsNull && columns[at].Nullable) {
			pinned[at] = true
		}
	}
	unpinned := func(key []stmttest.IndexKeyColumn) []stmttest.IndexKeyColumn {
		return slices.DeleteFunc(slices.Clone(key), func(k stmttest.IndexKeyColumn) bool { return pinned[k.Position] })
	}
	var by []stmttest.IndexKeyColumn
	for _, oc := range s.OrderBy {
		by = append(by, stmttest.IndexKeyColumn{Position: stmttest.ColumnOf(columns, oc.Name), Descending: oc.Descending})
	}
	by = unpinned(by)
	if len(by) == 0 {
		return
	}
	keyOf := func(ix stmttest.TableIndex) []stmttest.IndexKeyColumn {
		key, _ := stmttest.AccessKey(columns, indexes, stmttest.Access{Index: ix.Name})
		return key
	}
	if with, ok := stmttest.ChosenAccess(columns, indexes, s, args); ok && with.Delivered && with.Index != "" {
		for _, ix := range indexes {
			if !strings.EqualFold(ix.Name, with.Index) {
				continue
			}
			key := keyOf(ix)
			last := -1
			for i, k := range key {
				if slices.ContainsFunc(by, func(b stmttest.IndexKeyColumn) bool { return b.Position == k.Position }) {
					last = i
				}
			}
			first := slices.IndexFunc(key, func(k stmttest.IndexKeyColumn) bool { return !pinned[k.Position] })
			if first >= 0 && slices.ContainsFunc(key[first+1:max(last, first+1)], func(k stmttest.IndexKeyColumn) bool { return pinned[k.Position] }) {
				count("ORDER BY delivered around a pinned column")
			}
			break
		}
	}
	if !c.Query || got.err != "" || len(got.rows) < 2 {
		return
	}
	for _, ix := range indexes {
		key := unpinned(keyOf(ix))
		if len(key) == 0 || key[0].Position != by[0].Position {
			continue
		}
		turned := key[0].Descending != by[0].Descending
		at, gap, ok := 0, false, true
		for _, b := range by {
			j := slices.IndexFunc(key[at:], func(k stmttest.IndexKeyColumn) bool { return k.Position == b.Position })
			if j < 0 || key[at+j].Descending != (b.Descending != turned) {
				ok = false
				break
			}
			gap = gap || j > 0
			at += j + 1
		}
		if !ok || !gap {
			continue
		}
		var fill []stmt.OrderColumn
		for _, k := range key[:at] {
			fill = append(fill, stmt.OrderColumn{Name: stmt.Name{Value: columns[k.Position].Name}, Descending: k.Descending != turned})
		}
		q := orderedOf(s, args).unlimited()
		var names []string
		for _, oc := range s.OrderBy {
			names = append(names, stmttest.Quote(oc.Name.Value))
		}
		q.columns = strings.Join(names, ", ")
		want := o.unlimited(t, q.src(), q.args...)
		q.by = strings.Join(orderTerms(fill), ", ")
		keyed := o.unlimited(t, q.src(), q.args...)
		if want.err == "" && keyed.err == "" && !slices.Equal(want.rows, keyed.rows) {
			count("ORDER BY of the key of an index with a gap, over rows that the gap orders")
			return
		}
	}
}

// reachValueFirst counts for the select, the update, or the delete of the call c, of the kind, whose
// WHERE is that of the select s with the arguments args, and whose outcome in the engine is outcome,
// each case of [stmttest.ValueFirstCases], the comparisons with the value on the left, of slice 12,
// by their operator as the text writes it, and those of them with NULL: after the kind with the
// outcome, and by itself with the outcome of any kind, where "ok" is "finds rows" or "finds no row",
// by the rows of a query and by the count of an update or a delete, whose outcome says so already.
// A select that is run as no query has no rows to tell, and keeps "ok".
func reachValueFirst(s *stmt.Select, args []any, c stmttest.Call, got answer, kind, outcome string, count func(string)) {
	ofAnyKind := outcome
	switch {
	case outcome == "ok" && kind == "select" && c.Query:
		outcome = map[bool]string{true: "ok, no row found", false: "ok, rows found"}[len(got.rows) == 0]
		ofAnyKind = map[bool]string{true: "finds no row", false: "finds rows"}[len(got.rows) == 0]
	case outcome == "ok, no row found":
		ofAnyKind = "finds no row"
	case outcome == "ok, rows changed":
		ofAnyKind = "finds rows"
	}
	cases := stmttest.ValueFirstCases(s, args)
	for _, what := range cases {
		count(what + " " + ofAnyKind)
		count(kind + " with a " + what + " " + outcome)
	}
	if cases != nil {
		count("value on the left " + ofAnyKind)
		count(kind + " with a value on the left " + outcome)
	}
}

// reachChange counts what the update or the delete s of the call c, whose answer of the engine is got,
// whose outcome in the engine is outcome, and after which the engine's count of changes is changes,
// reaches on the database of o, before the call, for a table that SQLite has. An outcome "ok" is "ok,
// rows changed" or "ok, no row found" by the count. It counts the statement by its kind, with or
// without WHERE, and its outcome; one whose arguments the engine refuses, for their number or for one
// that no column holds; and otherwise, for an update, each case of [stmttest.SetCases]; for a WHERE,
// each case of [stmttest.WhereCases] of the select of its conditions, as [stmttest.SelectOf] gives
// it, after the kind, but for those of each condition; for a statement that succeeds on a table with rows, whether it changes none,
// some, or all of them; and it checks the access by the key of the scan that finds the rows, as
// [reachWhere] checks that of a select.
func reachChange(t testing.TB, o *oracle, s stmt.Statement, c stmttest.Call, got answer, outcome string, changes int64, count func(string)) {
	t.Helper()
	kind, name, where := "update", stmt.Name{}, []stmt.Condition(nil)
	switch s := s.(type) {
	case *stmt.Update:
		name, where = s.Table, s.Where
	case *stmt.Delete:
		kind, name, where = "delete", s.Table, s.Where
	}
	table, columns := o.columns(t, name.Value)
	if columns == nil {
		return
	}
	if outcome == "ok" {
		outcome = map[bool]string{true: "ok, no row found", false: "ok, rows changed"}[changes == 0]
	}
	count(kind + map[bool]string{true: " with WHERE ", false: " without WHERE "}[where != nil] + outcome)
	args := oracleArgs(c.Args)
	if sel, selArgs := stmttest.SelectOf(s, args); sel != nil {
		reachValueFirst(sel, selArgs, c, got, kind, outcome, count)
	} else {
		reachValueFirst(&stmt.Select{Where: where, Subqueries: subqueriesIn(s)}, nil, c, got, kind, outcome, count)
	}
	if len(args) != s.Parameters() || slices.ContainsFunc(args, func(a any) bool { return refusal(a) != "" }) {
		count(kind + " with arguments that s4ql refuses " + outcome)
		return
	}
	missing := false
	if u, ok := s.(*stmt.Update); ok {
		for _, what := range stmttest.SetCases(columns, u, args) {
			count(what + " " + outcome)
			missing = missing || strings.HasPrefix(what, "SET of a column that the table does not have")
		}
	}
	if missing {
		return
	}
	if where != nil {
		sel, selArgs := stmttest.SelectOf(s, args)
		for _, what := range stmttest.WhereCases(columns, sel, selArgs) {
			// The cases of the WHERE as a whole, and not those of each condition, which the selects count.
			if strings.HasPrefix(what, "WHERE ") {
				count(kind + " " + what + " " + outcome)
			}
		}
		// The scan that finds the rows reads them by the key as the rule says, which the comparison of the
		// rows cannot see where it reads more rows than it needs.
		if want := stmttest.KeyAccess(columns, sel, selArgs); want != "" && got.err != tooBig {
			want = strings.TrimSuffix(want, " that hold no key")
			var access string
			if a, ok := engine.AccessOf(c.Src, createTableOf(table, columns), nil, values(c.Args)); ok {
				access = a.String()
			}
			if access != want {
				t.Errorf("%q with %#v: the scan of the rows reads %q, and the rule %q", c.Src, c.Args, access, want)
			}
		}
		if got.err != tooBig {
			choose := count
			if hasReturning(c.Src) {
				// The choice of an update or a delete with RETURNING is checked as without it.
				choose = func(what string) {
					count(what)
					if strings.HasPrefix(what, "chosen ") && !strings.HasSuffix(what, " by a value on the left") {
						count(kind + " with RETURNING read by the access that the model chooses")
					}
				}
			}
			checkChoice(t, o, sel, selArgs, c, table, columns, choose)
		}
	}
	if got.err != "" {
		return
	}
	n, err := strconv.Atoi(o.run(t, "select count(*) from "+stmttest.Quote(table)).rows[0])
	is.NotError(t, err)
	switch {
	case n == 0:
	case changes == 0:
		count(kind + " that changes no row of a table with rows")
	case changes == int64(n):
		count(kind + " that changes every row of a table with rows")
	default:
		count(kind + " that changes some rows of a table")
	}
}

// reachIndex counts what the create index or the drop index s of the call c, whose answer of the
// engine is got, reaches on the database of o, before the call: its kind and its outcome, and for a
// create index that succeeds, the number of its columns, and whether it holds the primary key, a
// descending column, a column that takes NULL, and each type of column. For a call without
// arguments, it checks the outcome against [stmttest.IndexRule], a second statement of SQLite's
// errors of the names, which comes before SQLite's errors of a read-only transaction and of the
// length limit, which the rule does not know.
func reachIndex(t testing.TB, o *oracle, s stmt.Statement, c stmttest.Call, got answer, count func(string)) {
	t.Helper()
	if len(c.Args) > 0 {
		return
	}
	tables, indexes := o.schema(t)
	rule := stmttest.IndexRule(tables, indexes, s)
	kind := "drop index"
	if _, ok := s.(*stmt.CreateIndex); ok {
		kind = "create index"
	}
	switch {
	case rule == "" && (strings.Contains(got.err, "attempt to write a readonly database") || got.err == tooBig || got.err == "not supported" || strings.HasPrefix(got.err, "19/2067: ")):
		// A unique index over rows that have the same values fails after the names.
		count(kind + " " + messageKind(got.err))
		return
	case rule == "" && got.err != "":
		t.Errorf("%q: the engine gives %v, and the rule nothing", c.Src, got)
		return
	case rule != "" && !strings.HasSuffix(got.err, ": "+rule):
		t.Errorf("%q: the engine gives %v, and the rule %q", c.Src, got, rule)
		return
	case rule != "":
		for _, what := range []string{"no such table", "there is already a table named", "already exists", "no such column", "no such index"} {
			if strings.Contains(rule, what) {
				count(kind + " " + what)
			}
		}
		return
	}
	count(kind + " ok")
	ci, ok := s.(*stmt.CreateIndex)
	if !ok {
		return
	}
	columns := tables[ci.Table.Fold()]
	count(fmt.Sprint("create index of ", len(ci.Columns), " columns ok"))
	for _, ic := range ci.Columns {
		column := columns[stmttest.ColumnOf(columns, ic.Name)]
		count("create index of a column of type " + column.Type + " ok")
		if column.PrimaryKey {
			count("create index that holds the primary key ok")
		}
		if column.Nullable {
			count("create index of a column that takes NULL ok")
		}
		if ic.Descending {
			count("create index of a descending column ok")
		}
	}
}

// schema of the database of o, as the rules of [stmttest] take it: the columns of its tables, by the
// folds of their names, and the folds of the names of its indexes. It is read from SQLite before
// each statement, so it follows a roll back, and a drop table that took the indexes of its table
// along.
func (o *oracle) schema(t testing.TB) (map[string][]stmttest.TableColumn, map[string]bool) {
	t.Helper()
	tables := map[string][]stmttest.TableColumn{}
	for _, quoted := range o.run(t, "select name from sqlite_schema where type = 'table' order by name").rows {
		name := unquoted(t, quoted)
		_, tables[fold(name)] = o.columns(t, name)
	}
	indexes := map[string]bool{}
	// Those of the primary keys too, which the schema does not hold.
	for _, quoted := range o.run(t, "select l.name from sqlite_schema m, pragma_index_list(m.name) l where m.type = 'table' order by l.name").rows {
		indexes[fold(unquoted(t, quoted))] = true
	}
	return tables, indexes
}

// existsKinds are the kinds of SQLite's errors of a statement of IF NOT EXISTS or IF EXISTS that
// [reachExists] counts, without the names in them.
var existsKinds = []string{
	"there is already an index named", "there is already a table named", "no such table", "no such column", "duplicate column name",
	"too many columns on", "string or blob too big", "attempt to write a readonly database",
}

// reachExists counts what the statement s of IF NOT EXISTS or IF EXISTS of slice 10 of the call c,
// whose answer of the engine is got, reaches on the database of o, before the call, and checks it
// against [stmttest.ExistsRule]: where the rule says that SQLite does nothing, the engine must
// succeed, and the statement counts by its kind, such as "drop table if exists", and the rule's
// reason; otherwise it counts as "did its work" if it succeeded, and else by the kind of its error, of
// [existsKinds], or "not supported". It reports whether the statement did nothing by the rule. It
// counts nothing and reports false for a statement without the clause, and for a call with
// arguments, which the rule of arguments decides.
func reachExists(t testing.TB, o *oracle, s stmt.Statement, c stmttest.Call, got answer, count func(string)) bool {
	t.Helper()
	var kind string
	switch s := s.(type) {
	case *stmt.CreateTable:
		kind = map[bool]string{true: "create table if not exists"}[s.IfNotExists]
	case *stmt.DropTable:
		kind = map[bool]string{true: "drop table if exists"}[s.IfExists]
	case *stmt.CreateIndex:
		kind = map[bool]string{true: "create index if not exists"}[s.IfNotExists]
	case *stmt.DropIndex:
		kind = map[bool]string{true: "drop index if exists"}[s.IfExists]
	}
	if kind == "" || len(c.Args) > 0 {
		return false
	}
	tables, indexes := o.schema(t)
	if rule := stmttest.ExistsRule(tables, indexes, s); rule != "" {
		if got.err != "" {
			t.Errorf("%q: the engine gives %v, and the rule does nothing: %v", c.Src, got, rule)
		}
		count(kind + " did nothing: " + rule)
		return true
	}
	outcome := got.err
	switch got.err {
	case "":
		outcome = "did its work"
	case "not supported":
	default:
		if i := slices.IndexFunc(existsKinds, func(k string) bool { return strings.Contains(got.err, k) }); i >= 0 {
			outcome = existsKinds[i]
		}
	}
	count(kind + " " + outcome)
	return false
}

// accessOf the access a of the engine, in the terms of [stmttest.ChosenAccess].
func accessOf(a engine.Access) stmttest.Access {
	value := func(v *s4qlpb.Value) any {
		switch {
		case v == nil:
			return nil
		case v.HasInteger():
			return v.GetInteger()
		case v.HasReal():
			return v.GetReal()
		case v.HasText():
			return v.GetText()
		case v.HasBlob():
			return v.GetBlob()
		}
		return nil
	}
	m := stmttest.Access{None: a.None, Get: a.Point != nil, Full: a.Full, Index: a.Index, LowerOpen: a.LowerOpen, UpperOpen: a.UpperOpen,
		Delivered: a.Delivered, Backward: (a.Delivered || a.End) && a.Backward, Sorted: a.Sorted, Covering: a.Covering}
	if a.End {
		m.End = &stmttest.AccessEnd{Position: a.EndAt, Min: a.EndMin}
	}
	for _, v := range append(slices.Clone(a.Point), a.Equal...) {
		m.Pins = append(m.Pins, value(v))
	}
	if a.Ranges != nil {
		m.Ranges = []stmttest.Access{}
	}
	for _, r := range a.Ranges {
		in := stmttest.Access{Lower: value(r.Lower.Value), LowerOpen: r.Lower.Open, Upper: value(r.Upper.Value), UpperOpen: r.Upper.Open}
		for _, v := range r.Equal {
			in.Pins = append(in.Pins, value(v))
		}
		m.Ranges = append(m.Ranges, in)
	}
	if a.Points != nil {
		m.Points = []any{}
	}
	for _, v := range a.Points {
		m.Points = append(m.Points, value(v))
	}
	for _, v := range a.After {
		m.After = append(m.After, value(v))
	}
	m.Lower, m.Upper = value(a.Lower), value(a.Upper)
	return m
}

// checkChoice of the access of the select, the update, or the delete of the call c, whose WHERE is
// that of the select s with the arguments args, on the table of the name and the columns in o:
// unless s4ql or SQLite refuses it, the engine's choice, as [engine.AccessOf] gives it, must be the
// model's, as [stmttest.ChosenAccess] gives it. It counts the choice under "chosen", by its kind.
func checkChoice(t testing.TB, o *oracle, s *stmt.Select, args []any, c stmttest.Call, table string, columns []stmttest.TableColumn, count func(string)) {
	t.Helper()
	cis, indexes := o.tableIndexes(t, table, columns)
	if ordersStar(s) {
		// A column that * gives comes before a later alias of its name.
		s = o.named(t, s)
	}
	want, ok := stmttest.ChosenAccess(columns, indexes, s, args, stmttest.Ends(columns, s, len(s.Where))...)
	if !ok {
		return
	}
	a, ok := engine.AccessOf(c.Src, createTableOf(table, columns), cis, values(c.Args))
	if !ok || !accessOf(a).Same(want) {
		t.Errorf("%q with %#v: the engine chooses %v, and the model %v", c.Src, c.Args, accessOf(a), want)
		return
	}
	var kind string
	switch {
	case want.None:
		kind = "no row"
	case want.Get:
		kind = "a get"
	case want.Full:
		kind = "every row"
	default:
		kind = "an index"
		if want.Index == "" {
			kind = "the primary key"
		}
		kind += fmt.Sprint(" with ", want.Held(), " pinned")
		if want.Points != nil {
			kind += " by the values of IN"
		}
		if want.Lower != nil || want.Upper != nil {
			kind += " and a range"
		}
		if want.End != nil {
			kind += " and an end"
		}
	}
	if len(cis) > 1 {
		kind += " of a table of several indexes"
	}
	switch {
	case want.Delivered && want.Backward:
		kind += ", delivered backward"
	case want.Delivered:
		kind += ", delivered forward"
	case want.Sorted:
		kind += ", sorted"
	}
	count("chosen " + kind)
	// The choices that a condition with its value on the left decides: with != in place of the
	// operator of each, which pins and bounds nothing and keeps a comparison with NULL, the model
	// chooses another access.
	rest, valueFirst := *s, false
	rest.Where = slices.Clone(s.Where)
	for i, w := range rest.Where {
		if w.ValueFirst {
			rest.Where[i].Operator, valueFirst = stmt.OpNotEqual, true
		}
	}
	if without, ok := stmttest.ChosenAccess(columns, indexes, &rest, args); valueFirst && ok && !without.Same(want) {
		count("chosen " + kind + " by a value on the left")
	}
}

// createTableOf the table of the name and the columns, as SQLite has them, in the engine's terms.
func createTableOf(name string, columns []stmttest.TableColumn) *s4qlpb.CreateTable {
	ct := s4qlpb.CreateTable_builder{Table: new(name)}
	for _, c := range columns {
		typ := map[string]s4qlpb.Type{"INT": s4qlpb.Type_TYPE_INT, "INTEGER": s4qlpb.Type_TYPE_INTEGER, "REAL": s4qlpb.Type_TYPE_REAL, "TEXT": s4qlpb.Type_TYPE_TEXT, "BLOB": s4qlpb.Type_TYPE_BLOB}[c.Type]
		column := s4qlpb.Column_builder{Name: new(c.Name), Type: new(typ)}
		if c.Nullable {
			column.Nullable = new(true)
		}
		ct.Columns = append(ct.Columns, column.Build())
	}
	for _, i := range stmttest.KeyOf(columns) {
		ct.PrimaryKey = append(ct.PrimaryKey, uint32(i))
	}
	return ct.Build()
}

// reachReturning counts what the insert, the update, or the delete s with RETURNING, of slice 14,
// reaches, whose answer of the engine through the call c is got, with the kind of its outcome, on the
// table as SQLite has it on o before the statement: the statement by the call, Query or Exec, and its
// outcome; the form of the clause, *, names, a name twice, and a name that the table does not have;
// for an update, a SET of the key and of a column of an index; for an update or a delete that fails
// on a constraint, whether its WHERE finds two rows or more, so that it fails after its first row;
// and for a query that succeeds, whether it gives no row, one, or several, and the types of the
// columns that it gives, and NULL among its values. It counts nothing for another statement.
func reachReturning(t testing.TB, o *oracle, s stmt.Statement, c stmttest.Call, got answer, outcome string, count func(string)) {
	t.Helper()
	var (
		kind  string
		table stmt.Name
		r     stmt.Returning
	)
	switch s := s.(type) {
	case *stmt.Insert:
		kind, table, r = "insert", s.Table, s.Returning
	case *stmt.Update:
		kind, table, r = "update", s.Table, s.Returning
	case *stmt.Delete:
		kind, table, r = "delete", s.Table, s.Returning
	}
	if !r.Present() {
		return
	}
	kind += " with RETURNING"
	count(kind + map[bool]string{true: " through Query ", false: " through Exec "}[c.Query] + outcome)
	name, columns := o.columns(t, table.Value)
	if columns == nil {
		return
	}
	var positions []int
	for _, n := range r.Columns {
		position := stmttest.ColumnOf(columns, n)
		if position < 0 {
			count(kind + " of a name that the table does not have " + outcome)
			return
		}
		positions = append(positions, position)
	}
	switch {
	case r.Columns == nil:
		count(kind + " * " + outcome)
		for i := range columns {
			positions = append(positions, i)
		}
	case len(slices.Compact(slices.Sorted(slices.Values(positions)))) < len(positions):
		count(kind + " of a name twice " + outcome)
	default:
		count(kind + " of names " + outcome)
	}
	args := oracleArgs(c.Args)
	if u, ok := s.(*stmt.Update); ok {
		_, indexes := o.tableIndexes(t, name, columns)
		for _, a := range u.Set {
			position := stmttest.ColumnOf(columns, a.Column)
			switch {
			case position < 0:
			case columns[position].PrimaryKey:
				count(kind + " that sets the key " + outcome)
			case slices.ContainsFunc(indexes, func(ix stmttest.TableIndex) bool {
				return slices.ContainsFunc(ix.Columns, func(k stmttest.IndexKeyColumn) bool { return k.Position == position })
			}):
				count(kind + " that sets a column of an index " + outcome)
			}
		}
	}
	if strings.Contains(outcome, "constraint failed") {
		if sel, selArgs := stmttest.SelectOf(s, args); sel != nil {
			src, whereArgs := stmttest.SelectText(sel, selArgs, "")
			if rows := o.run(t, "select count(*) from ("+src+")", whereArgs...); rows.err == "" && rows.rows[0] != "0" && rows.rows[0] != "1" {
				count(kind + " that fails on a constraint where its WHERE finds two rows or more")
			}
		}
	}
	if !c.Query || got.err != "" {
		return
	}
	switch len(got.rows) {
	case 0:
		count(kind + " that gives no row")
	case 1:
		count(kind + " that gives one row")
	default:
		count(kind + " that gives several rows")
	}
	if len(got.rows) == 0 {
		return
	}
	for _, typ := range slices.Compact(slices.Sorted(func(yield func(string) bool) {
		for _, position := range positions {
			if !yield(columns[position].Type) {
				return
			}
		}
	})) {
		count(kind + " that gives a column of " + typ)
	}
	if got.null {
		count(kind + " that gives NULL")
	}
	// * of a table with a column without a default after one with a default, where the order of the
	// table shows against an order that puts the columns with a default last.
	if r.Columns == nil {
		withDefault := false
		for _, c := range columns {
			if withDefault && c.Default == "" {
				count(kind + " * that gives a row of a table with a column without a default after one with a default")
				break
			}
			withDefault = withDefault || c.Default != ""
		}
	}
	// goqite's send and its receive by id, as far as s4ql takes them: an insert that leaves out a key
	// with a default and gives the key, and an update of the row of a key by an argument, of columns
	// outside the key, that gives the key and more.
	key := slices.IndexFunc(columns, func(c stmttest.TableColumn) bool { return c.PrimaryKey })
	switch s := s.(type) {
	case *stmt.Insert:
		if len(got.rows) == 1 && slices.Contains(positions, key) && s.Columns != nil && columns[key].Default != "" &&
			!slices.ContainsFunc(s.Columns, func(n stmt.Name) bool { return stmttest.ColumnOf(columns, n) == key }) {
			count("goqite's send: an insert that leaves out a key with a default and gives the key by RETURNING")
		}
	case *stmt.Update:
		if len(got.rows) == 1 && slices.Contains(positions, key) && len(positions) > 1 && len(s.Where) == 1 && s.Where[0].Operator == stmt.OpEqual &&
			s.Where[0].Value.Parameter > 0 && stmttest.ColumnOf(columns, s.Where[0].Column) == key &&
			!slices.ContainsFunc(s.Set, func(a stmt.Assignment) bool { return stmttest.ColumnOf(columns, a.Column) == key }) {
			count("goqite's receive by id: an update of the row of a key by an argument that gives the row by RETURNING")
		}
		// An update that gives the key of a row that it moved to another key: the key of its SET, which
		// no row had before the update, which SQLite has not run yet.
		if at := slices.IndexFunc(s.Set, func(a stmt.Assignment) bool { return stmttest.ColumnOf(columns, a.Column) == key }); at >= 0 && slices.Contains(positions, key) {
			src := "select count(*) from " + stmttest.Quote(name) + " where " + stmttest.Quote(columns[key].Name) + " = ?"
			if before := o.run(t, src, termArg(s.Set[at].Value, args)); before.err == "" && before.rows[0] == "0" {
				count(kind + " of the key that moves a row to another key")
			}
		}
	}
	if insert, ok := s.(*stmt.Insert); ok && insert.Columns != nil {
		for _, position := range positions {
			if !slices.ContainsFunc(insert.Columns, func(n stmt.Name) bool { return stmttest.ColumnOf(columns, n) == position }) {
				count(kind + " that gives a column that its list leaves out, " + map[bool]string{true: "with", false: "without"}[columns[position].Default != ""] + " a default")
			}
		}
	}
}

// reachInsert counts what the insert s of the call c, whose outcome in the engine is outcome,
// reaches on the database of o, as [reach] says.
func reachInsert(t testing.TB, o *oracle, s *stmt.Insert, c stmttest.Call, outcome string, count func(string)) {
	t.Helper()
	if s.More != nil {
		// [pair.checkWalk] counts what an insert of several rows reaches.
		return
	}
	if s.Parameters() > 0 {
		for _, a := range c.Args {
			count("argument " + stmttest.ArgumentKind(a))
		}
	}
	args := oracleArgs(c.Args)
	refused := len(args) != s.Parameters() || slices.ContainsFunc(args, func(a any) bool { return refusal(a) != "" })
	// value of the term, a literal or its argument as SQLite binds it, or nil for an argument that the
	// engine refuses.
	value := func(term stmt.Term) any {
		switch {
		case term.Parameter == 0:
			return term.Value
		case refused:
			return nil
		}
		return args[term.Parameter-1]
	}
	long := false
	for _, term := range s.Values {
		if term.Parameter == 0 {
			count("literal " + stmttest.LiteralKind(term.Value))
		}
		long = long || byteLength(value(term)) > 900
	}
	if long {
		count("long value")
	}
	table, columns := o.columns(t, s.Table.Value)
	if columns == nil {
		return
	}
	if o.prepare(t, c.Src) == nil {
		typ := keyType(t, o, s)
		count("insert into " + typ + " " + outcome)
		if positions, ok := stmttest.Positions(columns, s); ok && outcome == "UNIQUE constraint failed" {
			for i, position := range positions {
				if !columns[position].PrimaryKey {
					continue
				}
				switch v := value(s.Values[i]).(type) {
				case float64:
					if v == 0 && math.Signbit(v) {
						count("-0.0 argument into " + typ + " " + outcome)
					}
				case stmt.Real:
					if v == 0 && math.Signbit(float64(v)) {
						count("-0.0 literal into " + typ + " " + outcome)
					}
				}
			}
		}
	}
	if !refused {
		for _, what := range stmttest.NullCases(columns, s, args) {
			count(what + " " + outcome)
		}
		for _, what := range stmttest.DefaultCases(columns, s, args) {
			count(what + " " + outcome)
		}
		// A default, of slice 11, that an index, of slice 9, holds: a meeting of two areas that only
		// the mixed profile has on.
		if _, indexes := o.tableIndexes(t, table, columns); stmttest.LeavesOutIndexed(columns, indexes, s) {
			count("insert that leaves out a column with a default that an index holds " + outcome)
		}
	}
	if len(columns) < 2 || refused {
		return
	}
	form := "insert without a list"
	if s.Columns != nil {
		form = "insert with a list in the order of the table"
		if positions, ok := stmttest.Positions(columns, s); ok && !slices.IsSorted(positions) {
			form = "insert with a list in another order"
		}
	}
	count(form + " " + outcome)
	switch faults := stmttest.Faults(columns, s, args); len(faults) {
	case 0:
	case 1:
		count("insert with " + faults[0] + ": " + outcome)
	default:
		count("insert with two faults: " + outcome)
	}
}

// checkArguments of the call c, whose answer of the engine is got, against s4ql's rule for the
// arguments of a text that holds a statement that the engine supports: another number of arguments
// than the statement has parameters is the error of [engine.ErrArguments], with both numbers, and
// otherwise an argument that no column holds, with the names dropped, is "not supported" for the
// first such argument, as [refusal] says. It gives the kind of the excuse, [excusedArguments] or
// [excusedArgument], if the rule decides the call, or "", and what differs from the rule, or "".
func checkArguments(c stmttest.Call, got answer) (kind, failure string) {
	s, err := stmt.Check(c.Src)
	if err != nil || s == nil {
		return "", ""
	}
	args := unnamed(c.Args)
	if n := s.Parameters(); len(args) != n {
		want := stmttest.WrongCount(len(args), n, s.ParameterNames())
		if got.err != wrongArguments || got.message != want {
			return excusedArguments, fmt.Sprintf("%q with %v arguments: the engine gives %v (%q), and the rule %q", c.Src, len(args), got, got.message, want)
		}
		return excusedArguments, ""
	}
	for j, a := range args {
		which := refusal(a)
		if which == "" {
			continue
		}
		want := fmt.Sprintf("s4ql: not supported: argument %v, which %v", j+1, which)
		if got.err != "not supported" || got.message != want {
			return excusedArgument, fmt.Sprintf("%q with the argument %#v: the engine gives %v (%q), and the rule %q", c.Src, a, got, got.message, want)
		}
		return excusedArgument, ""
	}
	return "", ""
}

// refusal of the argument a, as [values] gives it to the engine: how the engine's message says why
// no column holds it, or "" for a value that a column holds.
func refusal(a any) string {
	if _, ok := stmttest.Integers([]any{a}); ok {
		return ""
	}
	switch a := converted(a).(type) {
	case float64:
		switch {
		case math.IsNaN(a):
			return "is a real that is not a number"
		case math.IsInf(a, 0):
			return "is an infinite real"
		}
		return ""
	case string:
		switch {
		case !utf8.ValidString(a):
			return "is text that is not valid UTF-8"
		case strings.ContainsRune(a, 0):
			return "is text that holds the character NUL"
		}
		return ""
	case []byte:
		if a != nil {
			return ""
		}
	case nil:
		// NULL, which a column that takes NULL holds, and SQLite's NOT NULL refuses for any other.
		return ""
	}
	return "has no value"
}

// oracleArgs of the arguments args of a call, as SQLite binds them: each Go integer as an int64, a
// float32 as a float64, and every other argument as it is, with the names dropped.
func oracleArgs(args []any) []any {
	var as []any
	for _, a := range unnamed(args) {
		if v, ok := stmttest.Integers([]any{a}); ok {
			a = v[0]
		}
		as = append(as, converted(a))
	}
	return as
}

// checkType of the call c, with the arguments args as SQLite binds them, whose answer of the engine is
// got, against s4ql's rule for the type of a value, as [typeRule] gives it. It gives [excusedType] if
// the rule decides the call, or "", and what differs from the rule, or "". In a read-only
// transaction the rule decides nothing for an insert: SQLite and the engine refuse the write before
// they look at its value.
func (p *pair) checkType(c stmttest.Call, args []any, got answer) (excuse, failure string) {
	t := p.t
	t.Helper()
	if long, _ := p.longChange(c.Src); long != "" || slices.ContainsFunc(args, func(a any) bool { return p.i.limit > 0 && byteLength(a) > p.i.limit }) || p.longCondition(c.Src) {
		// An argument that is too long gets SQLite's error when SQLite binds it, which the caller
		// compares, and so does a literal of a condition that is too long, which s4ql refuses before the
		// type of a value, and SQLite mostly too.
		return "", ""
	}
	want := typeRule(t, p.o, c.Src, args)
	if p.readOnly {
		want = readOnlyRule(t, p.o, c.Src, args)
	}
	if want == "" {
		return "", ""
	}
	if got.err != "not supported" || got.message != want {
		return excusedType, fmt.Sprintf("%q with the arguments %#v: the engine gives %v (%q), and the rule %q", c.Src, args, got, got.message, want)
	}
	return excusedType, ""
}

// checkLength of the call c, whose answer of the engine is got, against s4ql's rule for a literal
// that is longer than the length limit: an insert, an update, or a delete that SQLite prepares fails
// with SQLite's `string or blob too big`, after the names, for a literal of an insert, of SET, or of
// a condition of an update or a delete, and of the row or of DO UPDATE of an upsert. SQLite meets
// such a literal only with a limit below the length of the text that holds it, and then gives the
// error for a string literal only when it steps the statement, which an update or a delete does only
// for a row that it finds, and turns a blob literal into NULL, so the call is not run in SQLite. A
// literal inside an expression of SET or WHERE that is longer than the limit fails when the engine
// binds the expression, which is stricter than SQLite, which computes it where it computes its
// operator: there `string or blob too big` is taken without SQLite, and any other answer is left to
// the rules after. SQLite measures an argument when it binds it, before any literal, and a literal when
// it runs the statement, so the error of a literal sets the count of changes to 0 unless an argument is
// too long too, and a read-only transaction gives its own error first. It gives [excusedLong] for an insert and [excusedLongChange] for an update or a
// delete if the rule decides the call, or "", and what differs from the rule, or "". A select with
// such a literal in a condition is compared with SQLite, as [pair.longCondition] says.
func (p *pair) checkLength(c stmttest.Call, got answer) (excuse, failure string) {
	t := p.t
	t.Helper()
	s, _ := stmt.Check(c.Src)
	excuse = excusedLong
	var terms []stmt.Term
	var where []stmt.Condition
	switch s := s.(type) {
	case *stmt.Insert:
		// Of an insert of several rows, a literal of a later row fails when its row is reached. SQLite
		// gives the same error but for a blob, whose length it checks only in the record of a row, which
		// a row that meets one of its key does not make. [pair.checkWalk] checks that the row is reached.
		// Nothing that fails before a row is written comes first.
		excused := p.i.limit > 0 && !p.readOnly && got.err == tooBig && slices.ContainsFunc(slices.Concat(s.More...), func(v stmt.Term) bool {
			_, blob := v.Value.(stmt.Blob)
			return blob && byteLength(v.Value) > p.i.limit
		})
		if excused = excused && p.o.prepare(t, c.Src) == nil; excused {
			unknown := false
			_, early := p.insertEarly(s, c.Src, oracleArgs(c.Args), p.walkQuery(&unknown))
			excused = !early
		}
		if excused {
			if got.result.SetsChanges {
				p.o.setChanges(t, got.result.Changes)
				p.prev = got.result.Changes
			}
			return excuse, ""
		}
		// An upsert measures the values of DO UPDATE after those of its row, as an update measures
		// them.
		terms, where = slices.Clone(s.Values), s.Conflict.Where
		for _, a := range s.Conflict.Set {
			terms = append(terms, a.Value)
		}
		for _, c := range s.Conflict.Where {
			terms = append(terms, c.Value)
		}
	case *stmt.Update, *stmt.Delete:
		excuse = excusedLongChange
		terms = changeTerms(s)
		_, where = tableWhere(s)
	default:
		return "", ""
	}
	var n, inner int
	for _, v := range terms {
		n, inner = max(n, byteLength(v.Value)), max(inner, longestLiteral(v.Expression))
	}
	for _, c := range where {
		inner = max(inner, longestLiteral(c.Expression))
	}
	if p.i.limit == 0 || max(n, inner) <= p.i.limit || p.o.prepare(t, c.Src) != nil {
		return "", ""
	}
	args := p.argumentTooLong(c.Args)
	if p.readOnly && !args && got.err != tooBig {
		// SQLite refuses the write before it measures a literal.
		return "", ""
	}
	if n <= p.i.limit && got.err != tooBig {
		return "", ""
	}
	if got.err != tooBig {
		return excuse, fmt.Sprintf("%q with a literal of %v bytes: the engine gives %v, and the rule %q", c.Src, n, got, tooBig)
	}
	if got.result.SetsChanges == args || got.result.Changes != 0 || p.readOnly && !args {
		return excuse, fmt.Sprintf("%q with a literal of %v bytes: the engine's result is %+v, and by the rule a literal alone sets the count of changes to 0, and is not measured in a read-only transaction", c.Src, n, got.result)
	}
	if !args {
		p.o.setChanges(t, 0)
		p.prev = 0
	}
	return excuse, ""
}

// recordSlips reports whether the update u, with the arguments args as SQLite binds them, which the
// engine refused with `string or blob too big` for the record of a row, and which SQLite ran without
// that error, succeeding or failing with `UNIQUE constraint failed`, is the known difference of a
// record that is too long in docs/todo/sql-front-end.md: it finds two rows or more, and when the rows change one at
// a time in the engine's order, as [pair.engineOrder] gives it, each by an update of that row alone
// in SQLite, as [pair.firstError] runs them, the first error is `string or blob too big` for the
// record of a row with the values of its SET. u is the statement of the engine with the values of
// its subqueries in their place if flattened. SQLite's `OP_MakeRecord` checks the
// limit only when the buffer of the record of an earlier row of the statement is too small for the
// next, and that buffer has the size that the allocator gives, so a statement that changes many rows
// can store a record over the limit by a few bytes, on some platforms. recordSlips leaves SQLite's
// count of changes at 0, as the engine's is after the refusal.
func (p *pair) recordSlips(u *stmt.Update, args []any, flattened bool) bool {
	order, _, ok := p.engineOrder(u, args)
	if !ok || flattened {
		// The engine changes the rows of the statement with its subqueries in the order of the key.
		order = p.keyOrder(u.Table)
	}
	first, n, ok := p.firstError(u, args, order)
	return ok && n >= 2 && first == tooBig
}

// firstError of the update u, with the arguments args as SQLite binds them, whose rows change one at
// a time in the order of the terms of an ORDER BY order, each by an update of that row alone in
// SQLite, as [stmttest.RowQueries] gives them, in a savepoint that is rolled back: the error of the
// first row that fails, or "", and the number of rows that u finds. It reports false where SQLite
// fails to find the rows, as for an error of the WHERE. It leaves SQLite's count of changes at 0,
// as it is after an update that fails with a broken constraint or a record that is too long.
func (p *pair) firstError(u *stmt.Update, args []any, order string) (first string, n int, ok bool) {
	t, o := p.t, p.o
	t.Helper()
	table, columns := o.columns(t, u.Table.Value)
	key := stmttest.KeyNames(columns)
	found, foundArgs, one, oneArgs := stmttest.RowQueries(u, key, order, args)
	is.Equal(t, "", o.run(t, "savepoint s4ql_rows").err)
	if o.run(t, found, foundArgs...).err == "" {
		var err error
		n, err = strconv.Atoi(o.run(t, "select count(*) from temp.s4ql_found").rows[0])
		is.NotError(t, err)
		ok = true
		for i := 0; i < n && first == ""; i++ {
			first = o.run(t, one, append(slices.Clone(oneArgs), int64(i))...).err
		}
	}
	is.Equal(t, "", o.run(t, "rollback to s4ql_rows").err)
	is.Equal(t, "", o.run(t, "release s4ql_rows").err)
	is.Equal(t, "", o.run(t, "update "+stmttest.Quote(table)+" set "+stmttest.Quote(key[0])+" = "+stmttest.Quote(key[0])+" where 0").err)
	p.prev = 0
	return first, n, ok
}

// keyOrder of the table of the name: the ORDER BY of its primary key, in SQLite's database.
func (p *pair) keyOrder(table stmt.Name) string {
	_, columns := p.o.columns(p.t, table.Value)
	var terms []string
	for _, name := range stmttest.KeyNames(columns) {
		terms = append(terms, stmttest.Quote(name))
	}
	return strings.Join(terms, ", ")
}

// changeOrderOf the update u of its table, in SQLite's database, that reads its rows by the index of
// the name, or by the primary key for "": the ORDER BY in which SQLite changes them, which is the key
// of the index, each column in its direction, and then the primary key, where it changes them in one
// pass, and the primary key otherwise. SQLite runs an update in one pass unless it has RETURNING, its
// WHERE has a subquery, or it sets a column of the primary key or of the index; see
// docs/todo/update-order.md.
func (p *pair) changeOrderOf(u *stmt.Update, index string) string {
	t, o := p.t, p.o
	t.Helper()
	table, columns := o.columns(t, u.Table.Value)
	key := p.keyOrder(u.Table)
	if index == "" || u.Returning.Present() || u.Subqueries != nil {
		return key
	}
	_, indexes := o.tableIndexes(t, table, columns)
	i := slices.IndexFunc(indexes, func(ix stmttest.TableIndex) bool { return strings.EqualFold(ix.Name, index) })
	if i < 0 {
		t.Fatalf("%q: SQLite reads by the index %v, which the table does not have", u.Table.Value, index)
	}
	var terms []string
	for _, c := range indexes[i].Columns {
		name := columns[c.Position].Name
		for _, a := range u.Set {
			if strings.EqualFold(a.Column.Value, name) {
				return key
			}
		}
		term := stmttest.Quote(name)
		if c.Descending {
			term += " desc"
		}
		terms = append(terms, term)
	}
	for _, a := range u.Set {
		if columns[stmttest.ColumnOf(columns, a.Column)].PrimaryKey {
			return key
		}
	}
	return strings.Join(append(terms, key), ", ")
}

// engineOrder of the update u with the arguments args as SQLite binds them: the ORDER BY in which the
// engine changes its rows, as [pair.changeOrderOf] gives it for the access that the model chooses for
// the select of its WHERE, as [pair.accessRange] chooses it, and the index of that access, "" for
// the primary key. It reports false where the pair has no model's access.
func (p *pair) engineOrder(u *stmt.Update, args []any) (order, index string, ok bool) {
	if u.Where == nil {
		return p.changeOrderOf(u, ""), "", true
	}
	if u.Subqueries != nil {
		return p.keyOrder(u.Table), "", true
	}
	sel, selArgs := stmttest.SelectOf(u, args)
	if sel == nil {
		return "", "", false
	}
	reduced, ok := p.reducedSelect(sel, selArgs, true)
	if !ok {
		return "", "", false
	}
	table, columns := p.o.columns(p.t, sel.Table.Value)
	_, indexes := p.o.tableIndexes(p.t, table, columns)
	a, ok := stmttest.ChosenAccess(columns, indexes, reduced, nil)
	if !ok {
		return "", "", false
	}
	if a.Ranges != nil {
		// The OR whose ranges they are: the first with a condition on the next column of the key in each side.
		key, ok := stmttest.AccessKey(columns, indexes, a)
		if !ok || len(a.Pins) == len(key) {
			p.t.Fatalf("%q: the ranges of the index %v have no column", u.Table.Value, a.Index)
		}
		next := key[len(a.Pins)].Position
		or := slices.IndexFunc(u.Where, func(c stmt.Condition) bool {
			if c.Operator != stmt.OpOr {
				return false
			}
			reduced, ok := stmttest.RangeSides(c, selArgs)
			return ok && !slices.ContainsFunc(reduced.Sides, func(side []stmt.Condition) bool {
				return !slices.ContainsFunc(side, func(in stmt.Condition) bool { return stmttest.ColumnOf(columns, in.Column) == next })
			})
		})
		if or < 0 || !stmttest.ListsEquals(columns, u.Where[or]) {
			return p.changeOrderOf(u, ""), "", true
		}
	}
	return p.changeOrderOf(u, a.Index), a.Index, true
}

// sqliteOrder of the update u with the arguments args as SQLite binds them: the ORDER BY in which
// SQLite changes its rows, as [pair.changeOrderOf] gives it for the access of SQLite's plan of u,
// and the index of that access, "" for the primary key. It reports false where SQLite gives no
// plan, as for an argument that is longer than the length limit.
func (p *pair) sqliteOrder(u *stmt.Update, args []any) (order, index string, ok bool) {
	t := p.t
	t.Helper()
	if u.Subqueries != nil {
		// Two passes, whatever the access.
		return p.keyOrder(u.Table), "", true
	}
	table, _ := p.o.columns(t, u.Table.Value)
	src, srcArgs := stmttest.UpdateText(u, args)
	// The plan of the text that [oracle.run] runs, which explain query plan would hide from it.
	src, _ = stmttest.Unserved(src)
	plan := p.o.run(t, "explain query plan "+src, srcArgs...)
	if plan.err != "" {
		return "", "", false
	}
	for _, row := range plan.rows {
		detail, err := strconv.Unquote(row[strings.LastIndex(row, `,"`)+1:])
		is.NotError(t, err, row)
		if detail == "MULTI-INDEX OR" {
			// It collects the keys of the rows that its searches find.
			return p.keyOrder(u.Table), "", true
		}
		scan, ok := strings.CutPrefix(detail, "SCAN ")
		if !ok {
			scan, ok = strings.CutPrefix(detail, "SEARCH ")
		}
		// The plan names the table as the statement spells it, which SQLite compares without case.
		if !ok || len(scan) < len(table) || !strings.EqualFold(scan[:len(table)], table) || len(scan) > len(table) && scan[len(table)] != ' ' {
			continue
		}
		if _, rest, ok := strings.Cut(scan[len(table):], " INDEX "); ok {
			// The name of the index as it was created, which may hold a space: the longest that the
			// rest begins with.
			_, columns := p.o.columns(t, u.Table.Value)
			_, indexes := p.o.tableIndexes(t, table, columns)
			for _, ix := range indexes {
				if (rest == ix.Name || strings.HasPrefix(rest, ix.Name+" ")) && len(ix.Name) > len(index) {
					index = ix.Name
				}
			}
			if index == "" {
				t.Fatalf("%q: SQLite's plan %q reads by an index that the table does not have", src, detail)
			}
		}
		return p.changeOrderOf(u, index), index, true
	}
	t.Fatalf("%q: SQLite's plan %q has no scan", src, plan.rows)
	return "", "", false
}

// rowFailure reports whether err, an error of an [answer] of SQLite, is one that an update gives for
// one of the rows that it changes: a column that does not take NULL, a key that exists, and a record
// that is too long.
func rowFailure(err string) bool {
	return strings.HasPrefix(err, "19/1299: ") || strings.HasPrefix(err, "19/1555: ") || err == tooBig
}

// checkUpdateOrder of the update u, with the arguments args as SQLite binds them, which SQLite ran
// and failed for one of its rows with want, and for which the engine gave got, as SQLite's
// database is before the statement. It counts [reachedUpdateOrder] where the first row that fails in
// SQLite's order, as [pair.sqliteOrder] gives it, fails with want and with another error than the
// first that fails in the order of the key, so that the order decides the error. It reports whether
// the engine's error is excused: where SQLite's planner reads the rows by another access than the
// model's, or where u is the statement of the engine with the values of its subqueries in their
// place, if flattened, which the engine changes in the order of the key and SQLite may change in one
// pass, the engine's error must be that of the first row that fails in the engine's order, as
// [pair.engineOrder] gives it, and is excused as [excusedPlannerOrder].
func (p *pair) checkUpdateOrder(u *stmt.Update, args []any, flattened bool, got, want answer) bool {
	sqlite, sqliteIndex, ok := p.sqliteOrder(u, args)
	key := p.keyOrder(u.Table)
	if !ok || sqlite == key && got.String() == want.String() {
		// Nothing to count, and nothing to excuse.
		return false
	}
	first, _, ok := p.firstError(u, args, sqlite)
	if !ok || first != want.err {
		// Rows that change one at a time do not give SQLite's error, as where an error of the WHERE of a
		// row comes after the change of a row before it.
		return false
	}
	if sqlite != key {
		if byKey, _, ok := p.firstError(u, args, key); ok && byKey != first {
			p.count(reachedUpdateOrder)
		}
	}
	if got.String() == want.String() {
		return false
	}
	engine, engineIndex, ok := p.engineOrder(u, args)
	if flattened {
		engine, engineIndex, ok = p.keyOrder(u.Table), "", true
	}
	if !ok || engine == sqlite || !flattened && strings.EqualFold(engineIndex, sqliteIndex) {
		return false
	}
	byEngine, _, ok := p.firstError(u, args, engine)
	return ok && got.err == byEngine
}

// changeTerms of the update or the delete s: the values of its SET, and of its conditions, in the
// order of the text.
func changeTerms(s stmt.Statement) []stmt.Term {
	var terms []stmt.Term
	var where []stmt.Condition
	switch s := s.(type) {
	case *stmt.Update:
		for _, a := range s.Set {
			terms = append(terms, a.Value)
		}
		where = s.Where
	case *stmt.Delete:
		where = s.Where
	}
	for _, c := range where {
		terms = append(append(terms, c.Value), c.List...)
	}
	// The values of a subquery, of slice 15, are measured where it is, before the types.
	return append(terms, subqueryTerms(s)...)
}

// longestLiteral of the expression e: the length of its longest literal of text or blob, or 0.
func longestLiteral(e stmt.Expression) int {
	n := byteLength(e.Value)
	for _, o := range e.Operands {
		n = max(n, longestLiteral(o))
	}
	return n
}

// longChange of src, if it holds an update or a delete with a literal longer than the length limit
// of the pair: "update" or "delete", and where the first such literal is, "SET" or "WHERE"; or "" and
// "".
func (p *pair) longChange(src string) (kind, in string) {
	s, _ := stmt.Check(src)
	if p.i.limit == 0 {
		return "", ""
	}
	switch s := s.(type) {
	case *stmt.Update:
		for _, a := range s.Set {
			if byteLength(a.Value.Value) > p.i.limit {
				return "update", "SET"
			}
		}
		if slices.ContainsFunc(s.Where, func(c stmt.Condition) bool { return byteLength(c.Value.Value) > p.i.limit }) {
			return "update", "WHERE"
		}
		if slices.ContainsFunc(subqueryTerms(s), func(v stmt.Term) bool { return byteLength(v.Value) > p.i.limit }) {
			return "update", "a subquery"
		}
	case *stmt.Delete:
		if slices.ContainsFunc(s.Where, func(c stmt.Condition) bool { return byteLength(c.Value.Value) > p.i.limit }) {
			return "delete", "WHERE"
		}
		if slices.ContainsFunc(subqueryTerms(s), func(v stmt.Term) bool { return byteLength(v.Value) > p.i.limit }) {
			return "delete", "a subquery"
		}
	}
	return "", ""
}

// longCondition reports whether src holds a select with a literal in a condition that is longer than
// the length limit of the pair. By s4ql's rule such a select, whose names the table has and whose
// arguments s4ql takes, fails with SQLite's `string or blob too big` before the type of a value is
// checked, as an insert does. SQLite gives the same for a string literal, which it evaluates once
// before it reads a row, but for one on the upper bound of the key whose search reaches no row, and
// turns a blob literal into NULL, so that the select gives no rows: the known difference of
// docs/todo/sql-front-end.md.
func (p *pair) longCondition(src string) bool {
	s, _ := stmt.Check(src)
	sel, ok := s.(*stmt.Select)
	long := func(v stmt.Term) bool { return byteLength(v.Value) > p.i.limit }
	return ok && p.i.limit > 0 && (slices.ContainsFunc(sel.Where, func(c stmt.Condition) bool { return long(c.Value) }) || slices.ContainsFunc(subqueryTerms(sel), long))
}

// tooBig is the err of an [answer] of SQLite's error of a text or a blob that is too long.
const tooBig = "18/18: string or blob too big"

// malformedJSON is SQLite's error for a text that is no JSON, as an [answer] has it.
const malformedJSON = "1/1: malformed JSON"

// reachedUpdateOrder is the kind of an update whose rows fail with different errors in the order of
// the key and in the order in which SQLite changes them, as [pair.checkUpdateOrder] counts it.
const reachedUpdateOrder = "update whose first row to fail is another in SQLite's order than in the order of the key"

// byteLength of a value, a literal or an argument, that is text or a blob, and 0 for any other.
func byteLength(v any) int {
	switch v := v.(type) {
	case stmt.Text:
		return len(v)
	case stmt.Blob:
		return len(v)
	case string:
		return len(v)
	case []byte:
		return len(v)
	}
	return 0
}

// typeRule of the insert, the select, the update, or the delete of the text src, with the arguments
// args as SQLite binds them, on the database of o: s4ql's "not supported" for the first column, in
// the order of the table, whose value, a literal or an argument, is of another type than the column,
// where SQLite would convert the value or give an error of its own, as [stmttest.TypeRule] gives it,
// and for the first condition of a select, in the order of the text, whose value is of another type
// than its column, as [stmttest.ConditionRule] gives it, and as [stmttest.UpdateRule] and
// [stmttest.DeleteRule] give it for an update and a delete, and after that for the argument of the
// LIMIT of a select, as [limitRule] gives it, and last for a LIMIT whose ORDER BY can tie, as
// [orderRule] gives it; or "". It is "" for another text, a
// statement that SQLite does not prepare, which gets SQLite's error, one with another number of
// arguments than parameters, an insert that leaves a column without a value, which gets SQLite's
// `NOT NULL constraint failed` first, and a statement whose every value has the type of its column.
// For a statement with subqueries, it is the rule of [subqueryRule]. It is "" for a statement with
// arithmetic, whose rules [arithmeticRefusals] gives, since they come in an order that is the
// engine's own.
func typeRule(t testing.TB, o *oracle, src string, args []any) string {
	t.Helper()
	s, _ := stmt.Check(src)
	if s == nil || len(args) != s.Parameters() || expressed(s) || listedStatement(s) {
		// A statement with arithmetic or a select list has rules of its own.
		return ""
	}
	if subqueried(s) {
		return subqueryRule(t, o, src, s, args, false)
	}
	switch s := s.(type) {
	case *stmt.Insert:
		if o.prepare(t, src) != nil {
			return ""
		}
		table, columns := o.columns(t, s.Table.Value)
		return stmttest.TypeRule(table, columns, s, args)
	case *stmt.Select:
		if s.Where == nil && !s.Limited() || o.prepare(t, src) != nil {
			return ""
		}
		table, columns := o.tableOf(t, s)
		if rule := stmttest.ConditionRule(table, columns, s, args); rule != "" {
			return rule
		}
		if rule := limitRule(s, args); rule != "" {
			return rule
		}
		return orderRule(t, o, s, args)
	case *stmt.Update:
		if o.prepare(t, src) != nil {
			return ""
		}
		table, columns := o.columns(t, s.Table.Value)
		return stmttest.UpdateRule(table, columns, s, args)
	case *stmt.Delete:
		if o.prepare(t, src) != nil {
			return ""
		}
		table, columns := o.columns(t, s.Table.Value)
		return stmttest.DeleteRule(table, columns, s, args)
	}
	return ""
}

// limitRule of the select s with the arguments args as SQLite binds them, one for each parameter of
// s: s4ql's "not supported" for an argument of its LIMIT that is not an integer from 0, which SQLite
// would convert to an integer, take for no limit, or refuse with `datatype mismatch`; or "". A literal
// of LIMIT is always an integer from 0, since the statement pass refuses every other.
func limitRule(s *stmt.Select, args []any) string {
	if s.Limit.Parameter == 0 {
		return ""
	}
	which := limitKind(args[s.Limit.Parameter-1])
	if which == "" {
		return ""
	}
	return fmt.Sprintf("s4ql: not supported: argument %v, which is %v, for LIMIT, which takes an integer from 0", s.Limit.Parameter, which)
}

// orderRule of the select, the update, or the delete s, which SQLite prepares, with the arguments args, on the database of o:
// s4ql's refusal of its first LIMIT whose ORDER BY can tie, as [stmttest.OrderRule] gives it, or "".
func orderRule(t testing.TB, o *oracle, s stmt.Statement, args []any) string {
	t.Helper()
	return stmttest.OrderRule(s, args, func(name string) (string, []stmttest.TableColumn) { return o.columns(t, name) }, func(table string, columns []stmttest.TableColumn) []stmttest.UniqueSet {
		return o.uniqueSets(t, table, columns)[1:]
	})
}

// limitKind of the argument a of LIMIT that s4ql refuses, as its message names it: "a negative
// integer", "a real", "text", "a blob", or "NULL"; and "" for an int64 from 0, which runs, and for an
// argument that no column holds, which [checkArguments] checks.
func limitKind(a any) string {
	switch a := a.(type) {
	case int64:
		if a < 0 {
			return "a negative integer"
		}
	case float64:
		return "a real"
	case string:
		return "text"
	case []byte:
		return "a blob"
	case nil:
		return "NULL"
	}
	return ""
}

// limitRefused reports whether s is a select whose argument of LIMIT, of args, s4ql refuses, as
// [limitRule] says.
func limitRefused(s stmt.Statement, args []any) bool {
	sel, ok := s.(*stmt.Select)
	return ok && len(args) == sel.Parameters() && limitRule(sel, args) != ""
}

// readOnlyRule is [typeRule] in a read-only transaction, which refuses an insert, and the SET of an
// update, before it looks at a value: the rule of the WHERE of an update, of a select, and of a
// delete, and "" for an insert.
func readOnlyRule(t testing.TB, o *oracle, src string, args []any) string {
	t.Helper()
	s, _ := stmt.Check(src)
	if s != nil && (expressed(s) || listedStatement(s)) {
		// A statement with arithmetic or a select list has rules of its own.
		return ""
	}
	if s != nil && subqueried(s) {
		return subqueryRule(t, o, src, s, args, true)
	}
	switch s := s.(type) {
	case *stmt.Insert:
		return ""
	case *stmt.Update:
		// SQLite prepares the update only if the table has every column that it names.
		if len(args) != s.Parameters() || o.prepare(t, src) != nil {
			return ""
		}
		table, columns := o.columns(t, s.Table.Value)
		return stmttest.WhereRule(table, columns, s.Where, args)
	}
	return typeRule(t, o, src, args)
}

// keyType is the declared type of the key column of the table of the insert, on the database of o,
// or "" if SQLite has no such table.
func keyType(t testing.TB, o *oracle, insert *stmt.Insert) string {
	t.Helper()
	_, columns := o.columns(t, insert.Table.Value)
	for _, c := range columns {
		if c.PrimaryKey {
			return c.Type
		}
	}
	return ""
}

// columns of the table with the name, as SQLite compares names, in SQLite, in the order of the
// table, and the name of the table as the table stores it. They are nil and "" if SQLite has no such
// table. Those that the text of the statement that is judged does not name say so.
func (o *oracle) columns(t testing.TB, name string) (string, []stmttest.TableColumn) {
	t.Helper()
	if strings.EqualFold(name, stmttest.SchemaTable) {
		// SQLite reports it with the columns that s4ql refuses, and without a key.
		return stmttest.SchemaTable, o.markUnnamed(stmttest.SchemaTable, stmttest.SchemaColumns())
	}
	s, err := o.c.Prepare(`select m.name, p.name, p.type, p.pk, p."notnull", p.dflt_value from sqlite_schema m, pragma_table_info(m.name) p where m.type = 'table' and m.name = ?1 collate nocase order by p.cid`)
	is.NotError(t, err)
	defer func() { is.NotError(t, s.Finalize()) }()
	is.NotError(t, s.BindText(1, name))
	var table string
	var columns []stmttest.TableColumn
	for {
		ok, err := s.Step()
		is.NotError(t, err)
		if !ok {
			return table, o.markUnnamed(table, columns)
		}
		table = s.ColumnText(0)
		// The key of a table WITHOUT ROWID never takes NULL, also when SQLite reports it without NOT
		// NULL.
		place := int(s.ColumnInt64(3))
		key := place > 0
		// A column without DEFAULT has the dflt_value NULL, and the text of a literal is never empty.
		columns = append(columns, stmttest.TableColumn{Name: s.ColumnText(1), Type: s.ColumnText(2), PrimaryKey: key, Nullable: !key && s.ColumnInt64(4) == 0, Default: s.ColumnText(5), Place: place})
	}
}

// markUnnamed reuses the marks while judging one text. The same text can meet a changed table,
// so check the names in order and keep the rest of each column as SQLite gave it this time.
func (o *oracle) markUnnamed(table string, columns []stmttest.TableColumn) []stmttest.TableColumn {
	if o.judged == "" || len(columns) == 0 {
		return columns
	}
	if o.unnamedIn != o.judged {
		o.unnamedIn = o.judged
		clear(o.unnamed)
	}
	marked := o.unnamed[table]
	if slices.EqualFunc(marked, columns, func(a, b stmttest.TableColumn) bool { return a.Name == b.Name }) {
		for i := range columns {
			columns[i].Unnamed = marked[i].Unnamed
		}
		return columns
	}
	if o.unnamed == nil {
		o.unnamed = make(map[string][]stmttest.TableColumn)
	}
	marked = stmttest.Unnamed(table, columns, o.judged)
	o.unnamed[table] = marked
	return slices.Clone(marked)
}

func TestOracle_columns(t *testing.T) {
	t.Run("should reuse the markings for each table of one statement and give each lookup its own columns", func(t *testing.T) {
		o := newOracle(t)
		for _, sql := range []string{
			"create table t (k int primary key, v text) strict, without rowid",
			"create table u (k int primary key, v text) strict, without rowid",
		} {
			is.Equal(t, "", o.run(t, sql).err)
		}
		o.judged = "update t set v = (select v from u)"
		_, target := o.columns(t, "t")
		is.True(t, !target[0].Unnamed)
		_, source := o.columns(t, "u")
		is.True(t, source[0].Unnamed)
		saved := o.unnamed["t"]
		is.Equal(t, 2, len(saved))
		target[0].Unnamed = true
		_, again := o.columns(t, "T")
		is.True(t, !again[0].Unnamed)
		is.True(t, &saved[0] == &o.unnamed["t"][0])

		o.judged = "select v from t"
		_, selected := o.columns(t, "t")
		is.True(t, selected[0].Unnamed)
		is.True(t, !selected[1].Unnamed)
		is.Equal(t, 1, len(o.unnamed))
	})

	t.Run("should check the column names again when the same text meets a different schema", func(t *testing.T) {
		o := newOracle(t)
		is.Equal(t, "", o.run(t, "create table t (k int primary key, v text) strict, without rowid").err)
		o.judged = "select v from t"
		_, before := o.columns(t, "t")
		is.True(t, !before[1].Unnamed)
		is.Equal(t, "", o.run(t, "drop table t").err)
		is.Equal(t, "", o.run(t, "create table t (k int primary key, v int not null) strict, without rowid").err)
		_, recreated := o.columns(t, "t")
		is.True(t, !recreated[1].Unnamed)
		is.Equal(t, "INT", recreated[1].Type)
		is.True(t, !recreated[1].Nullable)
		is.Equal(t, "", o.run(t, "alter table t rename column v to w").err)
		_, after := o.columns(t, "t")
		is.True(t, after[1].Unnamed)
		is.Equal(t, "w", after[1].Name)
	})
}

// typeRefusal reports whether message is the engine's refusal of a value of another type than its
// column, for the statement of the text src, as [typeRule] gives it.
func typeRefusal(src, message string) bool {
	s, _ := stmt.Check(src)
	switch s := s.(type) {
	case *stmt.Insert:
		return strings.Contains(message, " for the column ")
	case *stmt.Select:
		return s.Where != nil && strings.Contains(message, " compared with the column ")
	case *stmt.Update:
		return strings.Contains(message, " for the column ") || strings.Contains(message, " compared with the column ")
	case *stmt.Delete:
		return strings.Contains(message, " compared with the column ")
	}
	return false
}

// changesRows reports whether src is a supported insert, update, or delete, which sets SQLite's count
// of changes.
func changesRows(src string) bool {
	s, _ := stmt.Check(src)
	switch s.(type) {
	case *stmt.Insert, *stmt.Update, *stmt.Delete:
		return true
	}
	return false
}

// syntaxOfNotSupported gives the message of the syntax error that SQLite gives when it prepares src, a
// text that the engine does not support, on the empty database empty, or "". A text that the engine
// does not support is one that SQLite accepts, so the message must be "".
func syntaxOfNotSupported(t testing.TB, empty *oracle, src string) string {
	t.Helper()
	// A text with a NUL byte or a byte that is not UTF-8 is not supported, whatever else it holds.
	if !utf8.ValidString(src) || strings.ContainsRune(src, 0) {
		return ""
	}
	if err := empty.prepare(t, src); err != nil && sqloracle.IsSyntaxMessage(err.Message) {
		return err.Message
	}
	return ""
}

// variantOf the seed of a sequence of [TestDifferential]: whether its instance restarts, and the
// length limit of its cache and of SQLite, [stmttest.LengthLimit] or 0 for SQLite's default. Both
// come from the number of the seed among the seeds of its profile, so that each profile runs with
// every pair of them.
func variantOf(seed uint64) (restarts bool, limit int) {
	k := seed / stmttest.Slots
	return k%2 == 1, map[bool]int{true: stmttest.LengthLimit}[k%4 >= 2]
}

// sequencesOf the profile p in a test that runs n sequences of each profile: n, twice as many of
// the profiles of the updates and deletes, the indexes, the clauses of slice 10, the values on the
// left, the ORDER BY, the RETURNING, the subqueries, the arithmetic, the several statements in one
// Exec, the upserts, the select list, the computed values, and the inserts of several rows, whose kinds of outcome are the most and the rarest, and five
// times as many of the mixed profile. The mixed profile is the only one in which every area meets
// the others, such as a default with an index or a clause of slice 10 with a value on the left, and no tally of a focused profile
// counts what only such a meeting reaches. With the default n, it runs 200 sequences, two thirds of
// the 300 of the one sequence of all areas before the profiles.
func sequencesOf(p *stmttest.Profile, n int) uint64 {
	switch p {
	case stmttest.Mixed:
		n *= 5
	case stmttest.Changes, stmttest.Indexes, stmttest.Exists, stmttest.ValueFirst, stmttest.Order, stmttest.Returning, stmttest.Subquery, stmttest.Arithmetic, stmttest.Several, stmttest.TextFunctions,
		stmttest.Upserts, stmttest.SelectList, stmttest.Computed, stmttest.Inserts:
		n *= 2
	case stmttest.Aggregates:
		// Include ungrouped counts for which every row passes WHERE.
		n *= 8
	case stmttest.AddColumns, stmttest.DropColumns:
		// Include each form of a column on each table, by each outcome, and each refusal.
		n *= 3
	case stmttest.Joins, stmttest.Joins3, stmttest.Or, stmttest.Like, stmttest.InSubquery, stmttest.ValuesExprs, stmttest.CorrelatedSubqueries, stmttest.InsertErrors, stmttest.Nested:
		// Include each error of a join, or each pair of errors of an insert, a lookup by two columns, and each statement that follows a refusal of VALUES.
		n *= 3
	case stmttest.Distinct, stmttest.CountDistinct, stmttest.Windows, stmttest.UniqueOrder, stmttest.LimitText:
		// Include each error, and each statement that follows a refusal.
		n *= 2
	case stmttest.InsertSelect:
		// Include each form of a select under each ON CONFLICT, and each statement that follows a refusal.
		n *= 3
	case stmttest.Forward, stmttest.CTE, stmttest.Union, stmttest.BodyJoins, stmttest.BodyAnswers, stmttest.Crossed, stmttest.UnionOrder, stmttest.InsertOrder, stmttest.BodyChain, stmttest.OrderedSums, stmttest.RowOrder, stmttest.Ordered:
		// Include each form of a body, and of an arm, under each form of select, and each error in each form.
		n *= 3
	case stmttest.Time, stmttest.ReturningExprs:
		// Include each form in each place, or each error of each statement.
		n *= 2
	case stmttest.Conditional, stmttest.TextFns, stmttest.JSON:
		// Include each form in each place, and each statement that follows a refusal.
		n *= 3
	case stmttest.Keys, stmttest.Unique, stmttest.ForeignKeys, stmttest.Schema, stmttest.Snapshots, stmttest.InLookups, stmttest.Accesses, stmttest.Params, stmttest.AlterRename, stmttest.KeyUpdates:
		// Include each statement that follows a refusal, and a snapshot of each form of a schema.
		n *= 3
	}
	return uint64(n)
}

// costsText is the file of what the tests of this package take: see [testshard.Costs].
//
//go:embed testdata/costs.tsv
var costsText string

// profileShare gives the profiles of [stmttest.Profiles] that the shard holds for the test, in order,
// by what the profile takes in the test, as [testshard.Shard.HoldsByCost] says. So a profile that is
// added to the list is in exactly one shard of each number of shards.
func profileShare(shard testshard.Shard, costs testshard.Costs, test string) []*stmttest.Profile {
	names := make([]string, len(stmttest.Profiles))
	for i, p := range stmttest.Profiles {
		names[i] = testshard.Name(test, p.Name)
	}
	var share []*stmttest.Profile
	// With other numbers of sequences or seeds than those of CI, the costs are an estimate.
	kind := testshard.Kind()
	if kind == "night" {
		kind = "plain"
	}
	for i, holds := range shard.HoldsByCost(costs, kind, names) {
		if holds {
			share = append(share, stmttest.Profiles[i])
		}
	}
	return share
}

// profileCosts are the costs of the profiles in the test t, or false if the run only writes them: see
// [testshard.CheckCosts].
func profileCosts(t *testing.T) (testshard.Costs, bool) {
	t.Helper()
	names := strings.Split(profileNames(stmttest.Profiles), ", ")
	return testshard.CheckCosts(t, costsText, names, "race", "asan", "plain")
}

// profileNames gives the names of the profiles, in order, joined by a comma.
func profileNames(ps []*stmttest.Profile) string {
	names := make([]string, len(ps))
	for i, p := range ps {
		names[i] = p.Name
	}
	return strings.Join(names, ", ")
}

// everyProfile gives the names of [stmttest.Profiles], which are those of the runs of
// [TestDifferential] and [TestConn_differential].
func everyProfile() []string {
	return strings.Split(profileNames(stmttest.Profiles), ", ")
}

func TestProfileShare(t *testing.T) {
	costs, err := testshard.ParseCosts(costsText)
	is.NotError(t, err)
	t.Run("should give each profile to exactly one shard, for any number of shards up to that of the profiles", func(t *testing.T) {
		for n := 1; n <= len(stmttest.Profiles); n++ {
			shards := map[*stmttest.Profile]int{}
			for i := 1; i <= n; i++ {
				shard, err := testshard.Parse(fmt.Sprintf("%v/%v", i, n))
				is.NotError(t, err)
				share := profileShare(shard, costs, "TestDifferential")
				is.True(t, len(share) > 0, fmt.Sprintf("the shard %v holds no profile", shard))
				for _, p := range share {
					shards[p]++
				}
				t.Logf("shard %v: %v", shard, profileNames(share))
			}
			for _, p := range stmttest.Profiles {
				is.Equal(t, 1, shards[p], fmt.Sprintf("the shards of %v that hold the profile %v", n, p.Name))
			}
		}
	})

	t.Run("should give every profile without a shard", func(t *testing.T) {
		is.EqualSlice(t, stmttest.Profiles, profileShare(testshard.Shard{}, costs, "TestDifferential"))
	})
}

// reachedOf gives what the runs of the names must reach in the test of the name, in the files of the
// test in testdata/reached. The kinds whose name begins with "excused: " are pinned exactly, since
// they tell how much of a test escapes the comparison with SQLite, and so are the integrity checks of
// the caches of the simulation, which every seed runs.
func reachedOf(test string, names []string) stmttest.Reached {
	return stmttest.Reached{Dir: filepath.Join("testdata", "reached", test), Name: test + " of the engine", Runs: names,
		Exact: func(kind string) bool {
			return strings.HasPrefix(kind, "excused: ") || strings.HasPrefix(kind, "integrity checks ")
		}}
}

// checkReached checks what the runs of the test reached, by the name of each, against its files, or
// writes those of the runs with S4QL_RECOUNT=1, as [stmttest.Reached.Check] says. The runs may be a
// part of those of the names, each with all its sequences. With least, it checks the least numbers
// alone, as [stmttest.Reached.Least] does, for runs of more sequences than those of the files. The
// counts of [excusedRecordSlip] and [excusedRowsSlip] depend on the allocator of the platform and are
// left out.
func checkReached(t *testing.T, names []string, runs map[string]tally, least bool) {
	t.Helper()
	if least || len(runs) == 0 {
		noRecount(t)
	}
	if len(runs) == 0 {
		t.Logf("NOT CHECKED: what the runs reach, as none ran all its sequences")
		return
	}
	counts := map[string]map[string]int{}
	for name, y := range runs {
		counts[name] = maps.Clone(y)
		delete(counts[name], "excused: "+excusedRecordSlip)
		delete(counts[name], "excused: "+excusedRowsSlip)
	}
	reachedOf(t.Name(), names).Test(t, counts, least)
}

func TestReachedFiles(t *testing.T) {
	for test, names := range map[string][]string{
		"TestDifferential": everyProfile(), "TestConn_differential": everyProfile(), "TestSimulation": everyCell(), "TestDifferential_defaults": defaultsRuns,
	} {
		t.Run("should have a file of counts for each run of "+test+" and for no other, which together satisfy the files of kinds", func(t *testing.T) {
			failures, err := reachedOf(test, names).Files()
			is.NotError(t, err)
			for _, failure := range failures {
				t.Error(failure)
			}
		})
	}
}

// noRecount fails the test if S4QL_RECOUNT=1 asks for a count that the run cannot give, since it is
// not the run with the default flags that the counts are of.
func noRecount(t *testing.T) {
	t.Helper()
	if stmttest.Recounting() {
		t.Errorf("%v=1 needs a full run of the profiles that it counts: without -short, the race detector, and the address sanitizer, with the default flags and seeds, and with every sequence of a profile", stmttest.RecountVariable)
	}
}

// flagSet reports whether the flag of the name was given to the test binary, whatever its value.
func flagSet(name string) bool {
	set := false
	flag.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

// sequenceRun is a generated sequence of a test: its seed, and the name of the run, such as a
// profile, whose tally it counts in.
type sequenceRun struct {
	run  string
	seed uint64
}

// runSequences runs each sequence as a parallel subtest of its own, sequences/<run>-<seed>, and adds
// what it counts to the tally of its run in runs. A sequence has an instance, an oracle, and random
// streams of its own, all from its seed, and counts in a tally of its own, so the tallies of the runs
// are those of one sequence after another. The sequences wait for a core rather than for each other,
// so a test takes the time of its sequences divided by the cores, which leaves room for more
// profiles. It returns when every sequence has ended, and logs the time of the sequences of each
// run together, which is that of one core.
//
// A sequence that fails, by the text that sequence gives or by its own t, is reported, and the
// others go on until ten have failed, so that one failure does not hide another. The sequences that
// have not started then do not run.
//
// The runs of which a sequence did not run, as with a filter of go test on the subtests, are taken out
// of runs, since what they reached is not that of their sequences.
func runSequences(t *testing.T, seqs []sequenceRun, runs map[string]tally, sequence func(t *testing.T, seed uint64, y tally) string) {
	t.Helper()
	const most = 10
	var mu sync.Mutex
	failed := 0
	var order []string
	numbers, ended, times := map[string]int{}, map[string]int{}, map[string]time.Duration{}
	// Before the subtests, of which a filter may leave out all.
	for _, s := range seqs {
		if numbers[s.run]++; numbers[s.run] == 1 {
			order = append(order, s.run)
		}
	}
	t.Run("sequences", func(t *testing.T) {
		for _, s := range seqs {
			t.Run(fmt.Sprint(s.run, "-", s.seed), func(t *testing.T) {
				t.Parallel()
				mu.Lock()
				stopped := failed >= most
				mu.Unlock()
				if stopped {
					return
				}
				y := tally{}
				start := time.Now()
				// Deferred, so that a sequence that ends by t.Fatal counts as failed too.
				defer func() {
					mu.Lock()
					defer mu.Unlock()
					ended[s.run]++
					times[s.run] += time.Since(start)
					if t.Failed() {
						if failed++; failed == most {
							t.Logf("%v sequences failed, and those that have not started do not run", most)
						}
					}
					for kind, count := range y {
						runs[s.run][kind] += count
					}
				}()
				if failure := sequence(t, s.seed, y); failure != "" {
					t.Error(failure)
				}
			})
		}
	})
	for _, name := range order {
		if ended[name] < numbers[name] {
			delete(runs, name)
			if ended[name] == 0 {
				continue
			}
		}
		t.Logf("%v: %v of %v sequences in %v of one core", name, ended[name], numbers[name], times[name].Round(time.Millisecond))
	}
}

// TestDifferential runs random sequences of statements of each profile of [stmttest.Profiles] on
// the engine and on SQLite, and requires the same answers, the same count of changes, and the same
// tables and rows, half of them with restarts of the instance, with an empty cache and with its
// own, and half of them with the length limit lowered to [stmttest.LengthLimit].
//
// What each profile must reach is in testdata/reached/TestDifferential, as [stmttest.Reached] says:
// every kind of the files of kinds there that [pair.reach] and the tally count three times or more in
// the profile, at least a third as often, and the texts that the run excuses from the comparison with
// SQLite, by kind, exactly. Of the calls that are excused because s4ql refuses their arguments by its
// rule, each is checked against the rule instead. After a change of the generator, S4QL_RECOUNT=1
// writes the counts of the profiles that run again. The profiles of a file of kinds together must
// reach each kind at least as often as the number before it, which is written by hand, so that a
// recount cannot lower a floor.
//
// With the flag -seed, also -seed 0, the test runs -sequences sequences from that seed, each with
// the profile of its seed, and checks no count. With more -sequences than the default, it runs that
// many of each profile, those of the full run among them, and checks the least numbers alone.
//
// With S4QL_TEST_SHARD, it runs only the profiles of that shard, as [profileShare] gives them, and
// with S4QL_PROFILES only those that it names. It then checks what is required of these, and not what
// is required of all profiles together. See [testshard] and [stmttest.Chosen]. A run with
// [stmttest.MergeVariable] checks the shards together, from what each saved.
//
// The sequences run in parallel, as [runSequences] says. A run in which a sequence failed checks no
// count.
func TestDifferential(t *testing.T) {
	costs, ok := profileCosts(t)
	if !ok {
		return
	}
	replayed := flagSet("seed")
	n := *sequences
	if slow() && !replayed {
		n /= 10
	}
	total := tally{}
	runs := map[string]tally{}
	var names []string
	var seqs []sequenceRun
	add := func(p *stmttest.Profile, s uint64) {
		if runs[p.Name] == nil {
			runs[p.Name] = tally{}
			names = append(names, p.Name)
		}
		seqs = append(seqs, sequenceRun{run: p.Name, seed: s})
	}
	shard := testshard.Get(t)
	share := stmttest.Chosen(t, profileShare(shard, costs, t.Name()))
	merged, merging := stmttest.MergedRuns(t)
	switch {
	case replayed:
		for s := range uint64(n) {
			add(stmttest.ProfileOf(*seed+s), *seed+s)
		}
	case merging:
		// What every shard reached, in place of a run of the sequences.
		for _, p := range stmttest.Profiles {
			runs[p.Name], names = merged[p.Name], append(names, p.Name)
		}
	default:
		pins := pinnedExamples(t)
		for _, p := range share {
			count := sequencesOf(p, n)
			for k := range count {
				add(p, p.Seed(k))
			}
			if !slow() && n >= flagDefault("sequences") {
				for _, s := range pins.Extra(t.Name(), p.Name, p.Seed(count)) {
					add(p, s)
				}
			}
		}
	}
	runSequences(t, seqs, runs, func(t *testing.T, s uint64, y tally) string {
		restarts, limit := variantOf(s)
		i := newInstanceBuffered(t, generatedOptions(), limit, s)
		defer i.end()
		return differentialFind(t, s, *length, restarts, y, i, generatedOptions())
	})
	if len(names) == 0 {
		t.Fatal("no sequence ran: -sequences is 0, or below 10 under -short, the race detector, or the address sanitizer")
	}
	if !merging {
		checkForms(t, runs)
	}
	for _, name := range names {
		t.Logf("%v, %v statements or the full opening in each sequence: %v", name, *length, runs[name])
		for kind, count := range runs[name] {
			total[kind] += count
		}
	}
	t.Logf("%v calls ran in SQLite, and were compared with it", total[comparedWithSQLite])
	if t.Failed() {
		// A sequence that failed counted only some of its statements, so no count is checked or written.
		return
	}
	whole := !replayed && len(runs) == len(stmttest.Profiles)
	if whole && !slow() && atDefault("length", "sequences") {
		if total["excused: "+excusedLong] == 0 {
			t.Errorf("no literal is longer than the length limit")
		}
		// Kinds that the mixed profile reaches twice, below the three times that a required kind
		// needs, since it writes texts of several statements in place of some statements, which the
		// run must reach once at least.
		for _, kind := range []string{
			"reached: arithmetic with a column in WHERE of a delete, no such column",
			"reached: arithmetic without a column in WHERE of a delete, wrong number of arguments",
		} {
			if total[kind] == 0 {
				t.Errorf("no profile reaches %q", kind)
			}
		}
	}
	// The outcomes of a parameter that every run must reach, also the tenth of the sequences of a slow
	// run: an insert through a parameter that succeeds, that meets a key that exists, and that the
	// rule for arguments refuses, and an argument for a statement without a parameter; and the errors
	// of the names of slice 5. A run of some profiles need not reach them, since they are of all together.
	if whole {
		for _, kind := range []string{
			"insert with a parameter ok", "insert with a parameter UNIQUE constraint failed", "insert with a parameter wrong number of arguments",
			"insert with a parameter not supported", "insert wrong number of arguments", "select wrong number of arguments",
			"createtable duplicate column name", "select no such column", "insert NOT NULL constraint failed", "insert values were supplied", "insert  values for ",
		} {
			if total[kind] == 0 {
				t.Errorf("no statement has the outcome %q", kind)
			}
		}
	}
	if full := !slow() && !replayed && atDefault("length"); full && n >= flagDefault("sequences") {
		// More sequences of each profile than the default hold those of the default.
		checkReached(t, everyProfile(), runs, !atDefault("sequences"))
		if atDefault("sequences") {
			stmttest.SaveRuns(t, shard, share, runs)
		}
	} else {
		noRecount(t)
	}
}

// flagDefault is the default value of the flag of the name, which is a number.
func flagDefault(name string) int {
	n, err := strconv.Atoi(flag.Lookup(name).DefValue)
	if err != nil {
		panic(err)
	}
	return n
}

// TestDifferential_plantedBugs runs the first sequences of a profile of [TestDifferential] with each
// planted bug of the choice of an access in the engines of both instances of the pair, and requires
// that at least a pinned number of them find the bug, by a difference from SQLite, also on a path
// that [pair.everyPath] forces. The profile of a bug is the one that weighs what the bug breaks.
// Each sequence that finds the bug runs again without it and must find nothing, as every sequence of
// [TestDifferential] does.
func TestDifferential_plantedBugs(t *testing.T) {
	n := 30
	if slow() {
		n = 3
	}
	for _, b := range []struct {
		name    string
		profile *stmttest.Profile
		// least is the number of the n sequences that must find the bug by its own failure, a third of
		// what they found on 2026-11-21 and at least 1: 21 and 15 of 30, each by the rows of a select
		// or by the count of an update or a delete that differ from SQLite's, for the bugs of slice 13 2
		// of 30, 6 of 12, 4 of 9, 4 of 30, and 7 of 12, and for those of slice 14 21, 16, 13, and 16 of
		// 30 after the review of their checks on 2026-11-23, each by the rows of RETURNING that differ
		// from SQLite's.
		least int
		// finds holds a part of each failure that the bug causes, its own first, by which least of the
		// sequences must find it, or is nil for any failure. For the bugs of slice 13 its own is the
		// rows of an ordered select at a place where SQLite has other rows, as [ordered.compare] says,
		// but for limitFirst, which breaks nothing but a LIMIT: its own is the rows of a select with
		// LIMIT that are not SQLite's, which [ordered.compare] gives whole, since the order under a
		// LIMIT ties no two rows. The other bugs of slice 13 are found by that failure too: on
		// 2026-11-30, after the order under a LIMIT was made total, turnMixed by 12 of 30, 1 of them by
		// its own, limitFirst by 6 of 12, all by its own, ascendLast by 4 of 9, 2 by its own, and
		// skipGap by 13 of 30, 2 by its own, the same in each of three runs. Since 2026-12-29, when the
		// rows of every select are compared in their order, 14 of 30, 5 by its own, 5 of 9, all by its own,
		// and 13 of 30, 2 by its own.
		// A bug that changes the choice of an access is found by [pair.checkAccess] too, where the rows
		// that it gives are SQLite's, and a bug of the sort by the path that [pair.everyPath] forces;
		// for lastIndexWins, which changes nothing but the choice, its own is that of
		// [pair.checkAccess].
		finds []string
		// sequences is the number of the n sequences that the bug runs, for a bug that its sequences
		// find so often that fewer of them find it often enough, or 0 for all n.
		sequences int
	}{
		{"pinByPlace", stmttest.Indexes, 7, nil, 0},
		{"unturnedBound", stmttest.ValueFirst, 5, nil, 0},
		{"turnMixed", stmttest.Order, 1, []string{"the engine gives the rows [\"", "where SQLite has the rows", "and the model chooses", "the select gives the rows"}, 0},
		{"limitFirst", stmttest.Order, 2, []string{"the engine gives the rows [\"", "where SQLite has the rows", "the select gives the rows"}, 12},
		{"ascendLast", stmttest.Order, 1, []string{"the engine gives the rows [\"", "where SQLite has the rows"}, 9},
		{"skipGap", stmttest.Order, 1, []string{"the engine gives the rows [\"", "where SQLite has the rows", "and the model chooses", "the select gives the rows"}, 0},
		{"lastIndexWins", stmttest.Order, 2, []string{"and the model chooses"}, 12},
		{"oldValues", stmttest.Returning, 7, []string{"\nand SQLite\n"}, 0},
		{"deleteNone", stmttest.Returning, 5, []string{"\nand SQLite\n"}, 0},
		{"dropLast", stmttest.Returning, 4, []string{"\nand SQLite\n"}, 0},
		{"starKeyFirst", stmttest.Returning, 5, []string{"\nand SQLite\n"}, 0},
		// The bugs of slice 15, each found by a value of a subquery that is not the one that SQLite finds,
		// as [subqueryCall.check] says, or, for ownChanges and noRowMatches, by the rows, the count of changes, or the
		// tables that differ from SQLite's: on 2026-11-30, after a subquery fails at its second row and
		// the generators aim its rows, 9 of 12, 12 of 30, 7 of 12, 6 of 12, 12 of 12, 4 of 12, 12 of 30,
		// and 6 of 12, and firstOfSeveral, of that rule, 13 of 30. lastRow gives a value where the error
		// is due, and orderIgnored changes a value only with LIMIT 1 and an ORDER BY that its access does
		// not deliver. All but firstNotNull, limitZeroRow, and firstOfSeveral run 12 sequences, for the
		// time of the package; on 12 the first two were found by fewer than a third, 2 and 3, on
		// 2026-11-24.
		{"lastRow", stmttest.Subquery, 3, []string{"gives the subquery"}, 12},
		{"firstNotNull", stmttest.Subquery, 4, []string{"gives the subquery"}, 0},
		{"ownChanges", stmttest.Subquery, 2, nil, 12},
		{"keepValue", stmttest.Subquery, 2, []string{"gives the subquery"}, 12},
		{"noRowMatches", stmttest.Subquery, 4, nil, 12},
		{"swapSubqueries", stmttest.Subquery, 1, []string{"gives the subquery"}, 12},
		{"limitZeroRow", stmttest.Subquery, 4, []string{"gives the subquery"}, 0},
		{"orderIgnored", stmttest.Subquery, 2, []string{"gives the subquery"}, 12},
		{"firstOfSeveral", stmttest.Subquery, 4, []string{"gives the subquery"}, 0},
		// The bugs of arithmetic, on the profile of arithmetic, each found by any difference from SQLite
		// or from s4ql's rules for arithmetic but constantsServeNothing, whose rows and errors are
		// SQLite's and which [pair.checkAccess] finds: on 2026-11-30, after the generators aim the rows
		// of a subquery, 9, 9, 1, 15, 1, 12, and 3 of 30, where 2026-11-25 had 10, 6 (7 on 2026-11-26,
		// since nullCompares is planted in a comparison of two columns too), 5, 10, 4, 15, and 4.
		// evalStops and copyAcross fell to 1, by what the sequences of the profile draw now; their least
		// stays 1.
		{"setFromNew", stmttest.Arithmetic, 3, nil, 0},
		{"nullCompares", stmttest.Arithmetic, 3, nil, 0},
		{"evalStops", stmttest.Arithmetic, 1, nil, 0},
		{"errorSkipsRow", stmttest.Arithmetic, 5, nil, 0},
		{"copyAcross", stmttest.Arithmetic, 1, nil, 0},
		{"constantsServeNothing", stmttest.Arithmetic, 4, []string{"and the model chooses"}, 0},
		{"copySelf", stmttest.Arithmetic, 1, nil, 0},
		// A comparison with randomblob that serves the access, as a constant, which the simulation finds
		// only by the error of a length where no row reaches the call: here the model of the access finds
		// it too, by pair.checkAccess, in 7 of the 12 of 30 sequences that found it on 2026-12-08, and the
		// others by that error, which comes before the access, as in seed 82.
		{"randomServes", stmttest.Computed, 2, []string{"and the model chooses", "the engine reports no access of a query that failed on no subquery", "which SQLite's result of its operator justifies it for no row", "by the rules of order the statement fails nowhere"}, 0},
		// The bugs of the functions of text and of ||, on the profile that computes them in SET and in WHERE.
		{"lowerUnicode", stmttest.TextFunctions, 1, nil, 0},
		{"hexLower", stmttest.TextFunctions, 1, nil, 0},
		{"hexNull", stmttest.TextFunctions, 1, nil, 0},
		{"concatTurned", stmttest.TextFunctions, 1, nil, 0},
		{"concatNull", stmttest.TextFunctions, 1, nil, 0},
		// A default computed once for the statement gives every row what it should have, since the bytes
		// of randomblob are the same in every draw and the clock stands. Only the count of the draws
		// tells it, which the statements of an engine of the simulation share.
		{"rowsDefaultOnce", stmttest.Inserts, 1, []string{"it draws random bytes "}, 0},
		// As rowsDefaultOnce. The simulation finds it only where the rows ask for other numbers of bytes.
		{"returningDrawsOnce", stmttest.ReturningExprs, 10, []string{"it draws random bytes ", "the engine gives the rows\n", "the engine gives the error "}, 0},
	} {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			// own is the number of the sequences that find the bug by its own failure.
			found, own := 0, 0
			first := ""
			runs := n
			if b.sequences > 0 {
				runs = min(n, b.sequences)
			}
			for k := range uint64(runs) {
				s := b.profile.Seed(k)
				restarts, limit := variantOf(s)
				var options engine.Options
				options.Plant(b.name)
				i := newInstanceLimited(t, options, nil, limit)
				i.planted = true
				failure := differentialFind(t, s, *length, restarts, nil, i, options)
				i.close()
				if failure == "" {
					continue
				}
				if b.finds != nil && !slices.ContainsFunc(b.finds, func(f string) bool { return strings.Contains(failure, f) }) {
					t.Errorf("seed %v finds the bug by another failure than its own: %v", s, failure)
				}
				if b.finds == nil || strings.Contains(failure, b.finds[0]) {
					own++
				}
				found++
				if first == "" {
					first = failure[:min(len(failure), 2000)]
				}
				clean := newInstanceLimited(t, generatedOptions(), nil, limit)
				if failure := differentialFind(t, s, *length, restarts, nil, clean, generatedOptions()); failure != "" {
					t.Errorf("seed %v finds something without the bug: %v", s, failure)
				}
				clean.close()
			}
			t.Logf("%v of %v sequences of the profile %v find the bug, %v of them by its own failure; the first finds: %v", found, runs, b.profile.Name, own, first)
			if !slow() && atDefault("length") {
				is.True(t, own >= b.least, fmt.Sprint("the bug is found by its own failure too rarely: ", own))
			}
		})
	}
}

// TestPair_tooLongForCache pins the excuse of [pair.tooLongForCache] at the length limit of 1000: a
// create table that SQLite takes and whose statement in the cache is longer than the limit is
// excused, and [cacheStatementLength] measures that statement as the core does, byte for byte at
// the limit, for every kind of default.
func TestPair_tooLongForCache(t *testing.T) {
	// 42 columns of a real with the default .5, whose canonical form 5e-01 is three bytes longer: SQLite
	// takes the text under the limit of 1000, and the cache's statement is longer than the limit.
	table := func(n int, dflt string) string {
		var columns []string
		for i := range n {
			columns = append(columns, fmt.Sprintf("c%v real default%v", i, dflt))
		}
		return "create table t(k int primary key," + strings.Join(columns, ",") + ")strict,without rowid"
	}

	t.Run("should excuse a create table that SQLite takes and whose statement in the cache is longer than the limit, and measure that statement as the cache does", func(t *testing.T) {
		y := tally{}
		p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, 1000), y)
		src := table(42, ".5")
		s, err := stmt.Check(src)
		is.NotError(t, err)
		is.True(t, cacheStatementLength(s.(*stmt.CreateTable)) > 1000)
		is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}))
		is.Equal(t, 1, y["excused: "+excusedCacheLimit])
		is.Equal(t, "", p.o.state(t), "SQLite has no table after the check")
		is.Equal(t, "", p.step(stmttest.Call{Src: table(10, ".5"), Supported: true}))
		is.Equal(t, 1, y["excused: "+excusedCacheLimit])
	})

	t.Run("should measure the statement in the cache as the core does: the core takes a table whose statement is as long as the limit, and refuses one a byte longer", func(t *testing.T) {
		for _, dflt := range []string{".5", "1e300", "-1.5e-300", "0.25"} {
			// Fourteen reals with the default .5, whose canonical form makes the cache's statement longer
			// than SQLite's text, three with the default, a column of each other kind of default, two of them expressions, whose trees the cache holds as hex digits, and a
			// name with a double quote, and a text default of n bytes, which moves the length byte by
			// byte.
			src := func(n int) string {
				var columns []string
				for i := range 14 {
					columns = append(columns, fmt.Sprintf("c%v real default.5", i))
				}
				for i := range 3 {
					columns = append(columns, fmt.Sprintf("d%v real default %v", i, dflt))
				}
				columns = append(columns, `"we""ird" int not null default 00012`, "b blob default X'aBcD'", "z real not null default 0.0", "u text default NULL",
					"q text default 'it''s'", "e text default ('a' || lower(hex(x'00FF')))", "i int default (-(1 + 2) * 3)", "s text default '"+strings.Repeat("x", n)+"'")
				return "create table t(k int primary key," + strings.Join(columns, ",") + ")strict,without rowid"
			}
			length := func(n int) int {
				s, err := stmt.Check(src(n))
				is.NotError(t, err)
				return cacheStatementLength(s.(*stmt.CreateTable))
			}
			n := 1000 - length(0)
			is.True(t, n > 0, dflt)
			is.Equal(t, 1000, length(n), dflt)
			o := newOracleLimited(t, 1000)
			for _, m := range []int{n, n + 1} {
				is.Equal(t, "", o.run(t, src(m)).err, "SQLite takes the table")
				is.Equal(t, "", o.run(t, "drop table t").err)
				i := newInstanceLimited(t, engine.Options{}, nil, 1000)
				got := i.exec(src(m))
				if m == n {
					is.Equal(t, "", got.err, dflt)
					continue
				}
				is.Equal(t, "not supported", got.err, dflt)
				is.Equal(t, "s4ql: not supported: the table t, whose statement in the cache is longer than the length limit", got.message)
			}
		}
	})
}

func TestPair_updateOrder(t *testing.T) {
	// The row of the key 1 gives NULL to x, and that of the key 2 to y; ia holds the row of the key 2
	// first. ib holds the same b in every row, so a range of b reads by ib in SQLite.
	setup := []string{
		"create table t (k int primary key, a int, b int, x int not null, y int not null, nx int, ny int) strict, without rowid",
		"create index ia on t (a)",
		"insert into t values (1, 20, 5, 1, 1, null, 1)", "insert into t values (2, 10, 5, 1, 1, 1, null)",
	}
	cases := []struct {
		name, src string
		// reached and excused report whether the step counts the update whose first row to fail
		// depends on the order, and excuses the engine's error by SQLite's planner.
		reached, excused bool
	}{
		{name: "should compare and count an update by an index whose first row to fail is another than in the order of the key", src: "update t set x = nx, y = ny where a > 0", reached: true},
		{name: "should excuse an update without WHERE that SQLite reads by an index and the engine by the key, as each row alone gives it", src: "update t set x = nx, y = ny", reached: true, excused: true},
		{name: "should find the table in SQLite's plan as the statement spells it", src: "update T set x = nx, y = ny", reached: true, excused: true},
		{name: "should neither count nor excuse an update in the order of the key in both", src: "update t set x = nx, y = ny where k > 0"},
		{name: "should neither count nor excuse an update that sets the key, which both change in the order of the key", src: "update t set k = k, x = nx, y = ny where a > 0"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			y := tally{}
			p := newPair(t, newInstance(t, engine.Options{}), y)
			for _, src := range setup {
				is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
			}
			is.Equal(t, "", p.step(stmttest.Call{Src: c.src, Supported: true}), c.src)
			is.Equal(t, map[bool]int{true: 1}[c.reached], y["reached: "+reachedUpdateOrder], "reached")
			is.Equal(t, map[bool]int{true: 1}[c.excused], y["excused: "+excusedPlannerOrder], "excused")
			is.Equal(t, p.o.state(t), p.i.state(), "SQLite's state after the step")
		})
	}

	t.Run("should not excuse an engine that gives the error of another row than the first in its order", func(t *testing.T) {
		p := newPair(t, newInstance(t, engine.Options{}), tally{})
		for _, src := range setup {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		s, _ := stmt.Check("update t set x = nx, y = ny")
		got := answer{err: "19/1299: NOT NULL constraint failed: t.y"}
		want := answer{err: "19/1299: NOT NULL constraint failed: t.y"}
		is.True(t, !p.checkUpdateOrder(s.(*stmt.Update), nil, false, got, want), "the engine's error is SQLite's")
		got.err = "19/1299: NOT NULL constraint failed: t.x"
		is.True(t, p.checkUpdateOrder(s.(*stmt.Update), nil, false, got, want), "the engine's error is that of its first row")
		want.err, got.err = "19/1299: NOT NULL constraint failed: t.x", "19/1299: NOT NULL constraint failed: t.y"
		is.True(t, !p.checkUpdateOrder(s.(*stmt.Update), nil, false, got, want), "SQLite's error is not that of its first row")
		// Another error of a row, which the first row to fail gives in neither order.
		want.err, got.err = "19/1299: NOT NULL constraint failed: t.y", tooBig
		is.True(t, !p.checkUpdateOrder(s.(*stmt.Update), nil, false, got, want), "the engine's error is of a row, but of no first row")
	})
}

// TestPair_recordSlips pins the known difference of a record that is too long, of docs/todo/sql-front-end.md, at the
// length limit of 1000: the engine refuses the update of two rows whose second record is too long,
// which SQLite stores on some platforms and refuses on others, and the comparison accepts either
// only by an update of each row alone in SQLite.
func TestPair_recordSlips(t *testing.T) {
	setup := []string{
		"create table t (k int primary key, a text, b text not null) strict, without rowid",
		"insert into t values (1, '', '')", "insert into t values (2, '" + strings.Repeat("x", 301) + "', '')",
	}
	cases := []struct {
		name, src string
		// tooBig reports whether the engine refuses the update for a record that is too long, and slips
		// whether [pair.recordSlips] reports the known difference.
		tooBig, slips bool
	}{
		{"should accept an update of two rows whose second record is too long", "update t set b = '" + strings.Repeat("x", 700) + "'", true, true},
		{"should accept such an update whose new key exists too", "update t set k = 1, b = '" + strings.Repeat("x", 700) + "'", true, true},
		{"should not accept an update of one row whose record is too long", "update t set b = '" + strings.Repeat("x", 700) + "' where k = 2", true, false},
		{"should not accept an update of two rows whose records are within the limit", "update t set b = '" + strings.Repeat("x", 600) + "'", false, false},
		{"should not accept an update whose first row meets a key that exists before the record of the second is too long", "update t set k = 2, b = '" + strings.Repeat("x", 700) + "'", false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			y := tally{}
			p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, 1000), y)
			for _, src := range setup {
				is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
			}
			got := p.i.execValues(c.src, nil)
			is.Equal(t, c.tooBig, got.err == tooBig, got.String())
			s, _ := stmt.Check(c.src)
			is.Equal(t, c.slips, p.recordSlips(s.(*stmt.Update), nil, false))
			changes, _ := p.o.changes(t)
			is.Equal(t, int64(0), changes, "SQLite's count of changes after the check")
			if c.tooBig {
				is.Equal(t, p.o.state(t), p.i.state(), "SQLite's state after the check, which the engine's refusal did not change")
			}
		})
	}
}

func TestPair_sortTooBig(t *testing.T) {
	// The measure of the engine builder of slice 13, in docs/todo/slice-13.md: under a length limit of
	// 1,000 bytes, SQLite refuses a select that it sorts where the record of what it sorts of the
	// longest row that both take is longer than the limit, with a real that holds an integer at 8
	// bytes.
	setup := []string{
		"create table l (k int primary key, a text, b text, c real, d real) strict, without rowid",
		"insert into l values (1, '', '" + strings.Repeat("x", 990) + "', 4.0, 5.0)",
	}
	newSetUp := func(t *testing.T) (*pair, tally) {
		t.Helper()
		y := tally{}
		p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, 1000), y)
		for _, src := range setup {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		return p, y
	}

	t.Run("should excuse a sorted select that SQLite refuses for the length of what it sorts, and count it", func(t *testing.T) {
		p, y := newSetUp(t)
		for _, src := range []string{"select * from l order by b, k", "select b from l order by c, k", "select * from l order by a, k limit 1"} {
			is.Equal(t, tooBig, p.o.run(t, src).err, src)
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Query: true, Supported: true}), src)
		}
		// Through Exec, which gives no rows.
		is.Equal(t, "", p.step(stmttest.Call{Src: "select b, b from l order by 1", Supported: true}))
		is.Equal(t, 4, y["excused: "+excusedSortTooBig])
	})

	t.Run("should excuse nothing where SQLite gives the rows", func(t *testing.T) {
		p, y := newSetUp(t)
		for _, src := range []string{"select k from l order by b, k", "select * from l order by k desc"} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Query: true, Supported: true}), src)
		}
		is.Equal(t, 0, y["excused: "+excusedSortTooBig])
	})

	t.Run("should not excuse rows that are not SQLite's without the limit", func(t *testing.T) {
		p, _ := newSetUp(t)
		got := p.i.queryValues("select * from l order by b, k", nil)
		is.Equal(t, "", got.err)
		is.True(t, p.sortTooBig("select * from l order by b, k", nil, got))
		wrong := got
		wrong.rows = []string{strings.Replace(got.rows[0], "1", "2", 1)}
		is.True(t, !p.sortTooBig("select * from l order by b, k", nil, wrong))
	})

	t.Run("should not excuse a sorted select with a literal in a condition that is longer than the limit, which the rule of the length refuses", func(t *testing.T) {
		p, _ := newSetUp(t)
		src := "select k from l where a < '" + strings.Repeat("z", 1001) + "' order by k"
		is.Equal(t, tooBig, p.o.run(t, src).err)
		// The rows of an engine that ignores the rule of the length of a literal.
		ignores := p.o.unlimited(t, src)
		is.Equal(t, 1, len(ignores.rows))
		is.True(t, !p.sortTooBig(src, nil, ignores))
	})
}

// TestPair_subqueryTooLong pins the rule of a literal longer than the length limit in a scalar
// subquery of slice 15, under a limit of 1,000 bytes: an update or a delete is refused with SQLite's
// error and excused; a select with a blob literal, which SQLite turns into NULL and gives rows for,
// is refused with SQLite's error too and excused as such; and a delete with a correlated subquery is
// refused with SQLite's error by the rules of writes.
func TestPair_subqueryTooLong(t *testing.T) {
	long := strings.Repeat("x", 1001)
	setup := []string{
		"create table t (k int primary key, v text) strict, without rowid",
		"create table u (a int primary key, b text, c blob) strict, without rowid",
		"insert into t values (1, 'x')",
		"insert into u values (1, 'x', x'00')",
	}
	newSetUp := func(t *testing.T) (*pair, tally) {
		t.Helper()
		y := tally{}
		p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, 1000), y)
		for _, src := range setup {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		return p, y
	}

	t.Run("should refuse an update and a delete with a long literal in a subquery as SQLite does, and excuse them", func(t *testing.T) {
		p, y := newSetUp(t)
		for _, src := range []string{
			"update t set v = 'y' where k = (select a from u where b = '" + long + "')",
			"delete from t where (select a from u where b > '" + long + "' limit 1) = k",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
			is.Equal(t, tooBig, p.last.err, src)
		}
		is.Equal(t, 2, y["excused: "+excusedLongChange])
		is.Equal(t, p.o.state(t), p.i.state())
	})

	t.Run("should compare a select with a long blob literal in a subquery with SQLite's rows", func(t *testing.T) {
		p, y := newSetUp(t)
		src := "select * from t where k = (select a from u where c = x'" + strings.Repeat("ab", 1001) + "')"
		is.Equal(t, "", p.step(stmttest.Call{Src: src, Query: true, Supported: true}), src)
		is.Equal(t, tooBig, p.last.err, src)
		is.Equal(t, 1, y["excused: "+excusedLongCondition])
	})

	t.Run("should refuse a correlated subquery with a long literal as SQLite does", func(t *testing.T) {
		p, _ := newSetUp(t)
		src := "delete from t where k = (select a from u where v = '" + long + "')"
		is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		is.Equal(t, tooBig, p.last.err)
	})
}

func TestPair_orderBy(t *testing.T) {
	// run the calls on the pair, each of which must give what SQLite or s4ql's rule gives.
	run := func(t *testing.T, p *pair, calls []stmttest.Call) {
		t.Helper()
		for _, c := range calls {
			is.Equal(t, "", p.step(c), fmt.Sprintf("%v with %#v", c.Src, c.Args))
		}
	}
	// queries are the selects of pathsQueries, run as queries, and two as no query.
	var queries []stmttest.Call
	for _, q := range pathsQueries() {
		queries = append(queries, stmttest.Call{Src: q.src(), Args: q.args, Query: true, Supported: true})
	}
	queries = append(queries, stmttest.Call{Src: "select k from u order by s, k limit 2", Supported: true},
		stmttest.Call{Src: "select * from u where i = 1 order by r desc, k", Supported: true})
	long := strings.Repeat("x", 1001)
	// refused are selects with ORDER BY or LIMIT that SQLite or s4ql's rules refuse, in the order of
	// the errors of the engine.
	refused := []stmttest.Call{
		{Src: "select k from u order by x", Query: true},
		{Src: `select k from u where i = ? order by "x" limit ?`, Args: []any{"text", 2.5}, Query: true},
		{Src: "select k from u limit ?", Query: true},
		{Src: "select k from u order by s, k limit ?", Args: []any{math.NaN()}, Query: true},
		{Src: "select k from u where s = ? order by k limit ?", Args: []any{long, 2.5}, Query: true},
		{Src: "select k from u where i = ? order by k limit ?", Args: []any{"text", []byte(long)}, Query: true},
		{Src: "select k from u where i = ? order by k limit ?", Args: []any{"text", 2.5}, Query: true},
		{Src: "select k from u where r = ? limit ?", Args: []any{int64(1), int64(2)}, Query: true},
		// A LIMIT without ORDER BY, and one whose ORDER BY can tie, after the errors above.
		{Src: "select k from u limit 3", Query: true},
		{Src: "select k from u where k <= 1 limit ?", Args: []any{int64(0)}, Query: true},
		{Src: "select k from u order by s limit 2"},
		{Src: "select * from u where i = ? order by r desc, s limit ?", Args: []any{int64(1), int64(2)}, Query: true},
	}
	for _, a := range []any{2.5, 2.0, "2", []byte("2"), []byte{}, nil, int64(-1), int64(math.MinInt64)} {
		refused = append(refused, stmttest.Call{Src: "select k from u order by s limit ?", Args: []any{a}, Query: true},
			stmttest.Call{Src: "select k from u where i = ? limit ?", Args: []any{int64(1), a}, Query: true},
			stmttest.Call{Src: "select * from u where n = ? and s > ? order by r desc, k limit ?", Args: []any{int64(2), "a", a}})
	}

	t.Run("should take selects with ORDER BY and LIMIT, by every path, and refusals of their arguments by s4ql's rules, outside a transaction and in each kind", func(t *testing.T) {
		y := tally{}
		p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, 1000), y)
		p.allPaths = true
		var setUp, writes []stmttest.Call
		for _, src := range pathsSetUp {
			setUp = append(setUp, stmttest.Call{Src: src, Supported: true})
		}
		for _, src := range pathsWrites {
			writes = append(writes, stmttest.Call{Src: src, Supported: true})
		}
		run(t, p, setUp)
		run(t, p, queries)
		run(t, p, refused)
		p.beginTx(false)
		run(t, p, writes)
		run(t, p, queries)
		run(t, p, refused)
		p.endTx(false)
		p.beginTx(true)
		run(t, p, queries)
		run(t, p, refused)
		p.endTx(false)
		is.Equal(t, p.o.state(t), p.i.state())
		is.Equal(t, p.o.state(t), p.other.state())
		var counts []string
		for _, kind := range slices.Sorted(maps.Keys(y)) {
			if strings.Contains(kind, "ORDER BY") || strings.Contains(kind, "LIMIT") || strings.HasPrefix(kind, "excused: ") || strings.Contains(kind, "sort") || strings.Contains(kind, "deliver") || strings.Contains(kind, "plan") {
				counts = append(counts, fmt.Sprint(kind, ": ", y[kind]))
			}
		}
		// Since a LIMIT needs an order that holds the key (2026-11-30), the selects of pathsQueries
		// with a LIMIT run with the key at the end of their ORDER BY, both ways, so most counts moved;
		// the refusals of the order are excused by the rule of types.
		is.Equal(t, strings.Join([]string{
			"excused: a value of another type than its column, checked against s4ql's rule: 90",
			"excused: an argument that no column holds, checked against s4ql's rule: 3",
			"excused: the wrong number of arguments, checked against s4ql's rule: 3",
			"reached: LIMIT 0: 102",
			"reached: LIMIT above the number of rows: 99",
			"reached: LIMIT by an argument a value of another type: 3",
			"reached: LIMIT by an argument not supported: 6",
			"reached: LIMIT by an argument ok: 138",
			"reached: LIMIT of the number of rows: 12",
			"reached: LIMIT run by every path: 366",
			"reached: LIMIT that cuts: 135",
			"reached: LIMIT under an ORDER BY that can tie not supported: 6",
			"reached: LIMIT under an ORDER BY that holds the key ok: 363",
			"reached: LIMIT with an argument that is NULL not supported: 9",
			"reached: LIMIT with an argument that is a blob not supported: 18",
			"reached: LIMIT with an argument that is a blob string or blob too big: 3",
			"reached: LIMIT with an argument that is a negative integer not supported: 18",
			"reached: LIMIT with an argument that is a real a value of another type: 3",
			"reached: LIMIT with an argument that is a real no such column: 3",
			"reached: LIMIT with an argument that is a real not supported: 18",
			"reached: LIMIT with an argument that is a real string or blob too big: 3",
			"reached: LIMIT with an argument that is text not supported: 9",
			"reached: LIMIT without ORDER BY a value of another type: 3",
			"reached: LIMIT without ORDER BY not supported: 6",
			"reached: ORDER BY ascending ok: 165",
			"reached: ORDER BY descending ok: 66",
			"reached: ORDER BY of 1 columns ok: 48",
			"reached: ORDER BY of 2 columns ok: 336",
			"reached: ORDER BY of 3 columns ok: 84",
			"reached: ORDER BY of 4 columns ok: 33",
			"reached: ORDER BY of a column of type BLOB ok: 75",
			"reached: ORDER BY of a column of type INT ok: 618",
			"reached: ORDER BY of a column of type INTEGER ok: 69",
			"reached: ORDER BY of a column of type REAL ok: 147",
			"reached: ORDER BY of a column of type TEXT ok: 195",
			"reached: ORDER BY of a column that takes NULL ok: 534",
			"reached: ORDER BY of a column that the WHERE pins ok: 33",
			"reached: ORDER BY of a column that the table does not have no such column: 3",
			"reached: ORDER BY of mixed directions ok: 270",
			"reached: ORDER BY of the key of an index with a gap, over rows that the gap orders: 35",
			"reached: ORDER BY or LIMIT with arguments that s4ql refuses not supported: 3",
			"reached: ORDER BY or LIMIT with arguments that s4ql refuses wrong number of arguments: 3",
			"reached: ORDER BY over rows with NULL in its columns: 265",
			"reached: ORDER BY run by every path: 506",
			"reached: ORDER BY with LIMIT read by an index that delivers the order beside one that narrows a range: 3",
			"reached: ORDER BY without WHERE ok: 222",
			"reached: chosen a get of a table of several indexes, delivered forward: 33",
			"reached: chosen an index with 0 pinned and a range of a table of several indexes, delivered backward: 3",
			"reached: chosen an index with 0 pinned and a range of a table of several indexes, sorted: 54",
			"reached: chosen an index with 0 pinned of a table of several indexes, delivered backward: 24",
			"reached: chosen an index with 0 pinned of a table of several indexes, delivered forward: 51",
			"reached: chosen an index with 1 pinned and a range of a table of several indexes, delivered backward: 3",
			"reached: chosen an index with 1 pinned and a range of a table of several indexes, sorted: 6",
			"reached: chosen an index with 1 pinned of a table of several indexes, delivered backward: 21",
			"reached: chosen an index with 1 pinned of a table of several indexes, delivered forward: 21",
			"reached: chosen an index with 1 pinned of a table of several indexes, sorted: 69",
			"reached: chosen every row of a table of several indexes, delivered backward: 12",
			"reached: chosen every row of a table of several indexes, delivered forward: 15",
			"reached: chosen every row of a table of several indexes, sorted: 165",
			"reached: chosen no row of a table of several indexes, delivered forward: 15",
			"reached: chosen the primary key with 0 pinned and a range of a table of several indexes, delivered backward: 9",
			"reached: path that delivers the order: 335",
			"reached: path that sorts: 4190",
			"reached: plan of the cache checked: 398",
		}, "\n"), strings.Join(counts, "\n"))
	})

	t.Run("should take them on a database in memory", func(t *testing.T) {
		p := newPair(t, newMemoryInstance(t), nil)
		p.allPaths = true
		for _, src := range pathsSetUp {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		run(t, p, queries)
		run(t, p, refused)
	})
}

// FuzzDifferential runs the sequence of statements that its input chooses, the seed and the number of
// statements, as [TestDifferential] does, on an engine on a database in memory, a test double of the
// core. Its input is a seed of the generator, not SQL text, so the guidance of the fuzzer by coverage
// has little to work with: it explores seeds of the generator, and its executions are not a measure
// of the SQL text that it covers. [FuzzSQL] gives the engine any text.
func FuzzDifferential(f *testing.F) {
	f.Add(uint64(0), uint8(40))
	f.Add(uint64(1), uint8(10))
	// A seed of the profile of ORDER BY and LIMIT, of slice 13.
	f.Add(stmttest.Order.Seed(0), uint8(48))
	f.Fuzz(func(t *testing.T, seed uint64, n uint8) {
		differentialOn(t, seed, int(n%64), false, nil, newMemoryInstance(t))
	})
}

// FuzzDifferential_core runs the sequence of statements that its input chooses, the seed, the number
// of statements, whether the instance restarts, and whether the cache and SQLite have the lowered
// length limit [stmttest.LengthLimit], as [TestDifferential] does.
func FuzzDifferential_core(f *testing.F) {
	f.Add(uint64(0), uint8(40), false, false)
	f.Add(uint64(1), uint8(40), true, false)
	f.Add(uint64(2), uint8(40), false, true)
	f.Add(uint64(3), uint8(40), true, true)
	f.Add(stmttest.Order.Seed(1), uint8(48), false, true)
	f.Fuzz(func(t *testing.T, seed uint64, n uint8, restarts, limited bool) {
		differential(t, seed, int(n%64), restarts, map[bool]int{true: stmttest.LengthLimit}[limited], nil)
	})
}

// fuzzSetUp is the database that [FuzzSQL] runs each text on: tables with names in different cases
// and in quotes, some with rows, a table whose defaults are expressions, with a row, one whose
// defaults are expressions that s4ql cannot compute, one whose defaults call strftime and
// randomblob, with a row, one whose defaults are the current time, with a row, and one with documents.
var fuzzSetUp = []string{
	"create table t1 (v1 int primary key) strict, without rowid",
	"insert into t1 (v1) values (1)",
	"insert into T1 (V1) values (-9223372036854775808)",
	`create table "Foo bar" ("Bar""x" int primary key) strict, without rowid`,
	`insert into "foo BAR" ("bar""X") values (7)`,
	"create table Été (abort int primary key) strict, without rowid",
	`create table "T""2" (v int primary key) strict, without rowid`,
	"create table d1 (k int primary key, s text default ('m_' || lower(hex(x'00FF'))), n int not null default (1 + 2 * 3), r real default (1 / 2.0), c text) strict, without rowid",
	"insert into d1 (k) values (1)",
	"create table d2 (k int primary key, o int default (9223372036854775807 + 1), z int not null default (1 / (2 - 2)), c text) strict, without rowid",
	"create table d3 (k int primary key, id text default ('m_' || lower(hex(randomblob(16)))), c text not null default (strftime('%Y-%m-%dT%H:%M:%fZ')), " +
		"n text default (strftime('%Q')), b blob default (randomblob(4)), f text default (strftime('%f') || strftime('%f'))) strict, without rowid",
	"insert into d3 (k) values (1)",
	"create table ts (k int primary key, s text) strict, without rowid",
	"insert into ts (k, s) values (1, '56.789')",
	"insert into ts (k, s) values (2, '%f')",
	"create table d4 (k int primary key, at text not null default current_timestamp, day text default (date('now')), hms text default current_time, sec int default (unixepoch()), jd real default (julianday('now'))) strict, without rowid",
	"insert into d4 (k) values (1)",
	"create table m2 (b text, v int, a int, primary key (a, b)) strict, without rowid",
	"insert into m2 values ('x', 1, 1), ('y', null, 1), ('x', 3, 2)",
	"create table u2 (k int primary key, e text unique, a int, b int, unique (a, b)) strict, without rowid",
	"create unique index u2k on u2 (b desc, k)",
	"insert into u2 values (1, 'x', 1, 1), (2, null, 1, 2), (3, 'y', null, 1), (4, 'z', 4, 4)",
	"create table fp (k int primary key, u int unique, up int references fp (u)) strict, without rowid",
	"create table fc (a int, b int, p int references fp (k) on delete cascade, q int references fp (u) on delete set null, c text, primary key (a, b)) strict, without rowid",
	"insert into fp values (1, 10, null), (2, 20, 10), (3, 30, 30)",
	"insert into fc values (1, 1, 1, 10, 'x'), (1, 2, 2, null, 'y'), (2, 1, null, 30, null)",
	"create table mz (k int primary key, u int unique, up int references mz (u) on update cascade, c text not null default 'm') strict, without rowid",
	"create table my (a int primary key references mz (k) on update cascade, q int not null references mz (u) on update cascade) strict, without rowid",
	"create table mx (k int primary key, p int references my (a) on update cascade on delete set null, v int) strict, without rowid",
	"insert into mz values (1, 10, null, 'x'), (2, 20, 10, 'y'), (3, 30, 30, 'z')",
	"insert into my values (1, 10), (2, 10), (3, 30)",
	"insert into mx values (1, 1, 1), (2, 1, 2), (3, 2, 3), (4, null, 4)",
	"create table j1 (k int primary key, d text) strict, without rowid",
	`insert into j1 values (1, '{"a":"x\u0031","n":3,"b":true,"l":[1,[2]],"o":{"p":null}}'), (2, ' {"a":null, "n" : 1.5 } '), (3, null), (4, '{a:1}'), (5, '{"a":1,"a":2}'), (6, '{"a"')`,
	"create table u3 (k int primary key, e text not null unique, a int not null, b int not null, n int unique, unique (a, b)) strict, without rowid",
	"insert into u3 values (1, 'x', 1, 1, null), (2, 'w', 1, 2, null), (3, 'v', 2, 1, 7), (4, 'u', 2, 2, null)",
	"create table fw (k int primary key, g int, r real, i int, h int not null) strict, without rowid",
	"create index fw_g on fw (g, h desc)",
	"insert into fw values (1, 1, -1e100, 9223372036854775807, 0), (2, 1, -2e10, 1, 1), (3, 2, 1.0, -1, 2), (4, 2, 0.3, 0, -1), (5, null, 0.1, 0, 1), (6, 1, 1e100, 0, 2)",
}

// shardedAdd gives a function that adds a seed of f, as f.Add does, if the shard of the test holds
// its place among the seeds, as [testshard.Get] gives the shard: every seed outside a run in shards,
// so that the shards of the sanitizer's job share the seeds of a fuzz test, which run as its
// subtests.
func shardedAdd(f *testing.F) func(args ...any) {
	shard := testshard.Get(f)
	i := 0
	return func(args ...any) {
		if shard.Holds(i) {
			f.Add(args...)
		}
		i++
	}
}

// FuzzSQL runs any SQL text on the engine on a database in memory, a test double of the core, with
// the tables of [fuzzSetUp], and on SQLite with the same tables, and compares what each gives, as
// [TestDifferential] does, and the tables after it. It runs the text through Query, or through Exec
// if exec. [FuzzSQL_core] runs the same on the storage core, which is several tens of times slower.
func FuzzSQL(f *testing.F) {
	fuzzSQL(f, newMemoryInstance)
}

// FuzzSQL_core is [FuzzSQL] on the storage core, with a store in memory. After the text it also writes a
// snapshot, and starts from it again.
func FuzzSQL_core(f *testing.F) {
	fuzzSQL(f, func(t testing.TB) *instance { return newInstance(t, engine.Options{}) })
}

// fuzzSQL is [FuzzSQL] on the instances of newInstance. Its seeds are statements of a sequence of
// the mixed profile, the texts of [stmttest.Others] and [fuzzSetUp], every 500th text of the corpus,
// and texts with arithmetic, with text, of ALTER TABLE, of upserts, of inserts of several rows, of
// common table expressions, alone and in joins, of functions and CAST, of compounds, of inserts of the rows of a select, of expressions in VALUES, of strftime, of the
// current time, of randomblob, of a primary key of several columns, of constraints of uniqueness, of
// foreign keys, of
// sqlite_master, of JSON, of correlated subqueries, of names in subqueries, of parameters that are numbers or names, of rows whose
// order decides the answer, and of rows that come in an order or before an error. The clock of the instance moves
// within a statement, as [clock] says, and SQLite's stands at the time of its first read, so that a
// statement whose calls of strftime read more than one time differs from SQLite.
func fuzzSQL(f *testing.F, newInstance func(t testing.TB) *instance) {
	add := shardedAdd(f)
	q := newSequence(f, stmttest.Mixed.Seed(1))
	for range 40 {
		c := q.Next()
		add(c.Src, !c.Query)
	}
	for _, src := range slices.Concat(fuzzSetUp, stmttest.Others) {
		if !strings.Contains(src, "%") {
			add(src, false)
			continue
		}
		add(fmt.Sprintf(src, `"foo BAR"`, `"BAR""x"`, 7), false)
		add(fmt.Sprintf(src, "T1", "v1", 1), true)
	}
	for i, e := range corpus.All() {
		if i%500 == 0 {
			add(e.SQL, i%1000 == 0)
		}
	}
	// Arithmetic and a column compared with or set to a column, which the statement pass takes since
	// the engine step of arithmetic, and which the pair judges by the rules of expression_test.go.
	for i, src := range []string{
		"select a.v1, b.v1 from t1 a left join t1 b on b.v1 = a.v1 and 1 = 0",
		"select a.v1, b.v1 from t1 a left join t1 b on b.v1 = a.v1 and (select count(*) from t1) = 0",
		"select a.v1 as n from t1 a join t1 b on b.v1 = a.v1 and 1 in (n)",
		"select a.v1 from t1 a left join t1 b on 1 = 0 where b.v1 = a.v1",
		"select a.v1 from t1 a left join t1 b on b.v1 = a.v1 and 1 = 0 order by a.v1 limit 1",
		"select 1 from t1 a left join t1 b on b.v1 = a.v1 and exists (select * from t1)",
		"select a.v1 from t1 a join t1 b on exists (select * from t1)",
		"select a.v1 + 1, count(b.v1) from t1 a left join t1 b on b.v1 = a.v1 where exists (select * from t1) group by a.v1 + 1",
		"select a.v1 = b.v1 from t1 a join t1 b on b.v1 > a.v1",
		"select a.v1 from t1 a join t1 b on b.v1 = a.v1 and exists (select * from t1) and b.v1 = (select v1 from t1)",
		"select x.k, y.k from ts as x left join ts as y on y.k = x.k + 0 and y.s = x.s and y.k = x.k where y.k > 1 order by y.s desc, x.k, y.k limit 2",
		"select x.k, y.k, 6 / (y.k - 2) as n from ts as x join ts as y on y.k = x.k order by n",
		"select x.k, y.k from ts as x left join ts as y on x.k = 2 and y.k = x.k where y.k is null order by x.k, y.k desc limit 1",
		"select x.k from ts as x left join ts as y on y.k = x.k and 6 / (y.k - 2) < 0",
		"select x.k from ts as x left join ts as y on y.k = x.k where 6 / (y.k - 2) < 0",
		"select x.k from ts as x left join ts as y on x.k > 0 where y.k = x.k",
		"select x.k from ts as x join ts as y on y.s = x.k",
		"select x.k from ts as x left join ts as y on y.k = x.k where 6 / (x.k - 2) < 0",
		"select x.s, max(y.k) as n from ts as x left join ts as y on y.k = x.k and x.k > 1 group by x.s having count(y.k) = 0 order by n",
		"select * from ts as x join ts as y on y.k = x.k",
		"select x.k from ts as x right join ts as y on y.k = x.k",
		"select x.k, y.k, z.k from ts x join ts y on y.k = x.k join ts z on z.k = y.k",
		"select * from ts x left join ts y on y.k = x.k and y.k > 1 left join ts z on z.k = y.k order by x.k, y.k desc, z.k limit 2",
		"select x.k, z.k from ts x left join ts y on y.k = x.k and y.k > 1 join ts z on z.k = x.k and 6 / (y.k - 2) < 0",
		"select x.k, z.k from ts x left join ts y on y.k = x.k and 6 / (y.k - 2) < 0 join ts z on z.k = y.k where y.k <> 2",
		"select z.s, count(*), max(y.k) as n from ts x left join ts y on y.k = x.k join ts z on z.k = x.k where y.k is null group by z.s order by n",
		"select x.k from ts x join ts y on y.k = x.k and y.k < z.k join ts z on z.k = 2",
		"select x.k from ts x left join ts y on y.k = x.k and y.k < z.k join ts z on z.k = x.k",
		"select x.k from ts x join ts y on y.k = x.k join ts z on z.k = x.k + y.k",
		"select x.k from ts x left join ts y on x.k > 0 join ts z on z.k = x.k and y.k = x.k",
		"select x.k from ts x join (ts y join ts z on z.k = y.k) on y.k = x.k",
		"select a.v1, b.v1, c.v1, d.v1 from t1 a join t1 b on b.v1 = a.v1 left join t1 c on c.v1 = b.v1 + 0 and c.v1 = a.v1 cross join t1 d on d.v1 = c.v1 order by d.v1, a.v1, b.v1, c.v1",
		// IN of a list on a column of a key, whose values the access looks up.
		"select * from m2 where a in (2, null, 1, 2) order by a desc, b desc",
		"select b, v from m2 where a = 1 and b in ('y', 'x', 'zz') and v is not null order by b limit 2",
		"select a, count(*), max(v) from m2 where a in (1, 3) and b > 'a' group by a",
		"select k from u2 where b in (4, 1 + 1, 1) order by b desc, k limit 3",
		"select k from u2 where a = 1 and b in (2, 1) and k in (2, 5) order by e",
		"select x.k, y.b from u2 x left join m2 y on y.a = x.a and y.b in ('x') where x.b in (1, 2) order by x.b, x.k, y.a, y.b",
		"update m2 set a = a + 1 where a in (1, 2) returning a, b",
		"update u2 set k = 3 - k where k in (1, 2)",
		"delete from u2 where e in ('x', 'z', null)",
		// Two features in one statement, which the pair judges by its text, as [judgeText] says.
		"select b.k from (select k, s from ts where k > 0) as b left join t1 on t1.v1 = b.k and 6 / (b.k - 2) < 0 where b.s || ? <> 'x'",
		"select distinct s from ts where exists (select 1 from t1 where t1.v1 = ts.k) or 6 / (k - 2) > 0",
		"select s, row_number() over (order by k) from ts where s like ? escape ? or k in (select v1 from t1 where v1 <> ts.k)",
		"select s, count(*), max(k + 9223372036854775806) from ts where (select count(*) from t1 where t1.v1 = ts.k) >= 0 group by s having max(k) > 0 or s like '%'",
		"update ts set s = s || ? where k in (select v1 from t1) or 6 / (k - 2) > 0 returning k, s || s",
		"delete from ts where not exists (select 1 from t1 where t1.v1 = ts.k) and (s like 'a%' or 1 / ? = 1)",
		// ALTER TABLE, whose ADD COLUMN the pair judges by [stmttest.RuleOfAdd], and whose RENAME by [stmttest.RuleOfRename].
		"alter table ts add column n int not null default 7",
		"alter table t1 add \"a \"\"b\" real default (-0.5) not null;",
		"alter table TS add S text",
		"alter table ts add x blob default x'00ff' ; -- c",
		"alter table ts add n int not null",
		"alter table ts add n text default current_timestamp",
		"alter table ts add n int default (k + 1) primary key",
		"alter table ts add n int unique",
		"alter table ts add n int /* c */",
		"alter table nope add n int not null default (null)",
		"alter table ts rename to other",
		"alter table ts rename to TS",
		"alter table TS rename to \"a \"\"b\" ; -- c",
		"alter table ts rename to t1",
		"alter table ts rename to s4ql_t",
		"alter table nope rename to other",
		"alter table ts rename s to \"it's\"",
		"alter table ts rename column k to K",
		"alter table ts rename column s to s",
		"alter table ts rename s to k",
		"alter table t1 rename nope to n",
		"alter table ts rename column \"no \"\"pe\" to 'n'",
		"alter table ts drop column s",
		"alter table ts drop s; -- c",
		"alter table TS drop \"K\"",
		"alter table ts drop column nope",
		"alter table nope drop column s",
		"alter table ts drop s; alter table ts add s int default 7; insert into ts (k) values (9)",
		// An insert of the rows of a select, which the pair judges by [stmttest.PlanSelected].
		"insert into ts select * from ts",
		"insert into ts (k) select k + 10 from ts order by k desc limit 1 returning *",
		"insert into ts select k + ?, s from ts where true on conflict (k) do update set s = excluded.s || ts.s returning k, s",
		"insert into ts (s, k) select x.s, y.k from ts x left join ts y on y.k = x.k + 1 where true on conflict do nothing",
		"with x as (select max(k) as k from ts) insert into ts (k) select k + 1 from x union all select k + 2 from x",
		"insert into d1 (k) with x (k) as (select 5) select k from x returning s, n, r",
		"insert into d2 (k) select v1 from t1 where 1 = 0",
		"insert into d2 (k, o, z) select 1, 6 / (k - 2), 1 from ts order by k",
		"insert into m2 select s, 1, count(*) from ts group by s on conflict (a, b) do update set v = v + 1",
		"insert into u2 (k, e) select k + 10, s from ts union select k + 20, 'x' from ts order by 1",
		"insert into u2 (k, a, b) select row_number() over (order by k desc) + 10, 1, (select max(v1) from t1 where t1.v1 = ts.k) from ts",
		"insert into ts select k, k from ts",
		"insert into ts (k) select * from ts",
		"insert into ts select * from ts on conflict do nothing",
		"insert into t1 select * from t1 where v1 not in (select v1 from t1)",
		"insert or ignore into ts select * from ts",
		// IN of a subquery, which the pair judges as it does an OR.
		"select * from ts where k in (select v1 from t1)",
		"select k from ts where k not in (select v1 from t1 where v1 > 1) order by k desc limit 2",
		"select k from ts where s in (select s from ts where k = ? group by s having count(*) > 0) or k in (select max(v1) from t1)",
		"select k from ts where k + 1 in (select 6 / v1 from t1) and null not in (select v1 from t1 where 1 = 0)",
		"select s, count(*) from ts where k in (select distinct v1 from t1) group by s having count(*) not in (select v1 from t1 order by v1 limit 1)",
		"select x.k, y.k from ts as x left join ts as y on y.k = x.k and y.k in (select v1 from t1) where x.k not in (select b.v1 from t1 a join t1 b on b.v1 = a.v1)",
		"select distinct s from ts where k in (select k from ts)",
		"select k from ts where k in (select k, s from ts)",
		"select k from ts where k in (select v1 from t1 where v1 = ts.k)",
		"select k from ts where s in (select v1 from t1)",
		"select k from ts where k in t1",
		"select k from ts where k in (select v1 from t1 union select 1)",
		"select k in (select v1 from t1) from ts",
		"update ts set s = 'z' where k in (select k from ts where s <> 'z') returning *",
		"delete from ts where k not in (select v1 from t1 order by v1 desc limit 1)",
		// The order of the rows of RETURNING, rows and groups before an error, and a refusal of a name.
		"update ts set s = 'q' where s like 'a%' returning k, s",
		"delete from ts where exists (select 1 from t1 where t1.v1 = ts.k) returning *",
		"update ts set k = k + 40 where k >= (select min(v1) from t1 where t1.v1 = ts.k) returning k",
		"insert into ts (k, s) values (9, 'i'), (7, 'g'), (8, 'h') on conflict (k) do update set s = excluded.s returning k",
		"select k, 6 / (k - 2) from ts where s is not null",
		"select s, max(k), 6 / (count(*) - 1) from ts group by s",
		"select s, sum(k) / (count(*) - 1) as n from ts group by s order by n limit 2",
		"select max(k) as n from ts where k = (select v1 from t1 where v1 = n) and k = (select v1 from t1 order by k limit 1)",
		// -> and ->>, whose errors the pair judges by SQLite's value of the operator.
		"select d -> '$.a', cast(d ->> '$.a' as text), cast(d ->> '$.n' as real) as n, d ->> '$.o.p' is null from j1 where k < 4 order by n, k",
		"select d -> '$' from j1 order by k desc",
		`select cast(d ->> '$."n"' as integer) from j1`,
		"select k from j1 where k < 3 and d -> '$.l[#-1][0]' in ('2', 'null') or d ->> '$.a' is null order by k",
		"select d -> '$.b' as b, count(*), max(cast(d ->> '$.b' as int)) from j1 where k = ? group by d -> '$.b' order by b",
		"select x.k, y.k from ts as x left join j1 as y on y.k = x.k and cast(y.d ->> '$.a' as text) = x.s order by x.k",
		"select k from j1 where d ->> '$.a' = 'x'",
		"select k from j1 where d -> 'a' = 1",
		"select json_extract(d, '$.a') from j1",
		`select '{"a":[1,"x"]}' -> '$.a', cast(? ->> '$[0]' as text)`,
		"update j1 set d = d -> '$.o' where k = 1 returning cast(d ->> '$.p' as text)",
		`insert into j1 values (7, '[1, 2]' -> '$') on conflict (k) do update set d = excluded.d -> '$[0]'`,
		"delete from j1 where k > 3 and cast(d ->> '$.a' as integer) = 1",
		// OR, which the pair judges by the rules of or_test.go.
		"select * from ts where k = 1 or s = 'a'",
		"select k from ts where k > 1 and (s = 'a' or s is null and k <> 2 or 6 / (k - 2) < 0) order by k desc limit 2",
		"select k from ts where (1 = 2 or null = 1) or k in (1, 2) and not k = 1",
		"select k from ts where k = (select max(k) from ts) or exists (select * from t1 where v1 = 1 or v1 = 2)",
		"select s, count(*) from ts where k = ? or ? is null group by s having count(*) > 1 or s is null order by s",
		"select x.k, y.k from ts as x left join ts as y on y.k = x.k and (x.s = 'a' or y.s is null) where x.k > 0 or y.k is null order by x.k, y.k",
		"select x.k from ts as x join ts as y on y.k = x.k or y.s = x.s",
		"select x.k, y.k, z.k from ts as x left join ts as y on y.k = x.k and 1 = 0 left join ts as z on z.k = x.k and (1 = 2 or 2 = 2) where x.k > 0 or z.k is null order by x.k, y.k, z.k",
		"update ts set s = 'b' where s = 'a' or k = 2 returning *",
		"delete from ts where 1 = '1' or 1 = 1",
		"delete from ts where (k = 1 or (s = 'a' and k + 9223372036854775807 > 0))",
		// Inserts with several errors in their text, whose order a row with a CAST changes.
		"insert into nope (nope) values (cast(1 as int)), (2, 3)",
		"insert into ts (k, nope) values (cast(1 as int), 'a'), (2)",
		"insert into ts (k, s) values (8, 'a'), (9), (cast(1 as int), 'b')",
		"insert into ts (k, s) values (8, zz), (cast(9 as int), yy) on conflict (nope) do nothing",
		"insert into ts (k, s) values (cast(8 as int), 'a', 1), (9, 'b', 2) returning nope",
		"insert or ignore into ts (k) values (8), (8) on conflict (k) do nothing",
		// A primary key of several columns.
		"create table m3 (a int, b int, c text, primary key (c, a)) strict, without rowid",
		"create table m3 (a int, b int, primary key (a, z)) strict, without rowid",
		"create table m3 (a int, b int, primary key (a desc, b)) strict, without rowid",
		"insert into m2 values ('x', 7, 1), ('z', 8, 1) on conflict (b, a) do update set v = excluded.v where v < 7 returning *",
		"insert into m2 values ('x', 7, 1) on conflict (a) do nothing",
		"insert into m2 (v, b) values (1, 'x')",
		"update m2 set a = a + 1 where b = 'x' returning *",
		"update m2 set b = 'x' where a = 1",
		"delete from m2 where a = 1 and b >= 'y'",
		"select * from m2 where a = 1 and b > 'x' order by b desc",
		"select * from m2 where b = 'x' order by a, b limit 1",
		"select * from m2 order by a limit 1",
		"select a, count(*) from m2 group by a order by a desc",
		"select distinct a from m2 order by a",
		"select x.k, y.b from ts as x left join m2 as y on y.a = x.k and y.b > 'x' order by x.k, y.a, y.b",
		"select x.v, y.v from m2 as x join m2 as y on y.b = x.b and y.a = x.v",
		"select a, b, row_number() over (partition by b order by a), count(*) over () from m2 order by a, b",
		"select a, row_number() over (order by a) from m2",
		// The table of the tables and the indexes, and what it refuses.
		"select type, name, tbl_name from sqlite_master order by name",
		"select name from sqlite_master where type = 'table' order by name",
		"select 1 from sqlite_master where type = ? and name = 't1'",
		"select tbl_name, count(*) from sqlite_master where type = 'index' group by tbl_name having count(*) > 1 order by tbl_name desc",
		"select a.name, b.name from sqlite_master a left join sqlite_master b on b.tbl_name = a.name and b.type = 'index' where a.type = 'table' order by a.name, b.name",
		"select k from ts where s in (select name from sqlite_master where name like '%s')",
		"select exists (select * from sqlite_master where name = 'ts' or tbl_name > 't')",
		"with sqlite_master as (select k as name from ts) select name from sqlite_master order by name",
		"delete from ts where k <= (select count(*) from sqlite_master where name >= 't')",
		"select sql from sqlite_master where name = 'ts'",
		"select * from sqlite_master",
		"select name from sqlite_schema",
		"delete from sqlite_master",
		"pragma table_info(ts)",
		"pragma table_list",
		"select name from pragma_index_list('u2')",
		// Names in a subquery that several tables have or none, and values where they do not stand alone.
		"delete from ts where k in (select k from ts as x join t1 as y on y.v1 = x.k and x.k = ts.k)",
		"select k from ts where nope is null and k in (select k from ts as x join m2 as y on y.a = x.k join m2 as z on z.a = x.k where v = 1)",
		"select k from ts where k in (select x.k from ts as x join ts as y on y.k = x.k where nope = 1 order by ts.s, x.k, y.k limit 2)",
		"select k from ts where nope is null and not exists (select nada from t1)",
		"select k from ts where k in (select case when nope is null then ts.k else nada end from t1)",
		"select (select max(k) from ts where s = 'a' group by s order by s)",
		"delete from ts where k > 1 returning k, k in (7, case when 1 = 1 then 1 else 1 / (1 - 1) end, 3)",
		"select distinct x.k, x.s from ts as x left join m2 as x on x.a = x.k order by x.k limit 1",
		"select distinct x.k, x.s from ts as x join m2 as x on x.v = 1 order by x.k limit 1",
		"select distinct ts.k + 1, k + 1 from ts order by k + 1 limit 1",
		"select k from ts where k in (select distinct a from m2 order by v)",
		"select s, count(*) from ts group by s having 1 is null and count(nope) = 1",
		// LIKE, which the pair judges by the same rules.
		"select * from ts where s like 'A%' and k > 0",
		`select k from ts where k like ? or s not like '%\_a' escape '\' order by k desc limit 2`,
		"select k, s like 'æ%' as m from ts where s like s || '%' escape null or 1 like 1.0 order by m, k",
		"select k from ts where k = 1 and s like 'a' escape 'ab' or s like x'25' escape ''",
		"select s like '_', count(*) from ts where not s like 'a' group by s like '_' having max(s) not like min(s)",
		"select x.k, y.k from ts as x left join ts as y on y.k = x.k and y.s like x.s where x.s not like '%b' order by x.k",
		"update ts set s = 'a%' where s like '%' and exists (select * from t1 where v1 like '1%') returning k",
		"delete from ts where s not like ? escape ?",
		"insert into u2 values (5, 'x', 1, 1), (6, null, 1, null), (7, 'w', 4, 4) on conflict do nothing returning *",
		"insert into u2 values (5, 'x', 9, 9), (2, 'v', 8, 8) on conflict (e) do update set b = excluded.b, k = excluded.k returning k",
		"insert into u2 values (5, 'v', 1, 2) on conflict (b, a) do update set e = excluded.e where excluded.k > ?",
		"insert into u2 values (1, 'y', 4, 4)",
		"insert into u2 values (5, 'x', 1, 1) on conflict (a) do nothing",
		"update u2 set b = b + 1 where a = 1 returning *",
		"update u2 set a = 1, e = null",
		"update u2 set e = 'x' where a = 4",
		"delete from u2 where e = 'x' returning b",
		"select * from u2 where a = 1 and b > 1 order by b desc, k",
		"select k from u2 where e = 'x' order by b, k limit 1",
		"select k from u2 order by e limit 1",
		// An order that holds a unique set without NULL, and some that do not.
		"select k from u3 order by e desc limit 2",
		"select * from u3 where a > 0 order by b, a desc limit ?",
		"select k from u3 order by a limit 2",
		"select k from u3 order by n limit 2",
		"select k from u3 order by n, k limit 2",
		"select e as a, k from u3 order by a, b limit 2",
		"select lower(e) as e, k from u3 order by e limit 2",
		"select distinct a, b, n from u3 order by b, a limit 3",
		"select k, row_number() over (partition by a order by b desc) as rn, row_number() over (order by e) from u3",
		"select k, row_number() over (partition by a order by n) as rn from u3",
		"select x.k, y.e from u3 as x left join u3 as y on y.k = x.a order by x.e, y.b, y.a limit 3",
		"select x.k, y.e from u3 as x join u3 as y on y.k = x.a order by x.e limit 3",
		"with c as (select a, b, n from u3) select n from c order by b, a limit 2",
		"select b from (select b, e from u3 order by e limit 3) order by b limit 2",
		"select k from u3 where a = (select a from u3 order by e limit 1) and k in (select k from u3 order by a, b limit 3)",
		"select k from (select k from u3 order by e limit 1) union all select b from (select b, a from u3 order by a, b limit 2) order by 1",
		"delete from u3 where k in (select k from u3 order by e limit 1) returning *",
		"create unique index u2b on u2 (b)",
		"create unique index u2b on u2 (a desc, k)",
		"drop index u2k",
		"drop index sqlite_autoindex_u2_1",
		"create table d (k int primary key, v int unique, w text, unique (w, v)) strict, without rowid",
		// Foreign keys, which the pair judges by [pair.fuzzKeyed].
		"create table d (k int primary key references fp (k), v int, foreign key (v) references fp (u) on delete set null) strict, without rowid",
		"create table d (k int primary key, v int, foreign key (v) references d (k) on delete cascade) strict, without rowid",
		"create table d (k int primary key, v text references fp (u)) strict, without rowid",
		"create table d (k int primary key, v int references nosuch (u) on delete restrict) strict, without rowid",
		"create table d (a int, b int, v text, primary key (a, b), foreign key (b, a) references fc (b, a)) strict, without rowid",
		"create table d (k int primary key, foreign key (missing) references fp (k)) strict, without rowid",
		"create table d (k int primary key, x int references missing (k), foreign key (missing) references fp (k)) strict, without rowid",
		"create table d (k int primary key references fp (k, u)) strict, without rowid",
		"create table \"Ä\" (\"Å\" int primary key, v int references \"Ä\" (\"Å\"), w int references \"ä\" (\"Å\")) strict, without rowid",
		"create table \"Ä\" (\"Å\" int primary key, v int references \"Ä\" (\"Å\")) strict, without rowid",
		"alter table ts add column x int references fp (u) on delete cascade",
		"alter table ts add column x int not null default 1 references fp (k)",
		"insert into fp values (4, 40, 50), (5, 50, 40), (6, 60, null) returning k, up",
		"insert into fp values (4, 40, 41)",
		"insert into fp values (1, 11, 11) on conflict (k) do update set u = excluded.u, up = excluded.up",
		"insert into fc values (3, 3, 3, 30, 'z'), (3, 4, 1, null, 'z') on conflict do nothing",
		"insert into fc values (1, 1, 3, 20, 'z') on conflict (a, b) do update set p = excluded.p, q = excluded.q + 0 returning *",
		"insert into fc (a, b, p) values (7, 7, 7)",
		"update fp set u = u + 1 where k = 2",
		"update fp set u = u, up = u",
		"update fp set k = k + 1 returning *",
		"update fc set p = 3, q = 6 / (a - 2)",
		"update fc set q = p where c = 'x'",
		"delete from fp where k = 1 returning k, u",
		"delete from fp where k >= 2",
		"delete from fp",
		"delete from fc where p in (select k from fp where up is null)",
		"select * from fc where a in (1, 2) and b = 1 order by c",
		"select x.k, y.c from fp x left join fc y on y.p = x.k order by x.k, y.a, y.b",
		"drop table fp",
		"drop table fc",
		"drop index sqlite_autoindex_fp_2",
		// The cascades of an update.
		"update mz set k = k + 10",
		"update mz set k = k - 1 returning k, up",
		"update mz set u = u * 2, k = 7 - k where k <> 2",
		"update mz set u = null where k = 1",
		"update mz set u = null, c = null where k = 3",
		"update mz set k = 2 where k = 1",
		"update mz set u = u, k = k, up = u",
		"update mz set k = k + 10, up = 6 / (k - 2)",
		"update mz set k = k + 10, c = (select max(v) || '' from mx where p = mz.k)",
		"insert into mz values (9, 10, 10, 'n') on conflict (u) do update set k = excluded.k, up = excluded.up returning *",
		"update my set a = a + 5 where a = 2",
		"update my set q = 30",
		"delete from mz where k = 1",
		"drop table mz",
		"create table d (k int primary key, v int, foreign key (v) references mz (u) on delete set null on update cascade) strict, without rowid",
		"create table d (k int primary key, v int references mz (u) on update no action references mz (k) on update cascade) strict, without rowid",
		"create table d (k int primary key, v int references mz (u) on update cascade references mz (k) on update cascade) strict, without rowid",
		"create table d (k int primary key, v int references mz (u) on update set null) strict, without rowid",
		"create table d (k int primary key, v int references mz (u) on update restrict on update cascade) strict, without rowid",
		"alter table ts add column x int references mz (u) on update cascade",
		"select 0 from t1 a order by a.v1 limit 0",
		"select a.* from t1 a limit 0",
		"select count(*) from t1 a group by a.v1",
		"select * from t1 where v1 = v1",
		"select * from t1 where v1 + 1 = 2",
		"select * from t1 where 2 > -v1",
		"select * from t1 where v1 * 9223372036854775807 > 0",
		"select * from t1 where v1 = (select v1 from t1 where v1 * 2 = 2)",
		"update t1 set v1 = v1 + 10 returning *",
		"update t1 set v1 = v1",
		"delete from t1 where v1 / (v1 - v1) = 1",
		`select * from "foo BAR" where "bar""X" - 7 = 0`,
		// Text, which the engine refuses as it binds the expression.
		"update t1 set v1 = 'a' || lower(hex(v1)) returning *",
		"select * from t1 where v1 = (select v1 from t1 where lower(v1) = 'a')",
		"delete from t1 where hex(nosuch) = ?",
		"select * from t1 where v1 || ? = 'x'",
		// Upserts, which the pair judges by the rules of upsert_test.go.
		"insert into t1 values (1) on conflict (v1) do nothing",
		"insert into t1 values (2) on conflict (v1) do update set w = excluded.v1 + 1 where excluded.v1 > 0 returning *",
		"insert into t1 values (1) on conflict (v1) do update set v1 = excluded.v1 + 1",
		`insert into "foo BAR" values (7) on conflict ("bar""X") do nothing returning *`,
		"insert into t1 values (-1) on conflict (V1) do update set w = 1 where excluded.v1 * 9223372036854775807 > 0",
		"insert into t1 values (1) on conflict (v1) do update set w = lower(?) || hex(excluded.v1) where ? || '' = lower(w) returning *",
		// Expressions and aliases in the select list, which the pair judges by [pair.checkListed].
		"select 1 from t1",
		"select v1 + 1, *, v1 as n from t1 where v1 > ?",
		"select v1 as n from t1 order by n limit 1",
		"select v1 || 'x' from t1",
		"select 6 / (v1 - v1) as n from t1 order by n",
		"select v1 + 1 as n from t1 where n > 0",
		// A select without FROM, which the pair judges by [pair.checkListed], or as any other
		// statement where SQLite gives `no tables specified` or `no such column`.
		"select 1",
		"select ? + 1 as n, lower(?), null",
		"select 'test' as value",
		"select 1 / (1 - 1)",
		"select *",
		"select v1",
		"select 1 where 1",
		"select 1 as n order by n limit 1",
		// Comparisons, tests for NULL, and EXISTS as values, and EXISTS as a condition.
		"select v1 = 1, v1 is null, v1 <> ? as n from t1",
		"select 1 = 1, null is not null, ? < 2",
		"select v1 > 'a' from t1",
		"select exists (select * from t1)",
		"select exists (select v1 + 1 from t1 where v1 > ?) as e, v1 from t1",
		"select exists (select * from nosuch)",
		`select exists (select "bar""X" from "foo BAR" where "bar""X" = 7), exists (select * from "T""2")`,
		"select * from t1 where exists (select * from t1 where v1 = ?)",
		"select * from t1 where v1 > 0 and exists (select * from t1 where v1 / (v1 - v1) = 1)",
		"update t1 set v1 = v1 + 1 where exists (select * from t1) returning *",
		"delete from t1 where exists (select * from t1 where v1 < 0) and v1 = (select v1 from t1 where v1 > 0)",
		"select not exists (select * from t1)",
		// strftime of 'now', which the instance and SQLite compute at the time at which both clocks
		// stand, and the forms of date and time that the statement pass refuses.
		"select strftime('%Y-%m-%dT%H:%M:%fZ')",
		"select strftime('%s %J %G-W%V-%u %j %U %W %w %e %k %l %I %p %P %R %T %F %%', 'NOW') as n, strftime('%q')",
		"select lower(strftime(?)) || hex(strftime('%f', 'now'))",
		"select * from t1 where v1 = (select v1 from t1 where strftime('%Y') > '2000')",
		"update t1 set v1 = v1 where strftime('%J') || '' <> 'x' returning *",
		"insert into t1 values (5) on conflict (v1) do update set v1 = 6 where strftime('%Y') > '1'",
		"delete from t1 where strftime('%s') < ''",
		"select strftime('%Y', '2026-12-03'), strftime('%Y', 'now', 'utc')",
		"select date('now'), current_timestamp from t1",
		"seleCt 0 from ts where 0=(seleCt k from ts where strftime('')=s)And strftime(k)=0",
		// Subqueries that the model of joins does not hold: their groups, their own refusal, and a blob.
		"select x.k from ts x join ts y on y.k = x.k where x.k = (select count(*) from ts group by k)",
		"select x.k from ts x join ts y on y.k = x.k where x.k = (select k from ts limit 1)",
		"select a.v1 from t1 a join t1 b on b.v1 = a.v1 where (select b from d3) is null",
		"select x.k from ts x join ts y on y.k = x.k where x.k = (select sum(k) + 9223372036854775807 from ts)",
		"select x.k from ts x join ts y on y.k = x.k where exists (select * from ts where 1 / (k - k) = 1)",
		"select x.k from ts x join ts y on y.k = x.k where x.k = (select k from ts order by k desc limit 1)",
		// DISTINCT, which the pair judges by [pair.checkDistinct].
		"select distinct v1 from t1 order by v1 desc limit 1",
		"select distinct v1 > 0 as n, null from t1",
		"select distinct v1 * 0.0 from t1 order by v1 * 0.0",
		"select distinct * from ts order by s limit 2",
		"select distinct lower(s), 6 / (k - 2) from ts",
		"select distinct s from ts order by k",
		"select distinct r, c, k from d1 order by c, r",
		"select distinct y.s, x.k is null from ts x left join ts y on y.k = x.k and y.k > 1 order by y.s limit 5",
		"select distinct x.s from ts x join ts y on y.k = 1 where exists (select distinct s from ts) order by x.s",
		"select k from ts where s = (select distinct s from ts order by s limit 1)",
		"select distinct b, c from d3",
		"select distinct v1, v1 from t1 where v1 in (1, ?) limit 1",
		"select distinct count(*) from t1",
		// count(distinct x), alone, beside others, over groups, over a join, in a subquery, and with an x
		// that fails or that is over the length limit.
		"select count(distinct v1) from t1",
		"select count(distinct s), count(s), count(distinct lower(s)) + 1, max(s) from ts where k > 0",
		"select s, count(distinct k) from ts group by s having count(distinct k) > 1 order by count(distinct k) desc, s",
		"select count(distinct r * 0.0), count(distinct c), count(distinct null) from d1",
		"select count(distinct 6 / (k - 2)) from ts",
		"select count(distinct y.s), count(distinct x.s) from ts x left join ts y on y.k = x.k and y.k > 1",
		"select k from ts where k = (select count(distinct s) from ts)",
		"delete from ts where k > (select count(distinct s) from ts)",
		"select count(distinct s || ?) from ts",
		"select sum(distinct k) from ts",
		"select count(distinct *) from ts",
		"select count(distinct s, nosuch), count(distinct s, k) from ts",
		"select count(distinct s, k) from ts",
		"select distinct v1 from t1 group by v1",
		// Window functions, over a table, a join, and groups, with orders that tie, terms that fail or that
		// are over the length limit, and names that no table has.
		"select v1, count(*) over () from t1",
		"select k, s, count(*) over () as n, row_number() over (partition by s order by k desc) from ts where k > 0 order by k limit 1",
		"select s, row_number() over (order by s || ?, k), row_number() over (order by s desc, k) as n from ts order by n",
		"select s, count(*), count(*) over () from ts group by s having count(*) > 0 order by s",
		"select x.k, y.s, row_number() over (partition by y.s order by x.k, y.k) from ts x left join ts y on y.k = x.k and y.k > 1",
		"select k, row_number() over (order by 6 / (k - 2), k) from ts",
		"select k, row_number() over (order by s) from ts",
		"select k, row_number() over (order by nosuch, k) from ts",
		"select k, row_number() over (order by k) as n from ts where n = 1",
		"select k, sum(k) over () from ts",
		"select *, row_number() over (order by s, k) as x from ts order by x limit 2",
		"select s as x, count(*) over () as n from ts group by x, n order by 1",
		"delete from t1 returning count(*) over ()",
		// Common table expressions and subqueries in FROM, which the pair judges by [pair.checkBody].
		"with x as (select k, s from ts where k > 1) select s from x order by k desc limit 1",
		"with x(a, b) as (select k, s from ts), y as (select b from x where a = 2) select * from y",
		"with ts as (select v1 as k from t1), y as (select k from ts) select k + 1 from y where k = ?",
		"select x.n + 1 from (select count(*) as n, s from ts group by s order by s limit 2) as x where n > 0",
		"select count(*), max(k) from (select distinct k, 6 / (k - 2) as n from ts) where n < 0",
		"select k from (select k, 6 / (k - 2) as n from ts) as x",
		"select k from (select k from ts order by k desc limit 2) as x where k in (1, 2) limit 1",
		"select s from (select x.k, y.s from ts x left join ts y on y.k = x.k and y.k > 1) as z where s is null",
		"with x as (select 1 as n, ? as m) select n + m from x where exists (select * from ts)",
		"with x as (select k from ts order by k) select 1 from t1",
		"with x as (select k from y), y as (select k from ts) select k from x",
		"with x as (select t.*, row_number() over (partition by s order by k desc) as rn from ts as t) select k, s from x where rn = 1 order by k limit 3",
		// Of a body whose columns fail for a row where nothing around them reads them.
		"with x as (select k, s, abs(k - 9223372036854775807 - 2) as a from ts) select coalesce(k, a), min(k), count(*) over () from x group by 1",
		"with x as (select k, abs(k - 9223372036854775807 - 2) as a from ts) select coalesce(k, a), count(*) over () from x order by k desc limit 1",
		"with x as (select k, abs(k - 9223372036854775807 - 2) as a from ts) select k, row_number() over (partition by coalesce(k, a) order by k) as n from x order by n, k",
		"select k, count(*) over () from (select k, 6 / (k - 2) as a, abs(k) as b from ts) order by a, k",
		"select case when k > 2 then 0 else a end, row_number() over (order by k) from (select k, 6 / (k - 2) as a from ts) where k <> 2",
		"select min(randomblob(a)) = min(randomblob(b)) from (select k as a, k as b from ts)",
		"select min(randomblob(a)), max(randomblob(b)) from (select k as a, k + 1 as b from ts)",
		"select k, n from (select k, s, count(*) over () as n from ts where k < ?) where s is not null order by k desc limit 1",
		"select s, c, row_number() over (order by c desc, s) as n from (select s, count(*) as c from ts group by s) as x order by n",
		"select s, row_number() over (order by s) from (select s, 6 / (k - 2) as d from ts order by k limit 3) as x",
		"with x as (select k from x) select k from x",
		"with x as (select k from ts), X as (select 1) select * from x",
		"with x(a) as (select k, s from ts) select a from x",
		"with x as (select nosuch from ts) select k from nosuch",
		"with recursive x as (select 1 as n union all select n + 1 from x where n < 3) select n from x",
		"select k from (select k from ts union select v1 from t1)",
		"select hex(n) from (select randomblob(4) as n from ts) as x",
		"with x as (select k from ts) delete from ts where k in (select k from x)",
		// Compounds, which the pair judges by [pair.checkBody] too.
		"select k, s from ts union all select v1, null from t1",
		"select k from ts union select v1 from t1 order by 1 desc limit 2",
		"select k as n, s from ts where k > 1 union all select v1 + 1, lower(?) from t1 order by n, 2 limit 3",
		"select s from ts union select s from ts where k in (select v1 from t1) union all select null",
		"select k from ts union all select 6 / (k - 2) from ts",
		"select k from ts union select 6 / (k - 2) from ts",
		"select n, count(*) from (select k as n from ts union all select v1 from t1) group by n having count(*) > 0 order by n limit 2",
		"with x as (select k from ts), y as (select k from x union select k + 1 from x) select k from y where k > ? union all select max(k) from y",
		"select x.k, y.s from ts x left join ts y on y.k = x.k union select v1, null from t1 order by k, y.s",
		"select k, s from ts union select k from ts",
		"select k from ts union select nosuch from t1",
		"select k from ts union all select v1 from t1 order by 2",
		"select k from ts union all select r from d1",
		"select s, k as n from ts union all select null, v1 from t1 order by ts.k, 1",
		"select n from (select case when k = 1 then 1 else 2.5 end as n from ts union all select v1 from t1)",
		"select k from ts intersect select v1 from t1",
		"select k from ts except select v1 from t1",
		"select k from ts order by k union select v1 from t1",
		"select k from ts union all values (1)",
		"select k from ts where k = (select k from ts union select 1)",
		"select k from ts where exists (select k from ts union all select v1 from t1)",
		"with recursive x(n) as (select 1 union select n + 1 from x where n < 3) select n from x limit 2",
		"select 0.0 union select -0.0 order by 1",
		// Rows whose order decides a sum, an overflow, a zero, a number, or an error, which the pair runs in each
		// direction by [pair.determined].
		"select sum(r), avg(r) from (select k, r from fw where g = 1 union select k, r from fw)",
		"select sum(i) from (select distinct k, i from fw) where k > ?",
		"select g, sum(i), max(h * -0.0) from (select k, g, i, h from fw union all select k, g, i, h from fw where g = 2) group by g having sum(i) > 0 order by g",
		"select g, sum(r) from (select distinct k, g, r from fw) group by g order by sum(r) desc, g limit 1",
		"select h * -0.0 as z from fw where g = 1 union select h * 0.0 from fw order by z",
		"select distinct z from (select distinct k, h * -0.0 as z from fw)",
		"select z, row_number() over (order by z) as n from (select h * -0.0 as z from fw union all select h * 0.0 from fw)",
		// The number of equal rows of a body tells them apart, and an order without it can tie.
		"select k, n, row_number() over (order by k, g) as m from (select x.k, y.k as g, row_number() over (order by x.k, y.k) as n from fw as x join (select k from fw union all select k from fw) as y on y.k = x.k) as j",
		"select k, n, row_number() over (order by k, g, n) as m from (select x.k, y.k as g, row_number() over (order by x.k, y.k) as n from fw as x join (select k from fw union all select k from fw) as y on y.k = x.k) as j",
		"select n from (select x.k, y.k as g, row_number() over (order by x.k, y.k) as n from fw as x join (select k from fw union all select k from fw) as y on y.k = x.k) as j order by k, g limit 1",
		"select k, 6 / (h - 1) as n from (select distinct k, h from fw) order by h desc, k limit 1",
		"select k, (select sum(y.r) from fw y where y.g = x.g) as n from fw x order by k",
		"select sum(b.r), min(b.h * -0.0) from fw a left join fw b on b.g = a.g",
		"select ?1 union all select ?1",
		"select a.k from ts a join (select k from ts) b on b.k = a.k",
		// Names with the table or the alias of a select of one table.
		"select x.k from ts x where x.k = (select k from ts)",
		"select x.k from ts x where x.s = (select k from ts)",
		"select x.k + 1 from ts x where x.k = 'a'",
		"select k from ts x where zz.k + 1 = 1",
		// A column that ORDER BY or GROUP BY names with its table and without.
		"select k from ts order by k, ts.k limit 1",
		"select count(*) from ts where k + 1 > 0 group by k + 1, ts.k + 1",
		// An element of IN that fails after an equal one.
		"select x.k from ts x left join ts y on y.k = x.k where y.k in (y.k, 1 / (y.k - y.k))",
		"select x.k, y.k not in (y.k, 1 / (y.k - y.k)) from ts x join ts y on y.k = x.k",
		// Names and positions of ORDER BY and GROUP BY, and wrong names in several clauses.
		"select s as k, k as s from ts order by k desc, 2",
		"select lower(s), count(*) from ts group by 1 order by 2 desc, 1 limit 1",
		"select *, k + 1 as n, 0 - k as s from ts order by s, 3, 1",
		"select count(*) as s, s as k from ts group by s order by s, k",
		"select * from ts order by 0, 9",
		"select lower(s) as n, max(k) from ts group by n, 9 having n > 1 order by 1 + 0",
		"select count(*) as n from ts group by n order by 70000",
		"select x.k, y.s as k from ts x left join ts y on y.k = x.k order by k, 1",
		"select * from ts x join ts y on y.k = x.k order by 4 desc, 1",
		"select x.k from ts x join ts y on nope is null and y.k = x.k where s is null and (gone is null and k = 1)",
		"select k from ts where k = (select max(k) as s from ts group by s order by 1 desc limit 1)",
		"select k as x from ts where k = (select * from t1 order by 1 limit 1)",
		"select 0 from ts where k = (select * from t1 order by 1)",
		"delete from ts where k = (select sum(k) as n from ts where min(k) > 1 group by n + 1)",
		"select x.s as n, count(*) from ts x join ts y on y.k = x.k group by n, 1 order by n",
		"select k * 0.0, k * 0.0 as n, max(k), count(*) as c from ts group by 1 order by c, n",
		"select exists (select * from ts order by k, 1) as e, max(k) from ts group by (k + 1), 9, e",
		"select k from ts where k = (select max(k) as n from ts group by n, max(n)) and gone = 1",
		// One column with its table and without, which GROUP BY takes for one term.
		"select ts.s, s || 'x', count(*) from ts group by s having ts.s > '' order by ts.s",
		"select x.k, v1 + 1, t1.v1 + 1, max(s) from ts as x join t1 on v1 = x.k group by t1.v1 + 1, k having k > 0 order by x.k",
		"select ts.k + 1 as n, k from ts group by k, n order by 2, k + 1 desc",
		"select s, count(*) from ts group by s, ts.s",
		"select distinct x.k + 1 from ts as x join t1 on v1 = x.k order by k + 1",
		"select distinct lower(s) from ts order by lower(t1.s) limit 1",
		// A whole real in RETURNING, and a LIKE without a column.
		"insert into d1 (k, r) values (5, 3.0) returning coalesce(r, 0.5), r",
		"update d1 set r = 2.0 returning case when k > 0 then r + 0.0 end, r",
		"delete from d1 returning iif(k > 0, r, 0.5)",
		"delete from ts where k = 9 returning 'a' like 'a' escape 'ab'",
		// Common table expressions and subqueries in FROM as tables of a join, which the pair compares with
		// SQLite by [pair.checkBody].
		"with x as (select s, count(*) as n from ts group by s) select ts.k, x.n from ts join x on x.s = ts.s order by ts.k, x.s",
		"with x as (select k, s, row_number() over (partition by s order by k desc) as rn from ts) select t1.v1, x.k from t1 left join x on x.k = t1.v1 and x.rn = 1 order by t1.v1, x.k desc",
		"with x as (select k, s from ts where k > 1) select x.s, y.k from x left join x as y on y.k = x.k where x.k < ? order by x.k, y.k limit 2",
		"with x as (select max(k) as m from ts) select x.m, ts.k from ts join x on 1 = 1 where ts.k = x.m",
		"with x as (select k, 6 / (k - 2) as n from ts) select t1.v1, x.k from t1 left join x on x.k = t1.v1 and x.n > 0",
		"with x as (select k from ts order by k desc limit 2) select x.k, y.k from x join x as y on y.k = x.k + 1",
		"select a.k, b.v1 from (select k from ts union select v1 from t1) as a join t1 as b on b.v1 = a.k order by a.k",
		"select a.s, b.n from ts as a join (select s, count(*) as n from ts group by s having count(*) > 0) as b on b.s = a.s and b.n in (1, 2)",
		"select count(*), max(b.k) from t1 cross join (select distinct k, s from ts) as b on b.k = t1.v1",
		"select a.k from ts as a left join (select k from ts where s is null) as b on b.k = a.k where b.k is null order by a.k",
		"with x as (select v1 as k from t1), ts as (select k from x union all select k + 1 from x) select x.k, ts.k from x join ts on ts.k = x.k",
		"select a.k from ts as a join (select 1 as n, ? as m) as b on b.n = a.k and b.m > 0",
		"select a.k, b.n from ts as a join (select k, count(*) over () as n from ts) as b on b.n > a.k",
		"with x as (select s, count(*) as n from ts group by s) select ts.k, x.n from ts join x on x.s = ts.s order by ts.k limit 1",
		"with x as (select k from ts) select x.k from x join t1 using (k)",
		"with x as (select k from ts) select k from x join x as y on y.k = x.k",
		"select * from ts as a join (select * from ts where 6 / (k - 2) > 0) as b on b.k = a.k",
		"with x as (select k from ts where s = 'a') delete from t1 where v1 in (select x.k from x join ts on ts.k = x.k)",
		"select a.k from ts as a join (select ts.k from ts where ts.k = a.k) as b on b.k = a.k",
		"select distinct b.s from t1 join (select s, max(k) as m from ts group by s) as b on b.m = t1.v1 order by b.s",
	} {
		// The models of joins, of DISTINCT, and of compounds judge rows, which Query alone gives.
		add(src, i%2 == 1 && !strings.Contains(src, " join ") && !strings.Contains(src, "distinct") && !strings.Contains(src, " union "))
	}
	// Expressions in RETURNING, which the pair judges by [pair.checkReturning].
	for i, src := range []string{
		"insert into ts (k, s) values (7, 'A'), (8, null) returning k + 1 as n, lower(s) || '!', s is null, *",
		"insert into ts (k, s) values (1, 'b'), (9, 'c') on conflict (k) do update set s = s || excluded.s returning s || k, ts.s",
		"insert into ts (k, s) values (1, 'b'), (9, 'c') on conflict (k) do nothing returning hex(s), k in (1, ?)",
		"insert into d1 (k) values (77) returning k * 2, r / 2.0, hex(randomblob(k)), current_timestamp = datetime()",
		"update ts set k = k + 10, s = 'x' where k > 0 returning k - 10, -k, s = 'x', ?",
		"update ts set s = 'x' where k = (select max(k) from ts) or s is null returning 6 / (k - 2)",
		"update t1 set v1 = v1 + 1 returning 9223372036854775806 + v1, 1 / (1 - 1)",
		"delete from ts where exists (select * from t1) returning s || s, k not in (k, null)",
		"delete from ts returning randomblob(k - 2)",
		"delete from ts returning k, max(k) + 1, nosuch",
		"delete from ts returning ts.*, (select max(k) from ts)",
		`delete from "foo BAR" returning "bar""X" + 1 as "a b", "bar""X" || 'x'`,
	} {
		add(src, i%4 == 3)
	}
	// Defaults that are expressions: a create table with one, with one that is not constant, and with
	// one that s4ql refuses, and inserts and upserts that leave out, give, and give NULL to the columns
	// of the tables d1 and d2 of the set-up, which the pair judges by [pair.checkDefault].
	for i, src := range []string{
		"create table d (k int primary key, v text default ('a' || lower(hex(x'00FF'))), w int default (-(1 + 2) * 3)) strict, without rowid",
		"create table d (k text primary key default (lower('K')), v real not null default (1.5 * 2)) strict, without rowid",
		"create table d (k int primary key, v int default (k)) strict, without rowid",
		"create table d (k int primary key, v int default (?)) strict, without rowid",
		"create table d (k int primary key, K int, v int default (nosuch + 1)) strict, without rowid",
		"create table if not exists t1 (v1 int primary key default (v1 + ?)) strict, without rowid",
		"create table t1 (v1 int primary key default (exists (select * from t1))) strict, without rowid",
		"create table d (k int primary key, v int default (1 + 2.0)) strict, without rowid",
		"create table d (k int primary key, v text default (strftime('%Y-%m-%dT%H:%M:%fZ'))) strict, without rowid",
		"create table d (k text primary key default ('m_' || lower(hex(randomblob(16))))) strict, without rowid",
		"create table d (k int primary key, v int default (1 = 1)) strict, without rowid",
		"insert into d1 (k) values (2)",
		"insert into d1 (k) values (1)",
		"insert into d1 (k, s, n) values (2, null, ?) returning *",
		"insert into d1 (k, n) values (2, null)",
		"insert into d1 (c) values ('c')",
		"insert into d1 (k, c) values (2, 3)",
		"insert into d1 (k) values (1) on conflict (k) do update set c = excluded.s || excluded.n returning *",
		"insert into d1 (k) values (1) on conflict (k) do update set n = n + excluded.n, s = lower(excluded.s) where excluded.r > 0.25",
		"insert into d1 (k, r) values (2, ?) on conflict (k) do nothing returning s, n, r",
		"insert into d2 (k) values (1)",
		"insert into d2 (k, o) values (1, 2)",
		"insert into d2 (k, o, z) values (1, 2, ?) returning *",
		"insert into d2 (k, z) values (1, null)",
		"insert into d2 (k, c) values (1, 2)",
		"insert into d2 (k, o) values (1, 'x')",
		"insert into d2 (k, z) values (1, 2) on conflict (k) do nothing",
		"insert into d2 (k, o) values (1, 2) on conflict (k) do update set c = 1 / (k - k)",
		"insert into d2 (k, o) values (1, 2) on conflict (k) do update set o = 1 / (2 - 2)",
		"insert into d2 (k, o, z) values (1, 2, 3) on conflict (k) do update set o = 1 / (2 - 2)",
		"insert into d1 (k, c) values (2, 3) on conflict (k) do update set n = 'x'",
		"insert into d1 (k, c) values (2, 3) on conflict (k) do update set n = 1 where c = 5",
		"insert into d1 (k, n, c) values (2, null, 3) on conflict (k) do update set n = 'x'",
		"insert into d2 (k, c) values (2, 3) on conflict (k) do update set o = 'x'",
		"create table t (k int primary key, v int default (9223372036854775807 + 1 -- c\n), s text default ('a' || 'b' /* c */ -- d\n)) strict, without rowid",
		"create table if not exists d1 (k int primary key, v text default (?)) strict, without rowid",
		"insert into d1 (k) values (1) on conflict (k) do update set s = strftime('%f') || excluded.s where excluded.s <> strftime('%f') returning s",
		"insert into d2 (k) values (1) on conflict (k) do update set c = strftime('%Y')",
		// Defaults that call strftime and randomblob, which the clock that moves within a statement
		// and the stream of fixed bytes judge exactly.
		"insert into d3 (k) values (2) returning *",
		"insert into d3 (k, c) values (2, null)",
		"insert into d3 (k, n) values (2, 'x') returning n, f",
		"insert into d3 (k) values (1) on conflict (k) do update set c = excluded.c || strftime('%f'), b = excluded.b, n = excluded.f returning *",
		"insert into d3 (k, id) values (1, 'x') on conflict (k) do nothing returning id",
		// Inserts of several rows, which [pair.checkWalk] compares with the inserts of their rows.
		"insert into t1 values (2), (3), (?) returning *",
		"insert into t1 values (2), (1), (2)",
		"insert into t1 values (2), (null), (1), ('a')",
		"insert into t1 values (2), (3, 4), (5)",
		"insert into t1 values (2), (2), (3) on conflict (v1) do nothing returning v1",
		"insert into t1 values (5), (5) on conflict (v1) do update set v1 = excluded.v1 + 1 returning *",
		"insert into t1 values (2), (0) on conflict (v1) do update set v1 = 6 / (excluded.v1 - excluded.v1)",
		"insert into d1 (k, c) values (2, 'a'), (1, ?), (2, 'b') on conflict (k) do update set c = excluded.c || c, n = n + 1 where excluded.k > ? returning *",
		"insert into d2 (k, o) values (1, 2), (2, 3)",
		"insert into d3 (k) values (2), (3), (4) returning *",
		"insert into d3 (k, n) values (2, 'x'), (1, null), (3, 4)",
		// Expressions in VALUES, which the pair judges by [stmttest.ValuesPlan].
		"insert into t1 values (? + 1) returning v1",
		"insert into t1 values (1 + 1), (2 * 3), (6 / 2), (-(2 * 3))",
		"insert into t1 values (2), (1 / ?), (3)",
		"insert into t1 values (v1 + 1)",
		"insert into t1 values (2), (excluded.v1)",
		"insert into t1 values (1 + 1), (2, 3)",
		"insert into t1 values ('a' || 'b')",
		"insert into t1 values ((select max(v1) from t1))",
		"insert into ts (k, s) values (5, lower(hex(randomblob(4)))), (6, lower(hex(randomblob(4)))) returning s",
		"insert into ts (k, s) values (5, current_timestamp), (unixepoch(), datetime('now') || ?)",
		"insert into ts (k, s) values (? * 1, 'x' || ?), (2 - 1, lower('Y')) on conflict (k) do update set s = excluded.s || s where excluded.k > 0 returning *",
		"insert into ts (k, s) values (9223372036854775807 + ?, 'a'), (3, null || ?) on conflict (k) do nothing",
		"insert into d1 (k, s, n) values (2 + 1, strftime('%Q'), ? + 1) returning *",
		"insert into d2 (k, o) values (1 + 1, 2 * 2)",
		"insert into d3 (k, b, c) values (4, randomblob(? - 1), strftime('%f')), (5 * 1, x'01', strftime('%f')) returning *",
		"insert or ignore into t1 values (1), (2)",
		"insert or replace into t1 values (1), (2)",
		"insert into t1 select v1 + 5 from t1",
		"insert into d1 default values",
		"values (1), (2)",
		"create table d (k int primary key, v text not null default (strftime('%Q'))) strict, without rowid",
		"create table d (k int primary key, v blob default (randomblob(1 - 2)), w text default (hex(randomblob(9223372036854775807 + 1)))) strict, without rowid",
		"create table d (k int primary key, v text default (strftime('%Y', 'now', 'localtime'))) strict, without rowid",
		"create table d (k int primary key, v blob default (randomblob(1.5))) strict, without rowid",
	} {
		add(src, i%2 == 0)
	}
	// CASE and the functions that give one of their arguments, in each place, with an operand that fails and
	// that no choice takes, and with values of several types.
	for i, src := range []string{
		"select k, coalesce(s, 'none'), ifnull(k, 0), nullif(k, 1), iif(k > 1, s, 'one'), if(k = 1, 'one') from ts",
		"select case when k = 1 then 'one' when k > 1 then s else 'less' end, case k when 1 then 'one' when null then 'none' end from ts",
		"select coalesce(k, 1 / (1 - 1)), iif(k = 0, 1 / k, 0), case when k > 0 then 1 else 1 / (k - k) end from ts",
		"select k from ts where coalesce(s, '') = '' and case k when 2 then 1 end is null",
		"select k from ts where case when k > 1 and s = 'a' then 0 else 1 end = 1 order by k",
		"select sum(case when k > 1 then 1 else 0 end), max(coalesce(s, 'none')), count(nullif(k, 1)), avg(iif(k > 1, 1, 0.5)) from ts",
		"select case when k > 1 then 'more' end as c, count(*) from ts group by case when k > 1 then 'more' end having coalesce(max(k), 0) > 0 order by c",
		"select case when k > 1 then k else 0.5 end as c from ts order by c",
		"select x.k, coalesce(y.s, 'none') from ts as x left join ts as y on y.k = x.k and case when y.k > 1 then 1 else 0 end = 1",
		"select x.k from ts as x left join ts as y on y.k = coalesce(x.k, 0)",
		"update ts set s = case when k = 1 then nullif(s, s) else coalesce(s, 'none') end where ifnull(s, 'none') <> 'x' returning *",
		"delete from ts where nullif(k, 1) > 0 returning k, iif(k > 2, 'more', 'less')",
		"insert into ts (k, s) values (1, 'x') on conflict (k) do update set s = coalesce(nullif(excluded.s, s), 'same') where iif(k > 0, 1, 0) = 1 returning s",
		"create table d (k int primary key, v text default (case when 1 < 2 then coalesce(null, 'a') else 'b' end), w int default (iif(1 = 2, 1 / (1 - 1), nullif(3, 4)))) strict, without rowid",
		"create table d (k int primary key, v int default (coalesce(1, 'a'))) strict, without rowid",
		"select case when k = 1 or k = 2 then 1 end from ts",
		"select coalesce(k), ifnull(k), nullif(k, 1, 2), iif(k) from ts",
	} {
		add(src, i%2 == 1 && !strings.Contains(src, " join "))
	}
	// The functions that compute a value from their arguments, CAST, and min and max of several arguments,
	// in each place, with traps of texts and numbers, errors, and refused forms.
	for i, src := range []string{
		"select k, length(s), octet_length(s), upper(s), substr(s, -2, 1), substring(s, 0, 3), replace(s, '.', ''), instr(s, '6'), unicode(s) from ts",
		"select trim(' é ') || '|', ltrim('xéx', 'x'), rtrim('xéx', 'éx'), trim(x'41'), trim('a', '') from ts",
		"select length('é😀'), length(x'c3a9'), instr('aéb', 'b'), instr(x'61c3a962', x'62'), substr(x'0102', -1), upper('é') from ts",
		"select cast(s as integer), cast(s as real), cast(s as blob), cast(cast(s as blob) as text), cast(k as text), typeof(cast(k as real)) from ts",
		"select cast('0x1F' as int), cast(' -12.9e1x' as integer), cast('9223372036854775808' as int), cast(-1e30 as int), cast(1e15 as text), cast(0.1 as text)",
		"select cast(x'ff' as text), k from ts",
		"select cast('1e999' as real)",
		"select char(65, 8364, 1114112, -1), char(k + 55294) from ts",
		"select abs(k), abs(-1.5), round(2.5), round(k), round(-0.5), round(1.005, 2), round(1e300, 3), round(12.3, -1) from ts",
		"select k, abs(-9223372036854775807 - k) from ts order by k",
		"update ts set k = abs(-9223372036854775807 - k)",
		"select min(k, 2), max(k, 2, null), min(s, 'a'), max(length(s), k) from ts",
		"select k from ts where length(s) > 2 and cast(s as real) = 56.789 order by k",
		"select sum(length(s)), max(upper(s)), count(cast(s as int)), min(max(k, 2)) from ts",
		"select length(s) as n, count(*) from ts group by length(s) having max(k, 1) > 0 order by n",
		"select length(s) as n, count(*) from ts group by length(s) having abs(length(s)) > 0 order by n",
		"select x.k, y.k from ts as x left join ts as y on y.k = x.k and substr(y.s, 1, 1) = '5'",
		"update ts set s = replace(s, '%', 'pct') || cast(k as text) where typeof(s) = 'text' returning s, k",
		"insert into ts (k, s) values (1, 'x') on conflict (k) do update set s = upper(excluded.s) || substr(ts.s, 1, 2) returning s",
		"create table d (k int primary key, a text default (upper(substr('abc', 2)) || cast(1.5 as text)), b int default (cast('12x' as integer)), c real default (round(2.345, 2)), e blob default (cast('a' as blob))) strict, without rowid",
		"create table d (k int primary key, v int default (abs(-9223372036854775807 - 1))) strict, without rowid",
		"create table d (k int primary key, v text default (quote('a'))) strict, without rowid",
		"select length(1), upper(x'41'), substr('a', 1.5), abs('1'), max(1, 'a'), instr('a', x'61')",
		"select cast(k as numeric), cast(k as varchar(10)), quote(k) from ts",
	} {
		add(src, i%2 == 1 && !strings.Contains(src, " join "))
	}
	// Two calls of strftime in one statement, of which the second would read a later time than the
	// first if it read the clock again, as the clock of the instance moves within a statement; each
	// through Query, which gives its rows, and through Exec.
	for _, src := range []string{
		"select strftime('%f'), k from ts where strftime('%f') || '' <= s",
		"select k, strftime('%f') from ts where strftime(s) || '' = strftime('%f')",
		"select k from ts where k <= (select k from ts where strftime('%f') = s) and strftime(s) = s",
		"select strftime(s), exists (select k from ts where s = strftime('%f')) from ts",
		"update ts set s = strftime('%f') where s = strftime('%f') returning *",
		"update ts set s = strftime('%Y-%m-%dT%H:%M:%fZ') where s <= strftime('%Y-%m-%dT%H:%M:%fZ') returning *",
		"insert into ts (k, s) values (1, 'x') on conflict (k) do update set s = strftime('%f') || excluded.s where s = strftime('%f') returning s",
		"insert into ts (k, s) values (2, 'x') on conflict (k) do update set s = strftime(s) || strftime('%f')",
		"delete from ts where s = strftime('%f') and k = (select k from ts where s = strftime('%f')) returning *",
	} {
		add(src, false)
		add(src, true)
	}
	// randomblob, whose bytes the instance and SQLite take from one stream, [fixedrandom.Fill], so that
	// a blob of a length is the same in both however often each draws; and lengths of NULL and below
	// 1, which s4ql fails with an evaluation error where SQLite gives one byte.
	for _, src := range []string{
		"select randomblob(16), 'm_' || lower(hex(randomblob(?)))",
		"select k, hex(randomblob(k + 1)) from ts where s <> lower(hex(randomblob(k)))",
		"select hex(randomblob(v1)) from t1",
		"select hex(randomblob(?)) as a, k from ts order by a desc",
		"update ts set s = lower(hex(randomblob(k))) where k = 1 returning *",
		"update ts set s = hex(randomblob(k - 1)) where s = hex(randomblob(2))",
		"select k from ts where s = lower(hex(randomblob(k))) and k = (select k from ts where s <> hex(randomblob(4)) order by k limit 1)",
		"insert into ts (k, s) values (1, 'x') on conflict (k) do update set s = hex(randomblob(k + ?)) where s <> hex(randomblob(excluded.k)) returning s",
		"delete from ts where s = lower(hex(randomblob(k))) returning k",
		"select exists (select k from ts where s = hex(randomblob(k + 2))), k from ts",
	} {
		add(src, false)
		add(src, true)
	}
	// IN and NOT IN of a list, which the pair judges as any other statement: s4ql gives SQLite's
	// answer, or an error where an element fails or is of another type, or the form is refused.
	for _, src := range []string{
		"select * from t1 where v1 in (?, ?)",
		"select * from t1 where v1 in (1, null)",
		"select * from t1 where v1 not in (1, 2) and v1 < 0",
		"select * from t1 where v1 not in (2, null)",
		"select * from t1 where v1 > 0 and v1 in (1, 1 / (v1 - 1))",
		"select k from ts where s < '5' and k in (3, 1 / (k - 1))",
		`select * from "T""2" where v in (1, 9223372036854775807 + 1)`,
		"select k from ts where k in (2) order by k limit 1",
		"select k from ts where s || null in (null, 'x')",
		"select k, s in ('%f', lower(s)), k not in (?) from ts order by k",
		"select 1 in (1, 2), null not in (1)",
		"select k in (1, 2.5), s from ts",
		"select k in (1, k / 0) from ts",
		"select k, k + 1 from ts where k in (2, 1 / (k - 1))",
		"select v1 + 0 from t1 where v1 > 0 and v1 in (1, 1 / (v1 - 1))",
		"select v1 + 0 from t1 where v1 in (1, 9223372036854775807 + 1)",
		"select * from t1 where v1 in (v1 + 1, 'a')",
		"select * from t1 where exists (select * from ts where k in (1, k / 0))",
		"insert into ts (k, s) values (1, 'x') on conflict (k) do update set s = 'y' where k in (1, k / (k - 1))",
		"update ts set s = s || 'x' where k in (2, 1, 2) returning *",
		"update t1 set v1 = v1 + 1 where v1 in (1, v1 / 0)",
		"delete from ts where s not in (hex(randomblob(k)), ?) returning k",
		"insert into ts (k, s) values (1, 'x') on conflict (k) do update set s = 'y' where excluded.s in (s, 'x') returning s",
		"select * from t1 where v1 = (select v1 from t1 where v1 in (1)) and exists (select * from ts where k not in (3))",
		"select * from t1 where v1 in ()",
		"select * from t1 where v1 in (select v1 from t1)",
		"select * from t1 where v1 in ('1')",
		"select * from t1 where v1 in (1) = 1",
		"select * from t1 where ? in (v1)",
		// Comparisons between values, which the pair judges by [pair.checkValues].
		"select * from t1 where 1 = 1",
		"select v1 + 1 as n from t1 where (select max(v1) from t1) is null order by n",
		"select v1 from t1 where 1 = 0 and v1 / (v1 - v1) = 1",
		"select * from t1 where (select count(*) from t1) > 1 and v1 >= 0",
		"select k from ts where (select s from ts where k = 1) in (s, 'x') order by k desc",
		"select k from ts where hex(randomblob(2)) <> '' and strftime('%Y') > '2000'",
		"select k from ts where k = (select k from ts where 2 > 1 order by k limit 1)",
		"select count(*) from t1 where null = 1",
		"select exists (select v1 from t1) from t1 where randomblob(1000000001) = x'' and (select count(*) from t1) = 0",
		"select v1 as a from t1 where 1 = 1 and a = 1",
		"update t1 set v1 = v1 + 1 where (select max(v1) from t1) is not null returning *",
		"update ts set s = 'z' where 1 > 2",
		"delete from ts where 9223372036854775807 + 1 > 0",
		"delete from ts where 1 = '1' or 1 = 1",
		"delete from ts where 1.5 = 1",
		"insert into ts (k, s) values (1, 'x') on conflict (k) do update set s = 'y' where 1 = 1 returning s",
	} {
		add(src, false)
		add(src, true)
	}
	// The current time of a statement, at every place and of every type, and its refusals.
	for _, src := range []string{
		"select current_timestamp, current_date || ' ' || current_time, datetime('now') = current_timestamp, unixepoch() * 1000, julianday('NOW') - 2440587.5",
		"select \"DATE\" ( ), [time]('now'), Current_Time, -unixepoch(), hex(date()) from t1",
		"select k, sec - unixepoch(), jd - julianday() as n from d4 where at <= current_timestamp order by n, k limit 1",
		"select count(*), max(datetime()), sum(unixepoch() - sec), day from d4 group by day having max(sec) <= unixepoch()",
		"select k from d4 where day in (current_date, date() || 'x') and exists (select k from d4 where hms = current_time)",
		"select a.k, current_timestamp from d4 a left join d4 b on b.k = a.k and b.at = current_timestamp where a.sec = unixepoch()",
		"select k from d4 where sec = (select max(unixepoch()) from d4) and unixepoch() - sec = (select min(unixepoch() - sec) from d4)",
		"insert into d4 (k) values (2) returning *",
		"insert into d4 (k) values (1) on conflict (k) do update set at = excluded.at || time(), sec = unixepoch() - 1, jd = julianday() / 2 where excluded.sec = unixepoch() returning *",
		"update d4 set at = datetime(), day = current_timestamp, hms = hex(current_time), sec = unixepoch() / 60, jd = julianday() where at <= datetime('now') returning at, sec",
		"delete from d4 where jd <= julianday() and day = date() returning k",
		"create table d (k int primary key, at text default current_timestamp, n int default (-unixepoch()), r real default (julianday() - 0.5)) strict, without rowid",
		"create table d (k int primary key, at int default current_date) strict, without rowid",
		"create table d (k text primary key default current_date(), v text) strict, without rowid",
		"insert into d4 (k, at) values (2, current_timestamp)",
		"delete from d4 where k = 1 returning current_date",
		"select date('now', '+1 day'), unixepoch(at), time('12:00') from d4",
		"select k from d4 where at <= (select current_timestamp)",
		"select unixepoch() || 'x', current_date + 1, julianday() = 'x' from d4",
	} {
		add(src, false)
		add(src, true)
	}
	// Correlated subqueries, at every place, and their refusals.
	for _, src := range []string{
		"select k from ts where exists (select 1 from t1 where t1.v1 = ts.k)",
		"select k, s from ts as x where not exists (select 1 from ts as y where y.k > x.k and y.s <> x.s) order by k desc",
		"select k, (select count(*) from t1 where v1 >= ts.k) as n, exists (select 1 from m2 where m2.a = k) from ts order by n, k",
		"select a, b, (select x.b from m2 as x where x.a = m2.a and x.v is not null order by x.v desc, x.b limit 1) from m2",
		"select k from ts where k = (select v from m2 where m2.a = ts.k)",
		"select v1 from t1 where v1 in (select a from m2 where m2.v = t1.v1) or v1 not in (select v from m2 where a > t1.v1)",
		"select x.k, y.k from ts as x left join ts as y on y.k = x.k and exists (select 1 from t1 where v1 = y.k) where (select max(v) from m2 where a = x.k) = 3",
		"select k from ts where 0 < (select max(1 / (a - ts.k)) from m2)",
		"with x as (select k, s from ts) select k, (select min(b) from m2 where a = x.k) from x where not exists (select 1 from t1 where v1 = x.k)",
		"update ts set s = (select max(b) from m2 where m2.a = ts.k) where exists (select 1 from m2 where m2.a = ts.k) returning *",
		"update m2 set v = (select count(*) from m2 as x where x.a = m2.a)",
		"delete from ts where not exists (select 1 from t1 where t1.v1 = ts.k) returning k",
		"select s, (select count(*) from t1 where v1 = max(ts.k)) from ts group by s",
		"select k as n from ts where exists (select 1 from t1 where v1 = n)",
		"select k, (select ts.s from t1 where v1 = 1) from ts",
		"insert into fc (a, b, c) select 9, 9, s from ts where true on conflict (a, b) do nothing returning c",
		"insert into fc (a, b, p) select 8, k, k from ts where k = 1 returning b",
		"insert into fp (k, up) select k + 7, 99 from ts where k = 2",
	} {
		add(src, false)
		add(src, true)
	}
	// The forms of a schema that a snapshot holds, which [FuzzSQL_core] writes after each text.
	for _, src := range []string{
		"create table d (a text default ('x' || 'y'), b int unique, c real default 0.5, e blob, k integer, unique (e, c), primary key (k, a), unique (c, b)) strict, without rowid",
		"create table d (k int primary key, up int references d (k) on delete set null, v int, foreign key (v) references fp (u) on delete cascade) strict, without rowid",
		"alter table ts add column x text not null default 'it''s'; create index b1 on ts (x desc, k); create unique index a1 on ts (k, x); insert into ts (k) values (77)",
		"alter table m2 add column x real default 1e300; alter table m2 add column y blob default x''; delete from m2 where a = 1",
		"drop index if exists u2k; create unique index u2k on u2 (e, k); drop table fc",
	} {
		add(src, false)
		add(src, true)
	}
	// Numbered and named parameters, and mixes of them, which have no arguments here.
	for _, src := range []string{
		"select k from ts where k = ?1 or k = ?1 + 1",
		"insert into t1 (v1) values (?3), (?1)",
		"update ts set s = :s where k = :k and s <> :s returning *",
		"select k + @a as n, count(*) from ts group by k + @a order by k + @a",
		"select k from ts where exists (select 1 from m2 where a = ts.k and v > $low) limit $n",
		"select k from ts where k = ?1 and s = ?",
		"select k from ts where k = :a and s = @a",
		"select k from ts where k = $2 and k = $1",
		"select ?32766",
		"select ?0",
		"select k from ts where k = #a or k = $a::b(c)",
		"delete from ts where k = :é",
		"select * from ts as x join ts as y on y.k = x.k order by s",
		"select y.*, x.* from ts as x join ts as y on y.k = x.k + 1 order by s",
		"select *, -k as s from ts order by s",
		"update ts set s = (select k from t1)",
		"update ts set s = (select v1 from t1 where v1 = k)",
		"update ts set s = (select max(v1) from t1)",
		"select k from ts where k in (select s from t1)",
		"select k from ts where k in (select k + 1 from t1)",
		"select k from ts where k = (select max(k) from t1)",
	} {
		add(src, false)
		add(src, true)
	}
	f.Fuzz(func(t *testing.T, src string, exec bool) {
		i := newInstance(t)
		i.clock.moveWithin()
		p := newPair(t, i, nil)
		for _, s := range fuzzSetUp {
			if failure := p.step(stmttest.Call{Src: s, Supported: true}); failure != "" {
				t.Fatalf("the set-up: %v", failure)
			}
		}
		p.fuzzed = true
		c := stmttest.Call{Src: src, Query: !exec}
		if failure := p.step(c); failure != "" {
			t.Fatal(failure)
		}
		if failure := p.determined(c); failure != "" {
			t.Fatal(failure)
		}
		if got, want := i.state(), p.o.state(t); got != want {
			t.Fatalf("%q: the engine holds\n%v\nand SQLite\n%v", src, got, want)
		}
		if i.memory != nil {
			return
		}
		draw := fnv.New64a()
		_, _ = io.WriteString(draw, src)
		snaps := newSnapshots(draw.Sum64())
		name, failure := p.takeSnapshot(snaps, "the instance")
		switch {
		case failure != "":
		case draw.Sum64()>>8%2 == 0:
			failure = p.restartFromSnapshot(snaps, name, engine.Options{}, draw.Sum64())
		default:
			// The instance starts from the snapshot by itself.
			failure = p.restartOnEmpty(snaps, engine.Options{})
		}
		if failure != "" {
			t.Fatalf("%q: %v", src, failure)
		}
		if got, want := i.state(), p.o.state(t); got != want {
			t.Fatalf("%q: after a restart from a snapshot the engine holds\n%v\nand SQLite\n%v", src, got, want)
		}
	})
}

// typesSetUp is the database that [FuzzTypes] runs on, with names in other cases than the inserts
// use: for each of the five types a table whose one column, the key, is of the type, a table whose
// first column is of the type and whose second, the key, is an INT, and a table of the same two
// columns whose first takes NULL.
var typesSetUp = []string{
	"create table T_int (v int primary key) strict, without rowid",
	"create table t_INTEGER (v integer primary key) strict, without rowid",
	"create table t_real (V real primary key) strict, without rowid",
	"create table t_text (v text primary key) without rowid, strict",
	"create table t_blob (v BLOB primary key) strict, without rowid",
	"create table T_int_k (v int not null, k int primary key) strict, without rowid",
	"create table t_INTEGER_k (v integer not null, K int primary key) strict, without rowid",
	"create table t_real_k (V real not null, k int primary key) strict, without rowid",
	"create table t_text_k (v text not null, k int primary key) without rowid, strict",
	"create table t_blob_k (v BLOB not null, k int primary key) strict, without rowid",
	"create table T_int_n (v int, k int primary key) strict, without rowid",
	"create table t_INTEGER_n (v integer, K int primary key) strict, without rowid",
	"create table t_real_n (V real, k int primary key) strict, without rowid",
	"create table t_text_n (v text, k int primary key) without rowid, strict",
	"create table t_blob_n (v BLOB, k int primary key) strict, without rowid",
}

// typesTables are the names of the tables of [typesSetUp], as the inserts of [FuzzTypes] name them.
// A name that ends in _k or _n is of a table of two columns, and one that ends in _n of a table whose
// first column takes NULL.
var typesTables = []string{
	"t_int", "t_integer", "t_real", "t_text", "t_blob", "t_int_k", "t_integer_k", "t_real_k", "t_text_k", "t_blob_k",
	"t_int_n", "t_integer_n", "t_real_n", "t_text_n", "t_blob_n",
}

// FuzzTypes gives the engine, on a database in memory, the bytes of its input as the value of an
// insert into a table of each of the five types, in the form that its input chooses: as a text
// argument, a blob argument, a string literal, a blob literal, the bits of a real argument or of an
// integer argument, or SQL text in the place of the value; or, in place of the bytes, NULL, by the
// length of the bytes as the literal, as a nil argument, or as the first column left out of the list
// of a table of two. The value is the key of a table of one column, and the first column of a table
// of two, which takes NULL in one of them, whose key the insert sets to 1 and names first in its
// list. Each insert runs twice, so that the second meets the key of the first, and a query reads
// the table. It compares each answer with SQLite's,
// as [TestDifferential] does, by s4ql's rules where they differ from SQLite: a value of another type
// than its column, NaN, an infinity, and text that holds NUL or is not valid UTF-8 are refused, and
// NULL is refused by SQLite's NOT NULL in the key and in a column that does not take it. Then it
// creates a table of each type whose column has the value, as [typesLiteral] writes it, as its
// DEFAULT, of slice 11, inserts a row that leaves the column out and one that gives it NULL, and
// reads the table, each compared with SQLite as before. Then
// it compares the tables. [FuzzTypes_core] runs the same on the storage core. The database in memory
// has no length limit, so the input of the limit that [FuzzTypes_core] reads changes nothing here.
func FuzzTypes(f *testing.F) {
	fuzzTypes(f, func(t testing.TB, limit int) *instance { return newMemoryInstance(t) })
}

// FuzzTypes_core is [FuzzTypes] on the storage core, with a store in memory and the length limit
// that its input chooses, from 1001 to 1255 bytes or SQLite's default, in the cache and in SQLite.
// After the inserts, it replays the log into an empty cache and compares the tables again.
func FuzzTypes_core(f *testing.F) {
	fuzzTypes(f, func(t testing.TB, limit int) *instance { return newInstanceLimited(t, engine.Options{}, nil, limit) })
}

// Forms of the value of [FuzzTypes].
const (
	formTextArgument = iota
	formBlobArgument
	formStringLiteral
	formBlobLiteral
	formRealArgument
	formIntegerArgument
	formNull

	forms
)

// typesCall is the insert of the bytes data into the table in the form, which [FuzzTypes] runs.
// The form is form % [forms], and an odd form / [forms] writes the hex digits of a blob literal and its
// x in upper case. The form [formNull] gives NULL by the length of data: as a nil argument for a
// length of 1 modulo 3, by leaving the first column out of the list of a table of two for 2, and
// otherwise as the literal.
func typesCall(table string, data []byte, form uint8) stmttest.Call {
	insert, end := "insert into "+table+" (v) values (", ")"
	two := strings.HasSuffix(table, "_k") || strings.HasSuffix(table, "_n")
	if two {
		insert = "insert into " + table + " (k, v) values (1, "
	}
	bits := func() uint64 {
		var b [8]byte
		copy(b[:], data)
		return binary.LittleEndian.Uint64(b[:])
	}
	switch form % forms {
	case formTextArgument:
		return stmttest.Call{Src: insert + "?" + end, Args: []any{string(data)}, Supported: true}
	case formBlobArgument:
		return stmttest.Call{Src: insert + "?" + end, Args: []any{append([]byte{}, data...)}, Supported: true}
	case formStringLiteral:
		text := string(data)
		// The pass supports the text of a statement only if it is valid UTF-8 without NUL.
		supported := utf8.ValidString(text) && !strings.ContainsRune(text, 0)
		return stmttest.Call{Src: insert + "'" + strings.ReplaceAll(text, "'", "''") + "'" + end, Supported: supported}
	case formBlobLiteral:
		x := "x'" + hex.EncodeToString(data) + "'"
		if form/forms%2 == 1 {
			x = strings.ToUpper(x)
		}
		return stmttest.Call{Src: insert + x + end, Supported: true}
	case formRealArgument:
		return stmttest.Call{Src: insert + "?" + end, Args: []any{math.Float64frombits(bits())}, Supported: true}
	case formIntegerArgument:
		return stmttest.Call{Src: insert + "?" + end, Args: []any{int64(bits())}, Supported: true}
	case formNull:
		switch {
		case len(data)%3 == 1:
			return stmttest.Call{Src: insert + "?" + end, Args: []any{nil}, Supported: true}
		case len(data)%3 == 2 && two:
			return stmttest.Call{Src: "insert into " + table + " (k) values (1)", Supported: true}
		}
		return stmttest.Call{Src: insert + "null" + end, Supported: true}
	default:
		return stmttest.Call{Src: insert + string(data) + end}
	}
}

// typesLiteral is the value of the bytes data in the form, as [typesCall] gives it, written as a
// literal, for a DEFAULT: the literal of a form of a literal, the argument of a form of an argument
// as a literal, an integer in decimal and a real in the shortest exponent form, which is NaN or
// +Inf for those, NULL for [formNull], and the bytes themselves for [formSQL].
func typesLiteral(data []byte, form uint8) string {
	var b [8]byte
	copy(b[:], data)
	bits := binary.LittleEndian.Uint64(b[:])
	switch form % forms {
	case formTextArgument, formStringLiteral:
		return "'" + strings.ReplaceAll(string(data), "'", "''") + "'"
	case formBlobArgument, formBlobLiteral:
		x := "x'" + hex.EncodeToString(data) + "'"
		if form/forms%2 == 1 {
			x = strings.ToUpper(x)
		}
		return x
	case formRealArgument:
		return strconv.FormatFloat(math.Float64frombits(bits), 'e', -1, 64)
	case formIntegerArgument:
		return fmt.Sprint(int64(bits))
	case formNull:
		return "null"
	}
	return string(data)
}

// fuzzTypes is [FuzzTypes] on the instances of newInstance, which takes the length limit, 0 for
// SQLite's default. Its seeds are values at the edges of each type in every form.
func fuzzTypes(f *testing.F, newInstance func(t testing.TB, limit int) *instance) {
	add := shardedAdd(f)
	bits := func(v uint64) []byte { return binary.LittleEndian.AppendUint64(nil, v) }
	seeds := [][]byte{
		nil, []byte("a"), []byte("'"), []byte("it''s"), []byte("\x00"), []byte("a\x00b"), []byte("\xff"), []byte("\xc3"),
		[]byte("é"), []byte("💾"), []byte("1"), []byte("-0.0"), []byte("1e999"), []byte("0x10"), []byte("null"), []byte("x'0g'"),
		[]byte("-9223372036854775808"), []byte("9223372036854775808"), []byte("'a' || 'b'"), []byte(strings.Repeat("abc", 40)),
		bits(math.Float64bits(math.NaN())), bits(math.Float64bits(math.Inf(1))), bits(math.Float64bits(math.Copysign(0, -1))),
		bits(math.Float64bits(math.SmallestNonzeroFloat64)), bits(math.Float64bits(math.MaxFloat64)), bits(math.Float64bits(1)), bits(1 << 63),
	}
	for _, data := range seeds {
		for form := range uint8(forms) {
			add(data, form, uint8(0))
		}
		add(data, uint8(formBlobLiteral+forms), uint8(0))
	}
	// Values about the length limit of 1001 bytes, where a value or its record is too long.
	for n := 995; n <= 1002; n++ {
		for _, form := range []uint8{formTextArgument, formBlobArgument, formStringLiteral, formBlobLiteral + forms} {
			add([]byte(strings.Repeat("x", n)), form, uint8(1))
		}
	}
	f.Fuzz(func(t *testing.T, data []byte, form, limit uint8) {
		n := 0
		if limit > 0 {
			n = 1000 + int(limit)
		}
		i := newInstance(t, n)
		p := newPair(t, i, nil)
		for _, s := range typesSetUp {
			if failure := p.step(stmttest.Call{Src: s, Supported: true}); failure != "" {
				t.Fatalf("the set-up: %v", failure)
			}
		}
		for _, table := range typesTables {
			c := typesCall(table, data, form)
			for range 2 {
				if failure := p.step(c); failure != "" {
					t.Fatal(failure)
				}
			}
			if failure := p.step(stmttest.Call{Src: "select * from " + table + " order by k", Query: true, Supported: true}); failure != "" {
				t.Fatal(failure)
			}
		}
		// A table of each type whose column has the value of the form as its DEFAULT, of slice 11: an
		// insert that leaves the column out stores it, and one that gives NULL stores NULL. The pass
		// refuses a default that is not a literal of the type of the column, and SQLite's error, such
		// as a syntax error, comes as it does.
		for _, typ := range []string{"int", "integer", "real", "text", "blob"} {
			table := "t_" + typ + "_d"
			for _, c := range []stmttest.Call{
				{Src: "create table " + table + " (k int primary key, v " + typ + " default " + typesLiteral(data, form) + ") strict, without rowid"},
				{Src: "insert into " + table + " (k) values (1)"},
				{Src: "insert into " + table + " (k, v) values (2, null)"},
				{Src: "select * from " + table + " order by k", Query: true},
			} {
				if failure := p.step(c); failure != "" {
					t.Fatal(failure)
				}
			}
		}
		want := p.o.state(t)
		if got := i.state(); got != want {
			t.Fatalf("the engine holds\n%v\nand SQLite\n%v", got, want)
		}
		if i.memory != nil {
			return
		}
		i.restart(true, engine.Options{})
		if got := i.state(); got != want {
			t.Fatalf("the engine holds after a replay into an empty cache\n%v\nand SQLite\n%v", got, want)
		}
	})
}

// whereTypes are the types of the tables of [FuzzWhere], and whereRows the keys of the rows of the
// table of each type, at the edges of the type: for a real -0.0 is the key 0.0, which SQLite stores
// for it.
var (
	whereTypes = []string{"int", "integer", "real", "text", "blob"}
	whereRows  = map[string][]any{
		"int":     {int64(math.MinInt64), int64(-1), int64(0), int64(1), int64(2), int64(math.MaxInt64)},
		"integer": {int64(math.MinInt64), int64(math.MinInt64 + 1), int64(0), int64(7), int64(math.MaxInt64 - 1), int64(math.MaxInt64)},
		"real":    {-math.MaxFloat64, -1.5, 0.0, math.SmallestNonzeroFloat64, 1.0, 1.5, math.MaxFloat64},
		"text":    {"", "\x01", "a", "a\x01", "ab", "b", "é", "\U0010ffff"},
		"blob":    {[]byte{}, []byte{0}, []byte{0, 0}, []byte{0, 1}, []byte("a"), []byte{0xff}, []byte{0xff, 0}},
	}
)

// FuzzWhere runs a select with a WHERE that the bytes of its input build on the engine, on a
// database in memory, a test double of the core, and on SQLite, and compares what each gives, as
// [TestDifferential] does, also with every row read: see [pair.bothWays]. The table, chosen by the
// first byte, has a key and a column v of one of the five types, which takes NULL, and rows whose
// keys are at the edges of the type, of which one in three has v NULL and the others v as the key.
// The input builds the conditions as [whereOf] says. [FuzzWhere_core] runs the same on the storage
// core.
func FuzzWhere(f *testing.F) {
	fuzzWhere(f, newMemoryInstance)
}

// FuzzWhere_core is [FuzzWhere] on the storage core, with a store in memory.
func FuzzWhere_core(f *testing.F) {
	fuzzWhere(f, func(t testing.TB) *instance { return newInstance(t, engine.Options{}) })
}

// fuzzWhere is [FuzzWhere] on the instances of newInstance. Its seeds have every operator on the key
// and on v, with a value of a row, of the bytes, NULL, and of another type, as a literal and as an
// argument, a column that the table does not have, and several conditions, also with the value on
// the left of slice 12.
func fuzzWhere(f *testing.F, newInstance func(t testing.TB) *instance) {
	for table := range byte(len(whereTypes)) {
		for op := range byte(10) {
			for form := range byte(8) {
				if (op+form)%3 == 0 {
					f.Add([]byte{table, form / 2 % 3, op, form, 2, 1, 0})
				}
			}
		}
		f.Add([]byte{table, 0, 4, 0, 1, 0, 2, 0, 3, 3, 0, 2, 5})
		f.Add([]byte{table, 2, 0, 0, 0, 0, 6, 1, 0, 5, 9})
		// Each operator of a comparison with its value on the left, of slice 12, and with conditions
		// of the other order.
		for op := range byte(8) {
			f.Add([]byte{table, op % 2, 130 + op, op, 2, 1, 0})
		}
		f.Add([]byte{table, 0, 128 + 4, 0, 1, 0, 2, 0, 3, 3, 0, 128 + 6, 13, 1, 0, 128 + 7, 9})
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 {
			return
		}
		typ := whereTypes[int(data[0])%len(whereTypes)]
		i := newInstance(t)
		p := newPair(t, i, nil)
		table := "w_" + typ
		setUp := []stmttest.Call{{Src: "create table " + table + " (k " + typ + " primary key, v " + typ + ") strict, without rowid", Supported: true}}
		for j, key := range whereRows[typ] {
			v := key
			if j%3 == 1 {
				v = nil
			}
			setUp = append(setUp, stmttest.Call{Src: "insert into " + table + " values (?, ?)", Args: []any{key, v}, Supported: true})
		}
		for _, c := range setUp {
			if failure := p.step(c); failure != "" {
				t.Fatalf("the set-up: %v", failure)
			}
		}
		c := whereOf(table, typ, data[1:])
		if failure := p.step(c); failure != "" {
			t.Fatal(failure)
		}
	})
}

// whereOf the bytes data: a select of * from the table, whose key k and column v are of the type
// typ, with a WHERE of up to eight conditions, each of which takes bytes from data while it has
// them, and zero bytes after them: its column, k, v, or x, which the table does not have, in double
// quotes for a byte above 127; its operator, one of the eight of slice 7, which a byte above 127 writes
// with the value on the left of the column, of slice 12, and the operator turned round; and for a
// comparison its value, by a byte whose lowest bits choose a key of a row of the table, a value of
// typ from the bytes that follow, NULL, or a value of another type from the bytes that follow, and
// whose next bit chooses a literal or an argument.
func whereOf(table, typ string, data []byte) stmttest.Call {
	r := &fuzzBytes{data: data}
	where, args := r.conditions(typ, []string{"k", "v", "x"}, 8, nil)
	return stmttest.Call{Src: "select * from " + table + " where " + where + " order by k", Args: args, Query: true, Supported: true}
}

// fuzzBytes are the bytes of the input of a fuzz target, which its methods take from the front, and
// which are zero bytes once they are all taken.
type fuzzBytes struct {
	data []byte
}

// next byte.
func (r *fuzzBytes) next() byte {
	if len(r.data) == 0 {
		return 0
	}
	b := r.data[0]
	r.data = r.data[1:]
	return b
}

// take n bytes, or what is left.
func (r *fuzzBytes) take(n int) []byte {
	n = min(n, len(r.data))
	b := r.data[:n]
	r.data = r.data[n:]
	return b
}

// conditions of a WHERE, without the keyword, of at least one and up to most conditions, the later
// ones while bytes are left, on columns of the names, of a table whose key k and other columns are
// of the type typ, after the arguments args of the parameters before them, and the arguments with
// theirs, as [whereOf] says.
func (r *fuzzBytes) conditions(typ string, names []string, most int, args []any) (string, []any) {
	types := make([]string, len(names))
	for j := range types {
		types[j] = typ
	}
	return r.typedConditions(names, types, most, args)
}

// typedConditions are [fuzzBytes.conditions] on columns of the names, each of the type at its
// position in types. The byte that chooses the operator of a comparison writes it with its value on
// the left of its column, of slice 12, and the operator turned round, if its highest bit is set.
func (r *fuzzBytes) typedConditions(names, types []string, most int, args []any) (string, []any) {
	ops := []string{"=", "==", "!=", "<>", "<", "<=", ">", ">=", "is null", "is not null"}
	var b strings.Builder
	for n := range most {
		if n > 0 {
			if len(r.data) == 0 {
				break
			}
			b.WriteString(" and ")
		}
		col := r.next()
		typ := types[int(col&0x7f)%len(names)]
		name := names[int(col&0x7f)%len(names)]
		if col > 127 {
			name = `"` + name + `"`
		}
		form := r.next()
		op := ops[int(form)%len(ops)]
		if strings.HasPrefix(op, "is") {
			b.WriteString(name + " " + op)
			continue
		}
		var term string
		term, args = r.term(typ, args)
		if form > 127 {
			b.WriteString(term + " " + turned[op] + " " + name)
			continue
		}
		b.WriteString(name + " " + op + " " + term)
	}
	return b.String(), args
}

// term of a value, after the arguments args of the parameters before it, and the arguments with its
// own: by a byte whose lowest bits choose a key of a row of the table of [whereRows] of the type typ,
// a value of typ from the bytes that follow, NULL, or a value of another type from the bytes that
// follow, and whose next bit chooses a literal or a ? with the value as its argument.
func (r *fuzzBytes) term(typ string, args []any) (string, []any) {
	form := r.next()
	var value any
	switch form % 4 {
	case 0:
		keys := whereRows[typ]
		value = keys[int(r.next())%len(keys)]
	case 1:
		value = whereValue(typ, r.take)
	case 3:
		// A type whose values are of another kind: INT and INTEGER hold one kind.
		others := slices.DeleteFunc(slices.Clone(whereTypes), func(o string) bool {
			return o == typ || strings.HasPrefix(o, "int") && strings.HasPrefix(typ, "int")
		})
		value = whereValue(others[int(r.next())%len(others)], r.take)
	}
	if form/4%2 == 1 {
		return "?", append(args, value)
	}
	return whereLiteral(value), args
}

// FuzzChanges runs updates and deletes that the bytes of its input build on the engine, on a database
// in memory, a test double of the core, and on SQLite, of their own or in a write transaction that
// commits or rolls back, and compares what each gives, as [TestDifferential] does, also with the rows
// read the other way: see [pair.bothWays]. The table, chosen by the first byte, has a key k and the
// columns v, which takes NULL, and w, which does not, of one of the five types, and the rows of
// [whereRows], of which one in three has v NULL and the others v as the key, and w is the key. The
// input builds the statements as [changesOf] says, and the tables are compared at the end.
// [FuzzChanges_core] runs the same on the storage core, and replays the log into an empty cache.
func FuzzChanges(f *testing.F) {
	fuzzChanges(f, newMemoryInstance)
}

// FuzzChanges_core is [FuzzChanges] on the storage core, with a store in memory.
func FuzzChanges_core(f *testing.F) {
	fuzzChanges(f, func(t testing.TB) *instance { return newInstance(t, engine.Options{}) })
}

// fuzzChanges is [FuzzChanges] on the instances of newInstance. Its seeds have updates of each column
// and of several, also of a column that the table does not have, with each kind of value, as a
// literal and as an argument, with and without WHERE, deletes with and without WHERE, of one row and
// of many, a change of the key that meets a key that exists, and several statements in a transaction.
func fuzzChanges(f *testing.F, newInstance func(t testing.TB) *instance) {
	for table := range byte(len(whereTypes)) {
		for mask := range byte(16) {
			for form := range byte(8) {
				if (mask+form)%5 == 0 {
					// An update of the columns of the mask, each with a value of the form, and a WHERE of one
					// condition = on the key.
					data := []byte{table, 0, 0b010}
					data = append(data, mask)
					for range 4 {
						data = append(data, form, 2, 1)
					}
					f.Add(append(data, 0, 0, 0, 3))
				}
			}
		}
		f.Add([]byte{table, 1, 0b001, 0, 6, 0, 0, 2})                   // In a transaction that rolls back, a delete of the rows with k >= a key.
		f.Add([]byte{table, 3, 0b000, 0b0001, 0, 1, 0b011, 2, 6, 0, 1}) // In one that commits: an update of k to a key that exists, and a delete.
		f.Add([]byte{table, 0, 0b001, 0b100, 0, 0, 2, 0b000, 0b0010, 1, 0b111, 0b1000, 4, 3, 0, 0, 2})
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 2 {
			return
		}
		typ := whereTypes[int(data[0])%len(whereTypes)]
		i := newInstance(t)
		p := newPair(t, i, nil)
		table := "c_" + typ
		setUp := []stmttest.Call{{Src: "create table " + table + " (k " + typ + " primary key, v " + typ + ", w " + typ + " not null) strict, without rowid", Supported: true}}
		for j, key := range whereRows[typ] {
			v := key
			if j%3 == 1 {
				v = nil
			}
			setUp = append(setUp, stmttest.Call{Src: "insert into " + table + " values (?, ?, ?)", Args: []any{key, v, key}, Supported: true})
		}
		for _, c := range setUp {
			if failure := p.step(c); failure != "" {
				t.Fatalf("the set-up: %v", failure)
			}
		}
		inTx, commit := data[1]&1 == 1, data[1]&2 == 2
		var log []string
		if inTx {
			log = append(log, "-- begin")
			p.beginTx(false)
		}
		for _, c := range changesOf(table, typ, data[2:]) {
			log = append(log, fmt.Sprintf("%v -- with %#v", c.Src, c.Args))
			if failure := p.step(c); failure != "" {
				t.Fatalf("after\n%v\n%v", strings.Join(log[:len(log)-1], "\n"), failure)
			}
		}
		if inTx {
			log = append(log, fmt.Sprint("-- end, with a commit: ", commit))
			p.endTx(commit)
		}
		want := p.o.state(t)
		if got := i.state(); got != want {
			t.Fatalf("after\n%v\nthe engine holds\n%v\nand SQLite\n%v", strings.Join(log, "\n"), got, want)
		}
		if got := p.other.state(); got != want {
			t.Fatalf("after\n%v\nthe engine that reads the rows the other way holds\n%v\nand SQLite\n%v", strings.Join(log, "\n"), got, want)
		}
		if i.memory != nil {
			return
		}
		i.restart(true, engine.Options{})
		if got := i.state(); got != want {
			t.Fatalf("after\n%v\nthe engine holds after a replay into an empty cache\n%v\nand SQLite\n%v", strings.Join(log, "\n"), got, want)
		}
	})
}

// changesOf the bytes data: up to four updates and deletes of the table, whose key k and columns v
// and w are of the type typ, while bytes are left, each by a byte whose lowest bit chooses a delete
// or an update and whose next two bits the number of conditions of its WHERE, none for no WHERE.
// An update sets the columns of the lowest four bits of the next byte, k, v, w, and x, which the table
// does not have, or v for none, in that order, or in the reverse order if the next bit is set, and in
// double quotes if the one after is, each with a value as [fuzzBytes.term] gives it. The conditions
// are as [whereOf] has them, on k, v, w, or x.
func changesOf(table, typ string, data []byte) []stmttest.Call {
	r := &fuzzBytes{data: data}
	var calls []stmttest.Call
	for n := 0; n < 4 && (n == 0 || len(r.data) > 0); n++ {
		kind := r.next()
		var b strings.Builder
		c := stmttest.Call{Supported: true}
		if kind&1 == 1 {
			b.WriteString("delete from " + table)
		} else {
			b.WriteString("update " + table + " set ")
			mask := r.next()
			columns := []string{"k", "v", "w", "x"}
			var set []string
			for j, name := range columns {
				if mask&(1<<j) != 0 {
					set = append(set, name)
				}
			}
			if set == nil {
				set = []string{"v"}
			}
			if mask&16 != 0 {
				slices.Reverse(set)
			}
			for j, name := range set {
				if j > 0 {
					b.WriteString(", ")
				}
				if mask&32 != 0 {
					name = `"` + name + `"`
				}
				var term string
				term, c.Args = r.term(typ, c.Args)
				b.WriteString(name + " = " + term)
			}
		}
		if conditions := int(kind>>1) % 4; conditions > 0 {
			var where string
			where, c.Args = r.conditions(typ, []string{"k", "v", "w", "x"}, conditions, c.Args)
			b.WriteString(" where " + where)
		}
		c.Src = b.String()
		calls = append(calls, c)
	}
	return calls
}

// whereValue of the type typ from the bytes that take gives: an integer or the bits of a real of up
// to eight bytes, and text, valid UTF-8 without NUL, or a blob, of as many bytes as the first byte
// says, up to 15. A real is finite.
func whereValue(typ string, take func(n int) []byte) any {
	switch typ {
	case "int", "integer", "real":
		var bits [8]byte
		copy(bits[:], take(8))
		v := binary.LittleEndian.Uint64(bits[:])
		if typ != "real" {
			return int64(v)
		}
		if f := math.Float64frombits(v); !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f
		}
		return float64(int64(v))
	}
	n := 0
	if b := take(1); len(b) > 0 {
		n = int(b[0] % 16)
	}
	data := slices.Clone(take(n))
	if typ == "blob" {
		return data
	}
	return strings.ReplaceAll(strings.ToValidUTF8(string(data), "?"), "\x00", "0")
}

// whereLiteral of the value v of [whereValue], as SQL writes it, or NULL for nil.
func whereLiteral(v any) string {
	switch v := v.(type) {
	case int64:
		return fmt.Sprint(v)
	case float64:
		return strconv.FormatFloat(v, 'e', -1, 64)
	case string:
		return "'" + strings.ReplaceAll(v, "'", "''") + "'"
	case []byte:
		return "x'" + hex.EncodeToString(v) + "'"
	}
	return "null"
}

// FuzzIndexes runs, on the engine on a database in memory, a test double of the core, and on SQLite,
// a table of one to three columns with one to three indexes, and inserts, updates, deletes, selects,
// drops of an index, and creates of one on it, also with IF EXISTS and IF NOT EXISTS of slice 10, and
// of the table, all of which the bytes of its input choose as
// [indexesCalls] says, and compares what each gives, as [TestDifferential] does. Each WHERE runs by
// every path that can serve it, and the engine's choice of a path must be that of
// [stmttest.ChosenAccess]: see [pair.everyPath] and [checkChoice]. Then it compares the tables and
// their indexes. [FuzzIndexes_core] runs the same on the storage core.
func FuzzIndexes(f *testing.F) {
	fuzzIndexes(f, newMemoryInstance)
}

// FuzzIndexes_core is [FuzzIndexes] on the storage core, with a store in memory. After the calls, it
// replays the log into an empty cache and compares the tables and their indexes again.
func FuzzIndexes_core(f *testing.F) {
	fuzzIndexes(f, func(t testing.TB) *instance { return newInstance(t, engine.Options{}) })
}

// fuzzIndexes is [FuzzIndexes] on the instances of newInstance. Its seeds are those of
// [indexesSeeds].
func fuzzIndexes(f *testing.F, newInstance func(t testing.TB) *instance) {
	for _, data := range indexesSeeds() {
		f.Add(data)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		indexesRun(t, newInstance(t), data, tally{})
	})
}

// indexesRun runs the calls of [indexesCalls] of data on the instance i and SQLite, through a pair
// whose tally is y and which runs each WHERE by every path, and compares the tables and their
// indexes at the end, also after a replay of the log into an empty cache on the core, after which it
// runs the selects again.
func indexesRun(t *testing.T, i *instance, data []byte, y tally) {
	t.Helper()
	p := newPair(t, i, y)
	p.allPaths = true
	var log []string
	calls := indexesCalls(data)
	for _, c := range calls {
		log = append(log, fmt.Sprintf("%v -- with %#v", c.Src, c.Args))
		if failure := p.step(c); failure != "" {
			t.Fatalf("after\n%v\n%v", strings.Join(log[:len(log)-1], "\n"), failure)
		}
	}
	want := p.o.state(t)
	if got := i.state(); got != want {
		t.Fatalf("after\n%v\nthe engine holds\n%v\nand SQLite\n%v", strings.Join(log, "\n"), got, want)
	}
	if got := p.other.state(); got != want {
		t.Fatalf("after\n%v\nthe engine that reads the rows the other way holds\n%v\nand SQLite\n%v", strings.Join(log, "\n"), got, want)
	}
	if i.memory != nil {
		return
	}
	i.restart(true, engine.Options{})
	if got := i.state(); got != want {
		t.Fatalf("after\n%v\nthe engine holds after a replay into an empty cache\n%v\nand SQLite\n%v", strings.Join(log, "\n"), got, want)
	}
	// The selects again, which read by the indexes of the replay.
	for _, c := range calls {
		if !c.Query {
			continue
		}
		if failure := p.step(c); failure != "" {
			t.Fatalf("after\n%v\nand a replay into an empty cache\n%v", strings.Join(log, "\n"), failure)
		}
	}
}

// indexesIndex is an index of the table of [indexesCalls]: its name, and its columns, each as its
// position in the table and whether it is descending.
type indexesIndex struct {
	name       string
	columns    []int
	descending []bool
}

// indexesCalls of the bytes data: a table, its indexes, its rows, and up to 16 statements on it.
//
// The first byte chooses the table: its lowest seven bits, modulo 3, one to three columns, and,
// divided by 3, the position of the key, and its highest bit the names. The names are c0 to c2, or
// queue, priority, and created, and the table is t, or goqite. A byte for each column chooses by its
// lowest three bits, modulo 5, its type, one of the five of [whereTypes], and by its bit 8 whether a
// column outside the key takes NULL.
//
// The next byte, modulo 3, chooses one to three indexes, which [fuzzBytes.index] reads, named i0 to
// i2. An index is created before the rows, or after them if the highest bit of its first byte is
// set. The rows are as many as [whereRows] has of the type of the key: the j-th has the j-th of them
// as its key, and in each other column, at the position c, the value of [whereRows] of its type at
// j/2 + c, or NULL where the column takes it and j + c is 1 modulo 3, so that pairs of rows share
// values.
//
// Each statement after them takes a byte, whose lowest three bits choose its kind and whose others,
// a, what it is of: for 0, a select of * with a WHERE of a%3+1 conditions, as
// [fuzzBytes.typedConditions] gives them on the columns of the table, in the order of the primary key; for 1 and 7, a select of *
// that pins and bounds the key of the index a modulo the indexes that the table has, or of the
// primary key if it has none, as [fuzzBytes.pins] says; for 2, an insert of a value of each column,
// as [fuzzBytes.term] gives it; for 3, an update of the column a modulo the columns to a term, with a
// WHERE of a/4%2+1 conditions; for 4, a delete with a WHERE of a%2+1 conditions; for 5, a drop of the
// index a modulo the indexes, or of i0 if there are none; and for 6, a create of an index: again of
// the last that was dropped, for an odd a where one was, and otherwise of a new one that
// [fuzzBytes.index] reads, named i3 and on.
//
// The bits 4, 8, and 16 of a turn a drop and a create into the statements of slice 10. With 4, the
// statement says IF EXISTS or IF NOT EXISTS. With 16, a drop is of the table, and a create is of
// the table again, of its columns, which takes the rows and the indexes along, or does nothing. With
// 8, a drop of an index names one that is not there, i9, or the table for an odd a, and a drop of the
// table names an index that is there, or i9; and a create of an index names an index that is there,
// the one of a modulo the indexes, with new columns.
func indexesCalls(data []byte) []stmttest.Call {
	r := &fuzzBytes{data: data}
	shape := r.next()
	n := int(shape&0x7f)%3 + 1
	key := int(shape&0x7f) / 3 % n
	table, names := "t", []string{"c0", "c1", "c2"}
	if shape&0x80 != 0 {
		table, names = "goqite", []string{"queue", "priority", "created"}
	}
	names = names[:n]
	types := make([]string, n)
	nullable := make([]bool, n)
	var columns []string
	for j := range n {
		b := r.next()
		types[j] = whereTypes[int(b&7)%len(whereTypes)]
		nullable[j] = b&8 != 0 && j != key
		column := names[j] + " " + types[j]
		switch {
		case j == key:
			column += " primary key"
		case !nullable[j]:
			column += " not null"
		}
		columns = append(columns, column)
	}
	calls := []stmttest.Call{{Src: "create table " + table + " (" + strings.Join(columns, ", ") + ") strict, without rowid", Supported: true}}
	create := func(ix indexesIndex) stmttest.Call {
		var cs []string
		for j, position := range ix.columns {
			c := names[position]
			if ix.descending[j] {
				c += " desc"
			}
			cs = append(cs, c)
		}
		return stmttest.Call{Src: "create index " + ix.name + " on " + table + " (" + strings.Join(cs, ", ") + ")", Supported: true}
	}
	var live, dropped, after []indexesIndex
	// gone is set while the table is dropped.
	gone := false
	for j := range int(r.next())%3 + 1 {
		ix, later := r.index(fmt.Sprint("i", j), n)
		if later {
			after = append(after, ix)
		} else {
			calls = append(calls, create(ix))
		}
		live = append(live, ix)
	}
	insert := "insert into " + table + " values (" + strings.Repeat("?, ", n-1) + "?)"
	for j, k := range whereRows[types[key]] {
		row := make([]any, n)
		for c := range n {
			values := whereRows[types[c]]
			switch {
			case c == key:
				row[c] = k
			case nullable[c] && (j+c)%3 == 1:
			default:
				row[c] = values[(j/2+c)%len(values)]
			}
		}
		calls = append(calls, stmttest.Call{Src: insert, Args: row, Supported: true})
	}
	for _, ix := range after {
		calls = append(calls, create(ix))
	}
	// by gives the order of a select by the primary key, which bit 4 of a turns.
	by := func(a int) string { return " order by " + names[key] + map[bool]string{true: " desc"}[a&16 != 0] }
	next := 3
	for s := 0; s < 16 && len(r.data) > 0; s++ {
		b := r.next()
		a := int(b >> 3)
		c := stmttest.Call{Supported: true}
		switch b % 8 {
		case 0:
			var where string
			where, c.Args = r.typedConditions(names, types, a%3+1, nil)
			c.Src, c.Query = "select * from "+table+" where "+where+by(a), true
		case 1, 7:
			ix := indexesIndex{columns: []int{key}, descending: []bool{false}}
			if len(live) > 0 {
				ix = live[a%len(live)]
			}
			var where string
			where, c.Args = r.pins(ix, key, names, types)
			c.Src, c.Query = "select * from "+table+" where "+where+by(a), true
		case 2:
			terms := make([]string, n)
			for j := range n {
				terms[j], c.Args = r.term(types[j], c.Args)
			}
			c.Src = "insert into " + table + " values (" + strings.Join(terms, ", ") + ")"
		case 3:
			var term, where string
			term, c.Args = r.term(types[a%n], nil)
			where, c.Args = r.typedConditions(names, types, a/4%2+1, c.Args)
			c.Src = "update " + table + " set " + names[a%n] + " = " + term + " where " + where
		case 4:
			var where string
			where, c.Args = r.typedConditions(names, types, a%2+1, nil)
			c.Src = "delete from " + table + " where " + where
		case 5:
			clause := map[bool]string{true: "if exists "}[a&4 != 0]
			switch {
			case a&16 != 0 && a&8 != 0:
				name := "i9"
				if len(live) > 0 {
					name = live[a%len(live)].name
				}
				c.Src = "drop table " + clause + name
			case a&16 != 0:
				c.Src = "drop table " + clause + table
				if !gone {
					gone, dropped, live = true, append(dropped, live...), nil
				}
			case a&8 != 0:
				c.Src = "drop index " + clause + map[bool]string{false: "i9", true: table}[a%2 == 1]
			case len(live) == 0:
				c.Src = "drop index " + clause + "i0"
			default:
				j := a % len(live)
				c.Src = "drop index " + clause + live[j].name
				dropped = append(dropped, live[j])
				live = slices.Delete(live, j, j+1)
			}
		case 6:
			clause := map[bool]string{true: "if not exists "}[a&4 != 0]
			if a&16 != 0 {
				c.Src = "create table " + clause + table + " (" + strings.Join(columns, ", ") + ") strict, without rowid"
				gone = false
				break
			}
			var ix indexesIndex
			there := a&8 != 0 && len(live) > 0
			switch {
			case there:
				ix, _ = r.index(live[a%len(live)].name, n)
			case a%2 == 1 && len(dropped) > 0:
				ix, dropped = dropped[len(dropped)-1], dropped[:len(dropped)-1]
			default:
				ix, _ = r.index(fmt.Sprint("i", next), n)
				next++
			}
			c = create(ix)
			c.Src = strings.Replace(c.Src, "create index ", "create index "+clause, 1)
			if !there && !gone {
				live = append(live, ix)
			}
		}
		calls = append(calls, c)
	}
	return calls
}

// index of the name on a table of n columns: by a byte whose lowest seven bits, modulo n, choose one
// to n columns, and whose highest bit says whether the index is created after the rows, and a byte
// for each column, whose lowest seven bits choose it among the columns that the index does not hold
// yet, in the order of the table, and whose highest bit whether it is descending.
func (r *fuzzBytes) index(name string, n int) (indexesIndex, bool) {
	h := r.next()
	left := make([]int, n)
	for j := range left {
		left[j] = j
	}
	ix := indexesIndex{name: name}
	for range int(h&0x7f)%n + 1 {
		b := r.next()
		j := int(b&0x7f) % len(left)
		ix.columns = append(ix.columns, left[j])
		ix.descending = append(ix.descending, b&0x80 != 0)
		left = slices.Delete(left, j, j+1)
	}
	return ix, h&0x80 != 0
}

// pins of a WHERE, without the keyword, and their arguments, on the key of the index ix, its columns
// and then the key column key if it does not hold it, of a table of the columns of the names and the
// types: a byte, modulo the columns of the key plus one, chooses how many of them are pinned, and a
// byte for each pinned column whether it is IS NULL, for an odd byte, or = a term, as
// [fuzzBytes.term] gives it, with the term on the left of the column, of slice 12, if its bit 2 is
// set. A byte then bounds the next column of the key, if there is one: by its lowest two bits not,
// from below, from above, or both, from below with >= if its bit 4 is set and > otherwise, and from
// above with <= if its bit 8 is set and < otherwise, each with a term, which is on the left of the
// column, with the operator turned round, for the lower bound if its bit 16 is set and for the upper
// one if its bit 32 is. A WHERE that pins nothing and bounds nothing is the condition of the first
// column IS NOT NULL.
func (r *fuzzBytes) pins(ix indexesIndex, key int, names, types []string) (string, []any) {
	columns := slices.Clone(ix.columns)
	if !slices.Contains(columns, key) {
		columns = append(columns, key)
	}
	var conditions []string
	var args []any
	// condition of the column of the name by the operator op and the term, with the value on the left
	// of the column, of slice 12, and op turned round if valueFirst.
	condition := func(name, op, term string, valueFirst bool) string {
		if valueFirst {
			return term + " " + turned[op] + " " + name
		}
		return name + " " + op + " " + term
	}
	pinned := int(r.next()) % (len(columns) + 1)
	for _, c := range columns[:pinned] {
		form := r.next()
		if form%2 == 1 {
			conditions = append(conditions, names[c]+" is null")
			continue
		}
		var term string
		term, args = r.term(types[c], args)
		conditions = append(conditions, condition(names[c], "=", term, form&2 != 0))
	}
	bounds := r.next()
	if pinned < len(columns) {
		c := columns[pinned]
		if bounds&1 != 0 {
			var term string
			term, args = r.term(types[c], args)
			conditions = append(conditions, condition(names[c], map[bool]string{false: ">", true: ">="}[bounds&4 != 0], term, bounds&16 != 0))
		}
		if bounds&2 != 0 {
			var term string
			term, args = r.term(types[c], args)
			conditions = append(conditions, condition(names[c], map[bool]string{false: "<", true: "<="}[bounds&8 != 0], term, bounds&32 != 0))
		}
	}
	if conditions == nil {
		return names[columns[0]] + " is not null", args
	}
	return strings.Join(conditions, " and "), args
}

// indexesSeeds of [FuzzIndexes], built by hand: pins of one, two, and three columns, a pin of NULL,
// ranges on a descending column, indexes that hold the primary key, a drop of an index while the
// table has rows and selects after it, a create of the index again, goqite's table with its index on
// (queue, priority desc, created), and, for each type, a table of one column and a table of three.
// A term is [0, j] for the j-th value of [whereRows] of its type as a literal, [4, j] for it as an
// argument, and [2] for NULL.
func indexesSeeds() [][]byte {
	seeds := [][]byte{
		// t (c0 int primary key, c1 text, c2 real) with i0 (c1) before the rows and i1 (c2 desc, c0)
		// after them: c1 = 'a'; c1 is null; c1 = 'a' and c0 = 0; c2 > -1.5 and c2 < 1.5; and c2 = the
		// least real and c0 >= ? of the least integer.
		{2, 0, 11, 10, 1, 0, 1, 0x81, 0x82, 0,
			1, 1, 0, 0, 2, 0,
			1, 1, 1, 0,
			1, 2, 0, 0, 2, 0, 0, 2, 0,
			9, 0, 3, 0, 1, 0, 5,
			9, 1, 0, 0, 3, 5, 4, 0},
		// The same table: drop i0 while it has rows; a select of c1 = 'a'; a select by i1; create i0
		// again, and a select by it; and create i3 (c2 desc, c0 desc, c1), and pin its three columns.
		{2, 0, 11, 10, 1, 0, 1, 0x81, 0x82, 0,
			5,
			0, 1, 0, 0, 2,
			1, 1, 0, 0, 3, 0,
			14,
			9, 1, 0, 0, 2, 0,
			6, 2, 0x82, 0x80, 0,
			17, 3, 0, 0, 3, 0, 0, 2, 0, 0, 2, 0},
		// goqite (queue text, priority int, created text primary key) with i0 (queue, priority desc,
		// created) after the rows: pins of three; of two and a range on created; of queue and a range
		// on priority; an insert; an update of priority; pins of two after it; a delete; a select of
		// two conditions; a pin of queue to an integer; and a pin of queue to NULL.
		{0x88, 3, 0, 3, 0, 0x82, 0, 0x80, 0,
			1, 3, 0, 0, 0, 0, 0, 1, 0, 0, 1, 0,
			1, 2, 0, 0, 0, 0, 4, 1, 5, 0, 0,
			1, 1, 0, 4, 0, 3, 0, 0, 0, 5,
			2, 0, 2, 1, 5, 0, 0, 0, 0, 0, 0, 0, 4, 7,
			11, 0, 4, 0, 0, 0, 0,
			1, 2, 0, 0, 0, 0, 0, 4, 0,
			4, 0, 0, 0, 1,
			8, 1, 7, 0, 2, 2, 4, 0, 5,
			1, 1, 0, 3, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0,
			1, 1, 0, 2, 0},
		// t (c0 int primary key, c1 text) with i0 (c1): the statements of slice 10, as [indexesCalls]
		// writes them: create index if not exists i0 (c0), which does nothing; create index if not
		// exists i3 (c1), which creates it; drop index if exists i0, which drops it; drop index if exists
		// i9 and t, which do nothing; drop table if exists i3, which does nothing; create table if not
		// exists t, which does nothing; drop table if exists t, which drops it and i3, and does nothing
		// the second time; create index if not exists i4 (c1), which finds no table; create table if not
		// exists t, which creates it again; an insert; and a select of the rows.
		{1, 0, 9, 0, 0, 1,
			102, 0, 0,
			38, 0, 1,
			37,
			101,
			109,
			229,
			166,
			165,
			165,
			38, 0, 1,
			166,
			2, 0, 0, 0, 1},
	}
	for typ := range byte(len(whereTypes)) {
		// t (c0 primary key) with i0 (c0 desc): a pin; a range; an insert of a key that exists; a
		// delete; a drop of i0; a pin of the primary key; a create of i3 (c0); and a select.
		seeds = append(seeds, []byte{0, typ, 0, 0, 0x80,
			1, 1, 0, 0, 2, 0,
			1, 0, 3, 0, 1, 0, 4,
			2, 0, 3,
			4, 0, 0, 0, 1,
			5,
			1, 1, 0, 0, 2, 0,
			6, 0, 0,
			0, 0, 7, 0, 2})
		// t (c0, c1 primary key, c2), of three types, with c0 and c2 taking NULL, i0 (c0 desc) and i1
		// (c2, c0) before the rows, and i2 (c1 desc, c0 desc, c2) after them: pins and ranges by each
		// index, an update of c2, a delete, a drop of i1, and a select by i2 after it.
		seeds = append(seeds, []byte{5, typ | 8, (typ + 1) % 5, (typ+2)%5 | 8, 2, 0, 0x80, 1, 2, 0, 0x82, 0x81, 0x80, 0,
			1, 1, 0, 0, 1, 15, 0, 0, 0, 6,
			9, 2, 1, 0, 0, 2, 1, 0, 3,
			17, 3, 0, 0, 1, 0, 0, 1, 0, 0, 1, 0,
			19, 4, 3, 1, 0, 0, 2,
			4, 0, 8,
			13,
			9, 2, 0, 0, 1, 0, 0, 1, 0})
		// The tables of the two seeds above with values on the left of slice 12: a pin of the key; a
		// range of both bounds, and of the lower one; a select and a delete of a comparison; after a
		// drop of i0, a lower bound of the key; and on the table of three columns, a pin of c2 and a
		// lower bound of c0 by i1, and the pin and both bounds.
		seeds = append(seeds, []byte{0, typ, 0, 0, 0x80,
			1, 1, 2, 0, 2, 0,
			1, 0, 51, 0, 1, 0, 4,
			1, 0, 19, 0, 1, 0, 4,
			0, 0, 134, 0, 2,
			4, 0, 135, 0, 3,
			5,
			1, 0, 17, 0, 3})
		seeds = append(seeds, []byte{5, typ | 8, (typ + 1) % 5, (typ+2)%5 | 8, 2, 0, 0x80, 1, 2, 0, 0x82, 0x81, 0x80, 0,
			9, 1, 2, 0, 1, 17, 0, 2,
			9, 1, 2, 0, 1, 51, 0, 2, 0, 4})
	}
	return seeds
}

func TestFuzzIndexes_seeds(t *testing.T) {
	t.Run("should reach each kind of path, choice, and statement of indexes with the seeds of FuzzIndexes", func(t *testing.T) {
		y := tally{}
		for _, data := range indexesSeeds() {
			indexesRun(t, newMemoryInstance(t), data, y)
		}
		for _, kind := range []string{
			"path of an index with 1 pinned", "path of an index with 2 pinned", "path of an index with 3 pinned",
			"path of an index with 1 pinned and a range", "path with a range on a descending column", "path with a pin of NULL",
			"path of an index that holds every column", "chosen an index with 1 pinned", "chosen an index with 2 pinned",
			"chosen an index with 2 pinned and a range of a table of several indexes", "chosen a get of a table of several indexes",
			"create index that holds the primary key ok", "create index of a descending column ok", "create index of 3 columns ok",
			"drop index ok", "create index ok", "delete with WHERE ok, rows changed", "update with WHERE ok, rows changed",
			// The statements of slice 10, as [reachExists] counts them.
			"create table if not exists did its work", "create table if not exists did nothing: a table of the name exists",
			"drop table if exists did its work", "drop table if exists did nothing: no table of the name exists",
			"drop table if exists did nothing: no table of the name exists, and an index has it",
			"create index if not exists did its work", "create index if not exists did nothing: an index of the name exists",
			"create index if not exists no such table", "drop index if exists did its work",
			"drop index if exists did nothing: no index of the name exists", "drop index if exists did nothing: no index of the name exists, and a table has it",
			// The values on the left of slice 12.
			"chosen a get by a value on the left", "chosen the primary key with 0 pinned and a range by a value on the left",
			"chosen an index with 1 pinned and a range of a table of several indexes by a value on the left",
			"path of the primary key with 0 pinned and a range of a WHERE with a value on the left",
			"path of an index with 0 pinned and a range of a WHERE with a value on the left",
			"path of an index with 1 pinned and a range of a WHERE with a value on the left",
			"value on the left of < finds rows", "delete with a value on the left ok, rows changed",
		} {
			is.True(t, slices.ContainsFunc(slices.Collect(maps.Keys(y)), func(got string) bool {
				// The choice of a select says how it orders its rows too.
				return strings.NewReplacer(", sorted", "", ", delivered forward", "", ", delivered backward", "").Replace(got) == "reached: "+kind
			}), kind)
		}
		is.Equal(t, 0, y["reached: WHERE run by a sample of its paths"])
	})
}
