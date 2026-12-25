# Key lookups and limits decided by the text

The design is in [key-lookups-2026-12-25.md](../research/key-lookups-2026-12-25.md).

## Agreed, not built: a `limit` runs where tied rows cannot be told apart

Markus on 2026-12-25, asked whether a `limit` should also run where rows can tie but every tied row gives the same result row: "yes". The rule agreed as a trial was that a `limit` is refused unless its `order by` leaves no two rows tied; its purpose, the same answer on every run, is kept.

- **Rule 1, the lead's detail:** no two rows tie where the `where` pins columns by `=` and the `order by` holds the rest of a primary key or of a unique set without NULLs.
- **Rule 2, agreed above:** a `limit` runs where every result column depends only on the columns of the `order by` and on pinned columns, such as `select 1 from t where g = ? limit 1` and `select n from t order by n limit 1`. Not over a body that is not merged, since a computed real can be `-0.0`.
- A `limit` inside `exists` needs no order.
- **Check:** every such statement gives the same answer, bit for bit, with its rows read in both directions.
- **Measured:** 40 of 132 refused `limit` statements of real applications are decided this way, 17 of them by rule 2.
- Built after the branches `unique-order` and `aggregate-forward` have landed.
- **To settle before rule 2 is built:** SQLite 3.55.0 keeps `-0.0` in a `real` column, where 3.54.1 stored `0.0`, so after the pin moves a stored column can hold both zeros, which tie and differ in their bits. Rule 2 then holds for a `real` column only if the engine shows that it cannot be told apart, or leaves `real` columns out.
