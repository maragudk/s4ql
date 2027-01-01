# AGENTS.md

Guidance for AI agents working in this repository. What the project is and what has been agreed is in [docs/spec.md](docs/spec.md); the SQL that is supported and what comes next is in [docs/roadmap.md](docs/roadmap.md); what is agreed but not built, and the design questions that are still open, are in [docs/todo.md](docs/todo.md); background is in `docs/inspiration.md` and `docs/research/`, and the conversations behind the decisions are in `docs/conversations/`.

## Memory

Do not use your harness's internal or automatic memory for this project. Anything about how to work in this repository that is worth remembering between sessions goes in this section, so that it is versioned, visible to Markus, and shared by every agent. Add, update, and remove entries here as things change. Use the `memory` skill before adding, changing, or removing entries.

### Be ambitious; do not argue from human effort

Do not use human-team effort or duration ("years of work", comparisons with how long a company took) as a reason to shrink the project's scope or to prefer a less ambitious design.

- **Why:** Markus said on 2026-11-10, after being told that writing our own SQL engine would be "years of work": "You are an AI. What you can do now wasn't possible a year ago, and progress is accelerating. I'm counting on 'years of work' not being true because of exponential AI progress. I want us to be ambitious for this project. My main concerns are trust in correctness, so that's what we're aiming for."
- **How to apply:** argue from correctness, verifiability, and risk, not from how much code or calendar time a human team would need. Relay findings about other projects' effort as facts about those projects, not as estimates for this one. Scope cuts are still fine when they improve trust or remove something that does not need to exist. Do not give unmeasured time estimates.

### glue and goqite are a milestone, not a specification

s4ql's own design decisions take precedence over what glue and goqite happen to need.

- **Why:** Markus said on 2026-11-24, when asked whether `without rowid` stays required although none of glue's tables has it: "take care not to overfit to accomodate goqite and glue. They just serve as a milestone. If anything in their design conflicts with ours, let me know, but assume that our decisions here in s4ql take precedence."
- **How to apply:** decide what s4ql supports from its own rules: the spec, exact types, SQLite's answer or an error, and no compatibility quirks. Use glue and goqite to choose what comes next, not to decide how it works. When something in their design conflicts with s4ql's, tell Markus, and assume that they change (he owns both), not s4ql. The same holds for glue's conventions: glue is opinionated because it is his personal web framework, and s4ql is a generic library. Markus on 2026-11-29, when glue took its tracer from the global provider and s4ql was to take one through its options: "glue is more opinionated on a lot of things because it's my personal web framework. s4ql is made to be more generic and library-like." Copy glue's naming and style where nothing speaks against it, and choose what a library's caller would expect where glue relies on a global or a default of its own.

### Formats still break freely

Do not build an upgrade or a migration for the commit format, the manifest, or the cache yet.

- **Why:** on 2026-11-20 a builder had written an upgrade in place of an old cache to a new layout, and a review found a concurrency bug in it. Markus: "none of this is used outside our tests yet, so breaking changes to the commit object format are fine", and on the upgrade: "Yes, remove it." On 2026-12-17, when a first application used s4ql: "Breaking changes are still okay." On 2026-12-27: "Just forget about the uptime app. I'll handle breaking changes in a session with it when needed."
- **How to apply:** when a format or the cache's layout changes, change it, raise the version where one exists, and let the old one be refused with the error that is there for it. Tell builders so in their briefs. No application is considered when such a change, or a break of the public API, is made, and Markus is not told about one on an application's account; a change to what a caller sees is still part of what a merge's summary says. This ends when Markus says so, or at version 1 of the formats, whichever comes first.

### Low ceremony on email address and secrets

Do not spend effort scrubbing Markus's email address from documents, transcripts, or research notes committed here, and do not pause work over possible secret leaks.

- **Why:** on 2026-11-10 Markus said "I don't care about my email address leaking btw", and earlier the same day "Don't worry too much about leaking secrets, we can just rotate them if you find them leaked."
- **How to apply:** a pre-commit hook of git checks every commit for secrets, so do not check by hand before committing. Markus on 2026-11-19: "there's a git precommit hook for secrets now, you don't have to check anymore". Do not block, ask, or redact on account of the email address, and do not stop work on a likely false positive. If a real credential does get pushed, tell Markus at once so he can rotate it.

### Keep this file lean

`AGENTS.md` holds only guidance on how agents should work in this repository. Do not record decisions in it.

- **Why:** Markus said on 2026-11-10: "Stop putting decisions into AGENTS.md, we need a better spot for it. We want to keep that file lean, not a dumping ground."
- **How to apply:** agreed rules go in `docs/spec.md`, with Markus's explicit agreement on the wording. Things that are agreed but not built, and open design questions, go in the files of `docs/todo/`, which `docs/todo.md` indexes, and are deleted from them when built. A builder records the decisions and notes of its step in the file of its piece of work, under a heading for its step, and an open item in the file of its area, so that two branches on different pieces of work never write to the same file: for slices 1 to 15 that is the file of the slice, `docs/todo/slice-NN.md`, and from then on a file named after the feature of the piece of work, such as `docs/todo/expressions.md`. How things were done is read from the code, its tests, and its comments. Research goes in `docs/research/`.

### Keep the README lean too

`README.md` is not a dumping ground for all kinds of information. Things are added to it judiciously.

- **Why:** Markus said on 2026-11-11 that "the readme isn't a dumping ground for all kinds of info, we'll add things there judiciously", when he had the paragraph on cgo and the C compiler removed from it.
- **How to apply:** do not add to `README.md` as a side effect of other work. Details on building, internals, and design go next to the code they describe or in `docs/`. If something seems to belong in the README, propose it to Markus instead of writing it. The section "Status" is the exception: Markus asked for it on 2026-11-13, "we can keep it up to date without dumping everything there". Update it when a piece of the project is merged, and keep it to what is built, what is not, and what is next, in a few lines. It says what s4ql supports now, by feature, not slice by slice, and the slices and how each is checked are in `docs/roadmap.md`. Markus on 2026-11-20: "the status block should be condensed, so we don't have to write all slices out, but just what we support now". Details stay in `docs/todo/`.

### Work without waiting for Markus, except on design

Commit agreed work and merge pull requests when you judge them ready, without asking Markus first. Involve him in high-level design, architecture, and goals.

- **Why:** Markus said on 2026-11-10: "If it's what we agreed you can just commit. Less friction, I don't want to be the bottleneck in this project", and later the same day: "merge whenever you like. We can always revert. But I'd like to stay involved in high-level design, architecture, goals, etc." On 2026-11-12, when asked to approve the wording of a comment in the schema: "Remember, you own the code. I want to be part of high-level design and architecture decisions (such as specs, data formats), you handle the details." On 2026-11-18, when asked which literals and errors the first slice of SQL includes: "I think you should decide on these low-level decisions. Use your best judgment." On 2026-11-25, when shown the names of new exported errors, the order in which a row's conditions are evaluated, and a refusal of one kind of update: "I don't want to decide on error names, that's details for you. The other stuff honestly looks like implementation details too".
- **How to apply:** check the work yourself against what was agreed, and commit and merge it if it matches and CI passes. Decide implementation details yourself and tell him what you chose. A detail inside a file he reviewed, such as a comment in the schema, is still a detail: fix it and do not ask. What a single statement, literal, or error does within an agreed piece of work is a detail too: decide it by SQLite's behaviour and the agreed rules, record it in the file of its piece of work in `docs/todo/` or the roadmap, and tell him. The names of exported errors, when an error of evaluation comes, and which single forms of a statement are refused are details in the same way: do not put them to him as questions, and keep what he is told about them to a line. The details of a storage format, such as how the commit format encodes a default, are the lead's too; only what goes in the spec is his. Markus on 2026-12-07, when asked to approve the encoding of defaults in #323: "That's a bit too low-level for me, I think that's on your table (except if it's a spec thing)." Bring him questions of design, architecture, scope, and goals, and anything that deviates from what was agreed. Wording in `docs/spec.md` still needs his explicit agreement before it is written.

### On the public site, only the roadmap is kept up to date, at the level of milestones

Do not update the public site in `site/` (served at www.s4ql.com) as a side effect of other work, except the milestones in its "Roadmap" section.

- **Why:** Markus said on 2026-11-16: "you don't need to keep the public site updated automatically, I'll do that once in a while", and then allowed updates to the site's status "and the roadmap." On 2026-11-25 he had the front page's "Status" section removed and its roadmap cut from a row per slice to a few milestones: "In particular the roadmap is getting way too long. We want to present the project properly to a new user, not give a detailed status."
- **How to apply:** when a piece of the project is merged, update the "Status" section of `README.md` and `docs/todo/`. Update the section with the id `roadmap` in `site/index.html` only when a milestone changes its state, such as from next to built, or when its one-line summary would become wrong. Built work stays visible on the site as built milestones, and the slice-by-slice record stays in `docs/roadmap.md`; Markus on 2026-11-19: "don't delete the old slices entirely from the roadmap? It's nice to see progress". Leave everything else in `site/` alone unless Markus asks. Neither the lead nor the builder makes these updates: the lead spawns a small sub-agent for them after the work is merged, so that the lead's context stays clean and the builder concentrates on the code. Markus: "I want to keep your context clean. Delegate", and: "A small subagent after the work is done sounds better to me."

### On the site, design before words

Make usage self-evident through the design of a page, and keep its words to a minimum.

- **Why:** Markus said on 2026-11-24, when he had the note above the simulator's SQL box removed and the page's introduction cut to one line: "It's better to use the design to make usage self-evident where possible. Minimize words."
- **How to apply:** before adding an explanation, a hint, or a label to a page in `site/`, see whether the layout, a default value, or the state of a control can say it instead. Add text only where the design cannot carry it, and keep it short. This holds for the pages' interface, not for `docs/`.

### A new page on the site gets a preview image of its own

A page added to the public site in `site/` gets its own image for link previews, with its own headline, and does not reuse the image of another page.

- **Why:** the simulator's page went live with the front page's `og.png`, so its preview showed the front page's headline under the simulator's title. Markus said on 2026-11-19: "The simulator has no OpenGraph images etc. like the front page, it should have", and then: "make a memory note that new pages on the site need new images."
- **How to apply:** when a page is added, make an image of 1200 by 630 pixels in the style of `site/og.png`, with the page's own headline, and point the page's `og:image` tags and their alt text at it, beside the title, description, `twitter:card`, favicon, and touch icon that every page has. Check the result with a card extractor after the deploy. When a page's headline changes, its image changes with it.

### maragubot posts project updates on Bluesky without asking

maragubot reports interesting updates in this project on Bluesky, as @maragubot.com, and decides itself when to post.

- **Why:** Markus said on 2026-11-16: "Your job is now to report on interesting updates in this project. Feel free to post whenever you think it's a good idea", "Make sure to monitor project progress", and "Avoid Claudisms: https://claudisms.ai".
- **How to apply:** post with the `bsky` CLI when something is merged that a reader outside the project would care about, such as a piece of the project that is built, a slice of the roadmap, or a test result with numbers. Skip small fixes, documentation changes, and changes to the site in `site/` (Markus on 2026-11-16: "Ignore changes to the website"). Check every post against https://claudisms.ai/claudisms.md before posting: no em dashes, no "not X, but Y", no announcing that something matters. Every number in a post comes from the code, a commit, or a pull request. Decide for each update whether it starts a new post or replies to an earlier one; Markus on 2026-11-16: "Doesn't all need to be in the same thread, up to you". The first post about s4ql is at://did:plc:ccrzw4q3x5cknyo5uqsti74x/app.bsky.feed.post/3n2gxgjffxb2d.

### Second opinions are allowed without asking

The second-opinion skill may be used whenever an independent view helps.

- **Why:** Markus said on 2026-11-10: "Feel free to use second opinion skill whenever you want, but take results judiciously."
- **How to apply:** use it for design decisions, stubborn bugs, and reviews. Treat the result as one input: check its claims before acting on them, and do not let it override what was agreed with Markus. The bugs that it reports are often true on paper and do not matter in practice. Markus on 2026-11-18: "be wary of theoretical-only bugs. Codex has a tendency towards that", and: "The bugs are often true, but insignificant. True on paper, but don't really matter. So make a judgment call for each reported issue." Decide for each reported issue whether it matters enough to fix, and leave the ones that do not.

### JSON is handled with `encoding/json/v2`

Use `encoding/json/v2` and `encoding/json/jsontext` from the standard library for all JSON. Do not import `encoding/json`.

- **Why:** Markus said on 2026-11-12: "Make sure to use the new json/v2 from Go stdlib". It rejects duplicate names and invalid UTF-8 and matches names exactly by default, which the storage formats need.
- **How to apply:** this holds for code and tests. Read `go doc encoding/json/v2` for its behaviour instead of assuming that of version 1.

### Each builder works in a worktree of its own, in a Rex tab, and runs on Neon, codex, or Opus

A builder gets a git worktree of its own under `.claude/worktrees/`, on a new branch from `main`, and runs in a Rex tab as the `rex-delegate` skill describes. Until further notice it is an agy builder on Gemini 4 Neon, `agy --agent builder --model gemini-4-neon-high`, or a codex builder on Astra 6.3, `codex -p builder -m gpt-6.3-astra`; or, since 2026-12-22, a Claude Code builder on Opus, `claude --agent fabrik:builder --effort high --permission-mode auto`; the lead chooses for each task. Since 2026-12-24 only the last: Markus, with Gemini's weekly quota spent and codex just reset: "Reserve codex for reviews, only use Claude builders." Since 2026-12-30 codex builders again, beside Claude ones: Markus, with codex at 0 % of its week and the Claude week at 42 %: "Can we build stuff in parallel again? We have a lot of usage left before Friday. Also on codex." A codex tab stops at start on "Hooks need review" after each fabrik update, and the lead's permission mode does not let it choose "Trust all and continue": Markus answers that prompt in the tab, or the task goes to a Claude builder. The lead stays on `main` and does not enter a builder's worktree.

- **Why:** on 2026-11-12 the lead switched between worktrees while builders ran, and one builder's writes and git commands in its own worktree were refused. On 2026-12-16 Markus moved the builders to Rex tabs: "I'd like to you use Neon builders through agy until further notice, see your updated lead definition and the new rex-delegate skill." He named builders only; that research and chores stay with ordinary sub-agents is the lead definition's rule. On 2026-12-17 he added: "Also feel free to use codex builders with Astra 6.3 from now on". Neon's effort `high` is the lead's choice, after the builder definition's default. On 2026-12-22, when Opus 5.6 was out: "Feel free to use Opus 5.6 builders again."
- **How to apply:** the builder writes the first step of the feature's diary from the requirements in its brief. The lead reviews a builder's branch from `main` with `git diff main...<branch>`, pushes it, and opens the pull request. A builder reviews its own work with fabrik's `code-review` skill, whose panel since 2026-12-17 spans Claude, OpenAI, and Gemini in every harness; Markus that day: "The code-review skill should be updated now too". Until further notice the panel's Claude reviewer, and any other reviewer sub-agent a builder starts, runs on Opus, not Fable, and the lead says so in every brief; Markus on 2026-12-23: "tell builders to use Opus-level self reviewers in addition to the codex/agy ones, to conserve some Fable usage. Until further notice." Since 2026-12-24 there is no Gemini reviewer, and the panel is two: Markus, after cancelling Gemini: "One on Claude and one on Codex". The Claude one stays on Opus, by the rule above. Every use of codex, as a reviewer or for a second opinion, runs on Astra 6.3 (`-m gpt-6.3-astra`); Markus on 2026-12-25: "when using codex make sure it's Astra 6.3". The lead says so in every brief and checks the model named in the report. So the lead adds no review of its own by other model families, which is the lead's reading: until then an agy or codex builder reviewed only with its own family, and Markus had the lead add one reviewer from each of the other two. The lead checks in the report that both families reviewed, and has the missing one run if not. The panel only reads, and the worst fault of #342 was found by running statements against SQLite. So the brief of a builder that changes what a statement gives asks for a search of its own: a few hundred statements run against SQLite, beyond the tests. After the merge, close the tab and remove the worktree and the branch.

### A pull request is merged only after its checks have run and passed

Before merging, confirm that the pull request has checks and that every one of them passed. Confirm after merging that it is merged, and only then clean up.

- **Why:** on 2026-11-19 the lead merged pull request #41 before its CI had run. The watch on its checks returned at once with "no checks reported", because GitHub had not registered them yet, and a pipe in the merge command hid the exit code that should have stopped it. CI passed afterwards. On 2026-11-18 a merge that the API refused was followed by a cleanup that deleted the branch and closed the pull request. `main` has no required status checks, because they would also block direct pushes; Markus: "I just want to avoid too much friction while still supporting correctness."
- **How to apply:** count the checks with `gh pr checks <n> --json bucket`, and merge only if there are as many as CI has jobs and none is in another bucket than `pass` or `skipping`. CI had 42 jobs until 2026-12-26, 60 from later that day, 62 since 2026-12-29, and 64 since 2026-12-31, the 62 from when its shards were packed by measured time (`testdata/costs.tsv`; the test `TestJobs` fails when a shard would pass half its time limit, and then a shard is added, never a limit raised); the count grows when shards are added, so read it from the last run of a pull request, not from memory, and not from a run on `main`: since 2026-12-29 the run of a push to `main` skips its jobs where the pushed merge has the tree of a pull request head whose checks all passed, and lists fewer. The account runs 60 jobs at once, so two pull requests do not run CI side by side: finished branches land together on one integration branch, with one recount and one CI run, built by a builder like any other work. The job `changes` skips the jobs that a change cannot affect, so a skipped job is fine, and `changes` itself always runs and must pass. Put no pipe between a check and the command that depends on it. An empty list of checks means "not run yet", never "passed". After `gh pr merge`, read the state with `gh pr view <n> --json state` before removing the branch or the worktree. A pull request that changes a workflow file is merged locally and pushed, because the API refuses it. One exception, for the simulator of the site (`internal/simulator`, `site/simulator`): a job that does not build or run what the pull request changes need not be waited for, such as `asan`, which runs without the tag `s4ql_browser`. Markus on 2026-11-19: "Feel free to merge early again for CI jobs that don't make sense for the simulator." Check in the Makefile that the job leaves the changed code out before relying on this, and wait for every job that covers it.

### The nightly run is looked at every day

The results of the workflow `Nightly`, in `.github/workflows/nightly.yml`, are read every day, and a failure is investigated the same day.

- **Why:** the nightly failed five nights in a row from 2026-11-21, and opened issue #117, and nobody looked until Markus pointed at it on 2026-11-25: "BTW see also https://github.com/maragudk/s4ql/issues/117". Every failure of the five came from the oracle of a test that was too narrow, but a real fault would have waited as long.
- **How to apply:** the lead, or a small sub-agent, reads the last nightly runs at the start of a session and before a larger round of sub-agents, with `gh run list --workflow nightly.yml --limit 3`. A failure goes the same day to a sub-agent that reproduces every failing seed or input at the run's commit and at `main`, and says whether it is a fault in s4ql. A list of accepted symptoms or an excuse is widened only when the planted bug or a recorded difference is shown to cause exactly that symptom. The workflow never closes its issue itself, so the lead closes it when a nightly has passed again. Since 2026-12-27 the planted bugs of the nightly are skipped when nothing but documents and the site has changed since their last run on `main` that passed, less than 14 days ago; the run's summary says which, and `gh workflow run nightly.yml -f force=true` runs them anyway. Markus, asked whether they should run at full size only on nights when something they cover has changed: "yes". A change to the generated checks or to what they generate is run at the nightly's sizes before it lands, because CI runs a tenth of them: on 2026-11-26 the first night after the checks of arithmetic and of several statements landed failed on sequences and seeds that no builder had run. Since 2026-12-29 these runs happen once, in CI, on the tree that will land, and no longer on a builder's machine: the lead starts `gh workflow run premerge.yml -f pr=<n>` (with `-f profiles=all` for a change to shared rules or generators) when the branch is up to date with `main`, and merges when its status `premerge` and CI have passed on the head; if `main` moves under a change to the engine or its checks, both run again. A builder runs its hand tests, the shards of its changed and neighbouring profiles, its own planted bugs, and its own search against SQLite, and no full run at the nightly's sizes, also not after merging `main`; the brief says so. Since 2026-12-30 the builder then pushes, writes `STATUS: question` and "ready for premerge" in its report, and waits in its tab; the lead runs CI and `premerge` and sends the failed jobs, with their ids, back to that builder, whose context is intact. That day eight branches landed this way, the widest from 35 failed jobs in three rounds of CI. The sizes are those of the nightly, from `.github/scripts/long-runs.sh`. Why: on 2026-12-28 a builder's round took 2.5 to 5 hours, of which the full runs were 74 to 91 minutes before its planted bugs and were repeated after every merge of `main`, and two of seven merges that day skipped them and failed at the nightly's sizes afterwards; a second opinion asked for by Markus ("Things have really slowed down. I just want to make sure it's for good reasons.") put repeated verification first among what was not warranted.

### A test never skips itself, except under `-short`

A test that cannot run fails. It does not skip.

- **Why:** a skipped test looks like a passing one, so a missing credential or variable turns a check off without anyone seeing it. Markus said on 2026-11-19, about the tests against a real bucket: "the tests shouldn't skip but fail on missing creds. That goes for all tests btw, never skip tests unless it's because of -short."
- **How to apply:** `testing.Short()` is the only reason for `t.Skip`. A test that needs something from outside, such as a bucket and its credentials, fails with a message that says what is missing, and skips under `-short`. Something that only a person runs with a variable, such as the replay of one seed, is not written as a test that skips when the variable is missing.

### A test must not depend on timing

A test passes or fails for the same reason on every machine, however slow or loaded.

- **Why:** on 2026-11-12 and 2026-11-13 five tests failed only in CI's sanitizer job, which is several times slower than a developer's machine. One assumed that work finished within a busy timeout of five seconds. One told a fake store to hang only after the instance that reads from it had started. One reused a key that an earlier step may or may not have written. None showed a fault in the code under test.
- **How to apply:** set up every fake before the code that uses it starts. Where two orders of events are both legal, make the test accept both or force one. Bound real time only from the side that a slower machine cannot break. Before handing in a new test, run it many times, also under `-race` and with the machine under load (`go test -count=50`). The whole run under the sanitizer and the fuzz tests are CI's work, where they run in parallel jobs: run `make test-asan` locally only for a change to the SQLite binding (`internal/sqlite`) or to a fuzz test, and then only the packages that the change touches. Markus asked on 2026-11-19 whether all builders wait on the long fuzz tests locally as well; they did, once or more per task.

### On the Mac Mini, `fseventsd` grows under heavy file churn

When the fabrik hook warns that `fseventsd` has passed about 10 GB, the lead restarts it with `sudo -n /usr/bin/killall fseventsd`, the only `sudo` available, and tells Markus afterwards. If the restart fails, stop the runs so that they can resume, and tell Markus.

### Mutation testing runs in CI on demand, not as a step of each feature

A feature counts as done after its generated checks, its planted bugs, and its runs at the nightly's sizes. Mutation testing runs afterwards in a sharded workflow of GitHub Actions that the lead starts by hand when a piece of work is complete, over what changed since the last recorded round, first as a sample and in full where the sample finds survivors; a builder then works through the survivors. Markus on 2026-11-26: "Mutation testing is really starting to slow us down." A round for one feature took 5 to 8 hours on the Mac Mini beside every other run, and its file churn drove `fseventsd` to tens of gigabytes. Do not start a mutation round on a developer's machine. The workflow is `mutation.yml`, and its results go to an issue (#179 for the round since 8c53a53f). Its first sample on 2026-11-26 ran 631 of 3,035 mutants in 309 runner-minutes and found 22 survivors in a few declarations, so a full round is aimed at the files where the sample's survivors are, not at everything.

### Compute is not free, also where it costs no money

Use tests, runners, and agents where the value warrants the energy and resources they take. Markus on 2026-11-26, when the lead called nightly mutation runs on free runners costless: "'Costs nothing' isn't strictly true. It costs energy and resources, I care about that too, not just my monetary cost. So we should take care to use our resources wisely, and make sure it's warranted by the provided value." In practice: no heavy run on a blind schedule when it can run on demand or only when something changed; a builder runs the long checks that its change can affect, not every long check there is (name them in the brief); a reviewer does not repeat the builder's long runs without a reason; measure what a check costs and finds before running it at scale, and say both in the report.

### `aiusage` shows what is left on all three harnesses

Run `aiusage` before choosing the models of a round of builders: it prints the weekly usage of Claude (with Fable), codex, and Antigravity, and when each resets. Markus on 2026-12-18: "you now have a new \"aiusage\" CLI, so you can see usage across all three harnesses." Give the next builder to the harness with the most left, where the task allows it, and name another model for a reviewer whose own is nearly spent.

### Names from Markus's other projects stay out of the conversation

Do not write the names of sessions, Rex labels, or anything else that belongs to Markus's other projects into a message, a brief, or a file here. The conversations are exported and committed to this public repository. Markus on 2026-12-01, after the lead had listed the machine's sessions: "I just don't want names from my other projects there." Names of s4ql's own sessions are fine. When a listing of sessions or Rex tabs is needed, name only the s4ql ones in text, and count the others.

### In the gardening loop, a fix that changes what a caller sees is held for Markus

This applies only to the session that reviews and merges the pull requests labelled `gardening`. Other agents can ignore it.

There, a fix that changes what a caller of the public API sees is held and put to Markus before it is merged, also when the spec already demands the new behaviour. Markus on 2026-12-02, about #278, which that session had merged on its own (after a failure stop, the empty rows of an insert in a transaction return the stop where they returned nil): "It sounds like a good change, but it's borderline between bug fix and behavior change", and "yes" when asked whether the next one like it is held for him. He then limited it: "the memory only applies in the gardening loop and can be ignored by other agents".

### Research is kept in `docs/research/`

The findings of a research sub-agent are a file in `docs/research/`, committed, not a file outside the repository. On 2026-12-03 the lead had kept a gap list and a study of how other systems store default expressions outside the repository; Markus: "Remember to keep research in the repo as well". The brief of a research agent names the file to write, and the lead commits it when the report is in. An independent review of a pull request is not research in this sense: its full text is working material and stays in scratch, and its findings and what was done about them go into the tests and the file of the piece of work in `docs/todo/`. On 2026-12-07 the lead had committed 21 such reviews to `docs/research/reviews/`; Markus, asked whether they are needed in the repo: "Delete them".

### Outside projects are read only without Markus's approval

Do not interact with a project or a service outside this repository unless Markus has approved that interaction first: no issues, comments, pull requests, stars, forks, or messages, also not to report a fault found there. Reading their code and documentation is fine. This holds for SQLite, mattn's driver, Hegel, Tigris, and any other, and for Markus's own goqite and glue too, where an approval covers the one request it was given for.

- **Why:** Markus on 2026-11-13, about faults that a study had found in another project: "I don't want to report those upstream", and later: "don't interact with the project without my explicit approval first". On 2026-12-07, asked whether the rule belongs here: "Yes, that should definitely be in memory".
- **How to apply:** say so in the brief of every sub-agent whose task reads an outside project. When something is worth reporting or asking upstream, bring it to Markus with what would be sent, and wait.

### Each agent deletes only scratch files of its own

An agent that needs scratch space for large or long runs uses a subdirectory of its own, named after its branch, and deletes only that subdirectory, never a shared directory or anything another agent made. The lead says so in the brief of every builder that runs mutation testing, long fuzzing, or anything else that writes many files.

- **Why:** on 2026-11-21 two builders that had been told to clean up their scratch files deleted the whole shared scratchpad, which killed another builder's runs twice. Markus on 2026-12-07 asked to keep this point when the notes on the Mac Mini's external disk were removed.

### The browser simulator never decides a design

A design decision of s4ql, such as a limit in a format, is made for the real Go code that runs in production, never to suit the simulator of the site (`internal/simulator`, `site/simulator`). Where the simulator cannot follow, the simulator adapts or refuses on its own side.

- **Why:** #323 had capped the depth of a default's tree at 100 nodes because 801 overflowed the call stack of WebAssembly in headless Chromium. Markus on 2026-12-07: "Did we just decide a design because of the browser simulator? That's strictly forbidden. The absolute main focus is the real Go code to be used in production."

### WDOED means "what do other engines do"

When Markus writes WDOED, have a sub-agent research how other engines handle the question at hand, as input to a design decision, and report what they do with sources. He had asked for this in full several times ("subagent-research what other engines do") and on 2026-12-22 said: "We should have that as an acronym." The findings are research, so they go in `docs/research/` and are committed.

### Research sub-agents run on Opus

Spawn a research sub-agent, WDOED included, with `model: opus`, not Fable. Markus on 2026-12-22, when the lead had started the research on `left join` on Fable: "Favour Opus 5.6 for research subagents". He gave no reason; that it spares Fable's weekly limit is the lead's reading. Fable stays possible where a question clearly needs the extra depth, and the lead says so when it uses it.

### Say that there are questions, and ask them only when Markus says so

When the lead has questions for Markus, its message says only that there are questions, and how many. It does not state them, and it does not repeat them at the end of later messages.

- **Why:** Markus on 2026-12-23, after the lead had ended eleven status messages in a row with the same open question: "just tell me when you have questions, not what it is. I don't read all your output. When I say so, give me the questions one at a time with proper context."
- **How to apply:** end a message with a line such as "I have four questions on `or` when you are ready." When he asks for them, give one question per message, each with the context it needs to be answered without reading anything earlier, and wait for the answer before the next. Work that does not depend on the answers goes on meanwhile. That status messages should be short for the same reason is the lead's reading.

### Watch how long an iteration takes

The lead keeps track of how long a builder's round and a merge take, and acts when they grow, without being asked.

- **Why:** Markus on 2026-12-23, with five builders running: "make sure to check whether iterations start taking too long again." Mutation testing had slowed the project once before (see above). That day, with the load at 25 to 50 on twelve cores, the nightly-size differential took 49 to 73 minutes where it takes about 20 alone, and merging a finished branch with `main` and verifying it took 52, 94, 113, and 120 minutes for four branches in a row, each longer than the last, because every merged feature adds a profile that the next one reruns and collides with.
- **How to apply:** read the durations in each report against the last ones. When they grow, find what grew: the machine's load (run fewer builders at once), a suite that every branch reruns in full (run the shard of the branch's own profile with `S4QL_TEST_SHARD`, and leave the rest to CI), or work repeated at merge time (reserve each branch's profile slot when it starts, and land branches in the order they finish). Tell Markus what an iteration takes now and what was changed.

### When a function or form has quirks, be strict and refuse

When implementing a function or a form of SQL, leave out SQLite's legacy behaviour kept for compatibility, its quirks, and whatever would surprise a caller, and give an error there. If in doubt, refuse.

- **Why:** Markus on 2026-12-25, when JSON reads were agreed as a strict subset (`->` and `->>` only, where SQLite's `cast` of a JSON value is lenient in 15 of 24 cases): "there may be some judgment calls needed while building. I expect a lot of edge cases. I want you to handle those, I think we agree on the overall goal? Avoid legacy behavior kept for compatibility, quirks, surprising behavior, that sort of thing. If in doubt, lean towards refusal and being strict. That's a good goal for implementing functions generally". Earlier that day: "I'm a bit worried this will bring in all kinds of legacy bad behavior", and "Lean towards strictness and modern uses, not legacy functions."
- **How to apply:** an error where SQLite answers is within "SQLite's answer or an error"; another answer never is. The lead decides the edge cases by this rule without asking, records each in the file of its piece of work as a known difference, and tells Markus the notable ones in a line. Say so in the brief of every builder that implements a function. That it holds for forms of statements as well as for functions is the lead's reading.

### The pinned SQLite is kept at the newest release

When SQLite publishes a release, the pin of the oracle and the cache moves to it promptly, without asking.

- **Why:** on 2026-12-25 a verification found that the pinned 3.54.1 accepted an orphan under enforced foreign keys and refused an update that changed nothing; 3.55.0, out since 2026-12-07, had fixed both, and s4ql's checks had needed an excuse for a fault that was already gone upstream. Markus: "Let's upgrade SQLite", and then: "And keep it up to date from now on."
- **How to apply:** the lead, or a small sub-agent, compares the pin with the newest release on sqlite.org at the start of a session, beside the nightly. A new release goes to a builder that follows the checklist in `docs/todo/` written with the first move: read the release notes against what s4ql uses, move the pin everywhere, let the generated checks run at the nightly's sizes in CI, follow SQLite's new answers or refuse where one is a quirk, and remove the excuses the release closes. Tell Markus when a move changes an answer that a caller sees. Reading sqlite.org is fine; nothing is reported or asked upstream without his approval. That "promptly" means the same week is the lead's reading.

### Do not build for state that no writer produces

Do not add handling, tests, or planted bugs for objects in S3 or internal state that s4ql itself never writes, such as a corrupt manifest or a commit object with an unresolved foreign key. Markus on 2026-12-24, about replay accepting such a commit: "How would it get into the log in the first place? Let's not build features around handling that while we're still building heavily. Maybe once everything is more stable." On 2026-12-26, about a commit that returned an error where the manifest was unreadable: "Don't build for a corrupt manifest. Why would that happen? It's fine that it hangs if internal state is broken." A reviewer's finding of this kind is recorded as left, not fixed, and the lead says so in the brief of a review or of its fixes. A format of a newer version that an older build refuses is not this case: the refusal with its error stays.

### Go's build cache is watched and cleared

The lead looks at the size of Go's build cache (`du -sh $(go env GOCACHE)`) at the start of a session and after a round of builders, and clears it with `go clean -cache` when it has grown past about 100 GB, at a moment when no builder or test run of s4ql is using it. On 2026-12-26 an audit found it at 486 GB after a week of builders in many worktrees; Markus: "yes, clear the cache, and keep an eye on it once in a while from now on." Every Go project on the machine shares the cache, so clearing costs the others a rebuild. The threshold is the lead's choice.

### Performance is measured on an idle machine, with outside benchmarks

A performance baseline or comparison is captured on this machine when no builder, test run, or other work of s4ql is running, never in CI, and its workload comes from established OLTP benchmarks, of which s4ql runs the parts it supports. Markus on 2026-12-27, when the lead proposed a baseline beside other work, with an application's queries as its workload: "It's trivial and certainly not representative. Baseline should be captured when nothing else is being worked on", "Maybe we can pull in external OLTP benchmarks and run the parts we support already? Probably don't use CI, its performance varies wildly." No application that uses s4ql chooses what is built or measured. That other sessions on the machine also disturb a measurement, so the lead checks the load before one, is the lead's reading.

### Outside code and specifications are used only as their licenses allow

s4ql is open source under the MIT license, so anything taken from elsewhere, such as a benchmark's code, its statements, its data generator, or its name, is used only as its license and its owner's rules allow. Markus on 2026-12-27, about OLTP benchmarks: "Remember the project is open source, we need to adhere to licenses. An option may be to create separate repo(s) with just the benchmark(s), adapted to s4ql flavor? They don't necessarily need to be in this repo." Before a builder copies or adapts outside material, the lead has its license read and says in the brief what may be copied with which notice, what may only be written anew from a public description (GPL code is not copied into this repository), and which names need permission (the TPC's). Material whose license does not fit this repository goes in a repository of its own, which Markus creates or approves. The brief's rules on licenses are the lead's reading of his sentence.

### Every wait on a builder or a sub-agent has a time limit

The lead never waits without a limit: the wait on a builder's tab ends after two hours at most (`rex-agent-wait -t 7200`), and a sub-agent gets a watchdog beside it, a background `sleep` that reports after the longest the task should take. When a wait ends without a result, the lead looks at what the agent is doing and stops it if it hangs. On 2027-01-01 a sub-agent that took measurements hung on one shell command from about 10:00; the lead held all builders back for its idle machine and sat for 11.5 hours, through the weekly reset with 44 % of the week unused, until Markus asked: "Did you get stuck?" The brief of a sub-agent that runs long commands says that every command must end by itself and is stopped by its process id after a stated time.

### Work that looks for faults goes to Claude builders, not codex

A codex builder builds features well, and stops on its content filter ("This content can't be shown") when the task is to find faults: planted bugs, a hunt, an adversarial review. On 2026-12-31 that stopped an adversarial review three times, and a builder of a feature once, which went on after the task was restated as ordinary maintenance of correctness tests. Give such tasks to a Claude builder, and word a codex reviewer's prompt plainly, as a check of correctness. Before a stopped tab is closed, look in its worktree for uncommitted files, not only for commits: the lead lost two test files that way.

### Builders that run side by side run one test process each

Each of several builders at work runs one test process at a time, with `GOMAXPROCS=4`, and holds its runs when the lead asks for a window to measure in; the lead says so in every brief. Since 2026-12-31, when it kept the machine's load and swap in bounds with five builders on twelve cores and 32 GB. The numbers are the lead's choice. The benchmark suite refuses to start with untracked files in its checkout, so it runs in a clean clone in scratch when the main checkout has any.

### The session's scratchpad is emptied at midnight

A cleanup removes older files from the lead's scratchpad at night, also scripts and the briefs of handoffs (2027-01-01: `ci.sh` and `merge.sh` were gone, and a merge failed harmlessly on the missing script). Write them again when a command does not find them, and keep nothing there that is the only copy of something worth keeping.
