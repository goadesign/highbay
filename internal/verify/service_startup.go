// This file describes the setup that the control plane pins with an accepted
// verification run.
package verify

import (
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strings"

	"github.com/goadesign/highbay/verify/suite"
)

// ServiceStartup is the immutable version of a project's launch setup. It
// records the committed configuration the person reviewed and the service
// inputs that the scenario will use. Development values are held by reference.
type ServiceStartup struct {
	// ID is the server-assigned identity of the version presented for approval.
	ID string `json:"id"`
	// SourceCommit is the project commit the Tester read for this proposal.
	SourceCommit string `json:"source_commit"`
	// SourceBlobs maps each cited module-relative file to its exact Git blob ID.
	SourceBlobs map[string]string `json:"source_blobs"`
	// Launch contains the approved inputs for the suite's scenario lifecycle.
	Launch suite.LaunchSetup `json:"launch"`
}

// startupVersionID matches the random identities used for startup approvals.
var startupVersionID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Validate checks the persisted approval, including that every project file
// passed to a service is among the files the person reviewed.
func (s ServiceStartup) Validate() error {
	if !startupVersionID.MatchString(s.ID) || !IsCommitID(s.SourceCommit) {
		return errors.New("service startup requires a version and a full source commit")
	}
	if len(s.SourceBlobs) == 0 {
		return errors.New("service startup must cite the committed files used to prepare it")
	}
	for name, blob := range s.SourceBlobs {
		if !fs.ValidPath(name) || name == "." || strings.ContainsRune(name, '\\') || !IsCommitID(blob) {
			return fmt.Errorf("invalid committed startup source %q", name)
		}
	}
	if err := s.Launch.Validate(); err != nil {
		return err
	}
	for _, service := range s.Launch.Services {
		for _, value := range service.Args {
			if err := s.checkCitedFiles(value); err != nil {
				return err
			}
		}
		for _, value := range service.Env {
			if err := s.checkCitedFiles(value); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkCitedFiles rejects a launch input that refers to an unreviewed file.
func (s ServiceStartup) checkCitedFiles(value suite.LaunchValue) error {
	for _, part := range value {
		if part.ProjectFile != "" && s.SourceBlobs[part.ProjectFile] == "" {
			return fmt.Errorf("startup file %q was not cited", part.ProjectFile)
		}
	}
	return nil
}
