# Diary: `in` of a list as lookups by key

`x in (list)` filtered the rows of the access that the rest of the `where` chose, so `id in (3 values)` read the whole table. This piece of work makes it look its values up by the key. The design is the study [key-lookups-2026-12-25.md](../research/key-lookups-2026-12-25.md), part A1.

## Step 1: the lookups in the engine and the storage core

**Author:** builder

### Prompt Context

**Verbatim prompt:** "Build only the list form (`x in (?, ?, 3)` and `a = ? and b in (...)` on a composite key or index, by the study's exact conditions). `in (select ...)`, `or`, `like`, and `min`/`max` are later steps for other builders: do not build them." And, for the rule: "the distinct non-NULL values of the list are looked up once each, in key order (turned for `desc` or a backward reading). Whether lookups are used is decided by the statement's text and the schema alone, never by the list's length, its values, or the data." The brief also asks for generated checks in a profile `inlookup` in slot 53, at least eight planted bugs, a search against SQLite, telemetry, records, and a review by two model families. During the work the lead added: "Locally run only the tests your change touches, one process at a time. For everything whole [...] push your branch, open a DRAFT pull request [...], and read its 42 checks with gh pr checks. Do not merge it; name it in your report."
**Interpretation:** A set of points is one scan of one key with gaps. It needs a place of its own in the access, since every rule for `=` reads the pinned columns as columns of one value.
**Inferred intent:** Stop the full scans of 44 statements of real applications without a new source of wrong answers.
