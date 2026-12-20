package bundles

import (
	_ "embed" // for the template
	"fmt"
	"strings"
	"text/template"

	"elohim/internal/hub/settings"
	"elohim/internal/shared/distribution"
	"elohim/internal/shared/release"
)

//go:embed install.sh.tmpl
var shellTemplateText string

var shellTemplate = template.Must(template.New("install.sh").Parse(shellTemplateText))

// shellValues are the values written into the shell script, all of them
// checked by shellScript: the template quotes them but escapes nothing.
type shellValues struct {
	HubPin    string
	Token     string
	AgentPort int
	// AllowedServers are those of a downloadSource.
	AllowedServers string
	AMD64          download
	ARM64          download
}

// download is a file the script fetches from the distribution point.
type download struct {
	URL    string
	SHA256 string
}

// shellScript returns the bundle for a Linux machine with systemd: a shell
// command that installs the release's agent binary for the machine's
// architecture. Unlike a compose file it holds the release files URL, so it
// needs that setting to be in its format with a verified release too.
func shellScript(request Request) (string, error) {
	source, found := request.downloadSource()
	if !found {
		return "", &UnavailableError{Code: ProblemSettingMissing, MissingSettings: []settings.Name{settings.NameReleaseFilesURL}}
	}
	if request.Release == nil {
		return "", request.noVerifiedRelease()
	}
	// The machine's architecture isn't known here, so a script that has only
	// one of them could turn out useless on the machine.
	amd64Binary, hasAMD64 := agentBinary(*request.Release, "linux", "amd64")
	arm64Binary, hasARM64 := agentBinary(*request.Release, "linux", "arm64")
	if !hasAMD64 || !hasARM64 {
		return "", &UnavailableError{Code: ProblemArtifactMissing}
	}

	amd64Download, amd64DownloadError := request.downloadOf(source, amd64Binary)
	if amd64DownloadError != nil {
		return "", amd64DownloadError
	}
	arm64Download, arm64DownloadError := request.downloadOf(source, arm64Binary)
	if arm64DownloadError != nil {
		return "", arm64DownloadError
	}
	if credentialsError := request.checkCredentials(); credentialsError != nil {
		return "", credentialsError
	}
	var text strings.Builder
	executeError := shellTemplate.Execute(&text, shellValues{
		HubPin: request.HubPin, Token: request.Token, AgentPort: request.AgentPort,
		AllowedServers: source.allowedServers, AMD64: amd64Download, ARM64: arm64Download,
	})
	if executeError != nil {
		return "", fmt.Errorf("writing the shell script: %w", executeError)
	}
	return text.String(), nil
}

// agentBinary returns the agent binary for a platform, by Go's GOOS and
// GOARCH, in manifest.
func agentBinary(manifest release.Manifest, operatingSystem, architecture string) (binary release.Artifact, found bool) {
	for _, artifact := range manifest.Artifacts {
		if artifact.Component == release.ComponentAgent && artifact.Kind == release.KindBinary &&
			artifact.OS == operatingSystem && artifact.Architecture == architecture {
			return artifact, true
		}
	}
	return release.Artifact{}, false
}

// downloadSource is where a script fetches its files, checked and ready to be
// written into it.
type downloadSource struct {
	releaseFilesURL string
	// allowedServers are the servers that a redirect may lead to, with spaces
	// between them (spec m1/agent-update, AC 14).
	allowedServers string
}

// downloadSource returns the request's source. found is false if the release
// files URL isn't set, or isn't in its format. The URL gets its server in the
// form of allowedServers: the scripts compare the two character by character,
// also after a redirect that names only a path.
func (request Request) downloadSource() (source downloadSource, found bool) {
	match := releaseFilesURLPattern.FindStringSubmatch(request.Settings.ReleaseFilesURL)
	servers := distribution.AllowedServers(request.Settings.ReleaseFilesURL, request.Settings.ReleaseRedirectServers)
	if match == nil || len(servers) == 0 || !allowedServerPattern.MatchString(servers[0]) {
		return downloadSource{}, false
	}
	allowedServers := make([]string, 0, len(servers))
	for _, server := range servers {
		// One that isn't in the format is left out, as by the agents.
		if allowedServerPattern.MatchString(server) {
			allowedServers = append(allowedServers, server)
		}
	}
	return downloadSource{
		releaseFilesURL: fmt.Sprintf("https://%s%s", servers[0], match[releaseFilesURLPattern.SubexpIndex("path")]),
		allowedServers:  strings.Join(allowedServers, " "),
	}, true
}

// downloadOf returns where binary is at source and its hash. It checks the
// parts from the release.
func (request Request) downloadOf(source downloadSource, binary release.Artifact) (download, error) {
	if !releaseVersionPattern.MatchString(request.Release.Version) {
		return download{}, malformedValue("release version")
	}
	if !fileNamePattern.MatchString(binary.FileName) {
		return download{}, malformedValue("file name")
	}
	if !sha256Pattern.MatchString(binary.SHA256) {
		return download{}, malformedValue("binary hash")
	}
	url := fmt.Sprintf("%s/v%s/%s", source.releaseFilesURL, request.Release.Version, binary.FileName)
	return download{URL: url, SHA256: binary.SHA256}, nil
}
