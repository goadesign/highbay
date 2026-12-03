// This file verifies that explicit evaluator plans use module dependencies.
package verify

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goadesign/highbay/internal/shquote"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPrepareBuildsExplicitModulesWithGoWorkOff checks all three Go commands
// for the candidate and each evaluator source. The fake compiles no code.
func TestPrepareBuildsExplicitModulesWithGoWorkOff(t *testing.T) {
	for _, source := range []TestsSource{TestsEvaluator, TestsWritten} {
		t.Run(string(source), func(t *testing.T) {
			repo, commit := moduleVerificationFixture(t)
			outer := t.TempDir()
			const outside = "go 1.27.3\n\nuse ./absent\n"
			workspace := filepath.Join(outer, "go.work")
			require.NoError(t, os.WriteFile(workspace, []byte(outside), 0o600))
			fake := t.TempDir()
			goroot, cache, calls := filepath.Join(fake, "goroot"), filepath.Join(fake, "modcache"), filepath.Join(fake, "calls")
			require.NoError(t, os.MkdirAll(filepath.Join(goroot, "bin"), 0o700))
			require.NoError(t, os.Mkdir(cache, 0o700))
			script := "#!/bin/sh\nset -eu\n" +
				"printf '%s|%s|%s\\n' \"$GOWORK\" \"$PWD\" \"$1\" >> " + shquote.Quote(calls) + "\n" +
				"[ -f ../lib/lib.go ]\ncase \"$1\" in\n" +
				"mod) exit 0 ;;\n" +
				"env) printf '%s\\n%s\\n' " + shquote.Quote(goroot) + " " + shquote.Quote(cache) + ";;\n" +
				"build) out=''; while [ \"$#\" -gt 0 ]; do if [ \"$1\" = '-o' ]; then shift; out=$1; fi; shift; done; " +
				"[ -n \"$out\" ]; printf 'placeholder, never executed' > \"$out\" ;;\n" +
				"*) exit 2 ;;\nesac\n"
			require.NoError(t, os.WriteFile(filepath.Join(goroot, "bin", "go"), []byte(script), 0o700))
			t.Setenv("PATH", filepath.Join(goroot, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("GOWORK", workspace)
			work := filepath.Join(outer, "run")
			plan := moduleVerificationPlan(repo, commit, work)
			plan.Tests = source
			prepared, err := Prepare(t.Context(), plan, t.TempDir())
			require.NoError(t, err)
			assert.Len(t, prepared.Binding.Artifacts, 1)
			physical, err := filepath.EvalSymlinks(work)
			require.NoError(t, err)
			data, err := os.ReadFile(calls)
			require.NoError(t, err)
			var want []string
			for _, checkout := range []string{"candidate/app", "suite/eval"} {
				for _, verb := range []string{"mod", "env", "build"} {
					want = append(want, "off|"+filepath.Join(physical, checkout)+"|"+verb)
				}
			}
			assert.Equal(t, want, strings.Split(strings.TrimSpace(string(data)), "\n"))
			outsideAfter, err := os.ReadFile(workspace)
			require.NoError(t, err)
			assert.Equal(t, outside, string(outsideAfter))
		})
	}
}

// moduleVerificationFixture commits a candidate and evaluator that each use a
// module-declared sibling replacement. The workspace files point to absent
// modules, so depending on either workspace would stop preparation.
func moduleVerificationFixture(t *testing.T) (string, string) {
	t.Helper()
	repo := t.TempDir()
	const sibling = "\n\nrequire example.invalid/lib v0.0.0\n\nreplace example.invalid/lib => ../lib\n"
	const program = "package main\nimport \"example.invalid/lib\"\nfunc main() { _ = lib.Value }\n"
	const workspace = "go 1.27.3\n\nuse ./absent\n"
	files := map[string]string{
		"app/go.mod":   "module example.invalid/app\n\ngo 1.27.3" + sibling,
		"app/main.go":  program,
		"eval/go.mod":  "module example.invalid/eval\n\ngo 1.27.3" + sibling,
		"eval/main.go": program,
		"lib/go.mod":   "module example.invalid/lib\n\ngo 1.27.3\n",
		"lib/lib.go":   "package lib\nconst Value = 42\n",
		"go.work":      workspace,
		"eval/go.work": workspace,
	}
	paths := []string{"add", "--"}
	for name, content := range files {
		file := filepath.Join(repo, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o700))
		require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
		paths = append(paths, name)
	}
	git(t, repo, "init", "--quiet")
	git(t, repo, "config", "commit.gpgsign", "false")
	git(t, repo, "config", "core.hooksPath", "/dev/null")
	git(t, repo, paths...)
	git(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--quiet", "-m", "Commit module fixture")
	return repo, strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
}

// moduleVerificationPlan selects explicit packages inside the committed modules.
func moduleVerificationPlan(repo, commit, work string) Plan {
	return Plan{
		CandidateRepo: repo, CandidateCommit: commit, CandidateModule: "app", Binaries: map[string]string{"app": "."},
		SuiteRepo: repo, SuiteCommit: commit, SuiteModule: "eval", SuiteCommand: ".",
		RequestRevision: "module-proof", WorkDir: work, Tests: TestsEvaluator,
	}
}
