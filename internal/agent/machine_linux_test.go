package agent

import (
	"errors"
	"io/fs"
	"log/slog"
	"strings"
	"testing"
	"testing/fstest"
)

// Tests for spec m1/agent-enrollment; AC numbers refer to it. The
// collector reads fixtures only, never the machine the tests run on.

const debianOSRelease = `PRETTY_NAME="Debian GNU/Linux 13 (trixie)"
NAME="Debian GNU/Linux"
VERSION_ID="13"
VERSION="13 (trixie)"
VERSION_CODENAME=trixie
# a comment
ID=debian
HOME_URL="https://www.debian.org/"
`

const intelCPUInformation = `processor	: 0
vendor_id	: GenuineIntel
cpu family	: 6
model		: 167
model name	: 11th Gen Intel(R) Core(TM) i5-11500 @ 2.70GHz
stepping	: 1

processor	: 1
model name	: another processor entirely
`

// arm64CPUInformation is what a Raspberry Pi 5's kernel shows: no model
// name.
const arm64CPUInformation = `processor	: 0
BogoMIPS	: 108.00
Features	: fp asimd evtstrm
CPU implementer	: 0x41
CPU part	: 0xd0b
`

func fixtureFile(content string) *fstest.MapFile {
	return &fstest.MapFile{Data: []byte(content)}
}

// AC-15: on Linux the agent reads the OS ID and version from
// /etc/os-release (or /usr/lib/os-release when that is missing), the
// hardware model from the device tree and otherwise from DMI's vendor and
// product, and the first model name in /proc/cpuinfo. What a machine
// doesn't provide is left empty.
func TestCollectMachineDetailsReadsTheMachinesFiles(test *testing.T) {
	cases := map[string]struct {
		files fstest.MapFS
		want  MachineDetails
	}{
		"an x86 machine": {
			fstest.MapFS{
				"etc/os-release":                fixtureFile(debianOSRelease),
				"usr/lib/os-release":            fixtureFile("ID=fallback\nVERSION_ID=0\n"),
				"sys/class/dmi/id/sys_vendor":   fixtureFile("Dell Inc.\n"),
				"sys/class/dmi/id/product_name": fixtureFile("OptiPlex 7090\n"),
				"proc/cpuinfo":                  fixtureFile(intelCPUInformation),
			},
			MachineDetails{
				OSVersion: "13", OSID: "debian", Hostname: "nas", HardwareModel: "Dell Inc. OptiPlex 7090",
				CPUModel: "11th Gen Intel(R) Core(TM) i5-11500 @ 2.70GHz", CPUCoreCount: 12,
			},
		},
		"a Raspberry Pi: the device tree wins over DMI, and there is no model name": {
			fstest.MapFS{
				"etc/os-release":                     fixtureFile(debianOSRelease),
				"sys/firmware/devicetree/base/model": fixtureFile("Raspberry Pi 5 Model B Rev 1.0\x00"),
				"sys/class/dmi/id/sys_vendor":        fixtureFile("Ignored\n"),
				"sys/class/dmi/id/product_name":      fixtureFile("Ignored\n"),
				"proc/cpuinfo":                       fixtureFile(arm64CPUInformation),
			},
			MachineDetails{OSVersion: "13", OSID: "debian", Hostname: "nas", HardwareModel: "Raspberry Pi 5 Model B Rev 1.0", CPUCoreCount: 12},
		},
		"only the fallback os-release, a rolling release without a version, and a product alone": {
			fstest.MapFS{
				"usr/lib/os-release":            fixtureFile("NAME='Arch Linux'\nID='arch'\n"),
				"sys/class/dmi/id/product_name": fixtureFile("Standard PC (Q35 + ICH9, 2009)\n"),
			},
			MachineDetails{OSID: "arch", Hostname: "nas", HardwareModel: "Standard PC (Q35 + ICH9, 2009)", CPUCoreCount: 12},
		},
		"a machine that provides nothing": {
			fstest.MapFS{},
			MachineDetails{Hostname: "nas", CPUCoreCount: 12},
		},
		"an empty device-tree model falls back to DMI": {
			fstest.MapFS{
				"sys/firmware/devicetree/base/model": fixtureFile("\x00"),
				"sys/class/dmi/id/sys_vendor":        fixtureFile("QEMU\n"),
			},
			MachineDetails{Hostname: "nas", HardwareModel: "QEMU", CPUCoreCount: 12},
		},
	}
	for name, machineCase := range cases {
		got := collectMachineDetails(machineCase.files, fixedHostname("nas"), 12, discardLogger())
		if got != machineCase.want {
			test.Errorf("%s:\n got %+v\nwant %+v", name, got, machineCase.want)
		}
	}
}

// AC-15: a hostname that can't be read leaves the field empty, and the log
// says what follows from it.
func TestCollectMachineDetailsWithoutAHostname(test *testing.T) {
	logs := &synchronizedBuffer{}
	failingHostname := func() (string, error) { return "", errors.New("no hostname") }
	details := collectMachineDetails(fstest.MapFS{}, failingHostname, 2, slog.New(slog.NewJSONHandler(logs, nil)))
	if details != (MachineDetails{CPUCoreCount: 2}) {
		test.Errorf("details are %+v, want only the core count", details)
	}
	if !strings.Contains(logs.String(), "reading the machine's hostname failed") {
		test.Errorf("the failure isn't logged: %s", logs.String())
	}
}

// AC-15: os-release values lose their quotes and escapes; lines that
// aren't assignments are skipped.
func TestParseOSRelease(test *testing.T) {
	fields := parseOSRelease("ID=ubuntu\nVERSION_ID=\"24.04\"\nNAME='single'\nESCAPED=\"a \\\"b\\\" \\$c \\\\\"\n" +
		"# ID=comment\n\nnot an assignment\n  INDENTED=yes  \nEMPTY=\nLONE=\"\nVERSION_ID=\"24.10\"")
	want := map[string]string{
		"ID": "ubuntu", "VERSION_ID": "24.10", "NAME": "single", "ESCAPED": `a "b" $c \`, "INDENTED": "yes", "EMPTY": "", "LONE": `"`,
	}
	if len(fields) != len(want) {
		test.Errorf("fields are %q, want %q", fields, want)
	}
	for name, value := range want {
		if fields[name] != value {
			test.Errorf("%s is %q, want %q", name, fields[name], value)
		}
	}
}

// AC-15: the processor's model is found without reading past it, and a
// file with an over-long line yields none instead of failing.
func TestCPUModel(test *testing.T) {
	overLongContent := strings.Repeat("x", 1<<20) + "\nmodel name\t: after the long line\n"
	cases := map[string]struct {
		content string
		want    string
	}{
		"the first of several":           {intelCPUInformation, "11th Gen Intel(R) Core(TM) i5-11500 @ 2.70GHz"},
		"none":                           {arm64CPUInformation, ""},
		"a name that only resembles it":  {"model name extra\t: no\nmodel\t: 167\n", ""},
		"a line too long for the reader": {overLongContent, ""},
	}
	for name, modelCase := range cases {
		if got := cpuModel(fstest.MapFS{"proc/cpuinfo": fixtureFile(modelCase.content)}, discardLogger()); got != modelCase.want {
			test.Errorf("%s: got %q, want %q", name, got, modelCase.want)
		}
	}
	if got := cpuModel(fstest.MapFS{}, discardLogger()); got != "" {
		test.Errorf("with no file: got %q, want none", got)
	}
}

// AC-15 (quality: errors aren't swallowed): a file about the machine that
// exists and can't be read leaves its detail empty and is logged once, by
// its path. A file that simply isn't there is not logged: most machines
// lack some.
func TestUnreadableMachineFilesAreLoggedAndMissingOnesAreNot(test *testing.T) {
	// Opening a folder succeeds and reading it fails.
	unreadableFile := &fstest.MapFile{Mode: fs.ModeDir}
	logs := &synchronizedBuffer{}
	details := collectMachineDetails(fstest.MapFS{
		"etc/os-release":                unreadableFile,
		"usr/lib/os-release":            fixtureFile("ID=fallback\n"),
		"sys/class/dmi/id/product_name": unreadableFile,
		"proc/cpuinfo":                  fixtureFile(strings.Repeat("x", 1<<20)),
	}, fixedHostname("nas"), 2, slog.New(slog.NewJSONHandler(logs, nil)))
	if details != (MachineDetails{OSID: "fallback", Hostname: "nas", CPUCoreCount: 2}) {
		test.Errorf("details are %+v, want only what could be read", details)
	}
	const message = "reading a file about the machine failed: its detail is left empty"
	for _, path := range []string{"etc/os-release", "sys/class/dmi/id/product_name", "proc/cpuinfo"} {
		if loggedCount := strings.Count(logs.String(), `"path":"`+path+`"`); loggedCount != 1 {
			test.Errorf("%s was logged %d times, want once: %s", path, loggedCount, logs.String())
		}
	}
	if warningCount := strings.Count(logs.String(), message); warningCount != 3 {
		test.Errorf("%d warnings, want 3, none for the files that don't exist: %s", warningCount, logs.String())
	}

	quietLogs := &synchronizedBuffer{}
	collectMachineDetails(fstest.MapFS{}, fixedHostname("nas"), 2, slog.New(slog.NewJSONHandler(quietLogs, nil)))
	if quietLogs.String() != "" {
		test.Errorf("missing files were logged: %s", quietLogs.String())
	}
}
