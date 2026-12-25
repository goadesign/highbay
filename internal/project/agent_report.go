// Agent reports keep the last accepted checklist with a project registration,
// the program that made it, and whether Highbay has started another since.
package project

import (
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
)

type (
	// savedAgentReport stores the last accepted report of a registration. The
	// browser reads it as the live checklist while Program names the running
	// program and Highbay sees the role working, as the role's dated last
	// report otherwise, and as a stopped role's last report. The project and
	// live observer share this value without modifying it: a change replaces
	// the whole value.
	savedAgentReport struct {
		// ChangeID names the request when the report describes one.
		ChangeID string `json:"change_id,omitempty"`
		// Headline is the agent's description before checklist selection.
		Headline string `json:"headline"`
		// ReportedAt records acceptance by the project server.
		ReportedAt time.Time `json:"reported_at"`
		// Steps records the full checklist in the order the agent reported it.
		Steps []savedAgentStep `json:"steps"`
		// Assignment identifies the work of a Builder or Tester that has one.
		Assignment *savedAgentAssignment `json:"assignment,omitempty"`
		// Stage and NextStep are the work phase and next step the agent
		// reported. Only the live checklist shows them.
		Stage    string  `json:"stage,omitempty"`
		NextStep *string `json:"next_step,omitempty"`
		// Program is the program that made the report, as the terminal
		// observation named it when Highbay accepted the report. Nil when
		// Highbay could not tell, including every report an earlier build
		// saved.
		Program *reportingProgram `json:"program,omitempty"`
		// Retired says Highbay started a new program for the role since the
		// report, so it describes none of the new program's work. It stays a
		// stopped role's last report.
		Retired bool `json:"retired,omitempty"`
	}

	// reportingProgram names the program that made a report by the facts
	// Herdr Core supplies for it.
	reportingProgram struct {
		// Terminal is the program's Herdr terminal; nil for an agent
		// connected without one.
		Terminal *programTerminal `json:"terminal,omitempty"`
	}

	// programTerminal identifies one program run in one Herdr terminal.
	programTerminal struct {
		// Address names the terminal on its core forever.
		Address string `json:"address"`
		// PID is the terminal's program. A restart or resume gives the
		// terminal a new program, with a new PID, at the same address.
		PID uint32 `json:"pid"`
		// Turn is the terminal's turn when Highbay accepted the report. It
		// rises each time a program that reports its status stops working.
		Turn uint64 `json:"turn"`
	}

	// savedAgentStep retains one accepted checklist item in report order.
	savedAgentStep struct {
		// Title is the agent's label for this step.
		Title string `json:"title"`
		// Status is the state the agent reported for the step.
		Status string `json:"status"`
		// Detail adds the agent's optional note about this step.
		Detail string `json:"detail,omitempty"`
	}

	// savedAgentAssignment distinguishes exact build, slice, repair and report
	// generations so stopped work can keep its original subject.
	// reportAssignment records StartedAt in UTC without a monotonic reading.
	// Decoding the saved JSON preserves that form, so value equality compares
	// the start instant along with the other assignment fields.
	savedAgentAssignment struct {
		// ChangeID and StartedAt distinguish numbered builds of the same request.
		ChangeID  string    `json:"change_id"`
		StartedAt time.Time `json:"started_at"`
		// TargetID names the accepted target.
		TargetID string `json:"target_id,omitempty"`
		// ServiceKey identifies the Builder's service within the target.
		ServiceKey string `json:"service_key,omitempty"`
		// BaseGeneration distinguishes revisions of a Builder's service base.
		BaseGeneration int `json:"base_generation,omitempty"`
		// RepairRunID distinguishes repairs of that same service.
		RepairRunID string `json:"repair_run_id,omitempty"`
		// ReportNumber distinguishes assignments to prepare a new test report.
		ReportNumber int `json:"report_number,omitempty"`
	}
)

// newAgentReport captures the checklist, its phase and next step, the
// assignment under which Highbay accepted it, and the program that made it.
func newAgentReport(
	progress *genhighbay.TeamRoleProgress, work *controlplane.BuildWork, now time.Time,
	program *reportingProgram,
) *savedAgentReport {
	report := &savedAgentReport{
		Headline: progress.Headline, ReportedAt: now.UTC().Truncate(time.Second),
		Steps: make([]savedAgentStep, len(progress.Steps)), Stage: progress.Stage, Program: program,
	}
	if progress.ChangeID != nil {
		report.ChangeID = *progress.ChangeID
	}
	if progress.NextStep != nil {
		report.NextStep = new(*progress.NextStep)
	}
	if work != nil {
		report.Assignment = new(reportAssignment(*work))
	}
	for i, step := range progress.Steps {
		item := savedAgentStep{Title: step.Title, Status: step.Status}
		if step.Detail != nil {
			item.Detail = *step.Detail
		}
		report.Steps[i] = item
	}
	return report
}

// reportAssignment copies the identity used to accept and compare reports
// without binding a stored field name to the control plane's Go types.
// Both sides use UTC so the comparison survives a JSON round trip.
func reportAssignment(work controlplane.BuildWork) savedAgentAssignment {
	return savedAgentAssignment{
		ChangeID: work.ChangeID, StartedAt: work.StartedAt.UTC(), TargetID: work.TargetID,
		ServiceKey: work.ServiceKey, BaseGeneration: work.BaseGeneration,
		RepairRunID: work.RepairRunID, ReportNumber: work.ReportNumber,
	}
}

// currentReport returns the live checklist and phase at the team read boundary.
func (r *savedAgentReport) currentReport() *genhighbay.TeamRoleProgress {
	progress := &genhighbay.TeamRoleProgress{
		Stage: r.Stage, Headline: r.Headline, UpdatedAt: r.ReportedAt.Format(time.RFC3339),
	}
	if r.NextStep != nil {
		progress.NextStep = new(*r.NextStep)
	}
	if r.ChangeID != "" {
		progress.ChangeID = new(r.ChangeID)
	} else if r.Assignment != nil {
		progress.ChangeID = new(r.Assignment.ChangeID)
	}
	if len(r.Steps) != 0 {
		progress.Steps = r.checklist()
	}
	return progress
}

// retired returns the report as a record of a replaced program's work: still
// the stopped role's last report, no longer live or history for a running
// role. An absent or already retired report needs no change.
func (r *savedAgentReport) retired() *savedAgentReport {
	if r == nil || r.Retired {
		return r
	}
	ended := *r
	ended.Retired = true
	return &ended
}

// pastReport returns the last accepted checklist with its original subject,
// for a stopped role or as dated history. assignment says how a build
// report's assignment relates to the role's assignment now (see
// assignmentNow), or is "unknown" while Highbay has not read the assignments.
func (r *savedAgentReport) pastReport(assignment string) *genhighbay.AgentReport {
	report := &genhighbay.AgentReport{
		Headline: r.Headline, ReportedAt: r.ReportedAt.Format(time.RFC3339), Steps: r.checklist(),
	}
	if work := r.Assignment; work != nil && work.TargetID != "" {
		subject := &genhighbay.AgentBuildReportSubject{
			TargetID: genhighbay.BuildTargetID(work.TargetID), Assignment: assignment,
		}
		if work.ServiceKey != "" {
			subject.ServiceKey = new(work.ServiceKey)
		}
		report.Subject = genhighbay.NewAgentReportSubjectBuild(subject)
	} else if r.ChangeID != "" {
		report.Subject = genhighbay.NewAgentReportSubjectRequest(genhighbay.AgentReportSubjectBranchRequest(r.ChangeID))
	} else {
		report.Subject = genhighbay.NewAgentReportSubjectProject(&genhighbay.ProjectActivitySubject{})
	}
	return report
}

// assignmentNow says how the report's build assignment relates to current,
// the role's assignment as Highbay has read it: "current" when they are the
// same assignment, and "earlier" when the role has moved on or its build
// paused, merged or was dropped.
func (r *savedAgentReport) assignmentNow(current controlplane.BuildWork) string {
	if r.Assignment != nil && *r.Assignment == reportAssignment(current) {
		return "current"
	}
	return "earlier"
}

// checklist gives each caller its own wire steps in the accepted order.
func (r *savedAgentReport) checklist() []*genhighbay.ProgressStep {
	steps := make([]*genhighbay.ProgressStep, len(r.Steps))
	for i, step := range r.Steps {
		item := &genhighbay.ProgressStep{Title: step.Title, Status: step.Status}
		if step.Detail != "" {
			item.Detail = new(step.Detail)
		}
		steps[i] = item
	}
	return steps
}
