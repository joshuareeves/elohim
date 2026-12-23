package httpserver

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
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/accounts"
	"elohim/internal/hub/accounts/accountstest"
	"elohim/internal/hub/audit"
	"elohim/internal/hub/vault/vaulttest"
)

// Tests for spec m2/hub-tls; AC numbers refer to it.

// httpsServer is New's server, serving over real TLS connections.
type httpsServer struct {
	address string
	// roots has the server's certificate.
	roots *x509.CertPool
	// sessionToken is of an admin's session.
	sessionToken string
}

// startHTTPSServer serves New's server on loopback until the test ends, with
// httptest's own certificate. adjust can shorten its timeouts.
func startHTTPSServer(test *testing.T, adjust func(server *http.Server)) httpsServer {
	test.Helper()
	certificateSource := httptest.NewTLSServer(http.NotFoundHandler())
	certificateSource.Close()
	roots := x509.NewCertPool()
	roots.AddCert(certificateSource.Certificate())
	var listenConfig net.ListenConfig
	listener, listenError := listenConfig.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if listenError != nil {
		test.Fatal(listenError)
	}
	mainDatabase, auditDatabase := migratedDatabases(test)
	accountStore := accounts.NewStore(mainDatabase, vaulttest.Open(test, mainDatabase), audit.New(auditDatabase), time.Now, slog.New(slog.DiscardHandler),
		func([]string) {})
	server := New(slog.New(slog.DiscardHandler), func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		return &certificateSource.TLS.Certificates[0], nil
	}, fixtureUI, listener.Addr(), nil, nil, accountStore, nil, nil, nil, "", nil, nil, nil)
	adjust(server)
	serveResult := make(chan error, 1)
	go func() { serveResult <- server.ServeTLS(listener, "", "") }()
	test.Cleanup(func() {
		if closeError := server.Close(); closeError != nil {
			test.Error(closeError)
		}
		if serveError := <-serveResult; !errors.Is(serveError, http.ErrServerClosed) {
			test.Errorf("the server ended with %v, want it closed", serveError)
		}
	})
	accountstest.AddUser(test, mainDatabase, "maple", accounts.RoleAdmin)
	credentials := accounts.Credentials{Username: "maple", Password: accountstest.Password}
	signIn, signInError := accountStore.SignIn(context.Background(), credentials, accounts.Replaced{}, "127.0.0.1")
	if signInError != nil {
		test.Fatal(signInError)
	}
	return httpsServer{address: listener.Addr().String(), roots: roots, sessionToken: signIn.Token}
}

// send sends request over HTTP/1.1 or HTTP/2, on a connection of its own, and
// fails the test if the answer came over the other one.
func (server httpsServer) send(test *testing.T, request *http.Request, protocolMajor int) refusal {
	test.Helper()
	transport := &http.Transport{
		TLSClientConfig:   &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: server.roots},
		ForceAttemptHTTP2: protocolMajor == 2,
	}
	defer transport.CloseIdleConnections()
	response, sendError := (&http.Client{Transport: transport}).Do(request)
	if sendError != nil {
		test.Fatal(sendError)
	}
	if response.ProtoMajor != protocolMajor {
		test.Errorf("answered over HTTP/%d, want HTTP/%d", response.ProtoMajor, protocolMajor)
	}
	if response.Header.Get("Content-Security-Policy") == "" {
		test.Error("the answer has no security headers")
	}
	return readRefusal(test, response)
}

// newRequest returns a request to server for method and path, of a signed-in admin.
func (server httpsServer) newRequest(ctx context.Context, test *testing.T, method, path string, body io.Reader) *http.Request {
	test.Helper()
	request, requestError := http.NewRequestWithContext(ctx, method, fmt.Sprintf("https://%s%s", server.address, path), body)
	if requestError != nil {
		test.Fatal(requestError)
	}
	setSessionToken(request, server.sessionToken)
	return request
}

// AC-8: over HTTPS, and with both protocols, the hub refuses a body over the
// limit (declared or not), a Host that isn't its own and a state-changing
// request from another origin, and answers its own.
func TestRequestChecksHoldOverHTTPS(test *testing.T) {
	server := startHTTPSServer(test, func(*http.Server) {})
	oversizedSettings := fmt.Sprintf(`{"releaseFilesUrl": "%s"}`, strings.Repeat("a", maxRequestBodyBytes))
	cases := []struct {
		name, method, path, body string
		adjust                   func(request *http.Request)
		wantStatus               int
	}{
		{"its own page", http.MethodGet, "/api/v1/version", "", func(*http.Request) {}, http.StatusOK},
		{"a declared oversized body", http.MethodPatch, "/api/v1/settings", oversizedSettings, func(request *http.Request) {
			// So that the client waits for the refusal before it sends the body.
			request.Header.Set("Expect", "100-continue")
		}, http.StatusRequestEntityTooLarge},
		{"an undeclared oversized body", http.MethodPatch, "/api/v1/settings", oversizedSettings, func(request *http.Request) {
			request.ContentLength = -1
		}, http.StatusRequestEntityTooLarge},
		{"a foreign Host", http.MethodGet, "/api/v1/version", "", func(request *http.Request) {
			request.Host = "attacker.example"
		}, http.StatusForbidden},
		{"a foreign Origin", http.MethodPatch, "/api/v1/settings", "{}", func(request *http.Request) {
			request.Header.Set("Origin", "https://attacker.example")
		}, http.StatusForbidden},
	}
	for _, testCase := range cases {
		for protocolMajor := 1; protocolMajor <= 2; protocolMajor++ {
			test.Run(fmt.Sprintf("%s over HTTP/%d", testCase.name, protocolMajor), func(test *testing.T) {
				request := server.newRequest(context.Background(), test, testCase.method, testCase.path, strings.NewReader(testCase.body))
				request.Header.Set("Content-Type", "application/json")
				testCase.adjust(request)

				answer := server.send(test, request, protocolMajor)

				if testCase.wantStatus != http.StatusOK {
					checkLiveProblem(test, answer, testCase.wantStatus)
				} else if answer.status != http.StatusOK {
					test.Errorf("status %d %s, want 200", answer.status, answer.body)
				}
			})
		}
	}
}

// AC-8: with both protocols, a client that stops sending in the middle of a
// request's body is answered once the read timeout is up.
func TestReadTimeoutHoldsOverHTTPS(test *testing.T) {
	server := startHTTPSServer(test, func(server *http.Server) {
		if server.ReadTimeout != readTimeout {
			test.Errorf("the read timeout is %v, want %v", server.ReadTimeout, readTimeout)
		}
		server.ReadTimeout = 200 * time.Millisecond
	})
	for protocolMajor := 1; protocolMajor <= 2; protocolMajor++ {
		test.Run(fmt.Sprintf("HTTP/%d", protocolMajor), func(test *testing.T) {
			timeoutContext, cancel := context.WithTimeout(context.Background(), liveTestTimeout)
			defer cancel()
			// Reading it waits until the end of the test: nothing is written.
			stalledRest, restWriter := io.Pipe()
			defer func() { _ = restWriter.Close() }() // never fails
			body := io.MultiReader(strings.NewReader(`{"releaseFilesUrl": "`), stalledRest)
			request := server.newRequest(timeoutContext, test, http.MethodPatch, "/api/v1/settings", body)
			request.Header.Set("Content-Type", "application/json")

			checkLiveProblem(test, server.send(test, request, protocolMajor), http.StatusBadRequest)
		})
	}
}

// AC-8: a client that doesn't finish the TLS handshake, or the header of an
// HTTP/1.1 request after it, is dropped once the header timeout is up, and an
// HTTP/2 client that sends no request once the idle timeout is.
func TestSilentClientsAreDroppedOverHTTPS(test *testing.T) {
	server := startHTTPSServer(test, func(server *http.Server) {
		if server.ReadHeaderTimeout != readHeaderTimeout || server.IdleTimeout != idleTimeout {
			test.Errorf("the header timeout is %v and the idle timeout %v, want %v and %v",
				server.ReadHeaderTimeout, server.IdleTimeout, readHeaderTimeout, idleTimeout)
		}
		server.ReadHeaderTimeout = 200 * time.Millisecond
		server.IdleTimeout = 300 * time.Millisecond
	})
	// An HTTP/2 client's greeting: the preface and an empty SETTINGS frame.
	http2Greeting := "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n\x00\x00\x00\x04\x00\x00\x00\x00\x00"
	cases := []struct {
		name string
		// protocol is what the client asks for after its handshake, or "" for
		// none, whose client sends nothing at all.
		protocol, sentText string
	}{
		{"no handshake", "", ""},
		{"half an HTTP/1.1 header", "http/1.1", "GET / HTTP/1.1\r\nHost: "},
		{"HTTP/2 without a request", "h2", http2Greeting},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			timeoutContext, cancel := context.WithTimeout(context.Background(), liveTestTimeout)
			defer cancel()
			var dialer net.Dialer
			connection, dialError := dialer.DialContext(timeoutContext, "tcp", server.address)
			if dialError != nil {
				test.Fatal(dialError)
			}
			defer func() { _ = connection.Close() }() // the server has closed it already
			if deadlineError := connection.SetDeadline(time.Now().Add(liveTestTimeout)); deadlineError != nil {
				test.Fatal(deadlineError)
			}
			if testCase.protocol != "" {
				securedConnection := tls.Client(connection, &tls.Config{
					MinVersion: tls.VersionTLS12, RootCAs: server.roots, ServerName: "127.0.0.1", NextProtos: []string{testCase.protocol},
				})
				if handshakeError := securedConnection.HandshakeContext(timeoutContext); handshakeError != nil {
					test.Fatal(handshakeError)
				}
				if protocol := securedConnection.ConnectionState().NegotiatedProtocol; protocol != testCase.protocol {
					test.Fatalf("negotiated %q, want %q", protocol, testCase.protocol)
				}
				if _, writeError := io.WriteString(securedConnection, testCase.sentText); writeError != nil {
					test.Fatal(writeError)
				}
			}

			// Whatever the server still sends, until it closes the connection.
			if _, readError := io.Copy(io.Discard, connection); readError != nil {
				test.Errorf("the connection was still open after %v: %v", liveTestTimeout, readError)
			}
		})
	}
}
