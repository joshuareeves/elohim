//go:build integration

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/accounts/accountstest"
	"elohim/internal/shared/containertest"
)

// Integration test for spec m2/hub-tls, AC-9: a reset by root for a hub that
// runs as another user, in a container.

const (
	hubProgram = "/usr/local/bin/elohim-hub"
	// hubUser is the user and group that the hub runs as.
	hubUser = "1000:1000"
	// containedDataDirectory is the hub's data folder.
	containedDataDirectory = "/srv/elohim"
	containedHubAddress    = "127.0.0.1:8443"
	containedStartTimeout  = time.Minute
	// containedCookieJar is where curl keeps the session of setUp.
	containedCookieJar = "/tmp/cookies.txt"
)

// setupTokenPattern finds a setup token in the hub's log.
var setupTokenPattern = regexp.MustCompile(`"setup_token":"([0-9a-f]+)"`)

// containedHub is a container with the hub's program and a data folder that
// belongs to hubUser. Its processes have only each other to talk to.
type containedHub struct {
	container containertest.Container
}

// buildHub returns the content of the hub's program, as a release builds it. buildArguments
// are more options of go build.
func buildHub(test *testing.T, buildArguments ...string) string {
	test.Helper()
	path := filepath.Join(test.TempDir(), "elohim-hub")
	arguments := append([]string{"build", "-trimpath", "-o", path}, buildArguments...)
	//nolint:gosec // G204: the path and the options are the test's own.
	build := exec.CommandContext(test.Context(), "go", append(arguments, "elohim/cmd/elohim-hub")...)
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", fmt.Sprintf("GOARCH=%s", runtime.GOARCH))
	if output, buildError := build.CombinedOutput(); buildError != nil {
		test.Fatalf("building the hub: %v\n%s", buildError, output)
	}
	content, readError := os.ReadFile(filepath.Clean(path))
	if readError != nil {
		test.Fatal(readError)
	}
	return string(content)
}

// newContainedHub starts a container from image, with a hub's program of programContent.
func newContainedHub(test *testing.T, image, programContent string) containedHub {
	test.Helper()
	// --init, so that a hub that has ended doesn't stay as a zombie.
	container := containertest.Start(test, "--init", "--network", "none", "--env", "ELOHIM_DATA_DIR="+containedDataDirectory, image, "sleep", "infinity")
	container.WriteFile(test, hubProgram, programContent)
	container.MustRun(test, "chmod", "0755", hubProgram)
	container.MustRun(test, "install", "--directory", "--owner", "1000", "--group", "1000", "--mode", "0700", containedDataDirectory)
	return containedHub{container: container}
}

// start runs the hub in the background as hubUser and returns its process ID
// once it serves.
func (hub containedHub) start(test *testing.T) string {
	test.Helper()
	result := hub.container.Run(test, containertest.Command{
		Arguments: []string{"sh", "-c", `"$0" >>/tmp/hub.log 2>&1 & echo "$!"`, hubProgram}, User: hubUser,
	})
	if result.ExitCode != 0 {
		test.Fatalf("starting the hub: %s", result.Output)
	}
	containertest.WaitUntil(test, containedStartTimeout, "the hub to serve", func() (progress string, isMet bool) {
		answer := hub.container.Run(test, containertest.Command{
			Arguments: []string{"curl", "--silent", "--show-error", "--insecure", "--fail", fmt.Sprintf("https://%s/api/v1/setup", containedHubAddress)},
		})
		if answer.ExitCode == 0 {
			return "", true
		}
		return answer.Output + hub.container.MustRun(test, "cat", "/tmp/hub.log"), false
	})
	return strings.TrimSpace(result.Output)
}

// end sends a process in the container a signal and waits until it's gone.
func (hub containedHub) end(test *testing.T, processID, signal string) {
	test.Helper()
	// The shell's own kill: the image has no program for it.
	hub.container.MustRun(test, "sh", "-c", `kill -s "$0" "$1"`, signal, processID)
	containertest.WaitUntil(test, containedStartTimeout, "a process to end", func() (progress string, isMet bool) {
		result := hub.container.Run(test, containertest.Command{Arguments: []string{"test", "-e", fmt.Sprintf("/proc/%s", processID)}})
		return "it still runs", result.ExitCode == 1
	})
}

// servedFingerprint returns the fingerprint of the hub's certificate, as
// OpenSSL prints it.
func (hub containedHub) servedFingerprint(test *testing.T) string {
	test.Helper()
	const printFingerprint = `openssl s_client -connect "$0" </dev/null 2>/dev/null | openssl x509 -noout -fingerprint -sha256`
	output := hub.container.MustRun(test, "sh", "-c", printFingerprint, containedHubAddress)
	_, fingerprint, hasFingerprint := strings.Cut(output, "=")
	if !hasFingerprint {
		test.Fatalf("OpenSSL printed %q, want a fingerprint", output)
	}
	return fingerprint
}

// reset runs "tls reset" as root and returns the fingerprint it printed.
func (hub containedHub) reset(test *testing.T) string {
	test.Helper()
	output := hub.container.MustRun(test, hubProgram, "tls", "reset")
	fingerprint := fingerprintPattern.FindString(output)
	if fingerprint == "" {
		test.Fatalf("the reset printed no fingerprint:\n%s", output)
	}
	return fingerprint
}

// checkOwner fails the test if anything in the data folder isn't hubUser's.
func (hub containedHub) checkOwner(test *testing.T) {
	test.Helper()
	if filesOfOthers := hub.container.MustRun(test, "find", containedDataDirectory, "(", "!", "-uid", "1000", "-o", "!", "-gid", "1000", ")", "-ls"); filesOfOthers != "" {
		test.Errorf("these files don't belong to the hub's user:\n%s", filesOfOthers)
	}
}

// setUp creates the first admin of the running hub with the setup token in its log, sets
// their second factor up, and keeps the session's cookie for checkWrites.
func (hub containedHub) setUp(test *testing.T) {
	test.Helper()
	log := hub.container.MustRun(test, "cat", "/tmp/hub.log")
	tokens := setupTokenPattern.FindAllStringSubmatch(log, -1)
	if len(tokens) == 0 {
		test.Fatalf("the hub's log has no setup token:\n%s", log)
	}
	send := func(path string, arguments ...string) string {
		test.Helper()
		return hub.container.MustRun(test, append([]string{
			"curl", "--silent", "--show-error", "--insecure", "--fail", "--header", "Content-Type: application/json",
			"--cookie", containedCookieJar, "--cookie-jar", containedCookieJar, fmt.Sprintf("https://%s%s", containedHubAddress, path),
		}, arguments...)...)
	}
	send("/api/v1/setup", "--data", fmt.Sprintf(`{"token": %q, "username": "admin", "password": %q}`, tokens[len(tokens)-1][1], accountstest.Password))
	var setup struct{ Key string }
	if decodeError := json.Unmarshal([]byte(send("/api/v1/session/step/setup")), &setup); decodeError != nil {
		test.Fatal(decodeError)
	}
	send("/api/v1/session/step/setup/code", "--data", fmt.Sprintf(`{"code": %q}`, accountstest.AuthenticatorCode(test, setup.Key, time.Now())))
}

// checkWrites fails the test unless the running hub, which setUp has set up, can
// write to elohim.db and audit.db: registering a machine does both.
func (hub containedHub) checkWrites(test *testing.T, port int) {
	test.Helper()
	hub.container.MustRun(test, "curl", "--silent", "--show-error", "--insecure", "--fail", "--header", "Content-Type: application/json",
		"--cookie", containedCookieJar,
		"--data", fmt.Sprintf(`{"address": "127.0.0.1", "port": %d, "displayName": "Machine %d", "platform": "docker"}`, port, port),
		fmt.Sprintf("https://%s/api/v1/machines", containedHubAddress))
}

// AC-9: after a reset by root the hub, which runs as another user, starts and
// serves with the new certificate, and every file is its own, SQLite's -wal and
// -shm files included: with the hub stopped, killed or running, and also if
// the reset itself is killed.
func TestTLSResetByRootLeavesTheHubsUserItsFiles(test *testing.T) {
	image, programContent := containertest.BuildDebianImage(test), buildHub(test)

	for caseName, stopSignal := range map[string]string{"the hub stopped": "TERM", "the hub killed": "KILL"} {
		test.Run(caseName, func(test *testing.T) {
			test.Parallel()
			hub := newContainedHub(test, image, programContent)
			hub.end(test, hub.start(test), stopSignal)

			fingerprint := hub.reset(test)

			hub.checkOwner(test)
			hub.start(test)
			if currentFingerprint := hub.servedFingerprint(test); currentFingerprint != fingerprint {
				test.Errorf("the hub serves %s, want the certificate of the reset %s", currentFingerprint, fingerprint)
			}
			hub.setUp(test)
			hub.checkWrites(test, 1)
		})
	}

	test.Run("the hub running", func(test *testing.T) {
		test.Parallel()
		hub := newContainedHub(test, image, programContent)
		processID := hub.start(test)
		oldFingerprint := hub.servedFingerprint(test)

		fingerprint := hub.reset(test)

		hub.checkOwner(test)
		if currentFingerprint := hub.servedFingerprint(test); currentFingerprint != oldFingerprint {
			test.Errorf("the running hub serves %s, want still %s", currentFingerprint, oldFingerprint)
		}
		hub.setUp(test)
		hub.checkWrites(test, 1)
		hub.end(test, processID, "TERM")
		hub.start(test)
		if currentFingerprint := hub.servedFingerprint(test); currentFingerprint != fingerprint {
			test.Errorf("after a restart the hub serves %s, want the certificate of the reset %s", currentFingerprint, fingerprint)
		}
		hub.checkWrites(test, 2)
	})

	test.Run("the reset killed", func(test *testing.T) {
		test.Parallel()
		hub := newContainedHub(test, image, programContent)
		hub.end(test, hub.start(test), "TERM")
		// The reset waits at the key file, a pipe that nobody writes to, once it
		// has read both databases.
		hub.container.MustRun(test, "mkfifo", "--mode", "0400", "/tmp/pipe.key")
		processID := hub.container.MustRun(test, "sh", "-c", `"$0" tls reset --master-key-file /tmp/pipe.key >/dev/null 2>&1 & echo "$!"`, hubProgram)
		containertest.WaitUntil(test, containedStartTimeout, "the reset to open both databases", func() (progress string, isMet bool) {
			result := hub.container.Run(test, containertest.Command{
				Arguments: []string{"ls", containedDataDirectory + "/elohim.db-wal", containedDataDirectory + "/elohim.db-shm",
					containedDataDirectory + "/audit.db-wal", containedDataDirectory + "/audit.db-shm"},
			})
			return result.Output, result.ExitCode == 0
		})

		hub.end(test, processID, "KILL")

		hub.checkOwner(test)
		hub.start(test)
		hub.setUp(test)
		hub.checkWrites(test, 1)
	})

	test.Run("a third user", func(test *testing.T) {
		test.Parallel()
		hub := newContainedHub(test, image, programContent)
		hub.end(test, hub.start(test), "TERM")

		result := hub.container.Run(test, containertest.Command{Arguments: []string{hubProgram, "tls", "reset"}, User: "nobody"})

		if result.ExitCode == 0 || !strings.Contains(result.Output, "run this as the user that the hub runs as, or as root") {
			test.Errorf("the reset by a third user ended with exit code %d, want a refusal that says who may:\n%s", result.ExitCode, result.Output)
		}
	})
}
