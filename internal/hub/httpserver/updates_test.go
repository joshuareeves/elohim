package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/machines"
	"elohim/internal/shared/release/releasetest"
)

// Tests for spec m1/agent-update; AC numbers refer to it.

// registerWithAgent registers a machine that is up and whose agent reported
// agentVersion.
func (api *machineAPI) registerWithAgent(test *testing.T, agentVersion string) string {
	test.Helper()
	machineID := api.register(test, `{"address": "nas.example.com", "displayName": "NAS", "platform": "docker"}`).MachineID
	_, updateError := api.mainDatabase.ExecContext(context.Background(),
		"UPDATE machines SET agent_version = ?, agent_os = 'linux', agent_architecture = 'amd64', agent_hostname = 'nas', agent_protocol_major = 1 WHERE id = ?",
		agentVersion, machineID)
	if updateError != nil {
		test.Fatal(updateError)
	}
	api.connections = map[string]machines.ConnectionStatus{machineID: machines.ConnectionUp}
	return machineID
}

// useUnverifiedRelease gives the hub a release that fails verification.
func (api *machineAPI) useUnverifiedRelease(test *testing.T) {
	test.Helper()
	signer := releasetest.NewSigner(test)
	api.operations.release = loadedFetcher(test, api.mainDatabase, api.auditLog, "v0.3.0", signer, nil, nil)
}

func updatePath(machineID string) string {
	return fmt.Sprintf("/api/v1/machines/%s/update", machineID)
}

// updateFields returns the one listed machine's protocol major and update, as
// the response has them.
func (api *machineAPI) updateFields(test *testing.T) (protocolMajor, update string) {
	test.Helper()
	body, _ := api.list(test)
	var response struct {
		Machines []struct {
			AgentProtocolMajor json.RawMessage `json:"agentProtocolMajor"`
			Update             json.RawMessage `json:"update"`
		} `json:"machines"`
	}
	if decodeError := json.Unmarshal([]byte(body), &response); decodeError != nil || len(response.Machines) != 1 {
		test.Fatalf("listed %s, want one machine (decoding: %v)", body, decodeError)
	}
	return string(response.Machines[0].AgentProtocolMajor), string(response.Machines[0].Update)
}

// AC-3, AC-4, AC-11, AC-13: the endpoint returns 202 and gives the dialer the
// hub's verified release, as its files were signed, with the three settings. The list
// goes from available to updating to failed, with the protocol major beside
// it.
func TestRequestingAnUpdate(test *testing.T) {
	api := newMachineAPI(test)
	api.useRelease(test, false)
	api.setReleaseFilesURL(test)
	api.setAgentImageRepository(test, "ghcr.io/owner/elohim-agent")
	api.setReleaseRedirectServers(test, `["assets.example.com"]`)
	machineID := api.registerWithAgent(test, "v0.2.0")
	if protocolMajor, update := api.updateFields(test); protocolMajor != "1" || update != `{"state":"available","targetVersion":"v0.3.0"}` {
		test.Errorf("before the request the list has protocol major %s and update %s, want 1 and v0.3.0 available", protocolMajor, update)
	}

	response := api.post(updatePath(machineID), "")
	if response.Code != http.StatusAccepted || response.Body.Len() != 0 {
		test.Fatalf("status %d with body %q, want 202 with none", response.Code, response.Body.String())
	}
	order := api.updateOrders[machineID]
	verified := api.operations.release.Status().Verified
	if order.Offer.Version != "0.3.0" || !bytes.Equal(order.Offer.Manifest, verified.ManifestFile) ||
		!bytes.Equal(order.Offer.ManifestSignature, verified.SignatureFile) || len(order.Offer.Manifest) == 0 ||
		order.Offer.ReleaseFilesURL != "https://example.com/releases" || order.Offer.AgentImageRepository != "ghcr.io/owner/elohim-agent" ||
		!slices.Equal(order.Offer.ReleaseRedirectServers, []string{"assets.example.com"}) {
		test.Errorf("the dialer got %+v, want the verified release and its three settings", order.Offer)
	}
	startedAt := api.current.UnixMilli()
	if _, update := api.updateFields(test); update != fmt.Sprintf(`{"startedAt":%d,"state":"updating","targetVersion":"v0.3.0"}`, startedAt) {
		test.Errorf("after the request the update is %s, want it updating since %d", update, startedAt)
	}

	api.current = api.current.Add(10 * time.Minute)
	want := fmt.Sprintf(`{"failureReason":"timeout","startedAt":%d,"state":"failed","targetVersion":"v0.3.0"}`, startedAt)
	if _, update := api.updateFields(test); update != want {
		test.Errorf("after 10 minutes the update is %s, want %s", update, want)
	}
	// Without a verified release there is nothing to compare with.
	api.useUnverifiedRelease(test)
	if _, update := api.updateFields(test); update != "" {
		test.Errorf("without a verified release the update is %s, want none", update)
	}
}

// AC-4 (settled: a missing setting): the hub sends what it has, and leaves it
// to the agent to refuse.
func TestRequestingAnUpdateWithoutSettings(test *testing.T) {
	api := newMachineAPI(test)
	api.useRelease(test, false)
	machineID := api.registerWithAgent(test, "dev")
	if response := api.post(updatePath(machineID), ""); response.Code != http.StatusAccepted {
		test.Fatalf("status %d, want 202", response.Code)
	}
	order, wasSent := api.updateOrders[machineID]
	if !wasSent || order.Offer.ReleaseFilesURL != "" || order.Offer.AgentImageRepository != "" ||
		!slices.Equal(order.Offer.ReleaseRedirectServers, []string{"release-assets.githubusercontent.com"}) {
		test.Errorf("the dialer got %+v, want an offer without addresses and with the default redirect servers", order)
	}
}

// AC-3: each reason not to update a machine now is a 409 problem that says
// which, and an unknown machine a 404. The registry's tests have every cause.
func TestRequestingAnUpdateThatCannotBe(test *testing.T) {
	for name, testCase := range map[string]struct {
		agentVersion string
		prepare      func(api *machineAPI, machineID string)
		wantDetail   string
	}{
		"no verified release": {
			agentVersion: "v0.2.0", prepare: func(api *machineAPI, _ string) { api.useUnverifiedRelease(test) },
			wantDetail: "The hub has no verified release to update to.",
		},
		"not up": {
			agentVersion: "v0.2.0", prepare: func(api *machineAPI, _ string) { api.connections = nil },
			wantDetail: "The machine isn't up.",
		},
		"on the release already": {
			agentVersion: "v0.3.0", prepare: func(*machineAPI, string) {},
			wantDetail: "The machine's agent already runs the hub's release.",
		},
		"in progress": {
			agentVersion: "v0.2.0", prepare: func(api *machineAPI, machineID string) { api.post(updatePath(machineID), "") },
			wantDetail: "An update of this machine is already in progress.",
		},
	} {
		test.Run(name, func(test *testing.T) {
			api := newMachineAPI(test)
			api.useRelease(test, false)
			machineID := api.registerWithAgent(test, testCase.agentVersion)
			testCase.prepare(api, machineID)
			if detail := checkProblem(test, api.post(updatePath(machineID), ""), http.StatusConflict); detail != testCase.wantDetail {
				test.Errorf("detail %q, want %q", detail, testCase.wantDetail)
			}
			records := api.auditRecords(test)
			if last := records[len(records)-1]; last.Action != "machine.update_requested" || last.Result != "failure" {
				test.Errorf("the last audit entry is %+v, want the refused request", last)
			}
		})
	}

	api := newMachineAPI(test)
	api.useRelease(test, false)
	for _, unknownID := range []string{strings.Repeat("a", 26), "nas", "..%2F..%2Fversion"} {
		if detail := checkProblem(test, api.post(updatePath(unknownID), ""), http.StatusNotFound); detail != "No machine has this ID." {
			test.Errorf("ID %q: detail %q", unknownID, detail)
		}
	}
}

// AC-3, AC-11: each cause of a refusal has a text of its own, and every update
// state is one the API declares.
func TestUpdateCausesAndStatesAreDeclared(test *testing.T) {
	refusals := []machines.UpdateRefusal{
		machines.RefusalNoVerifiedRelease, machines.RefusalNotUp, machines.RefusalVersionUnknown, machines.RefusalAlreadyOnRelease,
		machines.RefusalUpdateInProgress,
	}
	details := map[string]struct{}{}
	for _, refusal := range refusals {
		details[updateRefusalDetails[refusal]] = struct{}{}
	}
	if _, hasEmpty := details[""]; hasEmpty || len(details) != len(refusals) || len(updateRefusalDetails) != len(refusals) {
		test.Errorf("the texts are %v, want one for each of %v", updateRefusalDetails, refusals)
	}
	for _, state := range []machines.UpdateState{machines.UpdateAvailable, machines.UpdateRunning, machines.UpdateFailed} {
		if !MachineUpdateState(state).Valid() {
			test.Errorf("the API doesn't declare the update state %q", state)
		}
	}
}

// AC-11: the reasons that openapi.yaml declares are exactly the hub's own
// codes and the agent protocol's, so the three lists stay one.
func TestUpdateFailureReasonsAreOneList(test *testing.T) {
	document, readError := os.ReadFile("../../../api/openapi.yaml")
	if readError != nil {
		test.Fatal(readError)
	}
	_, schema, hasSchema := strings.Cut(string(document), "\n    UpdateFailureReason:\n")
	_, values, hasValues := strings.Cut(schema, "\n      enum:\n")
	if !hasSchema || !hasValues {
		test.Fatal("openapi.yaml has no enum UpdateFailureReason")
	}
	var declared []string
	for line := range strings.Lines(values) {
		value, isValue := strings.CutPrefix(line, "        - ")
		if !isValue {
			break
		}
		declared = append(declared, strings.TrimSpace(value))
	}
	known := make([]string, 0, len(declared))
	for _, failure := range machines.UpdateFailures() {
		known = append(known, string(failure))
	}
	slices.Sort(declared)
	slices.Sort(known)
	if !slices.Equal(declared, known) {
		test.Errorf("openapi.yaml declares the reasons\n%v\nthe hub and the protocol have\n%v", declared, known)
	}
	description, _, _ := strings.Cut(schema, "\n      type: string\n")
	for _, reason := range declared {
		if !strings.Contains(description, fmt.Sprintf("- %s", reason)) && !strings.Contains(description, fmt.Sprintf(", %s:", reason)) {
			test.Errorf("openapi.yaml doesn't describe the reason %s", reason)
		}
	}
}
