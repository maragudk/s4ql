package core

import (
	"bytes"
	"hash/maphash"
	"slices"
	"sync"
	"weak"

	"google.golang.org/protobuf/proto"

	"maragu.dev/s4ql/internal/s4qlpb"
)

// definitions of the tables and the indexes of the cache, as the connections of an instance give them:
// one message for each definition, whichever connection reads it and however often. So two transactions that give
// the same message of a table hold the same definition of it, and what was made from that message holds in both. A message is never changed: what changes a table makes another.
//
// It holds no message and no name, so it needs no bound of its own.
type definitions struct {
	mu      sync.Mutex
	tables  shared[s4qlpb.CreateTable]
	indexes shared[s4qlpb.CreateIndex]
}

// table is the one message that is identical to t. A nil receiver gives t.
func (d *definitions) table(t *s4qlpb.CreateTable) *s4qlpb.CreateTable {
	if d == nil {
		return t
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.tables.get(t.GetTable(), t, func(other *s4qlpb.CreateTable) bool { return identical(t, other) })
}

// index is the one message that is identical to ix. A nil receiver gives ix.
func (d *definitions) index(ix *s4qlpb.CreateIndex) *s4qlpb.CreateIndex {
	if d == nil {
		return ix
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.indexes.get(ix.GetIndex(), ix, func(other *s4qlpb.CreateIndex) bool { return identical(ix, other) })
}

// identical reports whether the messages a and b are the same bit by bit. For [proto.Equal], a default of 0.0 is one of -0.0.
func identical(a, b proto.Message) bool {
	bytesOf := proto.MarshalOptions{Deterministic: true}.Marshal
	x, errX := bytesOf(a)
	y, errY := bytesOf(b)
	return errX == nil && errY == nil && bytes.Equal(x, y)
}

// shared messages by a hash of the name of what they define, each while something else holds it.
type shared[M any] struct {
	seed   maphash.Seed
	byName map[uint64][]weak.Pointer[M]
	// sweep is the number of names at which those without a message are taken out.
	sweep int
}

// get the message of the name that equals reports for, or else m, which is shared from then on.
func (s *shared[M]) get(name string, m *M, equals func(*M) bool) *M {
	gone := func(p weak.Pointer[M]) bool { return p.Value() == nil }
	if s.byName == nil {
		s.seed, s.byName = maphash.MakeSeed(), map[uint64][]weak.Pointer[M]{}
	}
	hash := maphash.String(s.seed, name)
	held := slices.DeleteFunc(s.byName[hash], gone)
	for _, p := range held {
		// The message can have gone since.
		if other := p.Value(); other != nil && equals(other) {
			s.byName[hash] = held
			return other
		}
	}
	s.byName[hash] = append(held, weak.Make(m))
	if len(s.byName) > s.sweep {
		for hash, held := range s.byName {
			if held = slices.DeleteFunc(held, gone); len(held) == 0 {
				delete(s.byName, hash)
			} else {
				s.byName[hash] = held
			}
		}
		s.sweep = 64 + 2*len(s.byName)
	}
	return m
}
