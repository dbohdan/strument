# Design note: `allow_write` — one grant, two enforcement points

**Status: draft, not implemented. Reviewed by Sol; the critique and the changes
it prompted are at the end.** Written after a session in which the model had to
copy raw experiment records into `dbohdan/experimental-data`. Adding that
directory to `sandbox_write` let the shell write there but not the `write`,
`edit`, or `commit` tools: those were refused with "path escapes the project
root", so every file had to be written through `bash` heredocs instead.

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

## Proposal

Introduce **`allow_write`**: a list of absolute paths the user explicitly
authorizes as extra writable roots. It is **one configuration input consumed by
two enforcement points**, not one policy that makes them equivalent.

```
                    user's explicit extra roots
                       ├── file-tool authorization (unsafePath)
                       └── Landlock policy construction (DefaultWritable)
```

- **Share the explicit grants, not Landlock's effective writable set.** Sol:
  `DefaultWritable` includes the state directory, the state root, `.git`
  metadata, temp dirs and toolchain caches (`internal/sandbox/writable.go:53-57`)
  — operational grants the process needs, not destinations appropriate for
  unprompted model edits. Handing file tools that whole list would expose
  transcript/undo state, trust records, and executables under cache `bin/`, and
  would conflict with the `.git` refusal. File tools receive
  *project root + temp + deliberate pinned file + the explicit extra roots*,
  each still subject to the hard refusals. Landlock receives its own derived
  set *plus* the explicit roots.
- **`sandbox_write` becomes a deprecated alias**, not a removal. Its value is
  folded into the same logical value. This matters for scope: 13+ experiment
  write-ups name `sandbox_write`; `inspect.go` classifies `hasSandboxWrite`;
  `internal/fixture/projectkeys_test.go` requires every project-settable key to
  appear in the merge block, the classification table and `projectKeyOrder`;
  and existing user configs set it. A hard rename breaks all of them.
  **Per-layer normalization (Sol #9):** parse and validate both spellings in
  each config file, union them *within that file* with either spelling setting
  the presence flag, then apply the user/project authority rule to the single
  logical value. Do not merge the two keys independently across layers: a
  project's `allow_write = []` must not leave a user `sandbox_write` grant
  active by accident.
- **Same validation**: every entry absolute (the existing check at
  `load.go:1134`, whose error explains that a relative path depends on the
  working directory).
- **Trust model — choose honestly (Sol #1).** A project `.strument.star`
  currently *replaces* the user's value (`load.go:639-640`). The first draft
  called this "a narrowing" and recommended keeping it; that is **wrong**.
  Replacement with a different list can *widen* authority (user `["/srv/a"]`,
  project `["/home/user"]`). Two coherent policies, to be decided explicitly:
  (a) **trusted project replacement**, described accurately as capable of
  widening, with a specific disclosure in `strument trust`; or (b) **user
  ceiling**, where project entries must be contained within user-authorized
  roots and cannot enlarge authority. (a) matches today's behavior and is the
  smaller change; (b) is the safer default for a setting that now also grants
  unprompted edits. The note recommends (b) for a first version, or (a) with
  the disclosure rewritten. A migration wrinkle (Sol #10): an already-trusted
  project using `sandbox_write` keeps its content hash but gains direct-edit
  authority on upgrade — decide whether that needs renewed acknowledgment.
- **Disclose what the grant means (Sol #3).** Shell execution is gated;
  `edit`/`write` are **not** individually confirmed (`apply.go:178-188`). So
  widening containment changes the *approval semantics* of existing
  destinations too: an injected `edit` could write to an allowed sibling
  checkout's build script or an executable that runs before review. Snapshots
  are recovery, not prevention. `doc/security.md`, `inspect.go`'s detail line,
  and `strument trust` must say plainly: "the model's file tools may edit these
  paths without asking". Keep reads unconfined (integrity, not
  confidentiality — `doc/config.md:1429`).
- **Hard refusals on raw *and* resolved names, before every grant (Sol #4).**
  Today `secretReason(rel)` checks a lexically normalized name without visible
  symlink resolution, and the temp exemption returns before the resolved `.git`
  check. An innocently named link to an in-project secret or `.git/config` is a
  regression case that must be pinned. Before granting any root, check both the
  supplied spelling and the resolved target against `.git`, secret-shaped, and
  containment refusals; a link resolving outside an allowed root is refused
  unless its actual target is independently authorized. **Audit the pinned-file
  carve-out first (Sol #6):** it lives at the `allowedToEdit` caller, outside
  `unsafePath`, so a caller-level exemption could bypass the hard refusals
  entirely. Establish the real order — `hard refusals → root / explicit-root /
  deliberate-file authorization` — and confirm a *read* grant (adding a file to
  chat) is not silently a *write* grant.
- **Resolve at startup, not on every call (Sol #4, #5).** Landlock anchors a
  rule to the inode resolved at installation; re-resolving a configured root on
  each tool call could move the grant to a different location without another
  trust decision. Freeze the resolved extra roots at startup and use one
  canonical authorized destination throughout planning, writing and snapshot
  recording. Document the residual ancestor race: `unsafePath` resolves a name,
  then `fullPath`/`writeAtomically` resolve it again and open by pathname
  (`apply.go:225-234`), so a concurrent symlink change between them is a
  pre-existing limitation that widened grants make more consequential. A
  kernel-grade fix would need directory-handle operations, not another string
  comparison.
- **Reload (Sol #8): startup-only for a first version.** Landlock rules cannot
  enlarge permissions mid-session, while the tool layer reads config at call
  time — honoring a new root for edits but not for commands recreates the exact
  mismatch this feature removes. Freeze active grants at startup even without
  Landlock; `/reload` reports that a restart is needed and shows configured vs
  active grants separately. Documentation alone is weaker than avoiding the
  asymmetry.
- **Visibility.** `/sandbox` (or a renamed command) prints the effective
  writable set including explicit roots and whether Landlock is active, so "I
  configured it but the tool still refuses" is diagnosable. The refusal text
  distinguishes "not authorized", "restart required", and (where identifiable)
  a kernel denial, and names `allow_write`.
- **Commit and snapshots (Sol #7).** `git add` cannot stage an out-of-repo
  path; `commit.go:166-170` already drops such paths from the turn commit and
  reports it. So explicit-root writes are writable and snapshottable but
  excluded from the commit. "Not committed" does not mean "not undoable" — but
  the note's claim that snapshots already work for these paths must be
  **audited and tested**, not assumed: external-only turns; mixed repo/external
  edits (committing must not clear external undo state); save/restart, `/diff`
  and `/undo`; revoking a grant before `/undo`; symlink retargeting between edit
  and undo; multiple spellings resolving to one file; and an allowed root
  containing another repository (must not be implicitly committed there).
  Snapshot entries should identify the destination actually edited.

## What does not change

- Reads remain unconfined (integrity, not confidentiality).
- The environment allowlist (`env_allow`), the shell gate and the check
  allowlist are untouched.
- Snapshots and `/undo` still cover every tool edit; widening the write
  boundary does not remove the review surface, but the surface now includes
  files outside the project.

## Open questions

1. **Trust model**: (a) trusted replacement with an honest disclosure, or
   (b) user ceiling? This is the largest decision and the first draft got it
   wrong.
2. **Naming.** `allow_write` reads as a verb phrase; `writable` or
   `write_paths` are alternatives. The name must not promise a sandbox.
3. **Is the temp grant folded in or kept as a special case?** Folding it in
   gives one rule (recommended), but temp is conventional and can itself hold
   other working trees — a narrow user-selected directory may be safer than
   all of `/tmp` (Sol #11). Keep the absolute-only traversal rule unless the
   change is explicit and tested.
4. **Deprecation timeline** for `sandbox_write`, and whether an existing trust
   grant needs re-acknowledgment when its meaning widens.

## Implementation sketch (not started)

| step | file |
| --- | --- |
| Add `AllowWrite`, parse `allow_write`, alias `sandbox_write` (per-layer union) | `internal/config/load.go`, `types.go` |
| Merge-block arm + classification + `projectKeyOrder` + honest trust detail | `internal/config/load.go`, `inspect.go`, `internal/fixture/projectkeys_test.go` |
| Feed explicit roots to `DefaultWritable` (not its whole derived set to tools) | `cmd/strument/main.go` |
| Shared path-authorization component: canonical destination, hard refusals on raw+resolved names, explicit grant provenance; wire into `unsafePath`/`allowedToEdit` | `internal/coder/apply.go`, `internal/workspace` |
| Freeze active grants at startup; refusal text and `/sandbox` output | `cmd/strument/main.go`, `internal/repl/commands.go` |
| Audit/test snapshot + undo + commit behavior for out-of-root paths | `internal/coder/commit.go`, `snapshot.go`, tests |
| Docs | `doc/config.md`, `doc/security.md`, `AGENTS.md`, reload section |
| Tests | containment (allow, refuse, symlink escape/retarget, `.git`, secret-shaped, pinned-file), reload asymmetry, snapshot/undo lifecycle, alias merge per layer, guard test |

## Sol's critique

Consulted with `doc/allow-write-design.md` plus `apply.go`, `load.go`,
`inspect.go`, `writable.go`, `projectkeys_test.go`, `config.md` and `AGENTS.md`.
Verdict: **the usability goal is sound, but the draft is not ready to implement
as written** — a shared list of explicitly authorized roots is reasonable, but
it must not mean sharing Landlock's entire effective writable set with the file
tools, and the two mechanisms cannot be made equivalent. Blockers found, all
verified against the code and folded into the revision above:

1. **"Project replacement is a narrowing" is false** (`load.go:639-640`):
   replacing a list with a different one can widen it. Now an explicit choice
   between trusted replacement and a user ceiling. *This was the biggest error.*
2. **Share explicit grants, not Landlock's full set** (`writable.go:53-57`):
   state/undo/trust records, `.git` metadata and cache executables are process
   grants, not edit destinations. Reframed as one config input, two consumers.
3. **Approval semantics change**: edits are not prompted (`apply.go:178-188`),
   so the grant must disclose "file tools may edit these paths without asking";
   snapshots are recovery, not prevention of execution.
4. **Resolved-target refusals** must precede every grant, for both raw and
   resolved names; a symlinked allowed root must be frozen at startup, not
   re-resolved per call (avoids a silent grant move and matches Landlock).
5. **Check/use race**: `unsafePath` and `fullPath`/`writeAtomically` resolve by
   name at different times — a pre-existing limitation that widened grants
   amplify; use one canonical destination and document the residual race.
6. **Pinned-file carve-out lives at the caller**, outside `unsafePath`; audit
   its authorization order before adding another grant source, and confirm a
   read grant is not a write grant.
7. **Commit exclusion is coherent, snapshot lifecycle is the real gate**:
   "not committed" ≠ "not undoable"; audit and test external-only turns, mixed
   edits, restart, `/diff`, `/undo`, grant revocation, symlink retargeting.
8. **Reload divergence is real**: freeze active grants at startup; documenting
   the asymmetry is weaker than avoiding it.
9. **Alias union needs a per-layer rule** so a project's empty `allow_write`
   cannot leave a user `sandbox_write` grant active.
10. **The guard test checks syntax, not correct disclosure or merge semantics**;
    add behavioral inspection/merge tests, and decide the migration case where
    an existing trust hash gains wider meaning.
11. **Temp is precedent for shared inputs, not proof that broad grants are
    harmless**; a narrow user directory can be safer than all of `/tmp`.

Sol's recommended shape, adopted here: one *extra-root* setting with a
deprecated spelling; one logical config value normalized per layer; a shared
path-authorization component for file tools with hard refusals first; process
operational grants kept separate; active grants frozen at startup; and external
snapshot correctness as a release gate. Sol noted it could not verify the tool
authorization callers, workspace helpers, commit/snapshot/undo code, and
startup/reload wiring from the files supplied — those are exactly the pieces the
implementation sketch flags for audit.
