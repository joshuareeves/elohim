package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"elohim/internal/agent"
	"elohim/internal/agent/modules"
	"elohim/sdk"
)

// Tests for spec m1/agent-enrollment; AC numbers refer to it.

// enrollmentCredentials is what the API returns for a registered machine.
type enrollmentCredentials struct {
	MachineID string `json:"machineId"`
	Pin       string `json:"pin"`
	Token     string `json:"token"`
	// Bundle is the install bundle, or "" if BundleProblem says why there is
	// none.
	Bundle        string          `json:"bundle"`
	BundleProblem json.RawMessage `json:"bundleProblem"`
}

// registerMachine registers a machine on a loopback port through the API.
func registerMachine(test *testing.T, hubAddress string, port int) enrollmentCredentials {
	test.Helper()
	body := fmt.Sprintf(`{"address": "127.0.0.1", "port": %d, "displayName": "Agent on %d", "platform": "docker"}`, port, port)
	return requestCredentials(test, fmt.Sprintf("https://%s/api/v1/machines", hubAddress), body, http.StatusCreated)
}

// requestCredentials posts body to url, an endpoint that answers with a new
// token.
func requestCredentials(test *testing.T, url, body string, wantStatus int) enrollmentCredentials {
	test.Helper()
	request, requestError := http.NewRequestWithContext(context.Background(), http.MethodPost, url, strings.NewReader(body))
	if requestError != nil {
		test.Fatal(requestError)
	}
	request.Header.Set("Content-Type", "application/json")
	setSession(request)
	response, postError := hubClient.Do(request)
	if postError != nil {
		test.Fatal(postError)
	}
	var issued enrollmentCredentials
	decodeError := json.NewDecoder(response.Body).Decode(&issued)
	if closeError := response.Body.Close(); decodeError != nil || closeError != nil || response.StatusCode != wantStatus {
		test.Fatalf("requesting a token: status %d, %v", response.StatusCode, errors.Join(decodeError, closeError))
	}
	return issued
}

// startAgent enrolls a real agent with the credentials, as the enroll
// command does, and serves it on listener until the test ends. It returns
// the agent's state folder.
func startAgent(test *testing.T, listener net.Listener, issued enrollmentCredentials) string {
	test.Helper()
	return startAgentWithMetrics(test, listener, issued, agent.NewMetricBuffer(time.Now, slog.New(slog.DiscardHandler)))
}

// startAgentWithMetrics is startAgent for a test that fills the agent's
// metric buffer itself.
func startAgentWithMetrics(test *testing.T, listener net.Listener, issued enrollmentCredentials, metrics *agent.MetricBuffer) string {
	test.Helper()
	updater := agent.NewUpdater(agent.PackagingNative, nil, nil, slog.New(slog.DiscardHandler))
	return startAgentWith(test, listener, issued, metrics, updater, newModuleHost(test, nil))
}

// newModuleHost returns an agent's module host with the modules that constructors
// make, by ID, which is closed when the test ends.
func newModuleHost(test *testing.T, constructors map[string]sdk.Constructor) *modules.Host {
	test.Helper()
	moduleHost := modules.New(context.Background(), constructors, time.Now, slog.New(slog.DiscardHandler))
	test.Cleanup(moduleHost.Close)
	return moduleHost
}

// startAgentWith is startAgentWithMetrics with the agent's updater and module
// host chosen by the test too.
func startAgentWith(
	test *testing.T, listener net.Listener, issued enrollmentCredentials, metrics *agent.MetricBuffer, updater *agent.Updater,
	moduleHost *modules.Host,
) string {
	test.Helper()
	stateDirectory := enrollAgent(test, issued)
	serveAgent(test, listener, stateDirectory, metrics, updater, moduleHost)
	return stateDirectory
}

// enrollAgent runs the enroll command with the credentials, and returns the agent's
// state folder.
func enrollAgent(test *testing.T, issued enrollmentCredentials) string {
	test.Helper()
	stateDirectory := test.TempDir()
	token, parseError := agent.ParseToken(issued.Token)
	if parseError != nil {
		test.Fatal(parseError)
	}
	if enrollError := agent.Enroll(agent.EnrollConfig{StateDirectory: stateDirectory, HubPin: issued.Pin, Token: token}, slog.New(slog.DiscardHandler)); enrollError != nil {
		test.Fatal(enrollError)
	}
	return stateDirectory
}

// serveAgent serves the agent with this state folder on listener until stop is called,
// which also closes the listener, or the test ends.
func serveAgent(
	test *testing.T, listener net.Listener, stateDirectory string, metrics *agent.MetricBuffer, updater *agent.Updater, moduleHost *modules.Host,
) (stop func()) {
	test.Helper()
	state, loadError := agent.LoadState(stateDirectory)
	if loadError != nil {
		test.Fatal(loadError)
	}
	discardLogger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	server, serverError := agent.NewServer(state, stateDirectory, agent.MachineDetails{Hostname: "test-machine", CPUCoreCount: 4},
		agent.NewRateLimiter(time.Now), metrics, updater, moduleHost, func() {}, time.Now, discardLogger)
	if serverError != nil {
		test.Fatal(serverError)
	}
	serveContext, stopServing := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- server.Serve(serveContext, listener) }()
	stop = sync.OnceFunc(func() {
		stopServing()
		if serveError := <-served; serveError != nil {
			test.Errorf("the agent's Serve: %v", serveError)
		}
	})
	test.Cleanup(stop)
	return stop
}

// waitUntilEnrolled waits until the agent's state folder holds a
// certificate.
func waitUntilEnrolled(test *testing.T, stateDirectory string, hubLogs *lockedBuffer) {
	test.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		state, loadError := agent.LoadState(stateDirectory)
		if loadError != nil {
			test.Fatal(loadError)
		}
		if state.Enrolled() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	test.Fatalf("the agent wasn't enrolled; hub logs:\n%s", hubLogs.String())
}

func listenLoopback(test *testing.T) (net.Listener, int) {
	test.Helper()
	listener, listenError := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if listenError != nil {
		test.Fatal(listenError)
	}
	return listener, listener.Addr().(*net.TCPAddr).Port
}

// AC-12, AC-21: the running hub dials a machine as soon as it is
// registered and enrolls its agent, and after a restart it dials the
// machines registered before. Each certificate it issues is audited.
// AC-15, AC-17: with the real ticker, the enrolled machine is listed as up
// once its agent has answered the first heartbeat, with its last seen and
// the agent's report.
func TestRunDialsAndEnrollsRegisteredMachines(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)
	hub := startHub(test, dataDirectory, "127.0.0.1:0")

	// Registered while the hub runs: the registry wakes the dialer.
	firstListener, firstPort := listenLoopback(test)
	first := registerMachine(test, hub.address, firstPort)
	waitUntilEnrolled(test, startAgent(test, firstListener, first), hub.logs)
	// Registered, but its agent isn't running before the hub stops.
	secondListener, secondPort := listenLoopback(test)
	second := registerMachine(test, hub.address, secondPort)

	// The machine is up once the hub has connected again, seen the agent
	// present its certificate and had a heartbeat answered, which follows at
	// once.
	status, body := 0, ""
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		status, body = get(test, "https://"+hub.address+"/api/v1/machines")
		if strings.Count(body, `"state":"up"`) == 1 {
			break
		}
	}
	if status != http.StatusOK || strings.Count(body, `"state":"up"`) != 1 || strings.Count(body, `"state":"awaitingEnrollment"`) != 1 {
		test.Errorf("list is %d %s, want the enrolled machine up and the other awaiting enrollment", status, body)
	}
	if strings.Count(body, `"lastSeenAt":`) != 1 || strings.Count(body, `"hostname":"test-machine"`) != 1 || strings.Count(body, `"cpuCoreCount":4`) != 1 {
		test.Errorf("list is %s, want the enrolled machine's last seen and its agent's report", body)
	}
	if stopError := hub.stop(); stopError != nil {
		test.Fatalf("Run returned %v, want nil", stopError)
	}
	if strings.Contains(hub.logs.String(), first.Token) || strings.Contains(hub.logs.String(), second.Token) {
		test.Error("the hub's log holds a token")
	}

	// After a restart nothing wakes the dialer for the second machine: it
	// is dialed because it is registered.
	restarted := startHub(test, dataDirectory, "127.0.0.1:0")
	waitUntilEnrolled(test, startAgent(test, secondListener, second), restarted.logs)
	if stopError := restarted.stop(); stopError != nil {
		test.Fatalf("the restarted hub's Run returned %v, want nil", stopError)
	}
	actions := auditActions(test, dataDirectory)
	issuedCount := 0
	for _, action := range actions {
		if action == "agent_certificate.issued" {
			issuedCount++
		}
	}
	if issuedCount != 2 || slices.Contains(actions, "machine.enrollment_failed") {
		test.Errorf("audit actions %v, want two agent_certificate.issued and no failed enrollment", actions)
	}
}
