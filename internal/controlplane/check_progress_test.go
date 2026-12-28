// This file tests the progress a running check reports before its result:
// the helper's stdout stream as serve reads it, the helper's reporter, and
// the in-memory observation the workspace reads.
package controlplane

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

type (
	// progressRecorder is a helper stdout that keeps each record it gets and
	// can fail every write.
	progressRecorder struct {
		mu      sync.Mutex
		records []string
		err     error
	}
)

// TestCheckHelperStream writes a helper's stdout to serve's reader in pieces
// and checks which progress reaches the observer and what the strict result
// decoder then accepts.
func TestCheckHelperStream(t *testing.T) {
	const (
		modules = `{"progress":{"step":"modules"}}` + "\n"
		tests   = `{"progress":{"step":"tests","packages":{"finished":2,"failed":1,` +
			`"last_completed":{"package":"example.com/store","action":"fail"}}}}` + "\n"
		result = `{"baseline":{"state":"tests_failed","message":"Go tests failed."}}` + "\n"
	)
	for _, tc := range []struct {
		name     string
		tool     string
		chunks   []string
		observed []checkHelperProgress
		state    string
		err      string
	}{
		{
			name: "progress then the result, split across writes", tool: checkToolBaseline,
			chunks: []string{modules[:9], modules[9:] + tests[:20], tests[20:] + result},
			observed: []checkHelperProgress{
				{Step: checkStepModules},
				{Step: checkStepTests, Packages: &goTestProgress{
					Finished: 2, Failed: 1, LastCompleted: &goTestPackageResult{Package: "example.com/store", Action: "fail"},
				}},
			},
			state: "tests_failed",
		},
		{
			name: "a result without a final newline", tool: checkToolBaseline,
			chunks: []string{modules, strings.TrimSuffix(result, "\n")}, observed: []checkHelperProgress{{Step: checkStepModules}},
			state: "tests_failed",
		},
		{
			name: "only progress", tool: checkToolBaseline, chunks: []string{modules},
			observed: []checkHelperProgress{{Step: checkStepModules}}, err: "not a JSON object",
		},
		{
			name: "progress after the result", tool: checkToolBaseline, chunks: []string{result, modules},
			err: "trailing data after the record",
		},
		{
			name: "progress in place of the result", tool: checkToolBaseline,
			chunks: []string{strings.TrimSuffix(modules, "\n")}, err: "progress in place of its result",
		},
		{
			name: "progress beside the result", tool: checkToolBaseline,
			chunks: []string{`{"progress":{"step":"modules"},"baseline":{"state":"passed","message":"ok"}}` + "\n"},
			err:    "progress in place of its result",
		},
		{
			name: "progress from a check that reports none", tool: checkToolProject, chunks: []string{modules, result},
			err: "a check_project helper reports no progress",
		},
		{
			name: "more failed than finished packages", tool: checkToolBaseline,
			chunks: []string{`{"progress":{"step":"tests","packages":{"finished":1,"failed":2}}}` + "\n", result},
			err:    "valid package counts",
		},
		{
			name: "zero finished has no package", tool: checkToolBaseline,
			chunks:   []string{`{"progress":{"step":"tests","packages":{"finished":0,"failed":0}}}` + "\n", result},
			observed: []checkHelperProgress{{Step: checkStepTests, Packages: &goTestProgress{}}},
			state:    "tests_failed",
		},
		{
			name: "missing package for a nonzero count", tool: checkToolBaseline,
			chunks: []string{`{"progress":{"step":"tests","packages":{"finished":1,"failed":0}}}` + "\n", result},
			err:    "lacks a named completed package",
		},
		{
			name: "named package before any finished", tool: checkToolBaseline,
			chunks: []string{`{"progress":{"step":"tests","packages":{"finished":0,"failed":0,` +
				`"last_completed":{"package":"example.com/store","action":"pass"}}}}` + "\n", result},
			err: "reports a package before any finished",
		},
		{
			name: "empty package name", tool: checkToolBaseline,
			chunks: []string{`{"progress":{"step":"tests","packages":{"finished":1,"failed":0,` +
				`"last_completed":{"package":"","action":"skip"}}}}` + "\n", result},
			err: "lacks a named completed package",
		},
		{
			name: "a start is not a completed package", tool: checkToolBaseline,
			chunks: []string{`{"progress":{"step":"tests","packages":{"finished":1,"failed":0,` +
				`"last_completed":{"package":"example.com/store","action":"start"}}}}` + "\n", result},
			err: "needs a terminal package action",
		},
		{
			name: "latest package failed with no failure counted", tool: checkToolBaseline,
			chunks: []string{`{"progress":{"step":"tests","packages":{"finished":1,"failed":0,` +
				`"last_completed":{"package":"example.com/store","action":"fail"}}}}` + "\n", result},
			err: "disagrees with the package counts",
		},
		{
			name: "latest package skipped when every finished package failed", tool: checkToolBaseline,
			chunks: []string{`{"progress":{"step":"tests","packages":{"finished":2,"failed":2,` +
				`"last_completed":{"package":"example.com/store","action":"skip"}}}}` + "\n", result},
			err: "disagrees with the package counts",
		},
		{
			name: "the source step, which only serve records", tool: checkToolBaseline,
			chunks: []string{`{"progress":{"step":"source"}}` + "\n", result}, err: `unknown check progress step "source"`,
		},
		{
			name: "counts on the download step", tool: checkToolBaseline,
			chunks: []string{`{"progress":{"step":"modules","packages":{"finished":0,"failed":0}}}` + "\n", result},
			err:    "carries package counts",
		},
		{
			name: "an unreadable manifest without a line", tool: checkToolModuleFloors,
			chunks: []string{`{"module_floors":{"state":"unreadable_manifest"}}` + "\n"},
			err:    "the dependency check reported an invalid manifest line",
		},
		{
			name: "a dependency pass with a manifest line", tool: checkToolModuleFloors,
			chunks: []string{`{"module_floors":{"state":"passed","manifest_line":6}}` + "\n"},
			err:    "the dependency check reported an invalid manifest line",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var observed []checkHelperProgress
			stream := &checkHelperStream{tool: tc.tool, observe: func(p checkHelperProgress) { observed = append(observed, p) }}
			for _, chunk := range tc.chunks {
				n, err := stream.Write([]byte(chunk))
				require.NoError(t, err)
				assert.Equal(t, len(chunk), n)
			}
			assert.Equal(t, tc.observed, observed)
			output, progressErr := stream.output()
			r, err := decodeCheckHelperResult(output, tc.tool)
			err = errors.Join(progressErr, err)
			if tc.err != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.err)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, r.Baseline)
			assert.Equal(t, tc.state, r.Baseline.State)
		})
	}
}

// TestCheckProgressReporter drives the helper's reporter on a fake clock: a
// step goes out at once, the first package too, later results wait for the
// interval, the latest result still goes out after a burst, and nothing
// follows the result or a failed write.
func TestCheckProgressReporter(t *testing.T) {
	line := func(progress goTestProgress) string {
		raw, err := json.Marshal(checkHelperResult{Progress: &checkHelperProgress{
			Step: checkStepTests, Packages: &progress,
		}})
		require.NoError(t, err)
		return string(raw)
	}
	first := goTestProgress{Finished: 1, LastCompleted: &goTestPackageResult{Package: "example.com/a", Action: "pass"}}
	second := goTestProgress{Finished: 2, LastCompleted: &goTestPackageResult{Package: "example.com/b", Action: "skip"}}
	third := goTestProgress{
		Finished: 3, Failed: 1, LastCompleted: &goTestPackageResult{Package: "example.com/c", Action: "fail"},
	}
	result := `{"baseline":{"state":"passed","message":"ok"}}` + "\n"
	t.Run("burst then quiet", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			out := &progressRecorder{}
			r := newCheckProgressReporter(out, checkProgressInterval)
			defer r.close()
			r.step(checkStepModules)
			r.step(checkStepTests)
			r.packages(first)
			r.packages(second)
			r.packages(third)
			assert.Equal(t, []string{
				`{"progress":{"step":"modules"}}`, line(goTestProgress{}), line(first),
			}, out.lines())
			time.Sleep(checkProgressInterval - time.Nanosecond)
			synctest.Wait()
			assert.Len(t, out.lines(), 3, "counts wait for the interval")
			time.Sleep(time.Nanosecond)
			synctest.Wait()
			require.NoError(t, r.finish([]byte(result)))
			assert.Equal(t, []string{
				`{"progress":{"step":"modules"}}`, line(goTestProgress{}), line(first), line(third), strings.TrimSuffix(result, "\n"),
			}, out.lines(), "the latest package and counts go out together before the result")
		})
	})
	t.Run("the result ends progress", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			out := &progressRecorder{}
			r := newCheckProgressReporter(out, checkProgressInterval)
			r.step(checkStepTests)
			r.packages(first)
			r.packages(second)
			require.NoError(t, r.finish([]byte(result)))
			r.packages(third)
			r.step(checkStepModules)
			time.Sleep(2 * checkProgressInterval)
			synctest.Wait()
			assert.Equal(t, []string{line(goTestProgress{}), line(first), strings.TrimSuffix(result, "\n")}, out.lines())
		})
	})
	t.Run("a failed write stops progress", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			out := &progressRecorder{err: errors.New("serve is gone")}
			r := newCheckProgressReporter(out, checkProgressInterval)
			r.step(checkStepTests)
			out.mu.Lock()
			out.err = nil
			out.mu.Unlock()
			r.packages(first)
			time.Sleep(2 * checkProgressInterval)
			synctest.Wait()
			assert.Empty(t, out.lines())
			require.NoError(t, r.finish([]byte(result)), "the result is still written")
			assert.Equal(t, []string{strings.TrimSuffix(result, "\n")}, out.lines())
		})
	})
}

// TestObserveCheckProgress checks that progress describes only the operation
// it belongs to and ends with it.
func TestObserveCheckProgress(t *testing.T) {
	c := &ControlPlane{}
	tests := checkHelperProgress{Step: checkStepTests, Packages: &goTestProgress{Finished: 4}}
	c.observeCheckProgress("a", tests)
	assert.Nil(t, c.runningCheck.Load(), "no progress before the check is accepted")
	assert.False(t, c.canStopRepositoryCheck("a"))

	c.activeAdoptionBaseline, c.stopActiveCheck = "a", func(error) {}
	c.beginRunningCheck("a", checkStepSource)
	assert.True(t, c.canStopRepositoryCheck("a"))
	preparing, ok := c.runningCheckProgress(c.runningCheck.Load(), "a").AsPreparing()
	require.True(t, ok)
	assert.EqualValues(t, checkStepSource, preparing.Step)

	c.observeCheckProgress("b", tests)
	_, ok = c.runningCheckProgress(c.runningCheck.Load(), "a").AsPreparing()
	assert.True(t, ok, "another operation's progress changed this one")
	c.observeCheckProgress("a", tests)
	counted, ok := c.runningCheckProgress(c.runningCheck.Load(), "a").AsTesting()
	require.True(t, ok)
	assert.Equal(t, 4, counted.Finished)
	_, ok = c.runningCheckProgress(c.runningCheck.Load(), "b").AsUnobserved()
	assert.True(t, ok, "another operation is not followed")

	c.endRunningCheck("b")
	_, ok = c.runningCheckProgress(c.runningCheck.Load(), "a").AsTesting()
	assert.True(t, ok, "ending another operation keeps this one")
	c.endRunningCheck("a")
	c.observeCheckProgress("a", tests)
	assert.Nil(t, c.runningCheck.Load(), "progress after the outcome is dropped")
	_, ok = c.runningCheckProgress(c.runningCheck.Load(), "a").AsUnobserved()
	assert.True(t, ok)
}

// TestCheckSaveFailure names a full disk or quota, which freeing space fixes,
// apart from any other failure to save a check's result.
func TestCheckSaveFailure(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want genhighbay.RepositoryCheckSaveFailure
	}{
		{err: &fs.PathError{Op: "write", Path: "adoption.json", Err: unix.ENOSPC}, want: "no_space"},
		{err: fmt.Errorf("save the repository setup: %w", unix.EDQUOT), want: "no_space"},
		{err: &fs.PathError{Op: "open", Path: "adoption.json", Err: unix.EISDIR}, want: "storage"},
	} {
		assert.Equal(t, tc.want, checkSaveFailure(tc.err), tc.err.Error())
	}
}

// TestRunningRepairProgress keeps the original test run separate from the
// candidate and from the first-use check. Saved evidence ends live progress.
func TestRunningRepairProgress(t *testing.T) {
	const repairID = "repair"
	candidate := newRunningRepairCheck("candidate")
	proof := newRunningRepairCheck("original")
	c := &ControlPlane{repositoryWork: &repositoryWorkTask{id: repairID, repairCheck: candidate}}
	c.activeAdoptionBaseline, c.stopActiveCheck = "baseline", func(error) {}
	c.beginRunningCheck("baseline", checkStepSource)
	repair := testRepairRecord{ID: repairID, State: "checking", Candidate: &genhighbay.RepairCandidate{
		CandidateCheck: &genhighbay.RepairCheck{OpID: "candidate", State: "running"},
	}}
	candidate.observe(checkHelperProgress{Step: checkStepTests, Packages: &goTestProgress{
		Finished: 4, LastCompleted: &goTestPackageResult{Package: "example.com/shop/candidate", Action: "pass"},
	}})
	running := c.runningRepairProgress(repair)
	require.NotNil(t, running)
	tests, ok := running.Progress.AsTesting()
	require.True(t, ok)
	assert.Equal(t, 4, tests.Finished)
	assert.Equal(t, &genhighbay.GoTestPackageResult{Package: "example.com/shop/candidate", Result: "passed"}, running.LastCompleted)

	repair.Candidate.CandidateCheck.State = "passed"
	repair.Candidate.OriginalTestProof = &genhighbay.RepairCheck{OpID: "original", State: "running"}
	assert.Nil(t, c.runningRepairProgress(repair), "outdated candidate output cannot describe the original tests")
	c.repositoryWork.repairCheck = proof
	candidate.observe(checkHelperProgress{Step: checkStepTests, Packages: &goTestProgress{Finished: 9}})
	running = c.runningRepairProgress(repair)
	require.NotNil(t, running)
	assert.Equal(t, "original", running.OpID)
	preparing, ok := running.Progress.AsPreparing()
	require.True(t, ok)
	assert.EqualValues(t, checkStepSource, preparing.Step)
	assert.Nil(t, running.LastCompleted)
	proof.observe(checkHelperProgress{Step: checkStepTests, Packages: &goTestProgress{
		Finished: 1, Failed: 1, LastCompleted: &goTestPackageResult{Package: "example.com/shop/original", Action: "fail"},
	}})
	running = c.runningRepairProgress(repair)
	require.NotNil(t, running)
	assert.Equal(t, "original", running.OpID)
	tests, ok = running.Progress.AsTesting()
	require.True(t, ok)
	assert.Equal(t, &genhighbay.GoTestPackages{Finished: 1, Failed: 1}, tests)
	assert.Equal(t, &genhighbay.GoTestPackageResult{Package: "example.com/shop/original", Result: "failed"}, running.LastCompleted)
	proof.reportUnsaved(unix.ENOSPC)
	running = c.runningRepairProgress(repair)
	require.NotNil(t, running)
	assert.Equal(t, genhighbay.RepositoryCheckProgressKindUnsaved, running.Progress.Kind())
	assert.Nil(t, running.LastCompleted)
	_, ok = c.runningCheckProgress(c.runningCheck.Load(), "baseline").AsPreparing()
	assert.True(t, ok, "the first-use check remains independent")

	repair.State = "ready_for_approval"
	assert.Nil(t, c.runningRepairProgress(repair))
}

// Write keeps one record per line, or fails without keeping anything.
func (p *progressRecorder) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return 0, p.err
	}
	p.records = append(p.records, strings.TrimSuffix(string(b), "\n"))
	return len(b), nil
}

// lines returns the records written so far.
func (p *progressRecorder) lines() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.records...)
}
