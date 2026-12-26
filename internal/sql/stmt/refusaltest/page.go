package refusaltest

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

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

// Page gives the refused forms of the clause as the page of the dialect lists them: what each says to write, and
// an example with the statement that its message or its entry holds. Forms with the same advice and no example
// share an item.
func Page(clause string) string {
	var out strings.Builder
	var alone []string
	names := map[string][]string{}
	for _, r := range stmt.Refusals {
		if r.Clause != clause {
			continue
		}
		if r.Example == "" {
			advice := says(r)
			if names[advice] == nil {
				alone = append(alone, advice)
			}
			names[advice] = append(names[advice], "**"+escaped(r.Name)+"**")
			continue
		}
		_, _ = fmt.Fprintf(&out, "- **%v**: %v.\n  %v", escaped(r.Name), says(r), code(r.Example))
		write, condition := written(r)
		for i, w := range write {
			out.WriteString([]string{" → ", " and "}[min(i, 1)] + code(w))
		}
		if condition != "" {
			out.WriteString(", " + escaped(condition))
		}
		out.WriteString("\n")
	}
	for _, advice := range alone {
		_, _ = fmt.Fprintf(&out, "- %v: %v.\n", strings.Join(names[advice], ", "), advice)
	}
	return out.String()
}

// says what to write in place of the form, or that its message does, with what that says for the example.
func says(r stmt.Refusal) string {
	if r.Advice != "" {
		return escaped(r.Advice)
	}
	_, err := stmt.Check(r.Example)
	if refused, ok := errors.AsType[*stmt.NotSupportedError](err); ok {
		if _, advice, ok := strings.Cut(refused.What, "; "); ok && !strings.Contains(advice, "\n") {
			return "depends on the statement; here, " + escaped(advice)
		}
	}
	return "the message says what to write"
}

// written is what to write for the example of r, and what must hold for it: the statement in its message, or what
// the entry has.
func written(r stmt.Refusal) ([]string, string) {
	_, err := stmt.Check(r.Example)
	if refused, ok := errors.AsType[*stmt.NotSupportedError](err); ok && refused.Rewrite.SQL != "" && len(r.Write) == 0 {
		w := refused.Rewrite
		var holds []string
		if w.If != "" {
			holds = append(holds, w.If)
		}
		if w.Arguments != "" {
			holds = append(holds, "with the arguments in the order "+w.Arguments)
		}
		return []string{w.SQL}, strings.Join(holds, ", ")
	}
	return slices.Clone(r.Write), ""
}

// escaped is text outside code, with the characters that Markdown reads as marks escaped.
func escaped(text string) string {
	return strings.NewReplacer(`\`, `\\`, "*", `\*`, "_", `\_`, "<", `\<`, "|", `\|`, "`", "\\`", "[", `\[`).Replace(text)
}

// code span of a statement, on one line.
func code(sql string) string {
	sql = strings.Join(strings.Fields(sql), " ")
	if strings.Contains(sql, "`") {
		return "`` " + sql + " ``"
	}
	return "`" + sql + "`"
}
