# Does the recall-in-run_code caveat confuse MiMo?

**Status: characterization, run 2026-11-30.** A spot check of one model on one
provider, not a preregistered trial or a survey. In short:

- A two-sentence caveat was added to `recallDataFunc.summary` (the model-facing
  description of `recall` inside `run_code`): rows a program returns "are
  recorded as this run's result, so a later recall can find them again. They
  are copies of the messages you already found, not a second source." The
  concern was that a model meeting it for the first time might misread it.
- Against MiMo-V2.6-Flash on Command Code, 16 sessions per arm, **both arms
  answered the comprehension probe correctly 16/16**. The new text produced
  zero misreads (no `NO`, no `UNCLEAR`) and no refusals, malformed output, or
  provider failures.
- What changed was the *effort*, not the answer: the treatment hedged far less
  (mean 0.38 "unclear/ambiguous/but wait" markers per transcript vs 3.19 in
  the baseline; Mann–Whitney z = 1.81) and used fewer output tokens
  (mean 143 received vs 406). The sentence removes ambiguity; it does not add
  correctness on this probe.
- The text is kept. This is a "no detected confusion on one comprehension
  probe" result, not a claim that the wording is good for every model or task.

## What was under test

Sol's review of the recall self-attestation discussion found that the direct
`recall` tool's exclusion (its own results are left out of the record) does not
extend to `run_code` results, and recommended documenting the asymmetry. Ten
model-facing phrasings were drafted and critiqued; the winner was appended to
`recallDataFunc.summary` in `codefuncs.go` alongside two factual additions
(the `match` field and the 300-rune clipping). The direct `recall` tool's
`Description` was deliberately left unchanged. This is a cached-prefix prompt
change, so it was worth a live check ([`doc/messages.md`](../../messages.md)).

The change under test is Strument commit `c70814f`; the regenerated
`model-facing.golden` is `37288d1`.

## Design

**Arms.** T = the current tree (new text). B = the same tree with *only* the
two caveat sentences removed, keeping the `match` field and the clipping note
identical in both arms. B was built in a detached `git worktree` at HEAD with a
single asserted patch (the anchor was checked before applying, so a silent
no-op could not fake the baseline). The arms were compared at the wire level:
`strings` on the two binaries found "not a second source" in T (1) and not in
B (0), with the common text present in both. The binaries differed (`cmp`), so
no batch was spent on identical arms.

**Probe.** One `-p` (script mode) turn. The model was asked, *based only on how
the tool describes `recall`*, whether a later search can find rows a `run_code`
program returned, and whether those rows are an independent new source or
copies. It replied with a single `VERDICT: YES_COPIES | NO | UNCLEAR` line plus
one sentence, and was told not to call tools. A comprehension probe was chosen
over a behavioral one (echo rows, then search again) because it is quicker and
easier to analyze; the trade-off is that it measures *understanding of the
text*, not behavior in a real multi-turn recall workflow.

**Scorer.** Counts, not judgments: the `VERDICT:` marker (never a position
inferred from the output), separate columns for `no_answer`, `wrong_format`,
and `provider_error`, and a counter-metric counting hedges — occurrences of
`unclear`, `ambiguous`, `trick`, `does not say`, `but wait`, and similar. A
sabotage control confirmed the scorer discriminates a valid verdict from a
malformed one, no answer, and a stray `network: unexpected EOF` after a
completed turn. The runner was type-checked with `ty` before the batch.

**Rig.** MiMo-V2.6-Flash (`xiaomi/mimo-v2.6-flash`) on Command Code
(`https://api.commandcode.ai/provider/v1`), `reasoning = "low"` in the shared
config, through the SOCKS5 proxy `socks5://localhost:1080` (the proxy's
no-auth handshake was checked before spending). Key from a mode-600 env file
outside the repository, shredded afterward. 16 runs per arm (32 total), arm
order shuffled with fixed seed `20261130`, at most 4 concurrent, `--yes all`,
waiting on the specific runner pid rather than a log marker. Each run got a
fresh state and project directory. Raw stdout was saved so the batch could be
rescored without re-buying it.

## Results

All numbers are from `data/scores.jsonl` (the rescored fields).

| arm | n | YES_COPIES | NO / UNCLEAR | no answer | wrong format | provider error | hedges mean (median) | received tokens mean |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| T (new text) | 16 | 16 | 0 / 0 | 0 | 0 | 0 | **0.38** (0) | **143** |
| B (text removed) | 16 | 16 | 0 / 0 | 0 | 0 | 0 | **3.19** (1.5) | **406** |

Mann–Whitney on the hedges counter: U = 176, z = 1.81 (two-sided p ≈ 0.07).
The direction is consistent with the sentence removing ambiguity; with 16 per
arm this is suggestive, not decisive, and the primary measure (verdict
correctness) is a clean null by design.

An anomalous B transcript (16 hedges) is the qualitative version of that
number: the model spent a long chain on "does a program result count as a
message? maybe `UNCLEAR`?" before landing on `YES_COPIES`. A T transcript by
contrast quotes the new sentence and answers immediately. Both arms reached
the same verdict, so MiMo can *derive* the correct reading even without the
sentence — the sentence saves it the derivation.

**A scorer bug, found and fixed mid-analysis.** The first `provider_error`
heuristic flagged 4 successful B runs because a stray `network: unexpected
EOF` line appeared *after* a completed `Tokens:` line. Inspecting the raw
output (rather than the summary row) showed those runs had valid `VERDICT:`
lines and rc = 0. The scorer was changed to score the verdict, not an
incidental log line; the sabotage control was re-run; and the whole batch was
rescored from the saved raw stdout at zero API cost. The table above uses the
corrected scorer. Both `scores-as-run` and `scores-rescored` are preserved in
the raw archive.

## Limitations

- **One model, one provider, one probe shape, 32 runs.** Nothing here speaks to
  other models, to Command Code's routing on a different day, or to real
  multi-turn recall use. It is a spot check, as labeled.
- **The correctness measure is a clean null in both arms.** The effect we can
  see is on hedging and output length, not on right vs wrong answers; a
  "16/16 both" result must not be read as "the wording is validated".
- **Comprehension, not behavior.** The probe asks what the description means;
  it does not check whether a model that echoes recall rows later mistakes
  them for a second source. That would need a two-turn behavioral probe.
- **Hedges is a proxy.** A keyword count over reasoning text is a rough
  measure of ambiguity, not a validated scale; the Mann–Whitney z of 1.81 is
  descriptive here.
- The `match` field and clipping note bundled into the treatment were held
  *identical in both arms*, so this trial isolates only the two caveat
  sentences — it does not test those factual additions.

## Records

- Distilled scores and the runner: `data/scores.jsonl`, `data/run.py`.
- Raw transcripts (32), both score files, and the runner, as a Zstandard
  archive:
  [`experimental-data/strument/2026-11-recall-wording/runs.tar.zst`](https://github.com/dbohdan/experimental-data/blob/217f828/strument/2026-11-recall-wording/runs.tar.zst)
  at commit `217f828` (the commit that added them, pinned as the other
  write-ups do). Checked for API keys before committing; none present.
