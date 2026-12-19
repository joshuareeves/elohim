package agent

import (
	"bufio"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"runtime"
	"strings"
)

// maximumDetailFileBytes is how much of a small file about the machine
// (os-release, a DMI or device-tree string) is read. Real ones are a few
// hundred bytes.
const maximumDetailFileBytes = 64 * 1024

// The files the machine's details are read from, as paths within the root
// file system.
const (
	osReleasePath         = "etc/os-release"
	osReleaseFallbackPath = "usr/lib/os-release"
	// The device tree itself: proc/device-tree is an absolute link to it, which
	// would lead out of a host root to the container's own /sys.
	deviceTreeModelPath = "sys/firmware/devicetree/base/model"
	// DMI's vendor and product, which the firmware provides.
	firmwareVendorPath  = "sys/class/dmi/id/sys_vendor"
	firmwareProductPath = "sys/class/dmi/id/product_name"
	cpuInformationPath  = "proc/cpuinfo"
)

// CollectMachineDetails reads what the agent reports about its machine: the
// OS from os-release, the hardware model from the device tree or DMI, the
// processor from /proc/cpuinfo, all under hostRoot (RunConfig.HostRoot). So an
// agent in a container reports its host and not its image. The hostname is the
// process' own, which a container on the host's network shares with the host.
// Call it once at start and pass the result to NewServer. It never fails: what
// can't be read is left empty, and logged unless the file simply isn't there.
func CollectMachineDetails(hostRoot string, logger *slog.Logger) MachineDetails {
	return collectMachineDetails(os.DirFS(hostRoot), os.Hostname, runtime.NumCPU(), logger)
}

// collectMachineDetails is CollectMachineDetails with its sources chosen by
// the caller: rootFileSystem is the machine's file system from its root.
func collectMachineDetails(
	rootFileSystem fs.FS, lookupHostname func() (string, error), cpuCoreCount int, logger *slog.Logger,
) MachineDetails {
	details := MachineDetails{CPUCoreCount: cpuCoreCount, CPUModel: cpuModel(rootFileSystem, logger)}
	hostname, hostnameError := lookupHostname()
	if hostnameError != nil {
		// The hub requires a hostname, so it will drop this agent's report.
		logger.Warn("reading the machine's hostname failed: the hub won't accept the agent's report without one", "error", hostnameError)
	}
	details.Hostname = hostname

	osRelease, osReleaseFound := readSmallFile(rootFileSystem, osReleasePath, logger)
	if !osReleaseFound {
		osRelease, _ = readSmallFile(rootFileSystem, osReleaseFallbackPath, logger)
	}
	fields := parseOSRelease(osRelease)
	details.OSID = fields["ID"]
	details.OSVersion = fields["VERSION_ID"]

	// A device-tree machine (a Raspberry Pi) names itself in one string;
	// a PC's firmware gives a vendor and a product.
	deviceTreeModel, _ := readSmallFile(rootFileSystem, deviceTreeModelPath, logger)
	details.HardwareModel = joinWords(deviceTreeModel)
	if details.HardwareModel == "" {
		vendor, _ := readSmallFile(rootFileSystem, firmwareVendorPath, logger)
		product, _ := readSmallFile(rootFileSystem, firmwareProductPath, logger)
		details.HardwareModel = joinWords(vendor, product)
	}
	return details
}

// logUnreadable logs that a file about the machine couldn't be read,
// unless it simply doesn't exist: most machines lack some of them. Only the
// path and the error are logged, never anything read.
func logUnreadable(logger *slog.Logger, path string, readError error) {
	if !errors.Is(readError, fs.ErrNotExist) {
		logger.Warn("reading a file about the machine failed: its detail is left empty", "path", path, "error", readError)
	}
}

// readSmallFile returns up to maximumDetailFileBytes of the file at path;
// found is false if it can't be opened or read, which is logged unless the
// file doesn't exist.
func readSmallFile(rootFileSystem fs.FS, path string, logger *slog.Logger) (text string, found bool) {
	file, openError := rootFileSystem.Open(path)
	if openError != nil {
		logUnreadable(logger, path, openError)
		return "", false
	}
	// Nothing was written, so a failed close loses nothing.
	defer func() { _ = file.Close() }()
	content, readError := io.ReadAll(io.LimitReader(file, maximumDetailFileBytes))
	if readError != nil {
		logUnreadable(logger, path, readError)
		return "", false
	}
	return string(content), true
}

// parseOSRelease returns the assignments of an os-release file by name,
// with each value's quotes and backslash escapes removed, as
// os-release(5) describes them. Lines that aren't assignments are skipped.
func parseOSRelease(content string) map[string]string {
	fields := map[string]string{}
	for line := range strings.SplitSeq(content, "\n") {
		name, value, isAssignment := strings.Cut(strings.TrimSpace(line), "=")
		if !isAssignment || strings.HasPrefix(name, "#") {
			continue
		}
		fields[name] = unquoteShellValue(value)
	}
	return fields
}

// unquoteShellValue returns an os-release value without its surrounding
// single or double quotes; within double quotes a backslash makes the next
// character literal.
func unquoteShellValue(value string) string {
	if len(value) < 2 {
		return value
	}
	quote := value[0]
	if (quote != '"' && quote != '\'') || value[len(value)-1] != quote {
		return value
	}
	quotedText := value[1 : len(value)-1]
	if quote == '\'' || !strings.Contains(quotedText, `\`) {
		return quotedText
	}
	var unescapedText strings.Builder
	isEscaped := false
	for _, character := range quotedText {
		if character == '\\' && !isEscaped {
			isEscaped = true
			continue
		}
		isEscaped = false
		unescapedText.WriteRune(character)
	}
	return unescapedText.String()
}

// cpuModel returns the first "model name" in /proc/cpuinfo, or "" where
// there is none, as on most arm64 kernels. It stops reading there: the file
// repeats per core and is megabytes on a large machine. A file that can't
// be read, or has a line too long to be one, yields "" and is logged.
func cpuModel(rootFileSystem fs.FS, logger *slog.Logger) string {
	file, openError := rootFileSystem.Open(cpuInformationPath)
	if openError != nil {
		logUnreadable(logger, cpuInformationPath, openError)
		return ""
	}
	// Nothing was written, so a failed close loses nothing.
	defer func() { _ = file.Close() }()
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		name, value, hasValue := strings.Cut(lines.Text(), ":")
		if hasValue && strings.TrimSpace(name) == "model name" {
			return strings.TrimSpace(value)
		}
	}
	if scanError := lines.Err(); scanError != nil {
		logUnreadable(logger, cpuInformationPath, scanError)
	}
	return ""
}
