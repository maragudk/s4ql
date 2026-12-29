// Package hostopen opens a database of s4ql as [maragu.dev/s4ql.Open] does, but on a host that the
// caller gives, such as one whose wall clock a test sets, and with a seed of the directions in which
// its queries read their rows. It is for tests only, and is not part of the API of s4ql: being
// internal, it can be imported only from under maragu.dev/s4ql.
package hostopen

import (
	"context"
	"database/sql"
	"errors"

	"maragu.dev/s4ql/internal/host"
)

// open is the function of [Set], or nil.
var open func(ctx context.Context, h host.Host, directions *uint64, options any) (*sql.DB, error)

// Set the function that [Open] calls, which opens a database of the options, a
// [maragu.dev/s4ql.Options], on the host h, with the seed directions, as [Open] says. Set panics if
// it is called again.
func Set(f func(ctx context.Context, h host.Host, directions *uint64, options any) (*sql.DB, error)) {
	if open != nil {
		panic("hostopen: set again")
	}
	open = f
}

// Open the database of the options, which are a [maragu.dev/s4ql.Options], on the host h, with the
// function of [Set]. directions, if not nil, is the seed of the directions in which the writes with a RETURNING of the
// instance read their rows, forward or backward, so that a run can be had again; nil draws each from
// the host, as in production. It fails if no function is set.
func Open(ctx context.Context, h host.Host, directions *uint64, options any) (*sql.DB, error) {
	if open == nil {
		return nil, errors.New("hostopen: no function to open a database is set")
	}
	return open(ctx, h, directions, options)
}
