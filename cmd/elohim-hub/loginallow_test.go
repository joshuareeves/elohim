package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/accounts"
	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
)

// Tests for spec m2/accounts-and-sessions; AC numbers refer to it. Each but the
// last runs the command "login allow" as a process of its own.

const adminPassword = "correct horse battery"

// addAdmin sets a stopped hub up with the user admin.
func addAdmin(test *testing.T, dataDirectory string) {
	test.Helper()
	mainDatabase, openError := database.Open(context.Background(), filepath.Join(dataDirectory, "elohim.db"))
	if openError != nil {
		test.Fatal(openError)
	}
	auditDatabase, openAuditError := database.Open(context.Background(), filepath.Join(dataDirectory, "audit.db"))
	if openAuditError != nil {
		test.Fatal(errors.Join(openAuditError, mainDatabase.Close()))
	}
	store := accounts.NewStore(mainDatabase, nil, audit.New(auditDatabase), time.Now, slog.New(slog.DiscardHandler), func([]string) {})
	setupToken, issueError := store.IssueSetupToken(context.Background())
	_, setupError := store.CompleteSetup(context.Background(), accounts.Setup{Token: setupToken, Username: "admin", Password: adminPassword}, "")
	if addError := errors.Join(issueError, setupError, mainDatabase.Close(), auditDatabase.Close()); addError != nil {
		test.Fatal(addError)
	}
}

// signInFrom signs in as admin with the hub at address, from a loopback address,
// and returns the answer.
func signInFrom(test *testing.T, sourceAddress, address, password string) (status int, body string) {
	test.Helper()
	transport := hubClient.Transport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Control: refuseOtherMachines, LocalAddr: &net.TCPAddr{IP: net.ParseIP(sourceAddress)}}).DialContext
	defer transport.CloseIdleConnections()
	request, requestError := http.NewRequestWithContext(context.Background(), http.MethodPost, fmt.Sprintf("https://%s/api/v1/session", address),
		strings.NewReader(fmt.Sprintf(`{"username": "admin", "password": %q}`, password)))
	if requestError != nil {
		test.Fatal(requestError)
	}
	request.Header.Set("Content-Type", "application/json")
	response, sendError := (&http.Client{Transport: transport}).Do(request)
	if sendError != nil {
		test.Fatal(sendError)
	}
	content, readError := io.ReadAll(response.Body)
	if closeError := response.Body.Close(); readError != nil || closeError != nil {
		test.Fatal(errors.Join(readError, closeError))
	}
	return response.StatusCode, string(content)
}

// AC-9: beside a running hub the command lets the address that the hub named sign in
// during a wait, once. Another address goes on waiting. The command and the sign-in
// are in the audit log. It needs no master key.
func TestLoginAllowBesideARunningHub(test *testing.T) {
	dataDirectory := startedDataDirectory(test)
	addAdmin(test, dataDirectory)
	address := freeLoopbackAddress(test)
	process := startHubProcess(test, "ELOHIM_DATA_DIR="+dataDirectory, "ELOHIM_LISTEN="+address)
	waitUntilServing(test, process, address)
	const allowedAddress, otherAddress = "127.0.0.1", "127.0.0.2"
	checkSignIn := func(situation, sourceAddress, password string, wantStatus int) (body string) {
		test.Helper()
		status, body := signInFrom(test, sourceAddress, address, password)
		if status != wantStatus {
			test.Errorf("%s: signing in from %s answers %d %s, want %d", situation, sourceAddress, status, body, wantStatus)
		}
		return body
	}
	for range 5 {
		checkSignIn("a wrong password", otherAddress, "wrong", http.StatusBadRequest)
	}
	if body := checkSignIn("before the command", allowedAddress, adminPassword, http.StatusTooManyRequests); !strings.Contains(body, fmt.Sprintf(`"address":%q`, allowedAddress)) {
		test.Errorf("the wait's answer is %s, want the address %s in it", body, allowedAddress)
	}
	masterKeyFile := filepath.Join(dataDirectory, "master.key")
	if renameError := os.Rename(masterKeyFile, masterKeyFile+".moved"); renameError != nil {
		test.Fatal(renameError)
	}

	command := startProcess(test, []string{"login", "allow", allowedAddress, "--data-dir", dataDirectory})
	if exitCode := command.wait(test); exitCode != 0 {
		test.Fatalf("the command ended with exit code %d, want 0; stderr:\n%s", exitCode, command.standardError)
	}

	printedText := strings.Join(strings.Fields(command.standardOutput.String()), " ")
	for _, statement := range []string{
		"Sign-ins from 127.0.0.1 don't have to wait for the next 2 minutes. That ends early with the first one that succeeds, or after 5 that fail.",
		"The username, the password and, for a user with a second factor, a code are still needed.",
	} {
		if !strings.Contains(printedText, statement) {
			test.Errorf("the command printed\n%s\nwant it to say %q", command.standardOutput, statement)
		}
	}
	checkSignIn("after the command", otherAddress, adminPassword, http.StatusTooManyRequests)
	checkSignIn("after the command, a wrong password", allowedAddress, "wrong", http.StatusBadRequest)
	checkSignIn("after the command", allowedAddress, adminPassword, http.StatusCreated)
	checkSignIn("after the sign-in", allowedAddress, adminPassword, http.StatusTooManyRequests)
	process.stop(test)

	allowances := auditRecordsOf(test, dataDirectory, "address.allowed")
	if len(allowances) != 1 || allowances[0].ActorType != audit.ActorSystem || allowances[0].TargetID != allowedAddress {
		test.Errorf("audited allowances %+v, want one by the system for %s", allowances, allowedAddress)
	}
	signIns := auditRecordsOf(test, dataDirectory, "sign_in.completed")
	if len(signIns) != 1 || signIns[0].SourceIP != allowedAddress || signIns[0].Details["waitSkipped"] != true {
		test.Errorf("audited sign-ins %+v, want one from %s that skipped a wait", signIns, allowedAddress)
	}
}

// AC-9: something that isn't an IP address, and data that isn't that of a hub of
// this version, make the command fail with a message that says what to do, and it
// changes nothing.
func TestLoginAllowRefusals(test *testing.T) {
	startedDirectory := startedDataDirectory(test)
	remove := func(name string) func(*testing.T, string) {
		return func(test *testing.T, dataDirectory string) {
			if removeError := os.Remove(filepath.Join(dataDirectory, name)); removeError != nil {
				test.Fatal(removeError)
			}
		}
	}
	execute := func(name, statement string) func(*testing.T, string) {
		return func(test *testing.T, dataDirectory string) {
			executeOn(test, filepath.Join(dataDirectory, name), statement)
		}
	}
	const allowedAddress = "192.0.2.7"
	for _, testCase := range []struct {
		name string
		// prepare changes the copy of a good data folder that the command is given.
		prepare   func(test *testing.T, dataDirectory string)
		arguments []string
		wantTexts []string
	}{
		{"a host name", func(*testing.T, string) {}, []string{"nas"}, []string{`"nas" isn't an IP address`}},
		{"a network", func(*testing.T, string) {}, []string{"192.0.2.0/24"}, []string{`"192.0.2.0/24" isn't an IP address`}},
		{"no address", func(*testing.T, string) {}, nil, []string{"no address given"}},
		{"a mistyped folder", func(*testing.T, string) {}, []string{allowedAddress, "--data-dir", filepath.Join(startedDirectory, "mistyped", "data")},
			[]string{"mistyped/data doesn't exist", "give the data folder of a hub that has started before"}},
		{"no main database", remove("elohim.db"), []string{allowedAddress}, []string{"elohim.db doesn't exist"}},
		{"no audit database", remove("audit.db"), []string{allowedAddress}, []string{"audit.db doesn't exist"}},
		{"an older main database", execute("elohim.db", forgetNewestVersion), []string{allowedAddress},
			[]string{"elohim.db has schema version", "older than this program's", "start this version of the hub once first"}},
		{"a newer main database", execute("elohim.db", addNewerVersion), []string{allowedAddress},
			[]string{"elohim.db has schema version 99999, newer than this program's", "use the elohim-hub of the version that the hub has now"}},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			dataDirectory := copyDataDirectory(test, startedDirectory)
			testCase.prepare(test, dataDirectory)
			checkRefusal(test, dataDirectory, []string{filepath.Dir(dataDirectory), filepath.Dir(startedDirectory)},
				append([]string{"login", "allow"}, testCase.arguments...), testCase.wantTexts)
		})
	}
}

// AC-9: a command whose output can't be written has still allowed the address, and
// says so on standard error.
func TestLoginAllowThatCannotPrintSaysSo(test *testing.T) {
	dataDirectory := startedDataDirectory(test)
	var standardError bytes.Buffer

	exitCode := run(context.Background(), []string{"login", "allow", "192.0.2.7", "--data-dir", dataDirectory}, func(string) string { return "" }, failingWriter{}, &standardError)

	if exitCode == 0 || !strings.Contains(standardError.String(), "sign-ins from 192.0.2.7 are allowed, but printing that failed") {
		test.Errorf("exit code %d and standard error %q, want non-zero and that the address is allowed", exitCode, &standardError)
	}
	if allowances := auditRecordsOf(test, dataDirectory, "address.allowed"); len(allowances) != 1 {
		test.Errorf("audited allowances %+v, want one", allowances)
	}
}
