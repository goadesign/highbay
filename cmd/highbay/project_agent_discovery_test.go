// These tests exercise the picker discovery commands against local fixture
// executables without using any installed client's credentials or configuration.
package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestInstalledTeamOptions checks the CLI arguments, separate authentication
// and catalog results, and the model-specific effort returned to the picker.
func TestInstalledTeamOptions(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	writeAgentProbeFixture(t, bin, "codex", `case "$*" in
"--help") printf '%s\n' "-c, --config KEY" "--model MODEL" "--dangerously-bypass-approvals-and-sandbox" ;;
"debug models") printf '%s\n' '{"models":[{"slug":"first","display_name":"First model","visibility":"list","default_reasoning_level":"high","supported_reasoning_levels":[{"effort":"high"}]},{"slug":"second","visibility":"list","supported_reasoning_levels":[{"effort":"medium"}]},{"slug":"internal","visibility":"hide"}]}' ;;
"login status") printf '%s\n' 'fixture startup note' 'Not logged in' >&2; exit 1 ;;
*) exit 2 ;;
esac`)
	writeAgentProbeFixture(t, bin, "claude", `case "$*" in
"--help") printf '%s\n' "--bare" "--model MODEL" "--effort LEVEL (low, medium, high)" ;;
"--bare --print --verbose --input-format stream-json --output-format stream-json --no-session-persistence")
  IFS= read -r input
  [ "$input" = '{"type":"control_request","request_id":"highbay-discovery","request":{"subtype":"initialize"}}' ] || exit 2
  printf '%s\n' '{"type":"system"}' '{"type":"control_response","response":{"subtype":"success","request_id":"highbay-discovery","response":{"models":[{"value":"default","displayName":"Default (recommended)","resolvedModel":"fixture-default","supportedEffortLevels":["low","high"]},{"value":"opus","displayName":"Opus","supportedEffortLevels":["high","max"]}]}}}'
  ;;
"auth status --json") printf '%s\n' '{"loggedIn":true,"email":"fixture@example.com"}' ;;
*) exit 2 ;;
esac`)
	writeAgentProbeFixture(t, bin, "agy", `case "$*" in
"--help") printf '%s\n' "--model MODEL" "--effort Reasoning effort for the current CLI session (low|medium|high|xhigh|max)" "--dangerously-skip-permissions" >&2 ;;
"models") printf '%s\t%s\n' 'agent-model-high' 'Agent Model (High)' 'agent-model' 'Agent Model' ;;
*) exit 2 ;;
esac`)
	writeAgentProbeFixture(t, bin, "agent", `case "$*" in
"--help") printf '%s\n' "--model MODEL" "--yolo" ;;
"--list-models") printf '%s\n' "Available models" "cursor-model - Cursor Model" ;;
"status --format json") printf '%s\n' '{"unexpected":true}' ;;
*) exit 2 ;;
esac`)
	writeAgentProbeFixture(t, bin, "opencode", `case "$*" in
"--help") printf '%s\n' "opencode [command]" ;;
"run --help") printf '%s\n' "--model MODEL" ;;
"models") printf '%s\n' "local/fixture" ;;
*) exit 2 ;;
esac`)

	commands := teamCommands{run: runTeamCommand, agentEnv: []string{}}
	options, err := commands.discoverAgents(t.Context())
	require.NoError(t, err)
	require.Len(t, options, 5)

	codex, claude, antigravity, cursor, opencode := options[0], options[1], options[2], options[3], options[4]
	assert.Equal(t, "codex", codex.Client)
	assert.Equal(t, filepath.Join(bin, "codex"), codex.Program)
	assert.True(t, codex.YoloSupported)
	assert.Equal(t, "reported", codex.CatalogStatus)
	assert.Equal(t, "signed_out", codex.SignInStatus)
	assert.Equal(t, "codex login", *codex.LoginCommand)
	require.Len(t, codex.Models, 2)
	assert.Equal(t, "First model", codex.Models[0].DisplayName)
	assert.Equal(t, []string{"high"}, codex.Models[0].Efforts)
	assert.Equal(t, "high", *codex.Models[0].DefaultEffort)
	assert.Equal(t, []string{"medium"}, codex.Models[1].Efforts)
	assert.Empty(t, codex.DefaultEfforts)

	assert.Equal(t, "claude", claude.Client)
	assert.Equal(t, "reported", claude.CatalogStatus)
	assert.Equal(t, "signed_in", claude.SignInStatus)
	require.Len(t, claude.Models, 2)
	assert.Equal(t, "default", claude.Models[0].ID)
	assert.Equal(t, "fixture-default", *claude.Models[0].ResolvedModel)
	assert.Equal(t, []string{"low", "high"}, claude.Models[0].Efforts)
	assert.Equal(t, []string{"low", "high"}, claude.DefaultEfforts)
	assert.Equal(t, []string{"high", "max"}, claude.Models[1].Efforts)

	assert.Equal(t, "antigravity", antigravity.Client)
	assert.True(t, antigravity.ThinkingSupported)
	assert.Equal(t, "unknown", antigravity.SignInStatus)
	assert.Nil(t, antigravity.LoginCommand)
	agyEfforts := []string{"low", "medium", "high", "xhigh", "max"}
	assert.Equal(t, agyEfforts, antigravity.DefaultEfforts)
	assert.Equal(t, []*genhighbay.InstalledAgentModel{
		{ID: "agent-model-high", DisplayName: "Agent Model (High)", Efforts: []string{}},
		{ID: "agent-model", DisplayName: "Agent Model", Efforts: agyEfforts},
	}, antigravity.Models)

	assert.Equal(t, "cursor", cursor.Client)
	assert.Equal(t, "reported", cursor.CatalogStatus)
	assert.Equal(t, "unknown", cursor.SignInStatus)
	assert.Equal(t, "agent login", *cursor.LoginCommand)
	assert.Equal(t, []*genhighbay.InstalledAgentModel{{ID: "cursor-model", DisplayName: "Cursor Model", Efforts: []string{}}}, cursor.Models)

	assert.Equal(t, "opencode", opencode.Client)
	assert.Equal(t, "reported", opencode.CatalogStatus)
	assert.Equal(t, []*genhighbay.InstalledAgentModel{{ID: "local/fixture", DisplayName: "local/fixture", Efforts: []string{}}}, opencode.Models)
}

// TestAgentCatalogFallbackAndEmptyResults distinguishes a failed catalog
// from a successful empty catalog while retaining independent sign-in results.
func TestAgentCatalogFallbackAndEmptyResults(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	writeAgentProbeFixture(t, bin, "claude", `case "$*" in
"--help") printf '%s\n' "--bare" "--model MODEL" "--effort LEVEL" "  (low, medium, high)" ;;
"auth status --json") printf '%s\n' '{"loggedIn":false}'; exit 1 ;;
*) exit 2 ;;
esac`)
	writeAgentProbeFixture(t, bin, "codex", `case "$*" in
"--help") printf '%s\n' "--model MODEL" ;;
"debug models") printf '%s\n' '{"models":[]}' ;;
"login status") printf '%s\n' 'Unable to read configuration' >&2; exit 1 ;;
*) exit 2 ;;
esac`)
	writeAgentProbeFixture(t, bin, "agy", `case "$*" in
"--help") printf '%s\n' "--model MODEL" ;;
"models") printf '%s\n' "Could not list models" ;;
*) exit 2 ;;
esac`)
	writeAgentProbeFixture(t, bin, "cursor-agent", `case "$*" in
"--help") printf '%s\n' "--model MODEL" ;;
"--list-models") printf '%s\n' "Available models" ;;
"status --format json") printf '%s\n' '{"isAuthenticated":false}'; exit 1 ;;
*) exit 2 ;;
esac`)

	commands := teamCommands{run: runTeamCommand, agentEnv: []string{}}
	options, err := commands.discoverAgents(t.Context())
	require.NoError(t, err)
	require.Len(t, options, 4)
	assert.Equal(t, "reported", options[0].CatalogStatus)
	assert.Equal(t, []*genhighbay.InstalledAgentModel{}, options[0].Models)
	assert.Equal(t, "unknown", options[0].SignInStatus)
	assert.Equal(t, "fallback", options[1].CatalogStatus)
	assert.Equal(t, "signed_out", options[1].SignInStatus)
	claudeEfforts := []string{"low", "medium", "high"}
	assert.Equal(t, claudeEfforts, options[1].DefaultEfforts)
	assert.Equal(t, []*genhighbay.InstalledAgentModel{
		{ID: "default", DisplayName: "Default", Efforts: claudeEfforts},
		{ID: "opus", DisplayName: "Opus", Efforts: claudeEfforts},
		{ID: "sonnet", DisplayName: "Sonnet", Efforts: claudeEfforts},
		{ID: "haiku", DisplayName: "Haiku", Efforts: claudeEfforts},
	}, options[1].Models)
	assert.Equal(t, "unavailable", options[2].CatalogStatus)
	assert.Equal(t, []*genhighbay.InstalledAgentModel{}, options[2].Models)
	assert.Equal(t, "reported", options[3].CatalogStatus)
	assert.Equal(t, []*genhighbay.InstalledAgentModel{}, options[3].Models)
	assert.Equal(t, "signed_out", options[3].SignInStatus)
}

// TestAgentDiscoveryKeepsInstalledClients verifies slow and failed option
// checks keep executables visible while independent results remain usable.
func TestAgentDiscoveryKeepsInstalledClients(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	for _, client := range []string{"codex", "agy", "cursor-agent"} {
		writeAgentProbeFixture(t, bin, client, "exit 2")
	}
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		commands := teamCommands{
			run: func(ctx context.Context, _ []string, _ string, program string, args ...string) ([]byte, error) {
				ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
				defer cancel()
				switch args[0] {
				case "--help":
					if filepath.Base(program) == "codex" {
						timer := time.NewTimer(6 * time.Second)
						defer timer.Stop()
						select {
						case <-timer.C:
						case <-ctx.Done():
							return nil, ctx.Err()
						}
					}
					if filepath.Base(program) != "agy" {
						return []byte("--model MODEL"), nil
					}
				case "debug":
					return []byte(`{"models":[]}`), nil
				case "status":
					return []byte(`{"isAuthenticated":true}`), nil
				}
				<-ctx.Done()
				return nil, ctx.Err()
			},
		}
		options, err := commands.discoverAgents(t.Context())
		require.NoError(t, err)
		assert.Equal(t, 20*time.Second, time.Since(started))
		require.Len(t, options, 3)
		assert.Equal(t, "codex", options[0].Client)
		assert.Equal(t, "reported", options[0].LaunchOptionsStatus)
		assert.Equal(t, "reported", options[0].CatalogStatus)
		assert.Equal(t, "unknown", options[0].SignInStatus)
		assert.Equal(t, "antigravity", options[1].Client)
		assert.Equal(t, "unavailable", options[1].LaunchOptionsStatus)
		assert.Equal(t, "cursor", options[2].Client)
		assert.Equal(t, "unavailable", options[2].CatalogStatus)
		assert.Equal(t, "signed_in", options[2].SignInStatus)
	})
}

// TestInstalledAgentsLaunchArgs checks that the single installed-agent help
// probe records --no-daemon only for Codex builds that advertise it, leaves
// older Codex and non-Codex clients without it, and fails admission when Codex
// help cannot be read instead of silently falling back to a shared daemon.
func TestInstalledAgentsLaunchArgs(t *testing.T) {
	t.Run("codex advertising --no-daemon records it once while non-codex ignores it", func(t *testing.T) {
		bin := t.TempDir()
		t.Setenv("PATH", bin)
		writeAgentProbeFixture(t, bin, "codex", `case "$*" in
"--help") printf '%s\n' "Usage: codex [OPTIONS]" "  --no-daemon  Run without shared daemon" "  --model MODEL" ;;
*) exit 2 ;;
esac`)
		writeAgentProbeFixture(t, bin, "claude", `case "$*" in
"--help") printf '%s\n' "--no-daemon" "--model MODEL" ;;
*) exit 2 ;;
esac`)
		commands := teamCommands{run: runTeamCommand, agentEnv: []string{}}
		agents, err := commands.installedAgents(t.Context())
		require.NoError(t, err)
		require.Len(t, agents, 2)
		assert.Equal(t, "unavailable", agents[0].Option.LaunchOptionsStatus)
		codex, err := commands.checkAgentOptions(t.Context(), agents[0])
		require.NoError(t, err)
		assert.Equal(t, []string{"--no-daemon"}, codex.LaunchArgs)
		claude, err := commands.checkAgentOptions(t.Context(), agents[1])
		require.NoError(t, err)
		assert.Empty(t, claude.LaunchArgs)
	})

	t.Run("older codex without --no-daemon leaves launch args empty", func(t *testing.T) {
		bin := t.TempDir()
		t.Setenv("PATH", bin)
		writeAgentProbeFixture(t, bin, "codex", `case "$*" in
"--help") printf '%s\n' "Usage: codex [OPTIONS]" "  --model MODEL" ;;
*) exit 2 ;;
esac`)
		commands := teamCommands{run: runTeamCommand, agentEnv: []string{}}
		agents, err := commands.installedAgents(t.Context())
		require.NoError(t, err)
		require.Len(t, agents, 1)
		codex, err := commands.checkAgentOptions(t.Context(), agents[0])
		require.NoError(t, err)
		assert.Empty(t, codex.LaunchArgs)
	})

	t.Run("broken codex help probe fails instead of launching without isolation", func(t *testing.T) {
		bin := t.TempDir()
		t.Setenv("PATH", bin)
		writeAgentProbeFixture(t, bin, "codex", "exit 2")
		commands := teamCommands{run: runTeamCommand, agentEnv: []string{}}
		agents, err := commands.installedAgents(t.Context())
		require.NoError(t, err)
		require.Len(t, agents, 1)
		_, err = commands.checkAgentOptions(t.Context(), agents[0])
		require.Error(t, err)
	})
}

// writeAgentProbeFixture puts a controlled program on the tests' private PATH.
func writeAgentProbeFixture(t *testing.T, bin, name, script string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700))
}
