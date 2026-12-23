# `or` in a `where`

**Agreed** with Markus on 2026-12-22, not built. Asked whether three refused forms that are among the most used in application SQL should run or be refused with their rewrite, Markus said: "Build: or and distinct, refuse ignore/replace". `or` has no supported equivalent across different columns.

**Open:** the design, among it the access, the order of rows, the order of evaluation and errors, parentheses, and where `or` may appear. Research is being written to `docs/research/or-2026-12-22.md`.
