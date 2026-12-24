package httpserver

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// Tests for spec m2/hub-image, AC 4; the other AC numbers name their spec.

// clientText is what the requests here have in every place that a client can choose. It
// may not be in the log.
const clientText = "platypus"

// decodeLogLines returns the fields of each line of logs.
func decodeLogLines(test *testing.T, logs string) []map[string]any {
	test.Helper()
	var entries []map[string]any
	for line := range strings.Lines(logs) {
		var entry map[string]any
		if decodeError := json.Unmarshal([]byte(line), &entry); decodeError != nil {
			test.Fatalf("log line %q isn't JSON: %v", line, decodeError)
		}
		entries = append(entries, entry)
	}
	return entries
}

// AC-4, m1/hub-skeleton AC-4: each request logs one line, whose fields are its method if
// it's a standard one, its route as the hub knows it, its status and its duration, and
// nothing else.
func TestEachRequestIsLoggedByItsRoute(test *testing.T) {
	const uiPage, unknownPath = "page of the UI", "unknown path"
	for _, testCase := range []struct {
		method, target        string
		wantMethod, wantRoute string
		wantStatus            int
	}{
		{"GET", "/api/v1/version", "GET", "/api/v1/version", http.StatusOK},
		{"GET", "/api/v1/version?platypus=platypus", "GET", "/api/v1/version", http.StatusOK},
		{"HEAD", "/api/v1/version", "HEAD", "/api/v1/version", http.StatusOK},
		{"GET", "/%61pi/v1/version", "GET", "/api/v1/version", http.StatusOK},
		{"GET", "/api/v1/screens/platypus", "GET", "/api/v1/screens/{id}", http.StatusNotFound},
		{"GET", "/api/v1/screens/platypus%2Fplatypus", "GET", "/api/v1/screens/{id}", http.StatusNotFound},
		{"GET", "/api/v1/machines/platypus/metrics", "GET", "/api/v1/machines/{id}/metrics", http.StatusBadRequest},
		{"PUT", "/api/v1/machines/platypus/modules/platypus", "PUT", "/api/v1/machines/{id}/modules/{module}", http.StatusBadRequest},

		{"PLATYPUS", "/api/v1/version", "other", unknownPath, http.StatusMethodNotAllowed},
		{"get", "/api/v1/version", "other", unknownPath, http.StatusMethodNotAllowed},
		{"POST", "/api/v1/version", "POST", unknownPath, http.StatusMethodNotAllowed},
		{"TRACE", "/api/v1/version", "TRACE", unknownPath, http.StatusMethodNotAllowed},
		{"GET", "/api/v1/platypus", "GET", unknownPath, http.StatusNotFound},
		{"GET", "/api/v1/{id}", "GET", unknownPath, http.StatusNotFound},
		{"GET", "/api", "GET", unknownPath, http.StatusNotFound},
		{"GET", "/api/", "GET", unknownPath, http.StatusNotFound},
		{"GET", "/api%2Fv1%2Fplatypus", "GET", unknownPath, http.StatusOK},

		{"GET", "//api/v1/version", "GET", unknownPath, http.StatusNotFound},
		{"GET", "/api/v1/platypus/../version", "GET", unknownPath, http.StatusNotFound},
		{"GET", "/platypus//platypus", "GET", unknownPath, http.StatusNotFound},

		{"GET", "/", "GET", uiPage, http.StatusOK},
		{"HEAD", "/", "HEAD", uiPage, http.StatusOK},
		{"GET", "/hosts/platypus", "GET", uiPage, http.StatusOK},
		{"GET", "/platypus?platypus", "GET", uiPage, http.StatusOK},
		{"GET", "/" + strings.Repeat("platypus", 1500), "GET", uiPage, http.StatusOK},
		{"GET", "/%0A%7B%22msg%22:%22platypus%22%7D", "GET", uiPage, http.StatusOK},
		{"GET", "/assets/", "GET", uiPage, http.StatusOK},
		{"GET", "/assets/index-abc123.js", "GET", "/assets/index-abc123.js", http.StatusOK},
		{"GET", "/assets%2Findex-abc123.js?platypus", "GET", "/assets/index-abc123.js", http.StatusOK},
		{"GET", "/index.html", "GET", "/index.html", http.StatusMovedPermanently},
		{"GET", "/platypus.php", "GET", unknownPath, http.StatusOK},
		{"GET", "/.env", "GET", unknownPath, http.StatusOK},
		{"GET", "/%2Eplatypus", "GET", unknownPath, http.StatusOK},
		{"GET", "/assets/platypus.js", "GET", unknownPath, http.StatusOK},
		{"POST", "/", "POST", unknownPath, http.StatusMethodNotAllowed},
		{"POST", "/assets/index-abc123.js", "POST", unknownPath, http.StatusMethodNotAllowed},
		{"PLATYPUS", "/platypus", "other", unknownPath, http.StatusMethodNotAllowed},
	} {
		test.Run(fmt.Sprintf("%s %.60s", testCase.method, testCase.target), func(test *testing.T) {
			target, parseError := url.ParseRequestURI(testCase.target)
			if parseError != nil {
				test.Fatal(parseError)
			}
			request := newRequest(http.MethodGet, "/", nil)
			request.Method, request.URL = testCase.method, target
			request.Header.Set("Platypus", clientText)
			request.Header.Set("Content-Type", "application/json")

			_, logs := serve(operations{}, request)

			entries := decodeLogLines(test, logs)
			logged := entries[len(entries)-1]
			if logged["method"] != testCase.wantMethod || logged["route"] != testCase.wantRoute || logged["status"] != float64(testCase.wantStatus) {
				test.Errorf("logged %v, want the method %s, the route %q and the status %d", logged, testCase.wantMethod, testCase.wantRoute, testCase.wantStatus)
			}
			if _, hasDuration := logged["duration"].(float64); !hasDuration || logged["msg"] != "http request" {
				test.Errorf("logged %v, want the request's line, with a numeric duration", logged)
			}
			if fields := slices.Sorted(maps.Keys(logged)); !slices.Equal(fields, []string{"duration", "level", "method", "msg", "route", "status", "time"}) {
				test.Errorf("the line has the fields %q", fields)
			}
			if strings.Contains(strings.ToLower(logs), clientText) {
				test.Errorf("logged %s, which has text of the client's", logs)
			}
			for _, entry := range entries[:len(entries)-1] {
				if entry["msg"] == "http request" {
					test.Errorf("the request has more than one line: %s", logs)
				}
			}
		})
	}
}

// AC-4: a request that is refused before the routing is logged with its route.
func TestARequestThatNeverGetsToItsRouteIsLoggedWithIt(test *testing.T) {
	for name, testCase := range map[string]struct {
		change     func(request *http.Request)
		wantStatus int
	}{
		"another Host":    {func(request *http.Request) { request.Host = clientText }, http.StatusForbidden},
		"another origin":  {func(request *http.Request) { request.Header.Set("Origin", "https://"+clientText) }, http.StatusForbidden},
		"too large":       {func(request *http.Request) { request.ContentLength = maximumPublicBodyBytes + 1 }, http.StatusRequestEntityTooLarge},
		"without session": {func(request *http.Request) { request.Header.Del("Cookie") }, http.StatusUnauthorized},
	} {
		test.Run(name, func(test *testing.T) {
			request := newRequest(http.MethodPost, "/api/v1/session/step/code", nil)
			testCase.change(request)
			_, logs := serve(operations{}, request)
			entries := decodeLogLines(test, logs)
			if len(entries) != 1 || entries[0]["route"] != "/api/v1/session/step/code" || entries[0]["status"] != float64(testCase.wantStatus) {
				test.Errorf("logged %s, want one line with the route and the status %d", logs, testCase.wantStatus)
			}
			if strings.Contains(logs, clientText) {
				test.Errorf("logged %s, which has text of the client's", logs)
			}
		})
	}
}

// AC-4: the ID of a machine or a zone is logged, in a field of its own, if the request
// has a session and the ID has the form of the hub's own. It's then in each line about the
// request.
func TestMachineAndZoneIDsAreLoggedForASession(test *testing.T) {
	id := strings.ToLower(rand.Text())
	for name, testCase := range map[string]struct {
		path                    string
		isSignedOut             bool
		wantMachine, wantZoneID any
	}{
		"a machine":                          {"/api/v1/machines/" + id, false, id, nil},
		"a part of a machine":                {"/api/v1/machines/" + id + "/modules", false, id, nil},
		"a zone":                             {"/api/v1/zones/" + id, false, nil, id},
		"a machine without a session":        {"/api/v1/machines/" + id, true, nil, nil},
		"a zone without a session":           {"/api/v1/zones/" + id, true, nil, nil},
		"a screen":                           {"/api/v1/screens/" + id, false, nil, nil},
		"a module":                           {"/api/v1/modules/" + id, false, nil, nil},
		"a word":                             {"/api/v1/machines/" + clientText, false, nil, nil},
		"an ID with more after it":           {"/api/v1/machines/" + id + clientText, false, nil, nil},
		"an ID with a line after it":         {"/api/v1/machines/" + id + "%0A" + clientText, false, nil, nil},
		"an ID in capitals":                  {"/api/v1/zones/" + strings.ToUpper(id), false, nil, nil},
		"a machine of a route with a method": {"/api/v1/machines/" + id + "/" + clientText, false, nil, nil},
	} {
		test.Run(name, func(test *testing.T) {
			request := newRequest(http.MethodGet, testCase.path, nil)
			wantLineCount := 2 // the operation's error, and the request
			if testCase.isSignedOut {
				request.Header.Del("Cookie")
				wantLineCount = 1
			}
			_, logs := serve(failingOperations{}, request)
			entries := decodeLogLines(test, logs)
			if entries[0]["route"] == unknownRoute {
				wantLineCount = 1
			}
			if len(entries) != wantLineCount {
				test.Errorf("logged %s, want %d lines", logs, wantLineCount)
			}
			for _, entry := range entries {
				if entry["machine"] != testCase.wantMachine || entry["zone"] != testCase.wantZoneID {
					test.Errorf("logged %v, want the machine %v and the zone %v", entry, testCase.wantMachine, testCase.wantZoneID)
				}
			}
			if testCase.wantMachine == nil && testCase.wantZoneID == nil && strings.Contains(strings.ToLower(logs), id) || strings.Contains(logs, clientText) {
				test.Errorf("logged %s, which has text of the client's", logs)
			}
		})
	}
}

// AC-4: whatever else is logged about a request has its route too, and nothing that the
// client sent. The hub's own error and the panic are whole (m1/hub-skeleton AC-11).
func TestEveryLineAboutARequestHasOnlyTheHubsWords(test *testing.T) {
	const metricsTarget = "/api/v1/machines/platypus/metrics?name=platypus.platypus"
	for name, testCase := range map[string]struct {
		api                             StrictServerInterface
		method, target, body            string
		wantMessage, wantRoute, wantHas string
	}{
		"a failed operation": {
			failingOperations{}, "GET", "/api/v1/machines/platypus?platypus", "",
			"API operation failed", "/api/v1/machines/{id}", internalErrorText,
		},
		"a panic": {
			panickingOperations{}, "GET", "/api/v1/modules/platypus", "",
			"HTTP handler panicked", "/api/v1/modules/{module}", internalErrorText,
		},
		"a parameter that isn't a number": {
			failingOperations{}, "GET", metricsTarget + "&from=platypus&to=1", "",
			"rejected a malformed API request", "/api/v1/machines/{id}/metrics", "the parameter from isn't in its format",
		},
		"a parameter that is missing": {
			failingOperations{}, "GET", metricsTarget + "&to=1&platypus=1", "",
			"rejected a malformed API request", "/api/v1/machines/{id}/metrics", "the parameter from is missing",
		},
		"a malformed body": {
			failingOperations{}, "PATCH", "/api/v1/zones/platypus", "platypus",
			"rejected a malformed API request", "/api/v1/zones/{id}", "the body isn't valid JSON",
		},
	} {
		test.Run(name, func(test *testing.T) {
			request := newRequest(testCase.method, testCase.target, strings.NewReader(testCase.body))
			request.Header.Set("Content-Type", "application/json")
			_, logs := serve(testCase.api, request)
			entries := decodeLogLines(test, logs)
			if len(entries) != 2 {
				test.Fatalf("logged %s, want two lines", logs)
			}
			if logged := entries[0]; logged["msg"] != testCase.wantMessage || logged["method"] != testCase.method || logged["route"] != testCase.wantRoute {
				test.Errorf("logged %v, want %q with the method and the route %s", logged, testCase.wantMessage, testCase.wantRoute)
			}
			if !strings.Contains(logs, testCase.wantHas) || strings.Contains(logs, clientText) {
				test.Errorf("logged %s, want %q in it and nothing of the client's", logs, testCase.wantHas)
			}
		})
	}
}

// AC-4: the text for a parameter's error has nothing of the error, whatever kind it is.
func TestParameterErrorsAreNotQuoted(test *testing.T) {
	quotingError := fmt.Errorf("quoting %s", clientText)
	for _, parameterError := range []error{
		quotingError, &InvalidParamFormatError{ParamName: "from", Err: quotingError}, &RequiredParamError{ParamName: "from"},
		&UnmarshalingParamError{ParamName: "from", Err: quotingError}, &TooManyValuesForParamError{ParamName: "from", Count: 2},
	} {
		if text := parameterErrorText(parameterError); text == "" || strings.Contains(text, clientText) {
			test.Errorf("%T is logged as %q", parameterError, text)
		}
	}
}

// AC-4: a path that only begins with a file of the UI, or only ends at one, isn't logged as
// that file, unless it's the file that is sent.
func TestTheUIsFoldersAreNotFiles(test *testing.T) {
	var logs bytes.Buffer
	for _, path := range []string{"/assets", "/assets/index-abc123.js/platypus", "/favicon.ico%00platypus", "/platypus%2F..%2Ffavicon.ico"} {
		_, logged := serve(operations{}, newRequest(http.MethodGet, path, nil))
		logs.WriteString(logged)
	}
	entries := decodeLogLines(test, logs.String())
	routes := make([]any, 0, len(entries))
	for _, entry := range entries {
		routes = append(routes, entry["route"])
	}
	if want := []any{uiPageRoute, unknownRoute, unknownRoute, "/favicon.ico"}; !slices.Equal(routes, want) {
		test.Errorf("logged the routes %q, want %q", routes, want)
	}
}
