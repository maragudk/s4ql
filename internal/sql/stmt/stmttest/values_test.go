package stmttest_test

import (
	"database/sql"
	"math"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestLiteralKind(t *testing.T) {
	tests := []struct {
		name  string
		value stmt.Value
		want  string
	}{
		{name: "should classify zero integer", value: stmt.Integer(0), want: "integer"},
		{name: "should classify positive integer", value: stmt.Integer(42), want: "integer"},
		{name: "should classify minimum int64", value: stmt.Integer(math.MinInt64), want: "integer"},
		{name: "should classify maximum int64", value: stmt.Integer(math.MaxInt64), want: "integer"},
		{name: "should classify positive zero real", value: stmt.Real(0), want: "real"},
		{name: "should classify negative zero real", value: stmt.Real(math.Copysign(0, -1)), want: "real -0.0"},
		{name: "should classify positive real", value: stmt.Real(1.5), want: "real"},
		{name: "should classify negative real", value: stmt.Real(-2.5), want: "real"},
		{name: "should classify empty text", value: stmt.Text(""), want: "empty text"},
		{name: "should classify non-empty text", value: stmt.Text("hello"), want: "text"},
		{name: "should classify space text as non-empty", value: stmt.Text(" "), want: "text"},
		{name: "should classify empty blob", value: stmt.Blob{}, want: "empty blob"},
		{name: "should classify nil blob as empty blob", value: stmt.Blob(nil), want: "empty blob"},
		{name: "should classify non-empty blob", value: stmt.Blob{0, 1}, want: "blob"},
		{name: "should classify null", value: stmt.Null{}, want: "null"},
		{name: "should fall back to Go type formatting for nil value", value: nil, want: "<nil>"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			is.Equal(t, test.want, stmttest.LiteralKind(test.value))
		})
	}
}

func TestArgumentKind(t *testing.T) {
	tests := []struct {
		name string
		arg  any
		want string
	}{
		{name: "should classify nil", arg: nil, want: "nil"},
		{name: "should classify sql.NamedArg", arg: sql.Named("x", 1), want: "named"},
		{name: "should classify int64", arg: int64(42), want: "int64"},
		{name: "should classify int", arg: 42, want: "int"},
		{name: "should classify int32", arg: int32(-1), want: "int32"},
		{name: "should classify uint64 within int64 range", arg: uint64(0), want: "uint64"},
		{name: "should classify uint64 at MaxInt64", arg: uint64(math.MaxInt64), want: "uint64"},
		{name: "should classify uint64 above MaxInt64", arg: uint64(math.MaxInt64) + 1, want: "uint64 above int64"},
		{name: "should classify MaxUint64", arg: uint64(math.MaxUint64), want: "uint64 above int64"},
		{name: "should classify positive zero float64", arg: float64(0), want: "float64"},
		{name: "should classify negative zero float64", arg: math.Copysign(0, -1), want: "float64 -0.0"},
		{name: "should classify finite float64", arg: 1.5, want: "float64"},
		{name: "should classify NaN float64", arg: math.NaN(), want: "NaN"},
		{name: "should classify positive Inf float64", arg: math.Inf(1), want: "infinite float64"},
		{name: "should classify negative Inf float64", arg: math.Inf(-1), want: "infinite float64"},
		{name: "should classify finite float32", arg: float32(1.5), want: "float32"},
		{name: "should classify negative zero float32 as float32", arg: float32(math.Copysign(0, -1)), want: "float32"},
		{name: "should classify NaN float32", arg: float32(math.NaN()), want: "float32 that is not finite"},
		{name: "should classify positive Inf float32", arg: float32(math.Inf(1)), want: "float32 that is not finite"},
		{name: "should classify negative Inf float32", arg: float32(math.Inf(-1)), want: "float32 that is not finite"},
		{name: "should classify empty string", arg: "", want: "empty string"},
		{name: "should classify valid UTF-8 string", arg: "été", want: "string"},
		{name: "should classify string containing only NUL", arg: "\x00", want: "string with NUL"},
		{name: "should classify string containing NUL", arg: "a\x00b", want: "string with NUL"},
		{name: "should classify invalid UTF-8 string", arg: "\xff", want: "string that is not valid UTF-8"},
		{name: "should classify truncated UTF-8 string", arg: "a\xc3", want: "string that is not valid UTF-8"},
		{name: "should prefer invalid UTF-8 over NUL when string has both", arg: "\xff\x00", want: "string that is not valid UTF-8"},
		{name: "should classify nil []byte", arg: []byte(nil), want: "nil []byte"},
		{name: "should classify empty []byte", arg: []byte{}, want: "empty []byte"},
		{name: "should classify non-empty []byte", arg: []byte{0, 1}, want: "[]uint8"},
		{name: "should classify bool", arg: true, want: "bool"},
		{name: "should classify time.Time", arg: time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC), want: "time.Time"},
		{name: "should classify arbitrary unsupported type by Go type name", arg: struct{}{}, want: "struct {}"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			is.Equal(t, test.want, stmttest.ArgumentKind(test.arg))
		})
	}

	t.Run("should classify every value in Unsupported as a non-empty kind", func(t *testing.T) {
		for _, a := range stmttest.Unsupported {
			is.True(t, stmttest.ArgumentKind(a) != "")
		}
	})
}
