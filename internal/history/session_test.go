package history

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dbohdan.com/strument/internal/record"
)

// A session name is a directory name, and it arrives from outside twice over:
// --session is whatever was typed, and `current` is a file an editor can open.
func TestSessionNamesThatWouldReachOutOfTheStateDirectory(t *testing.T) {
	for _, bad := range []string{
		"", "..", ".", "../../etc", "a/b", `a\b`, ".hidden",
		"-leading-dash", "_leading-underscore", "has space", "tab\there",
		"null\x00byte", strings.Repeat("x", maxSessionName+1),
		// Windows names: a trailing dot is dropped, so "spike." is "spike";
		// device names open a device, extension or not, in any case.
		"spike.", "con", "NUL", "nul.txt", "Com1", "lpt9.log", "aux",
	} {
		if err := ValidSessionName(bad); err == nil {
			t.Errorf("ValidSessionName(%q) allowed it", bad)
		}
	}
	for _, good := range []string{"default", "review", "spike-2", "api_v2", "v1.2", "a", "9lives",
		"console", "com10", "com0", "null", "lpt", "auxiliary"} {
		if err := ValidSessionName(good); err != nil {
			t.Errorf("ValidSessionName(%q) = %v, want it allowed", good, err)
		}
	}
}

// The check has to be on the path builder, not only on the flag: a name that
// skipped it would be joined onto a path and escape.
func TestSessionDirRefusesANameThatEscapes(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := t.TempDir()

	if p, err := SessionDir(project, "../../../etc"); err == nil {
		t.Errorf("SessionDir escaped to %q", p)
	}
	// The empty name is the documented way to mean "the default one".
	p, err := SessionDir(project, "")
	if err != nil {
		t.Fatalf("the empty name should mean the default session: %v", err)
	}
	if filepath.Base(p) != DefaultSession {
		t.Errorf("SessionDir(\"\") = %q, want the default session", p)
	}
}

// A `current` file edited into something unusable opens the default session
// rather than refusing to start: the sessions are all still on disk either way.
func TestCurrentSessionFallsBackWhenThePointerIsUnusable(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := t.TempDir()
	if _, err := EnsureProjectDir(project, ""); err != nil {
		t.Fatal(err)
	}
	p, err := artifactPath(project, artCurrent)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"../../elsewhere", "", "  "} {
		if err := os.WriteFile(p, []byte(bad+"\n"), fileMode); err != nil {
			t.Fatal(err)
		}
		if got := CurrentSession(project); got != DefaultSession {
			t.Errorf("a `current` of %q gave session %q, want the default", bad, got)
		}
	}
}

// seedSession gives a project one session with n segments, each holding turns
// turn rows.
func seedSession(t *testing.T, project, name string, segments, turns int) {
	t.Helper()
	if _, err := EnsureSessionDir(project, name); err != nil {
		t.Fatal(err)
	}
	for i := range segments {
		seg, err := NewLogSegment(project, name, time.Date(2026, 9, 1+i, 12, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		b.WriteString(`{"type":"session","version":1}` + "\n")
		for range turns {
			b.WriteString(`{"type":"message","role":"user","text":"hi"}` + "\n")
			b.WriteString(`{"type":"turn","outcome":"Success"}` + "\n")
		}
		if err := os.WriteFile(seg, []byte(b.String()), fileMode); err != nil {
			t.Fatal(err)
		}
	}
}

func TestListSessionsCountsRunsAndTurns(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := t.TempDir()
	if _, err := EnsureProjectDir(project, ""); err != nil {
		t.Fatal(err)
	}
	seedSession(t, project, "review", 2, 3)
	seedSession(t, project, "spike", 1, 1)
	// A run started and quit: the header and nothing else. Not a run, so the
	// count agrees with the range `history --back` accepts.
	empty, err := NewLogSegment(project, "review", time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(empty, []byte(`{"type":"session","version":1}`+"\n"), fileMode); err != nil {
		t.Fatal(err)
	}
	if err := SetCurrentSession(project, "spike"); err != nil {
		t.Fatal(err)
	}
	// Not a session Strument could have made, so not a session.
	if err := os.WriteFile(filepath.Join(mustSessionsDir(t, project), "not a session"), nil, fileMode); err != nil {
		t.Fatal(err)
	}

	got, err := ListSessions(project)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]Session{}
	for _, s := range got {
		byName[s.Name] = s
	}
	if len(got) != 2 {
		t.Fatalf("listed %d sessions, want the 2 real ones: %+v", len(got), got)
	}
	if r := byName["review"]; r.Runs != 2 || r.Turns != 6 {
		t.Errorf("review: %d runs, %d turns; want 2 and 6", r.Runs, r.Turns)
	}
	if !byName["spike"].Current {
		t.Error("the session `current` names was not marked")
	}
	if byName["review"].Current {
		t.Error("a session that is not current was marked")
	}
	if byName["review"].Bytes == 0 {
		t.Error("a session with two segments reported no size")
	}
}

func TestDeleteSessionRemovesOnlyThatSession(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := t.TempDir()
	if _, err := EnsureProjectDir(project, ""); err != nil {
		t.Fatal(err)
	}
	seedSession(t, project, "keep", 1, 1)
	seedSession(t, project, "drop", 1, 1)
	// A blob is shared and named by its contents, so deleting one session
	// must not reclaim it.
	hash, err := PutBlob(project, []byte("a payload two sessions might point at"))
	if err != nil {
		t.Fatal(err)
	}

	if err := DeleteSession(project, "drop"); err != nil {
		t.Fatal(err)
	}
	got, err := ListSessions(project)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "keep" {
		t.Errorf("after deleting one session the listing is %+v", got)
	}
	if _, ok := GetBlob(project, hash); !ok {
		t.Error("deleting a session took a shared blob with it")
	}
	if err := DeleteSession(project, "drop"); err == nil {
		t.Error("deleting a session that is gone should say so")
	}
	if err := DeleteSession(project, "../../etc"); err == nil {
		t.Error("delete accepted a name that escapes")
	}
}

func TestRenameSessionFollowsTheCurrentPointer(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := t.TempDir()
	if _, err := EnsureProjectDir(project, ""); err != nil {
		t.Fatal(err)
	}
	seedSession(t, project, "spike", 1, 2)
	seedSession(t, project, "other", 1, 1)
	if err := SetCurrentSession(project, "spike"); err != nil {
		t.Fatal(err)
	}

	if err := RenameSession(project, "spike", "impl"); err != nil {
		t.Fatal(err)
	}
	if got := CurrentSession(project); got != "impl" {
		t.Errorf("current = %q, want it to follow the rename", got)
	}
	sessions, err := ListSessions(project)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sessions {
		if s.Name == "spike" {
			t.Error("the old name is still listed")
		}
		if s.Name == "impl" && s.Turns != 2 {
			t.Errorf("the renamed session has %d turns, want its 2", s.Turns)
		}
	}

	// Two sessions are two conversations, and there is no way to interleave
	// their records that would not invent a history neither of them had.
	if err := RenameSession(project, "impl", "other"); err == nil {
		t.Error("renaming onto an existing session should be refused, not merged")
	}
	if err := RenameSession(project, "gone", "anything"); err == nil {
		t.Error("renaming a session that does not exist should say so")
	}
}

func mustSessionsDir(t *testing.T, project string) string {
	t.Helper()
	d, err := artifactPath(project, artSessions)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// The pointer must not outlive what it points at: a `current` naming a
// deleted session would make the next run recreate it empty, under a name the
// user associates with work they had done.
func TestDeletingTheCurrentSessionClearsThePointer(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := t.TempDir()
	if _, err := EnsureProjectDir(project, ""); err != nil {
		t.Fatal(err)
	}
	seedSession(t, project, "spike", 1, 1)
	seedSession(t, project, "other", 1, 1)
	if err := SetCurrentSession(project, "spike"); err != nil {
		t.Fatal(err)
	}

	if err := DeleteSession(project, "other"); err != nil {
		t.Fatal(err)
	}
	if got := CurrentSession(project); got != "spike" {
		t.Errorf("deleting another session moved the pointer to %q", got)
	}
	if err := DeleteSession(project, "spike"); err != nil {
		t.Fatal(err)
	}
	if got := CurrentSession(project); got != DefaultSession {
		t.Errorf("current = %q after deleting it, want the default", got)
	}
}

// And a directory removed by other means — an rm -rf, a partial restore —
// leaves the pointer naming nothing, which reads as the default too.
func TestCurrentSessionFallsBackWhenItsDirectoryIsGone(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := t.TempDir()
	if _, err := EnsureProjectDir(project, ""); err != nil {
		t.Fatal(err)
	}
	seedSession(t, project, "spike", 1, 1)
	if err := SetCurrentSession(project, "spike"); err != nil {
		t.Fatal(err)
	}
	dir, err := SessionDir(project, "spike")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if got := CurrentSession(project); got != DefaultSession {
		t.Errorf("current = %q with its directory gone, want the default", got)
	}
}

// seedBlobRecord gives a session one segment whose user message points at a
// stored payload, so a fork's record can be resolved and compared with the
// source's.
func seedBlobRecord(t *testing.T, project, session string) (hash string) {
	t.Helper()
	payload := "the fork shares this payload with its source"
	var err error
	hash, err = PutBlob(project, []byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	seg, err := NewLogSegment(project, session, time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	rows := []record.Record{
		{Type: record.KindSession, Version: record.Version, Model: "mimo"},
		{Type: record.KindMessage, Role: "user", Text: "read the file"},
		{Type: record.KindMessage, Role: "tool", Blob: hash, Bytes: len(payload), Summary: "the fork shares"},
	}
	var b strings.Builder
	for _, r := range rows {
		line, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(seg, []byte(b.String()), fileMode); err != nil {
		t.Fatal(err)
	}
	return hash
}

func TestForkSessionCopiesTheConversation(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := t.TempDir()
	if _, err := EnsureProjectDir(project, ""); err != nil {
		t.Fatal(err)
	}
	seedSession(t, project, "review", 2, 3)
	hash := seedBlobRecord(t, project, "review")
	if err := SaveResume(project, "review", Resume{Model: "mimo"}); err != nil {
		t.Fatal(err)
	}
	// undo.json describes edits to one working tree; it must not cross over.
	if err := SaveUndo(project, "review", UndoState{Turns: []UndoTurn{{Entries: []UndoEntry{{Path: "a.go", Existed: true}}}}}, MaxUndoTurns); err != nil {
		t.Fatal(err)
	}
	if err := SetCurrentSession(project, "review"); err != nil {
		t.Fatal(err)
	}

	name, err := ForkSession(project, "review", "experiment")
	if err != nil {
		t.Fatal(err)
	}
	if name != "experiment" {
		t.Fatalf("ForkSession returned %q, want experiment", name)
	}
	if got := CurrentSession(project); got != "review" {
		t.Errorf("forking moved current to %q", got)
	}

	// The record reads back with the same turns and the same resolved payload.
	srcRecords, srcMissing, err := ReadSessionRecords(project, "review")
	if err != nil {
		t.Fatal(err)
	}
	forkRecords, forkMissing, err := ReadSessionRecords(project, name)
	if err != nil {
		t.Fatal(err)
	}
	if len(forkRecords) != len(srcRecords) || forkMissing != srcMissing {
		t.Errorf("fork: %d records, %d missing; source: %d, %d",
			len(forkRecords), forkMissing, len(srcRecords), srcMissing)
	}
	if len(TurnsFromRecords(forkRecords)) != len(TurnsFromRecords(srcRecords)) {
		t.Error("the fork has a different number of turns")
	}
	if _, ok := GetBlob(project, hash); !ok {
		t.Error("the shared blob vanished")
	}
	if got := LoadResume(project, name).Model; got != "mimo" {
		t.Errorf("the fork's model = %q, want mimo", got)
	}
	undoPath, err := sessionArtifactPath(project, name, sartUndo)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(undoPath); !os.IsNotExist(err) {
		t.Errorf("the fork has an undo record (stat err = %v); it must start fresh", err)
	}

	// The source is untouched.
	srcAfter, _ := ListSessions(project)
	found := false
	for _, s := range srcAfter {
		if s.Name == "review" {
			found = true
			if s.Turns != 6 {
				t.Errorf("the source now shows %d turns, want 6", s.Turns)
			}
		}
	}
	if !found {
		t.Error("forking removed the source")
	}
}

func TestForkSessionAutoNamesAndSharesBlobs(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := t.TempDir()
	if _, err := EnsureProjectDir(project, ""); err != nil {
		t.Fatal(err)
	}
	seedSession(t, project, "review", 1, 1)

	n1, err := ForkSession(project, "review", "")
	if err != nil {
		t.Fatal(err)
	}
	if n1 != "review-2" {
		t.Errorf("first fork = %q, want review-2", n1)
	}
	n2, err := ForkSession(project, "review", "")
	if err != nil {
		t.Fatal(err)
	}
	if n2 != "review-3" {
		t.Errorf("second fork = %q, want review-3", n2)
	}
	// Forking a fork names it after the fork, not after its source.
	n3, err := ForkSession(project, n1, "")
	if err != nil {
		t.Fatal(err)
	}
	if n3 != "review-2-2" {
		t.Errorf("fork of a fork = %q, want review-2-2", n3)
	}
}

func TestForkSessionRefusesBadArguments(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := t.TempDir()
	if _, err := EnsureProjectDir(project, ""); err != nil {
		t.Fatal(err)
	}
	seedSession(t, project, "review", 1, 1)

	// Create a session to collide with before the refusal checks.
	if _, err := ForkSession(project, "review", "taken"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ source, dest string }{
		{"gone", "forked"},      // source that is not there
		{"review", "review"},    // forking onto itself
		{"review", "taken"},     // a destination that already exists
		{"../../etc", "forked"}, // source that escapes
		{"review", "../../etc"}, // dest that escapes
		{"review", "bad name"},  // invalid dest
	} {
		if _, err := ForkSession(project, tc.source, tc.dest); err == nil {
			t.Errorf("ForkSession(%q, %q) was allowed", tc.source, tc.dest)
		}
	}
	// A failed fork leaves no directory behind.
	if _, err := SessionDir(project, "forked"); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(mustSessionsDir(t, project))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), "forking") {
			t.Errorf("a failed fork left %q behind", e.Name())
		}
	}
	// A temp directory that survived a crash must not be listed as a session:
	// its leading dot makes ValidSessionName refuse it.
	if err := os.Mkdir(filepath.Join(mustSessionsDir(t, project), ".forking-review-2"), dirMode); err != nil {
		t.Fatal(err)
	}
	listed, err := ListSessions(project)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range listed {
		if strings.Contains(s.Name, "forking") {
			t.Errorf("an abandoned temp directory was listed as session %q", s.Name)
		}
	}
}

// A fork stages into a directory of its own. A leftover from a crashed fork
// must survive a later fork untouched (the old predictable staging name let one
// fork RemoveAll another's work), and must never be listed as a session.
func TestForkSessionUsesPrivateStaging(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := t.TempDir()
	if _, err := EnsureProjectDir(project, ""); err != nil {
		t.Fatal(err)
	}
	seedSession(t, project, "review", 1, 1)

	stale := filepath.Join(mustSessionsDir(t, project), ".forking-stale")
	if err := os.Mkdir(stale, dirMode); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(stale, "marker")
	if err := os.WriteFile(marker, []byte("another fork's half-written copy"), fileMode); err != nil {
		t.Fatal(err)
	}

	if _, err := ForkSession(project, "review", "experiment"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("a later fork removed a crashed fork's staging directory: %v", err)
	}
	listed, err := ListSessions(project)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range listed {
		if strings.Contains(s.Name, "forking") {
			t.Errorf("an abandoned staging directory was listed as session %q", s.Name)
		}
	}
	// The fork itself has no staging directory left behind.
	entries, err := os.ReadDir(mustSessionsDir(t, project))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".forking-") && e.Name() != ".forking-stale" {
			t.Errorf("a successful fork left staging dir %q behind", e.Name())
		}
	}
}

func TestFreeForkNameFitsTheLengthCap(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := t.TempDir()
	if _, err := EnsureProjectDir(project, ""); err != nil {
		t.Fatal(err)
	}
	// A valid 64-character name whose trailing separator has to be trimmed
	// before the -2 suffix can fit within the cap.
	long := strings.Repeat("a", maxSessionName-1) + "_"
	seedSession(t, project, long, 1, 1)
	name, err := freeForkName(project, long)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidSessionName(name); err != nil {
		t.Errorf("freeForkName(%q) = %q, not usable: %v", long, name, err)
	}
	want := strings.Repeat("a", maxSessionName-2) + "-2"
	if name != want {
		t.Errorf("freeForkName(%q) = %q, want %q", long, name, want)
	}
}
