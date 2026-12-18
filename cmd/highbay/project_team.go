// This file binds herdr-core, Chorus and the installed coding agents at the
// executable's composition boundary.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/depinstall"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/goadesign/highbay/internal/modelsettings"
	"github.com/goadesign/highbay/internal/project"
)

type (
	// teamCommands runs the Chorus command and the coding agents' own
	// option probes. It keeps argv typed, closes stdin, and never returns
	// external output in errors. Every command runs with an explicit
	// environment.
	teamCommands struct {
		// resolveChorus selects a compatible Chorus executable when the team needs it.
		resolveChorus func(context.Context) (depinstall.Executable, error)
		// resolveChorusForStartup selects the executable allowed to start the daemon.
		resolveChorusForStartup func(context.Context, depinstall.Executable) (depinstall.Executable, error)
		// chorusStatus checks the daemon with the selected executable.
		chorusStatus func(context.Context, []string, string) (runningChorus, error)
		// run executes one bounded command. Only Claude's catalog supplies input.
		run func(ctx context.Context, env []string, input, program string, args ...string) ([]byte, error)
		// resolveHC optionally locates hc so auto-started Chorus daemons inherit its directory on PATH.
		resolveHC func() (string, error)
		// agentEnv is the environment of the coding agents' own programs:
		// the server's original login environment, unchanged, so each client
		// finds the user's sign-in and model provider settings.
		agentEnv []string
		// chorusEnv is the environment of Chorus commands: the highbay command's without any
		// model provider family (withoutProviderFamilies).
		chorusEnv []string
	}

	// coreTerminals adapts an hc.Client to project.TeamTerminals: the one
	// difference is that Attach returns the stream as the interface the team
	// relays through.
	coreTerminals struct {
		*hc.Client
	}

	// teamCommandExit reports a team program's non-zero exit without its output.
	teamCommandExit struct {
		code           int
		codexSignedOut bool
	}
)

// agentIdentityVariables are the variables herdr-core sets for every terminal
// it runs, describing that terminal. An agent must get the core's values for
// its own terminal, never the server's.
var agentIdentityVariables = []string{"TERM", "TERM_PROGRAM", "TERM_PROGRAM_VERSION", "COLORTERM"}

// Attach opens a viewer stream and returns it as the team's stream interface.
func (c coreTerminals) Attach(ctx context.Context, req hc.AttachRequest) (project.TerminalStream, error) {
	stream, err := c.Client.Attach(ctx, req)
	if err != nil {
		return nil, err
	}
	return stream, nil
}

// Error reports only the exit code.
func (e teamCommandExit) Error() string { return fmt.Sprintf("team command exited %d", e.code) }

// runTeamCommand bounds one command and keeps process output out of errors.
func runTeamCommand(ctx context.Context, env []string, input, program string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, program, args...)
	command.Env = env
	command.WaitDelay = time.Second
	if input != "" {
		command.Stdin = strings.NewReader(input)
	}
	var raw []byte
	var err error
	if len(args) > 0 && args[len(args)-1] == "--help" {
		// Some clients, including Antigravity, print successful help to stderr.
		raw, err = command.CombinedOutput()
	} else {
		raw, err = command.Output()
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			result := teamCommandExit{code: exit.ExitCode()}
			if result.code == 1 && filepath.Base(program) == "codex" &&
				slices.Equal(args, []string{"login", "status"}) {
				stderr := strings.TrimSpace(string(exit.Stderr))
				lastLine := stderr[strings.LastIndexByte(stderr, '\n')+1:]
				result.codexSignedOut = lastLine == "Not logged in"
			}
			return raw, result
		}
		return nil, fmt.Errorf("%s command failed", filepath.Base(program))
	}
	return raw, nil
}

// projectTeamDependencies binds the team's external effects to the server's
// original login environment. Nothing runs here: herdr-core is dialed and
// Chorus resolved when the team is first used.
func projectTeamDependencies(ctx context.Context, loginEnv []string) (project.TeamDependencies, error) {
	chorusEnv := withoutProviderFamilies(loginEnv)
	commands := teamCommands{
		resolveChorus: func(ctx context.Context) (depinstall.Executable, error) {
			installDir, err := upInstallDir()
			if err != nil {
				return depinstall.Executable{}, err
			}
			return depinstall.ResolveChorus(ctx, chorusEnv, installDir)
		},
		resolveChorusForStartup: func(ctx context.Context, checked depinstall.Executable) (depinstall.Executable, error) {
			installDir, err := upInstallDir()
			if err != nil {
				return depinstall.Executable{}, err
			}
			return depinstall.ResolveChorusForStartup(ctx, chorusEnv, installDir, checked)
		},
		chorusStatus: readRunningChorus, run: runServerTeamCommand, resolveHC: projectHerdrProgram,
		agentEnv: loginEnv, chorusEnv: chorusEnv,
	}
	return project.TeamDependencies{
		Lifetime:           ctx,
		DialTerminals:      dialTerminals(loginEnv),
		ConnectChorus:      commands.connectChorus,
		InstalledAgents:    commands.installedAgents,
		CheckAgentOptions:  commands.checkAgentOptions,
		DiscoverAgents:     commands.discoverAgents,
		PrepareWorkerTrust: bindPrepareWorkerTrust(loginEnv),
		AgentCommand:       buildAgentCommand,
		AgentEnv:           commands.managedAgentEnv,
		Shell:              os.Getenv("SHELL"),
	}, nil
}

// managedAgentEnv only changes how a new managed terminal finds Chorus. The
// role can still work through Highbay if it has no compatible Chorus CLI.
func (c teamCommands) managedAgentEnv(ctx context.Context, state *project.State) (map[string]string, error) {
	env := agentEnvironment(c.agentEnv)
	searchPath, hasPath := env["PATH"]
	if !hasPath {
		return env, nil
	}
	chorus, err := c.resolveChorus(ctx)
	if err != nil {
		return env, ctx.Err()
	}
	env["PATH"], err = state.ManagedChorusPath(searchPath, chorus.Path)
	return env, err
}

// dialTerminals returns the team's herdr-core dialer. Each dial finds the hc
// program and runs "hc connect" with env, which starts the core when none
// runs.
func dialTerminals(env []string) func(context.Context) (project.TeamTerminals, error) {
	return func(ctx context.Context) (project.TeamTerminals, error) {
		program, err := projectHerdrProgram()
		if err != nil {
			return nil, err
		}
		client, err := hc.Dial(ctx, hc.ExecConnector(program, env))
		if err != nil {
			return nil, err
		}
		return coreTerminals{client}, nil
	}
}

// buildAgentCommand builds the command line that starts choice's coding agent
// interactively with prompt as its first message. launchArgs carries internal
// CLI switches discovered from the executable's own help output (such as
// --no-daemon for Codex builds that support daemon isolation so each managed
// terminal keeps its own HC_TERMINAL_ID and Chorus binding). Each client spells
// its model, reasoning effort, unattended-permission and first-prompt switches
// differently; clients that take the prompt as a plain argument get "--" before
// it, so a prompt can never be read as a switch.
func buildAgentCommand(
	choice *genhighbay.RoleAgentChoice, launchArgs []string, prompt string,
) ([]string, error) {
	if choice == nil {
		return nil, errors.New("coding agent choice is required")
	}
	argv := []string{choice.Program}
	argv = append(argv, launchArgs...)
	if choice.Model != nil {
		argv = append(argv, "--model", *choice.Model)
	}
	var unattended string
	promptSwitch := "--"
	switch choice.Client {
	case "claude":
		unattended = "--dangerously-skip-permissions"
		if choice.Thinking != nil {
			argv = append(argv, "--effort", *choice.Thinking)
		}
	case "codex":
		unattended = "--dangerously-bypass-approvals-and-sandbox"
		if choice.Thinking != nil {
			argv = append(argv, "-c", "model_reasoning_effort="+strconv.Quote(*choice.Thinking))
		}
	case "antigravity":
		unattended, promptSwitch = "--dangerously-skip-permissions", "--prompt-interactive"
		if choice.Thinking != nil {
			argv = append(argv, "--effort", *choice.Thinking)
		}
	case "cursor":
		unattended = "--yolo"
	case "opencode":
		promptSwitch = "--prompt"
	default:
		return nil, fmt.Errorf("unknown coding agent client %q", choice.Client)
	}
	if choice.Yolo {
		if unattended == "" {
			return nil, fmt.Errorf("%s has no unattended permission mode", choice.Client)
		}
		argv = append(argv, unattended)
	}
	return append(argv, promptSwitch, prompt), nil
}

// agentEnvironment turns the server's login environment into the variables
// each agent's terminal starts with. It leaves out the variables that
// describe the server's own terminal: herdr-core supplies those for the
// agent's terminal.
func agentEnvironment(loginEnv []string) map[string]string {
	env := make(map[string]string, len(loginEnv))
	for _, entry := range loginEnv {
		name, value, found := strings.Cut(entry, "=")
		if !found || name == "" || strings.HasPrefix(name, "HC_") || slices.Contains(agentIdentityVariables, name) {
			continue
		}
		env[name] = value
	}
	return env
}

// runServerTeamCommand resolves a required team program at the external operation boundary
// (including ~/.local/bin for standalone companions) and runs it with env.
func runServerTeamCommand(ctx context.Context, env []string, input, program string, args ...string) ([]byte, error) {
	resolved, err := resolveServerCompanion(program)
	if err != nil {
		return nil, errors.New("required team program is unavailable on the server login PATH")
	}
	return runTeamCommand(ctx, env, input, resolved, args...)
}

// withoutProviderFamilies returns environ without any model provider family variable. The
// highbay command gives it to the programs that must never receive the shell's provider
// settings: Chorus and the browser opener. herdr-core and the agents it runs keep the
// environment unchanged.
func withoutProviderFamilies(environ []string) []string {
	_, rest := modelsettings.Split(environ)
	return rest
}

// takeProviderFamilies is serve's first step: it returns a copy of the server's original
// environment, for herdr-core and the agents only, and removes every model provider family
// from this process, so no later read or child takes a provider setting from it. Removal
// changes what children inherit, not the server's initial environment block.
func takeProviderFamilies() ([]string, error) {
	original := os.Environ()
	family, _ := modelsettings.Split(original)
	for _, kv := range family {
		name, _, _ := strings.Cut(kv, "=")
		if err := os.Unsetenv(name); err != nil {
			return nil, fmt.Errorf("remove model provider settings from the project server's environment: %w", err)
		}
	}
	return original, nil
}
