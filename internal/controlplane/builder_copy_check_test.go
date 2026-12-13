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
	"github.com/goadesign/highbay/verify/candidate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	goahttp "goa.design/goa/v3/http"
	goa "goa.design/goa/v3/pkg"
)

// TestBuilderCopyCheckPublishesOnlyInItsCopy exercises both public service
// entries through the real helper, with root and nested module copies.
func TestBuilderCopyCheckPublishesOnlyInItsCopy(t *testing.T) {
	installFakeDocker(t)
	for _, prefix := range []string{".", "apps/shop"} {
		t.Run(prefix, func(t *testing.T) {
			project, cp, card, assignment := builderCheckCopyFixture(t, prefix)
			configureBuilderCopyCheck(t, cp)
			// An agreed revision may advance while the builder repairs files
			// in its existing assignment; these tools do not generate design.
			if prefix != "." {
				record := loadMetadataRecord(t, cp, card.ChangeID)
				record.card.Prompt += " More agreed work."
				var err error
				record.card.RequestRevision, err = computeCanonicalRevision(record.card, record.owner, record.designCommit)
				require.NoError(t, err)
				saveMetadataRecord(t, cp, record)
			}
			daemon := newFakeDockerDaemon(t)
			t.Setenv("DOCKER_HOST", daemon.hostURI)
			working := assignment.WorkingFolder
			_, _, grant, err := builderCopyFolder(t.Context(), project)
			require.NoError(t, err)
			moduleRel, err := filepath.Rel(grant, working)
			require.NoError(t, err)
			writeBuildDesignFixture(t, project, "builder-marker", "user project\n")
			writeBuildDesignFixture(t, project, "go.sum", "user sum\n")
			writeBuildDesignFixture(t, project, "go.work", "user workspace\n")
			writeBuildDesignFixture(t, working, "builder-marker", "builder copy\n")
			writeBuildDesignFixture(t, working, "go.sum", "builder sum\n")
			var starts atomic.Int64
			daemon.setOnStart(func(c *recordedContainer) (string, string, int) {
				starts.Add(1)
				mount := findMount(t, c, grant)
				assert.Equal(t, working, c.WorkDir)
				assertFileContent(t, filepath.Join(mount.Source, moduleRel, "builder-marker"), "builder copy\n")
				assert.NoFileExists(t, filepath.Join(mount.Source, moduleRel, "go.work"))
				if slices.Equal(c.Args, []string{"mod", "tidy"}) {
					assert.NoError(t, os.WriteFile(filepath.Join(mount.Source, moduleRel, "go.sum"), []byte("repaired builder sum\n"), 0o644))
				}
				return "checked builder copy\n", "", 0
			})
			ctx := asCaller("alice@example.com", CallerBuilder)
			checked, err := cp.CheckProject(ctx)
			require.NoError(t, err)
			assert.True(t, requireCheckCompleted(t, checked).Passed)
			repaired, err := cp.UpdateDependencies(ctx)
			require.NoError(t, err)
			assert.Equal(t, []string{"go.sum"}, repaired.FilesWritten)
			assert.Equal(t, int64(3), starts.Load())
			assertFileContent(t, filepath.Join(working, "go.sum"), "repaired builder sum\n")
			assertFileContent(t, filepath.Join(project, "go.sum"), "user sum\n")
			assertFileContent(t, filepath.Join(project, "go.work"), "user workspace\n")
			assert.Empty(t, cp.builderCopyTurn)

			// The user's read of the build shows the check as a recorded fact
			// of its own, and the branch's commit only once the builder made one.
			user := asCaller("alice@example.com", CallerUser)
			build := mustStartedBuild(t, cp, user, card.ChangeID)
			require.NotNil(t, build.Builder.Branch)
			assert.Regexp(t, `^highbay/build-\d+$`, *build.Builder.Branch)
			require.NotNil(t, build.Builder.LastCheckPassed)
			assert.True(t, *build.Builder.LastCheckPassed)
			require.NotNil(t, build.Builder.LastCheckAt)
			checkedAt, err := time.Parse(time.RFC3339Nano, *build.Builder.LastCheckAt)
			require.NoError(t, err)
			assert.WithinDuration(t, time.Now(), checkedAt, time.Minute)
			assert.Nil(t, build.Builder.HeadCommit, "the branch is still at the build's base")
			runGitForTest(t, working, "-c", "user.name=builder", "-c", "user.email=builder@example.com", "commit", "--quiet", "--allow-empty", "-m", "Build the change")
			tip, err := exec.Command("git", "-C", working, "rev-parse", "HEAD").Output()
			require.NoError(t, err)
			build = mustStartedBuild(t, cp, user, card.ChangeID)
			require.NotNil(t, build.Builder.HeadCommit)
			assert.Equal(t, strings.TrimSpace(string(tip)), *build.Builder.HeadCommit)
			assert.True(t, *build.Builder.LastCheckPassed, "a commit changes nothing about the recorded check")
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
			configureBuilderCopyCheck(t, cp)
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
				build.Builder.Read = false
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

// TestBuilderCopyCheckTurnCoversCleanup holds the real helper during container
// cleanup; neither another tool nor cancellation can release its builder turn.
func TestBuilderCopyCheckTurnCoversCleanup(t *testing.T) {
	installFakeDocker(t)
	for _, canceled := range []bool{false, true} {
		t.Run(fmt.Sprintf("canceled=%t", canceled), func(t *testing.T) {
			daemon := newFakeDockerDaemon(t)
			t.Setenv("DOCKER_HOST", daemon.hostURI)
			_, cp, _, _ := builderCheckCopyFixture(t, ".")
			configureBuilderCopyCheck(t, cp)
			held, release := make(chan struct{}), make(chan struct{})
			releaseOnce := sync.OnceFunc(func() { close(release) })
			defer releaseOnce()
			var first atomic.Bool
			daemon.setBeforeCall(func(ctx context.Context, verb string) {
				if verb != "rm" || !first.CompareAndSwap(false, true) {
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
	configureBuilderCopyCheck(t, cp)
	cp.checkHelper = func() *exec.Cmd { return exec.Command(filepath.Join(t.TempDir(), "missing-helper")) }
	for _, tool := range []string{checkToolProject, checkToolDependencies} {
		_, err := cp.runCheckHelper(asCaller("alice@example.com", CallerBuilder), tool)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "start the check helper")
		assert.Empty(t, cp.builderCopyTurn)
		entries, err := os.ReadDir(cp.checkWorkDir)
		require.NoError(t, err)
		assert.Empty(t, entries)
	}
}

// TestBuilderCopyCheckBusyHTTPMCP proves the generated HTTP error contract and
// MCP tool result preserve the busy-copy refusal before any helper starts.
func TestBuilderCopyCheckBusyHTTPMCP(t *testing.T) {
	t.Parallel()
	_, cp, _, assignment := builderCheckCopyFixture(t, ".")
	configureBuilderCopyCheck(t, cp)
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
				Checker: candidate.NewContainerRunner(), CheckHelper: testCheckHelper(t), CheckTimeout: time.Minute,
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
					build.Builder.Read = false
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
	installFakeDocker(t)
	_, cp, _, assignment := builderCheckCopyFixture(t, ".")
	configureBuilderCopyCheck(t, cp)
	daemon := newFakeDockerDaemon(t)
	t.Setenv("DOCKER_HOST", daemon.hostURI)
	writeBuildDesignFixture(t, assignment.WorkingFolder, "go.sum", "builder sum\n")
	first, found, err := cp.cards.loadOpenBuild()
	require.NoError(t, err)
	require.True(t, found)
	later := first.StartedAt.Add(time.Hour)
	var replace sync.Once
	daemon.setOnStart(func(*recordedContainer) (string, string, int) {
		replace.Do(func() {
			assert.Len(t, cp.builderCopyTurn, 1, "the check holds the copy's turn")
			cp.mu.Lock()
			defer cp.mu.Unlock()
			saved, _, err := cp.cards.loadOpenBuild()
			if assert.NoError(t, err) {
				saved.StartedAt = later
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
	assert.Nil(t, replaced.Builder.LastCheckPassed, "the earlier start's verdict is not the later start's")

	checked, err = cp.CheckProject(builder)
	require.NoError(t, err)
	require.True(t, requireCheckCompleted(t, checked).Passed)
	recorded, _, err := cp.cards.loadOpenBuild()
	require.NoError(t, err)
	require.NotNil(t, recorded.Builder.LastCheckPassed)
	assert.True(t, *recorded.Builder.LastCheckPassed)
	assert.Empty(t, cp.builderCopyTurn)
}

// TestBuilderCheckRecordBelongsToItsBuild keeps a completed check's verdict
// on the build that was open when the check started: a check of another
// start records nothing, and building the change again starts without one.
func TestBuilderCheckRecordBelongsToItsBuild(t *testing.T) {
	t.Parallel()
	repo, _, cp := newStudioBuildHarness(t)
	head := productionBuildGit(t, repo, "rev-parse", "HEAD")
	twoFiles, twoEval, twoDeps, goMod := studioTwoServiceDesign(t)
	agreed := confirmStudioChange(t, cp, "chg", head, twoFiles, goMod, twoDeps, twoEval)
	seeded := fixtureOpenBuild(t, cp, agreed, buildRolesBuilderAndTestWriter)
	seeded.StudioBuild = true
	seeded.AttemptID = "attempt-1"
	seeded.BaseCommits = map[int]string{0: seeded.Base}
	seeded.WorkerSlots = []savedBuilderWorkerSlot{{Slot: 0, Handle: "builder"}}
	seeded.Slices = []sliceAssignment{{ServiceKey: "alpha", State: "active", WorkerSlot: 0, WorkerHandle: "builder"}}
	cp.mu.Lock()
	saveErr := cp.cards.saveOpenBuild(seeded)
	cp.mu.Unlock()
	require.NoError(t, saveErr)
	open, found, err := cp.cards.loadOpenBuild()
	require.NoError(t, err)
	require.True(t, found)

	cp.recordBuilderCheck(t.Context(), open.StartedAt.Add(-time.Second), &genhighbay.ProjectCheckCompleted{Passed: true})
	cp.recordBuilderCheck(t.Context(), time.Time{}, &genhighbay.ProjectCheckCompleted{Passed: true})
	unchanged, _, err := cp.cards.loadOpenBuild()
	require.NoError(t, err)
	assert.Nil(t, unchanged.Builder.LastCheckPassed)
	assert.Nil(t, unchanged.Builder.LastCheckAt)

	cp.recordBuilderCheck(t.Context(), open.StartedAt, &genhighbay.ProjectCheckCompleted{})
	recorded, _, err := cp.cards.loadOpenBuild()
	require.NoError(t, err)
	require.NotNil(t, recorded.Builder.LastCheckPassed)
	assert.False(t, *recorded.Builder.LastCheckPassed)
	require.NotNil(t, recorded.Builder.LastCheckAt)
}

// TestCheckFailuresSaveTheirReasonOnBothSpans drives check_project and
// update_dependencies through the request wrapper and the real helper into
// each kind of failure, and reads the saved diagnostics history: the request
// span and the operation span both end in error with the same sentence, which
// holds no path. A refusal whose tool error instructs the caller stays an
// outcome with the history's own wording.
func TestCheckFailuresSaveTheirReasonOnBothSpans(t *testing.T) {
	installFakeDocker(t)
	const (
		timeLimit = "Stopped at its time limit of 500ms. Call it again; a first run downloads modules and images."
		deadline  = "Stopped at the caller's deadline before it finished. Call it again with more time."
		canceled  = "Canceled before it finished: the caller went away or the server was stopping."
		engine    = "The local container engine could not be used. The tool error says what to do; then call again."
		helper    = "The check helper failed before it produced a result. Call it again."
		outcome   = "Operation ended; consult its result for the outcome."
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
		{"engine unavailable", engine, "error"},
		{"helper failed", helper, "error"},
		{"busy", outcome, "unset"},
	} {
		t.Run(tc.state, func(t *testing.T) {
			daemon := newFakeDockerDaemon(t)
			t.Setenv("DOCKER_HOST", daemon.hostURI)
			if tc.state == "engine unavailable" {
				t.Setenv("DOCKER_HOST", "unix://"+filepath.Join(t.TempDir(), "missing.sock"))
			}
			// cancelCall ends the call in flight, as a caller going away does.
			var cancelCall atomic.Pointer[context.CancelFunc]
			switch tc.state {
			case "time limit":
				daemon.setBeforeCall(func(reqCtx context.Context, verb string) {
					if verb == "start" {
						<-reqCtx.Done()
					}
				})
			case "caller deadline":
				// Caller timeout closes check-run stdin, canceling runCtx and reqCtx.
				daemon.setBeforeCall(func(reqCtx context.Context, verb string) {
					if verb == "start" {
						select {
						case <-reqCtx.Done():
						case <-daemon.stopCh:
						}
					}
				})
			case "canceled":
				daemon.setBeforeCall(func(reqCtx context.Context, verb string) {
					if verb == "start" {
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
				provider := sdktrace.NewTracerProvider()
				t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
				cp := newControlPlane(t, Options{
					WorkspaceDir: newShopModule(t, nil), TracerProvider: provider,
					Checker: candidate.NewContainerRunner(), CheckHelper: testCheckHelper(t), CheckTimeout: time.Minute,
				})
				readCheckBuilderFixture(t, cp)
				switch tc.state {
				case "time limit":
					cp.checkTimeout = 500 * time.Millisecond
				case "helper failed":
					cp.checkHelper = func() *exec.Cmd { return exec.Command(filepath.Join(t.TempDir(), "missing-helper")) }
				case "busy":
					cp.builderCopyTurn <- struct{}{}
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
				_, err := call(ctx, nil)
				cancel()
				if tc.state == "busy" {
					<-cp.builderCopyTurn
				}
				require.Error(t, err, name)
				if tc.state == "engine unavailable" {
					var service *goa.ServiceError
					require.ErrorAs(t, err, &service, "callers still get the service error")
					assert.Equal(t, "unavailable", service.Name)
				}
				history, err := cp.traces.List("alice@example.com", "all", 50, nil)
				require.NoError(t, err)
				saved := map[string]*genhighbay.TraceSpan{}
				for _, record := range history.Spans {
					saved[record.Name] = record
				}
				for _, span := range []string{"highbay.request." + name, "highbay.controlplane." + name} {
					record := saved[span]
					require.NotNil(t, record, span)
					assert.Equal(t, tc.summary, record.Summary, span)
					assert.Equal(t, tc.status, record.Status, span)
					assert.NotContains(t, record.Summary, string(filepath.Separator), span)
				}
			}
		})
	}
}

// configureBuilderCopyCheck adds the production helper configuration to the
// build fixture without rebuilding its already-read numbered assignment.
func configureBuilderCopyCheck(t *testing.T, cp *ControlPlane) {
	t.Helper()
	cp.checker = candidate.NewContainerRunner()
	cp.checkHelper = testCheckHelper(t)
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
