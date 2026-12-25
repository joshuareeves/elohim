//go:build integration

package main

import (
	"fmt"
	"io/fs"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"elohim/internal/hub/accounts/accountstest"
	"elohim/internal/shared/containertest"
)

// Integration tests for spec m2/hub-image, AC-13 to AC-15: the commands and the parts of the
// compose file in docs/installing-the-hub.md, and the commands for the hub's image in
// docs/process/release.md, are read from there and used as they are written.

const (
	guidePath        = "../../docs/installing-the-hub.md"
	releaseGuidePath = "../../docs/process/release.md"
	// documentedProgramFolder is where the commands in docs/process/release.md put the
	// hub's programs, in the repository.
	documentedProgramFolder = "dist/hub"
)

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
	// commandMentionPattern finds the Docker commands in a document's running text.
	commandMentionPattern = regexp.MustCompile("`(docker [^`\n]+)`")
	imageDigestPattern    = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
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

// installationGuide is docs/installing-the-hub.md.
type installationGuide struct {
	// text is the whole page.
	text string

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
	content, readError := os.ReadFile(guidePath)
	if readError != nil {
		test.Fatal(readError)
	}
	remainingBlocks := codeBlocks(test, string(content))
	next := func(heading, language string) string {
		if len(remainingBlocks) == 0 {
			test.Fatalf("%s lacks a %s block under %q", guidePath, language, heading)
		}
		block := remainingBlocks[0]
		if block.heading != heading || block.language != language {
			test.Fatalf("%s: the next block is %s under %q, want %s under %q:\n%s", guidePath, block.language, block.heading, language, heading, block.text)
		}
		remainingBlocks = remainingBlocks[1:]
		return block.text
	}
	const (
		shell, compose                                     = "sh", "yaml"
		startHeading, keyHeading, machineHeading           = "Start the hub", "Save the master key", "Add the hub's own machine"
		folderHeading, secretHeading, portHeading          = "The data on another disk", "The master key as a secret", "Another port"
		versionHeading, certificateHeading, problemHeading = "Change to another version", "The hub's certificate", "If the hub doesn't start"
	)
	// Go calls next in the order in which the calls are written here.
	guide := installationGuide{
		text:       string(content),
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
	if len(remainingBlocks) > 0 {
		test.Fatalf("%s has a block that no test runs, %s under %q:\n%s", guidePath, remainingBlocks[0].language, remainingBlocks[0].heading, remainingBlocks[0].text)
	}
	return guide
}

// quote returns text, which the test is going to look for in what the hub or Docker says,
// and fails the test unless the page has it too.
func (installationGuide installationGuide) quote(test *testing.T, text string) string {
	test.Helper()
	if !strings.Contains(installationGuide.text, text) {
		test.Errorf("%s doesn't have %q", guidePath, text)
	}
	return text
}

// AC-14: a command in the page's running text is one that also stands in a block, and so is
// tested.
func TestInstallationGuideHasNoOtherCommands(test *testing.T) {
	test.Parallel()
	guide := readInstallationGuide(test)
	// The page says what it changes, and never to run it.
	knownCommands := map[string]struct{}{"docker compose down": {}}
	for _, block := range codeBlocks(test, guide.text) {
		for line := range strings.Lines(block.text) {
			knownCommands[strings.TrimSpace(line)] = struct{}{}
		}
	}
	for _, mention := range commandMentionPattern.FindAllStringSubmatch(guide.text, -1) {
		if _, isKnown := knownCommands[mention[1]]; !isKnown {
			test.Errorf("%s has the command %q outside of its blocks, where no test runs it", guidePath, mention[1])
		}
	}
}

// imageCommands are the commands in docs/process/release.md that make the hub's image.
type imageCommands struct {
	buildPrograms, buildImage string
}

func readImageCommands(test *testing.T) imageCommands {
	test.Helper()
	content, readError := os.ReadFile(releaseGuidePath)
	if readError != nil {
		test.Fatal(readError)
	}
	var hubBlocks []string
	isUIBuiltFirst := false
	for _, block := range codeBlocks(test, string(content)) {
		if strings.Contains(block.text, "elohim-hub") {
			hubBlocks = append(hubBlocks, block.text)
		}
		// Not run here: task check does it before the tests, which read what it writes.
		if len(hubBlocks) == 0 && block.text == "task web-build\n" {
			isUIBuiltFirst = true
		}
	}
	if len(hubBlocks) != 2 || !isUIBuiltFirst {
		test.Fatalf("%s builds the web UI before the hub: %t; it has %d blocks for the hub's image, want one for the programs and one for the image:\n%s",
			releaseGuidePath, isUIBuiltFirst, len(hubBlocks), strings.Join(hubBlocks, "\n"))
	}
	return imageCommands{buildPrograms: hubBlocks[0], buildImage: hubBlocks[1]}
}

// buildInto runs the commands that build the hub's programs, on this machine and with
// folder in place of theirs, as a release of the version from a repository with these
// addresses, which may be empty.
func (imageCommands imageCommands) buildInto(test *testing.T, folder, version, releaseFilesURL, agentImage string) {
	test.Helper()
	build := exec.CommandContext(test.Context(), "sh", "-e")
	build.Dir = "../.."
	build.Env = append(os.Environ(), "VERSION="+version, "RELEASE_FILES_URL="+releaseFilesURL, "AGENT_IMAGE="+agentImage)
	build.Stdin = strings.NewReader(strings.ReplaceAll(imageCommands.buildPrograms, documentedProgramFolder, folder))
	if output, buildError := build.CombinedOutput(); buildError != nil {
		test.Fatalf("building the hub's programs as in %s: %v\n%s", releaseGuidePath, buildError, output)
	}
}

// run runs the commands for the version, and returns the digest that they find for the
// image. The programs are built on this machine, and the image on builder, where it's pushed
// to the registry.
func (imageCommands imageCommands) run(test *testing.T, builder containertest.Container, registryAddress, version string) (digest string) {
	test.Helper()
	// Not in the repository, where a real one can be.
	localFolder := test.TempDir()
	// Without addresses, so that these hubs fetch no manifest.
	imageCommands.buildInto(test, localFolder, version, "", "")
	builder.MustRun(test, "mkdir", "-p", releaseFolder+"/"+documentedProgramFolder)
	programFiles := os.DirFS(localFolder)
	programs, listError := fs.ReadDir(programFiles, ".")
	if listError != nil {
		test.Fatal(listError)
	}
	for _, program := range programs {
		content, readError := fs.ReadFile(programFiles, program.Name())
		if readError != nil {
			test.Fatal(readError)
		}
		builder.WriteFile(test, fmt.Sprintf("%s/%s/%s", releaseFolder, documentedProgramFolder, program.Name()), string(content))
	}

	script := replaceOnce(test, imageCommands.buildImage, "ghcr.io/<owner>/", registryAddress+"/")
	// The builder can't reach the registry that the Dockerfile's image comes from.
	script = replaceOnce(test, script, "docker buildx build ", "docker buildx build --build-context certificates="+certificatesFolder+" ")
	result := builder.Run(test, containertest.Command{
		Arguments:   []string{"sh", "-e", "-c", `cd "$1"; eval "$2"; echo "$HUB_IMAGE_DIGEST"`, "sh", releaseFolder, script},
		Environment: []string{"VERSION=" + version},
	})
	outputLines := strings.Split(strings.TrimSpace(result.Output), "\n")
	digest = outputLines[len(outputLines)-1]
	if result.ExitCode != 0 || !imageDigestPattern.MatchString(digest) {
		test.Fatalf("building the hub's image as in %s ended with exit code %d, and the last line isn't its digest:\n%s", releaseGuidePath, result.ExitCode, result.Output)
	}
	return digest
}

// Spec m2/release-workflow, AC-11: a hub that is built as in docs/process/release.md has
// the version and both addresses from there, with nothing entered. Go doesn't report a
// misspelled name in a flag, so only the running program shows it.
func TestReleaseBuildHasTheAddressesOfTheCommand(test *testing.T) {
	test.Parallel()
	// Nothing answers there. The hub tries to fetch its manifest from it.
	const releaseFilesURL, agentImage = "https://127.0.0.1:1/releases", "localhost:5000/elohim-agent"
	programFolder := test.TempDir()
	readImageCommands(test).buildInto(test, programFolder, olderVersion, releaseFilesURL, agentImage)
	recording := newHubRecording(test)
	process := startProgram(test, filepath.Join(programFolder, "elohim-hub-linux-"+runtime.GOARCH), nil,
		"ELOHIM_DATA_DIR="+recording.dataDirectory, "ELOHIM_LISTEN="+recording.address)
	waitUntilServing(test, process, recording.address)

	admin := recording.callerFrom("127.0.0.1")
	admin.sessionToken = accountstest.AddAdminSession(test, filepath.Join(recording.dataDirectory, "elohim.db"))
	answer, _ := recording.call(admin, http.MethodGet, settingsPath, "", http.StatusOK)
	reported := decodeAnswer[struct{ ReleaseFilesURL, AgentImageRepository string }](test, answer)
	if reported.ReleaseFilesURL != releaseFilesURL || reported.AgentImageRepository != agentImage {
		test.Errorf("the hub has the settings %s, want the addresses %s and %s that it was built with", answer, releaseFilesURL, agentImage)
	}
	process.stop(test)
	if logs := process.standardOutput.String(); !strings.Contains(logs, fmt.Sprintf(`"version":"v%s"`, olderVersion)) {
		test.Errorf("the hub isn't version %s:\n%s", olderVersion, logs)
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
