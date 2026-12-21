package sqlite

import "errors"

// ErrTempLimit means the VFS refused to grow a disposable temporary file.
var ErrTempLimit = errors.New("sqlite: temporary file size limit exceeded")

// SetTempBudget for sorts and ephemeral tables opened from now on.
// A nil budget puts no limit on them. Each file keeps its original
// budget until close. Return the previous budget for nested calls.
func (c *Conn) SetTempBudget(b *TempBudget) *TempBudget {
	old := c.budget
	c.budget = b
	return old
}
