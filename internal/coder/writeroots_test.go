package coder

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// allow_write roots are peers of the project root for the write decision:
// an absolute path under one is granted, one outside every root is refused,
// and the grant is absolute-path only (a relative traversal cannot climb in).
func TestAllowWriteRootGrantsAbsolutePath(t *testing.T) {
	root := t.TempDir()
	granted := t.TempDir()
	c := toolCoder(t, root)
	c.WriteRoots = []string{granted}

	inside := filepath.Join(granted, "sub", "file.go")
	if reason := c.unsafePath(inside); reason != "" {
		t.Errorf("a path under an allow_write root was refused: %s", reason)
	}
	// A path that is neither under a root nor under the platform temp dir.
	// t.TempDir() is under temp, so it cannot serve as the "outside" case.
	// nonTempAbsPath (stage2_test.go) is absolute on every platform.
	outside := nonTempAbsPath(t, "no-such-dir", "file.go")
	if reason := c.unsafePath(outside); reason == "" {
		t.Error("a path outside every root was granted")
	}
	if reason := c.unsafePath("../../" + filepath.Base(granted) + "/file.go"); reason == "" {
		t.Error("a relative traversal into a grant was allowed")
	}
}

// The hard refusals run before the grant, on the caller's spelling and the
// resolved target: a .git directory or a secret-shaped file inside a granted
// root is still refused.
func TestAllowWriteRootKeepsHardRefusals(t *testing.T) {
	root := t.TempDir()
	granted := t.TempDir()
	c := toolCoder(t, root)
	c.WriteRoots = []string{granted}

	if err := os.MkdirAll(filepath.Join(granted, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join(granted, ".git", "config"),
		filepath.Join(granted, ".env"),
	} {
		if reason := c.unsafePath(p); reason == "" {
			t.Errorf("%s was granted through an allow_write root", p)
		}
	}
}

// A symlink inside a granted root that points outside it must not widen the
// grant: the resolved target decides, not the innocuous spelling. Tested on
// underWriteRoot directly, because unsafePath's temp grant runs first and
// every t.TempDir() path is under temp — a symlink out of a grant into temp
// is legitimately allowed by that earlier rule.
func TestAllowWriteRootRefusesSymlinkEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	root := t.TempDir()
	granted := t.TempDir()
	outside := t.TempDir() // exists, so ResolveSymlinks follows the link
	c := toolCoder(t, root)
	c.WriteRoots = []string{granted}

	link := filepath.Join(granted, "escape")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if c.underWriteRoot(filepath.Join(link, "file.go")) {
		t.Error("a symlink out of a granted root was treated as contained")
	}
}

// End to end: a write to an allow_write root lands on the real file (no shadow
// tree under the project) and is recorded in the turn snapshot, exactly as a
// temp write is today. This is the absolute-path write flow the feature reuses
// and the reason Stage 1 needs no write-pipeline change.
func TestAllowWriteRootWriteLandsAndIsSnapshotted(t *testing.T) {
	root := t.TempDir()
	granted := t.TempDir()
	c := toolCoder(t, root)
	c.WriteRoots = []string{granted}

	target := filepath.Join(granted, "generated", "out.txt")
	if reason := c.unsafePath(target); reason != "" {
		t.Fatalf("target refused: %s", reason)
	}

	results := toolResults{}
	var matchFailure bool
	edited := c.applyToolEdits([]plannedEdit{{
		callID: "call_1", path: target, create: true, replace: "hello\n",
	}}, results, &matchFailure)
	if matchFailure {
		t.Fatalf("write failed: %q", results["call_1"].Text)
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "hello\n" {
		t.Errorf("the file was not written: %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(root, "generated")); !os.IsNotExist(err) {
		t.Error("a shadow tree was created under the project root")
	}
	// Stage 2 canonicalizes out-of-root absolute paths to their resolved
	// destination, so the plan and snapshot keys may differ from the caller's
	// spelling (on Windows, short names like RUNNER~1 resolve to the full
	// path). Compare against that canonical form, not the raw target.
	canonical := c.fullPath(target)
	if len(edited) != 1 || edited[0] != canonical {
		t.Errorf("edited = %v, want the canonical path %q", edited, canonical)
	}
	if !c.turnSnap.wrote(canonical) {
		t.Errorf("the external write is missing from the turn snapshot (canonical %q)", canonical)
	}
	// committablePaths (commit.go) drops every absolute key, so this external
	// write is never staged; the snapshot still holds it for /undo. That filter
	// is covered by the commit package's own tests with a real repository.
}
