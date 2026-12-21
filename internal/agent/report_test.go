package agent

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	"elohim/internal/shared/agenthandshake"
	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/version"
)

// Tests for spec m1/agent-enrollment; AC numbers refer to it.

// AC-15 (settled: the agent sanitises before sending): text is trimmed,
// loses its forbidden characters and invalid bytes, is cut on a character
// boundary, and is empty when nothing is left.
func TestSanitizeText(test *testing.T) {
	cases := map[string]struct {
		text         string
		maximumBytes int
		want         string
	}{
		"clean text is kept":                       {"Dell Inc. OptiPlex 7090", 256, "Dell Inc. OptiPlex 7090"},
		"whitespace at the ends is trimmed":        {"  nas \n", 256, "nas"},
		"control characters are dropped":           {"Rasp\x00berry\tPi\x1b[31m", 256, "RaspberryPi[31m"},
		"format characters are dropped":            {"evil\u202etxt\u200b", 256, "eviltxt"},
		"line and paragraph separators go":         {"one\u2028two\u2029", 256, "onetwo"},
		"the replacement character is dropped":     {"a\ufffdb", 256, "ab"},
		"invalid UTF-8 is dropped":                 {"caf\xc3 \xff!", 256, "caf !"},
		"a space a dropped character hid is cut":   {"\x00 name \x00", 256, "name"},
		"over-long text is cut":                    {strings.Repeat("a", 300), 256, strings.Repeat("a", 256)},
		"the cut never splits a character":         {strings.Repeat("a", 255) + "é", 256, strings.Repeat("a", 255)},
		"the cut keeps a character that just fits": {strings.Repeat("a", 254) + "é", 256, strings.Repeat("a", 254) + "é"},
		"a space the cut exposed is trimmed":       {"abc def", 4, "abc"},
		"only forbidden characters leave nothing":  {"\x00\x01\u200b \t", 256, ""},
		"empty stays empty":                        {"", 256, ""},
	}
	for name, textCase := range cases {
		got := sanitizeText(textCase.text, textCase.maximumBytes)
		if got != textCase.want {
			test.Errorf("%s: got %q, want %q", name, got, textCase.want)
		}
		if !utf8.ValidString(got) || len(got) > textCase.maximumBytes {
			test.Errorf("%s: %q isn't valid UTF-8 of at most %d bytes", name, got, textCase.maximumBytes)
		}
	}
}

// AC-15: the report holds the build's version, the OS and architecture the
// agent was built for and the machine's details, each cleaned and within
// the protocol's limits; a core count outside the range is sent as unknown.
func TestNewReportIsWithinTheProtocolsLimits(test *testing.T) {
	report := newReport(testMachineDetails())
	want := &agentprotocol.ConnectionReport{
		AgentVersion: version.String(), Os: runtime.GOOS, OsVersion: "13", OsId: "debian", Architecture: runtime.GOARCH,
		Hostname: "test-machine", HardwareModel: "Raspberry Pi 5 Model B Rev 1.0", CpuModel: "Cortex-A76", CpuCoreCount: 4,
	}
	if !proto.Equal(report, want) {
		test.Errorf("report is %v, want %v", report, want)
	}

	hostileReport := newReport(MachineDetails{
		OSVersion: strings.Repeat("9", 1000), OSID: "deb\x00ian\n", Hostname: strings.Repeat("h", 300) + "\x07",
		HardwareModel: "\u202eVendor\xff  ", CPUModel: " \t ", CPUCoreCount: 1 << 20,
	})
	wantHostile := &agentprotocol.ConnectionReport{
		AgentVersion: version.String(), Os: runtime.GOOS, OsVersion: strings.Repeat("9", agentprotocol.MaximumReportStringBytes), OsId: "debian",
		Architecture: runtime.GOARCH, Hostname: strings.Repeat("h", agentprotocol.MaximumReportHostnameBytes), HardwareModel: "Vendor",
	}
	if !proto.Equal(hostileReport, wantHostile) {
		test.Errorf("report of hostile details is %v, want %v", hostileReport, wantHostile)
	}
	for name, coreCount := range map[string]int{"zero": 0, "negative": -1, "over the range": agentprotocol.MaximumReportCPUCoreCount + 1} {
		if sentCoreCount := newReport(MachineDetails{CPUCoreCount: coreCount}).GetCpuCoreCount(); sentCoreCount != 0 {
			test.Errorf("a %s core count is sent as %d, want 0", name, sentCoreCount)
		}
	}
	if sentCoreCount := newReport(MachineDetails{CPUCoreCount: agentprotocol.MaximumReportCPUCoreCount}).GetCpuCoreCount(); sentCoreCount != agentprotocol.MaximumReportCPUCoreCount {
		test.Errorf("the largest core count is sent as %d", sentCoreCount)
	}
}

// AC-15, AC-17: an enrolled agent answers the hub's request for its report
// with the one composed at start, and answers heartbeats.
func TestEnrolledAgentServesItsReportAndHeartbeats(test *testing.T) {
	hub := newTestHub(test)
	running := startServer(test, enrolledState(test, hub.pin), neverLimited(), discardLogger(), handshakeTimeout)
	client := dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), nil))
	timeoutContext, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	for range 2 {
		response, reportError := client.GetConnectionReport(timeoutContext, &agentprotocol.GetConnectionReportRequest{})
		if reportError != nil {
			test.Fatal(reportError)
		}
		if want := newReport(testMachineDetails()); !proto.Equal(response.GetConnectionReport(), want) {
			test.Errorf("report is %v, want %v", response.GetConnectionReport(), want)
		}
	}
	if _, heartbeatError := client.Heartbeat(timeoutContext, &agentprotocol.HeartbeatRequest{}); heartbeatError != nil {
		test.Errorf("heartbeat: %v, want an answer", heartbeatError)
	}
}

// AC-1 of m1/agent-update: the agent answers the version handshake in every
// state, pending and enrolled, with the major of the protocol it speaks and
// the version in its connection report.
func TestAgentAnswersTheVersionHandshakeInEveryState(test *testing.T) {
	hub := newTestHub(test)
	for name, state := range map[string]State{"pending": pendingState(test, hub.pin), "enrolled": enrolledState(test, hub.pin)} {
		test.Run(name, func(test *testing.T) {
			running := startServer(test, state, neverLimited(), discardLogger(), handshakeTimeout)
			connection := connectToAgent(test, running.address, hubTLSConfig(test, hub.presented(), nil))
			timeoutContext, cancel := context.WithTimeout(context.Background(), testTimeout)
			defer cancel()
			response, callError := agenthandshake.NewVersionHandshakeClient(connection).
				GetProtocolVersion(timeoutContext, &agenthandshake.GetProtocolVersionRequest{})
			if callError != nil {
				test.Fatal(callError)
			}
			wantVersion := newReport(testMachineDetails()).GetAgentVersion()
			if response.GetProtocolMajor() != 1 || response.GetAgentVersion() != wantVersion || wantVersion == "" {
				test.Errorf("the agent speaks major %d and is version %q, want 1 and %q", response.GetProtocolMajor(), response.GetAgentVersion(), wantVersion)
			}
		})
	}
}

// AC-3 of m1/metrics-collection: every heartbeat's answer carries the time of
// the agent's injected clock, in Unix milliseconds.
func TestHeartbeatCarriesTheAgentsTime(test *testing.T) {
	clock := newTestClock()
	server, serverError := NewServer(enrolledState(test, validPin), test.TempDir(), testMachineDetails(), neverLimited(),
		NewMetricBuffer(clock.now, discardLogger()), idleUpdater(), noModules(test), func() {}, clock.now, discardLogger())
	if serverError != nil {
		test.Fatal(serverError)
	}
	for range 2 {
		clock.advance(1234 * time.Millisecond)
		response, heartbeatError := server.Heartbeat(context.Background(), &agentprotocol.HeartbeatRequest{})
		if heartbeatError != nil {
			test.Fatal(heartbeatError)
		}
		if got, want := response.GetAgentTimeUnixMilliseconds(), clock.now().UnixMilli(); got != want {
			test.Errorf("the heartbeat says the agent's time is %d, want %d", got, want)
		}
	}
}

// AC-15: a hardware model is the words the machine provides, without the
// NUL a device-tree string ends in or the line feed of a DMI one.
func TestJoinWords(test *testing.T) {
	cases := map[string]struct {
		words []string
		want  string
	}{
		"vendor and product":  {[]string{"Dell Inc.\n", "OptiPlex 7090\n"}, "Dell Inc. OptiPlex 7090"},
		"a device-tree model": {[]string{"Raspberry Pi 5 Model B Rev 1.0\x00"}, "Raspberry Pi 5 Model B Rev 1.0"},
		"only a product":      {[]string{" \n", "Virtual Machine"}, "Virtual Machine"},
		"nothing":             {[]string{"", "\x00\n"}, ""},
	}
	for name, wordsCase := range cases {
		if got := joinWords(wordsCase.words...); got != wordsCase.want {
			test.Errorf("%s: got %q, want %q", name, got, wordsCase.want)
		}
	}
}
