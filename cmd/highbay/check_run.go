// This file is the composition root of `highbay check-run`, the hidden check
// helper role that highbay serve starts for each check_project and
// update_dependencies operation (see controlplane.RunCheckHelper).
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/gitenv"
)

// checkRunFlushTimeout bounds how long a check helper flushes its spans to a
// configured exporter after the operation, as highbay serve does at shutdown.
const checkRunFlushTimeout = 5 * time.Second

// goSettingsTimeLimit bounds one `go env` read, separately from the operation.
const goSettingsTimeLimit = 15 * time.Second

// errGoSettingsTimeLimit reports that `go env` outlived goSettingsTimeLimit
// while the operation was still running. It is not the cause the operation
// ended with, so RunCheckHelper reports Go as unavailable instead of the check
// as canceled.
var errGoSettingsTimeLimit = fmt.Errorf("Go did not report its settings within %s", goSettingsTimeLimit)

// runCheckRun runs `highbay check-run`: it selects the developer's Go
// toolchain and trace provider from the server's environment, runs
// the operation highbay serve sent on stdin, and flushes the helper's spans.
// It takes no arguments.
func (runtime projectRuntime) runCheckRun(args []string) (err error) {
	if len(args) != 0 {
		return fmt.Errorf("check-run takes no arguments, got %q", args)
	}
	tracerProvider, err := newTraceProvider(context.Background(), os.Stderr, os.Getenv)
	if err != nil {
		return err
	}
	defer func() {
		flushCtx, cancel := context.WithTimeout(context.Background(), checkRunFlushTimeout)
		defer cancel()
		err = errors.Join(err, tracerProvider.Shutdown(flushCtx))
	}()
	return controlplane.RunCheckHelper(checkGoToolchain, tracerProvider, os.Stdin, os.Stdout)
}

// checkGoToolchain reads the developer's local Go settings for RunCheckHelper
// within goSettingsTimeLimit.
func checkGoToolchain(operation context.Context) (controlplane.CheckGo, error) {
	return readGoToolchain(operation, goSettingsTimeLimit)
}

// readGoToolchain reads the developer's local Go settings with
// controlplane.ReadGoEnv, under operation and within limit. Only module
// preparation receives the Go module proxy and authentication configuration.
// When the operation ends the read, the error wraps the cause the operation
// ended with; when limit ends the read first, it wraps errGoSettingsTimeLimit
// instead. A failure
// `go env` reports on its own, including a missing go command, stays that
// failure even if the operation ends afterwards.
func readGoToolchain(operation context.Context, limit time.Duration) (controlplane.CheckGo, error) {
	read, cancel := context.WithTimeoutCause(operation, limit, errGoSettingsTimeLimit)
	defer cancel()
	common := []string{"GOROOT", "GOCACHE", "GOMODCACHE", "CGO_ENABLED", "CC", "CXX"}
	resolve := []string{"GOPROXY", "GONOPROXY", "GOPRIVATE", "GOSUMDB", "GONOSUMDB", "GOINSECURE", "GOVCS", "GOAUTH"}
	settings := append(os.Environ(), "GOTOOLCHAIN=local", "GOWORK=off", "GOFLAGS=",
		"GOOS="+runtime.GOOS, "GOARCH="+runtime.GOARCH)
	values, err := controlplane.ReadGoEnv(read, settings, slices.Concat(common, resolve))
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return controlplane.CheckGo{}, fmt.Errorf("Install Go or add it to PATH, then retry the check.\n%w", err)
		}
		return controlplane.CheckGo{}, fmt.Errorf("read the local Go toolchain and cache settings: %w", err)
	}
	for _, name := range []string{"GOROOT", "GOCACHE", "GOMODCACHE"} {
		if !filepath.IsAbs(values[name]) {
			return controlplane.CheckGo{}, fmt.Errorf("Go must have an absolute %s directory to run project checks", name)
		}
	}
	goBin := filepath.Join(values["GOROOT"], "bin")
	toolPath := []string{goBin}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if filepath.IsAbs(dir) && dir != goBin {
			toolPath = append(toolPath, dir)
		}
	}
	env := []string{"GOENV=off", "GOWORK=off", "GOTOOLCHAIN=local"}
	for _, name := range common {
		env = append(env, name+"="+values[name])
	}
	resolveEnv := []string{"GIT_TERMINAL_PROMPT=0"}
	for _, name := range resolve {
		resolveEnv = append(resolveEnv, name+"="+values[name])
	}
	for _, name := range []string{"HOME", "NETRC", "SSH_AUTH_SOCK", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "SSL_CERT_FILE", "SSL_CERT_DIR"} {
		if value, ok := os.LookupEnv(name); ok {
			resolveEnv = append(resolveEnv, name+"="+value)
		}
	}
	return controlplane.CheckGo{
		Executable: filepath.Join(goBin, "go"), Path: strings.Join(toolPath, string(os.PathListSeparator)),
		Env: env, ResolveEnv: gitenv.WithPackedFetches(resolveEnv),
	}, nil
}

// checkHelperCommand returns the controlplane.CheckHelper that starts
// `<self> check-run`, where self is the argument list that runs this highbay
// executable.
func checkHelperCommand(self []string) controlplane.CheckHelper {
	return func() *exec.Cmd {
		return exec.Command(self[0], append(slices.Clone(self[1:]), "check-run")...)
	}
}
