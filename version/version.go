// Package version owns the single AIM product version.
//
// There is exactly one definition: Base. The SDK and the Server both report
// this value at startup, so the two repositories never disagree about the
// release they belong to.
package version

import (
	_ "embed"
	"strings"
)

// Base is the global AIM version shared with the SDK. Changing a release
// means changing this constant and the mirrored `version/version` file
// together; a unit test enforces that both stay identical.
const Base = "26.12.0-beta"

//go:embed version
var embedded string

// Version is the runtime version reported at startup, in logs and in the
// version payload returned to clients.
var Version = normalize(embedded)

func normalize(raw string) string {
	v := strings.TrimSpace(raw)
	v = strings.TrimPrefix(v, "v")
	if v == "" {
		v = Base
	}
	return "v" + v
}

// String returns the version without the optional leading "v".
func String() string {
	return strings.TrimPrefix(Version, "v")
}
