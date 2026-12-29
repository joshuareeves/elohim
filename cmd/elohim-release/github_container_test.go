//go:build integration

package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"elohim/internal/shared/containertest"
)

const (
	// publishToken is what the job gets as GitHub's token.
	publishToken = "the-token-of-the-job"
	// accountAccess and publicAccess are the registry's own tokens, for an account and for
	// everybody.
	accountAccess, publicAccess = "for-the-account", "for-everybody"
	// releasesPerPage is small, so that a list has several pages.
	releasesPerPage = 2
)

// gitHubHosts are the names that a job that publishes connects to.
var gitHubHosts = []string{"api.github.com", "uploads.github.com", "ghcr.io"}

// gitHubRelease is a release or a draft, as GitHub's API describes it.
type gitHubRelease struct {
	ID           int           `json:"id"`
	TagName      string        `json:"tag_name"`
	Body         string        `json:"body"`
	IsDraft      bool          `json:"draft"`
	IsPrerelease bool          `json:"prerelease"`
	Assets       []gitHubAsset `json:"assets"`
	URL          string        `json:"url"`
	UploadURL    string        `json:"upload_url"`
	PageURL      string        `json:"html_url"`
}

// gitHubAsset is a file of a release.
type gitHubAsset struct {
	Name   string `json:"name"`
	Digest string `json:"digest"`
}

// standInGitHub answers as GitHub's API and its image registry do, for one repository, as far
// as publishing a release needs them. It keeps the images in a real registry, and only
// decides who may do what. What it can't show is whether GitHub really answers so; the
// comments say where each answer is from.
//
// The programs under test reach it by GitHub's own names, through the proxy proxyURL, which
// connects to nothing else.
type standInGitHub struct {
	test *testing.T
	// owner has the repository "elohim" and the images. It has capitals, as an owner on
	// GitHub can, and images have it without.
	owner     string
	images    *httputil.ReverseProxy
	proxyURL  string
	authority []byte // the certificate to trust, in PEM

	// mutex guards all below. ServeHTTP holds it for a whole request, so the stand-in answers
	// one at a time, also while it asks the registry: a test then knows after which change a
	// job lost its connection.
	mutex    sync.Mutex
	releases []gitHubRelease
	// newestRelease is the tag of the release that GitHub marks as the newest.
	newestRelease string
	// packages are the images that were uploaded at least once, with whether they are public.
	packages map[string]bool
	// areNewPackagesPublic says what a package is at first.
	areNewPackagesPublic bool
	// changes are what the jobs have changed, in order, such as "PUT agent v0.3.0".
	changes []string
	// changesUntilStop is after how many changes the job loses its connection, for good. The
	// last one is made, but the job doesn't learn of it. Negative is never.
	changesUntilStop int
	// refusals are answers in place of the real ones, by what a request begins with, such as
	// "GET ghcr.io/v2/". Each is given as often as it says.
	refusals map[string]refusal
	// everybodysImage is the name with tag that everybody gets instead of the hub's image, or
	// "".
	everybodysImage string
}

// refusal is an answer that isn't the usual one.
type refusal struct {
	status, times int
	body          string
}

// startGitHub starts a stand-in for GitHub, whose images are in the registry at
// registryAddress. The repository has no release yet, and the tag of every one. Tests that
// share a registry have owners with other names.
func startGitHub(test *testing.T, owner string, network containertest.Network, registryAddress string) *standInGitHub {
	test.Helper()
	// Not http.DefaultTransport: each httptest.Server that closes, as those of the tests beside this one
	// do, closes its connections, and can break a request that is about to get its answer.
	transport := &http.Transport{}
	test.Cleanup(transport.CloseIdleConnections)
	gitHub := &standInGitHub{
		test: test, owner: owner, packages: map[string]bool{}, refusals: map[string]refusal{}, changesUntilStop: -1,
		images: &httputil.ReverseProxy{Transport: transport, Rewrite: func(request *httputil.ProxyRequest) {
			request.SetURL(&url.URL{Scheme: "http", Host: registryAddress})
			// The registry writes addresses with this name into its answers.
			request.Out.Host = "ghcr.io"
			request.Out.Header.Set("X-Forwarded-Proto", "https")
			request.Out.Header.Del("Authorization")
		}},
	}
	server := httptest.NewUnstartedServer(gitHub)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{gitHub.makeCertificate()}, MinVersion: tls.VersionTLS12}
	// It would say that a connection was cut off, which a test does on purpose.
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	test.Cleanup(server.Close)

	listener, listenError := (&net.ListenConfig{}).Listen(test.Context(), "tcp", net.JoinHostPort(network.Gateway, "0"))
	if listenError != nil {
		test.Fatal(listenError)
	}
	proxy := &http.Server{Handler: gitHub.proxyTo(server.Listener.Addr().String()), ReadHeaderTimeout: time.Minute}
	proxyDone := make(chan struct{})
	go func() {
		defer close(proxyDone)
		// It always ends with an error, which is that it was closed.
		_ = proxy.Serve(listener)
	}()
	test.Cleanup(func() {
		if closeError := proxy.Close(); closeError != nil {
			test.Error(closeError)
		}
		<-proxyDone
	})
	gitHub.proxyURL = fmt.Sprintf("http://%s", listener.Addr())
	return gitHub
}

// repository returns the repository's name with its owner.
func (gitHub *standInGitHub) repository() string {
	return gitHub.owner + "/elohim"
}

// image returns the name of a component's image, as its path in the registry.
func (gitHub *standInGitHub) image(component string) string {
	return fmt.Sprintf("%s/elohim-%s", strings.ToLower(gitHub.owner), component)
}

// makeCertificate returns a certificate for GitHub's names, and keeps its public part as the
// authority to trust.
func (gitHub *standInGitHub) makeCertificate() tls.Certificate {
	gitHub.test.Helper()
	key, keyError := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if keyError != nil {
		gitHub.test.Fatal(keyError)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: gitHubHosts, IsCA: true, BasicConstraintsValid: true,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	encoded, createError := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if createError != nil {
		gitHub.test.Fatal(createError)
	}
	gitHub.authority = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: encoded})
	return tls.Certificate{Certificate: [][]byte{encoded}, PrivateKey: key}
}

// proxyTo returns a proxy that connects its clients to serverAddress if they ask for one of
// GitHub's names.
func (gitHub *standInGitHub) proxyTo(serverAddress string) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		// A host that doesn't parse is refused by the check below.
		host, port, _ := net.SplitHostPort(request.Host)
		if request.Method != http.MethodConnect || port != "443" || !slices.Contains(gitHubHosts, host) {
			gitHub.test.Errorf("the job wants to connect to %s %s, want only GitHub", request.Method, request.Host)
			http.Error(writer, "only GitHub", http.StatusForbidden)
			return
		}
		server, dialError := (&net.Dialer{}).DialContext(request.Context(), "tcp", serverAddress)
		if dialError != nil {
			http.Error(writer, dialError.Error(), http.StatusBadGateway)
			return
		}
		defer func() { _ = server.Close() }() // all of it was read or isn't wanted
		client, _, hijackError := http.NewResponseController(writer).Hijack()
		if hijackError != nil {
			gitHub.test.Error(hijackError)
			return
		}
		defer func() { _ = client.Close() }() // it was closed already or isn't wanted
		if _, writeError := io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n"); writeError != nil {
			return
		}
		serverDone := make(chan struct{})
		go func() {
			defer close(serverDone)
			// Either side may end the connection, at any time.
			_, _ = io.Copy(client, server)
			_ = client.Close()
		}()
		_, _ = io.Copy(server, client) // either side may end the connection, at any time
		_ = server.Close()             // nothing more is wanted from it
		<-serverDone
	}
}

// ServeHTTP answers one request at a time.
func (gitHub *standInGitHub) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	gitHub.mutex.Lock()
	defer gitHub.mutex.Unlock()
	if gitHub.changesUntilStop == 0 {
		panic(http.ErrAbortHandler) // cuts the connection off
	}
	line := fmt.Sprintf("%s %s%s", request.Method, request.Host, request.URL.RequestURI())
	for beginning, refused := range gitHub.refusals {
		if strings.HasPrefix(line, beginning) && refused.times > 0 {
			refused.times--
			gitHub.refusals[beginning] = refused
			http.Error(writer, refused.body, refused.status)
			return
		}
	}
	changesBefore := len(gitHub.changes)
	if request.Host == "ghcr.io" {
		gitHub.serveRegistry(writer, request)
	} else {
		gitHub.serveAPI(writer, request)
	}
	if gitHub.changesUntilStop > 0 && len(gitHub.changes) > changesBefore {
		gitHub.changesUntilStop--
		if gitHub.changesUntilStop == 0 {
			panic(http.ErrAbortHandler)
		}
	}
}

// refuse has requests that begin with beginning answered with refused.
func (gitHub *standInGitHub) refuse(beginning string, refused refusal) {
	gitHub.mutex.Lock()
	defer gitHub.mutex.Unlock()
	gitHub.refusals[beginning] = refused
}

// changesSoFar returns what the jobs have changed.
func (gitHub *standInGitHub) changesSoFar() []string {
	gitHub.mutex.Lock()
	defer gitHub.mutex.Unlock()
	return slices.Clone(gitHub.changes)
}

// answer sends value as JSON.
func (gitHub *standInGitHub) answer(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	if encodeError := json.NewEncoder(writer).Encode(value); encodeError != nil {
		gitHub.test.Error(encodeError)
	}
}

// deny answers as ghcr.io does to somebody who asks for a package that isn't there, or isn't
// theirs (seen on 2026-12-25).
func (gitHub *standInGitHub) deny(writer http.ResponseWriter) {
	gitHub.answer(writer, http.StatusForbidden, map[string]any{"errors": []map[string]string{{"code": "DENIED", "message": "requested access to the resource is denied"}}})
}

// serveRegistry is ghcr.io. A package begins with its first upload. An account that asks for
// one that isn't there is denied it, as others have reported of GitHub's token.
func (gitHub *standInGitHub) serveRegistry(writer http.ResponseWriter, request *http.Request) {
	_, password, isAccount := request.BasicAuth()
	if isAccount && password != publishToken {
		gitHub.test.Errorf("somebody signs in to the registry with the password %q", password)
	}
	if request.URL.Path == "/token" {
		access := publicAccess
		if isAccount {
			access = accountAccess
		}
		scope := strings.Split(request.URL.Query().Get("scope"), ":")
		if len(scope) == 3 {
			isPublic, exists := gitHub.packages[strings.TrimPrefix(scope[1], gitHub.image(""))]
			if (!isAccount && !isPublic) || (isAccount && !exists && scope[2] == "pull") {
				gitHub.deny(writer)
				return
			}
		}
		gitHub.answer(writer, http.StatusOK, map[string]string{"token": access})
		return
	}

	access, isBearer := strings.CutPrefix(request.Header.Get("Authorization"), "Bearer ")
	if !isBearer {
		writer.Header().Set("Www-Authenticate", `Bearer realm="https://ghcr.io/token",service="ghcr.io",scope="repository:user/image:pull"`)
		gitHub.answer(writer, http.StatusUnauthorized, map[string]any{"errors": []map[string]string{{"code": "UNAUTHORIZED"}}})
		return
	}
	image, isImage := strings.CutPrefix(request.URL.Path, "/v2/"+gitHub.image(""))
	if !isImage {
		if request.URL.Path != "/v2/" {
			gitHub.test.Errorf("the job asks the registry for %s", request.URL.Path)
		}
		gitHub.images.ServeHTTP(writer, request)
		return
	}
	component, _, _ := strings.Cut(image, "/")
	isReading := request.Method == http.MethodGet || request.Method == http.MethodHead
	if access != accountAccess && (!isReading || !gitHub.packages[component]) {
		gitHub.deny(writer)
		return
	}
	_, reference, isManifest := strings.Cut(image, "/manifests/")
	if isManifest && access != accountAccess && component == "hub" && gitHub.everybodysImage != "" && !strings.HasPrefix(reference, "sha256:") {
		request.URL.Path = "/v2/" + gitHub.image(strings.Replace(gitHub.everybodysImage, ":", "/manifests/", 1))
	}
	gitHub.images.ServeHTTP(writer, request)
	if isManifest && request.Method == http.MethodPut {
		if _, exists := gitHub.packages[component]; !exists {
			gitHub.packages[component] = gitHub.areNewPackagesPublic
		}
		gitHub.changes = append(gitHub.changes, fmt.Sprintf("PUT %s %.12s", component, reference))
	}
}

// serveAPI is GitHub's API: https://docs.github.com/en/rest/releases/releases and
// https://docs.github.com/en/rest/packages/packages.
func (gitHub *standInGitHub) serveAPI(writer http.ResponseWriter, request *http.Request) {
	if authorization := request.Header.Get("Authorization"); authorization != "token "+publishToken && authorization != "Bearer "+publishToken {
		gitHub.answer(writer, http.StatusUnauthorized, map[string]string{"message": "Bad credentials"})
		return
	}
	notFound := map[string]string{"message": "Not Found", "status": "404"}
	path := request.URL.Path
	if packagePath, isPackage := strings.CutPrefix(path, fmt.Sprintf("/users/%s/packages/container/elohim-", gitHub.owner)); isPackage {
		if _, exists := gitHub.packages[packagePath]; exists {
			gitHub.answer(writer, http.StatusOK, map[string]string{"name": "elohim-" + packagePath})
			return
		}
		gitHub.answer(writer, http.StatusNotFound, notFound)
		return
	}
	if path == "/graphql" {
		gitHub.serveQuery(writer, request)
		return
	}
	releasePath, isRelease := strings.CutPrefix(path, fmt.Sprintf("/repos/%s/releases", gitHub.repository()))
	if !isRelease {
		gitHub.answer(writer, http.StatusNotFound, notFound) // such as the package of an organization
		return
	}
	if releasePath == "" {
		if request.Method == http.MethodPost {
			gitHub.createDraft(writer, request)
			return
		}
		gitHub.listReleases(writer, request)
		return
	}

	parts := strings.Split(strings.TrimPrefix(releasePath, "/"), "/")
	releaseIndex := slices.IndexFunc(gitHub.releases, func(existing gitHubRelease) bool {
		if parts[0] == "tags" {
			return existing.TagName == parts[1] && !existing.IsDraft
		}
		return strconv.Itoa(existing.ID) == parts[0]
	})
	if releaseIndex < 0 {
		gitHub.answer(writer, http.StatusNotFound, notFound)
		return
	}
	existing := &gitHub.releases[releaseIndex]
	if request.Method != http.MethodGet && !existing.IsDraft {
		// Immutable releases are on, and the job has no reason to change one's text or marks.
		gitHub.test.Errorf("the job changes the published release %s: %s %s", existing.TagName, request.Method, path)
		gitHub.answer(writer, http.StatusUnprocessableEntity, map[string]string{"message": "Cannot change an immutable release"})
		return
	}
	switch request.Method {
	case http.MethodGet:
		gitHub.answer(writer, http.StatusOK, existing)
	case http.MethodPost:
		gitHub.addAsset(writer, request, existing)
	case http.MethodPatch:
		gitHub.publish(writer, request, existing)
	case http.MethodDelete:
		gitHub.changes = append(gitHub.changes, "DELETE "+existing.TagName)
		gitHub.releases = slices.Delete(gitHub.releases, releaseIndex, releaseIndex+1)
		writer.WriteHeader(http.StatusNoContent)
	}
}

// listReleases answers with one page, and names the next one.
func (gitHub *standInGitHub) listReleases(writer http.ResponseWriter, request *http.Request) {
	page, parseError := strconv.Atoi(request.URL.Query().Get("page"))
	if parseError != nil {
		page = 1 // none is given
	}
	first := min((page-1)*releasesPerPage, len(gitHub.releases))
	last := min(first+releasesPerPage, len(gitHub.releases))
	if last < len(gitHub.releases) {
		writer.Header().Set("Link", fmt.Sprintf(`<https://api.github.com/repos/%s/releases?page=%d>; rel="next"`, gitHub.repository(), page+1))
	}
	gitHub.answer(writer, http.StatusOK, append([]gitHubRelease{}, gitHub.releases[first:last]...))
}

// createDraft makes a draft, and nothing else: the job has to publish it only once it has all
// files. GitHub lets several have the same tag.
func (gitHub *standInGitHub) createDraft(writer http.ResponseWriter, request *http.Request) {
	var created gitHubRelease
	var target struct {
		Commit string `json:"target_commitish"`
	}
	body, readError := io.ReadAll(request.Body)
	if readError != nil {
		return // the client is gone
	}
	if decodeError := json.Unmarshal(body, &created); decodeError != nil {
		gitHub.test.Error(decodeError)
	}
	if decodeError := json.Unmarshal(body, &target); decodeError != nil || target.Commit != "" || !created.IsDraft {
		gitHub.test.Errorf("the job makes a release with %s, want a draft without a target (%v)", body, decodeError)
	}
	gitHub.changes = append(gitHub.changes, "CREATE "+created.TagName)
	gitHub.answer(writer, http.StatusCreated, gitHub.addRelease(created))
}

// addRelease adds a release or a draft, with an ID and addresses of its own.
func (gitHub *standInGitHub) addRelease(added gitHubRelease) gitHubRelease {
	added.ID = 1
	for _, existing := range gitHub.releases {
		added.ID = max(added.ID, existing.ID+1)
	}
	added.Assets = append([]gitHubAsset{}, added.Assets...)
	added.URL = fmt.Sprintf("https://api.github.com/repos/%s/releases/%d", gitHub.repository(), added.ID)
	added.UploadURL = fmt.Sprintf("https://uploads.github.com/repos/%s/releases/%d/assets{?name,label}", gitHub.repository(), added.ID)
	added.PageURL = fmt.Sprintf("https://github.com/%s/releases/%d", gitHub.repository(), added.ID)
	gitHub.releases = append(gitHub.releases, added)
	return added
}

func (gitHub *standInGitHub) addAsset(writer http.ResponseWriter, request *http.Request, draft *gitHubRelease) {
	content, readError := io.ReadAll(request.Body)
	if readError != nil {
		return // the client is gone
	}
	added := gitHubAsset{Name: request.URL.Query().Get("name"), Digest: digestOf(content)}
	gitHub.changes = append(gitHub.changes, "ADD "+added.Name)
	draft.Assets = append(draft.Assets, added)
	gitHub.answer(writer, http.StatusCreated, added)
}

// publish publishes a draft and marks it as the newest release if the job says so, which
// GitHub refuses for a pre-release.
func (gitHub *standInGitHub) publish(writer http.ResponseWriter, request *http.Request, draft *gitHubRelease) {
	var change struct {
		IsDraft    *bool  `json:"draft"`
		MakeLatest string `json:"make_latest"`
	}
	if decodeError := json.NewDecoder(request.Body).Decode(&change); decodeError != nil || change.IsDraft == nil || *change.IsDraft {
		gitHub.test.Errorf("the job changes the draft of %s without publishing it (%v)", draft.TagName, decodeError)
	}
	if change.MakeLatest != "false" { // "true" is GitHub's default
		if draft.IsPrerelease {
			gitHub.answer(writer, http.StatusUnprocessableEntity, map[string]string{"message": "Pre-releases cannot be latest"})
			return
		}
		gitHub.newestRelease = draft.TagName
	}
	gitHub.changes = append(gitHub.changes, "PUBLISH "+draft.TagName)
	draft.IsDraft = false
	gitHub.answer(writer, http.StatusOK, draft)
}

// serveQuery answers the two GraphQL queries of gh release: whether a tag exists, and which
// draft has one.
func (gitHub *standInGitHub) serveQuery(writer http.ResponseWriter, request *http.Request) {
	var query struct {
		Query     string
		Variables struct{ TagName string }
	}
	if decodeError := json.NewDecoder(request.Body).Decode(&query); decodeError != nil {
		gitHub.test.Error(decodeError)
	}
	repository := map[string]any{}
	switch {
	case strings.Contains(query.Query, "RepositoryFindRef"):
		repository["ref"] = map[string]string{"id": query.Variables.TagName}
	case strings.Contains(query.Query, "RepositoryReleaseByTag"):
		repository["release"] = nil
		for _, existing := range gitHub.releases {
			if existing.TagName == query.Variables.TagName {
				repository["release"] = map[string]any{"databaseId": existing.ID, "isDraft": existing.IsDraft}
			}
		}
	default:
		gitHub.test.Errorf("the job sends the query %s", query.Query)
	}
	gitHub.answer(writer, http.StatusOK, map[string]any{"data": map[string]any{"repository": repository}})
}

// imageTag returns the digest that a tag of a component's image has in the registry, or "" if
// there is none.
func (gitHub *standInGitHub) imageTag(component, tag string) string {
	gitHub.test.Helper()
	request := httptest.NewRequestWithContext(gitHub.test.Context(), http.MethodGet, fmt.Sprintf("/v2/%s/manifests/%s", gitHub.image(component), tag), http.NoBody)
	request.Header.Set("Accept", "application/vnd.oci.image.index.v1+json")
	recorder := httptest.NewRecorder()
	gitHub.images.ServeHTTP(recorder, request)
	if recorder.Code == http.StatusNotFound {
		return ""
	}
	if recorder.Code != http.StatusOK {
		gitHub.test.Fatalf("the registry answers %d: %s", recorder.Code, recorder.Body)
	}
	return digestOf(recorder.Body.Bytes())
}

// digestOf returns a file's digest as GitHub and registries write it.
func digestOf(content []byte) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256(content))
}
