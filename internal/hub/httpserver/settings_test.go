package httpserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/modules"
	"elohim/internal/hub/settings"
)

// Tests for spec m1/release-manifest; AC numbers refer to it.

// defaultSwitches is what the settings that are on or off add to a settings response
// while none of them was changed.
const defaultSwitches = `"backupIncludesMetricHistory":true,"developerMode":false`

// defaultRetention is what the retention settings add to a settings response
// while none of them was changed.
const defaultRetention = `"metricsOneMinuteRetentionHours":168,"metricsRawRetentionHours":24,"metricsTenMinuteRetentionHours":720`

// defaultRedirectServers is what the redirect servers add to a settings
// response, after the retention settings, while they weren't changed.
const defaultRedirectServers = `"releaseRedirectServers":["release-assets.githubusercontent.com"]`

// settingsAPI is the real settings operations over a fresh, migrated
// elohim.db and audit.db.
type settingsAPI struct {
	operations operations
	auditLog   *audit.Log
}

// migratedDatabases opens a fresh elohim.db and audit.db, migrated.
func migratedDatabases(test *testing.T) (mainDatabase, auditDatabase *sql.DB) {
	test.Helper()
	testContext := context.Background()
	directory := test.TempDir()
	logger := slog.New(slog.DiscardHandler)
	mainDatabase = openTestDatabase(test, filepath.Join(directory, "elohim.db"))
	migrateError := database.MigrateMain(testContext, mainDatabase, database.MainMigrations(), "v0.1.0", filepath.Join(directory, "snapshots"), logger)
	if migrateError != nil {
		test.Fatal(migrateError)
	}
	auditDatabase = openTestDatabase(test, filepath.Join(directory, "audit.db"))
	if migrateAuditError := database.MigrateAudit(testContext, auditDatabase, database.AuditMigrations(), logger); migrateAuditError != nil {
		test.Fatal(migrateAuditError)
	}
	return mainDatabase, auditDatabase
}

func newSettingsAPI(test *testing.T) settingsAPI {
	test.Helper()
	mainDatabase, auditDatabase := migratedDatabases(test)
	auditLog := audit.New(auditDatabase)
	return settingsAPI{
		operations: operations{
			settings: settings.NewStore(mainDatabase, auditLog, settings.Addresses{}, make(chan struct{}, 1)),
			modules:  modules.NewRegistry(mainDatabase, auditLog, &moduleDialer{}, slog.New(slog.DiscardHandler)),
		},
		auditLog: auditLog,
	}
}

func (api settingsAPI) patch(body string) *httptest.ResponseRecorder {
	request := newRequest(http.MethodPatch, "/api/v1/settings", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.RemoteAddr = "192.0.2.44:51000"
	response, _ := serve(api.operations, request)
	return response
}

// get returns the settings body, checking it's a 200 JSON response.
func (api settingsAPI) get(test *testing.T) string {
	test.Helper()
	response, _ := serve(api.operations, newRequest(http.MethodGet, "/api/v1/settings", nil))
	checkSettingsResponse(test, response)
	return response.Body.String()
}

func checkSettingsResponse(test *testing.T, response *httptest.ResponseRecorder) {
	test.Helper()
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/json" {
		test.Fatalf("status %d, Content-Type %q, want 200 application/json (body %s)",
			response.Code, response.Header().Get("Content-Type"), response.Body.String())
	}
}

// AC-7: the settings start unset, a PATCH sets them (stripping a trailing
// slash), returns them, and null clears one.
func TestSettingsCanBeSetAndCleared(test *testing.T) {
	api := newSettingsAPI(test)
	want := fmt.Sprintf("{%s,%s,%s}", defaultSwitches, defaultRetention, defaultRedirectServers)
	if body := strings.TrimSpace(api.get(test)); body != want {
		test.Errorf("new settings %s, want only %s", body, want)
	}

	response := api.patch(`{"releaseFilesUrl": "https://github.com/owner/elohim/releases/download/", "agentImageRepository": "ghcr.io/owner/elohim-agent"}`)
	checkSettingsResponse(test, response)
	want = fmt.Sprintf(`{"agentImageRepository":"ghcr.io/owner/elohim-agent",%s,%s,"releaseFilesUrl":"https://github.com/owner/elohim/releases/download",%s}`,
		defaultSwitches, defaultRetention, defaultRedirectServers)
	if body := strings.TrimSpace(response.Body.String()); body != want {
		test.Errorf("PATCH returned %s, want %s", body, want)
	}
	if body := strings.TrimSpace(api.get(test)); body != want {
		test.Errorf("GET returned %s, want %s", body, want)
	}

	// An absent field is left as it is; an empty object changes nothing.
	checkSettingsResponse(test, api.patch(`{"agentImageRepository": null}`))
	checkSettingsResponse(test, api.patch(`{}`))
	want = fmt.Sprintf(`{%s,%s,"releaseFilesUrl":"https://github.com/owner/elohim/releases/download",%s}`,
		defaultSwitches, defaultRetention, defaultRedirectServers)
	if body := strings.TrimSpace(api.get(test)); body != want {
		test.Errorf("after clearing, GET returned %s, want %s", body, want)
	}
}

// Spec m1/install-bundles, AC-1: the hub address is set through the API, in
// canonical form, and null clears it.
func TestTheHubAddressCanBeSetAndCleared(test *testing.T) {
	api := newSettingsAPI(test)
	want := fmt.Sprintf(`{%s,"hubAddress":"2001:db8::1",%s,%s}`, defaultSwitches, defaultRetention, defaultRedirectServers)
	response := api.patch(`{"hubAddress": "2001:DB8::1"}`)
	if body := strings.TrimSpace(response.Body.String()); body != want || strings.TrimSpace(api.get(test)) != want {
		test.Errorf("PATCH returned %s and GET %s, want %s", body, api.get(test), want)
	}
	checkSettingsResponse(test, api.patch(`{"hubAddress": null}`))
	if body := strings.TrimSpace(api.get(test)); body != fmt.Sprintf("{%s,%s,%s}", defaultSwitches, defaultRetention, defaultRedirectServers) {
		test.Errorf("after null, GET returned %s, want no hub address", body)
	}
}

// AC-7: each changed setting is audited with its old and new values, as the
// request's user from its source address.
func TestSettingsChangesAreAudited(test *testing.T) {
	api := newSettingsAPI(test)
	api.patch(`{"releaseFilesUrl": "https://example.com/releases"}`)
	api.patch(`{"releaseFilesUrl": "https://example.com/releases", "agentImageRepository": "localhost:5000/elohim-agent"}`)
	api.patch(`{"releaseFilesUrl": "http://example.com/releases"}`)

	records, readError := api.auditLog.Read(context.Background(), 0, audit.MaxPageSize)
	if readError != nil {
		test.Fatal(readError)
	}
	got := make([]string, 0, len(records))
	for _, record := range records {
		if record.Action != "setting.changed" || !isByFixtureUser(record.Entry, "192.0.2.44") ||
			record.TargetType != "setting" {
			test.Errorf("audit entry %+v, want setting.changed by the request's user from 192.0.2.44", record)
		}
		got = append(got, fmt.Sprint(record.TargetID, " ", record.Details["old"], " ", record.Details["new"]))
	}
	want := "releaseFilesUrl <nil> https://example.com/releases|agentImageRepository <nil> localhost:5000/elohim-agent"
	if strings.Join(got, "|") != want {
		test.Errorf("audited %q, want %q", strings.Join(got, "|"), want)
	}
}

// AC-7: an invalid value or body is a 400 problem pointing at each wrong
// field, and changes nothing.
func TestSettingsRejectInvalidInput(test *testing.T) {
	cases := map[string]struct {
		body         string
		wantPointers []string
	}{
		"plain HTTP":                {`{"releaseFilesUrl": "http://example.com/releases"}`, []string{"/releaseFilesUrl"}},
		"user info":                 {`{"releaseFilesUrl": "https://user:secret@example.com/releases"}`, []string{"/releaseFilesUrl"}},
		"query":                     {`{"releaseFilesUrl": "https://example.com/releases?x=1"}`, []string{"/releaseFilesUrl"}},
		"fragment":                  {`{"releaseFilesUrl": "https://example.com/releases#x"}`, []string{"/releaseFilesUrl"}},
		"empty URL":                 {`{"releaseFilesUrl": ""}`, []string{"/releaseFilesUrl"}},
		"long URL":                  {`{"releaseFilesUrl": "https://example.com/` + strings.Repeat("a", 2048) + `"}`, []string{"/releaseFilesUrl"}},
		"repository with no host":   {`{"agentImageRepository": "owner/elohim-agent"}`, []string{"/agentImageRepository"}},
		"repository with a tag":     {`{"agentImageRepository": "ghcr.io/owner/elohim-agent:v0.3.0"}`, []string{"/agentImageRepository"}},
		"repository with a digest":  {`{"agentImageRepository": "ghcr.io/owner/elohim-agent@sha256:` + strings.Repeat("a", 64) + `"}`, []string{"/agentImageRepository"}},
		"repository in upper case":  {`{"agentImageRepository": "ghcr.io/Owner/elohim-agent"}`, []string{"/agentImageRepository"}},
		"both invalid":              {`{"releaseFilesUrl": "ftp://x", "agentImageRepository": "x"}`, []string{"/releaseFilesUrl", "/agentImageRepository"}},
		"one valid, one invalid":    {`{"releaseFilesUrl": "https://example.com/releases", "agentImageRepository": "x"}`, []string{"/agentImageRepository"}},
		"URL as a number":           {`{"releaseFilesUrl": 5}`, []string{"/releaseFilesUrl"}},
		"repository as a list":      {`{"agentImageRepository": ["ghcr.io/owner/elohim-agent"]}`, []string{"/agentImageRepository"}},
		"unknown field":             {`{"hubPort": 1}`, []string{"/hubPort"}},
		"hub address as a name":     {`{"hubAddress": "hub.example"}`, []string{"/hubAddress"}},
		"hub address as a number":   {`{"hubAddress": 5}`, []string{"/hubAddress"}},
		"escape in the URL's path":  {`{"releaseFilesUrl": "https://example.com/a%20b"}`, []string{"/releaseFilesUrl"}},
		"field in the wrong case":   {`{"releaseFilesURL": "https://example.com/releases"}`, []string{"/releaseFilesURL"}},
		"unknown fields, escaped":   {`{"b/c": 1, "a~b": 2}`, []string{"/a~0b", "/b~1c"}},
		"repeated name":             {`{"releaseFilesUrl": "https://example.com/a", "releaseFilesUrl": "https://example.com/b"}`, nil},
		"a list":                    {`[]`, nil},
		"null":                      {`null`, nil},
		"not JSON":                  {`releaseFilesUrl=https://example.com`, nil},
		"empty body":                {``, nil},
		"invalid UTF-8":             {"{\"agentImageRepository\": \"ghcr.io/owner/\xff\"}", nil},
		"redirect servers as text":  {`{"releaseRedirectServers": "assets.example.com"}`, []string{"/releaseRedirectServers"}},
		"redirect server as number": {`{"releaseRedirectServers": ["assets.example.com", 5]}`, []string{"/releaseRedirectServers"}},
		"redirect server as null":   {`{"releaseRedirectServers": [null]}`, []string{"/releaseRedirectServers"}},
		"redirect server as a URL":  {`{"releaseRedirectServers": ["https://secret.example.com"]}`, []string{"/releaseRedirectServers"}},
		"redirect server wildcard":  {`{"releaseRedirectServers": ["*.example.com"]}`, []string{"/releaseRedirectServers"}},
		"developer mode as text":    {`{"developerMode": "true"}`, []string{"/developerMode"}},
		"developer mode as number":  {`{"developerMode": 1}`, []string{"/developerMode"}},
		"control character in URL":  {`{"releaseFilesUrl": "https://example.com/a\u0000b"}`, []string{"/releaseFilesUrl"}},
		"non-ASCII host in the URL": {`{"releaseFilesUrl": "https://bücher.example/releases"}`, []string{"/releaseFilesUrl"}},
	}
	for name, testCase := range cases {
		test.Run(name, func(test *testing.T) {
			api := newSettingsAPI(test)
			api.patch(`{"releaseFilesUrl": "https://example.com/before", "agentImageRepository": "ghcr.io/owner/before"}`)
			before := api.get(test)

			response := api.patch(testCase.body)
			checkProblem(test, response, http.StatusBadRequest)
			var problem Problem
			if decodeError := json.Unmarshal(response.Body.Bytes(), &problem); decodeError != nil {
				test.Fatal(decodeError)
			}
			var gotPointers []string
			if problem.Errors != nil {
				for _, fieldError := range *problem.Errors {
					gotPointers = append(gotPointers, fieldError.Pointer)
					if fieldError.Detail == "" {
						test.Errorf("the error at %s has no detail", fieldError.Pointer)
					}
				}
			}
			if strings.Join(gotPointers, " ") != strings.Join(testCase.wantPointers, " ") {
				test.Errorf("errors point at %v, want %v (body %s)", gotPointers, testCase.wantPointers, response.Body.String())
			}
			if strings.Contains(response.Body.String(), "secret") {
				test.Errorf("body %s quotes the input", response.Body.String())
			}
			if after := api.get(test); after != before {
				test.Errorf("settings %s after a refused change, want them unchanged at %s", after, before)
			}
		})
	}
}

// Spec m1/agent-update, AC-13: the redirect servers start at their default, a
// PATCH replaces them, in stored form, an empty list stays empty, and null
// brings the default back. Every response has them, and each change is audited.
func TestTheRedirectServersCanBeSetEmptiedAndReset(test *testing.T) {
	api := newSettingsAPI(test)
	for _, step := range []struct{ body, want string }{
		{`{}`, defaultRedirectServers},
		{
			`{"releaseRedirectServers": ["Assets.Example.com:443", "mirror.example.com:8443", "assets.example.com"]}`,
			`"releaseRedirectServers":["assets.example.com","mirror.example.com:8443"]`,
		},
		{`{"hubAddress": null}`, `"releaseRedirectServers":["assets.example.com","mirror.example.com:8443"]`},
		{`{"releaseRedirectServers": []}`, `"releaseRedirectServers":[]`},
		{`{"releaseRedirectServers": null}`, defaultRedirectServers},
	} {
		response := api.patch(step.body)
		checkSettingsResponse(test, response)
		want := fmt.Sprintf("{%s,%s,%s}", defaultSwitches, defaultRetention, step.want)
		if body := strings.TrimSpace(response.Body.String()); body != want || strings.TrimSpace(api.get(test)) != want {
			test.Errorf("%s returned %s and GET %s, want %s", step.body, body, api.get(test), want)
		}
	}

	records, readError := api.auditLog.Read(context.Background(), 0, audit.MaxPageSize)
	if readError != nil {
		test.Fatal(readError)
	}
	changes := make([]string, 0, len(records))
	for _, record := range records {
		changes = append(changes, fmt.Sprint(record.Action, " ", record.TargetID, " ", record.Details["old"], " ", record.Details["new"]))
	}
	want := []string{
		"setting.changed releaseRedirectServers [release-assets.githubusercontent.com] [assets.example.com mirror.example.com:8443]",
		"setting.changed releaseRedirectServers [assets.example.com mirror.example.com:8443] []",
		"setting.changed releaseRedirectServers [] [release-assets.githubusercontent.com]",
	}
	if !slices.Equal(changes, want) {
		test.Errorf("audited %q, want %q", changes, want)
	}
}

// Spec m1/module-sdk, AC-13: developer mode is off on a new hub, a PATCH turns it
// on and off, and null is off. Each change is audited, and nothing else.
func TestDeveloperModeCanBeTurnedOnAndOff(test *testing.T) {
	api := newModuleAPI(test)
	patch := func(body string) string {
		response := api.send(http.MethodPatch, "/api/v1/settings", body)
		checkSettingsResponse(test, response)
		return response.Body.String()
	}
	for _, step := range []struct {
		body string
		want bool
	}{
		{`{}`, false},
		{`{"developerMode": true}`, true},
		{`{"hubAddress": null}`, true},
		{`{"developerMode": false}`, false},
		{`{"developerMode": true}`, true},
		{`{"developerMode": null}`, false},
		{`{"developerMode": null}`, false},
	} {
		want := fmt.Sprintf(`"developerMode":%v`, step.want)
		if body := patch(step.body); !strings.Contains(body, want) {
			test.Errorf("%s returned %s, want %s", step.body, body, want)
		}
		if body := api.send(http.MethodGet, "/api/v1/settings", "").Body.String(); !strings.Contains(body, want) {
			test.Errorf("after %s, GET returned %s, want %s", step.body, body, want)
		}
	}
	records := api.auditRecords(test)
	changes := make([]string, 0, len(records))
	for _, record := range records {
		if record.Action != "machine.registered" {
			changes = append(changes, fmt.Sprint(record.Action, " ", record.TargetID, " ", record.Details["old"], " ", record.Details["new"]))
		}
	}
	want := []string{
		"setting.changed developerMode false true", "setting.changed developerMode true false",
		"setting.changed developerMode false true", "setting.changed developerMode true false",
	}
	if !slices.Equal(changes, want) {
		test.Errorf("audited %q, want %q", changes, want)
	}
}

// Spec m1/metrics-store, AC-10: the retention settings are JSON numbers of
// whole hours; null sets the default again, and every response has them.
func TestRetentionSettingsCanBeSetAndReset(test *testing.T) {
	api := newSettingsAPI(test)
	response := api.patch(`{"metricsRawRetentionHours": 48, "metricsOneMinuteRetentionHours": 720, "metricsTenMinuteRetentionHours": 17520}`)
	checkSettingsResponse(test, response)
	want := fmt.Sprintf(`{%s,"metricsOneMinuteRetentionHours":720,"metricsRawRetentionHours":48,"metricsTenMinuteRetentionHours":17520,%s}`,
		defaultSwitches, defaultRedirectServers)
	if body := strings.TrimSpace(response.Body.String()); body != want || strings.TrimSpace(api.get(test)) != want {
		test.Errorf("PATCH returned %s and GET %s, want %s", body, api.get(test), want)
	}

	checkSettingsResponse(test, api.patch(`{"metricsOneMinuteRetentionHours": null, "metricsTenMinuteRetentionHours": null}`))
	want = fmt.Sprintf(`{%s,"metricsOneMinuteRetentionHours":168,"metricsRawRetentionHours":48,"metricsTenMinuteRetentionHours":720,%s}`,
		defaultSwitches, defaultRedirectServers)
	if body := strings.TrimSpace(api.get(test)); body != want {
		test.Errorf("after null, GET returned %s, want %s", body, want)
	}
}

// Spec m1/metrics-store, AC-10: an age that isn't a whole number of hours
// within its bounds, or is out of order with the others, is a 400 problem
// pointing at the fields that were sent, and changes nothing.
func TestRetentionSettingsRejectInvalidInput(test *testing.T) {
	for name, testCase := range map[string]struct {
		body         string
		wantPointers []string
	}{
		"a string":                 {`{"metricsRawRetentionHours": "48"}`, []string{"/metricsRawRetentionHours"}},
		"a boolean":                {`{"metricsRawRetentionHours": true}`, []string{"/metricsRawRetentionHours"}},
		"a fraction":               {`{"metricsRawRetentionHours": 48.5}`, []string{"/metricsRawRetentionHours"}},
		"a whole number as 48.0":   {`{"metricsRawRetentionHours": 48.0}`, []string{"/metricsRawRetentionHours"}},
		"an exponent":              {`{"metricsRawRetentionHours": 4e1}`, []string{"/metricsRawRetentionHours"}},
		"too large for an integer": {`{"metricsTenMinuteRetentionHours": 99999999999999999999}`, []string{"/metricsTenMinuteRetentionHours"}},
		"below the minimum":        {`{"metricsRawRetentionHours": 23}`, []string{"/metricsRawRetentionHours"}},
		"above the maximum":        {`{"metricsOneMinuteRetentionHours": 721}`, []string{"/metricsOneMinuteRetentionHours"}},
		"out of order":             {`{"metricsTenMinuteRetentionHours": 167}`, []string{"/metricsTenMinuteRetentionHours"}},
		"each field wrong": {
			`{"releaseFilesUrl": 1, "metricsTenMinuteRetentionHours": [], "metricsOneMinuteRetentionHours": {}, "metricsRawRetentionHours": ""}`,
			[]string{"/releaseFilesUrl", "/metricsRawRetentionHours", "/metricsOneMinuteRetentionHours", "/metricsTenMinuteRetentionHours"},
		},
	} {
		test.Run(name, func(test *testing.T) {
			api := newSettingsAPI(test)
			before := api.get(test)

			response := api.patch(testCase.body)

			checkProblem(test, response, http.StatusBadRequest)
			var problem Problem
			if decodeError := json.Unmarshal(response.Body.Bytes(), &problem); decodeError != nil {
				test.Fatal(decodeError)
			}
			if problem.Errors == nil {
				test.Fatalf("body %s names no field", response.Body.String())
			}
			pointers := make([]string, 0, len(*problem.Errors))
			for _, fieldError := range *problem.Errors {
				pointers = append(pointers, fieldError.Pointer)
			}
			if strings.Join(pointers, " ") != strings.Join(testCase.wantPointers, " ") {
				test.Errorf("errors point at %v, want %v", pointers, testCase.wantPointers)
			}
			if after := api.get(test); after != before {
				test.Errorf("settings %s after a refused change, want %s", after, before)
			}
		})
	}
}
