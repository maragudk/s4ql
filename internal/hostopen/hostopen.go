// Package hostopen opens a database of s4ql on a host that the caller gives, where
// [maragu.dev/s4ql.Open] takes the host of production, [host.New], such as a host whose wall clock a
// test sets. It is for the tests of the other modules of the repository, which cannot reach the
// tests' exports of package s4ql. Since it is internal, only code under maragu.dev/s4ql can import
// it, and no production code calls [Open], so it is not part of the API of s4ql.
package hostopen

import (
	"context"
	"database/sql"
	"errors"

	"maragu.dev/s4ql/internal/host"
)

// open is the function of [Set], or nil.
var open func(ctx context.Context, h host.Host, options any) (*sql.DB, error)

// Set the function that [Open] calls. Package s4ql sets it when it is initialized. Set panics if it
// is called again.
func Set(f func(ctx context.Context, h host.Host, options any) (*sql.DB, error)) {
	if open != nil {
		panic("hostopen: set again")
	}
	open = f
}

// Open the database of the options, which are a [maragu.dev/s4ql.Options], on the host h, as
// [maragu.dev/s4ql.Open] opens it on the host of production. It fails if the program does not link
// package s4ql, which sets the function that opens it.
func Open(ctx context.Context, h host.Host, options any) (*sql.DB, error) {
	if open == nil {
		return nil, errors.New("hostopen: package maragu.dev/s4ql is not linked")
	}
	return open(ctx, h, options)
}
