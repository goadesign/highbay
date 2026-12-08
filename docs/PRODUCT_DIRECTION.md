# Product direction

Highbay helps domain experts turn their goals, rules, and examples into
software. You can decide what the system must do through a guided review
of outcomes and flows. Engineers can inspect the architecture, service
contracts, and Story at the depth they need to verify the design.

This page describes the product direction. The [README](../README.md) and
[reference](REFERENCE.md) describe the capabilities available today.

## Decisions

### Start with what must happen

A project represents one system. The person starts a change by describing
who uses the system, what must happen, which rules apply, and what already
exists. The Architect turns that brief into flows, services, contracts, and
a design document. The Architect checks what is already present in the
project and shows the person what the design will depend on.

The workspace guides the person through **Discover**, **Design**, **Build**,
and **Validate**. Each step shows the current change and the next action that
can affect it. An engineer who wants more detail can walk through a flow or
open its architecture, contracts, and design document. A person can follow
the whole journey by reading the proposed behavior and verification result.

### Ask about consequences the person can decide

The Architect asks a question when different answers would change what the
system does, who can act, what it exposes, what it costs, or a guarantee it
makes. The choices explain what each answer means and why one might be
preferable. The Architect also asks for access or authority only the person
can provide. The affected work waits for that decision.

The Architect records a safe, reversible assumption when the brief gives
room for one. A person can change it where they see its effect. Engineers
can inspect the implementation decisions and the rationale. The Architect
repairs design defects, and the Skeptic independently checks the repair.
A proposal that changes a requirement comes back for agreement.

### Trace the behavior from the brief to the build

For new behavior, the Architect drafts flows before choosing the service
boundaries. Each flow names what starts it, what happens, and the outcome.
Branches show alternate outcomes and the conditions that cause them. Cases
attach concrete inputs and expected results to the flow. The walk shows the
steps and where they happen in the system.

The flow source, called the Story, is versioned in the repository. Stable
step keys keep feedback linked to the step it concerns. Draft flows remain
editable, and finished flows selected for a build supply the test scenarios.
A change that leaves behavior intact uses the existing flows and checks.
When a person adopts changed behavior, that revision becomes the basis for
its next build and verification.

### Make the engineering detail inspectable

Highbay uses [Model](https://github.com/goadesign/model) to draw the system
from its design code. An engineer can inspect the system context, services,
relationships, and calls behind a flow. Contracts expose the declared APIs
and events. The design document records decisions and assumptions alongside
the system and service designs. Each view names the proposal, build, or
commit it describes.

A comment about a flow, service, or relationship reaches the Architect
with its target. The Architect updates the design source and Highbay
reevaluates it. Diagram arrangement belongs to the user and can be saved
without changing the relationships, contracts, or behavior.

### Build around clear boundaries

The built-in [Golden Path](../internal/goldenpath/GOLDEN_PATH.md) defines the
rules that shape a proposal. A service owns its stored data and exposes the
contracts other services use. Different services can use the same database
server while keeping ownership of their own data. The design records a
permitted exception and why it was chosen.

Use the same domain words in flows, contracts, code, and documents. Group
related behavior inside a service. Represent work across service boundaries
with declared APIs or events, and translate an outside system's terms and
data at the boundary.

Use events when several consumers need the same fact or a producer must
continue before a consumer acts. Keep steps that must commit or fail
together in the same operation. [Pulse](https://github.com/goadesign/pulse)
carries events for designs that use it.

### Keep design, implementation, and verification independent

The Architect drafts the design. The Skeptic reviews it independently.
Builders implement the agreed contracts. The Tester writes tests from the
accepted behavior independently of the Builders. Highbay generates the
plumbing and runs verification against the candidate build. Builders see
the feedback they need for repairs, and held-out verification cases stay
private to the verifier.

A verdict describes the exact result that was checked and what passed,
failed, or remains unverified. The person can inspect that evidence and try
the candidate before approving it. Approval and merge apply to the result
covered by the evidence.

### Keep the person in control of the workspace

The project's Highbay server opens a browser session using a one-use
sign-in link. The workspace lets the person reopen a saved change, check
what needs their input, and resume a discussion from Project channel.
Terminals and model choices live in the Agents pane. The person signs
agreements and approvals under their own identity.

The server owns saved changes, agreements, and verification results. The
browser retains unsent words through a connection interruption and checks
for fresh server state before accepting new actions. When a session ends,
the person can recover their draft and open a fresh session.

### Leave deployment with the operator

Highbay can write and check Terraform against the deployment design. The
operator chooses the provider, holds its credentials, and runs its planning
and apply steps. Merging a verified result updates the project branch.
The operator provisions and deploys the system separately.

### Checking Terraform

The design names the resources and relationships Terraform should declare.
Highbay validates the Terraform files and reports a resource missing from
the design or a design element without a corresponding resource.

## Open questions

- **Checking a deployed copy.** The proposed workflow runs flow tests against
  an address the person supplies and labels that environment's results.
  How it obtains access and prevents unwanted side effects is open.
- **Diagram gestures.** An engineer can ask about a named element or request
  a change to a flow step. How direct diagram editing expresses changes to
  elements and relationships is open.

[Future needs](FUTURE.md) records additional areas of work.
