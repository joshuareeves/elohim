package bundles

import (
	_ "embed" // for the expected file
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"elohim/internal/hub/hubrelease"
	"elohim/internal/hub/machines"
	"elohim/internal/hub/settings"
	"elohim/internal/shared/release"
	"elohim/internal/shared/release/releasetest"
)

// Tests for spec m1/install-bundles; AC numbers refer to it.

// expectedComposeFile is the bundle for dockerRequest.
//
//go:embed compose.expected.yaml
var expectedComposeFile string

// dockerRequest is a request that Generate makes a compose file from. The
// release's agent image has the digest sha256:ddd....
func dockerRequest(test *testing.T) Request {
	test.Helper()
	manifest, parseError := release.ParseManifest(releasetest.Manifest(test, "0.3.0"))
	if parseError != nil {
		test.Fatal(parseError)
	}
	return Request{
		Platform:  machines.PlatformDocker,
		HubPin:    "sha256:" + strings.Repeat("a", 64),
		Token:     strings.Repeat("1", 64),
		AgentPort: 7475,
		Settings:  settings.Values{AgentImageRepository: "ghcr.io/owner/elohim-agent"},
		Release:   &manifest,
	}
}

func mustGenerate(test *testing.T, request Request) string {
	test.Helper()
	bundle, generateError := Generate(request)
	if generateError != nil {
		test.Fatal(generateError)
	}
	return bundle
}

// AC-3, AC-4: the compose file is exactly the expected one, with the image
// referenced by the release's digest. It's ASCII with LF line ends, has no
// tabs and ends in one newline.
func TestGenerateWritesTheExpectedComposeFile(test *testing.T) {
	bundle := mustGenerate(test, dockerRequest(test))
	if bundle != expectedComposeFile {
		test.Errorf("the compose file is\n%s\nwant compose.expected.yaml:\n%s", bundle, expectedComposeFile)
	}
	for _, character := range []byte(bundle) {
		if character != '\n' && (character < ' ' || character > '~') {
			test.Errorf("the compose file holds the byte %#x, want only printable ASCII and LF", character)
		}
	}
	if !strings.HasSuffix(bundle, "\n") || strings.HasSuffix(bundle, "\n\n") {
		test.Error("the compose file doesn't end in exactly one newline")
	}
}

// AC-4: the agent listens on the port the machine is registered with.
func TestGenerateWritesTheRegisteredPort(test *testing.T) {
	request := dockerRequest(test)
	for port, want := range map[int]string{1: `ELOHIM_AGENT_LISTEN: ":1"`, 65535: `ELOHIM_AGENT_LISTEN: ":65535"`} {
		request.AgentPort = port
		if bundle := mustGenerate(test, request); !strings.Contains(bundle, want+"\n") {
			test.Errorf("for port %d the compose file is\n%s\nwant it to hold %s", port, bundle, want)
		}
	}
}

// hostileTexts are what could change the meaning of a bundle around a value,
// in YAML, Compose's own interpolation, a shell or PowerShell.
var hostileTexts = []string{
	`"`, `'`, "`id`", `$(id)`, `${HOME}`, `$`, `%`, `\`, "\n", "\r", "\t", " ", ";", "&", "|", "<", ">", "(", ")", "{", "}", "#", "!", "*", ",",
	"\x00", "\x7f", "é", "\u2028", "\u201d", "\xff", "{{.Token}}",
}

// malformedDigitTexts returns texts that aren't 64 lower-case hex digits.
func malformedDigitTexts() []string {
	digits := strings.Repeat("a", 64)
	// First the wrong length or case, then a hostile text after the digits,
	// before them and in their place.
	malformedDigits := append(make([]string, 0, 4+3*len(hostileTexts)), "", digits[1:], digits+"a", strings.ToUpper(digits))
	for _, hostileText := range hostileTexts {
		malformedDigits = append(malformedDigits, digits+hostileText, hostileText+digits, hostileText+digits[len(hostileText):])
	}
	return malformedDigits
}

// AC-4: every value of the hub's own is checked before it's written: one that
// is hostile or not in its format gives an error that doesn't quote it, and
// no bundle.
func TestGenerateRefusesMalformedValues(test *testing.T) {
	digits := strings.Repeat("a", 64)
	malformedDigits := malformedDigitTexts()
	malformedTokens := append([]string{"sha256:" + digits}, malformedDigits...)
	malformedHashes := append(make([]string, 0, len(malformedDigits)+3), "", digits, "sha512:"+digits)
	for _, malformed := range malformedDigits {
		malformedHashes = append(malformedHashes, "sha256:"+malformed)
	}
	for name, refused := range map[string]struct {
		values []string
		write  func(request *Request, value string)
	}{
		"hub pin": {malformedHashes, func(request *Request, value string) { request.HubPin = value }},
		"token":   {malformedTokens, func(request *Request, value string) { request.Token = value }},
		"image digest": {malformedHashes, func(request *Request, value string) {
			request.Release = &release.Manifest{Artifacts: []release.Artifact{{Component: release.ComponentAgent, Kind: release.KindImage, Digest: value}}}
		}},
	} {
		for _, value := range refused.values {
			request := dockerRequest(test)
			refused.write(&request, value)
			bundle, generateError := Generate(request)
			if generateError == nil || bundle != "" {
				test.Errorf("the %s %q was accepted", name, value)
				continue
			}
			if want := fmt.Sprintf("making an install bundle: the %s is malformed", name); generateError.Error() != want {
				test.Errorf("the %s %q is refused with %q, want %q", name, value, generateError, want)
			}
		}
	}
	for _, port := range []int{-1, 0, 65536} {
		request := dockerRequest(test)
		request.AgentPort = port
		if bundle, generateError := Generate(request); generateError == nil || bundle != "" {
			test.Errorf("the agent port %d was accepted", port)
		}
	}
}

// m2/hub-image AC-4: the error for an unknown platform, which goes into the hub's log,
// doesn't quote it.
func TestAnUnknownPlatformIsNotQuoted(test *testing.T) {
	request := dockerRequest(test)
	request.Platform = "platypus"
	if bundle, generateError := Generate(request); generateError == nil || bundle != "" || strings.Contains(generateError.Error(), "platypus") {
		test.Errorf("Generate returned %q and %v, want an error without the platform", bundle, generateError)
	}
}

// mustBeUnavailable calls Generate, which must refuse with an *UnavailableError.
func mustBeUnavailable(test *testing.T, request Request) UnavailableError {
	test.Helper()
	bundle, generateError := Generate(request)
	unavailableError, isUnavailable := errors.AsType[*UnavailableError](generateError)
	if !isUnavailable || bundle != "" {
		test.Fatalf("Generate returned %q and %v, want only an *UnavailableError", bundle, generateError)
	}
	return *unavailableError
}

// AC-1, AC-4: a stored setting with a hostile character counts as missing:
// the agent image repository always, the release files URL while there is no
// verified release.
func TestGenerateTreatsHostileSettingsAsMissing(test *testing.T) {
	for _, hostileText := range hostileTexts {
		request := dockerRequest(test)
		request.Settings.AgentImageRepository = fmt.Sprintf("ghcr.io/owner/elohim%sagent", hostileText)
		want := UnavailableError{Code: ProblemSettingMissing, MissingSettings: []settings.Name{settings.NameAgentImageRepository}}
		if got := mustBeUnavailable(test, request); !reflect.DeepEqual(got, want) {
			test.Errorf("with the repository %q, Generate gives %+v, want %+v", request.Settings.AgentImageRepository, got, want)
		}

		request = dockerRequest(test)
		request.Release = nil
		request.NoReleaseReason = hubrelease.ReasonUnreachable
		request.Settings.ReleaseFilesURL = "https://example.com/releases" + hostileText
		want.MissingSettings = []settings.Name{settings.NameReleaseFilesURL}
		if got := mustBeUnavailable(test, request); !reflect.DeepEqual(got, want) {
			test.Errorf("with the release files URL %q, Generate gives %+v, want %+v", request.Settings.ReleaseFilesURL, got, want)
		}
	}
}

// AC-1, AC-3: what keeps a compose file from being made is reported in order:
// every missing setting, then the missing release with its reason. Without a
// release, an unset or refused release files URL is a missing setting whatever
// the reason says, except on a development build. One that is set never is,
// and a reason that still says it's unset is left out.
func TestGenerateReportsWhatIsMissing(test *testing.T) {
	const repository, filesURL, refusedURL = "ghcr.io/owner/elohim-agent", "https://example.com/releases", "https://example.com/$(reboot)"
	urlMissing := UnavailableError{Code: ProblemSettingMissing, MissingSettings: []settings.Name{settings.NameReleaseFilesURL}}
	for name, testCase := range map[string]struct {
		settings settings.Values
		reason   hubrelease.Reason
		want     UnavailableError
	}{
		"neither setting": {
			settings.Values{}, hubrelease.ReasonNotConfigured,
			UnavailableError{
				Code: ProblemSettingMissing, MissingSettings: []settings.Name{settings.NameReleaseFilesURL, settings.NameAgentImageRepository},
			},
		},
		"no release files URL": {
			settings.Values{AgentImageRepository: repository}, hubrelease.ReasonNotConfigured, urlMissing,
		},
		"no URL, before the first attempt": {
			settings.Values{AgentImageRepository: repository}, "", urlMissing,
		},
		"a URL cleared after a failure": {
			settings.Values{AgentImageRepository: repository}, hubrelease.ReasonNotFound, urlMissing,
		},
		"a refused URL": {
			settings.Values{AgentImageRepository: repository, ReleaseFilesURL: refusedURL}, hubrelease.ReasonNotConfigured, urlMissing,
		},
		"a URL that was just set": {
			settings.Values{AgentImageRepository: repository, ReleaseFilesURL: filesURL}, hubrelease.ReasonNotConfigured,
			UnavailableError{Code: ProblemNoVerifiedRelease},
		},
		"a URL that was just set, and no repository": {
			settings.Values{ReleaseFilesURL: filesURL}, hubrelease.ReasonNotConfigured,
			UnavailableError{Code: ProblemSettingMissing, MissingSettings: []settings.Name{settings.NameAgentImageRepository}},
		},
		"no repository, and no release either": {
			settings.Values{ReleaseFilesURL: filesURL}, hubrelease.ReasonUnreachable,
			UnavailableError{Code: ProblemSettingMissing, MissingSettings: []settings.Name{settings.NameAgentImageRepository}},
		},
		"a development build": {
			settings.Values{AgentImageRepository: repository}, hubrelease.ReasonDevelopmentBuild,
			UnavailableError{Code: ProblemNoVerifiedRelease, ReleaseReason: hubrelease.ReasonDevelopmentBuild},
		},
		"a development build with a URL": {
			settings.Values{AgentImageRepository: repository, ReleaseFilesURL: filesURL}, hubrelease.ReasonDevelopmentBuild,
			UnavailableError{Code: ProblemNoVerifiedRelease, ReleaseReason: hubrelease.ReasonDevelopmentBuild},
		},
		"a development build with a refused URL": {
			settings.Values{AgentImageRepository: repository, ReleaseFilesURL: refusedURL}, hubrelease.ReasonDevelopmentBuild,
			UnavailableError{Code: ProblemNoVerifiedRelease, ReleaseReason: hubrelease.ReasonDevelopmentBuild},
		},
		"a release that can't be fetched": {
			settings.Values{AgentImageRepository: repository, ReleaseFilesURL: filesURL}, hubrelease.ReasonNotFound,
			UnavailableError{Code: ProblemNoVerifiedRelease, ReleaseReason: hubrelease.ReasonNotFound},
		},
		"the first fetch under way": {
			settings.Values{AgentImageRepository: repository, ReleaseFilesURL: filesURL}, "", UnavailableError{Code: ProblemNoVerifiedRelease},
		},
	} {
		test.Run(name, func(test *testing.T) {
			request := dockerRequest(test)
			request.Settings, request.Release, request.NoReleaseReason = testCase.settings, nil, testCase.reason
			if got := mustBeUnavailable(test, request); !reflect.DeepEqual(got, testCase.want) {
				test.Errorf("Generate gives %+v, want %+v", got, testCase.want)
			}
		})
	}

	// With a verified release, a compose file needs only the repository.
	request := dockerRequest(test)
	request.Settings = settings.Values{}
	want := UnavailableError{Code: ProblemSettingMissing, MissingSettings: []settings.Name{settings.NameAgentImageRepository}}
	if got := mustBeUnavailable(test, request); !reflect.DeepEqual(got, want) {
		test.Errorf("with a release and no settings, Generate gives %+v, want %+v", got, want)
	}
}

// AC-3: a release without an agent image has nothing for a Docker host,
// whatever else it has. A parsed manifest always has one, so this release is
// built by hand.
func TestGenerateReportsAMissingArtifact(test *testing.T) {
	request := dockerRequest(test)
	request.Release = &release.Manifest{Artifacts: []release.Artifact{
		{Component: release.ComponentHub, Kind: release.KindImage, Digest: "sha256:" + strings.Repeat("e", 64)},
		{Component: release.ComponentAgent, Kind: release.KindBinary, OS: "linux", Architecture: "amd64", SHA256: strings.Repeat("a", 64)},
	}}
	if got, want := mustBeUnavailable(test, request), (UnavailableError{Code: ProblemArtifactMissing}); !reflect.DeepEqual(got, want) {
		test.Errorf("Generate gives %+v, want %+v", got, want)
	}
}

// AC-2: a platform without a bundle is an error, never a bundle for another.
func TestGenerateRefusesAnUnknownPlatform(test *testing.T) {
	for _, platform := range []machines.Platform{"", "plan9"} {
		request := dockerRequest(test)
		request.Platform = platform
		if bundle, generateError := Generate(request); generateError == nil || bundle != "" {
			test.Errorf("Generate for platform %q returned %q and no error", platform, bundle)
		}
	}
}
