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
	"strings"
	"testing"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/settings"
)

// Tests for spec m1/release-manifest; AC numbers refer to it.

// settingsAPI is the real settings operations over a fresh, migrated
// elohim.db and audit.db.
type settingsAPI struct {
	operations operations
	auditLog   *audit.Log
}

// migratedDatabases opens a fresh elohim.db and audit.db, migrated.
func migratedDatabases(test *testing.T) (*sql.DB, *audit.Log) {
	test.Helper()
	testContext := context.Background()
	directory := test.TempDir()
	logger := slog.New(slog.DiscardHandler)
	mainDatabase := openTestDatabase(test, filepath.Join(directory, "elohim.db"))
	migrateError := database.MigrateMain(testContext, mainDatabase, database.MainMigrations(), filepath.Join(directory, "snapshots"), logger)
	if migrateError != nil {
		test.Fatal(migrateError)
	}
	auditDatabase := openTestDatabase(test, filepath.Join(directory, "audit.db"))
	if migrateAuditError := database.MigrateAudit(testContext, auditDatabase, database.AuditMigrations(), logger); migrateAuditError != nil {
		test.Fatal(migrateAuditError)
	}
	return mainDatabase, audit.New(auditDatabase)
}

func newSettingsAPI(test *testing.T) settingsAPI {
	test.Helper()
	mainDatabase, auditLog := migratedDatabases(test)
	return settingsAPI{
		operations: operations{settings: settings.NewStore(mainDatabase, auditLog, make(chan struct{}, 1))},
		auditLog:   auditLog,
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
	if body := api.get(test); strings.TrimSpace(body) != "{}" {
		test.Errorf("new settings %s, want {}", body)
	}

	response := api.patch(`{"releaseFilesUrl": "https://github.com/owner/elohim/releases/download/", "agentImageRepository": "ghcr.io/owner/elohim-agent"}`)
	checkSettingsResponse(test, response)
	want := `{"agentImageRepository":"ghcr.io/owner/elohim-agent","releaseFilesUrl":"https://github.com/owner/elohim/releases/download"}`
	if body := strings.TrimSpace(response.Body.String()); body != want {
		test.Errorf("PATCH returned %s, want %s", body, want)
	}
	if body := strings.TrimSpace(api.get(test)); body != want {
		test.Errorf("GET returned %s, want %s", body, want)
	}

	// An absent field is left as it is; an empty object changes nothing.
	checkSettingsResponse(test, api.patch(`{"agentImageRepository": null}`))
	checkSettingsResponse(test, api.patch(`{}`))
	want = `{"releaseFilesUrl":"https://github.com/owner/elohim/releases/download"}`
	if body := strings.TrimSpace(api.get(test)); body != want {
		test.Errorf("after clearing, GET returned %s, want %s", body, want)
	}
}

// AC-7: each changed setting is audited with its old and new values, as the
// anonymous caller from the request's source address.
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
		if record.Action != "setting.changed" || record.ActorType != audit.ActorAnonymous || record.SourceIP != "192.0.2.44" ||
			record.TargetType != "setting" {
			test.Errorf("audit entry %+v, want setting.changed by the anonymous caller from 192.0.2.44", record)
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
		"unknown field":             {`{"hubAddress": "hub.example"}`, []string{"/hubAddress"}},
		"field in the wrong case":   {`{"releaseFilesURL": "https://example.com/releases"}`, []string{"/releaseFilesURL"}},
		"unknown fields, escaped":   {`{"b/c": 1, "a~b": 2}`, []string{"/a~0b", "/b~1c"}},
		"repeated name":             {`{"releaseFilesUrl": "https://example.com/a", "releaseFilesUrl": "https://example.com/b"}`, nil},
		"a list":                    {`[]`, nil},
		"null":                      {`null`, nil},
		"not JSON":                  {`releaseFilesUrl=https://example.com`, nil},
		"empty body":                {``, nil},
		"invalid UTF-8":             {"{\"agentImageRepository\": \"ghcr.io/owner/\xff\"}", nil},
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
