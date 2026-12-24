package httpserver

import (
	"log/slog"
	"regexp"
	"strings"
)

// serverErrorKind is what kind of error net/http reports about a connection.
type serverErrorKind string

const (
	handshakeErrorKind serverErrorKind = "TLS handshake"
	http2ErrorKind     serverErrorKind = "HTTP/2"
	panicErrorKind     serverErrorKind = "panic"
	acceptErrorKind    serverErrorKind = "accepting a connection"
	otherErrorKind     serverErrorKind = "other"
)

// serverErrorForms has how net/http's texts begin, up to the first thing that isn't its
// own words, and the kind of each. The first that fits counts. hasAddress says that the
// client's address comes next.
var serverErrorForms = []struct {
	beginning  string
	kind       serverErrorKind
	hasAddress bool
}{
	{"http: TLS handshake error from ", handshakeErrorKind, true},
	{"http: Accept error: ", acceptErrorKind, false},
	// Of a panic in what runs outside recoverPanics, which logs all others.
	{"http: panic serving ", panicErrorKind, true},
	{"http2: panic serving ", panicErrorKind, true},
	{"http2: server connection error from ", http2ErrorKind, true},
	{"http2: server: error reading preface from client ", http2ErrorKind, true},
	{"timeout waiting for SETTINGS frames from ", http2ErrorKind, true},
	{"timeout waiting for PING response", http2ErrorKind, false},
	{"http2: ", http2ErrorKind, false},
}

// maximumPanicTextBytes is how much is logged of what a panic says, and of its stack. It's
// enough for the top of the stack, which has where it happened.
const maximumPanicTextBytes = 1024

// otherHandshakeReason is why a handshake failed if none of handshakeReasons fits.
const otherHandshakeReason = "other"

// handshakeReasons has why a TLS handshake failed, by the text that net/http gives after
// the client's address. The first that fits counts. Each pattern begins at the start of the
// text, which is always Go's: what a client can choose comes later, if at all.
var handshakeReasons = []struct {
	pattern *regexp.Regexp
	reason  string
}{
	{regexp.MustCompile(`^EOF$`), "the client closed the connection"},
	{regexp.MustCompile(`^(?:read|write) tcp .*: (?:connection reset by peer|broken pipe)$`), "the client closed the connection"},
	{regexp.MustCompile(`^(?:read|write) tcp .*: i/o timeout$`), "the client took too long"},
	{regexp.MustCompile(`^client sent an HTTP request to an HTTPS server$`), "the client sent HTTP without TLS"},
	{regexp.MustCompile(`^tls: first record does not look like a TLS handshake$`), "the client sent something else than TLS"},
	{regexp.MustCompile(`^tls: client offered only unsupported versions: `), "the client has no TLS version that the hub takes"},
	{regexp.MustCompile(`^tls: no cipher suite supported by both client and server`), "the client has no encryption that the hub takes"},
	{regexp.MustCompile(`^tls: client requested unsupported application protocols `), "the client asked for a protocol that the hub doesn't have"},
	{regexp.MustCompile(`^remote error: tls: (?:bad|unknown|unsupported|expired|revoked) certificate`), "the client doesn't trust the certificate"},
	{regexp.MustCompile(`^remote error: tls: `), "the client refused the handshake"},
}

// errorLogWriter is the output of the server's ErrorLog, to which net/http writes each
// error as one finished text. That text can hold what a client sent before anything
// about it was checked, such as the protocol names of a failed TLS handshake or the last
// words of an HTTP/2 connection. So the log gets the kind of the error, the client's
// address and, of a handshake, a reason in the hub's own words, but not the text (spec
// m2/hub-image, AC 4). Two texts are logged: that of an error on accepting a connection,
// which is the machine's, and that of a panic, which is a bug of the hub's, with its
// stack. Only how a text begins, before anything of a client's, makes it one of these.
type errorLogWriter struct {
	logger *slog.Logger
}

func (writer errorLogWriter) Write(line []byte) (int, error) {
	const message = "the HTTPS server reported an error"
	text := strings.TrimSuffix(string(line), "\n")
	for _, form := range serverErrorForms {
		rest, fits := strings.CutPrefix(text, form.beginning)
		if !fits {
			continue
		}
		logger := writer.logger.With("kind", string(form.kind))
		if form.hasAddress {
			var address string
			address, rest, _ = strings.Cut(rest, ": ") // which no address has in it
			logger = logger.With("source_ip", ipOf(address))
		}
		switch form.kind {
		case handshakeErrorKind:
			logger = logger.With("reason", handshakeReason(rest))
		case acceptErrorKind:
			logger = logger.With("error", rest)
		case panicErrorKind:
			const stackBeginning = "goroutine "
			panicText, stack, _ := strings.Cut(rest, "\n"+stackBeginning)
			logger = logger.With("panic", cutPanicText(panicText), "stack", cutPanicText(stackBeginning+stack))
		}
		logger.Warn(message)
		return len(line), nil
	}
	writer.logger.Warn(message, "kind", string(otherErrorKind))
	return len(line), nil
}

// cutPanicText returns text without what is over maximumPanicTextBytes.
func cutPanicText(text string) string {
	if len(text) <= maximumPanicTextBytes {
		return text
	}
	return text[:maximumPanicTextBytes] + " … (cut)"
}

// handshakeReason returns why a TLS handshake failed that ended with errorText, in words
// of the hub's own.
func handshakeReason(errorText string) string {
	for _, known := range handshakeReasons {
		if known.pattern.MatchString(errorText) {
			return known.reason
		}
	}
	return otherHandshakeReason
}
