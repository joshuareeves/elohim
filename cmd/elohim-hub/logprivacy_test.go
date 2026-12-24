package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"elohim/internal/hub/accounts/accountstest"
)

// Tests for spec m2/hub-image; AC numbers refer to it.

const (
	// clientText is what each request of this test has wherever a client can choose the
	// text. It appears nowhere in the hub, and isn't in its log in any case or form.
	clientText = "platypus"
	// adminUsername and viewerUsername appear nowhere else either.
	adminUsername  = "wisteria"
	viewerUsername = "marigold"
	// unknownID has the form of the hub's IDs, and no machine or zone has it. It's sent
	// without a session, or where no such ID belongs.
	unknownID = "platypusplatypusplatypuspl"
)

// rawRequest is a request that is written to the connection as it is, so that it can have
// what Go's client refuses to send.
type rawRequest struct {
	method, target string
	header         map[string]string
	body           string
	wantStatus     int
	// wantRoute is what the log has as the route, or "" for a request that net/http
	// answers itself, and that isn't logged.
	wantRoute string
}

// wantMethod is what the log has as the method.
func (request rawRequest) wantMethod() string {
	if request.method == strings.ToUpper(clientText) {
		return "other"
	}
	return request.method
}

// sendRaw sends the request over a connection of its own, and checks its answer's status.
func (recording *hubRecording) sendRaw(from caller, request rawRequest) {
	recording.test.Helper()
	header := map[string]string{
		"Host": recording.address, "Connection": "close", "User-Agent": clientText, "Referer": "https://platypus/platypus",
		"Authorization": "Bearer platypus", "X-Forwarded-For": clientText, "X-Platypus": clientText, "Cookie": "platypus=platypus",
	}
	if from.sessionToken != "" {
		header["Cookie"] += "; __Host-elohim-session=" + from.sessionToken
	}
	if request.body != "" {
		header["Content-Type"], header["Content-Length"] = "application/json", fmt.Sprint(len(request.body))
	}
	for name, value := range request.header {
		header[name] = value
	}
	var written bytes.Buffer
	fmt.Fprintf(&written, "%s %s HTTP/1.1\r\n", request.method, request.target)
	for name, value := range header {
		fmt.Fprintf(&written, "%s: %s\r\n", name, value)
	}
	fmt.Fprintf(&written, "\r\n%s", request.body)
	connection := recording.dialTLS("http/1.1")
	defer func() { _ = connection.Close() }() // the hub closes it too
	// The hub may stop reading before the end, and answer, if the request is too large.
	_, _ = connection.Write(written.Bytes())
	response, readError := http.ReadResponse(bufio.NewReader(connection), nil)
	if readError != nil {
		recording.test.Fatalf("%s %.80s: %v", request.method, request.target, readError)
	}
	defer func() { _ = response.Body.Close() }() // the connection's end closes it
	if response.StatusCode != request.wantStatus {
		content, _ := io.ReadAll(response.Body) // only for the message
		recording.test.Errorf("%s %.80s answers %d %s, want %d", request.method, request.target, response.StatusCode, content, request.wantStatus)
	}
}

// dialTLS connects to the hub with the protocol, which it has to take.
func (recording *hubRecording) dialTLS(protocol string) net.Conn {
	recording.test.Helper()
	connection, dialError := recording.tryTLS(protocol)
	if dialError != nil {
		recording.test.Fatal(dialError)
	}
	return connection
}

// tryTLS attempts a TLS handshake with the hub for the protocol.
func (recording *hubRecording) tryTLS(protocol string) (net.Conn, error) {
	recording.test.Helper()
	dialContext, cancelDial := context.WithTimeout(recording.test.Context(), 20*time.Second)
	defer cancelDial()
	tlsConfig := hubClient.Transport.(*http.Transport).TLSClientConfig.Clone()
	tlsConfig.NextProtos, tlsConfig.ServerName = []string{protocol}, "platypus.example"
	dialer := tls.Dialer{NetDialer: &net.Dialer{Control: refuseOtherMachines}, Config: tlsConfig}
	connection, dialError := dialer.DialContext(dialContext, "tcp", recording.address)
	if dialError != nil {
		return nil, fmt.Errorf("dialing the hub: %w", dialError)
	}
	if deadlineError := connection.SetDeadline(time.Now().Add(20 * time.Second)); deadlineError != nil {
		return nil, errors.Join(deadlineError, connection.Close())
	}
	return connection, nil
}

// requestsOfAnyone are requests that are answered the same with and without a session.
func requestsOfAnyone(hubAddress string) []rawRequest {
	const uiPage, unknownPath = "page of the UI", "unknown path"
	unusualMethod := strings.ToUpper(clientText)
	return []rawRequest{
		{method: "GET", target: "/platypus?platypus=platypus", wantStatus: 200, wantRoute: uiPage},
		{method: "GET", target: "/" + strings.Repeat(clientText, 1000), wantStatus: 200, wantRoute: uiPage},
		{method: "GET", target: "/%70%6C%61typus%0A%7B%22msg%22%3A%22platypus%22%7D", wantStatus: 200, wantRoute: uiPage},
		{method: "GET", target: "/platypus.php", wantStatus: 200, wantRoute: unknownPath},
		{method: "GET", target: "/index.html?platypus", wantStatus: 301, wantRoute: "/index.html"},
		{method: "GET", target: "https://platypus/platypus", header: map[string]string{"Host": clientText}, wantStatus: 403, wantRoute: uiPage},
		{method: "GET", target: "//platypus/platypus", wantStatus: 404, wantRoute: unknownPath},
		{method: "GET", target: "/platypus/../api/v1/setup", wantStatus: 404, wantRoute: unknownPath},
		{method: unusualMethod, target: "/platypus", wantStatus: 405, wantRoute: unknownPath},
		{method: "CONNECT", target: "platypus:443", header: map[string]string{"Host": "platypus:443"}, wantStatus: 403, wantRoute: unknownPath},

		{method: "GET", target: "/api/v1/setup?platypus=platypus", wantStatus: 200, wantRoute: "/api/v1/setup"},
		{method: "GET", target: "/api/v1/setup", body: clientText, wantStatus: 200, wantRoute: "/api/v1/setup"},
		{method: "GET", target: "/api/v1/setup", header: map[string]string{"Host": clientText}, wantStatus: 403, wantRoute: "/api/v1/setup"},
		{method: "POST", target: "/api/v1/setup", header: map[string]string{"Origin": "https://platypus"}, body: "{}", wantStatus: 403, wantRoute: "/api/v1/setup"},
		{method: "POST", target: "/api/v1/setup", body: clientText, wantStatus: 400, wantRoute: "/api/v1/setup"},
		{method: "POST", target: "/api/v1/setup", body: `{"platypus": "platypus"}`, wantStatus: 400, wantRoute: "/api/v1/setup"},
		{method: "POST", target: "/api/v1/setup", body: strings.Repeat(clientText, 2_200), wantStatus: 413, wantRoute: "/api/v1/setup"},
		{method: "POST", target: "/api/v1/session", header: map[string]string{"Content-Type": clientText}, body: `{"username": ["platypus"]}`, wantStatus: 400, wantRoute: "/api/v1/session"},
		{method: "GET", target: "/api/v1/setup", header: map[string]string{"Upgrade": clientText, "Connection": "Upgrade, close"}, wantStatus: 200, wantRoute: "/api/v1/setup"},
		{method: "GET", target: "/api/v1/live", header: map[string]string{"Origin": "https://platypus"}, wantStatus: 403, wantRoute: "/api/v1/live"},

		// net/http answers these itself, and logs nothing.
		{method: "OPTIONS", target: "*", wantStatus: 200},
		{method: "GET", target: "platypus", wantStatus: 400},
		{method: "GET", target: "/%zzplatypus", wantStatus: 400},
		{method: "GET", target: "/platypus", header: map[string]string{"Pla typus": clientText}, wantStatus: 400},
		{method: "GET", target: "/platypus", header: map[string]string{"X-Long": strings.Repeat(clientText, 3_000)}, wantStatus: 431},
		{method: "POST", target: "/platypus", header: map[string]string{"Transfer-Encoding": clientText}, wantStatus: 501},
		{method: "GET", target: "https://" + hubAddress + "/api/v1/setup?platypus", wantStatus: 200, wantRoute: "/api/v1/setup"},
	}
}

// requestsOfNobody are requests that are answered in another way with a session.
func requestsOfNobody(hubAddress string) []rawRequest {
	const unknownPath = "unknown path"
	return []rawRequest{
		{method: "GET", target: "/api/v1/platypus", wantStatus: 401, wantRoute: unknownPath},
		{method: strings.ToUpper(clientText), target: "/api/v1/version", wantStatus: 401, wantRoute: unknownPath},
		{method: "GET", target: "/api/v1/machines/" + unknownID, wantStatus: 401, wantRoute: "/api/v1/machines/{id}"},
		{method: "PATCH", target: "/api/v1/zones/" + unknownID, body: `{"name": "platypus"}`, wantStatus: 401, wantRoute: "/api/v1/zones/{id}"},
		{method: "POST", target: "/api/v1/machines/platypus/modules/platypus/capabilities/platypus", body: clientText, wantStatus: 401, wantRoute: "/api/v1/machines/{id}/modules/{module}/capabilities/{name}"},
		{method: "GET", target: "/api/v1/live", header: brokenUpgradeHeader(hubAddress), wantStatus: 401, wantRoute: "/api/v1/live"},
	}
}

// requestsOfTheAdmin are requests that need a session. machineID is of a machine that the
// hub has.
func requestsOfTheAdmin(hubAddress, machineID string) []rawRequest {
	const metricsRoute, unknownPath = "/api/v1/machines/{id}/metrics", "unknown path"
	const capabilityRoute = "/api/v1/machines/{id}/modules/{module}/capabilities/{name}"
	metricsTarget := fmt.Sprintf("/api/v1/machines/%s/metrics?name=platypus.platypus&", machineID)
	return []rawRequest{
		{method: "GET", target: "/api/v1/platypus", wantStatus: 404, wantRoute: unknownPath},
		{method: strings.ToUpper(clientText), target: "/api/v1/version", wantStatus: 405, wantRoute: unknownPath},
		{method: "GET", target: "/api/v1/machines/platypus", wantStatus: 404, wantRoute: "/api/v1/machines/{id}"},
		{method: "GET", target: "/api/v1/screens/platypus", wantStatus: 404, wantRoute: "/api/v1/screens/{id}"},
		{method: "GET", target: "/api/v1/screens/" + unknownID + "?machine=platypus", wantStatus: 404, wantRoute: "/api/v1/screens/{id}"},
		{method: "GET", target: "/api/v1/modules/" + clientText, wantStatus: 200, wantRoute: "/api/v1/modules/{module}"},
		{method: "PUT", target: "/api/v1/machines/" + machineID + "/modules/platypus", body: `{"config": {"platypus": "platypus"}}`, wantStatus: 409, wantRoute: "/api/v1/machines/{id}/modules/{module}"},
		{method: "POST", target: "/api/v1/machines/" + machineID + "/modules/platypus/capabilities/platypus", body: `{"platypus": "platypus"}`, wantStatus: 409, wantRoute: capabilityRoute},
		{method: "GET", target: metricsTarget + "from=1&to=2&points=10", wantStatus: 200, wantRoute: metricsRoute},
		{method: "GET", target: metricsTarget + "from=platypus&to=2", wantStatus: 400, wantRoute: metricsRoute},
		{method: "GET", target: metricsTarget + "to=2", wantStatus: 400, wantRoute: metricsRoute},
		{method: "GET", target: metricsTarget + "from=1&to=2&label[platypus]=platypus&label[platypus]=platypus", wantStatus: 400, wantRoute: metricsRoute},
		{method: "GET", target: "/api/v1/metrics/latest?name=platypus.platypus", wantStatus: 200, wantRoute: "/api/v1/metrics/latest"},
		{method: "PATCH", target: "/api/v1/settings", body: `{"releaseFilesUrl": "http://platypus"}`, wantStatus: 400, wantRoute: "/api/v1/settings"},
		{method: "PATCH", target: "/api/v1/settings", body: `{"releaseFilesUrl": "https://platypus.example/platypus", "releaseRedirectServers": ["platypus.example"]}`, wantStatus: 200, wantRoute: "/api/v1/settings"},
		{method: "POST", target: "/api/v1/zones", body: `{"name": "platypus"}`, wantStatus: 201, wantRoute: "/api/v1/zones"},
		{method: "GET", target: "/api/v1/live", header: brokenUpgradeHeader(hubAddress), wantStatus: 426, wantRoute: "/api/v1/live"},
		{method: "GET", target: "/api/v1/live", header: brokenHandshakeHeader(hubAddress), wantStatus: 400, wantRoute: "/api/v1/live"},
	}
}

// brokenUpgradeHeader are the headers of a request from the hub's own page that asks for another
// protocol than a WebSocket.
func brokenUpgradeHeader(hubAddress string) map[string]string {
	return map[string]string{
		"Origin": "https://" + hubAddress, "Connection": "Upgrade, platypus", "Upgrade": clientText, "Sec-WebSocket-Version": clientText,
	}
}

// brokenHandshakeHeader are the headers of a request from the hub's own page for a WebSocket,
// whose key isn't one.
func brokenHandshakeHeader(hubAddress string) map[string]string {
	return map[string]string{
		"Origin": "https://" + hubAddress, "Connection": "Upgrade", "Upgrade": "websocket", "Sec-WebSocket-Version": "13",
		"Sec-WebSocket-Key": clientText, "Sec-WebSocket-Protocol": clientText, "Sec-WebSocket-Extensions": clientText,
	}
}

// breakConnections sends the hub TLS handshakes and HTTP/2 connections that it logs as
// errors.
func (recording *hubRecording) breakConnections() {
	recording.test.Helper()
	if connection, dialError := recording.tryTLS(clientText); dialError == nil {
		_ = connection.Close() // the test has failed already
		recording.test.Error("the handshake succeeded with a protocol that the hub doesn't have")
	}
	recording.writeRaw(recording.dialTLS("h2"), strings.Repeat(clientText, 5))
	// The preface, an empty SETTINGS frame, and a GOAWAY frame with an error's code and text.
	recording.writeRaw(recording.dialTLS("h2"), "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"+"\x00\x00\x00\x04\x00\x00\x00\x00\x00"+
		"\x00\x00\x10\x07\x00\x00\x00\x00\x00"+"\x00\x00\x00\x00\x00\x00\x00\x01"+clientText)
	for _, text := range []string{"platypus platypus\r\n", "GET /platypus HTTP/1.1\r\nHost: platypus\r\n\r\n"} {
		connection, dialError := (&net.Dialer{Control: refuseOtherMachines}).DialContext(recording.test.Context(), "tcp", recording.address)
		if dialError != nil {
			recording.test.Fatal(dialError)
		}
		recording.writeRaw(connection, text)
	}
}

// writeRaw writes text to a connection, which ends with the test: the hub may not have read
// it before that.
func (recording *hubRecording) writeRaw(connection net.Conn, text string) {
	recording.test.Helper()
	recording.test.Cleanup(func() { _ = connection.Close() }) // the hub has closed it already
	if _, writeError := io.WriteString(connection, text); writeError != nil {
		recording.test.Fatal(writeError)
	}
}

// closeLivePages opens pages on the live channel, and ends each in another way that has
// text of the client's.
func (recording *hubRecording) closeLivePages(from caller) {
	recording.test.Helper()
	for _, status := range []websocket.StatusCode{websocket.StatusNormalClosure, websocket.StatusInternalError, 4321} {
		if closeError := recording.openLivePage(from).connection.Close(status, clientText); closeError != nil {
			recording.test.Error(closeError)
		}
	}
	for _, message := range []string{clientText, `{"type":"platypus"}`, strings.Repeat(clientText, 100_000)} {
		page := recording.openLivePage(from)
		recording.send(page, message)
		for range page.messages { // until the hub closes the connection
		}
	}
	page := recording.openLivePage(from)
	recording.send(page, `{"type":"subscribe","topic":{"kind":"platypus"}}`)
	recording.send(page, `{"type":"subscribe","topic":{"kind":"metricSamples","machineId":"platypus","series":"platypus"}}`)
}

// waitForLog waits until the hub has logged as many lines with text as wantCount.
func waitForLog(test *testing.T, process *hubProcess, text string, wantCount int) {
	test.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		count := strings.Count(process.standardOutput.String(), text)
		if count == wantCount {
			return
		}
		if time.Now().After(deadline) {
			test.Fatalf("the hub logged %d lines with %s, want %d; stdout:\n%s", count, text, wantCount, process.standardOutput)
		}
	}
}

// loggedAnswer is what the log has of a request, but for its duration.
type loggedAnswer struct {
	method, route string
	status        int
}

// AC-3, AC-4: nothing that a client sends is in what a running hub logs, at the level
// debug, whether the client has a session or not. The test sends a text that the hub has
// nowhere in every place that a client can choose: a request's method, path, query,
// headers and body, a TLS handshake that fails, an HTTP/2 connection's last words, a live
// channel that is refused, and the reason for closing one. Of the users who sign in, and
// fail to, only the ID is logged. The ID of a machine is logged for a user only.
func TestNothingThatAClientSendsIsInTheLog(test *testing.T) {
	test.Parallel() // it hashes passwords, and waits for the hub
	recording := newHubRecording(test)
	process := recording.start()
	nobody := recording.callerFrom("127.0.0.1")
	wantAnswers := map[loggedAnswer]struct{}{}
	sendAll := func(from caller, requests []rawRequest) {
		test.Helper()
		for _, request := range requests {
			recording.sendRaw(from, request)
			if request.wantRoute != "" {
				wantAnswers[loggedAnswer{request.wantMethod(), request.wantRoute, request.wantStatus}] = struct{}{}
			}
		}
	}

	password := recording.newPassword()
	_, unfinished := recording.call(nobody, http.MethodPost, setupPath, setupBody(recording.setupToken(process), adminUsername, password), http.StatusOK)
	admin, _, _ := recording.setUpWhileSigningIn(unfinished)
	addViewer(test, recording.dataDirectory, viewerUsername)
	// The hub's own IDs have nothing of a username, unlike the one that addViewer gives.
	viewerID := strings.ToLower(rand.Text())
	executeOn(test, filepath.Join(recording.dataDirectory, "elohim.db"), "UPDATE users SET id = ? WHERE username = ?", viewerID, viewerUsername)
	_, viewer := recording.call(nobody, http.MethodPost, sessionPath, signInBody(strings.ToUpper(viewerUsername), accountstest.Password), http.StatusCreated)
	credentials, _ := recording.call(admin, http.MethodPost, machinesPath,
		`{"address": "127.0.0.1", "port": 1, "displayName": "platypus", "platform": "linux"}`, http.StatusCreated)
	machineID := decodeAnswer[struct{ MachineID string }](test, credentials).MachineID

	for _, from := range []caller{nobody, viewer, admin} {
		sendAll(from, requestsOfAnyone(recording.address))
	}
	sendAll(nobody, requestsOfNobody(recording.address))
	sendAll(admin, requestsOfTheAdmin(recording.address, machineID))
	sendAll(viewer, []rawRequest{
		{method: "PATCH", target: "/api/v1/machines/" + machineID, body: `{"displayName": "platypus"}`, wantStatus: 403, wantRoute: "/api/v1/machines/{id}"},
	})
	recording.breakConnections()
	recording.closeLivePages(viewer)
	// The last one of each has to wait.
	for _, username := range []string{viewerUsername, clientText} {
		for range 5 {
			recording.call(nobody, http.MethodPost, sessionPath, signInBody(username, clientText), http.StatusBadRequest)
		}
		recording.call(nobody, http.MethodPost, sessionPath, signInBody(username, clientText), http.StatusTooManyRequests)
	}

	waitForLog(test, process, `"kind":"TLS handshake"`, 3)
	waitForLog(test, process, `"kind":"HTTP/2"`, 2)
	waitForLog(test, process, "refused a live channel handshake", 2)
	waitForLog(test, process, "a live channel client closed its connection", 1)
	waitForLog(test, process, "a live channel connection broke", 3)
	waitForLog(test, process, "disconnected a live channel client", 2)
	process.stop(test)
	checkNoTextOfClients(test, process)
	entries := logLines(test, process.standardOutput.String())
	checkAnswersLogged(test, entries, wantAnswers)
	checkIDsLogged(test, entries, viewerID, machineID)
}

// checkNoTextOfClients fails the test for each line of the hub's output that has a text of
// the test's, in any case and in any form that the search for secrets knows.
func checkNoTextOfClients(test *testing.T, process *hubProcess) {
	test.Helper()
	// The text that each form is of. All forms are in lower case, and most are the same.
	textsByForm := map[string]string{}
	for _, text := range []string{clientText, adminUsername, viewerUsername} {
		for _, encode := range searchedForms {
			textsByForm[strings.ToLower(encode([]byte(text)))] = text
		}
	}
	for line := range strings.Lines(process.standardOutput.String() + process.standardError.String()) {
		lowerCaseLine := strings.ToLower(line)
		for form, text := range textsByForm {
			if strings.Contains(lowerCaseLine, form) {
				test.Errorf("the log has %s, as %s: %.500s", text, form, line)
			}
		}
	}
}

// checkAnswersLogged fails the test for an answer that no line of the log has: then the
// request didn't get to where the test wants it to be logged.
func checkAnswersLogged(test *testing.T, entries []map[string]any, wantAnswers map[loggedAnswer]struct{}) {
	test.Helper()
	answers := map[loggedAnswer]struct{}{}
	for _, entry := range entries {
		if entry["msg"] == "http request" {
			method, _ := entry["method"].(string)
			route, _ := entry["route"].(string)
			status, _ := entry["status"].(float64)
			answers[loggedAnswer{method, route, int(status)}] = struct{}{}
		}
	}
	for answer := range wantAnswers {
		if _, isLogged := answers[answer]; !isLogged {
			test.Errorf("no line for %+v", answer)
		}
	}
}

// checkIDsLogged fails the test unless the refusal of the viewer's request has the
// viewer's ID, and the machine's ID in a field of its own.
func checkIDsLogged(test *testing.T, entries []map[string]any, viewerID, machineID string) {
	test.Helper()
	for _, entry := range entries {
		if entry["permission"] != nil {
			if entry["user_id"] != viewerID || entry["machine"] != machineID {
				test.Errorf("the refusal is logged as %v, want the user %s and the machine %s", entry, viewerID, machineID)
			}
			return
		}
	}
	test.Error("the refusal isn't logged")
}
