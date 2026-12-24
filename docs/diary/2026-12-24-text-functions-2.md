# Diary: more text functions, and `cast`

About half of the sampled applications use `length`, `substr`, `replace`, `trim`, `instr`, `upper`, or `cast`, and s4ql refuses them all. In `where` and `set` they have no rewrite. This piece of work builds them, wherever the text functions run today.

## Step 1: Build the functions and `cast`

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-text-functions2/brief.md and carry it out.

**Interpretation:** Build the functions in the brief's order, `length`, `upper`, `substr`, `replace`, `trim`, `instr`, and then those that fall out of the same work, and `cast` to the four types that s4ql's tables have. Each gives what SQLite 3.54.1 gives, measured and not remembered, or an error. An argument that SQLite converts silently is refused or converted by one rule for all of them. Then check it all: the evaluator against SQLite first, hand tests, a search of my own, a profile `textfns` in slot 34 for every generated check, at least eight planted bugs, and an oracle that is itself tested.

**Inferred intent:** An application can cut, search, clean, and convert text in SQL, without s4ql ever giving another answer than SQLite.
