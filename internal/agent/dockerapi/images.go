package dockerapi

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// maximumPullLineBytes bounds a line of a pull's answer. Docker's own are a
// few hundred bytes.
const maximumPullLineBytes = 1 << 20

// Image is what Docker says about an image.
type Image struct {
	ID string `json:"Id"`
	// RepositoryDigests are its names by digest, as <repository>@<digest>.
	// Docker may write the repository in a shorter form.
	RepositoryDigests []string `json:"RepoDigests"`
	// Config is what it gives its containers.
	Config Settings
}

// HasDigest reports whether the image is known by digest, as "sha256:...", in
// any repository.
func (image Image) HasDigest(digest string) bool {
	for _, name := range image.RepositoryDigests {
		if _, imageDigest, _ := strings.Cut(name, "@"); imageDigest == digest {
			return true
		}
	}
	return false
}

// InspectImage returns the image with an ID, or a name with its tag or digest,
// that is on the machine. IsNotFound recognizes the error when there is none.
func (client *Client) InspectImage(ctx context.Context, image string) (Image, error) {
	var inspected Image
	if inspectError := client.requestJSON(ctx, http.MethodGet, fmt.Sprintf("/images/%s/json", image), nil, nil, &inspected); inspectError != nil {
		return Image{}, fmt.Errorf("inspecting image %s: %w", image, inspectError)
	}
	return inspected, nil
}

// RemoveImage removes an image, unless a container uses it or it has more
// than one name: those give an error.
func (client *Client) RemoveImage(ctx context.Context, image string) error {
	if removeError := client.request(ctx, http.MethodDelete, fmt.Sprintf("/images/%s", image), nil); removeError != nil {
		return fmt.Errorf("removing image %s: %w", image, removeError)
	}
	return nil
}

// PullImage has Docker pull repository's image by digest, as "sha256:...",
// without credentials. It takes as long as Docker goes on reporting progress:
// only ctx and silenceLimit, without a line of its answer, end it. Docker
// reports most failures within an answer that began well, so every line is
// read. Success only means that Docker says so: inspect the image afterwards.
func (client *Client) PullImage(ctx context.Context, repository, digest string, silenceLimit time.Duration) error {
	pullContext, cancelPull := context.WithCancelCause(ctx)
	defer cancelPull(nil)
	silenceTimer := time.AfterFunc(silenceLimit, func() {
		cancelPull(fmt.Errorf("the Docker daemon reported no progress for %v", silenceLimit))
	})
	defer silenceTimer.Stop()

	pullError := client.pull(pullContext, url.Values{"fromImage": {repository}, "tag": {digest}}, func() { silenceTimer.Reset(silenceLimit) })
	if pullError == nil {
		return nil
	}
	if pullContext.Err() != nil {
		// Whatever failed then, this is why.
		pullError = context.Cause(pullContext)
	}
	return fmt.Errorf("pulling %s@%s: %w", repository, digest, pullError)
}

// pull sends the request for the image that query names and reads the whole
// answer. It calls reportProgress at every line.
func (client *Client) pull(ctx context.Context, query url.Values, reportProgress func()) error {
	answer, sendError := client.send(ctx, http.MethodPost, "/images/create", query, nil)
	if sendError != nil {
		return sendError
	}
	defer closeAnswer(answer)
	lines := bufio.NewScanner(answer)
	lines.Buffer(nil, maximumPullLineBytes)
	for lines.Scan() {
		reportProgress()
		// Docker has written both for long, and means to drop the first.
		var line struct {
			Error       string `json:"error"`
			ErrorDetail struct {
				Message string `json:"message"`
			} `json:"errorDetail"`
		}
		if decodeError := json.Unmarshal(lines.Bytes(), &line); decodeError != nil {
			return fmt.Errorf("reading Docker's answer: %w", decodeError)
		}
		if message := cmp.Or(line.ErrorDetail.Message, line.Error); message != "" {
			return fmt.Errorf("the Docker daemon says: %s", shortened(message))
		}
	}
	if readError := lines.Err(); readError != nil {
		return fmt.Errorf("reading Docker's answer: %w", readError)
	}
	return nil
}
