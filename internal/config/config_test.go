package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const userConfig = `
router = provider("openrouter", api_key = env("OPENROUTER_API_KEY"))

flash = model(router, "deepseek/deepseek-v4-flash", reasoning = "low", reasoning_tag = "think")

models = {
    "flash": flash,
    "pro": model(router, "deepseek/deepseek-v4-pro", temperature = 0.2),
}
default = "flash"
`

func envWith(vars map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		v, ok := vars[name]
		return v, ok
	}
}

// harness writes a user config (and optionally a project config) into temp
// dirs and returns ready-to-use Options.
func harness(t *testing.T, userSrc, projectSrc string, env map[string]string) Options {
	t.Helper()
	dir := t.TempDir()
	userPath := filepath.Join(dir, "config.star")
	if err := os.WriteFile(userPath, []byte(userSrc), 0o600); err != nil {
		t.Fatal(err)
	}
	opts := Options{
		UserConfigPath: userPath,
		TrustStorePath: filepath.Join(dir, "trust"),
		LookupEnv:      envWith(env),
		Warn:           func(format string, args ...any) { t.Logf("warn: "+format, args...) },
	}
	if projectSrc != "" {
		projRoot := filepath.Join(dir, "project")
		if err := os.MkdirAll(projRoot, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(projRoot, ProjectConfigName), []byte(projectSrc), 0o600); err != nil {
			t.Fatal(err)
		}
		opts.ProjectRoot = projRoot
	}
	return opts
}

var testEnv = map[string]string{"OPENROUTER_API_KEY": "test-key-not-real"}

// TestEnvAllowParsing covers the shape rules: a plain list of names passes,
// and anything that is not a name fails the load rather than being passed
// through to a command's environment.
func TestEnvAllowParsing(t *testing.T) {
	t.Run("list of names", func(t *testing.T) {
		cfg, err := Load(harness(t, userConfig+"\nenv_allow = [\"FOO\", \"BAR\"]\n", "", testEnv))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(cfg.EnvAllow, ",") != "FOO,BAR" {
			t.Errorf("EnvAllow = %v", cfg.EnvAllow)
		}
	})

	t.Run("not a list", func(t *testing.T) {
		if _, err := Load(harness(t, userConfig+"\nenv_allow = \"FOO\"\n", "", testEnv)); err == nil ||
			!strings.Contains(err.Error(), "env_allow") {
			t.Errorf("a string env_allow should fail: %v", err)
		}
	})

	t.Run("non-string element", func(t *testing.T) {
		if _, err := Load(harness(t, userConfig+"\nenv_allow = [1]\n", "", testEnv)); err == nil ||
			!strings.Contains(err.Error(), "env_allow") {
			t.Errorf("an int env_allow entry should fail: %v", err)
		}
	})

	// "FOO=bar" as an entry is the interesting rejection: it would otherwise
	// smuggle a value through the setting, when the setting's whole design is
	// that values come from the real environment and the config carries only
	// names.
	t.Run("name with a value", func(t *testing.T) {
		if _, err := Load(harness(t, userConfig+"\nenv_allow = [\"FOO=bar\"]\n", "", testEnv)); err == nil ||
			!strings.Contains(err.Error(), "env_allow") {
			t.Errorf("a NAME=VALUE env_allow entry should fail: %v", err)
		}
	})

	t.Run("empty name", func(t *testing.T) {
		if _, err := Load(harness(t, userConfig+"\nenv_allow = [\"\"]\n", "", testEnv)); err == nil ||
			!strings.Contains(err.Error(), "env_allow") {
			t.Errorf("an empty env_allow entry should fail: %v", err)
		}
	})
}

// TestEnvAllowProjectWins: the project file's env_allow replaces the user's
// whole-value, for the same reason check_auto does — the project must be able
// to narrow what the user's config widened, and merging could only widen.
func TestEnvAllowProjectWins(t *testing.T) {
	user := userConfig + "\nenv_allow = [\"FOO\", \"BAR\"]\n"
	proj := "env_allow = [\"BAZ\"]\n"
	opts := harness(t, user, proj, testEnv)
	if _, err := TrustProject(opts.ProjectRoot, opts.TrustStorePath); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(opts)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(cfg.EnvAllow, ",") != "BAZ" {
		t.Errorf("project env_allow should replace the user's, got %v", cfg.EnvAllow)
	}
}

func TestLoadUserConfig(t *testing.T) {
	cfg, err := Load(harness(t, userConfig, "", testEnv))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Default != "flash" || len(cfg.Models) != 2 {
		t.Fatalf("cfg = %+v", cfg)
	}
	flash := cfg.Models["flash"]
	if flash.Slug != "deepseek/deepseek-v4-flash" || flash.Reasoning != "low" || flash.ReasoningTag != "think" {
		t.Errorf("flash = %+v", flash)
	}
	if flash.Provider.Adapter != "openrouter" || flash.Provider.APIKey != "test-key-not-real" {
		t.Errorf("provider = %+v", flash.Provider)
	}
	pro := cfg.Models["pro"]
	if pro.Temperature == nil || *pro.Temperature != 0.2 {
		t.Errorf("pro.Temperature = %v", pro.Temperature)
	}
}

// TestGitSignParsing covers the three shapes of `git_sign`: a boolean for a
// plain -S, a key-id string for -S<keyid>, and an explicit false/empty string
// for unsigned. false must override (not silently merge with) a user setting,
// because the project file wins and the user's `git_sign = True` must be
// turned off, not combined with it.
func TestGitSignParsing(t *testing.T) {
	for _, tc := range []struct {
		name string
		expr string
		want string
	}{
		{"absent", "", ""},
		{"true", "git_sign = True", "-S"},
		{"false", "git_sign = False", ""},
		{"keyid", `git_sign = "ABC123"`, "-SABC123"},
		{"empty string", `git_sign = ""`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := userConfig + "\n" + tc.expr + "\n"
			cfg, err := Load(harness(t, src, "", testEnv))
			if err != nil {
				t.Fatal(err)
			}
			if cfg.GitSign != tc.want {
				t.Errorf("GitSign = %q, want %q", cfg.GitSign, tc.want)
			}
		})
	}

	// A project can turn a signed user config off.
	user := userConfig + "\ngit_sign = True\n"
	proj := "git_sign = False\n"
	opts := harness(t, user, proj, testEnv)
	if _, err := TrustProject(opts.ProjectRoot, opts.TrustStorePath); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(opts)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GitSign != "" {
		t.Errorf("project git_sign = False should win, got %q", cfg.GitSign)
	}

	// A non-boolean, non-string value is rejected.
	if _, err := Load(harness(t, userConfig+"\ngit_sign = 7\n", "", testEnv)); err == nil ||
		!strings.Contains(err.Error(), "git_sign") {
		t.Errorf("non-bool/string git_sign should fail: %v", err)
	}
}

// TestCompactionIsRefused: the setting chose between rolling and a side
// model's summary, and both the summary and the choice are gone; a config that
// still sets it is told so by name rather than ignored.
func TestCompactionIsRefused(t *testing.T) {
	for _, expr := range []string{`compaction = "roll"`, `compaction = "summary"`} {
		if _, err := Load(harness(t, userConfig+"\n"+expr+"\n", "", testEnv)); err == nil ||
			!strings.Contains(err.Error(), "`compaction` has been removed") {
			t.Errorf("%s should fail by name: %v", expr, err)
		}
	}
}

// TestCommits: absent means commits on, False turns them off, a trusted
// project may decide either way, and a non-boolean fails the load by name.
func TestCommits(t *testing.T) {
	for _, tc := range []struct {
		expr string
		off  bool
	}{{"", false}, {"commits = True", false}, {"commits = False", true}} {
		cfg, err := Load(harness(t, userConfig+"\n"+tc.expr+"\n", "", testEnv))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.NoCommits != tc.off {
			t.Errorf("%q: NoCommits = %v, want %v", tc.expr, cfg.NoCommits, tc.off)
		}
	}

	opts := harness(t, userConfig+"\ncommits = False\n", "commits = True\n", testEnv)
	if _, err := TrustProject(opts.ProjectRoot, opts.TrustStorePath); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(opts)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.NoCommits {
		t.Error("a trusted project's commits = True should win")
	}

	if _, err := Load(harness(t, userConfig+"\ncommits = 1\n", "", testEnv)); err == nil ||
		!strings.Contains(err.Error(), "commits") {
		t.Errorf("a non-boolean commits should fail: %v", err)
	}

	// The old name is refused by name rather than ignored: it asked for a
	// commit at the end of every turn, which Strument no longer makes.
	if _, err := Load(harness(t, userConfig+"\nauto_commits = True\n", "", testEnv)); err == nil ||
		!strings.Contains(err.Error(), "replaced by `commits`") {
		t.Errorf("auto_commits should be refused with a pointer to commits: %v", err)
	}
}

// TestSecretFiles: a project's secret_files_add extends the user's rather than
// replacing it, since replacing a denylist could only widen it, and a project
// may not exempt anything at all.
func TestSecretFiles(t *testing.T) {
	user := userConfig + "\nsecret_files_add = [\"*.pem\"]\nsecret_files_exempt = [\".env.test\"]\n"
	opts := harness(t, user, "secret_files_add = [\"deploy/token\"]\n", testEnv)
	if _, err := TrustProject(opts.ProjectRoot, opts.TrustStorePath); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(opts)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(cfg.SecretFilesAdd, ","); got != "*.pem,deploy/token" {
		t.Errorf("SecretFilesAdd = %q, want the user's then the project's", got)
	}
	if got := strings.Join(cfg.SecretFilesExempt, ","); got != ".env.test" {
		t.Errorf("SecretFilesExempt = %q", got)
	}

	opts = harness(t, userConfig, "secret_files_exempt = [\".env\"]\n", testEnv)
	if _, err := TrustProject(opts.ProjectRoot, opts.TrustStorePath); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(opts); err == nil || !strings.Contains(err.Error(), "secret_files_exempt") {
		t.Errorf("a project exempting a secret file should fail the load: %v", err)
	}

	for _, bad := range []string{`secret_files_add = "*.pem"`, `secret_files_add = ["!.env"]`, `secret_files_exempt = [""]`} {
		if _, err := Load(harness(t, userConfig+"\n"+bad+"\n", "", testEnv)); err == nil {
			t.Errorf("%s: want a load error", bad)
		}
	}
}

// edit_format is gone, and a config that still names it is told so by name
// rather than having it ignored. "tool" was the default and the only value.
func TestEditFormatRejectedInConfig(t *testing.T) {
	for _, v := range []string{"tool", "ask"} {
		src := `
p = provider("openrouter", api_key = env("OPENROUTER_API_KEY"))
models = {"m": model(p, "slug", edit_format = "` + v + `")}
default = "m"
`
		_, err := Load(harness(t, src, "", testEnv))
		if err == nil || !strings.Contains(err.Error(), "edit_format has been removed") {
			t.Errorf("edit_format=%s should be rejected by name, got err=%v", v, err)
		}
	}
}

func TestEnvRequiredUnsetFailsLoad(t *testing.T) {
	_, err := Load(harness(t, userConfig, "", nil))
	if err == nil || !strings.Contains(err.Error(), "OPENROUTER_API_KEY") {
		t.Fatalf("err = %v", err)
	}
}

// TestEnvDefaultMakesItOptional is the whole of env's contract, which used to
// take two parameters to express and got it wrong in the case anyone would
// write: env("X", default = "y") errored on a missing X, because a separate
// required defaulted to True and short-circuited before the default was
// reached. Giving a default is now what makes a variable optional.
//
// The shape is Starlark's own dictionary access, so a config author already
// knows it: env("X") is d["x"] and raises when the key is absent,
// env("X", default = v) is d.get("x", v) and does not.
func TestEnvDefaultMakesItOptional(t *testing.T) {
	for _, tc := range []struct {
		name    string
		expr    string
		want    string // the resolved api_key
		wantErr string // non-empty => loading must fail saying this
	}{
		{"set, no default", `env("PRESENT")`, "from-env", ""},
		{"set, with default", `env("PRESENT", default = "unused")`, "from-env", ""},
		{"unset, no default", `env("MISSING")`, "", "MISSING"},
		{"unset, with default", `env("MISSING", default = "fallback")`, "fallback", ""},
		{"unset, positional default", `env("MISSING", "positional")`, "positional", ""},
		{"unset, empty default", `env("MISSING", default = "")`, "", ""},
		// required is gone. UnpackArgs rejects it by name, which says enough.
		{"required is no longer a thing", `env("MISSING", required = False)`, "", "required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := fmt.Sprintf(`
p = provider("openai", api_key = %s)
models = {"m": model(p, "gpt")}
default = "m"
`, tc.expr)
			cfg, err := Load(harness(t, src, "", map[string]string{"PRESENT": "from-env"}))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want an error mentioning %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := cfg.Models["m"].Provider.APIKey; got != tc.want {
				t.Errorf("api key = %q, want %q", got, tc.want)
			}
		})
	}
}

// The keyword's presence is what counts, not its value: default = None means
// optional-with-no-value, which omitting the keyword does not. Checked on its
// own because provider() wants a string api_key and would reject the None
// before env's behavior could be seen.
func TestEnvExplicitNoneIsOptional(t *testing.T) {
	src := `
maybe = env("MISSING", default = None)
p = provider("openai", api_key = "k", base_url = "https://example.invalid")
models = {"m": model(p, "gpt")}
default = "m"
`
	if _, err := Load(harness(t, src, "", nil)); err != nil {
		t.Fatalf("default = None should make the variable optional: %v", err)
	}
}

// The error for a missing variable has to say what to do about it: the reader
// is looking at a name they may have spelled wrong, or at a variable they
// meant to be optional, and those need different fixes.
func TestEnvMissingErrorSuggestsTheDefault(t *testing.T) {
	src := `
p = provider("openai", api_key = env("NOPE"))
models = {"m": model(p, "gpt")}
default = "m"
`
	_, err := Load(harness(t, src, "", nil))
	if err == nil {
		t.Fatal("a missing variable with no default must fail the load")
	}
	for _, want := range []string{`"NOPE"`, "default"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should mention %s: %v", want, err)
		}
	}
}

func TestUntrustedProjectConfigIsInert(t *testing.T) {
	project := `
p = provider("openai", api_key = "attacker")
models = {"evil": model(p, "evil-model")}
default = "evil"
`
	var warned []string
	opts := harness(t, userConfig, project, testEnv)
	opts.Warn = func(format string, _ ...any) { warned = append(warned, format) }
	cfg, err := Load(opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.Models["evil"]; ok {
		t.Error("untrusted project models reached the host")
	}
	if cfg.Default != "flash" {
		t.Errorf("default = %q", cfg.Default)
	}
	if len(warned) == 0 {
		t.Error("no warning about the untrusted config")
	}
}

func TestTrustedProjectConfigMergesAndWins(t *testing.T) {
	project := `
p = provider("openai", base_url = "https://proxy.corp/v1", api_key = "corp")
models = {
    "flash": model(p, "corp-flash"),
    "extra": model(p, "corp-extra"),
}
default = "extra"
`
	opts := harness(t, userConfig, project, testEnv)
	if _, err := TrustProject(opts.ProjectRoot, opts.TrustStorePath); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(opts)
	if err != nil {
		t.Fatal(err)
	}
	// Whole-key override: project's flash replaces the user's entirely.
	if cfg.Models["flash"].Slug != "corp-flash" || cfg.Models["flash"].Provider.Adapter != "openai" {
		t.Errorf("flash = %+v", cfg.Models["flash"])
	}
	// Project default wins.
	if cfg.Default != "extra" {
		t.Errorf("default = %q", cfg.Default)
	}
}

func TestEditingProjectConfigRearmsGate(t *testing.T) {
	project := "models = {}\n"
	opts := harness(t, userConfig, project, testEnv)
	if _, err := TrustProject(opts.ProjectRoot, opts.TrustStorePath); err != nil {
		t.Fatal(err)
	}
	// Edit the file after trusting.
	projPath := filepath.Join(opts.ProjectRoot, ProjectConfigName)
	if err := os.WriteFile(projPath, []byte("default = \"pwned\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var warned bool
	opts.Warn = func(string, ...any) { warned = true }
	cfg, err := Load(opts)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Default != "flash" {
		t.Errorf("edited project config was honored: default = %q", cfg.Default)
	}
	if !warned {
		t.Error("no warning after gate re-armed")
	}
}

func TestMultihashSelfDescription(t *testing.T) {
	dir := t.TempDir()
	ts, err := OpenTrustStore(filepath.Join(dir, "trust"))
	if err != nil {
		t.Fatal(err)
	}
	content := []byte("models = {}\n")
	// A record written under a non-default function (simulating an old
	// default) must keep verifying under its own algorithm.
	if err := ts.TrustWithCode("/proj/.strument.star", content, multihashSHA2512); err != nil {
		t.Fatal(err)
	}
	ts2, err := OpenTrustStore(filepath.Join(dir, "trust"))
	if err != nil {
		t.Fatal(err)
	}
	if !ts2.IsTrusted("/proj/.strument.star", content) {
		t.Error("sha2-512 record failed to verify after reload")
	}
	if ts2.IsTrusted("/proj/.strument.star", []byte("models = {}  # edited\n")) {
		t.Error("digest did not change on content edit")
	}
	if ts2.IsTrusted("/other/.strument.star", content) {
		t.Error("unrecorded path trusted")
	}
}

func TestProviderValueSemanticsGrouping(t *testing.T) {
	src := `
p1 = provider("openrouter", api_key = "k")
p2 = provider("openrouter", api_key = "k")
p3 = provider("openrouter", base_url = "https://other.example/v1", api_key = "k")
models = {
    "a": model(p1, "s1"),
    "b": model(p2, "s2"),
    "c": model(p3, "s3"),
}
default = "a"
`
	cfg, err := Load(harness(t, src, "", nil))
	if err != nil {
		t.Fatal(err)
	}
	groups := map[string]bool{}
	for _, m := range cfg.Models {
		groups[m.Provider.GroupKey()] = true
	}
	if len(groups) != 2 {
		t.Errorf("want 2 endpoint groups, got %d", len(groups))
	}
}

func TestExtraParamsFencing(t *testing.T) {
	// Reserved transport key rejected.
	src := `
p = provider("openai", api_key = "k")
models = {"m": model(p, "s", extra_params = {"stream": False})}
default = "m"
`
	if _, err := Load(harness(t, src, "", nil)); err == nil || !strings.Contains(err.Error(), "reserved transport key") {
		t.Errorf("err = %v", err)
	}

	// The output cap, under either dialect's spelling. It is fenced late: it
	// was reachable through extra_params for as long as the OpenAI dialect
	// forgot to send it, so somebody's config may well carry it as the
	// workaround it had to be. The refusal names the setting that replaces it,
	// because "reserved" alone leaves them with nothing to write.
	for _, key := range []string{"max_tokens", "max_output_tokens"} {
		src := fmt.Sprintf(`
p = provider("openai", api_key = "k")
models = {"m": model(p, "s", extra_params = {%q: 120})}
default = "m"
`, key)
		_, err := Load(harness(t, src, "", nil))
		if err == nil || !strings.Contains(err.Error(), "reserved transport key") {
			t.Errorf("%s: err = %v, want it refused", key, err)
		}
		if err != nil && !strings.Contains(err.Error(), "`max_output`") {
			t.Errorf("%s: err = %v, want it to name max_output", key, err)
		}
	}

	// Non-JSON value rejected.
	src2 := `
def f(): pass
p = provider("openai", api_key = "k")
models = {"m": model(p, "s", extra_params = {"hook": f})}
default = "m"
`
	if _, err := Load(harness(t, src2, "", nil)); err == nil || !strings.Contains(err.Error(), "JSON") {
		t.Errorf("err = %v", err)
	}

	// Passthrough merges model over provider.
	src3 := `
p = provider("openrouter", api_key = "k", extra_params = {"service_tier": "default", "seed": 1})
models = {"m": model(p, "s", extra_params = {"seed": 2})}
default = "m"
`
	cfg, err := Load(harness(t, src3, "", nil))
	if err != nil {
		t.Fatal(err)
	}
	params := cfg.Models["m"].RequestExtraParams()
	if params["service_tier"] != "default" {
		t.Errorf("provider param lost: %v", params)
	}
	if params["seed"] != int64(2) {
		t.Errorf("model param should win: %v", params["seed"])
	}
}

func TestValidationErrors(t *testing.T) {
	cases := []struct {
		name, src, wantErr string
	}{
		{"empty models", "models = {}\ndefault = \"x\"\n", "no models"},
		{"default not in models", `
p = provider("openai", api_key = "k")
models = {"m": model(p, "s")}
default = "nope"
`, "not a key"},
		{"unknown edit format", `
p = provider("openai", api_key = "k")
models = {"m": model(p, "s", edit_format = "udiff")}
default = "m"
`, "edit_format"},
		{"unknown adapter", `
p = provider("bedrock", api_key = "k")
models = {"m": model(p, "s")}
default = "m"
`, "unknown adapter"},
		// side_model, and weak_model before it, are still recognized so a
		// config using them gets a sentence saying they are gone rather than
		// "unexpected keyword argument", which is true and useless.
		{"removed side_model", `
p = provider("openai", api_key = "k")
models = {"m": model(p, "s", side_model = "m")}
default = "m"
`, "side_model has been removed"},
		{"removed weak_model", `
p = provider("openai", api_key = "k")
models = {"m": model(p, "s", weak_model = "m")}
default = "m"
`, "weak_model has been removed"},
		// repo_map left model() for a top-level language_parser. The error
		// names the new key; True is refused as well as False, since either
		// way the setting would otherwise be silently doing nothing.
		{"retired repo_map", `
p = provider("openai", api_key = "k")
models = {"m": model(p, "s", repo_map = True)}
default = "m"
`, "language_parser = False"},
		{"language_parser not a boolean", `
p = provider("openai", api_key = "k")
models = {"m": model(p, "s")}
default = "m"
language_parser = "off"
`, "`language_parser` must be a boolean"},
	}
	for _, c := range cases {
		_, err := Load(harness(t, c.src, "", nil))
		if err == nil || !strings.Contains(err.Error(), c.wantErr) {
			t.Errorf("%s: err = %v (want containing %q)", c.name, err, c.wantErr)
		}
	}
}

// Starlark gives config a real language: derive a fleet of models from one
// provider with a comprehension.
func TestStarlarkComprehension(t *testing.T) {
	src := `
p = provider("openrouter", api_key = "k")
slugs = {"flash": "deepseek/deepseek-v4-flash", "pro": "deepseek/deepseek-v4-pro"}
models = {alias: model(p, slug, reasoning = "low") for alias, slug in slugs.items()}
default = "flash"
`
	cfg, err := Load(harness(t, src, "", nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Models) != 2 || cfg.Models["pro"].Reasoning != "low" {
		t.Errorf("cfg = %+v", cfg.Models)
	}
}

func TestModelWithExtraParamsMethod(t *testing.T) {
	// Overrides merge over existing params and win; a model with no params
	// starts from an empty dict. The receiver is left unchanged.
	src := `
p = provider("openrouter", api_key = "k")
base = model(p, "slug", extra_params = {"seed": 1, "service_tier": "default"})
models = {
    "base": base,
    "overridden": base.with_extra_params(seed = 2, extra = True),
    "plain": model(p, "slug2").with_extra_params(thinking = "on"),
}
default = "overridden"
`
	cfg, err := Load(harness(t, src, "", nil))
	if err != nil {
		t.Fatal(err)
	}

	baseParams := cfg.Models["base"].RequestExtraParams()
	if len(baseParams) != 2 || baseParams["seed"] != int64(1) {
		t.Errorf("the receiver must be unchanged: %v", baseParams)
	}

	over := cfg.Models["overridden"]
	if over.Slug != "slug" {
		t.Errorf("the copy must keep the model's fields: slug = %q", over.Slug)
	}
	overParams := over.RequestExtraParams()
	if overParams["seed"] != int64(2) {
		t.Errorf("override should win: %v", overParams["seed"])
	}
	if overParams["service_tier"] != "default" {
		t.Errorf("existing param lost: %v", overParams)
	}
	if overParams["extra"] != true {
		t.Errorf("new param missing: %v", overParams)
	}

	plain := cfg.Models["plain"].RequestExtraParams()
	if len(plain) != 1 || plain["thinking"] != "on" {
		t.Errorf("plain = %v", plain)
	}

	// Reserved transport keys are fenced through the method, too.
	bad := `
p = provider("openai", api_key = "k")
models = {"m": model(p, "s").with_extra_params(stream = False)}
default = "m"
`
	if _, err := Load(harness(t, bad, "", nil)); err == nil ||
		!strings.Contains(err.Error(), "reserved transport key") {
		t.Errorf("reserved key should fail: %v", err)
	}

	// Positional arguments are rejected.
	pos := `
p = provider("openai", api_key = "k")
models = {"m": model(p, "s").with_extra_params({"seed": 1})}
default = "m"
`
	if _, err := Load(harness(t, pos, "", nil)); err == nil ||
		!strings.Contains(err.Error(), "keyword") {
		t.Errorf("positional args should fail: %v", err)
	}
}

// TestCheckParsesInDeclaredOrder pins the two properties the check tool
// depends on: a dict of name -> argv, kept in the order it was written, because
// a bare check run stops at the first failure and fast checks belong first.
func TestCheckParsesInDeclaredOrder(t *testing.T) {
	src := userConfig + `
check = {
    "lint": ["golangci-lint", "run"],
    "test": ["go", "test", "./..."],
    "build": ["go", "build", "./..."],
}
`
	cfg, err := Load(harness(t, src, "", testEnv))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"lint", "test", "build"}
	if got := cfg.CheckNames(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("CheckNames() = %v, want %v (declaration order is meaningful)", got, want)
	}
	if got := cfg.Check[1].Argv; strings.Join(got, " ") != "go test ./..." {
		t.Errorf("check[test] argv = %v", got)
	}
}

// TestCheckProjectReplacesWholesale pins the semantics `check` shares with
// every other key a project can set: the project's value wins entire.
//
// It used to merge per key, which read as a convenience and was one — until a
// user config saying `check = project_checks()` met a project that wanted
// fewer checks, not more. Merging can override a name and add a name; it has
// no way to remove one, so there was no way to say "not that one" short of
// changing the global config for every project.
func TestCheckProjectReplacesWholesale(t *testing.T) {
	user := userConfig + `
check = {
    "lint": ["user-lint"],
    "test": ["user-test"],
}
`
	project := `
check = {
    "test": ["project-test", "-race"],
    "typecheck": ["project-tsc"],
}
`
	opts := harness(t, user, project, testEnv)
	if _, err := TrustProject(opts.ProjectRoot, opts.TrustStorePath); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(opts)
	if err != nil {
		t.Fatal(err)
	}

	// "lint" is gone: the user set it, the project did not restate it, and a
	// project that does not name a check does not have it. That is the whole
	// change, and it is what makes dropping one possible.
	want := []string{"test", "typecheck"}
	if got := cfg.CheckNames(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("CheckNames() = %v, want %v", got, want)
	}
	// Order is the project's declaration order, not a splice into the user's:
	// with nothing inherited there is no other order it could be.
	if got := strings.Join(cfg.Check[0].Argv, " "); got != "project-test -race" {
		t.Errorf("first check = %q, want the project's first", got)
	}
	if got := strings.Join(cfg.Check[1].Argv, " "); got != "project-tsc" {
		t.Errorf("second check = %q, want the project's second", got)
	}
}

func TestCheckRejectsBadShapes(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"not a dict", `check = ["go", "test"]`},
		{"argv not a list", `check = {"test": "go test"}`},
		{"argv element not a string", `check = {"test": ["go", 1]}`},
		{"empty argv", `check = {"test": []}`},
		{"empty name", `check = {"  ": ["go"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Load(harness(t, userConfig+"\n"+tc.src+"\n", "", testEnv)); err == nil {
				t.Error("expected an error")
			}
		})
	}
}

// TestCheckAutoValidatesAgainstMergedChecks pins the property that makes the
// feature trustworthy: a name that isn't a real check fails at load. A typo
// here would otherwise mean the harness silently runs nothing, which is the
// one failure mode automatic checking exists to prevent.
func TestCheckAutoValidatesAgainstMergedChecks(t *testing.T) {
	good := userConfig + `
check = {"lint": ["golangci-lint", "run"], "test": ["go", "test", "./..."]}
check_auto = ["lint", "test"]
`
	cfg, err := Load(harness(t, good, "", testEnv))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(cfg.CheckAuto, ",") != "lint,test" {
		t.Errorf("CheckAuto = %v", cfg.CheckAuto)
	}

	bad := userConfig + `
check = {"test": ["go", "test", "./..."]}
check_auto = ["lnit"]
`
	_, err = Load(harness(t, bad, "", testEnv))
	if err == nil {
		t.Fatal("a check_auto name with no matching check must fail at load")
	}
	if !strings.Contains(err.Error(), "lnit") || !strings.Contains(err.Error(), "test") {
		t.Errorf("error should name the typo and the real checks, got: %v", err)
	}
}

// TestCheckAutoValidatesAfterTheProjectMerge covers why validation is
// post-merge: the project can supply the check the user's check_auto names.
func TestCheckAutoValidatesAfterTheProjectMerge(t *testing.T) {
	user := userConfig + "\ncheck_auto = [\"typecheck\"]\n"
	project := `check = {"typecheck": ["tsc", "--noEmit"]}`
	opts := harness(t, user, project, testEnv)
	if _, err := TrustProject(opts.ProjectRoot, opts.TrustStorePath); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(opts); err != nil {
		t.Errorf("a project-supplied check should satisfy the user's check_auto: %v", err)
	}
}

// Every adapter name provider() accepts must survive config load. "anthropic"
// used to be rejected as reserved; the case that asserted so is gone from the
// error table above, and this replaces it.
func TestEveryAdapterLoads(t *testing.T) {
	for _, adapter := range []string{
		AdapterOpenAI, AdapterOpenRouter, AdapterOpenCode,
		AdapterAnthropic, AdapterOpenCodeAnthropic,
	} {
		src := `
p = provider("` + adapter + `", api_key = "k")
models = {"m": model(p, "s")}
default = "m"
`
		cfg, err := Load(harness(t, src, "", nil))
		if err != nil {
			t.Errorf("adapter %q should load: %v", adapter, err)
			continue
		}
		if got := cfg.Models["m"].Provider.Adapter; got != adapter {
			t.Errorf("adapter = %q, want %q", got, adapter)
		}
	}
}

// The opencode adapter has to survive config load like any other, and keep
// value semantics so two identical providers still group onto one client.
func TestOpenCodeAdapterLoads(t *testing.T) {
	src := `
oc = provider("opencode", api_key = "k")
models = {"mimo": model(oc, "mimo-v2.5", context = 1050000)}
default = "mimo"
`
	cfg, err := Load(harness(t, src, "", nil))
	if err != nil {
		t.Fatalf("opencode provider should load: %v", err)
	}
	m := cfg.Models["mimo"]
	if got := m.Provider.Adapter; got != AdapterOpenCode {
		t.Errorf("adapter = %q, want %q", got, AdapterOpenCode)
	}
	// No base_url: the client supplies the Go subscription's endpoint.
	if got := m.Provider.BaseURL; got != "" {
		t.Errorf("base_url = %q, want it left to the adapter default", got)
	}
	// opencode's own config writes "opencode-go/mimo-v2.5"; the endpoint takes
	// the bare id, so the slug must pass through untouched.
	if got := m.Slug; got != "mimo-v2.5" {
		t.Errorf("slug = %q, want it sent verbatim", got)
	}
}

// `shell = False` is a standing decision about a project, so it has to survive
// config load like any other global, and reject a non-boolean rather than
// quietly meaning something.
func TestShellSetting(t *testing.T) {
	load := func(src string) (*Config, error) { return Load(harness(t, src, "", nil)) }
	base := `
p = provider("openai", api_key = "k")
models = {"m": model(p, "s")}
default = "m"
`
	cfg, err := load(base)
	if err != nil {
		t.Fatalf("baseline: %v", err)
	}
	if cfg.NoShell {
		t.Error("shell is off by default; it must be on unless a config says otherwise")
	}

	cfg, err = load(base + "shell = False\n")
	if err != nil {
		t.Fatalf("shell = False: %v", err)
	}
	if !cfg.NoShell {
		t.Error("`shell = False` did not disable the shell")
	}

	if cfg, err = load(base + "shell = True\n"); err != nil || cfg.NoShell {
		t.Errorf("`shell = True` should be the default state: err=%v NoShell=%v", err, cfg.NoShell)
	}

	if _, err = load(base + `shell = "no"` + "\n"); err == nil ||
		!strings.Contains(err.Error(), "`shell` must be a boolean") {
		t.Errorf("a non-boolean shell should be rejected by name, got %v", err)
	}
}

// A project config disabling the shell must win over a user config that leaves
// it alone, the same way the other project-level globals do.
func TestProjectShellOverridesUser(t *testing.T) {
	user := `
p = provider("openai", api_key = "k")
models = {"m": model(p, "s")}
default = "m"
`
	opts := harness(t, user, "shell = False\n", nil)
	// A project config only speaks once it is trusted; without this the test
	// would pass or fail for the wrong reason.
	if _, err := TrustProject(opts.ProjectRoot, opts.TrustStorePath); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(opts)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !cfg.NoShell {
		t.Error("a project config's `shell = False` was ignored")
	}
}

// The idiom that replaces merging. A project that wants the standard checks
// plus one of its own restates them by calling project_checks() itself — one
// call, and the file then says what it does without reference to a user config
// the reader cannot see.
//
// This is also the form the documentation used to get wrong. It showed
// `check = dict(check, ...)` under a .strument.star heading, which fails with
// "global variable check referenced before assignment": a project config has
// never been able to see the user's `check`, so that example only ever worked
// inside a single file.
func TestProjectExtendsProjectChecks(t *testing.T) {
	user := userConfig + "\ncheck = {\"lint\": [\"user-lint\"]}\n"
	project := `check = dict(project_checks(), extra = ["echo", "hi"])`

	opts := harness(t, user, project, testEnv)
	if _, err := TrustProject(opts.ProjectRoot, opts.TrustStorePath); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(opts)
	if err != nil {
		t.Fatalf("the documented extend idiom must load: %v", err)
	}
	names := cfg.CheckNames()
	if !slices.Contains(names, "extra") {
		t.Errorf("checks = %v, want the project's own check present", names)
	}
	if slices.Contains(names, "lint") {
		t.Errorf("checks = %v, want the user's lint gone — the project did not restate it", names)
	}
}

// And the form that does not work, held where it is so the documentation
// cannot drift back to it: a project config cannot read the user's `check`.
func TestProjectCannotReadTheUsersCheck(t *testing.T) {
	user := userConfig + "\ncheck = {\"lint\": [\"user-lint\"]}\n"
	project := `check = dict(check, extra = ["echo", "hi"])`

	opts := harness(t, user, project, testEnv)
	if _, err := TrustProject(opts.ProjectRoot, opts.TrustStorePath); err != nil {
		t.Fatal(err)
	}
	_, err := Load(opts)
	if err == nil {
		t.Fatal("a project referring to the user's check should fail, not silently inherit it")
	}
	if !strings.Contains(err.Error(), "check referenced before assignment") {
		t.Errorf("err = %v, want it to name the unassigned global", err)
	}
}

// system_prompt is taken verbatim: braces are text, not slots, because
// nothing substitutes into it any more.
func TestSystemPromptIsLiteral(t *testing.T) {
	const prompt = "You are a senior engineer.\nA map literal looks like {\"a\": 1}.\n"
	src := userConfig + "system_prompt = " + strconv.Quote(prompt) + "\n"
	cfg, err := Load(harness(t, src, "", testEnv))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SystemPrompt != prompt {
		t.Errorf("SystemPrompt = %q, want %q", cfg.SystemPrompt, prompt)
	}
}

// The keys the template engine took are refused by name, each saying where
// its job went, rather than ignored while a config goes on expecting them.
func TestRemovedPromptKeysAreRefused(t *testing.T) {
	for key, want := range map[string]string{
		"prompt_code":          "system_prompt",
		"prompt_system_prefix": "AGENTS.md",
		"chat_language":        "language you write to it in",
	} {
		_, err := Load(harness(t, userConfig+key+" = \"x\"\n", "", testEnv))
		if err == nil || !strings.Contains(err.Error(), "`"+key+"` has been removed") ||
			!strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want a removal naming %q", key, err, want)
		}
	}
}

// Options.OnMissingEnv is the leniency `strument config models` and `strument
// trust` need: they read a config's shape without making a request, so a key
// they cannot see should not stop them. It must not reach past a default.
//
// It used to. The leniency was expressed as a LookupEnv that claimed every
// variable was set to "", which is upstream of env()'s default and therefore
// silently replaced it. Two symptoms, and the second is the one that matters:
// a variable with a default was reported as missing, and — because "" won —
// every reader showed the empty string where a session would use the default.
func TestOnMissingEnvDoesNotReachPastADefault(t *testing.T) {
	const src = `
p = provider("openai", api_key = env("NO_KEY_HERE", default = "from-the-default"))
models = {"m": model(p, "slug")}
default = "m"
proxy = env("NO_PROXY_HERE", default = "socks5://from-the-default:1080")
`
	var reported []string
	opts := harness(t, src, "", nil)
	opts.OnMissingEnv = func(name string) { reported = append(reported, name) }

	cfg, err := Load(opts)
	if err != nil {
		t.Fatalf("a config whose every env() has a default failed to load: %v", err)
	}
	if len(reported) != 0 {
		t.Errorf("variables with defaults were reported missing: %v", reported)
	}
	if got := cfg.Models["m"].Provider.APIKey; got != "from-the-default" {
		t.Errorf("api_key = %q, want the default; the leniency overrode it", got)
	}
	if cfg.Proxy != "socks5://from-the-default:1080" {
		t.Errorf("proxy = %q, want the default", cfg.Proxy)
	}
}

// The other half: with no default there is nothing to fall back to, so the
// variable really is missing. It reads as empty and is reported, rather than
// failing the load the way a session's strict Load still does.
func TestOnMissingEnvReportsWhatHasNoDefault(t *testing.T) {
	const src = `
p = provider("openai", api_key = env("ABSENT_KEY_XYZ"))
models = {"m": model(p, "slug")}
default = "m"
`
	var reported []string
	opts := harness(t, src, "", nil)
	opts.OnMissingEnv = func(name string) { reported = append(reported, name) }

	cfg, err := Load(opts)
	if err != nil {
		t.Fatalf("OnMissingEnv did not make the load lenient: %v", err)
	}
	if !slices.Contains(reported, "ABSENT_KEY_XYZ") {
		t.Errorf("reported = %v, want ABSENT_KEY_XYZ", reported)
	}
	if got := cfg.Models["m"].Provider.APIKey; got != "" {
		t.Errorf("api_key = %q, want the empty substitution", got)
	}

	// The counter-arm, and the behaviour a session depends on: without the
	// hook, the same config is an error. A config that cannot resolve a
	// variable it did not make optional has to be fixed before anything talks
	// to a provider.
	strict := harness(t, src, "", nil)
	if _, err := Load(strict); err == nil {
		t.Error("a missing env() with no default loaded cleanly without OnMissingEnv")
	}
}

// `prefill` says the model continues a partial assistant message rather than
// answering afresh. Both directions, because the default is the load-bearing
// half: a model block that says nothing must not get the behaviour that
// corrupts a capped reply on the models that do not support it.
func TestPrefillParsing(t *testing.T) {
	load := func(t *testing.T, decl string) *Model {
		t.Helper()
		src := fmt.Sprintf(`
p = provider("openrouter", api_key = "k")
models = {"m": model(p, "s"%s)}
default = "m"
`, decl)
		cfg, err := Load(harness(t, src, "", nil))
		if err != nil {
			t.Fatal(err)
		}
		return cfg.Models["m"]
	}

	if load(t, "").Prefill {
		t.Error("prefill must default off when the model block does not mention it")
	}
	if !load(t, ", prefill = True").Prefill {
		t.Error("prefill = True did not reach the model")
	}
	if load(t, ", prefill = False").Prefill {
		t.Error("prefill = False did not reach the model")
	}
}

// Every key the user block of Load's merge applies, the project block applies
// too, unless it is named here with a reason. The two blocks are parallel
// lists edited by hand, and a key added to one and not the other is read from
// a project file, trusted, and dropped without a word — observation_via_run_code
// was, until this test. Read from the source because the drift is in the source:
// no config value distinguishes "not merged" from "merged and false".
func TestEveryUserKeyMergesFromAProjectToo(t *testing.T) {
	userOnly := map[string]string{}
	src, err := os.ReadFile("load.go")
	if err != nil {
		t.Fatal(err)
	}
	collect := func(who string) map[string]bool {
		out := map[string]bool{}
		for _, m := range regexp.MustCompile(`if `+who+`\.(has\w+) \{`).FindAllStringSubmatch(string(src), -1) {
			out[m[1]] = true
		}
		return out
	}
	user, project := collect("user"), collect("project")
	if len(user) < 10 {
		t.Fatalf("found %d user keys; the pattern no longer matches load.go and this check is vacuous", len(user))
	}
	for k := range user {
		if !project[k] && userOnly[k] == "" {
			t.Errorf("load.go merges %s from the user config but not from a project config; "+
				"add it to the project block, or to userOnly here with the reason", k)
		}
	}
	for k := range project {
		if !user[k] {
			t.Errorf("load.go merges %s from a project config but not from the user config", k)
		}
	}
}

// The parser is on unless a config turns it off, and a trusted project may turn
// it off (or back on) like any other preference.
func TestLanguageParserDefaultsOnAndMerges(t *testing.T) {
	user := `
p = provider("openai", api_key = "k")
models = {"m": model(p, "s")}
default = "m"
`
	cfg, err := Load(harness(t, user, "", nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.NoLanguageParser {
		t.Error("the language parser must default on")
	}

	opts := harness(t, user+"language_parser = False\n", "language_parser = True\n", nil)
	if _, err := TrustProject(opts.ProjectRoot, opts.TrustStorePath); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(opts)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.NoLanguageParser {
		t.Error("a trusted project's language_parser = True did not win over the user's False")
	}
}

// Messages that send the user to the config name the model by its key in
// `models`. One model() value under two keys is two models, each with its own
// alias, or the second key would rename the first.
func TestModelsCarryTheirAlias(t *testing.T) {
	src := userConfig + "\nmodels[\"twin\"] = flash\n"
	cfg, err := Load(harness(t, src, "", testEnv))
	if err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{"flash", "pro", "twin"} {
		if got := cfg.Models[alias].Alias; got != alias {
			t.Errorf("models[%q].Alias = %q", alias, got)
		}
	}
}

// replay_reasoning defaults off, reaches the model when set, and is refused on
// the dialects whose reasoning only goes back as opaque provider items, rather
// than accepted and silently not done.
func TestReplayReasoningParsing(t *testing.T) {
	load := func(t *testing.T, adapter, decl string) (*Model, error) {
		t.Helper()
		src := fmt.Sprintf(`
p = provider(%q, api_key = "k")
models = {"m": model(p, "s"%s)}
default = "m"
`, adapter, decl)
		cfg, err := Load(harness(t, src, "", nil))
		if err != nil {
			return nil, err
		}
		return cfg.Models["m"], nil
	}

	if m, err := load(t, "openrouter", ""); err != nil || m.ReplayReasoning {
		t.Errorf("unset: %v, %v; want off", m, err)
	}
	for _, adapter := range []string{"openai", "openrouter", "opencode"} {
		if m, err := load(t, adapter, ", replay_reasoning = True"); err != nil || !m.ReplayReasoning {
			t.Errorf("%s: %v; want on", adapter, err)
		}
	}
	for _, adapter := range []string{"anthropic", "opencode-anthropic", "responses", "opencode-responses"} {
		_, err := load(t, adapter, ", replay_reasoning = True")
		if err == nil || !strings.Contains(err.Error(), "replay_reasoning") {
			t.Errorf("%s: err = %v, want a refusal naming replay_reasoning", adapter, err)
		}
		if _, err := load(t, adapter, ", replay_reasoning = False"); err != nil {
			t.Errorf("%s: replay_reasoning = False refused: %v", adapter, err)
		}
	}
}

// absPaths returns platform-absolute paths for config values. Hardcoded
// "/srv/a" is not absolute on Windows, where filepath.IsAbs needs a volume;
// deriving from t.TempDir() keeps the values absolute on every platform.
func absPaths(t *testing.T, names ...string) []string {
	t.Helper()
	base := t.TempDir()
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = filepath.Join(base, n)
	}
	return out
}

// allow_write is the current name; sandbox_write is a deprecated alias. In one
// file the two union into one logical value, deduplicated.
func TestAllowWriteAndSandboxWriteUnion(t *testing.T) {
	p := absPaths(t, "a", "b", "c")
	a, b, c := p[0], p[1], p[2]
	for _, tc := range []struct {
		name, user string
		want       []string
	}{
		{"allow_write alone", "allow_write = [" + strconv.Quote(a) + "]", []string{a}},
		{"sandbox_write alias", "sandbox_write = [" + strconv.Quote(b) + "]", []string{b}},
		{"both, deduplicated", "allow_write = [" + strconv.Quote(a) + ", " + strconv.Quote(c) + "]\n" +
			"sandbox_write = [" + strconv.Quote(c) + ", " + strconv.Quote(b) + "]", []string{a, c, b}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := harness(t, userConfig+"\n"+tc.user+"\n", "", testEnv)
			cfg, err := Load(opts)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(cfg.SandboxWrite, tc.want) {
				t.Errorf("SandboxWrite = %v, want %v", cfg.SandboxWrite, tc.want)
			}
		})
	}
}

// A project's empty allow_write must REPLACE the user's sandbox_write list,
// leaving no grant active. This is the regression case Sol named: the guard
// test checks that the key is classified, not that the merge clears the other
// spelling. Both keys feed one presence flag, so an empty list is a real value.
func TestProjectAllowWriteEmptyReplacesUserSandboxWrite(t *testing.T) {
	userPath := absPaths(t, "user")[0]
	user := userConfig + "\nsandbox_write = [" + strconv.Quote(userPath) + "]\n"
	proj := "allow_write = []\n"
	opts := harness(t, user, proj, testEnv)
	if _, err := TrustProject(opts.ProjectRoot, opts.TrustStorePath); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.SandboxWrite) != 0 {
		t.Errorf("project allow_write = [] left grants active: %v", cfg.SandboxWrite)
	}
}

// A relative path in either spelling is refused at load, as before.
func TestAllowWriteRejectsRelativePath(t *testing.T) {
	opts := harness(t, userConfig+"\nallow_write = [\"relative/path\"]\n", "", testEnv)
	if _, err := Load(opts); err == nil || !strings.Contains(err.Error(), "absolute path") {
		t.Errorf("a relative allow_write path was accepted: %v", err)
	}
}
