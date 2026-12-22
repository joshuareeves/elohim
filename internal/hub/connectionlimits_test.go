package hub

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// Tests for spec m2/accounts-and-sessions, task i: the limits on open
// connections. AC numbers refer to it.

// fakeConnection is a connection from an address, which counts how often it's
// closed.
type fakeConnection struct {
	net.Conn      // nil: nothing may read or write
	remoteAddress net.Addr
	closeCount    int
}

func (connection *fakeConnection) RemoteAddr() net.Addr { // nosemgrep: elohim-no-abbreviations -- net.Conn names it
	return connection.remoteAddress
}

func (connection *fakeConnection) Close() error {
	connection.closeCount++
	return nil
}

// errNoMoreConnections is what fakeListener returns when nobody is waiting.
var errNoMoreConnections = errors.New("no more connections")

// fakeListener accepts the connections in waitingConnections, in that order.
type fakeListener struct {
	net.Listener
	waitingConnections []net.Conn
}

func (listener *fakeListener) Accept() (net.Conn, error) {
	if len(listener.waitingConnections) == 0 {
		return nil, errNoMoreConnections
	}
	connection := listener.waitingConnections[0]
	listener.waitingConnections = listener.waitingConnections[1:]
	return connection, nil
}

// listenerHarness is a limitingListener on a fakeListener, with a clock and a log
// of the test's own.
type listenerHarness struct {
	net.Listener
	innerListener *fakeListener
	currentTime   time.Time
	logs          bytes.Buffer
}

func newListenerHarness(limits connectionLimits) *listenerHarness {
	harness := &listenerHarness{innerListener: &fakeListener{}, currentTime: time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)}
	harness.Listener = limitConnections(harness.innerListener, limits,
		func() time.Time { return harness.currentTime }, slog.New(slog.NewJSONHandler(&harness.logs, nil)))
	return harness
}

// connect makes a connection from an IP address, and returns what the listener
// handed on, or nil if it closed the connection instead.
func (harness *listenerHarness) connect(test *testing.T, address string) net.Conn {
	test.Helper()
	remoteAddress := net.TCPAddrFromAddrPort(netip.AddrPortFrom(netip.MustParseAddr(address), 50000))
	connection := &fakeConnection{remoteAddress: remoteAddress}
	harness.innerListener.waitingConnections = append(harness.innerListener.waitingConnections, connection)
	acceptedConnection, acceptError := harness.Accept()
	switch {
	case acceptError == nil && connection.closeCount == 0:
		return acceptedConnection
	case errors.Is(acceptError, errNoMoreConnections) && connection.closeCount == 1:
		return nil
	}
	test.Fatalf("the connection from %s was closed %d times and Accept returned the error %v", address, connection.closeCount, acceptError)
	return nil
}

// checkConnects connects from address and checks whether that is within the
// limits. It returns the connection if it is.
func (harness *listenerHarness) checkConnects(test *testing.T, occasion, address string, wantAccepted bool) net.Conn {
	test.Helper()
	connection := harness.connect(test, address)
	if isAccepted := connection != nil; isAccepted != wantAccepted {
		test.Fatalf("%s: a connection from %s was accepted: %v, want %v", occasion, address, isAccepted, wantAccepted)
	}
	return connection
}

// closeConnection closes a connection that the listener handed on.
func closeConnection(test *testing.T, connection net.Conn) {
	test.Helper()
	if closeError := connection.Close(); closeError != nil {
		test.Error(closeError)
	}
}

// AC-19: an address has a limit of its own, another address isn't affected by
// it, and closing a connection lets another in.
func TestAnAddressHasALimitedNumberOfConnections(test *testing.T) {
	harness := newListenerHarness(connectionLimits{addressLimit: 2, totalLimit: 100})
	firstConnection := harness.checkConnects(test, "the first", "192.0.2.7", true)
	harness.checkConnects(test, "the second", "192.0.2.7", true)
	harness.checkConnects(test, "the third", "192.0.2.7", false)
	harness.checkConnects(test, "another address", "192.0.2.8", true)
	closeConnection(test, firstConnection)
	harness.checkConnects(test, "after one was closed", "192.0.2.7", true)
	harness.checkConnects(test, "at the limit again", "192.0.2.7", false)
}

// AC-19: all addresses together have a limit, also for one that has no
// connection yet.
func TestAllAddressesHaveALimitedNumberOfConnections(test *testing.T) {
	harness := newListenerHarness(connectionLimits{addressLimit: 2, totalLimit: 3})
	firstConnection := harness.checkConnects(test, "the first", "192.0.2.7", true)
	harness.checkConnects(test, "the second", "192.0.2.7", true)
	harness.checkConnects(test, "the third", "192.0.2.8", true)
	harness.checkConnects(test, "the fourth", "192.0.2.9", false)
	closeConnection(test, firstConnection)
	harness.checkConnects(test, "after one was closed", "192.0.2.9", true)
	harness.checkConnects(test, "at the limit again", "192.0.2.10", false)
}

// AC-19: addresses are counted as for sign-ins: a /64 network of IPv6 as one,
// and an IPv4 address in IPv6 form, as a listener for both names it, as IPv4.
func TestConnectionsCountPerNetworkForIPv6(test *testing.T) {
	for _, testCase := range []struct {
		firstAddress, secondAddress string
		wantShared                  bool
	}{
		{"2001:db8:0:1::1", "2001:db8:0:1:ffff:ffff:ffff:ffff", true},
		{"2001:db8:0:1::1", "2001:db8:0:2::1", false},
		{"::ffff:192.0.2.7", "192.0.2.7", true},
		{"::ffff:192.0.2.7", "::ffff:192.0.2.8", false},
		{"fe80::1%eth0", "fe80::2%eth0", true},
	} {
		harness := newListenerHarness(connectionLimits{addressLimit: 1, totalLimit: 100})
		harness.checkConnects(test, "the first", testCase.firstAddress, true)
		harness.checkConnects(test, fmt.Sprintf("after one from %s", testCase.firstAddress), testCase.secondAddress, !testCase.wantShared)
	}
}

// AC-19: loopback addresses have the same limits as any other.
func TestLoopbackIsNotExempt(test *testing.T) {
	for _, address := range []string{"127.0.0.1", "::1"} {
		harness := newListenerHarness(connectionLimits{addressLimit: 1, totalLimit: 100})
		harness.checkConnects(test, "the first", address, true)
		harness.checkConnects(test, "the second", address, false)
	}
}

// AC-19: a connection that is closed twice gives back one place, not two.
func TestClosingAConnectionTwiceFreesOnePlace(test *testing.T) {
	harness := newListenerHarness(connectionLimits{addressLimit: 2, totalLimit: 2})
	firstConnection := harness.checkConnects(test, "the first", "192.0.2.7", true)
	harness.checkConnects(test, "the second", "192.0.2.7", true)
	closeConnection(test, firstConnection)
	closeConnection(test, firstConnection)
	harness.checkConnects(test, "after one was closed twice", "192.0.2.7", true)
	harness.checkConnects(test, "at the address's limit again", "192.0.2.7", false)
	harness.checkConnects(test, "at the total limit again", "192.0.2.8", false)
}

// AC-19: a connection that was closed for being above a limit doesn't have a
// place, so however many there were, the first free place can be taken. Nor is an
// address remembered once it has no connection.
func TestAClosedConnectionTakesNoPlace(test *testing.T) {
	harness := newListenerHarness(connectionLimits{addressLimit: 1, totalLimit: 2})
	firstConnection := harness.checkConnects(test, "the first", "192.0.2.7", true)
	secondConnection := harness.checkConnects(test, "the second", "192.0.2.8", true)
	for range 10 {
		harness.checkConnects(test, "above the address's limit", "192.0.2.7", false)
		harness.checkConnects(test, "above the total limit", "192.0.2.9", false)
	}
	closeConnection(test, firstConnection)
	thirdConnection := harness.checkConnects(test, "after one was closed", "192.0.2.9", true)
	closeConnection(test, secondConnection)
	closeConnection(test, thirdConnection)
	innerLimits := harness.Listener.(*limitingListener)
	if innerLimits.totalOpenCount != 0 || len(innerLimits.openCountByAddress) != 0 {
		test.Errorf("with every connection closed, %d are counted, and by address %v; want none", innerLimits.totalOpenCount, innerLimits.openCountByAddress)
	}
}

const closedWarning = "closed new connections because too many are open"

// AC-19: the first closed connection is logged at once, and later ones at most
// once a minute, with how many there were for each limit, and the address with the
// most open connections, with their number.
func TestClosedConnectionsAreLoggedOnceAMinute(test *testing.T) {
	harness := newListenerHarness(connectionLimits{addressLimit: 2, totalLimit: 3})
	checkWarnings := func(occasion string, wantWarnings ...string) {
		test.Helper()
		var warnings []string
		if harness.logs.Len() > 0 {
			for _, entry := range logEntries(test, harness.logs.String()) {
				if entry["msg"] != closedWarning || entry["level"] != "WARN" || entry["address_limit"] != 2.0 || entry["total_limit"] != 3.0 {
					test.Errorf("%s: logged %v, want the warning about closed connections with both limits", occasion, entry)
				}
				warnings = append(warnings, fmt.Sprintf("%v over the address's, %v over the total, %v has %v",
					entry["closed_over_address_limit"], entry["closed_over_total_limit"], entry["most_connected_address"], entry["its_open_connections"]))
			}
		}
		harness.logs.Reset()
		if fmt.Sprint(warnings) != fmt.Sprint(wantWarnings) {
			test.Errorf("%s: logged %q, want %q", occasion, warnings, wantWarnings)
		}
	}

	firstConnection := harness.connect(test, "192.0.2.7")
	secondConnection := harness.connect(test, "192.0.2.7")
	harness.connect(test, "2001:db8::1")
	checkWarnings("below the limits")
	harness.connect(test, "192.0.2.7")
	checkWarnings("the first one closed", "1 over the address's, 0 over the total, 192.0.2.7 has 2")
	harness.connect(test, "192.0.2.7")
	harness.connect(test, "192.0.2.8")
	harness.connect(test, "192.0.2.9")
	harness.currentTime = harness.currentTime.Add(time.Minute - time.Nanosecond)
	harness.connect(test, "192.0.2.10")
	checkWarnings("within a minute")
	harness.currentTime = harness.currentTime.Add(time.Nanosecond)
	harness.connect(test, "192.0.2.10")
	checkWarnings("a minute later", "1 over the address's, 4 over the total, 192.0.2.7 has 2")
	closeConnection(test, firstConnection)
	closeConnection(test, secondConnection)
	harness.connect(test, "2001:db8::2")
	harness.connect(test, "192.0.2.8")
	harness.currentTime = harness.currentTime.Add(time.Minute)
	harness.connect(test, "192.0.2.9")
	checkWarnings("another minute later, with other connections", "0 over the address's, 1 over the total, 2001:db8::/64 has 2")
}

// AC-19: whoever holds the places and opens no more is never refused, so the
// warning names that address and not the refused one, a victim's.
func TestTheWarningNamesWhoHoldsThePlaces(test *testing.T) {
	const attacker, otherUser, victim = "192.0.2.66", "192.0.2.7", "192.0.2.8"
	harness := newListenerHarness(connectionLimits{addressLimit: 10, totalLimit: 10})
	harness.checkConnects(test, "the first", otherUser, true)
	for range 9 {
		harness.checkConnects(test, "the attacker's", attacker, true)
	}
	harness.checkConnects(test, "with every place taken", victim, false)

	entry, isLogged := findLogEntry(test, harness.logs.String(), closedWarning)
	if !isLogged || entry["most_connected_address"] != attacker || entry["its_open_connections"] != 9.0 {
		test.Errorf("logged %v, want a warning that %s has 9 connections", entry, attacker)
	}
	if strings.Contains(harness.logs.String(), victim) {
		test.Errorf("logged %s, want nothing about the refused address %s", harness.logs.String(), victim)
	}
}

// connectionTestTimeout bounds one connection of the tests below. It's shorter
// than the 10 seconds after which the hub closes a connection that sends nothing,
// so that this doesn't pass for the limit.
const connectionTestTimeout = 5 * time.Second

// connectFrom connects to the hub from a loopback address.
func connectFrom(test *testing.T, hubAddress, sourceAddress string) net.Conn {
	test.Helper()
	dialer := net.Dialer{
		LocalAddr: net.TCPAddrFromAddrPort(netip.AddrPortFrom(netip.MustParseAddr(sourceAddress), 0)),
		Control:   refuseOtherMachines, Timeout: connectionTestTimeout,
	}
	connection, dialError := dialer.DialContext(context.Background(), "tcp", hubAddress)
	if dialError != nil {
		test.Fatal(dialError)
	}
	test.Cleanup(func() { _ = connection.Close() }) // the test or the hub may have closed it already
	if deadlineError := connection.SetDeadline(time.Now().Add(connectionTestTimeout)); deadlineError != nil {
		test.Fatal(deadlineError)
	}
	return connection
}

// requestFrom connects to the hub from a loopback address, completes the
// handshake and gets an answer. The hub keeps such a connection open for minutes.
func requestFrom(test *testing.T, hubAddress, sourceAddress string) (net.Conn, error) {
	test.Helper()
	connection := tls.Client(connectFrom(test, hubAddress, sourceAddress), uncheckedTLSConfig.Clone())
	request, requestError := http.NewRequestWithContext(context.Background(), http.MethodGet, fmt.Sprintf("https://%s/api/v1/setup", hubAddress), nil)
	if requestError != nil {
		test.Fatal(requestError)
	}
	if writeError := request.Write(connection); writeError != nil {
		return nil, writeError
	}
	response, readError := http.ReadResponse(bufio.NewReader(connection), request)
	if readError != nil {
		return nil, readError
	}
	if closeError := response.Body.Close(); closeError != nil || response.StatusCode != http.StatusOK {
		test.Fatalf("GET /api/v1/setup = %d (closing its body: %v), want 200", response.StatusCode, closeError)
	}
	return connection, nil
}

// openConnections opens count connections from a loopback address, all of which
// the hub has to accept.
func openConnections(test *testing.T, hubAddress, sourceAddress string, count int) []net.Conn {
	test.Helper()
	connections := make([]net.Conn, 0, count)
	for range count {
		connection, connectError := requestFrom(test, hubAddress, sourceAddress)
		if connectError != nil {
			test.Fatalf("connection %d from %s: %v", len(connections)+1, sourceAddress, connectError)
		}
		connections = append(connections, connection)
	}
	return connections
}

// checkClosedAtOnce checks that the hub closes another connection from a loopback
// address by itself, without sending anything.
func checkClosedAtOnce(test *testing.T, occasion, hubAddress, sourceAddress string) {
	test.Helper()
	receivedBytes, readError := io.ReadAll(connectFrom(test, hubAddress, sourceAddress))
	if readError != nil || len(receivedBytes) > 0 {
		test.Errorf("%s: a connection from %s received %d bytes and ended with %v, want it closed by the hub without any",
			occasion, sourceAddress, len(receivedBytes), readError)
	}
}

// waitUntilAccepted connects from a loopback address until the hub, which notices
// a little later that another connection has ended, accepts it.
func waitUntilAccepted(test *testing.T, occasion, hubAddress, sourceAddress string) {
	test.Helper()
	var connectError error
	for deadline := time.Now().Add(connectionTestTimeout); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, connectError = requestFrom(test, hubAddress, sourceAddress); connectError == nil {
			return
		}
	}
	test.Errorf("%s: no connection from %s is accepted: %v", occasion, sourceAddress, connectError)
}

// The limits as decided, written out so that a change of them is noticed.
const (
	wantAddressLimit = 64
	wantTotalLimit   = 260
)

// AC-19: the running hub closes a connection above an address's limit before the
// TLS handshake, while another address completes its own, and accepts another once
// one is closed.
func TestRunLimitsTheConnectionsOfAnAddress(test *testing.T) {
	hub := startHub(test, ownerOnlyDirectory(test), "127.0.0.1:0")
	connections := openConnections(test, hub.address, "127.0.0.1", wantAddressLimit)

	checkClosedAtOnce(test, "at the address's limit", hub.address, "127.0.0.1")
	openConnections(test, hub.address, "127.0.0.2", 1)
	warning, warned := findLogEntry(test, hub.logs.String(), closedWarning)
	if !warned || warning["most_connected_address"] != "127.0.0.1" || warning["its_open_connections"] != float64(wantAddressLimit) {
		test.Errorf("logged %v (found: %v), want a warning that 127.0.0.1 has %d connections", warning, warned, wantAddressLimit)
	}

	closeConnection(test, connections[0])
	waitUntilAccepted(test, "after one was closed", hub.address, "127.0.0.1")
	checkClosedAtOnce(test, "at the address's limit again", hub.address, "127.0.0.1")
}

// AC-19: once all places are taken, the running hub closes also the connection of
// an address that has none, until one is closed.
func TestRunLimitsTheConnectionsOfAllAddresses(test *testing.T) {
	hub := startHub(test, ownerOnlyDirectory(test), "127.0.0.1:0")
	connections := make([]net.Conn, 0, wantTotalLimit)
	for hostNumber := 1; len(connections) < wantTotalLimit; hostNumber++ {
		connections = append(connections, openConnections(test, hub.address, fmt.Sprintf("127.0.0.%d", hostNumber),
			min(wantAddressLimit, wantTotalLimit-len(connections)))...)
	}

	checkClosedAtOnce(test, "with every place taken", hub.address, "127.0.0.100")
	closeConnection(test, connections[0])
	waitUntilAccepted(test, "after one was closed", hub.address, "127.0.0.100")
	checkClosedAtOnce(test, "with every place taken again", hub.address, "127.0.0.101")
}

// AC-19: an open live channel, which the HTTP server no longer has, keeps its
// place until it ends.
func TestRunCountsAnOpenLiveChannel(test *testing.T) {
	hub := startHub(test, ownerOnlyDirectory(test), "127.0.0.1:0")
	liveContext, cancelLive := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelLive()
	liveConnection := dialLiveWith(liveContext, test, &http.Client{Transport: newUncheckedTransport(test)}, hub.address)
	openConnections(test, hub.address, "127.0.0.1", wantAddressLimit-1)

	checkClosedAtOnce(test, "with an open live channel", hub.address, "127.0.0.1")
	if closeError := liveConnection.CloseNow(); closeError != nil {
		test.Fatal(closeError)
	}
	waitUntilAccepted(test, "after the live channel ended", hub.address, "127.0.0.1")
}
