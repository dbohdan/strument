package main

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"dbohdan.com/strument/internal/config"
	"dbohdan.com/strument/internal/history"
)

// The editor is a command, not a program name, and the whole reason it goes
// through the shell-word splitter is the cases in this table: an editor that
// takes a flag, and one whose path has a space in it.
func TestEditorArgv(t *testing.T) {
	tests := []struct {
		name   string
		env    map[string]string
		want   []string
		reason string
	}{
		{
			name: "neither is set",
			want: []string{"vi", "/f"},
		},
		{
			name: "EDITOR alone",
			env:  map[string]string{"EDITOR": "nano"},
			want: []string{"nano", "/f"},
		},
		{
			name:   "VISUAL wins",
			env:    map[string]string{"VISUAL": "emacsclient", "EDITOR": "nano"},
			want:   []string{"emacsclient", "/f"},
			reason: "age-edit's order, and the convention VISUAL exists for",
		},
		{
			name: "arguments are kept",
			env:  map[string]string{"EDITOR": "code --wait"},
			want: []string{"code", "--wait", "/f"},
		},
		{
			name:   "a quoted path with a space",
			env:    map[string]string{"EDITOR": `"/opt/My Editor/bin/ed" --wait`},
			want:   []string{"/opt/My Editor/bin/ed", "--wait", "/f"},
			reason: "strings.Fields would have split this into three broken pieces",
		},
		{
			name:   "whitespace only is unset",
			env:    map[string]string{"VISUAL": "   ", "EDITOR": "nano"},
			want:   []string{"nano", "/f"},
			reason: "somebody's stray quoting, not a request to run a nameless program",
		},
		{
			name: "both empty falls back",
			env:  map[string]string{"VISUAL": "", "EDITOR": ""},
			want: []string{"vi", "/f"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Unix with vi present, so the fallback rows above are about the
			// variables rather than about what happens to be installed here.
			got := editorArgvFor("/f", func(k string) string { return tc.env[k] }, found("vi"), "linux")
			if !slices.Equal(got, tc.want) {
				t.Errorf("editorArgv = %q, want %q\n%s", got, tc.want, tc.reason)
			}
		})
	}
}

// found builds a PATH lookup that succeeds for exactly these names. The
// platform branch below turns on which editors exist, and a test that asked the
// host would be testing the host.
func found(names ...string) func(string) (string, error) {
	return func(name string) (string, error) {
		if slices.Contains(names, name) {
			return "/usr/bin/" + name, nil
		}
		return "", exec.ErrNotFound
	}
}

// What runs when neither variable is set.
//
// Windows has no editor everyone has: EDIT.COM is long gone and Microsoft Edit
// ships only with recent Windows 11, so the answer is a probe rather than an
// assertion — and a console editor is preferred to a graphical one, because
// somebody reaching this over SSH has a terminal and no desktop.
func TestEditorFallbackPerPlatform(t *testing.T) {
	none := func(k string) string { _ = k; return "" }
	tests := []struct {
		name    string
		goos    string
		present []string
		want    string
	}{
		{
			name: "unix: vi, which POSIX requires",
			goos: "linux", present: []string{"vi", "notepad"}, want: "vi",
		},
		{
			name: "windows: a console editor when there is one",
			goos: "windows", present: []string{"edit", "notepad"}, want: "edit",
		},
		{
			name: "windows: notepad when there is not",
			goos: "windows", present: []string{"notepad"}, want: "notepad",
		},
		{
			// Nothing to run, so the error runEditor produces has to name
			// something. The last candidate is the one every Windows has, which
			// makes the message the most useful of the bad options.
			name: "windows: nothing found still names a program",
			goos: "windows", present: nil, want: "notepad",
		},
		{
			name: "unix: nothing found still names a program",
			goos: "linux", present: nil, want: "vi",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := editorArgvFor("/f", none, found(tc.present...), tc.goos)
			if !slices.Equal(got, []string{tc.want, "/f"}) {
				t.Errorf("fallback on %s with %q installed = %q, want %s",
					tc.goos, tc.present, got, tc.want)
			}
		})
	}

	// The counter-arm: an editor the user named wins over any of this. The
	// probe must never override a choice that was actually made, including one
	// naming a program that is not on PATH — plenty of editors are launched
	// through a wrapper the check would not find.
	got := editorArgvFor("/f", func(k string) string {
		if k == "EDITOR" {
			return "my-editor"
		}
		return ""
	}, found(), "windows")
	if !slices.Equal(got, []string{"my-editor", "/f"}) {
		t.Errorf("$EDITOR lost to the platform fallback: %q", got)
	}
}

// Which of the two project config spellings `--project` acts on. An existing
// file always wins; the choice only ever decides where a *first* config goes.
func TestProjectConfigPathForEdit(t *testing.T) {
	t.Run("nothing yet", func(t *testing.T) {
		root := t.TempDir()
		got, err := projectConfigPathForEdit(root)
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(root, config.ProjectConfigName); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	})

	t.Run("a project with a .strument directory keeps its files together", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, config.ProjectConfigDir, "skills"), 0o755); err != nil {
			t.Fatal(err)
		}
		got, err := projectConfigPathForEdit(root)
		if err != nil {
			t.Fatal(err)
		}
		want := filepath.Join(root, config.ProjectConfigDir, filepath.FromSlash(config.ProjectConfigInDir))
		if got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	})

	// An existing config wins over the rule above, in both spellings, or
	// `config edit` would open a new empty file beside the real one.
	for _, rel := range config.ProjectConfigPaths {
		t.Run("existing "+rel+" wins", func(t *testing.T) {
			root := t.TempDir()
			// The .strument directory exists either way here, so the "keep
			// them together" branch would fire if the existing file did not
			// take precedence.
			if err := os.MkdirAll(filepath.Join(root, config.ProjectConfigDir), 0o755); err != nil {
				t.Fatal(err)
			}
			want := writeAt(t, root, rel, "shell = True\n")
			got, err := projectConfigPathForEdit(root)
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Errorf("got %s, want %s", got, want)
			}
		})
	}

	// The refusal comes from config.FindProjectConfig, which is the point of
	// going through it: this command and the loader cannot disagree about what
	// a conflict is.
	t.Run("both spellings is a refusal", func(t *testing.T) {
		root := t.TempDir()
		writeAt(t, root, config.ProjectConfigPaths[0], "# one\n")
		writeAt(t, root, config.ProjectConfigPaths[1], "# two\n")
		if got, err := projectConfigPathForEdit(root); err == nil {
			t.Errorf("a project with both configs resolved to %s", got)
		}
	})
}

func writeAt(t *testing.T, root, rel, body string) string {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func captureStdout(t *testing.T, f func() error) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	os.Stdout = w
	runErr := f()
	_ = w.Close()
	os.Stdout = saved
	var out bytes.Buffer
	if _, err := io.Copy(&out, r); err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	return out.String(), runErr
}

// `config path` answers for a file that is not there, which is most of the
// point: someone who has not written a config yet is exactly who needs to be
// told where it goes.
func TestConfigPathAnswersForAMissingFile(t *testing.T) {
	writeTempUserConfig(t, "# empty\n")
	userPath, err := config.DefaultUserConfigPath()
	if err != nil {
		t.Fatal(err)
	}

	out, err := captureStdout(t, func() error { return (&configPathCmd{}).Run(&configCmd{}) })
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out) != userPath {
		t.Errorf("config path = %q, want the user config %q", strings.TrimSpace(out), userPath)
	}

	// --project, in a project with nothing written yet.
	out, err = captureStdout(t, func() error { return (&configPathCmd{}).Run(&configCmd{Project: true}) })
	if err != nil {
		t.Fatal(err)
	}
	got := strings.TrimSpace(out)
	if filepath.Base(got) != config.ProjectConfigName {
		t.Errorf("config --project path = %q, want a path ending in %s", got, config.ProjectConfigName)
	}
	if got == userPath {
		t.Error("--project returned the user config")
	}
}

// The scope flags select one file, so the two commands that print the *merged*
// config refuse them rather than accepting them and doing something else.
func TestConfigScopeFlagsRefusedWhereTheyMeanNothing(t *testing.T) {
	for _, scope := range []configCmd{{User: true}, {Project: true}} {
		if err := scope.refuseScope("models"); err == nil {
			t.Errorf("config models accepted a scope flag: %+v", scope)
		}
	}
	// The counter-arm: with no scope flag the same call has to pass, or the
	// check above is refusing everything.
	if err := (&configCmd{}).refuseScope("models"); err != nil {
		t.Errorf("config models refused the no-flag case: %v", err)
	}
}

// `config edit` and `history edit` open the path their `path` sibling prints.
// Two commands that disagreed about which file they mean would be worse than
// either one being wrong.
func TestEditOpensThePathThatPathPrints(t *testing.T) {
	writeTempUserConfig(t, "# empty\n")
	// `history path` names the newest record segment, so there has to be one:
	// an unchatted project has no path to print and says so. State goes to a
	// temporary root so the segment is not left in the developer's own.
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	writeRecordSegment(t)

	var opened string
	var seamErr error
	seam := func(p string) error { opened = p; return seamErr }

	for _, tc := range []struct {
		name string
		run  func() error
		want func() (string, error)
	}{
		{
			name: "config --user",
			run:  func() error { return (&configEditCmd{edit: seam}).Run(&configCmd{}) },
			want: config.DefaultUserConfigPath,
		},
		{
			name: "config --project",
			run:  func() error { return (&configEditCmd{edit: seam}).Run(&configCmd{Project: true}) },
			want: (&configCmd{Project: true}).scopedFile,
		},
		{
			name: "history",
			run:  func() error { return (&historyEditCmd{edit: seam}).Run(&historyCmd{}) },
			want: func() (string, error) { return historyRun("", nil) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opened = ""
			want, err := tc.want()
			if err != nil {
				t.Fatal(err)
			}
			if err := tc.run(); err != nil {
				t.Fatal(err)
			}
			if opened != want {
				t.Errorf("opened %q, want %q", opened, want)
			}
		})
	}

	// An editor that exits badly must fail the command. Someone whose $EDITOR
	// is a typo must not be told the file was edited.
	seamErr = errors.New("exec: no such editor")
	if err := (&configEditCmd{edit: seam}).Run(&configCmd{}); err == nil {
		t.Error("config edit exited 0 after the editor failed")
	}
	if err := (&historyEditCmd{edit: seam}).Run(&historyCmd{}); err == nil {
		t.Error("history edit exited 0 after the editor failed")
	}
}

// Editing a project config untrusts it, and a session then silently stops
// honouring the file the user just changed. The reminder is the whole reason
// `config --project edit` is worth having over `$EDITOR .strument.star`.
func TestProjectEditRemindsToTrust(t *testing.T) {
	writeTempUserConfig(t, "# empty\n")
	root, err := historyRoot()
	if err != nil {
		t.Fatal(err)
	}

	restore := captureStderr(t)
	err = (&configEditCmd{edit: func(p string) error {
		return os.WriteFile(p, []byte("shell = True\n"), 0o644)
	}}).Run(&configCmd{Project: true})
	got := restore()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "strument trust") {
		t.Errorf("no re-trust reminder after editing a project config:\n%s", got)
	}

	// The counter-arm: trusting it and then "editing" it without changing
	// anything must say nothing, or the reminder is unconditional and people
	// will learn to read past it.
	if err := (&trustCmd{Path: root, Yes: true}).Run(); err != nil {
		t.Fatal(err)
	}
	restore = captureStderr(t)
	err = (&configEditCmd{edit: func(string) error { return nil }}).Run(&configCmd{Project: true})
	got = restore()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "strument trust") {
		t.Errorf("an unchanged, trusted config was still nagged about:\n%s", got)
	}
}

func captureStderr(t *testing.T) func() string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stderr
	os.Stderr = w
	return func() string {
		_ = w.Close()
		os.Stderr = saved
		var out bytes.Buffer
		if _, err := io.Copy(&out, r); err != nil {
			t.Fatal(err)
		}
		_ = r.Close()
		return out.String()
	}
}

// writeRecordSegment gives the current project one session record, so the
// commands that read one have something to read.
func writeRecordSegment(t *testing.T) {
	t.Helper()
	root, err := historyRoot()
	if err != nil {
		t.Fatal(err)
	}
	seg, err := history.NewLogSegment(root, history.CurrentSession(root), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	line := `{"type":"turn","time":"2026-07-17T14:30:05Z","model":"flash",` +
		`"outcome":"Success","sent":10,"received":5,` +
		`"prompt":"hello","answer":"hi"}` + "\n"
	if err := os.WriteFile(seg, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
}

// `history --session <name>` acts on the conversation named rather than the
// one a chat would resume. Without it the two answers are the same, which is
// what makes a test that only ever passed "" unable to tell them apart.
func TestHistoryActsOnTheSessionNamed(t *testing.T) {
	writeTempUserConfig(t, "# empty\n")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	writeRecordSegment(t)

	root, err := historyRoot()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := history.EnsureSessionDir(root, "review"); err != nil {
		t.Fatal(err)
	}
	seg, err := history.NewLogSegment(root, "review", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	line := `{"type":"turn","time":"2026-07-18T09:00:00Z","model":"flash",` +
		`"outcome":"Success","prompt":"in review","answer":"yes"}` + "\n"
	if err := os.WriteFile(seg, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}

	named, err := historyRun("review", nil)
	if err != nil {
		t.Fatal(err)
	}
	current, err := historyRun("", nil)
	if err != nil {
		t.Fatal(err)
	}
	if named == current {
		t.Errorf("--session review resolved to the current session's record: %s", named)
	}
	if !strings.Contains(named, filepath.Join("sessions", "review")) {
		t.Errorf("path = %q, want it under the named session", named)
	}
	// A name that could reach out of the state directory is refused here too,
	// not only at the chat flag.
	if p, err := historyRun("../../etc", nil); err == nil {
		t.Errorf("historyPath escaped to %q", p)
	}
}

// --back takes a run's number, counted from 1 by the first run, or 0 and
// negatives counting back from the latest; runs that recorded nothing are not
// counted. markdown takes it too, and renders that run alone.
func TestHistoryBackCountsRuns(t *testing.T) {
	writeTempUserConfig(t, "# empty\n")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	root, err := historyRoot()
	if err != nil {
		t.Fatal(err)
	}
	session := history.CurrentSession(root)
	if _, err := history.EnsureSessionDir(root, session); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 9, 25, 9, 0, 0, 0, time.UTC)
	var runs []string
	for i, prompt := range []string{"first", "", "second", "third", ""} {
		seg, err := history.NewLogSegment(root, session, start.Add(time.Duration(i)*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		// Every run opens with the header; an empty prompt is a run that was
		// started and quit, and holds nothing else.
		body := `{"type":"session","version":1,"model":"flash"}` + "\n"
		if prompt != "" {
			body += `{"type":"turn","time":"2026-09-25T09:00:00Z","model":"flash",` +
				`"outcome":"Success","prompt":"` + prompt + `","answer":"ok"}` + "\n"
			runs = append(runs, seg)
		}
		if err := os.WriteFile(seg, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	back := func(n int) *int { return &n }

	for _, tc := range []struct {
		back *int
		want string
	}{
		{nil, runs[2]},      // the latest run with a turn, not the empty one after it
		{back(0), runs[2]},  // the same
		{back(-1), runs[1]}, // the one before
		{back(-2), runs[0]}, // the empty run between first and second is not counted
		{back(1), runs[0]},  // numbers count from the first run
		{back(2), runs[1]},
		{back(3), runs[2]},
	} {
		got, err := historyRun("", tc.back)
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			name := "unset"
			if tc.back != nil {
				name = strconv.Itoa(*tc.back)
			}
			t.Errorf("--back %s = %s, want %s", name, filepath.Base(got), filepath.Base(tc.want))
		}
	}
	for _, n := range []int{4, -3} {
		if _, err := historyRun("", back(n)); err == nil || !strings.Contains(err.Error(), "1 to 3, or 0 to -2") {
			t.Errorf("--back %d is out of range: err = %v, want one saying the range", n, err)
		}
	}

	out, err := captureStdout(t, func() error {
		return (&historyMarkdownCmd{}).Run(&historyCmd{Back: back(2)})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "second") || strings.Contains(out, "first") || strings.Contains(out, "third") {
		t.Errorf("markdown --back 2 should render the second run alone:\n%s", out)
	}
	whole, err := captureStdout(t, func() error { return (&historyMarkdownCmd{}).Run(&historyCmd{}) })
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"first", "second", "third"} {
		if !strings.Contains(whole, p) {
			t.Errorf("markdown without --back lost the %s run:\n%s", p, whole)
		}
	}
}

// history list shows each run's number, counted from 1 by the first run and
// listed newest first, with the empty run skipped and each row carrying the
// run's prompt. A later run does not renumber the earlier ones.
func TestHistoryListShowsStableNumbers(t *testing.T) {
	writeTempUserConfig(t, "# empty\n")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	root, err := historyRoot()
	if err != nil {
		t.Fatal(err)
	}
	session := history.CurrentSession(root)
	if _, err := history.EnsureSessionDir(root, session); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 9, 25, 9, 0, 0, 0, time.UTC)
	addRun := func(i int, prompt string) {
		t.Helper()
		seg, err := history.NewLogSegment(root, session, start.Add(time.Duration(i)*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		body := `{"type":"session","version":1,"model":"flash"}` + "\n"
		if prompt != "" {
			body += `{"type":"turn","time":"2026-09-25T09:00:00Z","model":"openrouter/x/flash",` +
				`"outcome":"Success","cost":0.5,"cost_known":true,"sent":2600,"received":433,` +
				`"prompt":"` + prompt + `","answer":"ok"}` + "\n"
		}
		if err := os.WriteFile(seg, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for i, prompt := range []string{"first", "", "second"} {
		addRun(i, prompt)
	}
	list := func() []string {
		t.Helper()
		out, err := captureStdout(t, func() error { return (&historyListCmd{}).Run(&historyCmd{}) })
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSpace(out), "\n")
	}

	lines := list()
	if len(lines) != 2 {
		t.Fatalf("%d rows, want 2 (the empty run is not one):\n%s", len(lines), strings.Join(lines, "\n"))
	}
	for i, want := range []struct {
		number int
		prompt string
	}{{2, "second"}, {1, "first"}} {
		f := strings.Fields(lines[i])
		if f[0] != strconv.Itoa(want.number) || !strings.HasSuffix(lines[i], want.prompt) {
			t.Errorf("row %d = %q, want number %d and prompt %q", i, lines[i], want.number, want.prompt)
		}
		if !strings.Contains(lines[i], "$0.50") || !strings.Contains(lines[i], " flash ") {
			t.Errorf("row %d = %q, want the cost and the model without its provider", i, lines[i])
		}
		if !strings.Contains(lines[i], "2.6k") || !strings.Contains(lines[i], "433") {
			t.Errorf("row %d = %q, want the sent and received token columns", i, lines[i])
		}
	}

	// A new run joins at the top with the next number; the others keep theirs.
	addRun(3, "third")
	lines = list()
	if len(lines) != 3 || !strings.HasPrefix(strings.TrimSpace(lines[0]), "3 ") ||
		!strings.HasPrefix(strings.TrimSpace(lines[2]), "1 ") || !strings.HasSuffix(lines[2], "first") {
		t.Errorf("a new run renumbered the old ones:\n%s", strings.Join(lines, "\n"))
	}

	back := 1
	if err := (&historyListCmd{}).Run(&historyCmd{Back: &back}); err == nil {
		t.Error("history list accepted --back, which picks one run of the list it shows")
	}
}

// session list --names prints the names and nothing else, for completions: an
// empty project prints nothing at all, where the listing prints a sentence
// that would otherwise be offered as a session name.
func TestSessionListNames(t *testing.T) {
	writeTempUserConfig(t, "# empty\n")
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	out, err := captureStdout(t, func() error { return (&sessionListCmd{Names: true}).Run() })
	if err != nil {
		t.Fatal(err)
	}
	if out != "" {
		t.Errorf("--names in a project with no sessions printed %q, want nothing", out)
	}

	root, err := historyRoot()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"review", "spike"} {
		if _, err := history.EnsureSessionDir(root, name); err != nil {
			t.Fatal(err)
		}
	}
	out, err = captureStdout(t, func() error { return (&sessionListCmd{Names: true}).Run() })
	if err != nil {
		t.Fatal(err)
	}
	if out != "review\nspike\n" {
		t.Errorf("--names printed %q, want one bare name per line", out)
	}
}

// history zip packs the run --back names, with its payloads, and refuses to
// write over a file that is already there: an archive made to be sent should
// never quietly replace the one sent yesterday.
func TestHistoryZipPacksOneRunAndNeverOverwrites(t *testing.T) {
	writeTempUserConfig(t, "# empty\n")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	root, err := historyRoot()
	if err != nil {
		t.Fatal(err)
	}
	session := history.CurrentSession(root)
	if _, err := history.EnsureSessionDir(root, session); err != nil {
		t.Fatal(err)
	}
	payload, err := history.PutBlob(root, []byte("the file Luna read\n"))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 9, 28, 9, 0, 0, 0, time.UTC)
	for i, prompt := range []string{"first", "second"} {
		seg, err := history.NewLogSegment(root, session, start.Add(time.Duration(i)*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		body := `{"type":"session","version":1,"model":"luna"}` + "\n" +
			`{"type":"message","role":"user","text":"` + prompt + `"}` + "\n"
		if i == 0 {
			body += `{"type":"message","role":"tool","tool_call_id":"c","blob":"` + payload + `","bytes":19,"summary":"read"}` + "\n"
		}
		body += `{"type":"turn","time":"2026-09-28T09:00:00Z","model":"luna","outcome":"Success","prompt":"` + prompt + `","answer":"ok"}` + "\n"
		if err := os.WriteFile(seg, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	out := filepath.Join(t.TempDir(), "run.zip")
	back := 1
	msg, err := captureStdout(t, func() error {
		return (&historyZipCmd{Output: out}).Run(&historyCmd{Back: &back})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg, "1 stored tool result") || !strings.Contains(msg, "look before you send it") {
		t.Errorf("summary = %q; want the payload count and the warning about what it holds", msg)
	}
	zr, err := zip.OpenReader(out)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
	}
	zr.Close()
	if len(names) != 2 || !strings.HasPrefix(names[0], "log/") || names[1] != "blobs/"+payload {
		t.Errorf("archive of run 1 holds %v; want its segment and its one payload", names)
	}

	before, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	err = (&historyZipCmd{Output: out}).Run(&historyCmd{})
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("second zip to the same file: err = %v; want a refusal", err)
	}
	if after, _ := os.ReadFile(out); !bytes.Equal(before, after) {
		t.Error("the refused zip changed the existing file")
	}
}
