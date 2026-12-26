# Findings of the review by codex

A review of the engine and the storage core by codex on 2026-12-25 gave seven findings. This file has what was decided for three of them, and what is open.

## The writer lock, the errors of a cast, and the advice that differs (2026-12-25)

### Decisions

- **One side gives back the writer lock.** `Tx.leave` looked in one critical section at whether the transaction was ended while its call ran, and lowered the number of calls in a second. An end for the lease (`DB.endForLease`) that came between the two still saw the call, and left the roll back and the lock to it, and the call had looked already. So neither gave the lock back, and the instance refused every write until it closed. `Tx.leave` now looks and lowers the number in one critical section. `ReadTx.leave` had the same shape, and does so too. `DB.unuse` is split for this into `unuse` and `unuseLocked`. `Tx.end` is as it was: it takes the transaction from the lease task in the section in which it looks.
- **The rule:** a call looks for work that was left to it in the critical section in which it lowers the count. The planted bug `leaveInTwoLooks` puts the two sections back with a yield between them, and `idling` finds it.
- **A row of an `insert` with a `cast` is not in SQLite's coroutine.** SQLite computes the rows of `values` in a coroutine, and compares their numbers of values while it parses. Where the first row of such a coroutine has a value that is a `cast`, outside any other expression, it does not join the next row to it but writes a `union all`, whose numbers it compares after it has looked up the table and the names of the columns. `stmt.partsOf` splits the rows so, and `stmt.RowsError` and `stmt.NamesError` give the errors in that order. The finding named one statement, `insert into t (nope) values (cast(1 as int)), (2, 3)`; the rule covers all.
- **The advice of a refusal says where its rewrite differs.** `replace into` and `insert or replace` with `on conflict` delete a row that another unique value meets, and give a `not null` column its default. `or ignore` also skips a row with `null` in a `not null` column. `or fail` keeps the rows before the one that fails, but not after an error of a foreign key, and its rewrite of a statement for each row differs where a row references a later one, and takes what a row or a default computes from the current time as arguments, since each statement reads the clock. Each message now names the condition under which the advice gives the same rows. `on update restrict` says when the rows that reference a value are looked for. `on update cascade`, `set default`, and `set null`, and `on delete set default`, change the rows that reference in a step of their own, so their messages say that the statement must not read the columns that the step changes first, and those of `on update` that it must not set them either. The same holds for two keys with one column, and for a key to a column that another key sets to `null`, whose messages say it too. For two keys with one column the message also leaves out a row that one `delete` reaches by both, since the order of the two actions, which SQLite does not document, then decides whether the row stays, or which of its columns do.
- **Advice is not measured against a statement that SQLite refuses.** `insert or ignore ... on conflict (v) do nothing` fails in SQLite where `v` is not unique, and its rewrite without the columns runs. `insert or fail` with rows of other numbers of values fails before it writes, and its rewrite of a statement for each row keeps the first. The text was wrong before the advice, so the messages do not say it. Neither do they say where a rewrite fails and the form does not, such as a key of several columns of which one is `not null`. Nor do they say what differs only for `on conflict fail` of a constraint beside a `do update` that breaks one, for the evaluation error of a later row beside `returning`, for a default of `on update set default` that reads the time, or for a `delete` whose condition reads the clock or draws a random number, which the `update` before it would do again.
- **One generated rewrite does not follow its message.** For two keys with one column, the profile `foreignkeys` goes on with the statement that keeps `on delete set null`. Another statement there changes the sequences of that profile, so it waits for a change that does so anyway. `TestEngine_foreignKeyRewrites` follows the message.
- **The event of a statement has no new attribute.** A failed insert has SQLite's codes and message, and a lost transaction has its event already.

### Known differences from SQLite

None is new.

### What codex's blocked run left open

One of its blocked runs said, without a statement or a cause, that the lease and the path of a commit may fail where a store applies writes, answers reads, and loses the answer to every write. It does not: `Commit` reads the manifest after its second swap without an answer, finds the commit there, and returns no error, and the commit is there once, also after the store answers again. A subtest of `TestTx_Commit_unknownOutcome` runs it.

### Open

- Nothing checks that every place that lowers a count looks for left work under the same lock. The planted bug covers the one place that failed.
