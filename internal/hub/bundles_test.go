package hub

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"elohim/internal/shared/release"
	"elohim/internal/shared/release/releasetest"
	"elohim/web"
)

// Tests for spec m1/install-bundles; AC numbers refer to it.

// gatedTransport holds each request back until gate is closed.
type gatedTransport struct {
	gate <-chan struct{}
	next http.RoundTripper
}

func (transport gatedTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	select {
	case <-transport.gate:
		return transport.next.RoundTrip(request)
	case <-request.Context().Done():
		return nil, request.Context().Err()
	}
}

// AC-1, AC-2, AC-3: the running hub registers machines from its start. Their
// responses say that the release files URL is missing until it's set, then
// only that there is no release yet while it's being fetched, and hold a
// bundle with the image digest once the hub has verified its release.
func TestRunGivesInstallBundlesOnceItsReleaseIsVerified(test *testing.T) {
	signer := releasetest.NewSigner(test)
	manifestFile := releasetest.Manifest(test, "0.3.0")
	distributionPoint, _ := startDistributionPoint(test, manifestFile, signer.Sign(manifestFile))
	fetchAllowed := make(chan struct{})
	source := releaseSource{
		buildVersion: "v0.3.0", trustedKeys: []release.TrustedKey{signer.TrustedKey(test)},
		httpClient: &http.Client{Transport: gatedTransport{gate: fetchAllowed, next: distributionPoint.Client().Transport}},
	}
	dataDirectory := ownerOnlyDirectory(test)
	hub := startHubRunning(test, dataDirectory, func(ctx context.Context, logger *slog.Logger) error {
		return run(ctx, testConfig(dataDirectory, "127.0.0.1:0"), logger, source, dailyCertificateSchedule(), web.BuiltUI(), testBackupFolder(dataDirectory))
	})
	pin := loggedField(test, hub.logs.String(), "hub identity ready", "pin")
	if status, body := patchSettings(test, hub.address, `{"agentImageRepository": "localhost:5000/elohim-agent"}`); status != http.StatusOK {
		test.Fatalf("PATCH /api/v1/settings = %d %s, want 200", status, body)
	}

	// The hub dials what is registered, so the ports are the test's own.
	// Nothing answers on them: no agent is enrolled here. A failed close
	// only leaves a port open until the test binary ends.
	firstListener, firstPort := listenLoopback(test)
	defer func() { _ = firstListener.Close() }()
	secondListener, secondPort := listenLoopback(test)
	defer func() { _ = secondListener.Close() }()
	thirdListener, thirdPort := listenLoopback(test)
	defer func() { _ = thirdListener.Close() }()

	// From its first attempt on, the fetcher reports this reason until the
	// first fetch ends, also after the URL is set.
	waitForReleaseStatus(test, hub.address, `"reason":"notConfigured"`, 30*time.Second)
	early := registerMachine(test, hub.address, firstPort)
	if early.Bundle != "" || !strings.Contains(string(early.BundleProblem), `"missingSettings":["releaseFilesUrl"]`) {
		test.Errorf("bundle %q and problem %s, want only the release files URL missing", early.Bundle, early.BundleProblem)
	}

	change := fmt.Sprintf(`{"releaseFilesUrl": "%s/releases"}`, distributionPoint.URL)
	if status, body := patchSettings(test, hub.address, change); status != http.StatusOK {
		test.Fatalf("PATCH /api/v1/settings = %d %s, want 200", status, body)
	}
	fetching := registerMachine(test, hub.address, secondPort)
	if problem := string(fetching.BundleProblem); !strings.Contains(problem, `"code":"noVerifiedRelease"`) || strings.Contains(problem, "releaseReason") {
		test.Errorf("during the first fetch the problem is %s, want noVerifiedRelease without a reason", problem)
	}
	close(fetchAllowed)
	waitForReleaseStatus(test, hub.address, `"status":"verified"`, 30*time.Second)
	issued := registerMachine(test, hub.address, thirdPort)
	for _, want := range []string{
		fmt.Sprintf(`image: "localhost:5000/elohim-agent@sha256:%s"`, strings.Repeat("d", 64)),
		fmt.Sprintf(`ELOHIM_AGENT_HUB_PIN: "%s"`, pin),
		fmt.Sprintf(`ELOHIM_AGENT_TOKEN: "%s"`, issued.Token),
		fmt.Sprintf(`ELOHIM_AGENT_LISTEN: ":%d"`, thirdPort),
	} {
		if !strings.Contains(issued.Bundle, want) {
			test.Errorf("the bundle is\n%s\n(problem %s), want it to hold %s", issued.Bundle, issued.BundleProblem, want)
		}
	}
	if stopError := hub.stop(); stopError != nil {
		test.Fatalf("Run returned %v, want nil", stopError)
	}
	if logs := hub.logs.String(); strings.Contains(logs, issued.Token) || strings.Contains(logs, "elohim-agent-state") {
		test.Error("the hub's log holds the token or the bundle")
	}
}
