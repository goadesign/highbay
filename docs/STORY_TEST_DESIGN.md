# Story flows and the tests a build requires

This page is for contributors to Highbay. It describes how a Story becomes the
tests a build requires, where the Builders and the Tester work, how Highbay
judges what the Tester reports, how verification chooses the tests that judge
the Builders' assembled commit, and how the user merges or drops the result.
[How Highbay works](HOW_IT_WORKS.md) tells the same journey from the user's
side, and the reference gives the exact contract of
[each tool](REFERENCE.md#mcp-tools) and of
[builds and assignments](REFERENCE.md#builds-and-assignments).
[Who owns what in Highbay](ARCHITECTURE_PLAYBOOK.md#who-owns-what-in-highbay)
names the code that owns each step.

## Terms

| Term | Meaning |
| --- | --- |
| System | One repository holding one or more services. Each service's design lives under `services/<svc>/design/`. |
| Story | Go source in `design/stories/`, part of the system's design, that describes what happens in the business: its actors, Areas and flows. |
| Area | A group of business rules inside one service, declared with `Area` and placed in that service's C4 container with `InContainer`. |
| Flow | One causal path through a Story: what triggers it, what happens, and how the system reacts, ending in an outcome. For example, a paging alert opens an incident, an agent proposes a rollback, and an on-call engineer confirms it. |
| Finished flow | A flow that has exactly one start and an outcome on its trunk, an outcome in every branch, every step reachable from its trigger, and no open `Question` (see [What a Story is](#what-a-story-is)). Any other flow is unfinished: a draft. |
| Example | A concrete case declared on a flow: its input, values at chosen steps, the expected outcome, and whether code or a model judges it. |
| Decision | An open choice on a flow or step, with options that declare the structural changes they make. Highbay records the user's answer against the revision they saw. |
| Change Card | The saved record of one requested change: the request, its design source, the evaluated system, the user's answers to its Decisions and the Skeptic's review notes. |
| `request_revision` | The identifier of one exact saved revision of a Change Card, including its Story. |
| Agreed revision | The revision of a Change Card the user agreed to. A revision the Architect proposes later waits beside it until the user adopts or declines it. |
| The server | The project's Highbay server, started by `highbay` in the project folder. |
| The Architect | The coding agent the user talks to (`guide` on the wire). It writes the design, including the Story, in its draft and proposes changes. |
| The Architect's draft | The folder `.highbay-draft` in the project folder: the copy of the design that the Architect edits. `refresh_story` returns its path as `draft_folder`. |
| The Skeptic | An independent coding agent (`skeptic`) that reviews the evaluated design. Its instructions and tool permissions make it read-only; like every agent, it runs as the user and is not sandboxed. The Studio calls its findings review notes. |
| A Builder | A coding agent (`builder`) that writes one service's hand-written code at a time in its own working copy. |
| Slice | One affected service's hand-written implementation, assigned to a Builder on the branch `highbay/build-<n>-<svc>`. |
| The Tester | The coding agent (`test_writer`) that writes one test per finished flow in its own working copy, `.highbay-tests`. |
| Open build | The project's one saved build: a change at one agreed revision, with a number `n` and a base. A project has one open build at a time. |
| Base | The commit checked out in the project folder when the build started, or the open build's own base when the user builds that change again. Every branch of the build descends from it. |
| Base commit | `highbay/base-<n>-g<k>`: the base with the agreed design and its generated code, for build `n` at generation `k`. `g0` is made when the build starts; a dependency update by a Builder makes the next one. |
| Assembled commit | The commit on `highbay/build-<n>` that merges every checked slice onto the current base commit: the candidate that verification judges. |
| Required test | The evaluation scenario Highbay generates for one finished flow, with the hook method the Tester implements for it. |
| Holdout | The scenario tag that hides a scenario's details from the Builders. Tests the Builders can read are never hidden, so Highbay refuses the tag in written tests. |
| Run directory | The folder in which one verification run keeps its request, its lock, its result and its logs. |
| Stored verification settings | A settings file stored for the project with `highbay verification set`. It names one evaluator suite at one commit, and every run uses that suite instead of written tests. |
| Tests commit | The commit of the tests a run uses: the commit of the accepted tests on `highbay/tests-<n>`, or the suite commit the stored verification settings name. |

## What a Story is

The Story language is the nested Go module `github.com/goadesign/highbay/story`.
It depends only on Goa and the standard library, so a Story can be written
before any service, agent or architecture exists. Its
[README](../story/README.md) lists every declaration. The example below is
trimmed from a three-service design that Highbay's own tests evaluate; it is
illustrative, not a runnable example:

```go
// Trimmed throughout: Descriptions, the Trigger's Sees, the signal_correlation
// Area and the correlation steps between incident_opened and agent_triages.
var _ = Story("Live Incident Response", func() {
	Actor("alert_webhook", "Alert Webhook")
	Actor("oncall_engineer", "On-Call Engineer")

	Area("alert_ingestion", "Alert Ingestion & Live Timeline", func() {
		InContainer("intake")
		OwnsState("incidents", "error_spans")
	})
	Area("autonomous_mitigation", "Autonomous Mitigation", func() {
		InContainer("commander")
		OwnsState("mitigation_runs")
	})

	Flow("auto_triage_and_rollback", "Correlate alert spike and gate canary rollback", func() {
		Trigger("webhook_arrives", "alert_webhook", "Paging webhook reports 5xx spike on checkout", func() {
			InArea("alert_ingestion")
			Calls("intake", "ingest_alert")
		})
		Happens("incident_opened", "Incident record opened and broadcast to incident_events", func() {
			After("webhook_arrives")
			InArea("alert_ingestion")
			Publishes("incident_events", "incident.opened")
		})
		// Trimmed: the correlation steps that lead to agent_triages.
		Reaction("execute_rollback", "Deploy controller rolls back suspect canary after responder confirmation", func() {
			When("agent_triages")
			InArea("autonomous_mitigation")
			ByAgent("incident-commander")
			UsesTool("commander-mitigations.execute_canary_rollback")
			RequiresConfirmation()
			Calls("commander", "confirm_mitigation")
			Publishes("incident_events", "mitigation.completed")
			AsOutcome()

			Decision("rollback_gate", "Should canary rollback require human responder confirmation during Sev-1?", func() {
				ArchitectView("Require explicit responder confirmation so noisy telemetry spikes cannot trigger cascading rollbacks.")
				AddressesFinding("finding_01")
				Option("Always require on-call confirmation before rollback", func() {
					NoStructuralChange()
				})
				Option("Auto-rollback Sev-1 canaries under 5 minutes old", func() {
					ChangesContainer("commander", "Execute Sev-1 canary rollbacks automatically without responder confirmation")
				})
			})
		})

		Branch("responder_rejects_rollback", func() {
			Happens("rollback_rejected", "On-call engineer rejects rollback and keeps current release pinned", func() {
				After("agent_triages")
				InArea("autonomous_mitigation")
				Calls("commander", "confirm_mitigation")
				Publishes("incident_events", "mitigation.completed")
				AsOutcome()
			})
		})

		Example("sev1_checkout_canary", "Sev-1 checkout 5xx spike after canary v2.14.0", func() {
			Input(`POST /webhooks/alerts {"service_slug":"checkout","severity":"sev1","symptom":"5xx rate 14.2%"}`)
			StepValue("bundle_published", `suspect_release="v2.14.0-canary", error_rate_pct=14.2`)
			// Trimmed: a second StepValue for agent_triages.
			Expect(`Canary v2.14.0-canary rolled back after on-call confirmation; mitigation.completed published`)
			Kind("deterministic")
		})
	})
})
```

The excerpt is trimmed from the
[Incidents example](../examples/incidents/design/stories/incidents.go).

A flow is made of steps. The Studio's Flows view labels them **Trigger**,
**What happens** and **Reaction**:

| Declaration | What it says |
| --- | --- |
| `Trigger(key, actor, summary)` | The actor's action that starts the flow. A flow has at most one, on its trunk; a `Trigger` inside a `Branch` is an error. |
| `Happens(key, summary)` | A domain fact or state change. It names no actor. |
| `Reaction(key, summary)` | An automated policy or a Goa-AI agent's reaction (`ByAgent`). |
| `After(keys...)`, `When(key)` | The steps that must come first. `When` also names the step a Reaction responds to. These links make the flow's causal order. |
| `Branch(label, fn)` | An alternative path, such as a rejection, whose first steps follow a trunk step with `After` or `When`. |
| `AsOutcome()` | Marks a `Happens` or `Reaction` step as an observable end of its flow or branch. |
| `InArea`, `Calls`, `Publishes`, `Dispatches`, `Processes` | Where the step's rules live, and the service operation, Pulse stream topic or worker-pool job it uses. The design evaluator resolves these keys against the contracts and the C4 model. |
| `ByAgent`, `UsesTool`, `RequiresConfirmation` | The agent performing the step and the exact tool IDs it calls. If a tool asks for approval, put it on its own step and mark the step with `RequiresConfirmation()`. |
| `Example(key, title, fn)` with `Input`, `StepValue`, `Expect`, `Kind` | A concrete case. `Kind` is `deterministic` (the default) or `model_judged`. |
| `Decision(key, prompt, fn)` with `Option`, `DraftOption`, `ArchitectView`, `AddressesFinding` | An open choice. Each `Option` declares its structural changes, such as `AddsContainer` or `AddsCall`, or `NoStructuralChange()`. A `DraftOption` is an idea not yet modeled and declares no structural change. `AddressesFinding` links the Decision to a Skeptic review note. |

A **finished flow** is exactly what `FlowExpr.Complete` in
[`story/expr/expr.go`](../story/expr/expr.go) reports:

1. the flow declares no `Question`, on itself or on any step;
2. its trunk has exactly one starting step (its `Trigger`);
3. its trunk has at least one outcome step other than the trigger;
4. every `Branch` has at least one step, and at least one of them is an outcome;
5. every trunk step is reachable from the trigger through `After` and `When` links, and so is every branch step, through the trunk.

Decisions do not make a flow unfinished: a finished flow keeps its Decisions,
and the server's Agreement gate, in
[`studio_agreement.go`](../internal/controlplane/studio_agreement.go), refuses
`confirm_intent` until each Decision on a finished flow has a confirmed answer,
or an answer superseded by a later Decision whose answer is confirmed. Decisions
on unfinished flows do not block Agreement.
In the example, `execute_rollback` follows `agent_triages`, so the flow is
finished only while the trimmed steps connect `agent_triages` to
`webhook_arrives`. A `Happens` step with no `After` link would leave the flow
unfinished. The Story language also keeps the `StartsWith`, `Step`, `Outcome`
and `Question` helpers, which this page does not use. A `Question` declares an
unresolved question on a flow or one of its steps; while any remains, the
flow is unfinished (rule 1).

Every actor, Area, flow, step, example and Decision has a stable key matching
`^[a-z][a-z0-9]*(?:[-_][a-z0-9]+)*$`. Titles and summaries can change without
changing a key: renaming "Incident record opened and broadcast to
incident_events" keeps `incident_opened`, and the required test of
`auto_triage_and_rollback` keeps its name. A missing trigger, a missing
outcome or an unreachable step leaves a valid unfinished flow. A duplicate
key, an invalid key, a second trigger, a trigger inside a branch, a step that
names an undeclared actor or Area, an `After` or `When` that names an unknown
step, a causal cycle, or an `Option` that declares
neither structural changes nor `NoStructuralChange()` is an error. Actor names
are the user's business roles: `warehouse-worker` and `insurance-agent` are
valid, and no keyword rule refuses one.

A system's design imports the language, so its `go.mod` must require the
Story module.

A new system's Story, `design/stories/story.go`, declares no flow yet, so
its test module requires no Story test; its one scenario, `starts_and_listens`,
checks that the service starts. The worked example's Story declares the
finished flow `prices-cookie` (scenario `prices_cookie`), and its test module adds the scenarios
`prices_tea` and `unknown_item`.

The Architect changes the design by editing Go source and Markdown in its
draft, never in the project folder. The draft is the folder `.highbay-draft` in
the project folder, with its own `go.mod`, `go.sum` and design files;
`refresh_story` and `update_draft` return its path as `draft_folder`. When the
draft is missing, `refresh_story` makes it first, from a design a Change Card
holds or from the project folder, and after the user drops a build it makes
the draft again from the project folder; the reference describes this under
[`refresh_story`](REFERENCE.md#refresh_story). Before drafting a change, and
when told that a design file changed in the project folder, the Architect calls
[`update_draft`](REFERENCE.md#update_draft), which brings design changes made
outside Highbay into the draft and lists files to correct, each with the folder
that holds it. The Architect corrects a file in its draft; for a file in the
project folder, it tells the user what to correct and waits. It calls
`update_draft` again until no file is listed, then asks the server to evaluate
the draft:

1. `refresh_story` reads the draft's `go.mod`, `go.sum` and its authored
   design files: Go files under `design/`, `services/<svc>/design/` and
   `diagram/`, and Markdown under `docs/design/`, never the rest of the
   project. It starts their evaluation in the background and returns at once
   with an `op_id`.
2. `get_story_refresh` returns the current evaluation: `none`, `running`,
   `succeeded`, or `failed` with a diagnostic. A system's evaluation connects
   the Story, the C4 model, the contracts and the design doc, and reports each
   reference that does not resolve as a diagnostic; `get_studio_snapshot`
   returns the bounded overview, and `read_design_detail` returns the
   whole result in pages. The server keeps one evaluation per project in
   memory. A refresh returns the running or succeeded evaluation while the
   draft and the server's record of what the draft was made from are
   unchanged; a change to either, or a failed evaluation, starts a new one.
   After a restart the state is `none`. When a design file imports the Story
   language and the evaluated `go.mod` does not require its module, the
   diagnostic names the step: “`In the folder that holds that go.mod, run: go
   get github.com/goadesign/highbay/story@<version>, then try again.`” The
   version is the one Highbay's own `go.mod` requires. The Architect runs the
   command in its draft, whose `go.mod` was evaluated.
3. The Architect passes a succeeded `op_id` as `story_refresh_op_id` to
   `propose_change` or `revise_change`. The server reads no draft file then:
   it saves in the Change Card what that evaluation kept, including the
   evaluated Stories and the draft's authored design source. Both are part of
   its `request_revision`. For a new Studio change, `propose_change` also
   evaluates, once, the design committed at the project commit the draft
   started from, reading it through Git; the Agreement gate compares the
   change with that baseline. An `op_id` whose refresh read the draft before
   the user dropped a build is refused with `drafted_before_drop`, and the
   Architect refreshes again.

From then on, nothing reruns the current source to find out what was agreed:
a later edit, a helper outside the design folders or a dependency update
cannot change the Story an agreed revision holds.

The agreed design reaches the project through a build. When the build starts,
Highbay writes the build's saved design source into the build's first base
commit, `highbay/base-<n>-g0`, with the code generated from it. Every Builder
works on top of that commit, and the user merges the assembled result (see
[Merging, dropping and building again](#merging-dropping-and-building-again)).

## From a Story to the required tests

When the user builds a change, the server copies the agreed revision's Story
and design source into the build. The Tester's work is judged against what the
build saved, so a revision the Architect proposes later, or one the user
adopts, does not change the tests this build requires. The user builds again
to require the tests of a later revision.

Each finished flow requires one test. Unfinished flows require none: they
stay in the saved Story, editable in the source, and do not stop the
finished flows from being built and checked. The Tester's assignment lists
every flow of the saved Story and one required test per finished flow. Each
required test lists, as `example_ids`, the keys of the examples its flow
declares, so the Tester can state which examples a scenario covers. The build
also saves, from the same revision, the confirmed answers, the card-level
examples and the preserved behaviors, and the assignment returns them: the
Tester may not read the change, and its tests must hold the system to them as
well as to the flows. On a Studio build the card-level `examples` list may be
empty, because the examples live on the flows. Highbay's check of a report
confirms the required tests, not what the tests assert.

One rule, `mapStoryFlows` in
[`internal/designeval/story_names.go`](../internal/designeval/story_names.go),
names each required test from its flow's key, both in the Story table (below)
and in `StoryScenarios`, which lists the required tests and the unfinished
flows the table leaves out without generating anything:

| Flow key | Scenario name (Goa `codegen.SnakeCase`) | Hook method (Goa `codegen.Goify`) |
| --- | --- | --- |
| `auto_triage_and_rollback` | `auto_triage_and_rollback` | `AutoTriageAndRollback` |
| `production-rollback-requires-approval` | `production_rollback_requires_approval` | `ProductionRollbackRequiresApproval` |

Two finished flows whose keys give the same scenario name or hook method,
such as `a-b` and `a_b`, or the same key in two Stories, are refused, naming
both flows; so is a flow with a blank or repeated example ID. `add_to_build`
checks this before it saves anything and refuses with `unprocessable`; the
Architect then revises the Story. A finished flow whose scenario name repeats
a scenario the test module's design declares by hand cannot be generated
either: generating the required tests fails naming the duplicate.

The required tests are declared in the system's test module, the separate Go
module `eval/` in the project folder, by its Story table:
`eval/design/story_tests.go`, a source file of the module's own design.
`StoryTests`, in
[`internal/designeval/story_table.go`](../internal/designeval/story_table.go),
renders the table from the saved Story. The table declares the package the
module's other `design/*.go` files declare and registers a Goa evaluation
root, `storyScenarioRoot` from `story_scenarios.go`, with one row per
finished flow: its scenario name, its description (the flow's title), its
flow key and its example IDs, each a quoted Go literal. The table holds those
rows, not the Story, so the module's design never imports the system's Story.
The root runs after Goa-AI's evaluation suites root and attaches one scenario
per row to the module's single evaluation suite before Goa validates it.
Generating the module then writes, under `eval/gen/`:

- `evals/<suite>/`, whose `Hooks` interface gains one method per required test;
- `topology/cluster_gen.go`, which starts each scenario's own copy of the
  system: every service program and a fake for each external system the
  services call, with the scenario's own namespace in the run's shared Redis
  and Temporal servers;
- `cmd/`, which holds the [evaluator command](REFERENCE.md#system-test-module).
  It builds the suite from those hooks, the topology, and the module's
  hand-written `acceptance` package.

No stub is written. Until the Tester writes a method for every required test,
the test program does not compile, and the compiler names each missing
method. A design that declares no suite, or more than one, is refused with
the fix; a table with no finished flow registers no row and still requires
exactly one suite. When a later revision drops or renames a flow, its method
leaves `Hooks`, and an old hand-written method still compiles and is unused.

Highbay's Tester preparation and report check own this generation. A build
start writes nothing under `eval/`: the base commit keeps the `eval/` module
as the build's base has it, and Highbay regenerates the Story table and
`eval/gen/` only in the Tester's copy and in its private check copy. An
accepted-tests commit records every file the check built, including the
regenerated table and `eval/gen/`, so a merged build brings them onto the
user's branch. When the Tester first reads its assignment, and
again at each report, `Checker.Prepare` and `Checker.Check` in
[`internal/testwriter/prepare.go`](../internal/testwriter/prepare.go) and
[`internal/testwriter/check.go`](../internal/testwriter/check.go) read the
contract files of the base commit (its `design/`, `services/*/design/`,
`diagram/`, `diagram/design.json` and `gen/` files), render the Story table
from the build's saved Story in place of whatever the Tester left at that
path, and generate the module with `GenerateSuite` against those contract
files. The Tester's version of the table never counts. Each generates the
module once: Prepare from the Tester's copy, Check from its private snapshot
of that copy. Each writes the result into the copy only while the copy still
holds what was read, as [writing the required tests](#writing-the-required-tests)
describes. Highbay does this
while preparing the first assignment read after a build start and again at
each report. A build start itself writes nothing into the Tester's working
copy. The table is replaced by renaming a new file over it, so a
symbolic link at its path is replaced, not followed. A project whose operator
stored verification settings for another suite keeps whatever table its test
module last received: no Tester has work there and a report is refused, and
the operator may delete the table.

From a shell, `highbay gen -dir eval` writes the same Story table and
`eval/gen/` from the system's authored design at `..`; it refuses while that
design reports any diagnostic. The reference gives its contract under
[the system's test module](REFERENCE.md#system-test-module).

<a id="the-test-writers-working-copy"></a>

## The working copies of a build

The Builders and the Tester each work in their own linked Git working copy
(`git worktree`) of the project's repository, a folder inside the project
folder. [`internal/testwriter`](../internal/testwriter/copy.go) owns them all:

| Role | Folder | Branch for build `n` |
| --- | --- | --- |
| The Builder of a one-worker build | `.highbay-build` | `highbay/build-<n>-<svc>` for each slice in turn |
| The Builders of a parallel build | `.highbay-build-1` to `.highbay-build-4` | `highbay/build-<n>-<svc>` for each slice the slot takes |
| The Tester | `.highbay-tests` | `highbay/tests-<n>` |

Highbay itself writes three more kinds of branch: `highbay/base-<n>-g<k>`, the
immutable base commits; `highbay/build-<n>`, which holds the assembled commit;
and the slice branches, which start at a base commit. `highbay/tests-<n>`
starts at `highbay/base-<n>-g0`. Each Builder commits its slice on its slice
branch. The Tester does not commit: Highbay commits the tests it accepts on
`highbay/tests-<n>`. A project with stored verification settings uses no
Tester, so a build there uses only Builder copies. Without stored settings a
build needs Highbay's test layout, the `eval/` test module; a project with
neither is refused with `no_test_layout`.

### What a build start does

The user agrees to a change with `confirm_intent`, which accepts a revision when the
server's [Agreement gate](ARCHITECTURE_PLAYBOOK.md#the-design-evaluator)
reports no blocker or a running Skeptic review the user chose to waive.
The agreement appears in the project workspace. The owner calls
`add_to_build` with the exact ready prefix and the build state they saw. For
the first target, the server:

1. **Takes the turn of every working copy**, without waiting (see
   [One operation at a time](#one-operation-at-a-time)).
2. **Checks, without any effect,** the change, the project's open build, the
   agreed design, the repository and the test layout. The refusals are listed
   below.
3. **Finds the affected services** by evaluating the design held by the
   build's base and comparing it with the agreed design: the services whose
   contract, C4 container, client inputs, flow examples or
   `docs/design/<svc>.md` changed. Each affected service is one slice.
4. **Makes the first base commit**, `highbay/base-<n>-g0`: the base with the
   agreed design and `go.mod` written in, plus generated contracts, clients
   and the inventory of service locations and imports. For a Highbay-managed
   service this includes the generated command and, if it has no handwritten
   code yet, its initial `services/<svc>/service.go`. An adopted service
   keeps the command from its repository.
5. **Saves the build**, by one rename, with its number and base, the agreed
   revision's Story, design source and `go.mod`, the confirmed answers,
   examples and preserved behaviors, its slices and its Builder slots. A new
   build is numbered one more than the largest number already used, by the
   open build or by any build or base branch in the repository. Its base is
   the commit checked out in the project folder.
6. **Publishes the branches** `highbay/base-<n>-g0` and one slice branch per
   Builder slot, and makes a missing working copy for each Builder slot and the
   Tester at that commit. Making a copy first adds its folder to the
   repository's own `info/exclude` file, never to a tracked file, so the
   project's `git status` stays clean. A copy that is already there stays on
   whatever branch or commit it holds.
7. **Registers the roles** in their copies, releases every turn, and brings up
   the team.

The number of Builders depends on the number of affected services:

| Affected services | Builders |
| --- | --- |
| 0 (only finished flows or examples changed) | None: a Tester-only build; `highbay/build-<n>` points at `highbay/base-<n>-g0` |
| 1 or 2 | One Builder in `.highbay-build`, which takes the slices in turn |
| 3 or more | One Builder per service, at most 4, in `.highbay-build-1` onward; further slices wait until a Builder finishes one |

The checks, the base commit, the save and the making of copies share a
five-minute limit, and bringing up the team has its own 45-second limit. A
start moves no existing copy and writes no test into one. After the save, a
failure to make a copy or register a role leaves the target and the stopped
setup step saved. **Retry build setup** retries preparation on that target. When
the copies and roles are ready, **Start the agents** can retry a worker
launch.

A refused start saves nothing. A start is refused when:

- the change is not confirmed, the revision is not its agreed revision, or
  the agreed revision records no design (`conflict`);
- the agreed revision was drafted before the user dropped a build
  (`drafted_before_drop`);
- two finished flows would give their required tests the same name, one
  gives an empty name, or a finished flow has a blank or repeated example ID
  (`unprocessable`);
- no service contract, specification, flow or example changed from the base,
  or only flows or examples changed while stored verification settings supply
  the tests (`unprocessable`);
- the project has an open build and the request names an absent or older
  target (`target_changed`);
- a design file at the build's base is not a version the agreed revision was
  made from, because it was changed outside Highbay (`design_changed_outside`);
- the project folder is in no Git repository (`not_repository`), the
  repository has no commit (`no_commit`), or Git has no name and address to
  commit with (`git_identity_missing`);
- the project has neither stored verification settings nor Highbay's test
  layout (`no_test_layout`);
- a copy's folder exists and is not a linked working copy of the project's
  repository (`copy_folder_in_use`), or a copy is missing and another folder
  has its branch checked out (`tests_branch_in_use`);
- another operation holds a working copy's turn (`working_copy_busy`);
- the change is unknown (`not_found`), or the server stops or the
  five-minute limit ends before the save (`unavailable`).

The reference gives each refusal's recovery under
[`add_to_build`](REFERENCE.md#add_to_build).

### A worker's first read joins its copy to the build

Each copy joins its branch when its worker first reads its assignment for that
build, with `get_builder_assignment` or `get_test_writer_assignment`.

A Builder's read joins its copy to its slice branch. When a dependency update
advanced the base commit while the slice was active and the copy is clean,
the read moves the slice onto the new base commit. A copy on another branch
with uncommitted work, or with a Git operation in progress, is refused with
`copy_off_branch`, and a missing folder with `working_folder_missing`.

The Tester's read joins `.highbay-tests` to `highbay/tests-<n>`:

- When the branch does not exist yet, Highbay creates it at
  `highbay/base-<n>-g0` and switches the copy to it. A copy with nothing
  uncommitted joins from any branch. A copy with uncommitted work on an
  earlier tests branch (`highbay/tests-<k>`) first gets that work committed
  there, with the message `Left uncommitted when change <change_id> started`.
  A copy with uncommitted work on any other branch, or with a Git operation in
  progress, is refused with `copy_off_branch`.
- When the branch exists, a copy that is on it with no Git operation in
  progress is used as it is, and any other copy is refused with
  `copy_off_branch`.

If Git refuses to join a branch, the copy stays where it is and the
assignment stays unread. The refusal states the
copy's branch, the build's branch, the Git operation in progress and the
uncommitted paths, and the goal; the worker puts its work right with git and
reads again. When the copy's folder is missing, the read is refused with
`working_folder_missing`, and the user builds the change again, which makes
the folder again on the build's branch. Accepted tests and checked slices are
commits, so a deleted copy loses only uncommitted work.

### Writing the required tests

While the tests are still `assigned`, the first
`get_test_writer_assignment` read prepares the required tests in the copy
within five minutes. Highbay records delivery once the response is ready
and the caller is still present. If the call ends during preparation, the
next read can receive the saved work. Highbay generates the module with the Story table, as
[above](#from-a-story-to-the-required-tests), then writes the table and, after
removing any `.highbay-gen-*` staging folder that a write cut short by a
server's death left in the test module, the generated folder. A generation
that fails writes neither, so the copy stays as it was; only a symbolic link
at the table's path is replaced by the table first. Highbay reads the module
while it holds the copy's Git index lock and generates with no lock held,
because the generator runs the module's design code. It writes only while it
holds the lock again, and only if the copy is still on `highbay/tests-<n>` at
the same commit with the same changes staged. A refresh of the index that
changes no staged entry passes. Otherwise, and when another Git command holds
the lock, it writes neither the table nor the generated folder, and the
state is `needs_changes` with a working-copy finding: the Tester's next
report writes the tests. A branch
switch that has not yet moved `HEAD` is not seen, as
[branch switches during a check](REFERENCE.md#branch-switches-during-a-check)
describes. A problem the Tester can
fix, such as a test module design that does not compile, makes the Tester's
state `needs_changes` with that finding, at report number 0. A problem it
cannot fix makes the state `could_not_run`, with a reason that says what
failed: the time limit, a download of the module's
dependencies that fails outside the Tester's changes (decided as for a
report, below), the generator and its phase, or writing the generated folder
into the copy. Any other cause has no text safe to show, so its reason points
at the server's trace. The user's step names any repair first, then the
owner prepares the tests again on the same build. A server stop is no
failure: the assignment stays unread, and the Tester's next read after the
restart prepares the tests.
Required tests that a read did not finish writing are written again at the
Tester's next report.

### Builders' slices

A Builder changes project-owned files under its assignment's
`implementation_dir`. An assignment with `writable_command_dir` also lets
the Builder edit that package's project-owned files for the service's
existing command. Highbay's generated files are read-only. `generate_code`
refreshes the mocks for the assigned service's external clients.
`check_project` tests the assigned implementation, its command and shared
packages. It checks service imports and reports changes outside the paths
the slice owns.

A check that passes on a clean commit of the slice branch records that commit
as the slice's proof and marks the slice `checked`. A check that starts with
uncommitted files can pass, but records nothing until the Builder commits and
checks again. When a Builder's slice is checked and another slice waits, the
same Builder receives it and reads its assignment again to switch branches.
A failed check sets the slice to `needs_changes` with its findings. When the
last slice passes, Highbay merges the checked slice commits onto the current
base commit and moves `highbay/build-<n>` to the result, the assembled commit,
before it saves that slice as checked; when the merge fails, the slice stays
`active` and its next check retries. The Builder of the first slot then
verifies the assembled commit.

A Builder that needs a new runtime library calls `update_dependencies`. Highbay
checks that the new `go.mod` and `go.sum` keep the agreed design, the
generated contract files and the design dependency versions unchanged, commits
the next base commit, `highbay/base-<n>-g<k+1>`, and moves the requesting
Builder's clean copy onto it. Highbay replays and rechecks the saved commits
of checked services in separate operation files. A passing recheck keeps the
service checked and supplies the commit for assembly. The other Builders'
editing branches and files stay where they left them until they take work.

### One operation at a time

One operation at a time uses each working copy, and each copy has its own
turn. A build start takes every turn and does not wait: it is refused with
`working_copy_busy` while another start, a worker's assignment read, one of
the Builders' tools or a check of a report holds one. A Builder's tools
(`get_builder_assignment`, `generate_code`, `check_project`,
`update_dependencies` and `verify_change`) take the turn of that Builder's
copy, and `get_test_writer_assignment` takes the Tester's; they are refused,
too, while their copy's turn is held. Only the check of a report waits for the
Tester's turn.

## How Highbay judges a report

The Tester calls `report_tests_finished` with the change, the
build's revision and `coverage_statements`: its stated links from declared
scenarios to question and example IDs it chose from that scenario's
candidate IDs in the assignment's `required_tests`, with an explanation per
scenario. An empty list records
no coverage statements. The
owner validates each named ID against that scenario's candidates before
changing the report; the checker validates scenario
references against the listing it already produced. These statements do not
prove what the tests assert or add a semantic acceptance requirement.
A report is refused when the user dropped the build
(`no_build`), when the Tester has not read the build's assignment, when the
build moved to a new target while the report was checked, or when the
assignment can be read and `highbay/tests-<n>` does not include the build's
current base (`assignment_unread`), when its copy is missing, is not on
`highbay/tests-<n>` or has a Git operation in progress (`working_folder_missing`,
`copy_off_branch`), when it names another revision (`conflict`), and when
the project has stored verification settings: `conflict` for a build started
with a Tester, `not_found` for a build started without one. The
reference lists the refusals under
[`report_tests_finished`](REFERENCE.md#report_tests_finished). Any other
report raises the build's report number by one, sets the state to `reported`,
clears any earlier verdict, and returns at once. One report checker per
project then judges it, without trusting the copy's author. In the steps and
findings below, the base is the commit `highbay/tests-<n>` started from,
`highbay/base-<n>-g0`:

1. It waits for the turn of the Tester's working copy.
2. It checks that the copy is on `highbay/tests-<n>` with no Git operation in
   progress and that the branch includes the build's current base. A branch
   without that base is a working-copy finding that names the branch and the
   base, and nothing is run. That happens when the branch moved back after
   the report, or when the report followed a check that could not run, where
   the Tester had no assignment to read. Reading the finding returns the
   assignment and moves the copy.
3. It copies the copy's files, as a commit would hold them, into a private
   folder, with the commit `highbay/tests-<n>` points at and the changes the
   copy's index stages, while it holds the copy's Git index lock. It compares
   the files with the base, so the Tester's own commits on
   `highbay/tests-<n>` count as changes too. Each file changed outside the
   test module is a finding, and so is a `go.work` or `go.work.sum` file
   anywhere in the copy. These findings come before anything
   is generated or written: the Tester restores the files or deletes the
   workspace file and reports again, and that report writes the tests.
4. It generates the test module once in that private copy, with the Story
   table rendered from the saved Story in place of whatever the author left
   at that path and with the base commit's contract files, and writes the
   table and the generated folder there, so the author cannot change what is
   required. It writes the same files into the Tester's copy, after removing,
   as the Tester's first read does, any `.highbay-gen-*` staging folder left
   in the test module. Only a folder that holds nothing but a generated `gen`
   folder is removed; a link, a file or any other folder with such a name is
   the author's and stays. It writes into the copy as the first read does:
   under the index lock, only while the copy holds what step 3 read.
5. It downloads the module's dependencies, builds the test program against a
   copy of the system that holds the base commit's contract files and no
   service implementation, and runs the program's `--describe` to list the
   scenarios it declares, each as an ordinary process with the user's file and
   network access.
6. It compares those scenarios with the required tests by the generator's own
   names.
7. Before it records an acceptance, it checks again that the copy is on
   `highbay/tests-<n>`, and that the branch's tip descends from the build's
   base and holds no commit of another build's branch that the base lacks.

The whole judgment has a 15-minute limit. Within it, building the test
program has 10 minutes and listing its scenarios 60 seconds.

The listing also supplies the exact scenario IDs used to validate the report's
coverage statements, including additional declared tests. The report owner
retains the current report's statements through findings or a check that could
not run, so the writer can correct them. A replaced report's checker cannot
publish its statements. Only accepted statements appear as the build's
coverage. Verification copies that accepted report's statements and built
requirements with its selected tests commit, and approval reads the immutable
run evidence. None of these checks judges whether assertions actually exercise
the stated behavior, and an empty statement list remains valid. A report or a
run saved without statements has none; Highbay never fills them in from
current state.

The download in step 5 runs with the user's proxy
settings, so its output is withheld, and Highbay decides whose failure it is
from what it can compare. A download reads only the module's `go.mod` and
`go.sum`. When they are those of the build's base, the author changed nothing
that explains the failure. When the author changed them, Highbay downloads the
base's own lists, read from the base commit: if those fail too,
downloading does not work where Highbay runs. Both cases make the check
`could_not_run`, with a step that names the settings to check on the machine
running Highbay. When the base's lists download and the author's do not,
the failure is the author's finding. The author cannot hide a defect of its
own lists behind this comparison, because the base's lists come from the
base commit, read through the project's repository, not from the copy. A
generation in step 4 that fails while loading the module's
dependencies is decided the same way.

The verdict replaces `reported`:

| Verdict | When | What is saved |
| --- | --- | --- |
| `accepted` | Every step passed. | The commit of the accepted tests and the time of the check. |
| `needs_changes` | A step failed for a cause the Tester can fix. | The findings, one problem per item, with no absolute path. |
| `could_not_run` | The check failed for a cause the Tester cannot fix. | The reason and the next step. When Highbay stopped the check itself, Build and the Tester's result show who acts next from the check's saved state. |

Findings name the first step that failed. The Tester's assignment and
`get_test_findings` show each finding's message; the names below only sort
the causes and are not shown:

| Finding | Cause |
| --- | --- |
| `working_copy` | The copy is not on `highbay/tests-<n>` or has a Git operation in progress, or the branch's tip does not descend from the build's base or holds another build's work. The finding states where the copy is and the goal: the test files on the build's branch, uncommitted. |
| `outside_module` | A file outside the test module differs from the build's base. At most 20 are named, and one more finding counts the rest. Each names the base commit, and each named file's finding says what the copy must hold: the file's version at that commit, or no such file. |
| `generation` | The required tests could not be generated, for example because the module's design does not compile or declares no suite or several. |
| `dependencies` | `go mod download` failed for the author's changed `go.mod` or `go.sum` while the base's own lists download, or no comparison could be made. |
| `build` | The test program does not compile (the compiler names a missing hook method), did not build within its limit, or the copy holds a `go.work` or `go.work.sum` file. |
| `listing` | `--describe` failed, did not finish within its limit, or did not print exactly one suite declaration. |
| `hidden_tag` | A declared scenario is tagged `holdout`. |
| `missing_scenario` | The program does not declare a required test. The finding names the scenario, its flow and its hook. |

An accepted copy is committed on `highbay/tests-<n>`, on the tip Highbay checked,
with the user's own Git identity, hooks disabled and no signature. Its
message is `Add the tests Highbay accepted for change <change_id>, report <r>`,
where `<r>` is the report's number. Only the
files that were built and listed are committed; an edit made after the check
stays in the copy as a change. When the branch already holds those files,
its commit is reused. Every read of an accepted verdict adds one fixed
sentence: "Highbay checked that these tests build into the generated test
program and declare every required scenario; it did not judge what they
assert." On a Tester-only build, an acceptance starts the verification of
`highbay/base-<n>-g0` itself, since no Builder will.

The verdict is saved only while the build still answers to the report that
was checked: the same change, revision, start and report number. A newer
report or a new build replaces it, and a dropped build takes no verdict:
nothing is saved then. The Tester reads the verdict on its next assignment read.
Highbay starts verification once the candidate is assembled and the tests are
ready. `get_build` counts the findings,
the Tester reads their text in its assignment, and the user reads them
with `get_test_findings`.

When the server stops during a judgment, nothing is saved and the build
stays `reported`. The next server does not run its checks: it no longer
holds the folders the report was made in, so it saves `could_not_run` and
keeps the report's coverage statements, or first waits for the owner to
confirm an earlier check stopped, as
[judging reports](REFERENCE.md#judging-reports) describes. A verdict that
could not be saved, or a build that could not be read at a start or before
a judgment, is tried again a minute later, up to three times in a row; then
the build waits for the next report or server start.

This is a separation of duties, not isolation. Every agent runs as the user
on one machine, so another program of the user's can move a branch or read
a file. The check makes sure the tests the Builders are judged by are the
tests Highbay checked and recorded.

## How verification chooses its tests

Once all slices pass and the tests are ready, Highbay starts verification
from the saved build target and its assembled commit. The project's
verification settings determine which tests run.

Before any run, and for both test sources, the server checks the change, the
build and the candidate, and refuses when one of these does not hold:

| Check | Refusal |
| --- | --- |
| The change is confirmed, and the revision is its agreed revision. | `conflict` |
| No other operation is using the calling Builder's working copy. | `conflict` |
| The change's build is the project's open build, not dropped, and of that revision. | `no_build` |
| Every slice is checked and assembled, and the candidate is the assembled commit. | `conflict` |
| The repository holds the candidate commit. | `conflict` |
| The candidate descends from the build's base without being that base, and holds no commit of another build's branch that the base lacks. | `build_branch_mismatch` |
| The candidate commits no `go.work` or `go.work.sum` file. | `conflict` |
| The candidate's authored design, including `docs/design/`, is the build's saved design source, and the candidate shares history with the project's commit. | `conflict` |
| Every design file at the candidate's merge base with the project's commit is a version the revision was made from. | `design_changed_outside` |
| Every contract file (`design/`, `services/*/design/`, `diagram/`, `diagram/design.json`, `gen/`) is byte for byte the current base commit's. | `conflict` |
| The candidate's `go.mod` and `go.sum` keep every design dependency at its agreed version; adding runtime libraries is allowed. | `conflict` |
| The import guard reports no finding against the base commit's `gen/highbay_imports.json`. | `conflict` |

Then one function, `testsChoice` in
[`verification_plan.go`](../internal/controlplane/verification_plan.go),
chooses the tests, for a run and for its [approval](#approval) alike, and
`verificationPlan` builds the run from that choice:

- With stored verification settings, every run uses the suite they name, at
  the commit they name. No Tester is used.
- Otherwise the build's tests must be accepted. The run builds the command
  packages named in the base commit's `gen/highbay_imports.json` from the
  candidate commit. It runs the [evaluator command](REFERENCE.md#system-test-module)
  from the accepted tests commit on `highbay/tests-<n>`.

Without stored verification settings, the choice and the plan refuse too:

| Refusal | Cause | Next step |
| --- | --- | --- |
| `tests_not_accepted` | The build's tests are `assigned`, `reported`, `needs_changes` or `could_not_run`. | The Tester reports or fixes its findings, Highbay continues checking a report, or the user takes the step named by the check. Studio verification starts automatically once the tests are accepted. |
| `no_test_layout` | A commit lacks the test layout or a service's command, the tests commit is not in the repository, or the project folder is in no Git repository. | The message names who acts: the Builder commits the layout, the Tester reports again so Highbay records its tests anew, or the user builds again or makes the folder a repository. |
| `conflict` | The candidate changes hand-written files of the test module or shares no history with the tests commit, or the project folder was replaced. | The Builder restores the test module's files and commits; for no shared history, the user builds the change again; for a replaced folder, the user stops and starts Highbay in the project folder. |

Each refusal says what Highbay found and who acts. The reference lists every
refusal of [`verify_change`](REFERENCE.md#verify_change) with its step.

The server starts the run in its own run directory and returns at once. Each
run records where its tests came from, as `test_source`: `evaluator` for the
stored settings' suite, or `written_tests` with the tests commit and the
notice "These tests were written by a separate agent on this machine and are
not isolated from the builder." A test program the Tester wrote runs with only `PATH`, a private
`TMPDIR` and `HIGHBAY_BUILD_TOOLS_DIR` (the account's folder of pinned tools),
and no model key; it and the service programs it starts run as
ordinary processes with the user's file and network access. A run keeps its
revision and its tests after the change is revised or the server restarts.

Each scenario runs against its own copy of the system. The generated topology
starts every service program, a fake for each external system the C4 model
calls, and the scenario's own dependencies. The run shares only native servers
among its scenarios, and only those the design needs: one Redis when the
system declares Pulse streams or pools, and one Temporal development server
when it declares Goa-AI agents. Each scenario receives its own namespace,
`sc-` followed by a random suffix, which prefixes its Pulse stream and pool
names and is registered with Temporal. For Temporal, the run starts the
pinned server that `highbay up -temporal` installed in the folder
`HIGHBAY_BUILD_TOOLS_DIR` names, or `temporal` on `PATH` when none is
installed. Highbay does not install Redis or Valkey: it looks for `redis-server`, then `valkey-server`, on `PATH` and
requires version 7 or later. When neither is on `PATH`, the run fails with
`resolve Pulse Redis: Pulse checks need redis-server or valkey-server 7 or
later`; when one is found but older than 7, the error names that program and
says its version must be 7 or later.

When a run of the assembled commit fails, Highbay reopens slices for repair,
using only the Builders' view of the report, in which each hidden scenario is
renamed `holdout-1`, `holdout-2` and so on. When every failed public scenario
traces, through its flow's Areas, calls and Pulse jobs, to some services, only
those slices reopen. Any other failure, including one of hidden scenarios
only, reopens every slice and wakes every Builder alike, so no Builder learns
which hidden scenario failed.

The change list says, for each change's latest run, whether it names the
agreed revision and the tests a run of that revision would use
(`inputs_current`): the accepted tests commit of the build of that revision,
or the suite the stored settings name. The reference gives the contract of
[`list_changes`](REFERENCE.md#list_changes).

A live target, a copy of the system that the server builds from a commit
and runs so a Builder can try prompt wording, takes its tests from the same
choice and passes the same candidate-versus-base checks. With stored
verification settings, the evaluator they name starts it, and it needs no
build. Otherwise the change's current revision must have a build with
accepted tests, and a model must be chosen: the server builds the service
programs from the candidate commit and starts the test program of the
accepted tests commit in its `--live` mode, so a Builder's own edits to the
test module never run. A live target of a system lists each service's
address and prompts, and a prompt draft names its service with
`service_key`. The reference gives the contract of
[`start_live_target`](REFERENCE.md#start_live_target).

## Approval

The user calls `approve_merge` for a passed run. Approval requires, as
verification does, the change's open build, not dropped and of the agreed
revision, every slice checked, and the run's candidate equal to the build's
current assembled commit; a candidate that a repair or a base advance
superseded is refused with `unprocessable`, and the Builder verifies the new
assembled commit. Approval takes its tests commit from the same choice as
verification: the stored settings' suite commit, or the commit of the tests
accepted for the revision. A run of other tests is refused, and the Builder
verifies again. Approval also checks again, with git, that the run's candidate
descends from the build's base and holds no other build's work; otherwise it
is refused with `build_branch_mismatch`, and the Builder verifies again. The
run itself must have been made for this build's start, base generation and
assembled commit. A
saved approval holds only while those same tests stay accepted for its
revision: a new report or a new build hides it until that commit is accepted
again. The approval names the assembled commit and the tests commit. Approval
needs no promotion settings; when a project stores them, approval also checks
the release binaries, as [`approve_merge`](REFERENCE.md#approve_merge)
describes.

## Merging, dropping and building again

A project has one open build. `get_build` reports how it stands with the
branch checked out in the project folder, as `taking.state`:

| State | Meaning |
| --- | --- |
| `building` | No verification of this build has passed yet, so there is nothing to merge. |
| `passed` | A verification of this build passed, and the user has not merged it. The state names the newest passed run's commits and their branches. |
| `merged` | The branch checked out in the project folder holds the commits of one passed run: the assembled commit and, for written tests, the tests'. Another change can be built. |
| `dropped` | The user dropped the build. Another change can be built. |

A run counts for the build when it passed for the build's revision and the
server accepted it at or after the build's start.

**Merging.** In Validate, **Review changes** prepares the exact integration
of the assembled commit and accepted written tests into the checked-out
branch. `approve_and_merge` takes the run and the prepared comparison. It
saves the approval as `approve_merge` does, then applies the reviewed result.
Once the approval is saved,
the merge runs on the server even if the browser disconnects. The merge
requires clean tracked files, checks the branch again before each Git write,
protects untracked files, and restores the branch when a step fails. When the
merge is refused, the approval stays saved. Retry with `merge_change`.
With stored verification settings the
tests are the evaluator's and are not merged. A user may also merge by hand:
the build reads `merged` once the branch holds the assembled commit and, for
the Tester's tests, the same run's tests commit: each as an ancestor, or
through a commit, such as a squash, that holds every file the commit changed
exactly as the commit has it. When the branch no longer holds the build's
base, because its history was rewritten, the `passed` state says so
(`base_in_branch` is `false`); to start from the branch as it is, the user
drops the build and builds the change again. The reference gives the contracts
of [`approve_and_merge`](REFERENCE.md#approve_and_merge) and
[`merge_change`](REFERENCE.md#merge_change).

**Dropping.** The user calls `drop_build` with the open build's change ID
and start time. Drop writes one record and changes no working copy, branch, draft or
file of the user's: the build's commits stay on its branches, and
`kept_branches` lists the build's branches, including its base commits and
slice branches, that hold a commit made after the build's base. A slice branch
still holds the Builder's work as they left it. Highbay also retains any
rechecked commit it recorded for that slice before the drop. From then on
Highbay builds nothing on that build, no role has work for it, and the
Builders' and the Tester's tools are refused with `no_build`. The Architect's
next `refresh_story` makes the draft again from the project folder, so edits
the Architect has not proposed are lost. A revision drafted before the drop is
not built: `get_build` reports `drafted_before_drop: true` and `add_to_build`
refuses it with `drafted_before_drop` until the Architect refreshes the Story,
revises the change from that refresh, and the user adopts the revision. The
reference gives the contract of [`drop_build`](REFERENCE.md#drop_build).

**Updating a build.** Adding agreements to the open build saves a successor
with the same build number. Each Builder joins the new base when it reads or
checks its assignment. Highbay preserves its working files and reports any
conflicting paths. The Tester carries its commits when it takes the next
assignment, then reports and gets its tests checked against the new design.
After a merge, compatible waiting agreements can enter the next build from the
new project commit.

**Who has work.** The Builder and Tester each read one argument-free
assignment tool. Highbay selects the open build and the work for their
authenticated session. An assignment read only opens the checkout when
the role can act. Highbay posts a Project channel notice for new work.

| Role | Has work on the open build |
| --- | --- |
| The Tester | The build uses a Tester and its tests need to be written, submitted, or repaired. |
| A Builder | Its slot has an active service slice or the current failed verification needs it to repair a slice. |

## Where the code lives

| Concern | Source |
| --- | --- |
| Story language | [`story/`](../story/README.md), finished flows in [`story/expr/expr.go`](../story/expr/expr.go), causal declarations in [`story/dsl/causal.go`](../story/dsl/causal.go) |
| The Architect's draft, design evaluation and adoption | [`draft.go`](../internal/controlplane/draft.go), [`update_draft.go`](../internal/controlplane/update_draft.go), [`story_refresh.go`](../internal/controlplane/story_refresh.go), [`designversion/draft.go`](../internal/designversion/draft.go), [`designeval/system_contract.go`](../internal/designeval/system_contract.go) (`EvaluateSystem`), [`designeval/studio_story.go`](../internal/designeval/studio_story.go) |
| The Agreement gate | [`studio_agreement.go`](../internal/controlplane/studio_agreement.go) |
| Naming and generating the required tests | [`designeval/story_names.go`](../internal/designeval/story_names.go) (`mapStoryFlows`, `StoryScenarios`), [`story_table.go`](../internal/designeval/story_table.go) (`StoryTests`), [`story_scenarios.go`](../internal/designeval/story_scenarios.go), [`suite_evaluation.go`](../internal/designeval/suite_evaluation.go) (`GenerateSuite`), [`c4_eval_topology.go`](../internal/designeval/c4_eval_topology.go), [`c4_suite_command.go`](../internal/designeval/c4_suite_command.go), [`test_layout.go`](../internal/designeval/test_layout.go) |
| Starting and updating a build target | [`build_target_add.go`](../internal/controlplane/build_target_add.go), [`build_target_setup.go`](../internal/controlplane/build_target_setup.go), [`build_target_carry.go`](../internal/controlplane/build_target_carry.go) |
| The working copies, their branches and joining a build | [`testwriter/copy.go`](../internal/testwriter/copy.go), [`testwriter/buildbranch.go`](../internal/testwriter/buildbranch.go), [`testwriter/join.go`](../internal/testwriter/join.go), [`workers.go`](../internal/controlplane/workers.go), [`studio_slices.go`](../internal/controlplane/studio_slices.go) |
| Slice checks, assembly and base advances | [`studio_slice_check.go`](../internal/controlplane/studio_slice_check.go), [`testwriter/slice.go`](../internal/testwriter/slice.go), [`studio_base_gen.go`](../internal/controlplane/studio_base_gen.go), [`importguard`](../internal/importguard/guard.go) |
| The check and the record | [`testwriter/check.go`](../internal/testwriter/check.go), [`testwriter/prepare.go`](../internal/testwriter/prepare.go), [`testwriter/git.go`](../internal/testwriter/git.go), [`testwriter/record.go`](../internal/testwriter/record.go) |
| Judging reports | [`report_check.go`](../internal/controlplane/report_check.go) |
| Choosing a run's tests and the candidate-versus-base gate | [`verification_plan.go`](../internal/controlplane/verification_plan.go), [`studio_verification_gate.go`](../internal/controlplane/studio_verification_gate.go), [`verify/program_env.go`](../internal/verify/program_env.go) |
| Running verification | [`verification.go`](../internal/controlplane/verification.go), [`verifyrun`](../internal/verifyrun/verifyrun.go), [`verify/suite/cluster_infrastructure.go`](../verify/suite/cluster_infrastructure.go) |
| Repair after a failed run | [`studio_repair_routing.go`](../internal/controlplane/studio_repair_routing.go), [`studio_repair_topology.go`](../internal/controlplane/studio_repair_topology.go) |
| Approval and merging | [`approval.go`](../internal/controlplane/approval.go), [`merge.go`](../internal/controlplane/merge.go) |
| Merged, dropped and who has work | [`taking.go`](../internal/controlplane/taking.go), [`drop_build.go`](../internal/controlplane/drop_build.go), [`builds.go`](../internal/controlplane/builds.go) |
