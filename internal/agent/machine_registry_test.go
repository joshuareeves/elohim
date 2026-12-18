package agent

import (
	"errors"
	"log/slog"
	"strings"
	"testing"
)

// Tests for spec m1/agent-enrollment; AC numbers refer to it. The Windows
// collector's composition runs here on fixtures; only its registry reader
// is Windows code.

// registryValue names a string value in a registry fixture.
type registryValue struct {
	keyPath string
	name    string
}

// registryFixture is a registry as the composition reads it.
type registryFixture map[registryValue]string

func (fixture registryFixture) read(keyPath, name string) string {
	return fixture[registryValue{keyPath: keyPath, name: name}]
}

// AC-15 (settled: the Windows collector is tested on Linux): on Windows the
// agent reports the kernel's version as major.minor.build, the firmware's
// manufacturer and product from the BIOS key joined as the hardware model,
// and the first processor's name. A value the registry lacks is left empty,
// and there is no OS ID.
func TestWindowsMachineDetailsReadsTheRegistry(test *testing.T) {
	const firmwareKey = `HARDWARE\DESCRIPTION\System\BIOS`
	const processorKey = `HARDWARE\DESCRIPTION\System\CentralProcessor\0`
	cases := map[string]struct {
		registry registryFixture
		want     MachineDetails
	}{
		"a PC": {
			registryFixture{
				{firmwareKey, "SystemManufacturer"}:   "Dell Inc.",
				{firmwareKey, "SystemProductName"}:    "OptiPlex 7090",
				{processorKey, "ProcessorNameString"}: "11th Gen Intel(R) Core(TM) i5-11500 @ 2.70GHz",
				// Not what is asked for.
				{firmwareKey, "BaseBoardProduct"}:                                         "ignored",
				{`HARDWARE\DESCRIPTION\System\CentralProcessor\1`, "ProcessorNameString"}: "ignored",
			},
			MachineDetails{
				OSVersion: "10.0.26100", Hostname: "desktop", HardwareModel: "Dell Inc. OptiPlex 7090",
				CPUModel: "11th Gen Intel(R) Core(TM) i5-11500 @ 2.70GHz", CPUCoreCount: 12,
			},
		},
		"only a product, padded": {
			registryFixture{{firmwareKey, "SystemProductName"}: " Virtual Machine "},
			MachineDetails{OSVersion: "10.0.26100", Hostname: "desktop", HardwareModel: "Virtual Machine", CPUCoreCount: 12},
		},
		"only a manufacturer": {
			registryFixture{{firmwareKey, "SystemManufacturer"}: "QEMU"},
			MachineDetails{OSVersion: "10.0.26100", Hostname: "desktop", HardwareModel: "QEMU", CPUCoreCount: 12},
		},
		"an empty registry": {
			registryFixture{},
			MachineDetails{OSVersion: "10.0.26100", Hostname: "desktop", CPUCoreCount: 12},
		},
	}
	for name, registryCase := range cases {
		got := windowsMachineDetails(registryCase.registry.read, 10, 0, 26100, fixedHostname("desktop"), 12, discardLogger())
		if got != registryCase.want {
			test.Errorf("%s:\n got %+v\nwant %+v", name, got, registryCase.want)
		}
	}
}

// AC-15: a hostname that can't be read leaves the field empty, and the log
// says what follows from it.
func TestWindowsMachineDetailsWithoutAHostname(test *testing.T) {
	logs := &synchronizedBuffer{}
	failingHostname := func() (string, error) { return "", errors.New("no hostname") }
	details := windowsMachineDetails(registryFixture{}.read, 6, 3, 9600, failingHostname, 2, slog.New(slog.NewJSONHandler(logs, nil)))
	if details != (MachineDetails{OSVersion: "6.3.9600", CPUCoreCount: 2}) {
		test.Errorf("details are %+v, want the version and the core count", details)
	}
	if !strings.Contains(logs.String(), "reading the machine's hostname failed") {
		test.Errorf("the failure isn't logged: %s", logs.String())
	}
}
