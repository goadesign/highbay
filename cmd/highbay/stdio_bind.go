// This file resolves `highbay stdio` caller roles and binds interactive guides,
// Highbay-managed guides, and build/adoption workers to the project server.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/modelsettings"
	"github.com/goadesign/highbay/internal/project"
	"github.com/goadesign/highbay/internal/testwriter"
)

// stdioWorkerRole reports the worker role whose working copy holds the
// physical folder dir, and that copy's folder name: the innermost
// .highbay-build (or .highbay-build-1..4) component makes a builder,
// .highbay-tests a test writer, and .highbay-skeptic a read-only skeptic.
// Any other folder is a guide's. A worker never becomes a guide, even when no
// project owns its copy.
func stdioWorkerRole(dir string) (controlplane.CallerKind, string) {
	parts := strings.Split(filepath.ToSlash(dir), "/")
	for i := len(parts) - 1; i >= 0; i-- {
		switch {
		case controlplane.IsLegacyCleanupFolder(parts[i]):
			return controlplane.CallerLegacyCleanup, parts[i]
		case controlplane.IsTestRepairFolder(parts[i]):
			return controlplane.CallerTestRepair, parts[i]
		case testwriter.IsBuilderFolder(parts[i]):
			return controlplane.CallerBuilder, parts[i]
		case parts[i] == testwriter.TestsRole.Folder:
			return controlplane.CallerTestWriter, parts[i]
		case parts[i] == project.SkepticFolder:
			return controlplane.CallerSkeptic, parts[i]
		}
	}
	return controlplane.CallerGuide, ""
}

// bindStdioGuide starts or attaches to the project server of the physical
// folder dir (the nearest project at or above it, else a new one for dir),
// hands it this process's model provider settings, attaches the agent program
// identified by program as the project's guide (labeling its herdr-core
// terminal when it runs in one) and returns a relay with the guide's
// credential. It returns reconnect once the attach succeeded, also when a
// later step fails, and when the attach's answer was lost: the server may
// have saved that attach, or may still save it. The session connects again
// through reconnect and never attaches again, so a session that attached
// since keeps the Architect. A refused attach saved nothing and returns no
// reconnect, so the session's next call attaches again.
func bindStdioGuide(
	ctx context.Context, runtime projectRuntime, dir, terminal, client, program string, diagnostics io.Writer,
) (*stdioRelay, guideReconnect, error) {
	return bindStdioGuideWithLineage(ctx, runtime, dir, terminal, client, program, diagnostics,
		defaultStdioLineageInspector())
}

// bindStdioGuideWithLineage is bindStdioGuide using an explicit process lineage
// inspector for testing and session consistency.
func bindStdioGuideWithLineage(
	ctx context.Context, runtime projectRuntime, dir, terminal, client, program string, diagnostics io.Writer,
	lineage stdioLineageInspector,
) (*stdioRelay, guideReconnect, error) {
	state, management, err := openStdioGuideProject(ctx, runtime, dir, diagnostics)
	if err != nil {
		return nil, nil, err
	}
	projectID := state.Record.ID
	reconnect := func(ctx context.Context) (*stdioRelay, error) {
		return reconnectStdioGuide(ctx, runtime, dir, projectID, program, diagnostics)
	}
	payload := lineage.attachPayload(ctx, terminal, client, program)
	attached, err := management.AttachGuide(ctx, payload)
	if err != nil {
		err = fmt.Errorf("attach this agent as the project's guide: %w", err)
		if unanswered := new(unansweredCall); errors.As(err, &unanswered) {
			return nil, reconnect, err
		}
		return nil, nil, err
	}
	relay, err := connectStdioGuide(ctx, state, attached.Handle, program, diagnostics)
	if err != nil {
		return nil, reconnect, err
	}
	return relay, reconnect, nil
}

// reconnectStdioGuide connects a guide session that sent its attach to the
// project with ID projectID again, as the project's registered guide under
// its own program, for example after a restart or a credential change. It
// never attaches: a session attaches once, so one that another session
// replaced since, or whose lost attach never reached the server, cannot take
// the Architect by reconnecting, and its reports stay refused. It finds the
// project's state folder at dir without writing anything, then reopens that
// project under its start lock: a folder that was removed or now holds
// another project is refused there, before anything is created or started,
// even when the removal or replacement finished after this lookup.
// Otherwise it starts the server when needed and hands over model settings
// as the first bind does, then reads the guide's current credential. It
// relays to whatever build serves the project, since an update may have
// replaced the server the session attached to.
func reconnectStdioGuide(
	ctx context.Context, runtime projectRuntime, dir, projectID, program string, diagnostics io.Writer,
) (*stdioRelay, error) {
	if err := runtime.preflight(false); err != nil {
		return nil, err
	}
	state, err := findStdioProject(runtime, dir, errStdioProjectReplaced)
	if err != nil {
		return nil, err
	}
	_, _, err = runtime.attachProject(ctx, state, reopenProject(projectID), anyBuild, nil)
	if errors.Is(err, project.ErrProjectReplaced) {
		return nil, errStdioProjectReplaced
	}
	if err != nil {
		return nil, err
	}
	handle, found := registeredGuide(state)
	if !found {
		return nil, errors.New("this project has no Architect registered, so this session cannot connect as its Architect; ask the user to restart this coding session so it attaches again")
	}
	return connectStdioGuide(ctx, state, handle, program, diagnostics)
}

// openStdioGuideProject checks the host, then starts or attaches to the
// project server of the physical folder dir and returns the project and its
// management client.
func openStdioGuideProject(
	ctx context.Context, runtime projectRuntime, dir string, diagnostics io.Writer,
) (*project.State, *genproject.Client, error) {
	if err := runtime.preflight(false); err != nil {
		return nil, nil, err
	}
	state, err := runtime.admitAndDiscover(ctx, dir)
	if err != nil {
		return nil, nil, err
	}
	management, created, err := runtime.attachProject(ctx, state, createOrLoadProject, confirmBuild, nil)
	if created {
		err = errors.Join(err, writeProjectCreatedNotice(diagnostics))
	}
	if err != nil {
		return nil, nil, err
	}
	return state, management, nil
}

// connectStdioGuide hands the project server this process's model provider
// settings and returns a relay with the current credential of the guide
// handle, sending program on every call.
func connectStdioGuide(
	ctx context.Context, state *project.State, handle, program string, diagnostics io.Writer,
) (*stdioRelay, error) {
	if err := handOverModelSettings(ctx, state, modelsettings.Select(os.Environ()), diagnostics); err != nil {
		return nil, err
	}
	credential, err := state.AgentCredential(handle)
	if err != nil {
		return nil, fmt.Errorf("read the guide's credential: %w", err)
	}
	return newStdioRelay(state, credential, program), nil
}

// discoverRunningStdioProject resolves the nearest initialized project for dir
// without creating state, verifies its card store lock is held, and confirms
// the answering server owns that project (accepting any build).
func discoverRunningStdioProject(
	ctx context.Context, runtime projectRuntime, dir string, missingErr error,
) (*project.State, error) {
	state, err := findStdioProject(runtime, dir, missingErr)
	if err != nil {
		return nil, err
	}
	inUse, err := controlplane.CardStoreInUse(state.CardsDir())
	if err != nil {
		return nil, err
	}
	if !inUse {
		return nil, errStdioServerStopped
	}
	if _, err := confirmProject(ctx, state, projectClient(state)); err != nil {
		return nil, fmt.Errorf("%s: %w", projectHolder(state), err)
	}
	return state, nil
}

// findStdioProject reads the nearest initialized project at or above dir
// without creating or changing any file, and returns missingErr when there is
// none.
func findStdioProject(runtime projectRuntime, dir string, missingErr error) (*project.State, error) {
	root, err := runtime.operatorRootCandidate(dir)
	if err != nil {
		return nil, err
	}
	if err := validateOperatorPrivateDir(root); errors.Is(err, os.ErrNotExist) {
		return nil, missingErr
	} else if err != nil {
		return nil, fmt.Errorf("read operator storage root %s: %w", root, err)
	}
	state, err := project.Discover(root, dir)
	if err != nil {
		return nil, err
	}
	if state.Record.ID == "" {
		return nil, missingErr
	}
	return state, nil
}

// registeredGuide returns the handle of the guide registered in state's
// project. A project registers at most one guide.
func registeredGuide(state *project.State) (string, bool) {
	for handle, agent := range state.Record.Agents {
		if agent.Role == string(controlplane.CallerGuide) {
			return handle, true
		}
	}
	return "", false
}

// managedGuideRegistered reports read-only whether terminal matches the
// persisted managed guide terminal for the nearest running project above dir,
// waiting briefly for any in-flight managed guide launch to finish persisting
// its terminal address. It creates no directories and starts no server.
func managedGuideRegistered(ctx context.Context, runtime projectRuntime, dir, terminal string) bool {
	if terminal == "" {
		return false
	}
	root, err := runtime.operatorRootCandidate(dir)
	if err != nil {
		return false
	}
	if err := validateOperatorPrivateDir(root); err != nil {
		return false
	}
	state, err := project.Discover(root, dir)
	if err != nil || state.Record.ID == "" {
		return false
	}
	inUse, err := controlplane.CardStoreInUse(state.CardsDir())
	if err != nil || !inUse {
		return false
	}
	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := state.WaitForGuideLaunch(waitCtx); err != nil {
		return false
	}
	state, err = project.Discover(root, dir)
	if err != nil || state.Record.ID == "" {
		return false
	}
	_, ok, err := findManagedGuideHandle(state, dir, terminal)
	return err == nil && ok
}

// findManagedGuideHandle returns the registered guide handle when state records
// terminal as the managed guide terminal and dir lies within its working folder.
func findManagedGuideHandle(state *project.State, dir, terminal string) (string, bool, error) {
	if terminal == "" {
		return "", false, nil
	}
	for handle, agent := range state.Record.Agents {
		if agent.Role != string(controlplane.CallerGuide) || agent.Terminal != terminal {
			continue
		}
		within, err := stdioWithin(agent.Folder, dir)
		if err != nil {
			return "", false, err
		}
		if within {
			return handle, true, nil
		}
	}
	return "", false, nil
}

// bindStdioManagedGuide connects a Highbay-managed guide session directly to
// the project's running server with its registered credential so both discovery
// and tool calls use that running server even after an on-disk binary upgrade.
func bindStdioManagedGuide(
	ctx context.Context, runtime projectRuntime, dir, terminal, program string,
) (*stdioRelay, error) {
	notRegistered := errors.New("this managed Architect session is no longer registered for this project; ask the user to reopen or restart the Architect")
	// The program inherits its ID before the launcher can save its terminal.
	// Legacy callers already waited while determining whether to bind here.
	if program != "" && !managedGuideRegistered(ctx, runtime, dir, terminal) {
		return nil, notRegistered
	}
	state, err := discoverRunningStdioProject(ctx, runtime, dir, notRegistered)
	if err != nil {
		return nil, err
	}
	handle, found, err := findManagedGuideHandle(state, dir, terminal)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, notRegistered
	}
	credential, err := state.AgentCredential(handle)
	if errors.Is(err, os.ErrNotExist) {
		return nil, notRegistered
	}
	if err != nil {
		return nil, fmt.Errorf("read the guide's credential: %w", err)
	}
	return newStdioRelay(state, credential, program), nil
}

// bindStdioWorker finds the project whose working copy named folder holds
// dir and returns a relay with the registered agent's credential. Builders
// and testers can also connect from an ancestor of their registered folder
// inside the same worktree if it leads to exactly one registration for their role.
// The worker uses the running project's protocol and catalog, which can
// come from a different build. A stopped server or a missing registration
// is an error the agent reports to the user.
func bindStdioWorker(
	ctx context.Context, runtime projectRuntime, dir string, role controlplane.CallerKind, folder, program string,
) (*stdioRelay, error) {
	noProject := fmt.Errorf("this %s folder belongs to no Highbay project; work only in the folder your assignment names", folder)
	state, err := discoverRunningStdioProject(ctx, runtime, dir, noProject)
	if err != nil {
		return nil, err
	}
	var registered, matching []string
	for handle, agent := range state.Record.Agents {
		if agent.Role != string(role) {
			continue
		}
		registered = append(registered, handle)
		within, err := stdioWithin(agent.Folder, dir)
		if err != nil {
			return nil, err
		}
		if within {
			matching = append(matching, handle)
		}
	}
	if len(matching) == 0 && len(registered) > 0 &&
		(role == controlplane.CallerBuilder || role == controlplane.CallerTestWriter) {
		worktreeRoot := filepath.Join(state.Record.Directory, folder)
		inWorktree, err := stdioWithin(worktreeRoot, dir)
		if err != nil {
			return nil, err
		}
		if !inWorktree {
			return nil, noProject
		}
		for _, handle := range registered {
			within, err := stdioWithin(dir, state.Record.Agents[handle].Folder)
			if err != nil {
				return nil, err
			}
			if within {
				matching = append(matching, handle)
			}
		}
	}
	switch {
	case len(registered) == 0:
		return nil, fmt.Errorf("this project has no registered %s; ask the user to start the build's agents from the views page", role)
	case len(matching) != 1:
		return nil, fmt.Errorf("this folder is not the working folder of this project's %s; work only in the folder your assignment names", role)
	}
	handle := matching[0]
	credential, err := state.AgentCredential(handle)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("the project's %s has no credential yet; ask the user to start the build's agents from the views page", role)
	}
	if err != nil {
		return nil, fmt.Errorf("read the %s credential: %w", role, err)
	}
	return newStdioRelay(state, credential, program), nil
}

// stdioWithin reports whether dir is in root's physical subtree; a missing
// root holds nothing.
func stdioWithin(root, dir string) (bool, error) {
	within, err := abspath.Within(root, dir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return within, err
}

// newStdioRelay connects to state's server as the agent holding credential,
// with the management transport's proxy and redirect refusal but no overall
// timeout: the request's context ends it. program is the program_id the
// session attached with as the guide, or empty when it did not attach.
func newStdioRelay(state *project.State, credential, program string) *stdioRelay {
	client := projectHTTPClient()
	client.Timeout = 0
	return &stdioRelay{
		endpoint: state.Origin() + "/mcp", credential: credential, program: program, http: client,
	}
}
