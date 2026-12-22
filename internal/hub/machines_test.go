package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// Tests for spec m1/agent-enrollment; AC numbers refer to it.

// AC-4, AC-6, AC-7: the running hub registers a machine, answering with its
// own identity's pin, lists it, and audits the registration.
func TestRunRegistersAndListsMachines(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)
	hub := startHub(test, dataDirectory, "127.0.0.1:0")
	pin := loggedField(test, hub.logs.String(), "hub identity ready", "pin")

	request, requestError := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://"+hub.address+"/api/v1/machines",
		strings.NewReader(`{"address": "nas.example.com", "displayName": "NAS", "platform": "docker"}`))
	if requestError != nil {
		test.Fatal(requestError)
	}
	request.Header.Set("Content-Type", "application/json")
	setSession(request)
	response, postError := hubClient.Do(request)
	if postError != nil {
		test.Fatal(postError)
	}
	var issued struct {
		MachineID string `json:"machineId"`
		Pin       string `json:"pin"`
		Token     string `json:"token"`
	}
	decodeError := json.NewDecoder(response.Body).Decode(&issued)
	if closeError := response.Body.Close(); decodeError != nil || closeError != nil {
		test.Fatal(errors.Join(decodeError, closeError))
	}
	if response.StatusCode != http.StatusCreated || issued.Pin != pin || len(issued.Token) != 64 {
		test.Errorf("status %d with pin %q, want 201 with the hub identity's pin %q and a token", response.StatusCode, issued.Pin, pin)
	}

	status, body := get(test, "https://"+hub.address+"/api/v1/machines")
	if status != http.StatusOK || !strings.Contains(body, issued.MachineID) || !strings.Contains(body, `"state":"awaitingEnrollment"`) {
		test.Errorf("list is %d %s, want the registered machine awaiting enrollment", status, body)
	}
	if strings.Contains(hub.logs.String(), issued.Token) {
		test.Error("the hub's log holds the token")
	}

	if stopError := hub.stop(); stopError != nil {
		test.Fatalf("Run returned %v, want nil", stopError)
	}
	if actions := auditActions(test, dataDirectory); !slices.Contains(actions, "machine.registered") {
		test.Errorf("audit actions %v, want machine.registered", actions)
	}
}
