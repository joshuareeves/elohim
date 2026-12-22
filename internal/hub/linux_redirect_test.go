//go:build integration

package hub

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"elohim/internal/shared/containertest"
)

// Integration tests for spec m1/agent-update, AC-14, on Linux. Those for
// Windows are in internal/hub/bundles.

// redirectHandler answers with statusCode and a Location header for each of
// locations, as they are.
func redirectHandler(statusCode int, locations ...string) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header()["Location"] = locations
		writer.WriteHeader(statusCode)
	})
}

// startRefusedServer starts a server that nothing may connect to, and returns
// its port and how many connections there were.
func startRefusedServer(test *testing.T, network containertest.Network) (port int, connectionCount *atomic.Int64) {
	test.Helper()
	listener := listenOn(test, network)
	connectionCount = &atomic.Int64{}
	server := &httptest.Server{Listener: listener, Config: &http.Server{
		Handler: http.NotFoundHandler(), ReadHeaderTimeout: time.Minute,
		ConnState: func(_ net.Conn, state http.ConnState) {
			if state == http.StateNew {
				connectionCount.Add(1)
			}
		},
	}}
	server.StartTLS()
	test.Cleanup(server.Close)
	return listener.Addr().(*net.TCPAddr).Port, connectionCount
}

// AC-14: with curl and with wget, the bundle follows a redirect only over
// HTTPS and only to the server of the release files URL or one that was on the
// hub's list when the bundle was made. It connects to no other, names it, and
// shows nothing else of where the redirect led.
func TestLinuxBundleFollowsRedirectsOnlyToKnownServers(test *testing.T) {
	test.Parallel()
	environment := newInstallEnvironment(test, []byte("stands in for the agent: nothing in this test gets it"))
	listedServer := startReleaseServer(test, environment.network)
	refusedPort, connectionCount := startRefusedServer(test, environment.network)
	machine := environment.startMachine(test)
	// All names lead to the same address, so that only the rule keeps the
	// bundle from the refused server. Its own entries on the list are there for
	// names that look like them: no redirect in this test leads to one.
	for _, host := range []string{"files.example.com", "nas.example.com", "evil-files.example.com", "files.example.com.evil.example"} {
		machine.MustRun(test, "sh", "-c", `echo "$1 $2" >>/etc/hosts`, "sh", environment.network.Gateway, host)
	}
	// What root has set up for other downloads doesn't count.
	machine.WriteFile(test, "/root/.curlrc", "location\n")
	machine.WriteFile(test, "/root/.wgetrc", "max_redirect = 20\n")
	// To a shell, an IPv6 address in brackets is a pattern for such a name.
	machine.MustRun(test, "mkdir", "/opt/folder", "/opt/other-wget")
	machine.WriteFile(test, "/opt/folder/1", "")

	// The server's name is in other case, so it's also seen that a path stays on
	// this server however the setting is written.
	changeServers := func(redirectServers string) {
		change := fmt.Sprintf(`{"releaseFilesUrl": "%s/releases", "releaseRedirectServers": %s}`,
			strings.Replace(environment.releaseServer.url, "example", "Example", 1), redirectServers)
		if status, body := patchSettings(test, environment.hub.address, change); status != http.StatusOK {
			test.Fatalf("PATCH /api/v1/settings = %d %s, want 200", status, body)
		}
		waitForReleaseStatus(test, environment.hub.address, `"status":"verified"`, time.Minute)
	}
	listedName := strings.TrimPrefix(listedServer.url, "https://")
	changeServers(fmt.Sprintf(`["%s", "files.example.com:%d", "files.example.com", "[2001:db8::1]"]`, listedName, refusedPort))
	registered := environment.register(test, machine.Address)
	bundle := registered.Bundle
	changeServers("[]")
	bundleWithoutList := environment.issueToken(test, registered.MachineID).Bundle

	// A download that arrives isn't the agent, so it never gets any further.
	downloaded := []byte("not the agent")
	wantDownloaded := fmt.Sprintf("Its SHA-256 is %s,", hashOf(downloaded))
	environment.releaseServer.serve("/secret/file", fileHandler(downloaded))
	// From hop 1 it's ten more redirects to a file.
	for hop := 1; hop <= 10; hop++ {
		environment.releaseServer.serve(fmt.Sprintf("/secret/hop/%d", hop), redirectHandler(http.StatusFound, fmt.Sprintf("/secret/hop/%d", hop+1)))
	}
	environment.releaseServer.serve("/secret/hop/11", fileHandler(downloaded))
	refusedServer := fmt.Sprintf("nas.example.com:%d", refusedPort)
	refusedURL := fmt.Sprintf("https://%s/secret", refusedServer)
	listedServer.serve("/secret/listed", fileHandler(downloaded))
	listedServer.serve("/secret/to-listed", redirectHandler(http.StatusFound, "/secret/listed"))
	listedServer.serve("/secret/away", redirectHandler(http.StatusFound, refusedURL))
	listedServer.serve("/secret/missing", http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Comment", "secret")
		http.NotFound(writer, request)
	}))
	listedURL := func(path string) string { return fmt.Sprintf("%s/secret/%s", listedServer.url, path) }

	refusal := func(server string) string {
		return fmt.Sprintf("Refused a redirect to %s. Only HTTPS to the servers that Elohim allows is followed. "+
			"If it is the right one, add it to Redirect servers in Elohim, under Settings, Agent distribution, and get a new bundle.", server)
	}
	const (
		unnamed     = "a URL without a proper server name"
		notOneURL   = "redirected the download, but not to exactly one URL."
		tooMany     = "redirected the download more than 10 times."
		notGNUWget  = "it is not GNU wget: install curl and paste this again."
		defaultPath = "PATH=/usr/bin:/usr/sbin"
	)
	type redirectCase struct {
		bundle string
		answer http.Handler
		want   string
		// wantWget is for wget where it differs from want.
		wantWget string
	}
	cases := map[string]redirectCase{
		"the tenth redirect":    {bundle, redirectHandler(http.StatusFound, "/secret/hop/2"), wantDownloaded, ""},
		"the eleventh redirect": {bundle, redirectHandler(http.StatusFound, "/secret/hop/1"), tooMany, ""},
		// curl shows only the first one.
		"two URLs, the first one refused":  {bundle, redirectHandler(http.StatusFound, refusedURL, "/secret/file"), refusal(refusedServer), notOneURL},
		"two URLs, the second one refused": {bundle, redirectHandler(http.StatusFound, "/secret/file", refusedURL), wantDownloaded, notOneURL},
		"no URL":                           {bundle, redirectHandler(http.StatusFound), notOneURL, ""},
		"an empty URL":                     {bundle, redirectHandler(http.StatusFound, ""), notOneURL, ""},
		"a path":                           {bundle, redirectHandler(http.StatusFound, "/secret/file"), wantDownloaded, ""},
		"a path on the listed server":      {bundle, redirectHandler(http.StatusFound, listedURL("to-listed")), wantDownloaded, ""},
		"a listed server without the file": {bundle, redirectHandler(http.StatusFound, listedURL("missing")), "error: 404", "ERROR 404"},
		// It's asked, but there is no way to it from the machine.
		"a listed IPv6 address": {
			bundle, redirectHandler(http.StatusFound, "https://[2001:db8::1]/secret"), "curl: (7)", "Network is unreachable",
		},
		"a second redirect that leaves the list": {bundle, redirectHandler(http.StatusFound, listedURL("away")), refusal(refusedServer), ""},
		"a path with an empty list":              {bundleWithoutList, redirectHandler(http.StatusFound, "/secret/file"), wantDownloaded, ""},
		"another server with an empty list":      {bundleWithoutList, redirectHandler(http.StatusFound, listedURL("listed")), refusal(listedName), ""},
	}
	for _, statusCode := range []int{301, 302, 303, 307, 308} {
		cases[fmt.Sprintf("a listed server, by %d", statusCode)] = redirectCase{bundle, redirectHandler(statusCode, listedURL("listed")), wantDownloaded, ""}
	}
	// PORT is the refused server's.
	for name, refused := range map[string]struct{ location, wantServer string }{
		"another port":                        {"https://example.com:PORT/secret", "example.com:PORT"},
		"another host":                        {"https://nas.example.com:PORT/secret", "nas.example.com:PORT"},
		"a longer end":                        {"https://files.example.com.evil.example:PORT/secret", "files.example.com.evil.example:PORT"},
		"a longer beginning":                  {"https://evil-files.example.com:PORT/secret", "evil-files.example.com:PORT"},
		"a listed name in other case":         {"https://FILES.example.com:PORT/secret", "FILES.example.com:PORT"},
		"a listed server with port 443":       {"https://files.example.com:443/secret", "files.example.com:443"},
		"a listed URL in the path":            {"https://nas.example.com:PORT/https://files.example.com/secret", "nas.example.com:PORT"},
		"a listed server without HTTPS":       {"http://files.example.com:PORT/secret", "files.example.com:PORT"},
		"a server without a scheme":           {"//nas.example.com:PORT/secret", "nas.example.com:PORT"},
		"a listed name as user":               {"https://files.example.com@nas.example.com:PORT/secret", unnamed},
		"a user of a listed server":           {"https://secret@files.example.com:PORT/", unnamed},
		"a file":                              {"file:///secret", unnamed},
		"a control character in the name":     {"https://nas\x1b[31m.example.com:PORT/secret", unnamed},
		"a Kelvin sign in the name":           {"https://\u212aas.example.com:PORT/secret", unnamed},
		"a control character in the path":     {"https://files.example.com:PORT/\x1b[31msecret", "files.example.com:PORT"},
		"a space in the path":                 {"https://files.example.com:PORT/secret file", "files.example.com:PORT"},
		"a letter in the path, but not ASCII": {"https://files.example.com:PORT/\u212asecret", "files.example.com:PORT"},
	} {
		withPort := strings.NewReplacer("PORT", strconv.Itoa(refusedPort))
		cases[name] = redirectCase{
			bundle, redirectHandler(http.StatusFound, withPort.Replace(refused.location)), refusal(withPort.Replace(refused.wantServer)), "",
		}
	}

	runBundle := func(test *testing.T, pasted, path, want string) {
		test.Helper()
		result := machine.Run(test, containertest.Command{
			Arguments: []string{"sh", "-c", "cd /opt/folder && exec bash"}, Input: pasted, Environment: []string{path},
		})
		for _, wanted := range []string{want, "nothing on this machine was changed"} {
			if result.ExitCode == 0 || !strings.Contains(result.Output, wanted) {
				test.Errorf("the bundle ended with exit code %d and wrote\n%s\nwant it to fail and to write %q", result.ExitCode, result.Output, wanted)
			}
		}
		if strings.Contains(result.Output, "secret") || strings.Contains(result.Output, "\x1b") {
			test.Errorf("the bundle wrote %q, want nothing of the redirect but the server", result.Output)
		}
		if connections := connectionCount.Swap(0); connections != 0 {
			test.Errorf("the refused server got %d connections, want none", connections)
		}
	}
	for _, downloader := range []string{"curl", "wget"} {
		if downloader == "wget" {
			machine.MustRun(test, "rm", "/usr/bin/curl")
		}
		before := installedFiles(test, machine)
		for name, testCase := range cases {
			test.Run(fmt.Sprintf("%s, %s", downloader, name), func(test *testing.T) {
				environment.releaseServer.serve(agentFilePath("0.3.0", runtime.GOARCH), testCase.answer)
				want := testCase.want
				if downloader == "wget" && testCase.wantWget != "" {
					want = testCase.wantWget
				}
				runBundle(test, testCase.bundle, defaultPath, want)
			})
		}
		checkUnchanged(test, before, installedFiles(test, machine))
	}

	// One that doesn't know the options, and one that takes them and says
	// nothing, so it may have followed any redirect.
	for name, script := range map[string]string{
		"refuses the options": "#!/bin/sh\necho 'unrecognized option: max-redirect=0' >&2\nexit 1\n",
		"ignores the options": "#!/bin/sh\nexit 0\n",
	} {
		test.Run(fmt.Sprintf("another wget, which %s", name), func(test *testing.T) {
			machine.WriteFile(test, "/opt/other-wget/wget", script)
			machine.MustRun(test, "chmod", "0755", "/opt/other-wget/wget")
			runBundle(test, bundle, "PATH=/opt/other-wget:/usr/bin:/usr/sbin", notGNUWget)
		})
	}
}
