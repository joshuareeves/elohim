// Package version reports which Elohim build is running. Release builds set
// the value at link time; local builds report "dev".
package version

// number is overridden at link time with
// -ldflags "-X elohim/internal/shared/version.number=vX.Y.Z".
var number = "dev"

// String returns the build's version, e.g. "v0.3.0", or "dev" for local
// builds. Use it wherever a binary identifies itself (startup logs, the
// agent's hello to the hub, the CLI's --version) instead of hardcoding a value.
func String() string {
	return number
}
