// This file reports the running server's version and installs a newer
// release in place: the page and the highbay update command ask, the
// composition root's bindings download, verify and install, and the server
// then shuts down in order and is replaced by the new executable.
package project

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/selfexe"
	"github.com/goadesign/highbay/internal/selfupdate"
)

type (
	// UpdateDependencies binds what the server needs to report its version
	// and replace itself with a newer release. The composition root supplies
	// them with BindUpdates before the server listens; a server without
	// them reports a development build and can install nothing.
	UpdateDependencies struct {
		// Version is the version this executable reports, such as v0.5.0,
		// or (devel) for a build that is not a release.
		Version string
		// Latest reads the newest stable release.
		Latest func(context.Context) (selfupdate.Release, error)
		// CanAutoUpdate reports whether this installation can be replaced
		// in place and, when it cannot, the command that updates it.
		CanAutoUpdate func() (can bool, manualCommand string)
		// Install installs exactly version (three numbers, no prefix) and
		// returns the release it installed, checked to report version. The
		// installer's lock on the release's folder is held until the release
		// is closed or replaces the server.
		Install func(ctx context.Context, version string) (InstalledRelease, error)
		// BindInstalled binds the executable its installed path holds now
		// and returns it with the hex SHA-256 of the bytes it bound. It
		// installs and sets up nothing: the build a person installed there
		// themselves keeps the setup they gave it.
		BindInstalled func() (build ReplacementBuild, digest string, err error)
	}

	// ReplacementBuild is an executable bound for this server to become,
	// held as exact bytes, so the server it replaces this one with runs
	// them whatever its installed path holds by then. The server calls
	// Replace, then Close when Replace failed, or Close alone, once.
	ReplacementBuild interface {
		// Replace prepares handoff for the replacing process and starts
		// the server's ordered shutdown, after which the composition root
		// replaces this process with the build and gives up what binds it.
		// The card store's lock stays held from this server to the
		// replacing one (controlplane.CardsLock), so no highbay command
		// starts a second server in between. start is the project's start
		// lock when ReplaceBuild accepted: the replacing process inherits
		// it and closes it once it answers, which is what the highbay
		// command that asked waits for. It is nil for an update, whose
		// start lock the highbay command that asked holds, or nobody when
		// a page asked.
		//
		// The server calls it while it holds the locks that admit work,
		// model changes and sessions, so it never waits for the replacing
		// process or for other work. When it cannot prepare the whole
		// handoff it returns an error and changes nothing: nothing it
		// prepared stays open, no shutdown starts and the server keeps
		// serving.
		Replace(start *Lock, handoff Handoff) error
		// Close gives the build up when the server keeps serving.
		Close() error
	}

	// Handoff is what a project server holds only in memory and passes to
	// the server that replaces it, so that open pages stay signed in and
	// model use continues without a new hand-over. The session credentials
	// and the provider settings are secrets: never save or log them.
	Handoff struct {
		// Sessions maps each browser session's credential to its session
		// id, as RestoreBrowserSessions restores them.
		Sessions map[string]string
		// Model is the control plane's held provider settings and model
		// choice, as controlplane.Options.Model restores them.
		Model controlplane.ModelState
	}

	// InstalledRelease is a release Install installed. Its Close also
	// releases the installer's lock. ApplyUpdate calls Prepare, then either
	// Replace or Close, once.
	InstalledRelease interface {
		ReplacementBuild
		// Prepare runs the release's own setup, which refreshes the
		// programs it works with and its registrations with coding agents.
		Prepare(ctx context.Context) error
	}
)

// developmentVersion is the version of a build that is not a release.
const developmentVersion = "(devel)"

// BindUpdates supplies the release bindings before the server listens.
func (s *Server) BindUpdates(updates UpdateDependencies) {
	s.updates = updates
}

// GetUpdateStatus tells the page whether a newer stable release exists and
// whether this server can install it in place. It returns
// release_unavailable when the newest release cannot be read.
func (s *Server) GetUpdateStatus(ctx context.Context) (*genproject.UpdateStatusResult, error) {
	if err := operationOnly(ctx, "get_update_status"); err != nil {
		return nil, err
	}
	if s.updates.Latest == nil || s.updates.CanAutoUpdate == nil {
		return nil, genproject.MakeReleaseUnavailable(errors.New("this Highbay build does not check for releases"))
	}
	release, err := s.updates.Latest(ctx)
	if err != nil {
		// The error may quote what the release server answered.
		return nil, genproject.MakeReleaseUnavailable(errors.New("the latest Highbay release could not be read; check the network connection and try again"))
	}
	result := &genproject.UpdateStatusResult{
		CurrentVersion: s.version(),
		LatestVersion:  "v" + release.Version,
		ReleaseURL:     release.URL,
	}
	if current, stable := selfupdate.NormalizeBuildVersion(s.version()); stable {
		result.UpdateAvailable = selfupdate.VersionBefore(current, release.Version)
	}
	can, manual := s.updates.CanAutoUpdate()
	result.CanAutoUpdate = can
	if !can {
		result.ManualCommand = &manual
	}
	return result, nil
}

// ApplyUpdate installs exactly the release the caller approved and has the
// server replace itself with it, keeping open pages signed in. It answers
// "up_to_date" when this server already runs that version, and
// "restarting" once the new executable is installed and prepared; the
// server then refuses new work and team operations, including one already
// waiting for the team, finishes the requests in progress, shuts down in
// order and becomes the new version on the same address.
//
// The update never interrupts work this process owns: a check or repair, a
// build being prepared, a Story refresh, a test report being evaluated, the
// project's initialization, a live target or a team operation. It refuses
// before installing while such work runs, and checks again when the
// replacement starts, since work can start while the release is installed
// and set up. Verification runs continue in their own processes on their
// original build and do not block it.
//
// It returns unprocessable for a version that is not three numbers,
// conflict while another update is in progress, when this installation
// cannot be updated in place, when the installed executable is already
// newer, or while work the replacement would interrupt runs, and
// release_unavailable when the release cannot be fetched or verified. Once
// accepted, the installation continues if the caller disconnects.
func (s *Server) ApplyUpdate(ctx context.Context, p *genproject.ApplyUpdatePayload) (*genproject.ApplyUpdateResult, error) {
	if err := operationOnly(ctx, "apply_update"); err != nil {
		return nil, err
	}
	target := strings.TrimPrefix(strings.TrimSpace(p.Version), "v")
	if _, err := selfupdate.ParseVersion(target); err != nil {
		return nil, genproject.MakeUnprocessable(errors.New("the version to install must be three numbers, such as 0.5.1"))
	}
	ctx, span := otel.Tracer("highbay/project").Start(context.WithoutCancel(ctx), "highbay.project.apply_update")
	defer span.End()
	span.SetAttributes(attribute.String("highbay.update.target", target))
	refuse := func(refusal error, reason string) (*genproject.ApplyUpdateResult, error) {
		span.SetAttributes(attribute.String("highbay.update.outcome", reason))
		return nil, refusal
	}
	if current, stable := selfupdate.NormalizeBuildVersion(s.version()); stable && current == target {
		span.SetAttributes(attribute.String("highbay.update.outcome", "up_to_date"))
		return &genproject.ApplyUpdateResult{Status: "up_to_date", Version: "v" + target}, nil
	}
	updates := s.updates
	if updates.CanAutoUpdate == nil || updates.Install == nil {
		return refuse(genproject.MakeConflict(errors.New("this Highbay build cannot update itself")), "unsupported")
	}
	if !s.updating.TryLock() {
		return refuse(genproject.MakeConflict(errors.New("an update is already in progress; wait for Highbay to restart")), "in_progress")
	}
	// The lock is kept once the replacement is under way: no second update
	// may start in a server that is shutting down to be replaced.
	replacing := false
	defer func() {
		if !replacing {
			s.updating.Unlock()
		}
	}()
	if can, manual := updates.CanAutoUpdate(); !can {
		return refuse(genproject.MakeConflict(errors.New("this installation cannot update itself; update it with: "+manual)), "manual")
	}
	if s.shutdownWork == nil {
		return refuse(genproject.MakeConflict(errors.New("this Highbay server cannot confirm what work it is running; restart Highbay, then update")), "work_state_unknown")
	}
	// Nothing is installed while work the replacement would interrupt runs.
	if work := s.updateBlocker(); work != "" {
		span.SetAttributes(attribute.String("highbay.update.blocked_by", work))
		return refuse(genproject.MakeConflict(fmt.Errorf("Highbay cannot update while %s; update when it finishes", BlockedWorkPhrase(work))), "busy")
	}
	installed, err := updates.Install(ctx, target)
	switch {
	case errors.Is(err, selfupdate.ErrReleaseUnavailable):
		return refuse(genproject.MakeReleaseUnavailable(errors.New("Highbay v"+target+" could not be downloaded or verified; check the network connection and try again")), "release_unavailable")
	case errors.Is(err, selfupdate.ErrWouldDowngrade):
		return refuse(genproject.MakeConflict(errors.New("the installed Highbay is already newer than v"+target+"; restart Highbay to run it")), "would_downgrade")
	case errors.Is(err, selfexe.ErrExecuteDenied) || errors.Is(err, selfexe.ErrExecuteCheckUnavailable):
		// The release is installed, but this system will not let this
		// server run it in place.
		span.RecordError(errors.New("bind the installed release"))
		span.SetStatus(codes.Error, "bind the installed release")
		return refuse(genproject.MakeConflict(errors.New(executeAccessRefusal(target, s.version(), err))), "execute_access")
	case err != nil:
		// The installer's error may name paths and command output.
		span.RecordError(errors.New("install failed"))
		span.SetStatus(codes.Error, "install the update")
		return refuse(genproject.MakeConflict(errors.New("Highbay v"+target+" could not be installed here; update it from a terminal with highbay update")), "install_failed")
	}
	if err := installed.Prepare(ctx); err != nil {
		span.RecordError(errors.New("setup of the new version failed"))
		span.SetStatus(codes.Error, "prepare the update")
		if closeErr := installed.Close(); closeErr != nil {
			span.RecordError(errors.New("give up the installed release"))
		}
		return refuse(genproject.MakeConflict(errors.New("Highbay v"+target+" is installed but its setup did not finish; run highbay up in a terminal, then start Highbay again")), "prepare_failed")
	}
	// Every highbay update holds the start lock from before it asks until
	// this server answers on the release, so the update takes none.
	blocker, err := s.replaceWhenIdle(span, installed, nil)
	if err != nil {
		return refuse(genproject.MakeConflict(fmt.Errorf(
			"Highbay v%s is installed, but this server still runs %s because it could not pass its open pages' sign-ins and model settings to the new version; to start v%s, run highbay stop, then highbay",
			target, s.version(), target)), "handoff_failed")
	}
	if blocker != "" {
		span.SetAttributes(attribute.String("highbay.update.blocked_by", blocker))
		return refuse(genproject.MakeConflict(fmt.Errorf("Highbay v%s is installed, but this server still runs %s because %s; update again when it finishes", target, s.version(), BlockedWorkPhrase(blocker))), "busy")
	}
	replacing = true
	span.SetAttributes(attribute.String("highbay.update.outcome", "restarting"))
	return &genproject.ApplyUpdateResult{Status: "restarting", Version: "v" + target}, nil
}

// executeAccessRefusal says why this server still runs running after
// installing target, from refusal, the selfexe error that refused it: this
// system did not let it run the installed file, or its own copy of it in the
// project's state folder, or could not check that it may. A restart runs the
// installed file, so the restart step is given at once only when the copy was
// refused, and otherwise once that file reports target.
func executeAccessRefusal(target, running string, refusal error) string {
	because := "this system did not allow it to run"
	if errors.Is(refusal, selfexe.ErrExecuteCheckUnavailable) {
		because = "this system could not check that it may run"
	}
	if errors.Is(refusal, selfexe.ErrCopyRefused) {
		return fmt.Sprintf("Highbay v%s is installed, but this server still runs %s because %s the new version from the project's state folder; to start v%s, run highbay stop, then highbay",
			target, running, because, target)
	}
	return fmt.Sprintf("Highbay v%s is installed, but this server still runs %s because %s the installed highbay; once highbay version reports v%s in a terminal, run highbay stop, then highbay",
		target, running, because, target)
}

// replaceWhenIdle hands build start and this server's handoff (see
// ReplacementBuild.Replace) and starts this server's ordered shutdown,
// unless work the replacement would interrupt runs. ApplyUpdate and
// ReplaceBuild both commit through it, after their own checks and while the
// caller holds s.updating. Otherwise it closes build and start and returns
// the blocker, "team_active" or a control plane work, or the error that kept
// build from preparing the handoff.
func (s *Server) replaceWhenIdle(span trace.Span, build ReplacementBuild, start *Lock) (blocker string, err error) {
	// Work may have started while the build was bound or set up: the
	// control plane decides again while it holds the locks that admit work
	// and model changes, and passes the model state on. Team operations are
	// admitted under the team lock, so closing the team in the same step
	// refuses one that was waiting for this decision. Sessions are issued
	// under s.mu, so the copy handed over is the last one.
	var prepareErr error
	replaced, work := s.shutdownWork.ReplaceWhileIdle(func(model controlplane.ModelState) bool {
		if !s.team.TryLock() {
			return false
		}
		defer s.team.Unlock()
		s.mu.Lock()
		defer s.mu.Unlock()
		prepareErr = build.Replace(start, Handoff{Sessions: maps.Clone(s.sessions), Model: model})
		if prepareErr != nil {
			return false
		}
		s.sessionsHandedOver = true
		s.team.closed = true
		return true
	})
	if replaced {
		return "", nil
	}
	if err := build.Close(); err != nil {
		span.RecordError(errors.New("give up the bound build"))
	}
	if start != nil {
		if err := start.Close(); err != nil {
			span.RecordError(errors.New("release the project start lock"))
		}
	}
	if prepareErr != nil {
		// The error may name sizes and system limits, never a secret, but
		// the caller's refusal says what to do.
		span.RecordError(errors.New("prepare the handoff for the next server"))
		span.SetStatus(codes.Error, "prepare the handoff")
		return "", prepareErr
	}
	if work == controlplane.NoProjectWork {
		// The callback refuses otherwise only for a running team operation.
		return "team_active", nil
	}
	return string(work), nil
}

// updateBlocker names the team operation or control plane work that
// replacing this process now would interrupt, reading it without waiting for
// that work or keeping any from starting.
func (s *Server) updateBlocker() string {
	if !s.team.TryLock() {
		return "team_active"
	}
	s.team.Unlock()
	return string(s.shutdownWork.InterruptedWork())
}

// operationOnly admits the caller kinds the one role table allows for
// operation, and answers every other caller as forbidden.
func operationOnly(ctx context.Context, operation string) error {
	principal, ok := controlplane.PrincipalFromContext(ctx)
	if !ok || !controlplane.OperationAllowed(principal.Kind, operation) {
		return genproject.MakeForbidden(errors.New("caller may not call " + operation))
	}
	return nil
}

// version returns the version this server reports.
func (s *Server) version() string {
	if s.updates.Version == "" {
		return developmentVersion
	}
	return s.updates.Version
}
