// This file inspects the local OS process lineage of `highbay stdio` so
// `attach_guide` labels only a herdr-core terminal proven to belong to this session.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	genproject "github.com/goadesign/highbay/gen/project"
)

type (
	// processInfo holds the parent PID and command used to identify an
	// attached stdio session's ancestors.
	processInfo struct {
		PPID int
		Args string
	}
	// stdioLineageInspector reads OS process parents for `highbay stdio`
	// attachment. Tests supply deterministic readers.
	stdioLineageInspector struct {
		// selfPID returns the current `highbay stdio` process ID.
		selfPID func() int
		// selfPPID returns the immediate parent process ID.
		selfPPID func() int
		// processTable returns the local OS process table by process ID.
		processTable func(ctx context.Context) (map[int]processInfo, error)
	}
)

const (
	// maxStdioAncestorHops bounds parent-chain walks against process-ID reuse cycles.
	maxStdioAncestorHops = 32
	// maxAttachAncestorPIDs matches attach_guide's schema MaxLength on ancestor_pids.
	maxAttachAncestorPIDs = 64
	// stdioLineageTimeout bounds local ps inspection during first-call binding.
	stdioLineageTimeout = 2 * time.Second
)

// newStdioProgramID draws the attach_guide program_id of one `highbay stdio`
// process: 128 random bits in lowercase hexadecimal.
func newStdioProgramID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", fmt.Errorf("choose this session's program ID: %w", err)
	}
	return hex.EncodeToString(id[:]), nil
}

// defaultStdioLineageInspector binds real OS process queries.
func defaultStdioLineageInspector() stdioLineageInspector {
	return stdioLineageInspector{
		selfPID:      os.Getpid,
		selfPPID:     os.Getppid,
		processTable: readProcessTable,
	}
}

// effectiveTerminal returns terminal when non-empty and not inherited from a
// shared `codex app-server` daemon.
func (i stdioLineageInspector) effectiveTerminal(ctx context.Context, terminal string) string {
	if terminal == "" {
		return ""
	}
	_, daemonSpawner := i.inspectLineage(ctx)
	if daemonSpawner {
		return ""
	}
	return terminal
}

// attachPayload builds the guide attachment payload for the agent program
// identified by program from the observed process tree. When `codex
// app-server` is an ancestor, its inherited HC_TERMINAL_ID and ancestor chain
// belong to the shared daemon rather than a proven requesting conversation,
// so both are omitted to keep the session external.
func (i stdioLineageInspector) attachPayload(
	ctx context.Context, terminal, client, program string,
) *genproject.AttachGuidePayload {
	ancestors, daemonSpawner := i.inspectLineage(ctx)
	payload := &genproject.AttachGuidePayload{ProgramID: program}
	if client != "" {
		payload.Client = &client
	}
	if daemonSpawner {
		return payload
	}
	if terminal != "" {
		payload.HcTerminalID = &terminal
	}
	if len(ancestors) > 0 {
		payload.AncestorPids = ancestors[:min(len(ancestors), maxAttachAncestorPIDs)]
	}
	return payload
}

// inspectLineage walks the process ancestor chain up to maxStdioAncestorHops
// and reports whether a shared `codex app-server` daemon is an ancestor.
func (i stdioLineageInspector) inspectLineage(ctx context.Context) ([]int, bool) {
	inspectCtx, cancel := context.WithTimeout(ctx, stdioLineageTimeout)
	defer cancel()

	var (
		ancestors     []int
		seen          = make(map[int]bool)
		daemonSpawner bool
	)
	// A table that could not be read leaves every lookup missing, which
	// takes the same fallback below as one unreadable process did; the
	// error is not hidden there because the fallback is the handling.
	var table map[int]processInfo
	if i.processTable != nil {
		read, err := i.processTable(inspectCtx)
		if err == nil {
			table = read
		}
	}
	pid := i.selfPID()
	for range maxStdioAncestorHops {
		if pid <= 1 || seen[pid] {
			break
		}
		seen[pid] = true
		ancestors = append(ancestors, pid)
		info, found := table[pid]
		if !found {
			if len(ancestors) == 1 {
				if fallback := i.selfPPID(); fallback > 1 && !seen[fallback] {
					ancestors = append(ancestors, fallback)
				}
			}
			break
		}
		if isCodexManagedDaemon(info.Args) {
			daemonSpawner = true
		}
		pid = info.PPID
	}
	return ancestors, daemonSpawner
}

// isCodexManagedDaemon reports whether command-line text invokes `codex app-server`.
func isCodexManagedDaemon(args string) bool {
	fields := strings.Fields(args)
	codexIdx := -1
	for idx, field := range fields {
		if strings.HasPrefix(field, "-") {
			continue
		}
		if filepath.Base(field) == "codex" {
			codexIdx = idx
			break
		}
	}
	if codexIdx < 0 {
		return false
	}
	skipValue := false
	for _, arg := range fields[codexIdx+1:] {
		if skipValue {
			skipValue = false
			continue
		}
		switch arg {
		case "-c", "--config", "-C", "--cd", "-m", "--model", "-p", "--profile":
			skipValue = true
			continue
		}
		if strings.HasPrefix(arg, "-") {
			continue
		}
		return arg == "app-server"
	}
	return false
}

// readProcessTable queries `ps` once for every process's ID, parent ID and command line.
func readProcessTable(ctx context.Context) (map[int]processInfo, error) {
	cmd := exec.CommandContext(ctx, "ps", "-axo", "pid=,ppid=,args=")
	cmd.Stdin = nil
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return parseProcessTable(out)
}

// parseProcessTable reads `ps -axo pid=,ppid=,args=` output on macOS
// and Linux. A malformed row makes the process table unavailable to the
// attachment check.
func parseProcessTable(out []byte) (map[int]processInfo, error) {
	processes := make(map[int]processInfo)
	for line := range strings.Lines(string(out)) {
		if strings.TrimSpace(line) == "" {
			continue
		}
		rest := line
		var fields [2]string
		for i := range fields {
			rest = strings.TrimLeft(rest, " \t")
			end := strings.IndexAny(rest, " \t")
			if end < 0 {
				return nil, fmt.Errorf("process line %q has no %d fields", line, i+1)
			}
			fields[i], rest = rest[:end], rest[end:]
		}
		args := strings.TrimSpace(rest)
		if args == "" {
			return nil, fmt.Errorf("process line %q has no command", line)
		}
		pid, pidErr := strconv.Atoi(fields[0])
		ppid, ppidErr := strconv.Atoi(fields[1])
		if pidErr != nil || ppidErr != nil {
			return nil, fmt.Errorf("process line %q: %w", line, errors.Join(pidErr, ppidErr))
		}
		processes[pid] = processInfo{PPID: ppid, Args: args}
	}
	if len(processes) == 0 {
		return nil, fmt.Errorf("process table is empty")
	}
	return processes, nil
}
