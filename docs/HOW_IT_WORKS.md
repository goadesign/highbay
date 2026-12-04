# How Highbay Works

**[← Back to README](../README.md)** · **[Golden Path Architecture →](ARCHITECTURE_PLAYBOOK.md)** · **[CLI & MCP Reference →](REFERENCE.md)**

This page follows one change through the Highbay Studio, from the first
conversation to the merge. For each step it says what you do and see, what
each agent does, and what the server records. The [reference](REFERENCE.md)
holds the exact contract of every command, operation and field.

A change involves you and four kinds of coding agent. The **Architect**,
which you talk to, drafts the design. The **Skeptic** reviews the design and
never edits it. One **Builder** for each affected service writes that
service's part of the build, its **slice**, and the **Tester** writes the
scenario tests. The project's Highbay server checks their work and keeps the
record of what you agreed to and approved.

The design is Go code in your repository. Its **Story** describes what the
system does as **flows**, each a path from what starts it to an outcome; the
rest of the design holds the services, their contracts, a C4 model and a
design doc. An open choice is a **Decision** pinned to a flow, and each of
the Skeptic's findings is a **review note**. The server keeps each change as
a **Change Card**: your request, the evaluated design, your answers and the
review. Each version of a card is a revision: the one you agree to is the
**agreed revision**, and one the Architect drafts afterwards waits as a
**proposed revision** until you adopt or decline it. A build starts from a
**base commit** that holds the agreed design and the code Highbay generates
from it. After the steps, [Who does what](#who-does-what) says what each
agent is trusted with and may call, and
[Words used on every step](#words-used-on-every-step) defines every term the
steps use.

## The journey at a glance

```mermaid
flowchart TD
    A["One-time setup: highbay up"] --> B["You open the Studio with highbay, or /highbay in a coding session"]
    B --> C["You describe the goal to the Architect"]
    C --> D["The Architect drafts flows, the C4 model, contracts and the design doc, and proposes a Change Card"]
    D --> E["The Skeptic reviews the complete draft"]
    D --> F["You read the design, answer Decisions and settle review notes"]
    E --> F
    F --> G["You press Agree & Build"]
    G --> H["The change joins the build queue; Highbay makes the build's base commit"]
    H --> I["One Builder per affected service, up to four, builds and checks its slice"]
    H --> J["The Tester writes one test per finished flow; Highbay checks and accepts them"]
    I --> K["Highbay assembles the candidate once every slice is checked"]
    K --> L["Highbay runs every service against the accepted tests"]
    J --> L
    L -->|"failed"| I
    L -->|"passed"| M["You press Approve & Merge… and merge into your branch"]
```

Tool descriptions and the server's terminal name these steps by checkpoint:

| Checkpoint | Step on this page |
| --- | --- |
| `CP1` | [Designing a change](#designing-a-change) |
| `CP2` | [Reading the design](#reading-the-design) |
| `CP3` | [Trying prompt wording on a live target](#trying-prompt-wording-on-a-live-target) |
| `CP4` | [Verifying the candidate](#verifying-the-candidate) |
| `CP5` | [Approving and merging](#approving-and-merging) |

<a id="starting-highbay-the-team-and-the-page"></a>

## Starting: `highbay`, the team and the Studio

After [installing Highbay](../README.md#install), run
[`highbay up`](REFERENCE.md#highbay-up) once. It checks dependencies, installs
missing companions with your consent, registers Highbay with your coding
agents, and starts Herdr Core and Chorus. With `-protobuf` or `-temporal`,
it instead installs only the named pinned tools and exits: `-protobuf`
installs the protobuf compiler and its Go plugins, which designs with gRPC
transports need, and `-temporal` installs the Temporal development server that
verification uses for Goa-AI agents. Add `-yes` to install without being
asked.

Highbay does not install Redis or Valkey. A design that uses Pulse streams or
worker pools needs `redis-server` or `valkey-server` version 7 or later on
your `PATH`. When neither is found, its verification fails with
"resolve Pulse Redis: Pulse checks need redis-server or valkey-server 7 or
later".

Run `highbay` in your project folder. It starts or attaches to the folder's
project server and opens the Studio. In a project with nothing designed yet,
the Studio asks one question, **What should this system do?**; write your goal
and press **Start designing**. Highbay posts your goal to the Architect,
starting it first when it is not running, with the coding agent the
conversation shows next to **Starts** (choose **Change** to pick another). In an empty folder, the Architect first
creates the project and its first commit with
[`init_project`](REFERENCE.md#init_project); the welcome view shows the
progress, for example **Setting up the project**, then **Drafting the design**
and **Checking the design**.

A new project starts as a system with one service, named after the last
element of its module path:

```text
<dir>/
  go.mod, go.sum, README.md, .gitignore
  design/design.go                 the root API
  design/stories/                  the Story: empty, or the worked example's flow
  diagram/model/model.go           the C4 model
  docs/design/index.md             the design doc's overview
  docs/design/<service>.md         the service's specification
  services/<service>/design/       the service's contract
  services/<service>/service.go    the hand-written service, with New
  services/<service>/cmd/<service>/main.go, gen/   generated
  eval/                            the test module, with its own go.mod
```

Its test module declares one scenario, which checks that the service starts
and listens. The worked example, which you get only by asking for it, is a
price-answering service with a helper agent and three scenarios.

If you already have a coding session in the project, invoke `/highbay`
(`$highbay` in Codex) with your request. Its first Highbay tool call starts
or connects to the project server and registers that session as the
Architect, which then opens the Studio for you. When Highbay can match the
session to a live Herdr Core terminal, you can also open its **Terminal** in
the Studio; an external IDE session keeps its terminal in the IDE.

After a reload, the browser keeps its session while the project server runs.
To reopen the Studio, run `highbay` again or ask the Architect to open it.
When a release is available, **Update & Restart** installs it and waits for
the server to return; the page then offers **Reload** and keeps what you have
not sent until you choose it. From a terminal,
[`highbay update -check`](REFERENCE.md#highbay-update) reports whether an
update is available.

For terminal operation and browser automation, `highbay --print-link` prints
a one-use link and its expiry as JSON instead of opening a browser, and
`highbay status --json` reads the server's status. The link expires two
minutes after it is printed. If you open a fresh link in a tab with unsent
words, send or discard them, then choose **Open link**. `highbay stop` stops
this folder's project server, and [`highbay down`](REFERENCE.md#highbay-down)
stops every running project server and the shared Chorus and Herdr Core
services; see [the `highbay` command](REFERENCE.md#highbay-and-highbay-stop).

### The Studio

The Studio fills the window. Without a change open it shows the design in
the repository, labeled **Design read from repository · Not yet checked**
until a verification checks it. With a change open, its parts are:

- **The Studio bar**, one row at the top:
  - a breadcrumb: the system's name, the open change's title, and a badge
    saying what you look at: **Proposal**, **Proposed revision**,
    **Building**, or **Checked · `<commit>`** once a verification passed.
    The change's title opens the **Changes** drawer, which starts with the
    change's details (below) above the list of every change. When the change
    is compared with an earlier design, the count of what it changes follows
    the title, for example **· 7 changes**;
  - the view tabs **Flows**, **System (C4)** and **Design Doc**, and
    **Split**, which shows Flows and System (C4) together;
  - one status line, for example **2 decisions left →** (outlined in amber,
    as the next thing to press), **Skeptic reviewing…**, **✓ Ready**,
    **Queued · #1**, **Building · 1 of 3 checked…** or **✓ Verified**;
  - one primary button, described in the table below;
  - **⋯**, with **Choose agent / model…** and **Support info…**.
- **The change's details**, at the top of the **Changes** drawer: the
  change's summary, under **Your request** for a first design or **This
  change** for a change to an earlier design, then **What you asked for**,
  **The Architect's note**, **Keeps working** and the examples the change is
  **Checked against**. When the change is compared with an earlier design
  (the commit it started from, or the revision agreed before a proposed
  one), **What it changes** says how many, for example **7 changes,
  compared with commit aaaaaaa.**, and lists each change, removed items
  included, with what it said **Before** and says **After** the change, the
  words that differ marked (for a document, the lines it takes out and puts
  in).
- **The stage** under the bar. The views mark the changes of the details
  **Added** or **Changed**: a flow's title, its steps and its Decisions,
  the diagram's elements and relationships, each
  service under **Services as a list**, the items of a contract sheet
  (methods, agents, agent tools, clients, event streams and job pools) and
  the documents of the Design Doc, which opens on the first document the
  change adds or changes. What a change removed is no longer drawn, so each
  view lists it on a **Removed** line instead. When a change leaves the
  steps of the flows as they were, Flows says, for example, **This change
  does not alter the flows. It makes 7 changes to the design.** on one line,
  with **See the 7 changes**, which opens these details at **What it
  changes**, and, when the change adds or changes something the diagram
  draws, **Show them on the diagram** (**See the change** and **Show it on
  the diagram** for one change). Notices about the build and the latest
  evaluation sit above the view you chose: an issue in the newest draft
  says the Architect must fix it before you can agree, and a step change
  you ask for on an agreed change says the Architect proposes it as a
  revision, which a notice then offers you to adopt: until then the build
  and its checks stay those of the agreed revision, and merging leaves your
  change out.
- **The Team rail** on the right. A button on its left edge hides it to a
  strip of the agents' initials and shows it again. At its top is the
  conversation with the Architect. While a build is open, **To:** also offers **Builder**, **Tester**
  and **Team**. Below it, each agent shows its state (**Starting**, **Working**, **Idle**,
  **Needs you**, **Stopped**, **Stopped with an error**, **Not started**, or
  **Status unavailable**), with a **Terminal** button when it has one. A
  Builder shows the service it builds, for example **Builder (intake)**. The
  line at the bottom says where the Skeptic's review stands, for example
  **Review in progress**; **Review finished · 2 review notes need your
  decision →** for notes no Decision addresses, which opens the first of
  them on **Flows**; **Review finished · 2 review notes are on open
  decisions →** when each waits inside the Decision that addresses it,
  which opens the first such Decision; **Review finished · 1 review note
  waits for the next proposed revision →** on an agreed change, for a note
  that landed after you agreed, which opens the panel's other review notes
  with that note in view; or **Review finished · nothing needs your
  decision**. On an agreed change, once the review leaves nothing for you,
  the line goes away.
- **The terminal drawer** under the stage, which shows the terminal of the
  agent you chose.

The primary button always names the one action that moves the work forward:

| Button | When it appears | What it does |
| --- | --- | --- |
| **Agree & Build** | On a proposal. Until the server reports that nothing blocks agreement, it stays in its place as a plain label, without border or fill, with the server's reason on hover. | Agrees to the change and queues its build. |
| **Agree without review** | On a proposal when the server reports that a Skeptic review still running is the only thing left. | Agrees and waives that running review. |
| **Queue build** | On an agreed change that is not in the build queue. | Adds it to the end of the queue. |
| **Resume builds** | On an agreed change waiting in a paused queue. | Resumes the queue. |
| **Ask Architect to refresh** | On an agreed change drafted before a build was stopped. | Asks the Architect to refresh the design and revise the change. |
| **Approve & Merge…** | When the build passed verification. | Opens **Verification evidence**, where you approve and merge. |
| **Merge…** | When your approval is recorded but its merge did not go through. | Opens **Verification evidence**, where you retry the merge. |

Below 1080 pixels of window width, the Studio shows one surface at a time,
with tabs **Design**, **Chat & team (N)** (the conversation with the
Architect above the team) and **Terminals**. There the change's line and
the notices above the view scroll away with it, so the view keeps the
screen. On a wide screen, Split
puts the two views side by side once the stage is at least 1200 pixels wide,
and stacks them otherwise; turning Split on collapses the Team rail when that
makes room for both. Choosing any view tab ends Split.

<a id="agreeing-on-a-change"></a>

## Designing a change

You send your request to the Architect, for example "When a paging alert
arrives, open an incident, find the likely cause, and propose a rollback."
The Architect writes the design, Highbay evaluates it, the Skeptic reviews
it, and you settle what only you can decide before agreeing.

### The Architect drafts the four parts

The Architect edits only its draft folder, `.highbay-draft`, never the
project's own files. It calls `update_draft` before each new change, and whenever
a design file changed in the project folder outside Highbay, to bring those
changes into the draft; files it cannot merge are listed for correction. It
then calls `refresh_story`, which returns at once and evaluates the draft on
the server, and reads the result with `get_story_refresh`. A system's design
has four connected parts:

| Part | Where in the draft | What it holds |
| --- | --- | --- |
| Flows and Decisions | `design/stories/` | The Story: actors, Areas, flows, Examples and Decisions. |
| The C4 model | `diagram/` | The system, its containers (one per service) and the relationships between them. |
| Contracts | `design/` and `services/<service>/design/` | Goa service contracts, Goa-AI agents and their tools, and Pulse streams and worker pools. |
| The design doc | `docs/design/` | An index, one specification per service (`docs/design/<service>.md`), and one record per decision, citing the design with references such as `@service:intake`. |

Highbay evaluates the four parts together and reports where they disagree,
as findings of these kinds; the notice above the views lists each one with
its file, line and message:

| Code | What it means |
| --- | --- |
| `compile_error` | The design does not compile |
| `unresolved_key` | A name the design uses is not declared |
| `missing_c4_edge` | A call has no relationship on the diagram |
| `option_mismatch` | An option's changes are not in the design |
| `missing_doc_anchor` | A document names something the design does not have |
| `missing_service_doc` | A service has no specification yet |

The Studio shows the design as it fills in. Flows appear first, while the
status line says **Drafting services…**; the services and the diagram follow,
then **Writing specs (2/3)…** until every service has its
specification. When the newest draft does not evaluate, the stage says
**You are looking at the previous design.** with the errors, and the status
line says **Architect is fixing 1 error…** while the Architect works.

### The Architect proposes the change

The Architect calls `propose_change` with your request, its summary, and the
evaluation it made. Highbay runs no model for this step: it saves what that
evaluation read as a Change Card in the project's private state folder, where
it waits for you, and the Studio opens it. The Architect can revise the card
at any time with `revise_change`. A revision restates the whole request as it
now stands, with a note saying what it changed and why.

### The Skeptic reviews

When a revision holds a complete draft (its evaluation reports no finding
that blocks agreement, and it has at least one finished flow), Highbay starts
the Skeptic, and the status line
says **Skeptic reviewing…** once nothing else blocks agreement. If Highbay
cannot start the Skeptic, it records that the review did not run, and
agreement does not wait for it. By default, when more than one coding agent
is installed, the Skeptic runs a different family of agent than the
Architect.

The Skeptic looks for missing failure modes, gaps at trust and service
boundaries, consequential actions without a person's approval, and unbounded
results, and records each finding against a key of the design, such as a
step or a service. A note that **needs your decision** appears in the
**Needs your decision** panel under the flow: inside the Decision that
addresses it, whose row carries a quiet **Review note** mark, or, when none
does, as a row of its own, with a **Review note** mark on the step it is
about. The panel lists the other notes under **Notes that need nothing from
you**, where a note the Skeptic only records says **Noted by the
Skeptic**. When the Architect revises the change, notes carry
over to the new revision, and a note whose target changed says
**the design changed since the review**; when nothing else settles it, it
reads **Not needed for agreement**. On an agreed change, a note that
landed after you agreed and that nothing settled is listed under **Other
review notes** as **Waits for the next proposed revision**. Inside the
Decision that addresses it, a note that was dismissed, or whose target
changed, says so under the Skeptic's words, for example **Dismissed:
Already handled by the responder procedure.**

Once the Skeptic finishes, any undecided review note without a linked
Decision goes to the Architect. The Architect can add a Decision to the
reviewed design and tell you where to answer it. If the note calls for a
change to the design, the Architect asks you first.

### Decisions

A Decision appears as a row of the **Needs your decision** panel under its
flow, and as a mark on the step it is about, **Decision needed** until it is
settled and **Decided** after. The row or the mark opens it in the panel,
with its place among the items that await you, for example **2 of 8**,
**Previous** and **Next** through those items, and **← All** back to the
list; once the server takes your answer, the panel moves on to the next
item that awaits you, unless you moved to another item or closed the panel
while the answer was being sent, in which case it stays where you are.
While it is open, Flows shows the step it is about, ringed in amber and
brought into view. It names the
step it is about, for example "About the step “Deploy controller rolls back
suspect canary after responder confirmation”.", with **Show the step**,
which brings that step into view. It shows the
Architect's view, the Skeptic's view when a note raised it, and each option
with the change it makes to the system, such as "Adds a call from …", or
**Changes nothing in the structure of the system.** An option whose changes
the Architect has not added to the design yet is marked **Not in the design
yet**. Pointing at an option, or
moving the keyboard to it, previews its change on the System (C4) diagram;
**Show on the diagram** keeps the preview. **Something else** takes your own
answer in your words.

While Decisions await you, the status line says so, for example
**2 decisions left →**; pressing it opens the first one in the panel. When only
review notes wait, it says **1 review note to decide →**, and with both,
**3 left to decide →**. While a change you asked for on a step is not in the
design yet, a status that would invite you to agree or merge reads
**Waiting for the Architect (1 step)** instead, and the button that would
agree or merge is no longer highlighted and reads, for example,
**Agree & Build…**: pressing it first asks you to confirm. When you
press **Answer**, the page sends your answer with the revision you saw
(`answer_decision`):

| Your answer | What happens | What the Decision says |
| --- | --- | --- |
| An option that changes nothing in the structure of the system (the Architect marks the option its draft already implements this way) | It is recorded as confirmed at once. | **Decided** |
| Another option, or your own words | Highbay messages the Architect, which updates the draft and revises the change. For an option, Highbay checks on that revision that the design made the option's declared changes, and reports a mismatch as `option_mismatch`. | **The Architect is updating the design for it.** |
| An option the Architect has not drawn yet | Highbay messages the Architect to model it. Once the Architect draws it, the options have changed and the Decision asks you to choose again, unless the drawn option changes nothing, which confirms it. | **It is saved and not confirmed yet.** |
| Any answer, after the options changed since the revision you saw | It is recorded for you to give again. | **The options changed since you answered. Choose again.** |
| A confirmed answer that an edit to the design undid, or that a Decision without a settled answer replaced | It needs your confirmation again. | **The design changed since you answered. Confirm it or choose again.** |

An answer that a later Decision replaced stays settled while that Decision is
settled: it shows **Decided** and **Replaced by:** the later question.

Decisions are answered on a proposal. Once a revision is agreed, changing an
answer needs a new proposed revision from the Architect.

### Dismissing a review note

When a note that needs a decision has no Decision that settles it, open it
from its row in the **Needs your decision** panel or from its **Review
note** mark on the step, choose **Dismiss with reason**, answer
**Why does this note not need a decision?**, and press **Dismiss the note**.
The reason is saved on the Change Card (`dismiss_skeptic_finding`) and shown
with the note. When the note does apply, press **Ask the Architect** on the
note instead: the Studio sends the note to the Architect,
which settles it with a Decision for you to answer, and the button then
reads **Sent to the Architect**.

A note that an open Decision addresses is dismissed the same way from that
Decision, while it still blocks agreement on a proposal: **Dismiss with
reason** sits under the Skeptic's words. The Decision stays open on screen,
since it still needs an answer, and then shows **Dismissed:** with your
reason where the button was.

### A short example

The following design comes from the
[Incidents example](../examples/incidents/README.md), a three-service
incident system. The final step of its flow waits for a person and carries a
Decision; the flow declares one Example.

```go
Reaction("execute_rollback", "Deploy controller rolls back suspect canary after responder confirmation", func() {
    When("agent_triages")
    InArea("autonomous_mitigation")
    RequiresConfirmation()
    Calls("commander", "confirm_mitigation")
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

Example("sev1_checkout_canary", "Sev-1 checkout 5xx spike after canary v2.14.0", func() {
    Input(`POST /webhooks/alerts {"service_slug":"checkout","severity":"sev1","symptom":"5xx rate 14.2%"}`)
    StepValue("bundle_published", `suspect_release="v2.14.0-canary", error_rate_pct=14.2`)
    Expect(`Canary v2.14.0-canary rolled back after on-call confirmation; mitigation.completed published`)
    Kind("deterministic")
})
```

In the Studio, the step shows **Needs approval** and **Outcome**, and the
Decision offers both options. The first changes nothing in the structure of
the system, so choosing it settles the Decision at once. A Skeptic note with
the ID `finding_01`, which the Decision names with `AddressesFinding`, is
settled with it. The second option would change the `commander` service;
focusing it previews that change on the diagram, and choosing it asks the
Architect to make it.

### Agreeing

You agree on the proposal itself. The server decides whether you can agree,
and the Studio bar shows what it reports: the status line, and the primary
button with the server's reason while it waits. Highbay refuses
agreement while any of these holds:

1. A Decision on a finished flow has no settled answer. An answer is settled
   when it is confirmed, or when a later Decision that is itself settled
   replaced it. It is not settled while it waits for the Architect, names an
   option not drawn yet, or must be given again because the options changed
   or an edit to the design undid it.
2. A review note that needs a decision is neither dismissed with a reason nor
   settled by a Decision. A note whose target changed since the review does
   not block.
3. The latest evaluation failed, has not run, or is still running.
4. The evaluation reported a finding. The only exception is a name the design
   does not declare (`unresolved_key`) or a call with no relationship on the
   diagram (`missing_c4_edge`) inside a flow that is not finished yet.
5. A service has no specification in `docs/design/<service>.md`.
6. The design declares no service contract or no finished flow. When the
   system already had a design, the change must also change something: a
   finished flow, an Example on one, or a service. Each service it changes
   must be exercised by a new or changed finished flow, or by a new or changed
   Example on a finished flow that touches that service.
7. The Skeptic's review has not finished. A review Highbay could not start
   does not block.

When the Skeptic's review is the only thing left, the button becomes
**Agree without review**. Pressing it records the review as waived; it never
waives a review note that has already landed. Notes from a review that
finishes after you agreed leave the agreed revision as it is and carry over
to the next proposed revision.

Pressing **Agree & Build** (`confirm_intent`) marks the card confirmed,
records you as the one who confirmed it, saves the Decision answers, review
notes and review status with it, and computes its `request_revision`, the
digest that names this exact version of the card: the agreed revision. It also adds the change to the end of the build queue.
Highbay cannot tell whether the design is complete or correct; you decide
that when you agree.

<a id="previewing-the-architecture"></a>

## Reading the design

The three views show one design from three sides, for the change on screen
or for the design in the repository. A view keeps its place, such as the
chosen flow or a zoomed diagram, while you look at another.

### Flows

**Flows** shows one flow at a time; **Flow** picks another when the design
has several. Steps are laid out in the order they happen, in lanes named
after their Area, inside a band for each service, from the band of the
flow's first step down, whatever order the design lists its services in; a
step with no Area, or whose Area no service hosts, sits in a band named
**No service yet**, at the top. Each
step says its kind, **Trigger**,
**What happens** or **Reaction**, and may carry **Needs approval**,
**Outcome**, **Decision needed** or **Decided**. A card shows up to three
lines of what happens and three of who runs it and the contracts it uses,
such as "Agent incident-commander · Calls correlator.get_correlation,
intake.read_error_spans"; pointing at it shows the whole text. When the flow is wider than its pane,
**Later steps →** and **← Earlier steps**, beside **▶ Step through** above
the canvas, scroll it sideways, and **Whole flow** zooms it out to show
every step at once (**Actual size** brings it back). Below 600 pixels of view width, the steps are a plain list.
The **Needs your decision** panel sits under the flow and keeps its place
while the canvas scrolls; where the stage scrolls as one, as on a phone, it
follows the steps, and a line above them, **Answer the next decision ↓**
(**Decide the next review note ↓** when only review notes wait), opens the
first item that awaits you.

**▶ Step through** walks the flow with one of its Examples, chosen under
**Example**. **Back**, **Next** and the slider move through the moments, for
example **Moment 3 of 7**, marking the steps that happened, are happening and
are to come. For each step happening, it shows the contract it uses and the
Example's value, and the System (C4) view highlights the services and calls
involved. Its controls stay above the canvas, and where the stage scrolls
as one they stay at the top of the view while the steps scroll under them
(on a phone, the row of **Back** and **Next**). A flow without an Example says
**This flow has no example to step through yet.**

Each step's **⋯** asks the Architect for a change: **Add a step after**,
**Reword**, **Delete**, **Move to another area**,
**Give its area its own service**, or **Ask the Architect**, then
**Send to the Architect**. Moving a step to an Area in another service warns,
for example, "Crosses intake → correlator · the two services need a contract
for it." The Studio does not edit the design: the step shows
**Pending Architect update…** until the Architect's revision changes its flow.

### System (C4)

**System (C4)** draws the C4 model the design declares. **View** picks among
the views the model declares, such as a context, containers or deployment
view. A view opens at a size you can read; when it is larger than the pane,
it opens at its top and you scroll or drag to see the rest. On a phone,
beside the flow in Split, and when the change marks what a view draws, the
view opens whole, however small, so that you see the whole system and every
mark; zoom in from there. **Zoom in**,
**Zoom out** and **Show the whole diagram**, at the diagram's bottom right,
or the `+`, `-` and `0` keys change the zoom. Drag elements to arrange a view; the Studio saves the arrangement on
the Change Card, or, for the design in the repository, on the server until
you choose **Write layout to diagram/layout.json**, which writes it into the
project folder when it has no uncommitted tracked changes. **Reset layout**
discards the view's saved positions and lays it out automatically, and
**Export SVG** downloads the view.

Selecting a service, on the diagram or under **Services as a list**, opens
its contract: the state it **Owns**, its **Areas**, **Methods**, **Agents**
and **Agent tools** (marked **Bounded result** or
**Waits for a person's approval**), **Events**, **Jobs**, and the
**Clients it uses**. A service without its written specification shows
**Specification pending**. A relationship shows what carries it and the
**Clients used for it**. **Ask the Architect about** the selection sends your
question to the conversation.

While you point at a Decision's option, the diagram shows its change:
"Showing "…" on the diagram: dashed is proposed." During a build, each
service carries where its slice stands: **Queued**, **Building**,
**Builder needs you**, **Checked**, or a count of findings.

### Design Doc

**Design Doc** shows the documents in `docs/design/`, grouped as
**Overview**, **Services**, **Decisions** and **Other documents**, and the
design's source files under **Design source (read-only)**. A specification
not written yet is listed as **(being written)**. Each reference such as
`@service:intake`, `@method:intake.ingest_alert` or
`@flow:auto_triage_and_rollback` is a chip; when what it names is shown in
System (C4) or Flows, pressing the chip opens it there.

The Architect, the Skeptic and the Builders read the same design with
`get_studio_snapshot`. They read a saved revision's containers, tool
contracts and guardrails with `preview_architecture`, which reports what the design declares and does not
compare it with your request. Outside a change,
`highbay preview -dir <module>` prints, as JSON, what a design module
declares: its containers (the services, agents and toolsets, and the C4
model's people, systems and containers) and the relationships between them,
each agent's run limits and tools, and each flow's steps and whether the flow
is finished. It does not report Areas, Decisions, the design doc, or the
findings of the evaluation; the Studio shows those.

## Building

Agreeing adds the change to the build queue. Highbay builds one change at a
time: when no build is open and the queue is not paused, it starts the first
queued change at its agreed revision. The status line says where the change
waits, for example **Queued · #2** or **Builds paused · #1 in queue**.

The open change's title in the bar (**Changes** when no change is open)
opens the **Changes** drawer, which lists the changes under the open
change's details: **Being built** (or **Passed · ready to merge**, or **Passed · earlier revision** when you have
since adopted a newer revision), **Queued to build**, **Waiting for your
agreement**, and **Agreed · not queued**. There you can open any change, ask
the Architect for a **+ New change**, move queued changes with **↑** and
**↓**, **Take out** a change, **Queue build** an agreed one, and
**Pause the queue** or **Resume the queue**. Pausing stops automatic starts;
a build under way keeps going. **Stop build…** explains what stopping does,
then **Stop the build** stops it (`drop_build`).

You can choose which installed coding agent and model each role runs from
**⋯** → **Choose agent / model…**. By default, when more than one family of
coding agent is installed, the Tester runs a different family than the
Builders. Building always uses the agreed revision, including while a
proposed revision waits. The reference gives the exact contract of
[builds and assignments](REFERENCE.md#builds-and-assignments).

### What a build adds

1. **The server checks first.** It refuses the start, and saves nothing,
   for example when another change's build is still open (`previous_change_open`), when
   the agreed revision was drafted before a build was stopped
   (`drafted_before_drop`), when a design file at the project's commit was
   changed outside Highbay (`design_changed_outside`), when the project has
   no Git commit or Git identity, when it has neither Highbay's test module
   (`eval/`) nor stored verification settings (`no_test_layout`), or when
   nothing changed: "No service contracts, specifications, flows, or examples
   changed from the base commit; revise the Change Card before starting a
   build." Each refusal says what is missing and the step to take; the
   reference lists them under [`start_build`](REFERENCE.md#start_build).
2. **It finds the affected services** by comparing the agreed design with
   the design at the project commit the build starts from: the current one,
   or, when you restart the change's open build, the one that build started
   from.
3. **It makes the build's base commit**, `highbay/base-<n>-g0`, on top of
   that project commit. The base commit holds the agreed design and `go.mod`,
   the code Highbay generates from them, and a starter
   `services/<service>/service.go` for each service that has no hand-written
   Go file yet. Everything else comes from that commit unchanged,
   including the committed test module files under `eval/`.
4. **It decides how many Builders work**: none when only flows or Examples
   changed (a Tester-only build), one when one or two services are affected,
   working through them in turn, and one per service, up to four, when three
   or more are affected. A service beyond the fourth waits for the first
   Builder that finishes.
5. **It saves the build**, with its number `n`, its base commit, the agreed
   revision, and a slice for each affected service. It then makes the
   branches and any missing working copies at the
   base commit, registers the Builders and the Tester in them, and starts the
   agents that are not running.

The work belongs to the server and continues if you close the page. When the
build was saved but its working copies or agents were not, the Studio says
**The build setup needs a retry.** and offers **Retry build setup**; when its
agents stopped, it offers **Start the agents**. While a build runs, the stage
says how far it is, for example "1 of 3 services built and checked", and
names any service whose Builder needs you or whose slice came back with
findings. Once the build passed it says "Verified: the services passed the
accepted tests, run together" ("the project's stored verification tests"
with stored verification settings, and "the service passed" for a design of
one service); once the result is approved and not merged
yet (an approval recorded without merging, or a merge a Git check refused),
it says who approved it, for example "Verified and approved by
you@example.com · not merged into main yet", and **Merge…** merges it.

With stored verification settings, the build uses the evaluator those
settings name and starts no Tester, and a change that touches only flows or
Examples is refused: "Only Flows or Examples changed and this project uses
operator-stored verification tests, so no worker has changes to build." See
[`highbay verification`](REFERENCE.md#highbay-verification-and-highbay-promotion).

### What appears in the project folder

| What | Where | Why |
| --- | --- | --- |
| The Architect's draft | `.highbay-draft/` | Where the Architect writes the design before you agree. |
| A Builder's working copy | `.highbay-build/` for a build with one Builder, `.highbay-build-1/` to `.highbay-build-4/` for parallel Builders | A linked Git working copy (`git worktree`) where a Builder writes and commits its slices. |
| The Tester's working copy | `.highbay-tests/` | A linked Git working copy where the Tester writes its tests. |
| The base commit | `highbay/base-<n>-g<k>` | The agreed design and generated code for build `n`. Highbay never moves it; a new generation `k` gets a new branch. |
| A slice branch | `highbay/build-<n>-<service>` | Where a Builder commits one service's work. |
| The candidate branch | `highbay/build-<n>` | The candidate Highbay assembles from the checked slices. In a Tester-only build it points at the base commit. |
| The tests branch | `highbay/tests-<n>` | Where Highbay commits the tests it accepted. |
| Lines in the repository's local exclude file | `# Highbay's working copies.`, `.highbay-build/`, `.highbay-tests/` and each numbered Builder folder in use, in `.git/info/exclude` | Keeps the working copies out of `git status`. No tracked file of the project changes. |

When a worker first reads its assignment for a new build, Highbay puts its
copy on the build's branch. Uncommitted work left on an earlier build branch
is first committed there with the message
`Left uncommitted when change <id> started`; uncommitted work on any other
branch, or a Git operation in progress, refuses the read with
`copy_off_branch`.

### A Builder's slice

A Builder reads its assignment with `get_builder_assignment`, which names the
service (`service_key`), the slice branch it works on (`slice_branch`), and
the base generation it builds on. On that branch it:

1. **Writes only hand-written files under `services/<service>/`.** It never
   edits `services/<service>/design/`, `services/<service>/cmd/<service>/main.go`,
   the generated client packages, or any `*_gen.go` file. The design is the
   one you agreed to: when it must change, the Builder asks the Architect to
   propose a revision for you to adopt.
2. **Commits, then calls [`check_project`](REFERENCE.md#check_project).**
   Highbay runs the slice's tests in Linux containers without network access,
   checks that every changed file belongs to the service, and runs an import
   check: each service must stay inside the boundaries the design declares,
   for example reaching another service only through a client package with a
   declared C4 relationship. A check that passes on a clean, committed slice
   marks the slice checked; a check that started with uncommitted files passes
   without marking it, and asks the Builder to commit and check again.
3. **Takes the next slice.** When a Builder's slice is checked and another
   affected service is still waiting, Highbay assigns that one to the same
   Builder.
4. **Updates dependencies through Highbay.** When a slice needs a new Go
   module, the Builder calls
   [`update_dependencies`](REFERENCE.md#update_dependencies) on a clean,
   committed tree. Highbay adds the requirement and its checksums, checks them
   against the agreed design, and records them in the next base commit,
   `highbay/base-<n>-g<k+1>`; it moves the checked slices onto that base and
   checks them again.

When every slice is checked, Highbay assembles the candidate on
`highbay/build-<n>` from the checked slice commits, and the assignment's
`assembled_commit` names it. The first Builder then asks Highbay to verify
that commit.

<a id="the-test-writer-writes-the-tests"></a>

### The Tester writes the tests

The Tester reads its assignment with `get_test_writer_assignment`: its
working folder, the design and Story as agreed, and one required test per
finished flow, with the IDs of the Examples declared on that flow. Draft flows
require none. It may not read the change itself, so the assignment is how its
tests learn what you agreed.

The Tester writes the tests inside the test module, `eval/` in its working
copy, and changes nothing outside it. Highbay writes
`eval/design/story_tests.go`, which declares the required tests, and the
generated code under `eval/gen/` when the Tester first reads a new assignment
and again at each report; the Tester leaves those files as they are. It
checks its work with `GOWORK=off go build ./...` in `eval/`, which fails
naming any required method not yet written, and never builds or starts the
system itself: Highbay's verification does. Then it calls
`report_tests_finished`, with statements of which Examples each scenario
covers. Highbay checks only that the statements name real scenarios,
Examples and answers; it does not judge whether they are true.

After changing the test module's design, the Tester reports again, or first
runs `highbay gen -dir eval` in its working copy, which generates the same
files from the system the module belongs to.

### Highbay checks the tests

Highbay, not the Tester, decides whether the tests count. Right after each
report, the server checks the Tester's working copy without trusting its
author (the reference gives the check's limits under
[judging reports](REFERENCE.md#judging-reports)):

1. It checks that `.highbay-tests` is on `highbay/tests-<n>` with no Git
   operation in progress, and that no changed file lies outside the test
   module. It refuses a `go.work` or `go.work.sum` file.
2. It writes the required tests again from the Story saved with the build, so
   the Tester cannot change what is required, and generates the test module
   against the contract files of the build's base commit.
3. It builds the generated test program against a copy of the project that
   holds no service implementation. A compiler error, such as a missing
   method, is a finding.
4. It lists the scenarios the program declares. A missing required scenario
   is a finding, and so is a scenario tagged `holdout`, the tag that hides a
   scenario (see [hidden scenarios](#verifying-the-candidate)).

The build and the listing run as ordinary processes with your file and
network access. Building has a 10-minute limit, listing a 60-second limit,
and the whole check a 15-minute limit. The stage shows where the tests stand:

| What the stage says | What happened | Who acts |
| --- | --- | --- |
| The Tester's tests have N findings | Highbay found problems. **What the check of the Tester's tests found** lists them. | The Tester reads them in its assignment, fixes them and reports again. |
| The Tester's tests are accepted | Highbay committed exactly the checked files on `highbay/tests-<n>` with the message `Add the tests Highbay accepted for change <id>, report <n>`. | The first Builder verifies once the candidate is assembled. In a Tester-only build, Highbay starts the verification itself. |
| The Tester's tests could not be checked: … | The check stopped for a cause the Tester cannot fix, such as its time limit, Git trouble, or dependencies that cannot be downloaded. | You take the step the reason names. |

An acceptance always carries the same sentence, under
**What accepting the tests checked**: "Highbay checked that these tests build
into the generated test program and declare every required scenario; it did
not judge what they assert." Whether the tests check the right things is
still yours to judge.

## Trying prompt wording on a live target

When the system calls an AI model, a Builder can try prompt wording before
committing it. It calls [`start_live_target`](REFERENCE.md#start_live_target)
with the change and a commit. Highbay runs the same contract checks as for
verification, builds the commit, and starts each service of the system as the
live target. Highbay never changes prompts in a system you started or
deployed. The current revision needs a build with accepted tests, and you
choose a model first; with stored verification settings, the operator's
evaluator starts the target instead.

The Builder then calls [`draft_override`](REFERENCE.md#draft_override). A
prompt template change (`target_kind: "prompt_template"`) goes to the running
service in memory, without rebuilding, and names the service with
`service_key` when several services serve prompts. A change to a compiled
business rule (`target_kind: "compiled_rule"`) changes nothing and returns
`requires_rebuild: true`, so a hard rule never moves into prompt text. A
draft lasts as long as the live target: to keep wording, the Builder edits it
into the prompt's source and commits it.

You cannot start the live target from the Studio; the Builder does. During a
build, **Try it live** opens a drawer with:

- **Live target**: whether it runs, each service with its address and
  prompts, the **Prompt versions in use** (never their text),
  **Stop the live target**, and, when none runs,
  **Ask the Builder to start it**.
- **Try a prompt draft**: what the Builder should try, with **Service** to
  choose one when several run, then **Ask the Builder to try it**.
- **Model**: the model live targets started afterwards use, either
  **A provider** (**Anthropic** or **OpenAI** and a **Model name**) or
  **A model gateway** (**Gateway address (host:port)**), saved with
  **Use this model**.

The live target and its test program run as ordinary processes with your file
and network access. The Tester's accepted program receives no provider
settings: with a direct provider, Highbay serves the chosen model to it
through a gateway on this machine. That gateway has no authentication: while
the target runs, any local process can use it, without receiving the key. See
[model provider settings](REFERENCE.md#model-provider-settings) and the
[live target prompt contract](REFERENCE.md#live-target-prompt-contract).

<a id="verifying-the-builders-commit"></a>

## Verifying the candidate

The Builder calls [`verify_change`](REFERENCE.md#verify_change) with the
change, its revision and the assembled commit. Before any program runs,
Highbay checks the candidate against the build's base commit, and refuses it
when:

- it holds a committed `go.work` or `go.work.sum` file;
- its design (`design/`, `services/<service>/design/`, `diagram/` and
  `docs/design/`) differs from the agreed design, or its generated contract
  files differ from the base commit's;
- its design dependencies moved to other versions;
- the import check finds a service crossing the boundaries the design
  declares;
- without stored verification settings, the build's tests are not accepted.

The reference lists every refusal under
[`verify_change`](REFERENCE.md#verify_change). Only a run of the assembled
candidate, at the build's current base commit, counts for the change.

An accepted call returns a run ID at once. The run happens in its own
**run directory**: a folder the server keeps outside the project, holding the
run's request, its result and its logs. The run continues when the Builder
disconnects or the server restarts. It builds every service from the
candidate commit, builds the accepted tests' program, and runs it. Each
scenario starts the candidate's services on their own sockets. The run
starts one Redis server when the design uses Pulse, and one Temporal
development server when it declares Goa-AI agents; each scenario gets its own
namespace in them, and the run stops them when it ends. The Tester's program
starts with only `PATH`, Highbay's tools folder (where
`highbay up -temporal` installs the Temporal server the run uses before one
on `PATH`), and a temporary folder in its environment: no model key and
nothing else of yours. A test of
an agent plans with a scripted model kept in the test module.

The server returns only the builder view of a report, to you and to the
agents alike. An evaluator named in stored verification settings can declare
**hidden scenarios**: scenarios tagged `holdout`, whose names, checks and
logs never appear in what the server returns; the builder view shows only an
anonymous outcome such as `holdout-1`. The services run with your file
access, so while a run executes they could read the evaluator's files on this
machine. The Tester's tests cannot be hidden, because Highbay's check refuses
the tag.

When a run fails, the next assignment read reopens the slices whose services
own the failures, keeping their commits, and Highbay asks those Builders to
repair them. It decides from the builder view of the report and the design's
flows and service relationships alone. A run where only hidden scenarios
failed, or a failure it cannot attribute to a service, reopens every slice
and wakes every Builder the same way. The Builders then
check their slices again, Highbay assembles a new candidate, and the run
repeats.

Every run records where its tests came from. For tests the Tester wrote, the
result carries this notice: "These tests were written by a separate agent on
this machine and are not isolated from the builder." Outside the journey,
[`highbay verify`](REFERENCE.md#highbay-verify) runs one verification from
the command line.

## Approving and merging

Only you approve and merge. When the build passes, the status line says
**✓ Verified** and the primary button becomes **Approve & Merge…**. It opens
**Verification evidence**, which lists every run of the change and shows the
selected run's scenarios and checks, and **What was verified**: the
**Candidate commit**, the **Tests** with the notice above, the
**Report digest**, and the stories and required tests of the build it
checked. When promotion settings are stored with `highbay promotion set`, it
also shows **Binaries**, the folder of the binaries the run built. A failed
run offers **Ask the Architect to fix it**, which sends the Architect the
run's ID and how many required scenarios did not pass, or that the test
suite itself failed. Passing declared tests does not establish behavior
those tests do not express.

**Approve and merge into `<branch>`** (`approve_and_merge`) checks the report
again from its evidence, records your approval on the Change Card (binding the
candidate commit, the tests' commit and the report digest), and merges the
candidate and the accepted tests into the branch checked out in your project
folder. Highbay then commits the Change Card's diagram arrangements into
`diagram/layout.json` on the same branch. When the agreed change or its tests
changed since the run, the sheet offers no approval and says "The agreed
change or its tests changed since this run: verify the build again." If a
local Git check refuses the merge after your approval is saved, for example
because of uncommitted tracked changes, the approval stays recorded, the
status line says **✓ Approved · not merged yet**, and **Merge…** retries it
once you resolve the cause; see [`merge_change`](REFERENCE.md#merge_change).

Approval needs no settings. A project can store promotion settings with
`highbay promotion set <file>`: a release folder, where your own release step
publishes the built binaries for each commit, and the binaries' names. Approval
then also checks that the files in the release folder are the binaries the run
built, and the approval records each one's SHA-256 digest under
**Service binaries (SHA-256)**. A missing or different binary refuses approval
with the step to take. See
[`highbay promotion`](REFERENCE.md#highbay-verification-and-highbay-promotion)
and [`approve_merge`](REFERENCE.md#approve_merge).

Once the merge lands, the status line says **✓ Merged**. Highbay stops that
build's Builders and Tester, leaves the Architect in place, and, unless the
queue is paused, starts the next queued change. Before drafting a later
change, the Architect calls `update_draft` and `refresh_story`, so its draft
brings in what was merged.

## When an agent needs you

The Team rail marks an agent that needs you with **Needs you**. Its
**Terminal** button opens the terminal drawer on that agent; for a terminal
Highbay started, the drawer says **Waiting for your input** so you can click
inside and answer. A terminal you started outside Highbay and attached opens
**View only**: answer in the window where you started that agent. An attached
agent without a Herdr Core terminal takes input in the coding client where it
started.

The server uses Chorus to tell workers about unread assignments. The Team
rail shows each agent's observed state, and **Status unavailable** when it
cannot be observed. See [team supervision](REFERENCE.md#team-supervision).

## Going back

Any step can be taken again on the same Change Card. The server always says
which revision a build, a run or an approval belongs to.

| What happens | What stays valid | What must be redone |
| --- | --- | --- |
| The Architect revises an agreed change | The agreed revision stays in force with its answers, build, runs and approval. A banner says the Architect proposed a revision; **Review the revision** shows it, badged **Proposed revision**. | Nothing until you decide. |
| You decline the proposed revision (**Decline it**) | Everything, exactly as it was. | Nothing. |
| You adopt it (**Adopt it**, offered once its agreement is ready, including the Skeptic's review; **Back to the build** returns to the agreed revision) | Earlier runs stay readable for their revision. | The adopted revision has a new `request_revision`, no approval, and a place in the build queue. A build of the earlier revision that is still open holds the queue, and Highbay can no longer approve or merge it: the **Changes** drawer shows it as **Passed · earlier revision** once it passed. The change offers **Build the adopted revision…**; after **Build the adopted revision**, a new build of the adopted revision replaces the earlier one, whose branches stay in the repository. |
| The options of a Decision change after you answered, or an edit to the design undoes what an answer settled | Your other answers, and an answer a later settled Decision replaced. | Give that answer again before agreeing. |
| The Architect revises a proposal the Skeptic reviewed | Review notes carry over; a note whose target changed is marked **the design changed since the review** and no longer blocks. | When the revision changes service boundaries, approval rules or the structure of a flow, the Skeptic reviews again. |
| You restart a build while it runs or after it passed (**Restart build…**, then **Restart build**) | The agreed revision. The earlier build's branches stay in the repository. | A new build number and a new base commit made on the same project commit the build started from. New slice and tests branches start at that base, so the Builders and the Tester start over, and the tests are checked and accepted again before verification. |
| A change's build is merged | What you merged. | Nothing: the branch holds the agreed design, so the Studio offers no way to build the same revision again. The next step is a revision of the change or another change. |
| You stop a build (**Stop build…** in the **Changes** drawer, then **Stop the build**) | Every commit on its branches; the Studio lists the **Kept branches**. | The build is dropped and its workers' tools say so. Every agreed revision drafted before the stop, including changes waiting in the queue, must be refreshed: its button becomes **Ask Architect to refresh**, the Architect refreshes and revises, and you adopt the revision before it builds. |
| The Tester reports again | The build. | Its earlier verdict is cleared; Highbay checks the report again. |
| A verification run fails | Checked slices of services the failure does not reach. | The owning slices reopen; their Builders fix and check them, and the first Builder verifies the new candidate. |
| The queue could not start a change ("The build could not start: …") | The change's place in the queue. | Fix the cause, then **Retry build now** or **Ask Architect**. |

## Who does what

A change involves you, four kinds of coding agent, and one server per project
folder. The table names each one, with the role name the server and the
reference use for each agent, and says what Highbay trusts it for. Each
agent has its own credential, so the server always knows who is calling.

| Who or what | What it is | Trusted for |
| --- | --- | --- |
| You, the user | The person who describes the goal and acts in the Studio, the browser workspace. | The only one who answers Decisions, dismisses review notes, agrees to a change, orders or stops builds, approves a result, and merges it into your branch. |
| Architect (`guide`) | The coding agent you talk to in the Studio's conversation. It drafts the design in its draft folder, `.highbay-draft`, and proposes and revises Change Cards. | Drafting. Highbay checks that the draft evaluates, not that it is right: you judge that when you agree. |
| Skeptic (`skeptic`) | An independent reviewer that reads the evaluated design and records **review notes**. It runs in a private folder outside the repository. Its Highbay credential can record a review and change nothing else, and its instructions forbid editing files. | Nothing on its word: a note that needs a decision waits for your decision or your reason to dismiss it. |
| Builder (`builder`) | A coding agent that writes one service's hand-written code at a time, in its own working copy. A build runs from zero to four Builders at once. | Nothing on its word: its work counts only when Highbay checks a commit of it. |
| Tester (`test_writer`) | The coding agent that writes the build's scenario tests in its own working copy, `.highbay-tests`. | Nothing on its word: its tests count only when Highbay's check accepts them. |
| The server | The project's Highbay server. It keeps the record of what was agreed, built, accepted and approved, and it runs every check. | Deciding, from the files the agents produce, whether work is done. |
| The Studio | The page at `/views` that the server serves in your browser; the reference calls it the views page. It talks to the server as you. | Carrying your decisions. No agent has your identity. |
| Herdr Core | The local process that runs the agents in interactive terminals. | Keeping the terminals alive while you move around the Studio. |
| Chorus | The local service that carries messages between you and the project's agents. | Carrying conversation. Work counts when Highbay checks it. |

Highbay runs the code the agents write as ordinary processes on this machine,
with your file and network access: the design at each evaluation, the
Builders' programs, and the Tester's tests. Verification also starts a Redis
or Valkey server and a Temporal development server when the design needs
them. Nothing confines these programs; the roles separate duties, they do not
wall the agents off from each other. Code running as you can also change the
compiler cache the project's checks reuse; see
[project storage and cache trust](REFERENCE.md#project-state-folder).

### Words used on every step

- A **system** is one repository that holds one or more **services**, each
  under `services/<service>/`. A system with one service is still a system.
- An **Area** is a group of business rules inside one service, for example
  "Signal Correlation" inside the `correlator` service.
- A **Story** describes what the system does, written as Go code in the
  design. It names actors, Areas and **flows**. A flow is one causal path from
  a **Trigger**, through steps where something **happens**, to **Reactions**
  and outcomes, for example "a paging alert arrives, an incident opens, the
  correlator finds the suspect canary, and the commander rolls it back after
  on-call confirmation". Authors write it with `Trigger`, `Happens`,
  `Reaction`, `Branch`, `After` and `When`; see the
  [Story language](../story/README.md).
- A flow is **finished** when it has exactly one Trigger, at least one
  outcome step on its main path, every `Branch` holds steps and reaches an
  outcome, and every step can be reached from the Trigger through `After` and
  `When` links. Any other flow is a draft; the Studio marks it
  **Incomplete**. An open Decision does not make a flow unfinished.
- An **Example** is a concrete case declared on a flow: its starting
  `Input`, the value seen at chosen steps (`StepValue`), the expected outcome
  (`Expect`), and whether code can check that outcome directly
  (`Kind("deterministic")`) or checking it needs judgment
  (`Kind("model_judged")`). The kind is a label for you and the Tester; it
  does not choose how a scenario runs.
- A **Decision** is an open choice pinned to a flow or one of its steps. Each
  **option** declares the structural change it makes to the system, such as
  adding a call between two services, or declares that it changes nothing.
  You answer it in the Studio, and the answer is bound to the revision you
  saw.
- A **review note** is one finding of the Skeptic. A note that needs a
  decision blocks agreement until a Decision settles it or you dismiss it
  with a reason.
- A **Change Card** is the server's record of one change: your request in
  your words, the Architect's summary, the evaluated design it was made from,
  the Decision answers, the review notes, and what keeps working.
- A **`request_revision`** is the digest of one exact version of a Change
  Card. Building, verifying and approving each name it, so none of them can
  apply to a version you did not agree to. The revision you agreed to is the
  **agreed revision**. A revision the Architect drafts after you agreed waits
  beside it as a **proposed revision** until you adopt or decline it.
- A **slice** is one affected service's part of a build. The Builder that
  owns it changes only that service's hand-written code, on its own branch.
- A **base commit**, `highbay/base-<n>-g<k>`, holds the agreed design and the
  code Highbay generated from it for build `n`; `k` counts how many times the
  build's dependencies changed.
- A **live target** is a running copy of your system that the server builds
  from a commit, so the Builder can try prompt wording before committing it
  (see [Trying prompt wording on a live target](#trying-prompt-wording-on-a-live-target)).

### Who may call what

The server decides who may call what from one table. A call by anyone else is
refused with `forbidden` before anything changes. The agents call the server
through an MCP (Model Context Protocol) connection named `highbay`. Every
agent and you can read the Golden Path, Highbay's built-in architecture
playbook, published as the resource `highbay://golden-path`.

| Caller | Connects through | What it may do |
| --- | --- | --- |
| You | The Studio or the user API | Answer Decisions, dismiss review notes, agree to a change or adopt or decline a proposed revision, order and pause the build queue, start or stop a build, approve and merge a result, arrange and save diagrams, choose the model live targets use, stop a live target, start agents, send them messages, and use their terminals. You read everything the Studio shows. |
| The Architect | Its `highbay` MCP connection | Create a starter project, bring outside design edits into its draft, have the draft evaluated, propose and revise changes, and open the Studio for you. It reads the changes, the Studio's view of the design, builds and verification runs. |
| The Skeptic | Its `highbay` MCP connection | Record a review of a revision. It reads the changes, the Studio's view of the design, the draft's evaluation and design differences. |
| A Builder | Its `highbay` MCP connection | Read its assignment, generate code, check its working copy, update its dependencies, run a live target and send prompt drafts to it, and ask the server to verify a commit. It reads the changes, the Studio's view of the design, builds and verification runs. |
| The Tester | Its `highbay` MCP connection | Read its test assignment and report its tests finished. It reads the build and verification runs. |
| Local integrations, including the `highbay` command | The server's management credential | Read project status and the team, attach an Architect, open the Studio, hand the server the model provider settings of the shell that runs `highbay`, install an update, and stop the server. It makes no decision about the system. |

The reference lists [every operation and who may call it](REFERENCE.md#mcp-tools--resources)
and describes [each operation](REFERENCE.md#mcp-tools).
