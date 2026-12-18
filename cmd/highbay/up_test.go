package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goadesign/highbay/internal/depinstall"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpStartsRegisteredCompanionsInOrder(t *testing.T) {
	dir := upTestEnvironment(t)
	rt := testProjectRuntimeAt(dir)
	expired := expiredProjectStateFixture(t, rt)
	active := expiredProjectStateFixture(t, rt)
	var events []string
	require.NoError(t, os.Mkdir(filepath.Join(dir, ".cursor"), 0o700))
	t.Setenv("ANTHROPIC_API_KEY", "provider-sentinel")
	hcPath := filepath.Join(dir, "hc")
	chorus := filepath.Join(dir, "chorus")
	require.NoError(t, os.WriteFile(hcPath, []byte("#!/bin/sh\nprintf 'hc %s\\n' \"$*\"\n"), 0o755))
	require.NoError(t, os.WriteFile(chorus, []byte(`#!/bin/sh
if [ "$1" = status ]; then
    printf '%s\n' '{"base_url":"http://localhost:9550","version":"v1.11.3"}'
    exit 0
fi
printf 'chorus %s no_setup=%s key=%s hc=%s\n' "$*" "$CHORUS_NO_SETUP" "${ANTHROPIC_API_KEY:-unset}" "$(command -v hc)"
`), 0o755))
	var out bytes.Buffer
	require.NoError(t, rt.up(true, &out, func(_ context.Context, opts depinstall.Options) (depinstall.Tools, error) {
		assert.True(t, opts.Yes)
		assert.Same(t, os.Stdin, opts.Input)
		assert.Equal(t, dir, opts.InstallDir)
		assert.True(t, filepath.IsAbs(opts.HighbayPath))
		return depinstall.Tools{
			HC: hcPath, Chorus: depinstall.Executable{Path: chorus, Version: depinstall.ChorusStartupMinimum},
		}, nil
	}, nil, func() (setupEnvironment, error) {
		return testSetupEnvironment(dir), nil
	}, func(_ context.Context, _ string, _ []string) (herdrDownClient, error) {
		terminals := []hc.Terminal{
			{Address: "t-active", State: hc.StateLive, Labels: map[string]string{
				"highbay.project": active.Record.ID, "highbay.managed": "true",
			}},
			{Address: "remote/t-expired", State: hc.StateLive, Labels: map[string]string{
				"highbay.project": expired.Record.ID, "highbay.managed": "true",
			}},
		}
		return &fakeHerdrDownClient{events: &events, terminals: terminals}, nil
	}))
	lines := []string{
		"Installed the /highbay skill", "hc server start",
		"chorus up no_setup=1 key=unset hc=" + hcPath,
		"Removed stale state for deleted project " + expired.Record.Directory + ".",
		"Highbay is ready",
	}
	last := -1
	for _, line := range lines {
		at := strings.Index(out.String(), line)
		assert.Greater(t, at, last, "%q in order in %s", line, out.String())
		last = at
	}
	assert.NoDirExists(t, expired.Dir)
	assert.DirExists(t, active.Dir)
	assert.Equal(t, []string{"hc.list:live", "hc.close"}, events)
}

// TestUpNoDepsPreservesNewerChorus covers a stale first PATH entry and a
// compatible local binary whose running daemon is newer still.
func TestUpNoDepsPreservesNewerChorus(t *testing.T) {
	dir := upTestEnvironment(t)
	oldBin := t.TempDir()
	t.Setenv("PATH", oldBin)
	t.Setenv("HIGHBAY_NO_DEPS", "1")
	t.Setenv("HIGHBAY_NO_SETUP", "1")
	commands := filepath.Join(dir, "chorus-commands")
	t.Setenv("TEST_CHORUS_COMMANDS", commands)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "hc"), []byte("#!/bin/sh\nexit 0\n"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(oldBin, "chorus"), []byte(`#!/bin/sh
printf 'old %s\n' "$*" >> "$TEST_CHORUS_COMMANDS"
printf 'chorus v1.3.3\n'
`), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "chorus"), []byte(`#!/bin/sh
printf 'local %s\n' "$*" >> "$TEST_CHORUS_COMMANDS"
case "$1" in
    version) printf 'chorus v1.14.0\n' ;;
    status) printf '%s\n' '{"base_url":"http://localhost:9550","version":"v1.15.0"}' ;;
    *) exit 1 ;;
esac
`), 0o755))
	require.NoError(t, testProjectRuntimeAt(dir).up(false, io.Discard,
		func(context.Context, depinstall.Options) (depinstall.Tools, error) {
			t.Fatal("HIGHBAY_NO_DEPS invoked the installer")
			return depinstall.Tools{}, nil
		}, nil, processSetupEnvironment, unexpectedUpSweepDial(t)))
	log, err := os.ReadFile(commands)
	require.NoError(t, err)
	assert.Equal(t, "old version\nlocal version\nlocal status -json\n", string(log))
}

// TestUpNeedsGuardedChorusForAnUpgrade keeps a legacy CLI out of the lifecycle
// command, including when a newer daemon arrives between status and startup.
func TestUpNeedsGuardedChorusForAnUpgrade(t *testing.T) {
	for _, mode := range []string{"installed", "missing", "install with consent"} {
		t.Run(mode, func(t *testing.T) {
			dir := upTestEnvironment(t)
			legacyDir := t.TempDir()
			t.Setenv("PATH", legacyDir)
			t.Setenv("HIGHBAY_NO_SETUP", "1")
			hcPath := filepath.Join(dir, "hc")
			commands := filepath.Join(dir, "commands")
			state := filepath.Join(dir, "running-version")
			t.Setenv("TEST_CHORUS_COMMANDS", commands)
			t.Setenv("TEST_CHORUS_VERSION", state)
			legacy := filepath.Join(legacyDir, "chorus")
			guarded := filepath.Join(dir, "chorus")
			require.NoError(t, os.WriteFile(hcPath, []byte("#!/bin/sh\nexit 0\n"), 0o755))
			require.NoError(t, os.WriteFile(legacy, []byte(`#!/bin/sh
printf 'legacy %s\n' "$*" >> "$TEST_CHORUS_COMMANDS"
case "$1" in
    version) printf 'chorus v1.14.0\n' ;;
    status)
        printf '%s\n' '{"base_url":"http://localhost:9550","version":"v1.11.3"}'
        printf 'v1.15.0\n' > "$TEST_CHORUS_VERSION" ;;
    up) printf 'v1.14.0\n' > "$TEST_CHORUS_VERSION" ;;
    *) exit 1 ;;
esac
`), 0o755))
			guardedScript := []byte(`#!/bin/sh
printf 'guarded %s\n' "$*" >> "$TEST_CHORUS_COMMANDS"
case "$1" in
    version) printf 'chorus v1.14.1\n' ;;
    up)
        IFS= read -r running < "$TEST_CHORUS_VERSION"
        if [ "$running" = v1.15.0 ]; then
            printf '%s\n' 'Chorus v1.15.0 is running at http://localhost:9550' >&2
            exit 1
        fi
        printf 'v1.14.1\n' > "$TEST_CHORUS_VERSION" ;;
    *) exit 1 ;;
esac
`)
			if mode == "installed" {
				require.NoError(t, os.WriteFile(guarded, guardedScript, 0o755))
			}
			noDeps := mode != "install with consent"
			if noDeps {
				t.Setenv("HIGHBAY_NO_DEPS", "1")
			}
			installed := false
			var out bytes.Buffer
			err := testProjectRuntimeAt(dir).up(!noDeps, &out,
				func(context.Context, depinstall.Options) (depinstall.Tools, error) {
					require.False(t, noDeps)
					return depinstall.Tools{
						HC: hcPath, Chorus: depinstall.Executable{Path: legacy, Version: "v1.14.0"},
					}, nil
				}, func(_ context.Context, opts depinstall.Options) (depinstall.Executable, error) {
					require.False(t, noDeps)
					assert.True(t, opts.Yes)
					assert.Equal(t, dir, opts.InstallDir)
					installed = true
					return depinstall.Executable{Path: guarded, Version: depinstall.ChorusStartupMinimum},
						os.WriteFile(guarded, guardedScript, 0o755)
				}, processSetupEnvironment, unexpectedUpSweepDial(t))
			log, readErr := os.ReadFile(commands)
			require.NoError(t, readErr)
			switch mode {
			case "missing":
				require.ErrorContains(t, err, "requires an installed Chorus v1.14.1 or later")
				assert.Equal(t, "legacy version\nlegacy status -json\n", string(log))
			case "installed":
				assert.ErrorContains(t, err, "start Chorus: exit status 1")
				assert.Equal(t, "legacy version\nlegacy status -json\nguarded version\nguarded up\n", string(log))
			case "install with consent":
				assert.ErrorContains(t, err, "start Chorus: exit status 1")
				assert.Equal(t, "legacy status -json\nguarded up\n", string(log))
			}
			if mode != "missing" {
				assert.Contains(t, out.String(), "Chorus v1.15.0 is running")
			}
			assert.Equal(t, !noDeps, installed)
			running, readErr := os.ReadFile(state)
			require.NoError(t, readErr)
			assert.Equal(t, "v1.15.0\n", string(running))
		})
	}
}

func TestUpDependencyFailureAndDependencyOnlySkipSetup(t *testing.T) {
	for _, tc := range []struct {
		name    string
		noStart string
		refusal error
	}{
		{name: "installation declined", refusal: errors.New("installation declined")},
		{name: "dependency-only", noStart: "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := upTestEnvironment(t)
			t.Setenv("HIGHBAY_NO_START", tc.noStart)
			called := false
			err := testProjectRuntimeAt(dir).up(false, io.Discard, func(_ context.Context, opts depinstall.Options) (depinstall.Tools, error) {
				called = true
				assert.False(t, opts.Yes)
				return depinstall.Tools{}, tc.refusal
			}, nil, func() (setupEnvironment, error) {
				t.Error("setup ran before dependency consent or with HIGHBAY_NO_START")
				return setupEnvironment{}, errors.New("unexpected setup")
			}, unexpectedUpSweepDial(t))
			assert.True(t, called)
			assert.ErrorIs(t, err, tc.refusal)
			_, err = os.Stat(filepath.Join(dir, ".agents"))
			assert.ErrorIs(t, err, os.ErrNotExist)
		})
	}
}

func TestUpSkipsSetupAndServicesWhenExplicitlyDisabled(t *testing.T) {
	dir := upTestEnvironment(t)
	t.Setenv("HIGHBAY_NO_DEPS", "1")
	t.Setenv("HIGHBAY_NO_START", "1")
	// No install directory is needed when both phases are skipped.
	t.Setenv("HIGHBAY_INSTALL_DIR", "relative")
	require.NoError(t, testProjectRuntimeAt(dir).runUp([]string{"--yes"}, io.Discard))
	require.NoError(t, testProjectRuntimeAt(dir).runUp([]string{"-y"}, io.Discard))
}

// TestUpBuildToolOptionsGiveToolSpecificSetupCommand checks these options
// enter the compiler installer before companion setup or startup.
func TestUpBuildToolOptionsGiveToolSpecificSetupCommand(t *testing.T) {
	for _, tool := range []string{"protobuf", "temporal"} {
		t.Run(tool, func(t *testing.T) {
			toolPath := os.Getenv("PATH")
			dir := upTestEnvironment(t)
			t.Setenv("PATH", toolPath)
			rt := testProjectRuntimeAt(dir)
			err := rt.runUp([]string{"-" + tool}, io.Discard)
			require.ErrorContains(t, err, "highbay up -"+tool+" -yes")
			assert.NoDirExists(t, filepath.Join(dir, "highbay", "operator"))
		})
	}
}

func TestUpNamesTheSkipWhenSetupFails(t *testing.T) {
	dir := upTestEnvironment(t)
	config := filepath.Join(dir, ".cursor", "mcp.json")
	writeTestFile(t, config, "{")
	err := testProjectRuntimeAt(dir).up(false, io.Discard, func(context.Context, depinstall.Options) (depinstall.Tools, error) {
		return depinstall.Tools{}, nil
	}, nil, func() (setupEnvironment, error) {
		return testSetupEnvironment(dir), nil
	}, unexpectedUpSweepDial(t))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "parse JSON in "+config)
	assert.Contains(t, err.Error(), "set HIGHBAY_NO_SETUP=1 to skip setup")
}

// TestStartupSweepKeepsStateWhenHerdrCannotBeInspected verifies startup does
// not retire a record whose managed terminal ownership cannot be checked.
func TestStartupSweepKeepsStateWhenHerdrCannotBeInspected(t *testing.T) {
	rt := testProjectRuntimeAt(physicalDownTestDir(t))
	state := expiredProjectStateFixture(t, rt)
	var out bytes.Buffer
	err := rt.sweepStartupState(t.Context(), &out, "/fake/hc",
		func(context.Context, string, []string) (herdrDownClient, error) {
			return nil, os.ErrPermission
		})
	require.ErrorIs(t, err, os.ErrPermission)
	assert.DirExists(t, state.Dir)
	assert.Empty(t, out.String())
}

// unexpectedUpSweepDial fails if a path that never starts services tries maintenance.
func unexpectedUpSweepDial(t *testing.T) func(context.Context, string, []string) (herdrDownClient, error) {
	t.Helper()
	return func(context.Context, string, []string) (herdrDownClient, error) {
		t.Error("Herdr maintenance ran before startup completed")
		return nil, errors.New("unexpected maintenance")
	}
}

func TestUpDependencyDiscoveryUsesOnlyDurableNPMCompanions(t *testing.T) {
	cacheRoot, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	npxInstall := filepath.Join(cacheRoot, "_npx", "key")
	npmBin := filepath.Join(npxInstall, "node_modules", ".bin")
	require.NoError(t, os.MkdirAll(npmBin, 0o700))
	launcher := filepath.Join(npxInstall, "node_modules", "@goadesign", "highbay", "bin", "highbay.js")
	alias := filepath.Join(t.TempDir(), "npx-cache")
	require.NoError(t, os.Symlink(cacheRoot, alias))
	aliasBin := filepath.Join(alias, "_npx", "key", "node_modules", ".bin")
	for _, tc := range []struct {
		name, launcher, bin string
		persistent          bool
		removeNPMBin        bool
	}{
		{name: "global", launcher: "/installed/highbay.js", bin: npmBin, persistent: true},
		{name: "npx", launcher: launcher, bin: npmBin, removeNPMBin: true},
		{name: "symlinked npx cache", launcher: launcher, bin: aliasBin, removeNPMBin: true},
		{name: "Windows npx", launcher: `C:\cache\_npx\key\highbay.js`, bin: npmBin},
		{name: "absent", bin: npmBin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := filepath.Join(t.TempDir(), "companions")
			other := filepath.Join(t.TempDir(), "native")
			sep := string(os.PathListSeparator)
			path := strings.Join([]string{cache, tc.bin, other, cache}, sep)
			t.Setenv("HIGHBAY_NPM_LAUNCHER", tc.launcher)
			t.Setenv("HIGHBAY_COMPANION_BIN_DIR", cache)
			t.Setenv("PATH", path)
			want := tc.bin + sep + other
			switch {
			case tc.persistent:
				want = path
			case tc.removeNPMBin:
				want = other
			}

			refused := errors.New("installation declined")
			_, err := ensureUpDependencies(t.Context(), depinstall.Options{},
				func(context.Context, depinstall.Options) (depinstall.Tools, error) {
					assert.Equal(t, want, os.Getenv("PATH"))
					return depinstall.Tools{}, refused
				})
			assert.ErrorIs(t, err, refused)
			assert.Equal(t, path, os.Getenv("PATH"))
		})
	}
}

func TestUpClosedInputCannotPrompt(t *testing.T) {
	devNull, err := os.Open(os.DevNull)
	require.NoError(t, err)
	assert.False(t, upInteractive(devNull))
	require.NoError(t, devNull.Close())
}

// upTestEnvironment isolates the real setup path from local coding-agent files.
func upTestEnvironment(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	for _, name := range []string{
		"CLAUDE_CONFIG_DIR", "CODEX_HOME", "COPILOT_HOME", "HERDR_APP_HOME", "XDG_CONFIG_HOME",
		"HIGHBAY_NO_START", "HIGHBAY_NO_SETUP", "HIGHBAY_NO_DEPS", "HIGHBAY_NPM_LAUNCHER",
		"HIGHBAY_COMPANION_BIN_DIR",
	} {
		t.Setenv(name, "")
	}
	// The subprocess start test proves the installed hc does not need to be on PATH.
	t.Setenv("PATH", "")
	t.Setenv("HIGHBAY_INSTALL_DIR", dir)
	return dir
}
