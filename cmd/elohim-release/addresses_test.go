package main

import (
	"fmt"
	"io"
	"strings"
	"testing"
)

// addressesArguments is a complete, valid command line, of an owner with capitals.
func addressesArguments() []string {
	return []string{
		"addresses",
		"--version", "0.3.0-beta.1",
		"--server", "https://github.com",
		"--repository", "Some-Owner/Elohim.copy",
		"--registry", "ghcr.io",
	}
}

// Spec m2/release-workflow, AC-3: the addresses come from the repository's name. An image's
// name can't have capitals, so the owner is in lower case there and only there.
func TestAddressesCommand(test *testing.T) {
	var output strings.Builder
	if runError := run(addressesArguments(), &output, io.Discard); runError != nil {
		test.Fatalf("run() = %v", runError)
	}
	const want = "https://github.com/Some-Owner/Elohim.copy/releases/download\nghcr.io/some-owner/elohim-agent\nghcr.io/some-owner/elohim-hub\n"
	if output.String() != want {
		test.Errorf("the addresses are\n%swant\n%s", output.String(), want)
	}
}

// Spec m2/release-workflow, AC-3: what the build puts into a command can't add anything to it.
func TestAddressesCommandRejects(test *testing.T) {
	const anotherFlag = " -X main.other=value"
	for _, testCase := range []struct{ option, value, wantReason string }{
		{"--version", "0.3.0" + anotherFlag, "the version:"},
		{"--version", "v0.3.0", "the version:"},
		{"--version", "0.3.0\n0.4.0", "the version:"},
		{"--version", "$(id)", "the version:"},
		{"--repository", "owner/elohim" + anotherFlag, "isn't an owner and a name"},
		{"--repository", "owner/elohim\n", "isn't an owner and a name"},
		{"--repository", "owner/$(id)", "isn't an owner and a name"},
		{"--repository", "owner", "isn't an owner and a name"},
		{"--repository", "owner/", "isn't an owner and a name"},
		{"--repository", "owner/..", "isn't an owner and a name"},
		{"--repository", "owner/elohim/more", "isn't an owner and a name"},
		{"--repository", "-owner/elohim", "isn't the name of an image"},
		{"--server", "https://github.com" + anotherFlag, "isn't one that a hub fetches releases from"},
		{"--server", "http://github.com", "isn't one that a hub fetches releases from"},
		{"--registry", "ghcr.io" + anotherFlag, "isn't the name of an image"},
		{"--registry", "registry", "isn't the name of an image"},
		{"--registry", "", "--registry is required"},
	} {
		test.Run(fmt.Sprintf("%s %s", testCase.option, testCase.value), func(test *testing.T) {
			arguments := addressesArguments()
			for argumentIndex, argument := range arguments {
				if argument == testCase.option {
					arguments[argumentIndex+1] = testCase.value
				}
			}
			var output strings.Builder
			if runError := run(arguments, &output, io.Discard); runError == nil || !strings.Contains(runError.Error(), testCase.wantReason) || output.String() != "" {
				test.Errorf("run() = %v with the output %q, want no output and an error with %q", runError, output.String(), testCase.wantReason)
			}
		})
	}
}
