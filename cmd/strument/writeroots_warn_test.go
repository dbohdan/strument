package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// A missing explicit allow_write root is reported at startup with the path,
// the reason, and the remedy. It is a warning, not a load error: a config
// naming a removable drive or an NFS mount must still start the session.
func TestWarnSkippedWriteRoots(t *testing.T) {
	// Platform-absolute paths: hardcoded "/mnt/flash" is not absolute on
	// Windows, where filepath.IsAbs needs a volume. t.TempDir() is absolute
	// everywhere, and these functions treat the paths as opaque strings.
	base := t.TempDir()
	flash := filepath.Join(base, "flash")
	nfs := filepath.Join(base, "nfs")

	restore := captureStderr(t)
	warnSkippedWriteRoots([]string{flash, nfs})
	got := restore()

	for _, want := range []string{
		"strument: allow_write path " + flash + " does not exist",
		"strument: allow_write path " + nfs + " does not exist",
		"not writable this session",
		"Create it and restart Strument",
		"Derived paths (state, caches) are skipped silently",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("warning missing %q:\n%s", want, got)
		}
	}
}

// No skipped roots means no notice, and missingPaths only reports the
// explicit entries that were not granted (derived paths are not in this list).
func TestWarnSkippedWriteRootsEmptyAndMissingPaths(t *testing.T) {
	restore := captureStderr(t)
	warnSkippedWriteRoots(nil)
	if got := restore(); got != "" {
		t.Errorf("a notice was printed with nothing skipped: %q", got)
	}

	base := t.TempDir()
	granted := []string{filepath.Join(base, "a")}
	want := []string{filepath.Join(base, "missing")}
	got := missingPaths([]string{filepath.Join(base, "a"), filepath.Join(base, "missing")}, granted)
	if len(got) != 1 || got[0] != want[0] {
		t.Errorf("missingPaths = %v, want %v", got, want)
	}
}
