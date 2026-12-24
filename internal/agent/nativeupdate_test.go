package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/protobuf/proto"

	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/release"
	"elohim/internal/shared/release/releasetest"
)

// Tests for spec m1/agent-update, AC-5, AC-6 and AC-7: the native installer on
// a folder of the test's own, as on Linux and, with stand-ins for what Windows
// does, as on Windows.

const (
	testProgramFileName = "elohim-agent-linux-amd64"
	oldProgramContent   = "the program that runs"
	newProgramContent   = "the release's program"
	// testProgramPath is where the distribution point has the new program.
	testProgramPath = "/releases/v0.3.0/elohim-agent-linux-amd64"
)

// testInstallation is an installed program and the installer that updates it.
type testInstallation struct {
	folder    string
	installer *nativeInstaller
	logs      *synchronizedBuffer
	// replacements is how often the agent was told to end.
	replacements int
}

// newTestInstallation returns an installation as on operatingSystem, beside
// which an installer's temporary file lies, that fetches with client.
func newTestInstallation(test *testing.T, operatingSystem string, client *http.Client) *testInstallation {
	test.Helper()
	installation := &testInstallation{folder: test.TempDir(), logs: &synchronizedBuffer{}}
	// As on an installed machine, which shows whether the mode is kept.
	writeProgramFile(test, installation.path(""), oldProgramContent, 0o755)
	writeProgramFile(test, installation.path(".new.aB3dE6"), "an installer is writing this", 0o600)
	installation.installer = &nativeInstaller{
		program: installation.path(""), operatingSystem: operatingSystem, checkRestartable: func() error { return nil },
		client: client, maximumBytes: maximumProgramBytes, createFile: createNewFile, rename: os.Rename,
		notifyReplaced: func() { installation.replacements++ }, logger: slog.New(slog.NewJSONHandler(installation.logs, nil)),
	}
	return installation
}

// path returns the program's path with suffix after it.
func (installation *testInstallation) path(suffix string) string {
	return filepath.Join(installation.folder, fmt.Sprintf("elohim-agent%s", suffix))
}

// fileText is what files returns for a file that was given mode.
func fileText(mode fs.FileMode, content string) string {
	return fmt.Sprintf("%04o %s", fileModeOnThisSystem(mode), content)
}

// files returns what is in the folder: each name with its mode and content.
func (installation *testInstallation) files(test *testing.T) map[string]string {
	test.Helper()
	entries, listError := os.ReadDir(installation.folder)
	if listError != nil {
		test.Fatal(listError)
	}
	files := make(map[string]string, len(entries))
	for _, entry := range entries {
		details, inspectError := entry.Info()
		if inspectError != nil {
			test.Fatal(inspectError)
		}
		if entry.IsDir() {
			files[entry.Name()] = "a folder"
			continue
		}
		content, readError := os.ReadFile(filepath.Join(installation.folder, entry.Name()))
		if readError != nil {
			test.Fatal(readError)
		}
		files[entry.Name()] = fmt.Sprintf("%04o %s", details.Mode().Perm(), content)
	}
	return files
}

func writeProgramFile(test *testing.T, path, content string, mode fs.FileMode) {
	test.Helper()
	if writeError := os.WriteFile(path, []byte(content), mode); writeError != nil {
		test.Fatal(writeError)
	}
	// The umask may have taken some of it away.
	if modeError := os.Chmod(path, mode); modeError != nil {
		test.Fatal(modeError)
	}
}

// programUpdate is the update to a release whose program for this agent is
// newProgramContent, at the distribution point with this address.
func programUpdate(distributionPointURL string) Update {
	programHash := sha256.Sum256([]byte(newProgramContent))
	return Update{
		ID: "update1", Version: "0.3.0", ReleaseFilesURL: fmt.Sprintf("%s/releases", distributionPointURL),
		Artifact: release.Artifact{FileName: testProgramFileName, SHA256: hex.EncodeToString(programHash[:])},
	}
}

// roundTripper is a distribution point without a network, for tests whose
// clock is a synctest bubble's.
type roundTripper func(request *http.Request) (*http.Response, error)

func (tripper roundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return tripper(request)
}

// answerWith answers every request with body.
func answerWith(body io.Reader) roundTripper {
	return func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, ContentLength: -1, Body: io.NopCloser(body)}, nil
	}
}

// newProgramClient fetches the new program, whatever it asks for.
func newProgramClient() *http.Client {
	return &http.Client{Transport: roundTripper(func(*http.Request) (*http.Response, error) {
		return answerWith(strings.NewReader(newProgramContent))(nil)
	})}
}

// AC-5, AC-6, AC-7: the downloaded program is put in the old one's place,
// after redirects within HTTPS, and only then the agent is told to end. On
// Linux every user may run it and nothing is left beside it; on Windows the
// old one is. What an update that died left is replaced, and an installer's
// file isn't touched.
func TestNativeUpdateReplacesTheProgram(test *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == testProgramPath {
			http.Redirect(writer, request, "/assets/1", http.StatusFound)
			return
		}
		_, _ = io.WriteString(writer, newProgramContent) // a failed write fails the download
	}))
	defer server.Close()
	for operatingSystem, testCase := range map[string]struct {
		leftovers []string
		want      map[string]string
	}{
		"linux": {
			leftovers: []string{".new.update"},
			want:      map[string]string{"elohim-agent": fileText(0o755, newProgramContent)},
		},
		"windows": {
			leftovers: []string{".new", ".old"},
			want: map[string]string{
				// Modes are Linux' own: this one shows that none was set.
				"elohim-agent": fileText(0o600, newProgramContent), "elohim-agent.old": fileText(0o755, oldProgramContent),
			},
		},
	} {
		test.Run(operatingSystem, func(test *testing.T) {
			installation := newTestInstallation(test, operatingSystem, server.Client())
			testCase.want["elohim-agent.new.aB3dE6"] = fileText(0o600, "an installer is writing this")
			for _, suffix := range testCase.leftovers {
				writeProgramFile(test, installation.path(suffix), strings.Repeat("from an earlier update", 10), 0o755)
			}
			var filesAtTheEnd map[string]string
			notifyReplaced := installation.installer.notifyReplaced
			installation.installer.notifyReplaced = func() {
				filesAtTheEnd = installation.files(test)
				notifyReplaced()
			}

			if installError := installation.installer.install(context.Background(), programUpdate(server.URL)); installError != nil {
				test.Fatal(installError)
			}
			if installation.replacements != 1 || !maps.Equal(filesAtTheEnd, testCase.want) {
				test.Errorf("the agent was told to end %d times, with the files %q; want once, with %q", installation.replacements, filesAtTheEnd, testCase.want)
			}
		})
	}
}

// redirectingClient returns a client for a network without servers, on which
// the program at programUpdate("https://releases.example.com") is redirected
// to each of targets in turn and is at the last one. requested gets the host
// of every request.
func redirectingClient(requested *[]string, targets ...string) *http.Client {
	redirects := make(map[string]string, len(targets))
	address := fmt.Sprintf("https://releases.example.com%s", testProgramPath)
	for _, target := range targets {
		redirects[address] = target
		address = target
	}
	return &http.Client{Transport: roundTripper(func(request *http.Request) (*http.Response, error) {
		*requested = append(*requested, request.URL.Host)
		target, isRedirected := redirects[request.URL.String()]
		if isRedirected {
			return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {target}}, Body: http.NoBody}, nil
		}
		return answerWith(strings.NewReader(newProgramContent))(request)
	})}
}

// AC-13: a download follows a redirect to the server of the release files URL
// and to one that the hub listed, and to no other: that one gets no request,
// nothing is installed, the hub gets a code of its own, and the log names the
// server but nothing else of the URL.
func TestNativeUpdateFollowsRedirectsOnlyToKnownServers(test *testing.T) {
	listed := []string{"assets.example.com"}
	for name, testCase := range map[string]struct {
		redirectServers []string
		targets         []string
		wantRequests    []string
		// wantRefused is the server that is refused; "" is none.
		wantRefused string
	}{
		"a listed server": {
			listed, []string{"https://assets.example.com/1?sig=a%2Fb"}, []string{"releases.example.com", "assets.example.com"}, "",
		},
		"a listed server, beside entries that aren't servers": {
			[]string{"", "*", "https://assets.example.com", "assets.example.com"},
			[]string{"https://assets.example.com/1"}, []string{"releases.example.com", "assets.example.com"}, "",
		},
		"no list, the same server": {
			nil, []string{"https://releases.example.com/1"}, []string{"releases.example.com", "releases.example.com"}, "",
		},
		"no list, another server": {
			nil, []string{"https://assets.example.com/secret"}, []string{"releases.example.com"}, "assets.example.com",
		},
		"only an entry that isn't a server": {
			[]string{"*.example.com"}, []string{"https://assets.example.com/secret"}, []string{"releases.example.com"}, "assets.example.com",
		},
		"another host": {
			listed, []string{"https://nas.example.com/secret"}, []string{"releases.example.com"}, "nas.example.com",
		},
		"another port": {
			listed, []string{"https://assets.example.com:8443/secret"}, []string{"releases.example.com"}, "assets.example.com:8443",
		},
		"a name that begins like a listed one": {
			listed, []string{"https://assets.example.com.evil.example/secret"}, []string{"releases.example.com"}, "assets.example.com.evil.example",
		},
		"a name that ends like a listed one": {
			listed, []string{"https://evil-assets.example.com/secret"}, []string{"releases.example.com"}, "evil-assets.example.com",
		},
		"a second redirect that leaves the list": {
			listed, []string{"https://assets.example.com/1", "https://nas.example.com/secret"},
			[]string{"releases.example.com", "assets.example.com"}, "nas.example.com",
		},
		"a listed server without HTTPS": {
			listed, []string{"http://assets.example.com/secret"}, []string{"releases.example.com"}, "assets.example.com",
		},
	} {
		test.Run(name, func(test *testing.T) {
			var requested []string
			installation := newTestInstallation(test, "linux", redirectingClient(&requested, testCase.targets...))
			filesBefore := installation.files(test)
			update := programUpdate("https://releases.example.com")
			update.ReleaseRedirectServers = testCase.redirectServers

			installError := installation.installer.install(context.Background(), update)
			if !slices.Equal(requested, testCase.wantRequests) {
				test.Errorf("requested %q, want %q", requested, testCase.wantRequests)
			}
			if testCase.wantRefused == "" {
				if installError != nil || installation.replacements != 1 {
					test.Errorf("the update gave %v and replaced the program %d times, want it installed", installError, installation.replacements)
				}
				return
			}
			if failure := updateFailureOf(context.Background(), installError); failure != agentprotocol.UpdateFailure_UPDATE_FAILURE_REDIRECT_REFUSED {
				test.Errorf("the update failed with %v (%v), want the redirect refused", failure, installError)
			}
			if files := installation.files(test); installation.replacements != 0 || !maps.Equal(files, filesBefore) {
				test.Errorf("the files are %q, want them unchanged at %q", files, filesBefore)
			}
			// The updater logs this text.
			reason := fmt.Sprint(installError)
			if !strings.Contains(reason, fmt.Sprintf("%q", testCase.wantRefused)) || strings.Contains(reason, "secret") {
				test.Errorf("the reason is %s, want %s named and nothing else of the URL", reason, testCase.wantRefused)
			}
		})
	}
}

// AC-13: a download that fails after an allowed redirect is logged with the
// server and why, but not with the rest of the URL.
func TestNativeUpdateLogsNoURLOfARedirect(test *testing.T) {
	const redirectedURL = "https://assets.example.com/secret?sig=secret"
	redirectTo := func(target string) *http.Response {
		return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {target}}, Body: http.NoBody}
	}
	for name, testCase := range map[string]struct {
		// answer is that of the server that the download is redirected to.
		answer  func() (*http.Response, error)
		wantLog string
	}{
		"a broken connection":      {func() (*http.Response, error) { return nil, errors.New("the connection broke") }, "the connection broke"},
		"the eleventh redirect":    {func() (*http.Response, error) { return redirectTo(redirectedURL), nil }, "stopped after 10 redirects"},
		"a URL that doesn't parse": {func() (*http.Response, error) { return redirectTo("https://assets.example.com/%zz?sig=secret"), nil }, "doesn't parse"},
	} {
		test.Run(name, func(test *testing.T) {
			installation := newTestInstallation(test, "linux", &http.Client{Transport: roundTripper(func(request *http.Request) (*http.Response, error) {
				if request.URL.Host == "assets.example.com" {
					return testCase.answer()
				}
				return redirectTo(redirectedURL), nil
			})})
			update := programUpdate("https://releases.example.com")
			update.ReleaseRedirectServers = []string{"assets.example.com"}
			installError := installation.installer.install(context.Background(), update)
			if failure := updateFailureOf(context.Background(), installError); failure != agentprotocol.UpdateFailure_UPDATE_FAILURE_DOWNLOAD_FAILED {
				test.Errorf("the update failed with %v, want the download failed", failure)
			}
			// The updater logs this text.
			reason := fmt.Sprint(installError)
			if !strings.Contains(reason, testCase.wantLog) || !strings.Contains(reason, `"assets.example.com"`) || strings.Contains(reason, "secret") {
				test.Errorf("the reason is %s, want the server and %q, and nothing else of the URL", reason, testCase.wantLog)
			}
		})
	}
}

// AC-5, AC-6, AC-7 (settled: each with a test): whatever goes wrong before
// the swap, and an agent that is told to stop, leaves the program and
// everything beside it as they were, on both systems. The agent goes on, and
// the hub gets a code for the reason.
func TestNativeUpdateThatFailsChangesNothing(test *testing.T) {
	insecureServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(writer, newProgramContent) // the test fails anyway if this is fetched
	}))
	defer insecureServer.Close()
	serveProgram := func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(writer, newProgramContent) // a failed write fails the download
	}
	// writeHalf sends the first 8 bytes of an answer, so that the agent reads
	// them.
	writeHalf := func(writer http.ResponseWriter) {
		_, _ = io.WriteString(writer, newProgramContent[:8])
		_ = http.NewResponseController(writer).Flush() // a failed write fails the download
	}
	waitForHangup := func(request *http.Request) {
		select {
		case <-request.Context().Done():
		case <-time.After(testTimeout):
		}
	}
	type failingCase struct {
		// handler is the distribution point; nil serves the right program.
		handler http.HandlerFunc
		// prepare changes the installation before the update.
		prepare func(test *testing.T, installation *testInstallation)
		// stopsInTheMiddle has the agent stopped once it has read the start of
		// the answer.
		stopsInTheMiddle bool
		// operatingSystem is the only one that the case is for; "" is both.
		operatingSystem string
		want            agentprotocol.UpdateFailure
	}
	// pipeInPlaceOfTheFile makes the temporary file, but writes to a pipe.
	pipeInPlaceOfTheFile := func(test *testing.T, installation *testInstallation) (reader *os.File) {
		reader, writer, pipeError := os.Pipe()
		if pipeError != nil {
			test.Fatal(pipeError)
		}
		installation.installer.createFile = func(path string) (*os.File, error) {
			writeProgramFile(test, path, "", 0o600)
			return writer, nil
		}
		return reader
	}
	for name, testCase := range map[string]failingCase{
		"a status other than 200": {
			handler: func(writer http.ResponseWriter, request *http.Request) {
				writer.WriteHeader(http.StatusPartialContent)
				serveProgram(writer, request)
			},
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_DOWNLOAD_FAILED,
		},
		// The file there is the right one, so only the redirect is wrong.
		"a redirect to HTTP": {
			handler: http.RedirectHandler(insecureServer.URL, http.StatusFound).ServeHTTP,
			want:    agentprotocol.UpdateFailure_UPDATE_FAILURE_REDIRECT_REFUSED,
		},
		"a declared length over 200 MiB": {
			handler: func(writer http.ResponseWriter, _ *http.Request) {
				writer.Header().Set("Content-Length", fmt.Sprint(200<<20+1))
				writeHalf(writer)
			},
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_DOWNLOAD_TOO_LARGE,
		},
		// One byte over the limit is all that is read: whoever waits for more
		// gets a broken connection.
		"more than the limit without a declared length": {
			handler: func(writer http.ResponseWriter, request *http.Request) {
				writeHalf(writer)
				waitForHangup(request)
				panic(http.ErrAbortHandler)
			},
			prepare: func(_ *testing.T, installation *testInstallation) { installation.installer.maximumBytes = 7 },
			want:    agentprotocol.UpdateFailure_UPDATE_FAILURE_DOWNLOAD_TOO_LARGE,
		},
		"a connection that breaks off": {
			handler: func(writer http.ResponseWriter, _ *http.Request) {
				writer.Header().Set("Content-Length", fmt.Sprint(len(newProgramContent)))
				writeHalf(writer)
			},
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_DOWNLOAD_FAILED,
		},
		"a wrong hash": {
			handler: func(writer http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(writer, "another program") // a failed write fails the download
			},
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_HASH_MISMATCH,
		},
		"a file that can't be created": {
			prepare: func(_ *testing.T, installation *testInstallation) {
				installation.installer.createFile = func(string) (*os.File, error) { return nil, fs.ErrPermission }
			},
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_FILE_WRITE_FAILED,
		},
		"a write that fails": {
			prepare: func(test *testing.T, installation *testInstallation) {
				// Nobody reads, so the write fails.
				if closeError := pipeInPlaceOfTheFile(test, installation).Close(); closeError != nil {
					test.Fatal(closeError)
				}
			},
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_FILE_WRITE_FAILED,
		},
		// A pipe can be written to, but not synced. On Windows syncing one may
		// wait for its reader, but NUL is refused.
		"a sync that fails": {
			prepare: func(test *testing.T, installation *testInstallation) {
				if runtime.GOOS == "windows" {
					installation.installer.createFile = func(path string) (*os.File, error) {
						writeProgramFile(test, path, "", 0o600)
						return os.OpenFile(os.DevNull, os.O_WRONLY, 0)
					}
					return
				}
				reader := pipeInPlaceOfTheFile(test, installation)
				test.Cleanup(func() { _ = reader.Close() }) // nothing was written to lose
			},
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_FILE_WRITE_FAILED,
		},
		"a stop during the download": {
			handler: func(writer http.ResponseWriter, request *http.Request) {
				writeHalf(writer)
				waitForHangup(request)
			},
			stopsInTheMiddle: true,
			want:             agentprotocol.UpdateFailure_UPDATE_FAILURE_AGENT_STOPPED,
		},
		// The distribution point can end its answer properly when the agent hangs up.
		"a stop during the download that looks like its end": {
			prepare: func(_ *testing.T, installation *testInstallation) {
				installation.installer.client.Transport = answerWith(strings.NewReader(newProgramContent[:8]))
			},
			stopsInTheMiddle: true,
			want:             agentprotocol.UpdateFailure_UPDATE_FAILURE_AGENT_STOPPED,
		},
		// This one always gets to the end of the file, unlike a real connection.
		"a stop after the download": {
			prepare: func(_ *testing.T, installation *testInstallation) {
				installation.installer.client.Transport = newProgramClient().Transport
			},
			stopsInTheMiddle: true,
			want:             agentprotocol.UpdateFailure_UPDATE_FAILURE_AGENT_STOPPED,
		},
		"nothing that would start the agent again": {
			prepare: func(_ *testing.T, installation *testInstallation) {
				installation.installer.checkRestartable = func() error { return errors.New("started by hand") }
			},
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_NOT_RESTARTABLE,
		},
		"a swap that fails": {
			prepare: func(_ *testing.T, installation *testInstallation) {
				installation.installer.rename = func(string, string) error { return fs.ErrPermission }
			},
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_SWAP_FAILED,
		},
		"an old program that can't be deleted": {
			operatingSystem: "windows",
			prepare: func(test *testing.T, installation *testInstallation) {
				// A folder with something in it is as hard to delete as a program
				// that runs.
				if folderError := os.MkdirAll(filepath.Join(installation.path(".old"), "file"), 0o700); folderError != nil {
					test.Fatal(folderError)
				}
			},
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_OLD_PROGRAM_NOT_REMOVED,
		},
	} {
		for _, operatingSystem := range []string{"linux", "windows"} {
			if testCase.operatingSystem != "" && testCase.operatingSystem != operatingSystem {
				continue
			}
			test.Run(fmt.Sprintf("%s on %s", name, operatingSystem), func(test *testing.T) {
				handler := testCase.handler
				if handler == nil {
					handler = serveProgram
				}
				server := httptest.NewUnstartedServer(handler)
				// Distribution points speak both versions of HTTP, whose
				// connections break off and end in ways of their own.
				server.EnableHTTP2 = operatingSystem == "windows"
				server.StartTLS()
				defer server.Close()
				client := server.Client()
				installation := newTestInstallation(test, operatingSystem, client)
				if testCase.prepare != nil {
					testCase.prepare(test, installation)
				}
				updateContext, stopAgent := context.WithCancel(context.Background())
				defer stopAgent()
				if testCase.stopsInTheMiddle {
					createFile := installation.installer.createFile
					installation.installer.createFile = func(path string) (*os.File, error) {
						client.Transport = stoppingTransport{wrapped: client.Transport, stopAgent: stopAgent}
						return createFile(path)
					}
				}
				filesBefore := installation.files(test)

				installError := installation.installer.install(updateContext, programUpdate(server.URL))

				if installError == nil {
					test.Fatal("the update succeeded")
				}
				if failure := updateFailureOf(updateContext, installError); failure != testCase.want {
					test.Errorf("the failure is %v (%v), want %v", failure, installError, testCase.want)
				}
				if files := installation.files(test); !maps.Equal(files, filesBefore) {
					test.Errorf("the files are %q, want %q as before", files, filesBefore)
				}
				if installation.replacements != 0 {
					test.Error("the agent was told to end")
				}
			})
		}
	}
}

// stoppingTransport stops the agent once the first part of the body was read:
// all of the new program, or what the distribution point sends before it
// hangs.
type stoppingTransport struct {
	wrapped   http.RoundTripper
	stopAgent func()
}

func (transport stoppingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, roundTripError := transport.wrapped.RoundTrip(request)
	if roundTripError == nil {
		response.Body = stoppingBody{ReadCloser: response.Body, stopAgent: transport.stopAgent}
	}
	return response, roundTripError
}

type stoppingBody struct {
	io.ReadCloser
	stopAgent func()
}

func (body stoppingBody) Read(content []byte) (int, error) {
	count, readError := body.ReadCloser.Read(content)
	body.stopAgent()
	return count, readError
}

// AC-5 (settled: the download's limits): an update whose distribution point
// hasn't begun to answer after 30 seconds fails, and one that sends the file
// too slowly is ended with the 5 minutes that an update has. Neither leaves
// its file.
func TestNativeUpdateEndsADownloadThatHangs(test *testing.T) {
	for name, testCase := range map[string]struct {
		answer roundTripper
		after  time.Duration
		want   agentprotocol.UpdateFailure
	}{
		"no answer": {
			answer: func(request *http.Request) (*http.Response, error) {
				<-request.Context().Done()
				return nil, context.Cause(request.Context())
			},
			after: 30 * time.Second, want: agentprotocol.UpdateFailure_UPDATE_FAILURE_DOWNLOAD_FAILED,
		},
		"a byte a second": {
			answer: func(request *http.Request) (*http.Response, error) {
				return answerWith(slowBody{request.Context()})(request)
			},
			after: 5 * time.Minute, want: agentprotocol.UpdateFailure_UPDATE_FAILURE_TIME_LIMIT,
		},
	} {
		test.Run(name, func(test *testing.T) {
			synctest.Test(test, func(test *testing.T) {
				installation := newTestInstallation(test, "linux", &http.Client{Transport: testCase.answer})
				filesBefore := installation.files(test)
				source := updateSource{signer: releasetest.NewSigner(test)}
				updater, _ := source.newUpdater(test, PackagingNative, installation.installer.install)
				if refusal := updater.start(context.Background(), source.request(test, "update1", "0.3.0")); refusal != nil {
					test.Fatal(refusal)
				}
				time.Sleep(testCase.after - time.Millisecond)
				synctest.Wait()
				if got := updater.currentStatus(); !proto.Equal(got, runningUpdate("update1")) {
					test.Errorf("just before %v the agent reports %v, want the update running", testCase.after, got)
				}
				time.Sleep(time.Millisecond)
				synctest.Wait()
				if got := updater.currentStatus(); !proto.Equal(got, failedUpdate("update1", testCase.want)) {
					test.Errorf("after %v the agent reports %v, want the failure %v", testCase.after, got, testCase.want)
				}
				if files := installation.files(test); !maps.Equal(files, filesBefore) {
					test.Errorf("the files are %q, want %q as before", files, filesBefore)
				}
			})
		})
	}
}

// slowBody sends a zero each second until its context ends.
type slowBody struct{ requestContext context.Context }

func (body slowBody) Read(content []byte) (int, error) {
	select {
	case <-time.After(time.Second):
		content[0] = 0
		return 1, nil
	case <-body.requestContext.Done():
		return 0, context.Cause(body.requestContext)
	}
}

// AC-5 (settled: the temporary file is created exclusively): a file or a link
// that is at the path already is neither followed nor written to.
func TestCreateNewFileTakesNoFileThatIsThere(test *testing.T) {
	folder := test.TempDir()
	target, link := filepath.Join(folder, "target"), filepath.Join(folder, "link")
	writeProgramFile(test, target, "someone else's", 0o600)
	if linkError := os.Symlink(target, link); linkError != nil {
		test.Fatal(linkError)
	}
	for _, path := range []string{target, link} {
		if _, createError := createNewFile(path); !errors.Is(createError, fs.ErrExist) {
			test.Errorf("creating %s: error %v, want that it exists", filepath.Base(path), createError)
		}
	}
}

// AC-6 (settled: the folder is synced after the rename): the folder is synced
// once the new program is in place. If that fails the update goes on, with a
// warning.
func TestLinuxSwapSyncsTheFolder(test *testing.T) {
	if runtime.GOOS == "windows" {
		test.Skip("Windows can't sync a folder")
	}
	installation := newTestInstallation(test, "linux", newProgramClient())
	installation.installer.rename = func(from, to string) error {
		if renameError := os.Rename(from, to); renameError != nil {
			return renameError
		}
		// So that it can't be synced from now on.
		return os.Rename(installation.folder, fmt.Sprintf("%s-moved", installation.folder))
	}
	if installError := installation.installer.install(context.Background(), programUpdate("https://example.com")); installError != nil {
		test.Fatal(installError)
	}
	if installation.replacements != 1 || !strings.Contains(installation.logs.String(), `"level":"WARN","msg":"the updated program may be gone again after a power loss"`) {
		test.Errorf("the agent was told to end %d times and logged\n%s\nwant once, and a warning about the folder", installation.replacements, installation.logs)
	}
}

// renameStep is one call of a stand-in for Windows' renames.
type renameStep struct {
	from, to string
	after    time.Duration
}

// windowsRenames stands in for Windows' renames: it carries them out, unless
// the test has them fail, as Windows does while something holds a file.
type windowsRenames struct {
	installation *testInstallation
	startedAt    time.Time
	steps        []renameStep
	// isHeld reports whether a rename fails now.
	isHeld func(step renameStep) bool
	// newProgram is the temporary file as the installer opened it.
	newProgram *os.File
}

func (renames *windowsRenames) rename(source, target string) error {
	step := renameStep{from: filepath.Base(source), to: filepath.Base(target), after: time.Since(renames.startedAt)}
	renames.steps = append(renames.steps, step)
	// Nor does Windows rename a file that this process has open. Seek says which
	// files are closed on every system; on Windows Stat has another error for them.
	_, seekError := renames.newProgram.Seek(0, io.SeekCurrent)
	if isOpen := !errors.Is(seekError, os.ErrClosed); isOpen || renames.isHeld(step) {
		return fs.ErrPermission
	}
	return os.Rename(source, target)
}

// newWindowsRenames puts the stand-in into a new installation.
func newWindowsRenames(test *testing.T, isHeld func(step renameStep) bool) *windowsRenames {
	test.Helper()
	installation := newTestInstallation(test, "windows", newProgramClient())
	renames := &windowsRenames{installation: installation, startedAt: time.Now(), isHeld: isHeld}
	installation.installer.rename = renames.rename
	installation.installer.createFile = func(path string) (file *os.File, createError error) {
		renames.newProgram, createError = createNewFile(path)
		return renames.newProgram, createError
	}
	return renames
}

// isAway, isInstalled and isPutBack tell the three renames apart.
func (step renameStep) isAway() bool {
	return step.from == "elohim-agent" && step.to == "elohim-agent.old"
}

func (step renameStep) isInstalled() bool {
	return step.from == "elohim-agent.new" && step.to == "elohim-agent"
}

func (step renameStep) isPutBack() bool {
	return step.from == "elohim-agent.old" && step.to == "elohim-agent"
}

// AC-7 (settled: the Windows swap): the running program is renamed away and
// then the new one into place. If something holds the new one, that is tried
// again for up to 5 seconds.
func TestWindowsSwapIsTwoRenames(test *testing.T) {
	for _, heldFor := range []time.Duration{0, 4900 * time.Millisecond} {
		synctest.Test(test, func(test *testing.T) {
			renames := newWindowsRenames(test, func(step renameStep) bool { return step.isInstalled() && step.after < heldFor })
			if installError := renames.installation.installer.install(context.Background(), programUpdate("https://example.com")); installError != nil {
				test.Fatalf("held for %v: %v", heldFor, installError)
			}
			if !renames.steps[0].isAway() {
				test.Errorf("held for %v: the first rename is %+v, want the running program's", heldFor, renames.steps[0])
			}
			for _, step := range renames.steps[1:] {
				if !step.isInstalled() {
					test.Errorf("held for %v: then there is %+v, want only the new program's", heldFor, step)
				}
			}
			if lastStep := renames.steps[len(renames.steps)-1]; lastStep.after != heldFor {
				test.Errorf("held for %v: the last rename is after %v", heldFor, lastStep.after)
			}
			if heldFor == 0 && len(renames.steps) != 2 {
				test.Errorf("there are %d renames, want two", len(renames.steps))
			}
			if files := renames.installation.files(test); !strings.HasSuffix(files["elohim-agent"], newProgramContent) || renames.installation.replacements != 1 {
				test.Errorf("held for %v: the files are %q, the agent was told to end %d times; want the new program, and once", heldFor, files, renames.installation.replacements)
			}
		})
	}
}

// AC-7 (settled: the Windows swap): if the new program can't be moved into
// place for 5 seconds, or the agent is stopped before, the old one is put
// back, the new one is deleted, and the update fails.
func TestWindowsSwapGoesBack(test *testing.T) {
	for name, testCase := range map[string]struct {
		stopAfter time.Duration
		want      agentprotocol.UpdateFailure
	}{
		"after 5 seconds": {stopAfter: time.Hour, want: agentprotocol.UpdateFailure_UPDATE_FAILURE_SWAP_FAILED},
		"when stopped":    {stopAfter: 2 * time.Second, want: agentprotocol.UpdateFailure_UPDATE_FAILURE_AGENT_STOPPED},
	} {
		test.Run(name, func(test *testing.T) {
			synctest.Test(test, func(test *testing.T) {
				renames := newWindowsRenames(test, renameStep.isInstalled)
				filesBefore := renames.installation.files(test)
				updateContext, stopAgent := context.WithCancel(context.Background())
				defer stopAgent()
				time.AfterFunc(testCase.stopAfter, stopAgent)

				installError := renames.installation.installer.install(updateContext, programUpdate("https://example.com"))

				if failure := updateFailureOf(updateContext, installError); failure != testCase.want {
					test.Errorf("the failure is %v (%v), want %v", failure, installError, testCase.want)
				}
				if took, want := time.Since(renames.startedAt), min(testCase.stopAfter, 5*time.Second); took != want {
					test.Errorf("it took %v, want %v", took, want)
				}
				if files := renames.installation.files(test); !maps.Equal(files, filesBefore) || renames.installation.replacements != 0 {
					test.Errorf("the files are %q, the agent was told to end %d times; want %q as before, and never", files, renames.installation.replacements, filesBefore)
				}
			})
		})
	}
}

// AC-7 (settled: the agent never ends while the path is empty): if the old
// program can't be put back either, the agent says so in its log and goes on
// trying, also after it was asked to stop, until there is a program at the
// path: the old one, or one that an installer put there, which stays.
func TestWindowsAgentStaysUntilThereIsAProgramAgain(test *testing.T) {
	for name, testCase := range map[string]struct {
		installerComesAfter time.Duration
		wantProgram         string
	}{
		"the old one": {time.Hour, fileText(0o755, oldProgramContent)},
		// Between two of the agent's attempts, which are at whole seconds, so that
		// it can't find a file that is still being written.
		"an installer's": {3*time.Minute + 500*time.Millisecond, fileText(0o700, "an installer's program")},
	} {
		test.Run(name, func(test *testing.T) {
			synctest.Test(test, func(test *testing.T) {
				const heldFor = 10 * time.Minute
				renames := newWindowsRenames(test, func(step renameStep) bool {
					return step.isInstalled() || step.isPutBack() && step.after < heldFor
				})
				updateContext, stopAgent := context.WithCancel(context.Background())
				installEnds := make(chan error, 1)
				go func() {
					installEnds <- renames.installation.installer.install(updateContext, programUpdate("https://example.com"))
				}()
				time.Sleep(time.Minute)
				stopAgent()
				time.Sleep(time.Minute)
				synctest.Wait()
				select {
				case installError := <-installEnds:
					test.Fatalf("the update ended while there is no program: %v", installError)
				default:
				}
				logged := renames.installation.logs.String()
				if strings.Count(logged, `"level":"ERROR"`) != 1 || !strings.Contains(logged, "there is no program for the service to start") {
					test.Errorf("the log has\n%s\nwant one error that there is no program", logged)
				}
				installerTimer := time.AfterFunc(testCase.installerComesAfter-2*time.Minute, func() {
					writeProgramFile(test, renames.installation.path(""), "an installer's program", 0o700)
				})
				defer installerTimer.Stop()

				if failure := updateFailureOf(context.Background(), <-installEnds); failure != agentprotocol.UpdateFailure_UPDATE_FAILURE_SWAP_FAILED {
					test.Errorf("the failure is %v, want the swap's", failure)
				}
				if took, longest := time.Since(renames.startedAt), min(heldFor, testCase.installerComesAfter)+time.Second; took > longest {
					test.Errorf("the update ended after %v, want at most %v", took, longest)
				}
				files := renames.installation.files(test)
				if _, isThere := files["elohim-agent.new"]; isThere || files["elohim-agent"] != testCase.wantProgram {
					test.Errorf("the files are %q, want the program %q and no new one", files, testCase.wantProgram)
				}
			})
		})
	}
}

// AC-7: the program that the update replaced is deleted when the service
// starts, and only then: not on Linux, and not by an agent that was started
// by hand, which logs why not. If it can't be deleted, the log has a warning.
func TestTheOldProgramIsDeletedWhenTheServiceStarts(test *testing.T) {
	isService := func() error { return nil }
	startedByHand := func() error { return errors.New("started by hand") }
	for name, testCase := range map[string]struct {
		operatingSystem  string
		checkRestartable func() error
		isDeleted        bool
		// wantLog is in the log; "" is a log without any record.
		wantLog string
	}{
		"the Windows service": {"windows", isService, true, ""},
		"started by hand": {
			"windows", startedByHand, false,
			`"level":"INFO","msg":"not looking for a program that an update replaced","reason":"started by hand"}`,
		},
		"a service on Linux": {"linux", isService, false, ""},
	} {
		installation := newTestInstallation(test, testCase.operatingSystem, newProgramClient())
		installation.installer.checkRestartable = testCase.checkRestartable
		writeProgramFile(test, installation.path(".old"), oldProgramContent, 0o755)
		wantFiles := installation.files(test)
		if testCase.isDeleted {
			delete(wantFiles, "elohim-agent.old")
		}
		// The second time there is nothing to delete, or still the same.
		for range 2 {
			installation.installer.removeOldProgram()
			if files := installation.files(test); !maps.Equal(files, wantFiles) {
				test.Errorf("%s: the files are %q, want %q", name, files, wantFiles)
			}
		}
		logged := installation.logs.String()
		if hasLogged := logged != ""; hasLogged != (testCase.wantLog != "") || !strings.Contains(logged, testCase.wantLog) {
			test.Errorf("%s: the log has %q, want %q", name, logged, testCase.wantLog)
		}
	}

	installation := newTestInstallation(test, "windows", newProgramClient())
	if folderError := os.MkdirAll(filepath.Join(installation.path(".old"), "file"), 0o700); folderError != nil {
		test.Fatal(folderError)
	}
	installation.installer.removeOldProgram()
	if logged := installation.logs.String(); !strings.Contains(logged, `"level":"WARN"`) {
		test.Errorf("an old program that can't be deleted: the log has %q, want a warning", logged)
	}
}

// AC-5, AC-6: the installer of a real agent replaces the file that the
// process runs from and keeps to the limits above.
func TestNewNativeInstallerIsForThisProgram(test *testing.T) {
	program, programError := os.Executable()
	if programError != nil {
		test.Fatal(programError)
	}
	installer, installerError := newNativeInstaller(func() {}, discardLogger())
	if installerError != nil {
		test.Fatal(installerError)
	}
	if installer.program != program || installer.operatingSystem != runtime.GOOS || installer.maximumBytes != 200<<20 {
		test.Errorf("the installer is for %s on %s and takes %d bytes, want %s on %s and 200 MiB",
			installer.program, installer.operatingSystem, installer.maximumBytes, program, runtime.GOOS)
	}
}
