package httpserver

import (
	"context"

	"elohim/internal/shared/release"
)

// GetRelease reports whether the hub has a verified manifest of its release
// and, if so, the release's artifacts. A failure is reported only as the
// fetcher's fixed reason code, never as error text.
func (operations operations) GetRelease(context.Context, GetReleaseRequestObject) (GetReleaseResponseObject, error) {
	status := operations.release.Status()
	response := ReleaseStatus{
		Status:    ReleaseStatusStatus(status.State),
		Version:   operations.release.BuildVersion(),
		Artifacts: []ReleaseArtifact{},
	}
	if status.Reason != "" {
		reason := ReleaseStatusReason(status.Reason)
		response.Reason = &reason
	}
	if status.Verified != nil {
		fetchedAt := status.Verified.FetchedAt.UnixMilli()
		response.FetchedAt = &fetchedAt
		response.Artifacts = releaseArtifacts(status.Verified.Manifest.Artifacts)
	}
	return GetRelease200JSONResponse(response), nil
}

// releaseArtifacts lists the artifacts of the components and kinds this hub
// knows, with only their identity and hash: a release may hold others, which
// consumers skip (spec m1/release-manifest).
func releaseArtifacts(artifacts []release.Artifact) []ReleaseArtifact {
	listed := make([]ReleaseArtifact, 0, len(artifacts))
	for _, artifact := range artifacts {
		isKnownComponent := artifact.Component == release.ComponentAgent || artifact.Component == release.ComponentHub
		if !isKnownComponent {
			continue
		}
		entry := ReleaseArtifact{Component: ReleaseArtifactComponent(artifact.Component), Kind: ReleaseArtifactKind(artifact.Kind)}
		switch artifact.Kind {
		case release.KindBinary:
			entry.Os = &artifact.OS
			entry.Architecture = &artifact.Architecture
			entry.Sha256 = &artifact.SHA256
		case release.KindImage:
			entry.Digest = &artifact.Digest
		default:
			continue
		}
		listed = append(listed, entry)
	}
	return listed
}
