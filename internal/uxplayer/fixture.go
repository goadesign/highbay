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
	"golang.org/x/mod/modfile"
)

const fixtureModule = "example.com/library"

var fixtureServices = []string{"catalog", "loans", "notices"}

// prepareRepository creates a committed fixture with its own Git identity.
func prepareRepository(ctx context.Context, source, dir, scenario, cache string) error {
	files := map[string]string{"README.md": "# Library\n\nA scripted review project.\n"}
	if scenario != "identity-wake-spoof" {
		design, err := designFiles(source, scenario)
		if err != nil {
			return err
		}
		for name, content := range design {
			files[name] = content
		}
	}
	build := scenario == "build-turn-pause" || scenario == "verify-repair-recovery"
	if build {
		files["eval/go.mod"] = suiteManifest(files["go.mod"])
		files["eval/design/design.go"] = suiteDesign
		files["eval/acceptance/acceptance.go"] = acceptanceHooks
		for _, service := range libraryServices(scenario) {
			files["services/"+service+"/service.go"] = libraryService(service, "Available")
		}
	}
	for name, content := range files {
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			return err
		}
	}
	if scenario != "identity-wake-spoof" {
		if _, err := command(ctx, dir, "go", "mod", "tidy"); err != nil {
			return err
		}
	}
	if build {
		if err := generateFixtureServices(ctx, dir, cache); err != nil {
			return err
		}
		suite := filepath.Join(dir, "eval")
		if _, err := command(ctx, suite, "go", "list", "-mod=mod", "-deps", "./design"); err != nil {
			return err
		}
		if _, err := command(ctx, suite, "go", "mod", "download", "all"); err != nil {
			return err
		}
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
	paths := []string{"README.md"}
	if scenario != "identity-wake-spoof" {
		paths = append(paths, "go.mod", "go.sum", "design", "diagram", "services", "docs")
	}
	if build {
		paths = append(paths, "eval", "gen")
	}
	return commit(ctx, dir, "Add library fixture", paths...)
}

// generateFixtureServices uses the same generator as Highbay's build setup
// to seed the starter's executable packages and their real dependencies.
func generateFixtureServices(ctx context.Context, dir, cache string) (err error) {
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
	files, err := designeval.ReadModuleSnapshotFromRoot(dir, root)
	if err != nil {
		return err
	}
	generated, err := evaluator.Generate(ctx, files)
	if err != nil {
		return err
	}
	if _, err := genpublish.Publish(ctx, root, generated); err != nil {
		return err
	}
	if _, err := command(ctx, dir, "go", "mod", "edit", "-require=github.com/goadesign/highbay@v0.3.0"); err != nil {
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
		"diagram/model/model.go":  modelSource(services),
	}
	var index strings.Builder
	index.WriteString("# Library design\n\n")
	for _, service := range services {
		files["services/"+service+"/design/design.go"] = serviceSource(service, false)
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

// modelSource binds the real service contracts to containers in one system view.
func modelSource(services []string) string {
	var imports, containers, people strings.Builder
	for _, service := range services {
		fmt.Fprintf(&imports, "\t%s %q\n", service, fixtureModule+"/services/"+service+"/design")
		fmt.Fprintf(&containers, "Container(%s.Definition, func(){ Key(%q) })\n", service, service)
		fmt.Fprintf(&people, "Person(%q, \"Reads information from the library.\", func(){ Key(%q); Uses(%q, \"Reads current status\", \"HTTP\", func(){ Transport(\"http\"); Calls(\"status\") }) })\n",
			service+" member", service+"_member", "Community library/"+service)
	}
	return fmt.Sprintf(`package model
import (
%s
	. "goa.design/model/dsl"
)
var _ = Design("Community library", func() {
	s := SoftwareSystem("Community library", "Helps members find and reserve books.", func() {
		Key("library")
		%s
	})
	%s
	Views(func() { ContainerView(s, "services", "Library services.", func(){ AddAll() }) })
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
	var story strings.Builder
	story.WriteString("package stories\nimport . \"github.com/goadesign/highbay/story/dsl\"\n")
	for i, service := range services {
		fmt.Fprintf(&story, "var _ = Story(%q, func(){\n", []string{"Catalog discovery", "Member loans", "Member notifications"}[i])
		fmt.Fprintf(&story, "Actor(%q, \"Member\")\nArea(%q, %q, func(){ InContainer(%q) })\n", service+"_member", service+"_area", service+" work", service)
		if scale {
			for j, title := range titles[i] {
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
	call := ""
	if calls {
		call = fmt.Sprintf("; Calls(%q, \"status\")", service)
	}
	body := fmt.Sprintf(`Flow(%q, %q, func() {
	Trigger(%q, %q, %q, func() { InArea(%q)%s })
	Happens(%q, "The member sees the result", func() { After(%q); InArea(%q); AsOutcome() })
	Example("member_request", "A member reads the current result", func(){
		Input("A member submits a valid request.")
		Expect("The member receives the current result.")
		Kind("deterministic")
	})
`, key, title, action, service+"_member", title, service+"_area", call, done, action, service+"_area")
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

// libraryServices keeps the two-service journey on the one-Builder product
// path. The repair fixture uses three services so two ownership cases can
// run side by side through the product's parallel Builder path.
func libraryServices(scenario string) []string {
	if scenario == "build-turn-pause" {
		return fixtureServices[:2]
	}
	return fixtureServices
}
