package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

// AC-1 of m1/settings-screens: the running hub stores zones, has a machine in
// one until the zone is deleted, and audits it.
func TestRunManagesZones(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)
	hub := startHub(test, dataDirectory, "127.0.0.1:0")
	send := func(method, resource, body string, wantStatus int) []byte {
		test.Helper()
		request, requestError := http.NewRequestWithContext(context.Background(), method,
			fmt.Sprintf("https://%s/api/v1/%s", hub.address, resource), strings.NewReader(body))
		if requestError != nil {
			test.Fatal(requestError)
		}
		request.Header.Set("Content-Type", "application/json")
		setSession(request)
		response, sendError := hubClient.Do(request)
		if sendError != nil {
			test.Fatal(sendError)
		}
		answer, readError := io.ReadAll(response.Body)
		if closeError := response.Body.Close(); readError != nil || closeError != nil {
			test.Fatal(errors.Join(readError, closeError))
		}
		if response.StatusCode != wantStatus {
			test.Fatalf("%s %s answers %d %s, want %d", method, resource, response.StatusCode, answer, wantStatus)
		}
		return answer
	}
	var zone struct {
		ID string `json:"id"`
	}
	if decodeError := json.Unmarshal(send(http.MethodPost, "zones", `{"name": "DMZ", "exposed": true}`, http.StatusCreated), &zone); decodeError != nil {
		test.Fatal(decodeError)
	}
	send(http.MethodPost, "machines",
		fmt.Sprintf(`{"address": "192.0.2.1", "displayName": "NAS", "platform": "docker", "zoneId": "%s"}`, zone.ID), http.StatusCreated)
	if listedZones := string(send(http.MethodGet, "zones", "", http.StatusOK)); !strings.Contains(listedZones, `"machineCount":1`) {
		test.Errorf("listed %s, want one machine in the zone", listedZones)
	}
	send(http.MethodDelete, "zones/"+zone.ID, "", http.StatusNoContent)
	if listedMachines := string(send(http.MethodGet, "machines", "", http.StatusOK)); strings.Contains(listedMachines, "zone") {
		test.Errorf("after the zone was deleted %s are listed, want the machine without one", listedMachines)
	}

	if stopError := hub.stop(); stopError != nil {
		test.Fatalf("Run returned %v, want nil", stopError)
	}
	actions := map[string]struct{}{}
	for _, action := range auditActions(test, dataDirectory) {
		actions[action] = struct{}{}
	}
	for _, want := range []string{"zone.created", "machine.changed", "zone.deleted"} {
		if _, isAudited := actions[want]; !isAudited {
			test.Errorf("audit actions %v, want %s", actions, want)
		}
	}
}
