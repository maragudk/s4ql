package stmttest_test

import (
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestSameRefusal(t *testing.T) {
	const want = "s4ql: not supported: sheep (at offset 7)"
	for _, test := range []struct {
		name, got string
		expected  bool
	}{
		{"should take the refusal", want, true},
		{"should take the refusal with advice", "s4ql: not supported: sheep; shear them (at offset 7)", true},
		{"should refuse another offset", "s4ql: not supported: sheep; shear them (at offset 8)", false},
		{"should refuse another refusal", "s4ql: not supported: sheep of wool; shear them (at offset 7)", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			is.Equal(t, test.expected, stmttest.SameRefusal(test.got, want))
		})
	}
}
