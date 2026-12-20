package bundles

import (
	_ "embed" // for the template
	"fmt"
	"net/netip"
	"strings"
	"text/template"

	"elohim/internal/hub/settings"
)

//go:embed install.ps1.tmpl
var powerShellTemplateText string

var powerShellTemplate = template.Must(template.New("install.ps1").Parse(powerShellTemplateText))

// powerShellValues are the values written into the PowerShell script, all of
// them checked by powerShellScript: the template quotes them but escapes
// nothing.
type powerShellValues struct {
	HubPin     string
	Token      string
	AgentPort  int
	HubAddress string
	// AllowedServers are those of a downloadSource.
	AllowedServers string
	Agent          download
}

// powerShellScript returns the bundle for a Windows machine: a PowerShell
// command that installs the release's agent binary as a service and lets only
// the hub address reach it. Like the shell script it needs the release files
// URL to be in its format with a verified release too.
func powerShellScript(request Request) (string, error) {
	var missingSettings []settings.Name
	source, found := request.downloadSource()
	if !found {
		missingSettings = append(missingSettings, settings.NameReleaseFilesURL)
	}
	if !isCanonicalHubAddress(request.Settings.HubAddress) {
		missingSettings = append(missingSettings, settings.NameHubAddress)
	}
	if len(missingSettings) > 0 {
		return "", &UnavailableError{Code: ProblemSettingMissing, MissingSettings: missingSettings}
	}
	if request.Release == nil {
		return "", request.noVerifiedRelease()
	}
	binary, hasBinary := agentBinary(*request.Release, "windows", "amd64")
	if !hasBinary {
		return "", &UnavailableError{Code: ProblemArtifactMissing}
	}

	agentDownload, downloadError := request.downloadOf(source, binary)
	if downloadError != nil {
		return "", downloadError
	}
	if credentialsError := request.checkCredentials(); credentialsError != nil {
		return "", credentialsError
	}
	var text strings.Builder
	executeError := powerShellTemplate.Execute(&text, powerShellValues{
		HubPin: request.HubPin, Token: request.Token, AgentPort: request.AgentPort, HubAddress: request.Settings.HubAddress,
		AllowedServers: source.allowedServers, Agent: agentDownload,
	})
	if executeError != nil {
		return "", fmt.Errorf("writing the PowerShell script: %w", executeError)
	}
	return text.String(), nil
}

// isCanonicalHubAddress reports whether hubAddress is what the settings store
// for a hub address: the canonical text of one IP address that can be a
// machine's. It holds only hexadecimal digits, dots and colons; a zone could
// hold any character.
func isCanonicalHubAddress(hubAddress string) bool {
	address, parseError := netip.ParseAddr(hubAddress)
	return parseError == nil && address.String() == hubAddress && address.Zone() == "" &&
		!address.Is4In6() && !address.IsUnspecified() && !address.IsMulticast()
}
