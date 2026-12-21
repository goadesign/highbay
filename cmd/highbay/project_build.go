// This file pins the build a project server runs, so the build it serves,
// the build it reports and the build its helpers start stay one while an
// install replaces the executable it started from.
package main

import (
	"os"

	"github.com/goadesign/highbay/internal/project"
	"github.com/goadesign/highbay/internal/selfexe"
)

// pinBuild makes the build this process runs the one the server and every
// helper it starts run. On macOS it first replaces this process with a
// private copy of its executable in state's executables folder, running the
// same arguments, and finds that copy again once it runs there; inherited
// descriptors such as the update handoff pass through untouched. It returns
// the path the build was installed at, which an update replaces.
func (runtime projectRuntime) pinBuild(state *project.State) (string, error) {
	pinned, err := selfexe.Adopt()
	if err != nil {
		return "", err
	}
	if !pinned {
		if err := runtime.pinExecutable(state.ExecutablesDir(), os.Args[1:], os.Environ()); err != nil {
			return "", err
		}
	}
	return selfexe.Installed()
}
