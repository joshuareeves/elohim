package dockerapi

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
)

// maximumLogBytes is how much ContainerLog returns of what a container wrote.
const maximumLogBytes = 64 << 10

// The states of a container that an update has to tell from the others.
const (
	StatusCreated = "created"
	StatusRunning = "running"
)

// Settings is a JSON object of Docker's with its values as Docker wrote them,
// so that none is lost, whether this build knows it or not.
type Settings map[string]json.RawMessage

// Container is what Docker says about a container.
type Container struct {
	ID string `json:"Id"`
	// Name starts with a slash, as Docker writes it.
	Name string
	// ImageID is the ID of the image it was made from.
	ImageID string `json:"Image"`
	State   struct {
		// Status is StatusCreated if it was never started.
		Status string
		// ProcessID is its first process on the machine, or 0 if it isn't
		// running.
		ProcessID int `json:"Pid"`
		// ExitCode is how it ended; 0 also before it has.
		ExitCode int
	}
	// Config is what would be the same on another machine. What came from the
	// image is in it too.
	Config Settings
	// HostConfig is what ties it to this machine.
	HostConfig Settings
	Mounts     []Mount
}

// Mount is a mount as a running container has it.
type Mount struct {
	// Source is the path on the machine.
	Source string
	// Destination is the path in the container.
	Destination string
}

// Labels returns the container's labels, with those of its image.
func (container Container) Labels() (map[string]string, error) {
	return container.Config.TextsByName("Labels")
}

// TextsByName returns the object of strings under name, empty if there is none.
func (settings Settings) TextsByName(name string) (map[string]string, error) {
	values := map[string]string{}
	if decodeError := settings.decode(name, &values); decodeError != nil {
		return nil, decodeError
	}
	return values, nil
}

// Texts returns the list of strings under name, empty if there is none.
func (settings Settings) Texts(name string) ([]string, error) {
	var values []string
	if decodeError := settings.decode(name, &values); decodeError != nil {
		return nil, decodeError
	}
	return values, nil
}

// Text returns the string under name, "" if there is none.
func (settings Settings) Text(name string) (string, error) {
	var value string
	if decodeError := settings.decode(name, &value); decodeError != nil {
		return "", decodeError
	}
	return value, nil
}

func (settings Settings) decode(name string, value any) error {
	encoded, found := settings[name]
	if !found {
		return nil
	}
	if decodeError := json.Unmarshal(encoded, value); decodeError != nil {
		return fmt.Errorf("reading the container's %s: %w", name, decodeError)
	}
	return nil
}

// RunningContainers returns the IDs of all running containers.
func (client *Client) RunningContainers(ctx context.Context) ([]string, error) {
	var running []struct {
		ID string `json:"Id"`
	}
	if listError := client.requestJSON(ctx, http.MethodGet, "/containers/json", nil, nil, &running); listError != nil {
		return nil, fmt.Errorf("listing the containers: %w", listError)
	}
	containerIDs := make([]string, 0, len(running))
	for _, container := range running {
		containerIDs = append(containerIDs, container.ID)
	}
	return containerIDs, nil
}

// InspectContainer returns the container with an ID or a name. IsNotFound
// recognizes the error when there is none.
func (client *Client) InspectContainer(ctx context.Context, container string) (Container, error) {
	var inspected Container
	if inspectError := client.requestJSON(ctx, http.MethodGet, containerPath(container, "/json"), nil, nil, &inspected); inspectError != nil {
		return Container{}, fmt.Errorf("inspecting container %s: %w", container, inspectError)
	}
	return inspected, nil
}

// CreateContainer creates a container without starting it and returns its ID.
// The image has to be on the machine: Docker doesn't pull it here.
func (client *Client) CreateContainer(ctx context.Context, name string, config, hostConfig Settings) (string, error) {
	body := make(Settings, len(config)+1)
	maps.Copy(body, config)
	encodedHostConfig, encodeError := json.Marshal(hostConfig)
	if encodeError != nil {
		return "", fmt.Errorf("encoding the settings of container %s: %w", name, encodeError)
	}
	body["HostConfig"] = encodedHostConfig
	var created struct {
		ID string `json:"Id"`
	}
	if createError := client.requestJSON(ctx, http.MethodPost, "/containers/create", url.Values{"name": {name}}, body, &created); createError != nil {
		return "", fmt.Errorf("creating container %s: %w", name, createError)
	}
	return created.ID, nil
}

// StartContainer starts a container. One that runs already is left as it is.
func (client *Client) StartContainer(ctx context.Context, container string) error {
	if startError := client.request(ctx, http.MethodPost, containerPath(container, "/start"), nil); startError != nil {
		return fmt.Errorf("starting container %s: %w", container, startError)
	}
	return nil
}

// StopContainer ends a container and returns once it has ended: by force if
// it takes longer than its own settings give it, 10 seconds by default. One
// that isn't running is left as it is.
func (client *Client) StopContainer(ctx context.Context, container string) error {
	if stopError := client.request(ctx, http.MethodPost, containerPath(container, "/stop"), nil); stopError != nil {
		return fmt.Errorf("stopping container %s: %w", container, stopError)
	}
	return nil
}

// RenameContainer gives a container another name, without a slash.
func (client *Client) RenameContainer(ctx context.Context, container, name string) error {
	if renameError := client.request(ctx, http.MethodPost, containerPath(container, "/rename"), url.Values{"name": {name}}); renameError != nil {
		return fmt.Errorf("renaming container %s to %s: %w", container, name, renameError)
	}
	return nil
}

// Removal is whether RemoveContainer may end a container to remove it.
type Removal int

const (
	// RemoveStopped leaves a running container alone, with an error.
	RemoveStopped Removal = iota
	// RemoveRunning ends a running container first, by force.
	RemoveRunning
)

// RemoveContainer removes a container. Its volumes stay.
func (client *Client) RemoveContainer(ctx context.Context, container string, removal Removal) error {
	query := url.Values{}
	if removal == RemoveRunning {
		query.Set("force", "1")
	}
	if removeError := client.request(ctx, http.MethodDelete, containerPath(container, ""), query); removeError != nil {
		return fmt.Errorf("removing container %s: %w", container, removeError)
	}
	return nil
}

// WaitContainer returns the exit code of a container once it has ended, also
// if it had before. Only ctx limits the wait. A container that was never
// started gives 0 at once: ask for its status first.
func (client *Client) WaitContainer(ctx context.Context, container string) (int, error) {
	var ended struct {
		ExitCode int `json:"StatusCode"`
		Error    *struct{ Message string }
	}
	if waitError := client.exchangeJSON(ctx, http.MethodPost, containerPath(container, "/wait"), nil, nil, &ended); waitError != nil {
		return 0, fmt.Errorf("waiting for container %s: %w", container, waitError)
	}
	if ended.Error != nil && ended.Error.Message != "" {
		return 0, fmt.Errorf("waiting for container %s: the daemon says: %s", container, shortened(ended.Error.Message))
	}
	return ended.ExitCode, nil
}

// ContainerLog returns the start of what a container without a terminal has
// written, at most 64 KiB.
func (client *Client) ContainerLog(ctx context.Context, container string) (string, error) {
	requestContext, cancelRequest := context.WithTimeout(ctx, requestTimeLimit)
	defer cancelRequest()
	query := url.Values{"stdout": {"1"}, "stderr": {"1"}}
	answer, sendError := client.send(requestContext, http.MethodGet, containerPath(container, "/logs"), query, nil)
	if sendError != nil {
		return "", fmt.Errorf("reading the log of container %s: %w", container, sendError)
	}
	defer closeAnswer(answer)
	written, readError := readFrames(answer)
	if readError != nil {
		return "", fmt.Errorf("reading the log of container %s: %w", container, readError)
	}
	return written, nil
}

// readFrames returns what is in the frames that Docker sends a log in: each
// has a header of 8 bytes, with the length of what follows in the last 4.
func readFrames(answer io.Reader) (string, error) {
	var written bytes.Buffer
	for written.Len() < maximumLogBytes {
		var header [8]byte
		_, headerError := io.ReadFull(answer, header[:])
		if errors.Is(headerError, io.EOF) {
			break
		}
		if headerError != nil {
			return "", headerError
		}
		length := int64(binary.BigEndian.Uint32(header[4:]))
		if _, copyError := io.CopyN(&written, answer, min(length, int64(maximumLogBytes-written.Len()))); copyError != nil {
			return "", copyError
		}
	}
	return written.String(), nil
}

// containerPath is the path of a request about a container.
func containerPath(container, action string) string {
	return fmt.Sprintf("/containers/%s%s", container, action)
}
