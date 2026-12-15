// Agent reports keep the last accepted checklist with a project registration.
package project

import (
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
)

type (
	// savedAgentReport stores the last accepted report for a stopped role.
	// The project and live observer share this value without modifying it.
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
		// ChangeID and StartedAt distinguish rebuilds of the same request.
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

	// roleProgress adds the current work phase and next step for the agent's
	// live session. These values never enter the saved session record.
	roleProgress struct {
		report   *savedAgentReport
		stage    string
		nextStep *string
		// handle is the registration that reported the checklist. The
		// observation sets it when it accepts the report.
		handle string
	}
)

// newRoleProgress captures the checklist and the assignment under which
// Highbay accepted it, along with the session's current phase and next step.
func newRoleProgress(
	progress *genhighbay.TeamRoleProgress, work *controlplane.BuildWork, now time.Time,
) *roleProgress {
	report := &savedAgentReport{
		Headline: progress.Headline, ReportedAt: now.UTC().Truncate(time.Second),
		Steps: make([]savedAgentStep, len(progress.Steps)),
	}
	if progress.ChangeID != nil {
		report.ChangeID = *progress.ChangeID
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
	live := &roleProgress{report: report, stage: progress.Stage}
	if progress.NextStep != nil {
		live.nextStep = new(*progress.NextStep)
	}
	return live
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
func (p *roleProgress) currentReport() *genhighbay.TeamRoleProgress {
	report := p.report
	progress := &genhighbay.TeamRoleProgress{
		Stage: p.stage, Headline: report.Headline, UpdatedAt: report.ReportedAt.Format(time.RFC3339),
	}
	if p.nextStep != nil {
		progress.NextStep = new(*p.nextStep)
	}
	if report.ChangeID != "" {
		progress.ChangeID = new(report.ChangeID)
	} else if report.Assignment != nil {
		progress.ChangeID = new(report.Assignment.ChangeID)
	}
	if len(report.Steps) != 0 {
		progress.Steps = report.checklist()
	}
	return progress
}

// stoppedReport returns the last accepted checklist with its original subject.
func (r *savedAgentReport) stoppedReport(current controlplane.BuildWork) *genhighbay.AgentReport {
	report := &genhighbay.AgentReport{
		Headline: r.Headline, ReportedAt: r.ReportedAt.Format(time.RFC3339), Steps: r.checklist(),
	}
	if work := r.Assignment; work != nil && work.TargetID != "" {
		subject := &genhighbay.AgentBuildReportSubject{
			TargetID: genhighbay.BuildTargetID(work.TargetID), CurrentAssignment: *work == reportAssignment(current),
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
