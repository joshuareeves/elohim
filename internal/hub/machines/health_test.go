package machines

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"elohim/internal/shared/agentprotocol"
)

// Tests for spec m1/host-screens; AC numbers refer to it.

// severities is the severity of every condition, as the spec's table has it.
var severities = map[ConditionCode]Health{
	ConditionDown: HealthDown, ConditionCertificateRejected: HealthDown, ConditionTokenExpired: HealthDown, ConditionTokenRejected: HealthDown,
	ConditionIncompatible: HealthCritical, ConditionCertificateExpired: HealthCritical, ConditionNoMetrics: HealthCritical,
	ConditionClockSkewed: HealthWarning, ConditionMetricsDropped: HealthWarning, ConditionUpdateFailed: HealthWarning,
	ConditionWaitingForAgent: HealthInformational, ConditionEnrolled: HealthInformational, ConditionUpdating: HealthInformational,
	ConditionUpdateAvailable: HealthInformational,
	// Of m2/backup, AC-14.
	ConditionCertificateNewerThanRestore: HealthDown, ConditionCertificateOfOtherMachine: HealthDown,
}

// plainSentence is what a reason looks like: one sentence without a number, so
// without a time.
var plainSentence = regexp.MustCompile(`^[A-Z][A-Za-z', ]+\.$`)

// m2/backup AC-14: what the user reads about a refused certificate, word for word.
func TestTheReasonOfARejectedCertificate(test *testing.T) {
	for cause, want := range map[RejectionCause]string{
		RejectionUnexplained:      "The agent presented a certificate that the hub doesn't accept for this host.",
		RejectionNewerThanRestore: "The agent's certificate is newer than the one the restored hub knows.",
		RejectionOfOtherMachine:   "The agent of another host answers at this host's address.",
	} {
		rejected := facts{certificatePresented: true, connection: ConnectionCertificateRejected, rejectionCause: cause}
		if _, condition, _ := healthOf(rejected, "", time.Now()); condition == nil || condition.Reason != want {
			test.Errorf("the reason for %q is %+v, want %q", cause, condition, want)
		}
	}
}

// AC-1: every condition, the combinations the spec decides, and that the worst
// wins. The hub's release is 0.3.0 unless a case says otherwise.
func TestHealthOf(test *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ago := func(duration time.Duration) time.Time { return now.Add(-duration) }
	none := time.Time{}

	// The kinds of machine the cases start from.
	registered := facts{tokenExpiresAt: now.Add(time.Minute)}
	issued := facts{hasCertificate: true, tokenUsed: true, tokenExpiresAt: now.Add(time.Minute)}
	enrolled := facts{
		hasCertificate: true, certificatePresented: true, certificateExpiresAt: now.Add(time.Hour),
		tokenUsed: true, tokenExpiresAt: ago(time.Hour), hasBeenSeen: true, agentVersion: "v0.3.0",
	}
	connected := enrolled
	connected.connection, connected.metricTimes = ConnectionUp, MetricTimes{UpSince: ago(time.Hour), SampleStoredAt: ago(10 * time.Second)}
	with := func(start facts, changes ...func(*facts)) facts {
		for _, change := range changes {
			change(&start)
		}
		return start
	}

	connection := func(status ConnectionStatus) func(*facts) {
		return func(stored *facts) { stored.connection = status }
	}
	rejectedFor := func(cause RejectionCause) func(*facts) {
		return func(stored *facts) { stored.rejectionCause = cause }
	}
	liveToken := func(stored *facts) { stored.tokenUsed, stored.tokenExpiresAt = false, now.Add(time.Minute) }
	expiredToken := func(stored *facts) { stored.tokenUsed, stored.tokenExpiresAt = false, now }
	rejectedToken := func(stored *facts) { stored.tokenRejected, stored.tokenRejectedAt = true, ago(time.Minute) }
	neverSeen := func(stored *facts) { stored.hasBeenSeen, stored.agentVersion = false, "" }
	oldAgent := func(stored *facts) { stored.agentVersion = "v0.2.0" }
	skewedClock := func(stored *facts) { stored.clockSkewed = true }
	noSamples := func(stored *facts) { stored.metricTimes.SampleStoredAt = none }
	update := func(requestedAt, endedAt time.Time, failure UpdateFailure) func(*facts) {
		return func(stored *facts) {
			stored.agentVersion = "v0.2.0"
			stored.lastUpdate = storedUpdate{
				id: sql.NullString{String: "update", Valid: true}, targetVersion: sql.NullString{String: "0.3.0", Valid: true},
				requestedAt: sql.NullInt64{Int64: requestedAt.UnixMilli(), Valid: true},
				endedAt:     sql.NullInt64{Int64: endedAt.UnixMilli(), Valid: !endedAt.IsZero()},
				failure:     sql.NullString{String: string(failure), Valid: failure != ""},
			}
		}
	}
	updating := update(ago(5*time.Minute), none, "")
	timedOut := update(ago(UpdateTimeout), none, "")
	failed := update(ago(time.Hour), ago(50*time.Minute), UpdateInterrupted)
	rejected := func(lastAt time.Time) func(*facts) {
		return func(stored *facts) {
			stored.metricCounts.RejectedBatches = map[MetricRejectionReason]MetricCount{
				MetricRejectionReason(agentprotocol.SampleNameInvalid): {Count: 1, LastAt: lastAt},
			}
		}
	}
	dropped := func(lastAt time.Time, reasons ...MetricDropReason) func(*facts) {
		return func(stored *facts) {
			stored.metricCounts.DroppedSamples = map[MetricDropReason]MetricCount{}
			for _, reason := range reasons {
				stored.metricCounts.DroppedSamples[reason] = MetricCount{Count: 1, LastAt: lastAt}
			}
		}
	}
	const noRelease = "none"
	type listedCondition struct {
		code  ConditionCode
		since time.Time
	}

	cases := map[string]struct {
		stored facts
		// release is the hub's, "" for 0.3.0.
		release string
		want    Health
		// wantConditions are in the order they are listed in.
		wantConditions []listedCondition
	}{
		// Every code of the connection.
		"down":                 {stored: enrolled, want: HealthDown, wantConditions: []listedCondition{{ConditionDown, none}}},
		"down while connected": {stored: with(enrolled, connection(ConnectionEstablished)), want: HealthDown, wantConditions: []listedCondition{{ConditionDown, none}}},
		"down, never seen and not connected": {
			stored: with(enrolled, neverSeen), want: HealthDown, wantConditions: []listedCondition{{ConditionDown, none}},
		},
		"certificate rejected": {
			stored: with(enrolled, connection(ConnectionCertificateRejected)), want: HealthDown,
			wantConditions: []listedCondition{{ConditionCertificateRejected, none}},
		},
		// m2/backup AC-14: the reason says how that came about, if the hub knows.
		"certificate rejected, from after the restore": {
			stored: with(enrolled, connection(ConnectionCertificateRejected), rejectedFor(RejectionNewerThanRestore)), want: HealthDown,
			wantConditions: []listedCondition{{ConditionCertificateNewerThanRestore, none}},
		},
		"certificate rejected, of another machine": {
			stored: with(enrolled, connection(ConnectionCertificateRejected), rejectedFor(RejectionOfOtherMachine)), want: HealthDown,
			wantConditions: []listedCondition{{ConditionCertificateOfOtherMachine, none}},
		},
		"token expired": {stored: with(registered, expiredToken), want: HealthDown, wantConditions: []listedCondition{{ConditionTokenExpired, now}}},
		"token rejected": {
			stored: with(registered, rejectedToken), want: HealthDown, wantConditions: []listedCondition{{ConditionTokenRejected, ago(time.Minute)}},
		},
		"incompatible": {
			stored: with(enrolled, connection(ConnectionIncompatible)), want: HealthCritical, wantConditions: []listedCondition{{ConditionIncompatible, none}},
		},
		"certificate expired": {
			stored: with(enrolled, connection(ConnectionCertificateExpired), func(stored *facts) { stored.certificateExpiresAt = ago(time.Hour) }),
			want:   HealthCritical, wantConditions: []listedCondition{{ConditionCertificateExpired, ago(time.Hour)}},
		},
		"waiting for its agent": {stored: registered, want: HealthInformational, wantConditions: []listedCondition{{ConditionWaitingForAgent, none}}},
		"waiting, and something else answers": {
			stored: with(registered, connection(ConnectionCertificateRejected)), want: HealthDown,
			wantConditions: []listedCondition{{ConditionCertificateRejected, none}, {ConditionWaitingForAgent, none}},
		},
		"certificate issued, not presented": {stored: issued, want: HealthInformational, wantConditions: []listedCondition{{ConditionEnrolled, none}}},
		"certificate issued, not presented, and something else answers": {
			stored: with(issued, connection(ConnectionCertificateRejected)), want: HealthDown,
			wantConditions: []listedCondition{{ConditionCertificateRejected, none}},
		},
		"certificate issued, not presented, with a new token": {
			stored: with(issued, liveToken), want: HealthInformational,
			wantConditions: []listedCondition{{ConditionWaitingForAgent, none}, {ConditionEnrolled, none}},
		},
		"connected for the first time": {
			stored: with(enrolled, neverSeen, connection(ConnectionEstablished)), want: HealthInformational,
			wantConditions: []listedCondition{{ConditionEnrolled, none}},
		},
		"up": {stored: connected, want: HealthHealthy, wantConditions: []listedCondition{}},

		// A token on an enrolled machine.
		"down with a new token": {
			stored: with(enrolled, liveToken), want: HealthDown, wantConditions: []listedCondition{{ConditionDown, none}, {ConditionWaitingForAgent, none}},
		},
		"certificate expired with a new token": {
			stored: with(enrolled, liveToken, connection(ConnectionCertificateExpired)), want: HealthCritical,
			wantConditions: []listedCondition{{ConditionCertificateExpired, now.Add(time.Hour)}, {ConditionWaitingForAgent, none}},
		},
		"down with an expired token": {
			stored: with(enrolled, expiredToken), want: HealthDown, wantConditions: []listedCondition{{ConditionDown, none}},
		},
		"up with a new token":      {stored: with(connected, liveToken), want: HealthHealthy, wantConditions: []listedCondition{}},
		"up with an expired token": {stored: with(connected, expiredToken), want: HealthHealthy, wantConditions: []listedCondition{}},

		// Metrics.
		"up for 2 minutes without a sample": {
			stored: with(connected, noSamples, func(stored *facts) { stored.metricTimes.UpSince = ago(2 * time.Minute) }),
			want:   HealthCritical, wantConditions: []listedCondition{{ConditionNoMetrics, ago(2 * time.Minute)}},
		},
		"up for less than 2 minutes without a sample": {
			stored: with(connected, noSamples, func(stored *facts) { stored.metricTimes.UpSince = ago(2*time.Minute - time.Millisecond) }),
			want:   HealthHealthy, wantConditions: []listedCondition{},
		},
		"up for long, the last sample stored 2 minutes ago": {
			stored: with(connected, func(stored *facts) { stored.metricTimes.SampleStoredAt = ago(2 * time.Minute) }),
			want:   HealthCritical, wantConditions: []listedCondition{{ConditionNoMetrics, ago(2 * time.Minute)}},
		},
		"up for long, the last sample stored less than 2 minutes ago": {
			stored: with(connected, func(stored *facts) { stored.metricTimes.SampleStoredAt = ago(2*time.Minute - time.Millisecond) }),
			want:   HealthHealthy, wantConditions: []listedCondition{},
		},
		"just up again after hours without": {
			stored: with(connected, func(stored *facts) {
				stored.metricTimes = MetricTimes{UpSince: ago(time.Second), SampleStoredAt: ago(time.Hour)}
			}),
			want: HealthHealthy, wantConditions: []listedCondition{},
		},
		"up, and down again by the time the dialer was asked since when": {
			stored: with(connected, func(stored *facts) { stored.metricTimes = MetricTimes{SampleStoredAt: ago(time.Hour)} }),
			want:   HealthHealthy, wantConditions: []listedCondition{},
		},
		"clock skewed": {stored: with(connected, skewedClock), want: HealthWarning, wantConditions: []listedCondition{{ConditionClockSkewed, none}}},
		"a batch rejected": {
			stored: with(connected, rejected(ago(5*time.Minute-time.Millisecond))), want: HealthWarning, wantConditions: []listedCondition{{ConditionMetricsDropped, none}},
		},
		"a batch rejected 5 minutes ago": {stored: with(connected, rejected(ago(5*time.Minute))), want: HealthHealthy, wantConditions: []listedCondition{}},
		"samples dropped too far ahead": {
			stored: with(connected, dropped(now, DropTooFarAhead)), want: HealthWarning, wantConditions: []listedCondition{{ConditionMetricsDropped, none}},
		},
		"samples dropped over the series limit": {
			stored: with(connected, dropped(now, DropOverSeriesLimit)), want: HealthWarning, wantConditions: []listedCondition{{ConditionMetricsDropped, none}},
		},
		"samples dropped as too frequent": {
			stored: with(connected, dropped(now, DropTooFrequent)), want: HealthWarning, wantConditions: []listedCondition{{ConditionMetricsDropped, none}},
		},
		"samples dropped 5 minutes ago": {
			stored: with(connected, dropped(ago(5*time.Minute), DropTooFarAhead, DropOverSeriesLimit, DropTooFrequent)),
			want:   HealthHealthy, wantConditions: []listedCondition{},
		},
		"samples repeated and too old": {
			stored: with(connected, dropped(now, DropRepeated, DropTooOld)), want: HealthHealthy, wantConditions: []listedCondition{},
		},
		"clock skewed, and samples dropped for it": {
			stored: with(connected, skewedClock, dropped(now, DropTooFarAhead)), want: HealthWarning, wantConditions: []listedCondition{{ConditionClockSkewed, none}},
		},
		"clock skewed, and samples dropped for another reason": {
			stored: with(connected, skewedClock, dropped(now, DropTooFarAhead, DropTooFrequent)), want: HealthWarning,
			wantConditions: []listedCondition{{ConditionClockSkewed, none}, {ConditionMetricsDropped, none}},
		},
		"clock skewed, and a batch rejected": {
			stored: with(connected, skewedClock, rejected(now)), want: HealthWarning,
			wantConditions: []listedCondition{{ConditionClockSkewed, none}, {ConditionMetricsDropped, none}},
		},
		"clock so far ahead that every sample is dropped": {
			stored: with(connected, skewedClock, noSamples, dropped(now, DropTooFarAhead)), want: HealthCritical,
			wantConditions: []listedCondition{{ConditionNoMetrics, ago(time.Hour)}, {ConditionClockSkewed, none}},
		},
		"down, with what counts only while up": {
			stored: with(enrolled, skewedClock, rejected(now), dropped(now, DropTooFarAhead, DropTooFrequent), func(stored *facts) {
				stored.metricTimes.SampleStoredAt = ago(time.Hour)
			}),
			want: HealthDown, wantConditions: []listedCondition{{ConditionDown, none}},
		},

		// Updates.
		"update available": {stored: with(connected, oldAgent), want: HealthHealthy, wantConditions: []listedCondition{{ConditionUpdateAvailable, none}}},
		"update available while down": {
			stored: with(enrolled, oldAgent), want: HealthDown, wantConditions: []listedCondition{{ConditionDown, none}, {ConditionUpdateAvailable, none}},
		},
		"updating while up": {stored: with(connected, updating), want: HealthHealthy, wantConditions: []listedCondition{{ConditionUpdating, ago(5 * time.Minute)}}},
		"updating, agent away": {
			stored: with(enrolled, updating), want: HealthInformational, wantConditions: []listedCondition{{ConditionUpdating, ago(5 * time.Minute)}},
		},
		"updating, agent connected again": {
			stored: with(enrolled, updating, connection(ConnectionEstablished)), want: HealthInformational,
			wantConditions: []listedCondition{{ConditionUpdating, ago(5 * time.Minute)}},
		},
		"updating, agent away, with a new token": {
			stored: with(enrolled, updating, liveToken), want: HealthInformational,
			wantConditions: []listedCondition{{ConditionWaitingForAgent, none}, {ConditionUpdating, ago(5 * time.Minute)}},
		},
		"updating, certificate rejected": {
			stored: with(enrolled, updating, connection(ConnectionCertificateRejected)), want: HealthDown,
			wantConditions: []listedCondition{{ConditionCertificateRejected, none}, {ConditionUpdating, ago(5 * time.Minute)}},
		},
		"updating, incompatible": {
			stored: with(enrolled, updating, connection(ConnectionIncompatible)), want: HealthCritical,
			wantConditions: []listedCondition{{ConditionIncompatible, none}, {ConditionUpdating, ago(5 * time.Minute)}},
		},
		"updating, certificate expired": {
			stored: with(enrolled, updating, connection(ConnectionCertificateExpired)), want: HealthCritical,
			wantConditions: []listedCondition{{ConditionCertificateExpired, now.Add(time.Hour)}, {ConditionUpdating, ago(5 * time.Minute)}},
		},
		"updated, and then away": {
			stored: with(enrolled, updating, func(stored *facts) { stored.agentVersion = "v0.3.0" }), want: HealthDown,
			wantConditions: []listedCondition{{ConditionDown, none}},
		},
		"update timed out, agent away": {
			stored: with(enrolled, timedOut), want: HealthDown, wantConditions: []listedCondition{{ConditionDown, none}, {ConditionUpdateFailed, now}},
		},
		"update timed out, agent up": {stored: with(connected, timedOut), want: HealthWarning, wantConditions: []listedCondition{{ConditionUpdateFailed, now}}},
		"update timed out, and the hub has another release": {
			stored: with(enrolled, timedOut), release: "0.4.0", want: HealthDown,
			wantConditions: []listedCondition{{ConditionDown, none}, {ConditionUpdateAvailable, none}},
		},
		"update failed": {stored: with(connected, failed), want: HealthWarning, wantConditions: []listedCondition{{ConditionUpdateFailed, ago(50 * time.Minute)}}},

		// Severities in one machine.
		"worst wins among conditions of an up machine": {
			stored: with(connected, failed, skewedClock, rejected(now), noSamples), want: HealthCritical,
			wantConditions: []listedCondition{
				{ConditionNoMetrics, ago(time.Hour)}, {ConditionClockSkewed, none}, {ConditionMetricsDropped, none},
				{ConditionUpdateFailed, ago(50 * time.Minute)},
			},
		},
		"a warning doesn't count over down": {
			stored: with(enrolled, failed, connection(ConnectionCertificateRejected)), want: HealthDown,
			wantConditions: []listedCondition{{ConditionCertificateRejected, none}, {ConditionUpdateFailed, ago(50 * time.Minute)}},
		},

		// The hub just restarted: nothing from the dialer, no verified release.
		"restarted hub": {stored: enrolled, release: noRelease, want: HealthDown, wantConditions: []listedCondition{{ConditionDown, none}}},
		"restarted hub during an update": {
			stored: with(enrolled, updating), release: noRelease, want: HealthInformational,
			wantConditions: []listedCondition{{ConditionUpdating, ago(5 * time.Minute)}},
		},
		"restarted hub after an update timed out": {
			stored: with(enrolled, timedOut), release: noRelease, want: HealthDown, wantConditions: []listedCondition{{ConditionDown, none}},
		},
		"restarted hub, agent just up": {
			stored: with(enrolled, connection(ConnectionUp), func(stored *facts) { stored.metricTimes.UpSince = now }), release: noRelease,
			want: HealthHealthy, wantConditions: []listedCondition{},
		},
	}
	seen := map[ConditionCode]struct{}{}
	for name, testCase := range cases {
		release := testCase.release
		switch release {
		case "":
			release = "0.3.0"
		case noRelease:
			release = ""
		}
		health, cause, conditions := healthOf(testCase.stored, release, now)
		// The cause is the first condition, if any counts.
		switch {
		case testCase.want == HealthHealthy:
			if cause != nil {
				test.Errorf("%s: healthy because of %+v, want no cause", name, cause)
			}
		case len(conditions) == 0 || cause == nil || *cause != conditions[0] || cause.Severity != health:
			test.Errorf("%s: the cause is %+v, want the first of %+v", name, cause, conditions)
		}
		got := make([]listedCondition, 0, len(conditions))
		for _, condition := range conditions {
			got = append(got, listedCondition{condition.Code, condition.Since})
			seen[condition.Code] = struct{}{}
			if condition.Severity != severities[condition.Code] {
				test.Errorf("%s: the severity of %s is %s, want %s", name, condition.Code, condition.Severity, severities[condition.Code])
			}
			if !plainSentence.MatchString(condition.Reason) {
				test.Errorf("%s: the reason of %s is %q, want a sentence without a number", name, condition.Code, condition.Reason)
			}
		}
		sameCondition := func(first, second listedCondition) bool {
			return first.code == second.code && first.since.Equal(second.since)
		}
		if health != testCase.want || conditions == nil || !slices.EqualFunc(got, testCase.wantConditions, sameCondition) {
			test.Errorf("%s: %s with %v, want %s with %v", name, health, got, testCase.want, testCase.wantConditions)
		}
	}
	if len(seen) != len(severities) {
		test.Errorf("the cases have %d of the %d conditions", len(seen), len(severities))
	}
}

// AC-1: the list and the one machine carry the health and conditions that the
// machine's row, its certificate and the dialer give, from the token to an
// agent whose metrics stopped.
func TestListAndGetCarryTheHealth(test *testing.T) {
	registry := newTestRegistry(test)
	machineID := registry.mustRegister(test, "nas.example.com", 7475, "NAS").MachineID
	registry.mustRegister(test, "other.example.com", 7475, "Other")
	now := registry.clock.current
	check := func(when, releaseVersion string, want Health, wantConditions ...ConditionCode) []Condition {
		test.Helper()
		machine, getError := registry.Get(context.Background(), machineID, releaseVersion)
		if getError != nil {
			test.Fatal(getError)
		}
		codes := make([]ConditionCode, 0, len(machine.Conditions))
		for _, condition := range machine.Conditions {
			codes = append(codes, condition.Code)
		}
		if machine.Health != want || !slices.Equal(codes, wantConditions) {
			test.Errorf("%s: %s with %v, want %s with %v", when, machine.Health, codes, want, wantConditions)
		}
		listed, listError := registry.List(context.Background(), releaseVersion)
		if listError != nil {
			test.Fatal(listError)
		}
		if len(listed) != 2 || !reflect.DeepEqual(listed[0], machine) {
			test.Errorf("%s: listed %+v, want %+v as Get has it", when, listed, machine)
		}
		return machine.Conditions
	}

	check("registered", "", HealthInformational, ConditionWaitingForAgent)
	registry.execute(test, "UPDATE machines SET token_rejected_at = ? WHERE id = ?", now.UnixMilli(), machineID)
	if conditions := check("token rejected", "", HealthDown, ConditionTokenRejected); !conditions[0].Since.Equal(now) {
		test.Errorf("rejected since %v, want %v", conditions[0].Since, now)
	}
	registry.execute(test, "UPDATE machines SET token_rejected_at = NULL, token_used_at = 1 WHERE id = ?", machineID)
	registry.presentCurrentCertificate(test, machineID)
	registry.execute(test, "UPDATE agent_certificates SET first_presented_at = NULL")
	check("certificate issued", "", HealthInformational, ConditionEnrolled)
	registry.execute(test, "UPDATE agent_certificates SET first_presented_at = 1, not_after = ?", now.UnixMilli())
	check("certificate presented", "", HealthDown, ConditionDown)
	registry.dialer.connections[machineID] = ConnectionEstablished
	check("connected for the first time", "", HealthInformational, ConditionEnrolled)
	registry.execute(test, "UPDATE machines SET last_seen_at = 1 WHERE id = ?", machineID)
	check("connected again", "", HealthDown, ConditionDown)
	registry.dialer.connections[machineID] = ConnectionCertificateExpired
	if conditions := check("certificate expired", "", HealthCritical, ConditionCertificateExpired); !conditions[0].Since.Equal(now) {
		test.Errorf("expired since %v, want %v", conditions[0].Since, now)
	}

	registry.dialer.connections[machineID] = ConnectionUp
	registry.dialer.metricTimes = map[string]MetricTimes{machineID: {UpSince: now}}
	registry.reportVersion(test, machineID, "v0.2.0")
	check("up", "0.3.0", HealthHealthy, ConditionUpdateAvailable)
	registry.clock.advance(2 * time.Minute)
	registry.dialer.metricCounts = map[string]MetricCounts{machineID: {
		DroppedSamples: map[MetricDropReason]MetricCount{DropTooFrequent: {Count: 1, LastAt: now}},
	}}
	check("samples dropped and none stored", "", HealthCritical, ConditionNoMetrics, ConditionMetricsDropped)
	registry.dialer.metricTimes = map[string]MetricTimes{machineID: {UpSince: now, SampleStoredAt: registry.clock.current}}
	registry.execute(test, "UPDATE machines SET clock_offset_milliseconds = 30001 WHERE id = ?", machineID)
	check("clock skewed", "", HealthWarning, ConditionClockSkewed, ConditionMetricsDropped)
	registry.mustRequest(test, machineID, "0.3.0")
	registry.dialer.connections = map[string]ConnectionStatus{}
	check("away for its update", "", HealthInformational, ConditionUpdating)
	registry.clock.advance(UpdateTimeout)
	check("away for too long", "0.3.0", HealthDown, ConditionDown, ConditionUpdateFailed)
}

// AC-1: an ID that no machine has, whatever it looks like, is not found.
func TestGetOfAnUnknownMachine(test *testing.T) {
	registry := newTestRegistry(test)
	registry.mustRegister(test, "nas.example.com", 7475, "NAS")
	for _, unknownID := range []string{strings.Repeat("a", 26), "", "nas", "' OR 1=1 --"} {
		if machine, getError := registry.Get(context.Background(), unknownID, ""); !errors.Is(getError, ErrNotFound) {
			test.Errorf("Get(%q) returned %+v and %v, want ErrNotFound", unknownID, machine, getError)
		}
	}
}
