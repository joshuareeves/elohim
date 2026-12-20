//go:build integration

package hub

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"elohim/internal/shared/containertest"
)

// Integration tests for spec m1/install-bundles, AC-14. They paste the removal
// block into Debian containers, never on this machine, which it would take an
// agent away from. What they install comes from a running hub's API.

// removalBlock returns the block that removes the agent from a Linux machine.
func removalBlock(test *testing.T) string {
	test.Helper()
	block, readError := os.ReadFile("bundles/remove.sh")
	if readError != nil {
		test.Fatal(readError)
	}
	return string(block)
}

// nothingThereText is the whole line that the removal block ends with on a
// machine without an agent.
func nothingThereText() string {
	return fmt.Sprintf("elohim: there was nothing to remove. An agent in Docker is removed with %q, beside its compose.yaml, and then %q.\n",
		composeRemovalCommand, imageRemovalCommand)
}

// checkRemoval pastes the removal block on machine, and checks that it ends
// with wantExitCode after writing all of wantOutput.
func checkRemoval(test *testing.T, machine containertest.Container, wantExitCode int, wantOutput ...string) {
	test.Helper()
	checkRemovalWith(test, machine, nil, wantExitCode, wantOutput...)
}

// checkRemovalWith is checkRemoval with NAME=value entries in the environment.
// It returns what the removal wrote.
func checkRemovalWith(test *testing.T, machine containertest.Container, environment []string, wantExitCode int, wantOutput ...string) string {
	test.Helper()
	result := machine.Run(test, containertest.Command{Arguments: []string{"bash"}, Input: removalBlock(test), Environment: environment})
	if result.ExitCode != wantExitCode {
		test.Errorf("the removal ended with exit code %d, want %d:\n%s", result.ExitCode, wantExitCode, result.Output)
	}
	for _, want := range wantOutput {
		if !strings.Contains(result.Output, want) {
			test.Errorf("the removal wrote\n%s\nwant it to hold %q", result.Output, want)
		}
	}
	return result.Output
}

const (
	removedText = "elohim: done. The agent is removed."
	// What is said of a link that is removed, with where it led.
	keptKeyLine   = "elohim: /var/lib/elohim-agent led to %s. The agent's key may still be there, if that is on a disk that isn't connected now.\n"
	leftoversText = "elohim: NOT everything was removed. What is left:"
)

// checkServiceGone checks that systemd neither runs nor remembers the agent.
func checkServiceGone(test *testing.T, machine containertest.Container) {
	test.Helper()
	if units := machine.MustRun(test, "systemctl", "list-units", "--all", "--no-legend", "elohim-agent*"); units != "" {
		test.Errorf("systemd still lists %s", units)
	}
}

// AC-14: pasted on a machine with a running agent, the block stops it, names
// each thing it removes and leaves the machine as it was before the install,
// but for the journal. A second paste finds nothing and succeeds. An agent
// installed afterwards enrolls.
func TestLinuxRemovalUndoesAnInstall(test *testing.T) {
	test.Parallel()
	agentBinary := buildAgent(test, "0.3.0")
	environment := newInstallEnvironment(test, agentBinary)
	machine := environment.startMachine(test)
	before := installedFiles(test, machine)
	checkRemoval(test, machine, 0, nothingThereText())
	registered := environment.register(test, machine.Address)
	mustPaste(test, machine, registered.Bundle)
	environment.waitUntilUp(test, "v0.3.0")
	processID := mainProcessID(test, machine)
	installedBefore := installedFiles(test, machine)
	refusedResult := machine.Run(test, containertest.Command{Arguments: []string{"bash"}, Input: removalBlock(test), User: "nobody"})
	if refusedResult.ExitCode == 0 || !strings.Contains(refusedResult.Output, "elohim: This needs root.") || !strings.Contains(refusedResult.Output, "elohim: nothing was removed.") {
		test.Errorf("without root the removal ended with exit code %d:\n%s\nwant it to ask for root", refusedResult.ExitCode, refusedResult.Output)
	}
	checkUnchanged(test, installedBefore, installedFiles(test, machine))

	checkRemoval(test, machine, 0,
		"elohim: stopped elohim-agent.service\n", "elohim: disabled elohim-agent.service. ",
		fmt.Sprintf("elohim: removed %s\n", agentUnitPath), fmt.Sprintf("elohim: removed %s\n", agentBinaryPath), fmt.Sprintf("elohim: removed %s\n", agentStateFolder),
		removedText)

	checkUnchanged(test, before, installedFiles(test, machine))
	checkServiceGone(test, machine)
	if result := machine.Run(test, containertest.Command{Arguments: []string{"test", "-e", fmt.Sprintf("/proc/%s", processID)}}); result.ExitCode == 0 {
		test.Error("the agent's process is still there")
	}
	if log := agentLog(test, machine); !strings.Contains(log, "agent listening for the hub") {
		test.Errorf("the journal has of the agent only\n%s\nwant what it logged before", log)
	}
	checkRemoval(test, machine, 0, nothingThereText(), "elohim: not running: elohim-agent.service\n",
		fmt.Sprintf("elohim: not there: %s\n", agentUnitPath), fmt.Sprintf("elohim: not there: %s\n", agentBinaryPath), fmt.Sprintf("elohim: not there: %s\n", agentStateFolder))
	checkUnchanged(test, before, installedFiles(test, machine))

	connectionsBefore := environment.connectionCount()
	mustPaste(test, machine, environment.issueToken(test, registered.MachineID).Bundle)
	containertest.WaitUntil(test, agentConnectTimeout, "the hub to connect to the new agent", func() (progress string, isConnected bool) {
		return environment.hub.logs.String(), environment.connectionCount() > connectionsBefore
	})
	checkInstalled(test, machine, agentBinary)
}

// stubbornAgent stands in for an agent that ends only when it's killed, or
// fails to start while there is a certain file on the machine.
const stubbornAgent = `#!/bin/sh
[ "$1" = enroll ] && exit
[ -e /tmp/run-fails ] && exit 1
trap '' TERM
while true; do sleep 1; done
`

// AC-14: after an install that was killed or that failed, the block removes
// what is there, the installer's temporary files included. Files with similar
// names stay, and so does a drop-in folder, which is named. An agent that
// doesn't stop is ended by systemd, which then doesn't list a failed service.
func TestLinuxRemovalCleansUpAfterAFailedInstall(test *testing.T) {
	test.Parallel()
	environment := newInstallEnvironment(test, []byte(stubbornAgent))
	machine := environment.startMachine(test)
	// The installer runs this when both of its temporary files are there.
	machine.MustRun(test, "mkdir", "/opt/killing")
	machine.WriteFile(test, "/opt/killing/chown", "#!/bin/sh\nkill -KILL \"$PPID\"\n")
	machine.MustRun(test, "chmod", "0755", "/opt/killing/chown")
	for _, neighbour := range []string{
		"/usr/local/bin/elohim-agent.backup", "/usr/local/bin/elohim-agent.new.tar.gz", "/usr/local/bin/elohim-agent.new.1234567", "/usr/local/bin/elohim-agent2",
		"/etc/systemd/system/elohim-agent.service.backup", "/var/lib/elohim-agent.backup", "/var/lib/elohim-agent2",
	} {
		machine.WriteFile(test, neighbour, "not the agent's")
	}
	before := installedFiles(test, machine)
	bundle := environment.register(test, machine.Address).Bundle

	machine.Run(test, containertest.Command{Arguments: []string{"bash"}, Input: bundle, Environment: []string{"PATH=/opt/killing:/usr/bin:/usr/sbin"}})
	temporaryFiles := strings.Fields(machine.MustRun(test, "find", "/etc/systemd/system", "/usr/local/bin", "-name", "elohim-agent*.new.??????", "-not", "-name", "*.tar.gz"))
	if len(temporaryFiles) != 2 {
		test.Fatalf("the killed installer left %q, want its two temporary files", temporaryFiles)
	}
	// What an agent that died during an update leaves (m1/agent-update).
	updateFile := fmt.Sprintf("%s.new.update", agentBinaryPath)
	machine.WriteFile(test, updateFile, "half an agent")
	checkRemoval(test, machine, 0, fmt.Sprintf("elohim: removed %s\n", temporaryFiles[0]), fmt.Sprintf("elohim: removed %s\n", temporaryFiles[1]),
		fmt.Sprintf("elohim: removed %s\n", updateFile), removedText)
	checkUnchanged(test, before, installedFiles(test, machine))

	machine.MustRun(test, "touch", "/tmp/run-fails")
	if result := paste(test, machine, bundle); result.ExitCode == 0 {
		test.Fatalf("with an agent that doesn't run, the bundle ended with exit code 0:\n%s", result.Output)
	}
	checkRemoval(test, machine, 0, "elohim: stopped elohim-agent.service\n", removedText)
	checkUnchanged(test, before, installedFiles(test, machine))
	checkServiceGone(test, machine)

	machine.MustRun(test, "rm", "/tmp/run-fails")
	machine.MustRun(test, "mkdir", "/etc/systemd/system/elohim-agent.service.d")
	machine.WriteFile(test, "/etc/systemd/system/elohim-agent.service.d/override.conf", "[Service]\nTimeoutStopSec=1\n")
	before = installedFiles(test, machine)
	mustPaste(test, machine, bundle)
	processID := mainProcessID(test, machine)
	// A second link to the unit, as an administrator can add one.
	machine.MustRun(test, "systemctl", "add-wants", "graphical.target", "elohim-agent.service")
	checkRemoval(test, machine, 0, "elohim: /etc/systemd/system/elohim-agent.service.d stays: ", removedText)
	checkUnchanged(test, before, installedFiles(test, machine))
	if result := machine.Run(test, containertest.Command{Arguments: []string{"test", "-e", fmt.Sprintf("/proc/%s", processID)}}); result.ExitCode == 0 {
		test.Error("the agent that doesn't stop is still there")
	}
	if failedUnits := machine.MustRun(test, "systemctl", "list-units", "--failed", "--no-legend", "elohim-agent*"); failedUnits != "" {
		test.Errorf("systemd lists the failed unit %s", failedUnits)
	}
}

// removalCase is a machine with an agent on it that something is unusual about.
type removalCase struct {
	// prepare and check are shell scripts that run on the machine before and
	// after the removal, as root. They fail the test by failing. check reads
	// what the removal wrote from its standard input, and sets kept to the one
	// path of the agent that is expected to stay.
	prepare, check string
	environment    []string
	wantExitCode   int
	wantOutput     []string
	// repair is a script that takes away what kept the removal from being
	// complete. Pasted again it then is.
	repair string
}

// AC-14: nothing is deleted through a link or a mount, and no other service is
// stopped through a link. What can't be removed or looked up doesn't stop the
// rest, and is listed at the end, with the reason.
func TestLinuxRemovalStaysInItsOwnPaths(test *testing.T) {
	test.Parallel()
	environment := newInstallEnvironment(test, []byte(halfwayAgent))
	machine := environment.startMachine(test)
	// Programs that some cases put in place of the machine's own.
	for path, program := range map[string]string{
		"/opt/broken-cut/cut": `echo 'this is broken' >&2; exit 1`,
		"/opt/broken-rm/rm":   `for path; do :; done; [ "$path" = /var/lib/elohim-agent ] && { echo 'this is broken' >&2; exit 1; }; exec /usr/bin/rm "$@"`,
		// It fails for one path, after it ended the other process if it has to.
		"/opt/broken-stat/stat": `for path; do :; done; case "$path" in $brokenPath) ;; *) exec /usr/bin/stat "$@" ;; esac
			if [ -n "${endsProcess:-}" ]; then kill "$(cat /run/other-agent.pid)"; timeout 20 tail --pid="$(cat /run/other-agent.pid)" -f /dev/null; fi
			echo 'this is broken' >&2; exit 1`,
		"/opt/broken/systemctl":      `[ "$1" = "$brokenCommand" ] && { echo 'this is broken' >&2; exit 1; }; exec /usr/bin/systemctl "$@"`,
		"/opt/wrong-folder/readlink": `echo /another/folder`,
		"/opt/german/ls":             `[ "$LC_ALL" = C ] && exec /usr/bin/ls "$@"; echo "ls: Zugriff nicht moeglich: Datei oder Verzeichnis nicht gefunden" >&2; exit 2`,
	} {
		machine.MustRun(test, "mkdir", filepath.Dir(path))
		machine.WriteFile(test, path, fmt.Sprintf("#!/bin/sh\n%s\n", program))
		machine.MustRun(test, "chmod", "0755", path)
	}
	// Every case starts from this one install, put back each time.
	mustPaste(test, machine, environment.register(test, machine.Address).Bundle)
	machine.MustRun(test, "tar", "--create", "--file", "/srv/installed.tar", "--directory", "/", "etc/systemd/system/elohim-agent.service",
		"etc/systemd/system/multi-user.target.wants/elohim-agent.service", "usr/local/bin/elohim-agent", "var/lib/elohim-agent")
	const reinstallScript = `find /srv -mindepth 1 -maxdepth 1 -not -name installed.tar -exec rm -r --one-file-system {} +
		tar --extract --file /srv/installed.tar --directory /; systemctl daemon-reload; systemctl start elohim-agent.service`
	const checkRemovedScript = `
		for path in /etc/systemd/system/multi-user.target.wants/elohim-agent.service /etc/systemd/system/elohim-agent.service /usr/local/bin/elohim-agent /var/lib/elohim-agent
		do [ "$path" = "$kept" ] || { ls -d "$path" 2>/dev/null && exit 1; }; done; true`
	// Runs our program, which is sleep here, outside the service.
	const startProcessScript = `setsid /usr/local/bin/elohim-agent infinity >/dev/null 2>&1 & echo "$!" >/run/other-agent.pid`
	const startOtherProcessScript = `systemctl stop elohim-agent.service; cp /usr/bin/sleep /usr/local/bin/elohim-agent; ` + startProcessScript
	const endProcessScript = `kill "$(cat /run/other-agent.pid)"; timeout 20 tail --pid="$(cat /run/other-agent.pid)" -f /dev/null; `
	const processLine = `  process $(cat /run/other-agent.pid), which runs /usr/local/bin/elohim-agent and was not ended`
	const perhapsProcessLine = `  perhaps process $(cat /run/other-agent.pid), which runs /usr/local/bin/elohim-agent, unless it is a container's, which could not be looked up`
	const checkNoServiceScript = `[ -z "$(systemctl list-units --all --no-legend 'elohim-agent*')" ]; for processFolder in /proc/[0-9]*
		do case "$(tr '\0' ' ' <"$processFolder/cmdline")" in "sleep infinity "*) exit 1 ;; esac; done 2>/dev/null; `
	deletedUnitOutput := []string{
		"elohim: stopped elohim-agent.service\n", "elohim: not there: /etc/systemd/system/elohim-agent.service\n",
		"elohim: removed /usr/local/bin/elohim-agent\n", "elohim: removed /var/lib/elohim-agent\n",
		"elohim: removed /etc/systemd/system/multi-user.target.wants/elohim-agent.service, which was a link", removedText,
	}
	cases := map[string]removalCase{
		"a state folder that is a link": {
			prepare:      `mv /var/lib/elohim-agent /srv/state; ln -s ../../srv/state /var/lib/elohim-agent`,
			wantExitCode: 1,
			wantOutput: []string{
				leftoversText + "\n  /var/lib/elohim-agent\n",
				"/var/lib/elohim-agent is a link to /srv/state. That folder is not empty, so the agent's key may be in there. Delete that folder, if you need nothing else in it, then paste this again.\n",
			},
			check:  `kept=/var/lib/elohim-agent; test -f /srv/state/token`,
			repair: `rm -r /srv/state`,
		},
		"a state folder that is a link to an empty folder": {
			prepare:    `rm -r /var/lib/elohim-agent; mkdir /srv/empty; ln -s ../../srv/empty /var/lib/elohim-agent`,
			wantOutput: []string{"elohim: removed /var/lib/elohim-agent, which was a link to ../../srv/empty\n" + fmt.Sprintf(keptKeyLine, "/srv/empty"), removedText},
			check:      `test -d /srv/empty; [ "$(grep -c ' led to ')" = 1 ]`,
		},
		"a state folder that is a link to nowhere": {
			prepare:    `rm -r /var/lib/elohim-agent; ln -s /srv/disk/state /var/lib/elohim-agent`,
			wantOutput: []string{"elohim: removed /var/lib/elohim-agent, which was a link to /srv/disk/state\n" + fmt.Sprintf(keptKeyLine, "/srv/disk/state"), removedText},
			check:      `[ "$(grep -c ' led to ')" = 1 ]`,
		},
		"a state folder that is a link that can't be removed": {
			prepare:      `rm -r /var/lib/elohim-agent; ln -s /srv/disk/state /var/lib/elohim-agent`,
			environment:  []string{"PATH=/opt/broken-rm:/usr/bin:/usr/sbin"},
			wantExitCode: 1,
			wantOutput:   []string{leftoversText + "\n  /var/lib/elohim-agent\nelohim: what went wrong:\n  this is broken\n"},
			check:        `kept=/var/lib/elohim-agent; grep ' led to ' && exit 1`,
		},
		"a state folder that is a link to what can't be read": {
			prepare:      `rm -r /var/lib/elohim-agent; ln -s elohim-agent /var/lib/elohim-agent`,
			wantExitCode: 1,
			wantOutput: []string{
				leftoversText + "\n  /var/lib/elohim-agent\n", "/var/lib/elohim-agent is a link to elohim-agent. That folder could not be read (ls: ", "Too many levels of symbolic links",
			},
			check:  `kept=/var/lib/elohim-agent`,
			repair: `rm /var/lib/elohim-agent`,
		},
		"a file and a folder elsewhere under links of our names": {
			prepare: `mv /usr/local/bin/elohim-agent /srv/program; ln -s /srv/program /usr/local/bin/elohim-agent
				mkdir /srv/folder; touch /srv/folder/file; ln -s /srv/folder /usr/local/bin/elohim-agent.new.abc123
				ln -s /srv/folder /var/lib/elohim-agent/link`,
			wantOutput: []string{"elohim: removed /usr/local/bin/elohim-agent, which was a link to /srv/program\n", removedText},
			check:      `test -f /srv/program; test -f /srv/folder/file`,
		},
		"a state folder that is a mount point": {
			prepare: `systemctl stop elohim-agent.service; mount -t tmpfs -o size=1m state /var/lib/elohim-agent
				mkdir /var/lib/elohim-agent/folder; touch /var/lib/elohim-agent/token /var/lib/elohim-agent/folder/file`,
			wantExitCode: 1,
			wantOutput: []string{
				leftoversText + "\n  /var/lib/elohim-agent\n", "/var/lib/elohim-agent is a mount point. Unmount it first.", "Device or resource busy",
			},
			check:  `kept=/var/lib/elohim-agent; test -z "$(ls -A /var/lib/elohim-agent)"`,
			repair: `umount /var/lib/elohim-agent`,
		},
		"mounts in the state folder": {
			// The folder above is a link, so the mount table has another path.
			prepare: `mv /var/lib /srv/lib; ln -s /srv/lib /var/lib
				mkdir /srv/data /var/lib/elohim-agent/other /var/lib/elohim-agent/same
				mount -t tmpfs -o size=1m other /var/lib/elohim-agent/other; mount --bind /srv/data /var/lib/elohim-agent/same
				touch /srv/data/file /var/lib/elohim-agent/other/file`,
			wantExitCode: 1,
			wantOutput: []string{
				leftoversText + "\n  /var/lib/elohim-agent\n", " is mounted in /var/lib/elohim-agent. Unmount it first", "elohim: removed only the files directly in /var/lib/elohim-agent\n",
			},
			check:  `kept=/var/lib/elohim-agent; test -f /srv/data/file; test -f /var/lib/elohim-agent/other/file; [ ! -e /var/lib/elohim-agent/token ]`,
			repair: `umount /var/lib/elohim-agent/other /var/lib/elohim-agent/same; rm /var/lib; mv /srv/lib /var/lib`,
		},
		"a mounted file directly in the state folder": {
			prepare:      `touch /srv/key /var/lib/elohim-agent/key; mount --bind /srv/key /var/lib/elohim-agent/key`,
			wantExitCode: 1,
			wantOutput:   []string{"Not all files directly in /var/lib/elohim-agent could be removed: rm: ", "/var/lib/elohim-agent/key': Device or resource busy"},
			check:        `kept=/var/lib/elohim-agent; grep "removed only the files" && exit 1; test -f /srv/key; [ ! -e /var/lib/elohim-agent/token ]`,
			repair:       `umount /var/lib/elohim-agent/key`,
		},
		"a mount table that can't be read": {
			prepare:      `mkdir /srv/data /var/lib/elohim-agent/same; touch /srv/data/file; mount --bind /srv/data /var/lib/elohim-agent/same`,
			environment:  []string{"PATH=/opt/broken-cut:/usr/bin:/usr/sbin"},
			wantExitCode: 1,
			wantOutput:   []string{leftoversText + "\n  /var/lib/elohim-agent\n", "It could not be found out what is mounted in /var/lib/elohim-agent. Look if something is mounted in there, and delete /var/lib/elohim-agent yourself.\n"},
			check:        `kept=/var/lib/elohim-agent; test -f /srv/data/file; [ ! -e /var/lib/elohim-agent/token ]`,
			repair:       `umount /var/lib/elohim-agent/same`,
		},
		"a file system the mount table doesn't show": {
			// As a Btrfs subvolume is. Here it's the folder that is looked for in
			// the table that is wrong.
			prepare:      `mkdir /var/lib/elohim-agent/other; mount -t tmpfs -o size=1m other /var/lib/elohim-agent/other; touch /var/lib/elohim-agent/other/file`,
			environment:  []string{"PATH=/opt/wrong-folder:/usr/bin:/usr/sbin"},
			wantExitCode: 1,
			wantOutput:   []string{leftoversText + "\n  /var/lib/elohim-agent\n", "it's on a different device"},
			check:        `kept=/var/lib/elohim-agent; test -f /var/lib/elohim-agent/other/file; [ ! -e /var/lib/elohim-agent/token ]`,
			repair:       `umount /var/lib/elohim-agent/other`,
		},
		"a machine in another language": {
			environment: []string{"LC_ALL=de_DE.UTF-8", "PATH=/opt/german:/usr/bin:/usr/sbin"},
			wantOutput:  []string{removedText},
		},
		"a binary that can't be removed": {
			prepare: `systemctl stop elohim-agent.service; cp /usr/bin/sleep /usr/local/bin/elohim-agent
				mount --bind /usr/local/bin/elohim-agent /usr/local/bin/elohim-agent; ` + startProcessScript,
			wantExitCode: 1,
			wantOutput:   []string{"\n  /usr/local/bin/elohim-agent\nelohim: what went wrong:\n", "/usr/local/bin/elohim-agent': Device or resource busy"},
			check:        `kept=/usr/local/bin/elohim-agent; grep -x "` + processLine + `"`,
			repair:       endProcessScript + `umount /usr/local/bin/elohim-agent`,
		},
		"a process that runs our program outside the service": {
			prepare:      startOtherProcessScript,
			wantExitCode: 1,
			wantOutput:   []string{leftoversText + "\n  process "},
			check:        `[ "$(grep -c '^  ')" = 1 ]; kill -0 "$(cat /run/other-agent.pid)"`,
			repair:       endProcessScript,
		},
		"a container with a program of the same path": {
			// Seen from the machine, its process has that path too.
			prepare: `mkdir --parents /srv/container/usr/local/bin; cp /usr/bin/sleep /srv/container/usr/local/bin/elohim-agent
				cp --dereference --parents $(ldd /usr/bin/sleep | grep --only-matching '/[^ ]*') /srv/container
				setsid unshare --mount sh -ec 'mount --bind /srv/container /srv/container; cd /srv/container; mount --move . /
					exec chroot . /usr/local/bin/elohim-agent infinity' >/dev/null 2>&1 & echo "$!" >/run/other-agent.pid
				timeout 20 sh -c 'until [ "$(readlink "/proc/$(cat /run/other-agent.pid)/exe")" = /usr/local/bin/elohim-agent ]; do sleep 0.1; done'`,
			wantOutput: []string{removedText},
			check:      `kill -0 "$(cat /run/other-agent.pid)"`,
			repair:     endProcessScript,
		},
		"a process whose root folder can't be looked up": {
			prepare:      startOtherProcessScript,
			environment:  []string{"brokenPath=/proc/*/root", "PATH=/opt/broken-stat:/usr/bin:/usr/sbin"},
			wantExitCode: 1,
			wantOutput:   []string{leftoversText + "\n  perhaps process ", "elohim: what went wrong:\n  this is broken\n"},
			check:        `grep -x "` + perhapsProcessLine + `"; kill -0 "$(cat /run/other-agent.pid)"`,
			repair:       endProcessScript,
		},
		"a process on a machine whose root folder can't be looked up": {
			prepare:      startOtherProcessScript,
			environment:  []string{"brokenPath=/", "PATH=/opt/broken-stat:/usr/bin:/usr/sbin"},
			wantExitCode: 1,
			wantOutput:   []string{leftoversText + "\n  perhaps process ", "elohim: what went wrong:\n  this is broken\n"},
			check:        `grep -x "` + perhapsProcessLine + `"; kill -0 "$(cat /run/other-agent.pid)"`,
			repair:       endProcessScript,
		},
		"a process that ends while it is looked up": {
			prepare:     startOtherProcessScript,
			environment: []string{"brokenPath=/proc/*/root", "endsProcess=yes", "PATH=/opt/broken-stat:/usr/bin:/usr/sbin"},
			wantOutput:  []string{removedText},
			check:       `grep 'this is broken' && exit 1; kill -0 "$(cat /run/other-agent.pid)" 2>/dev/null && exit 1`,
		},
		"a folder in the place of the binary": {
			prepare:      `systemctl stop elohim-agent.service; rm /usr/local/bin/elohim-agent; mkdir /usr/local/bin/elohim-agent; touch /usr/local/bin/elohim-agent/file`,
			wantExitCode: 1,
			wantOutput:   []string{leftoversText + "\n  /usr/local/bin/elohim-agent\n", "Is a directory"},
			check:        `kept=/usr/local/bin/elohim-agent; test -f /usr/local/bin/elohim-agent/file`,
			repair:       `rm -r /usr/local/bin/elohim-agent`,
		},
		"a unit that is a link to another service": {
			prepare: `systemctl stop elohim-agent.service; systemctl disable elohim-agent.service
				printf '[Service]\nExecStart=/bin/sleep infinity\n[Install]\nWantedBy=multi-user.target\n' >/etc/systemd/system/other.service
				systemctl enable --now other.service
				ln -sf other.service /etc/systemd/system/elohim-agent.service; systemctl daemon-reload`,
			wantOutput: []string{"elohim: removed /etc/systemd/system/elohim-agent.service, which was a link to other.service\n", removedText},
			check:      `systemctl is-active other.service; systemctl is-enabled other.service`,
		},
		"a service that someone stopped, disabled and deleted": {
			prepare: `systemctl stop elohim-agent.service; systemctl disable elohim-agent.service; rm /etc/systemd/system/elohim-agent.service`,
			wantOutput: []string{
				"elohim: not running: elohim-agent.service\n", "elohim: not there: /etc/systemd/system/elohim-agent.service\n",
				"elohim: removed /usr/local/bin/elohim-agent\n", "elohim: removed /var/lib/elohim-agent\n", removedText,
			},
			check: checkNoServiceScript,
		},
		"a unit that someone deleted while its service runs": {
			prepare:    `rm /etc/systemd/system/elohim-agent.service`,
			wantOutput: deletedUnitOutput,
			check:      checkNoServiceScript,
		},
		"a unit that someone deleted while its service runs, and systemd knows": {
			prepare:    `rm /etc/systemd/system/elohim-agent.service; systemctl daemon-reload`,
			wantOutput: deletedUnitOutput,
			check:      checkNoServiceScript,
		},
		"a path that can't be looked up": {
			prepare:      `mv /usr/local/bin /usr/local/away; ln -s bin /usr/local/bin`,
			environment:  []string{"PATH=/usr/bin:/usr/sbin"},
			wantExitCode: 1,
			wantOutput:   []string{leftoversText + "\n  perhaps /usr/local/bin/elohim-agent, which could not be looked up\n", "Too many levels of symbolic links"},
			repair:       `rm /usr/local/bin; mv /usr/local/away /usr/local/bin`,
		},
		"a service that can't be looked up": {
			environment:  []string{"brokenCommand=show", "PATH=/opt/broken:/usr/bin:/usr/sbin"},
			wantExitCode: 1,
			wantOutput:   []string{leftoversText + "\n  perhaps elohim-agent.service, which could not be looked up\n", "systemctl show failed: this is broken"},
		},
		"a service that doesn't stop": {
			environment:  []string{"brokenCommand=stop", "PATH=/opt/broken:/usr/bin:/usr/sbin"},
			wantExitCode: 1,
			wantOutput:   []string{leftoversText + "\n  elohim-agent.service, which still runs\n", "systemctl stop failed: this is broken"},
		},
		"a service that can't be disabled": {
			environment:  []string{"brokenCommand=disable", "PATH=/opt/broken:/usr/bin:/usr/sbin"},
			wantExitCode: 1,
			wantOutput:   []string{leftoversText + "\n  perhaps links to /etc/systemd/system/elohim-agent.service: systemctl disable failed: this is broken\n"},
		},
		"a systemd that doesn't reload": {
			environment:  []string{"brokenCommand=daemon-reload", "PATH=/opt/broken:/usr/bin:/usr/sbin"},
			wantExitCode: 1,
			wantOutput:   []string{leftoversText + "\n  what systemd remembers of elohim-agent.service: systemctl daemon-reload failed: this is broken\n"},
		},
		"a failed service that systemd goes on listing": {
			prepare: `mkdir /run/systemd/system/elohim-agent.service.d
				printf '[Service]\nRestart=no\n' >/run/systemd/system/elohim-agent.service.d/once.conf; systemctl daemon-reload
				systemctl kill --signal KILL elohim-agent.service; timeout 20 sh -c 'until systemctl is-failed elohim-agent.service; do sleep 0.1; done'
				rm -r /run/systemd/system/elohim-agent.service.d`,
			environment:  []string{"brokenCommand=reset-failed", "PATH=/opt/broken:/usr/bin:/usr/sbin"},
			wantExitCode: 1,
			wantOutput:   []string{leftoversText + "\n  what systemd remembers of elohim-agent.service: systemctl reset-failed failed: this is broken\n"},
		},
	}
	// The mount table has these characters as numbers.
	for name, character := range map[string]string{"a space": " ", "a tab": "\t", "a newline": "\n", "a backslash": `\`} {
		folder := fmt.Sprintf("/srv/my%slib", character)
		cases[fmt.Sprintf("%s in the path of the state folder", name)] = removalCase{
			prepare: fmt.Sprintf(`mv /var/lib '%[1]s'; ln -s '%[1]s' /var/lib
				mkdir /srv/data /var/lib/elohim-agent/same; touch /srv/data/file; mount --bind /srv/data /var/lib/elohim-agent/same`, folder),
			wantExitCode: 1,
			wantOutput: []string{
				leftoversText + "\n  /var/lib/elohim-agent\n", fmt.Sprintf("/var/lib/elohim-agent is really %s/elohim-agent, and ", folder),
				"Look if something is mounted in there, and delete /var/lib/elohim-agent yourself.\n",
			},
			check:  `kept=/var/lib/elohim-agent; test -f /srv/data/file; [ ! -e /var/lib/elohim-agent/token ]`,
			repair: fmt.Sprintf(`umount /var/lib/elohim-agent/same; rm /var/lib; mv '%s' /var/lib`, folder),
		}
	}
	for name, testCase := range cases {
		test.Run(name, func(test *testing.T) {
			machine.MustRun(test, "sh", "-ec", reinstallScript)
			machine.MustRun(test, "sh", "-ec", testCase.prepare)

			output := checkRemovalWith(test, machine, testCase.environment, testCase.wantExitCode, testCase.wantOutput...)
			check := containertest.Command{Arguments: []string{"sh", "-ec", testCase.check + checkRemovedScript}, Input: output}
			if result := machine.Run(test, check); result.ExitCode != 0 {
				test.Errorf("the check %s\nended with exit code %d:\n%s\nafter the removal wrote\n%s", testCase.check, result.ExitCode, result.Output, output)
			}

			machine.MustRun(test, "sh", "-ec", testCase.repair)
			checkRemoval(test, machine, 0)
			machine.MustRun(test, "sh", "-ec", checkRemovedScript)
			checkServiceGone(test, machine)
		})
	}
}
