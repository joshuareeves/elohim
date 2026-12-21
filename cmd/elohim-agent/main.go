// Command elohim-agent runs on each managed machine and serves the hub.
// "elohim-agent enroll" stores a new key with the hub's pin and a one-time
// token; "elohim-agent run" listens for the hub, and enrolls first when the
// pin and token are in its environment. Settings are ELOHIM_AGENT_*
// environment variables or the matching flags (elohim-agent <command> -help).
// Logs are JSON lines on stdout; as a Windows service, "run" writes them to
// the Event Log instead. "elohim-agent module <id>" is for the agent itself:
// it runs a built-in module in plugin mode, out of the agent's process, and
// logs to stderr, since stdout carries go-plugin's handshake.
package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"elohim/extensions/agent/diagnostics"
	"elohim/internal/agent"
	"elohim/sdk"
	"elohim/sdk/plugin"
)

const usage = `Usage:
  elohim-agent enroll --state-dir <folder> --hub-pin <pin> --token <token>
      Store a new key, the hub's pin and the one-time token, replacing any
      earlier enrollment. With the token the agent already has, nothing changes.
  elohim-agent run --state-dir <folder> [--listen <host:port>] [--host-root <folder>]
      Collect the machine's metrics and listen for the hub. If
      ELOHIM_AGENT_HUB_PIN and ELOHIM_AGENT_TOKEN are set, enroll with them
      first, unless the agent already has that token.

Every flag is also an ELOHIM_AGENT_* variable: elohim-agent <command> -help.
`

// replacedExitCode is the exit code of an agent that an update has replaced:
// any but 0 makes the service manager start the new version. It isn't 2 to 7,
// for which systemd shows names that would mislead.
const replacedExitCode = 10

// moduleCommand runs a built-in module in plugin mode. It isn't in the usage
// text: only the agent starts it, through sdk/plugin.
const moduleCommand = "module"

// builtInModules returns the modules compiled into the agent, by ID.
// stateDirectory is the state folder of the agent that runs them, where
// diagnostics' self-test puts its module's socket, as the agent would a real
// out-of-process module's: it exists in every packaging, and only the agent
// writes to it. It's "" in a module process, which knows no state folder: a
// self-test there fails at its start.
func builtInModules(stateDirectory string) map[string]sdk.Constructor {
	return map[string]sdk.Constructor{
		diagnostics.ModuleID: diagnostics.New(diagnostics.Options{
			Executable:   os.Executable,
			Arguments:    []string{moduleCommand, diagnostics.ModuleID},
			SocketFolder: stateDirectory,
		}),
	}
}

func main() {
	os.Exit(runProcess(os.Args[1:]))
}

// runProcess runs the command in arguments as this process was started: as
// a service when the Windows service manager started it, and otherwise until
// SIGTERM or SIGINT. It returns the exit code.
func runProcess(arguments []string) int {
	if len(arguments) > 0 && arguments[0] == moduleCommand {
		// Without the signals: go-plugin ignores SIGINT in a module, which the
		// agent stops itself, and SIGTERM keeps ending the process.
		return run(context.Background(), arguments, os.Getenv, os.Stdout, os.Stderr, builtInModules)
	}
	if len(arguments) > 0 && arguments[0] == "run" {
		if exitCode, isService := runAsWindowsService(arguments[1:]); isService {
			return exitCode
		}
	}
	// Never in a Windows service: Go also turns the event that tells services
	// a user logged off into SIGTERM, which would stop the agent.
	signalContext, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stopSignals()
	return run(signalContext, arguments, os.Getenv, os.Stdout, os.Stderr, builtInModules)
}

// run is main without the process: it runs the command in arguments until
// it ends or ctx is cancelled, and returns the exit code. modulesFor returns
// the built-in modules of an agent with the state folder given:
// builtInModules, outside tests.
func run(
	ctx context.Context, arguments []string, lookupEnvironment func(string) string, standardOutput, standardError io.Writer,
	modulesFor func(stateDirectory string) map[string]sdk.Constructor,
) int {
	if len(arguments) == 0 {
		writeUsage(standardError)
		return 2
	}
	logger := slog.New(newJSONHandler(standardOutput))
	switch arguments[0] {
	case "enroll":
		config, configError := agent.LoadEnrollConfig(arguments[1:], lookupEnvironment, standardError)
		if errors.Is(configError, flag.ErrHelp) {
			return 0
		}
		if configError != nil {
			logger.Error("invalid configuration", "error", configError)
			return 1
		}
		if enrollError := agent.Enroll(config, logger); enrollError != nil {
			logger.Error("enrolling failed", "error", enrollError)
			return 1
		}
		return 0
	case "run":
		// Nothing waits for the listener: the process stands on its own.
		return runAgent(ctx, arguments[1:], lookupEnvironment, logger, standardError, modulesFor, func() {})
	case agent.ReplaceContainerCommand:
		return agent.ReplaceContainer(ctx, agent.DockerSocketPath, arguments[1:], logger)
	case moduleCommand:
		return runModule(arguments[1:], modulesFor(""), standardError)
	default:
		writeUsage(standardError)
		return 2
	}
}

// runModule is the module command, with arguments after its name: it serves
// the built-in module that arguments name to the agent that started this
// process, and returns 0 once that agent ends the connection, or 2 for a
// missing or unknown module ID. It logs JSON to standardError, which must be
// the process's standard error from before plugin.Serve.
func runModule(arguments []string, modules map[string]sdk.Constructor, standardError io.Writer) int {
	logger := slog.New(newJSONHandler(standardError))
	if len(arguments) != 1 {
		logger.Error("the module command takes one module ID", "argumentCount", len(arguments))
		return 2
	}
	constructor, found := modules[arguments[0]]
	if !found {
		logger.Error("no built-in module has this ID", "module", arguments[0])
		return 2
	}
	plugin.Serve(constructor)
	return 0
}

// runAgent is the run command, with arguments after its name, the same for a
// process of its own and for a Windows service. It runs until ctx is
// cancelled or the agent fails, calls notifyListening once the agent listens
// for the hub, and returns the exit code: 0 for a requested stop (or -help),
// 1 for an error, and replacedExitCode after an update. modulesFor returns the
// built-in modules, as run takes it, which the agent runs as the hub enables
// them.
func runAgent(
	ctx context.Context, arguments []string, lookupEnvironment func(string) string, logger *slog.Logger, usageOutput io.Writer,
	modulesFor func(stateDirectory string) map[string]sdk.Constructor, notifyListening func(),
) int {
	config, configError := agent.LoadRunConfig(arguments, lookupEnvironment, usageOutput)
	if errors.Is(configError, flag.ErrHelp) {
		return 0
	}
	if configError != nil {
		logger.Error("invalid configuration", "error", configError)
		return 1
	}
	return exitCodeOf(ctx, agent.Run(ctx, config, modulesFor(config.StateDirectory), logger, notifyListening), logger)
}

// exitCodeOf returns the exit code of an agent that agent.Run ended with
// runError, and logs how it ended. If a stop was requested too, by the end of
// ctx, an update that has replaced the agent is an ordinary stop: the new
// version starts when the service is started again.
func exitCodeOf(ctx context.Context, runError error, logger *slog.Logger) int {
	switch {
	case errors.Is(runError, agent.ErrReplaced) && ctx.Err() == nil:
		logger.Info("restarting for an update: the agent ends as if it had failed, and the service manager starts the new version", "exitCode", replacedExitCode)
		return replacedExitCode
	case runError != nil && !errors.Is(runError, agent.ErrReplaced):
		logger.Error("agent stopped with an error", "error", runError)
		return 1
	}
	logger.Info("agent stopped")
	return 0
}

// newJSONHandler returns the handler of the agent's log, one JSON object per
// record at info and above, written to output.
func newJSONHandler(output io.Writer) slog.Handler {
	return slog.NewJSONHandler(output, &slog.HandlerOptions{Level: slog.LevelInfo})
}

func writeUsage(standardError io.Writer) {
	// Nothing can be done about a failed write to standard error.
	_, _ = io.WriteString(standardError, usage)
}
