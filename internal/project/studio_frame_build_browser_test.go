//go:build browser && (darwin || linux)

// This file holds what the Studio frame's browser test reports and checks
// about agreed changes that nothing builds, or whose build cannot go on by
// itself (studio_build_checks.cjs buildChecks): the bar's single button,
// the notice above the views, and the request each hands the page.
// studio_frame_browser_test.go drives the browser.
package project

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type (
	// studioFrameBuilds reports, for each case of buildChecks, what the bar
	// and the notice said, what the page was handed, and the requests the
	// fixture's change calls for.
	studioFrameBuilds struct {
		// Held is the change agreed and not in the build queue.
		Held struct {
			Bar               studioFrameBar `json:"bar"`
			Notice            string         `json:"notice"`
			BuildNowWhileOpen bool           `json:"build_now_while_open"`
			Handed            []string       `json:"handed"`
			Expected          []string       `json:"expected"`
			BuildNow          bool           `json:"build_now"`
			BuildNowHanded    []string       `json:"build_now_handed"`
			BuildNowExpected  []string       `json:"build_now_expected"`
		} `json:"held"`
		// Paused is the change first in a paused queue.
		Paused studioFrameBuildCase `json:"paused"`
		// Failed is the change first in a queue that could not start it.
		Failed struct {
			Bar               studioFrameBar `json:"bar"`
			Notice            string         `json:"notice"`
			Handed            []string       `json:"handed"`
			ExpectedStart     string         `json:"expected_start"`
			ExpectedAskPrefix string         `json:"expected_ask_prefix"`
			ExpectedAskSuffix string         `json:"expected_ask_suffix"`
			RetryWhileOpen    bool           `json:"retry_while_open"`
		} `json:"failed"`
		// Refresh is a plan drafted before an earlier build was stopped.
		Refresh studioFrameBuildCase `json:"refresh"`
		// Incomplete is a build under way whose setup did not finish;
		// StartWorkers is whether it offered to start the agents too.
		Incomplete struct {
			Notice       string   `json:"notice"`
			StartWorkers bool     `json:"start_workers"`
			Handed       []string `json:"handed"`
			Expected     []string `json:"expected"`
		} `json:"incomplete"`
		// Stopped is a build under way whose Builder ended; Offered is
		// whether it offered to start the agents.
		Stopped struct {
			studioFrameBuildCase
			Offered bool `json:"offered"`
		} `json:"stopped"`
		// Restart is restarting a build under way: what the button said,
		// whether the confirmation showed, and whether it stayed once
		// another build was open; what the page was handed; and what a
		// merged change offers, with and without services.
		Restart struct {
			Offered                 string   `json:"offered"`
			Asked                   bool     `json:"asked"`
			AskedAfterAnotherBuild  bool     `json:"asked_after_another_build"`
			AskedAfterBuildReturned bool     `json:"asked_after_build_returned"`
			Handed                  []string `json:"handed"`
			Expected                []string `json:"expected"`
			MergedOffered           string   `json:"merged_offered"`
			MergedWithoutServices   string   `json:"merged_offered_without_services"`
		} `json:"restart"`
		// Earlier is an open build of an earlier revision of the change: what
		// its notice said and offered, whether building the adopted revision
		// asked first, and what the page was handed.
		Earlier struct {
			Notice   string   `json:"notice"`
			Offered  string   `json:"offered"`
			Asked    bool     `json:"asked"`
			Handed   []string `json:"handed"`
			Expected []string `json:"expected"`
		} `json:"earlier"`
		// Verdict is the first line of the build card once the build
		// passed: approved (by ApprovedBy) and not merged into the branch
		// Into, and not approved yet; Building is that line while the build
		// is under way.
		Verdict struct {
			Approved   string `json:"approved"`
			ApprovedBy string `json:"approved_by"`
			Into       string `json:"into"`
			Verified   string `json:"verified"`
			Evaluator  string `json:"evaluator"`
			Single     string `json:"single"`
			Building   string `json:"building"`
		} `json:"verdict"`
		// Refused is the bar's request refused by the page: aria-busy while
		// it was sent and after, and what the bar said.
		Refused struct {
			BusyWhileSent string `json:"busy_while_sent"`
			Said          string `json:"said"`
			BusyAfter     string `json:"busy_after"`
		} `json:"refused"`
		// Scoped is what one change's bar and notices did, seen from another:
		// whether the other's notice button was disabled, whether a restart
		// question came back, whether the other's bar was busy, and whether a
		// refusal shown on one change came back after a visit to another.
		// With both changes' bar requests under way: whether the first
		// change's bar was still busy on return (BarBusyOnReturn), and the
		// refusal said on it once the other change's refusal arrived later
		// (RefusalKept).
		Scoped struct {
			NoticeHeldOnOther       bool   `json:"notice_held_on_other"`
			RestartAskedAfterReturn bool   `json:"restart_asked_after_return"`
			BarBusyOnOther          string `json:"bar_busy_on_other"`
			RefusedShown            bool   `json:"refused_shown"`
			RefusedAfterReturn      bool   `json:"refused_after_return"`
			BarBusyOnReturn         string `json:"bar_busy_on_return"`
			RefusalKept             string `json:"refusal_kept"`
		} `json:"scoped"`
		// Errors lists what failed on the page meanwhile.
		Errors []string `json:"errors"`
	}

	// studioFrameBuildCase is one case of buildChecks: what the bar and the
	// notice said, what the page was handed, and what the change calls for.
	studioFrameBuildCase struct {
		Bar      studioFrameBar `json:"bar"`
		Notice   string         `json:"notice"`
		Handed   []string       `json:"handed"`
		Expected []string       `json:"expected"`
	}

	// studioFrameBar is the bar's status line and the label of its button.
	studioFrameBar struct {
		Status string `json:"status"`
		Button string `json:"button"`
	}
)

// checkStudioFrameBuilds checks that each state of an agreed change that
// nothing builds offers the action that gets its build going, says why,
// and hands the page the request the change calls for.
func checkStudioFrameBuilds(t *testing.T, b studioFrameBuilds) {
	t.Helper()
	assert.Empty(t, b.Errors, "the page reported errors")

	// Held out of the queue: the bar queues it at the end; Build now only
	// while no other build is open.
	assert.Equal(t, studioFrameBar{Status: "Agreed · not queued", Button: "Queue build"}, b.Held.Bar)
	assert.Contains(t, b.Held.Notice, "not in the build queue")
	assert.NotContains(t, b.Held.Notice, "build it now", "offered while another build is open")
	assert.False(t, b.Held.BuildNowWhileOpen, "Build now while another build is open")
	assert.NotEmpty(t, b.Held.Expected)
	assert.Equal(t, b.Held.Expected, b.Held.Handed, "queue build")
	assert.True(t, b.Held.BuildNow, "Build now with no build open")
	assert.NotEmpty(t, b.Held.BuildNowExpected)
	assert.Equal(t, b.Held.BuildNowExpected, b.Held.BuildNowHanded, "build now")

	// A paused queue: the bar resumes it.
	assert.Equal(t, studioFrameBar{Status: "Builds paused · #1 in queue", Button: "Resume builds"}, b.Paused.Bar)
	assert.Contains(t, b.Paused.Notice, "while builds are paused")
	assert.Equal(t, b.Paused.Expected, b.Paused.Handed, "resume builds")

	// The queue could not start it: the reason, a retry (only while no other
	// build is open) and the Architect. The queue skips the change until it
	// is moved or agreed again, and the bar has no button.
	assert.Equal(t, studioFrameBar{Status: "Build could not start"}, b.Failed.Bar)
	assert.Contains(t, b.Failed.Notice, "the base branch moved")
	assert.False(t, b.Failed.RetryWhileOpen, "Retry build now while another build is open")
	if assert.Len(t, b.Failed.Handed, 2, "retry, then ask the Architect") {
		assert.Equal(t, b.Failed.ExpectedStart, b.Failed.Handed[0])
		assert.True(t, strings.HasPrefix(b.Failed.Handed[1], b.Failed.ExpectedAskPrefix), b.Failed.Handed[1])
		assert.True(t, strings.HasSuffix(b.Failed.Handed[1], b.Failed.ExpectedAskSuffix), b.Failed.Handed[1])
	}

	// A plan drafted before a stopped build: the bar asks for a refresh.
	assert.Equal(t, studioFrameBar{Status: "Plan needs a refresh", Button: "Ask Architect to refresh"}, b.Refresh.Bar)
	assert.Contains(t, b.Refresh.Notice, "refresh the plan")
	assert.Equal(t, b.Refresh.Expected, b.Refresh.Handed, "ask for a refresh")

	// A setup that did not finish is retried, replacing the build on
	// screen; stopped agents are started again.
	assert.Contains(t, b.Incomplete.Notice, "needs a retry")
	assert.False(t, b.Incomplete.StartWorkers, "start agents that are not on the team")
	assert.NotEmpty(t, b.Incomplete.Expected)
	assert.Equal(t, b.Incomplete.Expected, b.Incomplete.Handed, "retry build setup")
	assert.Contains(t, b.Stopped.Notice, "agents are stopped")
	assert.True(t, b.Stopped.Offered, "Start the agents is not offered")
	assert.Equal(t, b.Stopped.Expected, b.Stopped.Handed, "start the agents")

	// Restarting asks first, for that build only.
	assert.Equal(t, "Restart build…", b.Restart.Offered)
	assert.True(t, b.Restart.Asked, "the restart was confirmed first")
	assert.False(t, b.Restart.AskedAfterAnotherBuild, "the question outlived its build")
	assert.False(t, b.Restart.AskedAfterBuildReturned, "the question came back with its build")
	assert.NotEmpty(t, b.Restart.Expected)
	assert.Equal(t, b.Restart.Expected, b.Restart.Handed, "restart build")
	// A system's merged build holds the agreed design on the branch, which
	// the server refuses to build again; a build without services may.
	assert.Empty(t, b.Restart.MergedOffered, "a merged system offers to build the same revision again")
	assert.Equal(t, "Build again…", b.Restart.MergedWithoutServices)

	// An open build of an earlier revision holds the queue; the adopted
	// revision is built in its place after confirming.
	assert.Contains(t, b.Earlier.Notice, "can no longer be approved or merged")
	assert.Equal(t, "Build the adopted revision…", b.Earlier.Offered)
	assert.True(t, b.Earlier.Asked, "building the adopted revision did not ask first")
	assert.NotEmpty(t, b.Earlier.Expected)
	assert.Equal(t, b.Earlier.Expected, b.Earlier.Handed, "build the adopted revision")

	// A passed build says it was verified and, once approved, who approved
	// it and that it is not merged yet.
	require.NotEmpty(t, b.Verdict.Into, "the day-2 fixture has no branch to merge into")
	assert.Equal(t, "Verified and approved by "+b.Verdict.ApprovedBy+" · not merged into "+b.Verdict.Into+" yet",
		b.Verdict.Approved, "an approved build not merged")
	assert.Equal(t, "Verified: the services passed the accepted tests, run together", b.Verdict.Verified,
		"a verified build not approved")
	assert.Equal(t, "Verified: the services passed the project's stored verification tests, run together", b.Verdict.Evaluator,
		"a build verified with the project's stored tests")
	assert.Equal(t, "Verified: the service passed the accepted tests", b.Verdict.Single, "a verified build of one service")
	assert.NotContains(t, b.Verdict.Building, "Verified", "a build under way")

	// What one change's bar and notices do stays with that change.
	assert.False(t, b.Scoped.NoticeHeldOnOther, "another change's notice waits on this change's request")
	assert.False(t, b.Scoped.RestartAskedAfterReturn, "the restart question came back after a visit to another change")
	assert.Equal(t, "false", b.Scoped.BarBusyOnOther, "another change's bar waits on this change's request")
	assert.True(t, b.Scoped.RefusedShown, "the refusal was not said on its own change")
	assert.False(t, b.Scoped.RefusedAfterReturn, "the refusal came back after a visit to another change")
	assert.Equal(t, "true", b.Scoped.BarBusyOnReturn, "the bar forgot its request under way after another change's request")
	assert.Contains(t, b.Scoped.RefusalKept, "the build queue is locked",
		"another change's late refusal replaced the refusal said on this change")

	// A refused request is said under the bar, and the button works again.
	assert.Equal(t, "true", b.Refused.BusyWhileSent)
	assert.Equal(t, "That did not go through: the build queue is locked", b.Refused.Said)
	assert.Equal(t, "false", b.Refused.BusyAfter)
}
