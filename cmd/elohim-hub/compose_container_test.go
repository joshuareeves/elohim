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
	"elohim/internal/shared/release"
)

// Integration tests for spec m2/hub-image: the hub's image, built and uploaded as a release
// does it, and that release's compose file, on machines with a Docker of their own. AC numbers
// refer to the spec.

const (
	// olderVersion and newerVersion are releases that the tests make. Their main databases are the
	// same.
	olderVersion, newerVersion = "0.3.0", "0.4.0"
	// migratedVersion is a made-up newer one, whose main database has a migration more than this
	// source.
	migratedVersion = "0.5.0"
	// composeFolder is where the machines have the compose file, unless a test goes to
	// another folder. Its name isn't the project's, which Compose would otherwise take from it.
	composeFolder = "/srv/hub-files"
	// certificatesFolder is where the builder has what stands in for the image that the hub's
	// Dockerfile pins.
	certificatesFolder = "/certificates"
	// volumesFolder is where Docker keeps its volumes there.
	volumesFolder    = "/var/lib/docker/volumes"
	dataVolumeFolder = volumesFolder + "/elohim-hub-data/_data"
	keyVolumeFolder  = volumesFolder + "/elohim-hub-key/_data"
	// diskFolder is where mountDisk mounts the machines' other disk, as on the user page.
	diskFolder = "/mnt/disk"
	// packagedOwner is the user and the group that the hub's image sets.
	packagedOwner = packagedUserID + ":" + packagedUserID
)

// hubReleases are releases of the test's, with their images in a registry of its own.
type hubReleases struct {
	network         containertest.Network
	registryAddress string
	// builder is the machine that built the images.
	builder containertest.Container
	// folders are where tools/build-release.sh put them on this machine, by version.
	folders map[string]string
	// digests are those of the hub's image, by version.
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

// releaseHub builds the versions with the script of the release workflow, and uploads their images to
// a registry on network.
func releaseHub(test *testing.T, network containertest.Network, versions ...string) hubReleases {
	test.Helper()
	registryAddress := containertest.StartRegistry(test, network)
	releases := hubReleases{
		network: network, registryAddress: registryAddress, folders: map[string]string{}, digests: map[string]string{},
		builder: containertest.StartDockerHost(test, network, registryAddress, containertest.ContainerdStore),
	}
	releases.builder.MustRun(test, "mkdir", "-p", certificatesFolder+"/etc/ssl/certs")
	releases.builder.WriteFile(test, certificatesFolder+"/etc/ssl/certs/ca-certificates.crt", authorityCertificates(test))
	for _, version := range versions {
		var environment []string
		if version == migratedVersion {
			environment = []string{"GOFLAGS=" + newerMigrationFlag(test)}
		}
		releases.folders[version] = buildRelease(test, releases.builder, registryAddress, version, environment)
	}
	// AC-3 of m2/release-workflow: the builds have published nothing.
	var catalog struct{ Repositories []string }
	catalogAnswer := releases.builder.MustRun(test, "wget", "-q", "-O", "-", fmt.Sprintf("http://%s/v2/_catalog", registryAddress))
	if decodeError := json.Unmarshal([]byte(catalogAnswer), &catalog); decodeError != nil || len(catalog.Repositories) > 0 {
		test.Fatalf("before the upload, the registry has %s, want no images (%v)", catalogAnswer, decodeError)
	}
	for _, version := range versions {
		folder := releases.folders[version]
		releases.upload(test, folder, version)
		releases.digests[version] = imageDigests(test, folder)[release.ComponentHub]
	}
	return releases
}

// newerMigrationFlag returns the flag with which Go builds a hub that has one migration of the main
// database more than this source, with a number that no real one gets soon.
func newerMigrationFlag(test *testing.T) string {
	test.Helper()
	const schemaVersion = 90_001
	name := fmt.Sprintf("%d_newer.sql", schemaVersion)
	migration, found := databasetest.NewerMainMigrations(test, database.MainMigrations(), schemaVersion)[name]
	if !found {
		test.Fatalf("there is no made-up migration %s", name)
	}
	return overlayFlag(test, "../../internal/hub/database/migrations/main/"+name, migration.Data)
}

// composeFile returns the compose file of the version's release.
func (releases hubReleases) composeFile(test *testing.T, version string) string {
	test.Helper()
	return readReleaseFile(test, releases.folders[version], "compose.yaml")
}

// replaceOnce replaces a part of text that has to be in it exactly once.
func replaceOnce(test *testing.T, text, replaced, replacement string) string {
	test.Helper()
	if count := strings.Count(text, replaced); count != 1 {
		test.Fatalf("%q is there %d times, want once, in:\n%s", replaced, count, text)
	}
	return strings.Replace(text, replaced, replacement, 1)
}

// hubHost is a machine with Docker and the hub's compose file. The test is a visitor from
// another machine.
type hubHost struct {
	containertest.Container
	// folder is the one that commands are run in, which has the compose file.
	folder string
	// port is the one that the hub is at, or "" for 443.
	port string
	// client only connects to the machine. It keeps the session of setUp.
	client *http.Client
}

// startHubHost starts a machine with the compose file. The hub doesn't run yet.
func startHubHost(test *testing.T, releases hubReleases, composeFile string) hubHost {
	test.Helper()
	host := hubHost{Container: containertest.StartNetworkedDockerHost(test, releases.network, releases.registryAddress), folder: composeFolder}
	host.MustRun(test, "mkdir", composeFolder)
	host.writeComposeFile(test, composeFile)

	transport := hubClient.Transport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Control: func(_, address string, _ syscall.RawConn) error {
		if !strings.HasPrefix(address, host.Address+":") {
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
	host.WriteFile(test, host.folder+"/compose.yaml", composeFile)
}

// watchCommands has the shell keep the exit code of the first command that has failed, and end with
// it. A failed command on the left of a || counts too.
const watchCommands = `keepFailure() { lastCode=$?; [ "$lastCode" = 0 ] || failedCode=${failedCode:-$lastCode}; }; ` +
	"trap keepFailure DEBUG; trap 'keepFailure; exit \"${failedCode:-0}\"' EXIT\n"

// run runs command lines in the folder with the compose file, as a shell does that a user pastes
// them into: it goes on after a line that has failed, and a command that reads input gets the lines
// after it. The exit code is that of the first command that has failed.
func (host hubHost) run(test *testing.T, commandLines string) containertest.Result {
	test.Helper()
	return host.Run(test, containertest.Command{
		Arguments: []string{"sh", "-c", `cd "$1" && exec bash -s`, "sh", host.folder},
		Input:     watchCommands + strings.TrimSuffix(commandLines, "\n") + "\n",
	})
}

// mustRun is run for commands that have to succeed, and returns their output.
func (host hubHost) mustRun(test *testing.T, commandLines string) string {
	test.Helper()
	result := host.run(test, commandLines)
	if result.ExitCode != 0 {
		test.Fatalf("%s ended with exit code %d:\n%s\nthe hub's log:\n%s", commandLines, result.ExitCode, result.Output, host.logs(test))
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
	authority := host.Address
	if host.port != "" {
		authority = net.JoinHostPort(host.Address, host.port)
	}
	request, requestError := http.NewRequestWithContext(test.Context(), method, fmt.Sprintf("https://%s%s", authority, path), strings.NewReader(body))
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

// setUp creates the first admin with the last setup token in logs, the hub's, and signs them
// in. It returns the key of their authenticator, and their recovery codes.
func (host hubHost) setUp(test *testing.T, logs string) (appKey string, recoveryCodes []string) {
	test.Helper()
	tokens := setupTokenPattern.FindAllStringSubmatch(logs, -1)
	if len(tokens) == 0 {
		test.Fatalf("the hub's log has no setup token:\n%s", logs)
	}
	host.send(test, http.MethodPost, setupPath, setupBody(tokens[len(tokens)-1][1], "admin", accountstest.Password), http.StatusOK)
	return host.setUpSecondFactor(test)
}

// setUpSecondFactor does the last step of a sign-in that leads to setting up an authenticator, which
// begins the session. It returns the authenticator's key, whose code of now is used, and the new recovery
// codes.
func (host hubHost) setUpSecondFactor(test *testing.T) (appKey string, recoveryCodes []string) {
	test.Helper()
	setup := decodeAnswer[struct{ Key string }](test, host.send(test, http.MethodGet, signInSetupPath, "", http.StatusOK))
	signInAnswer := host.send(test, http.MethodPost, firstCodePath, codeBody(accountstest.AuthenticatorCode(test, setup.Key, time.Now())), http.StatusCreated)
	return setup.Key, decodeAnswer[struct{ RecoveryCodes []string }](test, signInAnswer).RecoveryCodes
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

// mountDisk mounts the machine's other disk at diskFolder. Its content outlives an umount.
func (host hubHost) mountDisk(test *testing.T) {
	test.Helper()
	// On the disk of Docker's storage, since a hub's data can't be in memory.
	const disk = "/var/lib/docker/other-disk"
	host.MustRun(test, "mkdir", "-p", disk, diskFolder)
	host.MustRun(test, "mount", "--bind", disk, diskFolder)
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
	releases := releaseHub(test, containertest.NewNetwork(test), olderVersion, newerVersion, migratedVersion)
	for _, testCase := range []struct {
		name string
		run  func(test *testing.T, releases hubReleases)
	}{
		{"the release's folder", checkReleaseFolder},
		{"the images", checkReleasedImages},
		{"the programs", checkReleasedPrograms},
		{"the compose file as it is", checkComposeFile},
		{"data and key outlive the container", checkDataOutlivesContainer},
		{"a folder on another disk", checkFolderOnAnotherDisk},
		{"a missing disk with a secret", checkMissingDiskWithSecret},
		{"a secret as the master key", checkSecretAsMasterKey},
		{"the tag latest", checkLatestTag},
		{"stopping while it's in use", checkStopWhileInUse},
		{"the folder of the backups", checkBackupFolder},
		{"restoring", checkRestore},
		{"the user page", checkInstallationGuide},
		{"the page about backups: the folder", checkBackupGuideFolder},
		{"the page about backups: restoring and moving", checkBackupGuideRestore},
		{"the page about updating", checkUpdateGuide},
		{"the page about getting back in", checkGettingBackInGuide},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			test.Parallel()
			testCase.run(test, releases)
		})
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
	wantImage := fmt.Sprintf("%s:v%s@%s", releases.image(release.ComponentHub), olderVersion, releases.digests[olderVersion])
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
	migrateError := database.MigrateMain(testContext, pool, migrations, "v0.1.0", test.TempDir(), slog.New(slog.DiscardHandler))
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
// an empty one, the hub refuses to start, and creates nothing there. The user page's commands
// show that (AC-13, AC-14).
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
	guide := readInstallationGuide(test)
	state, reason := guide.quote(test, "Restarting"), guide.quote(test, "the data folder is probably the wrong one")
	containertest.WaitUntil(test, containedStartTimeout, "the hub to refuse", func() (progress string, isMet bool) {
		progress = host.mustRun(test, guide.lookAtHub)
		return progress, strings.Contains(progress, state) && strings.Contains(progress, reason)
	})
	host.mustRun(test, "docker compose stop")
	if files := host.MustRun(test, "ls", "-A", dataVolumeFolder); files != "" {
		test.Errorf("the hub created something before it refused:\n%s", files)
	}
}

var (
	// commentedFolderPattern finds the lines in the compose file's comments for a folder in
	// place of the data's volume, and commentedCommandPattern the command that creates it.
	commentedFolderPattern  = regexp.MustCompile(`(?m)^      #   - type: "bind"\n(?:^      #     .*\n)+`)
	commentedCommandPattern = regexp.MustCompile(`(?m)^      #   sudo (.*\n)`)
)

// AC-10, AC-13, AC-14: the data can be in a folder on another disk, as the compose file's
// comments and the user page say, with their command. If the disk isn't there, the hub
// doesn't start, and nothing is put in the folder's place. Once it's back, the hub goes on
// with its data.
func checkFolderOnAnotherDisk(test *testing.T, releases hubReleases) {
	guide := readInstallationGuide(test)
	composeFile := releases.composeFile(test, olderVersion)
	commentedLines, commentedCommand := commentedFolderPattern.FindString(composeFile), commentedCommandPattern.FindStringSubmatch(composeFile)
	if commentedCommand == nil || commentedCommand[1] != guide.makeDataFolder || strings.ReplaceAll(commentedLines, "      #   ", "      ") != guide.dataFolderLines {
		test.Errorf("the compose file's comments differ from the user page about a folder:\n%s\nThe page has\n%s%s", composeFile, guide.makeDataFolder, guide.dataFolderLines)
	}
	composeFile = replaceOnce(test, composeFile, guide.dataVolumeLines, guide.dataFolderLines)
	host := startHubHost(test, releases, composeFile)
	host.mountDisk(test)
	host.mustRun(test, guide.makeDataFolder)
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

	host.mountDisk(test)
	if servedFingerprint := host.up(test); servedFingerprint != fingerprint {
		test.Errorf("with the disk back, the hub's certificate is %s, want %s", servedFingerprint, fingerprint)
	}
}

// AC-13, AC-14: with a secret as the master key too, and a folder that was first made without
// the disk, the hub starts empty when the disk is missing, with a warning in its log. Once the
// disk is mounted, the user page's restart brings the data back. AC-10 of m2/upgrade: the hub also
// starts empty with the release's compose file, and goes on with its data once the user's lines are
// back in it.
func checkMissingDiskWithSecret(test *testing.T, releases hubReleases) {
	guide := readInstallationGuide(test)
	composeFile := replaceOnce(test, releases.composeFile(test, olderVersion), guide.dataVolumeLines, guide.dataFolderLines)
	composeFile = replaceOnce(test, composeFile, guide.keyVolumeLines, guide.keySecretLines)
	composeFile += guide.secretFileLines
	host := startHubHost(test, releases, composeFile)
	host.mustRun(test, guide.makeMasterKey+guide.makeDataFolder)
	host.mountDisk(test)
	host.mustRun(test, guide.makeDataFolder)
	fingerprint := host.up(test)

	// What a start of the machine without the disk does.
	host.mustRun(test, "docker compose stop")
	host.MustRun(test, "umount", diskFolder)
	host.mustRun(test, "docker compose start")
	if emptyFingerprint := host.waitUntilServing(test); emptyFingerprint == fingerprint {
		test.Error("the hub has its data without the disk")
	}
	warning := guide.quote(test, "there is a master key but no main database")
	if logs := host.logs(test); strings.Count(logs, warning) != 2 {
		test.Errorf("the hub doesn't warn at its first start and at the one without the disk:\n%s", logs)
	}

	host.mountDisk(test)
	guide.quote(test, fmt.Sprintf("If the data is on another disk, mount that, and run `%s`.", strings.TrimSpace(guide.restart)))
	host.mustRun(test, guide.restart)
	if servedFingerprint := host.waitUntilServing(test); servedFingerprint != fingerprint {
		test.Errorf("with the disk back, the hub's certificate is %s, want %s", servedFingerprint, fingerprint)
	}

	guide.quote(test, fmt.Sprintf("Check that `compose.yaml` still has your lines for the data and the master key. If you change it, run `%s`.", strings.TrimSpace(guide.start)))
	host.writeComposeFile(test, releases.composeFile(test, olderVersion))
	host.mustRun(test, guide.start)
	if emptyFingerprint := host.waitUntilServing(test); emptyFingerprint == fingerprint {
		test.Error("the hub has its data without the user's lines")
	}
	guide.quote(test, `The hub starts, but shows "Set up this hub"`)
	if status := decodeAnswer[struct{ IsNeeded bool }](test, host.send(test, http.MethodGet, setupPath, "", http.StatusOK)); !status.IsNeeded {
		test.Error("the hub without its data doesn't ask to be set up")
	}
	host.writeComposeFile(test, composeFile)
	host.mustRun(test, guide.start)
	if servedFingerprint := host.waitUntilServing(test); servedFingerprint != fingerprint {
		test.Errorf("with the user's lines back, the hub's certificate is %s, want %s", servedFingerprint, fingerprint)
	}
}

// AC-10, AC-13, AC-14: a Docker secret, from a file of the hub's user, works as the master key
// in place of the key's volume, also in the next container. The user page's commands make it,
// without showing it and without letting others than root and the hub read it.
func checkSecretAsMasterKey(test *testing.T, releases hubReleases) {
	guide := readInstallationGuide(test)
	composeFile := replaceOnce(test, releases.composeFile(test, olderVersion), guide.keyVolumeLines, guide.keySecretLines)
	host := startHubHost(test, releases, composeFile+guide.secretFileLines)
	const keyFolder = "/etc/elohim-hub"
	for commandLine := range strings.Lines(guide.makeMasterKey) {
		if output := host.mustRun(test, commandLine); output != "" {
			test.Errorf("%s shows something: %s", commandLine, output)
		}
		if openFiles := host.MustRun(test, "find", keyFolder, "-perm", "/077"); openFiles != "" {
			test.Errorf("after %s, others can use %s", commandLine, openFiles)
		}
	}
	if rights := host.MustRun(test, "stat", "-c", "%a %u:%g", keyFolder+"/master.key"); rights != "400 "+packagedOwner {
		test.Errorf("the master key's file has the mode and the owner %s, want 400 %s", rights, packagedOwner)
	}
	masterKey := host.mustRun(test, guide.showSecret)
	if result := host.run(test, guide.makeMasterKey); result.ExitCode == 0 {
		test.Errorf("the page's commands don't say that there is a master key already:\n%s", result.Output)
	}
	if keyAfterwards := host.mustRun(test, guide.showSecret); keyAfterwards != masterKey {
		test.Error("the page's commands replace a master key that is there")
	}

	fingerprint := host.up(test)
	warning := guide.quote(test, "there is a master key but no main database")
	if logs := host.logs(test); strings.Contains(logs, "generated a new master key") || !strings.Contains(logs, warning) {
		test.Errorf("the hub made a key of its own, or doesn't warn that it's empty:\n%s", logs)
	}
	host.mustRun(test, "docker compose down")
	if servedFingerprint := host.up(test); servedFingerprint != fingerprint {
		test.Errorf("in the next container, the hub's certificate is %s, want %s", servedFingerprint, fingerprint)
	}
	if logs := host.logs(test); strings.Contains(logs, warning) {
		test.Errorf("the hub warns again:\n%s", logs)
	}
	if volumeNames := host.volumeNames(test); volumeNames != "elohim-hub-data" {
		test.Errorf("the machine has the volumes %q, want only the data's", volumeNames)
	}
}

// AC-11, AC-14: a hub started with the tag latest, as docs/updating-the-hub.md has it, works the same,
// and goes on with its data when the tag has moved to a new version. It goes back to the version before by
// that one's own line.
func checkLatestTag(test *testing.T, releases hubReleases) {
	latestImage := releases.image(release.ComponentHub) + ":latest"
	guide := readUpdateGuide(test)
	composeFile := releases.composeFile(test, olderVersion)
	latestImageLine := replaceOnce(test, guide.latestImageLine, "ghcr.io/joshuareeves/elohim-hub:latest", latestImage)
	host := startHubHost(test, releases, replaceOnce(test, composeFile, imageLine(test, composeFile), latestImageLine))
	fingerprints := map[string]struct{}{}
	for _, version := range []string{olderVersion, newerVersion} {
		releases.builder.MustRun(test, "skopeo", "copy", "--all", "--preserve-digests", "--src-tls-verify=false", "--dest-tls-verify=false",
			fmt.Sprintf("docker://%s@%s", releases.image(release.ComponentHub), releases.digests[version]), "docker://"+latestImage)
		host.mustRun(test, guide.pullLatest)
		fingerprints[host.waitUntilServing(test)] = struct{}{}
		if logs := host.logs(test); !strings.Contains(logs, fmt.Sprintf(`"version":"v%s"`, version)) {
			test.Errorf("the hub isn't version %s:\n%s", version, logs)
		}
	}
	if len(fingerprints) != 1 {
		test.Errorf("the two versions have the certificates %v, want one", fingerprints)
	}
	host.setUp(test, host.logs(test))
	guide.quote(test, "Then go on with [Check that it works](#check-that-it-works).")
	host.checkVersion(test, "with the tag latest", guide.lookAtNewer, newerVersion)
	guide.quote(test, "put the line from the page of the old version's release above the one with `latest`, and `# ` in front of the `image:` of that one")
	host.addImageLine(test, imageLine(test, composeFile), latestImageLine)
	host.mustRun(test, guide.startOlder)
	host.checkVersion(test, "back from the tag latest", guide.lookAtOlder, olderVersion)
}

// AC-12: "docker compose stop" gives the hub the time to end by itself and to close its
// databases, also while a request is running and live connections are open whose clients
// don't answer.
func checkStopWhileInUse(test *testing.T, releases hubReleases) {
	host := startHubHost(test, releases, releases.composeFile(test, olderVersion))
	host.up(test)
	host.setUp(test, host.logs(test))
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
