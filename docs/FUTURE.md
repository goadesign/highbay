# Future needs

These needs complement the [product direction](PRODUCT_DIRECTION.md). The
[reference](REFERENCE.md) describes the behavior available today.

## Working on a project

- **Share a project.** One operator's Change Cards, verification history,
  attachments, and settings stay with that account, while Git carries the
  merged files. Teammates need the merged design document to carry what
  review found and verification proved, then a way to hand over an active
  change on its Git branch and eventually to work on a shared project server.
- **Customize project instructions and standards.** Highbay serves one built-in
  [Golden Path](REFERENCE.md#mcp-resources) to coding agents. Its design checks,
  generators, and verification apply rules built into Highbay. Engineering teams
  need project settings to edit or override Golden Path instruction snippets
  and adjust other project properties. Those settings need to travel with the
  repository so each teammate's agents receive the same guidance. Teams using
  a different set of tools also need Highbay's design checks and generators to
  support their standards.
- **Start from an existing codebase.** Highbay can open a checkout and read a
  compatible design at its current commit. The Architect can inspect local
  code and propose how it fits into the system.
  [`highbay init`](REFERENCE.md#highbay-init) creates a starter in a new
  directory, and `init_project` refuses to initialize an existing Git or Go
  project in place. Developers need a clear way to start from a teammate's
  merged Highbay checkout, retain an existing Goa system's layout and contracts
  while recovering its flows and diagrams for confirmation, or build new Goa
  services that work with an existing non-Goa system through its interfaces.
- **Read the project's history.** The project lists Change Cards, and each
  card has its own agreements and verification runs. Engineers need a
  project-wide record that ties decisions and verdicts to the revisions and
  commits they covered.
- **Choose a model the account can use.** The coding-agent picker draws on
  locally installed clients and their published model lists. The operator
  needs to see which of those models their signed-in account can use.
- **Keep a project through upgrades.** [Highbay updates the running
  server](REFERENCE.md#highbay-update), but before version 1 an incompatible
  release can require starting a fresh project. Operators need upgrade paths
  that preserve their project and its work.

## Reading and publishing the design

- **Group related services.** The system diagram shows individual services
  and their connections. Architects of large systems need an intermediate view that shows
  how related services fit together before they open the individual services.
- **Design where services run.** Studio can display a deployment view authored
  in Model. Engineers also need to reason about placement and check it against
  the infrastructure code, as described in the [deployment
  direction](PRODUCT_DIRECTION.md#checking-terraform).
- **Publish a wording correction.** The Studio merges an agreed, verified
  build. A document author correcting prose needs a way to publish that edit
  on its own.
- **Publish an arranged diagram.** Studio can export its current drawing,
  while headless SVG export lays out the model afresh. A document author
  needs the published picture to use the arrangement saved in Studio.
- **Read a large system at first sight.** When a platform has a hundred
  services, a whole-system view can make labels too small to read. Readers
  need to recognize the major paths at a glance and keep a selected element
  in sight as they reveal more detail.

## Decided against

- **Reordering design dependencies.** The design order records which earlier
  commitments each change includes. Choose which agreements to add together or
  set one aside and reconcile its dependents. A build verifies its accepted
  agreements together.
