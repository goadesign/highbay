// This file verifies client package naming for external systems in adopted
// repositories: an external system with no declared Key() takes its client
// package name from its display name, naming failures coalesce to one
// diagnostic per system (or per colliding pair), and the diagnostic carries
// the structured fields each audience needs.
package designeval

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testmodule"
)

// evaluateMutatedIncidents evaluates the incidents_v2 fixture with
// diagram/model/model.go replaced by mutate(model), mirroring the seed
// test's authored-files and manifest setup.
func evaluateMutatedIncidents(t *testing.T, mutate func(t *testing.T, model string) string) *SystemEvaluation {
	t.Helper()
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite covers it")
	}

	root, err := os.OpenRoot("testdata/incidents_v2")
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })

	authored, _, err := ReadSystemDesignFromRoot(root)
	require.NoError(t, err)
	authored["diagram/model/model.go"] = mutate(t, authored["diagram/model/model.go"])

	files := make(map[string]string, len(authored)+1)
	for k, v := range authored {
		files[k] = v
	}
	files["go.mod"] = "module example.com/incidents\n\ngo 1.24\n\nrequire (\n" +
		"\tgithub.com/goadesign/highbay/story " + testmodule.HighbayVersion(t, "github.com/goadesign/highbay/story") + "\n" +
		"\tgoa.design/goa-ai " + testmodule.HighbayVersion(t, "goa.design/goa-ai") + "\n" +
		"\tgoa.design/goa/v3 " + testmodule.HighbayVersion(t, "goa.design/goa/v3") + "\n" +
		"\tgoa.design/model " + testmodule.HighbayVersion(t, "goa.design/model") + "\n" +
		")\n"
	tidied := testmodule.Tidy(t, files)
	manifests := map[string]string{
		"go.mod": tidied["go.mod"],
		"go.sum": tidied["go.sum"],
	}

	sysEval, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: authored, Manifests: manifests})
	require.NoError(t, err)
	return sysEval
}

// namingDiagnostics returns the client_package_name diagnostics of an evaluation.
func namingDiagnostics(sysEval *SystemEvaluation) []*genhighbay.StudioDesignDiagnostic {
	var out []*genhighbay.StudioDesignDiagnostic
	for _, diagnostic := range sysEval.Diagnostics {
		if diagnostic.Code == "client_package_name" {
			out = append(out, diagnostic)
		}
	}
	return out
}

// clientPackageNames returns the client package names generated for a service.
func clientPackageNames(sysEval *SystemEvaluation, serviceKey string) []string {
	var out []string
	for _, service := range sysEval.ServiceContracts {
		if service.ServiceKey != serviceKey {
			continue
		}
		for _, client := range service.Clients {
			out = append(out, client.PackageName)
		}
	}
	return out
}

// makeAnonymousDeployController removes the declared Key("deploy_controller")
// and the clientPackage Prop override from the fixture diagram, leaving an
// adopted external system identified only by its display name.
func makeAnonymousDeployController(t *testing.T, model string) string {
	model = replaceFixture(t, model, "\t\tKey(\"deploy_controller\")\n", "")
	model = replaceFixture(t, model, "\t\t\t\tProp(\"clientPackage\", \"deployctrl\")\n", "")
	return model
}

func TestStudioClientPackageDerivesFromDisplayName(t *testing.T) {
	sysEval := evaluateMutatedIncidents(t, makeAnonymousDeployController)

	assert.Empty(t, namingDiagnostics(sysEval), "naming from the display name needs no diagnostic")
	for _, diagnostic := range sysEval.Diagnostics {
		assert.NotContains(t, diagnostic.Message, "Use Prop(",
			"no diagnostic may instruct the person to edit the design DSL: %s", diagnostic.Message)
	}
	assert.Contains(t, clientPackageNames(sysEval, "commander"), "deploy_controller",
		"the client package name derives from the display name Deploy Controller")
}

func TestStudioClientPackageInvalidNameCoalescesPerSystem(t *testing.T) {
	sysEval := evaluateMutatedIncidents(t, func(t *testing.T, model string) string {
		model = makeAnonymousDeployController(t, model)
		model = replaceFixture(t, model, `SoftwareSystem("Deploy Controller"`, `SoftwareSystem("123 Deploy Controller"`)
		model = replaceFixture(t, model, "\t\t\tKey(\"correlator\")\n",
			"\t\t\tKey(\"correlator\")\n"+
				"\t\t\tUses(DeployController, \"Executes confirmed canary rollbacks from Correlator\", \"HTTPS\", func() {\n"+
				"\t\t\t\tKey(\"exec_rollback_corr\")\n"+
				"\t\t\t\tTransport(\"http\")\n"+
				"\t\t\t\tCalls(\"execute_canary_rollback\")\n"+
				"\t\t\t})\n")
		return model
	})

	diagnostics := namingDiagnostics(sysEval)
	require.Len(t, diagnostics, 1, "two callers of one badly named system produce one diagnostic")
	diagnostic := diagnostics[0]
	require.NotNil(t, diagnostic.ClientPackage)
	assert.Equal(t, []string{"123 Deploy Controller"}, diagnostic.ClientPackage.SystemNames)
	assert.Equal(t, []string{"commander", "correlator"}, diagnostic.ClientPackage.CallingServices)
	require.NotNil(t, diagnostic.ClientPackage.AttemptedPackage)
	assert.Equal(t, "123_deploy_controller", *diagnostic.ClientPackage.AttemptedPackage)
	assert.Contains(t, diagnostic.Message, `Prop("clientPackage"`,
		"the Architect-facing message keeps the DSL instruction")
	assert.Contains(t, diagnostic.Message, `"123_deploy_controller"`,
		"the Architect-facing message names the attempted package")
}

func TestStudioClientPackageCollisionCoalescesPerPair(t *testing.T) {
	sysEval := evaluateMutatedIncidents(t, func(t *testing.T, model string) string {
		model = makeAnonymousDeployController(t, model)
		model = replaceFixture(t, model, "\t\tExternal()\n\t})\n",
			"\t\tExternal()\n\t})\n"+
				"\n\tDeployControllerMirror := SoftwareSystem(\"Deploy  Controller\", \"Second external deployment orchestrator.\", func() {\n"+
				"\t\tExternal()\n"+
				"\t})\n")
		model = replaceFixture(t, model,
			"\t\t\t\tCalls(\"execute_canary_rollback\")\n\t\t\t})\n\t\t})\n",
			"\t\t\t\tCalls(\"execute_canary_rollback\")\n\t\t\t})\n"+
				"\t\t\tUses(DeployControllerMirror, \"Executes confirmed canary rollbacks via the mirror\", \"HTTPS\", func() {\n"+
				"\t\t\t\tKey(\"exec_rollback_mirror\")\n"+
				"\t\t\t\tTransport(\"http\")\n"+
				"\t\t\t\tCalls(\"execute_canary_rollback\")\n"+
				"\t\t\t})\n\t\t})\n")
		return model
	})

	diagnostics := namingDiagnostics(sysEval)
	require.Len(t, diagnostics, 1, "one collision between two systems produces one diagnostic")
	diagnostic := diagnostics[0]
	require.NotNil(t, diagnostic.ClientPackage)
	assert.Equal(t, []string{"Deploy  Controller", "Deploy Controller"}, diagnostic.ClientPackage.SystemNames)
	assert.Equal(t, []string{"commander"}, diagnostic.ClientPackage.CallingServices)
	require.NotNil(t, diagnostic.ClientPackage.AttemptedPackage)
	assert.Equal(t, "deploy_controller", *diagnostic.ClientPackage.AttemptedPackage)
	assert.True(t, strings.Contains(diagnostic.Message, "Deploy Controller") &&
		strings.Contains(diagnostic.Message, "Deploy  Controller"),
		"the message names both systems: %s", diagnostic.Message)
}

func TestStudioClientPackageEmptyPropOverride(t *testing.T) {
	sysEval := evaluateMutatedIncidents(t, func(t *testing.T, model string) string {
		return replaceFixture(t, model, `Prop("clientPackage", "deployctrl")`, `Prop("clientPackage", "")`)
	})

	diagnostics := namingDiagnostics(sysEval)
	require.Len(t, diagnostics, 1)
	diagnostic := diagnostics[0]
	require.NotNil(t, diagnostic.ClientPackage)
	assert.Equal(t, []string{"Deploy Controller"}, diagnostic.ClientPackage.SystemNames)
	assert.Equal(t, []string{"commander"}, diagnostic.ClientPackage.CallingServices)
	assert.Nil(t, diagnostic.ClientPackage.AttemptedPackage, "an empty override attempts no package name")
	assert.Contains(t, diagnostic.Message, "clientPackage")
}

func TestStudioClientPackageCollisionGroupOfThree(t *testing.T) {
	sysEval := evaluateMutatedIncidents(t, func(t *testing.T, model string) string {
		model = makeAnonymousDeployController(t, model)
		model = replaceFixture(t, model, "\t\tExternal()\n\t})\n",
			"\t\tExternal()\n\t})\n"+
				"\n\tDeployControllerMirror := SoftwareSystem(\"Deploy  Controller\", \"Second external deployment orchestrator.\", func() {\n"+
				"\t\tExternal()\n"+
				"\t})\n"+
				"\n\tDeployControllerThird := SoftwareSystem(\"Deploy   Controller\", \"Third external deployment orchestrator.\", func() {\n"+
				"\t\tExternal()\n"+
				"\t})\n")
		model = replaceFixture(t, model,
			"\t\t\t\tCalls(\"execute_canary_rollback\")\n\t\t\t})\n\t\t})\n",
			"\t\t\t\tCalls(\"execute_canary_rollback\")\n\t\t\t})\n"+
				"\t\t\tUses(DeployControllerMirror, \"Executes confirmed canary rollbacks via the mirror\", \"HTTPS\", func() {\n"+
				"\t\t\t\tKey(\"exec_rollback_mirror\")\n"+
				"\t\t\t\tTransport(\"http\")\n"+
				"\t\t\t\tCalls(\"execute_canary_rollback\")\n"+
				"\t\t\t})\n"+
				"\t\t\tUses(DeployControllerThird, \"Executes confirmed canary rollbacks via the third controller\", \"HTTPS\", func() {\n"+
				"\t\t\t\tKey(\"exec_rollback_third\")\n"+
				"\t\t\t\tTransport(\"http\")\n"+
				"\t\t\t\tCalls(\"execute_canary_rollback\")\n"+
				"\t\t\t})\n\t\t})\n")
		return model
	})

	diagnostics := namingDiagnostics(sysEval)
	require.Len(t, diagnostics, 1, "three systems deriving one package produce one finding, not one per pair")
	diagnostic := diagnostics[0]
	require.NotNil(t, diagnostic.ClientPackage)
	assert.Equal(t, []string{"Deploy   Controller", "Deploy  Controller", "Deploy Controller"},
		diagnostic.ClientPackage.SystemNames)
	assert.Equal(t, []string{"commander"}, diagnostic.ClientPackage.CallingServices)
	require.NotNil(t, diagnostic.ClientPackage.AttemptedPackage)
	assert.Equal(t, "deploy_controller", *diagnostic.ClientPackage.AttemptedPackage)
	for _, name := range []string{"Deploy Controller", "Deploy  Controller", "Deploy   Controller"} {
		assert.Contains(t, diagnostic.Message, name)
	}
}

func TestStudioClientPackageSameTargetTwoTransports(t *testing.T) {
	sysEval := evaluateMutatedIncidents(t, func(t *testing.T, model string) string {
		model = makeAnonymousDeployController(t, model)
		return replaceFixture(t, model,
			"\t\t\t\tCalls(\"execute_canary_rollback\")\n\t\t\t})\n\t\t})\n",
			"\t\t\t\tCalls(\"execute_canary_rollback\")\n\t\t\t})\n"+
				"\t\t\tUses(DeployController, \"Executes confirmed canary rollbacks over gRPC\", \"gRPC\", func() {\n"+
				"\t\t\t\tKey(\"exec_rollback_grpc\")\n"+
				"\t\t\t\tTransport(\"grpc\")\n"+
				"\t\t\t\tCalls(\"execute_canary_rollback\")\n"+
				"\t\t\t})\n\t\t})\n")
	})

	diagnostics := namingDiagnostics(sysEval)
	require.Len(t, diagnostics, 1, "one target used with two transports is one naming finding")
	diagnostic := diagnostics[0]
	require.NotNil(t, diagnostic.ClientPackage)
	assert.Equal(t, []string{"Deploy Controller"}, diagnostic.ClientPackage.SystemNames)
	assert.Equal(t, []string{"commander"}, diagnostic.ClientPackage.CallingServices)
	require.NotNil(t, diagnostic.ClientPackage.AttemptedPackage)
	assert.Equal(t, "deploy_controller", *diagnostic.ClientPackage.AttemptedPackage)
	for _, other := range sysEval.Diagnostics {
		if other.Code == "unresolved_key" {
			assert.NotContains(t, other.Message, "distinct targets",
				"the declined naming failure must not leak as a per-relationship diagnostic")
		}
	}
}
