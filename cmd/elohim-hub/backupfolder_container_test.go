//go:build integration

package main

import (
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"elohim/internal/shared/containertest"
)

// Integration tests for spec m2/backup, ACs 1, 2 and 6: the folder of the backups with the line
// from the compose file's comment and real mounts, as the API shows it to the page.

const (
	// backupMountFolder is the folder of the machine that the compose file's line mounts, and
	// machineBackupFolder the one in it that has the backups.
	backupMountFolder   = "/mnt/elohim"
	machineBackupFolder = backupMountFolder + "/backups"
)

// commentedBackupLinePattern finds the line for the backups in the compose file's comments.
var commentedBackupLinePattern = regexp.MustCompile(`(?m)^      # - "` + backupMountFolder + `:.*"\n`)

// backupsAnswer is what the hub answers about its backups.
type backupsAnswer struct {
	IsHubInContainer bool
	HubUserID        int `json:"hubUserId"`
	Folder           struct {
		State, Reason, FileSystem         string
		FreeSize                          int64
		IsOnDataDisk, IsPermissionMissing bool
	}
	Backups     []struct{ Name string }
	Current     *struct{ Kind string }
	LastFailure *struct{ Reason string }
}

func (host hubHost) backups(test *testing.T) backupsAnswer {
	test.Helper()
	return decodeAnswer[backupsAnswer](test, host.send(test, http.MethodGet, backupsPath, "", http.StatusOK))
}

// waitForFolder waits until the hub says that its folder for backups has this state, and returns that
// answer.
func (host hubHost) waitForFolder(test *testing.T, occasion, wantState string) (latest backupsAnswer) {
	test.Helper()
	containertest.WaitUntil(test, containedStartTimeout, fmt.Sprintf("%s: the folder to be %q", occasion, wantState), func() (progress string, isMet bool) {
		latest = host.backups(test)
		return fmt.Sprintf("%+v", latest), latest.Folder.State == wantState
	})
	return latest
}

// backUp has the hub make a backup, and returns its name. The first admin is signed in.
func (host hubHost) backUp(test *testing.T) string {
	test.Helper()
	host.send(test, http.MethodPost, backupsPath, "", http.StatusAccepted)
	var latest backupsAnswer
	containertest.WaitUntil(test, containedStartTimeout, "the backup to end", func() (progress string, isMet bool) {
		latest = host.backups(test)
		return fmt.Sprintf("%+v", latest), latest.Current == nil
	})
	if latest.LastFailure != nil || len(latest.Backups) == 0 {
		test.Fatalf("after the backup the hub answers %+v, with the failure %+v", latest, latest.LastFailure)
	}
	return latest.Backups[0].Name
}

// AC-1, AC-2: with the line from the compose file's comment, the hub starts while its folder
// for backups is missing, and never creates it. Each state is seen as it is, also a share or a
// disk that is mounted later, that is gone and that comes back, all without a restart. The
// hub's user can back up into it, with the rights that the compose file leaves. The warning is
// there for the disk of the hub's data only. The next start deletes the hub's own partial file,
// and not another hub's. Without the line, there is no folder.
func checkBackupFolder(test *testing.T, releases hubReleases) {
	host := startHubHost(test, releases, composeFileWithBackups(test, releases))
	host.up(test)
	host.setUp(test, host.logs(test))

	if answer := host.waitForFolder(test, "after the first start", "missing"); !answer.IsHubInContainer || strconv.Itoa(answer.HubUserID) != packagedUserID {
		test.Errorf("the hub answers %+v, want that it runs in its container as the user %s", answer, packagedUserID)
	}
	if files := host.MustRun(test, "ls", "-A", backupMountFolder); files != "" {
		test.Errorf("the hub or Docker has created %q", files)
	}
	// As the user page has it for the folder in the place of a share.
	host.MustRun(test, "mkdir", machineBackupFolder)
	if answer := host.waitForFolder(test, "with a folder of root's", "readOnly"); !answer.Folder.IsPermissionMissing || !strings.Contains(answer.Folder.Reason, "permission denied") {
		test.Errorf("the folder is %+v, want that the right is missing", answer.Folder)
	}

	// Memory stands in for a share: it's on no disk.
	host.MustRun(test, "mount", "-t", "tmpfs", "-o", "size=64m,mode=0700,uid="+packagedUserID+",gid="+packagedUserID, "share", machineBackupFolder)
	const megabyte = 1 << 20
	if answer := host.waitForFolder(test, "with a share", "writable"); answer.Folder.FileSystem != "tmpfs" || answer.Folder.IsOnDataDisk || answer.Folder.FreeSize > 64*megabyte || answer.Folder.FreeSize < 32*megabyte {
		test.Errorf("the folder is %+v, want 64 MB of tmpfs without a warning", answer.Folder)
	}
	host.MustRun(test, "umount", machineBackupFolder)
	host.waitForFolder(test, "without the share", "readOnly")

	host.mountDisk(test)
	host.MustRun(test, "install", "-d", "-o", packagedUserID, "-g", packagedUserID, "-m", "0700", diskFolder+"/backups")
	host.MustRun(test, "mount", "--bind", diskFolder+"/backups", machineBackupFolder)
	if answer := host.waitForFolder(test, "with a folder on the disk of the hub's data", "writable"); !answer.Folder.IsOnDataDisk || answer.Folder.FileSystem == "" {
		test.Errorf("the folder is %+v, want a warning and the kind of the file system", answer.Folder)
	}
	backupName := host.backUp(test)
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
	host.waitForFolder(test, "without the disk", "readOnly")
	host.MustRun(test, "mount", "--bind", diskFolder+"/backups", machineBackupFolder)
	if answer := host.waitForFolder(test, "with the disk back", "writable"); len(answer.Backups) != 1 || answer.Backups[0].Name != backupName {
		test.Errorf("the list has %q, want %s", answer.Backups, backupName)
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

	host.writeComposeFile(test, releases.composeFile(test, olderVersion))
	host.up(test)
	host.waitForFolder(test, "without the line", "notSetUp")
}
