// Package bench runs workloads of small transactions through [maragu.dev/s4ql] and through plain
// SQLite, compares every answer of the two, and measures how long each takes.
//
// [Run] runs the workloads. Each is a schema, a load of its tables, and a stream of operations, all
// drawn from one seed, so that both engines, every repetition, and every commit of s4ql do the same
// work. An operation is one or more statements, in a transaction or not, and is written once: the
// same code runs on both engines through [database/sql], and what each statement gives is compared
// value by value and bit by bit. A difference, or an error of either engine, fails the run before
// any time is reported.
//
// s4ql is opened as an application opens it, with [maragu.dev/s4ql.Open], on a fake S3 server in this
// process, so the client of the store, the core, the engine, and the cache are the real ones. SQLite
// is that of github.com/mattn/go-sqlite3, which bundles the C code that s4ql pins.
//
// The README says how to run it and how to read a result.
package bench
