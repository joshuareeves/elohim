package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"elohim/internal/shared/agentprotocol"
)

// Tests for spec m1/install-bundles: run enrolling by itself, and what enroll
// does with a token the agent already has.

const otherPin = "sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"

// pinWarning is the start of the warning that a pin isn't the one the agent
// keeps.
const pinWarning = "the hub pin given isn't the one"

// enrolledWith returns an enrolled agent that used token, pinned to
// validPin.
func enrolledWith(test *testing.T, token Token) State {
	test.Helper()
	state := enrolledState(test, validPin)
	tokenHash := sha256.Sum256(token)
	state.UsedTokenHash = tokenHash[:]
	return state
}

// storedFile is the state file at one moment.
type storedFile struct {
	details os.FileInfo
	content []byte
}

func readStoredFile(test *testing.T, stateDirectory string) storedFile {
	test.Helper()
	path := filepath.Clean(filepath.Join(stateDirectory, stateFileName))
	file, openError := os.Open(path)
	if openError != nil {
		test.Fatal(openError)
	}
	defer func() { _ = file.Close() }() // only read from
	// Not os.Stat: on Windows that only keeps the path, and os.SameFile would
	// look up later which file is there.
	details, inspectError := file.Stat()
	if inspectError != nil {
		test.Fatal(inspectError)
	}
	content, readError := io.ReadAll(file)
	if readError != nil {
		test.Fatal(readError)
	}
	return storedFile{details: details, content: content}
}

// wantUntouched fails the test unless the state file is still the one read
// before: saving a state replaces the file, even with the same content.
func wantUntouched(test *testing.T, stateDirectory string, before storedFile) {
	test.Helper()
	after := readStoredFile(test, stateDirectory)
	if !os.SameFile(before.details, after.details) || !bytes.Equal(before.content, after.content) {
		test.Error("the state file was written, want it untouched")
	}
}

// wantNewPendingEnrollment fails the test unless the state folder holds a
// pending enrollment with enrollment's pin and token and a key other than
// earlier's.
func wantNewPendingEnrollment(test *testing.T, enrollment EnrollConfig, earlier State) {
	test.Helper()
	state, loadError := LoadState(enrollment.StateDirectory)
	if loadError != nil {
		test.Fatal(loadError)
	}
	if state.Enrolled() || state.HubPin != enrollment.HubPin || !bytes.Equal(state.Token, enrollment.Token) {
		test.Errorf("stored state %v with pin %s, want a pending enrollment with the given pin and token", state, state.HubPin)
	}
	if state.PrivateKey.Equal(earlier.PrivateKey) {
		test.Error("the enrollment kept the earlier key, want a new one")
	}
}

// runUntilListening runs the run command and stops it as soon as it
// listens. It returns whether it listened, its log, and Run's error.
func runUntilListening(test *testing.T, config RunConfig) (listened bool, logText string, runError error) {
	test.Helper()
	logOutput := &synchronizedBuffer{}
	runContext, stopRunning := context.WithTimeout(context.Background(), testTimeout)
	defer stopRunning()
	config.ListenAddress = "127.0.0.1:0"
	config.HostRoot = test.TempDir()
	runError = Run(runContext, config, nil, slog.New(slog.NewJSONHandler(logOutput, nil)), func() {
		listened = true
		stopRunning()
	})
	return listened, logOutput.String(), runError
}

// enrollmentTestCase is a state folder that run or enroll starts on, and what it
// must do with a given pin and token.
type enrollmentTestCase struct {
	name string
	// stored is the state before; nil for an empty folder.
	stored *State
	hubPin string
	token  Token
	// wantNewEnrollment is whether a new enrollment is stored, rather than the
	// state kept as it is, without a write.
	wantNewEnrollment bool
	// wantLog is part of the message that must be logged, at wantLevel.
	wantLog   string
	wantLevel string
}

// check fails the test unless the state folder and logText are as the case
// wants after run or enroll was given enrollment. before is the state file from
// before, if there was one.
func (testCase enrollmentTestCase) check(test *testing.T, enrollment EnrollConfig, before *storedFile, logText string) {
	test.Helper()
	switch {
	case !testCase.wantNewEnrollment:
		wantUntouched(test, enrollment.StateDirectory, *before)
	case testCase.stored == nil:
		wantNewPendingEnrollment(test, enrollment, State{})
		wantMode(test, enrollment.StateDirectory, 0o700)
		wantMode(test, filepath.Join(enrollment.StateDirectory, stateFileName), 0o600)
	default:
		wantNewPendingEnrollment(test, enrollment, *testCase.stored)
	}
	foundMessage := false
	for line := range strings.Lines(logText) {
		if strings.Contains(line, testCase.wantLog) && strings.Contains(line, fmt.Sprintf(`"level":"%s"`, testCase.wantLevel)) {
			foundMessage = true
		}
	}
	if !foundMessage {
		test.Errorf("no %s line saying %q in the log:\n%s", testCase.wantLevel, testCase.wantLog, logText)
	}
	if testCase.wantLog != pinWarning && strings.Contains(logText, pinWarning) {
		test.Errorf("a warning about the hub pin, which is the agent's or was replaced:\n%s", logText)
	}
	wantNoSecret(test, "the log", logText, enrollment.Token)
}

// store puts the case's state in a new state folder, and returns the folder
// and the state file, if there is one.
func (testCase enrollmentTestCase) store(test *testing.T) (string, *storedFile) {
	test.Helper()
	stateDirectory := unenrolledStateDirectory(test)
	if testCase.stored == nil {
		return stateDirectory, nil
	}
	if saveError := SaveState(stateDirectory, *testCase.stored); saveError != nil {
		test.Fatal(saveError)
	}
	before := readStoredFile(test, stateDirectory)
	return stateDirectory, &before
}

// AC-5: with a pin and a token in its variables, run enrolls or keeps the
// state it finds, as the spec's table says row by row; the rows of states it
// can't use are in TestRunNeverReplacesAStateItCannotUse, and the one of
// incomplete variables in config_test.go.
func TestRunEnrollsAsItsStateFolderCallsFor(test *testing.T) {
	token, _ := newToken(test)
	otherToken, _ := newToken(test)
	pendingAgent := State{HubPin: validPin, PrivateKey: newKey(test), Token: token}
	enrolledAgent := enrolledWith(test, token)
	agentWithoutHash := enrolledState(test, validPin)
	cases := []enrollmentTestCase{
		{name: "no state file", hubPin: validPin, token: token, wantNewEnrollment: true, wantLog: "no enrollment yet", wantLevel: "INFO"},
		{name: "pending, same pin and token", stored: &pendingAgent, hubPin: validPin, token: token, wantLog: "nothing to enroll", wantLevel: "INFO"},
		{name: "pending, another pin", stored: &pendingAgent, hubPin: otherPin, token: token, wantNewEnrollment: true, wantLog: "replacing the pending", wantLevel: "INFO"},
		{name: "pending, another token", stored: &pendingAgent, hubPin: validPin, token: otherToken, wantNewEnrollment: true, wantLog: "replacing the pending", wantLevel: "INFO"},
		{name: "enrolled, the used token", stored: &enrolledAgent, hubPin: validPin, token: token, wantLog: "nothing to enroll", wantLevel: "INFO"},
		{name: "enrolled, the used token, another pin", stored: &enrolledAgent, hubPin: otherPin, token: token, wantLog: pinWarning, wantLevel: "WARN"},
		{name: "enrolled, another token", stored: &enrolledAgent, hubPin: validPin, token: otherToken, wantNewEnrollment: true, wantLog: "enrolling again", wantLevel: "WARN"},
		{name: "enrolled, no recorded hash", stored: &agentWithoutHash, hubPin: validPin, token: token, wantLog: "keeping the agent's enrollment", wantLevel: "WARN"},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			stateDirectory, before := testCase.store(test)
			enrollment := EnrollConfig{StateDirectory: stateDirectory, HubPin: testCase.hubPin, Token: testCase.token}

			listened, logText, runError := runUntilListening(test, RunConfig{StateDirectory: stateDirectory, Enrollment: &enrollment})

			if runError != nil || !listened {
				test.Fatalf("Run: error %v, listened %t; want it to listen; log:\n%s", runError, listened, logText)
			}
			testCase.check(test, enrollment, before, logText)
		})
	}
}

// AC-5 (the table's row of invalid and unreadable states): run ends with the
// error it has without the variables too, and never overwrites the state:
// not one that's damaged, not a newer agent's, and not one it can't read.
func TestRunNeverReplacesAStateItCannotUse(test *testing.T) {
	token, _ := newToken(test)
	newerState := func(test *testing.T, stateDirectory string) {
		if saveError := SaveState(stateDirectory, enrolledWith(test, token)); saveError != nil {
			test.Fatal(saveError)
		}
		stored := readStoredState(test, stateDirectory)
		stored["version"] = stateFileVersion + 1
		writeStoredState(test, stateDirectory, stored)
	}
	damagedState := func(test *testing.T, stateDirectory string) {
		if writeError := os.WriteFile(filepath.Join(stateDirectory, stateFileName), []byte("{"), 0o600); writeError != nil {
			test.Fatal(writeError)
		}
	}
	// A folder can't be read as a file, not even by root, who may run the
	// tests.
	unreadableState := func(test *testing.T, stateDirectory string) {
		if createError := os.Mkdir(filepath.Join(stateDirectory, stateFileName), 0o700); createError != nil {
			test.Fatal(createError)
		}
	}
	cases := map[string]struct {
		store       func(test *testing.T, stateDirectory string)
		wantInvalid bool
	}{
		"damaged": {store: damagedState, wantInvalid: true}, "newer": {store: newerState, wantInvalid: true}, "unreadable": {store: unreadableState},
	}
	for name, testCase := range cases {
		test.Run(name, func(test *testing.T) {
			stateDirectory := test.TempDir()
			testCase.store(test, stateDirectory)
			path := filepath.Join(stateDirectory, stateFileName)
			before, inspectError := os.Stat(path)
			if inspectError != nil {
				test.Fatal(inspectError)
			}
			enrollment := EnrollConfig{StateDirectory: stateDirectory, HubPin: validPin, Token: token}

			listened, logText, runError := runUntilListening(test, RunConfig{StateDirectory: stateDirectory, Enrollment: &enrollment})

			_, loadError := LoadState(stateDirectory)
			if runError == nil || loadError == nil || runError.Error() != loadError.Error() || listened {
				test.Errorf("Run: error %v, listened %t; want LoadState's error (%v)", runError, listened, loadError)
			}
			if errors.Is(runError, ErrInvalidState) != testCase.wantInvalid {
				test.Errorf("Run's error %v, want ErrInvalidState: %t", runError, testCase.wantInvalid)
			}
			after, inspectError := os.Stat(path)
			if inspectError != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
				test.Errorf("the state was overwritten (stat error %v)", inspectError)
			}
			wantNoSecret(test, "the log and the error", logText+fmt.Sprint(runError), token)
		})
	}
}

// AC-5: from an empty folder to an enrolled agent, with nothing but the
// variables: run enrolls with the pinned hub, ignores the same token when it
// starts again, and enrolls again when it's given another one.
func TestRunEnrollsWithTheHubAndKeepsItsCertificate(test *testing.T) {
	hub := newTestHub(test)
	agentCA := newTestAgentCA(test)
	token, _ := newToken(test)
	otherToken, _ := newToken(test)
	stateDirectory := unenrolledStateDirectory(test)
	configWith := func(token Token) RunConfig {
		return RunConfig{
			StateDirectory: stateDirectory, ListenAddress: "127.0.0.1:0", HostRoot: test.TempDir(),
			Enrollment: &EnrollConfig{StateDirectory: stateDirectory, HubPin: hub.pin, Token: token},
		}
	}
	// enrollWithTheHub starts run and has the hub enroll it, as a pending
	// agent that presents token.
	enrollWithTheHub := func(test *testing.T, token Token) *x509.Certificate {
		test.Helper()
		logs := &synchronizedBuffer{}
		client := dialAgent(test, startRunWith(test, configWith(token), logs), hubTLSConfig(test, hub.presented(), nil))
		timeoutContext, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()
		response, beginError := client.BeginEnrollment(timeoutContext, &agentprotocol.BeginEnrollmentRequest{})
		if beginError != nil {
			test.Fatal(beginError)
		}
		if !bytes.Equal(response.GetToken(), token) {
			test.Fatal("the agent didn't present the token of its variables")
		}
		pending, loadError := LoadState(stateDirectory)
		if loadError != nil {
			test.Fatal(loadError)
		}
		certificate := signCertificate(test, "machine", pending.PrivateKey, agentCA.certificate, agentCA.privateKey, false)
		if _, completeError := client.CompleteEnrollment(timeoutContext, &agentprotocol.CompleteEnrollmentRequest{Certificate: certificate.Raw}); completeError != nil {
			test.Fatal(completeError)
		}
		wantNoSecret(test, "the agent's log", logs.String(), token)
		return certificate
	}

	var certificate *x509.Certificate
	// Each subtest is one start of the agent, which ends with it.
	test.Run("first start", func(test *testing.T) { certificate = enrollWithTheHub(test, token) })
	test.Run("start with the used token", func(test *testing.T) {
		var seenAgent atomic.Pointer[x509.Certificate]
		client := dialAgent(test, startRunWith(test, configWith(token), &synchronizedBuffer{}), hubTLSConfig(test, hub.presented(), &seenAgent))
		if callError := servedCall(client, true); callError != nil {
			test.Fatalf("the agent isn't enrolled any more: %v", callError)
		}
		if !seenAgent.Load().Equal(certificate) {
			test.Error("the agent doesn't present the certificate it got")
		}
	})
	test.Run("start with another token", func(test *testing.T) {
		if bytes.Equal(enrollWithTheHub(test, otherToken).RawSubjectPublicKeyInfo, certificate.RawSubjectPublicKeyInfo) {
			test.Error("the agent enrolled again with its old key")
		}
	})
}

// AC-6: notifyListening is never called when the address can't be listened
// on. That something can connect once it is called is tested with the
// service, in cmd/elohim-agent.
func TestRunDoesNotNotifyWithoutAListener(test *testing.T) {
	occupyingListener, listenError := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if listenError != nil {
		test.Fatal(listenError)
	}
	defer func() {
		if closeError := occupyingListener.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	stateDirectory := test.TempDir()
	if saveError := SaveState(stateDirectory, pendingState(test, validPin)); saveError != nil {
		test.Fatal(saveError)
	}
	config := RunConfig{StateDirectory: stateDirectory, ListenAddress: occupyingListener.Addr().String(), HostRoot: test.TempDir()}

	runError := Run(context.Background(), config, nil, discardLogger(), func() { test.Error("notified without a listener") })

	if runError == nil {
		test.Error("Run on an occupied address: no error")
	}
}

// AC-5 (settled: enroll with the token already used) and AC-8 of
// m1/agent-enrollment: enroll changes nothing when the agent already has
// this enrollment, says so and succeeds. Any other token replaces the old
// identity, and so does any token where the state can't tell which one it
// used.
func TestEnrollChangesNothingWithTheTokenTheAgentHas(test *testing.T) {
	token, _ := newToken(test)
	otherToken, _ := newToken(test)
	pendingAgent := State{HubPin: validPin, PrivateKey: newKey(test), Token: token}
	enrolledAgent := enrolledWith(test, token)
	agentWithoutHash := enrolledState(test, validPin)
	cases := []enrollmentTestCase{
		{name: "no state file", hubPin: validPin, token: token, wantNewEnrollment: true, wantLog: "enrollment stored", wantLevel: "INFO"},
		{name: "enrolled, the used token", stored: &enrolledAgent, hubPin: validPin, token: token, wantLog: "nothing to enroll", wantLevel: "INFO"},
		{name: "enrolled, the used token, another pin", stored: &enrolledAgent, hubPin: otherPin, token: token, wantLog: pinWarning, wantLevel: "WARN"},
		{name: "enrolled, another token", stored: &enrolledAgent, hubPin: validPin, token: otherToken, wantNewEnrollment: true, wantLog: "enrollment stored", wantLevel: "INFO"},
		{name: "enrolled, no recorded hash", stored: &agentWithoutHash, hubPin: validPin, token: token, wantNewEnrollment: true, wantLog: "enrollment stored", wantLevel: "INFO"},
		{name: "pending, same pin and token", stored: &pendingAgent, hubPin: validPin, token: token, wantLog: "nothing to enroll", wantLevel: "INFO"},
		{name: "pending, another pin", stored: &pendingAgent, hubPin: otherPin, token: token, wantNewEnrollment: true, wantLog: "enrollment stored", wantLevel: "INFO"},
		{name: "pending, another token", stored: &pendingAgent, hubPin: validPin, token: otherToken, wantNewEnrollment: true, wantLog: "enrollment stored", wantLevel: "INFO"},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			stateDirectory, before := testCase.store(test)
			enrollment := EnrollConfig{StateDirectory: stateDirectory, HubPin: testCase.hubPin, Token: testCase.token}
			logOutput := &synchronizedBuffer{}

			if enrollError := Enroll(enrollment, slog.New(slog.NewJSONHandler(logOutput, nil))); enrollError != nil {
				test.Fatal(enrollError)
			}

			testCase.check(test, enrollment, before, logOutput.String())
		})
	}
}

// AC-5 (settled: enroll repairs a state): unlike run, enroll replaces a
// state file that isn't valid, with a warning that names the problem.
func TestEnrollReplacesAnInvalidState(test *testing.T) {
	token, _ := newToken(test)
	stateDirectory := test.TempDir()
	if writeError := os.WriteFile(filepath.Join(stateDirectory, stateFileName), []byte("{"), 0o600); writeError != nil {
		test.Fatal(writeError)
	}
	enrollment := EnrollConfig{StateDirectory: stateDirectory, HubPin: validPin, Token: token}
	logOutput := &synchronizedBuffer{}

	if enrollError := Enroll(enrollment, slog.New(slog.NewJSONHandler(logOutput, nil))); enrollError != nil {
		test.Fatal(enrollError)
	}

	wantNewPendingEnrollment(test, enrollment, State{})
	if !strings.Contains(logOutput.String(), `"level":"WARN"`) || !strings.Contains(logOutput.String(), "not a JSON object") {
		test.Errorf("the log doesn't warn of what was wrong with the state: %s", logOutput.String())
	}
}
