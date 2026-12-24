//go:build integration

package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"elohim/internal/hub/accounts/accountstest"
	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/database/databasetest"
	"elohim/internal/shared/containertest"
)

// Integration tests for spec m2/hub-image: the hub's image, built and pushed as a release
// does it, and the compose file as it is, on machines with a Docker of their own. AC numbers
// refer to the spec.

const (
	// olderVersion and newerVersion are the releases that the tests make.
	olderVersion, newerVersion = "0.3.0", "0.4.0"
	// composeFolder is where the machines have the compose file. Its name isn't the
	// project's, which Compose would otherwise take from it.
	composeFolder = "/srv/hub-files"
	// volumesFolder is where Docker keeps its volumes there.
	volumesFolder    = "/var/lib/docker/volumes"
	dataVolumeFolder = volumesFolder + "/elohim-hub-data/_data"
	keyVolumeFolder  = volumesFolder + "/elohim-hub-key/_data"
	// packagedOwner is the user and the group that the hub's image sets.
	packagedOwner = packagedUserID + ":" + packagedUserID
)

// hubReleases are the two releases of the hub's image, in a registry of the test's.
type hubReleases struct {
	network         containertest.Network
	registryAddress string
	// builder is the machine that built them. Its folder /release has what they were
	// built from.
	builder containertest.Container
	// digests are those of the images, by version.
	digests map[string]string
}

// authorityCertificates returns the public authorities' certificates from the image that
// the hub's Dockerfile pins.
func authorityCertificates(test *testing.T) string {
	test.Helper()
	image := containertest.BuildImageFrom(test, hubDockerfile(test), test.TempDir(), "--target", "certificates")
	container := containertest.Start(test, "--init", "--network", "none", image, "sleep", "infinity")
	return container.MustRun(test, "cat", "/etc/ssl/certs/ca-certificates.crt") + "\n"
}

// releaseHub builds and pushes the hub's image for both versions. The program for this
// machine's architecture is the hub; the one for the other can't run.
func releaseHub(test *testing.T) hubReleases {
	test.Helper()
	network := containertest.NewNetwork(test)
	registryAddress := containertest.StartRegistry(test, network)
	releases := hubReleases{
		network: network, registryAddress: registryAddress, digests: map[string]string{},
		builder: containertest.StartDockerHost(test, network, registryAddress, containertest.ContainerdStore),
	}
	releases.builder.MustRun(test, "mkdir", "-p", "/release/certificates/etc/ssl/certs")
	releases.builder.WriteFile(test, "/release/hub.Dockerfile", hubDockerfile(test))
	releases.builder.WriteFile(test, "/release/certificates/etc/ssl/certs/ca-certificates.crt", authorityCertificates(test))
	for _, version := range []string{olderVersion, newerVersion} {
		programFolder := "/release/hub-" + version
		releases.builder.MustRun(test, "mkdir", programFolder)
		for _, architecture := range []string{"amd64", "arm64"} {
			program := "stands in for the hub: nothing in this test runs it\n"
			if architecture == runtime.GOARCH {
				program = buildHub(test, "-ldflags=-X elohim/internal/shared/version.number=v"+version)
			}
			releases.builder.WriteFile(test, fmt.Sprintf("%s/elohim-hub-linux-%s", programFolder, architecture), program)
		}
		releases.buildImage(test, version, "--tag", fmt.Sprintf("%s/elohim-hub:v%s", registryAddress, version), "--push", "--metadata-file", "/release/hub-image.json")
		var metadata struct {
			Digest string `json:"containerimage.digest"`
		}
		metadataFile := releases.builder.MustRun(test, "cat", "/release/hub-image.json")
		if decodeError := json.Unmarshal([]byte(metadataFile), &metadata); decodeError != nil || metadata.Digest == "" {
			test.Fatalf("no image digest in what the build wrote (decoding: %v):\n%s", decodeError, metadataFile)
		}
		releases.digests[version] = metadata.Digest
	}
	return releases
}

// buildImage builds the hub's image of the version on the builder for both architectures.
// outputArguments say what becomes of it.
func (releases hubReleases) buildImage(test *testing.T, version string, outputArguments ...string) {
	test.Helper()
	arguments := append([]string{
		"docker", "buildx", "build", "--platform", "linux/amd64,linux/arm64", "--file", "/release/hub.Dockerfile",
		// The builder can't reach the registry that the Dockerfile's image comes from.
		"--build-context", "certificates=/release/certificates",
	}, outputArguments...)
	releases.builder.MustRun(test, append(arguments, "/release/hub-"+version)...)
}

// composeFile returns the compose file as the release of the version has it, but with the
// test's registry.
func (releases hubReleases) composeFile(test *testing.T, version string) string {
	test.Helper()
	content, readError := os.ReadFile("../../deploy/compose.yaml")
	if readError != nil {
		test.Fatal(readError)
	}
	text := string(content)
	text = replaceOnce(test, text, "ghcr.io/<owner>/", releases.registryAddress+"/")
	text = replaceOnce(test, text, "<version>", version)
	return replaceOnce(test, text, "<digest>", releases.digests[version])
}

// replaceOnce replaces a part of text that has to be in it exactly once.
func replaceOnce(test *testing.T, text, replaced, replacement string) string {
	test.Helper()
	if count := strings.Count(text, replaced); count != 1 {
		test.Fatalf("the compose file has %q %d times, want once:\n%s", replaced, count, text)
	}
	return strings.Replace(text, replaced, replacement, 1)
}

// hubHost is a machine with Docker and the hub's compose file. The test is a visitor from
// another machine.
type hubHost struct {
	containertest.Container
	// client only connects to port 443 of the machine. It keeps the session of setUp.
	client *http.Client
}

// startHubHost starts a machine with the compose file. The hub doesn't run yet.
func startHubHost(test *testing.T, releases hubReleases, composeFile string) hubHost {
	test.Helper()
	host := hubHost{Container: containertest.StartNetworkedDockerHost(test, releases.network, releases.registryAddress)}
	host.MustRun(test, "mkdir", composeFolder)
	host.writeComposeFile(test, composeFile)
	// The commands are for a user who isn't root.
	host.WriteFile(test, "/usr/local/bin/sudo", "#!/bin/sh\nexec \"$@\"\n")
	host.MustRun(test, "chmod", "0755", "/usr/local/bin/sudo")

	hubAddress := net.JoinHostPort(host.Address, "443")
	transport := hubClient.Transport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Control: func(_, address string, _ syscall.RawConn) error {
		if address != hubAddress {
			return fmt.Errorf("%s isn't the test's machine", address)
		}
		return nil
	}}).DialContext
	test.Cleanup(transport.CloseIdleConnections)
	cookies, jarError := cookiejar.New(nil)
	if jarError != nil {
		test.Fatal(jarError)
	}
	host.client = &http.Client{Transport: transport, Jar: cookies, Timeout: containedStartTimeout}
	return host
}

func (host hubHost) writeComposeFile(test *testing.T, composeFile string) {
	test.Helper()
	host.WriteFile(test, composeFolder+"/compose.yaml", composeFile)
}

// run runs a command line, as a user types it, in the folder with the compose file.
func (host hubHost) run(test *testing.T, commandLine string) containertest.Result {
	test.Helper()
	// Both are arguments of the script, not part of its text.
	return host.Run(test, containertest.Command{Arguments: []string{"sh", "-c", `cd "$1" && eval "$2"`, "sh", composeFolder, commandLine}})
}

// mustRun is run for a command that has to succeed, and returns its output.
func (host hubHost) mustRun(test *testing.T, commandLine string) string {
	test.Helper()
	result := host.run(test, commandLine)
	if result.ExitCode != 0 {
		test.Fatalf("%s ended with exit code %d:\n%s\nthe hub's log:\n%s", commandLine, result.ExitCode, result.Output, host.logs(test))
	}
	return strings.TrimSpace(result.Output)
}

// logs returns what the hub's container has logged, over all its starts.
func (host hubHost) logs(test *testing.T) string {
	test.Helper()
	return host.run(test, "docker compose logs --no-log-prefix elohim-hub").Output
}

// up starts the hub as its users do, waits until it serves, and returns the fingerprint of
// its certificate.
func (host hubHost) up(test *testing.T) (fingerprint string) {
	test.Helper()
	host.mustRun(test, "docker compose up -d")
	return host.waitUntilServing(test)
}

// waitUntilServing waits until the hub answers over HTTPS, and returns the fingerprint of
// its certificate.
func (host hubHost) waitUntilServing(test *testing.T) (fingerprint string) {
	test.Helper()
	containertest.WaitUntil(test, containedStartTimeout, "the hub to serve", func() (progress string, isMet bool) {
		// Not over a connection to the hub before.
		host.client.CloseIdleConnections()
		response, sendError := host.client.Do(host.newRequest(test, http.MethodGet, setupPath, ""))
		if sendError != nil {
			return fmt.Sprintf("%v\n%s", sendError, host.logs(test)), false
		}
		fingerprint = fingerprintOf(response.TLS.PeerCertificates[0].Raw)
		closeError := response.Body.Close()
		return fmt.Sprintf("status %d (%v)", response.StatusCode, closeError), response.StatusCode == http.StatusOK && closeError == nil
	})
	return fingerprint
}

func (host hubHost) newRequest(test *testing.T, method, path, body string) *http.Request {
	test.Helper()
	request, requestError := http.NewRequestWithContext(test.Context(), method, fmt.Sprintf("https://%s%s", host.Address, path), strings.NewReader(body))
	if requestError != nil {
		test.Fatal(requestError)
	}
	request.Header.Set("Content-Type", "application/json")
	return request
}

// send sends the hub a request, whose answer has to have wantStatus, and returns the
// answer's body.
func (host hubHost) send(test *testing.T, method, path, body string, wantStatus int) []byte {
	test.Helper()
	response, sendError := host.client.Do(host.newRequest(test, method, path, body))
	if sendError != nil {
		test.Fatal(sendError)
	}
	content, readError := io.ReadAll(response.Body)
	if closeError := response.Body.Close(); readError != nil || closeError != nil || response.StatusCode != wantStatus {
		test.Fatalf("%s %s answers %d %s, want %d (%v)", method, path, response.StatusCode, content, wantStatus, errors.Join(readError, closeError))
	}
	return content
}

// setUp creates the first admin with the setup token in the hub's log, and signs them in.
func (host hubHost) setUp(test *testing.T) {
	test.Helper()
	logs := host.logs(test)
	tokens := setupTokenPattern.FindAllStringSubmatch(logs, -1)
	if len(tokens) == 0 {
		test.Fatalf("the hub's log has no setup token:\n%s", logs)
	}
	host.send(test, http.MethodPost, setupPath, setupBody(tokens[len(tokens)-1][1], "admin", accountstest.Password), http.StatusOK)
	setup := decodeAnswer[struct{ Key string }](test, host.send(test, http.MethodGet, signInSetupPath, "", http.StatusOK))
	host.send(test, http.MethodPost, firstCodePath, codeBody(accountstest.AuthenticatorCode(test, setup.Key, time.Now())), http.StatusCreated)
}

// startRequest sends the hub a request whose body doesn't come, and waits until the hub reads
// the body. The request goes on until the hub or the test ends.
func (host hubHost) startRequest(test *testing.T) {
	test.Helper()
	transport := host.client.Transport.(*http.Transport)
	connection, dialError := transport.DialContext(test.Context(), "tcp", net.JoinHostPort(host.Address, "443"))
	if dialError != nil {
		test.Fatal(dialError)
	}
	test.Cleanup(func() { _ = connection.Close() }) // the hub has closed it
	tlsConfig := transport.TLSClientConfig.Clone()
	tlsConfig.NextProtos = []string{"http/1.1"}
	tlsConnection := tls.Client(connection, tlsConfig)
	// The hub says to go on once it wants the body.
	_, writeError := fmt.Fprintf(tlsConnection, "POST %s HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: 100\r\nExpect: 100-continue\r\n\r\n",
		sessionPath, host.Address)
	deadlineError := connection.SetReadDeadline(time.Now().Add(containedStartTimeout))
	statusLine, readError := bufio.NewReader(tlsConnection).ReadString('\n')
	if requestError := errors.Join(writeError, deadlineError, readError); requestError != nil || !strings.HasPrefix(statusLine, "HTTP/1.1 100 ") {
		test.Fatalf("the hub answers a request without its body with %q, want 100 (%v)", statusLine, requestError)
	}
}

// hubContainer is the part of docker inspect's answer that the compose file and the hub's
// image decide.
type hubContainer struct {
	ID    string `json:"Id"`
	State struct {
		// ProcessID is the hub's on the machine, or 0 if it isn't running.
		ProcessID int `json:"Pid"`
		ExitCode  int
	}
	HostConfig struct {
		IsPrivileged        bool     `json:"Privileged"`
		AddedCapabilities   []string `json:"CapAdd"`
		DroppedCapabilities []string `json:"CapDrop"`
		SecurityOptions     []string `json:"SecurityOpt"`
		IsReadOnly          bool     `json:"ReadonlyRootfs"`
		RestartPolicy       struct{ Name string }
		LogConfig           struct {
			Type    string
			Options map[string]string `json:"Config"`
		}
	}
	Config struct {
		Image  string
		Labels map[string]string
	}
	Mounts []struct {
		Type, Name, Destination string
	}
}

func (host hubHost) inspect(test *testing.T) hubContainer {
	test.Helper()
	var containers []hubContainer
	description := host.mustRun(test, "docker inspect $(docker compose ps --all --quiet elohim-hub)")
	if decodeError := json.Unmarshal([]byte(description), &containers); decodeError != nil || len(containers) != 1 {
		test.Fatalf("there are %d containers of the hub, want one (%v)", len(containers), decodeError)
	}
	return containers[0]
}

// volumeNames returns the names of the volumes on the machine.
func (host hubHost) volumeNames(test *testing.T) string {
	test.Helper()
	return strings.Join(strings.Fields(host.mustRun(test, "docker volume ls --quiet | sort")), " ")
}

// writeDataFile writes a file of the hub's into the folder of its data's volume.
func (host hubHost) writeDataFile(test *testing.T, name, content string) {
	test.Helper()
	path := filepath.Join(dataVolumeFolder, name)
	host.WriteFile(test, path, content)
	host.MustRun(test, "chmod", "0600", path)
	host.MustRun(test, "chown", packagedOwner, path)
}

// auditRecords returns the audit log of a hub that has stopped.
func (host hubHost) auditRecords(test *testing.T) []audit.Record {
	test.Helper()
	content, decodeError := base64.StdEncoding.DecodeString(strings.ReplaceAll(host.MustRun(test, "base64", dataVolumeFolder+"/audit.db"), "\n", ""))
	if decodeError != nil {
		test.Fatal(decodeError)
	}
	dataDirectory := test.TempDir()
	if writeError := os.WriteFile(filepath.Join(dataDirectory, "audit.db"), content, 0o600); writeError != nil {
		test.Fatal(writeError)
	}
	return auditRecords(test, dataDirectory)
}

// The hub's image and its compose file, on machines of their own that share the releases.
func TestReleasedHubInDocker(test *testing.T) {
	test.Parallel()
	releases := releaseHub(test)
	for _, testCase := range []struct {
		name string
		run  func(test *testing.T, releases hubReleases)
	}{
		{"the image", checkReleasedImage},
		{"the compose file as it is", checkComposeFile},
		{"data and key outlive the container", checkDataOutlivesContainer},
		{"a folder on another disk", checkFolderOnAnotherDisk},
		{"a secret as the master key", checkSecretAsMasterKey},
		{"the tag latest", checkLatestTag},
		{"stopping while it's in use", checkStopWhileInUse},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			test.Parallel()
			testCase.run(test, releases)
		})
	}
}

// AC-5: the image that is released is for both architectures. It has the user, the label and
// no declared volumes, as users' files rely on.
func checkReleasedImage(test *testing.T, releases hubReleases) {
	index := releases.builder.MustRun(test, "docker", "manifest", "inspect", "--insecure",
		fmt.Sprintf("%s/elohim-hub@%s", releases.registryAddress, releases.digests[olderVersion]))
	var decodedIndex struct {
		Manifests []struct {
			Platform struct{ OS, Architecture string }
		}
	}
	if decodeError := json.Unmarshal([]byte(index), &decodedIndex); decodeError != nil {
		test.Fatal(decodeError)
	}
	platforms := map[string]struct{}{}
	for _, manifest := range decodedIndex.Manifests {
		platforms[fmt.Sprintf("%s/%s", manifest.Platform.OS, manifest.Platform.Architecture)] = struct{}{}
	}
	delete(platforms, "unknown/unknown") // what the builder says about how it built them
	if want := map[string]struct{}{"linux/amd64": {}, "linux/arm64": {}}; !maps.Equal(platforms, want) {
		test.Errorf("the image is for %v, want %v", platforms, want)
	}

	settings := releases.builder.MustRun(test, "docker", "image", "inspect", "--format", "{{json .Config.Volumes}} {{.Config.User}} {{index .Config.Labels \"elohim.component\"}}",
		fmt.Sprintf("%s/elohim-hub:v%s", releases.registryAddress, olderVersion))
	if want := fmt.Sprintf("null %s hub", packagedOwner); settings != want {
		test.Errorf("the image's volumes, user and label are %q, want %q", settings, want)
	}
}

// AC-6, AC-8, AC-9, AC-11, AC-12: the hub starts from the compose file and answers over HTTPS
// on the machine's IPv4 addresses, and not over IPv6. It runs as an ordinary user without
// any rights, and can write only to its two volumes. The commands beside it work. Docker
// starts it again when it dies. Its log is limited, and names the certificate, but not the
// container. A failed sign-in is in the audit log with the visitor's own address.
func checkComposeFile(test *testing.T, releases hubReleases) {
	host := startHubHost(test, releases, releases.composeFile(test, olderVersion))
	fingerprint := host.up(test)

	if result := host.Run(test, containertest.Command{Arguments: []string{"nc", "-z", "-w", "5", "127.0.0.1", "443"}}); result.ExitCode != 0 {
		test.Errorf("the port is closed at 127.0.0.1: %s", result.Output)
	}
	// The kernel answers there, so a refusal is about the port.
	host.MustRun(test, "ping", "-c", "1", "::1")
	if result := host.Run(test, containertest.Command{Arguments: []string{"nc", "-z", "-w", "5", "::1", "443"}}); result.ExitCode == 0 {
		test.Error("the port is open over IPv6")
	}

	container := host.inspect(test)
	wantImage := fmt.Sprintf("%s/elohim-hub:v%s@%s", releases.registryAddress, olderVersion, releases.digests[olderVersion])
	if settings := container.HostConfig; container.Config.Image != wantImage || settings.RestartPolicy.Name != "unless-stopped" || settings.LogConfig.Type != "json-file" ||
		len(settings.LogConfig.Options) != 2 || settings.LogConfig.Options["max-size"] != "20m" || settings.LogConfig.Options["max-file"] != "5" {
		test.Errorf("the container has the image %s and %+v, want %s, restart unless stopped, and five log files of 20 MB", container.Config.Image, settings, wantImage)
	}
	if project := container.Config.Labels["com.docker.compose.project"]; project != "elohim" {
		test.Errorf("the project is %q, want elohim, whatever the folder's name is", project)
	}
	host.checkRights(test, container)

	logs := host.logs(test)
	if !strings.Contains(logs, fingerprint) || !strings.Contains(logs, `"msg":"hub started; in a browser, open https:// and the address of the machine that the hub's container runs on"`) {
		test.Errorf("the log doesn't say to open the machine's address, or lacks the fingerprint %s:\n%s", fingerprint, logs)
	}
	if strings.Contains(logs, container.ID[:12]) || strings.Contains(logs, `"url"`) {
		test.Errorf("the log has the container's ID %.12s or an address to open:\n%s", container.ID, logs)
	}

	host.send(test, http.MethodPost, sessionPath, signInBody("admin", accountstest.Password), http.StatusBadRequest)
	host.mustRun(test, "docker compose run --rm elohim-hub login allow 192.0.2.7")
	host.mustRun(test, "docker compose exec elohim-hub elohim-hub login allow 192.0.2.7")
	host.mustRun(test, "docker compose run --rm elohim-hub tls reset")
	newFingerprint := fingerprintPattern.FindString(host.mustRun(test, "docker compose exec elohim-hub elohim-hub tls reset"))

	host.MustRun(test, "kill", "-KILL", fmt.Sprint(container.State.ProcessID))
	containertest.WaitUntil(test, containedStartTimeout, "Docker to start the hub again", func() (progress string, isMet bool) {
		processID := host.inspect(test).State.ProcessID
		return fmt.Sprintf("process %d", processID), processID != 0 && processID != container.State.ProcessID
	})
	if servedFingerprint := host.waitUntilServing(test); servedFingerprint != newFingerprint {
		test.Errorf("after a restart the hub serves %s, want the certificate of the last reset %s", servedFingerprint, newFingerprint)
	}

	host.mustRun(test, "docker compose stop")
	var visitors []string
	for _, record := range host.auditRecords(test) {
		if record.Action == "sign_in.failed" {
			visitors = append(visitors, record.SourceIP)
		}
	}
	// The test connects from this machine, which has the gateway's address there.
	if !slices.Equal(visitors, []string{releases.network.Gateway}) {
		test.Errorf("the audit log has failed sign-ins from %q, want one from the visitor %s", visitors, releases.network.Gateway)
	}
}

// checkRights fails the test unless the running container is set up for an ordinary user
// without any rights who can write only to the two volumes, and its process is one.
func (host hubHost) checkRights(test *testing.T, container hubContainer) {
	test.Helper()
	if settings := container.HostConfig; settings.IsPrivileged || !settings.IsReadOnly || len(settings.AddedCapabilities) > 0 ||
		!slices.Equal(settings.DroppedCapabilities, []string{"ALL"}) || !slices.Equal(settings.SecurityOptions, []string{"no-new-privileges:true"}) {
		test.Errorf("the container has %+v, want a read-only file system, no capabilities and no new privileges", settings)
	}
	mountsByDestination := map[string]string{}
	for _, mounted := range container.Mounts {
		mountsByDestination[mounted.Destination] = fmt.Sprintf("%s %s", mounted.Type, mounted.Name)
	}
	if want := map[string]string{packagedDataFolder: "volume elohim-hub-data", packagedKeyFolder: "volume elohim-hub-key"}; !maps.Equal(mountsByDestination, want) {
		test.Errorf("the container has the mounts %v, want %v", mountsByDestination, want)
	}

	processFolder := fmt.Sprintf("/proc/%d", container.State.ProcessID)
	status := map[string]string{}
	for line := range strings.Lines(host.MustRun(test, "cat", processFolder+"/status")) {
		name, value, _ := strings.Cut(line, ":")
		status[name] = strings.Join(strings.Fields(value), " ")
	}
	const noCapabilities = "0000000000000000"
	// The real, the effective, the saved and the file system's.
	onlyHubUser := fmt.Sprintf("%[1]s %[1]s %[1]s %[1]s", packagedUserID)
	for name, want := range map[string]string{
		"Uid": onlyHubUser, "Gid": onlyHubUser, "Groups": packagedUserID, "NoNewPrivs": "1",
		"CapInh": noCapabilities, "CapPrm": noCapabilities, "CapEff": noCapabilities, "CapBnd": noCapabilities, "CapAmb": noCapabilities,
	} {
		if status[name] != want {
			test.Errorf("the hub's process has %s %q, want %q", name, status[name], want)
		}
	}

	var writablePoints []string
	for line := range strings.Lines(host.MustRun(test, "cat", processFolder+"/mounts")) {
		// What is mounted, where, the kind of file system, and the options.
		fields := strings.Fields(line)
		if _, isVirtual := virtualFileSystems[fields[2]]; !isVirtual && !strings.HasPrefix(fields[3], "ro") {
			writablePoints = append(writablePoints, fields[1])
		}
	}
	slices.Sort(writablePoints)
	if want := []string{packagedDataFolder, packagedKeyFolder}; !slices.Equal(writablePoints, want) {
		test.Errorf("in the container, these can be written to: %q, want %q", writablePoints, want)
	}
}

// virtualFileSystems are the kinds of the kernel's own file systems and of memory, which
// Docker mounts in every container.
var virtualFileSystems = map[string]struct{}{"proc": {}, "tmpfs": {}, "devpts": {}, "mqueue": {}, "sysfs": {}, "cgroup2": {}}

// databaseWithSessions returns the content of a main database that migrations lead to,
// with a user "admin" and 5000 sessions of theirs. To delete them, SQLite needs a
// temporary file.
func databaseWithSessions(test *testing.T, migrations fs.FS) string {
	test.Helper()
	const sessionCount = 5000
	testContext := context.Background()
	path := filepath.Join(test.TempDir(), "elohim.db")
	pool, openError := database.Open(testContext, path)
	if openError != nil {
		test.Fatal(openError)
	}
	migrateError := database.MigrateMain(testContext, pool, migrations, test.TempDir(), slog.New(slog.DiscardHandler))
	_, fillError := pool.ExecContext(testContext, `
		INSERT INTO users (id, username, role, password_hash, password_salt, password_memory_kibibytes, password_passes, password_lanes, created_at)
		VALUES ('user-1', 'admin', 'admin', x'00', x'00', 1, 1, 1, 0);
		WITH RECURSIVE numbers (number) AS (SELECT 1 UNION ALL SELECT number + 1 FROM numbers WHERE number < ?)
		INSERT INTO sessions SELECT 'session-' || number, randomblob(32), 'user-1', 0, 0 FROM numbers;`, sessionCount)
	if seedError := errors.Join(migrateError, fillError, pool.Close()); seedError != nil {
		test.Fatal(seedError)
	}
	content, readError := os.ReadFile(filepath.Clean(path))
	if readError != nil {
		test.Fatal(readError)
	}
	return string(content)
}

// AC-6, AC-7, AC-10: an older hub's data is migrated, with a snapshot. Data and key are in a
// volume each, and outlive "docker compose down" and "up", and a new version of the image.
// The commands have room for SQLite's temporary files. If the data's volume is replaced by
// an empty one, the hub refuses to start, and creates nothing there.
func checkDataOutlivesContainer(test *testing.T, releases hubReleases) {
	host := startHubHost(test, releases, releases.composeFile(test, olderVersion))
	host.mustRun(test, "docker compose create")
	host.writeDataFile(test, "elohim.db", databaseWithSessions(test, databasetest.MigrationsBefore(test, database.MainMigrations(), "00018")))
	fingerprint := host.up(test)
	if logs := host.logs(test); !strings.Contains(logs, `"msg":"migrated the main database"`) || !strings.Contains(logs, "generated a new master key") {
		test.Errorf("the hub migrated nothing, or made no master key:\n%s", logs)
	}
	if snapshots := host.MustRun(test, "ls", dataVolumeFolder+"/snapshots"); !strings.HasSuffix(snapshots, "-v17.db") {
		test.Errorf("the snapshots are %q, want one of version 17", snapshots)
	}
	if files := host.MustRun(test, "ls", "-A", keyVolumeFolder); files != "master.key" {
		test.Errorf("the key's volume has %q, want the master key", files)
	}
	if files := host.MustRun(test, "find", dataVolumeFolder, "-name", "master.key"); files != "" {
		test.Errorf("the data's volume has a master key too: %s", files)
	}

	host.mustRun(test, "docker compose down")
	for _, version := range []string{olderVersion, newerVersion} {
		host.writeComposeFile(test, releases.composeFile(test, version))
		servedFingerprint := host.up(test)
		logs := host.logs(test)
		if servedFingerprint != fingerprint || strings.Contains(logs, "generated a new master key") {
			test.Errorf("version %s doesn't go on with the data and the key of the container before; its certificate is %s, want %s:\n%s", version, servedFingerprint, fingerprint, logs)
		}
		if !strings.Contains(logs, fmt.Sprintf(`"version":"v%s"`, version)) {
			test.Errorf("the hub isn't version %s:\n%s", version, logs)
		}
	}
	if volumeNames := host.volumeNames(test); volumeNames != "elohim-hub-data elohim-hub-key" {
		test.Errorf("the machine has the volumes %s", volumeNames)
	}

	host.mustRun(test, "docker compose stop")
	host.writeDataFile(test, "elohim.db", databaseWithSessions(test, database.MainMigrations()))
	host.mustRun(test, "docker compose run --rm elohim-hub login reset-password admin")

	host.mustRun(test, "docker compose down")
	host.mustRun(test, "docker volume rm elohim-hub-data")
	host.mustRun(test, "docker compose up -d")
	containertest.WaitUntil(test, containedStartTimeout, "the hub to refuse", func() (progress string, isMet bool) {
		logs := host.logs(test)
		return logs, strings.Contains(logs, "the data folder is probably the wrong one")
	})
	host.mustRun(test, "docker compose stop")
	if files := host.MustRun(test, "ls", "-A", dataVolumeFolder); files != "" {
		test.Errorf("the hub created something before it refused:\n%s", files)
	}
}

// Parts of the compose file that the tests change, as its comments or the user page say.
const (
	dataVolumeLines = `      - type: "volume"
        source: "elohim-hub-data"
        target: "/var/lib/elohim-hub"
`
	keyVolumeLines = `      - type: "volume"
        source: "elohim-hub-key"
        target: "/var/lib/elohim-hub-key"
`
	serviceKeyLines = `    secrets:
      - source: "elohim-hub-key"
        target: "/var/lib/elohim-hub-key/master.key"
`
	topLevelKeyLines = `
secrets:
  elohim-hub-key:
    file: "/srv/elohim-keys/master.key"
`
)

var (
	// commentedFolderPattern finds the lines in the compose file's comments that take the
	// place of dataVolumeLines, and commentedCommandPattern the command.
	commentedFolderPattern  = regexp.MustCompile(`(?m)^      #   - type: "bind"\n(?:^      #     .*\n)+`)
	commentedCommandPattern = regexp.MustCompile(`(?m)^      #   (sudo .*)$`)
)

// AC-10: the data can be in a folder on another disk, as the compose file's comments say,
// with their command. If the disk isn't there, the hub doesn't start, and nothing is put in
// the folder's place. Once it's back, the hub goes on with its data.
func checkFolderOnAnotherDisk(test *testing.T, releases hubReleases) {
	const diskFolder = "/mnt/disk"
	composeFile := releases.composeFile(test, olderVersion)
	folderLines, command := commentedFolderPattern.FindString(composeFile), commentedCommandPattern.FindStringSubmatch(composeFile)
	if folderLines == "" || command == nil {
		test.Fatalf("the compose file's comments have no lines for a folder, or no command:\n%s", composeFile)
	}
	composeFile = replaceOnce(test, composeFile, dataVolumeLines, strings.ReplaceAll(folderLines, "      #   ", "      "))
	host := startHubHost(test, releases, composeFile)
	// On the disk of Docker's storage, since a hub's data can't be in memory.
	host.MustRun(test, "mkdir", "-p", "/var/lib/docker/other-disk", diskFolder)
	mountDisk := func() { host.MustRun(test, "mount", "--bind", "/var/lib/docker/other-disk", diskFolder) }

	mountDisk()
	host.mustRun(test, command[1])
	fingerprint := host.up(test)
	if files := host.MustRun(test, "ls", diskFolder+"/elohim-hub"); !strings.Contains(files, "elohim.db") {
		test.Errorf("the folder has %q, want the hub's data", files)
	}
	if volumeNames := host.volumeNames(test); volumeNames != "elohim-hub-key" {
		test.Errorf("the machine has the volumes %q, want only the key's", volumeNames)
	}

	host.mustRun(test, "docker compose down")
	host.MustRun(test, "umount", diskFolder)
	if result := host.run(test, "docker compose up -d"); result.ExitCode == 0 || !strings.Contains(result.Output, diskFolder+"/elohim-hub") {
		test.Errorf("without the disk, docker compose up ended with exit code %d, want a failure that names the folder:\n%s", result.ExitCode, result.Output)
	}
	if containerIDs := host.mustRun(test, "docker compose ps --quiet"); containerIDs != "" {
		test.Error("the hub runs without its disk")
	}
	if files := host.MustRun(test, "ls", "-A", diskFolder); files != "" {
		test.Errorf("in the place of the disk there is now %q", files)
	}

	mountDisk()
	if servedFingerprint := host.up(test); servedFingerprint != fingerprint {
		test.Errorf("with the disk back, the hub's certificate is %s, want %s", servedFingerprint, fingerprint)
	}
}

// AC-10: a Docker secret, from a file of the hub's user, works as the master key in place of
// the key's volume, also in the next container.
func checkSecretAsMasterKey(test *testing.T, releases hubReleases) {
	composeFile := replaceOnce(test, releases.composeFile(test, olderVersion), keyVolumeLines, serviceKeyLines)
	host := startHubHost(test, releases, composeFile+topLevelKeyLines)
	const keyFile = "/srv/elohim-keys/master.key"
	host.MustRun(test, "mkdir", filepath.Dir(keyFile))
	host.WriteFile(test, keyFile, newMasterKeyLine())
	host.MustRun(test, "chown", packagedOwner, keyFile)
	host.MustRun(test, "chmod", "0400", keyFile)

	fingerprint := host.up(test)
	if logs := host.logs(test); strings.Contains(logs, "generated a new master key") {
		test.Errorf("the hub made a key of its own:\n%s", logs)
	}
	host.mustRun(test, "docker compose down")
	if servedFingerprint := host.up(test); servedFingerprint != fingerprint {
		test.Errorf("in the next container, the hub's certificate is %s, want %s", servedFingerprint, fingerprint)
	}
	if volumeNames := host.volumeNames(test); volumeNames != "elohim-hub-data" {
		test.Errorf("the machine has the volumes %q, want only the data's", volumeNames)
	}
}

// AC-11: a hub started with the tag latest works the same, and goes on with its data when the
// tag has moved to a new version.
func checkLatestTag(test *testing.T, releases hubReleases) {
	latestImage := releases.registryAddress + "/elohim-hub:latest"
	composeFile := releases.composeFile(test, olderVersion)
	exactImage := fmt.Sprintf("%s/elohim-hub:v%s@%s", releases.registryAddress, olderVersion, releases.digests[olderVersion])
	host := startHubHost(test, releases, replaceOnce(test, composeFile, exactImage, latestImage))
	fingerprints := map[string]struct{}{}
	for _, version := range []string{olderVersion, newerVersion} {
		versionImage := fmt.Sprintf("%s/elohim-hub:v%s", releases.registryAddress, version)
		releases.builder.MustRun(test, "docker", "tag", versionImage, latestImage)
		releases.builder.MustRun(test, "docker", "push", latestImage)
		host.mustRun(test, "docker compose pull")
		fingerprints[host.up(test)] = struct{}{}
		if logs := host.logs(test); !strings.Contains(logs, fmt.Sprintf(`"version":"v%s"`, version)) {
			test.Errorf("the hub isn't version %s:\n%s", version, logs)
		}
	}
	if len(fingerprints) != 1 {
		test.Errorf("the two versions have the certificates %v, want one", fingerprints)
	}
}

// AC-12: "docker compose stop" gives the hub the time to end by itself and to close its
// databases, also while a request is running and live connections are open whose clients
// don't answer.
func checkStopWhileInUse(test *testing.T, releases hubReleases) {
	host := startHubHost(test, releases, releases.composeFile(test, olderVersion))
	host.up(test)
	host.setUp(test)
	for range 2 {
		//nolint:bodyclose // Dial's documentation: "You never need to close resp.Body yourself."
		connection, _, dialError := websocket.Dial(test.Context(), fmt.Sprintf("wss://%s%s", host.Address, livePath), &websocket.DialOptions{
			HTTPClient: host.client, HTTPHeader: http.Header{"Origin": {fmt.Sprintf("https://%s", host.Address)}},
		})
		if dialError != nil {
			test.Fatal(dialError)
		}
		// Nobody reads from it, so the client doesn't answer when the hub closes it.
		test.Cleanup(func() { _ = connection.CloseNow() }) // the hub has closed it
	}
	host.startRequest(test)
	const listJournals = "find " + dataVolumeFolder + " -name '*-wal' -o -name '*-shm'"
	if journals := host.mustRun(test, listJournals); !strings.Contains(journals, "/elohim.db-wal") {
		test.Fatalf("while the hub runs, its databases have the journals %q, so none left behind would show nothing", journals)
	}

	host.mustRun(test, "docker compose stop")

	logs := host.logs(test)
	if exitCode := host.inspect(test).State.ExitCode; exitCode != 0 || !strings.Contains(logs, `"msg":"hub stopped"`) {
		test.Errorf("the hub ended with exit code %d, want 0 and its last words in the log:\n%s", exitCode, logs)
	}
	if !strings.Contains(logs, "in-flight requests didn't finish in time") {
		test.Errorf("no request was running when the hub stopped:\n%s", logs)
	}
	if journals := host.mustRun(test, listJournals); journals != "" {
		test.Errorf("the hub didn't close its databases; it left:\n%s", journals)
	}
}
