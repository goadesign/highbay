// This file builds synthetic project repositories used by the scenarios.
// Public design declarations are authored inputs, and Highbay evaluates them
// from committed source through its normal Studio route.
package uxplayer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/gomod"
	"github.com/goadesign/highbay/internal/testmodule"
	"golang.org/x/mod/modfile"
)

const fixtureModule = "example.com/library"

var fixtureServices = []string{"catalog", "loans", "notices"}

// PrepareVerificationFixture writes the three-service fixture and generates
// its evaluator for the browser archive. The caller owns the empty scratch
// directory and its sibling compiler workspace. A generation or dependency
// error prevents publication of an incomplete archive.
func PrepareVerificationFixture(ctx context.Context, source, dir, cache string) (err error) {
	const name = "verify-repair-recovery"
	definition := scenarios[name]
	suiteVersion, err := definition.readSuiteVersion(source)
	if err != nil {
		return err
	}
	if _, err := writeFixture(ctx, source, dir, name, cache, suiteVersion, definition); err != nil {
		return err
	}

	// The browser generates the evaluator during the Build. Prepare the same
	// package inputs here without starting a server or running a scenario.
	evaluator, err := designeval.NewEvaluatorWithCache(filepath.Join(filepath.Dir(dir), "compiler"), cache)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, evaluator.Close()) }()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	suite, err := root.OpenRoot(gomod.TestModuleDir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, suite.Close()) }()
	files, err := designeval.ReadModuleSnapshotFromRoot(ctx, suite.Name(), suite)
	if err != nil {
		return err
	}
	generated, err := evaluator.GenerateSystemSuite(ctx, root, suite, files, fixtureModule)
	if err != nil {
		return err
	}
	if _, err := genpublish.Publish(ctx, suite, generated); err != nil {
		return err
	}
	_, err = command(ctx, suite.Name(), "go", "mod", "tidy")
	return err
}

// readSuiteVersion selects the published runtime for a scenario's existing
// test module. Scenarios without a test module need no runtime version.
func (definition scenarioDefinition) readSuiteVersion(source string) (string, error) {
	if !definition.includeSuite {
		return "", nil
	}
	version, err := testmodule.AdoptedSuiteRuntimeVersion(source)
	if err != nil {
		return "", fmt.Errorf("read fixture test module version: %w", err)
	}
	return version, nil
}

// prepareRepository creates a committed fixture with its own Git identity.
func prepareRepository(
	ctx context.Context, source, dir, scenario, cache, suiteVersion string, definition scenarioDefinition,
) error {
	paths, err := writeFixture(ctx, source, dir, scenario, cache, suiteVersion, definition)
	if err != nil {
		return err
	}
	for _, step := range [][]string{
		{"init", "--initial-branch=main"},
		{"config", "user.name", "Highbay Preview"},
		{"config", "user.email", "preview@example.com"},
		{"config", "commit.gpgsign", "false"},
		{"config", "core.hooksPath", os.DevNull},
	} {
		if _, err := command(ctx, dir, "git", step...); err != nil {
			return err
		}
	}
	return commit(ctx, dir, "Add library fixture", paths...)
}

// writeFixture resolves the scenario's modules and returns the files the
// player commits when it opens a workspace.
func writeFixture(
	ctx context.Context, source, dir, scenario, cache, suiteVersion string, definition scenarioDefinition,
) ([]string, error) {
	files := map[string]string{"README.md": "# Library\n\nA scripted review project.\n"}
	designFixture := scenario != "identity-wake-spoof" && scenario != reopenArchitectScenario
	if designFixture {
		design, err := designFiles(source, scenario)
		if err != nil {
			return nil, err
		}
		for name, content := range design {
			files[name] = content
		}
	}
	if scenario == "answer-receipt" {
		files["docs/pickup-reference.md"] = "# Pickup reference\n\n## Hours & holidays\n\n" +
			strings.Repeat("Check the pickup desk's posted hours before visiting.\n\n", 12) +
			"See [desk instructions](handbook/desk.md#pickup-steps) or [the old schedule](handbook/desk.md#old-schedule). " +
			"Read [holiday exceptions](#hours--holidays-1) before visiting.\n\n" +
			"## Hours & holidays\n\nThe desk closes on public holidays.\n"
		files["docs/handbook/desk.md"] = "# Pickup desk\n\n## Pickup steps\n\nBring your reservation number to the desk.\n"
	}
	if scenario == reopenArchitectScenario {
		files["go.mod"] = "module example.com/library\n\ngo 1.27\n"
		files["main.go"] = `package main

import "net/http"

func main() {
	http.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	if err := http.ListenAndServe("127.0.0.1:8080", nil); err != nil {
		panic(err)
	}
}
`
	}
	build := definition.buildServices
	// The answer flow uses an existing suite, so drafting does not resolve
	// a new test module or download a Highbay runtime during the interaction.
	hasSuite := suiteVersion != ""
	if hasSuite {
		files["eval/go.mod"] = suiteManifest(files["go.mod"], suiteVersion)
		files["eval/design/design.go"] = suiteDesign
	}
	if build {
		files["eval/acceptance/acceptance.go"] = acceptanceHooks
		for _, service := range libraryServices(scenario) {
			files["services/"+service+"/service.go"] = libraryService(service, "Available")
		}
	}
	for name, content := range files {
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			return nil, err
		}
	}
	if designFixture {
		if _, err := command(ctx, dir, "go", "mod", "tidy"); err != nil {
			return nil, err
		}
	}
	if build {
		if err := generateFixtureServices(ctx, dir, cache, suiteVersion); err != nil {
			return nil, err
		}
		suite := filepath.Join(dir, "eval")
		if _, err := command(ctx, suite, "go", "list", "-mod=mod", "-deps", "./design"); err != nil {
			return nil, err
		}
		if _, err := command(ctx, suite, "go", "mod", "download", "all"); err != nil {
			return nil, err
		}
	}
	paths := []string{"README.md"}
	if scenario == reopenArchitectScenario {
		paths = append(paths, "go.mod", "main.go")
	}
	if designFixture {
		paths = append(paths, "go.mod", "go.sum", "design", "diagram", "services", "docs")
	}
	if hasSuite {
		paths = append(paths, "eval")
	}
	if build {
		paths = append(paths, "gen")
	}
	return paths, nil
}

// generateFixtureServices uses the same generator as Highbay's build setup
// to seed the starter's executable packages and their real dependencies.
func generateFixtureServices(ctx context.Context, dir, cache, suiteVersion string) (err error) {
	staging := filepath.Join(filepath.Dir(dir), "compiler")
	if err := os.Mkdir(staging, 0o700); err != nil {
		return err
	}
	evaluator, err := designeval.NewEvaluatorWithCache(staging, cache)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, evaluator.Close()) }()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	files, err := designeval.ReadModuleSnapshotFromRoot(ctx, dir, root)
	if err != nil {
		return err
	}
	generated, err := evaluator.Generate(ctx, designeval.ModuleSnapshot{Files: files, Source: designeval.SourceFromRoot(root)})
	if err != nil {
		return err
	}
	if _, err := genpublish.Publish(ctx, root, generated); err != nil {
		return err
	}
	if _, err := command(ctx, dir, "go", "mod", "edit",
		"-require=github.com/goadesign/highbay@"+suiteVersion); err != nil {
		return err
	}
	_, err = command(ctx, dir, "go", "mod", "tidy")
	return err
}

// designFiles declares each service and its dependencies using the release
// checkout's pinned Goa and Model modules and its own Story language.
func designFiles(source, scenario string) (map[string]string, error) {
	module, err := fixtureManifest(source)
	if err != nil {
		return nil, err
	}
	services := libraryServices(scenario)
	scale := scenario == "design-scale-reading"
	files := map[string]string{
		"go.mod": string(module),
		"design/design.go": `package design
import (
	_ "example.com/library/design/stories"
	_ "example.com/library/diagram/model"
	. "goa.design/goa/v3/dsl"
)
var _ = API("library", func() { Title("Community library") })
`,
		"design/stories/story.go": storySource(services, scale),
		"diagram/model/model.go":  modelSource(services, scale),
	}
	var index strings.Builder
	index.WriteString("# Library design\n\n")
	for _, service := range services {
		if scenario == "design-failed-eval" {
			files["services/"+service+"/design/design.go"] = brokenServiceSource(service)
		} else {
			files["services/"+service+"/design/design.go"] = serviceSource(service, false)
		}
		files["docs/design/"+service+".md"] = fmt.Sprintf("# %s\n\n@service:%s helps members discover the current state.\n", service, service)
		fmt.Fprintf(&index, "- [%s](%s.md)\n", service, service)
	}
	files["docs/design/index.md"] = index.String()
	return files, nil
}

// fixtureManifest selects only the actual fixture imports from the pinned module.
func fixtureManifest(source string) ([]byte, error) {
	content, err := os.ReadFile(filepath.Join(source, "go.mod"))
	if err != nil {
		return nil, err
	}
	root, err := modfile.Parse("go.mod", content, nil)
	if err != nil {
		return nil, err
	}
	fixture := &modfile.File{}
	if err := fixture.AddModuleStmt(fixtureModule); err != nil {
		return nil, err
	}
	if err := fixture.AddGoStmt(root.Go.Version); err != nil {
		return nil, err
	}
	for _, required := range root.Require {
		switch required.Mod.Path {
		case "goa.design/goa/v3", "goa.design/model", "goa.design/goa-ai", "github.com/goadesign/highbay/story":
			if err := fixture.AddRequire(required.Mod.Path, required.Mod.Version); err != nil {
				return nil, err
			}
		}
	}
	return fixture.Format()
}

// serviceSource supplies small real Goa contracts and an optional design change.
func serviceSource(service string, changed bool) string {
	description := "The library's " + service + " service."
	if changed {
		description += " Records the status shown to members."
	}
	extra := ""
	if changed {
		extra = fmt.Sprintf(`Method("availability", func() {
Description("Read whether the book is available to reserve.")
Result(String)
HTTP(func() { GET("/%s/availability"); Response(StatusOK) })
})`, service)
	}
	return fmt.Sprintf(`package design
import . "goa.design/goa/v3/dsl"
var Definition = Service(%q, func() {
	Description(%q)
	Method("status", func() {
		Description("Read the current state for the member.")
		Result(String)
		HTTP(func() { GET("/%s/status"); Response(StatusOK) })
	})
%s
})
`, service, description, service, extra)
}

// modelSource draws the library's real service contracts and member connections.
func modelSource(services []string, scale bool) string {
	var imports, containers, people strings.Builder
	for i, service := range services {
		fmt.Fprintf(&imports, "\t%s %q\n", service, fixtureModule+"/services/"+service+"/design")
		fmt.Fprintf(&containers, "Container(%s.Definition, func(){ Key(%q)", service, service)
		if scale {
			next := services[(i+1)%len(services)]
			fmt.Fprintf(&containers, "; Uses(%q, %q, \"HTTP\", func(){ Transport(\"http\"); Calls(\"status\") })",
				"Community library/"+next, "Read the current "+next+" status")
		}
		containers.WriteString(" })\n")
		fmt.Fprintf(&people, "Person(%q, \"Reads information from the library.\", func(){ Key(%q); Uses(%q, \"Reads current status\", \"HTTP\", func(){ Transport(\"http\"); Calls(\"status\") }) })\n",
			service+" member", service+"_member", "Community library/"+service)
	}
	if scale {
		people.WriteString("Person(\"Librarian\", \"Helps members resolve reservation and delivery questions.\", func(){ Key(\"librarian\") })\n")
	}
	return fmt.Sprintf(`package model
import (
%s
	. "goa.design/model/dsl"
)
var _ = Design("Community library", func() {
	AddImpliedRelationships()
	s := SoftwareSystem("Community library", "Helps members find and reserve books.", func() {
		Key("library")
		%s
	})
	%s
	Views(func() {
		SystemContextView(s, "context", "Library system context.", func(){ AddAll() })
		ContainerView(s, "services", "Library services.", func(){ AddAll() })
	})
})
`, imports.String(), containers.String(), people.String())
}

// storySource writes 15 authored flows under three Stories for scale, or a
// single completed flow for a build. Every path uses named domain behavior.
func storySource(services []string, scale bool) string {
	titles := [][]string{
		{"Search the catalog", "Read a book description", "Browse a collection", "Find a new arrival", "Check an edition"},
		{"Reserve a book", "Return a book", "Renew a loan", "View current loans", "Cancel a reservation"},
		{"Receive a pickup reminder", "Read a return reminder", "Change notification preferences", "Review delivery history", "Confirm a new address"},
	}
	handoffTitles := []string{
		"Confirm a book is available for pickup before a member travels to the library",
		"Check a member's renewal and confirm where the updated due date will be sent",
		"Resolve an undelivered hold reminder and confirm the member can still collect the book",
	}
	areaTitles := map[string]map[string]string{
		"catalog": {
			"catalog": "Catalog search",
			"loans":   "Pickup hold checks",
			"notices": "Pickup confirmations",
		},
		"loans": {
			"loans":   "Loan reservations",
			"notices": "Due-date reminders",
			"catalog": "Copy availability",
		},
		"notices": {
			"notices": "Reminder delivery",
			"catalog": "Hold title lookup",
			"loans":   "Hold status checks",
		},
	}
	areaTitle := func(storyService, targetService string) string {
		if byTarget, ok := areaTitles[storyService]; ok {
			if title, ok := byTarget[targetService]; ok {
				return title
			}
		}
		return targetService + " work"
	}
	var story strings.Builder
	story.WriteString("package stories\nimport . \"github.com/goadesign/highbay/story/dsl\"\n")
	for i, service := range services {
		fmt.Fprintf(&story, "var _ = Story(%q, func(){\n", []string{"Catalog discovery", "Member loans", "Member notifications"}[i])
		fmt.Fprintf(&story, "Actor(%q, \"Member\")\nArea(%q, %q, func(){ InContainer(%q) })\n", service+"_member", service+"_area", areaTitle(service, service), service)
		if scale {
			story.WriteString("Actor(\"librarian\", \"Librarian\")\n")
			for _, other := range services {
				if other != service {
					fmt.Fprintf(&story, "Area(%q, %q, func(){ InContainer(%q) })\n",
						service+"_"+other+"_area", areaTitle(service, other), other)
				}
			}
			for j, title := range titles[i] {
				if j == 1 {
					story.WriteString(handoffFlow(service, services[(i+1)%len(services)],
						services[(i+2)%len(services)], handoffTitles[i]))
					continue
				}
				story.WriteString(flowSource(service, j, title, j != 0, j != 0))
			}
		} else if i == 0 {
			story.WriteString(flowSource(service, 0, titles[i][0], false, true))
		}
		story.WriteString("})\n")
	}
	return story.String()
}

// flowSource produces readable causal steps and one optional alternative.
func flowSource(service string, index int, title string, branches, calls bool) string {
	key := fmt.Sprintf("%s_flow_%d", service, index+1)
	action := key + "_request"
	done := key + "_shown"
	memberAction := "A member tries to " + strings.ToLower(title) + "."
	call := ""
	if calls {
		call = fmt.Sprintf("; Calls(%q, \"status\")", service)
	}
	body := fmt.Sprintf(`Flow(%q, %q, func() {
	Trigger(%q, %q, %q, func() { InArea(%q)%s })
	Happens(%q, "The member sees the result", func() { After(%q); InArea(%q); AsOutcome() })
	Example("member_request", "A member reads the current result", func(){
		Input(%q)
		Expect("The member receives the current result.")
		Kind("deterministic")
	})
`, key, title, action, service+"_member", title, service+"_area", call, done, action, service+"_area", memberAction)
	if branches {
		body += fmt.Sprintf(`Branch("a_requested_record_is_unavailable", func(){
	Description("The library cannot find the record the member requested.")
	Happens(%q, "The member sees why the record is unavailable", func(){
		After(%q); InArea(%q); AsOutcome()
	})
})
`, key+"_missing", action, service+"_area")
	}
	return body + "})\n"
}

// handoffFlow writes an example with two actors, three service lanes and
// two independently readable recovery paths.
func handoffFlow(first, second, third, title string) string {
	return fmt.Sprintf(`Flow(%q, %q, func() {
	Trigger("request_help", %q, "The member asks the library to confirm the current record", func(){
		InArea(%q)
		Calls(%q, "status")
	})
	Reaction("read_related_record", "The library checks the related record before answering", func(){
		When("request_help")
		InArea(%q)
		Calls(%q, "status")
	})
	Reaction("check_delivery_details", "The library checks the last update and how the member can receive it", func(){
		When("read_related_record")
		InArea(%q)
		Calls(%q, "status")
	})
	Happens("show_next_step", "The member receives the current status and knows what to do next", func(){
		After("check_delivery_details")
		InArea(%q)
		AsOutcome()
	})
	Branch("related_record_is_missing", func(){
		Description("The related record could not be found.")
		Happens("explain_missing_record", "The librarian explains which record is missing and how to find it", func(){
			After("read_related_record")
			InArea(%q)
			AsOutcome()
		})
	})
	Branch("member_has_no_delivery_address", func(){
		Description("The library has no current address for text or email updates.")
		Happens("offer_pickup_desk", "The member can ask for the update at the pickup desk", func(){
			After("check_delivery_details")
			InArea(%q)
			AsOutcome()
		})
	})
	Example("current_record", "All records are current", func(){
		Input("The member brings a valid record number and their contact details.")
		Expect("The librarian confirms the status and the member receives an update.")
		Kind("deterministic")
	})
	Example("missing_record", "The related record could not be found", func(){
		Input("The member brings a record number with no matching entry.")
		Expect("The member learns which number they need to look up.")
		Kind("deterministic")
	})
	Example("no_delivery_address", "The member has no delivery address", func(){
		Input("The record is current but the member has no email address or phone number saved.")
		Expect("The member can get the update at the pickup desk.")
		Kind("deterministic")
	})
})
`, first+"_flow_2", title, first+"_member", first+"_area", first, first+"_area", second,
		first+"_"+second+"_area", third, first+"_"+third+"_area",
		first+"_"+second+"_area", first+"_"+third+"_area")
}

// command runs fixture-only Git or Go commands with stdin disconnected.
func command(ctx context.Context, dir, executable string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w: %s", executable, strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

// commit stages only the exact authored fixture inputs.
func commit(ctx context.Context, dir, summary string, files ...string) error {
	if _, err := command(ctx, dir, "git", append([]string{"add", "--"}, files...)...); err != nil {
		return err
	}
	_, err := command(ctx, dir, "git", "commit", "-m", summary)
	return err
}

// brokenServiceSource writes a Golden Path Goa service declaration with an
// undefined result type so repoclass recognizes the design tree while design
// evaluation fails cleanly with a real Go compiler diagnostic.
func brokenServiceSource(service string) string {
	return fmt.Sprintf(`package design
import . "goa.design/goa/v3/dsl"
var Definition = Service(%q, func() {
	Description("The library's %s service.")
	Method("status", func() {
		Description("Read the current state for the member.")
		Result(MissingStatusType)
		HTTP(func() { GET("/%s/status"); Response(StatusOK) })
	})
})
`, service, service, service)
}

// libraryServices keeps the two-service journey on the one-Builder product
// path. The repair fixture uses three services so two ownership cases can
// run side by side through the product's parallel Builder path.
func libraryServices(scenario string) []string {
	switch scenario {
	case "build-turn-pause", "build-activity-overflow", "build-activity-recovery":
		return fixtureServices[:2]
	case "design-failed-eval":
		return fixtureServices[:1]
	default:
		return fixtureServices
	}
}
