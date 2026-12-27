//go:build integration

package main

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"elohim/internal/shared/containertest"
)

// Integration tests for spec m2/hub-image: the hub's image with other mounts than those of
// its compose file, which has tests of its own.

const (
	// packagedUserID is the number of the user and the group that the hub's image sets.
	packagedUserID        = "10443"
	packagedDataFolder    = "/var/lib/elohim-hub"
	packagedKeyFolder     = "/var/lib/elohim-hub-key"
	packagedMasterKeyFile = packagedKeyFolder + "/master.key"
)

// hubMachine has what the containers of a test share: the hub's image, and a workshop, a
// container in which root prepares what is mounted into them and looks into it.
type hubMachine struct {
	hubImage string
	// machineVolume stands in for the disk of the machine. The workshop has it at
	// machineFolder.
	machineVolume containertest.Volume
	workshop      containertest.Container
}

const machineFolder = "/machine"

func newHubMachine(test *testing.T) hubMachine {
	test.Helper()
	programFolder := test.TempDir()
	if writeError := os.WriteFile(filepath.Join(programFolder, "elohim-hub-linux-"+runtime.GOARCH), []byte(buildHub(test)), 0o600); writeError != nil {
		test.Fatal(writeError)
	}
	machineVolume := containertest.NewVolume(test)
	return hubMachine{
		hubImage: containertest.BuildImageFrom(test, hubDockerfile(test), programFolder), machineVolume: machineVolume,
		workshop: startWorkshop(test, fmt.Sprintf("--volume=%s:%s", machineVolume.Name, machineFolder)),
	}
}

func startWorkshop(test *testing.T, mountOption string) containertest.Container {
	test.Helper()
	return containertest.Start(test, "--init", "--network", "none", mountOption, containertest.BuildDebianImage(test), "sleep", "infinity")
}

// newFolder creates a folder on the machine that belongs to owner, and returns the option
// of docker create that mounts it at point.
func (machine hubMachine) newFolder(test *testing.T, name, owner, point string) (mountOption string) {
	test.Helper()
	machine.workshop.MustRun(test, "install", "--directory", "--owner", owner, "--group", owner, "--mode", "0700", filepath.Join(machineFolder, name))
	return fmt.Sprintf("--volume=%s:%s", filepath.Join(machine.machineVolume.Folder, name), point)
}

// writeFile writes a file on the machine that belongs to owner, who alone can read and
// write it.
func (machine hubMachine) writeFile(test *testing.T, name, owner, content string) {
	test.Helper()
	path := filepath.Join(machineFolder, name)
	machine.workshop.WriteFile(test, path, content)
	machine.workshop.MustRun(test, "chmod", "0600", path)
	machine.workshop.MustRun(test, "chown", owner, path)
}

// startHub starts a container of the hub's image with the rights that the compose file gives
// it, and mountOptions for its volumes.
func (machine hubMachine) startHub(test *testing.T, mountOptions ...string) containertest.Container {
	test.Helper()
	arguments := append([]string{"--network", "none", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges"}, mountOptions...)
	return containertest.Start(test, append(arguments, machine.hubImage)...)
}

// waitUntilStarted waits until the hub in the container serves, and returns what it has
// logged.
func waitUntilStarted(test *testing.T, hub containertest.Container) (logs string) {
	test.Helper()
	containertest.WaitUntil(test, containedStartTimeout, "the hub to serve", func() (progress string, isMet bool) {
		logs = hub.Logs(test)
		return logs, strings.Contains(logs, `"msg":"hub started`)
	})
	return logs
}

// checkRefuses fails the test unless the hub in the container refuses to start with an error
// that has all of wantParts, and returns what it has logged.
func checkRefuses(test *testing.T, hub containertest.Container, wantParts ...string) (logs string) {
	test.Helper()
	var exitCode int
	containertest.WaitUntil(test, containedStartTimeout, "the hub to refuse", func() (progress string, isMet bool) {
		exitCode, isMet = hub.ExitCode(test)
		return hub.Logs(test), isMet
	})
	logs = hub.Logs(test)
	if exitCode != 1 {
		test.Errorf("the hub ended with exit code %d, want 1:\n%s", exitCode, logs)
	}
	for _, wantPart := range wantParts {
		if !strings.Contains(logs, wantPart) {
			test.Errorf("the refusal doesn't have %q:\n%s", wantPart, logs)
		}
	}
	return logs
}

// newMasterKeyLine returns the content of a file with a new master key.
func newMasterKeyLine() string {
	key := make([]byte, 32)
	// It never returns an error: without random numbers it ends the program.
	_, _ = rand.Read(key)
	return fmt.Sprintf("elohim-master-key-v1:%s\n", base64.StdEncoding.EncodeToString(key))
}

// AC-7: with Docker's real mounts, the hub refuses to start if its data or its master key
// lies in the container, in memory or on a volume without a name, and names the folder
// and what the compose file lacks. It has created nothing by then.
func TestHubRefusesToStartWithoutItsVolumes(test *testing.T) {
	test.Parallel()
	machine := newHubMachine(test)
	dataFolder, keyFolder := machine.newFolder(test, "data", packagedUserID, packagedDataFolder), machine.newFolder(test, "key", packagedUserID, packagedKeyFolder)
	const (
		dataFault, keyFault = "the data folder " + packagedDataFolder + " lies ", "the master key's folder " + packagedKeyFolder + " lies "
		dataLine, keyLine   = "- <volume or folder>:" + packagedDataFolder, "- <volume or folder>:" + packagedKeyFolder
	)
	for _, testCase := range []struct {
		name         string
		mountOptions []string
		wantParts    []string
	}{
		{"no volumes", nil, []string{dataFault + "inside the container", keyFault + "inside the container", dataLine + " and " + keyLine}},
		{"no volume for the data", []string{keyFolder}, []string{dataFault + "inside the container", dataLine + "."}},
		{"no volume for the key", []string{dataFolder}, []string{keyFault + "inside the container", ": " + keyLine}},
		{"a volume without a name", []string{"--volume=" + packagedDataFolder, keyFolder}, []string{dataFault + "on a volume without a name"}},
		{"memory", []string{dataFolder, "--tmpfs=" + packagedKeyFolder}, []string{keyFault + "in memory"}},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			logs := checkRefuses(test, machine.startHub(test, testCase.mountOptions...), testCase.wantParts...)
			if strings.Count(strings.TrimSpace(logs), "\n") != 0 {
				test.Errorf("the hub logged more than the refusal:\n%s", logs)
			}
			if files := machine.workshop.MustRun(test, "find", machineFolder, "-mindepth", "2"); files != "" {
				test.Errorf("the hub created something before it refused:\n%s", files)
			}
		})
	}
}

// AC-7, AC-10: a folder of the machine does instead of the data's volume. A master key file
// that is itself mounted, as Docker mounts a secret, needs no volume for its folder, and
// the first start with it isn't taken for a wrong data folder. It may also be in memory, as
// Swarm's secrets are.
func TestHubInAContainerWithAFolderAndAMountedKeyFile(test *testing.T) {
	test.Parallel()
	machine := newHubMachine(test)
	machine.writeFile(test, "secret", packagedUserID, newMasterKeyLine())
	memoryVolume := containertest.NewVolume(test, "--opt", "type=tmpfs", "--opt", "device=tmpfs")
	memoryHolder := startWorkshop(test, fmt.Sprintf("--volume=%s:/memory", memoryVolume.Name))
	memoryHolder.WriteFile(test, "/memory/secret", newMasterKeyLine())
	memoryHolder.MustRun(test, "chmod", "0400", "/memory/secret")
	memoryHolder.MustRun(test, "chown", packagedUserID, "/memory/secret")
	if fileSystem := memoryHolder.MustRun(test, "stat", "--file-system", "--format", "%T", "/memory/secret"); fileSystem != "tmpfs" {
		test.Fatalf("the key file that should be in memory is on %s", fileSystem)
	}
	for _, testCase := range []struct{ name, secretFolder string }{
		{"disk", machine.machineVolume.Folder},
		{"memory", memoryVolume.Folder},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			dataFolder := machine.newFolder(test, "data-"+testCase.name, packagedUserID, packagedDataFolder)
			keyFile := fmt.Sprintf("--volume=%s:%s:ro", filepath.Join(testCase.secretFolder, "secret"), packagedMasterKeyFile)
			for startIndex, wantWarning := range []bool{true, false} {
				hub := machine.startHub(test, dataFolder, keyFile)
				logs := waitUntilStarted(test, hub)
				if isWarned := strings.Contains(logs, "there is a master key but no main database"); isWarned != wantWarning {
					test.Errorf("start %d: warned about an empty hub: %t, want %t; logs:\n%s", startIndex+1, isWarned, wantWarning, logs)
				}
				if strings.Contains(logs, "gives away the hub's secrets") {
					test.Errorf("start %d warned about a key beside the data folder as if it were in it:\n%s", startIndex+1, logs)
				}
				if exitCode := hub.Stop(test); exitCode != 0 {
					test.Errorf("the hub ended with exit code %d:\n%s", exitCode, hub.Logs(test))
				}
			}
		})
	}
}

// Spec m2/hub-image, "Fixed for good": where the hub isn't let into a folder or a file, it
// says so with the number of its user, which is what the machine needs to know.
func TestHubNamesItsUserForFoldersOfOthers(test *testing.T) {
	test.Parallel()
	const wantUser = "the hub runs as the user with the number " + packagedUserID
	machine := newHubMachine(test)
	dataFolder, keyFolder := machine.newFolder(test, "data", packagedUserID, packagedDataFolder), machine.newFolder(test, "key", packagedUserID, packagedKeyFolder)
	rootsDataFolder, rootsKeyFolder := machine.newFolder(test, "roots-data", "root", packagedDataFolder), machine.newFolder(test, "roots-key", "root", packagedKeyFolder)
	filledFolder := machine.newFolder(test, "filled", packagedUserID, packagedDataFolder)
	machine.writeFile(test, "filled/elohim.db", "root", "")
	machine.writeFile(test, "secret", "root", newMasterKeyLine())
	// As after "sudo mkdir": the hub can look into the folder, but not write to it.
	machine.workshop.MustRun(test, "chmod", "0755", machineFolder+"/roots-key")
	for _, testCase := range []struct {
		name         string
		mountOptions []string
		wantPath     string
	}{
		{"the data folder", []string{rootsDataFolder, keyFolder}, packagedDataFolder},
		{"the key's folder", []string{dataFolder, rootsKeyFolder}, packagedKeyFolder},
		{"a database", []string{filledFolder, keyFolder}, packagedDataFolder + "/elohim.db"},
		{"the key file", []string{dataFolder, fmt.Sprintf("--volume=%s/secret:%s:ro", machine.machineVolume.Folder, packagedMasterKeyFile)}, packagedMasterKeyFile},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			checkRefuses(test, machine.startHub(test, testCase.mountOptions...), testCase.wantPath, wantUser)
		})
	}
	// Only the empty file with the lock on the data folder: a restore that was interrupted can
	// change the master key, so that is checked with the lock (m2/backup).
	if files := machine.workshop.MustRun(test, "find", machineFolder+"/data", machineFolder+"/key", machineFolder+"/roots-key", "-type", "f", "-not", "-name", "hub.lock"); files != "" {
		test.Errorf("a hub that refused to start left files behind:\n%s", files)
	}
}
