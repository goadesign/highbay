// This file inspects the local OS process lineage of `highbay stdio` so
// `attach_guide` labels only a herdr-core terminal proven to belong to this session.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/project"
)

type (
	// stdioLineageInspector reads OS process parents for `highbay stdio`
	// attachment. Tests supply deterministic readers.
	stdioLineageInspector struct {
		// selfPID returns the current `highbay stdio` process ID.
		selfPID func() int
		// selfPPID returns the immediate parent process ID.
		selfPPID func() int
		// processTable returns the local OS process table by process ID.
		processTable func(ctx context.Context) (map[int]project.ProcessInfo, error)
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

// buildAttachGuidePayload constructs the attach_guide request for `highbay stdio`,
// attaching direct OS process lineage when the session is not a shared daemon.
func buildAttachGuidePayload(ctx context.Context, terminal, client string) *genproject.AttachGuidePayload {
	return defaultStdioLineageInspector().attachPayload(ctx, terminal, client)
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

// attachPayload builds the guide attachment payload from the observed process tree.
// When `codex app-server` is an ancestor, its inherited HC_TERMINAL_ID and
// ancestor chain belong to the shared daemon rather than a proven requesting
// conversation, so both are omitted to keep the session external.
func (i stdioLineageInspector) attachPayload(
	ctx context.Context, terminal, client string,
) *genproject.AttachGuidePayload {
	ancestors, daemonSpawner := i.inspectLineage(ctx)
	payload := &genproject.AttachGuidePayload{}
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
	var table map[int]project.ProcessInfo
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

// psProcessReader is the project server's ProcessReader: it snapshots the
// local OS process table with the same one `ps` reading the stdio lineage
// walk uses, so the machine has exactly one process-table reader.
type psProcessReader struct{}

// Snapshot returns the local OS process table by process ID.
func (psProcessReader) Snapshot(ctx context.Context) (map[int]project.ProcessInfo, error) {
	return readProcessTable(ctx)
}

// readProcessTable queries `ps` once for every process's ID, parent ID,
// elapsed seconds and command line.
func readProcessTable(ctx context.Context) (map[int]project.ProcessInfo, error) {
	cmd := exec.CommandContext(ctx, "ps", "-axo", "pid=,ppid=,etime=,args=")
	cmd.Stdin = nil
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return parseProcessTable(out)
}

// parseProcessTable reads `ps -axo pid=,ppid=,etime=,args=` output on macOS
// and Linux, where etime is [[dd-]hh:]mm:ss on both. A process line that
// does not parse fails the whole table: the caller then treats the tree as
// unknown rather than judging waiting from a partial table.
func parseProcessTable(out []byte) (map[int]project.ProcessInfo, error) {
	processes := make(map[int]project.ProcessInfo)
	for line := range strings.Lines(string(out)) {
		if strings.TrimSpace(line) == "" {
			continue
		}
		rest := line
		var fields [3]string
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
		age, ageErr := parseElapsedSeconds(fields[2])
		if pidErr != nil || ppidErr != nil || ageErr != nil {
			return nil, fmt.Errorf("process line %q: %w", line, errors.Join(pidErr, ppidErr, ageErr))
		}
		processes[pid] = project.ProcessInfo{PPID: ppid, AgeSeconds: age, Args: args}
	}
	if len(processes) == 0 {
		return nil, fmt.Errorf("process table is empty")
	}
	return processes, nil
}

// parseElapsedSeconds reads a ps etime value ([[days-]hours:]minutes:seconds)
// as whole seconds.
func parseElapsedSeconds(token string) (int, error) {
	days := 0
	rest := token
	if dayPart, after, found := strings.Cut(rest, "-"); found {
		dayCount, err := strconv.Atoi(dayPart)
		if err != nil {
			return 0, err
		}
		days = dayCount * 86400
		rest = after
	}
	total := 0
	for _, part := range strings.Split(rest, ":") {
		value, err := strconv.Atoi(part)
		if err != nil {
			return 0, err
		}
		total = total*60 + value
	}
	return days + total, nil
}
