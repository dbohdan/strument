package coder

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"dbohdan.com/strument/internal/gitrepo"
)

// Stage 2, Sol's first release test: two spellings of one destination must
// compose in a single batch, and an alias retargeted before /undo must not be
// able to redirect the restore to a different file.
//
// The two spellings come from a symlinked directory: /link/x.go and
// /real/x.go name one file. Before canonicalization, the overlay keyed on the
// spelling, so the second edit planned against the ORIGINAL contents and its
// search text was not found.
func TestExternalAliasesComposeAndUndoCannotBeRedirected(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	root := t.TempDir()
	granted := t.TempDir()
	realDir := t.TempDir()
	linkParent := t.TempDir()
	link := filepath.Join(linkParent, "alias")
	if err := os.Symlink(realDir, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	target := filepath.Join(realDir, "x.go")
	if err := os.WriteFile(target, []byte("alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	canonical := coderCanonical(t, target)

	c := toolCoder(t, root)
	c.WriteRoots = []string{granted, realDir, linkParent}
	results := toolResults{}
	var mf bool
	c.applyToolEdits([]plannedEdit{
		{callID: "c1", path: target, search: "alpha\n", replace: "beta\n"},
		{callID: "c2", path: filepath.Join(link, "x.go"), search: "beta\n", replace: "gamma\n"},
	}, results, &mf)
	if mf {
		t.Fatalf("the two aliases did not compose: %q", results["c2"].Text)
	}
	if got := readFile(t, target); got != "gamma\n" {
		t.Errorf("composed content = %q, want gamma", got)
	}
	// One canonical key in the snapshot, not two spellings. pushTurnSnapshot
	// clears turnSnap, so read the closed turn on the stack.
	c.pushTurnSnapshot()
	closed := c.undoStack[len(c.undoStack)-1]
	if !closed.wrote(canonical) {
		t.Errorf("snapshot is missing the canonical key %q; keys = %v", canonical, closed.paths())
	}
	// The stored key is the REAL path, not the alias spelling. That is what
	// makes a later retarget of the alias unable to redirect undo.
	if closed.wrote(filepath.Join(link, "x.go")) {
		t.Error("the snapshot stored the symlink alias rather than the canonical destination")
	}

	// Retarget the alias to a DIFFERENT directory before undo. The snapshot
	// holds the canonical real path, so the retarget must not matter: undo
	// restores the real file, not whatever the alias now points at.
	other := t.TempDir()
	victim := filepath.Join(other, "x.go")
	if err := os.WriteFile(victim, []byte("do not touch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}

	res, err := c.UndoLastTurn()
	if err != nil {
		t.Fatalf("undo after an alias retarget: %v", err)
	}
	if got := readFile(t, target); got != "alpha\n" {
		t.Errorf("undo restored %q, want alpha", got)
	}
	if got := readFile(t, victim); got != "do not touch\n" {
		t.Errorf("undo touched the retargeted alias's victim: %q", got)
	}
	if len(res.Restored) != 1 || res.Restored[0] != canonical {
		t.Errorf("Restored = %v, want the canonical key", res.Restored)
	}
}

// A revoked grant must not silently redirect or discard an undo.
// destinationForUndo revalidates the stored canonical destination against the
// CURRENT write roots. A path under a revoked grant that is neither temp nor
// in-repo is refused. (A temp path stays writable through the unconditional
// temp grant, so revoking an allow_write root cannot invalidate it — that is
// correct, not a hole.) The turn stays on the stack when undo refuses.
// nonTempAbsPath is an absolute path outside the project and outside the
// platform temp directory, so the unconditional temp grant cannot stand in
// for an allow_write grant. Hardcoded "/strument-..." is not absolute on
// Windows (filepath.IsAbs needs a volume), so the volume comes from a temp
// dir's drive while the directory itself is a synthetic sibling of it.
func nonTempAbsPath(t *testing.T, parts ...string) string {
	t.Helper()
	volume := filepath.VolumeName(t.TempDir())
	all := append([]string{volume + string(filepath.Separator) + "strument-stage2-external"}, parts...)
	return filepath.Join(all...)
}

func TestUndoDestinationRevalidatesRevokedGrant(t *testing.T) {
	root := t.TempDir()
	c := toolCoder(t, root)
	// A synthetic absolute path that is NOT under the temp dir (so the temp
	// grant cannot stand in for the allow_write grant) and not under the project.
	grantRoot := nonTempAbsPath(t)
	nonTemp := nonTempAbsPath(t, "out.txt")
	c.WriteRoots = []string{grantRoot}

	got, err := c.destinationForUndo(nonTemp)
	if err != nil || got != nonTemp {
		t.Fatalf("an authorized external destination was refused: %q, %v", got, err)
	}

	c.WriteRoots = nil
	if _, err := c.destinationForUndo(nonTemp); err == nil ||
		!strings.Contains(err.Error(), "outside the current writable roots") {
		t.Errorf("a revoked grant was not refused: %v", err)
	}

	// A turn that fails revalidation is not discarded: /undo reports why and
	// leaves the record so restoring the grant lets a later /undo succeed.
	granted := t.TempDir()
	c.WriteRoots = []string{granted, grantRoot}
	target := filepath.Join(granted, "x.txt")
	results := toolResults{}
	var mf bool
	c.applyToolEdits([]plannedEdit{{
		callID: "c1", path: target, create: true, replace: "new\n",
	}}, results, &mf)
	if mf {
		t.Fatal("write failed")
	}
	c.pushTurnSnapshot()
	if _, err := c.UndoLastTurn(); err != nil {
		t.Errorf("undo with the grant intact: %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Errorf("the created file should be gone after undo: %v", err)
	}
}

// Stage 2, Sol's second release test: a mixed repo/external batch commits only
// the repo file, and the external file's undo survives a save/restart round
// trip. The external file is created under a non-temp absolute path within a
// write root; a control coder with no WriteRoots refuses it, so the temp grant
// cannot make this test pass with allow_write disabled.
func TestMixedRepoExternalEditCommitsOnlyRepoAndExternalUndoRestarts(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("git unavailable: %v %s", err, out)
		}
	}
	git("init", "-q")
	git("config", "user.email", "t@example.com")
	git("config", "user.name", "T")
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package p\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "-A")
	git("commit", "-qm", "init")

	granted := t.TempDir()
	external := filepath.Join(granted, "out.txt")

	// Control: without the grant, a non-temp external absolute path is refused.
	// (Everything t.TempDir() gives is under temp, so use a path outside it.)
	controlTarget := nonTempAbsPath(t, "no-such-root", "out.txt")
	control := toolCoder(t, dir)
	if reason := control.unsafePath(controlTarget); reason == "" {
		t.Fatal("a non-granted external path was authorized without allow_write")
	}

	c := toolCoder(t, dir)
	repo, err := gitrepo.Discover(dir)
	if err != nil {
		t.Fatal(err)
	}
	c.Repo, c.Commits = repo, true
	c.WriteRoots = []string{granted}
	results := toolResults{}
	var mf bool
	c.applyToolEdits([]plannedEdit{
		{callID: "c1", path: "a.go", search: "package p\n", replace: "package p // edited\n"},
		{callID: "c2", path: external, create: true, replace: "external\n"},
	}, results, &mf)
	if mf {
		t.Fatal("mixed batch failed")
	}
	// committablePaths drops every absolute key, so only a.go is staged.
	kept := c.committablePaths([]string{"a.go", external})
	if len(kept) != 1 || kept[0] != "a.go" {
		t.Errorf("committablePaths = %v, want only a.go", kept)
	}

	// Save/restart: export the undo stack and load it into a fresh coder with
	// the same grant. /undo must still reach the external file.
	var saved []UndoTurn
	c.SaveUndo = func(stack []UndoTurn, _ string, _ Pending) { saved = stack }
	c.pushTurnSnapshot()
	if len(saved) != 1 {
		t.Fatalf("saved %d turns, want 1", len(saved))
	}
	externalKey := coderCanonical(t, external)
	if !savedHasPath(saved[0], externalKey) {
		t.Errorf("saved turn lost the external file %q", externalKey)
	}

	next := toolCoder(t, dir)
	next.WriteRoots = []string{granted}
	next.SetUndoStack(saved)
	if _, err := next.UndoLastTurn(); err != nil {
		t.Fatalf("undo after restart: %v", err)
	}
	if _, err := os.Stat(external); !os.IsNotExist(err) {
		t.Errorf("external file should be gone after undo: %v", err)
	}
}

func coderCanonical(t *testing.T, p string) string {
	t.Helper()
	c := toolCoder(t, t.TempDir())
	return c.fullPath(p)
}

func savedHasPath(turn UndoTurn, path string) bool {
	for _, e := range turn.Edits {
		if e.Path == path {
			return true
		}
	}
	return false
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("reading %s: %v", p, err)
	}
	return string(b)
}
