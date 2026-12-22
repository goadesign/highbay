// This file selects an installed Chorus for callers that do not install dependencies.
package depinstall

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// ResolveChorus checks the executables on env's PATH, followed by installDir,
// in order. It returns an absolute invocation path and the verified version,
// or an error if none meets the minimum. It does not run a lifecycle command.
func ResolveChorus(ctx context.Context, env []string, installDir string) (Executable, error) {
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
	chorus := i.readyChorus(ctx, searchPath, installDir)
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

// readyChorus finds the first eligible launcher and probes each candidate once.
func (i installer) readyChorus(ctx context.Context, searchPath, installDir string) Executable {
	seen := make(map[string]bool)
	for _, dir := range append(filepath.SplitList(searchPath), installDir) {
		if ctx.Err() != nil {
			return Executable{}
		}
		if !filepath.IsAbs(dir) {
			continue
		}
		path := filepath.Join(dir, chorusRequirement.name)
		if seen[path] {
			continue
		}
		seen[path] = true
		if version := i.compatibleVersion(ctx, chorusRequirement, path); version != "" {
			return Executable{Path: path, Version: version}
		}
	}
	return Executable{}
}
