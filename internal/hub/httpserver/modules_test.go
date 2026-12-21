package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/agents"
	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/machines"
	"elohim/internal/hub/modules"
	"elohim/sdk"
	"elohim/sdk/schema"
)

// Tests for spec m1/module-sdk, task f; AC numbers refer to it.

// callText is in every error of the fake dialer, so that a test can look for it
// in what the API answers and logs.
const callText = "text-of-the-call"

// moduleAPI is the real module operations over a registry of one machine, whose
// agent is what the test says it is.
type moduleAPI struct {
	*machineAPI
	dialer    *moduleDialer
	machineID string
	// logs are those of the requests sent.
	logs *strings.Builder
}

// moduleDialer is a dialer with one machine's connection and report, that
// answers capability calls with result or callError.
type moduleDialer struct {
	machineID string
	isUp      bool
	report    agents.ModuleReport
	result    json.RawMessage
	callError error
	// calls are the capability calls, as "module capability input".
	calls  []string
	events []agents.ModuleEvent
}

func (dialer *moduleDialer) Connections() map[string]machines.Connection {
	if !dialer.isUp {
		return nil
	}
	return map[string]machines.Connection{dialer.machineID: {Status: machines.ConnectionUp}}
}

func (dialer *moduleDialer) ModuleReport(string) (agents.ModuleReport, bool) {
	return dialer.report, true
}

func (dialer *moduleDialer) SendModules(string) {}

func (dialer *moduleDialer) RunCapability(_ context.Context, _, moduleID, capabilityName string, input json.RawMessage) (agents.CapabilityResult, error) {
	dialer.calls = append(dialer.calls, fmt.Sprintf("%s %s %s", moduleID, capabilityName, input))
	return agents.CapabilityResult{Result: dialer.result, Duration: 1500 * time.Millisecond}, dialer.callError
}

func (dialer *moduleDialer) ModuleEvents(string) ([]agents.ModuleEvent, uint64) {
	return dialer.events, 0
}

const dockerConfigSchema = `{"type":"object","additionalProperties":false,"properties":{"note":{"type":"string","maxLength":5}}}`

// newModuleAPI returns the API with a machine that is up and whose agent reports
// the module docker.
func newModuleAPI(test *testing.T) moduleAPI {
	test.Helper()
	api := moduleAPI{machineAPI: newMachineAPI(test), logs: &strings.Builder{}}
	api.machineID = api.register(test, `{"address": "nas", "displayName": "NAS", "platform": "docker"}`).MachineID
	description := sdk.Description{
		ID: "docker", Title: "Docker", Version: "1.2", ConfigSchema: json.RawMessage(dockerConfigSchema),
		Capabilities: []sdk.Capability{{Name: "restart", InputSchema: json.RawMessage(`{"type":"object"}`), OutputSchema: json.RawMessage(`{}`)}},
	}
	contract, checkError := schema.CheckDescription(description)
	if checkError != nil {
		test.Fatal(checkError)
	}
	api.dialer = &moduleDialer{machineID: api.machineID, isUp: true, report: agents.ModuleReport{Modules: []agents.ReportedModule{{
		ID: description.ID, Title: description.Title, Version: description.Version, ConfigSchema: description.ConfigSchema,
		Available: true, AvailabilityReason: "found its socket", Contract: contract,
	}}}}
	api.operations.modules = modules.NewRegistry(api.mainDatabase, api.auditLog, api.dialer, slog.New(slog.DiscardHandler))
	return api
}

// send sends a request with a body, or none if it's "".
func (api moduleAPI) send(method, path, body string) *httptest.ResponseRecorder {
	request := newRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response, logs := serve(api.operations, request)
	api.logs.WriteString(logs)
	return response
}

// path returns the path of a resource of the machine.
func (api moduleAPI) path(resource string) string {
	return fmt.Sprintf("/api/v1/machines/%s/%s", api.machineID, resource)
}

// enable enables docker and has the agent run it with its settings.
func (api moduleAPI) enable(test *testing.T) {
	test.Helper()
	if response := api.send(http.MethodPut, api.path("modules/docker"), `{"enabled":true}`); response.Code != http.StatusOK {
		test.Fatalf("enabling the module: %d %s", response.Code, response.Body.String())
	}
	api.dialer.report.Statuses = []agents.ModuleStatus{{ID: "docker", State: agents.ModuleStateRunning, Revision: 1}}
}

func checkBody(test *testing.T, response *httptest.ResponseRecorder, want string) {
	test.Helper()
	if body := strings.TrimSpace(response.Body.String()); response.Code != http.StatusOK || body != want {
		test.Errorf("%d %s, want 200 %s", response.Code, body, want)
	}
}

// AC-8: the API lists the machine's modules with availability, enablement,
// config and state, and a PUT changes the last three and answers with the
// module as it is then.
func TestModulesAreListedAndSaved(test *testing.T) {
	api := newModuleAPI(test)
	entry := func(isEnabled bool, config, state string) string {
		return fmt.Sprintf(`{"availabilityReason":"found its socket","available":true,"config":%s,"configSchema":%s,"enabled":%v,"id":"docker","stale":false,"state":%q,"title":"Docker","version":"1.2"}`,
			config, dockerConfigSchema, isEnabled, state)
	}
	checkBody(test, api.send(http.MethodGet, api.path("modules"), ""), fmt.Sprintf(`{"modules":[%s]}`, entry(false, `{}`, "disabled")))
	checkBody(test, api.send(http.MethodPut, api.path("modules/docker"), `{ "config": { "note": "hi" }, "enabled": true }`), entry(true, `{"note":"hi"}`, "pending"))
	api.dialer.report.Statuses = []agents.ModuleStatus{{ID: "docker", State: agents.ModuleStateRunning, Revision: 1}}
	checkBody(test, api.send(http.MethodGet, api.path("modules"), ""), fmt.Sprintf(`{"modules":[%s]}`, entry(true, `{"note":"hi"}`, "running")))

	// Without a report only what is stored is there.
	api.dialer.report = agents.ModuleReport{Stale: true, Refused: []agents.RefusedModule{{ID: "docker", Reason: agents.ModuleRefusalDescriptionInvalid}}}
	checkBody(test, api.send(http.MethodGet, api.path("modules"), ""),
		`{"modules":[{"available":false,"config":{"note":"hi"},"enabled":true,"id":"docker","stale":true,"state":"unavailable","stateReason":"describeInvalid"}]}`)
	checkBody(test, api.send(http.MethodPut, api.path("modules/docker"), `{"enabled":false}`),
		`{"available":false,"config":{"note":"hi"},"enabled":false,"id":"docker","stale":true,"state":"disabled","stateReason":"describeInvalid"}`)
	api.dialer.report = agents.ModuleReport{}
	if _, deleteError := api.mainDatabase.ExecContext(context.Background(), "DELETE FROM machine_modules"); deleteError != nil {
		test.Fatal(deleteError)
	}
	checkBody(test, api.send(http.MethodGet, api.path("modules"), ""), `{"modules":[]}`)
}

// AC-8: a save that is wrong in itself is a 400 problem pointing at what is
// wrong, and changes nothing.
func TestInvalidModuleSavesAreRefused(test *testing.T) {
	for name, testCase := range map[string]struct {
		module, body string
		wantPointers []string
	}{
		"no enabled":           {"docker", `{}`, []string{"/enabled"}},
		"enabled as null":      {"docker", `{"enabled": null}`, []string{"/enabled"}},
		"enabled as text":      {"docker", `{"enabled": "true"}`, []string{"/enabled"}},
		"config as null":       {"docker", `{"enabled": true, "config": null}`, []string{"/config"}},
		"config as text":       {"docker", `{"enabled": 1, "config": "{}"}`, []string{"/enabled", "/config"}},
		"config not matching":  {"docker", `{"enabled": true, "config": {"note": "too long"}}`, []string{"/config"}},
		"config with unknown":  {"docker", `{"enabled": true, "config": {"other": 1}}`, []string{"/config"}},
		"config name repeated": {"docker", `{"enabled": true, "config": {"note": "a", "note": "b"}}`, nil},
		"unknown field":        {"docker", `{"enabled": true, "revision": 5}`, []string{"/revision"}},
		"a list":               {"docker", `[]`, nil},
		"empty":                {"docker", ``, nil},
		"invalid UTF-8":        {"docker", "{\"enabled\": true, \"config\": {\"note\": \"\xff\"}}", nil},
		"the core":             {"core", `{"enabled": true}`, nil},
		"no module ID":         {"Docker", `{"enabled": true}`, nil},
		"a long module ID":     {strings.Repeat("a", 33), `{"enabled": false}`, nil},
	} {
		test.Run(name, func(test *testing.T) {
			api := newModuleAPI(test)
			response := api.send(http.MethodPut, api.path("modules/"+testCase.module), testCase.body)
			checkProblem(test, response, http.StatusBadRequest)
			var problem Problem
			if decodeError := json.Unmarshal(response.Body.Bytes(), &problem); decodeError != nil {
				test.Fatal(decodeError)
			}
			var pointers []string
			if problem.Errors != nil {
				for _, fieldError := range *problem.Errors {
					pointers = append(pointers, fieldError.Pointer)
				}
			}
			if !slices.Equal(pointers, testCase.wantPointers) {
				test.Errorf("errors point at %v, want %v (body %s)", pointers, testCase.wantPointers, response.Body.String())
			}
			if body := api.send(http.MethodGet, api.path("modules"), "").Body.String(); !strings.Contains(body, `"config":{},`) || !strings.Contains(body, `"enabled":false`) {
				test.Errorf("after the refusal %s, want the module unchanged", body)
			}
		})
	}
}

// AC-8, AC-9, AC-10: what isn't possible now is a 409 problem with its code.
func TestModuleConflictsHaveACode(test *testing.T) {
	const save, run = "modules/docker", "modules/docker/capabilities/restart"
	for _, testCase := range []struct {
		wantCode       string
		change         func(api moduleAPI)
		method, target string
		body           string
	}{
		{"machineNotUp", func(api moduleAPI) { api.dialer.isUp = false }, http.MethodPut, save, `{"enabled":true}`},
		{"moduleNotReported", func(api moduleAPI) { api.dialer.report.Modules = nil }, http.MethodPut, save, `{"enabled":true}`},
		{"moduleNotAvailable", func(api moduleAPI) {
			api.send(http.MethodPut, api.path(save), `{"enabled":false}`)
			api.dialer.report.Modules[0].Available = false
		}, http.MethodPut, save, `{"enabled":true}`},
		{"developerModeOff", func(moduleAPI) {}, http.MethodPut, "modules/diagnostics", `{"enabled":true}`},
		{"developerModeOff", func(moduleAPI) {}, http.MethodPost, "modules/diagnostics/capabilities/echo", `{}`},
		{"moduleDisabled", func(api moduleAPI) { api.send(http.MethodPut, api.path(save), `{"enabled":false}`) }, http.MethodPost, run, `{}`},
		{"moduleNotApplied", func(api moduleAPI) { api.dialer.report.Statuses = nil }, http.MethodPost, run, `{}`},
		{"machineNotUp", func(api moduleAPI) { api.dialer.callError = agents.ErrMachineNotUp }, http.MethodPost, run, `{}`},
		{"moduleNotReported", func(api moduleAPI) { api.dialer.callError = agents.ErrModuleNotReported }, http.MethodPost, run, `{}`},
		{"unknownCapability", func(api moduleAPI) { api.dialer.callError = agents.ErrUnknownCapability }, http.MethodPost, run, `{}`},
	} {
		api := newModuleAPI(test)
		api.enable(test)
		testCase.change(api)
		response := api.send(testCase.method, api.path(testCase.target), testCase.body)
		checkCodedProblem(test, response, http.StatusConflict, testCase.wantCode)
	}
}

// checkCodedProblem is checkProblem for a problem with a code.
func checkCodedProblem(test *testing.T, response *httptest.ResponseRecorder, wantStatus int, wantCode string) {
	test.Helper()
	detail := checkProblem(test, response, wantStatus)
	var problem struct {
		Code string `json:"code"`
	}
	if decodeError := json.Unmarshal(response.Body.Bytes(), &problem); decodeError != nil {
		test.Fatal(decodeError)
	}
	if problem.Code != wantCode || detail == "" {
		test.Errorf("the problem is %s, want the code %s and a detail", response.Body.String(), wantCode)
	}
}

// AC-10: running a capability passes its input on as it came, and answers with
// the module's result and how long the call took.
func TestRunningACapability(test *testing.T) {
	api := newModuleAPI(test)
	api.enable(test)
	api.dialer.result = json.RawMessage(`[1,"two"]`)
	checkBody(test, api.send(http.MethodPost, api.path("modules/docker/capabilities/restart"), `{ "container": "web" }`),
		`{"durationMilliseconds":1500,"result":[1,"two"]}`)
	if want := []string{`docker restart { "container": "web" }`}; !slices.Equal(api.dialer.calls, want) {
		test.Errorf("calls %q, want %q", api.dialer.calls, want)
	}
	records := api.auditRecords(test)
	last := records[len(records)-1]
	if last.Action != "module.capability.run" || last.TargetID != api.machineID || last.TargetName != "NAS" || last.SourceIP == "" ||
		last.Details["module"] != "docker" || last.Details["capability"] != "restart" || len(last.Details) != 2 {
		test.Errorf("audited %+v, want the call with its machine, module and capability only", last)
	}
}

// AC-10, settled: every failure of a call has its status and, for a 502, its
// code. Nothing that the dialer's error says beyond that is answered, logged or
// audited, except why an input is invalid, which is for the caller alone.
func TestCapabilityFailuresHaveTheirStatus(test *testing.T) {
	for _, testCase := range []struct {
		dialerError error
		wantStatus  int
		wantCode    string
	}{
		{agents.ErrInputInvalid, http.StatusBadRequest, ""},
		{agents.ErrTooManyCapabilityCalls, http.StatusTooManyRequests, ""},
		{agents.ErrCapabilityTimedOut, http.StatusGatewayTimeout, ""},
		{agents.ErrModuleFailed, http.StatusBadGateway, "moduleFailed"},
		{agents.ErrResultInvalid, http.StatusBadGateway, "resultInvalid"},
		{agents.ErrResultTooLarge, http.StatusBadGateway, "resultTooLarge"},
		{agents.ErrAgentRefused, http.StatusBadGateway, "agentRefused"},
		{agents.ErrConnectionLost, http.StatusBadGateway, "connectionLost"},
	} {
		api := newModuleAPI(test)
		api.enable(test)
		api.dialer.callError = fmt.Errorf("%w: %s", testCase.dialerError, callText)
		response := api.send(http.MethodPost, api.path("modules/docker/capabilities/restart"), `{}`)
		checkCodedProblem(test, response, testCase.wantStatus, testCase.wantCode)
		isForCaller := errors.Is(testCase.dialerError, agents.ErrInputInvalid)
		if strings.Contains(response.Body.String(), callText) != isForCaller || strings.Contains(api.logs.String(), callText) {
			test.Errorf("%v is answered %s and logged %s; want its text only in the answer to an invalid input", testCase.dialerError, response.Body.String(), api.logs)
		}
		for _, record := range api.auditRecords(test) {
			if strings.Contains(fmt.Sprint(record.Details), callText) {
				test.Errorf("audited %+v, want nothing of the error's text", record)
			}
		}
	}
}

// AC-10: a call that can't be one is refused before it reaches the dialer.
func TestInvalidCapabilityCallsAreRefused(test *testing.T) {
	api := newModuleAPI(test)
	api.enable(test)
	for _, testCase := range []struct{ target, body string }{
		{"modules/core/capabilities/restart", `{}`},
		{"modules/Docker/capabilities/restart", `{}`},
		{"modules/docker/capabilities/Restart", `{}`},
		{"modules/docker/capabilities/" + strings.Repeat("a", 65), `{}`},
		{"modules/docker/capabilities/restart", ``},
		{"modules/docker/capabilities/restart", `{"a"`},
		{"modules/docker/capabilities/restart", "{\"a\":\"\xff\"}"},
	} {
		checkProblem(test, api.send(http.MethodPost, api.path(testCase.target), testCase.body), http.StatusBadRequest)
	}
	if len(api.dialer.calls) != 0 {
		test.Errorf("calls %q, want none", api.dialer.calls)
	}
}

// Settled: a call that ran and couldn't be audited is answered 500, and logged
// as an error.
func TestAnUnauditedCapabilityCallIsAnInternalError(test *testing.T) {
	api := newModuleAPI(test)
	api.enable(test)
	api.operations.modules = modules.NewRegistry(api.mainDatabase, closedAuditLog(test), api.dialer, slog.New(slog.DiscardHandler))
	response := api.send(http.MethodPost, api.path("modules/docker/capabilities/restart"), `{}`)
	if detail := checkProblem(test, response, http.StatusInternalServerError); detail != internalErrorDetail {
		test.Errorf("detail %q, want the generic one", detail)
	}
	if !strings.Contains(api.logs.String(), `"level":"ERROR"`) || !strings.Contains(api.logs.String(), "auditing a capability call") {
		test.Errorf("logged %s, want the failure as an error", api.logs)
	}
}

// closedAuditLog returns an audit log that every append to fails.
func closedAuditLog(test *testing.T) *audit.Log {
	test.Helper()
	pool, openError := database.Open(context.Background(), filepath.Join(test.TempDir(), "closed.db"))
	if openError != nil {
		test.Fatal(openError)
	}
	if closeError := pool.Close(); closeError != nil {
		test.Fatal(closeError)
	}
	return audit.New(pool)
}

// AC-11: the API has the machine's latest events, newest first, by module and
// event.
func TestModuleEventsAreListed(test *testing.T) {
	api := newModuleAPI(test)
	checkBody(test, api.send(http.MethodGet, api.path("events"), ""), `{"events":[]}`)
	receivedAt := time.UnixMilli(1_800_000_000_123)
	api.dialer.events = []agents.ModuleEvent{
		{ID: 3, Module: "docker", Event: "stopped", Summary: "web stopped", Time: receivedAt},
		{ID: 4, Module: "core", Event: "series_limit_reached", Summary: "docker", Time: receivedAt},
	}
	const stopped = `{"event":"stopped","id":3,"module":"docker","summary":"web stopped","time":1800000000123}`
	const limitReached = `{"event":"series_limit_reached","id":4,"module":"core","summary":"docker","time":1800000000123}`
	for query, want := range map[string]string{
		"":                             limitReached + "," + stopped,
		"?module=docker":               stopped,
		"?module=core":                 limitReached,
		"?event=stopped":               stopped,
		"?module=core&event=stopped":   "",
		"?module=docker&event=stopped": stopped,
	} {
		checkBody(test, api.send(http.MethodGet, api.path("events"+query), ""), fmt.Sprintf(`{"events":[%s]}`, want))
	}
	for _, query := range []string{"?module=Docker", "?module=", "?event=", "?event=a-b", "?modul=docker", "?module=docker&module=core", "?limit=5"} {
		if response := api.send(http.MethodGet, api.path("events"+query), ""); response.Code != http.StatusBadRequest {
			test.Errorf("%s gives %d %s, want 400", query, response.Code, response.Body.String())
		}
	}
}

// AC-8, AC-10, AC-11: an unknown machine is a 404 problem in every operation.
func TestModuleOperationsOfAnUnknownMachine(test *testing.T) {
	api := newModuleAPI(test)
	api.machineID = strings.Repeat("a", 26)
	for _, testCase := range []struct{ method, target, body string }{
		{http.MethodGet, "modules", ""},
		{http.MethodPut, "modules/docker", `{"enabled":false}`},
		{http.MethodPost, "modules/docker/capabilities/restart", `{}`},
		{http.MethodGet, "events", ""},
	} {
		checkProblem(test, api.send(testCase.method, api.path(testCase.target), testCase.body), http.StatusNotFound)
	}
}
