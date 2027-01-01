package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	goahttp "goa.design/goa/v3/http"
	goa "goa.design/goa/v3/pkg"
	"goa.design/goa/v3/security"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genmcpadapter "github.com/goadesign/highbay/gen/mcp_highbay"
	"github.com/goadesign/highbay/internal/modelsettings"
	genpromptsserver "github.com/goadesign/highbay/internal/targetprompt/gen/http/prompts/server"
	genprompts "github.com/goadesign/highbay/internal/targetprompt/gen/prompts"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
	"github.com/goadesign/highbay/verify/suite"
)

const (
	// liveTestChangeID is the confirmed change used by stored-evaluator live fixtures.
	liveTestChangeID = "chg-live"
	// liveTargetModeEnv selects what the fake live target does: "serve"
	// serves the prompt operation; "serve-settings" also prints its stored
	// evaluator settings to the private log; "drop" closes every update's connection
	// without answering; "leaky" rejects templates with a message quoting a
	// path, a key and a URL; "version" accepts with the version in
	// liveTargetVersionEnv; "other-prompt" accepts but answers for another
	// prompt ID; "fail" makes the suite exit before it
	// is ready, and "fail-pinned" does so after leaving a file its cleanup
	// cannot remove; "build-fails" fails preparation while compiling, and
	// "prepare-hangs" blocks it until it is canceled.
	liveTargetModeEnv = "CONTROLPLANE_TEST_LIVE_TARGET"
	// liveTargetVersionEnv is the version the "version" mode returns.
	liveTargetVersionEnv = "CONTROLPLANE_TEST_LIVE_VERSION"
	// fakePromptID is the one prompt the fake target registers.
	fakePromptID = "homes.helper.system"
)

// fakeTarget implements the target side of the prompt operation from the
// same generated contract a real target declares.
type fakeTarget struct {
	// key is the key the target was started with.
	key string
	// allowed restricts accepted prompt IDs when non-nil; nil defaults to fakePromptID.
	allowed []string
	// mu guards last, the text of the last accepted update.
	mu   sync.Mutex
	last string
}

// TestMain lets the test binary act as the live executor (`verify-run live`)
// and as the evaluator suite's --live mode, so StartLiveTarget runs real
// processes, and as the check helper (`check-run`) and the servers that tests
// kill mid-operation (`check-host <cards> <workspace> <tool>` and
// `dependency-check-host <cards> <workspace>`).
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "check-run" {
		os.Exit(runTestCheckHelper())
	}
	if len(os.Args) >= 4 && os.Args[1] == "check-go" {
		exitCode, err := runFakeCheckGo(os.Args[2], os.Args[3:])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(exitCode)
	}
	if len(os.Args) == 5 && os.Args[1] == "check-host" {
		os.Exit(checkHost(os.Args[2], os.Args[3], os.Args[4]))
	}
	if len(os.Args) == 4 && os.Args[1] == "dependency-check-host" {
		os.Exit(dependencyCheckHost(os.Args[2], os.Args[3]))
	}
	if len(os.Args) > 1 && os.Args[1] == "verify-run" {
		// Refuse malformed helpers before m.Run can recursively launch tests.
		if len(os.Args) != 5 || os.Args[2] != "live" {
			fmt.Fprintln(os.Stderr, "verify-run needs live, a run directory and build cache directory")
			os.Exit(1)
		}
		if err := os.WriteFile(filepath.Join(os.Args[3], "received-build-cache"), []byte(os.Args[4]), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if err := verifyrun.Live(os.Args[3], fakeLivePrepare, nil, os.Stdout, os.Stderr); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if len(os.Args) >= 2 && os.Args[1] == "--live" {
		os.Exit(serveFakeTarget())
	}
	code := m.Run()
	// Only the package owns this directory. A caller-supplied cache outlives the tests.
	if dir := studioBuildSeed.privateCache; dir != "" {
		if err := os.RemoveAll(dir); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	os.Exit(code)
}

// ListPrompts reports the editable prompt registered by this fake target.
func (f *fakeTarget) ListPrompts(_ context.Context, _ *genprompts.ListPromptsPayload) (*genprompts.ListPromptsResult, error) {
	if f.allowed != nil {
		return &genprompts.ListPromptsResult{PromptIDs: append([]string{}, f.allowed...)}, nil
	}
	return &genprompts.ListPromptsResult{PromptIDs: []string{fakePromptID}}, nil
}

// OverridePrompt replaces the fake prompt's text.
func (f *fakeTarget) OverridePrompt(_ context.Context, p *genprompts.OverridePromptPayload) (*genprompts.OverridePromptResult, error) {
	switch os.Getenv(liveTargetModeEnv) {
	case "leaky":
		return nil, genprompts.MakeInvalidPrompt(errors.New("parse /private/secret/path with key=abc123 from http://10.0.0.1/admin"))
	case "version":
		return &genprompts.OverridePromptResult{PromptID: p.PromptID, Version: os.Getenv(liveTargetVersionEnv)}, nil
	case "other-prompt":
		return &genprompts.OverridePromptResult{PromptID: "/private/secret/path?key=abc123", Version: "v1"}, nil
	}
	allowed := []string{fakePromptID}
	if f.allowed != nil {
		allowed = f.allowed
	}
	foundPrompt := false
	for _, id := range allowed {
		if id == p.PromptID {
			foundPrompt = true
			break
		}
	}
	if !foundPrompt {
		return nil, genprompts.MakeUnknownPrompt(fmt.Errorf("no prompt %s", p.PromptID))
	}
	if strings.Contains(p.Template, "{{") && !strings.Contains(p.Template, "}}") {
		return nil, genprompts.MakeInvalidPrompt(errors.New("template: unclosed action"))
	}
	f.mu.Lock()
	f.last = p.Template
	f.mu.Unlock()
	sum := sha256.Sum256([]byte(p.Template))
	return &genprompts.OverridePromptResult{PromptID: p.PromptID, Version: "sha256:" + hex.EncodeToString(sum[:])}, nil
}

// APIKeyAuth accepts only the key the target was started with.
func (f *fakeTarget) APIKeyAuth(ctx context.Context, key string, _ *security.APIKeyScheme) (context.Context, error) {
	if key != f.key {
		return ctx, genprompts.Unauthorized("wrong key")
	}
	return ctx, nil
}

// fakeLivePrepare normally returns this test binary as the suite, with the
// evidence folder whose parent keeps an approved startup. The process
// diagnostic fixture uses the real preparation owner to reach its live consumer.
func fakeLivePrepare(
	ctx context.Context, plan verify.Plan, download verify.DownloadRunner,
) (verify.Prepared, error) {
	if os.Getenv(liveTargetModeEnv) == "process-diagnostics" {
		return verify.PrepareLive(ctx, plan, os.Args[4], download)
	}
	if os.Getenv(liveTargetModeEnv) == "build-fails" {
		return verify.Prepared{}, &verify.StageError{
			Stage: verify.StageBuild, Summary: "The candidate did not build.", Err: errors.New("compile error"),
		}
	}
	if os.Getenv(liveTargetModeEnv) == "prepare-hangs" {
		fmt.Fprintln(os.Stderr, "preparing: downloading modules")
		<-ctx.Done()
		return verify.Prepared{}, ctx.Err()
	}
	self, err := os.Executable()
	if err != nil {
		return verify.Prepared{}, err
	}
	evidence := filepath.Join(plan.WorkDir, "evidence")
	if err := os.MkdirAll(evidence, 0o700); err != nil {
		return verify.Prepared{}, err
	}
	return verify.Prepared{SuiteBin: self, EvidenceDir: evidence}, nil
}

// serveFakeTarget acts as `<suite> --live`: it serves the prompt operation on
// a loopback port with the key from the environment, plus GET /last, which
// returns the last accepted text, and prints the ready line.
func serveFakeTarget() int {
	mode := os.Getenv(liveTargetModeEnv)
	switch mode {
	case "fail":
		fmt.Fprintln(os.Stderr, "no provider key")
		return 2
	case "serve-settings":
		// A stored evaluator may print what it receives. A later ended
		// observation must not copy this private log into a served result.
		for _, entry := range os.Environ() {
			if name, _, _ := strings.Cut(entry, "="); modelsettings.InFamily(name) {
				fmt.Fprintln(os.Stderr, "stored evaluator setting:", entry)
			}
		}
	case "leak":
		// A suite that prints its provider configuration, then a first line
		// whose unknown field is its key, which the executor quotes.
		for _, kv := range os.Environ() {
			if name, _, _ := strings.Cut(kv, "="); modelsettings.InFamily(name) {
				fmt.Fprintln(os.Stderr, "suite configuration:", kv)
			}
		}
		fmt.Printf("{%q:true}\n", os.Getenv("ANTHROPIC_API_KEY"))
		time.Sleep(time.Hour)
		return 0
	case "fail-pinned":
		// A file the suite cannot remove makes the owner's cleanup fail.
		pinned := filepath.Join(os.TempDir(), "immutable")
		if err := os.WriteFile(pinned, []byte("x"), 0o600); err != nil {
			return 2
		}
		if err := exec.Command("chflags", "uchg", pinned).Run(); err != nil {
			return 2
		}
		fmt.Fprintln(os.Stderr, "no provider key")
		return 2
	case "multi-service":
		return serveMultiServiceFakeTargets()
	}
	target := &fakeTarget{key: os.Getenv(suite.LiveKeyEnv)}
	mux := goahttp.NewMuxer()
	srv := genpromptsserver.New(genprompts.NewEndpoints(target), mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil)
	genpromptsserver.Mount(mux, srv)
	var handler http.Handler = mux
	if mode == "drop" {
		handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
		})
	}
	root := http.NewServeMux()
	root.Handle("/prompts/", handler)
	root.HandleFunc("POST /exit", func(http.ResponseWriter, *http.Request) {
		// The suite exiting stands in for a target that ends on its own.
		os.Exit(3)
	})
	root.HandleFunc("GET /last", func(w http.ResponseWriter, _ *http.Request) {
		target.mu.Lock()
		defer target.mu.Unlock()
		fmt.Fprint(w, target.last)
	})
	root.HandleFunc("GET /model", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, os.Getenv("HIGHBAY_LIVE_MODEL_GATEWAY"))
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 2
	}
	if err := json.NewEncoder(os.Stdout).Encode(map[string]string{"url": "http://" + ln.Addr().String()}); err != nil {
		return 2
	}
	if err := http.Serve(ln, root); err != nil {
		return 2
	}
	return 0
}

// newLiveControlPlane returns a control plane whose live targets are this
// test binary in the given mode.
func newLiveControlPlane(t *testing.T, mode string) (*ControlPlane, string) {
	t.Helper()
	self, err := os.Executable()
	require.NoError(t, err)
	cardsDir := t.TempDir()
	cp, err := newControlPlaneFixture(buildFixtureOptions(t, Options{BuildCacheDir: t.TempDir(),
		CardsDir:     cardsDir,
		Verification: &VerificationConfig{RunsDir: t.TempDir()},
		Live: &LiveConfig{
			Command: []string{self},
			Env:     append(os.Environ(), liveTargetModeEnv+"="+mode), StartTimeout: time.Minute,
		},
	}))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, cp.Close()) })
	seedLiveChange(t, cp)
	return cp, LiveRoot(cardsDir)
}

// seedLiveChange supplies a confirmed card without a build: stored-evaluator
// live targets use the operator's suite independently of build assignments.
func seedLiveChange(t *testing.T, cp *ControlPlane) {
	t.Helper()
	saveBuildStoryCard(t, cp, liveTestChangeID, StatusConfirmed, refundStory("Refund over the limit waits"))
}

// boundTargetForTest reads the bound target for lifecycle assertions. Consumer
// tests exercise draft_override's no-target and ended errors separately.
func boundTargetForTest(cp *ControlPlane) *liveTarget {
	cp.bindMu.RLock()
	defer cp.bindMu.RUnlock()
	return cp.bound
}

// draft sends text for promptID through draft_override.
func draft(ctx context.Context, cp *ControlPlane, promptID, text string) (*genhighbay.DraftOverrideResult, error) {
	return cp.DraftOverride(ctx, &genhighbay.DraftOverridePayload{PromptID: promptID, NewContent: text})
}

// lastText returns the text the live target last accepted.
func lastText(t *testing.T, origin string) string {
	t.Helper()
	resp, err := http.Get(origin + "/last")
	require.NoError(t, err)
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return string(b)
}

// goaErrorName returns the Goa error name of err, or "".
func goaErrorName(err error) string {
	var se *goa.ServiceError
	if errors.As(err, &se) {
		return se.Name
	}
	return ""
}

func TestLiveTargetAppliesDraftsThroughTheGeneratedContract(t *testing.T) {
	t.Parallel()
	cp, root := newLiveControlPlane(t, "serve")
	_, found, err := cp.cards.loadOpenBuild()
	require.NoError(t, err)
	require.False(t, found, "stored-evaluator live targets need no build")
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	commit := strings.Repeat("a", 40)

	res, err := cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: commit})
	require.NoError(t, err)
	assert.Equal(t, commit, res.CandidateCommit)
	assert.True(t, strings.HasPrefix(res.URL, "http://127.0.0.1:"), res.URL)
	liveDirs, err := verifyrun.LeftoverLiveDirs(root)
	require.NoError(t, err)
	require.Len(t, liveDirs, 1)
	var live verifyrun.LiveRequest
	readJSONFile(t, filepath.Join(liveDirs[0], "live.json"), &live)
	assert.Equal(t, verify.TestsEvaluator, live.Plan.Tests, "the stored evaluator's live copy keeps the operator's environment")

	out, err := draft(alice, cp, fakePromptID, "Answer in French.")
	require.NoError(t, err)
	sum := sha256.Sum256([]byte("Answer in French."))
	assert.Equal(t, "sha256:"+hex.EncodeToString(sum[:]), out.PromptVersion)
	assert.Contains(t, out.Message, "This changes only that running app. Your source files are unchanged.")
	assert.Equal(t, "Answer in French.", lastText(t, res.URL), "the text reached the target")

	cases := []struct {
		name     string
		promptID string
		text     string
		wantErr  string
	}{
		{name: "unknown prompt", promptID: "nope", text: "x", wantErr: "prompt_not_found"},
		{name: "invalid template", promptID: fakePromptID, text: "{{ .Missing", wantErr: "invalid_prompt"},
	}
	for _, tc := range cases {
		_, err := draft(alice, cp, tc.promptID, tc.text)
		require.Error(t, err, tc.name)
		assert.Equal(t, tc.wantErr, goaErrorName(err), tc.name)
	}
	assert.Equal(t, "Answer in French.", lastText(t, res.URL), "rejected drafts change nothing")

	stopped, err := cp.StopLiveTarget(alice, &genhighbay.StopLiveTargetPayload{CandidateCommit: commit})
	require.NoError(t, err)
	assert.True(t, stopped.Stopped)
	dirs, err := verifyrun.LeftoverLiveDirs(root)
	require.NoError(t, err)
	assert.Empty(t, dirs)
	_, err = draft(alice, cp, fakePromptID, "x")
	assert.Equal(t, "no_live_target", goaErrorName(err), "after a stop, drafts are refused until a live target starts again")
	again, err := cp.StopLiveTarget(alice, &genhighbay.StopLiveTargetPayload{CandidateCommit: commit})
	require.NoError(t, err)
	assert.False(t, again.Stopped, "stopping when none runs is not an error")
}

func TestLiveTargetRejectsAWrongKey(t *testing.T) {
	t.Parallel()
	cp, _ := newLiveControlPlane(t, "serve")
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	_, err := cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("a", 40)})
	require.NoError(t, err)
	lt := boundTargetForTest(cp)
	require.NotNil(t, lt)
	lt.key = "not-the-key"
	_, err = draft(alice, cp, fakePromptID, "x")
	assert.Equal(t, "target_rejected_credential", goaErrorName(err))
}

func TestLiveTargetReportsAnUnconfirmedUpdate(t *testing.T) {
	t.Parallel()
	cp, _ := newLiveControlPlane(t, "drop")
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	_, err := cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("a", 40)})
	require.NoError(t, err)
	_, err = draft(alice, cp, fakePromptID, "x")
	assert.Equal(t, "update_not_confirmed", goaErrorName(err))
}

func TestLiveTargetThatEndsIsUnboundAndCleanedUp(t *testing.T) {
	t.Parallel()
	cp, _ := newLiveControlPlane(t, "serve")
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	res, err := cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("a", 40)})
	require.NoError(t, err)
	lt := boundTargetForTest(cp)
	require.NotNil(t, lt)
	resp, err := http.Post(res.URL+"/exit", "text/plain", nil)
	if err == nil {
		resp.Body.Close()
	}
	require.Eventually(t, func() bool { return cp.liveTargetState().Kind() == genhighbay.LiveTargetLifecycleKindEnded }, 30*time.Second, 20*time.Millisecond,
		"an ended target is unbound and cleaned up before publishing the ended notice")
	assert.Nil(t, boundTargetForTest(cp))
	<-lt.proc.Done()
	_, err = draft(alice, cp, fakePromptID, "x")
	assert.Equal(t, "live_target_ended", goaErrorName(err), "later drafts retain the ended target's safe explanation")
	stopped, err := cp.StopLiveTarget(alice, &genhighbay.StopLiveTargetPayload{CandidateCommit: strings.Repeat("a", 40)})
	require.NoError(t, err)
	assert.False(t, stopped.Stopped, "nothing runs after the target ended and was cleaned up")
	assert.Equal(t, "live_target_ended", goaErrorName(liveDraftUnconfirmed(lt)),
		"a draft in flight when the target ended is reported as ended")

	_, err = cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("b", 40)})
	require.NoError(t, err)
	_, err = draft(alice, cp, fakePromptID, "y")
	require.NoError(t, err, "a new start binds a running target again")
}

// TestLiveTargetStartFailuresAreTyped verifies the refusals of a start, and
// that an accepted start that fails stays readable with its caller's message
// and the step that failed.
func TestLiveTargetStartFailuresAreTyped(t *testing.T) {
	t.Parallel()
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	var cp *ControlPlane
	for _, tc := range []struct{ mode, step, message string }{
		{mode: "build-fails", step: "build", message: "The candidate did not build."},
		{mode: "fail", step: "start", message: "The evaluator suite did not start a live target. Check that its suite.Command sets Live"},
	} {
		var root string
		cp, root = newLiveControlPlane(t, tc.mode)
		_, err := cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("a", 40)})
		assert.Equal(t, "live_target_failed", goaErrorName(err))
		assert.ErrorContains(t, err, tc.message)
		failed, ok := cp.liveTargetState().AsStartFailed()
		require.True(t, ok, "a page opened after the start failed can still show why")
		assert.Equal(t, strings.Repeat("a", 40), failed.CandidateCommit)
		assert.Equal(t, tc.step, failed.FailedStep)
		assert.Equal(t, err.Error(), failed.Message)
		dirs, err := verifyrun.LeftoverLiveDirs(root)
		require.NoError(t, err)
		assert.Empty(t, dirs)
	}

	unconfigured := newControlPlane(t, Options{})
	_, err := unconfigured.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("a", 40)})
	assert.Equal(t, "live_target_unavailable", goaErrorName(err))

	_, err = cp.StartLiveTarget(context.Background(), &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("a", 40)})
	assert.EqualError(t, err, "authenticated principal is required")
}

func TestLiveTargetReplacementNeverReachesTwoTargets(t *testing.T) {
	t.Parallel()
	cp, root := newLiveControlPlane(t, "serve")
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	first, err := cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("a", 40)})
	require.NoError(t, err)
	oldProc := boundTargetForTest(cp).proc

	var wg sync.WaitGroup
	results := make(chan error, 40)
	stop := make(chan struct{})
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				_, err := draft(alice, cp, fakePromptID, "during replacement")
				select {
				case results <- err:
				default:
				}
			}
		}()
	}
	second, err := cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("b", 40)})
	close(stop)
	wg.Wait()
	close(results)
	require.NoError(t, err)
	for err := range results {
		if err == nil {
			continue
		}
		// A draft during the replacement either reached the old target before
		// it was unbound, or found no target bound; nothing else.
		allowed := goaErrorName(err) == "no_live_target" ||
			goaErrorName(err) == "update_not_confirmed" || goaErrorName(err) == "live_target_ended"
		assert.True(t, allowed, "unexpected draft error during replacement: %v", err)
	}
	select {
	case <-oldProc.Done():
	default:
		t.Fatal("the first target is still running after the replacement")
	}
	assert.NotEqual(t, first.URL, second.URL)
	dirs, err := verifyrun.LeftoverLiveDirs(root)
	require.NoError(t, err)
	assert.Len(t, dirs, 1, "only the second target's directory remains")
	_, err = draft(alice, cp, fakePromptID, "after replacement")
	require.NoError(t, err)
	assert.Equal(t, "after replacement", lastText(t, second.URL))
}

func TestCloseStopsTheLiveTarget(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	require.NoError(t, err)
	cardsDir := t.TempDir()
	root := LiveRoot(cardsDir)
	cp, err := newControlPlaneFixture(buildFixtureOptions(t, Options{BuildCacheDir: t.TempDir(),
		CardsDir:     cardsDir,
		Verification: &VerificationConfig{RunsDir: t.TempDir()},
		Live:         &LiveConfig{Command: []string{self}, Env: append(os.Environ(), liveTargetModeEnv+"=serve")},
	}))
	require.NoError(t, err)
	seedLiveChange(t, cp)
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	_, err = cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("a", 40)})
	require.NoError(t, err)
	proc := boundTargetForTest(cp).proc
	require.NoError(t, cp.Close())
	select {
	case <-proc.Done():
	default:
		t.Fatal("Close left the live target running")
	}
	dirs, err := verifyrun.LeftoverLiveDirs(root)
	require.NoError(t, err)
	assert.Empty(t, dirs)
}

func TestCloseEndsAStartInProgressAndRefusesLaterStarts(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	require.NoError(t, err)
	cardsDir := t.TempDir()
	cp, err := newControlPlaneFixture(buildFixtureOptions(t, Options{BuildCacheDir: t.TempDir(),
		CardsDir:     cardsDir,
		Verification: &VerificationConfig{RunsDir: t.TempDir()},
		Live: &LiveConfig{Command: []string{self}, Env: append(os.Environ(), liveTargetModeEnv+"=prepare-hangs"),
			StartTimeout: time.Hour},
	}))
	require.NoError(t, err)
	seedLiveChange(t, cp)
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	first := make(chan error, 1)
	go func() {
		_, err := cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("a", 40)})
		first <- err
	}()
	require.Eventually(t, func() bool {
		dirs, err := verifyrun.LeftoverLiveDirs(LiveRoot(cardsDir))
		return err == nil && len(dirs) == 1
	}, 30*time.Second, 20*time.Millisecond, "the first start is preparing")
	queued := make(chan error, 1)
	go func() {
		_, err := cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("b", 40)})
		queued <- err
	}()

	closed := time.Now()
	require.NoError(t, cp.Close())
	assert.Less(t, time.Since(closed), 30*time.Second, "Close does not wait for the build to finish")
	assert.Equal(t, "live_target_failed", goaErrorName(<-first), "the start in progress ended")
	assert.Equal(t, "live_target_unavailable", goaErrorName(<-queued), "a queued start is refused before launching")
	_, err = cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("c", 40)})
	assert.Equal(t, "live_target_unavailable", goaErrorName(err), "a start after Close is refused")
	dirs, err := verifyrun.LeftoverLiveDirs(LiveRoot(cardsDir))
	require.NoError(t, err)
	assert.Empty(t, dirs, "nothing was launched after Close and the canceled start was cleaned up")
}

func TestAFailedStopKeepsTheOwnerAndStartsNoOtherTarget(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("making a stop fail needs macOS's chflags")
	}
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	self, err := os.Executable()
	require.NoError(t, err)
	cardsDir := t.TempDir()
	cp, err := newControlPlaneFixture(buildFixtureOptions(t, Options{BuildCacheDir: t.TempDir(),
		CardsDir:     cardsDir,
		Verification: &VerificationConfig{RunsDir: t.TempDir()},
		Live:         &LiveConfig{Command: []string{self}, Env: append(os.Environ(), liveTargetModeEnv+"=serve")},
	}))
	require.NoError(t, err)
	t.Cleanup(func() {
		matches, globErr := filepath.Glob(filepath.Join(LiveRoot(cardsDir), "live-*", "tmp", "immutable"))
		assert.NoError(t, globErr)
		for _, pinned := range matches {
			assert.NoError(t, exec.Command("chflags", "nouchg", pinned).Run())
		}
		if closeErr := cp.Close(); closeErr != nil {
			t.Logf("close retained target during cleanup: %v", closeErr)
		}
		assert.NoError(t, os.RemoveAll(cardsDir))
	})
	seedLiveChange(t, cp)
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	_, err = cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("a", 40)})
	require.NoError(t, err)
	lt := boundTargetForTest(cp)
	require.NotNil(t, lt)
	// An immutable file makes removing the live directory fail, so Stop
	// cannot confirm the cleanup.
	pinned := filepath.Join(lt.proc.Dir(), "tmp", "immutable")
	require.NoError(t, os.WriteFile(pinned, []byte("x"), 0o600))
	require.NoError(t, exec.Command("chflags", "uchg", pinned).Run())

	_, err = cp.StopLiveTarget(alice, &genhighbay.StopLiveTargetPayload{CandidateCommit: strings.Repeat("a", 40)})
	assert.Equal(t, "live_target_stop_failed", goaErrorName(err))
	assert.NotContains(t, err.Error(), cardsDir, "the public error names no private directory")
	_, err = cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("b", 40)})
	assert.Equal(t, "live_target_failed", goaErrorName(err))
	assert.Contains(t, err.Error(), msgStopFailed)
	dirs, err := verifyrun.LeftoverLiveDirs(LiveRoot(cardsDir))
	require.NoError(t, err)
	require.Len(t, dirs, 1, "no second target was launched")
	resolvedDir, err := filepath.EvalSymlinks(dirs[0])
	require.NoError(t, err)
	assert.Equal(t, lt.proc.Dir(), resolvedDir, "the original target's directory remains")
	_, err = draft(alice, cp, fakePromptID, "x")
	assert.Equal(t, "no_live_target", goaErrorName(err), "drafts are unbound while stopping")

	// A diff admits a design evaluation, which creates the evaluator's
	// workspace, and fails on the incomplete snapshot.
	_, err = cp.Diff(alice, &genhighbay.DiffPayload{
		Old: &genhighbay.DesignSnapshot{Files: map[string]string{"design/design.go": "package design\n"}},
		New: &genhighbay.DesignSnapshot{Files: map[string]string{"design/design.go": "package design\n"}},
	})
	require.Error(t, err)
	require.Len(t, workspaces(t, filepath.Join(cardsDir, "designeval")), 1)

	err = cp.Close()
	require.Error(t, err, "Close reports the target it could not confirm stopped")
	assert.Empty(t, workspaces(t, filepath.Join(cardsDir, "designeval")), "Close still removes the evaluator's workspace")
	again := cp.Close()
	require.Error(t, again, "a later Close returns the same stop failure")
	assert.Equal(t, err.Error(), again.Error())
	_, err = newControlPlaneFixture(Options{CardsDir: cardsDir, WorkspaceDir: cp.initialWorkspaceRoot, Team: testTeamBinding()})
	require.ErrorContains(t, err, "is in use by another process", "the cards directory, which holds the live root, stays locked")
	_, err = cp.Diff(alice, &genhighbay.DiffPayload{
		Old: &genhighbay.DesignSnapshot{Files: map[string]string{}}, New: &genhighbay.DesignSnapshot{Files: map[string]string{}},
	})
	require.ErrorContains(t, err, "design evaluator is closed")
}

// workspaces lists the design evaluator workspaces in dir.
func workspaces(t *testing.T, dir string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, "highbay-designeval-work-*"))
	require.NoError(t, err)
	return matches
}

func TestTargetMessagesNeverReachCallers(t *testing.T) {
	t.Parallel()
	cp, _ := newLiveControlPlane(t, "leaky")
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	_, err := cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("a", 40)})
	require.NoError(t, err)
	args, err := json.Marshal(map[string]string{"prompt_id": fakePromptID, "new_content": "x"})
	require.NoError(t, err)

	srv := httptest.NewServer(NewHTTPHandler(cp, workflowAuthenticator(map[string]Principal{"tok": {ID: "alice@example.com"}})))
	defer srv.Close()
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/sandbox/draft", strings.NewReader(string(args)))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer tok-builder")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusUnprocessableEntity, resp.StatusCode)

	adapter := genmcpadapter.NewMCPAdapter(genhighbay.NewEndpoints(cp), nil)
	call, err := adapter.ToolsCall(alice, &genmcpadapter.ToolsCallPayload{Name: "draft_override", Arguments: args})
	var mcpText string
	if err != nil {
		mcpText = err.Error()
	} else {
		b, merr := json.Marshal(call)
		require.NoError(t, merr)
		mcpText = string(b)
	}
	for _, secret := range []string{"/private/secret/path", "abc123", "10.0.0.1"} {
		assert.NotContains(t, string(body), secret, "HTTP body")
		assert.NotContains(t, mcpText, secret, "MCP result")
	}
	assert.Contains(t, string(body), "does not render")
}

// TestDraftWithNoLiveTargetNamesTheStepThatEnablesIt verifies that a
// prompt_template draft is refused with the declared no_live_target error,
// which names start_live_target, whether or not the server can start live
// targets, over the Go service, HTTP (409 with the goa-error name) and MCP.
func TestDraftWithNoLiveTargetNamesTheStepThatEnablesIt(t *testing.T) {
	t.Parallel()
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerBuilder})
	cases := []struct {
		name string
		cp   func(t *testing.T) *ControlPlane
	}{
		{name: "no live settings", cp: func(t *testing.T) *ControlPlane { return newControlPlane(t, Options{}) }},
		{name: "live settings but no target started", cp: func(t *testing.T) *ControlPlane {
			cp, _ := newLiveControlPlane(t, "serve")
			return cp
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cp := tc.cp(t)
			_, err := draft(alice, cp, fakePromptID, "x")
			assert.Equal(t, "no_live_target", goaErrorName(err))
			assert.ErrorContains(t, err, "start_live_target", "the error names the step that enables drafts")

			args, err := json.Marshal(map[string]string{"prompt_id": fakePromptID, "new_content": "x"})
			require.NoError(t, err)
			srv := httptest.NewServer(NewHTTPHandler(cp, workflowAuthenticator(map[string]Principal{"tok": {ID: "alice@example.com"}})))
			defer srv.Close()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/sandbox/draft", strings.NewReader(string(args)))
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer tok-builder")
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.Equal(t, http.StatusConflict, resp.StatusCode)
			assert.Equal(t, "no_live_target", resp.Header.Get("goa-error"))
			assert.Contains(t, string(body), "start_live_target")

			adapter := genmcpadapter.NewMCPAdapter(genhighbay.NewEndpoints(cp), nil)
			call, err := adapter.ToolsCall(alice, &genmcpadapter.ToolsCallPayload{Name: "draft_override", Arguments: args})
			require.NoError(t, err, "a declared error is a tool result, not a transport or protocol error")
			complete, ok := call.Outcome.AsComplete()
			require.True(t, ok)
			require.NotNil(t, complete.IsError)
			assert.True(t, *complete.IsError, "the tool result is marked as an error")
			require.NotEmpty(t, complete.Content)
			require.NotNil(t, complete.Content[0].Text)
			assert.Contains(t, *complete.Content[0].Text, msgNoLiveTarget, "the MCP caller sees the declared message, which names the enabling step")
		})
	}
}

// TestLiveTargetVersionsMustNotBeBlank verifies that the generated client
// refuses a version the target answers that is blank or longer than 256
// characters, counted in characters, as an unconfirmed draft listed at the
// version of its text, and passes any other opaque version through unchanged.
func TestLiveTargetVersionsMustNotBeBlank(t *testing.T) {
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	cases := []struct {
		name    string
		version string
		valid   bool
	}{
		{name: "empty", version: ""},
		{name: "ordinary whitespace", version: " \t\n"},
		{name: "vertical tab", version: "\v"},
		{name: "no-break space", version: "\u00a0"},
		{name: "ideographic space", version: "\u3000"},
		{name: "opaque ASCII", version: "v1", valid: true},
		{name: "opaque Unicode", version: "版本-α\u00a01", valid: true},
		{name: "a 71-character digest", version: "sha256:" + strings.Repeat("0", 64), valid: true},
		{name: "256 characters", version: strings.Repeat("v", 256), valid: true},
		{name: "256 characters of three bytes each", version: strings.Repeat("版", 256), valid: true},
		{name: "257 characters", version: strings.Repeat("v", 257)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(liveTargetVersionEnv, tc.version)
			cp, _ := newLiveControlPlane(t, "version")
			_, err := cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("a", 40)})
			require.NoError(t, err)
			out, err := draft(alice, cp, fakePromptID, "x")
			if !tc.valid {
				assert.Equal(t, "update_not_confirmed", goaErrorName(err), "the generated client rejects the version")
				prompts := readRunning(t, cp).Prompts
				require.Len(t, prompts, 1, "the target may use the text")
				assert.Equal(t, textVersion("x"), prompts[0].Version)
				assert.False(t, prompts[0].Confirmed)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.version, out.PromptVersion, "an opaque version is passed through unchanged")
			prompts := readRunning(t, cp).Prompts
			assert.Equal(t, tc.version, prompts[0].Version)
			_, err = draft(alice, cp, fakePromptID, "x")
			require.NoError(t, err)
			assert.Equal(t, prompts, readRunning(t, cp).Prompts, "the same text sent again changes nothing")
		})
	}
}

func TestServersWithDifferentCardsDirectoriesNeverSeeEachOthersTargets(t *testing.T) {
	t.Parallel()
	a, rootA := newLiveControlPlane(t, "serve")
	_, rootB := newLiveControlPlane(t, "serve")
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	_, err := a.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("a", 40)})
	require.NoError(t, err)
	dirsA, err := verifyrun.LeftoverLiveDirs(rootA)
	require.NoError(t, err)
	require.Len(t, dirsA, 1)
	dirsB, err := verifyrun.LeftoverLiveDirs(rootB)
	require.NoError(t, err)
	assert.Empty(t, dirsB, "B lists nothing of A's active target")
}

func TestToolsListWarnsThatStartingDiscardsTheRunningTargetsDrafts(t *testing.T) {
	t.Parallel()
	cp, _ := newLiveControlPlane(t, "serve")
	adapter := genmcpadapter.NewMCPAdapter(genhighbay.NewEndpoints(cp), nil)
	res, err := adapter.ToolsList(context.Background(), &genmcpadapter.ToolsListPayload{})
	require.NoError(t, err)
	descriptions := map[string]string{}
	for _, tool := range res.Tools {
		if tool.Description != nil {
			descriptions[tool.Name] = *tool.Description
		}
	}
	start := descriptions["start_live_target"]
	assert.Contains(t, start, "A refusal preserves a running target")
	assert.Contains(t, start, "An accepted replacement discards its prompt drafts even if the new start fails")
	assert.Contains(t, start, "Commit prompt text to preserve it")
	assert.Contains(t, descriptions["stop_live_target"], "discards every prompt draft applied to it")
}

func TestAStartThatFailsBeforeReadyAndCannotBeCleanedUpKeepsItsOwner(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" {
		t.Skip("making a stop fail needs macOS's chflags")
	}
	self, err := os.Executable()
	require.NoError(t, err)
	cardsDir := t.TempDir()
	cp, err := newControlPlaneFixture(buildFixtureOptions(t, Options{BuildCacheDir: t.TempDir(),
		CardsDir:     cardsDir,
		Verification: &VerificationConfig{RunsDir: t.TempDir()},
		Live:         &LiveConfig{Command: []string{self}, Env: append(os.Environ(), liveTargetModeEnv+"=fail-pinned")},
	}))
	require.NoError(t, err)
	t.Cleanup(func() {
		matches, err := filepath.Glob(filepath.Join(LiveRoot(cardsDir), "live-*", "tmp", "immutable"))
		assert.NoError(t, err)
		for _, m := range matches {
			assert.NoError(t, exec.Command("chflags", "nouchg", m).Run())
		}
		if closeErr := cp.Close(); closeErr != nil {
			t.Logf("close retained target during cleanup: %v", closeErr)
		}
		assert.NoError(t, os.RemoveAll(cardsDir))
	})
	seedLiveChange(t, cp)
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})

	_, err = cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("a", 40)})
	assert.Equal(t, "live_target_failed", goaErrorName(err))
	assert.Contains(t, err.Error(), msgStopFailed)
	assert.Equal(t, genhighbay.LiveTargetLifecycleKindNotConfirmedStopped, cp.liveTargetState().Kind(),
		"a start whose processes may still run is not shown as a finished failure")
	dirs, err := verifyrun.LeftoverLiveDirs(LiveRoot(cardsDir))
	require.NoError(t, err)
	require.Len(t, dirs, 1)

	_, err = cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("b", 40)})
	assert.Equal(t, "live_target_failed", goaErrorName(err))
	again, err := verifyrun.LeftoverLiveDirs(LiveRoot(cardsDir))
	require.NoError(t, err)
	assert.Equal(t, dirs, again, "no second target was launched")
	_, err = cp.StopLiveTarget(alice, &genhighbay.StopLiveTargetPayload{CandidateCommit: strings.Repeat("a", 40)})
	assert.Equal(t, "live_target_stop_failed", goaErrorName(err), "the owner is still known")
	require.Error(t, cp.Close())
	_, err = newControlPlaneFixture(Options{CardsDir: cardsDir, WorkspaceDir: cp.initialWorkspaceRoot, Team: testTeamBinding()})
	require.ErrorContains(t, err, "is in use by another process", "the cards directory stays locked")
}

func TestAStartThatTimesOutSaysSo(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	require.NoError(t, err)
	cardsDir := t.TempDir()
	cp, err := newControlPlaneFixture(buildFixtureOptions(t, Options{BuildCacheDir: t.TempDir(),
		CardsDir:     cardsDir,
		Verification: &VerificationConfig{RunsDir: t.TempDir()},
		Live: &LiveConfig{Command: []string{self}, Env: append(os.Environ(), liveTargetModeEnv+"=prepare-hangs"),
			StartTimeout: 300 * time.Millisecond},
	}))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, cp.Close()) })
	seedLiveChange(t, cp)
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	_, err = cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("a", 40)})
	assert.Equal(t, "live_target_failed", goaErrorName(err))
	assert.Contains(t, err.Error(), "did not become ready within the configured start timeout (300ms)")
	assert.NotContains(t, err.Error(), "commit exists")
	dirs, err := verifyrun.LeftoverLiveDirs(LiveRoot(cardsDir))
	require.NoError(t, err)
	assert.Empty(t, dirs)
}

func TestLiveTargetAnsweringForAnotherPromptIsNotConfirmed(t *testing.T) {
	t.Parallel()
	cp, _ := newLiveControlPlane(t, "other-prompt")
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	_, err := cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("a", 40)})
	require.NoError(t, err)
	out, err := draft(alice, cp, fakePromptID, "x")
	assert.Nil(t, out, "no applied-success result")
	assert.Equal(t, "update_not_confirmed", goaErrorName(err))
	for _, secret := range []string{"/private/secret/path", "abc123"} {
		assert.NotContains(t, err.Error(), secret, "the untrusted response ID is not echoed")
	}
}

// TestGetLiveTargetFollowsEachTransition verifies the live target read
// through a real fake target's life: none before a start; running with its
// commit, address and start time and no prompts; one entry per prompt whose
// draft was accepted, a second draft replacing it and refused drafts adding
// nothing; ended once the target ends by itself; a later target with a later
// start time and no entries; and none after a stop. Over HTTP the read
// carries the version in force but never the drafted text, and no span the
// server recorded holds that text.
func TestGetLiveTargetFollowsEachTransition(t *testing.T) {
	t.Parallel()
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	self, err := os.Executable()
	require.NoError(t, err)
	cp := newControlPlane(t, buildFixtureOptions(t, Options{BuildCacheDir: t.TempDir(),
		TracerProvider: provider,
		Verification:   &VerificationConfig{RunsDir: t.TempDir()},
		Live: &LiveConfig{
			Command: []string{self}, Env: append(os.Environ(), liveTargetModeEnv+"=serve"),
			StartTimeout: time.Minute,
		},
	}))
	seedLiveChange(t, cp)
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	assert.Equal(t, genhighbay.LiveTargetLifecycleKindNone, cp.liveTargetState().Kind(), "no live target before a start")

	firstGateway, nextGateway := "127.0.0.1:4100", "127.0.0.1:4101"
	_, err = cp.ConfigureModel(alice, &genhighbay.ConfigureModelPayload{GatewayAddr: &firstGateway})
	require.NoError(t, err)
	commit := strings.Repeat("a", 40)
	res, err := cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: commit})
	require.NoError(t, err)
	running := readRunning(t, cp)
	assert.Equal(t, commit, running.CandidateCommit)
	assert.Equal(t, res.URL, running.URL)
	_, err = cp.ConfigureModel(alice, &genhighbay.ConfigureModelPayload{GatewayAddr: &nextGateway})
	require.NoError(t, err)
	model, ok := readRunning(t, cp).ActiveModel.Connection.AsGateway()
	require.True(t, ok)
	assert.Equal(t, firstGateway, model.GatewayAddr, "changing settings does not change the live candidate")
	firstStart := parseLiveTime(t, running.StartedAt)
	assert.Empty(t, running.Prompts, "no draft was accepted yet")

	const first, second = "Answer in French.", "Answer in Spanish."
	_, err = draft(alice, cp, fakePromptID, first)
	require.NoError(t, err)
	running = readRunning(t, cp)
	require.Len(t, running.Prompts, 1)
	assert.Equal(t, fakePromptID, running.Prompts[0].PromptID)
	assert.Equal(t, textVersion(first), running.Prompts[0].Version)
	assert.True(t, running.Prompts[0].Confirmed)
	firstSent := parseLiveTime(t, running.Prompts[0].SentAt)
	_, err = draft(alice, cp, fakePromptID, first)
	require.NoError(t, err)
	running = readRunning(t, cp)
	require.Len(t, running.Prompts, 1)
	assert.Equal(t, textVersion(first), running.Prompts[0].Version)
	assert.Equal(t, firstSent, parseLiveTime(t, running.Prompts[0].SentAt),
		"the same text sent again keeps the time it was first sent")
	_, err = draft(alice, cp, fakePromptID, second)
	require.NoError(t, err)
	_, err = draft(alice, cp, "homes.helper.unknown", "Hello.")
	assert.Equal(t, "prompt_not_found", goaErrorName(err))
	_, err = draft(alice, cp, fakePromptID, "Hello {{ .Name")
	assert.Equal(t, "invalid_prompt", goaErrorName(err))
	running = readRunning(t, cp)
	require.Len(t, running.Prompts, 1, "a second draft of a prompt replaces its entry, and refused drafts add none")
	assert.Equal(t, textVersion(second), running.Prompts[0].Version)
	assert.True(t, running.Prompts[0].Confirmed, "a refused draft leaves the wording in use confirmed")
	assert.False(t, parseLiveTime(t, running.Prompts[0].SentAt).Before(firstSent))

	srv := httptest.NewServer(NewHTTPHandler(cp, workflowAuthenticator(map[string]Principal{"tok": {ID: "alice@example.com"}})))
	defer srv.Close()
	status, body := getWithToken(t, srv.URL+"/live-target", "tok-builder")
	require.Equal(t, http.StatusOK, status, body)
	var read struct {
		LiveTarget struct {
			State   string `json:"state"`
			Prompts []struct {
				Version string `json:"version"`
			} `json:"prompts"`
		} `json:"live_target"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &read))
	assert.Equal(t, "running", read.LiveTarget.State)
	require.Len(t, read.LiveTarget.Prompts, 1)
	assert.Equal(t, textVersion(second), read.LiveTarget.Prompts[0].Version)
	for _, text := range []string{first, second} {
		assert.NotContains(t, body, text, "the read never returns prompt text")
		for _, span := range exporter.GetSpans().Snapshots() {
			assertSpanNeverContainsValue(t, span, text)
		}
	}

	lt := boundTargetForTest(cp)
	require.NotNil(t, lt)
	if resp, err := http.Post(res.URL+"/exit", "text/plain", nil); err == nil {
		require.NoError(t, resp.Body.Close())
	}
	require.Eventually(t, func() bool { return cp.liveTargetState().Kind() == genhighbay.LiveTargetLifecycleKindEnded },
		30*time.Second, 20*time.Millisecond, "a target that ended by itself retains an ended observation")
	<-lt.proc.Done()

	_, err = cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("b", 40)})
	require.NoError(t, err)
	running = readRunning(t, cp)
	model, ok = running.ActiveModel.Connection.AsGateway()
	require.True(t, ok)
	assert.Equal(t, nextGateway, model.GatewayAddr, "the replacement uses the saved model")
	assert.Empty(t, running.Prompts, "drafts end with the target that accepted them")
	assert.True(t, parseLiveTime(t, running.StartedAt).After(firstStart), "a later target has a later start time")
	_, err = cp.StopLiveTarget(alice, &genhighbay.StopLiveTargetPayload{CandidateCommit: strings.Repeat("a", 40)})
	assert.Equal(t, "conflict", goaErrorName(err), "the stop for the earlier candidate must refuse the replacement")
	assert.ErrorContains(t, err, "Candidate "+running.CandidateCommit+" is running now")
	assert.Equal(t, running.CandidateCommit, readRunning(t, cp).CandidateCommit)
	stopped, err := cp.StopLiveTarget(alice, &genhighbay.StopLiveTargetPayload{CandidateCommit: strings.Repeat("b", 40)})
	require.NoError(t, err)
	assert.True(t, stopped.Stopped)
	assert.Equal(t, genhighbay.LiveTargetLifecycleKindNone, cp.liveTargetState().Kind(), "a stopped target is shown as none")
}

// TestGetLiveTargetShowsAStartInProgressWithoutWaiting verifies that a
// start still building is read at once as starting, with its commit and when
// it began, although the start holds the live lock, and that it is shown as
// none once Close ends it.
func TestGetLiveTargetShowsAStartInProgressWithoutWaiting(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	require.NoError(t, err)
	cp, err := newControlPlaneFixture(buildFixtureOptions(t, Options{BuildCacheDir: t.TempDir(),
		CardsDir:     t.TempDir(),
		Verification: &VerificationConfig{RunsDir: t.TempDir()},
		Live: &LiveConfig{Command: []string{self}, Env: append(os.Environ(), liveTargetModeEnv+"=prepare-hangs"),
			StartTimeout: time.Hour},
	}))
	require.NoError(t, err)
	seedLiveChange(t, cp)
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	commit := strings.Repeat("a", 40)
	started := make(chan error, 1)
	before := time.Now()
	go func() {
		_, err := cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: commit})
		started <- err
	}()
	require.Eventually(t, func() bool { return cp.liveTargetState().Kind() == genhighbay.LiveTargetLifecycleKindStarting },
		30*time.Second, 20*time.Millisecond, "a start in progress is shown as starting")
	readAt := time.Now()
	res, err := cp.GetLiveTarget(alice)
	require.NoError(t, err)
	assert.Less(t, time.Since(readAt), time.Second, "the read does not wait for the start to finish")
	starting, ok := res.LiveTarget.AsStarting()
	require.True(t, ok)
	assert.Equal(t, commit, starting.CandidateCommit)
	assert.False(t, parseLiveTime(t, starting.Since).Before(before.Truncate(time.Second)))

	require.NoError(t, cp.Close())
	assert.Equal(t, "live_target_failed", goaErrorName(<-started))
	assert.Equal(t, genhighbay.LiveTargetLifecycleKindNone, cp.liveTargetState().Kind(), "the ended start is shown as none")
}

// TestGetLiveTargetShowsATargetNotConfirmedStopped verifies that a stop
// that cannot be confirmed shows the target as not confirmed stopped, with
// its commit and the step the server names, and that it stays so: a target's
// stop runs once, so a later stop and Close report the same failure and the
// read never claims none. Making the stop fail needs macOS's chflags, as
// TestAFailedStopKeepsTheOwnerAndStartsNoOtherTarget does.
func TestGetLiveTargetShowsATargetNotConfirmedStopped(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("making a stop fail needs macOS's chflags")
	}
	t.Setenv("TMPDIR", t.TempDir())
	self, err := os.Executable()
	require.NoError(t, err)
	cardsDir := t.TempDir()
	cp, err := newControlPlaneFixture(buildFixtureOptions(t, Options{BuildCacheDir: t.TempDir(),
		CardsDir:     cardsDir,
		Verification: &VerificationConfig{RunsDir: t.TempDir()},
		Live:         &LiveConfig{Command: []string{self}, Env: append(os.Environ(), liveTargetModeEnv+"=serve")},
	}))
	require.NoError(t, err)
	seedLiveChange(t, cp)
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	commit := strings.Repeat("a", 40)
	_, err = cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: commit})
	require.NoError(t, err)
	lt := boundTargetForTest(cp)
	require.NotNil(t, lt)
	// An immutable file makes removing the live directory fail, so Stop
	// cannot confirm the cleanup.
	pinned := filepath.Join(lt.proc.Dir(), "tmp", "immutable")
	require.NoError(t, os.WriteFile(pinned, []byte("x"), 0o600))
	require.NoError(t, exec.Command("chflags", "uchg", pinned).Run())
	t.Cleanup(func() {
		require.NoError(t, exec.Command("chflags", "nouchg", pinned).Run())
		require.NoError(t, os.RemoveAll(cardsDir))
	})

	for _, attempt := range []string{"the first stop", "a later stop"} {
		_, err = cp.StopLiveTarget(alice, &genhighbay.StopLiveTargetPayload{CandidateCommit: commit})
		assert.Equal(t, "live_target_stop_failed", goaErrorName(err), attempt)
		res, err := cp.GetLiveTarget(alice)
		require.NoError(t, err)
		stuck, ok := res.LiveTarget.AsNotConfirmedStopped()
		require.True(t, ok, "after %s the target is shown as not confirmed stopped", attempt)
		assert.Equal(t, commit, stuck.CandidateCommit)
		assert.Equal(t, msgStopFailed, stuck.Message)
	}
	require.Error(t, cp.Close(), "Close reports the target it could not confirm stopped")
	assert.Equal(t, genhighbay.LiveTargetLifecycleKindNotConfirmedStopped, cp.liveTargetState().Kind(), "Close does not claim the target stopped")
}

// readRunning reads the live target and requires it to be running.
func readRunning(t *testing.T, cp *ControlPlane) *genhighbay.RunningLiveTarget {
	t.Helper()
	res, err := cp.GetLiveTarget(WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "builder", Kind: CallerBuilder}))
	require.NoError(t, err)
	running, ok := res.LiveTarget.AsRunning()
	require.True(t, ok, "the live target is %s, want running", res.LiveTarget.Kind())
	return running
}

// parseLiveTime parses a time the live target read reports.
func parseLiveTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, value)
	require.NoError(t, err)
	return parsed
}

// textVersion is the version the fake target returns for text.
func textVersion(text string) string {
	sum := sha256.Sum256([]byte(text))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// getWithToken sends GET url with a bearer token and returns the status and
// body.
func getWithToken(t *testing.T, url, token string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	return resp.StatusCode, string(body)
}

// TestChangeListVersionFollowsTheLiveTarget verifies that the version the
// views page's waiting read compares changes when a live target starts,
// accepts a draft of new text, ends by itself and fails to start, stays the same when nothing
// about the target changes, and that a waiting read answers soon after a
// draft without the live target's part recording any span of its own.
func TestChangeListVersionFollowsTheLiveTarget(t *testing.T) {
	t.Parallel()
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	self, err := os.Executable()
	require.NoError(t, err)
	cp := newControlPlane(t, buildFixtureOptions(t, Options{BuildCacheDir: t.TempDir(),
		TracerProvider: provider,
		Verification:   &VerificationConfig{RunsDir: t.TempDir()},
		Live: &LiveConfig{
			Command: []string{self}, Env: append(os.Environ(), liveTargetModeEnv+"=serve"),
			StartTimeout: time.Minute,
		},
	}))
	cp.changesWait = 20 * time.Second
	cp.changesPoll = 20 * time.Millisecond
	seedLiveChange(t, cp)
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	version := func() string {
		list, err := cp.ListChanges(alice)
		require.NoError(t, err)
		return list.Version
	}
	idle := version()
	assert.Equal(t, idle, version(), "nothing changed, so the version stays")

	res, err := cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("a", 40)})
	require.NoError(t, err)
	started := version()
	assert.NotEqual(t, idle, started, "a started target changes the version")
	_, err = draft(alice, cp, fakePromptID, "Answer in French.")
	require.NoError(t, err)
	drafted := version()
	assert.NotEqual(t, started, drafted, "an accepted draft changes the version")
	_, err = draft(alice, cp, fakePromptID, "Hello {{ .Name")
	assert.Equal(t, "invalid_prompt", goaErrorName(err))
	assert.Equal(t, drafted, version(), "a refused draft leaves the version")

	exporter.Reset()
	waited := make(chan *genhighbay.ChangeListVersion, 1)
	go func() {
		out, err := cp.WaitForChanges(alice, &genhighbay.WaitForChangesPayload{Since: drafted})
		assert.NoError(t, err)
		waited <- out
	}()
	time.Sleep(100 * time.Millisecond)
	_, err = draft(alice, cp, fakePromptID, "Answer in Spanish.")
	require.NoError(t, err)
	select {
	case out := <-waited:
		assert.NotEqual(t, drafted, out.Version, "the waiting read answers with the new version")
	case <-time.After(5 * time.Second):
		t.Fatal("the waiting read did not answer a draft within 5 seconds")
	}
	for _, span := range exporter.GetSpans().Snapshots() {
		assert.Contains(t, []string{waitForChangesSpan, "controlplane.draft_live"}, span.Name(),
			"the live target's part of the version records no span")
	}

	redrafted := version()
	if resp, err := http.Post(res.URL+"/exit", "text/plain", nil); err == nil {
		require.NoError(t, resp.Body.Close())
	}
	require.Eventually(t, func() bool { return cp.liveTargetState().Kind() == genhighbay.LiveTargetLifecycleKindEnded },
		30*time.Second, 20*time.Millisecond)
	assert.NotEqual(t, redrafted, version(), "a target that ended changes the version")

	// A stop and a new start of the same commit, between two reads of the
	// version, still change it: only the start time tells the targets apart.
	_, err = cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("a", 40)})
	require.NoError(t, err)
	before := version()
	_, err = cp.StopLiveTarget(alice, &genhighbay.StopLiveTargetPayload{CandidateCommit: strings.Repeat("a", 40)})
	require.NoError(t, err)
	_, err = cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("a", 40)})
	require.NoError(t, err)
	assert.NotEqual(t, before, version(), "a new target of the same commit changes the version")
	_, err = cp.StopLiveTarget(alice, &genhighbay.StopLiveTargetPayload{CandidateCommit: strings.Repeat("a", 40)})
	require.NoError(t, err)

	cp.liveMu.Lock()
	cp.liveCommand = []string{filepath.Join(t.TempDir(), "missing-executor")}
	cp.liveMu.Unlock()
	for _, attempt := range []string{"a start that failed", "a later start of the same commit that failed"} {
		before = version()
		_, err = cp.StartLiveTarget(alice, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("a", 40)})
		assert.Equal(t, "live_target_failed", goaErrorName(err))
		assert.NotEqual(t, before, version(), "%s changes the version", attempt)
	}
}

// TestStoredEvaluatorLiveTargetSurvivesDrop verifies the real live-target
// consumer before a build and after the user drops it.
func TestStoredEvaluatorLiveTargetSurvivesDrop(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	require.NoError(t, err)
	cp := newBuildControlPlane(t, Options{BuildCacheDir: t.TempDir(),
		Verification: &VerificationConfig{RunsDir: t.TempDir()},
		Live:         &LiveConfig{Command: []string{self}, Env: append(os.Environ(), liveTargetModeEnv+"=serve"), StartTimeout: time.Minute},
	})
	seedLiveChange(t, cp)
	user := asCaller("alice@example.com", CallerUser)
	payload := &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("a", 40)}
	_, err = cp.StartLiveTarget(user, payload)
	require.NoError(t, err)
	_, err = cp.StopLiveTarget(user, &genhighbay.StopLiveTargetPayload{CandidateCommit: payload.CandidateCommit})
	require.NoError(t, err)
	card := mustGetChange(t, cp, user, liveTestChangeID)
	first := saveAssignedBuildFixture(t, cp, card)
	_, err = cp.DropBuild(user, &genhighbay.DropBuildPayload{ChangeID: liveTestChangeID, StartedAt: first.StartedAt.Format(time.RFC3339Nano)})
	require.NoError(t, err)
	_, err = cp.StartLiveTarget(user, payload)
	require.NoError(t, err)
	_, err = cp.StopLiveTarget(user, &genhighbay.StopLiveTargetPayload{CandidateCommit: payload.CandidateCommit})
	require.NoError(t, err)
}

// TestMultiServiceLiveTargetRoutingAndStatus verifies end-to-end multi-service
// live target registration, GetLiveTarget Services reporting, explicit
// service_key routing, unique omitted service_key auto-routing, duplicate
// prompt_id ambiguity refusal (invalid_prompt), blank service_key refusal,
// unknown service refusal (prompt_not_found), and independent per-(service_key, prompt_id) drafts.
func TestMultiServiceLiveTargetRoutingAndStatus(t *testing.T) {
	t.Parallel()
	cp, _ := newLiveControlPlane(t, "multi-service")
	user := asCaller("alice@example.com", CallerUser)
	commit := strings.Repeat("b", 40)

	started, err := cp.StartLiveTarget(user, &genhighbay.StartLiveTargetPayload{
		ChangeID: liveTestChangeID, CandidateCommit: commit,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		_, stopErr := cp.StopLiveTarget(user, &genhighbay.StopLiveTargetPayload{CandidateCommit: commit})
		assert.NoError(t, stopErr)
	})
	assert.NotEmpty(t, started.URL)

	status, err := cp.GetLiveTarget(user)
	require.NoError(t, err)
	running, ok := status.LiveTarget.AsRunning()
	require.True(t, ok)
	require.Len(t, running.Services, 3)
	assert.Equal(t, "audit", running.Services[0].ServiceKey)
	assert.Empty(t, running.Services[0].AvailablePrompts)
	assert.NotNil(t, running.Services[0].AvailablePrompts)
	assert.Equal(t, "intake", running.Services[1].ServiceKey)
	assert.Equal(t, []string{"shared.system", "intake.route"}, running.Services[1].AvailablePrompts)
	assert.Equal(t, "triage", running.Services[2].ServiceKey)
	assert.Equal(t, []string{"shared.system", "triage.plan"}, running.Services[2].AvailablePrompts)
	assert.Equal(t, running.Services[1].URL, running.URL)

	readLast := func(baseURL string) string {
		t.Helper()
		resp, gErr := http.Get(baseURL + "/last")
		require.NoError(t, gErr)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		b, rErr := io.ReadAll(resp.Body)
		require.NoError(t, rErr)
		return string(b)
	}
	draftWithService := func(svc, promptID, content string) (*genhighbay.DraftOverrideResult, error) {
		p := &genhighbay.DraftOverridePayload{
			PromptID:   promptID,
			NewContent: content,
		}
		if svc != "" {
			p.ServiceKey = &svc
		}
		return cp.DraftOverride(user, p)
	}

	// 1. Omitted service_key with ambiguous prompt_id -> invalid_prompt naming both services.
	_, err = draftWithService("", "shared.system", "Ambiguous text")
	require.Error(t, err)
	assert.Equal(t, "invalid_prompt", goaErrorName(err))
	assert.ErrorContains(t, err, "intake, triage")
	assert.Empty(t, readLast(running.Services[1].URL))
	assert.Empty(t, readLast(running.Services[2].URL))

	// 2. HTTP refuses a blank service_key before routing a unique prompt.
	srv := httptest.NewServer(NewHTTPHandler(cp, workflowAuthenticator(map[string]Principal{"tok": {ID: "alice@example.com"}})))
	t.Cleanup(srv.Close)
	httpStatus, body := postJSON(t, srv.URL+"/sandbox/draft", "tok",
		`{"service_key":"   ","prompt_id":"triage.plan","new_content":"Blank svc"}`)
	assert.Equal(t, http.StatusBadRequest, httpStatus, body)
	assert.Contains(t, body, "service_key")
	_, err = draftWithService("ghost", "shared.system", "Nope")
	require.Error(t, err)
	assert.Equal(t, "prompt_not_found", goaErrorName(err))
	_, err = draftWithService("audit", "triage.plan", "Nope")
	require.Error(t, err)
	assert.Equal(t, "prompt_not_found", goaErrorName(err))

	// 3. Explicit service_key routes shared.system independently to intake and triage.
	vBefore, err := cp.ListChanges(user)
	require.NoError(t, err)
	rIntake, err := draftWithService("intake", "shared.system", "Intake prompt v1")
	require.NoError(t, err)
	assert.NotEmpty(t, rIntake.PromptVersion)
	assert.Equal(t, "Intake prompt v1", readLast(running.Services[1].URL))
	assert.Empty(t, readLast(running.Services[2].URL))

	vAfterIntake, err := cp.ListChanges(user)
	require.NoError(t, err)
	assert.NotEqual(t, vBefore.Version, vAfterIntake.Version)

	rTriage, err := draftWithService("triage", "shared.system", "Triage prompt v1")
	require.NoError(t, err)
	assert.NotEmpty(t, rTriage.PromptVersion)
	assert.Equal(t, "Intake prompt v1", readLast(running.Services[1].URL))
	assert.Equal(t, "Triage prompt v1", readLast(running.Services[2].URL))

	// 4. Omitted service_key with unique prompt_id auto-routes to triage.
	rUnique, err := draftWithService("", "triage.plan", "Plan prompt v1")
	require.NoError(t, err)
	assert.NotEmpty(t, rUnique.PromptVersion)
	assert.Equal(t, "Plan prompt v1", readLast(running.Services[2].URL))

	// 5. RunningLiveTarget.Prompts records all three entries sorted by (service_key, prompt_id).
	status, err = cp.GetLiveTarget(user)
	require.NoError(t, err)
	running, ok = status.LiveTarget.AsRunning()
	require.True(t, ok)
	require.Len(t, running.Prompts, 3)
	require.NotNil(t, running.Prompts[0].ServiceKey)
	assert.Equal(t, "intake", *running.Prompts[0].ServiceKey)
	assert.Equal(t, "shared.system", running.Prompts[0].PromptID)
	require.NotNil(t, running.Prompts[1].ServiceKey)
	assert.Equal(t, "triage", *running.Prompts[1].ServiceKey)
	assert.Equal(t, "shared.system", running.Prompts[1].PromptID)
	require.NotNil(t, running.Prompts[2].ServiceKey)
	assert.Equal(t, "triage", *running.Prompts[2].ServiceKey)
	assert.Equal(t, "triage.plan", running.Prompts[2].PromptID)
}

// serveMultiServiceFakeTargets starts three independent loopback prompt servers
// (intake, triage, audit) and prints a multi-service suite.LiveReady line.
func serveMultiServiceFakeTargets() int {
	key := os.Getenv(suite.LiveKeyEnv)
	specs := []struct {
		name    string
		prompts []string
	}{
		{name: "intake", prompts: []string{"shared.system", "intake.route"}},
		{name: "triage", prompts: []string{"shared.system", "triage.plan"}},
		{name: "audit", prompts: []string{}},
	}
	services := make(map[string]suite.LiveService, len(specs))
	var listeners []net.Listener
	var handlers []http.Handler
	for _, sp := range specs {
		target := &fakeTarget{key: key, allowed: sp.prompts}
		mux := goahttp.NewMuxer()
		srv := genpromptsserver.New(genprompts.NewEndpoints(target), mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil)
		genpromptsserver.Mount(mux, srv)
		root := http.NewServeMux()
		root.Handle("/prompts/", mux)
		root.HandleFunc("GET /last", func(w http.ResponseWriter, _ *http.Request) {
			target.mu.Lock()
			defer target.mu.Unlock()
			fmt.Fprint(w, target.last)
		})
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return 2
		}
		services[sp.name] = suite.LiveService{
			URL:       "http://" + ln.Addr().String(),
			PromptIDs: sp.prompts,
		}
		listeners = append(listeners, ln)
		handlers = append(handlers, root)
	}
	ready := suite.LiveReady{URL: services["intake"].URL, Services: services}
	if err := json.NewEncoder(os.Stdout).Encode(ready); err != nil {
		return 2
	}
	errCh := make(chan error, len(listeners))
	for i, ln := range listeners {
		go func(l net.Listener, h http.Handler) {
			errCh <- http.Serve(l, h)
		}(ln, handlers[i])
	}
	<-errCh
	return 0
}
