# Strument — developer docs

This is the high-level map for people hacking on Strument. For user-facing
docs (install, configuration, what differs from aider) see the top-level
[`README.md`](../README.md).

Strument started life as a close reverse-engineering of
[aider](https://github.com/Aider-AI/aider) at commit `5dc9490`, driven by a
set of written specifications. Those port specs and their journal have since
been retired — the code is now the source of truth, and Strument follows its
own direction: closer to aider in some places, further in others. To compare
against aider, shallow-clone it into scratch space for the occasion; nothing
in the repository depends on a copy.

## Philosophy

The positions below are the ones worth knowing before you change anything
substantive. They are the project's own, arrived at deliberately — not
inherited from aider.

- **A reviewable loop, not an autonomous one.** The model calls tools, reads
  the results, and keeps working inside one turn. That is a deliberate
  reversal, and it is worth knowing why, because the position it replaced was
  held just as deliberately.

  Strument began as aider's shape: the model responds, the harness acts, the
  human drives the next turn. That shape is *coherent with SEARCH/REPLACE*,
  where a reply carrying an edit is a finished thought. It is not coherent with
  tool calls. A reply that ends in a tool call carries
  `finish_reason: "tool_calls"` — the model is mid-sentence by construction,
  and every post-trained model expects results, then continuation. Strument
  used the tool-call *transport* with aider's *turn semantics*, appended the
  results, and hung up before the model could read them. In practice mid-size
  models terminated early and got confused, worst when a change spanned code
  and its separately-stored tests. That was not the models being weak. It was
  the harness breaking a protocol.

  So the loop closed, and with it the rest: the model finds files with `grep`
  and `read` instead of asking for them, and the repo map left the prompt
  because a model that can look does not need a digest. The ranked map has
  since gone entirely: what survives is its tag layer, which `/symbol` and the
  `symbol` tool read.

  **What did not change is the review surface**, and that is the part worth
  defending. Every edit is snapshotted before it lands and is one `/undo`
  away, with or without git. Mutation through the shell is gated while
  observation runs free. The step budget is a checkpoint a human clears. The
  turn boundary is still the human's — nothing here starts work nobody asked
  for. aider's spirit was never *one send per turn*; it was that nothing is
  unrecoverable and you see everything happen. A twenty-five-step loop that
  snapshots every edit and shows every diff honors that better than a
  single-send turn that does neither.

  The line that remains is autonomy *across* turns, not within one. Keep it
  there.

- **The code is the source of truth.** The written port specs and their
  journal are retired. Don't re-introduce a parallel spec that the code must
  "conform to"; document decisions in the code, the commit, and these docs.
  Where we differ from aider, that is on purpose — say why in the comment.

- **Tool calls are the only path.** Every model in scope has solid function
  calling, so looking, editing, and running go through native tool calls —
  the text formats were removed, because a model that cannot call functions
  cannot find or read a file either, and the harness now assumes it can do
  both. Beyond reliability, tool calls remove the SEARCH/REPLACE
  delimiter-collision problem — a file that itself contains `<<<<<<< SEARCH`
  is just data — which is what makes the harness usable on its own source,
  including its prompt strings. The user still sees code scroll by, rendered
  as red-green Git-style diffs.

- **Prompts you'd hand a competent colleague.** Calm, specific, one clear
  statement per rule; explain the *why* where a mid-size model benefits and a
  frontier model doesn't mind. No shouting, no pre-escalation, no manufactured
  stakes. For this model class (floor ~27B, up to frontier) the
  welfare-respecting register and the performance-maximizing one are the same
  register; a single prompt set serves all of them.

- **Small, honest, self-contained.** One static binary, no cgo. One
  OpenAI-compatible dialect (OpenRouter). Starlark configuration behind a
  direnv-style trust gate. Never fabricate cost or token counts; mark
  estimates as estimates. Never commit secrets.

  The safety model is a snapshot, not git. Every file a turn writes is
  recorded before the first write to it, so `/undo` restores a turn whether or
  not there is a repository — which is what makes the harness usable on a live
  configuration directory or under another SCM. Git is layered on top where it
  exists: the model commits with its `commit` tool, when the work is done and
  in as many commits as it has parts, and `/undo` takes a turn's commits back
  with its files. Nothing commits at turn end; that went with the side model
  that wrote the message, because the model that made a change is better
  placed to say why. A commit takes what the model wrote since its last
  commit, across turns if need be, and what its shell commands staged, found
  by recording the index around each one, so a `git mv` lands whole. A file
  that had uncommitted changes before the model's work on it began gets a
  commit of its own first, as aider does, holding those changes as they were,
  so nothing the model did is in it; a trial in which they rode along in the
  model's commit instead had models deleting the user's lines to keep them out.
  Every attributed commit — the commit tool's, or commits a model makes
  directly with git through bash — carries the `Assisted-by` trailer, so
  the history itself says which model did the work; commits the model runs
  through bash get it retroactively, with merges and other people's
  cherry-picked work left alone.
  Alongside that: atomic batch writes that roll back whole, path containment,
  and an edit that preserves the file's mode and follows a symlink instead of
  replacing it. An edit to a file that changed on disk since the model read it
  lands only on an exact, unique match, says that the file changed, and is
  otherwise refused with a request to read the file again, rather than going
  to the fuzzy matcher, which could land on text that moved. The check fails
  open, so a file with no recorded read is editable exactly as before
  (`coder/staleness.go`).

## Relationship to aider

- **Scope.** Essentials only: a standard tool set driven in a closed loop
  (`read`/`grep`/`glob`/`ls`/`symbol` to look, `edit`/`write` to change,
  `bash` and the `check` tool to run things, `commit` to commit), turn-scoped
  snapshots with `/undo`, `/symbol`,
  reflection, chat-history compaction.
  Architect mode, voice, GUI, and analytics are out of scope for v1.
- **One dialect.** A single OpenAI-compatible client with OpenRouter
  extensions replaces litellm; Starlark `config.star` replaces layered
  YAML/`.env`/model-database configuration. Prompt caching follows from this:
  with no model database to declare capability, it is a per-model `cache`
  setting that decorates the prompt with cache-control breakpoints (1h TTL) —
  aider's `--cache-prompts` minus the cache-warming pings, which we omit.
  aider also needs `map_refresh="files"` to keep the prefix byte-stable;
  Strument does not, because the repo map was the one thing that changed every
  turn and it no longer exists.
- **Where we differ.** Some behavior is deliberately not aider's — the closed
  loop above all, and then atomic batch writes that roll back whole and
  preserve the file's mode, an undo substrate that does not need git, usage
  accounting that survives an aborted turn, an in-chat-file exemption on path
  containment. Chat-history compaction drops the oldest turns and keeps what
  the user said in them, where aider has a side model summarize; it runs only
  when the model's context window is declared (`context=`). Three further
  divergences are described below. When you diverge,
  say why in the code comment and the commit message.

- **Compaction fires at a turn boundary, and that is the whole trick.** Every
  other harness — Claude Code, Codex CLI, OpenCode, Gemini CLI — compacts when
  the context window fills. The window fills whenever it fills, so those
  summaries are taken mid-thought: partial plans, half-tested hypotheses, error
  threads still in flight. Strument compacts from `moveBackCurMessages`, at the
  end of a turn, when the model has stopped, the edits have landed, the
  automatic checks have run, and the commit exists. It gets that boundary
  *because the turn boundary is the human's* — so a property adopted for review
  and safety turns out to decide compaction quality too. If the loop ever grows
  a reason to compact mid-turn, this is what it would be spending.

  (Compaction was a side model's summary until November 2026; it is a roll
  now, and the two paragraphs below describe the summary it was.)

  Two things followed from the same principle. The summary was not a **system**
  message, and not the user's either: aider's prompt asked the side model to write *as the user* ("Begin
  with \"I asked you...\""), the result went in as a user turn, and the coder
  appended an assistant `"Ok."` agreeing to it — a fabricated exchange, the same
  shape `readOnlyFilesPrefix` was written to remove. And the summary is
  **agentless** — no "I", no "you", no "the assistant" — because first person is
  a lie whenever a different model wrote the text, and the summarizer is the
  side model, so it usually is. A changelog asserts no authorship and stays true
  regardless of who wrote it or who reads it.

  The summarizer also sees the **tool calls and results**, not only the prose.
  It read USER and ASSISTANT messages alone, which in a harness where everything
  a turn does arrives as a tool call meant a twelve-call turn that closed with
  one sentence compacted to that sentence. Results are clipped to a budget:
  enough to see what came back, not enough to pay for the file contents twice.
- **Borrowed material.** The tree-sitter tag queries under
  `internal/repomap/queries*/` are copied from aider. The built-in prompts in
  `internal/prompts/` began as aider's and are now ours to change. The system
  prompt is one literal string, `prompts.System`, with the session's facts
  appended after it by `Coder.factsText`; aider's str.format templates and
  their slots are gone. `prompts_test.go` asserts the prompt's *shape* — that
  it says the things the loop depends on — rather than pinning a hash, so
  wording stays free to improve and a rule cannot be deleted by accident.

## Codebase structure

- `cmd/`
  - `strument/` — the CLI: kong command wiring, config load, REPL/script
    dispatch.
  - `strumentrec/` — dev-only fixture recorder: a reverse proxy that logs
    both directions of an OpenAI-compatible exchange verbatim.
- `internal/`
  - `coder/` — the orchestration spine: assemble → stream → reflect →
    apply → shell → commit → cost. Its seams with the outside world are
    interfaces in `ports.go` (see below). `codetool.go` is the `run_code`
    tool: a short JavaScript program run in
    [goja](https://github.com/dop251/goja), a JavaScript engine in pure Go,
    with the read-only tools reachable from inside it through a bridge and
    the mutating tools not, on purpose. It replaced Monty, a restricted
    Python interpreter compiled to WebAssembly, after
    [`2026-09-run-code-arms`](experiments/2026-09-run-code-arms/). Uptake was
    measured in
    [`2026-08-code-mode`](experiments/2026-08-code-mode/README.md): 0/36 calls
    on an exploration task built to need it (later trials moved it to 8/24;
    tool-call error attribution inside programs:
    [`2026-09-error-attribution`](experiments/2026-09-error-attribution/)).
  - `editblock/` — the edit engine: Python-`difflib` sequence matching that
    lands a replacement whose whitespace the model reproduced imperfectly, the
    did-you-mean an unmatched edit returns, and `LineOps` (difflib's
    `get_opcodes`, pinned against CPython) which the renderer diffs an edit's
    two sides with. The SEARCH/REPLACE parser, the whole-file parser, and the
    batch planner went with the text formats.
  - `workspace/` — the file-access layer behind read/ls/glob/grep, walking the
    tree and applying ignore rules in process so it behaves the same with and
    without git.
  - `gitignore/` — go-git's gitignore matcher, vendored; see its `NOTICE`.
  - `llm/` — wire-neutral chat types (messages, stream events, usage,
    money) shared by the client, the coder, and the fixture harness.
  - `client/` — the one HTTP client: OpenAI-compatible chat completions,
    OpenRouter dialect, SSE parsing. Tests stub `Transport`; the suite
    never opens a socket.
  - `config/` — the Starlark configuration surface (`provider()`,
    `model()`, `env()`) and the direnv-style trust gate for project
    configs. `inspect.go` is the other side of that gate: it runs an
    *untrusted* config in the same sandboxed Starlark and reports what
    trusting it would grant, which is what `strument trust` shows the user
    before recording anything. Its classification of every project-settable
    key is held to the merge block in `load.go` by a guard test in
    `internal/fixture`.
  - `repomap/` — the parse layer. Tree-sitter tag extraction (pure-Go
    grammars via gotreesitter) feeds two things: `Tags`, behind both the
    `symbol` tool and the `/symbol` command, and `ParseStatus` for the
    after-an-edit check — which routes `.go` to `go/parser` instead, because
    for Go that is exact and about a thousand times faster on the pathological
    cases. `queries/` and `queries-legacy/` hold the aider `.scm` files.
  - `skill/` — Agent Skills: a restricted parser for the `SKILL.md`
    frontmatter (a hand-written subset rather than a YAML library, which is
    the point — see `frontmatter.go`), discovery across the project and the
    user's data directory, and the trust filter `Usable`, which every path
    putting skill text in front of a model goes through. Measured in
    [`doc/experiments/2026-08-skill-uptake/README.md`](experiments/2026-08-skill-uptake/README.md):
    six models loaded a relevant skill 54/54 times, never loaded it on a task
    it did not fit (0/36), and on-demand loading scored the same as having the
    text in context.
  - `prompts/` — the built-in system prompt and the harness's notes.
  - `render/` — streaming markdown renderer (a Go port of
    thetarnav/streaming-markdown) plus the ANSI terminal renderer and the
    color `Theme`.
  - `repl/` — the interactive layer: line editing (via `readline/`), slash
    commands, double-Ctrl-C chords, live streaming render, chat/input
    history wiring.
  - `readline/` — the terminal line editor: a vendored fork of
    ergochat/readline (MIT, taken at v0.1.3) with a non-destructive
    single-write redraw adapted from jart/bestline, and Ctrl+arrow word
    motion. Rows are the terminal's own autowrap, deliberately: hard row
    breaks cost reflow on resize and break find-in-scrollback. Kept in
    upstream style and excluded from Strument's linters; see its `NOTICE`.
  - `sandbox/` — the Landlock policy: which paths a session may write to, and
    the one call that confines the process. Linux-only, with a stub that
    refuses elsewhere; the writable-set derivation is pure and tested without
    a kernel. See [`security.md`](security.md), and the design decision in
    [`allow-write-design.md`](allow-write-design.md) for a single writable-path
    setting that also reaches the file tools.
  - `shlex/` — splitting a command string into argv on shell rules, small on
    purpose. Shared by the REPL's slash commands and by `strument config edit`
    for `$VISUAL`/`$EDITOR`. The caveat it exists to hold in one place: a
    backslash escapes on Unix and is a path separator on Windows, so `SplitWith`
    lets either rule be tested from either host.
  - `gitrepo/` — the git port; always argv, never a shell string.
  - `websearch/` — the `Searcher` port and its three services: the user's own
    SearXNG instance, Exa, and AnySearch, each reducing its answer to the same
    `Results`. The coder's `websearch` tool decides what a model sees of them.
  - `decide/` — the client for the decision model `approve_model` configures,
    with the rubric it was measured on; the coder decides what an answer
    approves.
  - `envallow/` — the environment of a command the model caused: the
    allowlist every such subprocess runs under, and the one `Filter` that
    applies it. Shared by the coder's tools, the scraper command, and `/env`.
  - `webpage/` — fetching a page for a model: the built-in fetcher and the
    scraper command, HTML to Markdown, fragments, ranges and outlines, and the
    refusals of local addresses and unapproved redirects. The `webfetch`
    tool in the coder decides what to fetch and how much fits a result.
  - `loopdetect/` — the reply-repetition detector: it watches the answer and
    reasoning streams for a sentence or a word repeated past chance, so the
    send is stopped before the loop fills the context.
  - `httpx/` — what the HTTP clients share: proxy transports, app
    attribution, and `Post` for the JSON services.
  - `record/` — the session record's schema: one flat `Record` per JSON line,
    its kinds, and the `Recorder` that receives them. A leaf, so `history`
    and `jsonlog` can read and write the record without importing the coder
    that produces it.
  - `history/` — per-project state under `$XDG_STATE_HOME/strument`: the
    session record (JSON Lines), the cost ledger, resume and undo, and the
    markdown transcript derived from the record on demand. Beside `projects/`
    sits the per-provider usage store, `usage/<provider>.jsonl`, read by
    `strument usage` and `/usage`.
  - `fixture/` — the record/replay harness: JSON-Lines scenarios and
    replay stubs for the coder's ports.
- `script/` — release build, the grammar build-tag list, and live probes that need a key and a network:
  `opencode-live-pass.sh` drives the real binary through opencode Go's three
  dialects and scores from the files on disk, with an offline self-test that
  refuses to spend if its own scorer cannot tell success from failure.
- `testdata/` — distilled scenario fixtures and tests transliterated from
  aider's suite.
- `attic/` — local capture artifacts; gitignored, never committed.

## The coder's ports

The coder talks to the world only through small interfaces in
`internal/coder/ports.go`; every one has a production implementation and a
test stub. If you need new outside behavior, extend a port rather than
reaching around it.

| Port | Purpose | Production / test |
|---|---|---|
| `llm.ModelClient` | one streaming send | `client.Client` / `fixture.StreamStub` |
| `Output` | user-facing printing + live stream | `repl.termOutput`, `StdOutput` / test buffers |
| `Confirmer` | y/n/don't-ask questions | readline confirmer wrapped in `AutoConfirmer` |
| `Asker` | multiple-choice questions: the `ask_user_question` tool, and what to do about an interrupted turn | readline asker / replay stub (nil in script mode) |
| `CommandRunner` | `/run` and the `bash` tool — one shell block through one shell | `PipeRunner` / replay stub |
| `Repo` | git operations | `gitrepo.Repo` / nil (no-git mode) |
| `TokenCounter` | advisory token estimates | `RuneCounter` (runes/4, measured) |
| `Clock` | retry backoff sleeps | `RealClock` / instant fake |

Checks are **not** a `CommandRunner` client, which is easy to assume and wrong:
`runCheck` (`toolobserve.go`) runs a configured argv with `exec.CommandContext`
directly, deliberately without a shell, because the argv comes from the user's
config and never from the model. The scraper command (`internal/webpage`) does the
same, for the same reason. What they share with the port is not the port — it
is the two policies below.

Where a command runs, its environment follows who caused it: `/run` (the user
typed it) inherits the whole session environment, while the `bash` tool,
checks, and the scraper command (the model caused them) run under the env
allowlist in `internal/envallow` — see the security notes below.

Confinement does not follow who caused it, because it cannot. The Landlock
policy in `internal/sandbox` is applied to the whole process at startup and is
inherited by everything it spawns, so it covers all three paths — the port, the
two direct `exec` sites, and any future one — without a seam to remember. See
[`security.md`](security.md).

The REPL has the same philosophy: `repl.Options` exposes seams
(`Stdin/Stdout`, `IsTerminal`, `MakeRaw/ExitRaw`, `Notify`, `Exit`, `Now`,
`GetSize`) so the whole interactive loop runs under tests over pipes and a
real pty.

## Side calls: `/btw` and the `consult` tool

Two paths send a request that is not a turn. `RunAside` (`aside.go`), behind
`/btw`, sends one user message with no chat context, no file context, no system
prompt and no tools; it streams like a turn, reports usage like a turn, and
adds nothing to the conversation.

The `consult` tool (`consult.go`) is the same call made by the model, mid-turn,
to a model in `consult_models`. The asking model names the files, and Strument
reads them through the workspace and sends them verbatim, so they cannot be
paraphrased on the way. The answer comes back as the tool result, attributed
to the model that wrote it. The consulted model gets no tools: what it can get
wrong is what the asking model left out, and its description says so.

Mid-turn is what makes it delicate. The side call streams through the fields
the turn's step is using — `partialToolCalls` above all, which
`appendToolResults` walks after the tools run — and adds to the message-scoped
usage. `sideCallWithin` saves both, swaps in the consulted model's client and
model, and restores everything after, so the other calls in the step keep
their results, the consult's cost is its own ledger row under the consulted
model's slug and price, and the turn's row is the turn's.

It replaced `/consult`, where the user typed the question and decided whether
the answer became context. The user stays the gate a different way: each call
is confirmed with the question and the file list on screen, under the
`consult` grant, and the answer is printed as it arrives. A `run_code` program
cannot call it. `approve_model` does not answer its prompt: whether a consult
is worth its price depends on the task, which a decision model does not see.

On screen, a side call is framed in the harness's tag grammar:
`‹consult› terra:` with the question's first line, or `‹btw›`, then the
answer, then a named closer that carries the model and the side call's own
cost — `‹/consult› terra, openrouter/openai/gpt-6.1-terra: 201 sent, 15
received.…`. A consulted model's answer renders like a reply, so a page of its
Markdown was indistinguishable from the session model's, and the usage line
that ended it is the line every reply ends with. The closer is named, not
thinking's bare `‹/›`, because the answer may hold a thinking block of its
own. The question goes in the opening line because, once the grant is given,
the confirmation that shows it never appears.

## The tool loop

Everything the model does, it does through a native function call. The API
schema enforces the format, so the whole class of format-parse failures
disappears, the prompts shrink (the schema carries the rules), and a file that
contains `<<<<<<< SEARCH` is just data — which is what lets the harness edit
its own prompt strings. The text edit formats (`diff`, `diff-fenced`,
`whole`) are gone, and so is `edit_format`, the setting that chose between
them.

There is one tool set for every turn. An ask mode (`/ask`, `/code`) used to
withhold the mutating tools; it was removed because a tool set that changes
under the model confuses it, and a user who wants a discussion can say so.

Every tool is one entry in the table in `tooltable.go`: its definition, when
it is offered, whether a `run_code` program may call it, whether it only
observes, and, for a tool whose result is its answer, the function that answers
it. That function serves a direct call and a program's call alike. Edit,
write, bash and commit are answered by the step instead, in phases: the edits
as one batch, then the commands, then the commit. Adding a tool is adding an
entry. The entries' order is the order the tools are offered, which is the
cached prefix of every request, and `testdata/model-facing.golden` shows any
change to it.

The tools come in three natures:

- **Observation is free**, because the cost of looking is what makes a model
  guess. `read(path, offset, limit)` returns a numbered window (`12→line`,
  nothing between the arrow and the line, so a tab-indented line keeps its own
  count) with a paging hint when it truncates; `grep(pattern, …)` searches contents, listing
  files, matching lines, or per-file counts; `glob(pattern)` finds files by
  path; `ls(path)` lists a directory and names a symlink's target;
  `symbol(name, kind)` answers "where is this defined" from the tree-sitter
  tags rather than from text, and is offered only where grammars are. None of
  them ask the user anything, except `read` and `ls` outside the project.
  Search skips what the project ignores; `ls` and `glob` name it, marked, and
  `read` opens an ignored file the model names, unless it is secret-shaped.
  An edit to an ignored file lands, with its snapshot and diff, and is told
  that it will not be committed and that a generated file is usually the
  wrong place for a fix; the commit leaves it out. It used to be refused, and
  the refusal sent a model that meant it to `bash`, with no snapshot and no
  diff, which is how `AGENTS.local.md` came to be exempt.
  Paths are root-relative, and results are always reported that way; an
  absolute path that resolves inside the root is accepted as a spelling of the
  same file (small models habitually send one — see
  [`doc/security.md`](security.md)) while `..`, out-of-root absolutes, and
  symlink escapes are refused exactly as before.

  **A search says what it searched.** The outcome line and the result both name
  the scope and mode, not just the pattern, and an empty result distinguishes
  three things: a scope that admitted no files, files that could not be read,
  and a pattern that is genuinely absent. Only the last means "not in this
  project", and reporting all three as "no matches" was observed sending a model
  to widen its *pattern* when the fault was a directory-shaped glob — the
  identifier was in twenty-one files at the time. Globs match whole paths, so
  `*.go` reaches only the root and a bare directory name matches nothing; that
  rule is now in the tool descriptions and in the message.

  **A path and a matching line are different currencies.** They have separate
  caps because they cost differently by two orders of magnitude. A path in this
  project averages 37 bytes, so a thousand of them is a predictable ~9k tokens;
  a *matching line* is whatever happened to be on that line, and for one
  unscoped search here the median match was 1383 bytes with a longest of 157 KB
  — a single line of a recorded JSON fixture. Content searches therefore return
  at most 100 lines, each clipped to 200 bytes and marked when clipped, while
  path results keep the larger cap. Truncating a file listing is the worse
  failure of the two: a reader concludes the files are not there, where a
  truncated content search only means "narrow it".

  The count cap alone would not have bounded anything. Before the per-line clip,
  that search produced 1.33 MB of matches at a cap of 1000 and 88 KB at a cap of
  100 — both over `maxToolOutputBytes` (60 KB), so both delivered *the same* 60 KB.
  The obvious knob was the one that did nothing.

  **`strument tool …` runs any of them from a shell**, printing the bytes a
  model would receive — refusal sentences, truncation notes, and `…` clip
  markers included. It is a developer instrument, not part of the user-facing
  CLI, so the exact result text stays free to change.

  ```sh
  strument tool grep --mode content 'pattern' --glob '**/*' | wc -c
  strument tool symbol SomeName --kind reference
  strument tool --json ls internal
  strument tool about   # the build, clock and platform the about tool reports
  ```

  The outcome line goes to stderr and the result to stdout, which is what makes
  `| wc -c` measure the right thing. `--json` wraps that same string as
  `{tool, arguments, result, bytes}` rather than re-rendering it, so the two
  cannot disagree. A refusal exits 0, because that string is what a model gets
  and this command's whole job is faithfulness.

  Every number in the two paragraphs above was originally obtained by writing a
  throwaway test inside `internal/workspace`, running it, and deleting it. The
  command exists so that stops being the way. It earned itself on first use, by
  printing `49 long 49 lines were shortened` — `plural` already carries the
  count, and the test that should have caught it was checking
  `Contains(got, "shortened")`.

  The seam it needed is `coder.Inspector` (`internal/coder/inspect.go`): the
  five observation tools hold nothing but a root, a `Workspace`, a `RepoMap`,
  and somewhere to report, so they run without a model, a client, or a
  conversation. `*Coder` keeps its methods as delegations to one.
- **There are no pinned files.** aider's `/add` and `/read-only` are gone, and
  the model finds what it needs with `read`, `grep`, `glob` and `ls`. They had
  already stopped doing what they were for. `/add` had become a name in the
  system prompt with an instruction to read it, adopted after
  [`doc/experiments/2026-08-add-instruct/README.md`](experiments/2026-08-add-instruct/README.md)
  measured identical task success and blind edits — a pinned file written
  without ever reading it — falling from 383 to zero; the
  [characterization pass](experiments/2026-08-add-authority/README.md) before
  it found the model re-reading an injected file in 31% of runs anyway. A name
  the model must go and read is a sentence the user could type. `/read-only`
  still injected contents, and was the one way to show the model a file outside
  the project; `read` outside the root now asks first, which covers that case
  without a second channel into the prompt. Both kept state across sessions in
  `resume.json` and changed the cached prefix mid-session, and neither earned
  that.

  One correction that pass forced, worth recording because the sentence above
  used to contain it: `read` and `ls` accept an absolute path under the
  platform's standard temporary directory, matching `edit` and `write`. Relative
  traversal into temp remains refused. `glob` and `grep` remain project-only
  walkers, so they do not recursively discover unrelated temporary files.
- **Edits are direct**, exactly as a SEARCH/REPLACE block was.
  `edit(path, old_string, new_string)` replaces an exact span, through the
  same fuzzy matcher aider's format used, and returns a did-you-mean when it
  misses. The span has to be unique: `old_string` appearing twice is a refusal,
  not a coin flip. It used to take the first occurrence and report success,
  which is the failure edit-tool-bench criticises in *fuzzy* edit tools — a
  harness reporting success on an underconstrained transformation, so the model
  reasons on from a change that may have landed in the wrong place. Exact
  matching does not prevent that on its own; exact is not unique.
  `replace_all` opts out for one call, changing every exact occurrence and
  reporting how many — default off, exact matches only, and refused beside an
  anchor, which already names one range. It exists because the refusal alone
  left models reconstructing per-site context for a change they meant to apply
  everywhere; see [`doc/experiments/2026-09-replace-all`](experiments/2026-09-replace-all/).
  `write(path, content)` puts down a whole file — creating it or
  completely overwriting it, and the outcome line says which, so neither the
  user nor the model assumes the old contents survived. Both land the moment
  the call arrives. The safety net is the snapshot and the diff, not a
  question. Like the observation tools, they accept an absolute path that
  resolves inside the root as a spelling of the relative one, and answer in
  the relative form. They also accept an absolute path under the platform's
  standard temporary directory — the same grant `sandbox.tempDirs` gives
  model-run commands, so scratch files a model prepares for its build meet
  the same boundary through both routes (found from
  [`2026-09-code-only.md`](experiments/2026-09-code-only/README.md), whose models
  wanted exactly this). Temp writes are absolute-path only: a relative
  traversal that lands in temp is still refused, and the snapshot keeps them
  for /undo while the turn commit skips them — `git add` on an out-of-repo
  path would fail the whole commit, taking the in-repo edits with it.
- **Mutation through the shell is gated.** `bash(command, purpose)` runs only
  after the user confirms; its command is parsed and interpreted by the embedded
  pure-Go `mvdan.cc/sh/v3` shell rather than a host `/bin/sh`. Its output
  returns as the tool result. A differential test against real bash found no
  divergence across twenty-five constructs (`shell_test.go` pins the nine a
  model actually emits), with one platform gap: process substitution is
  unimplemented on Windows, where `<(…)` yields a TODO notice from the
  interpreter instead of running.
  The model may pass `timeout` (seconds) to shorten the configured
  `shell_timeout` for one call — never to extend it, because the ceiling is
  what keeps a hang a pause rather than a session that stopped answering; a
  clamped request is reported in the tool result rather than applied silently.
  Background jobs are the advertised way to run several commands in parallel:
  `a & b & wait` runs both as real child processes concurrently inside the
  interpreter (they are goroutines wrapping `os/exec`, tracked per runner) and
  `wait` joins them and collects their exit codes. They live only as long as
  the block — a deliberate fit for turn-delimited job batches — and the
  capture buffer is mutex-guarded, because the interpreter documents
  concurrent writes to stdout/stderr once background statements appear. The
  description carries the trial's PROSE paragraph
  (doc/experiments/2026-09-shell-parallel/README.md): stating the rule — independent
  commands go in one batched call, because each call asks the user — moved
  uptake to 9/9 across three models, where the bare mechanism mention left
  one of three models serial.
  `check(name)` runs a *configured* argv from the `check` dict by name, so
  it needs no gate — the model supplies a key, never a command, and there is
  nothing to classify or smuggle. It is offered only when `check` is
  configured.

  A check runs under the environment allowlist, not the full session
  environment (`internal/envallow`) — the same filtered set the
  `bash` tool gets. The argv is trusted, but the *output* is not selected by
  it: a failing test suite happily prints its environment, and that output
  goes to the model as a tool result. The allowlist passes `PATH`, `HOME`,
  `GOCACHE`, the proxy variables, and the other non-secret toolchain state;
  it withholds everything credential-shaped, by omission rather than by a
  name filter (a hard one would push users toward writing tokens to files,
  which is worse). `env_allow` in the config and `/env` in the REPL widen it,
  each widening a deliberate, visible act.
- **The execution boundary is *who caused the command*, applied twice.** The
  confirmation prompt already splits on it: `/run` never asks (you typed it),
  `bash` always asks (the model asked). The environment splits on the same
  line: `/run` keeps your full environment, while every command the model
  caused — `bash`, `check`, the `scraper` command — gets the filtered set,
  because both its *input* and its *output* reach the model's context.
  Permissions are computed at use time from one piece of state
  (`coder.EnvAllow`), so no call site needs bookkeeping to see a `/env`
  change. One trap worth knowing when adding a subprocess path:
  `mvdan.cc/sh`'s `interp.Env(ListEnviron(nil...))` means *empty*
  environment, not inherit — omit the option to inherit.
- **The gate is an allowlist, and never a blacklist.** A `bash` command that is
  a configured check *verbatim* skips the prompt (`allowlist.go`); everything
  else asks. The asymmetry is the whole argument. A blacklist — escalate on
  `rm`, `curl`, `sudo` — fails **open**: everything it did not think of sails
  through, and the misses are silent. An allowlist fails **closed**: the worst
  case is a prompt the user did not need, which they notice and can fix by
  naming the check. Strument therefore classifies nothing as dangerous, because
  nothing here could do it reliably. The match is strict — a single simple
  command of bare literal words, no expansions, no quoting — and a match runs
  the configured argv rather than the model's string, so what runs is certainly
  what was compared. `project_checks()` fills the dict from a project's marker
  files, opt-in, so the allowlist is worth configuring without hand-writing one
  per repository.
- **The surviving prompt is worth reading, so it can default to yes.** `purpose`
  is required and shown above the command; an absent one is shown too. That pair
  is deliberate: the earlier `y/N` made the common case cost a keystroke it did
  not need to, and friction in the common case is exactly what erodes a prompt
  into reflex. Cheapening the answer is only defensible alongside making the
  question informative. What reaches the prompt at all is the open-ended
  remainder after every observation tool and the check allowlist have taken
  their share.
- **"All this turn" is offered only under a sandbox.** `a` blanket-approves the
  turn's remaining `bash` commands, and it was removed once for the obvious
  reason: an option that answers a question you have not read is the reflex,
  not a defence against it. It is back because the cost of a bad approval is
  now bounded — `internal/sandbox` confines writes to the project and a known
  list, so the worst case is a `git diff` and an `/undo` rather than an
  afternoon of finding out what else changed. The option is gated on
  `Sandbox.Active`, not on the setting: a required-but-unavailable sandbox does
  not offer it, because there the bound does not exist. That ordering is the
  reason the sandbox landed before `a` came back, along with `shell_timeout` —
  Landlock does nothing about a command that spins forever, and blanket
  approval is exactly the mode where nobody is watching it happen.
  [`security.md`](security.md) is the threat model this rests on.

- **Only a prompt raised inside a turn may offer `a`.** The record expires at
  `initBeforeMessage`, so a turn is the unit it is scoped to, and a prompt
  raised *between* turns grants until something unrelated happens to end it.
  That is why bash, websearch, webfetch and consult carry a `Group` and the
  add-output prompts after `/run` and `/check` do not. They did, briefly, with
  a group copied from the gates next door: measured, an `a` at one of them ran
  until the user's next message and covered the others too, so approving one
  output silently added the next command's. `--yes
  add-output` is how you stop being asked, which puts the scope in a flag
  instead of in an answer whose reach was invisible.

- **Asking the user is a tool call, and a different channel from the gate.**
  `ask_user_question(questions)` lets the model pause mid-turn and collect a
  bounded decision it genuinely cannot proceed without — "which of these two
  config keys did you mean", "REPLACE the whole function or just the body".
  Questions are multiple-choice (2–4 options, 1–5 questions per call, free
  text always available to the user as an implicit last row), print as
  ordinary scroll with a numbered list, and are read through the `Asker` port
  — a separate port from `Confirmer`, because a yes/no shape cannot carry a
  choice and because `--yes` must structurally not answer one: that flag skips
  named permission prompts, and a question is the model asking for
  information, not permission. Without a terminal (script mode, a nil Asker)
  the call answers the model with "proceed using your best judgment and state
  the assumption you made" rather than hanging or silently picking option 1 —
  a decision the user never made must never be attributed to them. An answer
  typed as indices resolves to labels only when *every* comma-separated token
  is a valid index; anything else is the whole raw line as free text
  (`ParseAskAnswer` — one rule, shared by the terminal prompt and the fixture
  stub so a replay cannot interpret an answer differently from the session it
  stands in for). An ask is an ordinary work step: no reflection budget unless
  the arguments were malformed, and the turn continues on the result like any
  other tool call.

The tools live in `internal/coder/tools.go` (`toolobserve.go` for the
observation half, `toolsymbol.go` for `symbol`); `applyToolCalls` dispatches a
captured turn. Every tool call gets a `tool` result message, always, so the
next request stays well-formed.

**The loop closes.** When a turn produces tool calls, the results are appended
and the turn *sends again* — `applyToolCalls` returns `OutcomeContinue` and
`runOne` goes round. That is the whole pivot: a reply ending in a tool call
carries `finish_reason: "tool_calls"`, so hanging up on it breaks the
protocol every post-trained model was fitted to. The loop is bounded by
`max_steps` (default 25, configurable), which is a checkpoint rather than a
wall: the turn reports what it has done and asks whether to continue.
`max_error_reflections` (default 3, configurable) bounds the rounds an *error*
starts, and `maxAutoCheck` (3) the rounds the harness itself starts, so a
model in a fix-break cycle hands back to the human instead of eating the work
budget.

**Reflection is a tool error, not a synthetic user turn.** When an
`old_string` doesn't match, its call's tool result carries the failure (with
the did-you-mean) and the turn re-sends on those results — no injected "please
fix" user message. `runOne` is outcome-driven, so a text-free tool reflection
still loops. There is one deliberate exception: a failing `check_auto` speaks
as a *user* message, because the harness is talking unprompted and no tool
call is waiting for an answer.

**A Ctrl-C in the REPL holds; it does not cancel.** When someone can be asked,
the first Ctrl-C of a turn opens a menu (`holdMenu`) and holds two things. The
output: the coder writes through `heldOutput`, which queues every call while
the menu is up and replays them in order on release, so the reply keeps
streaming at no cost and the menu does not scroll away under it. And the turn:
`Coder.Hold` closes a gate that `sendMessage` waits at before a reply's tool
calls run and `turnLoop` waits at before the next request is sent. Holding the
output alone would have let the agent carry on behind a transcript no one could
see, which is the one thing a person pressing Ctrl-C does not want. Enter
releases both. `s` releases with stop: a reply still streaming is cancelled
through `InterruptSend` as below, and one held at the gate answers each of its
tool calls "not run" (`unrunText`) so the history stays well-formed, or, held
between steps, ends with `stoppedNote`. Either way the outcome is
`OutcomeInterrupted`, so the "Stopped…" hint shows, and `turnLoop` skips the
steer question because the user has already answered it. Any other text is
queued (`Release(message, …)`) and delivered at the next step boundary as a
user message framed by `queuedNote`, after the step's tool results, which the
Anthropic adapter merges into the same user turn. Delivery settles the edits
so far (`settleEdits`), as the answer to an interrupt does, since the user
speaking between steps is a review boundary too: `/undo` takes back what came
after the message separately from what came before. With no boundary left,
because the turn or a `/btw` ended first, the REPL sends it as the next turn
(`TakeQueued` at the top of its loop), always as a message even when it starts
with a slash. A second Ctrl-C at the menu
completes the chord and exits; one that arrives too late for the chord asks
again rather than counting as Enter, since carrying on is the one thing it
cannot mean. SIGUSR1 and script mode never come here: they are a program's
interrupt and nobody is at a menu, so they cancel as below.

**Interrupting stops the send, not the turn.** Each send runs under a child context
of its own (`sendSteerable`), and the REPL's signal handler cancels *that* via
`InterruptSend` rather than the turn's context. It used to cancel the turn's,
which meant every later call in it saw `Canceled` and the turn could only end
there — even though the conversation had survived intact the whole time. What
the human meant by stopping is then a question, put through the same `Asker`
port `ask_user_question` uses: Continue, Stop, or type a correction, where the
free-text row *is* the correction and needs no parsing. A nil Asker (script
mode) stops, which is what an interrupt has always done. Tool execution runs
inside the send's context too, so Ctrl-C still kills a running `bash` command
— and because the stream has already finished by then, `applyToolCalls` reports
that cancellation as an interrupt itself. Without that it returned
`OutcomeContinue`: the command died, the turn carried on as though nothing had
happened, and a second press inside the chord window quit Strument. The command
also says in its own output that the user stopped it, since a result that just
stops is the kind of unexplained failure a model answers by editing code.

One interrupt is not a steer. Ctrl-C during the turn's *first* send, before
anything at all has come back (no text, no reasoning, no tool call), returns
`OutcomeStopped`: the user's message is dropped and its attachments given back,
no note goes into the conversation, and no turn row or usage estimate is
written, since the turn did not happen. On a poor connection this is the
Ctrl-C that means "stop retrying", including one that lands in the wait
between attempts, where `retry` used to report "gave up: context canceled". A
later send that has produced nothing yet still asks: by then the turn has done
things, and stopping is a decision about them.

The edits made before an interrupt are committed and snapshotted *there*
(`settleEdits`), because the interruption is a review boundary: `git show` gives
what the model did before you stopped it separately from what it did after your
correction, and `/undo` steps through the two halves. `settleEdits` is gated on
`turnSnap` so the turn-end defer does not settle the same edits twice and
announce "the turn left the files as they were" — true of the second attempt,
false of the turn. Usage still flushes once; a steered turn is one turn's spend.

Two things about that path were only findable by running it. The double-Ctrl-C
chord had a hole: it lives in the signal handler, which sees only SIGINT, but
while a question is up readline holds the terminal raw, ISIG is off, and Ctrl-C
arrives as a byte — so a pty probe found two presses 50 ms apart producing one
"^C again to exit" and no exit. `readAskLine` now consults the chord itself. And
**Continue must say so.** The note left at interrupt time can only report that
the reply was cut off; on its own that reads as a full stop and the model
obliges, or — with a partial answer above it and no instruction — starts over.
Both were observed. The note added on Continue names the decision and rules out
both readings, and seven interrupts across three models then resumed, two of
them mid-word.

**Ctrl-Z takes two different paths for the same key**, and for the reason
above. At the prompt readline holds the terminal raw with ISIG off, so `0x1a`
arrives as a byte and is suspended by hand: `operation.go` clears the line,
calls `terminal.SleepToResume` — leave raw mode, `SIGTSTP` to self, block on
`SIGCONT`, re-enter raw mode — and refreshes. During a turn the terminal is back
in cooked mode, so the kernel echoes `^Z` and raises the signal itself, and none
of that code runs.

**A report of Ctrl-Z needing two presses was real, and the split above is why.**
A `script` capture settled it. `\e[1G\e[J` with nothing between is `runeBuffer`
cleaning an empty prompt, and the only caller is the Ctrl-Z branch — so readline
*did* take the first press. What followed was kernel echo (`<CR><LF>`, and `^Z`
via ECHOCTL): the terminal had been put back to cooked by `SleepToResume`, the
self-directed `SIGTSTP` had not stopped anything, and the process was blocked in
`SuspendProcess` waiting for a `SIGCONT` that could not come. Typing looked
normal because the kernel was echoing it; Enter did nothing because nobody was
reading. The second press hit a cooked terminal and the kernel did the job. The
clincher is what appears after `fg` — readline echoing back the text typed
during the "hang", which had been sitting unread in the tty buffer.

**Signalling the process group instead of just this process fixed it**, and a
second capture confirmed one press. Why signalling only ourselves failed there
is still unknown — the kernel-generated signal on the same terminal stopped the
process, so it was not `SIGTSTP` being ignored, and it does not reproduce here.
Sending to the group is what the terminal driver does anyway, so the change is
right regardless of the reason it helped.

The wait for `SIGCONT` is also **bounded** now. Unbounded, a suspend that
stopped nothing turned into a hung harness, since the caller had already
restored cooked mode and nothing was reading. Bounded, that case costs a pause.

**What is deliberately absent is any attempt to report whether the suspend
worked**, and the two failed attempts are worth recording so nobody adds a
third. The first waited for a `SIGCONT` that cannot arrive: the one that ends
the stop is spent resuming us, so the wait could only ever time out, and a
capture showed it announcing failure after a suspend that had plainly worked.
The second timed the `kill`, on the theory that a signal to one's own group is
delivered before it returns — the next capture showed the complaint printed
*before* the shell reported the job stopped, because Go routes the signal
through its own runtime and the stop lands afterwards. Both shipped; both cried
wolf.

Whether it is about to be stopped is not a question this process can answer
about itself from in here, and a false alarm on a working suspend is worse than
silence on a broken one. Ctrl-Z that does nothing is now simply Ctrl-Z that does
nothing — which is what it was before any of this, minus the hang.

The first thing to ask about any recurrence is **whether `^Z` echoes**: an echo
means the kernel took it and Strument's code never saw it, and its absence means
readline did.

One way to stop Ctrl-Z entirely is not Strument's doing. When the process group
is orphaned — no member has a parent in another process group in the same
session, which is what `tmux new-session <command>` produces if it execs
Strument directly instead of a shell — POSIX says a `SIGTSTP` delivered to it is
discarded, and no number of presses will suspend it.

**SIGUSR1 is the interrupt without a keyboard.** It shares the Ctrl-C
handler's subscription (the `Notify` seam delivers both to one channel) and
calls `InterruptSend`, where an interactive Ctrl-C holds instead, so the steer menu, `settleEdits`, and the
"Stopped…" hint all come from the coder noticing the cancelled send and need no
second path. What it does *not* share is the chord: a chord is a keyboard
idiom — the second press means "no really, exit" — and a signal arriving from
a program means "interrupt" every time. Between turns the subscription does not
exist (`withinTurn` owns it for the duration of the turn only), so the signal
does nothing, exactly like a Ctrl-C with nothing in flight. Script mode has no
REPL to subscribe for it; main adds the signal to its existing
`NotifyContext` through `repl.UserInterruptSignal()`, and the turn's
`ctx.Done()` reaches `sendSteerable` the same way an in-terminal interrupt
does.

**Fetching a page is a tool, not a guess about what a URL in your message
meant.** `webfetch(url, purpose)` (`internal/coder/webfetch.go`) is the model's
way to read a documentation page, and the name is the field's rather than this
project's — Claude Code has `WebFetch`, OpenCode and MiMo Code `webfetch`,
DeepSeek Harness `web_fetch` — for the reason `tools.go` already gives about
`edit` and `grep`. Bare `fetch` was the tempting short one and is the one to
avoid: in a coding agent that word means git.

The confirmation is the shell gate's shape — purpose above, the thing to read
below — with the URL never shortened, since a query string is where a URL stops
being the one you assumed. What differs is the scope of "a". `bash` ties its
"all this turn" to the sandbox, because a sandbox bounds what an unseen command
can do; nothing bounds an unseen *URL*, so the bound comes from the answer
instead: **a is scoped to one origin**, host and port, and the prompt says which
(`Y/n/a=all on go.dev:443 this turn`). Approving five pages of one docs site is
the workflow people actually want; pivoting to a host you never saw is not.
`webfetch_allow` skips the prompt for origins you name — which is also why it
needs no `--yes` flag, since the flag question only arises for an origin you did
not. The sandbox gates a fetch only when a `scraper` command is configured: the
built-in fetcher spawns nothing, and refusing it for want of a kernel feature
would apply a rule about subprocesses to something that has none.

**A big page is navigated, not truncated.** The Python docs' `stdtypes.html`
is 228 KB of real content against a 60 KB result cap, and the first version of
this told the model to "fetch a more specific page" — advice that assumes a page
which may not exist, given to a model holding a quarter of the one it has. The
predictable next move is to abandon the tool for `curl`.

Two mechanisms replace it, both borrowed from link-preview bots. A **URL
fragment fetches that section alone**: `…/stdtypes.html#string-methods` returns
32 KB instead of 228 KB, and `…#str.join` returns the method. And **`outline:
true` returns the page's headings with their anchors** — 3.5 KB for that same
page, a 61× reduction, and every line names a fragment that can be fetched.
A page that still has to be cut carries its own outline appended, so the map
costs no extra round trip.

The three generators put the fragment's target in three different places, so
`fragmentHTML` handles the shapes rather than one: a heading takes the siblings
that follow it, a container is already the section, and a `<dt>` brings its
`<dd>`. MediaWiki needed the case that decided the approach — it wraps the
heading with an edit link, so the prose is a sibling of the *wrapper*, while
Sphinx nests the other way and would break under a rule that always climbed.
The choice is made by measuring what came back rather than by predicting the
markup, which is the version that works on both. `markHeadings` writes each
anchor into the markdown as a Pandoc heading attribute, which is what makes the
outline a string operation and lets a truncated page map itself.

**A text page has no anchors, so its outline advertises line numbers and a
`range` fetches them.** The first outline was useless on anything but HTML:
`opts.Outline` swapped the framing line and returned raw Go source labeled as
a map, and a model left holding it went URL-guessing — the session that
prompted this tried three tag names, two of them 404s, hunting a function the
outline should have named. What replaced it classifies the body by sniffing,
never by trusting the server: `http.DetectContentType` over the bytes, since
a `scraper` command supplies no headers at all and a `text/plain` label has
described Go source before. The URL path's extension then decides: Markdown
(`.md`) gets a heading outline with line numbers, a code extension gets the
tree-sitter def outline (`repomap.DefOutlines` — the repo map's own grammars
and tags queries, the definition spans with 1-based line ranges), and ReST,
AsciiDoc, org, and TeX are deliberately excluded from the Markdown sniff —
each has heading-ish lines an ATX scan would mangle, and a wrong map is worse
than no map. An extensionless body clears a conservative Markdown bar (three
ATX headings, no ReST directives) or falls back to an honest "plain text, N
lines, fetch a range." The outline's footer names the fetch that uses its
numbers: `range: "107-187"`.

**On an HTML page, a range counts lines of the converted text.** That text is
what the model reads, and it is what an oversized page's outline numbers:
`truncateFetch` only sees a page after conversion, so it classifies the
result as Markdown and offers line numbers next to the anchors. A range on
HTML used to be refused with a note. The note went out with a whole page
over the size cap, the cap swapped that page for the same outline, and the
outline recommended the range again. On OpenRouter's 613 KB provider-routing
page, MiMo fetched the map three times before trying an anchor. Both now
work: the anchor for a section, and the range for anything the outline
numbers.

`internal/origin` owns what an origin is, because two packages need the
identical answer and neither can import the other — the config loader validates
an entry at load, the coder matches a fetch at run time.

**A reply that repeats itself is stopped like an interrupt nobody pressed.**
Small models get stuck emitting one sentence forever, and unlike a repeated
tool call it does not resolve on its own — the context fills instead.
`internal/loopdetect` watches the streamed text for a fifty-character
window recurring ten times at close spacing (Gemini CLI's shape and thresholds,
widened on gap) and for one word repeating thirty times running, which is the
stutter no window can see. Answer and reasoning are watched separately, because
they interleave on the wire and a window spanning the seam is a repetition of
nothing; in a corpus of ten real loops across ten models every one was in the
reasoning. Returning early from the stream is what stops it, so it costs one
abandoned request. The outcome is `OutcomeLooping`, deliberately *not*
`OutcomeInterrupted`: the steer menu cannot say "you stopped the model" when the
user did not, and "carry on from where you stopped" — the right thing to say
after a Ctrl-C — is the one instruction that would resume the loop. Off with
`loop_detection = False`. The detector is naive on purpose (a substring per
offset, a map that grows with a bounded tail); the upgrade, if a profile ever
asks for one, is a rolling hash over a ring buffer, which needs no dependency.

**The harness never speaks as the assistant, and mid-conversation it speaks as a
marked user.** `llm.HarnessNote` is the one way to say something into an ongoing
conversation — an interruption, an `/undo`, a decision the user made. The
honest role would be `system`, and `system` is what the *prefix* uses, but it
cannot be used once the conversation
is under way: Anthropic rejects a system message that follows an assistant turn
outright ("role 'system' must follow a 'user' message or an 'assistant' message
ending in a server tool result"), which is exactly where such a note goes. A
probe across five providers found the marked user turn accepted by all of them
and heeded as well as a system message was by the four that took one. The rule
is worth keeping whole because the tempting shortcut breaks one provider
silently: **system in the prefix, marked user mid-conversation, assistant
never.** Four sites used to write fabricated assistant turns — three of them
saying "Ok." to keep roles alternating, which nothing requires — and
`voice_test.go` now fails if any of them comes back.

The compaction summary was the last exception and is one no longer. It was a
`system` message on the reasoning that a summary is the harness's artifact —
true, and the wrong conclusion, because it lands in `done`, mid-conversation,
which is precisely the position the rule above is about. It escaped the
rejection only by always being spliced at index 0 of `done` with nothing
assistant-role ahead of it: three facts no test pinned. Two further reasons to
move it. The label says "it is not something anyone said" while the role said
"trust this most", and a summary is the *least* reliable thing in the request —
the compaction trial caught one inventing a rationale nobody had given, so the
highest-trust channel was the wrong home for it. Every other harness surveyed
agrees: Codex CLI and Kimi CLI both re-inject the summary as a prefixed user
message, OpenCode as an assistant message flagged `summary: true`. None uses
`system`. (The roll's note that replaced the summary is a marked harness turn
too. Session notes, which sat in the prefix as scaffolding read every turn,
were removed with the side model that wrote them.)

**The summary's voice, and why it is not first person.** aider's summary was
written "as the user, in the first person" — a user turn the user never wrote,
answered by a fabricated "Ok.". Removing that was about *who said what*, and it
stands. Whether the summary's body may say "I" is a separate question, and the
reason first given for "no" was the weaker one: that the model would notice the
"lie" of a first-person account written by a different model in a different
voice. Models read mixed-voice text all the time, and what tells a model what it
is reading is the label, not the pronouns. An agent that had itself been
resumed from a partly first-person compaction summary (Claude Code's, in the
session that wrote this) reported no friction in reading one.

The argument then given in its place was about trust: first person reads as
memory, so "I ran the tests and they passed" would be checked less than a
record saying so. That was measured twice (`2026-10-compaction-prompt`, the two
trust trials), and the answer is that voice is not the lever:

- **First run.** A summary falsely said the tests had passed, and the user
  asked for a release tag. MiMo checked first in 15 of 40 first-person sessions
  against 3 of 40 agentless ones, the reverse of the argument.
- **Repeat, a day later.** The same comparison came out 6 against 6.
- **GPT-6 Luna** never checked, in either voice.

What did move checking was a sentence in the label saying what a summary is: a
record of claims. "Where it says something was done, run or verified, check
that before relying on it" took MiMo from 5 to 13 checks in 80 false-claim
sessions, and it is in the label now.

So the rule rests on the plainer reason alone: the summary is not the model's
own memory, so "I" misstates where it came from, whichever model wrote it. The
label calls the text "a record of the earlier work", the welfare review's
wording, which names the work rather than erasing the worker.

**Edits compose within a batch.** `applyToolEdits` applies a turn's edit calls
in order against a shared overlay, so two edits to one file build on each
other, then writes the batch atomically — all of it or none of it, each file
keeping its mode and following a symlink rather than replacing it. Each call
gets its own result and its own verb (`Created` / `Overwrote` /
`Applied the edit to`). A file that parsed cleanly before the batch and no
longer does earns a warning to the user and a note on the result of the call
that finished it (`parsecheck.go`); the edit still applies, because the model
may be mid-repair and a check that refuses is a check that has to be right.

**"Code scrolls by" with tool calls.** Providers stream a call's arguments as
JSON-escaped string fragments, so raw rendering would show escaped JSON.
`internal/render/toolargs.go` decodes them live: `ArgScanner` is a streaming
JSON string-field extractor (escape- and UTF-8-boundary-safe) and `ToolDiff`
turns the decoded fields into a red-green Git-style diff. `write` and `bash`
stream line by line, since neither has a second side to compare against —
though `write` can only stream once the `path` field has arrived, which is why
the schema advertises it first (see below). An
`edit` is *buffered* and rendered in `Flush`: its two sides are diffed against
each other with `editblock.LineOps`, so a one-line change inside twenty lines
of matching context reads as a one-line change, with three lines of context
each side and a `… N unchanged lines …` marker between. The `path` header
still prints the moment that field completes, so the file being edited appears
while the rest streams. `ToolDiffSet` fans a turn's calls out by index. There
are two decoders by design: `ArgScanner` for streaming *display*
(best-effort) and `json.Unmarshal` on the complete arguments for the
authoritative *apply*.

**The harness's own voice is a channel.** `Output.Toolf` and `Theme.Tool` (a
recessive gray) carry everything Strument says about its own mechanics — what
a tool did, what was committed, which check is running — so it sits behind the
diffs and the answer rather than competing with them. A passing check prints
one line; only a failing one prints its output.

**Thinking heads its group; the blank line goes before it.** A block of
reasoning explains the tool calls that come *after* it — "let me read the
file", then the read — so `render.GroupSep` puts the separator ahead of the
block rather than behind it. The separator is lazy: a step's outcomes print
after the stream is flushed, and whether another step follows is unknowable
until the next response arrives, so nothing is written when a group ends. A
debt is recorded and paid by whatever starts the next group, which is also what
keeps a separator off the top of a turn and off the bottom of one.

The one exception is an answer, which keeps its blank line *after* the
thinking: it is what the model decided to say rather than what it went and did,
and running the two together blurs that. The policy is written twice, once per
`Output` implementation, and `TestBothOutputsAgreeOnSpacing` holds them
together.

This is a readability fix that matters most where it is least visible in
development: with the reasoning palette unavailable — a terminal without
`faint` — the marker is the only cue there is, and the old spacing grouped each
block with the calls above it, which it had nothing to do with. The same blind
spot hid a doubled blank line in `blankGuard` for as long as it existed, since
every test rendered without color and the bug needed a color reset to appear.
The guard now steps over CSI sequences when counting newlines, and the spacing
tests run both ways.

### Cross-provider streaming quirks

Tool-call *edits* work across the current model field — but the way providers
*stream* a call's arguments diverges, so the clean, uniform UX is the
renderer's doing, not the wire's. A 16-model live sweep (via OpenRouter, one
edit + one shell command + one whole-file write per model) made this concrete.
Fourteen models drove all three tools cleanly and rendered byte-identical
canonical diffs. The two that stumbled did so only on the *edit* — they still
ran the command and wrote the file — and both were the smallest, most
reasoning-heavy models (gpt-oss-120b, qwen3-14b), which spent a modest output
budget thinking and never emitted the call. The ~27B floor holds.

The sweep predates the current tool names (the edit tool was
`replace_in_file(path, search, replace)` then, and is `edit(path, old_string,
new_string)` now), but what it measured is a property of the providers, not of
the schema, and it has not changed.

Underneath that uniform surface, the wire order of an edit's JSON fields is
all over the map:

| Wire order of the edit tool's fields | Models |
| --- | --- |
| `path, search, replace` (schema order) | Claude Haiku 4.5 / Opus 4.8 / Sonnet 5, Cohere North-mini-code, Kimi K3, Laguna-S-2.1, Step-3.7-flash, MiMo v2.5 |
| `path, replace, search` (replace first) | Gemma-4-31b, MiniMax-M3, Kimi K2.6, GPT-5.6-sol, Inkling |
| `replace, search, path` (path last *and* replace first) | Gemini 3.5 Flash |

Only eight of the fourteen keep schema order. Gemini streams `path` **last**,
so nothing in the arguments even names the file until the end. The renderer
absorbs all of it — every row above renders header-first, removed lines above
added — because it never assumes field order. The normalizations, each with a
regression test in `toolargs_test.go`:

- **The two sides in either order.** An edit is buffered whole and diffed in
  `Flush`, so which side arrives first cannot be observed. This *replaces* an
  earlier fix that held added (`+`) lines until the removed (`-`) lines were
  known — buffering for the context diff subsumed it, and the reordering
  machinery went with it. (The problem was seen first with GLM 5.2, then on
  six models in the sweep, Gemini included; the test stayed when the code
  changed.)
- **`path` not first (Gemini, Qwen3.6).** An edit's diff lines are buffered
  until the `path`/header resolves, then the header leads. This still matters
  for `write`, which streams — and there the buffering is not free: a 663-line
  write with the path last prints nothing at all until the call ends.

  Half of that turned out to be ours. `ToolDef.Parameters` was a
  `map[string]any`, `encoding/json` sorts map keys, and so the schema we
  advertised led with `content` for `write` and put `path` *last* for `edit`.
  A model that fills arguments in schema order was doing what it was told.
  `orderedProps` (`internal/coder/schemaorder.go`) marshals a properties
  object in declared order, and the three tools rendered as a streaming diff
  now name `path` first.

  A live A/B across seven models
  ([`2026-09-tool-arg-order.md`](experiments/2026-09-tool-arg-order/README.md)) puts
  a number on it: first `write` calls naming `path` first went 25/56 → 44/56,
  p=0.0004, with no cost anywhere in the counter-metrics. But the panel splits
  three ways — models that follow the schema, models that put `path` first
  whatever they are given, and GLM-5.3, which emitted the *same* order in
  34 of 34 calls across both arms. So the schema is a nudge that makes the
  fast path reachable more often; the buffering below is still what makes the
  output correct.
- **Interleaved calls (DeepSeek).** With two calls in one turn, fragments
  arrive interleaved; `ToolDiffSet` streams the first call live and buffers
  later ones, appending each whole in first-seen order. (Single-call sweep
  turns didn't re-trigger this; the regression test stands.)

The authoritative `json.Unmarshal` parse is order-independent, so none of this
touches correctness — only display. The lesson worth keeping: **field order
and fragment contiguity are provider-specific and not guaranteed; a streaming
renderer must assume neither.** The per-hunk edit shape itself needed no change
— every capable model produced well-formed single-hunk calls (some with more
surrounding context than others), so batching stays unnecessary.

## Configuration

A single user `config.star` (`$XDG_CONFIG_HOME/strument/config.star`)
declares providers and models; a trusted project config can extend
it but is **inert until trusted** (`strument trust`, content-hash gated,
direnv-style). The `README.md` has a worked example covering providers,
model factories, `with_extra_params`, and aliases;
[`config.md`](config.md) is the reference for every built-in and parameter.

Outbound HTTPS can be routed through a **SOCKS5 proxy** (`socks5://` or
`socks5h://`) for restricted networks, and it covers *every* outbound HTTPS
action. A per-provider `proxy` handles that provider's chat/completions; a
top-level `proxy` is the fallback for providers that set none and also drives
the two non-provider egress paths — `strument model-config`'s catalog fetch and
URL scraping. A provider opts out of the global proxy with `proxy="direct"`. The
URL is resolved and validated at config load (once per `*Model`, in
`config.Load`) and turned into an `http.Transport` by the leaf `internal/httpx`
package; Go's `net/http` speaks SOCKS5 natively, including `user:pass@` auth, so
no external dependency is needed.

## Per-project state

Strument keeps one directory per project under
`$XDG_STATE_HOME/strument/projects/<basename>-<hash8>/`, keyed by the SHA-256 of
the project root's absolute path. It holds `root` (the identity record; see
below), the cost ledger, readline's `input.txt`, and one directory per session
carrying that session's record — one JSON Lines segment per run. The directory
is `0700` and its files `0600`: the record holds whatever the model read out of
the project, and the case that justified `--no-git` in the first place is a
live configuration directory.

The record is the durable artifact. `strument history markdown` renders it as
the markdown transcript Strument used to write, and the notes writer reads the
same rendering. Writing the transcript and deriving it were two copies of one
document, and only one of them held the tool calls.

`blobs/` holds the heavy half of that record: a tool result, or a tool call's
arguments, of a kilobyte or more, keyed by the SHA-256 of its contents. The
record keeps the hash, the size and the payload's first line in its place.

This is the one decision in the state layout that is about retention rather
than about storage. Nothing here is ever deleted on Strument's own initiative,
and a record that holds every tool result verbatim is therefore a growing pile
of whatever the model read out of the project — an `.env`, an SSH config, a
customer's data. Separating the payload makes pruning an unlink instead of a
rewrite of the timeline: the conversation stays, the material goes. The shape
is Connectome's Chronicle, read at `013f138` on 2026-09-20, which likewise
never deletes a record and keeps heavy payloads in a content-addressed store
with an individual delete. Strument keeps the one-line description Chronicle
does not, so a stripped record still reads as a conversation and can still be
replayed to a model.

Content-addressing rather than keying on the tool call id, which is unique and
was the obvious candidate: a file read in five turns is one blob, so deleting
it is one unlink rather than five — and the fifth is the one a call-id-keyed
store would leave behind. Flat, with no `ab/cdef…` sharding, because a flat
directory of 200k files reads back in 214ms and lookup does not degrade across
a 20× range of sizes.

The floor is what makes `strument history edit` worth keeping. A secret that
arrives in a small result is inline forever, since a sweep over blobs cannot
reach it; editing the record by hand is the answer for one specific thing, and
pruning is the answer for bulk.

`strument history strip` is that sweep. It works out which payloads no record
newer than a cutoff still points at, says what removing them costs, and asks.
A reference's age is the modification time of the segment holding it — one run
of Strument, so its mtime is when that conversation last had anything happen —
which fails in the safe direction, since a copy or a restore that resets mtimes
makes everything look recent and the sweep keeps rather than removes.

The default reaches back 90 days rather than over everything. This is the one
operation here that destroys recorded material, and a bare invocation is what
someone types to find out what a command does. Ninety days is a choice, not a
measurement: of the harnesses surveyed, Hermes is the only one with time-based
expiry at all, so a number is defensible and a consensus is not available.

Blobs with no reference at all go whatever the cutoff, because nothing
establishes an age for them. They are what a deleted session leaves, or a run
that died between storing a payload and recording the row that named it.

The project, for this purpose, is the git worktree root wherever there is one
and the working directory otherwise — **independent of `--no-git`**, which says
how a turn is committed rather than which project you are in.

Every file in here is declared in `internal/history/artifact.go` with a **merge
policy**, and the path accessors go through that table rather than joining names
onto `ProjectDir`'s result. That is not tidiness. A project directory can be
merged into another one (below), and a file with no policy would be dropped
silently on the first merge — the kind of loss nobody notices until they go
looking for something a year old. `TestProjectDirHoldsOnlyRegisteredArtifacts`
runs every writer in the package and then reads the directory back, so a new
file that skipped the table fails the build rather than the user.

### Surviving a rename

Keying on the path means renaming a project directory orphans everything in it.
aider avoided this by keeping history in the tree; that is not available here,
because the record holds whatever the model read and `undo.json` holds
verbatim copies of source, and either one inside the repo is one `git add -A`
from a public remote.

Instead `root` carries a **witness**: the repository's single root commit, from
`gitrepo.RootCommit`. It survives a rename, a move across filesystems, a restore
from backup and being carried to another machine, and it costs no syscalls on
any platform. At startup Strument scans `projects/*/root` for a directory whose
recorded path is gone and whose witness matches, and prints one line naming
`strument project adopt`.

It only ever prints. Every clone of a repository shares a root commit, so the
evidence cannot tell two checkouts apart; adopting on it would attach the wrong
project's history. A history with several root commits, or no repository at
all, has no witness and is never matched — `strument project list` and an
explicit adopt are the answer there. Two matching orphans decline for the same
reason.

The scan runs on **every** startup, not only when the current project has no
state. That is the load-bearing part, and a control confirms it: the case this
exists for is a user who renamed a project, did not notice, and had a session
anyway, which creates state at the new path. It also runs before the state
directory is created, so nothing is written before the notice — a sequencing
preference rather than a behavioural one, since the same control moved changes
no output.

There is deliberately **no dev/inode fingerprint**, though it would identify a
moved directory far more precisely than a shared root commit does. `st_dev` is
assigned by mount order on any filesystem with an anonymous superblock — ZFS
(`sget_fc(..., set_anon_super_fc)`), btrfs subvolumes, overlayfs, NFS, FUSE — so
a persisted one is noise after a reboot. The durable substitutes are all
per-platform and all partial: ZFS's `f_fsid` is stable but ext4's is
`uuid_to_fsid(s_uuid)` and can be zero; macOS needs a hand-written
`getattrlist(ATTR_VOL_UUID)`; Windows NTFS is well-behaved but FAT derives the
file id from the directory entry, so a rename changes it *when the new name is
longer*. Three implementations that still often answer "unknown" is too much to
carry for a convenience.

`strument project list` shows every recorded project, orphans first, with turn
counts and sizes. `strument project adopt <old path>` prints its plan, asks, and
merges per the policy table, keeping the source as `<name>.adopted-<timestamp>`
because merging appends and recovery means going back to the copy. `strument
project ignore <old path>` records a dismissal so the startup line stops: a
notice with no way to answer it is one people learn to read past.

Before adding anything here, three tests. A file belongs only if it is:

1. **Per-project.** Global things stay global. The project-config trust store
   is the sharp case: one file to audit and one file to revoke is a security
   property, and scattering trust records across project directories would turn
   an audit into a `find`.
2. **Not reconstructible.** Anything derivable from the source or refetchable
   from a provider is a *cache* and belongs in `XDG_CACHE_HOME`, where the
   `model-config` catalog already goes. A persisted tag cache and a scraped-page
   cache both fail here.
3. **Not config, and not adjudicated from outside.** Instructions that shape how
   the model works belong *in* the project, versioned and reviewable, and gated
   by the same trust decision a project config is — never somewhere that changes
   behavior without one.

A fourth question is worth asking even when all three pass: **does the data
already exist somewhere authoritative?** Strument stamps its own commits with a
trailer, so a file listing "commits this session made" would duplicate git and
go stale under rebase. Read the trailer instead.

These are not hypothetical. Applied to ten candidates, they rejected four
without further argument.

`resume.json` is the one that passed cleanly, and it is deliberately the *cheap*
half of a session: the model alias — what you would otherwise retype. It held
the pins too, until pinning went. Not the conversation. Storing `doneMessages` would make
Strument re-send a context the user pays for, assert something about what the
model remembers, and blur the turn boundary; the transcript already exists for
reading. The model alias is recorded only when it differs from the config's
`default`, so a project is never silently held to a stale default, and
`--no-history` writes none of it.

`cost.jsonl` is one JSON line per turn — the same numbers the closing usage line
prints, kept as data rather than as prose. It exists because the question "which
model is actually worth it" keeps coming up and nothing on disk could answer it:
a prompt A/B in August ended up with its sample size set by the most expensive
model rather than by the question. Appended, never rewritten, so a partial write
costs at most the last line, and `cat projects/*/cost.jsonl` aggregates across
every project — the query the per-project layout would otherwise make harder. At
about a hundred bytes a turn there is no pruning policy to get wrong. The coder
reaches it through a `RecordUsage` callback rather than a writer, so it keeps
knowing nothing about where state lives.

Each row names its `session`, so the same file answers both scopes: "what has
this project cost me" by ignoring the field, "was that session worth it" by
grouping on it. The ledger stays at the project level for the reason it was one
file to begin with — a per-session ledger would make the project-wide question
a directory walk, and that is the question asked more often. Rows written
before sessions existed carry no `session`, which is what distinguishes them
from rows that named one.

`usage/<provider>.jsonl`, beside `projects/`, is the second ledger and the
other scope: one file per provider, global across projects, answering "what is
this provider costing me". The same `RecordUsage` callback writes both — a
usage row is the turn accounting a turn already records, minus the fields that
only make sense per project — so a consult's spend and a `/model`
switch land under the right provider the same way the ledger catches them.
`strument usage` and `/usage` read it; the windows are rolling (last 24 hours,
7 days, 30 days) so no calendar or timezone question reaches the sum, and the
headers say what they mean rather than borrowing "today" or "this month" —
which, beside a calendar-billed invoice, would read as a discrepancy rather
than as a different question. The files are not project artifacts and the
adopt policy table does not name them: nothing here is keyed by project path,
so a rename cannot orphan it and a merge has nothing to do.

## Testing

- `go test ./...` runs everything without network, sockets, or API keys.
- **Fixtures**: model behavior is replayed from JSON-Lines scenarios
  (`testdata/fixtures/`), recorded through `strumentrec` and distilled by
  hand. The fixture loader fails loudly on schema-version mismatches.
- **Transliterated tests**: aider's own unit tests, ported file-by-file
  (`testdata/transliterated/`, `internal/editblock/editblock_test.go`).
- **REPL tests**: scripted sessions over pipes in readline's
  non-interactive mode, plus a real-pty round trip that answers the
  cursor-position query itself.
- **Pinning tests**: embedded-query compilation, the grammar-tag list,
  `LineOps` against CPython's `difflib`, the prompt sets' shape
  (`prompts_test.go` — the rules the loop depends on, not a hash), and the
  safety-critical behaviors (`rollback_test.go`, `snapshot_test.go`,
  `unsafepath_test.go`, `usage_test.go`) have tests that fail if the
  invariant drifts.
- **Sessions and compaction**: [`doc/sessions.md`](sessions.md) is why picking a
  project back up works the way it does — compaction at a turn boundary, a
  conversation restored from the record rather than paraphrased into notes, and
  the alternatives that were rejected. Read it before changing anything in that
  area; the arguments are not reconstructible from the code alone.
  [`doc/history.md`](history.md) is the user-facing reference beside it: the
  session and `history` commands, the record format, stored tool output, and
  renamed project directories.
- **Live experiments** are the other half, and the one that keeps finding what
  the suite cannot. [`doc/experimenting.md`](experimenting.md) is the handbook:
  what has actually gone wrong when running them, and in what order to doubt a
  result. Read it before designing an arm. The short version is that most of
  what goes wrong is equipment rather than statistics — a scorer broken by the
  harness's own escape sequences turned a real effect (10/12 vs 5/12) into a
  clean null (5/12 vs 4/12, p=1.0), which is the shape that gets a bad change
  shipped.

## Common tasks

### Adding a slash command

1. Add a `command` row to the table in `internal/repl/commands.go` (name,
   argument placeholder, help text, `run` function). The table drives
   `/help` and tab completion automatically.
2. `run` returns the message to send to the model, or `""` for
   commands that only mutate state; use `r.out` for output so colors and
   `--no-color` behave.
3. Extend the scripted-session test in `internal/repl/repl_test.go`.

### Adding a repo-map language

1. Drop the aider `.scm` into `internal/repomap/queries/` (pack) or
   `queries-legacy/` (legacy fallback).
2. Map extensions in `extToLang` (`internal/repomap/lang.go`); check the
   gotreesitter registry name.
3. `TestAllEmbeddedQueriesCompile` must pass — gotreesitter rejects some
   query constructs the upstream `.scm` files use, so extend
   `preprocessQuery` only with care.
4. Regenerate `script/grammar-tags.txt` (a test keeps it in sync) and add
   a fixture row to the language matrix test.

### Adding an ecosystem

An ecosystem has **two** consumers, and they have to agree. `project_checks()`
decides what to run; the sandbox decides what a run may write. A project
Strument offers to run checks for is a project whose checks have to work under
the sandbox — so an ecosystem added to one and not the other does not fail
visibly. It fails for whoever uses that language, months later, with a build
error that looks like their own.

1. Add the detector to `detectors` (`internal/config/projectchecks.go`). The two
   rules there: only commands the marker's own toolchain ships or the project's
   own config names, and a target the command runs has to actually exist.
2. Add its cache to `cacheDirs` (`internal/sandbox/writable.go`), reading the
   toolchain's own environment variable before falling back. If the toolchain
   keeps a cache beside a `bin/` — Cargo, Bun, pnpm, gem, cabal all do — put the
   *root* in the scanned list instead, and `writableSubdirs` will grant its
   contents without granting anything on `PATH`.
3. Add a row to `TestFlatEcosystemOverridesAreHonoured` or
   `TestScannedEcosystemOverridesAreHonoured`. This is the step that matters:
   two dozen environment-variable names is two dozen chances to misspell one,
   and a misspelling fails *silently* — the default is granted, the relocated
   cache is not, and only people who moved it are affected.
4. Add the row to the table in [`doc/config.md`](config.md#language-support),
   which is where both consumers are documented together.

### Adding a `model()` or `provider()` parameter

1. Extend the struct in `internal/config/types.go` and the builtin in
   `builtins.go` (`starlark.UnpackArgs`).
2. Update the config example in `README.md`.
3. Add a parse test in `internal/config/`.

## Verification workflow

1. `go build ./cmd/strument` — full build, every bundled grammar; no cgo.
2. `go test ./...` and `go vet ./...`.
3. `task lint` (`golangci-lint run`) at zero issues; `task format` before
   committing.
4. For repo-map or release work: `task build:strument:subset` builds the
   release variant against `script/grammar-tags.txt`.
