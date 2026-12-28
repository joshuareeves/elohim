//go:build integration

package main

import (
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"elohim/internal/shared/containertest"
)

// Integration tests for spec m2/hub-image, AC-13 and AC-14: the commands and the parts of the
// compose file in docs/installing-the-hub.md are read from there and used as they are written.
// What reads a page is also for docs/backing-up-the-hub.md (backupguide_container_test.go).

const guidePath = "../../docs/installing-the-hub.md"

// codeBlock is a block of code in a document.
type codeBlock struct {
	// heading is that of the section that the block is in.
	heading string
	// language is the one that the document names for it, such as "sh".
	language string
	// text is what a reader copies, without the spaces that only put the block into a list.
	text string
}

var (
	headingPattern = regexp.MustCompile(`^#+ (.+)$`)
	// commandMentionPattern finds the commands in a document's running text.
	commandMentionPattern = regexp.MustCompile("`((?:docker|mount|umount|mountpoint|lsblk|install|cp|mv|rm|chown|chmod) [^`\n]+)`")
	// imageLinePattern and portLinePattern find the lines of a compose file that name the
	// image, and the machine's port that leads to the hub.
	imageLinePattern = regexp.MustCompile(`(?m)^ +image: .*\n`)
	portLinePattern  = regexp.MustCompile(`^ +- "0\.0\.0\.0:([0-9]+):443"\n$`)
	// loggedFingerprintPattern finds the certificate's fingerprint in the hub's log.
	loggedFingerprintPattern = regexp.MustCompile(`"certificate_fingerprint":"([^"]*)"`)
	// visitorPattern finds the address of whoever connected in what nc says.
	visitorPattern = regexp.MustCompile(`connect to .* \(\[(?:::ffff:)?([0-9.]+)\]:[0-9]+\)`)
)

// codeBlocks returns all code blocks of a Markdown document, in its order.
func codeBlocks(test *testing.T, document string) []codeBlock {
	test.Helper()
	const fence = "```"
	var blocks []codeBlock
	var block codeBlock
	var text strings.Builder
	isInBlock, indentation := false, ""
	for line := range strings.Lines(document) {
		unindentedLine := strings.TrimLeft(line, " ")
		switch {
		case isInBlock && strings.HasPrefix(unindentedLine, fence):
			block.text = text.String()
			blocks = append(blocks, block)
			isInBlock = false
		case isInBlock:
			text.WriteString(strings.TrimPrefix(line, indentation))
		case strings.HasPrefix(unindentedLine, fence):
			block.language = strings.TrimSpace(strings.TrimPrefix(unindentedLine, fence))
			indentation = line[:len(line)-len(unindentedLine)]
			text.Reset()
			isInBlock = true
		default:
			if heading := headingPattern.FindStringSubmatch(strings.TrimSpace(line)); heading != nil {
				block.heading = heading[1]
			}
		}
	}
	if isInBlock {
		test.Fatalf("a code block under %q doesn't end", block.heading)
	}
	return blocks
}

// userPage is a document that the tests take their commands from, and also the words that they look
// for in what the hub says. So the two can't differ.
type userPage struct {
	path string
	// text is the whole page.
	text string
}

// quote returns text, which the test is going to look for in what the hub or Docker says,
// and fails the test unless the page has it too.
func (page userPage) quote(test *testing.T, text string) string {
	test.Helper()
	if !strings.Contains(page.text, text) {
		test.Errorf("%s doesn't have %q", page.path, text)
	}
	return text
}

// pageReader hands out the code blocks of a page. A test has to know all of them, so that
// none goes untested.
type pageReader struct {
	userPage

	remainingBlocks []codeBlock
}

// openUserPage reads the page at path. The blocks with a text in untestedCommands aren't among
// those to hand out: each has to be on the page, and its value is why no test can run it.
func openUserPage(test *testing.T, path string, untestedCommands map[string]string) *pageReader {
	test.Helper()
	content, readError := os.ReadFile(filepath.Clean(path))
	if readError != nil {
		test.Fatal(readError)
	}
	blocks := codeBlocks(test, string(content))
	reader := &pageReader{userPage: userPage{path: path, text: string(content)}, remainingBlocks: make([]codeBlock, 0, len(blocks))}
	untestedCount := 0
	for _, block := range blocks {
		if _, isUntested := untestedCommands[block.text]; isUntested {
			untestedCount++
			continue
		}
		reader.remainingBlocks = append(reader.remainingBlocks, block)
	}
	if untestedCount != len(untestedCommands) {
		test.Fatalf("%s has %d of the blocks that no test can run, want %d", path, untestedCount, len(untestedCommands))
	}
	return reader
}

// next returns the text of the page's next block, which has to be this one.
func (reader *pageReader) next(test *testing.T, heading, language string) string {
	test.Helper()
	if len(reader.remainingBlocks) == 0 {
		test.Fatalf("%s lacks a %s block under %q", reader.path, language, heading)
	}
	block := reader.remainingBlocks[0]
	if block.heading != heading || block.language != language {
		test.Fatalf("%s: the next block is %s under %q, want %s under %q:\n%s", reader.path, block.language, block.heading, language, heading, block.text)
	}
	reader.remainingBlocks = reader.remainingBlocks[1:]
	return block.text
}

// finish fails the test if the page has another block.
func (reader *pageReader) finish(test *testing.T) {
	test.Helper()
	if len(reader.remainingBlocks) > 0 {
		block := reader.remainingBlocks[0]
		test.Fatalf("%s has a block that no test runs, %s under %q:\n%s", reader.path, block.language, block.heading, block.text)
	}
}

// installationGuide is docs/installing-the-hub.md.
type installationGuide struct {
	userPage

	// All its code blocks, in the page's order.
	makeFolder, start, showLog, restart                 string
	showMasterKey, deleteKeyCopy                        string
	makeAgentFolder, showNetwork                        string
	makeDataFolder, dataVolumeLines, dataFolderLines    string
	makeMasterKey, showSecret                           string
	keyVolumeLines, keySecretLines, secretFileLines     string
	portLine                                            string
	startVersion, latestImageLine, pullLatest           string
	removeOldImages                                     string
	resetCertificate, resetWhileStopped, useCertificate string
	lookAtHub                                           string
}

// readInstallationGuide reads the page. It fails the test if the page's code blocks aren't
// exactly the ones that the tests know, so that none goes untested.
func readInstallationGuide(test *testing.T) installationGuide {
	test.Helper()
	reader := openUserPage(test, guidePath, nil)
	next := func(heading, language string) string { return reader.next(test, heading, language) }
	const (
		shell, compose                                     = "sh", "yaml"
		startHeading, keyHeading, machineHeading           = "Start the hub", "Save the master key", "Add the hub's own machine"
		folderHeading, secretHeading, portHeading          = "The data on another disk", "The master key as a secret", "Another port"
		versionHeading, certificateHeading, problemHeading = "Change to another version", "The hub's certificate", "If the hub doesn't start"
	)
	// Go calls next in the order in which the calls are written here.
	guide := installationGuide{
		userPage:   reader.userPage,
		makeFolder: next(startHeading, shell), start: next(startHeading, shell), showLog: next(startHeading, shell), restart: next(startHeading, shell),
		showMasterKey: next(keyHeading, shell), deleteKeyCopy: next(keyHeading, shell),
		makeAgentFolder: next(machineHeading, shell), showNetwork: next(machineHeading, shell),
		makeDataFolder: next(folderHeading, shell), dataVolumeLines: next(folderHeading, compose), dataFolderLines: next(folderHeading, compose),
		makeMasterKey: next(secretHeading, shell), showSecret: next(secretHeading, shell),
		keyVolumeLines: next(secretHeading, compose), keySecretLines: next(secretHeading, compose), secretFileLines: next(secretHeading, compose),
		portLine:     next(portHeading, compose),
		startVersion: next(versionHeading, shell), latestImageLine: next(versionHeading, compose), pullLatest: next(versionHeading, shell),
		removeOldImages:  next(versionHeading, shell),
		resetCertificate: next(certificateHeading, shell), resetWhileStopped: next(certificateHeading, shell), useCertificate: next(certificateHeading, shell),
		lookAtHub: next(problemHeading, shell),
	}
	reader.finish(test)
	return guide
}

// AC-14, and AC-15 of m2/backup: a command in a page's running text is one that also stands in a
// block, and so is tested.
func TestUserPagesHaveNoOtherCommands(test *testing.T) {
	test.Parallel()
	// The page about installing says what it changes, and never to run it.
	knownCommands := map[string]struct{}{"docker compose down": {}}
	for _, page := range []userPage{readInstallationGuide(test).userPage, readBackupGuide(test).userPage} {
		for _, block := range codeBlocks(test, page.text) {
			for line := range strings.Lines(block.text) {
				knownCommands[strings.TrimSuffix(strings.TrimSpace(line), " &&")] = struct{}{}
			}
		}
		for _, mention := range commandMentionPattern.FindAllStringSubmatch(page.text, -1) {
			if _, isKnown := knownCommands[mention[1]]; !isKnown {
				test.Errorf("%s has the command %q outside of its blocks, where no test runs it", page.path, mention[1])
			}
		}
	}
}

// enterFolder runs commands that lead to another folder, which is the host's from then on.
func (host *hubHost) enterFolder(test *testing.T, commands string) {
	test.Helper()
	outputLines := strings.Split(host.mustRun(test, commands+"pwd"), "\n")
	host.folder = outputLines[len(outputLines)-1]
}

// replaceInComposeFile changes a part of the compose file on the machine.
func (host hubHost) replaceInComposeFile(test *testing.T, replaced, replacement string) {
	test.Helper()
	composeFile := host.MustRun(test, "cat", host.folder+"/compose.yaml") + "\n"
	host.writeComposeFile(test, replaceOnce(test, composeFile, replaced, replacement))
}

// AC-13, AC-14: whoever follows the page from the top gets to a hub with its first admin, has
// the master key, and can let the hub in to the agent on its machine. After that, the page's
// commands lead to another version, another port and another certificate.
func checkInstallationGuide(test *testing.T, releases hubReleases) {
	guide := readInstallationGuide(test)
	host := startHubHost(test, releases, releases.composeFile(test, olderVersion))
	host.enterFolder(test, guide.makeFolder)
	host.writeComposeFile(test, releases.composeFile(test, olderVersion))
	host.mustRun(test, guide.start)

	tokenName, fingerprintName := guide.quote(test, `"setup_token"`), guide.quote(test, `"certificate_fingerprint"`)
	var logs string
	waitForStart := func(startCount int) {
		test.Helper()
		containertest.WaitUntil(test, containedStartTimeout, "the hub to log what the page says", func() (progress string, isMet bool) {
			logs = host.mustRun(test, guide.showLog)
			return logs, strings.Count(logs, fingerprintName) == startCount
		})
	}
	waitForStart(1)
	// Nobody has opened the hub yet.
	if tokenCount := strings.Count(logs, tokenName); tokenCount != 1 {
		test.Errorf("%d lines of the log have %s, want one, like the one with the fingerprint:\n%s", tokenCount, tokenName, logs)
	}
	host.mustRun(test, guide.restart)
	waitForStart(2)
	host.mustRun(test, guide.start)
	logs = host.mustRun(test, guide.showLog)
	if tokens := setupTokenPattern.FindAllStringSubmatch(logs, -1); len(tokens) != 2 || tokens[0][1] == tokens[1][1] {
		test.Errorf("after one restart the log has the tokens %q, want two different ones", tokens)
	}
	// Returns what a browser sees, once it's the last one in the log.
	checkCertificate := func() (servedFingerprint string) {
		test.Helper()
		servedFingerprint = host.waitUntilServing(test)
		logs = host.mustRun(test, guide.showLog)
		loggedFingerprints := loggedFingerprintPattern.FindAllStringSubmatch(logs, -1)
		if len(loggedFingerprints) == 0 {
			test.Fatalf("the log has no fingerprint of the certificate:\n%s", logs)
		}
		if loggedFingerprint := loggedFingerprints[len(loggedFingerprints)-1][1]; loggedFingerprint != servedFingerprint {
			test.Errorf("a browser sees the certificate %s; the last one in the log is %s", servedFingerprint, loggedFingerprint)
		}
		return servedFingerprint
	}
	checkCertificate()
	host.setUp(test, logs)

	checkMasterKeyCopy(test, host, guide)
	checkAccessToAgent(test, host, guide)
	agentHost := host
	agentHost.enterFolder(test, guide.makeAgentFolder)
	if agentHost.folder == host.folder || agentHost.MustRun(test, "ls", "-A", agentHost.folder) != "" {
		test.Errorf("the page puts the agent's compose.yaml into %s, want an empty folder other than the hub's", agentHost.folder)
	}
	// Its compose.yaml has the agent's enrollment token.
	if openFolder := agentHost.mustRun(test, "find . -perm /077"); openFolder != "" {
		test.Errorf("others than root can use %s", agentHost.folder)
	}

	for _, version := range []string{newerVersion, olderVersion, newerVersion} {
		composeFile := host.MustRun(test, "cat", host.folder+"/compose.yaml")
		host.replaceInComposeFile(test, imageLine(test, composeFile), imageLine(test, releases.composeFile(test, version)))
		host.mustRun(test, guide.startVersion)
		checkCertificate()
		if !strings.Contains(logs, fmt.Sprintf(`"version":"v%s"`, version)) {
			test.Errorf("the hub isn't version %s:\n%s", version, logs)
		}
	}
	host.mustRun(test, guide.removeOldImages)
	if images := strings.Fields(host.mustRun(test, "docker images --quiet --all")); len(images) != 1 {
		test.Errorf("the machine has the images %q, want only the one that runs", images)
	}

	fingerprint := checkCertificate()
	checkReset := func(resetCommand string) {
		test.Helper()
		output := host.mustRun(test, resetCommand)
		newFingerprint := fingerprintPattern.FindString(output)
		if newFingerprint == "" {
			test.Fatalf("%q shows no fingerprint:\n%s", resetCommand, output)
		}
		if newFingerprint == fingerprint {
			test.Errorf("%q shows the fingerprint %s of the certificate before", resetCommand, newFingerprint)
		}
		host.mustRun(test, guide.useCertificate)
		fingerprint = checkCertificate()
		if fingerprint != newFingerprint {
			test.Errorf("after %q a browser sees the certificate %s, want %s", resetCommand, fingerprint, newFingerprint)
		}
	}
	checkReset(guide.resetCertificate)
	host.mustRun(test, "docker compose stop")
	checkReset(guide.resetWhileStopped)

	portMatch := portLinePattern.FindStringSubmatch(guide.portLine)
	if portMatch == nil {
		test.Fatalf("the page's line for another port doesn't forward one to 443, on all IPv4 addresses: %s", guide.portLine)
	}
	host.replaceInComposeFile(test, `      - "0.0.0.0:443:443"`+"\n", guide.portLine)
	host.mustRun(test, guide.start)
	host.port = portMatch[1]
	guide.quote(test, fmt.Sprintf("`https://192.0.2.10:%s`", host.port))
	if fingerprintAtPort := checkCertificate(); fingerprintAtPort != fingerprint {
		test.Errorf("at the other port the certificate is %s, want %s", fingerprintAtPort, fingerprint)
	}
}

// imageLine returns the line of a compose file that names the image.
func imageLine(test *testing.T, composeFile string) string {
	test.Helper()
	lines := imageLinePattern.FindAllString(composeFile, -1)
	if len(lines) != 1 {
		test.Fatalf("the compose file has %d lines for an image, want one:\n%s", len(lines), composeFile)
	}
	return lines[0]
}

// checkMasterKeyCopy fails the test unless the page's commands show the hub's master key,
// from a copy that only root can read, and leave nothing behind.
func checkMasterKeyCopy(test *testing.T, host hubHost, guide installationGuide) {
	test.Helper()
	listOtherFiles := fmt.Sprintf("find %s -type f ! -name compose.yaml", host.folder)
	output := host.mustRun(test, guide.showMasterKey)
	masterKey := host.MustRun(test, "cat", keyVolumeFolder+"/master.key")
	keyBeginning := strings.Trim(guide.quote(test, "`elohim-master-key-v1:`"), "`")
	if !strings.HasPrefix(masterKey, keyBeginning) || !slices.Contains(strings.Split(output, "\n"), masterKey) {
		test.Error("the page's commands don't show the master key")
	}
	if copies := host.mustRun(test, listOtherFiles+" -user root ! -perm /077"); copies == "" || copies != host.mustRun(test, listOtherFiles) {
		test.Errorf("root alone can read the copies %q, but there are\n%s", copies, host.mustRun(test, listOtherFiles+" -exec ls -l {} +"))
	}
	host.mustRun(test, guide.deleteKeyCopy)
	if copies := host.mustRun(test, listOtherFiles); copies != "" {
		test.Errorf("the page leaves %s behind", copies)
	}
}

// checkAccessToAgent fails the test unless the hub, which needs an admin, connects to an agent
// at its own machine's address from the network that the page's command shows.
func checkAccessToAgent(test *testing.T, host hubHost, guide installationGuide) {
	test.Helper()
	const visitorLog = "/tmp/visitor"
	guide.quote(test, "TCP port 7475")
	// It stands in for the agent, and says who connects.
	host.mustRun(test, "nc -l -v -p 7475 </dev/null >"+visitorLog+" 2>&1 &")
	host.send(test, http.MethodPost, machinesPath, fmt.Sprintf(`{"address": %q, "displayName": "Hub", "platform": "docker"}`, host.Address), http.StatusCreated)
	var visitor string
	containertest.WaitUntil(test, containedStartTimeout, "the hub to connect to the agent's port", func() (progress string, isMet bool) {
		progress = host.MustRun(test, "cat", visitorLog)
		match := visitorPattern.FindStringSubmatch(progress)
		if match != nil {
			visitor = match[1]
		}
		return progress, match != nil
	})
	network, parseError := netip.ParsePrefix(host.mustRun(test, guide.showNetwork))
	if parseError != nil {
		test.Fatal(parseError)
	}
	if !network.Contains(netip.MustParseAddr(visitor)) || network.Contains(netip.MustParseAddr(host.Address)) {
		test.Errorf("the hub connects to its machine %s from %s; the page's command shows the network %s", host.Address, visitor, network)
	}
}
