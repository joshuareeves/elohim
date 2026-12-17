package agent

import (
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"time"
)

// The limits on connection attempts (spec m1/agent-enrollment, AC 11).
// Attempts over either are closed before the TLS handshake starts, so they
// cost the agent no cryptography.
const (
	// rateLimitWindow is the period the limits count over.
	rateLimitWindow = time.Minute
	// maximumAttemptsPerSource is how many attempts one source address may
	// make within the window.
	maximumAttemptsPerSource = 10
	// maximumAttemptsOverall is how many attempts all sources together may
	// make within the window. Known limitation: any host that can reach the
	// port can use them up and keep the hub out, which shows the machine as
	// down. The agent can't tell the hub from anyone else before the
	// handshake, so it can't exempt it.
	maximumAttemptsOverall = 60
	// closedSummaryInterval is the least time between two log lines about
	// closed attempts, so a flood can't also flood the log.
	closedSummaryInterval = time.Minute
)

// admission is one admitted connection attempt.
type admission struct {
	source netip.Addr
	at     time.Time
}

// RateLimiter decides which connection attempts the agent's listener
// admits: at most 10 a minute from one source address and 60 a minute
// overall, each over a sliding minute. Only admitted attempts count, so an
// attempt that was closed doesn't extend anyone's wait, and the limiter
// never remembers more than 60 attempts however many arrive.
//
// It is safe for concurrent use.
type RateLimiter struct {
	now func() time.Time

	// mutex guards every field below.
	mutex sync.Mutex
	// admissions are the admitted attempts within the window, oldest first.
	admissions []admission
	// closedSinceSummary counts the refused attempts not yet reported.
	closedSinceSummary int
	// lastSummary is when refused attempts were last reported.
	lastSummary time.Time
}

// NewRateLimiter returns a limiter with the spec's limits that reads the
// time from now: time.Now in the agent. A test that makes more connections
// than the limits allow passes a clock that it advances; no limiter is
// without limits.
func NewRateLimiter(now func() time.Time) *RateLimiter {
	return &RateLimiter{now: now, admissions: make([]admission, 0, maximumAttemptsOverall)}
}

// Admit reports whether a connection attempt from source is within both
// limits, and records it if so. source is the peer's exact IP address,
// unmapped and without a zone.
//
// closedToReport is how many refused attempts to report in the log now: 0
// unless this attempt was refused and none were reported within the last
// minute. It counts every refusal since the last report, this one included.
func (limiter *RateLimiter) Admit(source netip.Addr) (admitted bool, closedToReport int) {
	limiter.mutex.Lock()
	defer limiter.mutex.Unlock()
	// Read under the lock, so admissions are recorded in time order.
	now := limiter.now()

	expired := 0
	fromSource := 0
	for _, earlier := range limiter.admissions {
		if now.Sub(earlier.at) >= rateLimitWindow {
			expired++
		} else if earlier.source == source {
			fromSource++
		}
	}
	// Oldest first, so the expired ones are the first ones.
	limiter.admissions = append(limiter.admissions[:0], limiter.admissions[expired:]...)

	if len(limiter.admissions) < maximumAttemptsOverall && fromSource < maximumAttemptsPerSource {
		limiter.admissions = append(limiter.admissions, admission{source: source, at: now})
		return true, 0
	}
	limiter.closedSinceSummary++
	if now.Sub(limiter.lastSummary) < closedSummaryInterval {
		return false, 0
	}
	closedToReport = limiter.closedSinceSummary
	limiter.closedSinceSummary = 0
	limiter.lastSummary = now
	return false, closedToReport
}

// sourceAddress is the address the limits count by: the peer's exact IP,
// with an IPv4-mapped IPv6 address unmapped and the zone dropped, so one
// host is one source however it reached the listener. A peer with no IP
// address (not a TCP connection) gets the zero address, which all such
// peers share.
func sourceAddress(remote net.Addr) netip.Addr {
	tcpAddress, isTCP := remote.(*net.TCPAddr)
	if !isTCP {
		return netip.Addr{}
	}
	return tcpAddress.AddrPort().Addr().Unmap().WithZone("")
}

// limitingListener closes connections over the limiter's limits as soon as
// they're accepted, before anything is read from them, and hands on only
// the admitted ones.
type limitingListener struct {
	net.Listener
	limiter *RateLimiter
	logger  *slog.Logger
}

// Accept returns the next admitted connection.
func (listener *limitingListener) Accept() (net.Conn, error) {
	for {
		connection, acceptError := listener.Listener.Accept()
		if acceptError != nil {
			return nil, acceptError
		}
		admitted, closedToReport := listener.limiter.Admit(sourceAddress(connection.RemoteAddr()))
		if admitted {
			return connection, nil
		}
		if closeError := connection.Close(); closeError != nil {
			listener.logger.Debug("closing a connection over the rate limit failed", "error", closeError)
		}
		if closedToReport > 0 {
			listener.logger.Warn("closed connection attempts over the rate limit before the TLS handshake",
				"closedAttempts", closedToReport, "maximumPerSourcePerMinute", maximumAttemptsPerSource, "maximumOverallPerMinute", maximumAttemptsOverall)
		}
	}
}
