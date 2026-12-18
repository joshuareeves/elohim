package hub

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"elohim/internal/hub/database"
	"elohim/internal/shared/version"
)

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

type runningHub struct {
	address string
	logs    *lockedBuffer
	stop    func() error
}

// startHub runs the hub in the background on listenAddress and waits until
// it's serving. stop cancels it and returns Run's result.
func startHub(test *testing.T, dataDirectory, listenAddress string) runningHub {
	test.Helper()
	return startHubWithConfig(test, testConfig(dataDirectory, listenAddress))
}

// startHubWithConfig is startHub for a test that needs a setting of its own.
func startHubWithConfig(test *testing.T, config Config) runningHub {
	test.Helper()
	return startHubRunning(test, func(ctx context.Context, logger *slog.Logger) error {
		return Run(ctx, config, logger)
	})
}

// startHubRunning is startHub for a test that runs the hub its own way,
// through runHub, which logs to logger and returns when ctx is cancelled.
func startHubRunning(test *testing.T, runHub func(ctx context.Context, logger *slog.Logger) error) runningHub {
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
		if started, found := findLogEntry(test, logs.String(), "hub started"); found {
			address, _ := started["address"].(string)
			return runningHub{address: address, logs: logs, stop: stop}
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

func get(test *testing.T, url string) (int, string) {
	test.Helper()
	request, requestError := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if requestError != nil {
		test.Fatal(requestError)
	}
	response, getError := http.DefaultClient.Do(request)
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
// the database leaving no -wal file.
func TestRunServesTheAPIAndUIThenShutsDownCleanly(test *testing.T) {
	dataDirectory := filepath.Join(test.TempDir(), "not", "yet", "created")
	hub := startHub(test, dataDirectory, "127.0.0.1:0")

	started, _ := findLogEntry(test, hub.logs.String(), "hub started")
	if started["version"] != version.String() || started["address"] != hub.address || started["level"] != "INFO" {
		test.Errorf("startup log %v, want version %q and the listen address", started, version.String())
	}
	if !strings.HasPrefix(hub.address, "127.0.0.1:") {
		test.Errorf("listening on %q, want the configured 127.0.0.1", hub.address)
	}
	if _, warned := findLogEntry(test, hub.logs.String(), networkWarning); warned {
		test.Error("warned about a non-loopback address while on loopback")
	}

	status, body := get(test, fmt.Sprintf("http://%s/api/v1/version", hub.address))
	if status != http.StatusOK || strings.TrimSpace(body) != `{"version":"dev"}` {
		test.Errorf("GET /api/v1/version = %d %s, want 200 {\"version\":\"dev\"}", status, body)
	}
	status, body = get(test, fmt.Sprintf("http://%s/hosts", hub.address))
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

const networkWarning = "listening on a non-loopback address, but the M1 hub has no authentication: anyone who can reach it can use it"

// AC-3: listening on a non-loopback address works, and logs the warning.
// The port is random and the hub is stopped straight away.
func TestRunOnANetworkAddressWarns(test *testing.T) {
	hub := startHub(test, ownerOnlyDirectory(test), "0.0.0.0:0")
	warning, warned := findLogEntry(test, hub.logs.String(), networkWarning)
	if stopError := hub.stop(); stopError != nil {
		test.Fatalf("Run returned %v, want nil", stopError)
	}
	if !warned || warning["level"] != "WARN" || warning["address"] != hub.address {
		test.Errorf("warning %v (found: %v), want a WARN line with the address %s", warning, warned, hub.address)
	}
}

// AC-3: the warning depends only on whether the bound address is loopback.
func TestWarnIfReachableFromNetwork(test *testing.T) {
	cases := []struct {
		address  net.Addr
		wantWarn bool
	}{
		{&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8080}, false},
		{&net.TCPAddr{IP: net.IPv6loopback, Port: 8080}, false},
		{&net.TCPAddr{IP: net.IPv4zero, Port: 8080}, true},
		{&net.TCPAddr{IP: net.IPv6unspecified, Port: 8080}, true},
		{&net.TCPAddr{IP: net.IPv4(192, 168, 1, 20), Port: 8080}, true},
	}
	for _, testCase := range cases {
		test.Run(testCase.address.String(), func(test *testing.T) {
			var logs bytes.Buffer
			warnIfReachableFromNetwork(slog.New(slog.NewJSONHandler(&logs, nil)), testCase.address)
			entry, warned := findLogEntry(test, logs.String(), networkWarning)
			if warned != testCase.wantWarn {
				test.Fatalf("warned = %v, want %v", warned, testCase.wantWarn)
			}
			if warned && (entry["level"] != "WARN" || entry["address"] != testCase.address.String()) {
				test.Errorf("warning %v, want level WARN with the address", entry)
			}
		})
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

// AC-17: on shutdown, an in-flight request is allowed to finish.
func TestServeUntilDoneLetsInFlightRequestsFinish(test *testing.T) {
	requestArrived := make(chan struct{})
	releaseRequest := make(chan struct{})
	server := &http.Server{
		ReadHeaderTimeout: time.Second,
		Handler: http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
			close(requestArrived)
			<-releaseRequest
			_, _ = io.WriteString(writer, "finished") // the test reads the result
		}),
	}
	address, served := serveInBackground(test, server, 5*time.Second)

	responseBody := getInBackground(address)
	waitFor(test, requestArrived, "the request to arrive")
	served.cancel()
	waitUntilRefusingConnections(test, address)
	// Shutdown has begun, and the request is still in flight.
	close(releaseRequest)

	if body := waitFor(test, responseBody, "the in-flight response"); body != "finished" {
		test.Errorf("in-flight request got %q, want it to finish", body)
	}
	if serveError := waitFor(test, served.result, "serveUntilDone to return"); serveError != nil {
		test.Errorf("serveUntilDone returned %v, want nil", serveError)
	}
}

// AC-17: a request still running when the drain time is up is cut off, and
// shutdown still completes without error.
func TestServeUntilDoneStopsWaitingAfterTheDrainTimeout(test *testing.T) {
	requestArrived := make(chan struct{})
	neverReleased := make(chan struct{})
	defer close(neverReleased)
	server := &http.Server{
		ReadHeaderTimeout: time.Second,
		Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			close(requestArrived)
			<-neverReleased
		}),
	}
	address, served := serveInBackground(test, server, 100*time.Millisecond)
	responseBody := getInBackground(address)
	waitFor(test, requestArrived, "the request to arrive")

	served.cancel()

	if serveError := waitFor(test, served.result, "shutdown past the drain timeout"); serveError != nil {
		test.Errorf("serveUntilDone returned %v, want nil", serveError)
	}
	if body := waitFor(test, responseBody, "the cut-off request to end"); body != "" {
		test.Errorf("the cut-off request got %q, want no response", body)
	}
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

type backgroundServe struct {
	cancel context.CancelFunc
	result chan error
}

func serveInBackground(test *testing.T, server *http.Server, drain time.Duration) (string, backgroundServe) {
	test.Helper()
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
	return fmt.Sprintf("http://%s/", listener.Addr()), backgroundServe{cancel: cancel, result: result}
}

// waitUntilRefusingConnections waits for the server at url to close its
// listener, the first step of a graceful shutdown.
func waitUntilRefusingConnections(test *testing.T, url string) {
	test.Helper()
	address := strings.TrimSuffix(strings.TrimPrefix(url, "http://"), "/")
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

// getInBackground sends a GET off the test goroutine, where test.Fatal isn't
// allowed, and delivers the response body; a failed request delivers "".
func getInBackground(url string) <-chan string {
	responseBody := make(chan string, 1)
	go func() {
		responseBody <- getBody(url)
	}()
	return responseBody
}

func getBody(url string) string {
	request, requestError := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if requestError != nil {
		return ""
	}
	response, getError := http.DefaultClient.Do(request)
	if getError != nil {
		return ""
	}
	body, readError := io.ReadAll(response.Body)
	if closeError := response.Body.Close(); readError != nil || closeError != nil {
		return ""
	}
	return string(body)
}
