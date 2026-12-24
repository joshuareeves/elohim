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
// does is tested in install.Tests.ps1, on the expected file and with stand-ins
// for Windows' commands, and on a real Windows in installation_windows_test.go.

// expectedPowerShellScript is the bundle for windowsRequest.
//
//go:embed install.expected.ps1
var expectedPowerShellScript string

// windowsRequest is a request that Generate makes a PowerShell script from.
// The release's agent binary for Windows has the hash ccc....
func windowsRequest(test *testing.T) Request {
	test.Helper()
	request := dockerRequest(test)
	request.Platform = machines.PlatformWindows
	request.Settings = settings.Values{
		ReleaseFilesURL: "https://example.com/releases", ReleaseRedirectServers: []string{"release-assets.githubusercontent.com"}, HubAddress: "192.0.2.10",
	}
	return request
}

// AC-3, AC-4: the PowerShell script is exactly the expected one, with the
// address and the hash of the Windows binary. It's one block, so half a paste
// runs nothing, in ASCII with LF line ends and one newline at the end. It has
// no tabs, which the console completes on, and no blank lines, which end the
// input there.
func TestGenerateWritesTheExpectedPowerShellScript(test *testing.T) {
	script := mustGenerate(test, windowsRequest(test))
	if script != expectedPowerShellScript {
		test.Errorf("the PowerShell script is\n%s\nwant install.expected.ps1:\n%s", script, expectedPowerShellScript)
	}
	checkPasteablePowerShell(test, script)
}

// checkPasteablePowerShell checks that script can be pasted into the Windows
// PowerShell console.
func checkPasteablePowerShell(test *testing.T, script string) {
	test.Helper()
	for _, character := range []byte(script) {
		if character != '\n' && (character < ' ' || character > '~') {
			test.Errorf("the PowerShell script holds the byte %#x, want only printable ASCII and LF", character)
		}
	}
	lines := strings.Split(strings.TrimSuffix(script, "\n"), "\n")
	for lineIndex, line := range lines {
		isFirstOrLast := lineIndex == 0 || lineIndex == len(lines)-1
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, " ") == isFirstOrLast {
			test.Errorf("line %d is %q, want no blank line and every line but the first and the last indented", lineIndex+1, line)
		}
	}
	if lines[0] != "& {" || lines[len(lines)-1] != "}" {
		test.Error("the PowerShell script isn't one block that is run")
	}
}

// AC-4: the port the machine is registered with and the hub address are in
// the script, the address in either family's form.
func TestGenerateWritesThePortAndTheHubAddressIntoThePowerShellScript(test *testing.T) {
	request := windowsRequest(test)
	for _, port := range []int{1, 65535} {
		for _, hubAddress := range []string{"127.0.0.1", "2001:db8::1"} {
			request.AgentPort, request.Settings.HubAddress = port, hubAddress
			want := fmt.Sprintf("\n  $agentPort = '%d'\n  $hubAddress = '%s'\n", port, hubAddress)
			if script := mustGenerate(test, request); !strings.Contains(script, want) {
				test.Errorf("for port %d and hub address %s the PowerShell script is\n%s\nwant it to hold %s", port, hubAddress, script, want)
			}
		}
	}
}

// AC-4: every value in the PowerShell script but the two settings is checked
// before it's written: one that is hostile or not in its format gives an
// error that doesn't quote it, and no bundle.
func TestGenerateRefusesMalformedValuesForThePowerShellScript(test *testing.T) {
	malformedHashes := malformedDigitTexts()
	for name, testCase := range map[string]struct {
		values []string
		write  func(request *Request, value string)
	}{
		"hub pin": {malformedHashes, func(request *Request, value string) { request.HubPin = "sha256:" + value }},
		"token":   {malformedHashes, func(request *Request, value string) { request.Token = value }},
		"release version": {withHostileTexts("0.3.0", "", "../0.3.0"), func(request *Request, value string) {
			request.Release.Version = value
		}},
		"file name": {withHostileTexts("agent.exe", "", "../agent.exe"), func(request *Request, value string) {
			agentArtifact(test, request, "windows", "amd64").FileName = value
		}},
		"binary hash": {malformedHashes, func(request *Request, value string) {
			agentArtifact(test, request, "windows", "amd64").SHA256 = value
		}},
	} {
		for _, value := range testCase.values {
			request := windowsRequest(test)
			testCase.write(&request, value)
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
		request := windowsRequest(test)
		request.AgentPort = port
		if bundle, generateError := Generate(request); generateError == nil || bundle != "" {
			test.Errorf("the agent port %d was accepted", port)
		}
	}
}

// AC-1, AC-3, AC-4: the PowerShell script needs the release files URL and the
// hub address. One that is unset or isn't in its stored form is a missing
// setting whatever the hub's release is, and both are named if both are. With
// them, a missing release is reported with its reason.
func TestGenerateReportsWhatThePowerShellScriptLacks(test *testing.T) {
	const filesURL, hubAddress = "https://example.com/releases", "192.0.2.10"
	refusedURLs := withHostileTexts(filesURL, "", "http://example.com/releases")
	refusedAddresses := withHostileTexts(hubAddress,
		"", "hub.example.com", "192.0.2.0/24", "192.0.2.10,192.0.2.11", "192.0.2.10-192.0.2.20", "Any", "LocalSubnet",
		"fe80::1%'", "0.0.0.0", "::", "::ffff:0.0.0.0", "::ffff:192.0.2.10", "224.0.0.1", "ff02::1", "2001:DB8::1", "2001:db8:0::1")
	mustLack := func(values settings.Values, missingSettings ...settings.Name) {
		test.Helper()
		want := UnavailableError{Code: ProblemSettingMissing, MissingSettings: missingSettings}
		for _, hasRelease := range []bool{true, false} {
			request := windowsRequest(test)
			request.Settings = values
			if !hasRelease {
				request.Release, request.NoReleaseReason = nil, hubrelease.ReasonDevelopmentBuild
			}
			if got := mustBeUnavailable(test, request); !reflect.DeepEqual(got, want) {
				test.Errorf("with the settings %+v, Generate gives %+v, want %+v", values, got, want)
			}
		}
	}
	for _, refusedURL := range refusedURLs {
		mustLack(settings.Values{ReleaseFilesURL: refusedURL, HubAddress: hubAddress}, settings.NameReleaseFilesURL)
	}
	for _, refusedAddress := range refusedAddresses {
		mustLack(settings.Values{ReleaseFilesURL: filesURL, HubAddress: refusedAddress}, settings.NameHubAddress)
	}
	mustLack(settings.Values{}, settings.NameReleaseFilesURL, settings.NameHubAddress)

	request := windowsRequest(test)
	request.Release, request.NoReleaseReason = nil, hubrelease.ReasonSignature
	want := UnavailableError{Code: ProblemNoVerifiedRelease, ReleaseReason: hubrelease.ReasonSignature}
	if got := mustBeUnavailable(test, request); !reflect.DeepEqual(got, want) {
		test.Errorf("without a release, Generate gives %+v, want %+v", got, want)
	}
}

// AC-3: a release without an agent binary for 64-bit Windows has nothing for
// a Windows machine. A parsed manifest always has one, so this release is
// built by hand.
func TestGenerateNeedsAWindowsBinary(test *testing.T) {
	request := windowsRequest(test)
	request.Release = &release.Manifest{Version: "0.3.0", Artifacts: []release.Artifact{
		agentBinaryFor("linux", "amd64"), agentBinaryFor("windows", "arm64"),
		{Component: release.ComponentHub, Kind: release.KindBinary, OS: "windows", Architecture: "amd64"},
	}}
	if got, want := mustBeUnavailable(test, request), (UnavailableError{Code: ProblemArtifactMissing}); !reflect.DeepEqual(got, want) {
		test.Errorf("Generate gives %+v, want %+v", got, want)
	}
}
