// Package bundles writes install bundles (spec m1/install-bundles): the text
// that is pasted on a machine to install its agent and enroll it. It's the
// one place where values are written into text that is executed, so it checks
// every value itself, wherever it comes from, against an allowlist of
// characters that mean nothing inside quotes to a shell, PowerShell or YAML.
// Everything else in a bundle is fixed text, in the templates beside this
// file.
//
// Beside them are also remove.sh and remove.ps1, the fixed texts that remove an
// agent again. No code uses them yet: docs/removing-the-agent.md shows them.
package bundles

import (
	"fmt"
	"regexp"

	"elohim/internal/hub/hubrelease"
	"elohim/internal/hub/machines"
	"elohim/internal/hub/settings"
	"elohim/internal/shared/release"
)

const maximumPort = 65535

var (
	// tokenPattern is the enrollment token's form.
	tokenPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// prefixedSHA256Pattern is the form of the hub pin and of an image digest.
	prefixedSHA256Pattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	// sha256Pattern is the form of a binary's hash.
	sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// releaseVersionPattern and fileNamePattern allow the characters a
	// release version and an artifact's file name need and no others.
	releaseVersionPattern = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.-]{0,63}$`)
	fileNamePattern       = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._-]{0,127}$`)
	// agentImageRepositoryPattern and releaseFilesURLPattern allow the
	// characters those settings need and no others. Whether the value is a
	// sensible one is the settings' own rule.
	agentImageRepositoryPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,254}$`)
	releaseFilesURLPattern      = regexp.MustCompile(`^https://[A-Za-z0-9._~:\[\]-]+(?P<path>/[A-Za-z0-9._~:/\[\]-]*)?$`)
	// allowedServerPattern is the form of a server that the scripts follow a
	// redirect to: a host or an IPv6 address in brackets, with an optional
	// port.
	allowedServerPattern = regexp.MustCompile(`^(?:[a-z0-9._-]+|\[[0-9a-f:.]+\])(?::[0-9]+)?$`)
)

// Request is what a bundle is made from. It has no place for the machine's
// name, ID or address: none of them may reach a bundle.
type Request struct {
	Platform machines.Platform
	// HubPin is the pin of the key the agent accepts as the hub's.
	HubPin string
	// Token is the machine's new enrollment token. It's a secret: no error
	// from this package holds it.
	Token string
	// AgentPort is the port the machine is registered with.
	AgentPort int
	// Settings are the hub's current settings (settings.Store.Get).
	Settings settings.Values
	// Release is the hub's verified release, nil if it has none.
	// NoReleaseReason then says why, "" if that isn't known yet. Take both
	// from one hubrelease.Status.
	Release         *release.Manifest
	NoReleaseReason hubrelease.Reason
}

// ProblemCode says why a bundle can't be made, with the API's values.
type ProblemCode string

const (
	// ProblemSettingMissing is a setting the bundle needs having no value.
	ProblemSettingMissing ProblemCode = "settingMissing"
	// ProblemNoVerifiedRelease is a hub with no verified release.
	ProblemNoVerifiedRelease ProblemCode = "noVerifiedRelease"
	// ProblemArtifactMissing is a release with no agent for the platform.
	ProblemArtifactMissing ProblemCode = "artifactMissing"
)

// UnavailableError is returned by Generate when the hub isn't set up to make
// the bundle, which the user can do something about.
type UnavailableError struct {
	Code ProblemCode
	// MissingSettings are all the settings that need a value, in the order
	// of settings.Values; empty unless Code is ProblemSettingMissing.
	MissingSettings []settings.Name
	// ReleaseReason is why there is no verified release, if that is the
	// problem; "" while the first fetch is under way.
	ReleaseReason hubrelease.Reason
}

func (unavailableError *UnavailableError) Error() string {
	return fmt.Sprintf("no install bundle can be made: %s", unavailableError.Code)
}

// Generate returns the text of the install bundle for request.Platform. The
// text holds the token, so the caller must not store or log it.
//
// It returns an *UnavailableError when a setting, the release or the
// platform's artifact is missing, in that order. A setting with a character
// that may not be written into a bundle counts as missing. Any other error is
// a defect: an unknown platform, or a value of the hub's own (the pin, token,
// port, or a part of the release) that isn't in its format.
func Generate(request Request) (string, error) {
	switch request.Platform {
	case machines.PlatformDocker:
		return composeFile(request)
	case machines.PlatformLinux:
		return shellScript(request)
	case machines.PlatformWindows:
		return powerShellScript(request)
	default:
		return "", fmt.Errorf("making an install bundle: unknown platform %q", request.Platform)
	}
}

// releaseFilesURLMissing reports whether the hub has no verified release and
// no release files URL that it could get one from. A development build never
// gets one, so there a missing URL isn't the problem.
func (request Request) releaseFilesURLMissing() bool {
	if request.Release != nil || request.NoReleaseReason == hubrelease.ReasonDevelopmentBuild {
		return false
	}
	return !releaseFilesURLPattern.MatchString(request.Settings.ReleaseFilesURL)
}

// noVerifiedRelease is the error for a request without a release, once no
// setting is missing. The release files URL is set by then, so a reason that
// says it isn't is from before that, and is left out: the first fetch is
// still under way.
func (request Request) noVerifiedRelease() *UnavailableError {
	reason := request.NoReleaseReason
	if reason == hubrelease.ReasonNotConfigured {
		reason = ""
	}
	return &UnavailableError{Code: ProblemNoVerifiedRelease, ReleaseReason: reason}
}

// checkCredentials checks the values every bundle has: the pin, the token and
// the port. Its error names the value at fault and never quotes it.
func (request Request) checkCredentials() error {
	if !prefixedSHA256Pattern.MatchString(request.HubPin) {
		return malformedValue("hub pin")
	}
	if !tokenPattern.MatchString(request.Token) {
		return malformedValue("token")
	}
	if request.AgentPort < 1 || request.AgentPort > maximumPort {
		return malformedValue("agent port")
	}
	return nil
}

// malformedValue is the error for a value that isn't in its format.
func malformedValue(name string) error {
	return fmt.Errorf("making an install bundle: the %s is malformed", name)
}
