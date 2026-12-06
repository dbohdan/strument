package coder

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"dbohdan.com/strument/internal/record"

	"dbohdan.com/strument/internal/config"
	"dbohdan.com/strument/internal/fixture"
	"dbohdan.com/strument/internal/gitrepo"
	"dbohdan.com/strument/internal/llm"
)

// lastToolResult returns the final tool-result message in the coder's history.
// With the loop closed, a turn's tool results are followed by the model's
// closing answer, so counting back from the end of the history is not stable;
// every tool scenario asserts through this instead.
func lastToolResult(t *testing.T, c *Coder) llm.Message {
	t.Helper()
	history := append(append([]llm.Message(nil), c.doneMessages...), c.curMessages...)
	for _, m := range slices.Backward(history) {
		if m.Role == llm.RoleTool {
			return m
		}
	}
	t.Fatalf("no tool result in history: %v", history)
	return llm.Message{}
}

// closingTurn is the stream that ends a turn: the model reports what it did and
// calls no tool. Every tool scenario needs one, because a turn whose last
// message is a tool call is mid-sentence and the harness re-sends on the
// results.
const closingTurn = `{"kind":"stream","events":[{"kind":"Answer","text":"Done."},{"kind":"Finish","finish_reason":"stop"}]}`

// TestToolRequestCarriesTools asserts the outgoing request advertises the
// tool set with tool_choice "auto", and that bash is gated on
// whether shell commands are enabled.
func TestToolRequestCarriesTools(t *testing.T) {
	sc := inlineScenario(t, `
{"kind":"meta","v":1,"scenario":"tool-request-schema","source":"authored"}
{"kind":"chat","editable":[]}
{"kind":"user","text":"hi"}
{"kind":"stream","events":[{"kind":"Answer","text":"hello"},{"kind":"Finish","finish_reason":"stop"}]}
`)
	env := setupScenario(t, sc, func(c *Coder) {
		c.SuggestShellCommands = false
	})
	var names []string
	var choice string
	env.stub.OnRequest = func(_ int, req llm.Request, _ *fixture.Request) error {
		choice = req.ToolChoice
		for _, td := range req.Tools {
			names = append(names, td.Name)
		}
		return nil
	}
	env.coder.Run(t.Context(), sc.User)

	if choice != "auto" {
		t.Errorf("tool_choice = %q, want auto", choice)
	}
	// The read-only tools always come first, ask_user_question with them (it
	// mutates nothing), then code (it computes, and mutates nothing either);
	// bash is gated off here, and no check is configured.
	want := []string{"read", "grep", "glob", "ls", "ask_user_question", "interrupt", "about", "run_code", "edit", "write", "commit"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("tools = %v, want %v (bash gated off)", names, want)
	}
}

// TestToolSetGating covers the conditional parts of the tool set: bash appears
// only when shell commands are enabled, check only when the project configured
// checks.
func TestToolSetGating(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*Coder)
		want   []string
	}{
		{
			"shell enabled, no check configured",
			func(c *Coder) { c.SuggestShellCommands = true },
			[]string{"read", "grep", "glob", "ls", "ask_user_question", "interrupt", "about", "run_code", "edit", "write", "bash", "commit"},
		},
		{
			"check configured",
			func(c *Coder) {
				c.SuggestShellCommands = true
				c.Check = []config.Check{{Name: "test", Argv: []string{"go", "test", "./..."}}}
			},
			[]string{"read", "grep", "glob", "ls", "ask_user_question", "interrupt", "about", "run_code", "edit", "write", "bash", "check", "commit"},
		},
		{
			"shell = False",
			func(c *Coder) { c.SuggestShellCommands = false },
			[]string{"read", "grep", "glob", "ls", "ask_user_question", "interrupt", "about", "run_code", "edit", "write", "commit"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &Coder{}
			tc.mutate(c)
			var names []string
			for _, td := range c.toolDefs() {
				names = append(names, td.Name)
			}
			if strings.Join(names, ",") != strings.Join(tc.want, ",") {
				t.Errorf("tools = %v, want %v", names, tc.want)
			}
		})
	}
}

// TestCheckToolListsChecksInDescription confirms the schema tells the model
// which names exist and what each one runs — the tool takes a name and never a
// command, so the description is the only place that information can live.
func TestCheckToolListsChecksInDescription(t *testing.T) {
	def := checkTool([]config.Check{
		{Name: "lint", Argv: []string{"golangci-lint", "run"}},
		{Name: "test", Argv: []string{"go", "test", "./..."}},
	})
	for _, want := range []string{"lint: golangci-lint run", "test: go test ./..."} {
		if !strings.Contains(def.Description, want) {
			t.Errorf("description missing %q:\n%s", want, def.Description)
		}
	}
	props, _ := def.Parameters["properties"].(map[string]any)
	nameProp, _ := props["name"].(map[string]any)
	enum, _ := nameProp["enum"].([]any)
	if len(enum) != 2 || enum[0] != "lint" || enum[1] != "test" {
		t.Errorf("name enum = %v, want the configured names in order", enum)
	}
}

// committingRepo is a Repo whose Commit succeeds with a fixed hash, so the
// auto-commit path (and its message) can be asserted. When asked is non-nil,
// Commit appends the fnames it received, so a test can assert exactly what
// git was asked to record. root, when set, is what Root answers — the
// commit-path filter needs a real root to test containment against.
type committingRepo struct {
	tracked []string
	asked   [][]string
	root    string
}

func (r *committingRepo) Root() string             { return r.root }
func (r *committingRepo) TrackedFiles() []string   { return r.tracked }
func (r *committingRepo) PathInRepo(_ string) bool { return true }
func (r *committingRepo) IsDirty(_ string) bool    { return false }
func (r *committingRepo) GitIgnored(_ string) bool { return false }
func (r *committingRepo) HeadSHA() string          { return "deadbeef" }
func (r *committingRepo) Commit(fnames, _ []string, _ string) (string, string, bool, error) {
	if r.asked != nil {
		r.asked = append(r.asked, fnames)
	}
	return "abc1234", "feat: change world to mars", true, nil
}
func (r *committingRepo) AttributeDirectCommits(string, string) ([]string, error) { return nil, nil }
func (r *committingRepo) TrailerValue() string                                    { return "" }

// TestToolEditApplies replays a single edit tool call and asserts
// the edit lands on disk, the outcome is a clean success, and the history is
// well-formed: user, assistant-with-tool-call, tool-result.
func TestToolEditApplies(t *testing.T) {
	sc := inlineScenario(t, `
{"kind":"meta","v":1,"scenario":"tool-edit","source":"authored"}
{"kind":"fs","path":"a.txt","content":"hello\nworld\n"}
{"kind":"chat","editable":["a.txt"]}
{"kind":"user","text":"change world to mars"}
{"kind":"stream","events":[{"kind":"ToolCall","tool_index":0,"tool_id":"call_1","tool_name":"edit","tool_args":"{\"path\":\"a.txt\",\"old_string\":\"world\\n\",\"new_string\":\"mars\\n\"}"},{"kind":"Finish","finish_reason":"tool_calls"}]}
{"kind":"expect_fs","path":"a.txt","content":"hello\nmars\n"}
{"kind":"expect_outcome","outcome":"Success","reflections":0}
{"kind":"expect_history","messages":[{"role":"user","text":"change world to mars"},{"role":"assistant","text":""},{"role":"tool","text":"Applied the edit to a.txt."},{"role":"assistant","text":"Done."}]}
`+closingTurn)
	env := setupScenario(t, sc, nil)
	env.run(t)

	// The assistant message must carry the tool call, and the tool result must
	// answer its id — otherwise the next send is a malformed request.
	history := env.coder.doneMessages
	assistant := history[1]
	if len(assistant.ToolCalls) != 1 || assistant.ToolCalls[0].ID != "call_1" {
		t.Fatalf("assistant tool calls = %+v, want one call_1", assistant.ToolCalls)
	}
	if history[2].ToolCallID != "call_1" {
		t.Errorf("tool result answers %q, want call_1", history[2].ToolCallID)
	}
}

// TestToolCreateFile replays a write call and asserts the new file is
// written with its contents.
func TestToolCreateFile(t *testing.T) {
	sc := inlineScenario(t, `
{"kind":"meta","v":1,"scenario":"tool-create","source":"authored"}
{"kind":"chat","editable":[]}
{"kind":"user","text":"add a greeting file"}
{"kind":"stream","events":[{"kind":"ToolCall","tool_index":0,"tool_id":"call_1","tool_name":"write","tool_args":"{\"path\":\"hi.txt\",\"content\":\"hi there\\n\"}"},{"kind":"Finish","finish_reason":"tool_calls"}]}
{"kind":"expect_fs","path":"hi.txt","content":"hi there\n"}
{"kind":"expect_outcome","outcome":"Success","reflections":0}
`+closingTurn)
	env := setupScenario(t, sc, nil)
	env.run(t)
}

// TestToolCreateFileOverwrites confirms write on an existing path
// replaces the whole file (not the old silent append) and tells the model it
// overwrote, so it doesn't assume the prior contents survived.
func TestToolCreateFileOverwrites(t *testing.T) {
	sc := inlineScenario(t, `
{"kind":"meta","v":1,"scenario":"tool-overwrite","source":"authored"}
{"kind":"fs","path":"cfg.txt","content":"old line 1\nold line 2\n"}
{"kind":"chat","editable":["cfg.txt"]}
{"kind":"user","text":"rewrite cfg.txt from scratch"}
{"kind":"stream","events":[{"kind":"ToolCall","tool_index":0,"tool_id":"call_1","tool_name":"write","tool_args":"{\"path\":\"cfg.txt\",\"content\":\"brand new\\n\"}"},{"kind":"Finish","finish_reason":"tool_calls"}]}
{"kind":"expect_fs","path":"cfg.txt","content":"brand new\n"}
{"kind":"expect_outcome","outcome":"Success","reflections":0}
`+closingTurn)
	env := setupScenario(t, sc, nil)
	env.run(t)

	result := lastToolResult(t, env.coder)
	if !strings.Contains(result.Text(), "Overwrote") {
		t.Errorf("result = %q, want it to note the overwrite", result.Text())
	}
}

// countingRepo records what it was asked to commit, so a test can pin how many
// commits one turn produces and over which files.
type countingRepo struct {
	committingRepo

	dirty bool // report every file as dirty, as a tree with the user's own work is
	calls [][]string
	msgs  []string // the messages the caller committed with

	// pre records each CommitContents call, and order the sequence of the
	// two kinds of commit.
	pre   []map[string][]byte
	order []string
}

func (r *countingRepo) CommitContents(files map[string][]byte, _ string) (string, bool, error) {
	r.pre = append(r.pre, files)
	r.order = append(r.order, "pre")
	return "pre1234", true, nil
}

func (r *countingRepo) IsDirty(string) bool { return r.dirty }

func (r *countingRepo) MarkIndex() (string, error)                     { return "m", nil }
func (r *countingRepo) IndexChangedSince(string) ([]string, error)     { return nil, nil }
func (r *countingRepo) DropMark(string)                                {}
func (r *countingRepo) ConflictedPaths([]string) ([]string, error)     { return nil, nil }
func (r *countingRepo) StagedChanges(paths []string) ([]string, error) { return paths, nil }

func (r *countingRepo) DirtyPaths() (map[string]bool, error) {
	m := map[string]bool{}
	for _, p := range r.tracked {
		m[p] = r.dirty
	}
	return m, nil
}

func (r *countingRepo) Commit(fnames, staged []string, message string) (string, string, bool, error) {
	r.calls = append(r.calls, fnames)
	r.order = append(r.order, "commit")
	r.msgs = append(r.msgs, message)
	return r.committingRepo.Commit(fnames, staged, message)
}

// TestCommitTakesEverythingPending: edits made across two sends and committed
// once land in that one commit, both files of it.
func TestCommitTakesEverythingPending(t *testing.T) {
	sc := inlineScenario(t, `
{"kind":"meta","v":1,"scenario":"one-commit-per-turn","source":"authored"}
{"kind":"fs","path":"a.txt","content":"hello\nworld\n"}
{"kind":"fs","path":"b.txt","content":"keep\nthis\n"}
{"kind":"chat","editable":["a.txt","b.txt"]}
{"kind":"user","text":"change world to mars, then this to that"}
{"kind":"stream","events":[{"kind":"ToolCall","tool_index":0,"tool_id":"call_1","tool_name":"edit","tool_args":"{\"path\":\"a.txt\",\"old_string\":\"world\\n\",\"new_string\":\"mars\\n\"}"},{"kind":"Finish","finish_reason":"tool_calls"}]}
{"kind":"stream","events":[{"kind":"ToolCall","tool_index":0,"tool_id":"call_2","tool_name":"edit","tool_args":"{\"path\":\"b.txt\",\"old_string\":\"this\\n\",\"new_string\":\"that\\n\"}"},{"kind":"Finish","finish_reason":"tool_calls"}]}
{"kind":"stream","events":[{"kind":"ToolCall","tool_index":0,"tool_id":"call_c","tool_name":"commit","tool_args":"{\"subject\":\"feat: change it\"}"},{"kind":"Finish","finish_reason":"tool_calls"}]}
{"kind":"expect_fs","path":"a.txt","content":"hello\nmars\n"}
{"kind":"expect_fs","path":"b.txt","content":"keep\nthat\n"}
{"kind":"expect_outcome","outcome":"Success","reflections":0}
`+closingTurn)
	repo := &countingRepo{committingRepo: committingRepo{tracked: []string{"a.txt", "b.txt"}}}
	env := setupScenario(t, sc, func(c *Coder) {
		c.Commits = true
		c.Repo = repo
	})
	env.run(t)

	if len(repo.calls) != 1 {
		t.Fatalf("Commit called %d times, want 1: %v", len(repo.calls), repo.calls)
	}
	if got := strings.Join(repo.calls[0], ","); got != "a.txt,b.txt" {
		t.Errorf("committed %q, want both files the model edited", got)
	}
}

// TestUncommittedChangesCommittedFirst: a file with uncommitted changes when
// the model's work began gets a commit of its own, of those contents, ahead of
// the model's commit — and only when the model commits.
//
// The second edit is the regression the old dirty commit had once: the turn's
// first edit leaves the file dirty, which must not read as uncommitted work
// a second time. The baseline is taken before the model's work, so it cannot.
func TestUncommittedChangesCommittedFirst(t *testing.T) {
	sc := inlineScenario(t, `
{"kind":"meta","v":1,"scenario":"uncommitted-before-edit","source":"authored"}
{"kind":"fs","path":"a.txt","content":"one\ntwo\n"}
{"kind":"chat","editable":["a.txt"]}
{"kind":"user","text":"change both lines, one at a time"}
{"kind":"stream","events":[{"kind":"ToolCall","tool_index":0,"tool_id":"call_1","tool_name":"edit","tool_args":"{\"path\":\"a.txt\",\"old_string\":\"one\\n\",\"new_string\":\"ONE\\n\"}"},{"kind":"Finish","finish_reason":"tool_calls"}]}
{"kind":"stream","events":[{"kind":"ToolCall","tool_index":0,"tool_id":"call_2","tool_name":"edit","tool_args":"{\"path\":\"a.txt\",\"old_string\":\"two\\n\",\"new_string\":\"TWO\\n\"}"},{"kind":"Finish","finish_reason":"tool_calls"}]}
{"kind":"stream","events":[{"kind":"ToolCall","tool_index":0,"tool_id":"call_c","tool_name":"commit","tool_args":"{\"subject\":\"feat: change it\"}"},{"kind":"Finish","finish_reason":"tool_calls"}]}
{"kind":"expect_fs","path":"a.txt","content":"ONE\nTWO\n"}
`+closingTurn)
	repo := &countingRepo{committingRepo: committingRepo{tracked: []string{"a.txt"}}, dirty: true}
	out := &captureOut{}
	env := setupScenario(t, sc, func(c *Coder) {
		c.Commits = true
		c.Repo = repo
		c.Out = out
		repo.root = c.Root
	})
	env.run(t)

	if len(repo.pre) != 1 || string(repo.pre[0]["a.txt"]) != "one\ntwo\n" {
		t.Fatalf("CommitContents calls = %q, want one, of a.txt as the turn found it", repo.pre)
	}
	if len(repo.calls) != 1 {
		t.Fatalf("Commit calls = %v; want one, the model's", repo.calls)
	}
	if repo.order[0] != "pre" {
		t.Errorf("order = %v, want the user's changes committed first", repo.order)
	}
	screen := strings.Join(out.lines, "\n")
	if got := strings.Count(screen, "Committed existing changes to a.txt first: pre1234"); got != 1 {
		t.Errorf("notice count = %d, want 1; output:\n%s", got, screen)
	}
}

// TestNoCommitWhenCommitsOff: with commits off, or in a dry run, a file with
// uncommitted changes is edited, the model asks to commit, and nothing is
// committed at all. The old dirty commit fired here regardless.
func TestNoCommitWhenCommitsOff(t *testing.T) {
	for _, dry := range []bool{false, true} {
		sc := inlineScenario(t, `
{"kind":"meta","v":1,"scenario":"no-commit-when-off","source":"authored"}
{"kind":"fs","path":"a.txt","content":"one\n"}
{"kind":"chat","editable":["a.txt"]}
{"kind":"user","text":"change it"}
{"kind":"stream","events":[{"kind":"ToolCall","tool_index":0,"tool_id":"call_1","tool_name":"edit","tool_args":"{\"path\":\"a.txt\",\"old_string\":\"one\\n\",\"new_string\":\"ONE\\n\"}"},{"kind":"Finish","finish_reason":"tool_calls"}]}
{"kind":"stream","events":[{"kind":"ToolCall","tool_index":0,"tool_id":"call_c","tool_name":"commit","tool_args":"{\"subject\":\"feat: change it\"}"},{"kind":"Finish","finish_reason":"tool_calls"}]}
`+closingTurn)
		repo := &countingRepo{committingRepo: committingRepo{tracked: []string{"a.txt"}}, dirty: true}
		env := setupScenario(t, sc, func(c *Coder) {
			c.Commits = dry // off for the first case; on for the dry run, which must still not commit
			c.DryRun = dry
			c.Repo = repo
			repo.root = c.Root
		})
		env.run(t)
		if len(repo.calls) != 0 || len(repo.pre) != 0 {
			t.Errorf("dry=%v: Commit called %v, CommitContents %v; want neither", dry, repo.calls, repo.pre)
		}
	}
}

// TestToolEditCommits asserts the model's commit happens and is reported to
// the user, and that the hash goes in the commit tool's result, not the
// edit's: the edit result says what it needs — the edit landed, in this file.
func TestToolEditCommits(t *testing.T) {
	sc := inlineScenario(t, `
{"kind":"meta","v":1,"scenario":"tool-commit","source":"authored"}
{"kind":"fs","path":"a.txt","content":"hello\nworld\n"}
{"kind":"chat","editable":["a.txt"]}
{"kind":"user","text":"change world to mars"}
{"kind":"stream","events":[{"kind":"ToolCall","tool_index":0,"tool_id":"call_1","tool_name":"edit","tool_args":"{\"path\":\"a.txt\",\"old_string\":\"world\\n\",\"new_string\":\"mars\\n\"}"},{"kind":"Finish","finish_reason":"tool_calls"}]}
{"kind":"stream","events":[{"kind":"ToolCall","tool_index":0,"tool_id":"call_c","tool_name":"commit","tool_args":"{\"subject\":\"feat: change it\"}"},{"kind":"Finish","finish_reason":"tool_calls"}]}
{"kind":"expect_fs","path":"a.txt","content":"hello\nmars\n"}
{"kind":"expect_outcome","outcome":"Success","reflections":0}
`+closingTurn)
	out := &captureOut{}
	env := setupScenario(t, sc, func(c *Coder) {
		c.Commits = true
		c.Repo = &committingRepo{tracked: []string{"a.txt"}}
		c.Out = out
	})
	env.run(t)

	if joined := strings.Join(out.lines, "\n"); !strings.Contains(joined, "Commit abc1234") {
		t.Errorf("the commit was not reported to the user:\n%s", joined)
	}
	if result := lastToolResult(t, env.coder).Text(); !strings.Contains(result, "Committed abc1234") {
		t.Errorf("commit result = %q, want the hash", result)
	}
}

// TestToolSuggestCommand replays a bash call: the user confirms,
// the command runs, and its output comes back as the tool result.
func TestToolSuggestCommand(t *testing.T) {
	sc := inlineScenario(t, `
{"kind":"meta","v":1,"scenario":"tool-command","source":"authored"}
{"kind":"chat","editable":[]}
{"kind":"user","text":"run the tests"}
{"kind":"confirm","prompt":"Run shell command?","answer":"yes"}
{"kind":"command","block":"go test ./...","exit":0,"output":"ok\n"}
{"kind":"stream","events":[{"kind":"ToolCall","tool_index":0,"tool_id":"call_1","tool_name":"bash","tool_args":"{\"command\":\"go test ./...\",\"purpose\":\"run the tests\"}"},{"kind":"Finish","finish_reason":"tool_calls"}]}
{"kind":"expect_outcome","outcome":"Success","reflections":0}
`+closingTurn)
	env := setupScenario(t, sc, nil)
	env.run(t)

	result := lastToolResult(t, env.coder)
	if result.ToolCallID != "call_1" {
		t.Fatalf("tool result answers %q, want call_1", result.ToolCallID)
	}
	if !strings.Contains(result.Text(), "Exit status: 0") || !strings.Contains(result.Text(), "ok") {
		t.Errorf("command result = %q, want it to carry exit status and output", result.Text())
	}
}

// TestToolSuggestCommandDeclined confirms a declined command reports back
// without running.
func TestToolSuggestCommandDeclined(t *testing.T) {
	sc := inlineScenario(t, `
{"kind":"meta","v":1,"scenario":"tool-command-no","source":"authored"}
{"kind":"chat","editable":[]}
{"kind":"user","text":"run the tests"}
{"kind":"confirm","prompt":"Run shell command?","answer":"no"}
{"kind":"stream","events":[{"kind":"ToolCall","tool_index":0,"tool_id":"call_1","tool_name":"bash","tool_args":"{\"command\":\"rm -rf /\",\"purpose\":\"oops\"}"},{"kind":"Finish","finish_reason":"tool_calls"}]}
{"kind":"expect_outcome","outcome":"Success","reflections":0}
`+closingTurn)
	env := setupScenario(t, sc, nil)
	env.run(t)

	result := lastToolResult(t, env.coder)
	if !strings.Contains(result.Text(), "chose not to run") {
		t.Errorf("declined result = %q, want a not-run message", result.Text())
	}
}

// recordingConfirmer captures the request it was asked, so a test can assert
// on what the user would have been shown rather than only on the answer.
type recordingConfirmer struct {
	got    []ConfirmRequest
	answer bool
}

func (rc *recordingConfirmer) Confirm(req ConfirmRequest) ConfirmResult {
	rc.got = append(rc.got, req)
	return ConfirmResult{Yes: rc.answer}
}

// TestBashRequiresAPurpose pins the schema. The prompt is worth exactly what
// the user reads off it, and a model that is not asked for a claim about the
// command writes a label or nothing at all.
func TestBashRequiresAPurpose(t *testing.T) {
	required, ok := bashTool().Parameters["required"].([]any)
	if !ok {
		t.Fatalf("bash schema has no required list: %#v", bashTool().Parameters)
	}
	if !slices.Contains(required, any("command")) || !slices.Contains(required, any("purpose")) {
		t.Errorf("required = %v, want both command and purpose", required)
	}
}

// askToolArgs is a one-question argument object with two options.
const askToolArgs = `{"questions":[{"question":"Which format?","options":[` +
	`{"label":"RFC 3339","description":"matches the other loggers"},` +
	`{"label":"Unix epoch","description":"compact"}]}]}`

// askToolArgsJSONL is the same arguments JSON-escaped for embedding in a
// fixture stream row's tool_args.
const askToolArgsJSONL = `{\"questions\":[{\"question\":\"Which format?\",\"options\":[` +
	`{\"label\":\"RFC 3339\",\"description\":\"matches the other loggers\"},` +
	`{\"label\":\"Unix epoch\",\"description\":\"compact\"}]}]}`

// askStreamTurn is a stream row whose one tool call asks the question above.
const askStreamTurn = `{"kind":"stream","events":[{"kind":"ToolCall","tool_index":0,"tool_id":"call_1",` +
	`"tool_name":"ask_user_question","tool_args":"` + askToolArgsJSONL + `"},` +
	`{"kind":"Finish","finish_reason":"tool_calls"}]}`

// TestParseAskAnswer pins the whole-fallback rule from the spec: the typed
// line resolves to labels only when every comma-separated token is a valid
// in-range index; anything else is the entire raw input as one free-text
// answer, never a partial interpretation.
func TestParseAskAnswer(t *testing.T) {
	req := AskRequest{Question: "q", Options: []AskOption{
		{Label: "one"}, {Label: "two"}, {Label: "three"},
	}}
	for _, tc := range []struct {
		input string
		multi bool
		want  []string
	}{
		{"1", false, []string{"one"}},
		{" 2 ", false, []string{"two"}},
		{"1, 3", true, []string{"one", "three"}},
		// The "Other" row (index 4) is a blank custom answer.
		{"4", false, nil},
		// Out of range and unparseable tokens fall through to raw text.
		{"0", false, []string{"0"}},
		{"5", false, []string{"5"}},
		{"1.5", false, []string{"1.5"}},
		{"rfc3339, but with milliseconds", false, []string{"rfc3339, but with milliseconds"}},
		// A partial parse never partially selects.
		{"1, x", true, []string{"1, x"}},
		// Multi-index to a single-select question is out of range for it.
		{"1,2", false, []string{"1,2"}},
		{"", false, nil},
	} {
		req.MultiSelect = tc.multi
		got := ParseAskAnswer(req, tc.input)
		if strings.Join(got, "|") != strings.Join(tc.want, "|") {
			t.Errorf("ParseAskAnswer(%q, multi=%v) = %v, want %v", tc.input, tc.multi, got, tc.want)
		}
	}
}

// TestParseAskArgs covers the decode-and-validate half: the caps the schema
// states are enforced on the Go side too, and a violation is a model-facing
// message.
func TestParseAskArgs(t *testing.T) {
	q := func(n int) string {
		var b strings.Builder
		b.WriteString(`{"questions":[`)
		for i := range n {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `{"question":"q%d","options":[{"label":"a","description":""},{"label":"b","description":""}]}`, i)
		}
		b.WriteString(`]}`)
		return b.String()
	}
	for _, tc := range []struct {
		name, args, wantErr string
	}{
		{"valid", askToolArgs, ""},
		{"bad json", `{`, "not valid JSON"},
		{"no questions", `{"questions":[]}`, "1 to 5 questions"},
		{"too many questions", q(6), "1 to 5 questions"},
		{"one question", q(1), ""},
		{"five questions", q(5), ""},
		{"one option", `{"questions":[{"question":"q","options":[{"label":"a","description":""}]}]}`, "2 to 4 options"},
		{"missing question text", `{"questions":[{"options":[{"label":"a","description":""},{"label":"b","description":""}]}]}`, "no \"question\" text"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, msg := parseAskArgs(call(toolAskUser, tc.args))
			if tc.wantErr == "" {
				if msg != "" {
					t.Fatalf("parse error = %q, want none", msg)
				}
				return
			}
			if !strings.Contains(msg, tc.wantErr) {
				t.Errorf("parse error = %q, want it to contain %q", msg, tc.wantErr)
			}
		})
	}
}

// Consecutive questions in one call are separated by a blank line on the
// screen. Each Ask prints its ‹question› block and options, and runAskUser
// closes it with a narration line; without the separator the next question's
// block runs straight into that line. One blank for two questions, none before
// the first, and blankGuard collapses a double if something already left one.
func TestAskUserSeparatesQuestions(t *testing.T) {
	c := testCoder(t)
	out := &captureOut{}
	c.Out = out
	asker := &stubAsker{answer: "1"}
	c.Asker = asker

	call := llm.ToolCall{
		ID:   "call_1",
		Name: toolAskUser,
		Arguments: `{"questions":[` +
			`{"question":"First?","options":[{"label":"a"},{"label":"b"}]},` +
			`{"question":"Second?","options":[{"label":"c"},{"label":"d"}]}` +
			`]}`,
	}
	reflected := false
	result := c.runAskUser(call, &reflected)
	if reflected {
		t.Fatal("a valid two-question call reflected")
	}
	if len(asker.asked) != 2 || asker.asked[0] != "First?" || asker.asked[1] != "Second?" {
		t.Fatalf("asked = %v, want both questions in order", asker.asked)
	}
	if !strings.Contains(result, `"First?" → "a"`) || !strings.Contains(result, `"Second?" → "c"`) {
		t.Errorf("result = %q, want both answers", result)
	}

	// The narration for each question, with exactly one empty line between
	// them and none before the first.
	first, second := -1, -1
	for i, line := range out.lines {
		if strings.Contains(line, `User answered "a" to "First?"`) {
			first = i
		}
		if strings.Contains(line, `User answered "c" to "Second?"`) {
			second = i
		}
	}
	if first < 0 || second < 0 {
		t.Fatalf("missing a narration line: %v", out.lines)
	}
	if second-first != 2 || out.lines[first+1] != "" {
		t.Errorf("between the narrations: %q, want exactly one blank line", out.lines[first:second])
	}
	for i, line := range out.lines[:first] {
		if line == "" {
			t.Errorf("a blank line before the first question at index %d: %v", i, out.lines[:first])
		}
	}
}

// TestAskUserReplay drives a full ask_user_question turn through the fixture
// harness: the scripted "ask" row answers the question by index, the result
// text carries question and label, the narration line prints, and the turn is
// a plain work step — no reflection was spent.
func TestAskUserReplay(t *testing.T) {
	sc := inlineScenario(t, `
{"kind":"meta","v":1,"scenario":"ask-user","source":"authored"}
{"kind":"chat","editable":[]}
{"kind":"user","text":"add a timestamp to the log line"}
{"kind":"ask","question":"Which format?","answer":"1"}
`+askStreamTurn+`
{"kind":"expect_outcome","outcome":"Success","reflections":0}
`+closingTurn)
	out := &captureOut{}
	env := setupScenario(t, sc, func(c *Coder) {
		c.Out = out
	})
	env.run(t)

	result := lastToolResult(t, env.coder)
	if !strings.Contains(result.Text(), "The user answered:") ||
		!strings.Contains(result.Text(), `"Which format?" → "RFC 3339"`) {
		t.Errorf("result = %q, want the question and the chosen label", result.Text())
	}
	// One narration line: the interactive Asker already printed the question
	// and the option list above the answer prompt, so the screen and the
	// transcript record get the answer — with the question attached, so the
	// line is self-describing — rather than a replay of the question block.
	joined := strings.Join(out.lines, "\n")
	if !strings.Contains(joined, `User answered "RFC 3339"`) {
		t.Errorf("missing the answer narration line:\n%s", joined)
	}
	if strings.Contains(joined, "‹question›") || strings.Contains(joined, "‹options›") {
		t.Errorf("the narration replays the question block it follows:\n%s", joined)
	}
	// An ask is an ordinary work step, so it must have spent the step budget.
	if env.coder.numSteps != 1 {
		t.Errorf("steps = %d, want 1", env.coder.numSteps)
	}
}

// TestAskUserFreeTextAnswer pins the escape hatch end to end: a scripted
// answer that is not an index is the whole raw string, exactly as if the user
// had typed it.
func TestAskUserFreeTextAnswer(t *testing.T) {
	sc := inlineScenario(t, `
{"kind":"meta","v":1,"scenario":"ask-user-free-text","source":"authored"}
{"kind":"chat","editable":[]}
{"kind":"user","text":"add a timestamp to the log line"}
{"kind":"ask","question":"Which format?","answer":"rfc3339, but with milliseconds"}
`+askStreamTurn+`
{"kind":"expect_outcome","outcome":"Success","reflections":0}
`+closingTurn)
	env := setupScenario(t, sc, nil)
	env.run(t)

	if result := lastToolResult(t, env.coder).Text(); !strings.Contains(result, `"rfc3339, but with milliseconds"`) {
		t.Errorf("result = %q, want the raw free-text answer", result)
	}
}

// TestAskUserNoTerminal is script mode: a nil Asker must not hang and must
// not silently pick option 1 — the model is told to proceed on its best
// judgment, and that answer is not the model's fault, so no reflection is
// spent.
func TestAskUserNoTerminal(t *testing.T) {
	sc := inlineScenario(t, `
{"kind":"meta","v":1,"scenario":"ask-user-no-terminal","source":"authored"}
{"kind":"chat","editable":[]}
{"kind":"user","text":"add a timestamp"}
`+askStreamTurn+`
{"kind":"expect_outcome","outcome":"Success","reflections":0}
`+closingTurn)
	env := setupScenario(t, sc, func(c *Coder) {
		c.Asker = nil
	})
	env.run(t)

	result := lastToolResult(t, env.coder).Text()
	if !strings.Contains(result, "unavailable without an interactive terminal") {
		t.Errorf("result = %q, want the no-terminal message", result)
	}
	if strings.Contains(result, "RFC 3339") {
		t.Errorf("result = %q: a nil Asker must never auto-select an option", result)
	}
	if env.coder.numReflections != 0 {
		t.Errorf("reflections = %d, want 0 (not the model's fault)", env.coder.numReflections)
	}
}

// TestAskUserValidationReflects pins that a malformed call reflects like any
// other bad tool argument: the failure is the call's tool result and the turn
// re-sends on it.
func TestAskUserValidationReflects(t *testing.T) {
	sc := inlineScenario(t, `
{"kind":"meta","v":1,"scenario":"ask-user-bad-args","source":"authored"}
{"kind":"chat","editable":[]}
{"kind":"user","text":"ask me something"}
{"kind":"stream","events":[{"kind":"ToolCall","tool_index":0,"tool_id":"call_1","tool_name":"ask_user_question","tool_args":"{\"questions\":[]}"},{"kind":"Finish","finish_reason":"tool_calls"}]}
{"kind":"stream","events":[{"kind":"ToolCall","tool_index":0,"tool_id":"call_2","tool_name":"ask_user_question","tool_args":"`+askToolArgsJSONL+`"},{"kind":"Finish","finish_reason":"tool_calls"}]}
{"kind":"ask","question":"Which format?","answer":"2"}
{"kind":"expect_outcome","outcome":"Success","reflections":1}
`+closingTurn)
	env := setupScenario(t, sc, nil)
	env.run(t)

	hist := history(env.coder)
	// user, assistant(call_1), tool(error), assistant(call_2), tool(answer),
	// assistant(closing).
	if len(hist) != 6 {
		t.Fatalf("history = %s", dumpHistory(hist))
	}
	if !strings.Contains(hist[2].Text(), "1 to 5 questions") {
		t.Errorf("first tool result = %q, want the validation failure", hist[2].Text())
	}
	if !strings.Contains(hist[4].Text(), `"Unix epoch"`) {
		t.Errorf("second tool result = %q, want the answered label", hist[4].Text())
	}
}

// TestBashConfirmationCarriesThePurpose is the point of requiring one: the
// model's claim reaches the confirmation, separately from the command, so a
// renderer can draw them differently.
func TestBashConfirmationCarriesThePurpose(t *testing.T) {
	for _, tc := range []struct {
		name, args, wantPurpose string
	}{
		{"stated", `{"command":"go test ./...","purpose":"re-run the suite after the parser fix"}`,
			"re-run the suite after the parser fix"},
		// Required in the schema, but a model that omits it is not sent back for
		// one: the absence is shown to the user instead.
		{"omitted", `{"command":"go test ./..."}`, ""},
		{"blank", `{"command":"go test ./...","purpose":"   "}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rc := &recordingConfirmer{answer: false}
			c := &Coder{Out: &captureOut{}, Confirm: rc, SuggestShellCommands: true}
			cmd, msg := parseCommandArgs(call("bash", tc.args))
			if msg != "" {
				t.Fatalf("parse: %s", msg)
			}
			c.runShellTool(context.Background(), cmd)

			if len(rc.got) != 1 {
				t.Fatalf("confirmed %d times, want 1", len(rc.got))
			}
			req := rc.got[0]
			if req.Command != "go test ./..." {
				t.Errorf("Command = %q, want the command", req.Command)
			}
			if req.Purpose != tc.wantPurpose {
				t.Errorf("Purpose = %q, want %q", req.Purpose, tc.wantPurpose)
			}
		})
	}
}

// TestToolEditReflects is the reflection-as-tool-error path: a first call
// whose search doesn't match produces a tool-error result and the turn
// re-sends on that result — no synthetic user turn — and the second, correct
// call succeeds.
func TestToolEditReflects(t *testing.T) {
	sc := inlineScenario(t, `
{"kind":"meta","v":1,"scenario":"tool-reflect","source":"authored"}
{"kind":"fs","path":"a.txt","content":"hello\nworld\n"}
{"kind":"chat","editable":["a.txt"]}
{"kind":"user","text":"change world to mars"}
{"kind":"stream","events":[{"kind":"ToolCall","tool_index":0,"tool_id":"call_1","tool_name":"edit","tool_args":"{\"path\":\"a.txt\",\"old_string\":\"planet\\n\",\"new_string\":\"mars\\n\"}"},{"kind":"Finish","finish_reason":"tool_calls"}]}
{"kind":"stream","events":[{"kind":"ToolCall","tool_index":0,"tool_id":"call_2","tool_name":"edit","tool_args":"{\"path\":\"a.txt\",\"old_string\":\"world\\n\",\"new_string\":\"mars\\n\"}"},{"kind":"Finish","finish_reason":"tool_calls"}]}
{"kind":"expect_fs","path":"a.txt","content":"hello\nmars\n"}
{"kind":"expect_outcome","outcome":"Success","reflections":1}
`+closingTurn)
	env := setupScenario(t, sc, nil)
	env.run(t)

	// The reflection must NOT inject a synthetic user turn: the only user
	// message is the original request. The sequence is
	// user, assistant(call_1), tool(error), assistant(call_2), tool(ok),
	// assistant(closing).
	history := env.coder.doneMessages
	roles := make([]string, len(history))
	users := 0
	for i, m := range history {
		roles[i] = m.Role
		if m.Role == llm.RoleUser {
			users++
		}
	}
	if users != 1 {
		t.Errorf("user messages = %d, want 1 (no synthetic reflection turn); roles=%v", users, roles)
	}
	want := []string{"user", "assistant", "tool", "assistant", "tool", "assistant"}
	if strings.Join(roles, ",") != strings.Join(want, ",") {
		t.Fatalf("history roles = %v, want %v", roles, want)
	}
	// The first tool result must carry the search-failure error, not a success
	// message.
	if !strings.Contains(history[2].Text(), "was not found") {
		t.Errorf("first tool result = %q, want a search-failure message", history[2].Text())
	}
}

// TestToolLoopSpansFiles is the regression case the closed loop exists for: a
// change that touches code and its separately-stored test. Before the loop
// closed, the turn ended the moment the model emitted its first batch of calls,
// so the model never saw the test output and never got to the second file —
// which is why the failure only showed when a change spanned two files.
func TestToolLoopSpansFiles(t *testing.T) {
	sc := inlineScenario(t, `
{"kind":"meta","v":1,"scenario":"tool-loop-two-files","source":"authored"}
{"kind":"fs","path":"app.go","content":"package app\n\nfunc Greet() string { return \"hello\" }\n"}
{"kind":"fs","path":"app_test.go","content":"package app\n\nfunc TestGreet(t *testing.T) { _ = \"hello\" }\n"}
{"kind":"chat","editable":["app.go","app_test.go"]}
{"kind":"user","text":"change the greeting to hey"}
{"kind":"confirm","prompt":"Run shell command?","answer":"yes"}
{"kind":"command","block":"go test ./...","exit":1,"output":"FAIL: want hello, got hey\n"}
{"kind":"stream","events":[{"kind":"ToolCall","tool_index":0,"tool_id":"call_1","tool_name":"edit","tool_args":"{\"path\":\"app.go\",\"old_string\":\"func Greet() string { return \\\"hello\\\" }\\n\",\"new_string\":\"func Greet() string { return \\\"hey\\\" }\\n\"}"},{"kind":"Finish","finish_reason":"tool_calls"}]}
{"kind":"stream","events":[{"kind":"ToolCall","tool_index":0,"tool_id":"call_2","tool_name":"bash","tool_args":"{\"command\":\"go test ./...\",\"purpose\":\"check the change\"}"},{"kind":"Finish","finish_reason":"tool_calls"}]}
{"kind":"stream","events":[{"kind":"ToolCall","tool_index":0,"tool_id":"call_3","tool_name":"edit","tool_args":"{\"path\":\"app_test.go\",\"old_string\":\"func TestGreet(t *testing.T) { _ = \\\"hello\\\" }\\n\",\"new_string\":\"func TestGreet(t *testing.T) { _ = \\\"hey\\\" }\\n\"}"},{"kind":"Finish","finish_reason":"tool_calls"}]}
{"kind":"expect_fs","path":"app.go","content":"package app\n\nfunc Greet() string { return \"hey\" }\n"}
{"kind":"expect_fs","path":"app_test.go","content":"package app\n\nfunc TestGreet(t *testing.T) { _ = \"hey\" }\n"}
{"kind":"expect_outcome","outcome":"Success","reflections":0}
`+closingTurn)
	env := setupScenario(t, sc, nil)
	env.run(t)

	// Three tool rounds, then the closing answer. The rounds are work steps,
	// not error reflections — nothing went wrong.
	if env.coder.numSteps != 3 {
		t.Errorf("steps = %d, want 3", env.coder.numSteps)
	}
	if env.coder.numReflections != 0 {
		t.Errorf("reflections = %d, want 0 (no mistakes were made)", env.coder.numReflections)
	}
	if env.stub.Remaining() != 0 {
		t.Errorf("%d scripted turns unconsumed: the loop stopped early", env.stub.Remaining())
	}

	// The failing test output must have reached the model as a tool result —
	// that is the observation the whole loop exists to deliver.
	var sawOutput bool
	for _, m := range append(append([]llm.Message(nil), env.coder.doneMessages...), env.coder.curMessages...) {
		if m.Role == llm.RoleTool && strings.Contains(m.Text(), "want hello, got hey") {
			sawOutput = true
		}
	}
	if !sawOutput {
		t.Error("the command output never reached the model as a tool result")
	}
}

// TestToolLoopBudgetStops confirms the step budget is a checkpoint the user
// clears: at MaxSteps the turn reports what it has done and stops when the
// user declines, leaving the work so far applied.
func TestToolLoopBudgetStops(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"kind":"meta","v":1,"scenario":"tool-loop-budget","source":"authored"}
{"kind":"fs","path":"a.txt","content":"start\n"}
{"kind":"chat","editable":["a.txt"]}
{"kind":"user","text":"keep rewriting a.txt"}
{"kind":"confirm","prompt":"Keep going?","answer":"no"}
`)
	// One more stream than the budget would let run, so an off-by-one that
	// overshot the checkpoint would consume it and fail the Remaining check.
	for i := range 25 + 1 {
		fmt.Fprintf(&b, `{"kind":"stream","events":[{"kind":"ToolCall","tool_index":0,"tool_id":"call_%d","tool_name":"write","tool_args":"{\"path\":\"a.txt\",\"content\":\"pass %d\\n\"}"},{"kind":"Finish","finish_reason":"tool_calls"}]}`+"\n", i, i)
	}
	sc := inlineScenario(t, b.String())

	out := &captureOut{}
	env := setupScenario(t, sc, func(c *Coder) {
		c.Out = out
	})
	env.coder.Run(t.Context(), sc.User)

	if env.coder.numSteps != env.coder.MaxSteps {
		t.Errorf("steps = %d, want %d", env.coder.numSteps, env.coder.MaxSteps)
	}
	if env.stub.Remaining() != 1 {
		t.Errorf("remaining turns = %d, want 1 (the loop must stop at the budget)", env.stub.Remaining())
	}
	joined := strings.Join(out.lines, "\n")
	if !strings.Contains(joined, "has run 25 steps and edited 1 file") {
		t.Errorf("missing the budget summary:\n%s", joined)
	}
	// Declining stops the turn but keeps the work: the last applied edit stands.
	data, err := os.ReadFile(filepath.Join(env.dir, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(data); got != fmt.Sprintf("pass %d\n", env.coder.MaxSteps-1) {
		t.Errorf("a.txt = %q, want the last applied edit to stand", got)
	}
}

// echoRunner returns fixed output for any command.
type echoRunner struct {
	exit   int
	output string
}

func (r echoRunner) Run(context.Context, string, string) (int, string, error) {
	return r.exit, r.output, nil
}

// TestRunAndShowDisplaysOutput confirms a run command's captured output is
// echoed to the user (bug #3), not only returned to the model as the result.
func TestRunAndShowDisplaysOutput(t *testing.T) {
	out := &captureOut{}
	c := &Coder{Out: out, Runner: echoRunner{exit: 0, output: "hello\nworld\n"}}
	exit, output := c.runAndShow(context.Background(), "echo stuff", 0)

	if exit != 0 || output != "hello\nworld\n" {
		t.Fatalf("runAndShow = (%d, %q), want (0, %q)", exit, output, "hello\nworld\n")
	}
	joined := strings.Join(out.lines, "\n")
	if !strings.Contains(joined, "$ echo stuff") {
		t.Errorf("missing the command line:\n%s", joined)
	}
	if !strings.Contains(joined, "hello\nworld") {
		t.Errorf("command output not shown to the user:\n%s", joined)
	}
}

// An old_string that appears more than once fails rather than editing the
// first of them.
//
// DoReplace takes the first occurrence and returns success, so this used to
// report "Applied the edit to x" after changing whichever span came first —
// the model reasoning from a false success, which is the exact criticism
// edit-tool-bench levels at fuzzy editing. Exact matching does not prevent it;
// exact is not unique. Found by building a fixture meant to produce an
// ambiguity failure and watching it succeed.
func TestAmbiguousEditFailsRatherThanTakingTheFirstSite(t *testing.T) {
	for _, tc := range []struct{ name, body, search string }{
		{"same text on two lines", "twice\nand twice\n", "twice"},
		{"two identical lines", "dup\ndup\n", "dup"},
		{"two identical blocks", "a\nb\nx\na\nb\n", "a\nb"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte(tc.body), 0o644); err != nil {
				t.Fatal(err)
			}
			c := toolCoder(t, dir)
			results := toolResults{}
			var failed bool
			c.applyToolEdits([]plannedEdit{{
				callID: "1", path: "f.txt", search: tc.search, replace: "REPLACED",
			}}, results, &failed)

			if !failed {
				t.Error("an ambiguous edit was not reported as a match failure")
			}
			if !strings.Contains(results["1"].Text, "ambiguous") {
				t.Errorf("result does not say why: %q", results["1"].Text)
			}
			after, err := os.ReadFile(filepath.Join(dir, "f.txt"))
			if err != nil {
				t.Fatal(err)
			}
			if string(after) != tc.body {
				t.Errorf("the file was changed anyway:\n%q", after)
			}
		})
	}
}

// The counter-half: a search that is genuinely unique still applies, including
// one whose text appears once as a whole block but whose first line repeats.
func TestUniqueEditStillApplies(t *testing.T) {
	dir := t.TempDir()
	body := "a\nb\nx\na\nc\n"
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	c := toolCoder(t, dir)
	results := toolResults{}
	var failed bool
	c.applyToolEdits([]plannedEdit{{callID: "1", path: "f.txt", search: "a\nb", replace: "Q"}}, results, &failed)

	if failed {
		t.Errorf("a unique edit was refused: %q", results["1"].Text)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "f.txt"))
	if string(after) != "Q\nx\na\nc\n" {
		t.Errorf("got %q", after)
	}
}

// TestShellCommitGetsTrailer is the retro-attribution hook: a model that
// commits with plain git through bash — bypassing the commit tool — leaves
// commits git records with no trailer, and doc/README.md's rule is to read
// the trailer for attribution. The hook is on HEAD moving, not on parsing the
// command, and it must cover a command that makes several commits at once.
func TestShellCommitGetsTrailer(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "user.email", "t@example.com"},
		{"config", "user.name", "T"},
		{"config", "commit.gpgsign", "false"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("git unavailable: %v %s", err, out)
		}
	}
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	if err := os.WriteFile(filepath.Join(root, "base.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-q", "-m", "base")

	repo, err := gitrepo.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	repo.CommitTrailer = gitrepo.Trailer("test-model")

	c := toolCoder(t, root)
	c.Repo = repo
	c.SuggestShellCommands = true
	c.Confirm = &yesConfirmer{}

	// Two commits in one shell call: the multi-commit case the hook has to
	// survive. The command string is what a model would type, quoting and
	// && included, which is exactly the parsing the hook avoids.
	cmd, msg := parseCommandArgs(call("bash", `{"command":"echo one > f.txt && git add . && git commit -q -m first && echo more >> f.txt && git add . && git commit -q -m second && echo hi"}`))
	if msg != "" {
		t.Fatalf("parse: %s", msg)
	}
	c.runShellTool(context.Background(), cmd)

	log := strings.TrimSpace(runGit("log", "--format=%s %(trailers:key=Assisted-by,valueonly)"))
	if !strings.Contains(log, "second test-model via Strument") || !strings.Contains(log, "first test-model via Strument") {
		t.Errorf("log = %q, want both commits attributed", log)
	}
	if strings.Contains(log, "base test-model") {
		t.Errorf("log = %q, want the base commit untouched", log)
	}
	// The rewritten commits join the open snapshot, oldest first: /undo takes
	// them back with the turn, and a commit the model made through bash is
	// as undoable as one it made through the tool.
	if c.turnSnap == nil || len(c.turnSnap.commits) != 2 || c.turnSnap.commits[1] != c.lastCommitHash {
		t.Errorf("snapshot commits = %v, last = %q; want both, newest last", c.turnSnap, c.lastCommitHash)
	}
	if c.lastCommitHash == "" {
		t.Error("lastCommitHash not set")
	}
}

// The parse layer follows language_parser through ApplyConfig, the path both
// startup and /reload take, and not the model: switching models leaves it as
// it is. It was model()'s repo_map, followed from SetModel.
func TestParserFollowsConfigNotModel(t *testing.T) {
	offersSymbol := func(c *Coder) bool {
		return slices.ContainsFunc(c.toolDefs(), func(d llm.ToolDef) bool { return d.Name == toolSymbol })
	}
	c := New(t.TempDir(), &config.Model{})
	ApplyConfig(c, &config.Config{})
	if c.RepoMap == nil || !offersSymbol(c) {
		t.Fatal("the parser is on by default and must bring the symbol tool")
	}
	layer := c.RepoMap

	c.SetModel(&config.Model{})
	if c.RepoMap != layer {
		t.Error("a model switch rebuilt or dropped the parse layer")
	}

	ApplyConfig(c, &config.Config{NoLanguageParser: true})
	if c.RepoMap != nil || offersSymbol(c) {
		t.Error("language_parser = False kept the parse layer")
	}
	ApplyConfig(c, &config.Config{})
	if c.RepoMap == nil || !offersSymbol(c) {
		t.Error("turning language_parser back on did not rebuild the layer")
	}
	again := c.RepoMap
	ApplyConfig(c, &config.Config{})
	if c.RepoMap != again {
		t.Error("a reload that left the setting on rebuilt the layer, dropping its tag cache")
	}
}

// A renewed budget must not reset what the turn reports. confirmMoreSteps
// zeroes the budget's counter, and the turn record, the usage line and the
// summary all read that counter — so a turn that ran two budgets reported the
// steps since the last renewal. In unattended runs, where --yes steps renews
// silently, that was every long turn: the FrontierHarness trials recorded 2
// steps for a turn of some 35.
func TestRenewedBudgetKeepsTheTurnsStepCount(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"kind":"meta","v":1,"scenario":"tool-loop-budget-renewed","source":"authored"}
{"kind":"fs","path":"a.txt","content":"start\n"}
{"kind":"chat","editable":["a.txt"]}
{"kind":"user","text":"keep rewriting a.txt"}
{"kind":"confirm","prompt":"Keep going?","answer":"yes"}
{"kind":"confirm","prompt":"Keep going?","answer":"no"}
`)
	for i := range 2*25 + 1 {
		fmt.Fprintf(&b, `{"kind":"stream","events":[{"kind":"ToolCall","tool_index":0,"tool_id":"call_%d","tool_name":"write","tool_args":"{\"path\":\"a.txt\",\"content\":\"pass %d\\n\"}"},{"kind":"Finish","finish_reason":"tool_calls"}]}`+"\n", i, i)
	}
	sc := inlineScenario(t, b.String())

	out := &captureOut{}
	rec := &capture{}
	env := setupScenario(t, sc, func(c *Coder) {
		c.Out = out
		c.Recorder = rec
	})
	env.coder.Run(t.Context(), sc.User)

	joined := strings.Join(out.lines, "\n")
	if !strings.Contains(joined, "has run 50 steps") {
		t.Errorf("the second budget prompt did not count the whole turn:\n%s", joined)
	}
	var steps int
	for _, r := range rec.recs {
		if r.Type == record.KindTurn {
			steps = r.Steps
		}
	}
	if steps != 2*env.coder.MaxSteps {
		t.Errorf("the turn record says %d steps, want %d", steps, 2*env.coder.MaxSteps)
	}
}

// An edit's text goes into the file as the model sent it. aider's
// normalization for SEARCH/REPLACE blocks parsed out of prose stripped a fence
// around the whole text, and an edit appending a fenced block to a Markdown
// file wrote the block's one line, dropped both fences, and reported success.
func TestAnAppendedFencedBlockKeepsItsFences(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "log.md"), []byte("intro\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := toolCoder(t, dir)
	block := "```sh\nmake\n```\n"
	c.Client = &fixture.StreamStub{Turns: []fixture.Turn{
		{Events: []fixture.Event{{Kind: "ToolCall", ToolIndex: 0, ToolID: "e1", ToolName: toolEdit,
			ToolArgs: `{"path":"log.md","old_string":"","new_string":` + jsonString(block) + `}`}}},
		answer("Done."),
	}}
	c.Run(context.Background(), "append the build command")
	got, err := os.ReadFile(filepath.Join(dir, "log.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "intro\n"+block {
		t.Errorf("log.md is %q, want the block appended whole", got)
	}
}

// Two exit statuses are explained where they are reported: a signal death,
// which 137 alone does not say, and a search that found nothing, which is
// not a failure. Each is checked against what the shell really returns.
func TestShellExitNotes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh, grep and POSIX signals")
	}
	c, _ := observeEnv(t, map[string]string{"a.txt": "x\n"})
	c.SuggestShellCommands = true
	c.Confirm = yesConfirmer{}
	for _, tc := range []struct{ command, want string }{
		{"sh -c 'kill -9 $$'", "Exit status: 137 (128 + 9, which is how a shell reports a process killed by signal 9, SIGKILL: kill -9, or the kernel's out-of-memory killer)"},
		{"sh -c 'kill -15 $$'", "Exit status: 143 (128 + 15, which is how a shell reports a process killed by signal 15, SIGTERM)"},
		{"grep nomatch a.txt", "Exit status: 1 (no matches; not an error)"},
		{"cat a.txt | grep nomatch", "Exit status: 1 (no matches; not an error)"},
		{"grep -q x a.txt; grep nomatch a.txt", "Exit status: 1 (no matches; not an error)"},
		// Not a search, or a search that printed something: the status stands.
		{"false", "Exit status: 1\n"},
		{"grep nomatch a.txt; echo said", "Exit status: 0\n"},
		{"grep nomatch a.txt | cat", "Exit status: 0\n"},
		{"grep -c nomatch a.txt", "Exit status: 1\n"},
	} {
		out, _ := c.runShell(context.Background(), toolCommand{command: tc.command, purpose: "probe"})
		if !strings.Contains(out, tc.want) {
			t.Errorf("%s:\n%s\nwant %q", tc.command, out, tc.want)
		}
	}
}
