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

	"elohim/internal/hub/accounts/accountstest"
	"elohim/internal/shared/release"
	"elohim/internal/shared/release/releasetest"
	"elohim/web"
)

// The values of ELOHIM_BROWSER_TEST_HUB: what the hub of TestHubForBrowserTests
// has when it says that it's ready.
const (
	// browserTestHubWithRelease has a verified release and an agent image
	// repository set, so it makes bundles from the start.
	browserTestHubWithRelease = "withRelease"
	// browserTestHubWithNothingSet has no setting changed: the browser sets it
	// up, from the distribution point that the hub logs.
	browserTestHubWithNothingSet = "withNothingSet"
	// browserTestHubWithFixturePages is the same, but serves the build of the UI
	// in fixturePagesBuild instead of the one that the hub has.
	browserTestHubWithFixturePages = "withFixturePages"
)

// fixturePagesBuild is the folder of the UI's build with its fixture pages (task
// web-build-with-fixtures), from web/, where the browser tests start the hub.
const fixturePagesBuild = "dist-with-fixtures"

// TestHubForBrowserTests is the hub of the browser tests' live flows
// (web/e2e/liveHost.spec.ts and settingsFlow.spec.ts), and of their tests of the
// fixture pages (patterns.spec.ts and screens.spec.ts). Task e2e builds it
// with go test -c and starts it with ELOHIM_BROWSER_TEST_HUB set to what it has at
// the start. The shipped hub trusts only the release keys built into it, and a
// development build has no release, so it can't make a bundle: this one runs as
// v0.3.0, with a release signed by a test key on a loopback distribution point.
// Its data directory and address are ELOHIM_DATA_DIR and ELOHIM_LISTEN. Once it's
// ready, it logs "hub ready for the browser tests" with its address, its setup
// token, in the field that the hub's own log has it in, and the URL of the
// distribution point, whose folder /releases has the release and which answers
// 404 for anything else. It runs until SIGTERM or SIGINT.
func TestHubForBrowserTests(test *testing.T) {
	startMode := os.Getenv("ELOHIM_BROWSER_TEST_HUB")
	switch startMode {
	case browserTestHubWithRelease, browserTestHubWithNothingSet, browserTestHubWithFixturePages:
	case "":
		test.Skip("only the browser tests run this hub (task e2e)")
	default:
		test.Fatalf("ELOHIM_BROWSER_TEST_HUB is %q, want %q, %q or %q",
			startMode, browserTestHubWithRelease, browserTestHubWithNothingSet, browserTestHubWithFixturePages)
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
	uiFiles := web.BuiltUI()
	if startMode == browserTestHubWithFixturePages {
		uiFiles = os.DirFS(fixturePagesBuild)
	}
	hub := startHubSignedOut(test, func(ctx context.Context, logger *slog.Logger) error {
		return run(ctx, config, logger, source, dailyCertificateSchedule(), uiFiles, newBackupFolder(config))
	})
	if startMode == browserTestHubWithRelease {
		// As an admin that is gone again before the browser sets the hub up.
		signIn(test, hub, config.DataDirectory)
		change := fmt.Sprintf(`{"releaseFilesUrl": "%s/releases", "agentImageRepository": "registry.example.com/elohim-agent"}`, distributionPoint.URL)
		if status, body := patchSettings(test, hub.address, change); status != http.StatusOK {
			test.Fatalf("PATCH /api/v1/settings = %d %s, want 200", status, body)
		}
		waitForReleaseStatus(test, hub.address, `"status":"verified"`, time.Minute)
		accountstest.RemoveUsers(test, mainDatabasePath(config.DataDirectory))
	}
	slog.New(slog.NewJSONHandler(os.Stdout, nil)).Info("hub ready for the browser tests",
		"address", hub.address, "setup_token", loggedField(test, hub.logs.String(), noUsersMessage, "setup_token"),
		"distributionPointUrl", distributionPoint.URL)

	<-signalContext.Done()
	if stopError := hub.stop(); stopError != nil {
		test.Fatalf("Run returned %v, want nil; its log:\n%s", stopError, hub.logs.String())
	}
}
