package hub

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"elohim/internal/agent"
	"elohim/internal/shared/release"
	"elohim/internal/shared/release/releasetest"
	"elohim/web"
)

// Tests for spec m1/agent-update; AC numbers refer to it.

// requestUpdate asks the hub at address to update the machine and returns the
// response's status.
func requestUpdate(test *testing.T, address, machineID string) int {
	test.Helper()
	request, requestError := http.NewRequestWithContext(context.Background(), http.MethodPost,
		fmt.Sprintf("https://%s/api/v1/machines/%s/update", address, machineID), nil)
	if requestError != nil {
		test.Fatal(requestError)
	}
	setSession(request)
	response, postError := hubClient.Do(request)
	if postError != nil {
		test.Fatal(postError)
	}
	if closeError := response.Body.Close(); closeError != nil {
		test.Fatal(closeError)
	}
	return response.StatusCode
}

// waitForMachineList polls the hub's machine list until it contains want.
func waitForMachineList(test *testing.T, hub runningHub, want string) {
	test.Helper()
	waitForAnswer(test, hub, "/api/v1/machines", want)
}

// waitForMachine polls one machine until the hub's answer contains want: for a
// test with several machines, where the list doesn't say whose want is.
func waitForMachine(test *testing.T, hub runningHub, machineID, want string) {
	test.Helper()
	waitForAnswer(test, hub, fmt.Sprintf("/api/v1/machines/%s", machineID), want)
}

// waitForAnswer polls a path of the hub's until the answer contains want.
func waitForAnswer(test *testing.T, hub runningHub, path, want string) {
	test.Helper()
	body := ""
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if _, body = get(test, fmt.Sprintf("https://%s%s", hub.address, path)); strings.Contains(body, want) {
			return
		}
	}
	test.Fatalf("%s is %s, want %s in it; hub logs:\n%s", path, body, want, hub.logs.String())
}

// AC-3, AC-4, AC-11: the running hub sends a real agent its verified release
// when the API asks for an update. An agent that can install one checks it and
// starts with the artifact for this platform, and one that can't yet refuses,
// which the list and the audit log show.
func TestRunUpdatesAnAgentOnRequest(test *testing.T) {
	signer := releasetest.NewSigner(test)
	manifestFile := releasetest.Manifest(test, "0.3.0")
	distributionPoint, _ := startDistributionPoint(test, manifestFile, signer.Sign(manifestFile))
	trustedKeys := []release.TrustedKey{signer.TrustedKey(test)}
	dataDirectory := ownerOnlyDirectory(test)
	source := releaseSource{buildVersion: "v0.3.0", trustedKeys: trustedKeys, httpClient: distributionPoint.Client()}
	hub := startHubRunning(test, dataDirectory, func(ctx context.Context, logger *slog.Logger) error {
		return run(ctx, testConfig(dataDirectory, "127.0.0.1:0"), logger, source, dailyCertificateSchedule(), web.BuiltUI(), testBackupFolder(dataDirectory))
	})
	releaseFilesURL := fmt.Sprintf("%s/releases", distributionPoint.URL)
	if status, body := patchSettings(test, hub.address, fmt.Sprintf(`{"releaseFilesUrl": "%s"}`, releaseFilesURL)); status != http.StatusOK {
		test.Fatalf("PATCH /api/v1/settings = %d %s, want 200", status, body)
	}
	waitForReleaseStatus(test, hub.address, `"status":"verified"`, 10*time.Second)

	discardLogger := slog.New(slog.DiscardHandler)
	installed := make(chan agent.Update, 1)
	installing := agent.NewUpdater(agent.PackagingNative, trustedKeys, func(ctx context.Context, update agent.Update) error {
		installed <- update
		<-ctx.Done()
		return ctx.Err()
	}, discardLogger)
	listener, port := listenLoopback(test)
	updatable := registerMachine(test, hub.address, port)
	startAgentWith(test, listener, updatable, agent.NewMetricBuffer(time.Now, discardLogger), installing, newModuleHost(test, nil))
	waitForMachineList(test, hub, `"state":"up"`)
	waitForMachineList(test, hub, `"update":{"state":"available","targetVersion":"v0.3.0"}`)
	waitForMachineList(test, hub, `"agentProtocolMajor":1`)
	if status := requestUpdate(test, hub.address, updatable.MachineID); status != http.StatusAccepted {
		test.Fatalf("requesting the update = %d, want 202", status)
	}
	select {
	case update := <-installed:
		wantFile := fmt.Sprintf("elohim-agent-%s-%s", runtime.GOOS, runtime.GOARCH)
		if update.Version != "0.3.0" || update.Artifact.FileName != wantFile || update.ReleaseFilesURL != releaseFilesURL {
			test.Errorf("the agent installs %+v, want %s of 0.3.0 from %s", update, wantFile, releaseFilesURL)
		}
	case <-time.After(20 * time.Second):
		test.Fatalf("the agent wasn't updated; hub logs:\n%s", hub.logs.String())
	}
	waitForMachineList(test, hub, `"state":"updating"`)

	secondListener, secondPort := listenLoopback(test)
	refusing := registerMachine(test, hub.address, secondPort)
	startAgent(test, secondListener, refusing)
	// The agent's report, and with it the update, is listed a moment before the
	// machine is up, and until then the hub refuses to update it.
	waitForMachine(test, hub, refusing.MachineID, `"state":"up"`)
	waitForMachine(test, hub, refusing.MachineID, `"update":{"state":"available"`)
	if status := requestUpdate(test, hub.address, refusing.MachineID); status != http.StatusAccepted {
		test.Fatalf("requesting the second update = %d, want 202", status)
	}
	waitForMachineList(test, hub, `"failureReason":"packagingUnsupported"`)

	if stopError := hub.stop(); stopError != nil {
		test.Fatalf("Run returned %v, want nil", stopError)
	}
	actions := slices.DeleteFunc(auditActions(test, dataDirectory), func(action string) bool { return !strings.HasPrefix(action, "machine.update_") })
	if want := []string{"machine.update_requested", "machine.update_requested", "machine.update_failed"}; !slices.Equal(actions, want) {
		test.Errorf("audit actions %v, want %v", actions, want)
	}
}
