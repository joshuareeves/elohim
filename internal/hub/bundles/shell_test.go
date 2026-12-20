package bundles

import (
	_ "embed" // for the expected file
	"fmt"
	"reflect"
	"strings"
	"testing"

	"elohim/internal/hub/hubrelease"
	"elohim/internal/hub/machines"
	"elohim/internal/hub/settings"
	"elohim/internal/shared/release"
)

// Tests for spec m1/install-bundles; AC numbers refer to it. What the script
// does is tested in containers (internal/hub, the integration tests), and
// task check runs shellcheck on the expected file.

// expectedShellScript is the bundle for linuxRequest.
//
//go:embed install.expected.sh
var expectedShellScript string

// linuxRequest is a request that Generate makes a shell script from. The
// release's agent binaries have the hashes aaa... (amd64) and bbb... (arm64).
func linuxRequest(test *testing.T) Request {
	test.Helper()
	request := dockerRequest(test)
	request.Platform = machines.PlatformLinux
	request.Settings = settings.Values{
		ReleaseFilesURL: "https://example.com/releases", ReleaseRedirectServers: []string{"release-assets.githubusercontent.com"},
	}
	return request
}

// AC-3, AC-4: the shell script is exactly the expected one, with the address
// and the hash of both architectures' binaries. It's ASCII with LF line ends
// and ends in one newline. It has no tabs, which a shell may complete on, no
// exclamation marks, which some expand from their history, and nothing
// outside the heredoc, where zsh would take a comment for a command.
func TestGenerateWritesTheExpectedShellScript(test *testing.T) {
	script := mustGenerate(test, linuxRequest(test))
	if script != expectedShellScript {
		test.Errorf("the shell script is\n%s\nwant install.expected.sh:\n%s", script, expectedShellScript)
	}
	checkPasteableShell(test, script, "ElohimInstaller", "elohimInstall")
}

// checkPasteableShell checks that script can be pasted into a terminal: one
// quoted heredoc with the delimiter, whose last line calls the function.
func checkPasteableShell(test *testing.T, script, delimiter, function string) {
	test.Helper()
	for _, character := range []byte(script) {
		if character != '\n' && (character < ' ' || character > '~' || character == '!') {
			test.Errorf("the shell script holds the byte %#x, want only printable ASCII without '!', and LF", character)
		}
	}
	if !strings.HasPrefix(script, fmt.Sprintf("sh <<'%s'\n", delimiter)) || !strings.HasSuffix(script, fmt.Sprintf("\n%s\n%s\n", function, delimiter)) {
		test.Errorf("the shell script isn't one heredoc quoted with %s whose last line runs %s", delimiter, function)
	}
}

// AC-4: the service listens on the port the machine is registered with.
func TestGenerateWritesTheRegisteredPortIntoTheShellScript(test *testing.T) {
	request := linuxRequest(test)
	for _, port := range []int{1, 65535} {
		request.AgentPort = port
		if script, want := mustGenerate(test, request), fmt.Sprintf("\n  agentPort='%d'\n", port); !strings.Contains(script, want) {
			test.Errorf("for port %d the shell script is\n%s\nwant it to hold %s", port, script, want)
		}
	}
}

// AC-14 of m1/agent-update: both scripts hold the servers that a redirect may
// lead to, that of the release files URL first and written as in that URL, and
// none that is malformed or hostile.
func TestGenerateWritesTheAllowedServersIntoTheScripts(test *testing.T) {
	hostileServers := withHostileTexts("files.example.com", "", "https://files.example.com", "files.example.com/")
	for _, testCase := range []struct {
		releaseFilesURL string
		redirectServers []string
		wantURL         string
		wantServers     string
	}{
		{"https://example.com/releases", []string{}, "https://example.com/releases/v0.3.0/", "example.com"},
		{
			"https://example.com/releases", []string{"files.example.com:8443", "[2001:db8::1]"},
			"https://example.com/releases/v0.3.0/", "example.com files.example.com:8443 [2001:db8::1]",
		},
		{"https://example.com", append(hostileServers, "good.example.com"), "https://example.com/v0.3.0/", "example.com good.example.com"},
		{"https://Example.COM:443/Releases", nil, "https://example.com/Releases/v0.3.0/", "example.com"},
		{"https://example.com:08443/releases", nil, "https://example.com:8443/releases/v0.3.0/", "example.com:8443"},
		{"https://[2001:DB8::1]:8443/releases", nil, "https://[2001:db8::1]:8443/releases/v0.3.0/", "[2001:db8::1]:8443"},
	} {
		requestForLinux, requestForWindows := linuxRequest(test), windowsRequest(test)
		for _, request := range []*Request{&requestForLinux, &requestForWindows} {
			request.Settings.ReleaseFilesURL, request.Settings.ReleaseRedirectServers = testCase.releaseFilesURL, testCase.redirectServers
		}
		for script, wantLines := range map[string][]string{
			mustGenerate(test, requestForLinux): {
				fmt.Sprintf("\n  allowedServers='%s'\n", testCase.wantServers),
				fmt.Sprintf("\n  amd64Url='%selohim-agent-linux-amd64'\n", testCase.wantURL), fmt.Sprintf("\n  arm64Url='%selohim-agent-linux-arm64'\n", testCase.wantURL),
			},
			mustGenerate(test, requestForWindows): {
				fmt.Sprintf("\n  $allowedServers = '%s'\n", testCase.wantServers), fmt.Sprintf("\n  $agentUrl = '%selohim-agent-windows-amd64.exe'\n", testCase.wantURL),
			},
		} {
			for _, want := range wantLines {
				if !strings.Contains(script, want) {
					test.Errorf("for %s and the redirect servers %q the script is\n%s\nwant it to hold %s", testCase.releaseFilesURL, testCase.redirectServers, script, want)
				}
			}
		}
	}
}

// AC-14 of m1/agent-update: the generator's own check of a server, whatever
// it got from the shared rule, lets nothing through that could end the quotes
// or be read as two servers.
func TestAllowedServerPattern(test *testing.T) {
	for _, accepted := range []string{"example.com", "my_registry:8443", "192.0.2.10", "[2001:db8::1]", "[2001:db8::1]:8443"} {
		if !allowedServerPattern.MatchString(accepted) {
			test.Errorf("%q is refused", accepted)
		}
	}
	for _, refused := range withHostileTexts("example.com", "", "Example.com", "example.com/", "example.com:", "user@example.com", "2001:db8::1", "[example.com]") {
		if allowedServerPattern.MatchString(refused) {
			test.Errorf("%q is accepted", refused)
		}
	}
}

// withHostileTexts returns the malformed values and, for each hostile text, a
// valid value with it after, before and inside.
func withHostileTexts(valid string, malformed ...string) []string {
	values := append(make([]string, 0, len(malformed)+3*len(hostileTexts)), malformed...)
	for _, hostileText := range hostileTexts {
		values = append(values, valid+hostileText, hostileText+valid, fmt.Sprintf("%s%s%s", valid, hostileText, valid))
	}
	return values
}

// AC-4: every value in the shell script but the URL setting is checked before
// it's written: one that is hostile or not in its format gives an error that
// doesn't quote it, and no bundle.
func TestGenerateRefusesMalformedValuesForTheShellScript(test *testing.T) {
	malformedHashes := malformedDigitTexts()
	malformedNames := withHostileTexts("agent", "", "../agent", "a/b", "a?b", "a:b", "-agent", ".agent", strings.Repeat("a", 129))
	malformedVersions := withHostileTexts("0.3.0", "", "../0.3.0", "0/3", "0.3.0?", "-0.3.0", ".3", strings.Repeat("1", 65))
	for name, refused := range map[string]struct {
		valueName string
		values    []string
		write     func(request *Request, value string)
	}{
		"hub pin":         {"hub pin", malformedHashes, func(request *Request, value string) { request.HubPin = "sha256:" + value }},
		"token":           {"token", malformedHashes, func(request *Request, value string) { request.Token = value }},
		"release version": {"release version", malformedVersions, func(request *Request, value string) { request.Release.Version = value }},
		"amd64 file name": {"file name", malformedNames, func(request *Request, value string) { agentArtifact(test, request, "linux", "amd64").FileName = value }},
		"arm64 file name": {"file name", malformedNames, func(request *Request, value string) { agentArtifact(test, request, "linux", "arm64").FileName = value }},
		"amd64 hash":      {"binary hash", malformedHashes, func(request *Request, value string) { agentArtifact(test, request, "linux", "amd64").SHA256 = value }},
		"arm64 hash":      {"binary hash", malformedHashes, func(request *Request, value string) { agentArtifact(test, request, "linux", "arm64").SHA256 = value }},
	} {
		for _, value := range refused.values {
			request := linuxRequest(test)
			refused.write(&request, value)
			bundle, generateError := Generate(request)
			if generateError == nil || bundle != "" {
				test.Errorf("the %s %q was accepted", name, value)
				continue
			}
			if want := fmt.Sprintf("making an install bundle: the %s is malformed", refused.valueName); generateError.Error() != want {
				test.Errorf("the %s %q is refused with %q, want %q", name, value, generateError, want)
			}
		}
	}
	for _, port := range []int{-1, 0, 65536} {
		request := linuxRequest(test)
		request.AgentPort = port
		if bundle, generateError := Generate(request); generateError == nil || bundle != "" {
			test.Errorf("the agent port %d was accepted", port)
		}
	}
}

// agentArtifact returns the release's agent binary for a platform, to be
// changed in place.
func agentArtifact(test *testing.T, request *Request, operatingSystem, architecture string) *release.Artifact {
	test.Helper()
	for artifactIndex, artifact := range request.Release.Artifacts {
		if artifact.Component == release.ComponentAgent && artifact.Kind == release.KindBinary &&
			artifact.OS == operatingSystem && artifact.Architecture == architecture {
			return &request.Release.Artifacts[artifactIndex]
		}
	}
	test.Fatalf("the test's release has no agent binary for %s/%s", operatingSystem, architecture)
	return nil
}

// AC-1, AC-3, AC-4: the shell script holds the release files URL, so without
// one, or with one that has a hostile character, that is the missing setting
// whatever the hub's release is. The agent image repository isn't needed.
// With the URL, a missing release is reported with its reason.
func TestGenerateReportsWhatTheShellScriptLacks(test *testing.T) {
	verifiedRelease := linuxRequest(test).Release
	urlMissing := UnavailableError{Code: ProblemSettingMissing, MissingSettings: []settings.Name{settings.NameReleaseFilesURL}}
	refusedURLs := withHostileTexts("https://example.com/releases",
		"", "http://example.com/releases", "https://", "https:///releases", "https://[/releases", "https://a~b.example.com/releases")
	for _, releaseFilesURL := range refusedURLs {
		for _, state := range []struct {
			release *release.Manifest
			reason  hubrelease.Reason
		}{{verifiedRelease, ""}, {nil, hubrelease.ReasonNotConfigured}, {nil, hubrelease.ReasonUnreachable}, {nil, hubrelease.ReasonDevelopmentBuild}} {
			request := linuxRequest(test)
			request.Settings.ReleaseFilesURL, request.Release, request.NoReleaseReason = releaseFilesURL, state.release, state.reason
			if got := mustBeUnavailable(test, request); !reflect.DeepEqual(got, urlMissing) {
				test.Errorf("with the release files URL %q and the reason %q, Generate gives %+v, want %+v", releaseFilesURL, state.reason, got, urlMissing)
			}
		}
	}

	for reason, wantReason := range map[hubrelease.Reason]hubrelease.Reason{
		"":                                "",
		hubrelease.ReasonNotConfigured:    "", // the URL was just set
		hubrelease.ReasonSignature:        hubrelease.ReasonSignature,
		hubrelease.ReasonDevelopmentBuild: hubrelease.ReasonDevelopmentBuild,
	} {
		request := linuxRequest(test)
		request.Release, request.NoReleaseReason = nil, reason
		want := UnavailableError{Code: ProblemNoVerifiedRelease, ReleaseReason: wantReason}
		if got := mustBeUnavailable(test, request); !reflect.DeepEqual(got, want) {
			test.Errorf("without a release for the reason %q, Generate gives %+v, want %+v", reason, got, want)
		}
	}
}

// AC-3: a release without an agent binary for both Linux architectures has
// nothing for a Linux machine. A parsed manifest always has them, so these
// releases are built by hand.
func TestGenerateNeedsBothLinuxArchitectures(test *testing.T) {
	for _, artifacts := range [][]release.Artifact{
		{agentBinaryFor("linux", "amd64"), agentBinaryFor("windows", "arm64")},
		{agentBinaryFor("linux", "arm64"), agentBinaryFor("windows", "amd64")},
		{agentBinaryFor("linux", "arm64"), {Component: release.ComponentHub, Kind: release.KindBinary, OS: "linux", Architecture: "amd64"}},
		{},
	} {
		request := linuxRequest(test)
		request.Release = &release.Manifest{Version: "0.3.0", Artifacts: artifacts}
		if got, want := mustBeUnavailable(test, request), (UnavailableError{Code: ProblemArtifactMissing}); !reflect.DeepEqual(got, want) {
			test.Errorf("with the artifacts %+v, Generate gives %+v, want %+v", artifacts, got, want)
		}
	}
}

func agentBinaryFor(operatingSystem, architecture string) release.Artifact {
	return release.Artifact{
		Component: release.ComponentAgent, Kind: release.KindBinary, OS: operatingSystem, Architecture: architecture,
		FileName: "elohim-agent", SHA256: strings.Repeat("a", 64), AgentProtocolMajor: 1,
	}
}
