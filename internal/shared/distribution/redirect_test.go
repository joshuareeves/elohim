package distribution

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// Tests for spec m1/agent-update; AC numbers refer to it.

// AC-13, and AC-8 of m1/release-manifest: a redirect is followed only over
// HTTPS, to the server of the release files URL or a listed one, and the
// eleventh isn't. A refusal names the server and nothing else of the URL.
func TestRedirectPolicy(test *testing.T) {
	const releaseFilesURL = "https://releases.example.com/elohim"
	listed := []string{"assets.example.com", "iko.example.com", "Mirror.example.com:8443", "default.example.com:443", "[2001:db8::1]"}
	for name, testCase := range map[string]struct {
		target        string
		redirectCount int
		// wantServer is the server that the refusal names; "" is no refusal.
		wantServer string
	}{
		"the server itself":              {"https://releases.example.com/other", 1, ""},
		"the server with port 443":       {"https://releases.example.com:443/other", 1, ""},
		"a listed server":                {"https://assets.example.com/file", 1, ""},
		"a listed server, the tenth":     {"https://assets.example.com/file", 10, ""},
		"a listed server in other case":  {"https://ASSETS.example.com/file", 1, ""},
		"an entry in other case":         {"https://mirror.example.com:8443/file", 1, ""},
		"an entry with port 443":         {"https://default.example.com/file", 1, ""},
		"a listed server with port 443":  {"https://assets.example.com:443/file", 1, ""},
		"a listed server, an empty port": {"https://assets.example.com:/file", 1, ""},
		"a listed IPv6 address":          {"https://[2001:DB8::1]/file", 1, ""},

		"another host":                  {"https://nas.example.com/file", 1, "nas.example.com"},
		"another port of the server":    {"https://releases.example.com:8443/file", 1, "releases.example.com:8443"},
		"another port of a listed one":  {"https://assets.example.com:8443/file", 1, "assets.example.com:8443"},
		"no port where one is listed":   {"https://mirror.example.com/file", 1, "mirror.example.com"},
		"a longer end":                  {"https://assets.example.com.evil.example/file", 1, "assets.example.com.evil.example"},
		"a longer beginning":            {"https://evil-assets.example.com/file", 1, "evil-assets.example.com"},
		"a subdomain":                   {"https://evil.assets.example.com/file", 1, "evil.assets.example.com"},
		"a shorter name":                {"https://example.com/file", 1, "example.com"},
		"a listed name as user":         {"https://assets.example.com@nas.example.com/file", 1, "nas.example.com"},
		"a listed name in the path":     {"https://nas.example.com/assets.example.com", 1, "nas.example.com"},
		"a listed server without HTTPS": {"http://assets.example.com/file", 1, "assets.example.com"},
		"the server without HTTPS":      {"http://releases.example.com:443/file", 1, "releases.example.com:443"},
		"another scheme":                {"ftp://assets.example.com/file", 1, "assets.example.com"},
		// In lower case they are an ASCII i and k, but the connection would go
		// to other names.
		"a capital I with a dot, escaped": {"https://%C4%B0ko.example.com/file", 1, "\u0130ko.example.com"},
		"a capital I with a dot":          {"https://\u0130ko.example.com/file", 1, "\u0130ko.example.com"},
		"a Kelvin sign, escaped":          {"https://i%E2%84%AAo.example.com/file", 1, "i\u212ao.example.com"},
		"a Kelvin sign":                   {"https://i\u212ao.example.com/file", 1, "i\u212ao.example.com"},
	} {
		target, parseError := url.Parse(testCase.target)
		if parseError != nil {
			test.Fatal(parseError)
		}
		// Before the first redirect there was one request, and so on.
		redirectError := RedirectPolicy(releaseFilesURL, listed)(&http.Request{URL: target}, make([]*http.Request, testCase.redirectCount))
		refused, isRefused := errors.AsType[*RedirectRefusedError](redirectError)
		if isRefused != (testCase.wantServer != "") || isRefused != (redirectError != nil) {
			test.Errorf("%s: %v, want it followed: %t", name, redirectError, testCase.wantServer == "")
			continue
		}
		if !isRefused {
			continue
		}
		if refused.Server != testCase.wantServer || refused.IsInsecure != (target.Scheme != "https") || strings.Contains(refused.Error(), "/") {
			test.Errorf("%s: refused as %+v with %q, want only the server %s named", name, refused, refused, testCase.wantServer)
		}
	}
}

// AC-13: a release files URL whose port has leading zeros, which its rules
// allow, matches its own server however that is written.
func TestRedirectPolicyReadsThePortOfTheReleaseFilesURL(test *testing.T) {
	for _, testCase := range []struct {
		releaseFilesURL, target string
		isFollowed              bool
	}{
		{"https://releases.example.com:08443", "https://releases.example.com:08443/file", true},
		{"https://releases.example.com:08443", "https://releases.example.com:8443/file", true},
		{"https://releases.example.com:0443", "https://releases.example.com/file", true},
		{"https://releases.example.com", "https://releases.example.com:0443/file", true},
		{"https://releases.example.com:08443", "https://releases.example.com/file", false},
		{"https://releases.example.com", "https://releases.example.com:0/file", false},
		// No server at all isn't one that a redirect can match.
		{"", "https:///file", false},
		{"https://[", "https:///file", false},
	} {
		target, parseError := url.Parse(testCase.target)
		if parseError != nil {
			test.Fatal(parseError)
		}
		redirectError := RedirectPolicy(testCase.releaseFilesURL, nil)(&http.Request{URL: target}, make([]*http.Request, 1))
		if (redirectError == nil) != testCase.isFollowed {
			test.Errorf("from %q to %s: %v, want it followed: %t", testCase.releaseFilesURL, testCase.target, redirectError, testCase.isFollowed)
		}
	}
}

// AC-14: the list for the install scripts is that of the policy, in the form
// it compares, with the server of the release files URL first.
func TestAllowedServers(test *testing.T) {
	redirectServers := []string{"Assets.example.com:443", "*.example.com", "", "[2001:DB8::1]:8443"}
	want := []string{"releases.example.com:8443", "assets.example.com", "[2001:db8::1]:8443"}
	if servers := AllowedServers("https://Releases.example.com:08443/elohim", redirectServers); !slices.Equal(servers, want) {
		test.Errorf("the allowed servers are %q, want %q", servers, want)
	}
	// Without a first server there is nothing that a redirect could come from.
	for _, releaseFilesURL := range []string{"", "https://", "https://["} {
		if servers := AllowedServers(releaseFilesURL, redirectServers); len(servers) != 0 {
			test.Errorf("for the release files URL %q the allowed servers are %q, want none", releaseFilesURL, servers)
		}
	}
}

// AC-13: a refusal shows letters that look like others by their number.
func TestRedirectRefusedErrorIsASCII(test *testing.T) {
	for _, isInsecure := range []bool{false, true} {
		refused := &RedirectRefusedError{Server: "i\u212ao.example.com", IsInsecure: isInsecure}
		if !strings.Contains(refused.Error(), `"i\u212ao.example.com"`) {
			test.Errorf("the refusal is %s, want the Kelvin sign by its number", refused)
		}
	}
}

// failingTransport redirects each request to the next of targets, and fails
// the one after the last.
type failingTransport struct {
	targets []string
	failure error
}

func (transport *failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	if len(transport.targets) == 0 {
		return nil, transport.failure
	}
	target := transport.targets[0]
	transport.targets = transport.targets[1:]
	return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {target}}, Body: http.NoBody}, nil
}

// AC-13: of a request that failed, the log gets the server and why, but
// nothing else of the URL that a redirect led to.
func TestWithoutURL(test *testing.T) {
	failure := errors.New("the connection broke")
	for name, testCase := range map[string]struct {
		targets []string
		want    string
	}{
		"no redirect":                        {nil, `fetching from "releases.example.com": the connection broke`},
		"after a redirect":                   {[]string{"https://user:secret@assets.example.com:8443/secret?sig=secret"}, `fetching from "assets.example.com:8443": the connection broke`},
		"too many redirects":                 {slices.Repeat([]string{"https://assets.example.com/secret"}, 11), `fetching from "assets.example.com": stopped after 10 redirects`},
		"too many redirects within a server": {slices.Repeat([]string{"/secret"}, 11), "stopped after 10 redirects"},
		"a URL that doesn't parse": {
			[]string{"https://assets.example.com/%zz?sig=secret"}, `fetching from "releases.example.com": redirected to a URL that doesn't parse`,
		},
	} {
		client := &http.Client{
			Transport:     &failingTransport{targets: testCase.targets, failure: failure},
			CheckRedirect: RedirectPolicy("https://releases.example.com", []string{"assets.example.com", "assets.example.com:8443"}),
		}
		request, requestError := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://releases.example.com/file", nil)
		if requestError != nil {
			test.Fatal(requestError)
		}
		response, getError := client.Do(request)
		if getError == nil {
			_ = response.Body.Close() // the test fails anyway
			test.Fatalf("%s: the request succeeded", name)
		}
		logged := WithoutURL(getError)
		if logged.Error() != testCase.want {
			test.Errorf("%s: logged %q, want %q", name, logged, testCase.want)
		}
		if errors.Is(getError, failure) != errors.Is(logged, failure) {
			test.Errorf("%s: the cause is no longer in %v", name, logged)
		}
	}
	if logged := WithoutURL(failure); !errors.Is(logged, failure) || logged.Error() != failure.Error() {
		test.Errorf("an error without a URL becomes %v, want it unchanged", logged)
	}
}

// AC-13: the eleventh redirect isn't followed, but that isn't the list's doing.
func TestRedirectPolicyStopsAfterTen(test *testing.T) {
	target, parseError := url.Parse("https://releases.example.com/file")
	if parseError != nil {
		test.Fatal(parseError)
	}
	redirectError := RedirectPolicy("https://releases.example.com", nil)(&http.Request{URL: target}, make([]*http.Request, 11))
	if _, isRefused := errors.AsType[*RedirectRefusedError](redirectError); redirectError == nil || isRefused {
		test.Errorf("the eleventh redirect gives %v, want an error that isn't a refused server", redirectError)
	}
}

// AC-13: an entry that breaks the rules matches nothing, not even what it
// seems to say, and doesn't keep the others from working.
func TestRedirectPolicyIgnoresMalformedEntries(test *testing.T) {
	policy := RedirectPolicy("https://releases.example.com", []string{
		"", "*", "*.example.com", "https://url.example.com", "path.example.com/", "user@name.example.com", "good.example.com",
	})
	for target, isFollowed := range map[string]bool{
		"https:///file": false, "https://any.example.com/file": false, "https://url.example.com/file": false,
		"https://path.example.com/file": false, "https://name.example.com/file": false, "https://good.example.com/file": true,
	} {
		address, parseError := url.Parse(target)
		if parseError != nil {
			test.Fatal(parseError)
		}
		if redirectError := policy(&http.Request{URL: address}, make([]*http.Request, 1)); (redirectError == nil) != isFollowed {
			test.Errorf("%s: %v, want it followed: %t", target, redirectError, isFollowed)
		}
	}
}

// AC-13: an entry is stored in lower case and without port 443, and only a
// host with an optional port is one.
func TestNormalizeRedirectServer(test *testing.T) {
	for input, wantStored := range map[string]string{
		"release-assets.githubusercontent.com": "release-assets.githubusercontent.com",
		"Assets.Example.COM":                   "assets.example.com",
		"assets.example.com:443":               "assets.example.com",
		"assets.example.com:8443":              "assets.example.com:8443",
		"my_registry":                          "my_registry",
		"192.0.2.10:8443":                      "192.0.2.10:8443",
		"[2001:DB8::1]":                        "[2001:db8::1]",
		"[2001:DB8::1]:443":                    "[2001:db8::1]",
		"[2001:DB8::1]:8443":                   "[2001:db8::1]:8443",
	} {
		if normalized, isValid := NormalizeRedirectServer(input); !isValid || normalized != wantStored {
			test.Errorf("%q gives %q, valid %t, want %q", input, normalized, isValid, wantStored)
		}
	}
	for _, refused := range []string{
		"", "*", "*.example.com", "https://assets.example.com", "assets.example.com/", "assets.example.com/releases", "/releases",
		"user@assets.example.com", "assets.example.com?", "assets.example.com#top", "assets.example.com:", "assets.example.com:port",
		"assets.example.com:08443", "assets.example.com:0443", "assets.example.com:0", "[2001:db8::1]:0443", "g\u0130thub.com", "g%C4%B0thub.com",
		"assets example.com", " assets.example.com", "assets.example.com\n", "bücher.example", "2001:db8::1", "[:::]",
		"a.example.com,b.example.com", strings.Repeat("a", 2048),
	} {
		if normalized, isValid := NormalizeRedirectServer(refused); isValid || normalized != "" {
			test.Errorf("%q gives %q, valid %t, want it refused", refused, normalized, isValid)
		}
	}
}
