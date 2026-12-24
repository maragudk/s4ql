package engine

import (
	"time"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/host"
)

// moment of a statement: the time of the statement on the host's wall clock, which every call of a
// function of date and time of the statement, and of its subqueries, reads, over all its rows. The
// statement is one Exec or Query, a statement of a text of several, or a statement of a transaction,
// and each has a moment of its own. The moment reads the clock at its first call, and gives that time at every
// later call. SQLite reads its clock again at each step of a statement; s4ql gives the statement one
// time. A statement that computes no date or time does not read the clock for its moment.
type moment struct {
	host host.Host
	// planted changes the clock for the planted bugs of the time, or is nil.
	planted func(now func() time.Time) func() time.Time
	// like is LIKE with a planted bug, or nil.
	like expr.LikeFunc
	at   time.Time
	read bool
	// fault planted in the expressions, for the tests of this package: see [bugs.fault].
	fault expr.Fault
}

// newMoment of a statement that starts, which calls [Options.started], if it is set.
func (e *Engine) newMoment() moment {
	if e.started != nil {
		(*e.started)()
	}
	return moment{host: e.host, planted: e.plantedClock(), fault: e.bugs.fault(), like: e.bugs.like()}
}

// env of the statement for its expressions: [moment.now] for its time, and the host's random bytes,
// which every call of randomblob draws anew.
func (m *moment) env() expr.Env {
	now := m.now
	if m.planted != nil {
		now = m.planted(now)
	}
	return expr.Env{Now: now, Random: m.host.Random, Fault: m.fault, Like: m.like}
}

// now gives the time of the statement, which it reads from the host at its first call.
func (m *moment) now() time.Time {
	if !m.read {
		m.at, m.read = m.host.Wall(), true
	}
	return m.at
}
