package agent

import (
	"fmt"
	"log/slog"
)

// The registry keys, under HKEY_LOCAL_MACHINE, that Windows fills at boot
// with what the firmware and the processor say about themselves, and the
// values read from them: the same strings Win32_ComputerSystem and
// Win32_Processor report, without WMI.
const (
	firmwareKeyPath       = `HARDWARE\DESCRIPTION\System\BIOS`
	manufacturerValueName = "SystemManufacturer"
	productValueName      = "SystemProductName"
	processorKeyPath      = `HARDWARE\DESCRIPTION\System\CentralProcessor\0`
	processorValueName    = "ProcessorNameString"
)

// windowsMachineDetails composes what a Windows agent reports about its
// machine. It is built for every platform, so its tests run wherever the
// tests do; only the registry reader it is given is Windows code.
//
// readRegistryText returns the string value called name of the key at
// keyPath under HKEY_LOCAL_MACHINE, or "" if there is none. The version is
// the kernel's own, reported as "major.minor.build". Windows has no
// distribution ID. What can't be read is left empty.
func windowsMachineDetails(
	readRegistryText func(keyPath, name string) string, majorVersion, minorVersion, buildNumber uint32,
	lookupHostname func() (string, error), cpuCoreCount int, logger *slog.Logger,
) MachineDetails {
	details := MachineDetails{
		OSVersion: fmt.Sprintf("%d.%d.%d", majorVersion, minorVersion, buildNumber),
		HardwareModel: joinWords(
			readRegistryText(firmwareKeyPath, manufacturerValueName), readRegistryText(firmwareKeyPath, productValueName)),
		CPUModel:     readRegistryText(processorKeyPath, processorValueName),
		CPUCoreCount: cpuCoreCount,
	}
	hostname, hostnameError := lookupHostname()
	if hostnameError != nil {
		// The hub requires a hostname, so it will drop this agent's report.
		logger.Warn("reading the machine's hostname failed: the hub won't accept the agent's report without one", "error", hostnameError)
	}
	details.Hostname = hostname
	return details
}
