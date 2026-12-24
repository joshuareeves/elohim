package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"elohim/internal/agent"
	"elohim/internal/hub/accounts/accountstest"
	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/sdk"
)

// Tests for spec m2/hub-tls; AC numbers refer to it. Each runs the command as a
// process of its own.

// fingerprintPattern finds a fingerprint as browsers show it, alone on a line.
var fingerprintPattern = regexp.MustCompile(`(?m)^[0-9A-F]{2}(?::[0-9A-F]{2}){31}$`)

// fingerprintOf is the fingerprint of a DER certificate, computed
// independently of the hub's code.
func fingerprintOf(certificate []byte) string {
	digest := sha256.Sum256(certificate)
	digitPairs := make([]string, 0, len(digest))
	for _, digestByte := range digest {
		digitPairs = append(digitPairs, fmt.Sprintf("%02X", digestByte))
	}
	return strings.Join(digitPairs, ":")
}

// servedFingerprint returns the fingerprint of the certificate that the hub at
// address presents to a new connection.
func servedFingerprint(test *testing.T, address string) string {
	test.Helper()
	dialContext, cancelDial := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelDial()
	//nolint:gosec // G402: it's about which certificate is presented, by a hub on this machine (refuseOtherMachines).
	dialer := tls.Dialer{NetDialer: &net.Dialer{Control: refuseOtherMachines}, Config: &tls.Config{InsecureSkipVerify: true}}
	connection, dialError := dialer.DialContext(dialContext, "tcp", address)
	if dialError != nil {
		test.Fatal(dialError)
	}
	certificate := connection.(*tls.Conn).ConnectionState().PeerCertificates[0]
	if closeError := connection.Close(); closeError != nil {
		test.Error(closeError)
	}
	return fingerprintOf(certificate.Raw)
}

// mustReset runs "tls reset" on dataDirectory, which has to succeed, and
// returns the fingerprint that it printed.
func mustReset(test *testing.T, dataDirectory string) string {
	test.Helper()
	reset := startProcess(test, []string{"tls", "reset"}, "ELOHIM_DATA_DIR="+dataDirectory)
	if exitCode := reset.wait(test); exitCode != 0 {
		test.Fatalf("the reset ended with exit code %d, want 0; stderr:\n%s", exitCode, reset.standardError)
	}
	fingerprints := fingerprintPattern.FindAllString(reset.standardOutput.String(), -1)
	if len(fingerprints) != 1 {
		test.Fatalf("the reset printed %d fingerprints, want one:\n%s", len(fingerprints), reset.standardOutput)
	}
	return fingerprints[0]
}

// stop ends a hub process and fails the test unless it exits cleanly.
func (process *hubProcess) stop(test *testing.T) {
	test.Helper()
	if signalError := process.command.Process.Signal(syscall.SIGTERM); signalError != nil {
		test.Fatal(signalError)
	}
	if exitCode := process.wait(test); exitCode != 0 {
		test.Fatalf("the hub's exit code is %d, want 0; stdout:\n%s", exitCode, process.standardOutput)
	}
}

// startedDataDirectory returns the data folder of a hub that has started once
// and stopped.
func startedDataDirectory(test *testing.T) string {
	test.Helper()
	dataDirectory := filepath.Join(test.TempDir(), "data")
	address := freeLoopbackAddress(test)
	process := startHubProcess(test, "ELOHIM_DATA_DIR="+dataDirectory, "ELOHIM_LISTEN="+address)
	waitUntilServing(test, process, address)
	process.stop(test)
	return dataDirectory
}

// copyDataDirectory returns a copy of a stopped hub's data folder, with the
// same modes.
func copyDataDirectory(test *testing.T, dataDirectory string) string {
	test.Helper()
	copiedDirectory := filepath.Join(test.TempDir(), "data")
	if createError := os.Mkdir(copiedDirectory, 0o700); createError != nil {
		test.Fatal(createError)
	}
	copiedRoot, openError := os.OpenRoot(copiedDirectory)
	if openError != nil {
		test.Fatal(openError)
	}
	defer func() {
		if closeError := copiedRoot.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	originalFiles := os.DirFS(dataDirectory)
	entries, listError := fs.ReadDir(originalFiles, ".")
	if listError != nil {
		test.Fatal(listError)
	}
	for _, entry := range entries {
		details, inspectError := entry.Info()
		if inspectError != nil {
			test.Fatal(inspectError)
		}
		content, readError := fs.ReadFile(originalFiles, entry.Name())
		if readError != nil {
			test.Fatal(readError)
		}
		if writeError := copiedRoot.WriteFile(entry.Name(), content, details.Mode().Perm()); writeError != nil {
			test.Fatal(writeError)
		}
	}
	return copiedDirectory
}

// everythingIn returns directory, as ".", and each file and folder in it, with
// its mode and a hash of what's in it. Not of what's in -shm files: they are
// SQLite's shared memory, which reading a database that is in use changes too,
// and this process would lose the locks it holds on one by reading it.
func everythingIn(test *testing.T, directory string) map[string]string {
	test.Helper()
	modeAndHashByPath := map[string]string{}
	files := os.DirFS(directory)
	walkError := fs.WalkDir(files, ".", func(path string, entry fs.DirEntry, entryError error) error {
		if entryError != nil {
			return entryError
		}
		details, inspectError := entry.Info()
		if inspectError != nil {
			return inspectError
		}
		modeAndHashByPath[path] = details.Mode().String()
		if entry.IsDir() || strings.HasSuffix(path, "-shm") {
			return nil
		}
		content, readError := fs.ReadFile(files, path)
		modeAndHashByPath[path] += fmt.Sprintf(" %x", sha256.Sum256(content))
		return readError
	})
	if walkError != nil {
		test.Fatal(walkError)
	}
	return modeAndHashByPath
}

// executeOn executes statement on a database file of a hub, with arguments for its
// placeholders.
func executeOn(test *testing.T, path, statement string, arguments ...any) {
	test.Helper()
	pool, openError := database.Open(context.Background(), path)
	if openError != nil {
		test.Fatal(openError)
	}
	_, executeError := pool.ExecContext(context.Background(), statement, arguments...)
	if closeError := pool.Close(); executeError != nil || closeError != nil {
		test.Fatal(errors.Join(executeError, closeError))
	}
}

// storedFingerprint returns the fingerprint of the certificate in elohim.db.
func storedFingerprint(test *testing.T, dataDirectory string) string {
	test.Helper()
	pool, openError := database.Open(context.Background(), filepath.Join(dataDirectory, "elohim.db"))
	if openError != nil {
		test.Fatal(openError)
	}
	var certificate []byte
	scanError := pool.QueryRowContext(context.Background(), "SELECT certificate FROM tls_certificates").Scan(&certificate)
	if closeError := pool.Close(); scanError != nil || closeError != nil {
		test.Fatal(errors.Join(scanError, closeError))
	}
	if _, parseError := x509.ParseCertificate(certificate); parseError != nil {
		test.Fatal(parseError)
	}
	return fingerprintOf(certificate)
}

// auditRecordsOf returns the audit entries of action, oldest first.
func auditRecordsOf(test *testing.T, dataDirectory, action string) []audit.Record {
	test.Helper()
	var matchingRecords []audit.Record
	for _, record := range auditRecords(test, dataDirectory) {
		if record.Action == action {
			matchingRecords = append(matchingRecords, record)
		}
	}
	return matchingRecords
}

// auditRecords returns the audit log's first page, oldest first: more than the
// tests cause.
func auditRecords(test *testing.T, dataDirectory string) []audit.Record {
	test.Helper()
	pool, openError := database.Open(context.Background(), filepath.Join(dataDirectory, "audit.db"))
	if openError != nil {
		test.Fatal(openError)
	}
	records, readError := audit.New(pool).Read(context.Background(), 0, audit.MaxPageSize)
	if closeError := pool.Close(); readError != nil || closeError != nil {
		test.Fatal(errors.Join(readError, closeError))
	}
	return records
}

// listedMachine is what these tests read of a machine in the API's list.
type listedMachine struct {
	State      string `json:"state"`
	LastSeenAt int64  `json:"lastSeenAt"`
}

// signedInHub is a running hub and an admin's session with it.
type signedInHub struct {
	address, sessionToken string
}

// callAPI sends a request to the hub and decodes the answer, whose status must be
// wantStatus, into answer.
func (hub signedInHub) callAPI(test *testing.T, method, path, body string, wantStatus int, answer any) {
	test.Helper()
	request, requestError := http.NewRequestWithContext(context.Background(), method, fmt.Sprintf("https://%s%s", hub.address, path), strings.NewReader(body))
	if requestError != nil {
		test.Fatal(requestError)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Cookie", fmt.Sprintf("__Host-elohim-session=%s", hub.sessionToken))
	response, sendError := hubClient.Do(request)
	if sendError != nil {
		test.Fatal(sendError)
	}
	decodeError := json.NewDecoder(response.Body).Decode(answer)
	if closeError := response.Body.Close(); decodeError != nil || closeError != nil || response.StatusCode != wantStatus {
		test.Fatalf("%s %s: status %d, want %d (%v)", method, path, response.StatusCode, wantStatus, errors.Join(decodeError, closeError))
	}
}

// registerMachine registers a machine at a loopback port with the hub, and returns
// the pin and the token for its agent.
func (hub signedInHub) registerMachine(test *testing.T, port uint16) (pin, token string) {
	test.Helper()
	var registered struct {
		Pin   string `json:"pin"`
		Token string `json:"token"`
	}
	hub.callAPI(test, http.MethodPost, "/api/v1/machines",
		fmt.Sprintf(`{"address": "127.0.0.1", "port": %d, "displayName": "Agent on %d", "platform": "docker"}`, port, port),
		http.StatusCreated, &registered)
	return registered.Pin, registered.Token
}

// waitUntilSeen waits until the hub lists a machine as up whose agent answered
// after the time given.
func (hub signedInHub) waitUntilSeen(test *testing.T, after time.Time) {
	test.Helper()
	var answer struct {
		Machines []listedMachine `json:"machines"`
	}
	// Longer than two of the hub's heartbeats.
	for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		hub.callAPI(test, http.MethodGet, "/api/v1/machines", "", http.StatusOK, &answer)
		for _, machine := range answer.Machines {
			if machine.State == "up" && machine.LastSeenAt > after.UnixMilli() {
				return
			}
		}
	}
	test.Fatalf("the hub lists %+v, want one up and seen after %v", answer.Machines, after)
}

// startAgent runs an agent with the modules in registry on a loopback port until the
// test ends, enrolled with the hub, and returns its state folder.
func (hub signedInHub) startAgent(test *testing.T, registry map[string]sdk.Constructor) string {
	test.Helper()
	listenAddress := freeLoopbackAddress(test)
	pin, tokenText := hub.registerMachine(test, netip.MustParseAddrPort(listenAddress).Port())
	token, tokenError := agent.ParseToken(tokenText)
	if tokenError != nil {
		test.Fatal(tokenError)
	}
	stateDirectory := test.TempDir()
	config := agent.RunConfig{
		// An empty folder: the agent needs no metrics of this machine.
		StateDirectory: stateDirectory, ListenAddress: listenAddress, HostRoot: test.TempDir(), Packaging: agent.PackagingContainer,
		DockerSocketPath: filepath.Join(stateDirectory, "no-docker.sock"),
		Enrollment:       &agent.EnrollConfig{StateDirectory: stateDirectory, HubPin: pin, Token: token},
	}
	agentContext, stopAgent := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- agent.Run(agentContext, config, registry, slog.New(slog.DiscardHandler), func() {}) }()
	test.Cleanup(func() {
		stopAgent()
		if runError := <-stopped; runError != nil {
			test.Errorf("the agent ended with %v", runError)
		}
	})
	return stateDirectory
}

// countLogged counts the entries with message.
func countLogged(entries []map[string]any, message string) int {
	count := 0
	for _, entry := range entries {
		if entry["msg"] == message {
			count++
		}
	}
	return count
}

// AC-9, AC-10: beside a running hub the reset prints the fingerprint of a new
// certificate, that the hub has to be restarted, and what to do about browsers
// after a leak. The hub goes on with the old certificate, its databases and its
// connection to an agent. From its next start it serves the new certificate, and
// its pin for agents is the same.
func TestTLSResetBesideARunningHub(test *testing.T) {
	test.Parallel() // it waits for one of the hub's heartbeats
	dataDirectory := filepath.Join(test.TempDir(), "data")
	address := freeLoopbackAddress(test)
	firstRun := startHubProcess(test, "ELOHIM_DATA_DIR="+dataDirectory, "ELOHIM_LISTEN="+address)
	waitUntilServing(test, firstRun, address)
	hub := signedInHub{address: address, sessionToken: accountstest.AddAdminSession(test, filepath.Join(dataDirectory, "elohim.db"))}
	agentStateDirectory := hub.startAgent(test, nil)
	hub.waitUntilSeen(test, time.Time{})
	oldFingerprint := servedFingerprint(test, address)

	reset := startProcess(test, []string{"tls", "reset", "--data-dir", dataDirectory})
	if exitCode := reset.wait(test); exitCode != 0 {
		test.Fatalf("the reset ended with exit code %d, want 0; stderr:\n%s", exitCode, reset.standardError)
	}
	resetAt := time.Now()

	newFingerprint := fingerprintPattern.FindString(reset.standardOutput.String())
	if newFingerprint == "" || newFingerprint == oldFingerprint {
		test.Errorf("the reset printed the fingerprint %q, want a new one", newFingerprint)
	}
	printedText := strings.Join(strings.Fields(reset.standardOutput.String()), " ")
	for _, statement := range []string{
		"The hub has a new TLS certificate. Its SHA-256 fingerprint is " + newFingerprint,
		"The hub uses it from its next start. If it is running, restart it.",
		"If the old certificate's key may have leaked, also remove the exception for the old certificate from every browser that stored one.",
		"The reset doesn't revoke the old certificate: a browser that accepted it goes on trusting it until it runs out.",
	} {
		if !strings.Contains(printedText, statement) {
			test.Errorf("the reset printed\n%s\nwant it to say %q", reset.standardOutput, statement)
		}
	}
	if fingerprint := servedFingerprint(test, address); fingerprint != oldFingerprint {
		test.Errorf("the running hub serves %s after the reset, want the old certificate %s", fingerprint, oldFingerprint)
	}
	hub.registerMachine(test, 1) // writes to elohim.db and audit.db
	hub.waitUntilSeen(test, resetAt)
	firstRun.stop(test)

	secondRun := startHubProcess(test, "ELOHIM_DATA_DIR="+dataDirectory, "ELOHIM_LISTEN="+address)
	waitUntilServing(test, secondRun, address)
	if fingerprint := servedFingerprint(test, address); fingerprint != newFingerprint {
		test.Errorf("after a restart the hub serves %s, want the certificate of the reset %s", fingerprint, newFingerprint)
	}
	hub.waitUntilSeen(test, resetAt)
	secondRun.stop(test)

	firstLog, secondLog := logLines(test, firstRun.standardOutput.String()), logLines(test, secondRun.standardOutput.String())
	// The connection that enrolled the agent isn't logged as one.
	if connectionCount := countLogged(firstLog, "connected to the agent"); connectionCount != 1 {
		test.Errorf("the hub connected to the agent %d times before its restart, want once; stdout:\n%s", connectionCount, firstRun.standardOutput)
	}
	firstPin, secondPin := loggedPin(test, firstLog), loggedPin(test, secondLog)
	state, stateError := agent.LoadState(agentStateDirectory)
	if stateError != nil {
		test.Fatal(stateError)
	}
	if firstPin != secondPin || state.HubPin != firstPin {
		test.Errorf("the hub's pin is %s and after the restart %s, the agent's %s; want one and the same", firstPin, secondPin, state.HubPin)
	}
	resets := auditRecordsOf(test, dataDirectory, "tls_certificate.reset")
	if len(resets) != 1 || resets[0].Details["fingerprint"] != newFingerprint || resets[0].Details["previousFingerprint"] != oldFingerprint {
		test.Errorf("audited resets %+v, want one, from %s to %s", resets, oldFingerprint, newFingerprint)
	}
	if registrations := auditRecordsOf(test, dataDirectory, "machine.registered"); len(registrations) != 2 {
		test.Errorf("%d machines registered in the audit log, want the one after the reset too", len(registrations))
	}
}

// loggedPin returns the pin for agents that a hub's start logged.
func loggedPin(test *testing.T, entries []map[string]any) string {
	test.Helper()
	for _, entry := range entries {
		if pin, isString := entry["pin"].(string); isString && entry["msg"] == "hub identity ready" {
			return pin
		}
	}
	test.Fatal("the hub logged no pin")
	return ""
}

// addNewerVersion gives a database a schema version that this hub doesn't know.
const addNewerVersion = "INSERT INTO goose_db_version (version_id, is_applied) VALUES (99999, 1)"

// forgetNewestVersion gives a database the schema version before its own.
const forgetNewestVersion = "DELETE FROM goose_db_version WHERE version_id = (SELECT MAX(version_id) FROM goose_db_version)"

// AC-9: each thing that is missing, open to others or of another version makes
// the reset fail with a message on standard error that says what to do. It
// prints nothing else, and changes nothing: it makes no file or folder, and the
// databases, with the certificate and the audit log, stay as they are.
func TestTLSResetRefusesWhatIsNotAStartedHubs(test *testing.T) {
	startedDirectory := startedDataDirectory(test)
	inDirectory := func(name string) func(string) string {
		return func(dataDirectory string) string { return filepath.Join(dataDirectory, name) }
	}
	mainDatabasePath, auditDatabasePath, masterKeyPath := inDirectory("elohim.db"), inDirectory("audit.db"), inDirectory("master.key")
	remove := func(path func(string) string) func(*testing.T, string) {
		return func(test *testing.T, dataDirectory string) {
			if removeError := os.Remove(path(dataDirectory)); removeError != nil {
				test.Fatal(removeError)
			}
		}
	}
	execute := func(path func(string) string, statement string) func(*testing.T, string) {
		return func(test *testing.T, dataDirectory string) { executeOn(test, path(dataDirectory), statement) }
	}
	changeMode := func(path func(string) string, mode fs.FileMode) func(*testing.T, string) {
		return func(test *testing.T, dataDirectory string) {
			if modeError := os.Chmod(path(dataDirectory), mode); modeError != nil {
				test.Fatal(modeError)
			}
		}
	}
	cases := []struct {
		name string
		// prepare changes the copy of a good data folder that the reset is given.
		prepare   func(test *testing.T, dataDirectory string)
		arguments []string
		// wantTexts are in the message: what is wrong, and what to do.
		wantTexts []string
	}{
		{"a mistyped folder", func(*testing.T, string) {}, []string{"--data-dir", filepath.Join(startedDirectory, "mistyped", "data")},
			[]string{"mistyped/data doesn't exist", "give the data folder of a hub that has started before"}},
		{"no data folder given", func(*testing.T, string) {}, []string{"--data-dir="}, []string{"ELOHIM_DATA_DIR (--data-dir) is required"}},
		{"a file for the folder", func(*testing.T, string) {}, []string{"--data-dir", masterKeyPath(startedDirectory)}, []string{"is not a directory"}},
		{"an empty folder", func(test *testing.T, dataDirectory string) {
			for _, path := range []func(string) string{mainDatabasePath, auditDatabasePath, masterKeyPath, inDirectory("metrics.db")} {
				remove(path)(test, dataDirectory)
			}
		}, nil, []string{"elohim.db doesn't exist", "check ELOHIM_DATA_DIR (--data-dir)"}},
		{"no main database", remove(mainDatabasePath), nil, []string{"elohim.db doesn't exist", "check ELOHIM_DATA_DIR (--data-dir)"}},
		{"no audit database", remove(auditDatabasePath), nil, []string{"audit.db doesn't exist", "check ELOHIM_DATA_DIR (--data-dir)"}},
		{"an empty main database", func(test *testing.T, dataDirectory string) {
			if writeError := os.WriteFile(mainDatabasePath(dataDirectory), nil, 0o600); writeError != nil {
				test.Fatal(writeError)
			}
		}, nil, []string{"elohim.db has schema version 0", "start this version of the hub once first"}},
		{"no master key", remove(masterKeyPath), nil, []string{"master.key doesn't exist", "restore the file from its off-host backup"}},
		{"no master key and no secrets", func(test *testing.T, dataDirectory string) {
			remove(masterKeyPath)(test, dataDirectory)
			executeOn(test, mainDatabasePath(dataDirectory), "DELETE FROM secrets")
		}, nil, []string{"master.key doesn't exist", "the hub creates it at its first start"}},
		{"a mistyped master key file", func(*testing.T, string) {}, []string{"--master-key-file", filepath.Join(startedDirectory, "mistyped.key")},
			[]string{"mistyped.key doesn't exist"}},
		{"a folder open to its group", changeMode(inDirectory("."), 0o750), nil, []string{"has mode 0750", "chmod 0700"}},
		{"a master key open to others", changeMode(masterKeyPath, 0o404), nil, []string{"has mode 0404", "chmod 0400"}},
		{"another hub's master key", func(test *testing.T, dataDirectory string) {
			remove(masterKeyPath)(test, dataDirectory)
			key := fmt.Sprintf("elohim-master-key-v1:%s\n", base64.StdEncoding.EncodeToString(make([]byte, 32)))
			if writeError := os.WriteFile(masterKeyPath(dataDirectory), []byte(key), 0o400); writeError != nil {
				test.Fatal(writeError)
			}
		}, nil, []string{"master key doesn't match", "use the key file that belongs to this database"}},
		{"an older main database", execute(mainDatabasePath, forgetNewestVersion), nil,
			[]string{"elohim.db has schema version", "older than this program's", "start this version of the hub once first"}},
		{"a newer main database", execute(mainDatabasePath, addNewerVersion), nil,
			[]string{"elohim.db has schema version 99999, newer than this program's", "use the elohim-hub of the version that the hub has now"}},
		{"an older audit database", execute(auditDatabasePath, forgetNewestVersion), nil,
			[]string{"audit.db has schema version", "older than this program's", "start this version of the hub once first"}},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			dataDirectory := copyDataDirectory(test, startedDirectory)
			testCase.prepare(test, dataDirectory)
			// The folder above too: nothing may appear beside the data folder.
			checkRefusal(test, dataDirectory, []string{filepath.Dir(dataDirectory), filepath.Dir(startedDirectory)},
				append([]string{"tls", "reset"}, testCase.arguments...), testCase.wantTexts)
		})
	}
}

// AC-9, AC-10: a newer audit.db, as a hub that went back a version has, is
// accepted: the reset replaces the certificate and audits that in it, and leaves
// its schema and version as they are.
func TestTLSResetAcceptsANewerAuditDatabase(test *testing.T) {
	dataDirectory := startedDataDirectory(test)
	auditPath := filepath.Join(dataDirectory, "audit.db")
	executeOn(test, auditPath, "ALTER TABLE audit_entries ADD COLUMN request_id TEXT; "+addNewerVersion)
	oldFingerprint, oldSchema := storedFingerprint(test, dataDirectory), schemaOf(test, auditPath)

	newFingerprint := mustReset(test, dataDirectory)

	if currentFingerprint := storedFingerprint(test, dataDirectory); currentFingerprint != newFingerprint || currentFingerprint == oldFingerprint {
		test.Errorf("the stored certificate is %s, want the printed %s in place of %s", currentFingerprint, newFingerprint, oldFingerprint)
	}
	resets := auditRecordsOf(test, dataDirectory, "tls_certificate.reset")
	if len(resets) != 1 || resets[0].Details["fingerprint"] != newFingerprint || resets[0].Details["previousFingerprint"] != oldFingerprint {
		test.Errorf("audited resets %+v, want one, from %s to %s", resets, oldFingerprint, newFingerprint)
	}
	if schema := schemaOf(test, auditPath); schema != oldSchema || !strings.HasPrefix(schema, "99999 ") {
		test.Errorf("audit.db has the version and schema\n%s\nwant them as before the reset:\n%s", schema, oldSchema)
	}
}

// schemaOf returns the schema version of the database at path and the SQL of
// its tables.
func schemaOf(test *testing.T, path string) string {
	test.Helper()
	pool, openError := database.Open(context.Background(), path)
	if openError != nil {
		test.Fatal(openError)
	}
	var schema string
	scanError := pool.QueryRowContext(context.Background(),
		"SELECT (SELECT MAX(version_id) FROM goose_db_version) || ' ' || group_concat(sql, char(10)) FROM sqlite_schema").Scan(&schema)
	if closeError := pool.Close(); scanError != nil || closeError != nil {
		test.Fatal(errors.Join(scanError, closeError))
	}
	return schema
}

// checkRefusal runs the command in arguments on dataDirectory, and fails the test
// unless it fails, says wantTexts on standard error and nothing
// on standard output, and leaves everything in directories as it was. It returns what is
// on standard error.
func checkRefusal(test *testing.T, dataDirectory string, directories, arguments, wantTexts []string) (message string) {
	test.Helper()
	before := make([]map[string]string, 0, len(directories))
	for _, directory := range directories {
		before = append(before, everythingIn(test, directory))
	}

	command := startProcess(test, arguments, "ELOHIM_DATA_DIR="+dataDirectory)
	if exitCode := command.wait(test); exitCode == 0 {
		test.Error("exit code 0, want non-zero")
	}

	if len(command.standardOutput.Bytes()) != 0 {
		test.Errorf("standard output %q, want nothing", command.standardOutput)
	}
	message = command.standardError.String()
	for _, want := range wantTexts {
		if !strings.Contains(message, want) {
			test.Errorf("standard error %q, want it to say %q", message, want)
		}
	}
	for directoryIndex, directory := range directories {
		if after := everythingIn(test, directory); !maps.Equal(after, before[directoryIndex]) {
			test.Errorf("%s holds\n%v\nwant what it held before the refusal:\n%v", directory, after, before[directoryIndex])
		}
	}
	return message
}

// AC-9: with a database that another program keeps locked, the reset gives up
// after a few seconds (the 20 of wait), says so and changes nothing.
func TestTLSResetGivesUpOnALockedDatabase(test *testing.T) {
	startedDirectory := startedDataDirectory(test)
	for _, databaseFile := range []string{"elohim.db", "audit.db"} {
		test.Run(databaseFile, func(test *testing.T) {
			test.Parallel()
			dataDirectory := copyDataDirectory(test, startedDirectory)
			pool, openError := database.Open(context.Background(), filepath.Join(dataDirectory, databaseFile))
			if openError != nil {
				test.Fatal(openError)
			}
			// The pool's one connection holds the lock until it's closed.
			pool.SetMaxOpenConns(1)
			test.Cleanup(func() {
				if closeError := pool.Close(); closeError != nil {
					test.Error(closeError)
				}
			})
			if _, lockError := pool.ExecContext(context.Background(), "BEGIN IMMEDIATE"); lockError != nil {
				test.Fatal(lockError)
			}

			checkRefusal(test, dataDirectory, []string{dataDirectory}, []string{"tls", "reset"}, []string{"databases locked", "try again", "stop the hub first"})
		})
	}
}

// AC-9: a word that isn't a command, or one too many, is an error on standard
// error. It starts no hub, which would go on running and lock this test's wait,
// and resets nothing.
func TestUnknownCommandsDoNothing(test *testing.T) {
	dataDirectory := startedDataDirectory(test)
	before := everythingIn(test, dataDirectory)
	for _, arguments := range [][]string{
		{""}, {"serve"}, {"help"}, {"reset"}, {"tls"}, {"tls", "rest"}, {"tls", "--data-dir", dataDirectory}, {"tls", "", "reset"}, {"TLS", "reset"},
		{"serve", "tls", "reset"}, {"tls", "reset", "now"}, {"tls", "reset", "--data-dir", dataDirectory, "now"}, {"tls", "reset", "--yes"},
		{"tls", "reset", "--listen", "127.0.0.1:0"},
		{"login"}, {"login", "192.0.2.7"}, {"allow", "192.0.2.7"}, {"login", "", "allow", "192.0.2.7"}, {"login", "allow"}, {"login", "allow", "nas"},
		{"login", "allow", "192.0.2.7", "now"}, {"login", "allow", "192.0.2.7", "192.0.2.8"},
		{"login", "reset"}, {"login", "maple", "reset-password"}, {"login", "", "reset-password", "maple"}, {"reset-second-factor", "maple"},
	} {
		test.Run(strings.Join(arguments, " "), func(test *testing.T) {
			process := startProcess(test, arguments, "ELOHIM_DATA_DIR="+dataDirectory, "ELOHIM_LISTEN=127.0.0.1:0")
			if exitCode := process.wait(test); exitCode == 0 {
				test.Error("exit code 0, want non-zero")
			}
			if len(process.standardOutput.Bytes()) != 0 || !strings.Contains(process.standardError.String(), "elohim-hub") {
				test.Errorf("standard output %q and standard error %q, want an error on standard error only", process.standardOutput, process.standardError)
			}
			if after := everythingIn(test, dataDirectory); !maps.Equal(after, before) {
				test.Errorf("the data folder holds\n%v\nwant what it held before:\n%v", after, before)
			}
		})
	}
}

// AC-9: without a command the hub starts as before, also with flags, which
// override its variables. A command after a flag is an error of that start.
func TestHubStartsWithFlagsAndNoCommand(test *testing.T) {
	dataDirectory := filepath.Join(test.TempDir(), "data")
	address := freeLoopbackAddress(test)
	refusedProcess := startProcess(test, []string{"--data-dir", dataDirectory, "tls", "reset"}, "ELOHIM_LISTEN="+address)
	if exitCode := refusedProcess.wait(test); exitCode == 0 || !strings.Contains(refusedProcess.standardOutput.String(), "a command comes before its flags") {
		test.Errorf("a command after a flag: exit code %d, want non-zero and what is wrong; stdout:\n%s", exitCode, refusedProcess.standardOutput)
	}
	if _, inspectError := os.Stat(dataDirectory); !errors.Is(inspectError, fs.ErrNotExist) {
		test.Errorf("a command after a flag started the hub (stat error: %v)", inspectError)
	}

	process := startProcess(test, []string{"--data-dir", dataDirectory, "--listen=" + address}, "ELOHIM_LISTEN=192.0.2.1:1")
	waitUntilServing(test, process, address)
	process.stop(test)
}

// AC-9: whatever is wrong with the stored certificate or its key doesn't stop
// the reset, and the hub then serves the new one.
func TestTLSResetReplacesACertificateThatCannotBeRead(test *testing.T) {
	startedDirectory := startedDataDirectory(test)
	for name, damage := range map[string]string{
		"a certificate that doesn't parse": "UPDATE tls_certificates SET certificate = x'3000'",
		"an algorithm the hub can't use":   "UPDATE tls_certificates SET algorithm = 'ml-dsa-87'",
		"no key":                           "DELETE FROM secrets WHERE name = 'signing-key:' || (SELECT key_id FROM tls_certificates)",
		"a key that can't be decrypted":    "UPDATE secrets SET ciphertext = x'00' WHERE name = 'signing-key:' || (SELECT key_id FROM tls_certificates)",
		"no certificate at all":            "DELETE FROM tls_certificates",
	} {
		test.Run(name, func(test *testing.T) {
			test.Parallel()
			dataDirectory := copyDataDirectory(test, startedDirectory)
			executeOn(test, filepath.Join(dataDirectory, "elohim.db"), damage)

			fingerprint := mustReset(test, dataDirectory)

			address := freeLoopbackAddress(test)
			process := startHubProcess(test, "ELOHIM_DATA_DIR="+dataDirectory, "ELOHIM_LISTEN="+address)
			waitUntilServing(test, process, address)
			if currentFingerprint := servedFingerprint(test, address); currentFingerprint != fingerprint {
				test.Errorf("the hub serves %s, want the certificate of the reset %s", currentFingerprint, fingerprint)
			}
			process.stop(test)
		})
	}
}

// failingWriter is a standard output that can't be written, as on a full disk.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("no space left on device") }

// AC-9: a reset whose output can't be written has still replaced the
// certificate, so it fails with the fingerprint on standard error.
func TestTLSResetThatCannotPrintSaysSo(test *testing.T) {
	dataDirectory := startedDataDirectory(test)
	var standardError bytes.Buffer

	exitCode := run(context.Background(), []string{"tls", "reset", "--data-dir", dataDirectory}, func(string) string { return "" }, failingWriter{}, &standardError)

	if want := storedFingerprint(test, dataDirectory); exitCode == 0 || !strings.Contains(standardError.String(), want) {
		test.Errorf("exit code %d and standard error %q, want non-zero and the fingerprint %s", exitCode, &standardError, want)
	}
}
