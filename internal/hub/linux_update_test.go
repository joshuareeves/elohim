//go:build integration

package hub

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"elohim/internal/shared/containertest"
	"elohim/internal/shared/release/releasetest"
)

// Integration test for spec m1/agent-update, AC-5 and AC-6; AC numbers refer
// to it.

// trustingBuildFlags returns the flags of buildAgent for an agent that trusts
// signer's releases and no others. The file with the real keys isn't touched.
func trustingBuildFlags(test *testing.T, signer releasetest.Signer) []string {
	test.Helper()
	trustedKeyPath, pathError := filepath.Abs("../shared/release/trusted-keys.json")
	if pathError != nil {
		test.Fatal(pathError)
	}
	folder := test.TempDir()
	testKeyPath, overlayPath := filepath.Join(folder, "trusted-keys.json"), filepath.Join(folder, "overlay.json")
	overlay, encodeError := json.Marshal(map[string]map[string]string{"Replace": {trustedKeyPath: testKeyPath}})
	if encodeError != nil {
		test.Fatal(encodeError)
	}
	for path, content := range map[string][]byte{testKeyPath: signer.TrustedKeyFile(), overlayPath: overlay} {
		if writeError := os.WriteFile(path, content, 0o600); writeError != nil {
			test.Fatal(writeError)
		}
	}
	return []string{"-overlay", overlayPath}
}

// waitUntilHubLists waits until the hub's machine list contains want, whatever
// the machine's state is. Progress shows the log of the agent on machine, a
// Linux one.
func (environment *installEnvironment) waitUntilHubLists(test *testing.T, machine containertest.Container, want string) {
	test.Helper()
	containertest.WaitUntil(test, agentConnectTimeout, fmt.Sprintf("the hub to list %s", want), func() (progress string, isListed bool) {
		_, body := get(test, fmt.Sprintf("https://%s/api/v1/machines", environment.hub.address))
		if strings.Contains(body, want) {
			return body, true
		}
		return fmt.Sprintf("%s\nthe agent's log:\n%s", body, agentLog(test, machine)), false
	})
}

// AC-5, AC-6: asked through the hub's API, an agent that systemd runs on a
// Debian machine fetches the hub's release, puts it in its own place and ends
// with exit code 10. systemd starts the new version, which keeps the agent's
// identity and connects, with nothing left beside it. A release whose file at
// the distribution point has another hash changes nothing: the agent goes on
// and the hub has the reason. An agent that was started by hand refuses.
func TestLinuxAgentUpdatesItself(test *testing.T) {
	test.Parallel()
	environment := newEmptyInstallEnvironment(test)
	buildFlags := trustingBuildFlags(test, environment.signer)
	firstAgent, secondAgent := buildAgent(test, "0.3.0", buildFlags...), buildAgent(test, "0.3.1", buildFlags...)
	environment.publish(test, "0.3.0", firstAgent)
	environment.startHub(test, "0.3.0")
	machine := environment.startMachine(test)
	registered := environment.register(test, machine.Address)
	mustPaste(test, machine, registered.Bundle)
	environment.waitUntilUp(test, "v0.3.0")
	stateBefore, processIDBefore := readAgentState(test, machine), mainProcessID(test, machine)

	environment.publish(test, "0.3.1", secondAgent)
	environment.startHub(test, "0.3.1")
	environment.waitUntilUp(test, "v0.3.0")
	environment.waitUntilHubLists(test, machine, `"update":{"state":"available","targetVersion":"v0.3.1"}`)
	if status := requestUpdate(test, environment.hub.address, registered.MachineID); status != http.StatusAccepted {
		test.Fatalf("requesting the update = %d, want 202", status)
	}
	environment.waitUntilHubLists(test, machine, `"version":"v0.3.1"`)
	environment.waitUntilUp(test, "v0.3.1")
	if _, body := get(test, fmt.Sprintf("https://%s/api/v1/machines", environment.hub.address)); strings.Contains(body, `"update":`) {
		test.Errorf("after the update the hub lists %s, want no update", body)
	}
	checkInstalled(test, machine, secondAgent)
	if processID := mainProcessID(test, machine); processID == processIDBefore {
		test.Errorf("the agent's process ID is still %s", processID)
	}
	if state := readAgentState(test, machine); !state.PrivateKey.Equal(stateBefore.PrivateKey) || !state.Certificate.Equal(stateBefore.Certificate) {
		test.Error("the update changed the agent's key or certificate")
	}
	if restarts := machine.MustRun(test, "systemctl", "show", "--property", "NRestarts", "--value", "elohim-agent.service"); restarts != "1" {
		test.Errorf("systemd restarted the agent %s times, want once", restarts)
	}
	log := agentLog(test, machine)
	for _, want := range []string{"restarting for an update", "Main process exited, code=exited, status=10"} {
		if !strings.Contains(log, want) {
			test.Errorf("the journal has\n%s\nwant it to hold %q", log, want)
		}
	}

	environment.publish(test, "0.3.2", secondAgent)
	environment.releaseServer.serve("/assets/0.3.2/elohim-agent", fileHandler([]byte("not the agent")))
	environment.startHub(test, "0.3.2")
	environment.waitUntilUp(test, "v0.3.1")
	processIDBefore = mainProcessID(test, machine)
	if status := requestUpdate(test, environment.hub.address, registered.MachineID); status != http.StatusAccepted {
		test.Fatalf("requesting the second update = %d, want 202", status)
	}
	environment.waitUntilHubLists(test, machine, `"failureReason":"hashMismatch"`)
	checkInstalled(test, machine, secondAgent)
	if processID := mainProcessID(test, machine); processID != processIDBefore {
		test.Errorf("after the failed update the agent's process ID is %s, want %s as before", processID, processIDBefore)
	}

	// The same program as a process of its own, which nothing would restart.
	machine.MustRun(test, "systemctl", "stop", "elohim-agent.service")
	machine.MustRun(test, "sh", "-c", `"$1" run --state-dir "$2" --listen ":$3" >/tmp/agent.log 2>&1 &`, "sh",
		agentBinaryPath, agentStateFolder, fmt.Sprint(installedAgentPort))
	environment.startHub(test, "0.3.2")
	environment.waitUntilUp(test, "v0.3.1")
	if status := requestUpdate(test, environment.hub.address, registered.MachineID); status != http.StatusAccepted {
		test.Fatalf("requesting the third update = %d, want 202", status)
	}
	environment.waitUntilHubLists(test, machine, `"failureReason":"notRestartable"`)
	machine.MustRun(test, "sh", "-c", `kill "$(pidof elohim-agent)"`)
}
