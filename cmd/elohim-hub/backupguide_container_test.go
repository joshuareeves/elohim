//go:build integration

package main

import (
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"testing"

	"elohim/internal/hub/accounts/accountstest"
)

// Integration tests for spec m2/backup, AC 15: the commands and the parts of files in
// docs/backing-up-the-hub.md are read from there and used as they are written, and so are those of
// docs/installing-the-hub.md that it refers to.

const (
	backupGuidePath = "../../docs/backing-up-the-hub.md"
	// exampleBackupName and exampleDiskID stand on the page for the user's own.
	exampleBackupName = "elohim-backup-20261227T150405Z-v0.1.0.tar"
	exampleDiskID     = "0a3407de-014b-458b-b5c1-848e92a327a3"
	mountedKeyFolder  = "/etc/elohim-hub"
)

// untestedBackupCommands are the page's commands that no test can run, each with the reason.
var untestedBackupCommands = map[string]string{
	"Set-NetFirewallRule -Name elohim-agent -RemoteAddress 192.0.2.11\n": "it changes the firewall of a Windows machine, and containers have Linux",
}

// backupGuide is docs/backing-up-the-hub.md.
type backupGuide struct {
	userPage

	// All its code blocks but the untestedBackupCommands, in the page's order.
	enterFolder, makeFolder                            string
	showDisks, diskLine, mountDisk                     string
	linuxShareLine, mountLinuxShare                    string
	makeCredentials, credentials                       string
	windowsShareLine, mountWindowsShare                string
	makeOrdinaryFolder                                 string
	commentedLine, folderLine, startWithFolder         string
	shareRoot                                          string
	listBackups, restoreBackup, startRestored          string
	goBack, deleteReplaced                             string
	stopOldHub, makeKeyFile, putKeyAside, giveBackup   string
	listOnNewMachine, restoreOnNewMachine, startNewHub string
	copyData, startWithMovedData, removeDataVolume     string
	copyKey, startWithSecret, removeKeyVolume          string
	deleteReplacedByHand                               string
}

// readBackupGuide reads the page. It fails the test if the page's code blocks aren't exactly the
// ones that the tests know, so that none goes untested.
func readBackupGuide(test *testing.T) backupGuide {
	test.Helper()
	reader := openUserPage(test, backupGuidePath, untestedBackupCommands)
	next := func(heading, language string) string { return reader.next(test, heading, language) }
	const (
		shell, compose, text                                = "sh", "yaml", "text"
		diskHeading, linuxShareHeading, windowsShareHeading = "Another disk", "An NFS share", "An SMB share"
		lineHeading, restoreHeading                         = "The line in `compose.yaml`", "Restore on the same machine"
		replacedHeading, machineHeading                     = "Go back to the replaced data", "Restore on a new machine"
		moveDataHeading, moveKeyHeading                     = "Move the data to another folder", "Move the master key to a Docker secret"
	)
	// Go calls next in the order in which the calls are written here.
	guide := backupGuide{
		userPage:    reader.userPage,
		enterFolder: next("Backing up the hub", shell), makeFolder: next("Set up the backup folder", shell),
		showDisks: next(diskHeading, shell), diskLine: next(diskHeading, text), mountDisk: next(diskHeading, shell),
		linuxShareLine: next(linuxShareHeading, text), mountLinuxShare: next(linuxShareHeading, shell),
		makeCredentials: next(windowsShareHeading, shell), credentials: next(windowsShareHeading, text),
		windowsShareLine: next(windowsShareHeading, text), mountWindowsShare: next(windowsShareHeading, shell),
		makeOrdinaryFolder: next("An ordinary folder", shell),
		commentedLine:      next(lineHeading, compose), folderLine: next(lineHeading, compose), startWithFolder: next(lineHeading, shell),
		shareRoot:   next(lineHeading, shell),
		listBackups: next(restoreHeading, shell), restoreBackup: next(restoreHeading, shell), startRestored: next(restoreHeading, shell),
		goBack: next(replacedHeading, shell), deleteReplaced: next(replacedHeading, shell),
		stopOldHub: next(machineHeading, shell), makeKeyFile: next(machineHeading, shell), putKeyAside: next(machineHeading, shell), giveBackup: next(machineHeading, shell),
		listOnNewMachine: next(machineHeading, shell), restoreOnNewMachine: next(machineHeading, shell), startNewHub: next(machineHeading, shell),
		copyData: next(moveDataHeading, shell), startWithMovedData: next(moveDataHeading, shell), removeDataVolume: next(moveDataHeading, shell),
		copyKey: next(moveKeyHeading, shell), startWithSecret: next(moveKeyHeading, shell), removeKeyVolume: next(moveKeyHeading, shell),
		deleteReplacedByHand: next("Delete replaced data by hand", shell),
	}
	reader.finish(test)
	return guide
}

// startByGuide starts a machine and goes to the hub's folder, as docs/installing-the-hub.md has it and
// with another page's enterFolder. The hub doesn't run yet.
func startByGuide(test *testing.T, releases hubReleases, enterFolder string, installing installationGuide, composeFile string) hubHost {
	test.Helper()
	host := startHubHost(test, releases, composeFile)
	host.enterFolder(test, installing.makeFolder)
	installationFolder := host.folder
	host.enterFolder(test, enterFolder)
	if host.folder != installationFolder {
		test.Errorf("one page has the hub in %s, the other in %s", installationFolder, host.folder)
	}
	host.writeComposeFile(test, composeFile)
	return host
}

// checkRefused fails the test unless commandLines fail, in this folder of the machine, and leave all
// files in watchedFolder as they were. It returns what they say.
func (host hubHost) checkRefused(test *testing.T, occasion, folder, commandLines, watchedFolder string) string {
	test.Helper()
	listFiles := fmt.Sprintf("find %s ! -type d -exec sha256sum {} + 2>&1 | sort", watchedFolder)
	filesBefore := host.mustRun(test, listFiles)
	host.folder = folder
	result := host.run(test, commandLines)
	if result.ExitCode == 0 {
		test.Errorf("%s, these commands succeed:\n%s\n%s", occasion, commandLines, result.Output)
	}
	if files := host.mustRun(test, listFiles); files != filesBefore {
		test.Errorf("%s, these commands change %s:\n%s\nfrom\n%.2000s\nto\n%.2000s", occasion, watchedFolder, commandLines, filesBefore, files)
	}
	return result.Output
}

// enterMasterKey runs commandLines in a terminal, with this shell, and types the master key once they
// show prompt. It fails the test unless they succeed, and the terminal shows lastWords but not the key.
func (host hubHost) enterMasterKey(test *testing.T, shell, commandLines, prompt, masterKey, lastWords string) {
	test.Helper()
	//nolint:gosec // G204: the container and the names are the test's own.
	run := startInTerminal(test, exec.CommandContext(test.Context(), "docker", "exec", "--interactive", "--tty", "--workdir", host.folder, host.ID, shell, "-c", commandLines))
	run.waitFor(test, prompt)
	run.write(test, masterKey+"\n")
	if endError := run.waitForEnd(test); endError != nil {
		test.Fatalf("%s ends with %v:\n%s", commandLines, endError, run.shown)
	}
	// What the program wrote last may still be on its way when it has ended.
	run.waitFor(test, lastWords)
	if shown := run.shown.String(); strings.Contains(shown, masterKey) {
		test.Errorf("the terminal shows the master key:\n%s", shown)
	}
}

// mountStandIn is what "mount" runs for a disk or a share in place of the real program. It mounts
// memory there. A share for the hub's user belongs to that user already, a new disk to root. For SMB
// it needs the file with the name and the password, and encryption, and goes by the options about the
// owner.
const mountStandIn = `#!/bin/sh
set -eu
kind=${0##*.}
options=
for option in nosuid nodev noexec; do
  case ",$4," in *",$option,"*) options=$options,$option ;; esac
done
case "$kind" in
  ext4) options=$options,mode=0755,uid=0,gid=0 ;;
  nfs) options=$options,mode=0700,uid=10443,gid=10443 ;;
  cifs)
    credentialsFile=$(echo "$4" | sed -n 's/.*credentials=\([^,]*\).*/\1/p')
    [ "$(stat -c '%a %u' "$credentialsFile")" = "600 0" ]
    grep -q '^username=.' "$credentialsFile"
    grep -q '^password=.' "$credentialsFile"
    owner=$(echo ",$4," | sed -n 's/.*,\(uid=[0-9]*,gid=[0-9]*\),file_mode=0600,dir_mode=\(0700\),seal,.*/,\1,mode=\2/p')
    [ -n "$owner" ]
    options=$options$owner
    ;;
esac
exec mount -i -t tmpfs -o "size=64m$options" "$kind-stand-in" "$2"
`

// AC-15, and AC-1 with the page's own commands: with each of the ways to set up the folder, the hub
// backs up into it, without a restart. While nothing is mounted there, the hub can't write to it. The
// lines for /etc/fstab are used as they are, with a stand-in for the disk and for the shares.
func checkBackupGuideFolder(test *testing.T, releases hubReleases) {
	guide, installing := readBackupGuide(test), readInstallationGuide(test)
	composeFile := releases.composeFile(test, olderVersion)
	host := startByGuide(test, releases, guide.enterFolder, installing, composeFile)
	checkComposeFileChanges(test, host, guide, installing, composeFile)

	host.mustRun(test, guide.makeFolder)
	const folderRights = "755 0:0"
	if rights := host.MustRun(test, "stat", "-c", "%a %u:%g", machineBackupFolder); rights != folderRights {
		test.Errorf("the folder has the mode and the owner %s, want %s", rights, folderRights)
	}
	host.writeComposeFile(test, replaceOnce(test, composeFile, guide.commentedLine, guide.folderLine))
	host.MustRun(test, "mount", "--make-private", "/")
	refusal := guide.quote(test, "is not a shared or slave mount")
	if result := host.run(test, guide.startWithFolder); result.ExitCode == 0 || !strings.Contains(result.Output, refusal) {
		test.Errorf("on a machine whose root isn't mounted as shared, Docker ends with %d and says %s, want a failure with %q", result.ExitCode, result.Output, refusal)
	}
	host.mustRun(test, guide.shareRoot+guide.startWithFolder)
	host.waitUntilServing(test)
	host.setUp(test, host.logs(test))
	host.waitForFolder(test, "before anything is mounted", "readOnly")

	for _, kind := range []string{"ext4", "nfs", "cifs"} {
		host.WriteFile(test, "/sbin/mount."+kind, mountStandIn)
		host.MustRun(test, "chmod", "0755", "/sbin/mount."+kind)
	}
	if disks := host.mustRun(test, guide.showDisks); !strings.Contains(disks, guide.quote(test, "UUID")) {
		test.Errorf("the command for the disks shows no UUID:\n%s", disks)
	}
	host.WriteFile(test, "/etc/fstab", guide.diskLine)
	guide.quote(test, "say that the folder is a mountpoint. If it says that it isn't")
	if result := host.run(test, guide.mountDisk); result.ExitCode == 0 || !strings.Contains(result.Output, "is not a mountpoint") {
		test.Errorf("without the disk, the page's commands end with %d and say %s, want a failure that says so", result.ExitCode, result.Output)
	}
	if rights := host.MustRun(test, "stat", "-c", "%a %u:%g", machineBackupFolder); rights != folderRights {
		test.Errorf("without the disk, the folder now has the mode and the owner %s, want %s", rights, folderRights)
	}
	// A device that nothing can read. The stand-in doesn't.
	host.MustRun(test, "mkdir", "-p", "/dev/disk/by-uuid")
	host.MustRun(test, "mknod", "/dev/stand-in", "b", "7", "250")
	host.MustRun(test, "ln", "-s", "/dev/stand-in", "/dev/disk/by-uuid/"+exampleDiskID)
	host.mustRun(test, guide.makeCredentials)
	host.mustRun(test, "cat >/etc/elohim-backup-share\n"+guide.credentials)
	// Whoever repeats the step keeps the password.
	host.mustRun(test, guide.makeCredentials)

	for _, way := range []struct{ name, fstabLine, commands, wantMounted string }{
		{"a disk", guide.diskLine, guide.mountDisk, "ext4-stand-in"},
		{"NFS", guide.linuxShareLine, guide.mountLinuxShare, "nfs-stand-in"},
		{"SMB", guide.windowsShareLine, guide.mountWindowsShare, "cifs-stand-in"},
	} {
		if !strings.Contains(way.fstabLine, "nofail") {
			test.Errorf("without %s, the machine wouldn't start with the line %s", way.name, way.fstabLine)
		}
		host.WriteFile(test, "/etc/fstab", way.fstabLine)
		if output := host.mustRun(test, way.commands); !strings.Contains(output, "is a mountpoint") {
			test.Errorf("%s: the page's commands don't say that the folder is a mountpoint: %s", way.name, output)
		}
		if mounted := host.MustRun(test, "awk", fmt.Sprintf("$2 == %q { print $1 }", machineBackupFolder), "/proc/mounts"); mounted != way.wantMounted {
			test.Errorf("%s: %q is mounted, want %s", way.name, mounted, way.wantMounted)
		}
		mountOptions := map[string]struct{}{}
		for option := range strings.SplitSeq(host.MustRun(test, "awk", fmt.Sprintf("$2 == %q { print $4 }", machineBackupFolder), "/proc/mounts"), ",") {
			mountOptions[option] = struct{}{}
		}
		for _, want := range []string{"nosuid", "nodev", "noexec"} {
			if _, isMountedWith := mountOptions[want]; !isMountedWith {
				test.Errorf("%s is mounted with the options %v, want %s among them", way.name, mountOptions, want)
			}
		}
		if rights := host.MustRun(test, "stat", "-c", "%a %u:%g", machineBackupFolder); rights != "700 "+packagedOwner {
			test.Errorf("%s: the folder has the mode and the owner %s, want 700 %s", way.name, rights, packagedOwner)
		}
		host.waitForFolder(test, way.name, "writable")
		backupName := host.backUp(test)
		host.MustRun(test, "test", "-f", machineBackupFolder+"/"+backupName)
		host.MustRun(test, "umount", machineBackupFolder)
		host.waitForFolder(test, "without "+way.name, "readOnly")
	}

	host.mustRun(test, guide.makeOrdinaryFolder)
	host.waitForFolder(test, "an ordinary folder", "writable")
	host.backUp(test)
}

// checkComposeFileChanges fails the test unless Compose accepts the compose file with all the changes
// that the two pages have, whatever their order. The line for the backups can also be missing from
// the file, as from that of v0.1.0-alpha.1.
func checkComposeFileChanges(test *testing.T, host hubHost, guide backupGuide, installing installationGuide, composeFile string) {
	test.Helper()
	volumesLine := strings.Trim(guide.quote(test, "`    volumes:`"), "`") + "\n"
	uncomment := func(file string) string { return replaceOnce(test, file, guide.commentedLine, guide.folderLine) }
	insert := func(file string) string { return replaceOnce(test, file, volumesLine, volumesLine+guide.folderLine) }
	moveData := func(file string) string {
		return replaceOnce(test, file, installing.dataVolumeLines, installing.dataFolderLines)
	}
	useSecret := func(file string) string {
		return replaceOnce(test, file, installing.keyVolumeLines, installing.keySecretLines) + installing.secretFileLines
	}
	olderFile := replaceOnce(test, composeFile, guide.commentedLine, "")
	for _, testCase := range []struct {
		name    string
		file    string
		changes []func(file string) string
	}{
		{"the backups, then the secret", composeFile, []func(string) string{uncomment, useSecret}},
		{"the secret, then the backups", composeFile, []func(string) string{useSecret, uncomment}},
		{"the data, the secret, then the backups", composeFile, []func(string) string{moveData, useSecret, uncomment}},
		{"an older file: the backups, then the secret", olderFile, []func(string) string{insert, useSecret}},
		{"an older file: the secret, then the backups", olderFile, []func(string) string{useSecret, insert}},
	} {
		changedFile := testCase.file
		for _, change := range testCase.changes {
			changedFile = change(changedFile)
		}
		host.writeComposeFile(test, changedFile)
		result := host.run(test, "docker compose config")
		for _, want := range []string{"target: /var/lib/elohim-hub-backup\n", "target: /var/lib/elohim-hub-key/master.key\n", "target: /var/lib/elohim-hub\n"} {
			if result.ExitCode != 0 || !strings.Contains(result.Output, want) {
				test.Errorf("%s: Compose ends with %d and says\n%s\nwant %q in it", testCase.name, result.ExitCode, result.Output, want)
			}
		}
	}
	host.writeComposeFile(test, composeFile)
}

// checkSignIn fails the test unless the hub knows its first admin's password.
func (host hubHost) checkSignIn(test *testing.T, occasion string) {
	test.Helper()
	if answer := host.send(test, http.MethodPost, sessionPath, signInBody("admin", accountstest.Password), http.StatusOK); len(answer) == 0 {
		test.Errorf("%s, the hub doesn't ask for the code after the password", occasion)
	}
}

// AC-15: by the page's commands, the hub is restored on its machine, goes back to the replaced data
// and forth, and that data is deleted, also by hand. Then the data moves to another disk, and the
// master key to a Docker secret. On a new machine, the backup and the saved master key bring the hub
// back: with the key typed in, and with the key as a secret.
func checkBackupGuideRestore(test *testing.T, releases hubReleases) {
	guide, installing := readBackupGuide(test), readInstallationGuide(test)
	composeFile := replaceOnce(test, releases.composeFile(test, olderVersion), guide.commentedLine, guide.folderLine)
	host := startByGuide(test, releases, guide.enterFolder, installing, composeFile)
	host.mustRun(test, guide.makeFolder+guide.makeOrdinaryFolder+guide.startWithFolder)
	fingerprint := host.waitUntilServing(test)
	host.setUp(test, host.logs(test))
	backupName := host.backUp(test)
	withName := func(commandLines string) string {
		return replaceOnce(test, commandLines, exampleBackupName, backupName)
	}
	masterKey := host.MustRun(test, "cat", keyVolumeFolder+"/master.key")
	// The certificate tells the data from now from that of the backup.
	laterFingerprint := fingerprintPattern.FindString(host.mustRun(test, installing.resetCertificate))
	host.mustRun(test, installing.useCertificate)
	checkServing := func(occasion, wantFingerprint string) {
		test.Helper()
		if servedFingerprint := host.waitUntilServing(test); servedFingerprint != wantFingerprint {
			test.Errorf("%s, the hub has the certificate %s, want %s", occasion, servedFingerprint, wantFingerprint)
		}
	}
	checkServing("before the restore", laterFingerprint)

	host.checkSays(test, guide.listBackups, true, backupName)
	host.mustRun(test, withName(guide.restoreBackup))
	host.mustRun(test, guide.startRestored)
	checkServing("after the restore", fingerprint)
	host.checkSignIn(test, "after the restore")
	host.mustRun(test, guide.goBack)
	checkServing("with the replaced data", laterFingerprint)
	host.mustRun(test, guide.goBack)
	checkServing("back with the backup's data", fingerprint)
	replacedFolder := dataVolumeFolder + "/replaced-data"
	host.MustRun(test, "test", "-d", replacedFolder)
	host.mustRun(test, guide.deleteReplaced)
	checkServing("without the replaced data", fingerprint)
	host.MustRun(test, "test", "!", "-e", replacedFolder)

	host.mustRun(test, withName(guide.restoreBackup))
	host.WriteFile(test, replacedFolder+"/replaced.json", "damaged")
	host.checkSays(test, guide.listBackups, false, guide.quote(test, "can be neither restored nor deleted by the hub"), "the folder replaced-data")
	host.mustRun(test, guide.deleteReplacedByHand)
	host.MustRun(test, "test", "!", "-e", replacedFolder)
	host.checkSays(test, guide.listBackups, true, backupName)
	host.mustRun(test, withName(guide.restoreBackup))
	host.mustRun(test, guide.startRestored)
	checkServing("after another restore", fingerprint)

	checkRestored := func(occasion string) {
		test.Helper()
		checkServing(occasion, fingerprint)
	}
	movedFile := checkGuideMoves(test, host, guide, installing, composeFile, checkRestored)
	checkGuideNewMachine(test, host, guide, installing, composeFile, movedFile, masterKey, backupName, checkRestored)
}

// checkGuideMoves moves the data and the master key of the running hub, which has replaced data, by the
// page. It returns the compose file for them. checkServing fails the test unless the hub has its data.
func checkGuideMoves(
	test *testing.T, host hubHost, guide backupGuide, installing installationGuide, composeFile string, checkServing func(occasion string),
) (movedFile string) {
	test.Helper()
	const newDataFolder = diskFolder + "/elohim-hub"
	host.mountDisk(test)
	host.mustRun(test, installing.makeDataFolder)
	hostInAgentFolder := host
	hostInAgentFolder.enterFolder(test, installing.makeAgentFolder)
	hostInAgentFolder.writeComposeFile(test, "services:\n  elohim-agent:\n    image: \"example\"\n")
	host.checkRefused(test, "in the agent's folder", hostInAgentFolder.folder, guide.copyData, newDataFolder)
	host.checkRefused(test, "in the agent's folder", hostInAgentFolder.folder, guide.copyKey, "/etc")
	host.mustRun(test, guide.copyData)
	if rights := host.MustRun(test, "stat", "-c", "%a %u:%g", newDataFolder); rights != "700 "+packagedOwner {
		test.Errorf("the new data folder has the mode and the owner %s, want 700 %s", rights, packagedOwner)
	}
	composeFile = replaceOnce(test, composeFile, installing.dataVolumeLines, installing.dataFolderLines)
	host.writeComposeFile(test, composeFile)
	host.mustRun(test, guide.startWithMovedData)
	checkServing("with the data on another disk")
	host.checkSignIn(test, "with the data on another disk")
	host.mustRun(test, "docker compose stop")
	host.checkRefused(test, "after the hub has worked with the new folder", host.folder, guide.copyData, newDataFolder)
	host.mustRun(test, guide.startWithMovedData)
	host.mustRun(test, guide.removeDataVolume)
	host.mustRun(test, "docker compose stop")
	// Without the volume, a wrong command could copy the whole machine, /proc included, and fill the
	// disk of the PC that runs the test. So a stand-in only notes what it was to copy.
	const copyProgram, copyNote = "/usr/local/sbin/cp", "/copied"
	host.WriteFile(test, copyProgram, "#!/bin/sh\necho \"$*\" >"+copyNote+"\nexit 1\n")
	host.MustRun(test, "chmod", "0755", copyProgram)
	if usedProgram := host.mustRun(test, "command -v cp"); usedProgram != copyProgram {
		test.Fatalf("the shell uses %s, want the stand-in %s", usedProgram, copyProgram)
	}
	host.checkRefused(test, "without the volume", host.folder, guide.copyData, diskFolder)
	if copied := host.mustRun(test, "touch "+copyNote+"; cat "+copyNote); copied != "" {
		test.Errorf("without the volume, the page's commands copy %s", copied)
	}
	host.MustRun(test, "rm", copyProgram)
	host.MustRun(test, "mkdir", "/replaced-data")
	host.checkRefused(test, "without the volume", host.folder, guide.deleteReplacedByHand, diskFolder)
	host.MustRun(test, "rmdir", "/replaced-data")
	host.mustRun(test, guide.quote(test, "docker compose up -d"))
	checkServing("started again after commands that failed")
	if volumeNames := host.volumeNames(test); volumeNames != "elohim-hub-key" {
		test.Errorf("the machine has the volumes %q, want only the key's", volumeNames)
	}
	host.MustRun(test, "test", "-f", newDataFolder+"/replaced-data/elohim.db")

	// As after a restore that brought another key.
	const replacedKeyName = "master.key.replaced-0123456789abcdef"
	host.MustRun(test, "cp", "-a", keyVolumeFolder+"/master.key", keyVolumeFolder+"/"+replacedKeyName)
	host.mustRun(test, guide.copyKey)
	composeFile = replaceOnce(test, composeFile, installing.keyVolumeLines, installing.keySecretLines) + installing.secretFileLines
	host.writeComposeFile(test, composeFile)
	host.mustRun(test, guide.startWithSecret)
	checkServing("with the key as a secret")
	host.mustRun(test, guide.removeKeyVolume)
	host.checkRefused(test, "without the volume", host.folder, guide.copyKey, mountedKeyFolder)
	host.mustRun(test, guide.startWithSecret)
	if volumeNames := host.volumeNames(test); volumeNames != "" {
		test.Errorf("the machine still has the volumes %q", volumeNames)
	}
	if files := host.MustRun(test, "ls", mountedKeyFolder); files != "master.key\n"+replacedKeyName {
		test.Errorf("the key's folder has %q, want both keys", files)
	}
	if openFiles := host.MustRun(test, "find", mountedKeyFolder, "-perm", "/077"); openFiles != "" {
		test.Errorf("others can use %s", openFiles)
	}
	host.mustRun(test, "docker compose restart")
	checkServing("after a restart without the old volumes")
	return composeFile
}

// checkGuideNewMachine restores the backup by the page where nothing is left of the hub but the backup:
// first with movedFile, whose data is on another disk and whose master key is a secret, as the machine
// has it, and then with composeFile, which has volumes for both.
func checkGuideNewMachine(
	test *testing.T, host hubHost, guide backupGuide, installing installationGuide,
	composeFile, movedFile, masterKey, backupName string, checkServing func(occasion string),
) {
	test.Helper()
	backupFile := machineBackupFolder + "/" + backupName
	becomeNew := func() {
		test.Helper()
		hostInRootFolder := host
		hostInRootFolder.folder = "/"
		hostInRootFolder.mustRun(test, guide.stopOldHub)
		host.becomeNewMachine(test)
		host.MustRun(test, "rm", "-rf", mountedKeyFolder, diskFolder+"/elohim-hub")
		// As after copying it there.
		host.MustRun(test, "chown", "0:0", backupFile)
		host.mustRun(test, guide.giveBackup)
	}

	becomeNew()
	host.writeComposeFile(test, movedFile)
	host.mustRun(test, installing.makeDataFolder)
	// Whoever has made a new key all the same doesn't lose it, and the pasted one stays secret.
	host.mustRun(test, installing.makeMasterKey)
	newKey := host.mustRun(test, installing.showSecret)
	guide.quote(test, "If they say that the file exists")
	// The shell would show a line that it takes for a command.
	output := host.checkRefused(test, "with a key in the file", host.folder, guide.makeKeyFile+masterKey+"\n", mountedKeyFolder)
	if strings.Contains(output, masterKey) || !strings.Contains(output, "cannot overwrite existing file") {
		test.Errorf("with a key in the file, the page's commands say\n%s\nwant that it exists, and not the pasted key", output)
	}
	host.mustRun(test, guide.putKeyAside)
	keySaved := guide.quote(test, "The key is saved.")
	for _, wrongInput := range []struct{ occasion, text string }{
		{"with Enter alone", "\n"},
		{"with Ctrl+D", ""},
		{"with something else than a key", "docker compose up -d\n"},
	} {
		if said := host.checkRefused(test, wrongInput.occasion, host.folder, guide.makeKeyFile+wrongInput.text, mountedKeyFolder); strings.Contains(said, keySaved) {
			test.Errorf("%s, the page's commands say\n%s", wrongInput.occasion, said)
		}
	}
	// In a shell whose "read" can't hide what is typed.
	host.enterMasterKey(test, "dash", guide.makeKeyFile, "Paste the master key, and press Enter: ", masterKey, keySaved)
	if savedKey := host.MustRun(test, "cat", mountedKeyFolder+"/master.key"); savedKey != masterKey {
		test.Errorf("the file has the key %q, want %q", savedKey, masterKey)
	}
	if keyAside := host.MustRun(test, "cat", mountedKeyFolder+"/master.key.old"); keyAside != newKey {
		test.Errorf("the key that was put aside is %s, want %s", keyAside, newKey)
	}
	if rights := host.MustRun(test, "stat", "-c", "%a %u:%g", mountedKeyFolder+"/master.key"); rights != "400 "+packagedOwner {
		test.Errorf("the master key's file has the mode and the owner %s, want 400 %s", rights, packagedOwner)
	}
	listed := host.checkSays(test, guide.listOnNewMachine, true, backupName)
	neededKey := guide.quote(test, "needs the master key with the ID")
	if strings.Contains(listed, neededKey) {
		test.Errorf("with the key as a secret, the list says\n%s", listed)
	}
	restoreCommand := replaceOnce(test, guide.restoreOnNewMachine, exampleBackupName, backupName)
	host.mustRun(test, restoreCommand)
	host.mustRun(test, guide.startNewHub)
	checkServing("on a new machine, with the key as a secret")

	becomeNew()
	host.writeComposeFile(test, composeFile)
	host.checkSays(test, guide.listOnNewMachine, true, backupName, neededKey)
	host.enterMasterKey(test, "bash", restoreCommand, masterKeyPrompt, masterKey, "docker compose up -d")
	host.mustRun(test, guide.startNewHub)
	checkServing("on a new machine, with the key typed in")
	host.checkSignIn(test, "on a new machine")
}
