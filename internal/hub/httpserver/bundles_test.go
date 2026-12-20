package httpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"elohim/internal/hub/bundles"
	"elohim/internal/hub/hubrelease"
	"elohim/internal/shared/release/releasetest"
)

// Tests for spec m1/install-bundles; AC numbers refer to it.

const dockerRequestBody = `{"platform": "docker"}`

// tokenInText finds a token anywhere in a text.
var tokenInText = regexp.MustCompile(`[0-9a-f]{64}`)

// useRelease gives the hub the verified release 0.3.0, or, if forged, a stored
// one that fails verification.
func (api *machineAPI) useRelease(test *testing.T, forged bool) {
	test.Helper()
	signer := releasetest.NewSigner(test)
	manifestFile := releasetest.Manifest(test, "0.3.0")
	signatureFile := signer.Sign(manifestFile)
	if forged {
		signatureFile = releasetest.NewSigner(test).Sign(manifestFile)
	}
	api.operations.release = loadedFetcher(test, api.mainDatabase, api.auditLog, "v0.3.0", signer, manifestFile, signatureFile)
}

func (api *machineAPI) setAgentImageRepository(test *testing.T, repository string) {
	test.Helper()
	_, updateError := api.mainDatabase.ExecContext(context.Background(), "UPDATE settings SET agent_image_repository = ?", repository)
	if updateError != nil {
		test.Fatal(updateError)
	}
}

func (api *machineAPI) setReleaseFilesURL(test *testing.T) {
	test.Helper()
	_, updateError := api.mainDatabase.ExecContext(context.Background(), "UPDATE settings SET release_files_url = 'https://example.com/releases'")
	if updateError != nil {
		test.Fatal(updateError)
	}
}

func (api *machineAPI) setReleaseRedirectServers(test *testing.T, encodedServers string) {
	test.Helper()
	_, updateError := api.mainDatabase.ExecContext(context.Background(), "UPDATE settings SET release_redirect_servers = ?", encodedServers)
	if updateError != nil {
		test.Fatal(updateError)
	}
}

func (api *machineAPI) setHubAddress(test *testing.T) {
	test.Helper()
	_, updateError := api.mainDatabase.ExecContext(context.Background(), "UPDATE settings SET hub_address = '192.0.2.10'")
	if updateError != nil {
		test.Fatal(updateError)
	}
}

// AC-2, AC-3, AC-4: registering a machine and issuing a token each return the
// bundle of the platform asked for, with the machine's port, that token and
// the verified release's hashes. It never holds the machine's display name,
// ID or address, and nothing else the hub keeps or answers holds it or the
// token.
func TestEnrollmentResponsesHoldTheInstallBundle(test *testing.T) {
	const displayName, address = `Cellar \"$(reboot)\" NAS`, "cellar.example.com"
	for platform, testCase := range map[string]struct {
		prepare func(test *testing.T, api *machineAPI)
		// wantLines returns what the bundle for a token holds, each once.
		wantLines func(token string) []string
		// bundleText is in every bundle for the platform.
		bundleText string
	}{
		"docker": {
			func(test *testing.T, api *machineAPI) {
				api.setAgentImageRepository(test, "ghcr.io/owner/elohim-agent")
			},
			func(token string) []string {
				return []string{
					fmt.Sprintf(`image: "ghcr.io/owner/elohim-agent@sha256:%s"`, strings.Repeat("d", 64)),
					fmt.Sprintf(`ELOHIM_AGENT_HUB_PIN: "%s"`, fixturePin),
					fmt.Sprintf(`ELOHIM_AGENT_TOKEN: "%s"`, token),
					`ELOHIM_AGENT_LISTEN: ":7480"`,
				}
			},
			"elohim-agent-state",
		},
		"linux": {
			func(test *testing.T, api *machineAPI) { api.setReleaseFilesURL(test) },
			func(token string) []string {
				return []string{
					fmt.Sprintf("hubPin='%s'", fixturePin),
					fmt.Sprintf("token='%s'", token),
					"agentPort='7480'",
					"amd64Url='https://example.com/releases/v0.3.0/elohim-agent-linux-amd64'",
					fmt.Sprintf("amd64Sha256='%s'", strings.Repeat("a", 64)),
					"arm64Url='https://example.com/releases/v0.3.0/elohim-agent-linux-arm64'",
					fmt.Sprintf("arm64Sha256='%s'", strings.Repeat("b", 64)),
				}
			},
			"ElohimInstaller",
		},
		"windows": {
			func(test *testing.T, api *machineAPI) {
				api.setReleaseFilesURL(test)
				api.setHubAddress(test)
			},
			func(token string) []string {
				return []string{
					fmt.Sprintf("$hubPin = '%s'", fixturePin),
					fmt.Sprintf("$token = '%s'", token),
					"$agentPort = '7480'",
					"$hubAddress = '192.0.2.10'",
					"$agentUrl = 'https://example.com/releases/v0.3.0/elohim-agent-windows-amd64.exe'",
					fmt.Sprintf("$agentSha256 = '%s'", strings.Repeat("c", 64)),
				}
			},
			"$ErrorActionPreference",
		},
	} {
		test.Run(platform, func(test *testing.T) {
			api := newMachineAPI(test)
			api.useRelease(test, false)
			testCase.prepare(test, api)

			registration := fmt.Sprintf(`{"address": "%s", "port": 7480, "displayName": "%s", "platform": "%s"}`, address, displayName, platform)
			response, registerLogs := serve(api.operations, newRequest(http.MethodPost, "/api/v1/machines", strings.NewReader(registration)))
			registered := api.checkCredentials(test, response, http.StatusCreated)
			response, issueLogs := serve(api.operations, newRequest(http.MethodPost, fmt.Sprintf("/api/v1/machines/%s/token", registered.MachineID),
				strings.NewReader(fmt.Sprintf(`{"platform": "%s"}`, platform))))
			reissued := api.checkCredentials(test, response, http.StatusOK)

			listBody, listedMachines := api.list(test)
			if len(listedMachines) != 1 || listedMachines[0].Platform != platform {
				test.Errorf("listed %+v, want one machine with the platform %s", listedMachines, platform)
			}
			auditEntries, encodeError := json.Marshal(api.auditRecords(test))
			if encodeError != nil {
				test.Fatal(encodeError)
			}
			elsewhere := strings.Join([]string{registerLogs, issueLogs, listBody, string(auditEntries)}, "\n")
			for _, issued := range []credentials{registered, reissued} {
				if issued.Bundle == nil {
					test.Fatalf("no bundle, but the problem %s", issued.BundleProblem)
				}
				for _, want := range testCase.wantLines(issued.Token) {
					if strings.Count(*issued.Bundle, want+"\n") != 1 {
						test.Errorf("the bundle is\n%s\nwant it to hold %s once", *issued.Bundle, want)
					}
				}
				for _, unwanted := range []string{"Cellar", "reboot", "cellar", issued.MachineID} {
					if strings.Contains(*issued.Bundle, unwanted) {
						test.Errorf("the bundle holds %q, which is the machine's display name, address or ID:\n%s", unwanted, *issued.Bundle)
					}
				}
				if strings.Contains(elsewhere, issued.Token) || strings.Contains(elsewhere, testCase.bundleText) {
					test.Errorf("the logs, the machine list or the audit log hold the token or the bundle:\n%s", elsewhere)
				}
			}
		})
	}
}

// AC-1: a shell script needs the release files URL, also with a verified
// release, and the response for a Linux machine says so beside the token.
func TestAShellScriptNeedsTheReleaseFilesURL(test *testing.T) {
	api := newMachineAPI(test)
	api.useRelease(test, false)
	registered := api.register(test, `{"address": "nas.example.com", "displayName": "NAS", "platform": "linux"}`)
	if problem := string(registered.BundleProblem); !strings.Contains(problem, `"missingSettings":["releaseFilesUrl"],"status":409`) {
		test.Errorf("bundleProblem %s, want status 409 with releaseFilesUrl missing", problem)
	}
}

// AC-1: a PowerShell script also needs the hub address, and the response for a
// Windows machine names both settings while neither has a value.
func TestAPowerShellScriptNeedsTheHubAddress(test *testing.T) {
	api := newMachineAPI(test)
	api.useRelease(test, false)
	registered := api.register(test, `{"address": "pc.example.com", "displayName": "PC", "platform": "windows"}`)
	if problem := string(registered.BundleProblem); !strings.Contains(problem, `"missingSettings":["releaseFilesUrl","hubAddress"],"status":409`) {
		test.Errorf("bundleProblem %s, want status 409 with releaseFilesUrl and hubAddress missing", problem)
	}
}

// AC-1, AC-3: a bundle that can't be made doesn't keep a machine from being
// registered or a token from being issued. The response has the token, and
// says what's missing as problem details with status 409.
func TestAMissingBundleComesBesideTheToken(test *testing.T) {
	settingMissing := `{"code":"settingMissing","detail":"The install bundle needs settings that have no value: agentImageRepository.",` +
		`"missingSettings":["agentImageRepository"],"status":409,"title":"Conflict","type":"about:blank"}`
	noVerifiedRelease := func(reasonMember string) string {
		return fmt.Sprintf(`{"code":"noVerifiedRelease","detail":"The hub has no verified release to install the agent from.",`+
			`%s"status":409,"title":"Conflict","type":"about:blank"}`, reasonMember)
	}
	cases := map[string]struct {
		prepare     func(test *testing.T, api *machineAPI)
		wantProblem string
	}{
		"no repository":                        {func(test *testing.T, api *machineAPI) { api.useRelease(test, false) }, settingMissing},
		"no repository on a development build": {func(*testing.T, *machineAPI) {}, settingMissing},
		"a development build": {func(test *testing.T, api *machineAPI) {
			api.setAgentImageRepository(test, "localhost:5000/elohim-agent")
		}, noVerifiedRelease(`"releaseReason":"developmentBuild",`)},
		"a release that fails verification": {func(test *testing.T, api *machineAPI) {
			api.setAgentImageRepository(test, "localhost:5000/elohim-agent")
			api.setReleaseFilesURL(test)
			api.useRelease(test, true)
		}, noVerifiedRelease(`"releaseReason":"signature",`)},
		"a release not fetched yet": {func(test *testing.T, api *machineAPI) {
			api.setAgentImageRepository(test, "localhost:5000/elohim-agent")
			api.setReleaseFilesURL(test)
			api.operations.release = loadedFetcher(test, api.mainDatabase, api.auditLog, "v0.3.0", releasetest.NewSigner(test), nil, nil)
		}, noVerifiedRelease("")},
	}
	for name, testCase := range cases {
		test.Run(name, func(test *testing.T) {
			api := newMachineAPI(test)
			testCase.prepare(test, api)
			registered := api.register(test, `{"address": "nas.example.com", "displayName": "NAS", "platform": "docker"}`)
			reissued := api.checkCredentials(test, api.post(fmt.Sprintf("/api/v1/machines/%s/token", registered.MachineID), dockerRequestBody), http.StatusOK)
			for _, issued := range []credentials{registered, reissued} {
				if string(issued.BundleProblem) != testCase.wantProblem {
					test.Errorf("bundleProblem %s, want %s", issued.BundleProblem, testCase.wantProblem)
				}
			}
			if _, listedMachines := api.list(test); len(listedMachines) != 1 || listedMachines[0].State != "awaitingEnrollment" {
				test.Errorf("listed %+v, want the machine awaiting enrollment", listedMachines)
			}
		})
	}
}

// verifyingRelease reports a release that couldn't be fetched the first time
// it's asked, and the same release verified from then on, as a fetcher does
// that gets it in between.
type verifyingRelease struct {
	verified hubrelease.Verified
	asked    bool
}

func (verifyingRelease) BuildVersion() string { return "v0.3.0" }

func (release *verifyingRelease) Status() hubrelease.Status {
	if release.asked {
		return hubrelease.Status{State: hubrelease.StateVerified, Verified: &release.verified}
	}
	release.asked = true
	return hubrelease.Status{State: hubrelease.StateFailed, Reason: hubrelease.ReasonUnreachable}
}

// AC-3: a response is made from one release status, so a release verified
// meanwhile can't leave it saying that there is none without saying why.
func TestTheBundleProblemComesFromOneReleaseStatus(test *testing.T) {
	api := newMachineAPI(test)
	api.setAgentImageRepository(test, "ghcr.io/owner/elohim-agent")
	api.setReleaseFilesURL(test)
	api.operations.release = &verifyingRelease{}
	registered := api.register(test, `{"address": "nas.example.com", "displayName": "NAS", "platform": "docker"}`)
	if !strings.Contains(string(registered.BundleProblem), `"releaseReason":"unreachable"`) {
		test.Errorf("bundleProblem %s, want the reason there was no release", registered.BundleProblem)
	}
}

// AC-1, AC-3: every problem code of the generator, and every reason there can
// be for having no verified release, is one the API declares.
func TestEveryBundleProblemIsDeclared(test *testing.T) {
	for _, code := range []bundles.ProblemCode{bundles.ProblemSettingMissing, bundles.ProblemNoVerifiedRelease, bundles.ProblemArtifactMissing} {
		problem := newBundleProblem(&bundles.UnavailableError{Code: code})
		if !problem.Code.Valid() || problem.Detail == "" {
			test.Errorf("the problem for %q is %+v, want a code the API declares and a detail", code, problem)
		}
	}
	for _, reason := range []hubrelease.Reason{
		hubrelease.ReasonDevelopmentBuild, hubrelease.ReasonNotConfigured, hubrelease.ReasonNotFound, hubrelease.ReasonUnreachable,
		hubrelease.ReasonTooLarge, hubrelease.ReasonSignature, hubrelease.ReasonVersionMismatch, hubrelease.ReasonParse,
		hubrelease.ReasonRedirectRefused,
	} {
		if !ReleaseReason(reason).Valid() {
			test.Errorf("the API doesn't declare the release reason %q", reason)
		}
	}
}

// AC-2: a token request needs a platform the hub knows and takes nothing
// else. A refused one is a 400 problem and leaves the machine's token as it
// was.
func TestIssueMachineTokenRejectsInvalidInput(test *testing.T) {
	cases := map[string]struct {
		body         string
		wantPointers []string
	}{
		"missing platform": {`{}`, []string{"/platform"}},
		"null platform":    {`{"platform": null}`, []string{"/platform"}},
		"unknown platform": {`{"platform": "plan9"}`, []string{"/platform"}},
		"a number":         {`{"platform": 1}`, []string{"/platform"}},
		"unknown field":    {`{"platform": "docker", "port": 7475}`, []string{"/port"}},
		"wrong case":       {`{"Platform": "docker"}`, []string{"/platform", "/Platform"}},
		"repeated name":    {`{"platform": "docker", "platform": "docker"}`, nil},
		"a string":         {`"docker"`, nil},
		"empty body":       {``, nil},
		"invalid UTF-8":    {"{\"platform\": \"docker\xff\"}", nil},
	}
	for name, testCase := range cases {
		test.Run(name, func(test *testing.T) {
			api := newMachineAPI(test)
			registered := api.register(test, `{"address": "nas.example.com", "displayName": "NAS", "platform": "docker"}`)
			response := api.post(fmt.Sprintf("/api/v1/machines/%s/token", registered.MachineID), testCase.body)
			checkProblem(test, response, http.StatusBadRequest)
			var problem Problem
			if decodeError := json.Unmarshal(response.Body.Bytes(), &problem); decodeError != nil {
				test.Fatal(decodeError)
			}
			var pointers []string
			if problem.Errors != nil {
				for _, fieldError := range *problem.Errors {
					pointers = append(pointers, fieldError.Pointer)
				}
			}
			if strings.Join(pointers, " ") != strings.Join(testCase.wantPointers, " ") {
				test.Errorf("errors point at %v, want %v", pointers, testCase.wantPointers)
			}
			if records := api.auditRecords(test); len(records) != 1 {
				test.Errorf("%d audit entries, want only the registration's: the token was replaced", len(records))
			}
		})
	}
}

// AC-1: the settings are read before a machine is stored or a token replaced,
// so failing to read them can't cost the caller a token.
func TestUnreadableSettingsChangeNothing(test *testing.T) {
	api := newMachineAPI(test)
	registered := api.register(test, `{"address": "nas.example.com", "displayName": "NAS", "platform": "docker"}`)
	if _, dropError := api.mainDatabase.ExecContext(context.Background(), "DROP TABLE settings"); dropError != nil {
		test.Fatal(dropError)
	}
	checkProblem(test, api.post("/api/v1/machines", `{"address": "pi.example.com", "displayName": "Pi", "platform": "docker"}`),
		http.StatusInternalServerError)
	checkProblem(test, api.post(fmt.Sprintf("/api/v1/machines/%s/token", registered.MachineID), dockerRequestBody), http.StatusInternalServerError)
	if records := api.auditRecords(test); len(records) != 1 {
		test.Errorf("%d audit entries, want only the first registration's", len(records))
	}
}

// AC-4: a value of the hub's own that isn't in its format is a 500 problem,
// and neither the response nor the log holds the token.
func TestAMalformedBundleValueIsAnInternalError(test *testing.T) {
	api := newMachineAPI(test)
	api.useRelease(test, false)
	api.setAgentImageRepository(test, "ghcr.io/owner/elohim-agent")
	api.operations.hubPin = "sha256:$(reboot)"

	response, logs := serve(api.operations, newRequest(http.MethodPost, "/api/v1/machines",
		strings.NewReader(`{"address": "nas.example.com", "displayName": "NAS", "platform": "docker"}`)))

	checkProblem(test, response, http.StatusInternalServerError)
	if !strings.Contains(logs, "the hub pin is malformed") {
		test.Errorf("the log is\n%s\nwant it to name the hub pin", logs)
	}
	if tokenInText.MatchString(response.Body.String()) || tokenInText.MatchString(logs) {
		test.Errorf("the response or the log holds a token:\n%s\n%s", response.Body.String(), logs)
	}
}
