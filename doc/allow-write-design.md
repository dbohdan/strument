# Design note: `allow_write` — one grant, two enforcement points

**Status: decided and implemented (Stages 1 and 2).** See
[Implementation status](#implementation-status). Reviewed by Sol (twice on the
design, once on the implementation scope); the review history is at the end.
Written after a session in which the model had to copy raw experiment records
into `dbohdan/experimental-data`.
Adding that directory to `sandbox_write` let the shell write there but not the
`write`, `edit`, or `commit` tools: those were refused with "path escapes the
project root", so every file had to be written through `bash` heredocs instead.

## Implementation status

**Stage 1 (implemented):** the `allow_write` config key with `sandbox_write` as
a deprecated alias (per-file union, whole-value project replacement); honest
trust disclosure ("file tools and commands may edit these paths without
asking"); Landlock wiring; `Coder.WriteRoots` frozen at startup and consulted by
`unsafePath` with hard refusals on raw and resolved names; `contain()`'s read
policy unchanged; docs and tests. It reuses the **existing absolute-path write
pipeline** — an external file is written, snapshotted for `/undo`, and dropped
from the turn's git commit, exactly as a temp write is today
(`tempdir_test.go` proves that flow). No new `RootSet` type was needed.

**Stage 2 (implemented):** the write-authorization contract. Out-of-root
absolute edit paths are canonicalized to their resolved destination *before*
the overlay, plan and snapshot key on them, so two spellings of one file (e.g.
through a symlinked directory) compose in one batch instead of being planned as
independent edits against stale contents. `writeAtomically` computes each
destination once and reuses it for the write and the rollback. `/undo` goes
through `destinationForUndo`, which uses the stored canonical key as-is, refuses
if an ancestor symlink was retargeted (`ResolveSymlinks` no longer matches the
stored key), and revalidates the grant against the current `WriteRoots` —
without discarding the undo record on a refusal. `committablePaths` still drops
every absolute key, so external files are never staged. Both of Sol's release
tests land: two aliases compose and a later alias retarget cannot redirect undo;
a mixed repo/external edit commits only the repo file and external undo survives
a save/restart round trip. A control assertion in the mixed test confirms a
non-granted external path is refused without `allow_write`, so the unconditional
temp grant cannot make the test pass for the wrong reason. The residual
pathname race (a symlink changed between `unsafePath`'s check and the kernel's
open) remains documented: closing it needs directory-handle operations, not
another string comparison.

## The problem: two policies, one setting

Strument confines writes in two independent places:

1. **Landlock** for model-caused subprocesses. `sandbox_write`
   (`Config.SandboxWrite`, parsed in `internal/config/load.go:1123`) feeds
   `sandbox.DefaultWritable(projectRoot, stateDir, stateRoot, extra)` at
   `cmd/strument/main.go:289`; the resulting ruleset is applied to the whole
   process at startup and inherited across `fork`/`exec`. It covers the
   `bash` tool, `check` commands, the `scraper`, and everything they spawn.
2. **Path containment** for the harness's own file tools. `unsafePath` in
   `internal/coder/apply.go:51` refuses any `edit`/`write` whose target resolves
   outside the project root. It knows the project root, the platform temp
   directory (`UnderTempDir`, absolute paths only), the `.git` and
   secret-shaped-file refusals, and a pinned-file carve-out implemented at the
   caller (`allowedToEdit`), not inside `unsafePath` itself. It does **not**
   consult `sandbox_write` at all.

So `sandbox_write` grants writes to *processes*, not to *tools*. That is the
whole of the inconvenience: a user who names a path in `sandbox_write`
reasonably expects the model's tools to reach it too. The refusal message does
not say the setting exists, so the failure looks like a hard boundary rather
than a missing configuration.

There is a second gap. `sandbox` defaults to `"landlock"` on Linux and `""`
(off) elsewhere (`doc/config.md:53`). Where the sandbox is off — macOS,
Android, or `sandbox = ""` on Linux — `DefaultWritable` is never applied and
`sandbox_write` is a no-op even for the shell path. On those platforms the
tool-containment check is the *only* write boundary, and there is no way to
widen it. A setting named "sandbox_write" that depends on a sandbox which may
not exist is the wrong primitive.

There is already a precedent for the mismatch. The temp-directory grant in
`apply.go:71-88` was added because "the model that prepares a scratch file for
its build met one boundary through bash and was refused the same ground through
edit" (`2026-09-code-only`); the fix "matches the sandbox's own `tempDirs` rule
rather than inventing a second list". `allow_write` is that idea generalized:
let the user name the directory once, instead of one more special case.

## The data structures, and the shape to move to

The two sides do **not** have the same shape, and that asymmetry is the deeper
source of the friction.

**Landlock is already a flat collection of equal roots.** `Policy` is:

```go
// internal/sandbox/policy.go
type Policy struct {
    Writable []string // roots writes are permitted under, absolute, symlink-resolved by the caller
}
```

`DefaultWritable(projectRoot, stateDir, stateRoot, extra)` (`writable.go:43-60`)
is only a *builder* that concatenates groups — project, state dir, state root,
`extra` (i.e. `sandbox_write`), git dir, temp dirs, cache dirs — then dedupes.
At enforcement (`policy_linux.go:35-48`) every entry becomes one independent
`landlock.Rule`; there is no center, no hierarchy, no special casing of
`projectRoot`. `projectRoot` is merely appended first. So for Landlock,
**"multiple equal roots" is already the reality** — `sandbox_write`/`allow_write`
entries are peers in the slice. Entries are not wholly interchangeable, though:
a nested grant does not narrow a broader one, `writeRule` treats directories and
non-directories differently, and a missing entry gets no rule.

**The file tools are hard-wired to one scalar root.** `Coder.Root string`
(`coder.go:39`) and `Workspace.Root string` (`workspace.go:109`) each hold a
single root; containment is `filepath.Rel(rootAbs, full)` → `EscapesRoot(rel)`
against that one root. Extra places are not roots but **special-case branches in
the control flow**: `UnderTempDir` returns early from `unsafePath`
(`apply.go:86-89`), a pinned-file carve-out lives at the caller, and reads have
an `OutsideGranted func(abs string) bool` predicate (`workspace.go:117-121`).
That is "one center + exceptions", not a set — and the drift between the read
and write copies of the rule has already caused two documented bugs
(`contain.go:42`, `apply.go:32`).

**The chosen shape.** Keep the scalar `Root string` as **project identity** — it
is also the key for the state directory (`history.ProjectDir` hashes it), the
git worktree root, the base for the `glob`/`grep` walkers, the launch dir, the
session key, and the root that `PathInRoot`/commit use. It is not merely a write
root, so making it one peer among many would break ~60 production references
that use it for identity. Introduce beside it a **flat, startup-frozen set of
write roots** that is the *only* authority for write containment; the launch
project is its first member but has **no priority in membership** — the "natural
center" is an identity fact, not an authorization rule. The project's write
grant is *derived from* `Root` at startup, not configured independently, so the
two cannot disagree about which project is in play.

**Shared primitive, separate policies.** `EscapesRoot`, `ResolveSymlinks`,
`UnderGitDir` and `UnderTempDir` are already shared and must stay shared — they
are pure path predicates with no read/write semantics. But the two sides must
keep **separate policies for a non-contained path**:
- **Reads ask.** `contain()` funnels an out-of-root path into `w.outside` → an
  `OutsideError` → `askOutside` (`outside.go:11-18`), a prompt the user can
  grant per file or directory for the run. The design reason is explicit:
  refusing out-of-root reads pushed the model to `cat` through the shell gate.
- **Writes refuse.** `unsafePath` returns "path escapes the project root", and
  edits are deliberately never prompted (`apply.go:178-188`): "a confirmation
  that always appears is not a safety feature — it teaches the user to answer
  yes without reading it".

A merged read/write containment function would have to either start prompting
for edits (the anti-pattern) or start refusing reads (the `cat` regression). So
the write set is wired into `unsafePath` **only**; `contain()`'s read policy is
left unchanged — a write grant must not become a read grant. The hard refusals
also differ in reaction: secret-shaped paths are *refused before asking* on the
read side (`contain.go:146`), *skipped* by `grep` (`grep.go:176`), and *refused
with a note* on the write side (`apply.go:65-69`). The read side has further
internal distinctions a single function would flatten: `contain()` routes
*lexical* out-of-root to `w.outside()` (ask) but *symlink escape* branches refuse
directly (`contain.go:94-96`, `116-118`); and `read`/`ls` reach temp paths while
`glob`/`grep` deliberately stay project-only walkers (`contain.go:29-33`).
"One equal root set" is a **write-authorization** model, not a uniform scope for
every observation tool.

**Equal roots, precisely.** Membership is a union independent of list order —
a nested grant does not narrow a broader one. But "equal" applies only to
**eligible directory grants**: a pinned file is an exact-file grant, not a
subtree; temp authorization has an absolute-input condition that a normalized
set membership cannot recover; and `writeAtomically` creates a temp sibling and
renames over the destination, which needs parent-directory rights — a Landlock
*file* rule is not enough. Do not fix that by implicitly granting parents. For
overlapping roots, a deterministic label (e.g. deepest match) may be used for
display, but it must not determine identity, git scope, or authorization.

**The write-authorization contract.** There *is* real `(root, rel)` plumbing to
add — the first draft's "no plumbing needed" claim was wrong. `fullPath`
(`apply.go:248-251`) *resolves* absolute paths through `ResolveSymlinks`;
`committablePaths` (`commit.go:190`) drops **every** absolute key, so naively
canonicalizing all write keys to absolute would silently drop an in-repo file
written by absolute path (allowed today) from the commit. The plan, the rollback
map and the snapshot are keyed by the path *as spelled*, so two aliases to one
file can be planned as independent edits and the second can overwrite the first;
rollback re-calls `fullPath`, so it need not address the destination actually
written. The contract: **one canonical destination for the whole write pipeline
(plan → write → snapshot → undo), with the display path and the repo-relative
git name derived separately.**

## Decision: `allow_write`, trusted project replacement, disclosure as the gate

Introduce **`allow_write`**: a list of absolute paths the user explicitly
authorizes as extra writable roots. It is **one configuration input consumed by
two enforcement points**, not one policy that makes them equivalent.

```
   explicit DIRECTORY grants (flat, equal; launch project = identity center)
        ├── file-tool write authorization (unsafePath) — directory grants only
        └── Landlock Policy.Writable (DefaultWritable) — explicit grants added
   exact-file pins, temp input form: explicit grant KINDS, handled separately
```

- **Share the explicit grants, not Landlock's effective writable set.**
  `DefaultWritable` includes the state directory, the state root, `.git`
  metadata, temp dirs and toolchain caches (`writable.go:53-57`) — operational
  grants the process needs, not destinations appropriate for unprompted model
  edits. Handing file tools that whole list would expose transcript/undo state,
  trust records and executables under cache `bin/`, and would conflict with the
  `.git` refusal. File tools receive the flat write-root set (*launch project +
  temp + deliberate pinned file + explicit roots*, equal in membership), each
  still subject to the hard refusals. Landlock receives its own derived set
  *plus* the explicit roots; its `Policy.Writable` is built from, but is not the
  same object as, the tool layer's set.
- **`sandbox_write` becomes a deprecated alias**, not a removal. Its value is
  folded into the same logical value. This matters for scope: 13+ experiment
  write-ups name `sandbox_write`; `inspect.go` classifies `hasSandboxWrite`;
  `internal/fixture/projectkeys_test.go` requires every project-settable key to
  appear in the merge block, the classification table and `projectKeyOrder`;
  and existing user configs set it. A hard rename breaks all of them.
  **Per-layer normalization:** parse and validate both spellings in each config
  file, union them *within that file* with either spelling setting the presence
  flag, then apply the user/project authority rule to the single logical value.
  Do not merge the two keys independently across layers: a project's
  `allow_write = []` must not leave a user `sandbox_write` grant active.
- **Same validation**: every entry absolute (the existing check at
  `load.go:1134`, whose error explains that a relative path depends on the
  working directory).
- **Trust model: trusted project replacement (decided).** A project
  `.strument.star` that sets `allow_write` *replaces* the user's value
  (`load.go:639-640`), as every other project-settable key does. This can
  **widen** authority (user `["/srv/a"]`, project `["/home/user"]`) — it is
  **not** a narrowing, and the disclosure must say so. A user ceiling was
  considered and rejected: it would be the only key with a containment rule,
  would inherit all the symlink/frozen-object problems with two lists to
  reconcile, and would break `InspectProjectConfig`'s single-file disclosure
  (it cannot see the user config to compute an effective ceiling).
- **No config versioning or trust-record migration (decided).** Strument is
  early in development; the maintainer is the only heavy user, and occasional
  testers do nothing sensitive. A trusted `sandbox_write` grant gaining
  direct-edit authority on upgrade is **accepted**, not engineered around.
  "Re-trust after every edit" (`config.ReTrustReminder`) plus honest disclosure
  is the whole mechanism. **Revisit this if Strument has a dozen regular users
  doing real work** — at that point a semantic change to a trusted grant needs
  renewed acknowledgment, and a security-policy change deserves hesitation.
- **Disclosure is the gate (the concrete must-fix).** Shell execution is gated;
  `edit`/`write` are **not** individually confirmed (`apply.go:178-188`). So
  widening containment changes the *approval semantics* of existing
  destinations: an injected `edit` could write to an allowed sibling checkout's
  build script or an executable that runs before review. Verified empirically:
  `strument trust` today prints the paths, via `inspect.go:373-382` —

  ```
  sandbox_write  the model's commands may also write: /srv/scratch, ~/…/experimental-data
  ```

  `red()` redacts only `env()`-derived secrets, not literal paths; `printInspection`
  (`main.go:1182-1190`) prints them with `maxPromptDetail = 300`; `--yes` skips
  the question but **not** the disclosure (`main.go:1074-1076`); and the trust
  store hashes the file's exact bytes (`load.go:1410-1449`), re-arming on any
  edit. The substrate is sound. **The bug is the wording**: "the model's
  *commands* may also write" was accurate when the key fed only Landlock, but
  under `allow_write` the same list authorizes **unprompted file-tool edits**.
  The `inspect.go` detail must become something like "the model's file tools and
  commands may edit these paths without asking", and `doc/security.md` must say
  the same. Prints the project's raw list — under replacement that *is* the
  effective value; note this in the docs so a reader does not assume a merge.
  `maxPromptDetail` could clip a long list: print one path per line (as skills do,
  `main.go:1117-1123`) or append "… and N more", so a truncated disclosure
  cannot hide a grant.
- **Hard refusals on raw *and* resolved names, before every grant.**
  `secretReason(rel)` checks a lexically normalized name without visible symlink
  resolution, and the temp exemption returns before the resolved `.git` check.
  An innocently named link to an in-project secret or `.git/config` is a
  regression case that must be pinned. Before granting any root, check both the
  supplied spelling and the resolved target against `.git`, secret-shaped, and
  containment refusals; a link resolving outside an allowed root is refused
  unless its actual target is independently authorized. **Audit the pinned-file
  carve-out first:** it lives at the `allowedToEdit` caller, outside
  `unsafePath`, so a caller-level exemption could bypass the hard refusals
  entirely. Establish the order — `hard refusals → root / explicit-root /
  deliberate-file authorization` — and confirm a *read* grant (adding a file to
  chat) is not silently a *write* grant.
- **Resolve at startup, not on every call.** Landlock anchors a rule to the inode
  resolved at installation; re-resolving a configured root on each tool call
  could move the grant to a different location without another trust decision.
  Freeze the resolved roots at startup. **A frozen string is not a frozen
  filesystem object:** a retargeted launch symlink, or a directory replaced at
  the same canonical pathname, can make a frozen string authorize a different
  object; with Landlock off nothing catches it. Specify what happens for
  missing, replaced, and retargeted roots, and validate `ResolveSymlinks` as an
  authorizer (it backs up on any `EvalSymlinks` error, not only a nonexistent
  leaf). Document the residual ancestor race: `unsafePath` resolves a name, then
  `fullPath`/`writeAtomically` resolve it again and open by pathname
  (`apply.go:225-234`), so a concurrent symlink change between them is a
  pre-existing limitation that widened grants amplify. A kernel-grade fix would
  need directory-handle operations, not another string comparison.
- **Reload: startup-only for v1.** Landlock rules cannot enlarge permissions
  mid-session, while the tool layer reads config at call time — honoring a new
  root for edits but not for commands recreates the exact mismatch this feature
  removes. Freeze active grants at startup even without Landlock; `/reload`
  reports that a restart is needed and shows configured vs active grants
  separately.
- **Visibility.** `/sandbox` (or a renamed command) prints the effective
  writable set including explicit roots and whether Landlock is active, so "I
  configured it but the tool still refuses" is diagnosable. It must use the
  *installed* set: `Policy.Granted()` stats paths at call time
  (`policy.go:28-36`), so a naive call could report a directory that appeared
  after startup as granted. The refusal text distinguishes "not authorized",
  "restart required", and (where identifiable) a kernel denial, and names
  `allow_write`.
- **Commit and snapshots.** `git add` cannot stage an out-of-repo path;
  `committablePaths` (`commit.go:166-176`) already drops such paths and reports
  it. So explicit-root writes are writable and snapshottable but excluded from
  the commit. "Not committed" does not mean "not undoable" — but the claim that
  snapshots already work for these paths must be **audited and tested**, not
  assumed: external-only turns; mixed repo/external edits (committing must not
  clear external undo state); save/restart, `/diff` and `/undo`; revoking a grant
  before `/undo`; symlink retargeting between edit and undo; multiple spellings
  resolving to one file; and an allowed root containing another repository (must
  not be implicitly committed there). Snapshot entries should identify the
  destination actually edited.

## What does not change

- Reads remain unconfined (integrity, not confidentiality).
- The environment allowlist (`env_allow`), the shell gate and the check
  allowlist are untouched.
- Snapshots and `/undo` still cover every tool edit; widening the write
  boundary does not remove the review surface, but the surface now includes
  files outside the project.

## Open questions (implementation, not decisions)

1. **Naming.** `allow_write` reads as a verb phrase; `writable` or
   `write_paths` are alternatives. The name must not promise a sandbox.
2. **Is the temp grant folded in or kept as a special case?** Folding it in
   dissolves the special-case branches, but temp can itself hold other working
   trees — a narrow user-selected directory may be safer than all of `/tmp`.
   Keep the absolute-only traversal rule unless the change is explicit and
   tested.
3. **Grant lifecycle, remaining.** `/undo` now refuses a destination whose
   symlink was retargeted or whose `allow_write` grant was revoked
   (`destinationForUndo`), without discarding the undo record. A root *missing
   at startup* gets no Landlock rule (it is monotonic); it is now reported with
   a startup warning — deliberately not a hard error, so a config naming a
   removable drive or NFS mount still starts — and the remedy (create it and
   restart) is documented in `doc/config.md`. Still open: a root *replaced at
   the same canonical pathname* after startup is accepted by string membership
   with Landlock off. That is the remaining frozen-string-vs-object case.
   `/sandbox` was checked and needs no change: `policy.Granted()` is called
   **once** at
   startup (`cmd/strument/main.go`), its slice is stored in `Sandbox.Writable`,
   and `/sandbox` prints that stored slice — there is no fresh stat at display
   time. `TestGrantedMatchesTheRules` pins that `Granted()` agrees with the
   rules `writeRule` actually installed (both reject paths that do not exist).
   The third review raised the fresh-stat possibility without the callers;
   reading them resolved it.
4. **Display names for out-of-root files.** Canonicalization means tool result
   lines show the *resolved* absolute path: a live turn writing to
   `~/.local/state/strument/grant/s2.txt` reported the symlink-resolved
   `~/Private/.local/state/.../s2.txt` (same inode). Decide whether results
   show the caller's spelling with the resolved form as a marker, and how
   `committablePaths`/`GitIgnored` treat an absolute external path. Without
   this, "multiple equal roots" is invisible at the review surface.
5. **Deprecation timeline** for `sandbox_write`.

## Implementation sketch (both stages done)

| step | file |
| --- | --- |
| Add `AllowWrite`, parse `allow_write`, alias `sandbox_write` (per-layer union) | `internal/config/load.go`, `types.go` |
| Merge-block arm + classification + `projectKeyOrder`; **rewrite the `inspect.go` detail to say file tools edit without asking**; one path per line (or "N more") | `internal/config/load.go`, `inspect.go`, `cmd/strument/main.go`, `internal/fixture/projectkeys_test.go` |
| Feed explicit roots to `DefaultWritable` (not its whole derived set to tools) | `cmd/strument/main.go` |
| Define the write-authorization contract: canonical destination for plan→write→snapshot→undo, display path and repo-relative git name derived separately; existing, canonical directory grants active at startup; pins/temp as explicit grant kinds | `internal/coder/apply.go`, `internal/workspace` |
| Wire the write set into `unsafePath` (writes: refuse, hard refusals on raw+resolved names first). **Leave `contain()`'s read policy unchanged** | `internal/coder/apply.go` |
| Feed only explicit directory grants into Landlock's separate policy; specify behavior for missing/replaced/retargeted roots, and undo after revocation | `internal/sandbox`, `cmd/strument/main.go` |
| Freeze active grants at startup; refusal text and `/sandbox` output from the installed set | `cmd/strument/main.go`, `internal/repl/commands.go` |
| Audit/test snapshot + undo + commit behavior for out-of-root paths | `internal/coder/commit.go`, `snapshot.go`, tests |
| Docs: disclosure wording, security policy, the revisit-later condition | `doc/config.md`, `doc/security.md`, `AGENTS.md`, reload section |
| Tests | containment (allow, refuse, symlink escape/retarget, `.git`, secret-shaped, pinned-file), reload asymmetry, snapshot/undo lifecycle, alias merge per layer, guard test, **disclosure text** |

## Review history

Consulted with Sol three times with the running code. Every review's findings
were verified against `apply.go`, `load.go`, `inspect.go`, `writable.go`,
`policy.go`, `policy_linux.go`, `contain.go`, `workspace.go`, `outside.go`,
`commit.go`, `snapshot.go`, `tools.go`, and `projectkeys_test.go`, and folded
into the decisions above.

**First review** (before the RootSet revision) — verdict: sound goal, not ready
as written. Its corrections, all retained: (1) "project replacement is a
narrowing" is **false** — replacement can widen; (2) share explicit grants, not
Landlock's full derived set; (3) edits are unprompted, so the grant must disclose
"without asking" and snapshots are recovery, not prevention; (4) resolved-target
refusals must precede every grant; (5) the `unsafePath`/`fullPath` check-use
race is pre-existing and amplified; (6) the pinned-file carve-out lives at the
caller and needs an order audit; (7) commit exclusion is coherent, snapshot
lifecycle is the real gate; (8) freeze grants at startup rather than documenting
reload divergence; (9) alias union needs a per-layer rule; (10) the guard test
checks syntax, not correct disclosure; (11) temp is precedent for shared inputs,
not proof that broad grants are harmless.

**Second review** (after the RootSet revision) — verdict: improved architecture,
still not ready, because `RootSet.Locate` was being asked to stand in for an
exact-file grant, an inode-backed Landlock rule, and a destination identity. Its
corrections, all retained: (1) Landlock has no privileged project root but its
entries are not interchangeable (ancestry, directory-vs-file rules, missing
entries, `Granted()` statting at call time); (2) identity/authority split is
sound but the new drift is pathname vs object; (3) **"no `(root, rel)` plumbing"
was false** — replaced by the write-authorization contract; (4) share lexical
helpers, not read/write membership — wiring the write set into `contain()` would
have turned a write grant into a read grant; (5) "equal roots" applies only to
eligible directory grants (pins are exact-file, temp has an absolute-input
condition, `writeAtomically` needs parent rights); (6) two first-review
guardrails had been weakened and were restored.

**Third review (implementation scope, before Stage 1)** — verdict: implement v1
without a `RootSet` type, but **do not ship it with the write pipeline
unchanged**; a broad refactor isn't needed, but one authorized destination must
be carried through planning, writing, rollback and undo. Its caveats, all
addressed by Stage 2 unless noted: (1) `tempdir_test.go` proves one absolute
spelling reaches the right file, not `/undo`, alias composition, or
retargeting — authorize the original input, use the canonical destination as
the batch and snapshot key, don't re-resolve on undo, and revalidate undo
against current authority, refusing a changed destination or revoked grant
without discarding the undo record; (2) a slice and a loop are enough, feed both
sides the same eligible canonical directories (not raw `cfg.AllowWrite`), and
define what happens for missing/replaced roots; (3) the per-layer alias merge
is sound, the guard test won't catch a lost empty-list presence flag —
regression case user `sandbox_write = [A]`, trusted project `allow_write = []`
must yield an empty effective list; (4) ship disclosure with enforcement, say
file tools edit **without asking**, Landlock-when-active, and that the project
list replaces and can widen; verify `TrustFiles` records the bytes it inspected;
(5) two release tests — two aliases compose and a later alias retarget cannot
redirect undo; a mixed repo/external edit commits only the repo file and
external undo survives save/restart, with the temp grant unable to make the
test pass with `allow_write` disabled. Sol could not verify snapshot/undo and
startup/reload implementations from the files supplied; those were the audit
targets Stage 2 then read. Its worry that `/sandbox` might re-stat at display
time was checked against the callers and does not apply — see
[Open questions](#open-questions-implementation-not-decisions) item 3. The
residual frozen-string-vs-object and pathname race cases remain there too.

**Decisions made after the reviews**, on the maintainer's external context:
trusted project replacement rather than a user ceiling; no config versioning or
trust-record migration; disclosure on `strument trust` as the gate. Sol could
not verify config/trust callers, edit/pin call sites, snapshot/undo/diff code,
or startup/reload wiring from the files supplied — those remain the
implementation sketch's audit targets, not open design questions.
