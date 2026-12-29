package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"elohim/internal/agent/dockerapi"
	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/release"
)

// Tests for spec m1/agent-update, AC-8 and what AC-9 has the agent do, against
// the stand-in for Docker. AC numbers refer to that spec. The helper's own work
// is in containerhelper_test.go.

// containerTestUpdate is the update that these tests install.
func containerTestUpdate() Update {
	return Update{
		ID: "update1", Version: "0.4.0", AgentImageRepository: testAgentImageRepository,
		Artifact: release.Artifact{Component: release.ComponentAgent, Kind: release.KindImage, Digest: newDigest, AgentProtocolMajor: 1},
	}
}

// failureOf returns the code of an installer's error.
func failureOf(test *testing.T, installError error) agentprotocol.UpdateFailure {
	test.Helper()
	updateError, hasCode := errors.AsType[*UpdateError](installError)
	if !hasCode {
		test.Fatalf("the installer returned %v, want an error with a code", installError)
	}
	return updateError.Failure
}

// endHelperWith has the helper end with exitCode as soon as it's started,
// without having done anything.
func endHelperWith(docker *standInDocker, exitCode int) {
	docker.onStart = func(container *standInContainer) {
		if container.name == helperContainerName {
			docker.end(container, exitCode)
		}
	}
}

const (
	// untouchedMachine has the agent as it was, and no helper.
	untouchedMachine = "database sha256:9999 running; elohim-agent-elohim-agent-1 sha256:0000 running"
	// helperExitStartFailed is the exit code of a helper that went back
	// because the new container didn't start.
	helperExitStartFailed = int(agentprotocol.UpdateFailure_UPDATE_FAILURE_CONTAINER_START_FAILED)
)

// AC-8 (settled: the helper, the pull): the agent finds its own container by
// its process ID, has Docker pull the image by the manifest's digest, without
// credentials, and starts the helper: on the agent's current image by ID, with
// Docker's socket from where the machine has it, the update's ID in its label
// and nothing else. Its failure is the update's, and the helper is gone then.
func TestContainerUpdateStartsTheHelper(test *testing.T) {
	docker := startAgentMachine(test)
	endHelperWith(docker, helperExitStartFailed)
	logOutput := &synchronizedBuffer{}
	docker.interfere = func(_ http.ResponseWriter, request *http.Request, path string) bool {
		if request.Method == http.MethodPost && strings.HasSuffix(path, "/start") {
			docker.find(helperContainerName).log = "exec /elohim-agent: no such file"
		}
		return false
	}
	installer := newContainerInstaller(docker.socketPath, slog.New(slog.NewJSONHandler(logOutput, nil)))

	installError := installer.install(test.Context(), containerTestUpdate())
	if got := failureOf(test, installError); got != agentprotocol.UpdateFailure_UPDATE_FAILURE_CONTAINER_START_FAILED {
		test.Errorf("the update failed with %v (%v), want the helper's reason", got, installError)
	}
	wantRequests := []string{
		"POST /images/create", "POST /containers/create", "POST /containers/created1/start", "POST /containers/created1/wait",
		"DELETE /containers/created1", fmt.Sprintf("DELETE /images/%s", oldImageID),
	}
	if got := docker.madeRequests(); !slices.Equal(got, wantRequests) {
		test.Errorf("the agent made the requests %q, want %q", got, wantRequests)
	}
	if docker.unexpectedCredentials {
		test.Error("the pull had credentials")
	}
	wantHelper := decodeObject(test, fmt.Sprintf(`{
		"Image": "%s", "Cmd": ["replace-container", "agent1", "%s"],
		"Labels": {"elohim.agent.update": "update1", "elohim.component": "agent", "version": "old"}
	}`, oldImageID, newImageName))
	wantHostConfig := decodeObject(test, fmt.Sprintf(`{
		"NetworkMode": "none", "RestartPolicy": {"Name": "no"}, "Mounts": [{"Type": "bind", "Source": "%s", "Target": "/var/run/docker.sock"}]
	}`, hostSocketPath))
	if want := []creation{{config: wantHelper, hostConfig: wantHostConfig}}; !reflect.DeepEqual(docker.creations, want) {
		test.Errorf("the agent created\n%v\nwant only the helper\n%v", docker.creations, want)
	}
	if got := docker.summary(); got != untouchedMachine {
		test.Errorf("the machine has\n%s\nwant\n%s", got, untouchedMachine)
	}
	if !docker.hasImage(oldImageID) {
		test.Error("the agent's own image was removed")
	}
	// What the helper wrote would otherwise go with it.
	if logged := logOutput.String(); !strings.Contains(logged, `"helperLog":"exec /elohim-agent: no such file"`) {
		test.Errorf("the agent's log doesn't have the helper's: %s", logged)
	}
}

// AC-8 (settled: the version is the daemon's, at most the highest one tested
// and at least 1.41): every request after the first says the version.
func TestContainerUpdateSpeaksTheDaemonsVersion(test *testing.T) {
	for daemonVersion, want := range map[string]string{"1.41": "/v1.41/", "1.57": "/v1.57/", "1.58": "/v1.57/", "1.100": "/v1.57/"} {
		docker := startAgentMachine(test)
		docker.apiVersion = daemonVersion
		requestCount := 0
		docker.interfere = func(_ http.ResponseWriter, request *http.Request, path string) bool {
			if path == "/version" {
				return false
			}
			requestCount++
			if !strings.HasPrefix(request.URL.Path, want) {
				test.Errorf("to a daemon of version %s the agent sent %s, want %s", daemonVersion, request.URL.Path, want)
			}
			return false
		}
		endHelperWith(docker, helperExitStartFailed)
		installError := newContainerInstaller(docker.socketPath, discardLogger()).install(test.Context(), containerTestUpdate())
		if got := failureOf(test, installError); got != agentprotocol.UpdateFailure_UPDATE_FAILURE_CONTAINER_START_FAILED || requestCount == 0 {
			test.Errorf("with a daemon of version %s the update ended with %v after %d requests, want it to reach the helper", daemonVersion, installError, requestCount)
		}
	}
}

// answerPull answers a pull with lines, as Docker does: with status 200.
func answerPull(lines ...string) func(docker *standInDocker, writer http.ResponseWriter, request *http.Request) {
	return func(docker *standInDocker, writer http.ResponseWriter, _ *http.Request) {
		for _, line := range lines {
			docker.writeText(writer, fmt.Sprintf("%s\r\n", line))
		}
	}
}

// AC-8 (settled: the refusals, the pull): whatever keeps the agent from being
// replaced ends the update with a code of its own, leaves the agent's
// container as it is and no helper behind.
func TestContainerUpdateFailsWithoutAChange(test *testing.T) {
	const pullPath = "/images/create"
	missingSocketCause := "no such file"
	if runtime.GOOS == "windows" {
		// Windows says that the connection was refused, in words of its own.
		missingSocketCause = "docker.sock.none"
	}
	for name, testCase := range map[string]struct {
		// prepare changes the machine.
		prepare func(docker *standInDocker)
		// path is where Docker answers as answer says, once.
		path   string
		answer func(docker *standInDocker, writer http.ResponseWriter, request *http.Request)
		want   agentprotocol.UpdateFailure
		// wantCause is part of what goes into the log.
		wantCause string
		// wantMachine is untouchedMachine if it's empty.
		wantMachine string
		// isSlow has the agent wait only briefly for the pull and the helper.
		isSlow bool
	}{
		"Docker isn't there": {
			prepare: func(docker *standInDocker) { docker.socketPath = fmt.Sprintf("%s.none", docker.socketPath) },
			want:    agentprotocol.UpdateFailure_UPDATE_FAILURE_DOCKER_UNREACHABLE, wantCause: missingSocketCause,
		},
		"Docker 20.03": {
			prepare: func(docker *standInDocker) { docker.apiVersion = "1.40" },
			want:    agentprotocol.UpdateFailure_UPDATE_FAILURE_DOCKER_UNSUPPORTED, wantCause: `"1.40"`,
		},
		"a version that isn't one": {
			prepare: func(docker *standInDocker) { docker.apiVersion = "2.60" },
			want:    agentprotocol.UpdateFailure_UPDATE_FAILURE_DOCKER_UNSUPPORTED, wantCause: `"2.60"`,
		},
		"no container with the agent's process": {
			prepare: func(docker *standInDocker) { docker.find(agentContainerID).processID = 7 },
			want:    agentprotocol.UpdateFailure_UPDATE_FAILURE_OWN_CONTAINER_NOT_FOUND, wantCause: "0 of the 2 running containers",
		},
		"two containers with the agent's process": {
			prepare: func(docker *standInDocker) {
				docker.find("database").processID = docker.find(agentContainerID).processID
			},
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_OWN_CONTAINER_NOT_FOUND, wantCause: "2 of the 2 running containers",
		},
		"not on the host's network": {
			prepare: func(docker *standInDocker) { docker.find(agentContainerID).hostConfig["NetworkMode"] = "bridge" },
			want:    agentprotocol.UpdateFailure_UPDATE_FAILURE_NOT_ON_HOST_NETWORK, wantCause: "host's network",
		},
		"a network mode that can't be read": {
			prepare: func(docker *standInDocker) { docker.find(agentContainerID).hostConfig["NetworkMode"] = 1 },
			want:    agentprotocol.UpdateFailure_UPDATE_FAILURE_NOT_ON_HOST_NETWORK, wantCause: "reading the container's NetworkMode",
		},
		"no socket among the mounts": {
			prepare: func(docker *standInDocker) {
				docker.find(agentContainerID).mounts = []dockerapi.Mount{{Source: "/", Destination: "/host"}}
			},
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_HELPER_FAILED, wantCause: "nothing mounted",
		},
		"a digest that isn't in the registry": {
			prepare: func(docker *standInDocker) { delete(docker.pullable, newImageName) },
			want:    agentprotocol.UpdateFailure_UPDATE_FAILURE_PULL_FAILED, wantCause: "not found",
		},
		"a pull that fails within a 200": {
			path: pullPath, answer: answerPull(
				`{"status":"Pulling from elohim-agent"}`,
				`{"errorDetail":{"message":"filesystem layer verification failed"},"error":"filesystem layer verification failed"}`),
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_PULL_FAILED, wantCause: "layer verification failed",
		},
		"a pull that fails within a 200, in the older form": {
			path: pullPath, answer: answerPull(`{"error":"unexpected EOF"}`, `{"status":"and it goes on"}`),
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_PULL_FAILED, wantCause: "unexpected EOF",
		},
		"a pull that isn't answered in JSON": {
			path: pullPath, answer: answerPull("<html>"),
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_PULL_FAILED, wantCause: "reading Docker's answer",
		},
		"a pull whose answer breaks off": {
			path: pullPath, answer: func(docker *standInDocker, writer http.ResponseWriter, request *http.Request) {
				answerPull(`{"status":"Pulling from elohim-agent"}`)(docker, writer, request)
				panic(http.ErrAbortHandler)
			},
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_PULL_FAILED,
		},
		"a pull that falls silent": {
			path: pullPath, answer: func(docker *standInDocker, writer http.ResponseWriter, request *http.Request) {
				answerPull(`{"status":"Pulling from elohim-agent"}`)(docker, writer, request)
				docker.flush(writer)
				<-request.Context().Done()
			},
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_PULL_FAILED, wantCause: "no progress", isSlow: true,
		},
		"a pull that is never answered": {
			path: pullPath, answer: func(_ *standInDocker, _ http.ResponseWriter, request *http.Request) { <-request.Context().Done() },
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_PULL_FAILED, wantCause: "no progress", isSlow: true,
		},
		"an image that isn't there after the pull": {
			path: pullPath, answer: answerPull(`{"status":"Status: Downloaded newer image"}`),
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_PULL_FAILED, wantCause: "no such image",
		},
		"an image with another digest": {
			prepare: func(docker *standInDocker) {
				docker.pullable[newImageName] = &standInImage{id: newImageID, digests: []string{oldImageName}}
				docker.images[newImageName] = docker.pullable[newImageName]
			},
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_HASH_MISMATCH, wantCause: "other digests",
		},
		"a helper that can't be created": {
			path: "/containers/create", answer: refuseWith("no space left on device"),
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_HELPER_FAILED, wantCause: "no space left",
		},
		"a helper that can't be started": {
			path: "/containers/created1/start", answer: refuseWith("OCI runtime create failed"),
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_HELPER_FAILED, wantCause: "OCI runtime",
		},
		"a helper whose new container can't be created": {
			prepare: func(docker *standInDocker) {
				endHelperWith(docker, int(agentprotocol.UpdateFailure_UPDATE_FAILURE_CONTAINER_CREATE_FAILED))
			},
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_CONTAINER_CREATE_FAILED,
		},
		"a helper that was killed": {
			prepare: func(docker *standInDocker) { endHelperWith(docker, 137) },
			want:    agentprotocol.UpdateFailure_UPDATE_FAILURE_HELPER_FAILED, wantCause: "137",
		},
		"a helper that never ends": {
			prepare: func(docker *standInDocker) { docker.onStart = nil },
			want:    agentprotocol.UpdateFailure_UPDATE_FAILURE_HELPER_FAILED, wantCause: "deadline exceeded", isSlow: true,
			wantMachine: fmt.Sprintf("%s; elohim-agent-update sha256:0000 running", untouchedMachine),
		},
		"a helper's name that is taken": {
			prepare: func(docker *standInDocker) {
				docker.addContainer(&standInContainer{id: "other1", name: helperContainerName, imageID: "sha256:9999", status: "exited", config: map[string]any{}})
			},
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_HELPER_FAILED, wantCause: "taken",
			wantMachine: fmt.Sprintf("%s; elohim-agent-update sha256:9999 exited", untouchedMachine),
		},
	} {
		test.Run(name, func(test *testing.T) {
			docker := startAgentMachine(test)
			// An update that should have failed before ends here.
			endHelperWith(docker, 0)
			if testCase.prepare != nil {
				testCase.prepare(docker)
			}
			docker.interfere = func(writer http.ResponseWriter, request *http.Request, path string) bool {
				if testCase.path == "" || path != testCase.path {
					return false
				}
				testCase.answer(docker, writer, request)
				return true
			}
			installer := newContainerInstaller(docker.socketPath, discardLogger())
			if testCase.isSlow {
				installer.pullSilenceLimit, installer.helperTimeLimit = 200*time.Millisecond, 200*time.Millisecond
			}

			installError := installer.install(test.Context(), containerTestUpdate())
			if got := failureOf(test, installError); got != testCase.want || !strings.Contains(installError.Error(), testCase.wantCause) {
				test.Errorf("the update failed with %v (%v), want %v and %q", got, installError, testCase.want, testCase.wantCause)
			}
			wantMachine := testCase.wantMachine
			if wantMachine == "" {
				wantMachine = untouchedMachine
			}
			if got := docker.summary(); got != wantMachine {
				test.Errorf("the machine has\n%s\nwant\n%s", got, wantMachine)
			}
		})
	}
}

// refuseWith has Docker refuse a request with a message.
func refuseWith(message string) func(docker *standInDocker, writer http.ResponseWriter, request *http.Request) {
	return func(docker *standInDocker, writer http.ResponseWriter, _ *http.Request) {
		docker.write(writer, refusal(http.StatusInternalServerError, message))
	}
}

// AC-8 (settled: 60 s of silence): the limit that the agent is built with is
// for silence, not for the pull: one that goes on reporting takes longer.
func TestContainerUpdatePullMayTakeLong(test *testing.T) {
	if limit := newContainerInstaller("", discardLogger()).pullSilenceLimit; limit != time.Minute {
		test.Errorf("a pull may be silent for %v, want a minute", limit)
	}
	docker := startAgentMachine(test)
	endHelperWith(docker, helperExitStartFailed)
	const silenceLimit = 2 * time.Second
	docker.interfere = func(writer http.ResponseWriter, request *http.Request, path string) bool {
		if path == "/images/create" {
			for range 7 {
				answerPull(`{"status":"Downloading"}`)(docker, writer, request)
				docker.flush(writer)
				time.Sleep(silenceLimit / 5)
			}
		}
		return false
	}
	installer := newContainerInstaller(docker.socketPath, discardLogger())
	installer.pullSilenceLimit = silenceLimit
	if got := failureOf(test, installer.install(test.Context(), containerTestUpdate())); got != agentprotocol.UpdateFailure_UPDATE_FAILURE_CONTAINER_START_FAILED {
		test.Errorf("the update failed with %v, want it to reach the helper", got)
	}
}

// AC-8 (settled: the 5 minutes end the pull, and so does stopping the agent):
// what ended the update is in its error, so that it's reported as such.
func TestContainerUpdateEndsWithItsContext(test *testing.T) {
	for want, endContext := range map[error]func(ctx context.Context) (context.Context, context.CancelFunc){
		context.DeadlineExceeded: func(ctx context.Context) (context.Context, context.CancelFunc) {
			return context.WithTimeout(ctx, 200*time.Millisecond)
		},
		context.Canceled: func(ctx context.Context) (context.Context, context.CancelFunc) {
			canceledContext, cancel := context.WithCancel(ctx)
			time.AfterFunc(200*time.Millisecond, cancel)
			return canceledContext, cancel
		},
	} {
		docker := startAgentMachine(test)
		docker.interfere = func(_ http.ResponseWriter, request *http.Request, path string) bool {
			if path == "/images/create" {
				<-request.Context().Done()
			}
			return path == "/images/create"
		}
		updateContext, cancelUpdate := endContext(test.Context())
		installError := newContainerInstaller(docker.socketPath, discardLogger()).install(updateContext, containerTestUpdate())
		cancelUpdate()
		if !errors.Is(installError, want) {
			test.Errorf("the update ended with %v, want %v", installError, want)
		}
		if got := docker.summary(); got != untouchedMachine {
			test.Errorf("the machine has\n%s\nwant\n%s", got, untouchedMachine)
		}
	}
}

// AC-9: the whole replacement, with the helper's command doing its work: the
// agent is stopped by its helper, reports no failure then, and the machine has
// the new one. A helper can be so fast that it stops the agent before the agent
// has Docker's answer to the helper's start. The agent leaves it alone then too:
// without the helper, the machine would have no agent.
func TestContainerUpdateReplacesTheAgent(test *testing.T) {
	for name, isStoppedDuringTheStart := range map[string]bool{"stopped after the helper's start": false, "stopped during the helper's start": true} {
		test.Run(name, func(test *testing.T) {
			docker := startAgentMachine(test)
			agentContext, stopAgent := context.WithCancel(test.Context())
			defer stopAgent()
			agentStopping, agentEnded := make(chan struct{}), make(chan struct{})
			docker.interfere = func(writer http.ResponseWriter, _ *http.Request, path string) bool {
				switch path {
				case "/containers/created1/start":
					if !isStoppedDuringTheStart {
						return false
					}
					answer := docker.startContainer(docker.find(helperContainerName))
					<-agentStopping
					docker.write(writer, answer)
					return true
				case fmt.Sprintf("/containers/%s/stop", agentContainerID):
					stopAgent()
					close(agentStopping)
					// Docker answers once the agent's process has ended, so the
					// helper can't be done before that.
					<-agentEnded
				}
				return false
			}
			helperEnded := make(chan struct{})
			docker.onStart = func(container *standInContainer) {
				if container.name != helperContainerName {
					return
				}
				defer close(helperEnded)
				command, _ := container.config["Cmd"].([]any)
				docker.end(container, ReplaceContainer(test.Context(), docker.socketPath, []string{fmt.Sprint(command[1]), fmt.Sprint(command[2])}, discardLogger()))
			}
			installError := newContainerInstaller(docker.socketPath, discardLogger()).install(agentContext, containerTestUpdate())
			close(agentEnded)
			if installError != nil {
				test.Errorf("the replaced agent's update ended with %v, want no error", installError)
			}
			<-helperEnded
			want := "database sha256:9999 running; elohim-agent-update sha256:0000 exited; elohim-agent-elohim-agent-1 sha256:1111 running"
			if got := docker.summary(); got != want {
				test.Errorf("the machine has\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// AC-9: the update's time limit also ends the start of a helper that Docker
// doesn't answer, whether or not the agent is being stopped. The helper is then
// removed, though it runs: the agent mustn't be replaced after its update failed.
func TestContainerUpdateRemovesAHelperWhoseStartTakesTooLong(test *testing.T) {
	for name, isStopped := range map[string]bool{"the agent goes on": false, "the agent is being stopped": true} {
		test.Run(name, func(test *testing.T) {
			docker := startAgentMachine(test)
			// Longer than all that comes before the start takes.
			const timeLimit = 2 * time.Second
			startedAt := time.Now()
			timeoutContext, cancelTimeout := context.WithTimeout(test.Context(), timeLimit)
			defer cancelTimeout()
			updateContext, stopAgent := context.WithCancel(timeoutContext)
			defer stopAgent()
			docker.interfere = func(_ http.ResponseWriter, request *http.Request, path string) bool {
				if path != "/containers/created1/start" {
					return false
				}
				docker.startContainer(docker.find(helperContainerName))
				if isStopped {
					stopAgent()
				}
				<-request.Context().Done()
				if elapsed := time.Since(startedAt); elapsed < timeLimit {
					test.Errorf("the agent gave the start up after %v, before the limit of %v", elapsed, timeLimit)
				}
				return true
			}
			installError := newContainerInstaller(docker.socketPath, discardLogger()).install(updateContext, containerTestUpdate())
			// Docker's client has a limit of its own, a minute for each request.
			if elapsed := time.Since(startedAt); !errors.Is(installError, context.DeadlineExceeded) || elapsed > time.Minute {
				test.Errorf("the update ended with %v after %v, want its time limit", installError, elapsed)
			}
			wantRequests := []string{
				"POST /images/create", "POST /containers/create", "POST /containers/created1/start", "DELETE /containers/created1",
			}
			if got := docker.madeRequests(); !slices.Equal(got, wantRequests) {
				test.Errorf("the agent made the requests %q, want %q", got, wantRequests)
			}
			if got := docker.summary(); got != untouchedMachine {
				test.Errorf("the machine has\n%s\nwant\n%s", got, untouchedMachine)
			}
		})
	}
}

// AC-9: an agent that is stopped before it asks for the helper's start asks
// for none. A stop between two requests can't be timed from Docker's side, so
// this calls the step itself.
func TestNoHelperIsStartedOnceTheAgentStops(test *testing.T) {
	docker := startAgentMachine(test)
	client, connectError := dockerapi.Connect(test.Context(), docker.socketPath)
	if connectError != nil {
		test.Fatal(connectError)
	}
	defer client.Close()
	stoppedContext, stopAgent := context.WithCancel(test.Context())
	stopAgent()
	if startError := startUnlessEnded(stoppedContext, client, "created1"); !errors.Is(startError, context.Canceled) {
		test.Errorf("the start ended with %v, want %v", startError, context.Canceled)
	}
	if requests := docker.madeRequests(); len(requests) != 0 {
		test.Errorf("the agent made the requests %q, want none", requests)
	}
}

// AC-9: once the helper runs, the update's 5 minutes don't end it: the
// helper's result still counts.
func TestContainerUpdateWaitsForAHelperThatRuns(test *testing.T) {
	docker := startAgentMachine(test)
	updateContext, cancelUpdate := context.WithTimeout(test.Context(), 2*time.Second)
	defer cancelUpdate()
	docker.onStart = func(container *standInContainer) {
		<-updateContext.Done()
		time.Sleep(100 * time.Millisecond)
		docker.end(container, helperExitStartFailed)
	}
	installError := newContainerInstaller(docker.socketPath, discardLogger()).install(updateContext, containerTestUpdate())
	if got := failureOf(test, installError); got != agentprotocol.UpdateFailure_UPDATE_FAILURE_CONTAINER_START_FAILED || errors.Is(installError, context.DeadlineExceeded) {
		test.Errorf("the update ended with %v, want the helper's result", installError)
	}
}

// AC-9 (settled: what a helper that died left behind): the next update removes
// the dead helper and the container beside the agent's, with its image, and
// gives the agent's container its name back. What still runs or isn't the
// agent's stays, and the update fails.
func TestContainerUpdateRemovesLeftovers(test *testing.T) {
	const replacedName = "elohim-agent-elohim-agent-1-replaced"
	agentLabels := map[string]any{"Labels": map[string]any{"elohim.component": "agent"}}
	deadHelper := &standInContainer{
		id: "helper1", name: helperContainerName, imageID: oldImageID, status: "exited", exitCode: 137,
		config: map[string]any{"Labels": map[string]any{helperUpdateLabel: "update0"}},
	}
	for name, testCase := range map[string]struct {
		prepare     func(docker *standInDocker)
		wantMachine string
		wantCause   string
		// wantImage says that the image "sha256:2222" stays.
		wantImage bool
	}{
		"a helper": {
			prepare: func(docker *standInDocker) { docker.addContainer(deadHelper) }, wantMachine: untouchedMachine, wantImage: true,
		},
		"a helper that died before it stopped the old container": {
			prepare: func(docker *standInDocker) {
				docker.addContainer(deadHelper)
				docker.find(agentContainerID).name = replacedName
				docker.addContainer(&standInContainer{id: "new1", name: agentContainerName, imageID: "sha256:2222", status: "created", config: agentLabels})
			},
			wantMachine: untouchedMachine,
		},
		"a helper that died after it renamed the old container": {
			prepare:     func(docker *standInDocker) { docker.find(agentContainerID).name = replacedName },
			wantMachine: untouchedMachine, wantImage: true,
		},
		"a helper that died after it started the new container": {
			prepare: func(docker *standInDocker) {
				docker.addContainer(&standInContainer{id: "old1", name: replacedName, imageID: "sha256:2222", status: "exited", config: agentLabels})
			},
			wantMachine: untouchedMachine,
		},
		"a helper that runs": {
			prepare: func(docker *standInDocker) {
				runningHelper := *deadHelper
				runningHelper.status = dockerapi.StatusRunning
				docker.addContainer(&runningHelper)
			},
			wantMachine: fmt.Sprintf("%s; elohim-agent-update sha256:0000 running", untouchedMachine), wantCause: "is running", wantImage: true,
		},
		"someone else's container": {
			prepare: func(docker *standInDocker) {
				docker.addContainer(&standInContainer{id: "other1", name: replacedName, imageID: "sha256:2222", status: "exited", config: map[string]any{}})
			},
			wantMachine: fmt.Sprintf("%s; %s sha256:2222 exited", untouchedMachine, replacedName), wantCause: "isn't an agent's", wantImage: true,
		},
	} {
		test.Run(name, func(test *testing.T) {
			docker := startAgentMachine(test)
			docker.addImage(&standInImage{id: "sha256:2222"})
			testCase.prepare(docker)
			endHelperWith(docker, helperExitStartFailed)
			installError := newContainerInstaller(docker.socketPath, discardLogger()).install(test.Context(), containerTestUpdate())
			want := agentprotocol.UpdateFailure_UPDATE_FAILURE_CONTAINER_START_FAILED
			if testCase.wantCause != "" {
				want = agentprotocol.UpdateFailure_UPDATE_FAILURE_HELPER_FAILED
			}
			if got := failureOf(test, installError); got != want || !strings.Contains(installError.Error(), testCase.wantCause) {
				test.Errorf("the update failed with %v (%v), want %v and %q", got, installError, want, testCase.wantCause)
			}
			if got := docker.summary(); got != testCase.wantMachine {
				test.Errorf("the machine has\n%s\nwant\n%s", got, testCase.wantMachine)
			}
			if got := docker.hasImage("sha256:2222"); got != testCase.wantImage {
				test.Errorf("the leftover's image is there: %t, want %t", got, testCase.wantImage)
			}
		})
	}
}

// startContainerAgent starts the run command as an enrolled agent in a
// container, and returns a client of its hub.
func startContainerAgent(test *testing.T, socketPath string, logOutput *synchronizedBuffer) agentprotocol.AgentClient {
	test.Helper()
	hub := newTestHub(test)
	stateDirectory := test.TempDir()
	if saveError := SaveState(stateDirectory, enrolledState(test, hub.pin)); saveError != nil {
		test.Fatal(saveError)
	}
	address := startRunWith(test, RunConfig{
		StateDirectory: stateDirectory, ListenAddress: "127.0.0.1:0", HostRoot: test.TempDir(), Packaging: PackagingContainer, DockerSocketPath: socketPath,
	}, logOutput)
	return dialAgent(test, address, hubTLSConfig(test, hub.presented(), nil))
}

// AC-9 (settled: the next agent to start): an agent that finds a helper says
// from its first heartbeat on that the helper's update runs, so the hub never
// reads "no update". Once the helper has ended, the old agent reports why the
// update failed and the new one reports none. Either removes the helper and
// its image, if nothing uses that.
func TestRunTakesTheResultOfAHelper(test *testing.T) {
	for name, testCase := range map[string]struct {
		ownImageID string
		exitCode   int
		want       *agentprotocol.UpdateStatus
	}{
		"the old agent": {
			ownImageID: oldImageID, exitCode: helperExitStartFailed,
			want: failedUpdate("update7", agentprotocol.UpdateFailure_UPDATE_FAILURE_CONTAINER_START_FAILED),
		},
		"the old agent, after a helper that was killed": {
			ownImageID: oldImageID, exitCode: 137, want: failedUpdate("update7", agentprotocol.UpdateFailure_UPDATE_FAILURE_HELPER_FAILED),
		},
		"the new agent": {ownImageID: newImageID, exitCode: 0, want: noUpdate()},
		"the new agent, whose helper was killed at last": {ownImageID: newImageID, exitCode: 137, want: noUpdate()},
	} {
		test.Run(name, func(test *testing.T) {
			docker := startAgentMachine(test)
			docker.addImage(&standInImage{id: newImageID})
			docker.find(agentContainerID).imageID = testCase.ownImageID
			docker.addContainer(&standInContainer{
				id: "helper1", name: helperContainerName, imageID: oldImageID, status: dockerapi.StatusRunning, processID: 2,
				config: map[string]any{"Labels": map[string]any{helperUpdateLabel: "update7"}},
			})
			docker.interfere = func(_ http.ResponseWriter, _ *http.Request, path string) bool {
				if strings.Contains(path, helperContainerName) {
					// The agent mustn't serve the hub before it has this answer.
					time.Sleep(200 * time.Millisecond)
				}
				return false
			}
			client := startContainerAgent(test, docker.socketPath, &synchronizedBuffer{})
			if got := reportedStatus(test, client); !proto.Equal(got, runningUpdate("update7")) {
				test.Errorf("while the helper runs the agent reports %v, want its update running", got)
			}
			docker.end(docker.find(helperContainerName), testCase.exitCode)
			waitUntil(test, "the helper's result", func() bool { return proto.Equal(reportedStatus(test, client), testCase.want) })
			if docker.find(helperContainerName) != nil {
				test.Error("the helper is still there")
			}
			if hasOldImage := docker.hasImage(oldImageID); hasOldImage != (testCase.ownImageID == oldImageID) {
				test.Errorf("the image of the helper is there: %t; want it only while the agent uses it", hasOldImage)
			}
		})
	}
}

// AC-9: a helper that was created but never started did nothing, though
// Docker gives its exit code as 0.
func TestRunReportsAHelperThatNeverStarted(test *testing.T) {
	docker := startAgentMachine(test)
	docker.addContainer(&standInContainer{
		id: "helper1", name: helperContainerName, imageID: oldImageID, status: dockerapi.StatusCreated,
		config: map[string]any{"Labels": map[string]any{helperUpdateLabel: "update7"}},
	})
	client := startContainerAgent(test, docker.socketPath, &synchronizedBuffer{})
	want := failedUpdate("update7", agentprotocol.UpdateFailure_UPDATE_FAILURE_HELPER_FAILED)
	waitUntil(test, "the helper's result", func() bool { return proto.Equal(reportedStatus(test, client), want) })
}

// AC-9: an agent that can't find its own container doesn't know whether it's
// the new one, so it reports the helper's failure, and logs why it can't tell.
func TestRunReportsTheHelpersFailureWithoutItsOwnContainer(test *testing.T) {
	docker := startAgentMachine(test)
	docker.find(agentContainerID).processID = 7
	docker.addContainer(&standInContainer{
		id: "helper1", name: helperContainerName, imageID: oldImageID, status: "exited", exitCode: helperExitStartFailed,
		config: map[string]any{"Labels": map[string]any{helperUpdateLabel: "update7"}},
	})
	logOutput := &synchronizedBuffer{}
	client := startContainerAgent(test, docker.socketPath, logOutput)
	want := failedUpdate("update7", agentprotocol.UpdateFailure_UPDATE_FAILURE_CONTAINER_START_FAILED)
	waitUntil(test, "the helper's result", func() bool { return proto.Equal(reportedStatus(test, client), want) })
	if log := logOutput.String(); !strings.Contains(log, "0 of the 2 running containers") {
		test.Errorf("the log is\n%s\nwant why the agent's own container wasn't found", log)
	}
}

// AC-9: without a helper of an update the agent reports none from the start,
// and it serves the hub also when Docker doesn't answer.
func TestRunWithoutAHelper(test *testing.T) {
	for name, prepare := range map[string]func(docker *standInDocker){
		"no helper":     func(*standInDocker) {},
		"no Docker":     func(docker *standInDocker) { docker.socketPath = fmt.Sprintf("%s.none", docker.socketPath) },
		"an old Docker": func(docker *standInDocker) { docker.apiVersion = "1.40" },
		"someone else's container with its name": func(docker *standInDocker) {
			docker.addContainer(&standInContainer{
				id: "other1", name: helperContainerName, imageID: "sha256:9999", status: "exited",
				config: map[string]any{"Labels": map[string]any{helperUpdateLabel: "not an ID"}},
			})
		},
	} {
		test.Run(name, func(test *testing.T) {
			docker := startAgentMachine(test)
			prepare(docker)
			machine := docker.summary()
			client := startContainerAgent(test, docker.socketPath, &synchronizedBuffer{})
			if got := reportedStatus(test, client); !proto.Equal(got, noUpdate()) {
				test.Errorf("the agent reports %v, want no update", got)
			}
			if got := docker.summary(); got != machine {
				test.Errorf("the machine has\n%s\nwant\n%s", got, machine)
			}
		})
	}
}

// AC-9: a Docker that takes the connection and never answers holds the agent
// up for the 10 seconds of the look-up at most.
func TestTakeUpUpdateGivesUpOnASilentDocker(test *testing.T) {
	docker := startAgentMachine(test)
	docker.interfere = func(_ http.ResponseWriter, request *http.Request, _ string) bool {
		<-request.Context().Done()
		return true
	}
	installer := newContainerInstaller(docker.socketPath, discardLogger())
	if installer.lookupTimeLimit != 10*time.Second {
		test.Errorf("the look-up may take %v, want 10 s", installer.lookupTimeLimit)
	}
	installer.lookupTimeLimit = 200 * time.Millisecond
	updater := idleUpdater()
	installer.takeUpUpdate(test.Context(), updater)
	if got := updater.currentStatus(); !proto.Equal(got, noUpdate()) {
		test.Errorf("the agent reports %v, want no update", got)
	}
}

// AC-9: an agent that is stopped while a helper's update is taken up stops at
// once, and reports nothing else before it's gone.
func TestStoppingEndsTheWaitForAHelper(test *testing.T) {
	docker := startReplacing(test)
	updater := idleUpdater()
	newContainerInstaller(docker.socketPath, discardLogger()).takeUpUpdate(test.Context(), updater)
	updater.cancel()
	updater.wait()
	if got := updater.currentStatus(); !proto.Equal(got, runningUpdate("update1")) {
		test.Errorf("the agent reports %v, want the update still running", got)
	}
	if docker.find(helperContainerName) == nil {
		test.Error("the helper was removed while it ran")
	}
}
