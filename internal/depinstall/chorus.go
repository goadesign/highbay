// This file selects an installed Chorus for callers that do not install dependencies.
package depinstall

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

// ResolveChorus checks the executables on env's PATH, followed by installDir,
// in order. It returns an absolute invocation path and the verified version,
// or an error if none meets the minimum. It does not run a lifecycle command.
func ResolveChorus(ctx context.Context, env []string, installDir string) (Executable, error) {
	chorus := resolveChorus(ctx, env, installDir, chorusRequirement, "")
	if err := ctx.Err(); err != nil {
		return Executable{}, err
	}
	if chorus.Path != "" {
		return chorus, nil
	}
	return Executable{}, fmt.Errorf(
		"Highbay needs an installed Chorus %s or later. Run highbay up, then try again", ChorusMinimum,
	)
}

// ResolveChorusForStartup selects an installed executable that can safely run
// chorus up. The executable already checked for status can serve both commands
// if it supports the guard. An older one is skipped during further discovery.
func ResolveChorusForStartup(
	ctx context.Context, env []string, installDir string, checked Executable,
) (Executable, error) {
	if err := ctx.Err(); err != nil {
		return Executable{}, err
	}
	if semver.Compare(checked.Version, ChorusStartupMinimum) >= 0 {
		return checked, nil
	}
	chorus := resolveChorus(ctx, env, installDir, chorusStartup, checked.Path)
	if err := ctx.Err(); err != nil {
		return Executable{}, err
	}
	if chorus.Path != "" {
		return chorus, nil
	}
	return Executable{}, fmt.Errorf(
		"Starting or upgrading Chorus requires an installed Chorus %s or later. Install it and try again", ChorusStartupMinimum,
	)
}

// resolveChorus probes candidates with the caller's environment.
func resolveChorus(ctx context.Context, env []string, installDir string, dep requirement, skip string) Executable {
	var searchPath string
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, "PATH="); ok {
			searchPath = value
		}
	}
	i := installer{run: func(ctx context.Context, path string, args ...string) ([]byte, error) {
		command := exec.CommandContext(ctx, path, args...)
		command.Env = env
		command.WaitDelay = time.Second
		return command.Output()
	}}
	return i.readyChorus(ctx, searchPath, installDir, dep, skip)
}

// readyChorus finds the first eligible launcher and probes each candidate once.
func (i installer) readyChorus(
	ctx context.Context, searchPath, installDir string, dep requirement, skip string,
) Executable {
	seen := map[string]bool{skip: true}
	for _, dir := range append(filepath.SplitList(searchPath), installDir) {
		if ctx.Err() != nil {
			return Executable{}
		}
		if !filepath.IsAbs(dir) {
			continue
		}
		path := filepath.Join(dir, dep.name)
		if seen[path] {
			continue
		}
		seen[path] = true
		if version := i.compatibleVersion(ctx, dep, path); version != "" {
			return Executable{Path: path, Version: version}
		}
	}
	return Executable{}
}
