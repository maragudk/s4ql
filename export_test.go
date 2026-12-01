package s4ql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/host"
	"maragu.dev/s4ql/internal/store"
)

// MaxOpenConns is [maxOpenConns].
var MaxOpenConns = maxOpenConns

// FileLimit is [fileLimit].
var FileLimit = fileLimit

// PublicError is [publicError].
var PublicError = publicError

// Value is [value].
var Value = value

// OpenStore is [Open] on the store s and the host h, with the options co of the storage core. Of
// the options o it uses what does not name the store, and the endpoint, the bucket, and the prefix
// for the identity of the database, in place of co.Identity.
func OpenStore(ctx context.Context, h host.Host, s store.Store, o Options, co core.Options) (*sql.DB, error) {
	return storeOpener(h, s, o, co).openDB(ctx)
}

// OpenStoreClosing is [OpenStore], and gives a channel that is closed once the close of the
// instance's connector has begun.
func OpenStoreClosing(ctx context.Context, h host.Host, s store.Store, o Options, co core.Options) (*sql.DB, <-chan struct{}, error) {
	closing := make(chan struct{})
	db, err := (&opener{connect: func(ctx context.Context, d driver.Driver, maxOpen int) (*connector, error) {
		c, err := newConnector(ctx, h, s, o, co, d, maxOpen)
		if err != nil {
			return nil, err
		}
		c.onCloseStart = func() { close(closing) }
		return c, nil
	}}).openDB(ctx)
	if err != nil {
		return nil, nil, err
	}
	return db, closing, nil
}

// OpenOwnedStore is [OpenStore] on a store that the instance owns, and closes, as it does the store
// that [Open] makes.
func OpenOwnedStore(ctx context.Context, h host.Host, s interface {
	store.Store
	io.Closer
}, o Options, co core.Options) (*sql.DB, error) {
	return (&opener{connect: func(ctx context.Context, d driver.Driver, maxOpen int) (*connector, error) {
		return ownedConnector(ctx, h, s, o, co, d, maxOpen)
	}}).openDB(ctx)
}

// RegisterStore is [Register] on the store s and the host h, with the options co of the storage
// core.
func RegisterStore(name string, h host.Host, s store.Store, o Options, co core.Options) {
	sql.Register(name, storeOpener(h, s, o, co))
}

func storeOpener(h host.Host, s store.Store, o Options, co core.Options) *opener {
	return &opener{connect: func(ctx context.Context, d driver.Driver, maxOpen int) (*connector, error) {
		return newConnector(ctx, h, s, o, co, d, maxOpen)
	}}
}
