//go:build integration

package hub

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"

	"elohim/internal/shared/containertest"
)

// Integration test for spec m1/install-bundles, AC-7 and AC-13. The Docker host is a
// container with a daemon of its own, so the compose file mounts that
// container's root and sockets, never this machine's.

const (
	dockerHostName = "docker-host"
	// busSocketPath is where the compose file takes the D-Bus system socket
	// from.
	busSocketPath = "/var/run/dbus/system_bus_socket"
	// composeRemovalCommand and imageRemovalCommand are the two that
	// docs/removing-the-agent.md gives. The second one is for the images that
	// updates left (m1/agent-update).
	composeRemovalCommand = "docker compose down --volumes --rmi all"
	imageRemovalCommand   = "docker image prune --all --force --filter label=elohim.component=agent"
)

// agentContainer is the part of docker inspect's answer that the compose file
// and the agent's image decide.
type agentContainer struct {
	State struct {
		// ProcessID is the agent's on the host, or 0 if it isn't running.
		ProcessID int `json:"Pid"`
	}
	HostConfig struct {
		NetworkMode       string
		ProcessMode       string   `json:"PidMode"`
		IsPrivileged      bool     `json:"Privileged"`
		AddedCapabilities []string `json:"CapAdd"`
		RestartPolicy     struct{ Name string }
	}
	Config struct {
		Environment []string `json:"Env"`
	}
	Mounts []agentMount
}

// agentMount is a mount as docker inspect shows it.
type agentMount struct {
	Type        string
	Name        string
	Source      string
	Destination string
	IsWritable  bool `json:"RW"`
	Propagation string
}

// pushAgentImage builds the agent's image on host from deploy/agent.Dockerfile,
// for both platforms as a release has it, pushes it to repository and returns
// its digest there. A release's build (tools/build-release.sh) writes the image
// into a file instead. agentBinary is the agent for this machine's
// architecture; for the other one the image gets a file that can't run.
func pushAgentImage(test *testing.T, host containertest.Container, repository string, agentBinary []byte) string {
	test.Helper()
	return pushImage(test, host, repository, agentDockerfile(test), agentBinary)
}

func agentDockerfile(test *testing.T) string {
	test.Helper()
	dockerfile, readError := os.ReadFile("../../deploy/agent.Dockerfile")
	if readError != nil {
		test.Fatal(readError)
	}
	return string(dockerfile)
}

// pushImage is pushAgentImage with a Dockerfile of the caller's.
func pushImage(test *testing.T, host containertest.Container, repository, dockerfile string, agentBinary []byte) string {
	test.Helper()
	host.MustRun(test, "mkdir", "-p", "/release/binaries")
	host.WriteFile(test, "/release/agent.Dockerfile", dockerfile)
	for _, architecture := range []string{"amd64", "arm64"} {
		content := agentBinary
		if architecture != runtime.GOARCH {
			content = []byte("stands in for the agent: nothing in this test runs it")
		}
		host.WriteFile(test, fmt.Sprintf("/release/binaries/elohim-agent-linux-%s", architecture), string(content))
	}
	tag := fmt.Sprintf("%s:v0.3.0", repository)
	host.MustRun(test, "docker", "buildx", "build", "--platform", "linux/amd64,linux/arm64",
		"--file", "/release/agent.Dockerfile", "--tag", tag, "--push", "--metadata-file", "/release/agent-image.json", "/release/binaries")
	// Building leaves the image on the host too, and it's the registry that
	// the compose file has to get it from.
	host.MustRun(test, "docker", "image", "rm", tag)

	var metadata struct {
		Digest string `json:"containerimage.digest"`
	}
	metadataFile := host.MustRun(test, "cat", "/release/agent-image.json")
	if decodeError := json.Unmarshal([]byte(metadataFile), &metadata); decodeError != nil || metadata.Digest == "" {
		test.Fatalf("no image digest in what the build wrote (decoding: %v):\n%s", decodeError, metadataFile)
	}
	return metadata.Digest
}

// composeUp starts the compose file in folder with the command in its header.
func composeUp(test *testing.T, host containertest.Container, folder string) containertest.Result {
	test.Helper()
	return runInFolder(test, host, folder, "docker compose up -d")
}

// runInFolder runs a command line of the test's own in folder on host.
func runInFolder(test *testing.T, host containertest.Container, folder, commandLine string) containertest.Result {
	test.Helper()
	// Both are arguments of the script, not part of its text.
	return host.Run(test, containertest.Command{Arguments: []string{"sh", "-c", `cd "$1" && eval "$2"`, "sh", folder, commandLine}})
}

// dockerHoldings lists the IDs of all containers and images and the names of
// all volumes on host.
func dockerHoldings(test *testing.T, host containertest.Container) string {
	test.Helper()
	return host.MustRun(test, "sh", "-c", "docker ps --all --quiet && docker volume ls --quiet && docker image ls --all --quiet")
}

// inspectAgent returns the agent's container on host, with its mounts sorted
// by destination.
func inspectAgent(test *testing.T, host containertest.Container) agentContainer {
	test.Helper()
	containerID := host.MustRun(test, "docker", "ps", "--all", "--quiet", "--filter", "label=com.docker.compose.service=elohim-agent")
	var containers []agentContainer
	if decodeError := json.Unmarshal([]byte(host.MustRun(test, "docker", "inspect", containerID)), &containers); decodeError != nil {
		test.Fatal(decodeError)
	}
	if len(containers) != 1 {
		test.Fatalf("there are %d containers of the agent, want one", len(containers))
	}
	slices.SortFunc(containers[0].Mounts, func(left, right agentMount) int { return strings.Compare(left.Destination, right.Destination) })
	return containers[0]
}

// environmentNames returns the names of a container's variables, without their
// values: one is a token.
func environmentNames(environment []string) []string {
	names := make([]string, 0, len(environment))
	for _, variable := range environment {
		name, _, _ := strings.Cut(variable, "=")
		names = append(names, name)
	}
	return names
}

// AC-7: on a Docker host the compose file from the hub's API pulls the
// agent's image by its digest, and runs an agent that enrolls and that the hub
// lists as up with the host's OS and name. It's in the host's network and
// process namespaces, sees the host's root read-only, mounts made later
// included, and has both sockets and its state in the named volume. Docker
// restarts it when it dies, and the same file started from another folder
// keeps its identity. Without a socket it doesn't start, and nothing is put in
// the socket's place.
//
// AC-13: the first documented command, run beside the compose file, then
// removes the container, the volume and the image, although the file was moved
// since the agent was started. The second one finds nothing more: what it's
// for is in container_update_test.go.
func TestComposeFileRunsAnAgentOnADockerHost(test *testing.T) {
	test.Parallel()
	agentBinary := buildAgent(test, "0.3.0")
	environment := newEmptyInstallEnvironment(test)
	registryAddress := containertest.StartRegistry(test, environment.network)
	host := containertest.StartDockerHost(test, environment.network, registryAddress, containertest.ContainerdStore, "--hostname", dockerHostName)
	repository := fmt.Sprintf("%s/elohim-agent", registryAddress)
	environment.agentImageDigest = pushAgentImage(test, host, repository, agentBinary)
	if holdings := dockerHoldings(test, host); holdings != "" {
		test.Fatalf("before the agent is installed, the host's Docker holds\n%s\nwant nothing", holdings)
	}
	environment.publish(test, "0.3.0", agentBinary)
	environment.startHub(test, "0.3.0")
	// Not a cleanup: the host can't be asked any more by then.
	defer func() {
		if test.Failed() {
			test.Logf("the agent's log:\n%s\nthe hub's log:\n%s", host.Run(test, containertest.Command{
				Arguments: []string{"sh", "-c", "docker ps --all --quiet | xargs -r -n 1 docker logs"},
			}).Output, environment.hub.logs.String())
		}
	}()
	if status, body := patchSettings(test, environment.hub.address, fmt.Sprintf(`{"agentImageRepository": "%s"}`, repository)); status != http.StatusOK {
		test.Fatalf("PATCH /api/v1/settings = %d %s, want 200", status, body)
	}
	registration := fmt.Sprintf(`{"address": "%s", "port": %d, "displayName": "Docker host", "platform": "docker"}`, host.Address, installedAgentPort)
	credentials := withBundle(test, requestCredentials(test, fmt.Sprintf("https://%s/api/v1/machines", environment.hub.address), registration, http.StatusCreated))
	host.MustRun(test, "mkdir", "-p", "/srv/elohim", "/srv/moved", "/mnt/early", "/mnt/late", "/var/run/dbus")
	host.WriteFile(test, "/srv/elohim/compose.yaml", credentials.Bundle)

	if result := composeUp(test, host, "/srv/elohim"); result.ExitCode == 0 || !strings.Contains(result.Output, busSocketPath) {
		test.Errorf("without the D-Bus socket, docker compose up ended with exit code %d:\n%s\nwant it to fail and name the socket", result.ExitCode, result.Output)
	}
	if result := host.Run(test, containertest.Command{Arguments: []string{"test", "-e", busSocketPath}}); result.ExitCode == 0 {
		test.Errorf("there is now something at %s", busSocketPath)
	}
	// Docker mounts whatever is there, and the agent doesn't use it yet, so an
	// empty file does.
	host.WriteFile(test, busSocketPath, "")
	// A file system besides the host's root. Nothing is written to it that
	// could fill this machine's memory.
	host.MustRun(test, "mount", "-t", "tmpfs", "early", "/mnt/early")
	if result := composeUp(test, host, "/srv/elohim"); result.ExitCode != 0 {
		test.Fatalf("docker compose up ended with exit code %d:\n%s", result.ExitCode, result.Output)
	}
	environment.waitUntilUp(test, "v0.3.0")

	osFields := strings.Fields(host.MustRun(test, "sh", "-c", `. /etc/os-release && echo "$ID $VERSION_ID"`))
	if len(osFields) != 2 {
		test.Fatalf("the host's os-release has the fields %q, want an ID and a version", osFields)
	}
	_, machineList := get(test, fmt.Sprintf("https://%s/api/v1/machines", environment.hub.address))
	for _, want := range []string{
		fmt.Sprintf(`"osId":"%s"`, osFields[0]), fmt.Sprintf(`"osVersion":"%s"`, osFields[1]), fmt.Sprintf(`"hostname":"%s"`, dockerHostName),
	} {
		if !strings.Contains(machineList, want) {
			test.Errorf("the hub lists %s, want the host's %s", machineList, want)
		}
	}

	container := inspectAgent(test, host)
	if container.HostConfig.NetworkMode != "host" || container.HostConfig.ProcessMode != "host" || container.HostConfig.RestartPolicy.Name != "unless-stopped" ||
		container.HostConfig.IsPrivileged || len(container.HostConfig.AddedCapabilities) > 0 {
		test.Errorf("the container has %+v, want the host's network and processes, restart unless stopped, and no privileges", container.HostConfig)
	}
	// AC-4 of m1/agent-update: the image tells the agent how it's packaged, so
	// compose files from before that need no change.
	if !slices.Contains(container.Config.Environment, "ELOHIM_AGENT_PACKAGING=container") || strings.Contains(credentials.Bundle, "ELOHIM_AGENT_PACKAGING") {
		test.Errorf("the container has the environment names %q, want the packaging from the image", environmentNames(container.Config.Environment))
	}
	wantMounts := []agentMount{
		{Type: "bind", Source: "/", Destination: "/host", Propagation: "rslave"},
		{Type: "volume", Name: "elohim-agent-state", Source: "/var/lib/docker/volumes/elohim-agent-state/_data", Destination: agentStateFolder, IsWritable: true},
		{Type: "bind", Source: busSocketPath, Destination: busSocketPath, IsWritable: true, Propagation: "rprivate"},
		{Type: "bind", Source: "/var/run/docker.sock", Destination: "/var/run/docker.sock", IsWritable: true, Propagation: "rprivate"},
	}
	slices.SortFunc(wantMounts, func(left, right agentMount) int { return strings.Compare(left.Destination, right.Destination) })
	if !slices.Equal(container.Mounts, wantMounts) {
		test.Errorf("the container has the mounts\n%+v\nwant\n%+v", container.Mounts, wantMounts)
	}

	// The same from the inside: what the process has, through /proc.
	processFolder := fmt.Sprintf("/proc/%d", container.State.ProcessID)
	for _, namespace := range []string{"net", "pid"} {
		agentNamespace := host.MustRun(test, "readlink", fmt.Sprintf("%s/ns/%s", processFolder, namespace))
		if hostNamespace := host.MustRun(test, "readlink", fmt.Sprintf("/proc/1/ns/%s", namespace)); agentNamespace != hostNamespace {
			test.Errorf("the agent's %s namespace is %s, want the host's %s", namespace, agentNamespace, hostNamespace)
		}
	}
	if hash := host.MustRun(test, "sha256sum", fmt.Sprintf("%s/exe", processFolder)); !strings.HasPrefix(hash, hashOf(agentBinary)) {
		test.Errorf("the running agent's hash is %s, want the release's %s", hash, hashOf(agentBinary))
	}
	if mode := host.MustRun(test, "stat", "-c", "%a %u:%g", fmt.Sprintf("%s/root%s", processFolder, agentStateFolder)); mode != "700 0:0" {
		test.Errorf("the state folder has the mode and owner %s, want 700 0:0", mode)
	}
	for _, folder := range []string{"/etc", "/mnt/early"} {
		result := host.Run(test, containertest.Command{Arguments: []string{"touch", fmt.Sprintf("%s/root/host%s/written", processFolder, folder)}})
		if result.ExitCode == 0 || !strings.Contains(result.Output, "Read-only file system") {
			test.Errorf("writing to the host's %s through the agent's mount ended with exit code %d: %s", folder, result.ExitCode, result.Output)
		}
	}
	host.MustRun(test, "mount", "-t", "tmpfs", "late", "/mnt/late")
	host.MustRun(test, "touch", "/mnt/late/seen")
	if files := host.MustRun(test, "ls", fmt.Sprintf("%s/root/host/mnt/late", processFolder)); files != "seen" {
		test.Errorf("of a file system mounted later the agent sees %q, want its file", files)
	}

	waitUntilReconnected := func(after string, connectionsBefore int) {
		test.Helper()
		containertest.WaitUntil(test, agentConnectTimeout, fmt.Sprintf("the hub to connect to the agent after %s", after), func() (progress string, isConnected bool) {
			return environment.hub.logs.String(), environment.connectionCount() > connectionsBefore
		})
	}
	connectionsBefore := environment.connectionCount()
	host.MustRun(test, "kill", "-KILL", fmt.Sprint(container.State.ProcessID))
	waitUntilReconnected("it was killed", connectionsBefore)

	connectionsBefore = environment.connectionCount()
	host.MustRun(test, "docker", "compose", "--project-directory", "/srv/elohim", "down")
	host.MustRun(test, "mv", "/srv/elohim/compose.yaml", "/srv/moved/compose.yaml")
	if result := composeUp(test, host, "/srv/moved"); result.ExitCode != 0 {
		test.Fatalf("docker compose up in another folder ended with exit code %d:\n%s", result.ExitCode, result.Output)
	}
	waitUntilReconnected("its compose file was moved", connectionsBefore)

	documentation, readError := os.ReadFile("../../docs/removing-the-agent.md")
	if readError != nil {
		test.Fatal(readError)
	}
	if want := fmt.Sprintf("\n```sh\n%s\n%s\n```\n", composeRemovalCommand, imageRemovalCommand); !strings.Contains(string(documentation), want) {
		test.Errorf("docs/removing-the-agent.md doesn't give the commands %s and %s", composeRemovalCommand, imageRemovalCommand)
	}
	if holdings := strings.Fields(dockerHoldings(test, host)); len(holdings) != 3 {
		test.Fatalf("with the agent running, the host's Docker holds %q, want a container, a volume and an image", holdings)
	}
	host.MustRun(test, "mv", "/srv/moved", "/srv/renamed")
	if result := runInFolder(test, host, "/srv/renamed", composeRemovalCommand); result.ExitCode != 0 {
		test.Errorf("%s ended with exit code %d:\n%s", composeRemovalCommand, result.ExitCode, result.Output)
	}
	if holdings := dockerHoldings(test, host); holdings != "" {
		test.Errorf("after %s, the host's Docker still holds\n%s", composeRemovalCommand, holdings)
	}
	// An agent that was never updated has nothing left for it, which is no
	// error.
	if result := runInFolder(test, host, "/srv/renamed", imageRemovalCommand); result.ExitCode != 0 {
		test.Errorf("%s ended with exit code %d:\n%s", imageRemovalCommand, result.ExitCode, result.Output)
	}
}
