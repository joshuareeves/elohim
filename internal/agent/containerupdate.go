package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"elohim/internal/agent/dockerapi"
	"elohim/internal/shared/agentprotocol"
)

// This file updates an agent that runs in a container (spec
// m1/agent-update, ACs 8 and 9): it has Docker pull the new image and starts
// the helper container, which replaces the agent's container
// (containerhelper.go). Whichever agent runs after that, the new one or the
// old one again, takes the helper's result and removes it.

// DockerSocketPath is where the agent's compose file mounts Docker's socket,
// and where the helper gets it.
const DockerSocketPath = "/var/run/docker.sock"

const (
	// helperContainerName is the helper's name, always the same so that there
	// can't be two.
	helperContainerName = "elohim-agent-update"
	// helperUpdateLabel is on every helper and holds its update's ID. An
	// agent of another version reads it: never change it.
	helperUpdateLabel = "elohim.agent.update"
	// replacedContainerSuffix is what the old container's name ends in while
	// the new one has its name.
	replacedContainerSuffix = "-replaced"
	// componentLabel is on the agent's image (deploy/agent.Dockerfile), and so
	// on its containers, with the value agentComponent. The second removal
	// command in docs/removing-the-agent.md goes by both: never change them.
	componentLabel = "elohim.component"
	agentComponent = "agent"
)

const (
	// pullSilenceLimit is how long Docker may report no progress of a pull.
	pullSilenceLimit = time.Minute
	// helperTimeLimit is how long a helper is waited for. It's done in a few
	// seconds. With updateTimeLimit before it, the agent still reports a
	// failure before the hub gives up.
	helperTimeLimit = 3 * time.Minute
	// helperLookupTimeLimit bounds the look for a helper before the agent serves
	// the hub.
	helperLookupTimeLimit = 10 * time.Second
)

// containerInstaller updates an agent in a container. Make one with
// newContainerInstaller.
type containerInstaller struct {
	socketPath string
	// processID is this agent's. Docker knows its container by it, since the
	// container is in the machine's process namespace.
	processID        int
	pullSilenceLimit time.Duration
	helperTimeLimit  time.Duration
	lookupTimeLimit  time.Duration
	logger           *slog.Logger
}

// newContainerInstaller returns the installer that uses the Docker daemon
// behind socketPath.
func newContainerInstaller(socketPath string, logger *slog.Logger) *containerInstaller {
	return &containerInstaller{
		socketPath: socketPath, processID: os.Getpid(), pullSilenceLimit: pullSilenceLimit, helperTimeLimit: helperTimeLimit,
		lookupTimeLimit: helperLookupTimeLimit, logger: logger,
	}
}

// install is the InstallUpdate of an agent in a container. Once the helper
// runs, the end of ctx for its time limit no longer ends the update: only the
// helper knows then how far it is, and it's done soon. A stop after that limit
// isn't noticed here, and Docker ends the agent by force after its 10 seconds.
func (installer *containerInstaller) install(ctx context.Context, update Update) error {
	docker, connectError := dockerapi.Connect(ctx, installer.socketPath)
	if errors.Is(connectError, dockerapi.ErrVersionUnsupported) {
		return &UpdateError{Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_DOCKER_UNSUPPORTED, Cause: connectError}
	}
	if connectError != nil {
		return &UpdateError{Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_DOCKER_UNREACHABLE, Cause: connectError}
	}
	defer docker.Close()

	ownContainer, findError := installer.findOwnContainer(ctx, docker)
	if findError != nil {
		return &UpdateError{Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_OWN_CONTAINER_NOT_FOUND, Cause: findError}
	}
	networkMode, modeError := ownContainer.HostConfig.Text("NetworkMode")
	if modeError != nil {
		return &UpdateError{Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_NOT_ON_HOST_NETWORK, Cause: modeError}
	}
	if networkMode != "host" {
		return &UpdateError{
			Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_NOT_ON_HOST_NETWORK,
			Cause:   fmt.Errorf("the agent's container %s isn't on the host's network", ownContainer.ID),
		}
	}
	if leftoverError := installer.removeLeftovers(ctx, docker, ownContainer); leftoverError != nil {
		return &UpdateError{Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_HELPER_FAILED, Cause: leftoverError}
	}

	if pullError := docker.PullImage(ctx, update.AgentImageRepository, update.Artifact.Digest, installer.pullSilenceLimit); pullError != nil {
		return &UpdateError{Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_PULL_FAILED, Cause: pullError}
	}
	newImageName := fmt.Sprintf("%s@%s", update.AgentImageRepository, update.Artifact.Digest)
	newImage, imageError := docker.InspectImage(ctx, newImageName)
	if imageError != nil {
		return &UpdateError{Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_PULL_FAILED, Cause: imageError}
	}
	if !newImage.HasDigest(update.Artifact.Digest) {
		return &UpdateError{
			Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_HASH_MISMATCH,
			Cause:   fmt.Errorf("image %s is there as %s, but with other digests: %.200q", newImage.ID, newImageName, newImage.RepositoryDigests),
		}
	}

	helperID, startError := startHelper(ctx, docker, ownContainer, update.ID, newImageName)
	if startError != nil {
		return &UpdateError{Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_HELPER_FAILED, Cause: startError}
	}
	installer.logger.Info("the helper replaces the agent's container", "update", update.ID, "container", ownContainer.ID, "helper", helperID, "image", newImageName)

	waitContext, cancelWait := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelWait()
	stopWatching := context.AfterFunc(ctx, func() {
		if errors.Is(ctx.Err(), context.Canceled) {
			cancelWait()
		}
	})
	defer stopWatching()
	failure := installer.finishHelper(waitContext, docker, helperID)
	if failure != nil && waitContext.Err() != nil {
		// The helper stops this agent to replace it, most likely. It goes on
		// by itself, and the next agent to start takes its result.
		return nil
	}
	if failure != nil {
		return failure
	}
	return nil
}

// findOwnContainer returns the container whose first process is this agent.
func (installer *containerInstaller) findOwnContainer(ctx context.Context, docker *dockerapi.Client) (dockerapi.Container, error) {
	containerIDs, listError := docker.RunningContainers(ctx)
	if listError != nil {
		return dockerapi.Container{}, listError
	}
	var matches []dockerapi.Container
	for _, containerID := range containerIDs {
		container, inspectError := docker.InspectContainer(ctx, containerID)
		if dockerapi.IsNotFound(inspectError) {
			continue // it was removed since
		}
		if inspectError != nil {
			return dockerapi.Container{}, inspectError
		}
		if container.State.ProcessID == installer.processID {
			matches = append(matches, container)
		}
	}
	if len(matches) != 1 {
		return dockerapi.Container{}, fmt.Errorf("%d of the %d running containers have this agent's process ID %d, want one",
			len(matches), len(containerIDs), installer.processID)
	}
	return matches[0], nil
}

// startHelper starts the helper that replaces ownContainer with one from the
// image newImageName, and returns its ID. The helper runs the image that this
// agent runs, which is known to work here, and gets nothing but Docker's socket.
func startHelper(ctx context.Context, docker *dockerapi.Client, ownContainer dockerapi.Container, updateID, newImageName string) (string, error) {
	socketSource := ""
	for _, mount := range ownContainer.Mounts {
		if mount.Destination == DockerSocketPath {
			socketSource = mount.Source
		}
	}
	if socketSource == "" {
		return "", fmt.Errorf("the agent's container has nothing mounted at %s", DockerSocketPath)
	}
	config, configError := settingsOf(map[string]any{
		"Image": ownContainer.ImageID, "Cmd": []string{ReplaceContainerCommand, ownContainer.ID, newImageName}, "Labels": map[string]string{helperUpdateLabel: updateID},
	})
	if configError != nil {
		return "", configError
	}
	hostConfig, hostConfigError := settingsOf(map[string]any{
		"NetworkMode": "none", "RestartPolicy": map[string]any{"Name": "no"},
		"Mounts": []map[string]any{{"Type": "bind", "Source": socketSource, "Target": DockerSocketPath}},
	})
	if hostConfigError != nil {
		return "", hostConfigError
	}
	helperID, createError := docker.CreateContainer(ctx, helperContainerName, config, hostConfig)
	if createError != nil {
		return "", createError
	}
	if startError := startUnlessEnded(ctx, docker, helperID); startError != nil {
		// Also when ctx's time limit has passed, and Docker may have started it
		// with only its answer missing: the agent mustn't be replaced after it
		// reported a failure.
		return "", errors.Join(startError, docker.RemoveContainer(context.WithoutCancel(ctx), helperID, dockerapi.RemoveRunning))
	}
	return helperID, nil
}

// startUnlessEnded starts the helper helperID, unless ctx has ended already:
// because the agent is being stopped, which cancels it, or because the update's
// time limit has passed. Once Docker is asked, only the time limit ends the
// request, and a stop no longer does: it may be the helper's, which runs before
// Docker's answer is here, and removing it then would leave the machine without
// an agent.
func startUnlessEnded(ctx context.Context, docker *dockerapi.Client, helperID string) error {
	if endError := ctx.Err(); endError != nil {
		return fmt.Errorf("before the helper's start: %w", endError)
	}
	startContext := context.WithoutCancel(ctx)
	if deadline, hasDeadline := ctx.Deadline(); hasDeadline {
		deadlineContext, cancelStart := context.WithDeadline(startContext, deadline)
		defer cancelStart()
		startContext = deadlineContext
	}
	return docker.StartContainer(startContext, helperID)
}

// settingsOf encodes values as Docker's settings.
func settingsOf(values map[string]any) (dockerapi.Settings, error) {
	settings := make(dockerapi.Settings, len(values))
	for name, value := range values {
		encoded, encodeError := json.Marshal(value)
		if encodeError != nil {
			return nil, fmt.Errorf("encoding the setting %s: %w", name, encodeError)
		}
		settings[name] = encoded
	}
	return settings, nil
}

// finishHelper waits until a helper has ended, removes it and returns why it
// failed, or nil if it replaced the agent. Its image goes too if nothing else
// uses it, which is so once the new agent runs.
func (installer *containerInstaller) finishHelper(ctx context.Context, docker *dockerapi.Client, helperID string) *UpdateError {
	waitContext, cancelWait := context.WithTimeout(ctx, installer.helperTimeLimit)
	defer cancelWait()
	helper, inspectError := docker.InspectContainer(waitContext, helperID)
	if inspectError != nil {
		return &UpdateError{Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_HELPER_FAILED, Cause: inspectError}
	}
	failure := &UpdateError{
		Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_HELPER_FAILED, Cause: errors.New("the helper was never started"),
	}
	if helper.State.Status != dockerapi.StatusCreated {
		exitCode, waitError := docker.WaitContainer(waitContext, helper.ID)
		if waitError != nil {
			return &UpdateError{Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_HELPER_FAILED, Cause: waitError}
		}
		failure = helperFailure(exitCode)
	}
	if failure != nil {
		written, logError := docker.ContainerLog(ctx, helper.ID)
		installer.logger.Warn("the helper didn't replace the agent's container", "error", failure.Cause, "helperLog", written, "helperLogError", logError)
	}
	if removeError := docker.RemoveContainer(ctx, helper.ID, dockerapi.RemoveStopped); removeError != nil {
		installer.logger.Warn("removing the update's helper failed; the next update tries again", "error", removeError)
		return failure
	}
	installer.removeUnusedImage(ctx, docker, helper.ImageID)
	return failure
}

// helperFailure returns what a helper's exit code says, nil for success. An
// agent's failure codes are its exit codes.
func helperFailure(exitCode int) *UpdateError {
	if exitCode == 0 {
		return nil
	}
	failure := agentprotocol.UpdateFailure_UPDATE_FAILURE_HELPER_FAILED
	switch exitCode {
	case int(agentprotocol.UpdateFailure_UPDATE_FAILURE_CONTAINER_CREATE_FAILED):
		failure = agentprotocol.UpdateFailure_UPDATE_FAILURE_CONTAINER_CREATE_FAILED
	case int(agentprotocol.UpdateFailure_UPDATE_FAILURE_CONTAINER_START_FAILED):
		failure = agentprotocol.UpdateFailure_UPDATE_FAILURE_CONTAINER_START_FAILED
	}
	return &UpdateError{Failure: failure, Cause: fmt.Errorf("the helper ended with exit code %d", exitCode)}
}

// removeUnusedImage removes an image if Docker lets it go: one that a
// container uses stays, such as this agent's own.
func (installer *containerInstaller) removeUnusedImage(ctx context.Context, docker *dockerapi.Client, imageID string) {
	if removeError := docker.RemoveImage(ctx, imageID); removeError != nil {
		installer.logger.Info("an image of the agent stays", "image", imageID, "reason", removeError)
	}
}

// takeUpUpdate looks for a helper of an update that began before this agent
// started, and has updater report that update as running until its result is
// known. Call it before the agent serves the hub, which would otherwise read
// "no update" as one that was interrupted. Without Docker's answer within 10
// seconds there is no such update.
func (installer *containerInstaller) takeUpUpdate(ctx context.Context, updater *Updater) {
	lookupContext, cancelLookup := context.WithTimeout(ctx, installer.lookupTimeLimit)
	defer cancelLookup()
	docker, connectError := dockerapi.Connect(lookupContext, installer.socketPath)
	if connectError != nil {
		installer.logger.Warn("the agent can't use Docker, so it can't look for an update's helper, nor be updated", "error", connectError)
		return
	}
	helper, updateID, found := installer.findHelper(lookupContext, docker)
	if !found {
		docker.Close()
		return
	}
	updater.takeUp(ctx, updateID, func(ctx context.Context) *UpdateError {
		defer docker.Close()
		failure := installer.finishHelper(ctx, docker, helper.ID)
		if failure == nil {
			return nil
		}
		ownContainer, findError := installer.findOwnContainer(ctx, docker)
		if findError != nil {
			installer.logger.Warn("the agent can't tell whether it's the new one, so its update counts as failed", "error", findError)
			return failure
		}
		if ownContainer.ImageID != helper.ImageID {
			// This is the new agent, so the update succeeded, also if its
			// helper failed afterwards.
			return nil
		}
		return failure
	})
}

// findHelper looks for an update's helper, and returns it with its update's
// ID. A look that fails counts as none found, with a warning.
func (installer *containerInstaller) findHelper(ctx context.Context, docker *dockerapi.Client) (helper dockerapi.Container, updateID string, found bool) {
	helper, inspectError := docker.InspectContainer(ctx, helperContainerName)
	if dockerapi.IsNotFound(inspectError) {
		return dockerapi.Container{}, "", false
	}
	if inspectError != nil {
		installer.logger.Warn("looking for an update's helper failed", "error", inspectError)
		return dockerapi.Container{}, "", false
	}
	updateID, idError := helperUpdateID(helper)
	if idError != nil {
		installer.logger.Warn("ignoring a container that has the name of the updates' helper", "error", idError)
		return dockerapi.Container{}, "", false
	}
	return helper, updateID, true
}

// helperUpdateID returns the ID of the update that a helper is for, or an
// error if the container is no helper of ours.
func helperUpdateID(helper dockerapi.Container) (string, error) {
	labels, labelsError := helper.Labels()
	if labelsError != nil {
		return "", labelsError
	}
	if updateID := labels[helperUpdateLabel]; updateIDPattern.MatchString(updateID) {
		return updateID, nil
	}
	return "", fmt.Errorf("container %s has no update ID in its label %s", helper.ID, helperUpdateLabel)
}

// removeLeftovers removes what a helper that died has left, before another
// starts: the helper, and beside ownContainer either the one that should have
// replaced it or the one it replaced, whose image goes too. It gives
// ownContainer its name back. It never ends anything that runs, and fails then.
func (installer *containerInstaller) removeLeftovers(ctx context.Context, docker *dockerapi.Client, ownContainer dockerapi.Container) error {
	helper, helperError := docker.InspectContainer(ctx, helperContainerName)
	if helperError != nil && !dockerapi.IsNotFound(helperError) {
		return helperError
	}
	if helperError == nil {
		if _, idError := helperUpdateID(helper); idError != nil {
			return fmt.Errorf("the name of the updates' helper is taken: %w", idError)
		}
		if removeError := docker.RemoveContainer(ctx, helper.ID, dockerapi.RemoveStopped); removeError != nil {
			return removeError
		}
	}

	ownName := strings.TrimPrefix(ownContainer.Name, "/")
	originalName, isRenamed := strings.CutSuffix(ownName, replacedContainerSuffix)
	otherName := originalName
	if !isRenamed {
		otherName = fmt.Sprintf("%s%s", ownName, replacedContainerSuffix)
	}
	otherContainer, inspectError := docker.InspectContainer(ctx, otherName)
	if inspectError != nil && !dockerapi.IsNotFound(inspectError) {
		return inspectError
	}
	if inspectError == nil {
		labels, labelsError := otherContainer.Labels()
		if labelsError != nil {
			return labelsError
		}
		if labels[componentLabel] != agentComponent {
			return fmt.Errorf("container %s isn't an agent's, but has the name %s", otherContainer.ID, otherName)
		}
		if removeError := docker.RemoveContainer(ctx, otherContainer.ID, dockerapi.RemoveStopped); removeError != nil {
			return removeError
		}
		installer.logger.Info("removed a container that an interrupted update had left", "container", otherContainer.ID, "name", otherName)
		installer.removeUnusedImage(ctx, docker, otherContainer.ImageID)
	}
	if isRenamed {
		return docker.RenameContainer(ctx, ownContainer.ID, originalName)
	}
	return nil
}
