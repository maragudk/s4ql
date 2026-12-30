# How a statement's access is chosen

Which index or scan a statement reads by. Research: [access-choice-2026-12-29.md](../research/access-choice-2026-12-29.md), and the older [index-selection.md](../research/index-selection.md), whose premise that the choice never shows in a result no longer holds.

## Decided, not built

- **The access follows from the statement and the schema alone, by fixed rules, never from the data.** Agreed with Markus on 2026-12-30, as a trial: "Yeah, let's try that for now. We can revisit cost-based later if needed." So no statistics and no `analyze`: the same statement on the same schema always takes the same path. The reason beside predictability: the rows no longer depend on the access, but which error comes first and whether a statement meets a limit of its spools still do, and with statistics a change of the data could turn rows into an error. With fixed rules only a change of the schema can. It is not in the spec while it is a trial.
- **The rules are one ordered list, written in one place,** in the code and in the roadmap. Other engines left rules because rules added one by one began to conflict (CockroachDB); an ordered list of tie-breaks is what FoundationDB's Record Layer keeps. Today the rules grew case by case.
- **A caller can see which access a statement took.** How is a detail of the piece of work that writes the list.

## Open

- **The three rules that the profiles ask for:** `max` and `min` under a prefix of an index read one entry; an `or` of ranges of a key reads the ranges; an index that holds every column a statement uses answers it without the rows. See [statement-cost.md](statement-cost.md).
- **Refusing a statement that would read a whole table,** as Cassandra and Firestore do, is a separate question, not asked yet.
- **Cost-based choice** is to be looked at again if fixed rules pick badly among several usable indexes in practice.
