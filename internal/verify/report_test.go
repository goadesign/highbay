package verify

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"goa.design/goa-ai/eval"

	"github.com/goadesign/highbay/verify/candidate"
)

// TestPinnedArtifactEvidenceSatisfiesTheBinding checks the contract between
// an evaluator suite and the verifier: evidence produced by
// candidate.Artifact.Evidence under each binary's bound name is what Assemble
// and Approve accept, and evidence under any other name is not.
func TestPinnedArtifactEvidenceSatisfiesTheBinding(t *testing.T) {
	store := filepath.Join(t.TempDir(), "store")
	t.Cleanup(func() { require.NoError(t, candidate.RemoveStore(store)) })
	pinned := map[string]candidate.Artifact{}
	for name, content := range map[string]string{"orders": "orders binary", "worker": "worker binary"} {
		src := filepath.Join(t.TempDir(), name)
		require.NoError(t, os.WriteFile(src, []byte(content), 0o700))
		a, err := candidate.Pin(store, src)
		require.NoError(t, err)
		pinned[name] = a
	}
	binding := testBinding()
	binding.Artifacts = map[string]string{"orders": pinned["orders"].Digest(), "worker": pinned["worker"].Digest()}
	run := func(evidence ...eval.Artifact) []eval.ScenarioReport {
		var reports []eval.ScenarioReport
		for _, id := range []string{"a", "b", "h"} {
			res := &eval.Result{Checks: []eval.Check{{Name: "check", Passed: true}}, Artifacts: evidence}
			reports = append(reports, eval.ScenarioReport{ID: id, StartedAt: time.Now(), Result: res, Passed: true})
		}
		return reports
	}

	t.Run("bound names", func(t *testing.T) {
		evidence := eval.Report{SuiteID: "orders_acceptance", Scenarios: run(pinned["orders"].Evidence("orders"), pinned["worker"].Evidence("worker"))}
		report, err := Assemble(binding, testSuite(), evidence, 0)
		require.NoError(t, err)
		assert.True(t, report.Passed)
		assert.NoError(t, Approve(binding, report))
	})
	t.Run("unbound name", func(t *testing.T) {
		evidence := eval.Report{SuiteID: "orders_acceptance", Scenarios: run(pinned["orders"].Evidence("orders"), pinned["worker"].Evidence("orders-worker"))}
		report, err := Assemble(binding, testSuite(), evidence, 0)
		require.NoError(t, err)
		assert.False(t, report.Passed)
	})
}

func TestAssembleAccountsForEveryDeclaredScenario(t *testing.T) {
	both := testBinding().Artifacts
	ok := scenario("a", true, both)
	cases := []struct {
		name      string
		scenarios []eval.ScenarioReport
		suiteErr  string
		want      []Outcome
		counts    Counts
		passed    bool
	}{
		{"all passed", []eval.ScenarioReport{ok, scenario("b", true, both), scenario("h", true, both)}, "",
			[]Outcome{OutcomePassed, OutcomePassed, OutcomePassed}, Counts{Required: 3, Passed: 3}, true},
		{"missing scenario is not run, never passed", []eval.ScenarioReport{ok, scenario("h", true, both)}, "",
			[]Outcome{OutcomePassed, OutcomeNotRun, OutcomePassed}, Counts{Required: 3, Passed: 2, NotRun: 1}, false},
		{"failed check", []eval.ScenarioReport{ok, scenario("b", false, both), scenario("h", true, both)}, "",
			[]Outcome{OutcomePassed, OutcomeFailed, OutcomePassed}, Counts{Required: 3, Passed: 2, Failed: 1}, false},
		{"environment error", []eval.ScenarioReport{ok, {ID: "b", StartedAt: time.Now(), Error: "temporal never listened"}, scenario("h", true, both)}, "",
			[]Outcome{OutcomePassed, OutcomeHarnessError, OutcomePassed}, Counts{Required: 3, Passed: 2, HarnessError: 1}, false},
		{"canceled before start", []eval.ScenarioReport{ok, {ID: "b"}, scenario("h", true, both)}, "",
			[]Outcome{OutcomePassed, OutcomeNotRun, OutcomePassed}, Counts{Required: 3, Passed: 2, NotRun: 1}, false},
		{"passed against a different binary", []eval.ScenarioReport{ok, scenario("b", true, map[string]string{"orders": "other", "worker": "d2"}), scenario("h", true, both)}, "",
			[]Outcome{OutcomePassed, OutcomeHarnessError, OutcomePassed}, Counts{Required: 3, Passed: 2, HarnessError: 1}, false},
		{"passed reporting only one of two bound binaries", []eval.ScenarioReport{ok, scenario("b", true, map[string]string{"orders": "d1"}), scenario("h", true, both)}, "",
			[]Outcome{OutcomePassed, OutcomeHarnessError, OutcomePassed}, Counts{Required: 3, Passed: 2, HarnessError: 1}, false},
		{"passed reporting an extra binary", []eval.ScenarioReport{ok, scenario("b", true, map[string]string{"orders": "d1", "worker": "d2", "extra": "d3"}), scenario("h", true, both)}, "",
			[]Outcome{OutcomePassed, OutcomeHarnessError, OutcomePassed}, Counts{Required: 3, Passed: 2, HarnessError: 1}, false},
		{"passed without reporting a binary", []eval.ScenarioReport{ok, scenario("b", true, nil), scenario("h", true, both)}, "",
			[]Outcome{OutcomePassed, OutcomeHarnessError, OutcomePassed}, Counts{Required: 3, Passed: 2, HarnessError: 1}, false},
		{"suite-level error fails an all-green run", []eval.ScenarioReport{ok, scenario("b", true, both), scenario("h", true, both)}, "judge calibration failed",
			[]Outcome{OutcomePassed, OutcomePassed, OutcomePassed}, Counts{Required: 3, Passed: 3}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, err := Assemble(testBinding(), testSuite(), eval.Report{SuiteID: "orders_acceptance", Scenarios: c.scenarios, Error: c.suiteErr}, 0)
			require.NoError(t, err)
			got := make([]Outcome, len(r.Scenarios))
			for i, s := range r.Scenarios {
				got[i] = s.Outcome
			}
			assert.Equal(t, c.want, got)
			assert.Equal(t, c.counts, r.Counts)
			assert.Equal(t, c.passed, r.Passed)
			assert.Equal(t, c.suiteErr, r.SuiteError)
			assert.Equal(t, c.scenarios, r.Evidence.Scenarios, "the original evidence is kept unchanged")
		})
	}
}

func TestAssembleRejectsMalformedInput(t *testing.T) {
	both := testBinding().Artifacts
	cases := []struct {
		name     string
		suite    Suite
		evidence []eval.ScenarioReport
	}{
		{"empty suite", Suite{ID: "orders_acceptance", Environment: "sim"}, nil},
		{"empty scenario ID", Suite{ID: "orders_acceptance", Environment: "sim", Scenarios: []Scenario{{ID: ""}}}, nil},
		{"duplicate declared ID", Suite{ID: "orders_acceptance", Environment: "sim", Scenarios: []Scenario{{ID: "a"}, {ID: "a"}}}, nil},
		{"binding names an environment the suite did not run", Suite{ID: "orders_acceptance", Environment: "staging", Scenarios: []Scenario{{ID: "a"}}}, nil},
		{"suite declares no environment", Suite{ID: "orders_acceptance", Scenarios: []Scenario{{ID: "a"}}}, nil},
		{"duplicate result ID", testSuite(), []eval.ScenarioReport{scenario("a", true, both), scenario("a", false, both)}},
		{"undeclared result ID", testSuite(), []eval.ScenarioReport{scenario("zzz", true, both)}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Assemble(testBinding(), c.suite, eval.Report{SuiteID: "orders_acceptance", Scenarios: c.evidence}, 0)
			assert.Error(t, err)
		})
	}
}

// TestReasonNamesTheFirstArtifactDifference checks each of checkArtifacts' five
// checks: the scenario's Reason names the binary and what differs, and keeps
// the scenario's own checks readable. A record failing several checks gives
// the same sentence on every assembly.
func TestReasonNamesTheFirstArtifactDifference(t *testing.T) {
	const (
		start = "The test program's record of the binaries it ran does not match what Highbay built ("
		end   = "), so no check of this scenario counts."
	)
	orders := eval.Artifact{Name: "candidate:orders", URI: "sha256:d1"}
	worker := eval.Artifact{Name: "candidate:worker", URI: "sha256:d2"}
	extra := eval.Artifact{Name: "candidate:extra", URI: "sha256:d3"}
	cases := []struct {
		name       string
		artifacts  []eval.Artifact
		difference string
	}{
		{
			name:       "digest unreadable",
			artifacts:  []eval.Artifact{orders, worker, {Name: "candidate:extra", URI: "md5:d3"}},
			difference: `it recorded "extra" without a SHA-256 digest`,
		},
		{
			name:       "reported twice",
			artifacts:  []eval.Artifact{orders, worker, extra, extra},
			difference: `it recorded "extra" more than once`,
		},
		{
			name:       "missing",
			artifacts:  []eval.Artifact{orders},
			difference: `it did not record running "worker"`,
		},
		{
			name:       "digest mismatch",
			artifacts:  []eval.Artifact{orders, {Name: "candidate:worker", URI: "sha256:other"}},
			difference: `the "worker" it recorded is not the one Highbay built`,
		},
		{
			name:       "undeclared",
			artifacts:  []eval.Artifact{orders, worker, extra},
			difference: `it recorded running "extra", which Highbay did not build`,
		},
		{
			name:       "nothing recorded names the first bound binary",
			artifacts:  nil,
			difference: `it did not record running "orders"`,
		},
		{
			name:       "missing comes before a mismatch and an undeclared binary",
			artifacts:  []eval.Artifact{extra, {Name: "candidate:orders", URI: "sha256:other"}},
			difference: `it did not record running "worker"`,
		},
		{
			name: "two mismatches name the first bound binary",
			artifacts: []eval.Artifact{
				{Name: "candidate:worker", URI: "sha256:other"}, {Name: "candidate:orders", URI: "sha256:other"},
			},
			difference: `the "orders" it recorded is not the one Highbay built`,
		},
		{
			name:       "an unreadable digest comes before an earlier duplicate",
			artifacts:  []eval.Artifact{orders, orders, {Name: "candidate:extra", URI: "md5:d3"}},
			difference: `it recorded "extra" without a SHA-256 digest`,
		},
		{
			name: "two undeclared binaries name the first by name",
			artifacts: []eval.Artifact{
				orders, worker,
				{Name: "candidate:zeta", URI: "sha256:d3"}, {Name: "candidate:alpha", URI: "sha256:d4"},
			},
			difference: `it recorded running "alpha", which Highbay did not build`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			evidence := eval.Report{SuiteID: "orders_acceptance", Scenarios: []eval.ScenarioReport{
				scenario("a", true, testBinding().Artifacts),
				{ID: "b", StartedAt: time.Now(), Passed: true, Result: &eval.Result{
					Checks: []eval.Check{{Name: "check", Passed: true}}, Artifacts: c.artifacts,
				}},
				scenario("h", true, testBinding().Artifacts),
			}}
			// Map order differs between assemblies; the outcome must not.
			for range 32 {
				r, err := Assemble(testBinding(), testSuite(), evidence, 0)
				require.NoError(t, err)
				assert.Equal(t, OutcomeHarnessError, r.Scenarios[1].Outcome)
				assert.Equal(t, start+c.difference+end, r.Scenarios[1].Reason())
				assert.Equal(t, []eval.Check{{Name: "check", Passed: true}}, r.Scenarios[1].Checks())
				assert.Empty(t, r.Evidence.Scenarios[1].Error, "the suite's own report is kept unchanged")
			}
		})
	}
}

// TestScenarioKeepsTheSuitesOwnErrorAndChecks checks what a reader of a
// scenario gets verbatim: the error the suite reported, even when the
// scenario's record of binaries would also fail the artifact check, and every
// check with its diagnostic. A scenario the suite never reported has neither.
func TestScenarioKeepsTheSuitesOwnErrorAndChecks(t *testing.T) {
	both := testBinding().Artifacts
	failing := []eval.Check{{Name: "refund_total", Passed: false, Diagnostic: "refund was 12, want 10"}}
	cases := []struct {
		name      string
		scenarios []eval.ScenarioReport
		outcome   Outcome
		reason    string
		checks    []eval.Check
	}{
		{
			name:    "not reported",
			outcome: OutcomeNotRun,
		},
		{
			name:      "environment error without a result",
			scenarios: []eval.ScenarioReport{{ID: "b", StartedAt: time.Now(), Error: "temporal never listened"}},
			outcome:   OutcomeHarnessError,
			reason:    "temporal never listened",
		},
		{
			name: "environment error with a result whose binaries do not match",
			scenarios: []eval.ScenarioReport{{ID: "b", StartedAt: time.Now(), Error: "temporal never listened",
				Result: &eval.Result{Checks: failing, Artifacts: []eval.Artifact{{Name: "candidate:orders", URI: "sha256:other"}}}}},
			outcome: OutcomeHarnessError,
			reason:  "temporal never listened",
			checks:  failing,
		},
		{
			name: "failed check with matching binaries",
			scenarios: []eval.ScenarioReport{{ID: "b", StartedAt: time.Now(), Result: &eval.Result{Checks: failing, Artifacts: []eval.Artifact{
				{Name: "candidate:orders", URI: "sha256:d1"}, {Name: "candidate:worker", URI: "sha256:d2"},
			}}}},
			outcome: OutcomeFailed,
			checks:  failing,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, err := Assemble(testBinding(), testSuite(), eval.Report{SuiteID: "orders_acceptance",
				Scenarios: append(c.scenarios, scenario("a", true, both), scenario("h", true, both))}, 0)
			require.NoError(t, err)
			got := r.Scenarios[1]
			assert.Equal(t, "b", got.ID)
			assert.Equal(t, c.outcome, got.Outcome)
			assert.Equal(t, c.reason, got.Reason())
			assert.Equal(t, c.checks, got.Checks())
		})
	}
}

func TestApproveRefusesAStaleOrInconsistentReport(t *testing.T) {
	both := testBinding().Artifacts
	r, err := Assemble(testBinding(), testSuite(), eval.Report{SuiteID: "orders_acceptance", Scenarios: []eval.ScenarioReport{
		scenario("a", true, both), scenario("b", true, both), scenario("h", true, both),
	}}, 0)
	require.NoError(t, err)
	require.NoError(t, Approve(testBinding(), r))
	mismatchedEnvironment := testBinding()
	mismatchedEnvironment.Environment = "service-test"
	assert.ErrorContains(t, Approve(mismatchedEnvironment, r), `environment (report "sim", required "service-test")`)

	changes := map[string]func(*Binding){
		"commit":      func(b *Binding) { b.CandidateCommit = "def" },
		"request":     func(b *Binding) { b.RequestRevision = "rev-2" },
		"suite":       func(b *Binding) { b.SuiteCommit = "suite-2" },
		"binary":      func(b *Binding) { b.Artifacts = map[string]string{"orders": "rebuilt", "worker": "d2"} },
		"environment": func(b *Binding) { b.Environment = "staging" },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			current := testBinding()
			change(&current)
			assert.ErrorIs(t, Approve(current, r), ErrStaleReport)
		})
	}

	failing, err := Assemble(testBinding(), testSuite(), eval.Report{SuiteID: "orders_acceptance", Scenarios: []eval.ScenarioReport{
		scenario("a", true, both), scenario("b", false, both), scenario("h", true, both),
	}}, 0)
	require.NoError(t, err)
	t.Run("forged verdict with a recomputed digest", func(t *testing.T) {
		forged := failing
		forged.Passed = true
		forged.Counts = Counts{Required: 3, Passed: 3}
		forged.Scenarios = append([]ScenarioResult(nil), failing.Scenarios...)
		forged.Scenarios[1].Outcome = OutcomePassed
		digest, err := forged.computeDigest()
		require.NoError(t, err)
		forged.Digest = digest
		assert.ErrorIs(t, Approve(testBinding(), forged), ErrStaleReport)
	})
	t.Run("suite exited without running cleanly", func(t *testing.T) {
		crashed, err := Assemble(testBinding(), testSuite(), eval.Report{SuiteID: "orders_acceptance", Scenarios: []eval.ScenarioReport{
			scenario("a", true, both), scenario("b", true, both), scenario("h", true, both),
		}}, 2)
		require.NoError(t, err)
		assert.False(t, crashed.Passed)
		assert.ErrorIs(t, Approve(testBinding(), crashed), ErrStaleReport)
	})
	t.Run("contradicted verdict with the original digest kept", func(t *testing.T) {
		contradicted := failing
		contradicted.Passed = true
		contradicted.Counts = Counts{Required: 3, Passed: 3}
		assert.ErrorIs(t, Approve(testBinding(), contradicted), ErrStaleReport)
	})
	t.Run("failed report", func(t *testing.T) {
		assert.ErrorIs(t, Approve(testBinding(), failing), ErrStaleReport)
	})
}

func TestDecodeReportReadsExactlyOneSavedReport(t *testing.T) {
	both := testBinding().Artifacts
	r, err := Assemble(testBinding(), testSuite(), eval.Report{SuiteID: "orders_acceptance", Scenarios: []eval.ScenarioReport{
		scenario("a", true, both), scenario("b", true, both), scenario("h", true, both),
	}}, 0)
	require.NoError(t, err)
	dir := t.TempDir()
	require.NoError(t, writeReport(dir, r))
	saved, err := os.ReadFile(filepath.Join(dir, r.Digest+".json"))
	require.NoError(t, err)

	decoded, err := DecodeReport(bytes.NewReader(saved))
	require.NoError(t, err)
	assert.Equal(t, r.Digest, decoded.Digest)
	require.NoError(t, Approve(testBinding(), decoded), "a saved report still approves after decoding")

	var withExtra map[string]any
	require.NoError(t, json.Unmarshal(saved, &withExtra))
	withExtra["approved"] = true
	extra, err := json.Marshal(withExtra)
	require.NoError(t, err)

	t.Run("unknown field ignored", func(t *testing.T) {
		// A report is written only by the verifier into the run directory,
		// so a field a later build removed must not make it unreadable.
		got, err := DecodeReport(bytes.NewReader(extra))
		require.NoError(t, err)
		assert.Equal(t, r.Digest, got.Digest)
	})

	cases := map[string][]byte{
		"trailing value": append(append([]byte{}, saved...), []byte(`{}`)...),
		"empty input":    nil,
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := DecodeReport(bytes.NewReader(in))
			assert.Error(t, err)
		})
	}
}

// testBinding returns a binding for two candidate binaries.
func testBinding() Binding {
	return Binding{
		CandidateCommit: "abc", RequestRevision: "rev-1", SuiteID: "orders_acceptance", SuiteCommit: "suite-1",
		Artifacts: map[string]string{"orders": "d1", "worker": "d2"}, Environment: "sim",
	}
}

// testSuite declares three scenarios.
func testSuite() Suite {
	return Suite{ID: "orders_acceptance", Environment: "sim", Scenarios: []Scenario{{ID: "a"}, {ID: "b"}, {ID: "h"}}}
}

// scenario builds a started scenario report that reports executing the given
// binaries (name to digest).
func scenario(id string, passed bool, binaries map[string]string) eval.ScenarioReport {
	res := &eval.Result{Checks: []eval.Check{{Name: "check", Passed: passed}}}
	for name, digest := range binaries {
		res.Artifacts = append(res.Artifacts, eval.Artifact{Name: "candidate:" + name, URI: "sha256:" + digest})
	}
	return eval.ScenarioReport{ID: id, StartedAt: time.Now(), Result: res, Passed: passed}
}
