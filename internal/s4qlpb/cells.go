package s4qlpb

// Cells are the values of a row in one allocation, where a [Value] of its own takes two: the message, and
// what it holds. The cells stay in memory while any value of them does.
type Cells []cell

type cell struct {
	value   Value
	integer value_Integer
	real    value_Real
	text    value_Text
}

// null is what every [Value] of [Cells] that is NULL holds. The message of NULL has no fields, so nothing
// can change it.
var null = value_Null{Null: &Null{}}

// NewCells for a row of n values, none of which is set.
func NewCells(n int) Cells {
	return make(Cells, n)
}

// Values of the cells, in their order. A cell that is set later is set in them too.
func (c Cells) Values() []*Value {
	row := make([]*Value, len(c))
	for i := range c {
		row[i] = &c[i].value
	}
	return row
}

// SetInteger of the value at i, as [Value.SetInteger] does.
func (c Cells) SetInteger(i int, v int64) {
	c[i].integer.Integer = v
	c[i].value.xxx_hidden_Kind = &c[i].integer
}

// SetReal of the value at i, as [Value.SetReal] does.
func (c Cells) SetReal(i int, v float64) {
	c[i].real.Real = v
	c[i].value.xxx_hidden_Kind = &c[i].real
}

// SetText of the value at i, as [Value.SetText] does.
func (c Cells) SetText(i int, v string) {
	c[i].text.Text = v
	c[i].value.xxx_hidden_Kind = &c[i].text
}

// SetBlob of the value at i, as [Value.SetBlob] does.
func (c Cells) SetBlob(i int, v []byte) {
	c[i].value.SetBlob(v)
}

// SetNull makes the value at i NULL, as [Value.SetNull] does.
func (c Cells) SetNull(i int) {
	c[i].value.xxx_hidden_Kind = &null
}
