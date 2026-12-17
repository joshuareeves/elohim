package httpserver

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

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
