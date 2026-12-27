package version

import (
	"strings"
	"testing"
)

// The Server must report exactly the version the SDK reports.
func TestSharedReleaseVersion(t *testing.T) {
	if got := strings.TrimPrefix(strings.TrimSpace(embedded), "v"); got != Base {
		t.Fatalf("version/version = %q, want %q", got, Base)
	}
	if Version != "v"+Base {
		t.Fatalf("Version = %q, want %q", Version, "v"+Base)
	}
	if String() != Base {
		t.Fatalf("String() = %q, want %q", String(), Base)
	}
}
