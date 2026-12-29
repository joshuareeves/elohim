//go:build integration && releasecheck

package main

import (
	"fmt"
	"net/http"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/accounts/accountstest"
	"elohim/internal/shared/release"
)

const (
	// publishedVersion is the newest release, which TestUpgradeFromPublishedRelease starts from.
	// docs/process/release.md says when to change it.
	publishedVersion = "0.1.0-beta.2"
	// publishedRepository is the one on GitHub that it's from.
	publishedRepository = "joshuareeves/elohim"
	// builtVersion is what this source is built as, which is newer than any release.
	builtVersion = "99.0.0"
)

// publishedWayBackPattern finds the name of the data that the published release goes back to. It's from
// before the update to this source if that has a new migration, and otherwise from before the one to
// migratedVersion.
var publishedWayBackPattern = regexp.MustCompile(fmt.Sprintf(`before-update-[0-9]{8}T[0-9]{6}Z-v(%s|%s)\b`,
	regexp.QuoteMeta(publishedVersion), regexp.QuoteMeta(builtVersion)))

// composeTemplateOf returns deploy/compose.yaml as it is at the release's tag.
func composeTemplateOf(test *testing.T, releaseVersion string) string {
	test.Helper()
	//nolint:gosec // G204: the version is a constant of the tests.
	command := exec.CommandContext(test.Context(), "git", "show", fmt.Sprintf("v%s:deploy/compose.yaml", releaseVersion))
	command.Dir = "../.."
	// What git warns about isn't a part of the file.
	var warnings strings.Builder
	command.Stderr = &warnings
	template, showError := command.Output()
	if showError != nil {
		test.Fatalf("reading deploy/compose.yaml at the tag v%s, which \"git fetch origin --tags\" gets: %v\n%s", releaseVersion, showError, warnings.String())
	}
	return string(template)
}

// AC-7 of m2/upgrade: a hub of the newest published release, with an agent, is backed up and then updated
// by the image's line to the version built from this source, as docs/updating-the-hub.md has it. It still
// has its first admin with the authenticator, the machine with its history, and the audit log, and the
// agent goes on without a new token. Nothing of the release runs before its signature and its compose file
// were checked. At the end, the hub goes back to the release.
func TestUpgradeFromPublishedRelease(test *testing.T) {
	publication := newGitHubRelease(test, publishedVersion, publishedRepository)
	publication.composeTemplate = composeTemplateOf(test, publishedVersion)
	for _, check := range []func(*testing.T) (finding string, checkError error){
		publication.downloadFiles, publication.checkWithMinisign, publication.checkWithVerify, publication.checkComposeFile,
	} {
		finding, checkError := check(test)
		if checkError != nil {
			test.Fatalf("WRONG: the release v%s, of which nothing was run: %v", publishedVersion, checkError)
		}
		test.Logf("ok: %s", finding)
	}
	builtRelease := releaseHub(test, publication.network, builtVersion, migratedVersion)
	publication.insecureRegistry = builtRelease.registryAddress

	guide, backupPage := readUpdateGuide(test), readBackupGuide(test)
	startTime := time.Now()
	host, fingerprint, appKey, recoveryCodes := publication.startHub(test)
	if verifyError := waitUntilRight(containedStartTimeout, func() error { return publication.checkHubRelease(test, host) }); verifyError != nil {
		test.Fatal(verifyError)
	}
	host.replaceInComposeFile(test, backupPage.commentedLine, backupPage.folderLine)
	host.mustRun(test, backupPage.makeFolder+backupPage.makeOrdinaryFolder+backupPage.startWithFolder)
	host.waitUntilServing(test)
	agentHost, machineID := publication.startAgent(test, host)
	host.waitForAgent(test, "before the update", machineID, publishedVersion)
	history := host.waitForSample(test, "before the update", machineID, startTime, startTime)
	machineNames := []string{host.machines(test)[0].DisplayName}
	guide.quote(test, "press **Back up now**")
	host.backUp(test)
	host.mustRun(test, "docker compose stop")
	records := host.auditRecords(test)
	agentComposeFile := agentHost.mustRun(test, "cat compose.yaml")

	publishedLine, builtLine := imageLine(test, string(publication.files["compose.yaml"])), imageLine(test, builtRelease.composeFile(test, builtVersion))
	host.addImageLine(test, builtLine, publishedLine)
	updateTime := time.Now()
	host.mustRun(test, guide.startNewer)
	host.checkVersion(test, "after the update", guide.lookAtNewer, builtVersion)
	if servedFingerprint := host.waitUntilServing(test); servedFingerprint != fingerprint {
		test.Errorf("after the update, the hub has the certificate %s, want %s", servedFingerprint, fingerprint)
	}
	host.send(test, http.MethodDelete, sessionPath, "", http.StatusNoContent)
	host.send(test, http.MethodPost, sessionPath, signInBody("admin", accountstest.Password), http.StatusOK)
	// setUp has used the code of its time, which can still be that of now.
	code := accountstest.AuthenticatorCode(test, appKey, time.Now().Add(30*time.Second))
	host.send(test, http.MethodPost, stepCodePath, codeBody(code), http.StatusCreated)
	host.checkMachineNames(test, "after the update", machineNames...)
	host.waitForAgent(test, "after the update", machineID, publishedVersion)
	checkKept(test, "after the update, the history", history, host.waitForSample(test, "after the update", machineID, startTime, updateTime))
	if composeFile := agentHost.mustRun(test, "cat compose.yaml"); composeFile != agentComposeFile {
		test.Error("the agent's compose.yaml has changed")
	}
	host.mustRun(test, "docker compose stop")
	checkKept(test, "after the update, the audit log", records, host.auditRecords(test))
	test.Logf("ok: v%s was updated to this source, with the image %s", publishedVersion, builtRelease.image(release.ComponentHub))

	// AC-8 of m2/upgrade, with the published release as the older version: a newer one has changed the main
	// database, so the release refuses it, and its own "restore" brings back the data from before. That
	// migratedVersion is a lower number than builtVersion doesn't matter: the hub doesn't compare them.
	migratedLine := imageLine(test, builtRelease.composeFile(test, migratedVersion))
	host.replaceInComposeFile(test, builtLine, migratedLine)
	host.mustRun(test, guide.startNewer)
	host.checkVersion(test, "with a changed database", guide.lookAtNewer, migratedVersion)
	host.addMachine(test, "192.0.2.50", "Added") // an address for documentation, where nothing answers
	history = host.waitForSample(test, "with a changed database", machineID, startTime, time.Now())
	host.mustRun(test, "docker compose stop")
	records = host.auditRecords(test)
	host.swapImageLines(test, publishedLine, migratedLine)
	host.mustRun(test, guide.startOlder)
	host.mustRun(test, guide.withName(test, host.waitForRefusal(test, guide, publishedWayBackPattern)))
	host.signInAgain(test, recoveryCodes[0])
	host.checkVersion(test, "back", guide.lookAtOlder, publishedVersion)
	host.checkMachineNames(test, "back", machineNames...)
	host.waitForAgent(test, "back", machineID, publishedVersion)
	checkKept(test, "back, the history", history, host.waitForSample(test, "back", machineID, startTime, time.Now()))
	host.mustRun(test, "docker compose stop")
	checkKept(test, "back, the audit log", records, host.auditRecords(test))
	test.Logf("ok: v%s was gone back to", publishedVersion)
}
