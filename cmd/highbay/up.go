// This file checks Highbay's dependencies, registers its coding-agent entry
// points, and starts the shared services used by project servers.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"github.com/goadesign/highbay/internal/depinstall"
	"github.com/goadesign/highbay/internal/selfexe"
)

const (
	// dependencySetupTimeout bounds system checks and both companion installations.
	dependencySetupTimeout = 10 * time.Minute
	// companionStartTimeout bounds one service command through readiness.
	companionStartTimeout = time.Minute
)

// runUp installs missing companions with the user's consent before registering
// Highbay and starting the services. The dependency-only path is also used
// when updating an installation whose services are already running.
func (runtime projectRuntime) runUp(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("up", flag.ContinueOnError)
	var yes bool
	protobuf := fs.Bool("protobuf", false, "Install the pinned protobuf compiler and Go plugins")
	temporal := fs.Bool("temporal", false, "Install the pinned Temporal development server")
	fs.BoolVar(&yes, "yes", false, "Install missing companion tools without asking")
	fs.BoolVar(&yes, "y", false, "Shorthand for -yes")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	if *protobuf || *temporal {
		toolsDir, err := runtime.localBuildToolsDir()
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), dependencySetupTimeout)
		defer cancel()
		opts := depinstall.Options{
			Input: os.Stdin, Output: stdout, Yes: yes, Interactive: upInteractive(os.Stdin),
		}
		for _, request := range []struct {
			needed bool
			tool   depinstall.BuildTool
		}{{*protobuf, depinstall.Protobuf}, {*temporal, depinstall.Temporal}} {
			if !request.needed {
				continue
			}
			if _, err := depinstall.ResolveBuildTools(ctx, toolsDir, request.tool, opts); err != nil {
				return err
			}
			if _, err := fmt.Fprintf(stdout, "Pinned %s tools are ready.\n", request.tool); err != nil {
				return err
			}
		}
		return nil
	}
	return runtime.up(yes, stdout, depinstall.Ensure, depinstall.InstallChorusForStartup,
		processSetupEnvironment, dialHerdrCore)
}

// up owns the order of installation, registration, and startup. ensure returns
// the verified companion paths, and setup reads the installed MCP executable
// and the user's configuration paths only if registration is needed.
func (runtime projectRuntime) up(
	yes bool,
	out io.Writer,
	ensure func(context.Context, depinstall.Options) (depinstall.Tools, error),
	installChorus func(context.Context, depinstall.Options) (depinstall.Executable, error),
	setup func() (setupEnvironment, error),
	dial func(context.Context, string, []string) (herdrDownClient, error),
) error {
	noDeps := os.Getenv("HIGHBAY_NO_DEPS") == "1"
	noStart := os.Getenv("HIGHBAY_NO_START") == "1"
	if noDeps && noStart {
		return nil
	}
	installDir, err := upInstallDir()
	if err != nil {
		return err
	}

	var tools depinstall.Tools
	opts := depinstall.Options{Input: os.Stdin, Output: out, Yes: yes, InstallDir: installDir}
	if !noDeps {
		// The installed path, never the file a bound release runs from.
		opts.HighbayPath, err = selfexe.Installed()
		if err != nil {
			return fmt.Errorf("locate Highbay executable: %w", err)
		}
		opts.Interactive = upInteractive(os.Stdin)
		ctx, cancel := context.WithTimeout(context.Background(), dependencySetupTimeout)
		tools, err = ensureUpDependencies(ctx, opts, ensure)
		cancel()
		if err != nil {
			return err
		}
	}
	if noStart {
		return nil
	}

	cleanEnv := withoutProviderFamilies(os.Environ())
	if noDeps {
		tools.HC, err = upCompanion("hc", installDir)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), dependencySetupTimeout)
		tools.Chorus, err = depinstall.ResolveChorus(ctx, cleanEnv, installDir)
		cancel()
		if err != nil {
			return err
		}
	}
	if os.Getenv("HIGHBAY_NO_SETUP") != "1" {
		env, err := setup()
		if err != nil {
			return err
		}
		if err := setupGlobal(env, out); err != nil {
			return fmt.Errorf("%w (fix that file and run highbay up again, or set HIGHBAY_NO_SETUP=1 to skip setup)", err)
		}
	}
	if err := startUpCompanion(tools.HC, os.Environ(), out, "server", "start"); err != nil {
		return fmt.Errorf("start Herdr Core: %w", err)
	}
	// Chorus can use the verified hc even when it lives outside the shell's PATH.
	chorusPath := append([]string{filepath.Dir(tools.HC)}, filepath.SplitList(os.Getenv("PATH"))...)
	chorusEnv := append(cleanEnv,
		"CHORUS_NO_SETUP=1", "PATH="+strings.Join(chorusPath, string(os.PathListSeparator)),
	)
	resolveStartup := func(ctx context.Context) (depinstall.Executable, error) {
		searchEnv := cleanEnv
		if !noDeps {
			searchEnv = append(slices.Clone(cleanEnv), "PATH="+persistentUpPath(os.Getenv("PATH")))
		}
		startup, err := depinstall.ResolveChorusForStartup(ctx, searchEnv, installDir, tools.Chorus)
		if err == nil || noDeps || ctx.Err() != nil {
			return startup, err
		}
		return installChorus(ctx, opts)
	}
	if err := startUpChorus(tools.Chorus, chorusEnv, out, resolveStartup); err != nil {
		return fmt.Errorf("start Chorus: %w", err)
	}
	if err := runtime.sweepStartupState(context.Background(), out, tools.HC, dial); err != nil {
		if _, writeErr := fmt.Fprintf(out, "Could not finish cleaning up state for deleted projects: %v\n", err); writeErr != nil {
			return errors.Join(err, writeErr)
		}
	}
	_, err = fmt.Fprintln(out, "Highbay is ready. Run highbay in your project folder.")
	return err
}

// startUpChorus starts a stopped daemon or explicitly upgrades an older one.
// Chorus checks for a newer daemon again under its lifecycle lock.
func startUpChorus(
	chorus depinstall.Executable, env []string, out io.Writer,
	resolveStartup func(context.Context) (depinstall.Executable, error),
) error {
	running, err := readRunningChorus(context.Background(), env, chorus.Path)
	if err != nil && !errors.Is(err, errChorusStopped) ||
		err == nil && semver.Compare(running.version, chorus.Version) >= 0 {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), dependencySetupTimeout)
	defer cancel()
	startup, err := resolveStartup(ctx)
	if err != nil {
		return err
	}
	return startUpCompanion(startup.Path, env, out, "up")
}

// sweepStartupState preserves projects whose managed local terminals are still
// running. It only needs a census once this account has project state to sweep.
func (runtime projectRuntime) sweepStartupState(
	ctx context.Context, out io.Writer, program string,
	dial func(context.Context, string, []string) (herdrDownClient, error),
) error {
	root, err := runtime.operatorRootCandidate("")
	if err != nil {
		return err
	}
	if _, err := os.Lstat(root); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}

	dialCtx, cancel := context.WithTimeout(ctx, companionProbeTimeout)
	client, err := dial(dialCtx, program, os.Environ())
	cancel()
	if err != nil {
		return fmt.Errorf("connect to Herdr Core: %w", err)
	}
	terms, listErr := listLiveLocalHerdrTerminals(ctx, client)
	if err := errors.Join(listErr, client.Close()); err != nil {
		return err
	}
	liveProjects := make(map[string]bool)
	for _, term := range terms {
		if id := term.Labels["highbay_project"]; id != "" {
			liveProjects[id] = true
		}
		if id := term.Labels["highbay.project"]; id != "" && term.Labels["highbay.managed"] == "true" {
			liveProjects[id] = true
		}
	}
	return sweepProjectState(ctx, out, root, liveProjects)
}

// upInstallDir resolves the directory used by the standalone installer.
func upInstallDir() (string, error) {
	dir := os.Getenv("HIGHBAY_INSTALL_DIR")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory: %w", err)
		}
		dir = filepath.Join(home, ".local", "bin")
	}
	if !filepath.IsAbs(dir) {
		return "", errors.New("HIGHBAY_INSTALL_DIR must be an absolute path")
	}
	return dir, nil
}

// upInteractive permits a prompt on a terminal. Non-interactive callers
// commonly close input with the null device, which is also a character device.
func upInteractive(input *os.File) bool {
	info, err := input.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err == nil && !os.SameFile(info, null)
}

// ensureUpDependencies filters temporary npm shims out of discovery in this
// CLI process, including the .bin directory npx added for its cached install.
// Global npm shims remain available for a persistent launcher.
func ensureUpDependencies(
	ctx context.Context,
	opts depinstall.Options,
	ensure func(context.Context, depinstall.Options) (depinstall.Tools, error),
) (tools depinstall.Tools, err error) {
	path, hadPath := os.LookupEnv("PATH")
	persistent := persistentUpPath(path)
	if !hadPath || persistent == path {
		return ensure(ctx, opts)
	}
	if err := os.Setenv("PATH", persistent); err != nil {
		return depinstall.Tools{}, fmt.Errorf("exclude temporary npm companions from PATH: %w", err)
	}
	defer func() { err = errors.Join(err, os.Setenv("PATH", path)) }()
	return ensure(ctx, opts)
}

// persistentUpPath removes temporary npm paths while selecting executables
// for an explicit Highbay startup with dependency management enabled.
func persistentUpPath(path string) string {
	launcher := strings.ReplaceAll(os.Getenv("HIGHBAY_NPM_LAUNCHER"), "\\", "/")
	companionDir := os.Getenv("HIGHBAY_COMPANION_BIN_DIR")
	cacheRoot, cacheInstall, transient := strings.Cut(launcher, "/_npx/")
	if !transient && (companionDir == "" || launcher != "") {
		return path
	}
	var npmBin string
	if key, _, ok := strings.Cut(cacheInstall, "/"); transient && ok && key != "" {
		npmBin = cacheRoot + "/_npx/" + key + "/node_modules/.bin"
	}
	temporary := make([]string, 0, 4)
	for _, bin := range []string{companionDir, filepath.FromSlash(npmBin)} {
		if bin == "" {
			continue
		}
		clean := filepath.Clean(bin)
		temporary = append(temporary, clean)
		if physical, err := filepath.EvalSymlinks(clean); err == nil && physical != clean {
			temporary = append(temporary, physical)
		}
	}
	dirs := slices.DeleteFunc(filepath.SplitList(path), func(dir string) bool {
		clean := filepath.Clean(dir)
		if slices.Contains(temporary, clean) {
			return true
		}
		physical, err := filepath.EvalSymlinks(clean)
		return err == nil && slices.Contains(temporary, physical)
	})
	return strings.Join(dirs, string(os.PathListSeparator))
}

// upCompanion locates a tool to start when the caller skipped dependency checks.
func upCompanion(name, dir string) (string, error) {
	program, err := exec.LookPath(name)
	if err == nil {
		return program, nil
	}
	program, err = exec.LookPath(filepath.Join(dir, name))
	if err != nil {
		return "", fmt.Errorf("find %s: %w (run highbay up to check and install dependencies)", name, err)
	}
	return program, nil
}

// startUpCompanion launches a shared service with no stdin and bounds waiting
// for its output, including when a background service retains the output pipe.
func startUpCompanion(exe string, env []string, out io.Writer, args ...string) error {
	return runCompanion(context.Background(), exe, env, out, args...)
}

// runCompanion executes a companion lifecycle command under parent, bounding its
// runtime by companionStartTimeout while honoring caller cancellation. When out
// is io.Discard, stderr is retained so non-zero exit errors remain diagnostic.
func runCompanion(parent context.Context, exe string, env []string, out io.Writer, args ...string) error {
	if err := parent.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(parent, companionStartTimeout)
	defer cancel()
	command := exec.CommandContext(ctx, exe, args...)
	command.WaitDelay = 2 * time.Second
	command.Env = env
	command.Stdout = out
	var discardedStderr strings.Builder
	if out == io.Discard {
		command.Stderr = &discardedStderr
	} else {
		command.Stderr = out
	}
	err := command.Run()
	if parentErr := parent.Err(); parentErr != nil {
		return parentErr
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%s %s did not finish within %s", filepath.Base(exe), strings.Join(args, " "), companionStartTimeout)
	}
	if err != nil && out == io.Discard {
		if msg := strings.TrimSpace(discardedStderr.String()); msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
	}
	return err
}
