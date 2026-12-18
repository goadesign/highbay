//go:build e2e && docker

// This test exercises signed tool preparation and its use in both real Docker
// test-repair checks. It runs in the existing Docker integration suite.
package controlplane

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/verify/candidate"
)

// TestRepairChecksSharePreparedTools proves that a command declared by the
// original tests is present before either proof runs, including when the
// candidate invokes it in a script without declaring it itself.
func TestRepairChecksSharePreparedTools(t *testing.T) {
	cp := newControlPlane(t, Options{
		CardsDir: filepath.Join(realTempDir(t), "cards"),
		Checker:  candidate.NewContainerRunner(), CheckHelper: testCheckHelper(t), CheckTimeout: 4 * time.Minute,
	})
	proof := &checkOperation{id: newOperationID(), grantFD: -1, workspaceFD: -1}
	proof.dir = filepath.Join(cp.checkWorkDir, proof.id)
	proofLock, err := lockNewOperationDir(proof.dir)
	require.NoError(t, err)
	t.Cleanup(func() {
		if proofLock != nil {
			require.NoError(t, proofLock.Close())
		}
	})
	root := proof.path("committed-module")
	const module = "module example.test/checktools\n\ngo 1.24\n"
	const script = "#!/bin/sh\nexec jq --null-input '40 + 2'\n"
	const originalTest = `package checktools
import ("net"; "os"; "os/exec"; "testing")

func TestTool(t *testing.T) {
    checkScript(t)
    if _, err := os.Stat("/src/scripts/setup-test.sh"); !os.IsNotExist(err) {
        t.Fatal("the test can see setup evidence outside the selected module")
    }
    ifaces, err := net.Interfaces()
    if err != nil { t.Fatal(err) }
    for _, iface := range ifaces {
        if iface.Flags & net.FlagUp != 0 && iface.Flags & net.FlagLoopback == 0 {
            t.Fatalf("test has an active network interface: %s", iface.Name)
        }
    }
}

func checkScript(t *testing.T) {
    result, err := exec.Command("/bin/sh", "./testdata/check.sh").CombinedOutput()
    if err != nil { t.Fatalf("script failed: %v: %s", err, result) }
    if string(result) != "42\n" { t.Fatalf("script returned %q", result) }
}
`
	for _, dir := range []string{"base", "hybrid"} {
		writeTree(t, filepath.Join(root, dir), map[string]string{
			"go.mod": module, "tool_test.go": originalTest, "testdata/check.sh": script,
		})
	}
	writeTree(t, filepath.Join(root, repairCandidateModule), map[string]string{
		"go.mod":   module,
		"check.sh": script,
		"tool_test.go": `package checktools
import ("os/exec"; "testing")
func TestScript(t *testing.T) {
    result, err := exec.Command("/bin/sh", "./check.sh").CombinedOutput()
    if err != nil || string(result) != "42\n" { t.Fatalf("script returned %q: %v", result, err) }
}
`,
	})
	repository := realTempDir(t)
	writeTree(t, repository, map[string]string{
		"service/go.mod":        module,
		"scripts/setup-test.sh": "#!/bin/sh\nsudo apt-get install -y jq shellcheck\n",
	})
	adoptionTestGit(t, repository, "init", "--initial-branch=main")
	adoptionTestGit(t, repository, "add", "service/go.mod", "scripts/setup-test.sh")
	adoptionTestGit(t, repository, "commit", "-m", "Declare test tools in repository setup")
	commit := adoptionTestGit(t, repository, "rev-parse", "HEAD")
	toolSetup, err := committedCheckToolSetup(t.Context(), repository, "service", commit)
	require.NoError(t, err)
	check := &checkOperation{id: newOperationID(), grantFD: -1, workspaceFD: -1}
	check.dir = filepath.Join(cp.checkWorkDir, check.id)
	checkLock, err := lockNewOperationDir(check.dir)
	require.NoError(t, err)
	result, err := cp.runBoundModuleCheck(t.Context(), check, checkToolRepair, checkLock,
		exportedModuleSnapshot{root: root, originalTestModule: repairHybridModule, toolSetup: toolSetup})
	if err != nil {
		output, readErr := os.ReadFile(check.path(outputFile))
		require.NoError(t, err, "check output (%v)\n%s", readErr, output[max(0, len(output)-6000):])
	}
	require.Equal(t, "passed", result.Repair.State, result.Repair.Message)
	require.Regexp(t, `^sha256:[a-f0-9]{64}$`, result.ToolsImage)
	candidateOutput, err := os.ReadFile(check.path(outputFile))
	require.NoError(t, err)
	require.Contains(t, string(candidateOutput), `test tool jq required at "hybrid/testdata/check.sh":2`)
	require.Contains(t, string(candidateOutput), `test setup declares jq at "scripts/setup-test.sh":2`)
	require.NotContains(t, string(candidateOutput), "test tool shellcheck")

	bound := proofLock
	proofLock = nil
	resultOfProof, err := cp.runBoundModuleCheck(t.Context(), proof, checkToolOriginalTests, bound,
		exportedModuleSnapshot{root: root, toolsImage: result.ToolsImage})
	output, readErr := os.ReadFile(proof.path(outputFile))
	if err != nil || resultOfProof.Repair.State != "passed" {
		t.Fatalf("original-test proof: %v %+v\ncheck output (%v)\n%s",
			err, resultOfProof.Repair, readErr, output[max(0, len(output)-6000):])
	}
	require.NoError(t, readErr)
	require.Contains(t, string(output), "using the candidate's prepared test tools image "+result.ToolsImage)
}
