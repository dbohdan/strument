package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"dbohdan.com/strument/internal/record"

	"dbohdan.com/strument/internal/coder"
	"dbohdan.com/strument/internal/history"
	"dbohdan.com/strument/internal/jsonlog"
	"dbohdan.com/strument/internal/render"
	"dbohdan.com/strument/internal/repl"
)

// sessionCmd groups the commands for a project's conversations.
//
// A project holds several. Each is a conversation with its own record, its own
// resume state and its own undo stack, under sessions/<name>/ in the project's state
// directory; `current` says which one a bare `strument` picks up. Inside a
// session the same operations are `/session`, which can also switch between
// them — something a command that exits cannot do.
type sessionCmd struct {
	List   sessionListCmd   `cmd:"" help:"List this project's sessions."`
	Rename sessionRenameCmd `cmd:"" help:"Rename a session, keeping its record."`
	Delete sessionDeleteCmd `cmd:"" help:"Delete a session and everything recorded in it."`
	Fork   sessionForkCmd   `cmd:"" help:"Fork a session's conversation into a new one."`
}

type sessionListCmd struct {
	// Names is for completions and scripts, which want the names and nothing
	// else. A project with no sessions prints nothing in this mode: the
	// sentence the listing prints instead would become a completion candidate.
	Names bool `help:"Print only the session names, one per line."`
}

func (c *sessionListCmd) Run() error {
	root, err := historyRoot()
	if err != nil {
		return err
	}
	sessions, err := history.ListSessions(root)
	if err != nil {
		return err
	}
	if c.Names {
		for _, s := range sessions {
			fmt.Println(s.Name)
		}
		return nil
	}
	if len(sessions) == 0 {
		// Not an error and not empty output: a project nobody has chatted in
		// is the ordinary state of a fresh checkout, and the answer to "what
		// sessions are there" is a sentence rather than silence.
		fmt.Println("No sessions yet. One is created the first time you chat here.")
		return nil
	}
	for _, s := range sessions {
		fmt.Println(sessionLine(s))
	}
	return nil
}

// sessionLine is one row of the listing, shared with `/session` so the two
// cannot describe the same session differently.
func sessionLine(s history.Session) string {
	mark := "  "
	if s.Current {
		mark = "* "
	}
	turns := "no turns"
	if s.Turns > 0 {
		turns = render.Plural(s.Turns, "turn", "turns")
	}
	last := "never used"
	if !s.LastUsed.IsZero() {
		last = "last used " + humanAge(time.Since(s.LastUsed))
	}
	return fmt.Sprintf("%s%s\n      %s over %s, %s, %s", mark, s.Name, turns,
		render.Plural(s.Runs, "run", "runs"), last, render.Bytes(s.Bytes))
}

// lockSessionMutation takes the project lock a chat holds for its whole
// session, so a session command cannot move, copy, or delete state under a
// running one. The returned release must be deferred by the caller. action
// names the operation, so a refusal says what to stop before.
//
// A project with no state directory has neither sessions nor a chat, so a
// missing lock file is not an error: the command's own check refuses the
// missing session with its usual message. session list deliberately does not
// take this lock — it is read-only and drives shell completions, which have to
// keep working while a chat is open.
func lockSessionMutation(root, action string) (release func(), err error) {
	lk, locked, err := acquireProjectLock(root)
	switch {
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return nil, fmt.Errorf("could not lock the project state directory: %w", err)
	case err == nil && !locked:
		return nil, fmt.Errorf("an instance is already running in this project; exit it before %s", action)
	case locked:
		return func() { _ = lk.Close() }, nil
	}
	return func() {}, nil
}

type sessionRenameCmd struct {
	From string `arg:"" help:"The session to rename."`
	To   string `arg:"" help:"Its new name."`
}

func (c *sessionRenameCmd) Run() error {
	root, err := historyRoot()
	if err != nil {
		return err
	}
	release, err := lockSessionMutation(root, "renaming a session")
	if err != nil {
		return err
	}
	defer release()
	if err := history.RenameSession(root, c.From, c.To); err != nil {
		return err
	}
	fmt.Printf("Renamed %s to %s.\n", c.From, c.To)
	return nil
}

type sessionDeleteCmd struct {
	Name string `arg:""                                         help:"The session to delete."`
	Yes  bool   `help:"Delete without asking for confirmation." short:"y"`
}

// Run deletes a session, after saying what that costs.
//
// The one deletion in Strument that is not a blob, and it asks first. Nothing
// here is ever dropped on the harness's own initiative — the retention rule is
// about what Strument decides, not about what a person may do with their own
// files — so this exists, and so does the prompt in front of it.
//
// Blobs stay. They are shared between sessions and named by their contents, so
// the only correct way to reclaim them is a sweep over what is still
// referenced.
func (c *sessionDeleteCmd) Run() error {
	root, err := historyRoot()
	if err != nil {
		return err
	}
	// Held across the listing, the confirmation, and the deletion: a check
	// followed by an unlocked RemoveAll would let a chat record a turn in the
	// session between the two, and the delete would take that turn with it.
	release, err := lockSessionMutation(root, "deleting a session")
	if err != nil {
		return err
	}
	defer release()
	sessions, err := history.ListSessions(root)
	if err != nil {
		return err
	}
	var target *history.Session
	for i, s := range sessions {
		if s.Name == c.Name {
			target = &sessions[i]
		}
	}
	if target == nil {
		return fmt.Errorf("no session named %q; `strument session list` lists the sessions", c.Name)
	}

	fmt.Println("This deletes the session's conversation, resume state, and undo record:")
	fmt.Println(sessionLine(*target))
	fmt.Println("\nStored tool output is shared between sessions and is kept.")
	if !c.Yes && !confirmDeleteSession() {
		return nil
	}
	if err := history.DeleteSession(root, c.Name); err != nil {
		return err
	}
	fmt.Printf("Deleted %s.\n", c.Name)
	return nil
}

func confirmDeleteSession() bool {
	if !isTerminal(os.Stdin) {
		fmt.Println("\nDeclined: this requires an interactive terminal. Pass --yes to delete without confirmation.")
		return false
	}
	fmt.Print("\nDelete? (y/N) ")
	line, err := stdinReader.ReadString('\n')
	if err != nil {
		return false
	}
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes"
}

// sessionForkCmd copies a session's conversation into a new one.
//
// The arguments are source then destination, as cp and mv have them. Either is
// optional, but the destination can only be given after the source: an empty
// source (`strument session fork "" foo`) means the session a resume would pick
// up, which is how you name a fork of the current session. With neither, the
// fork of the current session is named <source>-2, -3, and so on.
type sessionForkCmd struct {
	Source string `arg:"" help:"Session to fork (default: the last one used). An empty string also means that." optional:"" placeholder:"<name>"`
	Name   string `arg:"" help:"Name for the new session (default: <source>-2, or the first free suffix)."      optional:"" placeholder:"<name>"`
}

func (c *sessionForkCmd) Run() error {
	root, err := historyRoot()
	if err != nil {
		return err
	}
	// The lock makes the fork a snapshot: no other process is appending to a
	// record segment while we copy it, and no rename or delete can move the
	// source out from under us. project adopt takes the same lock.
	release, err := lockSessionMutation(root, "forking a session")
	if err != nil {
		return err
	}
	defer release()

	source := c.Source
	if source == "" {
		source = history.CurrentSession(root)
	}
	name, err := history.ForkSession(root, source, c.Name)
	if err != nil {
		return err
	}
	fmt.Printf("Forked %s to %s.\n", source, name)
	fmt.Println("The fork has the conversation and model, with a fresh undo stack. " +
		"Stored tool output is shared between sessions and is kept.")
	fmt.Printf("Work in it with: strument -s %s -c\n", name)
	return nil
}

// sessionLog holds the record segment for whichever conversation is active.
//
// The coder is handed this once and never learns that the session can change.
// `/session` closes the segment in progress and opens one in the new session's
// directory, so a conversation's records always land in its own file — the
// alternative being a switch that writes the new session's turns into the old
// session's record, which is the one thing a per-session record exists to
// prevent.
//
// Locked because Record is called from the turn and Open from a command, and
// although the REPL runs those in sequence today, a recorder that assumed so
// would be a landmine for whoever changes that.
type sessionLog struct {
	projectRoot string

	mu sync.Mutex
	w  *jsonlog.Writer
}

func (l *sessionLog) Record(r record.Record) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.w != nil {
		l.w.Record(r)
	}
}

// Open starts a segment in session and closes whichever one was in progress.
//
// The new segment is opened first. A failure leaves the old one open and
// recording, so a /session switch that cannot open its record is refused
// with the run still recorded where it was. Closing first, as this used to,
// left a refused switch in the old session with nothing written for the rest
// of the run and nothing on screen to say so.
func (l *sessionLog) Open(session string) error {
	seg, err := history.NewLogSegment(l.projectRoot, session, time.Now())
	if err != nil {
		return err
	}
	w, err := jsonlog.Create(seg)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.w != nil {
		_ = l.w.Close()
	}
	l.w = w
	return nil
}

// Recording reports whether a segment is open. A log that failed to open at
// startup has none.
func (l *sessionLog) Recording() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w != nil
}

func (l *sessionLog) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.w == nil {
		return nil
	}
	err := l.w.Close()
	l.w = nil
	return err
}

// sessionSwitcher is what `/session` needs from the host: everything about
// where a conversation lives, which internal/repl deliberately does not know.
//
// One struct of closures rather than a parameter per operation, in the shape
// repl.Options already uses for GenerateNotes and SaveResume. It is built once
// the coder, the project root and the record are all in hand.
type sessionSwitcher struct {
	cdr         *coder.Coder
	projectRoot string
	log         *sessionLog
	saveResume  func(alias string)
}

func (s *sessionSwitcher) list() ([]history.Session, error) {
	return history.ListSessions(s.projectRoot)
}

func (s *sessionSwitcher) current() string { return s.cdr.Session }

// exists reports whether a session has a directory on disk.
func (s *sessionSwitcher) exists(name string) bool {
	dir, err := history.SessionDir(s.projectRoot, name)
	if err != nil {
		return false
	}
	info, err := os.Stat(dir)
	return err == nil && info.IsDir()
}

// switchTo moves the process to another conversation.
//
// create says which of the two mistakes to refuse: opening a session that is
// not there, and creating one over a session that is. Both are refused rather
// than guessed at, because the two commands mean different things and the cost
// of picking wrong is a conversation that is not the one the user meant.
//
// The order matters. What the current session should keep is written first,
// because everything after it is destructive; then the record moves, so no
// turn can land in the wrong file; then the coder is emptied and refilled.
func (s *sessionSwitcher) switchTo(name string, create bool, alias string) (string, error) {
	if err := history.ValidSessionName(name); err != nil {
		return "", err
	}
	if name == s.cdr.Session {
		return fmt.Sprintf("Already in %s.", name), nil
	}
	switch here := s.exists(name); {
	case create && here:
		return "", fmt.Errorf("a session named %q already exists; /session switch %s opens it", name, name)
	case !create && !here:
		return "", fmt.Errorf("no session named %q; /session new %s creates one", name, name)
	}

	s.saveResume(alias)

	if _, err := history.EnsureSessionDir(s.projectRoot, name); err != nil {
		return "", err
	}
	if s.log != nil {
		if err := s.log.Open(name); err != nil {
			// Refused rather than continued: carrying on would write this
			// conversation's turns into the previous session's record, and
			// nothing downstream could tell they were misfiled. Open leaves
			// the current segment open when it fails, so the run stays in
			// its session and stays recorded there.
			return "", fmt.Errorf("could not open a record for %s, so the switch did not happen; still in %s: %w",
				name, s.cdr.Session, err)
		}
	}
	if err := history.SetCurrentSession(s.projectRoot, name); err != nil {
		noticef("switched to %s, but could not record it as the current session: %v", name, err)
	}
	s.cdr.Session = name
	s.cdr.RecordSession(alias)

	// Everything that belonged to the conversation being left.
	s.cdr.ClearHistory()
	s.cdr.SetUndoStack(nil)
	s.cdr.RestoreLastCommit("")
	s.cdr.RestorePending(coder.Pending{}) // the new conversation knows nothing of those edits

	return s.open(name), nil
}

// open brings a session's own state back: its undo record and its
// conversation. Shared by switching and by starting up, so the two cannot
// restore different things.
func (s *sessionSwitcher) open(name string) string {
	lines := []string{fmt.Sprintf("Now in %s.", name)}
	if note := restoreSession(s.cdr, s.projectRoot, name); note != "" {
		lines = append(lines, note)
	}
	// Switching is an interactive "open that conversation", so it restores
	// one. The --session flag does not, and the difference is deliberate: the
	// flag has to stay safe for the scripted runs in doc/experiments/, and
	// there is no such thing here. A user who wants the name without the
	// history has /clear.
	if conv := restoreConversation(s.cdr, s.projectRoot, name); conv != "" {
		lines = append(lines, conv)
	}
	return strings.Join(lines, "\n")
}

// rename renames a session, following the process into it when it is the one
// being renamed.
func (s *sessionSwitcher) rename(from, to string) error {
	if err := history.RenameSession(s.projectRoot, from, to); err != nil {
		return err
	}
	if s.cdr.Session == from {
		s.cdr.Session = to
		// The record in progress is under the old directory, which the rename
		// moved with everything else, so the open file is still the right
		// one. Nothing to reopen.
	}
	return nil
}

// remove deletes a session that is not the one in use.
//
// Refusing to delete the current one is not timidity: the process holds an
// open record inside that directory, and the undo stack and conversation in memory would have nowhere to be written at the end of the
// next turn.
func (s *sessionSwitcher) remove(name string) error {
	if name == s.cdr.Session {
		return fmt.Errorf("%s is the session you are in; switch to another one first", name)
	}
	return history.DeleteSession(s.projectRoot, name)
}

// sessionOps builds the /session surface, or nil when there is no state to
// hold another conversation in.
func sessionOps(cdr *coder.Coder, defaultAlias func() string, projectRoot string, slog *sessionLog, keepState bool) *repl.SessionOps {
	if !keepState {
		return nil
	}
	sw := &sessionSwitcher{
		cdr:         cdr,
		projectRoot: projectRoot,
		log:         slog,
		saveResume:  func(string) {},
	}
	if save := saveResumeFunc(cdr, defaultAlias, projectRoot, keepState); save != nil {
		sw.saveResume = save
	}
	return &repl.SessionOps{
		Current: sw.current,
		List:    sw.list,
		Switch:  sw.switchTo,
		Rename:  sw.rename,
		Delete:  sw.remove,
	}
}
