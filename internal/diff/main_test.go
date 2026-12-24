package diff

import (
	"fmt"
	"os"
	"testing"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/testmodule"
)

// testEvaluator is shared by this package's tests, so later comparisons
// reuse compiled dependencies. TestMain closes it and fails the run if its
// workspace cannot be removed.
var testEvaluator *designeval.Evaluator

// TestMain runs the package's tests with testEvaluator and then closes it.
func TestMain(m *testing.M) {
	if cache := testmodule.CompilerCacheSetting(); cache != "" {
		var err error
		testEvaluator, err = designeval.NewEvaluatorWithCache("", cache)
		if err != nil {
			fmt.Fprintln(os.Stderr, "select test compiler cache:", err)
			os.Exit(1)
		}
	} else {
		testEvaluator = designeval.NewEvaluator()
	}
	code := m.Run()
	if err := testEvaluator.Close(); err != nil {
		fmt.Fprintln(os.Stderr, "close test evaluator:", err)
		code = max(code, 1)
	}
	os.Exit(code)
}
