package main

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"golang.org/x/exp/trace"

	"maragu.dev/s4ql/bench"
)

// ns is a time in nanoseconds, which the JSON of this command holds as a number.
type ns int64

// spans of the time of an operation. At each moment one of them holds, the first of these that does.
type spans struct {
	// Count of the operations, and their Total time.
	Count int
	Total ns
	// Store is the time in which the operation waited for a request to the store.
	Store ns
	// Go is the time in which a goroutine of the operation ran Go, and C that in which one was in a call
	// of C or of the system, whether the call used the CPU or waited.
	Go, C ns
	// Ready is the time in which a goroutine of the operation could run and none did, and Idle that in
	// which each waited.
	Ready, Idle ns
	// Switches of an operation between its goroutines and Goroutines that it started.
	Wakes, Goroutines int
}

// opKey names an operation on an engine.
type opKey struct{ Engine, Operation string }

// regionOf gives the type of the region that an operation is in an execution trace.
func regionOf(k opKey) string { return "bench " + k.Engine + " " + k.Operation }

func keyOf(region string) (opKey, bool) {
	rest, ok := strings.CutPrefix(region, "bench ")
	if !ok {
		return opKey{}, false
	}
	engine, operation, ok := strings.Cut(rest, " ")
	return opKey{engine, operation}, ok
}

// spansOf the operations in an execution trace. The goroutines of an operation are the one that runs it,
// and those that they start, but for the ones of the client of the store.
func spansOf(r io.Reader) (map[opKey]*spans, error) {
	reader, err := trace.NewReader(r)
	if err != nil {
		return nil, err
	}
	all := map[opKey]*spans{}
	states := map[trace.GoID]trace.GoState{}
	// The operation that is open, its goroutines, and the time up to which it is counted.
	var open *spans
	var of map[trace.GoID]bool
	var last trace.Time
	store := false
	count := func(now trace.Time) {
		if open == nil {
			return
		}
		d := ns(now.Sub(last))
		last = now
		open.Total += d
		running, called, ready := false, false, false
		for g := range of {
			switch states[g] {
			case trace.GoRunning:
				running = true
			case trace.GoSyscall:
				called = true
			case trace.GoRunnable:
				ready = true
			}
		}
		switch {
		case store:
			open.Store += d
		case running:
			open.Go += d
		case called:
			open.C += d
		case ready:
			open.Ready += d
		default:
			open.Idle += d
		}
	}
	for {
		e, err := reader.ReadEvent()
		if errors.Is(err, io.EOF) {
			return all, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read the execution trace: %w", err)
		}
		switch e.Kind() {
		case trace.EventStateTransition:
			t := e.StateTransition()
			if t.Resource.Kind != trace.ResourceGoroutine {
				continue
			}
			g := t.Resource.Goroutine()
			from, to := t.Goroutine()
			if of[g] || (open != nil && from == trace.GoNotExist && of[e.Goroutine()]) {
				count(e.Time())
			}
			states[g] = to
			switch {
			case open == nil:
			case from == trace.GoNotExist && of[e.Goroutine()] && !store && !ofStore(t.Stack):
				of[g] = true
				open.Goroutines++
			case of[g] && from == trace.GoWaiting && to == trace.GoRunnable && !store:
				open.Wakes++
			case to == trace.GoNotExist:
				delete(of, g)
			}
			if to == trace.GoNotExist {
				delete(states, g)
			}
		case trace.EventRegionBegin:
			k, ok := keyOf(e.Region().Type)
			if !ok {
				continue
			}
			if open != nil {
				return nil, fmt.Errorf("the operation %v began within another", k)
			}
			if all[k] == nil {
				all[k] = &spans{}
			}
			open, of, last, store = all[k], map[trace.GoID]bool{e.Goroutine(): true}, e.Time(), false
			// The goroutine writes the event, so it runs.
			states[e.Goroutine()] = trace.GoRunning
		case trace.EventRegionEnd:
			if _, ok := keyOf(e.Region().Type); ok && open != nil {
				count(e.Time())
				open.Count++
				open, of = nil, nil
			}
		case trace.EventLog:
			if l := e.Log(); l.Category == bench.TraceStore {
				count(e.Time())
				store = l.Message == bench.TraceBegin
			}
		}
	}
}

// ofStore says whether the stack is one of the client of the store.
func ofStore(s trace.Stack) bool {
	for f := range s.Frames() {
		if isStore(frame{function: f.Func}) {
			return true
		}
	}
	return false
}
