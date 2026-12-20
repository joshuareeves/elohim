package machines

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

// Tests for spec m1/host-screens; AC numbers refer to it.

// chipColorOf returns the machine's chip color.
func (registry testRegistry) chipColorOf(test *testing.T, machineID string) ChipColor {
	test.Helper()
	machine, getError := registry.Get(context.Background(), machineID, "")
	if getError != nil {
		test.Fatal(getError)
	}
	return machine.ChipColor
}

// AC-2: the least-used color, and the first in default order on a tie.
func TestLeastUsedChipColor(test *testing.T) {
	const allColors = "aqua violet pink teal orchid mint magenta periwinkle"
	for colorsInUse, want := range map[string]ChipColor{
		"":                             "aqua",
		"aqua":                         "violet",
		"violet":                       "aqua",
		"aqua violet teal":             "pink",
		"aqua violet pink teal orchid": "mint",
		allColors:                      "aqua",
		allColors + " aqua":            "violet",
		allColors + " " + allColors:    "aqua",
		"periwinkle magenta mint orchid teal pink violet aqua aqua violet pink teal orchid mint magenta": "periwinkle",
	} {
		var inUse []ChipColor
		for chipColor := range strings.FieldsSeq(colorsInUse) {
			inUse = append(inUse, ChipColor(chipColor))
		}
		if got := LeastUsedChipColor(inUse); got != want {
			test.Errorf("with %q in use: %s, want %s", colorsInUse, got, want)
		}
	}
}

// AC-2: a registration gets the least-used color unless it names one, which
// then counts for the next.
func TestRegisterAssignsTheLeastUsedChipColor(test *testing.T) {
	registry := newTestRegistry(test)
	first := registry.mustRegister(test, "host.example", 7001, "first")
	violet := ChipColor("violet")
	chosen, registerError := registry.Register(context.Background(),
		Registration{Address: "host.example", Port: 7002, DisplayName: "chosen", Platform: PlatformDocker, ChipColor: &violet}, testSourceIP)
	if registerError != nil {
		test.Fatal(registerError)
	}
	third := registry.mustRegister(test, "host.example", 7003, "third")
	for _, want := range []struct {
		issued    IssuedToken
		chipColor ChipColor
	}{{first, "aqua"}, {chosen, "violet"}, {third, "pink"}} {
		if got := registry.chipColorOf(test, want.issued.MachineID); got != want.chipColor {
			test.Errorf("machine %s has the color %s, want %s", want.issued.MachineID, got, want.chipColor)
		}
	}

	for _, unknownColor := range []ChipColor{"", "Aqua", "red"} {
		_, unknownError := registry.Register(context.Background(),
			Registration{Address: "host.example", Port: 7004, DisplayName: "x", Platform: PlatformDocker, ChipColor: &unknownColor}, testSourceIP)
		invalid, isInvalid := errors.AsType[*InvalidInputError](unknownError)
		if !isInvalid || len(invalid.Fields) != 1 || invalid.Fields[0].Field != FieldChipColor {
			test.Errorf("Register with the color %q returned %v, want an *InvalidInputError naming it", unknownColor, unknownError)
		}
	}
}

// AC-2 (settled: assigned in the transaction that stores the host): machines
// registered at once get different colors.
func TestRegistrationsAtOnceGetDifferentChipColors(test *testing.T) {
	registry := newTestRegistry(test)
	// The fake dialer isn't for concurrent use.
	registry.Registry = NewRegistry(registry.mainDatabase, registry.auditLog, registry.clock.now, quietDialer{registry.dialer}, registry.metricsStore, registry.logger)
	var registrations sync.WaitGroup
	for portOffset := range len(chipColors) {
		registrations.Go(func() {
			_, registerError := registry.Register(context.Background(),
				Registration{Address: "host.example", Port: 7000 + portOffset, DisplayName: "host", Platform: PlatformDocker}, testSourceIP)
			if registerError != nil {
				test.Error(registerError)
			}
		})
	}
	registrations.Wait()
	distinct := map[ChipColor]struct{}{}
	for _, machine := range registry.mustList(test) {
		distinct[machine.ChipColor] = struct{}{}
	}
	if len(distinct) != len(chipColors) {
		test.Errorf("8 machines registered at once have the colors %v, want all 8", distinct)
	}
}

// quietDialer is a fakeDialer that doesn't record what it was woken for.
type quietDialer struct{ *fakeDialer }

func (quietDialer) Wake(string) {}

// AC-2: the icon is guessed from the agent's report, tried as Pi, Windows, NAS
// and Linux server, and from the platform before there is one.
func TestGuessIcon(test *testing.T) {
	for name, testCase := range map[string]struct {
		report   *AgentReport
		platform Platform
		want     Icon
	}{
		"no report, docker":              {nil, PlatformDocker, IconLinuxServer},
		"no report, linux":               {nil, PlatformLinux, IconLinuxServer},
		"no report, windows":             {nil, PlatformWindows, IconWindows},
		"no report, no platform":         {nil, "", IconLinuxServer},
		"Raspberry Pi":                   {&AgentReport{OS: "linux", OSID: "debian", HardwareModel: "Raspberry Pi 5 Model B Rev 1.0"}, PlatformDocker, IconRaspberryPi},
		"Raspberry Pi with Windows":      {&AgentReport{OS: "windows", HardwareModel: "Raspberry Pi 4"}, PlatformWindows, IconRaspberryPi},
		"Raspberry Pi as a NAS":          {&AgentReport{OS: "linux", OSID: "unraid", HardwareModel: "Raspberry Pi 5"}, PlatformDocker, IconRaspberryPi},
		"a model that only mentions one": {&AgentReport{OS: "linux", HardwareModel: "Case for Raspberry Pi"}, PlatformLinux, IconLinuxServer},
		"Windows":                        {&AgentReport{OS: "windows", HardwareModel: "OptiPlex 7080"}, PlatformWindows, IconWindows},
		"the report over the platform":   {&AgentReport{OS: "linux", OSID: "debian"}, PlatformWindows, IconLinuxServer},
		"TrueNAS":                        {&AgentReport{OS: "linux", OSID: "TrueNAS"}, PlatformDocker, IconNAS},
		"Unraid":                         {&AgentReport{OS: "linux", OSID: "unraid"}, PlatformDocker, IconNAS},
		"Debian":                         {&AgentReport{OS: "linux", OSID: "debian"}, PlatformLinux, IconLinuxServer},
		"an OS without an ID":            {&AgentReport{OS: "freebsd"}, PlatformLinux, IconLinuxServer},
	} {
		if got := guessIcon(testCase.report, testCase.platform); got != testCase.want {
			test.Errorf("%s: %s, want %s", name, got, testCase.want)
		}
	}
}
