package core

import (
	"slices"
	"sync"
	"weak"

	"google.golang.org/protobuf/proto"

	"maragu.dev/s4ql/internal/s4qlpb"
)

// definitions of the tables and the indexes of the cache, as the connections of an instance give them to callers:
// one message for each definition, whichever connection reads it and however often. So two transactions that give a
// caller the same message of a table hold the same definition of it, and what the caller made from that message
// holds in both. A message is never changed: what changes a table makes another.
//
// It holds a message only as long as a connection or a caller does, so it needs no bound of its own.
type definitions struct {
	mu      sync.Mutex
	tables  shared[s4qlpb.CreateTable]
	indexes shared[s4qlpb.CreateIndex]
}

// table is the one message that equals t. A nil receiver gives t.
func (d *definitions) table(t *s4qlpb.CreateTable) *s4qlpb.CreateTable {
	if d == nil {
		return t
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.tables.get(fold(t.GetTable()), t, func(other *s4qlpb.CreateTable) bool { return proto.Equal(t, other) })
}

// index is the one message that equals ix. A nil receiver gives ix.
func (d *definitions) index(ix *s4qlpb.CreateIndex) *s4qlpb.CreateIndex {
	if d == nil {
		return ix
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.indexes.get(fold(ix.GetIndex()), ix, func(other *s4qlpb.CreateIndex) bool { return proto.Equal(ix, other) })
}

// shared messages by the folded name of what they define, each while something else holds it.
type shared[M any] struct {
	byName map[string][]weak.Pointer[M]
	// sweep is the number of names at which those without a message are taken out.
	sweep int
}

// get the message of the name that equals reports for, or else m, which is shared from then on.
func (s *shared[M]) get(name string, m *M, equals func(*M) bool) *M {
	gone := func(p weak.Pointer[M]) bool { return p.Value() == nil }
	held := slices.DeleteFunc(s.byName[name], gone)
	for _, p := range held {
		// The message can have gone since.
		if other := p.Value(); other != nil && equals(other) {
			s.byName[name] = held
			return other
		}
	}
	if s.byName == nil {
		s.byName = map[string][]weak.Pointer[M]{}
	}
	s.byName[name] = append(held, weak.Make(m))
	if len(s.byName) > s.sweep {
		for name, held := range s.byName {
			if held = slices.DeleteFunc(held, gone); len(held) == 0 {
				delete(s.byName, name)
			} else {
				s.byName[name] = held
			}
		}
		s.sweep = 64 + 2*len(s.byName)
	}
	return m
}
