package settings

import (
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

const (
	maximumReleaseFilesURLLength      = 2048
	maximumAgentImageRepositoryLength = 255
	maximumPort                       = 65535

	hubAddressDetail = "Must be one IPv4 or IPv6 address, not a name, an unspecified or multicast address, or an address with a zone."
)

var (
	releaseFilesURLDetail = fmt.Sprintf(
		"Must be an https:// URL of at most %d characters: a host, optionally a port, "+
			"and a path of only letters, digits and . _ ~ - /, with no user info, query or fragment.",
		maximumReleaseFilesURLLength)
	agentImageRepositoryDetail = fmt.Sprintf(
		"Must be a registry host (a name with a dot, localhost, or either with a port from 1 to %d) "+
			"and a repository path in lower case, such as ghcr.io/owner/elohim-agent, with no tag or digest, at most %d characters.",
		maximumPort, maximumAgentImageRepositoryLength)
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

// normalizeReleaseFilesURL returns the stored form of a release files URL,
// with every trailing slash removed, or the reason it isn't acceptable as
// detail. Any host is allowed, private and loopback ones included: a lab may
// run its own distribution point (ARCHITECTURE.md §4).
func normalizeReleaseFilesURL(releaseFilesURL string) (normalized string, detail string) {
	if len(releaseFilesURL) > maximumReleaseFilesURLLength || !releaseFilesURLPattern.MatchString(releaseFilesURL) {
		return "", releaseFilesURLDetail
	}
	// The pattern takes any run of hex digits, dots and colons in brackets;
	// this refuses those that aren't an IPv6 address.
	if _, parseError := url.Parse(releaseFilesURL); parseError != nil {
		return "", releaseFilesURLDetail
	}
	return strings.TrimRight(releaseFilesURL, "/"), ""
}

// normalizeHubAddress returns the stored form of the hub address, which is
// the canonical text of one IP address with an IPv4-mapped IPv6 address
// unmapped, or the reason it isn't acceptable as detail. Names are refused
// because a Windows Firewall rule, which the address is for, takes only
// addresses.
func normalizeHubAddress(hubAddress string) (normalized string, detail string) {
	address, parseError := netip.ParseAddr(hubAddress)
	// The zone is checked before unmapping, which drops it.
	if parseError != nil || address.Zone() != "" {
		return "", hubAddressDetail
	}
	address = address.Unmap()
	if address.IsUnspecified() || address.IsMulticast() {
		return "", hubAddressDetail
	}
	return address.String(), ""
}

// checkAgentImageRepository returns why repository isn't an acceptable agent
// image repository, or "" if it is. The registry host must be explicit,
// which, as in Docker's own reading, means a first component with a dot or a
// port, or "localhost": otherwise "owner/elohim-agent" would silently mean
// Docker Hub.
func checkAgentImageRepository(repository string) (detail string) {
	if len(repository) > maximumAgentImageRepositoryLength {
		return agentImageRepositoryDetail
	}
	match := agentImageRepositoryPattern.FindStringSubmatch(repository)
	if match == nil {
		return agentImageRepositoryDetail
	}
	host := match[agentImageRepositoryPattern.SubexpIndex("host")]
	port := match[agentImageRepositoryPattern.SubexpIndex("port")]
	if !strings.Contains(host, ".") && port == "" && host != "localhost" {
		return agentImageRepositoryDetail
	}
	if port != "" {
		portNumber, portError := strconv.Atoi(port)
		if portError != nil || portNumber < 1 || portNumber > maximumPort {
			return agentImageRepositoryDetail
		}
	}
	return ""
}

// The bounds of the retention settings, in hours.
const (
	// minimumRetentionHours is how old a sample may be when it arrives. A
	// sample sent again is recognized by its raw row, so without that row it
	// would count twice in the rollups.
	minimumRetentionHours = 24
	// The maximums keep a typo from filling the disk.
	maximumRawRetentionHours       = 7 * 24
	maximumOneMinuteRetentionHours = 30 * 24
	maximumTenMinuteRetentionHours = 2 * 365 * 24
)

var retentionOrderDetail = fmt.Sprintf("Each must be at least as long as the one before: %s, %s, %s.",
	NameMetricsRawRetentionHours, NameMetricsOneMinuteRetentionHours, NameMetricsTenMinuteRetentionHours)

// checkRetentionBounds returns the retention settings in the update that are
// outside their own bounds.
func (update Update) checkRetentionBounds() []InvalidField {
	var invalidFields []InvalidField
	for _, setting := range []struct {
		name         Name
		change       *HoursChange
		maximumHours int
	}{
		{NameMetricsRawRetentionHours, update.MetricsRawRetentionHours, maximumRawRetentionHours},
		{NameMetricsOneMinuteRetentionHours, update.MetricsOneMinuteRetentionHours, maximumOneMinuteRetentionHours},
		{NameMetricsTenMinuteRetentionHours, update.MetricsTenMinuteRetentionHours, maximumTenMinuteRetentionHours},
	} {
		if setting.change == nil || setting.change.SetsDefault {
			continue
		}
		if setting.change.Hours < minimumRetentionHours || setting.change.Hours > setting.maximumHours {
			detail := fmt.Sprintf("Must be a whole number of hours from %d to %d.", minimumRetentionHours, setting.maximumHours)
			invalidFields = append(invalidFields, InvalidField{Name: setting.name, Detail: detail})
		}
	}
	return invalidFields
}

// checkRetentionOrder returns the retention settings in the update because of
// which a tier would be kept for less time than the one before it in
// updatedValues, the settings as they would be after the update.
func (update Update) checkRetentionOrder(updatedValues Values) []InvalidField {
	rawOutlastsOneMinute := updatedValues.MetricsRawRetentionHours > updatedValues.MetricsOneMinuteRetentionHours
	oneMinuteOutlastsTenMinute := updatedValues.MetricsOneMinuteRetentionHours > updatedValues.MetricsTenMinuteRetentionHours
	var invalidFields []InvalidField
	if update.MetricsRawRetentionHours != nil && rawOutlastsOneMinute {
		invalidFields = append(invalidFields, InvalidField{Name: NameMetricsRawRetentionHours, Detail: retentionOrderDetail})
	}
	if update.MetricsOneMinuteRetentionHours != nil && (rawOutlastsOneMinute || oneMinuteOutlastsTenMinute) {
		invalidFields = append(invalidFields, InvalidField{Name: NameMetricsOneMinuteRetentionHours, Detail: retentionOrderDetail})
	}
	if update.MetricsTenMinuteRetentionHours != nil && oneMinuteOutlastsTenMinute {
		invalidFields = append(invalidFields, InvalidField{Name: NameMetricsTenMinuteRetentionHours, Detail: retentionOrderDetail})
	}
	return invalidFields
}
