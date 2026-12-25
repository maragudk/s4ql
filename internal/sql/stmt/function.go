package stmt

import "strings"

// Argument is what a function takes as one of its arguments, by the rule of exact types: SQLite
// converts an argument of another type silently, and s4ql refuses it, with the CAST that converts it.
type Argument uint8

// The arguments of a function. The zero value is that of a function without a [Function.Argument].
const (
	// ArgText is an argument that is text.
	ArgText Argument = iota + 1
	// ArgTextOrBlob is one that is text or a blob.
	ArgTextOrBlob
	// ArgInteger is one that is an integer.
	ArgInteger
	// ArgNumber is one that is an integer or a real.
	ArgNumber
	// ArgAny is one of every type, also the literal NULL.
	ArgAny
)

// signature of a function that computes its value from all of its arguments.
type signature struct {
	// least and most arguments, where a most of 0 is any number.
	least, most int
	// arguments that the function takes, by their place. The last stands for all after it.
	arguments []Argument
	// result is the type of the values, or 0 for that of the first argument.
	result Type
}

// signatures of the functions that compute their value from all of their arguments, but for those that
// expressions have a kind of argument of their own for: lower, hex, strftime, and randomblob.
var signatures = map[Function]signature{
	FuncLength:      {1, 1, []Argument{ArgTextOrBlob}, TypeInteger},
	FuncUpper:       {1, 1, []Argument{ArgText}, TypeText},
	FuncSubstr:      {2, 3, []Argument{ArgTextOrBlob, ArgInteger}, 0},
	FuncSubstring:   {2, 3, []Argument{ArgTextOrBlob, ArgInteger}, 0},
	FuncReplace:     {3, 3, []Argument{ArgText}, TypeText},
	FuncTrim:        {1, 2, []Argument{ArgText}, TypeText},
	FuncLtrim:       {1, 2, []Argument{ArgText}, TypeText},
	FuncRtrim:       {1, 2, []Argument{ArgText}, TypeText},
	FuncInstr:       {2, 2, []Argument{ArgTextOrBlob}, TypeInteger},
	FuncAbs:         {1, 1, []Argument{ArgNumber}, 0},
	FuncRound:       {1, 2, []Argument{ArgNumber, ArgInteger}, TypeReal},
	FuncUnicode:     {1, 1, []Argument{ArgText}, TypeInteger},
	FuncChar:        {1, 0, []Argument{ArgInteger}, TypeText},
	FuncTypeof:      {1, 1, []Argument{ArgAny}, TypeText},
	FuncOctetLength: {1, 1, []Argument{ArgTextOrBlob}, TypeInteger},
	FuncCastInteger: {1, 1, []Argument{ArgAny}, TypeInteger},
	FuncCastReal:    {1, 1, []Argument{ArgAny}, TypeReal},
	FuncCastText:    {1, 1, []Argument{ArgAny}, TypeText},
	FuncCastBlob:    {1, 1, []Argument{ArgAny}, TypeBlob},
	FuncJSON:        {2, 2, []Argument{ArgText}, TypeText},
	FuncJSONValue:   {2, 2, []Argument{ArgText}, TypeText},
}

// Computes reports whether f is a function that computes its value from all of its arguments and has an
// [Function.Argument] for each: every function from [FuncLength] on that does not choose.
func (f Function) Computes() bool {
	return f >= FuncLength && f <= FuncJSONValue
}

// Arguments gives the least and the most arguments of a function that [Function.Computes]. A most of 0
// is any number.
func (f Function) Arguments() (least, most int) {
	s := signatures[f]
	return s.least, s.most
}

// Argument gives what a function that [Function.Computes] takes as its argument at i, from 0.
func (f Function) Argument(i int) Argument {
	arguments := signatures[f].arguments
	return arguments[min(i, len(arguments)-1)]
}

// Result gives the type of the values of a function that [Function.Computes], or 0 for a function whose
// values have the type of its first argument: substr, substring, and abs.
func (f Function) Result() Type {
	return signatures[f].result
}

// GivesNull reports whether a function that [Function.Computes] is NULL where its argument at i is, as
// every one is but for typeof, for char, which reads NULL as 0, and for replace, which gives the text
// itself for an empty pattern, whatever its last argument is.
func (f Function) GivesNull(i int) bool {
	return f != FuncTypeof && f != FuncChar && (f != FuncReplace || i < 2)
}

// Cast gives the type that f casts to, as CAST(x AS INTEGER) does: [TypeInteger], [TypeReal], [TypeText],
// or [TypeBlob], or 0 for a function that is no cast.
func (f Function) Cast() Type {
	if f >= FuncCastInteger && f <= FuncCastBlob {
		return signatures[f].result
	}
	return 0
}

// ReadsJSON reports whether f is one of the operators that read a document, [FuncJSON] and [FuncJSONValue].
func (f Function) ReadsJSON() bool {
	return f == FuncJSON || f == FuncJSONValue
}

// Call of the function with the texts of its arguments, as SQL writes it: length(x), cast(x as INTEGER) for a
// [Function.Cast], or (x -> path), in parentheses, for a function that [Function.ReadsJSON].
func (f Function) Call(arguments ...string) string {
	if t := f.Cast(); t != 0 {
		return "cast(" + strings.Join(arguments, ", ") + " as " + t.String() + ")"
	}
	if f.ReadsJSON() {
		return "(" + strings.Join(arguments, " "+f.String()+" ") + ")"
	}
	return f.String() + "(" + strings.Join(arguments, ", ") + ")"
}
