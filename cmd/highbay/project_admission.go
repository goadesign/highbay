// This file gates new Highbay project bindings on deterministic repository
// classification before creating operator storage or persisting project state.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/project"
	"github.com/goadesign/highbay/internal/repoclass"
)

// admitAndDiscover resolves dir's Highbay project state while ensuring that a
// newly opened non-Go folder or incomplete scan is rejected before creating
// operator storage or writing project.json. It also catches a legacy non-Go
// parent record that would shadow a nested Go module.
func (runtime projectRuntime) admitAndDiscover(ctx context.Context, dir string) (*project.State, error) {
	physDir, err := abspath.Stored(dir)
	if err != nil {
		return nil, err
	}
	rootCandidate, err := runtime.operatorRootCandidate(physDir)
	if err != nil {
		return nil, err
	}
	if err := validateOperatorPrivateDir(rootCandidate); err == nil {
		state, err := project.Discover(rootCandidate, physDir)
		if err != nil {
			return nil, err
		}
		if state.Record.ID != "" {
			if err := checkShadowingParentProject(ctx, state, physDir); err != nil {
				return nil, err
			}
			return state, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, operatorRootError(rootCandidate, err)
	}

	// No existing project record covers physDir; classify before creating state.
	insp, err := repoclass.Inspect(ctx, physDir)
	if err != nil {
		return nil, fmt.Errorf("inspect repository at %s: %w", physDir, err)
	}
	if err := insp.UnsupportedError(); err != nil {
		return nil, err
	}

	root, err := runtime.operatorRoot(physDir)
	if err != nil {
		return nil, err
	}
	return project.Discover(root, physDir)
}

// checkShadowingParentProject refuses silently attaching a nested Go module to
// an ancestor folder whose saved project record is not a Go backend project.
func checkShadowingParentProject(ctx context.Context, state *project.State, physDir string) error {
	if state.Record.Directory == physDir {
		return nil
	}
	parentInsp, err := repoclass.Inspect(ctx, state.Record.Directory)
	if err != nil {
		return fmt.Errorf("inspect parent project folder %s: %w", state.Record.Directory, err)
	}
	if parentInsp.Class.Admissible() {
		return nil
	}
	childInsp, err := repoclass.Inspect(ctx, physDir)
	if err != nil {
		return fmt.Errorf("inspect workspace %s: %w", physDir, err)
	}
	if !childInsp.Class.IsGo() {
		return nil
	}
	return fmt.Errorf(
		"%w: parent folder %s has a saved Highbay project record (%s) that is not a Go project and shadows the Go module at %s; stop or remove the parent project state first",
		repoclass.ErrUnsupportedRepository,
		state.Record.Directory,
		state.Dir,
		physDir,
	)
}
