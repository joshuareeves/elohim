package hub

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/settings"
	"elohim/internal/shared/release"
	"elohim/internal/shared/release/releasetest"
	"elohim/web"
)

// Tests for spec m2/release-workflow, AC-11: a hub that was built with the addresses
// of its release.

// AC-11: a hub on which nobody entered anything verifies its manifest from the address
// that it was built with. It then gives an install command for Linux and a compose.yaml
// for Docker that have its addresses. The API shows them like entered ones, also after
// another value was cleared again.
func TestReleaseBuildNeedsNoSettingsToAddMachines(test *testing.T) {
	signer := releasetest.NewSigner(test)
	manifestFile := releasetest.Manifest(test, "0.3.0")
	distributionPoint, _ := startDistributionPoint(test, manifestFile, signer.Sign(manifestFile))
	releaseFilesURL := fmt.Sprintf("%s/releases", distributionPoint.URL)
	source := releaseSource{
		buildVersion: "v0.3.0", builtInAddresses: settings.Addresses{ReleaseFilesURL: releaseFilesURL, AgentImageRepository: "localhost:5000/elohim-agent"},
		trustedKeys: []release.TrustedKey{signer.TrustedKey(test)}, httpClient: distributionPoint.Client(),
	}
	dataDirectory := ownerOnlyDirectory(test)
	hub := startHubRunning(test, dataDirectory, func(ctx context.Context, logger *slog.Logger) error {
		return run(ctx, testConfig(dataDirectory, "127.0.0.1:0"), logger, source, dailyCertificateSchedule(), web.BuiltUI(), testBackupFolder(dataDirectory))
	})
	waitForReleaseStatus(test, hub.address, `"status":"verified"`, 30*time.Second)

	// The hub dials what is registered, so the ports are the test's own.
	// Nothing answers on them. A failed close only leaves a port open until
	// the test binary ends.
	linuxListener, linuxPort := listenLoopback(test)
	defer func() { _ = linuxListener.Close() }()
	dockerListener, dockerPort := listenLoopback(test)
	defer func() { _ = dockerListener.Close() }()
	onLinux := requestCredentials(test, fmt.Sprintf("https://%s/api/v1/machines", hub.address),
		fmt.Sprintf(`{"address": "127.0.0.1", "port": %d, "displayName": "Linux", "platform": "linux"}`, linuxPort), http.StatusCreated)
	if !strings.Contains(onLinux.Bundle, releaseFilesURL) {
		test.Errorf("the bundle for Linux is\n%s\n(problem %s), want it to fetch from %s", onLinux.Bundle, onLinux.BundleProblem, releaseFilesURL)
	}
	inDocker := registerMachine(test, hub.address, dockerPort)
	if wantImage := fmt.Sprintf(`image: "localhost:5000/elohim-agent@sha256:%s"`, strings.Repeat("d", 64)); !strings.Contains(inDocker.Bundle, wantImage) {
		test.Errorf("the compose.yaml is\n%s\n(problem %s), want it to have %s", inDocker.Bundle, inDocker.BundleProblem, wantImage)
	}

	checkURL := func(status int, body, wantURL string) {
		test.Helper()
		if status != http.StatusOK || !strings.Contains(body, fmt.Sprintf(`"releaseFilesUrl":"%s"`, wantURL)) ||
			!strings.Contains(body, `"agentImageRepository":"localhost:5000/elohim-agent"`) {
			test.Errorf("/api/v1/settings answers %d %s, want 200 with the release files URL %s and the built-in image", status, body, wantURL)
		}
	}
	status, body := get(test, fmt.Sprintf("https://%s/api/v1/settings", hub.address))
	checkURL(status, body, releaseFilesURL)
	status, body = patchSettings(test, hub.address, `{"releaseFilesUrl": "https://127.0.0.1:1/other"}`)
	checkURL(status, body, "https://127.0.0.1:1/other")
	status, body = patchSettings(test, hub.address, `{"releaseFilesUrl": null}`)
	checkURL(status, body, releaseFilesURL)
	if stopError := hub.stop(); stopError != nil {
		test.Fatalf("Run returned %v, want nil", stopError)
	}
}

// refusingTransport fails the test on any request.
type refusingTransport struct {
	test *testing.T
}

func (transport refusingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	transport.test.Errorf("the hub sent a request to %s, want none", request.URL)
	return nil, errors.New("the test allows no requests")
}

// AC-11: a build without a release version contacts nobody, not even with addresses
// that it was built with or that somebody enters. It doesn't show the former either.
func TestBuildWithoutAVersionContactsNobody(test *testing.T) {
	source := releaseSource{
		buildVersion:     "dev",
		builtInAddresses: settings.Addresses{ReleaseFilesURL: "https://127.0.0.1:1/releases", AgentImageRepository: "localhost:5000/elohim-agent"},
		httpClient:       &http.Client{Transport: refusingTransport{test}},
	}
	dataDirectory := ownerOnlyDirectory(test)
	hub := startHubRunning(test, dataDirectory, func(ctx context.Context, logger *slog.Logger) error {
		return run(ctx, testConfig(dataDirectory, "127.0.0.1:0"), logger, source, dailyCertificateSchedule(), web.BuiltUI(), testBackupFolder(dataDirectory))
	})
	if status, body := get(test, fmt.Sprintf("https://%s/api/v1/settings", hub.address)); status != http.StatusOK ||
		strings.Contains(body, "releaseFilesUrl") || strings.Contains(body, "agentImageRepository") {
		test.Errorf("GET /api/v1/settings = %d %s, want 200 without addresses", status, body)
	}
	if status, body := patchSettings(test, hub.address, `{"releaseFilesUrl": "https://127.0.0.1:1/entered"}`); status != http.StatusOK {
		test.Errorf("PATCH /api/v1/settings = %d %s, want 200", status, body)
	}
	waitForReleaseStatus(test, hub.address, `"reason":"developmentBuild"`, 10*time.Second)
	// Only then nothing of the hub runs any more that could still send one.
	if stopError := hub.stop(); stopError != nil {
		test.Fatalf("Run returned %v, want nil", stopError)
	}
	if actions := auditActions(test, dataDirectory); slices.Contains(actions, "release.verification_failed") {
		test.Errorf("audit actions %v, want no release entries", actions)
	}
}

// AC-11: a hub that was built with only one of its addresses, or with one that the
// rules refuse, doesn't start, and says which one it is. It leaves no data folder.
func TestReleaseBuildWithWrongAddressesDoesNotStart(test *testing.T) {
	for name, testCase := range map[string]struct {
		builtIn  settings.Addresses
		wantPart string
	}{
		"only the URL":    {settings.Addresses{ReleaseFilesURL: "https://127.0.0.1:1/releases"}, "without an agent image repository"},
		"only the image":  {settings.Addresses{AgentImageRepository: "localhost:5000/elohim-agent"}, "without a release files URL"},
		"a refused URL":   {settings.Addresses{ReleaseFilesURL: "http://127.0.0.1:1", AgentImageRepository: "localhost:5000/elohim-agent"}, `"http://127.0.0.1:1"`},
		"a refused image": {settings.Addresses{ReleaseFilesURL: "https://127.0.0.1:1", AgentImageRepository: "elohim-agent"}, `"elohim-agent"`},
	} {
		test.Run(name, func(test *testing.T) {
			// Only a hub that starts gets to its end.
			timeoutContext, cancelTimeout := context.WithTimeout(test.Context(), 5*time.Second)
			defer cancelTimeout()
			dataDirectory := filepath.Join(test.TempDir(), "data")
			source := releaseSource{buildVersion: "v0.3.0", builtInAddresses: testCase.builtIn, httpClient: &http.Client{Transport: refusingTransport{test}}}

			startError := run(timeoutContext, testConfig(dataDirectory, "127.0.0.1:0"), slog.New(slog.DiscardHandler), source, dailyCertificateSchedule(), web.BuiltUI(), testBackupFolder(dataDirectory))
			if startError == nil || !strings.Contains(startError.Error(), testCase.wantPart) {
				test.Errorf("run returned %v, want an error with %q", startError, testCase.wantPart)
			}
			if _, inspectError := os.Stat(dataDirectory); !errors.Is(inspectError, os.ErrNotExist) {
				test.Errorf("the hub made its data folder (%v), want it to stop before that", inspectError)
			}
		})
	}
}
