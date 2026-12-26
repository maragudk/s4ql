package stmttest

import (
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// refusedSequence draws the calls of [Profile.Refusals]: statements with refused forms, as [DrawRefused] draws
// them, each followed by the statement that its message says to write, writes to the tables, and their setup
// again now and then.
type refusedSequence struct {
	setup []string
	// queue holds the setup, and the statements that follow the advice of a refusal.
	queue []Call
}

// newRefusedSequence draws the rows of the tables.
func newRefusedSequence(r Rand) *refusedSequence {
	s := &refusedSequence{setup: RefusedSetup(r)}
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	return s
}

// next call: one of the queue, a statement with refused forms, a write, or the setup.
func (s *refusedSequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	switch r.IntN(25) {
	case 0:
		batch := Call{Src: strings.Join(s.setup, "; "), Statements: len(s.setup), Each: true}
		for range s.setup {
			batch.Supports = append(batch.Supports, true)
		}
		return batch
	case 1, 2:
		return s.write(r)
	}
	refused := DrawRefused(r)
	c := Call{Src: refused.Src, Args: refused.Args, Query: refused.Table == "", Refused: &refused}
	_, err := stmt.Check(c.Src)
	src, args, ok := FollowStatement(err.Error(), c.Src, c.Args)
	if !ok {
		c.Refusal, c.Advice = "without a statement", "; "
		return c
	}
	if _, err := stmt.Check(src); err != nil {
		c.Refusal, c.Advice = "with a statement that is refused in turn", "; it is refused in turn for "
		return c
	}
	c.Refusal, c.Advice = "with a statement", "; write this statement, which gives the same rows"
	s.queue = append(s.queue, Call{Src: src, Args: args, Query: c.Query, Supported: true})
	return c
}

func (s *refusedSequence) write(r Rand) Call {
	number := func() any { return []any{int64(0), int64(1), int64(2), int64(3), nil}[r.IntN(5)] }
	key := int64(1 + r.IntN(12))
	c := Call{Supported: true}
	switch r.IntN(4) {
	case 0:
		c.Src, c.Args = "insert into jobs (k, g, h, s, done) values (?, ?, ?, ?, ?) on conflict (k) do nothing", []any{key, number(), int64(r.IntN(4)), []any{"a", "A", "b ", nil}[r.IntN(4)], number()}
	case 1:
		c.Src, c.Args = "insert into people (p, k, name) values (?, ?, ?) on conflict (p) do nothing", []any{key, number(), []any{"a", "B", nil}[r.IntN(3)]}
	case 2:
		c.Src, c.Args = "update jobs set g = ?, done = ? where k = ?", []any{number(), number(), key}
	default:
		c.Src, c.Args = "delete from "+[]string{"jobs where k", "people where p"}[r.IntN(2)]+" = ?", []any{key}
	}
	return c
}
