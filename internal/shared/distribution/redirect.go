package distribution

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	// MaximumRedirectServers is how many servers the hub's list of redirect
	// servers may have.
	MaximumRedirectServers = 10
	// maximumRedirects is how many redirects one file may follow.
	maximumRedirects = 10
)

// RedirectRefusedError is why a policy of RedirectPolicy refused a redirect.
// Log it in place of the *url.Error that http.Client wraps it in, for the
// reason that WithoutURL gives.
type RedirectRefusedError struct {
	// Server is the host, and the port if there is one, that the redirect
	// leads to, as the distribution point wrote them.
	Server string
	// IsInsecure says that the redirect isn't to HTTPS. Otherwise the server
	// isn't an allowed one.
	IsInsecure bool
}

func (refusedError *RedirectRefusedError) Error() string {
	// In ASCII, because other letters can look like those of an allowed name.
	if refusedError.IsInsecure {
		return fmt.Sprintf("refused a redirect to %+q, which isn't over HTTPS", refusedError.Server)
	}
	return fmt.Sprintf("refused a redirect to %+q, which isn't the server of the release files URL or one of the redirect servers", refusedError.Server)
}

// RedirectPolicy returns the redirect policy for fetching a release's files
// from under releaseFilesURL: at most 10 redirects, each over HTTPS and to the
// server of that URL or one of redirectServers. Otherwise whoever controls the
// distribution point could send the hub or an agent to any server that it
// reaches. Servers are compared by name and port, not by address: a name that
// is pointed elsewhere fails at its certificate. AllowedServers has the list.
//
// Set the policy as the CheckRedirect of the http.Client that fetches the
// files, which asks it before it sends a request. The client asks only about
// redirects: check the first URL with NormalizeReleaseFilesURL. For a server
// that isn't allowed, or no HTTPS, the error is a *RedirectRefusedError.
func RedirectPolicy(releaseFilesURL string, redirectServers []string) func(request *http.Request, previous []*http.Request) error {
	allowedServers := make(map[string]struct{}, len(redirectServers)+1)
	for _, server := range AllowedServers(releaseFilesURL, redirectServers) {
		allowedServers[server] = struct{}{}
	}
	return func(request *http.Request, previous []*http.Request) error {
		if len(previous) > maximumRedirects {
			return fmt.Errorf("stopped after %d redirects", maximumRedirects)
		}
		if request.URL.Scheme != "https" {
			return &RedirectRefusedError{Server: request.URL.Host, IsInsecure: true}
		}
		// Allowed names are ASCII. Lowering the case makes an ASCII letter of some
		// others, while the client connects to another name for them.
		_, isAllowed := allowedServers[serverOf(request.URL)]
		if !isAllowed || !isASCII(request.URL.Host) {
			return &RedirectRefusedError{Server: request.URL.Host}
		}
		return nil
	}
}

// AllowedServers returns the servers that a redirect may lead to, in the form
// of NormalizeRedirectServer: first that of releaseFilesURL, then those of
// redirectServers without the entries that break the rules. It's empty if
// releaseFilesURL has no server, since nothing can be fetched from there. Use
// it where RedirectPolicy can't be, as in the install scripts, which get the
// list as text.
func AllowedServers(releaseFilesURL string, redirectServers []string) []string {
	address, parseError := url.Parse(releaseFilesURL)
	if parseError != nil || address.Hostname() == "" {
		return nil
	}
	servers := append(make([]string, 0, len(redirectServers)+1), serverOf(address))
	for _, redirectServer := range redirectServers {
		if server, isValid := NormalizeRedirectServer(redirectServer); isValid {
			servers = append(servers, server)
		}
	}
	return servers
}

// NormalizeRedirectServer returns the stored form of an entry of the list of
// redirect servers: a host with an optional port, under the host rules of
// NormalizeReleaseFilesURL, in lower case and without port 443. isValid is
// false, and normalized empty, for anything else, such as a URL, a wildcard or
// a port that begins with a zero.
func NormalizeRedirectServer(redirectServer string) (normalized string, isValid bool) {
	if strings.Contains(redirectServer, "/") {
		return "", false
	}
	serverURL, isValid := NormalizeReleaseFilesURL("https://" + redirectServer)
	if !isValid {
		return "", false
	}
	address, parseError := url.Parse(serverURL)
	if parseError != nil || strings.HasPrefix(address.Port(), "0") {
		return "", false
	}
	return serverOf(address), true
}

// serverOf returns the host and port of an HTTPS URL in the one form that
// servers are compared in: lower case, with the port only if it isn't 443, and
// without leading zeros, which a release files URL's port may have and which
// make no difference to a connection.
func serverOf(address *url.URL) string {
	host := strings.ToLower(address.Hostname())
	if strings.Contains(host, ":") {
		host = fmt.Sprintf("[%s]", host)
	}
	port := address.Port()
	// After an error the port stays as it is, which is safe: there is none,
	// which means 443 below, or it's too large for a number and matches only
	// itself.
	if number, parseError := strconv.Atoi(port); parseError == nil {
		port = strconv.Itoa(number)
	}
	if port == "" || port == "443" {
		return host
	}
	return fmt.Sprintf("%s:%s", host, port)
}

func isASCII(text string) bool {
	for _, character := range []byte(text) {
		if character >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// WithoutURL returns the error of an http.Client's request for the log, with
// the server in place of the whole URL, which http.Client puts into every
// error: a redirect's URL can hold a credential, as GitHub's does.
func WithoutURL(requestError error) error {
	urlError, hasURL := errors.AsType[*url.Error](requestError)
	if !hasURL {
		return requestError
	}
	cause := urlError.Err
	// The one cause that quotes the URL itself. It has no type of its own.
	if strings.HasPrefix(cause.Error(), "failed to parse Location header") {
		cause = errors.New("redirected to a URL that doesn't parse")
	}
	address, parseError := url.Parse(urlError.URL)
	if parseError != nil || address.Host == "" {
		// Too many redirects, of which the last named only a path.
		return cause
	}
	return fmt.Errorf("fetching from %+q: %w", address.Host, cause)
}
