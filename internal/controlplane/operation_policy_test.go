package controlplane

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOperationActivity checks work as it starts and after a refused step.
func TestOperationActivity(t *testing.T) {
	t.Parallel()
	const owner = "owner"
	guide := &genhighbay.TeamRoleState{Role: "guide"}
	f := &teamServiceFixture{snapshot: genhighbay.TeamSnapshot{Roles: []*genhighbay.TeamRoleState{guide}}}
	cp := &ControlPlane{team: TeamBinding{Owner: owner, Service: f}}
	recorder := sdktrace.NewTracerProvider().Tracer("test")
	accepted := func(context.Context, any) (any, error) { return nil, nil }
	propose := authorizeOperation("propose_change", func(ctx context.Context, req any) (any, error) {
		snapshot, err := f.ReadTeam(ctx)
		require.NoError(t, err)
		assert.Equal(t, new("Preparing the proposal"), snapshot.Roles[0].Activity)
		assert.Nil(t, snapshot.Roles[0].ActiveChangeID, "the proposal has not saved yet")
		return &genhighbay.ChangeCard{ChangeID: req.(*genhighbay.ProposeChangePayload).ChangeID}, nil
	}, recorder, cp.beginOperationActivity, ignoreOperation)
	p := &genhighbay.ProposeChangePayload{ChangeID: "proposal-1"}
	_, err := propose(asCaller(owner, CallerUser), p)
	assert.Error(t, err)
	assert.Nil(t, guide.Activity)

	refused := authorizeOperation("init_project", func(context.Context, any) (any, error) {
		return nil, genhighbay.MakeConflict(errors.New("project already exists"))
	}, recorder, cp.beginOperationActivity, ignoreOperation)
	refusedProposal := authorizeOperation("propose_change", func(ctx context.Context, _ any) (any, error) {
		snapshot, err := f.ReadTeam(ctx)
		require.NoError(t, err)
		assert.Nil(t, snapshot.Roles[0].ActiveChangeID)
		return nil, genhighbay.MakeUnprocessable(errors.New("invalid proposal"))
	}, recorder, cp.beginOperationActivity, ignoreOperation)
	_, err = refusedProposal(asCaller(owner, CallerGuide), &genhighbay.ProposeChangePayload{ChangeID: "refused"})
	assert.Error(t, err)
	team, err := f.ReadTeam(t.Context())
	require.NoError(t, err)
	assert.Nil(t, team.Roles[0].Activity, "a refusal without prior work clears the step")

	_, err = propose(asCaller(owner, CallerGuide), p)
	assert.NoError(t, err)
	team, err = f.ReadTeam(t.Context())
	assert.NoError(t, err)
	assert.Equal(t, new("proposal-1"), team.Roles[0].ActiveChangeID)
	assert.Equal(t, new("Preparing the proposal"), team.Roles[0].Activity)
	assert.Nil(t, guide.Activity, "published snapshots stay immutable")

	poll := authorizeOperation("get_story_refresh", accepted, recorder, cp.beginOperationActivity, ignoreOperation)
	_, err = poll(asCaller(owner, CallerGuide), nil)
	assert.NoError(t, err)
	team, err = f.ReadTeam(t.Context())
	assert.NoError(t, err)
	assert.Equal(t, new("Preparing the proposal"), team.Roles[0].Activity)

	_, err = refused(asCaller(owner, CallerGuide), &genhighbay.InitProjectPayload{})
	assert.Error(t, err)
	team, err = f.ReadTeam(t.Context())
	require.NoError(t, err)
	assert.Equal(t, new("proposal-1"), team.Roles[0].ActiveChangeID)
	assert.Equal(t, new("Preparing the proposal"), team.Roles[0].Activity)

	// A session that no longer runs the Architect shows no step: the owner
	// publishes none for the program the session attached with.
	f.replacedProgram = strings.Repeat("a", 32)
	stale := WithPrincipal(t.Context(), Principal{ID: owner, Kind: CallerGuide, Program: f.replacedProgram})
	staleProposal := authorizeOperation("propose_change", func(_ context.Context, req any) (any, error) {
		return &genhighbay.ChangeCard{ChangeID: req.(*genhighbay.ProposeChangePayload).ChangeID}, nil
	}, recorder, cp.beginOperationActivity, ignoreOperation)
	_, err = staleProposal(stale, &genhighbay.ProposeChangePayload{ChangeID: "proposal-2"})
	assert.NoError(t, err)
	team, err = f.ReadTeam(t.Context())
	require.NoError(t, err)
	assert.Equal(t, new("proposal-1"), team.Roles[0].ActiveChangeID, "the replaced session's call is not the Architect's work")
}

// TestRecordBriefOutcomesMovesArchitectActivityToDrafting checks which
// activity the user sees during the save, after it and on the next tool call.
func TestRecordBriefOutcomesMovesArchitectActivityToDrafting(t *testing.T) {
	t.Parallel()
	const owner, id = "owner", "refund-outcomes"
	team := &teamServiceFixture{snapshot: genhighbay.TeamSnapshot{Roles: []*genhighbay.TeamRoleState{{Role: "guide"}}}}
	cp := newControlPlane(t, Options{
		CardsDir: t.TempDir(), WorkspaceDir: realTempDir(t),
		Team: &TeamBinding{Owner: owner, Service: team},
	})
	saveBriefFixture(t, cp, owner, id, "Track refund requests.")
	recorder := sdktrace.NewTracerProvider().Tracer("test")
	readActivity := func(ctx context.Context, want string) {
		t.Helper()
		snapshot, err := team.ReadTeam(ctx)
		require.NoError(t, err)
		assert.Equal(t, new(want), snapshot.Roles[0].Activity)
	}
	record := authorizeOperation("record_brief_outcomes", func(ctx context.Context, req any) (any, error) {
		readActivity(ctx, "Defining outcomes")
		return cp.RecordBriefOutcomes(ctx, req.(*genhighbay.RecordBriefOutcomesPayload))
	}, recorder, cp.beginOperationActivity, ignoreOperation)
	guide := asCaller(owner, CallerGuide)
	_, err := record(guide, &genhighbay.RecordBriefOutcomesPayload{
		ChangeID: id, Direction: &genhighbay.BriefDesignDirection{
			SystemScope: "Track refund requests.",
			Outcomes:    []string{"See the status of a refund request."},
		},
	})
	require.NoError(t, err)
	readActivity(guide, "Drafting the proposal")

	update := authorizeOperation("update_draft", func(ctx context.Context, _ any) (any, error) {
		readActivity(ctx, "Updating the design draft")
		return nil, nil
	}, recorder, cp.beginOperationActivity, ignoreOperation)
	_, err = update(guide, nil)
	require.NoError(t, err)
	readActivity(guide, "Updating the design draft")
}

// TestWorkerActivityUsesCurrentBuild starts work before the assignment
// observer has seen a build and recognizes each agreement in its target.
func TestWorkerActivityUsesCurrentBuild(t *testing.T) {
	t.Parallel()
	const owner = "owner"
	cards, err := openCardStore(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, cards.close()) })
	f := &teamServiceFixture{snapshot: genhighbay.TeamSnapshot{Roles: []*genhighbay.TeamRoleState{{Role: "builder"}}}}
	cp := &ControlPlane{cards: cards, team: TeamBinding{Owner: owner, Service: f}}
	targetID, err := newStudioAttemptID()
	require.NoError(t, err)
	const followup = "chg-followup"
	build := codecOpenBuild()
	build.ChangeID, build.RequestRevision = "chg-new", strings.Repeat("a", 64)
	build.TargetSetup = buildTargetSetup{State: "ready"}
	build.Targets = []publishedBuildTarget{{
		buildTarget: buildTarget{
			ID: targetID, ProjectCommit: build.Base, DesignCommit: build.DesignCommit,
			Cause: buildTargetAgreement,
			Agreements: []buildAgreement{
				{ChangeID: "chg-new", RequestRevision: strings.Repeat("a", 64)},
				{ChangeID: followup, RequestRevision: strings.Repeat("b", 64)},
			},
		},
		BaseCommit: build.Base,
	}}
	require.NoError(t, cards.saveOpenBuild(build))
	recorder := sdktrace.NewTracerProvider().Tracer("test")
	check := authorizeOperation("check_project", func(ctx context.Context, _ any) (any, error) {
		state, err := f.ReadTeam(ctx)
		require.NoError(t, err)
		assert.Equal(t, new(build.ChangeID), state.Roles[0].ActiveChangeID)
		assert.Equal(t, new("Checking the code"), state.Roles[0].Activity)
		return nil, nil
	}, recorder, cp.beginOperationActivity, ignoreOperation)
	_, err = check(asCaller(owner, CallerBuilder), nil)
	assert.NoError(t, err)
	caller := Principal{ID: owner, Kind: CallerBuilder}
	begin := cp.beginOperationActivity(t.Context(), caller, "start_live_target",
		&genhighbay.StartLiveTargetPayload{ChangeID: followup})
	require.NotNil(t, begin, "an accepted agreement can publish its worker's activity")
	begin(nil, true)
	state, err := f.ReadTeam(t.Context())
	require.NoError(t, err)
	assert.Equal(t, new(followup), state.Roles[0].ActiveChangeID)
	assert.Nil(t, cp.beginOperationActivity(t.Context(), caller, "start_live_target",
		&genhighbay.StartLiveTargetPayload{ChangeID: "chg-other"}))

	begin = cp.beginOperationActivity(t.Context(), caller, "get_builder_assignment", nil)
	require.NotNil(t, begin)
	begin(builderOutcome(builderWorkSnapshot{kind: genhighbay.BuilderWorkKindAssigned},
		&genhighbay.BuilderAssignment{ChangeID: build.ChangeID}), true)
	state, err = f.ReadTeam(t.Context())
	require.NoError(t, err)
	assert.Equal(t, new(build.ChangeID), state.Roles[0].ActiveChangeID)
	assert.Equal(t, new("Implementing the change"), state.Roles[0].Activity)
}

// TestOperationPolicyCoversEveryTool proves every invocation permission, including denial before mutation.
func TestOperationPolicyCoversEveryTool(t *testing.T) {
	t.Parallel()
	published := append(slices.Clone(genhighbay.MethodNames[:]), genproject.MethodNames[:]...)
	// The browser exchange authenticates its one-use token at its own public
	// boundary; it has no credential purpose and never enters this role policy.
	published = slices.DeleteFunc(published, func(name string) bool { return name == "exchange_browser_link" })
	assert.ElementsMatch(t, published, slices.Collect(maps.Keys(operationRoles)), "only published operations have a policy")
	roles := []CallerKind{CallerUser, CallerGuide, CallerSkeptic, CallerBuilder, CallerTestRepair,
		CallerLegacyCleanup, CallerTestWriter, CallerManagement, ""}
	common := []CallerKind{CallerUser, CallerGuide, CallerBuilder}
	designReads := []CallerKind{CallerUser, CallerGuide, CallerSkeptic, CallerBuilder}
	runReads := []CallerKind{CallerUser, CallerGuide, CallerBuilder, CallerTestWriter}
	expected := map[string][]CallerKind{
		"golden_path":           {CallerUser, CallerGuide, CallerSkeptic, CallerBuilder, CallerTestWriter},
		"model_diagram_writing": {CallerUser, CallerGuide, CallerSkeptic},
		"confirm_intent":        {CallerUser}, "approve_merge": {CallerUser}, "configure_model": {CallerUser}, "hand_over_model_settings": {CallerManagement},
		"update_draft": {CallerGuide}, "drop_build": {CallerUser},
		"open_views": {CallerUser, CallerGuide}, "merge_change": {CallerUser}, "approve_and_merge": {CallerUser},
		"list_team_agent_options": {CallerUser}, "dismiss_team_notice": {CallerUser},
		"list_team_installed_agents": {CallerUser},
		"prepare_merge_review":       {CallerUser}, "list_merge_review_files": {CallerUser}, "get_merge_review_file": {CallerUser},
		"review_verification": {CallerUser},
		"submit_brief":        {CallerUser}, "recover_brief_submission": {CallerUser},
		"read_submitted_brief": {CallerUser}, "send_brief_to_architect": {CallerUser},
		"submit_brief_correction": {CallerUser}, "withdraw_brief_correction": {CallerUser},
		"begin_change": {CallerGuide}, "begin_migration_change": {CallerGuide},
		"get_brief":                 {CallerGuide, CallerSkeptic},
		"record_brief_outcomes":     {CallerGuide},
		"record_brief_source_reads": {CallerGuide},
		"address_brief_correction":  {CallerGuide},
		"propose_change":            {CallerGuide}, "revise_change": {CallerGuide}, "refresh_story": {CallerGuide}, "init_project": {CallerGuide},
		"refresh_design_update": {CallerGuide},
		"generate_code":         {CallerBuilder}, "check_project": {CallerBuilder}, "update_dependencies": {CallerBuilder}, "start_live_target": {CallerBuilder}, "draft_override": {CallerBuilder}, "verify_change": {CallerBuilder}, "verify_build_target": {CallerUser}, "list_target_verifications": {CallerUser},
		"check_build_working_copy":      {CallerUser},
		"list_build_working_copy_files": {CallerUser},
		"get_build_working_copy_file":   {CallerUser},
		"list_service_commit_files":     {CallerUser},
		"get_service_commit_file":       {CallerUser},
		"stop_live_target":              {CallerUser, CallerBuilder}, "get_live_target": {CallerUser, CallerBuilder}, "get_model_connection": {CallerUser},
		"get_change": designReads, "preview_architecture": designReads, "get_architecture_overview": designReads, "diff": designReads, "get_verification": runReads, "list_verifications": runReads, "list_traces": common, "get_story_refresh": designReads,
		"read_check_output": {CallerUser, CallerGuide, CallerBuilder, CallerTestRepair, CallerLegacyCleanup},
		"list_changes":      designReads, "get_workspace": {CallerUser}, "wait_for_changes": {CallerUser}, "decline_revision": {CallerUser},
		"run_baseline_check": {CallerUser}, "rerun_baseline_check": {CallerUser}, "confirm_check_stopped": {CallerUser}, "stop_repository_check": {CallerUser}, "retry_repository_check": {CallerUser}, "start_repository_brief": {CallerUser},
		"get_baseline_test_failures":     {CallerUser},
		"get_baseline_test_source":       {CallerUser},
		"list_repository_finding_files":  {CallerUser},
		"get_repository_finding_file":    {CallerUser},
		"list_service_import_files":      {CallerUser},
		"get_service_import_file":        {CallerUser},
		"start_saved_repository_brief":   {CallerUser},
		"skip_legacy_cleanup":            {CallerUser},
		"start_legacy_cleanup":           {CallerUser},
		"approve_legacy_cleanup":         {CallerUser},
		"discard_legacy_cleanup":         {CallerUser},
		"get_legacy_cleanup_diff":        {CallerUser},
		"get_legacy_cleanup_file_source": {CallerUser},
		"get_legacy_cleanup_assignment":  {CallerLegacyCleanup},
		"check_legacy_cleanup":           {CallerLegacyCleanup},
		"start_test_repair":              {CallerUser}, "approve_test_repair": {CallerUser},
		"discard_test_repair": {CallerUser}, "get_test_repair_diff": {CallerUser},
		"get_test_repair_file":        {CallerUser},
		"get_test_repair_file_source": {CallerUser},
		"get_test_repair_assignment":  {CallerTestRepair}, "check_test_repair": {CallerTestRepair},
		"get_team": {CallerUser}, "start_team_agents": {CallerUser},
		// The conversation and each role's terminal belong to the user's session
		// alone; no agent or management credential reads, posts or types there.
		"get_team_conversation": {CallerUser}, "send_team_message": {CallerUser}, "dismiss_person_question": {CallerUser},
		"restart_team_role":          {CallerUser},
		"start_team_role":            {CallerUser},
		"set_parallel_builder_limit": {CallerUser},
		"set_team_agent_choice":      {CallerUser},
		"create_terminal_ticket":     {CallerUser}, "attach_role_terminal": {CallerUser},
		"report_progress":   {CallerGuide, CallerSkeptic, CallerBuilder, CallerTestWriter, CallerTestRepair, CallerLegacyCleanup},
		"ask_person":        {CallerGuide, CallerSkeptic, CallerBuilder, CallerTestWriter, CallerTestRepair, CallerLegacyCleanup},
		"withdraw_question": {CallerGuide, CallerSkeptic, CallerBuilder, CallerTestWriter, CallerTestRepair, CallerLegacyCleanup},
		"get_build":         {CallerUser, CallerGuide, CallerBuilder, CallerTestWriter}, "get_test_findings": {CallerUser},
		"add_to_build": {CallerUser}, "pause_build": {CallerUser}, "resume_build": {CallerUser},
		"defer_proposal":     {CallerUser},
		"finish_build_setup": {CallerUser}, "start_build_workers": {CallerUser}, "set_aside_change": {CallerUser},
		"restore_set_aside_change": {CallerUser}, "rebuild_from_scratch": {CallerUser}, "run_checks_again": {CallerUser},
		"get_builder_assignment":         {CallerBuilder},
		"get_test_writer_assignment":     {CallerTestWriter},
		"report_tests_finished":          {CallerTestWriter},
		"propose_service_startup":        {CallerTestWriter},
		"approve_service_startup":        {CallerUser},
		"get_studio_snapshot":            designReads,
		"get_design_overview":            designReads,
		"read_design_detail":             designReads,
		"get_studio_source_index":        {CallerUser},
		"get_repository_document":        {CallerUser},
		"submit_design_update":           {CallerUser},
		"submit_design_change_request":   {CallerUser},
		"open_design_document":           {CallerUser},
		"cancel_design_update":           {CallerUser},
		"resolve_design_update":          {CallerUser},
		"undo_design_update":             {CallerUser},
		"restore_design_revision":        {CallerUser},
		"take_design_update":             {CallerGuide},
		"report_design_update_attention": {CallerGuide},
		"answer_decisions":               {CallerUser},
		"change_design_answer":           {CallerUser},
		"export_agreed_design_view":      {CallerUser},
		"submit_design_review":           {CallerSkeptic},
		"get_skeptic_assignment":         {CallerSkeptic},
		"record_dissent_response":        {CallerGuide},
		"save_diagram_layout":            {CallerUser},
		"write_baseline_layout":          {CallerUser},

		"get_revision_repository_document": {CallerUser},
		"list_proposal_command_files":      {CallerUser},
		"get_proposal_command_file":        {CallerUser},
	}
	assert.Len(t, expected, len(genhighbay.MethodNames))
	for _, name := range genhighbay.MethodNames {
		for _, role := range roles {
			t.Run(name+"/"+string(role), func(t *testing.T) {
				permitted := false
				for _, allowed := range expected[name] {
					permitted = permitted || role == allowed
				}
				exporter := tracetest.NewInMemoryExporter()
				provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
				t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
				recorder := provider.Tracer("test")
				mutated := false
				marker := errors.New("called domain operation")
				// Fill every generated field with a unique sentinel, then apply the real wrapper set.
				endpoints := &genhighbay.Endpoints{}
				value := reflect.ValueOf(endpoints).Elem()
				for index := 0; index < value.NumField(); index++ {
					if value.Field(index).Type() == reflect.TypeOf(goa.Endpoint(nil)) {
						field := value.Type().Field(index).Name
						value.Field(index).Set(reflect.ValueOf(goa.Endpoint(func(context.Context, any) (any, error) {
							mutated = field == endpointField(name)
							return nil, marker
						})))
					}
				}
				applyOperationPolicy(endpoints, recorder, nil, ignoreOperation)
				endpoint := value.FieldByName(endpointField(name)).Interface().(goa.Endpoint)
				_, err := endpoint(WithPrincipal(t.Context(), Principal{ID: "owner", CallerID: "caller", Kind: role}), nil)
				assert.Equal(t, permitted, mutated)
				spans := exporter.GetSpans()
				if assert.Len(t, spans, 1) {
					assert.Equal(t, "highbay.request."+name, spans[0].Name)
				}
				if permitted {
					assert.ErrorIs(t, err, marker)
				} else {
					assert.NotErrorIs(t, err, marker)
					assert.ErrorContains(t, err, "may not call")
				}
			})
		}
	}
}

// endpointField maps the published operation spelling to its generated Go endpoint field.
func endpointField(operation string) string {
	words := strings.Split(operation, "_")
	for index, word := range words {
		words[index] = strings.ToUpper(word[:1]) + word[1:]
	}
	return strings.Join(words, "")
}
