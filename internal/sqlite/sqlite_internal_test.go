package sqlite

import (
	"errors"
	"testing"

	"maragu.dev/is"
)

func TestStmt_RefusalCode(t *testing.T) {
	c, err := Open(":memory:")
	is.NotError(t, err)
	defer func() { is.NotError(t, c.Close()) }()
	for _, reset := range []bool{true, false} {
		s, err := c.Prepare("select abs(-9223372036854775808)")
		is.NotError(t, err)
		_, err = s.Step()
		var want *Error
		is.True(t, errors.As(err, &want))
		// A stale refusal marker alone must never mask another SQLite error.
		s.refused = true
		if reset {
			err = s.Reset()
			is.True(t, !s.refused)
			is.NotError(t, s.Finalize())
		} else {
			err = s.Finalize()
		}
		var got *Error
		is.True(t, errors.As(err, &got), err)
		is.Equal(t, want.Code, got.Code)
	}
}
