// Package distribution holds the rules for the addresses of the distribution
// point, where a release's files and images are fetched from (ARCHITECTURE.md
// §4). The hub checks its settings with them, and an agent checks the
// addresses that the hub sends it for an update. Both follow redirects from
// there by the same policy, RedirectPolicy.
package distribution

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// The limits that the two addresses are checked against, for texts that name
// them.
const (
	MaximumReleaseFilesURLLength      = 2048
	MaximumAgentImageRepositoryLength = 255
	// MaximumPort is the largest port of an agent image repository's
	// registry.
	MaximumPort = 65535
)

// releaseFilesURLPattern is the whole of a release files URL: a host of
// letters, digits, ".", "_" and "-" or an IPv6 address in brackets, an
// optional port, and a path of letters, digits and five other characters. The
// install scripts for Linux and Windows will have this URL in their text, in
// quotes, and run as root (spec m1/install-bundles), so nothing that could
// end the quotes or mean something inside them is allowed.
var releaseFilesURLPattern = regexp.MustCompile(
	`^https://(?:[A-Za-z0-9._-]+|\[[0-9A-Fa-f:.]+\])(?::[0-9]+)?(?:/[A-Za-z0-9._~/-]*)?$`)

// agentImageRepositoryPattern is an image name as the Docker reference
// grammar reads one, with its registry host required: a host of DNS-style
// components with an optional port, then one or more path components as the
// OCI distribution spec defines them (lower-case letters and digits, joined
// by ".", "_", "__" or runs of "-"). A tag (":...") or digest ("@...") can't
// match.
var agentImageRepositoryPattern = regexp.MustCompile(
	`^(?P<host>[a-zA-Z0-9](?:[a-zA-Z0-9-]*[a-zA-Z0-9])?(?:\.[a-zA-Z0-9](?:[a-zA-Z0-9-]*[a-zA-Z0-9])?)*)` +
		`(?::(?P<port>[0-9]{1,5}))?` +
		`(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)+$`)

// NormalizeReleaseFilesURL returns the stored form of a release files URL,
// with every trailing slash removed. isValid is false, and normalized empty,
// if the URL breaks the rules. Any host is allowed, private and loopback ones
// included: a lab may run its own distribution point (ARCHITECTURE.md §4).
func NormalizeReleaseFilesURL(releaseFilesURL string) (normalized string, isValid bool) {
	if len(releaseFilesURL) > MaximumReleaseFilesURLLength || !releaseFilesURLPattern.MatchString(releaseFilesURL) {
		return "", false
	}
	// The pattern takes any run of hex digits, dots and colons in brackets;
	// this refuses those that aren't an IPv6 address.
	if _, parseError := url.Parse(releaseFilesURL); parseError != nil {
		return "", false
	}
	return strings.TrimRight(releaseFilesURL, "/"), true
}

// IsAgentImageRepository reports whether repository is an acceptable agent
// image repository. The registry host must be explicit, which, as in Docker's
// own reading, means a first component with a dot or a port, or "localhost":
// otherwise "owner/elohim-agent" would silently mean Docker Hub.
func IsAgentImageRepository(repository string) bool {
	if len(repository) > MaximumAgentImageRepositoryLength {
		return false
	}
	match := agentImageRepositoryPattern.FindStringSubmatch(repository)
	if match == nil {
		return false
	}
	host := match[agentImageRepositoryPattern.SubexpIndex("host")]
	port := match[agentImageRepositoryPattern.SubexpIndex("port")]
	if !strings.Contains(host, ".") && port == "" && host != "localhost" {
		return false
	}
	if port == "" {
		return true
	}
	portNumber, portError := strconv.Atoi(port)
	return portError == nil && portNumber >= 1 && portNumber <= MaximumPort
}
