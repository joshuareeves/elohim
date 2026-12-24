//go:build integration

package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"elohim/internal/hub/database"
	"elohim/internal/hub/database/databasetest"
	"elohim/internal/shared/containertest"
)

// Integration tests for spec m2/hub-image: the hub in a container that is set up as its
// own will be, with real volumes. The hub's own image has tests of its own.

const (
	// packagedUserID is the number of the user and the group that the hub's image sets.
	packagedUserID        = "10443"
	packagedDataFolder    = "/var/lib/elohim-hub"
	packagedKeyFolder     = "/var/lib/elohim-hub-key"
	packagedMasterKeyFile = packagedKeyFolder + "/master.key"
	// packagedLogFile is in the memory that Docker gives each container, the only place
	// besides the volumes that the hub can write to there. SQLite doesn't look there for
	// a folder for its temporary files.
	packagedLogFile = "/dev/shm/hub.log"
)

// hubMachine has what the containers of a test share: a volume with the hub's program,
// and a workshop, a container in which root prepares the other volumes and looks into
// them.
type hubMachine struct {
	image, programVolume string
	// machineVolume stands in for the disk of the machine. The workshop has it at
	// machineFolder.
	machineVolume containertest.Volume
	workshop      containertest.Container
}

const machineFolder = "/machine"

func newHubMachine(test *testing.T) hubMachine {
	test.Helper()
	image, programVolume, machineVolume := containertest.BuildDebianImage(test), containertest.NewVolume(test), containertest.NewVolume(test)
	workshop := containertest.Start(test, "--init", "--network", "none",
		"--volume", fmt.Sprintf("%s:%s", programVolume.Name, filepath.Dir(hubProgram)), "--volume", fmt.Sprintf("%s:%s", machineVolume.Name, machineFolder),
		image, "sleep", "infinity")
	workshop.WriteFile(test, hubProgram, buildHub(test))
	workshop.MustRun(test, "chmod", "0755", hubProgram)
	return hubMachine{image: image, programVolume: programVolume.Name, machineVolume: machineVolume, workshop: workshop}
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

// newVolume creates a volume with a name for the hub's user, and returns the option of
// docker create that mounts it at point.
func (machine hubMachine) newVolume(test *testing.T, point string) (mountOption string) {
	test.Helper()
	volume := containertest.NewVolume(test)
	mountOption = fmt.Sprintf("--volume=%s:%s", volume.Name, point)
	owner := containertest.Start(test, "--init", "--network", "none", mountOption, machine.image, "sleep", "infinity")
	owner.MustRun(test, "chown", fmt.Sprintf("%s:%s", packagedUserID, packagedUserID), point)
	owner.MustRun(test, "chmod", "0700", point)
	return mountOption
}

// startContainer starts a container for a hub, with a read-only file system and no
// rights, and mountOptions for its volumes. The hub doesn't run in it yet.
func (machine hubMachine) startContainer(test *testing.T, mountOptions ...string) containedHub {
	test.Helper()
	arguments := append([]string{
		"--init", "--network", "none", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--user", fmt.Sprintf("%s:%s", packagedUserID, packagedUserID),
		"--env", "ELOHIM_PACKAGING=container", "--env", "ELOHIM_DATA_DIR=" + packagedDataFolder, "--env", "ELOHIM_MASTER_KEY_FILE=" + packagedMasterKeyFile,
		"--env", "ELOHIM_LISTEN=:8443", "--volume", fmt.Sprintf("%s:%s:ro", machine.programVolume, filepath.Dir(hubProgram)),
	}, mountOptions...)
	return containedHub{container: containertest.Start(test, append(arguments, machine.image, "sleep", "infinity")...)}
}

// startPackaged runs the hub in the background, waits until it serves, and returns its
// process ID and what it has logged.
func (hub containedHub) startPackaged(test *testing.T) (processID, logs string) {
	test.Helper()
	processID = hub.container.MustRun(test, "sh", "-c", `"$0" >"$1" 2>&1 & echo "$!"`, hubProgram, packagedLogFile)
	containertest.WaitUntil(test, containedStartTimeout, "the hub to serve", func() (progress string, isMet bool) {
		logs = hub.container.MustRun(test, "cat", packagedLogFile)
		return logs, strings.Contains(logs, `"msg":"hub started`)
	})
	return processID, logs
}

// checkRefuses fails the test unless the hub refuses to start with an error that has all
// of wantParts, as the only line that it logs.
func (hub containedHub) checkRefuses(test *testing.T, wantParts ...string) {
	test.Helper()
	// It has a time limit, in case that the hub starts after all.
	result := hub.container.Run(test, containertest.Command{Arguments: []string{"timeout", "20", hubProgram}, User: packagedUserID})
	if result.ExitCode != 1 || strings.Count(strings.TrimSpace(result.Output), "\n") != 0 {
		test.Errorf("the hub ended with exit code %d, want 1 and one line:\n%s", result.ExitCode, result.Output)
	}
	for _, wantPart := range wantParts {
		if !strings.Contains(result.Output, wantPart) {
			test.Errorf("the refusal doesn't have %q:\n%s", wantPart, result.Output)
		}
	}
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
			machine.startContainer(test, testCase.mountOptions...).checkRefuses(test, testCase.wantParts...)
			if files := machine.workshop.MustRun(test, "find", machineFolder, "-mindepth", "2"); files != "" {
				test.Errorf("the hub created something before it refused:\n%s", files)
			}
		})
	}
}

// AC-6, AC-7, AC-10, AC-12: with a volume each for its data and its master key, the hub
// starts in a container in which it can write to nothing else, and starts again in
// another one with the same data. The commands beside it work there too. Its log has the
// certificate's fingerprint, but never the container's ID. Once the line for the data
// names another volume, it refuses, and creates nothing there.
func TestHubInAContainerWithAVolumeEach(test *testing.T) {
	machine := newHubMachine(test)
	dataVolume, keyVolume := machine.newVolume(test, packagedDataFolder), machine.newVolume(test, packagedKeyFolder)
	hub := machine.startContainer(test, dataVolume, keyVolume)
	processID, logs := hub.startPackaged(test)
	checkLogs := func(logs string) {
		test.Helper()
		if hostName := hub.container.MustRun(test, "hostname"); len(hostName) < 12 || strings.Contains(logs, hostName) || strings.Contains(logs, `"url"`) {
			test.Errorf("the log has the container's ID %s or an address to open:\n%s", hostName, logs)
		}
		if !strings.Contains(logs, `"msg":"hub started; in a browser, open https:// and the address of the machine that the hub's container runs on"`) || !strings.Contains(logs, hub.servedFingerprint(test)) {
			test.Errorf("the log doesn't say to open the machine's address, or lacks the fingerprint:\n%s", logs)
		}
	}
	checkLogs(logs)
	firstFingerprint := hub.servedFingerprint(test)

	for _, commandArguments := range [][]string{{"login", "allow", "192.0.2.7"}, {"tls", "reset"}} {
		result := hub.container.Run(test, containertest.Command{Arguments: append([]string{hubProgram}, commandArguments...)})
		if result.ExitCode != 0 {
			test.Errorf("%s ended with exit code %d:\n%s", strings.Join(commandArguments, " "), result.ExitCode, result.Output)
		}
	}
	hub.end(test, processID, "TERM")
	if files := hub.container.MustRun(test, "find", packagedDataFolder, "-name", "*-wal"); files != "" {
		test.Errorf("the hub left %s behind", files)
	}

	hub = machine.startContainer(test, dataVolume, keyVolume)
	processID, logs = hub.startPackaged(test)
	checkLogs(logs)
	if strings.Contains(logs, "generated a new master key") || hub.servedFingerprint(test) == firstFingerprint {
		test.Errorf("the hub in the second container doesn't go on with the data of the first and its reset certificate:\n%s", logs)
	}
	hub.end(test, processID, "TERM")

	machine.startContainer(test, machine.newFolder(test, "other", packagedUserID, packagedDataFolder), keyVolume).
		checkRefuses(test, "there is a master key", "the data folder is probably the wrong one", packagedDataFolder)
	if files := machine.workshop.MustRun(test, "find", machineFolder, "-mindepth", "2"); files != "" {
		test.Errorf("the hub created something before it refused:\n%s", files)
	}
}

// AC-7, AC-10: a folder of the machine does instead of the data's volume. A master key file
// that is itself mounted, as Docker mounts a secret, needs no volume for its folder, and
// the first start with it isn't taken for a wrong data folder. It may also be in memory, as
// Swarm's secrets are.
func TestHubInAContainerWithAFolderAndAMountedKeyFile(test *testing.T) {
	machine := newHubMachine(test)
	machine.writeFile(test, "secret", packagedUserID, newMasterKeyLine())
	memoryVolume := containertest.NewVolume(test, "--opt", "type=tmpfs", "--opt", "device=tmpfs")
	memoryHolder := containertest.Start(test, "--init", "--network", "none", "--volume", fmt.Sprintf("%s:/memory", memoryVolume.Name), machine.image, "sleep", "infinity")
	memoryHolder.WriteFile(test, "/memory/secret", newMasterKeyLine())
	memoryHolder.MustRun(test, "chmod", "0400", "/memory/secret")
	memoryHolder.MustRun(test, "chown", packagedUserID, "/memory/secret")
	for _, testCase := range []struct{ name, secretFolder, wantFileSystem string }{
		{"disk", machine.machineVolume.Folder, ""},
		{"memory", memoryVolume.Folder, "tmpfs"},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			dataFolder := machine.newFolder(test, "data-"+testCase.name, packagedUserID, packagedDataFolder)
			keyFile := fmt.Sprintf("--volume=%s:%s:ro", filepath.Join(testCase.secretFolder, "secret"), packagedMasterKeyFile)
			for startIndex, wantWarning := range []bool{true, false} {
				hub := machine.startContainer(test, dataFolder, keyFile)
				fileSystem := hub.container.MustRun(test, "stat", "--file-system", "--format", "%T", packagedMasterKeyFile)
				if testCase.wantFileSystem != "" && fileSystem != testCase.wantFileSystem {
					test.Fatalf("the key file is on %s, want %s", fileSystem, testCase.wantFileSystem)
				}
				processID, logs := hub.startPackaged(test)
				if isWarned := strings.Contains(logs, "there is a master key but no main database"); isWarned != wantWarning {
					test.Errorf("start %d: warned about an empty hub: %t, want %t; logs:\n%s", startIndex+1, isWarned, wantWarning, logs)
				}
				if strings.Contains(logs, "gives away the hub's secrets") {
					test.Errorf("start %d warned about a key beside the data folder as if it were in it:\n%s", startIndex+1, logs)
				}
				hub.end(test, processID, "TERM")
			}
		})
	}
}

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

// checkNoTemporaryFolder fails the test if the hub's user can write to a folder where
// SQLite looks for a place for its temporary files by itself.
func (hub containedHub) checkNoTemporaryFolder(test *testing.T) {
	test.Helper()
	for _, folder := range []string{"/var/tmp", "/usr/tmp", "/tmp", "/"} {
		if result := hub.container.Run(test, containertest.Command{Arguments: []string{"test", "-w", folder}, User: packagedUserID}); result.ExitCode != 1 {
			test.Fatalf("the hub's user can write to %s, where SQLite looks too", folder)
		}
	}
}

// AC-6 and the ruling on temporary files: where only the volumes can be written to, a new
// version migrates and takes its snapshot, and "login reset-password" works, also when
// SQLite needs a temporary file for that.
func TestHubKeepsTemporaryFilesInItsDataFolder(test *testing.T) {
	machine := newHubMachine(test)
	olderFolder, keyFolder := machine.newFolder(test, "older", packagedUserID, packagedDataFolder), machine.newFolder(test, "key", packagedUserID, packagedKeyFolder)
	machine.writeFile(test, "older/elohim.db", packagedUserID, databaseWithSessions(test, databasetest.MigrationsBefore(test, database.MainMigrations(), "00018")))
	hub := machine.startContainer(test, olderFolder, keyFolder)
	hub.checkNoTemporaryFolder(test)

	processID, logs := hub.startPackaged(test)

	if !strings.Contains(logs, `"msg":"migrated the main database"`) {
		test.Errorf("the hub migrated nothing:\n%s", logs)
	}
	if snapshots := hub.container.MustRun(test, "ls", packagedDataFolder+"/snapshots"); !strings.HasSuffix(snapshots, "-v17.db") {
		test.Errorf("the snapshots are %q, want one of version 17", snapshots)
	}
	hub.end(test, processID, "TERM")

	// The other databases are those that the hub has just made.
	machine.writeFile(test, "older/elohim.db", packagedUserID, databaseWithSessions(test, database.MainMigrations()))
	if result := hub.container.Run(test, containertest.Command{Arguments: []string{hubProgram, "login", "reset-password", "admin"}}); result.ExitCode != 0 {
		test.Errorf("login reset-password ended with exit code %d:\n%s", result.ExitCode, result.Output)
	}
}

// Spec m2/hub-image, "Fixed for good": where the hub isn't let into a folder or a file, it
// says so with the number of its user, which is what the machine needs to know.
func TestHubNamesItsUserForFoldersOfOthers(test *testing.T) {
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
			hub := machine.startContainer(test, testCase.mountOptions...)
			result := hub.container.Run(test, containertest.Command{Arguments: []string{"timeout", "20", hubProgram}, User: packagedUserID})
			if result.ExitCode != 1 || !strings.Contains(result.Output, testCase.wantPath) || !strings.Contains(result.Output, wantUser) {
				test.Errorf("exit code %d, want 1 and an error that names %s and the hub's user:\n%s", result.ExitCode, testCase.wantPath, result.Output)
			}
		})
	}
	if files := machine.workshop.MustRun(test, "find", machineFolder+"/data", machineFolder+"/key", machineFolder+"/roots-key", "-type", "f"); files != "" {
		test.Errorf("a hub that refused to start left files behind:\n%s", files)
	}
}
