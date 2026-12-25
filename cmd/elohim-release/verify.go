package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"elohim/internal/shared/release"
)

// runVerify fails unless the hubs and agents of this source code accept the
// signed manifest as that of the version. They use the same code and the same
// keys for it.
func runVerify(arguments []string, usageOutput io.Writer) error {
	flags := newFlags("verify", usageOutput)
	releaseVersion := flags.String("version", "", "release version without the tag's v, e.g. 0.3.0")
	manifestPath := flags.String("manifest", "", "the manifest")
	signaturePath := flags.String("signature", "", "its signature, as minisign wrote it")
	if parseError := parseFlags(flags, arguments); parseError != nil {
		return parseError
	}

	manifestFile, manifestError := os.ReadFile(filepath.Clean(*manifestPath))
	if manifestError != nil {
		return fmt.Errorf("reading the manifest: %w", manifestError)
	}
	signatureFile, signatureError := os.ReadFile(filepath.Clean(*signaturePath))
	if signatureError != nil {
		return fmt.Errorf("reading the signature: %w", signatureError)
	}
	trustedKeys, keysError := release.EmbeddedTrustedKeys()
	if keysError != nil {
		return keysError
	}
	manifest, _, verifyError := release.Verify(manifestFile, signatureFile, trustedKeys)
	if verifyError != nil {
		return verifyError
	}
	if manifest.Version != *releaseVersion {
		return fmt.Errorf("the signed manifest is that of the version %s, not %.80q", manifest.Version, *releaseVersion)
	}
	return nil
}
