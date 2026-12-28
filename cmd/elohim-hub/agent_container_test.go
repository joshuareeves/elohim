//go:build integration

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"elohim/internal/hub/bundles"
	"elohim/internal/hub/machines"
	"elohim/internal/hub/settings"
	"elohim/internal/shared/containertest"
	"elohim/internal/shared/release"
)

// Agents of a release, on machines with a Docker of their own, and what their hub knows of them. The
// first admin is signed in at the hub.

const agentStartTimeout = 2 * time.Minute

// machineCredentials is what a hub answers when a machine is added.
type machineCredentials struct {
	MachineID, Pin, Token string
	// Bundle is the agent's compose file, or "" for the reason in BundleProblem.
	Bundle        string
	BundleProblem json.RawMessage
}

// addMachine adds a machine with Docker to the hub.
func (host hubHost) addMachine(test *testing.T, address, displayName string) machineCredentials {
	test.Helper()
	registration := jsonBody(map[string]any{"address": address, "displayName": displayName, "platform": "docker"})
	return decodeAnswer[machineCredentials](test, host.send(test, http.MethodPost, machinesPath, registration, http.StatusCreated))
}

// agentComposeFile returns the compose file for an agent of the version. The hub itself can't make it,
// since nothing answers at the address where it looks for its release.
func (releases hubReleases) agentComposeFile(test *testing.T, version string, credentials machineCredentials) string {
	test.Helper()
	manifest, parseError := release.ParseManifest([]byte(readReleaseFile(test, releases.folders[version], "manifest.json")))
	if parseError != nil {
		test.Fatal(parseError)
	}
	composeFile, generateError := bundles.Generate(bundles.Request{
		Platform: machines.PlatformDocker, HubPin: credentials.Pin, Token: credentials.Token, AgentPort: machines.DefaultAgentPort,
		Settings: settings.Values{AgentImageRepository: releases.image(release.ComponentAgent)}, Release: &manifest,
	})
	if generateError != nil {
		test.Fatal(generateError)
	}
	return composeFile
}

// startAgent starts an agent with its compose file on this machine, in the folder that
// docs/installing-the-hub.md has for it. It returns the machine with that folder.
func (host hubHost) startAgent(test *testing.T, composeFile string) (agentHost hubHost) {
	test.Helper()
	agentHost = host
	agentHost.enterFolder(test, readInstallationGuide(test).makeAgentFolder)
	agentHost.writeComposeFile(test, composeFile)
	// The container has no D-Bus. The agent doesn't use it yet, so an empty file does.
	host.MustRun(test, "mkdir", "-p", "/var/run/dbus")
	host.WriteFile(test, "/var/run/dbus/system_bus_socket", "")
	agentHost.mustRun(test, "docker compose up -d")
	return agentHost
}

// machineAnswer is what the hub says about one of its machines.
type machineAnswer struct {
	ID, DisplayName, State string
	Agent                  struct{ Version string }
}

func (host hubHost) machines(test *testing.T) []machineAnswer {
	test.Helper()
	return decodeAnswer[struct{ Machines []machineAnswer }](test, host.send(test, http.MethodGet, machinesPath, "", http.StatusOK)).Machines
}

// checkAgent fails unless the hub says that the machine is up, with an agent of the version.
func (host hubHost) checkAgent(test *testing.T, machineID, version string) error {
	test.Helper()
	answer := host.send(test, http.MethodGet, machinesPath, "", http.StatusOK)
	for _, machine := range decodeAnswer[struct{ Machines []machineAnswer }](test, answer).Machines {
		if machine.ID == machineID && machine.State == "up" && machine.Agent.Version == "v"+version {
			return nil
		}
	}
	return fmt.Errorf("the hub has the machines %s, want %s up with an agent of v%s", answer, machineID, version)
}

// waitForAgent waits until the hub says that the machine is up, with an agent of the version.
func (host hubHost) waitForAgent(test *testing.T, occasion, machineID, version string) {
	test.Helper()
	containertest.WaitUntil(test, agentStartTimeout, occasion+": the agent to be up", func() (progress string, isMet bool) {
		agentError := host.checkAgent(test, machineID, version)
		return fmt.Sprint(agentError), agentError == nil
	})
}

// waitForSample waits until the hub has a sample of the machine that was taken after takenAfter. It
// returns all samples of one metric since startTime, the oldest first, each with its time and its value. For the
// same startTime, the same samples are the same in each answer for an hour.
func (host hubHost) waitForSample(test *testing.T, occasion, machineID string, startTime, takenAfter time.Time) (points [][]float64) {
	test.Helper()
	path := fmt.Sprintf("%s/%s/metrics?name=core.memory_used_bytes&points=1000&from=%d&to=%d", machinesPath, machineID, startTime.UnixMilli(), startTime.Add(time.Hour).UnixMilli())
	containertest.WaitUntil(test, agentStartTimeout, occasion+": a new sample", func() (progress string, isMet bool) {
		answer := host.send(test, http.MethodGet, path, "", http.StatusOK)
		history := decodeAnswer[struct {
			Series []struct{ Points [][]float64 }
		}](test, answer)
		if len(history.Series) != 1 || len(history.Series[0].Points) == 0 {
			return string(answer), false
		}
		points = history.Series[0].Points
		return string(answer), points[len(points)-1][0] > float64(takenAfter.UnixMilli())
	})
	return points
}
