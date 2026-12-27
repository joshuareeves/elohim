package hub

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"elohim/internal/shared/release"
	"elohim/internal/shared/release/releasetest"
	"elohim/web"
)

// Tests for spec m1/release-manifest; AC numbers refer to it.

// AC-7, AC-8, AC-10: the running hub takes the distribution point settings
// through the API and audits them; as a development build it never fetches
// a manifest, which the release status says.
func TestRunServesSettingsAndTheReleaseStatus(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)
	hub := startHub(test, dataDirectory, "127.0.0.1:0")

	status, body := patchSettings(test, hub.address, `{"releaseFilesUrl": "https://127.0.0.1:1/releases", "agentImageRepository": "localhost:5000/elohim-agent"}`)
	if status != http.StatusOK || !strings.Contains(body, `"releaseFilesUrl":"https://127.0.0.1:1/releases"`) {
		test.Errorf("PATCH /api/v1/settings = %d %s, want 200 with the new settings", status, body)
	}

	status, settingsBody := get(test, "https://"+hub.address+"/api/v1/settings")
	if status != http.StatusOK || !strings.Contains(settingsBody, `"agentImageRepository":"localhost:5000/elohim-agent"`) {
		test.Errorf("GET /api/v1/settings = %d %s, want the stored settings", status, settingsBody)
	}
	status, releaseBody := get(test, "https://"+hub.address+"/api/v1/release")
	want := `{"artifacts":[],"reason":"developmentBuild","status":"none","version":"dev"}`
	if status != http.StatusOK || strings.TrimSpace(releaseBody) != want {
		test.Errorf("GET /api/v1/release = %d %s, want 200 %s", status, releaseBody, want)
	}

	if stopError := hub.stop(); stopError != nil {
		test.Fatalf("Run returned %v, want nil", stopError)
	}
	actions := auditActions(test, dataDirectory)
	if !slices.Contains(actions, "setting.changed") || slices.Contains(actions, "release.verification_failed") {
		test.Errorf("audit actions %v, want setting.changed and no release entries", actions)
	}
}

// patchSettings sends a settings change to the hub at address and returns
// the response's status and body.
func patchSettings(test *testing.T, address, change string) (int, string) {
	test.Helper()
	request, requestError := http.NewRequestWithContext(context.Background(), http.MethodPatch, "https://"+address+"/api/v1/settings",
		strings.NewReader(change))
	if requestError != nil {
		test.Fatal(requestError)
	}
	request.Header.Set("Content-Type", "application/json")
	setSession(request)
	response, patchError := hubClient.Do(request)
	if patchError != nil {
		test.Fatal(patchError)
	}
	body, readError := io.ReadAll(response.Body)
	if closeError := response.Body.Close(); readError != nil || closeError != nil {
		test.Fatal(errors.Join(readError, closeError))
	}
	return response.StatusCode, string(body)
}

// waitForReleaseStatus polls the hub's release status until its body
// contains want, failing the test after within.
func waitForReleaseStatus(test *testing.T, address, want string, within time.Duration) string {
	test.Helper()
	deadline := time.Now().Add(within)
	for {
		status, body := get(test, "https://"+address+"/api/v1/release")
		if status == http.StatusOK && strings.Contains(body, want) {
			return body
		}
		if time.Now().After(deadline) {
			test.Fatalf("GET /api/v1/release = %d %s after %v, want %s", status, body, within, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// startDistributionPoint serves the files of release 0.3.0 under /releases
// on a loopback HTTPS server until the test ends, and counts the requests.
func startDistributionPoint(test *testing.T, manifestFile, signatureFile []byte) (*httptest.Server, *atomic.Int64) {
	test.Helper()
	var requestCount atomic.Int64
	distributionPoint := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requestCount.Add(1)
		switch request.URL.Path {
		case "/releases/v0.3.0/manifest.json":
			_, _ = writer.Write(manifestFile) // a failed write fails the fetch, which the test sees
		case "/releases/v0.3.0/manifest.json.minisig":
			_, _ = writer.Write(signatureFile)
		default:
			http.NotFound(writer, request)
		}
	}))
	test.Cleanup(distributionPoint.Close)
	return distributionPoint, &requestCount
}

// AC-8, AC-9: a hub with a release version, started before the release
// files URL is set, verifies its release from a loopback HTTPS distribution
// point as soon as the URL is set. Started again, it has the stored copy
// verified before it serves, without fetching.
func TestRunVerifiesItsReleaseAndLoadsItBeforeServingOnRestart(test *testing.T) {
	signer := releasetest.NewSigner(test)
	manifestFile := releasetest.Manifest(test, "0.3.0")
	signatureFile := signer.Sign(manifestFile)
	distributionPoint, requestCount := startDistributionPoint(test, manifestFile, signatureFile)
	dataDirectory := ownerOnlyDirectory(test)
	source := releaseSource{
		buildVersion: "v0.3.0", trustedKeys: []release.TrustedKey{signer.TrustedKey(test)}, httpClient: distributionPoint.Client(),
	}
	startReleaseHub := func() runningHub {
		return startHubRunning(test, dataDirectory, func(ctx context.Context, logger *slog.Logger) error {
			return run(ctx, testConfig(dataDirectory, "127.0.0.1:0"), logger, source, dailyCertificateSchedule(), web.BuiltUI(), testBackupFolder(dataDirectory))
		})
	}

	hub := startReleaseHub()
	waitForReleaseStatus(test, hub.address, `"reason":"notConfigured"`, 10*time.Second)
	if status, body := patchSettings(test, hub.address, `{"releaseFilesUrl": "`+distributionPoint.URL+`/releases"}`); status != http.StatusOK {
		test.Fatalf("PATCH /api/v1/settings = %d %s, want 200", status, body)
	}
	// The fetcher's next attempt is at least 8 seconds away (10 s less 20%
	// jitter), so verifying sooner takes the settings change waking it.
	verified := waitForReleaseStatus(test, hub.address, `"status":"verified"`, 5*time.Second)
	if !strings.Contains(verified, `"version":"v0.3.0"`) || !strings.Contains(verified, `"fetchedAt":`) {
		test.Errorf("release status %s, want verified v0.3.0 with its fetch time", verified)
	}
	if stopError := hub.stop(); stopError != nil {
		test.Fatalf("Run returned %v, want nil", stopError)
	}

	fetched := requestCount.Load()
	restarted := startReleaseHub()
	status, body := get(test, "https://"+restarted.address+"/api/v1/release")
	if status != http.StatusOK || !strings.Contains(body, `"status":"verified"`) {
		test.Errorf("the restarted hub's first release status is %d %s, want verified from the stored copy", status, body)
	}
	if stopError := restarted.stop(); stopError != nil {
		test.Fatalf("Run returned %v, want nil", stopError)
	}
	if requests := requestCount.Load(); requests != fetched {
		test.Errorf("the restarted hub made %d requests to the distribution point, want none", requests-fetched)
	}
	imports := 0
	for _, action := range auditActions(test, dataDirectory) {
		if action == "release.imported" {
			imports++
		}
	}
	if imports != 1 {
		test.Errorf("%d release.imported entries, want 1: loading the stored copy isn't an import", imports)
	}
}
