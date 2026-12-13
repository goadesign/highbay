// This file checks what the test writer's tool and assignment texts say
// about regenerating its test module.
package controlplane

import (
	"testing"

	"github.com/stretchr/testify/assert"

	genhighbaytools "github.com/goadesign/highbay/gen/highbay/toolsets/highbay"
)

// TestTestWriterTextsLetItRegenerate checks the get_test_writer_assignment
// tool's description and the assignment's description in its result schema:
// each says that Highbay writes the Story table, that the test writer leaves it
// as it is, and that regenerating keeps the required tests; none forbids
// regenerating or says it drops a test. The word dropped names a legitimate
// work outcome in the result schema and is not that forbidden claim.
func TestTestWriterTextsLetItRegenerate(t *testing.T) {
	t.Parallel()
	spec := genhighbaytools.SpecGetTestWriterAssignment()
	for name, text := range map[string]string{
		"tool description":       spec.Description,
		"assignment description": string(spec.Result.Schema),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Contains(t, text, "Highbay writes eval/design/story_tests.go, which declares the required tests")
			assert.Contains(t, text, "highbay gen -dir eval in the working folder")
			assert.Contains(t, text, "regenerating keeps the required tests")
			assert.NotContains(t, text, "drops a test")
			assert.NotContains(t, text, "never regenerate")
		})
	}
}
