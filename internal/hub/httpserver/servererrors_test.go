package httpserver

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"log"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"
)

// m2/hub-image AC-4: net/http's texts are logged by their kind, a handshake's reason and
// the client's address, and nothing else of them. What a client puts into one isn't taken
// for a kind or a reason, or for the end of the address. The error on accepting a
// connection is whole, and a panic has its text and its stack, each up to 1024 bytes.
func TestServerErrorsAreLoggedByKind(test *testing.T) {
	const handshakeBeginning = "http: TLS handshake error from "
	for _, testCase := range []struct {
		text string
		// want has the fields beside the message.
		want map[string]any
	}{
		{handshakeBeginning + "192.0.2.1:50000: EOF", map[string]any{"kind": "TLS handshake", "source_ip": "192.0.2.1", "reason": "the client closed the connection"}},
		{handshakeBeginning + "[::ffff:192.0.2.1]:50000: EOF", map[string]any{"kind": "TLS handshake", "source_ip": "192.0.2.1", "reason": "the client closed the connection"}},
		{handshakeBeginning + "[2001:db8::1]:50000: EOF", map[string]any{"kind": "TLS handshake", "source_ip": "2001:db8::1", "reason": "the client closed the connection"}},
		{handshakeBeginning + "[fe80::1%eth0]:50000: EOF", map[string]any{"kind": "TLS handshake", "source_ip": "fe80::1", "reason": "the client closed the connection"}},
		{handshakeBeginning + "192.0.2.1:1: read tcp 192.0.2.9:443->192.0.2.1:1: read: connection reset by peer", map[string]any{"kind": "TLS handshake", "source_ip": "192.0.2.1", "reason": "the client closed the connection"}},
		{handshakeBeginning + "192.0.2.1:1: write tcp 192.0.2.9:443->192.0.2.1:1: write: broken pipe", map[string]any{"kind": "TLS handshake", "source_ip": "192.0.2.1", "reason": "the client closed the connection"}},
		{handshakeBeginning + "192.0.2.1:1: read tcp 192.0.2.9:443->192.0.2.1:1: i/o timeout", map[string]any{"kind": "TLS handshake", "source_ip": "192.0.2.1", "reason": "the client took too long"}},
		{handshakeBeginning + "192.0.2.1:1: tls: no cipher suite supported by both client and server; client offered: [1301]", map[string]any{"kind": "TLS handshake", "source_ip": "192.0.2.1", "reason": "the client has no encryption that the hub takes"}},
		{handshakeBeginning + "192.0.2.1:1: remote error: tls: unknown certificate authority", map[string]any{"kind": "TLS handshake", "source_ip": "192.0.2.1", "reason": "the client doesn't trust the certificate"}},
		{handshakeBeginning + "192.0.2.1:1: remote error: tls: internal error", map[string]any{"kind": "TLS handshake", "source_ip": "192.0.2.1", "reason": "the client refused the handshake"}},
		{handshakeBeginning + `192.0.2.1:1: tls: client requested unsupported application protocols (["platypus: EOF"])`, map[string]any{"kind": "TLS handshake", "source_ip": "192.0.2.1", "reason": "the client asked for a protocol that the hub doesn't have"}},
		{handshakeBeginning + "192.0.2.1:1: platypus: EOF", map[string]any{"kind": "TLS handshake", "source_ip": "192.0.2.1", "reason": "other"}},
		{handshakeBeginning + "192.0.2.1:1: EOF\nplatypus", map[string]any{"kind": "TLS handshake", "source_ip": "192.0.2.1", "reason": "other"}},
		{handshakeBeginning + "platypus", map[string]any{"kind": "TLS handshake", "source_ip": "", "reason": "other"}},
		{"http2: server connection error from 192.0.2.1:1: platypus", map[string]any{"kind": "HTTP/2", "source_ip": "192.0.2.1"}},
		{`http2: server: error reading preface from client 192.0.2.1:1: bogus greeting "platypus"`, map[string]any{"kind": "HTTP/2", "source_ip": "192.0.2.1"}},
		{"timeout waiting for SETTINGS frames from 192.0.2.1:1", map[string]any{"kind": "HTTP/2", "source_ip": "192.0.2.1"}},
		{"timeout waiting for PING response", map[string]any{"kind": "HTTP/2"}},
		{"http2: received GOAWAY platypus: http: Accept error: platypus", map[string]any{"kind": "HTTP/2"}},
		{"http: panic serving 192.0.2.1:1: a bug: of\ntwo lines\ngoroutine 1 [running]:\nmain()", map[string]any{
			"kind": "panic", "source_ip": "192.0.2.1", "panic": "a bug: of\ntwo lines", "stack": "goroutine 1 [running]:\nmain()",
		}},
		{"http2: panic serving [2001:db8::1]:1: " + strings.Repeat("a", 1025) + "\ngoroutine 1 " + strings.Repeat("b", 1013), map[string]any{
			"kind": "panic", "source_ip": "2001:db8::1", "panic": strings.Repeat("a", 1024) + " … (cut)", "stack": "goroutine 1 " + strings.Repeat("b", 1012) + " … (cut)",
		}},
		{handshakeBeginning + "192.0.2.1:1: http: panic serving 192.0.2.1:1: platypus\ngoroutine 1", map[string]any{"kind": "TLS handshake", "source_ip": "192.0.2.1", "reason": "other"}},
		{"http2: server connection error from 192.0.2.1:1: \nhttp2: panic serving 192.0.2.1:1: platypus\ngoroutine 1", map[string]any{"kind": "HTTP/2", "source_ip": "192.0.2.1"}},
		{"http2: received GOAWAY http2: panic serving 192.0.2.1:1: platypus\ngoroutine 1", map[string]any{"kind": "HTTP/2"}},
		{"\nhttp: panic serving 192.0.2.1:1: platypus\ngoroutine 1", map[string]any{"kind": "other"}},
		{
			"http: Accept error: accept tcp [::]:443: accept4: too many open files; retrying in 5ms",
			map[string]any{"kind": "accepting a connection", "error": "accept tcp [::]:443: accept4: too many open files; retrying in 5ms"},
		},
		{`ignoring invalid trailer "platypus"`, map[string]any{"kind": "other"}},
		{"platypus http: Accept error: platypus", map[string]any{"kind": "other"}},
		{"", map[string]any{"kind": "other"}},
	} {
		var logs bytes.Buffer
		line := testCase.text + "\n"
		if written, writeError := (errorLogWriter{logger: slog.New(slog.NewJSONHandler(&logs, nil))}).Write([]byte(line)); writeError != nil || written != len(line) {
			test.Errorf("Write returned %d and %v, want %d", written, writeError, len(line))
		}
		entries := decodeLogLines(test, logs.String())
		if len(entries) != 1 {
			test.Fatalf("%q is logged as %s, want one line", testCase.text, logs.String())
		}
		testCase.want["level"], testCase.want["msg"], testCase.want["time"] = "WARN", "the HTTPS server reported an error", entries[0]["time"]
		if !maps.Equal(entries[0], testCase.want) || strings.Contains(logs.String(), clientText) {
			test.Errorf("%q is logged as %v, want %v", testCase.text, entries[0], testCase.want)
		}
	}
}

// m2/hub-image, settled: a panic that recoverPanics doesn't see is logged by net/http, with
// its text and where it happened, over HTTP/1.1 and HTTP/2.
func TestAPanicOutsideTheHubsOwnHandlingIsLogged(test *testing.T) {
	for protocolMajor := 1; protocolMajor <= 2; protocolMajor++ {
		test.Run(fmt.Sprintf("HTTP/%d", protocolMajor), func(test *testing.T) {
			loggedLines := make(chan []byte, 1)
			server := startHTTPSServer(test, func(server *http.Server) {
				server.Handler = http.HandlerFunc(panicOutsideRecoverPanics)
				server.ErrorLog = log.New(errorLogWriter{logger: slog.New(slog.NewJSONHandler(channelWriter(loggedLines), nil))}, "", 0)
			})
			transport := &http.Transport{
				TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: server.roots}, ForceAttemptHTTP2: protocolMajor == 2,
			}
			defer transport.CloseIdleConnections()
			request := server.newRequest(context.Background(), test, http.MethodGet, "/platypus", nil)
			if response, sendError := (&http.Client{Transport: transport}).Do(request); sendError == nil {
				_ = response.Body.Close() // the test has failed already
				test.Error("the request was answered")
			}

			select {
			case line := <-loggedLines:
				logged := decodeLogLines(test, string(line))[0]
				stack, _ := logged["stack"].(string)
				if logged["kind"] != "panic" || logged["source_ip"] != "127.0.0.1" || logged["panic"] != internalErrorText {
					test.Errorf("logged %v, want the panic's text", logged)
				}
				if !strings.HasPrefix(stack, "goroutine ") || !strings.Contains(stack, "panicOutsideRecoverPanics") {
					test.Errorf("logged the stack %q, want where the panic happened", stack)
				}
			case <-time.After(liveTestTimeout):
				test.Error("the panic wasn't logged")
			}
		})
	}
}

func panicOutsideRecoverPanics(http.ResponseWriter, *http.Request) { panic(internalErrorText) }

// channelWriter sends on what is written to it, one write at a time.
type channelWriter chan<- []byte

func (writer channelWriter) Write(line []byte) (int, error) {
	writer <- bytes.Clone(line)
	return len(line), nil
}
