package testshard

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
)

// Example of one or more rare kinds reached by a single run of a generated check.
type Example struct {
	Test, Run string
	Seed      uint64
	Least     map[string]int
}

// Check the tally of this seed alone, before it is added to any other seed's.
func (e Example) Check(t testing.TB, got map[string]int) {
	t.Helper()
	for kind, n := range e.Least {
		if got[kind] < n {
			t.Errorf("%s %s seed %d reached %q %d times, want at least %d", e.Test, e.Run, e.Seed, kind, got[kind], n)
		}
	}
}

// Pins in a file of examples.
type Pins []Example

// Extra gives the pinned seeds outside a sample that ends just before firstUnused.
// A larger sample already includes them, so they must not be counted twice.
func (p Pins) Extra(test, run string, firstUnused uint64) []uint64 {
	var seeds []uint64
	for _, e := range p {
		if e.Test == test && e.Run == run && e.Seed >= firstUnused {
			seeds = append(seeds, e.Seed)
		}
	}
	return seeds
}

// Examples groups the required kinds by seed in file order.
func Examples(text string) (Pins, error) {
	var pins Pins
	for line := range strings.Lines(text) {
		if strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if len(f) != 5 {
			return nil, fmt.Errorf("want five columns in %q", line)
		}
		s, err := strconv.ParseUint(f[2], 10, 64)
		if err != nil {
			return nil, err
		}
		n, err := strconv.Atoi(f[3])
		if err != nil || n < 1 || f[4] == "" {
			return nil, fmt.Errorf("invalid kind or count in %q", line)
		}
		var least map[string]int
		for _, e := range pins {
			if e.Test == f[0] && e.Run == f[1] && e.Seed == s {
				least = e.Least
				break
			}
		}
		if least == nil {
			least = map[string]int{}
			pins = append(pins, Example{f[0], f[1], s, least})
		}
		if least[f[4]] > 0 {
			return nil, fmt.Errorf("repeated kind in %q", line)
		}
		least[f[4]] = n
	}
	if len(pins) == 0 {
		return nil, fmt.Errorf("no examples")
	}
	return pins, nil
}
