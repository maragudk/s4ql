// Package drivercheck holds the differential test of the database/sql driver of s4ql against
// github.com/mattn/go-sqlite3: the same texts run through the [database/sql.DB] of each, and the
// test compares what an application sees, the results, the rows and their Go types, the columns,
// the errors, and which call fails. The texts run with arguments too, directly and through prepared
// statements that run several times. A call that s4ql refuses for its arguments by its own rule,
// another number of arguments than the statement has parameters or an argument that s4ql does not
// support, is checked against that rule and not run in mattn's SQLite, and the test pins how many
// such calls there are.
//
// The texts also run in transactions, which begin and end on both sides: write transactions that
// commit and that roll back, and read-only transactions, on a pinned connection and through the
// pool, with statements prepared in the transaction and outside it. The oracle's transactions begin
// with `begin immediate`, as s4ql's write transactions take the place of the writer when they begin,
// and a read-only one runs under `pragma query_only`, because mattn ignores ReadOnly. The outcome of
// each commit and roll back is compared, and every table after it. Where s4ql refuses by its own
// rule what SQLite runs, an isolation level other than the default and serializable, a statement
// while rows of its transaction are open, or a second begin on a connection, the call is checked
// against the rule, and the test pins how many there are.
//
// mattn's SQLite is the oracle: the tests of the module above require it to be the C code of the
// SQLite that s4ql pins, byte for byte, so that its messages are the pinned SQLite's. It is a
// driver that s4ql did not write, so it judges what s4ql's driver adds with another reading of
// database/sql than s4ql's own. s4ql is opened as [maragu.dev/s4ql.Open] opens it, on a fake S3
// server in memory, so the test runs the real store client, core, engine, and cache.
//
// Both sides read one clock for strftime. s4ql runs on the production host with a wall clock that
// the test sets, through [maragu.dev/s4ql/internal/hostopen], which is the only seam, and mattn's
// SQLite opens its databases through a VFS of [maragu.dev/s4ql/internal/sqlite/crosscheck/mattnclock]
// with the same clock, so its own strftime computes the answer. The clock stands during each call,
// and moves back between calls, so a statement with strftime is compared as any other. Both sides
// take the bytes of randomblob from one stream, a pure function of the length of the blob: the host
// of s4ql gives those of [maragu.dev/s4ql/internal/sqlite/fixedrandom], and mattn's SQLite has the
// randomblob of [maragu.dev/s4ql/internal/sqlite/crosscheck/mattnrandom].
package drivercheck
