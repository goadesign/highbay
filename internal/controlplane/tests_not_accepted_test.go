// These tests read the tests_not_accepted refusal directly; no run, repository
// or agent is involved.
package controlplane

import (
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"
)

// notAcceptedStates covers each state the test writer's assignment can be in
// while its tests are not accepted.
var notAcceptedStates = []testWriterAssignment{
	{State: testsAssigned},
	{State: testsReported},
	{State: testsNeedChanges, Findings: []string{"refund_over_limit is missing"}},
	{State: testsCouldNotRun, Reason: "git could not write the tests branch", Step: "Free disk space, then report again."},
}

// TestTestsNotAcceptedEndsWithBuilderStep verifies that the refusal names each
// state and who acts on it, and ends, in all four states, with the one step the
// builder can take now: continue its assigned work or wait for Highbay, because
// a live target needs accepted tests and Highbay starts verification
// automatically when the build is ready.
func TestTestsNotAcceptedEndsWithBuilderStep(t *testing.T) {
	t.Parallel()
	step := " The Builder continues its assigned work, or waits for Highbay if none remains. Trying a result live needs accepted tests. Highbay starts verification automatically when the build is ready."
	sentences := map[string]string{
		testsAssigned:    "(assigned). The Tester writes the required tests and reports them finished." + step,
		testsReported:    "(reported). Highbay is checking the Tester's report." + step,
		testsNeedChanges: "(needs changes). The Tester fixes Highbay's findings and reports again." + step,
		testsCouldNotRun: "(could not run). Highbay's check could not run (git could not write the tests branch). Build shows who acts next." + step,
	}
	for _, saved := range notAcceptedStates {
		t.Run(saved.State, func(t *testing.T) {
			var refusal *goa.ServiceError
			require.ErrorAs(t, refuseTestsNotAccepted(saved), &refusal)
			assert.Equal(t, "tests_not_accepted", refusal.Name)
			assert.Equal(t, "The tests of this build are not accepted "+sentences[saved.State], refusal.Message)
		})
	}
}

// TestTestsNotAcceptedNeverSaysTurn keeps the refusal free of any instruction
// about turns: each agent application waits for Chorus in its own way.
func TestTestsNotAcceptedNeverSaysTurn(t *testing.T) {
	t.Parallel()
	turn := regexp.MustCompile(`(?i)\bturns?\b`)
	for _, saved := range notAcceptedStates {
		t.Run(saved.State, func(t *testing.T) {
			message := refuseTestsNotAccepted(saved).Error()
			assert.False(t, turn.MatchString(message), message)
		})
	}
}
