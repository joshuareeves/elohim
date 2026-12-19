package bundles

import (
	_ "embed" // for the template
	"fmt"
	"strings"
	"text/template"

	"elohim/internal/hub/settings"
	"elohim/internal/shared/release"
)

//go:embed compose.yaml.tmpl
var composeTemplateText string

var composeTemplate = template.Must(template.New("compose.yaml").Parse(composeTemplateText))

// composeValues are the values written into the compose file, all of them
// checked by composeFile: the template quotes them but escapes nothing.
type composeValues struct {
	// Image is the agent image's repository and digest.
	Image     string
	HubPin    string
	Token     string
	AgentPort int
}

// composeFile returns the bundle for a Docker host: a compose.yaml that runs
// the agent's image by digest.
func composeFile(request Request) (string, error) {
	var missingSettings []settings.Name
	if request.releaseFilesURLMissing() {
		missingSettings = append(missingSettings, settings.NameReleaseFilesURL)
	}
	repository := request.Settings.AgentImageRepository
	if !agentImageRepositoryPattern.MatchString(repository) {
		missingSettings = append(missingSettings, settings.NameAgentImageRepository)
	}
	if len(missingSettings) > 0 {
		return "", &UnavailableError{Code: ProblemSettingMissing, MissingSettings: missingSettings}
	}
	if request.Release == nil {
		return "", request.noVerifiedRelease()
	}
	digest, found := agentImageDigest(*request.Release)
	if !found {
		return "", &UnavailableError{Code: ProblemArtifactMissing}
	}

	if !prefixedSHA256Pattern.MatchString(digest) {
		return "", malformedValue("image digest")
	}
	if credentialsError := request.checkCredentials(); credentialsError != nil {
		return "", credentialsError
	}
	var text strings.Builder
	executeError := composeTemplate.Execute(&text, composeValues{
		Image: fmt.Sprintf("%s@%s", repository, digest), HubPin: request.HubPin, Token: request.Token, AgentPort: request.AgentPort,
	})
	if executeError != nil {
		return "", fmt.Errorf("writing the compose file: %w", executeError)
	}
	return text.String(), nil
}

// agentImageDigest returns the digest of the agent image in manifest.
func agentImageDigest(manifest release.Manifest) (digest string, found bool) {
	for _, artifact := range manifest.Artifacts {
		if artifact.Component == release.ComponentAgent && artifact.Kind == release.KindImage {
			return artifact.Digest, true
		}
	}
	return "", false
}
