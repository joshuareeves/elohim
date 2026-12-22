package hub

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"
)

// Tests for spec m2/hub-tls; AC numbers refer to it. Those of the command as a
// process are in cmd/elohim-hub.

// AC-4, AC-9: a hub that isn't restarted after a reset goes on with its
// certificate until the daily check finds that due. Then it takes over the one
// of the reset, whose fingerprint was printed, and doesn't make another.
func TestRunTakesOverTheCertificateOfAResetWhenItsOwnIsDue(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)
	now := time.Now()
	// A certificate from 710 days ago has 20 days left now.
	clock := &checkClock{currentTime: now.AddDate(0, 0, -710)}
	hub := startHubWithClock(test, dataDirectory, clock)
	firstFingerprint := servedTo(test, newUncheckedClient(test), hub.address).Fingerprint()
	var resetLogs bytes.Buffer

	resetFingerprint, resetError := ResetTLSCertificate(context.Background(),
		TLSResetConfig{DataDirectory: dataDirectory, MasterKeyFile: testConfig(dataDirectory, "").MasterKeyFile},
		slog.New(slog.NewTextHandler(&resetLogs, nil)))

	if resetError != nil {
		test.Fatal(resetError)
	}
	if strings.Contains(resetLogs.String(), "closing") {
		test.Errorf("the reset logged\n%s", &resetLogs)
	}
	clock.waitForChecks(test)
	if fingerprint := servedTo(test, newUncheckedClient(test), hub.address).Fingerprint(); fingerprint != firstFingerprint {
		test.Errorf("the hub serves %s before its certificate is due, want still %s", fingerprint, firstFingerprint)
	}

	clock.set(now)
	waitUntil(test, "the certificate was replaced", func() bool { return strings.Contains(hub.logs.String(), replacedMessage) })
	if fingerprint := servedTo(test, newUncheckedClient(test), hub.address).Fingerprint(); fingerprint != resetFingerprint {
		test.Errorf("the hub serves %s, want the certificate of the reset %s", fingerprint, resetFingerprint)
	}
	if stopError := hub.stop(); stopError != nil {
		test.Fatalf("Run returned %v, want nil", stopError)
	}
	want := []string{"master_key.generated", "agent_ca.created", "hub_identity.created", "tls_certificate.created", "tls_certificate.reset"}
	if actions := auditActions(test, dataDirectory); !slices.Equal(actions, want) {
		test.Errorf("audit actions %v, want %v", actions, want)
	}
}
