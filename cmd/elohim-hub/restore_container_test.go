//go:build integration

package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/accounts/accountstest"
	"elohim/internal/shared/containertest"
)

// composeFileWithBackups returns the compose file of the older release with the line for the
// backups taken out of its comments.
func composeFileWithBackups(test *testing.T, releases hubReleases) string {
	test.Helper()
	composeFile := releases.composeFile(test, olderVersion)
	commentedLine := commentedBackupLinePattern.FindString(composeFile)
	if commentedLine == "" {
		test.Fatalf("the compose file's comments have no line for the backups:\n%s", composeFile)
	}
	return replaceOnce(test, composeFile, commentedLine, strings.Replace(commentedLine, "# ", "", 1))
}

// checkSays fails the test unless commandLine ends as wanted and says all of wantTexts. It returns
// what it says.
func (host hubHost) checkSays(test *testing.T, commandLine string, wantSuccess bool, wantTexts ...string) string {
	test.Helper()
	result := host.run(test, commandLine)
	said := singleSpaced(result.Output)
	if (result.ExitCode == 0) != wantSuccess {
		test.Errorf("%s: exit code %d, want success: %t, and it says\n%s", commandLine, result.ExitCode, wantSuccess, result.Output)
	}
	for _, want := range wantTexts {
		if !strings.Contains(said, want) {
			test.Errorf("%s says\n%s\nwant %q in it", commandLine, result.Output, want)
		}
	}
	return said
}

// becomeNewMachine takes the hub's container and volumes away, which leaves the backups.
func (host hubHost) becomeNewMachine(test *testing.T) {
	test.Helper()
	host.mustRun(test, "docker compose down --volumes")
	if volumeNames := host.volumeNames(test); volumeNames != "" {
		test.Fatalf("the machine still has the volumes %s", volumeNames)
	}
}

// restoreFromPage restores a backup with the API. The hub is back by itself, in the same process of the
// same container, with the certificate of the backup and without a session (AC-13).
func (host hubHost) restoreFromPage(test *testing.T, appKey, backupName, wantFingerprint string) {
	test.Helper()
	host.mustRun(test, "docker compose exec elohim-hub elohim-hub tls reset")
	before := host.inspect(test)
	// setUp has used the code of now.
	code := accountstest.AuthenticatorCode(test, appKey, time.Now().Add(30*time.Second))
	host.send(test, http.MethodPost, backupsPath+"/restore", jsonBody(map[string]any{"name": backupName, "code": code}), http.StatusAccepted)
	containertest.WaitUntil(test, containedStartTimeout, "the hub to have the restored data", func() (progress string, isMet bool) {
		response, sendError := host.client.Do(host.newRequest(test, http.MethodGet, stepPath, ""))
		if sendError != nil {
			return sendError.Error(), false
		}
		content, readError := io.ReadAll(response.Body)
		closeError := response.Body.Close()
		return fmt.Sprintf("%s (%v)", content, errors.Join(readError, closeError)), strings.Contains(string(content), `"restored"`)
	})
	if servedFingerprint := host.waitUntilServing(test); servedFingerprint != wantFingerprint {
		test.Errorf("after the restore from the page the hub has the certificate %s, want that of the backup, %s", servedFingerprint, wantFingerprint)
	}
	if after := host.inspect(test); after.ID != before.ID || after.State.ProcessID != before.State.ProcessID || after.State.ProcessID == 0 {
		test.Errorf("the hub ran as the process %d in the container %s, and now as %d in %s", before.State.ProcessID, before.ID, after.State.ProcessID, after.ID)
	}
	host.send(test, http.MethodGet, sessionPath, "", http.StatusUnauthorized)
}

// AC-7, AC-9 and AC-11 of m2/backup, with the image and the compose file: the commands work as the
// command itself gives them. It lists the backups while the hub runs, and restores only once it has
// stopped. On a new machine it takes the master key from standard input and from a terminal, which
// doesn't show it. If the key is a Docker secret, it says which one to put there, and works once
// that is done. After each restore the hub has the certificate of the backup again.
func checkRestore(test *testing.T, releases hubReleases) {
	composeFile := composeFileWithBackups(test, releases)
	host := startHubHost(test, releases, composeFile)
	host.MustRun(test, "install", "-d", "-o", packagedUserID, "-g", packagedUserID, "-m", "0700", machineBackupFolder)
	fingerprint := host.up(test)
	appKey := host.setUp(test, host.logs(test))
	backupName := host.backUp(test)
	host.restoreFromPage(test, appKey, backupName, fingerprint)
	keyLine := host.MustRun(test, "cat", keyVolumeFolder+"/master.key")
	host.mustRun(test, "docker compose exec elohim-hub elohim-hub tls reset")
	const command = "docker compose run --rm elohim-hub restore"
	checkRestored := func(occasion string) {
		test.Helper()
		if servedFingerprint := host.up(test); servedFingerprint != fingerprint {
			test.Errorf("%s, the hub has the certificate %s, want that of the backup, %s", occasion, servedFingerprint, fingerprint)
		}
	}

	host.checkSays(test, command, true, backupName, "docker compose stop docker compose run --rm elohim-hub restore <name>")
	host.checkSays(test, command+" "+backupName, false, "a hub is running with this data folder", "docker compose stop", "Nothing was changed.")
	host.mustRun(test, "docker compose stop")
	host.checkSays(test, command+" "+backupName, true, "The hub's data is now that of the backup "+backupName, command+" replaced-data", "docker compose up -d")
	checkRestored("after a restore in the same place")
	if foreignFiles := host.MustRun(test, "find", dataVolumeFolder, keyVolumeFolder, "!", "-user", packagedUserID); foreignFiles != "" {
		test.Errorf("the hub's user doesn't own %s", foreignFiles)
	}

	host.becomeNewMachine(test)
	host.WriteFile(test, "/root/key.txt", "\n  "+keyLine+"  \r\n")
	host.checkSays(test, strings.Replace(command, "--rm", "--rm -T", 1)+" "+backupName+" < /root/key.txt", true, "The key is read from standard input. With -T, a key that you type is shown.", "docker compose up -d")
	checkRestored("on a new machine, with the key from a file")

	host.becomeNewMachine(test)
	//nolint:gosec // G204: the container and the names are the test's own.
	run := startInTerminal(test, exec.CommandContext(test.Context(), "docker", "exec", "--interactive", "--tty", "--workdir", host.folder, host.ID, "sh", "-c", command+" "+backupName))
	run.waitFor(test, masterKeyPrompt)
	run.write(test, keyLine+"\n")
	endError := run.waitForEnd(test)
	run.waitFor(test, "docker compose up -d")
	_, key, _ := strings.Cut(keyLine, ":")
	if shown := run.shown.String(); endError != nil || strings.Contains(shown, key[:10]) {
		test.Errorf("the command ends with %v, want success, and the terminal shows the key: %t", endError, strings.Contains(shown, key[:10]))
	}
	checkRestored("on a new machine, with the key typed in")

	host.becomeNewMachine(test)
	guide := readInstallationGuide(test)
	// The line for the backups is the last of the volumes, and the secret's lines end these.
	commentedLine := commentedBackupLinePattern.FindString(releases.composeFile(test, olderVersion))
	backupLine := strings.Replace(commentedLine, "# ", "", 1)
	secretComposeFile := replaceOnce(test, replaceOnce(test, composeFile, backupLine, ""), guide.keyVolumeLines, backupLine+guide.keySecretLines)
	host.writeComposeFile(test, secretComposeFile+guide.secretFileLines)
	host.mustRun(test, guide.makeMasterKey)
	host.checkSays(test, command+" "+backupName, false, "put the master key with the ID ", "Put that key into the file that is mounted there", "Nothing was changed.")
	const mountedKeyFile = "/etc/elohim-hub/master.key"
	host.WriteFile(test, mountedKeyFile, keyLine+"\n")
	host.MustRun(test, "chown", packagedOwner, mountedKeyFile)
	host.MustRun(test, "chmod", "0400", mountedKeyFile)
	host.checkSays(test, command+" "+backupName, true, "The hub's data is now that of the backup")
	checkRestored("with the key as a secret")
}
