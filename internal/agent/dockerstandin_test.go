package agent

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"elohim/internal/agent/dockerapi"
)

// standInDocker stands in for a machine's Docker daemon, for what a real one
// won't do on request (spec m1/agent-update, "Settled before building task
// d"). It keeps containers and images, and answers as Docker 29 does, but runs
// nothing. The real daemon is in internal/hub's integration tests.
type standInDocker struct {
	test       *testing.T
	socketPath string
	// apiVersion is what it says to speak.
	apiVersion string
	// interfere, if set, sees every request before it's answered. It may
	// change what the daemon has, or answer itself and return true. The
	// request's path comes without the API version.
	interfere func(writer http.ResponseWriter, request *http.Request, path string) bool
	// onStart, if set, is called in a goroutine of its own when a container
	// was started.
	onStart func(container *standInContainer)

	mutex sync.Mutex // guards the fields below
	// containers are in the order they were created in.
	containers []*standInContainer
	// images are by every name that they have, the ID included.
	images map[string]*standInImage
	// pullable are the images that a registry has, by name with digest.
	pullable map[string]*standInImage
	// requests are the method and path of every request but the first, which
	// asks for the version.
	requests []string
	// creations holds every request to create a container.
	creations []creation
	// unexpectedCredentials says that a pull came with credentials.
	unexpectedCredentials bool
}

// creation is what a request to create a container asked for, with the labels
// that the image adds.
type creation struct {
	config, hostConfig map[string]any
}

type standInContainer struct {
	id, name, imageID string
	status            string
	processID         int
	exitCode          int
	log               string
	// ended is closed when it isn't running any more.
	ended              chan struct{}
	config, hostConfig map[string]any
	mounts             []dockerapi.Mount
}

type standInImage struct {
	id      string
	digests []string
	config  map[string]any
}

// startStandInDocker serves a daemon without containers and images on a
// socket until the test ends.
func startStandInDocker(test *testing.T) *standInDocker {
	test.Helper()
	// Not test.TempDir, whose paths can be too long for a socket.
	folder, folderError := os.MkdirTemp("", "docker")
	if folderError != nil {
		test.Fatal(folderError)
	}
	test.Cleanup(func() {
		if removeError := os.RemoveAll(folder); removeError != nil {
			test.Error(removeError)
		}
	})
	docker := &standInDocker{
		test: test, socketPath: filepath.Join(folder, "docker.sock"), apiVersion: "1.57",
		images: map[string]*standInImage{}, pullable: map[string]*standInImage{},
	}
	listener, listenError := (&net.ListenConfig{}).Listen(test.Context(), "unix", docker.socketPath)
	if listenError != nil {
		test.Fatal(listenError)
	}
	server := httptest.NewUnstartedServer(docker)
	if closeError := server.Listener.Close(); closeError != nil {
		test.Fatal(closeError)
	}
	server.Listener = listener
	server.Start()
	test.Cleanup(func() {
		// Also ends the requests that wait for a container.
		server.CloseClientConnections()
		server.Close()
	})
	return docker
}

func (docker *standInDocker) addImage(image *standInImage) {
	docker.mutex.Lock()
	defer docker.mutex.Unlock()
	docker.storeImage(image)
}

// storeImage is addImage for a caller that holds the lock.
func (docker *standInDocker) storeImage(image *standInImage) {
	docker.images[image.id] = image
	for _, name := range image.digests {
		docker.images[name] = image
	}
}

func (docker *standInDocker) addContainer(container *standInContainer) {
	docker.mutex.Lock()
	defer docker.mutex.Unlock()
	container.ended = make(chan struct{})
	if container.status != dockerapi.StatusRunning {
		close(container.ended)
	}
	docker.containers = append(docker.containers, container)
}

// end has a container's process end.
func (docker *standInDocker) end(container *standInContainer, exitCode int) {
	docker.mutex.Lock()
	defer docker.mutex.Unlock()
	if container.status == dockerapi.StatusRunning {
		container.status, container.processID, container.exitCode = "exited", 0, exitCode
		close(container.ended)
	}
}

// vanish removes containers whatever they do, as "docker compose down" would.
func (docker *standInDocker) vanish(names ...string) {
	for _, name := range names {
		container := docker.find(name)
		if container == nil {
			continue
		}
		docker.end(container, 137)
		docker.drop(container)
	}
}

func (docker *standInDocker) drop(dropped *standInContainer) {
	docker.mutex.Lock()
	defer docker.mutex.Unlock()
	for containerIndex, container := range docker.containers {
		if container == dropped {
			docker.containers = append(docker.containers[:containerIndex], docker.containers[containerIndex+1:]...)
			return
		}
	}
}

// find returns the container with a name or an ID, nil if there is none.
func (docker *standInDocker) find(nameOrID string) *standInContainer {
	docker.mutex.Lock()
	defer docker.mutex.Unlock()
	for _, container := range docker.containers {
		if container.name == nameOrID || container.id == nameOrID {
			return container
		}
	}
	return nil
}

// summary lists the containers, each as "<name> <image ID> <status>".
func (docker *standInDocker) summary() string {
	docker.mutex.Lock()
	defer docker.mutex.Unlock()
	lines := make([]string, 0, len(docker.containers))
	for _, container := range docker.containers {
		lines = append(lines, fmt.Sprintf("%s %s %s", container.name, container.imageID, container.status))
	}
	return strings.Join(lines, "; ")
}

// madeRequests returns the requests so far that change something or wait.
func (docker *standInDocker) madeRequests() []string {
	docker.mutex.Lock()
	defer docker.mutex.Unlock()
	changing := make([]string, 0, len(docker.requests))
	for _, request := range docker.requests {
		if !strings.HasPrefix(request, http.MethodGet) {
			changing = append(changing, request)
		}
	}
	return changing
}

func (docker *standInDocker) hasImage(name string) bool {
	docker.mutex.Lock()
	defer docker.mutex.Unlock()
	_, found := docker.images[name]
	return found
}

// standInAnswer is an answer that was made under the lock, to be written
// without it.
type standInAnswer struct {
	statusCode int
	text       string
}

// answerJSON returns an answer of JSON lines.
func answerJSON(statusCode int, lines ...any) standInAnswer {
	var text strings.Builder
	encoder := json.NewEncoder(&text)
	for _, line := range lines {
		// The lines are the test's own, and encode.
		_ = encoder.Encode(line)
	}
	return standInAnswer{statusCode: statusCode, text: text.String()}
}

func refusal(statusCode int, message string) standInAnswer {
	return answerJSON(statusCode, map[string]any{"message": message})
}

func (docker *standInDocker) write(writer http.ResponseWriter, answer standInAnswer) {
	writer.WriteHeader(answer.statusCode)
	docker.writeText(writer, answer.text)
}

func (docker *standInDocker) writeText(writer http.ResponseWriter, text string) {
	if _, writeError := io.WriteString(writer, text); writeError != nil {
		docker.test.Logf("the stand-in for Docker couldn't answer: %v", writeError)
	}
}

// flush sends what was written so far, before the answer is complete.
func (docker *standInDocker) flush(writer http.ResponseWriter) {
	if flushError := http.NewResponseController(writer).Flush(); flushError != nil {
		docker.test.Logf("the stand-in for Docker couldn't answer: %v", flushError)
	}
}

func (docker *standInDocker) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	path := request.URL.Path
	isAboutVersion := path == "/version"
	if !isAboutVersion {
		versionPrefix, action, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
		path = fmt.Sprintf("/%s", action)
		docker.record(fmt.Sprintf("%s %s", request.Method, path))
		if versionPrefix != "v1.57" && docker.apiVersion == "1.57" {
			docker.write(writer, refusal(http.StatusBadRequest, fmt.Sprintf("unexpected API version %s", versionPrefix)))
			return
		}
	}
	if docker.interfere != nil && docker.interfere(writer, request, path) {
		return
	}

	resource, name, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	switch {
	case isAboutVersion:
		docker.write(writer, answerJSON(http.StatusOK, map[string]any{"ApiVersion": docker.apiVersion}))
	case path == "/containers/json":
		docker.write(writer, docker.listContainers())
	case path == "/containers/create":
		docker.write(writer, docker.createContainer(request))
	case resource == "containers":
		docker.serveContainer(writer, request, name)
	case path == "/images/create":
		docker.write(writer, docker.pullImage(request))
	default:
		docker.write(writer, docker.answerAboutImage(name))
	}
}

func (docker *standInDocker) record(request string) {
	docker.mutex.Lock()
	defer docker.mutex.Unlock()
	docker.requests = append(docker.requests, request)
}

func (docker *standInDocker) listContainers() standInAnswer {
	docker.mutex.Lock()
	defer docker.mutex.Unlock()
	running := []map[string]any{}
	for _, container := range docker.containers {
		if container.status == dockerapi.StatusRunning {
			running = append(running, map[string]any{"Id": container.id})
		}
	}
	return answerJSON(http.StatusOK, running)
}

func (docker *standInDocker) createContainer(request *http.Request) standInAnswer {
	config, decodeError := decodeExactly(request.Body)
	if decodeError != nil {
		return refusal(http.StatusBadRequest, decodeError.Error())
	}
	name := request.URL.Query().Get("name")
	if other := docker.find(name); other != nil {
		return refusal(http.StatusConflict, fmt.Sprintf("the name is in use by %s", other.id))
	}
	docker.mutex.Lock()
	defer docker.mutex.Unlock()
	hostConfig, _ := config["HostConfig"].(map[string]any)
	delete(config, "HostConfig")
	docker.creations = append(docker.creations, creation{config: config, hostConfig: hostConfig})
	image, found := docker.images[fmt.Sprint(config["Image"])]
	if !found {
		return refusal(http.StatusNotFound, "no such image")
	}
	// Docker adds the image's labels to those of the container.
	labels, hasLabels := config["Labels"].(map[string]any)
	if !hasLabels {
		labels = map[string]any{}
		config["Labels"] = labels
	}
	imageLabels, _ := image.config["Labels"].(map[string]any)
	for label, value := range imageLabels {
		if _, isSet := labels[label]; !isSet {
			labels[label] = value
		}
	}
	container := &standInContainer{
		id: fmt.Sprintf("created%d", len(docker.creations)), name: name, imageID: image.id, status: dockerapi.StatusCreated, ended: make(chan struct{}),
		config: config, hostConfig: hostConfig,
	}
	close(container.ended)
	docker.containers = append(docker.containers, container)
	return answerJSON(http.StatusCreated, map[string]any{"Id": container.id})
}

func (docker *standInDocker) serveContainer(writer http.ResponseWriter, request *http.Request, path string) {
	nameOrID, action, _ := strings.Cut(path, "/")
	container := docker.find(nameOrID)
	if container == nil {
		docker.write(writer, refusal(http.StatusNotFound, fmt.Sprintf("no such container: %s", nameOrID)))
		return
	}
	switch fmt.Sprintf("%s %s", request.Method, action) {
	case "GET json":
		docker.write(writer, docker.inspect(container))
	case "GET logs":
		// One frame for each of the two streams.
		for stream, text := range []string{container.log, ""} {
			header := [8]byte{byte(stream + 1)}
			binary.BigEndian.PutUint32(header[4:], uint32(len(text))) //nolint:gosec // G115: a short text of the test's own.
			docker.writeText(writer, fmt.Sprintf("%s%s", header[:], text))
		}
	case "POST start":
		docker.write(writer, docker.startContainer(container))
	case "POST stop":
		docker.end(container, 0)
		docker.write(writer, answerJSON(http.StatusNoContent))
	case "POST rename":
		docker.write(writer, docker.renameContainer(container, request.URL.Query().Get("name")))
	case "POST wait":
		docker.waitForContainer(writer, request, container)
	case "DELETE ":
		docker.write(writer, docker.removeContainer(container, request.URL.Query().Get("force") == "1"))
	default:
		docker.write(writer, refusal(http.StatusNotFound, "page not found"))
	}
}

func (docker *standInDocker) inspect(container *standInContainer) standInAnswer {
	docker.mutex.Lock()
	defer docker.mutex.Unlock()
	return answerJSON(http.StatusOK, map[string]any{
		"Id": container.id, "Name": fmt.Sprintf("/%s", container.name), "Image": container.imageID,
		"State":  map[string]any{"Status": container.status, "Pid": container.processID, "ExitCode": container.exitCode},
		"Config": container.config, "HostConfig": container.hostConfig, "Mounts": container.mounts,
	})
}

func (docker *standInDocker) startContainer(container *standInContainer) standInAnswer {
	docker.mutex.Lock()
	defer docker.mutex.Unlock()
	if container.status == dockerapi.StatusRunning {
		return answerJSON(http.StatusNotModified)
	}
	container.status, container.ended = dockerapi.StatusRunning, make(chan struct{})
	if docker.onStart != nil {
		go docker.onStart(container)
	}
	return answerJSON(http.StatusNoContent)
}

func (docker *standInDocker) renameContainer(container *standInContainer, name string) standInAnswer {
	if other := docker.find(name); other != nil {
		return refusal(http.StatusConflict, fmt.Sprintf("the name is in use by %s", other.id))
	}
	docker.mutex.Lock()
	defer docker.mutex.Unlock()
	container.name = name
	return answerJSON(http.StatusNoContent)
}

// waitForContainer begins to answer before the container has ended, as Docker
// does.
func (docker *standInDocker) waitForContainer(writer http.ResponseWriter, request *http.Request, container *standInContainer) {
	writer.WriteHeader(http.StatusOK)
	docker.flush(writer)
	docker.mutex.Lock()
	ended := container.ended
	docker.mutex.Unlock()
	select {
	case <-ended:
		docker.mutex.Lock()
		exitCode := container.exitCode
		docker.mutex.Unlock()
		docker.writeText(writer, fmt.Sprintf(`{"StatusCode": %d}`, exitCode))
	case <-request.Context().Done():
	}
}

func (docker *standInDocker) removeContainer(container *standInContainer, isForced bool) standInAnswer {
	docker.mutex.Lock()
	isRunning := container.status == dockerapi.StatusRunning
	docker.mutex.Unlock()
	if isRunning && !isForced {
		return refusal(http.StatusConflict, "the container is running")
	}
	docker.end(container, 137)
	docker.drop(container)
	return answerJSON(http.StatusNoContent)
}

// pullImage answers as Docker does when all goes well; the test's interfere
// does the rest.
func (docker *standInDocker) pullImage(request *http.Request) standInAnswer {
	docker.mutex.Lock()
	defer docker.mutex.Unlock()
	if request.Header.Get("X-Registry-Auth") != "" {
		docker.unexpectedCredentials = true
	}
	digest := request.URL.Query().Get("tag")
	name := fmt.Sprintf("%s@%s", request.URL.Query().Get("fromImage"), digest)
	image, found := docker.pullable[name]
	if !found {
		return refusal(http.StatusNotFound, fmt.Sprintf("manifest for %s not found", name))
	}
	docker.storeImage(image)
	return answerJSON(http.StatusOK,
		map[string]any{"status": "Pulling from elohim-agent", "id": digest}, map[string]any{"status": fmt.Sprintf("Digest: %s", digest)})
}

// answerAboutImage inspects an image, or removes it if path has only its name.
func (docker *standInDocker) answerAboutImage(path string) standInAnswer {
	docker.mutex.Lock()
	defer docker.mutex.Unlock()
	name, isInspection := strings.CutSuffix(path, "/json")
	image, found := docker.images[name]
	if !found {
		return refusal(http.StatusNotFound, fmt.Sprintf("no such image: %s", name))
	}
	if isInspection {
		return answerJSON(http.StatusOK, map[string]any{"Id": image.id, "RepoDigests": image.digests, "Config": image.config})
	}
	for _, container := range docker.containers {
		if container.imageID == image.id {
			return refusal(http.StatusConflict, fmt.Sprintf("the image is used by %s", container.id))
		}
	}
	delete(docker.images, image.id)
	for _, digest := range image.digests {
		delete(docker.images, digest)
	}
	return answerJSON(http.StatusOK, []any{})
}

// decodeExactly decodes a JSON object with its numbers as they are written.
func decodeExactly(object io.Reader) (map[string]any, error) {
	decoder := json.NewDecoder(object)
	decoder.UseNumber()
	var decoded map[string]any
	decodeError := decoder.Decode(&decoded)
	return decoded, decodeError
}
