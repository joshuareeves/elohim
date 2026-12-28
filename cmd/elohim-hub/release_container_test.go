//go:build integration

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"elohim/internal/hub/accounts/accountstest"
	"elohim/internal/shared/containertest"
	"elohim/internal/shared/release"
)

// Integration tests for spec m2/release-workflow, ACs 3, 8, 9 and 11: tools/build-release.sh, as
// the release workflow runs it, but with a registry of the test's. AC numbers refer to that
// spec.

const (
	// releaseServer is where these releases say that their files are. Nothing answers there,
	// so that their hubs contact nobody. The owner's name has capitals, as one on GitHub can.
	releaseServer, releaseRepository = "https://127.0.0.1:1", "Test-Owner/elohim"
	releaseFilesURL                  = releaseServer + "/" + releaseRepository + "/releases/download"
	// releaseImageOwner is the owner in the images' names.
	releaseImageOwner = "test-owner"
	// uiBuildMark is a file that the stand-in for Task leaves beside the release's folder.
	uiBuildMark = "ui-built"
	// imagePlatforms are what each image has to be for.
	imagePlatforms = "linux/amd64 linux/arm64"
)

// dockerStandIn is the docker command that the script finds. It runs the script's commands
// with the Docker of the test's builder, which gets the files for them at the same paths:
// the Docker of this machine may be too old for them. The builder can't reach the registry
// that the Dockerfile's image comes from.
const dockerStandIn = `#!/bin/sh
set -eu
[ "$1 $2" = "buildx build" ]
shift 2
for context in "$@"; do :; done
[ "$context" != - ] || context=$PWD/deploy
tar -c -C / "${PWD#/}/deploy" "${context#/}" | "$realDocker" exec --interactive "$builderId" tar -x -C /
exec "$realDocker" exec --interactive --workdir "$PWD" "$builderId" docker buildx build --build-context "certificates=$certificatesFolder" "$@"
`

// taskStandIn is the task command that the script finds. It doesn't build the UI: task check
// has done that before the tests, which read what it writes. It notes that the script asked
// for it, and refuses if the hub is built already.
const taskStandIn = `#!/bin/sh
set -eu
[ "$*" = web-build ]
[ -z "$(ls "$outputFolder/hub")" ]
touch "$outputFolder/../` + uiBuildMark + `"
`

// runBuildScript runs tools/build-release.sh for the release of a version, with more options.
// Its Docker is that of builder. environment holds NAME=value entries that it gets besides this
// process's own. It returns the folder that the release is in, and what the script says.
func runBuildScript(test *testing.T, builder containertest.Container, environment []string, options ...string) (folder, output string, runError error) {
	test.Helper()
	realDocker, lookError := exec.LookPath("docker")
	if lookError != nil {
		test.Fatal(lookError)
	}
	standInFolder := test.TempDir()
	for name, content := range map[string]string{"docker": dockerStandIn, "task": taskStandIn} {
		//nolint:gosec // G306: a program has to be executable, and has no secrets.
		if writeError := os.WriteFile(filepath.Join(standInFolder, name), []byte(content), 0o700); writeError != nil {
			test.Fatal(writeError)
		}
	}
	folder = filepath.Join(test.TempDir(), "release")
	arguments := append([]string{"--repository", releaseRepository, "--server", releaseServer, "--output", folder}, options...)
	//nolint:gosec // G204: the arguments are the tests' own.
	script := exec.CommandContext(test.Context(), "../../tools/build-release.sh", arguments...)
	script.Env = append(os.Environ(), fmt.Sprintf("PATH=%s:%s", standInFolder, os.Getenv("PATH")), "realDocker="+realDocker, "builderId="+builder.ID,
		"certificatesFolder="+certificatesFolder, "outputFolder="+folder)
	script.Env = append(script.Env, environment...)
	scriptOutput, runError := script.CombinedOutput()
	return folder, string(scriptOutput), runError
}

// buildRelease builds the release of the version on builder, for registryAddress, and returns
// the folder with it. environment and options are more for runBuildScript.
func buildRelease(test *testing.T, builder containertest.Container, registryAddress, version string, environment []string, options ...string) (folder string) {
	test.Helper()
	changeListPath := filepath.Join(test.TempDir(), "CHANGELOG.md")
	if writeError := os.WriteFile(changeListPath, fmt.Appendf(nil, "## %s\n\nNew in %s.\n", version, version), 0o600); writeError != nil {
		test.Fatal(writeError)
	}
	folder, output, buildError := runBuildScript(test, builder, environment, append([]string{"--version", version, "--registry", registryAddress, "--change-list", changeListPath}, options...)...)
	if buildError != nil {
		test.Fatalf("building the release %s: %v\n%s", version, buildError, output)
	}
	return folder
}

// overlayFlag returns the flag with which Go builds as if the file at path, seen from this folder,
// had this content. The path itself isn't touched, and there needn't be a file.
func overlayFlag(test *testing.T, path string, content []byte) string {
	test.Helper()
	absolutePath, pathError := filepath.Abs(path)
	if pathError != nil {
		test.Fatal(pathError)
	}
	folder := test.TempDir()
	contentPath, overlayPath := filepath.Join(folder, "content"), filepath.Join(folder, "overlay.json")
	overlay := jsonBody(map[string]any{"Replace": map[string]string{absolutePath: contentPath}})
	if writeError := errors.Join(os.WriteFile(contentPath, content, 0o600), os.WriteFile(overlayPath, []byte(overlay), 0o600)); writeError != nil {
		test.Fatal(writeError)
	}
	return "-overlay=" + overlayPath
}

// readReleaseFile returns a file of the release in folder.
func readReleaseFile(test *testing.T, folder, name string) string {
	test.Helper()
	content, readError := os.ReadFile(filepath.Clean(filepath.Join(folder, name)))
	if readError != nil {
		test.Fatal(readError)
	}
	return string(content)
}

// imageDigests returns the digests of both images from the manifest of the release in folder,
// by component.
func imageDigests(test *testing.T, folder string) map[string]string {
	test.Helper()
	manifest, parseError := release.ParseManifest([]byte(readReleaseFile(test, folder, "manifest.json")))
	if parseError != nil {
		test.Fatal(parseError)
	}
	digests := map[string]string{}
	for _, artifact := range manifest.Artifacts {
		if artifact.Kind == release.KindImage {
			digests[artifact.Component] = artifact.Digest
		}
	}
	return digests
}

// upload uploads both images of the release in folder to the registry, as the workflow does.
func (releases hubReleases) upload(test *testing.T, folder, version string) {
	test.Helper()
	for _, component := range []string{release.ComponentAgent, release.ComponentHub} {
		archivePath := fmt.Sprintf("/%s-%s.tar", component, version)
		releases.builder.WriteFile(test, archivePath, readReleaseFile(test, folder, component+"-image.tar"))
		// The test's registry has no TLS.
		releases.builder.MustRun(test, "skopeo", "copy", "--all", "--preserve-digests", "--dest-tls-verify=false",
			"oci-archive:"+archivePath, fmt.Sprintf("docker://%s:v%s", releases.image(component), version))
	}
}

// image returns the name of a component's image, without tag and digest.
func (releases hubReleases) image(component string) string {
	return fmt.Sprintf("%s/%s/elohim-%s", releases.registryAddress, releaseImageOwner, component)
}

// AC-3: the release has its files, its page and both images, and nothing else. The UI is built
// before the hub. AC-8: the image's line on the page is the one in the compose file. AC-9: the
// compose file is the one in the repository, with nothing left to fill in.
func checkReleaseFolder(test *testing.T, releases hubReleases) {
	folder := releases.folders[olderVersion]
	var files []string
	if walkError := filepath.WalkDir(folder, func(path string, entry fs.DirEntry, entryError error) error {
		if entryError == nil && !entry.IsDir() {
			files = append(files, strings.TrimPrefix(path, folder+"/"))
		}
		return entryError
	}); walkError != nil {
		test.Fatal(walkError)
	}
	want := []string{
		"agent-image.tar", "binaries/elohim-agent-linux-amd64", "binaries/elohim-agent-linux-arm64", "binaries/elohim-agent-windows-amd64.exe",
		"compose.yaml", "hub/elohim-hub-linux-amd64", "hub/elohim-hub-linux-arm64", "hub-image.tar", "manifest.json", "page.md",
	}
	if !slices.Equal(files, want) {
		test.Errorf("the release has the files %q, want %q", files, want)
	}
	if _, inspectError := os.Stat(filepath.Join(filepath.Dir(folder), uiBuildMark)); inspectError != nil {
		test.Errorf("the UI wasn't built: %v", inspectError)
	}

	template, readError := os.ReadFile("../../deploy/compose.yaml")
	if readError != nil {
		test.Fatal(readError)
	}
	composeFile := releases.composeFile(test, olderVersion)
	wantLine := fmt.Sprintf("    image: \"%s:v%s@%s\"\n", releases.image(release.ComponentHub), olderVersion, releases.digests[olderVersion])
	if wantFile := replaceOnce(test, string(template), imageLine(test, string(template)), wantLine); composeFile != wantFile {
		test.Errorf("the compose file is\n%s\nwant\n%s", composeFile, wantFile)
	}
	page := readReleaseFile(test, folder, "page.md")
	for _, wantPart := range []string{
		fmt.Sprintf("## What's new\n\nNew in %s.\n", olderVersion), "\n" + wantLine,
		fmt.Sprintf("(%s/%s/blob/v%s/docs/installing-the-hub.md)", releaseServer, releaseRepository, olderVersion),
	} {
		if !strings.Contains(page, wantPart) {
			test.Errorf("the page doesn't have %q:\n%s", wantPart, page)
		}
	}
}

// fetchImage fetches an image, for all its platforms, with the Skopeo of machine and without an
// account. It returns its digest and its platforms, in the form of imagePlatforms. The digest is
// that of the index, which names all other parts by theirs, and Skopeo compares those. options
// are more options of skopeo copy.
func fetchImage(test *testing.T, machine containertest.Container, image string, options ...string) (digest, platforms string, fetchError error) {
	test.Helper()
	folder := machine.MustRun(test, "mktemp", "-d")
	arguments := append([]string{"skopeo", "copy", "--all", "--preserve-digests", "--src-no-creds"}, options...)
	if result := machine.Run(test, containertest.Command{Arguments: append(arguments, "docker://"+image, "dir:"+folder)}); result.ExitCode != 0 {
		return "", "", fmt.Errorf("%s can't be fetched without an account: %s", image, result.Output)
	}
	var index struct {
		Manifests []struct {
			Platform struct{ OS, Architecture string }
		}
	}
	if decodeError := json.Unmarshal([]byte(machine.MustRun(test, "cat", folder+"/manifest.json")), &index); decodeError != nil {
		return "", "", fmt.Errorf("reading the index of %s: %w", image, decodeError)
	}
	platformNames := make([]string, 0, len(index.Manifests))
	for _, manifest := range index.Manifests {
		platform := fmt.Sprintf("%s/%s", manifest.Platform.OS, manifest.Platform.Architecture)
		if platform != "unknown/unknown" { // what the builder says about how it built them
			platformNames = append(platformNames, platform)
		}
	}
	slices.Sort(platformNames)
	checksumLine := machine.MustRun(test, "sha256sum", folder+"/manifest.json")
	return "sha256:" + strings.Fields(checksumLine)[0], strings.Join(platformNames, " "), nil
}

// AC-3: fetched from the registry, both images have the digest of the manifest and are for
// both platforms. AC-5 of m2/hub-image: the hub's image has the user, the label and no
// declared volumes, as users' files rely on.
func checkReleasedImages(test *testing.T, releases hubReleases) {
	digests := imageDigests(test, releases.folders[olderVersion])
	for component, wantUser := range map[string]string{release.ComponentAgent: "", release.ComponentHub: packagedOwner} {
		image := fmt.Sprintf("%s:v%s", releases.image(component), olderVersion)
		digest, platforms, fetchError := fetchImage(test, releases.builder, image, "--src-tls-verify=false")
		if fetchError != nil {
			test.Fatal(fetchError)
		}
		if digest != digests[component] {
			test.Errorf("the registry has the %s's image with the digest %s, want the manifest's %s", component, digest, digests[component])
		}
		if platforms != imagePlatforms {
			test.Errorf("the %s's image is for %q, want %q", component, platforms, imagePlatforms)
		}

		for _, architecture := range []string{"amd64", "arm64"} {
			var imageSettings struct {
				Architecture string
				Config       struct {
					User    string
					Labels  map[string]string
					Volumes map[string]struct{}
				}
			}
			imageDescription := releases.builder.MustRun(test, "skopeo", "inspect", "--config", "--tls-verify=false", "--override-os", "linux", "--override-arch", architecture, "docker://"+image)
			if decodeError := json.Unmarshal([]byte(imageDescription), &imageSettings); decodeError != nil {
				test.Fatal(decodeError)
			}
			settings := imageSettings.Config
			if imageSettings.Architecture != architecture || settings.User != wantUser || settings.Labels["elohim.component"] != component || len(settings.Volumes) > 0 {
				test.Errorf("the %s's image for %s has these settings, want that architecture, the user %q, the component's label and no volumes:\n%s", component, architecture, wantUser, imageDescription)
			}
		}
	}
}

// AC-11: the released programs have the version and both addresses.
func checkReleasedPrograms(test *testing.T, releases hubReleases) {
	checkBuiltPrograms(test, releases.folders[olderVersion], olderVersion, releaseFilesURL, releases.image(release.ComponentAgent))
}

// TestBuiltRelease is how the release workflow starts the programs that it has built, before
// the owner approves them. builtReleaseVariable is the folder with the release; the version
// and the repository are in the workflow's own variables. Everywhere else it's skipped, and
// checkReleasedPrograms checks a release of the tests' own.
func TestBuiltRelease(test *testing.T) {
	const builtReleaseVariable = "ELOHIM_BUILT_RELEASE"
	folder := os.Getenv(builtReleaseVariable)
	if folder == "" {
		test.Skipf("%s is not set: the release workflow sets it.", builtReleaseVariable)
	}
	repository := os.Getenv("GITHUB_REPOSITORY")
	owner, _, _ := strings.Cut(repository, "/")
	checkBuiltPrograms(test, folder, os.Getenv("releaseVersion"),
		fmt.Sprintf("https://github.com/%s/releases/download", repository), fmt.Sprintf("ghcr.io/%s/elohim-agent", strings.ToLower(owner)))
}

// checkBuiltPrograms starts the hub of the release in folder with nothing entered, and fails
// the test unless it has the version and both addresses. Go doesn't report a misspelled name
// in a flag, so only the running program shows it. The agent has to have the version too.
func checkBuiltPrograms(test *testing.T, folder, version, wantFilesURL, wantAgentImage string) {
	test.Helper()
	recording := newHubRecording(test)
	process := startProgram(test, filepath.Join(folder, "hub", "elohim-hub-linux-"+runtime.GOARCH), nil,
		"ELOHIM_DATA_DIR="+recording.dataDirectory, "ELOHIM_LISTEN="+recording.address)
	waitUntilServing(test, process, recording.address)

	admin := recording.callerFrom("127.0.0.1")
	admin.sessionToken = accountstest.AddAdminSession(test, filepath.Join(recording.dataDirectory, "elohim.db"))
	answer, _ := recording.call(admin, http.MethodGet, settingsPath, "", http.StatusOK)
	reported := decodeAnswer[struct{ ReleaseFilesURL, AgentImageRepository string }](test, answer)
	if reported.ReleaseFilesURL != wantFilesURL || reported.AgentImageRepository != wantAgentImage {
		test.Errorf("the hub has the settings %s, want the addresses %s and %s that it was built with", answer, wantFilesURL, wantAgentImage)
	}
	process.stop(test)
	wantVersion := fmt.Sprintf(`"version":"v%s"`, version)
	if logs := process.standardOutput.String(); !strings.Contains(logs, wantVersion) {
		test.Errorf("the hub isn't version %s:\n%s", version, logs)
	}

	// It says its version once it waits for a hub, for which it needs a pin and a token. No hub
	// has these.
	agentProcess := startProgram(test, filepath.Join(folder, "binaries", "elohim-agent-linux-"+runtime.GOARCH), []string{"run", "--listen", "127.0.0.1:0"},
		"ELOHIM_AGENT_STATE_DIR="+filepath.Join(test.TempDir(), "state"),
		"ELOHIM_AGENT_HUB_PIN=sha256:"+strings.Repeat("0", 64), "ELOHIM_AGENT_TOKEN="+strings.Repeat("0", 64))
	containertest.WaitUntil(test, containedStartTimeout, "the agent to say its version", func() (progress string, isMet bool) {
		logs := agentProcess.standardOutput.String()
		return logs, strings.Contains(logs, wantVersion)
	})
	agentProcess.stop(test)
}

// AC-3: where Docker can't write the images into files, the build says so before it builds
// anything.
func TestReleaseBuildNeedsAnotherImageStore(test *testing.T) {
	test.Parallel()
	const registryAddress = "127.0.0.1:1" // nothing is uploaded
	builder := containertest.StartDockerHost(test, containertest.NewNetwork(test), registryAddress, containertest.ClassicStore)
	builder.MustRun(test, "mkdir", "-p", certificatesFolder)
	folder, output, buildError := runBuildScript(test, builder, nil, "--version", olderVersion, "--registry", registryAddress)
	checkBuildRefused(test, folder, output, buildError, "Docker couldn't write an image for several platforms into a file;")
}

// AC-3: without jq, which reads the images' digests, the build says so before it builds
// anything. A jq that fails as a missing command does stands in for no jq.
func TestReleaseBuildNeedsJq(test *testing.T) {
	failingJqFolder := test.TempDir()
	//nolint:gosec // G306: a program has to be executable, and has no secrets.
	if writeError := os.WriteFile(filepath.Join(failingJqFolder, "jq"), []byte("#!/bin/sh\nexit 127\n"), 0o700); writeError != nil {
		test.Fatal(writeError)
	}
	test.Setenv("PATH", fmt.Sprintf("%s:%s", failingJqFolder, os.Getenv("PATH")))
	// It doesn't get to Docker, for which this names no container.
	folder, output, buildError := runBuildScript(test, containertest.Container{}, nil, "--version", olderVersion, "--registry", "registry.example.com")
	checkBuildRefused(test, folder, output, buildError, "jq isn't installed or doesn't run.")
}

// checkBuildRefused fails the test unless the script ended with the message, and before it
// built anything.
func checkBuildRefused(test *testing.T, folder, output string, buildError error, wantMessage string) {
	test.Helper()
	if exitError, hasExited := errors.AsType[*exec.ExitError](buildError); !hasExited || exitError.ExitCode() != 1 || !strings.Contains(output, wantMessage) {
		test.Errorf("the script ended with %v, want exit code 1 and the message %q:\n%s", buildError, wantMessage, output)
	}
	if entries, listError := os.ReadDir(filepath.Dir(folder)); listError != nil || len(entries) > 0 {
		test.Errorf("the script made %v before it refused (%v)", entries, listError)
	}
}

// AC-3: a value that could add something to a command stops the script before it uses it, and
// so does a missing one.
func TestReleaseBuildChecksItsInputs(test *testing.T) {
	test.Parallel()
	const registry = "registry.example.com"
	for _, testCase := range []struct {
		name        string
		options     []string
		wantMessage string
	}{
		{"a version with another flag", []string{"--registry", registry, "--version", "0.3.0 -X main.other=value"}, "the version:"},
		{"no version", []string{"--registry", registry}, "--version is required"},
		{"a registry with another flag", []string{"--version", olderVersion, "--registry", registry + " -X main.other=value"}, "isn't the name of an image"},
		{"a repository with another flag", []string{"--version", olderVersion, "--repository", "owner/elohim -X main.other=value"}, "isn't an owner and a name"},
		{"an unknown option", []string{"--version", olderVersion, "--sign", "yes"}, "has no option --sign."},
		{"an option without a value", []string{"--version"}, "--version has no value."},
		{"no folder", []string{"--version", olderVersion, "--output", ""}, "--output is required."},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			test.Parallel()
			// It doesn't get to Docker, for which this names no container.
			folder, output, buildError := runBuildScript(test, containertest.Container{}, nil, testCase.options...)
			checkBuildRefused(test, folder, output, buildError, testCase.wantMessage)
		})
	}
}
