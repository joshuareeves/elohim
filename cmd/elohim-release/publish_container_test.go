//go:build integration

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"elohim/internal/shared/containertest"
	"elohim/internal/shared/release"
)

// Integration tests for spec m2/release-workflow, ACs 6 and 7: the publish job's last step, as
// the workflow has it, with the real gh and skopeo, a real registry and a stand-in for GitHub.
// AC numbers refer to that spec.

// pageText is the text of a release's page. It has what a shell, gh or a regular expression
// could take for more than text.
const pageText = "@page.md $(false) `false` ${HOME}\n\n- What's \"new\" & \\1\n"

// jobUser runs the jobs, as on GitHub not as root. Each has the job's folder as its home, so
// that skopeo knows nothing from another job, as on a new machine.
const jobUser = "1001:1001"

// components are what a release has images of.
var components = []string{release.ComponentAgent, release.ComponentHub}

// releaseMachine is a machine that stands in for GitHub's. Tests share it.
type releaseMachine struct {
	containertest.Container
	network         containertest.Network
	registryAddress string
	// digests are those of the images on it, by the path of their archive.
	digests map[string]string
	// jobCount is how many folders for jobs there are.
	jobCount atomic.Int32
}

// archivePath is where the machine has the archive of a component's image. There are two
// images of each, by their content: "released" and "other".
func archivePath(content, component string) string {
	return fmt.Sprintf("/images/%s-%s.tar", content, component)
}

// startReleaseMachine starts the machine and builds the images there, as those of a release are
// built, but without a program in them.
func startReleaseMachine(test *testing.T) *releaseMachine {
	test.Helper()
	network := containertest.NewNetwork(test)
	registryAddress := containertest.StartRegistry(test, network)
	machine := &releaseMachine{
		Container: containertest.StartDockerHost(test, network, registryAddress, containertest.ContainerdStore),
		network:   network, registryAddress: registryAddress, digests: map[string]string{},
	}
	machine.MustRun(test, "mkdir", "/images", "/stand-ins")
	for _, component := range components {
		for _, content := range []string{"released", "other"} {
			path := archivePath(content, component)
			result := machine.Run(test, containertest.Command{
				Arguments: []string{"docker", "buildx", "build", "--platform", "linux/amd64,linux/arm64", "--output", "type=oci,dest=" + path, "-"},
				Input:     fmt.Sprintf("FROM scratch\nARG TARGETARCH\nLABEL content=\"%s %s $TARGETARCH\"\nWORKDIR /lib\n", content, component),
			})
			if result.ExitCode != 0 {
				test.Fatalf("building an image: %s", result.Output)
			}
			var index struct{ Manifests []struct{ Digest string } }
			if decodeError := json.Unmarshal([]byte(machine.MustRun(test, "tar", "-xO", "-f", path, "index.json")), &index); decodeError != nil || len(index.Manifests) != 1 {
				test.Fatalf("the archive has the images %v, want one (%v)", index.Manifests, decodeError)
			}
			machine.digests[path] = index.Manifests[0].Digest
		}
	}
	// The script waits before it tries again.
	machine.WriteFile(test, "/stand-ins/sleep", "#!/bin/sh\n")
	machine.MustRun(test, "chmod", "+x", "/stand-ins/sleep")
	return machine
}

// publishJob is a job that publishes a release to a GitHub of its own.
type publishJob struct {
	machine *releaseMachine
	gitHub  *standInGitHub
	version string
	// folder is the job's folder on the machine.
	folder string
	// assets are the release's files, by name.
	assets []gitHubAsset
}

// prepareJob makes the job of the version, with all its files. Nothing is published yet, and
// new packages are public.
func (machine *releaseMachine) prepareJob(test *testing.T, version string) *publishJob {
	test.Helper()
	folder := machine.makeFolder(test)
	job := &publishJob{
		machine: machine, version: version, folder: folder,
		gitHub: startGitHub(test, "Test-Owner-"+filepath.Base(folder), machine.network, machine.registryAddress),
	}
	job.gitHub.areNewPackagesPublic = true
	job.addFiles(test, version)
	return job
}

// makeFolder makes a new folder for a job on the machine, with the folders in it that the
// steps and the tests put files into.
func (machine *releaseMachine) makeFolder(test *testing.T) string {
	test.Helper()
	folder := fmt.Sprintf("/jobs/%d", machine.jobCount.Add(1))
	machine.MustRun(test, "mkdir", "-p", folder+"/dist/binaries", folder+"/signed", folder+"/stand-ins", folder+"/tools")
	return folder
}

// runStep runs the commands of a step in the folder, as GitHub does: with bash, which stops at
// the first error, and not as root. The folder can have stand-ins for other programs, in
// stand-ins.
func (machine *releaseMachine) runStep(test *testing.T, folder string, step workflowStep, environment ...string) containertest.Result {
	test.Helper()
	machine.MustRun(test, "chown", "-R", jobUser, folder)
	return machine.Run(test, containertest.Command{
		Arguments:   []string{"bash", "-e", "-c", `cd "$1"; PATH=$1/stand-ins:/stand-ins:$PATH; eval "$2"`, "bash", folder, step.Command},
		User:        jobUser,
		Environment: append([]string{"HOME=" + folder}, environment...),
	})
}

// addFiles puts the files of a version into the job's folder.
func (job *publishJob) addFiles(test *testing.T, version string) {
	test.Helper()
	machine := job.machine
	for _, component := range components {
		machine.MustRun(test, "cp", archivePath("released", component), fmt.Sprintf("%s/dist/%s-image.tar", job.folder, component))
	}
	manifestPath := filepath.Join(test.TempDir(), "manifest.json")
	if runError := run([]string{
		"manifest", "--version", version, "--binaries", writeBinaries(test), "--output", manifestPath,
		"--agent-image-digest", machine.digests[archivePath("released", release.ComponentAgent)],
		"--hub-image-digest", machine.digests[archivePath("released", release.ComponentHub)],
	}, io.Discard, io.Discard); runError != nil {
		test.Fatal(runError)
	}
	files := map[string]string{
		"compose.yaml": "services: {} # " + version + "\n", "manifest.json": readFile(test, manifestPath), "manifest.json.minisig": "the signature of " + version + "\n",
	}
	for name, content := range binaryContents {
		files["binaries/"+name] = content
	}
	for path, content := range files {
		machine.WriteFile(test, job.folder+"/dist/"+path, content)
		job.assets = append(job.assets, gitHubAsset{Name: filepath.Base(path), Digest: digestOf([]byte(content))})
	}
	sortAssets(job.assets)
	machine.WriteFile(test, job.folder+"/dist/page.md", pageText)
	machine.WriteFile(test, job.folder+"/tools/publish-release.sh", readFile(test, "../../tools/publish-release.sh"))
	machine.MustRun(test, "chmod", "+x", job.folder+"/tools/publish-release.sh")
	machine.WriteFile(test, job.folder+"/authority.pem", string(job.gitHub.authority))
}

func sortAssets(assets []gitHubAsset) {
	slices.SortFunc(assets, func(first, second gitHubAsset) int { return strings.Compare(first.Name, second.Name) })
}

// run runs the job's last step, as GitHub does.
func (job *publishJob) run(test *testing.T) containertest.Result {
	test.Helper()
	result := job.machine.runStep(test, job.folder, releaseStep(test, "publish", "Publish the release"),
		"GH_TOKEN="+publishToken, "releaseVersion="+job.version, "GITHUB_REPOSITORY="+job.gitHub.repository(),
		"HTTPS_PROXY="+job.gitHub.proxyURL, "SSL_CERT_FILE="+job.folder+"/authority.pem")
	if strings.Contains(result.Output, publishToken) {
		test.Errorf("the job says its token:\n%s", result.Output)
	}
	return result
}

// mustPublish runs the job, which has to succeed.
func (job *publishJob) mustPublish(test *testing.T) {
	test.Helper()
	if result := job.run(test); result.ExitCode != 0 {
		test.Fatalf("publishing %s ended with exit code %d:\n%s", job.version, result.ExitCode, result.Output)
	}
}

// checkRefused runs the job, which has to fail with the message and change nothing.
func (job *publishJob) checkRefused(test *testing.T, wantMessage string) {
	test.Helper()
	before := job.published(test)
	changesBefore := len(job.gitHub.changesSoFar())
	result := job.run(test)
	if result.ExitCode != 1 || !strings.Contains(result.Output, wantMessage) {
		test.Errorf("the job ended with exit code %d, want 1 and the message %q:\n%s", result.ExitCode, wantMessage, result.Output)
	}
	if changes := job.gitHub.changesSoFar()[changesBefore:]; len(changes) > 0 {
		test.Errorf("the job refused, but changed %q", changes)
	}
	job.checkPublished(test, before)
}

// published is all that others see of a repository, and its drafts.
type published struct {
	releases      []gitHubRelease
	newestRelease string
	// imageTags are the digests of both images, such as "hub:latest". Those that aren't there
	// are "".
	imageTags map[string]string
}

// published returns what is published, with the version's image tags and latest.
func (job *publishJob) published(test *testing.T) published {
	test.Helper()
	state := published{imageTags: map[string]string{}}
	for _, component := range components {
		for _, tag := range []string{"v" + job.version, "latest"} {
			state.imageTags[component+":"+tag] = job.gitHub.imageTag(component, tag)
		}
	}
	job.gitHub.mutex.Lock()
	defer job.gitHub.mutex.Unlock()
	state.newestRelease = job.gitHub.newestRelease
	for _, existing := range job.gitHub.releases {
		assets := append([]gitHubAsset(nil), existing.Assets...)
		sortAssets(assets)
		state.releases = append(state.releases, gitHubRelease{
			TagName: existing.TagName, Body: existing.Body, IsDraft: existing.IsDraft, IsPrerelease: existing.IsPrerelease, Assets: assets,
		})
	}
	return state
}

// finished is what has to be published once the job has ended well, on a GitHub that had
// nothing before. Only if isNewest is true, the tag latest and GitHub's mark are on it.
func (job *publishJob) finished(isNewest bool) published {
	digest := func(component string) string { return job.machine.digests[archivePath("released", component)] }
	tag := "v" + job.version
	state := published{
		releases:  []gitHubRelease{{TagName: tag, Body: pageText, IsPrerelease: strings.Contains(tag, "-"), Assets: job.assets}},
		imageTags: map[string]string{"agent:" + tag: digest("agent"), "hub:" + tag: digest("hub"), "agent:latest": "", "hub:latest": ""},
	}
	if isNewest {
		state.newestRelease, state.imageTags["hub:latest"] = tag, digest("hub")
	}
	return state
}

func (job *publishJob) checkPublished(test *testing.T, want published) {
	test.Helper()
	if state := job.published(test); !reflect.DeepEqual(state, want) {
		test.Errorf("GitHub has\n%+v\nwant\n%+v", state, want)
	}
}

// publishByHand puts a release with the files on GitHub, as an earlier run has.
func (job *publishJob) publishByHand(tag string, isDraft bool, assets []gitHubAsset) {
	job.gitHub.mutex.Lock()
	defer job.gitHub.mutex.Unlock()
	job.gitHub.addRelease(gitHubRelease{TagName: tag, IsDraft: isDraft, IsPrerelease: strings.Contains(tag, "-"), Assets: assets})
}

// uploadByHand uploads a component's image with the content under the tag, as an earlier run
// has. From then on it's a public package.
func (job *publishJob) uploadByHand(test *testing.T, content, component, tag string) {
	test.Helper()
	job.machine.MustRun(test, "skopeo", "copy", "--all", "--preserve-digests", "--dest-tls-verify=false",
		"oci-archive:"+archivePath(content, component), fmt.Sprintf("docker://%s/%s:%s", job.machine.registryAddress, job.gitHub.image(component), tag))
	job.gitHub.mutex.Lock()
	defer job.gitHub.mutex.Unlock()
	job.gitHub.packages[component] = true
}

// The steps of the release workflow, with the commands that it has for them.
func TestReleaseSteps(test *testing.T) {
	test.Parallel()
	machine := startReleaseMachine(test)
	for _, testCase := range []struct {
		name  string
		check func(*testing.T, *releaseMachine)
	}{
		{"the check of the tag", checkTagStep},
		{"the start of the built hub", checkStartStep},
		{"what the owner approves", checkSummaryStep},
		{"minisign", checkMinisignStep},
		{"the signature", checkSignStep},
		{"the first release", checkFirstRelease},
		{"stopped after each step", checkStopped},
		{"a leftover draft", checkLeftoverDraft},
		{"published already", checkPublishedAlready},
		{"an image tag that is taken", checkTakenImageTag},
		{"no clear answer about an image tag", checkUnclearImageTag},
		{"another image than uploaded", checkOtherImageFetched},
		{"uploads that are refused at first", checkRefusedUploads},
		{"the newest release", checkNewestRelease},
		{"files that the manifest doesn't list", checkFilesOfManifest},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			test.Parallel()
			testCase.check(test, machine)
		})
	}
}

// AC-6: where the packages don't exist yet and begin private, the job stops before the release
// appears and says what to do. Repeated, it publishes the release with its files and its page.
// AC-7: latest moves to it.
func checkFirstRelease(test *testing.T, machine *releaseMachine) {
	job := machine.prepareJob(test, "0.3.0")
	job.gitHub.areNewPackagesPublic = false
	result := job.run(test)
	imagePrefix := "ghcr.io/" + job.gitHub.image("")
	for _, wantMessage := range []string{
		fmt.Sprintf("nobody can fetch %sagent %shub.", imagePrefix, imagePrefix), "denied", fmt.Sprintf("https://github.com/%s?tab=packages", job.gitHub.owner),
		"Change visibility", "Re-run failed jobs",
	} {
		if result.ExitCode != 1 || !strings.Contains(result.Output, wantMessage) {
			test.Errorf("the job ended with exit code %d, want 1 and the message %q:\n%s", result.ExitCode, wantMessage, result.Output)
		}
	}
	want := job.finished(false)
	want.releases = nil
	job.checkPublished(test, want)

	job.gitHub.mutex.Lock()
	for component := range job.gitHub.packages {
		job.gitHub.packages[component] = true
	}
	job.gitHub.mutex.Unlock()
	job.mustPublish(test)
	job.checkPublished(test, job.finished(true))
}

// AC-6: wherever the job is stopped, repeating it ends in the same release with the same files.
// Its connection ends after each number of changes, so what GitHub has then is the same as when
// the machine vanishes.
func checkStopped(test *testing.T, machine *releaseMachine) {
	undisturbed := machine.prepareJob(test, "0.3.0")
	undisturbed.mustPublish(test)
	undisturbed.checkPublished(test, undisturbed.finished(true))
	changeCount := len(undisturbed.gitHub.changesSoFar())
	if changeCount < 15 { // both images with two platforms, the draft, six files, publishing, latest
		test.Fatalf("publishing made only the changes %q", undisturbed.gitHub.changesSoFar())
	}
	for stopAfter := 1; stopAfter <= changeCount; stopAfter++ {
		test.Run(fmt.Sprintf("%d of %d changes", stopAfter, changeCount), func(test *testing.T) {
			test.Parallel()
			job := machine.prepareJob(test, "0.3.0")
			job.gitHub.mutex.Lock()
			job.gitHub.changesUntilStop = stopAfter
			job.gitHub.mutex.Unlock()
			if result := job.run(test); result.ExitCode == 0 {
				test.Errorf("the job doesn't notice that its connection has ended:\n%s", result.Output)
			}
			if changes := job.gitHub.changesSoFar(); len(changes) != stopAfter {
				test.Errorf("the job made the changes %q, want %d", changes, stopAfter)
			}
			job.gitHub.mutex.Lock()
			job.gitHub.changesUntilStop = -1
			job.gitHub.mutex.Unlock()
			job.mustPublish(test)
			job.checkPublished(test, job.finished(true))
		})
	}
}

// AC-6: drafts of the same tag are replaced, whatever files they have. Others stay, also on
// another page of GitHub's list.
func checkLeftoverDraft(test *testing.T, machine *releaseMachine) {
	job := machine.prepareJob(test, "0.3.0")
	otherAssets := []gitHubAsset{{Name: "compose.yaml", Digest: digestOf([]byte("another file"))}}
	job.publishByHand("v0.3.0", true, otherAssets)
	job.publishByHand("v0.4.0", true, otherAssets)
	job.publishByHand("v0.3.0", true, job.assets)
	job.mustPublish(test)
	want := job.finished(true)
	want.releases = append([]gitHubRelease{{TagName: "v0.4.0", IsDraft: true, Assets: otherAssets}}, want.releases...)
	job.checkPublished(test, want)
}

// AC-6: a version that is published with other files is refused: with another one, with one
// missing and with one more. With the same files, only latest is left to do, and the images
// aren't uploaded again: they were deleted on purpose if they are gone.
func checkPublishedAlready(test *testing.T, machine *releaseMachine) {
	job := machine.prepareJob(test, "0.3.0")
	otherFile := gitHubAsset{Name: "compose.yaml", Digest: digestOf([]byte("another file"))}
	for name, assets := range map[string][]gitHubAsset{
		"another file": append(slices.DeleteFunc(slices.Clone(job.assets), func(asset gitHubAsset) bool { return asset.Name == otherFile.Name }), otherFile),
		"one missing":  job.assets[1:],
		"one more":     append(slices.Clone(job.assets), gitHubAsset{Name: "readme.txt", Digest: otherFile.Digest}),
		"no digest":    append(slices.Clone(job.assets[1:]), gitHubAsset{Name: job.assets[0].Name}),
	} {
		test.Run(name, func(test *testing.T) {
			job := machine.prepareJob(test, "0.3.0")
			job.publishByHand("v0.3.0", false, assets)
			job.checkRefused(test, "v0.3.0 is published already, with other files.")
		})
	}

	job.mustPublish(test)
	changesBefore := len(job.gitHub.changesSoFar())
	job.mustPublish(test)
	job.checkPublished(test, job.finished(true))
	for _, change := range job.gitHub.changesSoFar()[changesBefore:] {
		if !strings.HasPrefix(change, "PUT hub ") {
			test.Errorf("repeated after it had ended, the job changes %q", change)
		}
	}

	withoutImages := machine.prepareJob(test, "0.3.0")
	withoutImages.publishByHand("v0.3.0", false, withoutImages.assets)
	withoutImages.checkRefused(test, "can't be uploaded")
}

// AC-6: a version's image that is in the registry already is never replaced by another one.
// Neither image is uploaded then.
func checkTakenImageTag(test *testing.T, machine *releaseMachine) {
	for _, component := range components {
		test.Run(component, func(test *testing.T) {
			job := machine.prepareJob(test, "0.3.0")
			job.uploadByHand(test, "other", component, "v0.3.0")
			job.checkRefused(test, fmt.Sprintf("elohim-%s:v0.3.0 is published already, as another image", component))
		})
	}
	// Under another version, it doesn't matter.
	job := machine.prepareJob(test, "0.3.0")
	job.uploadByHand(test, "other", "hub", "v0.2.0")
	job.mustPublish(test)
	job.checkPublished(test, job.finished(true))
}

// AC-6: only a clear "not found" counts as free.
func checkUnclearImageTag(test *testing.T, machine *releaseMachine) {
	const isUnclear = "The registry doesn't say clearly whether"
	hubManifest := func(job *publishJob) string { return "GET ghcr.io/v2/" + job.gitHub.image("hub") + "/manifests/" }
	hubPackage := func(job *publishJob) string {
		return fmt.Sprintf("GET api.github.com/users/%s/packages/container/elohim-hub", job.gitHub.owner)
	}
	organizationsPackage := func(job *publishJob) string {
		return fmt.Sprintf("GET api.github.com/orgs/%s/packages/container/elohim-hub", job.gitHub.owner)
	}
	const deniedAnswer = `{"errors":[{"code":"DENIED","message":"requested access to the resource is denied"}]}`
	for _, testCase := range []struct {
		name     string
		isThere  bool // whether the hub's package exists
		request  func(*publishJob) string
		refusal  refusal
		isPassed bool
	}{
		{"an error of the registry", true, hubManifest, refusal{status: 500, body: "{}"}, false},
		{"too many requests", true, hubManifest, refusal{status: 400, body: `{"errors":[{"code":"TOOMANYREQUESTS","message":"too many requests"}]}`}, false},
		{"denied, but the package exists", true, hubManifest, refusal{status: 403, body: deniedAnswer}, false},
		{"not found", true, hubManifest, refusal{status: 404, body: `{"errors":[{"code":"MANIFEST_UNKNOWN","message":"manifest unknown"}]}`}, true},
		{"no package, and GitHub has an error", false, hubPackage, refusal{status: 500, body: "{}"}, false},
		{"no package, and GitHub doesn't tell", false, hubPackage, refusal{status: 403, body: "{}"}, false},
		{"the package is an organization's", false, organizationsPackage, refusal{status: 200, body: "{}"}, false},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			test.Parallel()
			job := machine.prepareJob(test, "0.3.0")
			if testCase.isThere {
				job.uploadByHand(test, "other", "hub", "v0.2.0")
			}
			testCase.refusal.times = 10 // skopeo tries some again
			if testCase.isPassed {
				testCase.refusal.times = 1
			}
			job.gitHub.refuse(testCase.request(job), testCase.refusal)
			if testCase.isPassed {
				job.mustPublish(test)
				job.checkPublished(test, job.finished(true))
				return
			}
			job.checkRefused(test, isUnclear)
		})
	}

	// The registry may also know who asks, but not the name. It has to be GitHub that says
	// there is no package.
	job := machine.prepareJob(test, "0.3.0")
	job.uploadByHand(test, "other", "hub", "v0.2.0")
	unknownName := refusal{status: 404, times: 1, body: `{"errors":[{"code":"NAME_UNKNOWN","message":"repository name not known to registry"}]}`}
	job.gitHub.refuse(hubManifest(job), unknownName)
	job.checkRefused(test, isUnclear)
	job.gitHub.refuse(hubManifest(job), unknownName)
	job.gitHub.refuse(hubPackage(job), refusal{status: 404, times: 1, body: "{}"})
	job.mustPublish(test)
	job.checkPublished(test, job.finished(true))
}

// AC-6: the images that users fetch have to have the digests of the manifest.
func checkOtherImageFetched(test *testing.T, machine *releaseMachine) {
	job := machine.prepareJob(test, "0.3.0")
	job.uploadByHand(test, "other", "hub", "v0.2.0")
	job.gitHub.mutex.Lock()
	job.gitHub.everybodysImage = "hub:v0.2.0"
	job.gitHub.mutex.Unlock()
	if result := job.run(test); result.ExitCode != 1 || !strings.Contains(result.Output, "The registry has another image as") {
		test.Errorf("the job ended with exit code %d, want 1 and that the registry has another image:\n%s", result.ExitCode, result.Output)
	}
	want := job.finished(false)
	want.releases = nil
	job.checkPublished(test, want)
}

// GitHub's registry can refuse the first images of a new package. The job tries again, but not
// for ever.
func checkRefusedUploads(test *testing.T, machine *releaseMachine) {
	for _, testCase := range []struct {
		refusedTimes int
		isPassed     bool
	}{{2, true}, {3, false}} {
		test.Run(fmt.Sprintf("%d times", testCase.refusedTimes), func(test *testing.T) {
			job := machine.prepareJob(test, "0.3.0")
			job.gitHub.refuse("PUT ghcr.io/v2/"+job.gitHub.image("agent")+"/manifests/",
				refusal{status: 403, times: testCase.refusedTimes, body: `{"errors":[{"code":"DENIED","message":"denied"}]}`})
			if testCase.isPassed {
				job.mustPublish(test)
				job.checkPublished(test, job.finished(true))
				return
			}
			job.checkRefused(test, "can't be uploaded")
		})
	}
}

// AC-7: only the highest version without a hyphen gets latest and GitHub's mark, also when its
// job is repeated after a higher one was published. A version with a hyphen is a pre-release.
func checkNewestRelease(test *testing.T, machine *releaseMachine) {
	for _, testCase := range []struct {
		version  string
		others   []string
		isNewest bool
	}{
		{"0.3.0-beta.1", nil, false},
		{"0.3.0-beta.1", []string{"v0.2.0"}, false},
		{"0.3.0", []string{"v0.2.9", "v0.3.0-beta.1", "v0.4.0-alpha.1", "another tag"}, true},
		{"0.10.0", []string{"v0.9.0", "v0.2.10"}, true},
		{"0.9.1", []string{"v0.9.0", "v0.8.0", "v0.10.0"}, false},
		{"1.0.0", []string{"v0.99.99"}, true},
	} {
		test.Run(fmt.Sprintf("%s after %s", testCase.version, testCase.others), func(test *testing.T) {
			test.Parallel()
			job := machine.prepareJob(test, testCase.version)
			var otherReleases []gitHubRelease
			for _, tag := range testCase.others {
				job.publishByHand(tag, false, nil)
				otherReleases = append(otherReleases, gitHubRelease{TagName: tag, IsPrerelease: strings.Contains(tag, "-")})
			}
			// A draft isn't a release so far.
			job.publishByHand("v9.0.0", true, nil)
			otherReleases = append(otherReleases, gitHubRelease{TagName: "v9.0.0", IsDraft: true})
			job.mustPublish(test)
			want := job.finished(testCase.isNewest)
			want.releases = append(otherReleases, want.releases...)
			job.checkPublished(test, want)
		})
	}

	// Stopped before latest, and repeated only after the next version was published.
	job := machine.prepareJob(test, "0.3.0")
	job.uploadByHand(test, "released", "hub", "v0.3.0")
	job.publishByHand("v0.3.0", false, job.assets)
	job.publishByHand("v0.4.0", false, nil)
	job.uploadByHand(test, "other", "hub", "latest")
	before := job.published(test)
	job.mustPublish(test)
	job.checkPublished(test, before)
}

// AC-6: what is published is what the manifest lists. The signature covers only the manifest, so
// the job compares the files with it before the first upload.
func checkFilesOfManifest(test *testing.T, machine *releaseMachine) {
	const otherPrograms = "The programs aren't exactly those of the manifest"
	for _, testCase := range []struct {
		name, command, wantMessage string
	}{
		{"another program", "echo more >> binaries/elohim-agent-linux-arm64", otherPrograms},
		{"a program missing", "rm binaries/elohim-agent-linux-arm64", otherPrograms},
		{"one program more", "echo more > binaries/elohim-hub-linux-amd64", otherPrograms},
		{"a hidden program", "echo more > binaries/.elohim-hub-linux-amd64", otherPrograms},
		{"programs swapped", "cd binaries; mv elohim-agent-linux-arm64 other; mv elohim-agent-linux-amd64 elohim-agent-linux-arm64; mv other elohim-agent-linux-amd64", otherPrograms},
		{"a folder", "mkdir binaries/more", "Is a directory"},
		{"another agent's image", "cp " + archivePath("other", "agent") + " agent-image.tar", "The agent's image has the digest " + machine.digests[archivePath("other", "agent")]},
		{"another hub's image", "cp " + archivePath("other", "hub") + " hub-image.tar", "The hub's image has the digest " + machine.digests[archivePath("other", "hub")]},
		{"an image missing", "rm hub-image.tar", "hub-image.tar"},
		{"no signature", "rm manifest.json.minisig", "manifest.json.minisig"},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			test.Parallel()
			job := machine.prepareJob(test, "0.3.0")
			machine.MustRun(test, "sh", "-e", "-c", `cd "$1"; eval "$2"`, "sh", job.folder+"/dist", testCase.command)
			job.checkRefused(test, testCase.wantMessage)
		})
	}
}
