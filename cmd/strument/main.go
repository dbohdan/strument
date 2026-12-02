// Command strument is an AI pair-programming tool for the terminal.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"dbohdan.com/strument/internal/decide"
	"dbohdan.com/strument/internal/record"
	"dbohdan.com/strument/internal/webpage"
	"dbohdan.com/strument/internal/websearch"

	"github.com/alecthomas/kong"
	"golang.org/x/term"

	"github.com/gofrs/flock"

	"dbohdan.com/strument/internal/client"
	"dbohdan.com/strument/internal/coder"
	"dbohdan.com/strument/internal/config"
	"dbohdan.com/strument/internal/gitrepo"
	"dbohdan.com/strument/internal/history"
	"dbohdan.com/strument/internal/httpx"
	"dbohdan.com/strument/internal/llm"
	"dbohdan.com/strument/internal/modelconfig"
	"dbohdan.com/strument/internal/render"
	"dbohdan.com/strument/internal/repl"
	"dbohdan.com/strument/internal/sandbox"
	"dbohdan.com/strument/internal/skill"
)

var version = devVersion

// Flag values are written <lowercase> in angle brackets, matching what /help
// prints for slash commands — the notation is documented at the top of
// internal/repl/commands.go and the vocabulary is shared: <file>, <dir>,
// <name>, <alias>, <url>, <n>, <glob>, <text>. Kong would otherwise derive
// STRING and INT from the Go type, which says less and reads as a different
// program from the one the REPL is running.
//
// Enum flags are left alone: kong prints their default instead of a
// placeholder (--mode="files"), which already shows the shape of the value.
type chatCmd struct {
	Prompt     string   `aliases:"message"                                                                                                                                                 help:"Send one message, apply the edits, and exit (script mode)." placeholder:"<text>" short:"p"`
	Session    string   `help:"Session to work in; created if it does not exist (default: the last one used)."                                                                             placeholder:"<name>"                                              short:"s"`
	Continue   bool     `help:"Continue the session's previous conversation."                                                                                                              name:"continue"                                                   short:"c"`
	Model      string   `help:"Model alias to use; defaults to the alias set in the config."                                                                                               placeholder:"<alias>"                                             short:"m"`
	NoGit      bool     `help:"Disable git integration even inside a repository."                                                                                                          name:"no-git"`
	NoColor    bool     `help:"Disable ANSI color and styling."                                                                                                                            name:"no-color"`
	DarkMode   bool     `help:"Use colors suited to a dark terminal background."                                                                                                           name:"dark-mode"                                                  xor:"palette"`
	LightMode  bool     `help:"Use colors suited to a light terminal background."                                                                                                          name:"light-mode"                                                 xor:"palette"`
	NoCommits  bool     `help:"Keep git integration but never commit edits."                                                                                                               name:"no-commits"`
	NoHistory  bool     `help:"Do not save this session's history, undo record, or resume state."                                                                                          name:"no-history"`
	DryRun     bool     `help:"Show edits without writing files or committing them."                                                                                                       name:"dry-run"`
	NoShell    bool     `help:"Disable the model's bash tool."                                                                                                                             name:"no-shell"`
	Yes        []string `help:"Automatically approve prompts of these types: bash, webfetch, websearch, steps, context, add-output, all. Repeat the option or use a comma-separated list." placeholder:"<name>"`
	Unattended bool     `help:"Answer every prompt --yes does not approve with its safe answer: decline, or stop the turn. For scripts driving a terminal."`
}

func (c *chatCmd) Run() error {
	// First, because it validates nothing but what the user typed. A mistyped
	// permission name reported after a config or alias error is a mistyped
	// permission name the user fixes second.
	grants, err := coder.ParseGrants(c.Yes)
	if err != nil {
		return err
	}

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	root := cwd

	// Git is on by default inside a repository; the worktree root becomes
	// the project root (--no-git opts out).
	// Before the config is read, and so before env_set can touch PATH: see
	// gitrepo.gitBinary. Strument's own git is the one subprocess that still
	// inherits the API key, so which binary that name resolves to is settled
	// here rather than at each call.
	gitrepo.ResolveBinary()

	var repo *gitrepo.Repo
	if !c.NoGit {
		if g, err := gitrepo.Discover(root); err == nil {
			repo = g
			root = g.Root()
		}
	}

	cfg, err := config.Load(loadOptions(config.Options{ProjectRoot: root, Warn: warnNoticef}))
	if err != nil {
		return err
	}
	// The environment for everything Strument starts, then the zone for its own
	// clock. Two steps because setting TZ does not move Go's clock on its own —
	// ApplyTimeZone explains why, differently on each platform.
	if err := config.ApplyEnvSet(cfg.EnvSet); err != nil {
		return err
	}
	if msg := config.ApplyTimeZone(cfg.EnvSet); msg != "" {
		noticef("%s", msg)
	}
	// The project's state directory, and whatever the last session left in it.
	// Resolved before the model, because a remembered alias participates in
	// choosing one.
	projectRoot, rootErr := historyRoot()
	// Which conversation this run belongs to: whatever --session names,
	// otherwise whichever `current` names, otherwise the default.
	//
	// --session selects; it does not resume. -c resumes whatever was
	// selected, so `--session review -c` picks that conversation up and
	// `--session review` alone starts a fresh one in it. The plan had
	// --session resuming, which is wrong for the reason a resuming default is
	// wrong anywhere: doc/experiments/ runs hundreds of scripted invocations
	// per trial, and an arm that wanted its own cost rows would have replayed
	// a conversation into every one of them.
	session := history.DefaultSession
	var res history.Resume
	if rootErr == nil {
		session = history.CurrentSession(projectRoot)
	}
	if c.Session != "" {
		if err := history.ValidSessionName(c.Session); err != nil {
			return err
		}
		session = c.Session
	}
	if rootErr == nil {
		res = history.LoadResume(projectRoot, session)
	}

	// -m beats a remembered alias beats the config's default.
	alias := c.Model
	fromResume := false
	if alias == "" && res.Model != "" {
		alias, fromResume = res.Model, true
	}
	if alias == "" {
		alias = cfg.Default
	}
	model, ok := cfg.Models[alias]
	if !ok && fromResume {
		// An alias can be renamed out of the config between sessions. That is
		// not the user's mistake here and must not stop them starting.
		noticef("remembered model %q is no longer in the config; using %q.", alias, cfg.Default)
		alias, ok = cfg.Default, true
		model = cfg.Models[alias]
	}
	if !ok {
		return fmt.Errorf("unknown model alias %q (aliases: %s)", alias, strings.Join(slices.Sorted(maps.Keys(cfg.Models)), ", "))
	}

	cdr := coder.New(root, model)
	cdr.Platform.LaunchDir = launchDir(cwd, root)
	cdr.Build = buildInfo()
	cdr.Session = session
	cdr.DryRun = c.DryRun
	cdr.Client = client.ForProvider(model.Provider)
	cdr.ConsultClient = func(m *config.Model) llm.ModelClient { return client.ForProvider(m.Provider) }
	cdr.Allowance = func(m *config.Model) coder.AllowanceReader {
		if read := client.GoAllowance(m.Provider); read != nil {
			return read
		}
		return nil
	}
	// Every config-to-coder assignment lives in ApplyConfig, which /reload also
	// calls. Adding one here instead is the bug that made three reloads look
	// like they had worked; internal/repl's reload test guards against it.
	cdr.ShellWithheld = c.NoShell
	cdr.CommitsWithheld = c.NoCommits
	// Before ApplyConfig, which fills in the config half. The first version of
	// this set it *after*, so auto_approve was written to a nil Grants and
	// silently dropped -- found by running the binary, not by a test.
	cdr.Grants = coder.NewGrants(grants)
	coder.ApplyConfig(cdr, cfg)
	if std, ok := cdr.Out.(*coder.StdOutput); ok {
		// Script mode's output; the REPL swaps in its own and reads the setting
		// from the config it already carries.
		std.Thinking = coder.ThinkingDisplay(cfg.ReasoningDisplay)
	}
	cdr.Confirm = coder.AutoConfirmer{Granted: cdr.Grants.Effective, Fallback: terminalConfirmer{unattended: c.Unattended}}
	applyEgressConfig(cdr, cfg)
	cdr.Skills = discoverSkills(root)
	if repo != nil {
		repo.CommitTrailer = gitrepo.Trailer(model.ReadableName())
		repo.Sign = cfg.GitSign
		cdr.Repo = repo
		cdr.Platform.InGit = true
	}

	// --no-history means leave no trace: no transcript, no input history, no
	// resume file, and no directory created to hold them. Reading what a past
	// session left is still fine — that writes nothing, and refusing it would
	// make the flag a bigger behavior change than its name suggests.
	keepState := !c.NoHistory && rootErr == nil
	// On every startup, not only when this project has no state yet. That is
	// the load-bearing half, and a control confirms it: making the scan
	// conditional on a missing state directory takes the hint from 1 to 0 in
	// the case the feature exists for — a user who renamed a project, did not
	// notice the history was gone, and had a session anyway. That session
	// creates state at the new path, and a conditional scan would go quiet
	// exactly then.
	//
	// It also runs before EnsureProjectDir, so nothing has been written when
	// the hint prints. That ordering is a sequencing preference and not a
	// behavioural one: the same control, moved, changes no output, because
	// creating *this* project's directory does not touch the orphan whose path
	// is gone. Said plainly because an earlier draft of this comment claimed
	// otherwise.
	if keepState {
		hintAtRenamedProject(projectRoot)
	}
	// The record segment for whichever conversation is active. nil when the
	// session leaves no trace.
	var slog *sessionLog

	stateDir := ""
	if keepState {
		dir, err := history.EnsureProjectDir(projectRoot, projectRootCommit(projectRoot))
		if err != nil {
			keepState = false
		} else {
			stateDir = dir
			// One harness per project root at a time: two copies would otherwise
			// append to, and atomic-rename over, each other's transcript, cost
			// ledger, and undo spill, silently corrupting them. The lock is held
			// for the whole session and dropped on return (Close unlocks and
			// closes the fd), so a crash or kill cannot leave a stale lock the
			// way a PID-file scheme would.
			lk, locked, err := acquireProjectLock(projectRoot)
			if err != nil {
				return fmt.Errorf("could not lock the project state directory %s: %w", dir, err)
			}
			if !locked {
				return fmt.Errorf("an instance is already running in this project (%s); exit it before starting another", dir)
			}
			defer lk.Close()

			// A named session is created on first use, and becomes the one a
			// bare `strument` picks up next time. Only when it was named:
			// reading `current` must not rewrite it, or every run would
			// reorder the sessions by accident.
			if _, err := history.EnsureSessionDir(projectRoot, session); err != nil {
				noticef("could not create the session directory: %v", err)
			} else if c.Session != "" {
				if err := history.SetCurrentSession(projectRoot, session); err != nil {
					noticef("could not record %s as the current session: %v", session, err)
				}
			}
		}
	}

	// Confinement goes on here, after the state directory exists and the lock is
	// held, and before anything the model can influence has run.
	//
	// Landlock is monotonic and applies to the whole process, so this is the
	// only chance: after this line nothing — not this process, not any command
	// it spawns, not a bug in the edit tools — can write outside the set below.
	// Applying it to Strument itself rather than to a re-exec'd child per
	// command is what makes it cover the seams for free, including runCheck,
	// which reaches exec.CommandContext directly and never touches
	// CommandRunner.
	//
	// The cost of that choice, documented rather than hidden: /run is confined
	// too, even though the user typed it, because there is no way to hold back
	// a right and hand it out later.
	// The file tools get the same explicit writable roots as the sandbox, but
	// independently of it: on macOS/Android (and with sandbox = "") Landlock
	// never runs, so this is the only write boundary that widens. Frozen here
	// for the session — /reload does not change it (commands.go warns).
	cdr.WriteRoots = slices.Clone(cfg.SandboxWrite)

	cdr.Sandbox = coder.SandboxState{Required: cfg.Sandbox != ""}
	if cfg.Sandbox == config.SandboxLandlock {
		// The global state root is granted beside the project's directory
		// under it: the per-provider usage ledgers live there, and a ruleset
		// that names only the project directory denies every write to them
		// with no turn to show for it.
		globalState, err := history.StateDir()
		if err != nil {
			globalState = ""
		}
		writable := sandbox.DefaultWritable(projectRoot, stateDir, globalState, cfg.SandboxWrite)
		policy := sandbox.Policy{Writable: writable}
		if err := policy.Apply(); err != nil {
			cdr.Sandbox.Unavailable = err.Error()
			// In every mode, not just the banner's. This changes what the
			// session can do — the model cannot run a command at all — and a
			// scripted run would otherwise meet a wall of refusals with nothing
			// on screen to say why.
			noticeWith(fmt.Sprintf("a sandbox is required but unavailable (%v).", err),
				"The model cannot run commands. /run still works, or set `sandbox = \"\"` in your config.")
		} else {
			cdr.Sandbox.Active = true
			// What was enforced, not what was asked for. Granted drops the
			// paths that did not exist to anchor a rule to, so neither
			// /sandbox nor the hint on a denied command can promise a write
			// the kernel is about to refuse.
			granted := policy.Granted()
			cdr.Sandbox.Writable = granted
			cdr.Sandbox.Skipped = missingPaths(cfg.SandboxWrite, granted)
			warnSkippedWriteRoots(cdr.Sandbox.Skipped)
		}
	}

	if keepState {
		// The session's durable record, one segment per process start.
		//
		// Gated on keepState, unlike the --jsonl flag it replaces: that flag
		// was independent of it, so `--no-history --jsonl x` recorded the
		// session anyway. --no-history means leave no trace, and this is now
		// the trace.
		//
		// A segment that cannot be opened is a notice rather than a failure.
		// The user asked for a coding session; the record is instrumentation,
		// and the same judgement the ledger and the undo record already make.
		slog = &sessionLog{projectRoot: projectRoot}
		if err := slog.Open(session); err != nil {
			noticef("could not open the session log, so this run is not recorded: %v", err)
			slog = nil
		} else {
			defer func() { _ = slog.Close() }()
			cdr.Recorder = slog
			cdr.RecordSession(alias)
		}

		// A callback, so the coder stays ignorant of where state lives. A write
		// failure is not worth interrupting a turn over: the ledger is a record
		// to read later, and the usage line has already told the user the
		// numbers.
		cdr.RecordUsage = func(u coder.TurnUsage) {
			_ = history.AppendCost(projectRoot, history.CostEntry{
				// The coder's own name for the conversation, not the one
				// resolved at startup: /session can change it, and a cost row
				// filed under the session the process began in would be wrong
				// about the turn it describes.
				Session:         cdr.Session,
				Model:           u.Model,
				TokensSent:      u.TokensSent,
				TokensRecv:      u.TokensRecv,
				CacheRead:       u.CacheRead,
				CacheWrite:      u.CacheWrite,
				Cost:            u.Cost,
				Estimated:       u.Estimated,
				Steps:           u.Steps,
				FilesChanged:    u.FilesChanged,
				TokensPerSecond: u.TokensPerSecond,
			})
			// The per-provider ledger, beside the per-project one. The same
			// accounting filed twice, because "what did this turn cost the
			// project" and "what is this provider costing me" are different
			// questions with different scopes: the provider's rows live in one
			// global place, whatever project the turn ran in. Gated with
			// keepState like the ledger: a session that leaves no trace leaves
			// none here either.
			//
			// A write failure is said, not swallowed. The `_ =` here once hid
			// a real bug for its whole life: under the sandbox the global
			// state root was not writable, every row failed with EACCES, and
			// nothing anywhere said so — /usage reported empty while the usage
			// line on screen showed the spend. Silent loss of a ledger is how
			// a record stops being a record.
			if u.Provider != "" {
				if err := history.AppendUsage(u.Provider, history.CostEntry{
					Model:      u.Model,
					TokensSent: u.TokensSent,
					TokensRecv: u.TokensRecv,
					CacheRead:  u.CacheRead,
					CacheWrite: u.CacheWrite,
					Cost:       u.Cost,
					Estimated:  u.Estimated,
				}); err != nil {
					noticef("could not record usage for provider %q: %v", u.Provider, err)
				}
			}
		}

		// Heavy tool payloads go beside the record rather than into it, so
		// that pruning them later is an unlink rather than a rewrite of the
		// timeline. Gated on keepState with everything else: there is nowhere
		// to put a blob in a session that leaves no trace.
		cdr.PutBlob = func(data []byte) (string, error) {
			return history.PutBlob(projectRoot, data)
		}

		// What the recall tool searches. Gated on keepState with the rest: a
		// session that leaves no trace has no record.
		cdr.SessionRecords = func() []record.Record {
			records, _, _ := history.ReadSessionRecords(projectRoot, cdr.Session)
			return records
		}

		// One retention depth for the live stack and the saved one, so /undo
		// reaches as far in this session as it will after a restart. ApplyConfig
		// has already set MaxUndoTurns from `undo_turns` (or the default), and
		// the writer is told the same number rather than enforcing its own.

		// The undo record, which is the only one there is without git. A write
		// failure is worth a word here, unlike the ledger above: the user would
		// otherwise believe a turn is undoable tomorrow when it is not.
		cdr.SaveUndo = func(stack []coder.UndoTurn, last string, pending coder.Pending) {
			st := history.UndoState{
				Last: last, Uncommitted: cdr.NewestTurnUncommitted(),
				Pending: pending.Edits, Baseline: pending.Baseline,
			}
			for _, turn := range stack {
				t := history.UndoTurn{Commits: turn.Commits}
				for _, e := range turn.Edits {
					t.Entries = append(t.Entries, history.UndoEntry{
						Path: e.Path, Before: e.Before, After: e.After,
						Existed: e.Existed, Mode: e.Mode,
					})
				}
				st.Turns = append(st.Turns, t)
			}
			if err := history.SaveUndo(projectRoot, cdr.Session, st, cdr.MaxUndoTurns); err != nil {
				noticef("could not save the undo record; /undo will not be able to restore this turn's changes: %v", err)
			}
		}
	}
	// A roll drops the oldest turns and leaves recall to find their work, and
	// recall searches the session record. Without one, rolled-away work is
	// gone. Said once here.
	if cdr.SessionRecords == nil {
		noticef("this session keeps no record (--no-history), so turns dropped to fit the context window cannot be searched again")
	}

	// --continue restores the conversation itself.
	//
	// It used to generate session notes instead: ~300 words of third-person
	// summary, which was the best available answer while the conversation did
	// not survive the process. It does now. Summarizing a conversation that is
	// sitting right there would put a lossy paraphrase beside the thing it
	// paraphrases, competing for the model's attention and able to contradict
	// it — and the job notes are genuinely the answer to is carrying context
	// *across* sessions, which resuming one does not do.
	restoreNote := ""
	if c.Continue && keepState {
		restoreNote = restoreConversation(cdr, projectRoot, session)
	}
	// After the conversation, which would replace the note this adds; before
	// the REPL's restore of the undo stack, which then reads the state this
	// leaves. Both modes come through here, scripted runs included, though
	// only the REPL restores the stack.
	if keepState {
		// The model's uncommitted work from the last run comes back in every
		// mode, unlike the undo stack below: it is a fact about the working
		// tree rather than about the conversation, and a scripted "commit
		// your changes" has to find what the last run wrote.
		u := history.LoadUndo(projectRoot, session)
		cdr.RestorePending(coder.Pending{Edits: u.Pending, Baseline: u.Baseline})
		recoverExitedTurn(cdr, projectRoot, session)
	}

	if c.Prompt == "" {
		// Restoring only in the REPL keeps a scripted run reproducible from its
		// own arguments: `strument -p ...` should send what it was told to.
		note := restoreNote
		if rootErr == nil {
			note = strings.TrimSpace(note + "\n" + restoreSession(cdr, projectRoot, session))
		}
		return c.runREPL(cfg, cdr, repo, slog, alias, projectRoot, keepState, note)
	}

	// Script mode has no banner, so the restore goes to stderr: a human sees
	// that a conversation was loaded and paid for, and a script reading stdout
	// is not given a line it did not ask for.
	if restoreNote != "" {
		noticef("%s", restoreNote)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, repl.UserInterruptSignal())
	defer stop()
	defer watchExitSignals(cdr, nil)()

	msg, err := scriptMessage(c.Prompt)
	if err != nil {
		return err
	}
	cdr.Run(ctx, msg)
	// A scripted run that got no answer must not exit 0. `strument -p …` used
	// to report success after a refused key or a dead endpoint: the diagnostic
	// went to stderr and the status said everything was fine, so a script
	// driving it could not tell a rejected request from an empty reply the
	// model meant. OutcomeFailed is the case where the send produced nothing —
	// a non-retryable error, a retry ladder run out, or an empty response.
	//
	// Only that one. A truncated answer (OutcomeOutputExhausted) is still an
	// answer, and the interrupt outcomes are the human's own doing.
	//
	// The error carries no detail because the detail was printed where it
	// happened; this line exists to make main exit non-zero, and to say that
	// the status is a consequence of the failure just above it.
	if cdr.LastOutcome() == coder.OutcomeFailed {
		return errors.New("the model gave no answer; see the message above")
	}
	return nil
}

// historyRoot is the project a transcript belongs to.
//
// It is the git worktree root wherever there is one and the working directory
// otherwise, and it is deliberately independent of --no-git. That flag says how
// a turn is committed, not which project you are in: working on one repository
// sometimes with git and sometimes without should leave one transcript, not two
// scattered by a flag whose name does not hint at it.
//
// chat and history used to derive this separately — chat honoring --no-git,
// history not — so `chat --no-git` in a subdirectory filed the transcript under
// the subdirectory while `strument history` reported the repository root. Two
// paths, two hashes, and no way to find your own history. One function now, so
// they cannot drift again.
func historyRoot() (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return historyRootFrom(cwd), nil
}

func historyRootFrom(dir string) string {
	if g, err := gitrepo.Discover(dir); err == nil {
		return filepath.Clean(g.Root())
	}
	return filepath.Clean(dir)
}

// hintAtRenamedProject prints one line when this project's recorded history
// appears to be sitting under a path that no longer exists.
//
// It only ever prints. The evidence — the recorded path is gone and the git
// root commit matches — is portable and survives a rename, a move across
// filesystems and a restore from backup, but it cannot tell two clones of one
// repository apart, since they share a root commit. Adopting on that would
// attach the wrong project's transcript, so a person types the command.
//
// This goes to stderr rather than through Output.Toolf: the Output does not
// exist this early, and the scan has to run before the state directory is
// created. The other startup notices — an untrusted project config, untrusted
// skills — take the same route for the same reason.
func hintAtRenamedProject(projectRoot string) {
	orphan, ok, err := history.FindOrphan(projectRootCommit(projectRoot))
	if err != nil || !ok {
		return
	}
	if history.IsDismissed(projectRoot, orphan.Dir) {
		return
	}
	dir, err := history.ProjectDir(projectRoot)
	if err == nil && dir == orphan.Dir {
		return
	}
	turns := "history"
	if orphan.Turns > 0 {
		turns = render.Plural(orphan.Turns, "turn", "turns")
	}
	noticeWith(
		fmt.Sprintf("this project also has %s recorded under %s, which no longer exists.",
			turns, orphan.Root.Path),
		"Merge saved state: strument project adopt "+orphan.Root.Path,
		"Dismiss this notice: strument project ignore "+orphan.Root.Path,
	)
}

// projectRootCommit is the witness recorded in a project's state directory, so
// a renamed directory can be recognized as the same project. "" for a project
// with no repository, or one whose history has more than one root.
//
// It discovers the repository itself rather than reusing the session's, on
// purpose: --no-git withholds git from the *session* while the project root is
// still the worktree, exactly as historyRootFrom above already assumes. Reading
// the witness from the session's repo would leave --no-git projects
// unmatchable, which is a silent asymmetry between two flags that have nothing
// to do with each other. Nothing is written to the repository either way.
func projectRootCommit(projectRoot string) string {
	g, err := gitrepo.Discover(projectRoot)
	if err != nil {
		return ""
	}
	return g.RootCommit()
}

// acquireProjectLock takes a non-blocking exclusive advisory lock on the
// project's state directory, so two harness copies keyed to the same root
// cannot write its transcript, cost ledger, or undo spill concurrently. The
// returned *Flock must be Closed to release the lock; Close also closes the
// underlying file descriptor, and the kernel drops the lock if the process
// exits without it. A false locked means another instance holds it; the error
// is non-nil only for genuine failures (a missing directory is not one — the
// caller has just created it).
// lockStateDir takes the same lock as acquireProjectLock, but on a state
// directory named directly rather than derived from a project root. Adopting
// needs it: the source directory's project may not exist any more, so there is
// no root to derive its lock path from.
func lockStateDir(dir string) (*flock.Flock, bool, error) {
	lk := flock.New(filepath.Join(dir, "lock"))
	locked, err := lk.TryLock()
	if err != nil {
		_ = lk.Close()
		return nil, false, err
	}
	if !locked {
		_ = lk.Close()
		return nil, false, nil
	}
	return lk, true, nil
}

func acquireProjectLock(projectRoot string) (*flock.Flock, bool, error) {
	p, err := history.LockPath(projectRoot)
	if err != nil {
		return nil, false, err
	}
	lk := flock.New(p)
	locked, err := lk.TryLock()
	if err != nil {
		_ = lk.Close()
		return nil, false, err
	}
	if !locked {
		_ = lk.Close()
		return nil, false, nil
	}
	return lk, true, nil
}

// restoreSession brings back what the last session left besides its
// conversation: the undo record. It returns a line for the banner, or "".
func restoreSession(cdr *coder.Coder, projectRoot, session string) string {
	// The undo record comes back before anything else, and silently: it changes
	// nothing the user can see until they type /undo, and announcing "3 turns
	// are undoable" on every start would be noise for a fact they can ask for.
	// It is safe to restore optimistically because UndoLastTurn refuses any file
	// whose contents no longer match what Strument wrote.
	if u := history.LoadUndo(projectRoot, session); len(u.Turns) > 0 || u.Last != "" {
		stack := make([]coder.UndoTurn, 0, len(u.Turns))
		for _, t := range u.Turns {
			turn := coder.UndoTurn{Commits: t.Commits, Edits: make([]coder.TurnEdit, 0, len(t.Entries))}
			for _, e := range t.Entries {
				turn.Edits = append(turn.Edits, coder.TurnEdit{
					Path: e.Path, Before: e.Before, After: e.After,
					Existed: e.Existed, Mode: e.Mode,
				})
			}
			stack = append(stack, turn)
		}
		cdr.SetUndoStack(stack)
		cdr.RestoreLastCommit(u.Last)
	}

	// AGENTS.local.md, the user's private counterpart to AGENTS.md, is kept
	// out of git's view on first sight if nothing ignores it yet, so it stays
	// out of commits. A write to the user's repository is said, however small.
	if _, err := os.Stat(filepath.Join(projectRoot, coder.AgentsLocalFileName)); err == nil &&
		cdr.KeepAgentsLocalUncommitted() {
		return fmt.Sprintf("Added %s to .git/info/exclude, so it stays out of commits.", coder.AgentsLocalFileName)
	}
	return ""
}

// saveResumeFunc returns the callback the REPL calls after a command changes
// what a resume would restore, or nil when this session leaves no trace.
//
// The alias is recorded only when it differs from the config's default. That is
// a simpler rule than "explicitly chosen" and a more robust one: recording the
// default would pin a project to whatever it happened to be the first time the
// project was opened, so that later editing `default` in config.star would
// mysteriously not take effect there. It also gives an obvious way out —
// switching back to the default stops the pinning.
//
// defaultAlias is asked at each save rather than read once, because /reload can
// change `default` mid-session. Compared against the startup value, a session
// still on the old default after the edit saved nothing, and the next start
// quietly moved it to the new one.
func saveResumeFunc(cdr *coder.Coder, defaultAlias func() string, projectRoot string, keepState bool) func(alias string) {
	if !keepState {
		return nil
	}
	return func(alias string) {
		var res history.Resume
		if alias != defaultAlias() {
			res.Model = alias
		}
		_ = history.SaveResume(projectRoot, cdr.Session, res)
	}
}

// restoreConversation rebuilds a session's conversation from its record and
// hands it back to the coder, returning the line to tell the user, or "" when
// there was nothing to restore.
//
// Everything it needs is already on disk: the record holds every message in
// order, and the blob store holds whatever was too big to keep inline. What it
// adds is the seam — a conversation made by a different model is announced as
// one, because an assistant turn is otherwise read by the next model as its
// own past self.
//
// A failure here is a notice, not an exit. The session still works without its
// history, and refusing to start because a year-old segment will not parse
// would be the wrong trade.
func restoreConversation(cdr *coder.Coder, projectRoot, session string) string {
	records, missing, err := history.ReadSessionRecords(projectRoot, session)
	if err != nil {
		noticef("could not read the session record, so this session starts empty: %v", err)
		return ""
	}
	msgs, stats := coder.MessagesFromRecords(records)
	if len(msgs) == 0 {
		return ""
	}
	cdr.SeedTokenScale(stats)
	cdr.RestoreHistory(msgs, stats.Turns)
	note := stats.RestoreNote()
	if missing > 0 {
		// The pruning this is the other half of: a payload that was deleted
		// leaves the description the record kept beside it, and the model is
		// told in words that the result is no longer stored. Say so here too,
		// because a conversation quietly missing three tool results is the
		// kind of thing that is invisible until it matters.
		note += fmt.Sprintf(" %s %s been pruned.",
			render.Plural(missing, "stored payload", "stored payloads"),
			map[bool]string{true: "has", false: "have"}[missing == 1])
	}
	return note
}

// paletteTheme picks the color palette from the --dark-mode/--light-mode
// flags (mutually exclusive), defaulting to the default palette.
func (c *chatCmd) paletteTheme() render.Theme {
	switch {
	case c.DarkMode:
		return render.DarkTheme()
	case c.LightMode:
		return render.LightTheme()
	default:
		return render.DefaultTheme()
	}
}

// terminalSize reports stdout's width and height for the horizontal rules,
// falling back to 80x24 when stdout is not a terminal.
func terminalSize() (int, int) {
	if w, h, err := term.GetSize(int(os.Stdout.Fd())); err == nil && w > 0 {
		return w, h
	}
	return 80, 24
}

// runREPL starts the interactive session.
func (c *chatCmd) runREPL(cfg *config.Config, cdr *coder.Coder, repo *gitrepo.Repo, slog *sessionLog,
	alias, projectRoot string, keepState bool, resumeNote string,
) error {
	// Scoped to the project like the transcript, in the directory Run already
	// created — and suppressed with it when the session leaves no trace.
	var inputHistory string
	if keepState {
		inputHistory, _ = history.InputHistoryPath(projectRoot)
	}
	// The REPL owns the config after startup (/reload replaces it), so anything
	// built here that needs a config value later asks the REPL for it. Called
	// only once r is assigned, from commands the REPL itself dispatches.
	var r *repl.REPL
	currentDefault := func() string { return r.Config().Default }
	r, err := repl.New(repl.Options{
		Coder:       cdr,
		Config:      cfg,
		Git:         repo,
		ModelAlias:  alias,
		ResumeNote:  resumeNote,
		SaveResume:  saveResumeFunc(cdr, currentDefault, projectRoot, keepState),
		ApplyEgress: applyEgressConfig,
		MakeClient:  func(m *config.Model) llm.ModelClient { return client.ForProvider(m.Provider) },
		ReloadConfig: func() (*config.Config, error) {
			return config.Load(loadOptions(config.Options{ProjectRoot: cdr.Root, Warn: warnNoticef}))
		},
		Rediscover: func() []skill.Skill { return discoverSkills(cdr.Root) },
		Sessions:   sessionOps(cdr, currentDefault, projectRoot, slog, keepState),
		Color:      !c.NoColor && stdoutIsTerminal() && os.Getenv("NO_COLOR") == "",
		IsTerminal: drivingATerminal,
		// Only stdin: `strument | tee log` still has a human to ask.
		StdinIsTerminal: func() bool { return isTerminal(os.Stdin) },
		Unattended:      c.Unattended,
		HistoryFile:     inputHistory,
		Version:         version,
		Theme:           c.paletteTheme(),
		GetSize:         terminalSize,
	})
	if err != nil {
		return err
	}
	defer r.Close()
	defer watchExitSignals(cdr, func() { _ = r.Close() })()
	// Route confirms through readline; a --yes name answers first. The asker
	// has no auto variant: --yes answers permission prompts, and a question is
	// the model asking for information it cannot proceed without.
	cdr.Confirm = coder.AutoConfirmer{Granted: cdr.Grants.Effective, Fallback: r.Confirmer()}
	cdr.Asker = r.Asker()
	return r.Run(context.Background())
}

func stdoutIsTerminal() bool { return isTerminal(os.Stdout) }

// drivingATerminal reports whether a human is at both ends: line editing needs
// stdin, and the banner, the per-prompt rules, and the "Waiting for <model>"
// line need stdout.
//
// The REPL has had this seam since it was written — Options.IsTerminal, with
// interactive() defaulting to true when it is nil — and main never wired it, so
// the real binary always believed it was interactive. Piping its output
// therefore wrote the banner, a full-width rule before every prompt, and the
// waiting line's "\r\x1b[K" erase into the file.
//
// That last one was not merely ugly. A trial scored answers with a line anchor,
// and the stray erase sequence sat at the start of the line it was anchored to,
// so half the sessions read as unanswered and a real effect (10/12 vs 5/12)
// came back as a clean null (5/12 vs 4/12, p=1.0). See doc/experimenting.md.
//
// Gating on Color instead would have been the wrong fix: NO_COLOR=1 in a real
// terminal would then leave the waiting line on screen, unerased, forever.
// Colour and terminal-ness are different questions.
func drivingATerminal() bool {
	return isTerminal(os.Stdin) && isTerminal(os.Stdout)
}

// terminalConfirmer asks y/n questions on the terminal in script mode, where
// there is no REPL and so no readline and no theme.
//
// It shows the same three parts in the same order as the REPL's confirmer, and
// defaults the same way. Script mode quietly dropping the model's reasoning was
// the Stage 9 bug; a confirmation that showed less here than there, or meant
// something different by Enter, would be the same bug at the one prompt where
// being wrong costs the most.
// stdinReader is shared across confirmations. A fresh bufio.Reader per prompt
// would refill from the pipe and then be discarded along with whatever it had
// buffered past the line it used, which loses input that was never answered.
var stdinReader = bufio.NewReader(os.Stdin)

// terminalConfirmer asks at the terminal. unattended answers every prompt
// with its safe answer instead, as when there is no terminal (--unattended).
// terminalConfirmer asks at the terminal. Its prompts go to out, stdout when
// nil; `strument tool` sends them to stderr, because its stdout is the
// tool's result alone.
type terminalConfirmer struct {
	unattended bool
	out        io.Writer
}

func (t terminalConfirmer) w() io.Writer {
	if t.out == nil {
		return os.Stdout
	}
	return t.out
}

func (t terminalConfirmer) Confirm(req coder.ConfirmRequest) coder.ConfirmResult {
	switch {
	case req.Command != "":
		// Sanitized like every field below: the command is the text being
		// approved, and an escape sequence in it could redraw the line read.
		if req.Purpose != "" {
			fmt.Fprintln(t.w(), "‹shell›", render.Sanitize(req.Purpose))
		} else {
			fmt.Fprintln(t.w(), "‹shell› (no purpose given)")
		}
		fmt.Fprintln(t.w(), render.ShellCommand(req.Command, true))
	case req.URL != "":
		// The second confirmer, and it has to show what the first one shows.
		// It did not, and the prompt read "Fetch this page? (Y/n)" with no page
		// named — a question nobody could answer, which a pty run surfaced and
		// no unit test would have. No hyperlink here: this surface has no
		// color gate to hang one on.
		if req.Purpose != "" {
			fmt.Fprintln(t.w(), "‹webfetch›", req.Purpose)
		} else {
			fmt.Fprintln(t.w(), "‹webfetch› (no purpose given)")
		}
		fmt.Fprintln(t.w(), render.Sanitize(req.URL))
	case req.ConsultModel != "":
		fmt.Fprintln(t.w(), "‹consult›", render.Sanitize(req.ConsultModel))
		fmt.Fprintln(t.w(), render.Sanitize(req.ConsultQuestion))
		for _, f := range req.ConsultFiles {
			fmt.Fprintln(t.w(), "+", render.Sanitize(f))
		}
	case req.Path != "":
		fmt.Fprintln(t.w(), "‹read›")
		fmt.Fprintln(t.w(), render.Sanitize(req.Path))
	}
	// approve_model's verdict, after the command it is about, as the REPL shows
	// it. Missing here at first: the REPL got the note and this surface did
	// not, and only a pty run through script mode showed the prompt without it.
	if req.Note != "" {
		fmt.Fprintln(t.w(), req.Note)
	}

	// The REPL's rlConfirmer declines rather than reading when nobody is at
	// the keyboard; this surface follows, so the two mean the same thing. Only
	// stdin is consulted: redirecting output does not take the human away.
	if t.unattended || !isTerminal(os.Stdin) {
		// The same advice the REPL gives, and for the same reason: name the
		// flag that would have answered *this* prompt rather than the nearest
		// of two.
		why := "this prompt requires an interactive terminal"
		if t.unattended {
			why = "this session runs unattended"
		}
		if req.Grant == "" {
			fmt.Fprintf(t.w(), "Declined: %s, and this prompt cannot be approved with `--yes`.\n", why)
			return coder.ConfirmResult{Unattended: true}
		}
		fmt.Fprintf(t.w(), "Declined: %s. Pass `--yes %s` to approve it automatically.\n", why, req.Grant)
		return coder.ConfirmResult{Unattended: true}
	}

	fmt.Fprintf(t.w(), "%s (Y/n) ", req.Prompt)
	line, err := stdinReader.ReadString('\n')
	if err != nil {
		// No answer available at all — a closed or redirected stdin. Declining
		// is the safe reading: nobody is there to have meant yes. Said, and on
		// its own line: the prompt left the cursor after "(Y/n) ", and the next
		// message used to run on from there.
		fmt.Fprintln(t.w())
		fmt.Fprintln(t.w(), "Declined: no answer was given.")
		return coder.ConfirmResult{}
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "", "y", "yes":
		return coder.ConfirmResult{Yes: true}
	default:
		return coder.ConfirmResult{}
	}
}

type trustCmd struct {
	Path string `arg:""                                          help:"Project directory containing a Strument config or skills (default: current directory)." optional:""`
	Yes  bool   `help:"Proceed without asking for confirmation." short:"y"`

	// confirm is the test seam for the prompt. Unexported, so kong does not see
	// it as a flag.
	confirm func() bool
}

// trustItem is one file this command would record, with what the store already
// knows about it.
type trustItem struct {
	path    string // absolute
	content []byte
	// state is "new", "changed", or "unchanged". The trust store holds a
	// content hash and no content, so this is as much of a diff as there can
	// be — and it is the part worth having: it says whether the user is
	// looking at something they have approved before.
	state string
	// skill is set for a project skill, nil for the config.
	skill *skill.Skill
}

func (c *trustCmd) Run() error {
	root := c.Path
	if root == "" {
		var err error
		if root, err = os.Getwd(); err != nil {
			return err
		}
	}
	// Absolute, with the trailing slash doc/messages.md asks of a directory:
	// `strument trust .` should not report back about ".".
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}

	tsPath, err := config.DefaultTrustStorePath()
	if err != nil {
		return err
	}
	ts, err := config.OpenTrustStore(tsPath)
	if err != nil {
		return err
	}

	// The project's skills, whether or not they are currently trusted:
	// re-running after an edit is what re-trusts an edited one, so this is not
	// conditional on the current state.
	skills, diags := skill.Trustable(root)
	// Said before anything is trusted. A skill that cannot be read is one the
	// user thinks they just trusted, and finding out later from its absence is
	// the failure worth avoiding.
	for _, d := range diags {
		noticef("skipping %s: %s", d.Path, d.Message)
	}

	cfgPath, err := config.FindProjectConfig(root)
	if err != nil {
		return err
	}
	var items []trustItem
	if cfgPath != "" {
		item, err := newTrustItem(ts, cfgPath, nil)
		if err != nil {
			return err
		}
		items = append(items, item)
	}
	for i := range skills {
		item, err := newTrustItem(ts, skills[i].Path, &skills[i])
		if err != nil {
			return err
		}
		items = append(items, item)
	}

	// What the config would be allowed to do, read out of the file itself.
	//
	// Before the all-unchanged check below, not after, so a config that has
	// stopped loading is reported on every run rather than only on the run that
	// happens to change something — including the case where it was trusted on
	// another machine and is unchanged here.
	var insp *config.ProjectInspection
	configRefused := false
	if cfgPath != "" {
		var err error
		if insp, err = config.InspectProjectConfig(root); err != nil {
			// The config alone is refused, and the project's skills are not.
			// They are separate files that parse, and there is nothing to be
			// gained from making a repository's Unix-only config the reason a
			// Windows user cannot approve its skills.
			//
			// Refusing the config itself is not only about the summary being
			// empty. config.Load executes a project config *only* when it is
			// trusted, and returns the failure hard; an untrusted one is merely
			// warned about. So recording this file would make Strument refuse
			// to start in this directory until it was untrusted again.
			rest := append(strings.Split(err.Error(), "\n"),
				"It stays untrusted, so a session will ignore it rather than fail to start.",
				"Fix it and run `strument trust` again.")
			noticeWith(fmt.Sprintf("not trusting %s: it does not load", cfgPath), rest...)
			items = slices.DeleteFunc(items, func(it trustItem) bool { return it.skill == nil })
			configRefused = true
		}
	}

	if len(items) == 0 {
		if configRefused {
			// The project's only trustable file was the config, and it does not
			// load. The notice above said what and why; this is the status,
			// which a script chaining on the command reads instead.
			return fmt.Errorf("nothing was trusted in %s: its only trustable file is a config that does not load",
				strings.TrimRight(filepath.ToSlash(root), "/")+"/")
		}
		return fmt.Errorf("nothing to trust in %s: no %s or %s, and no skills under .strument/skills/ or .agents/skills/",
			strings.TrimRight(filepath.ToSlash(root), "/")+"/",
			config.ProjectConfigPaths[0], config.ProjectConfigPaths[1])
	}

	// Nothing here has changed since the user last approved it, so there is
	// nothing to approve. Re-running after editing one file in a project full
	// of skills is then cheap and silent about the rest.
	if !slices.ContainsFunc(items, func(it trustItem) bool { return it.state != trustUnchanged }) {
		for _, it := range items {
			fmt.Printf("Already trusted %s\n", it.path)
		}
		return nil
	}

	if insp != nil {
		printInspection(insp, stateOf(items, cfgPath))
	}
	printSkills(items)

	switch {
	case c.Yes:
		// The question is skipped; the disclosure above is not. A scripted
		// trust still leaves a record of what it granted.
	case c.confirm != nil:
		if !c.confirm() {
			fmt.Println("Nothing was trusted.")
			return nil
		}
	case isTerminal(os.Stdin):
		if !confirmTrust() {
			// Declining at a prompt exits 0, unlike the no-terminal case
			// below: a person who typed "n" knows what happened and does not
			// need a status to find out.
			fmt.Println("Nothing was trusted.")
			return nil
		}
	default:
		// Fail closed. This used to trust silently, which made `strument trust`
		// in a setup script a grant nobody read. A script that means it says so.
		return fmt.Errorf("refusing to trust %s without confirmation: this requires an interactive terminal. Pass `--yes` to trust it without one",
			strings.TrimRight(filepath.ToSlash(root), "/")+"/")
	}

	// Recorded only now. The old order trusted the config before it had even
	// looked at the skills, so a failure partway through left half a decision
	// applied.
	//
	// TrustProject rather than TrustFiles on the path already resolved above:
	// it re-checks the two-configs refusal, which internal/config/load.go keeps
	// shared with the load path so the two cannot drift on what a conflict is.
	if insp != nil {
		if _, err := config.TrustProject(root, ""); err != nil {
			return err
		}
	}
	paths := make([]string, 0, len(skills))
	for _, s := range skills {
		paths = append(paths, s.Path)
	}
	if err := config.TrustFiles(paths, ""); err != nil {
		return err
	}

	// Named one per line rather than counted. The whole risk here is a cloned
	// repository carrying skills nobody noticed, so what was just granted has
	// to be legible rather than summarised.
	fmt.Println()
	for _, it := range items {
		fmt.Printf("Trusted %s\n", it.path)
	}
	fmt.Println(config.ReTrustReminder)
	return nil
}

// The three states a trustable file can be in relative to the store.
const (
	trustNew       = "new"
	trustChanged   = "changed"
	trustUnchanged = "unchanged"
)

func newTrustItem(ts *config.TrustStore, path string, sk *skill.Skill) (trustItem, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return trustItem{}, err
	}
	content, err := os.ReadFile(abs)
	if err != nil {
		return trustItem{}, err
	}
	state := trustNew
	switch {
	case ts.IsTrusted(abs, content):
		state = trustUnchanged
	case ts.Recorded(abs):
		state = trustChanged
	}
	return trustItem{path: abs, content: content, state: state, skill: sk}, nil
}

func stateOf(items []trustItem, path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	for _, it := range items {
		if it.path == abs {
			return it.state
		}
	}
	return trustNew
}

// printInspection says what trusting this config would allow, one key per line.
//
// Keys rather than a diff against the previously trusted content, and
// internal/config/inspect.go carries the reasoning: a diff would mean the trust
// store held whole config files, and that store is a plaintext state file no
// one expects to hold their project's text.
func printInspection(insp *config.ProjectInspection, state string) {
	if insp == nil {
		return
	}
	path := promptField(insp.Path, maxPromptField)
	if insp.Empty() {
		fmt.Printf("\n%s (%s) changes no settings.\n", path, state)
		return
	}
	fmt.Printf("\n%s (%s) grants:\n", path, state)
	width := 0
	for _, c := range insp.Capabilities {
		width = max(width, len(c.Key))
	}
	for _, c := range insp.Capabilities {
		// The key is ours; the detail quotes the file, so it is bounded and
		// stripped before it reaches the terminal.
		fmt.Printf("  %-*s  %s\n", width, c.Key, promptField(c.Detail, maxPromptDetail))
	}
	if len(insp.Preferences) > 0 {
		// Named without detail rather than omitted: a key the summary cannot
		// show is a key nobody classified, and silence is what this whole
		// command exists to replace.
		fmt.Printf("  and sets %s: %s\n",
			render.Plural(len(insp.Preferences), "preference", "preferences"),
			strings.Join(insp.Preferences, ", "))
	}
	if len(insp.MissingEnv) > 0 {
		// Read as empty rather than refused, so a config written for another
		// machine can still be summarised. The continuation is the part that
		// matters: the session is stricter than this — config.Load takes an
		// unset env() with no default as an error — so trusting a config is not
		// a promise that it will load.
		noticeWith(
			"not set, read as empty while reading the config: "+strings.Join(insp.MissingEnv, ", "),
			"The summary above shows the config as if "+
				render.PluralWord(len(insp.MissingEnv), "it were", "they were")+
				" empty. A session will need "+
				render.PluralWord(len(insp.MissingEnv), "it", "them")+" set.")
	}
}

// maxSkillsListed bounds the skill listing, and maxSkillDescription bounds one
// description.
//
// Both are here because this is a security prompt whose text comes from the
// repository being judged. A skill with a ten-kilobyte description, or a
// directory with two hundred skills in it, would push the config summary off
// the screen above the question — and the reader would answer a prompt whose
// first half they never saw.
const (
	maxSkillsListed = 20
	// maxPromptField bounds one quoted field, maxPromptDetail one rendered
	// capability — longer because it is a sentence naming several things.
	maxPromptField  = 100
	maxPromptDetail = 300
)

func printSkills(items []trustItem) {
	var skills []trustItem
	for _, it := range items {
		if it.skill != nil {
			skills = append(skills, it)
		}
	}
	if len(skills) == 0 {
		return
	}
	fmt.Printf("\n%s to trust. A skill is instructions the model follows:\n",
		render.Plural(len(skills), "project skill", "project skills"))
	for i, it := range skills {
		if i == maxSkillsListed {
			fmt.Printf("  … and %d more\n", len(skills)-maxSkillsListed)
			break
		}
		fmt.Printf("  %s (%s)\n", promptField(it.path, maxPromptField), it.state)
		name := promptField(it.skill.Name, maxPromptField)
		if name == "" {
			name = "(unnamed)"
		}
		desc := promptField(it.skill.Description, maxPromptField)
		if desc == "" {
			desc = "(no description)"
		}
		fmt.Printf("    %s — %s\n", name, desc)
		if at := promptField(it.skill.AllowedTools, maxPromptField); at != "" {
			// Shown with the qualifier attached, because the field looks like a
			// permission and is not one: internal/skill/frontmatter.go explains
			// why a markdown file is never the authority on what this harness
			// may do.
			fmt.Printf("    allowed-tools: %s (advisory; Strument grants nothing from it)\n", at)
		}
	}
}

// promptField renders one piece of text quoted from an untrusted file.
//
// Three things happen and each closes a different hole. Whitespace is collapsed
// so a newline in a description cannot break the prompt's layout. Escape
// sequences are stripped, because this text is going to a terminal that obeys
// them and the cursor could otherwise be moved back over lines the user has
// already read — the review surface this whole command exists to provide.
// And the result is bounded, so a skill with a ten-kilobyte description cannot
// push the config summary off the screen above the question.
//
// internal/repl and internal/coder each have a plainer `oneLine` for listing a
// skill. This is deliberately not that one: those flatten text for a listing,
// this makes a security prompt safe to read.
func promptField(s string, limit int) string {
	s = render.Sanitize(strings.Join(strings.Fields(s), " "))
	r := []rune(s)
	if len(r) > limit {
		return string(r[:limit]) + "…"
	}
	return s
}

func confirmTrust() bool {
	fmt.Print("\nTrust these? (y/N) ")
	line, err := stdinReader.ReadString('\n')
	if err != nil {
		return false
	}
	// Defaulting to no, unlike the in-session shell prompt: that one asks about
	// a command the user just read the model produce, while this one asks about
	// a file somebody else wrote.
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes"
}

// configCmd inspects the configuration for the current project: `models` and
// `default` read the *resolved* config — the merge of the user config and a
// trusted project config, with the same root resolution a chat session gets —
// while `path` and `edit` act on one file, named by the scope flags.
//
// `--user` and `--project` rather than `--global` and `--local`. The pair they
// replaced reads as a claim about reach, and neither is true here: a "global"
// config is one user's on one machine, and "local" says nothing about which of
// the two directories it means. Git spells the same distinction `--global` and
// `--local` and means something different by it — `--local` there is the
// repository's, `--global` the user's, and there is a third, `--system`, that
// Strument has no equivalent of — so borrowing the words would import an
// expectation the third one breaks.
type configCmd struct {
	// On the parent rather than on each subcommand so `strument config --user
	// path` works, which is how someone writes it. The cost is that kong will
	// also accept them on `models` and `default`, where they mean nothing:
	// those two refuse them rather than ignoring them.
	User    bool `help:"Act on the user config (the default)." xor:"scope"`
	Project bool `help:"Act on this project's config."         xor:"scope"`

	Models  configModelsCmd  `cmd:"" help:"Print the config's model aliases, one per line."`
	Default configDefaultCmd `cmd:"" help:"Print the config's default model alias."`
	Path    configPathCmd    `cmd:"" help:"Print the path to a config file, whether or not it exists."`
	Edit    configEditCmd    `cmd:"" help:"Open a config file in $VISUAL, $EDITOR, or your platform's default editor."`
}

// scopedFile is the file the scope flags name. The same function answers for
// `path` and for `edit`, so the path printed is always the path opened.
func (c *configCmd) scopedFile() (string, error) {
	if !c.Project {
		if userConfigPath != "" {
			return userConfigPath, nil
		}
		return config.DefaultUserConfigPath()
	}
	root, err := historyRoot()
	if err != nil {
		return "", err
	}
	return projectConfigPathForEdit(root)
}

// refuseScope is what `models` and `default` say to a scope flag. They print
// the merged config, which is not one file, so a flag selecting one has no
// answer rather than a boring one.
func (c *configCmd) refuseScope(sub string) error {
	if !c.User && !c.Project {
		return nil
	}
	return fmt.Errorf("`--user` and `--project` name one config file; `config %s` prints the merged config of both", sub)
}

// projectConfigPathForEdit picks which of the project's two config spellings to
// act on.
//
// An existing one wins, via FindProjectConfig, so this command and the loader
// cannot disagree about which file is the config — including its refusal when a
// project has written both. When there is none yet, the choice follows what the
// project already looks like: a repository with a .strument/ directory (skills,
// usually) gets .strument/config.star so its Strument files stay together, and
// anything else gets .strument.star. Neither is a migration target for the
// other, so this only ever picks where a *first* config goes.
func projectConfigPathForEdit(root string) (string, error) {
	existing, err := config.FindProjectConfig(root)
	if err != nil || existing != "" {
		return existing, err
	}
	dir := filepath.Join(root, config.ProjectConfigDir)
	if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
		return filepath.Join(dir, filepath.FromSlash(config.ProjectConfigInDir)), nil
	}
	return filepath.Join(root, config.ProjectConfigName), nil
}

type configModelsCmd struct{}

func (*configModelsCmd) Run(c *configCmd) error {
	if err := c.refuseScope("models"); err != nil {
		return err
	}
	return runConfigSets("models")
}

type configDefaultCmd struct{}

func (*configDefaultCmd) Run(c *configCmd) error {
	if err := c.refuseScope("default"); err != nil {
		return err
	}
	return runConfigSets("default")
}

type configPathCmd struct{}

// Run prints the path whether or not the file is there, the way `history path`
// does: "where would my config go" is the same question as "where is it", and
// answering only one of them makes the command useless to whoever has not
// written a config yet. A file that is not there is said so on stderr, so the
// path itself stays pipeable.
func (*configPathCmd) Run(c *configCmd) error {
	path, err := c.scopedFile()
	if err != nil {
		return err
	}
	fmt.Println(path)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		noticef("does not exist yet: %s", path)
	}
	return nil
}

type configEditCmd struct {
	// edit is the test seam, unexported so kong does not see it as a flag.
	edit func(path string) error
}

func (e *configEditCmd) Run(c *configCmd) error {
	path, err := c.scopedFile()
	if err != nil {
		return err
	}
	edit := e.edit
	if edit == nil {
		edit = editFile
	}
	if err := edit(path); err != nil {
		return err
	}
	if c.Project {
		remindToTrust(path)
	}
	return nil
}

// remindToTrust says what editing a project config costs, and only when it
// costs it.
//
// Trust is over content, so saving any change untrusts the file and the session
// silently stops honouring it. Checked rather than printed unconditionally: an
// edit the user abandoned, or one they have already trusted from another
// window, should not be nagged about. config.TrustAdviceFor is the one phrasing
// of this instruction in the tree.
func remindToTrust(path string) {
	src, err := os.ReadFile(path)
	if err != nil {
		return // no file: they opened the editor and did not save
	}
	tsPath, err := config.DefaultTrustStorePath()
	if err != nil {
		return
	}
	ts, err := config.OpenTrustStore(tsPath)
	if err != nil {
		return
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return
	}
	if !ts.IsTrusted(abs, src) {
		noticeWith("this project's config is not trusted as it now stands", config.TrustAdviceFor(1, false))
	}
}

// loadProjectConfig loads the effective config for the current project. It
// mirrors historyRoot so the answer is the one the chat session would act on,
// not the one from a different directory that happens to hold a config file.
// An env() variable that is unset and has no default yields "" here instead of
// failing the load. These subcommands read the config's *shape* — which aliases
// exist, which is the default — and never make a request, so a key they cannot
// see costs them nothing. Failing instead has a cost that is easy to miss: the
// bash completion calls `config models` on every Tab and discards stderr, so a
// config whose key lives in a per-project direnv made alias completion do
// nothing at all, silently, outside that project. The substitution is
// announced on stderr, where the human who typed the command sees it and the
// completion script does not.
//
// Through Options.OnMissingEnv rather than a LookupEnv that claims everything
// is set to "". That is what this used to do, and it meant a variable with a
// default never reached it: `strument config models` reported "" where a
// session would use the default, and named a variable nobody needed to set.
func loadProjectConfig() (*config.Config, error) {
	root, err := historyRoot()
	if err != nil {
		return nil, err
	}
	var missing []string
	cfg, err := config.Load(loadOptions(config.Options{
		ProjectRoot: root,
		Warn:        warnNoticef,
		OnMissingEnv: func(name string) {
			if !slices.Contains(missing, name) {
				missing = append(missing, name)
			}
		},
	}))
	if len(missing) > 0 {
		noticef("these variables are not set and were read as empty: %s", strings.Join(missing, ", "))
	}
	return cfg, err
}

// runConfigSets prints one of the config's top-level sets: the keys of
// `models`, or the value of `default`. The value goes straight to stdout so
// the command composes with pipelines.
func runConfigSets(kind string) error {
	cfg, err := loadProjectConfig()
	if err != nil {
		return err
	}
	switch kind {
	case "models":
		for _, alias := range slices.Sorted(maps.Keys(cfg.Models)) {
			fmt.Println(alias)
		}
	case "default":
		fmt.Println(cfg.Default)
	}
	return nil
}

// historyCmd prints the chat-history file for the current project (the one
// XDG makes hard to discover). It resolves the same path chat mode writes.
// historyCmd is a group with no default subcommand. A bare `strument history`
// used to print the path; it was retired so that `history` and `config` are
// asked the same way, and because "print" and "open" are two things one bare
// noun cannot name.
type historyCmd struct {
	// On the parent rather than on each subcommand, so `strument history
	// --session review markdown` works, which is how someone writes it. Same
	// shape as configCmd's scope flags and the same cost: kong accepts it on
	// `strip` too, where it means nothing because payloads are shared across
	// a project and a sweep of one session's worth would be wrong.
	Session string `help:"Session to act on (default: the last one used)." placeholder:"<name>" short:"s"`
	// Back picks a run by number. A positive number is the run's place in the
	// session counted from 1 by the oldest, which `history list` shows beside
	// it and which a later run does not change: runs only ever join at the
	// end, since a run that recorded nothing is not counted (history.Runs) and
	// the live run is the newest. 0 and negatives count back from the latest,
	// the question "what did I just do" asks. Counting from 1 is what leaves
	// the sign free to tell the two apart.
	//
	// A pointer so markdown can tell "not given", which keeps the whole
	// session, from 0, which is the latest run alone. kong reads a separate
	// "-1" as a flag, so the negative form is spelled -b-1 or --back=-1;
	// kong.WithHyphenPrefixedParameters would allow "-b -1" but for every
	// flag, letting "-s -c" take "-c" as a session name.
	Back *int `help:"Act on one run: its number from history list (1 is the first run), or 0 for the latest and -1, -2, … for the runs before it (written -b-1 or --back=-1). Runs that recorded nothing are not counted." placeholder:"<n>" short:"b"`

	List     historyListCmd     `cmd:"" help:"List a session's runs, newest first, with the numbers --back takes."`
	Path     historyPathCmd     `cmd:"" help:"Print the path to a session's record."`
	Edit     historyEditCmd     `cmd:"" help:"Open a session's record in $VISUAL, $EDITOR, or your platform's default editor."`
	Markdown historyMarkdownCmd `cmd:"" help:"Print a session's history as markdown."`
	Strip    historyStripCmd    `cmd:"" help:"Delete stored tool output that no recent session refers to. Conversation records are kept."`
	Zip      historyZipCmd      `cmd:"" help:"Pack one run's record and the tool output it refers to into a zip archive, for sharing."`
}

// historySession resolves the project and the session `history` acts on: the
// one named, or the one a chat would resume.
func historySession(named string) (root, session string, err error) {
	root, err = historyRoot()
	if err != nil {
		return "", "", err
	}
	if named != "" {
		if err := history.ValidSessionName(named); err != nil {
			return "", "", err
		}
		return root, named, nil
	}
	return root, history.CurrentSession(root), nil
}

// historyRun resolves the segment of the run --back names: a positive number
// is the run's place from the first, 0 and negatives count back from the
// latest. nil means the latest.
//
// One segment rather than all of them because this answers "where is what I
// just did", which is what a jq one-liner wants to be pointed at. `history
// markdown` reads every segment unless --back picks one; someone who wants the
// same of the raw records has the directory this path sits in.
//
// A session that has never been chatted in has no segment yet. The path of the
// one the next run would open is not a useful answer — it does not exist and
// its name is a timestamp that has not happened — so this reports that there
// is nothing, and the caller says so.
func historyRun(named string, back *int) (string, error) {
	root, session, err := historySession(named)
	if err != nil {
		return "", err
	}
	runs, err := history.Runs(root, session)
	if err != nil {
		return "", err
	}
	if len(runs) == 0 {
		return "", errNoRecord
	}
	i := len(runs) - 1
	if back != nil {
		if *back > 0 {
			i = *back - 1
		} else {
			i = len(runs) - 1 + *back
		}
	}
	if i < 0 || i >= len(runs) {
		return "", fmt.Errorf("session %q has %s: --back takes 1 to %d, or 0 to -%d counting back from the latest",
			session, render.Plural(len(runs), "run", "runs"), len(runs), len(runs)-1)
	}
	return runs[i], nil
}

// errNoRecord is a project nobody has chatted in yet, which is the ordinary
// state of a fresh checkout rather than a failure.
var errNoRecord = errors.New("this project has no session record yet")

type historyPathCmd struct{}

// Run prints the newest segment's path.
//
// Unlike `config path`, this cannot name a file that is not there: a config
// path is a fixed name whether or not anyone wrote it, while a segment is
// named after the moment it was opened. There is nothing to print for a
// project nobody has chatted in, so it says that instead.
func (*historyPathCmd) Run(parent *historyCmd) error {
	p, err := historyRun(parent.Session, parent.Back)
	if err != nil {
		return err
	}
	fmt.Println(p)
	return nil
}

// historyListCmd lists the runs --back chooses between. An index nobody can see
// is guesswork, so the numbers --back takes are printed beside what each run
// was: when it started, how much it did, and what it was asked.
type historyListCmd struct{}

// promptWidth caps the prompt column, so a row fits a terminal with the
// columns before it.
const promptWidth = 60

func (*historyListCmd) Run(parent *historyCmd) error {
	if parent.Back != nil {
		return errors.New("--back picks one run; history list shows them all")
	}
	root, session, err := historySession(parent.Session)
	if err != nil {
		return err
	}
	runs, err := history.RunSummaries(root, session)
	if err != nil {
		return err
	}
	if len(runs) == 0 {
		fmt.Printf("No runs in session %q yet.\n", session)
		return nil
	}
	for i, r := range slices.Backward(runs) {
		fmt.Println(runLine(i+1, r))
	}
	return nil
}

// runLine is one row: the run's number, the start in local time, turns, sent
// and received tokens, cost, the model without its provider, and the first
// line of the prompt. Sent and received are what a subscription spends rather
// than a price, so on a run billed at $0.00 they are the useful columns. A run
// whose turns reported no usage keeps the columns empty rather than showing
// zeroes, the way an unknown cost stays empty.
func runLine(number int, r history.RunSummary) string {
	started := "unknown time    "
	if !r.Started.IsZero() {
		// The zone of the person reading, as the markdown headers show turns.
		started = r.Started.Local().Format("2006-01-02 15:04") //nolint:gosmopolitan // A listing for the terminal's user, in their zone.
	}
	sent, received := "", ""
	if r.TokensKnown {
		sent, received = coder.FormatTokens(r.Sent), coder.FormatTokens(r.Received)
	}
	cost := ""
	if r.CostKnown {
		cost = "$" + coder.FormatCost(r.Cost)
	}
	model := r.Model[strings.LastIndex(r.Model, "/")+1:]
	prompt, _, _ := strings.Cut(strings.TrimSpace(r.Prompt), "\n")
	if runes := []rune(prompt); len(runes) > promptWidth {
		prompt = string(runes[:promptWidth-1]) + "…"
	}
	return fmt.Sprintf("%3d  %s  %-9s %-7s %-7s %-9s %-18s %s", number, started,
		render.Plural(r.Turns, "turn", "turns"), sent, received, cost, model, prompt)
}

// historyMarkdownCmd renders the record as the transcript used to look.
//
// The record is JSON Lines, which is what a program wants and not what a
// person reading back over an afternoon's work wants. This is the same
// renderer the transcript file was written with, over the same turns, so the
// document is the one that used to be on disk — now derived, and derived from
// a record that also holds the tool calls the transcript never did.
type historyMarkdownCmd struct {
	Turns int `help:"Show only the last <n> turns (default: all)." placeholder:"<n>" short:"t"`
}

func (c *historyMarkdownCmd) Run(parent *historyCmd) error {
	root, session, err := historySession(parent.Session)
	if err != nil {
		return err
	}
	var turns []history.Turn
	if parent.Back == nil {
		turns, err = history.ReadTurns(root, session)
	} else {
		// One run instead of the whole session, and -t still counts within it.
		var seg string
		if seg, err = historyRun(parent.Session, parent.Back); err == nil {
			var records []record.Record
			if records, err = history.ReadRecords(seg); err == nil {
				turns = history.TurnsFromRecords(records)
			}
		}
	}
	if err != nil {
		return err
	}
	if len(turns) == 0 {
		return errNoRecord
	}
	fmt.Print(history.Markdown(history.LastTurns(turns, c.Turns)))
	return nil
}

// historyZipCmd packs a run for someone else to read: the record alone names
// its heavy tool results by hash, so without the payloads beside it half the
// conversation is missing.
//
// One run, like path and edit, and for the same reason: a run is the unit
// someone asks about ("what happened in that session with Luna"), and a whole
// session can be months of them. The archive holds everything the model saw —
// file contents and command output — which the summary line says, because it
// is being made to be sent.
type historyZipCmd struct {
	Output string `arg:"" help:"The archive to write. It must not exist yet." name:"file" type:"path"`
}

func (c *historyZipCmd) Run(parent *historyCmd) error {
	seg, err := historyRun(parent.Session, parent.Back)
	if err != nil {
		return err
	}
	root, _, err := historySession(parent.Session)
	if err != nil {
		return err
	}
	// O_EXCL: an archive made for sharing should never quietly replace a file
	// that was already there, perhaps the one sent yesterday.
	f, err := os.OpenFile(c.Output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%s already exists; name a new file", c.Output)
		}
		return err
	}
	stats, err := history.ZipRun(root, seg, f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(c.Output)
		return err
	}
	info, err := os.Stat(c.Output)
	if err != nil {
		return err
	}
	fmt.Printf("Wrote %s: %s and %s, %s packed into %s.\n", c.Output, filepath.Base(seg),
		render.Plural(stats.Blobs, "stored tool result", "stored tool results"),
		render.Bytes(stats.Bytes), render.Bytes(info.Size()))
	if stats.Missing > 0 {
		fmt.Printf("%d of the run's tool results %s no longer stored (stripped); the record keeps a one-line summary of each.\n",
			stats.Missing, render.PluralWord(stats.Missing, "is", "are"))
	}
	fmt.Println("It holds everything the model read and ran in that run; look before you send it.")
	return nil
}

type historyEditCmd struct {
	// edit is the test seam, unexported so kong does not see it as a flag.
	edit func(path string) error
}

func (e *historyEditCmd) Run(parent *historyCmd) error {
	p, err := historyRun(parent.Session, parent.Back)
	if err != nil {
		return err
	}
	edit := e.edit
	if edit == nil {
		edit = editFile
	}
	return edit(p)
}

// modelConfigCmd scaffolds model() blocks from a provider's live catalog, so
// the tedious fields (context size, costs, cache capability) don't have to be
// looked up by hand. Output is copy-pastable Starlark on stdout — the user
// reviews it and pastes it into their config.
type modelConfigCmd struct {
	Source       string   `default:"openrouter"                                                              help:"Metadata source (currently only \"openrouter\")."             placeholder:"<name>" short:"s"`
	ProviderName string   `default:"openrouter"                                                              help:"Provider variable name to use in the generated model() call." name:"provider-name" placeholder:"<name>"`
	Proxy        string   `help:"SOCKS5 proxy for fetching the model catalog (default: the config's proxy)." name:"proxy"                                                        placeholder:"<url>"`
	Models       []string `arg:""                                                                            help:"Exact model slugs, e.g. anthropic/claude-haiku-4.5."          name:"model"`
}

// openRouterKeyFromConfig returns the API key of an OpenRouter provider in the
// config, or "" when none is configured.
func openRouterKeyFromConfig(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	for _, m := range cfg.Models {
		if m.Provider.Adapter == config.AdapterOpenRouter && m.Provider.APIKey != "" {
			return m.Provider.APIKey
		}
	}
	return ""
}

func (c *modelConfigCmd) Run() error {
	if c.Source != "openrouter" {
		return fmt.Errorf("unknown source %q (only \"openrouter\" is supported)", c.Source)
	}
	// Best-effort load the config once: it supplies the OpenRouter API key and
	// the global proxy. It may not exist yet on a first run.
	var cfg *config.Config
	if loaded, err := config.Load(loadOptions(config.Options{})); err == nil {
		cfg = loaded
	}

	// --proxy wins, then the config's global proxy.
	proxy := c.Proxy
	if proxy == "" && cfg != nil {
		proxy = cfg.Proxy
	}
	transport, err := httpx.ProxyTransport(proxy)
	if err != nil {
		return err
	}

	// Authentication is mandatory: unauthenticated catalog requests are
	// rate-limited and can get the IP blocked. Prefer the config's OpenRouter
	// key, fall back to OPENROUTER_API_KEY.
	apiKey := openRouterKeyFromConfig(cfg)
	if apiKey == "" {
		apiKey = os.Getenv("OPENROUTER_API_KEY")
	}
	if apiKey == "" {
		return errors.New("model-config requires an OpenRouter API key in OPENROUTER_API_KEY: anonymous catalog requests are rate-limited and can get your IP address blocked")
	}

	src := &modelconfig.OpenRouterSource{
		APIKey:    apiKey,
		UserAgent: "Strument/" + version,
		Transport: transport,
	}
	found, missing, err := src.Lookup(c.Models)
	if err != nil {
		return err
	}
	if len(found) > 0 {
		fmt.Print(modelconfig.EmitStarlark(found, c.ProviderName))
	}
	for _, m := range missing {
		noticef("model %q not found on %s.", m, c.Source)
	}
	if len(missing) > 0 {
		return fmt.Errorf("%s not found", render.Plural(len(missing), "model", "models"))
	}
	return nil
}

type cli struct {
	Chat        chatCmd          `cmd:""                         default:"withargs"                                                                        help:"Chat with a model about the given files (default command)."`
	Trust       trustCmd         `cmd:""                         help:"Trust the project's config file and its skills."`
	History     historyCmd       `cmd:""                         help:"Show, edit, or prune this project's session history."`
	Config      configCmd        `cmd:""                         help:"Inspect the resolved config, or find and edit a config file."`
	ModelConfig modelConfigCmd   `cmd:""                         help:"Fetch model metadata from a provider and print a model() configuration block."      name:"model-config"`
	Project     projectCmd       `cmd:""                         help:"List projects with saved state, or merge state from a project's previous path."`
	Session     sessionCmd       `cmd:""                         help:"List, rename, delete, or fork this project's sessions."`
	Tool        toolCmd          `cmd:""                         help:"Run a read-only tool and print the result a model would receive."`
	Shell       shellCmd         `cmd:""                         help:"Generate shell completions."`
	Usage       usageCmd         `cmd:""                         help:"Show token usage and cost per provider for the last 24 hours, 7 days, and 30 days."`
	Version     kong.VersionFlag `help:"Print version and exit."`

	// --config applies to every command, so it sits on the root.
	ConfigFile string `help:"Use this config file instead of the user config." name:"config" placeholder:"<path>" type:"path"`
}

// userConfigPath is --config: the user config file every config load in this
// process reads in place of the default, or "" for the default. Set once in
// main, before any command runs, so that chat, /reload and the subcommands
// cannot disagree about which file they read. Only the config moves: state —
// sessions, history, the trust store — stays under the state directory, so a
// tester's config can be swapped without forking the record it writes to.
var userConfigPath string

// loadOptions is config.Options with --config applied. Every config.Load in
// this command goes through it.
func loadOptions(o config.Options) config.Options {
	o.UserConfigPath = userConfigPath
	return o
}

// warnSkippedWriteRoots tells the user about explicit allow_write paths that
// had no directory to anchor a Landlock rule to at startup.
//
// An explicit grant that does not exist at startup gets no rule, and Landlock
// is monotonic: creating the directory later in the session will not make it
// writable. A warning, not an error, so a config naming a removable drive or
// an NFS mount that is not always present still starts the session — a hard
// refusal would push people to turn the sandbox off entirely, which is worse.
// Derived paths (state, caches) are skipped silently and are not in this list.
func warnSkippedWriteRoots(skipped []string) {
	for _, p := range skipped {
		noticeWith(fmt.Sprintf("allow_write path %s does not exist, so it is not writable this session.", p),
			"Create it and restart Strument to grant it. Derived paths (state, caches) are skipped silently.")
	}
}

// missingPaths reports which of want the sandbox did not grant.
//
// Used only for the user's own sandbox_write entries: a path listed there and
// silently ignored is a config that looks applied and is not, and the user
// finds out from a denied command rather than from the setting.
func missingPaths(want, granted []string) []string {
	have := make(map[string]bool, len(granted))
	for _, p := range granted {
		have[p] = true
	}
	var missing []string
	for _, p := range want {
		if !have[p] {
			missing = append(missing, p)
		}
	}
	return missing
}

// applyEgressConfig builds the fetch and search ports from a config. Called at
// startup and again on /reload, from one place rather than two, because the two
// drifting is not hypothetical: /reload used to leave both ports as they were
// built at startup, so a user who added proxy="direct" to fix a search going
// through a proxy reloaded, saw no change, and concluded the network was at
// fault. A setting that can be changed and reloaded has to actually be re-read.
func applyEgressConfig(cdr *coder.Coder, cfg *config.Config) {
	// URL scraping is a non-provider egress action, so it uses the global proxy
	// (validated at load, so the error is dead; nil transport => direct). An
	// explicit `scraper` command overrides the built-in fetcher — the opt-in
	// path for JavaScript-rendered pages — and does its own networking (no
	// proxy).
	if len(cfg.Scraper) > 0 {
		cdr.Scrape = webpage.NewCommand(cfg.Scraper, 60*time.Second, func() []string {
			return cdr.EnvAllow
		})
		// A subprocess the model can cause, so webfetch is gated by the sandbox
		// like bash and check. The built-in fetcher below spawns nothing.
		cdr.ScrapeRunsCommand = true
	} else {
		scrapeTransport, _ := httpx.ProxyTransport(cfg.Proxy)
		cdr.Scrape = webpage.NewSimple(scrapeTransport, "Strument/"+version)
		cdr.ScrapeRunsCommand = false
	}
	// Search is another non-provider egress path, so it honors the global proxy
	// like scraping — except that a self-hosted instance is usually on localhost
	// or the LAN, where a proxy meant for external traffic has no business
	// carrying the request. proxy="direct" on search() is that opt-out, the same
	// escape hatch provider() has for a LAN-local model server.
	//
	// Set to nil when no backend is configured, so removing search() and
	// reloading withdraws the tool rather than leaving the old instance wired
	// up under a config that no longer names it.
	// Nil unless configured, for the same reason Search is reset: removing
	// approve_model and reloading must stop auto-approval, not leave the old
	// endpoint deciding under a config that no longer names it.
	cdr.Approve = nil
	if am := cfg.ApproveModel; am != nil {
		transport, _ := httpx.ProxyTransport(am.Proxy)
		cdr.Approve = &coder.ApproveModel{
			Decide:    decide.NewSystemOne(am.URL, am.Slug, am.APIKey, am.Headers, transport, "Strument/"+version),
			Slug:      am.Slug,
			Threshold: am.Threshold,
			Timeout:   time.Duration(am.Timeout * float64(time.Second)),
			MaxInput:  am.MaxInput,
		}
	}
	cdr.Search = nil
	if ws := cfg.WebSearch; ws != nil {
		// Resolved and validated at load, so the error is dead here — the same
		// shape the scraper's proxy uses above.
		searchTransport, _ := httpx.ProxyTransport(ws.Proxy)
		switch ws.Backend {
		case config.SearchAnySearch:
			cdr.Search = websearch.NewAnySearch(ws.URL, ws.APIKey, searchTransport, "Strument/"+version)
		case config.SearchExa:
			cdr.Search = websearch.NewExa(ws.URL, ws.APIKey, searchTransport, "Strument/"+version)
		default:
			cdr.Search = websearch.NewSearxNG(ws.URL, searchTransport, "Strument/"+version)
		}
	}
}

func main() {
	// Before anything the model can cause: see undumpable. A failure leaves the
	// process as readable as any other, which is how it ran before, so it is
	// not worth refusing to start over.
	_ = undumpable()

	// So that --version, the user agent and the about tool agree.
	version = resolvedVersion()

	// Before any request can go out: providers that ask callers to identify
	// themselves get a name and a version rather than Go's default UA.
	client.SetVersion(version)

	var c cli
	ctx := kong.Parse(&c,
		kong.Name("strument"),
		kong.Description("AI pair programming in your terminal."),
		kong.Vars{"version": version},
		kong.UsageOnError(),
	)
	userConfigPath = c.ConfigFile
	if err := ctx.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "strument:", err)
		os.Exit(1)
	}
}

// discoverSkills finds the session's skills and reports on stderr what it
// could not use.
//
// On stderr from main, in every mode, for the reason the sandbox notice above
// gives: this changes what the session can do, and (*REPL).announce returns
// early when the run is not interactive, so a scripted run would otherwise
// meet a model that never mentions a skill and have nothing on screen to say
// why. The wording mirrors what config.Load says about an untrusted project
// config, because it is the same decision about the same repository.
func discoverSkills(root string) []skill.Skill {
	tsPath, err := config.DefaultTrustStorePath()
	if err != nil {
		noticef("could not find the trust store, so project skills are disabled: %v", err)
	}
	var trust skill.Truster
	if tsPath != "" {
		ts, tsErr := config.OpenTrustStore(tsPath)
		if tsErr != nil {
			noticef("could not read the trust store, so project skills are disabled: %v", tsErr)
		} else {
			// Typed nil is not nil through an interface, so the store is
			// assigned only when there is one — Discover reads a nil Truster
			// as "trust nothing", which is the safe reading of both failures
			// above.
			trust = ts
		}
	}

	skills, diags := skill.Discover(skill.Options{ProjectRoot: root, Trust: trust})
	for _, d := range diags {
		noticef("skipping %s: %s", d.Path, d.Message)
	}
	if untrusted := skill.Untrusted(skills); len(untrusted) > 0 {
		names := make([]string, 0, len(untrusted))
		for _, s := range untrusted {
			names = append(names, s.Name)
		}
		noticeWith(
			fmt.Sprintf("ignoring %s: %s",
				render.Plural(len(names), "untrusted project skill", "untrusted project skills"),
				strings.Join(names, ", ")),
			config.TrustAdviceFor(len(names), false),
		)
	}
	return skills
}

// scriptMessage reads -p's text the way the REPL reads a line, as far as script
// mode can follow it. A command is refused rather than sent: -p once passed
// "/ask ..." to the model as plain text, and nothing said so. A slash that
// begins something other than a command name, such as a path, is sent as
// written — except /ask and /code, which were commands until the modes went and
// are still refused by name, so a script written for them fails loudly rather
// than sending its prefix to the model.
func scriptMessage(text string) (string, error) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/") {
		return text, nil
	}
	name, _, _ := strings.Cut(strings.TrimPrefix(trimmed, "/"), " ")
	if name == "ask" || name == "code" {
		return "", fmt.Errorf("-p /%s: /ask and /code have been removed; send the message on its own", name)
	}
	// Pinning went with these; an old script that still pins would otherwise
	// send "/add main.go" to the model as a message.
	if slices.Contains([]string{"add", "drop", "ls", "read-only"}, name) {
		return "", fmt.Errorf("-p /%s: pinned files have been removed; the model reads what it needs", name)
	}
	if !repl.IsCommand(name) {
		return text, nil
	}
	return "", fmt.Errorf("-p does not run /%s: script mode sends one message. "+
		"Use the REPL for commands", name)
}

// recoverExitedTurn takes up a turn the last run exited in the middle of: the
// files still as that run wrote them become the model's uncommitted work, the
// rest are reported, and the undo record stops marking the turn. See
// coder.SaveOnExit.
func recoverExitedTurn(cdr *coder.Coder, projectRoot, session string) {
	st := history.LoadUndo(projectRoot, session)
	if !st.Uncommitted || len(st.Turns) == 0 {
		return
	}
	newest := st.Turns[len(st.Turns)-1]
	turn := make([]coder.TurnEdit, 0, len(newest.Entries))
	for _, e := range newest.Entries {
		turn = append(turn, coder.TurnEdit{Path: e.Path, Before: e.Before, After: e.After, Existed: e.Existed, Mode: e.Mode})
	}
	kept, changed := cdr.RecoverExited(turn)
	if len(kept) > 0 {
		noticef("The last run ended mid-turn. Its edits to %s are in the files, uncommitted; /undo reaches them.",
			strings.Join(kept, ", "))
	}
	if len(changed) > 0 {
		noticef("  %s", coder.ChangedSince(changed))
	}
	st.Uncommitted = false
	pending := cdr.PendingWork()
	st.Pending, st.Baseline = pending.Edits, pending.Baseline
	if err := history.SaveUndo(projectRoot, session, st, 0); err != nil {
		noticef("could not update the undo record: %v", err)
	}
}

// watchExitSignals saves an unfinished turn when the process is told to stop:
// SIGTERM, which `timeout` and service managers send, and SIGHUP, a closed
// terminal. cleanup restores the terminal, if one was taken. The exit status
// is the shell's convention, 128 plus the signal.
func watchExitSignals(cdr *coder.Coder, cleanup func()) func() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGTERM, syscall.SIGHUP)
	stop := make(chan struct{})
	go func() {
		select {
		case sig := <-ch:
			paths := cdr.SaveOnExit()
			if cleanup != nil {
				cleanup()
			}
			if len(paths) > 0 {
				fmt.Fprintf(os.Stderr, "Saved the unfinished turn's edits to %s; the next start commits them.\n",
					strings.Join(paths, ", "))
			}
			code := 1
			if s, ok := sig.(syscall.Signal); ok {
				code = 128 + int(s)
			}
			os.Exit(code)
		case <-stop:
		}
	}()
	return func() { signal.Stop(ch); close(stop) }
}

// launchDir is where the user started Strument, for the model's facts, or ""
// when that is the project root. Both are resolved first: git reports the
// root's real path, and a working directory reached through a symlink (/tmp on
// macOS) would otherwise read as somewhere else.
func launchDir(cwd, root string) string {
	if c, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = c
	}
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	if cwd == root {
		return ""
	}
	return cwd
}
