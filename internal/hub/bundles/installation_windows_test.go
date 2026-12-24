package bundles

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	_ "embed" // for the script that reads the machine
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/settings"
	"elohim/internal/shared/release"
	"elohim/internal/shared/release/releasetest"
)

// Tests for spec m2/ci, ACs 10 and 11: a real installation and removal of the
// agent. They change the machine they run on, so they refuse every machine but
// GitHub's own (mustBeDisposable). tools/test-windows.sh runs them by their names,
// after all other tests. What they decide from what they read is tested on Linux
// too, in installedparts_test.go.

const (
	// scriptTimeout bounds one PowerShell script. The longest, an install, takes 13
	// seconds, and may wait 30 more for the old agent to end.
	scriptTimeout = 90 * time.Second
	// cleanupReserve is how long before go test ends the process all work stops, so
	// that the certificate is still removed.
	cleanupReserve = 90 * time.Second
	// outputDelay is how long the output of a program that has ended is waited for:
	// one that it started and left behind can hold it open.
	outputDelay = 10 * time.Second
	// restartTimeout bounds the wait for a killed agent. Windows itself waits 5
	// seconds first.
	restartTimeout = 2 * time.Minute

	// The ports aren't the default, so that they have to come from the bundle, and
	// are below those that Windows gives to other programs (from 49152).
	firstPort, secondPort = 7480, 7481
	// The addresses are for documentation (RFC 5737): nobody has them.
	firstHubAddress, secondHubAddress = "192.0.2.10", "192.0.2.11"

	agentName = "elohim-agent"
)

//go:embed installedparts.ps1
var installedPartsScript string

// trustScript adds a certificate to those that the whole machine trusts, or
// removes it from them. An administrator isn't asked to confirm that, as the user's
// own list would have it.
const trustScript = `
param([string]$Action, [string]$EncodedCertificate)
$ErrorActionPreference = 'Stop'
$content = [System.Convert]::FromBase64String($EncodedCertificate)
$certificate = [System.Security.Cryptography.X509Certificates.X509Certificate2]::new($content)
$store = [System.Security.Cryptography.X509Certificates.X509Store]::new('Root', 'LocalMachine')
try {
  $store.Open('ReadWrite')
  if ($Action -eq 'add') { $store.Add($certificate) } else { $store.Remove($certificate) }
  $isTrusted = $store.Certificates.Contains($certificate)
} finally {
  $store.Close()
  $certificate.Dispose()
}
if ($isTrusted -ne ($Action -eq 'add')) { throw "After the action '$Action', trusted: $isTrusted." }
`

// killScript ends a process of the system's, for which taskkill takes the right
// that an administrator has but doesn't use by itself.
const killScript = `
param([int]$ProcessId)
taskkill.exe /F /PID $ProcessId
exit $LASTEXITCODE
`

// earlierInstallScript makes the permissions what the first installer left where
// Windows makes the account that runs it the owner of what it creates: that account
// owned the program, its folder and the state file, and had full access to the first
// two. It also puts a file of somebody else's in the folder, with an entry of its own.
const earlierInstallScript = `
param([string]$ForeignFile)
$ErrorActionPreference = 'Stop'
function Set-Access {
  icacls.exe @args
  if ($LASTEXITCODE -ne 0) { throw "icacls.exe $args ended with exit code $LASTEXITCODE." }
}
$agentFolder = "$([System.Environment]::GetFolderPath('ProgramFiles'))\Elohim"
$account = "*$([System.Security.Principal.WindowsIdentity]::GetCurrent().User.Value)"
foreach ($path in $agentFolder, "$agentFolder\elohim-agent.exe") {
  Set-Access $path /setowner $account
  Set-Access $path /reset
}
Set-Access "$agentFolder\state\agent-state.json" /setowner $account
[System.IO.File]::WriteAllText($ForeignFile, 'not of Elohim')
Set-Access $ForeignFile /setowner $account
Set-Access $ForeignFile /grant '*S-1-5-32-545:(M)'
`

// removeFileScript is for disposableMachine.change. os.Remove would do the same on
// any machine, checked or not.
const removeFileScript = `
param([string]$Path)
Remove-Item -LiteralPath $Path -Force -ErrorAction Stop
`

// failureScript prints what helps to understand a failure. Nothing in it stops it.
const failureScript = `
param([int]$FirstPort, [int]$SecondPort)
$ErrorActionPreference = 'Continue'
$ProgressPreference = 'SilentlyContinue'
function Show-Output {
  param([string]$Title, [scriptblock]$Command)
  "===== $Title"
  try { & $Command 2>&1 | Out-String -Width 1000 } catch { "failed: $_" }
}
$agentFolder = "$([System.Environment]::GetFolderPath('ProgramFiles'))\Elohim"
foreach ($logName in 'Application', 'System') {
  # Events lose their message, but not their data, when their source is removed.
  Show-Output "The $logName log, the newest entry first" {
    Get-WinEvent -LogName $logName -MaxEvents 1000 | ForEach-Object {
      $text = '{0:HH:mm:ss.fff} {1} {2}: {3} [{4}]' -f $_.TimeCreated, $_.ProviderName, $_.LevelDisplayName, $_.Message, ($_.Properties.Value -join ' | ')
      if ($text -match 'elohim') { $text }
    } | Select-Object -First 60
  }
}
Show-Output 'The service' { sc.exe queryex elohim-agent; sc.exe qc elohim-agent; sc.exe qfailure elohim-agent }
Show-Output 'Processes' { Get-CimInstance -ClassName Win32_Process -Filter "Name LIKE 'elohim%'" | Format-List ProcessId, ParentProcessId, CreationDate, CommandLine }
Show-Output 'Connections' { netstat.exe -ano | Select-String ":($FirstPort|$SecondPort) " }
Show-Output 'The firewall rule' { Get-NetFirewallRule -Name elohim-agent | Format-List * }
Show-Output 'The firewall' { Get-NetFirewallProfile | Format-Table Name, Enabled, DefaultInboundAction, AllowLocalFirewallRules }
Show-Output 'Permissions' { icacls.exe (Split-Path -Path $agentFolder); icacls.exe $agentFolder /T }
Show-Output 'Files' { Get-ChildItem -LiteralPath $agentFolder -Recurse -Force | Format-Table FullName, Length, LastWriteTimeUtc }
# By its path: Git Bash has a whoami of its own, which comes first.
Show-Output 'This machine' { & "$([System.Environment]::SystemDirectory)\whoami.exe" /user /groups; $PSVersionTable; [System.Environment]::OSVersion; Get-ExecutionPolicy -List }
`

// runPowerShell runs script as a file in Windows PowerShell 5.1, without the
// profile that GitHub's machines have, and returns what it wrote to its standard
// output. The error also stands for an exit code other than 0; the installer and
// the removal always end with 0.
func runPowerShell(ctx context.Context, test *testing.T, script string, arguments ...string) (string, error) {
	test.Helper()
	path := filepath.Join(test.TempDir(), "script.ps1")
	if writeError := os.WriteFile(path, []byte(script), 0o600); writeError != nil {
		return "", writeError
	}
	timeoutContext, cancel := context.WithTimeout(ctx, scriptTimeout)
	defer cancel()
	//nolint:gosec // G204: the arguments are the test's own.
	command := exec.CommandContext(timeoutContext, "powershell.exe",
		append([]string{"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", path}, arguments...)...)
	command.WaitDelay = outputDelay
	var standardOutput, standardError bytes.Buffer
	command.Stdout, command.Stderr = &standardOutput, &standardError
	startedAt := time.Now()
	runError := command.Run()
	test.Logf("the script ran for %v", time.Since(startedAt).Round(time.Millisecond))
	if standardError.Len() > 0 {
		test.Logf("its error output:\n%s", &standardError)
	}
	if timeoutContext.Err() != nil {
		runError = fmt.Errorf("the script was stopped: %w", timeoutContext.Err())
	}
	return standardOutput.String(), runError
}

// readParts returns what of Elohim is on this machine now. It changes nothing.
func readParts(ctx context.Context, test *testing.T) (installedParts, error) {
	test.Helper()
	output, runError := runPowerShell(ctx, test, installedPartsScript, strconv.Itoa(firstPort), strconv.Itoa(secondPort))
	test.Logf("what is on the machine: %s", strings.TrimSpace(output))
	if runError != nil {
		return installedParts{}, fmt.Errorf("reading what is on the machine: %w", runError)
	}
	var parts installedParts
	if decodeError := json.Unmarshal([]byte(output), &parts); decodeError != nil {
		return installedParts{}, fmt.Errorf("decoding what is on the machine: %w", decodeError)
	}
	return parts, nil
}

// mustReadParts is readParts for a test that can't go on without the answer.
func mustReadParts(ctx context.Context, test *testing.T) installedParts {
	test.Helper()
	parts, readError := readParts(ctx, test)
	if readError != nil {
		test.Fatal(readError)
	}
	return parts
}

// disposableMachine is this machine, once it's known to be one of GitHub's. What
// changes the machine is a method of it, so that nothing can come before that.
type disposableMachine struct{}

// mustBeDisposable is the only way to a disposableMachine. On any machine that
// isn't GitHub's own, or that has something of Elohim, it fails the test.
func mustBeDisposable(ctx context.Context, test *testing.T) disposableMachine {
	test.Helper()
	if refusal := refuseMachine(os.Getenv, func() (installedParts, error) { return readParts(ctx, test) }); refusal != nil {
		test.Fatalf("refused, with nothing changed: %v", refusal)
	}
	return disposableMachine{}
}

// change is runPowerShell for a script that changes the machine.
func (disposableMachine) change(ctx context.Context, test *testing.T, script string, arguments ...string) (string, error) {
	test.Helper()
	return runPowerShell(ctx, test, script, arguments...)
}

// paste runs one of the texts that a user pastes, the installer or the removal, and
// fails the test if its output doesn't hold each of wantOutput. That it says so
// doesn't show that it's true: look at the machine too.
func (machine disposableMachine) paste(ctx context.Context, test *testing.T, text string, wantOutput ...string) {
	test.Helper()
	output, runError := machine.change(ctx, test, text)
	test.Logf("it wrote:\n%s", output)
	if runError != nil {
		test.Errorf("running it: %v", runError)
	}
	// Without white space, since PowerShell breaks the lines of a warning.
	joinedOutput := strings.Join(strings.Fields(output), "")
	for _, want := range wantOutput {
		if !strings.Contains(joinedOutput, strings.Join(strings.Fields(want), "")) {
			test.Errorf("its output doesn't hold %q", want)
		}
	}
}

// newServerCertificate returns a certificate for localhost and its key, which stays
// in this process's memory. It can't issue others.
func newServerCertificate(test *testing.T) tls.Certificate {
	test.Helper()
	key, generateError := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if generateError != nil {
		test.Fatal(generateError)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "Elohim's installation test"},
		DNSNames: []string{"localhost"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true,
	}
	encoded, createError := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if createError != nil {
		test.Fatal(createError)
	}
	return tls.Certificate{Certificate: [][]byte{encoded}, PrivateKey: key}
}

// startDownloadServer starts an HTTPS server on this machine, with files for its
// answers, and has the machine trust it until the end of the test. It returns its
// URL.
func (machine disposableMachine) startDownloadServer(ctx context.Context, test *testing.T, files http.Handler) string {
	test.Helper()
	certificate := newServerCertificate(test)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		test.Logf("the download server is asked for %s", request.URL.Path)
		files.ServeHTTP(writer, request)
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
	server.StartTLS()
	test.Cleanup(server.Close)

	encodedCertificate := base64.StdEncoding.EncodeToString(certificate.Certificate[0])
	// Before it's added, in case that stops halfway.
	test.Cleanup(func() {
		// ctx may have ended.
		cleanupContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupReserve/2)
		defer cancel()
		if _, removeError := machine.change(cleanupContext, test, trustScript, "remove", encodedCertificate); removeError != nil {
			test.Errorf("the certificate may still be trusted: %v", removeError)
		}
	})
	if _, addError := machine.change(ctx, test, trustScript, "add", encodedCertificate); addError != nil {
		test.Fatalf("having the machine trust the download server: %v", addError)
	}
	return fmt.Sprintf("https://localhost:%d", server.Listener.Addr().(*net.TCPAddr).Port)
}

// agentRelease is a release with a real agent, and the bundle for it.
type agentRelease struct {
	port       int
	hubAddress string
	// sha256 is the program's.
	sha256 string
	bundle string
	// wrongBundle is the same but for one digit of the hash.
	wrongBundle string
}

// buildRelease builds the agent of releaseVersion as docs/process/release.md does,
// has files serve it below serverURL, and generates the bundles for it. digit is
// what the made-up token and pin are made of.
func buildRelease(ctx context.Context, test *testing.T, files *http.ServeMux, serverURL, releaseVersion, digit string, port int, hubAddress string) agentRelease {
	test.Helper()
	path := filepath.Join(test.TempDir(), "elohim-agent.exe")
	startedAt := time.Now()
	//nolint:gosec // G204: the arguments are the test's own.
	build := exec.CommandContext(ctx, "go", "build", "-trimpath",
		"-ldflags", fmt.Sprintf("-X elohim/internal/shared/version.number=v%s", releaseVersion), "-o", path, "elohim/cmd/elohim-agent")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=windows", "GOARCH=amd64")
	build.WaitDelay = outputDelay
	if output, buildError := build.CombinedOutput(); buildError != nil {
		test.Fatalf("building the agent: %v\n%s", buildError, output)
	}
	test.Logf("building the agent %s took %v", releaseVersion, time.Since(startedAt).Round(time.Millisecond))
	program, readError := os.ReadFile(filepath.Clean(path))
	if readError != nil {
		test.Fatal(readError)
	}
	hash := sha256.Sum256(program)

	manifest, parseError := release.ParseManifest(releasetest.Manifest(test, releaseVersion))
	if parseError != nil {
		test.Fatal(parseError)
	}
	request := windowsRequest(test)
	request.HubPin, request.Token = fmt.Sprintf("sha256:%s", strings.Repeat(digit, 64)), strings.Repeat(digit, 64)
	request.AgentPort, request.Release = port, &manifest
	request.Settings = settings.Values{ReleaseFilesURL: fmt.Sprintf("%s/releases", serverURL), HubAddress: hubAddress}
	artifact := agentArtifact(test, &request, "windows", "amd64")
	artifact.SHA256 = hex.EncodeToString(hash[:])
	built := agentRelease{port: port, hubAddress: hubAddress, sha256: artifact.SHA256, bundle: mustGenerate(test, request)}
	otherDigit := "0"
	if strings.HasPrefix(built.sha256, otherDigit) {
		otherDigit = "1"
	}
	artifact.SHA256 = otherDigit + built.sha256[1:]
	built.wrongBundle = mustGenerate(test, request)

	// Redirected on the same server, as GitHub Releases does to another.
	assetPath := fmt.Sprintf("/assets/%s", releaseVersion)
	files.Handle(fmt.Sprintf("/releases/v%s/%s", releaseVersion, artifact.FileName), http.RedirectHandler(assetPath, http.StatusFound))
	files.HandleFunc(assetPath, func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write(program) // a failed write fails the download, which the test sees
	})
	return built
}

// installWrongBundle runs the bundle of wanted that has one wrong digit in the hash,
// and fails the test if anything on the machine is then another than in before. The
// server gives out the right program, so that only the hash can stop the installer.
func (machine disposableMachine) installWrongBundle(ctx context.Context, test *testing.T, wanted agentRelease, before installedParts) {
	test.Helper()
	machine.paste(ctx, test, wanted.wrongBundle,
		"elohim: FAILED while checking the downloaded file.", fmt.Sprintf("Its SHA-256 is %s,", strings.ToUpper(wanted.sha256)),
		"elohim: nothing on this machine was changed.")
	if after := mustReadParts(ctx, test); !reflect.DeepEqual(after, before) {
		test.Errorf("the install with a wrong hash changed the machine from\n%+v\nto\n%+v", before, after)
	}
}

// makeEarlierInstall changes the permissions of the installed agent to what the first
// installer left, puts foreignFile beside the program, and returns that file as it is
// then. It fails the test if a permission is still right, since the next install
// would then have nothing to repair.
func (machine disposableMachine) makeEarlierInstall(ctx context.Context, test *testing.T, foreignFile string) installedFile {
	test.Helper()
	if output, changeError := machine.change(ctx, test, earlierInstallScript, foreignFile); changeError != nil {
		test.Errorf("making the permissions those of an earlier install: %v\n%s", changeError, output)
	}
	var foreign installedFile
	for _, file := range mustReadParts(ctx, test).Files {
		switch filepath.Base(file.Path) {
		case filepath.Base(foreignFile):
			foreign = file
		case "Elohim", "elohim-agent.exe":
			if len(programProblems(file.Access)) < 2 {
				test.Errorf("%s has the permissions %+v, want another owner and an entry for it", file.Path, file.Access)
			}
		case "agent-state.json":
			if len(stateFileProblems(file.Access)) == 0 {
				test.Errorf("%s has the permissions %+v, want another owner", file.Path, file.Access)
			}
		}
	}
	return foreign
}

// takeFile returns the file at path, as it is in parts, and removes it from them.
func (parts *installedParts) takeFile(path string) installedFile {
	for index, file := range parts.Files {
		if file.Path == path {
			parts.Files = slices.Delete(parts.Files, index, index+1)
			return file
		}
	}
	return installedFile{}
}

// checkInstalled checks that parts are what the bundle of wanted leaves, and nothing
// else: one running service that starts with Windows, its one process, which listens
// on the port, one rule that lets in the hub's address there, and the files with
// their permissions.
func checkInstalled(test *testing.T, parts installedParts, wanted agentRelease) {
	test.Helper()
	agentFolder := filepath.Join(os.Getenv("ProgramFiles"), "Elohim")
	program, stateFolder := filepath.Join(agentFolder, "elohim-agent.exe"), filepath.Join(agentFolder, "state")
	stateFile := filepath.Join(stateFolder, "agent-state.json")
	processID := runningProcessID(parts)
	if processID == 0 {
		test.Error("there isn't exactly one service, or it isn't running")
	}

	if wantServices := []windowsService{{
		Name: agentName, State: "Running", StartMode: "Auto", Account: "LocalSystem", ProcessID: processID,
		Command: fmt.Sprintf(`"%s" run --state-dir "%s" --listen :%d`, program, stateFolder, wanted.port),
	}}; !reflect.DeepEqual(parts.Services, wantServices) {
		test.Errorf("the services are %+v, want %+v", parts.Services, wantServices)
	}
	if wantProcesses := []agentProcess{{processID, program}}; !reflect.DeepEqual(parts.Processes, wantProcesses) {
		test.Errorf("the processes are %+v, want %+v", parts.Processes, wantProcesses)
	}
	if len(parts.Listeners) == 0 {
		test.Error("nothing listens on the agent's port")
	}
	// Windows can list one socket twice, for IPv4 and for IPv6.
	for _, listener := range parts.Listeners {
		isOnEveryAddress := listener.Address == "::" || listener.Address == "0.0.0.0"
		if listener.Port != wanted.port || listener.ProcessID != processID || !isOnEveryAddress {
			test.Errorf("there is the listener %+v, want only the agent's (process %d) on port %d of every address", listener, processID, wanted.port)
		}
	}
	if wantRules := []firewallRule{{
		Name: agentName, Enabled: "True", Direction: "Inbound", Action: "Allow", Profile: "Any", Protocol: "TCP",
		LocalPorts: []string{strconv.Itoa(wanted.port)}, RemoteAddresses: []string{wanted.hubAddress},
	}}; !reflect.DeepEqual(parts.FirewallRules, wantRules) {
		test.Errorf("the firewall rules are %+v, want %+v", parts.FirewallRules, wantRules)
	}
	if !reflect.DeepEqual(parts.EventSources, []string{agentName}) {
		test.Errorf("the event sources are %q, want only %s", parts.EventSources, agentName)
	}

	problemFinders := map[string]func(fileAccess) []string{
		agentFolder: programProblems, program: programProblems, stateFolder: stateFolderProblems, stateFile: stateFileProblems,
	}
	for _, file := range parts.Files {
		findProblems, isExpected := problemFinders[file.Path]
		if !isExpected {
			test.Errorf("there is %s too", file.Path)
			continue
		}
		delete(problemFinders, file.Path)
		for _, problem := range findProblems(file.Access) {
			test.Errorf("the permissions of %s: %s", file.Path, problem)
		}
		if file.Path == program && file.SHA256 != wanted.sha256 {
			test.Errorf("the program's SHA-256 is %s, want %s", file.SHA256, wanted.sha256)
		}
	}
	for path := range problemFinders {
		test.Errorf("%s is missing", path)
	}
}

// checkNothingInstalled fails the test if split finds any kind of part, as
// refuseMachine does before the first install. That includes a listener or firewall
// rule for one of the test's two ports, whoever it belongs to.
func checkNothingInstalled(ctx context.Context, test *testing.T) {
	test.Helper()
	if present, _ := mustReadParts(ctx, test).split(); len(present) > 0 {
		test.Errorf("on the machine there is %s, want nothing", strings.Join(present, ", "))
	}
}

// runningProcessID returns the process ID of the one service, 0 if there isn't
// exactly one or it isn't running.
func runningProcessID(parts installedParts) int {
	if len(parts.Services) != 1 || parts.Services[0].State != "Running" {
		return 0
	}
	return parts.Services[0].ProcessID
}

// killAgent ends the agent's process and waits until Windows has started a new one.
// It goes on only then: an install in the pause before that could be disturbed by
// the start.
func (machine disposableMachine) killAgent(ctx context.Context, test *testing.T, wanted agentRelease) {
	test.Helper()
	oldProcessID := runningProcessID(mustReadParts(ctx, test))
	if oldProcessID == 0 {
		test.Fatal("no agent is running that could be killed")
	}
	if output, killError := machine.change(ctx, test, killScript, strconv.Itoa(oldProcessID)); killError != nil {
		test.Fatalf("killing the agent: %v\n%s", killError, output)
	}
	killedAt := time.Now()
	for {
		parts := mustReadParts(ctx, test)
		if processID := runningProcessID(parts); processID != 0 && processID != oldProcessID {
			test.Logf("the agent was seen running again %v after it was killed", time.Since(killedAt).Round(time.Second))
			checkInstalled(test, parts, wanted)
			return
		}
		if time.Since(killedAt) > restartTimeout {
			test.Fatalf("%v after the agent was killed it isn't running again", restartTimeout)
		}
		time.Sleep(time.Second)
	}
}

// AC-11: the check of the machine is in place. Started without
// RUNNER_ENVIRONMENT, TestInstallAndRemoveAgent fails with that reason and leaves
// nothing. This runs only where that test may, so that a broken check does no harm
// either.
func TestInstallAndRemoveAgentRefusesOtherMachines(test *testing.T) {
	mustBeDisposable(test.Context(), test)
	program, findError := os.Executable()
	if findError != nil {
		test.Fatal(findError)
	}
	//nolint:gosec // G204: this very program.
	command := exec.CommandContext(test.Context(), program, "-test.run=^TestInstallAndRemoveAgent$", "-test.timeout=1m")
	command.Env = append(os.Environ(), "RUNNER_ENVIRONMENT=")
	command.WaitDelay = outputDelay
	output, runError := command.CombinedOutput()
	var exitError *exec.ExitError
	if !errors.As(runError, &exitError) || !strings.Contains(string(output), `refused, with nothing changed: this isn't one of GitHub's own machines: RUNNER_ENVIRONMENT is ""`) {
		test.Errorf("without RUNNER_ENVIRONMENT the test ended with %v, want it to be refused. It wrote:\n%s", runError, output)
	}
	checkNothingInstalled(test.Context(), test)
}

// AC-10: on a clean machine the install command that Elohim generates leaves a
// running service that Windows starts again when it is killed, one firewall rule for
// the hub's address, and permissions that keep the state from ordinary users. One of
// another release, with another port and hub address, replaces all of it, and repairs
// the permissions that an earlier installer left. One with a wrong hash changes
// nothing, whether an agent is there or not. The removal takes everything away, and
// finds nothing the second time.
//
// Every step looks at the machine for itself, so those after a failed one still run.
func TestInstallAndRemoveAgent(test *testing.T) {
	machine := mustBeDisposable(test.Context(), test)
	deadline, hasDeadline := test.Deadline()
	if !hasDeadline {
		test.Fatal("this needs a time limit (go test -timeout)")
	}
	// Not from the test's own context, which ends before the cleanup.
	workContext, cancel := context.WithDeadline(context.Background(), deadline.Add(-cleanupReserve))
	defer cancel()

	files := http.NewServeMux()
	serverURL := machine.startDownloadServer(workContext, test, files)
	firstRelease := buildRelease(workContext, test, files, serverURL, "0.3.0", "1", firstPort, firstHubAddress)
	secondRelease := buildRelease(workContext, test, files, serverURL, "0.3.1", "2", secondPort, secondHubAddress)
	if firstRelease.sha256 == secondRelease.sha256 {
		test.Fatal("both releases have the same program, so replacing it wouldn't show")
	}

	runStep := func(name string, step func(test *testing.T)) {
		test.Run(name, func(test *testing.T) {
			// Before the next step changes what it shows.
			test.Cleanup(func() {
				if test.Failed() {
					output, showError := runPowerShell(workContext, test, failureScript, strconv.Itoa(firstPort), strconv.Itoa(secondPort))
					test.Logf("the machine after the failure (%v):\n%s", showError, output)
				}
			})
			step(test)
		})
	}
	const wantDone = "elohim: done. The agent is running."

	runStep("wrong hash on a clean machine", func(test *testing.T) {
		machine.installWrongBundle(workContext, test, firstRelease, mustReadParts(workContext, test))
	})
	runStep("first install", func(test *testing.T) {
		machine.paste(workContext, test, firstRelease.bundle, wantDone)
		checkInstalled(test, mustReadParts(workContext, test), firstRelease)
	})
	runStep("killed agent", func(test *testing.T) {
		machine.killAgent(workContext, test, firstRelease)
	})
	runStep("second install", func(test *testing.T) {
		oldProcessID := runningProcessID(mustReadParts(workContext, test))
		foreignFile := filepath.Join(os.Getenv("ProgramFiles"), "Elohim", "notes.txt")
		wantForeign := machine.makeEarlierInstall(workContext, test, foreignFile)
		machine.paste(workContext, test, secondRelease.bundle, wantDone)
		parts := mustReadParts(workContext, test)
		if foreign := parts.takeFile(foreignFile); foreign.Path == "" || !reflect.DeepEqual(foreign, wantForeign) {
			test.Errorf("the install changed somebody else's file from\n%+v\nto\n%+v", wantForeign, foreign)
		}
		if _, removeError := machine.change(workContext, test, removeFileScript, foreignFile); removeError != nil {
			test.Errorf("removing somebody else's file: %v", removeError)
		}
		checkInstalled(test, parts, secondRelease)
		if runningProcessID(parts) == oldProcessID {
			test.Errorf("the agent's process ID is still %d", oldProcessID)
		}
	})
	runStep("wrong hash over a working agent", func(test *testing.T) {
		before := mustReadParts(workContext, test)
		if runningProcessID(before) == 0 {
			test.Fatal("no agent is running that could be disturbed")
		}
		machine.installWrongBundle(workContext, test, firstRelease, before)
	})
	runStep("removal", func(test *testing.T) {
		if _, missing := mustReadParts(workContext, test).split(); len(missing) > 0 {
			test.Errorf("missing before the removal, which then shows nothing about it: %s", strings.Join(missing, ", "))
		}
		machine.paste(workContext, test, powerShellRemoval, "elohim: done. The agent is removed.")
		checkNothingInstalled(workContext, test)
	})
	runStep("second removal", func(test *testing.T) {
		machine.paste(workContext, test, powerShellRemoval, "elohim: there was nothing to remove.")
		checkNothingInstalled(workContext, test)
	})
}
