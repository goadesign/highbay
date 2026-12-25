// This file proves check helpers bind and reserve the current builder copy.
package controlplane

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayclient "github.com/goadesign/highbay/gen/http/highbay/client"
	genmcpclient "github.com/goadesign/highbay/gen/jsonrpc/mcp_highbay/client"
	genmcphighbay "github.com/goadesign/highbay/gen/mcp_highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	goahttp "goa.design/goa/v3/http"
	goa "goa.design/goa/v3/pkg"
)

// TestBuilderCheckUsesOnlyItsSliceCopy checks a dirty slice at the module
// root and in a nested module. The verdict belongs to the slice, and the
// object's candidate is published only after a clean check of a commit.
func TestBuilderCheckUsesOnlyItsSliceCopy(t *testing.T) {
	t.Parallel()

	for _, prefix := range []string{".", "apps/shop"} {
		t.Run(prefix, func(t *testing.T) {
			project, cp, card, assignment := builderCheckCopyFixture(t, prefix)
			daemon := newFakeCheckGo(t)
			configureBuilderCopyCheck(t, cp, daemon.checkHelper(t))

			working := assignment.WorkingFolder
			_, _, grant, err := builderSlotCopyFolder(t.Context(), project, 0)
			require.NoError(t, err)
			moduleRel, err := filepath.Rel(grant, working)
			require.NoError(t, err)
			const marker = "services/shop/builder-marker"
			writeBuildDesignFixture(t, project, "go.sum", "user sum\n")
			writeBuildDesignFixture(t, project, "go.work", "user workspace\n")
			writeWorkspaceFiles(t, working, map[string]string{marker: "builder copy\n"})
			daemon.setOnRun(func(c *checkGoCommand) (string, string, int) {
				assert.Equal(t, filepath.Join(c.source(), moduleRel), c.Dir)
				assertFileContent(t, filepath.Join(c.Dir, marker), "builder copy\n")
				assert.NoFileExists(t, filepath.Join(c.Dir, "go.work"))
				return "checked builder copy\n", "", 0
			})
			checked, err := cp.CheckProject(asCaller("alice@example.com", CallerBuilder))
			require.NoError(t, err)
			result := requireCheckCompleted(t, checked)
			assert.True(t, result.Passed, "%s", result.Message)
			assertFileContent(t, filepath.Join(project, "go.sum"), "user sum\n")
			assertFileContent(t, filepath.Join(project, "go.work"), "user workspace\n")
			assert.NoFileExists(t, filepath.Join(project, marker))
			assert.Empty(t, cp.builderCopyTurn)

			build := mustStartedBuild(t, cp, asCaller("alice@example.com", CallerUser), card.ChangeID)
			require.Len(t, build.Slices, 1)
			slice := build.Slices[0]
			assert.Equal(t, "shop", slice.ServiceKey)
			assert.Equal(t, "active", slice.State)
			require.NotNil(t, slice.LastCheckPassed)
			assert.True(t, *slice.LastCheckPassed)
			require.NotNil(t, slice.LastCheckAt)
			checkedAt, err := time.Parse(time.RFC3339Nano, *slice.LastCheckAt)
			require.NoError(t, err)
			assert.WithinDuration(t, time.Now(), checkedAt, time.Minute)
			assert.Nil(t, slice.SliceCommit, "a dirty copy has no checked commit")
		})
	}
}

// TestBuilderCopyCheckRefusesBeforeStarting preserves the builder and project
// when readiness, branch ownership or exclusive use fails.
func TestBuilderCopyCheckRefusesBeforeStarting(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"unread", "dropped", "off branch", "busy", "nested link", "missing folder"} {
		t.Run(state, func(t *testing.T) {
			project, cp, card, assignment := builderCheckCopyFixture(t, "apps/shop")
			configureBuilderCopyCheck(t, cp, testCheckHelper(t))
			writeBuildDesignFixture(t, project, "go.sum", "user sum\n")
			writeBuildDesignFixture(t, assignment.WorkingFolder, "go.sum", "builder sum\n")
			var launches atomic.Int64
			cp.checkHelper = func() *exec.Cmd {
				launches.Add(1)
				return exec.Command(filepath.Join(t.TempDir(), "must-not-start"))
			}
			want := "working_copy_busy"
			switch state {
			case "unread":
				build, found, err := cp.cards.loadOpenBuild()
				require.NoError(t, err)
				require.True(t, found)
				build.Slices[0].Read = false
				require.NoError(t, cp.cards.saveOpenBuild(build))
				want = "assignment_unread"
			case "dropped":
				build, found, err := cp.cards.loadOpenBuild()
				require.NoError(t, err)
				require.True(t, found)
				_, err = cp.DropBuild(asCaller("alice@example.com", CallerUser), &genhighbay.DropBuildPayload{
					ChangeID: card.ChangeID, StartedAt: build.StartedAt.UTC().Format(time.RFC3339Nano),
				})
				require.NoError(t, err)
				want = "no_build"
			case "off branch":
				runGitForTest(t, assignment.WorkingFolder, "switch", "--quiet", "--detach")
				want = "copy_off_branch"
			case "busy":
				cp.builderCopyTurn <- struct{}{}
				t.Cleanup(func() { <-cp.builderCopyTurn })
			case "nested link":
				parent := filepath.Dir(assignment.WorkingFolder)
				require.NoError(t, os.Rename(parent, filepath.Join(t.TempDir(), "saved-apps")))
				require.NoError(t, os.Symlink(filepath.Dir(project), parent))
				want = "unprocessable"
			case "missing folder":
				require.NoError(t, os.RemoveAll(assignment.WorkingFolder))
				want = "working_folder_missing"
			}
			ctx := asCaller("alice@example.com", CallerBuilder)
			_, err := cp.CheckProject(ctx)
			_, updateErr := cp.UpdateDependencies(ctx)
			refusals := []error{err, updateErr}
			if state == "missing folder" {
				_, generationErr := cp.GenerateCode(ctx, &genhighbay.GenerateCodePayload{})
				refusals = append(refusals, generationErr)
			}
			for i, refusal := range refusals {
				if state == "off branch" && i == 1 {
					assertRefusalSays(t, refusal, "working_copy_busy", "asked the person to review the changes")
				} else if want == "copy_off_branch" {
					var offBranch *genhighbay.CopyOffBranch
					require.ErrorAs(t, refusal, &offBranch)
					assert.Equal(t, want, offBranch.Name)
				} else {
					assertServiceError(t, refusal, want)
				}
			}
			assert.Zero(t, launches.Load())
			assertFileContent(t, filepath.Join(project, "go.sum"), "user sum\n")
			if state != "busy" {
				assert.Empty(t, cp.builderCopyTurn)
			}
		})
	}
}

// TestBuilderCopyCheckTurnCoversCleanup holds the real helper during a native command; neither another tool nor cancellation can release its builder turn.
func TestBuilderCopyCheckTurnCoversCleanup(t *testing.T) {
	t.Parallel()

	for _, canceled := range []bool{false, true} {
		t.Run(fmt.Sprintf("canceled=%t", canceled), func(t *testing.T) {
			daemon := newFakeCheckGo(t)

			_, cp, _, _ := builderCheckCopyFixture(t, ".")
			configureBuilderCopyCheck(t, cp, daemon.checkHelper(t))
			held, release := make(chan struct{}), make(chan struct{})
			releaseOnce := sync.OnceFunc(func() { close(release) })
			defer releaseOnce()
			var first atomic.Bool
			daemon.setBeforeRun(func(ctx context.Context, verb string) {
				if verb != "test" || !first.CompareAndSwap(false, true) {
					return
				}
				close(held)
				select {
				case <-release:
				case <-ctx.Done():
				}
			})
			ctx, cancel := context.WithCancel(asCaller("alice@example.com", CallerBuilder))
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := cp.CheckProject(ctx)
				done <- err
			}()
			wait, stop := context.WithTimeout(t.Context(), lifecycleWaitTimeout)
			defer stop()
			select {
			case <-held:
			case <-wait.Done():
				require.FailNow(t, "helper did not reach cleanup")
			}
			if canceled {
				cancel()
				select {
				case err := <-done:
					assert.ErrorIs(t, err, context.Canceled)
				case <-wait.Done():
					require.FailNow(t, "canceled check_project did not detach promptly")
				}
			}
			_, err := cp.UpdateDependencies(asCaller("alice@example.com", CallerBuilder))
			assertServiceError(t, err, "working_copy_busy")
			assert.Len(t, cp.builderCopyTurn, 1)
			if !canceled {
				select {
				case err := <-done:
					require.FailNowf(t, "helper returned before cleanup", "%v", err)
				default:
				}
			}
			releaseOnce()
			if !canceled {
				select {
				case err := <-done:
					assert.NoError(t, err)
				case <-wait.Done():
					require.FailNow(t, "helper did not finish cleanup")
				}
			}
			require.Eventually(t, func() bool {
				return len(cp.builderCopyTurn) == 0
			}, lifecycleWaitTimeout, 10*time.Millisecond)
		})
	}
}

// TestBuilderCopyCheckReleasesAfterLaunchFailure covers failures after the
// operation directory exists but before the helper takes ownership of it.
func TestBuilderCopyCheckReleasesAfterLaunchFailure(t *testing.T) {
	t.Parallel()
	_, cp, _, _ := builderCheckCopyFixture(t, ".")
	configureBuilderCopyCheck(t, cp, testCheckHelper(t))
	scratchRoot, err := shortCheckSystemRoot("")
	require.NoError(t, err)
	var operationDirs []os.DirEntry
	cp.checkHelper = func() *exec.Cmd {
		entries, err := os.ReadDir(cp.checkWorkDir)
		require.NoError(t, err)
		operationDirs = entries
		return exec.Command(filepath.Join(t.TempDir(), "missing-helper"))
	}
	for _, tool := range []string{checkToolProject, checkToolDependencies} {
		_, err := cp.runCheckHelper(asCaller("alice@example.com", CallerBuilder), tool)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "start the check helper")
		assert.Empty(t, cp.builderCopyTurn)
		for _, entry := range operationDirs {
			id := entry.Name()
			require.Regexp(t, opIDPattern, id)
			files, err := os.ReadDir(filepath.Join(cp.checkWorkDir, id))
			if !os.IsNotExist(err) {
				require.NoError(t, err)
				assert.Empty(t, files, "a failed launch leaves no saved evidence or staged files")
			}
			_, err = os.Lstat(filepath.Join(scratchRoot, checkScratchLeaf(id)))
			assert.ErrorIs(t, err, os.ErrNotExist, "a failed launch leaves no external execution directory")
		}
		recovered, err := RecoverCheckOperations(cp.cards.dir)
		require.NoError(t, err)
		assert.False(t, recovered.InUse, "a failed launch leaves no lock or active marker")
	}
}

// TestBuilderCopyCheckBusyHTTPMCP proves the generated HTTP error contract and
// MCP tool result preserve the busy-copy refusal before any helper starts.
func TestBuilderCopyCheckBusyHTTPMCP(t *testing.T) {
	t.Parallel()
	_, cp, _, assignment := builderCheckCopyFixture(t, ".")
	configureBuilderCopyCheck(t, cp, testCheckHelper(t))
	design, err := os.ReadFile(filepath.Join(assignment.WorkingFolder, "design", "design.go"))
	require.NoError(t, err)
	var launches atomic.Int64
	cp.checkHelper = func() *exec.Cmd {
		launches.Add(1)
		return exec.Command(filepath.Join(t.TempDir(), "must-not-start"))
	}
	cp.builderCopyTurn <- struct{}{}
	t.Cleanup(func() { <-cp.builderCopyTurn })
	handler := NewHTTPHandler(cp, workflowAuthenticator(map[string]Principal{
		"generation-token": {ID: "alice@example.com"},
	}))
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	origin, err := url.Parse(srv.URL)
	require.NoError(t, err)
	doer := generationDoer{client: srv.Client()}
	httpTransport := genhighbayclient.NewClient(origin.Scheme, origin.Host,
		doer, goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil)
	client := &genhighbay.Client{
		CheckProjectEndpoint: httpTransport.CheckProject(), UpdateDependenciesEndpoint: httpTransport.UpdateDependencies(),
		GenerateCodeEndpoint: httpTransport.GenerateCode(),
	}
	mcpTransport := genmcpclient.NewClient(origin.Scheme, origin.Host,
		doer, goahttp.RequestEncoder, goahttp.ResponseDecoder, false)
	mcpClient := &genmcphighbay.Client{ToolsCallEndpoint: mcpTransport.ToolsCall()}
	for _, tool := range []struct{ name, route string }{
		{checkToolProject, "/workspace/check"},
		{checkToolDependencies, "/workspace/dependencies"},
		{"generate_code", "/workspace/generate"},
	} {
		t.Run(tool.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, tool.route, strings.NewReader(`{}`))
			request.Header.Set("Authorization", "Bearer generation-token-builder")
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			require.Equal(t, http.StatusConflict, response.Code)
			var body goahttp.ErrorResponse
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
			assert.Equal(t, "working_copy_busy", body.Name)
			assert.Contains(t, body.Message, "call "+tool.name+" again")
			var err error
			switch tool.name {
			case checkToolProject:
				_, err = client.CheckProject(t.Context())
			case checkToolDependencies:
				_, err = client.UpdateDependencies(t.Context())
			case "generate_code":
				_, err = client.GenerateCode(t.Context(), &genhighbay.GenerateCodePayload{})
			}
			assertServiceError(t, err, "working_copy_busy")
			result, err := mcpClient.ToolsCall(t.Context(), &genmcphighbay.ToolsCallPayload{
				Name: tool.name, Arguments: json.RawMessage(`{}`),
			})
			require.NoError(t, err)
			complete, ok := result.Outcome.AsComplete()
			require.True(t, ok)
			require.NotNil(t, complete.IsError)
			assert.True(t, *complete.IsError)
			require.NotEmpty(t, complete.Content)
			require.NotNil(t, complete.Content[0].Text)
			assert.Contains(t, *complete.Content[0].Text, "call "+tool.name+" again")
		})
	}
	assert.Zero(t, launches.Load())
	assert.Len(t, cp.builderCopyTurn, 1)
	after, err := os.ReadFile(filepath.Join(assignment.WorkingFolder, "design", "design.go"))
	require.NoError(t, err)
	assert.Equal(t, design, after)
}

// TestBuilderCopyCheckSpanOutcomes preserves expected worker refusals as
// outcomes, while an actual helper launch failure remains an error span.
func TestBuilderCopyCheckSpanOutcomes(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"busy", "unread", "dropped", "off branch", "helper failed"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			exporter := tracetest.NewInMemoryExporter()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
			t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
			cp := newControlPlane(t, Options{
				WorkspaceDir: newShopModule(t, nil), TracerProvider: provider,
				CheckHelper: testCheckHelper(t), CheckTimeout: time.Minute,
			})
			working := readCheckBuilderFixture(t, cp)
			switch state {
			case "busy":
				cp.builderCopyTurn <- struct{}{}
				defer func() { <-cp.builderCopyTurn }()
			case "unread":
				cp.mu.Lock()
				build, found, err := cp.cards.loadOpenBuild()
				var saveErr error
				if err == nil && found {
					build.Slices[0].Read = false
					saveErr = cp.cards.saveOpenBuild(build)
				}
				cp.mu.Unlock()
				require.NoError(t, err)
				require.True(t, found)
				require.NoError(t, saveErr)
			case "dropped":
				build, found, err := cp.cards.loadOpenBuild()
				require.NoError(t, err)
				require.True(t, found)
				_, err = cp.DropBuild(asCaller("alice@example.com", CallerUser), &genhighbay.DropBuildPayload{
					ChangeID: build.ChangeID, StartedAt: build.StartedAt.UTC().Format(time.RFC3339Nano),
				})
				require.NoError(t, err)
			case "off branch":
				runGitForTest(t, working, "switch", "--quiet", "--detach")
			case "helper failed":
				cp.checkHelper = func() *exec.Cmd { return exec.Command(filepath.Join(t.TempDir(), "missing-helper")) }
			}
			_, checkErr := cp.CheckProject(asCaller("alice@example.com", CallerBuilder))
			_, updateErr := cp.UpdateDependencies(asCaller("alice@example.com", CallerBuilder))
			require.Error(t, checkErr)
			require.Error(t, updateErr)
			spans := slices.DeleteFunc(exporter.GetSpans(), func(span tracetest.SpanStub) bool {
				return span.Name != "highbay.controlplane.check_project" && span.Name != "highbay.controlplane.update_dependencies"
			})
			require.Len(t, spans, 2)
			for _, span := range spans {
				var exceptions int
				for _, event := range span.Events {
					if event.Name == "exception" {
						exceptions++
					}
				}
				if state == "helper failed" {
					assert.Equal(t, codes.Error, span.Status.Code)
					assert.Equal(t, 1, exceptions)
				} else {
					assert.Equal(t, codes.Unset, span.Status.Code)
					assert.Zero(t, exceptions)
				}
			}
		})
	}
}

// TestBuilderCheckVerdictStaysWithTheCheckedBuild runs the real check while
// another start replaces the open build: the verdict of the copy that was
// checked is not put on the later start, it is saved while the copy's turn
// is still held, and the next check, of the later start's copy, is recorded
// on that start.
func TestBuilderCheckVerdictStaysWithTheCheckedBuild(t *testing.T) {
	t.Parallel()

	_, cp, _, assignment := builderCheckCopyFixture(t, ".")
	daemon := newFakeCheckGo(t)
	configureBuilderCopyCheck(t, cp, daemon.checkHelper(t))

	writeWorkspaceFiles(t, assignment.WorkingFolder, map[string]string{"services/shop/work.txt": "builder work\n"})
	first, found, err := cp.cards.loadOpenBuild()
	require.NoError(t, err)
	require.True(t, found)
	later := first.StartedAt.Add(time.Hour)
	var replace sync.Once
	daemon.setOnRun(func(*checkGoCommand) (string, string, int) {
		replace.Do(func() {
			assert.Len(t, cp.builderCopyTurn, 1, "the check holds the copy's turn")
			cp.mu.Lock()
			defer cp.mu.Unlock()
			saved, _, err := cp.cards.loadOpenBuild()
			if assert.NoError(t, err) {
				saved.StartedAt = later
				saved.AttemptID = "replacement-build"
				assert.NoError(t, cp.cards.saveOpenBuild(saved))
			}
		})
		return "checked builder copy\n", "", 0
	})
	builder := asCaller("alice@example.com", CallerBuilder)
	checked, err := cp.CheckProject(builder)
	require.NoError(t, err)
	require.True(t, requireCheckCompleted(t, checked).Passed)
	replaced, _, err := cp.cards.loadOpenBuild()
	require.NoError(t, err)
	require.True(t, replaced.StartedAt.Equal(later))
	assert.Nil(t, replaced.Slices[0].LastCheckPassed, "the earlier start's verdict is not the later start's")

	checked, err = cp.CheckProject(builder)
	require.NoError(t, err)
	require.True(t, requireCheckCompleted(t, checked).Passed)
	recorded, _, err := cp.cards.loadOpenBuild()
	require.NoError(t, err)
	require.NotNil(t, recorded.Slices[0].LastCheckPassed)
	assert.True(t, *recorded.Slices[0].LastCheckPassed)
	assert.Empty(t, cp.builderCopyTurn)
}

// TestCheckFailuresSaveTheirReasonOnBothSpans drives check_project and
// update_dependencies through the request wrapper and the real helper into
// each kind of failure, and reads the saved diagnostics history: the request
// span and the operation span both end in error with the same sentence, which
// holds no path. A server that stops while the helper reads the Go settings
// is such a failure, not a missing Go. A refusal whose tool error instructs
// the caller, such as a busy working copy or a machine without Go, stays an
// outcome with the history's own wording, also when the server stops after the
// Go settings could not be read: callers and both spans see the same outcome.
func TestCheckFailuresSaveTheirReasonOnBothSpans(t *testing.T) {
	t.Parallel()
	const (
		timeLimit = "Stopped at its time limit of 500ms. Call it again; a first run may download modules."
		deadline  = "Stopped at the caller's deadline before it finished. Call it again with more time."
		canceled  = "Canceled before it finished: the caller went away or the server was stopping."
		helper    = "The check helper failed before it produced a result. Call it again."
		outcome   = "Operation ended; consult its result for the outcome."
		stopped   = "Highbay could not confirm that the check's Go commands stopped, so it kept their files. " +
			"Make sure none of them is still running, then retry the check."
		readFault = "Operation failed. Read the tool error for recovery instructions."
	)
	for _, tc := range []struct {
		// state is the failure the operations run into.
		state string
		// summary and status are what both saved spans show.
		summary, status string
	}{
		{"time limit", timeLimit, "error"},
		{"caller deadline", deadline, "error"},
		{"canceled", canceled, "error"},
		{"server stopped reading Go", canceled, "error"},
		{"helper failed", helper, "error"},
		{"unconfirmed stop", stopped, "error"},
		{"busy", outcome, "unset"},
		{"Go unavailable", outcome, "unset"},
		{"Go unavailable, then the server stopped", outcome, "unset"},
	} {
		t.Run(tc.state, func(t *testing.T) {
			t.Parallel()
			daemon := newFakeCheckGo(t)
			// cancelCall ends the call in flight, as a caller going away does.
			var cancelCall atomic.Pointer[context.CancelFunc]
			switch tc.state {
			case "time limit":
				daemon.setBeforeRun(func(reqCtx context.Context, verb string) {
					if verb == "list" || verb == "mod" {
						<-reqCtx.Done()
					}
				})
			case "caller deadline":
				// Caller timeout closes check-run stdin, canceling runCtx and reqCtx.
				daemon.setBeforeRun(func(reqCtx context.Context, verb string) {
					if verb == "list" || verb == "mod" {
						select {
						case <-reqCtx.Done():
						case <-daemon.stopCh:
						}
					}
				})
			case "canceled":
				daemon.setBeforeRun(func(reqCtx context.Context, verb string) {
					if verb == "list" || verb == "mod" {
						if cancel := cancelCall.Load(); cancel != nil {
							(*cancel)()
						}
						select {
						case <-reqCtx.Done():
						case <-daemon.stopCh:
						}
					}
				})
			}
			for _, name := range []string{"check_project", "update_dependencies"} {
				// The helper's own environment makes its Go settings read
				// fail or holds it at the gate, so no other test sees either.
				var env []string
				var gate *helperGate
				switch tc.state {
				case "server stopped reading Go":
					gate = newHelperGate(t)
					env = []string{checkHelperGoSettingsGateEnv + "=" + gate.dir}
				case "Go unavailable":
					env = []string{checkHelperGoUnavailableEnv + "=1"}
				case "Go unavailable, then the server stopped":
					gate = newHelperGate(t)
					env = []string{
						checkHelperGoUnavailableEnv + "=1",
						checkHelperGoSettingsGateEnv + "=" + gate.dir,
					}
				}
				provider := sdktrace.NewTracerProvider()
				t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
				cp := newControlPlane(t, Options{
					WorkspaceDir: newShopModule(t, nil), TracerProvider: provider,
					CheckHelper: daemon.checkHelper(t, env...), CheckTimeout: time.Minute,
				})
				working := readCheckBuilderFixture(t, cp)
				var manifest []byte
				var base string
				switch tc.state {
				case "time limit":
					cp.checkTimeout = 500 * time.Millisecond
				case "helper failed":
					cp.checkHelper = func() *exec.Cmd { return exec.Command(filepath.Join(t.TempDir(), "missing-helper")) }
				case "busy":
					cp.builderCopyTurn <- struct{}{}
				case "unconfirmed stop":
					if name == "check_project" {
						cp.checkWait = time.Nanosecond
						standInCheckHelper(t, cp, checkHelperResult{Check: &genhighbay.ProjectCheckCompleted{
							Passed: true, Message: "private fixture verdict", NextActions: []genhighbay.BuilderNextAction{},
						}})
					} else {
						var err error
						manifest, err = os.ReadFile(filepath.Join(working, "go.mod"))
						require.NoError(t, err)
						base = mustOpenBuildFile(t, cp).CurrentBaseCommit()
						killCheckHelperDuringGo(t, cp, daemon, "list")
					}
				case "server stopped reading Go", "Go unavailable, then the server stopped":
					go func() {
						select {
						case <-gate.held:
							cp.cancelServer()
							assert.NoError(t, gate.release())
						case <-t.Context().Done():
						}
					}()
				}
				endpoints := genhighbay.NewEndpoints(cp)
				applyOperationPolicy(endpoints, cp.tracer("highbay/requests"), cp.beginOperationActivity, cp.BeginOperation)
				call := endpoints.CheckProject
				if name == "update_dependencies" {
					call = endpoints.UpdateDependencies
				}
				ctx, cancel := context.WithCancel(asCaller("alice@example.com", CallerBuilder))
				if tc.state == "caller deadline" {
					ctx, cancel = context.WithTimeout(ctx, 400*time.Millisecond)
				}
				cancelCall.Store(&cancel)
				if tc.state == "unconfirmed stop" && name == "check_project" {
					initial, err := call(ctx, nil)
					require.NoError(t, err)
					_, running := initial.(*genhighbay.CheckProjectResult).Outcome.AsRunning()
					require.True(t, running, "the second caller waits for the original check")
					cp.checkWait = lifecycleWaitTimeout
				}
				_, err := call(ctx, nil)
				cancel()
				if gate != nil {
					// The call ended only after the server stopped: the
					// helper waited at the gate until then.
					assert.ErrorIs(t, cp.serverCtx.Err(), context.Canceled, name)
				}
				if tc.state == "busy" {
					<-cp.builderCopyTurn
				}
				require.Error(t, err, name)
				if tc.state == "Go unavailable" || tc.state == "Go unavailable, then the server stopped" {
					var service *goa.ServiceError
					require.ErrorAs(t, err, &service, "callers still get the service error")
					assert.Equal(t, "unavailable", service.Name)
				}
				wantSummary := tc.summary
				if tc.state == "unconfirmed stop" {
					var service *goa.ServiceError
					require.ErrorAs(t, err, &service)
					assert.True(t, service.Fault)
					assert.Contains(t, service.Message, "Go commands stopped, so it kept their files")
					assert.Contains(t, service.Message, "must make sure none of them is still running")
					assert.NotContains(t, service.Message, "private fixture verdict")
					assert.NotContains(t, service.Message, string(filepath.Separator))
					dir := onlyOperationDir(t, filepath.Dir(cp.checkWorkDir))
					assert.FileExists(t, filepath.Join(dir, activeCheckFile))
					if name == "update_dependencies" {
						commands := daemon.recorded()
						require.NotEmpty(t, commands)
						assert.Equal(t, "list", commands[len(commands)-1].Args[0], "the helper died resolving the update")
						assertFileContent(t, filepath.Join(working, "go.mod"), string(manifest))
						assert.Equal(t, base, mustOpenBuildFile(t, cp).CurrentBaseCommit())
						wantSummary = readFault
					}
				}
				history, err := cp.traces.List("alice@example.com", "all", 50, nil)
				require.NoError(t, err)
				saved := map[string]*genhighbay.TraceSpan{}
				for _, record := range history.Spans {
					if tc.state == "unconfirmed stop" && record.Status != "error" {
						continue // The first check call returned running, before the caller reattached.
					}
					saved[record.Name] = record
				}
				for _, span := range []string{"highbay.request." + name, "highbay.controlplane." + name} {
					record := saved[span]
					require.NotNil(t, record, span)
					assert.Equal(t, wantSummary, record.Summary, span)
					assert.Equal(t, tc.status, record.Status, span)
					assert.NotContains(t, record.Summary, string(filepath.Separator), span)
				}
			}
		})
	}
}

// configureBuilderCopyCheck adds the production helper configuration, with
// helper, to the build fixture without rebuilding its already-read numbered
// assignment.
func configureBuilderCopyCheck(t *testing.T, cp *ControlPlane, helper CheckHelper) {
	t.Helper()

	cp.checkHelper = helper
	cp.checkTimeout = time.Minute
	cp.checkWorkDir = filepath.Join(cp.cards.dir, "check-work")
	require.NoError(t, os.Mkdir(cp.checkWorkDir, 0o700))
}

// builderCheckCopyFixture creates a real numbered builder copy at prefix, seeds
// its saved open build record, and marks the builder assignment read without
// invoking StartBuild or Goa generation during setup.
func builderCheckCopyFixture(t *testing.T, prefix string) (
	string, *ControlPlane, *genhighbay.ChangeCard, *genhighbay.BuilderAssignment,
) {
	t.Helper()
	repo, project := productionBuildProject(t, prefix, reviewEval)
	cp := newControlPlane(t, Options{
		WorkspaceDir: project,
		Team:         &TeamBinding{Owner: "alice@example.com", Service: &teamServiceFixture{}},
	})
	writeBuildDesignFixture(t, project, "go.mod", "module example.com/shop\n\ngo 1.27.3\n\nrequire goa.design/goa/v3 v3.35.0\n")
	writeBuildDesignFixture(t, project, "design/design.go", buildProbeDesign)
	runGitForTest(t, project, "add", "go.mod", "design/design.go")
	runGitForTest(t, repo, "commit", "--quiet", "-m", "Save fixture design")
	proposed := saveProposedCardFixture(t, cp, "alice@example.com", "generation",
		"Build the shop.", refundAnalysis("Build the shop."))
	record := loadMetadataRecord(t, cp, proposed.ChangeID)
	var err error
	record.designCommit = saveDesignFixture(t, cp, map[string]string{"design/design.go": buildProbeDesign})
	record.architecture = &savedArchitecture{DesignDigest: strings.Repeat("a", 64)}
	record.madeFrom = fixtureStoryProvenance(t, cp)
	record.card.RequestRevision, err = computeCanonicalRevision(record.card, record.owner, record.designCommit)
	require.NoError(t, err)
	saveMetadataRecord(t, cp, record)
	proposed = attachBuildSnapshot(t, cp, proposed.ChangeID)
	card, err := cp.ConfirmIntent(asCaller("alice@example.com", CallerUser), &genhighbay.ConfirmIntentPayload{
		ChangeID: proposed.ChangeID, RequestRevision: proposed.RequestRevision,
		Answers: map[string]string{}, Examples: proposed.Examples,
	})
	require.NoError(t, err)
	saved := fixtureOpenBuild(t, cp, card, buildRolesBuilderAndTestWriter)
	cp.mu.Lock()
	err = cp.cards.saveOpenBuild(saved)
	cp.mu.Unlock()
	require.NoError(t, err)
	makeBuildFixtureBuilderCopy(t, cp)
	assignment, err := getBuilderMaterial(cp, asCaller("alice@example.com", CallerBuilder))
	require.NoError(t, err)
	return project, cp, card, assignment
}
