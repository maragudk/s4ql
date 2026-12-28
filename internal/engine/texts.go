package engine

import (
	"strings"
	"sync"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// The most texts that an [Engine] keeps the plans of, the longest one, and the bytes of all of them. They
// bound the memory of the plans, which grows with the texts.
const (
	maxTexts      = 256
	maxText       = 8 << 10
	maxTextsBytes = 256 << 10
)

// planned is a text of one select, insert, update, or delete that passed [stmt.Check] or [stmt.Split], with
// its plan. Many statements use it, also at the same time, so nothing may change it or what it holds. It
// comes from the text alone: the tables, the columns, and the indexes that the plan names are looked up in
// the transaction of each statement that runs it, and so are its arguments, its time, and its draws, so it
// never goes stale, whatever becomes of the schema.
type planned struct {
	statement stmt.Statement
	plan      Plan
	// text is the statement's own, as [planOf] gives it.
	text string
	// part of [stmt.Split], for a text that it read, with the statement.
	part stmt.Part
	// used is the value of [plannedTexts.uses] at the last use.
	used uint64
}

// plannedKey of a planned text. The two ways to read a text refuse different ones.
type plannedKey struct {
	src string
	// split is whether [stmt.Split] read the text, and not [stmt.Check].
	split bool
}

// plannedTexts of the statements that an engine ran last, with their plans, so that a statement that runs again is
// not read and planned again.
type plannedTexts struct {
	mu    sync.Mutex
	byKey map[plannedKey]*planned
	uses  uint64
	bytes int
	// read counts the texts that were not here, and were read.
	read uint64
}

// get what was kept for the text, or nil.
func (t *plannedTexts) get(key plannedKey) *planned {
	t.mu.Lock()
	defer t.mu.Unlock()
	p := t.byKey[key]
	if p == nil {
		t.read++
		return nil
	}
	t.uses++
	p.used = t.uses
	return p
}

// keep p for the text, unless it is too long, its statement changes the schema, or a run changes its
// statement, as [stmt.Statement.Shared] says, in place of the texts that were used least recently.
func (t *plannedTexts) keep(key plannedKey, p *planned) {
	switch p.plan.(type) {
	case *Query, *Insert, *Update, *Delete:
	default:
		return
	}
	if len(key.src) > maxText || !p.statement.Shared() {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.byKey[key] != nil {
		return
	}
	for len(t.byKey) >= maxTexts || t.bytes+len(key.src) > maxTextsBytes {
		var oldest plannedKey
		var least *planned
		for key, p := range t.byKey {
			if least == nil || p.used < least.used {
				oldest, least = key, p
			}
		}
		delete(t.byKey, oldest)
		t.bytes -= len(oldest.src)
	}
	if t.byKey == nil {
		t.byKey = map[plannedKey]*planned{}
	}
	t.uses++
	p.used = t.uses
	t.byKey[key] = p
	t.bytes += len(key.src)
}

// keepsTexts reports whether an engine with the planted bugs b keeps the plans of texts. With a planted bug
// it keeps none, since some change a statement or keep what they need by its plan.
func (b bugs) keepsTexts() bool {
	return b == (bugs{})
}

// owned is a copy of the text src if the engine can keep it, since src can be a part of a longer text, which
// the statement would hold with it.
func (e *Engine) owned(src string) string {
	if !e.keepsTexts || len(src) > maxText {
		return src
	}
	return strings.Clone(src)
}

// checked is the text src as [check] checks it, with its plan.
func (e *Engine) checked(src string) (*planned, error) {
	keeps, key := e.keepsTexts, plannedKey{src: src}
	if keeps {
		if p := e.texts.get(key); p != nil {
			return p, nil
		}
	}
	src = e.owned(src)
	key.src = src
	s, err := check(src)
	if err != nil {
		return nil, err
	}
	p := &planned{statement: s}
	if !keeps {
		// The planted bugs may change the statement before it is planned.
		return p, nil
	}
	p.plan, p.text = planOf(s, src)
	e.texts.keep(key, p)
	return p, nil
}

// one is the text src of one statement as [stmt.Split] read it before, or nil. A text that is read now goes
// through [Engine.keepOne].
func (e *Engine) one(src string) *planned {
	if !e.keepsTexts {
		return nil
	}
	return e.texts.get(plannedKey{src: src, split: true})
}

// keepOne keeps the text src of the one statement of part, which [stmt.Split] read, and gives its plan, or
// nil if the engine keeps none.
func (e *Engine) keepOne(src string, part stmt.Part) *planned {
	if !e.keepsTexts {
		return nil
	}
	p := &planned{statement: part.Statement, part: part}
	p.plan, p.text = planOf(part.Statement, src)
	e.texts.keep(plannedKey{src: src, split: true}, p)
	return p
}
