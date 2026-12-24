//go:build integration

package main

import (
	"archive/tar"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"elohim/internal/shared/containertest"
)

func hubDockerfile(test *testing.T) string {
	test.Helper()
	dockerfile, readError := os.ReadFile("../../deploy/hub.Dockerfile")
	if readError != nil {
		test.Fatal(readError)
	}
	return string(dockerfile)
}

// imageEntry is a file or a folder in an image.
type imageEntry struct {
	mode    int64
	ownerID int
	groupID int
	content string
}

// readImage returns what is in the archive of an image, by path.
func readImage(test *testing.T, archivePath string) map[string]imageEntry {
	test.Helper()
	archive, openError := os.Open(filepath.Clean(archivePath))
	if openError != nil {
		test.Fatal(openError)
	}
	defer func() { _ = archive.Close() }() // it was only read
	entries := map[string]imageEntry{}
	for reader := tar.NewReader(archive); ; {
		header, headerError := reader.Next()
		if errors.Is(headerError, io.EOF) {
			return entries
		}
		if headerError != nil {
			test.Fatal(headerError)
		}
		content, readError := io.ReadAll(reader)
		if readError != nil {
			test.Fatal(readError)
		}
		entries[header.Name] = imageEntry{mode: header.Mode, ownerID: header.Uid, groupID: header.Gid, content: string(content)}
	}
}

// parentFolderPattern matches the folders that the image has only for what is in them.
var parentFolderPattern = regexp.MustCompile(`^(etc/(ssl/(certs/)?)?|usr/(local/(bin/)?)?|var/(lib/)?)$`)

// AC-5 of m2/hub-image: for both architectures the image has the program that was built for
// it, the public authorities' certificates and the two empty folders of the hub's user, and
// nothing else, so no shell either.
func TestHubImageHasNothingButTheHub(test *testing.T) {
	test.Parallel()
	architectures := []string{"amd64", "arm64"}
	programFolder := test.TempDir()
	for _, architecture := range architectures {
		program := []byte("the program for " + architecture)
		if writeError := os.WriteFile(filepath.Join(programFolder, "elohim-hub-linux-"+architecture), program, 0o600); writeError != nil {
			test.Fatal(writeError)
		}
	}
	const certificatesPath = "etc/ssl/certs/ca-certificates.crt"
	for _, architecture := range architectures {
		test.Run(architecture, func(test *testing.T) {
			entries := readImage(test, containertest.ExportImage(test, hubDockerfile(test), programFolder, fmt.Sprintf("linux/%s", architecture)))

			certificates := entries[certificatesPath].content
			if !x509.NewCertPool().AppendCertsFromPEM([]byte(certificates)) {
				test.Error("the image has no authorities' certificates")
			}
			wantEntries := map[string]imageEntry{
				certificatesPath:           {mode: 0o644, content: certificates},
				"usr/local/bin/elohim-hub": {mode: 0o755, content: "the program for " + architecture},
				"var/lib/elohim-hub/":      {mode: 0o700, ownerID: 10443, groupID: 10443},
				"var/lib/elohim-hub-key/":  {mode: 0o700, ownerID: 10443, groupID: 10443},
			}
			for path, wantEntry := range wantEntries {
				if entry, exists := entries[path]; !exists || entry != wantEntry {
					test.Errorf("%s is in the image: %t, with the mode %o, the owner %d:%d and %d bytes, want %o, %d:%d and %d bytes as they were built", path, exists,
						entry.mode, entry.ownerID, entry.groupID, len(entry.content), wantEntry.mode, wantEntry.ownerID, wantEntry.groupID, len(wantEntry.content))
				}
			}
			for path := range entries {
				if _, isWanted := wantEntries[path]; !isWanted && !parentFolderPattern.MatchString(path) {
					test.Errorf("the image has %s, which doesn't belong there", path)
				}
			}
		})
	}
}
