// This file owns the operation policy shared by HTTP invocation and MCP discovery.
package controlplane

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genmcp "github.com/goadesign/highbay/gen/mcp_highbay"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	goa "goa.design/goa/v3/pkg"
)

// CallerKind is the trusted purpose of a project credential.
type CallerKind string

// OperationObserver starts accounting for an allowed Highbay operation. It
// always returns a completion callback that the endpoint calls when work returns.
type OperationObserver func(Principal) func()

// mcpToolObserverKey identifies an observer to invoke after a decoded MCP
// tool call passes the ordinary operation policy.
type mcpToolObserverKey struct{}

// mcpToolAdmissionKey carries the observer only while dispatching tools/call.
type mcpToolAdmissionKey struct{}

// BeginOperation implements the observation part of the transport service.
func (observe OperationObserver) BeginOperation(principal Principal) func() {
	return observe(principal)
}

const (
	// CallerUser is a browser session belonging to the project's owner.
	CallerUser CallerKind = "user"
	// CallerGuide interprets requests and creates the project.
	CallerGuide CallerKind = "guide"
	// CallerSkeptic inspects evaluated 4-layer Studio designs read-only and submits structured design reviews.
	CallerSkeptic CallerKind = "skeptic"
	// CallerBuilder edits and verifies the application.
	CallerBuilder CallerKind = "builder"
	// CallerTestRepair can read and check one isolated baseline repair.
	CallerTestRepair CallerKind = "test_repair"
	// CallerLegacyCleanup can read and check one isolated migration cleanup.
	CallerLegacyCleanup CallerKind = "legacy_cleanup"
	// CallerTestWriter writes the tests a build requires: it reads its own test
	// assignments and reports them finished.
	CallerTestWriter CallerKind = "test_writer"
	// CallerManagement manages the server and credentials and hands over the
	// model provider request settings of the shell running highbay, never
	// application decisions.
	CallerManagement CallerKind = "management"
)

// designEvidenceReaders grants the same trust to full HTTP and focused MCP reads.
var designEvidenceReaders = []CallerKind{CallerUser, CallerGuide, CallerSkeptic, CallerBuilder}

// designReadToolNames gives an aliased method's public spelling in a refusal.
var designReadToolNames = map[string]string{
	"get_design_overview":       "get_studio_snapshot",
	"get_architecture_overview": "preview_architecture",
}

// operationRoles is the only role-to-operation table. Missing operations are refused.
var operationRoles = map[string][]CallerKind{
	"ensure_team": {CallerManagement}, "identity": {CallerManagement}, "stop": {CallerManagement}, "browser_link": {CallerManagement},
	"replace_build": {CallerManagement},
	"attach_guide":  {CallerManagement}, "status": {CallerManagement},
	// A browser session asks whether the credential it stored is still its own.
	"get_browser_session": {CallerUser},
	// The page reads whether a newer release exists. The page and the
	// highbay update command may each install one.
	"get_update_status": {CallerUser}, "apply_update": {CallerUser, CallerManagement},
	"open_views": {CallerUser, CallerGuide}, "merge_change": {CallerUser}, "approve_and_merge": {CallerUser},
	"list_team_agent_options": {CallerUser}, "list_team_installed_agents": {CallerUser},
	"dismiss_team_notice":      {CallerUser},
	"report_progress":          {CallerGuide, CallerSkeptic, CallerBuilder, CallerTestWriter, CallerTestRepair, CallerLegacyCleanup},
	"ask_person":               {CallerGuide, CallerSkeptic, CallerBuilder, CallerTestWriter, CallerTestRepair, CallerLegacyCleanup},
	"withdraw_question":        {CallerGuide, CallerSkeptic, CallerBuilder, CallerTestWriter, CallerTestRepair, CallerLegacyCleanup},
	"hand_over_model_settings": {CallerManagement}, "confirm_intent": {CallerUser}, "approve_merge": {CallerUser}, "configure_model": {CallerUser},
	"update_draft": {CallerGuide}, "drop_build": {CallerUser},
	"submit_brief": {CallerUser}, "recover_brief_submission": {CallerUser},
	"read_submitted_brief": {CallerUser}, "send_brief_to_architect": {CallerUser},
	"submit_brief_correction": {CallerUser}, "withdraw_brief_correction": {CallerUser},
	"begin_change": {CallerGuide}, "begin_migration_change": {CallerGuide},
	"get_brief":                 {CallerGuide, CallerSkeptic},
	"record_brief_outcomes":     {CallerGuide},
	"record_brief_source_reads": {CallerGuide},
	"address_brief_correction":  {CallerGuide},
	"propose_change":            {CallerGuide}, "revise_change": {CallerGuide}, "refresh_story": {CallerGuide},
	"refresh_design_update": {CallerGuide}, "refresh_drawing_review": {CallerGuide},
	"get_story_refresh": {CallerUser, CallerGuide, CallerSkeptic, CallerBuilder}, "init_project": {CallerGuide},
	"generate_code": {CallerBuilder}, "check_project": {CallerBuilder}, "update_dependencies": {CallerBuilder},
	"start_live_target": {CallerBuilder}, "stop_live_target": {CallerBuilder}, "draft_override": {CallerBuilder},
	"start_result": {CallerUser}, "stop_result": {CallerUser},
	"get_live_target": {CallerUser, CallerBuilder}, "get_model_connection": {CallerUser},
	"verify_change":                      {CallerBuilder},
	"verify_build_target":                {CallerUser},
	"check_build_working_copy":           {CallerUser},
	"list_build_ignored_collision_paths": {CallerUser},
	"list_build_working_copy_files":      {CallerUser},
	"get_build_working_copy_file":        {CallerUser},
	"list_service_commit_files":          {CallerUser},
	"get_service_commit_file":            {CallerUser},
	"list_target_verifications":          {CallerUser},
	"prepare_merge_review":               {CallerUser}, "list_merge_review_files": {CallerUser}, "get_merge_review_file": {CallerUser},
	"review_verification":            {CallerUser},
	"get_change":                     {CallerUser, CallerGuide, CallerSkeptic, CallerBuilder},
	"preview_architecture":           designEvidenceReaders,
	"get_architecture_overview":      designEvidenceReaders,
	"diff":                           {CallerUser, CallerGuide, CallerSkeptic, CallerBuilder},
	"get_verification":               {CallerUser, CallerGuide, CallerBuilder, CallerTestWriter},
	"list_verifications":             {CallerUser, CallerGuide, CallerBuilder, CallerTestWriter},
	"list_traces":                    {CallerUser, CallerGuide, CallerBuilder},
	"read_check_output":              {CallerUser, CallerGuide, CallerBuilder, CallerTestRepair, CallerLegacyCleanup},
	"golden_path":                    {CallerUser, CallerGuide, CallerSkeptic, CallerBuilder, CallerTestWriter},
	"model_diagram_writing":          {CallerUser, CallerGuide, CallerSkeptic},
	"list_changes":                   {CallerUser, CallerGuide, CallerSkeptic, CallerBuilder},
	"get_workspace":                  {CallerUser},
	"get_working_copy_update":        {CallerUser},
	"get_working_copy_update_file":   {CallerUser},
	"resolve_working_copy_update":    {CallerUser},
	"restore_missing_working_copy":   {CallerUser},
	"wait_for_changes":               {CallerUser},
	"run_baseline_check":             {CallerUser},
	"rerun_baseline_check":           {CallerUser},
	"retry_check_cleanup":            {CallerUser},
	"confirm_check_stopped":          {CallerUser},
	"stop_repository_check":          {CallerUser},
	"retry_repository_check":         {CallerUser},
	"get_baseline_test_failures":     {CallerUser},
	"get_baseline_test_source":       {CallerUser},
	"list_repository_finding_files":  {CallerUser},
	"get_repository_finding_file":    {CallerUser},
	"list_service_import_files":      {CallerUser},
	"get_service_import_file":        {CallerUser},
	"start_repository_brief":         {CallerUser},
	"start_saved_repository_brief":   {CallerUser},
	"continue_repository_design":     {CallerUser},
	"start_repository_migration":     {CallerUser},
	"stop_repository_migration":      {CallerUser},
	"resume_repository_migration":    {CallerUser},
	"skip_legacy_cleanup":            {CallerUser},
	"start_legacy_cleanup":           {CallerUser},
	"approve_legacy_cleanup":         {CallerUser},
	"discard_legacy_cleanup":         {CallerUser},
	"get_legacy_cleanup_diff":        {CallerUser},
	"get_legacy_cleanup_file_source": {CallerUser},
	"get_legacy_cleanup_assignment":  {CallerLegacyCleanup},
	"check_legacy_cleanup":           {CallerLegacyCleanup},
	"start_test_repair":              {CallerUser},
	"approve_test_repair":            {CallerUser},
	"recover_repository_diff":        {CallerUser},
	"discard_test_repair":            {CallerUser},
	"reopen_discarded_repair":        {CallerUser},
	"get_test_repair_diff":           {CallerUser},
	"get_test_repair_file":           {CallerUser},
	"get_test_repair_file_source":    {CallerUser},
	"get_test_repair_assignment":     {CallerTestRepair},
	"check_test_repair":              {CallerTestRepair},
	"get_team":                       {CallerUser}, "start_team_agents": {CallerUser},

	"trash_discarded_repair":            {CallerUser},
	"remove_discarded_repair_from_list": {CallerUser},

	// The conversation and the terminals are the user's alone: an agent reads
	// and posts through Chorus, and never types into another role's terminal.
	"get_team_conversation": {CallerUser}, "send_team_message": {CallerUser}, "dismiss_person_question": {CallerUser},
	"start_team_role":            {CallerUser},
	"set_parallel_builder_limit": {CallerUser},
	"set_team_agent_choice":      {CallerUser},
	"restart_team_role":          {CallerUser},
	"create_terminal_ticket":     {CallerUser}, "attach_role_terminal": {CallerUser},
	"get_build": {CallerUser, CallerGuide, CallerBuilder, CallerTestWriter}, "get_test_findings": {CallerUser},
	"add_to_build": {CallerUser}, "pause_build": {CallerUser}, "resume_build": {CallerUser},
	"defer_proposal":     {CallerUser},
	"finish_build_setup": {CallerUser}, "start_build_workers": {CallerUser}, "set_aside_change": {CallerUser},
	"restore_set_aside_change": {CallerUser}, "run_checks_again": {CallerUser}, "prepare_tests_again": {CallerUser},
	// get_builder_assignment and get_test_writer_assignment are GET routes that
	// record that the assignment was read. The diagnostics history leaves out
	// the user's GET requests that succeed (diagnosticTracer in traces.go), so
	// allowing either to CallerUser requires changing that rule with it;
	// TestUserGETRoutesOnlyRead fails until then.
	"get_builder_assignment":       {CallerBuilder},
	"get_test_writer_assignment":   {CallerTestWriter},
	"report_tests_finished":        {CallerTestWriter},
	"propose_service_startup":      {CallerTestWriter},
	"approve_service_startup":      {CallerUser},
	"decline_revision":             {CallerUser},
	"get_studio_snapshot":          designEvidenceReaders,
	"get_design_overview":          designEvidenceReaders,
	"read_design_detail":           designEvidenceReaders,
	"get_studio_source_index":      {CallerUser},
	"get_repository_document":      {CallerUser},
	"submit_design_update":         {CallerUser},
	"submit_design_change_request": {CallerUser},
	"request_proposal_refresh":     {CallerUser},
	"open_design_document":         {CallerUser},
	"cancel_design_update":         {CallerUser},
	"resolve_design_update":        {CallerUser},
	"undo_design_update":           {CallerUser},
	"restore_design_revision":      {CallerUser},
	"take_design_update":           {CallerGuide}, "report_design_update_attention": {CallerGuide},
	"answer_decisions":          {CallerUser},
	"change_design_answer":      {CallerUser},
	"export_agreed_design_view": {CallerUser},
	"retry_design_review":       {CallerUser},
	"submit_design_review":      {CallerSkeptic},
	"get_skeptic_assignment":    {CallerSkeptic},
	"record_dissent_response":   {CallerGuide},
	"save_diagram_layout":       {CallerUser}, "save_current_design_layout": {CallerUser},

	"get_design_update_conflict_file": {CallerUser},
	"get_design_update_conflict_text": {CallerUser},
	"read_assigned_overlap_input":     {CallerGuide},

	"get_revision_repository_document": {CallerUser},
	"list_proposal_import_files":       {CallerUser},
	"get_proposal_import_file":         {CallerUser},
	"list_proposal_command_files":      {CallerUser},
	"get_proposal_command_file":        {CallerUser},
	"get_proposal_dependency_file":     {CallerUser},

	"start_architecture_repair":          {CallerUser},
	"abandon_architecture_repair":        {CallerUser},
	"continue_after_architecture_repair": {CallerUser},
}

// OperationAllowed reports the same policy used by both transports and tool listing.
func OperationAllowed(kind CallerKind, operation string) bool {
	for _, allowed := range operationRoles[operation] {
		if kind == allowed {
			return true
		}
	}
	return false
}

// WithMCPToolObserver observes admitted tools/call requests on this connection.
// Resource reads and direct HTTP operations use the same policy, but do not
// enter through the MCP tools/call endpoint.
func WithMCPToolObserver(ctx context.Context, observe func(Principal)) context.Context {
	return context.WithValue(ctx, mcpToolObserverKey{}, observe)
}

// authorizeOperation refuses before the operation touches domain state.
func authorizeOperation(
	name string, next goa.Endpoint, recorder trace.Tracer, begin operationActivity,
	observe OperationObserver,
) goa.Endpoint {
	return func(ctx context.Context, req any) (result any, err error) {
		ctx, span := recorder.Start(ctx, "highbay.request."+name)
		defer span.End()
		defer func() {
			// Go commands that may still run outrank whatever else an
			// operation returned without naming it. The caller gets the one
			// operator fault, and the raw cause, which can name a kept folder,
			// stays on this span. A named refusal keeps its own message: its
			// site chose it, as a merge that could not confirm its restoration
			// does. Git commands that may still run keep the answer their
			// callers give today; this check covers Go commands only.
			_, named := err.(*goa.ServiceError)
			if !named && !errors.Is(err, errMergeGitProcessActive) {
				if fault, stuck := unconfirmedStopFault(span, err, "request"); stuck {
					result, err = nil, fault
					return
				}
			}
			if err != nil && !expectedRequestRefusal(err) {
				span.RecordError(err)
				span.SetStatus(codes.Error, "operation failed")
			}
		}()

		principal, ok := PrincipalFromContext(ctx)
		if !ok || !OperationAllowed(principal.Kind, name) {
			return nil, genhighbay.MakeForbidden(fmt.Errorf("caller may not call %s", cmp.Or(designReadToolNames[name], name)))
		}
		if admitted, ok := ctx.Value(mcpToolAdmissionKey{}).(func(Principal)); ok {
			admitted(principal)
		}
		defer observe(principal)()
		var accepted bool
		if begin != nil {
			if finish := begin(ctx, principal, name, req); finish != nil {
				defer func() { finish(result, accepted) }()
			}
		}
		result, err = next(ctx, req)
		accepted = err == nil
		return result, err
	}
}

// applyOperationPolicy wraps the one endpoint set supplied to both generated transports.
func applyOperationPolicy(
	e *genhighbay.Endpoints, recorder trace.Tracer, begin operationActivity, observe OperationObserver,
) {
	wrap := func(name string, next goa.Endpoint) goa.Endpoint {
		return authorizeOperation(name, next, recorder, begin, observe)
	}
	e.GoldenPath = wrap("golden_path", e.GoldenPath)
	e.ModelDiagramWriting = wrap("model_diagram_writing", e.ModelDiagramWriting)
	e.SubmitBrief = wrap("submit_brief", e.SubmitBrief)
	e.RecoverBriefSubmission = wrap("recover_brief_submission", e.RecoverBriefSubmission)
	e.ReadSubmittedBrief = wrap("read_submitted_brief", e.ReadSubmittedBrief)
	e.SubmitBriefCorrection = wrap("submit_brief_correction", e.SubmitBriefCorrection)
	e.WithdrawBriefCorrection = wrap("withdraw_brief_correction", e.WithdrawBriefCorrection)
	e.SendBriefToArchitect = wrap("send_brief_to_architect", e.SendBriefToArchitect)
	e.BeginChange = wrap("begin_change", e.BeginChange)
	e.BeginMigrationChange = wrap("begin_migration_change", e.BeginMigrationChange)
	e.GetBrief = wrap("get_brief", e.GetBrief)
	e.RecordBriefOutcomes = wrap("record_brief_outcomes", e.RecordBriefOutcomes)
	e.RecordBriefSourceReads = wrap("record_brief_source_reads", e.RecordBriefSourceReads)
	e.AddressBriefCorrection = wrap("address_brief_correction", e.AddressBriefCorrection)
	e.ProposeChange = wrap("propose_change", e.ProposeChange)
	e.ReviseChange = wrap("revise_change", e.ReviseChange)
	e.ConfirmIntent = wrap("confirm_intent", e.ConfirmIntent)
	e.GetChange = wrap("get_change", e.GetChange)
	e.PreviewArchitecture = wrap("preview_architecture", e.PreviewArchitecture)
	e.GetArchitectureOverview = wrap("get_architecture_overview", e.GetArchitectureOverview)
	e.DraftOverride = wrap("draft_override", e.DraftOverride)
	e.StartLiveTarget = wrap("start_live_target", e.StartLiveTarget)
	e.StopLiveTarget = wrap("stop_live_target", e.StopLiveTarget)
	e.StartResult = wrap("start_result", e.StartResult)
	e.StopResult = wrap("stop_result", e.StopResult)
	e.GetLiveTarget = wrap("get_live_target", e.GetLiveTarget)
	e.VerifyChange = wrap("verify_change", e.VerifyChange)
	e.VerifyBuildTarget = wrap("verify_build_target", e.VerifyBuildTarget)
	e.ListTargetVerifications = wrap("list_target_verifications", e.ListTargetVerifications)
	e.GetVerification = wrap("get_verification", e.GetVerification)
	e.ReviewVerification = wrap("review_verification", e.ReviewVerification)
	e.ListVerifications = wrap("list_verifications", e.ListVerifications)
	e.ApproveMerge = wrap("approve_merge", e.ApproveMerge)
	e.Diff = wrap("diff", e.Diff)
	e.ConfigureModel = wrap("configure_model", e.ConfigureModel)
	e.GetModelConnection = wrap("get_model_connection", e.GetModelConnection)
	e.HandOverModelSettings = wrap("hand_over_model_settings", e.HandOverModelSettings)
	e.InitProject = wrap("init_project", e.InitProject)
	e.GenerateCode = wrap("generate_code", e.GenerateCode)
	e.CheckProject = wrap("check_project", e.CheckProject)
	e.UpdateDependencies = wrap("update_dependencies", e.UpdateDependencies)
	e.ReadCheckOutput = wrap("read_check_output", e.ReadCheckOutput)
	e.ListTraces = wrap("list_traces", e.ListTraces)
	e.RefreshStory = wrap("refresh_story", e.RefreshStory)
	e.RefreshDesignUpdate = wrap("refresh_design_update", e.RefreshDesignUpdate)
	e.RefreshDrawingReview = wrap("refresh_drawing_review", e.RefreshDrawingReview)
	e.GetStoryRefresh = wrap("get_story_refresh", e.GetStoryRefresh)
	e.ListChanges = wrap("list_changes", e.ListChanges)
	e.GetWorkspace = wrap("get_workspace", e.GetWorkspace)
	e.GetWorkingCopyUpdate = wrap("get_working_copy_update", e.GetWorkingCopyUpdate)
	e.GetWorkingCopyUpdateFile = wrap("get_working_copy_update_file", e.GetWorkingCopyUpdateFile)
	e.ResolveWorkingCopyUpdate = wrap("resolve_working_copy_update", e.ResolveWorkingCopyUpdate)
	e.RestoreMissingWorkingCopy = wrap("restore_missing_working_copy", e.RestoreMissingWorkingCopy)
	e.WaitForChanges = wrap("wait_for_changes", e.WaitForChanges)
	e.RunBaselineCheck = wrap("run_baseline_check", e.RunBaselineCheck)
	e.RerunBaselineCheck = wrap("rerun_baseline_check", e.RerunBaselineCheck)
	e.RetryCheckCleanup = wrap("retry_check_cleanup", e.RetryCheckCleanup)
	e.ConfirmCheckStopped = wrap("confirm_check_stopped", e.ConfirmCheckStopped)
	e.StopRepositoryCheck = wrap("stop_repository_check", e.StopRepositoryCheck)
	e.RetryRepositoryCheck = wrap("retry_repository_check", e.RetryRepositoryCheck)
	e.GetBaselineTestFailures = wrap("get_baseline_test_failures", e.GetBaselineTestFailures)
	e.GetBaselineTestSource = wrap("get_baseline_test_source", e.GetBaselineTestSource)
	e.ListRepositoryFindingFiles = wrap("list_repository_finding_files", e.ListRepositoryFindingFiles)
	e.GetRepositoryFindingFile = wrap("get_repository_finding_file", e.GetRepositoryFindingFile)
	e.ListServiceImportFiles = wrap("list_service_import_files", e.ListServiceImportFiles)
	e.GetServiceImportFile = wrap("get_service_import_file", e.GetServiceImportFile)
	e.StartRepositoryBrief = wrap("start_repository_brief", e.StartRepositoryBrief)
	e.StartSavedRepositoryBrief = wrap("start_saved_repository_brief", e.StartSavedRepositoryBrief)
	e.ContinueRepositoryDesign = wrap("continue_repository_design", e.ContinueRepositoryDesign)
	e.StartRepositoryMigration = wrap("start_repository_migration", e.StartRepositoryMigration)
	e.StartArchitectureRepair = wrap("start_architecture_repair", e.StartArchitectureRepair)
	e.AbandonArchitectureRepair = wrap("abandon_architecture_repair", e.AbandonArchitectureRepair)
	e.ContinueAfterArchitectureRepair = wrap("continue_after_architecture_repair", e.ContinueAfterArchitectureRepair)
	e.StopRepositoryMigration = wrap("stop_repository_migration", e.StopRepositoryMigration)
	e.ResumeRepositoryMigration = wrap("resume_repository_migration", e.ResumeRepositoryMigration)
	e.SkipLegacyCleanup = wrap("skip_legacy_cleanup", e.SkipLegacyCleanup)
	e.StartLegacyCleanup = wrap("start_legacy_cleanup", e.StartLegacyCleanup)
	e.ApproveLegacyCleanup = wrap("approve_legacy_cleanup", e.ApproveLegacyCleanup)
	e.DiscardLegacyCleanup = wrap("discard_legacy_cleanup", e.DiscardLegacyCleanup)
	e.GetLegacyCleanupDiff = wrap("get_legacy_cleanup_diff", e.GetLegacyCleanupDiff)
	e.GetLegacyCleanupFileSource = wrap("get_legacy_cleanup_file_source", e.GetLegacyCleanupFileSource)
	e.GetLegacyCleanupAssignment = wrap("get_legacy_cleanup_assignment", e.GetLegacyCleanupAssignment)
	e.CheckLegacyCleanup = wrap("check_legacy_cleanup", e.CheckLegacyCleanup)
	e.StartTestRepair = wrap("start_test_repair", e.StartTestRepair)
	e.ApproveTestRepair = wrap("approve_test_repair", e.ApproveTestRepair)
	e.RecoverRepositoryDiff = wrap("recover_repository_diff", e.RecoverRepositoryDiff)
	e.DiscardTestRepair = wrap("discard_test_repair", e.DiscardTestRepair)
	e.ReopenDiscardedRepair = wrap("reopen_discarded_repair", e.ReopenDiscardedRepair)
	e.TrashDiscardedRepair = wrap("trash_discarded_repair", e.TrashDiscardedRepair)
	e.RemoveDiscardedRepairFromList = wrap("remove_discarded_repair_from_list", e.RemoveDiscardedRepairFromList)
	e.GetTestRepairDiff = wrap("get_test_repair_diff", e.GetTestRepairDiff)
	e.GetTestRepairFile = wrap("get_test_repair_file", e.GetTestRepairFile)
	e.GetTestRepairFileSource = wrap("get_test_repair_file_source", e.GetTestRepairFileSource)
	e.GetTestRepairAssignment = wrap("get_test_repair_assignment", e.GetTestRepairAssignment)
	e.CheckTestRepair = wrap("check_test_repair", e.CheckTestRepair)
	e.GetTeam = wrap("get_team", e.GetTeam)
	e.GetTeamConversation = wrap("get_team_conversation", e.GetTeamConversation)
	e.SendTeamMessage = wrap("send_team_message", e.SendTeamMessage)
	e.DismissPersonQuestion = wrap("dismiss_person_question", e.DismissPersonQuestion)
	e.AskPerson = wrap("ask_person", e.AskPerson)
	e.WithdrawQuestion = wrap("withdraw_question", e.WithdrawQuestion)
	e.RestartTeamRole = wrap("restart_team_role", e.RestartTeamRole)
	e.StartTeamRole = wrap("start_team_role", e.StartTeamRole)
	e.SetParallelBuilderLimit = wrap("set_parallel_builder_limit", e.SetParallelBuilderLimit)
	e.SetTeamAgentChoice = wrap("set_team_agent_choice", e.SetTeamAgentChoice)
	e.CreateTerminalTicket = wrap("create_terminal_ticket", e.CreateTerminalTicket)
	e.AttachRoleTerminal = wrap("attach_role_terminal", e.AttachRoleTerminal)
	e.StartTeamAgents = wrap("start_team_agents", e.StartTeamAgents)
	e.OpenViews = wrap("open_views", e.OpenViews)
	e.PrepareMergeReview = wrap("prepare_merge_review", e.PrepareMergeReview)
	e.ListMergeReviewFiles = wrap("list_merge_review_files", e.ListMergeReviewFiles)
	e.GetMergeReviewFile = wrap("get_merge_review_file", e.GetMergeReviewFile)
	e.MergeChange = wrap("merge_change", e.MergeChange)
	e.ApproveAndMerge = wrap("approve_and_merge", e.ApproveAndMerge)
	e.ListTeamAgentOptions = wrap("list_team_agent_options", e.ListTeamAgentOptions)
	e.ListTeamInstalledAgents = wrap("list_team_installed_agents", e.ListTeamInstalledAgents)
	e.DismissTeamNotice = wrap("dismiss_team_notice", e.DismissTeamNotice)
	e.ReportProgress = wrap("report_progress", e.ReportProgress)
	e.DropBuild = wrap("drop_build", e.DropBuild)
	e.UpdateDraft = wrap("update_draft", e.UpdateDraft)
	e.AddToBuild = wrap("add_to_build", e.AddToBuild)
	e.DeferProposal = wrap("defer_proposal", e.DeferProposal)
	e.PauseBuild = wrap("pause_build", e.PauseBuild)
	e.ResumeBuild = wrap("resume_build", e.ResumeBuild)
	e.FinishBuildSetup = wrap("finish_build_setup", e.FinishBuildSetup)
	e.StartBuildWorkers = wrap("start_build_workers", e.StartBuildWorkers)
	e.CheckBuildWorkingCopy = wrap("check_build_working_copy", e.CheckBuildWorkingCopy)
	e.ListBuildIgnoredCollisionPaths = wrap("list_build_ignored_collision_paths", e.ListBuildIgnoredCollisionPaths)
	e.ListBuildWorkingCopyFiles = wrap("list_build_working_copy_files", e.ListBuildWorkingCopyFiles)
	e.GetBuildWorkingCopyFile = wrap("get_build_working_copy_file", e.GetBuildWorkingCopyFile)
	e.ListServiceCommitFiles = wrap("list_service_commit_files", e.ListServiceCommitFiles)
	e.GetServiceCommitFile = wrap("get_service_commit_file", e.GetServiceCommitFile)
	e.SetAsideChange = wrap("set_aside_change", e.SetAsideChange)
	e.RestoreSetAsideChange = wrap("restore_set_aside_change", e.RestoreSetAsideChange)
	e.RunChecksAgain = wrap("run_checks_again", e.RunChecksAgain)
	e.PrepareTestsAgain = wrap("prepare_tests_again", e.PrepareTestsAgain)
	e.GetBuild = wrap("get_build", e.GetBuild)
	e.GetTestFindings = wrap("get_test_findings", e.GetTestFindings)
	e.GetBuilderAssignment = wrap("get_builder_assignment", e.GetBuilderAssignment)
	e.GetTestWriterAssignment = wrap("get_test_writer_assignment", e.GetTestWriterAssignment)
	e.ReportTestsFinished = wrap("report_tests_finished", e.ReportTestsFinished)
	e.ProposeServiceStartup = wrap("propose_service_startup", e.ProposeServiceStartup)
	e.ApproveServiceStartup = wrap("approve_service_startup", e.ApproveServiceStartup)
	e.DeclineRevision = wrap("decline_revision", e.DeclineRevision)
	e.GetStudioSnapshot = wrap("get_studio_snapshot", e.GetStudioSnapshot)
	e.GetDesignOverview = wrap("get_design_overview", e.GetDesignOverview)
	e.ReadDesignDetail = wrap("read_design_detail", e.ReadDesignDetail)
	e.GetStudioSourceIndex = wrap("get_studio_source_index", e.GetStudioSourceIndex)
	e.GetRepositoryDocument = wrap("get_repository_document", e.GetRepositoryDocument)
	e.GetRevisionRepositoryDocument = wrap("get_revision_repository_document", e.GetRevisionRepositoryDocument)
	e.ListProposalImportFiles = wrap("list_proposal_import_files", e.ListProposalImportFiles)
	e.GetProposalImportFile = wrap("get_proposal_import_file", e.GetProposalImportFile)
	e.ListProposalCommandFiles = wrap("list_proposal_command_files", e.ListProposalCommandFiles)
	e.GetProposalCommandFile = wrap("get_proposal_command_file", e.GetProposalCommandFile)
	e.GetProposalDependencyFile = wrap("get_proposal_dependency_file", e.GetProposalDependencyFile)
	e.SubmitDesignUpdate = wrap("submit_design_update", e.SubmitDesignUpdate)
	e.SubmitDesignChangeRequest = wrap("submit_design_change_request", e.SubmitDesignChangeRequest)
	e.RequestProposalRefresh = wrap("request_proposal_refresh", e.RequestProposalRefresh)
	e.OpenDesignDocument = wrap("open_design_document", e.OpenDesignDocument)
	e.CancelDesignUpdate = wrap("cancel_design_update", e.CancelDesignUpdate)
	e.ResolveDesignUpdate = wrap("resolve_design_update", e.ResolveDesignUpdate)
	e.GetDesignUpdateConflictFile = wrap("get_design_update_conflict_file", e.GetDesignUpdateConflictFile)
	e.GetDesignUpdateConflictText = wrap("get_design_update_conflict_text", e.GetDesignUpdateConflictText)
	e.ReadAssignedOverlapInput = wrap("read_assigned_overlap_input", e.ReadAssignedOverlapInput)
	e.UndoDesignUpdate = wrap("undo_design_update", e.UndoDesignUpdate)
	e.RestoreDesignRevision = wrap("restore_design_revision", e.RestoreDesignRevision)
	e.TakeDesignUpdate = wrap("take_design_update", e.TakeDesignUpdate)
	e.ReportDesignUpdateAttention = wrap("report_design_update_attention", e.ReportDesignUpdateAttention)
	e.AnswerDecisions = wrap("answer_decisions", e.AnswerDecisions)
	e.ChangeDesignAnswer = wrap("change_design_answer", e.ChangeDesignAnswer)
	e.ExportAgreedDesignView = wrap("export_agreed_design_view", e.ExportAgreedDesignView)
	e.RetryDesignReview = wrap("retry_design_review", e.RetryDesignReview)
	e.SubmitDesignReview = wrap("submit_design_review", e.SubmitDesignReview)
	e.GetSkepticAssignment = wrap("get_skeptic_assignment", e.GetSkepticAssignment)
	e.RecordDissentResponse = wrap("record_dissent_response", e.RecordDissentResponse)
	e.SaveDiagramLayout = wrap("save_diagram_layout", e.SaveDiagramLayout)
	e.SaveCurrentDesignLayout = wrap("save_current_design_layout", e.SaveCurrentDesignLayout)
}

// filterMCPDiscovery derives each caller's catalog from the invocation policy.
func filterMCPDiscovery(e *genmcp.Endpoints) {
	resourceList := e.ResourcesList
	e.ResourcesList = func(ctx context.Context, req any) (any, error) {
		result, err := resourceList(ctx, req)
		if err != nil {
			return nil, err
		}
		catalog := result.(*genmcp.ResourcesListResult)
		principal, _ := PrincipalFromContext(ctx)
		resources := make([]*genmcp.ResourceInfo, 0, len(catalog.Resources))
		for _, resource := range catalog.Resources {
			if OperationAllowed(principal.Kind, resource.Name) {
				resources = append(resources, resource)
			}
		}
		catalog.Resources = resources
		return catalog, nil
	}

	next := e.ToolsList
	e.ToolsList = func(ctx context.Context, req any) (any, error) {
		result, err := next(ctx, req)
		if err != nil {
			return nil, err
		}
		catalog := result.(*genmcp.ToolsListResult)
		principal, _ := PrincipalFromContext(ctx)
		tools := make([]*genmcp.ToolInfo, 0, len(catalog.Tools))
		for _, tool := range catalog.Tools {
			if OperationAllowed(principal.Kind, tool.Name) {
				tools = append(tools, tool)
			}
		}
		catalog.Tools = tools
		return catalog, nil
	}
}

// expectedRequestRefusal classifies the owning named error of a single
// wrapped failure. Independent joined failures keep their own meaning rather
// than borrowing one child's refusal type and hiding another child's fault.
func expectedRequestRefusal(err error) bool {
	switch failure := requestErrorOwner(err).(type) {
	case *goa.ServiceError:
		return !failure.Fault
	case *genhighbay.CopyOffBranch, *genhighbay.OpenBuildRefusal, *genhighbay.BuildTargetChanged,
		*genhighbay.AnswerChangeConflict:
		return true
	default:
		return false
	}
}

// requestErrorOwner follows only a single wrapping chain to its named owner.
// A join of independent failures owns its meaning; choosing one child would
// turn an unrelated storage failure into that child's ordinary refusal.
func requestErrorOwner(err error) error {
	for err != nil {
		if _, named := err.(goa.GoaErrorNamer); named {
			return err
		}
		if joined, ok := err.(interface{ Unwrap() []error }); ok {
			causes := joined.Unwrap()
			if len(causes) != 1 {
				return err
			}
			err = causes[0]
		} else {
			cause := errors.Unwrap(err)
			if cause == nil {
				return err
			}
			err = cause
		}
	}
	return nil
}
