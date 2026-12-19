package agent

import (
	"errors"
	"log/slog"
	"os"
	"runtime"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// CollectMachineDetails reads what the agent reports about its machine from
// the running system: the Windows version from the kernel, the hardware's
// manufacturer and model and the processor's name from the registry. Call
// it once at start and pass the result to NewServer. It never fails: what
// can't be read is left empty, and logged unless it simply isn't there. The
// host root is for an agent in a container, which Windows has none of.
func CollectMachineDetails(_ string, logger *slog.Logger) MachineDetails {
	majorVersion, minorVersion, buildNumber := windows.RtlGetNtVersionNumbers()
	return windowsMachineDetails(registryTextReader(logger), majorVersion, minorVersion, buildNumber, os.Hostname, runtime.NumCPU(), logger)
}

// registryTextReader returns the reader of string values under
// HKEY_LOCAL_MACHINE that windowsMachineDetails is given: "" for a key or a
// value that can't be read. A failure other than the key or value not
// existing is logged, with the key and the value's name.
func registryTextReader(logger *slog.Logger) func(keyPath, name string) string {
	return func(keyPath, name string) string {
		key, openError := registry.OpenKey(registry.LOCAL_MACHINE, keyPath, registry.QUERY_VALUE)
		if openError != nil {
			if !errors.Is(openError, registry.ErrNotExist) {
				logger.Warn("reading a registry key about the machine failed", "key", keyPath, "error", openError)
			}
			return ""
		}
		// Nothing was written, so a failed close loses nothing.
		defer func() { _ = key.Close() }()
		text, _, readError := key.GetStringValue(name)
		if readError != nil {
			if !errors.Is(readError, registry.ErrNotExist) {
				logger.Warn("reading a registry value about the machine failed", "key", keyPath, "name", name, "error", readError)
			}
			return ""
		}
		return text
	}
}
