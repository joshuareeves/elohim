package hub

import (
	"context"
	"crypto/tls"
	"crypto/x509"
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

	"github.com/coder/websocket"

	"elohim/internal/hub/hubkeys"
	"elohim/web"
)

// Tests for spec m2/hub-tls; AC numbers refer to it.

const (
	replacedMessage              = "new connections get another TLS certificate"
	failedReplacementMessage     = "couldn't replace the TLS certificate; going on with the old one until the next check"
	certificateRenewalWindow     = 30 * 24 * time.Hour
	testCertificateCheckInterval = 5 * time.Millisecond
)

// checkClock is a certificateSchedule's clock, which stands still until the
// test moves it and counts how often it was read.
type checkClock struct {
	mutex       sync.Mutex // guards currentTime and readCount
	currentTime time.Time
	readCount   int
}

func (clock *checkClock) now() time.Time {
	clock.mutex.Lock()
	defer clock.mutex.Unlock()
	clock.readCount++
	return clock.currentTime
}

func (clock *checkClock) set(newTime time.Time) {
	clock.mutex.Lock()
	defer clock.mutex.Unlock()
	clock.currentTime = newTime
}

func (clock *checkClock) reads() int {
	clock.mutex.Lock()
	defer clock.mutex.Unlock()
	return clock.readCount
}

// waitForChecks waits until the hub has checked its certificate at least twice
// more, so at least once from beginning to end.
func (clock *checkClock) waitForChecks(test *testing.T) {
	test.Helper()
	readsBefore := clock.reads()
	waitUntil(test, "the certificate was checked twice more", func() bool { return clock.reads() >= readsBefore+2 })
}

// startHubWithClock starts a hub that checks its certificate every few
// milliseconds, by clock.
func startHubWithClock(test *testing.T, dataDirectory string, clock *checkClock) runningHub {
	test.Helper()
	return startHubRunning(test, dataDirectory, func(ctx context.Context, logger *slog.Logger) error {
		return run(ctx, testConfig(dataDirectory, "127.0.0.1:0"), logger, releaseSource{buildVersion: "dev", httpClient: &http.Client{}},
			certificateSchedule{interval: testCertificateCheckInterval, now: clock.now}, web.BuiltUI())
	})
}

// newUncheckedClient returns a client like hubClient, but with connections of
// its own.
func newUncheckedClient(test *testing.T) *http.Client {
	test.Helper()
	return &http.Client{Transport: newUncheckedTransport(test)}
}

// servedTo returns the certificate of the connection on which the hub at
// address answers client, which must be an HTTP/2 one.
func servedTo(test *testing.T, client *http.Client, address string) *hubkeys.TLSCertificate {
	test.Helper()
	request, requestError := http.NewRequestWithContext(context.Background(), http.MethodGet, fmt.Sprintf("https://%s/api/v1/version", address), nil)
	if requestError != nil {
		test.Fatal(requestError)
	}
	setSession(request)
	response, sendError := client.Do(request)
	if sendError != nil {
		test.Fatal(sendError)
	}
	// Read to its end, or the connection isn't used again.
	_, readError := io.Copy(io.Discard, response.Body)
	if closeError := response.Body.Close(); readError != nil || closeError != nil {
		test.Fatal(errors.Join(readError, closeError))
	}
	if response.StatusCode != http.StatusOK || response.ProtoMajor != 2 {
		test.Fatalf("GET /api/v1/version = %d over %s, want 200 over HTTP/2", response.StatusCode, response.Proto)
	}
	return &hubkeys.TLSCertificate{Certificate: response.TLS.PeerCertificates[0]}
}

// checkSubscribes fails the test unless connection to the live channel answers
// a subscription.
func checkSubscribes(ctx context.Context, test *testing.T, connection *websocket.Conn) {
	test.Helper()
	subscribe := `{"type": "subscribe", "topic": {"kind": "machineState", "machineId": "machine-1"}}`
	if writeError := connection.Write(ctx, websocket.MessageText, []byte(subscribe)); writeError != nil {
		test.Fatal(writeError)
	}
	_, message, readError := connection.Read(ctx)
	if readError != nil || !strings.Contains(string(message), `"type":"subscribed"`) {
		test.Fatalf("the live channel answered %s (%v), want the subscription acknowledged", message, readError)
	}
}

// AC-4, AC-5, AC-10: a running hub whose certificate has 30 days left makes a
// new one, once. New connections get it, and open ones go on with the old one.
// The start and the replacement log the fingerprint of what is served and the
// address to open. The checks end with the hub.
func TestRunReplacesItsTLSCertificateWithoutARestart(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)
	clock := &checkClock{currentTime: time.Now()}
	hub := startHubWithClock(test, dataDirectory, clock)
	exchangeContext, cancelExchange := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancelExchange()
	openClient := newUncheckedClient(test)
	firstCertificate := servedTo(test, openClient, hub.address)
	openChannel := dialLive(exchangeContext, test, hub.address)
	if loggedFingerprint := loggedField(test, hub.logs.String(), startedMessage, "certificate_fingerprint"); loggedFingerprint != firstCertificate.Fingerprint() {
		test.Errorf("the start logged the fingerprint %s, want %s, of the certificate served", loggedFingerprint, firstCertificate.Fingerprint())
	}

	clock.set(firstCertificate.Certificate.NotAfter.Add(-certificateRenewalWindow - time.Second))
	clock.waitForChecks(test)
	if certificateNow := servedTo(test, newUncheckedClient(test), hub.address); certificateNow.Fingerprint() != firstCertificate.Fingerprint() {
		test.Error("the certificate was replaced with more than 30 days left")
	}

	clock.set(firstCertificate.Certificate.NotAfter.Add(-certificateRenewalWindow))
	waitUntil(test, "the certificate was replaced", func() bool { return strings.Contains(hub.logs.String(), replacedMessage) })
	secondCertificate := servedTo(test, newUncheckedClient(test), hub.address)
	if secondCertificate.Fingerprint() == firstCertificate.Fingerprint() {
		test.Error("a new connection got the old certificate")
	}
	if loggedFingerprint := loggedField(test, hub.logs.String(), replacedMessage, "certificate_fingerprint"); loggedFingerprint != secondCertificate.Fingerprint() {
		test.Errorf("the replacement logged the fingerprint %s, want %s, of the certificate served", loggedFingerprint, secondCertificate.Fingerprint())
	}
	if loggedURL, wantURL := loggedField(test, hub.logs.String(), replacedMessage, "url"), fmt.Sprintf("https://%s", hub.address); loggedURL != wantURL {
		test.Errorf("the replacement logged the url %s, want %s", loggedURL, wantURL)
	}
	// The client opens no second connection as long as the first one works.
	if certificateNow := servedTo(test, openClient, hub.address); certificateNow.Fingerprint() != firstCertificate.Fingerprint() {
		test.Error("the open connection ended with the replacement")
	}
	checkSubscribes(exchangeContext, test, openChannel)
	// Or the hub waits at its end for a client that no longer reads.
	if closeError := openChannel.CloseNow(); closeError != nil {
		test.Error(closeError)
	}

	clock.waitForChecks(test)
	if stopError := hub.stop(); stopError != nil {
		test.Fatalf("Run returned %v, want nil", stopError)
	}
	readsAtStop := clock.reads()
	time.Sleep(10 * testCertificateCheckInterval)
	if reads := clock.reads(); reads != readsAtStop {
		test.Errorf("the certificate was checked %d times after the hub had stopped", reads-readsAtStop)
	}
	want := []string{"master_key.generated", "agent_ca.created", "hub_identity.created", "tls_certificate.created", "tls_certificate.replaced"}
	if actions := auditActions(test, dataDirectory); !slices.Equal(actions, want) {
		test.Errorf("audit actions %v, want %v", actions, want)
	}
}

// AC-4: a replacement that fails is logged as an error, the old certificate
// goes on being served, also once it has run out, and the next check tries
// again.
func TestRunGoesOnWithTheOldTLSCertificateWhenReplacingItFails(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)
	clock := &checkClock{currentTime: time.Now()}
	hub := startHubWithClock(test, dataDirectory, clock)
	firstCertificate := servedTo(test, newUncheckedClient(test), hub.address)
	executeOn(test, auditDatabasePath(dataDirectory), `
		CREATE TRIGGER refuse BEFORE INSERT ON audit_entries WHEN NEW.action = 'tls_certificate.replaced'
		BEGIN SELECT RAISE(ABORT, 'audit log unavailable'); END`)

	clock.set(firstCertificate.Certificate.NotAfter.Add(time.Hour))
	waitUntil(test, "replacing the certificate failed twice", func() bool { return strings.Count(hub.logs.String(), failedReplacementMessage) >= 2 })
	failure, _ := findLogEntry(test, hub.logs.String(), failedReplacementMessage)
	if reason, _ := failure["error"].(string); failure["level"] != "ERROR" || !strings.Contains(reason, "audit log unavailable") {
		test.Errorf("logged %v, want an error with the reason", failure)
	}
	if certificateNow := servedTo(test, newUncheckedClient(test), hub.address); certificateNow.Fingerprint() != firstCertificate.Fingerprint() {
		test.Error("the hub serves another certificate after a replacement that failed")
	}

	executeOn(test, auditDatabasePath(dataDirectory), "DROP TRIGGER refuse")
	waitUntil(test, "the certificate was replaced", func() bool { return strings.Contains(hub.logs.String(), replacedMessage) })
	if certificateNow := servedTo(test, newUncheckedClient(test), hub.address); certificateNow.Fingerprint() == firstCertificate.Fingerprint() {
		test.Error("the hub still serves the old certificate after a replacement that worked")
	}
	if stopError := hub.stop(); stopError != nil {
		test.Errorf("Run returned %v, want nil", stopError)
	}
}

// AC-4: the hub checks its certificate once a day.
func TestCertificateScheduleIsDaily(test *testing.T) {
	if interval := dailyCertificateSchedule().interval; interval != 24*time.Hour {
		test.Errorf("the certificate is checked every %v, want every 24 hours", interval)
	}
}

// AC-6: the API, the UI and the live channel work over HTTPS by each name in
// the hub's certificate (localhost and the machine's host name) and by IP
// address, for a client that trusts that certificate and nothing else.
func TestRunServesHTTPSUnderEachOfItsNames(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)
	// On loopback the hub refuses its host name.
	hub := startHub(test, dataDirectory, "0.0.0.0:0")
	certificate, parseError := x509.ParseCertificate(storedTLSCertificate(test, dataDirectory))
	if parseError != nil {
		test.Fatal(parseError)
	}
	roots := x509.NewCertPool()
	roots.AddCert(certificate)
	_, port, splitError := net.SplitHostPort(hub.address)
	if splitError != nil {
		test.Fatal(splitError)
	}
	hosts := wantCertificateNames(test, hub.logs.String())
	if !slices.Equal(certificate.DNSNames, hosts) {
		test.Errorf("the certificate is for %v, want %v", certificate.DNSNames, hosts)
	}
	for _, host := range append(hosts, "127.0.0.1") {
		test.Run(host, func(test *testing.T) {
			verifyingTLSConfig := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
			if host == "127.0.0.1" {
				// The certificate has no IP addresses.
				verifyingTLSConfig.ServerName = "localhost"
			}
			transport := newHubTransport(verifyingTLSConfig)
			// Whatever this machine's names resolve to.
			transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
				var dialer net.Dialer
				return dialer.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
			}
			test.Cleanup(transport.CloseIdleConnections)
			client := &http.Client{Transport: transport}
			address := net.JoinHostPort(host, port)

			if certificateNow := servedTo(test, client, address); !certificateNow.Certificate.Equal(certificate) {
				test.Error("the hub doesn't serve with the certificate that it stored")
			}
			if page := getAnswer(client, fmt.Sprintf("https://%s/hosts", address)); page.protocolMajor != 2 || !strings.Contains(page.body, `<div id="app">`) {
				test.Errorf("GET /hosts = %+v, want the UI over HTTP/2", page)
			}
			exchangeContext, cancelExchange := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancelExchange()
			checkSubscribes(exchangeContext, test, dialLiveWith(exchangeContext, test, client, address))
		})
	}
}

// AC-6: an HTTP request to the hub's port gets a short error and nothing else:
// no page, no redirect, no header.
func TestRunRefusesHTTP(test *testing.T) {
	hub := startHub(test, ownerOnlyDirectory(test), "127.0.0.1:0")
	var dialer net.Dialer
	connection, dialError := dialer.DialContext(context.Background(), "tcp", hub.address)
	if dialError != nil {
		test.Fatal(dialError)
	}
	defer func() { _ = connection.Close() }() // only read from
	// Or the test hangs on a hub that answers and keeps the connection open.
	if deadlineError := connection.SetDeadline(time.Now().Add(10 * time.Second)); deadlineError != nil {
		test.Fatal(deadlineError)
	}
	if _, writeError := fmt.Fprintf(connection, "GET /hosts HTTP/1.1\r\nHost: %s\r\n\r\n", hub.address); writeError != nil {
		test.Fatal(writeError)
	}
	answer, readError := io.ReadAll(connection)
	if readError != nil {
		test.Fatal(readError)
	}
	if want := "HTTP/1.0 400 Bad Request\r\n\r\nClient sent an HTTP request to an HTTPS server.\n"; string(answer) != want {
		test.Errorf("the hub answered %q, want %q", answer, want)
	}
}

// AC-7: TLS 1.0 and 1.1 are refused, 1.2 and 1.3 accepted. A client that
// offers the post-quantum key exchange gets it, and one that doesn't is served
// all the same.
func TestRunNegotiatesTLS(test *testing.T) {
	hub := startHub(test, ownerOnlyDirectory(test), "127.0.0.1:0")
	cases := []struct {
		name             string
		version          uint16
		curves           []tls.CurveID
		wantCurve        tls.CurveID
		isVersionRefused bool
	}{
		{name: "TLS 1.0", version: tls.VersionTLS10, isVersionRefused: true},
		{name: "TLS 1.1", version: tls.VersionTLS11, isVersionRefused: true},
		{name: "TLS 1.2", version: tls.VersionTLS12, curves: []tls.CurveID{tls.X25519}, wantCurve: tls.X25519},
		{name: "TLS 1.3, no post-quantum", version: tls.VersionTLS13, curves: []tls.CurveID{tls.X25519}, wantCurve: tls.X25519},
		{name: "TLS 1.3, post-quantum offered", version: tls.VersionTLS13, curves: []tls.CurveID{tls.X25519, tls.X25519MLKEM768}, wantCurve: tls.X25519MLKEM768},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			dialContext, cancelDial := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancelDial()
			//nolint:gosec // G402: the versions are the point of this test, and it's about the handshake alone.
			dialer := tls.Dialer{Config: &tls.Config{
				MinVersion: testCase.version, MaxVersion: testCase.version, CurvePreferences: testCase.curves, InsecureSkipVerify: true,
			}}
			connection, dialError := dialer.DialContext(dialContext, "tcp", hub.address)
			if testCase.isVersionRefused {
				if dialError == nil {
					_ = connection.Close() // the test has failed already
				}
				// By its text: outside QUIC the alert's type is unexported.
				if dialError == nil || !strings.Contains(dialError.Error(), "protocol version not supported") {
					test.Errorf("the handshake ended with %v, want the version refused", dialError)
				}
				return
			}
			if dialError != nil {
				test.Fatal(dialError)
			}
			state := connection.(*tls.Conn).ConnectionState()
			if closeError := connection.Close(); closeError != nil {
				test.Error(closeError)
			}
			if state.Version != testCase.version || state.CurveID != testCase.wantCurve {
				test.Errorf("negotiated %s with %v, want %s with %v",
					tls.VersionName(state.Version), state.CurveID, tls.VersionName(testCase.version), testCase.wantCurve)
			}
		})
	}
}

// security.md, Logs: what a client sent in a TLS handshake that failed goes in a
// field of the log line, cut to a sensible length, and never in its message.
func TestRunLogsAFailedHandshakeWithoutTheClientsTextInTheMessage(test *testing.T) {
	const message = "the HTTPS server reported an error"
	longProtocols := make([]string, 200)
	for protocolIndex := range longProtocols {
		longProtocols[protocolIndex] = strings.Repeat("x", 255) // the longest that TLS allows
	}
	cases := []struct {
		name            string
		protocols       []string
		wantErrorEnding string
	}{
		{"a short name", []string{"unknown-protocol"}, `client requested unsupported application protocols (["unknown-protocol"])`},
		{"50 kilobytes of names", longProtocols, "xxx … (cut)"},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			hub := startHub(test, ownerOnlyDirectory(test), "127.0.0.1:0")
			dialContext, cancelDial := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancelDial()
			offeringTLSConfig := uncheckedTLSConfig.Clone()
			offeringTLSConfig.NextProtos = testCase.protocols
			dialer := tls.Dialer{NetDialer: &net.Dialer{Control: refuseOtherMachines}, Config: offeringTLSConfig}
			if connection, dialError := dialer.DialContext(dialContext, "tcp", hub.address); dialError == nil {
				_ = connection.Close() // the test has failed already
				test.Fatal("the handshake succeeded with protocols that the hub doesn't speak")
			}
			waitUntil(test, "the failed handshake is logged", func() bool { return strings.Contains(hub.logs.String(), "TLS handshake error") })

			errorText := loggedField(test, hub.logs.String(), message, "error")
			if !strings.HasPrefix(errorText, "http: TLS handshake error from 127.0.0.1:") || !strings.HasSuffix(errorText, testCase.wantErrorEnding) {
				test.Errorf("logged the error %q, want Go's text, ending in %q", errorText, testCase.wantErrorEnding)
			}
			for _, line := range strings.Split(hub.logs.String(), "\n") {
				if strings.Contains(line, "TLS handshake error") && len(line) > 1500 {
					test.Errorf("the log entry has %d bytes, want at most 1500", len(line))
				}
			}
		})
	}
}

// AC-5: the address to open is the one that the hub listens on, or the
// machine's host name if that's every interface, without HTTPS's own port.
func TestAddressToOpen(test *testing.T) {
	readHostName := func() (string, error) { return "homelab-1", nil }
	failToReadHostName := func() (string, error) { return "", errors.New("no host name") }
	cases := []struct {
		boundAddress net.TCPAddr
		hostName     func() (string, error)
		want         string
	}{
		{net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8443}, readHostName, "https://127.0.0.1:8443"},
		{net.TCPAddr{IP: net.IPv6loopback, Port: 8443}, readHostName, "https://[::1]:8443"},
		{net.TCPAddr{IP: net.IPv4(192, 168, 1, 20), Port: 443}, readHostName, "https://192.168.1.20"},
		{net.TCPAddr{IP: net.ParseIP("2001:db8::443"), Port: 443}, readHostName, "https://[2001:db8::443]"},
		{net.TCPAddr{IP: net.ParseIP("fe80::1"), Port: 8443, Zone: "eth0"}, readHostName, "https://[fe80::1%25eth0]:8443"},
		{net.TCPAddr{IP: net.IPv4zero, Port: 8443}, readHostName, "https://homelab-1:8443"},
		{net.TCPAddr{IP: net.IPv6unspecified, Port: 443}, readHostName, "https://homelab-1"},
		{net.TCPAddr{IP: net.IPv4zero, Port: 1443}, readHostName, "https://homelab-1:1443"},
		{net.TCPAddr{IP: net.IPv4zero, Port: 8443}, failToReadHostName, "https://localhost:8443"},
	}
	for _, testCase := range cases {
		if url := addressToOpen(&testCase.boundAddress, testCase.hostName); url != testCase.want {
			test.Errorf("the address to open for %s is %s, want %s", testCase.boundAddress.String(), url, testCase.want)
		}
	}
}
