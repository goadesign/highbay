// This file compares the runtime declared by a generated suite with Highbay.
package verify

import (
	"fmt"

	"github.com/goadesign/highbay/internal/buildversion"
	"github.com/goadesign/highbay/verify/suite"
	"golang.org/x/mod/semver"
)

// SuiteRuntimeUpdate identifies a generated suite that must be rebuilt
// against a suitable Highbay runtime before it can start any services.
type SuiteRuntimeUpdate struct {
	// Current is the suite's declared version, if it reported one.
	Current string `json:"current,omitempty"`
	// Required is the version of the Highbay executable accepting the run.
	Required string `json:"required,omitempty"`
}

// Error names the recovery step without quoting child process output.
func (u *SuiteRuntimeUpdate) Error() string {
	if u.Required == "" {
		return "Rebuild eval/ with the Highbay runtime that supports approved service startup."
	}
	if u.Current == "" {
		return fmt.Sprintf("Update eval/ to Highbay %s and report the tests again.", u.Required)
	}
	return fmt.Sprintf("Update eval/ from Highbay %s to %s and report the tests again.", u.Current, u.Required)
}

// checkSuiteRuntime refuses generated programs that cannot run the current
// contract. Operator-configured evaluators define their own startup.
func checkSuiteRuntime(plan Plan, declaration suite.Declaration, required string) error {
	if plan.Tests != TestsWritten || required == "" && plan.Startup == nil {
		return nil
	}
	current := declaration.HighbayVersion
	if current != nil && (required == "" ||
		buildversion.ValidVersion(*current) && semver.Compare(*current, required) >= 0) {
		return nil
	}
	update := &SuiteRuntimeUpdate{Required: required}
	if current != nil && buildversion.ValidVersion(*current) {
		update.Current = *current
	}
	return update
}
