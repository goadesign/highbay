// This file checks that late work cannot change another build's durable record.
package controlplane

import (
	"context"
	"errors"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOneBuildLateConsumersPreserveTheNewOpenRecord simulates only the newer
// owner's durable save. The merge/drop transition that permits it is B2's
// responsibility; these late consumers must be harmless after that save.
func TestOneBuildLateConsumersPreserveTheNewOpenRecord(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	x := buildableChange(t, cp, "x")
	y := buildableChange(t, cp, "y")
	user := asCaller("alice@example.com", CallerUser)
	old := saveAssignedBuildFixture(t, cp, x)
	func() {
		cp.mu.Lock()
		defer cp.mu.Unlock()
		old.ReportNumber = 1
		old.TestWriter.State = testsReported
		require.NoError(t, cp.cards.saveOpenBuild(old))
		newer := old
		newer.ChangeID, newer.RequestRevision = "y", y.RequestRevision
		newer.StartedAt = old.StartedAt.Add(time.Second)
		newer.Number++
		newer.ReportNumber = 0
		newer.TestWriter = testWriterAssignment{State: testsAssigned}
		require.NoError(t, cp.cards.saveOpenBuild(newer))
	}()
	makeBuildFixtureBuilderCopy(t, cp)
	before := readBuildFile(t, cp, "y")
	checker := newReportChecker(cp)
	oldReport := reportIdentityOf(old)
	cases := []struct {
		name string
		run  func(t *testing.T)
	}{
		{name: "read captured Builder assignment", run: func(t *testing.T) {
			_, err := cp.readBuilderAssignment(asCaller("alice@example.com", CallerBuilder), old)
			assertRefused(t, err, "not_found")
		}},
		{name: "test report", run: func(t *testing.T) {
			_, err := cp.ReportTestsFinished(asCaller("alice@example.com", CallerTestWriter), &genhighbay.ReportTestsFinishedPayload{ChangeID: "x", RequestRevision: x.RequestRevision, CoverageStatements: []*genhighbay.TestCoverageStatement{}})
			assertRefused(t, err, "not_found")
		}},
		{name: "report still belongs", run: func(t *testing.T) {
			cp.mu.RLock()
			answers, err := checker.answersTo(oldReport)
			cp.mu.RUnlock()
			require.NoError(t, err)
			assert.False(t, answers)
		}},
		{name: "late verdict", run: func(t *testing.T) {
			cp.reportMu.Lock()
			_, saved, err := checker.saveVerdict(oldReport, testWriterAssignment{
				State: testsNeedChanges, Findings: []string{"A test was missing."},
			}, "", false)
			cp.reportMu.Unlock()
			require.NoError(t, err)
			assert.False(t, saved)
		}},
		{name: "late preparation", run: func(t *testing.T) {
			_, _, err := cp.saveBuildPreparation(
				context.Background(), old, errors.New("old generation stopped"), &testerCheckOperation{ID: newOperationID()},
			)
			assert.ErrorContains(t, err, "replaced")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.run(t)
			assert.Equal(t, before, readBuildFile(t, cp, "y"))
		})
	}
	// The payloadless work read cannot name the old build: it returns this
	// test writer principal's work on the current open build (y) and records
	// that read on y, so it runs after the byte-identical checks above.
	outcome, err := getTestWriterOutcome(cp, asCaller("alice@example.com", CallerTestWriter))
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TestWriterWorkKindAssigned, outcome.Work.Kind())
	assigned, ok := outcome.Work.AsAssigned()
	require.True(t, ok)
	assert.Equal(t, "y", assigned.Assignment.ChangeID)
	oldRead, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: "x"})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.ChangeBuildStateKindNotStarted, oldRead.Build.Kind())
	current, err := builderStateForTest(cp, asCaller("alice@example.com", CallerBuilder))
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BuilderWorkKindAssigned, current.kind)
	assert.Equal(t, "y", current.held.file.ChangeID)
}
