package agent

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"elohim/internal/agent/dockerapi"
	"elohim/internal/shared/agentprotocol"
)

// Tests for spec m1/agent-update, AC-9: the helper container's command,
// against the stand-in for Docker. AC numbers refer to that spec.

const (
	agentContainerName = "elohim-agent-elohim-agent-1"
	agentContainerID   = "agent1"
	oldImageID         = "sha256:0000"
	newImageID         = "sha256:1111"
	// hostSocketPath is where the machine of these tests has Docker's socket,
	// which isn't where the agent's container has it.
	hostSocketPath = "/run/engine/docker.sock"
)

var (
	oldImageName = fmt.Sprintf("%s@sha256:%s", testAgentImageRepository, strings.Repeat("c", 64))
	newDigest    = fmt.Sprintf("sha256:%s", strings.Repeat("d", 64))
	newImageName = fmt.Sprintf("%s@%s", testAgentImageRepository, newDigest)
)

// decodeObject returns a JSON object, as a fixture that is easier to read
// than the Go value.
func decodeObject(test *testing.T, object string) map[string]any {
	test.Helper()
	decoded, decodeError := decodeExactly(strings.NewReader(object))
	if decodeError != nil {
		test.Fatal(decodeError)
	}
	return decoded
}

// startAgentMachine returns the Docker daemon of a machine on which the agent
// runs in a container that Compose made, with this process as the agent,
// beside someone else's container. The new image is in the registry.
func startAgentMachine(test *testing.T) *standInDocker {
	test.Helper()
	docker := startStandInDocker(test)
	docker.addImage(&standInImage{id: oldImageID, digests: []string{oldImageName}, config: decodeObject(test, `{
		"Env": ["PATH=/bin", "ELOHIM_AGENT_STATE_DIR=/var/lib/elohim-agent", "ELOHIM_AGENT_PACKAGING=container"],
		"Cmd": ["run"], "Entrypoint": ["/elohim-agent"], "WorkingDir": "/old", "User": "0",
		"Labels": {"elohim.component": "agent", "version": "old"}
	}`)})
	docker.pullable[newImageName] = &standInImage{id: newImageID, digests: []string{newImageName}, config: decodeObject(test, `{
		"Env": ["PATH=/bin"], "Cmd": ["run"], "Entrypoint": ["/elohim-agent"], "Labels": {"elohim.component": "agent", "version": "new"}
	}`)}
	docker.addContainer(&standInContainer{
		id: "database1", name: "database", imageID: "sha256:9999", status: dockerapi.StatusRunning, processID: 1,
		config: map[string]any{}, hostConfig: map[string]any{"NetworkMode": "bridge"},
	})
	docker.addContainer(&standInContainer{
		id: agentContainerID, name: agentContainerName, imageID: oldImageID, status: dockerapi.StatusRunning, processID: os.Getpid(),
		config: decodeObject(test, fmt.Sprintf(`{
			"Hostname": "docker-host", "Domainname": "", "Image": "%s", "Cmd": ["run"], "Entrypoint": ["/elohim-agent"],
			"WorkingDir": "/old", "User": "0", "Tty": false, "FutureSetting": {"Depth": [1, 2]},
			"Env": ["ELOHIM_AGENT_TOKEN=%s", "ELOHIM_AGENT_STATE_DIR=/var/lib/elohim-agent", "ELOHIM_AGENT_PACKAGING=container", "PATH=/mine"],
			"Labels": {
				"elohim.component": "agent", "version": "old", "mine": "stays", "com.docker.compose.project": "elohim-agent",
				"com.docker.compose.config-hash": "abc", "com.docker.compose.image": "%s"
			}
		}`, oldImageName, strings.Repeat("1", 64), oldImageID)),
		hostConfig: decodeObject(test, `{
			"NetworkMode": "host", "PidMode": "host", "RestartPolicy": {"Name": "unless-stopped", "MaximumRetryCount": 0},
			"Mounts": [{"Type": "volume", "Source": "elohim-agent-state", "Target": "/var/lib/elohim-agent"}],
			"CapAdd": null, "FutureLimit": 12345678901234567
		}`),
		mounts: []dockerapi.Mount{{Source: "/", Destination: "/host"}, {Source: hostSocketPath, Destination: DockerSocketPath}},
	})
	return docker
}

// startReplacing has the machine as it is when the helper starts: the new
// image is there, and so is the helper.
func startReplacing(test *testing.T) *standInDocker {
	test.Helper()
	docker := startAgentMachine(test)
	docker.addImage(docker.pullable[newImageName])
	docker.addContainer(&standInContainer{
		id: "helper1", name: helperContainerName, imageID: oldImageID, status: dockerapi.StatusRunning, processID: 2,
		config: map[string]any{"Labels": map[string]any{helperUpdateLabel: "update1"}},
	})
	return docker
}

// replaceContainer runs the helper's command and returns its exit code.
func replaceContainer(test *testing.T, docker *standInDocker) int {
	test.Helper()
	logOutput := &synchronizedBuffer{}
	exitCode := ReplaceContainer(test.Context(), docker.socketPath, []string{agentContainerID, newImageName}, slog.New(slog.NewJSONHandler(logOutput, nil)))
	test.Logf("the helper's log:\n%s", logOutput.String())
	return exitCode
}

const (
	replacedMachine  = "database sha256:9999 running; elohim-agent-update sha256:0000 running; elohim-agent-elohim-agent-1 sha256:1111 running"
	unchangedMachine = "database sha256:9999 running; elohim-agent-elohim-agent-1 sha256:0000 running; elohim-agent-update sha256:0000 running"
	machineWithout   = "database sha256:9999 running"
)

// AC-9 (settled: order, one label changes, what goes into the new container):
// the helper renames the old container, creates the new one under its name,
// stops the old one, starts the new one and removes the old one. The new one
// has all that the old one had, settings that this build doesn't know
// included, except what its image gave it and the host name. Of the labels
// only the one that names the image changes.
func TestReplaceContainerKeepsAllButTheImage(test *testing.T) {
	docker := startReplacing(test)
	oldHostConfig := docker.find(agentContainerID).hostConfig
	if exitCode := replaceContainer(test, docker); exitCode != 0 {
		test.Fatalf("the helper ended with exit code %d, want 0", exitCode)
	}
	if got := docker.summary(); got != replacedMachine {
		test.Errorf("the machine has\n%s\nwant\n%s", got, replacedMachine)
	}
	wantRequests := []string{
		"POST /containers/agent1/rename", "POST /containers/create", "POST /containers/agent1/stop", "POST /containers/created1/start",
		"DELETE /containers/agent1",
	}
	if got := docker.madeRequests(); !slices.Equal(got, wantRequests) {
		test.Errorf("the helper made the requests %q, want %q", got, wantRequests)
	}
	created := docker.find(agentContainerName)
	wantConfig := decodeObject(test, fmt.Sprintf(`{
		"Domainname": "", "Image": "%s", "Tty": false, "FutureSetting": {"Depth": [1, 2]},
		"Env": ["ELOHIM_AGENT_TOKEN=%s", "PATH=/mine"],
		"Labels": {
			"elohim.component": "agent", "version": "new", "mine": "stays", "com.docker.compose.project": "elohim-agent",
			"com.docker.compose.config-hash": "abc", "com.docker.compose.image": "%s"
		}
	}`, newImageName, strings.Repeat("1", 64), newImageID))
	if !reflect.DeepEqual(created.config, wantConfig) {
		test.Errorf("the new container has the settings\n%v\nwant\n%v", created.config, wantConfig)
	}
	if !reflect.DeepEqual(created.hostConfig, oldHostConfig) {
		test.Errorf("the new container has the host settings\n%v\nwant\n%v", created.hostConfig, oldHostConfig)
	}
}

// AC-9: what the old container had in place of its image's command stays, and
// a container that Compose didn't make gets no label of Compose's.
func TestReplaceContainerKeepsTheContainersOwnCommand(test *testing.T) {
	docker := startReplacing(test)
	agentContainer := docker.find(agentContainerID)
	agentContainer.config["Cmd"] = []any{"run", "--listen", ":7480"}
	agentContainer.config["Labels"] = map[string]any{"mine": "stays"}
	if exitCode := replaceContainer(test, docker); exitCode != 0 {
		test.Fatalf("the helper ended with exit code %d, want 0", exitCode)
	}
	created := docker.find(agentContainerName)
	if want := []any{"run", "--listen", ":7480"}; !reflect.DeepEqual(created.config["Cmd"], want) {
		test.Errorf("the new container has the command %v, want %v", created.config["Cmd"], want)
	}
	if want := map[string]any{"mine": "stays", "elohim.component": "agent", "version": "new"}; !reflect.DeepEqual(created.config["Labels"], want) {
		test.Errorf("the new container has the labels %v, want %v", created.config["Labels"], want)
	}
}

// AC-9: whatever step fails, the old container runs again under its name, the
// new one is gone, and the exit code says what failed. Until the new one is
// created the old one isn't stopped.
func TestReplaceContainerGoesBack(test *testing.T) {
	const helperFailed = int(agentprotocol.UpdateFailure_UPDATE_FAILURE_HELPER_FAILED)
	for name, testCase := range map[string]struct {
		// refused is the request that Docker refuses, once.
		refused     string
		want        int
		wantStopped bool
	}{
		"the old container can't be read":    {refused: "GET /containers/agent1/json", want: helperFailed},
		"the old image can't be read":        {refused: fmt.Sprintf("GET /images/%s/json", oldImageID), want: helperFailed},
		"the new image can't be read":        {refused: fmt.Sprintf("GET /images/%s/json", newImageName), want: helperFailed},
		"the old container can't be renamed": {refused: "POST /containers/agent1/rename", want: helperFailed},
		"the new container can't be created": {
			refused: "POST /containers/create", want: int(agentprotocol.UpdateFailure_UPDATE_FAILURE_CONTAINER_CREATE_FAILED),
		},
		"the old container can't be stopped": {refused: "POST /containers/agent1/stop", want: helperFailed, wantStopped: true},
		"the new container can't be started": {
			refused: "POST /containers/created1/start", want: int(agentprotocol.UpdateFailure_UPDATE_FAILURE_CONTAINER_START_FAILED), wantStopped: true,
		},
	} {
		test.Run(name, func(test *testing.T) {
			docker := startReplacing(test)
			hasRefused := false
			docker.interfere = func(writer http.ResponseWriter, request *http.Request, path string) bool {
				if hasRefused || fmt.Sprintf("%s %s", request.Method, path) != testCase.refused {
					return false
				}
				hasRefused = true
				docker.write(writer, refusal(http.StatusInternalServerError, "no space left on device"))
				return true
			}
			if exitCode := replaceContainer(test, docker); exitCode != testCase.want {
				test.Errorf("the helper ended with exit code %d, want %d", exitCode, testCase.want)
			}
			if got := docker.summary(); got != unchangedMachine {
				test.Errorf("the machine has\n%s\nwant\n%s", got, unchangedMachine)
			}
			if docker.find(agentContainerName).id != agentContainerID {
				test.Error("the agent's container isn't the one it was")
			}
			if wasStopped := slices.Contains(docker.madeRequests(), "POST /containers/agent1/stop"); wasStopped != testCase.wantStopped {
				test.Errorf("the old container was stopped: %t, want %t", wasStopped, testCase.wantStopped)
			}
		})
	}
}

// AC-9: a Docker that the helper can't use, and wrong arguments, are failures
// without a change.
func TestReplaceContainerWithoutDocker(test *testing.T) {
	const want = int(agentprotocol.UpdateFailure_UPDATE_FAILURE_HELPER_FAILED)
	if exitCode := ReplaceContainer(test.Context(), fmt.Sprintf("%s/none.sock", test.TempDir()), []string{agentContainerID, newImageName}, discardLogger()); exitCode != want {
		test.Errorf("without Docker the helper ended with exit code %d, want %d", exitCode, want)
	}
	docker := startReplacing(test)
	for _, arguments := range [][]string{nil, {agentContainerID}, {agentContainerID, newImageName, "more"}} {
		if exitCode := ReplaceContainer(test.Context(), docker.socketPath, arguments, discardLogger()); exitCode != want {
			test.Errorf("with the arguments %q the helper ended with exit code %d, want %d", arguments, exitCode, want)
		}
	}
	if got := docker.summary(); got != unchangedMachine {
		test.Errorf("the machine has\n%s\nwant\n%s", got, unchangedMachine)
	}
}

// AC-9 (settled: "docker compose down" during an update): whichever request of
// the helper the agent's containers vanish before, the helper leaves no
// container of the agent behind, not even itself.
func TestReplaceContainerWhenTheAgentIsRemovedMeanwhile(test *testing.T) {
	requestCount := 0
	docker := startReplacing(test)
	docker.interfere = func(http.ResponseWriter, *http.Request, string) bool {
		requestCount++
		return false
	}
	if exitCode := replaceContainer(test, docker); exitCode != 0 {
		test.Fatalf("the helper ended with exit code %d, want 0", exitCode)
	}
	if requestCount < 12 {
		test.Fatalf("the helper made %d requests, want it to look for the old container before each step", requestCount)
	}
	for name, vanishing := range map[string][]string{
		"the old container":   {agentContainerID},
		"both its containers": {agentContainerID, "created1"},
	} {
		for vanishAt := 1; vanishAt <= requestCount; vanishAt++ {
			test.Run(fmt.Sprintf("%s, before request %d", name, vanishAt), func(test *testing.T) {
				requestsSeen := 0
				docker := startReplacing(test)
				docker.interfere = func(http.ResponseWriter, *http.Request, string) bool {
					requestsSeen++
					if requestsSeen == vanishAt {
						docker.vanish(vanishing...)
					}
					return false
				}
				if exitCode := replaceContainer(test, docker); exitCode == 0 {
					test.Error("the helper ended with exit code 0, want a failure")
				}
				if got := docker.summary(); got != machineWithout {
					test.Errorf("the machine has\n%s\nwant\n%s", got, machineWithout)
				}
			})
		}
	}
}

// AC-9: the helper doesn't stop when it's told to, which would leave the
// machine without an agent.
func TestReplaceContainerFinishesWhenStopped(test *testing.T) {
	docker := startReplacing(test)
	stoppedContext, stop := context.WithCancel(test.Context())
	stop()
	if exitCode := ReplaceContainer(stoppedContext, docker.socketPath, []string{agentContainerID, newImageName}, discardLogger()); exitCode != 0 {
		test.Errorf("the helper ended with exit code %d, want 0", exitCode)
	}
	if got := docker.summary(); got != replacedMachine {
		test.Errorf("the machine has\n%s\nwant\n%s", got, replacedMachine)
	}
}
