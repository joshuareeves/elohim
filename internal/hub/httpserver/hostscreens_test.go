package httpserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/machines"
)

// Tests for spec m1/host-screens; AC numbers refer to it.

func machinePath(machineID string) string { return fmt.Sprintf("/api/v1/machines/%s", machineID) }

func (api *machineAPI) patch(machineID, body string) *httptest.ResponseRecorder {
	request := newRequest(http.MethodPatch, machinePath(machineID), strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.RemoteAddr = "192.0.2.44:51000"
	response, _ := serve(api.operations, request)
	return response
}

// machineFields decodes a response that is one machine.
func machineFields(test *testing.T, response *httptest.ResponseRecorder) map[string]any {
	test.Helper()
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/json" {
		test.Fatalf("status %d, Content-Type %q, want 200 application/json (body %s)",
			response.Code, response.Header().Get("Content-Type"), response.Body.String())
	}
	var fields map[string]any
	if decodeError := json.Unmarshal(response.Body.Bytes(), &fields); decodeError != nil {
		test.Fatal(decodeError)
	}
	return fields
}

func (api *machineAPI) get(test *testing.T, machineID string) map[string]any {
	test.Helper()
	response, _ := serve(api.operations, newRequest(http.MethodGet, machinePath(machineID), nil))
	return machineFields(test, response)
}

// AC-1: one machine is returned as the list has it, with its health and its
// conditions, each with a code, a severity, a reason and, where it's known,
// since when.
func TestGetMachineHasTheShapeOfAListEntry(test *testing.T) {
	api := newMachineAPI(test)
	api.useRelease(test, false)
	machineID := api.registerWithAgent(test, "v0.2.0")
	api.post(updatePath(machineID), "")
	api.connections = map[string]machines.ConnectionStatus{}

	machine := api.get(test, machineID)
	body, _ := api.list(test)
	var listed struct {
		Machines      []map[string]any `json:"machines"`
		NextChipColor string           `json:"nextChipColor"`
	}
	if decodeError := json.Unmarshal([]byte(body), &listed); decodeError != nil {
		test.Fatal(decodeError)
	}
	if len(listed.Machines) != 1 || !reflect.DeepEqual(listed.Machines[0], machine) {
		test.Errorf("the machine is %v, want it as the list has it: %s", machine, body)
	}
	if listed.NextChipColor != "violet" {
		test.Errorf("the next chip color is %q, want violet after one machine with aqua", listed.NextChipColor)
	}
	wantConditions := []any{
		map[string]any{"code": "waitingForAgent", "severity": "informational", "reason": "The hub waits for an agent to enroll with the token."},
		map[string]any{
			"code": "updating", "severity": "informational", "reason": "The agent is being updated.", "since": float64(api.current.UnixMilli()),
		},
	}
	if machine["health"] != "informational" || !reflect.DeepEqual(machine["conditions"], wantConditions) {
		test.Errorf("health %v with %v, want informational with %v", machine["health"], machine["conditions"], wantConditions)
	}
	if machine["chipColor"] != "aqua" || machine["icon"] != "linuxServer" || machine["iconOverride"] != nil {
		test.Errorf("chip color %v, icon %v and override %v, want aqua, linuxServer and none", machine["chipColor"], machine["icon"], machine["iconOverride"])
	}
}

// AC-1: a machine without conditions has an empty list, never null.
func TestHealthyMachineHasNoConditions(test *testing.T) {
	api := newMachineAPI(test)
	api.registerUp(test)
	if body, _ := api.list(test); !strings.Contains(body, `"health":"healthy"`) || !strings.Contains(body, `"conditions":[]`) {
		test.Errorf("listed %s, want it healthy with an empty list of conditions", body)
	}
}

// AC-1, AC-2: an ID that is unknown or malformed is a 404 problem.
func TestUnknownMachineIsA404Problem(test *testing.T) {
	api := newMachineAPI(test)
	api.register(test, `{"address": "nas.example.com", "displayName": "NAS", "platform": "docker"}`)
	for _, unknownID := range []string{strings.Repeat("a", 26), "nas", "..%2F..%2Fversion", "%27%20OR%201=1"} {
		getResponse, _ := serve(api.operations, newRequest(http.MethodGet, machinePath(unknownID), nil))
		for _, response := range []*httptest.ResponseRecorder{getResponse, api.patch(unknownID, `{"displayName": "Other"}`)} {
			if detail := checkProblem(test, response, http.StatusNotFound); detail != "No machine has this ID." {
				test.Errorf("ID %q: detail %q", unknownID, detail)
			}
		}
	}
}

// AC-2: registration takes a chip color, and assigns the least-used one
// without it. The list says which one is next.
func TestRegisterMachineWithAChipColor(test *testing.T) {
	api := newMachineAPI(test)
	chosen := api.register(test, `{"address": "a.example", "displayName": "a", "platform": "docker", "chipColor": "aqua"}`)
	assigned := api.register(test, `{"address": "b.example", "displayName": "b", "platform": "docker"}`)
	if got := api.get(test, chosen.MachineID)["chipColor"]; got != "aqua" {
		test.Errorf("the chosen color is %v, want aqua", got)
	}
	if got := api.get(test, assigned.MachineID)["chipColor"]; got != "violet" {
		test.Errorf("the assigned color is %v, want violet", got)
	}
	if body, _ := api.list(test); !strings.Contains(body, `"nextChipColor":"pink"`) {
		test.Errorf("listed %s, want pink as the next color", body)
	}
	for _, wrongColor := range []string{`"red"`, `"Aqua"`, `""`, `null`, `7`} {
		response := api.post("/api/v1/machines", `{"address": "c.example", "displayName": "c", "platform": "docker", "chipColor": `+wrongColor+`}`)
		checkProblem(test, response, http.StatusBadRequest)
		if pointers := problemPointers(test, response); pointers != "/chipColor" {
			test.Errorf("chip color %s: the errors point at %q, want /chipColor", wrongColor, pointers)
		}
	}
}

// problemPointers returns where a problem's errors point, separated by spaces.
func problemPointers(test *testing.T, response *httptest.ResponseRecorder) string {
	test.Helper()
	var problem Problem
	if decodeError := json.Unmarshal(response.Body.Bytes(), &problem); decodeError != nil {
		test.Fatal(decodeError)
	}
	if problem.Errors == nil {
		return ""
	}
	pointers := make([]string, 0, len(*problem.Errors))
	for _, fieldError := range *problem.Errors {
		pointers = append(pointers, fieldError.Pointer)
	}
	return strings.Join(pointers, " ")
}

// AC-2: PATCH changes the name, color and icon, leaves what is absent, clears
// the override with null, answers with the machine, and audits the caller.
func TestChangeMachine(test *testing.T) {
	api := newMachineAPI(test)
	machineID := api.register(test, `{"address": "nas.example.com", "displayName": "NAS", "platform": "windows"}`).MachineID
	for _, step := range []struct {
		body                                        string
		wantName, wantColor, wantIcon, wantOverride any
	}{
		{`{"displayName": "Büro", "chipColor": "periwinkle", "iconOverride": "raspberryPi"}`, "Büro", "periwinkle", "raspberryPi", "raspberryPi"},
		{`{"iconOverride": "nas"}`, "Büro", "periwinkle", "nas", "nas"},
		{`{"iconOverride": "linuxServer"}`, "Büro", "periwinkle", "linuxServer", "linuxServer"},
		{`{"iconOverride": "windows"}`, "Büro", "periwinkle", "windows", "windows"},
		{`{}`, "Büro", "periwinkle", "windows", "windows"},
		{`{"displayName": "NAS", "iconOverride": null}`, "NAS", "periwinkle", "windows", nil},
	} {
		changed := machineFields(test, api.patch(machineID, step.body))
		if changed["displayName"] != step.wantName || changed["chipColor"] != step.wantColor || changed["icon"] != step.wantIcon ||
			changed["iconOverride"] != step.wantOverride {
			test.Errorf("after %s the machine is %v, want %v, %v, %v and override %v",
				step.body, changed, step.wantName, step.wantColor, step.wantIcon, step.wantOverride)
		}
		// AC-11: the guess, from the platform here, whatever icon is shown.
		if changed["guessedIcon"] != "windows" {
			test.Errorf("after %s the guessed icon is %v, want windows", step.body, changed["guessedIcon"])
		}
		if got := api.get(test, machineID); !reflect.DeepEqual(got, changed) {
			test.Errorf("after %s GET returns %v, want what PATCH answered: %v", step.body, got, changed)
		}
	}
	records := api.auditRecords(test)
	if len(records) != 6 {
		test.Fatalf("%d audit entries, want the registration's and one for each of the 5 changes", len(records))
	}
	for _, record := range records[1:] {
		if record.Action != "machine.changed" || record.SourceIP != "192.0.2.44" || record.TargetID != machineID {
			test.Errorf("audited %+v, want the change from 192.0.2.44", record)
		}
	}
}

// AC-2: a PATCH with anything wrong names every wrong field, and changes and
// audits nothing. Only the icon override may be null.
func TestChangeMachineRejectsInvalidInput(test *testing.T) {
	api := newMachineAPI(test)
	machineID := api.register(test, `{"address": "nas.example.com", "displayName": "NAS", "platform": "docker"}`).MachineID
	before := api.get(test, machineID)
	for body, wantPointers := range map[string]string{
		`{"displayName": ""}`:                                "/displayName",
		`{"displayName": null}`:                              "/displayName",
		`{"displayName": 5}`:                                 "/displayName",
		`{"displayName": " NAS"}`:                            "/displayName",
		`{"displayName": "NAS\u202e"}`:                       "/displayName",
		`{"displayName": "` + strings.Repeat("n", 65) + `"}`: "/displayName",
		`{"chipColor": null}`:                                "/chipColor",
		`{"chipColor": "red"}`:                               "/chipColor",
		`{"chipColor": "Teal"}`:                              "/chipColor",
		`{"chipColor": ["teal"]}`:                            "/chipColor",
		`{"iconOverride": ""}`:                               "/iconOverride",
		`{"iconOverride": "toaster"}`:                        "/iconOverride",
		`{"iconOverride": false}`:                            "/iconOverride",
		`{"address": null}`:                                  "/address",
		`{"address": 7}`:                                     "/address",
		`{"address": "nas_example"}`:                         "/address",
		`{"address": "fe80::1%eth0"}`:                        "/address",
		`{"port": null}`:                                     "/port",
		`{"port": "7475"}`:                                   "/port",
		`{"port": 7475.5}`:                                   "/port",
		`{"port": 1e3}`:                                      "/port",
		`{"port": 0}`:                                        "/port",
		`{"port": 65536}`:                                    "/port",
		`{"port": 99999999999999999999}`:                     "/port",
		`{"address": "other.example", "port": 0}`:            "/port",
		`{"address": "", "port": "x", "displayName": ""}`:    "/port /address /displayName",
		`{"platform": "linux"}`:                              "/platform",
		`{"icon": "nas"}`:                                    "/icon",
		`{"displayName": "Other", "a/b": 1}`:                 "/a~1b",
		`{"displayName": "Other", "chipColor": "red"}`:       "/chipColor",
		`{"displayName": "", "chipColor": "red", "iconOverride": "toaster"}`: "/displayName /chipColor /iconOverride",
		// A wrong type or an unknown name doesn't hide the other wrong values.
		`{"displayName": 5, "chipColor": "red", "iconOverride": "toaster", "zone": 1}`: "/displayName /zone /chipColor /iconOverride",
		`{"displayName": "Other", "displayName": "Another"}`:                           "",
		`[]`:                             "",
		`null`:                           "",
		`not JSON`:                       "",
		``:                               "",
		"{\"displayName\": \"NAS\xff\"}": "",
	} {
		response := api.patch(machineID, body)
		checkProblem(test, response, http.StatusBadRequest)
		if pointers := problemPointers(test, response); pointers != wantPointers {
			test.Errorf("%s: the errors point at %q, want %q", body, pointers, wantPointers)
		}
	}
	if after := api.get(test, machineID); !reflect.DeepEqual(after, before) {
		test.Errorf("after refused changes the machine is %v, want %v", after, before)
	}
	if records := api.auditRecords(test); len(records) != 1 {
		test.Errorf("%d audit entries, want only the registration's", len(records))
	}
}

// AC-11: an address that isn't a hostname gets the words that Settings shows
// at the field ("Settings" in the spec).
func TestAnAddressThatIsNoHostnameSaysWhatToEnter(test *testing.T) {
	api := newMachineAPI(test)
	machineID := api.register(test, `{"address": "nas.example.com", "displayName": "NAS", "platform": "docker"}`).MachineID
	for _, address := range []string{"nas_example", "nas.example.", "10.1", strings.Repeat("a", 254)} {
		response := api.patch(machineID, `{"address": "`+address+`"}`)
		checkProblem(test, response, http.StatusBadRequest)
		var problem Problem
		if decodeError := json.Unmarshal(response.Body.Bytes(), &problem); decodeError != nil {
			test.Fatal(decodeError)
		}
		want := []FieldError{{Pointer: "/address", Detail: "Enter a hostname or an IP address."}}
		if problem.Errors == nil || !reflect.DeepEqual(*problem.Errors, want) {
			test.Errorf("%s: the problem's errors are %v, want %v", address, problem.Errors, want)
		}
	}
}

// AC-2: PATCH changes the address and the port and has the hub dial there. An
// address and port that another machine has is a 409 problem, which changes
// nothing of the rest either; input that is also invalid is a 400.
func TestChangeMachineAddress(test *testing.T) {
	api := newMachineAPI(test)
	machineID := api.register(test, `{"address": "nas.example.com", "displayName": "NAS", "platform": "docker"}`).MachineID
	api.register(test, `{"address": "pi.example.com", "port": 8475, "displayName": "Pi", "platform": "linux"}`)
	api.wokenMachineIDs = nil

	changedFields := machineFields(test, api.patch(machineID, `{"address": "2001:DB8::0010", "port": 8475}`))
	if changedFields["address"] != "2001:db8::10" || changedFields["port"] != float64(8475) || changedFields["displayName"] != "NAS" {
		test.Errorf("the machine is %v, want it at 2001:db8::10 port 8475 and called NAS still", changedFields)
	}
	if len(api.wokenMachineIDs) != 1 || api.wokenMachineIDs[0] != machineID {
		test.Errorf("the dialer was woken for %v, want %s", api.wokenMachineIDs, machineID)
	}

	conflictResponse := api.patch(machineID, `{"address": "PI.example.com", "displayName": "Other"}`)
	if detail := checkProblem(test, conflictResponse, http.StatusConflict); detail != "A machine with this address and port is already registered." {
		test.Errorf("the conflict's detail is %q", detail)
	}
	invalidResponse := api.patch(machineID, `{"address": "pi.example.com", "displayName": ""}`)
	checkProblem(test, invalidResponse, http.StatusBadRequest)
	if pointers := problemPointers(test, invalidResponse); pointers != "/displayName" {
		test.Errorf("a taken address beside an empty name: the errors point at %q, want /displayName", pointers)
	}
	if after := api.get(test, machineID); !reflect.DeepEqual(after, changedFields) {
		test.Errorf("after refused changes the machine is %v, want %v", after, changedFields)
	}
	if records := api.auditRecords(test); len(records) != 3 || len(api.wokenMachineIDs) != 1 {
		test.Errorf("%d audit entries and %d wake-ups, want those of two registrations and one change", len(records), len(api.wokenMachineIDs))
	}
}

// AC-1, AC-2: every value the registry has is one the API declares.
func TestHealthColorsAndIconsAreDeclared(test *testing.T) {
	for _, health := range []machines.Health{
		machines.HealthDown, machines.HealthCritical, machines.HealthWarning, machines.HealthInformational, machines.HealthHealthy,
	} {
		if !MachineHealth(health).Valid() || MachineConditionSeverity(health).Valid() != (health != machines.HealthHealthy) {
			test.Errorf("the API should declare %q as a health, and all but healthy as a severity", health)
		}
	}
	for _, code := range []machines.ConditionCode{
		machines.ConditionDown, machines.ConditionCertificateRejected, machines.ConditionTokenExpired, machines.ConditionTokenRejected,
		machines.ConditionIncompatible, machines.ConditionCertificateExpired, machines.ConditionNoMetrics, machines.ConditionClockSkewed,
		machines.ConditionMetricsDropped, machines.ConditionUpdateFailed, machines.ConditionWaitingForAgent, machines.ConditionEnrolled,
		machines.ConditionUpdating, machines.ConditionUpdateAvailable,
		machines.ConditionCertificateNewerThanRestore, machines.ConditionCertificateOfOtherMachine,
	} {
		if !MachineConditionCode(code).Valid() {
			test.Errorf("the API doesn't declare the condition %q", code)
		}
	}
	for _, icon := range []machines.Icon{machines.IconRaspberryPi, machines.IconWindows, machines.IconNAS, machines.IconLinuxServer} {
		if !MachineIcon(icon).Valid() {
			test.Errorf("the API doesn't declare the icon %q", icon)
		}
	}
	chipColorsInUse := make([]machines.ChipColor, 0, 8)
	for range cap(chipColorsInUse) {
		next := machines.LeastUsedChipColor(chipColorsInUse)
		if !ChipColor(next).Valid() {
			test.Errorf("the API doesn't declare the chip color %q", next)
		}
		chipColorsInUse = append(chipColorsInUse, next)
	}
}

// AC-1: a reason never holds what the agent reported.
func TestReasonsHoldNothingFromTheAgent(test *testing.T) {
	api := newMachineAPI(test)
	api.useRelease(test, false)
	machineID := api.registerWithAgent(test, "v9.9.9-agenttext")
	if response := api.post(updatePath(machineID), ""); response.Code != http.StatusAccepted {
		test.Fatalf("status %d, want 202", response.Code)
	}
	api.current = api.current.Add(10 * time.Minute)
	conditions, encodeError := json.Marshal(api.get(test, machineID)["conditions"])
	if encodeError != nil {
		test.Fatal(encodeError)
	}
	if text := string(conditions); !strings.Contains(text, "updateFailed") || strings.Contains(text, "agenttext") || strings.Contains(text, "0.3.0") {
		test.Errorf("the conditions are %s, want the failed update and no version", text)
	}
}
