# Sessions and history

This is the reference for Strument's sessions and the record it keeps of them:
the commands, the record format, stored tool output, and what to do when a
project directory moves. For why resuming and compaction work the way they do,
see [`sessions.md`](sessions.md). For where the files live on disk, see
[per-project state](config.md#per-project-state).

## Sessions

A project can hold several sessions, each with its own name, conversation,
model, and undo history. `--session <name>` (`-s`) says which one to
work in. It creates the session the first time, and the name is remembered as
the one a bare `strument` picks up next. The cost ledger is one file per
project and names the session on every row, so it answers both "what has this
project cost me" and "was that session worth it".

`--session` selects a session; it does not resume its conversation.
`strument --continue` (`-c`) does. It rebuilds the conversation from the
[session record](#the-session-record), so a session survives the process that
had it, whether that ended in a crash, a closed laptop, or a power loss.

- `strument --session review -c` picks up the `review` session's conversation,
  and `strument --session review` starts fresh in it.
- If the restored conversation is already too big to send, Strument compacts
  it first, rather than letting the first turn fail. It says how many messages
  it restored.
- Where a different model than the one now running wrote some of the replies,
  Strument marks where each such stretch starts and ends, in every request.
  Otherwise the model would read another model's turns as its own. The same
  marks appear in a live session after `/model`, and switching back before
  another turn leaves nothing to mark. Models are compared by slug, so renaming
  a provider in your configuration does not count as a different model.
- Without `--continue`, a session starts with an empty conversation.

Inside Strument, `/session` lists the sessions and switches between them
without restarting; switching restores the conversation of the session you
move to.

From the shell:

- `strument session list` shows the sessions with their turn counts and sizes.
- `strument session list --names` prints only the names, one per line. The
  shell completions use it to offer session names after `-s`/`--session` and
  for `session rename` and `session delete`.
- `strument session rename` renames a session.
- `strument session delete` deletes one after saying what that removes. The
  stored tool output stays, because it is shared between sessions.
- `strument session fork [source] [name]` copies a session's conversation into
  a new one. Arguments are source then name, as for `cp`; with no source the
  current session is forked, and `session fork "" foo` forks the current
  session to `foo`. With no name the fork is called `<source>-2`, or the first
  free suffix. The fork gets its own record segments and model choice, a fresh
  undo stack, and shares the blobs (which is why they are not copied). The
  `current` pointer does not move: work in the fork with
  `strument -s <name> -c`.

## The session record

Strument records each session as a [JSON Lines](https://jsonlines.org/) log
under its project's state directory, one file per run. Recording does not
change the terminal output. `--no-history` records nothing at all.

The log lives outside your project on purpose. Inside the tree it would be
part of the workspace, so `grep` and `glob` would match it and the model could
read its own transcript. In a 300-session trial, a search hit the log in 46 of
them.

### Reading it

- `strument history list` shows the session's runs, newest first. Each row has
  the run's number, when it started, its turns, tokens sent and received, cost
  and model, and what it was asked. The token columns are what a subscription
  spends: on a plan whose every turn is billed at `$0.00`, they are the useful
  measure of a run. A run whose turns reported no usage leaves them empty
  rather than showing zeroes.
- `strument history markdown` renders the whole session as a Markdown
  transcript. `-t <n>` limits it to the last *n* turns.
- `strument history path` prints the newest run's file, for `jq` and other
  tools. `strument history edit` opens it in your
  [editor](config.md#strument-config).
- `strument history zip <file>` packs the newest run into a zip archive, for
  sending to someone: its record, byte for byte, and every stored tool result
  it refers to, under `log/` and `blobs/` as the store lays them out. A record
  alone names its heavy tool results by hash, so without the payloads half the
  conversation is missing. `-b <n>` picks another run. The archive holds
  everything the model read and ran in that run, so look before you send it.
  It refuses to write over an existing file, and a result `history strip` has
  removed is reported rather than packed.
- `--session <name>` on any of these reads another session's record without
  switching to it.

Runs are numbered from 1 by the first, and a number does not change when later
runs are added. Runs that recorded nothing, such as starting Strument and
quitting, are not counted.

`-b <n>` (`--back`) picks one run for `path`, `edit` and `markdown`:

- A positive number is the run with that number.
- `0`, `-1`, `-2`, … count back from the latest. Write the negatives as `-b-1`
  or `--back=-1`: kong would read a separate `-1` as a flag.

Without `-b`, `path` and `edit` act on the latest run and `markdown` renders
the whole session. With it, `markdown` renders that one run.

### Record types

Each record has a `type` field:

- A **`session`** header at the start of each run.
- **`message`** and **`reasoning`** records for every message the model sent or
  received, including tool calls and their arguments.
- A **`turn`** record at the end of each turn.
- A **`request`** record for each request to the model.
- A **`side_call`** record for each request Strument makes for itself.
- A **`compaction`** record each time the chat history is folded to fit the
  context window.
- An **`edit`** record for each `edit` or `write` call, saying how its target
  was found.
- A **`model`** record when `/model` switches models, naming the new one by
  alias as the `session` header names the first.

The **`turn`** record carries:

- the outcome and the number of steps;
- token counts, cost, and throughput in tokens per second;
- the files the turn changed;
- the one-line summaries of the work that Strument printed;
- the tools the model was offered (`offered_tools`); sessions from before ask
  mode was removed also carry the mode (`edit_format`);
- the prompt and answer as a reader sees them.

`tokens_per_second` is absent when there is no rate to report: nothing
received, or too little elapsed time to divide by. `outcome` is `Crashed` for a
turn that ended in a panic, and its answer is the fragment the turn had
produced.

A **`request`** record covers each request to the model that a turn or an
aside makes, retries and continuations included. It follows the assistant
message it produced. The turn record has only the sums; the per-request split
is what shows where a turn's cost went: the fixed prompt, the growing history,
reasoning, or the answer. It carries:

- the `call` (`turn` or `aside`);
- the `step` the turn had completed when the request went out;
- an `outcome` (`done`, `continuation`, `failed`, `interrupted`, and others);
- the provider's `finish_reason`;
- `seconds`, and the `error` for a failed request.

When the provider reported usage, the record adds `sent` and `received`, their
`cache_read`, `cache_write` and `reasoning` parts, the `cost`, and the
`provider` that actually served the request, where a router reports one
(OpenRouter does). A request that failed before usage arrived has no counts
rather than zeroes. Beside `sent` goes `estimated`, Strument's own estimate of
the same request: a restored session learns from the pair how far its estimate
undercounts the provider's tokenizer, and measures the history budget with that.

A **`side_call`** record covers each request Strument makes for itself:
before November 2026, a commit message, session notes or a compaction summary,
written by the side model. Nothing makes one now; the records stay readable in
older sessions. These requests are
separate from the conversation, so they appear nowhere else in the log.
Without these records, a failed one showed only as its consequence, such as
notes that never appeared. The record carries:

- the `call` and the `model`;
- `seconds` and `attempts`;
- an `outcome` of `ok`, `empty`, `error`, or `deadline`;
- the `error` text when there is one;
- the same usage fields as a `request` record.

A **`compaction`** record covers one fold of the chat history. Its `text` is
what replaced the folded turns, exactly as the model then reads it: the
summary, or the roll note. `mode` is `summary` or `roll`, and `tokens_before`
and `tokens_after` are the history's estimated size. A summary that came back
no smaller than the history is refused and recorded with `outcome`
`not_smaller`, its text included; a successful fold is `ok`. Without this
record a summary was visible only to the model that read it, so an answer it
got wrong could not be traced back to the summary.

An **`edit`** record covers one `edit` or `write` call: its `tool_call_id`,
the `path`, and an `outcome` — `exact`, `loose`, `replaced_all`, `anchored`,
`created`, `overwrote`, `not_found`, `ambiguous`, `stale`, `not_resolved` or
`skipped`. A `loose` match is one the line matcher placed after the text sent
did not occur in the file, usually because its indentation was off; its
`summary` is the explanation the model was given, such as "line 142 has 3
tabs, and you sent 4 tabs". The record describes the match, not the write: a
batch that then failed to write says so in the tool results. The `turn` record
counts exact and loose matches (`edits_exact`, `edits_fuzzy`); these say which
call was which.

```sh
jq -c 'select(.type=="side_call" and .outcome!="ok")' "$(strument history path)"
jq -c 'select(.type=="edit" and .outcome=="loose") | {path, summary}' "$(strument history path)"
jq -r 'select(.type=="compaction") | .text' "$(strument history path)"
jq -s 'map(select(.type=="request")) | group_by(.provider) | map({provider: .[0].provider, requests: length, reasoning: (map(.reasoning // 0) | add)})' "$(strument history path)"
jq -r 'select(.type=="message" and .role=="assistant") | .text' "$(strument history path)"
```

## Stored tool output

Tool output of a kilobyte or more is stored beside the record rather than in
it, in a `blobs/` directory under the project's state directory. That covers
both a tool's result and a call's arguments. Each file is named by the SHA-256
of its contents. The record then carries `blob` (that name), `bytes`, and
`summary` (the output's first line) in place of `text` or `arguments`.

The conversation itself — the model's answers and what you type — always stays
in the record, whatever its length. So does an answer you typed to
`ask_user_question`: it is your own words, not tool output.

This lets history be pruned without being forgotten. Deleting the stored
output leaves the timeline, the hash, and one line saying what was there.
Identical output is stored once, so a file read in five turns is one file on
disk, and removing something that should never have been recorded is one
deletion rather than five.

```sh
# What has this project stored, largest first?
jq -r 'select(.blob) | [.bytes, .summary] | @tsv' "$(strument history path)" | sort -rn
```

`strument history strip` deletes stored tool output that no recent record
refers to, and keeps every record.

- Without `--older-than`, it removes output not referenced in the last 90
  days, so a bare invocation removes what is plainly old rather than
  everything. Pass an age such as `30d`, `6w`, or `720h` to choose.
- It says what it will remove and asks first.
- Stored output is shared across the project's sessions, so `strip` takes no
  session.
- Output is removed only when no recent record anywhere in the project refers
  to it. Removing something that should never have been recorded therefore
  removes every copy of it at once.

Each removed output keeps its hash, size, and first line in the record, so the
conversation still reads and replays. A restored conversation shows
`[strument] This result is no longer stored. It was 13710 bytes. It began:
big.txt (200 lines)` where the output was. A call whose arguments were removed
is labeled the same way.

For a single small item that was kept inline, `strument history edit` opens
the record in your editor.

## If you rename a project directory

Strument keeps a project's records, input history, cost ledger, resume state
and undo stack outside your tree, under `$XDG_STATE_HOME/strument/projects/`,
keyed by the project's path. Renaming the project directory therefore gives it
a new state directory.

When Strument recognizes a renamed project, it shows a notice at startup:

```
strument: this project also has 47 turns recorded under ~/src/proj, which no longer exists.
  Merge saved state: strument project adopt ~/src/proj
  Dismiss this notice: strument project ignore ~/src/proj
```

`strument project adopt` previews the changes and asks for confirmation.

- When confirmed, it combines the records, input history, and cost ledger in
  time order.
- For `resume.json` and `undo.json`, it keeps the newer file from each pair.
- You can run it even after you have started sessions at the new path.
- The old state directory is kept as `<name>.adopted-<timestamp>`.

`strument project list` lists the projects whose directory has moved or been
deleted, with their turn counts, sizes, and state directories. `--all` lists
every project, as it does when none has moved. Use this list when automatic
detection cannot identify the old project. Detection uses the repository's
first commit. So projects without Git, histories formed by merging unrelated
repositories, and multiple moved clones may not produce a notice.
