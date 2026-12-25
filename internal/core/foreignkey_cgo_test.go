//go:build cgo

// The test in this file is of a read whose context ends within a step of SQLite, which the binding of
// the browser runs to its end.

package core_test

import (
	"context"
	"math"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/ctxtest"
)

func TestTx_Children_interrupt(t *testing.T) {
	t.Run("should stop each of its reads within a step of SQLite, and leave the transaction as it was", func(t *testing.T) {
		w := newWorld(t)
		var o core.Options
		o.ProgressPeriod(1)
		d := w.serve(t, "a", o)
		steps := append(family(), upsert("p", 1, 1))
		for k := range 20 {
			steps = append(steps, upsert("c", k, nil, nil, nil))
		}
		transact(t, d, append(steps, upsert("c", 20, 1, nil, nil))...)
		write(t, d, func(tx *core.Tx) {
			all, err := tx.References(t.Context(), "p")
			is.NotError(t, err)
			r := all[len(all)-1]
			for _, read := range []func(ctx context.Context) error{
				// No row has the value, so the sequence ends after its first search.
				func(ctx context.Context) error {
					for _, err := range tx.Children(ctx, r, row(2)) {
						return err
					}
					return nil
				},
				func(ctx context.Context) error {
					return tx.Keys(t.Context(), "c", func(k *core.KeySet) error { return k.AddChildren(ctx, r.Columns, row(1)) })
				},
			} {
				whole := ctxtest.EndAtErr(t.Context(), math.MaxInt)
				is.NotError(t, read(whole))
				within := 0
				for n := 1; n <= whole.Calls(); n++ {
					ctx := ctxtest.EndAtErr(t.Context(), n)
					is.Error(t, context.Canceled, read(ctx))
					if ctx.EndedBy() == progressHandler {
						within++
					}
				}
				// Each of the 21 rows takes a look at least.
				is.True(t, within > 20, "too few stops within a step")
				is.NotError(t, read(t.Context()))
			}
		})
	})
}
