//go:build integration

package hub

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"elohim/internal/agent/dockerapi"
	"elohim/internal/shared/containertest"
)

// Integration test for spec m1/agent-update, AC-8, AC-9 and AC-10; AC numbers
// refer to it. The Docker host is a container with a daemon of its own, as in
// docker_install_test.go, and so is the one that builds the images.

// helperName is the name of the container that replaces the agent's.
const helperName = "elohim-agent-update"

// publishAgentImage publishes a release whose agent image is digest.
func (environment *installEnvironment) publishAgentImage(test *testing.T, releaseVersion, digest string, agentBinary []byte) {
	test.Helper()
	environment.agentImageDigest = digest
	environment.publish(test, releaseVersion, agentBinary)
}

// waitUntilUpWithUpdate waits until the hub lists its one machine as up, with
// an agent of agentVersion, and then until that machine has update as its
// update: the start of the JSON, or "" for none.
func (environment *installEnvironment) waitUntilUpWithUpdate(test *testing.T, agentVersion, update string) {
	test.Helper()
	environment.waitUntilUp(test, agentVersion)
	containertest.WaitUntil(test, agentConnectTimeout, fmt.Sprintf("the hub to list the update %q", update), func() (progress string, isListed bool) {
		_, body := get(test, fmt.Sprintf("https://%s/api/v1/machines", environment.hub.address))
		if update == "" {
			return body, !strings.Contains(body, `"update":`)
		}
		return body, strings.Contains(body, fmt.Sprintf(`"update":{%s`, update))
	})
}

// waitForOneContainer waits until the host has one container, so until the
// helper is gone, and returns it.
func waitForOneContainer(test *testing.T, host containertest.Container) dockerapi.Container {
	test.Helper()
	var containers []dockerapi.Container
	containertest.WaitUntil(test, agentConnectTimeout, "one container to be there", func() (progress string, isMet bool) {
		list := host.MustRun(test, "docker", "ps", "--all", "--no-trunc", "--format", "{{.ID}} {{.Names}} {{.Status}}")
		if list == "" || strings.Contains(list, "\n") {
			return list, false
		}
		containerID, _, _ := strings.Cut(list, " ")
		if decodeError := json.Unmarshal([]byte(host.MustRun(test, "docker", "inspect", containerID)), &containers); decodeError != nil {
			test.Fatal(decodeError)
		}
		return list, true
	})
	return containers[0]
}

// decodeSettings returns a container's settings as values to compare.
func decodeSettings(test *testing.T, settings dockerapi.Settings) map[string]any {
	test.Helper()
	encoded, encodeError := json.Marshal(settings)
	if encodeError != nil {
		test.Fatal(encodeError)
	}
	var decoded map[string]any
	if decodeError := json.Unmarshal(encoded, &decoded); decodeError != nil {
		test.Fatal(decodeError)
	}
	return decoded
}

// AC-8, AC-9, AC-10: on a machine where the agent runs from the hub's compose
// file, the hub updates it to a newer release: the new agent connects with the
// old one's identity, its container has the same name, settings and labels,
// except the one for the image, and neither the old container, the helper nor
// the old image is left. Running the compose file again brings the old version
// back, and the hub shows the update as available. A release whose image can't
// start leaves the agent as it was, and the hub shows why. An agent that is
// down comes back with a new bundle in place of the old one, on the new
// bundle's version and with the same state volume. All of that with both of
// Docker's image stores, where an image's ID isn't the same thing.
//
// AC-13 of m1/install-bundles: the two documented commands then remove
// everything of the agent, the images of all its versions included, and nothing
// else.
func TestHubUpdatesAnAgentInAContainer(test *testing.T) {
	test.Parallel()
	shared := newEmptyInstallEnvironment(test)
	registryAddress := containertest.StartRegistry(test, shared.network)
	repository := fmt.Sprintf("%s/elohim-agent", registryAddress)
	// Only the containerd store can build for two architectures.
	builder := containertest.StartDockerHost(test, shared.network, registryAddress, containertest.ContainerdStore)
	buildFlags := trustingBuildFlags(test, shared.signer)
	agentBinary, newAgentBinary := buildAgent(test, "0.3.0", buildFlags...), buildAgent(test, "0.4.0", buildFlags...)
	brokenDockerfile := strings.Replace(agentDockerfile(test), `ENTRYPOINT ["/elohim-agent"]`, `ENTRYPOINT ["/missing"]`, 1)
	newDigest := pushAgentImage(test, builder, repository, newAgentBinary)
	shared.publishAgentImage(test, "0.3.0", pushAgentImage(test, builder, repository, agentBinary), agentBinary)
	shared.publishAgentImage(test, "0.4.0", newDigest, newAgentBinary)
	shared.publishAgentImage(test, "0.5.0", pushImage(test, builder, repository, brokenDockerfile, newAgentBinary), newAgentBinary)

	for _, store := range []containertest.ImageStore{containertest.ContainerdStore, containertest.ClassicStore} {
		test.Run(string(store), func(test *testing.T) {
			test.Parallel()
			environment := &installEnvironment{
				network: shared.network, releaseServer: shared.releaseServer, signer: shared.signer, dataDirectory: ownerOnlyDirectory(test),
			}
			host := containertest.StartDockerHost(test, shared.network, registryAddress, store, "--hostname", dockerHostName)
			checkContainerUpdates(test, environment, host, repository, newDigest)
		})
	}
}

// checkContainerUpdates is TestHubUpdatesAnAgentInAContainer on host.
func checkContainerUpdates(test *testing.T, environment *installEnvironment, host containertest.Container, repository, newDigest string) {
	test.Helper()
	// With another Docker in these tests, the constant is out of date.
	wantVersion := fmt.Sprintf("1.%d", dockerapi.HighestMinorVersion)
	if version := host.MustRun(test, "docker", "version", "--format", "{{.Server.APIVersion}}"); version != wantVersion {
		test.Errorf("the host's Docker has API version %s, but the agent speaks at most %s", version, wantVersion)
	}
	environment.startHub(test, "0.3.0")
	// Not a cleanup: the host can't be asked any more by then.
	defer func() {
		if test.Failed() {
			test.Logf("the containers and their logs:\n%s\nthe hub's log:\n%s", host.Run(test, containertest.Command{
				Arguments: []string{"sh", "-c", "docker ps --all; docker ps --all --quiet | xargs -r -n 1 docker logs"},
			}).Output, environment.hub.logs.String())
		}
	}()
	if status, body := patchSettings(test, environment.hub.address, fmt.Sprintf(`{"agentImageRepository": "%s"}`, repository)); status != http.StatusOK {
		test.Fatalf("PATCH /api/v1/settings = %d %s, want 200", status, body)
	}
	registration := fmt.Sprintf(`{"address": "%s", "port": %d, "displayName": "Docker host", "platform": "docker"}`, host.Address, installedAgentPort)
	machine := withBundle(test, requestCredentials(test, fmt.Sprintf("https://%s/api/v1/machines", environment.hub.address), registration, http.StatusCreated))
	host.MustRun(test, "mkdir", "-p", "/srv/elohim", "/var/run/dbus")
	host.WriteFile(test, busSocketPath, "")
	host.WriteFile(test, "/srv/elohim/compose.yaml", machine.Bundle)
	if result := composeUp(test, host, "/srv/elohim"); result.ExitCode != 0 {
		test.Fatalf("docker compose up ended with exit code %d:\n%s", result.ExitCode, result.Output)
	}
	environment.waitUntilUpWithUpdate(test, "v0.3.0", "")
	installed := waitForOneContainer(test, host)

	environment.startHub(test, "0.4.0")
	environment.waitUntilUpWithUpdate(test, "v0.3.0", `"state":"available","targetVersion":"v0.4.0"`)
	if status := requestUpdate(test, environment.hub.address, machine.MachineID); status != http.StatusAccepted {
		test.Fatalf("requesting the update = %d, want 202", status)
	}
	environment.waitUntilUpWithUpdate(test, "v0.4.0", "")
	updated := waitForOneContainer(test, host)
	checkUpdatedContainer(test, host, installed, updated, fmt.Sprintf("%s@%s", repository, newDigest))
	// The agent removes the old image after the helper.
	containertest.WaitUntil(test, agentConnectTimeout, "the old image to be gone", func() (progress string, isMet bool) {
		images := host.MustRun(test, "docker", "image", "ls", "--all", "--quiet", "--no-trunc")
		return images, images == updated.ImageID
	})

	if result := composeUp(test, host, "/srv/elohim"); result.ExitCode != 0 {
		test.Fatalf("docker compose up after the update ended with exit code %d:\n%s", result.ExitCode, result.Output)
	}
	environment.waitUntilUpWithUpdate(test, "v0.3.0", `"state":"available","targetVersion":"v0.4.0"`)
	broughtBack := waitForOneContainer(test, host)
	if broughtBack.ImageID != installed.ImageID {
		test.Errorf("after docker compose up the agent runs image %s, want the compose file's %s", broughtBack.ImageID, installed.ImageID)
	}

	environment.startHub(test, "0.5.0")
	environment.waitUntilUpWithUpdate(test, "v0.3.0", `"state":"available","targetVersion":"v0.5.0"`)
	if status := requestUpdate(test, environment.hub.address, machine.MachineID); status != http.StatusAccepted {
		test.Fatalf("requesting the update that can't start = %d, want 202", status)
	}
	environment.waitUntilUpWithUpdate(test, "v0.3.0", `"failureReason":"containerStartFailed"`)
	if kept := waitForOneContainer(test, host); kept.ID != broughtBack.ID || kept.Name != broughtBack.Name {
		test.Errorf("after the failed update the container is %s %s, want the one before, %s %s", kept.ID, kept.Name, broughtBack.ID, broughtBack.Name)
	}

	checkAbandonedHelper(test, host, broughtBack)

	// docs/updating-agents.md, "If the agent doesn't come back".
	host.MustRun(test, "docker", "kill", broughtBack.ID)
	volumeCreationCommand := []string{"docker", "volume", "inspect", "--format", "{{.CreatedAt}}", "elohim-agent-state"}
	createdBefore := host.MustRun(test, volumeCreationCommand...)
	environment.startHub(test, "0.4.0")
	tokenURL := fmt.Sprintf("https://%s/api/v1/machines/%s/token", environment.hub.address, machine.MachineID)
	host.WriteFile(test, "/srv/elohim/compose.yaml", withBundle(test, requestCredentials(test, tokenURL, `{"platform": "docker"}`, http.StatusOK)).Bundle)
	if result := runInFolder(test, host, "/srv/elohim", "docker compose down && docker compose up -d"); result.ExitCode != 0 {
		test.Fatalf("starting the new bundle ended with exit code %d:\n%s", result.ExitCode, result.Output)
	}
	environment.waitUntilUpWithUpdate(test, "v0.4.0", "")
	if createdAfter := host.MustRun(test, volumeCreationCommand...); createdAfter != createdBefore {
		test.Errorf("the state volume is from %s, want the one from %s kept", createdAfter, createdBefore)
	}
	checkDockerRemoval(test, host)
}

// checkUpdatedContainer compares the agent's container before and after an
// update to newImageName.
func checkUpdatedContainer(test *testing.T, host containertest.Container, before, after dockerapi.Container, newImageName string) {
	test.Helper()
	if after.ID == before.ID || after.Name != before.Name {
		test.Errorf("the updated container is %s %s, want another one than %s with the same name %s", after.ID, after.Name, before.ID, before.Name)
	}
	if got, want := decodeSettings(test, after.HostConfig), decodeSettings(test, before.HostConfig); !reflect.DeepEqual(got, want) {
		test.Errorf("the updated container has the host settings\n%v\nwant those of the old one\n%v", got, want)
	}
	labels, labelsError := before.Labels()
	if labelsError != nil {
		test.Fatal(labelsError)
	}
	if labels["com.docker.compose.project"] != "elohim-agent" || labels["com.docker.compose.image"] == "" {
		test.Errorf("Compose labelled the agent's container with %v, want its project and its image", labels)
	}
	wantLabels := maps.Clone(labels)
	wantLabels["com.docker.compose.image"] = host.MustRun(test, "docker", "image", "inspect", "--format", "{{.Id}}", newImageName)
	wantConfig, config := decodeSettings(test, before.Config), decodeSettings(test, after.Config)
	gotLabels, labelsError := after.Labels()
	if labelsError != nil || !maps.Equal(gotLabels, wantLabels) {
		test.Errorf("the updated container has the labels\n%v\nwant\n%v", gotLabels, wantLabels)
	}
	if config["Image"] != newImageName {
		test.Errorf("the updated container is from %v, want %s", config["Image"], newImageName)
	}
	for _, name := range []string{"Image", "Labels"} {
		delete(wantConfig, name)
		delete(config, name)
	}
	if !reflect.DeepEqual(config, wantConfig) {
		// Not in full: the token is among them.
		test.Errorf("the updated container has other settings than the old one, besides its image and labels: %d, want %d", len(config), len(wantConfig))
	}
}

// checkAbandonedHelper starts the helper for a container that isn't there, as
// one is whose agent was removed meanwhile: it has to remove itself.
func checkAbandonedHelper(test *testing.T, host containertest.Container, agentContainer dockerapi.Container) {
	test.Helper()
	host.MustRun(test, "docker", "run", "--detach", "--name", helperName, "--network", "none", "--volume", "/var/run/docker.sock:/var/run/docker.sock",
		agentContainer.ImageID, "replace-container", strings.Repeat("0", 64), agentContainer.ImageID)
	if remaining := waitForOneContainer(test, host); remaining.ID != agentContainer.ID {
		test.Errorf("container %s is left, want the agent's %s", remaining.ID, agentContainer.ID)
	}
}

// checkDockerRemoval removes an agent that was updated with the documented commands.
func checkDockerRemoval(test *testing.T, host containertest.Container) {
	test.Helper()
	otherImage := host.Run(test, containertest.Command{
		Arguments: []string{"docker", "build", "--quiet", "--tag", "other", "-"}, Input: "FROM scratch\nLABEL elohim.component=other\n",
	})
	if otherImage.ExitCode != 0 {
		test.Fatalf("building another image: %s", otherImage.Output)
	}
	if result := runInFolder(test, host, "/srv/elohim", composeRemovalCommand); result.ExitCode != 0 {
		test.Errorf("%s ended with exit code %d:\n%s", composeRemovalCommand, result.ExitCode, result.Output)
	}
	if holdings := strings.Fields(dockerHoldings(test, host)); len(holdings) != 3 {
		test.Errorf("after %s, the host's Docker holds %q, want the images of the two other versions and another one", composeRemovalCommand, holdings)
	}
	host.MustRun(test, "sh", "-c", imageRemovalCommand)
	wantHoldings := host.MustRun(test, "docker", "image", "ls", "--quiet", "other")
	if holdings := dockerHoldings(test, host); holdings != wantHoldings {
		test.Errorf("after %s, the host's Docker holds\n%s\nwant only the other image %s", imageRemovalCommand, holdings, wantHoldings)
	}
}
