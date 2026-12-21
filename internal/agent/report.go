package agent

import (
	"context"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf8"

	"elohim/internal/shared/agenthandshake"
	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/version"
)

// MachineDetails is what the agent found out about the machine it runs on.
// CollectMachineDetails reads it once, at start; NewServer makes the
// agent's connection report from it. A field the machine doesn't provide is
// empty, or 0 for CPUCoreCount. The strings are as they were read: NewServer
// cleans them.
type MachineDetails struct {
	// OSVersion is the operating system's version, e.g. "13" or
	// "10.0.26100".
	OSVersion string
	// OSID is the distribution's identifier, e.g. "debian"; empty on
	// Windows.
	OSID string
	// Hostname is the machine's own name for itself.
	Hostname string
	// HardwareModel is one line naming the hardware, e.g. "Raspberry Pi 5
	// Model B Rev 1.0" or "Dell Inc. OptiPlex 7090".
	HardwareModel string
	// CPUModel is the processor's model name.
	CPUModel string
	// CPUCoreCount is the number of logical processor cores.
	CPUCoreCount int
}

// newReport returns the connection report the agent sends for details: the
// build's version, the OS and architecture it was built for, and details
// with every string cleaned by sanitizeText to what the hub accepts. A core
// count outside the protocol's range is sent as 0, unknown.
func newReport(details MachineDetails) *agentprotocol.ConnectionReport {
	var coreCount uint32
	if details.CPUCoreCount >= agentprotocol.MinimumReportCPUCoreCount && details.CPUCoreCount <= agentprotocol.MaximumReportCPUCoreCount {
		coreCount = uint32(details.CPUCoreCount)
	}
	return &agentprotocol.ConnectionReport{
		AgentVersion:  sanitizeText(version.String(), agentprotocol.MaximumReportStringBytes),
		Os:            runtime.GOOS,
		OsVersion:     sanitizeText(details.OSVersion, agentprotocol.MaximumReportStringBytes),
		OsId:          sanitizeText(details.OSID, agentprotocol.MaximumReportStringBytes),
		Architecture:  runtime.GOARCH,
		Hostname:      sanitizeText(details.Hostname, agentprotocol.MaximumReportHostnameBytes),
		HardwareModel: sanitizeText(details.HardwareModel, agentprotocol.MaximumReportStringBytes),
		CpuModel:      sanitizeText(details.CPUModel, agentprotocol.MaximumReportStringBytes),
		CpuCoreCount:  coreCount,
	}
}

// sanitizeText returns text as the hub accepts it in a connection report:
// without the characters agentprotocol.IsForbiddenTextCharacter refuses or
// any byte that isn't valid UTF-8, without whitespace at either end, and cut
// to at most maximumBytes between two characters. It returns "" if nothing
// is left. What the machine says about itself (a DMI string, a hostname)
// is whatever a vendor or an administrator typed, so the hub would
// otherwise drop the whole report for one stray byte.
func sanitizeText(text string, maximumBytes int) string {
	var keptText strings.Builder
	// An invalid byte ranges as U+FFFD, which is forbidden.
	for _, character := range text {
		if !agentprotocol.IsForbiddenTextCharacter(character) {
			keptText.WriteRune(character)
		}
	}
	cleanedText := strings.TrimSpace(keptText.String())
	if len(cleanedText) <= maximumBytes {
		return cleanedText
	}
	cutAt := maximumBytes
	for cutAt > 0 && !utf8.RuneStart(cleanedText[cutAt]) {
		cutAt--
	}
	// The cut may have exposed a space.
	return strings.TrimSpace(cleanedText[:cutAt])
}

// joinWords returns the non-empty ones of words, each trimmed of
// whitespace and NUL bytes, joined by single spaces: a vendor and a
// product become one hardware model, and either alone is kept.
func joinWords(words ...string) string {
	presentWords := make([]string, 0, len(words))
	for _, word := range words {
		// A device-tree string ends in a NUL, a DMI one in a line feed.
		trimmedWord := strings.TrimFunc(word, func(character rune) bool { return character == 0 || unicode.IsSpace(character) })
		if trimmedWord != "" {
			presentWords = append(presentWords, trimmedWord)
		}
	}
	return strings.Join(presentWords, " ")
}

// GetProtocolVersion answers the version handshake, in every state of the
// agent: the major version of the protocol this build speaks, and the
// build's version as the connection report has it.
func (server *Server) GetProtocolVersion(
	context.Context, *agenthandshake.GetProtocolVersionRequest,
) (*agenthandshake.GetProtocolVersionResponse, error) {
	return &agenthandshake.GetProtocolVersionResponse{
		ProtocolMajor: version.AgentProtocolMajor, AgentVersion: server.report.GetAgentVersion(),
	}, nil
}

// GetConnectionReport returns the agent's report of itself and its
// machine, composed once at start.
func (server *Server) GetConnectionReport(
	context.Context, *agentprotocol.GetConnectionReportRequest,
) (*agentprotocol.GetConnectionReportResponse, error) {
	return &agentprotocol.GetConnectionReportResponse{ConnectionReport: server.report}, nil
}

// Heartbeat answers the hub's liveness check. The answer itself is the
// proof; it carries the agent's time, so the hub can measure how far this
// machine's clock is off, the state of the agent's last update, and the
// status of every module, so a module's failure shows within a heartbeat.
func (server *Server) Heartbeat(context.Context, *agentprotocol.HeartbeatRequest) (*agentprotocol.HeartbeatResponse, error) {
	return &agentprotocol.HeartbeatResponse{
		AgentTimeUnixMilliseconds: server.now().UnixMilli(), UpdateStatus: server.updater.currentStatus(),
		ModuleStatuses: moduleStatuses(server.moduleHost.States()),
	}, nil
}
