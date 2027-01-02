// This file moves the Architect's draft folder aside for highbay reset. The
// reset removes the private record that pairs the folder with the project's
// saved designs, and a new project refuses a draft folder without that record.
package controlplane

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/renameat"
	"golang.org/x/sys/unix"
)

// DraftMove is the new place highbay reset gives the Architect's draft folder.
// The zero value means the project has no draft folder. Two moves compare
// equal when the folder and the free name beside it are still the same, so a
// reset can check that it does what the person confirmed.
type DraftMove struct {
	// From is the draft folder's name in the project folder.
	From string
	// To is the free name in the project folder that the draft gets. Like
	// every folder Highbay keeps there, it starts with ".highbay-", so project
	// scans and check copies leave it out.
	To string
}

// InspectDraftMove returns the move a reset of the project in workspace makes,
// without changing anything. It refuses a link, a file, or a folder without
// Highbay's marker at the draft's path: Highbay can't tell whose it is, and a
// new project could not use the path until the person moves it.
func InspectDraftMove(workspace string) (_ DraftMove, retErr error) {
	project, err := os.OpenRoot(workspace)
	if err != nil {
		return DraftMove{}, fmt.Errorf("open the project folder: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, project.Close()) }()
	if _, err := project.Lstat(draftFolderName); errors.Is(err, fs.ErrNotExist) {
		return DraftMove{}, nil
	} else if err != nil {
		return DraftMove{}, fmt.Errorf("inspect the Architect's draft folder: %w", err)
	}
	unconfirmed := fmt.Errorf("reset can't confirm that Highbay made %s, so nothing was removed. "+
		"Move it out of the project folder, then run highbay reset again", filepath.Join(workspace, draftFolderName))
	marker, err := designeval.ReadRegularFile(project, path.Join(draftFolderName, ".gitignore"), maxLayoutFileBytes)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, designeval.ErrNotRegularFile), errors.Is(err, designeval.ErrFileTooLarge):
		return DraftMove{}, unconfirmed
	case err != nil:
		return DraftMove{}, fmt.Errorf("read the Architect's draft folder: %w", err)
	}
	if _, err := draftMarkerStart(string(marker)); err != nil {
		return DraftMove{}, unconfirmed
	}
	to := draftFolderName + "-old"
	for n := 2; ; n++ {
		if _, err := project.Lstat(to); errors.Is(err, fs.ErrNotExist) {
			return DraftMove{From: draftFolderName, To: to}, nil
		} else if err != nil {
			return DraftMove{}, fmt.Errorf("find a free name for the Architect's draft folder: %w", err)
		}
		to = draftFolderName + "-old-" + strconv.Itoa(n)
	}
}

// Apply renames the draft folder in workspace, an absolute path. It does
// nothing for the zero move. The rename fails rather than replace anything
// saved at the new name meanwhile. It is the only step, so an error always
// means that the draft is still at its old name.
func (m DraftMove) Apply(workspace string) error {
	if m == (DraftMove{}) {
		return nil
	}
	if err := renameat.NoReplace(
		unix.AT_FDCWD, filepath.Join(workspace, m.From), unix.AT_FDCWD, filepath.Join(workspace, m.To),
	); err != nil {
		return fmt.Errorf("move the Architect's draft folder: %w", err)
	}
	return nil
}
