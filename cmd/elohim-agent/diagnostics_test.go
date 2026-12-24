package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"elohim/extensions/agent/diagnostics"
	"elohim/internal/agent"
	"elohim/internal/shared/agentprotocol"
)

// Tests for spec m1/module-sdk, AC 14: the diagnostics module built into the
// agent. They start the agent's own executable, this test binary, which works
// differently on Windows: GitHub's Windows machine runs them there
// (tools/test-windows.sh).

// newStateDirectory returns a state folder with a short path, removed as the
// test ends: test.TempDir's, named after the test, could make a socket's path
// in it too long.
func newStateDirectory(test *testing.T) string {
	test.Helper()
	stateDirectory, folderError := os.MkdirTemp("", "agent-state")
	if folderError != nil {
		test.Fatal(folderError)
	}
	test.Cleanup(func() {
		if removeError := os.RemoveAll(stateDirectory); removeError != nil {
			test.Error(removeError)
		}
	})
	return stateDirectory
}

// AC-14 (settled: self_test; review: the modules get the state folder): the
// built-in diagnostics' self-test starts the agent's own executable with the
// module command, and succeeds, leaving nothing in the state folder. Without
// a state folder, as in a module process, it fails at its start.
func TestBuiltInDiagnosticsSelfTestStartsTheAgent(test *testing.T) {
	stateDirectory := newStateDirectory(test)
	for folder, want := range map[string]string{stateDirectory: `"succeeded":true`, "": `"succeeded":false,"stage":"start"`} {
		constructor, isBuiltIn := builtInModules(folder)[diagnostics.ModuleID]
		if !isBuiltIn {
			test.Fatal("diagnostics isn't a built-in module")
		}
		output, selfTestError := constructor().Execute(test.Context(), diagnostics.CapabilitySelfTest, json.RawMessage(`{}`))
		if selfTestError != nil || !strings.Contains(string(output), want) {
			test.Errorf("self_test with the state folder %q = %s, %v; want %s", folder, output, selfTestError, want)
		}
	}
	if entries, readError := os.ReadDir(stateDirectory); readError != nil || len(entries) != 0 {
		test.Errorf("the state folder holds %v (%v) after the self-test", entries, readError)
	}
}

// AC-14 (review: the whole way): a running agent, started by the run command,
// offers diagnostics to its hub and, once the hub enables it, runs its
// self-test, which succeeds with its socket in the agent's state folder.
func TestBuiltInDiagnosticsReachTheHubFromARunningAgent(test *testing.T) {
	stateDirectory := newStateDirectory(test)
	client := startEnrolledAgent(test, stateDirectory)
	callContext, cancelCalls := context.WithTimeout(test.Context(), time.Minute)
	defer cancelCalls()

	stream, describeError := client.DescribeModules(callContext, &agentprotocol.DescribeModulesRequest{})
	if describeError != nil {
		test.Fatal(describeError)
	}
	described, receiveError := stream.Recv()
	if receiveError != nil {
		test.Fatalf("the agent described no module: %v", receiveError)
	}
	if described.GetId() != diagnostics.ModuleID || !described.GetAvailable() {
		test.Errorf("described %v, want diagnostics, available", described)
	}
	if more, endError := stream.Recv(); !errors.Is(endError, io.EOF) {
		test.Errorf("after diagnostics came %v, %v; want the end", more, endError)
	}

	enabled, setError := client.SetModules(callContext, &agentprotocol.SetModulesRequest{
		Modules: []*agentprotocol.ModuleSetting{{Id: diagnostics.ModuleID, Config: []byte(`{}`), Revision: 1}},
	})
	if setError != nil {
		test.Fatal(setError)
	}
	if statuses := enabled.GetModules(); len(statuses) != 1 || statuses[0].GetState() != agentprotocol.ModuleState_MODULE_STATE_RUNNING {
		test.Fatalf("enabled, the modules are %v; want diagnostics running", statuses)
	}

	sawSocketFolder := watchForSocketFolder(stateDirectory)
	answer, executeError := client.ExecuteCapability(callContext, &agentprotocol.ExecuteCapabilityRequest{
		Module: diagnostics.ModuleID, Capability: diagnostics.CapabilitySelfTest, Input: []byte(`{}`),
	})
	hasSocketFolder := sawSocketFolder()
	if executeError != nil || !strings.Contains(string(answer.GetOutput()), `"succeeded":true`) {
		test.Errorf("self_test = %v, %v; want it to succeed", answer, executeError)
	}
	if !hasSocketFolder {
		test.Error("during the self-test, the state folder held no folder for its socket")
	}
}

// watchForSocketFolder looks in stateDirectory for the folder go-plugin makes
// for a module's socket, until the function it returns is called, which
// reports whether it was ever there.
func watchForSocketFolder(stateDirectory string) (stop func() bool) {
	stopSignal := make(chan struct{})
	seen := make(chan bool, 1)
	go func() {
		wasSeen := false
		for {
			// The pattern is valid, so Glob never fails.
			folders, _ := filepath.Glob(filepath.Join(stateDirectory, "plugin-dir*"))
			wasSeen = wasSeen || len(folders) > 0
			select {
			case <-stopSignal:
				seen <- wasSeen
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	return func() bool {
		close(stopSignal)
		return <-seen
	}
}

// startEnrolledAgent runs the run command, with the real built-in modules, as
// an agent already enrolled, and returns its hub's connection to it. The agent
// is stopped as the test ends.
func startEnrolledAgent(test *testing.T, stateDirectory string) agentprotocol.AgentClient {
	test.Helper()
	hubKey, hubCertificate := newSelfSignedCertificate(test)
	agentKey, agentCertificate := newSelfSignedCertificate(test)
	saveError := agent.SaveState(stateDirectory, agent.State{
		HubPin: agentprotocol.HubPin(hubCertificate.RawSubjectPublicKeyInfo), PrivateKey: agentKey, Certificate: agentCertificate,
	})
	if saveError != nil {
		test.Fatal(saveError)
	}

	address := freeLoopbackAddress(test)
	// An empty host root, so that no metrics are read from the machine the
	// tests run on (Windows has no host root: there they are).
	arguments := []string{"--state-dir", stateDirectory, "--listen", address, "--host-root", test.TempDir()}
	runContext, stopAgent := context.WithCancel(context.Background())
	listening := make(chan struct{})
	exited := make(chan int, 1)
	go func() {
		exited <- runAgent(runContext, arguments, func(string) string { return "" }, slog.New(slog.DiscardHandler), &bytes.Buffer{},
			builtInModules, func() { close(listening) })
	}()
	select {
	case <-listening:
	case exitCode := <-exited:
		stopAgent()
		test.Fatalf("the agent exited with %d before it listened", exitCode)
	}
	test.Cleanup(func() {
		stopAgent()
		if exitCode := <-exited; exitCode != 0 {
			test.Errorf("the agent exited with %d, want 0", exitCode)
		}
	})

	tlsConfig, configError := agentprotocol.HubTLSConfig(
		func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			return &tls.Certificate{Certificate: [][]byte{hubCertificate.Raw}, PrivateKey: hubKey}, nil
		},
		func(tls.ConnectionState) error { return nil }, // the test's own agent, whoever it says it is
	)
	if configError != nil {
		test.Fatal(configError)
	}
	connection, dialError := grpc.NewClient(address,
		append([]grpc.DialOption{grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig))}, agentprotocol.HubDialOptions()...)...)
	if dialError != nil {
		test.Fatal(dialError)
	}
	test.Cleanup(func() {
		if closeError := connection.Close(); closeError != nil {
			test.Error(closeError)
		}
	})
	return agentprotocol.NewAgentClient(connection)
}

// newSelfSignedCertificate returns a new key and a certificate for it.
func newSelfSignedCertificate(test *testing.T) (ed25519.PrivateKey, *x509.Certificate) {
	test.Helper()
	_, privateKey, generateError := ed25519.GenerateKey(rand.Reader)
	if generateError != nil {
		test.Fatal(generateError)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	encoded, createError := x509.CreateCertificate(rand.Reader, template, template, privateKey.Public(), privateKey)
	if createError != nil {
		test.Fatal(createError)
	}
	certificate, parseError := x509.ParseCertificate(encoded)
	if parseError != nil {
		test.Fatal(parseError)
	}
	return privateKey, certificate
}
