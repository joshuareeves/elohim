package hub

import (
	"bytes"
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"elohim/internal/hub/backup"
	"elohim/internal/hub/database"
	"elohim/internal/shared/version"
)

// hubClient calls the hubs that these tests start, over HTTP/2. It doesn't
// check their certificates, which TestRunServesHTTPSUnderEachOfItsNames does.
var hubClient = &http.Client{Transport: newHubTransport(uncheckedTLSConfig)}

// uncheckedTLSConfig is for transports of newHubTransport only, which can't
// leave this machine.
var uncheckedTLSConfig = &tls.Config{
	InsecureSkipVerify: true, //nolint:gosec // G402: for clients that connect to loopback addresses only (refuseOtherMachines)
}

// newUncheckedTransport returns a transport like hubClient's, with connections
// of its own until the test ends.
func newUncheckedTransport(test *testing.T) *http.Transport {
	test.Helper()
	transport := newHubTransport(uncheckedTLSConfig)
	test.Cleanup(transport.CloseIdleConnections)
	return transport
}

// newHubTransport returns a transport with connections of its own to hubs on
// this machine, for a test about connections or certificates. It has no
// session cache, so every new connection gets the hub's certificate.
func newHubTransport(tlsConfig *tls.Config) *http.Transport {
	return &http.Transport{
		DialContext: (&net.Dialer{Control: refuseOtherMachines}).DialContext,
		// A copy: the transport adds HTTP/2 to its settings, which would reach
		// every other transport with the same ones.
		TLSClientConfig: tlsConfig.Clone(),
		// Off by default for a transport with TLS settings of its own.
		ForceAttemptHTTP2: true,
	}
}

// refuseOtherMachines is a net.Dialer's Control that lets it connect to
// loopback addresses only.
func refuseOtherMachines(_, address string, _ syscall.RawConn) error {
	destination, parseError := netip.ParseAddrPort(address)
	if parseError != nil {
		return parseError
	}
	if !destination.Addr().IsLoopback() {
		return fmt.Errorf("%s isn't a loopback address", address)
	}
	return nil
}

// lockedBuffer collects log output written from the hub's goroutines while
// the test reads it.
type lockedBuffer struct {
	mutex   sync.Mutex // guards written
	written bytes.Buffer
}

func (buffer *lockedBuffer) Write(data []byte) (int, error) {
	buffer.mutex.Lock()
	defer buffer.mutex.Unlock()
	return buffer.written.Write(data)
}

func (buffer *lockedBuffer) String() string {
	buffer.mutex.Lock()
	defer buffer.mutex.Unlock()
	return buffer.written.String()
}

// logEntries decodes JSON log lines, failing the test on any line that
// isn't JSON.
func logEntries(test *testing.T, logs string) []map[string]any {
	test.Helper()
	lines := strings.Split(strings.TrimSpace(logs), "\n")
	entries := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		var entry map[string]any
		if decodeError := json.Unmarshal([]byte(line), &entry); decodeError != nil {
			test.Fatalf("log line %q isn't JSON: %v", line, decodeError)
		}
		entries = append(entries, entry)
	}
	return entries
}

func findLogEntry(test *testing.T, logs, message string) (map[string]any, bool) {
	test.Helper()
	if strings.TrimSpace(logs) == "" {
		return nil, false
	}
	for _, entry := range logEntries(test, logs) {
		if entry["msg"] == message {
			return entry, true
		}
	}
	return nil, false
}

// testConfig is the configuration LoadConfig would give for dataDirectory
// and listenAddress, with the master key file in its default place.
func testConfig(dataDirectory, listenAddress string) Config {
	return Config{
		DataDirectory: dataDirectory, MasterKeyFile: filepath.Join(dataDirectory, "master.key"), ListenAddress: listenAddress, LogLevel: slog.LevelDebug,
	}
}

// testBackupFolder is what Run makes for a hub with testConfig, which has no backups.
func testBackupFolder(dataDirectory string) *backup.Folder {
	return newBackupFolder(testConfig(dataDirectory, ""))
}

type runningHub struct {
	address string
	logs    *lockedBuffer
	stop    func() error
}

// What the hub logs once it serves: at one address, or on every interface. In its
// container it is startedInContainerMessage.
const (
	startedMessage                 = "hub started"
	startedOnEveryInterfaceMessage = "hub started; the machine's IP addresses work in the URL too"
)

// startHub runs the hub in the background on listenAddress, waits until it's
// serving, and signs the test in. stop cancels it and returns Run's result.
func startHub(test *testing.T, dataDirectory, listenAddress string) runningHub {
	test.Helper()
	return startHubWithConfig(test, testConfig(dataDirectory, listenAddress))
}

// startHubWithConfig is startHub for a test that needs a setting of its own.
func startHubWithConfig(test *testing.T, config Config) runningHub {
	test.Helper()
	return startHubRunning(test, config.DataDirectory, func(ctx context.Context, logger *slog.Logger) error {
		return Run(ctx, config, logger)
	})
}

// startHubRunning is startHub for a test that runs the hub its own way,
// through runHub, which logs to logger and returns when ctx is cancelled.
func startHubRunning(test *testing.T, dataDirectory string, runHub func(ctx context.Context, logger *slog.Logger) error) runningHub {
	test.Helper()
	hub := startHubSignedOut(test, runHub)
	signIn(test, hub, dataDirectory)
	return hub
}

// startHubSignedOut is startHubRunning for a test of how users come in: the test
// has no session, and the hub gets no user.
func startHubSignedOut(test *testing.T, runHub func(ctx context.Context, logger *slog.Logger) error) runningHub {
	test.Helper()
	logs := &lockedBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	runContext, cancelRun := context.WithCancel(context.Background())
	finished := make(chan error, 1)
	go func() {
		finished <- runHub(runContext, logger)
	}()

	// Run's result is read from finished exactly once, by whichever comes
	// first: stop, or the startup loop seeing Run end early.
	var stopOnce sync.Once
	var runResult error
	receiveResult := func() { runResult = <-finished }
	stop := func() error {
		cancelRun()
		stopOnce.Do(receiveResult)
		return runResult
	}
	test.Cleanup(func() { _ = stop() }) // a test that cares about the result calls stop itself

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, message := range []string{startedMessage, startedOnEveryInterfaceMessage, startedInContainerMessage} {
			if started, found := findLogEntry(test, logs.String(), message); found {
				address, _ := started["address"].(string)
				return runningHub{address: address, logs: logs, stop: stop}
			}
		}
		select {
		case earlyResult := <-finished:
			stopOnce.Do(func() { runResult = earlyResult })
			test.Fatalf("hub exited before serving: %v\nlogs:\n%s", earlyResult, logs.String())
		case <-time.After(10 * time.Millisecond):
		}
	}
	test.Fatalf("hub didn't start within 10s; logs:\n%s", logs.String())
	return runningHub{}
}

// portOf returns the port in the address of a hub.
func portOf(test *testing.T, address string) string {
	test.Helper()
	_, port, splitError := net.SplitHostPort(address)
	if splitError != nil {
		test.Fatal(splitError)
	}
	return port
}

func get(test *testing.T, url string) (int, string) {
	test.Helper()
	request, requestError := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if requestError != nil {
		test.Fatal(requestError)
	}
	setSession(request)
	response, getError := hubClient.Do(request)
	if getError != nil {
		test.Fatal(getError)
	}
	body, readError := io.ReadAll(response.Body)
	if closeError := response.Body.Close(); readError != nil || closeError != nil {
		test.Fatal(errors.Join(readError, closeError))
	}
	return response.StatusCode, string(body)
}

// AC-2, AC-4, AC-5, AC-9, AC-13, AC-17: a hub started on a missing data
// directory creates it, migrates elohim.db before serving, logs its version
// and address, serves the API and the embedded UI, and on shutdown closes
// the database leaving no -wal file. m2/hub-tls AC-5: the same line has the
// address to open.
func TestRunServesTheAPIAndUIThenShutsDownCleanly(test *testing.T) {
	dataDirectory := filepath.Join(test.TempDir(), "not", "yet", "created")
	hub := startHub(test, dataDirectory, "127.0.0.1:0")

	started, _ := findLogEntry(test, hub.logs.String(), startedMessage)
	if started["version"] != version.String() || started["address"] != hub.address || started["level"] != "INFO" {
		test.Errorf("startup log %v, want version %q and the listen address", started, version.String())
	}
	if want := fmt.Sprintf("https://%s", hub.address); started["url"] != want {
		test.Errorf("startup log %v, want the url %s", started, want)
	}
	if !strings.HasPrefix(hub.address, "127.0.0.1:") {
		test.Errorf("listening on %q, want the configured 127.0.0.1", hub.address)
	}

	status, body := get(test, fmt.Sprintf("https://%s/api/v1/version", hub.address))
	if status != http.StatusOK || strings.TrimSpace(body) != `{"version":"dev"}` {
		test.Errorf("GET /api/v1/version = %d %s, want 200 {\"version\":\"dev\"}", status, body)
	}
	status, body = get(test, fmt.Sprintf("https://%s/hosts", hub.address))
	if status != http.StatusOK || !strings.Contains(body, `<div id="app">`) {
		test.Errorf("GET /hosts = %d %q, want the embedded index.html", status, body)
	}

	checkSchemaVersion(test, mainDatabasePath(dataDirectory))
	if permissions := directoryPermissions(test, dataDirectory); permissions != 0o700 {
		test.Errorf("created data directory has mode %04o, want 0700", permissions)
	}

	if stopError := hub.stop(); stopError != nil {
		test.Fatalf("Run returned %v after a clean shutdown, want nil", stopError)
	}
	if _, inspectError := os.Stat(fmt.Sprintf("%s-wal", mainDatabasePath(dataDirectory))); !errors.Is(inspectError, os.ErrNotExist) {
		test.Errorf("-wal file left behind after shutdown (stat error: %v)", inspectError)
	}
}

// m2/hub-image AC-1, AC-2: a hub has neither the demo, also when its variable is
// still set, nor the screens of the UI's fixture pages.
func TestRunServesNoDemoAndNoFixtureScreens(test *testing.T) {
	config, configError := LoadConfig(nil, environment(map[string]string{
		"ELOHIM_DATA_DIR": ownerOnlyDirectory(test), "ELOHIM_LISTEN": "127.0.0.1:0", "ELOHIM_DEMO": "1",
	}), io.Discard)
	if configError != nil {
		test.Fatal(configError)
	}
	hub := startHubWithConfig(test, config)
	// The test is signed in, or the hub would answer 401 for any path.
	if status, body := get(test, fmt.Sprintf("https://%s/api/v1/screens/hosts", hub.address)); status != http.StatusOK {
		test.Fatalf("GET /api/v1/screens/hosts answered %d %s, want 200", status, body)
	}
	for _, path := range []string{"demo", "screens/demo", "screens/fixture", "screens/panel-gallery", "screens/chart-cases"} {
		if status, body := get(test, fmt.Sprintf("https://%s/api/v1/%s", hub.address, path)); status != http.StatusNotFound {
			test.Errorf("GET /api/v1/%s answered %d %s, want 404", path, status, body)
		}
	}
}

// checkSchemaVersion asserts the embedded migrations were applied, through a
// connection of the test's own.
func checkSchemaVersion(test *testing.T, path string) {
	test.Helper()
	pool, openError := database.Open(context.Background(), path)
	if openError != nil {
		test.Fatal(openError)
	}
	var schemaVersion sql.NullInt64
	scanError := pool.QueryRowContext(context.Background(), "SELECT MAX(version_id) FROM goose_db_version").Scan(&schemaVersion)
	if closeError := pool.Close(); scanError != nil || closeError != nil {
		test.Fatalf("reading the schema version: %v", errors.Join(scanError, closeError))
	}
	if schemaVersion.Int64 < 1 {
		test.Errorf("schema version %v while serving, want the embedded migrations applied", schemaVersion)
	}
}

// AC-8: a schema newer than the hub knows stops it before serving.
func TestRunRefusesANewerSchema(test *testing.T) {
	testContext := context.Background()
	dataDirectory := ownerOnlyDirectory(test)
	pool, openError := database.Open(testContext, mainDatabasePath(dataDirectory))
	if openError != nil {
		test.Fatal(openError)
	}
	_, createError := pool.ExecContext(testContext, `
		CREATE TABLE goose_db_version (id INTEGER PRIMARY KEY AUTOINCREMENT, version_id INTEGER NOT NULL, is_applied INTEGER NOT NULL, tstamp TIMESTAMP DEFAULT (datetime('now')));
		INSERT INTO goose_db_version (version_id, is_applied) VALUES (0, 1), (1, 1), (99999, 1);`)
	if closeError := pool.Close(); closeError != nil {
		test.Fatal(closeError)
	}
	if createError != nil {
		test.Fatal(createError)
	}

	runError := Run(testContext, testConfig(dataDirectory, "127.0.0.1:0"), slog.New(slog.DiscardHandler))

	if runError == nil || !strings.Contains(runError.Error(), "99999") {
		test.Errorf("Run returned %v, want an error naming schema version 99999", runError)
	}
}

// AC-3: listening on a non-loopback address works. m2/accounts-and-sessions
// AC-17: nothing warns that it has no sign-in, since it has one.
// The port is random and the hub is stopped straight away. m2/hub-tls AC-5: the
// address to open is the machine's host name, and the message says that its IP
// addresses work too.
func TestRunOnANetworkAddress(test *testing.T) {
	hub := startHub(test, ownerOnlyDirectory(test), "0.0.0.0:0")
	url := loggedField(test, hub.logs.String(), startedOnEveryInterfaceMessage, "url")
	if stopError := hub.stop(); stopError != nil {
		test.Fatalf("Run returned %v, want nil", stopError)
	}
	if logs := hub.logs.String(); strings.Contains(logs, "authentication") || strings.Contains(logs, "anyone who can reach it") {
		test.Errorf("the hub still says that anyone can use it:\n%s", logs)
	}
	hostName, hostNameError := os.Hostname()
	if hostNameError != nil {
		test.Fatal(hostNameError)
	}
	if want := fmt.Sprintf("https://%s:%s", hostName, portOf(test, hub.address)); url != want {
		test.Errorf("logged the url %s, want %s", url, want)
	}
}

// AC-2: an existing data directory that group or others can access stops
// the hub with an error naming the setting and the mode it needs, and its
// mode is left alone.
func TestRunRefusesAnExistingDataDirectoryOthersCanAccess(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)
	// The world-readable directory an operator might have made beforehand,
	// set with Chmod because Mkdir's mode is filtered by the umask.
	//nolint:gosec // G302: the loose mode is the point of this test.
	if loosenPermissionsError := os.Chmod(dataDirectory, 0o755); loosenPermissionsError != nil {
		test.Fatal(loosenPermissionsError)
	}

	runError := Run(context.Background(), testConfig(dataDirectory, "127.0.0.1:0"), slog.New(slog.DiscardHandler))

	if runError == nil || !strings.Contains(runError.Error(), "ELOHIM_DATA_DIR") || !strings.Contains(runError.Error(), "0700") {
		test.Errorf("Run returned %v, want an error naming ELOHIM_DATA_DIR and mode 0700", runError)
	}
	if permissions := directoryPermissions(test, dataDirectory); permissions != 0o755 {
		test.Errorf("data directory mode changed to %04o, want 0755 left alone", permissions)
	}
	if _, inspectError := os.Stat(mainDatabasePath(dataDirectory)); !errors.Is(inspectError, os.ErrNotExist) {
		test.Errorf("elohim.db created in a refused data directory (stat error: %v)", inspectError)
	}
}

// AC-2: an existing owner-only data directory is used as it is.
func TestRunStartsInAnExistingOwnerOnlyDataDirectory(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)

	hub := startHub(test, dataDirectory, "127.0.0.1:0")
	if stopError := hub.stop(); stopError != nil {
		test.Fatalf("Run returned %v, want nil", stopError)
	}
}

// ownerOnlyDirectory creates an empty 0700 directory, as a data directory
// must be. test.TempDir itself is usually 0755, which the hub refuses.
func ownerOnlyDirectory(test *testing.T) string {
	test.Helper()
	directory := filepath.Join(test.TempDir(), "data")
	if createDirectoryError := os.Mkdir(directory, 0o700); createDirectoryError != nil {
		test.Fatal(createDirectoryError)
	}
	return directory
}

func directoryPermissions(test *testing.T, directory string) fs.FileMode {
	test.Helper()
	directoryInformation, inspectError := os.Stat(directory)
	if inspectError != nil {
		test.Fatal(inspectError)
	}
	return directoryInformation.Mode().Perm()
}

// AC-17: a shutdown signal during startup (here, before the database is
// opened) stops the hub cleanly: Run returns nil and logs the interruption.
func TestRunInterruptedDuringStartupStopsCleanly(test *testing.T) {
	var logs bytes.Buffer
	cancelledContext, cancel := context.WithCancel(context.Background())
	cancel()

	runError := Run(cancelledContext, testConfig(ownerOnlyDirectory(test), "127.0.0.1:0"), slog.New(slog.NewJSONHandler(&logs, nil)))

	if runError != nil {
		test.Errorf("Run returned %v, want nil for an interrupted startup", runError)
	}
	if _, logged := findLogEntry(test, logs.String(), "startup interrupted by a shutdown signal"); !logged {
		test.Errorf("no interruption logged; logs:\n%s", logs.String())
	}
}

// AC-17: a startup failure that isn't the cancellation itself is still an
// error when a signal arrives at the same time.
func TestRunReportsAGenuineStartupFailureDespiteASignal(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)
	//nolint:gosec // G302: the loose mode is what makes startup fail here.
	if loosenPermissionsError := os.Chmod(dataDirectory, 0o755); loosenPermissionsError != nil {
		test.Fatal(loosenPermissionsError)
	}
	cancelledContext, cancel := context.WithCancel(context.Background())
	cancel()

	runError := Run(cancelledContext, testConfig(dataDirectory, "127.0.0.1:0"), slog.New(slog.DiscardHandler))

	if runError == nil {
		test.Error("Run returned nil for a refused data directory, want the error even with a cancelled context")
	}
}

// AC-17: only an error caused by the cancellation counts as an interrupted
// startup; one wrapped by goose or net still does.
func TestUnlessInterrupted(test *testing.T) {
	cancelledContext, cancel := context.WithCancel(context.Background())
	cancel()
	genuineError := errors.New("database disk image is malformed")
	cases := []struct {
		name         string
		runContext   context.Context
		startupError error
		wantError    bool
	}{
		{"cancellation during startup", cancelledContext, fmt.Errorf("applying main migrations: failed to initialize: %w", context.Canceled), false},
		{"cancellation just before a commit", cancelledContext, fmt.Errorf("committing: %w", sql.ErrTxDone), false},
		{"genuine failure while a signal arrives", cancelledContext, genuineError, true},
		{"cancellation-like error without a signal", context.Background(), fmt.Errorf("lookup: %w", context.Canceled), true},
		{"genuine failure", context.Background(), genuineError, true},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			var logs bytes.Buffer
			returned := unlessInterrupted(testCase.runContext, slog.New(slog.NewJSONHandler(&logs, nil)), testCase.startupError)
			if (returned != nil) != testCase.wantError {
				test.Errorf("returned %v, want an error: %v", returned, testCase.wantError)
			}
			_, logged := findLogEntry(test, logs.String(), "startup interrupted by a shutdown signal")
			if logged == testCase.wantError {
				test.Errorf("interruption logged: %v, want %v", logged, !testCase.wantError)
			}
		})
	}
}

// AC-6: snapshots go to <data dir>/snapshots/, and the database is
// <data dir>/elohim.db.
func TestMainDatabaseAndSnapshotPaths(test *testing.T) {
	if path := snapshotDirectory("/srv/elohim"); path != "/srv/elohim/snapshots" {
		test.Errorf("snapshot directory %q, want /srv/elohim/snapshots", path)
	}
	if path := mainDatabasePath("/srv/elohim"); path != "/srv/elohim/elohim.db" {
		test.Errorf("main database %q, want /srv/elohim/elohim.db", path)
	}
}

// overBothProtocols runs check over HTTP/1.1 and over HTTP/2, each with a
// client of its own. check has to compare the protocol used with
// protocolMajor: a client whose settings are wrong falls back silently.
func overBothProtocols(test *testing.T, check func(test *testing.T, client *http.Client, protocolMajor int)) {
	test.Helper()
	for protocolMajor := 1; protocolMajor <= 2; protocolMajor++ {
		test.Run(fmt.Sprintf("HTTP/%d", protocolMajor), func(test *testing.T) {
			transport := newUncheckedTransport(test)
			transport.ForceAttemptHTTP2 = protocolMajor == 2
			check(test, &http.Client{Transport: transport}, protocolMajor)
		})
	}
}

// AC-17, m2/hub-tls AC-8: on shutdown, an in-flight request is allowed to
// finish.
func TestServeUntilDoneLetsInFlightRequestsFinish(test *testing.T) {
	overBothProtocols(test, func(test *testing.T, client *http.Client, protocolMajor int) {
		requestArrived := make(chan struct{})
		releaseRequest := make(chan struct{})
		handler := func(writer http.ResponseWriter, _ *http.Request) {
			close(requestArrived)
			<-releaseRequest
			_, _ = io.WriteString(writer, "finished") // the test reads the result
		}
		address, served := serveInBackground(test, handler, 5*time.Second)

		answer := getInBackground(client, fmt.Sprintf("https://%s/", address))
		waitFor(test, requestArrived, "the request to arrive")
		served.cancel()
		waitUntilRefusingConnections(test, address)
		// Shutdown has begun, and the request is still in flight.
		close(releaseRequest)

		if finishedAnswer := waitFor(test, answer, "the in-flight response"); finishedAnswer != (backgroundAnswer{body: "finished", protocolMajor: protocolMajor}) {
			test.Errorf("in-flight request got %+v, want it to finish over HTTP/%d", finishedAnswer, protocolMajor)
		}
		if serveError := waitFor(test, served.result, "serveUntilDone to return"); serveError != nil {
			test.Errorf("serveUntilDone returned %v, want nil", serveError)
		}
	})
}

// AC-17, m2/hub-tls AC-8: a request still running when the drain time is up is
// cut off, and shutdown still completes without error.
func TestServeUntilDoneStopsWaitingAfterTheDrainTimeout(test *testing.T) {
	overBothProtocols(test, func(test *testing.T, client *http.Client, protocolMajor int) {
		// Gets the request's protocol: there will be no response to tell it.
		requestArrived := make(chan int, 1)
		neverReleased := make(chan struct{})
		defer close(neverReleased)
		handler := func(_ http.ResponseWriter, request *http.Request) {
			requestArrived <- request.ProtoMajor
			<-neverReleased
		}
		address, served := serveInBackground(test, handler, 100*time.Millisecond)
		answer := getInBackground(client, fmt.Sprintf("https://%s/", address))
		if requestProtocolMajor := waitFor(test, requestArrived, "the request to arrive"); requestProtocolMajor != protocolMajor {
			test.Errorf("the request came over HTTP/%d, want HTTP/%d", requestProtocolMajor, protocolMajor)
		}

		served.cancel()

		if serveError := waitFor(test, served.result, "shutdown past the drain timeout"); serveError != nil {
			test.Errorf("serveUntilDone returned %v, want nil", serveError)
		}
		if cutOffAnswer := waitFor(test, answer, "the cut-off request to end"); cutOffAnswer != (backgroundAnswer{}) {
			test.Errorf("the cut-off request got %+v, want no response", cutOffAnswer)
		}
	})
}

// waitFor receives one value from channel, failing the test if it takes
// more than 5 seconds.
func waitFor[Value any](test *testing.T, channel <-chan Value, what string) Value {
	test.Helper()
	select {
	case value := <-channel:
		return value
	case <-time.After(5 * time.Second):
		test.Fatalf("timed out waiting for %s", what)
		var zero Value
		return zero
	}
}

// waitUntil waits until isMet returns true.
func waitUntil(test *testing.T, condition string, isMet func() bool) {
	test.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if isMet() {
			return
		}
	}
	test.Fatalf("not met: %s", condition)
}

type backgroundServe struct {
	cancel context.CancelFunc
	result chan error
}

// serveInBackground serves handler with serveUntilDone, and httptest's own
// certificate, and returns the address.
func serveInBackground(test *testing.T, handler http.HandlerFunc, drain time.Duration) (string, backgroundServe) {
	test.Helper()
	certificateSource := httptest.NewTLSServer(handler)
	certificateSource.Close()
	server := &http.Server{
		Handler: handler, ReadHeaderTimeout: time.Second, ErrorLog: slog.NewLogLogger(slog.DiscardHandler, slog.LevelWarn),
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, Certificates: certificateSource.TLS.Certificates},
	}
	var listenConfig net.ListenConfig
	listener, listenError := listenConfig.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if listenError != nil {
		test.Fatal(listenError)
	}
	serveContext, cancel := context.WithCancel(context.Background())
	test.Cleanup(cancel)
	result := make(chan error, 1)
	go func() {
		result <- serveUntilDone(serveContext, server, listener, drain, slog.New(slog.DiscardHandler))
	}()
	return listener.Addr().String(), backgroundServe{cancel: cancel, result: result}
}

// waitUntilRefusingConnections waits for the server at address to close its
// listener, the first step of a graceful shutdown.
func waitUntilRefusingConnections(test *testing.T, address string) {
	test.Helper()
	var dialer net.Dialer
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		connection, dialError := dialer.DialContext(context.Background(), "tcp", address)
		if dialError != nil {
			return
		}
		if closeError := connection.Close(); closeError != nil {
			test.Fatal(closeError)
		}
		time.Sleep(10 * time.Millisecond)
	}
	test.Fatal("the server still accepts connections 5s after shutdown began")
}

// backgroundAnswer is what a request sent off the test goroutine got, and over
// which protocol: the zero value if it failed.
type backgroundAnswer struct {
	body          string
	protocolMajor int
}

// getInBackground sends a GET off the test goroutine, where test.Fatal isn't
// allowed, and delivers the answer.
func getInBackground(client *http.Client, url string) <-chan backgroundAnswer {
	answer := make(chan backgroundAnswer, 1)
	go func() {
		answer <- getAnswer(client, url)
	}()
	return answer
}

func getAnswer(client *http.Client, url string) backgroundAnswer {
	request, requestError := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if requestError != nil {
		return backgroundAnswer{}
	}
	response, getError := client.Do(request)
	if getError != nil {
		return backgroundAnswer{}
	}
	body, readError := io.ReadAll(response.Body)
	if closeError := response.Body.Close(); readError != nil || closeError != nil {
		return backgroundAnswer{}
	}
	return backgroundAnswer{body: string(body), protocolMajor: response.ProtoMajor}
}
