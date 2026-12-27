package refusaltest

import (
	"fmt"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// Tables of the examples of [stmt.Refusals] and of the page of the dialect.
const Tables = `create table users (id text primary key, name text not null, email text, active int not null, score real, avatar blob, created text not null, age int) strict, without rowid;
create table posts (id int primary key, user_id text not null, title text not null, views int not null, rating real, parent int) strict, without rowid;
create table tags (id int primary key, post_id int not null, tag text not null) strict, without rowid;
create table events (id int primary key, doc text not null) strict, without rowid;
create table likes (id int primary key, user_id text not null references users (id) on update cascade) strict, without rowid;
create table codes (id int primary key, code text not null, label text unique) strict, without rowid;
create index posts_user on posts (user_id);
create index users_email on users (email);
create unique index codes_code on codes (code);
create table uses (id int primary key, code text not null references codes (code)) strict, without rowid`

// Document gives the page of the dialect with its generated parts written anew: the [Tables] after the marker
// "tables", and the refused forms of each clause after the marker "refused: " and its name. A generated part goes on
// to the marker "end". The other text stays, and every clause of [stmt.Clauses] must have its part.
func Document(page string) (string, error) {
	const start, end = "<!-- ", " -->"
	for _, clause := range append([]string{""}, stmt.Clauses...) {
		name, part := "refused: "+clause, Page(clause)
		if clause == "" {
			name, part = "tables", "```sql\n"+Tables+";\n```\n"
		}
		before, after, ok := strings.Cut(page, start+name+end+"\n")
		if !ok {
			return "", fmt.Errorf("no marker %q", name)
		}
		_, after, ok = strings.Cut(after, start+"end"+end)
		if !ok {
			return "", fmt.Errorf("no end after the marker %q", name)
		}
		page = before + start + name + end + "\n\n" + part + "\n" + start + "end" + end + after
	}
	return page, nil
}

// Page gives the refused forms of the clause as the page of the dialect lists them, each with its example: first
// those that have one, and then the others.
func Page(clause string) string {
	var shown, alone strings.Builder
	for _, r := range stmt.Refusals {
		switch {
		case r.Clause != clause:
		case r.Example == "":
			_, _ = fmt.Fprintf(&alone, "- %v\n", escaped(r.Name))
		default:
			_, _ = fmt.Fprintf(&shown, "- %v: %v\n", escaped(r.Name), code(r.Example))
		}
	}
	return shown.String() + alone.String()
}

// escaped is text outside code, with the characters that Markdown reads as marks escaped.
func escaped(text string) string {
	return strings.NewReplacer(`\`, `\\`, "*", `\*`, "_", `\_`, "<", `\<`, "|", `\|`, "`", "\\`", "[", `\[`).Replace(text)
}

// code span of a statement, on one line.
func code(sql string) string {
	if strings.Contains(sql, "`") {
		return "`` " + sql + " ``"
	}
	return "`" + sql + "`"
}
