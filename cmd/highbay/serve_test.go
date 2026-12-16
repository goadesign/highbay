package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"goa.design/goa-ai/features/model/gateway"
	"goa.design/goa-ai/runtime/agent/model"
	"google.golang.org/grpc"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/verify"
)

type (
	// scriptedModelProvider is a model.Provider served by a local model
	// gateway in tests, standing in for the model a live target plans with.
	// It answers every Complete call with an empty assistant text.
	scriptedModelProvider struct{}
)

func TestServeOptionsDerivesLiveTargetsFromVerification(t *testing.T) {
	isolateServeWorkspace(t)
	path := filepath.Join(t.TempDir(), "verification.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"candidate_repo":"/c","candidate_module":".","suite_module":".","binaries":{"app":"./cmd/app"},`+
		`"suite_repo":"/s","suite_commit":"`+strings.Repeat("a", 40)+`","suite_command":"./cmd/evals","timeout":"20m"}`), 0o600))
	require.NoError(t, runProjectSettings("verification", []string{"set", path}, io.Discard))
	opts, err := serveOptions([]string{"PATH=/bin", verify.BuildToolsDirEnv + "=/old/tools"})
	require.NoError(t, err)
	assert.Nil(t, opts.WrittenTestRuns, "stored verification settings leave no runs of written tests")
	require.NotNil(t, opts.Live)
	assert.Equal(t, opts.Verification.Command, opts.Live.Command)
	assert.Equal(t, 20*time.Minute, opts.Live.StartTimeout)
	toolsDir, err := testProjectRuntime().localBuildToolsDir()
	require.NoError(t, err)
	toolsEnv := verify.BuildToolsDirEnv + "=" + toolsDir
	assert.Equal(t, []string{"PATH=/bin", toolsEnv}, opts.Live.Env,
		"the target gets the operator's tools directory and no project credentials")
	assert.Equal(t, []string{toolsEnv}, opts.VerificationEnv)
}

// TestServeOptionsBindsTheCheckHelperOnEveryServePath checks that both ways
// the project server finds its verification, stored verification settings and
// the workspace's starter, bind the check runner and its helper launcher.
// Projects of the same operator share compiled Go packages and keep separate
// Docker dependency inputs.
func TestServeOptionsBindsTheCheckHelperOnEveryServePath(t *testing.T) {
	self, err := selfCommand()
	require.NoError(t, err)
	verificationPath := filepath.Join(t.TempDir(), "verification.json")
	require.NoError(t, os.WriteFile(verificationPath, []byte(`{"candidate_repo":"/c","candidate_module":".","suite_module":".","binaries":{"app":"./cmd/app"},`+
		`"suite_repo":"/s","suite_commit":"`+strings.Repeat("a", 40)+`","suite_command":"./cmd/evals","timeout":"20m"}`), 0o600))
	cases := []struct {
		name string
	}{
		{name: "verification config"},
		{name: "workspace starter"},
	}
	isolateServeWorkspace(t)
	proxyDir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, os.Chmod(proxyDir, 0o700))
	t.Setenv("GOPRIVATE", "example.test")
	t.Setenv("GONOPROXY", "none")
	t.Setenv("GONOSUMDB", "example.test")
	var previousCache, previousBuildCache, sharedBuildCache string
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			t.Setenv("GOPROXY", "off")
			if tc.name == "verification config" {
				require.NoError(t, runProjectSettings("verification", []string{"set", verificationPath}, io.Discard))
			}
			opts, err := serveOptions(nil)
			require.NoError(t, err)
			assert.Contains(t, opts.GoProxyEnv, "GOPROXY=off")
			require.NotNil(t, opts.Checker)
			require.NotNil(t, opts.CheckHelper)
			operatorRoot := filepath.Dir(filepath.Dir(opts.CardsDir))
			assert.Equal(t, filepath.Join(operatorRoot, "build-cache"), opts.BuildCacheDir)
			assert.NoError(t, validateOperatorPrivateDir(opts.BuildCacheDir))
			if sharedBuildCache == "" {
				sharedBuildCache = opts.BuildCacheDir
			}
			assert.Equal(t, sharedBuildCache, opts.BuildCacheDir, "projects share compiled Go packages")
			cache := opts.CheckModuleCacheDir
			assert.Equal(t, filepath.Join(filepath.Dir(opts.CardsDir), "check-modcache"), cache)
			assert.NoError(t, validateOperatorPrivateDir(cache))
			assert.NotEqual(t, previousCache, cache, "projects keep separate dependency inputs")
			previousCache = cache
			checkBuildCache := opts.CheckBuildCacheDir
			assert.Equal(t, filepath.Join(filepath.Dir(opts.CardsDir), "check-gocache"), checkBuildCache)
			assert.NoError(t, validateOperatorPrivateDir(checkBuildCache))
			assert.NotEqual(t, previousBuildCache, checkBuildCache, "projects keep separate Linux Docker build caches")
			previousBuildCache = checkBuildCache
			marker := filepath.Join(cache, "retained")
			require.NoError(t, os.WriteFile(marker, []byte("input"), 0o600))
			buildMarker := filepath.Join(checkBuildCache, "retained")
			require.NoError(t, os.WriteFile(buildMarker, []byte("compiled"), 0o600))
			// A fresh server reads the new shell's Go settings, including
			// an explicit override of GOPRIVATE's direct-fetch default.
			t.Setenv("GOPROXY", "file://"+proxyDir)
			again, err := serveOptions(nil)
			require.NoError(t, err)
			assert.Subset(t, again.GoProxyEnv, []string{"GOPROXY=file://" + proxyDir, "GOPRIVATE=example.test", "GONOPROXY=none"})
			assert.Equal(t, cache, again.CheckModuleCacheDir)
			assert.Equal(t, checkBuildCache, again.CheckBuildCacheDir)
			assert.FileExists(t, marker, "recomposing the server preserves dependency inputs")
			assert.FileExists(t, buildMarker, "recomposing the server preserves Linux Docker build cache")
			cmd := opts.CheckHelper()
			assert.Equal(t, self[0], cmd.Path)
			assert.Equal(t, []string{self[0], "check-run"}, cmd.Args)
		})
	}
}

// TestServeOptionsStartLiveTargetsWithoutAModel composes the server from its
// environment after serve removed the provider families: live targets start
// from that environment, and no model is chosen until the highbay command
// hands settings over.
func TestServeOptionsStartLiveTargetsWithoutAModel(t *testing.T) {
	isolateServeWorkspace(t)
	opts, err := serveOptions([]string{"PATH=/bin"})
	require.NoError(t, err)
	assert.Nil(t, opts.Verification)
	assert.NotNil(t, opts.WrittenTestRuns)
	require.NotNil(t, opts.Live)
	assert.Len(t, opts.Live.Command, 1)
	assert.Equal(t, defaultProjectVerifyTimeout, opts.Live.StartTimeout)
	toolsDir, err := testProjectRuntime().localBuildToolsDir()
	require.NoError(t, err)
	toolsEnv := verify.BuildToolsDirEnv + "=" + toolsDir
	assert.Equal(t, []string{"PATH=/bin", toolsEnv}, opts.Live.Env)
	assert.Equal(t, []string{toolsEnv}, opts.VerificationEnv)
	opts.Team = fixtureWorkflowTeam("alice@example.com")
	cp, err := newControlPlaneFixture(opts)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cp.Close()) })
	read, err := cp.GetModelConnection(controlplane.WithPrincipal(context.Background(), controlplane.Principal{ID: "alice@example.com", Kind: controlplane.CallerUser}))
	require.NoError(t, err)
	assert.Equal(t, noChoice(), read.Connection)
}

// TestServeProposesWithoutAModelAndConfigureModelSwitchesTheLiveTargetModel
// starts the server without provider settings, proposes a change
// over authenticated HTTP with the caller's analysis (no model is needed),
// then switches the live-target model with POST /cp1/model: a provider whose
// settings were not handed over is refused with 422, and a gateway or a
// provider whose settings the highbay command handed over is accepted.
func TestServeProposesWithoutAModelAndConfigureModelSwitchesTheLiveTargetModel(t *testing.T) {
	isolateServeWorkspace(t)
	opts, err := serveOptions([]string{"PATH=/bin"})
	require.NoError(t, err)

	opts.Team = fixtureWorkflowTeam("operator@example.com")
	cp, err := newControlPlaneFixture(opts)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, cp.Close()) })
	auth := workflowAuthenticator(map[string]controlplane.Principal{
		"test-token": {ID: "operator@example.com"},
	})
	srv := httptest.NewServer(controlplane.NewHTTPHandler(cp, auth))
	t.Cleanup(srv.Close)
	post := func(path, body string) (int, []byte) {
		req, reqErr := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(body))
		require.NoError(t, reqErr)
		workflowAuthorization(req, "test-token")
		req.Header.Set("Content-Type", "application/json")
		resp, doErr := http.DefaultClient.Do(req)
		require.NoError(t, doErr)
		defer resp.Body.Close()
		var out bytes.Buffer
		_, readErr := out.ReadFrom(resp.Body)
		require.NoError(t, readErr)
		return resp.StatusCode, out.Bytes()
	}

	// 1. propose_change succeeds with the caller's analysis and no model.
	status, body := post("/changes/begin", `{"brief":"VIP customers get instant store credit up to $150."}`)
	require.Equal(t, http.StatusCreated, status, string(body))
	brief, err := genhighbay.DecodeBegunChange(body)
	require.NoError(t, err)
	status, body = post("/changes/propose", `{"change_id":"`+brief.ChangeID+`",`+
		`"analysis":{"summary":"Give VIP customers instant store credit up to $150.","ambiguities":[],`+
		`"examples":[{"scenario":"VIP refund under the limit","input_summary":"VIP customer, $120.00 total",`+
		`"expected_outcome":"Instant store credit, no manager approval","verification_kind":"deterministic"}],`+
		`"preserved_behaviors":["Non-VIP refunds over $50.00 still wait for a manager."]}}`)
	require.Equal(t, http.StatusOK, status, string(body))
	var card struct {
		Status          string  `json:"status"`
		Prompt          string  `json:"prompt"`
		ConfirmedBy     *string `json:"confirmed_by"`
		RequestRevision string  `json:"request_revision"`
		Examples        []struct {
			ID string `json:"id"`
		} `json:"examples"`
	}
	require.NoError(t, json.Unmarshal(body, &card))
	assert.Equal(t, controlplane.StatusNeedsConfirmation, card.Status)
	assert.Equal(t, "VIP customers get instant store credit up to $150.", card.Prompt)
	assert.Nil(t, card.ConfirmedBy)
	require.Len(t, card.Examples, 1)
	assert.Equal(t, "check_01", card.Examples[0].ID)
	assert.Regexp(t, regexp.MustCompile(`^[0-9a-f]{64}$`), card.RequestRevision)

	// 2. A direct provider whose settings were not handed over is refused with 422.
	status, body = post("/cp1/model", `{"provider":"openai","model_name":"gpt-5.4-mini"}`)
	var missingKeyBody struct {
		Message string `json:"message"`
		Fault   bool   `json:"fault"`
	}
	require.NoError(t, json.Unmarshal(body, &missingKeyBody))
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	assert.False(t, missingKeyBody.Fault)
	assert.Equal(t, "provider openai needs OPENAI_API_KEY: export it, with any OPENAI_ request settings it needs, in the shell your coding agent starts from and restart the agent, whose first Highbay tool call hands the settings over, or in a shell where you run highbay; the project server keeps running. Or choose a model gateway.", missingKeyBody.Message)

	// 3. A gateway address is accepted.
	status, body = post("/cp1/model", `{"gateway_addr":"127.0.0.1:9090"}`)
	require.Equal(t, http.StatusOK, status, string(body))
	var gwResult struct {
		Provider    *string `json:"provider"`
		ModelName   *string `json:"model_name"`
		GatewayAddr *string `json:"gateway_addr"`
	}
	require.NoError(t, json.Unmarshal(body, &gwResult))
	assert.Nil(t, gwResult.Provider)
	assert.Nil(t, gwResult.ModelName)
	require.NotNil(t, gwResult.GatewayAddr)
	assert.Equal(t, "127.0.0.1:9090", *gwResult.GatewayAddr)

	// 4. A provider and model name are accepted once the highbay command handed its settings over.
	_, err = cp.HandOverModelSettings(
		controlplane.WithPrincipal(context.Background(), controlplane.Principal{ID: "operator@example.com", CallerID: "management", Kind: controlplane.CallerManagement}),
		&genhighbay.HandOverModelSettingsPayload{Anthropic: map[string]string{"ANTHROPIC_API_KEY": "test-anthropic-key"}},
	)
	require.NoError(t, err)
	status, body = post("/cp1/model", `{"provider":"anthropic","model_name":"claude-sonnet-4-6"}`)
	require.Equal(t, http.StatusOK, status, string(body))
	var provResult struct {
		Provider    *string `json:"provider"`
		ModelName   *string `json:"model_name"`
		GatewayAddr *string `json:"gateway_addr"`
	}
	require.NoError(t, json.Unmarshal(body, &provResult))
	require.NotNil(t, provResult.Provider)
	require.NotNil(t, provResult.ModelName)
	assert.Equal(t, "anthropic", *provResult.Provider)
	assert.Equal(t, "claude-sonnet-4-6", *provResult.ModelName)
	assert.Nil(t, provResult.GatewayAddr)
}

func TestWriteServeStatusNamesTheBoundAddressAndOffFeatures(t *testing.T) {
	buildCache := t.TempDir()
	fixedSuite := verify.Plan{SuiteCommit: strings.Repeat("b", 40), ReportDir: "/var/lib/highbay/reports"}
	cases := []struct {
		name string
		addr *net.TCPAddr
		opts controlplane.Options
		want string
	}{
		{
			name: "loopback with only CP1 and CP2 preview on",
			addr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 51234},
			opts: controlplane.Options{CardsDir: ".highbay/cards"},
			want: `highbay: serving on http://127.0.0.1:51234
highbay: saving Change Cards in .highbay/cards
highbay: CP1 (propose_change, revise_change, confirm_intent, decline_revision, get_change): on
highbay: CP2 (preview_architecture): on
highbay: CP3 (draft_override, start_live_target): prompt drafts are unavailable (use highbay verification set, then call start_live_target with the confirmed change_id and a commit; or edit the prompt's source text, commit, and verify the commit)
highbay: CP4 (verify_change, get_verification, list_verifications): off (use highbay verification set, or run highbay verify on the CLI)
highbay: CP5 (approve_merge): off, because CP4 is off (use highbay verification set, or run highbay approve on the CLI)
`,
		},
		{
			name: "loopback with verification and promotion but no live targets",
			addr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8090},
			opts: controlplane.Options{BuildCacheDir: buildCache,
				CardsDir:        "/var/lib/highbay/cards",
				Verification:    &controlplane.VerificationConfig{RunsDir: "/var/lib/highbay/runs", Plan: fixedSuite},
				PromotionTarget: &releaseTarget{},
			},
			want: `highbay: serving on http://127.0.0.1:8090
highbay: saving Change Cards in /var/lib/highbay/cards
highbay: CP1 (propose_change, revise_change, confirm_intent, decline_revision, get_change): on
highbay: CP2 (preview_architecture): on
highbay: CP3 (draft_override, start_live_target): prompt drafts are unavailable (use highbay verification set, then call start_live_target with the confirmed change_id and a commit; or edit the prompt's source text, commit, and verify the commit)
highbay: CP4 (verify_change, get_verification, list_verifications): on with stored verification settings (runs in /var/lib/highbay/runs, reports in /var/lib/highbay/reports, build cache in ` + buildCache + `, evaluator suite commit ` + fixedSuite.SuiteCommit + `)
highbay: CP5 (approve_merge): on; approval also checks the release binaries the promotion settings name
`,
		},
	}
	cardsDir := t.TempDir()
	liveRoot := controlplane.LiveRoot(cardsDir)
	leftover := filepath.Join(liveRoot, "live-123")
	require.NoError(t, os.MkdirAll(leftover, 0o700))
	cases = append(cases, struct {
		name string
		addr *net.TCPAddr
		opts controlplane.Options
		want string
	}{
		name: "live targets with a directory an earlier serve left",
		addr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8090},
		opts: controlplane.Options{BuildCacheDir: buildCache,
			CardsDir:     cardsDir,
			Verification: &controlplane.VerificationConfig{RunsDir: "/var/lib/highbay/runs", Plan: fixedSuite},
			Live:         &controlplane.LiveConfig{},
		},
		want: `highbay: serving on http://127.0.0.1:8090
highbay: saving Change Cards in ` + cardsDir + `
highbay: CP1 (propose_change, revise_change, confirm_intent, decline_revision, get_change): on
highbay: CP2 (preview_architecture): on
highbay: CP3 (draft_override, start_live_target): prompt drafts are available once start_live_target runs a candidate commit for a confirmed change_id (live targets in ` + liveRoot + `)
highbay: CP3: an earlier project server using this cards directory left live target directory ` + leftover + `; its files were kept and may hold what its test program printed: remove it once its processes have stopped
highbay: CP4 (verify_change, get_verification, list_verifications): on with stored verification settings (runs in /var/lib/highbay/runs, reports in /var/lib/highbay/reports, build cache in ` + buildCache + `, evaluator suite commit ` + fixedSuite.SuiteCommit + `)
highbay: CP5 (approve_merge): on; no promotion settings are stored, so approval checks no release binaries
`,
	})
	suite := strings.Repeat("c", 40)
	cases = append(cases, struct {
		name string
		addr *net.TCPAddr
		opts controlplane.Options
		want string
	}{
		name: "project without stored settings runs each change's accepted tests",
		addr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8090},
		opts: controlplane.Options{BuildCacheDir: buildCache,
			CardsDir:        cardsDir,
			RunsDir:         "/work/ops/runs",
			WrittenTestRuns: &controlplane.WrittenTestRuns{ReportDir: "/work/ops/reports"},
			Live:            &controlplane.LiveConfig{},
		},
		want: `highbay: serving on http://127.0.0.1:8090
highbay: saving Change Cards in ` + cardsDir + `
highbay: CP1 (propose_change, revise_change, confirm_intent, decline_revision, get_change): on
highbay: CP2 (preview_architecture): on
highbay: CP3 (draft_override, start_live_target): prompt drafts are available once start_live_target runs a candidate commit for a confirmed change_id (live targets in ` + liveRoot + `)
highbay: CP3: an earlier project server using this cards directory left live target directory ` + leftover + `; its files were kept and may hold what its test program printed: remove it once its processes have stopped
highbay: CP4 (verify_change, get_verification, list_verifications): on with the tests accepted for each change's build (runs in /work/ops/runs, reports in /work/ops/reports, build cache in ` + buildCache + `)
highbay: CP5 (approve_merge): on; no promotion settings are stored, so approval checks no release binaries
`,
	})
	cases = append(cases, struct {
		name string
		addr *net.TCPAddr
		opts controlplane.Options
		want string
	}{
		name: "explicit configuration keeps its fixed suite commit",
		addr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8090},
		opts: controlplane.Options{BuildCacheDir: buildCache,
			CardsDir: "/srv/cards",
			Verification: &controlplane.VerificationConfig{
				RunsDir: "/srv/runs",
				Plan:    verify.Plan{SuiteCommit: suite, ReportDir: "/srv/reports"},
			},
		},
		want: `highbay: serving on http://127.0.0.1:8090
highbay: saving Change Cards in /srv/cards
highbay: CP1 (propose_change, revise_change, confirm_intent, decline_revision, get_change): on
highbay: CP2 (preview_architecture): on
highbay: CP3 (draft_override, start_live_target): prompt drafts are unavailable (use highbay verification set, then call start_live_target with the confirmed change_id and a commit; or edit the prompt's source text, commit, and verify the commit)
highbay: CP4 (verify_change, get_verification, list_verifications): on with stored verification settings (runs in /srv/runs, reports in /srv/reports, build cache in ` + buildCache + `, evaluator suite commit ` + suite + `)
highbay: CP5 (approve_merge): on; no promotion settings are stored, so approval checks no release binaries
`,
	})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			writeServeStatus(&out, tc.addr, tc.opts)
			assert.Equal(t, tc.want, out.String())
		})
	}
}

// Complete returns an empty assistant text.
func (*scriptedModelProvider) Complete(context.Context, *model.Request) (*model.Response, error) {
	return &model.Response{
		Content: []model.Message{{
			Role:  model.ConversationRoleAssistant,
			Parts: []model.Part{model.TextPart{}},
		}},
		StopReason: "stop",
	}, nil
}

// Stream is unused: callers of this provider only call Complete.
func (*scriptedModelProvider) Stream(context.Context, *model.Request) (model.Streamer, error) {
	return nil, errors.New("streaming is not scripted")
}

// startModelGateway serves provider through a Goa-AI model gateway on a
// loopback gRPC listener and returns its address. The server stops when the
// test ends.
func startModelGateway(t *testing.T, provider model.Provider) string {
	t.Helper()
	gw, err := gateway.NewServer(gateway.WithProvider(provider))
	require.NoError(t, err)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	grpcSrv := grpc.NewServer()
	gateway.RegisterGRPCServer(grpcSrv, gw)
	go func() { assert.NoError(t, grpcSrv.Serve(lis)) }()
	t.Cleanup(grpcSrv.Stop)
	return lis.Addr().String()
}

// noChoice returns the declared choice of no model.
func noChoice() genhighbay.ModelEndpoint {
	return genhighbay.NewModelEndpointNone(&genhighbay.ModelNone{})
}

// directChoice returns the declared choice of a direct provider and model.
func directChoice(provider, name string) genhighbay.ModelEndpoint {
	return genhighbay.NewModelEndpointDirect(&genhighbay.ModelDirect{Provider: provider, ModelName: name})
}

// gatewayChoice returns the declared choice of a model gateway.
func gatewayChoice(addr string) genhighbay.ModelEndpoint {
	return genhighbay.NewModelEndpointGateway(&genhighbay.ModelGateway{GatewayAddr: addr})
}
