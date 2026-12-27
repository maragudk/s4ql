package stmttest

import (
	"regexp"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// refusedOffset is the offset at the end of the message of a refusal.
var refusedOffset = regexp.MustCompile(` \(at offset [0-9]+\)$`)

// RefusedForm gives the name of the form in [stmt.Refusals] that message, that of a refusal, names, or "" for
// another message.
func RefusedForm(message string) string {
	if r := stmt.RefusalOf(refusedOffset.ReplaceAllString(strings.TrimPrefix(message, "s4ql: not supported: "), "")); r != nil {
		return r.Name
	}
	return ""
}

// refusedWith reports whether got is the message of the refusal want, whole and with an offset, but for the case of
// the names and their quotes. want is without an offset where the model does not give it.
func refusedWith(got, want string) bool {
	plain := func(s string) string {
		return asciiFold(strings.ReplaceAll(strings.TrimPrefix(s, "s4ql: not supported: "), `"`, ""))
	}
	if !refusedOffset.MatchString(got) {
		return false
	}
	return plain(got) == plain(want) || plain(refusedOffset.ReplaceAllString(got, "")) == plain(want)
}
