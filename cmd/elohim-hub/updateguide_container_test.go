//go:build integration

package main

import (
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/accounts/accountstest"
	"elohim/internal/hub/audit"
	"elohim/internal/shared/containertest"
	"elohim/internal/shared/release"
)

// Integration tests for spec m2/upgrade, ACs 8 and 9: the commands and the lines in
// docs/updating-the-hub.md are read from there and used as they are written.

const (
	updateGuidePath = "../../docs/updating-the-hub.md"
	// exampleSnapshotName stands on the page for the name that the user's log has.
	exampleSnapshotName = "before-update-20261228T091500Z-v0.1.0"
	// restoredAction is what a restore of any data is called in the audit log.
	restoredAction = "backup.restored"
)

// snapshotNamePattern finds the names of the data from before an update of olderVersion.
var snapshotNamePattern = regexp.MustCompile(fmt.Sprintf(`before-update-[0-9]{8}T[0-9]{6}Z-v%s\b`, regexp.QuoteMeta(olderVersion)))

// updateGuide is docs/updating-the-hub.md.
type updateGuide struct {
	userPage

	// All its code blocks, in the page's order.
	enterFolder                      string
	bothImageLines, startNewer       string
	lookAtNewer, removeOldImages     string
	saveLog, startOlder, lookAtOlder string
	restoreOlderData                 string
	latestImageLine, pullLatest      string
}

// readUpdateGuide reads the page. It fails the test if the page's code blocks aren't exactly the ones
// that the tests know, so that none goes untested.
func readUpdateGuide(test *testing.T) updateGuide {
	test.Helper()
	reader := openUserPage(test, updateGuidePath, nil)
	next := func(heading, language string) string { return reader.next(test, heading, language) }
	const (
		shell, compose               = "sh", "yaml"
		updateHeading, checkHeading  = "Update", "Check that it works"
		goBackHeading, latestHeading = "Go back to the version before", "If you don't want to name a version"
	)
	// Go calls next in the order in which the calls are written here.
	guide := updateGuide{
		userPage:       reader.userPage,
		enterFolder:    next("Updating the hub", shell),
		bothImageLines: next(updateHeading, compose), startNewer: next(updateHeading, shell),
		lookAtNewer: next(checkHeading, shell), removeOldImages: next(checkHeading, shell),
		saveLog: next(goBackHeading, shell), startOlder: next(goBackHeading, shell), lookAtOlder: next(goBackHeading, shell),
		restoreOlderData: next(goBackHeading, shell),
		latestImageLine:  next(latestHeading, compose), pullLatest: next(latestHeading, shell),
	}
	reader.finish(test)
	return guide
}

// commentedImageLine returns a line of a compose file for an image as the page turns it off.
func commentedImageLine(line string) string { return strings.Replace(line, "image:", "# image:", 1) }

// addImageLine puts the line of another version above the current one, which becomes a comment.
func (host hubHost) addImageLine(test *testing.T, addedLine, currentLine string) {
	test.Helper()
	host.replaceInComposeFile(test, currentLine, addedLine+commentedImageLine(currentLine))
}

// swapImageLines turns the commented line on, and the current one into a comment.
func (host hubHost) swapImageLines(test *testing.T, commentedLine, currentLine string) {
	test.Helper()
	host.replaceInComposeFile(test, currentLine, commentedImageLine(currentLine))
	host.replaceInComposeFile(test, commentedImageLine(commentedLine), commentedLine)
}

// checkVersion waits until the hub serves, and fails the test unless it's of this version, as Settings
// shows it, and Docker doesn't say that it's restarting.
func (host hubHost) checkVersion(test *testing.T, occasion, lookAtHub, wantVersion string) {
	test.Helper()
	host.waitUntilServing(test)
	if shownText := host.mustRun(test, lookAtHub); strings.Contains(shownText, "Restarting") || !strings.Contains(shownText, fmt.Sprintf(`"version":"v%s"`, wantVersion)) {
		test.Errorf("%s, the page's commands say\n%s\nwant that v%s runs", occasion, shownText, wantVersion)
	}
	releaseStatus := decodeAnswer[struct{ Version string }](test, host.send(test, http.MethodGet, "/api/v1/release", "", http.StatusOK))
	if releaseStatus.Version != "v"+wantVersion {
		test.Errorf("%s, the hub is %s, want v%s", occasion, releaseStatus.Version, wantVersion)
	}
}

// signInAgain signs the first admin in, whose session a restore has ended, with a recovery code: after a
// restore, a code of the app can take up to a minute to work.
func (host hubHost) signInAgain(test *testing.T, recoveryCode string) {
	test.Helper()
	host.waitUntilServing(test)
	host.send(test, http.MethodGet, sessionPath, "", http.StatusUnauthorized)
	host.send(test, http.MethodPost, sessionPath, signInBody("admin", accountstest.Password), http.StatusOK)
	host.send(test, http.MethodPost, stepCodePath, recoveryCodeBody(recoveryCode), http.StatusCreated)
}

// checkMachineNames fails the test unless the hub has exactly the machines with these names, in any order.
func (host hubHost) checkMachineNames(test *testing.T, occasion string, wantNames ...string) {
	test.Helper()
	machines := host.machines(test)
	names := make([]string, 0, len(machines))
	for _, machine := range machines {
		names = append(names, machine.DisplayName)
	}
	slices.Sort(names)
	sortedWantNames := slices.Sorted(slices.Values(wantNames))
	if !slices.Equal(names, sortedWantNames) {
		test.Errorf("%s, the hub has the machines %q, want %q", occasion, names, sortedWantNames)
	}
}

// checkKept fails the test unless laterItems begins with all of earlierItems, and goes on.
func checkKept[TItem any](test *testing.T, description string, earlierItems, laterItems []TItem) {
	test.Helper()
	if len(laterItems) <= len(earlierItems) || !reflect.DeepEqual(laterItems[:len(earlierItems)], earlierItems) {
		test.Errorf("%s: there were\n%v\nand now there are\n%v\nwant the same and more", description, earlierItems, laterItems)
	}
}

// waitForRefusal waits until Docker and the log say what the page has for an older version that can't use
// the data. It returns the name of the data from before the update, which the log's command has and
// namePattern finds.
func (host hubHost) waitForRefusal(test *testing.T, guide updateGuide, namePattern *regexp.Regexp) (snapshotName string) {
	test.Helper()
	wantTexts := []string{guide.quote(test, "Restarting"), guide.quote(test, "the main database has schema version")}
	var shownText string
	containertest.WaitUntil(test, containedStartTimeout, "the older version to refuse the data", func() (progress string, isMet bool) {
		shownText = host.mustRun(test, guide.lookAtOlder)
		return shownText, strings.Contains(shownText, wantTexts[0]) && strings.Contains(shownText, wantTexts[1])
	})
	snapshotName = namePattern.FindString(shownText)
	command := fmt.Sprintf("docker compose run --rm elohim-hub restore %s", snapshotName)
	// The log is JSON, so a quotation mark ends the message.
	if snapshotName == "" || !strings.Contains(shownText, command+`"`) || !strings.Contains(guide.withName(test, snapshotName), command+" &&\n") {
		test.Fatalf("the log doesn't end with the page's command and a name:\n%s", shownText)
	}
	return snapshotName
}

// withName returns the page's commands for going back to the data with this name.
func (guide updateGuide) withName(test *testing.T, snapshotName string) string {
	test.Helper()
	return replaceOnce(test, guide.restoreOlderData, exampleSnapshotName, snapshotName)
}

// AC-8: by the page, a hub is updated, gets changes and goes back: first to a version that can use the
// data, which has lost nothing, and then to one that can't. The newer version still starts after that. The
// older one then has the machines from before the update, the audit log and the history of the whole time,
// and agents of both versions answer it. After that, the hub is updated again, goes back by the command in
// the newer version, and gets the replaced data back.
func checkUpdateGuide(test *testing.T, releases hubReleases) {
	guide, backupPage, installationPage := readUpdateGuide(test), readBackupGuide(test), readInstallationGuide(test)
	const exampleLine = "    image: \"ghcr.io/joshuareeves/elohim-hub:v%s@sha256:...\"\n"
	if wantLines := fmt.Sprintf(exampleLine, "0.2.0") + commentedImageLine(fmt.Sprintf(exampleLine, "0.1.0")); guide.bothImageLines != wantLines {
		test.Fatalf("the page shows the lines\n%s\nwant\n%s", guide.bothImageLines, wantLines)
	}
	lineOf := func(version string) string { return imageLine(test, releases.composeFile(test, version)) }
	olderLine, newerLine, migratedLine := lineOf(olderVersion), lineOf(newerVersion), lineOf(migratedVersion)
	host := startByGuide(test, releases, guide.enterFolder, installationPage, replaceOnce(test, releases.composeFile(test, olderVersion), backupPage.commentedLine, backupPage.folderLine))
	host.mustRun(test, backupPage.makeFolder+backupPage.makeOrdinaryFolder+backupPage.startWithFolder)
	host.waitUntilServing(test)
	startTime := time.Now()
	_, recoveryCodes := host.setUp(test, host.logs(test))

	const ownName, otherName, renamedName, addedName = "Hub's own", "Other", "Renamed", "Added"
	// unusedAddress is one for documentation, where nothing answers.
	const unusedAddress = "192.0.2.50"
	ownCredentials := host.addMachine(test, host.Address, ownName)
	host.startAgent(test, releases.agentComposeFile(test, olderVersion, ownCredentials))
	otherHost := startHubHost(test, releases, "")
	otherCredentials := host.addMachine(test, otherHost.Address, otherName)
	otherComposeFile := releases.agentComposeFile(test, olderVersion, otherCredentials)
	otherHost = otherHost.startAgent(test, otherComposeFile)
	host.waitForAgent(test, "before the update", ownCredentials.MachineID, olderVersion)
	host.waitForAgent(test, "before the update", otherCredentials.MachineID, olderVersion)
	ownHistory := host.waitForSample(test, "before the update", ownCredentials.MachineID, startTime, startTime)
	otherHistory := host.waitForSample(test, "before the update", otherCredentials.MachineID, startTime, startTime)
	// checkHistories fails the test unless both histories have gone on and lost nothing.
	checkHistories := func(occasion string) {
		test.Helper()
		now := time.Now()
		laterOwnHistory := host.waitForSample(test, occasion, ownCredentials.MachineID, startTime, now)
		checkKept(test, occasion+", the history of the hub's own machine", ownHistory, laterOwnHistory)
		laterOtherHistory := host.waitForSample(test, occasion, otherCredentials.MachineID, startTime, now)
		checkKept(test, occasion+", the history of the other machine", otherHistory, laterOtherHistory)
		ownHistory, otherHistory = laterOwnHistory, laterOtherHistory
	}

	// An update that leaves the main database as it is.
	guide.quote(test, "press **Back up now**")
	backupName := host.backUp(test)
	guide.quote(test, "If Docker couldn't download a version, the hub goes on running as it was")
	missingLine := replaceOnce(test, newerLine, releases.digests[newerVersion], "sha256:"+strings.Repeat("0", 64))
	host.addImageLine(test, missingLine, olderLine)
	if result := host.run(test, guide.startNewer); result.ExitCode == 0 {
		test.Errorf("Docker starts an image that isn't there:\n%s", result.Output)
	}
	host.checkVersion(test, "without the newer image", guide.lookAtNewer, olderVersion)
	host.replaceInComposeFile(test, missingLine, newerLine)
	host.mustRun(test, guide.startNewer)
	host.checkVersion(test, "after the first update", guide.lookAtNewer, newerVersion)
	rename := func(machineID, name string) {
		test.Helper()
		host.send(test, http.MethodPatch, machinesPath+"/"+machineID, jsonBody(map[string]any{"displayName": name}), http.StatusOK)
	}
	const newOwnName = "Kept"
	rename(ownCredentials.MachineID, newOwnName)
	host.swapImageLines(test, olderLine, newerLine)
	host.mustRun(test, guide.startOlder)
	host.checkVersion(test, "back without a changed database", guide.lookAtOlder, olderVersion)
	host.checkMachineNames(test, "back without a changed database", newOwnName, otherName)

	// An update that changes it.
	host.addImageLine(test, migratedLine, olderLine)
	host.mustRun(test, guide.startNewer)
	host.checkVersion(test, "after the update", guide.lookAtNewer, migratedVersion)
	host.checkMachineNames(test, "after the update", newOwnName, otherName)
	host.addMachine(test, unusedAddress, addedName)
	rename(otherCredentials.MachineID, renamedName)
	otherHost.replaceInComposeFile(test, imageLine(test, otherComposeFile), imageLine(test, releases.agentComposeFile(test, migratedVersion, otherCredentials)))
	otherHost.mustRun(test, "docker compose up -d")
	checkAgents := func(occasion string) {
		test.Helper()
		host.waitForAgent(test, occasion, ownCredentials.MachineID, olderVersion)
		host.waitForAgent(test, occasion, otherCredentials.MachineID, migratedVersion)
	}
	checkAgents("after the update")
	checkHistories("after the update")

	// The older version refuses the data, and the page's commands bring back the one from before.
	host.mustRun(test, guide.saveLog)
	host.swapImageLines(test, olderLine, migratedLine)
	host.mustRun(test, guide.startOlder)
	host.waitForRefusal(test, guide, snapshotNamePattern)
	guide.quote(test, "put the new line back and start that version again, with `docker compose up -d`. The hub then works as it did before you tried.")
	host.swapImageLines(test, migratedLine, olderLine)
	host.up(test)
	host.checkVersion(test, "in the newer version again", guide.lookAtNewer, migratedVersion)
	host.checkMachineNames(test, "in the newer version again", newOwnName, renamedName, addedName)
	host.swapImageLines(test, olderLine, migratedLine)
	host.mustRun(test, guide.startOlder)
	snapshotName := host.waitForRefusal(test, guide, snapshotNamePattern)
	guide.quote(test, "Only root can read this file.")
	if rights := host.mustRun(test, "stat -c '%a %u:%g' hub-log.txt"); rights != "600 0:0" {
		test.Errorf("the log that the page saves has the mode and the owner %s, want 600 0:0", rights)
	}
	if savedLog := host.mustRun(test, "cat hub-log.txt"); !strings.Contains(savedLog, fmt.Sprintf(`"version":"v%s"`, migratedVersion)) {
		test.Errorf("the log that the page saves isn't the newer version's:\n%s", savedLog)
	}
	host.mustRun(test, "docker compose stop")
	records := host.auditRecords(test)
	countByAction := actionCounts(records)
	for action, wantCount := range map[string]int{"machine.registered": 3, "backup.created": 1, restoredAction: 0} {
		if countByAction[action] != wantCount {
			test.Errorf("before going back, the audit log has %s %d times, want %d", action, countByAction[action], wantCount)
		}
	}
	// checkRecords fails the test unless the audit log has gone on and lost nothing.
	checkRecords := func(occasion string, wantRestoreCount int) {
		test.Helper()
		host.mustRun(test, "docker compose stop")
		laterRecords := host.auditRecords(test)
		checkKept(test, occasion+", the audit log", records, laterRecords)
		if count := actionCounts(laterRecords)[restoredAction]; count != wantRestoreCount {
			test.Errorf("%s, the audit log has %d restores, want %d", occasion, count, wantRestoreCount)
		}
		records = laterRecords
		host.up(test)
	}
	host.mustRun(test, guide.withName(test, snapshotName))
	host.signInAgain(test, recoveryCodes[0])
	host.checkVersion(test, "back", guide.lookAtOlder, olderVersion)
	host.checkMachineNames(test, "back", newOwnName, otherName)
	checkAgents("back")
	checkHistories("back")
	checkRecords("back", 1)

	host.swapImageLines(test, migratedLine, olderLine)
	host.mustRun(test, guide.startNewer)
	host.checkVersion(test, "updated again", guide.lookAtNewer, migratedVersion)
	host.checkMachineNames(test, "updated again", newOwnName, otherName)
	checkAgents("updated again")
	checkHistories("updated again")
	host.addMachine(test, unusedAddress, addedName)
	checkRecords("updated again", 1)

	// The command works in the newer version too, and lists the data from before the latest update.
	host.mustRun(test, "docker compose stop")
	const command = "docker compose run --rm elohim-hub restore"
	latestName := snapshotNamePattern.FindString(host.checkSays(test, guide.quote(test, command), true, "The hub's data from before its updates", backupName))
	if latestName == snapshotName {
		test.Errorf("the command lists %s, want the data from before the second update", latestName)
	}
	host.mustRun(test, command+" "+latestName)
	host.swapImageLines(test, olderLine, migratedLine)
	host.mustRun(test, guide.startOlder)
	host.signInAgain(test, recoveryCodes[1])
	host.checkVersion(test, "back by the newer version", guide.lookAtOlder, olderVersion)
	host.checkMachineNames(test, "back by the newer version", newOwnName, otherName)
	checkRecords("back by the newer version", 2)

	// What was changed since the update comes back with the version that changed it.
	host.swapImageLines(test, migratedLine, olderLine)
	host.mustRun(test, backupPage.goBack)
	host.signInAgain(test, recoveryCodes[2])
	host.checkVersion(test, "with the replaced data", guide.lookAtNewer, migratedVersion)
	host.checkMachineNames(test, "with the replaced data", addedName, newOwnName, otherName)
	host.mustRun(test, guide.removeOldImages)
	for _, component := range []string{release.ComponentHub, release.ComponentAgent} {
		if images := strings.Fields(host.mustRun(test, "docker images --quiet --filter label=elohim.component="+component)); len(images) != 1 {
			test.Errorf("the machine has the %s's images %q, want only the one that runs", component, images)
		}
	}
}

// actionCounts returns how many records each action has.
func actionCounts(records []audit.Record) map[string]int {
	countByAction := map[string]int{}
	for _, record := range records {
		countByAction[record.Action]++
	}
	return countByAction
}
