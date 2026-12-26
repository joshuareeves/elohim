//go:build integration && releasecheck

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"elohim/internal/shared/containertest"
	"elohim/internal/shared/release"
	"elohim/internal/shared/version"
)

// The check of spec m2/release-workflow, AC-14: a published release, looked at from outside,
// without an account. task published-release-check runs it. After a change to it, run task
// web-build and its trials, one of which reads GitHub too:
//
//	go test -count=1 -v -tags integration,releasecheck -run '^TestReleaseCheckOn' ./cmd/elohim-hub

const (
	// noInsecureRegistry stands in for the registry that a test's Docker may use without TLS.
	// Nothing answers there.
	noInsecureRegistry = "127.0.0.1:1"
	// maximumDownloadSize is far above the size of an agent's program, the largest file.
	maximumDownloadSize = 200 << 20
	agentStartTimeout   = 2 * time.Minute
)

var (
	checkedVersion    = flag.String("release-version", "", "the version that TestPublishedRelease checks, without the tag's v")
	checkedRepository = flag.String("release-repository", "", "the repository on GitHub that published it, as owner/name")

	// checkedRepositoryPattern is the rule of elohim-release for a repository.
	checkedRepositoryPattern = regexp.MustCompile(`^[A-Za-z0-9-]+/\.?[A-Za-z0-9_-][A-Za-z0-9._-]*$`)

	// publishedFileNames are the files that a release's page has, sorted.
	publishedFileNames = []string{
		"compose.yaml", "elohim-agent-linux-amd64", "elohim-agent-linux-arm64", "elohim-agent-windows-amd64.exe", "manifest.json", "manifest.json.minisig",
	}
)

// publication is a published release to check, and what the checks use.
type publication struct {
	version string
	// pagesURL is where GitHub's API has the releases by tag, filesURL where their files are,
	// and imagePrefix what the names of both images begin with.
	pagesURL, filesURL, imagePrefix string
	client                          *http.Client
	// trustedKeys is the content of trusted-keys.json.
	trustedKeys []byte
	network     containertest.Network
	// insecureRegistry is the one that the hub's machine may use without TLS.
	insecureRegistry string
	// tools is a machine with skopeo and minisign, and skopeoOptions are more for fetching.
	tools         containertest.Container
	skopeoOptions []string
	// files are the release's, by name, once downloadFiles has fetched them.
	files map[string][]byte
}

// newGitHubRelease returns a release on GitHub, with a machine for the tools. Nothing here has
// an account or a token.
func newGitHubRelease(test *testing.T, releaseVersion, repository string) publication {
	test.Helper()
	trustedKeys, readError := os.ReadFile("../../internal/shared/release/trusted-keys.json")
	if readError != nil {
		test.Fatal(readError)
	}
	owner, _, _ := strings.Cut(repository, "/")
	network := containertest.NewOpenNetwork(test)
	return publication{
		version:     releaseVersion,
		pagesURL:    fmt.Sprintf("https://api.github.com/repos/%s/releases/tags", repository),
		filesURL:    fmt.Sprintf("https://github.com/%s/releases/download", repository),
		imagePrefix: fmt.Sprintf("ghcr.io/%s", strings.ToLower(owner)),
		client:      &http.Client{Timeout: 5 * time.Minute}, trustedKeys: trustedKeys,
		network: network, insecureRegistry: noInsecureRegistry,
		tools: containertest.StartDockerHost(test, network, noInsecureRegistry, containertest.ContainerdStore),
		files: map[string][]byte{},
	}
}

func TestPublishedRelease(test *testing.T) {
	if versionError := version.ValidateRelease(*checkedVersion); versionError != nil {
		test.Fatalf("WRONG: the version: %v", versionError)
	}
	if !checkedRepositoryPattern.MatchString(*checkedRepository) {
		test.Fatalf("WRONG: the repository %q isn't an owner and a name, such as owner/elohim", *checkedRepository)
	}
	newGitHubRelease(test, *checkedVersion, *checkedRepository).check(test)
}

// check makes all checks, and says in a line for each what it has found. One that fails doesn't
// keep the others from being made, unless they need what it looks at.
func (publication publication) check(test *testing.T) (host, agentHost hubHost, machineID string) {
	test.Helper()
	report := func(name string, check func(*testing.T) (finding string, checkError error)) {
		test.Helper()
		finding, checkError := check(test)
		if checkError != nil {
			test.Errorf("WRONG: %s: %s", name, strings.ReplaceAll(strings.TrimSpace(checkError.Error()), "\n", "; "))
			return
		}
		test.Logf("ok: %s: %s", name, finding)
	}
	report("1. the release's page", publication.checkPage)
	report("1. the files", publication.downloadFiles)
	if len(publication.files) < len(publishedFileNames) {
		test.Fatal("the rest wasn't checked, since it needs the files")
	}
	report("2. the signature, with minisign", publication.checkWithMinisign)
	report("2. the signature, as hubs and agents check it", publication.checkWithVerify)
	report("3. the programs", publication.checkPrograms)
	report("4. the agent's image", publication.checkAgentImage)
	report("4. the hub's image", publication.checkHubImage)
	report("5. compose.yaml", publication.checkComposeFile)
	// The machine that the hub runs on is a container that is no boundary for its programs.
	if test.Failed() {
		test.Fatal("the hub and the agent weren't started, since something is wrong with what they are started from")
	}

	report("5. the hub", func(test *testing.T) (finding string, checkError error) {
		var fingerprint string
		host, fingerprint = publication.startHub(test)
		return fmt.Sprintf("it runs as %s, has the certificate %s of its log, and has its first admin with a second factor", host.inspect(test).Config.Image, fingerprint), nil
	})
	report("5. the hub's release", func(test *testing.T) (finding string, checkError error) {
		verifyError := waitUntilRight(containedStartTimeout, func() error { return publication.checkHubRelease(test, host) })
		return "verified, with nothing entered; the addresses in Settings are this release's", errors.Join(verifyError, publication.checkHubSettings(test, host))
	})
	report("6. the agent", func(test *testing.T) (finding string, checkError error) {
		agentHost, machineID = publication.startAgent(test, host)
		upError := waitUntilRight(agentStartTimeout, func() error { return publication.checkAgent(test, host, machineID) })
		return fmt.Sprintf("the hub made its compose.yaml with the image of the manifest, and its machine is up, with the version v%s", publication.version), upError
	})
	return host, agentHost, machineID
}

// waitUntilRight waits until a check passes, and returns its last error if that takes longer
// than timeout. Unlike containertest.WaitUntil it doesn't end the test, so that the error is
// reported as that of any other check.
func waitUntilRight(timeout time.Duration, check func() error) error {
	deadline := time.Now().Add(timeout)
	for {
		checkError := check()
		if checkError == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("after %v, %w", timeout, checkError)
		}
		time.Sleep(time.Second)
	}
}

// releasePage is the part of GitHub's answer about a release that is checked.
type releasePage struct {
	IsDraft      bool               `json:"draft"`
	IsPrerelease bool               `json:"prerelease"`
	IsImmutable  bool               `json:"immutable"`
	Assets       []releasePageAsset `json:"assets"`
}

// releasePageAsset is a file on a release's page.
type releasePageAsset struct {
	Name string `json:"name"`
}

func (publication publication) fetchPage(test *testing.T) (page releasePage, fetchError error) {
	test.Helper()
	answer, fetchError := publication.get(test, fmt.Sprintf("%s/v%s", publication.pagesURL, publication.version))
	if fetchError != nil {
		return releasePage{}, fetchError
	}
	if decodeError := json.Unmarshal(answer, &page); decodeError != nil {
		return releasePage{}, fmt.Errorf("reading GitHub's answer: %w", decodeError)
	}
	return page, nil
}

func (publication publication) checkPage(test *testing.T) (finding string, checkError error) {
	test.Helper()
	page, fetchError := publication.fetchPage(test)
	if fetchError != nil {
		return "", fetchError
	}
	return fmt.Sprintf("it has exactly %s; a pre-release: %t; immutable: %t", strings.Join(publishedFileNames, ", "), page.IsPrerelease, page.IsImmutable), page.check(publication.version)
}

// check fails unless the page is one that a release of the version has.
func (page releasePage) check(releaseVersion string) error {
	var problems []error
	names := make([]string, 0, len(page.Assets))
	for _, asset := range page.Assets {
		names = append(names, asset.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, publishedFileNames) {
		problems = append(problems, fmt.Errorf("it has the files %q, want %q", names, publishedFileNames))
	}
	if wantPrerelease := strings.Contains(releaseVersion, "-"); page.IsPrerelease != wantPrerelease {
		problems = append(problems, fmt.Errorf("it's marked as a pre-release: %t, want %t", page.IsPrerelease, wantPrerelease))
	}
	if !page.IsImmutable || page.IsDraft {
		problems = append(problems, fmt.Errorf("it's marked as immutable: %t, and as a draft: %t; want an immutable release", page.IsImmutable, page.IsDraft))
	}
	return errors.Join(problems...)
}

// get returns what is at an address, for anybody.
func (publication publication) get(test *testing.T, address string) ([]byte, error) {
	test.Helper()
	request, requestError := http.NewRequestWithContext(test.Context(), http.MethodGet, address, nil)
	if requestError != nil {
		return nil, requestError
	}
	response, sendError := publication.client.Do(request)
	if sendError != nil {
		return nil, sendError
	}
	defer func() { _ = response.Body.Close() }() // it was only read
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answers %s", address, response.Status)
	}
	content, readError := io.ReadAll(http.MaxBytesReader(nil, response.Body, maximumDownloadSize))
	if readError != nil {
		return nil, fmt.Errorf("reading %s: %w", address, readError)
	}
	return content, nil
}

func (publication publication) downloadFiles(test *testing.T) (finding string, checkError error) {
	test.Helper()
	for _, name := range publishedFileNames {
		content, downloadError := publication.get(test, fmt.Sprintf("%s/v%s/%s", publication.filesURL, publication.version, name))
		if downloadError != nil {
			return "", downloadError
		}
		publication.files[name] = content
	}
	return fmt.Sprintf("all %d were downloaded", len(publication.files)), nil
}

// checkWithMinisign checks the signature with a program that isn't ours.
func (publication publication) checkWithMinisign(test *testing.T) (finding string, checkError error) {
	test.Helper()
	var keyFile struct {
		Keys []struct{ PublicKey string }
	}
	if decodeError := json.Unmarshal(publication.trustedKeys, &keyFile); decodeError != nil {
		return "", fmt.Errorf("reading trusted-keys.json: %w", decodeError)
	}
	const manifestPath = "/manifest.json"
	publication.tools.WriteFile(test, manifestPath, string(publication.files["manifest.json"]))
	publication.tools.WriteFile(test, manifestPath+".minisig", string(publication.files["manifest.json.minisig"]))
	refusals := make([]string, 0, len(keyFile.Keys))
	for _, key := range keyFile.Keys {
		result := publication.tools.Run(test, containertest.Command{Arguments: []string{"minisign", "-V", "-P", key.PublicKey, "-m", manifestPath}})
		if result.ExitCode == 0 {
			return fmt.Sprintf("valid for the key %s", key.PublicKey), nil
		}
		refusals = append(refusals, result.Output)
	}
	return "", fmt.Errorf("it's valid for none of the %d keys in trusted-keys.json, which has to be the release's: %s", len(keyFile.Keys), strings.Join(refusals, ""))
}

// checkWithVerify checks the signature with the code of the hub and the agent, and the version
// in the manifest.
func (publication publication) checkWithVerify(*testing.T) (finding string, checkError error) {
	trustedKeys, keysError := release.ParseTrustedKeys(publication.trustedKeys)
	if keysError != nil {
		return "", keysError
	}
	manifest, keyID, verifyError := release.Verify(publication.files["manifest.json"], publication.files["manifest.json.minisig"], trustedKeys)
	if verifyError != nil {
		return "", verifyError
	}
	if manifest.Version != publication.version {
		return "", fmt.Errorf("the signed manifest is that of the version %s, want %s", manifest.Version, publication.version)
	}
	return fmt.Sprintf("valid for the key with the ID %s, for the version %s", keyID, manifest.Version), nil
}

// checkPrograms compares the programs with the manifest, which can't be read if it lacks one.
func (publication publication) checkPrograms(*testing.T) (finding string, checkError error) {
	manifest, parseError := release.ParseManifest(publication.files["manifest.json"])
	if parseError != nil {
		return "", parseError
	}
	var findings []string
	var problems []error
	for _, artifact := range manifest.Artifacts {
		if artifact.Kind != release.KindBinary {
			continue
		}
		// For a program that isn't among the files, this is the hash of nothing.
		hash := sha256.Sum256(publication.files[artifact.FileName])
		if encodedHash := hex.EncodeToString(hash[:]); encodedHash != artifact.SHA256 {
			problems = append(problems, fmt.Errorf("%s has the SHA-256 %s, and the manifest lists %s", artifact.FileName, encodedHash, artifact.SHA256))
			continue
		}
		findings = append(findings, fmt.Sprintf("%s has the manifest's SHA-256 %s", artifact.FileName, artifact.SHA256))
	}
	return strings.Join(findings, "; "), errors.Join(problems...)
}

// image returns the name of a component's image, without tag and digest.
func (publication publication) image(component string) string {
	return fmt.Sprintf("%s/elohim-%s", publication.imagePrefix, component)
}

// manifestDigest returns the digest that the manifest lists for a component's image, or "".
func (publication publication) manifestDigest(component string) string {
	// checkPrograms reports a manifest that can't be read.
	manifest, _ := release.ParseManifest(publication.files["manifest.json"])
	for _, artifact := range manifest.Artifacts {
		if artifact.Kind == release.KindImage && artifact.Component == component {
			return artifact.Digest
		}
	}
	return ""
}

func (publication publication) checkAgentImage(test *testing.T) (finding string, checkError error) {
	test.Helper()
	return publication.checkImage(test, release.ComponentAgent)
}

func (publication publication) checkHubImage(test *testing.T) (finding string, checkError error) {
	test.Helper()
	return publication.checkImage(test, release.ComponentHub)
}

func (publication publication) checkImage(test *testing.T, component string) (finding string, checkError error) {
	test.Helper()
	image := fmt.Sprintf("%s:v%s", publication.image(component), publication.version)
	digest, platforms, fetchError := fetchImage(test, publication.tools, image, publication.skopeoOptions...)
	if fetchError != nil {
		return "", fetchError
	}
	var problems []error
	if wantDigest := publication.manifestDigest(component); digest != wantDigest {
		problems = append(problems, fmt.Errorf("%s has the digest %s, and the manifest lists %q", image, digest, wantDigest))
	}
	if platforms != imagePlatforms {
		problems = append(problems, fmt.Errorf("%s is for %q, want %q", image, platforms, imagePlatforms))
	}
	return fmt.Sprintf("%s was fetched whole without an account, for %s, with the manifest's digest %s", image, platforms, digest), errors.Join(problems...)
}

// checkComposeFile compares the file with the source code's, in which only the image's line is
// to fill in. Neither the signature nor the manifest covers it.
func (publication publication) checkComposeFile(test *testing.T) (finding string, checkError error) {
	test.Helper()
	template, readError := os.ReadFile("../../deploy/compose.yaml")
	if readError != nil {
		return "", readError
	}
	image := fmt.Sprintf("%s:v%s@%s", publication.image(release.ComponentHub), publication.version, publication.manifestDigest(release.ComponentHub))
	composeFile := string(publication.files["compose.yaml"])
	if composeFile != replaceOnce(test, string(template), imageLine(test, string(template)), fmt.Sprintf("    image: %q\n", image)) {
		return "", fmt.Errorf("it isn't deploy/compose.yaml, which has to be the release's, with the image %s; its images are %q", image, imageLinePattern.FindAllString(composeFile, -1))
	}
	return fmt.Sprintf("it's deploy/compose.yaml with the image %s, with the manifest's digest", image), nil
}

// startHub starts the hub with the published compose file, as docs/installing-the-hub.md
// says, and creates its first admin. It returns the fingerprint of the hub's certificate.
func (publication publication) startHub(test *testing.T) (host hubHost, fingerprint string) {
	test.Helper()
	guide := readInstallationGuide(test)
	composeFile := string(publication.files["compose.yaml"])
	host = startHubHost(test, hubReleases{network: publication.network, registryAddress: publication.insecureRegistry}, composeFile)
	host.enterFolder(test, guide.makeFolder)
	host.writeComposeFile(test, composeFile)
	host.mustRun(test, guide.start)
	fingerprint = host.waitUntilServing(test)
	logs := host.mustRun(test, guide.showLog)
	if !strings.Contains(logs, fingerprint) {
		test.Fatalf("WRONG: 5. the hub: a browser sees the certificate %s, which isn't in the log:\n%s", fingerprint, logs)
	}
	host.setUp(test, logs)
	return host, fingerprint
}

// checkHubRelease fails unless the hub says that its release is verified.
func (publication publication) checkHubRelease(test *testing.T, host hubHost) error {
	test.Helper()
	answer := host.send(test, http.MethodGet, "/api/v1/release", "", http.StatusOK)
	reported := decodeAnswer[struct{ Status, Version string }](test, answer)
	if reported.Status != "verified" || reported.Version != "v"+publication.version {
		return fmt.Errorf("the hub says about its release %s, want that v%s is verified", answer, publication.version)
	}
	return nil
}

// checkHubSettings fails unless the hub, on which nobody entered anything, has the addresses
// of its own release.
func (publication publication) checkHubSettings(test *testing.T, host hubHost) error {
	test.Helper()
	answer := host.send(test, http.MethodGet, settingsPath, "", http.StatusOK)
	reported := decodeAnswer[struct{ ReleaseFilesURL, AgentImageRepository string }](test, answer)
	if wantImage := publication.image(release.ComponentAgent); reported.ReleaseFilesURL != publication.filesURL || reported.AgentImageRepository != wantImage {
		return fmt.Errorf("the hub has the settings %s, want %s and %s", answer, publication.filesURL, wantImage)
	}
	return nil
}

// startAgent adds the hub's own machine to it, as the page says, and starts the agent with the
// compose file that the hub makes.
func (publication publication) startAgent(test *testing.T, host hubHost) (agentHost hubHost, machineID string) {
	test.Helper()
	registration := jsonBody(map[string]any{"address": host.Address, "displayName": "Hub", "platform": "docker"})
	answer := host.send(test, http.MethodPost, machinesPath, registration, http.StatusCreated)
	credentials := decodeAnswer[struct {
		MachineID, Bundle string
		BundleProblem     json.RawMessage
	}](test, answer)
	if imageError := publication.checkAgentComposeFile(credentials.Bundle); imageError != nil {
		test.Fatalf("WRONG: 6. the agent: %v; the hub's problem: %s", imageError, credentials.BundleProblem)
	}

	agentHost = host
	agentHost.enterFolder(test, readInstallationGuide(test).makeAgentFolder)
	agentHost.writeComposeFile(test, credentials.Bundle)
	// The container has no D-Bus. The agent doesn't use it yet, so an empty file does.
	host.MustRun(test, "mkdir", "-p", "/var/run/dbus")
	host.WriteFile(test, "/var/run/dbus/system_bus_socket", "")
	agentHost.mustRun(test, "docker compose up -d")
	return agentHost, credentials.MachineID
}

// checkAgentComposeFile fails unless the compose file that the hub made for the agent has the
// manifest's image. The file has a token, so the error leaves it out.
func (publication publication) checkAgentComposeFile(composeFile string) error {
	wantImage := fmt.Sprintf("%s@%s", publication.image(release.ComponentAgent), publication.manifestDigest(release.ComponentAgent))
	if !strings.Contains(composeFile, fmt.Sprintf("image: %q\n", wantImage)) {
		return fmt.Errorf("its compose.yaml doesn't have the image %s", wantImage)
	}
	return nil
}

// checkAgent fails unless the hub says that the machine is up, with an agent of the release.
func (publication publication) checkAgent(test *testing.T, host hubHost, machineID string) error {
	test.Helper()
	answer := host.send(test, http.MethodGet, machinesPath, "", http.StatusOK)
	for _, machine := range decodeAnswer[struct {
		Machines []struct {
			ID, State string
			Agent     struct{ Version string }
		}
	}](test, answer).Machines {
		if machine.ID == machineID && machine.State == "up" && machine.Agent.Version == "v"+publication.version {
			return nil
		}
	}
	return fmt.Errorf("the hub has the machines %s, want %s up with an agent of v%s", answer, machineID, publication.version)
}
