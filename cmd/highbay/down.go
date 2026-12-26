// This file stops running Highbay project servers, Highbay-managed local Herdr
// terminals, and the shared Chorus and Herdr Core background services started
// by `highbay up`.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/goadesign/highbay/internal/project"
)

type (
	// terminalCleanupError means the program is no longer live but removing
	// its terminal record failed.
	terminalCleanupError struct{ cause error }

	// herdrDownClient is the narrow subset of internal/hc.Client used by
	// `highbay down` to list, end, and remove local Highbay terminals over a
	// single framed connection.
	herdrDownClient interface {
		List(ctx context.Context, req hc.ListRequest) ([]hc.Terminal, error)
		Get(ctx context.Context, terminal string) (hc.Terminal, error)
		Kill(ctx context.Context, terminal string) (hc.Terminal, error)
		Remove(ctx context.Context, terminal string) error
		Close() error
	}

	// downDependencies binds companion discovery, Herdr Core dialing, Chorus
	// status and endpoint probing, and companion shutdown commands so tests can
	// verify ordering, failure handling, cancellation, and shared-resource checks.
	downDependencies struct {
		// findCompanion locates an installed companion ("hc" or "chorus") on PATH or upInstallDir().
		findCompanion func(name string) (string, bool, error)
		// dialHerdr opens a framed connection to Herdr Core via `<program> connect`.
		dialHerdr func(ctx context.Context, program string, env []string) (herdrDownClient, error)
		// probeChorusStatus runs `chorus status -json`, keeping stdout and stderr separate.
		probeChorusStatus func(ctx context.Context, env []string, program string) ([]byte, string, error)
		// probeChorusEndpoint checks `GET http://<host>/healthz`, returning absent=true when nothing listens.
		probeChorusEndpoint func(ctx context.Context, host string) (statusCode int, absent bool, err error)
		// stopCompanion runs a companion shutdown command ("chorus down" or "hc server stop") under ctx.
		stopCompanion func(ctx context.Context, program string, env []string, out io.Writer, args ...string) error
		// activeExternalSwarms returns sorted non-Highbay Chorus swarms with active online agents.
		activeExternalSwarms func(ctx context.Context, host string, highbayTeams map[string]bool) ([]string, error)
	}
)

const (
	// projectStopTimeout bounds stopping one running Highbay project server.
	projectStopTimeout = 30 * time.Second
	// companionProbeTimeout bounds one companion connection, terminal operation, or status probe.
	companionProbeTimeout = 15 * time.Second
	// chorusHealthProbeTimeout bounds a single direct `GET /healthz` listener check.
	chorusHealthProbeTimeout = 2 * time.Second
	// chorusShutdownVerifyTimeout bounds confirming a Chorus listener closed after `chorus down`.
	chorusShutdownVerifyTimeout = 3 * time.Second
)

// productionDownDependencies returns the real companion bindings used by `highbay down`.
func productionDownDependencies() downDependencies {
	return downDependencies{
		findCompanion:        findInstalledCompanion,
		dialHerdr:            dialHerdrCore,
		probeChorusStatus:    probeChorusStatus,
		probeChorusEndpoint:  probeChorusHealthz,
		stopCompanion:        runCompanion,
		activeExternalSwarms: listActiveExternalChorusSwarms,
	}
}

// stopHighbayTerminals ends and removes local Highbay-managed agent terminals
// and Highbay project server terminals belonging to stoppedProjects (plus
// finished orphaned Highbay terminals when allProjectsStopped is true) without
// touching remote machines (`machine/t9`), user-attached sessions
// (`highbay.project` without `highbay.managed=true`), or live terminals from
// another operator root. Any `chorus.swarm` label carried by a stopped Highbay
// terminal is added to highbayTeams so a just-stopped agent never keeps Chorus running.
func stopHighbayTerminals(
	ctx context.Context,
	client herdrDownClient,
	allProjectsStopped bool,
	stoppedProjects []*project.State,
	highbayTeams map[string]bool,
) error {
	listCtx, cancelList := context.WithTimeout(ctx, companionProbeTimeout)
	listed, err := client.List(listCtx, hc.ListRequest{All: true})
	cancelList()
	if err != nil {
		return fmt.Errorf("list Highbay terminals in Herdr Core: %w", err)
	}
	projectTerminals := make(map[string][]hc.Terminal, len(stoppedProjects))
	for _, state := range stoppedProjects {
		projectTerminals[state.Record.ID] = nil
	}
	liveServers := make(map[string]bool)
	for _, term := range listed {
		if !hc.IsLocal(term.Address) || term.State != hc.StateLive {
			continue
		}
		if id := term.Labels["highbay_project"]; id != "" {
			liveServers[id] = true
		}
	}
	var finishedOrphans []hc.Terminal
	for _, term := range listed {
		if !hc.IsLocal(term.Address) {
			continue
		}
		serverProject := term.Labels["highbay_project"]
		id := serverProject
		if id == "" {
			id = managedAgentProject(term)
		}
		if id == "" {
			continue
		}
		if owned, found := projectTerminals[id]; found {
			projectTerminals[id] = append(owned, term)
		} else if allProjectsStopped && term.State == hc.StateFinished && (serverProject != "" || !liveServers[id]) {
			finishedOrphans = append(finishedOrphans, term)
		}
	}

	var errs []error
	for _, state := range stoppedProjects {
		if err := cleanStoppedProjectTerminals(ctx, state, client, projectTerminals[state.Record.ID], highbayTeams); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	for _, term := range finishedOrphans {
		if _, err := removeHighbayTerminal(ctx, client, term); err != nil {
			return err
		}
		if swarm := term.Labels["chorus.swarm"]; swarm != "" {
			highbayTeams[swarm] = true
		}
	}
	return nil
}

// cleanStoppedProjectTerminals rechecks the project before acting on down's
// terminal list. A restart may have acquired its card store since stop.
func cleanStoppedProjectTerminals(
	ctx context.Context, state *project.State, client herdrDownClient,
	terminals []hc.Terminal, highbayTeams map[string]bool,
) (err error) {
	ctx, cancel := context.WithTimeout(ctx, projectStopTimeout)
	defer cancel()
	lock, err := state.StartLock(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	idle, err := controlplane.WithIdleCardStore(state.CardsDir(), func() (err error) {
		var confirmed []hc.Terminal
		defer func() { err = errors.Join(err, state.RecordStoppedManagedTerminals(confirmed)) }()
		for _, term := range terminals {
			ended, err := removeHighbayTerminal(ctx, client, term)
			if (ended || err == nil) && managedAgentProject(term) == state.Record.ID {
				confirmed = append(confirmed, term)
			}
			if err != nil {
				return err
			}
			if swarm := term.Labels["chorus.swarm"]; swarm != "" {
				highbayTeams[swarm] = true
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("clean up terminals for %s: %w", state.Record.Directory, err)
	}
	if !idle {
		return fmt.Errorf("project restarted during shutdown: %s. Retry highbay down after concurrent starts finish", state.Record.Directory)
	}
	return nil
}

// Error reports the failure to remove the terminal record.
func (e *terminalCleanupError) Error() string { return e.cause.Error() }

// Unwrap preserves the Herdr error for operator diagnostics.
func (e *terminalCleanupError) Unwrap() error { return e.cause }

// removeHighbayTerminal ends a live terminal before removing its record.
// It reports whether this call ended the program.
func removeHighbayTerminal(ctx context.Context, client herdrDownClient, term hc.Terminal) (bool, error) {
	ended := false
	if term.State == hc.StateLive {
		killCtx, cancelKill := context.WithTimeout(ctx, companionProbeTimeout)
		_, err := client.Kill(killCtx, term.Address)
		cancelKill()
		if err != nil && !errors.Is(err, hc.ErrNotFound) && !errors.Is(err, hc.ErrFinished) {
			return false, fmt.Errorf("stop Highbay terminal %s: %w", term.Address, err)
		}
		ended = err == nil
	}
	rmCtx, cancelRm := context.WithTimeout(ctx, companionProbeTimeout)
	defer cancelRm()
	if err := client.Remove(rmCtx, term.Address); err != nil && !errors.Is(err, hc.ErrNotFound) {
		return ended, &terminalCleanupError{cause: fmt.Errorf("remove Highbay terminal %s: %w", term.Address, err)}
	}
	return ended, nil
}

// listLiveLocalHerdrTerminals returns live terminals on this machine.
func listLiveLocalHerdrTerminals(ctx context.Context, client herdrDownClient) ([]hc.Terminal, error) {
	listCtx, cancel := context.WithTimeout(ctx, companionProbeTimeout)
	defer cancel()
	listed, err := client.List(listCtx, hc.ListRequest{})
	if err != nil {
		return nil, fmt.Errorf("list live Herdr terminals: %w", err)
	}
	return slices.DeleteFunc(listed, func(term hc.Terminal) bool {
		return !hc.IsLocal(term.Address) || term.State != hc.StateLive
	}), nil
}

// managedAgentProject returns the owner of a Highbay-launched agent terminal.
func managedAgentProject(term hc.Terminal) string {
	if term.Labels["highbay.managed"] != "true" {
		return ""
	}
	return term.Labels["highbay.project"]
}

// stopChorusIfIdle probes Chorus, preserves shared external swarms unless
// force is set, stops Chorus via `chorus down`, and verifies that no listener
// remains at Chorus's resolved HTTP endpoint. When `chorus status` fails
// without reporting its configured endpoint, `-force` still attempts `chorus down`
// while returning the status error so an unverified custom port never reports success.
func stopChorusIfIdle(
	ctx context.Context,
	force bool,
	chorusExe string,
	cleanEnv []string,
	highbayTeams map[string]bool,
	out io.Writer,
	deps downDependencies,
) (leftRunning bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	probeCtx, cancelProbe := context.WithTimeout(ctx, companionProbeTimeout)
	raw, stderr, statusErr := deps.probeChorusStatus(probeCtx, cleanEnv, chorusExe)
	cancelProbe()
	if err := ctx.Err(); err != nil {
		return false, err
	}

	stopAndVerify := func(host string, stopOut io.Writer) error {
		if err := deps.stopCompanion(ctx, chorusExe, cleanEnv, stopOut, "down"); err != nil {
			return fmt.Errorf("stop Chorus: %w", err)
		}
		return waitChorusEndpointAbsent(ctx, host, deps.probeChorusEndpoint)
	}

	stopHealthyAt := func(host string) (bool, error) {
		if !force {
			swarmCtx, cancelSwarms := context.WithTimeout(ctx, companionProbeTimeout)
			external, swarmErr := deps.activeExternalSwarms(swarmCtx, host, highbayTeams)
			cancelSwarms()
			if err := ctx.Err(); err != nil {
				return false, err
			}
			if swarmErr != nil {
				return false, swarmErr
			}
			if len(external) > 0 {
				_, writeErr := fmt.Fprintf(
					out,
					"Left Chorus running for active non-Highbay swarm(s): %s (pass -force to stop Chorus too).\n",
					strings.Join(external, ", "),
				)
				return true, writeErr
			}
		}
		return false, stopAndVerify(host, out)
	}

	if statusErr == nil {
		host, parseErr := parseChorusStatusHost(raw)
		if parseErr != nil {
			return false, parseErr
		}
		return stopHealthyAt(host)
	}

	if host, ok := chorusNotRunningHost(stderr, statusErr); ok {
		epCtx, cancelEp := context.WithTimeout(ctx, chorusHealthProbeTimeout)
		code, absent, epErr := deps.probeChorusEndpoint(epCtx, host)
		cancelEp()
		if err := ctx.Err(); err != nil {
			return false, err
		}
		switch {
		case epErr == nil && absent:
			if force {
				return false, stopAndVerify(host, io.Discard)
			}
			return false, nil
		case epErr == nil && code == http.StatusOK:
			return stopHealthyAt(host)
		default:
			if force {
				return false, stopAndVerify(host, out)
			}
			if epErr != nil {
				return false, fmt.Errorf("Chorus at http://%s did not report healthy status (%w); pass -force to stop Chorus", host, epErr)
			}
			return false, fmt.Errorf("Chorus at http://%s answered HTTP %d on /healthz; pass -force to stop Chorus", host, code)
		}
	}

	var checkErr error
	if stderr != "" {
		checkErr = fmt.Errorf("check Chorus status: %w: %s", statusErr, stderr)
	} else {
		checkErr = fmt.Errorf("check Chorus status: %w", statusErr)
	}
	var exitErr *exec.ExitError
	if force && errors.As(statusErr, &exitErr) {
		if stopErr := deps.stopCompanion(ctx, chorusExe, cleanEnv, out, "down"); stopErr != nil {
			return false, errors.Join(checkErr, fmt.Errorf("stop Chorus: %w", stopErr))
		}
	}
	return false, checkErr
}

// waitChorusEndpointAbsent confirms that nothing is listening at host after
// `chorus down`, catching unmanaged foreground processes that `chorus down` did not stop.
func waitChorusEndpointAbsent(
	ctx context.Context,
	host string,
	probe func(ctx context.Context, host string) (int, bool, error),
) error {
	waitCtx, cancel := context.WithTimeout(ctx, chorusShutdownVerifyTimeout)
	defer cancel()
	var (
		lastCode int
		lastErr  error
	)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		epCtx, cancelEp := context.WithTimeout(waitCtx, chorusHealthProbeTimeout)
		code, absent, err := probe(epCtx, host)
		cancelEp()
		if err == nil && absent {
			return nil
		}
		// Keep the last completed probe outcome when waitCtx expires mid-probe
		// on the final iteration so the returned error reports the real HTTP
		// status or transport failure instead of a clipped deadline error.
		if !errors.Is(err, context.DeadlineExceeded) || waitCtx.Err() == nil || (lastCode == 0 && lastErr == nil) {
			lastCode, lastErr = code, err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-waitCtx.Done():
			if err := ctx.Err(); err != nil {
				return err
			}
			if lastErr != nil {
				return fmt.Errorf("Chorus at http://%s is still reachable after chorus down: %w", host, lastErr)
			}
			return fmt.Errorf("Chorus at http://%s still answered HTTP %d after chorus down", host, lastCode)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// probeChorusHealthz sends a proxy-free, non-redirecting `GET /healthz` probe.
// When host is `localhost:<port>`, both `127.0.0.1:<port>` and `[::1]:<port>`
// are checked individually so disabled IPv6 stacks (`EADDRNOTAVAIL`,
// `EAFNOSUPPORT`, `ENETUNREACH`) never mask an absent IPv4 listener or hide an
// active listener on the other loopback family.
func probeChorusHealthz(ctx context.Context, host string) (int, bool, error) {
	hostname, port, splitErr := net.SplitHostPort(host)
	if splitErr == nil && strings.EqualFold(hostname, "localhost") {
		return probeLocalhostChorusHealthz(ctx, port, host, probeSingleChorusHealthz)
	}
	return probeSingleChorusHealthz(ctx, host, host)
}

// probeLocalhostChorusHealthz probes both IPv4 and IPv6 loopback addresses for
// `localhost:<port>`, returning absent=true only when neither answers and at
// least one loopback stack returned ECONNREFUSED.
func probeLocalhostChorusHealthz(
	ctx context.Context,
	port, hostHeader string,
	singleProbe func(ctx context.Context, target, hostHeader string) (int, bool, error),
) (int, bool, error) {
	sawRefused := false
	var disabledErr error
	for _, target := range []string{
		net.JoinHostPort("127.0.0.1", port),
		net.JoinHostPort("::1", port),
	} {
		code, absent, err := singleProbe(ctx, target, hostHeader)
		if err == nil && !absent {
			return code, false, nil
		}
		if err == nil && absent {
			sawRefused = true
			continue
		}
		if isDisabledLoopbackStackError(err) {
			if disabledErr == nil {
				disabledErr = err
			}
			continue
		}
		return 0, false, err
	}
	if sawRefused {
		return 0, true, nil
	}
	return 0, false, disabledErr
}

// probeSingleChorusHealthz probes one concrete `host:port` `/healthz` endpoint
// with keep-alives, proxies, and redirects disabled, reporting absent=true on ECONNREFUSED.
func probeSingleChorusHealthz(ctx context.Context, target, hostHeader string) (int, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+target+"/healthz", nil)
	if err != nil {
		return 0, false, err
	}
	req.Host = hostHeader
	client := &http.Client{
		Timeout:       chorusHealthProbeTimeout,
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, syscall.ECONNREFUSED) {
			return 0, true, nil
		}
		return 0, false, err
	}
	closeErr := resp.Body.Close()
	return resp.StatusCode, false, closeErr
}

// isDisabledLoopbackStackError reports whether err indicates an unavailable
// loopback address family (for example `[::1]` in an IPv4-only Linux namespace).
func isDisabledLoopbackStackError(err error) bool {
	return errors.Is(err, syscall.EADDRNOTAVAIL) ||
		errors.Is(err, syscall.EAFNOSUPPORT) ||
		errors.Is(err, syscall.ENETUNREACH)
}

// listActiveExternalChorusSwarms queries Chorus's `GET /swarms` endpoint, which
// returns sorted swarms with at least one live or watching participant without
// opening retained swarm handles, and filters out Highbay's own project teams.
func listActiveExternalChorusSwarms(
	ctx context.Context, host string, highbayTeams map[string]bool,
) ([]string, error) {
	listed, err := chorusClient(host).Swarms(ctx)
	if err != nil {
		return nil, fmt.Errorf("list Chorus swarms: %w", err)
	}
	var external []string
	for _, swarm := range listed.Swarms {
		if !highbayTeams[swarm] {
			external = append(external, swarm)
		}
	}
	slices.Sort(external)
	return external, nil
}

// probeChorusStatus executes `chorus status -json` with stdout and stderr kept
// separate so stderr diagnostics never corrupt stdout JSON parsing.
func probeChorusStatus(ctx context.Context, env []string, program string) ([]byte, string, error) {
	command := exec.CommandContext(ctx, program, "status", "-json")
	command.WaitDelay = 2 * time.Second
	command.Env = env
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	err := command.Run()
	return stdout.Bytes(), strings.TrimSpace(stderr.String()), err
}

// chorusNotRunningHost extracts and validates `host:port` when `chorus status -json`
// exited 1 with `"chorus: chorus is not running at <baseURL>"`.
func chorusNotRunningHost(stderr string, err error) (string, bool) {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		return "", false
	}
	rawURL, ok := strings.CutPrefix(stderr, "chorus: chorus is not running at ")
	if !ok {
		return "", false
	}
	host, parseErr := parseChorusOriginHost(strings.TrimSpace(rawURL))
	if parseErr != nil {
		return "", false
	}
	return host, true
}

// dialHerdrCore opens a framed Herdr Core client connection via `<program> connect`.
func dialHerdrCore(ctx context.Context, program string, env []string) (herdrDownClient, error) {
	return hc.Dial(ctx, hc.ExecConnector(program, env))
}

// findInstalledCompanion scans absolute directories in PATH followed by
// upInstallDir(), avoiding relative `.` lookups (`exec.ErrDot`) and surfacing
// non-executable or unreadable companion errors when no valid binary is found.
func findInstalledCompanion(name string) (string, bool, error) {
	installDir, err := upInstallDir()
	if err != nil {
		return "", false, err
	}
	var dirs []string
	for _, entry := range filepath.SplitList(os.Getenv("PATH")) {
		if filepath.IsAbs(entry) {
			dirs = append(dirs, entry)
		}
	}
	if !slices.Contains(dirs, installDir) {
		dirs = append(dirs, installDir)
	}
	var firstErr error
	for _, dir := range dirs {
		candidate := filepath.Join(dir, name)
		info, statErr := os.Stat(candidate)
		if statErr != nil {
			if !errors.Is(statErr, os.ErrNotExist) && !errors.Is(statErr, syscall.ENOTDIR) && firstErr == nil {
				firstErr = fmt.Errorf("locate %s in %s: %w", name, dir, statErr)
			}
			continue
		}
		if info.IsDir() {
			continue
		}
		resolved, lookErr := exec.LookPath(candidate)
		if lookErr == nil {
			return resolved, true, nil
		}
		if firstErr == nil {
			firstErr = fmt.Errorf("companion %s cannot be executed: %w", candidate, lookErr)
		}
	}
	if firstErr != nil {
		return "", false, firstErr
	}
	return "", false, nil
}

// down parses CLI flags for `highbay down` and shuts down Highbay's running
// project servers, managed local terminals, and shared background services.
func (runtime projectRuntime) down(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("down", flag.ContinueOnError)
	var force bool
	fs.BoolVar(&force, "force", false, "Stop Chorus and Herdr Core even when non-Highbay swarms or terminals are active")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runtime.downWith(ctx, force, stdout, productionDownDependencies())
}

// downWith stops every discoverable Highbay project server in order, ends and
// removes Highbay-owned local Herdr terminals, stops Chorus (when no external
// swarms are active or force is set), and then counts local unmanaged Herdr
// terminals immediately before stopping Herdr Core.
func (runtime projectRuntime) downWith(
	ctx context.Context, force bool, out io.Writer, deps downDependencies,
) error {
	stoppedProjects, highbayTeams, root, projectErr := runtime.stopAllProjects(ctx, out)

	hcExe, hasHC, err := deps.findCompanion("hc")
	if err != nil {
		return errors.Join(projectErr, err)
	}
	chorusExe, hasChorus, err := deps.findCompanion("chorus")
	if err != nil {
		return errors.Join(projectErr, err)
	}

	baseEnv := os.Environ()
	cleanEnv := withoutProviderFamilies(baseEnv)

	var hcClient herdrDownClient
	var hcPrepareErr error
	if hasHC && ctx.Err() == nil && (projectErr == nil || len(stoppedProjects) > 0) {
		dialCtx, cancelDial := context.WithTimeout(ctx, companionProbeTimeout)
		hcClient, hcPrepareErr = deps.dialHerdr(dialCtx, hcExe, baseEnv)
		cancelDial()
		if hcPrepareErr != nil {
			hcPrepareErr = fmt.Errorf("connect to Herdr Core: %w", hcPrepareErr)
		} else {
			terminalErr := stopHighbayTerminals(ctx, hcClient, projectErr == nil, stoppedProjects, highbayTeams)
			if terminalErr != nil || projectErr != nil {
				return errors.Join(projectErr, terminalErr, hcClient.Close())
			}
		}
	}
	if projectErr != nil {
		return errors.Join(projectErr, hcPrepareErr)
	}

	// The current project IDs must remain discoverable when terminal cleanup
	// fails, so a later down can still stop their managed sessions.
	var sweepErr error
	if hcPrepareErr == nil {
		sweepErr = sweepProjectState(ctx, out, root, nil)
	}

	chorusLeftRunning := false
	var chorusErr error
	if hasChorus {
		chorusLeftRunning, chorusErr = stopChorusIfIdle(ctx, force, chorusExe, cleanEnv, highbayTeams, out, deps)
	}

	hcLeftRunning := false
	var hcStopErr error
	if hcClient != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			hcStopErr = errors.Join(ctxErr, hcClient.Close())
		} else {
			var liveLocal []hc.Terminal
			var countErr error
			if !force {
				liveLocal, countErr = listLiveLocalHerdrTerminals(ctx, hcClient)
			}
			closeErr := hcClient.Close()
			if err := errors.Join(countErr, closeErr); err != nil {
				hcStopErr = err
			} else if ctxErr := ctx.Err(); ctxErr != nil {
				hcStopErr = ctxErr
			} else if !force && len(liveLocal) > 0 {
				hcLeftRunning = true
				if _, writeErr := fmt.Fprintf(
					out,
					"Left Herdr Core running for %d active terminal(s) Highbay does not manage (pass -force to stop Herdr Core too).\n",
					len(liveLocal),
				); writeErr != nil {
					hcStopErr = writeErr
				}
			} else {
				if stopErr := deps.stopCompanion(ctx, hcExe, baseEnv, out, "server", "stop"); stopErr != nil {
					hcStopErr = fmt.Errorf("stop Herdr Core: %w", stopErr)
				}
			}
		}
	}

	if err := errors.Join(hcPrepareErr, chorusErr, hcStopErr, sweepErr); err != nil {
		return err
	}
	if !chorusLeftRunning && !hcLeftRunning {
		_, err = fmt.Fprintln(out, "Highbay is down.")
		return err
	}
	return nil
}

// stopAllProjects inspects every project folder under the operator root and
// stops each discoverable project server in order, continuing across remaining
// projects if an entry is damaged or fails to stop.
func (runtime projectRuntime) stopAllProjects(
	ctx context.Context, out io.Writer,
) ([]*project.State, map[string]bool, string, error) {
	var stopped []*project.State
	teams := make(map[string]bool)
	root, err := runtime.operatorRootCandidate("")
	if err != nil {
		return stopped, teams, root, err
	}
	if err := validateOperatorPrivateDir(root); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return stopped, teams, root, nil
		}
		return stopped, teams, root, fmt.Errorf("read operator storage root %s: %w", root, err)
	}
	states, inspectErrs := project.InspectProjects(root)
	slices.SortFunc(states, func(a, b *project.State) int {
		return strings.Compare(a.Record.Directory, b.Record.Directory)
	})
	errs := append([]error(nil), inspectErrs...)
	for _, state := range states {
		teams[state.TeamName()] = true
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		stopCtx, cancel := context.WithTimeout(ctx, projectStopTimeout)
		wasStopped, stopErr := runtime.stopState(stopCtx, state)
		cancel()
		if stopErr != nil {
			errs = append(errs, fmt.Errorf("stop project server for %s: %w", state.Record.Directory, stopErr))
			continue
		}
		stopped = append(stopped, state)
		if wasStopped {
			if _, err := fmt.Fprintf(out, "Stopped Highbay project server for %s.\n", state.Record.Directory); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return stopped, teams, root, errors.Join(errs...)
}

// sweepProjectState reports only state removed from this account's operator root.
func sweepProjectState(ctx context.Context, out io.Writer, root string, liveProjects map[string]bool) error {
	removed, sweepErr := project.SweepRemovedProjects(ctx, root, time.Now(), liveProjects)
	for _, directory := range removed {
		if _, err := fmt.Fprintf(out, "Removed stale state for deleted project %s.\n", directory); err != nil {
			return errors.Join(sweepErr, err)
		}
	}
	return sweepErr
}
