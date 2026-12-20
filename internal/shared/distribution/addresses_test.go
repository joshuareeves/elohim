package distribution

import (
	"fmt"
	"strings"
	"testing"
)

// Tests for spec m1/release-manifest; AC numbers refer to it.

// AC-7: a valid release files URL is accepted, in stored form, which never
// ends in a slash.
func TestReleaseFilesURLAcceptsHTTPSURLs(test *testing.T) {
	for _, accepted := range []struct{ input, stored string }{
		{"https://github.com/owner/elohim/releases/download", "https://github.com/owner/elohim/releases/download"},
		{"https://github.com/owner/elohim/releases/download/", "https://github.com/owner/elohim/releases/download"},
		{"https://example.com/releases//", "https://example.com/releases"},
		{"https://example.com///", "https://example.com"},
		{"https://releases.lab.internal", "https://releases.lab.internal"},
		{"https://127.0.0.1:8443/releases", "https://127.0.0.1:8443/releases"},
		{"https://[::1]/releases", "https://[::1]/releases"},
		{"https://example.com/A-Za.z_0~9", "https://example.com/A-Za.z_0~9"},
		{"https://my_registry:8443/releases", "https://my_registry:8443/releases"},
		{"https://example.com/" + strings.Repeat("a", 2048-len("https://example.com/")), "https://example.com/" + strings.Repeat("a", 2048-len("https://example.com/"))},
	} {
		normalized, isValid := NormalizeReleaseFilesURL(accepted.input)
		if !isValid || normalized != accepted.stored {
			test.Errorf("%q gives %q, valid %t, want %q", accepted.input, normalized, isValid, accepted.stored)
		}
	}
}

// AC-7: anything but an HTTPS URL with a host and no user info, query or
// fragment is refused.
func TestReleaseFilesURLRefusesOtherValues(test *testing.T) {
	for _, refused := range []string{
		"",
		"http://example.com/releases",
		"HTTPS://example.com/releases",
		"ftp://example.com/releases",
		"example.com/releases",
		"https://",
		"https:///releases",
		"https://user:password@example.com/releases",
		"https://user@example.com/releases",
		"https://example.com/releases?tag=1",
		"https://example.com/releases?",
		"https://example.com/releases#top",
		"https://example.com/releases#",
		"https://example.com/a b",
		"https://example.com/a\tb",
		"https://example.com/é",
		"https://example.com:port/releases",
		"https://example.com/%zz",
		"https://[:::]/releases",
		"https://example.com/" + strings.Repeat("a", 2049-len("https://example.com/")),
	} {
		if _, isValid := NormalizeReleaseFilesURL(refused); isValid {
			test.Errorf("%q was accepted", refused)
		}
	}
}

// Spec m1/install-bundles, AC-4: a release files URL can't hold a character
// that means something to a shell or to PowerShell, in its host or its path:
// install scripts have it in their text.
func TestReleaseFilesURLRefusesCharactersOfScripts(test *testing.T) {
	for _, character := range "%$`'\"\\(){}<>&|;,!*+=@^[] \t\n\r" {
		for _, refused := range []string{
			fmt.Sprintf("https://example.com/a%cb", character),
			fmt.Sprintf("https://exam%cple.com/a", character),
		} {
			if _, isValid := NormalizeReleaseFilesURL(refused); isValid {
				test.Errorf("%q was accepted", refused)
			}
		}
	}
}

// AC-7: an agent image repository needs an explicit registry host and a
// lower-case path, with no tag or digest.
func TestAgentImageRepositoryRules(test *testing.T) {
	for _, accepted := range []string{
		"ghcr.io/owner/elohim-agent",
		"localhost:5000/elohim-agent",
		"localhost/elohim-agent",
		"registry:5000/elohim-agent",
		"Registry.Lab.Internal/team/elohim_agent",
		"10.0.0.5:65535/a/b/c",
		"ghcr.io/owner/elohim__agent",
		"ghcr.io/owner/elohim---agent.v2",
		"ghcr.io/" + strings.Repeat("a", 255-len("ghcr.io/")),
	} {
		if !IsAgentImageRepository(accepted) {
			test.Errorf("%q was refused", accepted)
		}
	}
	for _, refused := range []string{
		"",
		"elohim-agent",
		"owner/elohim-agent",
		"docker.io",
		"ghcr.io/",
		"ghcr.io/owner/elohim-agent:v0.3.0",
		"ghcr.io/owner/elohim-agent@sha256:" + strings.Repeat("a", 64),
		"ghcr.io/Owner/elohim-agent",
		"ghcr.io/owner//elohim-agent",
		"ghcr.io/owner/elohim-agent/",
		"ghcr.io/owner/-agent",
		"ghcr.io/owner/elohim___agent",
		"ghcr.io/owner/elohim..agent",
		"https://ghcr.io/owner/elohim-agent",
		"localhost:0/elohim-agent",
		"localhost:65536/elohim-agent",
		"-ghcr.io/owner/elohim-agent",
		"ghcr.io:/owner/elohim-agent",
		"ghcr.io/owner/elohim agent",
		"ghcr.io/" + strings.Repeat("a", 256-len("ghcr.io/")),
	} {
		if IsAgentImageRepository(refused) {
			test.Errorf("%q was accepted", refused)
		}
	}
}
