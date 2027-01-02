# How Highbay works

[README](../README.md) · [Policies Highbay enforces](POLICIES.md) · [Architecture](ARCHITECTURE_PLAYBOOK.md) · [Reference](REFERENCE.md)

Start with what the software should do. Highbay saves that request in your
project and gives the Architect the words and files you submitted. The
Architect drafts the design, the Skeptic reviews it, the Builders implement
the services, and the Tester writes scenario checks. You decide what the
system should do and which verified result to merge.

## The journey at a glance

```mermaid
flowchart LR
    Request["You submit a request"] --> Saved["Highbay saves the request and files"]
    Saved --> Architect["The Architect opens the request"]
    Architect --> Outcomes["You can correct the scope and outcomes"]
    Outcomes --> Proposal["The Architect saves a proposal"]
    Proposal --> Review["The Skeptic reviews the design"]
    Review --> Agreement["You agree to a version of the proposal"]
    Agreement --> Build["Builders and Tester work in parallel"]
    Build --> Check["Highbay verifies the candidate"]
    Check --> Merge["You approve and merge"]
    Proposal -. "You ask for a revision" .-> Proposal
    Check -. "The result needs changes" .-> Build
```

<a id="starting-highbay-the-team-and-the-studio"></a>

<a id="start-with-a-brief"></a>

## Start with a request

After installing Highbay, run [`highbay up`](REFERENCE.md#highbay-up). It
checks dependencies, registers Highbay with installed coding agents, and
starts the local services that handle messages and terminals.

Run `highbay` in an empty folder, a Git repository, or an existing Highbay
project. In a folder without source code, the browser asks what you would like
to build. If the folder has a Git repository with no commits, Highbay adds the
starter as the first commit on your current branch and keeps your notes.
The starter has a design, diagram, and empty Story. The first change adds
services and tests. **Current design** appears after the first merge.
Unstage files you want to keep in the working tree. If you make an initial
commit, commit only documentation. Describe the outcome, who needs it, and
constraints or existing systems the Architect should know about. You can add
up to five files, each up to 5 MiB. Select **Start designing**.

Highbay saves your words and files and adds the request to **Requests and designs**. In a
new or established Highbay project, it then contacts the Architect and
starts one when needed. **Discover** opens for that request and shows when the
Architect starts, when it waits to open your request, and the checklist steps
it reports after opening it. **Project channel** shows the
conversation with the agents. If the project channel or Architect is
unavailable, the page offers **Send to Architect** on the same saved request. A
reopened tab can recover a request whose save reply was lost.

When the Architect records the scope and outcomes, select **Request a change**
beside the item you want to change. Discover shows your saved correction and its
result. The first proposal waits while a correction still needs a response. You
can replace or withdraw an open correction from the same request.

### Existing Go and Goa repositories

When you run `highbay` in an existing folder that has no Highbay project record
yet, Highbay classifies the folder before creating project state. Non-Go folders
and incomplete repository scans stop immediately with a message explaining what
to fix (including the enclosing module root when you run `highbay` inside a Go
package subfolder).

For an existing Go module (plain Go, a Goa repository with a custom layout, or a
Goa repository already following the Golden Path), **Discover** shows the
observed repository class, module path, commit, and any readiness findings:

- **Blockers** (such as no initial Git commit, a committed `go.work` or
  `go.work.sum`, or a `replace` directive that points outside the selected Go
  module) take the place of the request form. Discover names what to change.
  Select an example under a finding to read the version from the displayed
  commit. For a finding with several paths, select **Review affected paths**.
  Search the full finding with **Find a path**, or move between pages. Select
  **Back to affected paths** to return from a file to the same row. Discover
  shows symlinks as paths you can locate without opening their targets. Before
  the first commit, the pane labels files it reads from the selected folder
  **Current local file**. Commit the fix, then select **Check again**. You can keep an
  untracked copy of `go.work`. Words you already typed for a request come
  back once the blockers are gone.
- **Local Go dependencies** can live in the same repository. A root `go.mod`
  directive such as `replace example.com/shared => ./shared` uses the
  committed module in `shared/`. Discover allows independent nested modules.
- Highbay locates the Goa entry package in the commit you select using the
  [same package selection as `highbay gen`](REFERENCE.md#highbay-gen).
  For example, if the API lives in `api/public/`, the Architect edits it
  there in the draft. Build keeps that path and the evaluator imports it.
- An authored Go design can embed files from its own package. Highbay copies
  the matching files to the Architect's draft and saves the exact bytes with
  each evaluated version. Open **Before and after** to review changed files
  and short text previews.
- When an existing Goa design uses dependencies older than Highbay requires,
  **Discover** and **Current design** show each selected version and the
  version Highbay prepares for the update. Select **Prepare dependency update**
  to start a separate agent on an isolated branch. The agent uses the
  Architect settings in **Models** when available and regenerates the service
  code before committing. Highbay evaluates the committed design with the
  updated dependencies. If Goa rejects an authored example, the update shows
  the owning declaration so the agent can correct it
  on the same branch. Review the diff, design check, and test results before
  choosing **Approve and merge**.
- **Test this commit** (or **Check commit** after you move to a newer commit,
  and **Rerun tests** on a failed commit) runs `GOWORK=off go test ./...` with
  your installed Go toolchain on a copy of the selected commit to find test
  failures before you change the repository. You can run this check before
  writing a request. It runs only that `go test` check. It does not authorize
  Highbay to resolve the commit's Goa dependencies, evaluate the project's
  design, or start design. A passing result advances only a request you already
  started on that commit (never one limited to **Save request** or **Plan
  change**). A Start on an earlier commit authorizes nothing on this one.
  When the commit's service inventory already shows boundary findings, their
  review opens as soon as the tests pass, and the Start you choose there runs
  the dependency check first.
  If a required command is missing, Highbay reports which command to install.
  [Commands required by Go tests](REFERENCE.md#test-commands)
  Once Go reports a finished package, Discover shows how many packages have
  finished and any failures. **Last finished** names the most recently
  reported package and its result. A long-running test can leave this report
  unchanged while Highbay keeps answering.
  After ten seconds without an answer, Discover shows **No recent update**
  and pauses the progress indicator. During **Reconnecting**, Discover
  labels the last confirmed counts **Last update**. Highbay may still be
  running the tests, so **Stop tests** stays disabled until a fresh read
  confirms which check it can stop.
- **Start designing** saves your request, files, and selected commit first.
  You can reopen the request while Highbay checks the commit's Goa
  dependencies and runs or joins its baseline tests. If you switch commits
  while an earlier check holds up the new commit's checks or a new repair,
  Discover names that check while Highbay settles it, and Activity keeps
  showing what that check is doing. During a dependency check, Discover
  shows its current step. During **Reconnecting**, **Last update** shows
  the last step the page confirmed. **Stop dependency check** or
  **Stop tests** is available while the page is connected and the current
  server runs that check. If it started before Highbay restarted, Discover
  says Highbay can't track or stop it and updates once the check ends.
  A stopped check holds requests already started on that commit, through server
  restarts and checkouts of other commits, until you select **Restart
  dependency check** or **Restart tests**. Stopping ends only that check:
  drafting waits, but after your Start, opening **Current design** or an agent
  inspecting it can still evaluate the committed design. While a check is stopped, waiting
  for cleanup or confirmation, or blocked behind an earlier repository check,
  the request form offers **Save request** instead of **Start designing**.
  **Save request** keeps your words, files, and choices without running tests,
  evaluating the project's design, or notifying an agent—even across server
  restarts or after tests pass. From a saved request's page, **Plan change**
  sends your words to the Architect to outline scope and outcomes only; it
  authorizes neither baseline tests nor Highbay's separate design evaluation.
  Only **Start designing** (or **Start migration**) authorizes Highbay's own
  checks of the selected commit and design work. In a Goa repository Highbay
  first resolves the committed Go module dependencies: Go reads the full
  dependency graph, which can download modules, without loading packages or
  running the project's code. It then runs or joins the baseline tests. After
  they pass, it checks service boundaries, which can run the commit's design
  code (see below). If Discover names a line in the
  committed `go.mod`, open the file from the finding. Fix the line, commit the
  change, and select **Check again** in Discover. Continue with your saved
  request on the corrected commit. For a standalone migration, see
  [Return to a saved migration](#return-to-a-saved-migration).
  If Highbay cannot resolve the dependencies, check that Go can load them in
  the environment where Highbay runs. **Retry dependency check** runs the
  check again on the same commit.
  If the server restarted while that check's Go commands
  may still have been running, Discover asks you to check that they ended and
  select **Confirm commands stopped** before any other repository check
  starts. Highbay checks service boundaries using the committed list
  of services and allowed imports (`gen/highbay_imports.json`). If an existing
  Goa system design has no such list, starting design authorizes Highbay to
  run that commit's design code **on your computer with your file and network
  access** after the tests pass. The same applies to **Start migration**.
  Highbay generates the list in a temporary copy. If Highbay cannot verify
  that the service boundary check's commands stopped, Discover asks you to
  check them and select **Confirm commands stopped**. The baseline tests
  stay passed. To run the boundary check again, open the saved request and
  select **Retry boundary check**. If you changed the design, commit the fix
  and start on the new commit.
  The Architect can read your request and report what the change should cover
  while Highbay runs the checks for a started request, or after you choose
  **Plan change**. Drafting and proposing start only
  after you authorize design, the checks pass, and you finish any required
  review. If the checks pass while another commit is checked out for an
  already-started request, check out the checked commit again and select
  **Ask for a design**, or **Request migration plan** for a migration, to tell
  the Architect. A request saved with **Save request** or limited to **Plan
  change** never triggers Highbay's separate design evaluation or starts design
  automatically when tests pass; open its page and select **Start designing**
  (or **Start migration**) when you are ready to authorize that commit.
- When you start designing in a project that has no test module or configured
  evaluator, Highbay prepares `eval/` in the Architect's draft. Highbay
  resolves the test module's dependencies when it checks the design, and the
  first Build takes that module from the agreed revision. A Build keeps an existing
  Highbay test module. If another package already occupies `eval/`, move it
  and commit the change, or configure an evaluator before starting design.
- **Choose what to do first.** Discover explains the repository layout and
  offers **Compare layouts**. **Plan a move to the Golden Path** opens a
  migration preview before you enter a feature. **Start migration**
  authorizes repository checks and a proposal for preserving existing
  behavior. **Request a change** opens the feature or fix form. Choose
  **Review migration first** there to save the feature while Highbay plans
  a separate migration. You can run **Existing tests** early or let Highbay
  check the commit when you start. A repository already following the
  Golden Path goes straight to the request form when its checks have no
  import findings to review.
- <a id="return-to-a-saved-migration"></a>**Return to a saved migration.**
  Discover resumes the migration on the branch and commit you chose. Before
  the Architect frames a standalone migration, use **Stop migration** to
  return to the opening choices. The completed check results and any unsent
  feature draft stay available. If you need to move on a different branch or
  commit, stop the standalone migration first, then start on the current
  checkout. A migration saved with a feature can offer **Restart migration**
  on a newer passing commit while keeping the original feature and its files.
  Where a passing check finds no service boundary exceptions left on a Golden
  Path layout, Discover offers **Start designing** for the saved feature.
- **Review cleanup after the migration merges.** Choose **Clean up legacy
  code** to see a checked removal of superseded pre-migration files in an
  isolated working copy. Highbay runs the Go module tests and replays the
  accepted migration checks before approval. You can inspect retired files
  and confirm removal of tests, fixtures, workflows, or README files. Open
  **Review files** to read a retired file at the migration commit. **Back to
  files** returns to the same list position. **View full diff** opens the
  complete saved comparison.
  **Keep legacy code** settles cleanup without removing those files. If you
  saved a feature with the migration, start that same feature from Discover
  after deciding about cleanup.
- **Service target:** When no server or worker entrypoint is detected
  automatically, Discover lets you choose per request whether to adopt an
  existing `main` package or add a new Goa service (pure libraries default
  directly to adding a new service).
  If you select an existing program, the proposal shows which service will
  use it and where the Builder will add the implementation. Open the existing
  command's file list to read its files at the commit the Architect inspected.
  Your agreement lets the Builder update that program and add the implementation.
  When a new service follows your repository's layout, the proposal shows
  where its source and command will go before you agree.
- **Failing baseline, isolated repair, or newer commit:** If baseline tests fail
  and Go reported named failures, the failure notice shows the first failing
  test inline so you can open its saved output and checked source in one click.
  Select **View test results** to see all reported tests grouped by package.
  Filter by package and choose a failed test to read its saved output and the
  reported line or test declaration from the checked commit. Select the
  file path to expand a source excerpt to the full checked file.
  Use **All failed tests** to return to the same row. Choose **Full check log**
  for every retained line, including package errors when the check has no
  named failures. The log options let you find or
  copy saved output. Highbay shows how much the original capture omitted
  when it was truncated. In a repair, choose **View starting test results** to
  reopen the check that prompted it. This action also appears under **Earlier
  repair** when a later repository check is current and the saved request is
  scoped to the repair's starting commit or merged fix. To fix the tests
  yourself, commit the fix. The new commit appears automatically in Discover.
  Select **Check commit** to run its tests, then select **Start designing** once they pass.
  If you fixed the test runner and the committed code is the same, select
  **Rerun tests** on the current failure. Highbay runs that commit's
  tests again with your file and network access. The earlier output and
  source stay available. If the passing run finds service boundary issues,
  review them before continuing.
  Select **Prepare a fix** to start a dedicated repair worker in an
  isolated branch and worktree. Discover opens **Agents**
  on desktop when it sees the repair worker. Closing the panel saves your
  preference. On a phone, select **Agents** to see the worker.
  Before you start design, you can also select **Plan change** on the request
  form (or on an eligible saved request) unless you chose **Review migration
  first**, which offers **Save request** instead. While a migration is saved,
  **Plan change** is available only while the current commit's tests fail.
  **Plan change** notifies the Architect once to read your request, and any
  failing test output, and report what the proposal will cover—system scope
  and outcomes you can correct inline before drafting—without running
  repository checks or committed design code. During a service import review,
  **Plan change** leaves the exceptions undecided; your Start decides them.
  Passing tests alone never start design for a plan-only request:
  open the request once tests pass and choose **Start designing** to continue
  with the recorded plan on the same commit. If you had already started the
  request on that commit while its tests fail, choosing **Plan change** on
  its page notifies the Architect early while keeping your earlier start
  authorization so design starts automatically once checks pass. A **Plan
  change** chosen while the tests fail stays a plan if they pass before it
  reaches Highbay. If the commit changes first, Highbay refuses the request
  without saving or waking an agent and keeps your draft and choices intact so
  you can review and choose again. If Highbay could not confirm the Architect
  notice, select **Retry request delivery** on the request's page; once the
  tests pass it appears beside **Start designing** and sends only the plan.
  If tests also fail on a newer commit, the saved request shows those results
  and lets you choose **Plan change** on that commit or fix the tests first.
  The repair may change only the selected module. It can use a nested module
  with its own `go.mod`,
  such as a local `replace` target, but not change it, because the selected
  module's tests never run that module's tests. Highbay checks the candidate's
  tests and verifies that the starting commit's test packages were checked
  against the fix. One execution supplies both results when the tests and fixtures
  are identical. Changed tests or fixtures require a separate run with the
  originals. While Highbay checks a repair, Discover and Activity show what
  the active run is doing and the test package counts it has reported.
  Discover also shows the last finished package and its result. A separate
  run of the original tests starts its own count and labels its package
  **Last finished in original tests**. Discover shows the saved evidence and
  counts changed files by category.
  Select **Review files** to search the checked paths. Open a file to compare it
  with the starting commit. **Back to files** returns to the same search and
  row. Select **Open complete file** to read the checked version,
  including lines outside the changes. For a deleted file, this opens the
  starting version. A large diff can still have a readable complete file.
  From the file list, select **View full diff** to read the full saved patch
  with a heading for each file. Select **Raw** to read the loaded patch text.
  When a repair, dependency update, or legacy cleanup review has a missing or
  unreadable diff, select **Restore diff**. Highbay recreates the comparison
  from the checked commits and reopens it using the saved test and Story
  results. If the commits are unavailable, restore access to them and retry.
  If Highbay couldn’t confirm the restore, select **Check restored diff**.
  You can still review individual files while the saved diff is unavailable.
  Approve the fix to fast-forward your local branch. Confirm that you reviewed
  the changes whenever tests or fixtures changed or original tests did not pass.
  Discover marks the result **Fix merged**, returns to **Ready to start design**
  on your saved request, and keeps the original test output available if those
  tests did not pass against the fix. Choose **Start designing** or **Start
  migration** explicitly on the new commit. When the Architect already recorded
  scope and outcomes on an earlier commit (or without one), starting design on
  a new commit marks the request **Recheck plan** (**Work** and the request
  page explain that the code changed and the Architect needs to check your plan
  again before design starts); Highbay waits until the Architect confirms or
  updates the scope and outcomes on the new commit before drafting continues.
  **Discard** stops the agent and keeps its working copy, branch, and any
  uncommitted or ignored files. Open **Discarded repairs** in **Work** to find
  the folder or reopen the same attempt. This also applies to **Discard cleanup**.
  You can still inspect a cleanup you later skipped or merged. When Work can
  verify the original copy, choose **Move to Trash** to move the folder to the
  project server user's system Trash. The branch stays in your repository. If
  Work cannot verify the original copy, choose **Remove from list** to clear
  the entry and leave the folder and branch alone. If the reply is interrupted,
  **Check discarded repairs** refreshes the list.
  If a repair check stops during testing, Discover shows the package failures
  Go confirmed and keeps the saved output. Approval stays unavailable until
  both checks finish.
- **Service boundary exceptions:** When the checked code violates a service
  boundary policy, Discover pauses drafting and shows **Service boundary exceptions**
  (**Review boundaries** on a draft, or **Review existing service boundaries** on a saved
  request). Before the choices, each rule shows an example you can open. Select **Review affected
  files** to browse all affected files, choose a rule, or search the full
  selection with **Find a file**. Opening a file shows its findings and the
  source the check read, with each refused import highlighted. Select **Back to
  affected files** to resume the same search and page. Select **View check output** to read every
  `Service import` line and the test output the check recorded, or **See which
  policies Highbay enforces** to open
  [Policies Highbay enforces](POLICIES.md#service-imports-and-clients). On a
  request, choose **Fix imports first** to keep your feature request queued
  while the Architect opens a separate migration change for your review.
  Before you write a request, Discover offers **Fix imports first** and
  **Request a change** below the findings. There, **Fix imports first** opens
  a preview of the migration, and nothing starts until you choose **Start
  planning boundary fixes**. Discover offers it only when every finding is in
  a file a designed service owns; otherwise it names the files no service owns
  and links to how to assign them. Or keep the exceptions: choose **Keep and
  start design** on a request, or submit the form that **Request a change**
  opens with **Keep exceptions and start design** (**Keep exception and start
  design** for one). That form names the commit it keeps them on. If the
  commit or its check changes before you submit, Discover asks you to review
  again and keeps your words. Either way, only those exact reviewed
  service-source occurrences stay (`N boundary exceptions kept at last review` on **Your request**),
  and Highbay blocks new or moved imports, edits to files refused as a whole
  by location, and client signature, external mock, missing-client, or local
  `replace` violations. A build cannot bring back an import missing from its
  starting commit. Fresh projects and modules with neither a service
  inventory nor a system design to generate one enforce the rules with no
  exceptions. If a rerun asks you to review the same commit after the Architect
  received the request, choose **Keep existing exceptions** to confirm that
  check and continue the saved request. If the repository moves to a new commit
  before the project's first change merges, start the request again on the new
  commit to check and confirm it, including a request that already has a
  proposal.
- After the first change merges, the project no longer needs setup. A request
  you saved earlier shows what **Start designing** sends now: the current
  commit, and whether its saved service still applies. A migration you
  authorized for a saved request, and that has not opened yet, runs the new
  commit's checks on its own card and keeps their results there, including
  any service import findings on that commit. Start the request again once
  they pass; the migration then covers those findings. If the migration's folder no longer holds the
  Go module you approved it for, the card names that module; restore it on the
  migration's branch to continue.

In an attached coding session using `/highbay` or `$highbay`, `begin_change`
saves your request and opens it for the Architect. Finish any baseline
check, boundary review, or service selection in Discover before the Architect
saves its first proposal. Until the project's first change merges, the
Architect can plan each request from the committed files but runs no design
code for it until you choose **Start designing** on that request in Discover.
It then designs the same request, with your words as you gave them. Another
request's Start does not stand in for it.

Before starting, open **Design agents** to choose the coding client, model, and
effort for the Architect and Skeptic. Highbay checks which clients are installed
before you start. It reads model choices and sign-in status when you open the
picker or **Models**. The Architect starts when needed after the request is
saved. The Skeptic uses its choice when there is a proposal to review.
Open **Models** to read what **Skip permission prompts** allows for that client
and change the permission setting for its next managed start. Turning it on
applies to that client only: after you choose another client, the role starts
with permission prompts until you turn the setting on there, and choosing the
first client again restores it. If Highbay finds no installed client, install
one and select **Check installed agents**.

Open the project name to return to the project list and start another request.
Open **Your request** to read your original words and files while you follow
the design. When a saved request waits for your choice, such as the boundary
review or where Highbay should start, Discover shows the choice first and
**Your request** beside it, or below it on a narrow screen, where **Read your
submitted request** takes you. Open **Project channel** to read the agents' messages, pick or
mention a recipient with `@`,
or send a note with `Command+Enter` (`Ctrl+Enter`). From any workspace screen,
press `Command+J` (`Ctrl+J`) to open quick messaging without opening the full
dock. The Architect receives a plain note. Use `@Skeptic` or `@Tester` to
address that agent, `@Builder(billing-v2)` to address the Builder for that
service, `@Test repair` or `@Legacy cleanup` to address a repository worker,
or `@all` to address the whole channel. Clicking an agent's name
focuses its latest message in **Project channel**. To see the live session,
open **Activity** in **Agents** and choose **Open terminal** on the agent's
card. When you reply to an
Architect or Skeptic that stopped, Highbay starts a replacement to read the
reply. Builders and Testers with a current assignment can be started from
the delivery line. The browser keeps your reading position as messages
arrive, shows when your note is sent, read, or answered, and remembers unsent
words for the project.

You can also give the Architect a new request directly in a coding session
with `/highbay` or `$highbay`. The Architect saves your words through Highbay
and keeps the same request through design and review. In an empty
folder it creates the starter project. An existing project gives the
Architect a design and repository to read before drafting a proposal.

<a id="designing-a-change"></a>

## Designing a request

The Architect drafts four connected parts in its working copy.

| Part | Role |
| --- | --- |
| Story flows | Describe what starts a flow, how the system reacts, and how a person can tell it worked. |
| C4 model | Shows the people and systems involved, the service boundaries, and the calls between them. |
| Service contracts | Define the operations, data, agents, and events each service owns. |
| Design doc | Explains why the system makes each important choice and links it to the relevant code declarations. |

The Architect evaluates the four parts together before saving a proposal.
For example, if the Story says an alert triggers a notification, the
evaluation checks that the declared services and call can implement it.
The saved request links to the proposal and its earlier versions.

The submitted request shows whether the Architect has opened it and what they
are doing. Open **Design** to see the Architect’s checklist while the proposal
takes shape. **Activity** shows work happening elsewhere. It keeps your
place as agents report progress and points to arrivals outside the visible
rows. An agent who is waiting between turns of their build assignment keeps
their checklist under **Between steps**. Any other agent Highbay does not see
working shows their checklist under **Last report** and the report's time,
so an earlier report never looks like work in progress. When an agent stops,
their last report shows the saved step and time.
It stays available after you reopen the project. The panel links to live
terminals and recent posts in **Project channel**.
If the Architect stops before opening a saved request, use
**Start** in the panel to resume. **Needs you** shows questions and other
actions that require a response.

When a proposal builds on an earlier request, open **Design decisions** to see
where a choice was settled or still needs an answer. Highbay carries a choice
forward when its promise still matches. If the proposal changes that promise,
**Needs you** asks you to choose again. If it leaves the choice out, you can
remove the question or ask the Architect to restore your earlier choice.

**Agree and build** also agrees each earlier proposal the design builds on,
in order, when they are all ready. Otherwise the agreement lists what it waits
for and links to the current version of any earlier request that changed.
The Agreement panel and the last step of the Walk show the answers and choices
you are accepting and the earlier choices you are ending. If another tab saves
a different answer while you read, review that answer before agreeing. If a
choice or an earlier request changes, check the updated proposal before agreeing.
When several requests are ready together, Highbay saves them in the order
shown. If it stops partway, it links to the agreements it saved and names
where to continue. If all agreements saved but the build did not start,
retry the build from the saved agreement without agreeing again.

An agreement keeps the choices and removals you reviewed. If you change a
choice from email to text and later choose email again, Highbay shows the new
choice on proposals that rely on it. Your earlier agreement keeps the choice
you made there.
When Highbay offers **Review earlier requests**, open it to see
the exact revisions in order, including any additional request the new design
needs. Add any instructions and select **Request updated proposal**. If an
earlier design changes again, review the new source before sending. The
current proposal stays readable while the Architect prepares another one.
When a request you already agreed to follows one you have not, **Agree first**
names the request to agree to on its own. This proposal's agreement then
includes both. **Already agreed** opens the agreement you made, even when a
newer proposal for that request waits beside it.

When Highbay evaluates a draft for the open proposal, the activity panel
shows that work while you keep reading the saved design. If the checks block
agreement, use **View design checks** beside **Agree and build** to see why.
When the proposal changes an unfinished flow, the agreement action links to
that flow so you can see what Highbay will skip when it generates tests.
The proposal groups examples from those flows under **Excluded from generated
tests**. Use **Request a change** to ask the Architect to finish the flow, or
leave it unfinished when you agree to the proposal.

From the proposal or its Walk, **Ask the Architect** sends a question linked
to the design you are reading. Everyone in Project channel can read it. It
notifies the Architect and any agent you mention. Replies linked to that post
appear with the question. **View question in Project channel** opens the
original post and the conversation around it.
**Request a change** saves your words and the part of the proposal you chose.
Agreement waits for a revised proposal or until you withdraw the request in
**History**.

When the proposal includes a **System boundary**, it describes what the
project takes responsibility for and what it relies on from other systems.
Select **Where the Architect looked** to read any source notes the Architect
saved privately with the proposal. A source may document a contract for a
specific version. Deployment requires its own evidence.

### Reading Goa source

Open **Goa source** to inspect the design's saved Go files. Choose a file, jump
to a declaration from its outline, or follow a name to its definition. **Find
in source** searches across the design files. Press Command+K or Ctrl+K to open
it from the source view. **Source** in Contracts or on a selected Architecture
service opens the matching declaration in the design you were reading. Open a
saved revision to read the files as they were at that revision.

### Editing the design document

Open **Design doc** on the current proposal. Use the pencil beside a paragraph
to edit it in place, or open **Markdown** to edit the authored text of the file.
Highbay saves the words as a pending update. Generated sections stay readable
while you edit. **Copy path** gives you the proposal's editable file for your
own editor. Select a passage and use **Ask Architect**. The dialog shows the
passage that will accompany your question. Everyone in Project channel can
read both. The message includes the address of the revision you were reading.
That address still opens the same revision after a newer one is saved.

When the current design has already been agreed, **Edit document** opens the
editable text. **Read agreed design** returns to the saved version.

Open **History** from any tab in **Design** to follow
what Highbay has saved. **Activity** also shows each update waiting for the
Architect or being applied. Select **Review answers** to reopen the exact
answer you saved.

A requested change holds Agreement until the Architect includes it in a
proposal or you withdraw it. In **History**, the name of the requested part
opens the version you reviewed. **View resulting version** opens the
proposal that includes the change.

A saved update waits until the Architect takes it. If the update still needs
the Architect after five quiet minutes — five minutes since Highbay first
observed the update and since the Architect's last Highbay operation —
Highbay can send one reminder in Project channel, including when the
Architect took the update and stopped before applying it.
Use **Ask in Project channel** to follow up if you're still waiting.

You can cancel an edit while it is pending, waiting for an answer, or blocked
by a constraint.
If a saved edit, undo, or request to update the proposal overlaps with changes
in the current proposal, choose **Review conflicting files** (from the proposal
or **History**) to open the side review pane. It lists every overlapping file
together with whether its starting copy updates, replaces, adds, leaves empty,
or deletes the file. Select a file to inspect **Changes from current proposal**,
comparing your current proposal with the **Starting file** the Architect will
receive. Use **View** to open **Starting file**, **Current proposal**, or the
**Before** and **After** versions of each source that changed the file. Large
files open in pages so you can read the full text. For a proposal refresh with
earlier requests, incoming edits replace yours on conflicting lines (Highbay
applies project changes first, then changes from earlier requests in order).
Continue with those starting files—and before
agreeing, check that the new proposal keeps the edits you want or select
**Request a change**—or stop the request to record it as **Not applied** in
History and keep the current proposal unchanged.
An applied update links to the design it produced. **Undo** requests a reversal
of one update in the current design, which may have changed since. This also
works for an update on a declined proposal, for example after you restore that
version and want to drop one of its edits. If the current design changed the same
text, you review the conflict first. The Architect returns the reversal as a
proposal for you to read. **Restore this version** requests a new proposal based on that
version. If another update changes the proposal first, the restore appears in
**Needs you**. Cancel it, review the newer design, then request the restore
again. The agreed design and its build keep their saved addresses.

<a id="decisions"></a>

### Questions

When a choice affects behavior, the Architect links a **question** to the
affected flow or step. For example, if a notification recipient has
muted a channel, should an escalation still reach them? The Architect
shows the alternatives and records your choice as a **design decision**.

When a proposal has open questions, the **Design** overview shows the first
question. Select an option to send it. Use **See what changes** to preview an
option's effect before choosing it, or enter your own words and select **Send**.
The preview lists each change in words. When the diagram shows the box or call
that a change is about, select the change to find it there and read its details.
If the diagram leaves out a proposed call, that item explains why.
A question that is not linked to a flow says above its options that everyone
in Project channel can read your answer and that choosing an option posts it
immediately. Your answer notifies the Architect. The post quotes the question
and a chosen option as text, so a mention in them notifies nobody; a mention in
your own words notifies that agent.
The answer appears where the question was, and the next open question appears
below it. The activity panel shows when the Architect can take the work.

Use **Change** beside a waiting answer, edit it in place, and select
**Save answer**. If another tab saved a different answer while you were
editing, compare both answers and choose **Keep saved answer** or
**Replace with your answer**. If your first submission arrives after the
question was answered, use **Review saved answer** to compare it with yours.
If the Architect has already taken the answer, Highbay asks whether you want
to send another answer after that work.
In **Activity**, select **Review answers** beside a waiting update to reopen
its receipt.

Closing an editor keeps your unsent words or choice. Select **Unsent change ·
Open** to resume the draft, or select **Discard draft** inside the editor to
remove it. Select **Undo** to bring a discarded draft back. You can undo until
you answer, edit or discard again in the same place, or leave the page. Undo also
ends when a newer proposal opens.

After the Architect applies the answer, open the changes from its receipt.
For example, **View 3 changes** opens links to three places in the saved
design. You can also open the full result in **History**.
If the current proposal still asks the same question, **Send as a new answer**
submits the draft as a new update.
If the question changed, you can read and copy your original words.
If Highbay couldn't check the current proposal, select **Check proposal** to retry.

Highbay starts an independent review when the Architect saves a complete
design. You can keep reading or request a change while it runs. The Skeptic
checks the evaluated design for missed outcomes,
failure modes, trust boundaries, and choices that need an answer. The
**Independent review** summary card reports the review status. Once findings
are recorded, select the count in the proposal header or focused question,
such as **1 review finding**, to read them beside the proposal. If the Skeptic
finds a defect, the Architect repairs it and the Skeptic checks the repair on
the current proposal. Open an incomplete review from Work or the design
reading tabs. When Highbay can confirm that the Skeptic stopped or never started,
choose **Retry review** in **Overview**. You can retry even while a question
or a repair prevents Agreement. When Highbay observes that the current
Skeptic session is not connected to Project channel, **Overview** explains how
to reach it: select **Open Skeptic terminal** when Highbay manages a live
Skeptic terminal, use your original terminal for a user-started session, or
check an existing Skeptic session when no terminal is attached, and ask it to
join Project channel and check for a design review. While Highbay cannot check
the Skeptic’s status, **Overview**
reports that status without asking you to reconnect or retry.
If the Architect changes what the design does, Highbay starts a review of the
updated proposal before Agreement. The Skeptic may need to recheck a repair
that passed on an earlier proposal to verify it still works in the updated
design. If the review is still owed and the other checks pass, choose
**Agree without the Skeptic’s review** to accept the current proposal. A defect
that still needs a passed recheck prevents you from agreeing. When the Skeptic identifies a choice
only you can make, the Architect links a question for you to answer. After Highbay
accepts a review or recheck, the Skeptic posts a short outcome in Project
channel when connected. See [the agreement gate](REFERENCE.md#agreement-gate).

### Agreeing

Switch between **Overview**, **Architecture**, **Contracts**, **Goa source**,
**Design doc**, and **Before and after** (when an earlier agreed revision
exists) inside the Design studio to review the same revision without losing
your place. For example, a method exposed over HTTP and gRPC has a separate
contract for each transport, and **Architecture** lets you zoom, search for a
service, inspect details, or jump directly to **Source**. A large diagram opens
at reading size around the selected service or connection, the highlighted Flow,
or a proposed change. With no marks, it starts at an entry call when the call
label and its source fit. Closing a selection keeps your place. Choose a box or
an arrow to read its details. For example, an arrow to an event stream lists
the events that each side publishes or receives, with a link to the stream's
contract. In a narrow or short window, choose **Show details**. If the details
take the diagram's place, close them to return to the same view. Scroll to follow
the design through the system, or use **Show the whole
diagram** to fit the entire view. When a system spans multiple Stories, **All flows** and the
**Flows** page in **Design doc**
(synthesized in the browser from the evaluated Stories when the repository has
no authored `docs/design/flows.md` file) group flows under their enclosing Story
headings, and **Contracts** qualifies duplicate Area names with their Story.

Links in a proposal's **Design doc** can open Markdown from the repository
version that proposal used. Follow related links in the same reader and use
your browser's Back button to return to your place.

On the first proposal for an existing Goa project, review its architecture.
Highbay shows what the committed design already covers. Read the **System
context** drawings for the system's outside connections and the **Services**
drawings for its services and their connections. Several drawings can cover
the same system together. If a system, service, or connection is missing, ask
the Architect to show it in a drawing. If the proposed
boundaries restrict imports already in the committed code, open the affected
files to see the imports and their lines. For example, choosing a different
implementation can make a formerly shared constants package part of another
service. If the file that imports it matches the committed file, the proposal
can offer that import for review. Newly added or edited violations must be
corrected before submitting. You can explicitly accept the reviewed imports
and include the architecture with the request when the proposal offers that
choice. Ask the Architect to check the design again if Highbay could not
finish the comparison.

Choose **Review drawings separately** to open a drawing review when the
proposal shows a gap in the committed drawings. Highbay keeps your feature
in **Work** while you review the drawings. The Architect starts from the
committed design in a separate draft. The drawing review goes through
Agreement, checks, and Merge using a finished flow from the starting design.
If the project needs a list of service packages and commands or its first
Highbay test module for those checks, the proposal names the additions before
you start. Review the files alongside the drawings in the merge comparison.
If the starting design has no finished flow yet, review the drawings with
the feature that adds one.

Before merging, choose **Abandon drawing review** on the original proposal to
return to its architecture choice. Any unpublished drawing edits stay in the
Architect’s review folder. If the drawing review is in a build, take it
out of the build first. If you changed the checkout, open the proposal to see
the drawing review’s starting branch and commit. After abandoning the review,
you can ask for a fresh proposal on your current checkout. During first use,
select **Check current commit** or **Allow current commit** when Work offers
it so Highbay can finish the checks for that checkout.

After merging, open the original proposal from **Work** or **Needs you** and
choose **Continue this feature**. Check the branch and commit shown there,
including when the branch has advanced since the merge. If you merged through
Git outside Highbay, or the current checkout has no proven drawing merge,
the proposal offers to refresh the feature on that checkout. The Architect
checks the current design and sends a fresh proposal. If the checkout moves
before that proposal is saved, authorize the refresh again on the new commit.
The imports you kept in Discover stay approved while they remain in the same
files from the reviewed commit to the current checkout. Review any additional
exceptions in the fresh proposal. You can still open the earlier evidence at
the commit it describes.

Choose **Review proposal** in **Needs you** to open its Design overview.
It shows the proposal and what agreement means for the build above the
cases. Use **Walk the design** or open a specific case to see its expected
outcome, the steps that run together, and the steps that wait for them.
A sequence diagram opens at reading size. **Maximize** keeps that scale or
the zoom you chose. **Show the whole diagram** fits every step to the space
available, including when you maximize or restore the diagram.
A named branch is readable even when the Architect has written no example
for it. From a flow, open **System boundary** to see what the project owns,
or **Design doc** to read more about the design. Back returns to the link you
opened and its place on the same revision. On the last flow of the current
proposal, use the Agreement controls to decide what to build.

When a step names an agent action, open it in **Contracts** to read its
description. **Asks a person first** marks the action that waits for approval.
The step can also show that the design sends the work to another agent, to a
service, or outside the system. **Back to flow** returns to the step. At the
bottom of **Flows**, open **Other actions** to see what agents can call that
no finished flow lists yet.

When a proposal changes `go.mod` or adds checksums to `go.sum`, choose the link
beside Agreement that names the changed files, such as **View go.mod changes**.
The comparison shows the versions in the project commit the Architect worked
from and the changes the proposal asks you to accept. If Highbay cannot read
the commit or a dependency file from it, restore the item named in the message
in the project checkout. Select **Try again** when it is offered to reread the
same saved proposal.

If the current checkout has a different `go.mod`, Highbay may require an
updated proposal before a Build can use that commit. An open Build keeps
using its own project commit. Use **Agree to design** to save the reviewed
proposal without starting a Build.

Use **Request updated proposal** to send the Architect the project commit
shown with the action. If Highbay asks you to return to the checkout where
you selected an existing program, switch to that project history and reopen
the proposal. Commit any changes to files needed for the review before
requesting an update. Your earlier Agreement remains available while the
Architect prepares the new proposal. A refresh that preserves the agreed
behavior can use the existing Flow evidence. Review the new Skeptic findings,
or choose **Agree without the Skeptic’s review** when offered for the new proposal.

If Highbay can no longer read the saved proposal’s files, ask the Architect to
update the draft and publish a new proposal. If that happens after you request an
update, open **History** from the proposal and select **Withdraw request**. You
can still read the instructions you sent in History.

If another request was designed from the earlier Agreement, it may need
to be checked again before both can enter one Build. Start with the
earlier request, or set the later one aside if you want to proceed without
it. After an earlier request changes or merges, use **Request updated proposal** to
bring the project and selected earlier designs into this proposal. If those
sources overlap with the current proposal, choose **Review conflicting files**
(from the proposal or **History**) to inspect each overlapping file, its changes
from the current proposal, its starting file, and each contributing source.
On conflicting lines, incoming edits replace yours—Highbay applies project
changes first, then changes from earlier requests in order. Continue to build
from those starting files—and before agreeing, check that the new proposal keeps
the edits you want or select **Request a change**—or stop the refresh to keep
the current proposal unchanged.

If Highbay marks the review **Review incomplete**, open the proposal
from **Needs you** or **Work**. **Overview** shows how to connect the
current Skeptic or offers **Retry review** for that revision. While the
Skeptic reviews, **Needs you** shows the questions and other actions that
still need you. If **Agree without the Skeptic’s review** is available, you can
choose it on the proposal. Repairs that need a Skeptic recheck still block Agreement.

Use **Download SVG** to export the selected diagram from an agreed design.
An agreed design keeps the arrangement it was agreed with. **Architecture**, its
design documents and the exported file all show it. **Compact** places its
boxes automatically.
Once the project has a merged request or a committed Goa Golden
Path design, the project header shows **Work** and **Current design** tabs.
**Current design** opens the project's evaluated **All flows**,
**Architecture**, **Contracts**, **Goa source**, and **Design doc** views.
In **Architecture**, choose a diagram by its authored title. Untitled diagrams
use their view type, such as **System context** or **Landscape**. Names that
would appear more than once receive numbers in the picker. **Arrange layout**
lets you move items. **Save layout** writes the arrangement to
`diagram/layout.json` in your project folder, and you commit it. Other
uncommitted changes don't prevent that. Until you save, the arrangement stays
in your browser with the commit you made it on. If the project moves to another
commit while the page is open, the page names the commit to check out to go on
arranging.

When the file's arrangement of a diagram changes after you started moving its
items, the page shows the file's version. **Preview my arrangement** shows
yours, **Save my arrangement** replaces the file's version of that diagram, and
**Discard my arrangement** removes yours from the browser. If you arrange one
diagram in two browser tabs, each tab keeps its own arrangement. A list named
**Arrangement** then lets you look at each one, and at the saved layout, before
you save or discard one.

Saving replaces the diagram's whole arrangement in the file and keeps other
diagrams. The file can have a position for an item that this diagram lacks, for
example after you switch to a branch without it. Saving removes that position,
and the page says so beside the save button. If another program changes the file
more than once during a save, the page can name a second file with another
version. Compare it with `diagram/layout.json` before you save again. Reloading
the page clears that message, but the second file stays in `diagram/`.

Until the project's first change merges, Highbay runs the
committed design only after you start a request or a migration on the current
commit. Before that, **Goa source** and **Design doc** show the committed
files, and the other views say what starts the check. When the model has a
System context diagram, the **System** page in **Design doc** adds the first
one unless the document already includes it. The image path
`diagrams/system-context.svg` refers to that System context diagram. To show a
Landscape in the document, use a Markdown image with its Model view key, such as
`![Order region](diagrams/order-region.svg)`.

In **Design doc**, **Repository docs** lists the Markdown committed at the
top of the project folder or under its `docs/`. Choose a file to read the committed text,
even when the Goa design cannot be evaluated. The Architect gets the first
paths and the folders with more documents when opening a saved request.

You agree to one exact version of the proposal and its answers. If the
Architect revises an agreed design, the new proposal waits alongside the
agreed design. You can adopt the proposal or decline it. Your design decision
carries forward if the new proposal preserves what you chose and passes its
checks. If the choice changes, you choose again.

Declining keeps your agreed design in place and stops work based on newer
proposals. Change requests and work on the agreed design stay open. A later
proposal asks again about anything you decided only on a declined proposal.
**History** keeps what you submitted.

Open a question from **Needs you** to jump straight to it in the
proposal it came from. If the proposal changes while you are answering,
open the latest proposal to continue the question with your unsent answer.
If the Architect removed the question, Highbay shows it with your saved draft.
Use **Send as a new message** to post your answer to the Architect in Project
channel, or **Discard draft** to remove the draft. The post quotes the question
and links to the proposal you answered. Highbay notifies the Architect and
anyone you mention in your answer, then opens the confirmed post in Project
channel.
If you saved a newer version of the draft in another tab, **Discard draft** keeps
it and shows its words, so you can send or discard that version. **Undo** never
replaces a newer draft either. It offers to copy your discarded words instead.
If the browser cannot clear the draft after a confirmed send, the page shows
the result and offers **Discard draft** again. Check Project channel before
sending again if delivery was unconfirmed or the draft reappears after reopening.
**Skip for now** leaves the question open. **Not now** keeps the whole
proposal for later and removes its actions from **Needs you**. Open the
**Kept for later** row in Work to recover the review or answer remaining questions.
When ordinary Agreement is available, the row says **Ready to review**.
Answering a question or receiving a newer proposal ends the deferral. On a ready
proposal, **Change** beside **Agree and build** shows who will start and their
launch choices.

When a proposal changes work in the active build, **Not now** returns to its
card under **Proposed during this build**. **Discard update** keeps the current
build as agreed. **Agree for after this build** queues that design for the
next build. **In this build** shows the requests the agents are building now.

The [change operations](REFERENCE.md#changes) describe how the user and
agents read or act on each revision.

## Building

**Agree and build** saves your agreement and opens Build when Highbay can show
the exact design you agreed to there. If the build cannot start, the Design
view shows what happened. When it offers a retry, it uses the agreement you
already saved. You can keep reading or open another view while Highbay starts
the build.
While a build is open, choose **Agree and update build** to build that design or
**Agree for after this build** to keep the current work in force. An update can
include several requests in design order. Open **Build** to see which
requests the agents are building.

Highbay generates code for the accepted design. Builders work in separate Git
working copies for affected services, and a Tester writes scenarios for the
agreed flows. **Build** presents a stage list (**Prepare**, affected service
slices, **Acceptance tests**, and **Verify**). Select a service or **Acceptance
tests** to see its own checklist, latest terminal line, and agent controls. Use
**All requests** when the build holds more requests than its summary shows.
Verification attempts, repair evidence, and recovery actions stay with the
affected row. When you update
the build, Highbay carries committed work forward and checks it against the new
design. A Builder's unfinished files stay in its working copy until it can take
the new assignment.

Select **Review files** in a service's Build row. While a Builder works, the
list distinguishes committed, staged, unstaged, and untracked changes. Open a file for its
**Current** text, or use **Committed**, **Staged**, and **Unstaged** to read
each available comparison. Select **Refresh** to read the copy again. If
the copy is on another branch or is missing the commit the service started
from, the list explains why it contains only uncommitted changes.

After Highbay checks the service, **Review files** opens its checked changes.
Open a file and choose **Diff**, **Before**, or **After**. If a check finishes
while you're reading the working files, the pane keeps your place and offers
**Open checked files**. Search by path or move between pages in either list.

If a Builder's copy holds work that blocks a branch switch, **Needs you**
opens the saved warning in **Build**. For ordinary changes, open a listed
path to inspect its current file. If Highbay cannot match it to one file,
choose **Browse current files**. The service's **Review files** button opens
the whole list. Open **Folder and branches** to find the branch and working
copy. Commit your changes on a branch you want to keep, or stash them with
untracked files. If the copy is detached, create a branch before committing.

If the assigned branch would replace ignored files, the warning counts them
beside the working copy folder. Choose **Show current ignored paths** to find
the files, then move them to a safe place outside the working copy. Other
ignored files in the same folder can stay. You can open the Builder's terminal from
the warning when the terminal is available.

If a switch left only part of the assigned checkout in place, Highbay stops
before rewriting the files or staging their contents. Save the listed working
files and any staged versions in a local backup or stash. Once your work is
safe, return the working copy to a clean checkout without forcing a switch.
A Tester retries the assignment after preserving the affected files.

Select **Check again** to update the saved review. If Git is busy, Highbay
shows the operation or lock and keeps the previous review visible. When the
obstruction clears, Highbay notifies the Builder. The service's files stay
available from its row.

While the build is paused, **Needs you** still opens the saved review. You
can inspect ordinary changes and locate current ignored paths. Resume the
build before selecting **Check again**.

### What a build adds

A build links the agreed revision, generated code, service changes, and
scenario evidence. If the project uses the standard test module, the Tester
writes scenarios under `eval/`. If the project has configured an external
verification suite, that suite supplies its scenarios. See
[Story flows and test generation](STORY_TEST_DESIGN.md) and
[how builds own their working copies](ARCHITECTURE_PLAYBOOK.md#change-cards-and-builds).

**Pause** stops the workers Highbay started and keeps their work. If a worker
is still running in your own terminal, Highbay shows it so you can stop it
there. **Resume build** continues from the saved work. If a newer project
commit conflicts with the Build's dependencies, Build stays paused and
names the project commit it can use. Save any uncommitted project edits
before checking out a local branch at that commit, then select **Resume
build** to continue with the same working copies. Later commits stay on
their branch.

A separate drawing review starts and resumes only on its original branch at
the approved commit. Save your project edits before returning to that
checkout if the branch still points to that commit. If the branch has
advanced, you can keep working on your current checkout. Open **Architecture
review** on the original proposal to see the approved branch and commit.
Before a Build starts, **Abandon drawing review** closes the separate
review and keeps the Architect's draft. If the review is
already in a paused Build, you can leave it paused to keep the active Build.
To end it, choose **Set aside** in Build, then **Abandon drawing review** on the
original proposal. The working copies and their edits remain available.

If setup stopped halfway, **Retry build setup** retries the same accepted
target.

If Highbay can't prepare the Tester's required tests, Build says what failed
and what to fix first, such as downloading the test module's dependencies on
the machine running Highbay, or space and permissions in the Tester's working
copy. Then select **Prepare tests again**: the same build continues and the
Builders' work stays. If the preparation's commands may still be running,
check that they ended and select **Confirm commands stopped**; Highbay then
prepares the tests again. While the build is paused, resume it first. If the
server stops while the tests are being prepared, nothing is recorded as
failed, and the tests are prepared once the Tester continues after the restart.

If Highbay carries out **Retry build setup**, **Run checks again** or
**Check again** but can't finish saving the result, Build says what took
effect and what is at risk, for example that restarting the computer can undo
the retry. The message stays under the button you pressed, or moves to the top
of Build once that button is gone, and a message about **Run checks again**
names the changes it checked. If the page loses the reply, it says
Highbay couldn't confirm whether the action ran, until the build shows what
happened; when the checks did start, Build opens them. Check the updated
build and use the action it offers: Highbay refuses a retry of a finished
setup, and new checks while a build is open.

When a worker Highbay started ends while it still has an unread assignment,
Highbay automatically tries once to resume it for that assignment and keeps
recovery prompts quiet while the restart is underway. If the worker still
cannot continue after that attempt, the **Build** detail pane offers **Start
the agents** (or **Open terminal** when a managed or attached worker is waiting
for input in its terminal).

## Trying prompt wording on a live target

Open the **Try it live** tab in **Validate** and press **Start locally** to run
that result on your computer. Building and starting it can take a few minutes,
and it continues if you leave the tab. Once it runs, the tab lists each
service's address, the environment, and the prompts and model in use. **Stop**
ends it. If it couldn't start, the tab says why until the next start.

Highbay runs one result at a time, so starting another one stops the first. If
the running app has changed prompt wording, Highbay lists it and asks before you
stop that app or start another result, because wording that isn't committed is
lost. Wording marked **may not be in use yet** was sent to the app, but the app
hasn't confirmed it.

You can start any result that passed, also one from an earlier version of a
build or from a build that has ended. For example, run an earlier version again
to see whether it already had a problem you just found. Highbay starts it with
the code, tests and approved service startup that its check used, and with the
model you have chosen now. The tab always says when you look at an earlier
version, and links the current one. If the result's commit is no longer in your
repository, the tab says so and the running app stays as it is.

If the app has agents, choose their model when the tab asks for one. A later
change to the model applies on the next start. An app whose tests run without a
model starts without that step.

To have a Builder try something for you in the current version, describe it in
the form on the same tab and choose the service whose Builder should do it.
Everyone in Project channel can read the request.

The Builder can try new prompt wording on the running app. When the app
accepts it, only that app changes. The reply tells the Builder how to find its
current assignment or when to wait for a notice while you review its copy.

To keep the wording, start a request in Highbay with the text you want to use,
then agree to the design, build it, and choose **Approve and merge** when
verification passes.

[Live target operations](REFERENCE.md#live-target-prompt-contract).

## Verifying the candidate

Highbay builds the candidate for the selected build target and runs its
accepted tests. **Validate** organizes the result into **Overview**, **Try it
live**, and **Evidence & runs**. Open **Evidence & runs** to see the checked
requests, the candidate and tests, and the scenarios that passed or failed.
When the run recorded a mapping to the design, the evidence names the flows and
the requests that affected them. Holdout results appear without scenario names.

If your project supplies its own service commands, the Tester prepares how to
start them. Open **Build**, select **Verify**, and review the proposed service
startup before the first run or when its inputs change. **Try it live** uses the
startup that the result's check used. A configured external evaluator starts
services itself.

If a scenario fails, the Builder uses the evidence to fix the affected
service. In **Build**, choose **Reply** beside a failed check to address its
assigned Builder. **Send** posts the check, your reply, and any attached files
in **Project channel**. **Close** keeps your draft on the check. **Check again**
starts another run for the current candidate.
**Overview** marks the current step and shows the scenario total once the test
suite declares it. The previous result stays available while the check runs.
When the check ends, **Overview** shows the new result.
Open an earlier run to compare its evidence. A run can finish after you close
the browser or add another request to the build. It still belongs to the
target it checked.

If the check’s Builder changes, choose **Open saved reply** in **Build** to read
your words and download the files you attached. The draft still shows the
Builder you originally addressed. Use **Discard draft** to remove the saved
words and files after confirming. You can then start a new reply to the current
Builder from the same check.

If the failed check leaves **Build**, open **Evidence & runs**, choose the
earlier run marked **Saved reply**, and select **Open saved reply** beside the
check. The same controls recover or discard your draft.

## Approving and merging

In **Validate**, choose **Review changes** to read what the verified result
would merge into the checked-out branch. Search for a path or page through
all changed files. Open a file and choose **Diff**, **Before**, or **After**.
**Back to files** returns to the same page and file. The list includes
accepted written tests and any diagram or design records the merge generates.

**Independent review** shows waivers and unresolved design defects for the
Agreements this result checked. **Reviewed after agreement** identifies
findings from a report submitted after you agreed. **Open design defects**
can include a defect from an earlier review that applies to the same service
or flow. When a result covers several Agreements, select a title to open its
saved agreed design. A report that arrives while **Validate** is open appears
on that result without running verification again.

**Approve and merge** records approval of that run and merges the reviewed result.
If you can still merge an earlier result, **Review changes** opens its own
comparison. A waiting enhancement
can follow this result. If a confirmed defect has a waiting fix, resolve or
explicitly set aside the fix before approving.

If the fix is waiting behind another request, **Waiting requests** in
**Build** and **Work** names both requests and shows why the earlier one
cannot be added. Review its design or choose **Set aside** beside it. When
the fix is ready, use the link in **Work** to open **Waiting requests** in
**Build**. The add action includes the ready requests as a group. Verify the
updated build again. To consider approving the verified build without the
fix, choose **Set aside** beside the fix.
Any other required fixes still need a decision. To bring a request back,
choose **Resume** under **Set aside** in **Work**.

If you agreed to an update for after the build, setting aside the version in
the build leaves the update under **Waiting requests**. Setting aside both
leaves one entry under **Set aside**, for the update.

When the merge finishes, Highbay returns to **Work** on the project page with a
merge confirmation banner naming the branch, summary, and short commit, and
linking directly to **Read merged design doc** to inspect the recorded
candidate, tests, and independent review. If the destination branch moves
before the merge completes, Highbay keeps the approval so you can review the
new branch tip before retrying **Merge**. Deploying the result is a separate
operator action.

## When an agent needs you

Open **Needs you** to find proposals to review, unanswered questions even
while the Architect is drafting their flows, agent requests (sign-in,
permission, questions, blocked terminal input, failed active sessions, and
questions agents asked you), and passing verifications. If Highbay cannot
observe an agent that owes work, **Activity** shows **Status unavailable** and
the last report if the agent sent one. **Open activity** takes you to
the agent’s recovery control in **Build** or in **Activity**. Open **Agents**
to see **Activity** and **Project channel**. Press `Command+J` (`Ctrl+J`)
from any view to send a quick message. Everyone in **Project channel** can read
the messages and attachments you send from Highbay. The notification picker
shows **Notify automatically** or the agent you chose. **Notify automatically**
uses the reply and `@` mentions, or notifies the Architect if neither addresses
an agent. Messages sent directly to you are marked **Direct to you**. Choose
**Reply in Project channel** to share your reply and notify the sender. The
shared reply leaves out the original message. In Activity, the agent's card
shows its latest project message. Choose **Reply** to answer on the card, or
**Open in Project channel** to read the message in context. Choose **Open
terminal** to see the live session and use the switcher to open another agent's
terminal. Copy selected text with `Cmd+C` on Mac or `Ctrl+Shift+C`. On Mac, hold
Option while dragging to select text when the terminal app handles mouse input.
Choose **Respond** when an agent’s terminal needs permission, sign-in, or an
answer. The pane opens the terminal beside your current page. You can also
press `Ctrl+Shift+Enter` from the page to open the next request. An attached
terminal opens read-only. Reply in the window where you started it. When
Highbay sees the agent resume, the pane shows what happened and moves to the
next request. Choose **Stay** to keep the current terminal open.
Use **Models** to choose a managed agent’s model and permission setting for
the next start, or to restart an eligible managed agent. To
limit parallel work on a new build, set **Max parallel Builders** in Models.

If a managed agent finishes its first assigned turn without using Highbay's
tools, **Needs you** links to its restart action. For example, choose **Open
activity**, then **Restart Architect**. The replacement receives the request
if it still needs to be opened. A tool call from the current agent also
clears the notice.

**Needs you** shows each question with the agent and the request it concerns.
Choose **Respond** to open the question, its background, and a reply field.
You can open the original post in **Project channel** while writing. **Continue**
reopens your draft. Your words survive a reload. Selected files stay in
the current tab, and the browser asks before you leave it. Attach the
files again if you reload. When you send, Highbay posts to **Project channel**,
records your reply as the answer, and wakes the asker. Choose **View reply in
Project channel** on the confirmation to open the posted answer. The question
clears when you reply, dismiss it, or the asker withdraws it. Choose **Dismiss**
in **Needs you**, or **Remove from Needs you** on the notification or channel
message. The message stays in Project channel.
If the question closes while you are writing, find **Unsent reply** in
**Activity** to copy your words or discard the draft. The draft also lists any
files still selected in this tab. You can open the original post
in **Project channel** when that post is still available.

## Workspace reference

Open **Agents** at the bottom right, or in the bar at the bottom of a phone,
to see work happening outside the stage you are reading. While it is
closed, it names the most urgent unfinished work, and **New messages**
opens **Project channel** at the first post you haven't read in this
browser. **Activity** and **Project channel** share the panel below the stage. Choose
an agent's name to see its work and open questions for that request. In
Build, choose a Builder or the Tester to see their work on that Build.
Choose **All activity** to return to the activity list. Activity opens at
the height its cards need, up to the height you last chose. It keeps
that height as work changes. Project channel opens tall enough for the message
composer. Returning to Activity restores its opening height. On desktop, drag
the panel's top edge to choose more room, or choose **Expand** in a terminal.
On a phone, **Open terminal** fills the screen. **All agents** returns to the
Activity cards. For **Models**, use the desktop panel header or open **Design
agents** while composing a request.

Open **Reference** (`?`) in the top bar to see what the design terms mean. When
you are reading a saved design, Reference includes examples from that revision.
Open **Support info** from Reference or the project menu to see the project
state, agent roles, and recent operations. Use **Refresh operations** to check
for changes and **Copy support info** to copy the visible details.

When Highbay needs you to reload after an update, use **Reload** in the workspace
bar or the open action dialog. Drafts saved in the browser return after the page opens.
If the browser can’t restore some text, choose **Copy unsent text** before
reloading. Attach any listed files again before sending, or choose **Keep
editing** to keep working with them in this tab. If the browser couldn’t store
how you arranged a diagram, Highbay asks before reloading loses it.

If you stopped and restarted Highbay, leave the original tab open. Run
`highbay` in the project folder to open a new tab in the same browser.
Return to the original tab to continue with your unsent words and selected
files. In a document, choose **Save edits** or keep typing to resume saving.

## Going back

Reopen a saved request from **Requests and designs** or its address in the browser. You can
ask for another proposal for the same request or submit a separate request.
The agreed design remains in use while a proposal waits. When you agree to a
new proposal, Highbay builds and verifies the new design.

## Who does what

| Actor | Responsibility |
| --- | --- |
| You | Describe the outcome, answer questions, agree to a proposal, and approve the result. |
| Architect | Reads your request and files, drafts the design, and saves the proposal. |
| Skeptic | Reviews the design independently and records findings for you and the Architect. |
| Builder | Implements and checks the affected service. |
| Tester | Writes scenario tests for the agreed outcomes. |
| Highbay | Saves requests and design versions, checks build and verification inputs, and enforces which actions each caller can take. |

### Words used on every step

A **request** is the work you ask Highbay to do. It keeps your original words
and files. A **proposal** is the Architect's design for that request. A
**question** asks you to choose how the design should work. A **design decision**
records the choice. A **build** implements the agreed designs for one or more
requests. A **verification run** checks one exact build and its test inputs.
An **approval** records which passing result you accepted for merge.

### Who may call what

The [role policy](REFERENCE.md#callers-and-refusals) lists each operation and
which credential can use it. See [the architecture guide](ARCHITECTURE_PLAYBOOK.md#who-owns-what-in-highbay)
for the owners of project sessions, stored records, builds, and verification.
