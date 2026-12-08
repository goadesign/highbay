// Package gitread constructs Git queries that use the named local repository
// without inheriting another repository, running hooks, or fetching objects.
package gitread

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Command constructs a bounded-lifetime Git command for a read-only
// subcommand. Callers bound the input and output of the selected query.
func Command(ctx context.Context, dir string, args ...string) *exec.Cmd {
	prefix := []string{
		"-C", dir, "--no-optional-locks", "--no-replace-objects", "--no-lazy-fetch",
		"--literal-pathspecs", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null",
	}
	cmd := exec.CommandContext(ctx, "git", append(prefix, args...)...)
	cmd.Env = Environment()
	cmd.WaitDelay = time.Second
	return cmd
}

// Environment removes inherited repository overrides and disables prompts.
// Git keeps the caller's normal configuration and reports errors in English.
func Environment() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			env = append(env, kv)
		}
	}
	return append(env, "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "LC_ALL=C")
}
