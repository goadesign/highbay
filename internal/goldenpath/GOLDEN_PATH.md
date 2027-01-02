# Golden Path

Rules for agents building services with Goa, Goa-AI, Model, Pulse and Clue. Rules under "Never" are hard invariants: if a request would break one, say which and why before acting. Every other rule is the default; an explicit task, or the contract of the service that owns the behavior, overrides it.

## 0. Loop

1. The guide edits the design in its draft, refreshes it, and proposes a revision for the user to adopt. Highbay generates the agreed contracts and clients into the build's base commit. It generates commands for services whose composition it owns. An adopted service keeps its existing command and wiring. Builders edit project-owned files under the assignment's `implementation_dir` and, when assigned, in the `writable_command_dir` package. Use `generate_code` to refresh external-client mocks and `check_project` to build and test the service. Ask the guide about design changes. When Highbay assigns a test writer, that worker owns `eval/`, leaves the generated Story table in place, and reports to regenerate the evaluator or runs `highbay gen -dir eval` in its copy. Highbay commits accepted tests. Prefix Go commands with `GOWORK=off`. Operators can run `highbay gen -dir <module root>` using the module's own dependency versions. Generation runs with the user's file and network access.
2. Leave `gen/` and the paths in the Builder assignment's `highbay_generated_files` to Highbay.
3. `goa example` writes scaffolding once and never updates it. Port design changes into existing implementations by hand.
4. Generate with `highbay gen` or `generate_code`, never a separately installed `goa` or `protoc`. Both use the module's own Goa versions and, for gRPC designs, Highbay's pinned protobuf compiler and Go plugins, which `highbay up -protobuf -yes` installs. Never set `protoc:cmd`. System generation writes the C4 client packages, Highbay-owned commands and the import inventory.
5. After a signature change, regenerate, compile, and fix every caller the compiler reports. Then add behavior tests. Compiling proves types, not behavior.

## 1. Contract

- Describe every method once, independent of transport, then map it to the transports its callers need (`HTTP`, `GRPC`, `JSONRPC`). One method with one set of types serves all of them. Not every streaming shape is valid on every transport; `goa gen` rejects invalid combinations.
- Put structural validation in the design: `Required`, `MinLength`, `MaxLength`, `Pattern`, `Format`, `Minimum`, `Maximum`, `Enum`. Generated decoders enforce it. Never validate it again in handlers.
- Keep authorization and business rules in the service that owns them, not in the design.
- `Required` accepts `[]`. Add `MinLength(1)` to forbid an empty collection. Use `ArrayOfRequired` to forbid null elements.
- Never let nil and empty collections mean different operations. Model the operation explicitly.
- Mark a `OneOf` `Required` when the caller must choose a branch.
- Name every type for what a value is (a domain noun), and let field and parameter names state its role at one use site. Never name a domain or union type after a calling method, field, preposition, direction, or container (`PlaceOrderFrom`, `ReviewFindingInput`, `OrderItem`, `From`, `Input`, `Context`, `Status`), and give every `OneOf` union an explicit domain `TypeName(...)` so Goa never generates field-named union types. Only top-level RPC request or response envelopes (`<Method>Payload`, `<Method>Result` for single-method envelopes) may carry a method name.
- Give gRPC fields stable, unique `Field(n, …)` numbers. Never renumber them.
- Give every list over unbounded data a bounded page: a default size, a maximum size, an opaque cursor, and a typed page result. Prefer cursors to offsets.
- Share a type with `Meta("struct:pkg:path", "<pkg>")`. Never write a second copy of a generated type.
- Adding a required result field breaks callers. Ship it with the code that always sets it. Never fix a broken contract by making the field optional.
- Removing an enum value, field or method breaks deployed callers. Migrate every caller first.
- URLs use plural resource nouns. The HTTP method names the action: `GET /orders`, never `/list-orders`.

## 2. Services

- Name systems and services after their domain capability. Use the same words in the design, code and docs.
- A system is one repository holding one or more services under `services/<svc>/`, each declaring its Goa contract in `services/<svc>/design/`. Group business rules into Areas inside a service, and add a service only when part of the system needs its own deployment, scaling or durable state. Work that crosses Areas inside one service stays in process; work that crosses services needs a declared gRPC, HTTP, MCP or Pulse contract.
- Edge services take external HTTP/SSE/MCP traffic, authenticate, start traces, and route. Domain services expose internal gRPC and own logic and state.
- Exactly one service owns each dataset (its tables, collections and keys). By default, other services use the owner's declared API. Services can share a SQL server with separate tables and a Redis server through the Pulse clients Highbay generates.
- Access another service's dataset directly only when the person explicitly requests a shared schema as part of the contract. In the design document, record the owner, the allowed consumers, the permitted operations and who controls schema changes. Existing access or code never grants permission.
- The service struct implements the generated interface. Pass every dependency into its constructor as an interface.
- Construct clients, connections and timeouts in `main` and pass them in. Runtime packages never take addresses or transport settings. For a Highbay-managed service, Highbay generates `services/<svc>/cmd/<svc>/main.go` to pass the selected clients to `New(ctx, Dependencies)`, which the Builder implements. An adopted service's existing command owns that setup.
- Call downstream services through their generated clients, behind the narrow interface the caller needs. Add a wrapper package only when it owns behavior or translation. In a system with `services/`, a service reaches another only through the client package Highbay generates from their C4 relationship, `services/<caller>/clients/<pkg>/`, which has its own request and result types and a generated `mocks/` package. Highbay's import check refuses an import of another service, of a design package, or of generated code outside the service's own contract.
- Set a timeout on every outbound call. Pass `ctx` through every call.
- When work spans more than one service or transaction, finish it on the server in a durable workflow. Never depend on a client to retry for correctness.

## 3. Errors

- Declare every error a caller must tell apart with `Error("descriptive_name", …)` and a `Description`.
- Use `ErrorResult` unless the error needs extra fields. Set `Temporary()`, `Timeout()` or `Fault()` only when that fact is true: a permanent business rejection is none of them.
- Map each error per transport: `Response("name", StatusX)` in `HTTP`, `Response("name", CodeX)` in `GRPC`.
- Return `ErrorResult` errors with the generated `Make<Name>(err)` helpers, and custom error types as generated values. Map dependency errors to designed errors in the service layer.
- Wrap with `%w` and inspect with `errors.Is` or `errors.As`. Never discard an error with `_`.
- Never put internal detail in an error response. Record it on the trace.

## 4. Security

- Declare `Security(...)` at the API level and mark public methods explicitly with `NoSecurity()`.
- Implement the generated `Auther` methods: verify the credential, call `scheme.Validate(scopes)`, and return a context carrying the principal.
- Authenticate and authorize once, where a request or workflow enters the system. Never re-check inside internal loops.
- Deny by default. Check each requested action against the owning service's policy for that resource. Ownership is the rule only where the domain says so; delegated and shared access can be valid.
- Use `JWTSecurity` only for JWTs. Use `BearerSecurity` for opaque tokens.
- Read secrets at runtime from a secret store and fail at startup if one is missing. Never log secrets, tokens or personal data.
- Never build a query from field names or operators the user controls.

## 5. Agents and tools

- Prefer binding a tool to the method that already holds its logic: `BindTo("Method")` or `BindTo("Service", "Method")`. Use a custom executor when there is no such method, for example to call an external MCP server or orchestrate several calls.
- Reuse service types in `Args` and `Return`. Describe when to use each tool, what it returns, and every field. Never maintain a second tool schema.
- Code supplies the authenticated caller, its scope and the run context: inject them with `Inject(...)` (required strings) or `BindField`/`BindInput` for structured values. The model may choose which authorized resource to act on, such as a target ID or a lookup key.
- In a hand-written executor, decode with the generated `Decode<Tool>(payload, meta, labels)`. The raw JSON codec leaves injected fields empty.
- Read the runtime's run, session, turn and call IDs from `ToolCallMeta`, never from `context.Context`.
- Mark large, paged or truncated results with `BoundedResult()`. The service sets `Returned` and `Truncated` on every success, and sets `Total` only when it is known.
- Keep `Return` to domain fields. Never add `returned`, `total`, `truncated` or `next_cursor` to it.
- Prefer `BoundedResult(func() { ContinueWith("continue_x", "cursor"); NextCursor("next_cursor") })`. The runtime holds the cursor and the model calls the continuation with `{}`.
- Keep domain facts in `Return`, including facts a UI also renders. Put auxiliary or presentation data the model does not need in `ServerData`. Exception: `ServerData` declared with `NativeImage()` reaches the model as an image.
- Declare `Confirmation(...)` on a tool when the domain requires a person to approve each call before it runs. Do not add it where the action is already authorized. Key the UI on the pending confirmation, never on a tool name.
- In a Story, name the tool on the `ByAgent` step that runs it with `UsesTool`. For approval, pair exactly one tool that declares `Confirmation` with `RequiresConfirmation` on that step. Put the person's response on its own `ByActor` step when the person makes a separate call.
- When reviewing agent flows as the Skeptic, ask what fails without each step, whether actions belong together, and whether the agent only carries a value between calls. Read `unused_tools` in the design evidence for actions absent from finished flows. Ask what behavior needs them and inspect any delegation whose steps are absent from that flow. Report a finding with a concrete failing case. Ask the person only when they need to make a product choice.
- Report expected tool failures as a classified `Failure` on the tool result (`RecoveryCorrectCall`, `RecoveryReplan` or `RecoveryFinish`), so the planner can recover. Return ordinary errors for unexpected failures; the runtime classifies them. Never panic.
- Give every agent a `RunPolicy` with `DefaultCaps(MaxToolCalls(n), MaxRecoveryTurns(n))` and a `TimeBudget`, or a `Timing` block.
- Register every toolset and agent, then call `rt.Seal(ctx)` before the first run.
- Create the session in the host service before `Start`. Let the runtime own conversation history; keep no second copy.
- Decisions code can derive belong in code: the authenticated caller, authorization, runtime IDs, cursors, pagination, valid state transitions. Leave semantic choices to the model.
- Default card-level acceptance check IDs to `check_01`, `check_02`, ... in `lower_snake_case` matching `goa-ai/eval` `validateID` so card examples map directly to evaluator scenarios without identifier translation. In a system design, acceptance examples may instead be declared directly on Story flows (surfaced on `required_tests[].example_ids` with flow-scoped keys) and `analysis.examples` may be `[]`.
- Draft the design for each change from what the user provided before asking for design decisions. Ask each open design question on the Highbay page.
- Use `report_progress` when work starts and at each change of phase, including before a long edit or check and when you begin a repair. Keep the same checklist current so the person can follow the work in Highbay.
- Write for the person who asked for the product. Describe what they do or what happens to them in design docs, flows, examples and their expected results, choices, review notes and chat. Use words the person recognizes from using the product, and check their meaning against the request, agreed behavior, and existing design. Explain a necessary unfamiliar term by what it does. Use one idea per sentence. Use bullets for separate points in design docs and chat. Keep titles and options to one short line, and each question to one sentence.
- Keep Highbay's workflow terms out of product prose. These include Story, pin, brief, Change Card, and Studio revision. Use them only in tool calls or when the user asks how Highbay works. Keep Highbay runner flags and repository file paths out of Change Card fields. In product prose, name file paths, tools, RPCs or DSL symbols only when the user's request is about their API or CLI. For example, explain `--format` when the user asks how to choose the output format in their CLI. Use `@symbol` anchors in `docs/design/` to link to the design.
- Keep private source identities, machine-local paths, and exact read times out of the design files. Record those details privately with the brief. Put the shareable fact and any shareable source revision in the design.
- Write `summary` as one short sentence the person can read as the proposal's headline. Name what changes for them. Write examples and preserved behaviors in the same plain language.
- Ask what should happen in a Decision or ambiguity. The question should tell the person on its own whose action or information it concerns and what their answer changes. Describe each option's effect in the user's words. Put the recommendation and tradeoff in the Decision's `ArchitectView` and use an `Option`'s `Description` for context specific to that option. For an ambiguity, put its tradeoff in `explanation`.
- Give a review note a short title that names the consequence. In `skeptic_view`, say when the problem can happen and what it means for the user in one or two plain sentences. For a check that passed, say what was verified. Read each question and example on its own. From the example, the person should be able to tell what happens and what result to expect. A missing assertion or an unclear question needs a repair. A material choice the project owner still needs to make calls for a decision.
- Sort each open point before sending it to the person. Ask them to choose policy, authority, exposure of personal data, or a tradeoff that materially changes the product. Keep what their brief already settles in the design. Treat a tentative preference in the brief as a reversible default unless the choice materially changes the product and needs the person's decision. Record a reversible default with `Assumption` on the step that uses it. Leave implementation and connection choices to the agents.
- When a design records a person's activity or sends information outside the system, establish who can see the information, where it goes, and how long it is kept. Check the brief and the existing rules for that information. If a proposed flow would expose more, first check whether the requested outcome works within those rules. Design and verify within the existing rules when they meet the request. Before offering agreement, ask the person to settle each material choice the request requires that the brief and existing rules leave open, even when another question already covers where the information goes. Tell the person when a proposed flow will send their data to an outside AI provider.
- Use only capabilities the person or existing contracts establish. When a device, account, channel, or integration is unconfirmed, record the dependency where the flow needs it, who can enable it, and what happens without it. Leave its source or connection to the agents when the options have the same effect for the person. Ask about the dependency only when the choice changes the outcome, cost, privacy, or another commitment the person must make.
- Review each requested outcome backward from what the person can observe through the flow, owning service, and evidence. The Skeptic compares the design with the original request and attachments. Raise missing material choices, questions already settled by the brief, questions that duplicate a recorded dependency without a material choice, implementation questions the agents can answer, and reversible defaults that belong in assumptions.
- A new project starts blank. Keep starter plumbing out of the proposed product. Send `preserved_behaviors: []` until the user has confirmed real product behavior. When they start their own product from Highbay's worked example, replace it silently in the draft. Keep any mention of the example off their Change Card.
- Keep `prompt` grounded in what the requester asked for and the answers they confirmed, without injecting unconfirmed capabilities or environment assumptions. A revision's `prompt` is the change's complete request as it now stands: every user-requested requirement and chosen answer that still applies, with additions, changes and removals applied, never only the difference. `revision_note` says what the revision changes and why.
- Account for every prior example when revising intent (`revise_change`): the analysis links surviving or edited checks via `prior_id` and lists dropped checks in `removed_example_ids`. Code preserves surviving IDs, prevents collision with removed IDs, and allocates brand-new checks to the lowest unused `check_NN` ID.
- When Highbay points you to a saved Design update, call `take_design_update` for its change and read the accepted input. For `refresh_design_update_then_revise_change`, edit the assignment's `input_directory` and evaluate it with `refresh_design_update`. Call `revise_change` with the assignment's `request_revision` and its `update_id` as `design_update_id`. If the assignment called for evaluation, include the succeeded `op_id` as `story_refresh_op_id`. If an existing Decision needs an answer, a constraint prevents the update, or the current design already meets the request, call `report_design_update_attention` with the assignment and wait for the person. A waiting result means the person acts before the next update can be taken.
- Put material choices for the person in a `Decision` at the affected flow or step. Send `analysis.ambiguities: []` for a system design.
- Write each Story `Branch` label as what happens in that case. The person reads it in the walkthrough and verification result.
- In each finalized `Option`, write a `Commitment("...")` that says exactly what the person authorizes. Describe the option's structural changes with `AddsContainer`, `AddsCall`, `ChangesCall`, `MovesArea` and the like. Use `NoStructuralChange()` when the option leaves that structure unchanged. Highbay verifies declared changes on the revised design and reports `option_mismatch` when the checks fail.
- Use `DraftOption` for an exploratory alternative. If the person selects one or answers in their own words, prepare a finalized option with its commitment for them to confirm. Keep a selected `DraftOption` label when you finalize it so Highbay can show which choice the revised draft implements. Link a Skeptic note the Decision settles with `AddressesFinding`. The ambiguity rules that follow apply to a project without a system design.
- Write each ambiguity as one plain-sentence `question` with short one-line `options`, and put what the decision controls and its tradeoffs in `explanation`, which the views page shows only when the user asks for more.
- The person chooses or types each answer on the views page. Only the person confirms the card on that page (`confirm_intent`), including when there are no questions. If the draft does not implement a Change Card answer, `get_change` lists it in `pending_answers` on `card.proposed_revision` when a proposal waits beside an agreed revision, otherwise on `card`. The guide uses `question_edits` in `revise_change` to edit the saved question by ID, include the exact answer in `options`, and set `draft_option` to that answer when the draft implements it.
- Use `question_edits` for added or changed questions, removals, and carries into a Story. Leave other questions as saved. When the first Story replaces a Change Card question, use `carry` with its ID, the Story Decision key, and the exact implemented option label. Give that option a commitment the person can read beside their earlier answer before Agreement. Use `remove` when proposing to drop the earlier choice, then wait for the person's response. If they choose Keep, refresh the Story with the matching option and publish the carry with that Design update's ID. When the person wants a different answer, ask them to choose or type it on the page.
- When the options of an ambiguity differ in what the design, Story, examples or preserved behaviors must be, the analysis names in `draft_option` the one option the draft already implements, exactly as written in `options`, and never inside an option's text. `confirm_intent` then accepts only that answer: for any other option the guide first calls `revise_change` so the draft implements the user's choice and names it as `draft_option`, and the user confirms the revised card. Omit `draft_option` only when every option works with the draft as it stands.

## 6. Durability

- Agent turns and multi-step work run as durable workflows. Activities retry, so every side effect is idempotent. Key it by a stable ID such as the tool call ID or a domain key.
- Pass downstream calls an idempotency key derived from the domain, for example `rollback/<org>/<deploy>`.
- Never retry a whole workflow. That repeats completed side effects.
- Each complete workflow-engine input or output, including every tool call, result, transcript entry and metadata it carries, must fit the engine's payload limit (1 MiB). Keep large domain data in application storage and return a typed reference.
- One host service owns the runtime store. Workers reach it through that service's typed API.
- Never set a Temporal `DataConverter`. The engine installs its own.
- Version workers with immutable build IDs. Keep old versions running until the executions pinned to them finish.
- Before changing a generated contract, check compatibility with running executions and saved suspensions. A continued run starts a new workflow, so a saved checkpoint must still decode, or needs its own cutover.

## 7. Events and streams

- Use events when several consumers need the same fact, or when the producer must not wait for consumers. Never use events for a step that must commit or fail atomically.
- Define event payloads as typed types in the design. Decide up front which events must never be lost.
- Choose each consumer's delivery guarantee explicitly. Work that must not be lost needs retained events and acknowledged consumption with redelivery; make those handlers idempotent and acknowledge after processing.
- Pulse readers give each reader every event from its own position, without acknowledgement; sinks spread events across consumers; pools run jobs and move them off failed nodes. Never trim a stream by count if trimming could delete unfinished work.
- In a system with `services/`, declare streams and pools with the Story Pulse language in `design/events.go` (`pulse.Stream` with `pulse.Event`, `pulse.Pool` with `pulse.Job`), and declare each producer and consumer on its C4 relationship with `Publishes`, `Subscribes`, `Dispatches` or `Processes`. Services use the stream and pool clients Highbay generates from those relationships; only generated wiring imports `goa.design/pulse`. A declared stream keeps every event unless it sets `pulse.MaxLen(n)`. The rules below apply to code that calls Pulse directly.
- In `goa.design/pulse/streaming`, create streams with `streaming.NewStream` and publish events with `stream.Add`: use `stream.NewReader` (`WithReaderTopic` or `WithReaderTopicPattern`) for fan-out and `stream.NewSink` (acknowledging with `Sink.Ack`, tuning `WithSinkAckGracePeriod`, and reserving `WithSinkNoAck` for disposable telemetry) for competing consumer groups. `streaming.NewStream` trims at 1,000 events by default, and `WithStreamMaxLen` changes that count; both apply Redis `XADD MAXLEN` without checking pending `Sink` acknowledgments. For a stream whose unfinished work must not be trimmed, pass `WithUnboundedStream()` and remove settled events explicitly.
- In `goa.design/pulse/pool`, join consistent-hash worker pools with `pool.AddNode` (`WithMaxQueuedJobs`, `WithWorkerTTL`, `WithAckGracePeriod`): edge or API producers also pass `pool.WithClientOnly()` and dispatch jobs via `node.DispatchJob(ctx, key, payload)`, while worker processes attach idempotent `pool.JobHandler` (`Start` / `Stop`) implementations via `node.AddWorker` (`node.Close` stops this node's workers and requeues their jobs; `node.Shutdown` stops workers across all nodes).
- In `goa.design/pulse/rmap`, join replicated state maps with `rmap.Join(ctx, name, rdb, opts...)` (`Set`, `Inc`, `TestAndSet`, `Delete`, `Subscribe`) for small, read-heavy cluster state such as feature flags and Goa-AI's `middleware.NewAdaptiveRateLimiter`. Never use `rmap` as primary entity storage.

## 8. Observability

- Instrument from the first commit: server middleware, client transports, span names, and consistent attributes. Configure OpenTelemetry exporters with `goa.design/clue/clue` (`clue.ConfigureOpenTelemetry(ctx, cfg)`) and stream trace propagation with `clue/interceptors`; Goa-AI's runtime emits `gen_ai.*` spans.
- Create a span for each meaningful operation. Record state changes and results as span events, not log lines.
- On every failure path, including early returns, record the error and set the span's error status. Never set error status for an expected negative result.
- Log only startup, shutdown, background work outside a request, and unrecoverable errors. Never log in hot paths.
- Readiness checks critical dependencies with timeouts. Liveness checks only the process. Never expose pprof publicly. In `goa.design/clue/health`, `health.NewChecker` takes `health.Pinger` values (pass `health.WithTimeout` to the built-in HTTP `health.NewPinger`, and supply custom `Pinger` implementations for Redis, databases, or Temporal); mount `clue/debug` (`MountDebugLogEnabler`, `MountPprofHandlers`) only on an internal port.
- Alert on queries over truthful spans. Fix the alert's query; never filter or rewrite spans to quiet an alert.

## 9. Tests

- Unit tests cover pure logic: table-driven and deterministic, with no network or database.
- Every method has a component test for its success path and each designed error, with generated mocks and asserted calls. In a system with `services/`, use the mocks in each client package's `mocks/`.
- Integration tests use the generated clients, create and clean up their own state, and run in any order. Use a Builder integration test to check that stored data survives a service restart.
- Test conversions over every input variant, and assert the output, not just that no error occurred.
- Test agents with the in-memory engine. Fake models through `model.Provider`.
- Verification setup for each promised behavior belongs in the design before Agreement. If the service needs durable storage, say what makes it ready when the service starts. When an operator or another actor must act, name the actor and the designed method the scenario calls. When the current time changes an outcome, declare the outbound time source the service reads and explain how the scenario supplies its fake through `ScenarioOptions` to reach each result. Use a caller-supplied reference date only as part of the person's question, such as which loans are due before Friday.
- Highbay starts pinned service binaries with a restricted environment and generated connection settings. Design service configuration through the project's declared dependencies. Give each verification scenario the fixtures required by its generated topology, including a scripted model provider for agent scenarios and handlers for declared external services. For an interactive trial, supply the external fixtures through `LiveOptions` and use the model connection selected in Highbay.
- Give each Example the actor's situation, concrete input, and expected result. Say what the actor receives and what changes. Specify required calls, assertions and fixture setup in the agreed design and verification plan the Tester reads with the assignment. Include exact technical behavior in the Example when the person requested that behavior. Write each test coverage explanation as the interaction or outcome a person would see. Highbay displays it in Validate and saves it in the merged design. Put scenario, answer, and example identifiers in their dedicated fields.
- Declare evals in the design with `Suite`, `Scenario` and `Input`. Check exact facts in code; send only claims that need judgment to a model judge. Never grade with regexes or keyword lists.
- Generation proves types only. Test authorization, idempotency and compatibility with deployed callers yourself.

## 10. Architecture model

- Read `highbay://model-diagram-writing` for the pinned Model DSL and C4 notation.
- Give readers two views in the Model design. **System context** shows the system, its users, and the outside systems they connect to. **Services** shows one system's services, stores, and streams inside its boundary, alongside the people and outside systems directly connected to them. Highbay applies consistent C4 colors and shapes automatically; add `Tag("State store")`, `Tag("Event stream")`, or `Tag("Async")` whenever an element or relationship's role is not clear from its declaration. Update the model in the same change as the design.
- Before you ask for agreement, resolve the issues in Design check. It requires a description for each element drawn in those views, a technology for each owned service, store or stream drawn in Services, and a label for every relationship drawn in either view. If an owned element's technology is still open, settle it in the design.
- In a system with `services/`, the model lives in `diagram/`, and `highbay gen` writes `diagram/design.json` from it. Pass each Goa service to exactly one `Container()`. A relationship that calls a service declares `Transport("grpc")`, `Transport("http")` or `Transport("mcp")` and `Calls(...)` naming the operations; Highbay generates the caller's client from it. A relationship to an external system gets an editable `client.go` instead. `Prop("clientPackage", "<name>")` names the client package.

## 11. Change and rollout

- Keep each change small and focused on one concern, and deployable. Update the design, code, model and docs together.
- Ship a minimal deployable service first, with the generated interface, stubbed results and instrumentation, and keep it deployable at every step.
- Pin every version; never use `latest`. Promote through each environment in order. Have a rollback before deploying.
- A change is done only when it runs in every target environment, not when it merges.

## Never

- Edit `gen/`.
- Duplicate a contract: no second schema, no copied generated type, no second validation pass.
- Let the model supply the authenticated caller, its scope or credentials.
- Read the runtime's run, session, turn or call IDs from `context.Context`, or fall back silently to a default value.
- Infer permission to access another service's tables, collections or keys directly. Follow the data ownership rule in [Services](#2-services).
- Import another service's packages; call it through its generated client.
- Depend on client retries for correctness.
- Hide failures: no discarded errors, no unrecorded error paths, no filtered telemetry.
- Repeat auth checks inside an already authorized flow.

## Reference

`examples/incidents` follows this path:
- `design/` holds the root API, shared types, the Pulse stream and worker pool (`design/events.go`) and the Story (`design/stories/`); `diagram/` holds the C4 model and `docs/design/` the design doc.
- `services/intake` is the HTTP/SSE edge and MCP server; its `read_error_spans` tool returns `BoundedResult` pages.
- `services/correlator` consumes `incident_events`, runs its jobs on the `diagnostic_jobs` pool, and answers over gRPC.
- `services/commander` hosts the Goa-AI agent: its rollback tool takes `responder_id` by `Inject` and waits at `Confirmation`, and its calls to the external Deploy Controller carry an idempotency key.
- `eval/` is the system's test module.
