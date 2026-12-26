//go:build integration && releasecheck

package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"elohim/internal/shared/containertest"
	"elohim/internal/shared/release"
	"elohim/internal/shared/release/releasetest"
)

// The trials of TestPublishedRelease's checks: with a release of the test's in place of one on
// GitHub, and with a release of others on GitHub. That the checks accept a release on GitHub is
// for task published-release-check itself to show.

// standInVersion is a pre-release, as its page says.
const standInVersion = "0.3.0-alpha.1"

// startStandInRelease builds the release with a key of the test's, uploads its images to a
// registry of the test's, and serves its files and its page as GitHub does, until stopServer is
// called.
func startStandInRelease(test *testing.T) (published publication, stopServer func()) {
	test.Helper()
	network := containertest.NewNetwork(test)
	registryAddress := containertest.StartRegistry(test, network)
	builder := containertest.StartDockerHost(test, network, registryAddress, containertest.ContainerdStore)
	files, page := map[string][]byte{}, releasePage{IsPrerelease: true, IsImmutable: true}
	handler := http.NewServeMux()
	server := httptest.NewUnstartedServer(handler)
	listener, listenError := (&net.ListenConfig{}).Listen(test.Context(), "tcp", net.JoinHostPort(network.Gateway, "0"))
	if listenError != nil {
		test.Fatal(listenError)
	}
	if closeError := server.Listener.Close(); closeError != nil { // the one at 127.0.0.1
		test.Error(closeError)
	}
	server.Listener = listener
	test.Cleanup(server.Close)
	certificate, authority := makeServerCertificate(test, network.Gateway)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
	builder.MustRun(test, "mkdir", "-p", certificatesFolder+"/etc/ssl/certs")
	builder.WriteFile(test, certificatesFolder+"/etc/ssl/certs/ca-certificates.crt", string(authority))

	signer := releasetest.NewSigner(test)
	trustTestKey(test, signer)
	serverURL := fmt.Sprintf("https://%s", listener.Addr())
	folder := buildRelease(test, builder, registryAddress, standInVersion, "--server", serverURL)
	hubReleases{registryAddress: registryAddress, builder: builder}.upload(test, folder, standInVersion)
	for _, name := range publishedFileNames {
		page.Assets = append(page.Assets, releasePageAsset{name})
		switch {
		case name == "manifest.json.minisig":
			files[name] = signer.Sign(files["manifest.json"]) // it comes before its signature
		case strings.HasPrefix(name, "elohim-agent-"):
			files[name] = []byte(readReleaseFile(test, folder, "binaries/"+name))
		default:
			files[name] = []byte(readReleaseFile(test, folder, name))
		}
	}

	filesPath := fmt.Sprintf("/%s/releases/download", releaseRepository)
	handler.HandleFunc(fmt.Sprintf("GET /tags/v%s", standInVersion), func(writer http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(writer).Encode(page) // the client sees a cut answer
	})
	handler.HandleFunc(fmt.Sprintf("GET %s/v%s/{name}", filesPath, standInVersion), func(writer http.ResponseWriter, request *http.Request) {
		_, _ = writer.Write(files[request.PathValue("name")]) // the client sees a cut answer
	})
	server.StartTLS()
	authorities := x509.NewCertPool()
	authorities.AppendCertsFromPEM(authority)
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: authorities, MinVersion: tls.VersionTLS12}}
	test.Cleanup(transport.CloseIdleConnections)
	return publication{
		version: standInVersion, pagesURL: serverURL + "/tags", filesURL: serverURL + filesPath, imagePrefix: fmt.Sprintf("%s/%s", registryAddress, releaseImageOwner),
		client: &http.Client{Transport: transport, Timeout: time.Minute}, trustedKeys: signer.TrustedKeyFile(),
		network: network, insecureRegistry: registryAddress, tools: builder, skopeoOptions: []string{"--src-tls-verify=false"}, files: map[string][]byte{},
	}, server.Close
}

// trustTestKey lets the programs that the test builds from now on trust signer's releases and
// no others. The file with the real keys isn't touched.
func trustTestKey(test *testing.T, signer releasetest.Signer) {
	test.Helper()
	trustedKeysPath, pathError := filepath.Abs("../../internal/shared/release/trusted-keys.json")
	if pathError != nil {
		test.Fatal(pathError)
	}
	folder := test.TempDir()
	testKeysPath, overlayPath := filepath.Join(folder, "trusted-keys.json"), filepath.Join(folder, "overlay.json")
	overlay := jsonBody(map[string]any{"Replace": map[string]string{trustedKeysPath: testKeysPath}})
	if writeError := os.WriteFile(testKeysPath, signer.TrustedKeyFile(), 0o600); writeError != nil {
		test.Fatal(writeError)
	}
	if writeError := os.WriteFile(overlayPath, []byte(overlay), 0o600); writeError != nil {
		test.Fatal(writeError)
	}
	test.Setenv("GOFLAGS", "-overlay="+overlayPath)
}

// makeServerCertificate returns a certificate for a server at address, and its public part as
// the authority to trust.
func makeServerCertificate(test *testing.T, address string) (certificate tls.Certificate, authority []byte) {
	test.Helper()
	key, keyError := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if keyError != nil {
		test.Fatal(keyError)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), IPAddresses: []net.IP{net.ParseIP(address)}, IsCA: true, BasicConstraintsValid: true,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	encoded, createError := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if createError != nil {
		test.Fatal(createError)
	}
	return tls.Certificate{Certificate: [][]byte{encoded}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: encoded})
}

// TestReleaseCheckOnStandIn makes all checks of TestPublishedRelease on the stand-in, and then
// on something wrong, which they have to report.
func TestReleaseCheckOnStandIn(test *testing.T) {
	published, stopServer := startStandInRelease(test)
	host, agentHost, machineID := published.check(test)

	// An image for one platform only, under a version of its own.
	const singleVersion = "0.3.0-single"
	hubImage := fmt.Sprintf("docker://%s:v", published.image(release.ComponentHub))
	published.tools.MustRun(test, "skopeo", "copy", "--src-tls-verify=false", "--dest-tls-verify=false", "--override-arch", "amd64", hubImage+standInVersion, hubImage+singleVersion)
	addLine := func(name string) func(*publication) {
		return func(changed *publication) { changed.files[name] = append(changed.files[name], "\n"...) }
	}
	trustOtherKey := func(changed *publication) { changed.trustedKeys = releasetest.NewSigner(test).TrustedKeyFile() }
	setVersion := func(changedVersion string) func(*publication) {
		return func(changed *publication) { changed.version = changedVersion }
	}
	listOtherAgentImage := func(changed *publication) {
		agentDigest, hubDigest := changed.manifestDigest(release.ComponentAgent), changed.manifestDigest(release.ComponentHub)
		changed.files["manifest.json"] = bytes.ReplaceAll(changed.files["manifest.json"], []byte(agentDigest), []byte(hubDigest))
	}
	agentComposeFile := agentHost.mustRun(test, "cat compose.yaml")
	checkAgentComposeFile := func(changed publication, _ *testing.T) (finding string, checkError error) {
		return "", changed.checkAgentComposeFile(agentComposeFile)
	}
	checkAgent := func(changed publication, test *testing.T) (finding string, checkError error) {
		return "", changed.checkAgent(test, host, machineID)
	}
	for _, testCase := range []struct {
		name      string
		change    func(changed *publication)
		check     func(publication, *testing.T) (string, error)
		wantError string
	}{
		{"2. a changed manifest, with minisign", addLine("manifest.json"), publication.checkWithMinisign, "Signature verification failed"},
		{"2. a changed manifest, with our code", addLine("manifest.json"), publication.checkWithVerify, release.ErrSignatureInvalid.Error()},
		{"2. a key that isn't trusted, with minisign", trustOtherKey, publication.checkWithMinisign, "valid for none of the 1 keys"},
		{"2. a key that isn't trusted, with our code", trustOtherKey, publication.checkWithVerify, release.ErrUnknownKeyID.Error()},
		{"2. another version", setVersion("0.3.1"), publication.checkWithVerify, "is that of the version " + standInVersion},
		{"3. a changed program", addLine("elohim-agent-windows-amd64.exe"), publication.checkPrograms, "elohim-agent-windows-amd64.exe has the SHA-256"},
		{"4. an image that isn't the manifest's", setVersion(singleVersion), publication.checkHubImage, "and the manifest lists"},
		{"4. an image for one platform", setVersion(singleVersion), publication.checkHubImage, `is for "", want`},
		{"5. a changed compose.yaml", addLine("compose.yaml"), publication.checkComposeFile, "it isn't deploy/compose.yaml"},
		{"6. an agent's compose.yaml without the manifest's image", listOtherAgentImage, checkAgentComposeFile, "its compose.yaml doesn't have the image"},
		{"6. an agent that is up, of another version", setVersion("0.3.1"), checkAgent, `"state":"up"`},
	} {
		changed := published
		changed.files = maps.Clone(published.files)
		testCase.change(&changed)
		_, checkError := testCase.check(changed, test)
		wantWrong(test, testCase.name, checkError, testCase.wantError)
	}

	agentHost.mustRun(test, "docker compose stop")
	waitUntilWrong(test, "6. an agent that has stopped", func() error { return published.checkAgent(test, host, machineID) }, `"state":"down"`)

	stopServer()
	otherHost, _ := published.startHub(test)
	waitUntilWrong(test, "5. a hub without its manifest", func() error { return published.checkHubRelease(test, otherHost) }, `"reason":"unreachable"`)
	wantWrong(test, "5. a hub that never verifies its release", waitUntilRight(0, func() error { return published.checkHubRelease(test, otherHost) }), "after 0s, the hub says")
	otherHost.send(test, http.MethodPatch, settingsPath, jsonBody(map[string]any{"releaseFilesUrl": releaseFilesURL}), http.StatusOK)
	wantWrong(test, "5. a hub with another address", published.checkHubSettings(test, otherHost), "the hub has the settings")
}

// TestReleaseCheckOnReleaseOfOthers makes the checks that read GitHub on a release that isn't
// one of ours: traefik/whoami is a small program whose releases are public.
func TestReleaseCheckOnReleaseOfOthers(test *testing.T) {
	whoami := newGitHubRelease(test, "1.11.0", "traefik/whoami")
	page, pageError := whoami.fetchPage(test)
	if pageError != nil {
		test.Fatal(pageError)
	}
	wantWrong(test, "1. another page", page.check("1.11.0-alpha.1"), "it has the files", "it's marked as a pre-release: false, want true", "it's marked as immutable: false")
	_, filesError := whoami.downloadFiles(test)
	wantWrong(test, "1. a file that isn't there", filesError, "compose.yaml answers 404")
	_, imageError := whoami.checkAgentImage(test)
	wantWrong(test, "4. an image that isn't there", imageError, "can't be fetched without an account")
}

// waitUntilWrong waits until a check reports an error that has wantPart.
func waitUntilWrong(test *testing.T, name string, check func() error, wantPart string) {
	test.Helper()
	var checkError error
	containertest.WaitUntil(test, containedStartTimeout, name+" to be reported", func() (progress string, isMet bool) {
		checkError = check()
		return fmt.Sprint(checkError), checkError != nil && strings.Contains(checkError.Error(), wantPart)
	})
	test.Logf("ok: reported as wrong: %s: %v", name, checkError)
}

// wantWrong fails the test unless a check has reported an error that has all wantParts.
func wantWrong(test *testing.T, name string, checkError error, wantParts ...string) {
	test.Helper()
	for _, wantPart := range wantParts {
		if checkError == nil || !strings.Contains(checkError.Error(), wantPart) {
			test.Errorf("%s: the check reports %v, want an error with %q", name, checkError, wantPart)
			return
		}
	}
	test.Logf("ok: reported as wrong: %s: %v", name, checkError)
}
