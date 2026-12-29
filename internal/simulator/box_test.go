//go:build s4ql_browser

package simulator_test

import (
	"encoding/json/v2"
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/simulator"
)

// pageSettings are those of the simulator page: a starts alone, b stands by, and the client calls a.
const pageSettings = `"workload": {"callers": 0}, "client": {"instance": "a"}, "standby": true`

// finishSQL advances the session l until the pending statement of the box has ended, and returns the
// event that ends its call, and the answer of the advance.
func (l *live) finishSQL() (simulator.Event, simulator.Live) {
	l.t.Helper()
	from := len(l.events)
	a := l.do("advance", `{"by": 120000, "until": "sql"}`)
	for _, e := range l.events[from:] {
		if e.Kind == "call" && e.Caller == "box" && e.What != "started" {
			return e, a
		}
	}
	l.t.Fatal("the statement of the box has not ended after the advance")
	return simulator.Event{}, a
}

// sql sends the statement of the box in the session l, asserts that it is accepted, advances until it
// has ended, and returns the event that ends its call, and the answer of the advance.
func (l *live) sql(text string) (simulator.Event, simulator.Live) {
	l.t.Helper()
	body, err := json.Marshal(simulator.Action{Do: "sql", SQL: text})
	is.NotError(l.t, err)
	a := l.act(string(body))
	var accepted bool
	for _, e := range a.Events {
		if e.Kind == "action" {
			if e.What != "done" {
				l.t.Fatalf("the statement %q was %s: %s", text, e.What, e.Text)
			}
			accepted = true
		}
	}
	if !accepted {
		l.t.Fatalf("the statement %q produced no action event", text)
	}
	return l.finishSQL()
}

// served starts a session with the page's settings, and advances it until a serves.
func served(t *testing.T, seed int) *live {
	t.Helper()
	l := startLive(t, fmt.Sprintf(`{"seed": %v, `+pageSettings+"}", seed))
	for range 60 {
		l.advance(5_000)
		for _, e := range l.events {
			if e.Kind == "call" && e.Caller == "client" && e.What == "committed" {
				return l
			}
		}
	}
	t.Fatal("a commits no request in five minutes")
	return l
}

// values of the cells of the rows, as text, with null for NULL.
func values(rows [][]*simulator.Cell) []string {
	var out []string
	for _, row := range rows {
		var cells []string
		for _, c := range row {
			if c == nil {
				cells = append(cells, "null")
				continue
			}
			cells = append(cells, c.Type+":"+c.Value)
		}
		out = append(out, strings.Join(cells, " "))
	}
	return out
}

func TestEngine_box(t *testing.T) {
	t.Run("should run the visitor's statements on the instance that the requests go to, each write as a commit object of its own", func(t *testing.T) {
		k := served(t, 3)

		e, _ := k.sql("create table t (k integer primary key, v text, r real, b blob) strict, without rowid")
		is.Equal(t, "committed", e.What, e.Error)
		is.Equal(t, "a", e.Instance)
		is.Equal(t, "sql", e.Op)
		is.True(t, e.Commit != "", "the create has a commit object")
		is.True(t, e.Affected == nil, "a create counts no rows")

		for i, v := range []string{"'one', 1.5, x'00ff'", "null, 2.0, null", "'three', null, x''"} {
			e, _ = k.sql(fmt.Sprintf("insert into t values (%v, %v)", i+1, v))
			is.Equal(t, "committed", e.What, e.Error)
			is.True(t, e.Affected != nil && *e.Affected == 1, "an insert of one row")
		}

		e, _ = k.sql("select k, v, r, b from t order by k desc limit 2")
		is.Equal(t, "served", e.What, e.Error)
		is.EqualSlice(t, []string{"k", "v", "r", "b"}, e.Columns)
		is.EqualSlice(t, []string{"integer:3 text:three null blob:", "integer:2 null real:2.0 null"}, values(e.Rows))
		is.Equal(t, 2, e.Count)
		is.True(t, e.Position != "", "a select has its position")

		e, _ = k.sql("select k, v, r, b from t where k = 1")
		is.Equal(t, "served", e.What, e.Error)
		is.EqualSlice(t, []string{"integer:1 text:one real:1.5 blob:00ff"}, values(e.Rows))
		is.Equal(t, 1, e.Count)

		e, _ = k.sql("update t set v = 'many' where k > 1")
		is.Equal(t, "committed", e.What, e.Error)
		is.True(t, e.Affected != nil && *e.Affected == 2, "an update of two rows")

		e, _ = k.sql("delete from t where k = 9")
		is.Equal(t, "committed", e.What, e.Error)
		is.True(t, e.Affected != nil && *e.Affected == 0, "a delete of no row")
		is.Equal(t, "", e.Commit, "a write that changes nothing has no commit object")
		e, _ = k.sql("create table if not exists t (k integer primary key) strict, without rowid")
		is.Equal(t, "committed", e.What, e.Error)
		is.Equal(t, "", e.Commit, "a statement that does nothing has no commit object")

		e, _ = k.sql("select * from barcodes order by code")
		is.Equal(t, "served", e.What, e.Error)
		is.EqualSlice(t, []string{"code"}, e.Columns)
		is.True(t, e.Count > 0 && len(e.Rows) == min(e.Count, 50), fmt.Sprint(len(e.Rows), " of ", e.Count))

		// The engine's errors, in its own words.
		e, _ = k.sql("insert into t values (1, 'again', null, null)")
		is.Equal(t, "abandoned", e.What)
		is.Equal(t, "UNIQUE constraint failed: t.k", e.Error)
		e, _ = k.sql("select missing from t")
		is.Equal(t, "failed", e.What)
		is.Equal(t, "no such column: missing", e.Error)
		e, _ = k.sql("selec 1")
		is.Equal(t, "failed", e.What)
		is.Equal(t, `near "selec": syntax error`, e.Error)
		// A statement with a subquery runs as a write.
		e, _ = k.sql("update t set v = 'x' where k = (select k from t where k = 1)")
		is.Equal(t, "committed", e.What, e.Error)

		// The commit objects of the box are in the log, each with its statement.
		state := k.do("now", "{}").State
		statements := map[string]bool{}
		for _, c := range state.Bucket.Commits {
			if c.InLog {
				for _, s := range c.Statements {
					statements[s.SQL] = true
				}
			}
		}
		is.True(t, statements["update t set v = 'many' where k > 1"], "the update is in the log")
		is.True(t, statements["insert into t values (2, null, 2.0, null)"], "an insert is in the log")

		last := k.end()
		is.True(t, last.Summary.Calls["sql committed"] >= 6, fmt.Sprint(last.Summary.Calls))
	})

	t.Run("should refuse every statement but a select that names the table of the app, before it reaches the engine", func(t *testing.T) {
		k := served(t, 4)
		for _, text := range []string{
			"insert into barcodes (code) values (1)", "delete from barcodes", "update BarCodes set code = 1",
			`drop table "barcodes"`, "create table if not exists barcodes (k integer primary key) strict, without rowid",
			"create index i on barcodes (code)", "create index barcodes on t (k)", "drop index barcodes", "alter table barcodes rename to b", "alter table t rename to barcodes", "alter table barcodes rename column code to c",
		} {
			body, err := json.Marshal(simulator.Action{Do: "sql", SQL: text})
			is.NotError(t, err)
			a := k.act(string(body))
			is.Equal(t, 1, len(a.Events), text)
			is.Equal(t, "ignored", a.Events[0].What, text)
			is.Equal(t, "barcodes is the app's table, so the box can only select from it", a.Events[0].Text)
			is.Equal(t, text, a.Events[0].SQL)
		}
		a := k.advance(10_000)
		for _, e := range a.Events {
			is.True(t, e.Caller != "box", "no call of the box")
		}
		e, _ := k.sql("select code from barcodes order by code desc limit 5")
		is.Equal(t, "served", e.What, e.Error)
		is.True(t, len(e.Rows) > 0 && len(e.Rows) <= 5, fmt.Sprint(len(e.Rows), " rows"))
	})

	t.Run("should take one statement at a time, and stop an advance until it ends once it has", func(t *testing.T) {
		k := served(t, 5)
		// Without a statement on its way, the advance moves nothing.
		before := k.last.T
		a := k.do("advance", `{"by": 60000, "until": "sql"}`)
		is.Equal(t, before, a.T)

		a = k.act(`{"do": "sql", "sql": "create table u (k integer primary key) strict, without rowid"}`)
		is.Equal(t, "done", a.Events[0].What)
		is.Equal(t, "a", a.Events[0].Instance)
		a = k.act(`{"do": "sql", "sql": "select * from u order by k"}`)
		is.Equal(t, "ignored", a.Events[0].What)
		is.Equal(t, "a statement of the box is on its way", a.Events[0].Text)

		end, a := k.finishSQL()
		is.Equal(t, "committed", end.What, end.Error)
		is.True(t, a.T >= end.T && a.T < end.T+1000, fmt.Sprint("the advance stops at ", a.T, " just after the end at ", end.T))
		is.True(t, a.T < before+60_000, "far before the end of the advance")

		// A switch of the requests right after the action leaves the statement on the instance that
		// its event names.
		a = k.act(`{"do": "sql", "sql": "select * from u order by k"}`)
		is.Equal(t, "done", a.Events[0].What)
		is.Equal(t, "a", a.Events[0].Instance)
		k.act(`{"do": "client", "instance": "b"}`)
		end, _ = k.finishSQL()
		is.Equal(t, "a", end.Instance)
		is.Equal(t, "served", end.What, end.Error)

		// An empty statement gets the engine's own error.
		k.act(`{"do": "client", "instance": "a"}`)
		e, _ := k.sql("  ")
		is.Equal(t, "failed", e.What)
		is.Equal(t, "s4ql: the text holds no statement", e.Error)
	})

	t.Run("should keep the outcomes of a write apart under the faults of the instance", func(t *testing.T) {
		k := served(t, 6)
		e, _ := k.sql("create table t (k integer primary key) strict, without rowid")
		is.Equal(t, "committed", e.What, e.Error)

		// While the connection to S3 hangs, the write waits, and is not committed at its timeout.
		k.act(`{"do": "hangNetwork", "instance": "a", "on": true}`)
		a := k.act(`{"do": "sql", "sql": "insert into t values (1)"}`)
		is.Equal(t, "done", a.Events[0].What)
		a = k.advance(10_000)
		for _, e := range a.Events {
			is.True(t, e.Caller != "box" || e.What == "started", "the write waits for S3")
		}
		e, _ = k.finishSQL()
		is.Equal(t, "not_committed", e.What, e.Error)
		k.act(`{"do": "hangNetwork", "instance": "a"}`)

		// A crashed instance does not take the statement.
		k.act(`{"do": "crash", "instance": "a"}`)
		e, _ = k.sql("insert into t values (2)")
		is.Equal(t, "down", e.What)
		k.act(`{"do": "restart", "instance": "a"}`)

		// The other instance refuses it while a holds the lease.
		k.act(`{"do": "client", "instance": "b"}`)
		e, _ = k.sql("insert into t values (3)")
		is.Equal(t, "refused", e.What, e.Error)
		e, _ = k.sql("select * from t order by k")
		is.Equal(t, "refused", e.What, e.Error)
	})

	t.Run("should give the same events and hash in a session as a batch run with the same statements", func(t *testing.T) {
		schedule := `[{"at": 50000, "do": "sql", "sql": "create table t (k integer primary key) strict, without rowid"},
			{"at": 52000, "do": "sql", "sql": "insert into t values (1)"},
			{"at": 54000, "do": "hangNetwork", "instance": "a", "on": true}, {"at": 54100, "do": "sql", "sql": "insert into t values (2)"},
			{"at": 70000, "do": "hangNetwork", "instance": "a"}, {"at": 90000, "do": "sql", "sql": "select * from t order by k"},
			{"at": 92000, "do": "sql", "sql": "insert into barcodes values (1)"}, {"at": 92000, "do": "sql", "sql": "drop table t"}]`
		settings := `"seed": 2, "instances": 2, ` + pageSettings
		res := run(t, &simulator.Engine{}, `{`+settings+`, "end": 120000, "schedule": `+schedule+`}`)
		l, _ := replay(t, `{`+settings+`}`, res.Request.Schedule, 120_000)
		is.Equal(t, res.Hash, l.last.Hash)
		is.EqualSlice(t, eventLines(t, res.Events), eventLines(t, l.events))
		is.True(t, res.Summary.Calls["sql committed"] >= 2, fmt.Sprint(res.Summary.Calls))
	})

	t.Run("should refuse a statement longer than its limit", func(t *testing.T) {
		k := startLive(t, `{`+pageSettings+`}`)
		body, err := json.Marshal(simulator.Action{Do: "sql", SQL: "select '" + strings.Repeat("é", 1000) + "'"})
		is.NotError(t, err)
		a := k.try("act", string(body))
		is.Equal(t, "sql has 1009 characters, and may have at most 1000", a.Error)
		a = k.try("act", `{"do": "write", "instance": "a", "sql": "select 1"}`)
		is.Equal(t, "write takes no sql", a.Error)
		a = k.try("act", `{"do": "sql", "instance": "a", "sql": "select 1"}`)
		is.True(t, a.Error != "", "a statement goes where the requests go")
		a = k.try("advance", `{"by": 1, "until": "later"}`)
		is.Equal(t, `until is "later", and must be sql or missing`, a.Error)
	})

	t.Run("should take the deepest DEFAULT that a statement of the box holds, and compute it on another instance and after a restart", func(t *testing.T) {
		k := served(t, 3)

		// A sum of ones is one node deeper for each +, and the statement is as long as the box takes,
		// or one character shorter. The default is beside the key, so that an insert computes it.
		prefix, suffix := "create table t(k int primary key,v int default(", "))strict,without rowid"
		n := (1000 - len(prefix) - len(suffix) - 1) / 2
		src := prefix + "1" + strings.Repeat("+1", n) + suffix
		is.True(t, len(src) > 1000-2, fmt.Sprint(len(src)))
		e, _ := k.sql(src)
		is.Equal(t, "committed", e.What, e.Error)
		e, _ = k.sql("insert into t(k) values (1)")
		is.Equal(t, "committed", e.What, e.Error)

		// b replays the log into its cache, and takes over when a crashes.
		k.act(`{"do": "crash", "instance": "a"}`)
		k.advance(60_000)
		k.act(`{"do": "client", "instance": "b"}`)
		e, _ = k.sql("insert into t(k) values (2)")
		is.Equal(t, "committed", e.What, e.Error)

		// a reads the table from its cache when it starts again, and takes over when b crashes.
		k.act(`{"do": "restart", "instance": "a"}`)
		k.advance(10_000)
		k.act(`{"do": "crash", "instance": "b"}`)
		k.advance(60_000)
		k.act(`{"do": "client", "instance": "a"}`)
		e, _ = k.sql("insert into t(k) values (3)")
		is.Equal(t, "committed", e.What, e.Error)

		e, _ = k.sql("select k, v from t order by k")
		is.Equal(t, "served", e.What, e.Error)
		sum := fmt.Sprint("integer:", n+1)
		is.EqualSlice(t, []string{"integer:1 " + sum, "integer:2 " + sum, "integer:3 " + sum}, values(e.Rows))
	})

	t.Run("should cut long text and blob cells and cap the rows of a select while counting them all", func(t *testing.T) {
		k := served(t, 7)

		e, _ := k.sql("create table big (k integer primary key, v text, b blob) strict, without rowid")
		is.Equal(t, "committed", e.What, e.Error)

		exactText, longText := strings.Repeat("é", 200), strings.Repeat("é", 201)
		exactBlob, longBlob := strings.Repeat("ab", 200), strings.Repeat("ab", 201)
		e, _ = k.sql(fmt.Sprintf("insert into big values (1, '%s', x'%s')", exactText, exactBlob))
		is.Equal(t, "committed", e.What, e.Error)
		e, _ = k.sql(fmt.Sprintf("insert into big values (2, '%s', x'%s')", longText, longBlob))
		is.Equal(t, "committed", e.What, e.Error)

		e, _ = k.sql("select v, b from big order by k")
		is.Equal(t, "served", e.What, e.Error)
		is.Equal(t, 2, e.Count)
		is.Equal(t, 2, len(e.Rows))
		is.Equal(t, exactText, e.Rows[0][0].Value)
		is.True(t, !e.Rows[0][0].Cut, "200-rune text is not cut")
		is.Equal(t, exactBlob, e.Rows[0][1].Value)
		is.True(t, !e.Rows[0][1].Cut, "200-byte blob is not cut")
		is.Equal(t, exactText, e.Rows[1][0].Value)
		is.True(t, e.Rows[1][0].Cut, ">200-rune text is cut")
		is.Equal(t, exactBlob, e.Rows[1][1].Value)
		is.True(t, e.Rows[1][1].Cut, ">200-byte blob is cut")

		e, _ = k.sql("create table many (k integer primary key) strict, without rowid")
		is.Equal(t, "committed", e.What, e.Error)
		for i := 1; i <= 51; i++ {
			e, _ = k.sql(fmt.Sprintf("insert into many values (%d)", i))
			is.Equal(t, "committed", e.What, e.Error)
		}

		e, _ = k.sql("select k from many order by k")
		is.Equal(t, "served", e.What, e.Error)
		is.Equal(t, 51, e.Count)
		is.Equal(t, 50, len(e.Rows))
		is.Equal(t, "1", e.Rows[0][0].Value)
		is.Equal(t, "50", e.Rows[49][0].Value)
	})
}
