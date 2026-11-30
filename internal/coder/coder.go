package coder

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"dbohdan.com/strument/internal/record"
	"dbohdan.com/strument/internal/webpage"
	"dbohdan.com/strument/internal/websearch"

	"dbohdan.com/strument/internal/config"
	"dbohdan.com/strument/internal/llm"
	"dbohdan.com/strument/internal/osinfo"
	"dbohdan.com/strument/internal/render"
	"dbohdan.com/strument/internal/repomap"
	"dbohdan.com/strument/internal/skill"
	"dbohdan.com/strument/internal/workspace"
)

// A turn has two separate budgets, because the two kinds of re-send mean
// different things. An error reflection is the model recovering from its own
// mistake and should stay rare; a work step is the model reading a tool result
// and carrying on, which is ordinary progress.
const (
	// maxAutoCheck bounds the rounds the harness itself starts by running the
	// project's checks. It is small and separate on purpose: a model caught in a
	// fix-break cycle should hand back to the human rather than spend the work
	// budget on rounds nobody asked for.
	maxAutoCheck = 3
)

// Coder is the chat loop state.
type Coder struct {
	Root  string
	Model *config.Model

	// WriteRoots are extra absolute directories the file tools may write to,
	// beyond the project root and the platform temp directory. They come from
	// the config's allow_write (formerly sandbox_write) at startup and are
	// frozen for the session: Landlock rules cannot grow mid-run, so honoring
	// a reload here would let an edit reach ground a command cannot. The
	// project root is NOT a member — unsafePath checks it separately.
	//
	// Stage 1 caveat: writes under these roots reuse the existing absolute-path
	// write pipeline. Canonical-destination handling for alias collisions and
	// /undo after a grant is revoked is a separate, not-yet-implemented step
	// (doc/allow-write-design.md).
	WriteRoots []string

	// Options.
	DryRun               bool
	Commits              bool
	SuggestShellCommands bool // false gates execution too
	// ShellWithheld records --no-shell. The flag can turn the bash tool off and
	// cannot turn it on, so ApplyConfig has to remember it: a /reload must not
	// undo a decision made on the command line.
	ShellWithheld bool
	// CommitsWithheld records --no-commits, for the same reason. Commits
	// says whether the commit tool commits.
	CommitsWithheld bool
	Stream          bool
	// SystemPrompt is the config's system_prompt, which replaces the built-in
	// prompts.System. Empty means the built-in.
	SystemPrompt string

	// MaxSteps is the work-step budget per turn — a checkpoint, not a wall.
	// On exhaustion the user is shown what the turn has done and asked
	// whether to keep going. Configurable; the default (25) is set by New.
	MaxSteps int
	// MaxErrorReflections is the error-reflection budget per turn. An error
	// reflection is the model recovering from its own mistake and should
	// stay rare. Configurable; the default (3) is set by New.
	MaxErrorReflections int
	// MaxUndoTurns is how many turns the in-memory undo stack keeps. Zero takes
	// defaultUndoDepth. It is set from the state writer's own retention, so the
	// two cannot drift into disagreeing about how far /undo reaches — the coder
	// still learns nothing about where state lives, which is the property the
	// SaveUndo callback exists to preserve.
	MaxUndoTurns int
	// WebfetchAllow are origins (host:port) the webfetch tool may fetch without
	// asking. From `webfetch_allow`; see fetchAllowed for what it does and does
	// not promise.
	WebfetchAllow []string
	// ScrapeRunsCommand records that Scrape spawns the configured `scraper`
	// command rather than fetching in process, which is what decides whether a
	// fetch is gated by the sandbox.
	ScrapeRunsCommand bool

	// LoopDetection stops a reply that has degenerated into repeating one
	// phrase over and over. On by default; see internal/loopdetect for what counts.
	LoopDetection bool

	// Ports.
	Client llm.ModelClient
	// Grants are the prompts answered without asking, from --yes, from
	// auto_approve, and from /yes. See grants.go for why the sources are kept
	// apart rather than merged.
	Grants  *Grants
	Tokens  TokenCounter
	Confirm Confirmer
	// Asker answers ask_user_question calls. nil (script mode, tests) means
	// no interactive terminal: the call is answered with an error result
	// rather than hanging, the same convention as a nil Repo.
	Asker   Asker
	Runner  CommandRunner
	Repo    Repo
	Clock   Clock
	Out     Output
	RepoMap *repomap.RepoMap
	Scrape  webpage.Scraper
	// Search is nil unless the user configured a backend, and that nil is what
	// decides whether the tool is offered at all.
	Search websearch.Searcher
	// Consult is consult_models, resolved: alias -> model and purpose. Empty
	// means the consult tool is not offered.
	Consult map[string]ConsultModel
	// ConsultClient builds a client for a consulted model's provider. Nil uses
	// Client, which is right when both models share a provider and is what a
	// test's stub relies on.
	ConsultClient func(*config.Model) llm.ModelClient
	// Allowance gives the reader of a model's subscription allowance, which
	// the turn's usage line shows where a per-request cost means nothing:
	// opencode Go reports a cost of zero on every response. Nil, or a nil
	// reader, shows the cost alone.
	Allowance func(*config.Model) AllowanceReader
	// Approve is nil unless approve_model is configured (approve.go).
	Approve *ApproveModel
	// approvalNote is approve_model's line for the command about to run,
	// printed and cleared by runAndShowTail inside the command's block.
	approvalNote string

	// hold is the gate a Ctrl-C closes in the REPL, and the messages waiting
	// at it (hold.go). framingQueued marks the next user message as one of
	// them, for sendMessage to frame.
	hold          turnHold
	framingQueued bool

	// allow is the allowance readings the usage line measures turns by
	// (allowance.go).
	allow allowanceState

	// turns are the settled history's turns, oldest first, for /rewind
	// (rewind.go). compactedTurns says a compaction absorbed earlier ones, so
	// a rewind that cannot reach them can say why.
	turns          []TurnSpan
	compactedTurns bool
	// Skills are what discovery found, trusted and not. Only the trusted ones
	// are ever offered to the model — skill.Usable is the filter, and every
	// path putting skill text in front of a model goes through it. The
	// untrusted ones are kept so the session can tell the *user* they exist.
	Skills   []skill.Skill
	Platform PlatformInfo
	// Build is what the about tool reports about the binary (about.go).
	Build BuildInfo
	// editsExact and editsFuzzy tally how this turn's edits found their text.
	editsExact int
	editsFuzzy int

	// shown records the version of each file the model was last shown, so an
	// edit to a file that moved underneath is refused rather than applied to
	// content the model never saw. See staleness.go.
	shown *shownFiles

	// Files is the workspace behind read/ls/glob/grep. It never consults git,
	// so the tools behave the same in a plain directory.
	Files *workspace.Workspace
	// Check is the project's named verification commands. Empty means no
	// check tool is offered.
	Check []config.Check
	// CheckAuto names the checks the harness runs itself at the end of a turn
	// that edited files. Empty means the model is the only thing that runs one.
	CheckAuto []string
	// Sandbox is what the harness knows about its own confinement. It gates
	// model-caused execution and shapes the message shown when a command is
	// denied; applying the sandbox happens once, in main, before any model
	// interaction.
	Sandbox SandboxState

	// ShellTimeout bounds one model-caused command. Zero takes
	// defaultShellTimeout; negative means no deadline. /run is never bounded.
	ShellTimeout time.Duration

	// RetryTimeout bounds how long a turn waits between retries of one failed
	// request, summed over the waits. Zero takes retryTimeout, a minute.
	RetryTimeout time.Duration

	// EnvAllow extends the default environment allowlist (internal/envallow) with
	// names from the config's `env_allow`. It applies to every command the
	// model caused to run — bash, checks, the scraper — never to /run.
	EnvAllow []string

	// RecordUsage, when set, receives each turn's accounting at turn end. A
	// callback rather than a writer so the coder keeps knowing nothing about
	// where state lives — the transcript is appended outside it for the same
	// reason. nil in a session that leaves no trace.
	RecordUsage func(TurnUsage)

	// SessionRecords, when set, returns the session's record as written so far,
	// payloads resolved: what the recall tool searches. A callback for the
	// reason RecordUsage is one. nil in a session that leaves no trace, which
	// is then offered no recall tool.
	SessionRecords func() []record.Record

	// PutBlob, when set, stores a tool payload too large to keep inline and
	// returns the name to find it under. nil keeps every payload inline; see
	// blob.go for what "too large" means and offload for what happens to the
	// record.
	PutBlob BlobStore

	// SaveUndo, when set, receives the undo stack and the session's commit
	// hashes whenever either changes. Same shape and same reason as
	// RecordUsage: the coder never learns where state lives, and a session that
	// leaves no trace passes nil.
	SaveUndo func(stack []UndoTurn, last string, pending Pending)

	// record.Recorder receives the JSONL log's records when one is wired; nil is the
	// default and costs nothing. recordedMessages is its watermark into
	// curMessages — see record.go for why the flush is per-send.
	Recorder         record.Recorder
	recordedMessages int
	// pendingRequests holds the send's request records until the flush that
	// writes its messages, so each lands after the reply it produced rather
	// than ahead of the user message that prompted it.
	pendingRequests []record.Record

	// Session is the name of the conversation this coder is running, as
	// `strument session list` shows it. "" means the caller did not say,
	// which leaves the session out of the prompt rather than guessing.
	//
	// The coder uses it for one thing: telling the model which session it is
	// in when it is being handed notes written in a different one. It is not
	// used to find anything on disk — the coder never learns where state
	// lives.
	Session string

	// Chat state.
	doneMessages []llm.Message
	// pendingAttachments are images staged by /attach, consumed by the next
	// user message and gone after it. Not session state and not in the resume
	// file: see userMessage in attach.go.
	pendingAttachments []attachment
	curMessages        []llm.Message
	turnEditedFiles    map[string]bool
	// toolLog tees Toolf into a per-turn record, so the transcript can say what
	// the turn did and not only what it said about it. Installed lazily by
	// recordToolLines; see toollog.go.
	toolLog *toolLog
	// turnCrashed marks the turn that is unwinding from a panic, so the turn
	// record can say so. Set around the loop rather than by a recover: see
	// runOne.
	turnCrashed bool
	// turnUserMessage is the prompt that opened the turn, kept so the turn
	// record can carry it. The message records hold it too, but not
	// distinguishably: a tool continuation and a failed automatic check both
	// re-enter the loop as user messages, and neither is something a human
	// typed.
	turnUserMessage string

	numReflections int // error reflections this turn (maxErrorReflections)
	numSteps       int // work steps since the budget was last granted (maxSteps)
	// turnSteps counts the whole turn's work steps. numSteps is the budget's
	// counter and starts over each time the user grants more; everything that
	// reports the turn reads this one, or a turn that ran two budgets would
	// report the steps since the second began.
	turnSteps  int
	autoChecks int // automatic check rounds this turn (maxAutoCheck)
	// turnSends counts the turn's sends, so sendMessage can tell the turn's
	// first send, before anything in the turn has happened, from the rest.
	turnSends int
	// toolLoops counts this turn's read-class tool calls for exact repetition.
	// Per turn: a new task may legitimately re-read what the last one read.
	toolLoops *toolLoopWatcher
	// editedSinceCheck gates the automatic checks: they run only when a file
	// has changed since the last time they ran. Without it, a model that
	// answers a failure in prose — "that break was already there and isn't
	// mine" — gets asked the identical question again, because re-running an
	// unchanged tree can only produce the identical output.
	editedSinceCheck bool
	lastSendOutcome  SendOutcome // observability for tests/REPL status
	compactBackoff   bool        // skip one compaction attempt after a failure
	// tokenScale is the provider's count of a request over Strument's estimate
	// of it, smoothed; 0 until the first main-model response. See calibrateTokens.
	tokenScale float64
	// rolledSaid is what the user said in turns a roll has dropped, oldest
	// first, carried into each later roll's note.
	rolledSaid []string

	// cancelSend stops the send in flight, and only that send. See
	// sendSteerable and InterruptSend. Guarded because the caller is a signal
	// handler on another goroutine.
	sendMu     sync.Mutex
	cancelSend context.CancelFunc

	// stream is what the send in flight has received so far. A side call
	// streams through the same fields, so it swaps in its own and puts this
	// one back after (sideCallWithin).
	stream streamState

	// turnHistory accumulates content from interrupted sends so the
	// transcript records the full arc of a steered turn — what the model
	// was saying when it was stopped, the steer, and the final answer —
	// rather than only the last send's output. Reset at the start of
	// each turn; accumulated in runOne between sends.
	turnHistory string

	// hitOutputLimit records that the last stream of this send ended on
	// finish_reason=length. It is read only when a tool call's arguments also
	// fail to parse, which together mean the call was cut off mid-argument —
	// a different thing to tell the model than "your JSON was malformed", and
	// the one that suggests the fix.
	hitOutputLimit bool

	// resumeInPlace makes the next send re-enter on what is already in
	// curMessages, without adding a user turn for it.
	//
	// Two things resume that way, which is why the flag is not named after
	// either. A tool continuation re-enters on the tool results just appended.
	// An interrupted turn the user chose to continue re-enters on the partial
	// reply and the note explaining it was cut off. Both have the message
	// already; appending an empty user turn for them would put an empty message
	// on the wire and cost a turn's worth of confusion.
	resumeInPlace bool

	// usage is the *message's* running totals: a turn's, accumulated across
	// every send in it and reset by initBeforeMessage, or a side call's while
	// it runs. They used to be assigned per send, which made "Cost so far" at
	// the step checkpoint report only the last one — a turn of twelve sends
	// showed the cost of the twelfth.
	usage messageUsage
	// totalCost is the run's: this process's, not the session's. The usage
	// line labels it "run" for that reason, since a session continued across
	// processes starts it from zero each time.
	totalCost           float64
	totalGoSpend        goSpend // the run's, like totalCost
	runKnown            bool
	totalTokensSent     int
	totalTokensReceived int
	// peakTokensSent is the largest single request this session. The session
	// and turn totals are sums over sends, which is what you are billed but not
	// what fills the window: a five-step turn re-sends its whole conversation
	// each time, so the total can be several times the largest prompt in it.
	// Only the peak says how close the window came to full.
	peakTokensSent int

	// turnSnap accumulates what this turn has written; pushed onto undoStack at
	// turn end. The stack is the undo substrate that works without git.
	turnSnap  *turnSnapshot
	undoStack []*turnSnapshot

	commitBeforeMessage []string
	lastCommitHash      string
	turnAutoApprove     map[string]bool // groups auto-approved for this turn
	// sessionAutoApprove is the same thing outliving the turn, and
	// initBeforeMessage deliberately does not clear it. Only webfetch writes
	// here; see ConfirmRequest.GroupSession for why the shell gate does not.
	// Kept a separate map rather than a scope field on one, so that clearing
	// the turn's grants cannot reach the session's by accident — that
	// regression would be silent, and would be exactly the session-wide
	// silence on shell commands the ConfirmResult comment warns against.
	sessionAutoApprove map[string]bool
	// turnDeclined holds the commands declined this turn with no one to ask,
	// and why, so an identical retry is answered without asking again; see
	// declinedAgain. approveVerdict is approve_model's model-facing reason for
	// the decision just made, "" unless it rated the command and said ask.
	turnDeclined   map[string]string
	approveVerdict string
	// lastShell is the last command runShell ran, in its parts, for a
	// run_code program's bash(), which returns them as data. Set only when
	// the command ran.
	lastShell *shellRun
	// lastRefusal is the last prompt declined, by whom and why (noteRefusal),
	// until a bridged call takes it to throw as a NotRun.
	lastRefusal *refusal
	// program is the run_code program running now, nil between programs;
	// programCallID is its tool call's id.
	program       *programState
	programCallID string
	// What the model has done since its last commit, which can span turns:
	// pendingEdits the paths its edit and write calls changed, pendingStaged
	// the paths its shell commands staged, and userBaseline, for the tracked
	// paths that had uncommitted changes when that stretch began, their
	// contents then (nil: deleted). The baseline is committed on its own
	// before the model's changes to those paths; the rest go into the model's
	// commit. startMark is the index at the same moment, and pendingOpen says
	// the baseline has been taken. See staging.go.
	pendingEdits  map[string]bool
	pendingStaged map[string]bool
	userBaseline  map[string][]byte
	startMark     indexMark
	pendingOpen   bool
	// settleMu orders a write batch, a settle and an exit, which can come
	// from different goroutines: the turn's, and the signal handler's.
	settleMu sync.Mutex
	// exitUncommitted marks the newest turn on the undo stack as saved on
	// the way out and not committed; the next start commits it. See
	// SaveOnExit and RecoverExited.
	exitUncommitted bool
	exiting         bool
	// settling is the snapshot a settle or the commit tool is committing, so
	// an exit that finds settleMu taken can save it rather than wait for a
	// commit the exit is about to kill. Guarded by settlingMu, not settleMu.
	settling   *turnSnapshot
	settlingMu sync.Mutex
	// outside are the run's grants for reading outside the project root.
	outside outsideGrants
}

// Defaults for settings a config may omit. Named because ApplyConfig restores
// them when a reloaded config stops saying, and a constructor that disagreed
// with that would make the first reload change behaviour on its own.
const (
	defaultMaxSteps            = 25
	defaultMaxErrorReflections = 3
	// defaultUndoDepth matches what the state writer retains, so /undo reaches
	// the same distance back in a live session as it does after a restart. The
	// number is the writer's to choose — main.go sets MaxUndoTurns from it —
	// and this is the fallback for a Coder built without one.
	defaultUndoDepth = 20
)

// PlatformInfo is the platform half of the system prompt's facts
// (factsText), injectable for fixtures.
type PlatformInfo struct {
	Platform string // e.g. "Ubuntu 24.04.5 LTS (x86_64)"; see osinfo.Describe
	Date     string // YYYY-MM-DD
	WorkDir  string // absolute path to the project root
	// LaunchDir is where the user started Strument, when that is not WorkDir:
	// inside a repository the root moves up to the worktree's, and "the tests
	// here" means the directory the user is in.
	LaunchDir string
	InGit     bool
}

// New builds a Coder with the defaults for script mode.
func New(root string, model *config.Model) *Coder {
	c := &Coder{
		Root:                 root,
		Model:                model,
		SuggestShellCommands: true,
		Stream:               true,
		MaxSteps:             defaultMaxSteps,
		MaxErrorReflections:  defaultMaxErrorReflections,
		LoopDetection:        true,
		toolLoops:            newToolLoopWatcher(),
		Tokens:               RuneCounter{},
		Clock:                RealClock{},
		Out:                  &StdOutput{},
		Files:                workspace.New(root),
		shown:                newShownFiles(),
		turnEditedFiles:      map[string]bool{},
		turnAutoApprove:      map[string]bool{},
		sessionAutoApprove:   map[string]bool{},
	}
	c.Platform = defaultPlatformInfo(c)
	// The observation tools are contained to the project root, except for
	// what the user approved reading outside it. A predicate rather than a
	// snapshot, so a new grant needs no bookkeeping and cannot go stale.
	c.Files.OutsideGranted = c.outsideGranted
	return c
}

// syncParser builds the parse layer when the config wants one and there is
// none, and drops it when the config does not. An existing layer is kept, tag
// cache and all, across a reload that leaves the setting on.
//
// Called from ApplyConfig, so startup and /reload share it. The setting used
// to be model()'s repo_map and was followed from SetModel; it is global now,
// because what it switches reads the project rather than the model.
func (c *Coder) syncParser(on bool) {
	switch {
	case !on:
		c.RepoMap = nil
	case c.RepoMap == nil:
		c.RepoMap = repomap.New(c.Root)
	}
}

func defaultPlatformInfo(c *Coder) PlatformInfo {
	return PlatformInfo{
		Platform: osinfo.Describe(),
		Date:     time.Now().Format("2006-01-02"),
		WorkDir:  c.Root,
	}
}

func (c *Coder) absRootPath(path string) string {
	abs := path
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(c.Root, path)
	}
	return workspace.ResolveSymlinks(filepath.Clean(abs))
}

// DisplayPath is how the UI and the prompt name one file, from a path given
// either root-relative or absolute.
//
// Root-relative inside the project. Root-relative one level up too — a file
// beside the project directory, or one inside a sibling of it — because
// ../spec.md and ../sibling-repo/include/api.h say something an absolute path
// does not: that the file sits next to the work. Absolute beyond that.
//
// Absolute rather than counted back to: /usr/include/foo.h from a project
// three levels down would read as ../../../usr/include/foo.h — correct, and
// reading as though the file were part of the project.
func (c *Coder) DisplayPath(path string) string {
	return c.displayName(c.absRootPath(path))
}

// displayName is DisplayPath for a caller that already holds a resolved
// absolute path, skipping the re-resolve.
func (c *Coder) displayName(abs string) string {
	rel := c.relFname(abs)
	up, rest := 0, rel
	for {
		if rest == ".." {
			up++
			rest = ""
			break
		}
		if !strings.HasPrefix(rest, "../") {
			break
		}
		up++
		rest = rest[len("../"):]
	}
	// rest == "" is the project's parent directory itself, which is not a file;
	// it falls through to the absolute form rather than being
	// named "..".
	if up == 0 || (up == 1 && rest != "") {
		return rel
	}
	// Native separators, not ToSlash. A root-relative name is the tool-facing
	// form — read, grep, and ls all report forward slashes, and it has to match
	// them. An absolute name is not in that world: it is a path outside the
	// project, which the user will read, copy, and paste somewhere else, so it
	// should look the way their OS spells one. CI caught the difference as
	// C:/Users/... where Windows means C:\Users\...
	return filepath.Clean(abs)
}

func (c *Coder) relFname(abs string) string {
	rel, err := filepath.Rel(workspace.ResolveSymlinks(c.Root), abs)
	if err != nil {
		return abs
	}
	return filepath.ToSlash(rel)
}

// initBeforeMessage resets per-top-level-message state.
func (c *Coder) initBeforeMessage() {
	c.recordToolLines()
	c.turnEditedFiles = map[string]bool{}
	c.turnAutoApprove = map[string]bool{}
	c.turnDeclined = map[string]string{}
	c.takeStagingBaseline()
	c.editsExact, c.editsFuzzy = 0, 0
	// sessionAutoApprove is not reset here. That is the whole of the session
	// scope; /reset and "/web reset" are what end it.
	c.numReflections = 0
	c.numSteps = 0
	c.turnSteps = 0
	c.turnSends = 0
	c.autoChecks = 0
	// The tool-loop watcher follows LoopDetection, the same switch the text
	// detector answers to — a user who turned detection off asked for neither
	// kind of interruption.
	if c.LoopDetection {
		c.toolLoops = newToolLoopWatcher()
	} else {
		c.toolLoops = nil
	}
	c.editedSinceCheck = false
	c.turnSnap = nil
	c.usage = messageUsage{}
	if c.Repo != nil {
		c.commitBeforeMessage = append(c.commitBeforeMessage, c.Repo.HeadSHA())
	}
}

// ConfirmGrouped wraps c.Confirm with group-scoped auto-approve. If the user
// answered "a" to a previous Confirm with the same Group, this one is approved
// without prompting. The first "a" answer records the group and returns true.
// req.GroupSession picks how long the record lasts — the session, or the turn.
// Callers that don't need grouping — confirmMoreSteps, checkTokens — call
// c.Confirm.Confirm directly.
//
// Both maps are read on every call regardless of scope. A group is only ever
// written to one of them, so this cannot widen a grant; what it does is keep a
// session grant honored by a request that forgot to set GroupSession.
func (c *Coder) ConfirmGrouped(req ConfirmRequest) bool {
	res := c.confirmGrouped(req)
	return res.Yes || res.Always
}

// confirmGrouped is ConfirmGrouped with the whole answer, for the callers that
// tell the model how a decline came about.
func (c *Coder) confirmGrouped(req ConfirmRequest) ConfirmResult {
	// Ahead of the grants: a program refused once is refused for the rest of
	// its run, whatever would have approved the call unseen.
	if res, refused := c.refusedInProgram(); refused {
		return res
	}
	if req.Group != "" && (c.turnAutoApprove[req.Group] || c.sessionAutoApprove[req.Group]) {
		return ConfirmResult{Yes: true, Auto: true}
	}
	res := c.Confirm.Confirm(req)
	if !res.Yes && !res.Always {
		c.noteRefusal(req, res)
	}
	if res.Always && req.Group != "" {
		if req.GroupSession {
			c.sessionAutoApprove[req.Group] = true
		} else {
			c.turnAutoApprove[req.Group] = true
		}
	}
	return res
}

// declined is the model's text for a prompt that was answered no. what is the
// action as the sentence needs it ("run the command"). When no one could be
// asked (no terminal, or a session started --unattended), it says that, and
// which --yes would have approved it, rather than crediting a user who never
// saw the question.
//
// The unattended answer says it holds for the rest of the run. Without that,
// MiMo, declined once, sent the same command from a run_code program as "a
// different path" that might be asked differently (doc/experiments/
// 2026-11-bridge-all): the sentence said why this request was declined and
// nothing about the next one.
//
// It names the process and the restart rather than "the rest of this run".
// Asked how long declines would last, MiMo and DeepSeek echoed "the rest of
// this run" in 12 of 12 answers, said "session" in 8, and mentioned a restart
// in 2; with this wording, 12 of 12 mentioned a restart or Strument being
// started again (doc/experiments/2026-11-bridge-all). In Strument a session
// outlives a run, so the session reading was the wrong one.
func declined(res ConfirmResult, what, grant string) string {
	if res.Unattended {
		return fmt.Sprintf("Strument declined to %s: no one is available to approve it, and the "+
			"session was not started with `--yes %s`. No one can be asked while this Strument process runs, "+
			"so every request that needs approval will be declined the same way until Strument is started "+
			"again, including calls from a run_code program. Do without it, or say what you would have done.",
			what, grant)
	}
	return "The user chose not to " + what + "."
}

// Run executes one scripted message (script mode) and returns the turn's
// answer: every interrupted send's content in order, each steer as a
// blockquote, and the final send's content — the same string the transcript
// records.
//
// A panic inside the turn is recorded and re-raised, not recovered: runOne's
// turn-end defer runs on the way out, so the row carries the turn's partial
// answer, the files it edited and the lines it printed, marked with the
// outcome "Crashed". The process still dies with the original stack trace. A
// recovered-and-swallowed panic in a coding agent leaves the tree half-edited
// and the session running on a broken coder; dying is the honest outcome. What
// the record buys is that the work the turn already did is not lost with the
// process.
//
// This used to need a callback into a transcript writer outside the Coder,
// because the transcript was appended after Run returned and a turn that never
// returned never reached it. Recording from inside the defer has no such gap.
func (c *Coder) Run(ctx context.Context, withMessage string) (answer string) {
	c.resetHold()
	c.runOne(ctx, withMessage)
	return c.turnAnswer()
}

// turnAnswer is the turn's answer as the record keeps it: every interrupted
// send's content in order, each steer as a blockquote, and the final send's
// content.
//
// One expression with two callers — Run and the turn record — because they
// must agree. It is what a reader of the record compares against what was on
// the screen.
func (c *Coder) turnAnswer() string {
	return c.turnHistory + c.stream.multi + c.stream.response
}

// runOne is the turn loop. It keeps sending while the model has something to
// react to — a tool result it hasn't seen (OutcomeContinue) or a mistake to fix
// (OutcomeReflect) — and stops when the model has nothing left to say, the
// human interrupts, or a budget is spent. The turn boundary is still the
// human's: nothing here starts new work of its own.
func (c *Coder) runOne(ctx context.Context, userMessage string) {
	c.initBeforeMessage()
	c.turnHistory = ""
	c.turnUserMessage = userMessage

	if userMessage == "" {
		return
	}
	message := userMessage

	// Settling and rotating settled history are both turn-end concerns.
	// Mid-loop the tool results must stay in cur, and summarizing them away
	// between steps would compact the very results the next send reacts to.
	// A defer covers every exit — budget declined, reflection cap,
	// interrupted, or done.
	defer func() {
		c.settleEdits()
		c.endTurnHistory()
		// Last, so the accounting closes the turn: the commit line above it, and
		// nothing under it. This is what the per-send reorder was reaching for,
		// now at the scope where a reader actually wants the number. Once per
		// turn even when the turn was steered, because a steered turn is still
		// one turn's spend.
		c.flushTurnUsage()
	}()

	// Bracketing the loop, rather than recovering around it, is how the turn
	// record learns the turn crashed. Run's recover is one frame too late: the
	// defer above has already emitted the row by the time it runs. A recover
	// here instead would work, but it would add a second "[recovered]" layer
	// to the stack trace that the crash path exists to preserve. A panic
	// simply skips the assignment below, which is all the signal needed.
	c.turnCrashed = true
	c.turnLoop(ctx, message)
	c.turnCrashed = false
}

// turnLoop is runOne's body, split out so a panic in it skips one assignment.
func (c *Coder) turnLoop(ctx context.Context, message string) {
	// Outcome-driven so a re-send that carries no message text — both a tool
	// reflection and a tool continuation re-enter on the appended tool results
	// — keeps the loop going.
	for {
		outcome, reflection := c.sendSteerable(ctx, message)
		// After the send, not during it: sendMessage does its interrupt
		// handling before returning, and that handling can retract messages.
		c.recordNewMessages()
		c.lastSendOutcome = outcome

		switch outcome {
		case OutcomeReflect:
			if c.numReflections >= c.MaxErrorReflections {
				c.Out.Warningf("Error-recovery limit reached (%d rounds). Stopping here.", c.MaxErrorReflections)
				return
			}
			c.numReflections++
			message = reflection

		case OutcomeContinue:
			c.numSteps++
			c.turnSteps++
			if c.numSteps >= c.MaxSteps && !c.confirmMoreSteps() {
				return
			}
			message = "" // the tool results are the message
			// The step boundary: a held turn waits here before its next
			// request, and a message the user typed meanwhile rides it.
			c.waitHold(ctx)
			if c.stopRequested() {
				c.stopAtBoundary()
				return
			}
			if q, ok := c.deliverQueued(); ok {
				message = q
			}

		case OutcomeSuccess:
			// The model has nothing more to call, so it believes it is done.
			// That is the moment to check, if the project asked us to.
			//
			// It was also the moment to list the untracked files the turn's
			// commands had created, until a live session showed the list could
			// not be attributed: files the user made in the same minutes, test
			// archives in another terminal, arrived as the model's, and MiMo
			// spent the turn's end puzzling over what it had "created". A
			// snapshot before and after cannot say who wrote a file.
			report, ok := c.runAutoCheck(ctx)
			if !ok {
				return
			}
			message = report

		case OutcomeSelfInterrupted:
			// The model ended its own turn. Work so far is applied (the
			// normal turn-end machinery settles it); no question to the user,
			// who is simply told the turn stopped and why.
			return

		case OutcomeInterrupted:
			if c.stopRequested() {
				// Stopped from the hold menu: the user already said what
				// they meant, and it was stop.
				return
			}
			next, keepGoing := c.afterInterrupt()
			if !keepGoing {
				return
			}
			c.accumulateInterrupt(next)
			message = next

		case OutcomeStopped:
			// Stopped before anything happened: the turn is over, and there
			// is nothing to ask about.
			return

		case OutcomeLooping:
			next, keepGoing := c.afterLoop()
			if !keepGoing {
				return
			}
			c.accumulateInterrupt(next)
			message = next

		default:
			return
		}
	}
}

// accumulateInterrupt saves the content of a send that was stopped before the
// next send resets it, so the transcript can show the full arc of a steered
// turn: what the model was saying, the steer, and the final answer.
//
// The steer is included when the user typed a custom correction rather than
// choosing "Continue" (which carries no user text). A blockquote prefix makes
// the authorship unambiguous in the markdown transcript.
func (c *Coder) accumulateInterrupt(steer string) {
	if c.stream.response != "" {
		c.turnHistory += c.stream.response + "\n\n"
	}
	if steer != "" {
		c.turnHistory += "> " + strings.ReplaceAll(steer, "\n", "\n> ") + "\n\n"
	}
}

// sendSteerable runs one send under a context of its own, so that stopping the
// send does not have to mean ending the turn.
//
// This is the whole of the change that makes steering possible. Ctrl-C used to
// cancel the *turn's* context: everything downstream saw Canceled from then on,
// and there was no way back into the loop even though the conversation itself
// had survived intact. A child context per send moves the blast radius to the
// one send, and the turn context stays live to make the next one.
//
// The tool calls of a send run inside it too — applyToolCalls takes this same
// context — so Ctrl-C still kills a bash command that is running, which is the
// property worth not losing.
func (c *Coder) sendSteerable(ctx context.Context, message string) (SendOutcome, string) {
	sctx, cancel := context.WithCancel(ctx)
	c.sendMu.Lock()
	c.cancelSend = cancel
	c.sendMu.Unlock()
	c.turnSends++

	defer func() {
		c.sendMu.Lock()
		c.cancelSend = nil
		c.sendMu.Unlock()
		cancel()
	}()

	return c.sendMessage(sctx, message)
}

// InterruptSend stops the send in flight without ending the turn.
//
// Called from the REPL's signal handler, which used to cancel the turn context
// directly. A Ctrl-C between sends finds no send to cancel and does nothing,
// which is correct: there is nothing in flight, and the prompt the user is
// about to get asked is the interrupt they wanted.
func (c *Coder) InterruptSend() {
	c.sendMu.Lock()
	cancel := c.cancelSend
	c.sendMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// settleEdits records the turn's edits so far as a snapshot to undo them by.
//
// It used to commit them too: every turn that changed a file ended in a
// commit. Committing is the model's now, through the commit tool, and a turn
// can end with its edits uncommitted; they stay pending (pendingEdits) until
// a commit takes them, in this turn or a later one.
//
// Factored out of the turn-end defer because an interruption is also a place
// this belongs. The human stopped to look at something, which makes that
// point a review boundary, and /undo steps through the two halves one at a
// time.
//
// What is *not* here is flushTurnUsage. The spend is a property of the turn,
// not of each leg of it, so it stays in the defer and reports once.
func (c *Coder) settleEdits() {
	// Nothing written since the last settle, so there is nothing to settle.
	// turnSnap is emptied by pushTurnSnapshot and rebuilt by recordWrites, so
	// it means precisely "written since the last settle".
	c.settleMu.Lock()
	defer c.settleMu.Unlock()
	if c.exiting || c.turnSnap.empty() {
		return
	}
	c.notePending(c.turnSnap.paths())
	c.pushTurnSnapshot()
}

func (c *Coder) setSettling(s *turnSnapshot) {
	c.settlingMu.Lock()
	c.settling = s
	c.settlingMu.Unlock()
}

func (c *Coder) getSettling() *turnSnapshot {
	c.settlingMu.Lock()
	defer c.settlingMu.Unlock()
	return c.settling
}

// afterInterrupt asks the human what a stopped turn should do next, and
// reports the message to resume with and whether to resume at all.
//
// The choice is put through the Asker port, which is what ask_user_question
// already uses to prompt in the middle of a turn — so this is a shape the
// terminal handling has been driving all along rather than a new one. Free text
// comes back as the raw line, which *is* the correction, so there is nothing to
// parse. A nil Asker means no interactive terminal (script mode): stopping is
// the only honest answer there, and it is what an interrupt has always done.
//
// The --yes flags deliberately do not answer this. They skip permission
// prompts, and being asked what you meant by stopping is not a permission
// prompt — the same line the port's own documentation draws for
// ask_user_question.
func (c *Coder) afterInterrupt() (message string, keepGoing bool) {
	if c.Asker == nil {
		return "", false
	}
	// The edits so far belong to the interrupt, whichever way this goes.
	c.settleEdits()

	answer := c.Asker.Ask(AskRequest{
		Question: "You stopped the model. What now?",
		Options: []AskOption{
			{Label: "Continue", Description: "Carry on from where it was cut off"},
			{Label: "Stop", Description: "End the turn here"},
		},
	})
	if len(answer) == 0 {
		return "", false
	}
	switch answer[0] {
	case "Continue":
		// Say what the user decided, or the model is answering the wrong
		// question.
		//
		// noteInterrupt runs before this prompt, so all it can say is that the
		// reply was cut off. On its own that reads as a full stop, and the
		// model obliges: "No problem — I'll stop here. What would you like me
		// to do next?" It is not misreading anything. Asked afterwards what it
		// had been told, it quoted the cut-off note and said no continue choice
		// had reached it, which was exactly right.
		//
		// The rest of the wording closes the other failure mode. With a whole
		// partial reply above it and no instruction about what to do with it, a
		// model will also quite reasonably begin again from the top — which is
		// what an earlier live pass showed, and what was wrongly written up as
		// the cost of keeping the partial rather than as this bug.
		c.curMessages = append(c.curMessages, llm.HarnessNote(
			"The user chose to continue. Pick up exactly where your reply above "+
				"stops and carry on from there — do not start over, do not repeat "+
				"or summarize what you already wrote, and do not ask what to do next."))
		// The notes are the message, so the next send re-enters on them rather
		// than appending an empty user turn to carry nothing.
		c.resumeInPlace = true
		return "", true
	case "Stop":
		return "", false
	default:
		// Anything else the user typed is the steer, and it goes in as their
		// own words in their own voice. They really did type it.
		return answer[0], true
	}
}

// afterLoop asks what to do about a reply the harness stopped for repeating
// itself, and reports whether the turn should continue.
//
// Its own function rather than a branch of afterInterrupt, because both halves
// differ. The question cannot say "you stopped the model" — the user did not —
// and "Continue" cannot mean "pick up exactly where your reply stops", which
// here is an instruction to resume the loop. What is offered instead is a
// retry: the loop's note (send.go) tells the model to take a different
// approach, and the most useful thing the user can do is type what that should
// be, which the free-text steer already carries.
func (c *Coder) afterLoop() (message string, keepGoing bool) {
	if c.Asker == nil {
		return "", false
	}
	// The edits so far belong to the stopped reply, whichever way this goes.
	c.settleEdits()

	answer := c.Asker.Ask(AskRequest{
		Question: "The model was repeating itself and was stopped. What now?",
		Options: []AskOption{
			{Label: "Stop", Description: "End the turn here"},
			{Label: "Try again", Description: "Let it answer again, told not to repeat itself"},
		},
	})
	if len(answer) == 0 {
		return "", false
	}
	switch answer[0] {
	case "Stop":
		return "", false
	case "Try again":
		// The note noteLoop already appended is the whole message: it says what
		// was stopped and what to do instead, so the next send re-enters on it
		// rather than appending an empty user turn to carry nothing.
		c.resumeInPlace = true
		return "", true
	default:
		// Anything else the user typed is the steer, in their own voice.
		return answer[0], true
	}
}

// runAutoCheck runs the project's check_auto checks at the end of a turn that
// edited files, and reports whether the turn should continue.
//
// It fires here rather than after each edit because a mid-turn state is
// legitimately broken: edit one file, then its caller, and in between nothing
// compiles. Checking there would spend budget on failures the model was already
// about to fix. At turn end the model has declared itself finished, which is
// exactly when an independent check is worth something — and the reason to make
// it independent is that the model's judgement about *which* check mattered is
// the part that fails. A run that passed the tests and never linted still
// reports "the checks pass".
//
// The returned message is a user turn, not a tool result, which is a deliberate
// exception to the rule that reflection is a tool error. There is no call to
// answer here: the model did not ask for this, the harness is speaking
// unprompted, and a user message is the honest shape for that.
func (c *Coder) runAutoCheck(ctx context.Context) (message string, keepGoing bool) {
	// Nothing changed since the last run — either the turn edited nothing at
	// all, or the model replied to a failure without touching a file, which is
	// a considered answer ("that isn't mine") and not something to re-ask.
	if len(c.CheckAuto) == 0 || !c.editedSinceCheck {
		return "", false
	}
	c.editedSinceCheck = false
	if c.autoChecks >= maxAutoCheck {
		c.Out.Warningf("Automatic checks still fail after %d runs. Stopping here.", maxAutoCheck)
		return "", false
	}
	c.autoChecks++

	c.Out.Toolf("Running the automatic checks.")
	transcript, passed := c.runChecks(ctx, c.CheckAuto)
	if passed {
		return "", false
	}
	// The wording matters, and live testing is what showed why. "did not pass
	// after your changes" reads as "you caused this", which puts the model
	// between this message and the standing instruction to leave unrelated code
	// alone. Observed: it declined to fix a pre-existing failure, was asked
	// again by the next round, and gave in — two rounds spent on an argument the
	// harness started. Saying plainly that reporting is an acceptable answer
	// settles it in one.
	return llm.HarnessMarker + " The automatic checks ran after your changes and did not pass:\n\n" + transcript +
		"\nIf this is something you broke, fix it. If it was already failing and is unrelated to " +
		"what you changed, say so and stop — don't fix it unless the user asks.", true
}

// confirmMoreSteps is the budget checkpoint. A long turn is legitimate, but it
// should not run away unnoticed, so the user is shown what it has done so far
// and asked whether to keep going. Declining ends the turn normally, with the
// work up to that point already applied and committed. Answering yes buys
// another MaxSteps.
func (c *Coder) confirmMoreSteps() bool {
	files := len(c.turnEditedFiles)
	noun := "files"
	if files == 1 {
		noun = "file"
	}
	c.Out.Printf("This turn has run %s and edited %d %s.", render.Plural(c.turnSteps, "step", "steps"), files, noun)
	if c.usage.costKnown {
		c.Out.Printf("Cost so far: $%s.", formatCost(c.usage.cost))
	}

	res := c.Confirm.Confirm(ConfirmRequest{Prompt: "Keep going?", Grant: GrantSteps})
	if !res.Yes {
		c.Out.Printf("Stopping here. Changes made so far remain in place. Send another message to continue.")
		return false
	}
	c.numSteps = 0
	c.autoChecks = 0
	c.editedSinceCheck = false
	if c.LoopDetection {
		c.toolLoops = newToolLoopWatcher()
	}
	return true
}

// StdOutput writes to stdout/stderr.
type StdOutput struct {
	// Thinking is how much of the model's reasoning to show. The zero value
	// shows all of it.
	Thinking render.ThinkingDisplay

	diffs     *render.ToolDiffSet
	wroteText bool
	// textEndsLine is whether the answer text written so far ended with a
	// newline, which decides how many it takes to leave a blank line after it.
	textEndsLine bool
	think        *render.Thinking
	// streamed records that this send drew something, so the flush closes it
	// with a blank line. sep is the gap before the next block of thinking. Both
	// mirror repl/output.go exactly; the two outputs lay a turn out the same
	// way and differ only in the color the terminal adds.
	streamed bool
	sep      render.GroupSep
}

func (o *StdOutput) Printf(format string, args ...any) {
	fmt.Print(render.Sanitize(fmt.Sprintf(format, args...)) + "\n")
	o.sep.Clear() // the harness's own voice, outside any step
}
func (o *StdOutput) CommandOutput(text string) {
	fmt.Print(render.Sanitize(text) + "\n")
	o.sep.Drew() // part of the step: the next one owes a gap after it
}
func (o *StdOutput) Toolf(format string, args ...any) {
	fmt.Print(render.Sanitize(fmt.Sprintf(format, args...)) + "\n") // no color outside the REPL
	o.sep.Drew()
}

// ToolBlock writes the shaped program block to the screen. It carries no
// record: the tee deliberately ignores it and captures the prose summary
// instead — a flattened copy of the block would be the unreadable line this
// rendering exists to replace.
func (o *StdOutput) ToolBlock(title, body string) {
	render.ToolBlock(os.Stdout, title, body)
	o.sep.Drew()
}

// Link outside the REPL is a plain sanitized line: script mode's output is
// captured as often as it is read, and an OSC 8 escape there is the hazard
// doc/experimenting.md records breaking a scorer.
func (o *StdOutput) Link(target string) {
	fmt.Print(render.Sanitize(target) + "\n")
	o.sep.Clear()
}
func (o *StdOutput) Warningf(format string, args ...any) {
	fmt.Fprint(os.Stderr, render.Sanitize(fmt.Sprintf(format, args...))+"\n")
}
func (o *StdOutput) Errorf(format string, args ...any) {
	fmt.Fprint(os.Stderr, render.Sanitize(fmt.Sprintf(format, args...))+"\n")
}
func (o *StdOutput) StreamText(delta string) {
	// The one separator that still follows the thinking rather than preceding
	// it; repl/output.go's separateFromAnswer says why.
	if o.endReasoning() {
		fmt.Println()
		o.sep.Clear()
	} else if delta != "" && !o.wroteText {
		// Text that opens a step pays the gap the way thinking does at its
		// marker. A step can start with either, and one that started with an
		// answer used to sit flush against the last step's output.
		o.sep.Before(os.Stdout)
	}
	if delta != "" {
		o.wroteText = true
		o.streamed = true
		o.sep.Drew()
		o.textEndsLine = strings.HasSuffix(delta, "\n")
	}
	fmt.Print(render.Sanitize(delta))
}

// StreamReasoning renders the model's thinking, plain.
//
// It used to be an empty function, so `strument -p … > transcript.txt` dropped
// the whole reasoning trace without saying so, while the same session run
// interactively showed it. Which mode you happened to use decided whether the
// thinking existed — a decision nobody made, and one that cost several live
// runs chasing a marker that could not appear. How much to show is now
// reasoning_display's to answer, in both modes alike.
func (o *StdOutput) StreamReasoning(delta string) {
	if o.think == nil {
		t := render.PlainThinking(os.Stdout, o.Thinking)
		// Pay the group separator at the opening marker: thinking opens lazily,
		// so a block that turns out to be empty never reaches Marker, and this
		// is the last point still above the "‹thinking›" the gap must precede.
		inner := t.Marker
		t.Marker = func(s string) {
			o.sep.Before(os.Stdout)
			o.streamed = true
			inner(s)
		}
		o.think = t
	}
	o.think.Write(render.Sanitize(delta))
}

// endReasoning closes an open thinking block and reports whether there was one.
func (o *StdOutput) endReasoning() bool {
	if o.think == nil {
		return false
	}
	rendered := o.think.End()
	o.think = nil
	return rendered
}

func (o *StdOutput) StreamToolCall(index int, name, args string) {
	// Reasoning gave way to the calls it was about: no separator, since the
	// thinking heads this group. Clearing streamed by hand keeps the flush from
	// putting a blank directly above an outcome line printed by Toolf.
	if o.endReasoning() {
		o.streamed = false
	}
	if o.diffs == nil {
		// A blank line between the answer text and the first diff header, as
		// the terminal leaves. One Println only ended the line when the text
		// had no newline of its own — the usual case — so the header sat
		// directly under the prose, while this comment called it a blank.
		if o.wroteText {
			if !o.textEndsLine {
				fmt.Println()
			}
			fmt.Println()
			o.streamed = false // that blank separates; the flush need not repeat it
		}
		o.diffs = render.NewToolDiffSet(os.Stdout, false, render.DefaultTheme())
	}
	o.diffs.Write(index, name, args)
}

func (o *StdOutput) FlushStream() {
	o.endReasoning() // a send that was nothing but thinking still closes it
	if o.diffs != nil {
		o.diffs.Flush()
		if o.diffs.Drew() {
			o.streamed = true
		}
		o.diffs = nil
	}
	o.wroteText = false
	// Only when this send drew. A send whose tool calls all render nothing — a
	// bash command, or any observation tool — prints its outcome through Toolf
	// after this runs, so a blank here would land above that outcome rather
	// than after it. The gap before the next step is GroupSep's to write.
	if o.streamed {
		fmt.Println()
		o.streamed = false
		o.sep.Clear()
	}
}

// ThinkingDisplay translates the config's answer into the renderer's. The two
// types are deliberately separate: render must not import config, and this is
// the whole of what it needs to know.
func ThinkingDisplay(d config.ReasoningDisplay) render.ThinkingDisplay {
	switch d.Mode {
	case config.ReasoningOff:
		return render.ThinkingDisplay{Mode: render.ThinkingOff}
	case config.ReasoningCapped:
		return render.ThinkingDisplay{Mode: render.ThinkingCapped, Lines: d.Lines}
	default:
		return render.ThinkingDisplay{Mode: render.ThinkingFull}
	}
}
