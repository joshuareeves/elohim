package machines

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"elohim/internal/hub/database"
)

// m2/backup AC-14: after a restore every machine that is in the data is awaited, whatever its state,
// and one that is registered later isn't, also not with a clock that was set back.
func TestAwaitAllAgents(test *testing.T) {
	registry := newTestRegistry(test)
	enrolledID := registry.mustRegister(test, "enrolled.example.com", 7475, "Enrolled").MachineID
	registry.presentCurrentCertificate(test, enrolledID)
	waitingID := registry.mustRegister(test, "waiting.example.com", 7475, "Waiting").MachineID
	for _, machine := range registry.mustList(test) {
		if machine.IsAwaitedSinceRestore {
			test.Errorf("without a restore %s is awaited since one", machine.DisplayName)
		}
	}

	awaitError := database.InTransaction(context.Background(), registry.mainDatabase, func(transaction *sql.Tx) error {
		return AwaitAllAgents(context.Background(), transaction)
	})
	if awaitError != nil {
		test.Fatal(awaitError)
	}
	registry.clock.advance(-time.Hour)
	laterID := registry.mustRegister(test, "later.example.com", 7475, "Later").MachineID

	for machineID, want := range map[string]bool{enrolledID: true, waitingID: true, laterID: false} {
		if machine := registry.machineNow(test, machineID); machine.IsAwaitedSinceRestore != want {
			test.Errorf("%s is awaited since the restore: %t, want %t", machine.DisplayName, machine.IsAwaitedSinceRestore, want)
		}
	}
}

// m2/backup, "After the swap": a restore ends the tokens that are unused in the restored data. The
// page shows their machines as those whose token has expired, and a new token works as usual. What
// else the page shows about a token stays, such as when it expired by itself.
func TestEndRestoredTokens(test *testing.T) {
	registry := newTestRegistry(test)
	expiredID := registry.mustRegister(test, "expired.example.com", 7475, "Expired").MachineID
	registry.clock.advance(tokenLifetime)
	expiredAt := registry.machineNow(test, expiredID).TokenExpiresAt
	usedID := registry.mustRegister(test, "used.example.com", 7475, "Used").MachineID
	registry.execute(test, "UPDATE machines SET token_used_at = 1 WHERE id = ?", usedID)
	registry.presentCurrentCertificate(test, usedID)
	registry.execute(test, "UPDATE agent_certificates SET first_presented_at = NULL")
	usedExpiresAt := registry.machineNow(test, usedID).TokenExpiresAt
	rejectedID := registry.mustRegister(test, "rejected.example.com", 7475, "Rejected").MachineID
	registry.execute(test, "UPDATE machines SET token_rejected_at = 1 WHERE id = ?", rejectedID)
	unusedID := registry.mustRegister(test, "unused.example.com", 7475, "Unused").MachineID
	registry.clock.advance(time.Minute)
	restoredAt := registry.clock.current

	endError := database.InTransaction(context.Background(), registry.mainDatabase, func(transaction *sql.Tx) error {
		return EndRestoredTokens(context.Background(), transaction, restoredAt)
	})
	if endError != nil {
		test.Fatal(endError)
	}

	for _, want := range []struct {
		machineID  string
		state      State
		tokenState TokenState
		expiresAt  time.Time
	}{
		{unusedID, StateTokenExpired, TokenUsed, restoredAt},
		{expiredID, StateTokenExpired, TokenUsed, expiredAt},
		{usedID, StateAwaitingEnrollment, TokenUsed, usedExpiresAt},
		{rejectedID, StateTokenRejected, TokenRejected, restoredAt},
	} {
		machine := registry.machineNow(test, want.machineID)
		if machine.State != want.state || machine.TokenState != want.tokenState || !machine.TokenExpiresAt.Equal(want.expiresAt) {
			test.Errorf("%s has the state %s and a token that is %s, until %v, want %s, %s and %v",
				machine.DisplayName, machine.State, machine.TokenState, machine.TokenExpiresAt, want.state, want.tokenState, want.expiresAt)
		}
	}
	if cause := registry.machineNow(test, unusedID).HealthCause; cause == nil || cause.Code != ConditionTokenExpired || !cause.Since.Equal(restoredAt) {
		test.Errorf("the reason for the state is %+v, want an expired token since the restore", cause)
	}

	// The state doesn't depend on the clock, and no time in the future shows as the token's end.
	registry.clock.advance(-time.Hour)
	for _, endedID := range []string{unusedID, expiredID} {
		machine := registry.machineNow(test, endedID)
		if machine.State != StateTokenExpired || len(machine.Conditions) != 1 || machine.Conditions[0].Code != ConditionTokenExpired || !machine.Conditions[0].Since.IsZero() {
			test.Errorf("with the clock set back, %s has the state %s and the conditions %+v, want an expired token since no known time",
				machine.DisplayName, machine.State, machine.Conditions)
		}
	}
	if machine := registry.machineNow(test, usedID); machine.State != StateAwaitingEnrollment {
		test.Errorf("with the clock set back, the interrupted enrollment has the state %s", machine.State)
	}

	if _, issueError := registry.IssueToken(context.Background(), unusedID, PlatformDocker, testCaller); issueError != nil {
		test.Fatal(issueError)
	}
	if machine := registry.machineNow(test, unusedID); machine.State != StateAwaitingEnrollment || machine.TokenState != TokenUsable {
		test.Errorf("with a new token the state is %s and the token %s", machine.State, machine.TokenState)
	}
}
