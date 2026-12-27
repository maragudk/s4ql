2026-12-27. Follow-up to [oltp-benchmarks-2026-12-27.md](oltp-benchmarks-2026-12-27.md), for the separate repository `maragubot/s4ql-bench`.

# Licenses and names of the benchmarks

**This is a layman's reading of published texts, not legal advice.** Points where the texts leave a question open are marked **[open N]** and collected at the end, for Markus to decide. Nothing was sent to any outside project, nothing was registered for, and no click-through terms were accepted.

Marks: [T] the text itself was read, [S] seen only as an excerpt that a search tool reported, [I] inferred. Quotations from the TPC-C PDF have the spaces repaired that its text layer breaks.

## Summary

| Workload | What we may do | Under which words |
| --- | --- | --- |
| Shape of TATP | Write our own code. If the statements are taken from BenchBase, keep its Apache-2.0 notice. Copy nothing from IBM's suite or Turso's harness, unless that directory is to be under CPL-1.0 | "modelled on TATP", never "TATP result" [I]. The specification's own terms were not read |
| Order entry | Write a derived workload. The TPC permits this under conditions | "Derived from" before the name, the disclaimer of Policies 8.1.5, a list of all deviations, no tpmC. The name in public material needs the TPC's written permission |
| Shapes of sysbench | Write our own statements and generator, without its Lua or C | "shapes like those of sysbench's OLTP scripts"; no license notice, as nothing is copied [I] |

If everything is written anew, the whole repository can be MIT [I]. A directory gets another license only when code in it is adapted.

## What could not be read

- **TATP's site and its specification.** `tatpbenchmark.sourceforge.net` and the project's pages on `sourceforge.net` answered 403 to a direct request. A copy at the Internet Archive was then tried, and the permission system of this session refused it, so it was not pursued. What is said about these texts is [S], or from Turso's description.
- **The GPL FAQ** at `gnu.org`: 403, and not read. The license text itself was read, from sysbench's `COPYING`.
- **The judgment in SAS Institute v World Programming** (Court of Justice of the EU, C-406/10): the page came back empty. Only summaries by others were seen.
- **SmallBank's paper** (ICDE 2008): not looked for in this round.

The TPC's PDFs and documents are openly served, with no registration or click-through. The site's [Terms of Service](https://tpc.org/information/terms_of_service5.asp) (last updated 2025-03-06) do say that "If you choose to use the Site, or any of the features or content of the Site, including downloads [...] you will be agreeing to abide by all of these Terms of Service", and they include the TPC Policies by reference: "the use of the results of TPC Benchmarks is subject to strict compliance with the provisions of the TPC Policies" [T].

## 1. TATP

### Owner and place of publication

- The specification is "Telecommunication Application Transaction Processing (TATP) Benchmark Description, Version 1.0", at <https://tatpbenchmark.sourceforge.net/TATP_Description.pdf>. Its cover names IBM Software Group, and its copyright notice reads "Copyright © Solid Information Technology 2004, 2009." [S]
- The [FAQ of the project](https://tatpbenchmark.sourceforge.net/tatp_faq.html) says that the benchmark got the name TATP in March 2009 and was published under CPL 1.0 [S].
- Turso says of the code: "The suite is copyright IBM Corporation 2004, 2011 and is distributed under the Common Public License 1.0" ([`perf/tatp/README.md`](https://github.com/tursodatabase/turso/blob/c1021adc/perf/tatp/README.md), c1021adc, 2026-12-25) [T].

So the document names Solid and the code names IBM. No text that explains the relation was read.

### Terms of the specification

The document's own permission is reported as: "The right to copy and redistribute this document is granted, provided its entirety is preserved." [S] As quoted, that covers whole copies of the document. It says nothing about excerpts, about reimplementing the schema, the SQL, the mix, or the population rules, or about the name. **[open 1]**

What general texts say about reimplementing:

- US Copyright Office, [Circular 33](https://www.copyright.gov/circs/circ33.pdf) (file dated 2021-03-26): "copyright protection will extend only to the original expression in that work and not to the underlying idea, methods, or systems described or explained", and "Words and short phrases, such as names, titles, and slogans, are uncopyrightable" [T].
- EU [Directive 2009/24/EC, Article 1(2)](https://www.legislation.gov.uk/eudr/2009/24/article/1): "Ideas and principles which underlie any element of a computer program, including those which underlie its interfaces, are not protected by copyright under this Directive." [T]

By these the mix, the scale, and the rules for the data look like method, and the prose of the specification does not [I]. Neither text says on which side a `create table` or a short SQL statement falls. **[open 2]**

### The name

No statement about "TATP" as a trademark, and no rule on its use, was found. That is an absence in a search, not a finding that the name is free; no trademark register was searched. **[open 3]**

### What the CPL notice covers

[CPL 1.0](https://www.eclipse.org/legal/cpl/cpl-v10.html) (the page is dated 2009-04-16) [T]:

- It covers "the initial code and documentation distributed under this Agreement".
- It grants the right to "reproduce, prepare derivative works of, publicly display, publicly perform, distribute and sublicense".
- "When the Program is made available in source code form: a) it must be made available under this Agreement; and b) a copy of this Agreement must be included with each copy of the Program."
- "Contributors may not remove or alter any copyright notices contained within the Program."
- "Each Contributor must identify itself as the originator of its Contribution".
- Outside it are additions that "(i) are separate modules of software distributed in conjunction with the Program under their own license agreement, and (ii) are not derivative works of the Program."

IBM made the Eclipse Foundation the license's steward on 2009-02-25, according to the same page.

Turso wrote its harness anew in Rust and still keeps the CPL text, because it "covers the schema and the SQL statements this harness takes from it". Its schema constant is commented as "The suite's `bin/targetDBSchema.sql` without its `DROP TABLE`s". That is Turso's reading, and a careful one; it does not settle whether the license must follow there.

| Way | Consequence |
| --- | --- |
| Written from a description, with no file of the suite or of Turso's `perf/tatp` open | No code under the CPL is copied. MIT fits [I], subject to [open 2] |
| Schema or SQL text taken from the suite, or by way of Turso | Treat the directory as CPL-1.0: the license text, IBM's notice, and our name as the originator of the changes |
| Statements adapted from BenchBase | Apache-2.0, as its files say: "Copyright 2020 by OLTPBenchmark Project" (33c00473) [T]. The files read do not say where the SQL came from, so whether any of it is the suite's text is unknown. **[open 4]** |

The [SQLite paper](https://www.vldb.org/pvldb/vol15/p3535-gaffney.pdf) describes the mix only in outline, so it is not enough to write the workload from. Turso's README gives mix, population, and key distribution in prose, and is MIT with the CPL note above.

## 2. TPC-C

### The texts

| Text | Version |
| --- | --- |
| [TPC-C Standard Specification](https://www.tpc.org/TPC_Documents_Current_Versions/pdf/tpc-c_v5.11.0.pdf) | Revision 5.11, February 2010 |
| [TPC Policies](https://www.tpc.org/TPC_Documents_Current_Versions/pdf/Policies_v6.20.pdf) | 6.20, November 2024 (its page footers still say 6.19) |
| [Fair Use of TPC Benchmarks](https://www.tpc.org/TPC_Documents_Current_Versions/pdf/Fair_Use_Quick_Reference_v1.0.0.pdf), the quick reference | 1.0.0, 2019-06-05 |

All [T]. The section numbers in the quick reference are those of an older edition of the Policies, one lower than today's for the name (8.1.3, now 8.1.4) and the disclaimer (8.1.4, now 8.1.5).

### Copyright and permission notice of the specification

Page 4 of the specification:

> TPC Benchmark™, TPC-C, and tpmC are trademarks of the Transaction Processing Performance Council.
>
> Permission to copy without fee all or part of this material is granted provided that the TPC copyright notice, the title of the publication, and its date appear, and notice is given that copying is by permission of the Transaction Processing Performance Council. To copy otherwise requires specific permission.

The Policies (8.1.2) are narrower: copying is allowed "provided that: (1) copying and distribution is done for the primary purpose of disseminating TPC material". Neither says that the material may be changed or put under another license. Appendix A of the specification has sample programs in C with SQL, "for demonstration purposes only". **[open 5]** So take no text from it: neither prose nor Appendix A.

### (a) Implementing it in open-source code

Permitted as a "non-TPC Benchmark Standard", which 0.2.36 defines as "A derived implementation of a TPC Benchmark Standard that does not maintain all the requirements of the TPC Benchmark Standard from which it is derived." Policies 8.3:

> It is permissible to create a non-TPC Benchmark Standard. Any non-TPC Benchmark Standard must adhere to the following requirements:
>
> 8.3.1 The Use of TPC Material (Policies § 8.1) and Fair Use Policy (Policies § 8.2.1) must not be violated.
>
> 8.3.2 All deviations from the TPC Benchmark Standard in question must be explicitly noted.
>
> 8.3.3 Results based on a non-TPC Benchmark must be clearly identified as not being comparable to an official TPC Benchmark Result.

Code that vendors disclose with their official results is not a source: 6.9 allows its reuse "for the sole purpose of TPC benchmarking" and "precludes the reuse of TPC implementations in publicly disclosed non-TPC Benchmarks".

### (b) The names, for results that are not audited

Policies 8.1.4:

> If a party wishes to use the TPC Benchmark Standard name in public material to describe work that is derived from TPC material, the prefix "Derived from" must appear before all instances of the TPC Benchmark Standard name, e.g. "Derived from TPC-DS Query 82". The derived work must be a subset or clearly be different from the TPC Benchmark Standard. If the derived work is judged to be too similar to the TPC Benchmark Standard, it will be subject to the TPC Fair Use rules (Policies § 8.2) For this reason, parties wishing to use the TPC Benchmark Standard name in relation to derived work must secure the TPC's written permission.
>
> The use of any Primary Metric or Optional Metric of a TPC Benchmark Standard in a work that is derived from TPC material is not allowed.

Policies 8.2: "The intent is simple: if you want to use the TPC name, you are requested to follow this policy. Otherwise, do not mention or imply the TPC."

The quick reference: "Any use of the TPC name in conjunction with published results must ONLY be used with official published results, available on the TPC web site." For metrics it suggests "tps (transactions-per-second)" in place of tpsE.

tpmC is a primary metric (specification, 5.7.1), and so is price/tpmC. Both are out.

**A conflict in the texts:** 8.1.5 obliges *all* derived work to carry a disclaimer that contains the name, while 8.1.4 asks for written permission to use the name. The quick reference calls its own list of conditions "comprehensive" and does not mention permission. **[open 6]**

### (c) The wording that the TPC asks for

Policies 8.1.5, "All work derived from TPC Benchmark Standards must have the following disclaimer":

> This workload is derived from the \<TPC Benchmark Standard name> Benchmark and is not comparable to published \<TPC Benchmark Standard name> Benchmark results, as this implementation does not comply with all requirements of the \<TPC Benchmark Standard name> Benchmark.

The quick reference has another form for results: "The \<name of derived work> is derived from the \<TPC Benchmark name> and as such is not comparable to published \<TPC Benchmark name> results, as the \<name of derived work> results do not comply with the \<TPC Benchmark name> Specification." It has to be "present wherever derived results are presented", for example "as a footnote on any chart or graph displaying performance data". The newer Policies are taken as governing below [I].

The quick reference also asks to:

- disclose the test environment sufficiently, so "that a reader can make a fair comparison";
- list deviations, including "schema definition, query text, transaction definitions, durability and data accessibility, run methodology, and primary metrics";
- never compare: "Any comparison between official TPC Results with non-TPC workloads is prohibited."

### How others word it

| Project | Sentence | Source |
| --- | --- | --- |
| HammerDB | "The HammerDB TPROC-C workload is an open source workload derived from the TPC-C Benchmark Standard and as such is not comparable to published TPC-C results, as the results comply with a subset rather than the full TPC-C Benchmark Standard." | [Documentation](https://hammerdb.com/docs/ch03s02.html), read 2026-12-27 |
| sysbench-tpcc | "This is NOT an implementation of TPCC workload. It is "TPCC-like" and uses only queries and schemas from TPCC specification." | [README](https://github.com/Percona-Lab/sysbench-tpcc), f110afa8 |
| BenchBase | "TPC-C is measured in transactions per minute (tpmC)." | [Wiki](https://github.com/cmu-db/benchbase/wiki/TPC-C), 8ba6226 |
| go-tpc | "A toolbox to benchmark workloads in TPC for TiDB and almost MySQL compatible databases [...]" | [README](https://github.com/pingcap/go-tpc), 24ca1715 |
| py-tpcc | "Python implementation of the TPC-C Benchmark" | `pytpcc/tpcc.py`, db36d72d |
| CockroachDB | "This step features CockroachDB's version of the TPC-C workload." | [Documentation](https://docs.cockroachlabs.com/docs/v25.1/performance-benchmarking-with-tpcc-large), v25.1 |
| TiDB | "TPC-C uses tpmC (transactions per minute) to measure the maximum qualified throughput (MQTh, Max Qualified Throughput)." | [Documentation](https://docs.pingcap.com/tidb/dev/benchmark-tidb-using-tpcc/), dev |

Only HammerDB uses the TPC's form, and sysbench-tpcc has a disclaimer of its own. In the pages read, the other five have no disclaimer, and BenchBase, CockroachDB, and TiDB use tpmC; go-tpc prints it. Common practice is therefore no guide to the rules. HammerDB is the model to follow, also for its name, which leaves "TPC-C" out.

### If code is adapted instead

- BenchBase and go-tpc are Apache-2.0. The copyright line in go-tpc's `LICENSE` was never filled in ("Copyright {}").
- py-tpcc has an MIT-style header, "Copyright (C) 2011 Andy Pavlo"; its `setup.py` says BSD.
- **sysbench-tpcc is unclear, so do not copy from it.** Its `LICENSE` is Apache-2.0, but `tpcc_common.lua` carries a GPL header, version 2 or later. The table in the earlier note names only Apache-2.0.

A license from these projects does not replace the TPC's conditions on names.

## 3. sysbench

Read at 3ceba0b1, 2025-03-09 [T].

### What is under the GPL

- `COPYING` is the GPL, version 2, and the README's badge says GPLv2.
- `oltp_common.lua`, the eight other `oltp_*.lua` scripts, and the C sources looked at (`src/*.c`, the MySQL driver) carry the header "either version 2 of the License, or (at your option) any later version". `oltp_common.lua` is "Copyright (C) 2006-2018 Alexey Kopytov".
- `bulk_insert.lua`, `select_random_points.lua`, and `select_random_ranges.lua` have no license header. `debian/copyright` puts `Files: *` under GPL-2, so treat them as covered.

### Where the line is

GPL-2.0 defines a work based on the program as "a work containing the Program or a portion of it, either verbatim or with modifications and/or translated into another language" (section 0). Such a work must "be licensed as a whole at no charge to all third parties under the terms of this License" (2b). So a Go translation of `oltp_common.lua` falls under the GPL as much as a copy does. "The act of running the Program is not restricted", so running sysbench itself brings no obligation.

For another license the text names one way: "write to the author to ask for permission" (section 10).

Published guidance on the other side is general, and is quoted under TATP: methods and systems, and names and short phrases, are outside copyright in Circular 33; ideas and principles are outside it in the EU's directive. Applied here:

| Element | What the guidance says |
| --- | --- |
| `sbtest1`, `id`, `k`, `c`, `pad` | "Words and short phrases, such as names" are uncopyrightable, taken one at a time |
| Range of 100, ten point selects in a transaction, the special distribution (12 iterations, 1%, 75%), Pareto 0.2, Zipfian 0.8 | Not named by any text read. Closest is the exclusion of a "procedure, process, system, method of operation" |
| The table definition as a whole, and the set of statements | Not named. Circular 33 says that "selection, coordination, or arrangement" can be protected where it is "sufficiently creative" |
| The format of the `c` and `pad` strings, and the generator's code | The code is protected expression; the format is not addressed |

**[open 7]** No text read says that a schema or a short statement of SQL is a fact. The cautious way costs nothing: write the statements from the description of each shape ("a point select by primary key", "the sum of an indexed integer over a range of 100 keys"), use table and column names of our own, and write the filler's format and the generator ourselves. The numbers above are documented in sysbench's README and its options.

Because the author of this note read `oltp_common.lua`, as the task asked, the builder should work from descriptions of the shapes in prose, such as the ones in the earlier note, and not from the Lua files.

## 4. The others

**YCSB** (ae02b31f) is Apache-2.0 and has a `NOTICE.txt`, which names Yahoo! Inc. (2010) and Google Inc. (2015). If code, SQL, or workload files are adapted, section 4 of the license asks for a copy of the license, "prominent notices stating that You changed the files", the retained copyright notices, and "a readable copy of the attribution notices contained within such NOTICE file". The text is below.

**SmallBank** was read only as BenchBase's version, which has two licenses. The six procedures and `SmallBankConstants.java` carry an MIT-style notice, "Copyright (C) 2013 by H-Store Project, Brown University, Massachusetts Institute of Technology, Yale University". The benchmark, worker, and loader classes are Apache-2.0. Adapted SQL from the procedures needs the H-Store notice in full. BenchBase has no NOTICE file, so 4(d) of Apache-2.0 asks for nothing there.

**pgbench** is under the PostgreSQL License. The header of `pgbench.c` allows use, modification, and distribution "provided that the above copyright notice and this paragraph and the following two paragraphs appear in all copies". It is permissive and fits beside MIT, with the notice kept in the adapted file. The [documentation](https://www.postgresql.org/docs/current/pgbench.html) shows how to word a likeness: "The scenario is inspired by the TPC-B benchmark, but is not actually TPC-B, hence the name."

**TPC-B** ([specification 2.0](https://www.tpc.org/tpc_documents_current_versions/pdf/tpc-b_v2.0.0.pdf), 1994-06-07) is "Obsolete as of 6/6/95" according to [its page](https://www.tpc.org/tpcb/), but has the same copying notice as TPC-C, and the Policies make no exception for obsolete standards that was found. Follow the same rules, or name pgbench as the source and not TPC-B.

## 5. The repository that follows

### Licenses

The harness is ours, so it can carry MIT, as s4ql does. None of the three planned workloads needs another license as long as it is written anew [I].

```
LICENSE                     MIT, for everything without another notice
README.md                   names, disclaimers, "not official"
THIRD_PARTY.md              one line per directory: source, version, license, copied or written anew
harness/                    MIT
workloads/telecom/          MIT if written anew; LICENSE + changed-file headers if from BenchBase
workloads/orderentry/       MIT, written anew; README.md with the TPC disclaimer and all deviations
workloads/shapes/           MIT, written anew
workloads/<adapted>/        LICENSE of the source; NOTICE only where the source has one (YCSB)
```

Directory names carry no benchmark names: necessary for the TPC's, since "Derived from" must stand before every instance, and simple caution for the others. An adapted file stays under its source's license, with our changes named in it. Do not mix adapted and new code in one file.

Keep out: anything under the GPL (sysbench, sysbench-tpcc), CockroachDB's `pkg/workload`, text and sample programs from the TPC's specification, and, unless Markus wants a CPL directory, IBM's suite.

### Exact notices

**`LICENSE` at the root:** the text of s4ql's `LICENSE`, unchanged: "MIT License", "Copyright (c) Maragu ApS", and the two paragraphs that follow.

**Each file adapted from an Apache-2.0 source.** The first line is the source's own, here BenchBase's; for go-tpc, whose files have no header, name the project instead. The full text of [Apache-2.0](https://www.apache.org/licenses/LICENSE-2.0.txt) goes in the directory's `LICENSE`.

```
// Copyright 2020 by OLTPBenchmark Project
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//
// This file was changed by Maragu ApS: adapted from <path> in
// https://github.com/cmu-db/benchbase at 33c00473 to Go and to s4ql's SQL.
```

**`NOTICE` in a directory adapted from YCSB:**

```
=========================================================================
NOTICE file for use with, and corresponding to Section 4 of,
the Apache License, Version 2.0,
in this case for the YCSB project.
=========================================================================

   This product includes software developed by
   Yahoo! Inc. (www.yahoo.com)
   Copyright (c) 2010 Yahoo! Inc.  All rights reserved.

   This product includes software developed by
   Google Inc. (www.google.com)
   Copyright (c) 2015 Google Inc.  All rights reserved.
```

**Each file adapted from pgbench:**

```
// Adapted from src/bin/pgbench/pgbench.c in PostgreSQL. Changed by Maragu ApS.
//
// Copyright (c) 2000-2026, PostgreSQL Global Development Group
// ALL RIGHTS RESERVED;
//
// Permission to use, copy, modify, and distribute this software and its
// documentation for any purpose, without fee, and without a written agreement
// is hereby granted, provided that the above copyright notice and this
// paragraph and the following two paragraphs appear in all copies.
//
// IN NO EVENT SHALL THE AUTHOR OR DISTRIBUTORS BE LIABLE TO ANY PARTY FOR
// DIRECT, INDIRECT, SPECIAL, INCIDENTAL, OR CONSEQUENTIAL DAMAGES, INCLUDING
// LOST PROFITS, ARISING OUT OF THE USE OF THIS SOFTWARE AND ITS
// DOCUMENTATION, EVEN IF THE AUTHOR OR DISTRIBUTORS HAVE BEEN ADVISED OF THE
// POSSIBILITY OF SUCH DAMAGE.
//
// THE AUTHOR AND DISTRIBUTORS SPECIFICALLY DISCLAIMS ANY WARRANTIES,
// INCLUDING, BUT NOT LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY
// AND FITNESS FOR A PARTICULAR PURPOSE.  THE SOFTWARE PROVIDED HEREUNDER IS
// ON AN "AS IS" BASIS, AND THE AUTHOR AND DISTRIBUTORS HAS NO OBLIGATIONS TO
// PROVIDE MAINTENANCE, SUPPORT, UPDATES, ENHANCEMENTS, OR MODIFICATIONS.
```

**Each file adapted from SmallBank's procedures:**

```
// Adapted from BenchBase, https://github.com/cmu-db/benchbase at 33c00473.
// Changed by Maragu ApS.
//
// Copyright (C) 2013 by H-Store Project
// Brown University
// Massachusetts Institute of Technology
// Yale University
//
// Permission is hereby granted, free of charge, to any person obtaining
// a copy of this software and associated documentation files (the
// "Software"), to deal in the Software without restriction, including
// without limitation the rights to use, copy, modify, merge, publish,
// distribute, sublicense, and/or sell copies of the Software, and to
// permit persons to whom the Software is furnished to do so, subject to
// the following conditions:
//
// The above copyright notice and this permission notice shall be
// included in all copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND,
// EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF
// MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT.
// IN NO EVENT SHALL THE AUTHORS BE LIABLE FOR ANY CLAIM, DAMAGES OR
// OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE,
// ARISING FROM, OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR
// OTHER DEALINGS IN THE SOFTWARE.
```

### What the README says

Proposed text. The sentence on TPC-C is the TPC's own from 8.1.5; the rest is drafted here.

> **Not official benchmark results.** The workloads here compare s4ql with SQLite on the same machine. They are not implementations of any standard benchmark, their results are not audited or endorsed by anyone, and they must not be compared with published results of the benchmarks named below.
>
> **Order entry.** This workload is derived from the TPC-C Benchmark and is not comparable to published TPC-C Benchmark results, as this implementation does not comply with all requirements of the TPC-C Benchmark. The deviations are listed in `workloads/orderentry/README.md`. TPC Benchmark and TPC-C are trademarks of the Transaction Processing Performance Council.
>
> **Telecom.** This workload is modelled on the TATP benchmark. It is not the TATP Benchmark Suite, and its results are not TATP results.
>
> **Shapes.** These statements have shapes like those of sysbench's OLTP scripts. They were written for this repository and contain no code from sysbench.

The order-entry disclaimer is repeated beside every table and chart with its results. Throughput is reported as transactions per second, or new orders per second, and never as tpmC. TATP's own metric, MQTh, is best avoided too [I].

The deviations to list for order entry, at least: types (`text`, `integer`, `real` for money), a key added to the history table, statements rewritten, no terminals and no think or keying times, one writer, the durability of the store used, the length and method of a run, the metric, and no audit or price.

## Open points for Markus

1. **TATP's specification was not read directly.** Its permission is known from an excerpt only. Someone should open the PDF in a browser and check the notice before the workload is published.
2. **Whether a schema and short SQL statements are protected.** No text read decides it. Turso assumed so for TATP and kept the CPL. The cautious way is names and statements of our own.
3. **The name "TATP".** No rule was found, and no trademark register was searched. Is "modelled on TATP" in the README acceptable?
4. **The origin of BenchBase's TATP statements.** They are published as Apache-2.0. If they were copied from IBM's suite, the CPL could apply underneath. Accept BenchBase's word, or write our own?
5. **Whether the TPC's copying permission covers changed statements** in a repository under MIT. Moot if nothing is copied from the specification.
6. **The TPC's written permission for the name.** The strict reading of 8.1.4 asks for it before "TPC-C" stands in a public README, even with "derived from". Three ways:
   - ask the TPC (a message to an outside organisation, so only Markus can approve it);
   - use the name only inside the disclaimer that 8.1.5 demands, without asking, which rests on reading 8.1.5 and the quick reference as enough;
   - leave the name out, which conflicts with 8.1.5 if the workload is derived work.
7. **How close the sysbench shapes may be.** Own names and own filler avoid the question, at the price of being slightly less recognisable.

Until 6 is decided, the workload can be built and run, but the README's paragraph on it and any published number should wait [I].
