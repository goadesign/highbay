# Golden Path Architecture & the Goa Design Suite

**[← Back to README](../README.md)** · **[← How Highbay Works](HOW_IT_WORKS.md)** · **[CLI & MCP Reference →](REFERENCE.md)**

When coding agents build a platform from scratch without architectural guardrails, they default to fragile shortcuts: every service exposes ad-hoc HTTP JSON routes, every package calls LLM provider SDKs directly with no central rate limiting or cost tracking, `tenant_id` is passed inside LLM prompt arguments, services import each other's packages, and multi-step workflows run in fragile in-memory goroutines that lose state on deploy.

Highbay embeds a single-source-of-truth **Golden Path Playbook** ([`internal/goldenpath/GOLDEN_PATH.md`](../internal/goldenpath/GOLDEN_PATH.md)) and serves it as an MCP resource (`highbay://golden-path`) to every agent on the project's team: the Architect, the Skeptic, the Builders and the Tester. Each role's instructions tell it to start there. The Golden Path holds the rules agents follow; this page explains how a system is laid out and which parts of Highbay own each step.

This page has two readers. A platform author follows [the seven rules](#the-7-golden-path-rules) and [the tools behind them](#how-the-goa-design-suite-fits-together). A contributor to Highbay finds [who owns what in Highbay](#who-owns-what-in-highbay).

The [Incidents example](../examples/incidents/README.md) follows every rule on this page with three services, `intake`, `correlator` and `commander`, and its own test module.

---

## The 7 Golden Path Rules

<a id="1-design-is-the-single-source-of-truth--standardized-layout-designgo--goa-gen"></a>

### 1. Design Is the Single Source of Truth (`design/`, `services/<svc>/design/`, `diagram/` → `highbay gen`)

A Highbay **system** is one repository and one Go module holding one or more
**services**. Service designs live in `services/<svc>/design/`. New
Highbay-managed implementations live alongside their designs. An adopted
service keeps the implementation and command in its repository. Before any
service code exists, the design declares four connected parts:

| Part | Where it lives | What it declares |
| --- | --- | --- |
| Story | `design/stories/*.go`, written with `github.com/goadesign/highbay/story/dsl` | **Areas** (groups of business rules, each placed in one service with `InContainer`) and **flows**: what triggers each one, what happens, and how the system reacts |
| C4 model | `diagram/**/*.go`, written with `goa.design/model` | The people, systems and containers, and the relationships between them, each with its transport and the operations it calls |
| Contracts | `design/` for the root API and shared types, `services/<svc>/design/` for each service's Goa service, Goa-AI agents and MCP servers, and `design/events.go` for Pulse streams and worker pools written with `github.com/goadesign/highbay/story/pulse` | Every method, payload, error, agent, toolset, stream and job |
| Design doc | `docs/design/index.md`, `docs/design/<svc>.md`, `docs/design/decisions/<key>.md` | The prose design: an overview, one specification per service (Agreement requires it only for services a change affects), and one note per decision, bound to the design by anchors such as `@service:<svc>`, `@method:<svc>.<op>`, `@event:<stream>.<topic>`, `@client:<caller>.<pkg>` and `@flow:<flow_key>` |

Highbay's design evaluator reads the four parts together and reports every
reference that does not resolve (see [the design evaluator](#the-design-evaluator)).
Generation compiles the Go parts of the design. In a new Highbay-managed
system, it writes the entries marked generated:

```text
go.mod, go.sum                         the system's module
design/  design/events.go              root API, shared types, Pulse streams and pools
design/stories/                        Story flows
diagram/                               C4 model
diagram/design.json                    generated: the evaluated model as JSON
diagram/layout.json                    saved diagram layout
docs/design/                           design doc
gen/                                   generated: Goa transports and types
gen/highbay_imports.json               generated: service locations and allowed imports
gen/highbay_outputs.json               generated: paths and digests of Highbay outputs in gen/
gen/highbay_manifest.json              generated: Highbay outputs outside gen/
services/<svc>/design/                 the service's contract
services/<svc>/cmd/<svc>/main.go       generated: the service's command
services/<svc>/dependencies_gen.go     generated: the Dependencies handed to New
services/<svc>/clients/<pkg>/          generated from the C4 relationships: the service's clients, with mocks/
services/<svc>/*.go                    hand-written service code
eval/                                  separate evaluation module (the Tester's)
```

`highbay gen` and the base commits Highbay makes for a build produce the same generated files.

<a id="service-placement"></a>

For an adopted service, generation places clients under the existing
implementation directory. Design evaluation reads the project's pinned Go
package imports to locate the implementation and command before Agreement.
For a starter that only serves health checks, the command imports the
implementation and Highbay's listener package.
The Architect can name an existing implementation or command in the service's
Model container. For example, `Prop("implementationPackage", "services/orders")`
can name a package that a main imports together with the exact Goa service
contract. `Prop("commandPackage", "cmd/order-api")` selects a command when
several match.

When a request selects a plain Go program in Discover, the Architect names
that main package in `commandPackage` and a free implementation directory in
`implementationPackage`. Story refresh verifies the command's active Go files
declare `func main` and checks placement at the draft's project commit.
To save a proposal or refreshed revision, the request must place that command
on one service. During setup it uses the commit saved with the request. After
the project's first merge it can use the current commit, if that commit
contains the saved one in the same folder and Go module. A later proposal can
add a service while keeping active earlier selections on their original
services. Highbay checks each earlier request's saved choice against the exact
revision included in the later proposal.

The proposal records a file count for each adopted command. The owner can
page through those files and open each one at the inspected commit using the
service key and proposal revision. Those reads use the selected service's
command scope and never consult working files. Agreement authorizes the
Builder to update the command and write the new implementation. At the module
root, the assignment covers only the command's Go package files there.
`highbay gen` uses committed package links and existing generation ownership,
so the Model properties alone cannot claim a plain command.

For a Goa service that declares an agent and has zero methods, the Architect
can adopt an existing worker by setting both properties in its Model container.
The command must directly import one of that service's generated agent packages
and a hand-written Go package inside the named implementation directory.
For example, `Prop("implementationPackage", "services/reports")` and
`Prop("commandPackage", "cmd/report-worker")` can select a worker that imports
the generated report agent and `services/reports/jobs`. The implementation
directory itself may contain only subpackages.

When any existing command belongs to the project, the Architect names both
directories for a service that has no code yet. The same rule applies to a
populated Go module with no linked commands. The proposal shows the reserved
locations, and the Builder writes the service and its command there. Highbay
generates commands at its standard paths for a design-only project or one
whose linked commands all match Highbay's published output digests.

Build uses the agreed paths for Builder assignments and verification. When
the project moves to another commit, Build checks the paths against that
commit and asks the Architect for a revised agreement if the placement has
changed.

Build and `highbay gen` generate HTTP, JSON-RPC, MCP and gRPC transports.
gRPC generation uses the
pinned protobuf compiler and Go plugins that `highbay up -protobuf` installs.
The CLI, Studio, and Test Repair use `internal/genpublish` to stage the new
`gen/` tree and exchange it with the previous tree in one rename. The
publisher keeps other tools' files alongside the generated code and uses
`gen/highbay_outputs.json` to remove obsolete outputs whose bytes still
match the record. With no output record, the publisher preserves files the
current design does not generate. The separate `gen/highbay_manifest.json`
lets Highbay finish updating files outside `gen/` after an interruption.
Files under `gen/` and the files listed in that manifest are read-only for
Builders. The [Golden Path's Loop](../internal/goldenpath/GOLDEN_PATH.md#0-loop)
gives the rules agents follow around generation. The
[`highbay gen` reference](REFERENCE.md#highbay-gen) gives the command's contract.

A system's test module in `eval/` is generated from the system it belongs
to: Highbay's Tester preparation and report check do it during a build, and
`highbay gen -dir eval` does it from a shell (see
[the system's test module](REFERENCE.md#system-test-module)).

`highbay init` and `init_project` create the system design before the first
service exists. The first draft prepares the test module, and Build uses the
agreed design to generate the service commands. The runnable worked example
includes both modules at initialization.

<a id="2-single-httpssemcp-edge-gateway-internal-grpc-services"></a>

### 2. Single HTTP/SSE/MCP Edge Gateway, Internal gRPC Services, Generated Clients
- **One Edge Service**: Expose a single stateless HTTP/SSE/MCP edge service that terminates TLS, validates authentication tokens (`JWTAuth`, `OAuth2`, `APIKeyAuth`), enforces CORS, and streams real-time updates to clients.
- **Internal gRPC Topology**: Internal services, domain backends, and model gateways communicate over generated Goa `gRPC` clients and servers with deadline propagation and strict schema validation.
- **Caller-Owned Clients**: A service reaches another only through the client package Highbay generates from their C4 relationship, `services/<caller>/clients/<pkg>/`. A relationship that declares `Transport("grpc")`, `Transport("http")` or `Transport("mcp")` and `Calls(...)` gets a generated client; a relationship to an external system gets an editable `client.go`; a Pulse relationship gets a stream or pool client. Every client package has a generated `mocks/` package for component tests. Highbay's import guard refuses an import of another service, of a design package, of generated code outside the service's own contract, or of `goa.design/pulse` outside generated wiring. The [Golden Path's Services](../internal/goldenpath/GOLDEN_PATH.md#2-services), [Events and streams](../internal/goldenpath/GOLDEN_PATH.md#7-events-and-streams) and [Architecture model](../internal/goldenpath/GOLDEN_PATH.md#10-architecture-model) sections hold the rules.

### 3. Central Stateless LLM Model Gateway
No domain service or agent worker holds raw LLM provider API keys or calls external provider endpoints directly:
- **Gateway Service**: Front all model calls with [`goa.design/goa-ai/features/model/gateway`](https://github.com/goadesign/goa-ai) (`RegisterGRPCServer` and `NewGRPCClient`) over `Complete`, `Stream`, and `CountTokens`.
- **Distributed Token Rate Limiting**: Wrap the gateway with `middleware.NewAdaptiveRateLimiter` backed by a [Pulse](https://github.com/goadesign/pulse) replicated map (`rmap.Join`) so token-per-minute budgets and AIMD backpressure are coordinated across replicas.
- **Fail-Closed Usage Attribution**: Goa-AI's runtime emits OpenTelemetry `gen_ai.*` spans (exported via [Clue](https://github.com/goadesign/clue)'s `clue.ConfigureOpenTelemetry`) and records `TokenUsage` on every call. Treat a call whose usage is missing or only partly reported as unknown, never as zero, so budget gates fail closed.

### 4. Security & Identity by Construction (`Inject`, `BindField`, `ServerData`)
Never trust an LLM to supply or preserve security principals, tenant IDs, or credentials:
- **Edge Extraction & `Inject`**: Extract caller identity from verified tokens at the HTTP/MCP edge, store it in a typed Go context, and declare `Inject("tenant_id", "user_id")` on tools so those fields are stripped from model-visible JSON schemas and populated server-side by `ToolInterceptor.Inject`.
- **Consumer-Side `BindField`**: When an agent consumes a broader internal service method, use `BindField` to narrow the model-facing input schema to only the arguments the LLM is allowed to choose.
- **Off-Wire `ServerData`**: Keep audit metadata, citations, and UI artifacts in `ServerData` so they never bloat model context windows (only evidence `ServerData` that declares `NativeImage()` reaches the model turn, as an image a registered host reader supplies).

### 5. Deterministic Service Toolsets (`BindTo`) vs. Agent-as-Tool (`Use(AgentToolset(...))`)
- **Service Toolsets (`BindTo`)**: Keep CRUD operations, state transitions, and external API calls as deterministic Goa service methods bound via `BindTo`.
- **Agent-as-Tool (`Use(AgentToolset(...))`)**: When a sub-task requires multi-step reasoning over noisy data, encapsulate it in a dedicated child `Agent` (`Export`) and consume it via `Use(AgentToolset(...))` so the child runs in its own isolated context window and returns a bounded summary to the parent.
- **Generated Agent Guardrails (`AGENTS_QUICKSTART.md`)**: Goa-AI generation documents every tool's `BindTo` target, server-injected fields, `BoundedResult` pagination, `Confirmation` gates, and `specs/tool_schemas.json` (`input_binding`) in `AGENTS_QUICKSTART.md`.

### 6. Durable Temporal Workflows & Zero-Wait Human Suspension
- **Deterministic Replay**: Multi-step agent runs execute on the Goa-AI Temporal engine with a durable run log (`runtime/agent/runlog`), keeping workflow definitions pure and isolating I/O inside registered activities.
- **Zero-Wait Human Approvals**: High-consequence tools declare design-time `Confirmation(...)`. The Story names the exact approval tool with `UsesTool(...)` and marks its step with `RequiresConfirmation()`. The run then suspends and saves its suspension, holding no worker thread, until an authorized principal decides through the public API, which resumes it by calling `PrepareContinuation` and then `StartPrepared`.
- **Payload & Context Bounds**: Paginate collection tools with `BoundedResult`, configure `RunPolicy` (`MaxToolCalls`, `TimeBudget`, `Cache`, `History` `Compress`), and keep each tool and activity payload small: Goa-AI rejects any single encoded value that crosses one workflow-engine call above 1 MiB (`engine.MaxPayloadBytes`), well under [Temporal's 2 MB per-request payload limit](https://docs.temporal.io/evaluate/cloud/limits#transaction-payload-size-limit). Reduce large domain results to durable references before they reach that boundary.

### 7. Customizing Generated Artifacts via Goa Plugins (`codegen.RegisterPluginLast`)
When a platform needs custom generated files or wants to tailor artifacts produced by `goa` or `goa-ai`, register a Goa plugin via `codegen.RegisterPluginLast("my-plugin", "gen", nil, generate)` (`goa.design/goa/v3/codegen`). Your `GenerateFunc` receives the evaluated `eval.Root` roots and the complete `[]*codegen.File` list, allowing you to inspect or transform generated sections cleanly during generation without post-processing scripts.

---

## How the Goa Design Suite Fits Together

A Golden Path system is built with these tools:

- **[Goa](https://github.com/goadesign/goa)** — Compiles the contracts in `design/` and `services/<svc>/design/` into HTTP, gRPC, JSON-RPC, OpenAPI, and validation packages under `gen/`, plus the in-memory sources Highbay's design evaluator reads.
- **[Goa-AI](https://github.com/goadesign/goa-ai)** — Adds `Agent`, `Toolset`, `MCP`, durable Temporal workflows, `eval` suites, gRPC model gateways, and runtime token controls (`Inject`, `BindField`, `BoundedResult`, `ServerData`, `Cache`, `Compress`).
- **Highbay's Story module** (`github.com/goadesign/highbay/story`) — Declares the Story with `story/dsl` (Areas, flows, examples and Decisions) and typed Pulse streams and worker pools with `story/pulse`. It depends only on Goa, so a Story can be written before any service exists. Its [README](../story/README.md) lists every declaration.
- **[Pulse](https://github.com/goadesign/pulse)** — Provides Redis-backed event streams (`pulse/streaming` with fan-out `Readers` and competing consumer-group `Sinks`), consistent-hash background job queues and worker pools (`pulse/pool` with automatic dead-worker failover and rebalancing), and atomic Lua-replicated state maps (`pulse/rmap` `rmap.Join` for feature flags and distributed rate limits). In a system, services use the stream and pool clients Highbay generates from the C4 model, and only generated wiring imports Pulse.
- **[Clue](https://github.com/goadesign/clue)** — Configures OpenTelemetry trace and metric exporters (`clue.ConfigureOpenTelemetry`), stream trace propagation (`clue/interceptors`), dependency readiness probes (`clue/health`), and internal runtime diagnostics (`clue/debug`), while Goa-AI emits `gen_ai.*` model spans. Each generated service command mounts `/livez` and `/readyz`.
- **[Model](https://github.com/goadesign/model)** — Declares the C4 architecture model (`SoftwareSystem`, `Container`, `Uses`, `Views`) in `diagram/`. Highbay writes the evaluated model to `diagram/design.json`.

The four design parts feed one evaluation and one generation:

```mermaid
flowchart LR
  story["Story<br/>design/stories/"] --> eval
  model["C4 model<br/>diagram/"] --> eval
  contracts["Contracts<br/>design/, services/*/design/,<br/>design/events.go"] --> eval
  doc["Design doc<br/>docs/design/"] --> eval
  eval["Design evaluator<br/>outcome and diagnostics"] --> snapshot["Evaluated design<br/>get_studio_snapshot"]
  contracts --> gen["Generation"]
  model --> gen
  gen --> out["gen/, clients, Highbay-owned service commands,<br/>import inventory, diagram/design.json"]
  story --> tests["Required tests<br/>eval/design/story_tests.go"]
```

The team of coding agents that builds it runs on two more:

- **[Chorus](https://github.com/goadesign/chorus)** carries project messages
  between the browser and agents. An agent receives waiting messages when it
  calls Chorus `read`, `send` or `join`. A running `chorus watch` exits with a
  one-line notice as soon as a message addressed to it arrives; whether that
  starts the agent's next turn depends on its coding client.
- **[Herdr Core](https://herdr.dev/core/)** owns interactive terminals. The
  server asks its `hc` API to start an agent, and the browser connects through
  Highbay to see and interact with its terminal. The server starts, shows,
  labels, opens, and ends only terminals on its own machine. Terminals on
  machines added with `hc machine add` are left alone, even when they carry
  the project's labels.

---

## Who owns what in Highbay

`highbay up` checks dependencies and registers the `highbay stdio` MCP connection
and `/highbay` (`$highbay`) skill with installed coding agents. Running
`highbay` opens the browser workspace at `/views`. The project server
wakes the Architect after the control plane accepts a brief. A coding
session can also start the server and attach as the Architect on its
first Highbay call.

When the interactive command meets a different running build, it asks that
server to accept a conditional stop for its reported build digest. The project
server checks request and agent activity while the control plane holds its
owned-work gate, which also guards automatic idle shutdown. A browser's wait
for workspace changes can end when an upgrade stops the server. After the
writer lock is free, the launcher rechecks managed terminal activity before closing
idle terminals and starts the requested build with the project's saved state.
See [starting and stopping a project](REFERENCE.md#highbay-and-highbay-stop).

The project's team has four roles. Each name below is followed by the role's
name on the wire, which tool policies and records use:

- **The Architect** (`guide`) is the agent the user talks to. Working in its `.highbay-draft` copy inside the project folder (never in the project folder itself), it writes the four design parts, evaluates the draft with `refresh_story`, and proposes and revises Change Cards. It declares each open choice as a **Decision** on a flow or step, with options that state their structural changes.
- **The Skeptic** (`skeptic`) is an independent, read-only reviewer. Highbay starts it when the Architect proposes or revises a change whose evaluation reports no diagnostic that blocks agreement and, when the Story has flows, at least one finished flow. It prefers a different coding-agent family from the Architect's, works in a private folder outside the project, reads the evaluated design overview with `get_studio_snapshot` and its exact parts with `read_design_detail`, and records its review notes with `submit_design_review`. Its instructions and tool permissions make it read-only. Like every agent, it runs with the user's operating system permissions.
- **The Builders** (`builder`) write the hand-written code of the services a build changes. Each Builder works on one service at a time, a **slice**, on the branch `highbay/build-<n>-<service_key>`. A build has 0 to 4 Builders.
- **The Tester** (`test_writer`) writes one scenario test per finished flow in the `eval/` module, in its own working copy.

The control plane saves the person's submitted words and files as a brief
under the project's card-store lock. It issues a change ID at that point.
The first Architect proposal creates a Change Card with the same
identity. Its `request_revision` identifies one exact version of the
evaluated design and its agreement inputs.

| Owner | Source | What it owns |
| --- | --- | --- |
| The `highbay` command | `cmd/highbay` | Dependency checks, global MCP and skill registration, coding agents' MCP connections, finding the project's private state folder, server startup and shutdown, authenticated CLI status, stored settings, `highbay gen` |
| Release installation | `internal/selfupdate` | Stable release lookup, exact version verification, Homebrew dispatch, and the lock held through installation and restart |
| The running build | `internal/selfexe` | Which build the project server and the helpers it starts run, its digest, and on macOS the server's private executable copies in the `executables/` state folder and their cleanup |
| The server | `internal/project` | The project's identity and port, credentials and browser sessions, the team record, the Skeptic's private folder and family choice, Chorus integration, launch preferences, owned terminals and session observations |
| Agent state | `internal/agentstate` | The shared decision from session observations and saved work, and admission for start or restart from those facts |
| Repository classification | `internal/repoclass` | Read-only, bounded, symlink-safe classification of existing folders (`new`, `not_go`, `scan_incomplete`, `go`, `goa_off_path`, `goa_golden_path`), enclosing Go module discovery, and readiness findings |
| The control plane | `internal/controlplane` | Briefs, first-use repository adoption and baseline checks, Change Cards, agreements, build targets and assignments, test reports, verification plans, merging, live targets and diagnostics |
| The design evaluator | `internal/designeval`, `internal/designeval/designdoc` | Evaluating the four design parts together, naming the tests a Story requires, and generating a system's code and its evaluation suite |
| The import guard | `internal/importguard` | Which packages a service may import, using resolved service locations during Story refresh and `gen/highbay_imports.json` during Build |
| Design drafts and publication | `internal/designversion`, `internal/genpublish` | Reading a draft's authored design files and their versions; replacing a module's generated files safely |
| The build working copies | `internal/testwriter` | The `.highbay-build`, `.highbay-build-1` to `.highbay-build-4` and `.highbay-tests` folders, the numbered `highbay/base-<n>-g<k>`, `highbay/build-<n>`, `highbay/build-<n>-<service_key>` and `highbay/tests-<n>` branches, slice path ownership, the required tests, the check of a report and the commit of accepted tests |
| Verification runs | `internal/verifyrun`, `internal/verify`, `verify/suite` | One folder per verification run (its run directory), the processes that build, run and report it, and the Redis and Temporal servers a run shares among its scenarios |
| The browser workspace | `ui/src/` | Session recovery, draft inputs, project navigation, brief presentation, Project channel, and terminal access. |
| Herdr Core | outside Highbay | Terminal process lifetime, input, and output |
| Chorus | outside Highbay | Project messages, agent presence, and the watch notice that a message arrived |

These files own the design and build steps in the control plane and evaluator.

Discover saves the request and its selected commit before the control plane
resolves the commit's Go dependencies from its manifests. The saved check
applies to the selected module, commit, and compatibility requirements.
Current design opens from the workspace overview and reads its evaluated
snapshot independently of project and agent activity. It uses the evaluator's
check against the same minimum versions. If a version is too low, the control
plane can open an isolated repository repair with that evidence. The repair store saves
exactly one starting reason and ties the design, generation, and test
results to the candidate commit. [Repair API](REFERENCE.md#start_test_repair).

| Concern | Source |
| --- | --- |
| First-use repository adoption, baseline tests, isolated baseline repair and checked dependency updates, migrate-first holding, isolated legacy cleanup, and per-request brief delivery | [`adoption.go`](../internal/controlplane/adoption.go), [`baseline_check.go`](../internal/controlplane/baseline_check.go), [`isolated_worktree.go`](../internal/controlplane/isolated_worktree.go), [`test_repair.go`](../internal/controlplane/test_repair.go), [`test_repair_checks.go`](../internal/controlplane/test_repair_checks.go), [`test_repair_approval.go`](../internal/controlplane/test_repair_approval.go), [`test_repair_diff.go`](../internal/controlplane/test_repair_diff.go), [`repository_migration.go`](../internal/controlplane/repository_migration.go), [`repository_migration_finish.go`](../internal/controlplane/repository_migration_finish.go), [`legacy_cleanup.go`](../internal/controlplane/legacy_cleanup.go), [`legacy_cleanup_check.go`](../internal/controlplane/legacy_cleanup_check.go), [`legacy_cleanup_approval.go`](../internal/controlplane/legacy_cleanup_approval.go), [`repository_briefs.go`](../internal/controlplane/repository_briefs.go), [`existing_starter.go`](../internal/controlplane/existing_starter.go) |
| Evaluating a system: its four parts, outcome and diagnostics | [`designeval/system_contract.go`](../internal/designeval/system_contract.go) (`EvaluateSystem`, `AffectedServices`), [`designeval/studio_compile.go`](../internal/designeval/studio_compile.go), [`designeval/designdoc/doc.go`](../internal/designeval/designdoc/doc.go) |
| The Agreement gate and evaluated design reads | [`studio_agreement.go`](../internal/controlplane/studio_agreement.go), [`studio_snapshot.go`](../internal/controlplane/studio_snapshot.go) |
| The Skeptic: start, review notes carried across revisions, model family | [`studio_skeptic.go`](../internal/controlplane/studio_skeptic.go) |
| Starting a build | [`studio_build.go`](../internal/controlplane/studio_build.go) |
| Staging the agreed design and creating the base commit for a build target | [`studio_build_base.go`](../internal/controlplane/studio_build_base.go) |
| Builder slots and slice assignments | [`studio_slices.go`](../internal/controlplane/studio_slices.go) |
| Checking a slice and assembling the candidate | [`studio_slice_check.go`](../internal/controlplane/studio_slice_check.go) |
| Advancing the base commit after `update_dependencies` | [`studio_base_gen.go`](../internal/controlplane/studio_base_gen.go), [`studio_base_publication.go`](../internal/controlplane/studio_base_publication.go) |
| The candidate-versus-base gate and the services a run starts | [`studio_verification_gate.go`](../internal/controlplane/studio_verification_gate.go) |
| Routing a failed verification back to slices | [`studio_repair_routing.go`](../internal/controlplane/studio_repair_routing.go), [`studio_repair_topology.go`](../internal/controlplane/studio_repair_topology.go) |
| Diagram layouts and agreed SVG exports | [`studio_layout.go`](../internal/controlplane/studio_layout.go), [`studio_svg.go`](../internal/controlplane/studio_svg.go) |
| Agreement placement and build targets | [`build_agreements.go`](../internal/controlplane/build_agreements.go), [`build_target_record.go`](../internal/controlplane/build_target_record.go) |
| The Redis and Temporal servers a verification run shares, and each scenario's namespace | [`verify/suite/cluster_infrastructure.go`](../verify/suite/cluster_infrastructure.go), [`internal/pulsedev`](../internal/pulsedev/redis.go) |

### The server and its state

The executable binds the project's owner and team service and its physical
workspace directory before constructing the control plane or opening the
listener. Construction rejects either missing binding before opening the card
store. Team operations and build operations therefore always have their
project owner. A project may start with an empty folder and no registered
agents.

A project is one physical folder. `highbay` looks for the nearest folder that has a project record and otherwise creates a new, empty project, so moving or renaming the folder starts a new project. Each project has one private state folder under the user's configuration folder, outside the project. It holds the project record (its ID, folder, owning operating-system account, port, team name, and each registered agent's role and working folder), one credential file per agent, the Change Card folder, verification runs and reports, and the stored verification and promotion settings. The Skeptic's working folder is a private sibling of the state folder, so the Skeptic works outside both the project's repository and the folder of agent credentials; the folder does not confine it, because it runs as the user with the user's file access. Project servers share the account's compiled Go package cache. A new project saves a free loopback port that no other project of the account saved, and keeps it, so its agents can reuse their connection settings. When `highbay` cannot use a project's record, it names the project folder, the record's path and the repair; when it cannot use a state folder, it names that folder and the repair.

When the Architect first calls through `highbay stdio`, or an operator runs `highbay`:

1. A start lock lets one caller start the server at a time. The folder lock, an operating-system file lock on the Change Card folder that a running server holds for its whole life, is the only proof that a server is running.
2. The CLI passes the state folder explicitly to `highbay serve -state <dir>`. Foreground `highbay serve` uses the same explicit state folder.
3. After binding its port, the server publishes a fresh management credential in a private record. `highbay` reads that credential for each request, confirms that the answering server names the same project, folder and owner, and that the same build of `highbay` started it (the server reports the SHA-256 of its executable, read when it started), and only then continues. `highbay status` and `highbay stop` check the server’s project identity without comparing executable digests. Before the listener closes, the server revokes the credential and withdraws the record, even when accepting connections failed.
4. If the server exits before answering, `highbay` reads the last lines from the startup log and includes them in the error.

The project state store keeps managed agent lifetimes in a private file.
The guide's live address stays with its credential registration so stdio
relays can find it across builds. The running server records ends confirmed
by Herdr Core, including when an upgrade is refused. After a successful stop,
the launcher records
confirmed ends while it holds the start lock and the card store is idle.
Starting a new managed terminal or attaching an editor session takes over
the role. A Chorus watcher that outlives the old terminal cannot do so.
Message routing, role actions, and workspace delivery read the same role
availability. The CLI can still read the running server's existing status
response across builds.

The management credential lets the CLI read project status, attach an Architect
session, stop the server and ask for a browser link. User decisions require a
separate browser session. The server issues a single-use link that expires
after two minutes. The page exchanges it for a bearer credential and saves it
in browser storage scoped to the project's origin, including its port.
The project server keeps the session for its lifetime. On exchange and
session reads it returns an opaque draft scope derived from the saved
project ID. The browser uses that scope to separate drafts when another
project reuses the port. A tab with an expired session can reuse another
tab's credential only after the server confirms the same scope. Each agent
authenticates with its role's credential file.

An inline correction draft belongs to the displayed version of a request and
the row the person selected. The browser saves it under that version and the
row's identity. Earlier drafts remain available to copy, including drafts for
paths in a previous Walk and drafts saved before the browser recorded a row.

The control plane stores the person's brief and attachments before a Change
Card exists. The Architect can save the intended outcomes and private source
reads on that brief. A Discover correction and its disposition use the same
brief record. A single revision covers the direction and its corrections, so
the owner can check that revision under the lock that saves the first
proposal. The team reads the saved correction to wake the Architect along the
existing assignment route. The Architect answers through
[`address_brief_correction`](REFERENCE.md#address_brief_correction).
The control plane applies the answer to the selected item and adds any newly
consulted private sources in the same save. After an initial direction exists,
the Architect can also add newly consulted sources through
[`record_brief_source_reads`](REFERENCE.md#record_brief_source_reads).
That write keeps the direction revision and the next action. It shares the
card lock with the first proposal, so the proposal checks every source saved
before it and later reports receive a conflict. The workspace refreshes the
open request when new sources are added. The evaluated proposal carries the
authored boundary document in `docs/design/boundary/report.md` when the draft
includes one. Its scope and claims travel with the design revision. The
private brief record owns local source locators and recorded read times.

For an accepted in-place release update, the project server verifies the
selected release through `internal/selfupdate`. It refreshes setup and
passes the browser sessions and model settings to the replacement process in
anonymous memory that process inherits: a sealed memory file on Linux, and on
macOS a socket pair whose buffers hold all of it. It writes them while it
decides the replacement, under the locks that issue sessions and accept model
changes, and refuses both afterwards, so the replacement starts with exactly
what the old server held. When the system cannot hold them, the replacement is
refused and the server keeps serving. The next server reads only a handoff it
can prove its writer finished: a sealed memory file, a socket whose writer
closed it. Herdr Core owns
the continuing agent terminals. The browser waits for the selected server
version before it offers a reload.

An install never changes the build a running server runs. The server starts
its helpers (verification supervisors and executors, test checks and live
targets) from its own image: `/proc/self/exe` on Linux, and on macOS a
private copy of its executable that `selfexe.Pin` makes in the state folder
before the server takes its handoff. The copy is cloned from the file the
server opened (or copied byte for byte where the volume cannot clone), so it
holds exactly the build that started. Each copy folder holds a lock that the
server and every verification supervisor share until they end, because a
supervisor starts its executor from the copy later. The last of them to end
normally removes the copy (`selfexe.Release`); a server start removes the
copies left by processes that crashed or were killed. Both remove a copy only
while no process holds its lock, under a lock on the copies folder. Test
checks and live targets never start the build again, so they hold no lock:
removing a copy does not stop a program already running from it.

An update replaces the installed path, never a copy. The server then binds
the file the installer checked (`selfexe.Bind`): on Linux it copies that
open file into a private, already removed file in the state folder and starts
the copy through `/proc/self/fd`, and on macOS it makes a new private copy
from it. Before shutting down, the Linux server asks the kernel whether it may
run the installed file and the copy; a file it may not run, one it cannot
check, or one with set-user-ID, set-group-ID or file capabilities, which a
copy would drop, is refused while the server keeps serving. That bound file must report the release's version, runs
the release's setup and becomes the new server, so another install that
moves or replaces the installed path meanwhile changes none of them. Every
process the bound file starts learns the installed path from Highbay (on
macOS from the copy's lock, on Linux from the `HIGHBAY_INSTALLED_PATH`
variable), so setup registers, and the next update replaces, the installed
path rather than a copy or a moved file. When the bound file reports another
version, the system will not let the server run it, or its setup fails, the
update is refused and the old server keeps serving. The server that becomes the new build drops its hold on its old copy
at that exec, and the new build's start removes the old copy unless a
verification run still holds it. The server's build identity is the digest
of the build it runs.

A `highbay` command of another build asks the server to become the build at
its installed path, the file it was started from, instead (`replace_build`). The server binds that file in
the same way, but only when its digest is the command's own build, and it
installs nothing and runs no setup: the type it binds has no setup step. An
update and a switch share the commit step. While no work runs, the server
prepares its browser sessions and model settings for the bound build, stops
admitting team work and shuts down. Its Change Card folder lock, the lock
that proves a server runs, stays held across the exec, so no `highbay`
command can start a second server in between; the new build checks that it
is the lock of its own Change Card folder before it opens the store. A switch
also takes the project's start lock before it binds the file and passes it
on; the new build releases it once it has published its record. An update
takes no start lock, because `highbay update` holds it while it waits. If the
exec is refused, the server runs its own image again with the same handoff
and locks. The command gives up the start lock to ask, then waits for it. Once it holds the lock, the published record's process ID and fresh
management credential, and the identity's build, tell it whether its build
answers in the same process, the same process came back on the previous
build, another process took over, or nothing answers. It never starts a
server after the server accepted.

Bare `highbay` opens a fresh link after handing over the shell's model settings.
`highbay --print-link` prints the link and expiry instead. In `open_views`, the
control plane checks the Architect or user role, then the project server mints
the link and passes it directly to the browser opener. The operation returns
the opening result and the Chorus team, channel, and Architect handle.

`highbay status` reads the existing card-store lock and verifies the answering
server's identity using the management credential. The project server
delegates the status read to the control plane, which selects the change and
derives the stage from the saved build and verification evidence. It may
read Git to detect a manual merge. The control plane combines the project
server's latest session observations with saved work to determine each agent's
state. The workspace, Build, and CLI use the same decision. The browser uses
it to choose labels, counts, and action placement. A start or restart checks
the fresh session inventory before it changes a terminal.

When a user reopens an existing repository, the control plane reuses saved
checks and approvals only for their recorded module and commit. On APFS,
adoption records capture the verified volume UUID with the directory inode,
so the same folder keeps its evidence if macOS assigns the volume a new device
number. Records without a verified volume UUID require the original device
number and inode. The server still checks the live directory before starting
work or applying a repair. A plain Go request waits for a passing baseline on
its selected commit. Its saved scope can use a fresh baseline after the owner
replaces the checkout. When the owner reruns a failed baseline, the control
plane checks the displayed operation ID against the current module and commit
before saving a new operation. It retains a reference to the previous failure.
That operation's directory still owns its output and source evidence. A
passing rerun binds any import choice to the new operation. Queued requests use
the same delivery rule as the first run.

Repository requests carry an explicit `BriefProgress` (`save`, `plan`, or
`start`). `save` retains the owner's choices in `OriginalSubmission` without a
`Delivery`, so no check runs and no agent is notified until the owner plans or
starts the request from its page. A saved request's `actions` (`start`,
`plan`, `notice`) come from one derivation (`briefActions`): a shared hold
(`briefHeld`) closes all three, `canPlan` decides `plan`, and
`briefStartAndNotice` decides `start` and `notice`. The request's page, its
Work row, and the admission of each Start, Plan, and Retry read the same
field. `canPlan` also admits a new request's `plan`: in first use, before or
after the commit's tests pass, except where the owner must retry a failed
check, settle a stopped one, run a fresh one, or wait for another check;
while a migration
holds the project (`migrationAuthorization.holds`), only while the commit's
latest baseline is `tests_failed`; never for a request that migrates first.
It either creates a planning delivery (`Planning: true`, `DesignTarget:
nil`, running no check or committed design code, recording no choice about
service imports under review, and owing no readiness notice when tests pass)
or, for a request already started on that commit whose notice is still
`queued` while its tests fail, sends the first notice early while keeping
`Planning: false`.
Every scope replacement advances the brief's `ScopeRevision` / `revision`, and
one shared stage derivation (`changeStage` / `needsRecheck`) drives `recheck`
across `get_workspace`, `read_submitted_brief`, `get_brief`, and
`propose_change` whenever a direction recorded on another commit, or without
one, moves to the request's current commit.

The card store owns migration authorization. A migration accepted with a
feature shares the feature's brief manifest and the atomic write that commits
its words and attachment files. A standalone start saves just the authorization
under its migration Change Card ID. The Architect frames either migration from
its exact ID and checked starting commit. That action writes the migration's
behavior brief. The same lock prevents a concurrent start or an Architect's
stale notice from reopening a stopped migration. Stopping leaves the submitted
identity and completed check evidence for retry and recovery. Both starts use
the same notice delivery, verification, and cleanup paths.

When Git settings block a checked repair or cleanup, the approval owner keeps
the refusal with the operation ID of the check. The workspace returns that
reason when the owner reopens the same ready review. The approval owner still
checks the Git settings and the original branch before every attempt to write.
Recovery at the exact landed commit completes the saved approval without
another Git write.

When the owner discards a repair or cleanup, the cards store saves the original
attempt before changing its active phase. Highbay stops its task and agent,
revokes the agent's credential, and records the retained linked worktree and
branch in **Discarded repairs**. A restart completes an accepted discard by
attempt ID. Reopening uses the same copy and registration, and checks the active
slot before and after restart. A later Skip or merge makes the old copy available
for inspection only. A missing or replaced copy stops a reopened attempt before
Highbay launches its agent.

Work offers removal only after the active attempt has finished saving its
discard. Both owner requests identify the exact saved discard. The control
plane rechecks eligibility under the workspace and card locks. For **Move to
Trash**, the host moves one verified folder using the user's Trash and keeps
the Git branch and registration. The control plane removes the row only when
the move succeeds. For **Remove from list**, it removes only the saved row. If
a move's result is unknown, the next read derives the action from the saved
row and the checkout that is present. Highbay never repeats the move on startup.

`init_project` stages and checks the starter before publication and writes a
random workspace identity token into `.git/highbay-workspace-id` (inside Git
metadata so it never appears in the working tree) alongside the volume and
directory identity in `workspace.json`. Authenticated workspace binding begins
once publication enters the workspace (moving `.highbay-init-tx` into the
workspace for in-place mode, or moving the child directory into place for child
mode) and continues across the entire finalized lifetime: both finalized child
and in-place startup verify `.git/highbay-workspace-id` alongside volume and
inode identity, rejecting recreated folders even when the OS reuses directory
inodes. For in-place publication, the control plane creates a temporary
`.highbay-init-tx` marker carrying the same token, moves it into the workspace
first, moves starter entries without replacing existing names (publishing
`.git` last), removes empty staging, unlinks and fsyncs `.highbay-init-tx`, and
only then writes the finalized `workspace.json` so a finalized working tree
never keeps an untracked marker. Before publication enters the workspace (an
uninitialized folder or an unstarted WAL whose marker and staged entries are
still in staging), no workspace binding exists yet: restart aborts the
unstarted WAL durably before removing private staging without writing to the
workspace, returning to that path's pre-init state so the caller can retry
`init_project`. A partially published workspace resumes only when the
transaction marker (or, after marker removal and directory sync,
`.git/highbay-workspace-id`) and moved entries verify in place, and any
replaced or ambiguous post-publication workspace fails closed while preserving
its saved record and staging directory.

When the bound folder already has a Git repository, the existing-repository
inspection checks Git's existing attribute sources before building the
starter. Before saving pending setup, the publisher repeats that inspection
and checks the prepared commits. A refusal at either check leaves the
branch and pending state untouched. To begin publication, Highbay records the
Git directory identity, the selected branch and the starter commit. For a
branch with no commits it creates the ref only while it is absent, then
checks out the starter. Publication rechecks the attribute sources and exact
commits before checking out files. After a refusal, startup resumes from
the same record, checks the branch and index, and fills missing starter files
without overwriting existing paths. Once checkout completes, it writes the
workspace identity and finalizes the record. If the branch or working tree
changed concurrently, Highbay preserves those changes and returns a
`conflict` with the recovery action for the saved state.

`highbay verification set` and `highbay promotion set` validate a settings file and copy it into the state folder. The server reads both at start, so a change applies when Highbay is started again.

### Verification and merge ownership

When the Builder verifies an assembled candidate or the owner chooses
**Check again**, the control plane checks the accepted target and supplies
its candidate, selected tests, and ordered agreements to
`internal/verifyrun`. The saved request pins that target and keeps its
Story and public test mapping. A later target can accept work while the
earlier run's result remains readable.

The control plane rechecks the chosen target and run when it records approval
and again before integrating it. It compares the destination branch and
commit the owner saw with the current Git checkout. The Git transaction lands
the candidate, written tests when used, and generated design evidence. The
closed build holds the actual run and landing so the browser can reopen them.
The repository records what the run tested, even when the destination branch
has received other commits. [Verification and approval](REFERENCE.md#verification-and-approval).

When Git already holds a passing result, the control plane identifies the
target and run that landed. It uses that same result to decide whether the
target's agreements changed a service and saves the decision in the project's
build history when the landing is recorded. Workspace and **Run checks again**
use the exact decision, including when a later target had different work.

An older build whose last target landed can use its saved worker mode.
For an earlier target, the control plane reads the exact verification
request, the generated base ref Git retained for that target, and the
issued report. It offers fresh checks when the report identifies the
generated base as the tested candidate. Workspace reads the needed refs
together and uses reports it already read for the same runs. The action
reads the evidence for the requested landing. Both check that the exact
agreed revisions and their saved workflows are readable before the action
can start a build. [Build controls](REFERENCE.md#build-controls).

### The stdio connection and global setup

`cmd/highbay/setup.go` owns registration of the installed `highbay stdio`
executable and bundled skill in detected coding-agent configuration. It
preserves unrelated settings and leaves identical content untouched.
`highbay up` uses `internal/depinstall` to check Go, Git, Herdr Core,
and Chorus before starting services; `highbay up -protobuf` and
`highbay up -temporal` install the pinned protobuf tools and Temporal
development server. Highbay does not install Redis or Valkey: a system that
declares Pulse streams or pools needs `redis-server` or `valkey-server` 7 or
later on `PATH` when its tests run (see
[verification runs](#verification-runs-and-the-live-target)).
The dependency installer uses Homebrew for its formulae and verifies
publisher checksums before installing standalone releases.

For an Architect, the stdio server answers discovery from generated MCP
definitions without creating state. The first tool call or resource read
attaches to the project's HTTP MCP endpoint or starts the server if needed.
The binding hands over provider settings from the Architect process
environment and attaches the current session. Provider hand-over and live
Herdr adoption depend on the client forwarding the corresponding settings
and terminal context to stdio. Live verification of that forwarding with
real clients is pending.
A worker first confirms the running project's identity and finds the
credential for its registered role and folder. It relays all requests to
that server, which negotiates the MCP protocol, filters its catalog by role,
and handles calls. Worker discovery uses that server's catalog across
Highbay builds. The assignment operations validate assignments.

Role binding follows physical subtree containment: the innermost
`.highbay-build` or `.highbay-build-1` to `.highbay-build-4` folder makes a
Builder, `.highbay-tests` makes the Tester, and `.highbay-skeptic` makes the
Skeptic, including nested modules and leftover worker folders. Any other
folder is the Architect's. A missing worker registration or credential never
grants Architect access. Generated schemas and the control plane's operation
policy still enforce each caller's tools.

### The team and terminal streams

The project server owns the role registry, launch choices, and terminal
ownership. The control plane supplies the current build and its required
roles and assignments. Team reads return observed state. Installed agent
discovery runs when the browser asks for choices or a launch needs them.

The project record owns the preferences saved in **Models**. Each saved
choice in `project.json` has the same generated shape `GET /team` returns:
the executable, model and effort, and a required permission
(`project_default`, `checks_on`, or `unattended` for one exact executable).
Opening the project refuses a saved choice whose permission is absent or
does not decode, and names the role whose one `saved_choices` entry the
person repairs in place, with permission prompts on. It never reads that
choice as `project_default`, which would start the role unattended. The
record still decodes, so other projects keep its port reserved. A Discover
or Build request carries the chosen executable, model, and effort. The
project server saves those fields under the same lock that protects
explicit permission edits, so a draft cannot replace the current permission
choice. A permission edit and a managed start
take the same team operation lock. A start already in progress finishes
before the edit is saved. A later start reads the new permission. The same
resolver serves **Models** suggestions and starts managed agents. The managed
session record keeps the executable a role previously used in unattended
mode so a `project_default` restart cannot enable that mode for a different
executable. An explicit permission still takes precedence. The server checks
the selected executable before applying its unattended option. See the
[role controls](REFERENCE.md#role-controls).

When the browser reads the workspace, the control plane selects current
activity from the saved request, exact worker assignment, and observed
terminal and verification state. The project server provides those observed
facts with the team snapshot. The control plane uses the same terminal
requests and reviewable result for **Needs you**, and includes activity in
the version that wakes waiting browsers. The workspace renders that
selection in the activity panel.

When an agent reports progress, the project server saves the accepted
report with that role's managed-session record, together with the program
that made it: the address, process ID and turn of the role's one live Herdr
Core terminal, or no terminal for an agent connected without one. A report
that arrives while the server cannot see the terminals, or while two live
terminals claim the role, names no program.

The browser shows the report as the role's checklist only while the server
sees the role working, or waiting between turns of the build assignment the
report belongs to, and only while the program that made it runs in the
role's terminal. A report by itself proves no work: a program that reports
no status counts as working only while a Highbay operation it called is
still pending, and as waiting while its own Chorus watch holds its
terminal. Otherwise Activity shows the report as the role's **Last report**:
its time, step and checklist, claiming neither that the agent still does
that work nor that it stopped. Herdr Core gives a restarted program a new
process ID, so after the server misses terminal events or reopens, it
compares the terminal it sees now with the saved one, and a new program
never shows an earlier program's report as its checklist.

These events end a running role's report, so Activity shows nothing in its
place:

- A managed launch, or an `attach_guide` whose `program_id` differs from
  the session that attached last, saves that a new program is taking over.
  This matters in the user's own shell, where the terminal and its process ID
  stay the same. Before a managed launch, Highbay saves a new program ID and
  passes it to the coding agent's process. `highbay stdio` sends the same ID
  every time it binds to Highbay, even if it first binds after a replacement.
  From then on only the current program reports for the role. The
  project refuses a report from any other program with `architect_replaced`
  and publishes none of its steps. The check runs under the lock the attach
  or launch takes to save the new program, so a call already in flight from
  the replaced session is refused too. The `program_id` only narrows what a
  credential can do; it never grants anything. A managed launch that Herdr
  Core refuses with an error it returns only before creating a terminal,
  such as a name another live terminal holds, starts no program, so Highbay
  gives the role back the session the launch replaced and that session's
  report, keeping any report that arrived meanwhile. Any other failure may
  have started the program, so the replaced session stays refused: Core
  also answers `unavailable` after a start whose terminals it could not
  save. A session attaches once: after the project server restarts,
  `highbay stdio` reconnects it under the same `program_id` without
  attaching, so it keeps its report. The reconnect reopens the project under
  its start lock and refuses, before it creates or starts anything, a state
  folder that was removed or now holds another project.
- A person takes over the Skeptic's, Builder's, or Tester's terminal and starts
  a fresh client. The running relay can still report after the ownership label
  changes. A fresh relay without a managed launch ID takes over reporting only
  when Highbay confirms its terminal is the role's one live user-owned terminal.
  Highbay refuses reports from the earlier program after that transfer.
- The role's build assignment changes.

When a shared Codex app-server starts a relay, Highbay discards the terminal
and launch IDs inherited from the daemon. An Architect from that relay uses
the same attachment flow as a session outside a terminal.

An `attach_guide` is committed when it saves the new program. Every refusal
comes before that save, or from a save that left the file as it was, so a
refused session attached nothing and its next call attaches. A save that
replaced the file but could not sync its folder has attached the program,
since every reader already sees it: `attach_guide` answers with success and
records the sync failure on its span. That attach may not survive a power
loss or an operating-system crash before the folder reaches the disk; the
previous program is then the attached one, and the session's reports are
refused until the user restarts it. Each write to the project's saved state
keeps its change in memory once the file was replaced, so memory never
disagrees with the files.

A later turn of the program that made the report does not end it: Herdr
Core orders a terminal's turns but not a report against them, so the report
becomes the role's **Last report** until that program reports again.

A stopped role still shows the report with its original request or build
assignment after the project server reopens. The project owns the report's
file format and uses it to produce workspace responses. The next accepted
report replaces the saved report, and removing the registration removes it.

Herdr Core numbers the events it sends, but the numbers cannot place a
report, which reaches the project server through a separate MCP call. The
server therefore never orders a terminal update against a report. A wait or
a wake, in either order and however late the server applies it, changes the
role's state but never ends or revives a report. A report that arrives
before the server applies a program's start or restart stays the role's
last report, and the new program never gets it as its checklist. One limit
remains: when a program that reports its status ends a turn and reports
again before the server applies that turn's end, the server stops showing
the newer report as the checklist too, and shows it as the role's **Last
report** until the program reports again.

The first browser message to the Architect starts the selected coding agent
through Herdr Core when there is no active Architect. The server then posts the
message to the project's Chorus channel. A role recipient becomes a mention
in that channel. The browser reads project messages and the channel pin
from the project server. The server matches a coding agent's exact Chorus
handle to its recorded role. The project record keeps that role after the
server revokes the agent's credential, so a retired worker's messages keep
their author label. Other participants appear under their Chorus handles.
A Builder's current service appears in the live team roster and can change
when the same worker takes another assignment.

An external coding session registers through
`attach_guide` in `highbay stdio`. When terminal identity matches the session,
the server labels it for observation and browser attachment.

When `propose_change` or `revise_change` saves a revision whose complete draft
awaits review, the control plane asks the project server to ensure the
Skeptic. The server starts it in its private folder with a coding agent of a different family from the Architect's
saved choice when one is installed. When both use the same family, or only one
family is installed, the card's `skeptic_status` reads `same_model_family`.
When the Skeptic cannot start, the card reports `did_not_run` and the review
stays owed. A successful launch records `running` even if the Skeptic later
stops before submitting the report. The project owner can retry the exact
incomplete review when the team confirms the Skeptic stopped or has no
registered reviewer. The project server serializes the review check, agent
launch and outcome write with its existing agent launch lock. It checks Herdr
Core before starting a reviewer, and checks Chorus when a registered reviewer
could be attached outside the observed terminals. The control plane releases
the card lock during launch and saves the outcome only while the current
proposal still owes that review. A report accepted during launch keeps its
result. The person can explicitly waive a review when all other Agreement
checks pass. The Skeptic's findings carry over to later revisions by their
target key, and a finding whose target changed is marked stale.

An agreement's revision ID includes the owner's finalized Story choices.
The card store checks the saved choices against that ID each time it opens
an agreement. After a Drop, an agreement can reuse the same design files.
Agreeing to the same choices preserves the ID when the other agreement
inputs match. A different choice produces its own ID, so earlier builds
continue to open the choices they were built from.

The Change Card gives each review a durable `review_id` when the proposal
first owes it. The same ID identifies the Skeptic's assignment, inspection,
submission, and the person's explicit waiver. The card retains that ID across
adjacent publications only when their review inputs are equivalent. Selecting
a Decision that changes the design's effective commitment also starts a new
review. If the person later agrees to a different proposal, the card moves the
earlier waiver and its receipt into review history. That record points to the
saved authored design and evaluation and retains the baseline and choices
inspected by that review. The previous Agreement remains readable after an
update. Its unfinished review stays in the assignment queue while the exact
Agreement belongs to the newest accepted target of the open build. This
includes an accepted target whose setup has stopped. The same Git observation
that closes build work also closes its superseded reviews before the person
records the landing. A Skeptic who already took the review can still submit
it by ID. Highbay derives the next assignment before publishing a new report,
so a failed read leaves its receipt and findings unsaved. A waiting legacy
proposal with no proof of current coverage gets a new review when the project
reopens. One startup attempt makes the Skeptic available for the saved queue.
Its outcome is saved on each current proposal that still owes the same review.

After the review completes, the control plane reports current, undismissed
review notes that need decisions and lack a linked Decision as work for the
Architect. The project server uses its existing assignment notices to wake
the Architect through Chorus. The Architect reads the current revision
before acting. A Decision linked to an existing flow step can leave the
reviewed design intact. Changes to boundaries, approvals, or flow structure
trigger another review when the user asks for that change.

Highbay requests terminals for missing workers after an accepted build: one
Builder per worker slot and the Tester. The workers reuse saved
choices or use installed defaults, authenticate through `highbay stdio`, and
read their role's assignments. The server uses Chorus messages to notify
agents about unread assignments. A message records communication. The control
plane owns assignment and build state.

The project record owns one saved launch preference per role and the Builder
limit for future plans. A new brief or agreement writes supplied preferences
before publishing the request. A replay of a saved brief leaves the current
preferences intact. Each new worker plan reads the limit and queues services
beyond its available slots. The managed terminal records the client and
launch options it received so a Builder restarted on one service can report
different options from its siblings.

To open a role's Terminal, the browser requests a role-bound one-use
ticket, then upgrades to a WebSocket to the project server. Herdr Core
owns the PTY. The project server forwards its output and the browser's
keyboard input, focus, and resize events. The browser returns credit after
rendering output to bound data in flight. For an attached session, the browser
can watch output while the person keeps control in the original window.
`start_team_role` checks the selected role and refuses a stale request when
the agent has already started. `restart_team_role` replaces only the selected
managed role. Builder actions use the service's current assignment.

### The design evaluator

`refresh_story` reads the Architect's draft: its `go.mod`, `go.sum` and the
authored design files under `design/`, `services/<svc>/design/`, `diagram/` and
`docs/design/`. The source scan excludes hidden paths, `testdata`,
`*_test.go`, and `*_gen.go`. The evaluator uses Go embed patterns to select
regular files relative to each authored package. The control plane captures
those exact bytes with the evaluated revision and replays them into a build
before generation. Studio reviews list changed files and include short
text when it fits. The control plane treats the draft as a Studio system when a
path starts with `services/`, `diagram/`, `docs/` or `design/stories/`, is
`design/events.go`, or a `design/*.go` file uses `story/pulse`, `Area(`,
`Trigger(` or `Decision(`. It then runs `EvaluateSystem`, which compiles the
design once and connects its parts in this order:

1. **Goa services**: each service's methods, agents and tools.
2. **Pulse**: the streams, pools and their payload types.
3. **C4 model**: each container bound to its Goa service, and each relationship's transport and called operations checked against that service.
4. **Story**: each Area's container and each step's calls, publications and jobs are checked against the contracts and Model. A later `ByActor` step needs a relationship from the actor for its calls. Highbay checks each `UsesTool` against the step's `ByAgent` agent and any `RequiresConfirmation` declaration.
5. **Design doc**: each `@` anchor resolved, and the required files present.

The evaluator combines the generated catalog with Goa-AI's selected tool
route to record where each action sends work. The Story validation and saved
flow use the same step tool list. Studio counts usage from finished flows
once per snapshot. The page and the Skeptic's paged evidence use those counts.

Go loads the authored packages with the supplied `go.mod` and `go.sum`.
Highbay resolves the generated evaluator's own requirements in compiler
scratch and loads both module graphs in read-only mode. Go still rejects
missing required module checksums and inconsistent version selections.
Highbay requests version metadata for the modules needed to compare the
two builds and check the generators. The first-use compatibility check
validates the graph even when the project declares none of the modules with
a minimum supported version; it then queries the project's own module path.
Go's module patterns also match modules nested under a queried path, such
as `example.com/orders/integration` under `example.com/orders`, and Go reads
their version metadata too, even when no loaded package uses them. A nested
module replaced by a local directory needs none. When Go cannot fetch that
metadata, for example offline or from a file proxy without the module's
`.info` file, the check fails.

For a test suite, Highbay loads the agreed system's authored packages under
the suite's module settings before comparing selected versions and archive
checksums. The suite's own checksum entries take precedence over
entries copied from the agreed system.

The evaluator reports `succeeded` when there are no findings,
`succeeded_with_diagnostics` when the design compiles with findings, and
`failed` when evaluation fails. Each diagnostic names its file, line, flow,
step or target key when known, and explains how to fix the problem:

| Code | Example cause |
| --- | --- |
| `compile_error` | The design does not compile; the control plane records the compiler's message. |
| `unresolved_key` | An Area names a container the model does not declare, or two Stories use the same flow key. |
| `missing_c4_edge` | A step calls an operation, or publishes to a stream, that no model relationship connects. |
| `option_mismatch` | The control plane adds it, not the evaluator, when a revision does not make the structural change that the chosen Decision option declared; it turns `succeeded` into `succeeded_with_diagnostics`. |
| `missing_doc_anchor` | A `@kind:target` anchor in `docs/design/` names nothing the design declares. |
| `missing_service_doc` | `docs/design/index.md` is missing or empty, a service has no `docs/design/<svc>.md`, or that file has no `@service:<svc>` anchor. The evaluator checks the overview and every declared service. |
| `client_package_name` | An external system a service calls cannot give its client a valid Go package name: the derived name is not a valid identifier, a `clientPackage` Prop is empty, or two called systems derive the same package name in one caller. An external system with no declared `Key()` takes its package name from its display name. Failures coalesce to one diagnostic per system (or per colliding pair), carrying the system names, calling services, and attempted package; the Architect reads the design-DSL instruction, while the person reads which system the Architect will name. |

`refresh_story` and `get_story_refresh` keep `missing_service_doc` in the
evaluation and omit it from the draft result. When `propose_change` or
`revise_change` saves a fresh evaluation, the control plane keeps every
finding and applies the [design document policy](POLICIES.md#agreeing-to-a-design)
to decide whether that revision can start Skeptic review. Agreement uses
the same policy on its comparison. A new proposal compares with the design
at the project commit the draft started from. An amendment normally compares
with the agreed revision in force. When a baseline has authored design files
that cannot be evaluated, the comparison uses the changed authored files.
For a migration, the saved import review also identifies the services that
need specifications. The original branch and reviewed commit must be
checked out before Agreement counts those import repairs as work or accepts
existing finished Flows as their evidence.

The Architect receives the overview of the saved revision from
`propose_change` or `revise_change`. If only the card opens, the reply gives
the exact `get_studio_snapshot` arguments. The Architect and Skeptic
read the scoped findings through the overview and `read_design_detail`.
The [Agreement gate](../internal/controlplane/studio_agreement.go) supplies
the browser's blockers and the overview's `agreement_state`. Work checks
that the proposal saved a dependency comparison. The proposal page reads
the exact comparison from Git, and `confirm_intent` reads it before saving
Agreement. Each blocker has a kind:

| Blocker | Agreement waits until |
| --- | --- |
| `decision` | Every Decision on a finished flow has an authorized choice, and every proposed removal of a previously accepted choice has been resolved |
| `review_note` | Every current review note that needs a decision is dismissed with a reason, or is addressed by a Decision whose answer is confirmed |
| `evaluation_failed`, `evaluation_not_run` | The draft's evaluation has run and the design compiles |
| `existing_program` | The request that chose the existing program still allows this proposal to change it, on one project history |
| `diagnostic`, `missing_specification` | No blocking diagnostic remains. A required specification finding appears as `missing_specification`. For a `client_package_name` diagnostic, the browser uses wording for the person. |
| `dependencies_unavailable` | Highbay can read the committed dependency comparison or the owner has reviewed a new proposal from the selected project commit. |
| `missing_flow_or_example` | The design has a service and a finished flow. A change to an existing design affects a service, finished flow, or flow example, and each affected service has the [required flow or example coverage](REFERENCE.md#confirm_intent). A proposal that only refreshes the selected project source can reuse a finished flow. |
| `defect` | The Architect repairs the open defect and the Skeptic passes its recheck on the proposed design. |
| `skeptic_running` | The current Skeptic review finishes. While it is the only blocker, the user may agree without it using `waive_skeptic` and the exact `waive_review_id`. |

The Change Card records the assigned review ID when it accepts a defect
recheck. It uses that proof for Agreement, the Skeptic's assignments, and the
Build's waiting fix. An adopted repair still applies when the finding's target
is unchanged. For an in-progress project with a pass and recheck without
review IDs, the saved assigning draft sequence identifies the pass. When an
Agreement carries that pass from a proposal, the saved pass records must
match. The findings and rechecks must reproduce the accepted report before
the repair counts as proved.

The control plane reads the exact earlier revisions saved with a proposal to
evaluate Decisions for the snapshot, Needs you, Agreement, and Story refresh.
An agreed predecessor supplies authorization for the same commitment. An
unagreed predecessor still owns a Decision that needs its agreement. The
Design update queue records and verifies the person's response when a draft
removes an authorized choice.

A Design change request records the subject and its names from the owner's
original proposal. For any Design update that requires evaluation, the
Architect evaluates the source prepared for its change, update and proposal
revision. At save, the control plane checks that the succeeded operation still
belongs to that assignment and that source folder. When the result belongs
in the ordinary draft, its write record names the exact applied update.
Recovery checks the saved proposal before writing any file, compares the two
saved designs, and leaves the project folder's merge history intact.

An owner who asks for an updated proposal reviews the selected project commit,
the replacement earlier revisions, and their new prerequisites in Studio. The
control plane records that source and the owner's instructions in the Design
update queue. It copies
the selected changes into an isolated assignment and checks that the earlier
revisions are still current when the Architect evaluates and publishes it.
The new proposal identifies its project commit, earlier revisions, reviewed
design, and dependency files. Work on the
ordinary draft can continue, and the earlier Agreement remains available
until the owner adopts a replacement. The proposal can reuse the Agreement's
finished Flow evidence when it preserves the request, earlier commitments,
authored design, test scenarios, and evaluated behavior. Skeptic review
is scoped to the new proposal.

When the Architect reevaluates a later request after its predecessors
merge, Highbay checks the saved project commit against their recorded
landings and the design files they contributed. If the later request keeps
its agreed design, Agreement checks its Flow evidence against that evaluated
project commit. Studio and waived reviews show what changed since the earlier
Agreement. Build checks the ordered agreements and their inputs against its
own base.

`AffectedServices` compares the build's base design with the agreed one and
returns the services whose contract, C4 container, client inputs, flow
examples or `docs/design/<svc>.md` changed. A build has one slice per affected
service.

### The import guard

After Story refresh resolves every service location, `internal/importguard`
checks service-design imports against the evaluated locations and any
generated package ownership available in the same Goa evaluation. It reads
referenced packages at the project commit used for evaluation. A design in a
`services/<folder>/design/` folder that no service location covers uses the
same design rules with no service, as in Build. Highbay applies the
[reviewed exceptions](REFERENCE.md#existing-service-import-exceptions), and a
new or edited violation fails the refresh.

An unchanged committed occurrence can wait for the consuming proposal's
comparison. That request's owner and current checkout determine whether the
Architect can submit it for review. Highbay compares the original and
proposed ownership of the committed source, with the evaluated draft's exact
findings. The owner accepts any required decision during Agreement. Build
still checks the full service source against the generated inventory and
the approvals that apply to the checked commit.

Generation writes `gen/highbay_imports.json`: for each service, its own
generated package, the shared generated packages it uses, and its client
packages. `internal/importguard` reads that inventory and each service's
source, without changing `go.mod`, `go.sum` or any file. The
[import check reference](REFERENCE.md#the-import-check) lists the complete
messages and remedies. The guard reports a finding for each of these:

| Finding | Example message |
| --- | --- |
| A package under `services/`, outside a `services/<folder>/design/` folder, belongs to a service the design does not declare | `no declared service owns this package` |
| Source sits directly in `services/<a>/clients/` | `this Go file sits directly in clients/ without a client package` |
| A client package has no C4 relationship | `client package "<pkg>" has no matching dependency in the architecture model` |
| A declared client package is missing | `declared client package is missing` |
| A client package has a subpackage other than `mocks/` | `clients/<pkg> allows only the client and its mocks subpackage` |
| `mocks/` contains a Go file other than `mock_gen.go` | `mocks/ allows only mock_gen.go` |
| An internal client holds a Go file with a name that does not end in `_gen.go` | `internal client packages contain only generated Go files` |
| Code imports another service; a service's design package may import another's design package | `imports <pkg> from another service. Call it through services/<a>/clients` |
| Runtime code imports an authored design package (`design/`, `diagram/` or a `services/*/design` package) | `imports authored design package <pkg>. Runtime code uses the generated contract` |
| Code imports a package of the system from a `testdata`, `vendor`, hidden or `_`-prefixed directory | `imports <pkg> from a fixture or ignored directory` |
| Code imports a generated package outside its own service's package and the shared packages the inventory lists, except in its generated command and internal client packages | `imports generated package <pkg> outside this service's contract. Use a declared client` |
| Code imports another module-local package outside its service directory and generated contract, unless it qualifies for [shared constants](REFERENCE.md#shared-constants) | `imports module package <pkg> outside this service's directory and generated contract` |
| Code outside generated wiring imports `goa.design/pulse` | `imports <pkg> directly. Use the service's generated Pulse client` |
| A client's public declarations expose a generated type | `exposes generated type <type>. Define the client-facing type in this package` |
| An external client's mock no longer matches its `client.go` | `external client mock is outdated. Run generate_code before checking again` |

The slice check applies the import rules to every service's source, and
checks the client packages, signatures and mocks of the slice's own service.
The verification gate runs the whole guard on the candidate against the base
commit's inventory. A symbolic link that leaves the module or links a Go
input stops the slice check with an error before the guard runs, rather than
producing a finding.

For a separate drawing review, the project server starts the Build from the
authorized starting commit and compares the agreed Model with that commit's
evaluated design. Only authored Model declarations, owned drawing outputs,
and announced verification prerequisites can enter its candidate tree. If
the starting commit lacks a service inventory, the server writes the original
package plan generated for that commit. If it lacks a test module, the server
seeds one from the committed module and the Tester prepares the flow checks.
Verification still uses the pinned candidate and suite, and Merge shows the
files from both. The reviewed landing stays with its Build. The original
feature's Change Card separately authorizes its next proposal on the exact
checkout the person chose, and the server permits work after the saved brief
matches that authorization.

The baseline or test repair check scans the committed service sources against
the same commit's inventory when present. A passing test result alone never
authorizes running the design on the host. For an existing Goa system design
without an inventory, the project server waits for the owner's request to
start design on that commit. It runs the committed design with the owner's
file and network access in a temporary copy, then checks the original sources
against the generated inventory. The server keeps the findings with the
passing check. A failure leaves the request saved for an explicit retry.
Discover groups them by policy and waits for the owner's choice. A migration
opens a separate Change Card and keeps the feature queued. If the owner
leaves the findings in place, the saved request identifies the passing check.

The selected commit supplies the [Goa entry package](REFERENCE.md#highbay-gen)
for the first draft and its review. A package outside the conventional design
directories adds its Go source and declared embeds to the contract staged for
Build and the Tester. The same package is subject to the design import rule.

When the Architect proposes a first change for an authorized Goa commit, the
control plane reads authored view coverage from the two evaluated designs. It
uses the package ownership computed by the Goa generator for each design to
check the same committed source files. The Change Card stores the original
normalized rules for later revisions on that commit and the exact new findings
with each proposal. Work, Studio and Agreement read the saved review. When the
evidence calls for a choice, the proposal revision identifies the commit,
relevant view coverage and findings the person can accept.

The project server reads that decision and the check's evidence for each
build. It supplies the [reviewed occurrences](REFERENCE.md#existing-service-import-exceptions)
still present in the starting commit to slice checks, rechecks of carried work,
and the checks for Verify and Live. For a proposal's architecture decision, the
server reads the exact confirmed agreement in the target or an earlier target
that landed in the current commit's history. It checks the authorized folder
and follows each accepted occurrence through the intervening commits. When
approvals overlap, the largest approved occurrence count applies. Every
candidate uses the import rules and these saved decisions.

When the owner chooses a separate repair of the committed Model, the
original Change Card records the repair's identity, starting branch and
commit. Highbay saves the repair brief first so it can reuse its ID and
submission time after an interrupted save. Work, the request page and
delivery wait for the original Change Card to record the accepted choice.
The Architect opens the repair brief to get a private draft prepared from the
accepted commit's saved design. Highbay retains this working folder with the
brief and evaluates it under the repair's own ID. The repair's saved design
has its own version history, so the feature's unpublished design never
becomes a prerequisite for agreeing to the repair.
The repair uses the ordinary numbered Build and verification
result and reuses the starting design's finished Flow. Before publishing its
first generated base, the server checks that
the evaluated Model shows the missing drawings with the same interactions
and that the exact Git tree changes only the Model declarations and their
generated drawings. The reviewed Merge records the exact landing. The original
proposal holds Agreement until the owner continues from that landing and the
Architect saves a proposal evaluated on its commit.

### Change Cards and builds

The control plane keeps Change Cards in its cards directory. Its internal
[records package](../internal/controlplane/internal/records) owns the files of
saved cards and evaluations: their names, how each is written and read, and the
directory’s writer lock, which a replacement server can inherit. The control
plane decides what a card says and when to save it. It uses
one write lock within the running server to keep an operation’s reads, checks,
and save together. It saves the authored design and module manifests in a
private Git repository under that folder. The card, its
archives, and the open build name the commit they read. An agreed revision
stays in force while the Architect works on a new proposal, until the user
adopts or declines it.

The card file holds the workflow state and names the immutable evaluation
for each saved revision. The Work view and assignment checks read the card
file and use the saved Story and service comparison inputs when they need to
evaluate Agreement. Contract Sheets and architecture previews open the detailed
evaluation for the selected revision. Revisions that share a baseline use the
same stored evidence. The server writes and syncs an evaluation before the card
that names it. A card with a design that names no evaluation can't be read.
Highbay lists the request as unreadable and leaves its file as it is. It does
the same with a build history it can't read, and starts no build without it.
[`unreadable_state.go`](../internal/controlplane/unreadable_state.go) decides
what the owner can do about either: read it again, submit the request again, or
reset the project. The workspace, a failed read of one request, a refused
design check and a refused build start all ask it.
[`cards.go`](../internal/controlplane/cards.go) and
[`card_evidence.go`](../internal/controlplane/card_evidence.go) decide what these
records contain. Only the records package may name their files, and `archcheck`
refuses other control-plane code that does.

Every save of a card holds the control plane's write lock, so it can't replace
an answer that another request stored in the meantime. `archcheck` refuses a
function that saves a card before it takes that lock, unless its name ends in
`Locked` because its caller holds it. Read the card under the same lock:
`archcheck` can't see a card that was read earlier. `archcheck` also refuses
growth of the `internal/controlplane` package itself. Put new code in its own
package under `internal/`.

The card also orders edits accepted from the document, an outside editor, or
a design Decision. The Architect takes the oldest unfinished update and
publishes the new proposal and the update's result in the same card write.
The private file issued to an outside editor keeps its accepted base, so a
later save can still be compared with the current proposal.

The control plane groups successive choices on one proposal when they share
the same pending update. An intervening document edit keeps its queue position.
Changing a waiting answer keeps the update ID and position. Highbay checks the
complete input again before claiming work prepared outside the write lock, and
uses each choice's own proposal revision to verify its declared commitment.

Before Agree, the Studio snapshot gives the page one review for the proposal
and for each earlier proposal waiting to save. The review carries the exact
choices and removals, the earlier revisions it depends on, and its brief
answers and examples. The Agree button carries the revision it showed. Under
the same lock it uses to save an agreement, the control plane checks the
submitted choices, removals, earlier revisions, and any brief answers already
recorded for the waiting proposal. In a group, the page replaces an earlier
reference only with the saved revision returned for that exact proposal in
the same action.

The saved Agreement keeps those references in design order. The proposal in
History keeps the earlier revisions used to prepare it. Studio and the Builder
read the saved references. A later agreement can require another review before
a build without changing the choices on the saved Agreement.

A choice keeps the Agreement that first authorized it while its promise
continues to stand. The control plane saves that source with the choice. A new
authorization uses the number of the proposal whose confirmation creates it.
If a person chooses the original promise again after a different choice or a
removal, the new authorization gets a different Agreement revision. Studio,
Builder and saved drafts can then match a removal to the same source and
promise the person reviewed.

Agreement captures the diagram arrangement alongside the evaluated design.
Opening an earlier agreement reads its saved views and arrangement. An SVG
export calls the pinned Model Go package with those inputs. Model starts
Chrome for that render and returns the SVG in memory. The project's editable
arrangement remains in `diagram/layout.json`.

```mermaid
flowchart LR
  Edit["Accepted document edit or Decision answer"] --> Card["Change Card and ordered updates"]
  Refresh["Owner selects a commit for a new proposal"] --> Card
  Card --> Review["Owner reviews every overlapping file"]
  Repo --> Review
  Review --> Card
  Card --> Draft["Architect evaluates the next update"]
  Draft --> Repo["Private Git revision"]
  Card --> Snapshot["Agreed design and saved layout"]
  Repo --> Snapshot
  Snapshot --> Render["Model SVG renderer"]
```

The control plane reads the saved proposal and pinned Git objects before
offering a review. For a refresh it applies the project changes and then the
earlier revisions in their recorded order. Each affected path shows the
change from the original proposal to the final starting file. The owner can
read the before and after versions from each source in pages. The same
preparation supplies the files the Architect will receive. For Markdown it
merges authored text and carries valid generated sections. When two versions
contain a section with the same name, a refresh uses the pinned project
commit's section. A saved edit or undo uses the current proposal's section.

The Change Card holds the exact proposal revision, source selection, overlap
descriptors and the owner's decision. If an earlier revision is superseded,
the card read offers Stop and Proceed refuses the stale review. Before taking
an approved update, the control plane checks that the same path and source
descriptors still apply. The accepted input file lists the approved selectors
so the active Architect can read the original proposal or a selected source
version. The server authorizes each read from the saved card.

The owner confirms a proposal, then chooses which ready agreements to add to a
build. Each design refresh records the earlier exact revisions that its draft
incorporates. A revision can enter the build when the earlier designs and their
commitments match the proposed membership. Confirming an earlier proposal with
the same design and commitments preserves that match. When either revision
records a project commit selected for a proposal refresh, the earlier designs
must also use the same project commit. The last agreement in the ordered list
provides the target's combined design.

The control plane saves the open build, finished builds, and agreements set aside
by the owner in one `build.json` record. It stages the file, renames it and
syncs the folder under the card lock. An accepted target has a fixed ID,
agreement list, design commit and project commit. Highbay saves those inputs
before it publishes the generated base or moves a build branch.

```mermaid
flowchart LR
  Proposal["Evaluated proposal and earlier designs"] --> Agreement["Owner agrees to the exact revision"]
  Agreement --> Add["Owner adds the ready prefix"]
  Add --> Target["Saved target and project commit"]
  Target --> Git["Generated base and carried commits"]
  Git --> Team["Builder and Tester assignments"]
  Git --> Checks["Retained checked commits for file review and assembly"]
```

The current build keeps these inputs and progress fields:

| Field | Meaning |
| --- | --- |
| `change_id`, `request_revision`, `started_at` | The change, the agreed revision the build started from, and when the build started |
| `number`, `base` | The build's number `n` and the project folder's commit the build started from |
| `targets`, `pending_targets`, `target_setup`, `paused` | Published targets, accepted successors awaiting setup, the saved stage and reason if setup stops, and whether the owner paused work. |
| `stories`, `design_commit`, `made_from` | The agreed Story, the private Git commit holding the evaluated design and module manifests, and the project commit and file versions the revision was made from. A base advance derives the next build's manifest from the new base commit. |
| `answers`, `examples`, `preserved_behaviors` | The confirmed answers, the card-level examples and the preserved behaviors, as agreed, copied at the same time; the Tester, which may not read the change, receives them in its assignment. On a Studio build the concrete examples usually live on flows, and `examples` may be empty |
| `roles` | `builder_and_test_writer`; `builder_only` when stored verification settings supply the tests; `test_writer_only` when no service changed and only flows or examples did |
| `builder`, `test_writer` | Each assignment; the Tester's carries its state, findings and accepted tests commit |
| `report_number` | The Tester's latest report, 0 before the first |
| `studio_build`, `attempt_id` | Marks a Studio build, and identifies this start across base advances |
| `base_generation`, `base_commits`, `pending_base_gen` | The current base generation `k`, the commit of each `highbay/base-<n>-g<k>`, and an advance saved before its commit was published |
| `design_deps` | The agreed archive versions and checksums, and content digests for imported repository packages outside the authored design |
| `worker_slots`, `slices` | Each Builder slot's handle and each service slice's state, slot, base generation and checked commit. A carried check also records the editing commit and its base generation. |
| `assembled_commit` | The candidate commit on `highbay/build-<n>` once every slice is checked; the first base commit on a Tester-only build |
| `last_repaired_run_id` | The failed run that last reopened slices, so one run reopens them once |
| `test_writer_only` | Marks a build with no Builder |

A slice saves its carry findings and its latest local check failure
separately. A passing working-tree check clears the local failure. A clean
check that seals the slice clears its carry findings. For a verification
repair, the control plane reads the saved failed run by `last_repaired_run_id`
and serves Builder-safe evidence to the slices the run reopened. Advancing
the dependency base keeps that evidence available during the repair.

The server's agent record maps each role to its folder and credential file. The build file holds no credential, and neither store writes the other's data.

### Studio builds

A Studio build takes ordered agreements whose combined evaluated system
declares at least one service. The owner calls `add_to_build` with the exact
agreement revisions and the build state shown on the page.

1. takes every Builder slot's copy turn and the Tester's working-copy turn without waiting; while another start, an assignment read, one of the Builder's tools or a report check holds one, the start is refused with `working_copy_busy` and nothing is saved;
2. checks that the observed project has no open build, the selected agreements form the ready prefix, and the agreed design can build on the checked-out project commit. It checks the Story's scenario names, test layout and Git identity before assigning the build number;
3. exports the build's base into a private staging folder, evaluates the design it holds, and computes the affected services; it refuses with `unprocessable` when no service contract, specification, flow or example changed, or when only flows or examples changed and stored verification settings supply the tests;
4. synthesizes the first **base commit**, `highbay/base-<n>-g0`, from the project's base tree and the agreed design and `go.mod`. It combines the project's `go.sum` entries with those from the saved design so generation can load new design dependencies in readonly module mode. It publishes generated contracts and clients and pins each service's implementation, command and composition owner in the import inventory. Highbay generates a command and initial service code for the services it composes. An adopted service keeps its existing command, constructors and interceptors. Highbay reads the pinned project's package imports to find the implementation used by its command. The base commit keeps the project's existing `eval/` module. When an adopted project lacks one, `makeDraft` renders the test module from the scaffold before the Architect edits the design. Story refresh resolves the new test module's Go dependencies in private compiler files against the captured project design. Highbay saves those files with the evaluated revision, and the first Build copies the exact files into its base. The Tester's preparation and report check read that published base to select the module, then regenerate its Story table and `eval/gen/`. See [the Tester's working copy](#the-test-writers-working-copy-and-the-report-checker).
5. chooses the number of Builders from the number of affected services, plans their slots, checks the agreed revision again, and saves the build;
6. publishes `highbay/base-<n>-g0` and one slice branch `highbay/build-<n>-<service_key>` per Builder slot at that commit (on a Tester-only build, it points `highbay/build-<n>` at it), then prepares the working copies. A missing copy with an interrupted update stops setup until the owner resolves the hold. When a missing folder still has a Git registration, setup stops and keeps the registration and its index. When the path has no registration and the branch is available, Git creates the copy. Once the copies are available, Highbay registers the roles, releases the turns and asks the server to start the missing workers.

| Affected services | Builders | Working copies |
| --- | --- | --- |
| 0 (only flows or examples changed) | None: a Tester-only build | `.highbay-tests` |
| 1 or 2 | One Builder, which takes the slices in turn | `.highbay-build`, `.highbay-tests` |
| 3 or more | One per service, at most 4; further slices wait in a queue | `.highbay-build-1` to `.highbay-build-4`, `.highbay-tests` |

The work under the turns has one five-minute limit; starting the agents has its own 45-second limit. Accepted work belongs to the server and survives the page closing.

**Slices.** A Builder reads its slice with `get_builder_assignment`, which
joins its copy to the slice branch. The Builder edits the service's
project-owned files under `implementation_dir` and, when assigned, in the
`writable_command_dir` package. For example, the Builder can maintain an existing
command package's `wire_gen.go` if the project owns it. The agreed design,
Go module files and Highbay's generated files are read-only.
`generate_code` refreshes the external client mocks. The Tester owns
`eval/`.

When a Builder has uncommitted files on a different branch or a detached
checkout, the control plane can save a review on the active assignment.
The Builder's refusal and the review show the same observed checkout, expected branch
and base, and affected paths. Build and Needs you read that one saved request.
An owner recheck reserves the Builder's copy turn and reads Git without moving
the branch or changing files. If it observes an unfinished Git operation or
index lock, it returns a conflict after rechecking the target and leaves the
last completed evidence and assignment in place. A pass retires the request
and gives the same assignment a new notice identity. The Builder's next marking read consumes
that notice. A replaced target retires its earlier requests.

~~~mermaid
sequenceDiagram
    participant B as Builder
    participant H as Highbay
    participant O as Project owner
    B->>H: Read or check the assigned copy
    H-->>B: Preserve ambiguous work and wait
    H-->>O: Show the saved review in Build and Needs you
    O->>H: Select Check again after preserving work
    alt Git operation or index lock
        H-->>O: Explain the conflict and keep the saved review
    else Completed Git observation
        H-->>O: Show current evidence or clear the review
        H-->>B: Notify the same assignment when the check passes
    end
~~~

`check_project` tests the assigned implementation directory and the root module's
other packages (not those under `services/`, `eval/`, `design/`, `diagram/`,
`docs/`, `skills/` or `ui/`), runs the import
guard for that service, and checks that the slice changed only the paths it
owns. A check that passes on a clean commit records that commit as the
slice's proof and marks the slice `checked`; a check of uncommitted files
passes without sealing anything and clears earlier findings. A failed check
sets the slice to `needs_changes` with its findings. When the slice is checked
and another slice is queued, the same Builder receives it. When the last slice
passes, the control plane merges the checked slice commits onto the current
base commit outside its lock, then, under the lock and only while the build is
still open with the same base and slice commits, moves `highbay/build-<n>` to
the result, the **assembled commit**, with a check that the branch did not move
meanwhile. It saves that slice as checked only after the move, so a failed
merge or move saves nothing and the slice's next `check_project` retries.
The control plane starts verification when the assembled commit and its tests
are ready. A failed run that needs repair sends the affected Builders a
Project channel notice.

**Base advances.** When a Builder adds a runtime library with
`update_dependencies`, the check helper returns the proposed root manifests
to the control plane. The control plane verifies that they preserve the
agreed design, the generated contract files and the design dependency
versions, records the transition, then commits a new immutable base,
`highbay/base-<n>-g<k+1>`. It moves the requesting Builder's clean copy to the
new base. It replays the other checked commits and tests their contents in
private operation files. A Git reference keeps each passing recheck reachable
before the build record names its commit as checked. Build file review and
candidate assembly read that saved commit. When the editing branch differs,
the build record keeps the source commit and its base. If Highbay reopens the
service, Build reviews its working files against that earlier base until the
Builder's copy advances.
A later agreement reuses that work only while the editing branch has no
checkout and still points to the saved source. A Builder taking work carries
its actual branch from the newest recorded base it includes, so a separate
later commit survives the transition. When a base advances, the control plane
reads the numbered branches of queued services. It records the new base as
pending for each existing editing branch and keeps that branch's base for
Build progress and file review. A new service without a branch starts on the
new base.
If Git's outcome is uncertain, startup or the next dependency update replays
the saved transition and validates any retained result before using it.
Dropping a build preserves its branches and retained checked commits. Git
ownership checks also use those references to identify another build's work.

**Repair.** When a verification run of the assembled commit fails, the
control plane decides which slices to reopen using only the Builders' view of
the report, in which each hidden scenario is renamed `holdout-1`,
`holdout-2` and so on. A failure of public scenarios that trace cleanly, through
their flows, Areas, calls and Pulse jobs, to some services reopens only those
slices and wakes only their Builders. The trace uses the design saved with the
build's own revision, so a newer agreement doesn't change who repairs it. Any
other failure, including one of hidden scenarios only, reopens
every slice and wakes every Builder alike, so no Builder learns which hidden
scenario failed.

The control plane derives `ChangeBuild.drafted_before_drop` from the agreed
revision's saved design provenance and the current actual drop. One predicate
serves build admission before preparation and before save, `get_build`,
`drop_build` and the build rendering included in change-list versions. The
fact describes only this refusal, not overall start eligibility.

The project owner can prepare a comparison for any still-eligible passed
run. The control plane reads the run and checked-out branch and integrates the
exact commits and generated files in private Git storage. Preparing again uses
current Git settings. Equivalent results keep the same comparison. Before
opening another offer, the merge owner checks for the landing of an interrupted
write on its recorded branch and saves a proven result through the same closure
as a normal merge. File reads in Build and Validate share the immutable
comparison reader. Each caller resolves and authorizes its own versions. The
project retires the prepared objects when the build closes.

`merge_change` and `approve_and_merge` are the user's alone.
`approve_and_merge` saves the approval as `approve_merge` does, then merges;
once the approval is saved, the merge runs on the server even if the browser
disconnects, and a refused merge leaves the approval saved for `merge_change`
to retry. The merge checks that the live approval still matches the open
build, revision, candidate commit, report digest and selected tests. It also
checks the complete reviewed tree before writing and verifies its exact
landing on the named branch before closing the build. The
control plane holds the working-copy turns and rechecks those bindings before
writing to the project repository. It merges the candidate and accepted
written tests into the checked-out local branch the page showed, with clean
tracked files, and commits the Change Card's diagram layouts into
`diagram/layout.json`. It protects untracked files. If a merge step fails, it
attempts to restore the branch, index and tracked files. The team owner
rechecks the build's change ID and start time before stopping its workers. The
same cleanup follows a drop or a manual merge observed by the supervisor.
Build reads report state without performing cleanup.

Before a Git worktree read or content merge, the merge owner checks attribute
and configuration sources. Attribute files, custom default merge drivers,
command hooks and configuration that candidate commits can replace can block a
server merge. This prevents Git from selecting those commands during a Highbay
merge. A feature's merge refusal can guide the owner to merge the checked
commits with Git. A baseline test repair, dependency update, or legacy cleanup
applies through its saved Highbay review. Test repair checks the attribute
files the worker adds or changes before it runs the candidate. Approval still
checks the destination and its local Git settings before writing. Unused filter
definitions, external configuration includes, trusted filesystem hooks and
signing keep their existing behavior.

The browser reads `get_workspace` for the saved changes, the agents' state,
and the requests shown in **Needs you**. The control plane reads them from
the same sources as `list_changes`. It uses the Agreement gate to list proposals
the owner may agree to, including proposals that allow an explicit review
waiver. The same owner supplies proposal attention to Work, **Needs you**,
and project status. An outstanding review needs attention only when Highbay can
confirm a stopped reviewer (`Retry`) or observes with healthy terminal and
Chorus views that the current Skeptic is neither subscribed nor in its first
managed startup turn (`Reconnect`); unavailable observations report uncertainty
without prompting intervention. The retry action rechecks the exact review and
proposal revision under the project's Skeptic launch lock. Unreadable cards
are reported alongside readable work in the workspace. Agents using
`list_changes` receive an error if a card cannot be read.

The browser keeps one `wait_for_changes` open. The version advances when
any of the saved work changes, a card can no longer be read or is repaired,
or the build, team, channel, Story evaluation, or live target changes.
The browser then refreshes the overview and the selected change.
It reads the channel conversation when the user opens it and requests
terminal access only when the user selects an agent.

<a id="the-studio-page"></a>

### The browser workspace

The person can submit a brief from a browser session. The control plane
saves the exact words and the attachment files in one directory publication
under the Change Card store's lock. A browser-generated submission UUID
names one exact input for the project owner. Replaying the same input
returns the saved brief without a second wake. A separate Architect tool
uses the authenticated coding session and the user's words to recover an
unproposed brief from that session.

After the brief is committed, the project server can notify an attached
Architect or start a managed one and post a notice. The notice names the
change and carries no file bytes. Opening the request with `get_brief`
settles the first notice. The page shows the Architect at work only when
the Architect or Highbay can take the next step. The browser reads saved
state separately and can request another wake for the same brief.

When the Architect starts a request or migration, the control plane saves
it, releases the save locks and opens it through that same read. Saving a
proposal or revision opens the overview for the revision just saved, even
when the agreed revision remains in force. If the read fails, the server
returns the saved identity and the call to reopen it. The agent can recover
without another write.

```mermaid
sequenceDiagram
    participant User as Browser
    participant Cards as Control plane
    participant Project as Project server
    participant Architect
    User->>Cards: Submit words, files, and draft UUID
    Cards->>Cards: Save the brief and files under one change ID
    Cards->>Project: Request a wake for the change
    Project->>Architect: Notify the Architect when reachable
    Cards-->>User: Return the saved brief
    Architect->>Cards: Open the brief
    Cards-->>Architect: Return the exact words and file paths
    Architect->>Cards: Save the first proposal for the same change
    Cards-->>Architect: Return the saved card and design overview or the call to reopen them
```

The browser entry point signs in with a one-use link and polls for saved
changes while visible. Its transport uses the Goa-generated routes and
result validators. The browser stores the submission UUID with unsent
words so a reload after a lost reply can recover the saved brief. The
server owns all saved briefs, read times, accepted proposals, and
revision state. See [the workspace contract](REFERENCE.md#views-page).

When the person opens Walk or Inspect, the browser reads the evaluated
snapshot for the addressed revision. The evaluator supplies the changed flow
keys, authored view keys, and the steps that fire together. The browser uses
these keys to show the corresponding Story and Model diagram. Contract
addresses also name the service and its exposure, such as a method's gRPC
interface. The merged design reads the evaluated repository commit.

The workspace build checks the vendored Model viewer against the version
in `go.mod` and includes it in the page's hashed script. An arrangement on
the merged project reaches `diagram/layout.json` only when the person saves
it. The browser keeps the arrangement until then. The control plane writes the
file only while the project is on the commit, and the file has the content,
that the arranged diagram was drawn from. See
[`save_current_design_layout`](REFERENCE.md#save_current_design_layout).

<a id="the-test-writers-working-copy-and-the-report-checker"></a>

### The Tester's working copy and the report checker

`internal/testwriter` owns the Builders' and the Tester's working copies—linked Git working copies of the project at `.highbay-build` (or `.highbay-build-1` to `.highbay-build-4`) on slice branches and `.highbay-tests` on `highbay/tests-<n>`—joining each to its branch on the first assignment read, checking build-branch lineage, and preparing, checking and recording accepted tests as a commit on `highbay/tests-<n>`. On a Studio build, `highbay/tests-<n>` starts at `highbay/base-<n>-g0`.

Before advancing an assigned Builder or Tester branch, `internal/testwriter`
replays its commits onto the new base in Git's object store. It checks the
files the resulting commit would replace in the current checkout before it
cleans prepared tests or changes the working files, index, or branch. The
control plane saves a working copy review for the project owner when ignored
files block the update. It holds an already submitted Tester report until the
owner rechecks the copy, then resumes that report through the report checker.

For an admitted same-branch update, the control plane saves the working copy's
directory identity, branch, old and proposed commits, and the exact
assignment or report in the project build record before the copy changes.
When the branch command ran but its result is unknown, Highbay rereads the
branch, affected files and staging area outside the card lock. It can
finish the automatic update if all three agree with the proposed commit.
If Git exits with its fatal status and the branch has moved, the owner
must review the copy. A failed update that cannot safely put the files
back leaves the copy held. The reverse checks for ignored files in its own
direction and uses Git's two-tree merge, which leaves unrelated edits and
index entries alone. This record belongs to the copy and survives restart, target
replacement and Drop. Assignment reads and report handling check it before
they use the copy. The owner can open any affected path's committed versions
and diff from that exact pair in the project's Git object store while the
hold exists. The comparison reads only committed objects, independent of
the checkout's files and index. The owner can explicitly finish an already
installed, current update. If Drop or a replacement refuses the branch
write while the same operation owns the copy, Highbay restores the
previous files only when the affected files and index still match its
installation and inspection finds no ignored path the reverse would
overwrite. After a restart, the owner can choose to restore an installed
update that is no longer current. Highbay rechecks those same conditions before putting
back the previous files and clearing the hold. A checkout that coherently
agrees with its branch can be released without a Git write.

When build setup encounters a missing working copy whose Git registration still
survives, pre-save inspection allows the build to save so worker preparation
records a reviewable setup offer (`CopyOffer`) on the stopped target instead of
discarding staged work or failing with a dead end. Accepting restoration
converts the offer into a project-owned slot hold (`CopyHoldID`), and a
verified replacement or unverified device/inode match cannot bypass the offer
through `finish_build_setup`.

When a missing working copy's Git registration survives—whether from stopped
build setup, an interrupted verified branch update, or an older hold saved
without a registration ID—`internal/testwriter` inspects the registration's
current HEAD, branch, and verified index without modifying Git or disk state.
The owner reviews any staged differences (`setup_source`, paged independently
of any earlier committed branch-update comparison) and confirms restoration
against the exact `review_version` digest. `ClaimCopyRestoration` verifies that
today's `MissingCopyObservation` (registration device/inode, ID, and source)
still equals the reviewed observation before opening or creating anything, then
creates a fresh `0700` private preparation folder directly under the common Git
directory (`highbay-preparation-*`) and holds open handles while `Restore` checks out and
verifies every staged entry outside the card lock. Only after every entry
matches does `Restore` invoke the control plane's `publish` callback, which
acquires the card lock, re-validates the saved hold and active build
dependency, performs the atomic non-replacing rename, and commits the outcome
in the same lock hold. A clean setup restoration on the active build's expected
local branch with no staged edits, active Tester check, or pending Tester
report releases the hold (`outcome: "released"`) while leaving build setup
stopped for explicit owner retry. Restored staged edits, detached commits,
other active branches, and all branch-update holds stay held
(`outcome: "held"`). For a verified branch update whose registration and
registration ID still match, Highbay rebinds the saved folder identity after
publication so the owner can finish or restore the update; legacy holds saved
without a registration ID never rebind or run historic finish/restore actions.

When a held working copy is present on disk with uncommitted changes on its
branch or a detached commit (`changed_files` or `unkept_commit`),
`internal/testwriter` inspects its Git staging area through
`InspectCurrentCopyStaged` and `VisitCurrentCopyStagedChanges`, reading only
Git's index and objects without reading working-tree files, ignored files, or
links. Staged changes appear under `setup_source` with a separate
`"present-staged"` comparison key so present-copy and missing-copy file keys
never cross. Verified unstaged-only changes set `staged_edits: false`; an
unlinked, locked, or unreadable staging area maps to `copy_replaced`,
`registration_locked`, `git_index_locked`, or omits `setup_source` rather than
claiming there are no staged changes. Opening a staged path rechecks the
reviewed registration, index, and open review before and after reading so any
intervening change is refused.

Startup reconciliation (`recoverStoppedCopyPreparations`) inspects every saved
preparation before requests and background workers start. A preparation already
published at the role path clears its preparation record (and rebinds a
matching verified branch update's folder identity). Any unpublished preparation
or pre-unification recreation folder receives an opaque review ID
(`PreparationToPreserve`) so restarts never resume writing into or removing
earlier folders. The review displays the located folder (or notes when none can
be located) and hashes that exact visibility into `review_version`, so retrying
or releasing requires explicit owner confirmation while leaving earlier folders
untouched.

If both the role path and its Git registration are absent, `InspectEmptySlot`
reads the repository's worktree listing into a value-comparable observation
shared with `MakeCopy` and `InspectCopy`. When an external working copy outside
the slot holds the reserved branch, the review returns `branch_in_use` with the
exact refusal message from `EmptySlotObservation.Refusal()` (describing what is
at that path without following links, starting with any lock, naming no shell
commands) while the browser renders a concise **How to free the branch** link
to the Reference section (and does the same on typed `tests_branch_in_use`
refusals from `add_to_build`; only persisted stopped-setup reasons—after
passing through `WithoutAbsolutePaths`—append the Reference section name). Otherwise, when
neither the role path nor its branch is registered elsewhere, the owner can
confirm `release_deleted` against `review_version`. A single active-build
dependency predicate (`slotBuildDependency`) governs summary, review, release,
and restoration across active and successor builds: a build that still depends
on the lost copy must end first (unless stopped setup will prepare the copy on
retry with no pending Tester report), and an active or unconfirmed Tester check
holds review actions in `waiting_for_tester_check`. Legacy holds release
metadata only, settling only an exact matching pending Tester report (retaining
its saved coverage statements) and reporting actionable reconciliation reasons
for uncommitted, ignored, unchecked, detached, wrong-branch, later-commit,
unrelated-commit, or different-report states.

Dependency updates publish the new shared base and mark editing copies as
waiting to adopt it before attempting the requesting Builder's copy update.
A copy refusal leaves that shared base available. The Builder's copy turn
protects the update while Git reads and changes the files outside the card
lock, including during restoration. The short conditional branch write
shares the card lock with Drop and target replacement, so it cannot adopt
a target after the owner replaces it.

The evaluation module's generated code belongs to the Tester's preparation and
report check, not to the build start. When the Tester first reads its
assignment, and again at each report, `Checker.Prepare` and `Checker.Check` in
[`internal/testwriter/prepare.go`](../internal/testwriter/prepare.go) and
[`internal/testwriter/check.go`](../internal/testwriter/check.go) read the
contract files of the base commit, render `eval/design/story_tests.go` from the
build's saved Story, and generate `eval/gen/` with `GenerateSuite`: the
evaluation packages, `eval/gen/topology/cluster_gen.go` and the
[evaluator command](REFERENCE.md#system-test-module). Prepare generates them
from `.highbay-tests`. Check generates them from its private copy, so the
Tester cannot change what is required, and builds from there. Each writes
them into `.highbay-tests` only under the copy's Git index lock, while the
copy still holds the branch, commit and staged changes that were read, and
holds no lock while the generator runs. An accepted-tests commit records every file
the check built, including the regenerated Story table and `eval/gen/`, so a
merged build brings them onto the user's branch, and a later build's base
commit holds them.

When the target advances, the Tester keeps project files under `eval/gen/`.
Highbay resolves a replay conflict there only when both commits identify
the file as generated. During preparation and checking, `internal/genpublish`
compares obsolete files with the pinned base. An edited record in the
working copy cannot authorize deletion. Verification and live starts use
the same ownership checks on the common ancestor and accepted test commit
[when checking a candidate](REFERENCE.md#verify_change).

The control plane runs one report checker per project. It starts when the
server binds the team and drains before the stores close. The Builders' copy
turns and the Tester's working-copy turn (`ControlPlane.workingCopyTurn`)
guard the working copies. The workspace lock is the outer gate. The Builder
copy turns come before the Tester's turn, followed by the report lock, the
draft lock, and the card lock. The
draft lock (`ControlPlane.draftMu`) serializes the Architect's draft and the
list of agreements it was made from. A build start takes the Builder copy
turns and then the working-copy turn and releases them after registering the
roles. The Tester's assignment read and each report check hold its copy turn
while writing the required tests. The report lock (`ControlPlane.reportMu`)
makes a newly arriving report wait while the checker confirms the checked
build, records the accepted tests and saves the verdict. Running and building
the Tester's code happens outside the card lock. When a Tester-only build's
tests are accepted, the control plane starts verification after releasing
these locks. [Story flows and the tests a build requires](STORY_TEST_DESIGN.md)
describes [the copies](STORY_TEST_DESIGN.md#the-test-writers-working-copy) and
[the check and its findings](STORY_TEST_DESIGN.md#how-highbay-judges-a-report).

After a report check confirms the tests branch includes the current base,
and before it prepares the tests, the control plane saves the admitted
operation in the project build record and marks that operation active in
check work. The report identity determines which report can receive the
verdict. The active evidence protects the project's Tester copy even if the
verdict write fails or another build or report replaces the checked one. When
Highbay proves the commands stopped, it clears the evidence and can retry the
same report. When cleanup is unconfirmed, Project and Build derive the owner's
recovery action from the operation evidence. Owner confirmation saves a
stopped verdict for any queued report before removing the marker. Once
operation cleanup finishes, the same write that releases the copy makes the
current Tester's assignment unread. The assignment read and notice both derive
from that saved state. Reading it keeps the same delivery generation open, so
a Tester whose response was lost can read the full assignment again, and the
supervisor can remind an idle Tester once. Reports leave confirmed cleanup for
the owner to finish. After cleanup, a report can start the next check when it
entered with the current reissue and the Tester has read that assignment. The
save checks those facts again after inspecting Git. A newer target and a
replacement directory do not release the copy.

Preparing the required tests before the first report uses the same saved
operation, for report 0 and the assignment's attempt on its target. The
attempt starts at 0, grows each time the owner prepares the tests again or
confirms that a preparation's commands stopped, and returns to 0 with every
new target. A failure saves `could_not_run` with a typed repair and no step:
`testerCheckReading.preparationNext` derives the step, who takes it and the
next action on every read, and `prepare_tests_again` admits only the target
and attempt that action names, so a page showing an older failure changes
nothing. `testerConfirmationEffect` decides what confirming the operation does
to the open build for the notice and the confirmation alike. The preparation
saves its outcome only for the attempt it prepared. A server stop whose
commands ended saves no verdict and leaves the assignment unread, so the next
read after the restart prepares it.

An interrupted confirmation can leave a stopped verdict with a step that
tells the Tester to report again. While the saved confirmation still holds
cleanup for that build and target, the build reader gives the Tester the
cleanup step instead. Retrying the same owner confirmation frees the copy and
reissues the stopped report's assignment, even if the marker is already gone.

When a Builder or Tester reads an assignment, the control plane prepares the
reply, then reloads and validates the target under the card lock before it
records delivery. It checks the original caller's context before publishing
the read marker. A prepared copy, a Git base update, or a saved test verdict
can outlive the calling request. If the call ends before delivery is
recorded, the next live read can still get the work or notice.

### Verification runs and the live target

The Tester submits stated scenario coverage of the built answers and
examples, including the examples declared on flows, with its report. The
control plane validates those requirement IDs before report mutation, checks
scenario IDs using the program's existing listing, and saves statements with
the matching report and accepted commit. Saved records are judged when they
are accepted; reading them back checks only their shape and identity, so a
record accepted under an earlier rule still reads after the rule changes.
The build read exposes accepted
statements only. Verification selects the report and its tests commit in the
same locked read and copies the agreed basis and statements into its immutable
request. Approval reads that snapshot; it never substitutes today's card or newer
report. Old-run absence and configured evaluators remain explicitly not
recorded. These are writer statements, not Highbay's judgment of assertion
meaning; see [the report contract](REFERENCE.md#report_tests_finished).

One function, `testsChoice` in [`verification_plan.go`](../internal/controlplane/verification_plan.go), chooses which tests judge a change: the suite named in the stored verification settings, or the tests accepted for the change's build at its revision. Verification runs those tests, approval requires the approved report to have run them, and a saved approval is shown only while they stay the same; `verificationPlan` builds a run's configuration from that choice. On a Studio build the Builder names only the change, the revision and the assembled commit.

In Discover, the project owner opens files named by current repository
findings. The [repository classifier](../internal/repoclass/inspect.go) records
paths and whether each is a regular file. The saved dependency check can also
name the selected module’s committed `go.mod` when the evaluator cannot parse
it. The [control plane](../internal/controlplane/repository_finding_files.go)
uses the current finding's paths for previews, path search, paging, and
permission to open regular files. It rechecks the selection in the bound
workspace, then reads the exact Git tree for a committed selection or a
regular file under the selected folder before its first commit. For a service
boundary check, the control plane reads the saved findings to derive distinct
paths and rule counts across the check. Both
lists bind their cursors to the selection and filters without storing a search
index or reading file contents. See [the file operations](REFERENCE.md#list_repository_finding_files).

Before a Studio candidate is built for verification or for the live target,
the candidate-versus-base gate in
[`studio_verification_gate.go`](../internal/controlplane/studio_verification_gate.go)
refuses it with `conflict` when it commits a `go.work` or `go.work.sum` file,
when any design or contract file (`design/`, `services/*/design/`,
`diagram/`, `docs/design/`, `gen/`) differs from the current base commit, when it
changes a design dependency's archive or the contents of a local package the
design imports, or when the import guard reports a finding against the base
commit's inventory. A run that uses the project's Highbay test suite builds
the command packages recorded in the base commit's `gen/highbay_imports.json`
and the [evaluator command](REFERENCE.md#system-test-module) from the tests commit.
For example, a service whose existing main is in `services/orders-api/cmd/run`
keeps that command path. A configured evaluator supplies its own build and
startup commands. Before Highbay compiles the project's test program, it
downloads the modules that the base and the test module each require. It
then loads the agreed design's packages offline in both modules. The run
fails when the test module loads one of those packages, or a package they
import, from a different module, or when a module that both load has a
different version, replacement or archive checksum. For example, a test
module that selects a newer `example.com/lib` from which `lib/feature` moved
to its own module is refused, even though `example.com/lib` itself provides
none of the loaded packages there. A test module that loads none of the
design's packages has nothing to compare. A test module that imports one of
them must require the project and replace it with the local copy.

For project-owned commands, the Tester cites the files that define how to
start the service and proposed dependencies. The owner approves that setup in
Build. The control plane checks that every development variable name appears
in a file cited by the service or dependency using it. It records the matching
paths for the review. Verify and Try it live pin the approved version and
check its cited files against the assembled commit. The suite starts services and dependencies,
waits for readiness, and receives selected development values separately from
model settings. Highbay-generated commands use their generated listeners.

When authored Goa code imports a repository package outside the draft, the
evaluator streams its Go and embedded files from the pinned project commit.
It records a package digest in `design_deps` under its module-relative
directory, such as `./internal/limits`. For a local replacement such as
`replace example.com/shared => ./shared`, the evaluator also reads its
manifests and records a digest under the replaced module's path. The Tester
and verifier read the same inputs from the immutable build base when they
prepare the suite. The suite can mirror the replacement as
`replace example.com/shared => ../shared`.

A Builder assignment lists the packages in its service that the agreed
design reads. Slice checks and carried work compare changes against the same
agreement before they record a passing slice. The build base cannot contain
different bytes for the pinned packages.

The build read returns `required_tests` for every caller, derived from its
saved Story with `designeval.StoryScenarios`. Build, assignment and run-review
reads share one conversion to the generated `RequiredTest` type; the count is
the list length. Each required test lists the IDs of the examples its flow
declares as `example_ids`. The page presents these requirements beside the
independently correlated findings strings, without inferring a relation between
them. The list is derived on read.

At acceptance, the control plane copies the open build's agreed Story and build
identity into the immutable request owned by `internal/verifyrun`. This evidence
survives later revisions and builds; runs without recorded context never borrow
the current Story. The user-only `review_verification` read returns that snapshot
and an approval observation without changing workflow state. It reads each
Agreement named in the run from the Change Card to show its waived review
receipt and any applicable open defects. The merge document uses the same
defect selection. The run review's required-test mapping comes from
`designeval.StoryScenarios`, the same owner used by generation;
operator-evaluator mapping remains explicitly unknown. The read and
`approve_merge` share `readApprovalInputs`, `checkApprovalReport` and
`recheckApproval`; the write holds the final lock through persistence. A readable
run alone does not imply approval, and an observation grants no lease.

`internal/verifyrun` owns the run directory. When the server accepts a run,
it saves the checkout stage in `progress.json` before making the request
visible. The detached supervisor holds the run's lock while the executor
builds the candidate (the Builder's commit under verification), compiles the
tests, describes and runs the suite, and saves the report. The executor
atomically replaces the progress record at each stage boundary. After reading
the suite declaration, it also saves the total number of scenarios.

A server read uses the supervisor's lock to identify the live run and reads
its latest stage from disk, including after a server restart. When the
supervisor releases the lock, readers use its saved outcome. The executor,
test program, and candidate programs run as ordinary processes with the
user's file and network access in the run's process group. A process that
starts its own session leaves that group.

On cancellation or timeout, the supervisor signals the executor. During
`go mod download`, the executor signals its own group so Git can remove its
fetch locks before the supervisor drains the group. Once the suite starts,
the suite receives the stop signal and gets time to save a partial report.
The supervisor enforces the same hard deadline in both cases. Closing the
control pipe when the supervisor dies still ends the whole group immediately.

The generated `eval/gen/topology/cluster_gen.go` starts each scenario's own
copies of the system's service programs, its fakes of external systems and
its declared dependencies. `verify/suite` starts the native servers a run
shares among its scenarios, and only those the design needs: one Redis when
the system declares Pulse streams or pools, and one Temporal development server
when it declares Goa-AI agents. Each scenario receives its own namespace,
`sc-` followed by a random suffix, which prefixes its Pulse stream and pool
names and is registered with Temporal. For Temporal, `verify/suite` starts the
pinned server that `highbay up -temporal` installed in the folder
`HIGHBAY_BUILD_TOOLS_DIR` names, or `temporal` on `PATH` when none is
installed. Highbay looks for `redis-server`, then
`valkey-server`, on `PATH` and requires version 7 or later. When neither is on
`PATH`, the run fails with `resolve Pulse Redis: Pulse checks need
redis-server or valkey-server 7 or later`; when one is found but older than 7,
the error names that program and says its version must be 7 or later.

The control plane runs at most one live target. The Builder starts one with `start_live_target`, which names a confirmed change and a candidate commit and uses `verificationPlan`: without stored settings, the current build's accepted tests and approved service startup start the candidate's programs with `--live`; a stored evaluator needs no build. The user starts one from **Try it live** with `start_result`, which names a verification run that passed. `internal/verifyrun` saved that run's plan when Highbay accepted it, and the live target uses the plan as it is, so an earlier result runs the commits, tests and service startup it was checked with. Only the user can start a saved plan: an agent's start always needs the current approval of the service startup. A live target of a system runs every service and lists each one's loopback address and prompts; a prompt draft names the service it belongs to with `service_key`. What to start is checked before waiting for another start, then checked again with the model snapshot under the start lock before the running target is stopped. For a saved plan that includes whether the run's report describes the commits and revision its plan names, and whether the repository still holds those commits. A refusal preserves the current target and its prompt drafts. `verifyrun.AppID` identifies what a plan runs by its content, without the folders and request revision that belong to one check. A live target and a reviewed run both carry it, so the page recognizes a result's app whoever started it, and tells apart two checks of one commit that used different tests or another startup. The user's start and stop also list the changed prompt wording the page showed. One lock orders three steps: recording a draft's version before it is sent, comparing that list with the recorded versions, and disconnecting the target. A draft recorded first makes the comparison refuse a list without it, even when the target's answer is late or lost, and one that comes after the disconnect is never sent. So the user never loses newer wording than the page showed. The Builder's own start and stop discard its drafts without a comparison.

The suite generator records whether the generated `--live` command needs a
model gateway in `highbay-live.json` beside its `main.go`. The control plane
reads both files at the accepted tests commit, checks them against the
generation record and checks the declaration against the command's exact
bytes. A command verified to start without a gateway receives no model
settings. The [live-target reference](REFERENCE.md#start_live_target) describes
when a model is required and what to do when the declaration cannot be verified.

`internal/verifyrun` owns the live executor's process group and temporary directory under the Change Card folder. For written tests with a direct provider, `LaunchLive` passes the held settings over standard input rather than in the executor's starting environment. After preparation, the executor constructs the provider and serves a loopback model gateway; the accepted test program gets the gateway address and target key, without provider settings. The SDK constructor belongs to the command composition root, while `internal/verifyrun` owns gateway and process lifetime. A chosen gateway passes through, and evaluators in stored verification settings keep their existing provider-settings path. Gateway answers preserve structured model error types with server-authored messages instead of provider error text; the pinned Anthropic SDK's API-key precedence remains unchanged. See [model provider settings](REFERENCE.md#model-provider-settings) for that setting's limits.

Highbay sends prompt drafts to a running target with a key minted for it. An unexpected executor ending unbinds drafts and stops the entire group. Only after confirmed cleanup does the control plane retain one in-memory `ended` value containing the commit, build target ID, ready time, observed-end time and fixed recovery message, without the process, key, provider settings or draft map. Failed cleanup keeps the target owned and `not_confirmed_stopped`. Explicit successful Stop or an accepted replacement clears the observation, and restarting the server loses it. An accepted start that fails leaves one `start_failed` value the same way, with the commit, build target ID, the failure time, the step that failed and the message its caller received, so a page that was closed during the start still shows why it failed. It lasts until the next accepted start. Closing the control plane stops the target and gateway; an open model stream never delays that cleanup.

Stopping a live target during preparation lets its executor stop a Git
download before closing the control pipe. A ready target still stops
immediately. If the parent dies, the pipe closes and the executor kills its
group immediately.

The project composition root supplies one required `BuildCacheDir` in
`controlplane.Options` whenever either test source is configured. The
operator-level `build-cache/` sits alongside the project state folders, outside
the workspaces. The path travels as an explicit argument through the internal
supervisor, executor and live roles. Saved
requests, live records and verification plans contain no cache path.
`verify.Prepare` passes it as `candidate.BuildSpec.BuildCacheDir` for candidate
and test-program compilation; `WorkDir` keeps only operation-owned scratch and
staging. The standalone `highbay verify` composition root instead supplies a cache
under its own work directory. The control-plane composition also supplies the
operator cache to its design evaluator, each fresh initialization generator and
the test-report checker. Each operation owns its scratch and outputs. Direct
evaluator and checker constructors retain their private cache defaults.

The operator cache survives Stop, Close, restart and run pruning. Go maintains
its entries. Concurrent projects use the cache on one machine's local
filesystem, with canceled compiler scratch left to the operation's cleanup
owner. The user can delete the cache while all projects' operations are idle.
The next build recreates it. No cache entry skips checkout, output publication, digest
measurement or test execution.
A cache hit is never a passed check: refreshes still evaluate the design,
initialization still generates and checks the starter, and report checking still
builds and lists the test program against its required tests.

Cache ownership provides no confinement. Go checks existence and recorded size
when reading cached package files, not compiled contents against selected
source. Same-user code can plant a compiled package that a later build links
into the candidate or test program, so its report can bind a binary the
selected source would not produce. This joins the trusted module cache, toolchain, executable search path and
Highbay's files. Deleting the build cache forces recompilation but does not
authenticate those other inputs.

`check_project` and `update_dependencies` run with the developer's Go
installation for the host operating system and architecture. Baseline checks,
repair, cleanup, and clean Studio slice checks export the selected committed
files directly into a private execution directory. Checks of a live Builder
tree copy the held directory. Dependency updates compare the live manifests
with the copied input before writing the new manifests.

For [declared test modules](REFERENCE.md#prepare-separate-go-modules-used-by-tests),
the check exports the authorized Git blobs into a manifest directory beside
the test source. It validates each fixture's local replacements and includes
the selected root's manifests when a fixture refers to it. Go runs each
download with the fixture as the main module and with the developer's
download settings. Test Repair and Legacy cleanup use the starting commit
for that manifest directory. The normal root download uses the actual test
tree, and test processes use the shared Go cache with downloads disabled.

A native check keeps its operation lock, capped output, source references
and diffs in the Highbay project data. It prefers a short physical execution
directory on the same executable volume outside the source grant, so a
separate temporary filesystem does not need space for the source or Go's
test binaries. When that placement is unavailable, it runs in the operation
directory and gives Go a short temporary name if the physical path is too
long for Unix sockets. Before populating an external execution directory,
the check records the directory's identity while holding its operation lock.
Recovery can clean that directory under the lock if the operation has no
active command marker. It verifies that an existing directory still belongs
to the check, including after a volume remount. It treats a missing execution
directory as cleaned up only after it verifies the original parent.
The server stages evidence in the locked operation directory. The helper reads
the import scan there and records the log and test failures in that same
directory. Cleanup reports when the directory's name now points elsewhere.
Repair and cleanup patches store the capture ID, byte length, and checksum
with the patch in one file. Highbay publishes it by atomic rename after Git
finishes. To recover missing or damaged evidence, the owner selects the
exact settled check. The server checks its saved file list against the
recorded Git commits and writes a new capture under the operation lock.
Older page cursors cannot address the new capture. See
[Recover a repository diff](REFERENCE.md#recover_repository_diff).

Each start that fails before opening a log can leave one
empty operation directory. Startup recovery inspects that entry along with
the other operation directories. The project state owner removes it on
reset or retirement.

A check helper supervises Go commands in process groups. The project server
keeps the helper's input open while it owns the check. The server releases
the operation lock after a failed start or after the helper exits and
recovery finishes. An unrelated process that inherits a copy during startup
cannot extend that lock after ownership ends. If the server stops first,
the helper holds its copy while it stops the Go commands and finishes the
saved output. It removes scratch after confirming the processes stopped.
If that removal fails once the check's result is ready, the helper sends the
result with the failure. After the helper exits, the server's recovery removes
the files the helper left only once it verifies that the folder at the recorded
name is still the one the operation's receipt records and that its owner record
names the operation. A folder that lost its owner record is removed only while
it is empty: recovery never removes files from it or writes an owner record
into it. When that removal succeeds, the result stands and the failure goes on
the trace. When the recovery finds no receipt or no folder at the recorded
name, cannot verify the folder, or cannot remove it, the check reports the
failure instead of its result.

The receipt is the one record of that cleanup, and it moves through three
files in the operation directory by renames under the operation lock, so a
crash leaves exactly one of them. `execution.json` (claimed) records the
temporary folder while the check may still use it. When the helper verifies
the folder is removed, it renames the receipt to `execution-removed.json`
(removed): nothing of the check remains outside the operation directory.
When the server, at the helper's exit, cannot verify the removal of a check
whose Go commands stopped, it renames the receipt to `execution-held.json`
(held) and keeps it as an obligation. Without a receipt, a check that never
claimed a folder outside the operation directory is clean once its files
inside it are removed; one that did claim a folder has lost the record that
identifies it. Every reader refuses two receipts, one that is not a regular
file and one that does not decode before acting on any of them.

For baseline tests, the server saves the verdict of such a check as a hold:
`cleanup_pending` while the held receipt can still verify the folder, or
`cleanup_unverified` when nothing can, with the verdict in `verdict`. Neither
holds the check slot or counts as a result. The owner's
[retry](REFERENCE.md#retry_check_cleanup) and every server start retry the
cleanup of the saved `cleanup_pending` baseline; once it is verified, the
verdict becomes the baseline's state and only then is the receipt deleted.
The owner's retry checks shutdown under the workspace lock before touching
the baseline. A fresh check needs the shared check slot. Once it starts, it
replaces the hold in the saved setup and leaves the held receipt for recovery.
Recovery in the project server, in
[`highbay reset`](REFERENCE.md#highbay-reset) and in the removed-project
sweep removes a held receipt's folder once it verifies it, and the receipt
becomes removed. Only the project server deletes a removed receipt, at
startup and after reading the saved setup, when no saved hold uses it. A held
receipt whose folder recovery cannot remove keeps the project out of the
removed-project sweep, and a reset leaves its files only when the person
confirmed the preview that counted them.
For the design dependency check, the helper marks the operation directory
before Go starts and unlinks that marker first when it cleans up. If the
evaluator cannot parse the committed `go.mod`, the helper reports only the
verified line. The project server saves the outcome for that checkout and
derives the same finding for Discover and for opening its committed file.
A restarted server that finds the unlocked directory with its marker cannot
confirm that the Go commands ended. It saves the check as unconfirmed, keeps every other
first-use check waiting, and lets only the owner's
[confirmation](REFERENCE.md#confirm_check_stopped) remove the marker and the
scratch. It never signals the earlier processes. While a helper from an
earlier run still holds the directory, the server waits for it to exit. While
the saved adoption cannot be read, the server waits too and reads it again
every minute. If the owner selects another checkout, the workspace reading
and check admission use the same active operation and saved checks to
decide whether a new check or repair can start. The next step names the earlier
check where its record is known. A change to the active operation wakes the
workspace even if the saved records stay the same.

For a service boundary check that needs to run the committed design, the
project server holds the passed baseline's operation lock and saves the
generation's start in its import scan before executing any commands. The
same directory owns the committed copy and the compiler's scratch files. A
completed scan replaces that record once the commands have ended. If the
commands may still be running, the scan keeps its start record and the
baseline remains passed. The owner confirms through the same Discover
action. The server durably saves confirmation and the requirement for a
separate retry before removing the generation's files and retiring its
record. Queued requests and a reopened server both observe the same hold.
Go runs with the project server user's ordinary file and network access.
Docker starts only declared verification service dependencies backed by an
approved image.

The helper checks for an explicitly required host command using the test
files Go selects. It reports the first source location that needs a missing
command and gives the owner a way to prepare the host before retrying.
For a repair, the server discovers the starting commit's test packages
with the starting manifests. One candidate run can cover those packages
when committed tests and fixtures match. Otherwise, the original tests run
with the candidate's source in a separate operation. Both paths require
a recorded result for each applicable original package.

When a starting check fails, the control plane keeps the Git root and module
path used for the export in the check's private operation directory. Discover
and Repair use the same operation ID to reopen those committed files after
the workspace changes. Without a saved location, the owner can still read the
check log. See [Test source](REFERENCE.md#get_baseline_test_source).

The helper uses the developer's Go module and build caches. Module
preparation can read the account's configured proxy and authentication
settings, including a [local Go module proxy](REFERENCE.md#local-go-proxy).
Module preparation, design evaluation, Studio's full candidate import check,
and verification and live preparation keep Git's Go module fetches packed.
This prevents an interrupted transfer from exposing incomplete sets of objects
to the next Go command. Git can leave temporary files (see
[`check_project`](REFERENCE.md#check_project)).
Tests and inventory reuse prepared modules with module fetching disabled.

### Project state cleanup

The project state owner records the first observed absence in a private
`missing_since` file beside the project record. The `up` and `down` commands
sweep the operator's state. After seven days, the project owner rechecks the
workspace while holding the start lock and checking the card store, verification
supervisors and check operations. An unavailable volume or a check or live
target with unconfirmed cleanup defers removal. The owner moves eligible state out of the
discoverable project path before deleting it, so a concurrent launch
checks the new path and obtains its own start lock.

### Operation diagnostics

The control plane records each of its operations as an OpenTelemetry span and saves a bounded, safe view of each one in one history file, `traces.jsonl` in the Change Card folder. The history belongs to the project's owner: every caller (the user's page, the management credential and each agent) acts for that owner, and each record names its caller and the caller's kind, such as `user`, `management` or the agent's role. The server's composition root, `projectRuntime.serve` in [`project_server.go`](../cmd/highbay/project_server.go), owns the tracer provider, and exports full spans over OTLP when an OTLP endpoint is set in the server's environment. The exported spans carry no added identity. The user's page reads that succeed or are refused, and its waiting read, are not saved, so the page's repeated reads do not fill the history. Spans that end after the control plane closes are not saved. [Operation diagnostics](REFERENCE.md#operation-diagnostics) gives the caller's view.
