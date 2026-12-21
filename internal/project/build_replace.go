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
)

// ReplaceBuild accepts the replacement only while this server runs the
// build the caller observed, its installed path holds the caller's build,
// and no work the replacement would interrupt runs. It then shares the
// update's commit: the server refuses new work, takes the project's start
// lock for the replacing server and shuts down in order, after which the
// composition root execs the bound build with the open pages' sign-ins and
// the model settings. A refusal leaves the server serving its own build.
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
	build, digest, err := s.updates.BindInstalled()
	if err != nil {
		// The error names private paths.
		span.RecordError(errors.New("bind the installed build"))
		span.SetStatus(codes.Error, "bind the installed build")
		return errors.New("this Highbay server could not read the build at its installed path")
	}
	// The bound bytes are the ones the replacing server runs, so an
	// installer that changed the path since the caller started is refused.
	if digest != p.Next {
		if err := build.Close(); err != nil {
			span.RecordError(errors.New("give up the bound build"))
		}
		return refuse("installed_differs")
	}
	blocker, err := s.replaceWhenIdle(span, build)
	if err != nil {
		return errors.New("this Highbay server could not lock its project's state folder")
	}
	if blocker != "" {
		return refuse(blocker)
	}
	replacing = true
	span.SetAttributes(attribute.String("highbay.replace_build.outcome", "restarting"))
	return nil
}
