package config

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// everySetting sets every key a project config can set, so the assertions below
// can compare against the classification table whole rather than against a list
// that would go stale. A key added to projectKeys and not to this file fails the
// first test with the name of what is missing.
//
// {{writable}} is filled in by inspect() with a real temporary directory,
// because `sandbox_write` is validated and a literal cannot satisfy it
// everywhere: "/tmp" is not absolute on Windows, which is where this first
// failed. It is substituted forward-slashed for a second reason that bites
// before the first — a raw Windows path is `C:\Users\RUNNER~1\…`, and `\U` is
// a Starlark escape, so the fixture would fail to parse before the
// absolute-path check ever saw it. Windows accepts `C:/Users/…` as absolute.
const everySetting = `
router = provider("openrouter", api_key = env("OR_KEY"))
corp = provider("openai", base_url = "https://llm.corp.internal:8443/v1", api_key = env("CORP_TOKEN"))

models = {
    "fast": model(router, "xiaomi/mimo-v2.5"),
    "big": model(corp, "corp/big"),
}
default = "fast"

proxy = "socks5://" + env("PROXY_HOST") + ":1080"
scraper = ["curl", "-sS", "--output-dir", env("SHARE_DIR")]
check = {"test": ["task", "test"]}
check_auto = ["test"]
reasoning_display = "off"
max_steps = 40
max_undo_turns = 5
max_error_reflections = 2
webfetch_allow = ["docs.example.com"]
websearch = search("searxng", url = "http://localhost:8888")
loop_detection = False
language_parser = False
shell = True
observation_via_run_code = True
sandbox = ""
sandbox_write = ["{{writable}}"]
shell_timeout = 30
retry_timeout = 600
git_sign = "ABCD1234"
commits = False
secret_files_add = ["*.pem"]
secret_files_exempt = [".env.test"]
env_allow = ["PATH", "HOME"]
auto_approve = ["websearch"]
approve_model = decision_model("systemone", "laya", url = "http://localhost:11435/v1/systemone")
env_set = {"TZ": "UTC", "CORP_TOKEN": env("CORP_TOKEN")}
system_prompt = "Be terse."
consult_models = {"big": "second opinions on design"}
`

func inspect(t *testing.T, body string, env map[string]string) *ProjectInspection {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, ProjectConfigName, strings.ReplaceAll(body, "{{writable}}", filepath.ToSlash(t.TempDir())))
	for k, v := range env {
		t.Setenv(k, v)
	}
	insp, err := InspectProjectConfig(dir)
	if err != nil {
		t.Fatalf("inspecting the config: %v", err)
	}
	if insp == nil {
		t.Fatal("no inspection for a project that has a config")
	}
	return insp
}

func keys(caps []Capability) []string {
	out := make([]string, 0, len(caps))
	for _, c := range caps {
		out = append(out, c.Key)
	}
	return out
}

// A config that sets everything must report everything, split the way the
// table says. Compared against projectKeys rather than against a written list:
// the point of the split is that it is exhaustive, and a test with its own copy
// of the answer could not tell.
func TestInspectReportsEveryClassifiedKey(t *testing.T) {
	insp := inspect(t, everySetting, map[string]string{
		"OR_KEY": "sk-test-key", "CORP_TOKEN": "corp-token-value",
		"SHARE_DIR": "/home/someone/private", "PROXY_HOST": "proxy.secret.internal",
	})

	var wantCaps, wantPrefs []string
	for _, f := range projectKeyOrder {
		k := projectKeys[f]
		if k.detail == nil {
			wantPrefs = append(wantPrefs, k.name)
		} else {
			wantCaps = append(wantCaps, k.name)
		}
	}
	gotCaps := keys(insp.Capabilities)
	if !slices.Equal(gotCaps, wantCaps) {
		t.Errorf("capabilities:\n got %v\nwant %v\n"+
			"A key in projectKeys that everySetting does not set looks exactly like a key "+
			"the inspection missed. Set it there.", gotCaps, wantCaps)
	}
	if !slices.Equal(insp.Preferences, wantPrefs) {
		t.Errorf("preferences:\n got %v\nwant %v", insp.Preferences, wantPrefs)
	}
	for _, c := range insp.Capabilities {
		if strings.TrimSpace(c.Detail) == "" {
			t.Errorf("%s is announced with no detail; naming the key without the specifics "+
				"is the silence this command replaced", c.Key)
		}
	}
}

// The counter-arm: a config of nothing but preferences announces nothing. Without
// it the test above would pass just as well on an inspection that called every
// key a capability.
func TestInspectAnnouncesNothingForPreferencesAlone(t *testing.T) {
	insp := inspect(t, "max_steps = 40\nmax_undo_turns = 5\n", nil)
	if len(insp.Capabilities) != 0 {
		t.Errorf("a config setting only preferences announced %v", keys(insp.Capabilities))
	}
	if !slices.Equal(insp.Preferences, []string{"max_steps", "max_undo_turns"}) {
		t.Errorf("preferences = %v", insp.Preferences)
	}
	if insp.Empty() {
		t.Error("Empty() is true for a config that sets two things")
	}
}

func TestInspectEmptyConfig(t *testing.T) {
	insp := inspect(t, "# nothing\n", nil)
	if !insp.Empty() {
		t.Errorf("a config that sets nothing is not Empty(): %+v", insp)
	}
}

func TestInspectNoConfigIsNotAnError(t *testing.T) {
	insp, err := InspectProjectConfig(t.TempDir())
	if err != nil || insp != nil {
		t.Errorf("a project with no config: insp=%+v err=%v; want nil, nil", insp, err)
	}
}

// Nothing the summary prints may contain a value that came out of the
// environment. env() resolves when the file runs, so a proxy, a path, or a base
// URL can carry a secret the file does not literally hold — which is the
// concern that ruled out storing config content in the trust store in the first
// place, and it would be ironic to reintroduce it on the way to the screen.
func TestInspectHidesEnvironmentValues(t *testing.T) {
	secrets := map[string]string{
		"OR_KEY":     "sk-or-v1-sentinel-key",
		"CORP_TOKEN": "sentinel-corp-token",
		"SHARE_DIR":  "/home/sentinel-user/private",
		"PROXY_HOST": "sentinel.proxy.internal",
	}
	insp := inspect(t, everySetting, secrets)

	var all strings.Builder
	for _, c := range insp.Capabilities {
		all.WriteString(c.Key + " " + c.Detail + "\n")
	}
	rendered := all.String()
	for name, value := range secrets {
		if strings.Contains(rendered, value) {
			t.Errorf("the value of %s reached the summary:\n%s", name, rendered)
		}
	}

	// The counter-arm. "The secret is absent" is also true of an inspection that
	// rendered nothing at all, so the fields that carried one have to be shown
	// to be present, with the variable named in place of its value.
	for _, want := range []string{
		"--output-dir ${SHARE_DIR}", // scraper
		"socks5://${PROXY_HOST}",    // proxy
		"llm.corp.internal:8443",    // models: a base URL that is not a secret stays
		"CORP_TOKEN",                // env_set names the variable...
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("the summary does not contain %q, so the redaction check above "+
				"may have passed by rendering nothing:\n%s", want, rendered)
		}
	}
	// ...and never its value, which is the one place redaction cannot help: a
	// literal token in env_set never went through env() at all.
	if strings.Contains(rendered, "env_set") && strings.Contains(rendered, "UTC") {
		t.Errorf("env_set printed a value, not just names:\n%s", rendered)
	}
}

// A variable with a default is not missing, and the summary must show what the
// session will actually use.
//
// The bug: leniency was expressed as a lookup claiming every variable was set
// to "", so env() never reached its default. `strument config models` named a
// variable nobody had to set, and — the half that mattered — `strument trust`
// reported "no proxy: requests go direct" for a config that sets a proxy. A
// security summary that under-reports what a file does is the one kind of
// wrong it must not be.
func TestInspectUsesDefaultsForUnsetVariables(t *testing.T) {
	insp := inspect(t, `proxy = env("NOT_SET_ANYWHERE_XYZ", default = "socks5://from-the-default:1080")`+"\n", nil)
	if len(insp.MissingEnv) != 0 {
		t.Errorf("a variable with a default was reported as missing: %v", insp.MissingEnv)
	}
	if len(insp.Capabilities) != 1 {
		t.Fatalf("capabilities = %v", keys(insp.Capabilities))
	}
	if !strings.Contains(insp.Capabilities[0].Detail, "socks5://from-the-default:1080") {
		t.Errorf("the summary does not show the default the session would use: %q",
			insp.Capabilities[0].Detail)
	}

	// An empty default is still a default: it is the spelling doc/config.md
	// recommends for "optional", and it is what was in the report that found
	// this.
	insp = inspect(t, `proxy = env("NOT_SET_ANYWHERE_XYZ", default = "")`+"\n", nil)
	if len(insp.MissingEnv) != 0 {
		t.Errorf(`env(..., default = "") was reported as missing: %v`, insp.MissingEnv)
	}

	// And a variable that *is* set beats its default, or the fix would have
	// replaced one wrong answer with another.
	insp = inspect(t, `proxy = env("SET_FOR_THIS_TEST_XYZ", default = "socks5://unused:1")`+"\n",
		map[string]string{"SET_FOR_THIS_TEST_XYZ": "socks5://from-the-environment:2"})
	if len(insp.Capabilities) != 1 || strings.Contains(insp.Capabilities[0].Detail, "unused") {
		t.Errorf("the default won over a variable that is set: %v", insp.Capabilities)
	}
}

// A config written for someone else's machine is still summarisable, and the
// names of what could not be read are part of the summary: a reader who cannot
// see a value should at least know which one they are not seeing.
func TestInspectReportsMissingEnv(t *testing.T) {
	insp := inspect(t, "proxy = env(\"NOT_SET_ANYWHERE_XYZ\")\n", nil)
	if !slices.Contains(insp.MissingEnv, "NOT_SET_ANYWHERE_XYZ") {
		t.Errorf("MissingEnv = %v", insp.MissingEnv)
	}
	if len(insp.Capabilities) != 1 || insp.Capabilities[0].Key != "proxy" {
		t.Errorf("a missing variable stopped the inspection: %v", keys(insp.Capabilities))
	}
}

// A config that does not execute is an error, not an empty summary. The whole
// value of the step is that the user sees what the file grants, and a file
// nobody could parse grants nothing anyone can describe — so `strument trust`
// has something to refuse on rather than a blank listing to show.
func TestInspectFailsOnAConfigThatWillNotLoad(t *testing.T) {
	dir := t.TempDir()
	path := write(t, dir, ProjectConfigName, "shell = )\n")
	_, err := InspectProjectConfig(dir)
	if err == nil {
		t.Fatal("a config with a syntax error inspected cleanly")
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("the error does not name the file it is about:\n%v", err)
	}

	// A config that is merely *wrong for this machine* fails the same way, and
	// that is the case Windows CI found: a path this platform does not consider
	// absolute stops the file loading at all.
	dir2 := t.TempDir()
	write(t, dir2, ProjectConfigName, "sandbox_write = [\"relative/path\"]\n")
	if _, err := InspectProjectConfig(dir2); err == nil {
		t.Error("a sandbox_write entry that is not an absolute path inspected cleanly")
	}
}

// The path is the file the summary is about, and a project that names its
// config either way must inspect either way — the same two forms
// FindProjectConfig accepts.
func TestInspectFindsBothConfigForms(t *testing.T) {
	for _, rel := range ProjectConfigPaths {
		t.Run(rel, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, rel, "shell = True\n")
			insp, err := InspectProjectConfig(dir)
			if err != nil {
				t.Fatal(err)
			}
			if insp.Path != filepath.Join(dir, filepath.FromSlash(rel)) {
				t.Errorf("Path = %q", insp.Path)
			}
		})
	}
}

// The trust disclosure is the security gate for allow_write: it must say the
// file tools edit these paths WITHOUT ASKING (edits are never prompted), that
// Landlock is extended only when active, and that the project list replaces
// the user's. The old wording said "the model's commands may also write",
// which was true when the key fed only the sandbox and would hide the new
// capability. A long list must not be silently truncated.
func TestInspectAllowWriteDisclosureNamesUnpromptedEdits(t *testing.T) {
	// Platform-absolute paths: hardcoded "/srv/a" is not absolute on Windows,
	// where filepath.IsAbs needs a volume. t.TempDir() is absolute everywhere.
	base := t.TempDir()
	paths := make([]string, 6)
	for i := range paths {
		paths[i] = filepath.Join(base, string(rune('a'+i)))
	}
	p1, p2, p3, p4, p5, p6 := paths[0], paths[1], paths[2], paths[3], paths[4], paths[5]
	quoted := make([]string, len(paths))
	for i, p := range paths {
		quoted[i] = strconv.Quote(p)
	}
	insp := inspect(t, "allow_write = ["+strings.Join(quoted, ", ")+"]\n", nil)
	var detail string
	for _, c := range insp.Capabilities {
		if c.Key == "allow_write" {
			detail = c.Detail
		}
	}
	for _, want := range []string{
		"file tools and commands", "without asking", "Landlock when active",
		"replaces the user's list and can widen it",
		p1, p2, p3, p4, "and 2 more",
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("disclosure missing %q: %s", want, detail)
		}
	}
	if strings.Contains(detail, p5) || strings.Contains(detail, p6) {
		t.Errorf("paths beyond the shown cap were printed (and no count): %s", detail)
	}
}

// The deprecated spelling produces the same disclosure as the new one.
func TestInspectSandboxWriteAliasDisclosure(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	for _, key := range []string{"allow_write", "sandbox_write"} {
		insp := inspect(t, key+" = ["+strconv.Quote(data)+"]\n", nil)
		found := false
		for _, c := range insp.Capabilities {
			if c.Key == "allow_write" && strings.Contains(c.Detail, "without asking") {
				found = true
			}
		}
		if !found {
			t.Errorf("%s did not produce the allow_write disclosure", key)
		}
	}
}
