// These tests follow a brief from browser acceptance through its first prepared proposal.
package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSubmitBriefHTTP rejects a file-only brief and accepts the same key after words are added.
func TestSubmitBriefHTTP(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	auth := fixtureCredentials(map[string]Principal{
		"user":  {ID: "owner", CallerID: "browser", Kind: CallerUser},
		"guide": {ID: "owner", CallerID: "guide", Kind: CallerGuide},
	})
	server := httptest.NewServer(NewHTTPHandler(cp, auth))
	defer server.Close()
	const invalid = `{"submission_key":"a9812c64-b5ae-4ef1-904a-31fcb5003914","brief":"  ","attachments":[{"name":"example.txt","media_type":"text/plain","data":"aGVsbG8="}]}`
	const valid = `{"submission_key":"a9812c64-b5ae-4ef1-904a-31fcb5003914","brief":"Track parcels","attachments":[{"name":"example.txt","media_type":"text/plain","data":"aGVsbG8="}]}`
	status, body := postJSON(t, server.URL+"/changes/briefs", "user", invalid)
	assert.Equal(t, http.StatusBadRequest, status, body)
	status, body = postJSON(t, server.URL+"/changes/briefs", "guide", valid)
	assert.Equal(t, http.StatusForbidden, status, body)
	status, body = postJSON(t, server.URL+"/changes/briefs", "user", valid)
	require.Equal(t, http.StatusCreated, status, body)
	assert.Contains(t, body, "Track parcels")
	assert.Contains(t, body, "example.txt")
	assert.NotContains(t, body, "aGVsbG8=")
}

// TestOldestUnopenedBrief selects the project's first eligible request and
// skips it once the project Architect opens it, then checks the task order:
// a correction, then a follow-up owed once checks pass, then a first read.
func TestOldestUnopenedBrief(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	now := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	queued := &briefDelivery{
		briefRepositoryScope: briefRepositoryScope{Commit: genhighbay.RepositoryCommit(strings.Repeat("a", 40))},
		State:                "queued",
	}
	for _, row := range []struct {
		id       string
		owner    string
		offset   time.Duration
		delivery *briefDelivery
	}{
		{id: "foreign", owner: "other"},
		{id: "queued", owner: cp.team.Owner, delivery: queued},
		{id: "second", owner: cp.team.Owner, offset: 3 * time.Second},
		{id: "first", owner: cp.team.Owner, offset: time.Second},
	} {
		require.NoError(t, cp.cards.saveBrief(briefRecord{
			ChangeID: row.id, Owner: row.owner, SubmissionKey: row.id,
			Brief: "Describe the requested result", SubmittedAt: now.Add(row.offset),
			Delivery: row.delivery, Attachments: []briefAttachment{},
		}, nil))
	}
	guide := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, CallerID: "guide", Kind: CallerGuide})
	task, err := cp.NextArchitectTask(guide)
	require.NoError(t, err)
	assert.Equal(t, ArchitectTask{Kind: ArchitectBrief, ChangeID: "first"}, task)
	_, err = cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: "first"})
	require.NoError(t, err)
	task, err = cp.NextArchitectTask(guide)
	require.NoError(t, err)
	assert.Equal(t, ArchitectTask{Kind: ArchitectBrief, ChangeID: "second"}, task)
	_, err = cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: "second"})
	require.NoError(t, err)
	task, err = cp.NextArchitectTask(guide)
	require.NoError(t, err)
	assert.Equal(t, ArchitectTask{}, task)

	// A follow-up owed once checks pass comes before a newer unopened request,
	// and a correction the Architect can address comes before both.
	readAt := now.Add(4 * time.Second)
	require.NoError(t, cp.cards.saveBrief(briefRecord{
		ChangeID: "waiting", Owner: cp.team.Owner, SubmissionKey: "waiting",
		Brief: "Describe the requested result", SubmittedAt: now.Add(4 * time.Second), ArchitectReadAt: &readAt,
		Delivery:    &briefDelivery{briefRepositoryScope: queued.briefRepositoryScope, State: "sent", Resume: "owed"},
		Attachments: []briefAttachment{},
	}, nil))
	require.NoError(t, cp.cards.saveBrief(briefRecord{
		ChangeID: "newest", Owner: cp.team.Owner, SubmissionKey: "newest",
		Brief: "Describe the requested result", SubmittedAt: now.Add(5 * time.Second), Attachments: []briefAttachment{},
	}, nil))
	task, err = cp.NextArchitectTask(guide)
	require.NoError(t, err)
	assert.Equal(t, ArchitectTask{Kind: ArchitectBriefReady, ChangeID: "waiting"}, task)
	begun, err := testchange.OpenedRequest(cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: "Track parcels."}))
	require.NoError(t, err)
	recorded, err := cp.RecordBriefOutcomes(guide, &genhighbay.RecordBriefOutcomesPayload{
		ChangeID: begun.ChangeID,
		Direction: &genhighbay.BriefDesignDirection{
			SystemScope: "Track parcels.", Outcomes: []string{"Anyone can see each parcel's scan."},
		},
	})
	require.NoError(t, err)
	person := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, CallerID: "browser", Kind: CallerUser})
	correction, err := cp.submitBriefCorrection(person, begun.ChangeID, briefCorrectionSubmission{
		Revision: recorded.Revision, Target: 1, Words: "Only the parcel owner can see its scan.", RetryKey: "owner-only",
	})
	require.NoError(t, err)
	task, err = cp.NextArchitectTask(guide)
	require.NoError(t, err)
	assert.Equal(t, ArchitectTask{Kind: ArchitectBriefCorrection, ChangeID: begun.ChangeID, CorrectionID: correction.ID}, task)
}

// TestBriefSurvivesWakeFailureAndRestart follows the original words and file through
// a lost reply, recovery from the saved key, and the Architect's first read
// after a read-only Skeptic inspection.
func TestBriefSurvivesWakeFailureAndRestart(t *testing.T) {
	t.Parallel()
	const owner = "owner"
	user := WithPrincipal(t.Context(), Principal{ID: owner, CallerID: "browser", Kind: CallerUser})
	otherUser := WithPrincipal(t.Context(), Principal{ID: "other", CallerID: "browser", Kind: CallerUser})
	guide := WithPrincipal(t.Context(), Principal{ID: owner, CallerID: "guide", Kind: CallerGuide})
	skeptic := WithPrincipal(t.Context(), Principal{ID: owner, CallerID: "skeptic", Kind: CallerSkeptic})
	otherSkeptic := WithPrincipal(t.Context(), Principal{ID: "other", CallerID: "skeptic", Kind: CallerSkeptic})
	builder := WithPrincipal(t.Context(), Principal{ID: owner, CallerID: "builder", Kind: CallerBuilder})
	team := &teamServiceFixture{wakeErr: errors.New("channel unavailable")}
	opts := Options{CardsDir: t.TempDir(), WorkspaceDir: realTempDir(t), Team: &TeamBinding{Owner: owner, Service: team}}
	cp := newControlPlane(t, opts)
	payload := &genhighbay.SubmitBriefPayload{
		SubmissionKey:   "4b06ff63-7dbd-4ca2-a75a-36378c167308",
		Brief:           "  Track parcels by carrier.\n",
		ArchitectChoice: &genhighbay.RoleAgentModel{Client: "codex", Program: "/bin/codex"},
		SkepticChoice:   &genhighbay.RoleAgentModel{Client: "claude", Program: "/bin/claude"},
		Attachments: []*genhighbay.TeamMessageAttachment{{
			Name: "sample.txt", MediaType: "text/plain", Data: []byte("sample"),
		}},
	}
	initial, err := cp.ListChanges(user)
	require.NoError(t, err)
	assert.Empty(t, initial.Designing)

	// Concurrent repeats share one acceptance and one initial delivery attempt.
	type result struct {
		brief *genhighbay.SubmittedBrief
		err   error
	}
	submitted := make(chan result, 2)
	for range 2 {
		go func() {
			brief, err := cp.SubmitBrief(user, payload)
			submitted <- result{brief: brief, err: err}
		}()
	}
	accepted, replayed := <-submitted, <-submitted
	require.NoError(t, accepted.err)
	require.NoError(t, replayed.err)
	require.Equal(t, accepted.brief, replayed.brief)
	changeID := accepted.brief.ChangeID
	team.mu.Lock()
	wakes := slices.Clone(team.calls)
	choices := team.models
	team.mu.Unlock()
	assert.Equal(t, 1, slicesCount(wakes, "wake:"+changeID))
	assert.Equal(t, 1, slicesCount(wakes, "save-choices"))
	assert.Less(t, slices.Index(wakes, "save-choices"), slices.Index(wakes, "wake:"+changeID))
	assert.Equal(t, map[string]*genhighbay.RoleAgentModel{
		"guide": payload.ArchitectChoice, "skeptic": payload.SkepticChoice,
	}, choices)

	payload.Attachments[0].Data = []byte("edited")
	_, err = cp.SubmitBrief(user, payload)
	assertServiceError(t, err, "conflict")
	require.NoError(t, cp.Close())

	// The new server already has the accepted brief, although the first reply was lost.
	newTeam := &teamServiceFixture{
		validateChoices: func(context.Context) error {
			return genhighbay.MakeUnprocessable(errors.New("the original client is no longer installed"))
		},
		models: map[string]*genhighbay.RoleAgentModel{
			"guide": {Client: "opencode", Program: "/bin/opencode"},
		},
	}
	opts.Team = &TeamBinding{Owner: owner, Service: newTeam}
	reopened := newControlPlane(t, opts)
	key := &genhighbay.RecoverBriefSubmissionPayload{SubmissionKey: payload.SubmissionKey}
	recovery, err := reopened.RecoverBriefSubmission(user, key)
	require.NoError(t, err)
	saved, found := recovery.Submission.AsSaved()
	require.True(t, found)
	assert.Equal(t, accepted.brief, saved)
	otherRecovery, err := reopened.RecoverBriefSubmission(otherUser, key)
	require.NoError(t, err)
	_, found = otherRecovery.Submission.AsUnsubmitted()
	assert.True(t, found)
	beforeRead, err := reopened.ListChanges(user)
	require.NoError(t, err)
	require.Len(t, beforeRead.Designing, 1)
	assert.Empty(t, beforeRead.Changes)
	assert.Equal(t, changeID, beforeRead.Designing[0].ChangeID)
	assert.NotEqual(t, initial.Version, beforeRead.Version)
	assert.Nil(t, beforeRead.Designing[0].ArchitectReadAt)

	browserRead, err := reopened.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: changeID})
	require.NoError(t, err)
	assert.Nil(t, browserRead.ArchitectReadAt)
	require.NoError(t, reopened.SendBriefToArchitect(user, &genhighbay.SendBriefToArchitectPayload{ChangeID: changeID}))
	newTeam.mu.Lock()
	retried := slices.Clone(newTeam.calls)
	current := newTeam.models["guide"]
	newTeam.mu.Unlock()
	assert.NotContains(t, retried, "save-choices")
	assert.Equal(t, "opencode", current.Client, "a retry keeps the newer project preference")
	outcomes, err := reopened.RecordBriefOutcomes(guide, &genhighbay.RecordBriefOutcomesPayload{
		ChangeID: changeID,
		Direction: &genhighbay.BriefDesignDirection{
			SystemScope: "Track the carrier for each parcel.",
			Outcomes:    []string{"Find which carrier has a parcel."},
		},
	})
	require.NoError(t, err)
	open := &genhighbay.GetBriefPayload{ChangeID: changeID}
	_, err = reopened.GetBrief(builder, open)
	assertServiceError(t, err, "forbidden")
	_, err = reopened.GetBrief(otherSkeptic, open)
	assertServiceError(t, err, "not_found")
	inspected, err := reopened.GetBrief(skeptic, open)
	require.NoError(t, err)
	assert.Nil(t, inspected.Outcomes)
	afterInspection, err := reopened.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: changeID})
	require.NoError(t, err)
	assert.Nil(t, afterInspection.ArchitectReadAt)
	beforeArchitect, err := reopened.ListChanges(user)
	require.NoError(t, err)

	opened, err := reopened.GetBrief(guide, open)
	require.NoError(t, err)
	assert.Equal(t, opened.Brief, inspected.Brief)
	assert.Equal(t, opened.Attachments, inspected.Attachments)
	require.NotNil(t, opened.Outcomes)
	assert.Equal(t, outcomes.Revision, opened.Outcomes.Revision)
	assert.Equal(t, outcomes.Direction, opened.Outcomes.Direction)
	assert.Equal(t, payload.Brief, opened.Brief)
	require.Len(t, opened.Attachments, 1)
	data, err := os.ReadFile(opened.Attachments[0].Path)
	require.NoError(t, err)
	assert.Equal(t, "sample", string(data))

	version, err := reopened.WaitForChanges(user, &genhighbay.WaitForChangesPayload{Since: beforeArchitect.Version})
	require.NoError(t, err)
	assert.NotEqual(t, beforeArchitect.Version, version.Version)
	afterRead, err := reopened.ListChanges(user)
	require.NoError(t, err)
	require.Len(t, afterRead.Designing, 1)
	assert.NotNil(t, afterRead.Designing[0].ArchitectReadAt)
	assert.Equal(t, version.Version, afterRead.Version)
}

// TestBriefReadDuringAgentChoiceProbe makes an installed-client check wait while
// an existing brief is read. Publishing the new brief can wait for the probe.
func TestBriefReadDuringAgentChoiceProbe(t *testing.T) {
	t.Parallel()
	const owner = "owner"
	probe, release := context.WithCancel(t.Context())
	defer release()
	entered := make(chan struct{})
	team := &teamServiceFixture{validateChoices: func(context.Context) error {
		close(entered)
		<-probe.Done()
		return nil
	}}
	cp := newControlPlane(t, Options{Team: &TeamBinding{Owner: owner, Service: team}})
	user := WithPrincipal(t.Context(), Principal{ID: owner, CallerID: "browser", Kind: CallerUser})
	saved, err := cp.SubmitBrief(user, &genhighbay.SubmitBriefPayload{
		SubmissionKey: "861c53fc-5f12-4a8f-8aeb-15727c6d6518", Brief: "List today's parcels.",
	})
	require.NoError(t, err)
	submitted := make(chan error, 1)
	go func() {
		_, err := cp.SubmitBrief(user, &genhighbay.SubmitBriefPayload{
			SubmissionKey: "eb1d40b5-1205-4e3b-8fa1-6ff00d06391b", Brief: "Show missing scans.",
			ArchitectChoice: &genhighbay.RoleAgentModel{Client: "codex", Program: "/bin/codex"},
		})
		submitted <- err
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("submission never reached the installed-client probe")
	}
	read := make(chan error, 1)
	go func() {
		_, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: saved.ChangeID})
		read <- err
	}()
	select {
	case err := <-read:
		assert.NoError(t, err)
	case <-time.After(time.Second):
		t.Error("the existing brief was blocked by the installed-client probe")
	}
	release()
	require.NoError(t, <-submitted)
}

// TestBriefOutcomesFollowAndReopen checks that a new report wakes the workspace,
// survives a server restart, and can be replaced only before the first proposal.
func TestBriefOutcomesFollowAndReopen(t *testing.T) {
	t.Parallel()
	const owner = "owner"
	user := WithPrincipal(t.Context(), Principal{ID: owner, CallerID: "browser", Kind: CallerUser})
	guide := WithPrincipal(t.Context(), Principal{ID: owner, CallerID: "architect", Kind: CallerGuide})
	other := WithPrincipal(t.Context(), Principal{ID: "other", CallerID: "other-architect", Kind: CallerGuide})
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: realTempDir(t),
		Team: &TeamBinding{Owner: owner, Service: &teamServiceFixture{}},
	}
	cp := newControlPlane(t, opts)
	cp.changesWait = 100 * time.Millisecond
	const words = "Track parcels by carrier."
	started, err := testchange.OpenedRequest(cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: words}))
	require.NoError(t, err)
	id := started.ChangeID
	_, err = cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: id})
	require.NoError(t, err)
	initial, err := cp.GetWorkspace(user)
	require.NoError(t, err)

	report := &genhighbay.RecordBriefOutcomesPayload{
		ChangeID: id,
		Direction: &genhighbay.BriefDesignDirection{
			SystemScope: "Track in-transit parcels.",
			Outcomes:    []string{"See when the carrier last scanned a parcel."},
		},
	}
	_, err = cp.RecordBriefOutcomes(user, report)
	assertServiceError(t, err, "forbidden")
	_, err = cp.RecordBriefOutcomes(other, report)
	assertServiceError(t, err, "not_found")
	saved, err := cp.RecordBriefOutcomes(guide, report)
	require.NoError(t, err)
	assert.EqualValues(t, 1, saved.Revision)
	replayed, err := cp.RecordBriefOutcomes(guide, report)
	require.NoError(t, err)
	assert.Equal(t, saved, replayed)
	version, err := cp.WaitForChanges(user, &genhighbay.WaitForChangesPayload{Since: initial.Version})
	require.NoError(t, err)
	assert.NotEqual(t, initial.Version, version.Version)
	require.NoError(t, cp.Close())

	reopened := newControlPlane(t, opts)
	browser, err := reopened.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: id})
	require.NoError(t, err)
	assert.Equal(t, words, browser.Brief)
	assert.Equal(t, &genhighbay.BriefOutcomes{Revision: saved.Revision, Direction: saved.Direction}, browser.Outcomes)
	architect, err := reopened.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: id})
	require.NoError(t, err)
	assert.Equal(t, browser.Outcomes, architect.Outcomes)
	corrected := &genhighbay.RecordBriefOutcomesPayload{
		ChangeID: id,
		Direction: &genhighbay.BriefDesignDirection{
			SystemScope: "Track delivered and in-transit parcels.",
			Outcomes:    []string{"See the latest scan and the delivery time."},
			SourceReads: []*genhighbay.BriefSourceRead{{
				Label: "Carrier reference", Locator: "/evidence/carrier-interface.yaml",
				Observed: "The contract lists a delivery timestamp.",
			}},
		},
	}
	_, err = reopened.RecordBriefOutcomes(guide, corrected)
	assertServiceError(t, err, "conflict")
	corrected.PreviousRevision = architect.Outcomes.Revision
	replacement, err := reopened.RecordBriefOutcomes(guide, corrected)
	require.NoError(t, err)
	assert.EqualValues(t, 2, replacement.Revision)

	proposal := &genhighbay.ProposeChangePayload{
		ChangeID: id, Analysis: refundAnalysis(words), OutcomesRevision: saved.Revision,
	}
	_, err = reopened.ProposeChange(guide, proposal)
	assertServiceError(t, err, "conflict")
	proposal.OutcomesRevision = replacement.Revision
	_, err = reopened.ProposeChange(guide, proposal)
	require.NoError(t, err)
	replayed, err = reopened.RecordBriefOutcomes(guide, corrected)
	require.NoError(t, err, "a lost reply can still be recovered after the proposal is saved")
	assert.Equal(t, replacement.Revision, replayed.Revision)
	assert.Equal(t, replacement.Direction, replayed.Direction)
	report.PreviousRevision = replacement.Revision
	_, err = reopened.RecordBriefOutcomes(guide, report)
	assertServiceError(t, err, "conflict")
	browser, err = reopened.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: id})
	require.NoError(t, err)
	assert.Equal(t, words, browser.Brief)
	assert.Equal(t, &genhighbay.BriefOutcomes{Revision: replacement.Revision, Direction: replacement.Direction}, browser.Outcomes)
	revision := mustGetChange(t, reopened, user, id)
	snapshot, err := reopened.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &id, RequestRevision: &revision.RequestRevision,
	})
	require.NoError(t, err)
	data, err := json.Marshal(snapshot.DesignDocs)
	require.NoError(t, err)
	assert.NotContains(t, string(data), corrected.Direction.SourceReads[0].Locator)
}

// TestProposalsKeepBriefSourceReferencesPrivate lets the Architect repair a
// refused first draft and verifies that a later revision cannot publish the
// private reference either.
func TestProposalsKeepBriefSourceReferencesPrivate(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{})
	guide, user := asCaller(pageOwner, CallerGuide), asCaller(pageOwner, CallerUser)
	brief, err := testchange.OpenedRequest(cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: "Track arrivals."}))
	require.NoError(t, err)
	const locator = "/evidence/carrier-interface.yaml"
	const correctionLocator = "/evidence/carrier-arrival-example.yaml"
	const lateLocator = "/evidence/carrier-timestamp-notes.md"
	const document = "docs/design/boundary/report.md"
	initial, err := cp.RecordBriefOutcomes(guide, &genhighbay.RecordBriefOutcomesPayload{
		ChangeID: brief.ChangeID,
		Direction: &genhighbay.BriefDesignDirection{
			SystemScope: "Track arriving parcels.",
			Outcomes:    []string{"See when a parcel arrives."},
			SourceReads: []*genhighbay.BriefSourceRead{
				{Label: "Carrier contract", Locator: locator, Observed: "The carrier reports arrival scans."},
				{Label: "Design overview", Locator: "docs/design/index.md", Observed: "The project tracks parcels."},
			},
		},
	})
	require.NoError(t, err)
	correction, err := cp.SubmitBriefCorrection(user, &genhighbay.SubmitBriefCorrectionPayload{
		ChangeID: brief.ChangeID, OutcomesRevision: initial.Revision,
		Subject: briefCorrectionTarget(1).result(), Text: "Show arrival events.", IdempotencyKey: "arrival-events",
	})
	require.NoError(t, err)
	covered, err := cp.AddressBriefCorrection(guide, &genhighbay.AddressBriefCorrectionPayload{
		ChangeID: brief.ChangeID, PreviousRevision: correction.OutcomesRevision,
		Response: genhighbay.NewBriefCorrectionResponseAlreadyCovered(&genhighbay.ExistingBriefWording{
			Subject: briefCorrectionTarget(1).result(), Reason: "The outcome already covers arrival scans.",
		}),
		AdditionalSourceReads: []*genhighbay.BriefSourceRead{
			initial.Direction.SourceReads[0],
			{Label: "Arrival example", Locator: correctionLocator, Observed: "An arrival scan carries a timestamp."},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, initial.Direction.Outcomes, covered.Direction.Outcomes)
	require.Len(t, covered.Direction.SourceReads, 3)
	beforeRead, found, err := cp.lookupOwnedBrief(pageOwner, brief.ChangeID)
	require.NoError(t, err)
	require.True(t, found)
	lateRead := &genhighbay.RecordBriefSourceReadsPayload{
		ChangeID: brief.ChangeID, SourceReads: []*genhighbay.BriefSourceRead{{
			Label: "Timestamp notes", Locator: lateLocator, Observed: "A scan uses the carrier's local time.",
		}},
	}
	added, err := cp.RecordBriefSourceReads(guide, lateRead)
	require.NoError(t, err)
	assert.Equal(t, 1, added.Added)
	// A proposal may have read the brief before the new observation was saved.
	cp.mu.Lock()
	err = cp.checkProposalBrief(t.Context(), beforeRead, refreshedSnapshot{}, map[string]string{document: lateLocator}, covered.Revision)
	cp.mu.Unlock()
	assertServiceError(t, err, "unprocessable")
	require.ErrorContains(t, err, document+" includes a private source reference")
	assert.NotContains(t, err.Error(), lateLocator)
	changeWording := *covered.Direction
	changeWording.Outcomes = []string{"Show only departure scans."}
	_, err = cp.RecordBriefOutcomes(guide, &genhighbay.RecordBriefOutcomesPayload{
		ChangeID: brief.ChangeID, PreviousRevision: covered.Revision, Direction: &changeWording,
	})
	assertServiceError(t, err, "conflict")
	workspace, dev, ino := cp.currentWorkspaceTarget()
	const operationID = "abababababababababababababababab"
	stageReport := func(report string) {
		authored := map[string]string{document: report}
		encoded, err := designSourceFromModuleSnapshot(authored)
		require.NoError(t, err)
		evaluated := baseStudioSystemEval()
		provenance := fixtureStoryProvenance(t, cp)
		cp.storyRefreshMu.Lock()
		defer cp.storyRefreshMu.Unlock()
		cp.storyRefreshes = map[storyRefreshKey]*storyRefreshOp{
			{owner: pageOwner, workspaceDir: workspace, workspaceDev: dev, workspaceIno: ino}: {
				id: operationID, state: storyRefreshStateSucceeded, evalOutcome: evaluated.Outcome,
				systemEval: evaluated, files: decodeFixtureDesign(t, encoded, "module example.com/arrivals\n"),
				architecture: &savedArchitecture{DesignDigest: strings.Repeat("a", 64)}, madeFrom: provenance,
			},
		}
	}
	proposal := &genhighbay.ProposeChangePayload{
		ChangeID: brief.ChangeID, OutcomesRevision: covered.Revision,
		StoryRefreshOpID: new(operationID), Analysis: studioCP1Analysis(),
	}
	for _, privateLocator := range []string{locator, correctionLocator, lateLocator} {
		stageReport("The carrier documents its arrival scans in `" + privateLocator + "`.")
		_, err = cp.ProposeChange(guide, proposal)
		assertServiceError(t, err, "unprocessable")
		require.ErrorContains(t, err, document+" includes a private source reference")
		assert.NotContains(t, err.Error(), privateLocator)
	}

	stageReport("The carrier contract describes `/v1/arrivals`, as listed in `docs/design/index.md`.")
	first, err := testchange.OpenedDesignCard(cp.ProposeChange(guide, proposal))
	require.NoError(t, err)
	assert.Equal(t, "Track arrivals.", first.Prompt)
	afterProposal := &genhighbay.RecordBriefSourceReadsPayload{
		ChangeID: brief.ChangeID, SourceReads: []*genhighbay.BriefSourceRead{{
			Label: "Later scan", Locator: "/evidence/later-scan.md", Observed: "A later scan has a route code.",
		}},
	}
	_, err = cp.RecordBriefSourceReads(guide, afterProposal)
	assertServiceError(t, err, "conflict")
	stageReport("Looked at " + locator + " for the carrier's arrival scan.")
	revised := revisionPayload(brief.ChangeID, first.RequestRevision, "Find late arrivals", first.Examples[0].ID)
	revised.StoryRefreshOpID = new(operationID)
	_, err = cp.ReviseChange(guide, revised)
	assertServiceError(t, err, "unprocessable")
	require.ErrorContains(t, err, document+" includes a private source reference")
	assert.NotContains(t, err.Error(), locator)
	saved := mustGetChange(t, cp, user, brief.ChangeID)
	assert.Equal(t, first.Prompt, saved.Prompt)
	assert.Equal(t, first.RequestRevision, saved.RequestRevision)
	private, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: brief.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, locator, private.Outcomes.Direction.SourceReads[0].Locator)
}

// TestBeginChangeReusesUnproposedBrief checks that the first proposal lists the
// request as a Change Card. Beginning again with the same words then saves a new request.
func TestBeginChangeReusesUnproposedBrief(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	guide := WithPrincipal(t.Context(), Principal{ID: "owner", CallerID: "guide", Kind: CallerGuide})
	otherGuide := WithPrincipal(t.Context(), Principal{ID: "owner", CallerID: "second-guide", Kind: CallerGuide})
	const words = "Track parcels."
	propose := &genhighbay.ProposeChangePayload{ChangeID: "unknown", Analysis: refundAnalysis(words)}
	_, err := cp.ProposeChange(guide, propose)
	assertServiceError(t, err, "not_found")
	saved, err := cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: words})
	require.NoError(t, err)
	started, ok := saved.Request.AsOpened()
	require.True(t, ok)
	assert.Equal(t, words, started.Brief)
	before, found, err := cp.cards.loadBrief(started.ChangeID)
	require.NoError(t, err)
	require.True(t, found)
	require.NotNil(t, before.ArchitectReadAt)
	repeated, err := cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: " " + words})
	require.NoError(t, err)
	replay, ok := repeated.Request.AsOpened()
	require.True(t, ok)
	assert.Equal(t, started, replay)
	after, found, err := cp.cards.loadBrief(replay.ChangeID)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, before.ArchitectReadAt, after.ArchitectReadAt, "replay preserves the first delivery")
	other, err := testchange.OpenedRequest(cp.BeginChange(otherGuide, &genhighbay.BeginChangePayload{Brief: words}))
	require.NoError(t, err)
	assert.NotEqual(t, started.ChangeID, other.ChangeID)

	propose.ChangeID = started.ChangeID
	proposal, err := cp.ProposeChange(guide, propose)
	require.NoError(t, err)
	opened, ok := proposal.Design.AsOpened()
	require.True(t, ok)
	card := opened.Card
	assert.Equal(t, started.ChangeID, card.ChangeID)
	assert.Equal(t, &card.RequestRevision, opened.Overview.RequestRevision)
	_, err = cp.ProposeChange(guide, propose)
	assertServiceError(t, err, "conflict")
	list, err := cp.ListChanges(guide)
	require.NoError(t, err)
	require.Len(t, list.Designing, 1)
	assert.Equal(t, other.ChangeID, list.Designing[0].ChangeID)
	require.Len(t, list.Changes, 1)
	assert.Equal(t, card.ChangeID, list.Changes[0].ChangeID)

	next, err := testchange.OpenedRequest(cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: words}))
	require.NoError(t, err)
	assert.NotEqual(t, started.ChangeID, next.ChangeID)
}

// TestBeginChangeKeepsTheSavedRequestWhenOpeningFails exercises the actual
// recovery call after the workspace record becomes readable again.
func TestBeginChangeKeepsTheSavedRequestWhenOpeningFails(t *testing.T) {
	t.Parallel()
	team := testTeamBinding()
	cp := newControlPlane(t, Options{Team: team})
	guide := WithPrincipal(t.Context(), Principal{ID: team.Owner, CallerID: "guide", Kind: CallerGuide})
	workspace := filepath.Join(cp.cards.dir, workspaceRecordFile)
	require.NoError(t, os.WriteFile(workspace, []byte("{"), 0o600))
	input := &genhighbay.BeginChangePayload{Brief: "Track parcels."}
	saved, err := cp.BeginChange(guide, input)
	require.NoError(t, err)
	recovery, ok := saved.Request.AsSavedOnly()
	require.True(t, ok)
	require.NoError(t, os.Remove(workspace))
	opened, err := cp.GetBrief(guide, recovery.GetBrief)
	require.NoError(t, err)
	assert.Equal(t, input.Brief, opened.Brief)
	assert.Equal(t, recovery.Revision, opened.Revision)
}

// slicesCount counts the recorded attempts at one operation amongst team reads.
func slicesCount(calls []string, operation string) int {
	count := 0
	for _, call := range calls {
		if call == operation {
			count++
		}
	}
	return count
}
