package httpserver

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"elohim/internal/hub/demo"
	"elohim/internal/hub/screens"
)

// AC-6 (ui-shell): GET /api/v1/screens/{id} serves a core screen's embedded
// declaration as it's stored.
func TestGetScreenServesTheEmbeddedCoreDeclaration(test *testing.T) {
	response, _ := serve(operations{}, newRequest(http.MethodGet, "/api/v1/screens/fixture", nil))

	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/json" {
		test.Fatalf("status %d, Content-Type %q, want 200 application/json", response.Code, response.Header().Get("Content-Type"))
	}
	embedded, _ := screens.CoreScreen("fixture")
	// The encoder compacts the document, so compare compacted.
	var compacted bytes.Buffer
	if compactError := json.Compact(&compacted, embedded); compactError != nil {
		test.Fatal(compactError)
	}
	if body := strings.TrimSpace(response.Body.String()); body != compacted.String() {
		test.Errorf("body\n%s\nwant the embedded declaration\n%s", body, compacted.String())
	}
}

// AC-6 (ui-shell): an unknown screen ID is a 404 problem.
func TestGetScreenOfAnUnknownIDIsA404Problem(test *testing.T) {
	for _, path := range []string{"/api/v1/screens/nothing-here", "/api/v1/screens/..%2Fcore%2Ffixture", "/api/v1/screens/FIXTURE"} {
		test.Run(path, func(test *testing.T) {
			response, _ := serve(operations{}, newRequest(http.MethodGet, path, nil))
			if detail := checkProblem(test, response, http.StatusNotFound); detail != "No screen has this ID." {
				test.Errorf("detail %q", detail)
			}
		})
	}
}

// AC-14 (ui-shell): with the demo running, GET /api/v1/demo serves its
// fake source's state.
func TestGetDemoServesTheDemosState(test *testing.T) {
	source := demo.NewSource(nil, slog.New(slog.DiscardHandler))
	response, _ := serve(operations{demo: source}, newRequest(http.MethodGet, "/api/v1/demo", nil))

	if response.Code != http.StatusOK {
		test.Fatalf("status %d, want 200 (body %s)", response.Code, response.Body.String())
	}
	var state demo.State
	if decodeError := json.Unmarshal(response.Body.Bytes(), &state); decodeError != nil {
		test.Fatal(decodeError)
	}
	if len(state.Hosts) == 0 || state.Hosts[0].ID != demo.MachineID || len(state.Metrics) == 0 {
		test.Errorf("state %+v, want the demo machine's host and metrics", state)
	}
}

// AC-14 (ui-shell): without ELOHIM_DEMO, the demo is a 404 problem that
// says how to turn it on.
func TestGetDemoWhileOffIsA404Problem(test *testing.T) {
	response, _ := serve(operations{}, newRequest(http.MethodGet, "/api/v1/demo", nil))
	if detail := checkProblem(test, response, http.StatusNotFound); !strings.Contains(detail, "ELOHIM_DEMO=1") {
		test.Errorf("detail %q, want it to name ELOHIM_DEMO=1", detail)
	}
}
