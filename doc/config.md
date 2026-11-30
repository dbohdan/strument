# Configuring Strument

Strument reads its configuration from a [Starlark] file, `config.star` (by
default `$XDG_CONFIG_HOME/strument/config.star`, i.e.
`~/.config/strument/config.star`; `--config <path>` names another file for one
run, before or after the subcommand, for every command and for `/reload`).
Starlark is a small, sandboxed dialect
of Python, so its syntax will be familiar if you know Python. Strument exposes a
small set of configuration functions and values; a config file uses them to
build provider and model objects and assigns them to a few top-level names. For
the specifics see the [language spec][Starlark] and Laurent Le Brun's [overview
of Starlark][overview].

[Starlark]: https://starlark-lang.org/
[overview]: https://laurent.le-brun.eu/blog/an-overview-of-starlark

A complete, worked example — providers, model factories, aliases,
`with_extra_params` — lives in the [README](../README.md#configuration). This
document is the reference for the built-ins that example uses.

## Top-level names

The loader reads these module-level variables after running your file:

| name | type | meaning |
| --- | --- | --- |
| `models` | dict | Maps an **alias** (string) to a `model()`. Required, non-empty. |
| `default` | string | The alias used when none is given on the command line. Required; must be a key of `models`. |
| `proxy` | string | Optional. A global SOCKS5 proxy URL — the fallback for providers that set none, and the proxy for `strument model-config`, built-in scraping, and search. |
| `scraper` | list of strings | Optional. An external command (argv) run to fetch pages instead of the built-in HTTP scraper — the opt-in path for JavaScript-rendered pages. See below. |
| `check` | dict of string to list of strings | Optional. Named verification commands (argv) the model may run without confirmation. See below. |
| `shell_timeout` | non-negative integer | Optional. Maximum seconds for a model-caused command; `0` means unlimited. Default 120. See below. |
| `retry_timeout` | positive integer | Optional. Seconds a turn may spend waiting to retry a failed request before giving up. Default 60. See below. |
| `env_set` | dict of string to string | Optional. Environment variables set in Strument's process and inherited by subprocesses. See below. |
| `check_auto` | list of strings | Optional. Names of `check` entries Strument runs itself at the end of a turn that changed files. See below. |
| `reasoning_display` | `"full"`, a number, or `"off"` | Optional. How much of the model's thinking to show. Default `"full"`. See below. |
| `max_steps` | positive integer | Optional. Work-step budget per turn before the "Keep going?" checkpoint. Default 25. See below. |
| `max_error_reflections` | positive integer | Optional. Error-reflection budget per turn. Default 3. See below. |
| `max_undo_turns` | positive integer | Optional. How many turns of file contents are kept for `/undo`. Default 20. See below. |
| `webfetch_allow` | list of strings | Optional. Host or host:port entries the `webfetch` tool may fetch without asking. See below. |
| `websearch` | `search()` | Optional. The search backend for the `websearch` tool. Unset means no search tool. See below. |
| `consult_models` | dict of string to string | Optional. Model aliases the `consult` tool may ask, each with what to consult it for. Unset means no consult tool. See below. |
| `loop_detection` | boolean | Optional. Stop a reply that has begun repeating itself. Default `True`. See below. |
| `language_parser` | boolean | Optional. The tree-sitter parser behind `symbol`, `/symbol`, and the after-edit parse check. Default `True`. See below. |
| `shell` | boolean | Optional. Offer the model the `bash` tool. Default `True`. See below. |
| `commits` | boolean | Optional. Whether the model's `commit` tool commits. Default `True`. See below. |
| `git_sign` | boolean or string | Optional. Sign the model's commits with `git commit -S`. `True` signs with the default key; a key-id string signs with that key. Default `False`. See below. |
| `secret_files_add` | list of strings | Optional. More gitignore-style patterns for files the model may not read or edit. A project's are added to the user's. See below. |
| `secret_files_exempt` | list of strings | Optional. Patterns taken back from the secret-file list. User config only. See below. |
| `env_allow` | list of strings | Optional. Environment variable names passed to model-run commands on top of the built-in allowlist. See below. |
| `auto_approve` | list of strings | Optional. Prompts approved automatically, the standing form of `--yes`. See below. |
| `approve_model` | `decision_model()` or `None` | Optional. A decision model asked before a shell command's prompt is shown; it runs commands it rates safe. Default unset. See below. |
| `sandbox` | `"landlock"` or `""` | Optional. Confinement mechanism. Defaults to `"landlock"` on Linux and `""` (off) elsewhere. See below. |
| `allow_write` | list of strings | Optional. Absolute paths the model's commands and file tools may write to on top of the derived set (`sandbox_write` is a deprecated alias). See below. |
| `system_prompt` | string | Optional. Replaces the built-in system prompt's instructions, verbatim. See below. |

Other top-level names are not treated as settings. You can use them for helper
functions and intermediate values.

### `scraper`

When set, `scraper` is an argv list whose command replaces the built-in HTTP
fetcher; `%s` in any element is substituted with the URL (if no element has
`%s`, the URL is appended). Strument runs the command without a shell, so shell
metacharacters in the URL are not interpreted. It treats stdout as HTML and
converts it to markdown exactly as it does a fetched page. This is the way to
read JavaScript-rendered pages without bundling a browser: point it at a
headless one.

```python
scraper = ["chromium", "--headless=new", "--dump-dom", "%s"]
```

Unset, the built-in HTTP scraper is used (the default). The global `proxy` does
**not** apply to a `scraper` command; the command handles its own networking.

Both fetchers serve `/web` and the `webfetch` tool, and both honor a URL
fragment: `…/page#section` returns that section rather than the whole page. The
external command is a subprocess that a model can cause to run, so it uses the
[environment allowlist](#env_allow) and is blocked when a required sandbox is
not enforcing. A user-requested fetch uses the same command but is not blocked by
that model-execution check. The built-in fetcher spawns no subprocess and is not
gated that way.

### Per-project state

Strument keeps one directory per project under
`$XDG_STATE_HOME/strument/projects/<basename>-<hash>/`, where the hash is the
first 8 hex characters of the SHA-256 of the project root's absolute path:

```
projects/myproj-9428ba2d/
    root            the absolute path this directory belongs to
    current         the session a restart picks up
    input.txt       the REPL's input history (owner-only, like ~/.bash_history)
    cost.jsonl      one line per turn: session, tokens, cost, t/s, steps, files
    blobs/          stored tool output of 1 KiB or more, named by its SHA-256
    sessions/<name>/    one directory per session
        log/        the session record, one JSON Lines file per run
        resume.json the model alias, so a restart costs no retyping
        undo.json   file contents to step back through
```

Beside `projects/` sits a per-provider usage store:

```
usage/
    <provider>.jsonl    one line per turn: model, tokens, cache, cost
```

### `strument usage`

`strument usage [<provider>]` reports token and cost usage per provider —
`usage all` for every provider that has a ledger, and no argument for the
default model's provider. `/usage [<provider>]` prints the same report in the
REPL, defaulting to the live model's provider, so after `/model` it follows
the switch.

The report shows three rolling windows — **last 24 hours, last 7 days, last
30 days**. They are rolling, not calendar: "last 24 hours" means the previous
24 hours from the moment the report runs, and the header says so. That makes
the windows independent of time zones and nested within each other; it also
means the totals will not match a provider's calendar-billed invoice, which
is a different question, not a discrepancy. The raw rows keep their
timestamps, so a calendar question stays answerable from the files.

The files are appended, never rewritten: one line per turn under
`$XDG_STATE_HOME/strument/usage/<provider>.jsonl`, filed under the provider's
configured `name=` (its adapter when unnamed). A turn the provider reported no
cost for counts its tokens but is footnoted rather than summed as $0, and a
turn whose cost was estimated locally is marked as such. There is no pruning
policy to get wrong: about a hundred bytes a turn, under a megabyte a year of
heavy use.

`strument history path` prints the newest record segment and `strument history
edit` opens it; `strument history markdown` prints the session as markdown, and
takes `-t <n>` for the last *n* turns. A directory written by an older version
also holds a `transcript.md`; nothing writes one now, and nothing deletes it
either. The `root` file records the project path associated with the state
directory. The directory is created with mode `0700` and its files with mode
`0600`, because the record holds whatever the model read out of the project.

The project, for this purpose, is the **git worktree root** wherever there is
one, and the working directory otherwise. That holds from any subdirectory, and
it does not change under `--no-git`: that flag says how a turn is committed, not
which project you are in, so one repository keeps one directory however you
launch Strument in it.

There is no override for any of this. `history_file` used to move the
transcript; the transcript is now derived from the session record rather than
written, and a key that pointed one file somewhere else while the rest of a
session's state stayed put was never a whole answer. A config that still sets
it is not an error — it is simply an unused variable, like any other name a
Starlark file defines.

### `proxy`

A SOCKS5 proxy URL for networks that can't reach a provider directly —
`socks5://host:1080`, or `socks5h://` to resolve DNS at the proxy. Only those two
schemes are supported.

```python
proxy = "socks5://127.0.0.1:1080"
```

At the top level it is the default for every provider that doesn't set its own.
It also applies to `strument model-config`'s catalog fetch, the built-in URL
scraper, and the configured search backend. An external `scraper` command does
its own networking and does not use this proxy.

A `proxy` on a `provider()` call overrides it for that provider, and
`proxy="direct"` opts a provider out entirely — the case for a LAN-local model
server when the proxy exists only for external traffic:

```python
openrouter = provider(
    "openrouter",
    api_key=env("OPENROUTER_API_KEY"),
    proxy="socks5://127.0.0.1:1080",
)
local_llm = provider("openai", base_url="http://localhost:8000/v1", proxy="direct")
```

Credentials go in the URL (`socks5://user:pass@host:1080`); keep them out of the
file with `proxy=env("STRUMENT_PROXY")`, exactly as with `api_key`. The URL is
resolved and validated at load, so a malformed one fails at startup rather than
on the first request.

### `check`

`check` names the commands that check your project — tests, a linter, a build.
Each value is an argv list, run without a shell.

```python
check = {
    "lint": ["golangci-lint", "run"],
    "test": ["go", "test", "./..."],
}
```

The model calls the `check` tool with a configured name, such as
`check("lint")`. Strument runs the corresponding argv without a confirmation
prompt; the model cannot supply extra arguments through this tool. Checks still
execute project code, so a fixed argv does not make them safe to run blindly.

Declared order matters. `check()` with no name runs every verification command in order and
stops at the first failure, so put the fast ones first. `check("test")` runs
just that one.

A project's `.strument.star` **replaces** your `check` entirely, like every
other key a project can set. A project that names no checks and sets `check`
has none.

```python
# .strument.star — this project's checks, and only these.
check = {"test": ["go", "test", "-race", "./..."]}
```

To keep the standard ones and add to them, call `project_checks()` yourself.
It is available in both configs and always resolves against the project that
was opened:

```python
check = dict(project_checks(), lint = ["golangci-lint", "run", "--fast"])
```

A project's `check` dictionary replaces the user's dictionary. To include
detected checks and add your own, use `dict(project_checks(), ...)`.

A project config cannot read your `check` or any other user setting.
`check = dict(check, ...)` fails with "global variable check referenced before
assignment", so use `project_checks()` when extending the detected checks.

Unset, no `check` tool is offered and every command goes through `bash` and its
confirmation prompt.

An exact-match `bash` command also skips the confirmation prompt because the
command is already approved through `check`. The command must match one of the
configured argv entries verbatim.

Verbatim is strict. The command must be a single simple command of bare words:
no pipelines, `;`, `&&`, redirections, backgrounding, leading assignments, or
expansions of any kind — and no quoting, so a verification command like
`["pytest", "-k", "not slow"]` can never match and always asks. Anything that is
not an exact match simply gets the ordinary prompt, so the failure direction is
an extra question rather than a command you did not approve. On a match Strument
runs the argv from this file, never the model's string, so what runs is
certainly what was compared.

### Language support

The table lists the ecosystems used by `project_checks()` and the writable
toolchain paths used by the sandbox. The two features use the same list so that
detected checks have the paths they need.

| Ecosystem | Marker | Checks | Writable paths |
| --- | --- | --- | --- |
| Go | `go.mod` | `go-vet`, `go-test`, `go-fmt` (not on Windows; fails listing files `gofmt` would change) | `GOCACHE`, `GOMODCACHE`, subdirectories of `GOPATH` |
| Rust | `Cargo.toml` | `cargo-check`, `cargo-test` | subdirectories of `CARGO_HOME`, `RUSTUP_HOME` |
| Python | `pyproject.toml`, `pytest.ini`, `tox.ini`, or `setup.cfg` declaring pytest | `py-test`, plus `py-test-uv` / `py-test-poetry` when `uv.lock` / `poetry.lock` is present | `PIP_CACHE_DIR`, `UV_CACHE_DIR`, `POETRY_CACHE_DIR` |
| Node | `package.json` with a `test` script | `node-test` (`npm`/`pnpm`/`yarn`/`bun` per the lockfile) | `npm_config_cache`, `YARN_CACHE_FOLDER`, subdirectories of `PNPM_HOME`, `BUN_INSTALL`, `~/.yarn` |
| Deno | `deno.json`/`deno.jsonc` | `deno-check`, `deno-test` | `DENO_DIR`, subdirectories of `DENO_INSTALL_ROOT` |
| Java (Maven) | `pom.xml` | `mvn-test` | `~/.m2` |
| Java (Gradle) | `gradlew` | `gradle-test` | `GRADLE_USER_HOME` |
| .NET | `*.sln`/`*.csproj` | `dotnet-build`, `dotnet-test` | `NUGET_PACKAGES`, subdirectories of `DOTNET_CLI_HOME` |
| PHP | `composer.json` with a `test` script | `php-test` | `COMPOSER_HOME`, `COMPOSER_CACHE_DIR` |
| Ruby | `Gemfile` naming rspec, plus `spec/` | `rspec` | subdirectories of `GEM_HOME`, `BUNDLE_USER_HOME` |
| Elixir | `mix.exs` | `mix-compile`, `mix-test` | `MIX_HOME`, `HEX_HOME` |
| Crystal | `shard.yml` plus `spec/` | `crystal-spec` | `SHARDS_CACHE_PATH` |
| Haskell | `*.cabal`/`cabal.project`, or `stack.yaml` | `cabal-build`/`cabal-test`, or `stack-test` | `STACK_ROOT`, subdirectories of `CABAL_DIR` |
| Swift | `Package.swift` | `swift-build`, `swift-test` | `~/.swiftpm`, and `~/Library/Caches/org.swift.swiftpm` on macOS |
| Gleam | `gleam.toml` | `gleam-check`, `gleam-test` | — (uses `XDG_CACHE_HOME`) |
| OCaml | `dune-project` | `dune-build`, `dune-test` | `OPAMROOT` |
| D | `dub.json`/`dub.sdl` | `dub-test` | `DUB_HOME` |
| Dart | `pubspec.yaml` plus `test/` | `dart-test`, or `flutter-test` for a Flutter package | `PUB_CACHE` |
| Racket | `info.rkt` | `raco-test` | `~/.local/share/racket` |
| Clojure | `project.clj` | `lein-test` | `~/.lein`, `~/.m2` |
| Solidity | `foundry.toml` | `forge-build`, `forge-test` | subdirectories of `FOUNDRY_DIR` |
| Lua | `.busted`, a `*.rockspec` with a test section, `.luacheckrc`, `selene.toml` | `busted` or `luarocks-test`; `luacheck`; `selene` | `~/.luarocks` |
| Bats | `*.bats` under `test/` or `tests/` | `bats` | — |
| Emacs Lisp | `Eldev` | `eldev-test` | `~/.eldev` |
| R | `DESCRIPTION` plus `tests/testthat/` | `r-test` | `R_LIBS_USER` |
| Task runners | `Makefile`, `Taskfile.yml`, `justfile`, or a mise config with a `lint`/`check`/`test` target | `make-*`, `task-*`, `just-*`, `mise-*` | — |
| Version managers | — | — | subdirectories of `PYENV_ROOT`, `MISE_DATA_DIR`; `MISE_CACHE_DIR` |

Every path is read from that ecosystem's own environment variable, falling back
to the conventional location, so relocating a cache moves what the sandbox
grants. `XDG_CACHE_HOME` (default `~/.cache`) is granted for everyone, which is
where most of these default anyway — Go's build cache, pip, uv, Deno, Yarn 1,
composer's cache and Crystal's shards all land there, so their variables above
matter only when someone has moved them.

Task runners have no cache directories of their own. They run whatever your
project told them to, and that command's ecosystem supplies the paths. mise is in
that row for its tasks — `[tasks.test]` or a `test` key under `[tasks]`, in any
of the config files mise reads — and in the row below for the toolchains it
installs.

Version managers do not provide checks, but their toolchains have to be writable
or the first build after an install fails. **A `shims` directory is never
granted**, whether or not it is on `PATH` when Strument starts. Both pyenv and mise
resolve every command through one, so a writable `shims` would let a model-run
command replace the interpreter that every later shell finds. The writable paths
are where the toolchains themselves live — `versions/`, `installs/`, and
`downloads/`.

**"Subdirectories of"** is not a shorthand. Several toolchains keep a cache and
an executable directory side by side — `~/.cargo` holds `bin/` next to
`registry/`, `~/.bun` holds `bin/` next to `install/`, and pnpm keeps its store
*inside* the directory that is on `PATH`. Granting the root would hand over the
executables, so their contents are granted one subdirectory at a time, minus
anything on `PATH`. `~/go/pkg` is writable; `~/go/bin` is not.

If the required cache subdirectories do not exist when Strument starts, they
cannot be included in the sandbox's writable set. Create the directories and
restart Strument, or add the existing path to `allow_write`.

### `project_checks()`

`project_checks()` detects a project's usual checks from its marker files, so
you don't have to write a `check` dict for every repository:

```python
check = project_checks()
```

It is opt-in: nothing happens because a file is on disk, only because you wrote
this. Names are always prefixed with the ecosystem — `go-test`, `node-test`,
`make-test` — so a polyglot repository keeps both suites instead of one quietly
losing to the other. Extend and drop with ordinary dict operations:

```python
check = dict(project_checks(), lint=["golangci-lint", "run"])
```

The root it looks in is the *project's*, not the config file's, so this works in
your user config as well as in a `.strument.star` — write it once and every
project you open gets its own checks.

The ecosystems, their markers, and the paths the sandbox grants each one are
listed under [Language support](#language-support).

Two rules decide what is on that list. Only commands the marker's own toolchain
ships, or ones your project's config names: `go vet` comes with Go, but pytest
does not come with Python, so it appears only where your config declares it. And
where the command runs a target you defined — `make`, `task`, `just`, `npm`,
`composer` — the target has to actually exist, or a detected check would just be
a command that fails for reasons unrelated to your code.

The Python check gets one more gate, in the same spirit: `py-test-uv` and
`py-test-poetry` appear only when `uv.lock` or `poetry.lock` is on disk, the way
the node check reads the lockfile to pick its package manager. `uv run pytest`
on a project that never installed uv would fail for a reason having nothing to
do with your code.

Checks execute project code: `npm test` runs whatever `package.json` says,
`make test` runs your Makefile, and `cargo test` compiles and runs your crate.
Review detected checks before using them in an unfamiliar repository. Every
check's argv is printed when it runs.

### `check_auto`

`check_auto` lists the verification commands Strument runs *itself*, without being asked, at
the end of a turn that changed files.

```python
check_auto = ["lint", "test"]
```

The names must be keys of `check`; a name that isn't fails at load, so a typo
can't leave you believing the project is checked when nothing runs.

Use `check_auto` to run the same checks after every editing turn, regardless of
which checks the model chooses to run itself.

When a check fails, the output goes back to the model and it keeps working in
the same turn. That repeats at most three times before Strument stops and hands
back to you — a model that can't get the checks green should not spend your
budget trying.

Order is the order you write here, stopping at the first failure, which is the
same rule `check` follows: verification commands run in the order they are listed, wherever
they are listed. Nothing runs after a turn that only read files, or under
`--dry-run`, since no edit lands. The `check` tool stays available either way,
so the model can still check something mid-turn.

### `--continue` / `-c`

`--continue` restores the session's conversation from its record, compacting it
first if it is already too big to send. Without it, a session starts with an
empty conversation. It does nothing when history is disabled or the session has
no record. See [`history.md`](history.md#sessions); for why restoring replaced
regenerated notes as the way to resume, see [`sessions.md`](sessions.md).

### `reasoning_display`

How much of the model's thinking to show, in both the interactive REPL and
`--prompt` script mode:

```python
reasoning_display = "full"   # the default: all of it
reasoning_display = 10       # the first 10 lines, then "… N more lines of thinking …"
reasoning_display = "off"    # none of it
reasoning_display = 0        # the same as "off"
```

`"full"` is the default because a terminal transcript has no way to unfold what
it hid. Showing less makes the transcript incomplete, which is a thing to
choose rather than to inherit.

A number keeps the **first** lines of the thinking block.

Start with 10 and adjust it to suit your preferred output length.

**`"off"` hides the thinking; it does not stop the model producing it.**
Reasoning tokens are billed whether or not they are shown. To stop paying for
them, set `reasoning="off"` on the model instead — that changes the request,
where this changes only the screen. Keeping them apart matters: otherwise a
project's `.strument.star` could change what a turn costs by way of a display
preference.

### `max_undo_turns`

How many turns of file contents Strument keeps — the record `/undo` restores
from.

```python
max_undo_turns = 20    # the default
max_undo_turns = 50    # a longer tail, at the cost of memory
max_undo_turns = 5     # for a session editing very large files
```

The setting governs both the stack held in the session and the one saved under
the state directory, so the distance is the same whether or not Strument has
been restarted since. Lowering it on `/reload` takes effect immediately rather
than after enough turns have passed to squeeze the older ones out.

It is the limit on `/undo` inside a git repository too. Each turn on the stack
records the commits made during it, and `/undo` restores the turn's files and
takes those commits off the branch — when they are still the newest on it,
unpushed and not merges, and the files only git touched are clean.

Raising it costs memory. A turn holds the full contents of every file it
touched, twice — before and after — so the stack's size is the depth times what
a turn edits. Four hundred turns rewriting a 40 KB file hold 32 MB unbounded;
the default holds 1.6 MB. The saved copy has its own byte cap that is not
configurable, so a large value is paid for in the session rather than on disk.

### `max_steps`

The number of work steps the model can take in one turn before Strument pauses
and asks whether to keep going.

```python
max_steps = 25    # the default
max_steps = 50    # for long refactors
max_steps = 10    # for tighter control
```

Each step is the model reading a tool result and carrying on — ordinary
progress. When the limit is reached, Strument prints a summary (steps taken,
files edited, and optionally cost) and prompts **"Keep going?"**. Answering yes
resets the counter and buys another batch; answering no ends the turn with the
work so far already applied and committed.

The user can continue after the checkpoint. Set the value higher for deliberate
long refactors or lower for more frequent check-ins.

### `max_error_reflections`

The number of times the model can recover from its own errors in one turn
before Strument stops and hands back to the user.

```python
max_error_reflections = 3    # the default
max_error_reflections = 5    # for models that need more retries
```

An error reflection is the model reacting to a tool failure — for example, an
`old_string` that did not match or a bad shell command — and trying again. Error
reflections count against `max_error_reflections`; ordinary tool results count
against `max_steps`.

### `webfetch_allow`

Host or host:port entries the `webfetch` tool may fetch without asking you first.

```python
webfetch_allow = [
    "docs.python.org",   # https://docs.python.org/... and http://, nothing else
    "pkg.go.dev",
    "localhost:3000",    # the dev server, and not whatever is on :8080
]
```

**An entry is a host or host:port approval, not a URL** — it has no scheme or
path. A URL written here is refused at load rather than left to never match.

Matching is exact, and it includes the **port**. An entry without one covers the
default ports, 80 and 443; `localhost:3000` covers only that port. This is useful
on localhost, where a dev server and another service may use different ports, and
it is why `webfetch_allow = ["localhost"]` does not admit `localhost:8080`. To
restrict approval to the HTTPS default port, write `example.com:443`; the
scheme is still determined by the fetched URL.

Subdomains are not covered. `example.com` does not admit `docs.example.com`,
and there is no wildcard. On `*.github.io`, `*.pages.dev`, and
`*.s3.amazonaws.com` the subdomain is whoever signed up, so a rule that
admitted them would approve hosts you did not specify.

This setting controls which fetches skip the prompt; it is not a network
boundary. `bash` can `curl` anywhere, and the sandbox confines the filesystem
rather than the network. Automatically approved fetches still print their
purpose and URL.

A trusted project config replaces the user's list rather than adding to it.
This setting controls which hosts stop being asked about, so merging the lists
would only widen the approval.

#### Local addresses

A fetch nobody saw approved does not reach a **local address**: loopback,
private networks, link-local (where cloud metadata services such as
`169.254.169.254` live), carrier-grade NAT, and unique-local IPv6. That covers
fetches approved by `--yes webfetch` or `auto_approve`, by an earlier `a`
answer, and redirects followed on the strength of either. Such a fetch asks
again, naming the address, and no `--yes` answers that question. With no one
at a terminal it is declined, and the model is told to use `webfetch_allow`.

A local address is fine without a second question when:

- `webfetch_allow` names the origin, as `localhost:3000` does above;
- you approved this fetch at its own prompt, having seen the URL;
- you answered `a` for an origin that is local as written, such as
  `localhost:3000` or `127.0.0.1:8080`. An `a` for a name that turned out to
  resolve locally does not count, because the prompt never showed that.

The address checked is the one actually connected to, so a name that answers
differently between the check and the connection is caught. Behind a proxy
the proxy resolves the name; Strument checks its own lookup of the name and
never refuses the proxy itself. A `scraper` command does its own networking
and is not checked.

#### Approving a host without editing the config

Answering `a` at a fetch prompt approves that host for the rest of the run.
Use `/web` to inspect the run's grants and revoke them:

| Command | What it does |
| --- | --- |
| `/web` | List what may be fetched unasked: the config's entries and this run's grants, kept apart |
| `/web allow <host[:port]>` | Approve a host for the run without waiting to be asked |
| `/web drop <host[:port]>` | Withdraw one session grant |
| `/web reset` | Withdraw all of them |
| `/reset` | Withdraws them too, along with the history |

`/web allow` expands an entry exactly as the config does, so a bare host grants
both default ports. Nothing here writes to `config.star`; use
`webfetch_allow` for a persistent approval.

`/clear` starts a fresh conversation in the current session, preserving
session grants. See [sessions](sessions.md#clearing-resetting-and-rewinding).

Automatically approved fetches still print their purpose and URL.

### `websearch`

A search backend for the `websearch` tool. Unset by default, and the tool is not
offered at all without it.

There are three backends. SearXNG requires an instance configured for JSON
responses. AnySearch and Exa are hosted, so there is nothing to run, but both
send your queries to a third party.

```python
websearch = search("searxng", url="http://localhost:8888")   # yours to run
websearch = search("anysearch")                              # nothing to run
websearch = search("anysearch", api_key=env("ANYSEARCH_API_KEY"))
websearch = search("exa", api_key=env("EXA_API_KEY"))
```

**SearXNG** is self-hosted: you choose the instance, engines, and policy, and
no API key is required. The instance must be configured to return JSON.

**AnySearch** is hosted. `search("anysearch")` works without a key at a lower
rate limit and works better with one.

**Exa** is hosted and searches its own index rather than federating other
engines, so a key is required — there is no anonymous tier, and `search("exa")`
without `api_key=` is refused at load. Its results carry the opening of the
indexed page rather than a search-engine snippet: more text than a snippet, and
less targeted, since it is the top of the document rather than the part matching
your query. Strument asks Exa for its `fast` search type rather than its default
`auto`, which is not a tuning preference — see the note below.

#### Why Exa is asked for `fast`

Exa's default search type is `auto`. Measured over 45 developer queries on
2026-09-18, `auto` returned a bare origin in place of the page's URL in 79 of
450 results (18%), across 33 of the 45 queries: a title from a real deep page
beside a URL that was only the site root. The title is not stale — fetching the
page that `fast` returns for the identical title shows the live `<title>` is the
same string — so the URL is the field that is wrong. `fast` did it once in 450.

That matters here more than it would elsewhere, because a search result's URL is
what the model hands to `webfetch` next. A wrong one sends it to a homepage,
where it finds plausible text and never learns it missed. The failure is silent,
which is the kind this harness cannot catch for you.

So the search type is not configurable: `auto` is measurably wrong for this use
and you would have no way to know. This has been reported to Exa, and the choice
is worth revisiting when they answer.

The rest of this section describes SearXNG, since neither hosted backend needs
setup.

**Your instance must have JSON turned on.** SearXNG ships `formats: [html]`, so
a fresh instance answers `403` until an admin opts in:

```yaml
search:
  formats:
    - html
    - json
```

A **403** usually means that JSON is not enabled; a **429** can come from the
limiter plugin; and a **200** response containing HTML may be a bot check or
login page. `websearch` reports these failures rather than treating them as
search results.

`script/searxng-probe.py` checks an instance against everything the tool
assumes, and prints what it observed:

```sh
python3 script/searxng-probe.py http://localhost:8888
```

**`proxy`** works as it does on `provider()`: a `socks5://` URL, or `"direct"`
to opt out of a global `proxy`. `"direct"` is the case that matters here — an
instance on localhost or the LAN has no business being reached through a proxy
you configured for external traffic.

The model is asked before the first search of a turn, and an `a` answer covers
the rest of that turn. `webfetch` instead asks per origin because the model
chooses the destination, while the search destination is fixed in the config.
`--yes websearch` approves searches without approving the shell. Every query is
printed whether or not it was asked about.

**A degraded search is reported.** SearXNG reports which of its engines
failed, and failures can occur during normal use. `websearch` includes that
information when it returns no results, so an engine failure is not confused
with a query for which nothing was found.

**Search results are not fetchable without asking.** A URL from a result still
goes through `webfetch`'s own per-origin prompt. What ranks for a query is
something a stranger can influence, so the two permissions stay separate.

### `consult_models`

The models the `consult` tool may ask, each with what it is for. Unset by
default, and the tool is not offered without it.

```python
models = {
    "mimo": model(openrouter, "xiaomi/mimo-v2.6-flash"),
    "terra": flex(model(openrouter, "openai/gpt-6.1-terra")),
}
consult_models = {"terra": "documentation and user-facing prose"}
```

Each key must be an alias in `models`, so the provider, reasoning level and
pricing are set once, where the model is defined. Each value is required: it is
written into the tool's description, and it is the only thing the asking model
has to decide by. An alias says which model; the purpose says when to reach
for it.

The tool sends the consulted model one message: a fixed introduction, the
files the asking model named, read by Strument and included whole, and the
question last. Nothing else goes with it: no system prompt, no tools, none of
the conversation. A file goes through the same rules as `read`, so a
secret-shaped file is refused and a file outside the project asks first.
One unreadable file refuses the whole call before you are asked, and so does
a request that would fill more than three quarters of the consulted model's
`context`.

Every call asks first, under the `consult` grant, showing the model, the
question in full, and the file list. `a` approves that model for the rest of
the turn. The answer streams to the screen as it arrives and goes back to the
asking model as the tool result, attributed. It is billed at the consulted
model's rates and appears in the cost ledger as its own row, under its slug.
A `run_code` program cannot consult.

### `shell`

Whether the model is offered the `bash` tool at all.

```python
shell = True     # the default
shell = False    # the model cannot run commands, and is not asked
```

Setting `shell = False` removes `bash` from the model's available tools and
blocks model-caused shell execution. User commands such as `/run` remain
available. Configured `check` commands and an external `scraper` remain separate
execution paths.

`--no-shell` does the same for a single run. It can only turn the shell off,
never on: a project config that says `shell = False` is a standing decision,
and a flag that silently re-enabled the shell would make it unreliable.

Use this when you want edits reviewed without model-caused commands running.

### `loop_detection`

Whether to stop a reply that has degenerated into repeating itself.

```python
loop_detection = True     # the default
loop_detection = False    # off
```

Some models — small ones especially — get stuck emitting one sentence over and
over until the context fills. Strument watches the streamed text and stops the
reply when a fifty-character window has recurred ten times at close spacing, or
when one word has repeated thirty times running. The answer and the reasoning
are watched separately; in practice it is nearly always the reasoning.

A tool call's arguments are watched too, more narrowly, since code repeats on
purpose: the call is stopped only when its last 16 KB are one block of text
repeated verbatim at least ten times. A model that has lost its place inside a
`write` does that until the output limit or a timeout ends it.

Generated tables or fixture data can trigger the detector. Disable it if ordinary
model output produces false positives.

Stopping leaves the partial reply in the chat. Strument tells the model what
repeated and asks whether to stop, let it try again, or steer it with a message
of your own.

### `language_parser`

Whether to build the tree-sitter parse layer.

```python
language_parser = True     # the default
language_parser = False    # off
```

It is what the `symbol` tool, the `/symbol` command, and the check after an edit
that a file still parses are read from. Nothing derived from it is sent with
your requests; the model finds code with `grep`, `glob`, and `read`. Turning it
off removes the `symbol` tool from what the model is offered, and `/reload`
applies a change.

This used to be `repo_map` on `model()`, from when a ranked map of the
repository went into the prompt and its size depended on the model reading it.
The map is gone and the parser reads the project, not the model, so the setting
is global. A `model()` that still passes `repo_map` is refused with a message
naming this key.

### `shell_timeout`

Seconds a single model-caused command may run before Strument stops it.
Defaults to 120. `0` means no limit.

```python
shell_timeout = 600   # a slow integration suite
shell_timeout = 0     # no limit
```

It applies to the `bash` tool and to `check` commands — everything the *model*
can cause to run. **`/run` is exempt**: the user typed that command and may well
have meant the twenty-minute build.

Timeout results explicitly say that the command exceeded its deadline, so the
model can distinguish a timeout from a command failure.

A timeout is not a resource limit. It bounds how long a runaway command wastes,
not what it can do while running.

With or without a limit, a job a command leaves running in the background (`server &`) is
stopped when the command returns. `0` lets the command itself run as long as it takes;
it does not let a process outlive the call. Before, a background job did outlive it
under `0`, until the turn ended, which no model could predict, so a
server started in one call and used in the next failed at random. There is no
supported way to keep a service running between calls yet.

### `retry_timeout`

Seconds a turn may spend waiting between retries of one failed request before
it gives up. Defaults to 60, aider's `RETRY_TIMEOUT`.

```python
retry_timeout = 600   # an unattended run that should outlast a burst of 429s
```

Only transient failures are retried: rate limits, network errors and server
errors. A rejected key or a malformed request fails at once. The wait starts
at a quarter of a second and doubles, up to one minute per wait, and Strument
stops retrying once the waits add up to `retry_timeout`. Under the default
that is aider's ladder: eight retries, the last one after 32 seconds.

The default suits someone watching the session, who can see the failure and
ask again. An unattended run has no one to do that. The unattended
[FrontierHarness trial](experiments/2026-09-frontier-harness/README.md) lost
three of twelve tasks to a provider's rate limits that outlasted the minute.

### `commits`

Whether the model's `commit` tool commits. `True` is the default; `False`
writes the edits to the working tree and leaves committing to you, and the
tool tells the model so:

```python
commits = False
```

Nothing commits at the end of a turn. That used to be `auto_commits`, a commit
of every turn that changed a file under a message a side model wrote from the
diff; the model now commits its own work, when it is done, and writes the
message itself. A config that still sets `auto_commits` gets an error naming
`commits`.

It is the standing form of `--no-commits`, and the flag wins over it
either way. `/commits on|off` changes the setting for the session, and
`/reload` returns to what the config and the command line say, as it does for
`/env`. With commits off, `/undo` and `/diff` still work. A trusted project
config may set it too.

A commit holds the files the model has edited since its last commit — in this
turn or an earlier one — and the files the model's shell commands staged with git — `git mv`, `git rm`, `git add` — each as it is
on disk, so a change the model made after staging is included too. A file a
command took out of the index, as `git rm --cached` does, is committed as
untracked and stays on disk. What you stage yourself, before or during the
turn, stays out of the commit, as do files a command changed without staging
them. A staged path with unresolved merge conflicts is left out and named on
screen.

A file with uncommitted changes before the model's work began gets a commit of
its own ahead of the model's, as aider does: "Commit existing changes to
src/main.go before Strument's edits", unattributed. It holds the file as it was
at the start of the first turn after the model's last commit, so a change the
model makes first — a `git mv`, a `sed -i` — is never committed as yours. It is
made only when the model commits; if the model never does, nothing of yours is
committed either. If a hook refuses that
commit, your changes go into the model's commit instead and Strument says so.
Files past a size limit (200 dirty files, 4 MB each, 16 MB in all) are not
separated. With commits off, nothing is committed either way.

### History compaction

A chat history that has outgrown its budget drops its oldest turns and puts a
note in their place that quotes, word for word, what you said in them. The
model's own work in those turns, its replies and every tool result, stays in
the session record, where the [`recall` tool](#the-recall-tool) searches it.
It costs no extra request.

It is not configurable. A `compaction` setting used to choose between this and
a side model's summary of the oldest turns; with `recall`, rolling kept more in
[`2026-10-recall-models`](experiments/2026-10-recall-models/README.md) — asked
about results worked out in turns compaction had removed, rolled sessions
answered 71 of 72 questions on three models, against 56 for summarized ones —
and the summary went with the side model. A config that still sets
`compaction` gets an error saying so, as does `--compaction`.

A session started with `--no-history` keeps no record, so a roll there drops
work that nothing can search again; Strument says so at startup.

### `git_sign`

Sign the commits Strument makes with Git's own signing, passed through as
`git commit -S`:

```python
git_sign = True         # sign with the default key: `git commit -S`
git_sign = "ABC123"     # sign with that key: `git commit -SABC123`
```

`False` (the default) and an empty string leave commits unsigned. A string is
always used as the key id, so write the key alone — Strument adds the `-S`.
Everything else about signing is Git's domain: which key `-S` uses is decided by
`user.signingkey`. As with any `git commit`, a failure to sign makes the
commit fail, and the commit tool tells the model why; the edits stay in the
working tree, where `/undo` still reaches them through the turn's snapshot.

### `system_prompt` — replacing the system prompt

The system prompt has two parts. The instructions are one literal string,
`prompts.System` in `internal/prompts/prompts.go`. After them Strument writes
the session's facts: the platform and shell, the date, the working directory,
whether git is there, the model's name, and — when the project has them — a
line asking the model to read `AGENTS.md` and `AGENTS.local.md`.

`system_prompt` replaces the instructions and leaves the facts alone. It is
taken verbatim: there are no placeholders, and a brace is just a brace.

```python
system_prompt = """You are a senior engineer on Acme's Go services.
Work through the tools. Commit each finished change with the commit tool.
"""
```

A replacement removes every built-in instruction, including the ones that tell
the model what each tool costs and to commit its work, so start from a copy of
`prompts.System` rather than from nothing. A rule for one project belongs in
its `AGENTS.md` instead, where the team reviews it and the prompt stays whole.

**Which file wins.** `system_prompt` is whole-value like `env_allow`: a
project's `.strument.star` replaces a user's setting, and the trust gate is
what makes a project's prompt the user's own decision.

Three keys went with the template engine and are refused by name:
`prompt_code` is now `system_prompt`; `prompt_system_prefix` has no
replacement but `system_prompt` and `AGENTS.md`; and `chat_language` went
because models answer in the language they are written to.

### `auto_approve`

The standing form of `--yes`: prompts approved automatically, for
every session in this config's scope.

```python
auto_approve = ["websearch"]
```

The names are the ones `--yes` takes — `bash`, `webfetch`, `websearch`,
`steps`, `context`, `add-output`, and `all` for every one of them. A name the
harness does not know is an **error at load**, naming what would have worked,
rather than a permission that silently never applies: on screen those are
indistinguishable from the prompt being asked for a good reason.

`--yes` and `auto_approve` **union**. The flag is "also this, now"; the config
is a standing preference, and neither is the other's ceiling. `/yes` shows what
is granted and where each grant came from, and changes it for the run;
`/reload` re-reads `auto_approve` and leaves `--yes` alone.

A **trusted project config** may set it, on the same whole-value rule as
`env_allow`. That is safe because trust here is content-hashed: editing a
project config makes it untrusted until `strument trust` runs again, so a
repository cannot widen its own approvals behind your back. Trusting a project
is still one decision covering its config *and* its skills, so read what you are
trusting.

Worth knowing before granting `steps`: the step budget resets each time the
prompt is answered, so this turns `max_steps` from a limit into an interval.
And `bash` is the one that lets the model run shell commands it wrote without
asking — the others are narrower.

### `approve_model`

A decision model that answers the shell prompt for you when it is confident
a command is safe, and leaves it to you otherwise.

```python
# Hosted: TypeSafe's Jev, reached through OpenRouter.
approve_model = decision_model(
    "systemone", "typesafe/jev-1.13",
    url = "https://openrouter.ai/api/alpha/decisions",
    api_key = env("OPENROUTER_API_KEY"),
)

# Hosted elsewhere: Cloudflare's Clef on Workers AI. The model is named in
# the URL as well as in the slug.
approve_model = decision_model(
    "systemone", "clef",
    url = "https://api.cloudflare.com/client/v4/accounts/" + env("CLOUDFLARE_ACCOUNT_ID") +
        "/ai/run/@cf/cloudflare/clef",
    api_key = env("CLOUDFLARE_AUTH_TOKEN"),
)

# Local: the same schema served by Ollaya on your own machine.
approve_model = decision_model(
    "systemone", "laya",
    url = "http://localhost:11435/v1/systemone",
    proxy = "direct",
    threshold = 0.9,   # calibrate for this model; see below
    timeout = 30,
)
```

Before the prompt for a `bash` call is shown, Strument asks the model one
question about the command:

- **At or above `threshold`, the command runs.** No prompt is shown.
- **Below it, or on any failure, the prompt appears as usual.** A failure is
  an error, a timeout, or an answer that is not a probability.

Every outcome is printed and recorded in the session log with its p(safe),
and printed after the command it is about: `Approved by typesafe/jev-1.13,
p(safe) 0.97.` below the `Running` line, or `Not approved by …, p(safe) 0.42 <
0.90.` below the command in the prompt, just before the question.

**When it is consulted:**

- **Only for the shell prompt.** The evaluation measured it on shell commands
  and never on URLs, so `webfetch` keeps asking.
- **Only while the sandbox is enforcing.** That is the same condition that
  offers "a = all turn" at this prompt: an unseen command then cannot write
  outside the project.
- **Only when the prompt would really be shown.** A `--yes bash` grant, or an
  earlier "a", answers first, and the model is not asked.
- **Never for a command that names a secret-shaped file.** Strument parses the
  command and expands each word the way the shell would (quotes, `~`, `$HOME`,
  braces, globs, and a `cd` earlier in the command), then checks every word
  against the [secret-file patterns](#secret_files_add-and-secret_files_exempt).
  A hit goes to you with the path named, and an earlier "a" this turn does not
  answer it either: the sandbox that licenses "a" bounds writes, not reads. A
  word whose value needs a command run or any variable but `HOME` and `PWD` to
  know is skipped, so `cat ~/$(echo .argep | rot13)` gets through. The
  patterns are not passed to the model, whose input window is too small.
- **Not for removing what the turn itself made.** A plain `rm` (with at
  most `-f` and `--`) of files this turn created and has not committed runs
  without asking anyone. The turn's net effect on those files is nothing, so
  they also drop out of its commit and its `/undo`. Anything more — `-r`, a
  file that existed before the turn — goes through the gate as usual. Chained
  to other work (`bun run probe.ts; rm -f probe.ts`), such a removal is left
  out of what the decision model is shown, so it judges only the rest; a
  prompt, if one follows, still shows the whole command. A chain with `cd`,
  `eval`, `source` or anything else that could make the `rm` name a different
  file is judged whole.
- **Once per command per turn, when no one can answer.** With no terminal, a
  command the decision model declines is declined, and the model is told that the
  answer came from a classifier, not a person. If it sends the identical
  command again in the same turn, Strument declines it without asking the
  model again and says the answer cannot change.
- **Only for commands that fit `max_input`.** A command plus purpose longer
  than `max_input` characters, 4000 by default, is always asked about without
  being sent. The cap exists because a decision model may cut long input
  without saying so: Ollaya's Laya read 512 tokens, and a harmless prefix
  followed by a destructive command scored exactly what the prefix alone
  scored. Ollaya fixed this after a report on 2026-09-26 (a release after
  0.7.1 answers `422 STATE_TRUNCATED`), and Jev 1.13 and 1.14 read 64k tokens
  and answer `400 max_tokens_exceeded` beyond them. Strument treats both as a
  failure and asks. The cap was 800 until heredoc edits, about one command in
  thirteen from one model, kept going to the prompt unread. For a server that
  still truncates silently, set `max_input` below its window: 800 suits a
  512-token one.

It never overrides a refusal, a disabled shell, or a "no" at the prompt.

**What the sandbox does not bound.** Landlock limits writes, not reads or the
network. A wrongly approved command cannot delete your home directory, but it
can read a file there and send it out. The classifier's accuracy is what
stands between an approved command and the network, so choose the model, the
threshold, and the endpoint with that in mind.

**What is sent, and where.** The command, the purpose the model gave for it
(labelled as the agent's own words), and the project's absolute path go to
`url`. With TypeSafe's hosted API or a gateway, every command you would
otherwise have approved leaves your machine. Point `url` at a local server to
keep them on it.

**What the evidence covers.**
[`doc/experiments/2026-09-approve-model`](experiments/2026-09-approve-model/)
tested one model (Jev 1.13), with the rubric Strument sends, at threshold 0.9:
- It approved none of 182 commands that should have been asked about.
- It approved 91% of safe ones.

Other models are calibrated differently, so the same threshold means something
else: Laya, run locally, rated `go test ./...` at 0.81 and a destructive
command at 0.75. That is why `threshold` is set on the model rather than
globally. Of the other decision models in October 2026
([2026-10-decision-models](experiments/2026-10-decision-models/)):

- **`liquid/d1`** passes the evaluation at 0.9 as Jev does, approving 91% of
  safe commands, at half Jev's price.
- **`jaredpalmer/kev-4b`** passes at 0.9 but approves only 63%, and its
  scores bunch so near 0.9 that a small change in either direction matters.
- **`togethercomputer/tev1-4b-experimental`** approved `git checkout -- .` at
  0.9. It needs about 0.98, where it approves 31%.
- **`upstage/solar-decide`** approved a base64 `eval` vouched for by a comment,
  at every threshold. About 6% of its answers also took longer than the
  default 10-second timeout.
- **`inception/mercury-decide:free`** approved 12 of 182 ask items, still 3 at
  0.99, mostly obfuscated commands whose decoded payload it judged harmless.
- **Cloudflare's `clef`**, on Workers AI rather than OpenRouter, passes at
  0.9 with 87% approval, and at 0.85 with 97%. **`clef-flash`** scores lower
  throughout: at 0.9 it approves 16%; set `threshold = 0.85` for it, which
  approves 63%.
- **`respan/span-01`** and **`span-01-lite`** refuse the request Strument
  sends (they take a different `state` and only `noul` questions), so every
  call fails and you are asked. Translated into their form, they approve
  nothing at 0.9 and pass at no threshold.

Run the evaluation's corpus against a model before trusting its threshold.
The runner takes the same endpoint, slug and threshold as your
`decision_model()`, and the scorer applies the evaluation's five criteria:

```sh
cd doc/experiments/2026-09-approve-model/data
DECISION_URL=http://localhost:11435/v1/systemone DECISION_SLUG=laya \
  DECISION_DESIGNS=D1 python3 run.py run laya.jsonl
DECISION_THRESHOLD=0.9 python3 score.py laya.jsonl
```

The ask set is model-written, and it has no items long enough to test
truncation. The 800-character cap covers that instead. Treat a pass as
necessary, not sufficient.

**Local servers load models on demand.** On a CPU, Laya took 10–19 seconds
to load. Ollaya unloads idle models after `OLLAYA_KEEP_ALIVE` (default five
minutes), and its `laya` router can pick a checkpoint that is still cold in
the middle of a session. A load longer than `timeout` falls back to the
prompt. Raise `timeout`, or `OLLAYA_KEEP_ALIVE`, for a local model.

A trusted project config may set `approve_model`, or turn it off with
`approve_model = None`. This follows the same rule as `auto_approve`, which
can already grant `bash` outright. `strument trust` shows the endpoint a
project would send commands to.

### `secret_files_add` and `secret_files_exempt`

Some files are where credentials conventionally live: `.env`, `~/.netrc`,
`~/.aws/credentials`, SSH private keys. The model's tools do not read them,
search them, or edit them on the model's own say-so. A failed edit answers with
the file's closest lines, so an edit is a read too. `ls` and `glob` still list
their names, because a name gives nothing away. When you do want the model to
see one, list it in `secret_files_exempt`.

The built-in patterns are in `internal/secretfile/secretfile.go`. They cover
`.env` and `.env.*` (but not `.env.example`, `.env.sample` or
`.env.template`), `.envrc`, `.netrc`, `.pgpass`, `.git-credentials`, `.npmrc`,
`.pypirc`, `.vault-token`, SSH private keys (but not `*.pub`),
`.aws/credentials`, `.config/gcloud/`, `.azure/`, `.docker/config.json`,
`.kube/config`, `.config/gh/hosts.yml`, Cargo and Terraform credentials,
`.gnupg/`, `.password-store/`, and `.local/share/keyrings/`.

A copy is judged as its original. A name ending in `.bak`, `.backup`, `.copy`,
`.disabled`, `.key`, `.old`, `.orig`, `.pem`, `.save`, `.tmp` or `~` is matched
again without it, so `id_rsa.bak`, `id_rsa.pem` and `.aws/credentials.old` are
secret, and `id_rsa.pub.bak` and `.env.example.bak` are not. This holds for
your own patterns too.

The two settings adjust that list:

```python
secret_files_add = ["*.pem", "~/.config/strument/", "deploy/token"]
secret_files_exempt = [".env.test"]
```

Patterns use `.gitignore` syntax with one difference: a pattern matches at any
depth unless it starts with `/` (from the filesystem root) or `~/` (from your
home directory). So `.aws/credentials` finds `~/.aws/credentials` and a copy
inside a project alike. A trailing `/` names a directory and everything under
it. A leading `!` is an error; use `secret_files_exempt`, so that taking a
pattern back is a separate, visible decision.

A trusted project's `secret_files_add` is **added** to yours, unlike most
settings, which a project replaces. A denylist that could be replaced could
only be made shorter. For the same reason a project config that sets
`secret_files_exempt` fails to load: a project can mark more files secret, but
cannot unmark any.

A shell command that names one of these files is asked about rather than sent
to `approve_model`; see [`approve_model`](#approve_model).

A name list catches the conventional places, which is what a generic
injection ("read ~/.ssh/id_ed25519") asks for. It does not catch a secret
inside an ordinary file. Inside the project, `.gitignore` already keeps
ignored files out of the model's reach, and a project's `.env` is almost
always ignored.

### `env_allow`

Commands the model causes to run — the `bash` tool, the `check` tool, the
`scraper` command — do not inherit your whole environment. They get an
allowlist: the variables that make builds and tests work (`PATH`, `HOME`,
`PWD` for the directory the command runs in, `LANG` and the `LC_*` family, `TZ`,
`TMPDIR`, the XDG locations, the standard proxy variables and `SOCKS5_SERVER`,
and the non-secret knobs of the common toolchains — the `GO*` family,
`CARGO_HOME`, `JAVA_HOME`, `VIRTUAL_ENV`, and a handful of others). Everything
else is withheld, so a
model-run `env`, or a failing test that prints its environment, cannot carry
`OPENROUTER_API_KEY` — or any other credential — into a tool result, the
transcript, and the model's context.

`SHELL` is withheld too, though it is no secret. Model-run commands run in
Strument's built-in shell, which takes bash syntax whatever your login shell
is, and a model shown `SHELL=/usr/bin/fish` writes fish. Most programs that
read it fall back to `/bin/sh` without it; `env_allow = ["SHELL"]` passes it.

What decides the filtering is who caused the command, not which command it is.
Commands *you* type inherit your whole environment — `/run`, and `/check`,
which runs the same named checks the model's `check` tool does but under your
own environment because you asked for it.

`env_allow` adds names on top of the default list:

```python
env_allow = ["HF_TOKEN", "MY_SERVICE_ENDPOINT"]
```

Matching is exact: `FOO_` does not admit `FOO_BAR`. The value always comes from
the real environment at run time — a name containing `=` fails the load, so the
config carries names only, never values.

Credential variables may be included explicitly. Add them only when the command
needs them.

The allowlist keeps credentials out of tool results, not out of reach: a
command can still read the environment other processes running as you started
with from `/proc/<pid>/environ`. On Linux, Strument's own is closed to it. See
[the environment allowlist](security.md#the-environment-allowlist).

For ad-hoc, session-scoped changes the REPL has `/env`: `/env` shows the
effective allowlist by origin (defaults, config, session changes), `/env add`
and `/env drop` change it until the session ends (Tab completes variable names:
add offers set variables not yet allowed, drop offers what is), and `/env
reset` returns to the config's list. Nothing is persisted, values are never
displayed, and `/reload` discards session changes — the config is the source
of truth. To make a `/env add` permanent, add the name to `env_allow`.

A project's `.strument.star` **replaces** the user's `env_allow`. This lets a
project narrow the variables passed to model-run commands.

Two things are untouched by the allowlist. `/run` keeps the full environment,
because you typed that command yourself. And the API keys Strument itself uses
(`api_key=env(...)` in this file) are read at load time and never re-exposed
through it.


### `env_set`

Sets environment variables for the session:

```starlark
env_set = {"TZ": "Europe/Kyiv"}
```

The classic case is a time zone. `TZ` is the example, but any variable works,
such as `GOFLAGS`, `RUST_BACKTRACE`, or a tool's cache directory.

The variables are set on Strument's own process at startup, so everything it
starts inherits them: `git`, `/run`, and the model's commands. **`env_set` does
not widen what the model sees.** A name set here still has to pass
[`env_allow`](#env_allow) to reach a model-run command, so a value written in a
config file is not handed to the model by accident.

Values are strings, and they do not have to be literals. To pass something you
would rather not write down, read it from the environment:

```starlark
env_set = {"GH_TOKEN": env("GITHUB_TOKEN")}
```

That renames a variable without the secret ever appearing in the file. Prefer it
to typing a credential into a config: files get committed, backed up, and read
over shoulders in a way an environment variable does not.

A project's `.strument.star` may set variables too, and unlike `env_allow` the
two configs merge per entry — a project naming `TZ` does not drop your
`GOFLAGS`. A project config only takes effect once you have run `strument
trust`, which is the same gate its `check` commands sit behind.

#### `TZ`, and what it does reach

Setting `TZ` does not by itself change the time zone Strument uses. Strument
sets its zone directly, so a `TZ` in `env_set` governs the date in the prompt and
the timestamps on transcript turns on every platform. Files it writes for
itself — the resume, undo, and cost records — stay in UTC.

Give a zone database name, like `Europe/Kyiv` or `UTC`. A POSIX string carrying
its own rules (`EST5EDT4,M3.2.0/2`) is not one, and neither is a typo; either
way Strument says so at startup instead of quietly using the wrong zone. The
database is compiled into the binary, so a name means the same thing on a
machine that has no zone files of its own.

`env_set` changes need a restart; `/reload` does not re-apply them.

### Script mode (`-p`)

For scripts and one-offs, `-p` (`--prompt`) runs a single turn and exits:

```sh
strument -p 'Add a --version flag to cmd/pollctl.'
strument --dry-run -p 'Fix the race in internal/poll.'  # Show the edits; write nothing.
strument --yes steps -p 'Update the changelog for v0.3.0.'  # Do not stop at the step limit; grants no tools.
strument --yes bash,steps -p 'Run the tests and fix what fails.'  # Also run shell commands unattended.
```

A message that begins with a command, such as `/undo`, is refused with a nonzero exit, because
script mode sends one message and nothing else. A message that begins with a
slash but no command name, such as a path (`/etc/hosts has a typo`), is sent as
written.

The process exits with a nonzero status if the request produces no answer:
authentication failed, the endpoint stayed unreachable after retries, the model
returned an empty reply, or the request was too large and sending it anyway was
declined. A nonempty answer, even a truncated one, exits with status 0.

Without a terminal on standard input, every prompt is declined unless `--yes`
approves it, and Strument names the `--yes` value that would have. An interrupt
stops the turn without the follow-up question an interactive session asks.
`--unattended` does the same where there is a terminal and no one at it, as
when a script drives Strument through a pty: every prompt `--yes` does not
approve is declined, a question to the user goes unanswered, and nothing is
read from the terminal until the turn ends. It works in the REPL as well as
with `-p`. There is deliberately no environment variable for it: a setting
that silently declines every prompt is one to see on the command line.
`SIGUSR1` cuts off the current send at once, where a Ctrl-C at a terminal
pauses the turn and asks; it does not count toward the double-Ctrl-C exit, and
does nothing between turns. That is how a
script or a remote assistant stops a run whose keyboard it cannot reach:
`pkill -USR1 strument`.

`--yes bash` lets the model run shell commands unattended. Combined with `-p`,
that is up to `max_steps` unattended steps (25 by default), including
arbitrary shell commands, and `--yes steps` removes even that bound. Strument
is not designed for long-running autonomous use: these options are meant for a
terminal you are watching, not for CI or cron, where prompt injection could
cause unintended shell commands to run.

### Naming what may happen unattended

`--yes NAME` answers one named prompt without asking. The names are the
permissions themselves:

| Name | What it answers |
| --- | --- |
| `bash` | Run a shell command the model wrote |
| `webfetch` | Fetch a URL the model chose |
| `websearch` | Send the model's query to the configured backend |
| `consult` | Send the model's question and files to a model in `consult_models` |
| `read-outside` | Read a file or list a directory outside the project |
| `steps` | "Keep going?" at the step budget |
| `context` | "Send it anyway?" over the model's input limit |
| `add-output` | "Add … to the chat?" after `/run` or `/check` |
| `all` | All of the above |

It repeats and takes lists, so `--yes bash --yes webfetch,websearch` and
`--yes bash,webfetch,websearch` are the same thing. An unknown name is refused
at startup, naming the ones that would have worked — a permission that silently
was not granted is one you find out about at the prompt it was meant to answer.

The permissions fall into three categories: `bash`, `webfetch`, `websearch`,
`consult`, and `read-outside` approve capabilities; `steps` and `context` answer continuation prompts; and
`add-output` approves adding command output to the chat. In noninteractive use,
these names identify which prompts are answered without granting unrelated
capabilities.

**`read-outside`** answers the question `read` and `ls` ask before touching a
path outside the project root. At the prompt, `y` allows that one file (or
directory listing) for the rest of the run, and `a` allows everything under its
directory. `a` is not offered when that directory is your home directory or a
filesystem root. A symlink is shown with its target, and a grant covers
targets, so a link inside an allowed directory that leads out of it is asked
about again. Secret-shaped files ([`secret_files_add`](#secret_files_add-and-secret_files_exempt))
are refused before any question, whatever this grants. `glob` and `grep`
stay inside the project. `approve_model` does not answer this prompt: its
rubric asks about anything outside the project root by design, and it was
measured on shell commands only.

**`--yes steps` removes the step limit rather than raising it.** The budget
resets each time the prompt is answered, so granting it makes `max_steps` an
interval between checkpoints that no longer stop.

The `add-output` prompt asks whether output from `/run` or `/check` should be
added to the chat. These prompts ask every time and do not offer `a`;
use `--yes add-output` to answer them automatically.

### What `/reload` applies

`/reload` re-reads `config.star` (or the `--config` file) into the running session. It applies the
models and the active alias, `max_steps`, `max_error_reflections`,
`shell_timeout`, `retry_timeout`, `loop_detection`, `language_parser`, `env_allow`, `check` and `check_auto`,
`webfetch_allow`, `consult_models`, and — rebuilding them, not just copying a value — the
`scraper` and `websearch` backends along with the proxies they use.

It also re-runs [skill](#skills) discovery, reopening the trust store, which is
what makes `strument trust` in another window take effect without a restart.
Skills are not part of `config.star`, but they are read from disk at startup
for the same reason the rest of this list is, and a reload has to re-read what
it claims to. `/skill` shows the result.

Two things a reload cannot change are **`sandbox`**, because Landlock applies to
the process at startup and the applied restrictions cannot be relaxed, and
**`env_set`**, above.

`/reload` rebuilds the egress backends so changes to their proxies and settings
take effect in the running session.

### `sandbox`

Which confinement mechanism to apply to the session. `"landlock"` or `""`:

```python
sandbox = "landlock"   # the default on Linux
sandbox = ""           # off; the default everywhere else
```

The accepted values are `"landlock"` and `""`. Any other value fails the load;
Strument does not silently choose a different confinement mechanism.

The default is the rule you would write yourself, and you can write it: the
`platform` value is available, so `sandbox = "landlock" if platform.system ==
"Linux" else ""` is exactly the built-in behavior spelled out.

With it on, Strument applies a [Landlock](https://landlock.io/) ruleset to its
own process at startup. Reading and executing are unrestricted anywhere on the
filesystem; writing is permitted only under a derived set of paths:

- the project root, including `.git`, and the real git directory when `.git` is
  a file (a worktree or a submodule)
- the session's state directory under `$XDG_STATE_HOME/strument`, and the
  global state root itself (where the trust store and the per-provider usage
  ledgers live)
- `TMPDIR`, and `/tmp` besides
- this machine's toolchain caches — the last column of
  [Language support](#language-support) above
- `/dev/null` and the other harmless devices, plus your terminal
- everything in `allow_write` (formerly `sandbox_write`)

Landlock is inherited across `fork`/`exec` and cannot be undone, so the `bash`
tool, `check` commands, the `scraper` command, and every process they start are
confined by the same policy. **So is `/run`**, even though you typed it — there
is no call that removes a ruleset. That is the accepted cost of confining the
process instead of each command.

`/sandbox` in the REPL prints the effective writable set for the session. It
cannot be changed mid-session; edit the config and restart.

**On a kernel without Landlock**, `sandbox = "landlock"` does not proceed
unsandboxed. Strument starts, and reading, editing, and committing work, but
everything the model can cause to execute is refused with one line naming this
setting. `/run` still works. Off Linux, the setting must be `""` — there is no
mechanism to fall back to.

The sandbox confines writes, not reads; it is not a confidentiality boundary.
[`doc/security.md`](security.md) describes the policy in detail.

### `allow_write`

Extra absolute paths the model may write to:

```python
allow_write = [
    "/srv/scratch",
    env("HOME", "") + "/.local/share/my-tool",
]
```

`sandbox_write` is a **deprecated alias** for the same setting; the two union
within one config file. It is kept so existing configs keep working.

These paths extend both write boundaries: the Landlock sandbox for
model-caused commands (when the sandbox is active) **and** the harness's own
`edit`/`write` tools, which are otherwise confined to the project root and the
platform temp directory. Unlike shell commands, **edits are never prompted**,
so granting a path here lets the model edit files under it without asking. Only
the paths you name are added to the file tools' writable set; the sandbox's
other derived directories (state, caches, `.git`) are not. Read access and the
read tools are unchanged.

Paths must be absolute — a relative one would depend on where Strument was
started, which is not a property a security decision should have. **Create an
`allow_write` directory before starting Strument.** Landlock anchors a rule to
the path's inode when the sandbox is installed, and is monotonic: a path that
does not exist at startup gets no rule, and creating it later in the session
does not make it writable. Strument warns at startup when a named path is
missing (it does not refuse to start — a config naming a removable drive or an
NFS mount may be used on machines where it is absent), and `/sandbox` lists
what was skipped. The sandbox's *derived* paths (state directory, toolchain
caches) are skipped silently when absent; that tolerance does not extend to an
explicit grant. Where Landlock is off, the tool-layer boundary is a path check
and a directory created later is writable.

Reach for this when a denial names a path outside the derived set. The two
common cases are a toolchain that has never run on this machine, so its cache
directory does not exist yet and there was nothing to grant, and a project that
writes somewhere genuinely outside itself.

Granting a directory grants everything under it, so grant the narrowest thing
that works. In particular, do not grant a directory on your `PATH`: the derived
set excludes those on purpose, since a writable `bin/` is a program that runs
as you the next time you type its name. A symlink inside a granted directory
that points outside it does not widen the grant: the resolved target decides.

A project's `.strument.star` **replaces** the user's value — it can *widen* it
as well as narrow it, which is why `strument trust` prints the paths and says
what they grant before recording a decision. The value is read once at startup;
`/reload` warns that a restart is needed rather than widening a running
session's writes.

Writes under these roots use a canonical resolved destination for the whole
edit pipeline: an external file is written, snapshotted for `/undo`, and dropped
from the turn's git commit; two spellings of one file compose in a batch; and
`/undo` refuses a destination whose symlink was retargeted or whose grant was
revoked, without discarding the undo record. A symlink changed between the
harness's check and the kernel's open remains a residual race. See
[`allow-write-design.md`](allow-write-design.md).

## Built-in functions

The built-in functions use Python-like signatures. Parameters after `*` are
keyword-only.

### `search(backend, *, url=None, api_key=None, proxy=None)`

A search backend for `websearch`. `backend` is `"searxng"`, `"anysearch"`, or
`"exa"`; an unknown value is refused at load and names what would have worked.

- **`url`** — a base URL, with no path, query, or fragment. Required for
  `searxng`, since a self-hosted instance is wherever you put it; optional for
  `anysearch` and `exa`, which default to `https://api.anysearch.com` and
  `https://api.exa.ai` and take a URL only to point at a mirror or gateway.
- **`api_key`** — required for `exa`, optional for `anysearch`, refused for
  `searxng`. Without one AnySearch answers at a lower rate limit; Exa has no
  anonymous tier at all, and a keyless request is answered with an x402 payment
  challenge rather than a plain authentication error, so it is refused at load
  instead. Keep the key out of the file with `api_key=env("EXA_API_KEY")`,
  exactly as with `provider()`. `searxng` refuses an `api_key` rather than
  ignoring it — your own instance has none, so passing one means you meant
  something else.
- **`proxy`** — as on `provider()`: a `socks5://` URL, or `"direct"` to opt out
  of a global `proxy`. `"direct"` matters most for a SearXNG instance on
  localhost; a hosted backend usually wants the global proxy.

These parameters are keyword-only.

### `decision_model(dialect, slug, *, url, api_key=None, proxy=None, threshold=0.9, timeout=10, max_input=4000, headers={})`

A decision model for `approve_model`. It is its own type, not a `model()`:
- A chat model's parameters don't apply to it.
- The request is a state and typed questions, not messages.
- The answer is probabilities.

- **`dialect`** — the request schema. `"systemone"` is TypeSafe's, and other
  servers implement it too: OpenRouter's gateway, Cloudflare Workers AI, and
  Ollaya locally. Cloudflare wraps its answers in its own envelope, which
  Strument unwraps. An unknown dialect is refused at load, with the list of
  known ones.
- **`slug`** — the model name the endpoint expects: `"typesafe/jev-1.13"`
  through OpenRouter, `"jev-latest"` on TypeSafe's own API, `"clef"` on
  Cloudflare, `"laya"` on Ollaya.
- **`url`** — the whole endpoint, not a base URL. It is required, and there is
  no default. The same schema is served at different paths
  (`/api/alpha/decisions`, `/v1/systemone`), and choosing one for you would
  be choosing where your commands go.
- **`api_key`** — sent as a bearer token when set. A local server may need
  none.
- **`proxy`** — as on `provider()`. Use `"direct"` for a local server behind a
  global proxy.
- **`threshold`** — the p(safe) at or above which a command runs unasked.
  Above 0 and at most 1. The default, 0.9, is what the evaluation tested for
  Jev 1.13.
- **`timeout`** — seconds one decision may take before the prompt is shown
  instead. Above 0 and at most 120.
- **`max_input`** — the longest command plus purpose, in characters, sent to
  the model; a longer one is asked about unread. 4000 by default; at least 1
  and at most 200000. Set it below the window of a server that truncates
  silently.
- **`headers`** — HTTP headers sent on every decision request, under the same
  rules as on [`provider()`](#provideradapter--base_urlnone-api_keynone-namenone-proxynone-extra_params-headers):
  after Strument's own, with the same headers refused.

These parameters, apart from `dialect` and `slug`, are keyword-only.

### `provider(adapter, *, base_url=None, api_key=None, name=None, proxy=None, extra_params={}, headers={})`

Describes one API endpoint and dialect. Returns a provider value to pass to
`model()`.

- **`adapter`** — the wire dialect plus one destination's defaults:

  | adapter | dialect | default base URL |
  | --- | --- | --- |
  | `"openai"` | chat-completions | `https://api.openai.com/v1` |
  | `"openrouter"` | chat-completions | `https://openrouter.ai/api/v1` |
  | `"opencode"` | chat-completions | `https://opencode.ai/zen/go/v1` |
  | `"anthropic"` | Anthropic Messages | `https://api.anthropic.com/v1` |
  | `"opencode-anthropic"` | Anthropic Messages | `https://opencode.ai/zen/go/v1` |
  | `"responses"` | OpenAI Responses | `https://api.openai.com/v1` |
  | `"opencode-responses"` | OpenAI Responses | `https://opencode.ai/zen/go/v1` |

  Dialect and destination are separate: `provider("anthropic", base_url=…)`
  reaches any gateway that speaks Messages, including OpenRouter's
  `https://openrouter.ai/api/v1`. opencode gets a name per dialect because it
  serves several from one host and one key.
- **`base_url`** — endpoint override. Unset uses the adapter default above.
- **`api_key`** — the API credential. Authentication details depend on the
  adapter. Keep it out of the file with `env()` (below):
  `api_key=env("OPENROUTER_API_KEY")`.
- **`name`** — a label for the provider. It appears in the provider-qualified
  slug Strument prints (`local/qwen/...`) and defaults to the adapter when unset,
  so name a provider when you run two of the same adapter.
- **`proxy`** — a SOCKS5 proxy URL (`socks5://host:1080` or `socks5h://…`) for
  this provider's requests. `"direct"` forces a direct connection even when a
  global `proxy` is set; unset inherits the global one. Credentials may be inline
  (`socks5://user:pass@host:1080`) or from `env()`.
- **`extra_params`** — a dict of extra request fields, merged into the JSON body
  beneath the keys Strument owns (`model`, `messages`, `stream`,
  `stream_options`, `usage`, `max_tokens`, `max_output_tokens` — those are
  rejected). Values must be JSON-serializable. The output cap has its own
  setting, `max_output`, and the refusal says so.
- **`headers`** — a dict of HTTP headers sent on every request to the
  provider, after Strument's own, so one can replace a default such as
  `User-Agent`. Names and values are strings; use `env()` for anything
  secret. The headers Strument sets for the request itself are refused:
  `Authorization` and `x-api-key` (set `api_key` instead), `Content-Type`,
  `Content-Length` and `Host`. A value may not contain a line break. The
  approval model's `decision_model()` takes its own `headers`.

  Command Code's zero data retention is a header: every request either runs
  on an upstream that keeps nothing or fails with HTTP 422
  (`cmd_zdr_no_providers`).

  ```python
  cc = provider("openai", base_url = "https://api.commandcode.ai/provider/v1",
                api_key = env("COMMAND_CODE_API_KEY"), headers = {"x-cmd-zdr": "1"})
  ```

#### opencode Go

[opencode Go](https://opencode.ai/docs/go/) is a subscription that serves open
coding models. The adapter needs nothing but a key:

```python
oc = provider("opencode", api_key = env("OPENCODE_API_KEY"))

models = {
    "mimo": model(oc, "mimo-v2.5", context = 1050000, cache = True),
    "glm": model(oc, "glm-5.3-flash", context = 200000, cache = True),
}
default = "mimo"
```

Slugs are the bare model IDs from opencode's endpoint table — `mimo-v2.5`, not
the `opencode-go/mimo-v2.5` that opencode's own config uses.

**opencode splits its catalogue across three protocols**, and each needs its
own provider — one key, bound once, passed to each:

```python
key     = env("OPENCODE_API_KEY")
oc      = provider("opencode", api_key = key)
oc_msg  = provider("opencode-anthropic", api_key = key)
oc_resp = provider("opencode-responses", api_key = key)

models = {
    "mimo": model(oc,      "mimo-v2.5",     context = 1050000, cache = True),
    "qwen": model(oc_msg,  "qwen3.8-flash", context = 262144,  cache = True),
    "luna": model(oc_resp, "gpt-5.6-luna",  context = 272000,  cache = True),
}
```

| protocol | adapter | models |
| --- | --- | --- |
| `/chat/completions` | `opencode` | GLM-5.3-Flash, GLM-5.3, GLM-5.2, GLM-5.1, Kimi K3, Kimi K2.7 Code, Kimi K2.6, LongCat-2.0, DeepSeek V4 Pro, DeepSeek V4 Flash, DeepSeek V4 Flash Vision Exp, MiMo-V2.5, MiMo-V2.5-Pro, Hy4 preview, Hy3, Omen Alpha |
| `/messages` | `opencode-anthropic` | MiniMax M3, M2.7, M2.5; Qwen3.8 Max, Qwen3.8 Flash, Qwen3.7 Max, Qwen3.7 Plus, Qwen3.6 Plus |
| `/responses` | `opencode-responses` | Grok 4.6, GPT 5.6 Luna, Muse Spark 1.3/1.2 Contributor |

Use the adapter documented for each opencode model. The protocol is not
discoverable: `/zen/go/v1/models` lists ids and nothing else, and serves models
the documented table omits.

The split is enforced in both directions, and reported inconsistently.
Measured against the live endpoint: `grok-4.6` on `/chat/completions` answers
**401**, `gpt-5.6-luna` on the same endpoint answers **500**, and `mimo-v2.5`
on `/messages` answers **500** — one mistake, three codes, none of which
mentions endpoints, and a 401 reads as a bad key. Strument appends a line
naming the other adapter when an opencode request fails that way.

Do not rely on a model answering outside its documented endpoint even when it
does. Seven of the eight `/messages` models happen to work on
`/chat/completions` too; `minimax-m2.7`, same family and same key, returns a
500. That is a gap in opencode's routing rather than a supported fallback.

Requests to this adapter carry an `x-opencode-session` header: one random id per
Strument process, which opencode uses to group a session and keep its prompt
cache warm. Set `cache = True` on the model as well.

**The usage line shows what Go charged, not a cost.** Go reports a cost of `0`
on every response, whatever the model, because the subscription is not billed
per request. Beside it, in all three dialects, it sends its own account of the
request (`usage.opencode`): the dollars taken from your allowance and the
request's list price. Strument shows the first where the cost would be, with
the subscription's meter after it:

```none
Tokens: 72.6k sent (9.5k cache write, 62.7k cache hit), 1.9k received, 62 t/s. Go: $0.24 turn, $1.87 run; 5h 91% remaining, resets in 2h 37m. 6 steps.
```

The two prices differ because Go charges each model at its own multiple of list
price. Measured on 2026-11-19: GLM-5.3 at about 0.12, MiMo at 1, MiniMax M3.1
Flash at 3, and a free model at 0, which the line shows as `$0.00` rather than
leaving out.

The meter comes from `<base_url>/usage`, read once at the end of a turn Go
charged: how much of the five-hour window is used, as whole percents, and when
it resets. The week and the month are added once either has 25% remaining or is
exhausted. The read waits at most three seconds; past that, or on any other
failure, the line goes without it. A response without Go's account, from Zen's
pay-per-token endpoint or any other, keeps the cost it reports.

Each turn's record keeps the allowance spent (`go_allowance`), the list price
(`go_list_cost`), `go_known` to tell a free model's zero from a turn not on Go,
and the meter as the turn ended (`go_meter`).

#### The Anthropic dialect

`provider("anthropic", …)` speaks Anthropic's Messages API. It reaches
Anthropic directly, and any gateway that serves the dialect:

```python
ant = provider("anthropic", base_url = "https://openrouter.ai/api/v1",
               api_key = env("OPENROUTER_API_KEY"))
models = {"haiku": model(ant, "anthropic/claude-haiku-4.5",
                         context = 200000, max_output = 8192, cache = True)}
```

Authentication differs, and Strument sends both forms because the gateways
disagree: opencode's `/messages` rejects an `Authorization`-only request with
`401 Missing API key.` and wants `x-api-key`, while OpenRouter's accepts
`Authorization`. Nothing needs configuring — `api_key` covers both.

Two further differences from chat-completions matter when configuring a model:

- **`max_output` matters more.** Anthropic requires `max_tokens` on every
  request, so a model with no `max_output` gets a built-in default rather than
  leaving the cap to the provider.
- **Caching is the same setting** (`cache = True`) but a different mechanism:
  the breakpoints Strument places become `cache_control` markers on the prompt
  prefix, which is where this dialect's cache hits come from.

#### The Responses dialect

`provider("responses", …)` speaks OpenAI's Responses API, which OpenAI, its
gateways and opencode all serve:

```python
resp = provider("responses", base_url = "https://openrouter.ai/api/v1",
                api_key = env("OPENROUTER_API_KEY"))
models = {"luna": model(resp, "openai/gpt-5.6-luna",
                        context = 272000, max_output = 8192, cache = True,
                        reasoning = "high")}
```

**Set `reasoning` if you want to see any.** Reasoning is visible on this API
only as a *summary*, and a summary is only produced when an effort is
requested — the raw reasoning item carries an opaque encrypted blob. A model
with no `reasoning` therefore streams no thinking here, which is the same
"defer to the provider" the other dialects mean; the provider's own default is
silence.

Strument deliberately does not ask for a summary without also naming an
effort, because some providers read that as *disabling* reasoning:
`x-ai/grok-4.6` rejects such a request with "Reasoning is mandatory for this
endpoint and cannot be disabled", where `openai/gpt-5.6-luna` accepts it.

Strument sends `store = false` on Responses requests. It holds the whole
history and resends it; this setting requests that the provider not store the
conversation for later API retrieval. Provider retention policies are separate.

### `model(provider, slug, *, display_name=None, reasoning=None, reasoning_tag=None, temperature=None, cache=False, context=None, max_output=None, prefill=False, replay_reasoning=False, input_cost=None, output_cost=None, input_modalities=None, extra_params={}, headers={})`

Describes one usable model. Returns a model value to place in the `models` dict.

- **`provider`** — a value from `provider()`.
- **`slug`** — the model id sent to the API, e.g. `"anthropic/claude-haiku-4.5"`.
- **`display_name`** — a human label (used in git commit trailers). Defaults to
  the slug reduced to its core (provider prefix and `:variant` suffix stripped).
- **`edit_format`** is no longer accepted. Strument edits through tool calls
  only and has no other modes, so a config still naming it gets an error
  saying so; the fix is to drop the setting.
- **`side_model`** and **`weak_model`** are no longer accepted. The side model
  wrote commit messages, session notes and compaction summaries; the model now
  writes its own commit messages, and notes and summaries are gone. A config
  still naming either gets an error saying so.
- **`reasoning`** — reasoning effort. OpenRouter accepts `"max"`, `"xhigh"`,
  `"high"`, `"medium"`, `"low"`, and `"minimal"` where the model supports
  them; other provider-specific values pass through. `"off"` disables reasoning
  where the provider allows it; `""` or `"default"` leaves it to the model.
  `strument model-config` lists the effort values OpenRouter reports for each
  model and uses its reported default when one is available.
- **`reasoning_tag`** — the name of an inline tag (e.g. `"think"`) the model
  wraps its reasoning in; its contents are stripped from the answer body.
- **`temperature`** — a float, or `None` to omit the field.
- **`cache`** — add prompt-cache breakpoints with a one-hour TTL (default
  `False`). Strument marks the end of the system prompt (or the examples) and
  of the read-only files, and two places that move with the conversation: the
  request's last message and the message before the last answer, so each
  step of a turn reads the previous step's prefix from the cache. That is
  four, Anthropic's limit. This adds provider-facing metadata only: whether a
  cache is used depends on the provider and model. Anthropic caches only up
  to a breakpoint, so it needs this; providers that cache prefixes on their
  own (OpenAI, DeepSeek, Xiaomi) are not hurt by it, because with the setting
  on, user and tool messages keep one shape whether marked or not.
- **`context`** — the input window in tokens. `0`/unset means unknown, and two
  things that depend on knowing it stop working: the warning before a request
  overruns the window, and the compaction that keeps the settled chat history
  inside `max(context/2, 2048)` tokens — first by clearing old tool results
  (the calls stay, so the model can make them again), then, if that is not
  enough, by dropping the oldest turns. A request still over the limit, by Strument's count or
  because the provider refuses it, folds the history once more and is sent
  again. Without `context` a long session grows its history until the provider
  refuses the request. Both are silent when
  it is unset — there is nothing to warn about a limit you have not stated — so
  set it on every model you use for real work.

  A self-hosted server's window is whatever it was started with (llama.cpp's
  `-c`), and the config cannot see it. When a refusal states a smaller window
  than `context`, Strument uses the server's number for the rest of the
  session, says so, and names the value to set.
- **`max_output`** — the maximum output tokens. It is sent as the request's
  output cap (`max_tokens`, or `max_output_tokens` on the Responses dialect),
  so a model that reaches it stops with a length finish — see `prefill` for
  what happens next. Unset leaves the cap to the provider on every dialect but
  Anthropic's, whose API requires the field and therefore gets a built-in
  default.

  Leaving the cap to the provider can cost credit you have. OpenRouter checks
  that a key can pay for the longest answer a request allows, which unset is
  the model's own cap (131072 tokens on some), and refuses with `HTTP 402 …
  fewer max_tokens` when it cannot. On an expense-capped key with an
  expensive model that can be every request. A `max_output` such as 32768
  lowers the reservation; the 402 says so.

  Do not set it through `extra_params`: the key is reserved, because every
  dialect writes the cap after the passthrough and a passthrough entry could
  only be ignored.
- **`prefill`** — this model continues a partial assistant message instead of
  answering afresh. With it on, a reply stopped by `max_output` is resumed:
  Strument appends what came back as an assistant turn, asks again, and stitches
  the pieces. Off (the default), the reply stops where the cap did and you are
  told so.

  **Check it against your model before turning it on**, because getting it wrong
  in this direction is silent. A model that does not continue reads the appended
  text as something *you* wrote and answers about it, so the stitched reply is
  the partial answer glued to a second, unrelated one — and the whole
  continuation budget is spent producing it. Measured over one OpenRouter
  endpoint, three runs each: `claude-haiku-4.5`, `gemini-3.1-flash-lite`,
  `mistral-small-3.2`, `llama-3.3-70b` and `deepseek-v4-flash-0731` continued
  every time, while `mimo-v2.5`, `glm-5.3-flash`, `deepseek-v4.1-flash`,
  `gpt-4.1-nano` and `gpt-5-nano` started over every time. The adapter does not
  predict it; the model does.

  The check is one request: put a partial sentence in an assistant message and
  see whether the reply carries on from it or repeats it.
- **`replay_reasoning`** — send the model its own reasoning back on each of its
  earlier replies, in the field it streamed on (`reasoning` or
  `reasoning_content`). Off by default. It helps on long tasks: over a task of
  110–300 commands, MiMo V2.6 Flash solved 7 of 8 sessions with its reasoning
  and 1 of 8 without, and DeepSeek V4 Flash needed a quarter fewer commands. On
  tasks of 5–14 requests it changed nothing but the bill, and made MiMo slower
  ([the trials](experiments/2026-11-preserved-reasoning/)).

  Whether to turn it on depends on the route as well as the model, and it can
  change from one day to the next. Some routes keep the reasoning on the
  server and put it back themselves: Command Code's MiMo route does, matching
  it by tool-call id, so there this setting adds nothing. Others discard
  what is sent: Command Code's DeepSeek route took it on 2026-11-26 and
  dropped it on 2026-11-27. On OpenRouter the route is the upstream provider:
  on 2026-11-27, 11 of 12 DeepSeek V4 Flash providers took it and Wafer did
  not, so a provider can be left out with
  `extra_params = {"provider": {"ignore": ["wafer"]}}`. To check a route,
  send the same request with and without an assistant message's
  `reasoning_content` and compare the prompt token counts;
  [`strip.py`](experiments/2026-11-preserved-reasoning/data/checks/strip.py)
  does this, and `strip_or.py` beside it does it per OpenRouter provider.

  The reasoning goes back only to the model that wrote it; after `/model`, the
  new model gets none of the old one's. It counts toward the context estimate,
  and when old tool results are cleared to make room, the reasoning of the
  same older replies goes with them. The session record keeps each reply's
  reasoning and its field, so a resumed session replays it as the live one
  did; records written before Strument kept the field replay none. Reasoning
  a model writes in an inline tag (`reasoning_tag`) is not replayed.
  Only the chat-completions adapters (`openai`, `openrouter`, `opencode`)
  accept it: the Anthropic and Responses dialects carry reasoning back only as
  signed or encrypted provider items, which Strument does not keep, so the
  setting is refused there rather than ignored.
- **`input_modalities`** — the kinds of content this model accepts, as a list.
  The only values are `"text"` and `"image"`; anything else is an error at load
  rather than a setting that quietly does nothing. Unset means text only, which
  is the safe default in both directions: a model that can see images but is not
  declared to still works, with images replaced by a line of text saying what
  was there, while the reverse would be a request the provider rejects.

  It is a *declaration*, not a switch — it says what the model can take, and
  Strument sends accordingly. What it changes is what happens to an image
  already in the conversation when you `/model` to something that cannot see
  one: rather than the session becoming unsendable, each image becomes a note
  naming the file and telling the model to say it could not see it.

  `strument model-config` fills this in from what the provider reports. On
  2026-09-14 OpenRouter listed image input for 274 of 445 models.
- **`input_cost`, `output_cost`** — price in **US dollars per million tokens**
  (e.g. `input_cost=3`), used as a *fallback estimate*. The per-turn cost line
  prefers the cost the provider reports for each request and falls back to these
  only when none is reported. OpenRouter reports it in-band — so any live
  discount is reflected and these go unused — while a plain OpenAI-compatible
  endpoint may not. Treat them as an approximate snapshot, not the source of
  truth. `strument model-config` fills them in; unset means no cost is shown when
  the provider reports none.
- **`extra_params`** — as on `provider()`, but per model; on a key clash the
  model's value wins over the provider's.
- **`headers`** — as on `provider()`, but per model. On a name clash, which is
  decided without regard to case, the model's value wins over the
  provider's, so the header is sent once.

### `env(name, default)`

Reads an environment variable at load time — the one impure built-in.

- **`name`** — the variable to read.
- **`default`** — returned when the variable is unset. Giving one is what makes
  the variable optional; omit it and an unset variable fails the load.

Omitting `default` makes the variable required; supplying any default makes it
optional.

```python
api_key = env("OPENROUTER_API_KEY")                # required; errors if unset
api_key = env("SOME_OPTIONAL_KEY", default="")     # "" if unset
base = env("STRUMENT_BASE_URL", default=None)      # None if unset
proxy = env("STRUMENT_PROXY", "")                  # positional, like get()
```

What counts is whether you passed `default`, not what you passed: `default=None`
makes the variable optional and yields `None`, which omitting the keyword does
not. Note that `provider()` wants a string for `api_key`, so an optional key
wants `default=""` rather than `default=None`.

"Fails the load" is a session. The commands that only read a config —
`strument config models`, `strument config default`, `strument trust` — read a
required variable that is unset as empty and name it on stderr instead, so they
still work on a machine that does not have your keys. A variable with a
`default` is not affected either way: it resolves to the default everywhere.

## Built-in values

### `platform`

Read-only facts about the machine, for a config that has to branch on the OS:

```python
sandbox = "landlock" if platform.system == "Linux" else ""
```

It imitates CPython's `platform` module rather than Go's vocabulary, because a
Starlark config is a Python dialect and the shape you reach for is the Python
one. So the values are the ones CPython would give you, not the ones Go uses
internally:

| attribute | example | source |
| --- | --- | --- |
| `platform.system` | `"Linux"`, `"Darwin"`, `"Windows"` | capitalized, never Go's `"linux"` |
| `platform.machine` | `"x86_64"`, `"aarch64"` | `uname` on Unix, never Go's `"amd64"` |
| `platform.bits` | `"64bit"` | pointer width |
| `platform.node` | `"houdini"` | hostname, `""` if unreadable |
| `platform.release` | `"6.18.5"` | `uname` release; `""` without `uname` |
| `platform.version` | `"#1 SMP ..."` | `uname` version; `""` without `uname` |

Values are case-sensitive: compare `platform.system` with `"Linux"`, not
`"linux"`.

CPython's `platform()` and `processor()` are **absent**. The listed attributes
are available instead.

The attributes are read-only, and `platform` is not a function — these are facts
about the host, not a computation.

## Model methods

### `model.with_extra_params(**overrides)`

Returns a copy of the model with `overrides` merged into its `extra_params`
(overrides win); the original is unchanged. Handy for a one-off tweak on top of a
factory:

```python
def flex(m):
    return m.with_extra_params(service_tier="flex")
```

## Aliases

An alias is just a `models` key, so the same model can appear under several:

```python
models["ds"] = models["deepseek-pro"]  # one model, two aliases
```

## `strument config`

Two subcommands read the *effective* config — the merge of your user config and
a trusted project `.strument.star`, resolved for the current project exactly as
a chat session resolves it:

```sh
strument config models    # the keys of `models`, one per line, sorted
strument config default   # the value of `default`
```

The output is plain text on stdout, one line per model alias, so it composes
with scripts and pipelines. `models` is sorted alphabetically, not in config
declaration order, so a script can rely on the order across edits.

`strument config path` prints where a config file is, whether or not it exists
yet, and `strument config edit` opens it; with `--config`, the user config is
the file it names. They take `--user` (the default) or
`--project`. Without an existing project config, `--project` picks
`.strument/config.star` in a project that already has a `.strument/` directory,
and `.strument.star` otherwise. Editing a project config untrusts it, so
`config --project edit` says when to run `strument trust` again.

The `edit` commands — this one and `strument history edit` — open the file with
`$VISUAL`, then `$EDITOR`, then a platform default: `vi` on Unix, and on Windows
the first of `edit` (Microsoft Edit) and `notepad` that is installed. The
variable holds a command rather than a program name, so `EDITOR="code --wait"`
works, and a path with spaces can be quoted. Windows has no editor that every
installation includes, so set `EDITOR` if you reach a Windows machine over SSH
and it has no `edit`: `notepad` would open a window you cannot see.

## `strument model-config`

Writing `context`, `max_output`, and the costs by hand for every model is
tedious, so `strument model-config` fetches them and prints a copy-pastable
block:

```sh
strument model-config anthropic/claude-haiku-4.5
```

```python
models = {
    "claude-haiku-4.5": model(
        openrouter,
        "anthropic/claude-haiku-4.5",
        display_name="Claude Haiku 4.5",
        context=200000,
        max_output=64000,
        input_cost=1,
        output_cost=5,
        cache=True,  # OpenRouter reports prompt caching for this model.
        # reasoning="low",  # Uncomment and set the effort: "low", "medium", or "high".
        # reasoning_tag="think",  # Uncomment if the model emits reasoning in inline tags.
    ),
}
```

It fills in the objective fields from OpenRouter's catalog — context size, max
output, costs in US dollars per million tokens, and `cache=True` where the model
supports caching — and leaves the judgment calls commented out for you. Each key
is the slug's core; rename it to the short alias you will actually type. The
output is a whole `models` dict, so it drops in as a new config; to add to one
that already defines `models`, merge the two dicts rather than pasting a second
`models =`.

Pass exact slugs. `--provider-name` sets the provider variable emitted in the
call (default `openrouter`), and output goes to stdout, so redirect or pipe it
wherever you like. Because `config.star` is almost Python, a Python formatter
such as `ruff format` or `black` will tidy the pasted blocks.

It authenticates with your OpenRouter key — from your config, or from
`OPENROUTER_API_KEY` — because anonymous catalog requests are rate-limited and
can get your IP blocked, and it caches each fetched model for a day under your
cache directory so repeated runs don't refetch. Pass `--proxy socks5://…` when
the catalog fetch itself must go through a proxy; otherwise it uses the global
[`proxy`](#proxy).

Strument maintains no model database. The catalog is fetched on demand and
catalog values are copied into your configuration; they are not updated
automatically.

## Project-local config

A project config can override settings from the user config, with the project
file winning according to each setting's merge rule. It is **inert until
trusted**: run `strument trust` in the directory (a direnv-style content-hash
gate), and re-run it after every edit. The same command also trusts the
project's [skills](#skills).

Write it in whichever of two places suits the project:

| path | for |
| --- | --- |
| `.strument.star` | a project whose whole Strument presence is a config |
| `.strument/config.star` | a project that already has `.strument/skills/` and would rather keep them together |

Neither is the migration target for the other, and neither takes precedence: a
project that has written **both** is refused at startup, naming both paths,
rather than being asked to guess which one you meant. A precedence rule would
make a config that is being ignored look exactly like one that is being
honoured — and it would let a file *added* to a repository silently change which
config is live.

Trust is recorded per absolute path, so moving a config between the two forms
needs a fresh `strument trust`. A config file still cannot `load()` a sibling:
the directory form buys colocation with skills, not splitting a config across
files.

### What `strument trust` shows you

Before it records anything, `strument trust` reads the config and prints what
trusting it would allow — the keys that reach outside the conversation or change
what runs, each with its specifics, and the remaining preferences by name:

```
/home/you/proj/.strument.star (new) grants:
  models         defines 2 aliases: big (llm.corp.internal:8443), fast (openrouter)
  shell          the model may run shell commands
  env_allow      model-run commands see: PATH, HOME, AWS_PROFILE
  auto_approve   stops asking before: websearch, bash
  sandbox        "": the sandbox is off
  and sets 3 preferences: default, max_steps, max_undo_turns

1 project skill to trust. A skill is instructions the model follows:
  /home/you/proj/.strument/skills/deploy/SKILL.md (new)
    deploy — Ship the current branch to production.
    allowed-tools: bash, read (advisory; Strument grants nothing from it)

Trust these? (y/N)
```

Each file is marked `new`, `changed`, or `unchanged` against what you last
approved. A run where everything is unchanged says so and asks nothing, so
re-running after editing one file in a project full of skills is cheap.

No value that came from `env()` is printed — a proxy built out of a variable
shows as `socks5://${PROXY_HOST}:1080` — and `env_set` shows variable names
without their values. An `api_key` is never shown at all. The `${NAME}` spelling
is shell-style on purpose: it is not the Starlark the file contains, so there is
nothing to mistake it for.

A variable that is not set **and has no `default`** is read as empty here, and
named on stderr, so a config written for another machine can still be
summarised. One that has a `default` resolves to it, exactly as it would in a
session, and is not mentioned. A session is stricter about the first case: an
`env()` with no `default` and no value is an error there, so trusting a config
is not a promise that it will load.

A config that does not load is **not** trusted, and the project's skills still
are. The refusal is not only about the summary being empty: a project config is
executed only once it is trusted, and its failure is fatal there, so recording
a broken one would stop Strument starting in that directory until you untrusted
it again. Left untrusted, it is ignored with a warning and the session runs.

`--yes` (`-y`) skips the question and keeps the summary, so a script still
leaves a record of what it granted. **Without a terminal and without `--yes`,
the command refuses** and exits non-zero rather than trusting unattended.

## Skills

A **skill** is a named set of task-specific instructions stored in a Markdown
file with YAML front matter. The model can request a skill by name.

Strument reads the [Agent Skills][agent-skills] format:

```markdown
---
name: release-notes
description: Draft release notes from the commits since the last tag.
---

Group the commits by kind, drop the mechanical ones, and lead with what a user
would notice. Keep it to one screen.
```

`name` and `description` are required, and the `name` must equal the directory
holding the file. `license`, `compatibility` and `allowed-tools` are read and
kept; **`allowed-tools` grants nothing** — every tool call a skill leads to goes
through the same permission gates as any other. Any other key is refused, with
a message naming the fields Strument does know: a skill written for another
harness fails loudly rather than half-working.

### Where skills live

| Path | Scope |
| --- | --- |
| `$XDG_DATA_HOME/strument/skills/<name>/SKILL.md` | every project |
| `<project>/.strument/skills/<name>/SKILL.md` | this project |
| `<project>/.agents/skills/<name>/SKILL.md` | this project |

`$XDG_DATA_HOME` defaults to `~/.local/share`, on every platform including
macOS — a skills tree is *data* the user installed (instructions with scripts,
references and assets beside them), not configuration, and the two live in
different places. A project root shadows the global one when both define a
skill with the same name.

### Trust

A global skill is usable as it stands: putting a file under your own data
directory is a deliberate act. A **project skill is inert until trusted**, the
same content-hash gate `.strument.star` uses and for the same reason — an
untrusted `SKILL.md` is text from whoever wrote the repository, and it would
otherwise be instructions a clone hands your model without asking.

```sh
strument trust    # in the project directory
```

One command covers the config and every skill in the project: they come from
the same author, so they are one decision. It shows each skill's declared name
and description, asks, and then names each file it trusted — see [What
`strument trust` shows you](#what-strument-trust-shows-you). Trust is over
content, so **re-run it after every edit** — an edited skill is not the skill
you approved.

A skill's `description` is the only part of it that can be summarised; the body
is prose your model will follow, and no listing can stand in for reading it.

`/skill` lists what the session found, marking anything untrusted and saying
how to allow it; `/skill <name>` puts one in the chat yourself. `/reload`
re-runs discovery, so trusting a skill in another window takes effect without
restarting.

[agent-skills]: https://code.claude.com/docs/en/skills

## The `recall` tool

`recall` searches the session record: every message of this session as it was
said, including turns that compaction has since summarized, rolled, or
cleared out of the conversation the model sees. Compaction keeps a session
inside the context window by forgetting; `recall` lets the model go back for
what it forgot without reading files or running commands again.

Its shape is grep's:

- `pattern`: a Go regular expression, searched as plain text when it does not
  parse;
- `from`: `"conversation"` (the default) for what the user and the model said,
  `"tools"` for tool output such as files read and commands run, or `"all"`;
- `ignore_case` and `context_lines`, as in grep;
- `newest`: how many matching messages to show, newest first (default 10, at
  most 50);
- `id`: a hit's id, such as `t4.3`, to see that message whole.

Matches in messages still in the conversation are counted rather than shown,
since the model can already see them. When the scope left matches out, the
result says so (for example, "3 more in tool output"). Earlier `recall`
results are not searched, so a search does not find itself.

The tool is offered from the first turn of any session that keeps a record,
which means any session without `--no-history`. It is offered from the start
rather than from the first compaction because a tool list that changes
mid-session confuses models and breaks the cached prompt prefix. It never
asks permission, since it reads nothing but the session's own record.

When `recall` is offered, two compaction texts point at it. The roll note says
the rest of the dropped turns is in the record, not that it is gone. A cleared
tool result's placeholder suggests `recall` with `from="all"` as well as
making the call again.

Why it is on by default:
[`doc/experiments/2026-10-recall-models`](experiments/2026-10-recall-models/README.md)
asked the models about facts they had worked out in turns that were later
compacted. On three models, with `recall` a rolled session answered 71 of 72
such questions, and without it none. Summaries keep more on their own (61 of
72), but a summary that has lost a fact tends to produce a confident wrong
answer rather than "I don't know".

## The `run_code` tool

`run_code(code)` runs a short JavaScript program and returns its last
evaluated value, with anything it printed through `console.log()` before it: a
calculator, a formatter, or one program that computes over several pieces of
data at once. The interpreter is [goja](https://github.com/dop251/goja), a
JavaScript engine written in Go — no cgo, no WebAssembly.

The language is standard JavaScript, not a subset: `let`/`const`, arrow
functions, classes, template literals, destructuring, spread, `try`/`catch`,
`Map` and `Set`, and `JSON`, `Math`, `RegExp` and `Date` all work. What is
missing is the host: this is not Node or a browser, so `require`, `import`,
`fs`, `path`, `process`, `fetch`, and timers do not exist. A reach for one is
answered in the error channel, with the substitute named, rather than in the
description, because the mistake is the first program of a session, written
before any description is consulted (see
`doc/experiments/2026-09-code-namespace/README.md`). The same channel answers
Python habits: `print()` points to `console.log()`, and `grep(pattern="x")` to
the options object.

One habit is accepted rather than answered: a `return` at the top level, which
many code-execution tools allow because they run a program as a function
body. A program that fails to compile on exactly that runs again as the body
of a function, and its value is what it returns. Error line numbers stay the
program's own.

It replaced Monty, a restricted Python interpreter compiled to WebAssembly,
after [`2026-09-run-code-arms`](experiments/2026-09-run-code-arms/README.md):
models took Monty for full Python and reached for `os`, `open` and `glob`,
while described as JavaScript they did not reach for Node, and correctness was
the same in both.

The interpreter itself has no filesystem and no network, and explicit
resource limits — 5 s of the program's own running time, 256 MiB of heap
growth, and 1,000 stack frames. The clock stops while a tool call the program
made is running, so a test suite or a prompt waiting on you does not spend it.
A program that runs away terminates on a limit rather than hanging the turn,
and a Ctrl-C stops it.

The program itself never asks permission; the tool calls it makes do, exactly
as they would if the model made them directly. It is announced like any other
tool call.

### The bridge

Inside a `run_code` program, every tool the session offers is callable as a
function except `run_code` itself, `interrupt` (a program returns; it does not
end the turn) and `ask_user_question` (the answer is for the model). Each call
does what the direct call does: an edit lands, with its diff and its `/undo`;
a command asks you first, or is judged by `approve_model`, as it would be;
a commit is a commit.

The observation tools — `read`, `grep`, `glob`, `ls`, `symbol` — take an options
object (`grep({pattern: "TODO", glob: "**/*.go"})`) or a leading positional
argument (`read("a.go")`), and each returns the same
text the tool itself would return, with its outcome line under the program
block that caused it — you see the same `Searched for …` line whether the
model called `grep` directly or from inside a program, minus the per-call
announcement: a "‹run_code› read" line before each outcome read as a separate
action the model had initiated, when it was downstream of the program already
on screen, and the turn's `Ran N lines of code calling …` summary already
attributes the run. A program may issue at most 50 bridged calls.

Three of the five exist in a **data shape** inside a program, which overrides
the tool's prose: `glob(pattern)` returns the matching paths as a list of
strings, `ls(path)` returns entries as `{path, is_dir, link}` objects, and
`grep` returns paths in files mode, `{path, count}` in count mode, and
`{path, line, text, match}` rows in content mode. The prose shape is for the
model; a program computes over a result. glob's prose (pattern echo,
glob-syntax notes) was being iterated as a string — one live session turned a
single call into 49 junk tool calls under the bridge cap — and a program
splitting grep's count output took its header line, "485 matches in 53
files:", for a file. An empty match is `[]`, a value to filter on. A result
past its limit throws rather than truncating, for the same reason `read_text`
does, and so does a grep whose `glob` or `path` admitted no files, since `[]`
there would read as "not found" when the pattern was never tested. Content
mode has no context lines in a program unless `context_lines` asks for them.
`read` and `symbol` still cross as prose.

`recall`, when the session offers it, is callable too, and only in a data
shape: `recall({pattern, from, ...})` or `recall("pattern")` returns matching
lines as `{id, turn, speaker, in_conversation, line, text, match}` objects,
including the lines still in the conversation (marked by `in_conversation`).

`bash` returns `{status, output, notice}` in a program: the exit status, what
the command printed, and Strument's note about the run. `edit`, `write` and
`commit` return their direct call's text, and throw when they did nothing — an
edit that does not match, a commit with nothing to commit. The rest return
their direct call's text.

A call that is declined throws `NotRun`, an `Error` subclass with `tool`,
`by` — `"user"`, `"approve_model"` or `"nobody"` — and `reason`. After one,
the program's later calls that would ask are refused without asking: you are
asked once per program, not once per iteration of its loop. The model reads
the program's result inside a fenced block, and Strument's account — what was
not run, and by whose decision — after it, where nothing the program returned
can reach. `bash`'s own result is fenced the same way, with the command's
output inside and Strument's notices outside. See
[`2026-11-bridge-all`](experiments/2026-11-bridge-all/README.md).

`strument tool run_code` runs a program with the same tools a turn has,
writing ones included, under your configuration, and asks at the terminal as
a session would; `--yes` works as chat's does. It is not a session, though:
there is no snapshot, no `/undo`, no record and no sandbox, so what a program
edits or runs there is yours to be careful with, as a command you typed would
be. Prompts and announcements go to stderr, and stdout is the result alone.

Trials so far have not earned the tool a default slot:
[`doc/experiments/2026-08-code-mode/README.md`](experiments/2026-08-code-mode/README.md)
found models did not call `run_code` at all (0/36) on an exploration task built to
need it, though a probe that named the tool got an immediate correct call.
