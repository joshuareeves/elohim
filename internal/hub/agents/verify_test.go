package agents

import (
	"crypto/ed25519"
	"crypto/x509"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/internal/shared/agentprotocol"
)

// AC-12, AC-14 (settled: classifying the peer): what a connection is, from
// the certificate the agent presents, what the machine's record says and
// the hub's clock.
func TestClassifyPeer(test *testing.T) {
	hub := newTestHub(test)
	otherHub := newTestHub(test)
	const machineID = "aaaaaaaaaaaaaaaaaaaaaaaaaa"
	now := hub.clock.now()
	currentKey := newKey(test)
	current := leaf(test, hub.issueFromCA(test, machineID, currentKey, nil))
	enrolled := machineFacts{
		id: machineID, certificates: []storedCertificate{{role: roleCurrent, certificate: current, presented: true}},
		tokenExpiresAt: now.Add(-time.Hour), tokenSpent: true,
	}
	// Issued a certificate that no agent has presented yet.
	unconfirmed := enrolled
	unconfirmed.certificates = []storedCertificate{{role: roleCurrent, certificate: current}}
	unconfirmedRejected := unconfirmed
	unconfirmedRejected.tokenRejected = true
	awaiting := machineFacts{id: machineID, tokenExpiresAt: now.Add(time.Minute)}
	reissued := enrolled
	reissued.tokenExpiresAt, reissued.tokenSpent = now.Add(time.Minute), false
	renewedCertificate := leaf(test, hub.issueFromCA(test, machineID, newKey(test), nil))
	renewingMachine := enrolled
	renewingMachine.certificates = []storedCertificate{
		{role: roleCurrent, certificate: current, presented: true}, {role: rolePending, certificate: renewedCertificate},
	}
	pending := leaf(test, selfSigned(test, newKey(test)))
	issue := func(change func(template *x509.Certificate)) *x509.Certificate {
		return leaf(test, hub.issueFromCA(test, machineID, newKey(test), change))
	}

	cases := map[string]struct {
		machine   machineFacts
		presented *x509.Certificate
		at        time.Time
		want      peerVerdict
	}{
		"the current certificate": {
			machine: enrolled, presented: current, at: now, want: peerVerdict{kind: kindNormal, matchedRole: roleCurrent},
		},
		"the current certificate at its last moment": {
			machine: enrolled, presented: current, at: current.NotAfter, want: peerVerdict{kind: kindNormal, matchedRole: roleCurrent},
		},
		// AC-20: expired, it allows a connection for renewal only, with no
		// limit on how long ago it expired.
		"the current certificate, expired": {
			machine: enrolled, presented: current, at: current.NotAfter.Add(time.Nanosecond),
			want: peerVerdict{kind: kindRenewalOnly, matchedRole: roleCurrent},
		},
		"the current certificate, expired years ago": {
			machine: enrolled, presented: current, at: now.AddDate(20, 0, 0),
			want: peerVerdict{kind: kindRenewalOnly, matchedRole: roleCurrent},
		},
		// Settled: a current certificate first reached after it expired.
		"the current certificate, presented for the first time after it expired": {
			machine: unconfirmed, presented: current, at: now.AddDate(1, 0, 0),
			want: peerVerdict{kind: kindRenewalOnly, matchedRole: roleCurrent, isFirstPresentation: true},
		},
		// AC-19: until the agent presents the renewed certificate, the hub
		// accepts both it and the current one.
		"the current certificate while a renewed one is pending": {
			machine: renewingMachine, presented: current, at: now, want: peerVerdict{kind: kindNormal, matchedRole: roleCurrent},
		},
		"the pending certificate": {
			machine: renewingMachine, presented: renewedCertificate, at: now,
			want: peerVerdict{kind: kindNormal, matchedRole: rolePending, isFirstPresentation: true},
		},
		// Ruled by the owner: an expired pending certificate recovers by
		// itself.
		"the pending certificate, expired": {
			machine: renewingMachine, presented: renewedCertificate, at: now.AddDate(1, 0, 0),
			want: peerVerdict{kind: kindRenewalOnly, matchedRole: rolePending, isFirstPresentation: true},
		},
		"another certificate for this machine while a renewed one is pending": {
			machine: renewingMachine, presented: issue(nil), at: now, want: peerVerdict{rejection: rejectionNotCurrent},
		},
		// Still a normal connection: a new token doesn't end the old
		// certificate before an agent enrolls with it.
		"the current certificate while a new token is out": {
			machine: reissued, presented: current, at: now, want: peerVerdict{kind: kindNormal, matchedRole: roleCurrent},
		},
		"the current certificate, presented for the first time": {
			machine: unconfirmed, presented: current, at: now,
			want: peerVerdict{kind: kindNormal, matchedRole: roleCurrent, isFirstPresentation: true},
		},
		// An interrupted enrollment: the pending agent is asked for its
		// token, which is refused as used.
		"a self-signed certificate while the certificate is unconfirmed": {
			machine: unconfirmed, presented: pending, at: now, want: peerVerdict{kind: kindEnrollment},
		},
		"a self-signed certificate once that was refused": {
			machine: unconfirmedRejected, presented: pending, at: now, want: peerVerdict{rejection: rejectionNotFromAgentCA},
		},
		"another certificate for this machine": {
			machine: enrolled, presented: issue(nil), at: now, want: peerVerdict{rejection: rejectionNotCurrent},
		},
		// AC-20: expired, and not the current one, is rejected like any
		// other.
		"another certificate for this machine, expired": {
			machine: enrolled, presented: issue(nil), at: now.AddDate(1, 0, 0), want: peerVerdict{rejection: rejectionNotCurrent},
		},
		"a certificate for another machine": {
			machine: enrolled, presented: leaf(test, hub.issueFromCA(test, "bbbbbbbbbbbbbbbbbbbbbbbbbb", newKey(test), nil)), at: now,
			want: peerVerdict{rejection: rejectionWrongMachine},
		},
		"a certificate naming two machines": {
			machine: enrolled, at: now, want: peerVerdict{rejection: rejectionWrongMachine},
			presented: issue(func(template *x509.Certificate) {
				template.URIs = append(template.URIs, machineName("bbbbbbbbbbbbbbbbbbbbbbbbbb"))
			}),
		},
		"a certificate with no URI": {
			machine: enrolled, at: now, want: peerVerdict{rejection: rejectionWrongMachine},
			presented: issue(func(template *x509.Certificate) { template.URIs = nil }),
		},
		"a certificate from the agent CA on a machine awaiting enrollment": {
			machine: awaiting, presented: issue(nil), at: now, want: peerVerdict{rejection: rejectionNotCurrent},
		},
		"a self-signed certificate on a machine awaiting enrollment": {
			machine: awaiting, presented: pending, at: now, want: peerVerdict{kind: kindEnrollment},
		},
		"a self-signed certificate once the token has expired": {
			machine: awaiting, presented: pending, at: awaiting.tokenExpiresAt, want: peerVerdict{rejection: rejectionNotFromAgentCA},
		},
		"a self-signed certificate on an enrolled machine": {
			machine: enrolled, presented: pending, at: now, want: peerVerdict{rejection: rejectionNotFromAgentCA},
		},
		"a self-signed certificate on an enrolled machine with a new token": {
			machine: reissued, presented: pending, at: now, want: peerVerdict{kind: kindEnrollment},
		},
		"another CA's certificate for this machine": {
			machine: enrolled, presented: leaf(test, otherHub.issueFromCA(test, machineID, newKey(test), nil)), at: now,
			want: peerVerdict{rejection: rejectionNotFromAgentCA},
		},
		// Not what the hub issues, so not the agent CA's as far as agents
		// go, even with its signature.
		"a certificate from the agent CA for client authentication": {
			machine: enrolled, at: now, want: peerVerdict{rejection: rejectionNotFromAgentCA},
			presented: issue(func(template *x509.Certificate) {
				template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
			}),
		},
		"the agent CA's own certificate": {
			machine: enrolled, presented: hub.agentCA.Certificate, at: now, want: peerVerdict{rejection: rejectionWrongMachine},
		},
	}
	for name, classified := range cases {
		test.Run(name, func(test *testing.T) {
			got := classifyPeer(classified.machine, hub.dialer.agentCARoots, classified.at, classified.presented)
			if got.certificate != classified.presented {
				test.Error("the verdict doesn't carry the presented certificate")
			}
			got.certificate = nil
			if got != classified.want {
				test.Errorf("verdict %+v, want %+v", got, classified.want)
			}
			// A verdict fails the handshake unless it accepted the peer.
			if accepted, failure := got.kind != kindUnverified, got.failure(); accepted == (failure != nil) {
				test.Errorf("verdict %+v fails the handshake with %v", got, failure)
			}
		})
	}
}

// AC-12, AC-14, AC-20 (settled: RPC allowlists), AC-1 of
// m1/metrics-collection for StreamMetrics, AC-1 of m1/agent-update for
// the version handshake, and m1/module-sdk (settled before tasks e and f:
// the module RPCs only with the current certificate): every RPC an agent serves is allowed only on the
// kinds of connection listed here: the version handshake on every kind
// whose certificate was accepted, the enrollment pair
// on an enrollment connection, the rest on a normal one, and on a
// renewal-only connection the renewal pair and nothing else. Nothing is
// allowed on an unverified connection, and a name must match exactly.
func TestCheckMethodAllowed(test *testing.T) {
	wantKinds := map[string]map[connectionKind]struct{}{
		versionMethod: {kindEnrollment: {}, kindNormal: {}, kindRenewalOnly: {}},
		agentprotocol.Agent_BeginEnrollment_FullMethodName:     {kindEnrollment: {}},
		agentprotocol.Agent_CompleteEnrollment_FullMethodName:  {kindEnrollment: {}},
		agentprotocol.Agent_BeginRenewal_FullMethodName:        {kindNormal: {}, kindRenewalOnly: {}},
		agentprotocol.Agent_CompleteRenewal_FullMethodName:     {kindNormal: {}, kindRenewalOnly: {}},
		agentprotocol.Agent_GetConnectionReport_FullMethodName: {kindNormal: {}},
		agentprotocol.Agent_Heartbeat_FullMethodName:           {kindNormal: {}},
		agentprotocol.Agent_StreamMetrics_FullMethodName:       {kindNormal: {}},
		agentprotocol.Agent_StartUpdate_FullMethodName:         {kindNormal: {}},
		agentprotocol.Agent_DescribeModules_FullMethodName:     {kindNormal: {}},
		agentprotocol.Agent_SetModules_FullMethodName:          {kindNormal: {}},
		agentprotocol.Agent_ExecuteCapability_FullMethodName:   {kindNormal: {}},
		agentprotocol.Agent_StreamModuleEvents_FullMethodName:  {kindNormal: {}},
	}
	kinds := []connectionKind{kindUnverified, kindEnrollment, kindNormal, kindRenewalOnly, connectionKind(99)}
	for _, fullName := range servedMethods() {
		allowedKinds, listed := wantKinds[fullName]
		if !listed {
			test.Errorf("%s isn't in this test: decide which kinds of connection may call it", fullName)
			continue
		}
		for _, kind := range kinds {
			allowError := checkMethodAllowed(kind, fullName)
			_, wantAllowed := allowedKinds[kind]
			if wantAllowed && allowError != nil {
				test.Errorf("%s on connection kind %d: %v, want allowed", fullName, kind, allowError)
			}
			if !wantAllowed && status.Code(allowError) != codes.PermissionDenied {
				test.Errorf("%s on connection kind %d: %v, want PermissionDenied", fullName, kind, allowError)
			}
		}
		for _, lookalike := range lookalikeMethods(fullName) {
			for _, kind := range kinds {
				if allowError := checkMethodAllowed(kind, lookalike); status.Code(allowError) != codes.PermissionDenied {
					test.Errorf("%q on connection kind %d: %v, want PermissionDenied", lookalike, kind, allowError)
				}
			}
		}
	}
}

// Settled: the hub's TLS certificate is self-signed with the identity key,
// for client authentication, with a validity that doesn't run out. Its key
// is the one agents pin.
func TestHubCertificateIsSelfSignedWithTheIdentityKey(test *testing.T) {
	hub := newTestHub(test)
	presented := hub.dialer.hubCertificate
	certificate := leaf(test, presented)
	if pin := agentprotocol.HubPin(certificate.RawSubjectPublicKeyInfo); pin != hub.identity.Pin {
		test.Errorf("the certificate's key has pin %s, want the identity's, %s", pin, hub.identity.Pin)
	}
	if signatureError := certificate.CheckSignature(certificate.SignatureAlgorithm, certificate.RawTBSCertificate, certificate.Signature); signatureError != nil {
		test.Errorf("the certificate isn't signed by its own key: %v", signatureError)
	}
	if len(certificate.ExtKeyUsage) != 1 || certificate.ExtKeyUsage[0] != x509.ExtKeyUsageClientAuth || certificate.IsCA {
		test.Errorf("extended key usage %v, CA %v: want client authentication only, and not a CA", certificate.ExtKeyUsage, certificate.IsCA)
	}
	if !certificate.NotBefore.Before(time.Now()) || certificate.NotAfter.Year() != 9999 {
		test.Errorf("valid %v to %v, want from the past to the year 9999", certificate.NotBefore, certificate.NotAfter)
	}
	if _, isEd25519 := presented.PrivateKey.(ed25519.PrivateKey); isEd25519 {
		test.Error("the hub certificate holds the private key itself, not the vault's signer")
	}
}

// Settled: the timeouts, the backoff bounds and the certificate lifetime
// are the spec's.
func TestTimings(test *testing.T) {
	durations := map[string][2]time.Duration{
		"connect and handshake timeout": {connectTimeout, 10 * time.Second},
		"enrollment call timeout":       {enrollmentCallTimeout, 10 * time.Second},
		"renewal call timeout":          {renewalCallTimeout, 10 * time.Second},
		"version handshake timeout":     {versionCallTimeout, 10 * time.Second},
		"initial backoff":               {initialBackoff, time.Second},
		"maximum backoff":               {maximumBackoff, 60 * time.Second},
		"agent certificate lifetime":    {agentCertificateLifetime, 30 * 24 * time.Hour},
		"heartbeat interval":            {heartbeatInterval, 15 * time.Second},
		"heartbeat timeout":             {heartbeatTimeout, 10 * time.Second},
		"connection report timeout":     {reportCallTimeout, 10 * time.Second},
	}
	for name, duration := range durations {
		if duration[0] != duration[1] {
			test.Errorf("%s = %v, want %v", name, duration[0], duration[1])
		}
	}
	dialer := newTestHub(test).dialer
	if dialer.renewalCallTimeout != renewalCallTimeout {
		test.Errorf("the dialer's renewal call timeout is %v, want %v", dialer.renewalCallTimeout, renewalCallTimeout)
	}
	if dialer.versionCallTimeout != versionCallTimeout {
		test.Errorf("the dialer's version handshake timeout is %v, want %v", dialer.versionCallTimeout, versionCallTimeout)
	}
	if maximumMissedHeartbeats != 3 {
		test.Errorf("a machine is down after %d missed heartbeats, want 3", maximumMissedHeartbeats)
	}
}
