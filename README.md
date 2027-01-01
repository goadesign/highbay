# Highbay for Go backends and AI services

Describe a backend change in your browser. The **Architect** proposes the flows, service contracts, and architecture. The **Skeptic** reviews the proposal independently and raises choices for you to settle before you agree to build.

Highbay generates servers, schemas, and typed clients from the agreed Go design. Up to four **Builders** implement assigned services in separate Git worktrees. Highbay checks each commit against its assignment before assembly, so a change to a contract or test cannot pass as an implementation change. A separate **Tester** can write scenarios in its own worktree. Highbay runs the accepted scenarios against the assembled services and shows the result for your approval.

In the Incidents example, an alert about checkout errors starts a flow across three services. Follow the rollback rule from the Go design to the test that checks when the Deploy Controller receives the call. [Incidents example](examples/incidents/README.md)

<p align="center">
  <a href="https://github.com/goadesign/highbay/actions/workflows/integration.yml"><img alt="Integration" src="https://github.com/goadesign/highbay/actions/workflows/integration.yml/badge.svg?branch=main"></a>
  <a href="https://github.com/goadesign/highbay/releases/latest"><img alt="Release" src="https://img.shields.io/github/v/release/goadesign/highbay"></a>
  <a href="https://www.npmjs.com/package/@goadesign/highbay"><img alt="npm" src="https://img.shields.io/npm/v/%40goadesign%2Fhighbay"></a>
  <a href="https://pkg.go.dev/github.com/goadesign/highbay"><img alt="Go Reference" src="https://pkg.go.dev/badge/github.com/goadesign/highbay.svg"></a>
  <a href="https://modelcontextprotocol.io"><img alt="MCP" src="https://img.shields.io/badge/MCP-2026--07--28-6E56CF"></a>
  <a href="https://github.com/goadesign/highbay/blob/main/LICENSE"><img alt="MIT License" src="https://img.shields.io/badge/license-MIT-blue.svg"></a>
</p>

<p align="center">
  <a href="https://goa.design/highbay/"><b>Website</b></a> ·
  <a href="#get-started"><b>Get Started</b></a> ·
  <a href="#how-it-works"><b>How It Works</b></a> ·
  <a href="#build-checks"><b>Build Checks</b></a> ·
  <a href="#inside-a-system"><b>Inside a System</b></a> ·
  <a href="#built-in-go-playbook"><b>Playbook</b></a> ·
  <a href="#install"><b>Install</b></a> ·
  <a href="#dive-deeper"><b>Docs</b></a>
</p>

---

## Get started

### 1. Install & set up once

```bash
# Homebrew (macOS or Linux)
brew install goadesign/tap/highbay
highbay up
```

Or with Node.js 20+: `npx @goadesign/highbay up` · Shell installer: `curl -fsSL https://raw.githubusercontent.com/goadesign/highbay/main/scripts/install.sh | sh` · Go 1.27.3+: `go install github.com/goadesign/highbay/cmd/highbay@latest && highbay up`. See [Install](#install) for prerequisites and optional `-protobuf` / `-temporal` tools.

<a id="start-with-a-brief"></a>

### 2. Submit a request

Run `highbay` in an empty folder, an existing Go or Goa repository, or an existing Highbay project. In **Discover**, describe what you want to build or change and attach any files the Architect should read. If Highbay needs to start the Architect, you can choose its coding agent and model here. Select **Start designing** to save the request. The Architect may report its scope and outcomes while repository checks run. Reopen the request to review and correct what the proposal will cover.

In an existing Go or Goa repository, **Discover** inspects the committed source and reports blockers or notices. Use **Test this commit** to check for existing test failures before submitting a request. **Start designing** saves your request and runs or joins those tests. In a Goa repository it first resolves the committed Go module dependencies, which can download modules without running the project's code. If Highbay needs to identify the services in an existing Goa design, starting design also lets it run the committed design code on your computer with your file and network access, after the tests pass. Review any [service boundary exceptions](docs/HOW_IT_WORKS.md#existing-go-and-goa-repositories) before the Architect drafts the design.

On an existing Go or custom-layout Goa module, Discover explains what it found and lets you **Compare layouts**. Choose **Request a change** to describe a feature or fix, or **Plan a move to the Golden Path** to review a migration on its own. In the request form, select **Review migration first** to save the feature while Highbay prepares the migration. You can run the existing tests before choosing or let Highbay check the commit when you start. If no service entry point is detected, choose an existing main package or add a Goa service. On a non-Go folder, Highbay explains why it cannot adopt the folder.

If the existing tests fail, select the failing test or **View test results** to read a test’s saved output beside its checked source. You can select **Plan change** to let the Architect outline scope and outcomes while you fix the tests, without starting design until you choose **Start designing** on a passing commit. Fix the tests yourself or select **Prepare a fix** to start a repair on a separate branch, then review the changes and original test results before merging the fix.

If the committed Goa design needs newer dependencies, select **Prepare dependency update** in Discover or Current design. Highbay checks the update on an isolated branch and shows you the diff and check results before you approve it. [Existing Go and Goa repositories](docs/HOW_IT_WORKS.md#existing-go-and-goa-repositories).

You can also invoke `/highbay` (`$highbay` in Codex) in an open coding agent
session and give the Architect your request there.

> Build an incident response platform. Correlate paging alerts with recent
> deploys and let an incident commander roll back a bad canary after the
> on-call engineer approves.

---

## How it works

1. **Discover.** Submit the outcome you want and the rules the change must follow. The Architect reads your request and existing project context to map what the system should do.
2. **Design.** Answer the design questions and open **Inspect** to see the system's services, connections, and contracts. Select **Agree and build** when you're ready. Highbay records your agreement so you can review later revisions before they apply to a build.
3. **Build.** Highbay generates code from the agreement, gives each Builder a service assignment, and checks the commits before assembling them. Highbay can reuse the project's existing tests or have the Tester write scenario checks for the agreed flows.
4. **Validate.** Review the scenario results for the assembled commits. Select **Approve and merge** to approve a passing result and merge the verified commits into the local project branch.

Open **Agents** to see **Activity**, read **Project channel**, or open an agent's terminal in the panel below the stage. Choose **Models** in the panel header to set a model for an agent's next start. Highbay uses Herdr Core for terminals and [Chorus](https://github.com/goadesign/chorus) for messages. These coding agents work on your repository. A product agent, such as the incident commander in the example, runs inside the application and can use [Goa-AI](https://github.com/goadesign/goa-ai) for its tool calls and approvals.

[How Highbay works](docs/HOW_IT_WORKS.md) follows a request through design, build, and verification.

---

<a id="without-highbay-vs-with-highbay"></a>
<a id="how-highbay-compares"></a>

## Build checks

See [Policies Highbay enforces](docs/POLICIES.md) for the checks from design to merge, examples of rejected changes, and how to fix them.

- **Check the assignment.** A Builder assigned to `commander` works on its hand-written Go code. If the commit also edits an agreed contract, a generated internal client, another service, or the test suite, the assignment check names the disallowed paths and refuses to assemble it.
- **Compile the dependencies.** Each relationship in the C4 model declares the operations one service calls on another. `highbay gen` generates a typed client for those operations from the service contract. Highbay checks service imports and compiles the changed service before assembly.
- **Verify the assembled services.** Highbay checks the candidate against accepted tests in a separate Go module. **Validate** shows the results for the exact candidate and test inputs. Details are in [the verification flow](docs/HOW_IT_WORKS.md#what-a-build-adds) and [the candidate checks](docs/REFERENCE.md#studio-candidate-checks).

---

## Inside a system

An alert enters the Incidents example through `intake`. The `correlator` service checks recent deploys and traces. The `commander` service proposes a rollback and waits for the on-call responder's decision. The [Incidents example](examples/incidents/README.md) includes the source and a local test that runs all three services.

From this checkout, run the suite with Go, Redis or Valkey, and the Temporal dev server on your path. The test uses a scripted model and a loopback Deploy Controller. It builds the three service binaries, runs six acceptance scenarios, and reports whether the behavior passed.

```bash
# Run the acceptance suite against all three local service binaries.
cd examples/incidents/eval
GOWORK=off go test -race -tags e2e ./acceptance
```

In the checked-in system module, 27,150 of 29,478 non-blank, non-test Go lines are generated, or **92.1%**. The remaining Go source includes 522 lines of design and 1,806 lines of hand-written service code. The count covers the system module and counts files with a standard Go generated-code header.

<details>
<summary>Reproduce the Go source count</summary>

```bash
# Run from the repository root. Count tracked Go files in the system module.
git ls-files -z -- 'examples/incidents/*.go' |
  xargs -0 awk '
    FILENAME ~ /_test\.go$/ || FILENAME ~ /^examples\/incidents\/eval\// { next }
    /^\/\/ Code generated .* DO NOT EDIT\.$/ { generated[FILENAME] = 1 }
    NF { lines[FILENAME]++ }
    END {
      for (file in lines) {
        total += lines[file]
        if (generated[file]) produced += lines[file]
      }
      printf "%d generated / %d total Go lines (%.1f%%)\n", produced, total, 100 * produced / total
    }'
```

</details>

The excerpts below trace the rollback through the design, generated client, and acceptance suite. Comments and omissions are marked.

### 1. Flows and open Decisions in `design/stories/`

The rollback step links the mitigation flow to the `commander` service. Its open Decision records how changing the approval rule would change that service.

```go
// examples/incidents/design/stories/incidents.go (comments added)
Reaction("execute_rollback", "Deploy controller rolls back suspect canary after responder confirmation", func() {
	// 1. Link this step to the prior triage reaction, owning area, and Goa-AI agent.
	When("agent_triages")
	InArea("autonomous_mitigation")
	ByAgent("incident-commander")

	// 2. Name the tool and show where the responder confirms the rollback.
	UsesTool("commander-mitigations.execute_canary_rollback")
	RequiresConfirmation()
	Calls("commander", "confirm_mitigation")
	Publishes("incident_events", "mitigation.completed")
	AsOutcome()

	// 3. Show the impact of changing the approval rule.
	Decision("rollback_gate", "Should canary rollback require human responder confirmation during Sev-1?", func() {
		// ... ArchitectView and AddressesFinding omitted ...
		Option("Always require on-call confirmation before rollback", func() {
			NoStructuralChange()
		})
		Option("Auto-rollback Sev-1 canaries under 5 minutes old", func() {
			ChangesContainer("commander", "Execute Sev-1 canary rollbacks automatically without responder confirmation")
		})
	})
})
```

### 2. C4 topology and service contracts in `diagram/` & `services/<svc>/design/`

The model declares that `commander` calls `get_correlation`. `highbay gen` renders the client from the declared relationship and the Goa contract. The Goa-AI tool design uses the responder identity from the request and requires a separate approval before calling the rollback operation. [Generated Correlator client](examples/incidents/services/commander/clients/correlator/client_gen.go)

```go
// examples/incidents/diagram/model/model.go (comments added)
_ = Container(commanderdesign.CommanderService, "Incident Commander", func() {
	Key("commander")
	// 1. Declaring this gRPC dependency generates commander's typed correlator client and test mocks.
	Uses(Correlator, "Reads correlation bundles", "gRPC", func() {
		Key("read_correlation")
		Transport("grpc")
		Calls("get_correlation")
	})
	// ... intake MCP, Pulse stream, and DeployController Uses omitted ...
})
```

```go
// examples/incidents/services/commander/design/design.go (comments added)
Tool("execute_canary_rollback", "Roll back a suspect canary release after human responder confirmation.", func() {
	Args(func() {
		Attribute("responder_id", String, "Caller-supplied on-call responder identity.", func() { MinLength(1) })
		Attribute("incident_id", String, "Incident identifier.", func() { MinLength(1) })
		Attribute("suspect_release", String, "Canary release tag to roll back.", func() { MinLength(1) })
		Required("responder_id", "incident_id", "suspect_release")
	})
	Return(MitigationOutcome)
	BindTo("commander", "execute_canary_rollback")

	// 2. Inject hides responder_id from the model's tool schema; the server supplies it from the triage request.
	Inject("responder_id")

	// 3. Confirmation pauses the durable workflow until the on-call responder approves or denies the rollback.
	Confirmation(func() {
		Title("Confirm canary rollback")
		PromptTemplate(`Roll back release {{ .suspect_release }} for incident {{ .incident_id }}?`)
		DeniedResultTemplate(`{"incident_id":{{ json .incident_id }},"status":"no_action_needed"}`)
	})
})
```

### 3. Independent multi-service scenarios in `eval/`

Highbay generates a scenario entry for each finished Story flow and a test runner that starts the compiled service binaries. The acceptance checks for the rollback flow expect zero Deploy Controller calls while triage waits for approval, then exactly one call attributed to the responder who approved it. [Acceptance checks](examples/incidents/eval/acceptance/hooks.go)

```go
// examples/incidents/eval/acceptance/hooks.go (excerpt from AutoTriageAndRollback, comments added)
// 1. Start triage after intake ingests the alert and correlator publishes the suspect canary bundle.
triage, err := c.commander.TriageIncident(ctx, &gencommander.TriageIncidentPayload{
	IncidentID:  opened.IncidentID,
	ResponderID: "responder-oncall-1",
})
if err != nil {
	return eval.Result{}, fmt.Errorf("triage incident: %w", err)
}
beforeConfirm, _ := c.deploy.rollbacks()

// 2. Verify the agent paused at Confirmation and triggered zero rollbacks before human approval.
checks := []eval.Check{
	check("paused_at_confirmation", triage.Status == "awaiting_confirmation", "triage ended %s", triage.Status),
	check("proposed_suspect_release", deref(triage.Release) == "v2.14.0-canary",
		"proposed release %q, want v2.14.0-canary", deref(triage.Release)),
	check("no_rollback_before_confirmation", len(beforeConfirm) == 0,
		"deploy controller received %d rollbacks before confirmation", len(beforeConfirm)),
}
```

The scenario harness starts the service binaries on dedicated local ports with isolated Redis and Temporal state. It connects the generated clients to those services and records rollback calls at a local stand-in for the Deploy Controller. [Scenario harness](examples/incidents/eval/acceptance/clients.go)

### Repository layout

| Path | Owner | Purpose |
| --- | --- | --- |
| `design/` & `design/stories/` | Architect (agreed by you) | Shared API types, Pulse topology, and Story flows with examples and Decisions. |
| `diagram/model/model.go` | Architect (agreed by you) | [Model](https://github.com/goadesign/model) C4 containers, views, and `Uses` relationships. |
| `docs/design/` | Architect (agreed by you) | Modular Markdown system design doc cross-checked against `@symbol` design references. |
| `gen/` & `services/<svc>/clients/` | `highbay gen` | Generated HTTP/gRPC/MCP servers, OpenAPI 3 specs, tool codecs, and per-dependency clients. |
| `services/<svc>/` | Builders (up to 4 in parallel) | Hand-written service implementations (`service.go` and internal packages). |
| `eval/` | Tester | Separate Go module defining multi-service acceptance scenarios that Highbay runs against compiled binaries. |

Any Python, TypeScript, Go, or web client can call the generated HTTP, gRPC, and MCP endpoints.

---

## Built-in Go playbook

Highbay gives the coding agents a shared Go playbook. Its rules place authentication at the system edge and keep authorization and business rules in the service that owns the operation. [Golden Path](internal/goldenpath/GOLDEN_PATH.md)

In Incidents, the generated service commands set up OpenTelemetry with Clue. The Correlator command connects the declared Pulse stream and worker pool to Redis. The Commander command starts the Temporal worker that runs the product agent. [Generated Correlator command](examples/incidents/services/correlator/cmd/correlator/main.go), [generated Commander command](examples/incidents/services/commander/cmd/commander/main.go)

---

## Install

Highbay runs on **macOS or Linux** and requires:

- **Go 1.27.3+** and **Git 2.45+** (with `user.name` and `user.email` configured; Highbay commits accepted tests under your Git identity).
- **Docker** (Docker Desktop or another local Docker engine) only for declared verification service dependencies backed by an approved image. The native Go checks need no Docker.
- **An MCP-capable coding agent** such as Claude Code, Codex, Cursor, Antigravity, Windsurf, Copilot, or VS Code. See [`highbay setup`](docs/REFERENCE.md#highbay-setup--global).
- **Redis or Valkey 7+** (`redis-server` or `valkey-server` on `PATH`) only when your design declares Pulse streams or worker pools. Verification starts an isolated local instance per run and stops with `"Pulse checks need redis-server or valkey-server 7 or later"` if neither is installed.

```bash
# Homebrew
brew install goadesign/tap/highbay
highbay up

# npm (Node.js 20+)
npx @goadesign/highbay up

# Shell installer (verifies release checksums and runs highbay up)
curl -fsSL https://raw.githubusercontent.com/goadesign/highbay/main/scripts/install.sh | sh

# Go install
go install github.com/goadesign/highbay/cmd/highbay@latest
highbay up
```

`highbay up` verifies Go and Git, installs compatible Herdr Core and Chorus binaries with your consent, and registers Highbay with your detected coding agents. Reload already-open coding agents once to pick up `/highbay`, and rerun `highbay up` after installing a new agent. Optional pinned build/test tools install on demand:

- `highbay up -protobuf` installs the pinned `protoc` compiler and Go plugins required by gRPC designs.
- `highbay up -temporal` installs the pinned Temporal dev server used when verifying systems with Goa-AI product agents (otherwise `temporal` on `PATH` is used).

See [Prerequisites and install options](docs/REFERENCE.md#prerequisites) for details.

**No Highbay account or model API key is required.** Coding agents use their existing CLI sign-ins, and the Tester's `eval/` suite runs product agents against deterministic scripted models with no provider keys. A provider key or model gateway is used only when (1) a Builder tests prompt wording on a *live target* (a server-started copy of your system built from a commit) or (2) you register a custom evaluator via `highbay verification set` that calls a live model. To enable live targets, export `ANTHROPIC_API_KEY` or `OPENAI_API_KEY` in the environment that launches your coding agent (see [stdio integration](docs/REFERENCE.md#highbay-stdio)). While no model is chosen, live targets use `claude-sonnet-4-6` or `gpt-5.4-mini`.

### Update Highbay

Before Highbay 1.0, another build may be unable to read work saved by an earlier build—finish work you want to keep or wait to update (see [Project state across updates](docs/REFERENCE.md#project-state-across-updates)).

Run `highbay update` (or select **Update and restart** in the workspace banner when a new release is available) to update in place while keeping your browser session and agent terminals running; use `highbay update -check` to check without installing, or `npx @goadesign/highbay@latest` for npm installs. See [`highbay update`](docs/REFERENCE.md#highbay-update).

### Existing repositories & server commands

- **Empty folder vs. existing Go or Goa repository:**
  - In an empty folder, a Git repository with no commits, or a clean documentation-only Git repository, `highbay` prompts for your goal and has the Architect scaffold a starter system ([`init_project`](docs/REFERENCE.md#init_project)).
  - In an existing Go or Goa repository, Highbay classifies the committed module (plain Go, custom Goa layout, or Golden Path Goa layout), runs baseline tests (`GOWORK=off go test ./...`) on the observed commit, and guides the Architect to adopt or align the system to the Golden Path while implementing your request. Non-Go folders and incomplete scans are rejected before creating a project record; see [Existing Go and Goa repositories](docs/HOW_IT_WORKS.md#existing-go-and-goa-repositories).
  - In an existing Highbay project, `highbay` opens the ordinary change loop using `eval/` or a custom evaluator registered with `highbay verification set` (which skips starting a Tester; see [what a build adds](docs/HOW_IT_WORKS.md#what-a-build-adds)).
- **Managing project servers:** Run `highbay` in a project folder to open or reopen the workspace (`npx @goadesign/highbay` if installed via npm), `highbay --print-link` for a single-use JSON session URL, and `highbay status` to inspect the current stage and roles. Use `highbay stop` to stop this folder's project server and the agents Highbay launched for it. Use `highbay down` to shut down all local Highbay projects and their shared services. See [Terminal and browser automation](docs/REFERENCE.md#terminal-and-browser-automation).
- **Starting a project over:** Use [`highbay reset`](docs/REFERENCE.md#highbay-reset) to remove a project's saved Highbay work while keeping its source files and Git history.

---

## Use the tools without a team

You can scaffold, regenerate, verify, and approve Highbay systems directly from the CLI with no running server, coding agents, or model keys:

```bash
# 1. Scaffold a new starter system (one initial service) and its eval/ test module.
highbay init -dir incidents -module example.com/incidents

# 2. Regenerate Goa/Goa-AI servers, service mains, C4-derived clients, and diagram JSON.
highbay gen -dir incidents

# 3. Inspect all standalone commands and flags (including verify and approve).
highbay help
```

To try generation and end-to-end verification on the reference platform in this repository, run `highbay gen -dir examples/incidents` and `highbay gen -dir examples/incidents/eval`; see the [Incidents example](examples/incidents/README.md) and [`highbay verify`](docs/REFERENCE.md#highbay-verify).

---

<a id="what-highbay-does-not-do"></a>

## Runtime and review boundaries

- **Local permissions.** Agents and candidate binaries run as ordinary processes with your file and network access. Agent roles control access to Highbay operations. Builder compile and unit-test checks run natively with your Go toolchain on a disposable copy, with the same file and network access. See [`check_project`](docs/REFERENCE.md#check_project).
- **Scenario review.** Highbay checks that each finished flow has an acceptance scenario and that the suite passes against the running services. Review what each scenario asserts in **Validate** before you approve.
- **Go services.** Highbay generates backends from Goa designs. Clients in other languages call the generated APIs over HTTP, gRPC, or MCP.
- **Release.** Approval merges the verified commits into your local Git branch. Use your CI/CD pipeline to release and deploy the result.

---

## Words you will meet

| Term | Meaning |
| --- | --- |
| **Browser workspace** | Where you submit and reopen requests, read the Project channel, and see what needs your input. |
| **System** | One repository holding one or more services under `services/<service>/`, shared Story flows in `design/stories/`, a C4 model in `diagram/`, a design doc in `docs/design/`, and acceptance scenarios in `eval/`. |
| **Flow & Area** | A **Flow** is one end-to-end domain path (**Trigger** → **What happens** → **Reaction** → outcome) written with the Story DSL (`design/stories/`), with each step placed in an **Area** inside an owning service. |
| **Decision & Review note** | A **Decision** is an open choice pinned to a flow or step whose options declare their structural impact; a **Review note** is a Skeptic finding the Architect can link to a Decision. |
| **Change Card & Revision** | The saved record of one request, its evaluated design, Decisions, and review notes; edits after agreement become a proposed **Revision** you can **Adopt** or decline. |
| **Architect, Skeptic, Builder, Tester** | The Architect drafts the design, the Skeptic reviews it, each Builder implements an assigned service, and the Tester writes acceptance scenarios. |
| **Herdr Core & Chorus** | Herdr Core manages agent terminals. Chorus delivers messages between the browser workspace and the agents. |

---

## Dive deeper

- [How Highbay works](docs/HOW_IT_WORKS.md) follows a saved request through design, build, and verification.
- **[CLI & MCP Reference](docs/REFERENCE.md)**: exact contracts for every CLI command, MCP tool, browser operation, and evaluator flag.
- **[Story language](story/README.md)**: Go DSL reference for declaring Areas, Flows, Examples, and Decisions.
- **[Golden Path architecture](docs/ARCHITECTURE_PLAYBOOK.md)**: built-in production Go rules and component ownership.
- **[Story flows & test generation](docs/STORY_TEST_DESIGN.md)**: how finished Story flows map to required `eval/` scenarios.
- **[Incidents example](examples/incidents/README.md)**: complete three-service system (`intake`, `correlator`, `commander`) with HTTP/SSE, gRPC, MCP, Pulse, and Goa-AI.
- **[Product direction](docs/PRODUCT_DIRECTION.md)**: Highbay's goals, boundaries, and design principles.
- **[Future needs](docs/FUTURE.md)**: unmet project and design needs.

> **Why "Highbay"?** A high bay is a tall assembly hall where complex systems are integrated and tested end to end before they roll out the door. Highbay gives multi-service software changes the same proving ground before they merge.

## License

Highbay is released under the [MIT License](LICENSE).
