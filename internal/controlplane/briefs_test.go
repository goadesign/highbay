// These tests follow a brief from browser acceptance through its first prepared proposal.
package controlplane

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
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

// TestBriefSurvivesWakeFailureAndRestart follows the original words and file through
// a lost reply, recovery from the saved key, and the Architect's first read.
func TestBriefSurvivesWakeFailureAndRestart(t *testing.T) {
	t.Parallel()
	const owner = "owner"
	user := WithPrincipal(t.Context(), Principal{ID: owner, CallerID: "browser", Kind: CallerUser})
	otherUser := WithPrincipal(t.Context(), Principal{ID: "other", CallerID: "browser", Kind: CallerUser})
	guide := WithPrincipal(t.Context(), Principal{ID: owner, CallerID: "guide", Kind: CallerGuide})
	builder := WithPrincipal(t.Context(), Principal{ID: owner, CallerID: "builder", Kind: CallerBuilder})
	team := &teamServiceFixture{wakeErr: errors.New("channel unavailable")}
	opts := Options{CardsDir: t.TempDir(), WorkspaceDir: realTempDir(t), Team: &TeamBinding{Owner: owner, Service: team}}
	cp := newControlPlane(t, opts)
	payload := &genhighbay.SubmitBriefPayload{
		SubmissionKey: "4b06ff63-7dbd-4ca2-a75a-36378c167308",
		Brief:         "  Track parcels by carrier.\n",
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
	team.mu.Unlock()
	assert.Equal(t, 1, slicesCount(wakes, "wake:"+changeID))

	payload.Attachments[0].Data = []byte("edited")
	_, err = cp.SubmitBrief(user, payload)
	assertServiceError(t, err, "conflict")
	require.NoError(t, cp.Close())

	// The new server already has the accepted brief, although the first reply was lost.
	opts.Team = &TeamBinding{Owner: owner, Service: &teamServiceFixture{}}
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
	_, err = reopened.GetBrief(builder, &genhighbay.GetBriefPayload{ChangeID: changeID})
	assertServiceError(t, err, "forbidden")
	opened, err := reopened.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: changeID})
	require.NoError(t, err)
	assert.Equal(t, payload.Brief, opened.Brief)
	require.Len(t, opened.Attachments, 1)
	data, err := os.ReadFile(opened.Attachments[0].Path)
	require.NoError(t, err)
	assert.Equal(t, "sample", string(data))

	version, err := reopened.WaitForChanges(user, &genhighbay.WaitForChangesPayload{Since: beforeRead.Version})
	require.NoError(t, err)
	assert.NotEqual(t, beforeRead.Version, version.Version)
	afterRead, err := reopened.ListChanges(user)
	require.NoError(t, err)
	require.Len(t, afterRead.Designing, 1)
	assert.NotNil(t, afterRead.Designing[0].ArchitectReadAt)
	assert.Equal(t, version.Version, afterRead.Version)
}

// TestBeginChangeReusesUnproposedBrief confirms that only the first proposal moves a
// request out of Designing and repeating the request afterwards starts a new change.
func TestBeginChangeReusesUnproposedBrief(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	guide := WithPrincipal(t.Context(), Principal{ID: "owner", CallerID: "guide", Kind: CallerGuide})
	otherGuide := WithPrincipal(t.Context(), Principal{ID: "owner", CallerID: "second-guide", Kind: CallerGuide})
	const words = "Track parcels."
	propose := &genhighbay.ProposeChangePayload{ChangeID: "unknown", Prompt: words, Analysis: refundAnalysis(words)}
	_, err := cp.ProposeChange(guide, propose)
	assertServiceError(t, err, "not_found")
	started, err := cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: words})
	require.NoError(t, err)
	replay, err := cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: " " + words})
	require.NoError(t, err)
	assert.Equal(t, started.ChangeID, replay.ChangeID)
	other, err := cp.BeginChange(otherGuide, &genhighbay.BeginChangePayload{Brief: words})
	require.NoError(t, err)
	assert.NotEqual(t, started.ChangeID, other.ChangeID)

	propose.ChangeID = started.ChangeID
	card, err := cp.ProposeChange(guide, propose)
	require.NoError(t, err)
	assert.Equal(t, started.ChangeID, card.ChangeID)
	_, err = cp.ProposeChange(guide, propose)
	assertServiceError(t, err, "conflict")
	list, err := cp.ListChanges(guide)
	require.NoError(t, err)
	require.Len(t, list.Designing, 1)
	assert.Equal(t, other.ChangeID, list.Designing[0].ChangeID)
	require.Len(t, list.Changes, 1)
	assert.Equal(t, card.ChangeID, list.Changes[0].ChangeID)

	next, err := cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: words})
	require.NoError(t, err)
	assert.NotEqual(t, started.ChangeID, next.ChangeID)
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
