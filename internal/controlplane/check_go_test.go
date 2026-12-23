package controlplane

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestCheckGoUsesFetchSettingsOnlyForResolution checks the command boundary
// shared by baseline and repair. Their dependency download gets the Git
// setting, while tests and their package inventory use the offline environment.
func TestCheckGoUsesFetchSettingsOnlyForResolution(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	op := &checkOperation{
		scratchDir: dir,
		goTool: CheckGo{ResolveEnv: []string{
			"GOPROXY=file:///fixture-go-proxy",
			"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=fetch.unpackLimit", "GIT_CONFIG_VALUE_0=1",
		}},
	}
	for _, step := range []string{"download", "resolve", "tidy"} {
		env := op.goEnv(dir, step)
		assert.Subset(t, env, op.goTool.ResolveEnv, step)
	}
	for _, step := range []string{"test", "inventory", "telemetry"} {
		env := op.goEnv(dir, step)
		assert.Contains(t, env, "GOPROXY=off", step)
		for _, value := range op.goTool.ResolveEnv {
			assert.NotContains(t, env, value, step)
		}
	}
}
