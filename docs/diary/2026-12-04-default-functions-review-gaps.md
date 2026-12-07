# Diary: the gaps that the review of #326 found in the tests of `strftime` and `randomblob` in a default

An independent review of pull request #326 (`strftime` and `randomblob` in a DEFAULT, stacked on #323) found no wrong answer and no hole in the format, and three gaps in the tests (G1 to G3) and six minor points. This round closes them on the branch `default-functions`, in tests, a comment of the commit format, and docs.

## Step 1: G1 to G3, the minor points, and a self-review

**Author:** builder (sub-agent)

### Prompt Context

**Verbatim prompt:** "You close the gaps that an independent review found in the tests of one pull request of the Go project s4ql ... G1: two "draws nothing" cases of upserts ... G2: "NULL wins over a text that is too long" ... G3: a bound on the vectors ... Minor: `docs/roadmap.md` ... `internal/format/README.md` ... "Where SQLite differs" ... Leave the early return in `stmttest.JustifyDefault` and the unreachable message as they are, and record in the todo file in a line each why." (abridged; the full brief is in the lead's session)

**Interpretation:** add real tests from the review's scratch test `TestReview_draws`, a sentence to the proto comment, vector lines through the generator, a size bound with a test that shows it failing, and four doc corrections; plant the review's faults P13, P17, P19, and P20 to show the tests fail; no production change unless a fault turns up.

**Inferred intent:** the stored meanings and the rule of the draws must be pinned by the tests of defaults themselves before the product owner reads the format change.

### What I did

- **G1.** Two subtests at the end of `TestEngine_defaultExpressions` in `/internal/engine/defaults_test.go`: one counts the draws of each statement of a table (inserts that fail at NOT NULL from a default and from a given NULL, at UNIQUE, in a part of DO UPDATE; DO NOTHING; given values; upserts refused for a type in the proposed row, in `set`, and in `where`; upserts in a read-only transaction), and one has the one instant under a clock that ticks at every read. Planted, each alone, in `/internal/engine/upsert.go` and `/internal/engine/operator.go`: P19 (`_ = row()` before the read-only return), P20 (`_ = row()` before `u.checkTypes()`), the same before `b.types` of WHERE, and `_ = u.compute()` before the proposed row's `checkTypes`. Each failed only the new subtest.
- **G2.** A sentence in the comment of `FUNCTION_STRFTIME` in `/proto/s4ql/v1/commit.proto`, `make generate` (only comment lines change in `/internal/s4qlpb/commit.pb.go`), and four lines at the end of `/internal/engine/testdata/default-vectors.txt` through `go test -run TestDefault_vectorsOfSQLite ./internal/engine/ -vectors`: `%J%J%Q`, `%J%J%`, `%Y` ten times then `%Q`, and then `%`, under the limit 32. P13 and P17 (in `/internal/expr/strftime.go`, `return "", long, long` at the trailing `%` and at `default:`) each fail `TestDefault_vectors` with two lines.
- **G3.** `vectorsTooLarge` with `vectorsLineBound` (64 KiB) and `vectorsFileBound` (4 MiB), checked on the file in `TestDefault_vectors` and on what `TestDefault_vectorsOfSQLite` draws before it compares or writes. A subtest shows it failing for a drawn line of `hex(randomblob(40000))` and at each bound and a byte over it. Planting that tree in the generator and running with `-vectors` failed with `line 8202 of testdata/default-vectors.txt has 80073 bytes, more than 65536: ...` and wrote nothing.
- **Minor.** `/docs/roadmap.md` (the status and the NULL rule), `/internal/format/README.md`, and `/docs/todo/default-expressions.md` (a difference from SQLite outside the range of time, now pinned in the subtest of the range against SQLite, and a section on the review and this round). `/docs/todo/storage-formats.md` gets the new count of the second section, 2,176 lines.

### Why

The review showed that four faults of the rule of draws and of the NULL edge passed every test of defaults; the vectors are the guard of a stored meaning, and the draws are what a caller sees of the host's source.

### What worked

Planting by `perl` on the exact line and restoring from a copy in the scratchpad kept each fault alone; `git status` was clean after each.

### What didn't work

The review's suggested vectors `'A' x 40 || '%Q'` and `'%Y' x 20 || '%'` at the limit 32 do not pin the edge: the first draw gave `error s4ql: text or blob longer than the length limit in a literal` for both, in SQLite as in s4ql, since a format literal longer than the limit fails before `strftime` reads it. I discarded that draw (`git checkout` of the vectors file) and used formats shorter than the limit whose output grows past it.

Planting P20 as `if err := row(); err != nil { return ... }` before `u.bind` also failed an older subtest (`defaults_test.go:843: Expected "not supported", but got "evaluation error"`), since it changes the order of the errors; the review's form, a draw that drops its error, fails only the new one.

### What I learned

The two moving clocks of the tests differ: `moveWithin` adds a millisecond per later read of one statement and is reset by `OnStatement`; `tick` moves at every read. The older subtest uses the first, the new one the second.

### What was tricky

The worktree's guard refuses compound shell commands that mention git in heredocs; the review's prompt had to be written with the Write tool.

### What warrants review

- The proto sentence, which the product owner reads: "NULL comes before that error: a format with a specifier that SQLite 3.54.1 does not have, or with a % at its end that is not part of a %%, gives NULL also where the text before it is too long."
- The self-review panel (Claude fable, OpenAI gpt-6.2-astra high through codex, Gemini 4 Neon High through agy) found no serious issue. Consensus: the WHERE type refusal was not pinned (fixed). Also taken: the proto sentence's "another specifier" read as "other than %f or %J", and a `%` of `%%` (reworded); the bounds tested at their exact edges and named once; the lines checked before the file; the proposed row's type refusal; the doc's count of subtests and the description of P19 and P20; the roadmap's NULL rule; the difference before the range as well as after. Left: checking each line inside the generator loop before SQLite runs (the line is built in memory anyway), the header of the vectors file (comment lines; the rule is about vector lines), and the remark that a test comment names SQLite's buffer (SQLite is the oracle, and the proto describes the same buffer).

### Future work

None beyond what `docs/todo/default-expressions.md` lists as open.
