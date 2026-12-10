// These fixture-only packages bind deterministic acceptance checks to real
// candidate binaries started by the generated evaluation topology.
package uxplayer

import (
	"fmt"
	"strings"

	"github.com/goadesign/highbay/internal/testmodule"
)

const suiteDesign = `package design

import (
	_ "example.com/library/design"
	. "goa.design/goa-ai/eval/dsl"
	"goa.design/goa/v3/dsl"
)

var _ = Suite("library_acceptance", func() {
	dsl.Description("Checks the availability shown to library members.")
	dsl.Timeout("30s")
})
`

const acceptanceHooks = `package acceptance

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	gentopology "example.com/library/eval/gen/topology"
	"github.com/goadesign/highbay/verify/suite"
	"goa.design/goa-ai/eval"
)

type Hooks struct { harness *gentopology.Harness }

func New(harness *gentopology.Harness) *Hooks { return &Hooks{harness: harness} }

func (h *Hooks) CatalogFlow1(ctx context.Context) (eval.Result, error) {
	return h.check(ctx, "catalog", "status", "Available")
}

func (h *Hooks) CatalogFlow2(ctx context.Context) (eval.Result, error) {
	return h.check(ctx, "catalog", "availability", "Available")
}

func (h *Hooks) LoansFlow2(ctx context.Context) (eval.Result, error) {
	return h.check(ctx, "loans", "availability", "Available")
}

func (h *Hooks) NoticesFlow2(ctx context.Context) (eval.Result, error) {
	return h.check(ctx, "notices", "availability", "Available")
}

func (h *Hooks) check(ctx context.Context, service, operation, expected string) (_ eval.Result, err error) {
	scenario, err := h.harness.StartScenario(ctx, gentopology.ScenarioOptions{})
	if err != nil {
		return eval.Result{}, err
	}
	defer func(){ err = errors.Join(err, scenario.Close()) }()
	address := scenario.Address(service, suite.HTTPListener)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address+"/"+service+"/"+operation, nil)
	if err != nil {
		return eval.Result{}, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return eval.Result{}, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 4096))
	if err != nil {
		return eval.Result{}, err
	}
	passed := res.StatusCode == http.StatusOK && strings.TrimSpace(string(body)) == fmt.Sprintf("%q", expected)
	diagnostic := ""
	if !passed {
		diagnostic = fmt.Sprintf("The member should see %q, but the service returned %s (HTTP %d).", expected, strings.TrimSpace(string(body)), res.StatusCode)
	}
	return eval.Result{
		Artifacts: scenario.Artifacts(),
		Checks: []eval.Check{{
			Name: fmt.Sprintf("Availability shown by %s", service),
			Passed: passed, Diagnostic: diagnostic,
		}},
	}, nil
}
`

// libraryService implements the generated service interface. Both implementations
// are real candidate inputs so the suite can fail and pass on different commits.
func libraryService(service, availability string) string {
	return fmt.Sprintf(`package %s

import "context"

type LibraryService struct{}

func New(_ context.Context, _ Dependencies) (LibraryService, func() error, error) {
	return LibraryService{}, nil, nil
}

func (LibraryService) Status(context.Context) (string, error) {
	return "Available", nil
}

func (LibraryService) Availability(context.Context) (string, error) {
	return %q, nil
}
`, service, availability)
}

// suiteManifest retains the checkout's pinned imports and selects the public
// Highbay version this scenario is reproducing.
func suiteManifest(candidateModule string) string {
	module := strings.Replace(candidateModule, "module "+fixtureModule, "module "+fixtureModule+"/eval", 1)
	return module + `
require (
	example.com/library v0.0.0
	github.com/goadesign/highbay ` + testmodule.UXPreviewHighbayVersion + `
)

replace example.com/library => ..
`
}
