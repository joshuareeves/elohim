package agents

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/history"
	"elohim/internal/hub/hubkeys"
	"elohim/internal/hub/live"
	"elohim/internal/hub/machines"
	"elohim/internal/hub/screens"
	"elohim/internal/shared/agentprotocol"
	"elohim/sdk/schema"
)

const (
	// initialBackoff and maximumBackoff bound the wait between two attempts
	// to reach a machine: it starts at one second and doubles to a minute.
	initialBackoff = time.Second
	maximumBackoff = 60 * time.Second
	// backoffJitter shortens each wait by up to this fraction, so machines
	// that failed together aren't redialed together. Shortening keeps every
	// wait within the two bounds.
	backoffJitter = 0.2
)

// Config is what a Dialer is made from. Every field is required.
type Config struct {
	// MainDatabase is elohim.db, already migrated.
	MainDatabase *sql.DB
	AuditLog     *audit.Log
	// AgentCA signs the certificates of enrolling agents, and is the only
	// issuer whose certificates an agent may present.
	AgentCA *hubkeys.AgentCA
	// Identity is the key the hub proves itself with to agents.
	Identity *hubkeys.Identity
	// Now is the clock that tokens and certificates are judged by, that last
	// seen is taken from, and that agents' clocks are compared with: time.Now
	// outside tests.
	Now func() time.Time
	// LookupIP resolves a machine's registered hostname, at every attempt:
	// net.DefaultResolver.LookupNetIP for "ip" outside tests.
	LookupIP func(ctx context.Context, hostname string) ([]netip.Addr, error)
	// MetricsStore is where the agents' metric samples go. It must stay open
	// until Run has returned.
	MetricsStore history.MetricsStore
	// LivePublisher is where stored samples that are new, and the module
	// events kept, are published, for open pages. Close the live channel only
	// once Run has returned.
	LivePublisher live.Publisher
	// ModuleSettings is where the set of enabled modules to send each
	// machine's agent is read.
	ModuleSettings ModuleSettingsSource
	// ScreenValidator checks the panels that agents' modules declare.
	ScreenValidator *screens.Validator
	Logger          *slog.Logger
}

// Dialer keeps the hub connected to the agents of registered machines. It
// dials every machine that should be dialed, enrolls an agent that presents
// its machine's token, and accepts from an enrolled agent only its machine's
// current certificate. The first call on every connection asks which protocol
// version the agent speaks, and an agent that speaks none the hub does is
// asked nothing more. On a connection with the current certificate it stores
// the agent's report of itself and sends heartbeats, which decide whether the
// machine is up, stores the metrics the agent streams to it while it is,
// publishing the new ones on the live channel, tells the agent to update when
// that is requested and records what becomes of it, and has the agent renew its
// certificate at two-thirds of its lifetime; once the certificate has expired, a
// connection is used only to renew it. While a machine is up it keeps the
// report of its agent's modules, sends the agent the set of enabled modules,
// runs capability calls and keeps the latest module events (keepModules). When a machine's address or port changes,
// the dialer closes its connection and dials the new one (attemptUntilMoved).
// Make one with NewDialer, queue the registered machines with WakeAll, and call
// Run once.
//
// It is the machines.Dialer the registry is given: Wake, Connections,
// MetricCounts, MetricTimes and SendUpdate are safe to call from any goroutine
// at any time, and never block. So are SendModules, ModuleReport and
// ModuleEvents; RunCapability waits for the agent.
type Dialer struct {
	mainDatabase   *sql.DB
	auditLog       *audit.Log
	agentCA        *hubkeys.AgentCA
	agentCARoots   *x509.CertPool
	hubCertificate *tls.Certificate
	now            func() time.Time
	lookupIP       func(ctx context.Context, hostname string) ([]netip.Addr, error)
	metricsStore   history.MetricsStore
	livePublisher  live.Publisher
	moduleSettings ModuleSettingsSource
	logger         *slog.Logger
	// checkModule checks one module of an agent's DescribeModules answer:
	// checkModuleDescription with the hub's screen validator, which tests
	// replace to choose how long a check takes.
	checkModule func(module *agentprotocol.ModuleDescription) (checked ReportedModule, isValid bool)
	// checkResult checks a capability's result: checkCapabilityResult, which
	// tests replace to choose how long a check takes.
	checkResult func(output []byte, capability schema.Capability) (json.RawMessage, error)
	// moduleCheckTurn and resultCheckTurn are full while checkModule and
	// checkResult run, for any machine (runInTurn). They are two so that a
	// user's call doesn't wait behind descriptions.
	moduleCheckTurn, resultCheckTurn chan struct{}
	// startWait starts the wait between two attempts: time.NewTimer, which
	// tests replace to see each wait and to end it at once.
	startWait func(delay time.Duration) *time.Timer
	// startHeartbeats starts the ticks at which a connection's heartbeats
	// after the first are sent, and returns them with what stops them:
	// startTicker, which tests replace to send each heartbeat themselves.
	startHeartbeats func(interval time.Duration) (ticks <-chan time.Time, stop func())
	// heartbeatTimeout is how long each heartbeat may take: the constant of
	// that name, which tests shorten.
	heartbeatTimeout time.Duration
	// versionCallTimeout is how long the version handshake may take: the
	// constant of that name, which tests shorten.
	versionCallTimeout time.Duration
	// renewalCallTimeout is how long each of the two renewal RPCs may take:
	// the constant of that name, which tests shorten.
	renewalCallTimeout time.Duration
	// startCertificateWait starts the wait until a held connection next has
	// to act on its agent's certificate, to renew it or to close at its
	// expiry: time.NewTimer, which tests replace to end each wait
	// themselves. When a wait ends the hub's clock decides what is due.
	startCertificateWait func(delay time.Duration) *time.Timer
	// startStreamWait starts the wait before a connection's next metric
	// stream: time.NewTimer, which tests replace.
	startStreamWait func(delay time.Duration) *time.Timer
	// startDescribeTicks starts the ticks at which a connection asks its
	// agent for its modules again: startTicker, which tests replace.
	startDescribeTicks func(interval time.Duration) (ticks <-chan time.Time, stop func())
	// startEventStreamWait starts the wait before a connection's next module
	// event stream: time.NewTimer, which tests replace.
	startEventStreamWait func(delay time.Duration) *time.Timer
	// moduleEventSequence is the ID of the module event kept last, of any
	// machine.
	moduleEventSequence atomic.Uint64

	// metricCounters counts the metrics that weren't stored. It has a lock
	// of its own.
	metricCounters *metricCounters
	// samplePublisher publishes the samples that were stored. It has a lock of
	// its own.
	samplePublisher *samplePublisher

	// wakeSignal tells Run that pendingWakes isn't empty. It holds one
	// signal at most, so sending never blocks.
	wakeSignal chan struct{}

	// mutex guards pendingWakes, connections, metricTimes, rejectionMemories,
	// incompatibleMemories, updateMailboxes and machineModules.
	mutex sync.Mutex
	// pendingWakes are the machines woken since Run last looked.
	pendingWakes map[string]struct{}
	// connections is what the dialer last saw of each machine it dials, and
	// where. A machine it doesn't dial has no entry.
	connections map[string]machines.Connection
	// metricTimes has an entry for each machine that came up since the dialer
	// was made.
	metricTimes map[string]machines.MetricTimes
	// rejectionMemories is what is remembered of each machine's rejected
	// certificates, by machine ID. What an entry points to is used only by the
	// machine's one goroutine, without the lock.
	rejectionMemories map[string]*rejectionMemories
	// incompatibleMemories is what is remembered of each machine's
	// incompatible answers, by machine ID. What an entry points to is used
	// only by the machine's one goroutine, without the lock.
	incompatibleMemories map[string]*incompatibleMemory
	// updateMailboxes hold, by machine ID, the update that was requested and
	// that the machine's goroutine hasn't taken yet. Each has a lock of its
	// own for what is in it.
	updateMailboxes map[string]*updateMailbox
	// machineModules is what is known of each machine's modules, by machine
	// ID. Each has a lock of its own for what is in it.
	machineModules map[string]*machineModules
}

// NewDialer returns a dialer for config. It builds the certificate the hub
// presents to agents from the identity key, and does nothing else until
// Run.
func NewDialer(config Config) (*Dialer, error) {
	hubCertificate, certificateError := newHubCertificate(config.Identity)
	if certificateError != nil {
		return nil, certificateError
	}
	agentCARoots := x509.NewCertPool()
	agentCARoots.AddCert(config.AgentCA.Certificate)
	return &Dialer{
		mainDatabase: config.MainDatabase, auditLog: config.AuditLog, agentCA: config.AgentCA, agentCARoots: agentCARoots,
		hubCertificate: hubCertificate, now: config.Now, lookupIP: config.LookupIP, metricsStore: config.MetricsStore,
		livePublisher: config.LivePublisher, moduleSettings: config.ModuleSettings,
		logger: config.Logger,
		checkModule: func(module *agentprotocol.ModuleDescription) (ReportedModule, bool) {
			return checkModuleDescription(module, config.ScreenValidator)
		},
		checkResult:     checkCapabilityResult,
		moduleCheckTurn: make(chan struct{}, 1), resultCheckTurn: make(chan struct{}, 1),
		startWait:       time.NewTimer,
		startHeartbeats: startTicker, heartbeatTimeout: heartbeatTimeout,
		versionCallTimeout:   versionCallTimeout,
		renewalCallTimeout:   renewalCallTimeout,
		startCertificateWait: time.NewTimer,
		startStreamWait:      time.NewTimer,
		startDescribeTicks:   startTicker,
		startEventStreamWait: time.NewTimer,
		metricCounters:       newMetricCounters(),
		samplePublisher:      newSamplePublisher(config.LivePublisher),
		wakeSignal:           make(chan struct{}, 1),
		pendingWakes:         map[string]struct{}{},
		connections:          map[string]machines.Connection{},
		metricTimes:          map[string]machines.MetricTimes{},
		rejectionMemories:    map[string]*rejectionMemories{},
		incompatibleMemories: map[string]*incompatibleMemory{},
		updateMailboxes:      map[string]*updateMailbox{},
		machineModules:       map[string]*machineModules{},
	}, nil
}

// Wake has the dialer look at a machine again now: it starts dialing one it
// wasn't dialing, redials at once one it was waiting to retry, and dials one
// whose address or port has changed at the new one, with whatever it was doing
// at the old one ended. The registry calls it after registering a machine,
// issuing a token or changing an address, once that is committed. A
// machine that shouldn't be dialed isn't: the dialer reads its record before
// every attempt. Before Run is called the machine is only queued.
func (dialer *Dialer) Wake(machineID string) {
	dialer.mutex.Lock()
	dialer.pendingWakes[machineID] = struct{}{}
	dialer.mutex.Unlock()
	select {
	case dialer.wakeSignal <- struct{}{}:
	default:
		// A signal is already waiting, and Run takes every queued machine
		// when it gets it.
	}
}

// WakeAll queues every registered machine, as Wake does. Call it at start,
// before Run, so machines registered in an earlier run are dialed again. It
// returns an error only if the machines can't be read.
func (dialer *Dialer) WakeAll(ctx context.Context) error {
	ids, listError := machineIDs(ctx, dialer.mainDatabase)
	if listError != nil {
		return listError
	}
	for _, id := range ids {
		dialer.Wake(id)
	}
	return nil
}

// Connections returns what the dialer last saw of every machine, as one
// snapshot taken under its lock: a machine it doesn't dial or hasn't reached
// isn't in it. The map is a copy, the caller's to keep. Each status is set
// only after the writes of the rows that lead to it, so rows read after the
// snapshot hold everything its statuses claim, except a report or last
// seen that wasn't stored (logged): the machine comes up without it. The one
// exception is ConnectionEstablished at a certificate's first presentation,
// which is set before that is stored (attempt).
func (dialer *Dialer) Connections() map[string]machines.Connection {
	dialer.mutex.Lock()
	defer dialer.mutex.Unlock()
	return maps.Clone(dialer.connections)
}

// MetricCounts returns what the dialer hasn't stored of every machine's
// metrics since it was made, as one snapshot. A machine whose samples were
// all stored isn't in it. The maps are copies, the caller's to keep.
func (dialer *Dialer) MetricCounts() map[string]machines.MetricCounts {
	return dialer.metricCounters.snapshot()
}

// MetricTimes returns since when every machine is up on the connection the
// dialer holds, and when the dialer last stored metrics of it, as one snapshot.
// A machine that never came up isn't in it. The map is a copy, the caller's to
// keep.
func (dialer *Dialer) MetricTimes() map[string]machines.MetricTimes {
	dialer.mutex.Lock()
	defer dialer.mutex.Unlock()
	return maps.Clone(dialer.metricTimes)
}

// recordStoredSample records that a sample of the machine was stored just now.
func (dialer *Dialer) recordStoredSample(machineID string) {
	storedAt := dialer.now()
	dialer.mutex.Lock()
	defer dialer.mutex.Unlock()
	times := dialer.metricTimes[machineID]
	times.SampleStoredAt = storedAt
	dialer.metricTimes[machineID] = times
}

// setConnection records what the dialer saw of a machine, and with
// ConnectionUp that it came up just now. The status counts only as long as the
// machine has the address and port in machine (machines.Connection). Call it only
// after the writes of the rows that lead to the status (the report, last
// seen, the certificate presented or promoted, a token rejected), so a
// listing never shows a status before them (machines.Registry.List). The
// rule is about order: a report or last seen that wasn't stored is logged
// and doesn't hold the status back. The one exception is
// ConnectionEstablished at a certificate's first presentation (attempt): it
// counts for nothing until that is stored.
func (dialer *Dialer) setConnection(machine machineFacts, status machines.ConnectionStatus) {
	dialer.recordConnection(machine, status, machines.RejectionUnexplained)
}

// setRejected is setConnection for a certificate that was refused, with what
// is known of why.
func (dialer *Dialer) setRejected(machine machineFacts, cause machines.RejectionCause) {
	dialer.recordConnection(machine, machines.ConnectionCertificateRejected, cause)
}

// recordConnection is for setConnection and setRejected only.
func (dialer *Dialer) recordConnection(machine machineFacts, status machines.ConnectionStatus, cause machines.RejectionCause) {
	var upSince time.Time
	if status == machines.ConnectionUp {
		upSince = dialer.now()
	}
	dialer.mutex.Lock()
	defer dialer.mutex.Unlock()
	if times, found := dialer.metricTimes[machine.id]; found || !upSince.IsZero() {
		times.UpSince = upSince
		dialer.metricTimes[machine.id] = times
	}
	if status == machines.ConnectionNone {
		delete(dialer.connections, machine.id)
		return
	}
	dialer.connections[machine.id] = machines.Connection{Status: status, RejectionCause: cause, Address: machine.address, Port: machine.port}
}

// takePendingWakes returns the machines woken since it was last called.
func (dialer *Dialer) takePendingWakes() map[string]struct{} {
	dialer.mutex.Lock()
	defer dialer.mutex.Unlock()
	woken := dialer.pendingWakes
	dialer.pendingWakes = map[string]struct{}{}
	return woken
}

// Run dials machines until ctx is cancelled, then closes every connection,
// waits for its goroutines and returns. Call it once.
//
// Each machine that is woken gets a goroutine of its own, which dials it
// for as long as it should be dialed and then ends; a later Wake starts
// another. Failures are logged, never returned: the dialer keeps trying.
func (dialer *Dialer) Run(ctx context.Context) {
	// wakeByMachine holds, for each machine with a running goroutine, the
	// channel that ends its wait. Only this goroutine touches it.
	wakeByMachine := map[string]chan struct{}{}
	finished := make(chan string)
	var machineLoops sync.WaitGroup
	startLoop := func(machineID string) {
		wake := make(chan struct{}, 1)
		wakeByMachine[machineID] = wake
		machineLoops.Go(func() {
			dialer.dialMachine(ctx, machineID, wake)
			select {
			case finished <- machineID:
			case <-ctx.Done():
			}
		})
	}

	for {
		select {
		case <-ctx.Done():
			machineLoops.Wait()
			return
		case <-dialer.wakeSignal:
			for machineID := range dialer.takePendingWakes() {
				wake, running := wakeByMachine[machineID]
				if !running {
					startLoop(machineID)
					continue
				}
				select {
				case wake <- struct{}{}:
				default:
					// It already has a wake-up it hasn't taken.
				}
			}
		case machineID := <-finished:
			wake := wakeByMachine[machineID]
			delete(wakeByMachine, machineID)
			select {
			case <-wake:
				// Woken after it decided to stop: its record changed since
				// it last read it, so it starts again.
				startLoop(machineID)
			default:
			}
		}
	}
}

// dialMachine dials one machine until it shouldn't be dialed any more or
// ctx is cancelled. It reads the machine's record before every attempt, so
// whatever changed since the last one counts.
//
// After a failed attempt it waits, from one second doubling to a minute,
// with jitter; a wake-up ends the wait and starts the backoff over. After an
// attempt that ended because the machine's address or port changed it dials
// the new one at once, and the backoff starts over. After
// an enrollment or a renewal, delivered or not, and after closing a
// connection whose certificate expired, it redials at once; the backoff is
// then left as it was, unless the connection it closed had stayed up. The
// backoff starts over only after a connection that stayed up
// for at least a heartbeat interval after its first answered heartbeat: one
// that completed its handshake and answered none, or answered and dropped
// sooner, is a failed attempt like any other.
func (dialer *Dialer) dialMachine(ctx context.Context, machineID string, wake chan struct{}) {
	logger := dialer.logger.With("machine", machineID)
	// Whatever this goroutine saw is forgotten when it stops dialing.
	defer dialer.setConnection(machineFacts{id: machineID}, machines.ConnectionNone)
	backoff := initialBackoff
	memory := machineMemory{
		metrics: newMetricMemory(), rejections: dialer.rejectionMemoriesOf(machineID), incompatible: dialer.incompatibleMemoryOf(machineID),
	}
	mailbox := dialer.updateMailboxOf(machineID)
	for ctx.Err() == nil {
		dialer.prepareUpdate(ctx, machineID, &memory.update, logger)
		result := attemptFailed
		machine, found, loadError := loadMachine(ctx, dialer.mainDatabase, machineID)
		if found {
			dialer.noticeAddress(machine, memory.rejections)
		}
		switch {
		case loadError != nil:
			if ctx.Err() == nil {
				logger.Error("reading the machine to dial failed", "error", loadError)
			}
		case !found || !machine.dialed(dialer.now()):
			if !found {
				dialer.forgetModules(machineID)
			}
			logger.Debug("not dialing: the machine has no certificate and no usable token, or isn't registered")
			return
		default:
			result = dialer.attemptUntilMoved(ctx, machine, &memory, wake)
		}
		switch result {
		case attemptEnrolled, attemptUndelivered, attemptRenewed, attemptCertificateExpired:
			continue
		case attemptRenewedAfterStayingUp, attemptCertificateExpiredAfterStayingUp, attemptAddressChanged:
			backoff = initialBackoff
			continue
		case attemptDisconnected:
			backoff = initialBackoff
		case attemptFailed:
		}

		wait := dialer.startWait(jittered(backoff))
	waitToRedial:
		for {
			select {
			case <-ctx.Done():
				wait.Stop()
				return
			case <-mailbox.orderSignal:
				if order, found := mailbox.take(); found {
					// The machine went down just as the update was requested.
					dialer.refuseUndeliverable(ctx, machineID, order, &memory.update, logger)
				}
			case <-wake:
				wait.Stop()
				backoff = initialBackoff
				break waitToRedial
			case <-wait.C:
				backoff = min(2*backoff, maximumBackoff)
				break waitToRedial
			}
		}
	}
}

// attemptUntilMoved makes an attempt to reach the machine (attempt), and has it
// end early if the machine's address or port changes meanwhile, with the result
// attemptAddressChanged. So it does if the record can't be read to tell, with
// errAddressUnknown as the cause of the cancelled context instead of
// errAddressChanged. It returns once nothing of the attempt runs any more.
//
// During the attempt it takes the machine's wake-ups and reads the record after
// each. No change is missed: it's committed before the wake-up for it, and one
// that comes before the attempt, or while the record is being read, stays in
// wake until it's taken, which is followed by another read. A wake-up for
// anything else goes back into wake, so that it still ends the wait after the
// attempt, as a new token needs.
func (dialer *Dialer) attemptUntilMoved(
	ctx context.Context, machine machineFacts, memory *machineMemory, wake chan struct{},
) attemptResult {
	logger := dialer.logger.With("machine", machine.id)
	attemptContext, endAttempt := context.WithCancelCause(ctx)
	defer endAttempt(nil)
	wasWoken := false
	var watcher sync.WaitGroup
	watcher.Go(func() {
		for {
			select {
			case <-attemptContext.Done():
				return
			case <-wake:
			}
			wasWoken = true
			isThere, checkError := isAtDialedAddress(attemptContext, dialer.mainDatabase, machine)
			if attemptContext.Err() != nil {
				return
			}
			if checkError != nil {
				// The address may have changed. Dialing again reads the
				// record again, and tries until that works.
				logger.Error("checking the machine's address failed: dialing again", "error", checkError)
				endAttempt(errAddressUnknown)
				return
			}
			if !isThere {
				logger.Info("the machine isn't at the dialed address any more")
				endAttempt(errAddressChanged)
				return
			}
		}
	})
	result := dialer.attempt(ctx, attemptContext, machine, memory)
	endAttempt(nil)
	watcher.Wait()
	endCause := context.Cause(attemptContext)
	if errors.Is(endCause, errAddressChanged) || errors.Is(endCause, errAddressUnknown) {
		return attemptAddressChanged
	}
	if wasWoken {
		select {
		case wake <- struct{}{}:
		default:
			// Another has come since.
		}
	}
	return result
}

// jittered returns delay shortened by up to backoffJitter of itself, and
// never below initialBackoff. The randomness isn't security-relevant;
// crypto/rand is used because it needs no seeding and no exception from the
// linters.
func jittered(delay time.Duration) time.Duration {
	var randomBytes [8]byte
	// crypto/rand.Read never returns an error: it crashes the program
	// instead (Go 1.24 and later).
	_, _ = rand.Read(randomBytes[:])
	// The top 53 bits make a float64 in [0, 1) with every value equally
	// likely.
	fraction := float64(binary.LittleEndian.Uint64(randomBytes[:])>>11) / (1 << 53)
	return max(initialBackoff, time.Duration(float64(delay)*(1-backoffJitter*fraction)))
}
