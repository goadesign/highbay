// This file lets the running project server decide whether an interactive
// launcher can stop it and replace its executable build.
package project

import (
	"context"
	"time"

	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/hc"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
)

// blockedWorkPhrases describe each managed agent activity, team operation and
// control plane work that keeps a stop or an update from ending this process.
var blockedWorkPhrases = map[string]string{
	"agent_active":      "a managed agent is active",
	"team_active":       "a team operation is running",
	"check":             "a check or repair is running",
	"build_preparation": "a build is being prepared",
	"story_refresh":     "a Story refresh is running",
	"test_report":       "a test report is being evaluated",
	"initialization":    "the project is being initialized",
	"live_target":       "a live target is running or starting",
	"verification":      "verification is running",
	"project_start":     "another highbay command is opening or stopping this project",
}

// StopForUpgrade accepts a stop for the observed executable only while the
// running server can establish that its work and managed agents are idle.
func (s *Server) StopForUpgrade(ctx context.Context, payload *genproject.StopForUpgradePayload) error {
	if err := managementOnly(ctx, "stop_for_upgrade"); err != nil {
		return err
	}
	if payload.Build != s.build {
		return upgradeStopRefused("build_changed")
	}
	if !s.team.TryLock() {
		return upgradeStopRefused("team_active")
	}
	defer s.team.Unlock()
	if s.shutdownWork == nil {
		return upgradeStopRefused("work_state_unknown")
	}

	ctx, span := otel.Tracer("highbay/project").Start(ctx, "highbay.project.stop_for_upgrade")
	defer span.End()
	var refusal string
	stopped, work, err := s.shutdownWork.StopWhileIdle(ctx, func() bool {
		refusal = s.commitUpgradeStop(ctx)
		return refusal == ""
	})
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "read project work")
		return upgradeStopRefused("work_state_unknown")
	}
	if work != "" {
		return upgradeStopRefused(string(work))
	}
	if !stopped {
		return upgradeStopRefused(refusal)
	}
	span.AddEvent("upgrade_stop")
	return nil
}

// UpgradeAgentBlocker names the reported activity that prevents closing a
// managed terminal. Both the running server and the launcher's fresh terminal
// check use it. The caller has already identified the terminal as managed.
func UpgradeAgentBlocker(terminal hc.Terminal, shell string) string {
	if terminal.Reason == "spawn_pending" {
		return "agent_state_unknown"
	}
	switch terminal.State {
	case hc.StateFinished:
		return ""
	case hc.StateLive:
		if !hc.RoleRunning(terminal, shell) {
			return ""
		}
		if terminal.Foreground != nil && terminal.Reported && terminal.Status != nil {
			switch terminal.Status.State {
			case "idle", "done":
				return ""
			case "working", "blocked", "error":
				return "agent_active"
			}
		}
	}
	return "agent_state_unknown"
}

// SilentAgentTerminal reports whether a live agent has passed its startup
// window without ever reporting status. Both the workspace and the launcher
// use it. A terminal with a missing current report may still be active.
func SilentAgentTerminal(terminal hc.Terminal, shell string, now time.Time) bool {
	if terminal.Reported || terminal.Status != nil || terminal.CreatedMS == 0 ||
		terminal.Reason == "spawn_pending" || terminal.PID == 0 && terminal.Reason != "" ||
		!hc.RoleRunning(terminal, shell) {
		return false
	}
	return now.Sub(time.UnixMilli(int64(terminal.CreatedMS))) >= teamSilentBound
}

// ManagedTerminalRoleTitle displays a managed terminal's registered role.
// Older or changed terminal labels can leave the role unknown.
func ManagedTerminalRoleTitle(terminal hc.Terminal) string {
	role := terminal.Labels[labelRole]
	if validAgentRole(role) {
		return roleTitle(role)
	}
	return "Managed agent"
}

// BlockedWorkPhrase completes a sentence such as "Highbay cannot restart
// while …" for a refusal's cause: an agent activity, a team operation or a
// controlplane.ProjectWork. The launcher's restart and the server's update
// both use it. It returns "" for a cause it does not describe.
func BlockedWorkPhrase(cause string) string {
	return blockedWorkPhrases[cause]
}

// commitUpgradeStop holds terminal observation and request admission steady
// after the work owners agree. The request asking for the stop may finish.
func (s *Server) commitUpgradeStop(ctx context.Context) string {
	o := &s.team.observed
	o.mu.RLock()
	defer o.mu.RUnlock()
	if !o.terminalsKnown {
		return "agent_state_unknown"
	}
	for _, terminal := range o.terminals {
		if terminal.Labels[labelManaged] == "true" {
			if blocker := UpgradeAgentBlocker(terminal.Terminal, s.team.dependencies.Shell); blocker != "" {
				return blocker
			}
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	allowedRequests := 0
	if activity, ok := ctx.Value(requestActivityKey{}).(*requestActivity); ok && activity.admitted {
		allowedRequests = 1
	}
	if s.idle.stopping || s.idle.active > allowedRequests || ctx.Err() != nil {
		return "requests_active"
	}
	s.idle.stopping = true
	s.stop()
	return ""
}

// upgradeStopRefused returns the bounded reason consumed by the launcher.
func upgradeStopRefused(cause string) error {
	return &genproject.UpgradeStopRefusal{Name: "upgrade_blocked", Cause: cause}
}
