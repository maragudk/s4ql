# Diary: repair the mutation workflow

The last sample of mutation testing ran 299 of its 14,714 mutants, and all 12 of its shards failed. This piece of work finds out why, repairs the workflow so that a sample ends, runs one, and works through its survivors.

## Step 1: Find why the shards failed

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-mutation/brief.md and carry it out.

**Interpretation:** The brief asks to find why run 51752221361 failed and why so few mutants ran; to repair `/.github/workflows/mutation.yml` so that a sample over what changed since the last recorded round ends, with a summary that counts the mutants drawn, run, killed, survived, and timed out, and with the survivors by file and line in the issue; to size the sample by what a mutant costs, measured in a small run first; to run one sample from this branch; and to kill the 4 survivors of the broken run and up to 20 of the new one with tests, each shown to fail on its mutant, with the rest listed in `/docs/todo/mutation.md`.

**Inferred intent:** Mutation testing is to be of use again at a cost that its findings warrant.

