package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"

	"elohim/internal/agent/dockerapi"
	"elohim/internal/shared/agentprotocol"
)

// ReplaceContainerCommand is the command that the agent gives an update's
// helper container, with the ID of the agent's container and the name of the
// new image as its arguments. It isn't in the usage text: only the agent
// starts it.
const ReplaceContainerCommand = "replace-container"

// composeImageLabel is where Compose keeps which image it made a container
// from, to see whether that is still the one its file names.
const composeImageLabel = "com.docker.compose.image"

// containerSwap is one helper's work: replacing the agent's container with
// one from another image.
type containerSwap struct {
	docker *dockerapi.Client
	logger *slog.Logger
	// oldContainer is the agent's container as it was at the start.
	oldContainer dockerapi.Container
	// name is the one that the old container has and the new one gets.
	name string
	// newImageName is the new image, as <repository>@<digest>.
	newImageName string
	newConfig    dockerapi.Settings
	// newContainerID is "" until the new container is created.
	newContainerID string
}

// ReplaceContainer is the command of an update's helper container: it
// replaces the agent's container with a new one, which differs only in its
// image. arguments are what follows ReplaceContainerCommand. If it fails, the
// old container runs again as before.
//
// It returns the exit code, which is all that the agent learns: 0, or the
// number of the failure in the agent's protocol. It doesn't stop when it's
// told to: that would leave the machine without an agent, and it's done within
// seconds.
func ReplaceContainer(ctx context.Context, socketPath string, arguments []string, logger *slog.Logger) int {
	if len(arguments) != 2 {
		logger.Error("this command is only for the agent itself, when it's updated")
		return int(agentprotocol.UpdateFailure_UPDATE_FAILURE_HELPER_FAILED)
	}
	swapContext := context.WithoutCancel(ctx)
	docker, connectError := dockerapi.Connect(swapContext, socketPath)
	if connectError != nil {
		logger.Error("the helper can't use Docker", "error", connectError)
		return int(agentprotocol.UpdateFailure_UPDATE_FAILURE_HELPER_FAILED)
	}
	defer docker.Close()
	swap := &containerSwap{docker: docker, logger: logger, newImageName: arguments[1]}
	if failure := swap.run(swapContext, arguments[0]); failure != nil {
		logger.Error("replacing the agent's container failed", "reason", failure.Failure.String(), "error", failure.Cause)
		return int(failure.Failure)
	}
	logger.Info("the agent's container was replaced", "old", swap.oldContainer.ID, "new", swap.newContainerID)
	return 0
}

// run replaces the container oldContainerID. It goes back if a step fails.
func (swap *containerSwap) run(ctx context.Context, oldContainerID string) *UpdateError {
	if prepareError := swap.prepare(ctx, oldContainerID); prepareError != nil {
		// Nothing has changed yet.
		return swap.abandonIfRemoved(ctx, oldContainerID, agentprotocol.UpdateFailure_UPDATE_FAILURE_HELPER_FAILED, prepareError)
	}
	// Creating comes before stopping, so a container that can't be created
	// costs no time without an agent.
	for _, step := range []struct {
		failure agentprotocol.UpdateFailure
		perform func(ctx context.Context) error
	}{
		{agentprotocol.UpdateFailure_UPDATE_FAILURE_HELPER_FAILED, func(ctx context.Context) error {
			return swap.docker.RenameContainer(ctx, swap.oldContainer.ID, fmt.Sprintf("%s%s", swap.name, replacedContainerSuffix))
		}},
		{agentprotocol.UpdateFailure_UPDATE_FAILURE_CONTAINER_CREATE_FAILED, func(ctx context.Context) error {
			newContainerID, createError := swap.docker.CreateContainer(ctx, swap.name, swap.newConfig, swap.oldContainer.HostConfig)
			swap.newContainerID = newContainerID
			return createError
		}},
		{agentprotocol.UpdateFailure_UPDATE_FAILURE_HELPER_FAILED, func(ctx context.Context) error {
			return swap.docker.StopContainer(ctx, swap.oldContainer.ID)
		}},
		{agentprotocol.UpdateFailure_UPDATE_FAILURE_CONTAINER_START_FAILED, func(ctx context.Context) error {
			return swap.docker.StartContainer(ctx, swap.newContainerID)
		}},
	} {
		if stepError := swap.performWhileOldExists(ctx, step.perform); stepError != nil {
			swap.goBack(ctx)
			return swap.abandonIfRemoved(ctx, swap.oldContainer.ID, step.failure, stepError)
		}
	}

	removeError := swap.performWhileOldExists(ctx, func(ctx context.Context) error {
		return swap.docker.RemoveContainer(ctx, swap.oldContainer.ID, dockerapi.RemoveStopped)
	})
	if dockerapi.IsNotFound(removeError) {
		return swap.abandonIfRemoved(ctx, swap.oldContainer.ID, agentprotocol.UpdateFailure_UPDATE_FAILURE_HELPER_FAILED, removeError)
	}
	if removeError != nil {
		// The new agent runs, and the next update tries again.
		swap.logger.Warn("removing the old container failed", "error", removeError)
	}
	return nil
}

// prepare reads the old container and works out the new one, without
// changing anything.
func (swap *containerSwap) prepare(ctx context.Context, oldContainerID string) error {
	oldContainer, containerError := swap.docker.InspectContainer(ctx, oldContainerID)
	if containerError != nil {
		return containerError
	}
	oldImage, oldImageError := swap.docker.InspectImage(ctx, oldContainer.ImageID)
	if oldImageError != nil {
		return oldImageError
	}
	newImage, newImageError := swap.docker.InspectImage(ctx, swap.newImageName)
	if newImageError != nil {
		return newImageError
	}
	newConfig, configError := configOnNewImage(oldContainer.Config, oldImage.Config, newImage.ID, swap.newImageName)
	if configError != nil {
		return configError
	}
	swap.oldContainer, swap.name, swap.newConfig = oldContainer, strings.TrimPrefix(oldContainer.Name, "/"), newConfig
	return nil
}

// performWhileOldExists performs a step unless the old container is gone,
// which means that someone removes the agent.
func (swap *containerSwap) performWhileOldExists(ctx context.Context, step func(ctx context.Context) error) error {
	if _, inspectError := swap.docker.InspectContainer(ctx, swap.oldContainer.ID); inspectError != nil {
		return inspectError
	}
	return step(ctx)
}

// goBack has the old container run again under its name. Every step is tried,
// also after one that failed: what matters most is the last.
func (swap *containerSwap) goBack(ctx context.Context) {
	if swap.newContainerID != "" {
		swap.removeNewContainer(ctx)
	}
	if renameError := swap.docker.RenameContainer(ctx, swap.oldContainer.ID, swap.name); renameError != nil {
		swap.logger.Warn("giving the old container its name back failed", "error", renameError)
	}
	if startError := swap.docker.StartContainer(ctx, swap.oldContainer.ID); startError != nil {
		swap.logger.Error("starting the old container again failed", "error", startError)
	}
}

// removeNewContainer removes the new container, whether it runs or not.
func (swap *containerSwap) removeNewContainer(ctx context.Context) {
	if removeError := swap.docker.RemoveContainer(ctx, swap.newContainerID, dockerapi.RemoveRunning); removeError != nil && !dockerapi.IsNotFound(removeError) {
		swap.logger.Warn("removing the new container failed", "error", removeError)
	}
}

// abandonIfRemoved returns the error of a step that failed. If that was
// because someone removed the agent's container meanwhile, as "docker compose
// down" does, it removes what this helper made, and the helper itself: no
// agent will start that could. Docker ends this process then.
func (swap *containerSwap) abandonIfRemoved(ctx context.Context, oldContainerID string, failure agentprotocol.UpdateFailure, stepError error) *UpdateError {
	if _, inspectError := swap.docker.InspectContainer(ctx, oldContainerID); dockerapi.IsNotFound(inspectError) {
		swap.logger.Warn("the agent's container was removed during its update, so the new one and this helper are removed too")
		if swap.newContainerID != "" {
			swap.removeNewContainer(ctx)
		}
		if removeError := swap.docker.RemoveContainer(ctx, helperContainerName, dockerapi.RemoveRunning); removeError != nil {
			swap.logger.Error("removing this helper failed", "error", removeError)
		}
	}
	return &UpdateError{Failure: failure, Cause: stepError}
}

// configOnNewImage returns a container's settings for one like it on another
// image. Docker adds what the image says to the settings of its containers,
// so what is as the old image has it is left out, for the new image to say.
// The host name is left out too: it's the machine's, on whose network the
// container is, and Docker fills it in.
func configOnNewImage(config, oldImageConfig dockerapi.Settings, newImageID, newImageName string) (dockerapi.Settings, error) {
	newConfig := make(dockerapi.Settings, len(config))
	for name, value := range config {
		// Both come from one daemon, which writes the same value the same way.
		if !bytes.Equal(value, oldImageConfig[name]) {
			newConfig[name] = value
		}
	}
	delete(newConfig, "Hostname")

	variables, variablesError := ownVariables(config, oldImageConfig)
	if variablesError != nil {
		return nil, variablesError
	}
	labels, labelsError := ownLabels(config, oldImageConfig)
	if labelsError != nil {
		return nil, labelsError
	}
	if _, isFromCompose := labels[composeImageLabel]; isFromCompose {
		// With the old image's label, "docker compose up" would take the new
		// version for the one that its file names. Compose itself writes this
		// ID or, with Docker's containerd image store, the digest of the part
		// for this machine's processor. Either says that the image is another.
		labels[composeImageLabel] = newImageID
	}
	changedSettings, encodeError := settingsOf(map[string]any{"Env": variables, "Labels": labels, "Image": newImageName})
	if encodeError != nil {
		return nil, encodeError
	}
	maps.Copy(newConfig, changedSettings)
	return newConfig, nil
}

// ownVariables returns the environment entries of a container that aren't its
// image's.
func ownVariables(config, imageConfig dockerapi.Settings) ([]string, error) {
	variables, variablesError := config.Texts("Env")
	imageVariables, imageError := imageConfig.Texts("Env")
	if readError := errors.Join(variablesError, imageError); readError != nil {
		return nil, readError
	}
	fromImage := make(map[string]struct{}, len(imageVariables))
	for _, variable := range imageVariables {
		fromImage[variable] = struct{}{}
	}
	keptVariables := make([]string, 0, len(variables))
	for _, variable := range variables {
		if _, isFromImage := fromImage[variable]; !isFromImage {
			keptVariables = append(keptVariables, variable)
		}
	}
	return keptVariables, nil
}

// ownLabels returns the labels of a container that aren't its image's.
func ownLabels(config, imageConfig dockerapi.Settings) (map[string]string, error) {
	labels, labelsError := config.TextsByName("Labels")
	imageLabels, imageError := imageConfig.TextsByName("Labels")
	if readError := errors.Join(labelsError, imageError); readError != nil {
		return nil, readError
	}
	for name, value := range imageLabels {
		if labels[name] == value {
			delete(labels, name)
		}
	}
	return labels, nil
}
