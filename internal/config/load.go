package config

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"dbohdan.com/strument/internal/httpx"
	"dbohdan.com/strument/internal/origin"
	"dbohdan.com/strument/internal/secretfile"
)

// A project config may be a root dotfile or a file inside .strument/, and the
// choice is about how much Strument the project already has in it.
//
// .strument.star suits a project whose whole Strument presence is a config: the
// dot prefix is the namespacing, as it is for .gitignore and .editorconfig, and
// one visible file is the shortest path from `ls -a` to deciding whether to
// trust it. .strument/config.star suits a project that has grown skills under
// .strument/skills/ and would rather keep the two together. That pairing is
// something TrustFiles already believes in — it treats a repository's config and
// its skills as one trust decision, and things that are one decision have a case
// for being one directory.
//
// Neither is the migration target for the other. An earlier version of this
// comment argued for the dotfile and predicted its own reversal once .strument/
// gained a second member, which framed the question as "which one wins". That
// was the wrong question: the two forms answer to different projects, and
// supporting both costs one rule — see FindProjectConfig, which refuses to
// choose when a project has written both.
const (
	// ProjectConfigName is the root dotfile.
	ProjectConfigName = ".strument.star"
	// ProjectConfigDir is the project directory that also holds skills.
	ProjectConfigDir = ".strument"
	// ProjectConfigInDir is the config file inside ProjectConfigDir.
	ProjectConfigInDir = "config.star"
)

// ProjectConfigPaths names both forms, project-root-relative, for help text and
// errors. Order is discovery order and means nothing else: there is no
// precedence between them.
var ProjectConfigPaths = []string{
	ProjectConfigName,
	ProjectConfigDir + "/" + ProjectConfigInDir,
}

// FindProjectConfig returns the project's config path, "" if it has none, and
// an error if it has written both.
//
// Refusing is the point. A precedence rule would make a config that is being
// ignored look exactly like one that is being honoured, which is the shape that
// generates a long tail of "why is my config not applying" — and, less
// obviously, it would let a file *added* to a repository silently change which
// config is live. The codebase already refuses this class of guess: an edit
// whose search text matches several places is not applied to the first one,
// because answering from an ambiguous match is a coin flip.
//
// This is a harder failure than the untrusted-config path next door, which warns
// and continues. The difference is that ignoring an untrusted config has a
// well-defined meaning and picking between two configs does not. A project
// config can change what a turn does — its checks, its prompts, its environment
// — so running under the wrong one is a correctness problem, not a convenience
// one, and the remedy is deleting a file.
func FindProjectConfig(projectRoot string) (string, error) {
	if projectRoot == "" {
		return "", nil
	}
	found := ""
	for _, name := range ProjectConfigPaths {
		p := filepath.Join(projectRoot, filepath.FromSlash(name))
		fi, err := os.Stat(p)
		switch {
		case errors.Is(err, os.ErrNotExist):
			continue
		case err != nil:
			return "", err
		case !fi.Mode().IsRegular():
			// A directory named config.star is not a config, and should not
			// make an otherwise unambiguous project ambiguous.
			continue
		}
		if found != "" {
			return "", twoProjectConfigs(projectRoot)
		}
		found = p
	}
	return found, nil
}

// readProjectConfig reads the path FindProjectConfig chose, treating "" — the
// project has no config — as the absent case the caller already handles.
func readProjectConfig(path string) ([]byte, error) {
	if path == "" {
		return nil, os.ErrNotExist
	}
	return os.ReadFile(path)
}

// twoProjectConfigs is the one phrasing of this refusal, shared by the load path
// and by `strument trust` so the two cannot drift on what a conflict is.
func twoProjectConfigs(projectRoot string) error {
	// The absolute path, because `strument trust .` would otherwise report the
	// conflict against "." and leave the reader to work out which project. With
	// the trailing slash doc/messages.md asks of a directory — and no stat, the
	// way displayPath needs one: a project root is known to be a directory.
	if abs, err := filepath.Abs(projectRoot); err == nil {
		projectRoot = abs
	}
	projectRoot = strings.TrimRight(filepath.ToSlash(projectRoot), "/") + "/"
	return fmt.Errorf("%s has both %s and %s, so neither was loaded\n"+
		"  Keep one: the dotfile if a config is all this project needs,\n"+
		"  %s if it already has %s/skills/.\n"+
		"  Trust is recorded per path, so run `strument trust` again after moving the contents",
		projectRoot, ProjectConfigPaths[0], ProjectConfigPaths[1],
		ProjectConfigPaths[1], ProjectConfigDir)
}

// Options configures Load. Zero values pick the real environment.
type Options struct {
	UserConfigPath string                           // "" => os.UserConfigDir()/strument/config.star
	ProjectRoot    string                           // "" => no project config discovery
	TrustStorePath string                           // "" => DefaultTrustStorePath()
	LookupEnv      func(string) (string, bool)      // nil => os.LookupEnv
	Warn           func(format string, args ...any) // nil => stderr
	// OnMissingEnv, when non-nil, makes an env() naming an unset variable
	// *with no default* read as "" instead of failing the load, and reports
	// each such name here. A session leaves it nil, because a config that
	// cannot resolve a variable it did not make optional is one the user has
	// to fix before anything talks to a provider. The readers — `strument
	// config models`, `strument trust` — set it, because they inspect a
	// config's shape without making a request, and refusing to describe
	// someone else's config on a machine that lacks their keys helps nobody.
	OnMissingEnv func(name string)
}

// envResolver is how a config file's env() calls are answered: where values
// come from, and what becomes of a variable that is not set.
type envResolver struct {
	// lookup is the environment. Never nil once Load has filled it in.
	lookup func(string) (string, bool)
	// onMissing is Options.OnMissingEnv, and is consulted only after the
	// default.
	//
	// That order is the whole point of this type. The lenient readers used to
	// express themselves as a LookupEnv that claimed every variable was set, to
	// "", which meant env("X", default="y") never reached its default: both
	// `strument config models` and `strument trust` reported "" where a session
	// would use "y", and listed a variable that was never in doubt as missing.
	// A lookup cannot fix this on its own, because only env() knows whether a
	// default was given.
	onMissing func(string)
}

// DefaultUserConfigPath resolves the user config location via
// os.UserConfigDir, which honors XDG_CONFIG_HOME.
func DefaultUserConfigPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "strument", "config.star"), nil
}

// fileGlobals is the result of executing one config file.
type fileGlobals struct {
	models       map[string]*Model
	hasDefault   bool
	defaultVal   string
	hasProxy     bool
	proxyVal     string
	hasScraper   bool
	scraperVal   []string
	hasCheck     bool
	checkVal     []Check
	hasCheckAuto bool
	checkAutoVal []string

	hasReasoningDisplay bool
	reasoningDisplayVal ReasoningDisplay

	hasMaxSteps            bool
	maxStepsVal            int
	hasMaxUndoTurns        bool
	maxUndoTurnsVal        int
	hasMaxErrorReflections bool
	maxErrorReflectionsVal int
	hasLoopDetection       bool
	loopDetectionVal       bool
	hasLanguageParser      bool
	languageParserVal      bool
	hasShell               bool
	shellVal               bool
	hasWebfetchAllow       bool
	webfetchAllowVal       []string
	hasWebSearch           bool
	webSearchVal           *WebSearch
	hasApproveModel        bool
	approveModelVal        *DecisionModel

	hasSandbox      bool
	sandboxVal      string
	hasSandboxWrite bool
	sandboxWriteVal []string

	hasShellTimeout bool
	shellTimeoutVal int

	hasRetryTimeout bool
	retryTimeoutVal int

	hasGitSign bool
	gitSignVal string

	hasCommits bool
	commitsVal bool

	hasSecretFilesAdd    bool
	secretFilesAddVal    []string
	hasSecretFilesExempt bool
	secretFilesExemptVal []string

	hasEnvAllow bool
	envAllowVal []string

	hasAutoApprove bool
	autoApproveVal []string

	hasEnvSet bool
	envSetVal map[string]string

	hasSystemPrompt bool
	systemPromptVal string

	hasConsultModels bool
	consultModelsVal map[string]string
}

// defaultSandbox is what `sandbox` means when a config does not say.
//
// On by default, because a protection nobody turns on protects nobody, and
// because this one costs nothing to run under: reads and execution are
// untouched. A user who needs it off writes `sandbox = ""`, which is a
// deliberate, visible, greppable act.
//
// A config can express the same rule itself — `sandbox = "landlock" if
// platform.system == "Linux" else ""` — which is the example the platform
// object was added for.
func defaultSandbox() string {
	if runtime.GOOS == "linux" {
		return SandboxLandlock
	}
	return ""
}

// shellTimeoutSeconds maps the config's encoding onto the coder's.
//
// A config says `shell_timeout = 0` to mean "no limit", while the coder's zero
// value has to mean "unset, use the default" — every other numeric setting works
// that way and a Coder built in a test should not silently run without one. The
// two zeroes mean opposite things, so the translation happens here, once, rather
// than being carried as a second boolean field to every reader.
func shellTimeoutSeconds(n int) int {
	if n == 0 {
		return -1
	}
	return n
}

// ValidEnvAllowName reports whether s is acceptable as an env_allow entry:
// a single non-empty word with no "=" (values always come from the real
// environment) and no quoting characters — the config and the /env command
// share this rule, and neither does shell-style unquoting, so a quoted string
// must fail rather than become a name with literal quotes in it.
func ValidEnvAllowName(s string) bool {
	return s != "" && !strings.ContainsAny(s, `="' `)
}

// parsePositiveInt reads a Starlark int that must be at least 1.
// parseNonNegativeInt is parsePositiveInt where zero carries a meaning of its
// own — `shell_timeout = 0` asks for no limit rather than an instant one.
func parseNonNegativeInt(path, name string, v starlark.Value) (int, error) {
	iv, ok := v.(starlark.Int)
	if !ok {
		return 0, fmt.Errorf("%s: `%s` must be a non-negative integer, got %s", path, name, v.Type())
	}
	n, ok := iv.Int64()
	if !ok {
		return 0, fmt.Errorf("%s: `%s` is out of range", path, name)
	}
	if n < 0 {
		return 0, fmt.Errorf("%s: `%s` must not be negative, got %d", path, name, n)
	}
	return int(n), nil
}

func parsePositiveInt(path, name string, v starlark.Value) (int, error) {
	iv, ok := v.(starlark.Int)
	if !ok {
		return 0, fmt.Errorf("%s: `%s` must be a positive integer, got %s", path, name, v.Type())
	}
	n, ok := iv.Int64()
	if !ok {
		return 0, fmt.Errorf("%s: `%s` is out of range", path, name)
	}
	if n < 1 {
		return 0, fmt.Errorf("%s: `%s` must be at least 1, got %d", path, name, n)
	}
	return int(n), nil
}

// parseReasoningDisplay reads `reasoning_display`: "full", a line count, or
// "off". Zero lines is "off" — the number says it plainly enough.
//
// A count and a word share one setting because they answer one question — how
// much thinking to show — and splitting them into two keys would let a config
// say "off" and "12" at once.
func parseReasoningDisplay(path string, v starlark.Value) (ReasoningDisplay, error) {
	switch val := v.(type) {
	case starlark.String:
		switch s := string(val); s {
		case "full":
			return ReasoningDisplay{Mode: ReasoningFull}, nil
		case "off":
			return ReasoningDisplay{Mode: ReasoningOff}, nil
		default:
			return ReasoningDisplay{}, fmt.Errorf(
				"%s: `reasoning_display` must be \"full\", a number of lines, or \"off\", got %q", path, s)
		}
	case starlark.Int:
		n, ok := val.Int64()
		if !ok || n > math.MaxInt32 {
			return ReasoningDisplay{}, fmt.Errorf("%s: `reasoning_display` line count is out of range", path)
		}
		if n == 0 {
			// Zero lines is "off" by the plainest reading of the number, so it
			// means that rather than failing to load. A second spelling is worth
			// having when it is the one someone would reach for first.
			return ReasoningDisplay{Mode: ReasoningOff}, nil
		}
		if n < 0 {
			return ReasoningDisplay{}, fmt.Errorf(
				"%s: `reasoning_display` cannot be negative; use 0 or \"off\" to hide the thinking", path)
		}
		return ReasoningDisplay{Mode: ReasoningCapped, Lines: int(n)}, nil
	default:
		return ReasoningDisplay{}, fmt.Errorf(
			"%s: `reasoning_display` must be \"full\", a number of lines, or \"off\", got %s", path, v.Type())
	}
}

// missingConfigError is the very first thing a new user can see, so it carries
// a config they can paste rather than a pointer to one.
//
// It used to say "see doc/config.md", which is a path in the source tree — and
// someone who installed with `go install dbohdan.com/strument/cmd/strument` has
// no source tree. The message named a file they did not have, for a program
// that would not start until they wrote one. Four lines of Starlark is less
// text than the sentence explaining where to find them.
//
// The slug is a real one that works today; `strument model-config` fills in
// context, output limits, and pricing for any other, and it runs before a
// config exists, which is exactly when it is needed.
func missingConfigError(userPath string) error {
	//nolint:revive,staticcheck // error-strings: this one is the screen a new
	// user reads, not a clause another message wraps. Nothing wraps it — Load
	// returns it, main prints it, the program exits.
	return fmt.Errorf(`no configuration file yet.

Strument has no model database and assumes nothing about which models you have,
so it needs a config before it will start. Write this to
%s:

    openrouter = provider("openrouter", api_key=env("OPENROUTER_API_KEY"))

    models = {"mimo": model(openrouter, "xiaomi/mimo-v2.5", context=1050000)}
    default = "mimo"

then export OPENROUTER_API_KEY and run strument again.

"strument model-config <slug>" prints a fuller block — context, output limit,
pricing — for any OpenRouter model, and it works before a config exists.
The full reference is %s.`,
		userPath, DocsURL+"/blob/master/doc/config.md")
}

// DocsURL is the documentation's home for someone who installed the binary and
// has no source tree to read it from.
const DocsURL = "https://github.com/dbohdan/strument"

// Load runs the config pipeline: user config, gated project
// config, whole-key merge, validation.
func Load(opts Options) (*Config, error) {
	warn := opts.Warn
	if warn == nil {
		warn = func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, format+"\n", args...)
		}
	}
	lookup := opts.LookupEnv
	if lookup == nil {
		lookup = os.LookupEnv
	}
	env := envResolver{lookup: lookup, onMissing: opts.OnMissingEnv}

	userPath := opts.UserConfigPath
	named := userPath != ""
	if !named {
		var err error
		if userPath, err = DefaultUserConfigPath(); err != nil {
			return nil, err
		}
	}

	// 1. User config — always trusted (the trust root).
	userSrc, err := os.ReadFile(userPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// A path someone named is a path they expected to exist: a typo,
			// not a first run, so not the first-run screen.
			if named {
				return nil, fmt.Errorf("config file %s does not exist", userPath)
			}
			return nil, missingConfigError(userPath)
		}
		return nil, err
	}
	user, err := execConfig(userPath, userSrc, env, opts.ProjectRoot)
	if err != nil {
		return nil, err
	}

	// 2-3. Project config — inert unless trusted.
	var project *fileGlobals
	if opts.ProjectRoot != "" {
		projPath, err := FindProjectConfig(opts.ProjectRoot)
		if err != nil {
			return nil, err
		}
		// FindProjectConfig has already stat'd, so a read error here is a real
		// one — a permission change or a race — and is not the absent case.
		if projSrc, err := readProjectConfig(projPath); err == nil && projPath != "" {
			absPath, err := filepath.Abs(projPath)
			if err != nil {
				return nil, err
			}
			tsPath := opts.TrustStorePath
			if tsPath == "" {
				if tsPath, err = DefaultTrustStorePath(); err != nil {
					return nil, err
				}
			}
			ts, err := OpenTrustStore(tsPath)
			if err != nil {
				return nil, err
			}
			if ts.IsTrusted(absPath, projSrc) {
				if project, err = execConfig(projPath, projSrc, env, opts.ProjectRoot); err != nil {
					return nil, err
				}
			} else {
				// One message, two lines: the fact and the remedy. Warn's
				// implementation adds the harness prefix and indents what
				// follows, so this must not carry either.
				warn("ignoring the untrusted project config %s\n%s", projPath, TrustAdviceFor(1, false))
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}

	// 4. Merge: models whole-key, project wins; default project-over-user.
	// The sandbox is on by default where it can be, and the default is set
	// here rather than at the point of use so `strument model-config` and any
	// other reader sees the same answer the session will act on.
	cfg := &Config{Models: map[string]*Model{}, Sandbox: defaultSandbox()}
	maps.Copy(cfg.Models, user.models)
	if user.hasDefault {
		cfg.Default = user.defaultVal
	}
	if user.hasProxy {
		cfg.Proxy = user.proxyVal
	}
	if user.hasScraper {
		cfg.Scraper = user.scraperVal
	}
	if user.hasCheck {
		cfg.Check = user.checkVal
	}
	if user.hasCheckAuto {
		cfg.CheckAuto = user.checkAutoVal
	}
	if user.hasReasoningDisplay {
		cfg.ReasoningDisplay = user.reasoningDisplayVal
	}
	if user.hasMaxSteps {
		cfg.MaxSteps = user.maxStepsVal
	}
	if user.hasMaxUndoTurns {
		cfg.MaxUndoTurns = user.maxUndoTurnsVal
	}
	if user.hasMaxErrorReflections {
		cfg.MaxErrorReflections = user.maxErrorReflectionsVal
	}
	if user.hasWebfetchAllow {
		cfg.WebfetchAllow = user.webfetchAllowVal
	}
	if user.hasApproveModel {
		cfg.ApproveModel = user.approveModelVal
	}
	if user.hasWebSearch {
		cfg.WebSearch = user.webSearchVal
	}
	if user.hasLoopDetection {
		cfg.NoLoopDetection = !user.loopDetectionVal
	}
	if user.hasLanguageParser {
		cfg.NoLanguageParser = !user.languageParserVal
	}
	if user.hasShell {
		cfg.NoShell = !user.shellVal
	}
	if user.hasSandbox {
		cfg.Sandbox = user.sandboxVal
	}
	if user.hasSandboxWrite {
		cfg.SandboxWrite = user.sandboxWriteVal
	}
	if user.hasShellTimeout {
		cfg.ShellTimeout = shellTimeoutSeconds(user.shellTimeoutVal)
	}
	if user.hasRetryTimeout {
		cfg.RetryTimeout = user.retryTimeoutVal
	}
	if user.hasGitSign {
		cfg.GitSign = user.gitSignVal
	}
	if user.hasCommits {
		cfg.NoCommits = !user.commitsVal
	}
	if user.hasEnvAllow {
		cfg.EnvAllow = user.envAllowVal
	}
	if user.hasSecretFilesAdd {
		cfg.SecretFilesAdd = user.secretFilesAddVal
	}
	if user.hasSecretFilesExempt {
		cfg.SecretFilesExempt = user.secretFilesExemptVal
	}
	if user.hasAutoApprove {
		cfg.AutoApprove = user.autoApproveVal
	}
	if user.hasEnvSet {
		cfg.EnvSet = user.envSetVal
	}
	if user.hasSystemPrompt {
		cfg.SystemPrompt = user.systemPromptVal
	}
	if user.hasConsultModels {
		cfg.ConsultModels = user.consultModelsVal
	}
	if project != nil {
		maps.Copy(cfg.Models, project.models)
		if project.hasDefault {
			cfg.Default = project.defaultVal
		}
		if project.hasProxy {
			cfg.Proxy = project.proxyVal
		}
		if project.hasScraper {
			cfg.Scraper = project.scraperVal
		}
		if project.hasCheck {
			// Whole-value, like every other key a project can set. It used to
			// merge per key, which let a project override one check or add its
			// own without restating the rest — but merging has no way to
			// *remove*, so a user whose config said `check = project_checks()`
			// could not drop one of those in a project that did not want it.
			//
			// The alternatives were worse. A delete marker adds a second
			// meaning for a value. Predefining the user's `check` in the
			// project's namespace would make a committed, shared file mean
			// different things on different machines, and would give it read
			// access to the user's settings it has never had. Restating
			// `project_checks()` is one call, and the file then says what it
			// does without reference to anything the reader cannot see.
			cfg.Check = project.checkVal
		}
		if project.hasCheckAuto {
			// Whole-value, unlike check: this is one ordered decision about what
			// runs unattended, and merging two such lists element-wise would give
			// an order nobody wrote.
			cfg.CheckAuto = project.checkAutoVal
		}
		if project.hasReasoningDisplay {
			cfg.ReasoningDisplay = project.reasoningDisplayVal
		}
		if project.hasMaxSteps {
			cfg.MaxSteps = project.maxStepsVal
		}
		if project.hasMaxUndoTurns {
			cfg.MaxUndoTurns = project.maxUndoTurnsVal
		}
		if project.hasMaxErrorReflections {
			cfg.MaxErrorReflections = project.maxErrorReflectionsVal
		}
		// Whole-value like env_allow and for the same reason: this is one
		// decision about which hosts stop being asked about, and a project must
		// be able to narrow what the user's config widened. The trust gate is
		// what makes a project's entry the user's own decision.
		if project.hasWebfetchAllow {
			cfg.WebfetchAllow = project.webfetchAllowVal
		}
		// A trusted project may point search at its own instance, or unset it.
		if project.hasWebSearch {
			cfg.WebSearch = project.webSearchVal
		}
		if project.hasLoopDetection {
			cfg.NoLoopDetection = !project.loopDetectionVal
		}
		if project.hasLanguageParser {
			cfg.NoLanguageParser = !project.languageParserVal
		}
		if project.hasShell {
			cfg.NoShell = !project.shellVal
		}
		if project.hasSandbox {
			cfg.Sandbox = project.sandboxVal
		}
		if project.hasSandboxWrite {
			cfg.SandboxWrite = project.sandboxWriteVal
		}
		if project.hasShellTimeout {
			cfg.ShellTimeout = shellTimeoutSeconds(project.shellTimeoutVal)
		}
		if project.hasRetryTimeout {
			cfg.RetryTimeout = project.retryTimeoutVal
		}
		if project.hasGitSign {
			cfg.GitSign = project.gitSignVal
		}
		if project.hasCommits {
			cfg.NoCommits = !project.commitsVal
		}
		// Whole-value like check_auto, not per-element: this is one decision
		// about what the model's commands may see, and a project's word must be
		// able to narrow what the user's config widened — merging the two lists
		// could only ever widen.
		if project.hasEnvAllow {
			cfg.EnvAllow = project.envAllowVal
		}
		// The one list a project extends rather than replaces, because it is a
		// denylist: replacing it could only ever widen what the model may read.
		// For the same reason a project may not exempt anything. Trust is
		// content-hashed, but a README injection that talks the model into
		// reading ~/.aws/credentials should not be one trusted line away.
		if project.hasSecretFilesAdd {
			cfg.SecretFilesAdd = append(slices.Clone(cfg.SecretFilesAdd), project.secretFilesAddVal...)
		}
		if project.hasSecretFilesExempt {
			return nil, errors.New("the project config sets `secret_files_exempt`, which is for the user config only: " +
				"a project can mark more files secret with `secret_files_add`, but cannot unmark any")
		}
		// Whole-value like env_allow. A trusted project may set which prompts
		// stop being asked about, because trust here is content-hashed: an
		// edited config is untrusted until `strument trust` runs again, so a
		// repository cannot widen this behind the user's back.
		if project.hasAutoApprove {
			cfg.AutoApprove = project.autoApproveVal
		}
		// Under the same trust as auto_approve, which can already grant bash
		// outright: a classifier in front of the prompt is narrower than that.
		// None turns it off again.
		if project.hasApproveModel {
			cfg.ApproveModel = project.approveModelVal
		}
		// Per-entry, unlike env_allow, and for the opposite reason: env_allow is
		// one decision about what the model may see, which a project must be
		// able to narrow wholesale. env_set is a bag of independent settings, so
		// a project naming TZ should not silently drop the user's GOFLAGS.
		if project.hasEnvSet {
			if cfg.EnvSet == nil {
				cfg.EnvSet = map[string]string{}
			}
			maps.Copy(cfg.EnvSet, project.envSetVal)
		}
		// Appended, not replaced: examples are additive teaching, and a
		// project's pair alongside the user's is worth more than either alone.
		// Whole-value, like env_allow: a project's prompt is one decision about
		// how the model reads this repository, and the trust gate is what makes
		// it the user's own decision.
		if project.hasSystemPrompt {
			cfg.SystemPrompt = project.systemPromptVal
		}
		// Whole-value: which models the session may consult is one decision,
		// and a project must be able to offer none. The trust gate makes a
		// project's entry the user's own; the aliases it names are models the
		// merged config already defines, and each consult is still confirmed.
		if project.hasConsultModels {
			cfg.ConsultModels = project.consultModelsVal
		}
	}

	// 5b. Resolve each provider's proxy against the global fallback, once per
	// distinct *Model — aliases and inline side models repeat pointers, and the
	// "direct"->inherit rewrite is not idempotent. "direct" forces a direct
	// connection; an unset provider proxy inherits the global one.
	if cfg.Proxy == "direct" {
		return nil, errors.New("global `proxy` cannot be \"direct\" (leave it unset for no proxy)")
	}
	if _, err := httpx.ProxyTransport(cfg.Proxy); err != nil {
		return nil, fmt.Errorf("global %w", err)
	}
	resolvedProxy := map[*Model]bool{}
	resolveProxy := func(alias string, m *Model) error {
		if m == nil || resolvedProxy[m] {
			return nil
		}
		resolvedProxy[m] = true
		switch m.Provider.Proxy {
		case "direct":
			m.Provider.Proxy = ""
		case "":
			m.Provider.Proxy = cfg.Proxy
		}
		if _, err := httpx.ProxyTransport(m.Provider.Proxy); err != nil {
			return fmt.Errorf("model %q provider %w", alias, err)
		}
		return nil
	}
	// The search backend resolves the same way, because it is the same kind of
	// egress: non-provider, and inheriting the global proxy unless it says
	// otherwise. "direct" matters more here than anywhere else — a self-hosted
	// instance is usually on localhost or the LAN, and a proxy configured for
	// external traffic has no business carrying that request.
	// The decision model resolves the same way: non-provider egress, and
	// usually a local server when it is not the hosted API.
	if am := cfg.ApproveModel; am != nil {
		switch am.Proxy {
		case "direct":
			am.Proxy = ""
		case "":
			am.Proxy = cfg.Proxy
		}
		if _, err := httpx.ProxyTransport(am.Proxy); err != nil {
			return nil, fmt.Errorf("approve_model %w", err)
		}
	}
	if ws := cfg.WebSearch; ws != nil {
		switch ws.Proxy {
		case "direct":
			ws.Proxy = ""
		case "":
			ws.Proxy = cfg.Proxy
		}
		if _, err := httpx.ProxyTransport(ws.Proxy); err != nil {
			return nil, fmt.Errorf("websearch %w", err)
		}
	}
	for alias, m := range cfg.Models {
		if err := resolveProxy(alias, m); err != nil {
			return nil, err
		}
	}

	// 6. Validate.
	if len(cfg.Models) == 0 {
		return nil, errors.New("config declares no models (the `models` dict is empty)")
	}
	if cfg.Default == "" {
		return nil, errors.New("config sets no `default` model alias")
	}
	if _, ok := cfg.Models[cfg.Default]; !ok {
		return nil, fmt.Errorf("default model alias %q is not a key of `models`", cfg.Default)
	}
	// Validated after the merge, since a project may supply the check a user's
	// check_auto names, or vice versa. A typo here would otherwise mean the
	// harness silently runs nothing — the one failure mode this feature
	// exists to prevent.
	for _, name := range cfg.CheckAuto {
		if indexCheck(cfg.Check, name) < 0 {
			known := "none are configured"
			if len(cfg.Check) > 0 {
				known = "configured checks: " + strings.Join(cfg.CheckNames(), ", ")
			}
			return nil, fmt.Errorf("`check_auto` names %q, which is not a `check` entry (%s)", name, known)
		}
	}
	// After the merge too: a project may define the alias a user's
	// consult_models names. An alias that is not a model would be offered to
	// the model and then fail at every call.
	for _, alias := range slices.Sorted(maps.Keys(cfg.ConsultModels)) {
		if _, ok := cfg.Models[alias]; !ok {
			return nil, fmt.Errorf("`consult_models` names %q, which is not a key of `models` (aliases: %s)",
				alias, strings.Join(slices.Sorted(maps.Keys(cfg.Models)), ", "))
		}
	}
	// Adapter, edit_format, and extra_params were validated at
	// construction time by the builtins.

	return cfg, nil
}

// predeclaredGlobals is everything a config file can reach without defining it.
// Factored out of execConfig so the set has one definition and a test can
// evaluate an expression against exactly what a real config sees.
func predeclaredGlobals(env envResolver, root string) starlark.StringDict {
	return starlark.StringDict{
		"provider":       starlark.NewBuiltin("provider", builtinProvider),
		"model":          starlark.NewBuiltin("model", builtinModel),
		"search":         starlark.NewBuiltin("search", builtinSearch),
		"decision_model": starlark.NewBuiltin("decision_model", builtinDecisionModel),
		"env":            builtinEnv(env),
		// The project's root, not the config file's directory, in both configs:
		// a user-level `check = project_checks()` should adapt to whatever
		// project the session opened.
		"project_checks": builtinProjectChecks(root),
		// Read-only facts about the host, so a config can branch on the OS —
		// the sandbox setting is the first thing that needs to.
		"platform": platformValue{},
	}
}

// execConfig executes one Starlark file with the builtins predeclared and
// extracts the required globals.

func execConfig(path string, src []byte, env envResolver, root string) (*fileGlobals, error) {
	return execConfigThread(path, src, env, root, nil)
}

// execConfigThread is execConfig with a hook that can constrain the Starlark
// thread before the file runs. Only the inspection pass uses it, and inspect.go
// says why the limit it sets belongs there rather than on the load path.
func execConfigThread(path string, src []byte, env envResolver, root string,
	setup func(*starlark.Thread),
) (*fileGlobals, error) {
	thread := &starlark.Thread{Name: path}
	if setup != nil {
		setup(thread)
	}
	predeclared := predeclaredGlobals(env, root)
	fileOpts := &syntax.FileOptions{
		Set:             true,
		While:           false,
		TopLevelControl: true,
		GlobalReassign:  false,
		Recursion:       false,
	}
	globals, err := starlark.ExecFileOptions(fileOpts, thread, path, src, predeclared)
	if err != nil {
		var evalErr *starlark.EvalError
		if errors.As(err, &evalErr) {
			return nil, fmt.Errorf("%s: %s", path, evalErr.Backtrace())
		}
		return nil, err
	}

	out := &fileGlobals{models: map[string]*Model{}}

	// Both globals are optional per file; the merged result is validated in
	// Load (a project config may override only `default`, or only aliases).
	if modelsV, ok := globals["models"]; ok {
		dict, ok := modelsV.(*starlark.Dict)
		if !ok {
			return nil, fmt.Errorf("%s: `models` must be a dict, got %s", path, modelsV.Type())
		}
		for k, v := range dict.Entries() {
			alias, ok := starlark.AsString(k)
			if !ok {
				return nil, fmt.Errorf("%s: `models` key %s is not a string", path, k.String())
			}
			mv, ok := v.(*modelValue)
			if !ok {
				return nil, fmt.Errorf("%s: models[%q] is not a model value (got %s)", path, alias, v.Type())
			}
			// A copy, so one model() value under two keys keeps both aliases.
			m := *mv.m
			m.Alias = alias
			out.models[alias] = &m
		}
	}

	if defaultV, ok := globals["default"]; ok {
		s, ok := starlark.AsString(defaultV)
		if !ok {
			return nil, fmt.Errorf("%s: `default` must be a string alias, got %s", path, defaultV.Type())
		}
		out.hasDefault = true
		out.defaultVal = s
	}

	if pv, ok := globals["proxy"]; ok {
		s, ok := starlark.AsString(pv)
		if !ok {
			return nil, fmt.Errorf("%s: `proxy` must be a string URL, got %s", path, pv.Type())
		}
		out.hasProxy = true
		out.proxyVal = s
	}

	if sv, ok := globals["scraper"]; ok {
		list, ok := sv.(*starlark.List)
		if !ok {
			return nil, fmt.Errorf("%s: `scraper` must be a list of strings (argv, with %%s for the URL), got %s", path, sv.Type())
		}
		argv := make([]string, 0, list.Len())
		for i := range list.Len() {
			s, ok := starlark.AsString(list.Index(i))
			if !ok {
				return nil, fmt.Errorf("%s: `scraper`[%d] must be a string, got %s", path, i, list.Index(i).Type())
			}
			argv = append(argv, s)
		}
		if len(argv) == 0 {
			return nil, fmt.Errorf("%s: `scraper` must not be empty", path)
		}
		out.hasScraper = true
		out.scraperVal = argv
	}

	if rv, ok := globals["reasoning_display"]; ok {
		d, err := parseReasoningDisplay(path, rv)
		if err != nil {
			return nil, err
		}
		out.hasReasoningDisplay = true
		out.reasoningDisplayVal = d
	}

	if vv, ok := globals["check"]; ok {
		checks, err := parseChecks(path, vv)
		if err != nil {
			return nil, err
		}
		out.hasCheck = true
		out.checkVal = checks
	}

	if av, ok := globals["check_auto"]; ok {
		list, ok := av.(*starlark.List)
		if !ok {
			return nil, fmt.Errorf(
				"%s: `check_auto` must be a list of check names from `check`, got %s", path, av.Type())
		}
		names := make([]string, 0, list.Len())
		for i := range list.Len() {
			s, ok := starlark.AsString(list.Index(i))
			if !ok {
				return nil, fmt.Errorf("%s: `check_auto`[%d] must be a string, got %s", path, i, list.Index(i).Type())
			}
			names = append(names, s)
		}
		out.hasCheckAuto = true
		out.checkAutoVal = names
	}

	if ms, ok := globals["max_steps"]; ok {
		n, err := parsePositiveInt(path, "max_steps", ms)
		if err != nil {
			return nil, err
		}
		out.hasMaxSteps = true
		out.maxStepsVal = n
	}

	if ut, ok := globals["max_undo_turns"]; ok {
		n, err := parsePositiveInt(path, "max_undo_turns", ut)
		if err != nil {
			return nil, err
		}
		out.hasMaxUndoTurns = true
		out.maxUndoTurnsVal = n
	}

	if er, ok := globals["max_error_reflections"]; ok {
		n, err := parsePositiveInt(path, "max_error_reflections", er)
		if err != nil {
			return nil, err
		}
		out.hasMaxErrorReflections = true
		out.maxErrorReflectionsVal = n
	}

	if wa, ok := globals["webfetch_allow"]; ok {
		list, ok := wa.(*starlark.List)
		if !ok {
			return nil, fmt.Errorf(
				"%s: `webfetch_allow` must be a list of hosts, got %s", path, wa.Type())
		}
		origins := make([]string, 0, list.Len())
		for i := range list.Len() {
			str, ok := starlark.AsString(list.Index(i))
			if !ok {
				return nil, fmt.Errorf("%s: `webfetch_allow`[%d] must be a string, got %s", path, i, list.Index(i).Type())
			}
			// Refused at load rather than left to silently never match. An
			// entry is an origin, so a URL written here is a typo with a
			// plausible-looking shape — the worst kind.
			if !origin.ValidEntry(str) {
				return nil, fmt.Errorf(
					"%s: `webfetch_allow`[%d] is %q, which is not a host or host:port — "+
						"write \"docs.python.org\" or \"localhost:3000\", with no scheme and no path", path, i, str)
			}
			origins = append(origins, str)
		}
		out.hasWebfetchAllow = true
		out.webfetchAllowVal = origins
	}

	if ws, ok := globals["websearch"]; ok {
		// None is how a project config turns search off again, which it can
		// only do because it had to be trusted to be read at all.
		if ws == starlark.None {
			out.hasWebSearch = true
			out.webSearchVal = nil
		} else {
			sv, ok := ws.(*searchValue)
			if !ok {
				return nil, fmt.Errorf(
					"%s: `websearch` must be a search() value, got %s — write "+
						"websearch = search(\"searxng\", url=\"http://localhost:8888\")", path, ws.Type())
			}
			cp := sv.s
			out.hasWebSearch = true
			out.webSearchVal = &cp
		}
	}

	if am, ok := globals["approve_model"]; ok {
		if am == starlark.None {
			out.hasApproveModel = true
			out.approveModelVal = nil
		} else {
			dv, ok := am.(*decisionModelValue)
			if !ok {
				return nil, fmt.Errorf(
					"%s: `approve_model` must be a decision_model() value, got %s — write "+
						"approve_model = decision_model(\"systemone\", \"laya\", "+
						"url=\"http://localhost:11435/v1/systemone\")", path, am.Type())
			}
			cp := dv.d
			out.hasApproveModel = true
			out.approveModelVal = &cp
		}
	}

	// auto_commits is refused by name: it used to mean "every turn that
	// changes a file ends in a commit", and a config that still says
	// auto_commits = True would otherwise be read as asking for something
	// Strument no longer does.
	if _, ok := globals["auto_commits"]; ok {
		return nil, fmt.Errorf("%s: `auto_commits` has been replaced by `commits`: a turn no longer ends "+
			"in a commit, and `commits` says whether the model may commit with its commit tool", path)
	}
	if ac, ok := globals["commits"]; ok {
		b, ok := ac.(starlark.Bool)
		if !ok {
			return nil, fmt.Errorf("%s: `commits` must be a boolean, got %s", path, ac.Type())
		}
		out.hasCommits = true
		out.commitsVal = bool(b)
	}

	// compaction chose between rolling and a side model's summary. The summary
	// went with the side model, and a setting with one value says nothing.
	if _, ok := globals["compaction"]; ok {
		return nil, fmt.Errorf("%s: `compaction` has been removed: a long history always drops its "+
			"oldest turns, keeping what the user said in them; drop the setting", path)
	}

	if sh, ok := globals["shell"]; ok {
		b, ok := sh.(starlark.Bool)
		if !ok {
			return nil, fmt.Errorf("%s: `shell` must be a boolean, got %s", path, sh.Type())
		}
		out.hasShell = true
		out.shellVal = bool(b)
	}

	if ld, ok := globals["loop_detection"]; ok {
		b, ok := ld.(starlark.Bool)
		if !ok {
			return nil, fmt.Errorf("%s: `loop_detection` must be a boolean, got %s", path, ld.Type())
		}
		out.hasLoopDetection = true
		out.loopDetectionVal = bool(b)
	}

	if lp, ok := globals["language_parser"]; ok {
		b, ok := lp.(starlark.Bool)
		if !ok {
			return nil, fmt.Errorf("%s: `language_parser` must be a boolean, got %s", path, lp.Type())
		}
		out.hasLanguageParser = true
		out.languageParserVal = bool(b)
	}

	if sv, ok := globals["sandbox"]; ok {
		name, ok := starlark.AsString(sv)
		if !ok {
			return nil, fmt.Errorf("%s: `sandbox` must be a string, got %s", path, sv.Type())
		}
		// An unknown value is refused rather than ignored. The whole point of
		// this setting is that the user knows whether they are sandboxed, and a
		// typo that silently disabled it would be the worst possible outcome.
		if name != "" && name != SandboxLandlock {
			return nil, fmt.Errorf(
				"%s: `sandbox` must be %q or \"\" (off), got %q", path, SandboxLandlock, name)
		}
		out.hasSandbox = true
		out.sandboxVal = name
	}

	// `allow_write` is the current name; `sandbox_write` is a deprecated
	// alias. Both spellings in one file union into a single logical value, and
	// either one setting it marks the value as present — so an empty list in a
	// project config is a real replacement, not "no value" that inherits the
	// user's list. They are never merged independently across the user and
	// project layers: the whole-value merge below decides between the two.
	var writePaths []string
	writeSet := false
	for _, key := range []string{"allow_write", "sandbox_write"} {
		wv, ok := globals[key]
		if !ok {
			continue
		}
		list, ok := wv.(*starlark.List)
		if !ok {
			return nil, fmt.Errorf("%s: `%s` must be a list of paths, got %s", path, key, wv.Type())
		}
		for i := range list.Len() {
			str, ok := starlark.AsString(list.Index(i))
			if !ok {
				return nil, fmt.Errorf("%s: `%s`[%d] must be a string, got %s", path, key, i, list.Index(i).Type())
			}
			if !filepath.IsAbs(str) {
				return nil, fmt.Errorf(
					"%s: `%s`[%d] must be an absolute path, got %q — a relative path would depend on where Strument was started", path, key, i, str)
			}
			if !slices.Contains(writePaths, str) {
				writePaths = append(writePaths, str)
			}
		}
		writeSet = true
	}
	if writeSet {
		out.hasSandboxWrite = true
		out.sandboxWriteVal = writePaths
	}

	if st, ok := globals["shell_timeout"]; ok {
		// Not parsePositiveInt: zero is meaningful here, and means "no limit".
		n, err := parseNonNegativeInt(path, "shell_timeout", st)
		if err != nil {
			return nil, err
		}
		out.hasShellTimeout = true
		out.shellTimeoutVal = n
	}

	if rt, ok := globals["retry_timeout"]; ok {
		// Positive: a zero would mean giving up on the first transient error,
		// which a config can want but should not get by accident.
		n, err := parsePositiveInt(path, "retry_timeout", rt)
		if err != nil {
			return nil, err
		}
		out.hasRetryTimeout = true
		out.retryTimeoutVal = n
	}

	if gs, ok := globals["git_sign"]; ok {
		switch v := gs.(type) {
		case starlark.Bool:
			out.hasGitSign = true
			if bool(v) {
				out.gitSignVal = "-S"
			}
		case starlark.String:
			// A key-id string becomes `-S<keyid>`, e.g. git_sign = "ABC123"
			// -> -SABC123. An empty string is an explicit "unsigned", so it
			// overrides a project or user setting rather than being ignored.
			out.hasGitSign = true
			if s := string(v); s != "" {
				out.gitSignVal = "-S" + s
			}
		default:
			return nil, fmt.Errorf(
				"%s: `git_sign` must be a boolean or a key-id string, got %s", path, gs.Type())
		}
	}

	if aa, ok := globals["auto_approve"]; ok {
		list, ok := aa.(*starlark.List)
		if !ok {
			return nil, fmt.Errorf(
				"%s: `auto_approve` must be a list of prompt names, got %s", path, aa.Type())
		}
		names := make([]string, 0, list.Len())
		for i := range list.Len() {
			str, ok := starlark.AsString(list.Index(i))
			if !ok {
				return nil, fmt.Errorf("%s: `auto_approve`[%d] must be a string, got %s",
					path, i, list.Index(i).Type())
			}
			names = append(names, str)
		}
		// Validated here rather than carried as strings, so a misspelling is a
		// load error naming what would have worked instead of a permission
		// that silently never applies -- which reads exactly like the prompt
		// being asked for a reason.
		if _, err := ParseGrants("auto_approve", names); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		out.hasAutoApprove = true
		out.autoApproveVal = names
	}

	for _, key := range []struct {
		name string
		has  *bool
		val  *[]string
	}{
		{"secret_files_add", &out.hasSecretFilesAdd, &out.secretFilesAddVal},
		{"secret_files_exempt", &out.hasSecretFilesExempt, &out.secretFilesExemptVal},
	} {
		v, ok := globals[key.name]
		if !ok {
			continue
		}
		list, ok := v.(*starlark.List)
		if !ok {
			return nil, fmt.Errorf("%s: `%s` must be a list of gitignore-style patterns, got %s", path, key.name, v.Type())
		}
		pats := make([]string, 0, list.Len())
		for i := range list.Len() {
			s, ok := starlark.AsString(list.Index(i))
			if !ok {
				return nil, fmt.Errorf("%s: `%s`[%d] must be a string, got %s", path, key.name, i, list.Index(i).Type())
			}
			pats = append(pats, s)
		}
		if err := secretfile.Validate(pats); err != nil {
			return nil, fmt.Errorf("%s: `%s`: %w", path, key.name, err)
		}
		*key.has = true
		*key.val = pats
	}

	if ea, ok := globals["env_allow"]; ok {
		list, ok := ea.(*starlark.List)
		if !ok {
			return nil, fmt.Errorf(
				"%s: `env_allow` must be a list of environment variable names, got %s", path, ea.Type())
		}
		names := make([]string, 0, list.Len())
		for i := range list.Len() {
			s, ok := starlark.AsString(list.Index(i))
			if !ok {
				return nil, fmt.Errorf("%s: `env_allow`[%d] must be a string, got %s", path, i, list.Index(i).Type())
			}
			if !ValidEnvAllowName(s) {
				return nil, fmt.Errorf("%s: `env_allow`[%d] is not an environment variable name", path, i)
			}
			names = append(names, s)
		}
		out.hasEnvAllow = true
		out.envAllowVal = names
	}

	if es, ok := globals["env_set"]; ok {
		dict, ok := es.(*starlark.Dict)
		if !ok {
			return nil, fmt.Errorf(
				"%s: `env_set` must be a dict of environment variable names to values, got %s", path, es.Type())
		}
		vals := make(map[string]string, dict.Len())
		for _, item := range dict.Items() {
			name, ok := starlark.AsString(item[0])
			if !ok {
				return nil, fmt.Errorf("%s: `env_set` keys must be strings, got %s", path, item[0].Type())
			}
			if !ValidEnvAllowName(name) {
				return nil, fmt.Errorf("%s: `env_set` key %q is not an environment variable name", path, name)
			}
			val, ok := starlark.AsString(item[1])
			if !ok {
				return nil, fmt.Errorf(
					"%s: `env_set[%q]` must be a string, got %s — read one from the environment with env(%q) "+
						"rather than writing a value here", path, name, item[1].Type(), name)
			}
			vals[name] = val
		}
		out.hasEnvSet = true
		out.envSetVal = vals
	}

	// The template engine went, and with it the keys that fed it. Each is
	// refused by name rather than ignored, because a config that still sets
	// one is asking for an effect it would silently stop getting.
	removedPromptKeys := map[string]string{
		"prompt_code": "it is now `system_prompt`, which takes the prompt verbatim: " +
			"there are no {placeholders}, and the platform facts follow it on their own",
		"prompt_system_prefix": "write the whole prompt in `system_prompt`, or put a " +
			"project's standing rules in AGENTS.md, which the model is asked to read",
		"chat_language": "the model replies in the language you write to it in; " +
			"to insist on one, say so in `system_prompt`",
	}
	for _, name := range slices.Sorted(maps.Keys(removedPromptKeys)) {
		why := removedPromptKeys[name]
		if _, ok := globals[name]; ok {
			return nil, fmt.Errorf("%s: `%s` has been removed: %s", path, name, why)
		}
	}
	if v, ok := globals["system_prompt"]; ok {
		s, ok := starlark.AsString(v)
		if !ok {
			return nil, fmt.Errorf("%s: `system_prompt` must be a string, got %s", path, v.Type())
		}
		out.hasSystemPrompt = true
		out.systemPromptVal = s
	}

	if v, ok := globals["consult_models"]; ok {
		vals, err := parseConsultModels(path, v)
		if err != nil {
			return nil, err
		}
		out.hasConsultModels = true
		out.consultModelsVal = vals
	}

	return out, nil
}

// parseConsultModels decodes `consult_models`: model alias -> what to consult
// it for. The purpose is required, because it is the only thing the model
// choosing a consult has to go on; an alias alone says which model, not when.
func parseConsultModels(path string, v starlark.Value) (map[string]string, error) {
	dict, ok := v.(*starlark.Dict)
	if !ok {
		return nil, fmt.Errorf(
			"%s: `consult_models` must be a dict of model aliases to what to consult them for, got %s",
			path, v.Type())
	}
	vals := make(map[string]string, dict.Len())
	for _, item := range dict.Items() {
		alias, ok := starlark.AsString(item[0])
		if !ok {
			return nil, fmt.Errorf("%s: `consult_models` keys must be model aliases, got %s", path, item[0].Type())
		}
		purpose, ok := starlark.AsString(item[1])
		if !ok {
			return nil, fmt.Errorf("%s: `consult_models[%q]` must be a string saying what to consult it for, got %s",
				path, alias, item[1].Type())
		}
		purpose = strings.TrimSpace(purpose)
		if purpose == "" {
			return nil, fmt.Errorf("%s: `consult_models[%q]` is empty: say what to consult it for, "+
				"such as \"documentation and user-facing prose\"", path, alias)
		}
		vals[alias] = purpose
	}
	return vals, nil
}

// parseChecks decodes the top-level `check` dict: check name -> argv. Starlark
// dicts iterate in insertion order, so the declared order is preserved and
// meaningful — a bare check run stops at the first failure, so fast checks go
// first.
func parseChecks(path string, v starlark.Value) ([]Check, error) {
	dict, ok := v.(*starlark.Dict)
	if !ok {
		return nil, fmt.Errorf(
			"%s: `check` must be a dict of name -> argv list, e.g. {\"test\": [\"go\", \"test\", \"./...\"]}, got %s",
			path, v.Type())
	}
	checks := make([]Check, 0, dict.Len())
	for _, item := range dict.Items() {
		name, ok := starlark.AsString(item[0])
		if !ok {
			return nil, fmt.Errorf("%s: `check` keys must be strings, got %s", path, item[0].Type())
		}
		if strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("%s: `check` has an empty check name", path)
		}
		list, ok := item[1].(*starlark.List)
		if !ok {
			return nil, fmt.Errorf("%s: `check[%q]` must be a list of strings (argv), got %s", path, name, item[1].Type())
		}
		argv := make([]string, 0, list.Len())
		for i := range list.Len() {
			s, ok := starlark.AsString(list.Index(i))
			if !ok {
				return nil, fmt.Errorf("%s: `check[%q]`[%d] must be a string, got %s", path, name, i, list.Index(i).Type())
			}
			argv = append(argv, s)
		}
		if len(argv) == 0 {
			return nil, fmt.Errorf("%s: `check[%q]` must not be empty", path, name)
		}
		checks = append(checks, Check{Name: name, Argv: argv})
	}
	return checks, nil
}

// TrustProject computes the project config's multihash and records it in
// the trust store; the `strument trust` command calls this.
//
// A project with no config returns ("", nil) rather than an error. That used to
// be a failure, and stopped being one when a project could carry skills and no
// config.star: `strument trust` is a command about a project, not about one
// file, so having nothing of one kind to trust is not a reason to refuse.
// A project carrying both config forms is refused here for the same reason the
// load path refuses it: trusting one of two candidates would grant authority to
// a file that may not be the one that runs.
func TrustProject(projectRoot, trustStorePath string) (string, error) {
	projPath, err := FindProjectConfig(projectRoot)
	if err != nil || projPath == "" {
		return "", err
	}
	if err := TrustFiles([]string{projPath}, trustStorePath); err != nil {
		return "", err
	}
	return filepath.Abs(projPath)
}

// TrustFiles records each path's current content in the trust store, so a
// later read of that exact content is trusted and an edited one is not.
//
// The store is keyed by absolute path and knows nothing about what a file is
// for, which is why config and skills share it rather than needing a second
// store or a second command: a repository's config and its skills come from
// the same author, so they are one trust decision.
func TrustFiles(paths []string, trustStorePath string) error {
	if len(paths) == 0 {
		return nil
	}
	if trustStorePath == "" {
		var err error
		if trustStorePath, err = DefaultTrustStorePath(); err != nil {
			return err
		}
	}
	ts, err := OpenTrustStore(trustStorePath)
	if err != nil {
		return err
	}
	for _, p := range paths {
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return err
		}
		if err := ts.Trust(abs, src); err != nil {
			return err
		}
	}
	return nil
}
