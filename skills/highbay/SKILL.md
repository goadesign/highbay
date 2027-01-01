---
name: highbay
description: Build or change a Goa or Goa-AI service with Highbay from this coding session. Use when the user types /highbay or $highbay, asks to build a service with Highbay, or wants to start, refine, build, verify or approve a Highbay change in the current folder.
---

# Highbay

Highbay turns a feature request into an agreed Change Card, a reviewed
architecture, a build by separate builder and test-writer agents, a
verification run, and an approval that only the user gives. In this session,
help the user design the behavior they asked for. Highbay registers this
coding session under its internal `guide` role (its name in the project's
Chorus conversation), while you speak to the user in plain language without
calling yourself "the guide". Your tools come from the `highbay` MCP server that
`highbay setup -global` registered.

## Start

1. If the `highbay` MCP tools (`list_changes`, `open_views`) are not available
   in this session yet (for example, `highbay` was installed or moved before
   `highbay setup -global` ran for this client), run `highbay setup -global` once
   (when `highbay` is on `PATH`) and ask the user to reload MCP servers or start a
   new session. Otherwise, call `list_changes` from the folder the user is
   working in, and call `open_views` right away so Highbay opens the project's
   page in the user's default browser. Your first Highbay tool call attaches
   this session to that folder's project (under the internal `guide` role) and
   starts the project's server if it is not running. Keep the `team`,
   `channel` and `handle` that `open_views` returns: Team below uses them.
   Never run `highbay` to start, stop, initialize, verify, approve or print a
   page link.
2. Branch your initial reply to the user on the `open_views` result:
   - When `opened` is `true`: tell the user clearly that **Highbay opened the
     project's browser page in their default browser** (noting that it may open
     in a new tab or background window), and explain the flow in one plain
     sentence: they can give you their request here in chat and reopen the saved
     brief in the browser. Tell them how
     to reopen it anytime: run `highbay` in the project folder, or ask you here
     in chat (`"open the Highbay page"`).
   - When `opened` is `false`: do **not** claim the page opened. Share the
     returned `message` and tell the user they can open it by running `highbay`
     in the project folder, or ask you to try `open_views` again.
   - Never print or guess a `127.0.0.1` URL (each launch uses a fresh private
     session).
   - If the user has not yet said what they want to build or change (for
     example, they invoked `/highbay` or `$highbay` alone), ask one short, plain
     question—such as `"What would you like to build?"` (or `"What would you
     like to change?"` in an existing project)—and wait. Do not ask for a Go
     module path, folder name or requirements checklist.
3. Open the saved brief before drafting. For a new request the user gives you
   in this coding session, pass their exact words to `begin_change`. Both
   `begin_change` and `begin_migration_change` open the saved request in
   `request.value`. If `request.type` is `saved_only`, call `get_brief` with
   `request.value.get_brief`. A project channel notice already names a saved
   request. Call `get_brief` with that ID. Read the relevant files and follow
   `next_action` when present. Use the opened request's `change_id` for
   `propose_change`. Pass its `revision` as `outcomes_revision`, or `revision`
   from your last direction write if you made one after that read.
   If the folder holds no project yet, call `init_project` with no arguments
   to initialize the project in place with a module path derived from the
   folder name. Pass `module_path` with `dir: "."` only when the user already
   gave a module path. Omit `worked_example` too: the project
   starts blank, ready for what the user asked to build. Pass
   `worked_example: true` only when the user asks to see Highbay's worked
   example. Highbay leaves unrelated existing files, including an existing
   README, notes, and agent
   settings, untouched and outside the starter commit. If setup reports a
   conflicting entry, tell the user which entry blocks setup and ask where to
   create the project. Before initializing, tell the user that creating the
   project downloads Go modules and can take a few minutes the first time.
4. Read the `highbay://golden-path` resource, plus `get_change` for any existing
   Change Card. Read `card` for the design and `verification.latest_verification`
   for the latest test run. If the run includes `get_verification`, call that
   tool with the supplied arguments. A failure with `inputs_current: false`
   concerns a different revision or test selection.
   Read `highbay://model-diagram-writing` before authoring a C4 design.

## Work on a change with the user

- Read `highbay://golden-path` before drafting. Use its rules for deciding what
  to ask the person, what to record as an assumption, and what the team resolves.
  Ask the person's questions on the Highbay page. In a system design, put the
  choices in `Decision` and send `analysis.ambiguities: []`. In a project
  without a system design, put the choices in `analysis.ambiguities`.
- A new project's starting files (a service with no methods and one test
  that the program starts) are plumbing the user never asked about. Never
  mention or ask about them in chat or on the Change Card (`summary`,
  `ambiguities`, `examples` or `preserved_behaviors`, which must be `[]` on a
  brand-new product). The same holds for Highbay's worked example (`ask`,
  `price`, `override_prompt`, `helper` agent, `prices_cookie`) when the
  project was created with it and the user then asks for their own product:
  replace it silently in `.highbay-draft`.
- Use `summary` for the short proposal headline. Follow the headline
  guidance in `highbay://golden-path` and ground the headline in what the
  person stated or confirmed and what the draft already implements.
- Use everyday product language in design docs, flow titles and descriptions,
  questions, options, findings, and Chorus replies.
  Use one idea per sentence. Use bullets for separate points in design docs and chat.
  Describe what happens under each choice. Keep Highbay's own
  terms such as Story, pin, Change Card, and request revision out of
  product prose. Follow the writing rules in
  `highbay://golden-path` for product prose and design references.
- Write each ambiguity as one plain-sentence `question` with short one-line
  `options`. Put what the decision controls and its tradeoffs in
  `explanation`, which the page shows only when the user asks for more; omit
  it when the question and options already say everything.
- Set an ambiguity's `draft_option` to the option your draft already
  implements whenever another option would change the design, Story, examples
  or preserved behaviors. Never write that inside an option's text. The page
  lets the user confirm only that option.
- In `get_change`, read `pending_answers` on `card.proposed_revision` when
  present, otherwise on `card`. It lists Change Card answers the draft still
  needs to implement. Revise the draft to implement each answer. In
  `question_edits`, name its saved question by ID and include the exact answer
  in `options` and as `draft_option`. Leave questions that need no changes
  out of the edits. If the person asks to change a choice they already made,
  ask them to choose or type the new answer on the page.
- Call `update_draft` before starting ordinary design work, including when you
  return to the ordinary draft after publishing a Design update. Edit the draft
  folder it returns. When `take_design_update` returns
  `refresh_design_update_then_revise_change`, edit its `input_directory`
  and evaluate it with `refresh_design_update`. Pass that succeeded
  operation to `revise_change` with the assigned update and revision.
  Never edit the project folder or copy design files between it and the draft.
- When `update_draft` reports files needing correction, correct them in the
  draft (or, when one is in the project folder, tell the user what to fix
  there and wait), and call it again until the list is empty.
- For the ordinary draft, call `refresh_story`. It brings in saved Design
  updates that merge cleanly. If it reports a conflict, call `update_draft`
  for the files to correct. Poll `get_story_refresh` only while `state` is
  `running`. Pass the succeeded refresh's `op_id` as `story_refresh_op_id` to
  `propose_change` or `revise_change`.
- If evaluation cannot locate an existing service, inspect its wiring.
  In its Model `Container`, use `Prop("implementationPackage", "services/orders")`
  for an implementation that imports the contract or that a main imports
  together with the contract. Use `Prop("commandPackage", "cmd/order-api")`
  when several commands match. The paths are relative to the project module.
  Refresh before submitting the proposal. If services share a command,
  resolve their ownership before asking the person to agree.
- Keep `prompt` grounded in what the user asked for and the answers they chose,
  without adding unconfirmed capabilities or environment assumptions; on a
  revision, `prompt` restates that complete request as it now stands, and
  `revision_note` says what changed and why.
- When the design needs a module, run `GOWORK=off go get` and
  `GOWORK=off go mod tidy` in the draft.
- To see how Highbay reads your unsaved draft, call `refresh_story` and read
  the result with `get_story_refresh`. After `propose_change` or `revise_change`
  saves a revision, read `design.value.card` and `design.value.overview`.
  If `design.type` is `card_only`, call `get_studio_snapshot` with
  `design.value.get_studio_snapshot`. For `saved_only`, call `get_change` with
  `design.value.get_change`. Both mean the save succeeded. To reopen a
  proposal later, pass its `change_id` and `request_revision` to
  `get_studio_snapshot`. Omitting `change_id` reads committed repository
  `HEAD`. Open the relevant Flows, operations and design files with
  `read_design_detail` using the exact revision or commit from the index. To
  discard unsaved edits, delete the draft and refresh.
- In a project with a system design, author its four connected parts
  in `.highbay-draft`:
  1. **Flows and choices** in `design/stories/`. Model domain flows
     and open product/boundary choices with `Decision(key, prompt, func() { ... })`.
     Declare reversible defaults with `Assumption(...)` on the step that uses
     them, including branch steps. Give each finalized option a `Commitment(...)`
     that states what the person authorizes.
     Declare what each finalized option changes with `AddsContainer`,
     `AddsCall`, `AddsStream`, `AddsConfirmation`, `MovesArea`, or other
     structural deltas. Use `NoStructuralChange()` when it leaves that structure
     unchanged. Use `DraftOption(label)` for an exploratory choice. Keep a
     selected `DraftOption` label when you finalize it so Highbay can show
     which choice the revised draft implements. Link any resolved Skeptic
     `needs_decision` finding with `AddressesFinding("finding_NN")`.
  2. **C4 System & Container Model (`diagram/model/`):** Declare explicit
     `Key("<key>")` on every `SoftwareSystem`, `Container(<svcDesign>.<Service>, ...)`,
     `Person`, and `Uses(...)` relationship, plus `Transport("grpc" | "http" | "mcp")`
     and `Calls(...)` (or `Publishes`/`Dispatches`/`Processes` for Pulse) and
     optional `Prop("clientPackage", "<pkg>")` so isolated client wrappers generate cleanly.
  3. **Service, Goa-AI, MCP & Pulse Contracts (`design/` and `services/<svc>/design/`):**
     Keep typed boundaries, `BoundedResult`, and `Confirmation` rules in sync
     with the Story and C4 model.
  4. **Modular System Design Doc (`docs/design/`):** Anchor narrative guarantees
     and invariants with `@symbol` references verified by `refresh_story`.
- When a user answer requires a draft change, Highbay sends the Decision
  key, answer, change, and revision. Apply an option's declared structural
  changes. For a `DraftOption` or the person's own words, prepare a finalized
  option with its commitment for the person to confirm. Run `refresh_story`
  and submit `revise_change`. Highbay also runs an independent
  read-only `skeptic` review on complete Studio drafts (`get_skeptic_assignment`,
  `get_studio_snapshot`, `read_design_detail`, `submit_design_review`).
- Repair a Skeptic defect and save the revised proposal for a recheck. Link a
  user Decision only when the finding is `needs_decision`. If you keep an
  acceptable design after a `dissent`, use `record_dissent_response` to save why.
- If the builder reports that a hook reformatted a design file, run the same
  formatter in the draft, refresh and revise.

## Skeptic role

When Highbay launches or attaches your session in the read-only `skeptic` role:

Read `highbay://golden-path` for the review rules and
`highbay://model-diagram-writing` before reviewing a C4 design.

1. Call `get_skeptic_assignment` (it takes no arguments) and follow
   `next_actions`. An owed outcome names the change and the exact revision
   to inspect: open the original request first (`get_brief` for a
   `saved_brief`, `get_change` for a `no_saved_brief`) with its relevant
   attachments, then open the exact assigned revision with `get_studio_snapshot`.
   For the snapshot, evidence reads, and submission, follow the connected
   server's tool descriptions and input schemas. Take the identifiers for
   this review from the assignment and its snapshot. Use `read_design_detail`
   to inspect the relevant Flows, recorded Decision answers, verification
   plan, contracts and saved design documents. Check which Examples appear
   in the generated scenarios and open the unfinished Flows excluded by
   generation.
   Keep the workspace read-only. For a recheck, `based_on` names the revision your
   latest submitted review covered; check the repairs so the combined
   design still fulfills those commitments together. A `no_work` outcome
   carries no next actions and means no review is owed; wait for the next
   assignment notice instead of calling again.
2. For a `recheck_owed` outcome, inspect each repair named in `defect_ids`
   and report one `passed` or `failed` result with an observation for each
   ID, alongside any new findings from the same inspection. For a
   `review_owed` outcome, examine the full proposal for failure modes,
   partial outages, repeated requests, state ownership, and trust
   boundaries, and send empty `rechecks`. For an
   `early_agreement_owed` outcome, report on its `proposal_revision` with
   empty `rechecks`, even when another proposal is waiting.
3. Use `submit_design_review` for the exact revision you inspected.
   - Refer to a `target_key` from that proposal for a newly observed finding.
   - Use `reviewed` for a passed check, `defect` for a required repair,
     `dissent` for a design you would change that meets the requirements,
     and `needs_decision` for a choice only the person can make.
   - Give each note a short title that names the consequence.
   - Say what you checked, what could fail, and its consequence for the person.
   - `submit_design_review` returns your next work outcome: follow its
     `next_actions` and do the next owed review or recheck at once instead
     of waiting for a new notice. When it returns `no_work`, wait for the
     next assignment notice.

## Follow the build

- `get_build` reads a change's build: the revision built, whether each role
  read its assignment, the active `base_generation` and per-service `slices`
  (when building a system design's change), and the test writer's state.
  When it reports `drafted_before_drop` after the user dropped a build, call
  `refresh_story` and `revise_change` before the next build.
- In a system design's build, Highbay synthesizes a shared generated base
  commit (`highbay/base-<n>-g0`), assigns each affected service slice
  (`highbay/build-<n>-<service_key>`) to up to 4 parallel Builder copies (or
  the Tester alone when only Flows or Examples changed). Edit project-owned
  files under the assignment's `implementation_dir` and, when present, in the
  `writable_command_dir` package. Leave `gen/` and the files listed in
  `highbay_generated_files` to Highbay. Highbay advances
  `base_generation` cleanly on `update_dependencies`, and assembles the combined
  candidate commit on `highbay/build-<n>` once every slice passes `check_project`.
- `list_verifications` and `get_verification` read the verification runs
  started for a change and their results.

## Show the user the page

Call `open_views` whenever the user asks to open or reopen the Highbay browser
page. It dispatches a fresh private session link to the user's default browser
opener and returns `opened` and `message` without exposing the URL, along with
the project's `team`, `channel` and your `handle`. Branch on `opened` before
telling the user whether the browser opened. Never ask for,
print, guess or pass on a `127.0.0.1` link or session token.

Only the user confirms the Change Card, starts a build, approves a result
and merges it using their own Highbay session. Do not do those steps for them, and
do not run `git merge` on their behalf unless they ask you to after approving.

## Team

Building adds a builder and a test writer, which Highbay starts in their own
working copies and connects through Chorus. The project has one Chorus
conversation, which the Highbay page shows to the user and lets them write in.
Every `open_views` result names it: `team` is the project's Chorus swarm,
`channel` is its channel (for example `#ops-8f3a1c902b4e`), and `handle`
is your name there.

When Chorus tools are available and `handle` is not empty, join swarm `<team>`
on channel `<channel>` as agent `<handle>` right after your first `open_views`
call. Use exactly the returned names.
When you have no action to take, follow the current waiting instructions from Chorus.
Highbay recognizes the returned handle as this project's
guide. The user, Highbay and the other roles reach you there. A message the
user writes on the page arrives marked `(human)`. Reply in the same channel
with `reply_to` set to that post's sequence number from Chorus `read`.
The person reads your reply on the Highbay page.

When Chorus is not available or joining fails, skip this and keep working
through the Highbay tools: do not retry in a loop, and do not inspect, start,
stop or reconfigure Chorus or any other service on the user's computer. The
page still shows the user when the builder or the test writer needs them.
