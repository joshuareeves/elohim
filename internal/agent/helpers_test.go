package agent

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"io"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"elohim/internal/agent/modules"
	"elohim/internal/shared/agentprotocol"
)

// testTimeout bounds every wait in these tests.
const testTimeout = 20 * time.Second

// fileModeOnThisSystem returns the mode that Go reports for a file that was
// given mode. Windows has no modes: for every file that isn't read-only, as none
// of the agent's may be, Go makes up the same one.
func fileModeOnThisSystem(mode fs.FileMode) fs.FileMode {
	if runtime.GOOS == "windows" {
		return 0o666
	}
	return mode
}

// unenrolledStateDirectory returns the path of a state folder before the first
// enrollment: a missing one, except on Windows, where only the installer may
// create it (checkStateFolderExists).
func unenrolledStateDirectory(test *testing.T) string {
	test.Helper()
	stateDirectory := filepath.Join(test.TempDir(), "nested", "state")
	if runtime.GOOS == "windows" {
		if createError := os.MkdirAll(stateDirectory, 0o700); createError != nil {
			test.Fatal(createError)
		}
	}
	return stateDirectory
}

// newToken returns a random token and its text form, as the hub would show
// it.
func newToken(test *testing.T) (Token, string) {
	test.Helper()
	token := make([]byte, tokenBytes)
	if _, randomError := rand.Read(token); randomError != nil {
		test.Fatal(randomError)
	}
	return token, hex.EncodeToString(token)
}

func newKey(test *testing.T) ed25519.PrivateKey {
	test.Helper()
	_, privateKey, generateError := ed25519.GenerateKey(rand.Reader)
	if generateError != nil {
		test.Fatal(generateError)
	}
	return privateKey
}

// signCertificate returns a certificate for subjectKey signed by issuerKey:
// self-signed when issuer is nil, and otherwise issued by issuer.
func signCertificate(
	test *testing.T, commonName string, subjectKey ed25519.PrivateKey, issuer *x509.Certificate, issuerKey ed25519.PrivateKey, isCA bool,
) *x509.Certificate {
	test.Helper()
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  isCA,
		BasicConstraintsValid: isCA,
	}
	if isCA {
		template.KeyUsage = x509.KeyUsageCertSign
	}
	if issuer == nil {
		issuer = template
	}
	encoded, createError := x509.CreateCertificate(rand.Reader, template, issuer, subjectKey.Public(), issuerKey)
	if createError != nil {
		test.Fatal(createError)
	}
	certificate, parseError := x509.ParseCertificate(encoded)
	if parseError != nil {
		test.Fatal(parseError)
	}
	return certificate
}

// testHub is a hub identity: its key, the self-signed certificate it
// presents, and the pin agents are given.
type testHub struct {
	privateKey  ed25519.PrivateKey
	certificate *x509.Certificate
	pin         string
}

func newTestHub(test *testing.T) testHub {
	test.Helper()
	privateKey := newKey(test)
	certificate := signCertificate(test, "hub", privateKey, nil, privateKey, false)
	return testHub{privateKey: privateKey, certificate: certificate, pin: agentprotocol.HubPin(certificate.RawSubjectPublicKeyInfo)}
}

// presented is what the hub presents in a handshake.
func (hub testHub) presented() *tls.Certificate {
	return &tls.Certificate{Certificate: [][]byte{hub.certificate.Raw}, PrivateKey: hub.privateKey}
}

// testAgentCA is an agent CA, as the hub would hold it.
type testAgentCA struct {
	privateKey  ed25519.PrivateKey
	certificate *x509.Certificate
}

func newTestAgentCA(test *testing.T) testAgentCA {
	test.Helper()
	privateKey := newKey(test)
	return testAgentCA{privateKey: privateKey, certificate: signCertificate(test, "agent CA", privateKey, nil, privateKey, true)}
}

// fixedHostname stands in for os.Hostname.
func fixedHostname(hostname string) func() (string, error) {
	return func() (string, error) { return hostname, nil }
}

// testMachineDetails is what the agents of these tests report about their
// machine: a fixture, never read from the machine the tests run on.
func testMachineDetails() MachineDetails {
	return MachineDetails{
		OSVersion: "13", OSID: "debian", Hostname: "test-machine", HardwareModel: "Raspberry Pi 5 Model B Rev 1.0",
		CPUModel: "Cortex-A76", CPUCoreCount: 4,
	}
}

// pendingState returns a pending enrollment against hubPin with a new key
// and token.
func pendingState(test *testing.T, hubPin string) State {
	test.Helper()
	token, _ := newToken(test)
	return State{HubPin: hubPin, PrivateKey: newKey(test), Token: token}
}

// enrolledState returns an enrolled agent pinned to hubPin, with a new key
// and a certificate for it from a new agent CA.
func enrolledState(test *testing.T, hubPin string) State {
	test.Helper()
	agentCA := newTestAgentCA(test)
	privateKey := newKey(test)
	certificate := signCertificate(test, "agent", privateKey, agentCA.certificate, agentCA.privateKey, false)
	return State{HubPin: hubPin, PrivateKey: privateKey, Certificate: certificate}
}

// wantNoSecret fails the test if text contains the token, as text or as raw
// bytes.
func wantNoSecret(test *testing.T, where, text string, token Token) {
	test.Helper()
	tokenText := hex.EncodeToString(token)
	if strings.Contains(strings.ToLower(text), tokenText) || strings.Contains(text, string(token)) {
		test.Errorf("%s contains the token: %s", where, text)
	}
	if strings.Contains(text, base64.StdEncoding.EncodeToString(token)[:16]) {
		test.Errorf("%s contains the token in base64: %s", where, text)
	}
	// A prefix is as bad as the whole: a quoted fragment must not appear
	// either.
	if strings.Contains(strings.ToLower(text), tokenText[:16]) {
		test.Errorf("%s contains the start of the token: %s", where, text)
	}
}

// synchronizedBuffer is a bytes.Buffer that a logger in another goroutine
// can write to while the test reads it.
type synchronizedBuffer struct {
	mutex   sync.Mutex // guards written
	written bytes.Buffer
}

func (buffer *synchronizedBuffer) Write(content []byte) (int, error) {
	buffer.mutex.Lock()
	defer buffer.mutex.Unlock()
	return buffer.written.Write(content)
}

func (buffer *synchronizedBuffer) String() string {
	buffer.mutex.Lock()
	defer buffer.mutex.Unlock()
	return buffer.written.String()
}

var _ io.Writer = (*synchronizedBuffer)(nil)

// noModules returns a module host with no modules, closed when the test ends.
func noModules(test *testing.T) *modules.Host {
	test.Helper()
	host := modules.New(context.Background(), nil, time.Now, discardLogger())
	test.Cleanup(host.Close)
	return host
}
