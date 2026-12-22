package settings

import (
	"fmt"
	"net/netip"

	"elohim/internal/shared/distribution"
)

const hubAddressDetail = "Must be one IPv4 or IPv6 address, not a name, an unspecified or multicast address, or an address with a zone."

var (
	releaseFilesURLDetail = fmt.Sprintf(
		"Must be an https:// URL of at most %d characters: a host, optionally a port, "+
			"and a path of only letters, digits and . _ ~ - /, with no user info, query or fragment.",
		distribution.MaximumReleaseFilesURLLength)
	tooManyRedirectServersDetail = fmt.Sprintf("Must be a list of at most %d servers.", distribution.MaximumRedirectServers)
	agentImageRepositoryDetail   = fmt.Sprintf(
		"Must be a registry host (a name with a dot, localhost, or either with a port from 1 to %d) "+
			"and a repository path in lower case, such as ghcr.io/owner/elohim-agent, with no tag or digest, at most %d characters.",
		distribution.MaximumPort, distribution.MaximumAgentImageRepositoryLength)
)

// normalizeRedirectServers returns the stored form of a list of redirect
// servers: each in its own stored form, in the order given and without
// repetitions. It's never nil unless there is a detail: why the list isn't
// acceptable, which names the first entry that breaks the rules by its number,
// counted from 1, and never quotes it.
func normalizeRedirectServers(redirectServers []string) (normalized []string, detail string) {
	if len(redirectServers) > distribution.MaximumRedirectServers {
		return nil, tooManyRedirectServersDetail
	}
	normalized = make([]string, 0, len(redirectServers))
	listed := make(map[string]struct{}, len(redirectServers))
	for serverIndex, redirectServer := range redirectServers {
		server, isServer := distribution.NormalizeRedirectServer(redirectServer)
		if !isServer {
			return nil, fmt.Sprintf("Entry %d isn't a server. Each must be a host and optionally a port, such as files.example.com:8443, "+
				"with no https://, path or wildcard.", serverIndex+1)
		}
		if _, isListed := listed[server]; isListed {
			continue
		}
		listed[server] = struct{}{}
		normalized = append(normalized, server)
	}
	return normalized, ""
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
