package version

import (
	"errors"
	"strings"
	"testing"
)

// AC-3 (malformed version): only bare semantic versions without build
// metadata are release versions.
func TestValidateRelease(test *testing.T) {
	accepted := []string{"0.3.0", "1.0.0", "10.20.30", "0.3.0-rc.1", "1.0.0-alpha", "1.0.0-0.3.7", "1.0.0-x-y.z"}
	for _, releaseVersion := range accepted {
		if validateError := ValidateRelease(releaseVersion); validateError != nil {
			test.Errorf("ValidateRelease(%q) = %v, want it accepted", releaseVersion, validateError)
		}
	}
	rejected := []string{
		"", "v0.3.0", "0.3", "1", "01.0.0", "1.00.0", "1.0.0-", "1.0.0-01", "1.0.0-rc..1",
		"1.0.0+build", "1.0.0-rc.1+build", "1.0.0 ", " 1.0.0", "1.0.0\n", "1.0.x", "1.0.0-rc/1",
		"1.0.0-" + strings.Repeat("a", 64),
	}
	for _, releaseVersion := range rejected {
		if validateError := ValidateRelease(releaseVersion); validateError == nil {
			test.Errorf("ValidateRelease(%q) accepted a malformed version", releaseVersion)
		}
	}
}

// A release build's version loses its "v"; a development build, or any
// version the manifest parser wouldn't accept, has no release version.
func TestRelease(test *testing.T) {
	releaseVersion, releaseError := Release("v0.3.0-rc.1")
	if releaseError != nil || releaseVersion != "0.3.0-rc.1" {
		test.Errorf("Release(v0.3.0-rc.1) = %q, %v, want 0.3.0-rc.1", releaseVersion, releaseError)
	}
	for _, buildVersion := range []string{"dev", "", "0.3.0", "v0.3", "vv0.3.0", "v0.3.0+dirty", "V0.3.0"} {
		releaseVersion, releaseError := Release(buildVersion)
		if !errors.Is(releaseError, ErrNoReleaseVersion) || releaseVersion != "" {
			test.Errorf("Release(%q) = %q, %v, want ErrNoReleaseVersion", buildVersion, releaseVersion, releaseError)
		}
	}
}

// The value the link step doesn't override is a development build.
func TestDevelopmentBuildHasNoReleaseVersion(test *testing.T) {
	if _, releaseError := Release(String()); !errors.Is(releaseError, ErrNoReleaseVersion) {
		test.Errorf("Release(String()) = %v, want ErrNoReleaseVersion", releaseError)
	}
}
