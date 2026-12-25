# Parameters

Numbered and named parameters, `?1` and `:name`, beside the plain `?` of [slice 2](slice-02.md).

## Numbered and named parameters (2026-12-25)

Built on 2026-12-25 on the branch `params`. The rule is in the [roadmap](../roadmap.md#expressions-and-functions), the reading of the text in the [README of `stmt`](../../internal/sql/stmt/README.md#insert), the binding in the [engine's README](../../internal/engine/README.md#parameters), and the checks in the [generator's README](../../internal/sql/stmt/stmttest/README.md#parameters).

```sql
select k from users where name = ?1 or email = ?1;
insert into users (k, name) values (:k, :name) on conflict (k) do update set name = :name;
update users set seen = $now where k = $k and seen < $now;
```

Markus agreed on 2026-12-25: "I want to keep plain ? working (why would we refuse it?), but refuse mix." This replaces his decision of 2026-12-23 that named parameters [stay refused](next-forms.md). The [research on gaps](../research/gaps-2026-12-25.md) had found these parameters to be the most common refusal at runtime: 237 of 2,086 statements, in 9 of the 24 sampled applications.

### What runs

- **Five kinds:** `?`; `?1` to `?32766`; and `:name`, `@name`, and `$name`, whose names are ASCII letters, digits, and `_`. Each runs wherever a plain `?` runs, and nowhere else. A parameter may stand in several places.
- **One kind in each statement.** `:a` beside `@b` is a mix too. In a text of several statements, each statement has a kind of its own.
- **SQLite's numbers.** `?` is one more than the largest number before it, and `?3` is 3. A name keeps its number, and a new name is one more than the largest.
- **Arguments by position** go to these numbers. For `values (:b, :a, :b)` the first argument is `:b` and the second `:a`. A statement with `?1` and `?3` takes three arguments, as SQLite counts them. No place reads the second, but it must still be a value that s4ql supports and within the length limit.
- **Arguments by name,** `sql.Named("a", v)`, go to `:a`, `@a`, or `$a`, in any order. The case of a name counts.
- **One parameter is one value.** `select a + ?1, count(*) from t group by a + ?1` runs, since both terms are the same. With a `?` in each place they are two parameters, and s4ql refuses the statement.
- **In several statements,** arguments by position go to the statements in order, as many to each as it has parameters, and the numbers of each start at 1. Arguments by name go to every statement that has the name.

### Refused forms

Each message starts with `s4ql: not supported: ` and ends with the offset of the parameter.

| Form | SQLite | The message |
| --- | --- | --- |
| `values (?, ?1)`, a mix | Both are the first argument | `parameters of two kinds, ? and ?1; write every parameter of the statement as one kind, ?, ?1, :name, @name, or $name` |
| `values (:a, @a)`, a mix of names | Two parameters | `parameters of two kinds, :a and @a; ...`, as above |
| `values (?0)`, `values (?32767)` | `variable number must be between ?1 and ?32766` | `parameter with a number outside 1 to 32766; number the parameters from ?1` |
| `values (?01)` | The same as `?1`, but another term in `group by` | `parameter with a number that starts with 0; write ?1` |
| `values (#a)` | A parameter named `#a` | `parameter that starts with #; write : in its place, before a name that no other parameter has` |
| `values (:é)`, `values ($a::b)`, `values ($a(x))`, `values (:a$b)` | A parameter of that name | `parameter with another name than ASCII letters, digits, and _; write one such as :name, which no other parameter has` (or `$name`, `@name`) |
| `values ($2, $1)`, a name of digits that is not its number | `$2` is the first argument, and `$1` the second | `parameter $2, which is number 1 for SQLite, since it numbers names in the order of the text; write ?1 for the first argument, ?2 for the second, and so on, in place of every parameter` |
| More than 32,766 parameters | `too many SQL variables` | `parameter beyond SQLite's limit`, in an insert followed by the advice to split it |

`$1, $2` in the order of the text runs, since PostgreSQL and SQLite agree there.

The refusal of another form can advise a statement with a `?`. Where the refused statement has numbers or names, the message also says what to write for that `?`: a number or a name that the statement does not have, such as `?3` or `:value`. For names of digits it says to write `?1`, `?2`, and so on, throughout.

### Errors of the arguments

Each error matches `engine.ErrArguments`, and the event has the outcome `wrong_arguments`. No value of an argument is in a message.

| Arguments | The message |
| --- | --- |
| Only `a`, for `:a` and `:b` | `s4ql: wrong arguments: no argument named "b" for the parameter :b` |
| `a`, `b`, and `c`, for `:a` and `:b` | `s4ql: wrong arguments: the argument named "c", and no parameter of that name; the names, whose case counts, are :a, :b`, with at most ten names |
| Only `a`, for `:a` and `:_b` | `s4ql: wrong arguments: no argument named "_b" for the parameter :_b; database/sql takes a name that begins with a letter, so rename the parameter, or pass every argument by position` |
| `a` twice | `s4ql: wrong arguments: two arguments named "a"` |
| `a`, and one without a name | `s4ql: wrong arguments: argument 2 has no name, and argument 1 is named "a"; pass every argument by name, or every one by position` |
| `a`, for `?` or `?1` | `s4ql: wrong arguments: the argument named "a" for parameters without names; pass the arguments by position, or write :name for each ? of the statement` |
| `a`, for a statement without parameters | `s4ql: wrong arguments: the argument named "a", and no parameter` |
| One by position, for `:a` and `:b` | `s4ql: wrong number of arguments: 1 for a statement with 2 parameters, none for :b` |
| One by position, for `?1` and `?3` | The same form, `none for ?3`, followed by `; SQLite counts every number up to the largest, also 2, which no parameter has` |

In several statements, a name that no statement has, a name that two arguments have, and a mix of arguments with and without names are refused before any statement runs. The first of these needs every statement of the text to be one that s4ql supports. A parameter whose name no argument has fails its own statement, after those before it ran, as too few arguments by position do.

Where another refusal names an argument, it names a named one by its parameter: `argument :b, which is text, for LIMIT, which takes an integer from 0`.

### Decisions of parameters

- **`NumInput` stays -1, against the brief of this piece of work,** which asked for SQLite's count. With a count, `database/sql` refuses the call itself, with `sql: expected 2 arguments, got 1`. That names no parameter, and the brief also asks that every mismatch say which parameter. With -1 the engine's message comes, as [slice 2](slice-02.md) decided for `?`. To change it is one line in `conn.go`.
- **A mix is refused because SQLite's numbers surprise there.** `?2, :a, ?` are 2, 3, and 4; `:a, ?1` are one parameter; and so are `?, ?1`.
- **`:a` and `@a` are a mix** because the name of a Go argument has no first character. `sql.Named("a", v)` could not tell them apart.
- **`$2, $1` is refused because PostgreSQL reads it the other way.** The same text would then swap two values without an error.
- **A missing argument is an error,** where SQLite binds NULL. mattn's driver gives NULL for a missing name and ignores a name that no parameter has, and for several statements it fails with `not enough args`. s4ql follows none of the three.
- **The values of the row around a correlated subquery come after the caller's arguments,** so no number of the caller meets one of them.
- **Telemetry has no new attribute.** `db.query.text` and the annotations of the log keep `?1` and `:name` as the text writes them. The names of the arguments are in neither.

### Known differences from SQLite

Each is an error in s4ql and never another answer.

- **The forms refused above,** such as `values (?, ?1)`.
- **A missing argument:** `select ?2` with one argument gives NULL in SQLite.
- **A name that no parameter has:** `select :a` with `a` and `b` runs in mattn's driver, which drops `b`.

### Checks

- **The numbers and names.** `TestCheck_parameters`, `TestGenerate`, and `FuzzCheck` compare them with `sqlite3_bind_parameter_count`, `sqlite3_bind_parameter_name`, and the argument that SQLite reads at each place.
- **Every generated check with other parameters.** [`stmttest.Retype`](../../internal/sql/stmt/stmttest/README.md#other-parameters-in-every-profile) writes three texts in four of every profile with numbers or names, and the rules of the profile judge the same statement as before.
- **The profile `params`** draws what the rewriting cannot: a parameter whose repetition decides the answer, refused mixes and names with their advice, and wrong arguments. Its statements run in the differential tests, the simulation, and the comparison with mattn's driver.
- **Eleven planted bugs,** whose names start with `param`, in the [engine's README](../../internal/engine/README.md#how-it-is-tested).
- **The messages.** `TestConn_ExecNamed` pins those of the arguments in the engine, and `TestConn_parameters` those that a caller of `database/sql` sees.

### Open

- **Whether `NumInput` stays -1.** The lead decides; see the first decision.
- **No rewrite for some names of digits.** The refusal of a [body beside another table](cte.md) gives a rewritten statement. Where every name is one of digits and the rewrite puts `$2` before `$1`, it has `?2` and `?1`. Where `:2` stands beside `:a`, or a name of digits is not its number, as in `$1`, `$3`, and `$2` in the order of the text, the refusal gives its general advice alone.
- **`$1` has no name in `database/sql`,** which refuses a name that does not begin with a letter. Its arguments go by position.
