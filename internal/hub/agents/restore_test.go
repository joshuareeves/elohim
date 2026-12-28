package agents

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"net/url"
	"reflect"
	"testing"
	"time"

	"elohim/internal/hub/database"
	"elohim/internal/hub/machines"
)

// Tests for spec m2/backup, AC 14: the agents of a hub that was restored to a backup. AC numbers refer to
// it. internal/hub has those of whole restores.

// markRestored has the hub be one that was restored, as its start after a restore does.
func (hub *testHub) markRestored(test *testing.T) {
	test.Helper()
	hub.execute(test, `
		INSERT INTO last_restore (id, restore_id, restored_at, backup_name, backup_created_at, backup_hub_version)
		VALUES (1, 'restore', 0, 'backup', 0, 'v0.1.0')`)
	awaitError := database.InTransaction(context.Background(), hub.mainDatabase, func(transaction *sql.Tx) error {
		return machines.AwaitAllAgents(context.Background(), transaction)
	})
	if awaitError != nil {
		test.Fatal(awaitError)
	}
}

// AC-14: the advice to issue a new token needs a certificate of the hub's own agent CA, for this machine or
// for one that the hub doesn't know, issued no earlier than the newest one that is stored, on a hub that
// was restored. Each other certificate, such as an old one whose key was stolen, gets the text that it
// always had. Every one is refused and audited as ever, and nothing of it is stored.
func TestTheReasonForARefusedCertificate(test *testing.T) {
	const unknownID = "bbbbbbbbbbbbbbbbbbbbbbbbbb"
	issuedAt := func(offset time.Duration) func(template *x509.Certificate) {
		return func(template *x509.Certificate) {
			template.NotBefore = template.NotBefore.Add(offset)
		}
	}
	ofThisMachine := func(change func(template *x509.Certificate)) func(*testing.T, *testHub, string) *tls.Certificate {
		return func(test *testing.T, hub *testHub, machineID string) *tls.Certificate {
			return hub.issueFromCA(test, machineID, newKey(test), change)
		}
	}
	ofUnknownMachine := func(offset time.Duration) func(*testing.T, *testHub, string) *tls.Certificate {
		return func(test *testing.T, hub *testHub, _ string) *tls.Certificate {
			return hub.issueFromCA(test, unknownID, newKey(test), issuedAt(offset))
		}
	}
	ofKnownMachine := func(test *testing.T, hub *testHub, _ string) *tls.Certificate {
		other := hub.register(test, loopbackAddress, closedPort(test))
		return hub.issueFromCA(test, other.MachineID, newKey(test), nil)
	}
	named := func(names ...*url.URL) func(template *x509.Certificate) {
		return func(template *x509.Certificate) { template.URIs = names }
	}

	// The clock of the hub hasn't moved since it issued the stored certificate.
	for name, testCase := range map[string]struct {
		present         func(test *testing.T, hub *testHub, machineID string) *tls.Certificate
		isNeverRestored bool
		want            machines.ConditionCode
		wantReason      rejectionReason
	}{
		"issued in the same second as the stored one": {
			present: ofThisMachine(nil), want: machines.ConditionCertificateNewerThanRestore, wantReason: rejectionNotCurrent,
		},
		"issued later": {
			present: ofThisMachine(issuedAt(time.Hour)), want: machines.ConditionCertificateNewerThanRestore, wantReason: rejectionNotCurrent,
		},
		"issued a second earlier": {
			present: ofThisMachine(issuedAt(-time.Second)), want: machines.ConditionCertificateRejected, wantReason: rejectionNotCurrent,
		},
		"issued later, and expired": {
			present: ofThisMachine(func(template *x509.Certificate) {
				template.NotBefore, template.NotAfter = template.NotBefore.Add(time.Second), template.NotBefore.Add(2*time.Second)
			}),
			want: machines.ConditionCertificateNewerThanRestore, wantReason: rejectionNotCurrent,
		},
		"issued earlier, and expired": {
			present: ofThisMachine(func(template *x509.Certificate) {
				template.NotBefore, template.NotAfter = template.NotBefore.Add(-time.Hour), template.NotBefore.Add(-time.Minute)
			}),
			want: machines.ConditionCertificateRejected, wantReason: rejectionNotCurrent,
		},
		"issued later, on a hub that was never restored": {
			present: ofThisMachine(issuedAt(time.Hour)), isNeverRestored: true, want: machines.ConditionCertificateRejected, wantReason: rejectionNotCurrent,
		},
		"issued later by another CA with the same name": {
			present: func(test *testing.T, hub *testHub, machineID string) *tls.Certificate {
				// The same certificate, signed by a CA that differs in nothing but its key.
				key, otherKey := newKey(test), newKey(test)
				genuine := leaf(test, hub.issueFromCA(test, machineID, key, issuedAt(time.Hour)))
				otherCA := *hub.agentCA.Certificate
				otherCA.PublicKey = otherKey.Public()
				encoded, createError := x509.CreateCertificate(rand.Reader, genuine, &otherCA, key.Public(), otherKey)
				if createError != nil {
					test.Fatal(createError)
				}
				return &tls.Certificate{Certificate: [][]byte{encoded}, PrivateKey: key}
			},
			want: machines.ConditionCertificateRejected, wantReason: rejectionNotFromAgentCA,
		},
		"self-signed": {
			present: func(test *testing.T, _ *testHub, _ string) *tls.Certificate { return selfSigned(test, newKey(test)) },
			want:    machines.ConditionCertificateRejected, wantReason: rejectionNotFromAgentCA,
		},
		"issued later for a machine that the hub doesn't know": {
			present: ofUnknownMachine(time.Hour), want: machines.ConditionCertificateNewerThanRestore, wantReason: rejectionWrongMachine,
		},
		"issued earlier for a machine that the hub doesn't know": {
			present: ofUnknownMachine(-time.Hour), want: machines.ConditionCertificateRejected, wantReason: rejectionWrongMachine,
		},
		"for a machine that the hub doesn't know, on a hub that was never restored": {
			present: ofUnknownMachine(time.Hour), isNeverRestored: true, want: machines.ConditionCertificateRejected, wantReason: rejectionWrongMachine,
		},
		"for another machine": {
			present: ofKnownMachine, want: machines.ConditionCertificateOfOtherMachine, wantReason: rejectionWrongMachine,
		},
		"for another machine, on a hub that was never restored": {
			present: ofKnownMachine, isNeverRestored: true, want: machines.ConditionCertificateOfOtherMachine, wantReason: rejectionWrongMachine,
		},
		"for two machines": {
			present: ofThisMachine(named(machineName(unknownID), machineName("cccccccccccccccccccccccccc"))),
			want:    machines.ConditionCertificateRejected, wantReason: rejectionWrongMachine,
		},
		"for no machine": {
			present: ofThisMachine(func(template *x509.Certificate) { template.URIs, template.DNSNames = nil, []string{"agent.example"} }),
			want:    machines.ConditionCertificateRejected, wantReason: rejectionWrongMachine,
		},
		"for a machine without an ID": {
			present: ofThisMachine(named(machineName(""))), want: machines.ConditionCertificateRejected, wantReason: rejectionWrongMachine,
		},
		"with a name of another form": {
			present: ofThisMachine(named(&url.URL{Scheme: "https", Host: "agent.example"})),
			want:    machines.ConditionCertificateRejected, wantReason: rejectionWrongMachine,
		},
	} {
		test.Run(name, func(test *testing.T) {
			hub := startTestHub(test)
			// So that the CA is older than the oldest of the certificates.
			hub.clock.advance(24 * time.Hour)
			enrolled := hub.enrollRealAgent(test)
			enrolled.agent.stop()
			if !testCase.isNeverRestored {
				hub.markRestored(test)
			}
			storedBefore := hub.certificateRows(test, enrolled.machineID)
			fake := &fakeAgent{presented: testCase.present(test, hub, enrolled.machineID)}
			listener, _ := listenOn(test, enrolled.port)
			serveFakeAgent(test, fake, listener)

			hub.eventually(test, "the certificate is rejected, and again on redials", func() bool {
				return fake.handshakeCount() >= 4 && hub.dialer.Connections()[enrolled.machineID].Status == machines.ConnectionCertificateRejected
			})
			machine := hub.listed(test, enrolled.machineID)
			if machine.State != machines.StateCertificateRejected || machine.HealthCause == nil || machine.HealthCause.Code != testCase.want {
				test.Errorf("the state is %s because of %+v, want certificateRejected because of %s", machine.State, machine.HealthCause, testCase.want)
			}
			if machine.IsAwaitedSinceRestore == testCase.isNeverRestored {
				test.Errorf("the machine is awaited since the restore: %t", machine.IsAwaitedSinceRestore)
			}
			if rejections := hub.auditRecords(test, "machine.certificate_rejected"); len(rejections) != 1 || rejections[0].Details["reason"] != string(testCase.wantReason) {
				test.Errorf("the audited rejections are %+v, want one for %s", rejections, testCase.wantReason)
			}
			if calls := fake.totalCalls(); calls != 0 {
				test.Errorf("%d RPCs reached the agent whose certificate was rejected", calls)
			}
			if stored := hub.certificateRows(test, enrolled.machineID); !reflect.DeepEqual(stored, storedBefore) {
				test.Error("the stored certificates have changed")
			}
		})
	}
}

// AC-14: the newest stored certificate is what counts, also if it's one that a renewal issued and the agent
// hasn't presented yet: a certificate from between the two is an old one.
func TestACertificateOlderThanThePendingOne(test *testing.T) {
	hub := newTestHub(test)
	hub.markRestored(test)
	const machineID = "aaaaaaaaaaaaaaaaaaaaaaaaaa"
	issue := func(offset time.Duration) *x509.Certificate {
		return leaf(test, hub.issueFromCA(test, machineID, newKey(test), func(template *x509.Certificate) {
			template.NotBefore = template.NotBefore.Add(offset)
		}))
	}
	machine := machineFacts{id: machineID, certificates: []storedCertificate{
		{role: roleCurrent, certificate: issue(0), presented: true}, {role: rolePending, certificate: issue(2 * time.Hour)},
	}}
	for offset, want := range map[time.Duration]machines.RejectionCause{
		time.Hour: machines.RejectionUnexplained, 2 * time.Hour: machines.RejectionNewerThanRestore,
	} {
		verdict := classifyPeer(machine, hub.dialer.agentCARoots, hub.clock.now(), issue(offset))
		cause, causeError := findRejectionCause(context.Background(), hub.mainDatabase, machine, verdict)
		if causeError != nil || cause != want {
			test.Errorf("a certificate from %v after the current one is rejected for %q (%v), want %q", offset, cause, causeError, want)
		}
	}
}

// AC-14: if the hub can't read what it needs, the user gets the text without the advice, and the machine
// shows as rejected all the same.
func TestARejectionWhoseCauseCannotBeRead(test *testing.T) {
	hub := startTestHub(test)
	enrolled := hub.enrollRealAgent(test)
	enrolled.agent.stop()
	hub.execute(test, "DROP TABLE last_restore")
	listener, _ := listenOn(test, enrolled.port)
	serveFakeAgent(test, &fakeAgent{presented: hub.issueFromCA(test, enrolled.machineID, newKey(test), nil)}, listener)

	hub.eventually(test, "the certificate is rejected, and the failure is logged", func() bool {
		return hub.state(test, enrolled.machineID) == machines.StateCertificateRejected &&
			hub.loggedFor(enrolled.machineID, "finding out how the agent's rejected certificate came about failed")
	})
	if cause := hub.listed(test, enrolled.machineID).HealthCause; cause.Code != machines.ConditionCertificateRejected {
		test.Errorf("the reason is %+v, want the one without advice", cause)
	}
}

// AC-14: an agent that renewed its certificate after the backup is refused once the hub is restored, says
// why, and is back with a new token. An agent that kept its certificate is back by itself. Neither is
// awaited any more then. The hub's clock is set back after the restore, which changes none of this.
func TestAgentsAfterARestore(test *testing.T) {
	hub := startTestHub(test)
	// So that the CA is older than what is issued with the clock set back.
	hub.clock.advance(24 * time.Hour)
	renewed := hub.enrollRealAgent(test)
	inBackup := hub.certificateRows(test, renewed.machineID)["current"]
	hub.awaitHeldConnection(test, renewed.machineID, 0)
	hub.makeRenewalDue(test, renewed.machineID)
	hub.eventually(test, "the agent has renewed its certificate, and presented the new one", func() bool {
		rows := hub.certificateRows(test, renewed.machineID)
		return len(rows) == 1 && rows["current"].fingerprint != inBackup.fingerprint
	})
	kept := hub.enrollRealAgent(test)
	hub.stopDialer()

	// The restored database has the certificate from before.
	hub.execute(test, "UPDATE agent_certificates SET certificate = ?, fingerprint = ?, serial = ?, not_before = ?, not_after = ? WHERE machine_id = ?",
		inBackup.certificate, inBackup.fingerprint, inBackup.serial, inBackup.notBefore, inBackup.notAfter, renewed.machineID)
	hub.markRestored(test)
	hub.clock.advance(-time.Hour)
	hub.replaceDialer(test)
	if wakeError := hub.dialer.WakeAll(context.Background()); wakeError != nil {
		test.Fatal(wakeError)
	}
	hub.start(test)

	hub.eventually(test, "one agent is up and the other is refused because of the restore", func() bool {
		keptMachine, renewedMachine := hub.listed(test, kept.machineID), hub.listed(test, renewed.machineID)
		return keptMachine.State == machines.StateUp && !keptMachine.IsAwaitedSinceRestore &&
			renewedMachine.HealthCause != nil && renewedMachine.HealthCause.Code == machines.ConditionCertificateNewerThanRestore && renewedMachine.IsAwaitedSinceRestore
	})

	renewed.agent.stop()
	issued := hub.issueTokenWhileDialing(test, renewed.machineID)
	hub.serveNewAgent(test, renewed.machineID, renewed.port, issued.Token)
	if machine := hub.listed(test, renewed.machineID); machine.State != machines.StateUp || machine.IsAwaitedSinceRestore {
		test.Errorf("with a new token the machine is %+v, want it up and not awaited", machine)
	}
}
