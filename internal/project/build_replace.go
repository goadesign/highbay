// This file lets a highbay command replace the running project server with
// the build its installed path holds, as an accepted update does but without
// installing anything: a developer who installed a build there themselves
// asks the server they find running to become it.
package project

import (
	"context"
	"errors"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"

	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/selfexe"
)

// blockedWorkPhrases describe the team or project work that prevents replacing the server.
var blockedWorkPhrases = map[string]string{
	"team_active":       "a team operation is running",
	"check":             "a check or repair is running",
	"build_preparation": "a build is being prepared",
	"story_refresh":     "a Story refresh is running",
	"test_report":       "a test report is being evaluated",
	"initialization":    "the project is being initialized",
	"live_target":       "a live target is running or starting",
	"project_start":     "another highbay command is opening or stopping this project",
}

// BlockedWorkPhrase completes a sentence such as "Highbay cannot restart
// while …" with the work preventing replacement. Both the launcher’s
// replace_build call and the server’s release update use it. It returns ""
// for a cause it does not describe.
func BlockedWorkPhrase(cause string) string {
	return blockedWorkPhrases[cause]
}

// ReplaceBuild accepts the replacement only while this server runs the
// build the caller observed, its installed path holds the caller's build,
// and no work the replacement would interrupt runs. It takes the project's
// start lock for the replacing server, which releases it once it answers:
// the highbay command that asked waits for that lock. It then shares the
// update's commit: the bound build prepares the open pages' sign-ins and
// the model settings for the next server, the server refuses new work and
// shuts down in order, and the composition root then execs the bound build
// with them. A refusal, handoff_failed included when the handoff cannot be
// prepared, leaves the server serving its own build.
func (s *Server) ReplaceBuild(ctx context.Context, p *genproject.ReplaceBuildPayload) error {
	if err := managementOnly(ctx, "replace_build"); err != nil {
		return err
	}
	ctx, span := otel.Tracer("highbay/project").Start(context.WithoutCancel(ctx), "highbay.project.replace_build")
	defer span.End()
	refuse := func(cause string) error {
		span.SetAttributes(attribute.String("highbay.replace_build.outcome", cause))
		return &genproject.BuildReplacementRefusal{Name: "replacement_refused", Cause: cause}
	}
	if p.Running != s.build {
		return refuse("build_changed")
	}
	if s.updates.BindInstalled == nil {
		return errors.New("this Highbay server cannot replace its build")
	}
	if !s.updating.TryLock() {
		return refuse("in_progress")
	}
	// The lock is kept once the replacement is under way, as for an update.
	replacing := false
	defer func() {
		if !replacing {
			s.updating.Unlock()
		}
	}()
	if s.shutdownWork == nil {
		return refuse("work_state_unknown")
	}
	// Nothing is bound while work the replacement would interrupt runs.
	if work := s.updateBlocker(); work != "" {
		return refuse(work)
	}
	// The caller holds no start lock while it asks: a held one means another
	// highbay command is opening or stopping the project.
	start, err := s.state.TryStartLock()
	if err != nil {
		// The error names private paths.
		span.RecordError(errors.New("lock the project state folder"))
		span.SetStatus(codes.Error, "hold the project start lock")
		return errors.New("this Highbay server could not lock its project's state folder")
	}
	if start == nil {
		return refuse("project_start")
	}
	build, digest, err := s.updates.BindInstalled()
	if err != nil {
		if closeErr := start.Close(); closeErr != nil {
			span.RecordError(errors.New("release the project start lock"))
		}
		// This system refusing to run the installed build is a refusal the
		// span records as its outcome, not a failure of this server.
		switch {
		case errors.Is(err, selfexe.ErrExecuteCheckUnavailable):
			return refuse("execute_check_unavailable")
		case errors.Is(err, selfexe.ErrExecuteDenied):
			return refuse("execute_denied")
		}
		span.RecordError(errors.New("bind the installed build"))
		span.SetStatus(codes.Error, "bind the installed build")
		return errors.New("this Highbay server could not read the build at its installed path")
	}
	// The bound bytes are the ones the replacing server runs, so an
	// installer that changed the path since the caller started is refused.
	if digest != p.Next {
		if err := errors.Join(build.Close(), start.Close()); err != nil {
			span.RecordError(errors.New("give up the bound build"))
		}
		return refuse("installed_differs")
	}
	blocker, err := s.replaceWhenIdle(span, build, start)
	if err != nil {
		return refuse("handoff_failed")
	}
	if blocker != "" {
		return refuse(blocker)
	}
	replacing = true
	span.SetAttributes(attribute.String("highbay.replace_build.outcome", "restarting"))
	return nil
}
