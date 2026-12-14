// These tests bind real preparation failures to the control-plane error recorder.
package controlplane

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/goadesign/highbay/internal/shquote"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/verify/candidate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// TestModuleDownloadKeepsDiagnosticsOutOfSpans records actual standalone and
// written-suite StageErrors. Private evidence remains; events keep only the
// fixed operation, process status and private filename.
func TestModuleDownloadKeepsDiagnosticsOutOfSpans(t *testing.T) {
	const user = "FAKE_PROXY_USER_302"
	const path = "FAKE_PROXY_PATH_302"
	const flag = "-FAKE_INVALID_GOFLAGS_302"
	for _, target := range []string{"standalone", "written"} {
		for _, problem := range []string{"proxy", "flags"} {
			t.Run(target+"/"+problem, func(t *testing.T) {
				repo, workspace := productionBuildProject(t, ".", reviewEval)
				writeBuildDesignFixture(t, workspace, "main.go", "package main\nfunc main() {}\n")
				writeBuildDesignFixture(t, workspace, "go.mod", "module example.com/shop\ngo 1.27.3\nrequire example.invalid/missing v1.0.0\n")
				writeBuildDesignFixture(t, workspace, "eval/go.mod", "module example.com/shop/eval\ngo 1.27.3\nrequire example.invalid/missing v1.0.0\n")
				commit := commitAllForLayoutTest(t, repo)
				fake := t.TempDir()
				goroot, cache := filepath.Join(fake, "goroot"), filepath.Join(fake, "cache")
				require.NoError(t, os.MkdirAll(filepath.Join(goroot, "bin"), 0o700))
				require.NoError(t, os.Mkdir(cache, 0o700))
				proxy := "http://" + user + ":fake-password@proxy.example.invalid/" + path
				flags := ""
				diagnostic := "go: refusing to pass credentials to insecure URL: " + proxy + "/example.invalid/missing/@v/v1.0.0.mod"
				if problem == "flags" {
					flags = flag
					diagnostic = "go: parsing $GOFLAGS: unknown flag " + flag
				}
				module, label, summary := "candidate", "candidate", "The candidate did not build."
				tests := verify.TestsEvaluator
				wantStage := verify.StageBuild
				if target == "written" {
					module, label, summary = "eval", "suite", "The evaluator suite did not build."
					tests = verify.TestsWritten
					wantStage = verify.StageCompile
				}
				script := "#!/bin/sh\nset -eu\ncase \"$1\" in\nenv) [ \"$*\" = 'env GOROOT GOMODCACHE' ]; printf '%s\\n%s\\n' " + shquote.Quote(goroot) + " " + shquote.Quote(cache) + ";;\n" +
					"build) [ \"$GOPROXY\" = off ]; [ \"$GOFLAGS\" = " + shquote.Quote("-mod=readonly "+candidate.CompileGOFLAGS) + " ]; out=''; while [ \"$#\" -gt 0 ]; do if [ \"$1\" = -o ]; then shift; out=$1; fi; shift; done; printf 'placeholder, never executed' > \"$out\" ;;\n" +
					"mod) [ \"$*\" = 'mod download' ]; [ \"$GOWORK\" = off ]; " +
					"if [ \"${PWD##*/}\" != " + shquote.Quote(module) + " ]; then exit 0; fi; printf '%s\\n' " + shquote.Quote(diagnostic) + "; printf '%s\\n' " + shquote.Quote(diagnostic) + " >&2; exit 7 ;;\n*) exit 9 ;;\nesac\n"
				require.NoError(t, os.WriteFile(filepath.Join(goroot, "bin", "go"), []byte(script), 0o700))
				t.Setenv("PATH", filepath.Join(goroot, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
				t.Setenv("GOPROXY", proxy)
				t.Setenv("GOFLAGS", flags)
				work := filepath.Join(t.TempDir(), "run")
				_, err := verify.Prepare(t.Context(), verify.Plan{CandidateRepo: repo, CandidateCommit: commit, CandidateModule: ".", Binaries: map[string]string{"app": "."},
					SuiteRepo: repo, SuiteCommit: commit, SuiteModule: "eval", SuiteCommand: ".", Tests: tests, WorkDir: work}, t.TempDir())
				var stage *verify.StageError
				require.ErrorAs(t, err, &stage)
				assert.Equal(t, wantStage, stage.Stage)
				assert.Equal(t, summary, stage.Summary)
				private := filepath.Join(work, "evidence", "go-mod-download-"+label+".stderr")
				assert.ErrorContains(t, err, "diagnostic output is private in "+private)
				data, readErr := os.ReadFile(private)
				require.NoError(t, readErr)
				assert.Equal(t, diagnostic+"\n", string(data))
				exporter := tracetest.NewInMemoryExporter()
				provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
				t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
				_, span := provider.Tracer("test").Start(t.Context(), "highbay.controlplane.prepare_verification")
				wrapped := fmt.Errorf("prepare verification: %w", err)
				assert.ErrorIs(t, recordBuildError(span, wrapped, "prepare verification"), err)
				span.End()
				for _, marker := range []string{user, path, flag} {
					assert.NotContains(t, wrapped.Error(), marker)
				}
				spans := exporter.GetSpans()
				require.Len(t, spans, 1)
				assert.Equal(t, codes.Error, spans[0].Status.Code)
				require.NotEmpty(t, spans[0].Events)
				for _, attribute := range spans[0].Attributes {
					for _, marker := range []string{user, path, flag} {
						assert.NotContains(t, attribute.Value.Emit(), marker)
					}
				}
				for _, event := range spans[0].Events {
					for _, attribute := range event.Attributes {
						for _, marker := range []string{user, path, flag} {
							assert.NotContains(t, attribute.Value.Emit(), marker)
						}
					}
				}
			})
		}
	}
}
