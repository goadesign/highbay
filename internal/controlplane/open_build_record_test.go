// This file verifies the numbered build's strict and atomic persistence contract.
package controlplane

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane/internal/records"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// codecOpenBuild supplies a fresh complete record for each independent case.
func codecOpenBuild() buildFile {
	return buildFile{
		ChangeID: "refund", RequestRevision: "revision", StartedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Roles: buildRolesBuilderAndTestWriter, Number: 2, Base: strings.Repeat("a", 40),
		DesignCommit: strings.Repeat("d", 40),
		TestWriter:   testWriterAssignment{State: testsAssigned},
		AttemptID:    strings.Repeat("c", 32), BaseCommits: map[int]string{0: strings.Repeat("a", 40)},
		WorkerSlots: []savedBuilderWorkerSlot{{Slot: 0, Handle: "builder"}},
		Slices:      []sliceAssignment{{ServiceKey: "shop", WorkerSlot: 0, WorkerHandle: "builder", State: "active"}},
		Answers:     []*genhighbay.ConfirmedAnswer{}, Examples: []*genhighbay.AcceptanceExample{},
		PreservedBehaviors: []string{},
		MadeFrom:           madeFromSnapshot{Start: madeFromStart{Write: 1}},
	}
}

// TestOpenBuildRecordDecode preserves every state/report/time invariant
// while ignoring unrecognized fields and rejecting trailing data.
func TestOpenBuildRecordDecode(t *testing.T) {
	t.Parallel()
	commit := strings.Repeat("b", 40)
	source := strings.Repeat("e", 40)
	checkedSlice := func(source *checkedSliceSource) func(*buildFile) {
		return func(build *buildFile) {
			build.BaseGeneration = 2
			build.BaseCommits[2] = strings.Repeat("f", 40)
			slice := &build.Slices[0]
			slice.State, slice.SliceCommit, slice.TreeDigest, slice.ProofDigest = "checked", commit, commit, "proof"
			slice.BaseGeneration = build.BaseGeneration
			slice.SourceBranch = source
		}
	}
	cases := []struct {
		name  string
		edit  func(*buildFile)
		valid bool
	}{
		{name: "assigned", valid: true},
		{name: "builder only has no saved folder", valid: true, edit: func(b *buildFile) { b.Roles = buildRolesBuilderOnly }},
		{name: "reported", valid: true, edit: func(b *buildFile) { b.TestWriter.State, b.ReportNumber = testsReported, 1 }},
		{name: "needs changes", valid: true, edit: func(b *buildFile) {
			b.TestWriter = testWriterAssignment{State: testsNeedChanges, Findings: []string{"Fix hook."}, CheckedAt: b.StartedAt}
		}},
		{name: "accepted", valid: true, edit: func(b *buildFile) {
			b.TestWriter = testWriterAssignment{State: testsAccepted, Commit: strings.Repeat("b", 64), CheckedAt: b.StartedAt}
		}},
		{name: "could not run", valid: true, edit: func(b *buildFile) {
			b.TestWriter = testWriterAssignment{State: testsCouldNotRun, Reason: "Disk full.", Step: "Free space.", CheckedAt: b.StartedAt}
		}},
		{name: "assigned again after failed preparations", valid: true, edit: func(b *buildFile) { b.TestWriter.Attempt = 3 }},
		{name: "negative attempt", edit: func(b *buildFile) { b.TestWriter.Attempt = -1 }},
		{name: "preparation failure with a repair", valid: true, edit: func(b *buildFile) {
			b.TestWriter = testWriterAssignment{State: testsCouldNotRun, Reason: "Disk full.",
				Repair: preparationRepairWorkingCopy, Attempt: 2, CheckedAt: b.StartedAt}
		}},
		{name: "preparation failure with a step and a repair", edit: func(b *buildFile) {
			b.TestWriter = testWriterAssignment{State: testsCouldNotRun, Reason: "Disk full.", Step: "Free space.",
				Repair: preparationRepairNone, CheckedAt: b.StartedAt}
		}},
		{name: "preparation failure without a step or a repair", edit: func(b *buildFile) {
			b.TestWriter = testWriterAssignment{State: testsCouldNotRun, Reason: "Disk full.", CheckedAt: b.StartedAt}
		}},
		{name: "preparation failure with an unknown repair", edit: func(b *buildFile) {
			b.TestWriter = testWriterAssignment{State: testsCouldNotRun, Reason: "Disk full.", Repair: "network",
				CheckedAt: b.StartedAt}
		}},
		{name: "report check failure with a repair", edit: func(b *buildFile) {
			b.ReportNumber = 1
			b.TestWriter = testWriterAssignment{State: testsCouldNotRun, Reason: "Disk full.", Step: "Free space.",
				Repair: preparationRepairNone, CheckedAt: b.StartedAt}
		}},
		{name: "no change", edit: func(b *buildFile) { b.ChangeID = "" }},
		{name: "no revision", edit: func(b *buildFile) { b.RequestRevision = "" }},
		{name: "no start", edit: func(b *buildFile) { b.StartedAt = time.Time{} }},
		{name: "no number", edit: func(b *buildFile) { b.Number = 0 }},
		{name: "negative number", edit: func(b *buildFile) { b.Number = -1 }},
		{name: "invalid base", edit: func(b *buildFile) { b.Base = "HEAD" }},
		{name: "no design commit", edit: func(b *buildFile) { b.DesignCommit = "" }},
		{name: "invalid design commit", edit: func(b *buildFile) { b.DesignCommit = "module (" }},
		{name: "no agreed terms", edit: func(b *buildFile) { b.Answers, b.Examples, b.PreservedBehaviors = nil, nil, nil }},
		{name: "no provenance", edit: func(b *buildFile) { b.MadeFrom = madeFromSnapshot{} }},
		{name: "builder without a slice", edit: func(b *buildFile) { b.Slices, b.WorkerSlots = nil, nil }},
		{name: "checked slice without separate branch tip", valid: true, edit: checkedSlice(nil)},
		{name: "rechecked slice with an earlier source",
			valid: true, edit: checkedSlice(&checkedSliceSource{Commit: source, BaseGeneration: 0})},
		{name: "unchecked slice with a source", edit: func(b *buildFile) {
			b.Slices[0].SourceBranch = &checkedSliceSource{Commit: source, BaseGeneration: 0}
		}},
		{name: "rechecked slice with malformed source commit",
			edit: checkedSlice(&checkedSliceSource{Commit: "HEAD", BaseGeneration: 0})},
		{name: "rechecked slice with empty source commit",
			edit: checkedSlice(&checkedSliceSource{BaseGeneration: 0})},
		{name: "rechecked slice with redundant source commit",
			edit: checkedSlice(&checkedSliceSource{Commit: commit, BaseGeneration: 0})},
		{name: "rechecked slice with missing source base",
			edit: checkedSlice(&checkedSliceSource{Commit: source, BaseGeneration: 1})},
		{name: "rechecked slice with its checked base as source",
			edit: checkedSlice(&checkedSliceSource{Commit: source, BaseGeneration: 2})},
		{name: "unknown role", edit: func(b *buildFile) { b.Roles = "automatic" }},
		{name: "negative report", edit: func(b *buildFile) { b.ReportNumber = -1 }},
		{name: "assigned report", edit: func(b *buildFile) { b.ReportNumber = 1 }},
		{name: "reported without report", edit: func(b *buildFile) { b.TestWriter.State = testsReported }},
		{name: "assigned findings", edit: func(b *buildFile) { b.TestWriter.Findings = []string{"unexpected"} }},
		{name: "assigned commit", edit: func(b *buildFile) { b.TestWriter.Commit = strings.Repeat("b", 40) }},
		{name: "assigned reason", edit: func(b *buildFile) { b.TestWriter.Reason = "unexpected" }},
		{name: "assigned verdict time", edit: func(b *buildFile) { b.TestWriter.CheckedAt = b.StartedAt }},
		{name: "unknown state", edit: func(b *buildFile) { b.TestWriter.State = "waiting" }},
		{name: "empty findings", edit: func(b *buildFile) { b.TestWriter.State, b.TestWriter.CheckedAt = testsNeedChanges, b.StartedAt }},
		{name: "invalid accepted commit", edit: func(b *buildFile) {
			b.TestWriter = testWriterAssignment{State: testsAccepted, Commit: "HEAD", CheckedAt: b.StartedAt}
		}},
		{name: "missing verdict time", edit: func(b *buildFile) {
			b.TestWriter = testWriterAssignment{State: testsAccepted, Commit: strings.Repeat("b", 40)}
		}},
		{name: "reason character bound", valid: true, edit: func(b *buildFile) {
			b.TestWriter = testWriterAssignment{State: testsCouldNotRun,
				Reason: strings.Repeat("é", maxCheckReason), Step: strings.Repeat("s", maxCheckStep), CheckedAt: b.StartedAt}
		}},
		{name: "reason too long", edit: func(b *buildFile) {
			b.TestWriter = testWriterAssignment{State: testsCouldNotRun,
				Reason: strings.Repeat("é", maxCheckReason+1), Step: "Repair.", CheckedAt: b.StartedAt}
		}},
		{name: "step too long", edit: func(b *buildFile) {
			b.TestWriter = testWriterAssignment{State: testsCouldNotRun,
				Reason: "Disk full.", Step: strings.Repeat("s", maxCheckStep+1), CheckedAt: b.StartedAt}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			saved := codecOpenBuild()
			if tc.edit != nil {
				tc.edit(&saved)
			}
			raw, err := json.Marshal(saved)
			require.NoError(t, err)
			_, err = decodeOpenBuild(raw)
			if tc.valid {
				assert.NoError(t, err)
			} else {
				assert.Error(t, err)
			}
		})
	}
	t.Run("source must explicitly name a base even at generation zero", func(t *testing.T) {
		saved := codecOpenBuild()
		checkedSlice(&checkedSliceSource{Commit: source, BaseGeneration: 0})(&saved)
		raw, err := json.Marshal(saved)
		require.NoError(t, err)
		withoutBase := strings.Replace(string(raw), `,"base_generation":0}`, "}", 1)
		require.NotEqual(t, string(raw), withoutBase)
		_, err = decodeOpenBuild([]byte(withoutBase))
		assert.ErrorContains(t, err, "a checked slice source_branch requires base_generation")
	})
	valid, err := json.Marshal(codecOpenBuild())
	require.NoError(t, err)
	for _, raw := range [][]byte{
		[]byte(strings.TrimSuffix(string(valid), "}") + `,"studio_build":true}`),
		[]byte(strings.Replace(string(valid), `"test_writer":{`, `"test_writer":{"removed_field":true,`, 1)),
	} {
		_, err := decodeOpenBuild(raw)
		assert.NoError(t, err, "a removed field in a saved record does not refuse the read")
	}
	_, err = decodeOpenBuild(append(append([]byte{}, valid...), []byte(" {}")...))
	assert.Error(t, err, "trailing data still refuses the read")
}

// TestOpenBuildRecordSurvivesReload preserves the previous publication on a
// failed staging write and independently verifies the state after reopening.
func TestOpenBuildRecordSurvivesReload(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store, err := openCardStore(dir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, store.files.Close()) })
	_, found, err := store.loadOpenBuild()
	require.NoError(t, err)
	assert.False(t, found)
	saved := codecOpenBuild()
	saved.StartedAt = saved.StartedAt.In(time.FixedZone("offset", 2*60*60))
	require.NoError(t, store.saveOpenBuild(saved))
	guard := filepath.Join(t.TempDir(), "guard")
	require.NoError(t, os.WriteFile(guard, []byte("unchanged"), 0o600))
	require.NoError(t, os.Symlink(guard, filepath.Join(store.dir, openBuildStagingFile)))
	replacement := saved
	replacement.Number++
	assert.Error(t, store.saveOpenBuild(replacement))
	guardText, err := os.ReadFile(guard)
	require.NoError(t, err)
	assert.Equal(t, "unchanged", string(guardText))
	require.NoError(t, store.files.Close())
	_, _, err = store.loadOpenBuild()
	assert.ErrorIs(t, err, records.ErrClosed)
	reopened, err := openCardStore(dir)
	require.NoError(t, err)
	defer func() { assert.NoError(t, reopened.files.Close()) }()
	actual, found, err := reopened.loadOpenBuild()
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, saved.Number, actual.Number)
	assert.True(t, saved.StartedAt.Equal(actual.StartedAt))
	assert.Equal(t, time.UTC, actual.StartedAt.Location())
	assert.Equal(t, saved.MadeFrom, actual.MadeFrom)
}
