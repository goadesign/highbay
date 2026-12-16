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
	const originalTest = `package checktools
import ("net"; "os/exec"; "testing")

func TestTool(t *testing.T) {
    tool, err := exec.LookPath("jq")
    if err != nil { t.Fatal(err) }
    result, err := exec.Command(tool, "--null-input", "40 + 2").Output()
    if err != nil || string(result) != "42\n" { t.Fatalf("jq returned %q: %v", result, err) }
    ifaces, err := net.Interfaces()
    if err != nil { t.Fatal(err) }
    for _, iface := range ifaces {
        if iface.Flags & net.FlagUp != 0 && iface.Flags & net.FlagLoopback == 0 {
            t.Fatalf("test has an active network interface: %s", iface.Name)
        }
    }
}
`
	for _, dir := range []string{"base", "hybrid"} {
		writeTree(t, filepath.Join(root, dir), map[string]string{"go.mod": module, "tool_test.go": originalTest})
	}
	writeTree(t, filepath.Join(root, repairCandidateModule), map[string]string{
		"go.mod":   module,
		"check.sh": "#!/bin/sh\nexec jq --null-input '40 + 2'\n",
		"tool_test.go": `package checktools
import ("os/exec"; "testing")
func TestScript(t *testing.T) {
    result, err := exec.Command("/bin/sh", "./check.sh").CombinedOutput()
    if err != nil || string(result) != "42\n" { t.Fatalf("script returned %q: %v", result, err) }
}
`,
	})
	check := &checkOperation{id: newOperationID(), grantFD: -1, workspaceFD: -1}
	check.dir = filepath.Join(cp.checkWorkDir, check.id)
	checkLock, err := lockNewOperationDir(check.dir)
	require.NoError(t, err)
	result, err := cp.runBoundModuleCheck(t.Context(), check, checkToolRepair, checkLock,
		exportedModuleSnapshot{root: root, repairModule: repairCandidateModule})
	if err != nil {
		output, readErr := os.ReadFile(check.path(outputFile))
		require.NoError(t, err, "check output (%v)\n%s", readErr, output[max(0, len(output)-6000):])
	}
	require.Equal(t, "passed", result.Repair.State, result.Repair.Message)
	require.Regexp(t, `^sha256:[a-f0-9]{64}$`, result.ToolsImage)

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
