package controlplane

import (
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRepairTestEvents separates a build failure from an executed test failure
// and requires a complete package verdict before treating either as evidence.
func TestRepairTestEvents(t *testing.T) {
	const failedBuild = `{"Action":"fail","Package":"example.com/compile","FailedBuild":"example.com/dependency"}`
	const failedTest = `{"Action":"fail","Package":"example.com/runtime","Test":"TestRequest/empty"}`
	const failedPackage = `{"Action":"fail","Package":"example.com/runtime"}`
	const unfinished = `{"Action":"start","Package":"example.com/unfinished"}`
	stream := failedBuild + "\n" + failedTest + "\n" + failedPackage + "\n"
	var progress []goTestPackageCounts
	events := repairTestEvents{report: func(counts goTestPackageCounts) { progress = append(progress, counts) }}
	for _, chunk := range []string{stream[:21], stream[21:103], stream[103:]} {
		written, err := events.Write([]byte(chunk))
		require.NoError(t, err)
		assert.Equal(t, len(chunk), written)
	}
	assert.Equal(t, []goTestPackageCounts{{Finished: 1, Failed: 1}, {Finished: 2, Failed: 2}}, progress)
	outcome := events.outcome("operation", false, nil)
	assert.Equal(t, "build_failed", outcome.Check.State)
	assert.Equal(t, []string{"example.com/compile"}, outcome.Check.BuildFailedPackages)
	assert.Equal(t, []*genhighbay.TestPackageFailure{{
		Package: "example.com/runtime", FailedTests: []string{"TestRequest/empty"},
	}}, outcome.Check.FailedPackages)
	assert.Equal(t, "setup_failed", events.outcome("operation", true, nil).Check.State)

	for _, incomplete := range []string{stream + unfinished + "\n", stream + "truncated", stream + "not JSON\n"} {
		var events repairTestEvents
		_, err := events.Write([]byte(incomplete))
		require.NoError(t, err)
		assert.Equal(t, "setup_failed", events.outcome("operation", false, nil).Check.State)
	}
}
