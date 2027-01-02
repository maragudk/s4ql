package s4qlpb

// noValue is the kind of every value that [Value.OverwriteNull] makes NULL. Nothing changes it.
var noValue = &value_Null{Null: &Null{}}

// OverwriteInteger is [Value.SetInteger] in the memory of the integer that x holds, if it holds one.
func (x *Value) OverwriteInteger(v int64) {
	if k, ok := x.xxx_hidden_Kind.(*value_Integer); ok {
		k.Integer = v
		return
	}
	x.SetInteger(v)
}

// OverwriteReal is [Value.SetReal] in the memory of the number that x holds, if it holds one.
func (x *Value) OverwriteReal(v float64) {
	if k, ok := x.xxx_hidden_Kind.(*value_Real); ok {
		k.Real = v
		return
	}
	x.SetReal(v)
}

// OverwriteText is [Value.SetText] in the memory of the text that x holds, if it holds one. The bytes of that text stay as they are.
func (x *Value) OverwriteText(v string) {
	if k, ok := x.xxx_hidden_Kind.(*value_Text); ok {
		k.Text = v
		return
	}
	x.SetText(v)
}

// OverwriteNull is [Value.SetNull] with a NULL that other values share.
func (x *Value) OverwriteNull() {
	x.xxx_hidden_Kind = noValue
}
