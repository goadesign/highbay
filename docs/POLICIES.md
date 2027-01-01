# Policies Highbay enforces

If a Builder imports another service’s implementation, Highbay names the file
and stops the check. In [Incidents](../examples/incidents/README.md), for
example, `commander` needs data from `correlator`. The
[architecture model](../examples/incidents/diagram/model/model.go) declares
the `get_correlation` call over gRPC. Highbay generates a
[client for `commander`](../examples/incidents/services/commander/clients/correlator/client_gen.go)
so it can make the call without importing `services/correlator`.

[Service imports](#service-imports-and-clients) · [Discover](#starting-a-project) ·
[Design](#agreeing-to-a-design) · [Build](#building-a-service) ·
[Validate](#verifying-a-build) · [Merge](#approving-and-merging) ·
[Review limits](#what-still-needs-review)

## Service imports and clients

Each Builder’s [project check](REFERENCE.md#check_project) scans direct imports
across all services, including tests, platform-specific files and files behind
build tags. It checks client types and mocks for the assigned service. When
Builders change the implementation, Highbay checks all services and their
clients before it verifies the assembled result or starts a live copy of it.

| Where | What stops the check | How to proceed |
| --- | --- | --- |
| Service source | Go code under `services/` that belongs to no declared service | Declare the service and its location in the design and regenerate the service inventory, or move unrelated code out of `services/`. |
| Service implementation and tests | Importing another service’s packages or using its generated types directly | Declare the call and transport in the model. Use the caller’s generated client. |
| Business logic | Importing design or diagram code, unrelated project code or `goa.design/pulse` directly | Use the service’s own packages, its generated contract and shared constants. Use the generated Pulse client for streams and worker pools. |
| Client packages | Missing or undeclared clients, hand-written internal clients or extra files in generated mocks | Match each client to a model relationship. Regenerate internal clients. Implement external clients in their declared packages. |
| Client API | Exposing a type from `gen/`, even through an alias or nested field | Define the public type in the client package. |
| External clients | A missing or generic `Client` interface or a stale mock | Declare `Client` without type parameters and run [`generate_code`](REFERENCE.md#generate_code). |

To use the same enum in a design and at runtime, define its values once in
a [shared constants package](REFERENCE.md#shared-constants), such as
`internal/status`. The design, service and tests can all import that package.
Keep mutable state and service logic in the service.

Service design packages may import each other. Generated clients and service
entry points can use generated transport packages. A project-owned command can
also import local setup packages outside the service. Moving an import through
a local module replacement does not grant access to another service’s code.
Highbay refuses imports of service, design or generated code from `testdata`,
`vendor`, hidden folders or folders starting with `_`.
See [the import findings](REFERENCE.md#the-import-check) and how
[existing projects review committed exceptions](#starting-a-project).

## Starting a project

A new project skips baseline tests and enforces every
[service import and client policy](#service-imports-and-clients) with no
exceptions. If Git has no commits yet, unstage files you want to keep in the
working tree before Highbay creates the starter. If you make an initial
commit, commit only documentation.

For an [existing Go module](HOW_IT_WORKS.md#existing-go-and-goa-repositories),
open the module root and commit the code you want to check.

- **Discover** stops on an incomplete scan, committed `go.work` or
  `go.work.sum`, invalid local replacements or a custom `protoc:cmd`. Keep
  local replacement modules inside the selected module.
- **Before design**, the selected commit must pass `GOWORK=off go test ./...`.
  Fix failing tests and check the new commit. Commit pending changes to the
  design, diagram layout and Go manifests the draft reads. Discover also
  checks minimum dependency versions for existing Goa designs.
- **Service boundary exceptions** require your choice when Highbay finds
  existing violations on a passing commit. Highbay uses the committed service
  inventory (`gen/highbay_imports.json`) when available. For a Goa system
  design without one, [starting design](HOW_IT_WORKS.md#existing-go-and-goa-repositories)
  lets Highbay run committed design code with your file and network access to
  generate the inventory. Checking baseline tests, choosing **Save request**,
  or choosing **Plan change** never authorizes that step; only
  **Start designing** or **Start migration** authorizes Highbay to evaluate the
  committed Goa design separately. Discover groups findings by policy, with
  the affected files and the full output, before the choices.
  **Fix imports first** plans a separate migration change for your review.
  Before you write a request, it opens a preview, and nothing starts until
  you choose **Start planning boundary fixes**. On a request, it keeps the
  request queued until the migration merges. Discover offers this
  when each affected file has a service owner. Otherwise it names the files
  no service owns. To give a file a service owner, declare the
  service and its location in the design and [regenerate the service
  inventory](REFERENCE.md#highbay-gen). Commit the design and generated files,
  then choose **Check commit** in Discover. If the file is unrelated, move it
  out of `services/`, commit the move, and choose **Check commit**.
  Keeping the exceptions (**Keep exceptions and start design** in the form
  that **Request a change** opens, or **Keep and start design** on a request)
  admits only those exact reviewed service-source findings
  that are still present at the start of the build in the same checkout.
  It never admits client signatures that expose
  `gen/` types, missing or stale external client mocks, missing declared
  clients, forbidden imports through local module replacements, symbolic-link
  or parse failures, new or moved imports (or extra copies of one), or any edit
  to a file refused as a whole before its imports were inspected. See
  [existing exceptions](REFERENCE.md#existing-service-import-exceptions).

## Agreeing to a design

Ask the Architect to revise a blocked proposal. Highbay checks the updated
design when you agree to it.

| Check | What must be true |
| --- | --- |
| First design | The design compiles and includes a Goa service and a finished flow. In a finished flow, one trigger reaches every step. The main path and each branch have an outcome. |
| Later changes | Add or update a finished flow or example for each affected service. A specification-only edit can reuse an existing finished flow that covers the service. If no service changes, a finished flow or its examples must change. |
| Architecture | Each Goa service has one owning container in the C4 architecture model. Calls between services use operations available over the declared transport. Finished flows refer to declared calls, events and jobs with matching relationships. |
| Diagrams | In System context and Services views, describe visible elements and label their relationships. In Services, name each container’s technology within the system. |
| Agent steps | The named agent belongs to the service performing the step. If the step requires confirmation, the agent must select at least one tool that declares confirmation. |
| Design documents | Supply a nonempty `docs/design/index.md` when any service changes, plus a page for each affected service (all services on a new project). For example, `docs/design/commander.md` must include `@service:commander`. References to design symbols must resolve. |
| Saved decisions | Resolve open choices on finished flows. If a revision no longer offers an accepted choice, choose again. Review any proposal to remove a saved decision. |
| Independent review | You can waive a pending or running Skeptic review. A reported defect still requires a fix and a passed recheck. |

For a repository migration, also document each service that owns a repair
in the saved import review. Unfinished flows may still have unresolved
references and missing relationships.
See [agreement checks](REFERENCE.md#agreement-gate).

## Building a service

A Builder can edit the service implementation and any project-owned command
package named in the assignment. Highbay refuses edits to another service, the
agreed design, protected generated files or the separate acceptance tests.
For dependency changes, use [`update_dependencies`](REFERENCE.md#update_dependencies)
instead of editing the shared module files in the Builder’s copy. Remove
Go workspace files and replace links that expose Go source, leave the module
or point into `.git`.

A Builder can run checks before committing. Only a passing check of a
**clean commit** counts toward assembly. If the branch moves or files change,
run the check again on the new commit. Highbay tests the assigned service,
its command and shared packages. Other Builders check their own services.

## Verifying a build

For a build with implementation changes, Highbay compares the assembled
candidate with the agreed design, documentation and generated contracts.
It rejects changes to design dependencies, new nested modules outside
`eval/` and committed Go workspace files. Revise the agreement to change a
contract. Rerunning tests on the already accepted project commit skips this
[assembly comparison](REFERENCE.md#studio-candidate-checks).

When a Tester writes tests, Highbay limits changes to the test module and
regenerates the [required scenarios](STORY_TEST_DESIGN.md) from finished
flows. The suite must compile and declare every required scenario. The
Tester cannot mark a test the Builder can read as hidden.

A build can also reuse the project’s existing suite. Highbay builds either
suite separately against the agreed contracts and checks that it resolves the
same design dependencies. If a reused suite reports a failure, Builders repair
the candidate and Highbay runs the same suite again. If that suite passes but
omits a required Story scenario, Highbay assigns a Tester to update the tests
when the build is active. Checks already completed on its services still
count. A Builder cannot change the accepted tests to make the candidate pass.

If Build offers **Retry build setup**, choose it once project storage is
writable. Highbay resumes the same saved setup. If the build still shows
missing tests because Highbay could not save the Tester setup, pause and
resume the build after storage recovers. Highbay checks the saved result
again.

When the project’s test suite uses project-owned service commands, approve
their startup settings before the first run and whenever the inputs change.
**Try it live** starts a result with the settings its check used. An optional
[external evaluator](REFERENCE.md#highbay-verification-and-highbay-promotion)
supplies its own scenarios and starts the services itself without this
approval.

Every declared scenario must run, pass and report the exact set of binaries
Highbay built, with matching digests. A missing required Story scenario, a
missing result, a different binary or an error from the suite prevents
approval. Builders see only anonymous outcomes for hidden scenarios.

## Approving and merging

Only you can approve a result. Highbay checks the latest run accepted **for the
selected build target** against its agreements, launch settings, candidate and
tests. A newer run for that target supersedes the earlier result. If a proposed
fix for a confirmed defect is waiting, adopt it or set it aside before approval.

If you [configure promotion](REFERENCE.md#highbay-verification-and-highbay-promotion),
Highbay also compares the staged release binaries with the verified binaries.
A mismatch stops approval. Publish the binaries from the run for that commit.

[Approve and merge](HOW_IT_WORKS.md#approving-and-merging) saves approval, then
checks the local branch and its current commit. A branch change, tracked edits
or an untracked or ignored file in the way can block the merge. Save your work,
review the branch and retry the merge. Deployment remains a separate step.

## What still needs review

Read the scenarios to decide whether their assertions cover the behavior you
want. The [Golden Path](../internal/goldenpath/GOLDEN_PATH.md) guides agents on
topics such as data ownership, authorization and timeouts. The checks above
cannot establish that every query, permission check or network call follows
that guidance.

Services can keep separate tables on the same SQL server. They can also
use the same Redis server for Pulse streams and worker pools through clients
Highbay generates. In both cases, one service owns each dataset and other
services use its API by default.

Even a read-only query can break if another service renames a column. Direct
access to another service’s data requires your explicit request for a shared
schema contract. In the design document, name the owner, the consumers, the
operations each may perform and who controls schema changes. Existing code
and database permissions do not grant this exception. Highbay checks Go
imports, so review database access separately.

[Agent roles](REFERENCE.md#callers-and-refusals) limit which Highbay operations
each agent can call. Agents and candidate programs still run with your file
and network access.
