package agents

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"elohim/internal/agent"
	"elohim/internal/agent/modules"
	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/history"
	"elohim/internal/hub/hubkeys"
	"elohim/internal/hub/machines"
	"elohim/internal/hub/screens"
	"elohim/internal/hub/vault"
	"elohim/internal/shared/agenthandshake"
	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/loopbacktest"
	"elohim/sdk"
)

// Tests for spec m1/agent-enrollment; AC numbers refer to it. They run the
// real dialer against agents on loopback only: the real agent server of
// internal/agent, and for what a real agent never does, a fake one.

// testTimeout bounds every wait in these tests.
const testTimeout = 20 * time.Second

// testRedialDelay is how long the dialer really waits between attempts in
// these tests, whatever wait it chose.
const testRedialDelay = 2 * time.Millisecond

// testCaller is whose requests these tests carry out.
var testCaller = audit.Caller{UserID: "mapleid", Username: "maple", SessionID: "maplesessionid", SourceIP: "192.0.2.7"}

// loopbackAddress is where the agents of these tests listen: on Linux this test
// process's own address in 127.0.0.0/8, by its process ID. The tests have hubs dial
// ports nothing listens on. Each port is the test's own (listenLoopback), but only
// until it ends, and its hub may stop a little later. On an address all test
// processes share, that hub could dial another process's agent, given such a port
// meanwhile.
// Elsewhere it is 127.0.0.1: macOS answers on no other loopback address
// unless it is configured to.
var loopbackAddress = func() string {
	if runtime.GOOS != "linux" {
		return "127.0.0.1"
	}
	return processLoopbackAddress(os.Getpid())
}()

// processLoopbackAddress returns the loopback address of the process with
// this ID. It never is 127.0.0.0/16, where other programs listen, nor the
// block's broadcast address: Linux's process IDs have at most 22 bits.
func processLoopbackAddress(processID int) string {
	return fmt.Sprintf("127.%d.%d.%d", processID>>16&0x3f+1, processID>>8&0xff, processID&0xff)
}

// testRelease is the version of the hub's verified release in these tests.
const testRelease = "0.3.0"

// testMachineDetails is what the real agents of these tests report about
// their machine: a fixture, never read from the machine the tests run on.
var testMachineDetails = agent.MachineDetails{
	OSVersion: "13", OSID: "debian", Hostname: "test-machine", HardwareModel: "Raspberry Pi 5 Model B Rev 1.0",
	CPUModel: "Cortex-A76", CPUCoreCount: 4,
}

// testClock is a clock the test moves by hand, read by the dialer's
// goroutines.
type testClock struct {
	mutex   sync.Mutex // guards current
	current time.Time
}

func (clock *testClock) now() time.Time {
	clock.mutex.Lock()
	defer clock.mutex.Unlock()
	return clock.current
}

func (clock *testClock) advance(duration time.Duration) {
	clock.mutex.Lock()
	defer clock.mutex.Unlock()
	clock.current = clock.current.Add(duration)
}

// lockedBuffer is a bytes.Buffer a logger in another goroutine can write to
// while the test reads it.
type lockedBuffer struct {
	mutex   sync.Mutex // guards written
	written bytes.Buffer
}

func (buffer *lockedBuffer) Write(content []byte) (int, error) {
	buffer.mutex.Lock()
	defer buffer.mutex.Unlock()
	return buffer.written.Write(content)
}

func (buffer *lockedBuffer) String() string {
	buffer.mutex.Lock()
	defer buffer.mutex.Unlock()
	return buffer.written.String()
}

// recordedWaits stands in for the dialer's timer: it records every wait the
// dialer chose and ends it after testRedialDelay instead.
type recordedWaits struct {
	// isHeld keeps every wait that starts from ending by itself.
	isHeld atomic.Bool
	mutex  sync.Mutex // guards delays
	delays []time.Duration
}

func (waits *recordedWaits) start(delay time.Duration) *time.Timer {
	waits.mutex.Lock()
	waits.delays = append(waits.delays, delay)
	waits.mutex.Unlock()
	if waits.isHeld.Load() {
		return time.NewTimer(time.Hour)
	}
	return time.NewTimer(testRedialDelay)
}

func (waits *recordedWaits) all() []time.Duration {
	waits.mutex.Lock()
	defer waits.mutex.Unlock()
	return append([]time.Duration(nil), waits.delays...)
}

// manualHeartbeats stands in for the dialer's ticker: a connection's
// heartbeats after its first are sent when the test says so. Every
// connection gets the same ticks, so a test that sends them dials one
// machine.
type manualHeartbeats struct {
	ticks chan time.Time

	mutex sync.Mutex // guards intervals
	// intervals are the intervals the dialer asked for, one per connection.
	intervals []time.Duration
}

func (heartbeats *manualHeartbeats) start(interval time.Duration) (ticks <-chan time.Time, stop func()) {
	heartbeats.mutex.Lock()
	heartbeats.intervals = append(heartbeats.intervals, interval)
	heartbeats.mutex.Unlock()
	return heartbeats.ticks, func() {}
}

func (heartbeats *manualHeartbeats) startedIntervals() []time.Duration {
	heartbeats.mutex.Lock()
	defer heartbeats.mutex.Unlock()
	return append([]time.Duration(nil), heartbeats.intervals...)
}

// tick has the connection that is waiting for its next heartbeat send it,
// and returns once the dialer has taken the tick.
func (heartbeats *manualHeartbeats) tick(test *testing.T) {
	test.Helper()
	select {
	case heartbeats.ticks <- time.Now():
	case <-time.After(testTimeout):
		test.Fatal("no connection took the heartbeat tick")
	}
}

// manualCertificateWaits stands in for the dialer's certificate timer. A
// wait of no time ends at once, as the timer would; every other ends when
// the test ends it, whatever its delay, and the hub's clock then decides
// what is due. Every connection's waits are counted together, so a test
// that ends them dials one machine.
type manualCertificateWaits struct {
	mutex sync.Mutex // guards delays and timers
	// delays are the delays the dialer asked for, in order.
	delays []time.Duration
	timers []*time.Timer
}

func (waits *manualCertificateWaits) start(delay time.Duration) *time.Timer {
	// Longer than any test: it never ends by itself.
	timer := time.NewTimer(time.Hour)
	if delay <= 0 {
		timer.Reset(0)
	}
	waits.mutex.Lock()
	defer waits.mutex.Unlock()
	waits.delays = append(waits.delays, delay)
	waits.timers = append(waits.timers, timer)
	return timer
}

// startedCount returns how many waits the dialer has started.
func (waits *manualCertificateWaits) startedCount() int {
	waits.mutex.Lock()
	defer waits.mutex.Unlock()
	return len(waits.delays)
}

// lastDelay returns the delay the dialer asked for most recently.
func (waits *manualCertificateWaits) lastDelay() time.Duration {
	waits.mutex.Lock()
	defer waits.mutex.Unlock()
	return waits.delays[len(waits.delays)-1]
}

// delayAt returns the delay of the wait the dialer started after it had
// started startedBefore others.
func (waits *manualCertificateWaits) delayAt(startedBefore int) time.Duration {
	waits.mutex.Lock()
	defer waits.mutex.Unlock()
	return waits.delays[startedBefore]
}

// endLast ends the wait the dialer started most recently.
func (waits *manualCertificateWaits) endLast() {
	waits.mutex.Lock()
	lastTimer := waits.timers[len(waits.timers)-1]
	waits.mutex.Unlock()
	lastTimer.Reset(0)
}

// fakeResolver stands in for DNS: it answers a lookup with what resolve
// returns for the hostname and the number of that lookup, from 1.
type fakeResolver struct {
	mutex   sync.Mutex // guards lookups and resolve
	lookups map[string]int
	resolve func(hostname string, lookup int) ([]netip.Addr, error)
}

func (resolver *fakeResolver) lookupIP(_ context.Context, hostname string) ([]netip.Addr, error) {
	resolver.mutex.Lock()
	resolver.lookups[hostname]++
	lookup, resolve := resolver.lookups[hostname], resolver.resolve
	resolver.mutex.Unlock()
	if resolve == nil {
		return nil, fmt.Errorf("no such host %s", hostname)
	}
	// Unlocked: it may do as much as change what's stored.
	return resolve(hostname, lookup)
}

func (resolver *fakeResolver) lookupCount(hostname string) int {
	resolver.mutex.Lock()
	defer resolver.mutex.Unlock()
	return resolver.lookups[hostname]
}

// testHub is the hub's side: the real dialer and registry over a migrated
// elohim.db and audit.db, with real keys from a vault, a clock the test
// moves, and the dialer's waits, heartbeat ticks, certificate waits and
// lookups replaced.
type testHub struct {
	dialer       *Dialer
	registry     *machines.Registry
	clock        *testClock
	mainDatabase *sql.DB
	// auditDatabase is audit.db, which auditLog writes to.
	auditDatabase *sql.DB
	auditLog      *audit.Log
	agentCA       *hubkeys.AgentCA
	identity      *hubkeys.Identity
	logs          *lockedBuffer
	waits         *recordedWaits
	heartbeats    *manualHeartbeats
	// certificateWaits are the waits for renewals and expiries.
	certificateWaits *manualCertificateWaits
	resolver         *fakeResolver
	// metricsStore is what a dialer made from now on stores metrics in.
	metricsStore history.MetricsStore
	// livePublisher is what its dialers publish to.
	livePublisher *recordingPublisher
	// streamWaits are the waits before another metric stream.
	streamWaits *recordedWaits
	// moduleSettings is the set of enabled modules its dialers send.
	moduleSettings *testModuleSettings
	// describeTicks are the ticks at which a connection asks for its agent's
	// modules again.
	describeTicks *manualHeartbeats
	// eventStreamWaits are the waits before another module event stream.
	eventStreamWaits *recordedWaits
	// stopDialer stops the running dialer; nil until start.
	stopDialer func()
}

// newTestHub returns a hub whose dialer isn't running yet.
func newTestHub(test *testing.T) *testHub {
	test.Helper()
	testContext := context.Background()
	directory := test.TempDir()
	quietLogger := slog.New(slog.DiscardHandler)
	mainDatabase := openDatabase(test, filepath.Join(directory, "elohim.db"))
	migrateError := database.MigrateMain(testContext, mainDatabase, database.MainMigrations(), "v0.1.0", filepath.Join(directory, "snapshots"), quietLogger)
	if migrateError != nil {
		test.Fatal(migrateError)
	}
	auditDatabase := openDatabase(test, filepath.Join(directory, "audit.db"))
	if migrateAuditError := database.MigrateAudit(testContext, auditDatabase, database.AuditMigrations(), quietLogger); migrateAuditError != nil {
		test.Fatal(migrateAuditError)
	}
	auditLog := audit.New(auditDatabase)
	keyVault, vaultError := vault.Open(testContext, mainDatabase, filepath.Join(directory, "master.key"), auditLog, quietLogger)
	if vaultError != nil {
		test.Fatal(vaultError)
	}
	agentCA, agentCAError := hubkeys.LoadOrCreateAgentCA(testContext, mainDatabase, keyVault, auditLog)
	if agentCAError != nil {
		test.Fatal(agentCAError)
	}
	identity, identityError := hubkeys.LoadOrCreateIdentity(testContext, mainDatabase, keyVault, auditLog)
	if identityError != nil {
		test.Fatal(identityError)
	}

	hub := &testHub{
		// After the agent CA was created: its certificate isn't valid before.
		clock:        &testClock{current: time.Now().Truncate(time.Second).Add(time.Minute)},
		mainDatabase: mainDatabase, auditDatabase: auditDatabase, auditLog: auditLog, agentCA: agentCA, identity: identity,
		logs: &lockedBuffer{}, waits: &recordedWaits{}, resolver: &fakeResolver{lookups: map[string]int{}},
		heartbeats:       &manualHeartbeats{ticks: make(chan time.Time)},
		certificateWaits: &manualCertificateWaits{},
		metricsStore:     &fakeMetricsStore{}, livePublisher: &recordingPublisher{}, streamWaits: &recordedWaits{},
		moduleSettings: &testModuleSettings{}, describeTicks: &manualHeartbeats{ticks: make(chan time.Time)},
		eventStreamWaits: &recordedWaits{},
	}
	hub.replaceDialer(test)
	return hub
}

// replaceDialer gives the hub a new dialer and registry over its databases
// and keys, as a hub that starts has: it remembers nothing a dialer before
// it saw.
func (hub *testHub) replaceDialer(test *testing.T) {
	test.Helper()
	dialer, dialerError := NewDialer(Config{
		MainDatabase: hub.mainDatabase, AuditLog: hub.auditLog, AgentCA: hub.agentCA, Identity: hub.identity, Now: hub.clock.now,
		LookupIP: hub.resolver.lookupIP, MetricsStore: hub.metricsStore, LivePublisher: hub.livePublisher,
		ModuleSettings: hub.moduleSettings, ScreenValidator: screenValidator(test),
		Logger: slog.New(slog.NewJSONHandler(hub.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	if dialerError != nil {
		test.Fatal(dialerError)
	}
	dialer.startWait = hub.waits.start
	dialer.startHeartbeats = hub.heartbeats.start
	dialer.startCertificateWait = hub.certificateWaits.start
	dialer.startStreamWait = hub.streamWaits.start
	dialer.startDescribeTicks = hub.describeTicks.start
	dialer.startEventStreamWait = hub.eventStreamWaits.start
	hub.dialer = dialer
	hub.registry = machines.NewRegistry(hub.mainDatabase, hub.auditLog, hub.clock.now, dialer, hub.metricsStore, slog.New(slog.DiscardHandler))
}

// compileScreenValidator compiles the screen schema once for all tests.
var compileScreenValidator = sync.OnceValues(screens.NewValidator)

func screenValidator(test *testing.T) *screens.Validator {
	test.Helper()
	validator, compileError := compileScreenValidator()
	if compileError != nil {
		test.Fatal(compileError)
	}
	return validator
}

// restart stops the running dialer and starts a new one, which dials every
// registered machine, as the hub does when it starts.
func (hub *testHub) restart(test *testing.T) {
	test.Helper()
	hub.stopDialer()
	hub.replaceDialer(test)
	if wakeError := hub.dialer.WakeAll(context.Background()); wakeError != nil {
		test.Fatal(wakeError)
	}
	hub.start(test)
}

// start runs the dialer until the returned function is called or the test
// ends, whichever is first. Stopping fails the test if Run doesn't return.
func (hub *testHub) start(test *testing.T) (stop func()) {
	test.Helper()
	runContext, cancelRun := context.WithCancel(context.Background())
	finished := make(chan struct{})
	dialer := hub.dialer
	go func() {
		defer close(finished)
		dialer.Run(runContext)
	}()
	var stopOnce sync.Once
	stop = func() {
		stopOnce.Do(func() {
			cancelRun()
			select {
			case <-finished:
			case <-time.After(testTimeout):
				test.Errorf("the dialer didn't stop; the end of its log:\n%s", hub.logTail())
			}
		})
	}
	test.Cleanup(stop)
	hub.stopDialer = stop
	return stop
}

// startTestHub returns a hub whose dialer runs until the test ends.
func startTestHub(test *testing.T) *testHub {
	test.Helper()
	hub := newTestHub(test)
	hub.start(test)
	return hub
}

// openDatabase opens a database with a single connection, so that a dialer that
// asks for a second one while it holds one never goes on, and the test fails
// (m2/accounts-and-sessions, AC-7). A test that holds one itself needs another.
func openDatabase(test *testing.T, path string) *sql.DB {
	test.Helper()
	pool, openError := database.Open(context.Background(), path)
	if openError != nil {
		test.Fatal(openError)
	}
	pool.SetMaxOpenConns(1)
	test.Cleanup(func() {
		if closeError := pool.Close(); closeError != nil {
			test.Errorf("closing %s: %v", path, closeError)
		}
	})
	return pool
}

// register registers a machine at address and port.
func (hub *testHub) register(test *testing.T, address string, port int) machines.IssuedToken {
	test.Helper()
	issued, registerError := hub.registry.Register(context.Background(),
		machines.Registration{Address: address, Port: port, DisplayName: "Test machine", Platform: machines.PlatformDocker}, testCaller)
	if registerError != nil {
		test.Fatal(registerError)
	}
	return issued
}

// issueToken gives the machine a new token.
func (hub *testHub) issueToken(test *testing.T, machineID string) machines.IssuedToken {
	test.Helper()
	issued, issueError := hub.registry.IssueToken(context.Background(), machineID, machines.PlatformDocker, testCaller)
	if issueError != nil {
		test.Fatal(issueError)
	}
	return issued
}

// issueTokenWhileDialing issues a new token for a machine whose agent is
// gone, and waits until no dial begun before the token can still be in
// flight. The dialer reads the machine once per attempt and judges the agent
// by that, so an attempt that began before the token and reaches the new
// agent would reject it for what the old record said, and audit the
// rejection. That is a known limit ("Certificate rejected isn't stored" in
// the agent-enrollment spec). A wait started after the token was issued
// ends an attempt that was in flight, or follows one that read the record
// again, and every attempt after it reads the new record. The machine must
// still be dialed: a hub that has stopped never starts the wait.
func (hub *testHub) issueTokenWhileDialing(test *testing.T, machineID string) machines.IssuedToken {
	test.Helper()
	issued := hub.issueToken(test, machineID)
	waitsBefore := len(hub.waits.all())
	hub.eventually(test, "a dial wait started after the token was issued", func() bool { return len(hub.waits.all()) > waitsBefore })
	return issued
}

// state returns the machine's state as the API lists it.
func (hub *testHub) state(test *testing.T, machineID string) machines.State {
	test.Helper()
	listed, listError := hub.registry.List(context.Background(), testRelease)
	if listError != nil {
		test.Fatal(listError)
	}
	for _, machine := range listed {
		if machine.ID == machineID {
			return machine.State
		}
	}
	test.Fatalf("machine %s isn't listed", machineID)
	return ""
}

// listed returns the machine as the API lists it.
func (hub *testHub) listed(test *testing.T, machineID string) machines.Machine {
	test.Helper()
	listed, listError := hub.registry.List(context.Background(), testRelease)
	if listError != nil {
		test.Fatal(listError)
	}
	for _, machine := range listed {
		if machine.ID == machineID {
			return machine
		}
	}
	test.Fatalf("machine %s isn't listed", machineID)
	return machines.Machine{}
}

// auditRecords returns the audit entries of action, oldest first.
func (hub *testHub) auditRecords(test *testing.T, action string) []audit.Record {
	test.Helper()
	records, readError := hub.auditLog.Read(context.Background(), 0, audit.MaxPageSize)
	if readError != nil {
		test.Fatal(readError)
	}
	var matching []audit.Record
	for _, record := range records {
		if record.Action == action {
			matching = append(matching, record)
		}
	}
	return matching
}

// wholeAuditLog returns every audit entry as text, to search for what must
// never be in one.
func (hub *testHub) wholeAuditLog(test *testing.T) string {
	test.Helper()
	records, readError := hub.auditLog.Read(context.Background(), 0, audit.MaxPageSize)
	if readError != nil {
		test.Fatal(readError)
	}
	return fmt.Sprintf("%+v", records)
}

// tokenTimes reads when the machine's token was used and rejected.
func (hub *testHub) tokenTimes(test *testing.T, machineID string) (usedAt, rejectedAt sql.NullInt64) {
	test.Helper()
	scanError := hub.mainDatabase.QueryRowContext(context.Background(),
		"SELECT token_used_at, token_rejected_at FROM machines WHERE id = ?", machineID).Scan(&usedAt, &rejectedAt)
	if scanError != nil {
		test.Fatal(scanError)
	}
	return usedAt, rejectedAt
}

// storedCertificateRow is a row of agent_certificates.
type storedCertificateRow struct {
	certificate []byte
	fingerprint string
	serial      string
	notBefore   int64
	notAfter    int64
	agentCAID   string
}

// currentCertificate reads the machine's current certificate; found is
// false when it has none.
func (hub *testHub) currentCertificate(test *testing.T, machineID string) (row storedCertificateRow, found bool) {
	test.Helper()
	scanError := hub.mainDatabase.QueryRowContext(context.Background(), `
		SELECT certificate, fingerprint, serial, not_before, not_after, agent_ca_id
		FROM agent_certificates WHERE machine_id = ? AND role = 'current'`, machineID).
		Scan(&row.certificate, &row.fingerprint, &row.serial, &row.notBefore, &row.notAfter, &row.agentCAID)
	if errors.Is(scanError, sql.ErrNoRows) {
		return storedCertificateRow{}, false
	}
	if scanError != nil {
		test.Fatal(scanError)
	}
	return row, true
}

// execute runs a statement on elohim.db.
func (hub *testHub) execute(test *testing.T, statement string, arguments ...any) {
	test.Helper()
	if _, executeError := hub.mainDatabase.ExecContext(context.Background(), statement, arguments...); executeError != nil {
		test.Fatal(executeError)
	}
}

// executeOnAudit runs a statement on audit.db.
func (hub *testHub) executeOnAudit(test *testing.T, statement string) {
	test.Helper()
	if _, executeError := hub.auditDatabase.ExecContext(context.Background(), statement); executeError != nil {
		test.Fatal(executeError)
	}
}

// eventually waits until condition holds, and fails the test, with the
// hub's log, if it doesn't within testTimeout.
func (hub *testHub) eventually(test *testing.T, what string, condition func() bool) {
	test.Helper()
	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	test.Fatalf("timed out waiting until %s; the end of the hub's log:\n%s", what, hub.logTail())
}

// logTail returns the last lines of the hub's log, for a failure message.
func (hub *testHub) logTail() string {
	const tailLines = 30
	lines := strings.Split(strings.TrimSpace(hub.logs.String()), "\n")
	return strings.Join(lines[max(0, len(lines)-tailLines):], "\n")
}

// loggedFor reports whether the hub logged message about the machine.
func (hub *testHub) loggedFor(machineID, message string) bool {
	return hub.loggedTimes(machineID, message) > 0
}

// loggedTimes counts the hub's log lines with message about the machine.
func (hub *testHub) loggedTimes(machineID, message string) int {
	count := 0
	for line := range strings.SplitSeq(hub.logs.String(), "\n") {
		if strings.Contains(line, fmt.Sprintf("%q", message)) && strings.Contains(line, machineID) {
			count++
		}
	}
	return count
}

// countingListener counts the connections it accepted that are still open
// on the agent's side.
type countingListener struct {
	net.Listener
	openConnections atomic.Int32
}

func (listener *countingListener) Accept() (net.Conn, error) {
	connection, acceptError := listener.Listener.Accept()
	if acceptError != nil {
		return nil, acceptError
	}
	listener.openConnections.Add(1)
	return &countedConnection{Conn: connection, listener: listener}, nil
}

// countedConnection tells its listener when the agent closes it, which the
// agent does once the hub has closed its end.
type countedConnection struct {
	net.Conn
	listener  *countingListener
	closeOnce sync.Once
}

func (connection *countedConnection) Close() error {
	connection.closeOnce.Do(func() { connection.listener.openConnections.Add(-1) })
	return connection.Conn.Close()
}

// listenLoopback listens on a free loopback port, which stays the test's own until
// it ends, also while nothing listens on it.
func listenLoopback(test *testing.T) (net.Listener, int) {
	test.Helper()
	return listenOn(test, closedPort(test))
}

// listenOn listens on a loopback port of this test's that nothing listens on: one
// from closedPort, or one that an earlier agent has stopped serving.
func listenOn(test *testing.T, port int) (net.Listener, int) {
	test.Helper()
	listener, listenError := (&net.ListenConfig{}).Listen(context.Background(), "tcp", net.JoinHostPort(loopbackAddress, strconv.Itoa(port)))
	if listenError != nil {
		test.Fatal(listenError)
	}
	return listener, listener.Addr().(*net.TCPAddr).Port
}

// closedPort returns a loopback port nothing listens on, which no other listener is
// given until the test ends.
func closedPort(test *testing.T) int {
	test.Helper()
	reserved, parseError := netip.ParseAddrPort(loopbacktest.ReserveAddress(test, loopbackAddress))
	if parseError != nil {
		test.Fatal(parseError)
	}
	return int(reserved.Port())
}

// neverLimited returns an agent rate limiter that admits every attempt: its
// clock moves on a minute at each reading.
func neverLimited() *agent.RateLimiter {
	var mutex sync.Mutex // guards current
	current := time.Now()
	return agent.NewRateLimiter(func() time.Time {
		mutex.Lock()
		defer mutex.Unlock()
		current = current.Add(time.Minute)
		return current
	})
}

// realAgent is the agent of internal/agent, serving its state folder on
// loopback.
type realAgent struct {
	stateDirectory string
	logs           *lockedBuffer
	// metrics is the buffer its metric streams are sent from.
	metrics *agent.MetricBuffer
	// stop ends the server and waits for it; the port is then free again.
	stop func()
}

// enrollAgent runs the agent's enroll command on stateDirectory.
func enrollAgent(test *testing.T, stateDirectory, hubPin, tokenText string) {
	test.Helper()
	token, parseError := agent.ParseToken(tokenText)
	if parseError != nil {
		test.Fatal(parseError)
	}
	if enrollError := agent.Enroll(agent.EnrollConfig{StateDirectory: stateDirectory, HubPin: hubPin, Token: token}, slog.New(slog.DiscardHandler)); enrollError != nil {
		test.Fatal(enrollError)
	}
}

// serveAgent runs the real agent server on listener from the state in
// stateDirectory, as the run command does, until stop or the test's end.
// The agent reports testMachineDetails.
func serveAgent(test *testing.T, stateDirectory string, listener net.Listener) *realAgent {
	test.Helper()
	return serveAgentReporting(test, stateDirectory, listener, testMachineDetails)
}

// serveAgentReporting is serveAgent with what the agent reports about its
// machine chosen by the test.
func serveAgentReporting(test *testing.T, stateDirectory string, listener net.Listener, details agent.MachineDetails) *realAgent {
	test.Helper()
	return serveAgentWith(test, stateDirectory, listener, details, time.Now)
}

// serveAgentWith is serveAgentReporting with the agent's clock chosen by the
// test too.
func serveAgentWith(
	test *testing.T, stateDirectory string, listener net.Listener, details agent.MachineDetails, now func() time.Time,
) *realAgent {
	test.Helper()
	return serveAgentWithModules(test, stateDirectory, listener, details, now, nil)
}

// serveAgentWithModules is serveAgentWith with the agent's built-in modules,
// by ID, chosen by the test too.
func serveAgentWithModules(
	test *testing.T, stateDirectory string, listener net.Listener, details agent.MachineDetails, now func() time.Time,
	registry map[string]sdk.Constructor,
) *realAgent {
	test.Helper()
	state, loadError := agent.LoadState(stateDirectory)
	if loadError != nil {
		test.Fatal(loadError)
	}
	logs := &lockedBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	metrics := agent.NewMetricBuffer(now, logger)
	// No test here updates a real agent: it refuses.
	updater := agent.NewUpdater(agent.PackagingNative, nil, nil, logger)
	moduleContext, endModuleCalls := context.WithCancel(context.Background())
	moduleHost := modules.New(moduleContext, registry, now, logger)
	server, serverError := agent.NewServer(state, stateDirectory, details, neverLimited(), metrics, updater, moduleHost, endModuleCalls, now, logger)
	if serverError != nil {
		endModuleCalls()
		moduleHost.Close()
		test.Fatal(serverError)
	}
	serveContext, stopServing := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- server.Serve(serveContext, listener) }()
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			stopServing()
			if serveError := <-served; serveError != nil {
				test.Errorf("the agent's Serve: %v", serveError)
			}
			moduleHost.Close()
		})
	}
	test.Cleanup(stop)
	return &realAgent{stateDirectory: stateDirectory, logs: logs, metrics: metrics, stop: stop}
}

// loadState reads the agent's state folder.
func (realAgent *realAgent) loadState(test *testing.T) agent.State {
	test.Helper()
	state, loadError := agent.LoadState(realAgent.stateDirectory)
	if loadError != nil {
		test.Fatal(loadError)
	}
	return state
}

// enrolledAgent is a registered machine whose real agent has enrolled and
// is connected.
type enrolledAgent struct {
	machineID string
	port      int
	token     machines.IssuedToken
	agent     *realAgent
}

// enrollRealAgent registers a machine on a free loopback port, starts a
// real agent enrolled with its pin and token, and waits until the hub has
// enrolled it, connected with its certificate, had a heartbeat answered and
// started the wait for the certificate's renewal.
func (hub *testHub) enrollRealAgent(test *testing.T) enrolledAgent {
	test.Helper()
	listener, port := listenLoopback(test)
	issued := hub.register(test, loopbackAddress, port)
	stateDirectory := test.TempDir()
	enrollAgent(test, stateDirectory, hub.identity.Pin, issued.Token)
	waitsBefore := hub.certificateWaits.startedCount()
	running := serveAgent(test, stateDirectory, listener)
	// The certificate wait starts a moment after the machine is up. A test
	// that counts waits from here on would take a later one for that of the
	// connection it goes on to make.
	hub.awaitHeldConnection(test, issued.MachineID, waitsBefore)
	return enrolledAgent{machineID: issued.MachineID, port: port, token: issued, agent: running}
}

// serveNewAgent enrolls a real agent with tokenText in a new state folder,
// serves it on the loopback port, which an earlier agent has left, and
// waits until the hub has enrolled it and connected with its certificate.
func (hub *testHub) serveNewAgent(test *testing.T, machineID string, port int, tokenText string) *realAgent {
	test.Helper()
	listener, _ := listenOn(test, port)
	stateDirectory := test.TempDir()
	enrollAgent(test, stateDirectory, hub.identity.Pin, tokenText)
	running := serveAgent(test, stateDirectory, listener)
	hub.eventually(test, "the hub is connected to the agent enrolled with the new token", func() bool {
		return hub.dialer.Connections()[machineID].Status == machines.ConnectionUp
	})
	return running
}

// firstPresentedAt reads when the machine's current certificate was first
// presented.
func (hub *testHub) firstPresentedAt(test *testing.T, machineID string) sql.NullInt64 {
	test.Helper()
	var firstPresentedAt sql.NullInt64
	scanError := hub.mainDatabase.QueryRowContext(context.Background(),
		"SELECT first_presented_at FROM agent_certificates WHERE machine_id = ? AND role = 'current'", machineID).Scan(&firstPresentedAt)
	if scanError != nil {
		test.Fatal(scanError)
	}
	return firstPresentedAt
}

// descriptionStream is the agent's side of a DescribeModules call.
type descriptionStream = grpc.ServerStreamingServer[agentprotocol.ModuleDescription]

// fakeAgent is an agent that does what the test tells it to: it presents
// any certificate and answers the version handshake, BeginEnrollment, the renewal pair,
// GetConnectionReport, Heartbeat, StreamMetrics and StartUpdate with anything. It accepts
// every peer, and records what the hub did.
type fakeAgent struct {
	agenthandshake.UnimplementedVersionHandshakeServer
	agentprotocol.UnimplementedAgentServer
	// presented is the certificate for the next handshake.
	presented *tls.Certificate
	// withoutVersionHandshake serves the agent without the version
	// handshake's service, as one built before there was one.
	withoutVersionHandshake bool
	// protocolVersion answers the version handshake; nil answers that the
	// agent speaks the hub's protocol.
	protocolVersion func(ctx context.Context) (*agenthandshake.GetProtocolVersionResponse, error)
	// begin answers BeginEnrollment; nil answers Unimplemented.
	begin func() (*agentprotocol.BeginEnrollmentResponse, error)
	// completeError fails CompleteEnrollment when it isn't nil.
	completeError error
	// onComplete, when it isn't nil, runs inside CompleteEnrollment, before
	// the hub gets its answer.
	onComplete func()
	// report answers GetConnectionReport; nil answers Unimplemented.
	report func() (*agentprotocol.GetConnectionReportResponse, error)
	// heartbeat answers Heartbeat with what it returns, once it returns;
	// nil answers Unimplemented.
	heartbeat func(ctx context.Context) error
	// timeMilliseconds is the agent's time in every answered heartbeat; 0,
	// unless the test sets it, is an agent that doesn't report its time.
	timeMilliseconds atomic.Int64
	// updateStatus is the state of the agent's update in every answered
	// heartbeat; nil, unless the test sets it, is an agent that doesn't
	// report one.
	updateStatus atomic.Pointer[agentprotocol.UpdateStatus]
	// startUpdate answers StartUpdate, given the call's context; nil answers
	// Unimplemented.
	startUpdate func(ctx context.Context, request *agentprotocol.StartUpdateRequest) (*agentprotocol.StartUpdateResponse, error)
	// beginRenewal answers BeginRenewal; nil answers Unimplemented.
	beginRenewal func() (*agentprotocol.BeginRenewalResponse, error)
	// completeRenewal answers CompleteRenewal, given the call's context and
	// the delivered certificate, with what it returns; nil answers
	// Unimplemented.
	completeRenewal func(ctx context.Context, encodedCertificate []byte) error
	// streamMetrics serves each StreamMetrics call until it returns; nil
	// answers Unimplemented.
	streamMetrics func(stream agentMetricStream) error
	// moduleStatuses are the module statuses in every answered heartbeat;
	// nil, unless the test sets them, is an agent that reports none.
	moduleStatuses atomic.Pointer[[]*agentprotocol.ModuleStatus]
	// describeModules serves each DescribeModules call until it returns; nil
	// answers Unimplemented.
	describeModules func(stream descriptionStream) error
	// setModules answers SetModules, given the request; nil answers
	// Unimplemented.
	setModules func(request *agentprotocol.SetModulesRequest) (*agentprotocol.SetModulesResponse, error)
	// executeCapability answers ExecuteCapability, given the call's context
	// and the request; nil answers Unimplemented.
	executeCapability func(ctx context.Context, request *agentprotocol.ExecuteCapabilityRequest) (*agentprotocol.ExecuteCapabilityResponse, error)
	// streamModuleEvents serves each StreamModuleEvents call until it
	// returns; nil answers Unimplemented.
	streamModuleEvents func(stream grpc.ServerStreamingServer[agentprotocol.ModuleEvent]) error
	// refusing fails every handshake from when it is set: the agent is as
	// good as gone, without its port being free for another.
	refusing atomic.Bool

	mutex sync.Mutex // guards the fields below
	// handshakes counts the handshakes the hub began and the agent
	// didn't refuse.
	handshakes int
	// calls counts the RPCs that reached the agent, by full method name.
	calls map[string]int
	// delivered are the certificates CompleteEnrollment received.
	delivered [][]byte
}

func (fakeAgent *fakeAgent) GetProtocolVersion(
	ctx context.Context, _ *agenthandshake.GetProtocolVersionRequest,
) (*agenthandshake.GetProtocolVersionResponse, error) {
	if fakeAgent.protocolVersion == nil {
		return &agenthandshake.GetProtocolVersionResponse{ProtocolMajor: 1, AgentVersion: "v0.3.0"}, nil
	}
	return fakeAgent.protocolVersion(ctx)
}

func (fakeAgent *fakeAgent) BeginEnrollment(
	ctx context.Context, request *agentprotocol.BeginEnrollmentRequest,
) (*agentprotocol.BeginEnrollmentResponse, error) {
	if fakeAgent.begin == nil {
		return fakeAgent.UnimplementedAgentServer.BeginEnrollment(ctx, request)
	}
	return fakeAgent.begin()
}

func (fakeAgent *fakeAgent) CompleteEnrollment(
	_ context.Context, request *agentprotocol.CompleteEnrollmentRequest,
) (*agentprotocol.CompleteEnrollmentResponse, error) {
	// onComplete runs unlocked: it may call fake methods that take the mutex.
	if fakeAgent.onComplete != nil {
		fakeAgent.onComplete()
	}
	if fakeAgent.completeError != nil {
		return nil, fakeAgent.completeError
	}
	fakeAgent.mutex.Lock()
	defer fakeAgent.mutex.Unlock()
	fakeAgent.delivered = append(fakeAgent.delivered, request.GetCertificate())
	return &agentprotocol.CompleteEnrollmentResponse{}, nil
}

func (fakeAgent *fakeAgent) GetConnectionReport(
	ctx context.Context, request *agentprotocol.GetConnectionReportRequest,
) (*agentprotocol.GetConnectionReportResponse, error) {
	if fakeAgent.report == nil {
		return fakeAgent.UnimplementedAgentServer.GetConnectionReport(ctx, request)
	}
	return fakeAgent.report()
}

func (fakeAgent *fakeAgent) Heartbeat(ctx context.Context, request *agentprotocol.HeartbeatRequest) (*agentprotocol.HeartbeatResponse, error) {
	if fakeAgent.heartbeat == nil {
		return fakeAgent.UnimplementedAgentServer.Heartbeat(ctx, request)
	}
	if heartbeatError := fakeAgent.heartbeat(ctx); heartbeatError != nil {
		return nil, heartbeatError
	}
	var moduleStatuses []*agentprotocol.ModuleStatus
	if statuses := fakeAgent.moduleStatuses.Load(); statuses != nil {
		moduleStatuses = *statuses
	}
	return &agentprotocol.HeartbeatResponse{
		AgentTimeUnixMilliseconds: fakeAgent.timeMilliseconds.Load(), UpdateStatus: fakeAgent.updateStatus.Load(),
		ModuleStatuses: moduleStatuses,
	}, nil
}

func (fakeAgent *fakeAgent) DescribeModules(request *agentprotocol.DescribeModulesRequest, stream descriptionStream) error {
	if fakeAgent.describeModules == nil {
		return fakeAgent.UnimplementedAgentServer.DescribeModules(request, stream)
	}
	return fakeAgent.describeModules(stream)
}

func (fakeAgent *fakeAgent) SetModules(ctx context.Context, request *agentprotocol.SetModulesRequest) (*agentprotocol.SetModulesResponse, error) {
	if fakeAgent.setModules == nil {
		return fakeAgent.UnimplementedAgentServer.SetModules(ctx, request)
	}
	return fakeAgent.setModules(request)
}

func (fakeAgent *fakeAgent) ExecuteCapability(
	ctx context.Context, request *agentprotocol.ExecuteCapabilityRequest,
) (*agentprotocol.ExecuteCapabilityResponse, error) {
	if fakeAgent.executeCapability == nil {
		return fakeAgent.UnimplementedAgentServer.ExecuteCapability(ctx, request)
	}
	return fakeAgent.executeCapability(ctx, request)
}

func (fakeAgent *fakeAgent) StreamModuleEvents(
	request *agentprotocol.StreamModuleEventsRequest, stream grpc.ServerStreamingServer[agentprotocol.ModuleEvent],
) error {
	if fakeAgent.streamModuleEvents == nil {
		return fakeAgent.UnimplementedAgentServer.StreamModuleEvents(request, stream)
	}
	return fakeAgent.streamModuleEvents(stream)
}

func (fakeAgent *fakeAgent) StartUpdate(ctx context.Context, request *agentprotocol.StartUpdateRequest) (*agentprotocol.StartUpdateResponse, error) {
	if fakeAgent.startUpdate == nil {
		return fakeAgent.UnimplementedAgentServer.StartUpdate(ctx, request)
	}
	return fakeAgent.startUpdate(ctx, request)
}

func (fakeAgent *fakeAgent) StreamMetrics(stream agentMetricStream) error {
	if fakeAgent.streamMetrics == nil {
		return fakeAgent.UnimplementedAgentServer.StreamMetrics(stream)
	}
	return fakeAgent.streamMetrics(stream)
}

func (fakeAgent *fakeAgent) BeginRenewal(ctx context.Context, request *agentprotocol.BeginRenewalRequest) (*agentprotocol.BeginRenewalResponse, error) {
	if fakeAgent.beginRenewal == nil {
		return fakeAgent.UnimplementedAgentServer.BeginRenewal(ctx, request)
	}
	return fakeAgent.beginRenewal()
}

func (fakeAgent *fakeAgent) CompleteRenewal(
	ctx context.Context, request *agentprotocol.CompleteRenewalRequest,
) (*agentprotocol.CompleteRenewalResponse, error) {
	if fakeAgent.completeRenewal == nil {
		return fakeAgent.UnimplementedAgentServer.CompleteRenewal(ctx, request)
	}
	if completeError := fakeAgent.completeRenewal(ctx, request.GetCertificate()); completeError != nil {
		return nil, completeError
	}
	return &agentprotocol.CompleteRenewalResponse{}, nil
}

// present has the agent present certificate from its next handshake.
func (fakeAgent *fakeAgent) present(certificate *tls.Certificate) {
	fakeAgent.mutex.Lock()
	defer fakeAgent.mutex.Unlock()
	fakeAgent.presented = certificate
}

func (fakeAgent *fakeAgent) handshakeCount() int {
	fakeAgent.mutex.Lock()
	defer fakeAgent.mutex.Unlock()
	return fakeAgent.handshakes
}

func (fakeAgent *fakeAgent) callCount(method string) int {
	fakeAgent.mutex.Lock()
	defer fakeAgent.mutex.Unlock()
	return fakeAgent.calls[method]
}

func (fakeAgent *fakeAgent) totalCalls() int {
	fakeAgent.mutex.Lock()
	defer fakeAgent.mutex.Unlock()
	total := 0
	for _, count := range fakeAgent.calls {
		total += count
	}
	return total
}

// callsBesides returns how many RPCs reached the agent that are none of
// methods.
func (fakeAgent *fakeAgent) callsBesides(methods ...string) int {
	fakeAgent.mutex.Lock()
	defer fakeAgent.mutex.Unlock()
	expected := make(map[string]struct{}, len(methods))
	for _, method := range methods {
		expected[method] = struct{}{}
	}
	others := 0
	for method, count := range fakeAgent.calls {
		if _, isExpected := expected[method]; !isExpected {
			others += count
		}
	}
	return others
}

func (fakeAgent *fakeAgent) deliveredCertificates() [][]byte {
	fakeAgent.mutex.Lock()
	defer fakeAgent.mutex.Unlock()
	return append([][]byte(nil), fakeAgent.delivered...)
}

// serveFakeAgent serves fake on listener, with the protocol's TLS policy
// and no size limits of its own, until the returned function is called or
// the test ends.
func serveFakeAgent(test *testing.T, fake *fakeAgent, listener net.Listener) (stop func()) {
	test.Helper()
	fake.mutex.Lock()
	fake.calls = map[string]int{}
	fake.mutex.Unlock()
	tlsConfig, configError := agentprotocol.AgentTLSConfig(
		func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			if fake.refusing.Load() {
				return nil, errors.New("the fake agent refuses handshakes")
			}
			fake.mutex.Lock()
			defer fake.mutex.Unlock()
			fake.handshakes++
			return fake.presented, nil
		},
		func(tls.ConnectionState) error { return nil },
	)
	if configError != nil {
		test.Fatal(configError)
	}
	countCalls := func(ctx context.Context, request any, call *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		fake.mutex.Lock()
		fake.calls[call.FullMethod]++
		fake.mutex.Unlock()
		return handler(ctx, request)
	}
	countStreams := func(service any, stream grpc.ServerStream, call *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		fake.mutex.Lock()
		fake.calls[call.FullMethod]++
		fake.mutex.Unlock()
		return handler(service, stream)
	}
	// Stopping waits for the calls that still run, so that a test may change
	// fake once it has stopped it.
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(tlsConfig)), grpc.WaitForHandlers(true),
		grpc.ChainUnaryInterceptor(countCalls), grpc.ChainStreamInterceptor(countStreams))
	if !fake.withoutVersionHandshake {
		agenthandshake.RegisterVersionHandshakeServer(server, fake)
	}
	agentprotocol.RegisterAgentServer(server, fake)
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	var stopOnce sync.Once
	stop = func() {
		stopOnce.Do(func() {
			server.Stop()
			if serveError := <-served; serveError != nil {
				test.Errorf("the fake agent's Serve: %v", serveError)
			}
		})
	}
	test.Cleanup(stop)
	return stop
}

func newKey(test *testing.T) ed25519.PrivateKey {
	test.Helper()
	_, privateKey, generateError := ed25519.GenerateKey(rand.Reader)
	if generateError != nil {
		test.Fatal(generateError)
	}
	return privateKey
}

// selfSigned returns a self-signed certificate for key, as a pending agent
// presents one.
func selfSigned(test *testing.T, key crypto.Signer) *tls.Certificate {
	test.Helper()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "pending agent"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	encoded, createError := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if createError != nil {
		test.Fatal(createError)
	}
	return &tls.Certificate{Certificate: [][]byte{encoded}, PrivateKey: key}
}

// signingRequest returns a certificate signing request signed by key.
func signingRequest(test *testing.T, key crypto.Signer) []byte {
	test.Helper()
	encoded, createError := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if createError != nil {
		test.Fatal(createError)
	}
	return encoded
}

// issueFromCA signs a certificate for key with the hub's real agent CA,
// starting from what the hub itself issues for machineID at the hub's
// clock; change adjusts the template first. It is how a test makes the
// certificates the hub never would.
func (hub *testHub) issueFromCA(test *testing.T, machineID string, key crypto.Signer, change func(template *x509.Certificate)) *tls.Certificate {
	test.Helper()
	now := hub.clock.now()
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: machineID},
		URIs:                  []*url.URL{machineName(machineID)},
		NotBefore:             now,
		NotAfter:              now.Add(agentCertificateLifetime),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	if change != nil {
		change(template)
	}
	encoded, createError := x509.CreateCertificate(rand.Reader, template, hub.agentCA.Certificate, key.Public(), hub.agentCA.Signer)
	if createError != nil {
		test.Fatal(createError)
	}
	return &tls.Certificate{Certificate: [][]byte{encoded}, PrivateKey: key}
}

// leaf parses the certificate a peer presents.
func leaf(test *testing.T, presented *tls.Certificate) *x509.Certificate {
	test.Helper()
	certificate, parseError := x509.ParseCertificate(presented.Certificate[0])
	if parseError != nil {
		test.Fatal(parseError)
	}
	return certificate
}

// tokenBytes decodes a token from the text the hub issued.
func tokenBytes(test *testing.T, tokenText string) []byte {
	test.Helper()
	token, decodeError := hex.DecodeString(tokenText)
	if decodeError != nil {
		test.Fatal(decodeError)
	}
	return token
}

// wantNoToken fails the test if text contains the token: as its hex text,
// its raw bytes or base64, or the start of any of them.
func wantNoToken(test *testing.T, where, text, tokenText string) {
	test.Helper()
	token := tokenBytes(test, tokenText)
	lowered := strings.ToLower(text)
	forms := map[string]string{
		"hex":        tokenText[:16],
		"raw bytes":  string(token[:8]),
		"base64":     base64.StdEncoding.EncodeToString(token)[:16],
		"byte list":  strings.Trim(fmt.Sprint([]int{int(token[0]), int(token[1]), int(token[2]), int(token[3]), int(token[4]), int(token[5])}), "[]"),
		"hash (hex)": hex.EncodeToString(sha256Of(token))[:16],
	}
	for form, fragment := range forms {
		if strings.Contains(lowered, strings.ToLower(fragment)) {
			test.Errorf("%s contains the token (%s): %s", where, form, text)
		}
	}
}

func sha256Of(content []byte) []byte {
	digest := sha256.Sum256(content)
	return digest[:]
}

// testModuleSettings is the set of enabled modules a test hub sends: none,
// until the test sets one.
type testModuleSettings struct {
	mutex sync.Mutex // guards the fields below
	// enabled is what every read returns, unless failure is set.
	enabled []ModuleSetting
	failure error
	// readCount counts the reads.
	readCount int
}

func (settings *testModuleSettings) ModuleSettings(context.Context, string, ModuleReport) ([]ModuleSetting, error) {
	settings.mutex.Lock()
	defer settings.mutex.Unlock()
	settings.readCount++
	if settings.failure != nil {
		return nil, settings.failure
	}
	return append([]ModuleSetting(nil), settings.enabled...), nil
}

// set makes enabled what every read returns from now on.
func (settings *testModuleSettings) set(enabled ...ModuleSetting) {
	settings.mutex.Lock()
	defer settings.mutex.Unlock()
	settings.enabled = enabled
}

// failWith makes every read fail with failure from now on; nil ends that.
func (settings *testModuleSettings) failWith(failure error) {
	settings.mutex.Lock()
	defer settings.mutex.Unlock()
	settings.failure = failure
}

// reads returns how many times the hub read the set.
func (settings *testModuleSettings) reads() int {
	settings.mutex.Lock()
	defer settings.mutex.Unlock()
	return settings.readCount
}
