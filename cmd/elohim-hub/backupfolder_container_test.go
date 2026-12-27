//go:build integration

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"elohim/internal/shared/containertest"
)

// Integration tests for spec m2/backup, ACs 1 and 2: the folder of the backups with the line
// from the compose file's comment and real mounts. What the hub sees of it is shown by a
// program of the tests, which runs in the hub's container (internal/hub/backup/backupprobe).

const (
	// probeProgram is where the machine has that program.
	probeProgram = "/srv/backupprobe"
	// backupMountFolder is the folder of the machine that the compose file's line mounts, and
	// machineBackupFolder the one in it that has the backups.
	backupMountFolder   = "/mnt/elohim"
	machineBackupFolder = backupMountFolder + "/backups"
)

// commentedBackupLinePattern finds the line for the backups in the compose file's comments.
var commentedBackupLinePattern = regexp.MustCompile(`(?m)^      # - "` + backupMountFolder + `:.*"\n`)

// folderReport is what the probe shows of the folder.
type folderReport struct {
	State, Reason, FileSystem string
	FreeSize                  int64
	IsOnDataDisk              bool
	BackupNames               []string
}

// startBackupProbe starts a container like the hub's, by the compose file, with the probe in
// place of the hub. It returns what gives its latest report.
func (host hubHost) startBackupProbe(test *testing.T) (latestReport func() folderReport) {
	test.Helper()
	containerID := host.mustRun(test, fmt.Sprintf("docker compose run --detach --volume %[1]s:%[1]s:ro --entrypoint %[1]s elohim-hub look 2>/dev/null", probeProgram))
	return func() (latest folderReport) {
		test.Helper()
		lines := strings.Split(host.MustRun(test, "docker", "logs", "--tail", "1", containerID), "\n")
		if line := lines[len(lines)-1]; line != "" {
			if decodeError := json.Unmarshal([]byte(line), &latest); decodeError != nil {
				test.Fatalf("the probe says %q: %v", line, decodeError)
			}
		}
		return latest
	}
}

// waitForFolder waits until the probe shows a state of the folder, and returns that report.
func waitForFolder(test *testing.T, latestReport func() folderReport, occasion, wantState string) (latest folderReport) {
	test.Helper()
	containertest.WaitUntil(test, containedStartTimeout, fmt.Sprintf("%s: the folder to be %q", occasion, wantState), func() (progress string, isMet bool) {
		latest = latestReport()
		return fmt.Sprintf("%+v", latest), latest.State == wantState
	})
	return latest
}

// buildBackupProbe builds the probe, and returns its content.
func buildBackupProbe(test *testing.T) string {
	test.Helper()
	path := filepath.Join(test.TempDir(), "backupprobe")
	//nolint:gosec // G204: the path is the test's own.
	build := exec.CommandContext(test.Context(), "go", "build", "-tags", "integration", "-o", path, "elohim/internal/hub/backup/backupprobe")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", fmt.Sprintf("GOARCH=%s", runtime.GOARCH))
	if output, buildError := build.CombinedOutput(); buildError != nil {
		test.Fatalf("building the probe: %v\n%s", buildError, output)
	}
	content, readError := os.ReadFile(filepath.Clean(path))
	if readError != nil {
		test.Fatal(readError)
	}
	return string(content)
}

// AC-1, AC-2: with the line from the compose file's comment, the hub starts while its folder
// for backups is missing, and never creates it. Each state is seen as it is, also a share or a
// disk that is mounted later, that is gone and that comes back, all without a restart. The
// hub's user can back up into it, with the rights that the compose file leaves. The warning is
// there for the disk of the hub's data only. The next start deletes the hub's own partial file,
// and not another hub's. Without the line, there is no folder.
func checkBackupFolder(test *testing.T, releases hubReleases) {
	originalFile := releases.composeFile(test, olderVersion)
	commentedLine := commentedBackupLinePattern.FindString(originalFile)
	if commentedLine == "" {
		test.Fatalf("the compose file's comments have no line for the backups:\n%s", originalFile)
	}
	composeFile := replaceOnce(test, originalFile, commentedLine, strings.Replace(commentedLine, "# ", "", 1))
	host := startHubHost(test, releases, composeFile)
	host.WriteFile(test, probeProgram, buildBackupProbe(test))
	host.MustRun(test, "chmod", "0755", probeProgram)
	host.up(test)
	latestReport := host.startBackupProbe(test)

	waitForFolder(test, latestReport, "after the first start", "missing")
	if files := host.MustRun(test, "ls", "-A", backupMountFolder); files != "" {
		test.Errorf("the hub or Docker has created %q", files)
	}
	// As the user page has it for the folder in the place of a share.
	host.MustRun(test, "mkdir", machineBackupFolder)
	if report := waitForFolder(test, latestReport, "with a folder of root's", "can only be read"); !strings.Contains(report.Reason, "permission denied") {
		test.Errorf("the reason is %q, want the missing right", report.Reason)
	}

	// Memory stands in for a share: it's on no disk.
	host.MustRun(test, "mount", "-t", "tmpfs", "-o", "size=64m,mode=0700,uid="+packagedUserID+",gid="+packagedUserID, "share", machineBackupFolder)
	const megabyte = 1 << 20
	if report := waitForFolder(test, latestReport, "with a share", "usable"); report.FileSystem != "tmpfs" || report.IsOnDataDisk || report.FreeSize > 64*megabyte || report.FreeSize < 32*megabyte {
		test.Errorf("the probe says %+v, want 64 MB of tmpfs without a warning", report)
	}
	host.MustRun(test, "umount", machineBackupFolder)
	waitForFolder(test, latestReport, "without the share", "can only be read")

	host.mountDisk(test)
	host.MustRun(test, "install", "-d", "-o", packagedUserID, "-g", packagedUserID, "-m", "0700", diskFolder+"/backups")
	host.MustRun(test, "mount", "--bind", diskFolder+"/backups", machineBackupFolder)
	if report := waitForFolder(test, latestReport, "with a folder on the disk of the hub's data", "usable"); !report.IsOnDataDisk || report.FileSystem == "" {
		test.Errorf("the probe says %+v, want a warning and the kind of the file system", report)
	}
	backupName := host.mustRun(test, fmt.Sprintf("docker compose run --rm --volume %[1]s:%[1]s:ro --entrypoint %[1]s elohim-hub backup 2>/dev/null", probeProgram))
	if rights := host.MustRun(test, "stat", "-c", "%n %a %u:%g", machineBackupFolder+"/"+backupName); rights != fmt.Sprintf("%s/%s 600 %s", machineBackupFolder, backupName, packagedOwner) {
		test.Errorf("the backup is %s, want it readable by the hub's user only", rights)
	}
	if entries := host.MustRun(test, "tar", "-tf", machineBackupFolder+"/"+backupName); entries != "manifest.json\nelohim.db\naudit.db\nmetrics.db\nseal" {
		test.Errorf("the backup has %q", entries)
	}
	if copies := host.MustRun(test, "find", dataVolumeFolder, "-name", "*.copies"); copies != "" {
		test.Errorf("the backup leaves %s", copies)
	}

	host.MustRun(test, "umount", machineBackupFolder)
	waitForFolder(test, latestReport, "without the disk", "can only be read")
	host.MustRun(test, "mount", "--bind", diskFolder+"/backups", machineBackupFolder)
	if report := waitForFolder(test, latestReport, "with the disk back", "usable"); !slices.Equal(report.BackupNames, []string{backupName}) {
		test.Errorf("the list has %q, want %s", report.BackupNames, backupName)
	}

	const interruptedName, otherName = "elohim-backup-20260101T000000Z-v0.3.0", "elohim-backup-20260101T000001Z-v0.3.0"
	copiesFolder := dataVolumeFolder + "/" + interruptedName + ".copies"
	host.MustRun(test, "install", "-d", "-o", packagedUserID, "-g", packagedUserID, "-m", "0700", copiesFolder)
	host.writeDataFile(test, interruptedName+".copies/partial-file-created", "")
	host.WriteFile(test, fmt.Sprintf("%s/%s.tar.partial", machineBackupFolder, interruptedName), "a part")
	host.WriteFile(test, fmt.Sprintf("%s/%s.tar.partial", machineBackupFolder, otherName), "a part")
	host.mustRun(test, "docker compose restart")
	host.waitUntilServing(test)
	wantFiles := fmt.Sprintf("%s.tar.partial\n%s", otherName, backupName)
	containertest.WaitUntil(test, containedStartTimeout, "the hub to delete its partial file only", func() (progress string, isMet bool) {
		progress = host.MustRun(test, "ls", machineBackupFolder)
		return progress, progress == wantFiles && host.MustRun(test, "find", dataVolumeFolder, "-name", "*.copies") == ""
	})

	host.writeComposeFile(test, originalFile)
	waitForFolder(test, host.startBackupProbe(test), "without the line", "not set up")
}
