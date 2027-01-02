package engine

import (
	"context"
	"iter"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
)

// shuffle is the random order of ORDER BY random(): a sort of the rows by a random integer of the host for each. Two rows that draw
// the same integer, one time in 2^64, come in the order in which the engine reads them.
//
// SQLite computes random() for each row that it sorts, and so the rows are any permutation of those of the select. Here every row is
// computed before a LIMIT takes the first of them, so an error in any row is that of the statement, whichever rows come first.
type shuffle struct {
	how    reading
	random func() uint64
	// limited is whether the select has a LIMIT, of n rows.
	limited bool
	n       int64
}

// of the rows of src, the first of them that the LIMIT says.
func (s *shuffle) of(src source) source {
	if read := src.scanned(); read != nil {
		read.shuffled = true
	}
	src = &shuffledRows{source: src, shuffle: s}
	if s.limited {
		src = &limit{src: src, n: s.n}
	}
	return src
}

// shuffledRows are the rows of the source in a random order.
type shuffledRows struct {
	source
	*shuffle
}

func (r *shuffledRows) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return cursorRows(r.cursor(ctx))
}

func (r *shuffledRows) cursor(ctx context.Context) *spoolCursor {
	readAhead(r.source, everyRow)
	put := func(ctx context.Context, s *core.ReadSpool, row []*s4qlpb.Value, _ int64) error {
		n := r.random()
		if r.how.bugs.randomSettled {
			// The planted bug gives every row one integer.
			n = 0
		}
		key := s4qlpb.Value_builder{Integer: new(int64(n))}.Build()
		if err := s.Put(ctx, []*s4qlpb.Value{key}, cloneValues(row)); err != nil {
			return err
		}
		if r.how.bugs.randomRepeats && n%4 == 0 {
			// The planted bug draws a row again.
			return s.Put(ctx, []*s4qlpb.Value{key}, cloneValues(row))
		}
		return nil
	}
	return bufferedSpool(ctx, r.source, r.how.e, r.how.usage, []bool{false}, put)
}
