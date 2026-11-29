package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"

	"dbohdan.com/strument/internal/coder"
	"dbohdan.com/strument/internal/config"
	"dbohdan.com/strument/internal/history"
	"dbohdan.com/strument/internal/record"
)

// TestSessionLogRecording: Recording follows the segment, not the struct. The
// log is wired for the whole process, so a caller that asked "is there a log?"
// would be told yes after a close, and /clear would promise a restore from a
// record that stopped being written.
func TestSessionLogRecording(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	root := t.TempDir()
	if _, err := history.EnsureProjectDir(root, ""); err != nil {
		t.Fatal(err)
	}
	l := &sessionLog{projectRoot: root}
	if l.Recording() {
		t.Error("a log with no segment reports recording")
	}
	if err := l.Open("default"); err != nil {
		t.Fatal(err)
	}
	if !l.Recording() {
		t.Error("an open segment does not report recording")
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if l.Recording() {
		t.Error("a closed log reports recording")
	}
}

// TestRefusedSwitchKeepsRecording: a switch whose record cannot be opened is
// refused, and the run carries on in its session with its segment still open.
// Open used to close the old segment before trying the new one, so a refused
// switch left the rest of the run unrecorded, with nothing on screen to say so.
func TestRefusedSwitchKeepsRecording(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	root := t.TempDir()
	if _, err := history.EnsureProjectDir(root, ""); err != nil {
		t.Fatal(err)
	}
	model := &config.Model{Provider: config.Provider{Adapter: config.AdapterOpenRouter}, Slug: "m"}
	cdr := coder.New(root, model)
	cdr.Session = "here"
	l := &sessionLog{projectRoot: root}
	if err := l.Open("here"); err != nil {
		t.Fatal(err)
	}
	cdr.Recorder = l
	sw := &sessionSwitcher{cdr: cdr, projectRoot: root, log: l, saveResume: func(string) {}}

	// "there" exists, but a file sits where its log directory belongs, so no
	// segment can be made in it.
	dir, err := history.EnsureSessionDir(root, "there")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "log"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	_, err = sw.switchTo("there", false, "m")
	if err == nil || !strings.Contains(err.Error(), "still in here") {
		t.Fatalf("switch error = %v; want a refusal that names the session kept", err)
	}
	if cdr.Session != "here" {
		t.Errorf("session = %q after a refused switch; want here", cdr.Session)
	}
	if !cdr.Recording() {
		t.Fatal("a refused switch left the run unrecorded")
	}

	// And what is recorded now lands in the session the run is still in.
	cdr.RecordSession("m")
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	segs, err := history.LogSegments(root, "here")
	if err != nil || len(segs) != 1 {
		t.Fatalf("segments of here = %v, %v; want one", segs, err)
	}
	data, err := os.ReadFile(segs[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"type":"session"`) {
		t.Errorf("the record written after the refused switch is not in here's segment:\n%s", data)
	}
}

// seedForkSource gives a session a one-turn record and a resume model under a
// throwaway project whose cwd is not a git worktree, so historyRoot() resolves
// to it.
func seedForkSource(t *testing.T, project, session string) {
	t.Helper()
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	if _, err := history.EnsureProjectDir(project, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := history.EnsureSessionDir(project, session); err != nil {
		t.Fatal(err)
	}
	seg, err := history.NewLogSegment(project, session, time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, r := range []record.Record{
		{Type: record.KindSession, Version: record.Version, Model: "mimo"},
		{Type: record.KindMessage, Role: "user", Text: "hi"},
		{Type: record.KindTurn, Outcome: "Success", Prompt: "hi", Answer: "hello"},
	} {
		line, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(seg, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := history.SaveResume(project, session, history.Resume{Model: "mimo"}); err != nil {
		t.Fatal(err)
	}
	if err := history.SetCurrentSession(project, session); err != nil {
		t.Fatal(err)
	}
}

// sessionForkCmd is source-then-destination, and an empty source means the
// session a resume would pick up. Both spellings have to reach ForkSession with
// the right arguments and leave current where it was.
func TestSessionForkCmd(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := filepath.Join(t.TempDir(), "scratch-project")
	seedForkSource(t, project, "review")

	if err := (&sessionForkCmd{Source: "", Name: "experiment"}).Run(); err != nil {
		t.Fatal(err)
	}
	if err := (&sessionForkCmd{Source: "review", Name: ""}).Run(); err != nil {
		t.Fatal(err)
	}

	sessions, err := history.ListSessions(project)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]history.Session{}
	for _, s := range sessions {
		byName[s.Name] = s
	}
	for _, name := range []string{"review", "experiment", "review-2"} {
		if _, ok := byName[name]; !ok {
			t.Fatalf("session %q is missing after forking: %+v", name, sessions)
		}
	}
	for _, name := range []string{"experiment", "review-2"} {
		if byName[name].Turns != 1 {
			t.Errorf("%s has %d turns, want the source's 1", name, byName[name].Turns)
		}
		if got := history.LoadResume(project, name).Model; got != "mimo" {
			t.Errorf("%s model = %q, want mimo", name, got)
		}
	}
	if got := history.CurrentSession(project); got != "review" {
		t.Errorf("forking moved current to %q", got)
	}

	// The explicit source spelling forks a named session, not current.
	if err := (&sessionForkCmd{Source: "review-2", Name: "deep"}).Run(); err != nil {
		t.Fatal(err)
	}
	if got := history.LoadResume(project, "deep").Model; got != "mimo" {
		t.Errorf("deep model = %q, want mimo", got)
	}
	if err := (&sessionForkCmd{Source: "gone", Name: "x"}).Run(); err == nil {
		t.Error("forking a missing source was allowed")
	}
}

// A chat holds the project lock for its whole session. The three mutating
// session commands take the same lock, so none of them can move, copy, or
// delete a session under a live turn. Each refuses while the lock is held and
// leaves the session exactly where it was.
func TestSessionMutationsRefuseWhileProjectIsLocked(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := filepath.Join(t.TempDir(), "scratch-project")
	seedForkSource(t, project, "review")

	lockPath, err := history.LockPath(project)
	if err != nil {
		t.Fatal(err)
	}
	lk := flock.New(lockPath)
	locked, err := lk.TryLock()
	if err != nil || !locked {
		t.Fatalf("could not hold the project lock for the test: locked=%v err=%v", locked, err)
	}
	defer lk.Close()

	cases := []struct {
		name string
		run  func() error
	}{
		{"fork", func() error { return (&sessionForkCmd{Source: "review", Name: "forked"}).Run() }},
		{"rename", func() error { return (&sessionRenameCmd{From: "review", To: "renamed"}).Run() }},
		{"delete", func() error { return (&sessionDeleteCmd{Name: "review", Yes: true}).Run() }},
	}
	for _, tc := range cases {
		err := tc.run()
		if err == nil || !strings.Contains(err.Error(), "an instance is already running") {
			t.Errorf("%s while locked: err = %v; want a refusal naming the running instance", tc.name, err)
		}
	}

	sessions, err := history.ListSessions(project)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].Name != "review" {
		t.Errorf("a refused mutation changed the sessions: %+v", sessions)
	}
	// The read-only listing stays unlocked, so completions keep working under
	// a running chat.
	if err := (&sessionListCmd{Names: true}).Run(); err != nil {
		t.Errorf("session list should not need the project lock: %v", err)
	}
}

// With the lock free, rename and delete work as before — the lock is a guard
// against a concurrent chat, not a new restriction on ordinary use.
func TestSessionRenameAndDeleteWhenUnlocked(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := filepath.Join(t.TempDir(), "scratch-project")
	seedForkSource(t, project, "review")

	if err := (&sessionRenameCmd{From: "review", To: "renamed"}).Run(); err != nil {
		t.Fatal(err)
	}
	if err := (&sessionDeleteCmd{Name: "renamed", Yes: true}).Run(); err != nil {
		t.Fatal(err)
	}
	sessions, err := history.ListSessions(project)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 0 {
		t.Errorf("rename + delete left sessions behind: %+v", sessions)
	}
}
