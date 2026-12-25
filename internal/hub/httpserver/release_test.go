package httpserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/hubrelease"
	"elohim/internal/hub/settings"
	"elohim/internal/shared/release"
	"elohim/internal/shared/release/releasetest"
)

// Tests for spec m1/release-manifest; AC numbers refer to it.

var storedFetchTime = time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)

// releaseAPI returns the operations with a release fetcher from
// loadedFetcher.
func releaseAPI(test *testing.T, buildVersion string, signer releasetest.Signer, manifestFile, signatureFile []byte) operations {
	test.Helper()
	mainDatabase, auditDatabase := migratedDatabases(test)
	auditLog := audit.New(auditDatabase)
	return operations{release: loadedFetcher(test, mainDatabase, auditLog, buildVersion, signer, manifestFile, signatureFile)}
}

// loadedFetcher returns a release fetcher for buildVersion that has loaded
// manifestFile and signatureFile from storage, as a restarted hub does; with
// no manifest file, nothing is stored. It never fetches: Run isn't called.
func loadedFetcher(
	test *testing.T, mainDatabase *sql.DB, auditLog *audit.Log, buildVersion string, signer releasetest.Signer, manifestFile, signatureFile []byte,
) *hubrelease.Fetcher {
	test.Helper()
	if manifestFile != nil {
		_, insertError := mainDatabase.ExecContext(context.Background(),
			"INSERT INTO releases (version, manifest, signature, key_id, fetched_at) VALUES ('0.3.0', ?, ?, 'stored', ?)",
			manifestFile, signatureFile, storedFetchTime.UnixMilli())
		if insertError != nil {
			test.Fatal(insertError)
		}
	}
	fetcher := hubrelease.New(hubrelease.Config{
		MainDatabase: mainDatabase, AuditLog: auditLog, Settings: settings.NewStore(mainDatabase, auditLog, settings.Addresses{}, nil),
		BuildVersion: buildVersion, TrustedKeys: []release.TrustedKey{signer.TrustedKey(test)},
		HTTPClient: &http.Client{}, Now: time.Now, Logger: slog.New(slog.DiscardHandler),
	})
	if loadError := fetcher.LoadStored(context.Background()); loadError != nil {
		test.Fatal(loadError)
	}
	return fetcher
}

// getRelease returns the release status body, checking it's a 200 JSON
// response.
func getRelease(test *testing.T, api operations) string {
	test.Helper()
	response, _ := serve(api, newRequest(http.MethodGet, "/api/v1/release", nil))
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/json" {
		test.Fatalf("status %d, Content-Type %q, want 200 application/json (body %s)",
			response.Code, response.Header().Get("Content-Type"), response.Body.String())
	}
	return strings.TrimSpace(response.Body.String())
}

// AC-10: a development build reports none, with its reason and version, and
// an empty artifact list.
func TestGetReleaseOfADevelopmentBuild(test *testing.T) {
	api := releaseAPI(test, "dev", releasetest.NewSigner(test), nil, nil)
	want := `{"artifacts":[],"reason":"developmentBuild","status":"none","version":"dev"}`
	if body := getRelease(test, api); body != want {
		test.Errorf("body %s, want %s", body, want)
	}
}

// AC-10: a verified release reports the fetcher's version, when it was fetched and each artifact's
// component, kind, OS/architecture and SHA-256 or digest, and nothing else:
// no file name, protocol major or entry of a kind the hub doesn't know.
func TestGetReleaseOfAVerifiedRelease(test *testing.T) {
	signer := releasetest.NewSigner(test)
	manifest, parseError := release.ParseManifest(releasetest.Manifest(test, "0.3.0"))
	if parseError != nil {
		test.Fatal(parseError)
	}
	manifest.Artifacts = append(manifest.Artifacts,
		release.Artifact{Component: release.ComponentAgent, Kind: "sbom"},
		release.Artifact{Component: "cli", Kind: release.KindImage, Digest: "sha256:" + strings.Repeat("f", 64)})
	manifestFile, encodeError := manifest.Encode()
	if encodeError != nil {
		test.Fatal(encodeError)
	}
	api := releaseAPI(test, "v0.3.0", signer, manifestFile, signer.Sign(manifestFile))

	body := getRelease(test, api)
	var status struct {
		Status    string            `json:"status"`
		Version   string            `json:"version"`
		FetchedAt int64             `json:"fetchedAt"`
		Artifacts []json.RawMessage `json:"artifacts"`
	}
	if decodeError := json.Unmarshal([]byte(body), &status); decodeError != nil {
		test.Fatal(decodeError)
	}
	// The version is the one the fetcher was built with, not the test
	// binary's ("dev").
	if status.Status != "verified" || status.Version != "v0.3.0" || status.FetchedAt != storedFetchTime.UnixMilli() ||
		strings.Contains(body, `"reason"`) {
		test.Errorf("body %s, want verified at version v0.3.0, fetched at %d, with no reason", body, storedFetchTime.UnixMilli())
	}
	wantArtifacts := []string{
		`{"architecture":"amd64","component":"agent","kind":"binary","os":"linux","sha256":"` + strings.Repeat("a", 64) + `"}`,
		`{"architecture":"arm64","component":"agent","kind":"binary","os":"linux","sha256":"` + strings.Repeat("b", 64) + `"}`,
		`{"architecture":"amd64","component":"agent","kind":"binary","os":"windows","sha256":"` + strings.Repeat("c", 64) + `"}`,
		`{"component":"agent","digest":"sha256:` + strings.Repeat("d", 64) + `","kind":"image"}`,
		`{"component":"hub","digest":"sha256:` + strings.Repeat("e", 64) + `","kind":"image"}`,
	}
	gotArtifacts := make([]string, 0, len(status.Artifacts))
	for _, artifact := range status.Artifacts {
		gotArtifacts = append(gotArtifacts, string(artifact))
	}
	if strings.Join(gotArtifacts, "\n") != strings.Join(wantArtifacts, "\n") {
		test.Errorf("artifacts\n%s\nwant\n%s", strings.Join(gotArtifacts, "\n"), strings.Join(wantArtifacts, "\n"))
	}
}

// AC-10: a failure reports its fixed reason code only, never error text.
func TestGetReleaseOfAFailedRelease(test *testing.T) {
	signer := releasetest.NewSigner(test)
	manifestFile := releasetest.Manifest(test, "0.3.0")
	forged := releasetest.NewSigner(test).Sign(manifestFile)
	api := releaseAPI(test, "v0.3.0", signer, manifestFile, forged)

	want := `{"artifacts":[],"reason":"signature","status":"failed","version":"v0.3.0"}`
	if body := getRelease(test, api); body != want {
		test.Errorf("body %s, want %s", body, want)
	}
}
