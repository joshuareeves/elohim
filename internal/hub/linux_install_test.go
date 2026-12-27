//go:build integration

package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"elohim/internal/agent"
	"elohim/internal/shared/containertest"
	"elohim/internal/shared/release"
	"elohim/internal/shared/release/releasetest"
	"elohim/web"
)

// Integration tests for spec m1/install-bundles, AC-8 and AC-9; AC numbers
// refer to it. They paste bundles from a running hub's API into Debian
// containers. Those for AC-14 are in linux_removal_test.go.

const (
	// installedAgentPort isn't the default, so that it has to come from the
	// bundle.
	installedAgentPort = 7480
	agentBinaryPath    = "/usr/local/bin/elohim-agent"
	agentUnitPath      = "/etc/systemd/system/elohim-agent.service"
	agentStateFolder   = "/var/lib/elohim-agent"
	// agentConnectTimeout covers the hub's longest wait between two attempts to
	// reach an agent, a minute, and what a busy machine adds to it.
	agentConnectTimeout = 3 * time.Minute
)

// installEnvironment is what an install needs besides the machine: a network,
// a distribution point on it, and a hub that has its release from there.
type installEnvironment struct {
	network       containertest.Network
	releaseServer *releaseServer
	signer        releasetest.Signer
	dataDirectory string
	// agentHashes are the SHA-256 of the agent for Linux in the release that
	// was published last, by architecture.
	agentHashes map[string]string
	// agentImageDigest is the digest of the agent's image that publish puts
	// into the manifest; "" leaves one there that no image has.
	agentImageDigest string
	// hub is the running hub; startHub replaces it.
	hub runningHub
}

// newInstallEnvironment publishes version 0.3.0, with agentBinary as its
// agent for this machine's architecture, and starts a hub of that version.
func newInstallEnvironment(test *testing.T, agentBinary []byte) *installEnvironment {
	test.Helper()
	environment := newEmptyInstallEnvironment(test)
	environment.publish(test, "0.3.0", agentBinary)
	environment.startHub(test, "0.3.0")
	return environment
}

// newEmptyInstallEnvironment is newInstallEnvironment without a release and
// without a hub, for a test whose release needs the network first.
func newEmptyInstallEnvironment(test *testing.T) *installEnvironment {
	test.Helper()
	network := containertest.NewNetwork(test)
	return &installEnvironment{
		network: network, releaseServer: startReleaseServer(test, network), signer: releasetest.NewSigner(test), dataDirectory: ownerOnlyDirectory(test),
	}
}

// publish puts a release at the distribution point, with agentBinary as its
// agent for this machine's architecture. The manifest has an agent for the
// other one too, but there is no file for it.
func (environment *installEnvironment) publish(test *testing.T, releaseVersion string, agentBinary []byte) {
	test.Helper()
	manifest, parseError := release.ParseManifest(releasetest.Manifest(test, releaseVersion))
	if parseError != nil {
		test.Fatal(parseError)
	}
	environment.agentHashes = map[string]string{}
	for artifactIndex, artifact := range manifest.Artifacts {
		if artifact.Component == release.ComponentAgent && artifact.Kind == release.KindImage && environment.agentImageDigest != "" {
			manifest.Artifacts[artifactIndex].Digest = environment.agentImageDigest
		}
		if artifact.Component != release.ComponentAgent || artifact.OS != "linux" {
			continue
		}
		if artifact.Architecture == runtime.GOARCH {
			manifest.Artifacts[artifactIndex].SHA256 = hashOf(agentBinary)
		}
		environment.agentHashes[artifact.Architecture] = manifest.Artifacts[artifactIndex].SHA256
	}
	manifestFile, encodeError := manifest.Encode()
	if encodeError != nil {
		test.Fatal(encodeError)
	}
	environment.releaseServer.serve(fmt.Sprintf("/releases/v%s/manifest.json", releaseVersion), fileHandler(manifestFile))
	environment.releaseServer.serve(fmt.Sprintf("/releases/v%s/manifest.json.minisig", releaseVersion), fileHandler(environment.signer.Sign(manifestFile)))
	// Redirected within HTTPS, as GitHub Releases does.
	assetPath := fmt.Sprintf("/assets/%s/elohim-agent", releaseVersion)
	environment.releaseServer.serve(agentFilePath(releaseVersion, runtime.GOARCH), http.RedirectHandler(assetPath, http.StatusFound))
	environment.releaseServer.serve(assetPath, fileHandler(agentBinary))
}

// startHub runs the hub as a build of releaseVersion on the environment's
// data directory, in place of the one before, and waits for its release.
func (environment *installEnvironment) startHub(test *testing.T, releaseVersion string) {
	test.Helper()
	if environment.hub.stop != nil {
		if stopError := environment.hub.stop(); stopError != nil {
			test.Fatalf("Run returned %v, want nil", stopError)
		}
	}
	source := releaseSource{
		buildVersion: fmt.Sprintf("v%s", releaseVersion), trustedKeys: []release.TrustedKey{environment.signer.TrustedKey(test)},
		httpClient: environment.releaseServer.client,
	}
	environment.hub = startHubRunning(test, environment.dataDirectory, func(ctx context.Context, logger *slog.Logger) error {
		return run(ctx, testConfig(environment.dataDirectory, "127.0.0.1:0"), logger, source, dailyCertificateSchedule(), web.BuiltUI(), testBackupFolder(environment.dataDirectory))
	})
	change := fmt.Sprintf(`{"releaseFilesUrl": "%s/releases"}`, environment.releaseServer.url)
	if status, body := patchSettings(test, environment.hub.address, change); status != http.StatusOK {
		test.Fatalf("PATCH /api/v1/settings = %d %s, want 200", status, body)
	}
	waitForReleaseStatus(test, environment.hub.address, `"status":"verified"`, time.Minute)
}

// register registers a Linux machine and returns its credentials, which have
// a bundle.
func (environment *installEnvironment) register(test *testing.T, address string) enrollmentCredentials {
	test.Helper()
	body := fmt.Sprintf(`{"address": "%s", "port": %d, "displayName": "Debian host", "platform": "linux"}`, address, installedAgentPort)
	return withBundle(test, requestCredentials(test, fmt.Sprintf("https://%s/api/v1/machines", environment.hub.address), body, http.StatusCreated))
}

// issueToken returns new credentials for a registered machine, which have a
// bundle.
func (environment *installEnvironment) issueToken(test *testing.T, machineID string) enrollmentCredentials {
	test.Helper()
	url := fmt.Sprintf("https://%s/api/v1/machines/%s/token", environment.hub.address, machineID)
	return withBundle(test, requestCredentials(test, url, `{"platform": "linux"}`, http.StatusOK))
}

func withBundle(test *testing.T, issued enrollmentCredentials) enrollmentCredentials {
	test.Helper()
	if issued.Bundle == "" {
		test.Fatalf("no bundle, but the problem %s", issued.BundleProblem)
	}
	return issued
}

// waitUntilUp waits until the hub lists its one machine as up, with an agent
// of agentVersion.
func (environment *installEnvironment) waitUntilUp(test *testing.T, agentVersion string) {
	test.Helper()
	containertest.WaitUntil(test, agentConnectTimeout, fmt.Sprintf("the agent %s to be up", agentVersion), func() (progress string, isUp bool) {
		_, body := get(test, fmt.Sprintf("https://%s/api/v1/machines", environment.hub.address))
		return body, strings.Contains(body, `"state":"up"`) && strings.Contains(body, fmt.Sprintf(`"version":"%s"`, agentVersion))
	})
}

// connectionCount returns how many times this hub has connected to an enrolled
// agent.
func (environment *installEnvironment) connectionCount() int {
	return strings.Count(environment.hub.logs.String(), `"msg":"connected to the agent"`)
}

// releaseServer is a distribution point: an HTTPS server that containers and
// the hub reach under the same name, which its certificate is for.
type releaseServer struct {
	url string
	// client trusts the server and reaches it from this machine.
	client *http.Client
	// certificate is what a machine has to trust, in PEM.
	certificate string

	mutex    sync.Mutex // guards handlers
	handlers map[string]http.Handler
}

// releaseServerName is the name in httptest's own certificate.
const releaseServerName = "example.com"

// startReleaseServer starts a release server without files that containers
// on network can reach.
func startReleaseServer(test *testing.T, network containertest.Network) *releaseServer {
	test.Helper()
	server := &releaseServer{handlers: map[string]http.Handler{}}
	httpServer := httptest.NewUnstartedServer(server)
	listener := listenOn(test, network)
	// Its own listener was never served from, so nothing else closes it.
	if closeError := httpServer.Listener.Close(); closeError != nil {
		test.Fatal(closeError)
	}
	httpServer.Listener = listener
	httpServer.StartTLS()
	test.Cleanup(httpServer.Close)

	transport := httpServer.Client().Transport.(*http.Transport).Clone()
	// This machine doesn't know the name.
	transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", listener.Addr().String())
	}
	test.Cleanup(transport.CloseIdleConnections)
	server.client = &http.Client{Transport: transport}
	server.url = fmt.Sprintf("https://%s:%d", releaseServerName, listener.Addr().(*net.TCPAddr).Port)
	server.certificate = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: httpServer.Certificate().Raw}))
	return server
}

// listenOn listens on this machine's address on network, on a free port.
func listenOn(test *testing.T, network containertest.Network) net.Listener {
	test.Helper()
	listener, listenError := (&net.ListenConfig{}).Listen(context.Background(), "tcp", net.JoinHostPort(network.Gateway, "0"))
	if listenError != nil {
		test.Fatal(listenError)
	}
	return listener
}

// serve has handler answer the requests for path, in place of any before.
func (server *releaseServer) serve(path string, handler http.Handler) {
	server.mutex.Lock()
	defer server.mutex.Unlock()
	server.handlers[path] = handler
}

// ServeHTTP answers with what serve was given for the path, or a 404.
func (server *releaseServer) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	server.mutex.Lock()
	handler, found := server.handlers[request.URL.Path]
	server.mutex.Unlock()
	if !found {
		http.NotFound(writer, request)
		return
	}
	handler.ServeHTTP(writer, request)
}

// fileHandler serves content. A failed write fails the download, which the
// test sees.
func fileHandler(content []byte) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) { _, _ = writer.Write(content) })
}

// agentFilePath is where a release has the agent for Linux on architecture.
func agentFilePath(releaseVersion, architecture string) string {
	return fmt.Sprintf("/releases/v%s/elohim-agent-linux-%s", releaseVersion, architecture)
}

func hashOf(content []byte) string {
	hash := sha256.Sum256(content)
	return hex.EncodeToString(hash[:])
}

// startMachine starts a Debian machine that can reach the distribution point
// and trusts it.
func (environment *installEnvironment) startMachine(test *testing.T) containertest.Container {
	test.Helper()
	machine := containertest.StartDebianHost(test, containertest.BuildDebianImage(test), environment.network,
		"--add-host", fmt.Sprintf("%s:%s", releaseServerName, environment.network.Gateway))
	machine.WriteFile(test, "/usr/local/share/ca-certificates/distribution-point.crt", environment.releaseServer.certificate)
	machine.MustRun(test, "update-ca-certificates")
	return machine
}

// buildAgent builds the real agent for this architecture as releaseVersion,
// with more flags for go build.
func buildAgent(test *testing.T, releaseVersion string, buildFlags ...string) []byte {
	test.Helper()
	path := filepath.Join(test.TempDir(), "elohim-agent")
	arguments := append([]string{
		"build", "-trimpath", "-ldflags", fmt.Sprintf("-X elohim/internal/shared/version.number=v%s", releaseVersion), "-o", path,
	}, buildFlags...)
	//nolint:gosec // G204: the arguments are the test's own.
	build := exec.CommandContext(test.Context(), "go", append(arguments, "elohim/cmd/elohim-agent")...)
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", fmt.Sprintf("GOARCH=%s", runtime.GOARCH))
	if output, buildError := build.CombinedOutput(); buildError != nil {
		test.Fatalf("building the agent: %v\n%s", buildError, output)
	}
	content, readError := os.ReadFile(filepath.Clean(path))
	if readError != nil {
		test.Fatal(readError)
	}
	return content
}

// paste feeds a bundle to a root shell on the machine.
func paste(test *testing.T, machine containertest.Container, bundle string) containertest.Result {
	test.Helper()
	return machine.Run(test, containertest.Command{Arguments: []string{"bash"}, Input: bundle})
}

func mustPaste(test *testing.T, machine containertest.Container, bundle string) {
	test.Helper()
	if result := paste(test, machine, bundle); result.ExitCode != 0 || !strings.Contains(result.Output, "elohim: done.") {
		test.Fatalf("the bundle ended with exit code %d:\n%s\nthe agent's log:\n%s", result.ExitCode, result.Output, agentLog(test, machine))
	}
}

func agentLog(test *testing.T, machine containertest.Container) string {
	test.Helper()
	return machine.Run(test, containertest.Command{Arguments: []string{"journalctl", "--no-pager", "--unit", "elohim-agent.service"}}).Output
}

// mainProcessID returns the process ID of the running service.
func mainProcessID(test *testing.T, machine containertest.Container) string {
	test.Helper()
	return machine.MustRun(test, "systemctl", "show", "--property", "MainPID", "--value", "elohim-agent.service")
}

// installedFiles lists what is on the machine below the folders an installer
// could change, a line for each with its path, mode, owner, size and time of
// change; a folder only with its mode and owner, so that a file that came and
// went doesn't count.
func installedFiles(test *testing.T, machine containertest.Container) []string {
	test.Helper()
	listing := machine.MustRun(test, "find", "/etc", "/usr", "/var/lib",
		"(", "-type", "d", "-printf", `%p %m %u:%g\n`, ")", "-o", "-printf", `%p %m %u:%g %s %T@\n`)
	lines := strings.Split(listing, "\n")
	slices.Sort(lines)
	return lines
}

// checkUnchanged fails the test for each line that is only in one of two
// lists of installedFiles.
func checkUnchanged(test *testing.T, before, after []string) {
	test.Helper()
	earlier := make(map[string]struct{}, len(before))
	for _, line := range before {
		earlier[line] = struct{}{}
	}
	for _, line := range after {
		if _, found := earlier[line]; !found {
			test.Errorf("new or changed on the machine: %s", line)
		}
		delete(earlier, line)
	}
	for line := range earlier {
		test.Errorf("changed or gone from the machine: %s", line)
	}
}

// readAgentState reads the installed agent's state.
func readAgentState(test *testing.T, machine containertest.Container) agent.State {
	test.Helper()
	folder := test.TempDir()
	content := machine.MustRun(test, "cat", fmt.Sprintf("%s/agent-state.json", agentStateFolder))
	if writeError := os.WriteFile(filepath.Join(folder, "agent-state.json"), []byte(content), 0o600); writeError != nil {
		test.Fatal(writeError)
	}
	state, loadError := agent.LoadState(folder)
	if loadError != nil {
		test.Fatal(loadError)
	}
	return state
}

// checkInstalled checks what an install leaves behind: the binary, the unit
// and the state folder with their modes, nothing else of Elohim's, and the
// enabled service running that binary.
func checkInstalled(test *testing.T, machine containertest.Container, agentBinary []byte) {
	test.Helper()
	wantFiles := strings.Join([]string{
		"/etc/systemd/system/elohim-agent.service 644 root:root",
		"/etc/systemd/system/multi-user.target.wants/elohim-agent.service 777 root:root",
		"/usr/local/bin/elohim-agent 755 root:root",
		"/var/lib/elohim-agent 700 root:root",
	}, "\n")
	if files := machine.MustRun(test, "sh", "-c", `find / -xdev -name '*elohim*' -printf '%p %m %u:%g\n' | sort`); files != wantFiles {
		test.Errorf("the install left\n%s\nwant\n%s", files, wantFiles)
	}
	if enablement := machine.MustRun(test, "systemctl", "is-enabled", "elohim-agent.service"); enablement != "enabled" {
		test.Errorf("the service is %s, want enabled", enablement)
	}
	hashes := machine.MustRun(test, "sha256sum", agentBinaryPath, fmt.Sprintf("/proc/%s/exe", mainProcessID(test, machine)))
	if strings.Count(hashes, hashOf(agentBinary)) != 2 {
		test.Errorf("the hashes of the binary and of the running process are\n%s\nwant %s for both", hashes, hashOf(agentBinary))
	}
}

// AC-8, AC-9: pasted on a clean Debian machine, the bundle leaves an agent
// that the hub lists as up, and systemd restarts it when it dies. The same
// bundle pasted again leaves the agent with the key and certificate it had. A
// bundle whose download doesn't have the release's hash stops without
// touching it. One of a later release replaces the binary and the process and
// enrolls the agent again, with one unit as before and the modes and owners
// set right.
//
// The installs of the first release download with wget, the later ones with
// curl.
func TestLinuxBundleInstallsAnAgentAndReplacesIt(test *testing.T) {
	test.Parallel()
	firstAgent, secondAgent := buildAgent(test, "0.3.0"), buildAgent(test, "0.3.1")
	environment := newInstallEnvironment(test, firstAgent)
	machine := environment.startMachine(test)
	machine.MustRun(test, "mv", "/usr/bin/curl", "/usr/bin/curl.away")

	registered := environment.register(test, machine.Address)
	mustPaste(test, machine, registered.Bundle)
	environment.waitUntilUp(test, "v0.3.0")
	checkInstalled(test, machine, firstAgent)
	firstState := readAgentState(test, machine)
	if unit := machine.MustRun(test, "cat", agentUnitPath); strings.Contains(unit, registered.Token) || strings.Contains(unit, registered.Pin) {
		test.Errorf("the unit holds the token or the pin:\n%s", unit)
	}

	connectionsBefore := environment.connectionCount()
	mustPaste(test, machine, registered.Bundle)
	containertest.WaitUntil(test, agentConnectTimeout, "the hub to connect to the agent again", func() (progress string, isConnected bool) {
		return environment.hub.logs.String(), environment.connectionCount() > connectionsBefore
	})
	environment.waitUntilUp(test, "v0.3.0")
	checkInstalled(test, machine, firstAgent)
	repeatedState := readAgentState(test, machine)
	if !repeatedState.PrivateKey.Equal(firstState.PrivateKey) || !repeatedState.Enrolled() || !repeatedState.Certificate.Equal(firstState.Certificate) {
		test.Errorf("after the same bundle again the state is %v, want the key and the certificate from before", repeatedState)
	}

	firstProcessID := mainProcessID(test, machine)
	machine.MustRun(test, "systemctl", "kill", "--signal", "KILL", "elohim-agent.service")
	containertest.WaitUntil(test, time.Minute, "systemd to restart the agent", func() (progress string, isRestarted bool) {
		processID := mainProcessID(test, machine)
		return processID, processID != "0" && processID != firstProcessID
	})
	environment.waitUntilUp(test, "v0.3.0")

	machine.MustRun(test, "mv", "/usr/bin/curl.away", "/usr/bin/curl")
	filesBefore, processIDBefore := installedFiles(test, machine), mainProcessID(test, machine)
	environment.releaseServer.serve(agentFilePath("0.3.0", runtime.GOARCH), fileHandler([]byte("not the agent")))
	mismatchResult := paste(test, machine, environment.issueToken(test, registered.MachineID).Bundle)
	if mismatchResult.ExitCode == 0 || !strings.Contains(mismatchResult.Output, "FAILED while checking the downloaded file") {
		test.Errorf("with another file at the distribution point, the bundle ended with exit code %d:\n%s", mismatchResult.ExitCode, mismatchResult.Output)
	}
	checkUnchanged(test, filesBefore, installedFiles(test, machine))
	if processID := mainProcessID(test, machine); processID != processIDBefore {
		test.Errorf("the agent's process ID is %s after the failed install, want %s as before", processID, processIDBefore)
	}

	machine.MustRun(test, "chown", "nobody:nogroup", agentBinaryPath, agentUnitPath, agentStateFolder)
	machine.MustRun(test, "chmod", "0777", agentBinaryPath, agentUnitPath, agentStateFolder)
	environment.publish(test, "0.3.1", secondAgent)
	environment.startHub(test, "0.3.1")
	mustPaste(test, machine, environment.issueToken(test, registered.MachineID).Bundle)
	environment.waitUntilUp(test, "v0.3.1")
	checkInstalled(test, machine, secondAgent)
	if processID := mainProcessID(test, machine); processID == processIDBefore {
		test.Errorf("the agent's process ID is still %s after the second install", processID)
	}
	secondState := readAgentState(test, machine)
	if !firstState.Enrolled() || !secondState.Enrolled() || firstState.Certificate.Equal(secondState.Certificate) {
		test.Errorf("the states before and after are %v and %v, want two with different certificates", firstState, secondState)
	}
}

// AC-8: a bundle that can't be installed stops with a reason and leaves a
// clean machine as it was: no root, no agent for the processor, nothing to
// download with, a download that isn't the agent, is far too large or leads
// away from HTTPS, or a connection to the machine that is lost part-way.
func TestLinuxBundleThatStopsChangesNothing(test *testing.T) {
	test.Parallel()
	agentBinary := []byte("stands in for the agent: nothing in this test runs it")
	environment := newInstallEnvironment(test, agentBinary)
	machine := environment.startMachine(test)
	bundle := environment.register(test, machine.Address).Bundle
	machine.WriteFile(test, "/tmp/bundle", bundle)
	// Programs the checks find in place of the machine's own, outside /tmp,
	// where nothing may be executed.
	machine.MustRun(test, "mkdir", "/opt/other-processor", "/opt/no-downloader")
	machine.WriteFile(test, "/opt/other-processor/uname", "#!/bin/sh\necho \"$processor\"\n")
	machine.MustRun(test, "chmod", "0755", "/opt/other-processor/uname")
	machine.MustRun(test, "ln", "-s", "/usr/bin/sh", "/usr/bin/id", "/usr/bin/uname", "/usr/bin/rm", "/opt/no-downloader")
	before := installedFiles(test, machine)

	insecureListener := listenOn(test, environment.network)
	insecureServer := &httptest.Server{Listener: insecureListener, Config: &http.Server{Handler: fileHandler(agentBinary), ReadHeaderTimeout: time.Minute}}
	insecureServer.Start()
	test.Cleanup(insecureServer.Close)
	insecureURL := fmt.Sprintf("http://%s:%d/elohim-agent", releaseServerName, insecureListener.Addr().(*net.TCPAddr).Port)

	bashCommand := containertest.Command{Arguments: []string{"bash"}, Input: bundle}
	commandOnProcessor := func(processor string) containertest.Command {
		return containertest.Command{
			Arguments: bashCommand.Arguments, Input: bundle, Environment: []string{"PATH=/opt/other-processor:/usr/bin:/usr/sbin", fmt.Sprintf("processor=%s", processor)},
		}
	}
	otherFile := []byte("not the agent")
	otherFileHandler := fileHandler(otherFile)
	type stoppingCase struct {
		agentFile  http.Handler
		command    containertest.Command
		wantOutput []string
	}
	cases := map[string]stoppingCase{
		"not root": {
			fileHandler(agentBinary), containertest.Command{Arguments: bashCommand.Arguments, Input: bundle, User: "nobody"}, []string{"This needs root."},
		},
		"a processor without an agent": {
			fileHandler(agentBinary), commandOnProcessor("riscv64"), []string{"no agent for this processor (riscv64)"},
		},
		"neither curl nor wget": {
			fileHandler(agentBinary),
			containertest.Command{Arguments: []string{"sh"}, Input: bundle, Environment: []string{"PATH=/opt/no-downloader"}},
			[]string{"This needs curl or wget"},
		},
		"a file with another hash": {
			otherFileHandler, bashCommand, []string{"FAILED while checking the downloaded file", hashOf(otherFile), hashOf(agentBinary)},
		},
		"no file": {http.NotFoundHandler(), bashCommand, []string{"FAILED while downloading"}},
		"a file that is far too large": {
			// 256 MiB: past the script's limit, and an end in case it has none.
			http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				for range 256 {
					// The write fails once the machine has hung up.
					if _, writeError := writer.Write(make([]byte, 1<<20)); writeError != nil {
						return
					}
				}
			}),
			bashCommand, []string{"FAILED while downloading"},
		},
		// The file behind it is the right one, so only the redirect can be
		// what stops the install.
		"a redirect away from HTTPS": {
			http.RedirectHandler(insecureURL, http.StatusFound), bashCommand, []string{"FAILED while downloading"},
		},
		"a lost connection": {
			// Steady, but slow: without the hangup it would go on for minutes,
			// and the script has no reason to stop it before.
			trickleHandler(16<<10, agentBinary),
			// Losing the terminal sends the hangup to the shell and to all it
			// runs, which setsid makes a group of its own here. The whole group
			// has to end, not just its shell, before the machine is looked at.
			containertest.Command{Arguments: []string{"sh", "-c", `setsid bash </tmp/bundle & group=$!
				until grep --quiet --no-messages curl /proc/[0-9]*/comm; do sleep 0.1; done
				kill -HUP "-$group"; wait "$group"; exitCode=$?
				while kill -0 "-$group" 2>/dev/null; do sleep 0.1; done
				exit "$exitCode"`}},
			[]string{"FAILED while downloading"},
		},
	}
	// What the script downloads and compares shows which agent it took: the
	// file there is neither architecture's.
	for processor, architecture := range map[string]string{"x86_64": "amd64", "aarch64": "arm64", "arm64": "arm64"} {
		cases[fmt.Sprintf("another hash on %s", processor)] = stoppingCase{
			otherFileHandler, commandOnProcessor(processor), []string{
				fmt.Sprintf("downloading %s%s\n", environment.releaseServer.url, agentFilePath("0.3.0", architecture)),
				fmt.Sprintf("this release's is %s.", environment.agentHashes[architecture]),
			},
		}
	}
	for name, testCase := range cases {
		test.Run(name, func(test *testing.T) {
			for architecture := range environment.agentHashes {
				environment.releaseServer.serve(agentFilePath("0.3.0", architecture), testCase.agentFile)
			}
			result := machine.Run(test, testCase.command)
			if result.ExitCode == 0 {
				test.Error("the bundle ended with exit code 0")
			}
			for _, want := range append(testCase.wantOutput, "nothing on this machine was changed") {
				if !strings.Contains(result.Output, want) {
					test.Errorf("the bundle wrote\n%s\nwant it to hold %q", result.Output, want)
				}
			}
			checkUnchanged(test, before, installedFiles(test, machine))
		})
	}
}

// stallDuration is how long a stalled download stays that way: much longer
// than the 30 seconds that the installer waits.
const stallDuration = 2 * time.Minute

// trickleHandler serves content after stallDuration, and until then
// bytesPerSecond zeros a second. With 0 it sends nothing before content, not
// even the start of a response.
func trickleHandler(bytesPerSecond int, content []byte) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for end := time.Now().Add(stallDuration); time.Now().Before(end); {
			if bytesPerSecond > 0 {
				if _, writeError := writer.Write(make([]byte, bytesPerSecond)); writeError != nil {
					return
				}
				if flushError := http.NewResponseController(writer).Flush(); flushError != nil {
					return
				}
			}
			select {
			case <-ticker.C:
			case <-request.Context().Done():
				return
			}
		}
		_, _ = writer.Write(content) // a failed write fails the download, which the test sees
	})
}

// AC-8: a server that takes the connection and then sends nothing, or next to
// nothing, doesn't hold up the install: the one download stops well before
// the server goes on, and nothing is changed. wget has no lowest speed, so for
// it only silence is tried.
func TestLinuxBundleStopsAStalledDownload(test *testing.T) {
	test.Parallel()
	for name, testCase := range map[string]struct {
		bytesPerSecond int
		hiddenProgram  string
	}{
		"curl and silence":     {0, "wget"},
		"curl and a few bytes": {10, "wget"},
		"wget and silence":     {0, "curl"},
	} {
		test.Run(name, func(test *testing.T) {
			test.Parallel()
			agentBinary := []byte("stands in for the agent: nothing in this test runs it")
			environment := newInstallEnvironment(test, agentBinary)
			machine := environment.startMachine(test)
			machine.MustRun(test, "rm", fmt.Sprintf("/usr/bin/%s", testCase.hiddenProgram))
			before := installedFiles(test, machine)
			var requestCount atomic.Int64
			stallingHandler := trickleHandler(testCase.bytesPerSecond, agentBinary)
			environment.releaseServer.serve(agentFilePath("0.3.0", runtime.GOARCH), http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				requestCount.Add(1)
				stallingHandler.ServeHTTP(writer, request)
			}))

			startedAt := time.Now()
			result := paste(test, machine, environment.register(test, machine.Address).Bundle)
			if elapsed := time.Since(startedAt); elapsed >= stallDuration {
				test.Errorf("the bundle ended after %v, want it to stop the download by itself", elapsed)
			}
			if result.ExitCode == 0 || !strings.Contains(result.Output, "FAILED while downloading") {
				test.Errorf("the bundle ended with exit code %d:\n%s\nwant it to fail while downloading", result.ExitCode, result.Output)
			}
			if requests := requestCount.Load(); requests != 1 {
				test.Errorf("the bundle asked for the agent %d times, want once", requests)
			}
			checkUnchanged(test, before, installedFiles(test, machine))
		})
	}
}

// halfwayAgent stands in for an agent whose commands can be made to fail, by
// a file on the machine. Its state is the token it was enrolled with.
const halfwayAgent = `#!/bin/sh
[ -e "/tmp/$1-fails" ] && exit 1
[ "$1" = enroll ] && exec sh -c 'echo "$ELOHIM_AGENT_TOKEN" >"$1/token"' sh "$3"
exec sleep infinity
`

// AC-8, AC-9: an install that fails part-way says where, and pasting a bundle
// again completes it. Over an agent that was running, one that fails to
// enroll leaves the old enrollment whole and the agent running.
func TestLinuxBundleFailingHalfwayCanBeRepeated(test *testing.T) {
	test.Parallel()
	environment := newInstallEnvironment(test, []byte(halfwayAgent))
	machine := environment.startMachine(test)
	registered := environment.register(test, machine.Address)

	machine.MustRun(test, "touch", "/tmp/run-fails")
	failedResult := paste(test, machine, registered.Bundle)
	if failedResult.ExitCode == 0 || !strings.Contains(failedResult.Output, "FAILED while checking that the service stays active") {
		test.Errorf("with an agent that doesn't run, the bundle ended with exit code %d:\n%s", failedResult.ExitCode, failedResult.Output)
	}
	machine.MustRun(test, "rm", "/tmp/run-fails")
	mustPaste(test, machine, registered.Bundle)

	processIDBefore := mainProcessID(test, machine)
	machine.MustRun(test, "touch", "/tmp/enroll-fails")
	failedResult = paste(test, machine, environment.issueToken(test, registered.MachineID).Bundle)
	for _, want := range []string{"FAILED while enrolling the agent", "starting the agent that was running before"} {
		if failedResult.ExitCode == 0 || !strings.Contains(failedResult.Output, want) {
			test.Errorf("with an agent that doesn't enroll, the bundle ended with exit code %d:\n%s\nwant it to hold %q", failedResult.ExitCode, failedResult.Output, want)
		}
	}
	if serviceState := machine.MustRun(test, "systemctl", "is-active", "elohim-agent.service"); serviceState != "active" {
		test.Errorf("the service is %s after the failed install, want active", serviceState)
	}
	if processID := mainProcessID(test, machine); processID == processIDBefore {
		test.Error("the agent wasn't stopped before its binary was replaced")
	}
	if token := machine.MustRun(test, "cat", fmt.Sprintf("%s/token", agentStateFolder)); token != registered.Token {
		test.Error("the failed install changed the agent's enrollment")
	}
}

// AC-8, AC-14: typed into a terminal in each shell a root user may have, the
// bundle and the removal block run in a shell of their own, so their failure,
// here for want of systemd, leaves the user's shell open and able to run the
// next line. Cut short anywhere, they run nothing.
func TestLinuxScriptsAreSafeToPaste(test *testing.T) {
	test.Parallel()
	environment := newInstallEnvironment(test, []byte("stands in for the agent: nothing in this test runs it"))
	machine := containertest.Start(test, "--network", "none", containertest.BuildDebianImage(test), "sleep", "infinity")
	for scriptName, pasted := range map[string]struct {
		script      string
		wantRefusal string
	}{
		"bundle":  {environment.register(test, "192.0.2.1").Bundle, "elohim: FAILED while checking this machine"},
		"removal": {removalBlock(test), "elohim: nothing was removed."},
	} {
		for shellName, shell := range map[string]string{"bash": "bash --norc -i", "dash": "dash -i", "zsh": "zsh -f -i", "ksh": "ksh -i"} {
			test.Run(fmt.Sprintf("%s in %s", scriptName, shellName), func(test *testing.T) {
				// The terminal shows what is typed too, so what is looked for in
				// the output isn't in the script or the line after it as such.
				//
				// script loses text it hasn't passed on yet when its input ends while
				// the terminal's buffer is full (14 hangs in 600 runs), and a real
				// terminal never ends its input after a paste. So this shell keeps
				// the input open on a pipe until script is gone, and the 60 seconds
				// end a shell that stays open, which fails the exit code check.
				const typeIntoTerminal = `
					pipe=$(mktemp -u) && mkfifo "$pipe" || exit
					timeout 60 script --quiet --command "$1" /dev/null <"$pipe" &
					exec 3>"$pipe"
					rm "$pipe"
					cat >&3
					wait "$!"`
				result := machine.Run(test, containertest.Command{
					Arguments: []string{"sh", "-c", typeIntoTerminal, "sh", shell},
					Input:     fmt.Sprintf("%secho the shell is open: $((6 * 7))\nexit\n", pasted.script),
				})
				if result.ExitCode != 0 {
					test.Errorf("the terminal ended with exit code %d, which is not 0 (124 is a shell still open after 60 seconds):\n%s", result.ExitCode, result.Output)
				}
				for _, want := range []string{"elohim: This machine is not running systemd", pasted.wantRefusal, "the shell is open: 42"} {
					if !strings.Contains(result.Output, want) {
						test.Errorf("the terminal shows\n%s\nwant it to hold %q", result.Output, want)
					}
				}
			})
		}

		// The script without its last two lines, which run it and end the
		// heredoc, and then one line less each time. The last line that runs it
		// is tried half typed too.
		lines := strings.SplitAfter(pasted.script, "\n")
		lastCall := lines[len(lines)-3]
		body := strings.Join(lines[:len(lines)-3], "")
		machine.WriteFile(test, "/tmp/body", body)
		machine.WriteFile(test, "/tmp/half-typed", body+lastCall[:len(lastCall)-3])
		const pasteEachPart = `
			lines=$(wc -l </tmp/body)
			while [ "$lines" -gt 0 ]; do head -n "$lines" /tmp/body | "$1"; lines=$((lines - 1)); done
			"$1" </tmp/half-typed
			true`
		for _, shell := range []string{"bash", "dash", "zsh", "ksh"} {
			if output := machine.MustRun(test, "sh", "-c", pasteEachPart, "sh", shell); strings.Contains(output, "elohim: ") {
				test.Errorf("a part of the %s ran in %s:\n%s", scriptName, shell, output)
			}
		}
	}
}
