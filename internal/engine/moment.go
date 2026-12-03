package engine

import (
	"time"

	"maragu.dev/s4ql/internal/host"
)

// moment of a statement: the time of the statement on the host's wall clock, which every call of
// strftime of the statement, and of its subqueries, reads, over all its rows. The statement is one
// Exec or Query, a statement of a text of several, or a statement of a transaction, and each has a
// moment of its own. The moment reads the clock at its first call, after the refusals of the
// expression that calls it and before any value of it is computed, and gives that time at every
// later call. SQLite reads its clock again at each step of a statement; s4ql gives the statement one
// time. A statement that computes no strftime does not read the clock for its moment.
type moment struct {
	host host.Host
	at   time.Time
	read bool
}

// newMoment of a statement that starts, which calls the hook of the tests [Options.started], if it
// is set.
func (e *Engine) newMoment() moment {
	if e.started != nil {
		(*e.started)()
	}
	return moment{host: e.host}
}

// now gives the time of the statement, which it reads from the host at its first call.
func (m *moment) now() time.Time {
	if !m.read {
		m.at, m.read = m.host.Wall(), true
	}
	return m.at
}
