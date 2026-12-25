package settings

import (
	"errors"
	"fmt"

	"elohim/internal/shared/distribution"
	"elohim/internal/shared/version"
)

// builtInReleaseFilesURL and builtInAgentImageRepository are set at link time
// by a release's build (docs/process/release.md, step 1), from the repository
// that it's built in. Go doesn't report a flag that names a variable which
// isn't there, so a test reads both from a hub that is built with those flags.
var (
	builtInReleaseFilesURL      string
	builtInAgentImageRepository string
)

// Addresses is where releases are. What DefaultAddresses returns has both set,
// or neither. The addresses that a program was built with are unchecked, and
// may have only one set, which DefaultAddresses refuses in a release build.
type Addresses struct {
	// ReleaseFilesURL and AgentImageRepository are as in Values.
	ReleaseFilesURL      string
	AgentImageRepository string
}

// BuiltInAddresses returns the addresses that this program was linked with,
// unchecked and empty if it has none. Pass them to DefaultAddresses for the
// defaults of the settings.
func BuiltInAddresses() Addresses {
	return Addresses{ReleaseFilesURL: builtInReleaseFilesURL, AgentImageRepository: builtInAgentImageRepository}
}

// DefaultAddresses returns the defaults of the two addresses in stored form,
// for NewStore, in a hub of buildVersion (version.String()) that was built with
// builtIn. There are none without a release version, whatever builtIn is, so
// that a build from source contacts nobody by itself. For a release version it
// returns an error that names the address which breaks the setting's rules, or
// is missing beside the other: the hub mustn't start then.
func DefaultAddresses(buildVersion string, builtIn Addresses) (Addresses, error) {
	if _, versionError := version.Release(buildVersion); versionError != nil || builtIn == (Addresses{}) {
		return Addresses{}, nil
	}
	if builtIn.ReleaseFilesURL == "" {
		return Addresses{}, errors.New("this hub was built with an agent image repository but without a release files URL; it needs both or neither")
	}
	if builtIn.AgentImageRepository == "" {
		return Addresses{}, errors.New("this hub was built with a release files URL but without an agent image repository; it needs both or neither")
	}
	releaseFilesURL, isValid := distribution.NormalizeReleaseFilesURL(builtIn.ReleaseFilesURL)
	if !isValid {
		return Addresses{}, fmt.Errorf("the release files URL that this hub was built with, %q, isn't valid: %s", builtIn.ReleaseFilesURL, releaseFilesURLDetail)
	}
	if !distribution.IsAgentImageRepository(builtIn.AgentImageRepository) {
		return Addresses{}, fmt.Errorf("the agent image repository that this hub was built with, %q, isn't valid: %s",
			builtIn.AgentImageRepository, agentImageRepositoryDetail)
	}
	return Addresses{ReleaseFilesURL: releaseFilesURL, AgentImageRepository: builtIn.AgentImageRepository}, nil
}
