// This file checks service imports in the design a Story refresh reads.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"

	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/importguard"
)

type storyDesignImports struct {
	pending    []importguard.SourceFinding
	diagnostic string
	details    string
}

// checkStoryDesignImports applies the proposed locations and package rules
// once. An unapproved finding in an edited or new file fails the refresh.
// An exact committed occurrence can wait for the first eligible proposal
// when the complete package plan was available.
func (c *ControlPlane) checkStoryDesignImports(
	ctx context.Context, repo, prefix, commit, entryDir string, authored map[string]string, goMod string,
	locations map[string]importguard.ServiceLocation, layout *importguard.ServiceSourceLayout,
) (result storyDesignImports, retErr error) {
	source := gitread.NewModuleSource(ctx, repo, prefix, commit)
	defer func() { retErr = errors.Join(retErr, source.Close()) }()
	var findings []importguard.SourceFinding
	var err error
	if layout == nil {
		findings, err = importguard.ScanDesignImports(ctx, authored, goMod, entryDir, locations, source)
	} else {
		findings, err = importguard.ScanAuthoredServicePackageImports(ctx, authored, goMod, *layout, source)
	}
	if err != nil {
		var contract *importguard.SharedContractSourceError
		var designFile *importguard.UnparsableSourceError
		switch {
		case errors.As(err, &contract):
			result.details = "\n" + contract.Error() + "."
		case errors.As(err, &designFile):
			result.details = "\n" + designFile.File + " contains invalid Go syntax."
		}
		if result.details != "" {
			result.details += " If you changed the project commit, call update_draft. Call refresh_story again."
		}
		result.diagnostic = "Could not inspect service design imports in the project commit. " +
			"Correct the import or restore its committed source, then check the design again."
		return result, err
	}
	if len(findings) == 0 {
		return result, nil
	}
	approved, err := c.approvedRepositoryImports(ctx, repo, prefix, commit, commit, nil)
	if err != nil {
		result.diagnostic = "Could not verify the saved service import review. Restore the project and its check records, then call refresh_story again."
		return result, err
	}
	_, blocked := importguard.PartitionSourceFindings(findings, approved)
	var message strings.Builder
	var checked string
	unchanged := false
	for _, issue := range blocked {
		if layout != nil && checked != issue.File {
			checked = issue.File
			unchanged, err = matchesCommittedDesignFile(source, issue.File, authored[issue.File])
			if err != nil {
				return result, err
			}
		}
		if unchanged {
			result.pending = append(result.pending, issue)
			continue
		}
		fmt.Fprintf(&message, "%s %s.\n", issue.File, issue.Message)
	}
	if message.Len() != 0 {
		message.WriteString("Correct the file or change the proposed service or generated package ownership. " +
			"If the project commit changed, call update_draft. Then call refresh_story again.")
		result.diagnostic = message.String()
	}
	return result, nil
}

// matchesCommittedDesignFile compares only as many bytes as the captured
// draft holds. Missing source is a new file, not support for a review.
func matchesCommittedDesignFile(source *gitread.ModuleSource, name, text string) (bool, error) {
	file, err := source.OpenFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(len(text))+1))
	return string(data) == text, errors.Join(err, file.Close())
}
