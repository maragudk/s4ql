# Review of pull request #323: `default (expression)` on a column

Reviewed on 2026-12-04, at commit `a7d24e16` of `origin/default-expression`, against `origin/main`. Nothing on the branch was changed and nothing was pushed. Every finding below was produced by running something, unless it is marked as read only.

## Verdict

**Merge as it is.** I found no wrong answer, no broken rule that is not already written down as a known gap, and no hole in the format. There are four gaps in the tests, none of which hides a fault that I could find with a check of my own, and a list of minor points.

## The format's new part, judged as a format

- The comments of `commit.proto` and the reader agree. Every rule that a comment states (a kind, an operator, and a function that the reader knows, the number and the types of the operands, the type of the tree against its column, 100 deep, 10,000 nodes, no NULL, NaN, or infinity inside a tree) is enforced by one check, `checkExpression` with `checkKnown`, which the writer, the reader of a commit object, and the reader of the cache all go through. An independent validator of my own, written from the comments alone, agreed with the reader on 300,000 mutated byte strings: 55,968 were accepted, all of them valid by my validator, all accepted by the writer's check, and all computed by the engine without an internal error.
- Hostile bytes fail closed. A chain of negations 2 to 100 deep is taken, 101 to 150 deep is refused by `checkExpression` as `deeper than 100`, and 151 and deeper is refused by the decoder's recursion limit (`RecursionLimit: 2*MaxExpressionDepth + 100`). A million operands are refused by their count. The old default of the drafts, a value in field 4, is refused.
- The rule "a stored operator or function never changes its meaning" holds against a change of the mapping between the enumeration and the engine (every such planted fault was caught). Against a change of the evaluator itself it rests on the tests of `internal/expr` against SQLite, not on `TestDefault_meanings`, which is a pin of about 45 examples (see gap 1).

## Findings of the first rank: wrong answer, broken rule, hole in the format

None.

## Findings of the second rank: gaps in the tests

### 1. `TestDefault_meanings` does not see three changes of meaning

- **What I did:** planted, one at a time, in `internal/expr/expr.go`: the right operand computed before the left (M1, which changes which of two errors a default gives), a product equal to the smallest integer treated as an overflow (M2), and `lower` of a text exactly as long as the length limit allowed (M5).
- **What happened:** `TestDefault_meanings`, `TestStoredDefault`, `TestEngine_defaultExpressions`, `TestPair_defaults`, and the root package's `TestDefaults` all passed with each of the three. The tests of `internal/expr` caught each (`TestDifferential`, `TestBound_Eval*`, `TestHegel_cases`, `FuzzExpr`), and so did my scratch tests.
- **What it means:** the meaning of a stored tree is guarded by the evaluator's comparison with SQLite 3.54.1, which is a sound guard as long as that pin stands. The test that the pull request presents as the guard of the stored meaning is by example, and would let a deliberate change of the evaluator through at a spot that it does not pin, such as on the day the pinned SQLite changes. A later reader of the log would then compute another default than the writer meant, without an error.
- **What would close it:** pins for the order of two failing operands (`(9223372036854775807 + 1) + (1 / 0)` against `(1 / 0) + (9223372036854775807 + 1)`), for `-9223372036854775807 - 1` and `4611686018427387904 * -2`, and for `lower` and `hex` at the limit and one byte past it. Or a sentence in the test's comment that the evaluator's own tests are the guard and that this test pins the mapping.

### 2. No generated check writes a default that is an expression

- The generated workload of `stmttest` writes no `default (expression)`, so `TestDifferential`, `TestSimulation`, and the planted bugs of the simulations never run one. The roadmap and `docs/todo/default-expressions.md` say so ("the generated checks are not done"). Everything that judges default expressions on the branch is hand-written, plus the seeds of the fuzzed pair.
- My own generator of typed expressions with its own evaluator (appendix A) ran 4,000 seeds: 3,364 tables created on both sides, 37,019 inserts compared exactly with SQLite (values, types, `returning`, error code and message), 6,649 inserts whose default fails by my evaluator and gave s4ql's error with the same column, kind, and operator, 64 cases of `string or blob too big` on both sides, and 0 differences. It restarts on the cache and from an empty cache in the middle of each seed. It is about 600 lines and could become the generated check.

### 3. "Once for each row" cannot be judged

- **Planted (F10):** the default computed once per statement and kept for every row. Nothing catches it, because an insert has one row today. The builder lists this as open. The roadmap's sentence "computes the default once for each row" is therefore a statement about code that no test can tell from its opposite until an insert takes several rows or a default is not deterministic (`randomblob`). It should be judged when either arrives, and the todo should say so by name.

### 4. The engine pair's excuse does not ask SQLite where s4ql's own reading says a default fails

- `pair.checkDefault` in the engine's tests reads the text of the default through s4ql's own pass (`stmttest.DefaultExpression`) and decides by the rule (`stmttest.DefaultFailure`) whether the default fails. Where it does, SQLite is not run. A fault in the pass that turns a default that is fine into one that "fails" would be excused on both sides.
- I found no such fault: my evaluator shares no code with the pass or the rule, and agreed on all 6,649 failing inserts and all 37,019 others. The gap is narrow: the excuse could run SQLite anyway and require that SQLite's answer is NULL, a real, or a value that the rule names as refused (an overflow gives a real in SQLite, a division by zero NULL), which would tie the excuse to SQLite's result.

## Minor

1. **A syntax error after a default that is not constant.** `create table t (k int primary key, v int default (k), w int default (1 +)) strict, without rowid` gives `near ")": syntax error` in s4ql and `default value of column [v] is not constant` in SQLite. It is written down as a known gap in `docs/todo/default-expressions.md` (line 77), of the same kind as `duplicate column name`. A caller sees another message of SQLite's with the same code 1. Both are errors.
2. **The comment on `Operator` in `commit.proto`** lists "text longer than the length limit of the instance that computes it" among the errors "where s4ql refuses SQLite's answer". It is SQLite's own answer (`string or blob too big`, 18), and it comes also where no text is longer than the limit: `lower` of a text exactly as long as the limit, and `hex` of more than half the limit, as in SQLite. The code is right and the comment is loose.
3. **The reader takes Protocol Buffers that the writer never writes.** An earlier member of the `oneof` is dropped also when it holds an unknown operator (`operation{operator: 99}` followed by `literal: 7` reads as the literal 7), an operation split into two fragments is merged, and an operator written as the varint 2^32 + 1 reads as `OPERATOR_NEGATE`. All three are how Protocol Buffers reads, and the tree that results is checked in full. A later reader sees a valid tree. Nothing to fix unless the format is to promise canonical bytes.
4. **`checkKnown` walks before the depth is checked.** Hostile bytes are walked to about 150 levels by `checkKnown` before `checkExpression` refuses them at 101. That is safe natively and in the browser (measured in headless Chromium: all depths to 400 handled, the walk itself overflows only beyond 700). The writer's side is safe only because the statement pass bounds the tree first; `MarshalExpression` on a tree built in Go of unbounded depth would recurse unbounded. No caller does that.
5. **The cache's statement and the length limit.** The tree is kept as hexadecimal digits, so a default takes about twice its bytes in the cache's `create table`. Under a limit of 1000, a statement of 560 bytes with one default of 480 characters is refused as `the table t, whose statement in the cache is longer than the length limit`, before anything is written. At the default limit this needs a default of hundreds of megabytes. An instance that replays with a lower limit than the writer's stops with `the log is broken: invalid: ... statement in the cache is 4155 bytes, where the limit is 1000`, which blames the log for a setting. The class exists since slice 11; the doubling makes it a little likelier.
6. **`parseDefault` compares the bytes written again with the bytes read** (`written == sql`). That ties the cache's readability to the determinism of the marshalling. If a new version of the library ordered the bytes differently, every cache would be refused loudly at the open, and rebuilt. Loud, so acceptable.
7. **The refusal of a tree 101 deep** carries its whole path in the message, about 2.5 KB.
8. **The old default in field 4** is refused "as newer", which is the wrong word for an older draft. Drafts break freely, so it does not matter.
9. **The count of arguments comes before "not constant".** `create table t (..., v int default (?))` with no argument gives s4ql's `wrong number of arguments`, and SQLite's `not constant` at the prepare. This follows the roadmap's order (text, arguments, instance), and `database/sql` checks the count itself before the driver sees the statement. No action.

## The cache's encoding: recommendation

**Keep the tree in the table's own `create table`.** I could not break it:

- Every byte value, 0 to 255, in a text and in a blob inside a tree, survives create, restart on the cache, and replay into an empty cache.
- A default of the user that looks like the encoding cannot be confused with it in either direction: a text literal is written quoted, a blob literal starts with `x'`, and `parseDefault` requires the exact prefix `abs(-9223372036854775808) || x'`, lower-case digits, and that the tree written again gives the same text.
- Drop and a new table of the same name, with another default, with none, and inside a transaction that rolls back: the new table has the new default each time. The default lives in the table's own row of `sqlite_schema`, so there is no second place that can stay behind.
- A write of the cache that left a column out would not store a wrong value silently: for a `not null` column SQLite would compute `abs(-9223372036854775808)` and fail with `integer overflow`. The cache names every column in its inserts (read, `cache.go`), so the default is never computed.
- The length boundary under a limit of 1000: 122 tables taken and 98 refused across the sweep, each refusal before the commit object, the instance usable afterwards, restart and replay equal.
- An older layout is refused with `ErrCacheVersion` (the builder's test; I did not repeat it).
- "Never ahead of S3": the length of the cache's statement is checked before the commit object is written, and a refused `create table` leaves no commit object and no table in the cache (`TestReviewCreate`, in and out of a transaction).

A table of its own for defaults would avoid the doubling against the length limit and the dependence on deterministic marshalling. It would add a second place to keep in step on create, drop, and rollback, and a wider check of a foreign cache. The current place removes that whole class by construction, which is worth more than what the side table would gain.

## Planted faults

35 faults, one at a time, each restored before the next. 31 caught, 4 not caught by the tests of defaults.

| Fault | Where | Result |
|---|---|---|
| F1a depth bound refuses 100 | `format/check.go` | caught: `TestUnmarshalDefault`, `TestCommitWriter` |
| F1b depth bound takes 101 | `format/check.go` | caught: `TestUnmarshalDefault`, `TestCommitReader`, `TestCommitWriter` |
| F2a node bound refuses 10,000 | `format/check.go` | caught: the same three |
| F2b node bound takes 10,001 | `format/check.go` | caught: the same three |
| F8 `lower` takes a blob | `format/check.go` | caught: `TestCommitReader` |
| F34 type of a tree not held to its column | `format/check.go` | caught: `TestUnmarshalDefault`, `TestCommitReader` |
| F37 a real result only if the first operand is real | `format/check.go` | caught: `TestCommitReader`, `TestCommitSamples`, `TestCommitWriter`, `FuzzCommitWriter` seeds |
| F38 `UnmarshalDefault` without `checkKnown` | `format/check.go` | caught: `TestUnmarshalDefault`, `TestDefaultSQL` |
| F3a pass refuses depth 100 | `stmt/recognize.go` | caught: `TestCheck` |
| F3b pass takes depth 101 | `stmt/recognize.go` | caught: `TestCheck` |
| F4a pass refuses 10,000 nodes | `stmt/recognize.go` | caught: `TestCheck` |
| F4b pass takes 10,001 nodes | `stmt/recognize.go` | caught: `TestCheck` |
| F21 pass takes `strftime` in a default | `stmt/recognize.go` | caught: `TestRecognize_defaultFunctions`, `TestCheck` |
| F39 pass takes a column in a default as constant | `stmt/recognize.go` | caught: `TestCheck` (6 subtests) |
| T1 `TypeOf` alone: integer + real is an integer | `stmt/stmt.go` | caught: `TestTypeOf`, `TestCheck`, `TestEngine_defaultExpressions` |
| F5 ADD and SUBTRACT swapped | `engine/default.go` | caught: `TestStoredDefault`, `TestDefault_meanings`, `TestEngine_defaultExpressions` |
| F6 MULTIPLY read back as divide | `engine/default.go` | caught: the same and `TestDefaults` |
| F6b MULTIPLY written as ADD | `engine/default.go` | caught: driver check `TestPair`, `FuzzSequence` seed |
| F7 `lower` and `hex` swapped | `engine/default.go` | caught: `TestStoredDefault`, `TestDefault_meanings`, `TestEngine_defaultExpressions`, `TestPair_defaults` |
| F11 defaults computed in reverse order of the table | `engine` | caught: `TestEngine_defaultExpressions`, `TestPair_defaults`, `TestDefaults` |
| F13 `NOT NULL` before the defaults | `engine` | caught: `TestEngine_defaultExpressions`, `TestPair_defaults` |
| F13b defaults before the refusal of a type | `engine` | caught: the same |
| F15 a literal alone sent through the tree path | `engine` | caught: `TestEngine_defaults` (8 subtests) |
| F28 default computed without the length limit | `engine` | caught: `TestEngine_defaultExpressions`, `TestPair_defaults` |
| F9a canonical check of the tree removed | `core/default.go` | caught: `TestDefaultSQL` |
| F9b tree in upper-case digits | `core/default.go` | caught: `TestDefaultSQL`, `TestOpen_cache_defaults` |
| F9c a text literal kept as the tree encoding | `core/default.go` | caught: `TestDefaultSQL`, `TestTx_CreateTable_defaults`, `TestOpen_cache_defaults` |
| F20 prefix not checked in `parseDefault` | `core/default.go` | caught: `TestDefaultSQL`, `TestOpen_cache_foreign`, `TestTx_CreateTable_defaults` |
| F31 -0.0 inside a tree made 0.0 | `core/default.go` | caught: `TestTx_CreateTable_defaults` |
| F14 a looked-up table kept after a change of the schema | `core/cache.go` | caught: `TestOpen_cache_foreign` (no test of defaults) |
| F25 message of a default's error not set | `errors.go` | caught: `TestDefaults`; driver check `TestPair`, `FuzzSequence` seed |
| **F10 default computed once per statement** | `engine` | **not caught** (one row per insert) |
| **M1 right operand computed first** | `expr/expr.go` | **not caught** by the tests of defaults; caught by `internal/expr` |
| **M2 a product equal to the smallest integer overflows** | `expr/expr.go` | **not caught** by the tests of defaults; caught by `internal/expr` |
| **M5 `lower` of a text as long as the limit allowed** | `expr/expr.go` | **not caught** by the tests of defaults; caught by `internal/expr` |

The typing lives in three places (`functions` in `format`, `stmt.TypeOf`, the evaluator). No single test ties them, but a change of one alone is caught each time (F8, F37, T1), and 200,000 trees of my generator that are valid by the format, among them shapes that the pass never writes, such as the negation of a literal, were all computed by the engine to the value of my evaluator.

## What was checked and found sound

- **Values, types, and errors against SQLite:** the differential of gap 2, and about 170 hand-written forms on nullable and `not null` columns (`TestReviewForms`): each the same as SQLite, refused by s4ql as not supported, or the same error.
- **The order of errors of an insert** (`TestReviewOrder`, 40 statements, in autocommit and inside a transaction, 80 runs, all equal to SQLite in code, message, rows, and `changes`): the count of values and the names first, then a value of another type, the defaults, `NOT NULL`, the length of the record, `UNIQUE`; also with `on conflict do nothing`, `do update`, `returning`, a key that takes its default, and an explicit `null` that is not replaced.
- **`create table` that fails or does nothing** (`TestReviewCreate`, 16 statements, in autocommit and inside a transaction): `table e already exists`, `there is already an index named x`, `if not exists` with a default that would fail, `not constant` in the order of the text with `duplicate column name`, the refusals of s4ql. None writes a commit object, none changes the cache, and the state equals SQLite's afterwards. A default of 10,001 nodes writes nothing.
- **Replay and instances:** `TestReviewAnnotation` writes a table through the core whose trees differ from the text of the annotation. After a restart on the cache and after a replay into an empty cache the engine computes from the trees (3, `C3A9tree`, 3.5). No production code reads the annotation (`annotate` only writes).
- **The depth of 100, also in the browser:** `make check-browser` passes. In headless Chromium, through `make test-browser`: chains from raw bytes of every depth 2 to 400 give 99 taken, 50 refused by the check, 250 refused by the decoder, as natively; and through the simulator's SQL box a default of 100 additions, `lower` of 99 concatenations, and a negated balanced sum of 120 literals are created, computed by an insert, and read, and 101 additions are refused.
- **What a caller of `database/sql` sees:** the error of a default names the column and keeps its kind for `errors.Is` (`TestDefaults`; F25 shows that the message is pinned in the driver and in the driver check).
- **The driver check** (`internal/sqlite/crosscheck`, its own module): `TestPair` and the seeds of `FuzzSequence` pass, and catch F6b and F25.
- **Package runs at the reviewed commit:** `internal/format`, `internal/sql/stmt`, `internal/core` in full once (90 s), the engine's tests of defaults, and the root package's: all pass.

## What was not checked

- The builder's long runs (`TestDifferential` at 400 sequences, `TestSimulation`, the planted bugs of the simulations, the 90-second fuzz runs) were not repeated, by the brief.
- The largest default at the default limit of 10^9: only its analogue under a limit of 1000 to 1200.
- The fuzz tests were read, not run beyond their seeds. `FuzzCommitReader` mutates bytes and cannot be expected to reach the node bound or a valid deep tree, because of the nested lengths; `FuzzCommitWriter` builds trees to depth 4. Both bounds are covered by hand-written tests at the bound and one past it.
- The cache of an older layout: I relied on the builder's test of `ErrCacheVersion`.
- The whole of `make test-browser`: only my two scratch tests ran in the browser.
- The table `o` of `TestReviewOrder` (a default that s4ql fails and SQLite computes) was set up and not used there; the differential covers the case.

## Appendix: the scratch tests

They ran as files of the test packages named, beside the helpers of the branch (`newDuo`, `instance`, `oracle`, `readLog`). They are removed from the worktree.

### A. The differential with its own generator and evaluator (package engine_test)

```go
package engine_test

// A scratch test of the review of pull request #323. Not to be committed.

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
)

// rnode is a node of an expression of the review's own generator, with its own evaluation, which
// shares nothing with the engine.
type rnode struct {
	// kind: "int", "real", "text", "blob" for literals; "neg", "+", "-", "*", "/", "||", "lower", "hex".
	kind string
	i    int64
	r    float64
	s    string // text of a text literal, or the bytes of a blob literal
	src  string // the spelling of a literal
	kids []*rnode
	// paren asks for parentheses around the node where it is an operand.
	paren bool
}

type rfail struct {
	kind string // "overflow", "zero", "notfinite", "toolong"
	op   string
}

type rvalue struct {
	typ string // "int", "real", "text", "blob"
	i   int64
	r   float64
	s   string
}

func (n *rnode) typ() string {
	switch n.kind {
	case "int", "real", "text", "blob":
		return n.kind
	case "neg":
		return n.kids[0].typ()
	case "+", "-", "*", "/":
		if n.kids[0].typ() == "int" && n.kids[1].typ() == "int" {
			return "int"
		}
		return "real"
	}
	return "text"
}

func prec(n *rnode) int {
	switch n.kind {
	case "+", "-":
		return 1
	case "*", "/":
		return 2
	case "||":
		return 3
	case "neg":
		return 4
	}
	return 5
}

func (n *rnode) text() string {
	switch n.kind {
	case "int", "real", "text", "blob":
		return n.src
	case "neg":
		k := n.kids[0]
		if prec(k) < 5 {
			return "-(" + k.text() + ")"
		}
		return "-" + k.text()
	case "lower", "hex":
		return n.kind + "(" + n.kids[0].text() + ")"
	}
	l, r := n.kids[0], n.kids[1]
	ls, rs := l.text(), r.text()
	if prec(l) < prec(n) || l.paren && prec(l) < 4 {
		ls = "(" + ls + ")"
	}
	if prec(r) <= prec(n) || r.paren && prec(r) < 4 {
		rs = "(" + rs + ")"
	}
	return ls + " " + n.kind + " " + rs
}

func (n *rnode) depth() int {
	d := 0
	for _, k := range n.kids {
		d = max(d, k.depth())
	}
	return d + 1
}

// value of the node by the review's own rules: SQLite's value, or the failure that s4ql gives, the
// first in the order of evaluation, left to right, operands first.
func (n *rnode) value(limit int) (rvalue, *rfail) {
	switch n.kind {
	case "int":
		return rvalue{typ: "int", i: n.i}, nil
	case "real":
		return rvalue{typ: "real", r: n.r}, nil
	case "text":
		return rvalue{typ: "text", s: n.s}, nil
	case "blob":
		return rvalue{typ: "blob", s: n.s}, nil
	}
	var vs []rvalue
	for _, k := range n.kids {
		v, f := k.value(limit)
		if f != nil {
			return rvalue{}, f
		}
		vs = append(vs, v)
	}
	switch n.kind {
	case "neg":
		if vs[0].typ == "int" {
			if vs[0].i == math.MinInt64 {
				return rvalue{}, &rfail{"overflow", "-"}
			}
			return rvalue{typ: "int", i: -vs[0].i}, nil
		}
		return rvalue{typ: "real", r: -vs[0].r}, nil
	case "lower":
		if limit > 0 && len(vs[0].s) > limit {
			return rvalue{}, &rfail{"toolong", "lower"}
		}
		b := []byte(vs[0].s)
		for i, c := range b {
			if c >= 'A' && c <= 'Z' {
				b[i] = c + 32
			}
		}
		return rvalue{typ: "text", s: string(b)}, nil
	case "hex":
		if limit > 0 && 2*len(vs[0].s) > limit {
			return rvalue{}, &rfail{"toolong", "hex"}
		}
		return rvalue{typ: "text", s: strings.ToUpper(fmt.Sprintf("%x", vs[0].s))}, nil
	case "||":
		if limit > 0 && len(vs[0].s)+len(vs[1].s) > limit {
			return rvalue{}, &rfail{"toolong", "||"}
		}
		return rvalue{typ: "text", s: vs[0].s + vs[1].s}, nil
	}
	a, b := vs[0], vs[1]
	if a.typ == "int" && b.typ == "int" {
		x, y := a.i, b.i
		var z int64
		switch n.kind {
		case "+":
			z = x + y
			if (y > 0 && z < x) || (y < 0 && z > x) {
				return rvalue{}, &rfail{"overflow", "+"}
			}
		case "-":
			z = x - y
			if (y > 0 && z > x) || (y < 0 && z < x) {
				return rvalue{}, &rfail{"overflow", "-"}
			}
		case "*":
			if x != 0 && y != 0 {
				z = x * y
				if z/y != x || (x == -1 && y == math.MinInt64) || (y == -1 && x == math.MinInt64) {
					return rvalue{}, &rfail{"overflow", "*"}
				}
			}
		case "/":
			if y == 0 {
				return rvalue{}, &rfail{"zero", "/"}
			}
			if x == math.MinInt64 && y == -1 {
				return rvalue{}, &rfail{"overflow", "/"}
			}
			z = x / y
		}
		return rvalue{typ: "int", i: z}, nil
	}
	x, y := a.r, b.r
	if a.typ == "int" {
		x = float64(a.i)
	}
	if b.typ == "int" {
		y = float64(b.i)
	}
	var z float64
	switch n.kind {
	case "+":
		z = x + y
	case "-":
		z = x - y
	case "*":
		z = x * y
	case "/":
		if y == 0 {
			return rvalue{}, &rfail{"zero", "/"}
		}
		z = x / y
	}
	if math.IsInf(z, 0) || math.IsNaN(z) {
		return rvalue{}, &rfail{"notfinite", n.kind}
	}
	return rvalue{typ: "real", r: z}, nil
}

type rgen struct {
	long bool
	r *rand.Rand
}

var rInts = []string{"0", "1", "2", "3", "7", "10", "255", "65536", "2147483647", "2147483648", "4294967296", "9223372036854775807", "9223372036854775806", "4611686018427387904", "3037000500", "1000000007"}
var rReals = []string{"0.0", "1.0", "1.5", "0.5", ".5", "5.", "2.5e0", "1e308", "1.7976931348623157e308", "5e-324", "1e-320", "3.0", "0.1", "0.2", "1e15", "9007199254740993.0", "1E2", "0.30000000000000004", "9223372036854775808.0", "123456789012345678901234567890.0"}
var rTexts = []string{"", "a", "A", "AbC", "it's", "ÆØÅ", "ß", "İ", "Z z", "0", "m_", "\t", "%", "ABCDEFGHIJKLMNOPQRSTUVWXYZ", "x'00'", "日本語", "a\"b", "--", "/*", "é"}
var rBlobs = []string{"", "00", "ff", "00FF", "aBcD", "0123456789abcdef", "c3", "ffff", "00000000", "414243"}

func (g *rgen) pick(ss []string) string { return ss[g.r.IntN(len(ss))] }

func (g *rgen) literal(typ string) *rnode {
	switch typ {
	case "int":
		s := g.pick(rInts)
		if g.r.IntN(12) == 0 {
			return &rnode{kind: "int", i: math.MinInt64, src: "-9223372036854775808"}
		}
		i, _ := strconv.ParseInt(s, 10, 64)
		if g.r.IntN(5) == 0 {
			return &rnode{kind: "int", i: -i, src: "-" + s}
		}
		return &rnode{kind: "int", i: i, src: s}
	case "real":
		s := g.pick(rReals)
		r, _ := strconv.ParseFloat(s, 64)
		if g.r.IntN(5) == 0 {
			return &rnode{kind: "real", r: -r, src: "-" + s}
		}
		return &rnode{kind: "real", r: r, src: s}
	case "text":
		s := g.pick(rTexts)
		if g.long && g.r.IntN(4) == 0 {
			s = strings.Repeat("Ab", 50+g.r.IntN(150))
		}
		return &rnode{kind: "text", s: s, src: "'" + strings.ReplaceAll(s, "'", "''") + "'"}
	}
	s := g.pick(rBlobs)
	b := make([]byte, len(s)/2)
	for i := range b {
		v, _ := strconv.ParseUint(s[2*i:2*i+2], 16, 8)
		b[i] = byte(v)
	}
	x := "x"
	if g.r.IntN(3) == 0 {
		x = "X"
	}
	return &rnode{kind: "blob", s: string(b), src: x + "'" + s + "'"}
}

// expr of the type, at most depth deep.
func (g *rgen) expr(typ string, depth int) *rnode {
	if depth <= 1 || g.r.IntN(5) == 0 {
		return g.literal(typ)
	}
	paren := g.r.IntN(3) == 0
	switch typ {
	case "int":
		if g.r.IntN(6) == 0 {
			k := g.expr("int", depth-1)
			if k.kind == "int" && k.src[0] == '-' {
				return k
			}
			return &rnode{kind: "neg", kids: []*rnode{k}, paren: paren}
		}
		op := []string{"+", "-", "*", "/"}[g.r.IntN(4)]
		return &rnode{kind: op, kids: []*rnode{g.expr("int", depth-1), g.expr("int", depth-1)}, paren: paren}
	case "real":
		if g.r.IntN(6) == 0 {
			k := g.expr("real", depth-1)
			if k.kind == "real" && (k.src[0] == '-' || k.src == "9223372036854775808.0") {
				return k
			}
			return &rnode{kind: "neg", kids: []*rnode{k}, paren: paren}
		}
		op := []string{"+", "-", "*", "/"}[g.r.IntN(4)]
		lt, rt := "real", "real"
		switch g.r.IntN(4) {
		case 0:
			lt = "int"
		case 1:
			rt = "int"
		}
		return &rnode{kind: op, kids: []*rnode{g.expr(lt, depth-1), g.expr(rt, depth-1)}, paren: paren}
	case "text":
		if g.long && g.r.IntN(2) == 0 {
			return &rnode{kind: "hex", kids: []*rnode{g.expr("text", depth-1)}}
		}
		switch g.r.IntN(4) {
		case 0:
			return &rnode{kind: "lower", kids: []*rnode{g.expr("text", depth-1)}}
		case 1:
			at := "text"
			if g.r.IntN(2) == 0 {
				at = "blob"
			}
			return &rnode{kind: "hex", kids: []*rnode{g.expr(at, depth-1)}}
		}
		return &rnode{kind: "||", kids: []*rnode{g.expr("text", depth-1), g.expr("text", depth-1)}, paren: paren}
	}
	return g.literal("blob")
}

type rcolumn struct {
	name    string
	typ     string // int, real, text, blob
	decl    string
	notNull bool
	key     bool
	dflt    *rnode // nil for none
	// literal reports whether the default is declared without parentheses.
	literal bool
}

func rvalueText(v rvalue) string {
	switch v.typ {
	case "int":
		return fmt.Sprint(v.i)
	case "real":
		r := v.r
		if r == 0 {
			r = 0 // a column holds 0.0 for -0.0
		}
		return realText(r)
	case "text":
		return strconv.Quote(v.s)
	}
	return blobText([]byte(v.s))
}

var rKinds = map[string]error{"overflow": expr.ErrOverflow, "zero": expr.ErrDivisionByZero, "notfinite": expr.ErrNotFinite}

// TestReviewDifferential runs random defaults of the accepted grammar against SQLite and against the
// review's own evaluation.
func TestReviewDifferential(t *testing.T) {
	seeds := 300
	if s := os.Getenv("REVIEW_SEEDS"); s != "" {
		seeds, _ = strconv.Atoi(s)
	}
	first := 0
	if s := os.Getenv("REVIEW_FIRST"); s != "" {
		first, _ = strconv.Atoi(s)
	}
	refusals := map[string]int{}
	stats := map[string]int{}
	differences := 0
	diff := func(format string, args ...any) {
		differences++
		if differences <= 40 {
			t.Errorf(format, args...)
		}
	}
	for seed := first; seed < first+seeds; seed++ {
		g := &rgen{r: rand.New(rand.NewPCG(uint64(seed), 77))}
		limit := 0
		if seed%4 == 3 {
			limit = 1000 + g.r.IntN(200)
			g.long = true
		}
		d := newDuo(t, limit)
		types := []string{"int", "real", "text", "blob"}
		decls := map[string][]string{"int": {"int", "integer"}, "real": {"real"}, "text": {"text"}, "blob": {"blob"}}
		var cols []*rcolumn
		n := 2 + g.r.IntN(4)
		keyAt := g.r.IntN(n)
		for c := range n {
			col := &rcolumn{name: fmt.Sprint("c", c), typ: types[g.r.IntN(4)], key: c == keyAt}
			if col.key {
				col.typ = types[g.r.IntN(3)]
			}
			col.decl = decls[col.typ][g.r.IntN(len(decls[col.typ]))]
			col.notNull = g.r.IntN(3) == 0
			switch g.r.IntN(10) {
			case 0:
			case 1:
				col.dflt = g.literal(col.typ)
				col.literal = true
			default:
				col.dflt = g.expr(col.typ, 1+g.r.IntN(8))
			}
			cols = append(cols, col)
		}
		var defs []string
		for _, c := range cols {
			def := c.name + " " + c.decl
			if c.key {
				def += " primary key"
			}
			if c.notNull {
				def += " not null"
			}
			if c.dflt != nil {
				if c.literal {
					def += " default " + c.dflt.text()
				} else {
					def += " default (" + c.dflt.text() + ")"
				}
			}
			defs = append(defs, def)
		}
		create := "create table t (" + strings.Join(defs, ", ") + ") strict, without rowid"
		got := d.i.execValues(create, nil)
		if got.err == "not supported" {
			refusals[strings.Split(got.message, " (at offset")[0]]++
			continue
		}
		want := d.o.run(t, create)
		if got.String() != want.String() {
			diff("seed %v: %v\n  s4ql   %v %v\n  SQLite %v", seed, create, got, got.message, want)
			continue
		}
		if got.err != "" {
			stats["create fails as in SQLite: "+got.err]++
			continue
		}
		stats["tables"]++
		key := 100
		insert := func(step int) {
			// The columns that the insert gives.
			var names, vals []string
			var out []*rcolumn
			for _, c := range cols {
				give := g.r.IntN(3)
				if c.key && c.dflt == nil {
					give = 1
				}
				switch {
				case give == 0 || step == 99:
					out = append(out, c)
					continue
				case give == 1 && c.key:
					key++
					names = append(names, c.name)
					switch c.typ {
					case "int":
						vals = append(vals, fmt.Sprint(key))
					case "real":
						vals = append(vals, fmt.Sprint(key, ".5"))
					case "text":
						vals = append(vals, fmt.Sprint("'k", key, "'"))
					}
				case give == 1 || c.key:
					names = append(names, c.name)
					vals = append(vals, g.literal(c.typ).src)
				default:
					names = append(names, c.name)
					vals = append(vals, "null")
				}
			}
			if len(names) == 0 {
				// Every column left out is DEFAULT VALUES in SQL, which s4ql does not have, so give one.
				c := cols[len(cols)-1]
				if c.key {
					c = cols[0]
				}
				out = out[:0]
				for _, o := range cols {
					if o != c {
						out = append(out, o)
					}
				}
				names, vals = []string{c.name}, []string{"null"}
			}
			src := "insert into t (" + strings.Join(names, ", ") + ") values (" + strings.Join(vals, ", ") + ")"
			var keyName string
			for _, c := range cols {
				if c.key {
					keyName = c.name
				}
			}
			switch g.r.IntN(5) {
			case 0:
				src += " on conflict (" + keyName + ") do nothing"
			case 1:
				// excluded of a column, into the same column, where one is not the key.
				for _, c := range cols {
					if !c.key {
						src += " on conflict (" + keyName + ") do update set " + c.name + " = excluded." + c.name
						break
					}
				}
			}
			returning := g.r.IntN(2) == 0
			if returning {
				src += " returning *"
			}
			// The review's own expectation: the first default that fails, in the order of the table.
			var fails *rfail
			var failsAt *rcolumn
			for _, c := range out {
				if c.dflt == nil || c.literal || c.dflt.kids == nil {
					continue
				}
				if _, f := c.dflt.value(limit); f != nil {
					fails, failsAt = f, c
					break
				}
			}
			var got answer
			if returning {
				got = d.i.queryValues(src, nil)
			} else {
				got = d.i.execValues(src, nil)
			}
			if got.err == "not supported" {
				refusals["insert: "+strings.Split(got.message, " (at offset")[0]]++
				return
			}
			var want answer
			if fails == nil || fails.kind == "toolong" {
				want = d.o.run(t, src)
			}
			if !returning {
				want.columns, want.rows = "", nil
			}
			switch {
			case fails != nil && fails.kind == "toolong":
				stats["inserts whose default is too long"]++
				if got.err != "18/18: string or blob too big" || want.err != got.err {
					diff("seed %v: %v\n  %v\n  the default of %v is too long in %v\n  s4ql   %v %v\n  SQLite %v", seed, create, src, failsAt.name, fails.op, got, got.message, want)
				}
			case fails != nil:
				stats["inserts whose default fails"]++
				if got.dflt == nil || got.dflt.Column != failsAt.name || !errors.Is(got.dflt.Err, rKinds[fails.kind]) || !strings.Contains(got.message, " in "+fails.op+" in the DEFAULT") {
					diff("seed %v: %v\n  %v\n  the default of %v fails with %v in %v by the review's evaluation\n  s4ql   %v %v\n  SQLite %v", seed, create, src, failsAt.name, fails.kind, fails.op, got, got.message, want)
				}
			default:
				stats["inserts compared with SQLite"]++
				if got.String() != want.String() {
					diff("seed %v: %v\n  %v\n  s4ql   %v %v\n  SQLite %v", seed, create, src, got, got.message, want)
				}
				if got.err == "" && !returning {
					changes, _ := d.o.changes(t)
					if changes != d.i.changes {
						diff("seed %v: %v\n  %v\n  changes: s4ql %v, SQLite %v", seed, create, src, d.i.changes, changes)
					}
				}
				if got.err != "" {
					stats["  of which fail in both: "+strings.Split(got.err, ":")[0]]++
				}
				// The review's own value of each default against the row.
			}
		}
		rowsOf := func() (string, string) {
			order := ""
			for _, c := range cols {
				if c.key {
					order = c.name
				}
			}
			a := d.i.queryValues("select * from t order by "+order, nil)
			b := d.o.run(t, "select * from t order by "+order)
			return strings.Join(a.rows, " ") + a.err, strings.Join(b.rows, " ") + b.err
		}
		func() {
			defer func() {
				if r := recover(); r != nil {
					if _, ok := r.(stopSeed); !ok {
						panic(r)
					}
					stats["seeds stopped at a default that s4ql fails and SQLite takes"]++
				}
			}()
			for step := range 8 {
				insert(step)
			}
			a, b := rowsOf()
			if a != b {
				diff("seed %v: %v\n  rows s4ql   %v\n  rows SQLite %v", seed, create, a, b)
			}
			// A replay into an empty cache, or a restart on the cache, and then the same inserts.
			d.i.restart(seed%2 == 0, engine.Options{})
			for step := range 4 {
				insert(step)
			}
			insert(99)
			a, b = rowsOf()
			if a != b {
				diff("seed %v: after a restart (empty cache: %v): %v\n  rows s4ql   %v\n  rows SQLite %v", seed, seed%2 == 0, create, a, b)
			}
			// The review's own value of each default, against the row of an insert that leaves all out
			// that it can.
			stats["seeds run to their end"]++
		}()
	}
	var lines []string
	for k, v := range stats {
		lines = append(lines, fmt.Sprintf("%6d %v", v, k))
	}
	for k, v := range refusals {
		lines = append(lines, fmt.Sprintf("%6d refused: %v", v, k))
	}
	sort.Strings(lines)
	t.Logf("differences: %v\n%v", differences, strings.Join(lines, "\n"))
}

type stopSeed struct{}
```

### B. The hook that computes a tree (package engine)

```go
package engine

import (
	"maragu.dev/s4ql/internal/s4qlpb"
)

// ReviewCompute the tree as an insert computes the default of a column, for the review's scratch
// tests.
func ReviewCompute(tree *s4qlpb.Expression, limit int) (*s4qlpb.Value, error) {
	e, err := defaultExpression(tree)
	if err != nil {
		return nil, err
	}
	bound, err := bindExpression(s4qlpb.CreateTable_builder{Table: new("t")}.Build(), e, nil, limit, nil)
	if err != nil {
		return nil, err
	}
	v, err := bound.Eval(nil)
	if err != nil {
		return nil, fromExpr(err)
	}
	return v.Proto(), nil
}
```

### C. Trees that are valid by the format, computed by the engine (package engine_test)

```go
package engine_test

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"testing"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
)

func (n *rnode) proto() *s4qlpb.Expression {
	switch n.kind {
	case "int":
		return s4qlpb.Expression_builder{Literal: s4qlpb.Value_builder{Integer: new(n.i)}.Build()}.Build()
	case "real":
		return s4qlpb.Expression_builder{Literal: s4qlpb.Value_builder{Real: new(n.r)}.Build()}.Build()
	case "text":
		return s4qlpb.Expression_builder{Literal: s4qlpb.Value_builder{Text: new(n.s)}.Build()}.Build()
	case "blob":
		return s4qlpb.Expression_builder{Literal: s4qlpb.Value_builder{Blob: append([]byte{}, n.s...)}.Build()}.Build()
	}
	var kids []*s4qlpb.Expression
	for _, k := range n.kids {
		kids = append(kids, k.proto())
	}
	switch n.kind {
	case "lower":
		return s4qlpb.Expression_builder{Call: s4qlpb.Call_builder{Function: new(s4qlpb.Function(1)), Arguments: kids}.Build()}.Build()
	case "hex":
		return s4qlpb.Expression_builder{Call: s4qlpb.Call_builder{Function: new(s4qlpb.Function(2)), Arguments: kids}.Build()}.Build()
	}
	number := map[string]int32{"neg": 1, "+": 2, "-": 3, "*": 4, "/": 5, "||": 6}[n.kind]
	return s4qlpb.Expression_builder{Operation: s4qlpb.Operation_builder{Operator: new(s4qlpb.Operator(number)), Operands: kids}.Build()}.Build()
}

// tree of the type that the format takes and the pass may never write: a negation of a literal, a
// literal zero as a divisor, -0.0, the smallest integer under a negation.
func (g *rgen) tree(typ string, depth int) *rnode {
	if depth <= 1 || g.r.IntN(6) == 0 {
		switch {
		case typ == "int" && g.r.IntN(4) == 0:
			return &rnode{kind: "int", i: []int64{math.MinInt64, math.MaxInt64, 0, -1, 1, math.MinInt64 + 1}[g.r.IntN(6)]}
		case typ == "real" && g.r.IntN(4) == 0:
			return &rnode{kind: "real", r: []float64{math.Copysign(0, -1), 0, math.MaxFloat64, -math.MaxFloat64, math.SmallestNonzeroFloat64, 1}[g.r.IntN(6)]}
		}
		return g.literal(typ)
	}
	switch typ {
	case "int":
		if g.r.IntN(4) == 0 {
			return &rnode{kind: "neg", kids: []*rnode{g.tree("int", depth-1)}}
		}
		return &rnode{kind: []string{"+", "-", "*", "/"}[g.r.IntN(4)], kids: []*rnode{g.tree("int", depth-1), g.tree("int", depth-1)}}
	case "real":
		if g.r.IntN(4) == 0 {
			return &rnode{kind: "neg", kids: []*rnode{g.tree("real", depth-1)}}
		}
		lt, rt := "real", "real"
		switch g.r.IntN(4) {
		case 0:
			lt = "int"
		case 1:
			rt = "int"
		}
		return &rnode{kind: []string{"+", "-", "*", "/"}[g.r.IntN(4)], kids: []*rnode{g.tree(lt, depth-1), g.tree(rt, depth-1)}}
	case "text":
		switch g.r.IntN(4) {
		case 0:
			return &rnode{kind: "lower", kids: []*rnode{g.tree("text", depth-1)}}
		case 1:
			at := "text"
			if g.r.IntN(2) == 0 {
				at = "blob"
			}
			return &rnode{kind: "hex", kids: []*rnode{g.tree(at, depth-1)}}
		}
		return &rnode{kind: "||", kids: []*rnode{g.tree("text", depth-1), g.tree("text", depth-1)}}
	}
	return g.literal("blob")
}

// TestReviewTrees computes random trees that the format takes, built from the numbers of the
// enumerations, and compares each with the review's own evaluation.
func TestReviewTrees(t *testing.T) {
	types := map[string]s4qlpb.Type{"int": s4qlpb.Type_TYPE_INT, "real": s4qlpb.Type_TYPE_REAL, "text": s4qlpb.Type_TYPE_TEXT}
	counts := map[string]int{}
	for seed := range 200000 {
		g := &rgen{r: rand.New(rand.NewPCG(uint64(seed), 99))}
		typ := []string{"int", "real", "text"}[g.r.IntN(3)]
		n := g.tree(typ, 2+g.r.IntN(7))
		if n.kids == nil {
			continue
		}
		tree := n.proto()
		ct := s4qlpb.CreateTable_builder{Table: new("t"), PrimaryKey: []uint32{0}, Columns: []*s4qlpb.Column{
			s4qlpb.Column_builder{Name: new("k"), Type: new(types[typ]), Default: tree}.Build(),
		}}.Build()
		if err := format.CheckCreateTable(ct); err != nil {
			t.Fatalf("seed %v: the format refuses a tree of type %v: %v", seed, typ, err)
		}
		limit := 1000
		got, err := engine.ReviewCompute(tree, limit)
		want, fails := n.value(limit)
		switch {
		case fails != nil && fails.kind == "toolong":
			counts["too long"]++
			if err == nil || err.Error() != "string or blob too big" && !errors.Is(err, expr.ErrTooLong) {
				t.Errorf("seed %v: %v: want too long in %v, got %v, %v", seed, engine.TreeText(tree, func(v *s4qlpb.Value) string { return fmt.Sprint(v) }), fails.op, got, err)
			}
		case fails != nil:
			counts[fails.kind]++
			ee, ok := errors.AsType[*expr.Error](err)
			if !ok || !errors.Is(err, rKinds[fails.kind]) {
				t.Errorf("seed %v: want %v in %v, got %v, %v", seed, fails.kind, fails.op, got, err)
				continue
			}
			_ = ee
		case err != nil:
			t.Errorf("seed %v: want %v, got the error %v", seed, rvalueText(want), err)
		default:
			counts["values"]++
			text, _ := valueString(got)
			if text != rvalueText(want) {
				t.Errorf("seed %v: want %v, got %v", seed, rvalueText(want), text)
			}
		}
	}
	t.Log(counts)
}
```

### D. Mutated and hostile bytes against an independent validator (package engine_test)

```go
package engine_test

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
)

// reviewValid is the review's own reading of the rules in the comments of commit.proto for a tree
// that is an operation or a call: the type of the tree, or what is wrong.
func reviewValid(e *s4qlpb.Expression, depth int, nodes *int) (string, error) {
	if len(e.ProtoReflect().GetUnknown()) > 0 {
		return "", errors.New("unknown field in an expression")
	}
	if depth > 100 {
		return "", errors.New("deeper than 100")
	}
	*nodes++
	if *nodes > 10000 {
		return "", errors.New("more than 10,000 nodes")
	}
	switch {
	case e.HasLiteral():
		v := e.GetLiteral()
		if len(v.ProtoReflect().GetUnknown()) > 0 {
			return "", errors.New("unknown field in a value")
		}
		switch {
		case v.HasInteger():
			return "int", nil
		case v.HasReal():
			if math.IsNaN(v.GetReal()) || math.IsInf(v.GetReal(), 0) {
				return "", errors.New("a real that is not finite")
			}
			return "real", nil
		case v.HasText():
			if !utf8.ValidString(v.GetText()) || strings.Contains(v.GetText(), "\x00") {
				return "", errors.New("bad text")
			}
			return "text", nil
		case v.HasBlob():
			return "blob", nil
		}
		return "", errors.New("a NULL or a value of no kind")
	case e.HasOperation():
		o := e.GetOperation()
		if len(o.ProtoReflect().GetUnknown()) > 0 {
			return "", errors.New("unknown field in an operation")
		}
		want := 2
		switch o.GetOperator() {
		case 1:
			want = 1
		case 2, 3, 4, 5, 6:
		default:
			return "", errors.New("unknown operator")
		}
		if len(o.GetOperands()) != want {
			return "", errors.New("wrong number of operands")
		}
		result := "int"
		for _, operand := range o.GetOperands() {
			typ, err := reviewValid(operand, depth+1, nodes)
			if err != nil {
				return "", err
			}
			switch {
			case o.GetOperator() == 6 && typ == "text":
				result = "text"
			case o.GetOperator() != 6 && typ == "real":
				result = "real"
			case o.GetOperator() != 6 && typ == "int":
			default:
				return "", errors.New("wrong type of operand")
			}
		}
		return result, nil
	case e.HasCall():
		c := e.GetCall()
		if len(c.ProtoReflect().GetUnknown()) > 0 {
			return "", errors.New("unknown field in a call")
		}
		if c.GetFunction() != 1 && c.GetFunction() != 2 {
			return "", errors.New("unknown function")
		}
		if len(c.GetArguments()) != 1 {
			return "", errors.New("wrong number of arguments")
		}
		typ, err := reviewValid(c.GetArguments()[0], depth+1, nodes)
		if err != nil {
			return "", err
		}
		if typ != "text" && !(typ == "blob" && c.GetFunction() == 2) {
			return "", errors.New("wrong type of argument")
		}
		return "text", nil
	}
	return "", errors.New("no kind")
}

// TestReviewBytes mutates the bytes of valid trees and reads them as the default of a column: what
// the reader takes must be valid by the review's own reading of the rules, and the engine must
// compute it without an internal error.
func TestReviewBytes(t *testing.T) {
	types := map[string]s4qlpb.Type{"int": s4qlpb.Type_TYPE_INT, "real": s4qlpb.Type_TYPE_REAL, "text": s4qlpb.Type_TYPE_TEXT, "blob": s4qlpb.Type_TYPE_BLOB}
	names := []string{"int", "real", "text", "blob"}
	counts := map[string]int{}
	var pool [][]byte
	for seed := range 300000 {
		g := &rgen{r: rand.New(rand.NewPCG(uint64(seed), 5))}
		typ := names[g.r.IntN(3)]
		n := g.tree(typ, 2+g.r.IntN(6))
		b, err := format.MarshalExpression(n.proto())
		if err != nil {
			t.Fatal(err)
		}
		if len(pool) < 2000 {
			pool = append(pool, b)
		}
		b = append([]byte{}, b...)
		for range g.r.IntN(4) {
			if len(b) == 0 {
				break
			}
			at := g.r.IntN(len(b))
			switch g.r.IntN(8) {
			case 0:
				b[at] ^= 1 << g.r.IntN(8)
			case 1:
				b[at] = byte(g.r.IntN(256))
			case 2:
				b = append(b[:at], b[at+1:]...)
			case 3:
				b = append(b[:at], append([]byte{byte(g.r.IntN(256))}, b[at:]...)...)
			case 4:
				// Another expression after this one: two kinds in the bytes, or one kind twice.
				b = append(b, pool[g.r.IntN(len(pool))]...)
			case 5:
				b = b[:at]
			case 6:
				// An unknown field at the end.
				b = protowire.AppendVarint(protowire.AppendTag(b, protowire.Number(4+g.r.IntN(20)), protowire.VarintType), 1)
			case 7:
				to := at + g.r.IntN(len(b)-at)
				b = append(b[:to], append(append([]byte{}, b[at:to]...), b[to:]...)...)
			}
		}
		as := names[g.r.IntN(4)]
		if g.r.IntN(4) > 0 {
			as = typ
		}
		e, err := format.UnmarshalDefault(types[as], b)
		if err != nil {
			if !errors.Is(err, format.ErrMalformed) && !errors.Is(err, format.ErrNewerVersion) {
				t.Fatalf("seed %v: the error %v is neither malformed nor newer", seed, err)
			}
			counts["refused"]++
			continue
		}
		if e.HasLiteral() {
			counts["taken as a literal alone"]++
			continue
		}
		counts["taken as a tree"]++
		nodes := 0
		got, verr := reviewValid(e, 1, &nodes)
		if verr != nil || got != as {
			t.Errorf("seed %v: the reader takes %x for a column of type %v, and the review reads it as %v, %v", seed, b, as, got, verr)
			continue
		}
		// The writer takes it too.
		ct := s4qlpb.CreateTable_builder{Table: new("t"), PrimaryKey: []uint32{0}, Columns: []*s4qlpb.Column{
			s4qlpb.Column_builder{Name: new("k"), Type: new(types[as]), Default: e}.Build(),
		}}.Build()
		if err := format.CheckCreateTable(ct); err != nil {
			t.Errorf("seed %v: the reader takes %x and the writer refuses it: %v", seed, b, err)
		}
		if _, err := engine.ReviewCompute(e, 1000); errors.Is(err, engine.ErrInternal) {
			t.Errorf("seed %v: the reader takes %x and the engine gives %v", seed, b, err)
		}
	}
	t.Log(counts)
}

// TestReviewHostile reads hand-made bytes as the default of a column.
func TestReviewHostile(t *testing.T) {
	lit := func(i int64) []byte {
		b, _ := format.MarshalExpression(s4qlpb.Expression_builder{Literal: s4qlpb.Value_builder{Integer: new(i)}.Build()}.Build())
		return b
	}
	op := func(number int32, operands ...*s4qlpb.Expression) *s4qlpb.Expression {
		return s4qlpb.Expression_builder{Operation: s4qlpb.Operation_builder{Operator: new(s4qlpb.Operator(number)), Operands: operands}.Build()}.Build()
	}
	il := func(i int64) *s4qlpb.Expression {
		return s4qlpb.Expression_builder{Literal: s4qlpb.Value_builder{Integer: new(i)}.Build()}.Build()
	}
	m := func(e *s4qlpb.Expression) []byte {
		b, err := proto.MarshalOptions{}.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	cat := func(bs ...[]byte) []byte {
		var out []byte
		for _, b := range bs {
			out = append(out, b...)
		}
		return out
	}
	// A chain of the given depth as raw bytes, built from the inside out, so that no Go value is deep.
	deep := func(depth int) []byte {
		b := lit(1)
		for range depth - 1 {
			// Operation{operator: NEGATE, operands: [b]} inside Expression{operation}.
			o := protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), 1)
			o = protowire.AppendBytes(protowire.AppendTag(o, 2, protowire.BytesType), b)
			b = protowire.AppendBytes(protowire.AppendTag(nil, 2, protowire.BytesType), o)
		}
		return b
	}
	// An operation with n operands, each the literal 1.
	wideOp := func(n int) []byte {
		o := protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), 2)
		l := lit(1)
		for range n {
			o = protowire.AppendBytes(protowire.AppendTag(o, 2, protowire.BytesType), l)
		}
		return protowire.AppendBytes(protowire.AppendTag(nil, 2, protowire.BytesType), o)
	}
	half := func(operator int32, operand []byte) []byte {
		var o []byte
		if operator != 0 {
			o = protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), uint64(operator))
		}
		if operand != nil {
			o = protowire.AppendBytes(protowire.AppendTag(o, 2, protowire.BytesType), operand)
		}
		return protowire.AppendBytes(protowire.AppendTag(nil, 2, protowire.BytesType), o)
	}
	for _, c := range []struct {
		name string
		b    []byte
	}{
		{"nothing", nil},
		{"a literal, then an operation", cat(lit(1), m(op(2, il(1), il(2))))},
		{"an operation, then a literal", cat(m(op(2, il(1), il(2))), lit(7))},
		{"an operation of an unknown operator, then a literal", cat(m(op(99, il(1), il(2))), lit(7))},
		{"an operation in two halves, one operand each", cat(half(2, lit(1)), half(0, lit(2)))},
		{"an operation in two halves, the operator twice", cat(half(2, lit(1)), half(3, lit(2)))},
		{"an operator as a negative number", protowire.AppendBytes(protowire.AppendTag(nil, 2, protowire.BytesType), protowire.AppendBytes(protowire.AppendTag(protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), math.MaxUint64), 2, protowire.BytesType), lit(1)))},
		{"an operator as a number of 33 bits", protowire.AppendBytes(protowire.AppendTag(nil, 2, protowire.BytesType), protowire.AppendBytes(protowire.AppendTag(protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), 1<<32+1), 2, protowire.BytesType), lit(1)))},
		{"a chain 100 deep", deep(100)},
		{"a chain 101 deep", deep(101)},
		{"a chain 148 deep", deep(148)},
		{"a chain 149 deep", deep(149)},
		{"a chain 150 deep", deep(150)},
		{"a chain 151 deep", deep(151)},
		{"a chain 100,000 deep", deep(100_000)},
		{"an operation of 3 operands", wideOp(3)},
		{"an operation of a million operands", wideOp(1_000_000)},
		{"an operator in a fixed32", protowire.AppendBytes(protowire.AppendTag(nil, 2, protowire.BytesType), protowire.AppendFixed32(protowire.AppendTag(nil, 1, protowire.Fixed32Type), 1))},
		{"a literal as a varint", protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), 1)},
		{"a group", protowire.AppendTag(protowire.AppendTag(nil, 1, protowire.StartGroupType), 1, protowire.EndGroupType)},
	} {
		e, err := format.UnmarshalDefault(s4qlpb.Type_TYPE_INT, c.b)
		text := ""
		if err == nil {
			text = engine.TreeText(e, func(v *s4qlpb.Value) string { return fmt.Sprint(v.GetInteger()) })
			if e.HasLiteral() {
				text = fmt.Sprint("the literal ", e.GetLiteral().GetInteger())
			}
		}
		t.Logf("%-55v %v bytes: %v %v", c.name, len(c.b), text, err)
	}
}
```

### E. The cache's encoding (package engine_test)

```go
package engine_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/coretest"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/sqlite"
)

// cacheSQL of the tables of the cache at path.
func cacheSQL(t *testing.T, path string) []string {
	t.Helper()
	c, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	s, err := c.Prepare("select sql from sqlite_schema where type = 'table' and name not like 's4ql%' order by name")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Finalize() }()
	var out []string
	for {
		ok, err := s.Step()
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			return out
		}
		out = append(out, s.ColumnText(0))
	}
}

func TestReviewCache(t *testing.T) {
	t.Run("every byte value, a restart on the cache, and a replay", func(t *testing.T) {
		var all strings.Builder
		for b := range 256 {
			fmt.Fprintf(&all, "%02x", b)
		}
		// Text of every byte value that text holds: the ASCII characters but NUL, and some of several bytes.
		var ascii strings.Builder
		for b := 1; b < 128; b++ {
			if b == '\'' {
				ascii.WriteString("''")
				continue
			}
			ascii.WriteByte(byte(b))
		}
		d := newDuo(t, 0)
		create := "create table t (k int primary key, h text not null default (hex(x'" + all.String() + "')), s text default ('" + ascii.String() + "' || 'ÿ\u0080߿￿\U0010ffff'), " +
			"l text default (lower('" + ascii.String() + "'))) strict, without rowid"
		d.run(create).ok()
		d.run("insert into t (k) values (1)").ok()
		d.i.restart(false, engine.Options{})
		d.run("insert into t (k) values (2)").ok()
		d.i.restart(true, engine.Options{})
		d.run("insert into t (k) values (3)").ok()
		d.same()
		d.i.close()
		for _, sql := range cacheSQL(t, d.i.path) {
			t.Logf("the cache's statement is %v bytes for a statement of %v bytes: %.300v...", len(sql), len(create), sql)
		}
	})

	t.Run("a literal default of a user that looks like the encoding, in each type, after a restart on the cache", func(t *testing.T) {
		d := newDuo(t, 0)
		// The tree of 1 + 2 as the cache writes it: read it from a table first.
		d.run("create table a (k int primary key, v int default (1 + 2)) strict, without rowid").ok()
		d.i.close()
		ddl := cacheSQL(t, d.i.path)[0]
		start := strings.Index(ddl, "default (") + len("default (")
		encoded := ddl[start:strings.LastIndex(ddl, ")")]
		encoded = encoded[:strings.LastIndex(encoded, ")")]
		t.Log("the encoding:", ddl, "->", encoded)
		d.i.open(false, engine.Options{})
		quoted := strings.ReplaceAll(encoded, "'", "''")
		hexOf := encoded[strings.Index(encoded, "x'"):]
		d.run("create table b (k int primary key, s text default '" + quoted + "', s2 text not null default '" + quoted + "', b blob default " + hexOf + ", " +
			"s3 text default ('" + quoted + "'), s4 text default ('abs(-9223372036854775808) || x''' || '00'''), v int default (1 + 2)) strict, without rowid").ok()
		d.run("insert into b (k) values (1)").ok()
		d.i.restart(false, engine.Options{})
		d.run("insert into b (k) values (2)").ok()
		d.i.restart(true, engine.Options{})
		d.run("insert into b (k) values (3)").ok()
		t.Log(d.same())
		d.i.close()
		for _, sql := range cacheSQL(t, d.i.path) {
			t.Log(sql)
		}
	})

	t.Run("a drop and a new table of the same name, with another default and with none, after a restart on the cache", func(t *testing.T) {
		d := newDuo(t, 0)
		d.run("create table t (k int primary key, v int default (1 + 2), s text not null default ('a' || 'b')) strict, without rowid").ok()
		d.run("insert into t (k) values (1)").ok()
		d.run("drop table t").ok()
		d.run("create table t (k int primary key, v int default (5 * 2), s text) strict, without rowid").ok()
		d.run("insert into t (k) values (1)").ok()
		d.i.restart(false, engine.Options{})
		d.run("insert into t (k) values (2)").ok()
		d.run("drop table t").ok()
		d.run("create table t (k int primary key, v int, s text not null default 'lit') strict, without rowid").ok()
		d.run("insert into t (k) values (1)").ok()
		d.i.restart(false, engine.Options{})
		d.run("insert into t (k) values (2)").ok()
		d.i.restart(true, engine.Options{})
		d.run("insert into t (k) values (3)").ok()
		// In one transaction: drop and create with another default, then roll back.
		if err := d.i.c.Begin(t.Context()); err != nil {
			t.Fatal(err)
		}
		d.o.run(t, "begin")
		d.run("drop table t").ok()
		d.run("create table t (k int primary key, v int default (7 - 1), s text default (hex('a'))) strict, without rowid").ok()
		d.run("insert into t (k) values (9)").ok()
		d.run("select * from t").ok()
		if err := d.i.c.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		d.o.run(t, "rollback")
		d.run("insert into t (k) values (4)").ok()
		t.Log(d.same())
	})

	t.Run("the length limit: tables around the boundary of the cache's statement, each taken or refused, and the instance goes on", func(t *testing.T) {
		const limit = 1000
		d := newDuo(t, limit)
		taken, refused, sqliteRefuses := 0, 0, 0
		for n := 300; n < 520; n++ {
			name := fmt.Sprint("t", n)
			src := "create table " + name + " (k int primary key, s text default ('" + strings.Repeat("a", n) + "' || 'b')) strict, without rowid"
			got := d.i.execValues(src, nil)
			switch got.err {
			case "":
				taken++
				want := d.o.run(t, src)
				if want.err != "" {
					t.Errorf("n=%v: s4ql takes the table, and SQLite gives %v", n, want)
				}
				d.run("insert into " + name + " (k) values (1)").ok()
			case "not supported":
				refused++
				if !strings.Contains(got.message, "whose statement in the cache is longer than the length limit") {
					t.Errorf("n=%v: %v", n, got.message)
				}
			default:
				sqliteRefuses++
				want := d.o.run(t, src)
				if want.String() != got.String() {
					t.Errorf("n=%v: s4ql %v %v, SQLite %v", n, got, got.message, want)
				}
			}
		}
		t.Logf("taken %v, refused as too long for the cache %v, refused as SQLite refuses %v", taken, refused, sqliteRefuses)
		d.i.restart(false, engine.Options{})
		d.run("insert into t300 (k) values (2)").ok()
		d.i.restart(true, engine.Options{})
		d.run("insert into t300 (k) values (3)").ok()
	})

	t.Run("a replay by an instance with a lower length limit than the writer's", func(t *testing.T) {
		d := newDuo(t, 0)
		d.run("create table t (k int primary key, s text default ('" + strings.Repeat("a", 2000) + "' || 'b')) strict, without rowid").ok()
		d.run("insert into t (k) values (1)").ok()
		d.i.close()
		for _, empty := range []bool{false, true} {
			if empty {
				d.i.caches++
				d.i.path = fmt.Sprint(d.i.dir, "/cache", d.i.caches, ".db")
			}
			ctx := context.WithoutCancel(t.Context())
			options := coretest.SyncOff(core.Options{BusyTimeout: time.Minute, Lease: time.Hour, LengthLimit: 1000})
			db, err := core.Open(ctx, d.i.host, d.i.store.Client(fmt.Sprint("client-low-", empty), nil), d.i.path, "db", options)
			if err != nil {
				t.Logf("empty cache %v: open fails: %v", empty, err)
				continue
			}
			wctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			err = db.Wait(wctx)
			cancel()
			t.Logf("empty cache %v: wait gives: %v", empty, err)
			cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			t.Logf("empty cache %v: close gives: %v", empty, db.Close(cctx))
			cancel()
		}
	})
}
```

### F. The order of an insert's errors (package engine_test)

```go
package engine_test

import (
	"strings"
	"testing"

	"maragu.dev/s4ql/internal/engine"
)

// TestReviewOrder runs inserts for which two errors are due at once, on the engine and on SQLite, in
// and out of a transaction, and prints what each gives.
func TestReviewOrder(t *testing.T) {
	const limit = 1000
	long := "hex(hex('" + strings.Repeat("a", 300) + "'))"
	setup := []string{
		// l: a default that is too long when it is computed; n does not take NULL; c is nullable.
		"create table l (k int primary key, n int not null, a text default (" + long + "), c text, m int not null default (1 + 1)) strict, without rowid",
		"insert into l (k, n, a) values (1, 1, 'a')",
		// r: defaults that fit each alone and make the record too long together.
		"create table r (k int primary key, n int not null, a text default (hex(hex('" + strings.Repeat("a", 130) + "'))), b text default (hex(hex('" + strings.Repeat("b", 130) + "'))), c text default (lower('C'))) strict, without rowid",
		"insert into r (k, n, a, b) values (1, 1, 'a', 'b')",
		// o: a default that s4ql fails and SQLite computes.
		"create table o (k int primary key, n int not null, a int default (9223372036854775807 + 1), s text not null default ('x' || 'y')) strict, without rowid",
		"insert into o (k, n, a) values (1, 1, 1)",
		// p: the key has a default.
		"create table p (k text primary key default ('k' || lower('EY')), n int not null, s text default (lower('S'))) strict, without rowid",
		"insert into p (n) values (1)",
	}
	statements := []struct {
		src  string
		args []any
	}{
		// The count of the values and the names, with a default that fails.
		{"insert into l (k, n) values (2)", nil},
		{"insert into l values (2, 2)", nil},
		{"insert into l (k, n, nosuch) values (2, 2, 2)", nil},
		{"insert into l (k, n, k) values (2, 2, 2)", nil},
		{"insert into nosuch (k) values (2)", nil},
		{"insert into l (k, n) values (2, 2) returning nosuch", nil},
		// A default that is too long, with each other error.
		{"insert into l (k, n) values (2, 2)", nil},
		{"insert into l (k, n) values (2, null)", nil},
		{"insert into l (k, n) values (null, 2)", nil},
		{"insert into l (k, n) values (1, 2)", nil},
		{"insert into l (k, n, m) values (2, 2, null)", nil},
		{"insert into l (k, n) values (?, ?)", []any{int64(2), nil}},
		{"insert into l (k, n, c) values (2, 2, ?)", []any{strings.Repeat("c", limit+1)}},
		{"insert into l (k, n, c) values (2, 2, ?)", []any{strings.Repeat("c", limit)}},
		{"insert into l (k, n) values (1, 2) on conflict (k) do nothing", nil},
		{"insert into l (k, n) values (1, null) on conflict (k) do nothing", nil},
		{"insert into l (k, n) values (1, 2) on conflict (k) do update set n = 5", nil},
		{"insert into l (k, n) values (1, 2) on conflict (k) do update set c = excluded.a", nil},
		{"insert into l (k, n) values (1, 2) on conflict (k) do update set n = null", nil},
		{"insert into l (k, n) values (1, 2) on conflict (k) do update set n = 1 where excluded.a = 'x'", nil},
		{"insert into l (k, n) values (1, 2) on conflict (k) do update set n = nosuch", nil},
		{"insert into l (k, n) values (1, 2) returning *", nil},
		{"insert into l (k, n, a) values (2, 2, null)", nil},
		{"insert into l (k, n, a) values (3, null, 'x')", nil},
		// The length of the record.
		{"insert into r (k, n) values (2, 2)", nil},
		{"insert into r (k, n) values (2, null)", nil},
		{"insert into r (k, n) values (1, 2)", nil},
		{"insert into r (k, n) values (1, 2) on conflict (k) do nothing", nil},
		{"insert into r (k, n) values (1, 2) on conflict (k) do update set n = 7", nil},
		{"insert into r (k, n) values (3, 2) on conflict (k) do update set n = 7", nil},
		{"insert into r (k, n, a) values (4, 2, 'short')", nil},
		{"insert into r (k, n, b) values (5, 2, 'short') returning *", nil},
		// The key by its default.
		{"insert into p (n) values (2)", nil},
		{"insert into p (n) values (null)", nil},
		{"insert into p (n) values (2) on conflict (k) do nothing", nil},
		{"insert into p (n) values (2) on conflict (k) do update set n = n + excluded.n, s = excluded.k || excluded.s returning *", nil},
		{"insert into p (n, k) values (3, null)", nil},
		{"insert into p (n, s) values (3, null) on conflict (k) do update set s = excluded.s returning *", nil},
		{"insert into p (k, n) values ('other', 4) returning k, s", nil},
		{"select * from p", nil},
	}
	for _, inTx := range []bool{false, true} {
		d := newDuo(t, limit, setup...)
		if inTx {
			if err := d.i.c.Begin(t.Context()); err != nil {
				t.Fatal(err)
			}
			d.o.run(t, "begin")
		}
		for _, s := range statements {
			var got answer
			query := strings.Contains(s.src, "returning") || strings.HasPrefix(s.src, "select")
			if query {
				got = d.i.queryValues(s.src, values(s.args))
			} else {
				got = d.i.execValues(s.src, values(s.args))
			}
			short := s.src
			if got.err == "not supported" {
				t.Logf("tx %v: %-110v refused: %v", inTx, short, got.message)
				continue
			}
			want := d.o.run(t, s.src, oracleArgs(s.args)...)
			if !query {
				want.columns, want.rows = "", nil
			}
			g, w := got.String(), want.String()
			if g != w {
				t.Errorf("tx %v: %v\n  s4ql   %.300v %v\n  SQLite %.300v", inTx, short, g, got.message, w)
				continue
			}
			changes, _ := d.o.changes(t)
			if changes != d.i.changes {
				t.Errorf("tx %v: %v: changes %v in s4ql and %v in SQLite", inTx, short, d.i.changes, changes)
			}
			t.Logf("tx %v: %-110v same: %.120v", inTx, short, g)
		}
		if inTx {
			if err := d.i.c.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			d.o.run(t, "commit")
		}
		d.same()
		d.i.restart(true, engine.Options{})
		d.same()
	}
}
```

### G. Create tables that fail or do nothing (package engine_test)

```go
package engine_test

import (
	"strings"
	"testing"

	"maragu.dev/s4ql/internal/engine"
)

// TestReviewCreate runs create tables that fail or do nothing, and checks that none writes a commit
// object or changes the cache.
func TestReviewCreate(t *testing.T) {
	const limit = 1000
	ones := func(n int) string { return strings.TrimSuffix(strings.Repeat("1 + ", n), " + ") }
	var sum func(n int) string
	sum = func(n int) string {
		if n == 1 {
			return "1"
		}
		return "(" + sum(n/2) + "+" + sum(n-n/2) + ")"
	}
	failing := []struct {
		src  string
		args []any
	}{
		{"create table e (k int primary key, v int default (1 + 1)) strict, without rowid", nil},
		{"create table if not exists e (k int primary key, v int default (k), w text default (lower(1))) strict, without rowid", nil},
		{"create table if not exists e (k int primary key, v int default (?)) strict, without rowid", []any{int64(1)}},
		{"create table t (k int primary key, v int default (k)) strict, without rowid", nil},
		{"create table t (k int primary key, v int default (1 + 1), V int) strict, without rowid", nil},
		{"create table t (k int primary key, v int default (1 + 1), w int default (v), V int) strict, without rowid", nil},
		{"create table t (k int primary key, v int default (1 + 1), V int, w int default (v)) strict, without rowid", nil},
		{"create table t (k int primary key, v int default (1 +)) strict, without rowid", nil},
		{"create table t (k int primary key, v int default (k), v int) strict", nil},
		{"create table t (k int primary key, v real default (1 + 1)) strict, without rowid", nil},
		{"create table t (k int primary key, v int default (" + ones(101) + ")) strict, without rowid", nil},
		{"create table t (k int primary key, v text default ('" + strings.Repeat("a", 480) + "' || 'b')) strict, without rowid", nil},
		{"create table t (k int primary key, v int default (1 + 1), w text default (lower(1))) strict, without rowid", nil},
		{"create table t (k int primary key, v int default (9223372036854775807 + 1) default (2)) strict, without rowid", nil},
		{"create table e (k int primary key, v int default (k), v int) strict, without rowid", nil},
		{"create table x (k int primary key, v int default (k)) strict, without rowid", nil},
	}
	for _, inTx := range []bool{false, true} {
		d := newDuo(t, limit, "create table e (k int primary key) strict, without rowid", "create index x on e (k)")
		before := len(readLog(d.i.store))
		state := d.same()
		if inTx {
			if err := d.i.c.Begin(t.Context()); err != nil {
				t.Fatal(err)
			}
			d.o.run(t, "begin")
		}
		for _, f := range failing {
			r := d.run(f.src, f.args...)
			short := f.src
			if len(short) > 130 {
				short = short[:130]
			}
			t.Logf("tx %v: %-130v %v %v", inTx, short, r.got.err, r.got.message)
		}
		if inTx {
			d.run("insert into e (k) values (1)").ok()
			if err := d.i.c.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			d.o.run(t, "commit")
			d.run("delete from e").ok()
		}
		log := readLog(d.i.store)
		want := before
		if inTx {
			want += 2
		}
		if len(log) != want {
			t.Errorf("tx %v: the log has %v commit objects, and had %v before", inTx, len(log), before)
		}
		for _, c := range log[before:] {
			for _, ch := range c.changes {
				if ch.HasCreateTable() {
					t.Errorf("tx %v: the log has a create table of %v", inTx, ch.GetCreateTable().GetTable())
				}
			}
		}
		if after := d.same(); after != state {
			t.Errorf("tx %v: the state is %v, and was %v", inTx, after, state)
		}
		d.i.close()
		for _, sql := range cacheSQL(t, d.i.path) {
			t.Logf("tx %v: the cache holds: %v", inTx, sql)
		}
		d.i.open(false, engine.Options{})
	}
	// A default of 10,001 nodes without a limit: nothing written.
	d := newDuo(t, 0)
	before := len(readLog(d.i.store))
	r := d.run("create table t (k int primary key, v int default (" + sum(5001) + ")) strict, without rowid")
	t.Log(r.got.err, r.got.message)
	if len(readLog(d.i.store)) != before {
		t.Error("a commit object for a refused default")
	}
}
```

### H. Trees that differ from the annotation (package engine_test)

```go
package engine_test

import (
	"fmt"
	"testing"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/s4qlpb"
)

// TestReviewAnnotation writes a table through the core whose trees say one thing and whose annotation
// says another, and inserts through the engine after a restart on the cache and after a replay.
func TestReviewAnnotation(t *testing.T) {
	i := newInstance(t, engine.Options{})
	n := &rnode{kind: "+", kids: []*rnode{{kind: "int", i: 1}, {kind: "neg", kids: []*rnode{{kind: "int", i: -2}}}}}
	s := &rnode{kind: "||", kids: []*rnode{{kind: "hex", kids: []*rnode{{kind: "text", s: "é"}}}, {kind: "lower", kids: []*rnode{{kind: "text", s: "TREE"}}}}}
	q := &rnode{kind: "/", kids: []*rnode{{kind: "int", i: 7}, {kind: "real", r: 2}}}
	ct := s4qlpb.CreateTable_builder{Table: new("t"), PrimaryKey: []uint32{0}, Columns: []*s4qlpb.Column{
		s4qlpb.Column_builder{Name: new("k"), Type: new(s4qlpb.Type_TYPE_INT)}.Build(),
		s4qlpb.Column_builder{Name: new("v"), Type: new(s4qlpb.Type_TYPE_INT), Nullable: new(true), Default: n.proto()}.Build(),
		s4qlpb.Column_builder{Name: new("s"), Type: new(s4qlpb.Type_TYPE_TEXT), Default: s.proto()}.Build(),
		s4qlpb.Column_builder{Name: new("q"), Type: new(s4qlpb.Type_TYPE_REAL), Default: q.proto()}.Build(),
	}}.Build()
	tx, err := i.d.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.CreateTable(t.Context(), ct); err != nil {
		t.Fatal(err)
	}
	if err := tx.Annotate(t.Context(), "create table t (k int primary key, v int default (40 + 2), s text not null default ('annotation' || '!'), q real not null default (1.5 * 1)) strict, without rowid"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	for key, empty := range []bool{false, true, false} {
		i.restart(empty, engine.Options{})
		a := i.queryValues(fmt.Sprint("insert into t (k) values (", key, ") returning *"), nil)
		t.Logf("after a restart with an empty cache %v: %v %v", empty, a, a.message)
		if want := fmt.Sprintf(`columns "k INT, v INT, s TEXT, q REAL", rows ["%v,3,\"C3A9tree\",real 3.5"]`, key); a.String() != want {
			t.Errorf("got %v, want %v", a, want)
		}
	}
}
```

### I. Hand-written forms (package engine_test)

```go
package engine_test

import (
	"testing"
)

// TestReviewForms runs hand-written forms of a default against SQLite, and prints what each gives.
func TestReviewForms(t *testing.T) {
	forms := []struct{ typ, dflt string }{
		{"int", "(1)"}, {"int", "(+1)"}, {"int", "(- 1)"}, {"int", "(-(1))"}, {"int", "((1))"}, {"real", "(1.)"}, {"int", "(0x10)"},
		{"real", "(1e999)"}, {"real", "(-1e999)"}, {"real", "(1e999 * 0)"}, {"real", "(1e999 - 1e999)"}, {"real", "(9223372036854775808)"}, {"int", "(-9223372036854775808)"},
		{"int", "(- 9223372036854775808)"}, {"real", "(-(9223372036854775808))"}, {"int", "(-9223372036854775808 + 0)"}, {"int", "(- 9223372036854775808 + 0)"},
		{"real", "(9223372036854775808 + 0)"}, {"int", "(0 - 9223372036854775808)"}, {"real", "(0 - 9223372036854775808)"},
		{"int", "(-9223372036854775808 / -1)"}, {"int", "(-9223372036854775808 * -1)"}, {"int", "(-(-9223372036854775808))"}, {"int", "(- -9223372036854775808)"},
		{"int", "(- - 1)"}, {"int", "(-(-1))"}, {"int", "(1 - -1)"}, {"int", "(1 --1)"}, {"int", "(1 -- c\n+ 1)"}, {"int", "(1 /* c */ + /* d */ 1)"}, {"int", "( 1+1 )"}, {"int", "(\n1\t+\r1\f)"},
		{"int", "(TRUE)"}, {"int", "(true + 1)"}, {"int", "(null)"}, {"int", "(null + 1)"}, {"text", "(null || 'a')"}, {"text", "(lower(null))"},
		{"text", "(current_timestamp)"}, {"text", "('a' || 1)"}, {"text", "(hex(1))"}, {"text", "(hex(1.5))"}, {"text", "(lower(x'41'))"}, {"blob", "(x'41' || x'42')"}, {"text", "(x'41' || x'42')"}, {"text", "('a' || x'42')"}, {"text", "(x'42' || 'a')"},
		{"text", "(LOWER('A'))"}, {"text", "(Lower('A'))"}, {"text", "(\"lower\"('A'))"}, {"text", "(`hex`('A'))"}, {"text", "([hex]('A'))"}, {"text", "(lower('A', 'B'))"}, {"text", "(hex())"}, {"text", "(lower(distinct 'A'))"}, {"text", "(lower ( 'A' ))"},
		{"int", "(1 + 'a')"}, {"int", "(-'a')"}, {"int", "(- x'00')"}, {"int", "(1 % 2)"}, {"int", "(1 << 2)"}, {"int", "(~1)"}, {"int", "(not 1)"}, {"int", "(1 is 1)"},
		{"int", "(case when 1 then 2 end)"}, {"text", "(cast(1 as text))"}, {"int", "(1 collate nocase)"}, {"text", "('a' collate nocase)"}, {"text", "(('a' || 'b') collate nocase)"}, {"int", "(1 between 0 and 2)"}, {"int", "(1 in (1,2))"},
		{"int", "('a' like 'a')"}, {"int", "(abs(-1))"}, {"real", "(1.0 / 0)"}, {"real", "(1.0 / 0.0)"}, {"real", "(1.0 / (0.0))"}, {"real", "(1.0 / -0.0)"}, {"real", "(1.0 / (1 - 1))"}, {"real", "(1e308 * 10)"}, {"real", "(1e0 + 0)"}, {"real", "(0.1 + 0.2)"},
		{"real", "(-0.0)"}, {"real", "(0.0 * -1)"}, {"real", "(-0.0 + 0)"}, {"real", "(-(0.0))"}, {"real", "(5e-324 / 2)"}, {"real", "(1.5 - 1.5)"}, {"real", "(7 / 2.0)"}, {"int", "(7 / 2)"}, {"int", "(-7 / 2)"}, {"int", "(7 / -2)"},
		{"int", "(1 + 2 * 3)"}, {"int", "(1 - 2 - 3)"}, {"int", "(8 / 2 / 2)"}, {"int", "(8 / 2 * 2)"}, {"int", "(-2 * -3)"}, {"int", "(2 * - 3)"}, {"int", "(- 2 - 3)"}, {"int", "(-(2 - 3))"},
		{"text", "('a' || 'b' || 'c')"}, {"text", "('a' || lower('B' || 'C') || hex('d'))"}, {"text", "(hex('a' || 'b'))"}, {"text", "(hex(x''))"}, {"text", "(lower(''))"}, {"text", "('' || '')"}, {"text", "(hex(hex(hex(x'ff'))))"},
		{"text", "('it''s' || '\"')"}, {"text", "(\"a\" || 'b')"}, {"text", "('ÆØÅ' || lower('ÆØÅ'))"}, {"text", "(hex('ÆØÅ'))"}, {"text", "(lower('İSTANBUL'))"},
		{"int", "(1 + 1"}, {"int", "()"}, {"int", "(1 +)"}, {"int", "(select 1)"}, {"int", "((select 1))"}, {"int", "(1, 2)"}, {"int", "(1) default (2 + 2)"}, {"int", "(1 + 1) default 2"}, {"int", "(1 + 1) default (2 + 2)"},
		{"int", "(1 + 1) not null"}, {"int", "(?)"}, {"int", "(?1 + 1)"}, {"int", "(:a + 1)"}, {"int", "(k + 1)"}, {"int", "(t.k)"}, {"int", "(rowid)"}, {"int", "(1 + 1) check (v > 0)"}, {"int", "(1 + 1) unique"},
		{"int", "(1 + 1) collate binary"}, {"int", "(1 + 1) references t(k)"}, {"int", "(1 + 1) generated always as (1)"}, {"int", "(1 + 1) as (1)"},
		{"int", "(1.0 + 1)"}, {"real", "(1 + 1)"}, {"text", "(1 + 1)"}, {"blob", "(hex('a'))"}, {"blob", "(x'00')"}, {"int", "('1')"}, {"real", "(1)"}, {"integer", "(2 * 3)"},
		{"int", "(1e2)"}, {"int", "(10 / 3 * 3)"}, {"int", "(9223372036854775807 + 1)"}, {"int", "(9223372036854775807 * 2)"}, {"int", "(-9223372036854775807 - 2)"}, {"int", "(4611686018427387904 * 2)"}, {"int", "(4611686018427387904 * -2)"},
		{"real", "(9223372036854775807 + 1.0)"}, {"real", "(9223372036854775807 + 0.0)"}, {"real", "(9007199254740993 * 1.0)"}, {"real", "(1 / 3.0)"}, {"real", "(2.0 * 3)"},
	}
	for _, f := range forms {
		d := newDuo(t, 0)
		for _, notNull := range []string{"", " not null"} {
			table := "t"
			if notNull != "" {
				table = "u"
			}
			create := "create table " + table + " (k int primary key, v " + f.typ + notNull + " default " + f.dflt + ") strict, without rowid"
			got := d.i.execValues(create, nil)
			if got.err == "not supported" {
				t.Logf("%-12v %-40q refused: %v", f.typ+notNull, f.dflt, got.message)
				continue
			}
			want := d.o.run(t, create)
			if got.String() != want.String() {
				t.Errorf("%v\n  s4ql   %v %v\n  SQLite %v", create, got, got.message, want)
				continue
			}
			if got.err != "" {
				t.Logf("%-12v %-40q both: %v", f.typ+notNull, f.dflt, got.err)
				continue
			}
			src := "insert into " + table + " (k) values (1) returning v"
			a := d.i.queryValues(src, nil)
			if a.dflt != nil {
				t.Logf("%-12v %-40q s4ql fails: %v", f.typ+notNull, f.dflt, a.message)
				continue
			}
			b := d.o.run(t, src)
			if a.String() != b.String() {
				t.Errorf("%v\n  %v\n  s4ql   %v %v\n  SQLite %v", create, src, a, a.message, b)
				continue
			}
			t.Logf("%-12v %-40q same: %v", f.typ+notNull, f.dflt, a)
		}
	}
}
```

### J. Chains of every depth from raw bytes (package core_test, also in the browser)

```go
package core_test

import (
	"errors"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"

	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
)

// TestReviewDepth reads chains of negations of each depth up to what Protocol Buffers decodes, from
// raw bytes, so that the walks of the reader run on the deepest tree that hostile bytes can give.
func TestReviewDepth(t *testing.T) {
	b, err := format.MarshalExpression(s4qlpb.Expression_builder{Literal: s4qlpb.Value_builder{Integer: new(int64(1))}.Build()}.Build())
	if err != nil {
		t.Fatal(err)
	}
	taken, malformed, tooDeep := 0, 0, 0
	for depth := 2; depth <= 400; depth++ {
		o := protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), 1)
		o = protowire.AppendBytes(protowire.AppendTag(o, 2, protowire.BytesType), b)
		b = protowire.AppendBytes(protowire.AppendTag(nil, 2, protowire.BytesType), o)
		_, err := format.UnmarshalDefault(s4qlpb.Type_TYPE_INT, b)
		switch {
		case err == nil:
			taken++
			if depth > 100 {
				t.Fatalf("a chain %v deep is taken", depth)
			}
		case !errors.Is(err, format.ErrMalformed):
			t.Fatalf("a chain %v deep: %v", depth, err)
		case len(err.Error()) > 200:
			malformed++
		default:
			tooDeep++
		}
	}
	t.Logf("taken %v, refused by the check after the walk of every field %v, refused by the decoder %v", taken, malformed, tooDeep)
}
```

### K. The deepest defaults in the simulator (package simulator_test, also in the browser)

```go
//go:build s4ql_browser

package simulator_test

import (
	"strings"
	"testing"
)

// TestReviewBrowser types the deepest and the largest default into the box of the simulator, inserts
// with it, and types one that is a node deeper.
func TestReviewBrowser(t *testing.T) {
	l := served(t, 1)
	ones := func(n int) string { return strings.TrimSuffix(strings.Repeat("1 + ", n), " + ") }
	texts := func(n int) string { return "lower(" + strings.TrimSuffix(strings.Repeat("'A' || ", n), " || ") + ")" }
	var sum func(n int) string
	sum = func(n int) string {
		if n == 1 {
			return "1"
		}
		return "(" + sum(n/2) + " + " + sum(n-n/2) + ")"
	}
	ones = func(n int) string { return strings.TrimSuffix(strings.Repeat("1+", n), "+") }
	texts = func(n int) string { return "lower(" + strings.TrimSuffix(strings.Repeat("'A'||", n), "||") + ")" }
	for _, src := range []string{
		"create table d (k int primary key, v int default (" + ones(100) + ")) strict, without rowid",
		"insert into d (k) values (1)",
		"select k, v from d",
		"create table s (k int primary key, s text default (" + texts(99) + ")) strict, without rowid",
		"insert into s (k) values (1)",
		"select * from s",
		"create table w (k int primary key, v int default (-" + sum(120) + ")) strict, without rowid",
		"insert into w (k) values (1)",
		"select * from w",
		"create table e (k int primary key, v int default (" + ones(101) + ")) strict, without rowid",
		"create table f (k int primary key, v int default (" + ones(460) + ")) strict,without rowid",
		"select k from d where k=" + ones(480),
	} {
		e, _ := l.sql(src)
		text := e.Text
		if len(text) > 200 {
			text = text[:200]
		}
		short := src
		if len(short) > 80 {
			short = short[:80]
		}
		t.Logf("%v...: %v: %v", short, e.What, text)
	}
}
```
