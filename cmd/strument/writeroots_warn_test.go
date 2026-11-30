package main

import (
	"strings"
	"testing"
)

// A missing explicit allow_write root is reported at startup with the path,
// the reason, and the remedy. It is a warning, not a load error: a config
// naming a removable drive or an NFS mount must still start the session.
func TestWarnSkippedWriteRoots(t *testing.T) {
	restore := captureStderr(t)
	warnSkippedWriteRoots([]string{"/mnt/flash", "/srv/nfs"})
	got := restore()

	for _, want := range []string{
		"strument: allow_write path /mnt/flash does not exist",
		"strument: allow_write path /srv/nfs does not exist",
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

	granted := []string{"/srv/a"}
	want := []string{"/srv/missing"}
	if got := missingPaths([]string{"/srv/a", "/srv/missing"}, granted); len(got) != 1 || got[0] != want[0] {
		t.Errorf("missingPaths = %v, want %v", got, want)
	}
}
