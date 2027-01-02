package engine

import (
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"

	"google.golang.org/protobuf/proto"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// The most texts that an [Engine] keeps the plans of, the longest one, the most bytes of one with its
// statement and its plan, and the most of all of them. A plan is not bounded by its text: a usual one takes a
// hundred times the bytes of its text, and one whose CTEs read each other, or with a parameter of a large
// number, takes thousands.
const (
	maxTexts      = 256
	maxText       = 8 << 10
	maxPlanBytes  = 128 << 10
	maxTextsBytes = 4 << 20
)

// planned is a text of one select, insert, update, or delete that passed [stmt.Check] or [stmt.Split], with
// its plan. Many statements use it, also at the same time, so nothing may change it or what it holds, but for its
// resolution, which one takes the place of another. The plan
// comes from the text alone: the tables, the columns, and the indexes that it names are looked up in
// the transaction of each statement that runs it, and so are its arguments, its time, and its draws, so it
// never goes stale, whatever becomes of the schema. The resolution comes from the schema too, and says from which:
// see [resolution].
type planned struct {
	statement stmt.Statement
	plan      Plan
	// text is the statement's own, as [planOf] gives it.
	text string
	// part of [stmt.Split], for a text that it read, with the statement.
	part stmt.Part
	// used is the value of [plannedTexts.uses] at the last use.
	used uint64
	// bytes that the value takes with all that it holds, as [bytesLeft] counts them, and resolved those of them
	// that its resolution takes.
	bytes, resolved int
	// again is whether a run found the value kept. The first run of a text leaves no resolution, which most texts of an
	// application that writes its values into them would never use.
	again atomic.Bool
	// resolution that the last run that made one left, or nil, and unkept whether none is to be made, since one took too
	// many bytes or the value is not kept any more.
	resolution atomic.Pointer[resolution]
	unkept     atomic.Bool
	// words are the names of the text.
	words *textNames
	// described is what a report says of the statement, for a text with a plan.
	described described
}

// unkept is the text src of a statement that no run finds kept, with its names alone.
func unkept(src string) *planned { return &planned{words: namesInText(src)} }

// names of the text of p, or nil for no text.
func (p *planned) names() *textNames {
	if p == nil {
		return nil
	}
	return p.words
}

// bytesLeft of the bytes left after those that v points to or holds beside its own, or a negative number if
// they are not enough, or if v holds something that has no size, such as a function. What v points to twice
// counts once, by seen, since the bodies of CTEs point to each other.
func bytesLeft(v reflect.Value, left int, seen map[unsafe.Pointer]struct{}) int {
	if left < 0 {
		return left
	}
	switch v.Kind() {
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
	case reflect.String:
		return left - v.Len()
	case reflect.Pointer:
		if v.IsNil() {
			return left
		}
		if _, ok := seen[v.UnsafePointer()]; !ok {
			seen[v.UnsafePointer()] = struct{}{}
			if v.Type().Implements(reflect.TypeFor[proto.Message]()) {
				m := reflect.NewAt(v.Type().Elem(), v.UnsafePointer()).Interface().(proto.Message)
				return left - messageBytes(m.ProtoReflect())
			}
			return bytesLeft(v.Elem(), left-int(v.Type().Elem().Size()), seen)
		}
	case reflect.Interface:
		if !v.IsNil() {
			return bytesLeft(v.Elem(), left-int(v.Elem().Type().Size()), seen)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			left = bytesLeft(v.Field(i), left, seen)
		}
	case reflect.Array, reflect.Slice:
		if v.Kind() == reflect.Slice {
			left -= v.Cap() * int(v.Type().Elem().Size())
		}
		if k := v.Type().Elem().Kind(); reflect.Bool <= k && k <= reflect.Float64 {
			return left
		}
		for i := range v.Len() {
			if left < 0 {
				return left
			}
			left = bytesLeft(v.Index(i), left, seen)
		}
	case reflect.Map:
		// A map has room for more than its entries, at most about twice as many, and a byte beside each.
		left -= 2 * v.Len() * int(1+v.Type().Key().Size()+v.Type().Elem().Size())
		for i := v.MapRange(); left >= 0 && i.Next(); {
			left = bytesLeft(i.Value(), bytesLeft(i.Key(), left, seen), seen)
		}
	default:
		if !v.IsZero() {
			return -1
		}
	}
	return left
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
	// bytes is the sum of [planned.bytes].
	bytes int
	// read counts the texts that were not here, and were read, and resolved the resolutions that runs left.
	read, resolved uint64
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
	p.again.Store(true)
	return p
}

// keep p for the text, unless it or its plan is too long, its statement changes the schema, or a run changes its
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
	left := bytesLeft(reflect.ValueOf(p), maxPlanBytes-len(key.src), map[unsafe.Pointer]struct{}{})
	if left < 0 {
		return
	}
	p.bytes = maxPlanBytes - left
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.byKey[key] != nil {
		return
	}
	t.makeRoom(maxTexts-1, maxTextsBytes-p.bytes)
	if t.byKey == nil {
		t.byKey = map[plannedKey]*planned{}
	}
	t.uses++
	p.used = t.uses
	t.byKey[key] = p
	t.bytes += p.bytes
}

// makeRoom leaves at most so many texts and so many bytes, those that were used last. It needs t.mu.
func (t *plannedTexts) makeRoom(texts, bytes int) {
	for len(t.byKey) > texts || t.bytes > bytes {
		var oldest plannedKey
		var least *planned
		for key, p := range t.byKey {
			if least == nil || p.used < least.used {
				oldest, least = key, p
			}
		}
		delete(t.byKey, oldest)
		t.bytes -= least.bytes
		least.unkept.Store(true)
	}
}

// resolve p, in place of the resolution that it has, unless res takes too many bytes beside its plan, in place of
// the texts that were used least recently.
func (t *plannedTexts) resolve(p *planned, res *resolution) {
	left := bytesLeft(reflect.ValueOf(&res).Elem(), maxPlanBytes, map[unsafe.Pointer]struct{}{})
	t.mu.Lock()
	defer t.mu.Unlock()
	if p.unkept.Load() {
		return
	}
	t.resolved++
	plan := p.bytes - p.resolved
	size := maxPlanBytes - left
	if left < 0 || plan+size > maxPlanBytes {
		p.unkept.Store(true)
		res, size = nil, 0
	}
	p.resolution.Store(res)
	t.bytes += size - p.resolved
	p.resolved, p.bytes = size, plan+size
	t.makeRoom(maxTexts, maxTextsBytes)
}

// keepsTexts reports whether an engine with the planted bugs b keeps the plans of texts. With a planted bug
// it keeps none, since some change a statement or keep what they need by its plan, but for those of what it keeps.
func (b bugs) keepsTexts() bool {
	b.resolvedBugs = resolvedBugs{}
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
	p := &planned{statement: s, words: namesInText(src)}
	if !keeps {
		// The planted bugs may change the statement before it is planned.
		return p, nil
	}
	p.plan, p.text = planOf(s, src)
	p.described = describe(s)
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
	p := &planned{statement: part.Statement, part: part, words: namesInText(src)}
	p.plan, p.text = planOf(part.Statement, src)
	p.described = describe(part.Statement)
	e.texts.keep(plannedKey{src: src, split: true}, p)
	return p
}
