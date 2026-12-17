package version

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// AgentProtocolMajor is the major version of the hub ↔ agent protocol this
// build speaks. The release manifest records it on every agent artifact. The
// agent protocol (m1/agent-enrollment) must take its major from this constant
// rather than declare its own, so the two can't disagree.
const AgentProtocolMajor = 1

// ErrNoReleaseVersion reports that a build isn't a release: a local build
// ("dev") or one whose version isn't a semantic version. Such a build has no
// release manifest to fetch or verify.
var ErrNoReleaseVersion = errors.New("this build has no release version")

// maximumReleaseVersionLength keeps a version usable in a URL path and a log
// line; real versions are a tenth of it.
const maximumReleaseVersionLength = 64

// releaseVersionPattern is semver.org's grammar for MAJOR.MINOR.PATCH with an
// optional pre-release, and without build metadata: two builds that differ
// only in "+..." would share one precedence, and one release is one build.
var releaseVersionPattern = regexp.MustCompile(
	`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)` +
		`(-(0|[1-9][0-9]*|[0-9]*[a-zA-Z-][0-9a-zA-Z-]*)(\.(0|[1-9][0-9]*|[0-9]*[a-zA-Z-][0-9a-zA-Z-]*))*)?$`)

// ValidateRelease checks that releaseVersion is a release version as the
// manifest holds it: bare semantic versioning such as "0.3.0" or
// "0.3.0-rc.1", with no leading "v" and no build metadata. The manifest
// parser and the release tool both use it, so they accept the same versions.
func ValidateRelease(releaseVersion string) error {
	if len(releaseVersion) > maximumReleaseVersionLength {
		return fmt.Errorf("a release version is at most %d characters", maximumReleaseVersionLength)
	}
	if !releaseVersionPattern.MatchString(releaseVersion) {
		return fmt.Errorf("%.80q is not a semantic version without build metadata, such as 0.3.0", releaseVersion)
	}
	return nil
}

// Release turns a build's version (String(), e.g. "v0.3.0") into the release
// version the manifest holds ("0.3.0"); paths at the distribution point add
// the "v" back. It returns ErrNoReleaseVersion for "dev" and for anything
// else that isn't "v" plus a version ValidateRelease accepts. Release code
// takes the build version as a parameter rather than calling String itself,
// so tests can set it.
func Release(buildVersion string) (string, error) {
	releaseVersion, hasPrefix := strings.CutPrefix(buildVersion, "v")
	if !hasPrefix || ValidateRelease(releaseVersion) != nil {
		return "", ErrNoReleaseVersion
	}
	return releaseVersion, nil
}
