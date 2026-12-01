# Product Direction

This page records what Highbay is meant to be and the product decisions that
follow from it. It describes direction, not shipped behavior:
[`README.md`](../README.md) and [the reference](REFERENCE.md) describe what
Highbay does today.

[Decisions](#decisions) are settled. [Open questions](#open-questions) are
not.

## The product in five lines

1. **User.** A technical builder — a backend or platform engineer, or an
   architect — who is designing a cloud platform and wants to reason about
   its architecture. Product partners are a secondary audience: they take
   part when a decision is needed, when the result can be tried, and when
   the verdict is in.
2. **What they get.** Highbay is a **cloud platform factory**. It gives the
   user an architecture they can reason about, built on best practices that
   are part of the product, with a compiler writing the plumbing and an
   independent verifier proving the result.
3. **Rules that do not bend.** They are listed under
   [Decisions](#decisions).
4. **Out of scope.** A catalogue or console of cloud services, deploying
   or applying infrastructure, and an application builder for non-technical
   users.
5. **Delivery.** A browser workspace for working with the coding agents
   the user already has. The user can start or attach agents, send messages,
   and answer terminal prompts. They agree changes and approve results under
   their own identity.

## Decisions

### Highbay builds platforms, not applications

Many tools turn a prompt into an application. Highbay is for the person
building the platform underneath: several services, agents, data stores and
the systems they depend on. The architecture is therefore the main thing
the user looks at, not supporting evidence behind a link.

### The architecture is shown as real C4 diagrams

Highbay renders the platform with [Model](https://github.com/goadesign/model)
from the design code, so a diagram is always a true picture of the design.
The user moves between the C4 views: context, containers, components and
deployment.

- **Dependencies and placement live in the diagrams.** A database, a
  workflow engine or an external provider is an element with relationships;
  where things run is the deployment view. Highbay adds no separate lists for
  "depends on" or "runs on".
- **The diagrams are held to the same standard as the rest.** How a
  diagram looks is part of the experience, not a given of the tool that
  draws it. Where Model's rendering falls short, Model itself can be
  changed and released.

### The model is a guide and thought partner

The model proposes an architecture, gives its reasons, lays out the
trade-offs where a real choice exists, and flags risks. The user asks about
any element and gets an answer about that element.

The user engages as little or as much as they want:

- **A little.** Accept the proposal and decide only the choices Highbay
  raises.
- **Some.** Walk through the choices with the **Architect**, the coding
  agent that drafts the design.
- **A lot.** Reshape the architecture, by saying what to change or by
  editing the diagram, and have Highbay check the result.

Between the user's decisions the agent continues on its own. It stops for a
decision only the user can make, and for a verdict.

A second agent, the **Skeptic**, reviews every complete proposal and never
edits it. It runs on a different coding agent from the Architect when one is
installed, and its review records when both run on the same one. Each of its
notes names the flow, service or relationship it concerns. A note that needs
the user's choice blocks agreement until the user decides it or dismisses it
with a reason. The user may also agree without waiting for the review, and
the record says so.

### Best practices are built in and drive the design

The embedded playbook,
[`GOLDEN_PATH.md`](../internal/goldenpath/GOLDEN_PATH.md), shapes every
proposal. A choice the playbook settles is not offered as a choice.

- **One owner for each piece of durable state.** One service owns each
  table, collection or key; other services call its API. Two services may
  share a physical database host. Whether they do is a deployment choice.
- **A rule can be broken only on the record.** When the user insists on
  something a rule forbids, Highbay offers the ways to get the same result
  within the rule. If the user still chooses to break it, Highbay allows it,
  records the exception, and marks it on the diagram until it is removed.

### Major work starts from what happens

For a new platform or a major feature, the Architect first drafts **flows** of
what happens in the user's domain, from cause to effect, before the rest of
the architecture takes shape. The method borrows Event Storming's causal
discovery and leaves out its workshop ceremony. A small change that alters
no flow skips this step.

- **Plain labels.** A flow's steps are named in plain words: a
  **Trigger** starts it, **What happens** records a fact, and a
  **Reaction** responds to one. The interface does not use the method's own
  vocabulary, such as "domain event" or "aggregate".
- **Flows come first.** The page shows the flows and the first decisions as
  soon as the Architect's Story evaluates, while the Architect is still
  writing the services, diagram and contracts. The user changes a step on
  the flow itself, which sends the Architect a request about that step, or by
  messaging the Architect. Either way the Architect edits the source and
  Highbay redraws.
- **Its flows become end-to-end tests.** A flow is a path from what starts it
  to an outcome. For example, an alert opens an incident, the correlator
  links a recent deploy, and the commander pauses for on-call approval
  before rolling it back. Each finished flow results in an end-to-end test
  of the built platform. An agent that did not write the platform code, the
  **Tester**, writes the tests.
- **Finished flows are built; drafts wait.** Highbay builds and tests the
  flows that are finished. A flow that is still a draft stays editable, is
  left out of that build, and is clearly shown as untested. A draft does
  not stop the finished flows from being built, and the user never has to
  delete a draft idea to build.
- **Later edits wait until adopted.** Once a change is agreed, a later
  edit of the flows stays a draft until the user adopts it. The agreed
  change, its answers, confirmation, and test results stay valid for the
  flows that were agreed. The Tester's work is judged against the copy of
  them saved with the build rather than the project's current files (see
  [Story flows and the tests a build requires](STORY_TEST_DESIGN.md#from-a-story-to-the-required-tests)).
  Adopting the edited flows creates a new revision that needs
  confirmation.
- **It leads to the architecture.** An open choice becomes a **Decision**
  pinned to the flow or step it affects, unless the playbook already
  settles it. Each option declares what it would add, change or remove in
  the architecture, and the user can preview that before choosing. Steps
  belong to **Areas**, groups of business rules. Areas suggest where
  boundaries could go; the user and the Architect settle which Areas share a
  service.
- **It stays linked.** Each step names its Area and the call, event or job
  that carries it, so the flows stay a current view of the platform after
  the architecture exists. Stepping through a flow with one of its examples
  highlights the same step on the flow and on the diagram.

The flows' source, called the Story, is written in a Go domain-specific
language (DSL) and versioned in the platform's repository. Highbay evaluates
that source and, for each finished flow, generates a test scenario and the
hook method the Tester implements for it; it writes no stub. This
generation lives in Highbay and must remain easy to move if it later needs
its own home.

When the user changes the Story on the page or by telling the Architect,
the Architect changes its source code. Highbay runs the changed Story code in the
background and redraws the flows. Drafts and incomplete flows must still
run without errors so the user can refine them in place. Each step in a
flow has an explicit stable key: an on-call approval step can keep
`approve-rollback` when its label changes. Actors name roles such as an
on-call engineer or remediation agent, rather than architecture elements
such as an API or worker.

### Domain-driven design, without the vocabulary

Highbay applies the principles of domain-driven design and does not ask the
user to know them. Each appears in plain words, with the established term
available to those who look for it.

- **Boundaries follow meaning.** A boundary is drawn where a set of words
  and rules stays consistent (a bounded context). On the flows, such a
  group is an **Area**. Areas live inside services, and an Area is not
  automatically one service: a platform with one service and several Areas
  is a complete design. Work that crosses Areas inside one service stays in
  process; work that crosses services needs a declared contract.
- **Within a boundary, one name for one thing.** Inside each boundary, the
  same words name each thing on the flows and in its design, code and
  docs (ubiquitous language). Two boundaries may use the same word
  differently.
- **A service knows only what another exposes.** That is its API and its
  public messages: typed and declared in the design (published language).
  It never sees another service's tables or internal types.
- **Translate at the edge.** Where an outside system models things
  differently, a translator at the boundary keeps that model out
  (anti-corruption layer).

### Events where they fit

Highbay does not default to an event-driven architecture and does not avoid
one. The playbook's rule decides: use events when several consumers need
the same fact or the producer must not wait, and never for a step that
must commit or fail atomically. Where that leaves a real choice, the user
decides it. [Pulse](https://github.com/goadesign/pulse) carries events and
is part of Highbay's toolset with Goa, Goa-AI and Model.

### Four words the experience is held to

The experience is held to four words: delightful, intuitive, street smart,
and faithful to Google's user experience standards. Established methods
are woven in so that their benefit arrives without the experience feeling
like a method.

### No walls of text

A screen guides without asking the user to read paragraphs: one headline, a
few one-line points, and at most one primary action. Detail is one step
away. The interface uses the vocabulary of the user's platform and of
software architecture, not Highbay's internal terms.

### The builder never grades its own work

An agent that did not write the design reviews it, and the verifier is
independent of the agents that wrote the code. Hidden scenarios stay hidden
from them. This holds for infrastructure code as well as application code.

### Highbay knows no cloud, and never deploys

- **No cloud-specific knowledge.** Highbay does not carry a catalogue of
  cloud services or map the platform onto one. The cloud is whatever the
  user says. The builder, the coding agent that writes the platform's code,
  writes the Terraform from the deployment view, the same way it writes
  service code, and reuses the Terraform conventions the repository
  already has.
- **Highbay can produce Terraform.** It is written the way service code is,
  and checked independently of the agent that wrote it.
- **Deployment is separate and explicit.** Highbay does not run
  `terraform plan`, apply infrastructure or deploy. Planning, applying and
  the credentials they need stay with the user. Approving and merging puts
  the verified commit on the user's local branch; it does not deploy or
  apply anything.
- **A deployed copy can be checked, never created.** The user deploys the
  platform however they choose and gives Highbay its address. Highbay runs the
  same flow tests there and reports the result under that environment's own
  name, for example "Checked in staging" beside "Checked in simulation".
  Highbay does not start or provision that environment.

### One workspace

Deciding, trying the result, reading the verdict and looking at evidence
all happen in the architecture workspace, with the affected elements marked
on the diagram, so that a change has no separate sequence of screens.

### Reshape by saying, or on the diagram

The user changes the architecture in either of two ways, and the design
code stays the source of truth for both.

- **By saying.** The user selects an element or says what to change. The
  Architect edits the design code and the diagram redraws with the difference
  marked.
- **On the flows and the diagram.** The user adds, rewords, moves and
  removes flow steps, and adds, edits and removes diagram elements and
  relationships, through gestures. A gesture gives the Architect an instruction
  to edit the design code; Highbay evaluates that code and redraws the flows
  and the diagram. When the user moves an element to improve its layout,
  Highbay saves the new position directly, without the Architect. Highbay reuses
  Model's diagram editor, or pieces of it, where that is practical.

### Every view says what it shows

- **Each element carries a state.** Planned, changing, or checked. "Checked"
  means an independent check passed for a named commit in a named
  environment.
- **The view names its subject.** A proposal, a build in progress, a checked
  commit, or a design read from an existing repository that has not been
  checked. Highbay does not show a platform as running, because it does not
  observe that.

### Checking Terraform

Highbay validates the Terraform files and compares them with the deployment
view, reporting an element with no resource and a resource missing from the
diagram.

### Delivered as a page in the browser

- **Served by the project's Highbay server.** Running `highbay` opens the page
  with a one-time link. The browser stays signed in across reloads while the
  project server is running.
- **The page is the architecture workspace,** and the only place where a
  person agrees a change or approves a result. No agent holds the user's
  identity.
- **State lives on the Highbay server.** A view can be rebuilt at any time
  from what the server holds, and the page updates when server state changes.
  An accepted in-place release update preserves the session. A separate
  stop and start requires a new session.

## Open questions

- **Testing a deployed copy.** Running the flow tests against an address
  the user supplies is decided; how is not. A test such as a rollback could
  have real effects there, outside services are real instead of simulated,
  and Highbay needs a way to call the platform's API in that environment.
  None of these is decided.
- **Diagram gestures.** A change requested on a flow step reaches the
  Architect as an instruction about that step, and the user can ask the
  Architect about any diagram element. How gestures that add, change or
  remove diagram elements and relationships reach the Architect is not
  decided.
