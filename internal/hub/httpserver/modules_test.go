package httpserver

import (
	"context"
	"encoding/json"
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
	"elohim/internal/hub/screens"
	"elohim/sdk"
	"elohim/sdk/schema"
)

// Tests for spec m1/module-sdk, task f, and for m1/settings-screens, task b. AC
// numbers refer to the first unless they name the second.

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
		Capabilities: []sdk.Capability{
			{Name: "restart", InputSchema: json.RawMessage(`{"type":"object"}`), OutputSchema: json.RawMessage(`{}`)},
			{Name: "look", ReadOnly: true, InputSchema: json.RawMessage(`{"type":"object"}`), OutputSchema: json.RawMessage(`{}`)},
		},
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
		"enabled as null":      {"docker", `{"enabled": null}`, []string{"/enabled"}},
		"enabled as text":      {"docker", `{"enabled": "true"}`, []string{"/enabled"}},
		"config as null":       {"docker", `{"enabled": true, "config": null}`, []string{"/config"}},
		"config as text":       {"docker", `{"enabled": 1, "config": "{}"}`, []string{"/enabled", "/config"}},
		"config not matching":  {"docker", `{"enabled": true, "config": {"note": "too long"}}`, []string{"/config/note"}},
		"config with unknown":  {"docker", `{"enabled": true, "config": {"other": 1, "note": 2}}`, []string{"/config/note", "/config/other"}},
		"config too large":     {"docker", `{"enabled": true, "config": {"note": "` + strings.Repeat("x", sdk.MaximumConfigSize) + `"}}`, []string{"/config"}},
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

// m1/settings-screens AC-9, settled: a PUT without enabled keeps what is stored:
// an empty object is taken, and a config alone changes only that.
func TestAModuleSaveMayLeaveEnabledOut(test *testing.T) {
	api := newModuleAPI(test)
	checkSaved := func(body, want string) {
		test.Helper()
		response := api.send(http.MethodPut, api.path("modules/docker"), body)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), want) {
			test.Errorf("PUT %s is %d %s, want 200 with %s", body, response.Code, response.Body.String(), want)
		}
	}
	checkSaved(`{}`, `"enabled":false`)
	api.enable(test)
	checkSaved(`{}`, `"enabled":true`)
	checkSaved(`{"config":{"note":"hi"}}`, `"config":{"note":"hi"}`)
	checkSaved(`{"config":{"note":"ho"}}`, `"enabled":true`)
}

// m1/settings-screens AC-2, settled: only the host screen is for a machine. A
// machine that isn't registered, or no ID at all, has the core's screen; another
// screen, an unknown parameter or a repeated one is a 400; a module has no
// screen of its own ID.
func TestTheHostScreenIsForAMachine(test *testing.T) {
	api := newModuleAPI(test)
	validator, compileError := screens.NewValidator()
	if compileError != nil {
		test.Fatal(compileError)
	}
	var validateError error
	api.dialer.report.Modules[0].Panels, validateError = validator.ValidateModule([]byte(`{"section": {"title": "Containers <&>", "group": "workloads", "panels": [
		{"id": "run", "type": "form", "options": {"schema": {"type": "object", "properties": {}}}, "layout": {"span": 6},
		 "binding": {"kind": "capability", "module": "docker", "capability": "restart", "machine": {"route": "machineId"}}}]}}`),
		screens.Module{ID: "docker", Capabilities: map[string]screens.Capability{"restart": {}}})
	if validateError != nil {
		test.Fatal(validateError)
	}
	core := api.send(http.MethodGet, "/api/v1/screens/host", "")
	checkCore := func(when, query string) {
		test.Helper()
		if response := api.send(http.MethodGet, "/api/v1/screens/host"+query, ""); response.Code != http.StatusOK || response.Body.String() != core.Body.String() {
			test.Errorf("%s: %d %s, want the core's screen", when, response.Code, response.Body.String())
		}
	}
	checkCore("a disabled module", "?machine="+api.machineID)
	api.enable(test)
	served := api.send(http.MethodGet, "/api/v1/screens/host?machine="+api.machineID, "")
	var screen struct {
		Sections []struct{ ID, Title string } `json:"sections"`
	}
	if decodeError := json.Unmarshal(served.Body.Bytes(), &screen); decodeError != nil || served.Code != http.StatusOK {
		test.Fatalf("%d %s: %v", served.Code, served.Body.String(), decodeError)
	}
	var titles []string
	for _, section := range screen.Sections {
		if section.ID == "docker--section" {
			titles = append(titles, section.Title)
		}
	}
	if !slices.Equal(titles, []string{"Containers <&>"}) {
		test.Errorf("the module's sections are %q in %s", titles, served.Body.String())
	}
	checkCore("without a machine", "")
	checkCore("an empty ID", "?machine=")
	checkCore("an unknown machine", "?machine=cccccccccccccccccccccccccc")
	checkCore("no ID of a machine", "?machine=..%2Fhosts")

	for _, query := range []string{"host?machines=x", "host?machine=a&machine=b", "fixture?machine=" + api.machineID, "fixture?other=1"} {
		checkProblem(test, api.send(http.MethodGet, "/api/v1/screens/"+query, ""), http.StatusBadRequest)
	}
	for _, path := range []string{"docker", "docker?machine=" + api.machineID} {
		checkProblem(test, api.send(http.MethodGet, "/api/v1/screens/"+path, ""), http.StatusNotFound)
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
// audited.
func TestCapabilityFailuresHaveTheirStatus(test *testing.T) {
	for _, testCase := range []struct {
		dialerError error
		wantStatus  int
		wantCode    string
	}{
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
		if strings.Contains(response.Body.String(), callText) || strings.Contains(api.logs.String(), callText) {
			test.Errorf("%v is answered %s and logged %s; want nothing of its text", testCase.dialerError, response.Body.String(), api.logs)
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

// fieldErrorsOf returns the errors of a 400 problem, as "pointer detail" each.
func fieldErrorsOf(test *testing.T, response *httptest.ResponseRecorder) []string {
	test.Helper()
	checkProblem(test, response, http.StatusBadRequest)
	var problem Problem
	if decodeError := json.Unmarshal(response.Body.Bytes(), &problem); decodeError != nil {
		test.Fatal(decodeError)
	}
	if problem.Errors == nil {
		return nil
	}
	fieldErrors := make([]string, 0, len(*problem.Errors))
	for _, fieldError := range *problem.Errors {
		fieldErrors = append(fieldErrors, fmt.Sprintf("%s %s", fieldError.Pointer, fieldError.Detail))
	}
	return fieldErrors
}

// m1/settings-screens AC-8, settled: the 400 of a config that doesn't match has
// an entry at each field at fault, under /config, also when it's the stored
// config that doesn't. Neither the answer nor the log quotes the values.
func TestConfigErrorsAreAtTheirFields(test *testing.T) {
	api := newModuleAPI(test)
	const secret = "a secret value"
	response := api.send(http.MethodPut, api.path("modules/docker"), fmt.Sprintf(`{"enabled":true,"config":{"note":%q,"b/c":1}}`, secret))
	want := []string{"/config/b~1c Unknown field.", "/config/note Must be at most 5 characters."}
	if fieldErrors := fieldErrorsOf(test, response); !slices.Equal(fieldErrors, want) {
		test.Errorf("errors %q, want %q", fieldErrors, want)
	}
	if strings.Contains(response.Body.String(), secret) || strings.Contains(api.logs.String(), secret) {
		test.Errorf("answered %s and logged %s, want no value in either", response.Body.String(), api.logs)
	}

	// Stored while it matched, and an update of the agent changed the schema.
	if saveResponse := api.send(http.MethodPut, api.path("modules/docker"), `{"enabled":false,"config":{"note":"hi"}}`); saveResponse.Code != http.StatusOK {
		test.Fatalf("storing a config: %d %s", saveResponse.Code, saveResponse.Body.String())
	}
	contract, checkError := schema.CheckDescription(sdk.Description{
		ID: "docker", Title: "Docker", Version: "2",
		ConfigSchema: json.RawMessage(`{"type":"object","required":["socket"],"properties":{"note":{"type":"integer"}}}`),
	})
	if checkError != nil {
		test.Fatal(checkError)
	}
	api.dialer.report.Modules[0].Contract = contract
	want = []string{"/config/note Must be a whole number.", "/config/socket Required."}
	if fieldErrors := fieldErrorsOf(test, api.send(http.MethodPut, api.path("modules/docker"), `{"enabled":true}`)); !slices.Equal(fieldErrors, want) {
		test.Errorf("enabling with a stored config that doesn't match gives the errors %q, want %q", fieldErrors, want)
	}
}

// m1/settings-screens, settled: the 400 of an input that a capability's schema
// refuses has the same entries, with the pointers into the input.
func TestInputErrorsAreAtTheirFields(test *testing.T) {
	api := newModuleAPI(test)
	api.enable(test)
	inputSchema, compileError := schema.Compile([]byte(`{"type":"object","additionalProperties":false,"required":["message"],"properties":{"message":{"type":"string"}}}`))
	if compileError != nil {
		test.Fatal(compileError)
	}
	for input, want := range map[string][]string{
		`{"other":1}`: {"/message Required.", "/other Unknown field."},
		`"text"`:      {" Must be an object."},
	} {
		// As the dialer returns it.
		api.dialer.callError = fmt.Errorf("%w: %w", agents.ErrInputInvalid, inputSchema.Validate([]byte(input), sdk.MaximumInputSize))
		if fieldErrors := fieldErrorsOf(test, api.send(http.MethodPost, api.path("modules/docker/capabilities/restart"), input)); !slices.Equal(fieldErrors, want) {
			test.Errorf("the input %s gives the errors %q, want %q", input, fieldErrors, want)
		}
	}
	if strings.Contains(api.logs.String(), "message") {
		test.Errorf("logged %s, want nothing of why the inputs were refused", api.logs)
	}

	// The faults of anything else, such as a module's result, aren't the
	// caller's to correct or to see.
	api.dialer.callError = fmt.Errorf("checking the result: %w", inputSchema.Validate([]byte(`{}`), sdk.MaximumOutputSize))
	response := api.send(http.MethodPost, api.path("modules/docker/capabilities/restart"), `{}`)
	checkProblem(test, response, http.StatusInternalServerError)
	if strings.Contains(response.Body.String(), "message") {
		test.Errorf("answered %s, want nothing of the result's faults", response.Body.String())
	}
}

// m1/settings-screens AC-2, AC-9: a module whose panels are invalid keeps its
// state, with the reason declarationInvalid and, beside it, what is wrong.
func TestAnInvalidDeclarationIsTheModulesProblem(test *testing.T) {
	api := newModuleAPI(test)
	const declarationProblem = "it doesn't match:\n- \"bogus\""
	api.dialer.report.Modules[0].DeclarationProblem = declarationProblem
	type listing struct {
		Modules []struct {
			State              string  `json:"state"`
			StateReason        *string `json:"stateReason"`
			DeclarationProblem *string `json:"declarationProblem"`
		} `json:"modules"`
	}
	list := func() listing {
		var listed listing
		if decodeError := json.Unmarshal(api.send(http.MethodGet, api.path("modules"), "").Body.Bytes(), &listed); decodeError != nil || len(listed.Modules) != 1 {
			test.Fatalf("listed %+v, %v; want one module", listed, decodeError)
		}
		return listed
	}
	if disabledModule := list().Modules[0]; disabledModule.StateReason != nil || disabledModule.DeclarationProblem != nil {
		test.Errorf("a disabled module is %+v, want neither a reason nor a problem", disabledModule)
	}
	api.enable(test)
	enabledModule := list().Modules[0]
	if enabledModule.State != "running" || enabledModule.StateReason == nil || *enabledModule.StateReason != "declarationInvalid" || enabledModule.DeclarationProblem == nil || *enabledModule.DeclarationProblem != declarationProblem {
		test.Errorf("the module is %+v, want it running with the reason declarationInvalid and the problem", enabledModule)
	}
	if strings.Contains(api.logs.String(), "bogus") || strings.Contains(fmt.Sprint(api.auditRecords(test)), "bogus") {
		test.Errorf("the problem is in the log or the audit log: %s", api.logs)
	}
}

// m1/settings-screens AC-7, settled: a module has the number of machines that it's
// enabled on, 0 for one that nobody has enabled or that doesn't exist, and 400
// for an ID that no module can have.
func TestAModuleHasItsEnabledMachineCount(test *testing.T) {
	api := newModuleAPI(test)
	const target = "/api/v1/modules/docker"
	checkBody(test, api.send(http.MethodGet, target, ""), `{"enabledMachineCount":0}`)
	api.enable(test)
	checkBody(test, api.send(http.MethodGet, target, ""), `{"enabledMachineCount":1}`)
	checkBody(test, api.send(http.MethodGet, "/api/v1/modules/nothing", ""), `{"enabledMachineCount":0}`)
	for _, moduleID := range []string{"core", "Docker", strings.Repeat("a", 33)} {
		checkProblem(test, api.send(http.MethodGet, "/api/v1/modules/"+moduleID, ""), http.StatusBadRequest)
	}
}
