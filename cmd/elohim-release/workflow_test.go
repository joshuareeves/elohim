package main

import (
	"errors"
	"io"
	"io/fs"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

// Tests for spec m2/release-workflow of what .github/workflows/release.yml says. Its rights are
// checked by .semgrep/release.yml, and the tests in *_container_test.go run its steps. AC
// numbers refer to that spec, unless another one is named.

// workflow is what the tests look at in a workflow's file.
type workflow struct {
	Triggers any                    `yaml:"on"`
	Jobs     map[string]workflowJob `yaml:"jobs"`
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

func readWorkflow(test *testing.T, fileName string) workflow {
	test.Helper()
	var content workflow
	if parseError := yaml.Unmarshal([]byte(readFile(test, "../../.github/workflows/"+fileName)), &content); parseError != nil {
		test.Fatal(parseError)
	}
	return content
}

func readReleaseWorkflow(test *testing.T) workflow {
	test.Helper()
	return readWorkflow(test, "release.yml")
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
	needs := map[string]any{}
	for name, job := range jobs {
		needs[name] = job.Needs
		if job.Condition != "" {
			test.Errorf("the job %s has the condition %q, want none", name, job.Condition)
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

// Spec m2/first-release AC-1: weekly.yml does nothing but run the whole check, every Monday at
// 04:17 UTC. Nobody would notice a run that never comes. This and the job "check" of a release
// need check.yml to let other workflows start it.
func TestWholeCheckRunsWeekly(test *testing.T) {
	weekly := readWorkflow(test, "weekly.yml")
	if want := (map[string]any{"schedule": []any{map[string]any{"cron": "17 4 * * 1"}}}); !reflect.DeepEqual(weekly.Triggers, want) {
		test.Errorf("weekly.yml is started by %v, want %v", weekly.Triggers, want)
	}
	if want := (map[string]workflowJob{"check": {Uses: "./.github/workflows/check.yml"}}); !reflect.DeepEqual(weekly.Jobs, want) {
		test.Errorf("weekly.yml has the jobs %+v, want %+v", weekly.Jobs, want)
	}
	checkTriggers, _ := readWorkflow(test, "check.yml").Triggers.(map[string]any)
	if _, canBeCalled := checkTriggers["workflow_call"]; !canBeCalled {
		test.Errorf("check.yml is started by %v, want workflow_call among them", checkTriggers)
	}
}

// findAliases returns the line of each anchor and alias in any document of a YAML file.
func findAliases(content string) ([]int, error) {
	var lines []int
	var find func(node *yaml.Node)
	find = func(node *yaml.Node) {
		if node.Kind == yaml.AliasNode || node.Anchor != "" {
			lines = append(lines, node.Line)
		}
		for _, child := range node.Content {
			find(child)
		}
	}
	decoder := yaml.NewDecoder(strings.NewReader(content))
	for {
		var document yaml.Node
		if decodeError := decoder.Decode(&document); errors.Is(decodeError, io.EOF) {
			return lines, nil
		} else if decodeError != nil {
			return nil, decodeError
		}
		find(&document)
	}
}

// AC-10: nothing below .github/ has an anchor or alias. An alias repeats a value without its
// text, so the Semgrep rules for the key and the token don't see it.
func TestGitHubFilesHaveNoAliases(test *testing.T) {
	fileCount := 0
	walkError := filepath.WalkDir("../../.github", func(path string, entry fs.DirEntry, walkError error) error {
		if walkError != nil || entry.IsDir() {
			return walkError
		}
		fileCount++
		lines, parseError := findAliases(readFile(test, path))
		if parseError != nil {
			test.Errorf("%s: %v", path, parseError)
		}
		for _, line := range lines {
			test.Errorf("%s:%d has a YAML anchor or alias, want the value written out", path, line)
		}
		return nil
	})
	if walkError != nil || fileCount == 0 {
		test.Fatalf("%d files were read below .github/: %v", fileCount, walkError)
	}
}

// AC-10
func TestAliasesAreFound(test *testing.T) {
	for _, testCase := range []struct {
		name, content string
		wantLines     []int
	}{
		{"the signing key repeated", "- env: &keys\n    KEY: value\n- env: *keys\n", []int{1, 3}},
		{"the token repeated", "- GH_TOKEN: &token ${{ github.token }}\n- GH_TOKEN: *token # the same\n", []int{1, 2}},
		{"after a quoted key", "- env: &keys {KEY: value}\n- {\"name\": Fetch minisign, \"env\":*keys}\n", []int{1, 2}},
		{"a tagged anchor on its own line", "env:\n  !!map &keys\n  KEY: value\n", []int{2}},
		{"a tagged anchor after a dash", "- !!map &step\n  run: task check\n", []int{1}},
		{"after a quoted text over several lines", "name: \"start\nx: |\n\"\nfirst: &keys value\nsecond: *keys\n", []int{4, 5}},
		{"in a later document", "name: first\n---\nfirst: &keys value\nsecond: *keys\n", []int{3, 4}},
		{"a tag filter", "tags:\n  - v*\n  - \"*\"\n  - '**'\n", nil},
		{"commands and conditions", "- run: ls * && echo done >&2 &\n- run: |\n    *)\n    &>log task check\n    && echo *done\n" +
			"- if: github.ref == 'refs/heads/main' && github.event_name == 'push'\n", nil},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			lines, parseError := findAliases(testCase.content)
			if parseError != nil {
				test.Fatal(parseError)
			}
			if !slices.Equal(lines, testCase.wantLines) {
				test.Errorf("anchors and aliases are found in the lines %v, want %v", lines, testCase.wantLines)
			}
		})
	}
}
