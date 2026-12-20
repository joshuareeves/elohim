package hub

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"

	"elohim/internal/shared/release"
	"elohim/internal/shared/release/releasetest"
)

// TestHubForBrowserTests is the hub of the browser tests' live flow
// (web/e2e/liveHost.spec.ts), which task e2e builds with go test -c and starts
// with ELOHIM_BROWSER_TEST_HUB set. The shipped hub trusts only the release
// keys built into it, and a development build has no release, so it can't
// make a bundle: this one runs as v0.3.0, with a release signed by a test key
// on a loopback distribution point, and an agent image repository set. Its
// data directory and address are ELOHIM_DATA_DIR and ELOHIM_LISTEN. Once its
// release is verified, it logs "hub ready for the browser tests" with its
// address, and it runs until SIGTERM or SIGINT.
func TestHubForBrowserTests(test *testing.T) {
	if os.Getenv("ELOHIM_BROWSER_TEST_HUB") == "" {
		test.Skip("only the browser tests run this hub (task e2e)")
	}
	config, configError := LoadConfig(nil, os.Getenv, io.Discard)
	if configError != nil {
		test.Fatal(configError)
	}
	signer := releasetest.NewSigner(test)
	manifestFile := releasetest.Manifest(test, "0.3.0")
	distributionPoint, _ := startDistributionPoint(test, manifestFile, signer.Sign(manifestFile))
	source := releaseSource{
		buildVersion: "v0.3.0", trustedKeys: []release.TrustedKey{signer.TrustedKey(test)}, httpClient: distributionPoint.Client(),
	}
	signalContext, stopSignals := signal.NotifyContext(test.Context(), syscall.SIGTERM, syscall.SIGINT)
	defer stopSignals()
	hub := startHubRunning(test, func(ctx context.Context, logger *slog.Logger) error {
		return run(ctx, config, logger, source)
	})
	change := fmt.Sprintf(`{"releaseFilesUrl": "%s/releases", "agentImageRepository": "registry.example.com/elohim-agent"}`, distributionPoint.URL)
	if status, body := patchSettings(test, hub.address, change); status != http.StatusOK {
		test.Fatalf("PATCH /api/v1/settings = %d %s, want 200", status, body)
	}
	waitForReleaseStatus(test, hub.address, `"status":"verified"`, time.Minute)
	slog.New(slog.NewJSONHandler(os.Stdout, nil)).Info("hub ready for the browser tests", "address", hub.address)

	<-signalContext.Done()
	if stopError := hub.stop(); stopError != nil {
		test.Fatalf("Run returned %v, want nil; its log:\n%s", stopError, hub.logs.String())
	}
}
