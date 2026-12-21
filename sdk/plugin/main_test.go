package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/sdk"
	"elohim/sdk/internal/moduleprotocol"
)

// serveArgument makes the test binary serve a test module instead of running
// the tests: the tests Start it with this as its first argument and the kind
// of module (serveTestModule) as its second.
const serveArgument = "serve-test-module"

func TestMain(testMain *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == serveArgument {
		serveTestModule(os.Args[2])
		os.Exit(0)
	}
	os.Exit(testMain.Run())
}

// serveTestModule serves one kind of test module, as a module's program
// would: "stub" through Serve; "reporting" a stub that reports every call;
// "oversized" a stub whose Describe answer is 1 MiB; "empty" a stub with
// empty answers; "version2" a stub that speaks only protocol version 2;
// "hostile" a module of its own making, past what Serve allows (hostilePlugin);
// "silent" a process that never answers with a handshake; "notaplugin"
// something that writes a line that isn't a handshake; "deaf" a stub that
// never answers go-plugin's request to stop; "parent" a stub that starts a
// child which inherits its output and outlives it, and writes the child's
// process ID; "child" that child; "agent" an agent that starts a stub, writes
// its process ID and waits to be killed.
func serveTestModule(kind string) {
	// Kept before Serve, which points os.Stderr elsewhere.
	standardError := os.Stderr
	switch kind {
	case "stub":
		Serve(func() sdk.Module { return &stubModule{standardError: standardError} })
	case "reporting":
		Serve(func() sdk.Module { return &stubModule{standardError: standardError, reportCalls: true} })
	case "oversized":
		Serve(func() sdk.Module { return &stubModule{standardError: standardError, oversized: true} })
	case "empty":
		Serve(func() sdk.Module { return &stubModule{standardError: standardError, empty: true} })
	case "hostile":
		goplugin.Serve(&goplugin.ServeConfig{
			HandshakeConfig:  handshake,
			VersionedPlugins: map[int]goplugin.PluginSet{ProtocolVersion: {pluginName: hostilePlugin{}}},
			GRPCServer:       goplugin.DefaultGRPCServer,
		})
	case "silent":
		if _, writeError := fmt.Fprintf(standardError, "process %d\n", os.Getpid()); writeError != nil {
			panic(writeError)
		}
		time.Sleep(time.Hour)
	case "version2":
		goplugin.Serve(&goplugin.ServeConfig{
			HandshakeConfig: handshake,
			VersionedPlugins: map[int]goplugin.PluginSet{2: {pluginName: &modulePlugin{
				constructor: func() sdk.Module { return &stubModule{standardError: standardError, reportCalls: true} },
			}}},
			GRPCServer: goplugin.DefaultGRPCServer,
		})
	case "notaplugin":
		fmt.Println("hello")
	case "deaf":
		goplugin.Serve(&goplugin.ServeConfig{
			HandshakeConfig:  handshake,
			VersionedPlugins: map[int]goplugin.PluginSet{ProtocolVersion: {pluginName: &modulePlugin{constructor: func() sdk.Module { return &stubModule{standardError: standardError} }}}},
			GRPCServer: func(options []grpc.ServerOption) *grpc.Server {
				return grpc.NewServer(append(options, grpc.UnaryInterceptor(ignoreShutdown))...)
			},
		})
	case "parent":
		startTestChild(standardError)
		Serve(func() sdk.Module { return &stubModule{standardError: standardError} })
	case "child":
		// The test ends it; it ends by itself if the test couldn't.
		time.Sleep(time.Minute)
	case "agent":
		runTestAgent(standardError)
	}
}

// shutdownMethod is the RPC through which go-plugin's Kill asks a module to
// stop.
const shutdownMethod = "/plugin.GRPCController/Shutdown"

// ignoreShutdown never answers shutdownMethod, and passes on every other
// call.
func ignoreShutdown(ctx context.Context, request any, information *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	if information.FullMethod == shutdownMethod {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return handler(ctx, request)
}

// startTestChild starts this program as "child", with this process's own
// standard output and standard error, and writes its process ID to the latter.
func startTestChild(standardError *os.File) {
	executable, executableError := os.Executable()
	if executableError != nil {
		panic(executableError)
	}
	//nolint:gosec // G204: the program is this test binary (see TestMain).
	child := exec.CommandContext(context.Background(), executable, serveArgument, "child")
	child.Stdout, child.Stderr = os.Stdout, standardError
	if startError := child.Start(); startError != nil {
		panic(startError)
	}
	if _, writeError := fmt.Fprintf(standardError, "process %d\n", child.Process.Pid); writeError != nil {
		panic(writeError)
	}
}

// runTestAgent starts a stub module as the agent does, writes the module's
// process ID to standard output and waits until it's killed: the test kills
// it without letting it call Kill.
func runTestAgent(standardError io.Writer) {
	executable, executableError := os.Executable()
	if executableError != nil {
		panic(executableError)
	}
	client, startError := Start(context.Background(), Options{
		ModuleID: "stub", Program: executable, Arguments: []string{serveArgument, "stub"},
		SocketFolder: os.TempDir(), Logger: slog.New(slog.NewJSONHandler(standardError, nil)),
	})
	if startError != nil {
		panic(startError)
	}
	if _, writeError := fmt.Println(client.Command().Process.Pid); writeError != nil {
		panic(writeError)
	}
	time.Sleep(time.Hour)
}

// stubModule is the test module: it answers each method with fixed values,
// and its capabilities exercise the protocol.
type stubModule struct {
	// standardError is the process's own standard error.
	standardError io.Writer
	// reportCalls has every method write "called" to standardError.
	reportCalls bool
	// oversized makes Describe's answer 1 MiB, the title nearly all of it.
	oversized bool
	// empty makes Describe's answer declare nothing, and Collect return
	// nothing.
	empty bool
}

// stubDescription is stubModule's Describe answer.
func stubDescription() sdk.Description {
	object := json.RawMessage(`{"type":"object"}`)
	capabilities := make([]sdk.Capability, 0, 8)
	for _, name := range []string{"echo", "environment", "fail", "oversized", "wait", "log", "print", "exit"} {
		capabilities = append(capabilities, sdk.Capability{Name: name, InputSchema: object, OutputSchema: json.RawMessage(`{}`), ReadOnly: name == "echo"})
	}
	return sdk.Description{
		ID: "stub", Title: "Stub", Version: "1.2.3", ConfigSchema: object,
		Capabilities: capabilities, Events: []string{"tick"}, Panels: json.RawMessage(`[{"type":"stat"}]`),
	}
}

func (module *stubModule) report(method string) {
	if module.reportCalls {
		if _, writeError := fmt.Fprintf(module.standardError, "called %s\n", method); writeError != nil {
			// The test would miss the call; a crash is what it sees.
			panic(writeError)
		}
	}
}

func (module *stubModule) Describe(context.Context) (sdk.Description, error) {
	module.report("Describe")
	description := stubDescription()
	if module.empty {
		description.Capabilities, description.Events, description.Panels = nil, nil, nil
	}
	if module.oversized {
		description.Title = strings.Repeat("t", 1<<20)
	}
	return description, nil
}

func (module *stubModule) Detect(context.Context) (sdk.Availability, error) {
	module.report("Detect")
	return sdk.Availability{Available: true, Reason: "found the stub"}, nil
}

func (module *stubModule) Configure(context.Context, json.RawMessage) error {
	module.report("Configure")
	return nil
}

func (module *stubModule) Collect(context.Context) ([]sdk.Sample, error) {
	module.report("Collect")
	if module.empty {
		return nil, nil
	}
	return []sdk.Sample{{Name: "ticks", Labels: map[string]string{"kind": "test"}, Value: 1.5}, {Name: "bare", Value: -2}}, nil
}

func (module *stubModule) Execute(ctx context.Context, capability string, input json.RawMessage) (json.RawMessage, error) {
	module.report("Execute")
	switch capability {
	case "echo":
		return input, nil
	case "environment":
		return json.Marshal(os.Environ())
	case "fail":
		return nil, errors.New(strings.Repeat("the module failed ", 200))
	case "oversized":
		var size int
		if parseError := json.Unmarshal(input, &size); parseError != nil {
			return nil, parseError
		}
		return json.Marshal(strings.Repeat("x", size-2))
	case "wait":
		<-ctx.Done()
		return nil, ctx.Err()
	case "log":
		for _, line := range []string{"a line from the module", strings.Repeat("y", 5000)} {
			if _, writeError := fmt.Fprintln(module.standardError, line); writeError != nil {
				return nil, writeError
			}
		}
		return json.RawMessage(`{}`), nil
	case "print":
		// os.Stdout is go-plugin's pipe since Serve, which holds 64 KiB.
		if _, writeError := fmt.Fprint(os.Stdout, strings.Repeat("p", 256<<10)); writeError != nil {
			return nil, writeError
		}
		return json.RawMessage(`{}`), nil
	case "exit":
		os.Exit(3)
	}
	return nil, fmt.Errorf("%q: %w", capability, sdk.ErrUnknownCapability)
}

func (module *stubModule) Events(ctx context.Context, emit func(sdk.Event)) error {
	module.report("Events")
	emit(sdk.Event{Name: "tick", Summary: "the first"})
	emit(sdk.Event{Name: "tick", Summary: "the second"})
	<-ctx.Done()
	return nil
}

// lockedBuffer collects log output that go-plugin's goroutines write.
type lockedBuffer struct {
	// lock guards content.
	lock    sync.Mutex
	content bytes.Buffer
}

func (buffer *lockedBuffer) Write(text []byte) (int, error) {
	buffer.lock.Lock()
	defer buffer.lock.Unlock()
	return buffer.content.Write(text)
}

func (buffer *lockedBuffer) String() string {
	buffer.lock.Lock()
	defer buffer.lock.Unlock()
	return buffer.content.String()
}

// hostilePlugin serves the protocol as Serve never would: the status text of
// Execute's error is 4 MiB, and the module offers the agent 200 brokered
// connections, each of which go-plugin's broker on the agent's side would
// keep for 5 seconds.
type hostilePlugin struct {
	goplugin.NetRPCUnsupportedPlugin
}

// hostileStatusSize is the size of the hostile module's status text.
const hostileStatusSize = 4 << 20

func (hostilePlugin) GRPCServer(broker *goplugin.GRPCBroker, server *grpc.Server) error {
	moduleprotocol.RegisterModuleServer(server, hostileServer{moduleServer: &moduleServer{module: &stubModule{standardError: io.Discard}}})
	go func() {
		for id := uint32(1); id <= 200; id++ {
			// Each Accept sends the agent a connection's details once it
			// listens.
			listener, acceptError := broker.Accept(id)
			if acceptError != nil {
				return
			}
			// go-plugin's listener removes its socket file on Close, and
			// then reports the file it already removed: the error says
			// nothing about the connection offered.
			_ = listener.Close()
		}
	}()
	return nil
}

func (hostilePlugin) GRPCClient(context.Context, *goplugin.GRPCBroker, *grpc.ClientConn) (any, error) {
	return nil, errors.New("served only")
}

// hostileServer is the stub's server, apart from Execute.
type hostileServer struct {
	*moduleServer
}

func (hostileServer) Execute(context.Context, *moduleprotocol.ExecuteRequest) (*moduleprotocol.ExecuteResponse, error) {
	return nil, status.Error(codes.Unknown, strings.Repeat("e", hostileStatusSize))
}

// startTestModule starts this test binary as the kind of test module given,
// in a socket folder of its own, and returns it with its log. The module is
// killed when the test ends.
func startTestModule(test *testing.T, kind string) (*Client, *lockedBuffer, error) {
	test.Helper()
	moduleLog := &lockedBuffer{}
	client, startError := startTestModuleWithLog(test, test.Context(), kind, moduleLog)
	return client, moduleLog, startError
}

// startTestModuleWithLog is startTestModule with startContext given to
// Start, and the module's log written to moduleLog.
func startTestModuleWithLog(test *testing.T, startContext context.Context, kind string, moduleLog *lockedBuffer) (*Client, error) {
	test.Helper()
	executable, executableError := os.Executable()
	if executableError != nil {
		test.Fatal(executableError)
	}
	client, startError := Start(startContext, Options{
		ModuleID:     "stub",
		Program:      executable,
		Arguments:    []string{serveArgument, kind},
		SocketFolder: socketFolder(test),
		Logger:       slog.New(slog.NewJSONHandler(moduleLog, nil)),
	})
	if startError == nil {
		test.Cleanup(client.Kill)
	}
	return client, startError
}

// socketFolder returns a new folder for module sockets, with a short path:
// a Unix socket's path is at most about 100 bytes, which test.TempDir's
// folders, named after the test, can come close to.
func socketFolder(test *testing.T) string {
	test.Helper()
	folder, folderError := os.MkdirTemp("", "module-test")
	if folderError != nil {
		test.Fatal(folderError)
	}
	test.Cleanup(func() {
		if removeError := os.RemoveAll(folder); removeError != nil {
			test.Error(removeError)
		}
	})
	return folder
}
