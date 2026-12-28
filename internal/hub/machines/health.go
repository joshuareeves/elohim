package machines

import "time"

const (
	// metricsGracePeriod is how long a machine may be up without a stored
	// metric sample. Its agent sends some every 15 seconds.
	metricsGracePeriod = 2 * time.Minute
	// metricsDroppedPeriod is how long a rejected batch or a dropped sample
	// counts for the machine's health.
	metricsDroppedPeriod = 5 * time.Minute
)

// Health is how a machine is doing, with the values of the API's
// MachineHealth. All but HealthHealthy are also the severity of a condition.
type Health string

const (
	// HealthDown means there is no two-way connection to the agent.
	HealthDown Health = "down"
	// HealthCritical means the agent is connected and no metrics arrive, or a
	// meter reached its critical mark.
	HealthCritical Health = "critical"
	// HealthWarning means that something else is off, such as a meter past its
	// warning mark.
	HealthWarning Health = "warning"
	// HealthInformational is a machine that isn't up with nothing wrong: the
	// hub waits for its agent, or the agent is being updated.
	HealthInformational Health = "informational"
	// HealthHealthy is a machine that is up and has no condition worse than
	// informational.
	HealthHealthy Health = "healthy"
)

// ConditionCode says what a condition is, with the values of the API's
// MachineConditionCode, which describes them. The constants are in the order
// conditions are listed in, except that those of meters are critical or
// warnings, and come last among the conditions of their severity.
type ConditionCode string

// The conditions.
const (
	ConditionDown                ConditionCode = "down"
	ConditionCertificateRejected ConditionCode = "certificateRejected"
	// ConditionCertificateNewerThanRestore and ConditionCertificateOfOtherMachine
	// are in place of ConditionCertificateRejected, by the RejectionCause.
	ConditionCertificateNewerThanRestore ConditionCode = "certificateNewerThanRestore"
	ConditionCertificateOfOtherMachine   ConditionCode = "certificateOfOtherMachine"
	ConditionTokenExpired                ConditionCode = "tokenExpired"
	ConditionTokenRejected               ConditionCode = "tokenRejected"
	ConditionIncompatible                ConditionCode = "incompatible"
	ConditionCertificateExpired          ConditionCode = "certificateExpired"
	ConditionNoMetrics                   ConditionCode = "noMetrics"
	ConditionClockSkewed                 ConditionCode = "clockSkewed"
	ConditionMetricsDropped              ConditionCode = "metricsDropped"
	ConditionUpdateFailed                ConditionCode = "updateFailed"
	ConditionMemoryHigh                  ConditionCode = "memoryHigh"
	ConditionDiskHigh                    ConditionCode = "diskHigh"
	ConditionTemperatureHigh             ConditionCode = "temperatureHigh"
	ConditionMoreMetersHigh              ConditionCode = "moreMetersHigh"
	ConditionWaitingForAgent             ConditionCode = "waitingForAgent"
	ConditionEnrolled                    ConditionCode = "enrolled"
	ConditionUpdating                    ConditionCode = "updating"
	ConditionUpdateAvailable             ConditionCode = "updateAvailable"
)

// Condition is one thing to know about a machine as it is now.
type Condition struct {
	Code ConditionCode
	// Severity is never HealthHealthy.
	Severity Health
	// Reason is the condition in the hub's words, for the user. Those of meters
	// hold numbers, and for a disk or a sensor its name, shortened: agent data,
	// so untrusted, to be shown as text only.
	Reason string
	// Since is when it began; the zero time where the hub doesn't know.
	Since time.Time
}

// healthOf is the one place a machine's conditions and its health are decided,
// from the facts its state is decided from too, its current meters, the hub's
// verified release ("" if it has none) and the time, so nothing stale is ever
// stored. The conditions are never nil, and come worst first.
//
// The health is the severity of the worst condition, which is the first one and
// its cause. Informational ones don't count while the machine is up: an update
// that is available doesn't make a healthy machine any less so. A healthy
// machine has a nil cause.
func healthOf(stored facts, releaseVersion string, now time.Time) (health Health, cause *Condition, conditions []Condition) {
	state := stateOf(stored, now)
	isUp := state == StateUp
	update := updateStatusOf(stored.lastUpdate, stored.agentVersion, releaseVersion, now)
	// Not from update, which says nothing until the hub has verified its
	// release: after a restart the machine would be down until then.
	isUpdating := stored.lastUpdate.isRunning(stored.agentVersion, now)
	// Connected for the first time, with the first heartbeat on its way.
	isArriving := !stored.hasBeenSeen && stored.connection == ConnectionEstablished

	conditions = []Condition{}
	add := func(code ConditionCode, severity Health, reason string, since time.Time) {
		conditions = append(conditions, Condition{Code: code, Severity: severity, Reason: reason, Since: since})
	}
	conditionsOfMeters := meterConditions(stored.meters)
	addConditionsOfMeters := func(severity Health) {
		for _, condition := range conditionsOfMeters {
			if condition.Severity == severity {
				conditions = append(conditions, condition)
			}
		}
	}
	// Severity by severity, worst first, so that the order needs no sorting.
	switch state {
	case StateDown:
		if !isUpdating && !isArriving {
			add(ConditionDown, HealthDown, "The agent doesn't answer the hub.", time.Time{})
		}
	case StateCertificateRejected:
		switch stored.rejectionCause {
		case RejectionNewerThanRestore:
			add(ConditionCertificateNewerThanRestore, HealthDown, "The agent's certificate is newer than the one the restored hub knows.", time.Time{})
		case RejectionOfOtherMachine:
			add(ConditionCertificateOfOtherMachine, HealthDown, "The agent of another host answers at this host's address.", time.Time{})
		case RejectionUnexplained:
			add(ConditionCertificateRejected, HealthDown, "The agent presented a certificate that the hub doesn't accept for this host.", time.Time{})
		}
	case StateTokenExpired:
		expiredAt := stored.tokenExpiresAt
		if expiredAt.After(now) {
			// A restore ended the token, and the clock was set back since.
			expiredAt = time.Time{}
		}
		add(ConditionTokenExpired, HealthDown, "The enrollment token ran out before an agent used it.", expiredAt)
	case StateTokenRejected:
		add(ConditionTokenRejected, HealthDown, "The enrollment was refused, and the host needs a new token.", stored.tokenRejectedAt)
	case StateIncompatible:
		add(ConditionIncompatible, HealthCritical, "The agent speaks a version of the protocol that this hub doesn't, and needs a reinstall.", time.Time{})
	case StateCertificateExpired:
		add(ConditionCertificateExpired, HealthCritical, "The agent's certificate has expired, and the agent connects only to renew it.", stored.certificateExpiresAt)
	case StateUp, StateAwaitingEnrollment:
	}
	if isUp {
		if hasNone, since := stored.metricTimes.hasNoMetrics(now); hasNone {
			add(ConditionNoMetrics, HealthCritical, "The agent is connected, but no metrics arrive from it.", since)
		}
	}
	addConditionsOfMeters(HealthCritical)
	if isUp {
		if stored.clockSkewed {
			add(ConditionClockSkewed, HealthWarning, "The host's clock is too far off the hub's.", time.Time{})
		}
		if stored.metricCounts.hasRecentLoss(stored.clockSkewed, now) {
			add(ConditionMetricsDropped, HealthWarning, "The hub refused some of the agent's recent metrics.", time.Time{})
		}
	}
	if update != nil && update.State == UpdateFailed {
		add(ConditionUpdateFailed, HealthWarning, "The last update of the agent failed.", stored.lastUpdate.failedAt())
	}
	addConditionsOfMeters(HealthWarning)
	if !isUp && stored.hasUsableToken(now) {
		add(ConditionWaitingForAgent, HealthInformational, "The hub waits for an agent to enroll with the token.", time.Time{})
	}
	if state == StateAwaitingEnrollment && stored.hasCertificate || state == StateDown && isArriving {
		add(ConditionEnrolled, HealthInformational, "The hub issued the agent's certificate and waits for its first answer.", time.Time{})
	}
	if isUpdating {
		add(ConditionUpdating, HealthInformational, "The agent is being updated.", stored.lastUpdate.requestTime())
	}
	if update != nil && update.State == UpdateAvailable {
		add(ConditionUpdateAvailable, HealthInformational, "The hub can update the agent to its own release.", time.Time{})
	}

	health = HealthInformational
	if isUp {
		health = HealthHealthy
	}
	if len(conditions) > 0 && (!isUp || conditions[0].Severity != HealthInformational) {
		cause = &conditions[0]
		health = cause.Severity
	}
	return health, cause, conditions
}

// hasUsableToken reports whether an agent could enroll with the machine's
// token at now.
func (facts facts) hasUsableToken(now time.Time) bool {
	return facts.tokenState(now) == TokenUsable
}

// tokenState is what became of the machine's newest token by now. A rejection
// comes first, as in stateOf: it is stored also for a token that was used by
// an enrollment that never finished.
func (facts facts) tokenState(now time.Time) TokenState {
	switch {
	case facts.tokenRejected:
		return TokenRejected
	case facts.tokenUsed:
		return TokenUsed
	case !now.Before(facts.tokenExpiresAt):
		return TokenExpired
	default:
		return TokenUsable
	}
}

// hasMetrics reports whether the hub stored a sample of the machine within
// metricsGracePeriod before now. It isn't the opposite of hasNoMetrics, which
// waits that long for a machine that just came up: until it has sent something,
// its newest samples are from before it went away.
func (times MetricTimes) hasMetrics(now time.Time) bool {
	return !times.SampleStoredAt.IsZero() && now.Sub(times.SampleStoredAt) < metricsGracePeriod
}

// hasNoMetrics reports whether a machine that is up has been so for
// metricsGracePeriod at now with no sample stored in that time, and since when
// none was.
func (times MetricTimes) hasNoMetrics(now time.Time) (hasNone bool, since time.Time) {
	// The connection can have ended between the dialer's two answers: a
	// machine that isn't up any more has no time, and this isn't about it.
	if times.UpSince.IsZero() {
		return false, time.Time{}
	}
	since = times.UpSince
	if times.SampleStoredAt.After(since) {
		since = times.SampleStoredAt
	}
	return now.Sub(since) >= metricsGracePeriod, since
}

// hasRecentLoss reports whether the hub refused metrics within
// metricsDroppedPeriod before now in a way that a healthy machine never causes:
// samples that were repeated or too old are normal after a reconnect. Samples
// too far ahead don't count if the machine's clock is known to be skewed,
// which is then a condition of its own.
func (counts MetricCounts) hasRecentLoss(clockSkewed bool, now time.Time) bool {
	isRecent := func(count MetricCount) bool {
		return now.Sub(count.LastAt) < metricsDroppedPeriod
	}
	for _, count := range counts.RejectedBatches {
		if isRecent(count) {
			return true
		}
	}
	return isRecent(counts.DroppedSamples[DropOverSeriesLimit]) || isRecent(counts.DroppedSamples[DropTooFrequent]) ||
		!clockSkewed && isRecent(counts.DroppedSamples[DropTooFarAhead])
}
