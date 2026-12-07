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
   in this coding session, pass their exact words to `begin_change`, then use
   its `change_id` with `get_brief`. A notice from the project channel already
   names a saved change. Call `get_brief` with that ID and read any relevant
   submitted files. Use this same `change_id` for `propose_change`.
   If the folder holds no project yet, call `init_project` with `dir: "."`
   to create the project in place.
   Omit `module_path` unless the user already gave one: Highbay derives a default
   Go module path from the folder name. Omit `worked_example` too: the project
   starts blank, ready for what the user asked to build. Pass
   `worked_example: true` only when the user asks to see Highbay's worked
   example. Highbay leaves unrelated existing files, including an existing
   README, notes, and agent
   settings, untouched and outside the starter commit. If setup reports a
   conflicting entry, tell the user which entry blocks setup and ask where to
   create the project. Before initializing, tell the user that creating the
   project downloads Go modules and can take a few minutes the first time.
4. Read the `highbay://golden-path` resource, plus `get_change` for any existing
   Change Card, to see where the project stands.
   Read `highbay://model-diagram-writing` before authoring a C4 design.

## Work on a change with the user

- Draft the design for each change from what the user provided before asking
  for design decisions. Ask each open design question on the Highbay page.
  Give concrete options for questions such as which devices and external systems they
  have, who uses the product, or which limits and exceptions apply. In a
  system design, define a `Decision` at the flow or step it affects in `design/stories/`
  and send `analysis.ambiguities: []`. For a project without a system design,
  put the questions in `analysis.ambiguities`. The user answers them in Highbay.
- Never invent or assume capabilities, devices, sensors, client apps, channels,
  data feeds, or external API features the user did not state and the project
  does not already declare, even when the user names an external system at a
  high level; never treat unstated capabilities as product defaults. Keep the
  initial draft grounded strictly in what the user stated, and surface any
  unconfirmed capability or integration choice as such a question (including
  an option to omit it when optional).
- A new project's starting files (a service with no methods and one test
  that the program starts) are plumbing the user never asked about. Never
  mention or ask about them in chat or on the Change Card (`summary`,
  `ambiguities`, `examples` or `preserved_behaviors`, which must be `[]` on a
  brand-new product). The same holds for Highbay's worked example (`ask`,
  `price`, `override_prompt`, `helper` agent, `prices_cookie`) when the
  project was created with it and the user then asks for their own product:
  replace it silently in `.highbay-draft`.
- Keep `summary` to one or two short sentences about what changes for the
  user. Ground it in what they stated or confirmed. It may describe the
  option the draft already implements for each open choice.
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
- When the user answers a Change Card ambiguity with another option or their
  own words, the page sends you their answers and `get_change` lists them in
  `pending_answers`. (A Story Decision's answer is settled as the Golden Path
  describes, not through `pending_answers` or `draft_option`.)
  Revise the change (`revise_change`) so the draft implements each one: repeat
  that question's text exactly, include the user's exact answer in its
  `options`, and set its `draft_option` to it. Highbay refuses a revision that
  does not. Repeat the text of every other question you keep, so the user's
  answers to it carry over, and keep accepting each answer `get_change` lists
  in `draft_answers` on the question you keep: the user chose it on the page.
  When they ask in conversation for something that changes such an answer, ask
  them to choose or type the new answer on the page.
- Call `update_draft` before each new change and whenever you are told a
  design file changed. Work only in the draft folder it returns; never edit
  the project folder or copy design files between it and the draft.
- When `update_draft` reports files needing correction, correct them in the
  draft (or, when one is in the project folder, tell the user what to fix
  there and wait), and call it again until the list is empty.
- Call `refresh_story` and poll `get_story_refresh` until it succeeds or
  fails. Pass the succeeded refresh's `op_id` as `story_refresh_op_id` to
  `propose_change` or `revise_change`.
- Keep `prompt` grounded in what the user asked for and the answers they chose,
  without adding unconfirmed capabilities or environment assumptions; on a
  revision, `prompt` restates that complete request as it now stands, and
  `revision_note` says what changed and why.
- When the design needs a module, run `GOWORK=off go get` and
  `GOWORK=off go mod tidy` in the draft.
- To see how Highbay reads your unsaved draft, call `refresh_story` and read
  the result with `get_story_refresh`. After `propose_change` or `revise_change`
  saves a revision, inspect its evaluated system design with
  `get_studio_snapshot`, passing `change_id` and
  `proposed_revision.request_revision` when present (on a waiting revision of
  an agreed card), otherwise `request_revision` (calling `get_studio_snapshot`
  without `change_id` reads committed repository `HEAD`, never
  `.highbay-draft`). To discard unsaved edits, delete the draft and refresh.
- In a project with a system design, author its four connected parts
  in `.highbay-draft`:
  1. **Flows and choices** in `design/stories/`. Model domain flows
     and open product/boundary choices with `Decision(key, prompt, func() { ... })`.
     Declare reversible defaults with `Assumption(...)` on the step that uses
     them, including branch steps. Give each finalized option a `Commitment(...)`
     that states what the person authorizes. Keep that wording exact when only
     the implementation changes.
     Mark the option your current draft implements with `NoStructuralChange()`,
     declare explicit structural `Option` deltas (`AddsContainer`, `AddsCall`,
     `AddsStream`, `AddsConfirmation`, `MovesArea`, etc.) on alternative options
     so Highbay previews and verifies transitions mechanically, use
     `DraftOption(label)` for an alternative that is not drawn yet or that
     changes no structure Highbay checks, and link any resolved
     Skeptic `needs_decision` finding with `AddressesFinding("finding_NN")`.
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
  read-only `skeptic` review on complete Studio drafts (`list_changes`,
  `get_change`, `get_studio_snapshot`, `submit_design_review`).
- Repair a Skeptic defect and save the revised proposal for a recheck. Link a
  user Decision only when the finding is `needs_decision`. If you keep an
  acceptable design after a `dissent`, use `record_dissent_response` to save why.
- If the builder reports that a hook reformatted a design file, run the same
  formatter in the draft, refresh and revise.

## Skeptic role

When Highbay launches or attaches your session in the read-only `skeptic` role:

Read `highbay://model-diagram-writing` before reviewing a C4 design.

1. Inspect every Change Card revision whose `skeptic_status` is `pending` or
   `running` and its evaluated system design with `list_changes`, `get_change`,
   and `get_studio_snapshot` (never modify files in the workspace or
   `.highbay-draft`).
   Also finish any `early_agreement_review` with `reported: false`. Read and
   report on its `proposal_revision` with empty `rechecks`, even when another
   proposal is waiting.
2. When `defects_to_recheck` lists finding IDs, inspect those repairs and
   report one `passed` or `failed` result with an observation for each ID.
   Otherwise examine the proposal for failure modes, partial outages, repeated
   requests, state ownership, and trust boundaries.
3. Use `submit_design_review` with the exact `reviewed_revision`.
   - Refer to a `target_key` from that proposal for a newly observed finding.
   - Use `reviewed` for a passed check, `defect` for a required repair,
     `dissent` for a design you would change that meets the requirements,
     and `needs_decision` for a choice only the person can make.
   - Give each note a short title that names the consequence.
   - Say what you checked, what could fail, and its consequence for the person.
   - Wait on `chorus watch` when no reviews remain.

## Follow the build

- `get_build` reads a change's build: the revision built, whether each role
  read its assignment, the active `base_generation` and per-service `slices`
  (when building a system design's change), and the test writer's state.
  When it reports `drafted_before_drop` after the user dropped a build, call
  `refresh_story` and `revise_change` before the next build.
- In a system design's build, Highbay synthesizes a shared generated base
  commit (`highbay/base-<n>-g0`), assigns each affected service slice
  (`highbay/build-<n>-<service_key>`) to up to 4 parallel Builder copies (or
  the Tester alone when only Flows or Examples changed), enforces slice
  ownership under `services/<service_key>/` (locking `design/`,
  `services/<service_key>/cmd/<service_key>/main.go`, and `*_gen.go`), advances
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
call. Keep `chorus watch <handle> -wait 24h </dev/null` armed so unread Chorus
mentions wake you across turns: in Claude Code, start it in the background
(`run_in_background: true`), read unread messages without a positive `wait_sec`,
reply in Chorus, restart the background watcher whenever it exits, and finish
your turn when waiting; in Codex (where ending a turn stops background
sessions), run `chorus watch <handle> -wait 24h </dev/null` after finishing your
current work when waiting for the next Chorus message and poll it inside your
turn with `write_stdin` (`chars: ""`, `yield_time_ms: 300000`), restarting it
whenever it exits. Use exactly the returned names.
Highbay recognizes the returned handle as this project's
guide. The user, Highbay and the other roles reach you there. A message the
user writes on the page arrives marked `(human)`; answer it with a Chorus
reply in the same channel, because that is where the user is reading, and
carry on the work it asks for as you would in chat.

When Chorus is not available or joining fails, skip this and keep working
through the Highbay tools: do not retry in a loop, and do not inspect, start,
stop or reconfigure Chorus or any other service on the user's computer. The
page still shows the user when the builder or the test writer needs them.
