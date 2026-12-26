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
	_ "embed" // for the Dockerfiles
	"errors"
	"fmt"
	"net"
	"os/exec"
	"path/filepath"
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
	// bootTimeout bounds the start of systemd, a Docker daemon or a registry
	// in a container, which takes a second or two on an idle machine.
	bootTimeout = 3 * time.Minute
	// runTimeout bounds a command in a container, so one that hangs doesn't
	// hold up the test until its time runs out.
	runTimeout = 5 * time.Minute
	// dialTimeout bounds one attempt to connect to a container.
	dialTimeout = 5 * time.Second
	// pollInterval is the wait between two looks at a condition.
	pollInterval = 100 * time.Millisecond
)

//go:embed debian.Dockerfile
var debianDockerfile string

//go:embed docker-host.Dockerfile
var dockerHostDockerfile string

//go:embed networked-docker-host.Dockerfile
var networkedDockerHostDockerfile string

//go:embed registry.Dockerfile
var registryDockerfile string

// Network is a Docker network of a test's own, from NewNetwork or
// NewOpenNetwork. Containers on it reach each other and this machine, and on
// one from NewNetwork nothing else.
type Network struct {
	ID string
	// Gateway is this machine's address on the network. A server for the
	// containers listens there, and not on loopback, which they can't reach;
	// let the system pick its port.
	Gateway string
}

// Volume is a Docker volume of a test's own, from NewVolume.
type Volume struct {
	Name string
	// Folder is where the volume's files are on this machine. A folder below it, mounted
	// into a container by its path, stands in for one that a user has made there.
	Folder string
}

// Container is a container of a test's own, running since Start,
// StartDebianHost, StartDockerHost or StartNetworkedDockerHost returned it. That function also has it
// removed when its test ends, so a test never removes it itself.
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
	return BuildImageFrom(test, dockerfile, test.TempDir())
}

// BuildImageFrom is BuildImage for a Dockerfile that copies files from folder, which is on
// this machine. buildArguments are more options of docker build.
func BuildImageFrom(test *testing.T, dockerfile, folder string, buildArguments ...string) string {
	test.Helper()
	// The label makes this image the test's own: without it, tests side by
	// side would build the same ID, and remove it from under each other.
	arguments := append([]string{"build", "--quiet", "--label", label(test), "--label", fmt.Sprintf("elohim.run=%d", time.Now().UnixNano()), "--file", "-"}, buildArguments...)
	imageID := mustRunDocker(test, dockerfile, append(arguments, folder)...)
	removeAtEnd(test, "image", "rm", imageID)
	return imageID
}

// ExportImage builds an image from the text of a Dockerfile that copies files from folder,
// for platform (linux/arm64), and returns the path of a tar archive with all that is in it.
// The platform may be another than this machine's as long as the Dockerfile runs nothing.
func ExportImage(test *testing.T, dockerfile, folder, platform string) (archivePath string) {
	test.Helper()
	archivePath = filepath.Join(test.TempDir(), "image.tar")
	mustRunDocker(test, dockerfile, "build", "--quiet", "--platform", platform, "--output", fmt.Sprintf("type=tar,dest=%s", archivePath), "--file", "-", folder)
	return archivePath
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
	return createNetwork(test, "--internal")
}

// NewOpenNetwork is NewNetwork for containers that also have to reach the
// internet. No test of task check may depend on that, so use it only for one
// that is run by hand, such as the check of a published release.
func NewOpenNetwork(test *testing.T) Network {
	test.Helper()
	return createNetwork(test)
}

// createNetwork creates a network for test, with more options of docker
// network create, and removes it when test ends.
func createNetwork(test *testing.T, options ...string) Network {
	test.Helper()
	arguments := append([]string{"network", "create", "--label", label(test)}, options...)
	networkID := mustRunDocker(test, "", append(arguments, fmt.Sprintf("elohim-test-%d", time.Now().UnixNano()))...)
	removeAtEnd(test, "network", "rm", networkID)
	gateway := mustRunDocker(test, "", "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", networkID)
	return Network{ID: networkID, Gateway: gateway}
}

// NewVolume creates an empty volume with a name for test and removes it when test ends.
// Pass its name to Start (--volume). Only root can write to it at first, so a container
// of the test's has to give it to another user. createArguments are more options of
// docker volume create. A volume in memory (--opt type=tmpfs --opt device=tmpfs) has its
// files only while a container that uses it runs.
func NewVolume(test *testing.T, createArguments ...string) Volume {
	test.Helper()
	arguments := append([]string{"volume", "create", "--label", label(test)}, createArguments...)
	name := mustRunDocker(test, "", append(arguments, fmt.Sprintf("elohim-test-%d", time.Now().UnixNano()))...)
	removeAtEnd(test, "volume", "rm", name)
	return Volume{Name: name, Folder: mustRunDocker(test, "", "volume", "inspect", "--format", "{{.Mountpoint}}", name)}
}

// Start creates a container and starts it. The arguments are those of docker
// create: options, the image and its command. It doesn't wait for anything
// in the container.
//
// The container has a cgroup namespace of its own, whatever the daemon's
// default is: the hosts below make their /sys/fs/cgroup writable and change it,
// which without one would be this machine's. The test fails before the
// container starts if Docker says it wouldn't have one.
func Start(test *testing.T, createArguments ...string) Container {
	test.Helper()
	// Created and started in two steps, so a container that doesn't start
	// has an ID to remove it by.
	containerID := mustRunDocker(test, "", append([]string{"create", "--label", label(test), "--cgroupns", "private"}, createArguments...)...)
	removeAtEnd(test, "rm", "--force", "--volumes", containerID)
	if cgroupNamespace := mustRunDocker(test, "", "inspect", "--format", "{{.HostConfig.CgroupnsMode}}", containerID); cgroupNamespace != "private" {
		test.Fatalf("container %.12s would have the cgroup namespace %q, want a private one: it isn't started, since it could change this machine's cgroups",
			containerID, cgroupNamespace)
	}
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
	waitForBoot(test, host, "systemd to boot", func() (progress string, hasBooted bool) {
		result := host.Run(test, Command{Arguments: []string{"systemctl", "is-system-running"}})
		state := strings.TrimSpace(result.Output)
		// Degraded is booted, with a unit that failed: which of Debian's own
		// units work depends on the machine Docker runs on.
		return state, state == "running" || state == "degraded"
	})
	return host
}

// ImageStore is how a Docker daemon keeps its images. A new installation has
// the containerd store since Docker 29; one that was updated keeps the classic
// one. An image's ID is another hash in each.
type ImageStore string

// The two stores, for StartDockerHost.
const (
	ContainerdStore ImageStore = "containerd"
	ClassicStore    ImageStore = "classic"
)

// StartDockerHost starts a container that stands in for a machine with Docker
// and Compose, and waits until its daemon answers. The daemon and its
// containers are the test's own: it shares nothing with the Docker that runs
// the test, and all it holds is removed with the container. Its root is a
// shared mount, as on a machine with systemd, but it doesn't run systemd or
// D-Bus. Its containers can only use the host's network
// (StartNetworkedDockerHost is for others). It pulls images from
// registryAddress (StartRegistry) without TLS, and keeps them in store.
// createArguments are more options of docker create.
//
// It isn't privileged: it has Docker's default capabilities and device
// restrictions, plus CAP_SYS_ADMIN for the mounts and cgroups of its
// containers and CAP_NET_ADMIN for a network namespace the daemon always
// makes. Docker's system call filter is off, since it refuses the keyctl and
// pivot_root that starting a container takes, and so is AppArmor, whose
// profile refuses every mount. That makes it no boundary: root in it could
// mount /proc writable and so change this machine's kernel settings. Run only
// our own code in it.
func StartDockerHost(test *testing.T, network Network, registryAddress string, store ImageStore, createArguments ...string) Container {
	test.Helper()
	host := startDocker(test, dockerHostDockerfile, network, createArguments,
		fmt.Sprintf("--insecure-registry=%s", registryAddress), fmt.Sprintf("--feature=containerd-snapshotter=%t", store == ContainerdStore))
	status := host.MustRun(test, "docker", "info", "--format", "{{.DriverStatus}}")
	if isContainerd := strings.Contains(status, "io.containerd.snapshotter"); isContainerd != (store == ContainerdStore) {
		test.Fatalf("the host's Docker doesn't have the %s image store: %s", store, status)
	}
	return host
}

// StartNetworkedDockerHost is StartDockerHost for containers that have a
// Docker network of their own and forwarded ports, which are open at the
// host's address. Volumes with a name look to their containers as they do on a
// real machine.
//
// It has one more right, CAP_SYS_PTRACE: Docker opens a container's network,
// and docker exec its other namespaces, through /proc, which the kernel
// refuses without it once the container runs as another user than root. It only
// reaches the host's own processes, not this machine's.
func StartNetworkedDockerHost(test *testing.T, network Network, registryAddress string) Container {
	test.Helper()
	// Without it, Docker would keep the host's volumes below one without a name,
	// which the hub takes them for then.
	storage := NewVolume(test)
	return startDocker(test, networkedDockerHostDockerfile, network,
		[]string{"--cap-add", "SYS_PTRACE", "--volume", fmt.Sprintf("%s:/var/lib/docker", storage.Name)},
		fmt.Sprintf("--insecure-registry=%s", registryAddress))
}

// startDocker starts a container with a Docker daemon from the image of
// dockerfile, and waits until the daemon answers. StartDockerHost says what
// rights it has, and why; createArguments can give it more.
func startDocker(test *testing.T, dockerfile string, network Network, createArguments []string, daemonArguments ...string) Container {
	test.Helper()
	arguments := append([]string{
		"--network", network.ID, "--cap-add", "SYS_ADMIN", "--cap-add", "NET_ADMIN",
		"--security-opt", "seccomp=unconfined", "--security-opt", "apparmor=unconfined",
	}, createArguments...)
	arguments = append(arguments, BuildImage(test, dockerfile))
	host := Start(test, append(arguments, daemonArguments...)...)
	waitForBoot(test, host, "the host's Docker daemon to answer", func() (progress string, hasBooted bool) {
		result := host.Run(test, Command{Arguments: []string{"docker", "version"}})
		return result.Output, result.ExitCode == 0
	})
	return host
}

// StartRegistry starts an empty image registry on network, for the daemon of
// a StartDockerHost to push to and pull from, and returns its host:port, the
// first part of its images' names.
func StartRegistry(test *testing.T, network Network) string {
	test.Helper()
	registry := Start(test, "--network", network.ID, BuildImage(test, registryDockerfile))
	address := net.JoinHostPort(registry.Address, "5000")
	waitForBoot(test, registry, "the registry to listen", func() (progress string, hasBooted bool) {
		dialContext, cancelDial := context.WithTimeout(test.Context(), dialTimeout)
		defer cancelDial()
		connection, dialError := (&net.Dialer{}).DialContext(dialContext, "tcp", address)
		if dialError != nil {
			return dialError.Error(), false
		}
		// Only the connect mattered.
		_ = connection.Close()
		return "", true
	})
	return address
}

// waitForBoot is WaitUntil for what container starts, with bootTimeout. If it
// doesn't boot, the test also logs what the container wrote.
func waitForBoot(test *testing.T, container Container, awaited string, condition func() (progress string, hasBooted bool)) {
	test.Helper()
	hasBooted := false
	test.Cleanup(func() {
		if !hasBooted {
			test.Logf("the log of container %.12s:\n%s", container.ID, container.Logs(test))
		}
	})
	WaitUntil(test, bootTimeout, awaited, condition)
	hasBooted = true
}

// Run runs a command in the container and waits for it. A command that fails
// is for the caller to judge; only one that docker can't be started for, or
// that takes longer than runTimeout, fails the test.
func (container Container) Run(test *testing.T, command Command) Result {
	test.Helper()
	arguments := []string{"exec", "--user", command.User}
	// Only with an input: Docker sometimes loses the end of an empty one, and a
	// command that reads it then waits forever.
	if command.Input != "" {
		arguments = append(arguments, "--interactive")
	}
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

// ExitCode returns the exit code of the container's command, once it has ended.
func (container Container) ExitCode(test *testing.T) (exitCode int, hasEnded bool) {
	test.Helper()
	state := mustRunDocker(test, "", "inspect", "--format", "{{.State.Status}} {{.State.ExitCode}}", container.ID)
	if _, scanError := fmt.Sscanf(state, "exited %d", &exitCode); scanError != nil {
		return 0, false
	}
	return exitCode, true
}

// Stop ends the container as docker stop does, but gives its command half a
// minute for that, and returns the command's exit code. It fails the test if
// the container hasn't ended then.
func (container Container) Stop(test *testing.T) (exitCode int) {
	test.Helper()
	mustRunDocker(test, "", "stop", "--time", "30", container.ID)
	exitCode, hasEnded := container.ExitCode(test)
	if !hasEnded {
		test.Fatalf("container %.12s was stopped, but hasn't ended", container.ID)
	}
	return exitCode
}

// Logs returns what the container's command has written so far. A cleanup may
// call it too, so it doesn't use the test's context, which has ended by then.
func (container Container) Logs(test *testing.T) string {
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
