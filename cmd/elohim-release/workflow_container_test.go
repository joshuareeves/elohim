//go:build integration

package main

import (
	"fmt"
	"strings"
	"testing"

	"elohim/internal/shared/release"
	"elohim/internal/shared/release/releasetest"
)

// Integration tests for spec m2/release-workflow, ACs 1, 3, 4 and 5: the steps of the release
// workflow before it publishes. AC numbers refer to that spec.

// writeStandIn puts a stand-in for a program into the folder, for the steps that run there.
func (machine *releaseMachine) writeStandIn(test *testing.T, folder, name, content string) {
	test.Helper()
	path := fmt.Sprintf("%s/stand-ins/%s", folder, name)
	machine.WriteFile(test, path, content)
	machine.MustRun(test, "chmod", "+x", path)
}

// AC-1: the workflow goes on only with a tag that elohim-release accepts, whose commit is on
// GitHub's main. The other reasons to stop are elohim-release's, whose tests have them.
func checkTagStep(test *testing.T, machine *releaseMachine) {
	const notOnMainMessage = "The commit of the tag v0.3.0 isn't on main, so nothing is released from it."
	for _, testCase := range []struct {
		name, commit, goExitCode, wantMessage string
		isPassed                              bool
	}{
		{"the newest commit of main", "origin/main", "0", "", true},
		{"an older commit of main", "origin/main~1", "0", "", true},
		{"a commit of another branch", "origin/other", "0", notOnMainMessage, false},
		// Such as after a commit that was never pushed to a branch.
		{"a commit of no branch", "tagged", "0", notOnMainMessage, false},
		{"a refused tag", "origin/main", "1", "refused by elohim-release", false},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			folder := machine.makeFolder(test)
			machine.MustRun(test, "sh", "-e", "-c", `
				cd "$1"
				git init --quiet --initial-branch main gitHub
				commit() { git -C gitHub -c user.name=test -c user.email=test@example.com commit --quiet --allow-empty --message "$1"; }
				commit first
				git -C gitHub checkout --quiet -b other
				commit other
				git -C gitHub checkout --quiet --detach main
				commit tagged
				git -C gitHub tag tagged
				git -C gitHub checkout --quiet main
				commit second
				git clone --quiet gitHub checkout
				git -C checkout checkout --quiet --detach "$2"
				git -C checkout branch --quiet --delete --force main
				mkdir checkout/tools checkout/stand-ins`, "sh", folder, testCase.commit)
			checkout := folder + "/checkout"
			machine.WriteFile(test, checkout+"/tools/versions.env", readFile(test, "../../tools/versions.env"))
			machine.writeStandIn(test, checkout, "go", "#!/bin/sh\necho \"$GOTOOLCHAIN $*\" > go.log\n[ \"$goExitCode\" = 0 ] || echo refused by elohim-release\nexit \"$goExitCode\"\n")
			result := machine.runStep(test, checkout, releaseStep(test, "start", "Check the tag"),
				"GITHUB_REF_NAME=v0.3.0", "GITHUB_OUTPUT="+checkout+"/output", "goExitCode="+testCase.goExitCode)
			if (result.ExitCode == 0) != testCase.isPassed || !strings.Contains(result.Output, testCase.wantMessage) {
				test.Errorf("the step ended with exit code %d, want success %t and the message %q:\n%s", result.ExitCode, testCase.isPassed, testCase.wantMessage, result.Output)
			}
			wantOutput := ""
			if testCase.isPassed {
				wantOutput = "version=0.3.0"
			}
			if output := machine.MustRun(test, "sh", "-c", `touch "$1"; cat "$1"`, "sh", checkout+"/output"); output != wantOutput {
				test.Errorf("the step has the output %q, want %q", output, wantOutput)
			}
			logged := machine.MustRun(test, "cat", checkout+"/go.log")
			if toolchain, arguments, _ := strings.Cut(logged, " "); !strings.HasPrefix(toolchain, "go1.") || arguments != "run ./cmd/elohim-release check --tag v0.3.0 --change-list CHANGELOG.md" {
				test.Errorf("the step runs go with %q, want the check of the tag, with a Go of versions.env", logged)
			}
		})
	}
}

// AC-3: the build ends unless the test that starts the built hub has passed. Go ends well also
// if it has skipped the test or doesn't know it.
func checkStartStep(test *testing.T, machine *releaseMachine) {
	step := releaseStep(test, "build", "Start the built hub, and read its version and its addresses")
	if want := "${{ github.workspace }}/dist"; step.Environment["ELOHIM_BUILT_RELEASE"] != want {
		test.Errorf("the hub is started from %q, want %q", step.Environment["ELOHIM_BUILT_RELEASE"], want)
	}
	for goOutput, isPassed := range map[string]bool{
		"=== RUN   TestBuiltRelease\\n--- PASS: TestBuiltRelease (1.00s)\\nPASS\\n": true,
		"=== RUN   TestBuiltRelease\\n--- FAIL: TestBuiltRelease (1.00s)\\nFAIL\\n": false,
		"=== RUN   TestBuiltRelease\\n--- SKIP: TestBuiltRelease (0.00s)\\nPASS\\n": false,
		"testing: warning: no tests to run\\nPASS\\n":                               false,
	} {
		folder := machine.makeFolder(test)
		machine.writeStandIn(test, folder, "go", "#!/bin/sh\nprintf '"+strings.ReplaceAll(goOutput, "---", "-%s")+"' --\n")
		if result := machine.runStep(test, folder, step, "RUNNER_TEMP="+folder); (result.ExitCode == 0) != isPassed {
			test.Errorf("the step ended with exit code %d, want success %t after go said:\n%s", result.ExitCode, isPassed, result.Output)
		}
	}
}

// AC-4: the run's page shows the version, the commit and the text of the release's page.
func checkSummaryStep(test *testing.T, machine *releaseMachine) {
	folder := machine.makeFolder(test)
	commit := machine.MustRun(test, "sh", "-e", "-c", `
		cd "$1"
		git init --quiet
		git -c user.name=test -c user.email=test@example.com commit --quiet --allow-empty --message first
		git rev-parse HEAD`, "sh", folder)
	machine.WriteFile(test, folder+"/dist/page.md", pageText)
	result := machine.runStep(test, folder, releaseStep(test, "build", "Show what the owner approves"),
		"releaseVersion=0.3.0", "GITHUB_SERVER_URL=https://github.com", "GITHUB_REPOSITORY=owner/elohim", "GITHUB_STEP_SUMMARY="+folder+"/summary.md")
	if result.ExitCode != 0 {
		test.Fatalf("the step ended with exit code %d:\n%s", result.ExitCode, result.Output)
	}
	want := fmt.Sprintf(`# Release 0.3.0

- **Version:** 0.3.0
- **Commit:** [%s](https://github.com/owner/elohim/commit/%s)
- **Checks:** GitHub asks for the approval only once all of them have passed.

The release's page will have this text:

---

%s`, commit, commit, strings.TrimSpace(pageText))
	if summary := machine.MustRun(test, "cat", folder+"/summary.md"); summary != want {
		test.Errorf("the run's page is\n%s\nwant\n%s", summary, want)
	}
}

// AC-5: a minisign with another SHA-256 than the one in the workflow isn't even unpacked.
func checkMinisignStep(test *testing.T, machine *releaseMachine) {
	step := releaseStep(test, "sign", "Fetch minisign")
	for _, isListed := range []bool{true, false} {
		folder := machine.makeFolder(test)
		checksum := strings.Fields(machine.MustRun(test, "sh", "-e", "-c", `
			cd "$1"
			mkdir -p minisign-linux/x86_64 minisign-linux/aarch64
			echo "for this machine" > minisign-linux/x86_64/minisign
			echo "for another one" > minisign-linux/aarch64/minisign
			tar -czf served.tar.gz minisign-linux
			rm -r minisign-linux
			sha256sum served.tar.gz`, "sh", folder))[0]
		machine.writeStandIn(test, folder, "curl", "#!/bin/sh\nfor address in \"$@\"; do :; done\necho \"$address\" > address\ncp served.tar.gz minisign.tar.gz\n")
		wantUnpacked := "for this machine"
		if !isListed {
			checksum, wantUnpacked = step.Environment["minisignSha256"], ""
		}
		result := machine.runStep(test, folder, step, "RUNNER_TEMP="+folder, "minisignVersion="+step.Environment["minisignVersion"], "minisignSha256="+checksum)
		if (result.ExitCode == 0) != isListed {
			test.Errorf("the step ended with exit code %d, want success %t:\n%s", result.ExitCode, isListed, result.Output)
		}
		if unpacked := machine.MustRun(test, "sh", "-c", `[ ! -e "$1" ] || cat "$1"`, "sh", folder+"/minisign"); unpacked != wantUnpacked {
			test.Errorf("minisign is %q, want %q", unpacked, wantUnpacked)
		}
		const wantAddress = "https://github.com/jedisct1/minisign/releases/download/0.12/minisign-0.12-linux.tar.gz"
		if address := machine.MustRun(test, "cat", folder+"/address"); address != wantAddress {
			test.Errorf("minisign is fetched from %s, want %s", address, wantAddress)
		}
	}
}

// AC-5: the hub accepts the signature that the step makes, and neither the key nor its password
// gets into the log or into a file. With another password, there is no signature. The test's
// minisign has the version that the workflow fetches.
func checkSignStep(test *testing.T, machine *releaseMachine) {
	wantVersion := "minisign " + releaseStep(test, "sign", "Fetch minisign").Environment["minisignVersion"]
	if version := machine.MustRun(test, "minisign", "-v"); version != wantVersion {
		test.Fatalf("the test signs with %q, but the workflow with %q", version, wantVersion)
	}
	const password = `the $password's "words"`
	keyFolder, folder := machine.makeFolder(test), machine.makeFolder(test)
	const makeKey = `cd "$1"; printf '%s\n%s\n' "$2" "$2" | minisign -G -p public -s secret > /dev/null`
	machine.MustRun(test, "sh", "-e", "-c", makeKey, "sh", keyFolder, password)
	secretKey := machine.MustRun(test, "cat", keyFolder+"/secret")
	keyLine := strings.Split(secretKey, "\n")[1]
	publicKey, parseError := release.ParsePublicKey(strings.Split(machine.MustRun(test, "cat", keyFolder+"/public"), "\n")[1])
	if parseError != nil {
		test.Fatal(parseError)
	}
	machine.MustRun(test, "rm", "-r", keyFolder)

	manifest := releasetest.Manifest(test, "0.3.0")
	machine.WriteFile(test, folder+"/signed/manifest.json", string(manifest))
	machine.MustRun(test, "sh", "-c", `cp "$(command -v minisign)" "$1"`, "sh", folder)
	step := releaseStep(test, "sign", "Sign the manifest")
	for _, testCase := range []struct {
		password string
		isRight  bool
	}{{"another password", false}, {password, true}} {
		result := machine.runStep(test, folder, step, "RUNNER_TEMP="+folder, "MINISIGN_SECRET_KEY="+secretKey, "MINISIGN_PASSWORD="+testCase.password)
		if (result.ExitCode == 0) != testCase.isRight || strings.Contains(result.Output, keyLine) || strings.Contains(result.Output, testCase.password) {
			test.Errorf("the step ended with exit code %d, want success %t, without the key and the password:\n%s", result.ExitCode, testCase.isRight, result.Output)
		}
		files := machine.MustRun(test, "ls", folder+"/signed")
		if hasSignature := files != "manifest.json"; hasSignature != testCase.isRight {
			test.Errorf("there are the files %q, want a signature %t", files, testCase.isRight)
		}
	}
	signature := machine.MustRun(test, "cat", folder+"/signed/manifest.json.minisig")
	if _, _, verifyError := release.Verify(manifest, []byte(signature+"\n"), []release.TrustedKey{publicKey}); verifyError != nil {
		test.Error(verifyError)
	}
	for _, secret := range []string{keyLine, password} {
		// Other jobs' files can go at the same time, which grep would report without the s.
		found := machine.MustRun(test, "sh", "-c", `grep -srlF -e "$1" /jobs /tmp /dev/shm || true`, "sh", secret)
		if found != "" {
			test.Errorf("a secret is in the files %q", found)
		}
	}
}
