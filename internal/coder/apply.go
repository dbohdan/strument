package coder

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"dbohdan.com/strument/internal/workspace"
)

// writePlan is a batch of file writes to apply as one unit: the final content
// of each touched path, plus first-touch order so application is deterministic.
//
// This used to be editblock.PlanResult. Planning moved out of editblock with the
// text formats: with a typed path argument there is nothing to parse and nothing
// to re-attribute, so what remains is just the batch itself.
type writePlan struct {
	Writes     map[string]string
	WriteOrder []string
}

// diskReader reads current file contents for the edit planner.
//
// An absolute path is read as itself, not joined onto the root. The overlay's
// own writes go through fullPath, which already keeps absolute paths straight
// — but this reader joined them, so an *edit* (as opposed to a create) of an
// out-of-root absolute path read "<root>/tmp/..." from a shadow tree that
// did not exist, planned against "file missing", and the write would have
// replaced the real file's contents wholesale while reporting success.
// Found the same day the temp-dir carve-out made absolute out-of-root paths
// reachable at all; the same defect was live for pinned files before that.
type diskReader struct{ root string }

func (d diskReader) ReadFile(rel string) (string, bool) {
	full := rel
	if !filepath.IsAbs(rel) {
		full = filepath.Join(d.root, filepath.FromSlash(rel))
	}
	data, err := os.ReadFile(filepath.Clean(full))
	if err != nil {
		return "", false
	}
	return string(data), true
}

// underWriteRoot reports whether abs falls under one of the session's extra
// writable roots (allow_write). The resolved target decides: a link inside a
// granted root pointing outside it must not widen the grant. The .git and
// secret-shaped refusals have already run on the caller's spelling in
// unsafePath; .git is repeated on the resolved name here, because a path that
// resolves to .git/config through an innocuously named link has no .git
// segment in the raw string.
func (c *Coder) underWriteRoot(abs string) bool {
	// Compare the RESOLVED target against the resolved root, not the caller's
	// spelling: a link inside a granted root pointing outside it has an
	// innocuous raw spelling that filepath.Rel would call contained. The raw
	// .git/secret refusals already ran in unsafePath; repeat .git on the
	// resolved name, which can carry a .git segment the raw one did not.
	resolved := workspace.ResolveSymlinks(filepath.Clean(filepath.FromSlash(abs)))
	if workspace.UnderGitDir(filepath.ToSlash(resolved)) {
		return false
	}
	for _, root := range c.WriteRoots {
		r := workspace.ResolveSymlinks(root)
		rel, err := filepath.Rel(r, resolved)
		if err == nil && !workspace.EscapesRoot(rel) {
			return true
		}
	}
	return false
}

// unsafePath rejects absolute paths, traversal outside the root, and
// symlink escapes — except for files the user explicitly added to the chat,
// which are sanctioned targets wherever they live, and absolute paths under
// an allow_write root (checked by underWriteRoot).
func (c *Coder) unsafePath(rel string) string {
	if rel == "" {
		return "empty path"
	}
	// The repository's own internals, refused before the pinned exemption for
	// the reason workspace.UnderGitDir gives: a write there is code execution
	// in Strument's own unfiltered git, with no prompt and nothing in the diff.
	// This is the check the read path has always had and this one had not, and
	// it is the same function now rather than a second statement of the rule —
	// the last time these two were kept in step by hand they drifted on the
	// order of the absolute-path test.
	if workspace.UnderGitDir(rel) {
		return "the repository's own .git directory is not project content"
	}
	// A secret-shaped file, before every grant. Writing one is not the whole
	// concern: a failed edit answers with the file's closest lines ("Did you
	// mean to match…"), so an edit the model can send is a read it can make.
	if reason := c.secretReason(rel); reason != "" {
		return reason
	}
	// A file under the platform's standard temporary directory is sanctioned,
	// by absolute path only. The sandbox already grants temp writes to every
	// model-run command, so the model that prepares a scratch file for its
	// build met one boundary through bash and was refused the same ground
	// through edit — the trial that found it (2026-09-code-only) had models
	// wanting scripts and fixtures outside the tree they were exploring. The
	// grant matches the sandbox's own tempDirs rule rather than inventing a
	// second list.
	//
	// Absolute only, deliberately. A relative path that traverses out of the
	// root into temp would still be refused below, so "../.." stays a hole
	// nowhere opens; and temp has no pinned-file honesty problem — /tmp/x is
	// the name, and fullPath already passes absolute paths through untouched.
	// The raw .git check above stays first, so a temp path that resolves
	// inside a cloned repository's .git is still refused.
	if filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "\\") {
		clean := filepath.Clean(filepath.FromSlash(rel))
		if workspace.UnderTempDir(clean) {
			return ""
		}
		// allow_write roots are peers of the project root for the write
		// decision. The raw .git/secret refusals above ran on rel; the
		// helper repeats them on the resolved target, and refuses a link
		// escaping a granted root. Relative paths never reach this branch,
		// so "../.." cannot be used to climb into a granted root.
		if c.underWriteRoot(clean) {
			return ""
		}
	}
	// An absolute path the model sends is resolved to its root-relative form
	// and the rest of the checks run on that, the same normalization contain()
	// (workspace) does on the read side — the two are documented as mirrors and
	// had drifted once already, on the order of the absolute-path test. Resolve
	// first, refuse second: the refusal must see the file the kernel would
	// open, not the string the caller spelled. Small models habitually send
	// absolute paths (Maple-Preview by DeepGrove was the first observed), and
	// refusing the spelling cost a round trip that taught nothing when the file
	// was in scope either way.
	if filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "\\") {
		rootAbs, err := filepath.Abs(c.Root)
		if err != nil {
			return "cannot resolve root"
		}
		resolved := workspace.ResolveSymlinks(filepath.Clean(filepath.FromSlash(rel)))
		// The root is resolved to the same reality as the target before Rel.
		// Comparing a resolved target to an unresolved root makes Rel fail
		// wherever the root's path resolves to a different spelling — macOS's
		// TMPDIR is under /var, a symlink to /private/var, and Windows'
		// EvalSymlinks expands 8.3 short names — and every in-root absolute
		// path was then refused as escaping. The same idiom the symlink check
		// below uses.
		relBack, err := filepath.Rel(workspace.ResolveSymlinks(rootAbs), resolved)
		if err != nil || workspace.EscapesRoot(relBack) {
			return "path escapes the project root"
		}
		// The resolved form is checked too, not only the caller's spelling: a
		// path that resolves to .git/config through a link named anything else
		// arrives here without a .git segment in the raw string.
		if workspace.UnderGitDir(relBack) {
			return "the repository's own .git directory is not project content"
		}
		rel = filepath.ToSlash(relBack)
	}
	// The remaining checks run on the root-relative form, whatever it arrived
	// as. They are the ones that were always here, unchanged.
	full := filepath.Clean(filepath.Join(c.Root, filepath.FromSlash(rel)))
	rootAbs, err := filepath.Abs(c.Root)
	if err != nil {
		return "cannot resolve root"
	}
	relBack, err := filepath.Rel(rootAbs, full)
	if err != nil || workspace.EscapesRoot(relBack) {
		return "path escapes the project root"
	}
	// Symlink escape: compare the fully resolved file and root (resolvePath
	// handles not-yet-created files by resolving the deepest existing ancestor).
	rel2, err := filepath.Rel(workspace.ResolveSymlinks(rootAbs), workspace.ResolveSymlinks(full))
	if err != nil || workspace.EscapesRoot(rel2) {
		return "path resolves outside the project root (symlink escape)"
	}
	return ""
}

// normalizeToolPath rewrites an absolute path that resolves inside the root to
// its root-relative form, and leaves everything else alone.
//
// The edit pipeline keys its overlay, its rollback map, and its result lines on
// the path as given, and its disk reader joins it to the root — all of which
// are written for the relative form the tools' own listings use. Rather than
// teach each of those about two spellings, the absolute one is folded away
// here: the model gets its answer in the same namespace every other tool
// result uses, and the write lands on the file it named. Out-of-root absolute
// paths pass through unchanged, and unsafePath refuses or grants them.
func (c *Coder) normalizeToolPath(p string) string {
	if !filepath.IsAbs(p) && !strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "\\") {
		return p
	}
	rootAbs, err := filepath.Abs(c.Root)
	if err != nil {
		return p
	}
	// ResolveSymlinks on both sides, for the same reason unsafePath does it:
	// a resolved target against an unresolved root makes Rel fail on macOS
	// (/var → /private/var) and Windows (8.3 names), and the fold-away stops.
	relBack, err := filepath.Rel(workspace.ResolveSymlinks(rootAbs), workspace.ResolveSymlinks(filepath.Clean(filepath.FromSlash(p))))
	if err != nil || workspace.EscapesRoot(relBack) {
		return p
	}
	return filepath.ToSlash(relBack)
}

// allowedToEdit decides whether an edit may touch rel. The second return is a
// model-facing reason on refusal, "" otherwise: a call that is skipped answers
// with why, so the model can act on it within the turn instead of re-trying
// the same thing.
//
// It does not ask before creating a file or editing one. The model finds files
// itself, so such a prompt would sit on the common path, and a confirmation
// that always appears is not a safety
// feature — it teaches the user to answer yes without reading it. Scoping it to
// once per file or once per turn only slows that training down.
//
// What guards an edit is everything here that is not a question: path
// containment (unsafePath, checked before this), the turn's snapshot so /undo
// has the exact prior contents, and the diff scrolling past as it happens.
// Review lives in the diff and in being able to undo, not in a y/n the user
// has learned to dismiss.
//
// ignoredEditNote is what an edit to a file git ignores is told, "" for any
// other file. Such an edit used to be refused. Most ignored files are
// generated, so the refusal caught a real mistake — but it did not stop the
// edit, it moved it to bash, with no snapshot, no diff and a prompt instead;
// AGENTS.local.md's exemption was made after exactly that, a model reaching
// for `printf >>`. And git's ignore rules also cover the user's own local
// files — the global excludes, .git/info/exclude, a config.local.json —
// which they may well ask to have changed. So the edit lands, with its
// snapshot and diff, and the note says what a refusal used to imply.
//
// The note used to stop at informing: the change "usually belongs in its
// source; if the user asked for this file, that is fine". Asked to fix a typo
// in a gitignored dist/greet.js, MiMo patched it, passed the warning on, and
// offered to fix the source, in 2 of 10 sessions leaving the source unfixed
// (doc/experiments/2026-11-pared-down). It now borrows the reach clause's
// framing, which is measured: the source is part of the same request, not
// extra work. The last sentence keeps a local file, which has no source,
// from sending the model looking for one.
func (c *Coder) ignoredEditNote(rel string) string {
	if c.Repo == nil || !c.Repo.GitIgnored(rel) || filepath.ToSlash(rel) == AgentsLocalFileName {
		return ""
	}
	c.Out.Warningf("%s is ignored by git: this edit will not be committed.", rel)
	return "Note: git ignores this file, so the change will not be committed. If the file is generated " +
		"from another one, change that source too: it is part of the same request, since the next build " +
		"would undo this edit. Rebuild if you can, to show the change took. If the file belongs to a " +
		"dependency, say so rather than only patching it here. If it is neither, such as a local " +
		"configuration file, nothing more is needed."
}

// newFileMode is what a file Strument creates gets. It matches what git
// checkout writes; the temp-then-rename below cannot consult the umask
// portably, so this is a constant rather than 0o666 &^ umask.
const newFileMode = 0o644

// fullPath is where a relative path actually lives on disk, with symlinks
// resolved.
//
// Resolving matters because writeAtomically renames a temp file into place, and
// a rename replaces the *link* rather than following it: without this, editing
// a symlinked file silently turns the link into a regular file and leaves the
// real file with its old contents — the edit lands nowhere the user was looking.
// unsafePath has already resolved this same path and required it to stay inside
// the project root (or to be a file the user added deliberately), so following
// the link here agrees with the check that already ran.
func (c *Coder) fullPath(rel string) string {
	// Absolute already: leave it alone. unsafePath refuses every absolute path
	// except one naming a file the user pinned, so the only way to get here
	// with one is that carve-out -- and joining it onto the root turned
	// "/tmp/p/window.go" into "<root>/tmp/p/window.go". The write then landed
	// in a shadow tree mirroring the whole absolute path inside the project,
	// the real file kept its old contents, and nothing said so.
	//
	// The same guard absRootPath has always had. contain() spells it
	// filepath.Clean(raw) on its side. This is the third time these three have
	// been found disagreeing about absolute paths, and the first time they
	// agreed on the decision and differed on the destination, which is why it
	// was silent rather than a refusal.
	if filepath.IsAbs(rel) {
		return workspace.ResolveSymlinks(filepath.Clean(filepath.FromSlash(rel)))
	}
	return workspace.ResolveSymlinks(filepath.Join(c.Root, filepath.FromSlash(rel)))
}

// destinationForUndo resolves a snapshot key back to the file /undo must
// touch. Relative keys are ordinary in-repo paths and keep the old behavior.
// Absolute keys are the canonical destinations of out-of-root writes: they are
// NOT re-resolved blindly, because a symlink retargeted since the write would
// send the restore to a place the turn never touched. The stored key is already
// resolved, so it is used as-is after two checks — that it still resolves to
// itself (no ancestor symlink moved), and that it is still writable (its
// allow_write grant was not revoked). A refusal leaves the undo record on the
// stack: /undo does not discard a turn it could not restore.
func (c *Coder) destinationForUndo(rel string) (string, error) {
	if !filepath.IsAbs(rel) {
		return c.fullPath(rel), nil
	}
	clean := filepath.Clean(filepath.FromSlash(rel))
	if got := workspace.ResolveSymlinks(clean); got != clean {
		return "", fmt.Errorf("%s no longer resolves to the file Strument wrote; undo refused", rel)
	}
	if !c.stillWritable(clean) {
		return "", fmt.Errorf("%s is outside the current writable roots; undo refused", rel)
	}
	return clean, nil
}

// stillWritable reports whether abs is inside a root that is still granted to
// the file tools: the project root, the platform temp dir, or an allow_write
// root. It is a grant check, not a fresh edit authorization, so it does not
// repeat the secret/.git refusals a model-supplied path gets.
func (c *Coder) stillWritable(abs string) bool {
	if workspace.UnderTempDir(abs) {
		return true
	}
	resolved := workspace.ResolveSymlinks(abs)
	rootAbs, err := filepath.Abs(c.Root)
	if err == nil {
		rel, err := filepath.Rel(workspace.ResolveSymlinks(rootAbs), resolved)
		if err == nil && !workspace.EscapesRoot(rel) {
			return true
		}
	}
	for _, root := range c.WriteRoots {
		rel, err := filepath.Rel(workspace.ResolveSymlinks(root), resolved)
		if err == nil && !workspace.EscapesRoot(rel) {
			return true
		}
	}
	return false
}

// writeAtomically writes the plan's files via temp+rename, rolling the
// batch back on any failure.
//
// The pre-write contents it reads for that rollback are also the turn's
// snapshot, so on success they are handed to recordWrites rather than dropped.
// On failure they are not: a batch that rolled back changed nothing, and
// recording it would give /undo a turn to unwind that never happened.
//
// The temp file takes the mode of the file it replaces. A rename swaps inodes,
// so without that every edit would leave the file at newFileMode whatever it
// was before: scripts would stop being executable and a 0o600 file — an .env, a
// key, an SSH config — would come back world-readable. Changing a file's
// contents is what was asked for; changing who can read or run it was not.
func (c *Coder) writeAtomically(plan writePlan) error {
	// Held for the whole batch, so an exit waits for it: a batch is all or
	// nothing on disk, and the snapshot must say which. See SaveOnExit.
	c.settleMu.Lock()
	defer c.settleMu.Unlock()
	if c.exiting {
		return errors.New("exiting; nothing was written")
	}
	backups := map[string]snapEntry{}
	// The destination is computed once per path and reused for the write and
	// the rollback: resolving it twice would let a symlink retargeted between
	// the two send a restore to a different file than the one just written.
	fulls := map[string]string{}
	var order []string

	restore := func() {
		for _, rel := range order {
			b := backups[rel]
			full := fulls[rel]
			if b.existed {
				_ = os.WriteFile(full, b.before, b.mode)
			} else {
				_ = os.Remove(full)
			}
		}
	}

	for _, rel := range plan.WriteOrder {
		full := c.fullPath(rel)
		fulls[rel] = full
		// Whether the file exists comes from Stat, not from whether it could
		// be read. The two differ exactly where it matters: a directory, or a
		// file this process cannot read. Recorded as "did not exist", either
		// one was removed rather than restored — by the rollback below when a
		// later write failed (an empty directory the model wrote onto went
		// with it), and by /undo when nothing did (the file went entirely).
		// Refused instead, before anything is touched: a write whose old
		// contents cannot be kept is a write /undo cannot take back.
		fi, statErr := os.Stat(full)
		existed := statErr == nil
		var old []byte
		mode := os.FileMode(newFileMode)
		if existed {
			if fi.IsDir() {
				restore()
				return fmt.Errorf("%s is a directory", rel)
			}
			var err error
			if old, err = os.ReadFile(full); err != nil {
				restore()
				return fmt.Errorf("%s exists but could not be read, so /undo could not restore it: %w", rel, err)
			}
			// Perm plus the setuid/setgid/sticky bits: everything os.Chmod
			// can put back. Strument did not make the file special and has
			// no business making it ordinary.
			mode = fi.Mode() & (os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky)
		}
		backups[rel] = snapEntry{before: old, existed: existed, mode: mode}
		order = append(order, rel)

		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			restore()
			return fmt.Errorf("mkdir for %s: %w", rel, err)
		}
		tmp, err := os.CreateTemp(filepath.Dir(full), ".strument-*")
		if err != nil {
			restore()
			return fmt.Errorf("temp for %s: %w", rel, err)
		}
		if _, err := tmp.WriteString(plan.Writes[rel]); err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
			restore()
			return fmt.Errorf("write %s: %w", rel, err)
		}
		if err := tmp.Close(); err != nil {
			os.Remove(tmp.Name())
			restore()
			return fmt.Errorf("close %s: %w", rel, err)
		}
		if err := os.Chmod(tmp.Name(), mode); err != nil {
			os.Remove(tmp.Name())
			restore()
			return fmt.Errorf("chmod %s: %w", rel, err)
		}
		if err := os.Rename(tmp.Name(), full); err != nil {
			os.Remove(tmp.Name())
			restore()
			return fmt.Errorf("rename %s: %w", rel, err)
		}
	}
	c.recordWrites(plan, backups)
	return nil
}

// secretReason is unsafePath's refusal for a secret-shaped target, or "".
func (c *Coder) secretReason(rel string) string {
	if c.Files == nil {
		return ""
	}
	full := filepath.FromSlash(rel)
	if !filepath.IsAbs(full) {
		full = filepath.Join(c.Root, full)
	}
	full, err := filepath.Abs(full)
	if err != nil {
		return ""
	}
	if pat, ok := c.Files.Secret.Match(full); ok {
		return fmt.Sprintf("it matches the secret-file pattern %q, so it is not edited; "+
			"the user can allow it with secret_files_exempt in their configuration", pat)
	}
	return ""
}
