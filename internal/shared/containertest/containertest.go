// Package containertest runs containers for integration tests, by driving the
// docker command. Only tests with the build tag "integration" use it (task
// go-test-integration). Without a working Docker they fail; they never skip.
//
// Everything it creates belongs to the test that asked for it and is removed
// by ID when that test ends. A label with the test's name is on all of it, to
// recognize what a killed test process left behind.
//
// The containers stand in for other machines, never for this one: don't mount
// this machine's root, its Docker socket or its D-Bus socket into one. Don't
// publish ports either, but dial a container's own address, so that runs side
// by side can't collide.
package containertest

import (
	"bytes"
	"context"
	_ "embed" // for the Dockerfile
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const (
	// cleanupTimeout bounds removing one thing.
	cleanupTimeout = time.Minute
	// cleanupReserve is how long before go test would kill the process its
	// docker commands are stopped: the test then fails and still cleans up.
	cleanupReserve = 2 * time.Minute
	// bootTimeout bounds the start of systemd in a container, which takes a
	// second or two on an idle machine.
	bootTimeout = 3 * time.Minute
	// runTimeout bounds a command in a container, so one that hangs doesn't
	// hold up the test until its time runs out.
	runTimeout = 5 * time.Minute
	// pollInterval is the wait between two looks at a condition.
	pollInterval = 100 * time.Millisecond
)

//go:embed debian.Dockerfile
var debianDockerfile string

// Network is an internal Docker network of a test's own, from NewNetwork.
// Containers on it reach each other and this machine, and nothing else.
type Network struct {
	ID string
	// Gateway is this machine's address on the network. A server for the
	// containers listens there, and not on loopback, which they can't reach;
	// let the system pick its port.
	Gateway string
}

// Container is a container of a test's own, running since Start or
// StartDebianHost returned it. That function also has it removed when its
// test ends, so a test never removes it itself.
type Container struct {
	ID string
	// Address is its IP address on its network; "" if it has none.
	Address string
}

// Command is what Container.Run runs.
type Command struct {
	Arguments []string
	// Input is its standard input.
	Input string
	// User runs it; "" is root.
	User string
	// Environment holds NAME=value entries to add to the container's own.
	Environment []string
}

// Result is how a command ended.
type Result struct {
	ExitCode int
	// Output is what it wrote to standard output and standard error.
	Output string
}

// BuildImage builds an image from the text of a Dockerfile that needs no
// other files, and returns its ID. Its layers stay in Docker's build cache,
// so only the first build on a machine takes long. Pin the Dockerfile's base
// image by digest.
func BuildImage(test *testing.T, dockerfile string) string {
	test.Helper()
	// The label makes this image the test's own: without it, tests side by
	// side would build the same ID, and remove it from under each other.
	imageID := mustRunDocker(test, dockerfile, "build", "--quiet", "--label", label(test), "--label", fmt.Sprintf("elohim.run=%d", time.Now().UnixNano()), "-")
	removeAtEnd(test, "image", "rm", imageID)
	return imageID
}

// BuildDebianImage builds the image of a Debian machine with systemd, for
// StartDebianHost, or for Start where a machine without systemd running, or
// only some of its programs, is enough.
func BuildDebianImage(test *testing.T) string {
	test.Helper()
	return BuildImage(test, debianDockerfile)
}

// NewNetwork creates an internal network for test and removes it when test
// ends. Pass its ID to Start (--network) or the network to StartDebianHost for
// containers that have to reach each other or a server in the test, which
// listens on its Gateway. Nothing on it reaches the internet. A container that
// needs no network is started with --network none instead.
func NewNetwork(test *testing.T) Network {
	test.Helper()
	networkID := mustRunDocker(test, "", "network", "create", "--internal", "--label", label(test), fmt.Sprintf("elohim-test-%d", time.Now().UnixNano()))
	removeAtEnd(test, "network", "rm", networkID)
	gateway := mustRunDocker(test, "", "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", networkID)
	return Network{ID: networkID, Gateway: gateway}
}

// Start creates a container and starts it. The arguments are those of docker
// create: options, the image and its command. It doesn't wait for anything
// in the container.
func Start(test *testing.T, createArguments ...string) Container {
	test.Helper()
	// Created and started in two steps, so a container that doesn't start
	// has an ID to remove it by.
	containerID := mustRunDocker(test, "", append([]string{"create", "--label", label(test)}, createArguments...)...)
	removeAtEnd(test, "rm", "--force", "--volumes", containerID)
	mustRunDocker(test, "", "start", containerID)
	address := mustRunDocker(test, "", "inspect", "--format", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", containerID)
	return Container{ID: containerID, Address: address}
}

// StartDebianHost starts a container from BuildDebianImage's image that runs
// systemd as a machine does, and waits until systemd has finished booting.
// createArguments are more options of docker create.
//
// It isn't privileged: it has Docker's default capabilities, system call
// filter and device restrictions, plus CAP_SYS_ADMIN, which the image gives
// up before it starts systemd; only what a test runs in it (Container.Run)
// has it. AppArmor, on machines that have it, is off for the container,
// since Docker's profile refuses every mount.
func StartDebianHost(test *testing.T, image string, network Network, createArguments ...string) Container {
	test.Helper()
	arguments := append([]string{
		"--network", network.ID, "--cap-add", "SYS_ADMIN", "--security-opt", "apparmor=unconfined",
		// Without CAP_SYS_ADMIN, systemd can't mount these itself.
		"--tmpfs", "/run", "--tmpfs", "/run/lock", "--tmpfs", "/tmp",
		// Tells systemd that it's in a container. The terminal is where its
		// messages go, and from there to docker logs.
		"--env", "container=docker", "--tty",
	}, createArguments...)
	host := Start(test, append(arguments, image)...)
	hasBooted := false
	test.Cleanup(func() {
		if !hasBooted {
			test.Logf("the log of container %.12s:\n%s", host.ID, host.log(test))
		}
	})
	WaitUntil(test, bootTimeout, "systemd to boot", func() (progress string, booted bool) {
		result := host.Run(test, Command{Arguments: []string{"systemctl", "is-system-running"}})
		state := strings.TrimSpace(result.Output)
		// Degraded is booted, with a unit that failed: which of Debian's own
		// units work depends on the machine Docker runs on.
		return state, state == "running" || state == "degraded"
	})
	hasBooted = true
	return host
}

// Run runs a command in the container and waits for it. A command that fails
// is for the caller to judge; only one that docker can't be started for, or
// that takes longer than runTimeout, fails the test.
func (container Container) Run(test *testing.T, command Command) Result {
	test.Helper()
	arguments := []string{"exec", "--interactive", "--user", command.User}
	for _, variable := range command.Environment {
		arguments = append(arguments, "--env", variable)
	}
	arguments = append(arguments, container.ID)
	return runDocker(test, command.Input, append(arguments, command.Arguments...)...)
}

// MustRun runs a command as root that has to succeed, and returns its output
// without surrounding white space.
func (container Container) MustRun(test *testing.T, arguments ...string) string {
	test.Helper()
	result := container.Run(test, Command{Arguments: arguments})
	if result.ExitCode != 0 {
		test.Fatalf("%s in the container ended with exit code %d:\n%s", strings.Join(arguments, " "), result.ExitCode, result.Output)
	}
	return strings.TrimSpace(result.Output)
}

// WriteFile writes a file in the container, readable by everyone.
func (container Container) WriteFile(test *testing.T, path, content string) {
	test.Helper()
	// The path is an argument of the script, not part of its text.
	result := container.Run(test, Command{Arguments: []string{"sh", "-c", `umask 022 && cat >"$1"`, "sh", path}, Input: content})
	if result.ExitCode != 0 {
		test.Fatalf("writing %s in the container: %s", path, result.Output)
	}
}

// log returns what the container wrote to its terminal. It's for a cleanup,
// so it doesn't use the test's context, which has ended by then.
func (container Container) log(test *testing.T) string {
	test.Helper()
	cleanupContext, cancelCleanup := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancelCleanup()
	output, logError := dockerCommand(cleanupContext, "logs", container.ID).CombinedOutput()
	if logError != nil {
		return fmt.Sprintf("%s(%v)", output, logError)
	}
	return string(output)
}

// WaitUntil waits until condition reports that it's met, and fails the test
// if that takes longer than timeout. progress says what condition saw last,
// for that failure. Give a timeout that a busy machine also keeps: it costs
// nothing when all is well.
func WaitUntil(test *testing.T, timeout time.Duration, awaited string, condition func() (progress string, isMet bool)) {
	test.Helper()
	deadline := time.Now().Add(timeout)
	for {
		progress, isMet := condition()
		if isMet {
			return
		}
		if time.Now().After(deadline) {
			test.Fatalf("waited %v for %s; last seen:\n%s", timeout, awaited, progress)
		}
		time.Sleep(pollInterval)
	}
}

// label is the label on all that a test creates.
func label(test *testing.T) string {
	return fmt.Sprintf("elohim.test=%s", test.Name())
}

// removeAtEnd runs a docker command that removes something when the test
// ends. What was created last is removed first, so a network is empty by then.
func removeAtEnd(test *testing.T, arguments ...string) {
	test.Helper()
	test.Cleanup(func() {
		// The test's own context has ended by now.
		cleanupContext, cancelCleanup := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cancelCleanup()
		if output, removeError := dockerCommand(cleanupContext, arguments...).CombinedOutput(); removeError != nil {
			test.Errorf("docker %s: %v\n%s", strings.Join(arguments, " "), removeError, output)
		}
	})
}

// mustRunDocker runs a docker command that has to succeed, and returns its
// standard output without surrounding white space.
func mustRunDocker(test *testing.T, input string, arguments ...string) string {
	test.Helper()
	commandContext, cancelCommand := testContext(test)
	defer cancelCommand()
	command := dockerCommand(commandContext, arguments...)
	var standardOutput, standardError bytes.Buffer
	command.Stdin, command.Stdout, command.Stderr = strings.NewReader(input), &standardOutput, &standardError
	if runError := command.Run(); runError != nil {
		test.Fatalf("docker %s: %v (these tests need Docker, for the user that runs them)\n%s%s",
			strings.Join(arguments, " "), runError, standardOutput.String(), standardError.String())
	}
	return strings.TrimSpace(standardOutput.String())
}

// runDocker runs a docker command that may fail.
func runDocker(test *testing.T, input string, arguments ...string) Result {
	test.Helper()
	remainingContext, cancelRemaining := testContext(test)
	defer cancelRemaining()
	commandContext, cancelCommand := context.WithTimeout(remainingContext, runTimeout)
	defer cancelCommand()
	command := dockerCommand(commandContext, arguments...)
	command.Stdin = strings.NewReader(input)
	output, runError := command.CombinedOutput()
	if commandContext.Err() != nil {
		test.Fatalf("docker %s ran for too long and was stopped:\n%s", strings.Join(arguments, " "), output)
	}
	if exitError, hasExited := errors.AsType[*exec.ExitError](runError); hasExited {
		return Result{ExitCode: exitError.ExitCode(), Output: string(output)}
	}
	if runError != nil {
		test.Fatalf("docker %s: %v", strings.Join(arguments, " "), runError)
	}
	return Result{Output: string(output)}
}

// testContext is the test's context, ending early enough to clean up before
// go test kills the process for taking too long.
func testContext(test *testing.T) (context.Context, context.CancelFunc) {
	if deadline, isSet := test.Deadline(); isSet {
		return context.WithDeadline(test.Context(), deadline.Add(-cleanupReserve))
	}
	return context.WithCancel(test.Context())
}

func dockerCommand(ctx context.Context, arguments ...string) *exec.Cmd {
	//nolint:gosec // G204: the arguments are the tests' own, and no shell on this machine reads them.
	return exec.CommandContext(ctx, "docker", arguments...)
}
