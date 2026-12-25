package engine

import (
	"context"
	"iter"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
)

// oneChild is a transaction whose references have one child each, with a delete that ends a context.
type oneChild struct {
	fakeTx
	end func()
}

func (oneChild) children(context.Context, core.Reference, []*s4qlpb.Value) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) { yield([]*s4qlpb.Value{null()}, nil) }
}

func (x oneChild) delete(context.Context, string, []*s4qlpb.Value) (bool, error) {
	x.end()
	return true, nil
}

func TestActions_act(t *testing.T) {
	t.Run("should fail with the error of a context that ends with the delete of the last child", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		a := &actions{w: oneChild{end: cancel}, tables: map[string]actionTable{"c": {key: []int{0}}}}
		is.Error(t, context.Canceled, a.act(ctx, core.Reference{Child: "c", OnDelete: s4qlpb.DeleteAction_DELETE_ACTION_CASCADE}, nil, 0))
		is.Equal(t, int64(1), a.deleted)
	})
}
