package hub

import (
	"log/slog"
	"net"
	"sync"
	"time"

	"elohim/internal/hub/accounts"
)

// connectionLimits are how many connections may be open at once: from one address
// and from all of them.
type connectionLimits struct {
	addressLimit, totalLimit int
}

// hubConnectionLimits are the limits on connections to the hub (spec
// m2/accounts-and-sessions, AC 19). A browser has one connection and one more
// for the live channel of each tab, so addressLimit is enough for two people with
// 30 tabs each behind one address. The total is more than four times that,
// since one machine can have an IPv4 address and several IPv6 networks.
//
// They're this low because of memory: a connection can make the hub hold about
// 2 MiB, with as many requests as it may have, their headers and trailers at the
// limits (package httpserver), answers that the client doesn't read, and the
// 10,000 answers to PING frames that net/http queues. With every place taken that
// way, the hub peaked at about 460 MiB: by clients that fill every request's
// headers and trailers, never read the answers and leave thousands of control
// frames unanswered, and by clients that send and cancel such requests without end.
//
// Known limitation, accepted by the owner: whoever has five addresses or more
// can take all places and keep others from connecting.
var hubConnectionLimits = connectionLimits{addressLimit: 64, totalLimit: 260}

// closedWarningInterval is the least time between two warnings about closed
// connections, so that a flood of them can't also flood the log.
const closedWarningInterval = time.Minute

// limitingListener closes connections above its limits as soon as they're
// accepted, before anything is read from them or sent, and hands on the others.
// Each of those has a place until it's closed, by whoever has it by then: an
// open live channel, which has taken its connection over from the HTTP server,
// still has one. Loopback addresses have the same limits as any other.
type limitingListener struct {
	net.Listener
	limits connectionLimits
	now    func() time.Time
	logger *slog.Logger

	// mutex guards the fields below.
	mutex sync.Mutex
	// totalOpenCount is how many connections are open.
	totalOpenCount int
	// openCountByAddress has how many of them each address has, by
	// accounts.CountedAddress. An address without one isn't in it.
	openCountByAddress map[string]int
	// closedOverAddressLimit and closedOverTotalLimit count the connections
	// closed since the last warning, by the limit they were above.
	closedOverAddressLimit, closedOverTotalLimit int
	// lastWarning is when closed connections were last logged.
	lastWarning time.Time
}

// limitConnections returns listener with limits on the connections open at once.
// It logs what it closes to logger, by the time from now.
func limitConnections(listener net.Listener, limits connectionLimits, now func() time.Time, logger *slog.Logger) net.Listener {
	return &limitingListener{Listener: listener, limits: limits, now: now, logger: logger, openCountByAddress: map[string]int{}}
}

// Accept returns the next connection within the limits.
func (listener *limitingListener) Accept() (net.Conn, error) {
	for {
		connection, acceptError := listener.Listener.Accept()
		if acceptError != nil {
			return nil, acceptError
		}
		countedAddress := accounts.CountedAddress(remoteIP(connection))
		if listener.takePlace(countedAddress) {
			return &placedConnection{
				Conn: connection, freePlace: sync.OnceFunc(func() { listener.freePlace(countedAddress) }),
			}, nil
		}
		if closeError := connection.Close(); closeError != nil {
			listener.logger.Debug("closing a connection above a limit failed", "error", closeError)
		}
		listener.warnAboutClosed()
	}
}

// takePlace counts another connection of countedAddress as open, unless it's
// above a limit. Then it counts it as closed.
func (listener *limitingListener) takePlace(countedAddress string) (hasPlace bool) {
	listener.mutex.Lock()
	defer listener.mutex.Unlock()
	switch {
	// First, so that the log blames an address that is at its limit for that,
	// also while no place is left for anyone.
	case listener.openCountByAddress[countedAddress] >= listener.limits.addressLimit:
		listener.closedOverAddressLimit++
		return false
	case listener.totalOpenCount >= listener.limits.totalLimit:
		listener.closedOverTotalLimit++
		return false
	}
	listener.openCountByAddress[countedAddress]++
	listener.totalOpenCount++
	return true
}

// freePlace counts a connection of countedAddress as no longer open.
func (listener *limitingListener) freePlace(countedAddress string) {
	listener.mutex.Lock()
	defer listener.mutex.Unlock()
	listener.totalOpenCount--
	listener.openCountByAddress[countedAddress]--
	if listener.openCountByAddress[countedAddress] == 0 {
		delete(listener.openCountByAddress, countedAddress)
	}
}

// warnAboutClosed logs how many connections were closed since it last did,
// unless that was less than closedWarningInterval ago. It names the address with
// the most open connections, as one to block. The address of a closed one could be
// a victim's: whoever has all places and opens no more is never refused.
func (listener *limitingListener) warnAboutClosed() {
	listener.mutex.Lock()
	now := listener.now()
	if now.Sub(listener.lastWarning) < closedWarningInterval {
		listener.mutex.Unlock()
		return
	}
	overAddressLimit, overTotalLimit := listener.closedOverAddressLimit, listener.closedOverTotalLimit
	listener.closedOverAddressLimit, listener.closedOverTotalLimit = 0, 0
	listener.lastWarning = now
	mostConnectedAddress, mostOpenCount := "", 0
	for address, openCount := range listener.openCountByAddress {
		if openCount > mostOpenCount {
			mostConnectedAddress, mostOpenCount = address, openCount
		}
	}
	listener.mutex.Unlock()
	listener.logger.Warn("closed new connections because too many are open",
		"closed_over_address_limit", overAddressLimit, "address_limit", listener.limits.addressLimit,
		"closed_over_total_limit", overTotalLimit, "total_limit", listener.limits.totalLimit,
		"most_connected_address", mostConnectedAddress, "its_open_connections", mostOpenCount)
}

// remoteIP returns the IP address that connection came from, or "" if it has none
// (not a TCP connection).
func remoteIP(connection net.Conn) string {
	remoteAddress, isTCP := connection.RemoteAddr().(*net.TCPAddr)
	if !isTCP {
		return ""
	}
	return remoteAddress.AddrPort().Addr().String()
}

// placedConnection is a connection that has a place of a limitingListener.
type placedConnection struct {
	net.Conn
	// freePlace gives the place back. Only its first call does anything.
	freePlace func()
}

// Close closes the connection and gives its place back. It may be called more
// than once, as net/http and the live channel do.
func (connection *placedConnection) Close() error {
	defer connection.freePlace()
	return connection.Conn.Close()
}
