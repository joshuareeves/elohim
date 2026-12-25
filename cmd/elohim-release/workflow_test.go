package main

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

// Tests for spec m2/release-workflow of what .github/workflows/release.yml says. Its rights are
// checked by .semgrep/release.yml, and the tests in *_container_test.go run its steps. AC
// numbers refer to that spec.

// workflow is what the tests look at in a workflow's file.
type workflow struct {
	Jobs map[string]workflowJob `yaml:"jobs"`
}

type workflowJob struct {
	// Needs is the name of a job or a list of them.
	Needs       any               `yaml:"needs"`
	Condition   string            `yaml:"if"`
	Uses        string            `yaml:"uses"`
	Outputs     map[string]string `yaml:"outputs"`
	Concurrency map[string]any    `yaml:"concurrency"`
	Steps       []workflowStep    `yaml:"steps"`
}

type workflowStep struct {
	Name        string            `yaml:"name"`
	ID          string            `yaml:"id"`
	Uses        string            `yaml:"uses"`
	Command     string            `yaml:"run"`
	Environment map[string]string `yaml:"env"`
	Inputs      map[string]string `yaml:"with"`
}

func readReleaseWorkflow(test *testing.T) workflow {
	test.Helper()
	var content workflow
	if parseError := yaml.Unmarshal([]byte(readFile(test, "../../.github/workflows/release.yml")), &content); parseError != nil {
		test.Fatal(parseError)
	}
	return content
}

// releaseStep returns the step with the name in a job of the release workflow.
func releaseStep(test *testing.T, jobName, stepName string) workflowStep {
	test.Helper()
	for _, step := range readReleaseWorkflow(test).Jobs[jobName].Steps {
		if step.Name == stepName {
			return step
		}
	}
	test.Fatalf("the job %s has no step %q", jobName, stepName)
	return workflowStep{}
}

// AC-1: everything else waits for the check of the tag. AC-2: the approval is only asked for
// once both the check, on Linux and Windows, and the build have passed. AC-5: nothing is
// published before the signature is checked. GitHub skips a job if one that it needs has
// failed or was skipped, unless it has a condition.
func TestReleaseJobsWaitForOthers(test *testing.T) {
	jobs := readReleaseWorkflow(test).Jobs
	needs, conditions := map[string]any{}, map[string]string{}
	for name, job := range jobs {
		needs[name] = job.Needs
		if job.Condition != "" {
			conditions[name] = job.Condition
		}
	}
	wantNeeds := map[string]any{
		"start": nil, "check": "start", "build": "start",
		"sign":    []any{"start", "check", "build"},
		"verify":  []any{"start", "build", "sign"},
		"publish": []any{"start", "build", "sign", "verify"},
	}
	if !reflect.DeepEqual(needs, wantNeeds) {
		test.Errorf("the jobs need %v, want %v", needs, wantNeeds)
	}
	if want := "./.github/workflows/check.yml"; jobs["check"].Uses != want {
		test.Errorf("the job check runs %q, want %s", jobs["check"].Uses, want)
	}
	// TRIAL: on the branch, everything ends after the build. Without it, no job has one.
	if want := map[string]string{"sign": "github.ref_type == 'tag'"}; !reflect.DeepEqual(conditions, want) {
		test.Errorf("the jobs have the conditions %v, want %v", conditions, want)
	}
}

// AC-3: a release is built with the version and the repository only. The other options of the
// script are for tests.
func TestReleaseIsBuiltForItsRepository(test *testing.T) {
	const want = `tools/build-release.sh --version "$releaseVersion" --repository "$GITHUB_REPOSITORY" --output dist`
	if step := releaseStep(test, "build", "Build the release"); step.Command != want {
		test.Errorf("the release is built with %q, want %q", step.Command, want)
	}
	for jobName, job := range readReleaseWorkflow(test).Jobs {
		for _, step := range job.Steps {
			for _, option := range []string{"--server", "--registry"} {
				if strings.Contains(step.Command, option) {
					test.Errorf("the job %s uses %s, which is for tests: %s", jobName, option, step.Command)
				}
			}
		}
	}
}

// AC-3, AC-5: a job hands over exactly the files that others need, and they find these by ID,
// so that a job that is repeated gets the same ones. They are kept for 35 days, longer than an
// approval can take.
func TestReleaseFilesAreHandedOver(test *testing.T) {
	jobs := readReleaseWorkflow(test).Jobs
	wantPaths := map[string]string{
		"files":     "dist/agent-image.tar\ndist/binaries\ndist/compose.yaml\ndist/hub-image.tar\ndist/page.md\n",
		"manifest":  "dist/manifest.json",
		"signature": "signed/manifest.json.minisig",
	}
	paths, fetchedIDs := map[string]string{}, map[string][]string{}
	for jobName, job := range jobs {
		for _, step := range job.Steps {
			switch action, _, _ := strings.Cut(step.Uses, "@"); action {
			case "actions/upload-artifact":
				paths[step.ID] = step.Inputs["path"]
				wantInputs := map[string]string{
					"name": step.ID + "-${{ github.run_attempt }}", "path": step.Inputs["path"], "if-no-files-found": "error", "retention-days": "35",
				}
				if !reflect.DeepEqual(step.Inputs, wantInputs) {
					test.Errorf("the job %s keeps its files with %v, want %v", jobName, step.Inputs, wantInputs)
				}
				if want := "${{ steps." + step.ID + ".outputs.artifact-id }}"; job.Outputs[step.ID] != want {
					test.Errorf("the job %s has the output %q for %s, want %s", jobName, job.Outputs[step.ID], step.ID, want)
				}
			case "actions/download-artifact":
				fetchedIDs[jobName] = append(fetchedIDs[jobName], step.Inputs["artifact-ids"])
			}
		}
	}
	if !reflect.DeepEqual(paths, wantPaths) {
		test.Errorf("the jobs keep %q, want %q", paths, wantPaths)
	}
	const files, manifest, signature = "${{ needs.build.outputs.files }}", "${{ needs.build.outputs.manifest }}", "${{ needs.sign.outputs.signature }}"
	wantFetchedIDs := map[string][]string{"sign": {manifest}, "verify": {manifest, signature}, "publish": {files, manifest, signature}}
	if !reflect.DeepEqual(fetchedIDs, wantFetchedIDs) {
		test.Errorf("the jobs fetch %v, want %v", fetchedIDs, wantFetchedIDs)
	}
}

// AC-6: two runs never publish at the same time, and none is cancelled for another. By default
// GitHub cancels one that waits when a third one comes:
// https://docs.github.com/en/actions/how-tos/write-workflows/choose-when-workflows-run/control-workflow-concurrency
func TestReleasesArePublishedOneByOne(test *testing.T) {
	concurrency := map[string]map[string]any{}
	for name, job := range readReleaseWorkflow(test).Jobs {
		if job.Concurrency != nil {
			concurrency[name] = job.Concurrency
		}
	}
	if want := (map[string]map[string]any{"publish": {"group": "publish-release", "queue": "max"}}); !reflect.DeepEqual(concurrency, want) {
		test.Errorf("the jobs have the concurrency %v, want %v", concurrency, want)
	}
}

// AC-5: the signature is checked with the version of the release.
func TestSignatureIsCheckedByReleaseTool(test *testing.T) {
	step := releaseStep(test, "verify", "Check the signature")
	command := strings.Fields(strings.ReplaceAll(step.Command, "\\\n", ""))
	want := strings.Fields(`go run ./cmd/elohim-release verify --version "$releaseVersion" --manifest signed/manifest.json --signature signed/manifest.json.minisig`)
	if first := slices.Index(command, "go"); first < 0 || !slices.Equal(command[first:], want) {
		test.Errorf("the signature is checked with %q, want %q", command, want)
	}
}
