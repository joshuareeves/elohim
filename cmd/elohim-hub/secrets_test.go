package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"elohim/extensions/agent/diagnostics"
	"elohim/internal/hub/accounts"
	"elohim/internal/hub/accounts/accountstest"
	"elohim/internal/hub/database"
	"elohim/internal/hub/httpserver"
	"elohim/sdk"
)

// hubRecording collects what a hub gives out while a test uses it, and the secrets
// that the test sends it or gets from it. Only one goroutine may use it.
type hubRecording struct {
	test          *testing.T
	dataDirectory string
	address       string
	places        []place
	secrets       []secret
	// sent has the bodies of the requests, the messages to the live channel, and a password
	// that a command was given, to show that they had the secrets.
	sent bytes.Buffer
	// routes has every route of the hub, and uncalledRoutes those that no request
	// has reached yet, by their patterns.
	routes         *http.ServeMux
	uncalledRoutes map[string]struct{}
}

func newHubRecording(test *testing.T) *hubRecording {
	recording := &hubRecording{
		test: test, dataDirectory: filepath.Join(test.TempDir(), "data"), address: freeLoopbackAddress(test),
		routes: http.NewServeMux(), uncalledRoutes: map[string]struct{}{},
	}
	for _, route := range httpserver.Routes() {
		recording.routes.Handle(route, http.NotFoundHandler())
		recording.uncalledRoutes[route] = struct{}{}
	}
	return recording
}

func (recording *hubRecording) add(kind placeKind, name string, content []byte) {
	recording.places = append(recording.places, place{kind: kind, name: name, content: content})
}

// newPassword returns a password that nobody had before, with characters that each
// form writes in its own way, and an accent of its own, which NFC joins to its letter.
func (recording *hubRecording) newPassword() string {
	password := fmt.Sprintf("%s \"maple\" <&> /+e\u0301\\", rand.Text())
	recording.secrets = append(recording.secrets, passwordSecrets(password)...)
	return password
}

// newPlainPassword returns a password that nobody had before and that could be a
// username.
func (recording *hubRecording) newPlainPassword() string {
	password := rand.Text()
	recording.secrets = append(recording.secrets, passwordSecrets(password)...)
	return password
}

// bareCharacters are characters that the hub's log never has.
const bareCharacters = "~^|`"

// newBarePassword returns a password that nobody had before, of nothing but
// bareCharacters: any of them in the log is a part of it.
func (recording *hubRecording) newBarePassword() string {
	letters := []byte(rand.Text())
	password := make([]byte, 0, len(letters))
	for _, letter := range letters {
		password = append(password, bareCharacters[int(letter)%len(bareCharacters)])
	}
	recording.secrets = append(recording.secrets, passwordSecrets(string(password))...)
	return string(password)
}

// start starts the hub, which has to begin serving, at the level debug.
func (recording *hubRecording) start() *hubProcess {
	process := startHubProcess(recording.test, "ELOHIM_DATA_DIR="+recording.dataDirectory, "ELOHIM_LISTEN="+recording.address,
		"ELOHIM_LOG_LEVEL=debug", "ELOHIM_DEMO=1")
	waitUntilServing(recording.test, process, recording.address)
	return process
}

// noUsersMessage is the message of the log line that has the setup token.
const noUsersMessage = "the hub has no users yet: create the first admin with this setup token, which the next start of the hub replaces"

// setupToken returns the setup token that a running hub has logged.
func (recording *hubRecording) setupToken(process *hubProcess) string {
	recording.test.Helper()
	for _, entry := range logLines(recording.test, process.standardOutput.String()) {
		if token, isText := entry["setup_token"].(string); isText && entry["msg"] == noUsersMessage {
			recording.secrets = append(recording.secrets, tokenSecrets(recording.test, setupTokenSecret, setupTokenHashSecret, token)...)
			return token
		}
	}
	recording.test.Fatal("the hub logged no setup token")
	return ""
}

// addHubOutput adds what a hub that has ended wrote, each line of its log as a place
// of its own.
func (recording *hubRecording) addHubOutput(name string, process *hubProcess) {
	for line := range strings.Lines(process.standardOutput.String()) {
		kind := logPlace
		if strings.Contains(line, fmt.Sprintf(`"msg":%q`, noUsersMessage)) {
			kind = announcementPlace
		}
		recording.add(kind, name, []byte(line))
	}
	recording.add(errorOutputPlace, name, process.standardError.Bytes())
}

// runCommand runs the program with arguments beside the hub, adds what it wrote, and
// returns what of that is its standard output.
func (recording *hubRecording) runCommand(wantExitCode int, arguments ...string) string {
	recording.test.Helper()
	name := strings.Join(arguments, " ")
	command := startProcess(recording.test, arguments, "ELOHIM_DATA_DIR="+recording.dataDirectory)
	if exitCode := command.wait(recording.test); exitCode != wantExitCode {
		recording.test.Errorf("%s: exit code %d, want %d; stderr:\n%s", name, exitCode, wantExitCode, command.standardError)
	}
	recording.add(commandOutputPlace, name, command.standardOutput.Bytes())
	recording.add(errorOutputPlace, name, command.standardError.Bytes())
	return command.standardOutput.String()
}

// addDataFolder adds every file of the hub's data folder.
func (recording *hubRecording) addDataFolder(name string) {
	recording.test.Helper()
	files := os.DirFS(recording.dataDirectory)
	walkError := fs.WalkDir(files, ".", func(path string, entry fs.DirEntry, entryError error) error {
		if entryError != nil || entry.IsDir() {
			return entryError
		}
		content, readError := fs.ReadFile(files, path)
		recording.add(filePlaceKind(path), fmt.Sprintf("%s %s", path, name), content)
		return readError
	})
	if walkError != nil {
		recording.test.Fatal(walkError)
	}
}

// filePlaceKind returns the kind of a file in the data folder. The files beside a
// database, with what isn't in it yet, are of its kind.
func filePlaceKind(path string) placeKind {
	fileName := filepath.Base(path)
	switch {
	case filepath.Dir(path) == "snapshots":
		return snapshotPlace
	case strings.HasPrefix(fileName, "elohim.db"):
		return mainDatabasePlace
	case strings.HasPrefix(fileName, "audit.db"):
		return auditDatabasePlace
	case strings.HasPrefix(fileName, "metrics.db"):
		return metricsDatabasePlace
	default:
		return otherFilePlace
	}
}

// addStoredHashes adds the passwords' hashes that the hub has stored to the secrets.
func (recording *hubRecording) addStoredHashes() {
	recording.test.Helper()
	mainDatabase, openError := database.Open(context.Background(), filepath.Join(recording.dataDirectory, "elohim.db"))
	if openError != nil {
		recording.test.Fatal(openError)
	}
	defer func() {
		if closeError := mainDatabase.Close(); closeError != nil {
			recording.test.Error(closeError)
		}
	}()
	for _, hash := range queryValues(recording.test, mainDatabase, "SELECT password_hash FROM users") {
		recording.secrets = append(recording.secrets, newSecret(passwordHashSecret, hash))
	}
}

// caller is who sends a request: from which loopback address, and with which
// session and unfinished sign-in, if any.
type caller struct {
	client       *http.Client
	sessionToken string
	signInToken  string
}

// callerFrom returns a caller at a loopback address who isn't signed in.
func (recording *hubRecording) callerFrom(sourceAddress string) caller {
	transport := hubClient.Transport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Control: refuseOtherMachines, LocalAddr: &net.TCPAddr{IP: net.ParseIP(sourceAddress)}}).DialContext
	recording.test.Cleanup(transport.CloseIdleConnections)
	return caller{client: &http.Client{Transport: transport}}
}

// requestHeader returns the headers of the caller's requests.
func (caller caller) requestHeader() http.Header {
	header := http.Header{"Content-Type": {"application/json"}}
	if caller.sessionToken != "" {
		header.Add("Cookie", fmt.Sprintf("__Host-elohim-session=%s", caller.sessionToken))
	}
	if caller.signInToken != "" {
		header.Add("Cookie", fmt.Sprintf("__Host-elohim-sign-in=%s", caller.signInToken))
	}
	return header
}

// call sends a request to the hub and adds its answer. It returns the body of the
// answer, whose status has to be wantStatus, and the caller, with the session or the
// unfinished sign-in that the answer starts if it does.
func (recording *hubRecording) call(from caller, method, path, body string, wantStatus int) ([]byte, caller) {
	recording.test.Helper()
	request, requestError := http.NewRequestWithContext(context.Background(), method, fmt.Sprintf("https://%s%s", recording.address, path), strings.NewReader(body))
	if requestError != nil {
		recording.test.Fatal(requestError)
	}
	request.Header = from.requestHeader()
	recording.sent.WriteString(body)
	response, sendError := from.client.Do(request)
	if sendError != nil {
		recording.test.Fatal(sendError)
	}
	content, readError := io.ReadAll(response.Body)
	if closeError := response.Body.Close(); readError != nil || closeError != nil {
		recording.test.Fatal(errors.Join(readError, closeError))
	}
	if response.StatusCode != wantStatus {
		recording.test.Errorf("%s %s answers %d %s, want %d", method, path, response.StatusCode, content, wantStatus)
	}
	// An answer to nobody comes before the operation, but on the public routes.
	if response.StatusCode != http.StatusUnauthorized && response.StatusCode != http.StatusForbidden {
		recording.markCalled(request)
	}
	name := fmt.Sprintf("%s %s: %d", method, path, response.StatusCode)
	startsSession := method == http.MethodPost && response.StatusCode == http.StatusCreated && slices.Contains([]string{sessionPath, stepCodePath, stepChangePath, firstCodePath}, path)
	if startsSession {
		cookies := response.Cookies()
		if len(cookies) != 1 {
			recording.test.Fatalf("%s sets %d cookies, want one", name, len(cookies))
		}
		from.sessionToken = cookies[0].Value
		recording.secrets = append(recording.secrets, tokenSecrets(recording.test, sessionTokenSecret, sessionTokenHashSecret, from.sessionToken)...)
		recording.add(cookiePlace, name, []byte(response.Header.Get("Set-Cookie")))
		response.Header.Del("Set-Cookie")
	} else if cookies := response.Cookies(); (path == sessionPath || path == setupPath) && response.StatusCode == http.StatusOK && len(cookies) == 1 {
		from.signInToken = cookies[0].Value
	}
	recording.addHeader(name, response.Header)
	recording.add(answerBodyPlace, name, content)
	return content, from
}

func (recording *hubRecording) markCalled(request *http.Request) {
	_, route := recording.routes.Handler(request)
	delete(recording.uncalledRoutes, route)
}

func (recording *hubRecording) addHeader(name string, header http.Header) {
	var written bytes.Buffer
	for headerName, values := range header {
		for _, value := range values {
			fmt.Fprintf(&written, "%s: %s\n", headerName, value)
		}
	}
	recording.add(answerHeaderPlace, name, written.Bytes())
}

// livePage is a page that is open on the live channel.
type livePage struct {
	connection *websocket.Conn
	// messages gets everything that the hub sends: its messages, and at the end the
	// reason with which it closes the connection. There's room for more than the test
	// causes, so that nothing is missed while nobody reads it.
	messages chan []byte
}

// openLivePage opens the live channel and follows topics on it.
func (recording *hubRecording) openLivePage(from caller, topics ...string) livePage {
	recording.test.Helper()
	testContext := recording.test.Context()
	header := from.requestHeader()
	header.Set("Origin", fmt.Sprintf("https://%s", recording.address))
	//nolint:bodyclose // Dial's documentation: "You never need to close resp.Body yourself."
	connection, response, dialError := websocket.Dial(testContext, fmt.Sprintf("wss://%s%s", recording.address, livePath), &websocket.DialOptions{HTTPClient: from.client, HTTPHeader: header})
	if dialError != nil {
		recording.test.Fatal(dialError)
	}
	recording.markCalled(response.Request)
	recording.addHeader(fmt.Sprintf("GET %s: %d", livePath, response.StatusCode), response.Header)
	page := livePage{connection: connection, messages: make(chan []byte, 10_000)}
	go func() {
		defer close(page.messages)
		for {
			_, message, readError := connection.Read(testContext)
			if closeError, isClosed := errors.AsType[websocket.CloseError](readError); isClosed {
				message = []byte(closeError.Reason)
			} else if readError != nil {
				return
			}
			select {
			case page.messages <- message:
			case <-testContext.Done():
				return
			}
			if readError != nil {
				return
			}
		}
	}()
	recording.test.Cleanup(func() {
		// The hub has closed it already, unless the test failed.
		_ = connection.CloseNow()
		for range page.messages { // until the goroutine has ended
		}
	})
	for _, topic := range topics {
		recording.send(page, fmt.Sprintf(`{"type":"subscribe","topic":%s}`, topic))
	}
	return page
}

// send sends a message of the page's to the live channel.
func (recording *hubRecording) send(page livePage, message string) {
	recording.test.Helper()
	recording.sent.WriteString(message)
	if writeError := page.connection.Write(recording.test.Context(), websocket.MessageText, []byte(message)); writeError != nil {
		recording.test.Fatal(writeError)
	}
}

// waitForEvents adds what the hub sends to the page until there was an event of each
// of these kinds of topics.
func (recording *hubRecording) waitForEvents(page livePage, topicKinds ...string) {
	recording.test.Helper()
	missingKinds := make(map[string]struct{}, len(topicKinds))
	for _, topicKind := range topicKinds {
		missingKinds[topicKind] = struct{}{}
	}
	timeout := time.After(30 * time.Second)
	for len(missingKinds) > 0 {
		select {
		case message, isOpen := <-page.messages:
			if !isOpen {
				recording.test.Fatal("the page's connection ended")
			}
			recording.add(liveMessagePlace, livePath, message)
			sent := decodeAnswer[struct {
				Type  string
				Topic struct{ Kind string }
			}](recording.test, message)
			if sent.Type == "event" {
				delete(missingKinds, sent.Topic.Kind)
			}
		case <-timeout:
			recording.test.Fatalf("the page got no event of %v", slices.Sorted(maps.Keys(missingKinds)))
		}
	}
}

// addLiveMessages adds what the hub sends to the page until it closes the connection.
func (recording *hubRecording) addLiveMessages(page livePage) {
	for message := range page.messages {
		recording.add(liveMessagePlace, livePath, message)
	}
}

// The paths that the test names more than once.
const (
	setupPath         = "/api/v1/setup"
	sessionPath       = "/api/v1/session"
	stepPath          = "/api/v1/session/step"
	stepCodePath      = "/api/v1/session/step/code"
	stepChangePath    = "/api/v1/session/step/password"
	signInSetupPath   = "/api/v1/session/step/setup"
	firstCodePath     = "/api/v1/session/step/setup/code"
	accountChangePath = "/api/v1/account/password"
	secondFactorPath  = "/api/v1/account/second-factor"
	livePath          = "/api/v1/live"
	machinesPath      = "/api/v1/machines"
	zonesPath         = "/api/v1/zones"
	settingsPath      = "/api/v1/settings"
)

// jsonBody returns the JSON object with fields.
func jsonBody(fields map[string]any) string {
	body, marshalError := json.Marshal(fields)
	if marshalError != nil {
		panic(fmt.Sprintf("encoding a body: %v", marshalError)) // the tests' own values always encode
	}
	return string(body)
}

func setupBody(token, username, password string) string {
	return jsonBody(map[string]any{"token": token, "username": username, "password": password})
}

func signInBody(username, password string) string {
	return jsonBody(map[string]any{"username": username, "password": password})
}

// decodeAnswer returns the JSON of an answer.
func decodeAnswer[TAnswer any](test *testing.T, content []byte) TAnswer {
	test.Helper()
	var answer TAnswer
	if decodeError := json.Unmarshal(content, &answer); decodeError != nil {
		test.Fatal(decodeError)
	}
	return answer
}

// sendMalformedBodies sends bodies that hold a password but can't be read, or aren't
// what the operation takes.
func (recording *hubRecording) sendMalformedBodies(from caller, method, path string) {
	recording.test.Helper()
	password := recording.newPassword()
	whole := signInBody("maple", password)
	for _, body := range []string{
		password,
		strings.TrimSuffix(whole, `"}`), // cut off
		whole + whole,
		strings.Replace(whole, "{", `{"password": "", `, 1), // a name twice
		whole + "\xff",
		jsonBody(map[string]any{"username": "maple", "password": []string{password}}),
		jsonBody(map[string]any{"username": map[string]any{"text": password}}),
		jsonBody(map[string]any{"note": password}),
		"[" + whole + "]",
	} {
		recording.call(from, method, path, body, http.StatusBadRequest)
	}
	// JSON's errors have the character at which the text goes wrong.
	for _, start := range []string{"", "1", "tr", `{`, `{"password"`, `{"password": `, `{"password": "a"`, `{"password": "\`} {
		recording.call(from, method, path, start+recording.newBarePassword(), http.StatusBadRequest)
	}
}

// failSetups attempts to set the hub up with passwords in the wrong places and with
// setup tokens that aren't its own.
func (recording *hubRecording) failSetups(nobody caller, setupToken string, wrongTokens ...string) {
	recording.test.Helper()
	typedPassword := recording.newPassword()
	for _, wrongToken := range append(wrongTokens, typedPassword) {
		recording.call(nobody, http.MethodPost, setupPath, setupBody(wrongToken, "admin", recording.newPassword()), http.StatusBadRequest)
	}
	recording.call(nobody, http.MethodPost, setupPath, setupBody(setupToken, typedPassword, recording.newPassword()), http.StatusBadRequest)
	recording.sendMalformedBodies(nobody, http.MethodPost, setupPath)
}

// failSignIns attempts to sign in until a username and an address have to wait, also
// with a password for the username.
func (recording *hubRecording) failSignIns(username, sourceAddress string) {
	recording.test.Helper()
	nobody := recording.callerFrom(sourceAddress)
	for range 5 {
		recording.call(nobody, http.MethodPost, sessionPath, signInBody(username, recording.newPassword()), http.StatusBadRequest)
	}
	recording.call(nobody, http.MethodPost, sessionPath, signInBody(username, recording.newPassword()), http.StatusTooManyRequests)
	recording.call(nobody, http.MethodPost, sessionPath, signInBody(recording.newPassword(), recording.newPassword()), http.StatusBadRequest)
	for range 14 {
		recording.call(nobody, http.MethodPost, sessionPath, signInBody(recording.newPlainPassword(), recording.newPassword()), http.StatusBadRequest)
	}
	recording.call(nobody, http.MethodPost, sessionPath, signInBody(recording.newPlainPassword(), recording.newPassword()), http.StatusTooManyRequests)
}

// runDiagnostics starts an agent with the diagnostics module, waits until the module
// runs, and returns the agent's machine.
func (recording *hubRecording) runDiagnostics(admin caller) (machineID string) {
	recording.test.Helper()
	recording.call(admin, http.MethodPatch, settingsPath, `{"developerMode": true}`, http.StatusOK)
	hub := signedInHub{address: recording.address, sessionToken: admin.sessionToken}
	hub.startAgent(recording.test, map[string]sdk.Constructor{
		diagnostics.ModuleID: diagnostics.New(diagnostics.Options{Executable: os.Executable}),
	})
	hub.waitUntilSeen(recording.test, time.Time{})
	machines, _ := recording.call(admin, http.MethodGet, machinesPath, "", http.StatusOK)
	listed := decodeAnswer[struct{ Machines []struct{ ID string } }](recording.test, machines).Machines
	if len(listed) != 1 {
		recording.test.Fatalf("the hub lists %d machines, want the agent's", len(listed))
	}
	machineID = listed[0].ID
	// The agent reports its modules only after the machine is up, and until then the
	// hub refuses to enable one. It lists none before that.
	recording.waitForModule(admin, machineID, `"stale":false`)
	modulePath := fmt.Sprintf("%s/%s/modules/%s", machinesPath, machineID, diagnostics.ModuleID)
	recording.call(admin, http.MethodPut, modulePath, `{"enabled": true, "config": {"note": "a note"}}`, http.StatusOK)
	recording.waitForModule(admin, machineID, `"state":"running"`)
	return machineID
}

// waitForModule waits until the hub's list of the machine's modules has the text.
func (recording *hubRecording) waitForModule(admin caller, machineID, text string) {
	recording.test.Helper()
	for deadline := time.Now().Add(40 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		modules, _ := recording.call(admin, http.MethodGet, fmt.Sprintf("%s/%s/modules", machinesPath, machineID), "", http.StatusOK)
		if bytes.Contains(modules, []byte(text)) {
			return
		}
		if time.Now().After(deadline) {
			recording.test.Fatalf("the hub lists the modules %s, want %s", modules, text)
		}
	}
}

// useEveryOperation calls the operations that the rest of the test doesn't.
func (recording *hubRecording) useEveryOperation(admin, viewer caller, machineID string) {
	recording.test.Helper()
	machinePath := machinesPath + "/" + machineID
	modulePath := fmt.Sprintf("%s/modules/%s", machinePath, diagnostics.ModuleID)
	recording.call(admin, http.MethodPost, modulePath+"/capabilities/"+diagnostics.CapabilityEmitTestEvent, `{"message": "a test"}`, http.StatusOK)
	recording.call(admin, http.MethodPut, modulePath, `{"config": {"note": "another"}}`, http.StatusOK)
	recording.call(admin, http.MethodPut, modulePath, `{"enabled": false}`, http.StatusOK)
	recording.call(admin, http.MethodPost, machinesPath, `{"address": "127.0.0.1", "port": 1, "displayName": "Birch", "platform": "linux"}`, http.StatusCreated)
	recording.call(admin, http.MethodPatch, machinePath, `{"displayName": "Maple"}`, http.StatusOK)
	recording.call(admin, http.MethodPost, machinePath+"/token", `{"platform": "docker"}`, http.StatusOK)
	// A development build has no release to update to. The refusal is audited too.
	recording.call(admin, http.MethodPost, machinePath+"/update", "", http.StatusConflict)

	zone, _ := recording.call(admin, http.MethodPost, zonesPath, `{"name": "Lab"}`, http.StatusCreated)
	zonePath := fmt.Sprintf("%s/%s", zonesPath, decodeAnswer[struct{ ID string }](recording.test, zone).ID)
	recording.call(viewer, http.MethodPatch, zonePath, `{"exposed": true}`, http.StatusForbidden)
	recording.call(admin, http.MethodPatch, zonePath, `{"exposed": true}`, http.StatusOK)

	now := time.Now().UnixMilli()
	for _, path := range []string{
		"/", "/hosts", sessionPath, "/api/v1/version", "/api/v1/screens/host?machine=" + machineID, machinePath,
		fmt.Sprintf("%s/metrics?name=core.uptime_seconds&from=%d&to=%d&points=10", machinePath, now-60_000, now),
		machinePath + "/events", "/api/v1/modules/" + diagnostics.ModuleID, "/api/v1/metrics/latest?name=core.uptime_seconds",
		"/api/v1/metrics/thresholds", "/api/v1/overview", zonesPath, zonePath, settingsPath, "/api/v1/release", "/api/v1/demo",
	} {
		recording.call(admin, http.MethodGet, path, "", http.StatusOK)
	}
	recording.call(admin, http.MethodDelete, zonePath, "", http.StatusNoContent)
}

// setUpWhileSigningIn sets the second factor up that the caller's unfinished sign-in asks
// for, and returns the caller with the session that this begins and the recovery codes.
func (recording *hubRecording) setUpWhileSigningIn(unfinished caller) (signedIn caller, recoveryCodes []string) {
	recording.test.Helper()
	content, _ := recording.call(unfinished, http.MethodGet, signInSetupPath, "", http.StatusOK)
	key := decodeAnswer[struct{ Key string }](recording.test, content).Key
	wrongCode := accountstest.WrongAuthenticatorCode(recording.test, key, time.Now())
	recording.call(unfinished, http.MethodPost, firstCodePath, jsonBody(map[string]any{"code": wrongCode}), http.StatusBadRequest)
	recording.call(unfinished, http.MethodPost, stepCodePath, jsonBody(map[string]any{"code": wrongCode}), http.StatusConflict)
	firstCode := accountstest.AuthenticatorCode(recording.test, key, time.Now())
	content, signedIn = recording.call(unfinished, http.MethodPost, firstCodePath, jsonBody(map[string]any{"code": firstCode}), http.StatusCreated)
	recoveryCodes = decodeAnswer[struct{ RecoveryCodes []string }](recording.test, content).RecoveryCodes
	if len(recoveryCodes) != 10 {
		recording.test.Fatalf("the hub shows %d recovery codes, want ten", len(recoveryCodes))
	}
	return signedIn, recoveryCodes
}

// signInWithRecoveryCode signs the user in with the password and the recovery code.
func (recording *hubRecording) signInWithRecoveryCode(nobody caller, username, password, recoveryCode string) (signedIn caller) {
	recording.test.Helper()
	_, unfinished := recording.call(nobody, http.MethodPost, sessionPath, signInBody(username, password), http.StatusOK)
	_, signedIn = recording.call(unfinished, http.MethodPost, stepCodePath, jsonBody(map[string]any{"recoveryCode": recoveryCode}), http.StatusCreated)
	return signedIn
}

// useSecondFactor calls the operations of a second factor, for the viewer, whose
// second factor is off again afterwards.
func (recording *hubRecording) useSecondFactor(viewer caller) {
	recording.test.Helper()
	nobody := caller{client: viewer.client}
	setUp := func() (recoveryCodes []string) {
		content, _ := recording.call(viewer, http.MethodGet, secondFactorPath+"/setup", "", http.StatusOK)
		key := decodeAnswer[struct{ Current struct{ Key string } }](recording.test, content).Current.Key
		wrongCode := accountstest.WrongAuthenticatorCode(recording.test, key, time.Now())
		recording.call(viewer, http.MethodPost, secondFactorPath+"/setup/code", jsonBody(map[string]any{"code": wrongCode}), http.StatusBadRequest)
		firstCode := accountstest.AuthenticatorCode(recording.test, key, time.Now())
		content, _ = recording.call(viewer, http.MethodPost, secondFactorPath+"/setup/code", jsonBody(map[string]any{"code": firstCode}), http.StatusOK)
		return decodeAnswer[struct{ RecoveryCodes []string }](recording.test, content).RecoveryCodes
	}
	checkRecoveryCodes := func(recoveryCodes []string) {
		recording.test.Helper()
		if len(recoveryCodes) != 10 {
			recording.test.Fatalf("the hub shows %d recovery codes, want ten", len(recoveryCodes))
		}
	}
	codeBody := func(recoveryCode string) string { return jsonBody(map[string]any{"recoveryCode": recoveryCode}) }
	password := signInBody("viewer", accountstest.Password)

	turnOn := func() {
		recording.call(viewer, http.MethodPost, secondFactorPath+"/turn-on", jsonBody(map[string]any{"currentPassword": accountstest.Password}), http.StatusNoContent)
	}
	turnOn()
	recording.call(viewer, http.MethodGet, secondFactorPath+"/setup", "", http.StatusOK)
	recording.call(viewer, http.MethodDelete, secondFactorPath+"/setup", "", http.StatusNoContent)
	turnOn()
	recoveryCodes := setUp()
	checkRecoveryCodes(recoveryCodes)
	recording.call(viewer, http.MethodGet, secondFactorPath, "", http.StatusOK)
	recording.call(viewer, http.MethodPost, secondFactorPath+"/replace", codeBody(recoveryCodes[0]), http.StatusNoContent)
	setUp()
	content, _ := recording.call(viewer, http.MethodPost, secondFactorPath+"/recovery-codes", codeBody(recoveryCodes[1]), http.StatusOK)
	recording.call(viewer, http.MethodPost, secondFactorPath+"/turn-off", codeBody(recoveryCodes[2]), http.StatusBadRequest)
	recoveryCodes = decodeAnswer[struct{ RecoveryCodes []string }](recording.test, content).RecoveryCodes
	checkRecoveryCodes(recoveryCodes)

	_, givenUp := recording.call(nobody, http.MethodPost, sessionPath, password, http.StatusOK)
	recording.call(givenUp, http.MethodGet, stepPath, "", http.StatusOK)
	recording.call(givenUp, http.MethodDelete, stepPath, "", http.StatusNoContent)
	_, unfinished := recording.call(nobody, http.MethodPost, sessionPath, password, http.StatusOK)
	for range 4 { // the second to fifth wrong code in a row
		recording.call(unfinished, http.MethodPost, stepCodePath, codeBody("AAAA-AAAA-AAAA-AAAA"), http.StatusBadRequest)
	}
	recording.call(unfinished, http.MethodPost, stepCodePath, codeBody(recoveryCodes[0]), http.StatusTooManyRequests)
	recording.runCommand(0, "login", "allow", "127.0.0.1")
	recording.call(unfinished, http.MethodPost, stepCodePath, codeBody(recoveryCodes[0]), http.StatusCreated)
	recording.call(viewer, http.MethodPost, secondFactorPath+"/turn-off", codeBody(recoveryCodes[1]), http.StatusNoContent)
}

// resetAdminAndViewer runs the commands that let a user back in: the admin gives the
// temporary password, the recovery code and a new password, and the viewer has nothing to
// set up.
func (recording *hubRecording) resetAdminAndViewer(nobody caller, recoveryCode string) {
	recording.test.Helper()
	temporaryPassword := printedPassword(recording.test, recording.runCommand(0, "login", "reset-password", "admin"))
	_, unfinished := recording.call(nobody, http.MethodPost, sessionPath, signInBody("admin", temporaryPassword), http.StatusOK)
	recording.call(unfinished, http.MethodPost, stepCodePath, jsonBody(map[string]any{"recoveryCode": recoveryCode}), http.StatusOK)
	recording.call(unfinished, http.MethodPost, stepChangePath, jsonBody(map[string]any{"newPassword": temporaryPassword}), http.StatusBadRequest)
	recording.call(unfinished, http.MethodPost, stepChangePath, jsonBody(map[string]any{"newPassword": recording.newPassword()}), http.StatusCreated)
	recording.addStoredHashes()
	recording.runCommand(0, "login", "reset-second-factor", "viewer")
	pastedPassword := recording.newPlainPassword()
	recording.sent.WriteString(pastedPassword)
	command := startProcess(recording.test, []string{"login", "reset-second-factor", pastedPassword}, "ELOHIM_DATA_DIR="+recording.dataDirectory)
	if exitCode := command.wait(recording.test); exitCode != 1 {
		recording.test.Errorf("a password for the username: exit code %d, want 1; stderr:\n%s", exitCode, command.standardError)
	}
	recording.add(errorOutputPlace, "a password for the username", command.standardError.Bytes())
}

// expectedAuditActions are the actions that the test causes, but for those of the
// hub's own start and the agent's.
var expectedAuditActions = []string{
	"setup.failed", "setup.completed", "sign_in.failed", "sign_in.completed", "sign_out.completed",
	"sign_in.password_accepted", "second_factor.setup_started", "second_factor.setup_cancelled", "second_factor.first_code_refused", "second_factor.turned_on",
	"second_factor.replaced", "recovery_codes.renewed", "second_factor.change_refused", "code.wait_started", "second_factor.turned_off",
	"sign_in.code_accepted", "password.reset", "second_factor.reset",
	"password.changed", "password.change_failed", "username.wait_started", "address.wait_started", "address.allowed",
	"tls_certificate.reset", "setting.changed", "machine.registered", "machine.changed", "machine.token_issued",
	"machine.update_requested", "module.enabled", "module.configured", "module.disabled", "zone.created", "zone.changed", "zone.deleted",
}

// recordHub uses the real program in every way that has to do with passwords,
// sessions and setup tokens, and every other operation of its API, and returns all
// that it gave out and stored.
func recordHub(test *testing.T) *hubRecording {
	recording := newHubRecording(test)
	nobody := recording.callerFrom("127.0.0.1")

	firstRun := recording.start()
	replacedToken := recording.setupToken(firstRun)
	recording.failSetups(nobody, replacedToken)
	firstRun.stop(test)
	recording.addHubOutput("first start", firstRun)

	secondRun := recording.start()
	setupToken := recording.setupToken(secondRun)
	recording.failSetups(nobody, setupToken, replacedToken)
	firstPassword, password := recording.newPassword(), recording.newPassword()
	_, unfinished := recording.call(nobody, http.MethodPost, setupPath, setupBody(setupToken, "admin", firstPassword), http.StatusOK)
	admin, recoveryCodes := recording.setUpWhileSigningIn(unfinished)
	recording.addStoredHashes()
	recording.call(nobody, http.MethodPost, setupPath, setupBody(setupToken, "second", recording.newPassword()), http.StatusConflict)
	recording.call(nobody, http.MethodGet, setupPath, "", http.StatusOK)
	recording.call(nobody, http.MethodGet, sessionPath, "", http.StatusUnauthorized)
	recording.sendMalformedBodies(nobody, http.MethodPost, sessionPath)
	recording.call(nobody, http.MethodPost, sessionPath, signInBody("admin", strings.Repeat(password, 1000)), http.StatusRequestEntityTooLarge)

	// Another session of the admin's, with an open page, which the change of the
	// password ends.
	otherAdmin := recording.signInWithRecoveryCode(nobody, "ADMIN", firstPassword, recoveryCodes[0])
	otherPage := recording.openLivePage(otherAdmin, `{"kind":"fleet"}`)
	machineID := recording.runDiagnostics(admin)
	page := recording.openLivePage(admin, `{"kind":"fleet"}`, fmt.Sprintf(`{"kind":"machineState","machineId":%q}`, machineID),
		`{"kind":"metricSamples","machineId":"demo","series":"core.cpu_usage_ratio"}`,
		fmt.Sprintf(`{"kind":"moduleEvents","machineId":%q}`, machineID))
	refusedPages := []livePage{recording.openLivePage(admin), recording.openLivePage(admin)}
	recording.send(refusedPages[0], jsonBody(map[string]any{"type": password, "topic": map[string]any{}}))
	recording.send(refusedPages[1], recording.newBarePassword())

	recording.call(admin, http.MethodPut, accountChangePath, jsonBody(map[string]any{"currentPassword": recording.newPassword(), "newPassword": password}), http.StatusBadRequest)
	recording.sendMalformedBodies(admin, http.MethodPut, accountChangePath)
	recording.call(admin, http.MethodPut, accountChangePath, jsonBody(map[string]any{"currentPassword": firstPassword, "newPassword": password}), http.StatusNoContent)
	recording.addStoredHashes()
	recording.call(otherAdmin, http.MethodGet, sessionPath, "", http.StatusUnauthorized)

	addViewer(test, recording.dataDirectory)
	recording.secrets = append(recording.secrets, passwordSecrets(accountstest.Password)...)
	recording.addStoredHashes()
	_, viewer := recording.call(nobody, http.MethodPost, sessionPath, signInBody("viewer", accountstest.Password), http.StatusCreated)
	recording.useEveryOperation(admin, viewer, machineID)
	recording.useSecondFactor(viewer)
	recording.waitForEvents(page, "fleet", "machineState", "metricSamples", "moduleEvents")
	recording.call(viewer, http.MethodDelete, sessionPath, "", http.StatusNoContent)
	recording.call(viewer, http.MethodGet, sessionPath, "", http.StatusUnauthorized)

	recording.failSignIns("viewer", "127.0.0.2")
	recording.runCommand(0, "login", "allow", "127.0.0.2")
	recording.signInWithRecoveryCode(recording.callerFrom("127.0.0.2"), "admin", password, recoveryCodes[1])
	recording.runCommand(0, "tls", "reset")
	recording.runCommand(1, "login", "allow", "nowhere")
	recording.runCommand(1, "tls", "reset", "--data-dir", filepath.Join(recording.dataDirectory, "missing"))
	recording.runCommand(2, "no", "command")
	recording.runCommand(0, "-help")
	recording.resetAdminAndViewer(nobody, recoveryCodes[2])

	recording.addDataFolder("while the hub runs")
	secondRun.stop(test)
	recording.addHubOutput("second start", secondRun)
	recording.addLiveMessages(page)
	recording.addLiveMessages(otherPage)
	for _, refusedPage := range refusedPages {
		recording.addLiveMessages(refusedPage)
	}

	// With migrations to do, the hub takes a snapshot first. The second one of all then
	// fails, as it has been applied already, and with it the start.
	executeOn(test, filepath.Join(recording.dataDirectory, "elohim.db"), "DELETE FROM goose_db_version WHERE version_id > 1")
	failedRun := startHubProcess(test, "ELOHIM_DATA_DIR="+recording.dataDirectory, "ELOHIM_LISTEN="+recording.address, "ELOHIM_LOG_LEVEL=debug")
	if exitCode := failedRun.wait(test); exitCode != 1 {
		test.Errorf("the start with a migration that fails: exit code %d, want 1; stdout:\n%s", exitCode, failedRun.standardOutput)
	}
	recording.addHubOutput("failed start", failedRun)
	recording.addDataFolder("at the end")
	recording.addDatabaseValues()
	return recording
}

// addViewer adds the user "viewer", who can only look, beside a running hub.
func addViewer(test *testing.T, dataDirectory string) {
	test.Helper()
	mainDatabase, openError := database.Open(context.Background(), filepath.Join(dataDirectory, "elohim.db"))
	if openError != nil {
		test.Fatal(openError)
	}
	defer func() {
		if closeError := mainDatabase.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	accountstest.AddUser(test, mainDatabase, "viewer", accounts.RoleViewer)
}

// addDatabaseValues adds what is in each database of a hub that has stopped.
func (recording *hubRecording) addDatabaseValues() {
	recording.test.Helper()
	paths := []string{"elohim.db", "audit.db", "metrics.db"}
	snapshots, listError := fs.Glob(os.DirFS(recording.dataDirectory), "snapshots/*.db")
	if listError != nil {
		recording.test.Fatal(listError)
	}
	for _, path := range slices.Concat(paths, snapshots) {
		recording.add(filePlaceKind(path), "values of "+path, databaseValues(recording.test, filepath.Join(recording.dataDirectory, path)))
	}
}

// AC-16: no password, session token, setup token or hash of one is in anything that
// the hub logs, answers, sends on the live channel, prints as a command or stores,
// but where it belongs: the setup token in the one log line that announces it, a
// session token in the cookie of the answer that starts the session, and the hashes
// of passwords and session tokens in elohim.db and its snapshots. The test fails if it
// looked at nothing: at a route that wasn't called, an audit entry that is missing,
// no live message, or a secret that isn't where it belongs.
func TestNoSecretInAnyOutput(test *testing.T) {
	test.Parallel() // it waits for an agent and hashes many passwords
	recording := recordHub(test)

	for _, found := range findSecrets(recording.places, recording.secrets) {
		test.Errorf("%s (%s) has a %s, as %s", found.place, found.name, found.secret, found.form)
	}
	if len(recording.uncalledRoutes) > 0 {
		test.Errorf("the test never called %v", slices.Sorted(maps.Keys(recording.uncalledRoutes)))
	}
	auditedActions := map[string]struct{}{}
	for _, record := range auditRecords(test, recording.dataDirectory) {
		auditedActions[record.Action] = struct{}{}
	}
	for _, action := range expectedAuditActions {
		if _, isAudited := auditedActions[action]; !isAudited {
			test.Errorf("no %s in the audit log", action)
		}
	}
	checkNoPartOfBarePasswords(test, recording.places)
	checkSecretsWhereTheyBelong(test, recording)
	checkSearchOfEachPlace(test, recording)
}

// checkNoPartOfBarePasswords fails the test for a line of the log with even one
// character of a password that was sent in a malformed body or live message.
func checkNoPartOfBarePasswords(test *testing.T, places []place) {
	test.Helper()
	for _, searched := range places {
		if searched.kind == logPlace && bytes.ContainsAny(searched.content, bareCharacters) {
			test.Errorf("a log line (%s) has a part of a malformed body or message", searched.name)
		}
	}
}

// checkSecretsWhereTheyBelong fails the test for a secret that isn't where it
// belongs: then what the search looked at wasn't what it was meant to look at.
func checkSecretsWhereTheyBelong(test *testing.T, recording *hubRecording) {
	test.Helper()
	latestHashes := map[secretKind]secret{}
	for _, wanted := range recording.secrets {
		switch wanted.kind {
		case passwordSecret:
			if !bytes.Contains(recording.sent.Bytes(), wanted.forms["JSON"]) && !bytes.Contains(recording.sent.Bytes(), wanted.value) {
				test.Error("a password was never sent to the hub")
			}
		case sessionTokenSecret, setupTokenSecret:
			if len(wanted.value) != 64 {
				continue // the bytes that the text stands for
			}
			if foundPlaces := placesWith(recording.places, wanted); len(foundPlaces) != 1 {
				test.Errorf("a %s is in %d places, want one", wanted.kind, len(foundPlaces))
			}
		case passwordHashSecret, sessionTokenHashSecret:
			latestHashes[wanted.kind] = wanted
		case derivedPasswordSecret, passwordDigestSecret, setupTokenHashSecret: // nowhere
		}
	}
	for _, kind := range []secretKind{passwordHashSecret, sessionTokenHashSecret} {
		foundKinds := map[placeKind]struct{}{}
		for _, found := range placesWith(recording.places, latestHashes[kind]) {
			foundKinds[found.kind] = struct{}{}
		}
		want := []placeKind{mainDatabasePlace, snapshotPlace}
		if got := slices.Sorted(maps.Keys(foundKinds)); !slices.Equal(got, want) {
			test.Errorf("the latest %s is in %q, want it in %q", kind, got, want)
		}
	}
}

// checkSearchOfEachPlace puts a secret of each kind, in each form, into a place of
// each kind, and fails the test unless the search finds all of them but those that
// belong there.
func checkSearchOfEachPlace(test *testing.T, recording *hubRecording) {
	test.Helper()
	secretsByKind, placesByKind := map[secretKind]secret{}, map[placeKind]place{}
	for _, known := range recording.secrets {
		secretsByKind[known.kind] = known
	}
	for _, searched := range recording.places {
		if smallest, isKnown := placesByKind[searched.kind]; !isKnown || len(searched.content) < len(smallest.content) {
			placesByKind[searched.kind] = searched
		}
	}
	if len(secretsByKind) != 8 || len(placesByKind) != 13 {
		test.Errorf("the hub gave out %d kinds of places and the test has %d kinds of secrets, want 13 and 8", len(placesByKind), len(secretsByKind))
	}
	var unfound []string
	for _, searched := range placesByKind {
		for _, planted := range secretsByKind {
			for _, form := range planted.forms {
				withSecret := place{kind: searched.kind, name: searched.name, content: slices.Concat(searched.content, form)}
				if len(findSecrets([]place{withSecret}, []secret{planted})) == 0 {
					unfound = append(unfound, fmt.Sprintf("%s in %s", planted.kind, searched.kind))
				}
			}
		}
	}
	slices.Sort(unfound)
	want := []string{
		"password hash in elohim.db", "password hash in snapshot of elohim.db",
		"session token hash in elohim.db", "session token hash in snapshot of elohim.db",
		"session token in cookie of an answer that starts a session", "setup token in announcement of the setup token",
	}
	if got := slices.Compact(unfound); !slices.Equal(got, want) {
		test.Errorf("the search takes these for where a secret belongs:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
