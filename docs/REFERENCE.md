# Highbay Reference

**[← Back to README](../README.md)** · **[← How Highbay Works](HOW_IT_WORKS.md)** · **[← Golden Path Architecture](ARCHITECTURE_PLAYBOOK.md)**

---

This page is for a user or an agent who needs one exact contract: a command,
an operation, who may call it, what it returns and how it refuses.
[How Highbay Works](HOW_IT_WORKS.md) explains the journey step by step.

## Terminology at a Glance

| Term | Meaning |
| :--- | :--- |
| **The user** | The project owner who submits a brief to the Architect. The user's credential can answer Decisions, confirm changes, start builds, and approve and merge results. |
| **Browser workspace** | The page at `/views` where the user submits a brief, returns to saved work, checks what needs attention, and talks to the agents. See [Views page](#views-page). |
| **The server** | The project's Highbay server: one per project folder, started by the Architect's first Highbay call or by `highbay`. It keeps the Change Cards, builds, verification runs and approvals, and it serves the operations below over HTTP and MCP. |
| **Herdr Core** | The local terminal runtime. Highbay uses `hc` to run the agents and displays their terminals in the browser. |
| **Chorus** | The local service that carries messages between you and the agents. `chorus watch` waits for the agent's next message. |
| **The Architect** (`guide`) | The agent the user talks to. It drafts and revises the design and proposes and revises Change Cards. Credentials, roles and operation tables name it `guide`. |
| **The Skeptic** (`skeptic`) | An independent, read-only reviewer. When the Architect proposes or revises a change to a system, the Skeptic reads the evaluated design and submits review notes (`submit_design_review`). Highbay prefers an agent of a different family than the Architect's for it. |
| **A Builder** (`builder`) | An agent that implements one service's hand-written code for a build, one *slice* at a time, on that slice's branch `highbay/build-<n>-<service_key>`. A build runs from zero to four Builders at once. A Builder also tries prompt wording on a live target and asks the server to verify the build's assembled commit. |
| **The Tester** (`test_writer`) | The agent that writes one scenario test per finished flow in the system's `eval/` module, in its own working copy, and reports when they are finished. |
| **System** | One repository that holds the shared design and its services under `services/<svc>/`. A new system starts without services. |
| **Story** | A description, in the system's Go design, of what the system does, written with the [Story language](../story/README.md). |
| **Area** | A group of business rules inside one service. A Story declares it with `Area` and places it in a service with `InContainer`. |
| **Flow** | One causal path through a Story. It starts with one `Trigger` and continues with `Happens` and `Reaction` steps linked by `After` and `When`. It can declare branches. A flow is *finished* when it has exactly one trigger, at least one trunk step marked `AsOutcome()`, every branch has steps and an outcome, and every step is reachable from the trigger. Each finished flow requires one test. It can still have open Decisions. |
| **Example** | A concrete case declared on a flow with `Example`: its `Input`, optional `StepValue`s, the `Expect`ed outcome and its `Kind` (`deterministic` or `model_judged`). |
| **Decision** | An open choice declared on a flow or step. Each finalized option states what the person authorizes in `Commitment(...)` and declares its structural changes or `NoStructuralChange()`. [`answer_decisions`](#answer_decisions) binds answers to the revision the person read. |
| **Review note** | The Skeptic's original observation on a specified proposal. A defect requires a passed recheck. A required domain choice needs a linked Decision. Dissent and passed checks are part of the record. |
| **Change Card** | The saved record of one change: the request, the Architect's summary, examples, preserved behaviors, the design and Story it was made from, the user's Decision answers, review notes and any approval. |
| **`request_revision`** | The SHA-256 hex digest identifying a saved Change Card revision. For agreed designs it can distinguish the owner's finalized Story choices even when the design files are identical. Previews, builds, verification runs and approvals name the revision they are for. |
| **Agreed revision** | The confirmed revision of a change, the one *in force* (`in_force: true` on builds and assignments). It stays in force while the Architect's proposed revision waits beside it. |
| **Proposed revision** | A revision the Architect saved beside an agreed change. The user may adopt or decline it. |
| **Design evaluation** | Highbay's evaluation of the design's four parts together: the Goa, Goa-AI and Pulse contracts, the C4 model in `diagram/`, the Story flows, and the design doc in `docs/design/`. Its outcome is `succeeded`, `succeeded_with_diagnostics` or `failed`; see [Design evaluation](#design-evaluation). |
| **Build** | The user's decision to build one agreed revision as the project's one open build (numbered `n`, with `taking` state `building`, `passed`, `merged` or `dropped`). It saves that revision's Story, design and confirmed examples, commits the **base commit**, gives each affected service a slice, and gives the Builders and the Tester their assignments. |
| **Base commit** | `highbay/base-<n>-g<k>`: the agreed design plus the code Highbay generates from it, for build `n` at generation `k`. A build starts at generation `g0`; a dependency update that every slice shares commits the next generation. |
| **Slice** | One affected service's share of a build. The Builder's assignment names its `implementation_dir` and, when the service owns its command, `writable_command_dir`. |
| **Assembled commit** | The commit on `highbay/build-<n>` that merges every checked slice onto the current base commit. Verification runs on it. |
| **The build working copies** | Linked Git working copies of the project: `.highbay-build` for a build with one Builder, `.highbay-build-1` to `.highbay-build-4` for parallel Builders, each on its slice's branch, and `.highbay-tests` on `highbay/tests-<n>`, where the Tester works and where Highbay commits accepted tests. |
| **Evaluator** | A test program that follows the [evaluator suite command contract](#evaluator-suite-command-contract): it declares its scenarios, runs them against the application's binaries and prints a report. Highbay generates the evaluator of a Highbay test module, such as the one the Tester works in, from that module's tests; stored verification settings name an evaluator the user maintains. |
| **Scenario** | One named test in an evaluator, such as `auto_triage_and_rollback`. A report gives each scenario's outcome: passed, failed, not run or a harness error. |
| **Tests commit** | The commit at which Highbay accepted a build's tests, or the evaluator commit named in stored verification settings. Verification runs those tests. |
| **Stored verification settings** | An evaluator the user stores with `highbay verification set`. With them, every change verifies with that evaluator and builds add no Tester. |
| **Live target** | A running copy of the application, built from a commit by the server, on which the Builder tries prompt wording. Highbay never changes an application the user runs or deployed. |
| **Hidden scenario** | A scenario whose name, inputs, checks and logs are never shown to the Builder. An evaluator marks it with the tag `holdout`; the Builder sees it only as `holdout-N`. Tests written by the Tester may not use the tag. |
| **Run directory** | The private folder that holds one verification run: its request, its state, its report digest and its full output (`executor.log`). |
| **`CP1` – `CP5`** | The checkpoint labels used in operation descriptions and the server's status lines: **CP1** agreeing the change, **CP2** previewing the architecture, **CP3** trying prompt wording on a live target, **CP4** verification, and **CP5** approval. |
| **`input_binding`** | For one tool an agent in the application uses: its generated input schemas and the fields the compiler marks as injected. It describes the declared choices, not what the running application installed. |

---

## Prerequisites

| Need | Why | How to get it |
| --- | --- | --- |
| **macOS or Linux** | Highbay runs the code the agents write (the design at each refresh, candidate builds, the candidate service, test listing, and the test program) as ordinary processes with your file and network access. Verification gives the Tester's accepted test program only `PATH`, `TMPDIR` and `HIGHBAY_BUILD_TOOLS_DIR`, the folder where `highbay up -protobuf` and `highbay up -temporal` install pinned tools; a live target also gives it a target key and a model gateway, without provider settings (see [`verify_change`](#verify_change) and [`start_live_target`](#start_live_target)). With stored verification settings, the operator's evaluator receives provider settings. Running as you, these programs can still read keys your other programs hold. `check_project` runs the project's tests natively with your Go toolchain on a disposable copy. Docker runs only declared verification service dependencies backed by an approved image (see **Docker** below). | — |
| **Go 1.27.3 or later** | `highbay` is a Go program, and the project's checks use Go. Highbay runs Goa with each module's own versions, so no `goa` binary is needed. | [go.dev/dl](https://go.dev/dl/) |
| **Highbay** | The `highbay` command. | [Install](../README.md#install) lists Homebrew, npm, shell, and Go installation. |
| **Herdr Core 0.1.22 or later** (`hc`) | Runs the agents' interactive terminals. | `highbay up` verifies and installs it if needed. |
| **Chorus 1.17.0 or later** | Carries project messages and keeps agent handles through terminal replacements. An agent receives waiting messages when it calls Chorus `read`, `send` or `join`. A running `chorus watch` exits with a one-line notice as soon as a message addressed to it arrives; whether that starts the agent's next turn depends on its coding client. If a read fails partway, remaining messages stay available. | Installed by Homebrew or npm with Highbay. `highbay up` installs it if needed. |
| **A coding agent** | The Architect helps you design a change. One installed agent family can fill every role; when another family is installed, Highbay prefers it for the Skeptic (other than the Architect's) and for the Tester (other than the Builder's). | Run `highbay up` to register Highbay with installed clients. |
| **Git 2.45 or newer**, with a name and address | Startup requires support for `--no-lazy-fetch`, so Highbay's Git reads do not download missing objects. Every build needs the project in a Git repository with a first commit and a Git name and address, with or without stored verification settings, and so does verification, which needs the build. Without stored verification settings, live targets need the repository too. Highbay records accepted tests, and any uncommitted files a working copy holds when it joins a new build, as commits under your Git identity. | Install Git 2.45 or newer on `PATH`; `git config --global user.name …` and `user.email …` configure its identity. |
| **Docker** (Docker Desktop, or another local engine on a `unix://` socket) | Only declared verification service dependencies backed by an approved image run in Docker. Baseline, Builder, repair and dependency checks run natively with your Go toolchain and need no Docker. | [docker.com](https://www.docker.com/) |
| **Temporal development server** | Only for a system whose design declares Goa-AI agents. Its generated evaluator starts one local Temporal development server per run, when Highbay verifies the system or starts a live target of it. It uses the pinned server that `highbay up -temporal` installed, and `temporal` on `PATH` when no pinned server is installed. | `highbay up -temporal`, or `brew install temporal` |
| **Redis or Valkey 7 or later** (`redis-server` or `valkey-server` on `PATH`) | Only for a system whose design declares Pulse streams or pools. Its generated evaluator starts one local server per run, when Highbay verifies the system or starts a live target of it, and gives each scenario its own namespace. Highbay never installs it and prints no installation step. When neither program is on `PATH`, the run fails with `resolve Pulse Redis: Pulse checks need redis-server or valkey-server 7 or later`; an older version fails with `version must be 7 or later`. | Install `redis-server` or `valkey-server` yourself. |
| **Protobuf compiler and Go plugins** | Only for a design that declares gRPC transports. | `highbay up -protobuf` installs the pinned versions. |

Before creating state, `highbay` checks for the browser opener (`open` on macOS
or `xdg-open` on Linux) and probes Git with `git --no-lazy-fetch version`.
`--print-link` skips the opener check. Git 2.45 introduced the required
option. Builds with the option backported also work. A refusal names the
missing opener or Git capability.

---

## Terminal and browser automation

After one-time [`highbay up`](#highbay-up), run `highbay` in a project folder to
open the browser workspace. If a coding agent is already open in the folder,
invoke `/highbay` (`$highbay` in Codex) to attach that session.

Run `highbay --print-link` in the project folder to start or attach and receive
one JSON object on stdout, `{ "url": "...", "expires_at": "..." }`. Startup
notices and the server address go to stderr. The command takes no additional
arguments. Open the URL in a browser you control. The first exchange within
two minutes grants user-page access, so keep the URL out of shared logs.
Run the command again if you need a fresh session after the link has been used or expired. A startup, authentication
or link validation error exits nonzero without printing a link.

The Architect can call [`open_views`](#open_views) to open a new session for the
user. Use [`highbay status`](#highbay-status) to read the project's current stage and
roles without opening a session. Use [`highbay stop`](#highbay-and-highbay-stop)
to stop this folder's server and its managed agents. Use [`highbay down`](#highbay-down)
to shut down all local Highbay projects and their shared services.
Use [`highbay reset`](#highbay-reset) to remove a project's saved Highbay work and start fresh.
The [team API](#team-supervision) exposes installed agent options and accepts
explicit launch choices.

## Commands

`highbay help`, `highbay -h` and `highbay --help` print the command list to standard
output and exit 0. `highbay help <command>` and `highbay <command> -h` print that
command's flags to standard error and exit 0. Every command refuses
unexpected positional arguments. `highbay stop` and `highbay reset` say they take
no arguments. `highbay verification` and `highbay promotion` print their usage line
(`highbay: usage: highbay verification set <file> | show | remove`). Other
commands report `highbay: unexpected arguments [...]`. An unknown command, such as
`highbay build`, answers `highbay: unknown command "build"; run "highbay help" to
list the commands`.

<a id="hbay-up"></a>
### `highbay up`

Run once after installing Highbay. It checks Go and Git and installs
missing or incompatible Herdr Core and Chorus with your permission. In a
terminal, press Enter to accept the `[Y/n]` prompt. In a non-interactive
session, run `highbay up --yes` to authorize installation. Homebrew manages
updates for formulae it distributes (such as Chorus). Standalone companion
downloads verify the publisher's release checksums (and macOS Developer ID
signature for Herdr Core) before replacing an executable.

The command then runs [`highbay setup -global`](#highbay-setup--global) and starts
the companion services. Both the installed Chorus command and the running
daemon must be v1.17.0 or later. If Project channel is offline because an older
daemon is still running, run `highbay up` to upgrade it with its saved settings,
even if you already installed a current Chorus command. Chorus checks the
running version again before making changes and preserves a daemon on an equal
or newer version. Watches reconnect after an upgrade.
Run `highbay` in a project folder to open the workspace.
If you added a coding agent, rerun `highbay up` and reload the client.

Run `highbay up -protobuf` to install the pinned protobuf compiler and Go
plugins for gRPC code generation. Run `highbay up -temporal` to install the
pinned Temporal development server in the same tools directory. The
generated evaluator of a system with Goa-AI agents starts that server when
it is installed, and `temporal` on `PATH` otherwise (see
[Prerequisites](#prerequisites)). These flags install
only the requested tools and print `Pinned <tool> tools are ready.` for each. Add
`-yes` when running without a terminal. No flag installs Redis or Valkey: a
system with Pulse streams or pools needs `redis-server` or `valkey-server` 7 or
later on `PATH` (see [Prerequisites](#prerequisites)).

| Setting | Effect |
| --- | --- |
| `HIGHBAY_NO_DEPS=1` | Skip dependency setup and installation. Install the Chorus version listed under [Prerequisites](#prerequisites) before running `highbay up`. |
| `HIGHBAY_NO_SETUP=1` | Skip global coding agent registration. |
| `HIGHBAY_NO_START=1` | Finish after checking and installing dependencies, before global registration or service startup. |
| `HIGHBAY_VERSION` | Select the shell installer's stable release tag. The installer defaults to the latest release. |
| `HIGHBAY_INSTALL_DIR` | Choose the shell installer's absolute binary directory. The default is `~/.local/bin`. |

The shell installer verifies and installs `highbay`, then runs `highbay up --yes`
using those settings. npm selects the binary release matching the package
version and puts the packaged Chorus executable on the command's `PATH`.

<a id="highbay-down"></a>
### `highbay down`

Stops all running Highbay project servers on this machine in order, ends and
removes Highbay-managed local agent and server terminals (preserving terminals
on remote machines added with `hc machine add` and user-attached sessions), and
stops the shared Chorus and Herdr Core background services started by
[`highbay up`](#highbay-up). To stop the current folder's project server and its
managed agents while leaving other projects and shared services running, use
[`highbay stop`](#highbay-and-highbay-stop).

If another non-Highbay Chorus swarm has online agents or local live terminals
Highbay does not manage remain in Herdr Core, `highbay down` leaves that shared
service running and prints a note. Active swarms and terminals are checked right
before calling `chorus down` and `hc server stop`; because Chorus 1.2.0 and
Herdr Core 0.1.22 expose unconditional stop commands, a non-Highbay swarm joined
or local terminal opened between that check and the stop command is stopped too.
Pass `-force` to stop both shared services regardless. With Herdr Core 0.1.22 on
macOS and Linux, checking terminals connects through `hc`, which briefly starts
a stopped core before `hc server stop` shuts it down (if a non-Highbay kept
terminal is restored as a shell on that start, Herdr Core stays running unless
`-force` is passed). If any project's state folder cannot be read or its server
fails to stop, `highbay down` finishes stopping the remaining discoverable
projects, leaves shared Chorus and Herdr Core running, and exits non-zero.
If a project starts again before terminal cleanup, the command reports the
restart and leaves that project and shared services running.
If terminal cleanup fails, the command reports the failure and leaves the
shared services running so you can retry.

| Option | Effect |
| --- | --- |
| `-force` | Stop shared Chorus and Herdr Core even when non-Highbay swarms or unmanaged local terminals are active. |

### `highbay update`

Checks the installed binary and any running server for the current project.
The command reports an available release, a restart needed to use an
already installed release, or the current version. It asks you to confirm
the selected release before installing it.

| Option | Effect |
| --- | --- |
| `-check` | Report the available release or restart and exit before installation. |
| `-yes` or `-y` | Approve the selected release without a prompt. |
| `-version X.Y.Z` | Select an exact stable release. Cannot be combined with `-check`. |

Homebrew installs update through Homebrew. If its tap offers a different
version, Highbay asks you to check again. For direct installs, Highbay
checks the archive's SHA-256 and the staged executable's version before
replacing the installed binary. Concurrent updates on the same binary
serialize. A request for a version older than the one installed is refused.

npm installations update through npm or npx so their launcher and
dependencies stay in sync. For source builds and Go pseudo-versions, the
command prints the Go installation command. The browser shows the same
manual instruction when applicable.

Installing a release never changes the build a running project server
runs, whether you install it with this command, `go install`, Homebrew or
npm. The server, and each verification run it started, keep running the
build they started with: on macOS the server runs from its private copy of
the executable, and Linux keeps the running program. A verification run that
started before an update finishes on its original build. When the server
updates itself, it checks, sets up and restarts from the exact file the
installer checked, even if another install replaces the installed path
meanwhile.

When the project server is running, the command waits for it to report the
approved version. The browser's **Update and restart** button also targets
the displayed release. The page waits for the restarted server and offers
**Reload** when new assets are ready. You can finish editing before reloading.

An update never interrupts work the project server is doing. While a check
or repair, a build being prepared, a Story refresh, a test report being
evaluated, the project's initialization, a live target or a team operation
is running, the server refuses the update, names the work and installs
nothing. When such work starts while the release is being installed and set
up, the release stays installed, the server keeps running its current
version, and the message names both versions. Update again when the work
finishes. Verification runs do not hold an update back. Once the restart
begins, the server refuses new work until the new version answers.

A coding agent that you connected to Highbay yourself, rather than one
Highbay started, keeps its Highbay connection across the update. When that
connection began before Highbay required [`program_id`](#attach_guide), the
agent's next Highbay call can fail with *`"program_id" is missing from
body`*. Reconnect the agent's `highbay` MCP server, or restart the agent,
once. Agents that Highbay started are not affected.

#### Project state across updates

Your Git repository is not tied to one Highbay build, and Highbay can adopt an
existing repository in any current build. Saved Highbay project state—changes,
builds, and working copies—is designed for the current version only before
Highbay 1.0: updating does not convert prior-format records, and another build
(newer or earlier) may be unable to read state saved by a different build.
Finish work you want to keep before updating, or wait to update until active
changes are complete. Work shows each request this version can't read and
[what to do about it](#get_workspace). If it needs a reset, run
[`highbay reset`](#highbay-reset) and submit the request again.

A build that binds the earlier requests used by each Agreement cannot open
Agreements saved by an earlier build if they depend on another request. The
earlier build cannot open those Agreements after the new build saves them
either. Before switching builds, finish that work on the build that saved it.

When a newer build still opens a record saved by an earlier build, recovery
actions added since may not be offered for that record. For example, a failure
to prepare the Tester's tests saved before v0.5.0 shows its reason without
**Prepare tests again**.

One earlier layout record needs care. Suppose you agreed to a newer version of
a change on an earlier build, and then merge the earlier version on a newer
build. That merge writes none of the positions saved on the change with
[`save_diagram_layout`](#save_diagram_layout), because the older record doesn't
tell them apart from the project's own. The project's `diagram/layout.json`
stays as it is. Before you change versions, note which boxes and routes you
want to keep. After the merge, arrange those again in **Current design** and
choose **Save layout**. Don't copy the agreed drawing over the project's file:
it also holds older positions of diagrams you may have arranged since.

Keep separate project state if an earlier build saved finalized Studio choices
before agreement IDs included them: this version requires the choices and the
saved ID to match when it opens an agreement, and an earlier build cannot open
agreements saved by this version with choice-bound IDs.

If an earlier build wrote generated files to the wrong folder because the
project folder name contains a literal backslash, end that build before
approving it. Choose **Set aside** from the first request's actions and
confirm **Set aside**. The working copies and commits stay available.
Open **Set aside**, choose **Resume** for the request, then choose
**Start build** when the agreements are ready. A new build generates its
starting commit from the project branch. **Retry build setup** reuses the
earlier build's generated commit.

If you already merged an affected build, inspect both folders in that
merge and correct any unintended changes in Git before starting a new
build.

<a id="hbay-setup--global"></a>
### `highbay setup -global`

Registers the installed executable as the global `highbay` MCP server with
`args: ["stdio"]`, and installs `/highbay` in client and shared skill folders.
MCP registration targets are Claude Code, Codex, Cursor, Antigravity,
Windsurf, and GitHub Copilot CLI. On macOS and Linux, setup also
registers MCP in VS Code's user settings when that folder exists; it writes
no VS Code-specific skill file. Setup also writes the shared
`~/.agents/skills/highbay/SKILL.md`. It detects client settings folders or
supported CLI executables, so adding a client later requires setup again.

Setup preserves other servers and settings. An unchanged registration is
left alone. Invalid or unsupported configuration stops setup and names the
file; some errors, such as JSON parse failures, include no recovery step.
`highbay up` adds advice to fix that file and rerun setup or explicitly skip it.
Earlier successful file writes remain. Run the installed
binary: a temporary `go run` executable cannot be registered for later use.
Without `-global`, setup explains the flag and writes nothing. Unlike
`highbay up`, this command starts no Chorus server.

<a id="hbay-stdio"></a>
### `highbay stdio`

The MCP entrypoint installed in coding-agent configuration. It reads
newline-delimited JSON-RPC from stdin and writes only protocol responses to
stdout. Diagnostics go to stderr. The coding agent starts it in its working
folder; users normally invoke the installed skill rather than this command.
When the coding agent closes stdin, the relay cancels pending tool calls before
it exits.

An Architect can initialize, ping, and list tools and resources without
creating project state or starting a server. The first tool call or resource
read starts or attaches to the project's server, hands over allowlisted
provider settings from its environment, and attaches the current session as
the Architect. A matching Herdr Core terminal becomes available in the browser.
The Architect calls [`open_views`](#open_views) to open the page and find the
Chorus team and channel.

Setup does not populate provider settings in the MCP registration; for Codex,
setup adds `HC_TERMINAL_ID` to `mcp_servers.highbay.env_vars` so direct CLI
spawns can forward the Herdr terminal identifier. `highbay stdio` uses the
environment and direct OS process lineage observed at bind time (omitting
inherited daemon terminal IDs and lineage when spawned by `codex app-server`,
which leaves shared-daemon sessions external) to identify an attached Herdr Core terminal.
Bare `highbay` remains the operator path for handing over settings from a known
shell environment.

The physical working folder determines the role. A folder inside
`.highbay-build`, `.highbay-build-1` to `.highbay-build-4` (a Builder),
`.highbay-tests` (the Tester), or `.highbay-skeptic` (the Skeptic, whose
folder Highbay keeps in the project's private state, outside the
repository), including nested modules, connects only as its registered
worker role. Any other folder connects as the Architect. A worker connects
to the running server before negotiating MCP or listing tools and resources.
The server supplies its own catalog and handles calls even when it comes
from a different Highbay build. Highbay matches the worker's role and
credential with its registered folder. A Builder or Tester can also connect
from the worktree root or any parent of its registered folder inside that
worktree. That directory must lead to exactly one registered worker for its
role. Assignment tools check whether the worker has an active assignment.
If a worker cannot connect, Highbay reports the connection failure to the
agent.

<a id="highbay-serve"></a>
<a id="hbay-and-hbay-stop"></a>
### `highbay` and `highbay stop`

Run `highbay` in a project folder to start or attach to its server and open a
fresh browser session. Before creating a new project record, Highbay classifies
the folder and refuses non-Go folders or incomplete repository scans without
creating operator state; if invoked inside a subfolder of a Go module, the error
names the enclosing module root. It prints the folder and server address after opening the
browser. The first start also prints
`Started a Highbay project for this folder. Moving or renaming this folder starts a new project.`
The first message to the Architect starts one when needed. See [team operations](#team-supervision).
If opening the page fails, the command reports `open project views: …` and
the server stays running.

If a server from another Highbay build is serving the folder, running
`highbay` asks that server to switch to the build you ran
([`replace_build`](#replace_build)). What decides is the file the server was
started from, its original location, such as the `highbay` on your `PATH`.
The server switches only when that file now holds exactly the bytes of the
command you ran, and only while no work is running. It does not matter how
the file got there, a release install, `go install` or a copy, or whether you
ran it by that path or a copy with another name. The server keeps its
process, open pages stay signed in, the model settings it holds carry over,
and no agent terminal is closed. Highbay prints
`Restarted Highbay with the current build.` and opens a fresh browser session.
A page that stays open reconnects by itself. When the new build changed the
page, it shows `The workspace has updated. Reload when you are ready.`, and
reloading keeps its unsent text.

- If that file holds other bytes, the command leaves the server alone. For
  example, you run `./highbay` built in a checkout while the server was
  started from the `highbay` on your `PATH`. The command prints
  `This build wasn't started: it doesn't match the copy at the project server's original location. The project is still running.`
  To switch, wait for its work to finish, run `highbay stop`, then run the
  same command again.
- A check, build preparation, Story refresh, test report, initialization,
  live prompt target, or team operation keeps the server on its build, and the
  command names the work. A verification run does not: it finishes on the
  build that started it.
- If the server cannot pass its open pages' sign-ins and model settings to
  your build, for example because the system has too little memory for them,
  or the system does not let the server run your build, for example because
  its state folder is on a volume that does not allow running programs, it
  keeps running on its build. The command says which, for example
  `This build wasn't started: the project server could not pass its open pages' sign-ins and model settings to it. The project is still running.`
  Run `highbay stop`, then the same command again.
- If the switch starts but the server stops before your build answers, the
  command says so and starts nothing. Your saved project is kept; sign-ins in
  open pages, a model chosen on the page and model settings from other shells
  are not. Run the same command again to open the project on your build. The
  command also tells you when the server came back on its previous build,
  when another `highbay` command opened the project first, and when it could
  not confirm the result within a minute.

If Highbay cannot confirm that the server switched, run the same command
again to check which build answers.

The `--print-link` command never switches builds, and Architect `stdio`
attachment requires a server from its own build. A coding session that is
already attached keeps working, and its calls reach the new build. Highbay
does not announce tool list changes, so the session sees tools that the new
build adds or removes only when its coding agent asks for the tool list
again, for example in a new session.

When a project goes 30 minutes without an authenticated request, Highbay stops
its server if it can confirm the project is idle. Requests from a visible
workspace page count as activity. Highbay keeps the server running while it
owns ongoing work, such as a build setup, check, verification, or live prompt
target. Before stopping, Highbay checks whether a finished verification still
needs a repair worker and gives the worker time to start. A running managed
agent or an unavailable view of the terminal state also keeps it running.
Run `highbay` in the project folder to open a fresh
session after the server stops. An open page keeps its unsent text available to
copy.

<a id="model-provider-settings"></a>

**Model provider settings.** Once the server answers for the project,
`highbay` hands it the request settings of each model provider whose key is set
in the current shell ([`hand_over_model_settings`](#hand_over_model_settings)).
It prints one line with the settings' names, for example

```text
Model settings held by the project server: ANTHROPIC_API_KEY, ANTHROPIC_BASE_URL (from this shell); not sent: ANTHROPIC_ADMIN_KEY. Live targets use anthropic/claude-sonnet-4-6. highbay stop makes the project server forget them.
```

A shell without a key sends nothing. An existing server keeps the settings a
previous `highbay` run handed over, marked `(from a previous highbay run)`. A
restart opens a fresh server with the settings from the current shell. A family
variable without its key is named as not sent, such as `ANTHROPIC_BASE_URL (ANTHROPIC_API_KEY is not
set)`. With nothing held and nothing left unsent, no line prints. A refused
hand-over stops `highbay` before opening the page; a value longer than 4,096
characters is refused with that limit named.

`highbay` leaves its own environment unchanged and gives it unchanged to
Herdr Core (`hc`). When `highbay` starts Herdr Core, the core keeps that shell's environment, provider variables included,
for as long as it runs, and every terminal it opens inherits it, the agents'
included, exactly as if you had started Herdr in that shell; `highbay stop` does
not change that. Chorus and the browser opener receive the environment
without any `ANTHROPIC_` or `OPENAI_` variable. Programs you started from that
shell keep what they inherited.

<a id="idle-shell"></a>

**Idle shell detection.** Highbay treats a terminal's foreground program as an *idle
shell* when both hold:

- Its executable name, with leading dashes removed, is `sh`, `bash`, `zsh`,
  `fish`, `dash`, `ksh`, `csh`, `tcsh`, `nu`, `pwsh`, `xonsh` or `elvish`, or
  the name of the user's own `$SHELL`.
- Neither of the first two arguments after the program is `-c` or a
  single-dash flag group containing `c`, such as `-lic`.

A shell started with such a command flag counts as running. By default, a live
terminal that reports no foreground program also counts as running.

When you choose **Start** for an agent or attach the Architect from an editor,
Highbay also checks Herdr Core's program state. A program that is starting or
recovering holds its role. Wait for Herdr Core to finish recovering the pane
before starting a replacement. Core can resume the agent or open an idle shell.
An unknown terminal state also prevents a new session from taking the role.

A finished terminal releases the role. If the Architect's pane recovers to an
idle shell, you can start another Architect or attach from an editor. Highbay
leaves the shell open and releases the old role labels after saving an editor
attachment. For the Skeptic, Highbay needs confirmation that the previous
session ended. If its pane is still open at a shell, close that terminal in
Herdr or reconnect the existing Skeptic to Project channel.

<a id="project-state-folder"></a>

**The project and its state folder.** A project is a folder, with or without
Git. Highbay resolves symlinks in the path and uses the nearest project record
in that folder or its parents, so running `highbay` inside a project the Architect
created with `init_project` finds the original project. Moving or renaming the
folder starts a different, empty project. Each project's private state lives
outside the folder, in
`<UserConfigDir>/highbay/operator/project-<digest>/`, where `<UserConfigDir>` is
the user's configuration folder (on macOS, `~/Library/Application Support`).
It holds the owner's account identity, one saved `127.0.0.1` port, the Change
Cards and builds (`cards/`), verification runs (`runs/`), reports
(`reports/`), agent credentials
(`agents/`), stored settings, and the running server's record. On macOS it
also holds the private copies of the `highbay` executable that the project
server and its verification runs run (`executables/`). A copy is removed
when the last of them stops, or at the next server start after a crash.
Files and screenshots attached in the browser conversation are saved in a sibling
`<UserConfigDir>/highbay/operator/attachments-<project_id>/` folder (`0700`
folder, `0600` files) outside both `project-<digest>/` and the project's Git
working tree. A new project
saves a free port that no other project of this account saved, running or not,
and keeps it. No caller chooses an
identity, address, token or storage path.

On startup and shutdown, `highbay up` and `highbay down` check this account's
private project state. The first confirmed absence of a workspace starts a
seven-day waiting period. Seeing the workspace again resets that period. A
later sweep removes the private state of an expired project once its server
and verification runs have stopped. This frees its saved port and removes
its Change Cards, verification history, chat attachments, credentials and stored settings.
Unavailable volumes, starting or running projects, active verification runs,
and checks or live targets awaiting confirmed cleanup keep their state.
Startup preserves state for live managed local terminals. Opening a project
after its workspace returns also resets the waiting period.

Highbay projects share compiled Go packages in
`<UserConfigDir>/highbay/operator/build-cache/`. Story evaluation and
generation, test-report checks, live starts and verification use that cache.
Each operation processes its current inputs and runs its checks even when Go
reuses compiled packages. Live starts
and verifications still check out the selected commits, build new output
binaries and measure their digests, and verification runs its test program.
Scratch, staging, checkouts, outputs and
evidence stay in each operation's work directory; reports are published in
the project's shared `reports/` folder. The cache survives Stop, server restart
and pruning individual runs. Go maintains its entries on this machine's local
filesystem. You can delete the shared cache while compiler operations for all
projects are idle. The next operation recreates it and builds cold.

The retained packages are trusted compiler inputs, like the Go module cache,
toolchain, executable search path and Highbay's files. Go checks a cached file's
existence and recorded size; it does not check compiled contents against the
selected source. Code running as you can plant a compiled package that a later
build links into the candidate or test program. Its report can bind a binary
the selected source would not produce; the binary digest does not authenticate
that correspondence. Deleting
this cache forces recompilation but does not authenticate the other inputs.

Before starting the server or accepting `highbay verification set` or
`highbay promotion set`, Highbay asks Git for the project's enclosing working tree
so private files stay outside it. Each read has a 30-second allowance. A read
that times out stops the operation, names `git rev-parse --show-toplevel`, and
asks you to check that Git can read the workspace before retrying the command.
A folder without a Git repository remains a valid project folder.

The command passes the discovered state folder to `highbay serve -state <dir>`.
The foreground command also accepts this explicit state folder. A server
started in Herdr inherits the Herdr core's environment. For example, settings for a declared
service dependency that uses Docker must be available to the core. The detached process
inherits its launching shell's environment. For Highbay's live target and
verification settings, the server clears inherited provider variables and
uses those the CLI hands over. Coding agents can still use the credentials
in their launch environment. See [Model provider settings](#model-provider-settings).
The server refuses a state folder that is not private to your account, holds no project,
belongs to another project folder, lies inside the project folder, or is not
named by its physical path.

When `highbay`, `highbay stop`, a settings command or a coding agent's first Highbay
tool call cannot use a project's record or state folder, the error names them
and the repair; then try again the same way. `<record>` is the
`project.json` in the project's state folder, and the folder that holds
every project's state folder is `<UserConfigDir>/highbay/operator`:

| What cannot be used | The error |
| --- | --- |
| The record cannot be read, for example because it is not a private file of this account | `the record of the Highbay project in <project folder> cannot be read: <record>: <cause>; make it a regular file of this account that only this account can read and write (chmod 600 <record>, and chown it to this account if another account owns it), then try again` |
| The record is damaged | `the record of the Highbay project in <project folder> is damaged: <record>: <cause>; restore it from a backup and try again, or move the folder <state folder> out of <UserConfigDir>/highbay/operator, then start Highbay in <project folder> again to make that project folder a new, empty Highbay project` |
| A saved agent choice names no Highbay role, or has no valid model or permission, including a permission that is absent or does not decode | `the record of the Highbay project in <project folder> has a saved choice Highbay can't start a role from: <record>: saved choice "<role>" <what is unusable>; <step>`. Each step edits only that entry and ends `leaving the rest of the record as it is, then try again`. When only the permission is unusable, the step is `in <record>, set "permission" in saved_choices."<role>" to {"type":"checks_on","value":{}}`, which keeps the role's model. When the model is unusable, the step copies that entry from a known-good copy of the record and sets the same permission. Either way the role starts with permission prompts on, and the person chooses another permission in **Models** once the project opens; no older permission comes back. A key that names no role is renamed to the role key a known-good copy uses for it; if `saved_choices` already has an entry under that key, the step keeps that entry and removes the unknown one instead. Highbay never deletes the choice or reads it as `project_default`: without a saved permission, the role would start unattended. |
| `<UserConfigDir>/highbay/operator` exists but is not a folder of this account that only this account can open; it is checked before any record is read | `prepare operator storage root <folder>: <cause>; make it a folder of this account that only this account can open (chmod 700 <folder>, and chown -R it to this account if another account owns it), then try again` |
| A project's state folder is closed to this account or owned by another, or a new project cannot list the folder that holds them | `the Highbay state folder <folder> cannot be used: <cause>; make it a folder of this account that only this account can open (chmod 700 <folder>, and chown -R it to this account if another account owns it), then try again` |
| The project's state folder cannot be created | `project state folder <folder> could not be created: <cause>; make <UserConfigDir>/highbay/operator a folder this account can write, then try again` |

**Starting, attaching and failures.** A start lock serializes simultaneous
commands. A running server is attached to only after it proves the project's
identity and reports the build it started from, the SHA-256 of its
executable. If the server runs a different build, `highbay` asks whether
project work and managed agents are idle before restarting it. When a managed
agent has run for a minute without reporting activity, `highbay` names it and
asks for permission to end it. Answer `y` while the agent is waiting for you.
Declining or running with piped input leaves the agent and server running.
The old server still checks for active project work after the approved agent
ends. You can also stop a server of any build with `highbay stop`.

A record left by a server that died is stale and is removed by the next start.
With `hc` available, the server runs in its own
Herdr terminal labeled `highbay_project=<project id>`. Without `hc`, it runs
as a detached background process and sends its output to the private
`serve-startup.log` in the state folder. Both survive the launching shell.
The output shows the address, the Change Card folder and the checkpoint
status. The `CP4` line names the verification test source.

Before starting the server, `highbay` checks that the saved port is
free. When it is taken, `highbay` starts nothing and names what holds it: the
running server of another Highbay project that saved the same port, with
`highbay: project port 52011 is held by the Highbay server of the project in
<folder>, which saved the same port, so only one of the two can run at a
time; no server was started; run highbay stop in that folder, then run highbay
here`, or otherwise another program, with `highbay: another program is
listening on 127.0.0.1:52011, the address saved for this project; no server
was started; stop that program, then run highbay (lsof -nP -iTCP:52011
-sTCP:LISTEN names it)`. When the server's terminal ends before the server
answers, for example because it cannot read its stored settings, or because
another program took the port after that check, `highbay` reads what that
terminal printed, removes the terminal, and shows the last lines (at most 20
lines and 4 KiB, with control characters removed). For a detached server that
exits before answering, it reads the startup log within the same bounds.

```text
highbay: the project server stopped while starting, and its last lines were:
  highbay: project port 52011 is occupied: listen tcp 127.0.0.1:52011: bind: address already in use; stop the program listening on it, then run highbay
```

If those lines cannot be read, the error says so and keeps the original
failure. A server still running when the startup deadline expires keeps its
terminal or background process. The error identifies the launch so you can
read its output. A taken port leaves the saved port and credentials
in place.

**`highbay stop`.** Shuts down this folder's project server in order, then
ends and removes local terminals Highbay launched for this project.
It also cleans up those terminals after the server has already stopped.
The command reports whether the server was running, how many agents it ended,
and the current change when available. It connects to Herdr Core for terminal
cleanup and can start Core if it is stopped.
User-attached terminals, other projects, and shared services keep running.

Interrupt, termination and hangup signals shut down the server and leave its
agent terminals available to reconnect. An in-place update also keeps those
terminals. A killed server is recovered by the next `highbay`. Use
[`highbay down`](#highbay-down) to stop all local Highbay projects.

**Credentials and browser access.** Each server creates a management
credential in memory and publishes it in its private running record after
binding its port; `highbay` and `highbay stop` read it there for each request,
use the literal local address without a proxy, and refuse redirects.
The server revokes the credential and removes its running record before
closing its listener.
Management can check identity and status, read team metadata, attach an Architect,
stop the server, mint a browser link and hand over the shell's model provider
settings. Application decisions use the browser session. Agent credentials
survive restarts and are removed with their agent.

`highbay` opens only the saved views address with a single-use link in the
address fragment. The link expires after two minutes and is exchanged once
for a browser session (see [Views page](#views-page)). Every response
disables MIME sniffing, and every request must use the saved host and, when
present, the server's own origin.

All processes run as the same operating system account. File permissions keep
other accounts out, not other programs of that account: a deliberate program
could read another role's credential or run `highbay` to obtain a browser link.
The roles are a separation of duties, not isolation from a malicious agent.

### `highbay reset`

Run `highbay reset` in the project folder to permanently remove the work Highbay
saved for that project. The command takes no arguments. It previews the full
project path and what it will remove, stop, move, and keep. Confirm in an
interactive terminal by entering the exact folder name. If the prompt says `Type
the folder name "shop" to confirm`, enter `shop`. Stopping the project server or its
managed agents and removing the saved project work require that exact
confirmation. The preview may finish removing verified temporary files from
idle checks. After a successful reset, run `highbay` from the original project
folder to start again. Startup looks for a saved project in that folder and
its parents, so it can reopen a parent project. Earlier Project channel
messages stay in Chorus.

The reset removes the project's saved changes, designs, builds, verification
results, questions, settings, attachments, and agent credentials. It removes
eligible Highbay-created Git working trees from its private project folders.
Your project files, including Builder and Tester working copies, stay with
their Git branches and commits. The reset stops this project's server and the
local Herdr agents Highbay started for it. Other projects and agent sessions you
started yourself keep running. Those sessions lose access to the reset project.

The Architect's draft folder, `.highbay-draft`, can hold design edits that
aren't saved anywhere else. The reset keeps it under a new name in the project
folder, so that the next design can start with a new draft. The preview names
the new folder under `Moves:`, for example `.highbay-draft-old`, or
`.highbay-draft-old-2` when that name is taken. The last line of a successful
reset gives its full path. Git ignores the folder, and Highbay no longer uses
it. Delete it when you don't need its edits. If the reset stops after it moved
the draft, the message says where the draft is. When the message says the saved
project is kept, run `highbay reset` again to finish. When it says the project
was reset but files are left, [`highbay down`](#highbay-down) removes them, as
described at the end of this section. If `.highbay-draft` is a link, a file, or
a folder without Highbay's marker, the reset stops before it removes anything.
Move it out of the project folder, then run the command again.

When a finished check left temporary files outside Highbay's private folders,
the preview adds a `Leaves:` section. It counts the checks whose files Highbay
found but could not remove, and separately the checks whose removal Highbay
could not confirm. The reset leaves those files in place and never removes a
folder it could not verify as a check's own.

When a project has open working-copy reviews, `Removes:` counts the saved
reviews that reset deletes, and a separate `Warning:` block notes that reset
removes access to Highbay recovery actions for open reviews. `Leaves:` names
the affected working-copy folders, notes that Git may still hold staged edits
inside the repository's Git directory, and lists any located earlier
restoration attempt folder paths or unlocated attempts. Reset leaves all of
those files, folders, Git worktree records, and staged edits untouched. Save
any uncommitted or staged edits and check any listed or unlocated restoration
attempt folders before confirming: if a working-copy folder is missing, later
Git cleanup such as `git worktree prune` can discard its worktree record and
staged edits.

If saved build state cannot be read, `Removes:` notes that reset still deletes
the unreadable record; it never appears under `Leaves:`. A separate `Warning:`
block states that Highbay could not check for open working-copy reviews or
earlier restoration attempt folders, that any saved reviews in that record will
be lost permanently, and to check working copies, `git worktree list`, and the
repository's Git directory for work to keep before confirming.

Before stopping live work, Highbay checks that the saved working-copy reviews
and earlier restoration attempts still match the preview. If they changed, run
`highbay reset` again to review them. Highbay checks the full scope again before
removing saved state. If a check refuses the reset after Highbay stops live
work, the refusal names the confirmed stops and what to do next. If removal
hasn't begun, the refusal confirms that the saved project and its checkouts
stay in place. Run `highbay` to reopen the project when the refusal offers that
step. Follow the refusal's instructions before retrying `highbay reset`.

Use an existing project folder or an ordinary subfolder. Highbay refuses the
command from a working folder it keeps for an agent. It also refuses to remove
a private working tree if Git cannot verify it as a linked working tree, if it
is locked, if it has uncommitted, untracked or ignored files such as a local
`.env`, if it has tracked files Highbay cannot check for changes, or if it
holds a detached commit that no Git ref keeps. Highbay cannot check tracked
files Git is set to skip, as in a sparse checkout, or more than 1 MiB of
tracked file names. Save your work before trying again. If Git cannot complete
an inspection, check that the checkout, its `.git` link, and its Git repository
are present and readable. If Git can inspect the folder but does not list it as
a linked working tree, and you know the folder is a spare copy, move it intact
outside Highbay's saved state. If a move is unavailable, verify a complete copy
outside that state before removing the spare folder. If Highbay detects a
change to the previewed scope, run the command again to review it.

Highbay can refuse to remove saved state after it has stopped the server. If
the server finishes starting an agent while it stops, Highbay stops no agent
and keeps the saved state; run the command again to review that agent. It can
also refuse after it has stopped the server and managed agents. Wait for any
verification run or project check to finish. If Highbay names a leftover live
target folder, confirm its service has stopped before removing that folder and
retrying. Highbay checks each private working tree again before removing it. If
Highbay finds new work, a replacement at the same path, or a new private
working tree, it keeps the project so you can review the changes before trying
again. If the reset stops after removing working trees, it lists the removals
Git confirmed. If Highbay could not confirm whether its saved state was moved,
run `highbay reset` from the original project folder to see the preview. Check
the full path: the preview may find a parent project. Press Ctrl+C at the
prompt without entering the folder name. If the preview does not name the
original folder, cleanup is still unconfirmed. If Highbay reports that the
project was reset but file removal was interrupted, wait until you are ready
to stop all local Highbay projects and possibly shared Chorus and Herdr Core
services. Then run [`highbay down`](#highbay-down) to finish removing the
project's saved files.

<a id="hbay-status"></a>
### `highbay status`

Run `highbay status` in the project folder or one of its subfolders.
`highbay status --json` prints `{"running":false}` when the folder has no saved
project or its server is stopped. It creates no project state or server.
If a server holds the project, the command authenticates and verifies its
project ID, directory and owner. It can read a server started by a different
compatible build. An identity or status error is reported as an error.

When running, the response includes `running: true`, `project_name`,
`directory`, `team`, `stage`, `change_id`, `change_title`,
`attention` and `roles`. Stages are `describe`, `agree`, `build`, `check`,
`approve` and `merged`. The change fields are empty when there is no
selected change. Each role's `state` names the case of the same agent state
that [`get_team`](#get_team) returns. When no change-level prompt takes
precedence, `attention` reports the first role that needs terminal input
or active error recovery using the same rule as
[`get_workspace`](#get_workspace). A worker's live terminal prompt still
appears while its build is paused. A stopped or missing worker in a paused
build needs no recovery.

#### Project management status

The management-only `GET /project/status` uses the same response fields as
[`highbay status`](#highbay-status) without the CLI's `running` flag. It can
consult Git to establish whether the open build was taken by the project
branch, including a manual merge. A status read never starts or stops agents.

<a id="hbay-init"></a>
### `highbay init`

The starter contains a Go module, root API, C4 model, empty Story, and
Markdown overview. `highbay init` resolves dependencies, generates the design
outputs, and checks the module before publishing the directory. The printed
commands commit those files and start Highbay. Describe the first task you
need the system to support to begin the first change.

The first draft adds the test module in `eval/`, and the first Build
generates service commands from the design you agree to. To start with a
runnable service and its evaluator, pass `-example`. It creates a service
that answers prices using a helper agent.

The initializer prepares the files in temporary storage on the destination's
file system and publishes them in one step. A failure or interrupt leaves
`<dir>` absent.

- `-dir <path>`: the folder to create; it must not exist *(required)*.
- `-module <path>`: the Go module path, such as `example.com/shop`
  *(required)*. Its last element names the starter and must be a lowercase Go
  identifier (`^[a-z][a-z0-9]*$`, not a Go keyword or `main`); otherwise
  `highbay init` refuses with `must end in a service name of lowercase
  letters and digits starting with a letter, other than a Go keyword or
  main`.
- `-highbay-version <version>` requires `-example`. It sets the exact
  `github.com/goadesign/highbay` version in the worked example's `eval/go.mod`.
  When omitted, the example uses the binary's exact module version or its
  [generation version stamp](#starter-generation-version).
- `-example`: create Highbay's worked example instead of the blank starter.
- `-yes` authorizes installation of the pinned protobuf tools if the starter's
  design declares a gRPC transport.

<a id="starter-generation-version"></a>
#### Generating a project with a development build

The default `highbay init` and `init_project` can create a project from a
development build. When the first draft opens, the server prepares `eval/`
using its exact published Highbay version. The worked example needs a version
during setup because it creates `eval/` immediately.

From the Highbay checkout, run the following command, substituting an exact
tag or pseudo-version for `<published-version>`.

```sh
go install -ldflags '-X github.com/goadesign/highbay/internal/buildversion.generationVersion=<published-version>' ./cmd/highbay
```

You can also install a pushed commit with
`go install github.com/goadesign/highbay/cmd/highbay@<commit>`. Go resolves
that commit to a module version, which Highbay uses ahead of the stamp.

If a project server is running, run `highbay stop` in the project folder and
restart your coding agent with the new binary available on its path. Retry
opening the draft or creating the worked example.

<a id="hbay-verification-and-hbay-promotion"></a>
### `highbay verification` and `highbay promotion`

Each takes `set <file>`, `show` or `remove` and works with or without a
running server. `set` reads a JSON file outside the project folder and its
Git working tree, refuses unknown fields and trailing data, resolves relative
paths against the file's folder, and stores a private copy; a refused file
leaves the earlier settings in place. `show` prints the stored settings;
`remove` deletes them. The server reads them when it starts, so a change takes
effect after `highbay stop` and `highbay`. `highbay help verification` and
`highbay help promotion` print each format's fields and a minimal valid file.

**Verification settings** name an evaluator Highbay runs instead of tests
written by the Tester:

| Field | Meaning |
| --- | --- |
| `candidate_repo`, `candidate_module` | The repository and module folder of the application. |
| `binaries` | Binary name to package path, one entry per program the evaluator starts, such as `{"intake": "./services/intake/cmd/intake", "commander": "./services/commander/cmd/commander"}`. |
| `suite_repo`, `suite_commit`, `suite_module`, `suite_command` | The evaluator's repository, full commit ID, module folder and program package. |
| `timeout` | A positive duration for one run, such as `"30m"`. |

With stored verification settings, every change verifies with that evaluator,
builds add only the Builder, and live targets run that evaluator. Without
them, verification and live targets run the tests Highbay accepted for the
change's current build, alongside the candidate's own programs. Runs and
reports always go to the project's state folder.

**Promotion settings** are optional: approval needs none. When they are
stored, each approval also checks the release binaries the user published:

| Field | Meaning |
| --- | --- |
| `release_dir` | A folder outside the project folder and its Git working tree. Publish each `<release_dir>/<candidate_commit>/` complete, in one rename, and do not edit it afterwards. |
| `binaries` | Distinct plain names of the release binaries in that folder. |

Approval hashes those binaries again in `<release_dir>/<candidate_commit>/`,
through one folder handle. A missing, non-regular or escaping file, or one
that differs from the binary the run verified, prevents approval. Read the
selected run's folder with [`get_verification`](#get_verification) and
publish those binaries under the candidate commit in the release folder.
Without promotion settings, an approval records no release binaries. A stored file the server cannot accept, such
as one with any other field (`suite_id`), stops the server while it starts;
the shown error ends by naming
`highbay promotion show` to see the settings, `highbay promotion set <file>` to
store them again and `highbay promotion remove` to remove them, then `highbay`.
Approval never merges or deploys.

<a id="hbay-preview"></a>
### `highbay preview`

Reads a design module into a snapshot of `go.mod`, `go.sum` and non-test `.go`
files, evaluates it, and prints the architecture as
indented JSON to standard output: `system_name`, `declarations`, C4
`containers` and `edges`, `agent_policies`, `tools`, and `stories` when the
design declares Stories. For a system, `containers` lists each service,
agent and toolset and the C4 model's people, systems and containers, and
each Story's `flows` list their steps and `complete`, which is `true` for a
finished flow. Then it writes one
summary line to standard error, such as
`highbay: "incidents": 14 container(s), 15 boundary edge(s), 1 agent policy(s), 2 tool contract(s)`
for the [Incidents example](../examples/incidents/README.md).

Run `go mod tidy` first if `go.sum` is missing. Highbay leaves relative script
aliases outside the authored design in the repository, such as `tools/format`
pointing to `tools/format.sh`. It reads only regular files for design inputs,
including assets selected by `//go:embed`. A link that escapes the module or
exposes Go inputs prevents evaluation. Highbay also refuses symbolic links
when it reads authored design files from a draft or a commit.

Preview needs no server, Change Card, or model key. Interrupt and termination
signals cancel the command. It removes its temporary folders before exiting
and names any folder it could not remove. For a system's Areas, Decisions,
and [design evaluation](#design-evaluation) diagnostics, call
[`get_studio_snapshot`](#get_studio_snapshot) for the overview and
[`read_design_detail`](#read_design_detail) for the exact entries.

- `-dir <path>`: the module's root, holding `go.mod`, `go.sum` and `design/`
  (default `.`).

<a id="hbay-diff"></a>
### `highbay diff`

Evaluates two design modules, as `highbay preview` does, at their own
dependency versions, and prints the structural `DiffResult` as JSON:
declarations added, removed and changed, dependency version changes and a
summary. It gives no compatibility verdict.

- `--old-dir <path>`: the earlier module *(required)*.
- `--new-dir <path>`: the later module *(required)*.

<a id="hbay-gen"></a>
### `highbay gen`

Regenerates the module from the current working files and replaces `gen/`
in one atomic rename. Generation starts with the `design/` package when
it contains declarations or imports. With a package comment alone or no
`design/` package, generation uses the single package declaring a Goa API,
such as `api/public/`. If the module has no API, generation can start with
a single package declaring Goa services. Two candidate entry packages
require an established `design/` package. Packages in nested Go modules
have their own generation commands.

[Adoption](HOW_IT_WORKS.md#existing-go-and-goa-repositories) applies the
same selection to the committed module the project owner chose.

In a system, generation also uses `services/<svc>/design/` and `diagram/`.
Highbay replaces each file it generates and keeps other
regular files at any depth, even in the same package as generated code.
For example, if another tool writes `gen/orders/assets/labels`, removing
the orders service keeps that file. Highbay preserves the permissions on
the files it keeps and their directories, including `gen/` itself. For
example, a private `gen/orders/assets/` stays private even if the file
inside it is readable by everyone.

Generation needs writable directories so it can remove the old tree after
the rename. If Highbay cannot preserve access, for example because a file
has an extended access control list or the new owner would differ, it
stops before replacing `gen/`. Run generation as the project owner in a
writable checkout with ordinary Unix permissions.

Commit `gen/highbay_outputs.json` with the generated code. It records the
paths and SHA-256 digests of the files Highbay generated under `gen/`.
When a path disappears from the design, Highbay removes the file only if
it still matches the recorded digest. Highbay keeps edited and unrecorded
files at paths the current design no longer generates. A first generation
without a record replaces the files the design generates and keeps other
regular files. Highbay leaves obsolete files inside a nested Go module to
that module.
If the design would write a file inside another module, generation stops
before replacing `gen/`. For example, if `gen/tools/go.mod` exists and a
new service needs `gen/tools/service.go`, move the nested module or change
the service name, then generate again.

If the record is invalid, a path is blocked, or `gen/` contains a symbolic
link or another special file, generation stops before replacing the
directory. Restore the record from version control or move the conflicting
file and rerun generation.

Highbay also updates the generated files it owns elsewhere in the module. If a
handwritten file occupies one of those paths, it reports the conflict before
changing `gen/`. If publication is interrupted after the exchange, rerun
generation to finish updating the other generated files.

On success Highbay prints `gen/ updated`, lists the files added, changed and
removed, and reminds you to check the application against the regenerated
code. It leaves `go.mod` and `go.sum` alone and names missing module
requirements so you can run `go mod tidy`.

- `-dir <path>` selects the module root. The default is `.`.
- `-yes` authorizes installation of any missing pinned protobuf tools when the
  design declares gRPC.

| The module | What generation also writes |
| --- | --- |
| Loads a Model from `diagram/`, or links a Model in a module with service designs under `services/<svc>/design/` | `diagram/design.json` for the C4 views. When the Model binds those Goa services, generation places their typed clients under each implementation's `clients/<package>/` directory. `gen/highbay_imports.json` records each service's location and the generated import paths for the [import check](#import-check). Each client has private request and result types and a `mocks/` package (`mocks/mock_gen.go`). |
| Declares agents | `AGENTS_QUICKSTART.md`, Goa-AI's guide to the design's agents and tools. Highbay replaces its parts that name commands to run with steps that use Highbay's operations, and replaces its evaluation section when the design declares no evaluation suite. |
| Declares evaluation suites in its own design | Typed packages under `gen/evals/` declare the scenario hooks and inputs. The application's evaluator command supplies the hooks and runs the suites. For a runnable evaluator that Highbay generates from a system's design, see [the system's test module](#system-test-module). |

Each kind of C4 relationship gives the caller one client package:

| The relationship | The client package under the caller's `clients/<package>/` holds |
| --- | --- |
| `Transport("http")` or `Transport("grpc")` with `Calls` naming the operations | `client_gen.go`, with error types the caller owns. |
| `Transport("mcp")` with `Calls` naming the tools | `client_gen.go`. |
| To a Pulse stream | `stream_gen.go`, with a `Publisher` interface when the caller publishes and a `Handler` interface when it subscribes. |
| To a Pulse worker pool | `pool_gen.go`, with a `Dispatcher` interface when the caller dispatches jobs and a `JobHandler` interface when it processes them. |
| To an external system | An editable `client.go`, written once when absent. Later runs read its interface and update the mock. With `Calls`, the relationship also needs one of the three transports above. |
| Without `Calls`, not to an external system, and without `Prop("clientPackage", …)` | Nothing: the relationship is only drawn. |

The package name defaults, in snake case, to the target's Goa service name
(for an external system or a Pulse stream or pool, its key);
`Prop("clientPackage", "<name>")` overrides it. Any other relationship from a
service that needs a client and lacks a transport or `Calls` is refused with
`Client relationship "<key>" needs Transport("http", "grpc", or "mcp") and Calls naming its operations`:
generation fails, and [design evaluation](#design-evaluation) reports it as a
`missing_c4_edge` diagnostic.
Two relationships of one caller to different targets or transports may not
share a package name (`Client package "<package>" in "<caller>" names distinct targets or transports. Give each its own clientPackage`).

Generation uses the Goa and Goa-AI versions that the target module resolves.
For gRPC designs it uses the pinned protobuf compiler and Go plugins to
produce `.pb.go` files in addition to `.proto` files. Install these tools
ahead of a project-server operation with `highbay up -protobuf -yes`.
HTTP and MCP generation can run without protobuf tools.
An HTTP relationship can call typed unary and server-sent event endpoints.
When a method declares both unary and streaming results, the relationship's
client opens the stream.
Multipart requests, raw request or response bodies, and streaming without
server-sent events require a caller-specific codec. Design evaluation flags
relationships that select these endpoints as `missing_c4_edge`, and
`highbay gen` refuses to generate their clients.
External mock generation needs the `Client` declaration and the names used
in its signatures. A Builder can update the adapter implementation after
generation exposes the new service contract.

An MCP relationship's typed methods accept only the fields sent as tool
arguments. Pass URL values to the generated client's `New` constructor. Those
values apply to every call made by that client. Send credentials through the
HTTP client. A tool that lets the service select a result view returns a typed
value for each declared view. Use `Toolset()` to start, observe, and complete a
tool declared with `TaskExchange`. Also use `Toolset()` from the first call when
the tool can request more input. A typed method returns an error if the tool
requests more input during the call.

For a service Highbay composes, it writes
`services/<service>/cmd/<service>/main.go` and
`services/<service>/dependencies_gen.go`. The Builder implements
`New(ctx, Dependencies)` in the service package. The factory receives the
clients selected by the design and returns the service and its cleanup
function. The generated command starts the selected transports and mounts
`/livez` and `/readyz`. It takes the reserved listener descriptors when
started by verification.

For a new service in a repository with project-owned commands, the Architect
specifies the implementation and command locations. The Builder writes both
packages in the repository's pattern. See [service placement](ARCHITECTURE_PLAYBOOK.md#service-placement).

A build's base commit holds all of this generated code: a Builder never runs
generation on a Studio slice, and [`generate_code`](#generate_code) there
only refreshes the mocks of external clients.

<a id="system-test-module"></a>

**The system's test module.** `eval/` is a separate Go module. Its `go.mod`
declares `<system>/eval`, or `<system>/eval.v0` for a system whose module path
starts with `gopkg.in/`. For example, `gopkg.in/shop.v2` uses
`gopkg.in/shop.v2/eval.v0` for its tests and keeps its `v2` parent requirement.
Highbay's Tester preparation and report check (see
[builds and assignments](#builds-and-assignments)) generate it against the
build's base commit. They write the Story table `eval/design/story_tests.go`,
the topology in `eval/gen/topology/cluster_gen.go`, and the evaluator program
in `eval/gen/cmd/`.

When the last element of the system's module path is a valid starter service
name, Highbay uses it for the evaluator command. For `example.com/shop`, the
command is `./gen/cmd/shop-evals` inside `eval/`. For a module such as
`example.com/my-service`, the command is `./gen/cmd/highbay-evals`. The
evaluator starts the programs declared in the build's design.

The evaluator declares the `scripted-model` profile when the system runs
a Goa-AI agent with scripted replies. Systems with no such agent declare
`service-test`. The result records the declared profile for promotion checks.

`highbay gen -dir eval` generates the same files from a shell when `eval/go.mod`
declares the test module and replaces `<system>` with `..`. It reads the
system's authored design at `..`, writes the Story table from the system's
finished flows, and generates `eval/gen/`. The system's generated files can
be out of date. Highbay leaves the test module's files untouched when it
refuses for either of these reasons:

- the module at `..` is another one: `the module at .. is "<module>", but
  eval/go.mod names "<system>"`;
- the system's design reports any diagnostic: `the Studio system design has
  a diagnostic (<code>): <message>`.

It then prints `The evaluator was generated. Run GOWORK=off go test ./... in
<dir> to check the acceptance package against it.`

If your existing `gopkg.in` test module declares `<system>/eval`, keep its files
in `eval/` and change the declaration in `eval/go.mod` to `<system>/eval.v0`.
Keep the replacement for `<system>` at `..`. Update suite-local imports in
the Go files you wrote to use the new path. With the design's dependencies
recorded in `go.mod` and `go.sum`, run `highbay gen -dir eval` from the project
folder to replace the old generated imports. Then run `GOWORK=off go mod tidy`
and `GOWORK=off go test ./...` inside `eval/`. Commit the test module updates
before retrying the draft.

The generated `gen/topology` package starts an isolated copy of the services
for each scenario. The Tester supplies fake handlers for outbound external
relationships through `topology.ScenarioOptions`. Goa services that the test
module's design declares, conventionally in `eval/design/externals.go`, give
those fakes typed service interfaces. Without an authored fake service, the
same option takes an `http.Handler` or a function that registers services
with a `grpc.ServiceRegistrar`, depending on the relationship's transport.
When a C4 MCP client calls a service whose MCP URL contains a required path
parameter, the options also carry that parameter. For example, a call to
Alerts at `/organizations/{organization}/mcp` uses
`ScenarioOptions.AlertsMCPOrganization`. Startup rejects a missing value.
The Tester supplies the same options for the interactive copy through
`acceptance.LiveOptions()` when the design needs these inputs. The test
module's Story table is a source file of its design, so regenerating the
module keeps the tests the table requires.

<a id="hbay-verify"></a>
### `highbay verify`

An operator tool that checks a commit without a server. It clones the
committed application and evaluator into a private work folder, builds the
application's binaries and the evaluator's program, runs
the evaluator with the caller's shell environment (unlike
[`verify_change`](#verify_change) on written tests, which gives only `PATH`,
`TMPDIR` and `HIGHBAY_BUILD_TOOLS_DIR`), writes the full report to `<report-dir>/<digest>.json`, and
prints the Builder view of the report (hidden scenarios shown only as
`holdout-N`) to standard output. Then it writes one summary line to standard
error, such as
`highbay: verification report did not pass: 1/3 scenarios passed; failed: 1, not run: 1, harness errors: 0; not passing: "production_rollback_requires_approval", "staging_rollback_succeeds" (report 4f2c…)`.
It exits 0 when the report completed and passed, and 1 otherwise.
A report that did not pass is written and printed before the command exits
non-zero; a setup or build failure prints no report. Omitting a required flag
fails with `highbay: verify requires <flags>`.

To verify the current commit of a system (module `example.com/incidents`,
with services `intake`, `correlator` and `commander`, the test module in
`eval/` and its generated evaluator `./gen/cmd/incidents-evals`) from its
repository root, pass one `-binary` per service:

```sh
VERIFY_DIR="$(mktemp -d)"
WORK_DIR="$VERIFY_DIR/work"
REPORT_DIR="$VERIFY_DIR/reports"
highbay verify \
  -candidate-repo . -candidate-commit "$(git rev-parse HEAD)" \
  -binary intake=./services/intake/cmd/intake \
  -binary correlator=./services/correlator/cmd/correlator \
  -binary commander=./services/commander/cmd/commander \
  -suite-repo . -suite-commit "$(git rev-parse HEAD)" -suite-module eval -suite-command ./gen/cmd/incidents-evals \
  -request-revision starter -work-dir "$WORK_DIR" -report-dir "$REPORT_DIR" -builder-view
```

A system whose design declares Goa-AI agents also needs a Temporal
development server, and one that declares Pulse streams or pools needs
`redis-server` or `valkey-server` 7 or later on `PATH` (see
[Prerequisites](#prerequisites)). When the caller's environment does not set
`HIGHBAY_BUILD_TOOLS_DIR`, `highbay verify` sets it to the account's tools
folder, so the evaluator starts the pinned server that `highbay up -temporal`
installed, or `temporal` on `PATH` when none is installed.

To verify your merged branch in a separate run against the tests of a build
(even if your branch also holds later edits to `eval/`), check out the merged
branch and run the command above from its repository root, with
`-candidate-commit "$(git rev-parse --verify HEAD)"` and, as `-suite-commit`,
the build's accepted tests commit from [`get_build`](#get_build). When the project uses stored
verification settings instead of written tests, run `highbay verification
show` to fill in the candidate and evaluator flags (including one `-binary`
flag per candidate binary).

| Flag | Meaning |
| --- | --- |
| `-candidate-repo <path\|url>` *(required)* | Repository holding the application. |
| `-candidate-commit <sha>` *(required)* | Full commit ID to build. |
| `-candidate-module <dir>` | Module folder inside the repository (default `.`). |
| `-binary <name=package>` *(repeatable, at least one)* | Binary name and package path, `.` or `./…`, such as `intake=./services/intake/cmd/intake`. |
| `-suite-repo <path\|url>` *(required)* | Repository holding the evaluator. |
| `-suite-commit <sha>` *(required)* | Full commit ID of the evaluator. |
| `-suite-module <dir>` | Evaluator module folder (default `.`; `eval` for a Highbay test module). |
| `-suite-command <package>` *(required)* | The evaluator program's package, such as `./gen/cmd/incidents-evals` for a Highbay test module. |
| `-request-revision <digest>` *(required)* | The `request_revision` recorded in the report. Without a Change Card, any label works if `highbay approve` gets the same one. |
| `-work-dir <path>` *(required)* | A missing or empty operator-owned folder for this operation's checkouts, scratch, outputs, evidence and Go build cache. It is kept after the run, so retrying or running again requires a new or emptied `-work-dir`. Suite evidence can name hidden scenarios: keep this folder separate from builders' working copies and do not show it to builders. Programs running as you retain your file access. Relative paths resolve from the caller's directory. |
| `-report-dir <path>` *(required)* | Where the full report is written; keep it from the Builder when scenarios are hidden. |
| `-timeout <duration>` | Limit for the run (default `0`, no limit). A stopped run prints any partial report the evaluator saved and exits non-zero; a partial report can pass. |
| `-builder-view` | Default `true`. `-builder-view=false` prints the full report and names hidden scenarios in the summary. Failures go to standard error in either view; do not show them to the Builder. |

When a run ends without completing (`checkout`, `build`, `describe`, `suite`,
`report` or `supervise`), `highbay verify` writes
`highbay: verification <failure> at stage <stage>: <summary>` followed by the
run's `executor.log` to standard error (or `highbay: read executor log: …` if the
run stopped before creating `executor.log`) and exits 1 (when a canceled or
timed-out run saved a partial report, it writes that report JSON to standard
output and the summary line to standard error first, then exits 1).
Failures during checkout, standalone dependency downloads and toolchain
lookups, and the evaluator protocol name the failed operation, its process
status when present, and the private evidence file. Their raw standard output
and standard error remain under `<work-dir>/evidence/`, including after the
command ends, so the operator can inspect the named file, pass a new or emptied
`-work-dir`, and retry. Workspace
preparation diagnostics are discarded. Compiler failures still include bounded
build-output excerpts.

#### Evaluator suite command contract

An evaluator program implements this contract with
[`suite.Main(suite.Command{...})`](../verify/suite/suite.go). Highbay's own test
layout generates it; an evaluator named in stored verification settings
implements it itself:

```go
func main() {
    suite.Main(suite.Command{
        Environment:    "sim",
        Binaries:       []string{"intake", "correlator", "commander"},
        MaxConcurrency: 4,
        Declare:        declare,
        Suite:          newSuite,
    })
}
```

A system's [generated evaluator](#system-test-module) uses
`Setup` instead of `Suite`: it starts the generated topology harness
(`gentopology.New`), which starts the infrastructure the design needs and an
isolated copy of the services per scenario, and passes it to the test
module's `acceptance.New(harness)`. Its `Binaries` are the system's
services.

1. **`--describe`.** The program prints its declaration and exits 0, without
   candidate binaries:
   ```json
   {
     "id": "incidents_acceptance",
     "environment": "sim",
     "scenarios": [
       {"id": "auto_triage_and_rollback", "tags": ["repair"]},
       {"id": "a_hidden_scenario", "tags": ["holdout"]}
     ]
   }
   ```
   A scenario tagged `holdout` is hidden in every builder view.
2. **`--artifact <name>=<path> ...`.** One flag per bound binary. The program
   checks the flags against `Binaries`, pins each binary into a read-only
   store with [`candidate.Pin`](../verify/candidate/candidate.go), runs the
   scenarios, and prints a `goa.design/goa-ai/eval.Report`. Each scenario
   starts the application with
   [`candidate.Exec`](../verify/candidate/candidate.go) and
   attaches the evidence of every binary it used, such as
   `pinned["intake"].Evidence("intake")`, which `highbay verify` compares with the
   digest it measured; missing or different evidence makes the scenario a
   `harness_error`. The Builder view then says in one fixed sentence which
   check failed; the names and digests the scenario reported stay in the
   saved report. Exit codes: `0` all passed; `1` the suite ran and a
   scenario failed; `2` the suite could not run or finish cleanly. The program
   also accepts `--scenario <id>`, or `--tag <tag>`, and `--max-concurrency <n>`
   for direct runs.
3. **`--live --artifact <name>=<path> ...`** *(optional)*. Starts the
   application for a live target and is never used by verification. The
   program reads the live key from `HIGHBAY_LIVE_TARGET_KEY`, calls
   `Command.Live`, prints one line `{"url":"http://127.0.0.1:<port>"}`, and
   serves until interrupted or until the target ends. A program without
   `Live` exits 2 with `this evaluator suite does not support --live`.

For a complete example, see the Incidents example's test module:
`examples/incidents/eval/acceptance` and its generated
`examples/incidents/eval/gen/cmd/incidents-evals`.

<a id="hbay-approve"></a>
### `highbay approve`

An operator tool that checks a saved full report against explicit promotion
facts and prints a JSON summary (`report_digest`, `binding`, `counts`). It
exits 0 when the report passed and matches every flag, and 1 otherwise. It
records nothing, contacts no server, and merges and deploys nothing.

| Flag *(all required)* | Meaning |
| --- | --- |
| `-report <path>` | A full report written by `highbay verify`. |
| `-candidate-commit <sha>` | The commit being promoted. |
| `-request-revision <digest>` | The revision the report must name. |
| `-suite-id <id>`, `-suite-commit <sha>`, `-environment <env>` | The evaluator and environment the report must name. |
| `-artifact <name=sha256>` *(repeatable)* | Each binary's 64-hex-digit SHA-256 digest. |

<a id="hbay-version"></a>
### `highbay version`

Prints the module version the binary was built from, or `(devel)`.

---

<a id="mcp-tools--resources"></a>
## Callers and refusals

The server serves every operation as an HTTP route and, for agents, most of
them as MCP tools at `POST /mcp`, on its `127.0.0.1` address. Each request
carries a credential, and the credential fixes the caller's kind:

| Caller | Credential | What it is trusted with |
| --- | --- | --- |
| The user | A browser session from the workspace | Submitting briefs, answering Decisions, agreeing changes, building, approving, diagram layouts, the live target and its model, and the agents' conversation, startup, and terminals |
| The Architect (`guide`) | Its agent credential | Writing the design and proposing and revising changes, and creating the project |
| The Skeptic (`skeptic`) | Its agent credential | Reading the evaluated design and submitting review notes |
| A Builder (`builder`) | Its agent credential | Code, checks, live targets and prompt drafts, and asking for verification |
| The Tester (`test_writer`) | Its agent credential | Reading its test assignments and reporting them finished |
| Management | The server's local management credential | The server and its team, never a change |

One table decides which caller may call each operation. It governs HTTP
calls, MCP calls and MCP discovery, so an agent's tool list shows only what
its role may call. Every resource belongs to the project's owner, the
operating system account that created the project; the user and the agents
all act for that owner.

| Operation | User | Architect (`guide`) | Skeptic | Builder | Tester (`test_writer`) | Management | Offered as |
| --- | :---: | :---: | :---: | :---: | :---: | :---: | --- |
| [`list_changes`](#list_changes) | ✓ | ✓ | ✓ | ✓ | | | MCP tool and HTTP |
| [`get_workspace`](#get_workspace) | ✓ | | | | | | HTTP |
| [`wait_for_changes`](#wait_for_changes) | ✓ | | | | | | HTTP |
| [`get_change`](#get_change) | ✓ | ✓ | ✓ | ✓ | | | MCP tool and HTTP |
| [`submit_brief`](#submit_brief) | ✓ |  | | | | | HTTP |
| [`run_baseline_check`](#run_baseline_check) | ✓ |  | | | | | HTTP |
| [`rerun_baseline_check`](#rerun_baseline_check) | ✓ |  | | | | | HTTP |
| [`retry_check_cleanup`](#retry_check_cleanup) | ✓ |  | | | | | HTTP |
| [`confirm_check_stopped`](#confirm_check_stopped) | ✓ |  | | | | | HTTP |
| [`stop_repository_check`](#stop_repository_check) | ✓ |  | | | | | HTTP |
| [`retry_repository_check`](#retry_repository_check) | ✓ |  | | | | | HTTP |
| [`get_baseline_test_failures`](#get_baseline_test_failures) | ✓ |  | | | | | HTTP |
| [`get_baseline_test_source`](#get_baseline_test_source) | ✓ |  | | | | | HTTP |
| [`list_repository_finding_files`](#list_repository_finding_files) | ✓ |  | | | | | HTTP |
| [`get_repository_finding_file`](#get_repository_finding_file) | ✓ |  | | | | | HTTP |
| [`list_service_import_files`](#list_service_import_files) | ✓ |  | | | | | HTTP |
| [`get_service_import_file`](#get_service_import_file) | ✓ |  | | | | | HTTP |
| [`list_proposal_import_files`](#list_proposal_import_files) | ✓ |  | | | | | HTTP |
| [`get_proposal_import_file`](#get_proposal_import_file) | ✓ |  | | | | | HTTP |
| [`start_test_repair`](#start_test_repair) | ✓ |  | | | | | HTTP |
| [`approve_test_repair`](#approve_test_repair) | ✓ |  | | | | | HTTP |
| [`discard_test_repair`](#discard_test_repair) | ✓ |  | | | | | HTTP |
| [`reopen_discarded_repair`](#reopen_discarded_repair) | ✓ |  | | | | | HTTP |
| [`get_test_repair_diff`](#get_test_repair_diff) | ✓ |  | | | | | HTTP |
| [`recover_repository_diff`](#recover_repository_diff) | ✓ |  | | | | | HTTP |
| [`get_test_repair_file`](#get_test_repair_file) | ✓ |  | | | | | HTTP |
| [`get_test_repair_file_source`](#get_test_repair_file_source) | ✓ |  | | | | | HTTP |
| [`list_build_ignored_collision_paths`](#list_build_ignored_collision_paths) | ✓ |  | | | | | HTTP |
| [`list_build_working_copy_files`](#list_build_working_copy_files) | ✓ |  | | | | | HTTP |
| [`get_build_working_copy_file`](#get_build_working_copy_file) | ✓ |  | | | | | HTTP |
| [`list_service_commit_files`](#list_service_commit_files) | ✓ |  | | | | | HTTP |
| [`get_service_commit_file`](#get_service_commit_file) | ✓ |  | | | | | HTTP |
| [`get_test_repair_assignment`](#get_test_repair_assignment) |  |  | | | | | MCP tool and HTTP (`test_repair` worker) |
| [`check_test_repair`](#check_test_repair) |  |  | | | | | MCP tool and HTTP (`test_repair` worker) |
| [`start_repository_brief`](#start_repository_brief) | ✓ |  | | | | | HTTP |
| [`start_saved_repository_brief`](#start_saved_repository_brief) | ✓ |  | | | | | HTTP |
| [`continue_repository_design`](#continue_repository_design) | ✓ |  | | | | | HTTP |
| [`begin_migration_change`](#begin_migration_change) |  | ✓ | | | | | MCP tool and HTTP |
| [`skip_legacy_cleanup`](#skip_legacy_cleanup) | ✓ |  | | | | | HTTP |
| [`start_legacy_cleanup`](#start_legacy_cleanup) | ✓ |  | | | | | HTTP |
| [`approve_legacy_cleanup`](#approve_legacy_cleanup) | ✓ |  | | | | | HTTP |
| [`discard_legacy_cleanup`](#discard_legacy_cleanup) | ✓ |  | | | | | HTTP |
| [`get_legacy_cleanup_diff`](#get_legacy_cleanup_diff) | ✓ |  | | | | | HTTP |
| [`get_legacy_cleanup_file_source`](#get_legacy_cleanup_file_source) | ✓ |  | | | | | HTTP |
| [`get_legacy_cleanup_assignment`](#get_legacy_cleanup_assignment) |  |  | | | | | MCP tool and HTTP (`legacy_cleanup` worker) |
| [`check_legacy_cleanup`](#check_legacy_cleanup) |  |  | | | | | MCP tool and HTTP (`legacy_cleanup` worker) |
| [`recover_brief_submission`](#recover_brief_submission) | ✓ |  | | | | | HTTP |
| [`read_submitted_brief`](#read_submitted_brief) | ✓ |  | | | | | HTTP |
| [`submit_brief_correction`](#submit_brief_correction) | ✓ |  | | | | | HTTP |
| [`withdraw_brief_correction`](#withdraw_brief_correction) | ✓ |  | | | | | HTTP |
| [`send_brief_to_architect`](#send_brief_to_architect) | ✓ |  | | | | | HTTP |
| [`begin_change`](#begin_change) |  | ✓ | | | | | MCP tool and HTTP |
| [`get_brief`](#get_brief) |  | ✓ | ✓ | | | | MCP tool and HTTP |
| [`record_brief_outcomes`](#record_brief_outcomes) |  | ✓ | | | | | MCP tool and HTTP |
| [`address_brief_correction`](#address_brief_correction) |  | ✓ | | | | | MCP tool and HTTP |
| [`record_brief_source_reads`](#record_brief_source_reads) |  | ✓ | | | | | MCP tool and HTTP |
| [`propose_change`](#propose_change) | | ✓ | | | | | MCP tool and HTTP |
| [`revise_change`](#revise_change) | | ✓ | | | | | MCP tool and HTTP |
| [`confirm_intent`](#confirm_intent) | ✓ | | | | | | MCP tool and HTTP |
| [`decline_revision`](#decline_revision) | ✓ | | | | | | MCP tool and HTTP |
| [`get_studio_snapshot`](#get_studio_snapshot) | ✓ | ✓ | ✓ | ✓ | | | MCP tool and HTTP |
| [`read_design_detail`](#read_design_detail) | ✓ | ✓ | ✓ | ✓ | | | MCP tool |
| [`get_studio_source_index`](#get_studio_source_index) | ✓ | | | | | | HTTP |
| [`get_repository_document`](#get_repository_document) | ✓ | | | | | | HTTP |
| [`get_revision_repository_document`](#get_revision_repository_document) | ✓ | | | | | | HTTP |
| [`list_proposal_command_files`](#list_proposal_command_files) | ✓ | | | | | | HTTP |
| [`get_proposal_command_file`](#get_proposal_command_file) | ✓ | | | | | | HTTP |
| [`answer_decisions`](#answer_decisions) | ✓ | | | | | | HTTP |
| [`submit_design_review`](#submit_design_review) | | | ✓ | | | | MCP tool and HTTP |
| [`save_diagram_layout`](#save_diagram_layout) | ✓ | | | | | | HTTP |
| [`save_current_design_layout`](#save_current_design_layout) | ✓ | | | | | | HTTP |
| [`refresh_story`](#refresh_story) | | ✓ | | | | | MCP tool and HTTP |
| [`refresh_drawing_review`](#refresh_drawing_review) | | ✓ | | | | | MCP tool and HTTP |
| [`get_story_refresh`](#get_story_refresh) | ✓ | ✓ | ✓ | ✓ | | | MCP tool and HTTP |
| [`update_draft`](#update_draft) | | ✓ | | | | | MCP tool and HTTP |
| [`highbay://golden-path`](#mcp-resources) (`golden_path`) | ✓ | ✓ | ✓ | ✓ | ✓ | | MCP resource and HTTP |
| [`highbay://model-diagram-writing`](#mcp-resources) (`model_diagram_writing`) | ✓ | ✓ | ✓ | | | | MCP resource and HTTP |
| [`open_views`](#open_views) | ✓ | ✓ | | | | | MCP tool and HTTP |
| [`init_project`](#init_project) | | ✓ | | | | | MCP tool and HTTP |
| [`generate_code`](#generate_code) | | | | ✓ | | | MCP tool and HTTP |
| [`check_project`](#check_project) | | | | ✓ | | | MCP tool and HTTP |
| [`update_dependencies`](#update_dependencies) | | | | ✓ | | | MCP tool and HTTP |
| [`read_check_output`](#read_check_output) | ✓ | ✓ | | ✓ | | | MCP tool and HTTP |
| [`preview_architecture`](#preview_architecture) | ✓ | ✓ | ✓ | ✓ | | | MCP tool and HTTP |
| [`diff`](#diff) | ✓ | ✓ | ✓ | ✓ | | | MCP tool and HTTP |
| [`add_to_build`](#add_to_build) | ✓ | | | | | | HTTP |
| [`drop_build`](#drop_build) | ✓ | | | | | | HTTP |
| [Build controls](#build-controls) | ✓ | | | | | | HTTP |
| [Interrupted working copy updates](#interrupted-working-copy-updates) | ✓ | | | | | | HTTP |
| [`defer_proposal`](#defer_proposal) | ✓ | | | | | | HTTP |
| [`get_build`](#get_build) | ✓ | ✓ | | ✓ | ✓ | | MCP tool and HTTP |
| [`get_test_findings`](#get_test_findings) | ✓ | | | | | | HTTP |
| [`get_builder_assignment`](#get_builder_assignment) | | | | ✓ | | | MCP tool and HTTP |
| [`get_test_writer_assignment`](#get_test_writer_assignment) | | | | | ✓ | | MCP tool and HTTP |
| [`get_skeptic_assignment`](#get_skeptic_assignment) | | | ✓ | | | | MCP tool and HTTP |
| [`report_tests_finished`](#report_tests_finished) | | | | | ✓ | | MCP tool and HTTP |
| [`start_live_target`](#start_live_target) | | | | ✓ | | | MCP tool and HTTP |
| [`stop_live_target`](#stop_live_target) | | | | ✓ | | | MCP tool and HTTP |
| [`start_result`](#start_result) | ✓ | | | | | | HTTP |
| [`stop_result`](#stop_result) | ✓ | | | | | | HTTP |
| [`get_live_target`](#get_live_target) | ✓ | | | ✓ | | | MCP tool and HTTP |
| [`draft_override`](#draft_override) | | | | ✓ | | | MCP tool and HTTP |
| [`configure_model`](#configure_model) | ✓ | | | | | | MCP tool and HTTP |
| [`get_model_connection`](#get_model_connection) | ✓ | | | | | | HTTP |
| [`hand_over_model_settings`](#hand_over_model_settings) | | | | | | ✓ | HTTP |
| [`verify_change`](#verify_change) | | | | ✓ | | | MCP tool and HTTP |
| [`verify_build_target`](#verify_build_target) | ✓ | | | | | | HTTP |
| [`list_target_verifications`](#list_target_verifications) | ✓ | | | | | | HTTP |
| [`get_verification`](#get_verification) | ✓ | ✓ | | ✓ | ✓ | | MCP tool and HTTP |
| [`review_verification`](#review_verification) | ✓ | | | | | | MCP tool and HTTP |
| [`list_verifications`](#list_verifications) | ✓ | ✓ | | ✓ | ✓ | | MCP tool and HTTP |
| [`approve_merge`](#approve_merge) | ✓ | | | | | | MCP tool and HTTP |
| [`prepare_merge_review`](#prepare_merge_review) | ✓ | | | | | | HTTP |
| [`list_merge_review_files`](#list_merge_review_files) | ✓ | | | | | | HTTP |
| [`get_merge_review_file`](#get_merge_review_file) | ✓ | | | | | | HTTP |
| [`merge_change`](#merge_change) | ✓ | | | | | | HTTP |
| [`approve_and_merge`](#approve_and_merge) | ✓ | | | | | | HTTP |
| [`list_traces`](#list_traces) | ✓ | ✓ | | ✓ | | | MCP tool and HTTP |
| [`get_team`](#get_team) | ✓ | | | | | | HTTP |
| [`get_team_conversation`](#get_team_conversation) | ✓ | | | | | | HTTP |
| [`send_team_message`](#send_team_message) | ✓ | | | | | | HTTP |
| [`dismiss_person_question`](#dismiss_person_question) | ✓ | | | | | | HTTP |
| [`restart_team_role`](#role-controls) | ✓ | | | | | | HTTP |
| [`create_terminal_ticket`](#terminal-stream) | ✓ | | | | | | HTTP |
| [`attach_role_terminal`](#terminal-stream) | ✓ | | | | | | WebSocket |
| [`start_team_agents`](#start_team_agents) | ✓ | | | | | | HTTP |
| [`list_team_agent_options`](#list_team_agent_options) | ✓ | | | | | | HTTP |
| [`list_team_installed_agents`](#list_team_installed_agents) | ✓ | | | | | | HTTP |
| [`dismiss_team_notice`](#dismiss_team_notice) | ✓ | | | | | | HTTP |
| [`report_progress`](#report_progress) | | ✓ | ✓ | ✓ | ✓ | | MCP tool and HTTP (plus `test_repair` and `legacy_cleanup` workers) |
| [`ask_person`](#ask_person) | | ✓ | ✓ | ✓ | ✓ | | MCP tool and HTTP (plus `test_repair` and `legacy_cleanup` workers) |
| [`withdraw_question`](#withdraw_question) | | ✓ | ✓ | ✓ | ✓ | | MCP tool and HTTP (plus `test_repair` and `legacy_cleanup` workers) |
| `get_browser_session` (`GET /project/browser-session`) | ✓ | | | | | | HTTP |
| [`get_update_status`](#get_update_status-and-apply_update) (`GET /project/update`) | ✓ | | | | | | HTTP |
| [`apply_update`](#get_update_status-and-apply_update) (`POST /project/update`) | ✓ | | | | | ✓ | HTTP |
| `identity` (`GET /project/identity`) | | | | | | ✓ | HTTP |
| [`ensure_team`](#ensure_team-management) (`POST /project/team`) | | | | | | ✓ | HTTP |
| [`attach_guide`](#attach_guide) (`POST /project/attach-guide`) | | | | | | ✓ | HTTP |
| [`status`](#project-management-status) (`GET /project/status`) | | | | | | ✓ | HTTP |
| `stop` (`POST /project/stop`) | | | | | | ✓ | HTTP |
| [`replace_build`](#replace_build) (`POST /project/replace-build`) | | | | | | ✓ | HTTP |
| `browser_link` (`POST /project/browser-link`) | | | | | | ✓ | HTTP |

The user's browser session sends HTTP only, so the user-only MCP tools
(`confirm_intent`, `decline_revision`, `configure_model`, `review_verification`,
`approve_merge`)
appear in no agent's tool list. `highbay` and `highbay stop` call the management
operations. The browser workspace exchanges its single-use link with
`POST /project/browser-session` (`exchange_browser_link`). The response
contains `session`, `project_name`, the server's `version` and `ui_build`, the
digest of the page the server serves. The browser stores the session in
origin-scoped local storage and sends `Authorization: Bearer <session>`. On
reload or when a second tab opens, `GET /project/browser-session`
(`get_browser_session`) validates that credential and returns the same
fields. Both successful responses include the `Highbay-Draft-Scope` header,
an opaque 64-character lowercase hexadecimal value that identifies the
project's browser drafts across restarts. It grants no access. An invalid
credential returns `401`. Coding agents authenticate with their own role's
bearer credential.

The page sends the digest of the script it loaded in `Highbay-UI-Build`.
For a change the signed-in person can make, including installing a release
or opening a new terminal connection, the server compares that header with
its own page's digest before decoding the request. If the header is missing
or differs, the server returns `409` (`ui_build_changed`) before applying the
change. The digest only checks compatibility. The existing session, request
origin, and caller role determine access. Signing in, reading saved work
and checking an earlier request submission by key remain available. The
page's read operations can use GET or send structured input with POST.
Open terminal connections follow their normal server and terminal lifetimes.

Reload to send changes with the serving build. The workspace bar and the open
action dialog offer Reload while the page has confirmed the build changed.
The reload confirmation lists selected files to attach again and offers to copy
text only when the browser cannot restore that exact draft. It also says when
reloading loses a diagram arrangement that the browser couldn't store.
If the browser could not save a submission key, choose **Check saved request**
in the same tab before reloading. Highbay uses that key to read the outcome.
The page compares its script digest with session replies and pauses changes
when it sees a different build. Servers that predate this check ignore the
header, so after a rollback an older server still handles a request it receives
before the page detects the rollback.

<a id="get_update_status-and-apply_update"></a>

#### `get_update_status` and `apply_update`

`GET /project/update` (`get_update_status`, the user only) checks GitHub
Releases for a newer stable Highbay and returns `current_version`,
`latest_version`, `update_available`, `release_url`, `can_auto_update` and,
when it cannot update in place, `manual_command`. `POST /project/update`
(`apply_update`, the user or management) takes the approved `version`,
installs that release (through Homebrew or a SHA-256-verified release
archive), refreshes the companions and global MCP registrations, and
restarts the server in place, keeping the browser session and the model
settings it holds. It returns `status` (`restarting`, or `up_to_date` when
the server already runs that version) and `version`. The workspace's **Update
and restart** and [`highbay update`](#highbay-update) use them.

| Refusal | When |
| --- | --- |
| `release_unavailable` (`502`) | The release metadata, archive, checksums or Homebrew formula could not be fetched or verified, or this Highbay build does not check for releases. |
| `conflict` (`409`) | `apply_update` only: an update is already running; this installation cannot update itself (the message names the manual command); the version would downgrade the installed binary; the release could not be installed here, or another install replaced it before the server checked its version (`… could not be installed here; update it from a terminal with highbay update`); it was installed but its setup did not finish (`… is installed but its setup did not finish; run highbay up in a terminal, then start Highbay again`); it was installed but this system did not allow the server to run it, or the server could not check that it may (`Highbay v0.5.1 is installed, but this server still runs v0.5.0 because this system did not allow it to run the new version from the project's state folder; to start v0.5.1, run highbay stop, then highbay`; when the installed file itself is refused, the restart step waits until `highbay version` reports v0.5.1 in a terminal); it was installed but the server could not pass its open pages' sign-ins and model settings to it (`Highbay v0.5.1 is installed, but this server still runs v0.5.0 because it could not pass its open pages' sign-ins and model settings to the new version; to start v0.5.1, run highbay stop, then highbay`); or work the restart would interrupt is running, either before anything is installed (`Highbay cannot update while a check or repair is running; update when it finishes`) or once the release is installed and set up (`Highbay v0.5.1 is installed, but this server still runs v0.5.0 because a build is being prepared; update again when it finishes`). |
| `unprocessable` (`422`) | `apply_update` only: `version` is not three numbers (`the version to install must be three numbers, such as 0.5.1`). |

<a id="replace_build"></a>

#### `replace_build`

`POST /project/replace-build` (management only) lets a `highbay` command of
another build switch the running server to that build without installing
anything or running setup. `running` is the build digest the command read
from the server's identity, and `next` is the command's own build digest. The
server reads the file it was started from, and switches only when that file's
digest is `next`, whatever the file's name or how it was replaced. It then takes the project's start lock,
prepares its browser sessions and model settings for that build, stops
accepting new work, new sign-ins and model changes, and returns `202`. It
hands the sessions, the model settings, the start lock and its Change Card
folder lock to that build in the same process, and the new build releases the
start lock once it has published its record. If the operating system refuses
to run the new build, the server starts again on its own build with the same
handoff. A refusal changes nothing.

| Refusal | When |
| --- | --- |
| `replacement_refused` (`409`) | `cause` names what prevents the switch: `build_changed` (the server no longer runs `running`), `installed_differs` (the file the server was started from does not hold `next`), `in_progress` (an update or another switch is under way), `project_start` (another `highbay` command is opening or stopping the project), `work_state_unknown` (the server cannot confirm what work it runs), `execute_denied` (this system did not allow the server to run that build), `execute_check_unavailable` (the server could not check that this system allows it to run that build), `handoff_failed` (the server could not prepare its open pages' sign-ins and model settings for that build), or the work a switch would interrupt: `team_active`, `check`, `build_preparation`, `story_refresh`, `test_report`, `initialization` or `live_target`. |

### How a call is refused

A call refused for its credential, its caller or its fields changes nothing,
and so does a refusal made before the operation's work starts, such as an
unknown `change_id` or a stale `request_revision`. Each operation's entry
says what a later refusal may leave. For example, `start_live_target` stops
the running target only once it has accepted the change, tests, commit and model,
so a start refused for any of them, its repository or its folder leaves the running target and its
prompt drafts in place, while one whose build or start then fails has already
stopped it. `update_not_confirmed` means the live target may or may not have
applied the text. Refusals take these shapes:

| Cause | HTTP | MCP |
| --- | --- | --- |
| No credential, or one the server does not hold (for example after a restart) | `401` and a step to open a new session | The same `401` on `POST /mcp` |
| The caller's kind may not call the operation | `403` `forbidden`, message `caller may not call <operation>` | A tool error result (`isError: true`) with the same message |
| A field the route does not declare, at any depth, or a structurally invalid value | `400`, such as `decode_payload` naming the field (`json: unknown field "id"`), `missing_field` or `invalid_pattern` | A tool error starting with `invalid arguments:` that names the field |
| A named domain refusal, listed with each operation | The status the route declares, such as `404` `not_found`, `409` `conflict` or `422` `unprocessable` | A tool error result with the same message |
| An unexpected failure | `500`, with `fault: true` | A JSON-RPC error when the server marks the failure as a fault; otherwise a tool error result |
| Highbay could not confirm that Go commands it ran for the call stopped, unless the operation's entry names another answer | `500`, with `fault: true` and the message `Highbay could not confirm that the request's Go commands stopped, so it kept their files. The person running Highbay must make sure none of them is still running before the request runs again.` | A JSON-RPC error with the same message |

The first two rows describe the application routes. The management routes
use the same statuses with their own messages. For Go commands that may still
run, the server trace records the cause, including any folder Highbay kept.

An HTTP error body is Goa's error result:

```json
{"name": "conflict", "id": "…", "message": "…", "temporary": false, "timeout": false, "fault": false}
```

`name` is the refusal's name. `message` says what went wrong. Many messages
end with the step that recovers and who takes it; each operation's entry
below lists its named refusals and when they happen.
Each route's declared refusals are in [`design/`](../design/) and in the
generated OpenAPI description, [`gen/http/openapi3.yaml`](../gen/http/openapi3.yaml).

---

<a id="mcp-tools"></a>
## Operations

Each operation lists its input and output types, what the server does, and
its named refusals. The types and every field's description are in
[`design/`](../design/) and in the MCP input schemas agents receive.

### Changes

#### `submit_brief`

`POST /changes/briefs`, the browser user. Input is a UUID `submission_key`,
nonblank `brief`, an `attachments` array with up to five files, and optional
`architect_choice` and `skeptic_choice` with `client`, `program`, and optional
`model` and `thinking`. On a new submission Highbay saves those model choices
with the existing permissions, commits the brief and files, then tries to wake the
Architect when repository setup allows design work. It returns the change ID,
original words, file metadata, submission time, and server-computed `actions`
(whether the owner can `start` or `plan` it now, and the `notice` the owner can
have Highbay send: `none`, `retry`, or `continue`). A replay with the same UUID, words, and files
returns the original brief. Different words or files with that UUID return
`conflict`.

A newly launched Architect receives the saved change ID in its first task
and opens it with `get_brief`. A running or attached Architect receives the
ID in a Project channel notice. If the Architect stops before opening a saved
request, **Start Architect** gives the replacement the oldest request
that is ready and still unopened. With no unopened request, a new Architect
can resume a pending feature refresh after a drawing review, even if a past
session opened its brief. It can also resume a pending Design update or an
authorized migration it has yet to start.

#### `run_baseline_check`

`POST /workspace/adoption/baseline`, the browser user. Input is the current
committed `commit` returned by [`get_workspace`](#get_workspace). Starts or
rejoins a server-owned baseline check (`GOWORK=off go test ./...`) on an
immutable snapshot of the selected Go module at that commit and returns
`BaselineCheck` (`op_id`, `commit`, `module_path`, `state`, and optional
`message`). A completed failure reports `tests_failed`. An interrupted run
or a check that couldn't produce a complete result remains available for a
retry on the same commit. Without a request started on that commit, the
result starts no other check. On a Goa commit, a pass leaves `next_action`
`review_service_imports` when the committed service inventory already shows
boundary findings, `prepare_service_imports` when modular service designs
have no committed inventory, so the Start also runs the design to find the
services, and `check_design_dependencies` otherwise. Either way, the person's
Start runs the dependency check first. The check details retain the original diagnostic
and link to any saved output. Before running Go tests, if the snapshot contains
a regular committed `gen/highbay_imports.json`, Highbay scans service sources against that
inventory (applying [shared constants](#shared-constants) eligibility), saves
any service-source findings with the check, and writes every finding
(`Service import "<file>": <message>`) at the start of the captured output ahead
of Go test logs. The check fails if truncation would drop a finding.
Baseline tests run natively with your Go toolchain on a copy of the selected commit. If the inventory is absent, the baseline does
not run the design to generate one. An existing Goa system design can then
require [starting design](#start_repository_brief) to check its services. A Go file whose package clause
or imports do not parse leaves a failing Go test result in place. If tests pass
without readable service imports, the check returns `setup_failed` naming the
file and records no exceptions. A passing check saved by an earlier Highbay
release, before it recorded import evidence, gets the same `setup_failed`
result when Highbay completes its import scan at startup or on this call. Its
earlier output stays readable with `read_check_output`. When tests
pass with recorded findings and no pending brief for that commit has recorded a
boundary strategy, `adoption.next_action` becomes `review_service_imports` and
queued briefs wait for the owner's choice instead of waking the Architect.
Calling `run_baseline_check` alone never wakes the Architect. Use
[`read_check_output`](#read_check_output) with `op_id` to page through the
recorded output. Returns `conflict` (`409`) if `HEAD` moved or another repository
check still holds the shared check slot, `unprocessable` (`422`) when repository blockers must
be resolved first, `not_implemented` (`501`) when no check runner is configured,
or `unavailable` (`503`) during shutdown. A check whose save Highbay cannot
flush returns `fault` (`500`) and runs no tests; see
[`confirm_check_stopped`](#confirm_check_stopped).
When a repository check holds up the current checkout's next check or new
repair, `get_workspace` and saved requests report
`adoption.next_action: wait_for_repository_check`. The
`adoption.repository_check_wait` reason names the check, commit and module,
or says Highbay is still reconciling its saved check. When Highbay could not
save that check's result and keeps trying, the reason is `unsaved_check`,
with the same check, commit and module and the latest failure's `reason`:
`no_space` or `storage`, as for an `unsaved` running check. The check does
not run again, and saving its result can still leave follow-up work, such as
the service boundary check after a passed baseline. Highbay saves the result
for the commit and module the check read, even after a checkout of another
commit, and starts that follow-up work only while that commit is checked
out. Highbay keeps one saved result per kind of check, so a later check of
the same kind on another commit replaces it. The save is retried only while
the server keeps running: a result still unsaved when the server stops is
lost, and the next server has no result for that check.
The `blocked_step`
identifies the checkout's own step whose operation must wait. A stopped
check or saved failure remains available for review. The `accepts_requests`
field says whether [`start_repository_brief`](#start_repository_brief) saves
a request for the current checkout while it waits. It depends on the blocked
step: it is false when that step itself refuses a new request, as
`prepare_dependency_update` does, or while an earlier baseline's tests run.
If the earlier baseline passed and Highbay is checking the committed design,
the reason names the service boundary check that now holds the slot. Once a
check needs the owner's confirmation, Discover presents that step instead.
If setup fails because Go cannot fetch a private module, see
[Using a local Go module proxy](#local-go-proxy).
If the project has a saved failure on the same module and commit but its
checkout identity changed, the owner can start a check against the current
checkout. The earlier failure stays available as `adoption.previous_baseline`.

##### Prepare separate Go modules used by tests

If your tests run Go in separate fixture modules, commit `go.test.modules`
beside the selected module's `go.mod`. List each fixture directory on its own
line, for example `testdata/starter`. Use exact relative paths with forward
slashes. Each directory must contain a committed `go.mod`. Commit its
`go.sum` when the fixture has one. The declaration and manifests must be
regular files. A local `replace` in a listed fixture's `go.mod` must resolve
to another listed fixture directory or to the selected module root. For
example, `replace example.com/shop => ..` in `testdata/starter/eval` can refer
to `testdata/starter` when both directories are listed. If a fixture refers to
the selected module root, Highbay includes the root's committed manifests.
Go applies each module's own replacements when running in that module as the
main module.

Highbay downloads the dependencies selected by each listed manifest and
loads the module graph metadata before running the selected module's tests
offline. A download can add archives for versions the root module does not
use, along with version metadata and module files. Read the saved check
output if a download fails. Highbay uses the selected commit for a baseline
and the starting commit for Test Repair and Legacy cleanup. A fixture that
replaces the selected module root during repair or cleanup uses the starting
commit's root manifest for this download. The candidate's own dependencies
still come from its committed root manifest.

#### `rerun_baseline_check`

`POST /workspace/adoption/baseline/rerun`, the project owner. Send the
`op_id` of the current `tests_failed` baseline shown in Discover, or of a
`cleanup_pending` or `cleanup_unverified` baseline to replace it with a fresh
check. Highbay rechecks the selected module, commit, and operation before
accepting another run. The response is a new `BaselineCheck` (`202
Accepted`). The server runs that committed module with your file and network
access. Read [`get_workspace`](#get_workspace) for progress and the previous
failure in `adoption.previous_baseline`. A fresh check that replaces a
`cleanup_pending` or `cleanup_unverified` baseline keeps the earlier
`previous_baseline`, and Highbay keeps retrying the replaced check's cleanup.
Retained output and [test source](#get_baseline_test_source) of a failure
remain available by operation ID after subsequent checks.

A replaced operation, changed checkout, or concurrent repository work returns
`conflict` (`409`). A current result that cannot be rerun returns
`unprocessable` (`422`). The route returns `not_implemented` (`501`) if the
runner is unavailable and `unavailable` (`503`) during shutdown. An interrupted
rerun waits for an explicit owner action.

#### `retry_check_cleanup`

`POST /workspace/adoption/checks/{op_id}/retry-cleanup`, the project owner.
Baseline tests run in a temporary folder that Highbay removes when the check
ends. Highbay uses a check's verdict only after it verifies that those files
are removed. When it cannot verify that, the baseline keeps the verdict it
reached in `verdict` (`passed`, `tests_failed`, or `setup_failed`) and its
`state` says why Highbay does not use it yet:

- `cleanup_pending`: the files may still be removed. Send the baseline's
  `op_id` to retry. The `next_action` is `retry_check_cleanup` when the shared
  slot is free. A request on the checkout waits and starts no check.
- `cleanup_unverified`: Highbay can no longer verify the removal, for example
  because nothing remains at the temporary folder's name or the record of the
  folder is missing. Only a fresh check with
  [`rerun_baseline_check`](#rerun_baseline_check) replaces the verdict.
  The `next_action` is `rerun_baseline` when the shared slot is free.

While an earlier checkout's check holds the shared slot, both states report
`wait_for_repository_check` with `blocked_step: rerun_baseline`. The owner can
read the saved output and can still retry a `cleanup_pending` baseline.

On a verified removal, the verdict becomes the baseline's `state` and requests
already started on that commit continue as they would after that verdict;
requests saved with `progress: "save"` stay saved until the owner explicitly
plans or starts them. The response is the
`BaselineCheck` (`200 OK`): its new state, or `cleanup_unverified` when
Highbay found it can no longer verify the removal. Highbay also retries the
cleanup each time the project server starts. A temporary refusal, such as a
disk that changed or files that could not be removed, keeps the saved verdict
and returns `unprocessable` (`422`) with a reason you can act on; retry again,
or run a fresh check. A baseline that is no longer the current one for the
selected commit, or that another process is cleaning up, returns `conflict`
(`409`). The route returns `unavailable` (`503`) during shutdown.

An earlier Highbay release cannot read a project whose saved baseline is
`cleanup_pending` or `cleanup_unverified` and refuses to open the project's
setup. Retry the cleanup until the verdict is used, or run a fresh check,
before you install an earlier release.

#### `confirm_check_stopped`

`POST /workspace/adoption/checks/{op_id}/confirm-stopped`, the project owner.
A design dependency check and the baseline tests run Go in a check helper.
A service boundary check runs Go in a private copy of the committed design
when the commit has no generated service inventory. Discover offers
confirmation after one of these checks loses its operation lock and Highbay
cannot confirm that its commands exited. On every checkout,
`adoption.next_action` is then `confirm_check_stopped` and
`adoption.unconfirmed_check` names the check: `op_id`, `check`
(`dependencies`, `baseline`, or `service_imports`), `commit`, `module_path`, and `started_at`. Its
`accepts_requests` says whether
[`start_repository_brief`](#start_repository_brief) can save a new request on
the current checkout to wait for the confirmation. Until the owner confirms,
Highbay starts no other repository check in the project. Saving words and an
established project's other work stay available.

Once you have checked that those commands ended, send the check's `op_id`.
Highbay removes the check's temporary files and records the need for a
retry. On its checkout, `adoption.next_action` becomes
`retry_design_dependencies` for a dependency check or `run_baseline` for
baseline tests, saved as `interrupted` with `failure_reason`
`cleanup_confirmed`. A service boundary check keeps its passing baseline
and offers `retry_service_imports` on the saved request. Each attempt has its
own confirmation `op_id`, even when it checks the same commit again. Only you
start that check again with the retry Discover offers. A request already
started on that checkout waits for it, also after a restart; a request saved
with `progress: "save"` stays saved until you explicitly plan or start it. A
check you had
[stopped](#stop_repository_check) stays stopped: its step is `restart_check`.
After confirmation of a dependency check or baseline, an already-started
request waiting on another current checkout takes its next step. For a service
boundary check, confirmation completes cleanup and leaves repository checks to
their own actions. The response is empty (`204 No Content`).

For an acceptance-test check, Project and Build show the operation, build and
report number from `tester_check_recovery` in `get_workspace`. Use **How to
check** to identify the commands on the machine running Highbay. Confirm once
they have ended. Highbay records the confirmation before releasing the Tester
copy. Once cleanup finishes, the current Tester's assignment becomes unread
again. The Tester receives the complete assignment and sends a fresh report
when ready. A storage failure returns `fault` (`500`). If Project or Build still
shows the check, confirm it again. A computer restart before the final save
reaches disk can bring back the confirmation step. If someone
else operates the computer running Highbay, share the build, report, start
time, and operation ID from **How to check** and ask them to verify the
commands ended. If the earlier Build was closed, start a Build with a Tester
before asking for a report.

Anyone but the project owner gets `forbidden` (`403`). The call returns
`conflict` (`409`) and removes nothing when no check with this `op_id` waits
for confirmation (as from a stale page), when a check helper still holds the
check's files (confirm again once it exits), or when the server has not yet
read the saved check since it started. It returns `unprocessable` (`422`)
when the project folder was replaced, and `unavailable` (`503`) during
shutdown.

If the project server cannot read its saved repository setup when it starts,
it starts and serves other work, but no repository check starts until a later
read succeeds. It reads the file again every minute. Meanwhile,
[`get_workspace`](#get_workspace) returns the error with the file's path. A
permission error asks you to restore read access for the user running
Highbay. A file that does not decode says so instead.

If Highbay records your confirmation or stop but cannot flush that save to
disk, the action still takes effect. Confirming a repository check frees its
slot and Discover offers the check's retry. Stopping a check ends its commands.
The action returns `fault` (`500`) and explains what took effect and what a
computer restart before the next save can undo. Discover and the Tester's
Project and Build views keep that answer through live workspace refreshes
until you take another check action or start a new page session.

A new repository check whose save is not flushed runs no Go command.
[`run_baseline_check`](#run_baseline_check),
[`rerun_baseline_check`](#rerun_baseline_check) and
[`retry_repository_check`](#retry_repository_check) return `fault` (`500`)
naming the check that did not start. Discover offers `run_baseline` for the
interrupted baseline or `check_design_dependencies` for the dependency check.
The server trace records the disk error, including when a saved request
started the check. When Highbay records a dependency or baseline verdict or
publishes a ready service boundary result, requests waiting for that result
take their next step even if flushing it fails. A save that fails before
Highbay records it leaves the previous state in place.

#### `stop_repository_check`

`POST /workspace/adoption/checks/{op_id}/stop`, the project owner. Pass the
`op_id` of the running check that Discover shows: `adoption.dependency_check`
while its `state` is `running`, or `adoption.baseline` while its `state` is
`running`. Highbay saves the stop for that commit and module, then ends the
check's Go commands, including any module download. Until they end, the check
shows `stopping` and keeps the project's one check slot, so no other check
starts. Then the check shows `stopped` (a dependency check) or `interrupted`
with `failure_reason` `stopped` (a baseline), and `adoption.next_action` is
`restart_check`. A stop that cannot confirm the commands ended makes the check
[unconfirmed](#confirm_check_stopped).

The stop holds that commit: requests already started on it stay queued and no
check starts for them, after a server restart too. The stop ends only the named
check. Drafting for those requests waits until the checks pass, but after a
Start on this checkout, opening Current design or an agent's design read can
still evaluate the committed design. New requests saved with
`progress: "save"` while the check is stopped stay saved without starting any
check or agent even after the check is restarted. Another commit's checks run
as usual, and checking out the stopped commit again shows the stop. While the
stopped commit is checked out, from the moment the stop is accepted, a request
with no repository scope or one saved on another commit has
`SubmittedBrief.actions` offering nothing (`start` and `plan` false, `notice`
`none`), and
[`start_saved_repository_brief`](#start_saved_repository_brief) for it with
`progress: "start"` returns `conflict` (`409`) with "Restart the dependency
check before starting this request." or "Restart the tests before starting this
request." and saves nothing. Only
[`retry_repository_check`](#retry_repository_check) starts the check again;
[`run_baseline_check`](#run_baseline_check) on the stopped commit returns
`conflict` (`409`). A stop accepted before the check saves its own
outcome replaces that outcome; once the outcome is saved, the stop returns
`conflict` (`409`) and the outcome stands. The response is empty
(`204 No Content`).

Anyone but the project owner gets `forbidden` (`403`). An `op_id` of a check
that finished, is already stopping, or was replaced returns `conflict`
(`409`). So does a check that `adoption.running_check` marks `unobserved`:
Discover updates once the earlier check releases its files. A check marked
`unsaved` also returns `conflict` (`409`), with "You can't stop this check
while Highbay retries saving its result." The call returns
`unavailable` (`503`) during shutdown, and `fault`
(`500`) when Highbay records the stop but cannot flush it; see
[`confirm_check_stopped`](#confirm_check_stopped).

#### `retry_repository_check`

`POST /workspace/adoption/checks/{op_id}/retry`, the project owner. On
`restart_check`, pass the stopped check's `op_id`: `adoption.dependency_check`
with `state` `stopped`, or `adoption.baseline` with `failure_reason` `stopped`.
Highbay starts the same check on the checked-out commit with a new operation
ID, through the same start as the first check, and removes the stop. Requests
already started on the commit then take their next step; requests saved with
`progress: "save"` stay saved until the owner explicitly plans or starts them.
The response is empty (`204 No Content`); read [`get_workspace`](#get_workspace)
for progress.

Anyone but the project owner gets `forbidden` (`403`). The call returns
`conflict` (`409`) and changes nothing when the checked-out commit has no
stopped check with this `op_id`, as from a stale page after a later stop or
another checkout, or while another check holds the slot. It returns
`unprocessable` (`422`) when a repository finding now comes first, for
example uncommitted files the first draft reads; the stop stays until you
restart after resolving it. The route returns `not_implemented` (`501`) if the
runner is unavailable and `unavailable` (`503`) during shutdown. A restart
whose save Highbay cannot flush removes the stop, starts nothing and returns
`fault` (`500`); see [`confirm_check_stopped`](#confirm_check_stopped).

#### `get_baseline_test_failures`

`GET /workspace/adoption/baseline/{op_id}/failures`, the project owner.
Pass the starting check's `op_id` from Discover or the saved repair. For
another page, also pass the previous page's `next_cursor`. The server reads
the failures Go reported during that original check. Each row names the
package and the test, including any subtest. When the test's output was
retained, pass its `output_cursor` as `cursor` to
[`read_check_output`](#read_check_output) to open that part of the original
chronological log.

Checks that record this evidence save the text from Go's JSON output events.
The log includes passing tests' output as well as failures and package
summaries. Discover and the repair worker both read it with `read_check_output`.

`capture` reports whether the named evidence is complete, partial, or
unavailable. A package may fail to build without any named test failures.
An older check can still have readable output even when it saved no names.
Pass `log_details=true` to receive `log_status` (`available`, `absent`, or
`unreadable`). Highbay checks the saved files without reading the log text.
The named failures and their source remain available if the log is unreadable.
Use its original check ID to read the whole available log. Reading the
evidence never starts another check. An unknown check returns `not_found`,
a caller outside the project owner session gets `forbidden`, and an invalid
continuation returns `unprocessable`.

#### `get_baseline_test_source`

`GET /workspace/adoption/baseline/{op_id}/test-source?package=...&test=...`,
the project owner. Pass the exact package and test from
[`get_baseline_test_failures`](#get_baseline_test_failures). Highbay reads the
commit from the repository and module selected when the starting check ran.
It returns each file with the physical lines it can locate. For example, a
test can report a failure in a helper and declare the test in a separate
file. When both locations share a line, Highbay marks it once.

The reported location comes from the Go test error's full path within the
tested module. Highbay also looks for a unique declaration of the outer test
among that package's committed test files. When a location is missing,
ambiguous, or outside the checked source, it has no mark. A historical check
that has no saved module location returns an empty file list. Its saved
output remains available. An unknown check or failure returns `not_found`
(`404`). An unreadable checked commit returns `unavailable` (`503`).

#### `list_repository_finding_files`

The project owner passes a finding's `files.value.selection` from the workspace
overview to `GET /workspace/adoption/repository-findings/files`. A finding with
`files.type` equal to `listed` also includes the first five paths or fewer and the
total. Pass `query` to match a case-insensitive literal substring of any path
or its printable label. The response lists up to 15 matches in the same order
as the preview. Each row contains `path` and `regular`. Discover shows
non-regular paths as text and offers to open regular files. `total` counts all
matching paths, and `offset` counts matches before this page. Pass either
available `previous_cursor` or `next_cursor` as `cursor` with the same
selection and query. A search with no matches returns an empty list, zero total,
and no cursors. Paths are relative
to the Git root for a committed inspection or to the selected folder before its
first commit.

A changed finding or source returns `conflict` (`409`). Select **Check again**
to get the current finding. An invalid cursor returns `unprocessable` (`422`).
A scan Highbay could not complete because of an operational error returns
`unavailable` (`503`).

#### `get_repository_finding_file`

The project owner sends the same selection and a path from its preview or list
to `GET /workspace/adoption/repository-findings/file`. Highbay reads the exact
commit named by a committed finding. For example, when `backend/` is the selected
module, the root `go.work` and `backend/go.work` open as distinct files. Before
the first commit, Highbay opens the current regular file under the selected
folder. The result identifies the source and includes its full text, or the
reason Highbay omitted it when it exceeds 1 MiB or is not UTF-8 text.

A changed selection returns `conflict` (`409`). A non-regular path or a path
outside the finding returns `not_found` (`404`). An invalid path returns
`unprocessable` (`422`). A file Highbay cannot safely read returns `unavailable`
(`503`).

#### `list_service_import_files`

`GET /workspace/adoption/service-imports/files?op_id=...&commit=...`, the
project owner. When a passing baseline check found existing service boundary
exceptions, pass that check's `op_id` and full `commit` from the workspace
baseline. `ServiceImportFilePage` lists up to 15 distinct module-relative files
in order of their first finding, with every rule each file broke. Use `category`
to limit the list to one rule, such as `other_service`. Use `query` to match a
case-insensitive literal substring of a path or its printable label. The page's
`total` counts distinct matching paths, and `offset` counts matches before this
page. `rules` gives the check's full rule list and unfiltered distinct file
counts, including when the search has zero matches. Pass either available
`previous_cursor` or `next_cursor` as `cursor` with the same check, query, and rule.

A workspace with no such check returns `not_found` (`404`). A check that a newer
baseline check replaced returns `conflict` (`409`); open the current review
again. A cursor from another check, query or rule, or past the end, returns `unprocessable`
(`422`). If the check's saved findings cannot be read, it returns `unavailable`
(`503`).

#### `get_service_import_file`

`GET /workspace/adoption/service-imports/file?op_id=...&commit=...&path=...`,
the project owner. Pass the same check and an exact path from
[`list_service_import_files`](#list_service_import_files). Highbay reads the file
from the commit the check tested, not from the working tree, and returns
`ServiceImportFile` (`200 OK`): every finding the check recorded for the file and
the file's text with `refused_lines`, the lines that hold a refused import. For
example, a shipping file that imports billing's rates package on line 6 returns
`refused_lines: [6]`. A rule that refuses the whole file, such as a Go file
outside every service, marks no line. A file over 1 MiB, or one that is not
UTF-8 text, returns its findings with an omission reason instead of text.

An invalid path returns `unprocessable` (`422`). A path none of the check's
findings names returns `not_found` (`404`), as does a workspace with no such
check. A replaced check returns `conflict` (`409`). If the file cannot be read
from the checked commit, it returns `unavailable` (`503`).

#### `start_test_repair`

`POST /workspace/adoption/repairs`, the browser user. Input is the current
committed `commit`. On a checkout Highbay has not adopted, the reason is the
repair Discover offers from the saved checks at that commit: the dependency
update the saved dependency check found, which Discover shows before a failed
baseline, or the saved failing baseline. After the owner
[stops](#stop_repository_check) a check at that commit, the call returns
`unprocessable` without running Go until the owner restarts the check; its
message names the step Discover shows first. Where Discover offers neither, as
for the Design stage's dependency update, the server reads the Go-selected
dependency versions again and refuses the repair if it cannot confirm that
those Go commands stopped. It binds
the current local branch and commit, prepares an isolated worktree and repair
branch, and starts a worker with a credential scoped to that attempt. Returns
`TestRepair` (`202 Accepted`) with `repair_id`, `base_commit`, `target_branch`,
`reason` (`dependency_floor` or `failed_baseline`), `state`,
`worker_action` (`none`, `resume`, or `retry`), optional `message`,
optional `candidate`, and server-computed `approval` (`available` or
`unavailable` with `reason`). Repeating `start_test_repair` for the same
`commit` resumes an interrupted, ended-worker, or setup-failed repair without
losing checked evidence. When Highbay cannot confirm that the Go commands of
a dependency update's design check stopped, it saves the candidate check as
`setup_failed` with that reason, even when the check's time limit or a server
stop ended it, and the person running Highbay checks that the commands ended
before retrying. Returns `conflict` (`409`),
`unprocessable` (`422`), `not_implemented` (`501`), or `unavailable` (`503`).

The isolated checkout accepts the same [repository attribute rules](#repository-attribute-rules)
as server merge.

#### `approve_test_repair`

`POST /workspace/adoption/repairs/{repair_id}/approve`, the browser user. Input
is `repair_id`, `candidate_commit`, and `check_op_id` from the opened review.
An earlier check of the same commit returns `conflict` (`409`). Highbay
verifies the candidate's passing tests, the starting commit's unmodified
original-test proof, and the complete saved diff. The candidate must leave
separate modules alone (each has its own `go.mod` at `base_commit`) and the
local branch must still be clean at `base_commit`. A dependency update also needs a
passing evaluation of the committed design. Dependency versions must still
meet the current minimum. If Git settings prevent Highbay from applying the
checked commit, it returns `conflict` (`409`) and keeps the checked repair and
the reason in its review. Review the named Git setting and retry from that review.
Approval stops the repair worker, fast-forwards the original branch
(`--ff-only`) to `candidate_commit`, and
records the passing baseline for `candidate_commit` (including any
service-import summary captured during `candidate_check`, which sets
`adoption.next_action` to `review_service_imports` until reviewed). Before it
records the merge, the server removes the isolated worktree and repair branch
when that loses nothing. It keeps both, and `message` names the worktree folder
and branch and says why, when the worktree holds files Git ignores (such as
build output or a local `.env`), uncommitted or untracked files, or a Git lock,
when the repair branch changed after approval, or when Highbay cannot confirm
that removal is safe. Highbay cannot confirm it when Git is set not to check
some tracked files (`assume-unchanged`, or `skip-worktree`, which a sparse
checkout sets on every file outside it), or when the tracked file names fill
more than 1 MiB, roughly 25,000 files with 40-character paths. It keeps only
the branch, and `message` names it, when the worktree folder is already gone,
such as after the worktree was moved or after an interruption. After
removing the worktree, it keeps the branch, and `message` names the other
worktree, when another worktree may still use it: that worktree has the branch
checked out, Git describes it as rebasing or bisecting the branch, or it has
no branch checked out and Highbay cannot confirm an ordinary detached HEAD
there, because Git describes a rebase or bisect of something else, which can
be set to move the branch, or the worktree's folder is gone or belongs to
another repository. Highbay reads the worktrees before it deletes the branch,
so a checkout, rebase or bisect started in between is not covered. Highbay
checks the worktree, and Git checks it again as it removes it, but neither
check happens in the same step as the deletion: a file saved in the worktree
after Git's check is deleted, and so is an ignored file saved after Highbay's.
The merge succeeds either way.
Returns `TestRepair` (`200 OK`), or `not_found` (`404`), `conflict` (`409`),
`unprocessable` (`422`), or `unavailable` (`503`).

#### `discard_test_repair`

`POST /workspace/adoption/repairs/{repair_id}/discard`, the browser user. Stops
the repair worker, cancels any in-flight check, and keeps the isolated folder
and repair branch, including uncommitted and ignored files. A reopened repair
requires the displayed `reopened_from` value. The project branch and saved
requests are preserved.
Returns `TestRepair` (`200 OK`), or `not_found` (`404`) or `conflict` (`409`)
when a newer reopen replaced the one shown or the repair is merging or merged.

After replacing the initial checkout and discarding a repair, the owner can
see in Discover where Highbay left the isolated files. If Discover says the
project folder changed, let other project work finish, then run `highbay stop`
followed by `highbay` in the project folder. Reopen Discover to read the saved
result. If Highbay asks for the original folder on startup, restore it before
opening the project.

#### `reopen_discarded_repair`

`POST /workspace/discarded-repairs/{id}/reopen`, the browser user. Pass
`retention_id` from the `discarded_repairs` row in [`get_workspace`](#get_workspace).
Restores the original test repair or legacy cleanup in its original working copy.
A later merge or **Keep legacy code** leaves the copy available for inspection
only. A missing or replaced copy cannot reopen. Returns `204 No Content`,
`not_found` (`404`) for an unknown attempt, or `conflict` (`409`) when the copy,
discard, or available slot changed. Read `get_workspace` for the saved result.

#### `trash_discarded_repair` and `remove_discarded_repair_from_list`

The project owner sends `POST /workspace/discarded-repairs/{id}/trash` when
the row's `removal` is `trash`, or `POST /workspace/discarded-repairs/{id}/remove-from-list`
when it is `remove_missing` or `remove_present`. Both take the `retention_id`
from that row. An `unavailable` row explains what must finish in `removal_blocker`.

Trash moves the verified folder and removes the entry. List removal removes
only the entry. Both preserve the Git branch and registration. Success returns
`204 No Content`. `not_found` (`404`) means the row is gone. `conflict` (`409`)
means the discard or the allowed action changed. For Trash, `unavailable`
(`503`) names a reason the folder could not move and `trash_entry_not_removed`
(`422`) means the move finished but the entry's removal could not be saved.
Read `get_workspace` after a lost reply to see the current list.

#### `get_test_repair_diff`

`GET /workspace/adoption/repairs/{repair_id}/diff?cursor=...`, the browser user.
Returns one bounded `RepairDiffPage` (`candidate_commit`, `check_op_id`,
`module_directory`, `text`, optional `next_cursor`) of the saved diff between
`base_commit` and `candidate_commit`. Git names files from the repository root.
The saved file list and
[`get_test_repair_file_source`](#get_test_repair_file_source) name files from
the checked module. For a module in `svc`, `module_directory` is `svc` and the
diff's `svc/internal/a.go` is the listed `internal/a.go`. At the repository root
`module_directory` is `.`. Each file starts with a `diff --git` heading, with
non-ASCII path bytes quoted. In `text`, invalid UTF-8 bytes read as U+FFFD.

`TestRepair.diff_available` becomes true when the file has a valid header and
the recorded length, even if tests are still running. Highbay verifies the
full patch when opening its first page and before a new approval. Later pages
match the saved capture ID and read only their portion. Each cursor binds the
exact commit, check, and capture. Reopen without a cursor after a new check or
recovery. An earlier cursor returns `unprocessable` (`422`). A repair with no
candidate returns `not_found` (`404`). A missing patch or one that fails
verification returns `unavailable` (`503`). Use
[`recover_repository_diff`](#recover_repository_diff) to recreate the patch
for the exact check from its recorded commits.

#### `recover_repository_diff`

`POST /workspace/adoption/review-diff/recover`, the browser user. Input is
`review` with `type` of `repair` or `cleanup` and the corresponding attempt ID
in `value`, plus the exact `candidate_commit` and `check_op_id`. For a settled
review ready for approval or already merged, Highbay keeps a readable patch.
If it is missing or incomplete, Highbay compares the recorded base and
candidate trees, confirms the saved changed files, and replaces the complete
patch from the same commits. The response is `204 No Content`. Reopen the
review from its first page. The Go checks, Story verification and Git refs
are preserved.

A different candidate or check, an unfinished review, or evidence still in
use returns `conflict` (`409`). If the attempt has no candidate, Highbay returns
`not_found` (`404`). A mismatched file list or patch larger than 64 MiB returns
`unprocessable` (`422`). If the server cannot read the commits or write the
patch, it returns `unavailable` (`503`). Restore access and try again.

#### `get_test_repair_file`

`GET /workspace/adoption/repairs/{repair_id}/file?candidate_commit=...&path=...`
compares one file for the project owner. Pass the full candidate commit and the
exact module-relative path from its changed-file list. Highbay reads the starting
and candidate Git revisions and returns `RepairFileComparison` (`200 OK`) with
both commits, the file's classification, the kind of entry on each side, and
either complete inline text hunks or an omission reason. For example, a deleted
file has an `absent` candidate entry. A permission-only change has no text hunks.
Use the saved diff for changes that exceed the inline limit.

An invalid path returns `unprocessable` (`422`), an unlisted file or missing
repair returns `not_found` (`404`), and a stale candidate returns `conflict`
(`409`). If Highbay cannot read the recorded revisions, it returns `unavailable`
(`503`). The saved diff can still be available in that case.

#### `get_test_repair_file_source`

`GET /workspace/adoption/repairs/{repair_id}/file-source?candidate_commit=...&path=...`
opens the complete file for the project owner. Pass the exact path in the
candidate's changed-file list. Highbay reads the candidate commit, or the
starting commit for a deletion. It returns [`CheckedFileSource`](#checkedfilesource).

#### `get_test_repair_assignment`

`GET /workspace/adoption/repair-assignment`, the authenticated `test_repair`
worker (MCP tool and HTTP). Returns `TestRepairAssignment` with the isolated
module `folder`, repair `branch`, `reason`, and check `progress`. A
`failed_baseline` contains the baseline `op_id` for
[`read_check_output`](#read_check_output). A `dependency_floor` contains each
module's Go-selected version and exact update target (the `floor` field).
When the design check fails, `design_output` gives the worker the compiler's
diagnostic. During preparation or checking, Highbay waits up to 30 seconds
and returns the latest saved progress, including any available check IDs.
A worker that receives `preparing` or `checking` can read the assignment again
to wait for the same operation. Returns `not_found` (`404`) when the credential
has no active repair.

#### `check_test_repair`

`POST /workspace/adoption/repair-assignment/check`, the authenticated
`test_repair` worker (MCP tool and HTTP). Validates that the isolated worktree
is clean with one commit directly on `base_commit` touching only the selected
module and captures the full diff. A directory with its own `go.mod` file at
`base_commit`, such as a local `replace` target, is a separate module: the
commit may import it but not change it, and it may not add or edit a nested
`go.mod` or any `go.work`. A case-insensitive disk such as APFS treats
`Go.Mod`, or an `é` written as `e` plus a combining accent, as the same name,
so these file names and the directories leading to them match in any letter
case and either Unicode spelling. A new or changed `.gitattributes` file may
contain only [supported GitHub Linguist labels](#repository-attribute-rules).
Highbay returns `unprocessable` with the file name so the worker can amend the
commit and check it again. When `candidate_commit` contains a regular
`gen/highbay_imports.json`, the server scans service sources on the exported
candidate snapshot (never on the hybrid original-test proof tree) and writes any
`Service import "<file>": <message>` lines at the start of `candidate_check`'s
output. For a dependency update, the worker generates before committing. The
server checks the replacement modules and evaluates the committed design with
the updated dependencies. It runs `go test -count=1 -json ./...` on the
committed candidate. If the paths, Git modes and content of `*_test.go` and
`testdata/**` files are identical to the starting commit, the same execution
supplies `candidate_check` and `original_test_proof` with one output ID. Highbay
still discovers the packages at the starting commit and requires complete test
results for them. If any test inputs differ, Highbay runs the original tests
separately against the candidate source after the candidate tests pass.
A new check waits for every other repository check, including one that waits
for the owner's [confirmation](#confirm_check_stopped): until then the call
returns `conflict`. Calling it again while a check runs, or once the same
candidate is ready for approval, returns its progress. Returns `TestRepairProgress` (`202 Accepted`), or
`not_found` (`404`), `conflict` (`409`), or `unprocessable` (`422`).

#### `start_repository_brief`

`POST /workspace/adoption/briefs`, the browser user. Accepts the same brief
fields as [`submit_brief`](#submit_brief) plus `commit`, required `progress`
(`BriefProgress`: `save`, `plan`, or `start`, with no default), optional
`strategy` (`RepositoryStrategy`: `adopt_with_request`, `migrate_first`, or
`leave_as_is`), and, when the repository inspection reports
`no_serving_entrypoint`, `service` (`existing` with a discovered `package_dir`,
or `new_service`). `progress` controls how far Highbay takes the request now:

- `save`: stores the words, files, `commit`, optional `service`, and optional
  `strategy` without authorizing checks, committed design execution, or an
  Architect notice. Highbay returns those choices in `delivery` with
  `state: "saved"` and `planning: false`. Nothing runs and no agent is told—
  even across server restarts or after tests later pass—until the owner calls
  [`start_saved_repository_brief`](#start_saved_repository_brief) with `plan`
  or `start`.
- `plan`: lets the Architect plan the request on `commit` before design
  starts, whether that commit's tests are still to run, running, failed or
  passed. A plan chosen while the tests fail and received after they pass is
  admitted as a plan. `plan` is refused while the owner must retry a failed
  dependency or service import check, while a stopped check is still
  finishing or waits for Discover's restart or confirmation, and while another
  check holds the checkout. While a migration holds the project, `plan` is
  allowed only while the commit's latest baseline is `tests_failed`
  (`fix_tests`). Choosing `plan` with `migrate_first`, or during the review of
  service imports with any `strategy` or `import_check_op_id`, returns
  `unprocessable` (`422`): a plan records no choice about the imports. A
  `commit` other than the checked-out one returns `conflict` (`409`, `"The
  project commit changed. Review the current commit before continuing."`), and
  a checkout that no longer allows `plan` returns `conflict` (`409`, `"the
  checks of this commit changed; review the request and choose again"`); either
  saves or notifies nothing. When admitted, Highbay sets
  `delivery.planning: true`, notifies the Architect once to record scope and
  outcomes on `commit`, and runs no repository checks or committed design code.
  Passing tests alone never start design; the owner must explicitly choose
  `progress: "start"` from the saved request.
- `start`: saves the request and scope atomically, schedules its repository
  checks (checking Goa dependencies before starting a new baseline check), and
  authorizes Highbay to run committed Goa design code on the host
  with the owner's file and network access after tests pass when the commit
  lacks `gen/highbay_imports.json`. Highbay generates the inventory in a
  temporary copy and checks committed service sources against it without
  writing generated files to the checkout. The Architect can record scope and
  outcomes while checks run, and drafting waits until checks and any
  [boundary review](#existing-service-import-exceptions) complete.

When `adoption.next_action` is `review_service_imports`, `strategy` is required
and must be `migrate_first` or `leave_as_is`. `migrate_first` requires
`service_imports.migration` to be `available`. When it is `unowned_files`,
some findings are in Go files that no service in the design owns, so a
migration cannot assign them; the request returns `unprocessable` (`422`) and
saves nothing. `unowned_files` gives the number of such files and the first
one. Follow the [service ownership remedy](#the-import-check) and check the new
commit, or choose `leave_as_is`. Once the owner has reviewed the
current commit (`service_imports` is present and `next_action` is
`send_request`), omit `strategy`. A second choice returns `conflict` (409).
For modules without a review, omit `strategy` on Golden Path repositories and
choose `adopt_with_request` or `migrate_first` on other Go modules.
When submitting a service import choice after a rerun, include the passing
baseline's `op_id` as `import_check_op_id`. A missing or replaced review
returns `conflict` (`409`).
While a check waits for the owner's [confirmation](#confirm_check_stopped), a
new request is accepted only when `adoption.unconfirmed_check.accepts_requests`
is true, and no check starts until the owner confirms (otherwise
`unprocessable` (`422`), saving nothing). On `restart_check`, no check starts
until the owner [restarts](#retry_repository_check) the stopped check; a
request saved with `progress: "save"` still waits for an explicit plan or start
afterward. If Go cannot resolve the dependencies on a started request, it
remains queued and `adoption.next_action` is `retry_design_dependencies`.
Choosing `leave_as_is` binds the saved request to that commit's passing baseline
check `op_id` (see [existing service-import exceptions](#existing-service-import-exceptions))
and wakes the Architect. When `strategy` is `migrate_first` and `progress` is
`start`, Highbay sends a migration-only notice so the Architect opens a
separate migration change while the feature request stays held. Returns
`SubmittedBrief` (`202 Accepted`) including `state` (`ChangeStage`:
`brief_saved`, `reading`, `recheck`, or `proposal`), `delivery` (`commit`,
optional `strategy`, optional `service`, `state`: `saved`, `queued`, `sending`,
`sent`, or `retry`, and required `planning` boolean), and `actions`
(`BriefActions`: required `start` and `plan` booleans, true when the owner can
start or plan the request now, and required `notice`, `none`, `retry`, or
`continue`, the notice the owner can have Highbay send the Architect).
Only a `leave_as_is` delivery includes `kept_service_imports`, the number of
exceptions accepted at the starting commit.
Replaying the same `submission_key` with the same words, files, `commit`,
`strategy`, `service`, and `progress` returns the saved brief as it stands and
starts no work; reusing `submission_key` with a different `progress` or any
other changed input returns `conflict` (`409`).

#### `start_saved_repository_brief`

`POST /workspace/adoption/briefs/{change_id}/start`, the browser user. Input is
`change_id`, current `commit`, required `progress` (`plan` or `start`, with no
default), optional `strategy` (`adopt_with_request`, `migrate_first`, or
`leave_as_is`), and optional `service`.

With `progress: "plan"`: allowed exactly when the request's `actions.plan`
is true, under the same rule as a new request's
[`plan`](#start_repository_brief), and never for a request that migrates first
(`unprocessable` (`422`) for `migrate_first`; `conflict` (`409`, `"the checks
of this commit changed; review the request and choose again"`) once `actions`
no longer offer `plan`). `commit` is the checked-out commit; the request's
earlier delivery can name another one. Highbay runs no repository checks and
no committed design code:

- For a storage-only saved request (`delivery.state: "saved"`), a request with
  no repository scope yet, or a request scoped to another commit, Highbay sets
  `delivery.planning: true`, notifies the Architect once to record scope and
  outcomes on `commit`, and (when replacing an earlier delivery) clears
  `architect_read_at` and increments the brief's `revision`. Design waits for a
  later `progress: "start"`.
- For a request already started on the same `commit` whose first notice is
  still `queued` while its tests fail, Highbay keeps
  `delivery.planning: false` (preserving the earlier start authorization so
  design starts once checks pass) and sends the first notice early. Supplying
  a different scope on that commit returns `conflict` (`409`).
- Repeating `progress: "plan"` for the same scope on the same `commit` once the
  notice is `sending` or `sent` returns the saved brief as it stands and sends
  no second notice.

With `progress: "start"`: authorizes repository checks and the same
[host design check](#start_repository_brief) as starting a new request.
When choosing how to handle service imports after a rerun, pass
`import_check_op_id` from the displayed passing baseline. For a held
migration, choose how to handle those imports before restarting it.
For a request already delivered on the same commit, submit `leave_as_is` with
the saved service and the passing operation you reviewed. Highbay records
the decision and preserves the Architect's read receipt and the saved work.
If Highbay asked the Architect to wait, it sends one notice when design can
continue. A missing or stale operation returns `409` while a decision is pending.
For `check_design_dependencies`, `retry_design_dependencies`,
`prepare_service_imports` or `retry_service_imports` on the same commit, reuse
the saved service and strategy. Omit `strategy` for a migration already in
progress. A retry keeps the saved words, files and passing baseline.

When starting a previously planned request (`delivery.planning: true`): on the
same `commit` and scope, Highbay clears `delivery.planning` to `false` while
preserving `architect_read_at`, `revision`, and the recorded direction (so no
recheck is required); on a different `commit` (for example after approving a
test repair or checking out a new commit), Highbay replaces the scope, clears
`architect_read_at`, increments `revision`, and requires the Architect to
recheck any direction recorded on an earlier commit (`state: "recheck"`) before
drafting continues.

For a held migration that has yet to open, a newer passing commit may still
need a service inventory. Submit the newer `commit` with `progress: "start"`
and omit `strategy` to authorize the boundary check. Highbay keeps the held
request on its original commit while checking the newer commit. Once the check
completes, the owner starts the request or chooses a migration based on the
result.

After the first change lands on the project, a request the person only
saved, or let the Architect only plan, before that merge starts here with
`progress: "start"`, the current `commit` and no `strategy`. The saved
strategies, `migrate_first` included, no longer apply, and sending one returns
`unprocessable` (`422`). Its `SubmittedBrief.scope_recheck` names the commit
and what happens to its service: `keep` the saved service, `omit` it because
the repository now has a serving entry point, or `choose` one of
`main_packages`. Highbay checks that service on the current commit and sends
the request to the Architect with no first-use checks. Its first submission
keeps its original choices. During first use, a request with a proposal or
agreement also starts here when its Work row or its page offers `start`: on
a commit its proposal was drafted before, or, on a commit its Start already
covers, to retry a check or to keep the imports a new check found with
`leave_as_is`. That Start lets the checks, and later the Architect's design
work, use the commit. It leaves the proposal or agreement unchanged and asks
the Architect for no new draft. When the checks pass, the Architect hears
from Highbay only when it was told to wait on the request, or when the change
has a Design update or Skeptic finding waiting for it. Such a request cannot
choose `migrate_first`; that returns `conflict` (`409`). When a check found
imports to review, the message names
[**Fix imports first**](HOW_IT_WORKS.md#existing-go-and-goa-repositories) in
Discover, which starts the same migration without a request when every
finding is in a file a designed service owns.

The method attaches or updates
the repository scope on an existing unproposed brief (such as a request saved
with `progress: "save"`, a request saved through `begin_change` in an attached
coding session, a planned request moving to design on the same or a newer
commit, a queued request whose commit passed baseline checks with
`adoption.next_action` set to `review_service_imports`—where
`SubmittedBrief.actions.start` is true until the owner chooses `migrate_first` or
`leave_as_is`—a previously started request after `HEAD` moved to a different
commit, a held `migrate_first` request whose baseline repair landed a newer
passing commit before a separate migration card opened—where `strategy` is
omitted and the server keeps `migrate_first` while delivering only the
migration notice—or a held feature request after a `migrate_first` migration
and cleanup settle, where both `strategy` and `service` are omitted), clears
any prior `architect_read_at` and advances `revision` when replacing an earlier
scope, starts or joins the baseline check for `commit`, and notifies the
Architect once the checks and any review are complete.

A held `migrate_first` request starts its migration only while the current
checkout is the migration's branch and commit, its baseline passed, and its
`service_imports.migration`, if any, is `available`. While that review reports
`unowned_files`, `migration.state` is `unowned_files`, `SubmittedBrief.actions.start`
is true, and a restart on that commit returns `unprocessable` (`422`)
without saving anything. Sending `progress: "start"` and `strategy: "leave_as_is"`
with the reviewed `commit` then turns the held request into an ordinary request
that keeps those exceptions, with the same words, files, and `change_id`. That
choice returns `conflict` (`409`) once the separate migration has opened, while
its notice is being sent, or for any other commit. Returns `SubmittedBrief`
(`202 Accepted`), or `not_found` (`404`), `conflict` (`409`), `unprocessable`
(`422`), `not_implemented` (`501`), or `unavailable` (`503`).

#### `continue_repository_design`

`POST /workspace/adoption/changes/{change_id}/continue`, the browser user.
Highbay tells the Architect about an already-started request or migration in
the step after its last check, and only while the checkout is on the checked
commit. A request saved with `progress: "save"` or limited to `progress: "plan"`
owes no readiness notice, so calling `continue_repository_design` for it (for
example from an older page) returns `conflict` (`409`, `"This page was out of
date. It sent no new message."`) and authorizes nothing.
When an authorized check passed while another commit was checked out, the request's
`actions.notice` is `continue`, or the migration's `state` is `ready_to_plan`, once the
checkout is back on that commit. Discover then offers **Ask for a design**,
or **Request migration plan** for a migration. Pass the `change_id` of the saved
request, of the feature a migration holds, or of a standalone migration, and
the `commit` Discover showed. Highbay sends only the notice that waits: the
request itself, the follow-up for an Architect told to wait for the checks, or
the migration notice. It keeps the saved scope and answers, starts no check,
and never resends a notice it could not confirm; use
[`send_brief_to_architect`](#send_brief_to_architect) or
[`resume_repository_migration`](#resume_repository_migration) for that.
Returns `204 No Content` after the Architect is notified, or `not_found`
(`404`) when the owner has no such request or migration, `conflict` (`409`)
when the request, the migration, the checkout or its check readiness changed
after the page loaded, or when the inspected folder differs from the migration's
saved folder. Highbay sent nothing, and Discover shows the next step once it
refreshes. Highbay returns `unprocessable` (`422`) when it cannot inspect the
project folder it opened at startup because that folder was replaced or removed,
or when the Architect's selected client or permissions prevent starting it.
The message explains how to recover. Highbay returns `team_unavailable` (`503`)
when it could not check the Architect client's launch options, reach the project
channel, or wake the Architect. A notice that fails to post waits for that retry.

#### `start_repository_migration`

`POST /workspace/adoption/migrations`, the browser user. Pass a
`submission_key` UUID and the observed `commit` and `branch`. Include `service` when the
repository needs a service choice and `import_check_op_id` to name the passing
check whose service import findings the migration fixes. Highbay saves the standalone
migration and schedules its checks. Replaying the exact submission returns its
current state, including `stopped` after the owner withdraws it. Returns
`RepositoryMigration` (`202 Accepted`), or `conflict` (`409`) for a changed
checkout, changed submission, or another active migration, `unprocessable`
(`422`) when the current repository cannot start it, or `unavailable` (`503`)
during shutdown.

#### `stop_repository_migration`

`DELETE /workspace/adoption/migrations/{change_id}`, the browser user. Stop an
accepted standalone migration before the Architect frames it. An already
claimed repository check can finish and retain its result. A stopped migration
cannot send a notice or be framed. Returns `RepositoryMigration` (`200 OK`),
`not_found` (`404`) for an unknown standalone migration, or `conflict` (`409`)
while a notice is being delivered or after framing.

#### `resume_repository_migration`

`POST /workspace/adoption/migrations/{change_id}/resume`, the browser user.
Continue on the recorded branch and commit. Highbay retries a failed design
check for a standalone migration or reattempts an unconfirmed Architect notice.
Returns `204 No Content` after accepting the retry, or an error that describes
what prevents it.

#### `begin_migration_change`

`POST /changes/migration`, the Architect (`guide`, MCP tool and HTTP). Pass
the `change_id` and `starting_commit` from the migration notice or
`list_changes.migration_to_frame`, plus a `brief` describing the existing
behavior to preserve. Highbay opens that migration on the owner-selected
repository commit and branch. Repeating the call opens the same saved
request. Both calls return the [opened request or the arguments to open it](#begin_change).
A stopped migration, stale starting commit, or
changed checkout returns `conflict` (`409`). Highbay returns
`unprocessable` (`422`) when the baseline has not passed or its
`service_imports.migration` is `unowned_files`. Returns `BegunChange`
(`201 Created`), or `not_found` (`404`), `conflict` (`409`), or
`unprocessable` (`422`).

#### `start_legacy_cleanup`

`POST /workspace/adoption/migrations/{migration_change_id}/cleanup`, the browser
user. Prepares an isolated worktree and branch from the landed migration commit
and starts a dedicated `legacy_cleanup` worker credential scoped to retiring
superseded pre-migration files outside protected Golden Path directories,
manifests, root `.gitignore`, and `LICENSE*`. Repeating `start_legacy_cleanup`
resumes an interrupted, ended-worker, or setup-failed attempt without losing
checked evidence. Returns `LegacyCleanup` (`202 Accepted`) with `cleanup_id`,
`state`, `base_commit`, `worker_action` (`none`, `resume`, or `retry`),
optional `candidate`, and server-computed `approval`.

#### `skip_legacy_cleanup`

`POST /workspace/adoption/migrations/{migration_change_id}/skip-cleanup`, the
browser user. Records the owner's decision to keep remaining pre-migration
files after the migration lands on its target branch. A feature accepted with
that migration becomes ready to start on the landed commit. Returns
`RepositoryMigration` (`200 OK`), or `not_found` (`404`) or `conflict` (`409`).

#### `approve_legacy_cleanup`

`POST /workspace/adoption/cleanups/{cleanup_id}/approve`, the browser user.
Input is `cleanup_id`, `candidate_commit`, and `check_op_id` from the opened
review. An earlier check of the same commit returns `conflict` (`409`). Highbay
verifies the complete saved diff, passing Go module tests, and a passing replay
of the accepted migration Story on `candidate_commit`. The cleanup may delete
only eligible pre-migration files outside separate modules, and the local
branch must still be clean at `base_commit`. If Git settings prevent Highbay
from applying the checked commit, it returns `conflict` (`409`) and keeps the
checked cleanup and the reason in its review. Review the named Git setting
and retry from that review. Highbay fast-forwards the branch and unblocks
the held feature request on `candidate_commit`. Like
[`approve_test_repair`](#approve_test_repair), it removes the cleanup's
isolated worktree and branch only when that loses nothing, and otherwise keeps
them and says why in `message`. Returns `LegacyCleanup` (`200 OK`), or
`not_found` (`404`), `conflict` (`409`), `unprocessable` (`422`), or
`unavailable` (`503`).

#### `discard_legacy_cleanup`

`POST /workspace/adoption/cleanups/{cleanup_id}/discard`, the browser user.
Stops the cleanup worker and keeps its folder, branch, and any uncommitted or
ignored files in **Discarded repairs**. Like [`discard_test_repair`](#discard_test_repair),
a reopened attempt requires the displayed `reopened_from` value. The landed
migration stays in place and the feature waits for a cleanup decision.
Returns `LegacyCleanup`
(`200 OK`), or `not_found` (`404`) or `conflict` (`409`).

#### `get_legacy_cleanup_diff`

`GET /workspace/adoption/cleanups/{cleanup_id}/diff?cursor=...`, the browser
user. Returns one bounded [`RepairDiffPage`](#get_test_repair_diff) of the saved
diff for the latest cleanup candidate. `LegacyCleanup.diff_available` becomes
true when the file has the recorded header and length, including during
the Go module or Story check. Reopen without a cursor after a new check or
[recovery](#recover_repository_diff). The same page and verification rules
apply as for repair.

#### `get_legacy_cleanup_file_source`

`GET /workspace/adoption/cleanups/{cleanup_id}/file-source?candidate_commit=...&path=...`
opens a listed retired file for the project owner. Pass the exact path in the
candidate's retired-file list. Highbay reads the migration commit from which
the candidate removed the path and returns [`CheckedFileSource`](#checkedfilesource).

##### `CheckedFileSource`

A successful read (`200 OK`) returns the module-relative `path`, the `commit`
that holds it, and `content`. The `text` variant contains the complete regular
UTF-8 file, up to 1 MiB. The `omitted` variant reports `non_text` or `too_large`.
Open the saved diff for alternate evidence when it is available.

An invalid path returns `unprocessable` (`422`). A missing review or unlisted
path returns `not_found` (`404`). If the saved selection changed, reopen the
review after `conflict` (`409`). If Highbay cannot read the recorded Git
version, it returns `unavailable` (`503`).

#### `get_legacy_cleanup_assignment`

`GET /workspace/adoption/cleanup-assignment`, the authenticated
`legacy_cleanup` worker (MCP tool and HTTP). Returns `LegacyCleanupAssignment`
with the isolated module `folder`, `branch`, `starting_commit`,
`migration_commit`, `state`, and latest `candidate` check status.

#### `check_legacy_cleanup`

`POST /workspace/adoption/cleanup-assignment/check`, the authenticated
`legacy_cleanup` worker (MCP tool and HTTP). Validates that the isolated
worktree is clean with one deletion-only commit of eligible pre-migration files
on `migration_commit`, none in a directory with its own `go.mod`, captures the
diff, runs Go module tests, and then replays the accepted migration Story
verification run (readable by the owner via
[`get_verification`](#get_verification) and excluded from build-run history).
Returns `LegacyCleanupAssignment` (`202 Accepted`).

#### `recover_brief_submission`

`GET /changes/brief-submissions/{submission_key}`, the browser user. Returns
`saved` with the accepted brief, or `unsubmitted` for a key that has no
accepted brief for that owner.

#### `read_submitted_brief`

`GET /changes/briefs/{change_id}`, the browser user. Returns the saved brief,
the Architect's first read time, required `state` (`ChangeStage`:
`brief_saved`, `reading`, `recheck`, or `proposal`, matching its Work row), any
outcomes (including optional `planned_commit`) and private source notes it
recorded, any `delivery` scope/state (`saved`, `queued`, `sending`, `sent`, or
`retry`, plus required `planning` boolean), and the server-computed `actions`
(`start`, `plan`, and `notice`). With
`correction_details=true`, the response includes the saved corrections and
their current dispositions. This read does not mark the brief as opened.
Returns `not_found` if the caller has no such brief. When the request was saved
but its text can't be read, it returns `saved_state_unreadable` with
[what to do about it](#get_workspace).

#### `submit_brief_correction`

`POST /changes/briefs/{change_id}/corrections`, the browser user. Send the
`outcomes_revision` you reviewed, the `subject` (scope or one-based outcome
number), the requested `text`, and a stable `idempotency_key`. Include
`replaces` to close an earlier open correction and submit new words in the
same save. Highbay returns the saved correction and its disposition. A retry
of identical input returns that correction. A stale revision, an existing
proposal, or reuse of the key with different input returns `conflict`.

#### `withdraw_brief_correction`

`DELETE /changes/briefs/{change_id}/corrections/{correction_id}`, the browser
user. Send the displayed `outcomes_revision` as a query parameter. Highbay
closes an open correction and returns its withdrawn disposition. The saved
direction stays intact. A retry of a successful withdrawal returns the same
disposition. If the request has already been applied, reopen the brief to
submit a new correction or request a change on the proposal.

#### `send_brief_to_architect`

`POST /changes/briefs/{change_id}/send`, the browser user. Wakes the Architect
for the saved change, or retries an unconfirmed wake. For a request during
repository setup, Highbay retries a notice only where the request's actions
offer it (`actions.notice` is `retry`), and only on the request's own commit.
An unconfirmed first notice can be retried while that commit's checks run or
its baseline tests fail. A plan's unconfirmed notice can be retried beside the
request's Start (`actions.start` true and `actions.notice` `retry`) before the
commit's dependency or service import check runs, during the import review,
and after the tests pass: the retry sends the plan's notice and starts nothing.
Otherwise the saved scope must match the current passing commit and a
confirmed or active notification for that scope is reused.

If `HEAD` moved, including to a commit without a Go module or to a branch with
no commit, the request offers no retry, and once first use has ended a plan
offers only its Start. A send for an unconfirmed notice the request no longer
offers to retry returns `unprocessable` (`422`) and wakes no one: start or plan
the saved request again with
[`start_saved_repository_brief`](#start_saved_repository_brief). If the
project channel or required agent is unavailable, the response identifies the
cause.

#### `begin_change`

`POST /changes/begin` or MCP tool `begin_change`. The Architect saves the
person's words and opens the request. Repeating the same words in the same
session opens that request until it has a proposal. After that, the same
words start a new request.

Both request starts return `BegunChange`. Check `request.type` before using
`request.value`.

| `request.type` | What the Architect receives in `request.value` |
| --- | --- |
| `opened` | The same request as [`get_brief`](#get_brief), including its `change_id`, `revision` and any `next_action`. |
| `saved_only` | Highbay saved the request but could not open it. The reply gives the saved `revision` and the exact `get_brief` arguments. Call that tool to open the request without saving again. |

Opening the request settles its first notice. During repository setup,
`next_action` says who acts next and what to do. For example, if the person
must choose **Start designing**, the Architect waits. The page shows the
Architect at work only when the Architect or Highbay has the next step.

#### `get_brief`

`POST /changes/briefs/{change_id}/open` or MCP tool `get_brief`. The project's
Architect and Skeptic can read the person's original words, local attachment
paths, and required `revision` (`>= 0`, which changes whenever the direction,
its corrections, or the request's repository scope changes). During first-use
repository setup, the Architect also receives `adoption`, `next_action` (who
acts next for this request's setup and the exact step, including both commits
when the saved commit is stale), and the request's `repository_scope`.

- For a request saved with `progress: "save"`, a request the Architect began
  with [`begin_change`](#begin_change) that the person has not started, or a
  plan-only request whose scope and outcomes are recorded for its commit once
  that commit's checks pass with no other setup step or correction open,
  `next_action` is `start_request` (actor `person`).
- While Highbay runs checks for an explicitly started feature, or while the
  latest baseline of the request's commit is `tests_failed` on a planned or
  started request, `next_action` is `record_outcomes` (until the Architect
  records scope and outcomes on that commit) and then `wait_for_checks`. Both
  carry `BriefCommitChecks` (`commit` and `state`: `running`, or `tests_failed`
  with `FailedBaseline` containing `op_id`, up to 10 `failures` with optional
  `output_cursor` for [`read_check_output`](#read_check_output),
  `failure_count`, and `capture`: `complete`, `partial`, or `unavailable`).
- Otherwise, a plan-only request whose scope and outcomes are not yet recorded
  for its commit gets `plan_request` (`RequestPlan{commit}`, actor
  `architect`): the Architect records them for that commit with
  [`record_brief_outcomes`](#record_brief_outcomes), and design waits for the
  person's Start. A plan runs nothing, so this holds after the tests pass,
  while other setup steps remain, and after the checkout moves to another
  commit.
- Once checks pass for a request whose saved `outcomes.planned_commit` differs
  from `repository_scope.commit` (or is absent), `next_action` is
  `recheck_outcomes` (`OutcomesRecheck{commit}`). Design waits until the
  Architect calls [`record_brief_outcomes`](#record_brief_outcomes) on that
  commit.
- `address_correction` names a saved correction to address before other steps.

Highbay records `architect_read_at` when the Architect first opens the brief
at its current scope with no step waiting on the person. For example, reading
before the person chooses **Start** leaves the request waiting for that choice.
The Architect also receives any saved outcome report and a window
of `repository_documents` from the saved repository scope or the current
commit. The window gives the first 40 Markdown paths within 4 KiB and reports
how many remain, including counts by folder. The Skeptic
reviews the original request and attachments without advancing that delivery
state. A missing or unowned brief returns `not_found`.

#### `record_brief_outcomes`

`PUT /changes/briefs/{change_id}/outcomes` or MCP tool `record_brief_outcomes`,
the Architect. Save what the first proposal should cover. Send the full scope
and outcomes and `revision` from `get_brief` (or from the last direction write)
as `previous_revision`. The revision covers the direction, its corrections, and
repository scope changes. Highbay records the request's current commit as
`outcomes.planned_commit` when the request has a repository scope. When
`next_action` assigns a correction, use
[`address_brief_correction`](#address_brief_correction). Highbay keeps saved
private source reads and adds newly consulted sources from the report. The
result names the next step, including `wait_for_checks` while checks run or
baseline tests fail.
When the request moved to a new commit (`recheck_outcomes`), Highbay does not
replay an earlier commit's direction; sending the same scope and outcomes
confirms them on the new commit, and if a person's settled correction fixed the
direction wording, changing those words returns `conflict` (`409`) so only the
person changes settled wording (confirm the same words or ask the person via
[`ask_person`](#ask_person) to request a change from the request's page).
Calling `record_brief_outcomes` on a request saved with `progress: "save"`
returns `conflict` (`409`, `"the person saved this request without starting it;
wait until they plan or start it"`). A stale report, a competing report after a
correction, or a direction change after the first proposal also returns
`conflict`. The person's brief and files remain available.
To report newly consulted private sources on their own, use
[`record_brief_source_reads`](#record_brief_source_reads). The evaluated design
document carries the facts the proposal relies on. Use repository-relative
paths or shared URLs in design-document links. `refresh_story` refuses links to
local files. `propose_change` and `revise_change` refuse design documents that
include a machine-local path recorded with the brief and identify the document
to edit.

#### `address_brief_correction`

`PUT /changes/briefs/{change_id}/correction-response` or MCP tool
`address_brief_correction`, the Architect. When `next_action` assigns a
correction, send the brief's current `revision` from `get_brief` (or `revision`
in the most recent direction write result) as `previous_revision`. Send one
response. Reword the selected item, remove a selected outcome when another
remains, identify the existing wording that covers the request, or ask for
clarification. Highbay saves the response with the current direction and any
`additional_source_reads`, then returns the saved revision and next step. The
privately recorded sources remain available to the proposal checks. A stale
answer, a correction that no longer needs a response, or a saved proposal
returns `conflict`. A missing or unowned brief returns `not_found`. An
unchanged rewording, an attempt to remove the scope or the only outcome, a
reference to absent wording, or an unfinished migration returns `unprocessable`.

#### `record_brief_source_reads`

`POST /changes/briefs/{change_id}/source-reads` or MCP tool
`record_brief_source_reads`, the Architect. After the first direction report
and before saving the first proposal, send a nonempty `source_reads` list with
the sources just consulted and the facts they establish. Highbay adds each
distinct observation once and returns the number `added`. A replay during
that interval returns zero. The saved wording, direction revision and next
action stay the same, including while a correction or clarification is open.
The first proposal checks the saved private locators before it can be written.
A missing or unowned brief returns `not_found`. A brief that has no saved
direction or already has a first proposal returns `conflict`.

#### `list_changes`

`GET /changes`. **Input:** none. **Output:** `ChangeList` (`changes`,
`designing`, `unreadable_changes`, `version`, `approval_available`, `initializing_phase?`, `draft_state?`,
`target_branch?`, `open_build?`).

Lists the project's Change Cards, newest original brief submission first
(ties by `change_id`). `designing` holds saved briefs whose Change Cards have not
been proposed yet. Each entry gives the change ID, an excerpt of its
brief, the submission time, and the Architect's first read time when
Highbay has observed that read. While [`init_project`](#init_project) is actively creating a
starter project, `initializing_phase` reports the current setup phase so an open
workspace can display live setup progress, and the read skips
workspace promotion and Story-evaluation checks so it answers without waiting
for `init_project` to release the workspace; `initializing_phase` is omitted
otherwise. While `changes` is empty and `initializing_phase` is omitted,
`draft_state` reports progress toward the project's first Change Card
(`initialized`, `editing`, `evaluating_story`, `story_ready`, or
`story_failed`), and is omitted before starter/draft work begins or once a
Change Card exists. Each item has `change_id`, `summary`, `status`
(`needs_confirmation` or `confirmed`), the `request_revision` in force,
`proposed_revision` while a proposed revision waits, `saved_at`, and
`latest_verification`, absent when no run was started or while
`verification_unreadable` is true. A running summary carries
the [current verification progress](#get_verification), and a new stage
changes the version returned by `wait_for_changes`. `last_merge` names the
revision and exact verification run of the latest landing Highbay recorded.
An Architect can use `drawing_refresh` on a Change Card to resume work after
connecting from an editor or terminal. Call `get_brief` with that change ID
and follow the action for the authorized commit. The refresh appears while
that checkout is current and until the Architect saves the revised proposal.
Use [`get_build`](#get_build) to see the open build's result, including a
merge Highbay observed in Git before recording it.
`approval_available` is
`false` while `initializing_phase` is present, and `false` when the server runs
no verification, even with a promotion target, the
release check that stored promotion settings configure. It is also `false`
when resolving that target fails: the list still answers, and the error is
recorded on the read's span
(`highbay.controlplane.list_changes`, or `highbay.controlplane.wait_for_changes`
on each of its polls). Outside initialization, a server started by `highbay`
always runs verification, with or without promotion settings, so there it is
`true` unless resolving stored promotion settings fails.
`open_build` gives the current evaluated revision and the time the build
first opened. The owner reads the exact target and its agreement list with
[`get_workspace`](#get_workspace).
While `open_build` is present, `target_branch` names the local branch checked out in
the project: the branch [`approve_and_merge`](#approve_and_merge) and
[`merge_change`](#merge_change) merge into. It is omitted without `open_build`
or HEAD is detached, and also when reading it fails; the error is then
recorded on the read's span and the merge reads the branch again itself.
`version` changes when listed values, agreement placement, a build, the team,
the Story evaluation, or the live target changes. If a card or its original
brief cannot be read, the list keeps the readable changes and reports the
missing entries in `unreadable_changes`, with the same fields as `unreadable`
in [`get_workspace`](#get_workspace). If the project build history cannot
be read, the list omits the build and reports the history there too.
An unreadable latest verification sets `verification_unreadable` and the
change omits `latest_verification` until a newer run can be read.

`latest_verification` describes the change's most recently accepted run:

| Field | Meaning |
| --- | --- |
| `run_id` | The run, as [`get_verification`](#get_verification) reads it. |
| `state` | `running`, `passed`, `failed` or `not_completed`. |
| `get_verification` | Arguments to inspect this exact run. Only agents allowed to inspect a run receive them, and only for `failed` or `not_completed`. |
| `inputs_current` | `true` when the run names the agreed revision and the tests a run of that revision would use. Without stored verification settings, the change's build must be of the agreed revision and its accepted tests commit must be the run's; a later report, or the acceptance of another commit, makes the fact `false`. With stored verification settings, the run must have used the evaluator those settings name: the same repository, commit, module and command. |

The latest run stays readable as history whatever `inputs_current` says. The
fact compares the revision and the tests only: it says nothing about working
files, a deployment or an approval.

#### `get_workspace`

`GET /workspace/overview` for the browser session of the project owner.
Returns required `version`, `team`, `activity`, `designing`, `ready_proposals`,
`ready_agreements`, `waiting_agreements`, `preparing_agreements`,
`waiting_agreement_details`, `set_aside_agreements`, `checkable_merges`,
`agreement_summaries`, `merged`, `has_current_design`, `waiting`, and
`unreadable`, plus optional `open_build`,
`target_branch`, `target_branch_commit`, `initializing_phase`, `adoption`,
`test_repair`, `migration`, and `current_design_source`.

While a baseline or design dependency check runs, `adoption.running_check` names its `op_id` and
what Highbay observed of it in `progress`. A check the owner stopped, shown
as `stopping`, carries it only while its progress is `unsaved`:

- `preparing`, with `step` `source` while Highbay copies the committed
  module and `modules` while Go downloads its modules. A design dependency
  check reports `dependency_source` while Highbay prepares the checked
  repository and `dependencies` while it checks the selected Go module graph.
- `testing`, with the `finished` and `failed` package counts Go reported so
  far. Counts arrive at most every five seconds.
- `unobserved` when the check started before this server started. This
  server can neither follow nor stop it.
- `unsaved` when Highbay could not save the check's result and keeps trying
  until a save succeeds. `reason` is `no_space` when the disk or quota that
  holds the project's state folder, where Highbay saves the result, is full, so
  freeing space lets the next try succeed, and `storage` for any other
  failure. The check can't be stopped meanwhile.
  Whether its Go commands ended is for the saved result to say once a save
  succeeds.

Highbay keeps this progress in memory and never saves it. A change in it
changes the workspace version, so an open
[`wait_for_changes`](#wait_for_changes) returns. The field is absent once
the check stops reporting as running, except for a stopped check's
`unsaved` result.

The owner's workspace returns `last_completed` with the Activity observation
for a repository check and with `test_repair.running_check` for a repair. It
contains the package import name and `passed`, `failed`, or `skipped`, from the
same report as the counts. The field first appears when Go reports a package
completion. A skipped package can be one without tests. After a restart, the
earlier check is unobserved until Highbay can report its saved verdict.

While this server checks a Test Repair, `test_repair.running_check` follows
the candidate's operation, then the original tests' operation if they need
a separate run. A dependency update also reports the `repair_design` step
while Highbay evaluates the committed design. The workspace uses these
reports for the Highbay row in Activity. The repair's saved candidate and
test evidence keep their own verdicts and output IDs.

The workspace includes the cause of an incomplete baseline when Highbay
recorded it. `time_limit` means an `interrupted` check reached its deadline.
`dependency_preparation` and `service_imports_unreadable` identify a
`setup_failed` check for which Highbay recorded that cause.

In `waiting_agreement_details`, `order_blocker` names the exact saved revision
that must be reconciled with earlier agreements or the merged design before
later requests can enter a build. Highbay omits it when no agreement stops the
ready list.
`approval_blockers` lists the exact waiting agreements that fix confirmed
defects in the current build. Each entry names the saved change and revision.
Validate also shows the first required fix when it is still a proposal.

`conversation_activity` gives the latest readable incoming position in the
Project channel and among the messages sent directly to you. Each position
names its target, its Chorus stream generation when known, and the latest
incoming sequence. Zero means the current view has no retained incoming post
from someone else. Service and system notices do not count. When Chorus is
unavailable or Highbay has yet to read a view, the result omits
`conversation_activity`. An omitted generation gives no evidence that a
stream was replaced. Read positions come from [the displayed
conversation](#get_team_conversation).

The running server returns `workspace_replaced` (`422`) when it confirms
the project folder was replaced. Discover shows how the owner can reopen the
project. It shows its ordinary reconnect state for a lost connection.

- `current_design_source` identifies the checked-out commit, saved diagram
  layout version, and whether the commit passed verification. The browser
  uses these fields to open Current design and follow it as the source changes.

- `activity` groups observed agent work and Highbay operations by project,
  change, exact build target, or verification run, in that order. Subjects of
  the same kind follow ID order. Each subject lists agents in team order,
  followed by saved Design updates in queue order and Highbay operations.
  An agent's `state` is `current`, `idle` (only its completed milestone rows
  remain), `reported`, or `stopped`. A `reported` state carries the
  `last_report` of a running role that Highbay does not see working. It
  stays until Highbay starts a new program for the role or the role's build
  assignment changes; a later turn of the same program does not end it, and
  that program's next report replaces it. A stopped state has a
  `last_report` with `reported` or `none`. A
  report carries the saved headline, checklist, timestamp, and its original
  subject. A build report's `assignment` is `current`, `earlier` when Highbay
  has read that the role's assignment changed or its build ended, or
  `unknown` while Highbay has not read the build's assignments. The page
  labels only an `earlier` report as past work. While the assignments are
  unread, a Builder's or Tester's report on the build this page shows stays
  with that build. Passing results that need your review appear in `waiting`. While
  Highbay checks the Architect's draft after `refresh_story`, the project
  subject carries a `design_check` entry whose `step` names the stage the
  check is in: `reading_draft`, `compiling`, `generating` (Goa code generated
  in memory, never written to the project), `finding_service_code`, or
  `finishing`. The entry appears at `reading_draft` as soon as
  `refresh_story` starts reading the draft, before the check itself starts.
  A check skips stages its draft does not need. The entry stays on the
  project because the draft names no change. It disappears when the check
  ends, or when `refresh_story` fails before starting the check.
  While a first-use check holds Highbay's check slot, the project subject
  carries a `repository_check` entry for it, whichever commit is checked
  out: after a checkout of another commit, `adoption` describes that commit
  while the entry follows the check. Its `state` is one of:
  - `progress`, while the check runs or its result waits to be saved, with
    `check` (`dependencies` or `baseline`) and the `observation` that
    `adoption.running_check` describes, including `unobserved` after a
    restart and `unsaved`, also for a check the owner stopped.
  - `stopping`, with `check`, while the owner's stop ends the check's Go
    commands.
  - `dependencies_passed`, while a passed dependency check waits for its
    next step to take the slot.
  - `service_imports`, while Highbay checks the passed baseline's service
    boundaries. It reports no progress.

  A check that waits for the owner's confirmation (`adoption.unconfirmed_check`)
  has no entry.
  A change in activity can wake the browser through `wait_for_changes`.
- `has_current_design` is `true` when the project has at least one merged
  change or a committed Goa Golden Path repository design readable under
  **Current design**.
- `designing` and `ready_proposals` list the newest original brief submissions
  first. `merged` lists the latest landings first. Both orders use change ID
  for ties. `waiting` lists unanswered Project channel requests oldest first.
  `ready_proposals` includes proposals that allow Agreement with an explicit
  review waiver. Work checks that the proposal saved the required comparison.
  The proposal view and Agree open its exact files and report how to recover
  if a read fails. The `proposal` entry in `waiting` asks the owner to act when
  the proposal is ready for ordinary Agreement.
  A `review_recovery` entry opens the exact proposal's Overview when its
  review needs a retry or Highbay cannot confirm that the Skeptic can receive
  it. It carries the proposal's `change_id`, `request_revision`, and
  `summary`. Independent questions can still show in `waiting` during review.
- Each entry in `designing` (`WorkspaceChange`) carries `change_id`, `summary`,
  and `state` (`ChangeStage`: `brief_saved`, `reading`, `recheck`, or
  `proposal`, the same value [`read_submitted_brief`](#read_submitted_brief)
  returns). `recheck` means the request moved to a commit its saved direction
  was not recorded on, so drafting waits until the Architect records the
  direction on that commit (**Recheck plan** in Work). When `state` is
  `proposal` — including a replacement proposal waiting beside an open build or
  merged agreement — `request_revision` names that exact proposed revision.
  `review_recovery` names the action for the incomplete review at that
  revision. It stays on the Work row when the owner keeps the proposal for later.
  When the owner chose **Not now**, `deferral.question_keys` lists the
  questions they can still answer when they reopen that revision, and
  `deferral.agreement_ready` reports whether ordinary Agreement can proceed
  without a review waiver.
  Saved briefs carry `delivery` (during repository setup, including `state:
  "saved"` and required `planning`). Every row carries server-computed
  `actions` (`start`, `plan`, and `notice`); a row with nothing to offer has
  `start` and `plan` false and `notice` `none`. During first use a `proposal`
  row also carries its request's `delivery`. Its `actions.start` is true only
  when the proposal was drafted on an earlier commit than the one checked out
  now, so the request's own Start no longer covers the checkout.
- During first use, until a change lands on the project,
  `adoption` (`WorkspaceAdoption`) reports the observed `repository`
  classification (`new`, `not_go`, `scan_incomplete`, `go`, `goa_off_path`, or
  `goa_golden_path`) and readiness findings, optional latest `baseline` check,
  optional `previous_baseline` failure retained with a fresh check on the same commit,
  optional `service_imports` (`ServiceImportReview`), and the single workspace
  step `next_action` (`write_request`, `resolve_findings`, `run_baseline`,
  `wait_for_baseline`, `fix_tests`, `prepare_dependency_update`,
  `check_design_dependencies`, `checking_design_dependencies`,
  `retry_design_dependencies`, `restart_check`, `confirm_check_stopped`,
  `retry_check_cleanup`, `rerun_baseline`, `prepare_service_imports`,
  `checking_service_imports`, `retry_service_imports`,
  `review_service_imports`, or `send_request`). On `retry_check_cleanup` and
  `rerun_baseline`, the baseline reached a verdict that Highbay does not use
  until its temporary files are verified removed; see
  [`retry_check_cleanup`](#retry_check_cleanup). On `confirm_check_stopped`,
  `unconfirmed_check` names the dependency check or baseline that waits for
  the [owner's confirmation](#confirm_check_stopped). While the commit's
  dependency check runs or stops, when it needs an explicit retry, when a
  server stop interrupted it, and on `review_service_imports` once it passed,
  `dependency_check` gives its `op_id`, `commit`, `state` (`running`,
  `stopping`, `stopped`, `failed`, `passed`, or `interrupted`) and, when it
  failed, the `message` to act on. An interrupted check ended with the server
  before it saved a result, and none of its commands still runs. It is
  neither a failure nor a stop: the next Start runs it again, then the checks
  it was holding up. During a service import review, a passed check means the
  review's Starts run no check before design; without one, each Start runs
  the dependency check first. If the dependency check cannot parse a line of the
  selected commit's `go.mod`, the workspace returns `resolve_findings`
  and a finding linked to that committed file. On `restart_check`, the owner
  [stopped](#stop_repository_check) this commit's dependency check or
  baseline, and only [`retry_repository_check`](#retry_repository_check)
  starts it again. After the baseline passes,
  `prepare_service_imports` waits for the owner to start design, and
  `checking_service_imports` means the server is checking the committed design.
  If no inventory is saved and the commit has modular service designs, the
  authorized check looks for a Model that binds those services. A completed
  check with no bindings records that there are no service boundaries to
  review. It grants no import exceptions.
  On `retry_service_imports`, `import_check_failure.message` explains why the
  check stopped. Retry from the [saved request](#start_saved_repository_brief).
  **Refresh repository status** reads the latest checkout and saved result.
  When upgrading a passing check that skipped the boundary scan, Highbay
  rechecks the files at that exact commit. Return to the tested checkout or
  check the current commit if it moved. Any design evaluation still needs
  the owner's Start. Use the upgraded binary to reopen workspaces where it
  has recorded that the checked design has no service boundaries. Earlier
  binaries cannot read that result.
  When Highbay finds existing violations on the current `repository.commit`,
  `service_imports` gives `total` and `groups` (each
  `ServiceImportGroup` carrying `policy`, `count`, `file`, and `detail` for the
  first affected file in source order), and `next_action` is
  `review_service_imports` until a pending brief for that commit records
  `migrate_first` or `leave_as_is` (after which `next_action` becomes
  `send_request` while `service_imports` remains readable).
  `send_request` means that no step of these checks remains, so the request
  that owns the reading comes next: in Discover during first use, sending a
  request; in a migration's `recovery`, the step its `state` names.
- When the owner has a saved baseline repair record, `test_repair` reports its
  `TestRepair` state, server-computed `worker_action` (`none`, `resume`, or
  `retry`), candidate evidence (`changed_files`, `candidate_check`, and
  `original_test_proof`), and live `approval` gate (`available` or
  `unavailable` with `reason`), even if the branch moved after the repair
  started.
- When the owner authorized a migration, `migration` reports the
  `RepositoryMigration` workflow (`migration_change_id`, optional
  `feature_change_id`, `starting_commit`, `target_branch`, `module_path`, `checkout_commit`, `can_stop`, optional
  `migration_commit` and `feature_commit`, optional `cleanup`, optional
  `recovery`, and `state`:
  `waiting_for_baseline`, `waiting_for_architect`, `retry_architect`,
  `ready_to_plan`, `restart`, `review_service_imports`, `unowned_files`, `designing`, `cleanup`, `checkout_changed`,
  `original_folder_required`, `module_changed`, or `ready`) even after `adoption` clears when
  the migration opens its design.
  For `checkout_changed`, `target_branch` and `checkout_commit` identify
  the branch and commit where the saved request can continue. The commit
  can come from a newer passing baseline before a separate migration opens.
  For `original_folder_required`, the project owner must stop Highbay,
  restore the original folder at the project path, and open the saved request
  again. The migration and any cleanup evidence remain saved.
  `ready_to_plan` means the checks passed on `starting_commit` and the
  Architect has not been asked to plan the migration, for example because
  another commit was checked out when they finished;
  [`continue_repository_design`](#continue_repository_design) sends that notice.
  `restart` keeps the saved migration choice on the passing commit.
  `review_service_imports` asks the owner to submit a choice with
  `import_check_op_id` from the passing rerun before that migration may start.
  `unowned_files` means the passing baseline of the current checkout found Go
  files that no service in the design owns, so the migration cannot start;
  `adoption.service_imports` names them. `ready` without `migration_commit`
  means a newer passing Golden Path commit on the migration's branch has no
  service import findings, so no migration is needed: `feature_commit` names
  that commit, and `start_saved_repository_brief` with it and no `strategy`
  sends the same request to the Architect as an ordinary request. Its first
  submission keeps the original `migrate_first` choice.
  After a change lands on the project, a migration held for a saved feature
  whose own card has not opened needs the checks of the branch's new commit.
  `adoption` is then absent, and `recovery` (`WorkspaceAdoption`) reports
  those checks while the checkout is the migration's original folder,
  repository, branch and module: the baseline with its failures and output,
  the service import review, the design dependency check, and a running or
  stopped check. The owner runs, reruns, stops and restarts them with the
  same operations as in first use, and only for this migration. Failed tests
  read `fix_tests`: rerun them after a fix on the same commit, or check the
  new commit after committing one. Highbay offers no test repair here. A
  rerun that needs a fresh choice reads `review_service_imports`, as in first
  use. Once the checks pass with no step left, `recovery` keeps the passing
  baseline, its output and the service import findings of that check with
  `next_action` `send_request`, and `state` is `restart` or `ready` with the
  passing commit. The person has not reviewed those findings: a restart keeps
  the `migrate_first` choice, so the separate migration covers them on that
  commit, and it records no import review and accepts no exception. The
  feature then restarts only through the owner's
  `start_saved_repository_brief` with no `strategy`, for the commit of the
  check the card showed: after a check of a newer commit replaced it, that
  Start returns `conflict` (409). On another branch `state` is `checkout_changed`;
  `target_branch` names the branch to check out, and `checkout_commit` keeps
  the commit recorded earlier. When the original folder no longer holds
  `module_path` in its original repository (`go.mod` names another module,
  there is no `go.mod`, or the folder belongs to another Git repository),
  `state` is `module_changed`, in first use too: no check of that checkout
  serves the migration, and the feature waits until that module is back on
  `target_branch`, which brings back its checks. Other requests continue
  meanwhile.
- When a build is open, `open_build` identifies its exact revision, start time,
  optional checked and total service slice counts (`checked_slices`,
  `total_slices`), and `target_progress` (`BuildTargetProgress`).
  `target_progress` reports `target`, optional `previous_target`, `setup`,
  `phase` (`preparing`, `setup_blocked`, `implementing`, `verifying`,
  `verification_blocked`, `verification_failed`, `repairing`, or
  `review_ready`), `paused`, `running_attached_workers`, `worker_blockers`
  (`ended_managed`, `needs_attention` with `reason` in `auth`, `permission`,
  `question`, `unknown`, `error`, or `first_turn_without_tools`, `unavailable`, or
  `working_copy_review` with the observed commit, an `on_branch` or `detached`
  checkout, expected branch
  and base, relative copy folder, bounded path list and total), optional
  `assembled_commit`, optional `auto_verify_failure`, and optional
  `verification` (`latest_attempt` and optional `repair_attempt`, each carrying
  `number`, `target_id`, `run_id`, `state`, `inputs_current`, `accepted_at`,
  up to three `failure_reasons` from reported checks or suite execution,
  `missing_required_test_count` when the suite omits required Story tests, and
  [`progress`](#get_verification) while running). Open the saved result for
  the missing flow names and the full set of checks. The workspace also returns
  `target_branch` and `target_branch_commit` when available.

Each request in `waiting` identifies a saved proposal, an unanswered question
in that proposal, a Design update
needing attention, an agent request (`WorkspaceAgentRequest`), a working copy
review on the open build, or a passed
verification of the open build's agreed revision. Agent requests use `kind`
values `auth`, `permission`, `question`
(always surfaced unless suppressed, including for a finished worker asked to
try something in the running app on **Try it live**), `unknown` (a blocked terminal without
a specific prompt kind, shown for helper roles and for the Architect,
Builders, Testers, and Skeptics while they owe work), `error` (a failed
session that still owes work), and `first_turn_without_tools` (a managed agent
that finished its first assigned turn without using Highbay tools). A
`person_question` request is an open question an agent saved with
[`ask_person`](#ask_person): it carries `question_id`, the asking agent's
`role`, `handle`, and optional `service_key`, the `subject` (the change the
question is about, or the project), the typed `question` text, and its
Markdown `context`, which is empty if the asker provided none. **Needs you**
shows the question alone. **Respond** shows the question and its context. The result also
includes `asked_at` and the saved Project channel post identity in `message`
(`TeamMessageRef` with `channel`, `seq`, and `sent_at_ms`). A reply in Respond
or in Project channel records the answer, wakes the asker, and clears the
question from **Needs you**. It also clears when you choose **Dismiss** via
[`dismiss_person_question`](#dismiss_person_question), or when the asker
withdraws it with [`withdraw_question`](#withdraw_question). While a build is
paused, a live terminal prompt remains available in **Needs you** and the
agent's Activity. The build stays paused and saved working-copy reviews remain
available. Worker errors and missing workers in a paused build do not ask the
owner to recover the agent.
If a saved request or the project's build history can't be read, the response
lists it in `unreadable` beside everything it could read. Highbay leaves the
file where it is. Each entry has a `subject`, `request` or `build_history`, and
a `recovery`, which is what you can do about it. A request's entry also has its
`change_id` and `summary` when its saved files supply them.

| `recovery` | What happened | What to do |
| --- | --- | --- |
| `retry` | A saved file couldn't be opened this time. Nothing was removed. | Read the workspace again. If it keeps failing, check disk access and file permissions. |
| `new_request` | The text you submitted is damaged or missing, and the request has no design yet. | Submit the request again. |
| `reset_project` | A saved design, the text of a request that has a design, or the build history is damaged or was saved by an older version. | Run [`highbay reset`](#highbay-reset). Until then, [`refresh_story`](#refresh_story) and [`add_to_build`](#add_to_build) may refuse. |

While the build history can't be read, `ready_agreements` is empty, because
Highbay can't tell which agreements are already built.

A read of one request fails with `saved_state_unreadable` (`500`) when it needs
a file that can't be read. The error's `state` has the same fields as an entry
here and names that one file, so open the request to see which file and step
apply to it. For example, [`get_change`](#get_change) returns the build history
as its `subject` when the request itself reads and the history doesn't.

#### `wait_for_changes`

`GET /change-updates?since=<version>`. **Output:** `ChangeListVersion`
(`version`).

The workspace passes the version from [`get_workspace`](#get_workspace).
The wait answers when the version differs from `since`, including when a card
becomes unreadable or can be read again. After a few seconds with no changes,
it returns the same version. The wait is traced outside the diagnostics history.

#### `get_change`

`GET /changes/{change_id}` returns `ChangeDetail`. The `card` field holds the
Change Card. For coding agents, `verification` also reports
`latest_verification` and `verification_unreadable` as in [`list_changes`](#list_changes).
For example, a failed run with `inputs_current: false` does not establish
that the current design fails. A Skeptic sees the outcome but receives no
call to open the run. If Highbay cannot tell whether the open build was
discarded, it still returns the readable card and sets
`verification_unreadable` to true.

Reads one Change Card and changes nothing. The card's fields describe the
agreed revision, or the only revision while none is confirmed; `answers`
holds the user's answers to its questions. A proposed revision waiting beside
an agreed change is returned in `proposed_revision` with its `prompt`,
`summary`, `ambiguities`, `examples`, `preserved_behaviors`, `stories`,
`request_revision`, and `changed_design_files`: the authored design files
that differ from the ones the agreed revision was made from (added, removed
or changed), in path order. Those can be any Go file under `design/`,
`services/<svc>/design/` or `diagram/` other than `_test.go` and `_gen.go`
files, or a Markdown file under `docs/design/`, outside
hidden, `testdata` and `vendor` folders; never `go.mod`, `go.sum` or
`diagram/*.json`. The server checks each saved
revision's digest when it reads the file. `not_found` (`404`) means no card
has this `change_id`. When the card or the project's build history can't be
read, the call returns `saved_state_unreadable` with
[what to do about it](#get_workspace).

`last_merge` names the revision, target, and passed run of the latest landing
Highbay recorded, with the branch and commit when available. It may describe
an earlier revision of the same change. When the owner approved that exact
result, `landed_approval` reports the saved decision. A current candidate
requires its own live approval. [`get_build`](#get_build) reports a merge
Highbay observes in Git while its build is open.

The card and a proposed revision also carry the Skeptic's review of that
revision:

| Field | Meaning |
| --- | --- |
| `skeptic_status` | `pending` (a complete system design awaits review), `running` (the Skeptic started), `reviewed`, `same_model_family` (reviewed by the same agent family as the Architect), `waived_while_running` (the user agreed before the review finished), or `did_not_run` (the Skeptic could not start, the draft is incomplete, or no review applies). |
| `skeptic_findings` | The review notes, as [`submit_design_review`](#submit_design_review) records them, carried forward across revisions. |

The Architect and the Skeptic read a card's design overview through
[`get_studio_snapshot`](#get_studio_snapshot), then its exact parts
through [`read_design_detail`](#read_design_detail).

The change's latest revision, the proposed revision when one waits and
otherwise the card, also reports the answers the user has chosen on it and not
yet confirmed, each keyed by question `id`. They are recorded by
[`send_team_message`](#send_team_message) with a `revise_answers` context and
are never part of `request_revision`.

| Field | The answers it holds |
| --- | --- |
| `draft_answers` | Answers the revision already implements: one of the question's `options`, and its `draft_option` when it names one. `confirm_intent` accepts each as it stands. On an agreed revision an answer here can equal the confirmed one, after the user took back a change they had asked for. |
| `pending_answers` | Answers the user is waiting for the Architect to implement: the user's own text, or an option other than the question's `draft_option`. They move to `draft_answers` on the revision that implements them. |

A saved approval is returned in `approval` only while the tests chosen for
its revision are still at the approval's `suite_commit` and, when promotion
settings are stored, the release binaries still have the approved digests. A
later report of the tests, the acceptance of other tests, a build after which
Highbay does not accept the same commit again, or changed release binaries
hide it; the card file keeps it.
A build started after a merge or drop is a new numbered build on a new
`highbay/tests-<n>` branch at the project's current commit, so the earlier
approval stays hidden.
When the tests still match and promotion settings are stored but the
release binaries cannot be read, `unverified_approval` carries the saved
approval and the reason. Publish the binaries from the original run to the
commit's release folder and read the approval again. The read records why on
its `controlplane.check_approval` span through the
event `approval.hidden_tests_changed` when the tests changed, and the error
when the release binaries cannot be read.

#### `propose_change`

`POST /changes/propose`. **Input:** `change_id`, `story_refresh_op_id?`,
`outcomes_revision`, `analysis`. Both this call and [`revise_change`](#revise_change)
return `SavedDesign`. A successful save remains successful even when a read
fails. Check `design.type` before using `design.value`.

| `design.type` | What the Architect receives in `design.value` |
| --- | --- |
| `opened` | The Change Card in `card` and the saved revision's [design overview](#get_studio_snapshot) in `overview`. When a proposal waits beside an agreed revision, the overview describes `card.proposed_revision.request_revision`. |
| `card_only` | The Change Card in `card` and the exact `get_studio_snapshot` arguments to open the saved revision. |
| `saved_only` | The saved `request_revision` and the exact `get_change` arguments to read the current card. |

Saves the Architect's analysis of a request as a Change Card waiting for the
user, populating `ChangeCard.prompt` from the saved brief's words. Use a saved
brief's `change_id` from [`begin_change`](#begin_change) or
[`get_brief`](#get_brief). The operation returns `not_found` when the owner
has no saved brief with that ID. Highbay runs no model to propose or revise, so these operations need no
model key. The Architect reads [`highbay://golden-path`](#mcp-resources) and
sends `analysis` after evaluating the source for this change:

- For an ordinary proposal, edit the `.highbay-draft` folder and call
  [`refresh_story`](#refresh_story).
- For a separate drawing review, edit `repair_drawings.draft_folder` from
  [`get_brief`](#get_brief) and call [`refresh_drawing_review`](#refresh_drawing_review).

| Field | Content |
| --- | --- |
| `summary` | What changes for the user in one or two short sentences, up to 280 characters. |
| `ambiguities` | Card-level questions, each with a one-sentence `question`, at least two distinct one-line `options`, an optional `explanation` of up to 600 characters, and an optional `draft_option` naming the exact option the draft implements. For a system design, the Architect declares [Decisions](../story/README.md#causal-story-discovery-storydsl) on the affected flows or steps (answered with [`answer_decisions`](#answer_decisions)) and sends `[]`. |
| `examples` | Concrete card-level examples (`scenario`, `input_summary`, `expected_outcome`, and `verification_kind`: `deterministic` or `model_judged`). A card whose evaluated design is a system's (see [Design evaluation](#design-evaluation)) may pass `[]` when its examples live on Story flows (`required_tests[].example_ids`); any other card needs at least one (`examples: at least one example is required`). `verification_kind` is a saved label for people and the Tester. Verification runs the scenarios of the selected suite, the tests Highbay accepted for the build or, with stored [verification settings](#highbay-verification-and-highbay-promotion), the operator's evaluator; the label does not select how or whether one runs. |
| `preserved_behaviors` | The behaviors the change must keep, possibly none. |

Highbay numbers the questions `<change_id>-ambiguity-NN` and the examples
`check_01`, `check_02`, …, keeps every text as sent, computes
`request_revision`, and saves the card as `needs_confirmation`, even with no
question. With `story_refresh_op_id`, it saves what that succeeded
operation evaluated from the draft: its design, Stories, architecture,
`go.mod` and made-from record. Highbay saves these without rereading
the working draft. A project folder with a `go.mod` requires
`story_refresh_op_id` for a new card. With neither a `go.mod` nor
`story_refresh_op_id`, the card records no design.

Send the `outcomes_revision` used for the analysis. Use `revision` from
the opened request or from the result that last saved the direction (zero
before any saved direction or repository scope change). Highbay checks the
revision and `outcomes.planned_commit` when saving the proposal. If the
direction or scope changed, a correction is open, or the saved direction was
recorded on another commit, reopen `get_brief` to read the current direction
and what to do next. If addressing a correction changes the design, edit the
draft and refresh the Story before submitting the proposal.

A request keeps the project commit saved when the owner started it. During
setup, the draft must use that commit. After the project's first merge, an
ordinary request can also be proposed from the current commit, if that commit
contains the saved one in the same folder and Go module. For example, a
request started before another change merged is proposed after
[`update_draft`](#update_draft) and `refresh_story` on the merged commit. A plan,
a migration and a separate drawing review always use their saved commit.

When the evaluated design is a system's, Highbay compares it with the design
at the project commit the draft started from. If that design cannot be
evaluated, Highbay uses the changed authored files to scope specification
requirements. When the saved revision has no diagnostic that blocks Agreement
and at least one finished flow if it declares any, Highbay sets `skeptic_status` to
`pending` and starts the Skeptic; otherwise `skeptic_status` is `did_not_run`
until a later revision completes the draft (see
[`submit_design_review`](#submit_design_review)).

| Refusal | When |
| --- | --- |
| Invalid request (`400`) | `outcomes_revision` is missing or negative. |
| `conflict` (`409`) | `change_id` already has a card, the brief's `revision` differs from `outcomes_revision`, a correction is open, or the saved direction was not recorded on the request's current commit (`record_brief_outcomes` required first). |
| `drafted_before_drop` (`409`) | The user dropped a build after `story_refresh_op_id` was evaluated; call `refresh_story` to remake and evaluate the draft from the project folder, then propose again. |
| `unprocessable` (`422`) | `change_id` is blank; the analysis breaks a rule that spans fields (message starting `invalid analysis:`, such as a question that repeats an option or names a `draft_option` that is not one of its `options`); `story_refresh_op_id` does not name the owner's current succeeded `refresh_story` operation (the message names `refresh_story`); the project folder holds a `go.mod` and `story_refresh_op_id` is omitted; the draft uses a commit this request cannot be proposed from; or it adopts an existing program that was selected on an unrelated history. |

Highbay cannot judge whether an analysis is complete or right; the user does
that when confirming.

#### `revise_change`

`POST /changes/revise`. **Input:** `change_id`, `request_revision`, `prompt`,
`revision_note`, `story_refresh_op_id?`, `design_update_id?`, `analysis` (as for
`propose_change`, with `examples[].prior_id` and `removed_example_ids`).
The result is [`SavedDesign`](#propose_change) for this revision.

`prompt` is the change's complete feature request as it now stands, restated
in full: every requirement that still applies, with additions, changes and
removals applied, so a dropped or replaced requirement no longer appears. It is
never only the difference. `revision_note` says what this revision changes and why,
for example "Legal requires pre-approval before a listing goes live". The card
and a proposed revision return the note as `revision_note`. Confirming or
adopting the revision keeps it. A
card made by `propose_change`, and a revision saved before notes were recorded,
has none. The note is saved with the revision but is not part of its
`request_revision`, which covers `prompt` and the rest of the card's content:
a revision that repeats an earlier one's content keeps that `request_revision`
and records the newer note.

Saves the next revision of a change. `request_revision` names the latest
revision the Architect read: the waiting proposed revision's, when one waits,
otherwise the card's. It is checked when the call starts and again before the
save.

When checking a Design update, Highbay keeps the current revision and update
assignment if it cannot confirm that its Go commands stopped. The call
returns a [server fault that requires an operator check](#unconfirmed-studio-go-commands).

| The change is | The revision |
| --- | --- |
| `needs_confirmation` | Replaces it. |
| `confirmed` | Is saved as the proposed revision beside the agreed one, replacing any earlier proposed revision. The agreed revision stays in force with its answers, approval, Story and design source, and previews, builds, verification and approval keep working on it until the user adopts or declines the proposed revision. |

The Architect keeps or edits each current example by naming it in `prior_id`,
lists each dropped one in `removed_example_ids`, and restates the decisions
that still hold, because the revision has no confirmed answers of its own.
Kept and edited examples keep their IDs. Added examples get the lowest free
`check_NN`. The Architect sends only added, edited, and removed questions in
`question_edits`. Editing a question by ID keeps its place and any answer
that the revised draft still accepts. Highbay assigns IDs to new questions.

The answers the user chose on the revised revision bind the new one:

| The answer is | The new revision |
| --- | --- |
| In `pending_answers` | The revision must keep the question's ID and include the answer in `options` and as its `draft_option`. A refusal names the question and answer. On success the answer appears in the new revision's `draft_answers`. |
| In `draft_answers` | When the revision keeps the question, it must still accept the selected answer. The answer carries over unless the person needs to see a new option. |
| A confirmed answer of the agreed revision | Carries over to `draft_answers` when the revision keeps the question's ID, accepts the answer, and adds no other option. |

When applying a Design update, pass the `update_id` from `take_design_update`
as `design_update_id`. If the assignment requires evaluation, pass the
succeeded `op_id` from `refresh_design_update` as `story_refresh_op_id`.
For an unassigned revision or a first design, use
[`refresh_story`](#refresh_story) for the ordinary draft or
[`refresh_drawing_review`](#refresh_drawing_review) for a separate drawing
review. A card-only assignment can add the first design and must keep any
design already saved on the revision.

Highbay saves the evaluated design, Stories, architecture, `go.mod` and
made-from record without rereading the working folder. Omitting
`story_refresh_op_id` keeps every saved snapshot field of the revision it
revises, even with zero Stories. When the project folder has a `go.mod` and
the revision being revised has no design, Highbay requires
`story_refresh_op_id`.

On a system's card, the new revision also carries over the review and the
Decision answers:

- **Review.** When the new revision is incomplete (an evaluation diagnostic
  blocks agreement, or it has flows with none finished), `skeptic_status` is
  `did_not_run`. When it is complete, a card whose prior revision was
  incomplete—or a revision with `story_refresh_op_id` whose structure changed
  (containers, calls, streams, flows, or a step's key, kind, links, Area,
  agent or confirmation)—sets `skeptic_status` to `pending`, so the Skeptic
  reviews it; otherwise the prior status carries over. Review notes carry
  over, and a note whose target changed or disappeared is marked
  `stale_target`. Notes the Skeptic submitted after the user agreed without
  waiting for the review attach to this revision.
- **Decision answers.** When the Architect saves a revision with
  `story_refresh_op_id`, Highbay checks the structural changes required by
  an answer that is `pending_architect`. It also checks them when an answer
  is `options_updated` and the draft offers the exact commitment again.
  If the draft makes those changes, the answer becomes `confirmed`.
  Otherwise it becomes or stays `pending_architect`, and the evaluation
  reports `option_mismatch`. Without such a check:
  - a returning commitment becomes `confirmed` when its option declares
    `NoStructuralChange()`;
  - an answer in the user's own words, which names no option, stays
    `pending_architect` until the Decision's prompt or options change, and
    then becomes `options_updated`;
  - a `draft` answer becomes `options_updated` once the Architect replaces
    the draft option;
  - a `confirmed` answer becomes `options_updated` only when its option
    disappears and no transition verified it.

  A confirmed answer whose verified changes a later revision undid becomes
  `superseded`; `superseded_by` names the Decision whose changes undid them,
  or `intervening_edit`. See
  [`answer_decisions`](#answer_decisions).

  Studio shows **In this draft** on the option the displayed revision implements.
  Confirming the current option marks it even if the person originally answered
  in their own words. If someone selects an exploratory option, keep its label
  when finalizing it so Studio can identify the choice.

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | No card has this `change_id`. |
| `conflict` (`409`) | `request_revision` is not the latest revision, including the agreed revision while a proposed revision waits. |
| `drafted_before_drop` (`409`) | The evaluation used a design from before the user dropped a build. For an ordinary draft, call `refresh_story` to remake and evaluate it from the project folder. For an assigned evaluation, report `cannot_apply` with `report_design_update_attention` so the person can cancel or withdraw the update. Evaluate and save a fresh proposal before asking them to resubmit. |
| `unprocessable` (`422`) | Blank text, including a blank `prompt` or `revision_note`, an example not accounted for exactly once, an answer in `pending_answers` the revision drops or does not implement, a kept question that no longer accepts its answer in `draft_answers`, a missing current succeeded evaluation of the required source, a card-only assignment trying to replace a saved design, or an omitted `story_refresh_op_id` when the project has a `go.mod` and the revision being revised has no design. |

#### `confirm_intent`

`POST /changes/confirm`. **Input:** `change_id`, `request_revision`,
`reviewed_predecessors`, `reviewed_choices`, `reviewed_removals`, `answers`, `examples`, `waive_skeptic?` (default `false`), `waive_review_id?`,
`keep_architecture?`. **Output:**
`ChangeCard`.

Confirms a waiting card, refines an agreed card, or adopts the proposed
revision named by `request_revision`. Send the earlier requests from the
reviewed design in order in `reviewed_predecessors`. Each item names the
Agreement shown in Studio or the draft that is still waiting. When confirming
several requests together, use the saved Agreement returned by each earlier
confirmation. Send `[]` for a standalone change. If an earlier request
changes after review, Highbay returns `conflict` and keeps the proposal.
Read the latest proposal and review what changed before agreeing. The saved
Agreement uses those exact earlier Agreements. A draft that was still waiting
supplies no authorized choice, even if it is agreed to later.

The proposal's `agreement.review` from the HTTP `GET /studio/snapshot` route
supplies the earlier revisions, brief answers, examples, choices and removals
from the same read. Show each brief question with its answer and submit the
answers keyed by `question_id`. For an earlier request agreed in the same step,
use the review in its `proposal` state in `based_on`. Send the displayed `choices` as
`reviewed_choices` and `removals` as `reviewed_removals`. Send `[]` for an empty
list. If another tab changes “Email the summary” to “Text the summary” after
the review, Highbay refuses with `conflict` and keeps the proposal available
for review. Agreeing again to an agreement already in force saves no new
choice, so Highbay does not compare these two lists on that replay.

`answers` maps every open card question's
`id` to exactly one of its `options`, character for character (`{}` when the
card has none). When confirming a waiting proposal, send the saved answer if
one exists. If another tab recorded a different answer after you read the
proposal, Highbay returns `conflict` without saving the agreement. Review the
updated answer before agreeing. You can supply an answer to a question that
has none recorded. For a Studio change, `examples` must match the saved revision's
table. It may be `[]` when the examples live on Story flows. If you send a
different table, Highbay refuses the confirmation with `unprocessable` before
saving anything. Use **Request a design change** to give the Architect your
edits. To change a Flow Example, the Architect edits its Story and evaluates
the draft before saving the new proposal with [`revise_change`](#revise_change).
The design and coverage checks below still apply to changes to an existing
design. Use the proposal's saved example table when agreeing after review or
explicitly waiving the review shown.

For other changes, send at least one example. You can edit or add examples at
confirmation. Changed answers or examples give the card another
`request_revision` and clear its approval. A submission that changes nothing
keeps both and returns the approval as [`get_change`](#get_change) does.
Adopting makes the proposed revision the agreed one, records the user in
`confirmed_by`, and carries over no approval. When an
ambiguity declares `draft_option`, confirming an option that differs from
`draft_option` is refused with `unprocessable`: that choice requires the Architect
to update the draft design, Story, examples or preserved behaviors with
`revise_change` first, as does a decision no option expresses. Every
confirmation drops the answers recorded on the change (`draft_answers` and
`pending_answers`), including one that changes nothing on an agreed card:
agreeing to it again takes back a change to an answer the user had asked for. Adopting a
proposed revision is refused while the proposal changes an earlier agreement the person has
not answered — an answer, an acceptance example, or a preserved behavior reported in the
revision's `earlier_answer_reviews`, `earlier_example_reviews`, or
`earlier_preserved_reviews` — with a message naming how many still need a decision in
Needs you; answering each review (keep the agreed text, or accept the proposal's) clears it.

Confirmation saves the agreement at its exact revision and keeps the
finalized Story choices readable at that revision. If the person chooses
a different finalized option during Drop recovery, the new agreement gets
its own revision even when the evaluated design is unchanged. Agreeing
again to the same content with the same choices still in force keeps its
revision. Sending an agreed Studio design's own `request_revision` with its
saved earlier revisions keeps that Agreement even after an earlier request
changes. Choosing the original promise again in a new proposal after agreeing
to change or remove it creates a new authorization and a different revision.
A removal accepted for the original choice still applies in its saved design.
Proposals that rely on the new authorization review it separately. The owner
can add an eligible prefix of agreements to a build. Agreements left outside
the current target stay visible in the project workspace.

When Highbay can't verify the proposal's dependency changes, it refuses the
confirmation. The error says that Highbay didn't save the agreement and what
stopped it:

- A temporary read failure returns `unavailable` (HTTP 503).
- A missing project commit or dependency file returns `unprocessable` and names
  the commit.
- A saved comparison that is missing or doesn't match returns `unprocessable`.

The proposal shows what to do now. For example, restore the project commit it
names, then select **Try again**. When a later Agreement stops at an earlier
proposal, the notice links to that exact earlier proposal.

<a id="agreement-gate"></a>

**The agreement gate.** When the revision being confirmed has a saved
[design evaluation](#design-evaluation) of a system, `confirm_intent` first
checks that nothing blocks agreement, and refuses with `unprocessable` and
the first blocker's message otherwise. A `dependencies_unavailable` refusal
instead reports what stopped that attempt, as described above. The gate
applies to every `confirm_intent` on such a revision, whatever the caller saw.
[`get_studio_snapshot`](#get_studio_snapshot) reports the same verdict
for a proposal in `agreement.state`. The state is `ready`,
`skeptic_running`, or `blocked`.

| Blocker `kind` | When | Message starts |
| --- | --- | --- |
| `architecture_evidence` | The first proposal on an authorized Goa commit omits a required system, service, or connection from its authored drawings, or the comparison could not finish. | `Ask the Architect to show …`, `Ask the Architect to check …`, or `Highbay could not finish checking …` |
| `architecture_choice` | The proposal supplies the required views and its comparison found a gap in the original architecture or newly restricted imports in committed source. The owner must explicitly accept that evidence. | `Choose whether to include the architecture …` or `Review …` |
| `architecture_repair` | A drawing review holds the original proposal while the owner reviews the drawings or the Architect refreshes the feature on the newly authorized checkout. The active review links the other change. | `This feature is waiting …`, `The Architect needs to refresh …`, or `The checkout changed …` |
| `existing_program` | The proposal changes an existing program, but the request that chose it was set aside, revised, or started again on an unrelated branch. The proposal does not show that program's files until this is resolved. `target_key` is the change ID of the request that chose the program, when Highbay can name it. | `To change …`, `This request was started again on an unrelated branch. …`, `The request that chose …`, `This proposal changes …` or `Highbay could not check the existing program …` |
| `decision` | A Decision on a finished flow has no answer, or its answer is not settled: `draft`, `pending_architect`, `options_updated`, or `superseded`. An answer is settled when it is `confirmed`, or `superseded` by another Decision whose answer is settled; an answer superseded by an unrelated edit (`intervening_edit`) is not. | `decision "<key>" (<prompt>) has no recorded answer; choose an option before confirming Agreement`, or a message naming the answer's state, such as `decision "<key>" options changed since your answer was recorded; reconfirm your choice before confirming Agreement` |
| `review_note` | A `needs_decision` review note whose target did not change since the review has no settled Decision addressing it. | `Skeptic finding "<id>" (<title>) requires a decision before Agreement. Ask the Architect to link a Decision, then answer it.` |
| `evaluation_failed` | The design evaluation failed. | `system design evaluation failed: …` |
| `evaluation_not_run` | The draft has not been evaluated yet, or its evaluation is running. | `system design has not been evaluated yet; run refresh_story …` or `system design evaluation is currently running; wait for it to finish …` |
| `defect` | The proposal needs a passed recheck. If Highbay has assigned a recheck for this proposal, the Skeptic checks it. Otherwise the Architect repairs it in a revised proposal for the Skeptic. The proposal stays out of **Needs you** while any unanswered questions stay visible. | `The Skeptic needs to recheck "<title>" on this proposal before Agreement.` or `The Architect needs to fix "<title>" in a revised proposal. The Skeptic then rechecks it before Agreement.` |
| `diagnostic` | The evaluation reported a diagnostic other than `missing_service_doc`. An `unresolved_key` or `missing_c4_edge` on an unfinished flow does not block. | `system design still has unresolved diagnostic [<code>]: <message>; ask your Architect to resolve it and revise the change before confirming Agreement` |
| `missing_specification` | An affected service is missing its required specification or `@service` anchor, or the required overview is missing or empty. See the [design document policy](POLICIES.md#agreeing-to-a-design). | The diagnostic's own message, such as `service "intake" has no specification file at docs/design/intake.md` |
| `missing_flow_or_example` | The system declares no Goa service or has no finished flow. With a baseline, a proposal normally must change a service, a finished flow, or an example on a finished flow. A proposal that only refreshes the selected project source can reuse a finished flow. Affected services still need coverage as described below. | `at least one Goa service contract must be declared before confirming Agreement`, `at least one Studio Flow must reach a complete outcome before confirming Agreement`, or a message naming the service |
| `dependencies_unavailable` | Highbay cannot read the dependency comparison for the exact revision. The current Studio snapshot identifies the available [recovery action](#request_proposal_refresh). | `Highbay couldn’t read …` or `Highbay couldn’t verify …` |
| `skeptic_running` | The proposal owes an independent review. The review appears on its own or alongside `architecture_choice`. | `The current proposal still needs a Skeptic review.` |

When only the written specification for a service changes, an existing
finished flow that exercises the service supplies coverage. Highbay reruns
the agreed checks and tests. A change to the evaluated service contract,
its calls, or its Goa design source needs a new or updated finished flow or
flow example exercising that service.

When the proposal shows `architecture_choice`, send `"keep_architecture": {}`
to accept its reviewed architecture and inherited findings. Highbay checks the
exact proposal revision and its authorized module before saving the choice.
Changed view coverage or findings give a proposal that offers the choice a new
`request_revision`, even when the proposal uses the same repository commit.
An agreement to the same reviewed revision remains available after Abandon
on the proposal's checkout.

When `proposal_architecture.separate_repair` is `available`, the owner calls
`start_architecture_repair` with its `repair_change_id`, the proposal's
`request_revision`, and its `expected_commit`. Highbay returns the drawing
review's `change_id` and holds Agreement on the original proposal. The
`prerequisites` array lists any files Highbay adds for verification. An
`import_inventory` supplies the starting design's service package and command
locations. `test_suite` adds the initial Highbay test module for the Tester
to prepare. The merge comparison includes these files. The Build uses the
committed runtime code and updates drawing outputs that Highbay owns.
An interrupted Start retains the same review ID. `needs_finished_flow`,
`starting_checkout_changed`, and `blocked` explain why the review cannot start.

For an unlanded review, `waiting` and `checkout_changed` report whether the
owner must set the review aside before calling `abandon_architecture_repair`.
On the starting checkout, Abandon returns to the original proposal's
architecture choice. `merge_pending` links the review whose merge needs to
finish. `landing_unavailable` lets the owner refresh an unreadable status.

For `ready_to_continue`, `external_merge`, and `new_checkout`, the owner
passes the proposal revision, linked review, `branch`, `commit`, and
`continuation_version` to `continue_after_architecture_repair`. The checked
commit may be newer than the reviewed `landed_commit`. An observed Git
integration uses `external_merge` when the checkout contains that result.
`new_checkout` asks for a fresh proposal on the current checkout after a
review that landed elsewhere or was abandoned. `checkout_required` asks the
owner to check out a local branch before continuing. Highbay checks the
selected scope again before accepting the new proposal. If it moves, the
owner chooses the action for the new checkout. The selected scope and version
appear in `revising_feature` once saved. If its `notice` offers delivery or
retry, call `send_brief_to_architect` for the original feature.

`get_brief` returns `repair_drawings` to the Architect and Skeptic while the
drawing review is active. Its proposal identifies the exact saved comparison.
Use that revision with `read_design_detail` to open an item or continue the
`architecture_repair_gaps` collection. Abandoning the drawing review or continuing the
original request closes its evidence references.
The Architect's brief also includes `draft_folder` while the review is
editable. The folder starts with the accepted commit's design and keeps edits
across server restarts. The feature's ordinary draft stays available. Use
[`refresh_drawing_review`](#refresh_drawing_review) to evaluate the drawings and
pass its operation to `propose_change` or `revise_change`. Design updates that
need evaluation use the assigned source and `refresh_design_update`.

The baseline is the agreed revision's evaluation when adopting a proposal, and
the project commit's evaluation captured by `propose_change` when confirming a
waiting card; refining an agreed card has none. When confirming a waiting card
or adopting a proposal, any card, a system's or not, is also refused while
the Architect's latest evaluation for its draft is running or failed.

Highbay starts an independent review of a complete proposal. The person can
continue reading and requesting edits. A saved change to the design, its
requirements, comparison baseline, or effective Decision choices needs a new
review. An adjacent summary edit or a proven link to an existing finding can
reuse the current review when the reviewed inputs are unchanged.

**Agree without the Skeptic’s review** sets `waive_skeptic: true` and sends the proposal's
`agreement.review_id` as `waive_review_id`. Highbay refuses a review ID sent
without an explicit waiver. Omit both fields for ordinary Agreement.
When the proposal shows `architecture_choice` and an assigned review is the
only other condition, Studio includes `agreement.review_id` and the state
stays `blocked`. To accept the architecture and waive the review together,
send `keep_architecture: {}` with both waiver fields in one confirmation.
Highbay records
`skeptic_status: waived_while_running` for that occurrence, even if the Skeptic
could not start. If another blocker remains, the call returns that blocker's
message. If the review already finished, confirm normally. The associated build
verdict reports the waiver, whether the Skeptic has reported, and any late
observations. The Architect can address late findings in the next proposal.

When Highbay can read an existing project's saved records after an update, it
starts a new review for a waiting proposal whose earlier records cannot
establish coverage of its current design; readable existing Agreements and
their findings remain available.

If Highbay knows the Skeptic could not start or stopped before submitting, the owner can [retry the proposal’s review](#retry_design_review).

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | No card has this `change_id`. |
| `conflict` (`409`) | A stale `request_revision`, choices or removals that differ from what agreeing would now save or end, a changed earlier request, a waiver for a different `review_id`, or an attempt to refine the agreed revision while a proposal waits. |
| `unprocessable` (`422`) | The [agreement gate](#agreement-gate) is not met (the first blocker's message); `waive_skeptic` when the proposal has no review still owed, including designs outside Studio; or one message naming every missing answer, every answer that is not an option or differs from `draft_option`, and every unknown question `id`. A complete Studio proposal still owes its review when its Skeptic did not start. |

#### `decline_revision`

`POST /changes/decline`. **Input:** `change_id`, `request_revision` (the
proposed revision's, 64 lowercase hex characters). **Output:**
`ChangeCard`.

The user's **Decline it**. The proposed revision is removed; the agreed revision
stays exactly as saved. Unfinished Design updates based on newer proposals stop,
and History keeps what the person submitted. Change requests and updates based on
the agreed design stay open. [Design history](#design-history) gives the full
rule.

| Refusal | When |
| --- | --- |
| `400` | `change_id` is empty or `request_revision` is malformed. |
| `not_found` (`404`) | No card has this `change_id`. |
| `conflict` (`409`) | No proposed revision waits, or `request_revision` is not the waiting one. |

<a id="the-studio"></a>

### Evaluated designs

These operations read a system's evaluated design and record what the user
and the Skeptic decide about it. They apply to Change Cards whose saved
[design evaluation](#design-evaluation) is a system's.

#### `get_studio_snapshot`

Pass optional `change_id` and `request_revision` to either
`GET /studio/snapshot` or the MCP tool `get_studio_snapshot`.
HTTP returns the full `StudioSnapshot` for the browser. MCP returns a
`DesignOverview` that names the exact revision, its review status and
Agreement verdict, and the first references to the evidence. The Architect,
Skeptic, and Builders open the relevant evidence with
[`read_design_detail`](#read_design_detail).
Use the generated HTTP client from the running Highbay version for this
response. If Highbay changed versions while a tab was open and the page can't
open a design or check an unsent answer, choose **Reload** to load the matching
page. An older page may still offer **Retry** and report that the server's
answer does not match its declared result. **Reload** opens the same design
with the updated page and offers to recover unsent text.
If evaluation of the checked-out commit times out, the method returns
`unavailable` (`503`) and the browser offers **Retry**.

| Input | Subject (`subject_kind`) |
| --- | --- |
| No `change_id` | `repository_head` is the design in the project's current commit (`head_commit`). Highbay evaluates it when the commit holds Go design files with `go.mod` and `go.sum`. Until a change lands on the project, Highbay runs that design only on a commit the person started a request or a migration on; until then the source files and documents stay readable and `refresh_state` is `awaiting_start`. After that Start, reads evaluate the design even while the commit's checks run, fail or are stopped; drafting new work still waits for the checks. `head_verified` is `true` when the latest verification run of one of the owner's changes passed at that commit or an approval names it. |
| `change_id` | The latest revision: `proposal` while the card waits for agreement or a proposed revision waits beside it, `confirmed` otherwise. |
| `change_id` and `request_revision` | The named revision. The card's current revision is `confirmed` once agreed and `proposal` before. A waiting draft is `proposal`. The `early_agreement_review.proposal_revision` returns the accepted design as `confirmed`, using the proposal ID the Skeptic needs to report. |

##### MCP overview

| Field | Meaning |
| --- | --- |
| Subject identity (`subject_kind`, `head_commit`, and the card's `change_id`/`request_revision`) | Which exact design this overview describes, as selected by the input table above. |
| `refresh_state` | The evaluation's state: `none`, `running`, `succeeded`, `succeeded_with_diagnostics`, `failed`, or `awaiting_start` when `repository_head` waits for the person's Start on its commit. For the Architect's current draft proposal, a running or failed `refresh_story` replaces the saved outcome. |
| `stale` | `true` when the draft's latest evaluation failed and the overview shows the last design that evaluated. |
| `skeptic_status` | The saved review status for this revision. `running` records that the Skeptic started. The status is `did_not_run` for `repository_head`. |
| `review_recovery` | The current proposal’s recovery action. `action.kind: retry` includes its exact `review_id`. `action.kind: reconnect` means Highbay observed that the current Skeptic session is not connected to Project channel. Overview offers **Open Skeptic terminal** when Highbay manages a live Skeptic terminal, directs user-started sessions to the original terminal, or refers to an existing Skeptic session when no terminal is attached, asking it to join Project channel and check for a design review. |
| `agreement_state` | The [agreement gate](#agreement-gate)'s verdict for the current proposal. Values are `ready`, `skeptic_running`, or `blocked`. |
| `compared_with` | The baseline for the change list. Values are `none`, `base_commit`, or `confirmed_revision`. |
| `head_verified` | `true` when the latest verification run of one of the owner's changes passed at `head_commit` or an approval names it. |
| `base_commit` | The commit the subject is compared with. |
| `sections` | How many entries each design section holds, so the reader can choose what to open next with [`read_design_detail`](#read_design_detail). |
| `evidence` | The first review references. Each Flow reference reports its declared `example_count` and whether Story test generation includes it (`included`), excludes it as `unfinished`, cannot generate the plan (`generation_blocked`), or produces no scenario for it (`not_generated`). Open `verification_plan` to see exact scenario and Example keys. |

The Architect receives the overview when `propose_change` or `revise_change`
opens the saved design. For `card_only`, use `design.value.get_studio_snapshot`.
To reopen it later, pass the change ID and the revision from `get_change`.
Use `card.proposed_revision.request_revision` for a waiting proposal and
`card.request_revision` for the revision in force. Open the
`agreement_blockers` catalog with [`read_design_detail`](#read_design_detail)
to see which required specifications are missing from that revision.

##### HTTP snapshot

`GET /studio/snapshot` serves the browser's Agreement blockers, layout,
source files, and step-through data.

| Field | Meaning |
| --- | --- |
| `refresh_state` | The evaluation's state: `none`, `running`, `succeeded`, `succeeded_with_diagnostics`, `failed`, or `awaiting_start` when `repository_head` waits for the person's Start on its commit. For the Architect's current draft proposal, a running or failed `refresh_story` replaces the saved outcome. |
| `stale` | `true` when the draft's latest evaluation failed and the snapshot shows the last design that evaluated. A `compile_error` diagnostic then carries the failure. |
| `diagnostics` | The evaluation's [diagnostics](#design-evaluation) (`code`, `file?`, `line?`, `flow_key?`, `target_key?`, `message`). A proposal shows specification requirements for its own scope. |
| `areas`, `flows`, `decisions` | The Story's Areas, causal flows, examples, and Decisions. Both trunk and branch steps include their declared `assumptions` in order. Each finalized Decision option can declare a `commitment` and separate structural `deltas`. |
| `decisions[].assessment` | Whether a Decision is open, answered on this change, settled on an agreed predecessor, changed from the authorized commitment, or still needs an answer on an earlier change. A renamed option retains authorization when its exact commitment matches. |
| `decision_removals` | The exact earlier choices left out of the draft that still need a response. |
| `decision_answers` | The user's answers to Decisions on this revision (see [`answer_decisions`](#answer_decisions)). |
| `skeptic_status`, `skeptic_findings` | The Skeptic's review of this revision; always `did_not_run` and empty for `repository_head`. |
| `agreement` | Present only for a `proposal`. It lists the [agreement gate](#agreement-gate) state and blockers and the proposal's `review`. The review gives the earlier revisions, brief answers and examples along with `choices` the agreement would save and `removals` it would make. A choice includes its promise when the agreement authorizes one. A removal includes its previous answer, promise and revision. A declined removal or a choice made again since is absent. Send the reviewed values to [`confirm_intent`](#confirm_intent). |
| `dependency_changes` | For the project owner reading the current proposal, `compared` names the root Go manifests changed by the proposal. An empty list means the comparison found no changes. `unavailable` gives the recovery for a comparison Highbay could not verify. Its `can_retry` field says whether the owner can retry on the same proposal after any restoration the reason names. |
| `based_on`, `agreed_predecessors` | The earlier requests this design was made on, at the exact revisions Highbay recorded with it, in design order. `agreed_predecessors` lists the leading ones whose current agreement keeps the commitments of the recorded revision. It stops at the first earlier request without such an agreement. |
| `trace_ticks` | The step-through moments of each flow, branch and example: the steps that fire together, with the container, relationships, contract and example value each one uses. |
| `service_contracts` | Per service: transports, Areas, owned state, methods, agents and agent tools, Pulse events and jobs, the client packages it uses, and its `docs/design/<svc>.md`. |
| `new_service_code` | The implementation and command locations a proposal reserves for new source. An adopted command also has an `adopted_command_file_count` for its eligible committed files. |
| `pulse_streams`, `pulse_pools` | The declared Pulse streams and worker pools. |
| `model_json`, `layout_json` | The evaluated C4 model with this revision's views, and the arrangement Highbay saved with an agreement or the current arrangement on an editable view. See [`save_diagram_layout`](#save_diagram_layout). |
| `layout_digest`, `view_layout_digests` | On the current design with a commit: the version of `diagram/layout.json` these diagrams were drawn from, and a digest of each arrangement saved in it, by view key. A view without a saved arrangement is not listed. [`save_current_design_layout`](#save_current_design_layout) takes the first. The page compares the second to tell whether one diagram changed. |
| `system_context_views`, `landscape_views`, `services_views` | Separate arrays of authored Context, Landscape, and Container views in Model order, with each view's exact key and optional authored title. Landscape views are listed when they show a software system with a service container. Each array is empty when no view qualifies. |
| `proposal_view_key` | The Model viewer key for the part of the model reached by this proposal, when known. |
| `proposal_architecture` | For the owner reviewing the first proposal on an authorized Goa commit, the original and proposed coverage from drawn elements and directed connections across the authored views of each owning system. Includes the relevant proposed view keys and the result of comparing the committed imports. `inherited_imports` reports `checked` with an occurrence count or `unavailable` when the comparison could not finish. |
| `flows[].diagram_view_key` | The Model view for the flow's trunk. Branches carry their own view keys. An example that names steps in one branch carries that branch's label and view key when available. |
| `design_docs` | The Markdown files under `docs/design/` with their contents and `@symbol` references, and, read-only, the design's Go source. |
| `embedded_design_changes` | Added, changed, and removed files matched by the design's Go embed directives. Shows paths, byte sizes, and complete short text previews where they fit. Includes a count of changed files beyond the response budget. |
| `repository_documents` | For a committed repository design, the paths of regular Markdown files at the top of the project folder and under its `docs/`, excluding `docs/design/`. A failed scan reports `unavailable`. Read a file through [`get_repository_document`](#get_repository_document). |
| `repository_document_commit` | For the owner reading a saved design, the repository commit that supplied its linked references, when available. Use it as `expected_commit` through [`get_revision_repository_document`](#get_revision_repository_document). |

Every `based_on` request includes the `state` its Change Card shows when
Highbay reads the snapshot.

| `state.kind` | Meaning |
| --- | --- |
| `agreed` | The request's current agreement keeps the commitments of the recorded revision. `agreed_revision` names that agreement, which can be a later revision than the recorded one. |
| `proposal` | The request's latest revision is the recorded one and still waits for agreement. Its `summary` and `review` identify what to show and submit when the person agrees to this request as part of a group. |
| `revised` | The request's latest design is a different revision, so this design needs an update. |
| `unavailable` | The caller cannot read the request. Highbay says nothing more about it. |

For example, a design that recorded `chg-pickup` at `r1`, after the person
agreed to it unchanged as `r2`, lists
`{"change_id":"chg-pickup","request_revision":"r1","state":{"kind":"agreed","agreed_revision":"r2"}}`.

The browser offers Agree only when every request after `agreed_predecessors`
is a `proposal` ready for agreement, and then agrees those proposals in design
order before this one. When an `agreed` request follows a `proposal`, as in
`[proposal, agreed]`, the person first agrees to the `proposal` on its own.
The next snapshot lists both in `agreed_predecessors`. Until then, the browser
links the `agreed` request to its `agreed_revision`, even while a newer
proposal waits beside it.

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | No card has this `change_id`. |
| `forbidden` (`403`) | The card belongs to another owner. |
| `conflict` (`409`) | `request_revision` does not identify a saved design for the change. |
| `unprocessable` (`422`) | `request_revision` was supplied without `change_id`. |

#### `read_design_detail`

Pass `target` and `selection` to the MCP tool `read_design_detail`. The
tool returns one page as `detail`. It reads a specific part of the design
identified by [`get_studio_snapshot`](#get_studio_snapshot) or
[`preview_architecture`](#preview_architecture).

The target can be a saved revision
`{"type":"revision","value":{"change_id":"...","request_revision":"..."}}`
or the committed design `{"type":"head_commit","value":"<commit>"}`.
If the overview or a catalog already lists the item you need, open it directly
with the `kind` and `reference` from that row.

- A **catalog** selection is `{"type":"catalog","value":{"kind":"...","scope":"...","cursor":"..."}}`
  (`scope` and `cursor` optional). `scope` is the exact service, Flow, or
  container key the entries belong to. Omit it to list that kind across
  the design. Without a cursor, the catalog starts at the first matching entry,
  which may already appear in the overview. The reply carries `detail` as
  `{"type":"catalog","value":{...}}`, listing that kind's entries within
  the scope, with `next_cursor` when more remain.
- An **item** selection is `{"type":"item","value":{"kind":"...","reference":"...","cursor":"..."}}`
  (`cursor` optional). The reply carries `detail` as
  `{"type":"item","value":{...}}`, with `format`, `text`, and
  `total_bytes`, plus `next_cursor` when more remains. Each page carries
  up to 16 KiB before transport encoding. Concatenate the `text` pages to
  read the JSON record. It contains the full `key`, the owning `scope`
  when applicable, and the exact `value`. For a Markdown or Go file,
  `key` is the file path and `value` is the authored text. A long key or
  scope may be absent from the catalog row when the row has room for the reference only.

Pass `next_cursor` unchanged with the same target and selection. If repository
HEAD moved, call [`get_studio_snapshot`](#get_studio_snapshot)
again to open the new commit. If a saved revision is no longer available,
call it with `change_id` alone for the latest revision. If an item reference
fails, reopen its catalog and take both values from the same row. Restart an
item or catalog read without a cursor if its continuation no longer matches.

| Refusal | When |
| --- | --- |
| `conflict` (`409`) | The target changed, or the reference or cursor does not match the selected evidence. |
| `not_found` (`404`) | No card has the target's `change_id`. |
| `unprocessable` (`422`) | The reference, selection, or cursor is invalid. |
| `unavailable` (`503`) | Evaluation of the committed design times out. |

#### `get_studio_source_index`

`POST /studio/source-index`, the user only. Pass `target` to select either an
exact saved Change Card revision (`{"type":"revision","value":{"change_id":"...","request_revision":"..."}}`)
or the committed repository design already open in the workspace
(`{"type":"head_commit","value":"..."}`).

Highbay reads the authored Go files of that exact design and returns read-only
navigation facts: `symbols` (package-level declarations and methods in physical
source order), `references` (identifier uses linked to their declaration in the
same design), `services` (recognized Goa service and method calls), and `types`
(recognized Goa named type and result declarations).

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | No card has the requested `change_id`. |
| `conflict` (`409`) | The saved revision is unavailable or repository `HEAD` has moved. |

#### `get_repository_document`

The browser sends `GET /studio/repository-document` with `commit` from Current
design and a `path` relative to the project folder from `repository_documents`.
Highbay reads the committed regular file and returns its `markdown`.

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | The path is outside Repository docs or the commit has no regular Markdown file there. |
| `conflict` (`409`) | Repository `HEAD` moved. Refresh Current design and select the document again. |
| `unprocessable` (`422`) | The file exceeds the 1 MiB read limit or is not UTF-8 text. |

#### `get_revision_repository_document`

The browser sends `GET /changes/{change_id}/studio/repository-document` with the
displayed `request_revision`, `expected_commit` from the saved design, and the
linked `path` relative to the project folder. Highbay selects the owned
revision's repository baseline and checks that it matches `expected_commit`.
It reads one eligible regular Markdown file and returns its `markdown` using
the same path and size rules as [`get_repository_document`](#get_repository_document).

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | The request, its committed repository baseline, or the eligible regular Markdown file is unavailable. |
| `conflict` (`409`) | The revision is unavailable or its document baseline changed. Reopen the saved design to read its references. |
| `unprocessable` (`422`) | The file exceeds the 1 MiB read limit or is not UTF-8 text. |

#### `list_proposal_command_files`

The project owner sends `GET /changes/{change_id}/revisions/{request_revision}/command-files`
with a `service_key` from the current proposal's service placements. Highbay
returns the selected service's inspected `commit` and a page of eligible
regular files in `paths`. Use `next_cursor`, when present, as `cursor` with
the same service and proposal revision to read the next page.

#### `get_proposal_command_file`

The project owner sends `GET /changes/{change_id}/revisions/{request_revision}/command-file`
with the same `service_key` and a `path` from that service's list. Highbay
returns `commit`, `path`, and the exact
UTF-8 `content`, or an omission reason for a binary file or a file over 1 MiB.
The file read refuses paths outside the command's scope. Both reads refuse a
superseded proposal, an earlier selection that is no longer part of the active
design, or a different repository module. Working-tree edits do not change the
result.

#### `get_proposal_dependency_file`

The project owner sends
`GET /changes/{change_id}/revisions/{request_revision}/dependency-file`
with a `file` listed in the current design revision's `dependency_changes`.
Highbay returns the project's committed version, the proposed version and
their patch. An unchanged file returns `not_found`. A superseded proposal
returns `conflict`. When the comparison is unavailable, the current Studio
snapshot supplies an owner recovery action when one is available.

#### `request_proposal_refresh`

The current Studio snapshot can guide the project owner when a comparison
cannot be read, an earlier request was revised, or a new Build cannot use the
checked-out project source.
`dependency_changes.unavailable.can_retry` allows rereading the same
revision. `restore_proposal_source`
explains which checkout, program choice, or earlier design the request needs.
When it supplies `related_revision`, Studio links to that exact earlier design.
`request_updated_proposal`
supplies the `source` to send with the current `request_revision`, the owner's
`instructions` (an empty string is allowed), and an `idempotency_key` to
`POST /changes/{change_id}/proposal-refreshes`. The source contains a
`project_commit` and the exact added or replacement `earlier_revisions` in
design order. An empty list keeps the earlier revisions the proposal already
used. An added revision is a prerequisite the replacement design already uses.
Highbay refuses a stale proposal or earlier revision, a different project
commit, or uncommitted changes to inputs it would use. An exact retry and
simultaneous requests with the same source and instructions return the same
unfinished Design update. Highbay checks the saved program
choices against the selected commit before offering a refresh or saving the
request. The old proposal's Agreement still checks its own commit. If the
owner restarts the request with the same program on another branch before
setup ends, that branch can supply a replacement while the old proposal
remains blocked. If the saved proposal’s dependency files are unavailable
because their Git objects are missing, Highbay refuses a new update with
`unprocessable`. The Architect can still revise the request from the draft.

The Architect takes the update with `take_design_update`, evaluates the
assigned source with `refresh_design_update`, and sends the succeeded
operation to `revise_change`. The owner then reviews the resulting proposal
and can agree to it. If the saved files disappear after the request is
accepted, `take_design_update` records `needs_attention` with a
`cannot_apply` reason. The original instructions remain in History and the
owner can withdraw that exact update. An earlier Agreement stays readable. Its finished Flow
evidence remains valid when the new proposal preserves the agreed request,
earlier commitments, authored design, test scenarios, and evaluated behavior.
Any Skeptic review or waiver applies to the new proposal's review ID.

#### Review overlapping files in a Design update

When a proposal refresh, saved document edit, or undo overlaps the current
proposal, History lists all affected files for the exact proposal revision.
For a refresh, Highbay applies the selected project changes and then the
selected earlier designs in their recorded order before showing the review.
Each path appears once, with the final file the Architect will receive.
Highbay compares the authored text of design documents. Its generated
verification sections stay in the starting file when the document is kept.
Adding a verification section alone does not create an overlap.
The project owner opens one listed path with
`GET /changes/{change_id}/design-updates/{update_id}/conflict-file` and supplies
the review's `request_revision` and `path`. Highbay returns the file in the
current proposal, the exact starting file, and the patch between them. A deleted
file is absent. An empty file has present text of zero bytes.
The review also identifies paths where both sides added a file and the
starting result replaces the current file in full.

Each file's `sources` list names the changes in application order. Earlier
request numbers follow the order shown before requesting the refresh. To see
what one source changed, pass its `before` or `after` selector to
`GET /changes/{change_id}/design-updates/{update_id}/conflict-text`. Supply the
same revision and path. Use `current` or `starting_result` to read a version
of the final comparison that does not fit inline. Follow `next_cursor` with
the same selection until there are no more pages.

The owner sends `proceed` or `stop` with the same `request_revision` to
`POST /changes/{change_id}/design-updates/{update_id}/resolve`. Proceed uses
the reviewed files to start the Architect's work. Stop ends the update and
keeps the current proposal. A replaced review or repeated decision returns
`conflict`. History offers Stop when Highbay cannot read a file as text, a
newer proposal or earlier request overtakes the review, or the overlap changes
before the Architect takes the update. Stop keeps the current proposal and the
saved edit or instructions in History. If Highbay reports unreadable bytes,
resolve them before requesting the change again.

#### `list_proposal_import_files`

The project owner sends `GET /changes/{change_id}/studio/proposal-imports/files`
with the active `request_revision` and `expected_commit` from the snapshot's
`repository_document_commit`. Highbay returns up to 15 affected paths with
their finding categories, the page `offset`, and the `total` number of affected
files. Use `offset` to read further pages.

#### `get_proposal_import_file`

The project owner sends `GET /changes/{change_id}/studio/proposal-imports/file`
with the same revision and commit and a `path` from the list. Highbay returns
the findings for that path and the committed source with the physical import
line numbers, or the reason it could not show the source inline. Both reads
refuse a superseded proposal or a changed repository scope. The file read
requires a path named in the saved findings and an available checked folder.

#### `export_agreed_design_view`

The project owner sends `POST /studio/diagram/export` with the `change_id`,
the agreed `request_revision`, a `view_key` from its snapshot, and
`presentation` set to `spatial` or `sequence`. Highbay returns the standalone
document in `svg`. Spatial exports use the saved arrangement. Sequence
exports require a flow or branch view.

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | No card has this `change_id`. |
| `conflict` (`409`) | The revision does not identify an agreed design. |
| `unprocessable` (`422`) | The requested view or presentation is unavailable on the agreement. |
| `unavailable` (`503`) | The renderer could not complete the picture. Chrome or Chromium must be available to the server. The design source can still be opened. |

#### `answer_decisions`

`POST /changes/{change_id}/decisions/answers`, the user only. Pass the
`change_id`, the `request_revision` on screen, and one or more entries in
`answers`. Each entry pairs a distinct `decision_key` with an `answer`.
Highbay checks every entry against that revision before saving the answers
together and notifying the Architect when work is needed.

- `{"type":"selected_option","value":"Require approval"}` selects the option
  with that exact label on the revision and authorizes its declared commitment.
- `{"type":"custom_answer","value":"Only the requester can approve"}` saves the
  person's words for the Architect. The Architect can prepare a finalized
  option for the person to confirm.
- `{"type":"resolve_removal","value":{"action":"remove"}}` accepts the removal
  of an earlier choice shown in `decision_removals`. Use `"keep"` to ask the
  Architect to restore the exact earlier commitment. Highbay puts either
  response in the Design update queue and checks the resulting draft before
  recording the update.

The operation returns one receipt per submitted decision, in submission
order. A `recorded` receipt contains the saved answer when the proposal already
implements it. A `queued` receipt names the exact Design update to follow in
`get_change`. New choices join the last pending answer update on the revision.
An intervening document edit or restore keeps its place. A reply to a Decision
blocking an assigned edit resumes that edit and returns its update ID. Highbay
verifies an authorized option's structural changes before Agreement. When a
new proposal asks the person to revisit a choice, selecting an option already
implemented in that proposal records a fresh confirmation. Selecting an
option that still requires structural changes queues a Design update for the
Architect.

If an answer is already waiting, submitting the same choice on the same
revision returns its receipt. To replace it, open the saved answer and use
`change_design_answer`. An answer about a different Decision can still join
the pending update. To follow up after the Architect takes an answer, submit
the new choice on the current revision.

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | No card or evaluated Decision has the given identifiers. |
| `forbidden` (`403`) | The card belongs to another owner. |
| `answer_changed` (`409`) | The Decision has a saved choice waiting for the Architect or for review after a decline. No answers in the submission are saved. The response gives its `update_id`, `decision_key`, and `current_answer`. |
| `conflict` (`409`) | `request_revision` no longer identifies the current design, or the Decision still needs an answer in an earlier change. |
| `unprocessable` (`422`) | A Decision key is repeated, the label selects no option, or a finalized option has no declared commitment. |

#### `change_design_answer`

`POST /changes/{change_id}/design-updates/{update_id}/answer`, the user only.
Pass the revision on screen, the `previous_answer` shown in the receipt, and
an `answer` naming the Decision and its replacement. The previous answer
includes the revision on which that choice was saved and the exact option,
words or response. Highbay compares that choice as it writes. It returns the
same update ID and keeps the replacement in the answer's original position.
Repeating an identical accepted replacement on the current proposal returns
the saved update. A change to another Decision leaves this choice editable.

After a decline, the update returns to the Architect once the person has
reviewed each choice that still needs review. A correction to an answer the
Architect reported as blocked makes the update available again.

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | The card, update, or decision was not found in the addressed record. |
| `forbidden` (`403`) | The card belongs to another owner. |
| `answer_changed` (`409`) | A different choice has been saved for this Decision. The response gives its `update_id`, `decision_key`, and `current_answer` so the person can review it before trying again. |
| `answer_update_started` (`409`) | The Architect is applying the update or has applied it. The person can submit a new answer to the current proposal. |
| `conflict` (`409`) | The proposal changed, the update ended, or it is waiting for a question or a document conflict to be resolved. |
| `unprocessable` (`422`) | The replacement option or custom answer is invalid for this proposal. |

#### Design history

The owner's `get_change` result includes the saved edits in acceptance order
with their current outcomes. A browser save names the exact revision or
accepted update whose words it edited. Retrying the same save returns the
original update. An outside editor copy keeps its own base, even if the person
opens a fresh copy after accepting newer words.

Highbay announces the first pending update on each change. Taking it keeps
the same work owed until the Architect applies it or asks the person for
input. When the person resolves an update that waits for them, Highbay
announces the work again.

Declining a proposal settles every unfinished update, including one the
Architect is applying. For an edit, restore, undo, project refresh or answer to
a removal question, the version it started from decides the outcome:

| The update started from | Outcome |
| --- | --- |
| A version saved after the agreed design | It ends. History shows **Cancelled**, or **Withdrawn** for a proposal refresh, and keeps what the person submitted. |
| The agreed design or an earlier version | It stays open. If the Architect was applying it, or it waited for the person because of the proposal, it returns to the Architect, who starts again from the agreed design. |

For example, an edit made on the proposal's notes ends, and so does one made on
a proposal declined earlier. An edit sent from a browser tab that still shows
the agreed notes stays open. An edit of earlier unapplied words starts where
those words started. An undo, or an edit of applied words, belongs to the
proposal that the earlier update changed. It stays open when the person agreed to
that proposal. Version IDs identify content. If a
design from before the agreement is proposed again and declined, an edit that
names its ID ends as if it were made on the later proposal. The person finds the
words in History and can submit them again.

A question, problem or overlap review about the agreed design keeps waiting for
the person. A reply given on a proposal moves to its own History entry as
**Cancelled**. Responses to earlier Change Card answers, examples and preserved
behaviors end with the proposal. Change requests stay open. One the Architect is
applying returns to the Architect when its subject still exists. Otherwise it
waits for the person.

An answer saved on any version of a declined proposal does not settle a later
one. The next proposal asks that question again, even when it repeats the
declined content. If the person let the declined proposal drop a choice from the
agreed design, that permission ends too. A later proposal that leaves the choice
out asks about it again. Answers and removals accepted before the agreement still
count.

When the person agrees to or declines a proposal, Highbay records the Decisions
behind each of its versions. `get_studio_snapshot` reads that record, so nothing
this change proposes afterwards changes the answers an agreement or a declined
version shows from it. Each version shows answers and removals from the versions
before it and nothing from later ones. A saved Agreement reads the exact earlier
revisions the owner agreed to use. A declined draft based on a still-waiting
version can read that earlier request's current Agreement if its design matches.

A version ID identifies content, so a later proposal can repeat one. The ID then
shows the latest version saved with that content. An agreement has its own ID,
which repeating a draft never changes.

Agreeing twice to the same design with the same answers and authorizations
gives the same ID. If the person's answers differ, the new agreement gets
its own ID. For example, they may have dropped a choice made in an earlier
request. On a Flow that is not finished, they may have typed "Send it on
Friday" where they first typed "Send it on Monday". The first agreement
keeps those answers.

Each applied update reports the person's decision in `proposal_outcome`:

| `proposal_outcome` | Meaning |
| --- | --- |
| `waiting` | The person has neither agreed to nor declined the proposal. |
| `agreed` | The person agreed. The update counts toward the agreed design. |
| `declined` | The person declined. The version it produced stays readable, and its answers and removals no longer count. |

Highbay saves `agreed` or `declined` once. A later proposal with the same content
has its own updates and does not change earlier ones.

Declining a proposal also ends any answer update containing only choices made
on that proposal. History keeps the saved words. For a mixed update, answers
to Decisions absent from the kept design appear in History as **Not applied**.
Other answers stay on the original receipt. Highbay names the choices to
review on the kept design and saves each correction in place. Once that review
is complete, the Architect receives the update. Answers already given on that
design can proceed without another correction. The
[team reminder rules](#team-supervision) apply before and after the Architect
takes the update.

The Architect calls `take_design_update` and receives the prepared source,
accepted input and the exact assignment: the update's `update_id`, the
revision to prepare against, and `apply_with`, the publishing follow-up
Highbay derives from the update and its proposal. `revise_change` publishes
directly. `refresh_design_update_then_revise_change` evaluates the
assignment's own folder with `refresh_design_update`. Pass that succeeded
`op_id` to `revise_change` for the same change, update and revision. A direct
Change Card update keeps any saved design. When the Architect applies an earlier
answer alongside the first Story design, include the succeeded draft evaluation.
When the person keeps an earlier Change Card answer that a Story proposal
dropped, the Architect evaluates the design and names the implemented option
using a `carry` question edit.
Design shows the earlier answer beside the Story commitment. Agreement
authorizes that commitment. The Architect calls `revise_change` with the
assignment's `update_id` as `design_update_id`. When an existing Decision or a constraint
blocks the edit, `report_design_update_attention` keeps that update at the
head of the queue until the person responds or cancels it, storing the
decision's `question_id` and plain-English `prompt` (or the constraint's
`reason`) on the saved update row.

For an approved overlap review, `resolved_conflicts` in the assignment's
`accepted_input_path` file lists the affected paths and their source selectors.
The assigned Architect passes the change,
update, revision and listed path to `read_assigned_overlap_input`. Use
`current` to read the original proposal or pass a listed `before` or `after`
selector to read one source. Continue with the same file and selector. The
tool returns exact text or absence, and refuses the read once the assignment
ends or changes.

If the person picked an exploratory option and the evaluated design still
offers that same exploratory choice, `revise_change` identifies the choices
the Architect must finalize before publishing the answers. The draft files
and the assignment stay available for the Architect to finish the work. A
separate document edit can still publish through its own Design update.

An owner can use `submit_design_change_request` to ask the Architect to change
the scope, a flow, a step, or an example in an exact saved proposal. The
request holds Agreement while it is pending or the Architect is applying it.
History keeps the original subject name and links it to the exact version
the owner reviewed. Withdraw the request there to release its hold. After a
proposal includes the request, a separate link opens the resulting version.

For that assignment, `take_design_update` returns
`refresh_design_update_then_revise_change`. The Architect edits the returned
source folder and calls `refresh_design_update` with the assignment's
`change_id`, `update_id`, and `request_revision`. When evaluation succeeds,
the Architect passes its operation ID as `story_refresh_op_id` and the assigned
update ID as `design_update_id` to `revise_change`. A withdrawn or replaced
assignment can no longer save a proposal. If the evaluated source is
unchanged, the request still holds Agreement. The Architect edits the
assigned folder and evaluates it again, or reports `cannot_apply` so the
owner can decide whether to withdraw the request. After an evaluated update
to the ordinary draft's design, `update_draft` and `refresh_story` bring in
the saved edits and preserve other work. If a draft file has conflicting
edits, `refresh_story` asks the Architect to correct them through
`update_draft`. Proposal refreshes on a selected project commit and separate
drawing reviews keep their own source.

`restore_design_revision` queues an earlier evaluated design using the
`base_revision` the owner reviewed. If a newer proposal exists when the
Architect takes the restore, Highbay holds it in `needs_attention` with a
`cannot_apply` reason before preparing any files. The owner can cancel the
held restore and request it again against the newer revision.

#### `get_skeptic_assignment`

`GET /assignments/skeptic` or the MCP tool of the same name. **Input:** none.
Highbay derives the Skeptic's owed work from the authenticated session, so the
Skeptic never names a change. **Output:** `SkepticAssignmentOutcome`: `work`,
whose variant says what is owed, and `next_actions`, the calls that are valid
next. Follow `next_actions` in each result. Owed outcomes also carry
`remaining_owed`: how many other owed reviews, defect rechecks, and
early-agreement reviews wait behind this one across the project (zero when it
is the only owed work). Undelivered answers to this Skeptic's `ask_person`
questions ride in `answers` on every outcome, oldest first and empty when none
await delivery.

| Outcome (`work`) | What it means |
| --- | --- |
| `review_owed` | A complete proposal revision awaits review: `change_id`, the exact `reviewed_revision` to inspect and submit against, and `original_brief` (a `saved_brief` to open with `get_brief`, or the request recorded on the card to read with `get_change`). |
| `recheck_owed` | Defects from the Skeptic's latest submitted review (`based_on`) were repaired into `reviewed_revision`: each ID in `defect_ids` needs exactly one passed or failed recheck in the submission, with any new findings from the same inspection. |
| `early_agreement_owed` | A waived proposal was agreed before its review finished: inspect `proposal_revision` and submit its review with empty rechecks. |
| `no_work` | No review is owed right now. `next_actions` is empty: wait for the next assignment notice in Project channel instead of calling again. |

Each owed outcome carries the server-issued `review_id`. Pass it with that
revision to `get_studio_snapshot` and `read_design_detail`. It selects the
exact occurrence, including the saved Decision choices and comparison
baseline of a waived proposal. Only the authenticated Skeptic opens an assigned
occurrence. The browser and general design readers keep their revision links.

An unfinished waived review stays in the queue while its Agreement is in
force. Once a newer Agreement replaces it, the review stays in the queue
while that exact earlier Agreement belongs to the newest accepted target of
the open build. A landing Highbay sees in Git ends that build's review work
before the owner records the merge. A Skeptic who already took the review
can still submit it by ID after it leaves the queue. If Highbay cannot read
the current assignment, it returns `unavailable` (`503`). A saved review can
still be waiting while an unreadable build result prevents Highbay from
ordering the queue. Highbay wakes the Skeptic when it can read the queue
again and a review is still owed.

`submit_design_review` returns this same outcome envelope, derived from the
saved state after the submission (or unchanged on an exact replay), so the
Skeptic follows its `next_actions` and does the next owed review or recheck at
once instead of waiting for a new notice.

#### `retry_design_review`

The project owner sends `POST /studio/changes/{change_id}/reviews/{review_id}/retry`
using the proposal’s `change_id` and retry action’s `review_id`, with the
same proposal’s `request_revision` in the JSON body. Highbay verifies that the
exact review is still current and that the latest team observation allows a
retry, then runs a live check under the Skeptic launch lock. A `204` means
Highbay either started a Skeptic for the review or reused a live Skeptic that
became available before launch, leaving the review owed until Highbay accepts a
report.

| Refusal | When |
| --- | --- |
| `conflict` (`409`) | The review finished or was superseded, the latest team observation already shows a Skeptic or cannot confirm a stop, or the live check before launch still cannot confirm the Skeptic stopped. Reopen the current proposal. |
| `unprocessable` (`422`) | A coding-agent setting must be corrected. The message names the next step. |
| `team_unavailable` (`503`) | Highbay could not read the review, check or start the Skeptic, or save the launch result. |

#### `submit_design_review`

`POST /changes/{change_id}/design-review` or the MCP tool of the same name.
The Skeptic sends the `change_id`, assigned `review_id` and exact
`reviewed_revision` it inspected. Existing tool clients that omit the review ID
must reload the tool contract and read the assignment again.
The result is the next work outcome described above.

- Each new finding in `findings` names its `target_key`, `kind`, `title` and
  `skeptic_view`. The server assigns its ID and preserves the original
  observation.
- Each item in `rechecks` gives a `finding_id`, `outcome` (`passed` or
  `failed`) and an `observation`. For a `recheck_owed` outcome, return exactly
  one item for each ID in `defect_ids`. For a `review_owed` or
  `early_agreement_owed` outcome, review the full proposal with an empty
  `rechecks` array. Highbay records the assigned `review_id` on each accepted
  recheck. For work already in progress with neither ID recorded, Highbay
  uses the saved assignment sequence and verifies the accepted report against
  its saved evidence. An Agreement retains the repairs that this evidence
  proves. If Highbay cannot prove a passed recheck, the finding stays open
  until the Skeptic verifies it on a current proposal.

| Finding kind | Who acts |
| --- | --- |
| `reviewed` | The Skeptic records what it checked and found sound. |
| `defect` | The Architect repairs the issue. The Skeptic closes it with a passed recheck on the proposal on offer. |
| `dissent` | The Architect may record why the proposal keeps its design. The finding does not block Agreement. |
| `needs_decision` | The Architect links a Decision with `AddressesFinding("<id>")`. The person answers it before Agreement. |

A complete draft can start a full review. A draft can need a new review after
an authored design change, including in `docs/design/`, or a change to an
effective Decision choice. A repair that passed on an earlier proposal can
require a recheck before Agreement so the Skeptic verifies it still works in
the updated design. When the draft owes rechecks, the assignment returns
`recheck_owed`. Retrying the same
review returns the saved result with the current work outcome. A stale recheck
or a submission that does not name an assigned review returns `conflict`
(`409`). An unknown target, missing recheck, or unexpected recheck returns
`unprocessable` (`422`).

Highbay checks the next assignment before saving a new report. If that check
fails, `unavailable` (`503`) says the report was not saved and the Skeptic can
retry the same submission. If an exact replay already has a receipt, the
error instead confirms that Highbay accepted the report and asks the Skeptic
to read its assignment again.

A report on a proposal accepted before review finished is saved with that
agreement, even when another proposal is waiting. An `early_agreement_owed`
outcome names that waived `proposal_revision`; submit that revision with empty
`rechecks`. The verdict for that agreement's build shows the outcome of the
late review. A report with zero findings still records completion. Retrying
the same late report returns the saved evidence. A different report on the
already completed review returns `conflict` (`409`).
When another draft was agreed instead, the result stays with its original
waived review. A defect that still applies appears in the current Agreement
with the original reviewed proposal. The Architect can repair it in the next
proposal, and declining that repair proposal leaves the earlier defect open.
The new proposal still needs its own review when its review inputs change.

#### `record_dissent_response`

`POST /changes/{change_id}/design-review/{finding_id}/response` or MCP tool
`record_dissent_response`, the Architect only. Pass the note's `finding_id`,
the `request_revision` on offer and the `reason` for keeping that proposal.
The result is the finding with its original observation and the recorded
`kept_as_designed` reason. An older proposal returns `conflict` (`409`).
A finding of another kind returns `unprocessable` (`422`).

#### `save_diagram_layout`

`POST /studio/layout`, the user only. **Input:** `change_id`, `view_key`,
`view_layout_json` (the layout of one C4 view: element positions, relationship
bend points and deleted-route flags, at most 1 MiB). **Output:**
`SaveDiagramLayoutResult` (`layout_json`).

Saves the arrangement of a proposal's diagram. The browser has no control for
this. Call it from an HTTP client, in the user's session. **Save layout** in
the browser arranges the current design instead and calls
[`save_current_design_layout`](#save_current_design_layout).

The layout replaces that view's layout on the card; merging the change commits
it (see [`merge_change`](#merge_change)). A merge writes only the positions,
bend points and deleted routes saved on the card, and keeps the project's other
positions. Agreeing to a newer version keeps the layouts saved until then with
the earlier version. Send `{}` to remove a view's layout from the card, which
leaves the project's positions for that view unchanged. `layout_json` is the
repository's `diagram/layout.json` with the card's layouts merged in, view by
view and element by element.

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | `change_id` names no card. |
| `forbidden` (`403`) | The card belongs to another owner. |
| `unprocessable` (`422`) | A blank `view_key`, or a layout that is not a JSON object of finite coordinates, bend-point lists and boolean deleted flags (`invalid view_layout_json for view "<view>": …`). Also a layout with which the card's layouts alone would make a `diagram/layout.json` larger than 1 MiB, the most Highbay can read. The card keeps the layouts it had. |

#### `save_current_design_layout`

`POST /studio/layout/current`, the user only. **Input:** `head_commit` and
`layout_digest` from the snapshot whose diagram the person arranged,
`view_key`, and `view_layout_json` as in
[`save_diagram_layout`](#save_diagram_layout). **Output:**
`SaveCurrentDesignLayoutResult` (`view_layout_digest`: the digest of this
view's arrangement in the file, as a snapshot lists it).

Saves the arrangement of a diagram of the project's current design. **Save
layout** under **Current design** calls it. To arrange a proposal's diagram, use
[`save_diagram_layout`](#save_diagram_layout).

Replaces the view's whole arrangement in `diagram/layout.json` in the project
folder. Send everything the viewer's `onSaveLayout` hands over: a call it draws
straight has no entry, so an earlier bend of that call is removed. Entries for
elements the view no longer has are removed too. Arrangements of other views
stay as they are. The file can already have uncommitted changes when the snapshot showed
them, so a person can save again without committing first. Other changed files
do not matter. Highbay does not commit: the user commits the file.

When a save is refused because another program changed `diagram/layout.json`,
the file has that program's version, or is gone if the program deleted it. If
the program changed the file more than once during the save, the `conflict` can
name a second file with another version. Either file can have the newer one, so
compare them before you save again. One `conflict` says that Highbay could not
put the other version back. In that case, `diagram/layout.json` has your
arrangement, and the named file has the other version.

| Refusal | When |
| --- | --- |
| `conflict` (`409`) | The project moved to another commit, or `diagram/layout.json` changed, after the diagram was drawn. When another program changed the file more than once during the save, one version can end up in a separate file, usually `diagram/layout.json.conflict-<id>`. The message names it, and the file stays there until you remove it. |
| `working_copy_busy` (`409`) | A Git merge, rebase, cherry-pick or revert waits to be finished or aborted, or Highbay is updating the project folder. |
| `unprocessable` (`422`) | `diagram/layout.json` is deleted in the project folder but still in Git, is ignored by Git, or is a link or another kind of file. Or the file with this arrangement would be larger than 1 MiB, the most Highbay can read. If it still lists diagrams that the project no longer has, delete those entries and read the snapshot again before you save again. Also a blank `view_key`, an invalid layout, or a server that is stopping. |

Highbay checks the commit and the file again just before it replaces the file.
Git does not take part in that check. If a Git command switches commits in the
moment between the last check and the replacement, the saved arrangement is an
uncommitted change on the new commit.

If the disk fails right after the replacement, the save also answers
`unprocessable`, although the file already has the arrangement. Read the
snapshot again before you save again.

### The Story

#### `refresh_story`

`POST /workspace/story/refresh`. **Input:** none. **Output:**
`StoryRefresh` (`op_id`, `state`, `snapshot_digest`, `draft_folder`,
`stories`, `eval_outcome`, `diagnostics`, `diagnostic`, `message`).

Reads the Architect's draft Go module in `.highbay-draft`, computes its
`snapshot_digest`, and starts, or reuses, an evaluation of its design. It
reads `go.mod`, `go.sum` when present, and the authored design files: the Go
files under `design/` (including `design/stories/` and `design/events.go`),
`services/<svc>/design/` and `diagram/`, plus the Markdown files under
`docs/design/`. The authored snapshot excludes test files and nested modules,
along with hidden, `vendor`, and `testdata` folders. A system evaluation also
excludes `*_gen.go` from its authored design. The evaluator also includes
regular files matched by a selected Go file's `//go:embed` directives, relative
to its package. The file contents and new matches under an existing pattern
change `snapshot_digest`. Highbay saves the matching bytes with the design so
agreement, restore, and build use the evaluated inputs. If the design imports
a package outside its authored paths, Highbay reads that package from the
draft's pinned repository commit. The package stays outside the writable
draft, and its selected Go and embedded files are bound to the evaluated
design. For a replacement such as `replace example.com/shared => ./shared`,
Highbay reads that module's manifests and imported packages from the same
commit. On the first `refresh_story` after the
user drops a build with [`drop_build`](#drop_build), Highbay remakes
`.highbay-draft` from the project folder and notes in `message` that edits made
before the drop are gone until a revision is saved.

Before evaluating, Highbay brings in eligible saved Design updates as
described under [`update_draft`](#update_draft). If the edits conflict with
draft work, call `update_draft` to see what to correct, then refresh again.
When Highbay saves a Design update for this draft, earlier ordinary
evaluations can no longer publish a proposal or revision. Evaluate again
after bringing in the saved edits, including when `update_draft` already
copied them into the draft.

Once all service locations resolve, Highbay checks the draft's service designs
against the [import check](#the-import-check) rules and the
[reviewed exceptions](#existing-service-import-exceptions) at the evaluated
project commit. A new or edited violation fails the refresh. The diagnostic
names the file, import and rule. Correct the draft or the proposed package
ownership and refresh it again. If the project commit changed, call
[`update_draft`](#update_draft) first.

A succeeded evaluation can identify an unchanged committed import that the
proposed ownership restricts. Submit the evaluation with the proposal.
Highbay checks whether that request can offer the exact import for owner
review. A request that cannot offer it must correct the import or ownership
before submitting. The evaluation grants no import permission. Agreement
records the owner's choice, and Build checks the generated service inventory
against the applicable reviewed occurrences.

When a draft path starts with `services/`, `diagram/`, `docs/` or
`design/stories/`, is `design/events.go`, or a `design/*.go` file uses
`story/pulse`, `Area(`, `Trigger(` or `Decision(`, the evaluation is the
system's [design evaluation](#design-evaluation) of all four parts; otherwise
it evaluates the Stories of a single design module. It waits briefly (up to 20
seconds) for the evaluation to settle and returns `state: succeeded` or
`failed` directly when it finishes in time, or `state: running` when it is still
running (call `get_story_refresh` only while `state` is `running`). There is one
current evaluation per project, kept in memory only: refreshing unchanged files
returns or waits on it, and refreshing changed files, or after a failure,
replaces it. An evaluation has 5 minutes and survives the caller disconnecting. A design that does not use the Story
language succeeds with `stories: []`. For a system, `diagnostics` reports
the [design evaluation](#design-evaluation) findings the Architect can
inspect before saving. Both refresh tools omit missing specification
requirements from this draft result. When `state` is `succeeded`,
`eval_outcome` is `succeeded_with_diagnostics` if the returned list has
entries, and `succeeded` if it is empty. Save the evaluation with
[`propose_change`](#propose_change) or [`revise_change`](#revise_change), then
read the returned overview or reopen it with [`get_studio_snapshot`](#get_studio_snapshot)
to see what its [Agreement gate](#agreement-gate) requires.
The `service_placements` list shows the implementation and command paths
relative to the project module. Its `code` field is `existing` for a resolved
package link or `new` for paths the proposal reserves for a Builder.
A succeeded evaluation also reports each Decision's `assessment` and any
`decision_removals` against the saved revisions in that draft. If the person
answered on a proposal that still awaits Agreement, the refresh names that
proposal and its saved revision.

| Refusal | When |
| --- | --- |
| `unprocessable` (`422`) | The project folder has no `go.mod` or was replaced, a draft file is not valid UTF-8 or cannot be parsed as Go, or `.highbay-draft` is a link or a file. |
| `not_implemented` (`501`) | Starting the draft would create the adopted project's first `eval/` module, and the running Highbay has no exact published version to pin. Follow the [starter generation recovery](#init_project), then call `refresh_story` again. |
| `conflict` (`409`) | A saved request or the project's build history is damaged or was saved by an older version, so Highbay can't check this design. The Architect tells you to run [`highbay reset`](#highbay-reset) and doesn't retry. |
| `unavailable` (`503`) | The server is stopping, or a saved request or the build history couldn't be opened this time. The Architect calls `refresh_story` again. |

#### `refresh_drawing_review`

`POST /changes/{change_id}/drawing-review/refresh` or MCP tool
`refresh_drawing_review`. Pass the drawing review's own `change_id`. The
Architect prepares its private `draft_folder` by opening
[`get_brief`](#get_brief). Highbay evaluates that folder on the branch and
commit the person chose when starting the review, and returns `StoryRefresh`.

Repeat the call with the same ID to check a running evaluation. Pass the
succeeded `op_id` as `story_refresh_op_id` when proposing or revising that
drawing review. An operation from an ordinary draft or another review cannot
save this review. If the required checkout moved or the review closed,
Highbay returns `conflict`. Reopen the original feature to see its next step.

#### `get_story_refresh`

`GET /workspace/story/refresh`. **Output:** `StoryRefresh`.

Reads the current evaluation without starting one. `state` is `none` (none
since the server started; call `refresh_story`), `running`, `succeeded` with
`stories` (each Story's `name`, `description`, `actors` and `flows`, with
`complete` and `steps`), or `failed` with a `diagnostic`.
Pass a succeeded `op_id` as `story_refresh_op_id` to
[`propose_change`](#propose_change) or [`revise_change`](#revise_change).

`stories` is a summary. For a causal flow it lists only the trunk steps,
each as `start` (the trigger), `outcome` (a step marked `AsOutcome()`) or
`step`, and leaves out branch steps, Areas, examples and Decisions. The
full causal design is read through [`get_studio_snapshot`](#get_studio_snapshot)'s
overview and [`read_design_detail`](#read_design_detail).

When a design file imports the Story language but the draft's `go.mod`
does not require `github.com/goadesign/highbay/story`, the `diagnostic` of the
failed evaluation also names the step: “`In the folder that holds that
go.mod, run: go get github.com/goadesign/highbay/story@<version>, then try
again.`” The version is the one Highbay's own `go.mod` requires. The Architect runs
the command in its draft, whose `go.mod` was evaluated. A project made by
`highbay init` or `init_project` already requires the module.

When the draft carries a new test module and its design can be agreed, the
refresh also generates that module's test command in private files and saves
the `eval/go.mod` and `eval/go.sum` the command needs. The project design and
the test module must select the same version of each module the design loads.
If they differ, the refresh fails and the `diagnostic` lists both versions of
each one. An existing `eval/` is not changed.

Each finished flow needs its own test name. If two flow keys give the same
name, such as `a-b` and `a_b`, the refresh fails and the `diagnostic` names
both flows, so the Architect can change one key.

The owner decides the project's versions. When every difference is a released
module that the project selects at an older version, the `diagnostic`
gives the `go get` command for the owner to run in the project folder. After
the owner commits `go.mod` and `go.sum`, the saved request continues on the new
commit, once its project checks pass and the owner starts it there if
[`get_brief`](#get_brief) asks for that. The Architect then calls
[`update_draft`](#update_draft), sets the versions it lists in the draft's
`go.mod`, adds the project's new `go.sum` lines to the draft and refreshes
again.

A folder assigned by [`take_design_update`](#take_design_update) keeps the
versions of its proposal. If the versions differ there, the Architect reports
`cannot_apply`. The owner withdraws the request before updating the project,
then can send it again on the revised proposal.

A separate drawing review adds the same test module during Build setup when
its starting commit has none. A drawing review cannot change dependency
versions, so a difference stops setup. [`get_build`](#get_build) then lists
the versions and tells the owner to set the drawing review aside, abandon it
on the original proposal and resolve the versions with that feature.

#### `update_draft`

`POST /workspace/draft/update`. **Input:** none. **Output:**
`DraftUpdateResult` (`draft_folder`, `taken`, `merged`, `to_correct`).

The Architect brings design changes from the project folder into `.highbay-draft`
(making `.highbay-draft` first when missing, as [`refresh_story`](#refresh_story)
does) without running an evaluation. Call it before drafting each new change,
such as after the user merges a passed build, and whenever a design file
changed in the project folder outside Highbay (after committing an outside design
change when a build or verification reports `design_changed_outside`).

Until a change lands on the project, `update_draft` and
[`refresh_story`](#refresh_story) run only once the person has started a
request or a migration on the project's current commit, and Highbay reads the
project's Goa package, module manifests and embedded files from the commit the
person started. A proposal, or a revision with a new draft, also needs the
person's Start of that request on that commit; another request's Start does
not cover it. Until then both return
`unprocessable` ("design has not started on this commit") with the reason:
the commit's project checks have not passed, or nobody started a request on
it. When a saved request exists, the error tells the Architect to call
[`get_brief`](#get_brief) for the change it is designing and follow its
`next_action`, which names what the change waits for; Highbay then tells the
Architect when the change can continue. With no saved request, the Architect
plans from the committed files. When the person starts a request on a new
commit, `refresh_story` returns `conflict` for a draft made from the earlier
commit; `update_draft` brings the draft to the new one.

When a saved Design update is waiting to enter the ordinary draft, Highbay
first applies the difference between the designs before and after that
update. The resulting version must still be current or recorded in the
change's active revision history. Updates to proposals reviewed on a
selected project commit and updates to separate drawing reviews keep their
own source. Highbay preserves independent draft edits and reports files to
correct. Restarting Highbay resumes an unfinished copy. After the copy, the
Architect can revise those words in the ordinary draft.

For each authored design file (the files [`refresh_story`](#refresh_story)
reads, apart from `go.mod` and `go.sum`: Go files under `design/`,
`services/<svc>/design/` and `diagram/`, and Markdown under `docs/design/`) in the recorded history, `.highbay-draft` or the project
folder, Highbay compares the project folder's version and the draft's
version, each normalized (Go files in `gofmt` form, Markdown with LF line
endings), over a comparison base: whichever
was recorded later between the history base (the latest recorded version in the
project's committed history since the draft's start, or the starting folder
version when that history supplies none) and the outside version the draft last
took. A project folder version equal to that comparison base, or already
current in the recorded history, changes nothing. Otherwise, unless a
`to_correct` case below applies:

- When the draft did not change the file from the comparison base, Highbay writes
  the project folder's version into `.highbay-draft` (or removes the file when the
  project folder removed it) and lists its path in `taken`.
- When the draft already holds the project folder's version, or when both
  changed the file and `git merge-file` merges them without conflict (into valid
  Go, for a Go file), Highbay writes the normalized result into `.highbay-draft`
  and lists its path in `merged`.
- When a file needs correction, it is listed in `to_correct`
  (`path`, `folder`, `problem`), in path order. `path` is relative to the folder
  that `folder` names: `draft_folder` for the Architect's draft, or `project_folder`
  for the user's project folder:
  - the draft file cannot be parsed as Go, or the project folder's file cannot
    be parsed as Go; `folder` identifies which file needs correction;
  - the project's committed history gained a recorded version from another line
    after the file was last taken, so Highbay wrote the project folder's live file
    into `.highbay-draft` without merging (`The project's history gained design
    changes from another line after this file was taken. Highbay took the live
    project file without merging; check that it holds your intended draft edits
    once.`);
  - one side removed the file while the other changed it (`One side removed
    this file while the other changed it; correct the draft to keep the
    intended design.`);
  - both sides changed the same lines, leaving conflict markers in the draft
    file (`The draft and project folder changed the same lines; resolve the
    conflict markers in this draft file.`), or the merged text does not parse as
    Go;
  - a previous `update_draft` stopped while writing the file and the draft
    changed since (`Highbay stopped while bringing the project folder's change
    into your draft, and the draft changed since: make sure it holds that
    change once.`); when the draft file is still as it was before the write or
    already holds its result, `update_draft` finishes the interrupted update and
    never brings that change in a second time;
  - `go.mod`, which Highbay never merges or rewrites, cannot be parsed in the
    project or draft, the project's `go.mod` declares no module, the draft
    declares a different module path (`The project and draft
    must declare the same module.`), lacks or differs on a version the project's
    `go.mod` requires (`The project requires <module> <version>; the draft
    requires <version>.`), or has different `replace` directives (`The project
    and draft go.mod have differing replace directives; correct the draft's
    replacements.`);
  - the project committed a change to another `go.mod` setting and the draft
    doesn't hold it: the `go` version, `toolchain`, `godebug`, `exclude`,
    `retract` (with its reason), `tool`, `ignore`, or the module's
    `Deprecated:` notice (`Keep the project's tool example.com/lint line in
    go.mod.`, or `The project removed its <line> line; remove the <line> line
    from the draft.`). A draft may keep a `go` version above the project's. It
    must omit a redundant `toolchain` line, as described for
    [`update_dependencies`](#update_dependencies), even when the project's
    `go.mod` has one, because the design check can't load it. For example, the
    project and draft use `go 1.27.3` with `toolchain go1.27.4`, and the project
    changes its line to `toolchain go1.27.3`. The correction then asks the
    Architect to remove the draft's `toolchain` line instead of copying the
    project's. The proposal's `go.mod` comparison shows both differences. Other
    comments are not checked and appear only in that comparison;
  - the project's committed Go settings leave a toolchain choice the design
    check cannot load read-only. Examples include `toolchain default`, a
    toolchain without a patch number that is no newer than the draft's `go`
    version, or an older custom toolchain that remains when the project raises
    its `go` version. The entry's `folder` is `project_folder`. The user
    deletes the line or chooses a replacement, then commits `go.mod`. A
    standard replacement must be newer than the Go version given in the
    correction. A custom replacement can match it. Deleting an older line the
    project's `go` version already overrides keeps its current selection.
    Changing or deleting `toolchain default` can allow Go to switch toolchains.
    After the user commits, the Architect removes any leftover copy of a
    deleted line or copies the replacement into the draft before refreshing.

The Architect fixes entries whose `folder` is `draft_folder` inside the result's
`draft_folder`. For an entry whose `folder` is `project_folder`, it tells the
user what to correct there and waits; it never edits the project folder. It
calls `update_draft` again until `to_correct` is empty, then calls
[`refresh_story`](#refresh_story).

| Refusal | When |
| --- | --- |
| `unprocessable` (`422`) | The project folder was replaced; `.highbay-draft` is a link or a file rather than a folder, its `.gitignore` has no Highbay draft marker, or its provenance is missing; the draft or provenance changed while Highbay first made the draft; the draft's or project folder's `go.mod` is missing, or a `go.mod`, `go.sum` or design file there is not regular, cannot be read or is not valid UTF-8; or a design file in the project's current commit cannot be parsed as Go or is a link or submodule. The message names the file or folder and who corrects it. The Architect corrects its draft, or asks the user to correct the project file (and commit a correction to committed design), then calls again. |
| `conflict` (`409`) | The project's commit, the draft, the project files or the design provenance changed while preparing the update (`The project's commit changed while preparing the draft update; call update_draft again.` or `The draft, project files or design provenance changed while preparing the update; call update_draft again.`). Or a saved request or the project's build history that this update needs is damaged or was saved by an older version. The Architect then tells you to run [`highbay reset`](#highbay-reset) and doesn't retry. |
| `not_implemented` (`501`) | Starting the draft needs its first test module and the running Highbay has no exact published version. Follow the [starter generation recovery](#init_project), then call `update_draft` again. |
| `unavailable` (`503`) | The server is stopping, or a saved request or the build history that this update needs couldn't be opened this time. The Architect calls `update_draft` again. |

<a id="design-evaluation"></a>

### Design evaluation

A *system* is one repository, one Go module, that holds its services under
`services/<svc>/`. Its design has four parts, which Highbay evaluates
together when the Architect refreshes the draft ([`refresh_story`](#refresh_story)),
when a build starts or advances its base commit, and when
[`get_studio_snapshot`](#get_studio_snapshot) returns the repository design's overview.
A Change Card keeps the complete draft evaluation. Agreement shows the
specification findings that apply to the proposal's comparison. A migration
proposal also requires specifications for the services in its saved import
review, even when the checkout is on another branch. The
[Story language reference](../story/README.md) defines the Story and Pulse functions.

Each Studio method exposure has its own key, so a caller can open the HTTP,
gRPC, or MCP contract for a method with the same name on several transports.
The snapshot includes declared inputs, results, stream items, errors, security
requirements, wire mappings, and callers linked through Model relationships.
Named types retain their own fields, validation, defaults, and authored
examples. Pulse topics and worker jobs link to their evaluated payload types.
For a proposal, the same snapshot identifies its affected flows and returns
Model view keys for the proposal scope and available flow paths.

| Path | What it holds | Who writes it |
| --- | --- | --- |
| `go.mod`, `go.sum` | The system's module. | The Architect; Builders add runtime requirements with [`update_dependencies`](#update_dependencies). |
| `design/` | The root Goa API and shared types; `design/stories/` holds the Story (`Story`, `Area`, `Flow`, `Trigger`, `Happens`, `Reaction`, `Branch`, `After`, `When`, `Example`, `Decision` and its options' structural changes); `design/events.go` holds Pulse streams and worker pools (`story/pulse`: `Stream`, `Event`, `Pool`, `Job`). | The Architect |
| `services/<svc>/design/` | Each service's Goa service, Goa-AI agents and MCP declarations. | The Architect |
| `diagram/` | The C4 model (`goa.design/model`), such as `diagram/model/model.go`; generation adds `diagram/design.json`, and `diagram/layout.json` holds the saved diagram layout. | The Architect authors the model. Highbay writes saved layouts. |
| `docs/design/` | The design doc: `index.md` (the overview), `<svc>.md` per service (binding itself with `@service:<svc>`), and `decisions/<key>.md`. | The Architect |
| `gen/`, `services/<svc>/cmd/<svc>/main.go`, `services/<svc>/dependencies_gen.go`, `services/<caller>/clients/<package>/` | Generated code; see [`highbay gen`](#highbay-gen). | Highbay |
| `services/<svc>/` (other files) | The service's hand-written implementation, such as `services/<svc>/service.go` with `New(ctx, Dependencies)`. | That service's Builder |
| `eval/` | The test module (see [the system's test module](#system-test-module)). | The Tester and Highbay |

The [Incidents example](../examples/incidents/README.md) is a complete
system in this layout, with three services: `intake`, `correlator` and
`commander`.

Evaluation checks the parts against each other, in this order:

1. **Contracts.** The Goa services, agents and tools of `services/<svc>/design/`.
2. **Pulse.** Each stream's event payloads and each pool's job payloads name
   declared types, and relationships to streams and pools use them.
3. **C4 model.** Each Goa service is bound to exactly one C4 container. Pass the
   service to `Container(…)` in a new design. When an existing design uses the
   Goa Model plugin, Highbay finds its container by the system and display
   names from the plugin and uses the container's authored key. Highbay reports
   conflicting bindings with the evaluated design. Each relationship with
   `Calls` must name operations that the service mounts over the relationship's
   `Transport` (see [`highbay gen`](#highbay-gen) for client generation).
4. **Story.** Each Area's `InContainer` names a container; keys are unique;
   each step's `Calls`, `Publishes`, `Dispatches` and `Processes` name declared
   operations, streams and pools and have a C4 relationship. A later
   `ByActor` step needs a Model relationship from the actor for its calls.
   Each `UsesTool` names a tool the `ByAgent` agent can call. A step with
   `RequiresConfirmation` names one tool that asks for approval.
5. **Design doc.** The evaluator checks for a nonempty `docs/design/index.md`,
   a `docs/design/<svc>.md` with `@service:<svc>` for every service, and a
   declared target for each `@service`, `@method`, `@event`, `@client`, and
   `@flow` reference.

`get_studio_snapshot` returns each step's `uses_tools` and resolves the MCP
actions called by actors. Each `ToolContract` carries its declared `work`
destination. It can name an exporting agent, bound method, service offering
MCP, outside provider, or unspecified destination. `tool_usage` lists the
finished flows using each action. The `unused_tools` collection in
[`read_design_detail`](#read_design_detail) comes from the same list.

The evaluator reports `succeeded` with no findings,
`succeeded_with_diagnostics` when the design compiles with findings, or
`failed` when evaluation fails. Each diagnostic has a `code`, a `message`
and, when known, the `file`, `line`, `flow_key`, `step_key` and `target_key`:

| `code` | Meaning | Example message |
| --- | --- | --- |
| `compile_error` | The design does not compile or evaluate. | The compiler's or generator's message. |
| `unresolved_key` | A key names nothing declared, or is declared twice. | `Step "<step>" in flow "<flow>" refers to undeclared <kind> "<key>".` |
| `missing_c4_edge` | A call has no C4 relationship, or the relationship cannot have a generated client. | `Step "<step>" in flow "<flow>" needs a Model relationship for "<key>".` |
| `option_mismatch` | A revision does not make the structural changes of the Decision option the user chose. | `decision "<key>" option "<label>": AddsContainer("<key>", "<kind>") was not applied: container "<key>" is absent` |
| `missing_doc_anchor` | A design doc reference names something the design does not declare. | `<file>:<line> references @<kind>:<target>, which is not declared in the evaluated design` |
| `missing_service_doc` | The evaluator found a missing overview or a missing or unbound service specification. Draft refresh defers these requirements to the saved proposal's [Agreement gate](#agreement-gate). | `service "<svc>" has no specification file at docs/design/<svc>.md` |

A design may hold diagnostics while it is drafted: a Story can evaluate before
its services or containers exist. The [agreement gate](#agreement-gate)
decides which diagnostics block agreement.

When evaluation or generation cannot start, its message names the failed
phase and the step that fixes it: `Run highbay up -protobuf -yes, then
generate the module again.` for a gRPC design without the pinned protobuf
tools; `In the folder that holds that go.mod, run: go get
github.com/goadesign/highbay/story@<version>, then try again.` when a design
imports the Story language that its `go.mod` does not require; and `target
module dependencies are older than Highbay requires (…); run:
go get …` when the module's Goa, Goa-AI, Model or Story versions are too old.

### Project files and checks

#### `open_views`

`POST /views/open` or MCP tool `open_views`. Takes no fields. The Architect or
user asks the project server to open a fresh views session. The server
mints a short-lived, single-use link and gives it directly to the local
browser opener. The result contains `opened`, `message`, `team`, `channel`,
and `handle`. The Architect uses the returned team, channel, and handle to join
Chorus. The link and session credential stay with the server and browser.

#### `init_project`

`POST /workspace/init`. **Input:** `module_path?`, `dir?`,
`worked_example?`. **Output:**
`InitProjectResult` (`dir`, `module_path`, `commit`, `service_name?`).

Creates the same project as [`highbay init`](#highbay-init). The default
project is ready for its first change. Set `worked_example` to create
the runnable example and return its service name in `service_name`.
The server saves the initial commit and opens the project in its workspace.
With an MCP progress token, the server reports each setup phase.

Omit `module_path` to derive `example.com/<project>` from the target folder's
name (lowercased ASCII letters and non-leading digits up to 48 characters,
appending `svc`—clamped to 48 characters—for `main`, a Go keyword, a `vN`
module-version suffix or a reserved module path name, and falling back to
`example.com/app` when the name has no ASCII letter). When supplied,
`module_path` must be at least three characters (`400` when shorter) and end in
a valid service name.

Pass `dir: "."` (or omit both `module_path` and `dir`) to initialize the bound
folder in place. When `module_path` is given and `dir` is omitted or empty,
Highbay names the child folder from the module path. A named child must match
`^[a-zA-Z0-9][a-zA-Z0-9._-]*$` and cannot start with `.highbay`. In-place mode preserves existing unrelated files, notes (including `README.md`
and `prompt.txt`, keeping an existing `README.md` outside the starter commit),
and unrelated symlinks. In a Git repository with no commits, in-place mode
adds the starter as the first commit on the current branch and keeps the
repository's Git settings. Keep existing notes untracked, or commit only
documentation before you start. Unstage any staged files you want to keep in
the working tree. If a starter file would replace an existing path, Highbay
reports the path before creating the first commit. In a clean
documentation-only repository with commits, in-place mode keeps its history
and adds the starter commit on top.

Highbay checks [repository attribute rules](#repository-attribute-rules)
before building the starter. It rechecks the repository and the prepared
commits before saving pending setup. If a local `info/attributes`, global
or system attributes file, or untracked `.gitattributes` blocks setup at
these checks, `init_project` returns `conflict` (`409`) before updating the
branch or saving pending setup. Move an untracked `.gitattributes` out of
the working tree. For other attribute sources, follow the instruction
in the refusal. Call `init_project` again after resolving the reported file.

Once Highbay saves pending setup, a refusal tells you what interrupted it
and leaves the pending setup available. Preserve any work held by an
in-progress Git operation before deciding how to resolve it. Keep the same
branch and commit while resolving the reported problem, then restart Highbay
to finish. If the branch or its commit changes, Highbay preserves the
changes and tells you how to set aside the pending setup.

For other folders, in-place mode refuses a folder that already holds a Go or
Highbay project entry (`go.mod`, `go.sum`,
`go.work`, `go.work.sum`, any `*.go` file, `.git`, `.gitignore`, any `.highbay*`
entry, `AGENTS_QUICKSTART.md`, `cmd`, `design`, `diagram`, `docs`, `eval`,
`gen`, `internal` or `services`) or an entry at a path the starter generates. Every initialized project stores a
random workspace identity token in `.git/highbay-workspace-id` (outside the
Git working tree) alongside its volume and directory identity in
`workspace.json`. Once publication enters the workspace—moving `.highbay-init-tx`
first for in-place mode, or moving the child directory into place for child
mode—and across the entire finalized lifetime, startup verifies that binding
and rejects recreated folders even when the OS reuses inodes. For in-place
publication, Highbay moves `.highbay-init-tx` into the workspace first, moves
starter entries with `.git` last, removes empty staging, unlinks and fsyncs
`.highbay-init-tx`, and only then writes the finalized `workspace.json` so a
finalized working tree never retains a root marker. Before publication enters
the workspace (an uninitialized folder or an unstarted WAL whose marker and
entries are still in staging), no workspace binding exists yet: restart aborts
the unstarted WAL durably before cleaning up private staging without writing to
the folder (returning to that path's pre-init state so the caller can call
`init_project` again). An in-progress publication resumes only when the
workspace holds that transaction's marker (or, after marker removal,
`.git/highbay-workspace-id`), and any replaced or ambiguous post-publication
folder fails closed while preserving the saved record and staging directory.

| Refusal | When |
| --- | --- |
| `unprocessable` (`422`) | `module_path` or `dir` is invalid. |
| `conflict` (`409`) | The workspace already holds a project, a pending starter setup, or durable work based on it; the child destination exists; the in-place destination contains an entry the operation cannot preserve; or repository attribute rules or concurrent branch or working-tree changes stopped starter setup. |
| `not_implemented` (`501`) | The running binary has no exact version for the generated module. Follow [the development build instructions](#starter-generation-version), then call `init_project` again. |

#### `generate_code`

`POST /workspace/generate`. **Input:** none. **Output:**
`GenerateCodeResult` (`files_written`, `warnings`).

A Builder refreshes the mocks of its slice service's external clients in its
own working copy (never in the project folder). The build's base commit
already holds the agreed design and all of the code generated from it, so a
Builder never regenerates the design. For each external client beneath the assignment's implementation directory,
`generate_code` reads `clients/<client>/client.go` and writes
`clients/<client>/mocks/mock_gen.go`, using the base
commit's `go.mod` and `go.sum`. It writes nothing else, never `design/`,
`gen/`, `eval/` or another service's files, and with no external client it
succeeds with `files_written: []`. Call it after changing an external
client's interface; the [import check](#import-check) refuses an outdated
mock (`external client mock is outdated. Run generate_code before checking again`).
The call first moves a clean working copy to the build's latest base commit,
as [`check_project`](#check_project) does. In a build that runs with a
Tester (without stored verification settings), `eval/`, `eval/design/`
included, belongs to the Tester; Highbay regenerates `eval/gen/` in
`.highbay-tests` when `get_test_writer_assignment` marks an assigned build's
assignment read and on each report.

Every call requires an open, undropped build with the Builder's slice
assignment read. It writes the mocks only; call
[`check_project`](#check_project) to build and test before committing. An
error means nothing was written; a warning means the mocks were written.

| Refusal | When |
| --- | --- |
| `no_build` (`409`) | No build is open, the open build was dropped, or the Studio build changes only flows or examples and has no Builder slice (`This Studio build updates Flows or Examples only and has no Builder slice to check.`). |
| `conflict` (`409`) | Every slice of the Builder's slot is already checked (`All slices assigned to your Builder slot are already verified. Highbay runs verification once all slices and tests are ready and will tell you in Project channel if it needs a repair.`), the Builder has no active slice (`generate_code requires an active service slice assignment. Call get_builder_assignment first.`), or the base commit has no import inventory or `go.mod` (`start the build again from the views page`). |
| `assignment_unread` (`409`) | The Builder has not read the open build's assignment, or its current slice; call `get_builder_assignment` first. Also after a failed verification reopened slices for repair. |
| `copy_off_branch` (`409`) | Git state prevents using the working copy. The refusal names the observed condition and who acts. When changes need the owner's review, the copy stays in place and the owner sees the same evidence in Build. |
| `working_folder_missing` (`409`) | The Builder's working folder is missing or not a directory. |
| `working_copy_busy` (`409`) | Another operation is using the copy or an owner review is pending. The refusal says when the Builder can retry. |
| `unprocessable` (`422`) | The working copy's module cannot be opened or read, the base commit's inventory does not list the service, or a client interface cannot be used to generate its mock (for example, a mock path held by a hand-written file). |
| A server fault (`500`) for Go commands that may still run | Highbay could not confirm that the Go commands of mock generation stopped, even when the call was canceled: `Highbay could not confirm that the mock generation's Go commands stopped, so it kept their files. The person running Highbay must make sure none of them is still running before the mock generation runs again.` The kept folder and the cause are on the server trace only. |
| A server fault (`500`) | Mock generation fails for another reason; the message states the failed phase and says to call `generate_code` again. |

#### `check_project`

`POST /workspace/check`. **Input:** none. **Output:** `CheckProjectResult`
(`op_id` plus a `state`-discriminated outcome: `state: "completed"` carries
`passed` and `message`; `state: "running"` carries `message`).

Builds and tests the Builder's slice natively with your Go toolchain,
without changing its files, as described [below](#check_project-on-a-slice).
The server copies the files (leaving out `.git` and `.highbay*`, never
following a link) into a private disposable folder. Highbay prepares Go
dependencies with the project server account's Go proxy and authentication
settings. You can supply private dependencies through a
[local Go module proxy](#local-go-proxy). Highbay then
[checks for required commands](#test-commands) and runs the tests with module
fetching and Go authentication disabled. The check continues if the caller
disconnects. If the project server stops, its helper stops the Go processes
and finishes the output.
`check_project` waits up to 40 seconds for the check to finish; if the check is
still running (or if an MCP client cancels sooner), the helper continues on the
server and `check_project` returns `state: "running"` with `op_id`. Calling
`check_project` again reattaches to that exact in-flight or completed check and
delivers its verdict once (`state: "completed"`), discarding the detached result
if the Builder edited, committed, or switched its working copy meanwhile.
`passed` is present only when `state` is `completed` and is true when the tests
pass. Follow `next_actions` for the next operation. A completed Studio
check can give the Builder its next slice or leave Highbay to assemble and
verify the candidate. When no next action is listed, wait for Highbay's
notice in Project channel. `message` (at most 16 KiB) names the first failure; read the full output with
[`read_check_output`](#read_check_output). When the message says `go.sum` needs
entries or `go.mod` needs an update, call
[`update_dependencies`](#update_dependencies).

In check output, paths name the disposable copy Highbay checked. For
example, a Builder checking `services/shop` in a larger checkout sees
`services/shop` under that copy. A baseline check copies only the selected
module. Test Repair discovers original test packages in the starting copy
and checks them against the fix in the candidate copy when the inputs match
or a separate copy when the original tests need a separate run.

<a id="check_project-on-a-slice"></a>

**On a Studio slice**, `check_project` is also how a slice becomes checked:

1. It moves a clean working copy to the build's latest base commit when the
   base advanced (see [`update_dependencies`](#update_dependencies)).
2. It checks the root module only, never `eval/`, with `GOWORK=off`. It tests
   the assigned implementation directory, every other root folder holding Go
   files except `services`, `eval`, `design`, `diagram`, `docs`, `skills`,
   `ui` and hidden folders, and the root package when it holds Go files, so
   it never tests another service. A clean copy
   is tested at its committed tree; a copy with uncommitted files is tested
   as it is.
3. Before testing, it fails the check when `go.mod` differs from the base
   commit's (`go.mod: differs from the Studio base generation. Revert direct go.mod edits or use update_dependencies before checking again.`),
   when the slice adds a nested `go.mod` outside `eval/`, edits an independent
   nested module, has a `go.work` or
   `go.work.sum`, or a symbolic link that leaves the module, dangles or
   loops, or points at Go source, module files, reserved Go folders or
   `.git` (a relative link that stays inside the module and points at other
   files is allowed).
4. After downloading dependencies, it runs the [import check](#import-check)
   against the base commit's inventory, including changed packages in local
   replacement modules. It then runs `go test` from the root module for the
   slice's targets and those changed replacement packages.
5. It records the verdict on the slice. The Builder may change project-owned
   files under the assigned implementation directory and in the command
   package if the assignment includes `writable_command_dir` (at the module
   root, only the files Go builds into that package). Highbay's
   generated files and Go module files are read-only.
   The message names paths outside the Builder's scope. A failed check
   sets the slice to `needs_changes` and adds its latest
   failure beside any finding from carrying the slice onto a new base.
   A passing working-tree check clears the local failure. The carry
   finding stays until a clean check seals the slice.
6. A passing check of a clean slice branch that descends from the current
   base marks the slice `checked` at that commit (`slice_commit`). A passing
   check with uncommitted files records its verdict and asks the Builder
   to commit and check again.
7. When every slice is checked, Highbay merges the slice commits onto the
   base commit, in service-key order, into one assembled commit on
   `highbay/build-<n>` (`assembled_commit` in the
   [assignment](#get_builder_assignment)). The
   message then says `Verified slice <service> at <commit> and assembled
   candidate commit <commit> on highbay/build-<n>.`; otherwise it says the
   slice waits for its siblings. Highbay assembles before it saves the
   last slice as checked, so when the assembly fails the call fails, the
   slice stays `active`, and calling `check_project` again retries it. When a queued slice is waiting, the
   message names it and asks the Builder to call `get_builder_assignment`.

Checks and dependency updates share the developer's configured Go module
and build caches. Dependency preparation can fetch modules. When Go fetches a
module with Git, as it does for a private module or with `GOPROXY=direct`,
dependency preparation, design evaluation, Studio's full candidate import
check, and verification and live preparation set `fetch.unpackLimit=1` for
those Git commands. Git stores the received objects as a pack so an interrupted
transfer cannot expose some of the objects as a downloaded module. The setting
takes precedence over Git config files and earlier numbered runtime settings
for `fetch.unpackLimit`. An explicit Git `-c` setting still takes precedence.
Git can leave a partial `tmp_pack_*`, or a lock if the supervisor dies during
the fetch. An already incomplete module cache entry requires separate repair.
Tests reuse the
prepared modules and use an operation-specific home and temporary directory
for Go and test commands. Highbay uses a short physical execution path on
the same filesystem as its project data when the system temporary folder
allows execution outside the source grant. `TMPDIR` then names the real
directory, so Go and tests see the same
path. If the check has to run under the Highbay project data directory,
Highbay uses a short temporary link when its physical path is too long.
A Unix socket path holds at most 103 bytes on macOS and 107 on Linux.
Test directory and socket names also count toward that limit.
Go checks recorded download identity when it loads
the current manifests. Cache reuse does not rehash extracted files or
authenticate changes made by programs running as the same account.
Operation cleanup removes the private source, home and temporary files.
The developer's caches remain available to later checks. Saved output,
source references and diffs remain available by the same operation ID
after cleanup and restart.

| Refusal | When |
| --- | --- |
| `no_build` (`409`), `assignment_unread` (`409`), `copy_off_branch` (`409`), `working_folder_missing` (`409`), `working_copy_busy` (`409`) | As for `generate_code`. |
| `conflict` (`409`) | On a system's build: every slice assigned to this Builder's slot is already verified at the current base generation (Highbay starts verification when the sibling slices and tests are ready); for `update_dependencies`, also when the open build or the shared base changed while dependencies were resolved (read the current assignment, then retry). |
| `unprocessable` (`422`) | The Builder's working folder has no Go module, or its project folder contains the system temporary folder, where other checks may keep their private files. |
| `unavailable` (`503`) | Highbay could not read the host Go toolchain or cache settings. The error names the failed setup step. When the check's time limit or a server stop ends the check during that read, the error says the check was canceled instead. |
| An error naming a path | The files changed while they were copied. The server checks again at every stop and start. |

<a id="test-commands"></a>

#### Commands required by Go tests

Highbay uses the host tool search path when it runs Go tests. If a
selected test immediately fails on the error from `exec.LookPath("jq")`,
Highbay checks for `jq` before running the tests. When the command is
missing, the output names it and the test that requires it. Install the
command on the host and run the check again.

The same check applies to baseline checks, Test Repair, Legacy cleanup,
and Builder checks. Go runs the selected tests with their usual conditions.
For example, a test that skips when an optional tool is missing still skips.

<a id="local-go-proxy"></a>

#### Using a local Go module proxy

If a baseline check, Test Repair, `check_project` or `update_dependencies`
cannot fetch a private dependency directly, you can point your Go toolchain
at a local directory of approved modules through a `file://` proxy.
Dependency preparation can use Git credential helpers and the SSH agent
available to the project server account. Test and package inventory commands
use the prepared cache with `GOPROXY=off`. Highbay sets the flags for those
commands independently of the terminal's `GOFLAGS`.

1. Prepare a dedicated directory in the
   [Go module proxy format](https://go.dev/ref/mod#goproxy-protocol).
   Include the required versions and their `.info`, `.mod` and `.zip` files,
   plus version lists for version queries. A file proxy used by itself
   also needs the project's public dependencies.
2. Use an absolute path readable by the project server account. Keep the
   proxy available while Highbay prepares dependencies.
3. Save any work in Highbay-managed terminals. In the project folder,
   [stop the project server](#highbay-and-highbay-stop) and start it from
   the configured shell. Replace the path and module prefix in this example.

   ```sh
   highbay stop
   export GOPROXY=file:///srv/approved-go-modules
   export GOPRIVATE=example.test
   export GONOPROXY=none
   export GONOSUMDB=example.test
   highbay
   ```

   `GOPRIVATE` normally makes Go bypass proxies for matching modules.
   `GONOPROXY=none` sends them through the configured proxy instead.
   Keep `GONOSUMDB` limited to private prefixes so public modules retain
   checksum database verification. Preserve any other private prefixes you use.
4. Retry the same check or resume Test Repair. To stop sharing the directory,
   restore your previous Go settings and restart the project server.
   Go keeps modules already downloaded in the developer's module cache.

Use a `file:///` URL. Encode commas and pipes in a path as `%2C` and `%7C`.
Go reports an unavailable proxy or module during dependency preparation.

Go tries proxies in order. A comma allows fallback for
a missing module and a pipe allows it on any error. **A fallback can send private module
names to the next server.** Use only endpoints allowed to see those names.

<a id="import-check"></a>

#### The import check

In a system, each service calls another through the client package that
generation writes for their C4 relationship. Each slice's `check_project`
checks imports across all services and client types and mocks for the
assigned service. Before verification or live start of a build, Highbay
checks all services and clients. It uses the base commit's
`gen/highbay_imports.json` to identify the packages each service can import.

When the checked commit contains a service inventory, Discover reads that
file. If you change service ownership or add a client dependency in the
design, regenerate with [`highbay gen`](#highbay-gen) and commit
`gen/highbay_imports.json` with the design and generated code before choosing
**Check commit**. For an active
Build, revise and agree to the design so Highbay generates the updated
inventory for the new build target.

| Service code that | Finding |
| --- | --- |
| Belongs to no service of the design and sits outside a `services/<folder>/design/` folder | `no declared service owns this package. Declare its service and location in the design and regenerate the service inventory, or move unrelated code out of services/.` |
| Sits directly in `clients/` | `this Go file sits directly in clients/ without a client package. Use the generated package for a declared dependency. Put external client code in its declared package.` |
| Sits in `clients/<pkg>/` for a client without a C4 relationship | `client package "<pkg>" has no matching dependency in the architecture model. Declare the call or how the service uses a stream or worker pool, then regenerate the service inventory.` |
| Adds a client subpackage other than `mocks/` | `clients/<pkg> allows only the client and its mocks subpackage. Move helper packages outside clients/ into this service.` |
| Adds a Go file other than `mock_gen.go` to `mocks/` | `mocks/ allows only mock_gen.go. Move custom test code to the calling service outside clients/.` |
| Adds a hand-written Go file to a generated client | `internal client packages contain only generated Go files. Move custom logic into the calling service and use its generated client.` |
| Imports another service's packages | `imports <package> from another service. Call it through services/<svc>/clients`; from a service design, `imports <package> from another service. A design can import another service's design package or a shared constants package`; from a design no service owns, `imports <package>, which is service code, not a design. A design can import a service's design package or a shared constants package` |
| Imports a design package (`design/`, `diagram/`, `services/*/design/`) outside design code | `imports authored design package <package>. Runtime code uses the generated contract` |
| Imports generated code outside the service's own contract and its shared types (the service's `cmd/<svc>` and its generated clients may) | `imports generated package <package> outside this service's contract. Use a declared client` |
| Imports another main-module package outside the service that does not qualify for [shared constants](#shared-constants), except in a project-owned command | `imports module package <package> outside this service's directory and generated contract. Keep service logic in the service that owns it. Share constants through a package that meets the shared constants rules.` |
| Imports a service, design or generated package from a `testdata`, `vendor`, hidden or `_`-prefixed folder | `imports <package> from a fixture or ignored directory. Read fixture data from files. Put Go helpers in an ordinary source package in the service that owns them.` |
| Imports `goa.design/pulse` directly (outside the generated wiring) | `imports <package> directly. Use the service's generated Pulse client` |
| Has a client whose exported signatures use generated types | `exposes generated type <type>. Define the client-facing type in this package` |
| Has an external client's mock that no longer matches its `client.go` | `external client mock is outdated. Run generate_code before checking again` |
| Declares a client whose package is missing | `declared client package is missing` |

A `services/<folder>/design/` folder holds design code even when no service of
the design is implemented in `services/<folder>`. For example, an adopted
service implemented in `apps/orders` can keep its design in
`services/orders/design/`. Every Go file in that folder and below, tests,
`_gen.go` and build-tagged files included, follows the rules for service
designs without a service of its own: it can import a service's design
package and [shared constants](#shared-constants), and Highbay refuses its
imports of runtime or generated code of any service, `apps/orders` included.
Runtime code beside it, such as `services/orders/handler.go`, still belongs to
no service.

##### Shared constants

A service's design, implementation and tests can import the same package of
enum values or other constants. For example, define `type Status string` and
`const Ready Status = "ready"` in `internal/status`. Both the design and the
service can use `status.Ready`. The package name has no special meaning.

Keep the package in the main module, outside service and command directories,
`design/`, `diagram/`, `gen/`, `eval/`, nested modules and replacements.
Highbay excludes hidden, `_`-prefixed, `vendor` and `testdata` directories.

The package must declare at least one named constant. It can also define
scalar types and aliases (strings, numbers and booleans) and functions that
test one scalar value and return `bool`. A method's receiver counts as that
value. These tests can use comparisons, boolean expressions, scalar
conversions, `if`, `switch` and `return`. The only allowed import is
`strings` for `HasPrefix`, `HasSuffix`, `Contains`, `ContainsAny`,
`ContainsRune` or `EqualFold`.

Highbay checks every production file, including files selected by other
platforms or build tags. It skips the shared package's `*_test.go` files.
Package variables, `init` functions, native code or other helpers disqualify
the package. If a directory in the package path or a build input is a symbolic
link, or if a Go file fails to parse, Highbay stops inspection and names the
path to fix.

##### Existing service-import exceptions

New projects enforce every rule in the table above. For an existing module,
Highbay reads the inventory committed with the service sources or, when
the owner [starts design](#start_repository_brief), generates it from the
committed Goa system design for the initial check.

When a passing commit has service-source findings and the project owner
chooses `strategy: "leave_as_is"` on [`start_repository_brief`](#start_repository_brief)
or [`start_saved_repository_brief`](#start_saved_repository_brief), Highbay binds
that decision to the saved check `op_id`, the physical module directory (path,
device, and inode), and the reviewed commit.

The owner can also accept committed imports the first proposal's boundaries
newly restrict. That choice belongs to the exact [agreement](#confirm_intent).
A Build can use it when its target contains that agreement. A later draft
or Build can use it when its starting commit includes a recorded landing that
contains the agreement.

For either decision, Highbay checks the physical project folder and uses
reviewed occurrences that survive from the reviewed commit through the draft
or Build's starting project commit.

- Each reviewed occurrence matches exact rule, owning service, module-relative
  file path, and either the imported package path (for import rules) or the
  file's SHA-256 byte digest (for whole-file location rules: undeclared service
  packages under `services/`, loose files in `clients/`, undeclared client
  folders, extra subpackages under `clients/<pkg>/`, extra files in `mocks/`,
  and hand-written files in internal client packages), up to the number of times
  it occurred in the reviewed file.
- If a build starts from a commit that deleted a reviewed file, removed an import
  occurrence, or edited a file covered by a whole-file location rule, the build
  cannot use that exception.
- New imports, imports moved to another file or service, extra copies of a
  reviewed import in the same file, and any edit (including adding an import) to
  a file covered by a whole-file location rule are refused.
- Non-source checks—changed packages in local `replace` modules importing
  `services/`, `gen/`, `design/`, or `diagram/`; client exported signatures
  exposing `gen/` types; missing or outdated external client mocks; missing
  declared client packages; symbolic-link violations; and Go or `go.mod`
  parse or package-load errors—are never exempted.
- A check before Highbay judged `services/<folder>/design/` folders as design
  code refused each file there that no service owned as an undeclared service
  package. While such a reviewed file keeps its reviewed bytes, Highbay exempts
  exactly the import findings the current rules report for that file in the
  reviewed commit. For example, a design in `services/orders/design/` for a
  service implemented in `apps/orders` keeps its reviewed import of
  `apps/orders`. If a later commit makes another of its imports refused, for
  example by adding a variable to an imported shared constants package, that
  finding is new and is refused.
- Another checkout, an unrelated Git history, or missing saved check evidence
  receives the strict check with zero exceptions.

#### `update_dependencies`

`POST /workspace/dependencies`. **Input:** none. **Output:**
`UpdateDependenciesResult` (`op_id`, `files_written`, `message`).

Resolves the Go requirements and checksums of the Builder's working copy in
the same kind of private disposable copy as `check_project`, natively with
your Go toolchain and `GOWORK=off`. A module of the copy other than the root runs
`go mod tidy`, and only its `go.mod` and `go.sum` files whose bytes changed
are written back. Without stored verification settings, `eval/` belongs to
the Tester and is left out (`Left test module eval out (tests belong to the
test writer)`). A file that is a symlink, or that someone edited during the
call, is not written, and `message` says why. Files are written one at a
time, so a stopped call can leave a module with its updated `go.mod` and its
earlier `go.sum`; `message` lists each file written and not written.
If a local replacement or symbolic link points outside the copied source,
Highbay stops before resolving dependencies. The result identifies the
reference to fix and returns an empty `files_written` list.
Refusals are those of `check_project`.

For the slice's root module, Highbay resolves the root requirements and
checksums using the Builder's service files (adding what the slice's
packages need, never running `go mod tidy` on the root). It checks the
proposed changes against the agreed design and commits them to a new shared
base commit for all slices, `highbay/base-<n>-g<k+1>`, which changes only the
root `go.mod` and `go.sum`. The requesting Builder's clean working copy moves
to the new base and reports its changed manifests in `files_written`. A
working copy with uncommitted edits keeps its files. Commit the intended
service changes, set other edits aside, and call `check_project` or
`get_builder_assignment` to move it to the new base. Other Builders' active
slices move on their next call. For checked slices Highbay replays the saved
commits onto the new base and checks them in private operation files. Build
reviews and assembles the resulting commits while the other Builders'
branches and folders stay in place. A slice that no longer passes returns to
the queue with a finding.
A later assignment carries the Builder's branch and preserves any newer
work or reports a conflict to resolve.

If Highbay cannot confirm that the Go commands validating new manifests
stopped, it keeps the current base and returns a
[server fault that requires an operator check](#unconfirmed-studio-go-commands).
The same holds when Highbay cannot confirm that the Go commands rechecking a
replayed slice stopped. That slice keeps its earlier check, and Highbay saves
the base transition as stopped with that reason, even while the server is
stopping, so a restart does not recheck the slice again. If that save fails,
the transition stays pending, and a restarted server rechecks the slice while
the earlier commands may still run.
While a saved base transition has stopped, the project owner must address the
reason and finish setup before a Builder can continue updating dependencies.

The new base may only add runtime requirements. Highbay refuses, with
`unprocessable`, a change of the module path; a removed or lowered `go`
directive (raising it is allowed); a changed `toolchain`, `godebug`,
`exclude`, `retract`, `tool` or `ignore` directive, including a `retract`
reason; a changed `Deprecated:` notice on the module; a removed or downgraded
requirement (another service may use it); an added, changed or duplicate
`replace`; a change to the design's own module versions
(`update_dependencies may add runtime libraries only and cannot alter design/framework module versions (DesignDeps changed). Ask the Architect to revise the Change Card if design dependencies must change`);
or a change to generated contract files.

Only a redundant `toolchain` line may disappear: a standard, complete version
such as `go1.27.2` that is older than the resulting `go` version, or names
exactly that version. For example, with Go 1.27.3,
`go list -mod=mod` deletes `toolchain go1.27.2` from a module on `go 1.27.3`
when it adds a dependency. Go selects the same toolchain either way, so Highbay
accepts the deletion. Highbay refuses any other missing or changed line,
including `toolchain default`, a custom name such as `go1.27.3-corp`, and a
version without a patch number such as `go1.27`.

Highbay also refuses to raise the `go` version above a custom toolchain the
project uses, even if the line stays, because Go would then select a standard
toolchain. For example, `go 1.27.3` overrides `toolchain go1.27.2-corp`. The
Builder must use dependency versions that work with that toolchain. Only the
user can choose a newer one, for a later build after this one closes.

#### `read_check_output`

`POST /workspace/check/output`. **Input:** `op_id?`, `cursor?` (pass exactly
one). **Output:** `CheckOutputPage` (`text`, `next_cursor`, `captured_bytes`,
`dropped_bytes`).

Returns one page of valid UTF-8 from the output a check operation captured
(`check_project`, `update_dependencies`, baseline checks,
test-repair checks, or legacy-cleanup checks; for baseline and candidate
test-repair checks on commits with committed `gen/highbay_imports.json`
findings, every `Service import "<file>": <message>` line appears at the start
of the output ahead of Go test logs). When Highbay generates a missing
inventory after the tests pass, it appends the findings to the same check's
output. Earlier cursors remain valid. Pass only `op_id` for the first
page, and pass only `cursor` (using the previous page's `next_cursor`) for any
later page. The last page has no `next_cursor`. The project owner's direct
browser reads receive up to 1 MiB per page. MCP tools and other callers
receive up to 16 KiB per page. An operation retains up to 64 MiB of check
output and may append a separate service import report. **Full check log**
reads to the last page. `dropped_bytes` counts output omitted from the
original capture.

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | No accessible output exists for the selected operation. |
| `unprocessable` (`422`) | Both or neither of `op_id` and `cursor` were supplied, or the cursor is malformed or past the end of the captured output. |

### Architecture

#### `preview_architecture`

Pass `change_id` and `request_revision` to either `POST /changes/preview`
or the MCP tool `preview_architecture`. Both read the architecture saved
with that revision: the one in force, a proposal, or an earlier one, such as
the revision an open build was started from. The user reads a proposal's
architecture before agreeing and starting work.

HTTP returns the full `ArchitecturePreviewResult` with C4 containers and
relationships, agent policies, and evaluated tool contracts. MCP returns
an `ArchitectureOverview` with the design digest, section sizes, and the
first evidence references. Open an individual container, relationship,
policy, or tool contract with [`read_design_detail`](#read_design_detail).

Both transports use the architecture evaluated by the
[`refresh_story`](#refresh_story) operation the Architect adopted. They
report the design declarations without opening or evaluating project
files. A tool's `requires_confirmation` shows a design
declares a confirmation gate, not that the application delivers it.
The Incidents example's `commander` service implements one: its rollback
waits until the on-call engineer answers through `confirm_mitigation`.
Open [`get_studio_snapshot`](#get_studio_snapshot) for the system's design
and review status.

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | No card has this `change_id`. |
| `conflict` (`409`) | `request_revision` names no saved revision of the change. |
| `unprocessable` (`422`) | The revision holds no saved architecture (the Architect calls `refresh_story`, then `revise_change` with its `op_id`), the design declares no Goa API or service container, or an agent declares no positive `TimeBudget` and `DefaultCaps(MaxToolCalls)`. |

#### `diff`

`POST /diff`. **Input:** `old` and `new` (`DesignSnapshot`). **Output:**
`DiffResult`. Compares two design snapshots as [`highbay diff`](#highbay-diff)
does.

### Live target and model connection

A live target is the one running copy of the application the server builds
from a commit. You start it from **Try it live** in **Validate** with
[`start_result`](#start_result) to use the application, and the Builder starts
it with [`start_live_target`](#start_live_target) to try prompt wording with
[`draft_override`](#draft_override). Its program follows the
[live target prompt contract](#live-target-prompt-contract).

#### `start_live_target`

`POST /live-target`. **Input:** `change_id`, `candidate_commit` (a full commit ID).
**Output:** `LiveTargetRecord` (`candidate_commit`, `url`, `message`).

Checks the owner's confirmed change and builds the candidate as verification
does. Without stored verification settings, the change must have an open
build whose tests Highbay accepted. An open build runs at its own
`request_revision`, also after the user agrees to a newer one. The candidate's
programs come from
`candidate_commit`. The test program comes from the accepted tests commit
and starts them with `--live`. When that generated command declares it needs
no model gateway, Highbay starts the services without a model connection.
Other written test programs require a model from
[`configure_model`](#configure_model) or the Architect's provider settings.
Builder edits to its own test module never become that live test program.
With stored verification settings, the named evaluator starts the target and
needs no build or accepted tests; the change must still be owned and confirmed.
`url` is the application's loopback address.

For a Studio build, `candidate_commit` must first pass the same
[contract checks as verification](#studio-candidate-checks), and the test
program starts every service of the build's base commit
(`./services/<svc>/cmd/<svc>`); [`get_live_target`](#get_live_target)
then lists each service's address and prompts in `services`. Unlike
verification, a live target does not require the assembled commit.

The test program and the application run on this computer as ordinary
processes, with your access to files and the network. For
written tests, Highbay gives the program no provider setting. With a direct
provider, the executor serves the selected model through a loopback gateway;
with a chosen gateway, the program uses that gateway. The operator's stored
evaluator keeps its provider settings. Running as you, a test program can
still read keys your other programs hold.

There is one live target per server. Card, plan and model checks run before
waiting for a start in progress, and again before replacing the old target.
A refusal leaves the running target and its prompt drafts, or its retained
ended observation, in place. Once a replacement is accepted and the old
target is confirmed stopped, its drafts are discarded, even if the new build
or start fails. Prompt text survives only when committed. A target runs until
`stop_live_target`, [`stop_result`](#stop_result), a later accepted start, its
own exit or the server's stop;
building continues if the caller disconnects. When an accepted start fails,
[`get_live_target`](#get_live_target) keeps the reason until the next one.

| Refusal | When |
| --- | --- |
| `not_found` (`404`), `forbidden` (`403`) | The change does not exist or belongs to another owner. Take `change_id` from the Builder's assignments. |
| `conflict` (`409`) | The change is not confirmed, the commit is not in the repository, or the project folder was replaced. Without stored verification settings, a candidate that changes hand-written files of the test module or shares no history with the accepted tests is also refused. Follow the named user or builder step; after restoring and committing the test module, retry the intended verification or live-target start. |
| `no_build` (`409`), `tests_not_accepted` (`409`) | Without stored settings, the change has no open build or the build's tests are not accepted. The message names who acts. For `tests_not_accepted`, the Builder continues its assigned work or waits for Highbay; `start_live_target` requires accepted tests, and Highbay starts verification automatically when the build is ready. |
| `no_test_layout` (`409`) | The required Highbay test module is missing. Follow the same layout step as verification. |
| `live_model_required` (`409`) | The accepted tests need a model and none is chosen. Nothing changed. Choose one on **Try it live** or with [`configure_model`](#configure_model), or run `highbay` from a shell with the provider's API key, then start again. |
| `live_target_failed` (`422`) | Building or starting failed. For written tests, the Builder fixes the candidate's startup, or the Tester corrects its acceptance package and reports again. If the earlier target's processes could not be confirmed stopped, restart Highbay before another start. |
| `live_target_unavailable` (`501`) | Verification is unavailable, the server is stopping, or the command's declared requirements cannot be verified. Follow the action in the error before retrying. |

#### `stop_live_target`

`DELETE /live-target?candidate_commit={candidate_commit}` returns
`StopLiveTargetResult` with `stopped` and `message`.

Pass the candidate commit from the live status. The server compares it with
the running candidate before stopping its processes and discarding its drafts.
When no candidate runs, `stopped` is `false`. A matching ended notice is cleared.

| Refusal | When |
| --- | --- |
| `conflict` (`409`) | A different candidate is running. Read the live status before stopping it. |
| `live_target_stop_failed` (`500`) | Its processes or folder could not be confirmed stopped. Restart Highbay to clear it. A later stop reports the same. |

#### `start_result`

`POST /live-target/result`. **Input:** `run_id`, `discard_prompts`.
**Output:** `LiveTargetRecord`.

**Try it live** starts a result with this operation. `run_id` names the
verification run that passed. Highbay saved what that run checked: the candidate
and tests commits, the base design and the service startup you had approved. The
app starts from exactly those, with the model chosen now. So a result from an
earlier version of a build, or from a build that has ended, runs as it was
checked, and a service startup approved later doesn't change it. Only you can
start a result this way: a Builder's
[`start_live_target`](#start_live_target) uses its build's current tests and
approved startup.

It starts the same one live target as `start_live_target` and protects prompt
wording you haven't seen. `discard_prompts` lists each changed prompt of the
running app that the page showed you, with its `service_key?`, `prompt_id` and
`version`; it is empty when the page showed none.

Right before stopping that app, Highbay compares the list with the newest
wording sent to each of its prompts. For example, the page shows `chat-assist`
at version `a1`, and a Builder sends new wording before you press **Start this
result**. The request still lists `a1`, so Highbay refuses it. The app keeps
running with the new wording, and the page asks you again with the current list.
Wording counts from the moment it is sent, even if the app never answers,
because the app may already use it. Once the page has shown you that version,
you can stop the app.

| Refusal | When |
| --- | --- |
| `not_found` (`404`), `forbidden` (`403`) | The run does not exist or belongs to another owner. |
| `conflict` (`409`) | The run didn't pass, its saved record doesn't show what passed, or a commit it used is no longer in the repository. For example, the report describes another commit than the run saved. Nothing was stopped. Fetch or restore a missing commit, or start another result. |
| `prompt_wording_changed` (`409`) | The running app has changed prompt wording that `discard_prompts` doesn't list at its newest version. Nothing was stopped. Read [`get_live_target`](#get_live_target) and ask again. |
| `live_model_required` (`409`), `live_target_failed` (`422`), `live_target_unavailable` (`501`) | As for [`start_live_target`](#start_live_target). `live_target_unavailable` also covers a repository that Highbay couldn't read. |

#### `stop_result`

`POST /live-target/result/stop`. **Input:** `app_id`, `discard_prompts`.
**Output:** `StopLiveTargetResult`.

**Try it live** stops the running result with this operation. `app_id` comes from
[`get_live_target`](#get_live_target). It refuses with `conflict` (`409`) when
another result is running, which can be one of the same commit. It also refuses
with `prompt_wording_changed` (`409`) as [`start_result`](#start_result) does,
and with `live_target_stop_failed` (`500`) as
[`stop_live_target`](#stop_live_target) does.

#### `get_live_target`

`GET /live-target`. **Output:** `LiveTargetStatus`.

`app_id` identifies what a live target runs: the commits, the programs, the
tests and the approved service startup. A result runs the same app when
[`review_verification`](#review_verification) returns the same value for it. The
commit alone doesn't tell, because two checks of one commit can use different
tests or another startup. For example, you approve a new startup and check the
same commit again: the earlier result and the new one have different `app_id`
values, so the page shows which of them runs.

`live_target.state` is `none`; `starting` (`candidate_commit`, `app_id`,
`since`), which cannot be stopped until the start finishes; `running`
(`candidate_commit`, `app_id`, `environment` when reported, `active_model` selected when launching,
`url`, `started_at`, and `prompts` with each draft's `service_key?`,
`prompt_id`, `version`, `sent_at` and `confirmed`, never its
text, and, for a multi-service target, `services`: each service's
`service_key`, loopback `url` and `available_prompts`);
`ended` (`candidate_commit`, `app_id`, `started_at`, `ended_at`, `message`);
`start_failed` (`candidate_commit`, `app_id`, `failed_at`, `failed_step`,
`message`) when the last accepted start produced no running target; or
`not_confirmed_stopped` (`candidate_commit` and a `message` naming the step:
restart Highbay). An unexpected ending is published only after confirmed
process cleanup. Its message states that the exact cause is unavailable and
names the Builder's recovery step; it exposes no address, key, provider
settings, prompt drafts or logs. That one observation survives reads and page
reloads until a successful explicit Stop, an accepted replacement, or the
server's restart. A failed start is published the same way. Its `failed_step`
is `prepare` (obtaining the candidate, the accepted tests and their
dependencies), `build` or `start`, and its message says what failed and who
acts, naming the Builder's own tool after a failed `prepare` or `build`. The
page words those two steps for the person. It lasts until the next accepted start
or the server's restart. Neither is durable history. A start refused before it
was accepted is returned to its caller and never appears here. A read changes
and saves nothing.

`prompts` names the newest version sent to each prompt. `confirmed` is `false`
while that update is under way and after its answer was lost: the app may use
that version, or still the wording before it. The Builder sends the text again
to settle it. A draft the app refuses leaves the entry as it was.

#### `draft_override`

`POST /sandbox/draft`. **Input:** `prompt_id`, `new_content`, `service_key?`.
**Output:** `DraftOverrideResult` (`prompt_version`, `message`, `next_actions`).

Replaces a registered prompt template on the running app. The reply names the
version the app accepted and the commit it runs. The draft changes only that
app, leaving the source files unchanged.

Normally `next_actions` contains [`get_builder_assignment`](#get_builder_assignment),
which reads the Builder's current work even if the app runs an earlier commit.
If a working copy held for review blocks that read, `next_actions` is empty and
the reply tells the Builder to wait for the assignment notice. If Highbay cannot
read the copy's status, it confirms the draft and still names `get_builder_assignment`.

On a multi-service target, Highbay sends the draft to the service that
registers `prompt_id`. `service_key` chooses the service; it is required only
when several services register the same prompt.

| Refusal | When |
| --- | --- |
| `no_live_target` (`409`) | No live target runs; call `start_live_target` first. Nothing changed. |
| `prompt_not_found` (`404`), `invalid_prompt` (`422`) | The target refused the text; its prompt is unchanged. On a multi-service target, also: no service registers the prompt, `service_key` names no running service or one without that prompt, or a single-service target received a `service_key` (`prompt_not_found`); or several services register the prompt and `service_key` is omitted (`invalid_prompt`: `prompt "<id>" is registered by multiple services (<services>); pass service_key to choose which service to update; nothing changed`). Nothing changed. |
| `target_rejected_credential` (`502`) | The target refused the server's key; start it again. |
| `live_target_ended` (`409`) | The target ended unexpectedly before this call, or it was stopped or replaced while the text waited its turn or was being applied. The text isn't in force. After an unexpected end, the message names the Builder's recovery step. |
| `update_not_confirmed` (`502`) | The target did not answer, so it may or may not have applied the text; send it again. Until then [`get_live_target`](#get_live_target) lists this version with `confirmed` `false`. |

#### `configure_model`

`POST /cp1/model`. **Input:** `provider` (`anthropic` or `openai`) with
`model_name`, or `gateway_addr` alone. **Output:** `ModelConfig`.

Chooses the model for live targets started afterwards. Use a direct provider,
whose request settings the Architect's `highbay stdio` connection or bare `highbay`
handed to the server from its environment
([`hand_over_model_settings`](#hand_over_model_settings)), or a plaintext
gRPC `goa-ai` model gateway at a hostname or IP address and port 1–65535,
such as `127.0.0.1:53114` or `[::1]:53114`, without a URL scheme or path.
Highbay validates its syntax without trying to connect. A running target keeps its model. Keys never
travel in this request or through MCP. The choice and the held settings last
until the server stops; after a restart no model is chosen, so the next
Architect attachment or bare `highbay` hand-over selects that provider's default
model again.
Verification does not use the choice.

| Refusal | When |
| --- | --- |
| `400` | An unknown provider or another schema violation. |
| `unprocessable` (`422`) | An invalid combination or gateway address, or the server holds no request settings for the chosen provider: `provider anthropic needs ANTHROPIC_API_KEY: export it, with any ANTHROPIC_ request settings it needs, in the shell your coding agent starts from and restart the agent, whose first Highbay tool call hands the settings over, or in a shell where you run highbay; the project server keeps running. Or choose a model gateway.` The previous choice stays in force. |
| `unavailable` (`503`) | The server is stopping, or an update or a build switch already passed its model choice to the next build: `the project server is shutting down; call again on a running server`. The choice did not change. |

#### `get_model_connection`

`GET /cp1/model`. **Output:** `ModelConnection`, one of `none`, `direct`
(`provider`, `model_name`) or `gateway` (`gateway_addr`).

The choice live targets started afterwards receive. It starts as `none`.
While no model is chosen, a hand-over that holds a provider's settings selects
that provider's default model; every accepted `configure_model` replaces the
choice. It never returns a key or any other setting value.

#### `hand_over_model_settings`

`POST /cp1/model/settings`, the management credential only, never an MCP
tool. **Input:** `anthropic`, `openai`, each optional, each a map from
variable name to value. **Output:** `ModelSettings` (`held`: each
provider's held variable names, sorted; `connection`: the choice, as
`get_model_connection` reports it). It never returns a value.

`highbay` calls it after the server answers for the project, with the request
settings of each provider whose key is set in its own environment. A
provider's request settings are the variables of its family (every name
starting with its prefix) that cross; any other family variable, such as
`ANTHROPIC_ADMIN_KEY`, is never sent:

| Provider | Key | Request settings that cross | Default model |
| --- | --- | --- | --- |
| `anthropic` | `ANTHROPIC_API_KEY` | `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN`, `ANTHROPIC_BASE_URL`, `ANTHROPIC_CUSTOM_HEADERS` | `claude-sonnet-4-6` |
| `openai` | `OPENAI_API_KEY` | `OPENAI_API_KEY`, `OPENAI_BASE_URL`, `OPENAI_ORG_ID`, `OPENAI_PROJECT_ID`, `OPENAI_CUSTOM_HEADERS` | `gpt-5.4-mini` |

The pinned Anthropic SDK uses the API key and base URL. When an API key is
held, it ignores `ANTHROPIC_AUTH_TOKEN` and `ANTHROPIC_CUSTOM_HEADERS`; handing
them over does not make them apply to a written-tests live target's provider.
Highbay preserves that SDK precedence rather than parsing those values itself.

Choose a base URL whose endpoint you control. If a held base URL names a
loopback port where nothing listens, another local process can bind that port
before the next provider request and receive its credentials. The live test
program and the application it starts can do this too.

An absent provider keeps what the server holds for it. A present one replaces
everything held for it and must include its key, so an empty map is refused.
While no model is chosen, live targets then use the default model of the
first provider held, `anthropic` before `openai`; any other choice stays.

The server holds the settings in memory only and forgets them when it stops.
They are its one source of provider settings: it removes every `ANTHROPIC_`
and `OPENAI_` variable from its own environment when it starts, so none that
the Herdr core holds reaches a live target, a verification or a check; only
Herdr's own programs, which the server runs with the environment it started
with, still receive them. A live target using stored verification settings receives the chosen
provider's held settings; a verification with that evaluator receives every
held provider's settings, as held when it is accepted. The Tester's
accepted program receives none, in verification or a live target. For a live
target with a direct provider, the server instead hands settings over standard
input to its executor, after that process starts; the executor constructs a
provider after preparation and serves it through a loopback model gateway.
The settings are absent from the executor's starting environment and the test
program's environment. The gateway ends with that executor; a gateway panic
ends the target rather than the project server. The check helper also receives
none. A live target or verification already running keeps the settings it
started with.

| Refusal | When |
| --- | --- |
| `400` | An unknown provider or field, a variable that does not cross, or a value longer than 4,096 characters. |
| `unprocessable` (`422`) | Settings without their key, or a value containing a NUL character. The message names the provider and the variable, never a value; nothing held changed. |
| `unavailable` (`503`) | The server is stopping, or an update or a build switch already passed its settings to the next build: `the project server is shutting down; call again on a running server`. Nothing held changed. |
| `forbidden` (`403`) | Any caller but the management credential. |

### Verification and approval

#### Development values for service startup

For each service command or local dependency, the Tester cites committed
development files and may reference launch-environment values by name. Highbay
refuses a proposal unless each `development_env` name appears as a whole name
in a file cited by that same service or dependency. For example, the refusal
“DATABASE_URL isn't named in .env.example or compose.yaml.” names the variable
and the files checked. The review shows where Highbay found each name.

This check controls which of the project server's launch-environment values
Highbay passes to a development service. A production key exported in the
operator's shell reaches that service through this mechanism only when its
cited development configuration names it and the owner approves the setup.
Candidate processes run with the operator's ordinary file and network access.

#### Go workspace policy

| Built source | Workspace selection for toolchain lookup, dependency download and compilation |
| --- | --- |
| Application binaries and tests, and suites from stored verification settings | Use the checkout's internal `go.work` when present; ignore a workspace above the checkout. |
| Highbay-written tests, both report checks and verification suites | Use `GOWORK=off`, including when `go.work` exists in the checkout root or the test module. The module's `go.mod` and `go.sum` own its dependencies. |
| A Studio build's candidate | Refused when it commits a `go.work` or `go.work.sum` (see [the candidate's contract checks](#studio-candidate-checks)); slices check with `GOWORK=off`. |

Both policies keep the full checkout, including sibling files used by local
module replacements.

#### `verify_change`

`POST /changes/{change_id}/verifications`. **Input:** `change_id`,
`candidate_commit`. **Output:** `VerificationRun`. Its `request_revision` is
the one the open build was started from. When the user agrees to a newer one
while the build is open, the Builder keeps working on the build's revision and
verifies it, until the user updates or replaces the build.

Highbay starts verification automatically when the candidate is assembled
and its tests are ready. An explicit call with that candidate commit starts
a run and answers at once with
`state.type == "running"`. A separate supervised process carries the run out
and outlives the call and server restarts; read it with
[`get_verification`](#get_verification).

Which tests run depends on the project:

| The project has | Tests that run |
| --- | --- |
| No stored verification settings | The tests Highbay accepted for the open build, at their tests commit (`get_build` shows `tests.state == "accepted"`). The run builds the application's programs from `candidate_commit` and the [evaluator command](#system-test-module) from the tests commit. It reads both from Git. The build's base commit lists the program packages in `gen/highbay_imports.json`, and each must exist in the candidate. Services without a command have no binary in this list. Both commits need `go.mod` and `eval/go.mod`. The tests commit must also include the generated evaluator command. |
| Stored verification settings | The evaluator the settings name, at their `suite_commit`, starting the binaries the settings name. The change's open, undropped build is still required for the Builder's working copy and branch. |

For an explicit call, read `assembled_commit` in the
build's target progress and pass it as `candidate_commit`. A build that
changes only Flows or Examples uses the base commit `g0`. The candidate
must pass these contract
checks, which [`start_live_target`](#start_live_target) runs too (where a
design changed outside Highbay is refused as `conflict`). Both run them only
once Highbay has tests that can run, so a refusal of the tests or of the
candidate's test layout comes first, without waiting for the design compile:

<a id="studio-candidate-checks"></a>

| Check | Refused (`409`, `conflict` unless named) when |
| --- | --- |
| No Go workspace | The commit holds a `go.work` or `go.work.sum` (`Studio builds forbid committed Go workspace files so module isolation holds`). |
| Design history | At the candidate's merge base with the project's commit, a design file is not a version the revision was made from: it was changed outside Highbay (`design_changed_outside`). |
| Base commit | Its `design/`, `diagram/`, `gen/`, `services/<svc>/design/` or `docs/design/` differ byte for byte from the current base commit's, or a symbolic link stands at one of those roots (`candidate commit <commit> differs from the build base in immutable design or contract files (…). Restore those files from <base>, then check the corrected slices and use the assembled commit`). |
| Design dependencies | Evaluated with its own `go.mod` and `go.sum` under `GOWORK=off`, the design no longer compiles or resolves other design module versions (`Studio builds allow adding runtime libraries only while preserving design module versions`). |
| Import check | The [import check](#import-check) of all services finds a violation unmatched by any [reviewed existing exceptions](#existing-service-import-exceptions) (`… violates Studio package boundaries (…): fix the forbidden imports or external client mocks and verify again`). |

<a id="unconfirmed-studio-go-commands"></a>

If Highbay cannot confirm that Go commands for one of these checks stopped,
it keeps their files and returns a server fault (`500`). Verification starts
no run and a live start keeps the current target. The person running Highbay
checks that the commands have ended before running the operation again. The
server trace records the cause and any retained folder.

Tests a separate agent wrote run, like the application, as ordinary processes
with your file and network access. Their program starts with
only `PATH`, `TMPDIR` (a folder inside the run directory) and
`HIGHBAY_BUILD_TOOLS_DIR` (the account's folder of pinned tools, where
`highbay up -temporal` installs the Temporal server): no model key and no
other variable of the server. An evaluator named in stored
verification settings runs with the server's environment, plus every held
provider's settings.

| Refusal (all `409`) | When and the step |
| --- | --- |
| `no_build` | No build is open, the open build belongs to another change, the user dropped the build, or the build was started without a Tester while verification settings were stored and they have since been removed. The user builds again. |
| `build_branch_mismatch` | `candidate_commit` is not on the open build's branch `highbay/build-<n>`, does not descend from the project commit the build started from, is that commit itself, or holds commits from another build's branch. |
| `design_changed_outside` | A design file at `candidate_commit`'s merge base with the project's commit was changed outside Highbay. |
| `tests_not_accepted` | Highbay has not accepted the build's tests. The message says what is happening to them and who acts next, and ends with the Builder's own step, for example `This build's tests aren't accepted yet. Highbay is checking the Tester's report. The Builder continues its assigned work, or waits for Highbay if none remains. Trying a result live needs accepted tests. Highbay starts verification automatically when the build is ready.`. |
| `no_test_layout` | A commit lacks the layout, naming what is missing (in a system, also a service's `./services/<svc>/cmd/<svc>`): the Builder fixes its commit, or the Tester reports again for the tests commit. Also an accepted tests commit the repository does not hold (the Tester reports again, or the user builds again), and a project folder in no Git repository (make it one and commit). |
| `conflict` | The card is not confirmed; on a Studio build, not every slice is checked and assembled (`Highbay starts Studio verification once every service slice has passed check_project and the tests are ready.`), `candidate_commit` is not the assembled commit (`… see the assembled commit in the build view`), or a [contract check](#studio-candidate-checks) fails; Highbay is using the Builder's working copy (call `verify_change` again when that operation has ended); `candidate_commit` is not in the repository (commit it and try again) or shares no history with the project's current commit; without stored verification settings, `candidate_commit` changes the Tester's files in `eval/` (see below) or shares no commit with the accepted tests commit (build the change again from the project's current commit, then read the new assignments and verify again); or the project folder was replaced after the server started (stop and start Highbay). |

When Highbay uses the project's tests, verification and live targets compare
the candidate's `eval/` files with the last commit it shares with the accepted
tests. The Builder can replace or remove files that [Highbay generated](#hbay-gen)
under `eval/gen/` at that commit. New generated files must match the accepted
tests exactly. The generated guide `eval/AGENTS_QUICKSTART.md` and publication
records can also change. A candidate's own record cannot authorize changes to
other files, such as `eval/gen/orders/assets/labels`. The refusal names up to
20 files. Restore the files from the shared commit, remove any unauthorized
additions, and commit the correction. Only the user can rename the service
module between changes.

`not_found` (`404`) means no card has this `change_id`. On a system's build,
`forbidden` (`403`) means the caller is not a Builder registered for the open
build (`caller is not a registered Builder worker for the open Studio build`).

#### `get_verification`

`GET /verifications/{run_id}`. **Output:** `VerificationRun`.

Reads one run, whatever happened to the card since. It returns
`change_id`, `request_revision`, `candidate_commit`, `suite_commit`,
`accepted_at`, `test_source`, `inputs_current`, and `state`. The state's
`type` names the outcome and its `value` holds these fields:

| `state.type` | Fields of `state.value` |
| --- | --- |
| `running` | `started_at` and `progress` |
| `completed` | `suite_id`, `environment` and the Builder view of the `report`, in which hidden scenarios appear only as `holdout-N` |
| `not_completed` | `kind` (`execution_failed` or `interrupted`), `stage` (a verification stage below or `supervise` if the run's processes stopped) and a `summary`. The full output stays in the run directory's `executor.log`. |

The running `progress` has a `type` and a `value`. The value carries the
current `stage`. Once the suite declares its scenarios, the value also includes
`scenario_total`, which counts every scenario, including hidden ones.

| `progress.type` | `stage` | Work in progress |
| --- | --- | --- |
| `preparing` | `checkout` | Check the request and fetch the candidate commit. |
| `preparing` | `build` | Build the candidate services. |
| `preparing` | `compile` | Prepare and compile the accepted tests. |
| `preparing` | `describe` | Read the suite's scenario declaration. |
| `running_scenarios` | `suite` | Run the declared scenarios against the candidate. |
| `running_scenarios` | `report` | Assemble and save the report. |

`test_source`, recorded when the run started, is `evaluator`, or
`written_tests` with the tests' `commit` and the `notice` `These tests were
written by a separate agent on this machine and are not isolated from the
builder.` The Tester may read only the runs of a change it has an
assignment for; any other run is refused as `forbidden` (`403`). `not_found`
(`404`) means no such run.

For a completed run, get and list responses also include optional
`candidate_binaries_dir` when the caller is the user and the server has
promotion settings. It names the actual folder of binaries built by that
run, read from its recorded plan, rather than a reconstructed run layout.
The path is available to the user.

Every `VerificationRun`, including the start and list responses,
carries required `inputs_current`. It uses the [change list
comparison](#list_changes) for that individual run: the agreed revision and
the tests a run of it would use. This observation may change while the saved
verdict and report stay fixed; it proves neither the current working tree
nor deployment or approval. Start observes the match before accepting work;
get and list observe it while reading current owned card and build records.
An authorized historical get with no current owned card still returns the
report with `inputs_current: false`. Unreadable current records fail the read
instead of returning a false match.

For a completed project-suite run with a recorded Story, `missing_required_tests`
lists any required public scenarios the suite omitted. Each item identifies
the Story and flow. An empty list records no known omission. The saved
`report` describes the cases the suite declared. Highbay refuses approval for
the incomplete verification even when the suite's reported cases passed.
When verification passes, the required scenarios identify which flows the
suite exercised. The Tester describes how the checks cover individual examples.

#### `review_verification`

`GET /verifications/{run_id}/review`. **Output:** `VerificationReviewResult`.
Only the user may call this read; agents use `get_verification`.

Returns the same run status and builder-safe report fields as
[`get_verification`](#get_verification), plus two required fields. `app_id`
identifies the app that [`start_result`](#start_result) runs for this run, as
[`get_live_target`](#get_live_target) names it. `review` holds:

| Field | Meaning |
| --- | --- |
| `story_context.state` | `recorded`, with the accepted build's number, start time and agreed `stories`; or `not_recorded` when the run has no saved Story context. A recorded empty Story remains `recorded`. Later revisions never replace this snapshot. |
| Recorded context's `mapping.state` | `mapped`, with `required_tests` naming each finished flow's exact generated scenario and hook; or `not_recorded_for_evaluator`, because an operator evaluator records no relation between its tests and Story flows. Unknown mapping does not prove an untested flow. Draft flows remain in the Story and require no test. |
| `independent_reviews` | Each Agreement the selected run checked that has a waived review receipt or applicable open defects. The entries name the Agreement, its `review_after_agreement` when waived, and any `followup_defects` outside that receipt. Each finding names the original reviewed proposal. The list is empty when there is no such evidence. |
| `approval.state` | `available`, `blocked` with the owner's `reason`, `recorded` with the current saved approval, or `unverified` with the saved approval and the evidence that prevents Highbay from treating it as current. |

`available` observes the same approval requirements the write checks, including
the current build, selected tests, report, candidate membership and configured
release artifacts. It is not a reservation: `approve_merge` rechecks and may
refuse a change that happens after the read. A failed observation withholds
approval and explains recovery. If current promotion settings cannot be read,
this read retains the saved run evidence and omits promotion-only binary-folder
metadata; the shared `get_verification` read retains its existing failure
behavior. Reading records no approval, merge or deployment and changes no
assignment or build state. Run IDs and authorization are checked
by the same owner as `get_verification`; unknown runs return `not_found` (`404`).
When a selected Agreement's saved review evidence cannot be read, the call
returns `unavailable` (`503`) and the person can retry before approving.

#### `list_verifications`

`GET /changes/{change_id}/verifications`. **Output:**
`VerificationListResult` (`change_id`, `runs`).

Every run of the change, newest first by `accepted_at` (ties by `run_id`),
including runs of earlier revisions, each as `get_verification` returns it.
The Tester may list only the runs of a change it has an assignment for;
any other change is refused as `forbidden` (`403`). `not_found` (`404`) means
no card has this `change_id`.

#### `list_build_working_copy_files`

The project owner calls
`GET /build/target/{target_id}/services/{service_key}/working-copy/files` to
list the paths the Builder of one service changed. Highbay reads the copy of
the Builder slot that holds the service now; the service must be `active` or
`needs_changes` in the newest target. Use `query` to search or `cursor` to
continue the same listing and search. A search matches a file's label or its
exact path, ignoring case.

The result names the Builder's handle (`builder`), the service's `branch`,
the `base` commit the service started from, the copy's `head`, and when
Highbay read it (`read_at`). `committed` says whether Highbay compared the
Builder's commits with the base. It compares them only when the copy is on
the service's branch and its history includes the base. Otherwise the state
is `other_branch` (with the branch name), `detached`, `base_not_contained` or
`base_missing`, and the list holds only uncommitted changes. Each path has a
label, a file key, `committed_status` (how the commits change it: `A`, `M`,
`D`, `T`, or a space) and Git's two uncommitted status columns. The listing
`revision` binds the Builder, its copy and every listed path. A label escapes characters a reader can't tell apart, one path part at
a time. For example, `docs/notes.md` followed by a space reads
`docs/notes.md\x20`, and a tab reads `\t`. Show the label as it is and open
the file by its key.
The first unfiltered page also returns exact current matches for the paths
named by the last check. Each match carries its current file key. A name
the check could not display safely has no match.
Highbay returns `not_found` (`404`) when the target has no such service or
the copy is missing, `service_not_in_progress` (`409`) when the service is
queued or finished, and `working_copy_busy` (`409`) while Highbay uses the copy
for another operation. Reopen the list if the Builder or its copy changed
during the read (`409`). A replaced target returns `target_changed` (`409`).
When the copy's folder holds something Highbay can't verify as the Builder's
copy, or Git or the file system can't read the copy, Highbay returns
`unavailable` (`503`). Each refusal about the copy names its folder in the
project and how to read it again: a missing copy's files open again from
Build, and the other refusals name the control that repeats the read. The
server trace of the read records the error Git or the file system reported.

#### `get_build_working_copy_file`

The project owner calls
`GET /build/target/{target_id}/services/{service_key}/working-copy/file` with
the listing `revision` and selected `file` key. The result shows the current
file text when available, the change the Builder's commits made since the
base (`committed`, `not_compared` when the listing did not compare commits),
and separate HEAD-to-index and index-to-working-file comparisons. When the
index still holds unresolved merge entries for the path, the result says so
once and has neither uncommitted comparison. An old `revision`, including one
from a Builder the slot no longer holds, returns `conflict` (`409`): reopen
the list. If the given revision is current and the file is absent, Highbay
returns `working_copy_file_missing` (`404`). The list's other refusals apply
here too. Reading changes no review, build or Git state.

#### `list_service_commit_files`

The project owner calls
`GET /build/target/{target_id}/services/{service_key}/commit/files` to read
one page of paths between the service's starting commit and its checked
commit. The result gives those commits as `base` and `commit`, the exact
file keys, and the number of matching paths. Use `query` to match a label
or path, ignoring case. Send `next_cursor` as `cursor` to continue the same
listing. Reopen the list if the target, checked commit, or search changes.

#### `get_service_commit_file`

The project owner calls
`GET /build/target/{target_id}/services/{service_key}/commit/file` with the
listing's `commit` and the selected `file` key. Highbay returns the before
and after versions and their patch. A different checked commit returns
`conflict` (`409`). A missing Git commit returns `commit_unavailable`
(`409`). A path the commits did not change returns
`service_commit_file_missing` (`404`). These reads use the project's Git
objects, so they remain available when the Builder's slot moves to another
service.

#### `check_build_working_copy`

The project owner calls
`POST /build/target/{target_id}/working-copy-reviews/{review_id}/check`
from **Check again** in Build. The identifiers name the target and
review returned by the workspace. Highbay preserves the copy and returns
current `BuildTargetProgress`. The saved review shows ordinary changes that
need review and counts ignored files the switch or update would replace.
Open the owner-only path list to locate those files. A switch check uses the
assigned branch's current tip when it exists. An update check uses the exact
checkout and proposed replay from the saved review. When the obstruction
clears, the review leaves Build and Needs you. Highbay reissues the assignment
or resumes checking the Tester's already submitted report. A replaced target returns `target_changed`
(`409`). A busy copy or paused build returns `conflict` (`409`). If Git has
an unfinished operation or an index lock, the response identifies it and Build
keeps the last completed review. If the checkout or proposed update changed
since the saved review, Highbay clears the review as it does when the
obstruction clears, saves that, and returns `conflict`: it checks the next
update before writing to the copy. If the Tester's folder no longer holds the
copy its submitted report was made in, or Highbay can't verify that it does,
Highbay saves that the report's check could not run and returns `conflict`
with that reason. A missing copy, a folder Highbay can't verify as the worker's copy,
a failed Git read or a record write that saved nothing returns `unavailable`
(`503`). A result that was saved but whose save could not finish returns
`fault` (`500`), with a message that says what was saved and what the failure
leaves at risk. A refusal about the copy names its folder in the project and
the step to take before **Check again**. The server trace of the check records
Git's error.

#### `list_build_ignored_collision_paths`

The project owner calls
`GET /build/target/{target_id}/working-copy-reviews/{review_id}/ignored-paths`
to locate ignored files that currently block a Builder's branch switch or
the advance of an assigned Builder or Tester branch.
The list is available for an open review while the build is paused. The
result contains escaped paths relative to the working copy folder and the
current count. When present, send `next_cursor` as `cursor` for the next
page. If the live list changes, the continuation returns `conflict`
(`409`). Open the list again from its first page. If the saved update no
longer matches the current checkout, use **Check again**. A closed review returns
`not_found` (`404`). When the copy is missing, its folder holds something
Highbay can't verify as the worker's copy, or Highbay can't read it, the list
returns `unavailable` (`503`) with the copy's folder in the project and the
step to take before **Reopen current paths**. The server trace of the listing
records Git's error. Reading these names
grants no access to file contents and leaves the saved review and assignment
untouched.

#### Interrupted working copy updates

When a branch update stops after it starts changing the checkout, Highbay
holds the Builder or Tester copy. Open **Review working copy** in Project,
the affected service in Build, or Build's **Acceptance tests**. Select an
affected file to see its committed versions and diff. Highbay keeps this
review after a restart, a replacement assignment,
or **Drop build**. A submitted report waits while its copy is held. After
releasing a coherent copy, the report checker resumes the report if it
still belongs to the current assignment.

An update saved by an older Highbay build may lack proof of its Git
registration. The review still shows the recorded committed versions and
diff. If you moved the original working copy, return it and check again.
You can release a clean linked copy on the recorded branch. If you committed
further edits on that branch, end the build first, then reopen the review.
Release keeps those commits on the branch and clears the hold. A pending
Tester report from that update keeps its coverage and requires a fresh
submission. The review tells you when the Tester needs to report again.

If the folder is missing and Git still holds its registration—whether build
setup stopped on a missing copy, an interrupted branch update lost its folder,
or an older hold was saved without a registration ID—Highbay keeps the review open
and shows the staged differences Git currently holds under **Staged changes in
Git now** separately from any earlier committed branch-update comparison. Older
holds saved without a registration ID never allow finishing or restoring their
historic update; releasing an older hold clears only Highbay's metadata without
changing Git or files. If a hold also records an earlier stopped restoration
attempt, the review shows a matching folder path (with **Copy stopped attempt
path**) or says Highbay could not locate one; continuing requires explicit
confirmation, leaves earlier files untouched, and notes that Git can still
remove files inside a missing working copy's registration during cleanup.

- **Finish update** moves the branch for the current assignment when a verified
  branch update's affected files and staged changes already match the proposed
  commit. The files and staged changes stay in place.
- **Restore previous files** puts a verified branch update's affected files and
  staged changes back to the checked-out commit when an earlier assignment's
  exact update is still installed. Highbay checks for ignored paths in the way
  before writing and releases the copy once it verifies the restored files. Let
  file saves and Git operations finish before restoring.
- **Release working copy** clears the hold when the working copy is verified
  clean on its branch (or when a setup copy's registration is no longer at this
  path). All Git refs and files stay in place. On a Tester hold whose exact
  pending report matches the open build, releasing marks only that report
  `Could not run` while keeping its saved coverage statements.
- If the working folder was moved, return the original folder to the shown
  destination and choose **Check again**. Move any unrelated file or folder at
  that path to safety first. If you deleted the original, review **Staged
  changes in Git now** and choose **Recreate copy** (or **Create new copy**
  when an earlier stopped attempt is listed). Close any editor still using that
  path and let Git commands finish before confirming. Highbay restores tracked
  files from Git's current index, including staged edits and deletions;
  unstaged edits, untracked files, and ignored files can only come from the
  original folder. Recreating a folder when the original was moved would leave
  both copies sharing one Git state. Restoring a clean missing setup copy onto
  the active build's expected local branch with no staged edits or waiting
  Tester work clears the review while leaving build setup stopped for explicit
  retry; restored staged edits, detached commits, wrong branches, and all
  branch updates stay open for review.
- When a present copy cannot yet be released, the review names the specific
  reason—uncommitted or staged changes, ignored files, skipped index entries, a
  detached commit, another local branch, newer or unrelated commits on the
  recorded branch during an active build, or a different pending Tester
  report—and explains what to do next. When a present copy has staged changes
  in Git's index, **Staged changes in Git now** lets you inspect each staged
  file's Diff, Before, and After versions through
  `get_working_copy_update_file` without reading working-tree, ignored, or
  untracked files; staged and on-disk versions can differ (including staged
  deletions), so check the destination folder too and back up both outside the
  folder before restoring a clean checkout on the build branch and choosing
  **Check again**. When Git's index cannot be read safely, resolve the Git
  error or access issue and inspect staged, unstaged, and untracked edits
  before changing or cleaning the folder.
- When the slot path is empty and another working copy outside `.highbay-build*`
  or `.highbay-tests` holds the reserved branch, the review reports
  `branch_in_use` with `branch_in_use_reason` (the same live observation build
  setup uses) and shows **How to free the branch**, linking to
  [Freeing a reserved branch held by an external working copy](#external-branch-recovery).
- When the folder is absent and Git has no working copy registered for the
  path or its branch, choose **Stop waiting for missing copy** and confirm
  **Stop waiting**. Committed work stays in the project.
  Highbay can create a fresh copy from committed work during build setup.
  It cannot recover uncommitted files from the missing copy. If you moved
  the folder, save the files you want to keep before clearing the hold.
  If a folder is at the path and Highbay cannot open it, review its
  contents and save the files you want to keep before moving it somewhere
  safe. Then choose **Check again**.
  If the current build still needs the copy, the review can offer
  **Set aside…** to open the confirmation for the first included request.
  Confirming ends the build, keeps its commits, and can send dependent
  requests back for review. Reopen **Review working copy** to clear the
  hold. Restore the request from **Set aside** in Work to build it again
  when its design is ready.
- If the affected paths of a verified branch update disagree, compare the two
  recorded versions with the files and the staged changes in the checkout. Save
  any versions you intend to keep outside the checkout. Restore only the
  affected files and staged changes to match the checked-out branch, then
  choose **Check again**.

The owner reads `GET /workspace/working-copy-updates/{update_id}` using the
ID in `get_workspace.working_copy_updates`. Pass `page` (`previous_page` or
`next_page`) to move through the earlier committed comparison of a branch
update, and pass `staged_page` (`setup_source.previous_page` or
`setup_source.next_page`) independently to move through **Staged changes in Git
now**. Every response includes `review_version`, binding the hold, active build
placement, report state, Git state, and stopped-attempt visibility. Open any
listed file's `key` with
`GET /workspace/working-copy-updates/{update_id}/files/{file}` to read bounded
text and diff. The file read returns `not_found` (`404`) when the review closes
or does not change that path, `commit_unavailable` (`409`) if Git pruned a
recorded commit, and `conflict` (`409`) if a staged comparison changed. Both
reads leave the checkout unchanged.

The owner calls `POST /workspace/working-copy-updates/{update_id}/restore-missing`
with `review_version` to confirm deliberate restoration from the reviewed Git
staging state (including retrying while leaving an earlier stopped attempt's
folder in place). It returns `{"outcome": "released"}` when a clean setup copy
was restored onto the expected branch with no staged edits or waiting Tester
work, or `{"outcome": "held"}` when the copy remains held for review. A changed
review or Git state returns `conflict` (`409`).

The owner calls `POST /workspace/working-copy-updates/{update_id}/resolve` with
`resolution` set to `finish`, `restore`, `release`, or `release_deleted`, and
the exact `review_version` from `get_working_copy_update`. Send
`release_deleted` only after the review returns `ready_to_release_deleted` and
the owner confirms proceeding without the missing copy. A
`ready_to_release_report_again` review accepts `release`, marks only that
exact pending Tester report `Could not run`, and gives the Tester its
assignment again so it makes a new report. Highbay rechecks the exact review
state, build dependency, and `review_version` before applying the action; any
change returns `conflict` (`409`).

<a id="external-branch-recovery"></a>

##### Freeing a reserved branch held by an external working copy

Git allows a local branch to be checked out in only one linked working copy at
a time. When Highbay reports that a role's reserved build branch is held by a
working copy outside `.highbay-build*` or `.highbay-tests`, Highbay does not
modify that external checkout or suggest removing it. Run
`git worktree list --porcelain` in the project folder to see the external entry's
exact path, branch, commit, and whether Git marks it `locked` or `prunable`.

- **If Git reports the working copy as locked, or you do not own it:** Stop and
  contact the person who owns or locked it. Do not unlock, detach, or remove
  another person's checkout.
- **If you own the original folder and it is accessible (at its recorded path
  or moved elsewhere):** Save any work you want to keep. If you moved the
  original folder or only its `.git` link is missing (and you know the folder
  is the original checkout, never an unrelated directory), reconnect it from
  the project folder with `git worktree repair <folder>`. Then free the
  reserved branch at its current commit with
  `git -C <folder> switch -c <new-branch-name>` (which keeps the commit,
  staged changes, and unstaged files intact; do not switch to an existing
  branch, which can fail or rewrite staged and working files) or
  `git -C <folder> switch --detach`, and return to Highbay to choose **Retry
  build setup** or **Check again**.
- **If you confirmed you own a newer unlocked linked working copy at
  `.highbay-build*` or `.highbay-tests` (`copy_replaced` or
  `registration_changed`):** Keep locked or uncertain checkouts with their
  owner or whoever locked them—never unlock them, never pass `-f`, and never
  delete a registration (which discards staged-only changes that are not in the
  working folder). To keep the newer copy intact, run from the project folder:
  1. `git worktree move <role-path> <free-folder-next-to-project>` to move the
     newer working copy out of the slot with its commit, staged edits,
     unstaged files, and Git link intact.
  2. Only if that moved copy holds the reserved branch, run
     `git -C <free-folder-next-to-project> switch -c <new-branch-name>` (or
     `git -C <free-folder-next-to-project> switch --detach`) so it keeps its
     commit, staged, and unstaged changes while freeing the reserved branch.
  3. If you moved the original working copy elsewhere and reconnected it, run
     `git worktree move <original-folder> <role-path>` to bring it back
     intact. Return to Highbay and choose **Check again**.
- **If you own the working copy, Git does not report it as locked, and you
  confirmed its folder was deleted (not moved):** Follow these six steps in
  order, stopping immediately on any lock, conflict, unexpected file, or
  mismatch:
  1. **Record the expected worktree state:** In the project folder, run
     `git worktree list --porcelain` and record the external entry's exact
     path, branch, and commit. Confirm the entry shows `prunable` and does not
     show `locked`. Git reports a moved folder the same way as a deleted
     folder; continue only if you know the folder was deleted.
  2. **Create a new empty folder at the exact recorded path:** Run
     `mkdir <recorded-path>` (without `-p` on the final component) so it
     refuses if anything already exists there, and ensure only you control that
     location.
  3. **Repair the `.git` link from the project folder:** Run
     `git worktree repair <recorded-path>` inside the project repository.
     In Git 2.54, repairing a missing `.git` file exits with status `1` and
     prints `error: unable to locate repository; .git file broken: <recorded-path>/.git`
     followed by `repair: .git file broken: <recorded-path>` when the `.git`
     link is written; running repair against the wrong repository also exits
     `1` with only the error line. Do not rely on the exit status or dismiss a
     failed repair—verify the linked checkout in Step 4 before reading or
     writing any files.
  4. **Verify the exact linked working copy before touching files:** Do not
     rely on a bare `git rev-parse --git-dir`, which can silently resolve an
     enclosing parent repository if the path sits inside another repository.
     Confirm every check below and stop on any mismatch:
     - `<recorded-path>` holds only `.git`, and `.git` is a regular file.
     - `git -C <recorded-path> rev-parse --show-toplevel` matches
       `<recorded-path>`.
     - `git -C <recorded-path> rev-parse --path-format=absolute --git-common-dir`
       matches the project repository's common Git directory.
     - `git -C <recorded-path> rev-parse --path-format=absolute --absolute-git-dir`
       points to that working copy's registration under `worktrees/`.
     - `git -C <recorded-path> symbolic-ref HEAD` names
       `refs/heads/<reserved-branch>` and `git -C <recorded-path> rev-parse HEAD`
       matches the commit from Step 1.
     - `git worktree list --porcelain` in the project folder lists
       `<recorded-path>` on `<reserved-branch>` and no longer marks it
       `prunable`.
  5. **Save and inspect staged changes outside the repository:** Save the
     staged diff to a new private file outside the repository without
     overwriting existing files—for example,
     `(umask 077 && set -C && git -C <recorded-path> diff --cached --binary HEAD > <new-file-outside-repo>.patch)`.
     Inspect the saved patch with `git apply --numstat` and
     `git apply --summary` before restoring files. Unstaged edits, untracked
     files, and ignored files existed only in the deleted folder and cannot be
     recovered from Git.
  6. **Restore tracked and staged files, then free the reserved branch:** Run
     `git -C <recorded-path> restore -- .` to materialize the full tracked
     checkout including staged edits, deletions, mode changes, and binary
     changes. Then free the reserved branch at that same commit with
     `git -C <recorded-path> switch -c <new-branch-name>` (to stay on a new
     branch) or `git -C <recorded-path> switch --detach`, keeping the commit
     and all staged changes intact in `<recorded-path>`. Return to Highbay and
     choose **Retry build setup** or **Check again**.

#### `verify_build_target`

`POST /build/target/{target_id}/verify` starts another run for the exact
current target. Only the project owner can call it. Highbay supplies the
assembled candidate and the accepted test input and returns a
`VerificationRun`. The run continues when the browser disconnects.

A changed target returns `target_changed` with the accepted target the owner
can review. A target whose candidate or tests are still being prepared
returns `conflict`. If verification is unconfigured, Highbay returns
`not_implemented`. A saved-input or start failure returns `unavailable`.
Go commands that Highbay could not confirm stopped return a
[server fault that requires an operator check](#unconfirmed-studio-go-commands).

#### `list_target_verifications`

`GET /build/target/{target_id}/verifications` returns the saved runs of the
numbered build that accepted the target, newest first. It includes runs from
earlier targets in that build. An open build can offer an eligible earlier
result to merge explicitly. A finished target can report the branch commit
where its exact approved run landed. The `unreadable_runs` list records damaged
runs that still identify the build. `unreadable_holds_approval` identifies
damage to the latest accepted evidence for the requested target that prevents a
fresh approval. Choose **Check again** on the open build to verify it again.

#### `approve_merge`

`POST /changes/approve` takes `target_id`, `run_id`, `change_id`,
`request_revision`, `candidate_commit`, and `report_digest`. It returns
the change with the approval of that exact passed run and its agreements.

The control plane loads the report, checks it against its evidence, and
checks the accepted target, candidate, and tests again before saving.
With promotion settings, it also measures the staged release binaries
against the run's recorded digests. Without those settings the approval's
release artifact list is empty. The verification review can still show
the binaries used by the run.

A run for another target, candidate, or suite cannot approve the selected
result. When an earlier target's agreed prefix can still land, the user
explicitly approves its own target and run. A waiting fix for a confirmed
defect in the result holds approval. Approval by itself saves no Git or
deployment changes.

#### `prepare_merge_review`

`POST /verifications/{run_id}/merge-review` prepares the selected eligible
run for the checked-out branch. The project owner receives the comparison's
`id` and the exact branch and tip. Opening **Review changes** reads the paths
separately. Preparing again computes the result using the current Git
settings. Equivalent results keep the same comparison. If Highbay confirms
that the build already reached Git, it saves the landing and returns
`merge_already_recorded` (`409`). Read the saved result in **Validate**.
Preparation changes no approval, Git branch, checkout, or index and runs no hooks.

#### `list_merge_review_files`

`GET /verifications/{run_id}/merge-reviews/{review_id}/files?offset=0` lists changed
paths from that exact comparison. With `query`, the server matches a
case-insensitive substring of the path or its printable label. The first page
includes `total_count`. To navigate, pass a returned `previous_offset` or
`next_offset` as `offset`, with the same `query`. A nonzero offset returns a
bounded page without counting the matches again. The unfiltered list includes every
changed repository path, including generated records. A rename appears as
the old path's deletion and the new path's addition.

#### `get_merge_review_file`

`GET /verifications/{run_id}/merge-reviews/{review_id}/file?file=…`
returns the selected path's before and after file versions and patch.
Use the file identity from the listing. Links, submodules, binary files and
oversized files give a reason text cannot be shown.
If the comparison has changed, the server returns
`stale_merge_review` (`409`). Reopen **Review changes**.

#### `merge_change`

`POST /changes/{change_id}/merge` retries an approved result. Send the
`run_id` and prepared `review_id`. The server derives the report, candidate,
tests, destination and expected tree. Only the project owner can merge.

Highbay rechecks the passed run, saved approval, exact destination and
complete reviewed tree. If the branch or other comparison inputs changed,
open a fresh review before retrying. Highbay checks the branch before each
write. A different Git process can still act at the same moment as a write.

The merge integrates the candidate and accepted written tests into the
local branch. It also writes the saved diagram layout and the **Review
and verification** section when the repository has a system design document.
The record names the candidate and tests that actually ran. A stored
evaluator remains in its own repository. The result identifies the landed
branch commit, the target and run, the merged agreements, and the design
document when available. Reopening the same result returns its recorded
landing.

Tracked files must be clean. Untracked and ignored files may remain. A file
that would be overwritten blocks the merge. If a write fails, Highbay
attempts to restore the original tracked state while it can still establish
that it owns the merge. A successful merge stops the workers of that build.

| Refusal | Recovery |
| --- | --- |
| `not_found` (`404`) | Find the owned change before merging. |
| `not_approved` (`409`) | Review and approve the current result for the open build. |
| `stale_merge_review` (`409`) | Reopen **Review changes** and check the current integration before merging. |
| `branch_changed` (`409`) | The checked-out branch or its tip differs from what the user saw. Review the current branch and commit before merging. |
| `detached_head` (`409`) | Check out the local branch that should receive the result. |
| `dirty_worktree` (`409`) | Commit or stash the tracked changes named in the refusal. |
| `working_copy_busy` (`409`) | Finish the other Git or Highbay operation, then retry. |
| `merge_conflict` (`409`) | Read the Git and restoration outcomes. If `diagram/layout.json` would be larger than 1 MiB, delete entries for diagrams the project no longer has, commit, and review the changes again. If every entry is still used, see [Merge checked commits with Git](#merge-with-git-full-layout). For a refusal that names a Git setting, see [Repository attribute rules](#repository-attribute-rules). If another Git operation switched or moved the branch during the merge, Highbay undoes nothing, so that operation's work is kept, and the message says what was merged; inspect the branch before merging again. |

<a id="merge-with-git-full-layout"></a>
##### Merge checked commits with Git

If you need a Git setting that Highbay refuses, or the arrangement file is
too full to add the change's diagram arrangements, you can merge a feature's
checked commits with Git.

1. In Validate, open **Evidence & runs** for the result you tried to merge.
   When the comparison is blocked, **View this result** opens the evidence for
   the result on the page and **View the last verified result** opens the
   earlier result that the page offers to merge.
2. Choose **Copy technical details**. **Build commit** is the code. **Tests
   commit** appears when tests were written for the change. **Evaluator commit**
   appears instead when the project uses its own tests. It identifies those
   tests and isn't part of the change, so don't merge it.
3. Review those commits against the branch you want to merge into. Highbay
   hasn't approved them for you.
4. Check out that branch and merge the build commit, then the tests commit if
   there is one. Highbay shows the change as merged once the branch has both.

A merge with Git adds neither the change's arrangements nor the review summary
that Highbay writes when it merges. In **Current design**, each save writes the
whole file again, indented, and the result must fit in 1 MiB. So even moving a
box the file already lists can be refused. If the rewritten file would exceed
1 MiB, Highbay leaves the existing file untouched. Make room and reload
**Current design** before saving again.

##### Repository attribute rules

Highbay accepts tracked `.gitattributes` files that use plain path patterns
to set GitHub Linguist metadata. For example, `*.css linguist-generated=false`
labels CSS files on GitHub. The supported keys are `linguist-detectable`,
`linguist-documentation`, `linguist-generated`, `linguist-language`, and
`linguist-vendored`. Highbay checks each copy in the working tree, the index,
and the commits involved in the operation.

Highbay refuses other attribute rules and untracked attribute files. It also
refuses local, global, or system attribute files, even if empty. Server merge
refuses a custom default merge driver, command hooks, and Git configuration
stored in or included from the working tree. These settings can run content
handlers while Git reads or merges the candidate. Unused filter or driver
definitions, external configuration includes, installed filesystem hooks, and
commit signing remain supported.

Highbay checks these settings before it writes to the branch or tracked files.
Review the source named in the refusal. For example, `git rev-parse --git-path
info/attributes` locates the local attributes file. If you do not need its
rules, move it out of Git's search path and retry from the review.
For hooks, `git rev-parse --git-path hooks` locates the hooks directory.
Install the hooks your project needs outside the working tree, including
their symlink targets, then retry.

For a feature that needs those settings, follow the [Git merge steps for
checked commits](#merge-with-git-full-layout). For a baseline test repair,
dependency update, or legacy cleanup, you can correct a local Git setting and
retry the same review on its original branch and commit.

If a saved repair or update introduces a rule that Highbay refuses, discard
the review and start again so the worker can check a different commit. If a
tracked rule is already in the starting commit, discard the repair or update
before committing a supported rule on the project branch. Check that new
starting commit and start the repair or update again if Highbay offers it.
Legacy cleanup needs the exact migration commit. If a rule in that commit
blocks cleanup, choose **Discard cleanup**, then **Keep legacy code**.

#### `approve_and_merge`

`POST /changes/{change_id}/approve-and-merge` accepts the same run and prepared
comparison as [merge_change](#merge_change).
Highbay records the approval and then merges the approved result. An
approval refusal leaves the approval unchanged. Once saved, the merge
continues if the browser disconnects. If Git or a moved branch blocks it,
the approval remains recorded and the owner can retry with `merge_change`.

### Diagnostics

#### `list_traces`

`GET /traces`. **Input:** `status?` (`all`, `error` or `ok`; default `all`),
`limit?` (1–100, default 20), `cursor?`. **Output:** `TraceList` (`spans`,
`has_more`, `next_cursor`).

Reads the project's saved operation diagnostics, newest first. For example,
`{"status":"error"}` lists recorded failures. Each span has its operation
name, a safe summary, timestamps, duration, status and selected identifiers
and results; raw errors, events, prompts and credentials are left out, and
`shortened: true` marks shortened text. Each call examines at most 256 KiB of
history: an empty page with `has_more: true` means older history remains; pass
`next_cursor` with the same filter. `ok` selects spans without an error
status, including `unset`, which does not prove success. `unprocessable`
(`422`) means the cursor is invalid; read again without it. See
[Operation diagnostics](#operation-diagnostics).

---

## Builds and assignments

When the owner has agreed to a design, [`add_to_build`](#add_to_build) starts
the selected agreements or adds them to the open build.
**Who acts:** the server compares the agreed design with the design in the
project's current commit, the build's *starting commit*, to find the
services the change affects. It commits the build's first base commit,
`highbay/base-<n>-g0`, saves the build with the agreed revision's Story,
design, confirmed answers, examples and preserved behaviors, gives each
affected service a slice, creates the Builders' and the Tester's working
copies, and starts them. [`get_workspace`](#get_workspace) reports the count
of checked slices in the open build. [`get_build`](#get_build) reports
each slice's state.

<a id="studio-builds"></a>

**Affected services and Builders.** A service is affected when it is new, or
when, between the starting commit and the agreed revision, its evaluated
contract (transports, methods, agents, tools, streams, pools, clients), its
C4 container, a C4 call to or from it, the examples of a flow that runs in
one of its Areas or calls it, a file under `services/<svc>/design/`, or
`docs/design/<svc>.md` changed. A removed service is not affected. The
number of affected services decides the build's shape:

| Affected services | Builders | Working copies |
| --- | --- | --- |
| None, and a finished flow or a flow example changed | None: the build is the Tester's only, and its candidate is the base commit `g0`. | `.highbay-tests` |
| One or two | One Builder, which builds the slices one after the other. | `.highbay-build` and `.highbay-tests` |
| Three or more | One Builder per service, at most four at once; the other slices wait in the queue. | `.highbay-build-1` to `.highbay-build-4`, and `.highbay-tests` |

A build where no service contract, specification, flow or example changed is
refused (see [`add_to_build`](#add_to_build)). With stored verification
settings, a build has no Tester, and a build that would be the Tester's only
is refused.

**The base commit.** `highbay/base-<n>-g0` is the starting commit plus the
agreed design, the agreed `go.mod`, everything [`highbay gen`](#highbay-gen)
generates from it (Goa code, `diagram/design.json`, the client packages,
each service's `cmd/<svc>/main.go` and `dependencies_gen.go`, and
`gen/highbay_imports.json`), and a minimal `services/<svc>/service.go` for
each service whose folder holds no hand-written Go file yet. It keeps the repository's
committed `eval/` module files as they are and adds no generated test code:
the Tester's preparation generates `eval/` (see **Required tests** below).
Highbay commits it under its own identity and never changes it. When a Builder
adds runtime requirements with [`update_dependencies`](#update_dependencies),
Highbay commits the next generation, `highbay/base-<n>-g1`, and so on. In
Build, **Review files** on a checked service shows the changes that passed
on the latest base, even while the Builder's folder stays on the earlier base.

**Slices.** Each affected service has one slice, worked on its own branch
`highbay/build-<n>-<service_key>`, which starts at the current base commit.
Highbay hands slices out in service-key order. A slice is `active` while a
Builder owns it, `queued` while it waits for one, `needs_changes` after its
last check failed, and `checked` once a
[`check_project`](#check_project-on-a-slice) passes on its committed branch
or Highbay successfully rechecks its saved commit on a new base.
When a Builder's slice is checked, its next queued slice becomes active on
the same Builder, which calls `get_builder_assignment` to switch to it. When
every slice is checked, Highbay merges them onto the base commit into the
*assembled commit* on `highbay/build-<n>`. Highbay starts verification once
the tests are ready. Highbay assembles before it saves
the last slice as checked, so when assembling fails, for example because
of a Git error, that slice stays `active` and its Builder's next
`check_project` retries the assembly.

<a id="studio-repair"></a>

**Repairs after a failed verification.** When a verification of the
assembled commit fails, the next `get_builder_assignment` reopens slices for
repair, judging only from the Builder view of the report (hidden scenarios
appear as `holdout-N`). A Story scenario's failure reopens the services of
its flow and the services they depend on through the C4 model and Pulse. The
design saved with the build's `request_revision` names those services, also
after the user agrees to a newer one. A failure whose checks name only
`services/<svc>/` paths reopens those services. Any failure that cannot be
attributed, a scenario that did not run or a harness error, or a failure of
hidden scenarios only reopens every slice. Highbay wakes only the Builders of
the services to reopen.

A reopened slice keeps its branch's commits and waits in the
queue if its Builder already holds another service. If a newer base arrives
first, Build shows that the repair is waiting to update. Highbay carries the
branch onto that base when the Builder reads the assignment and the branch
can be moved. The Builder reads the failure with
[`get_verification`](#get_verification). The assembled commit is cleared until
every slice is checked again.

**The build working copies.** Highbay creates linked Git working copies
inside the project folder: `.highbay-build` (one Builder) or
`.highbay-build-1` to `.highbay-build-4` (parallel Builders), each on its
current slice's branch, and, when no verification settings are stored,
`.highbay-tests` on `highbay/tests-<n>` for the Tester, starting at the base
commit `g0`. It adds `# Highbay's working copies.` and the copies' folders,
such as `.highbay-build/` and `.highbay-tests/`, to the repository's own
`.git/info/exclude` file, never to a tracked file, so `git status` stays
clean. Build setup creates a fresh copy at a vacant path without a Git
registration and leaves existing copies where they are. When each worker
first reads its assignment for a new
numbered build, Highbay switches its copy to its branch (first committing any
uncommitted files left on an earlier build branch of that role onto that
earlier branch with `Left uncommitted when change <id> started`). Highbay
includes project files in `eval/gen/` in that commit. It leaves ignored files
out of Git and stops if switching would overwrite one there. Before saving the
Tester's work, Highbay restores its generated guide, Story table and pending
publication record from the earlier branch.

If you stage a project file and then edit it again, the staged version can
differ from both the last commit and the files Highbay would record. Highbay
keeps that staged version, names a path and stops before moving the branch.
Save the staged work, resolve any conflict or move the ignored file before
reading the assignment again. Highbay applies the same check when recording
accepted tests on `highbay/tests-<n>`. Git retains the branch and commits
after a working copy's folder is deleted. The Git registration for the
folder may still contain staged changes. Unstaged and untracked files
can only come from the original folder or a backup.

If the assigned files and index are already installed after a stopped switch,
Highbay lets Git finish the branch switch. A partly installed checkout requires
review because Git cannot tell whether a working change came from the switch
or was written afterwards. Highbay leaves the files and staged versions where
they are. Save the affected work and return the copy to a clean checkout without
forcing a switch. Check the Builder copy again in Build or retry the Tester's
assignment after preserving the work.

A project has one open numbered build. The owner can add one or more ready
agreements to it by sending the latest accepted target ID. A new target stays
in the same numbered build and keeps earlier commits and existing working
copies. Workers move to the new target when they next take work.
When Highbay sees that a passing target has landed in Git, **Run checks again**
is available if its agreements changed no service, the project uses written
tests, and there is no open build. Eligibility follows the result that landed,
including when a later target in the same build added service work. A recorded
result stays in Merged if Highbay cannot establish eligibility or cannot read
one of its exact agreed revisions.

The action starts a new build at the current project commit with the same
agreements. Highbay reads the agreed design and checks that the commit has
matching project and `eval` modules, the generated service inventory, and the
command folders that inventory declares. If an input is missing, Highbay
refuses the action before saving a build. Restore the named files or check out
a commit with those files, then select the action again. The Tester generates
the suite command after the build starts. [Build controls](#build-controls).

**Required tests.** For a build with a Tester, Highbay writes the test
module's Story table, `eval/design/story_tests.go`, which declares one scenario
per finished flow of the saved Story, and generates `eval/gen/` against the
base commit `g0`, including `eval/gen/topology/cluster_gen.go` and the
[evaluator command](#system-test-module). For example, a finished
flow `auto_triage_and_rollback` requires scenario `auto_triage_and_rollback`
and the hook method `AutoTriageAndRollback`; a flow key such as
`rollback-requires-approval` gives scenario `rollback_requires_approval` and
hook `RollbackRequiresApproval`. Its `required_tests` entry also lists the
flow's example IDs. Unfinished flows require none; with no finished
flow, the test program must still build. Highbay writes the table and the
generated code when `get_test_writer_assignment` marks an assigned build's
assignment read (at report 0) and again at each report, generating with the
table it renders in place of whatever the Tester left at that path; the
Tester leaves that file as it is. A generation that fails writes neither the
table nor the generated code, so the copy stays as it was; only a symbolic
link at the table's path is replaced by the table first. When that marking
read cannot write them, a cause the Tester can fix, such as a test module
design that does not compile, sets the tests to `needs_changes` with that
finding, at report 0. Any other cause sets `could_not_run`, with a reason that
says what failed (the preparation's time limit, a download of the module's
dependencies that fails outside the Tester's changes, the generator and its
phase, or writing the generated folder into the copy; for any other cause,
the reason points at the server's trace). The build's `tests.preparation`
is the recovery Highbay offers: what to fix and what to do next, decided on
each read:

- `repair` is `none`, `dependency_download` (the test module's `folder` and a
  `command` that shows Go's error when run there; it uses the caller's own
  environment, so a download that works there does not prove Highbay's
  works, and Go can rewrite that folder's `go.mod`), or `working_copy` (the
  Tester's working copy `folder`, which must be writable with free disk
  space).
- `next` is `prepare_again` (the owner calls
  [`prepare_tests_again`](#build-controls) with its `target_id` and
  `attempt`), `resume_first` (the build is paused; resume it first), or
  `confirm_stopped` (Highbay could not confirm that the preparation's Go
  commands stopped and kept their files: the owner checks that they ended,
  then [confirms](#confirm_check_stopped) with `op_id`, and Highbay prepares
  the tests again).

A failure saved before v0.5.0 keeps its reason and has no `preparation`: its
`step` says this version cannot prepare the tests again, as
[Project state across updates](#project-state-across-updates) explains.

A server stop while the tests are being prepared saves no verdict: the
Tester's next `get_test_writer_assignment` after the restart prepares them
again. When only the Tester is assigned, Highbay verifies the base commit
`g0` once it accepts the tests.

**Limits and recovery.** Initial setup and preparing required tests each have
a five-minute limit and continue if the page closes. When a build has already
been saved, **Retry build setup** retries incomplete preparation on that target.
If setup is ready and an assigned terminal is unavailable, **Start the
agents** retries launching workers. Existing copies stay where they are until
the worker reads its assignment. The next test report prepares any required
tests that an interrupted read did not finish. Highbay continues an accepted
target preparation when it restarts.

<a id="start_build"></a>

### `add_to_build`

`POST /build/target`. Send the first one or more entries of the workspace's
`ready_agreements` in the order shown. Each entry names a change and its exact
agreed revision. Send `base.kind: no_open_build` to start, with optional worker
choices, or `base.kind: current_target` with the latest accepted `target_id`
to add to an open build. The workspace list determines the order you can
submit. Add checks compatibility with the selected build's project source and
dependencies.

The server checks that the selected design still incorporates the earlier
agreements and saves the full new target before preparing its branches and
assignments. The reply is `BuildTargetProgress`. It contains the accepted
target, its setup outcome and whether work is paused. A stale request returns
`target_changed` (409) with the current target when one exists. The owner can
review it without confirming the agreement again. Unreconciled designs return
`unprocessable` (422).

When adding to a build with a prepared base, Highbay checks the project and
Builder dependencies against the group's last agreement before saving a
target. If the build's project `go.mod` is incompatible, Add to build
returns `design_changed_outside` (409). The owner can reopen the current
Build and its files, and find the selected agreements under Waiting requests.
If Highbay cannot read the dependency files, the owner can retry.

Highbay starts nothing while it can't read the project's build history, and it
leaves that file where it is. If the file is damaged, Add to build returns
`conflict` (409) and names [`highbay reset`](#highbay-reset). If the file
couldn't be opened this time, it returns `unavailable` (503), and the owner can
retry.

An agreement that changes an existing program can be built only on the project
history where the owner reviewed that program. If the project was switched to
an unrelated branch, starting a build returns `conflict` (409), even when the
files match, and saves nothing. [`resume_build`](#set_build_paused) does the
same for a paused build. After switching back to a branch that contains the
reviewed commit, repeat the action. An open build keeps the commit it started
from, so an agreement reviewed on another history waits until that build is
merged or dropped.

A separate drawing review is built by itself on the original branch at
its approved commit and keeps that commit's manifest files. Starting or
resuming it on another checkout returns `conflict` (409) with the required
branch and commit. The request saves no target and leaves any paused
Build available. The original proposal's **Architecture review** shows
how to continue on the current checkout if the original branch has
advanced. [Drawing review and pause](HOW_IT_WORKS.md#what-a-build-adds).

During first use, a new build starts only from a commit whose first-use
checks pass when the build is saved. Otherwise the call returns
`unprocessable` (422) and names where to go next: Discover for the
repository checks, or the change's own page when only the change's Start can
finish the checks or review the existing imports. When the commit changes
after the call read the checks, the call returns `conflict` (409). Adding to
an open build and replaying an accepted request are unaffected.

<a id="set_build_queue"></a>
<a id="set_build_paused"></a>

### Build controls

These operations belong to the project owner. A control that names a target
compares it with the latest accepted target, including one still in setup.

| Action | Request | Result |
| --- | --- | --- |
| `pause_build` | `POST /build/target/{target_id}/pause` | Paused target progress and any attached workers still running. Highbay stops managed workers and keeps their working copies. |
| `resume_build` | `POST /build/target/{target_id}/resume` | Resumed progress. If the project moved, Highbay checks the agreed design and any conflicting project dependency edits before accepting a successor. A dependency conflict returns `conflict` (409) with the file and commit and leaves the build paused. |
| `finish_build_setup` | `POST /build/target/{target_id}/finish-setup` | Progress on the same target after retrying its saved preparation. |
| `start_build_workers` | `POST /build/target/{target_id}/start-workers` | Target progress after starting missing workers for the ready build. |
| `set_aside_change` | `POST /build/set-aside` with the exact agreement and its observed placement. | What this request did to the open build, decided when Highbay saved it: `ended` (no earlier agreement stayed, so the build ended and kept its working copies and commits), `stays_open` (the build keeps its earlier agreements; this does not say whether its agents are working), or `unchanged` (the agreement was waiting or already set aside). Setting aside an older agreement only takes it out of the build. The newer agreement stays where it is, waiting or set aside. A refusal means nothing was saved. The page reads the workspace again for the requests and builds shown now. |
| `restore_set_aside_change` | `POST /build/set-aside/restore` with the exact agreement. | `204 No Content` confirms the agreement was restored. `409` means it is no longer set aside or a newer agreement replaced it, and nothing changed. Read `/workspace/overview` to see its current placement. |
| `run_checks_again` | `POST /build/target/{target_id}/check-again` with an ID from `checkable_merges`. | A new checks-only build at the current project commit. The earlier merge stays visible. |
| `prepare_tests_again` | `POST /build/target/{target_id}/tests/prepare-again` with the `attempt` from `tests.preparation.next`. | `204 No Content`: the Tester's assignment is unread again, and the Tester's next read prepares the tests. `409`, and nothing changed, when that failure is no longer the build's current one, for example after another page prepared the tests again, or when it cannot be prepared again now, such as while the build is paused; the message then gives the build's current step. |

**Run checks again** opens a checks-only build, **Retry build setup** saves
the retry, and **Check again** saves the check's result before each answers,
so an error reply from one of them can follow a change to the build:

- A `fault` (`500`) means the action may have changed the build. Where
  Highbay knows what took effect, the message says so and what is at risk,
  for example "Highbay retried this build's setup, but a disk error means
  restarting this computer can undo it.", or "Highbay couldn't read the build
  after this action."
- From **Retry build setup**, `target_changed` (`409`) means another action,
  such as **Add to build**, replaced the build's target, even after Highbay
  saved the retry. Build reads the workspace again and shows the current
  target. From **Run checks again**, the same change after the checks-only
  build opened answers a `fault`.
- From **Check again**, a `conflict` (`409`) can follow a saved check, as
  [`check_build_working_copy`](#check_build_working_copy) describes.
- Any other declared refusal, such as `unavailable` (`503`), shows the
  server's message, which says why.

After a fault, or a lost or unreadable reply, to **Run checks again**,
**Retry build setup** or **Check again**, Build reads the workspace again and
never repeats the press. It shows the server's message under the pressed
control while that control is still shown, and as the build's notice once it
is gone. A message about **Run checks again** names the merge by its requests.
Without a message, Build says it couldn't confirm whether the action ran,
until the build shows what happened. Check the build it shows and use the
action it offers. For example, a finished setup refuses another retry with
"Setup is already complete for this target.", and an open build refuses
**Run checks again** with "Finish the open build before running these checks
again."

After **Run checks again**, Build follows the build the press started once
the workspace read shows a build with the merge's agreements in the same
order:

- After a confirmed reply, that build must also be the target the server
  accepted. A target replaced since the reply is not followed.
- After a fault, or a lost or unreadable reply, a matching build shows that
  the merge's checks are running, not which tab started them, and Build
  opens it.
- A build another tab opened for other changes is never followed, and Work
  stays open.
- When the read fails, Build opens the accepted target of a confirmed reply,
  and nothing after a fault or a lost or unreadable reply.
- A declared refusal shows the server's message and opens nothing.

During setup, Add can accept an Agreement that uses the pinned project's
`go.mod`. If the Agreement needs the staged dependency comparison, Add
asks the owner to try again after setup finishes and leaves the target
unchanged. If setup stopped, **Retry build setup** runs the preparation
again. Adding a compatible Agreement or setting one aside keeps the stopped
step and its reason on the latest target. Resuming a paused Build or restarting
Highbay leaves that setup stopped.

Setup stops if the working copy's folder is missing and Git still has its
registration. That registration may contain staged work or still belong to
a folder moved outside Git. If you moved the folder, return it to the named
location and select **Retry build setup**. If Highbay can't check the
copy's folder or its Git registration, setup stops without a working copy
review and asks you to check that Highbay can read the project and its Git
files before **Retry build setup**. The server trace of the setup records the
error. If the build shows an [interrupted branch update](#interrupted-working-copy-updates), open its
working copy review for the actions currently available.

If Highbay could not confirm that its Go commands stopped, it keeps their
files. The person running Highbay checks that the commands have ended before
choosing **Retry build setup**. This includes rechecking a checked slice
carried onto the new target; the slice keeps its earlier check. The stop
holds only once it is saved: if that save fails, a restarted Highbay continues
the preparation and runs its Go commands again.

### `defer_proposal`

`POST /changes/{change_id}/defer` with the exact proposal's `request_revision`.
`204 No Content` confirms the proposal was kept for later. Read
`/workspace/overview` to see its current state.
After **Not now**, the proposal and its questions leave **Needs you**. The
proposal stays in `designing` with its exact revision and `deferral`.
Review readiness is still reported by `ready_proposals`. Saving an answer
or a newer proposal clears the deferral. A revision that already changed or
was agreed returns `conflict` (409).

### `drop_build`

`POST /changes/{change_id}/build/drop`. **Input:** `change_id`, `started_at`
(RFC3339). **Output:** `ChangeBuild` (`change_id`, `drafted_before_drop`,
`build` with `taking.state == "dropped"` and `kept_branches`).

Marks the open build
`dropped` when its `change_id` and `started_at` match. This applies to a
`building`, `passed`, or `merged` build. Records the build's branches that already hold commits beyond
its starting commit in `kept_branches` (`highbay/build-<n>`,
`highbay/tests-<n>`, and for a system every `highbay/base-<n>-g<k>` and
`highbay/build-<n>-<service_key>` branch). A service's editing branch may still
be on an earlier base when Highbay retained a passing recheck separately.
Drop leaves both the editing branch and the retained check intact. It stops
that build's workers, refuses their tools with
`no_build`, and causes the next [`refresh_story`](#refresh_story) to remake
`.highbay-draft` from the project folder. The dropped build no longer blocks starting another build,
but an agreement drafted before the drop still cannot be built. The Architect
refreshes the draft and revises the change, then the user adopts that revision;
[`get_build`](#get_build) reports this condition as `drafted_before_drop`. Other
start checks still apply.

An [interrupted working copy update](#interrupted-working-copy-updates)
continues to hold that copy after Drop. The project owner can open its
review in Project and release the copy after the affected paths agree with
its branch.

| Refusal | HTTP | Recovery |
| --- | --- | --- |
| `not_found` | 404 | No card has this `change_id`, or the project has no open build. |
| `build_changed` | 409 | The open build (`OpenBuildRefusal`) belongs to another change or has a different `started_at` than named. |
| `conflict` | 409 | The build was already dropped. |

### Judging reports

Highbay, not the Tester, decides whether the tests count. Each
[`report_tests_finished`](#report_tests_finished) raises the build's report
number and wakes the server's report checker, which judges the working copy
against the build's saved Story:

1. It checks that `.highbay-tests` is on `highbay/tests-<n>` with no Git
   operation in progress and copies the copy's files, as a commit would hold
   them, into a private snapshot. It holds the copy's Git index lock while it
   reads the copy, so a Git command there that would change the index, such
   as `git switch` or `git add`, fails with Git's `index.lock` error until the
   read ends. When the copy's index is already locked, here or in step 2,
   the verdict is `could_not_run`: a Git command, another tool or Highbay may
   be changing the index. Its step is to wait for that work to finish and ask
   the Tester to report again, and to remove a lock that stays only after
   confirming which program created it and that its work has ended. It then
   checks that only files inside the test module changed
   since the commit the tests branch started from (`g0` for a system) and
   that the snapshot holds no `go.work` or `go.work.sum` file. Either finding
   comes before anything is generated or written into the copy. The Tester
   restores the files it names, or deletes the workspace file, and reports
   again, and that report writes the required tests.
2. It writes the required tests into the snapshot from the Story,
   regenerates the generated folder there, and writes the same files into
   `.highbay-tests`. Like the Tester's read that marks its assignment read,
   it first removes any `.highbay-gen-*` staging folder that a write cut short
   by a server's death left in the test module. An entry with such a name
   that is a link, a file, or a folder holding anything but a generated `gen`
   folder is the Tester's and is left alone. Highbay writes into the copy
   only while it holds the index lock again, and only if the copy is still on
   `highbay/tests-<n>` at the commit the snapshot read, with the same changes
   staged. A refresh of the index that changes no staged entry passes.
   Otherwise nothing is written into the copy. A copy off its branch, or one
   that stages other changes, for example after a `git add`, gets a
   `needs_changes` finding. A branch that points at another commit gets
   `could_not_run`.
3. It downloads the module's dependencies, builds the
   [evaluator command](#system-test-module) (10 minutes), and lists its
   scenarios (60 seconds). No lock is held while the generator, the build or
   the listing run. The build and the listing run as ordinary
   processes with your file and network access, each in its own process
   group that the check stops; a process that starts its own session leaves
   its group and keeps running. The whole judgment has 15 minutes. The check
   reads the commit `highbay/tests-<n>` points at when it starts, and checks
   and records the copy's files on top of that commit only. Before
   recording an acceptance, it also checks that this commit descends from
   the commit the tests branch started from without commits from other
   builds' branches. If the branch points at another commit by the time
   Highbay records, for example because someone committed on it during the
   check, Highbay records nothing and leaves that commit in place. The
   verdict is `could_not_run`, with the step to have the Tester report
   again, and the next check starts from the branch's new commit.
   For a system, generation stages the base commit's design and generated
   contracts beside `eval/`, and the test program compiles against the base
   commit's design and generated code only, without any service's
   implementation, so the tests cannot import one.
4. Its verdict replaces `reported` and marks the Tester's assignment
   unread:
   - `needs_changes`, with findings, such as a missing hook method, a file
     changed outside the test module, a scenario tagged `holdout`, a module
     that does not declare exactly one evaluation suite, or a build or
     listing that ran out of time (when building hits the 10-minute limit, the
     finding says `The test program did not finish building within 10 minutes. Report again: the retained build cache can reuse compilation that completed. If it still does not finish, make the test module build faster, for example with fewer or smaller dependencies.`);
   - `accepted`: Highbay commits the tests on `highbay/tests-<n>` and starts
     verification once the candidate is assembled;
   - `could_not_run`: a cause the Tester cannot fix, with the step and
     `next_actor`, who takes it: `user` (confirm in the paused check notice,
     fix what the reason names, or, when the tests could not be prepared,
     prepare them again on the same build as `tests.preparation` says),
     `highbay` (Highbay still holds the earlier check's files), or
     `test_writer` (Highbay gave the Tester its assignment again and checks
     its next report).

<a id="branch-switches-during-a-check"></a>

Highbay sees a branch switch in `.highbay-tests` only through what Git has
written. `git switch` writes the other branch's files and index, releases the
index lock, and only then points the copy's `HEAD` at the other branch.
Highbay reads the copy's branch, the commit it points at and the changes
Git's index stages when it reads the copy. It writes or records only after
confirming them again under the index lock. Suppose a switch has written the
files and the index, but has not yet moved `HEAD`, both when Highbay reads
the copy and when it confirms them again. The copy then looks like the other
branch's files staged on purpose on `highbay/tests-<n>`. Highbay accepts
that as the Tester's work: it writes the generated files beside those files,
and an accepted report records them on the tests branch. The switch can also
move `HEAD` after that last confirmation, while Highbay writes or records,
so the copy ends up on the other branch with what Highbay wrote. A report
refuses such a copy before anything is generated or written when the two
branches differ outside the test module. The Tester's first assignment read
has no such check. Finish any branch switch in `.highbay-tests` before
reading the assignment or reporting.

Highbay checks a report only in the working copy it was made in. When it
accepts a report, it keeps two folders open: the copy's folder and the
folder Git keeps for that copy in the project's `.git/worktrees`. They stay
open until the report has its verdict, a newer report or the end of the
build replaces it, or the server stops. Before it checks or records the
report, Highbay confirms that `.highbay-tests` still opens those folders. A
folder put at that path in the meantime and left there is found at the next
confirmation, even an exact copy with the same `.git` file, branch and files,
and Highbay records nothing from it:

- If the copy's folder is away from its path while Git still registers it
  there, the verdict is `could_not_run`, with the step to return the folder
  and report again.
- If the copy's folder could not be opened at its path during the check but
  is back there when Highbay confirms it, the verdict is `could_not_run`,
  with the step to keep the folder in place and report again.
- If the copy was replaced, because another folder is at the path or Git no
  longer registers the copy there, the verdict is `could_not_run`, with the
  step to have the Tester check the tests in `.highbay-tests` and report
  again.
- While the owner reviews the Tester's copy, **Check again** keeps the review
  in both cases. For a folder away from its path, it asks the owner to return
  it. For a replaced copy, or a report waiting from before a restart, it saves
  the report's `could_not_run` verdict.
- While a report waits and nothing is at `.highbay-tests`, build setup does
  not make a new copy there: it refuses until Highbay has saved the report's
  verdict. While the owner reviews the Tester's copy, setup names that
  review's **Check again**, which saves it.

Highbay keeps those folders open only while it runs. A report still waiting
after a restart has no open folders, so nothing shows which folder it was
made in. Highbay does not open, prepare, check or write `.highbay-tests` for
that report. It saves the report's `could_not_run` verdict, `Highbay couldn't
verify the folder this report came from, so it didn't run the checks.`, keeps
its coverage statements, and gives the step to return the copy to
`.highbay-tests` if it was moved, then have the Tester check its tests and
report again. A report whose earlier check's commands may still run waits
for the owner to [confirm they stopped](#confirm_check_stopped) instead.

Git itself opens the copy and its folder in `.git/worktrees` by their paths.
Highbay confirms both folders just before each Git command, and again after
the reads whose paths a verdict names, such as the copy's uncommitted files.
It writes its own files, such as the generated tests and the index lock,
through the folders it keeps open. Before recording, it checks the staged
entries recording would drop in the index file it opens through the kept
folder in `.git/worktrees`, so they are that folder's. The shared part of a
split index is still read by its name there. A folder swapped in just before
one Git command and swapped back before the next confirmation goes
unnoticed, and that command reads the folder swapped in.

When Highbay cannot confirm that a report's commands stopped, it keeps the
files they may still use and tries to save `could_not_run` for that report,
even during shutdown. The earlier operation still holds the Tester copy if
the verdict could not be saved or another report or Build replaced it. An
automatic retry can reuse the copy once Highbay has established that the
earlier commands stopped. Otherwise the owner uses
[Confirm commands stopped](#confirm_check_stopped). After cleanup, Highbay
offers the current Tester their assignment again. The Tester submits a fresh
report to start the next check.

Highbay never shows the output of the dependency download, which may hold
proxy settings, so it decides whose failure a failed download is from what it
can compare. When the test module's `go.mod` and `go.sum` are those of the
copy's base, or the base's own cannot be downloaded either, the check could
not run. The step names what to check on the machine running Highbay: the
download keeps only `PATH`, `HOME` and Go's module settings, such as
`GOPROXY` and `GOPRIVATE`, from the environment `highbay` was started with,
and not `HTTPS_PROXY` or the SSH agent, so a download that works in another
terminal does not prove Highbay's works. When the base's lists
download and only the Tester's changed ones do not, it is the Tester's finding, which names the base commit. A module the Tester
added that exists but cannot be reached from where Highbay runs reads the same
as one that does not exist, so that finding also says to tell the user when
the download works in the copy. The writing of the required tests on that read
decides the same way when generation fails while loading the module's
dependencies.

Every acceptance carries `not_judged`, always the sentence `Highbay checked that
these tests build into the generated test program and declare every required
scenario; it did not judge what they assert.` The user reads the tests before
merging them.

One judgment runs at a time, in the project's turn. A report that arrives
during a judgment makes the server discard that judgment's verdict and judge
the latest report next. Stopping the server ends a judgment without saving
it. The next server does not run the checks of a report still waiting when
it starts: it saves `could_not_run`, as described above for a report waiting
after a restart, or first waits for the owner to confirm an earlier check
stopped. A verdict that could not be saved is judged again a minute later,
and when a build could not be read at all, at a start or before a judgment,
the checker reads the builds again a minute later. Each is tried up to three
times in a row; after that the build stays `reported` until the next report
or server start. Findings contain no absolute path.

### `get_build`

`GET /changes/{change_id}/build`. **Output:** `ChangeBuild` (`change_id`,
`drafted_before_drop`, `build`).

This read can check Git to determine whether the build has been merged.
The supervisor owns worker cleanup after a merge or drop.

`drafted_before_drop` reports one precise admission condition for the current
agreed revision: its saved record of how the design was drafted predates the
current actual drop, so `add_to_build` can refuse that revision. It stays true while a
proposal waits, including a refreshed proposal, and becomes false once the
user adopts a revision drafted after the drop, even if `request_revision`
stays the same. To recover, the Architect calls `refresh_story` and `revise_change`
from that refresh, then the user adopts the revision. It is false without an
agreed revision or saved record of its draft. False does not guarantee the
other start checks will pass; `add_to_build` rechecks concurrent changes. `drop_build`
returns the same required fact in its `ChangeBuild` result.

`build.state` is `started` when the change has a usable open build.
With no usable open build, `merged` identifies the latest recorded landing for
the current agreed revision, including its target and passed run.
`not_started` means neither applies. The `started` result carries:

| Field | Meaning |
| --- | --- |
| `request_revision`, `started_at` | The revision built and when. |
| `in_force` | `true` while that revision is the agreed one, including while a proposed revision waits; `false` when adoption or confirmation changes the agreed `request_revision`. Adopting a refreshed draft with unchanged content can keep it `true`. The build is not redone by itself: its Builder and Tester continue on the build's revision until the user updates or replaces the build. |
| `taking` | How the open build stands with the project folder's branch: `building`, `verification_unreadable` when damage makes the current result unknown, `passed` (with `run_id`, `candidate_commit`, `candidate_branch`, `tests`, and `base_in_branch`), `merged` when Git already holds the passed run, or `dropped` (with `kept_branches`). |
| `approval` | The approval of this build's own `request_revision`, also after a newer agreement: `none` before approval, `verified` when the recorded approval still has matching evidence, or `evidence_unreadable` when the approval remains on record but its run cannot prove it. |
| `early_agreement_review` | The waived review of this build's Agreement, even when a newer Agreement is in force. `proposal_revision` names the proposal the Skeptic inspected. `reported` indicates the review was submitted. `late_findings` records those observations, with an empty array after a completed review that filed none. The workspace verdict reports this same review. Validate reads independent review evidence for all Agreements the selected run checked. |
| `required_test_count` | Finished flows in the saved Story; `0` means no test was required. It counts entries; it does not judge what the tests assert. |
| `required_tests` | Required for every caller: one `RequiredTest` per finished flow in the saved build Story, in declaration order (`story`, `flow_key`, `scenario`, `hook`, and `example_ids`, the flow's example IDs, when it declares any); empty when none. Later agreement edits do not replace this list. It names requirements, not a mapping from findings to tests or proof of evaluator coverage. |
| `base_generation`, `slices` | For a system's build: the current base commit's generation `k` (`highbay/base-<n>-g<k>`), and one entry per affected service (absent for a build that is the Tester's only), described below. |
| `builder` | `read` (whether the Builder read its assignment), plus optional `branch` (`highbay/build-<n>`), `head_commit` (in `get_build` while `taking` is `building`: the commit `highbay/build-<n>` points at once it differs from the starting commit, which for a system is the assembled commit; omitted in other states—a passed build records its verified `candidate_commit` in `taking`), `last_check_passed` and `last_check_at` (outcome and completion time of the latest completed `check_project` for this build on the Builder's working folder, committed or not; independent of `head_commit`). |
| `test_writer` | `read`, `report` (0 until the first report, one more with each) and `tests`. |

Each entry of `slices` (`BuilderSliceProgress`) has:

| Field | Meaning |
| --- | --- |
| `service_key` | The Goa service key. The Builder assignment names its implementation directory. |
| `state` | `active` (a Builder owns it), `queued` (it waits for a Builder), `needs_changes` (a failed check or carry finding is open) or `checked` (its committed branch passed `check_project`). |
| `worker_handle`, `branch` | The Builder that owns or finished it, and its branch `highbay/build-<n>-<service_key>`. |
| `base_generation` | The base commit generation the slice is on. |
| `slice_commit` | The checked commit, when `checked`. |
| `last_check_passed`, `last_check_at`, `finding_count` | The latest `check_project` of the slice and the number of open findings. |

`required_tests` also appears in other responses carrying `StartedBuild`,
including build start and drop. Regenerate validating clients for this required
field and update the server and embedded page together. Existing saved builds
need no conversion; the server derives the list from their saved Story.

When `taking.state` is `verification_unreadable`, the build remains open and
its target stays available. Choose **Check again** in Build or call
[`verify_build_target`](#verify_build_target) to run verification on that
target's saved candidate. The damaged run remains in the history. If you
already approved the unreadable run, approve the fresh passing run to
restore `approval` to `verified`.

`taking.state` becomes `merged` when the project folder's checked-out branch
holds the commits of one passed run: the Builder's commit and, for written
tests, the tests commit. Stored evaluator tests are never merged. Each commit
counts when it is in the branch's history or a squash commit holds every file
it changed as that commit has it. A merged build no longer blocks starting
another build; `add_to_build` still checks the current project and agreements.

`tests.state` is `not_used` (stored verification settings), `assigned`,
`reported`, `needs_changes` (`finding_count`, never the text), `accepted`
(`commit`, `not_judged`) or `could_not_run` (`reason`, `step`, and at report 0
`preparation`); each verdict carries `checked_at`. A build started with only the Builder is usable while
verification settings are stored. If those settings are removed, the owner
can supply tests and start a build for a current agreement that has yet to land.

### `get_test_findings`

`GET /changes/{change_id}/build/findings`. **Output:** `TestFindings`
(`change_id`, `request_revision`, `started_at`, `report`, `checked_at`,
`findings`).

Returns the findings while the tests are `needs_changes`, with the build
and the report they belong to (`report` is 0 when
the problems were found while writing the required tests, before any report).
`conflict` (`409`) in any other state, naming it; `not_found` when there is no
usable build.

<a id="get_builder_assignment"></a>

### `get_builder_assignment`

**Transport.** MCP tool with no arguments or `GET /assignments/builder`.
Highbay uses the authenticated Builder's handle and the project's open build
to find its work.

| Outcome | What the Builder sees |
| --- | --- |
| `assigned` | The current checkout and the work to implement and check. |
| `repair` | The current checkout with the findings this service needs to fix. |
| `waiting` | The build and what it is waiting for, such as sibling slices, accepted tests, verification, or the person's review. |
| `dropped` | The withdrawn assignment. Stop editing and leave the existing work in place. |
| `replaced` | The earlier assignment and the build that superseded it. Stop work on the old branch and read the new assignment. |
| `no_work` | The open build has no work for this Builder. |

Follow `next_actions` when the response lists an operation. When the list is
empty, wait for Highbay's next notice in Project channel using the wake
instructions from your Chorus join. If you cannot read Project channel, call
`get_builder_assignment` to recover your work. A recovery read waits up to
30 seconds for actionable work or unread news. Undelivered answers to this
Builder's `ask_person` questions ride in `answers` on every outcome,
oldest first and empty when none await delivery; an arriving answer ends
the wait with the outcome unchanged.

Highbay joins the working copy to the assigned branch and marks the assignment
read when the reply is ready and the Builder's call is still open. If the
call ends before that point, the next read can still receive the assignment
and any pending repair notice. Use the returned `working_folder`, `branch` and
`base_commit`. Work only in that copy and run Go commands with `GOWORK=off`.
The assignment includes the saved answers, examples, preserved behaviors,
and the status of the written tests.

For a Studio slice, `service_key` names the service whose
implementation the Builder can edit. `implementation_dir` names it relative
to the working copy. When this service has an existing project-owned command,
`writable_command_dir` names the package whose project-owned files the
Builder can edit. When it is `.`, the command sits at the module root beside
repository files, so only the files Go builds into that package are editable:
Go sources and tests for any platform, cgo and assembly sources, and `.syso`
objects. `README.md`, `AGENTS.md`, a `Dockerfile` and other root files stay
read-only. `highbay_generated_files` lists the read-only files
Highbay generates in these assigned directories, sorted by path relative to
`working_folder` and read from `base_commit`. For example, a generated
client appears in the list. A project-owned `dependencies_gen.go` stays
editable even if it still carries its original generated header. The
`gen/` directory is also read-only. `read_only_packages` lists directories
in that service whose files the agreed design imports. If the work requires
changing one of those inputs, report it to the Architect as a Design update.
The copy joins its slice branch or
rebases onto the updated base if clean. Each `agreements` item names the
exact saved change and revision in the published target. It includes the
authorized commitments on Flows involving this service and counts the other
commitments. Pass that item's `change_id` and `request_revision` to
[`get_studio_snapshot`](#get_studio_snapshot) for the overview, then read
the complete design in pages with [`read_design_detail`](#read_design_detail)
for that exact target.
Repair findings include open carry findings, the latest failed slice check,
and public reasons from the verification attempt that reopened this slice.
Private checks contribute only a general reason.

| Refusal | When |
| --- | --- |
| `copy_off_branch` (`409`) | The working copy has a Git operation in progress, holds uncommitted files Highbay will not move, or could not be rebased onto a new base commit without conflict; the message names the step, such as committing the service's changes or running `git rebase`. |
| `working_copy_busy` (`409`) | Another operation is using the working copy, its files or checked-out commit changed while Highbay switched branches, or a new build started. |
| `working_folder_missing` (`409`) | The working folder is missing or not a directory. |

### `get_test_writer_assignment`

`GET /assignments/test-writer`. **Input:** none. Highbay derives the
tester's work from the signed-in session, so the Tester never names a
change. **Output:** `TestWriterAssignmentOutcome`: `work`, whose `state`
says what happened, `next_actions`, the calls that are valid next, and
`answers`, the person's undelivered answers to this test writer's earlier
`ask_person` questions, oldest first and empty when none await delivery.
The read returns at once when the outcome needs the Tester (unread work or
a verdict) or an answer awaits delivery; otherwise it waits up to 30
seconds for work to arrive or a verdict to land, then returns the newest
outcome. An arriving answer ends the wait with the outcome unchanged. An empty `next_actions`
means the Tester waits for a notice in Project channel. Once the Tester
joins the channel, Highbay posts notices for new work and unread
verdicts. The Tester follows the wake instructions that Chorus returns
when it joins.

| `work.state` | Meaning |
| --- | --- |
| `assigned` | The complete assignment in `work.assignment`, including when the owner has confirmed a stopped check and cleanup has finished. `next_actions`: `report_tests_finished`, `report_progress`. |
| `findings` | The assignment material again, with `progress` `needs_changes` and the findings text. Same `next_actions` as `assigned`. |
| `reported` | Highbay recorded the latest report and is checking it. `next_actions` is empty. |
| `accepted` | The check accepted the tests: `commit` and `checked_at`. `next_actions`: `report_progress`. |
| `could_not_run` | The check could not run. Read `reason`, `step`, and `checked_at`. `next_actions` is empty. |
| `dropped` | The user dropped the build before a verdict. `next_actions` is empty. |
| `replaced` | This cycle was superseded by a newer build (`replacement_change_id`, `replacement_request_revision`) before its verdict was read. `next_actions`: `get_test_writer_assignment`. |
| `waiting` | The build has an assignment or findings, and Highbay waits up to 30 seconds for the material to become available. The reason is `owner` when the person must resume a paused build or `target_setup` when target setup must finish. `next_actions` is empty. |
| `no_work` | No work for this session yet (`reason` is `none_yet`). `next_actions` is empty. |

Only `assigned` and `findings` carry material, in `work.assignment`
(a `TestWriterAssignment`):

| Field | Meaning |
| --- | --- |
| `request_revision`, `in_force`, `progress` | As in `get_build`. |
| `working_folder` | The project's folder inside the Tester's `.highbay-tests` working copy on `highbay/tests-<n>`. |
| `design_source`, `stories` | The design and Story as agreed at the built revision; later revisions do not change them. |
| `answers` | Each question of the agreed revision with the option the user confirmed (`id`, `question`, `answer`), in question order; empty when the revision asked none. |
| `examples`, `preserved_behaviors` | The revision's confirmation examples and preserved behaviors, exactly as the user confirmed them. |
| `required_tests` | One entry per finished flow: `story`, `flow_key`, `scenario`, `hook`, the flow's candidate `example_ids` (on a system's build) or every example ID (otherwise), and the candidate `question_ids` (the flow's Decision answers on a system's build, every answer ID otherwise). The Tester chooses which candidates its coverage statements name. |
| `findings` | The text of Highbay's findings while `progress` is `needs_changes`; empty otherwise. |

The build saves `answers`, `examples` and `preserved_behaviors` when it
starts, so a revision proposed or adopted later does not change them. The
Tester may not read the change with `get_change`, so these fields are
how its tests learn what the user agreed: the tests must hold the service to
them as well as to the Story's flows. For example, when the user answered
"Autonomous staging + gated production" to whether staging rollbacks require approval, a test checks that
`rollback_staging` runs without pausing while `rollback_production` pauses for `oncall` confirmation. Highbay's check of a report
confirms the required tests, not what they assert. Reading the assignment of
a build that holds no example, such as one saved by a `highbay` without these
fields, fails with `the build of change "<change_id>" holds none of the
agreed answers, examples and preserved behaviors; the user builds this change
again on the views page`.

On the first `get_test_writer_assignment` of a new numbered build, Highbay joins
`.highbay-tests` to `highbay/tests-<n>` at the commit the build's tests start
from, `g0` for a system (first committing any uncommitted files left on an
earlier `highbay/tests-<k>` branch onto that earlier branch). The Tester
writes the tests in `eval/` of `working_folder`, checks them with
`go build ./...` in `eval/`, which names any required method still missing,
and then reports. It leaves the Story table, `eval/design/story_tests.go`,
as it is: Highbay writes it from the agreed Story and generates `eval/gen/`
while preparing the first assignment read and again at each report.
Both steps refresh the selected outputs and keep other files under
`eval/gen/`. Highbay removes an obsolete file only when its bytes still
match a generated file in the build's base commit. If a file from an
intermediate generation causes a compiler error, inspect the named file,
move it out of the package if it is obsolete, and report again.
After changing the test module's design, the Tester
reports, and Highbay generates the module again. The Tester can also run
[`highbay gen -dir eval`](#hbay-gen) in `working_folder` first. That command
uses the local output record to identify obsolete files.
Highbay marks the cycle read when its material or verdict is ready and the
call is still open. If the Tester disconnects during preparation, Highbay
can finish preparing the copy and save the verdict. The next read can still
receive that result. After a stopped check is confirmed and cleanup finishes,
the reissued assignment stays available on subsequent reads until the Tester
submits a report. `get_test_writer_assignment` refuses when the material steps
fail: `copy_off_branch` (`409`), `working_copy_busy` (`409`) or
`working_folder_missing` (`409`). No work, a dropped build and a replaced
cycle are outcomes (`no_work`, `dropped`, `replaced`), not errors.

### `report_tests_finished`

`POST /assignments/test-writer/{change_id}/finished`. **Input:** `change_id`,
`request_revision`, `coverage_statements` (required array; `[]` means **Not
stated**). **Output:** the `reported` outcome of
[`get_test_writer_assignment`](#get_test_writer_assignment) (`work.state`
`reported` with `change_id`, `request_revision`, and `report`). It returns at once
with empty `next_actions`. The Tester reads the verdict after a notice in Project
channel.

Each statement has `scenario` (the exact declared test name), `question_ids`
and `example_ids` naming candidates from that scenario's `required_tests`
entry in the assignment (`question_ids` and `example_ids` there list every
ID the Tester may choose for that scenario), and `explanation` (what the
writer says its interaction or assertion exercises).
Both ID arrays are required, and at least one must name a requirement. One
scenario has one statement; a requirement may be named by several scenarios.
The server rejects duplicate or foreign requirement references before saving
a report. It checks scenario names against the test program it already lists,
including extra declared tests, without a second compilation or listing.
An unknown scenario produces a finding to correct the report statement.

Write the explanation as the interaction or outcome the person would see.
Highbay shows it in Validate and saves it in the merged design document.
Statements are the Tester's account; Highbay does not judge them. Missing
statements on older saved reports read as **Not stated**. The assignment keeps
the latest submitted statements for correction after findings or a check that
could not run. Build shows the accepted report's statements with the built
answers and examples. Approve keeps that same evidence for its selected run,
independent of later revisions, builds or reports; old runs and configured
evaluators without this evidence say **Not stated**. Existing test acceptance
and approval requirements remain in force.

Records `reported` for an accepted report, raises `report` by one, clears an earlier
verdict, returns at once and wakes the report checker.
If the server reports that it recorded a report but could not confirm disk
durability, read the current Tester work before sending another report. The
server can see the report and checks it once it can save its admission.

| Refusal | When |
| --- | --- |
| `invalid_coverage` (`400`) | A statement repeats a scenario or reference, names no requirement, or names a question/example outside that scenario's candidate IDs in the assignment. Nothing is saved. |
| `no_build` (`409`) | The open build was dropped. |
| `assignment_unread` (`409`) | The current assignment still needs a read, this report began before the assignment was reissued or before the build moved to a new target, or the assignment can be read and `highbay/tests-<n>` does not include the build's current base. Call `get_test_writer_assignment`, and report again only on an assignment it returns. Nothing is saved. |
| `copy_off_branch` (`409`) | `.highbay-tests` is not on `highbay/tests-<n>` or has a Git operation in progress. |
| `working_folder_missing` (`409`) | The Tester's working folder in `.highbay-tests` is missing or not a directory, including when it moves away while Highbay reads the report. Nothing is saved. |
| `conflict` (`409`) | The assignment is for another revision, the project uses stored verification settings, or an earlier Tester check still needs owner confirmation or cleanup. Also when the folder at `.highbay-tests` was replaced while Highbay read the report: nothing is saved, and the Tester reports again from the copy now there. |
| `not_found` (`404`) | No usable test assignment for this change. |

---

## Team supervision

The project server tracks each registered role's assignments, Herdr Core
terminal status, and Chorus connection. The browser sends messages through
Chorus and opens live terminals through the project server. An external coding
session may attach as the Architect (`guide`) and take terminal input in its
own client. If an Architect is already running in a project terminal, continue
with that Architect in Project channel. Highbay refuses an editor's attempt
to attach without a project terminal and keeps the running Architect
connected.

When the Architect restarts in a Highbay terminal, its replacement joins
Chorus under the same handle. The conversation keeps its history, and replies
waiting for the Architect are available to the new session.

Highbay requires the Chorus version named in
[Prerequisites](#prerequisites). When an agent joins the Project channel,
Chorus tells the session how it will receive the next message. Highbay
uses the same join instructions for all managed clients. Attached
sessions also follow the Chorus join result.

Highbay shows **Idle** (`waiting`) when the terminal reports a completed turn.
It can also show **Idle** when the terminal is visibly waiting in a foreground
Chorus watch. A watch in the background can coexist with **Working**. For a
session that reports no terminal status, Highbay also uses recent work and an
active watch to distinguish activity from a wait. An explicit sign-in request,
permission prompt, or question can need attention at any time. A generic
Architect error needs attention when the Architect still owes design work.

Assignments and terminal activity can change at different times. Highbay reads
assignments after terminal or swarm changes and every 30 seconds otherwise.
The Chorus view updates separately through a 60-second wait. Highbay posts
assignment notices once the recipient has joined the Project channel so the
notice is visible as unread and Chorus can deliver the wake.

Reading a notice or opening a checkout can leave the assignment unfinished.
Highbay can post one reminder per unfinished assignment during a server run,
judged the same way for every agent. The agent must first have the work: it
read through the first notice in the Project channel, opened the work
before that notice was posted, or received the work in the instruction
that launched it. Highbay then waits
until five minutes have passed since the work was first observed and since
the agent's last Highbay operation, with no operation in flight. A finished
prompt-and-answer exchange in the agent's terminal does not shorten or
lengthen the wait. A reminder points the agent to its current work read.
Chorus decides whether it can wake the session for the message.

The roles are `guide` (the Architect), `skeptic`, `builder` and
`test_writer` (the Tester). A system's build with parallel slices registers
one `builder` role per Builder, each with the `service_key` of its current
slice. The project saves client, model, and permission choices by role and uses them when
it starts a missing agent. A project with configured tests needs no Tester.
When no choice is saved, Highbay prefers, for the Skeptic, an agent family
other than the Architect's and, for the Tester, one other than the Builder's,
and reuses the only family installed otherwise.

### `get_team`

`GET /team` reads `team`, `channel`, `chorus_status`, `roles`, `saved_choices`,
and `dismissed_notices`. `chorus_status` is `connected` or `unavailable`.
Each entry of `saved_choices` holds the role's `client`, `program`, optional
`model` and `thinking`, and its `permission`, described under
[role controls](#role-controls).
Roles appear in `guide`, `skeptic`, `builder`, `test_writer` order, Builders sorted
by working folder. This read starts no processes and marks no assignments
read.

Once a live terminal finishes starting, a missing agent status appears as
`unknown` (Status unavailable in the browser). Highbay still shows `working`
while a Highbay operation the role called is pending, and `waiting` when the
agent's own Chorus watch holds its terminal or the open build needs nothing
from a Skeptic, Builder or Tester. A Chorus watch running in the background
can coexist with a turn, so it shows no wait. A report or a finished
operation says what the agent did, not what it does now, so neither shows
`working`. Activity shows such a role's last report as **Last report** with
its time, step and checklist.

| Role field | Values |
| --- | --- |
| `role` | `guide`, `skeptic`, `builder`, or `test_writer`. |
| `service_key` | For a Builder bound to one service's slice, that service. |
| `handle` | The role's Chorus handle. |
| `availability` | `running` for a live Highbay agent, `connected` for a session the user controls, `stopped` when the role can be started if eligible, or `unknown` when terminal evidence is unavailable. |
| `has_terminal` | Whether the browser can open the role's Herdr Core terminal. |
| `terminal_managed` | Whether the browser can interact with a Highbay-managed terminal, including one that has returned to its shell. |
| `state` | `not_started`, `ended`, `starting`, `needs_you`, `working`, `waiting`, `error`, or `unknown`. |
| `state_since` | UTC time for the current state when known. Uses the terminal's recorded transition time or when Highbay observed the change in the live terminal stream. |
| `attention` | `none`, `permission`, `question`, `auth`, or `unknown` for a terminal reporting a block without a prompt kind. |
| `assignment` | `unread` when the role owes a read, `nothing_owed` when a working role owes none, `no_work` when the build needs nothing from the role, or `unknown`. The Architect reads `no_work`. |
| `choice` | The role's saved agent choice, when set: `client`, `program`, optional `model` and `thinking`, and its `permission` (see [role controls](#role-controls)). |
| `active_change_id` | The Change Card the active role is currently working on, when Highbay knows it. |
| `activity` | Plain-English description of the active role's latest observed step while working. |
| `activity_since` | UTC time when Highbay started the operation described by `activity`, when known. |
| `observed_activity` | Short terminal status or foreground process name while the role is working, when the terminal provides displayable activity. |
| `channel_read_seq` | Highest project-channel message sequence number Chorus reports this role has read, when known. |
| `progress` | Latest checklist reported via [`report_progress`](#report_progress) by the program now running for this role, while the role is `working`, or `waiting` between turns of the build assignment the checklist belongs to. A new program, including one started in the same terminal, starts without it. A report accepted while Highbay could not tell which program made it never appears here. Activity shows any other report as the role's **Last report**. |

A role stays `ended` after Highbay removes its stopped terminal. Highbay reports
`not_started` when it confirms the role has no session and has no record of
an earlier one.

### `get_team_conversation`

`GET /team/conversation` reads the project's Chorus team, channel,
connection status, chronological channel and user direct messages, and
its optional pin. Every message includes its sender, sender role, target,
sequence within the target, text, and timestamp in Unix milliseconds.
A reply includes `reply_to`, the original message's sequence in the same
target. `recipient` says whom the message addresses, the way Chorus wakes
its readers: in the channel, every handle its text mentions, everyone for
`@all`, and the author of the message it replies to, even after that
message is no longer retained; in a direct-message thread, its owner. The
sender, you, and Highbay's own senders do not count. `recipient` is `one`
with that handle, `several`, or `none`. For example, `@all please review
this with @Skeptic` addresses `several`, and so does a reply to the
Builder that names the Skeptic. The page shows whether a message was read
only for a message with `one` recipient. New messages, answers to person
questions, and silent question dismissals advance `wait_for_changes`.

In a connected Chorus view, readable incoming posts carry
`incoming_generation`. The page can mark a displayed message's target,
generation, and sequence as seen. A message without `incoming_generation`
cannot advance that position.

### `send_team_message`

`POST /team/messages` posts the user's `text` (0–3,500 characters) and optional
`attachments` (1–5 files, each with `name`, `media_type`, and 1 B–5 MiB base64
`data`); at least non-blank `text` or one attachment is required (`422` when
both are empty). `to` accepts `team`, `guide` (the default), `skeptic`,
`builder`, or `test_writer`; with several Builders, `to: "builder"` also
needs `service_key` to choose one. Highbay resolves role mentions in `text`
to the project's Chorus handles. Use `@Builder` for one registered Builder,
or `@Builder(billing-v2)` for the Builder assigned to `billing-v2`. Use
`@Test repair` or `@Legacy cleanup` for that registered repository worker.
Highbay resolves these names when you send and returns `422` when one does
not identify a single worker. `@all`
addresses the channel's agents. Supply `reply_to` to reply to a message in
the channel. A team message with no mention or reply to a present agent
addresses the Architect. Highbay writes uploaded attachments as `0600` files
in `attachments-<project_id>/` and appends a list of their locations so coding
agents can read the files from disk. Highbay sanitizes the name shown in the
conversation and the name saved on disk. When a name needs shortening, Highbay
shortens its stem first if the extension fits the applicable limit. Highbay
removes files for a definite refusal and keeps files a possibly delivered
post might reference.

An addressed Architect starts when there is no active one. The Skeptic starts
when directly mentioned or when an `@all` message addresses a registered
Skeptic. Supply `guide_choice` to select the Architect's client, or let Highbay use the
saved choice or discover an installed default. One optional `context`
can ask the Architect to revise an existing Change Card (`refine_change`),
include answers (`revise_answers`), identify the subject of a design note
(`design_note`), or identify an architecture element
(`architecture_element`) or Story flow (`story_flow`). The two revision
contexts and the design note require `to: "guide"`. The architecture
and flow contexts can go to any recipient. Use `live_target` with `to: "builder"`
to ask a Builder to start or exercise a specific build. A `verification_failure`
context addresses the Builder assigned to a public failed check. A successful
request returns the posted message.
An invalid selection or context returns `422`, such as `service_key targets
only a builder worker` or `multiple service-scoped builders are registered;
specify service_key to message one`.

A `design_note` carries a `reference` to the design item and its original
`quotation` when the reference alone is insufficient. Send the person's
question or correction in non-blank `text`. Highbay preserves the quoted wording
and resolves recipient mentions only from `text`. The complete message must fit
in one 16,000-character Chorus message. If it does not fit, Highbay returns
`422` before posting or starting an agent, and the browser keeps the draft.

For `verification_failure`, send `to: "builder"` and the `run_id`, `check`,
and `builder` values returned for the open build's verification attempt. `check`
has the public `scenario_id` and the zero-based `check_index` in that scenario's
saved check list. `builder` identifies the repair assignment by `handle`,
`service_key`, and `generation`. Highbay checks that assignment at send time,
then posts to Project channel for that Builder. The post quotes the line from
Build as literal text and includes a **Show line** link to the saved check.
From Project channel in Highbay, **Show line** focuses the check where it is
still visible in Build. Otherwise it opens and focuses the check in the
original run's Evidence & runs tab, including after a later run completes.
The complete post must fit within 16,000 characters, including the quotation
and attachments list.

The post mentions the assigned Builder. Highbay encodes at signs in the reply
text as `&#64;` before posting so pasted words cannot notify other agents.
Project channel shows at signs in normal prose. A literal code span or a
Builder reading the raw message can show `&#64;`. When an attachment name or
path contains an at sign, the message supplies its location as a file URI.

Highbay returns `503` when Chorus explicitly refuses the post or the team
cannot prepare it. If the request might have posted but Highbay cannot confirm
delivery, `delivery_unknown` (`502`) keeps the draft. Check Project channel
before sending again.
When a reply to a person question posts to Chorus but Highbay cannot save
the answer, `answer_not_recorded` (`500`) returns the saved reply as
`posted_message`. The browser clears the submitted draft and shows the
reply with the explanation in Project channel.

A `revise_answers` context carries `change_id`, the `request_revision` of the
change's latest revision, and `answers`: a map of question `id` to the user's
answer, which is one of the question's `options` or the user's own text.
Surrounding spaces are dropped, and text that then equals an option is that
option.
Highbay checks the answers against that revision, posts the message, and then
records the answers, each replacing the answer recorded earlier for its
question, and
[`get_change`](#get_change) reports them as `draft_answers` and
`pending_answers` on `card.proposed_revision` when a proposal waits beside
an agreed revision, otherwise on `card`. On an agreed revision, an answer equal to the confirmed one
is recorded only when it replaces a recorded answer, which takes back an
earlier request to change it. The message
the Architect reads quotes each question's text and its answer as literal
text, so a mention in a question, an option or an answer notifies nobody. An
answer equal to `text` is not repeated: its question says that the message
answers it. The browser sends the person's own words as `text`, or a short
sentence when the person chose an option, so an option is never posted as the
person's words. `get_change` reports the exact answers. The complete post
must fit in one 16,000-character Chorus message; `text` keeps its
3,500-character limit. When the quoted questions make the post longer,
Highbay returns `422` before posting, asks the person to have the Architect
shorten the question or to send several answers one at a time, and the
browser keeps the answer. A message that
cannot be posted records nothing, so no answer is ever reported as waiting for
an Architect who did not receive it. Highbay handles one such message at a time.

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | `revise_answers` names a `change_id` with no card. |
| `conflict` (`409`) | A person question already has an answer awaiting delivery, or it was delivered or withdrawn during this send. The duplicate reply is refused before posting. A verification check no longer has the repair assignment the person saw. For `revise_answers`, a `request_revision` is no longer latest. If the revision changed while posting, the message was sent and no answer was recorded. |
| `unprocessable` (`422`) | `revise_answers` carries no answer, answers a question the revision does not ask, or quotes questions that make the post longer than 16,000 characters. A verification reply supplies another recipient or subject through the top-level `to`, `service_key`, `reply_to`, or `guide_choice`. |
| `delivery_unknown` (`502`) | Highbay could not confirm whether Chorus posted the message. Check Project channel before sending again. |

<a id="show_team_pane"></a>
### Terminal stream

`POST /team/roles/{role}/terminal-ticket` issues a single-use ticket for
the selected registered agent's terminal (`guide`, `skeptic`, `builder`,
`test_writer`, or `test_repair`, requiring `agent_handle` from the observed team
roster and optional `service_key` for a Builder slice), valid for up to 30
seconds. Binding `agent_handle` prevents an older ticket from attaching to a
replacement agent or repair attempt. The result includes `terminal_id`, the
address the ticket authorizes. Respond checks that this address belongs to
the terminal associated with the prompt before connecting. Pass the ticket in
the query when upgrading `GET /team/roles/{role}/terminal` to a WebSocket.
Optional `cols` and `rows` set the initial size. Use `observe=true` for a
server-enforced read-only attachment that ignores client input, resize,
and focus frames and processes only flow-control credit frames.

The browser sends input bytes, resizes, focus events, and credit. The
stream returns output bytes, resizes, and the reason when it closes.
Replenishing credit after rendering returns rendered bytes to the
256 KiB output window. A missing terminal returns `409`, and so does more
than one live terminal on this machine labeled for the agent: Highbay opens
none of them, names up to three of their Herdr addresses, and says how many
more there are. Terminals on machines added with
`hc machine add` never count, whatever their labels. Invalid, expired, or
reused tickets return `422`.

### Role controls

`POST /team/roles/{role}/start` (`start_team_role`) starts one eligible
role with an optional `choice`. Include `service_key` for a Builder. If the
agent has started, is attached, or no longer has that assignment, Highbay
returns `conflict` and leaves the current terminal alone.
When Highbay cannot check the chosen client's launch options, it returns
`503` (`team_unavailable`) with the client name and a retry message.

`PUT /team/roles/{role}/choice` (`set_team_agent_choice`) saves the executable,
model, and effort in `choice` for the next launch. Without `unattended`, the
role keeps its saved permission; a role with no saved choice gets
`project_default`. With `unattended`, the request is a permission edit for the
`client` and `program` in `choice`: `true` saves `unattended` for that
executable and `false` saves `checks_on`. The edit keeps the saved model and
effort, even when the client no longer supports them. A changed saved
executable returns `conflict`. `PUT /team/parallel-builders`
(`set_parallel_builder_limit`) saves a `limit` between 1 and 4 for the next
build. `GET /team` returns both preferences and the `launched` options
Highbay observed on each managed terminal. Each registered agent has an
`agent_state` and a `launch_action` derived from its work and session. A live
terminal prompt includes its reported kind and whether the terminal belongs
to Highbay or is attached. The project owner's prompt record includes the
title, message, and time the terminal entered the blocked state when Herdr
supplies them. Title and message are limited to 160 and 512 characters.
Herdr 0.1.22 reports the time in terminal snapshots and omits it in live
status events. If an agent owes work and Highbay cannot observe its status,
the state points to the available recovery action. Saved questions keep
their own IDs.

A saved choice's `permission` decides whether the role's next managed start
skips the client's permission prompts. It has a `type` and a `value`:

| `type` | `value` | Next managed start |
| --- | --- | --- |
| `project_default` | `{}` | Unattended when the installed client advertises an unattended mode. On restart, only when the previous managed session ran unattended with the same executable. |
| `checks_on` | `{}` | The client's own permission settings. |
| `unattended` | `{"client": "codex", "program": "/usr/local/bin/codex"}` | Unattended only for that exact executable while it advertises the mode. Another executable starts with prompts, and switching back to the named one starts it unattended again. |

A role with no saved choice uses `project_default`. In **Models**, turning off
**Skip permission prompts** saves `checks_on` and turning it on saves
`unattended` for the shown executable.

`POST /team/roles/{role}/restart` (`restart_team_role`) restarts a role (`guide`,
`skeptic`, `builder`, or `test_writer`, with `service_key` to select a Builder).
Send the selected `agent_handle` and its `managed_terminal_ids` from the
page, including `[]` if it showed none. A different current handle returns
`conflict` before any terminal changes. Highbay ends the listed managed terminals whose programs are
running, starting, or recovering. An idle shell stays open with its scrollback.
If one unlisted terminal is live, Highbay keeps it and returns `kept_running`.
If none is live, Highbay starts one and returns `launched`. Only a launch
saves the optional `choice` of model. The role's existing permission setting
still applies. A retry with the same list leaves the replacement running.

If several unlisted terminals are live, Highbay returns `409` (`conflict`)
without ending any of them. Read the current role and confirm its list before
sending another restart. Highbay also refuses a session the person attached
or a worker no build has registered (`role_not_running`), unavailable coding
clients or unsupported options (`unprocessable`), and uncertain terminal
service outcomes (`team_unavailable`). A failed launch-options check returns
`unavailable` before Highbay ends or starts a terminal. A confirmed refusal
from herdr-core to start the replacement also returns `unavailable`. Any
terminal that was already ended stays stopped, so the page can offer **Start**.

### `start_team_agents`

`POST /team/agents` starts missing agents. Send a JSON object such as `{}`
to request missing workers with work. The response contains `team`,
`roles`, and the next `step`. Each role result has `role`, `handle`,
`has_terminal`, and `running`.

For each entry in optional `choices`, pass the `client` and `program` from
[`list_team_agent_options`](#list_team_agent_options) and the boolean `yolo`.
If supported, pass a `model` or `thinking` effort. With `yolo: false`, the
client uses its normal permissions. Read the selected client's
`yolo_effect` to understand its unattended permission mode.

Omitted worker choices use supported saved choices or installed defaults.
The roles can use the same installed agent family. Running workers keep
their current sessions. An explicit Architect choice can start an inactive
Architect. An attempt to replace a running Architect or use an invalid client
option returns `422`. A failed launch can leave saved registration and
choices for the next request.

### `list_team_installed_agents`

`GET /team/installed-agents` gives the project owner the choices needed to
start design or a build. Highbay looks up supported executables on PATH.
Each entry in `agents` gives its `client`, `program`, and `title`.
`suggested_choices` gives saved choices or installed defaults by role.
`build_roles` gives the role choices for a new build under the current
verification settings. A caller who needs model suggestions, supported
switches, or sign-in status can use [`list_team_agent_options`](#list_team_agent_options).
Highbay checks the selected executable and required switches at launch.

### `list_team_agent_options`

`GET /team/agent-options` reports installed executables and supported launch
options for Claude Code, Codex, Antigravity, Cursor, and OpenCode.
`build_roles` is `["builder"]` when verification settings name the tests,
or `["builder", "test_writer"]` otherwise.
`suggested_choices` reports the preferences or defaults Highbay would use for
new launches with the installed clients.

Each entry in `agents` includes `client`, `program`, `title`,
`model_supported`, `thinking_supported`, `yolo_supported`, and optional
`yolo_effect`. `launch_options_status` is `reported` when Highbay checked
the executable's switches. If the check fails, the client stays in the list
with status `unavailable`. Select **Check installed agents** to retry.
Each model in `models` includes an `id`, `display_name`, and
its own `efforts` list. A model can also report a `resolved_model` for an
alias or a `default_effort`. The picker shows a listed model's efforts when
the user selects it, or `default_efforts` when they leave the model blank.
A custom model ID offers the client's default effort. With Antigravity,
an ID ending in an effort such as `-high` already sets that effort.

`catalog_status` is `reported` when the client returns its catalog (which
may be empty), `fallback` when Highbay offers Claude Code's built-in
aliases, or `unavailable` when the catalog could not be read.
`sign_in_status` reports `signed_in`, `signed_out`, or `unknown` independently
of the catalog. An optional `login_command` gives the user the command to run
in their terminal. The client resolves model access and effort at launch.

### `dismiss_person_question`

`POST /team/questions/{question_id}/dismiss` silently removes one open
question an agent saved with [`ask_person`](#ask_person) from the owner's
**Needs you** queue without posting to Chorus or waking any coding agent.
Only the project owner's browser session may call it.

A successful dismissal marks the saved question dismissed, bumps
`conversation_version` and `wait_for_changes`, and returns `204`. The record
stays saved (hidden from **Needs you**) until the asker withdraws it.
Dismissing an already-dismissed question is an idempotent no-op success.

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | No saved question has this `question_id` (including one already answered, delivered, or withdrawn). |
| `conflict` (`409`) | The person already answered this question; the answer is delivered to the asker instead. |
| `unprocessable` (`422`) | `question_id` is empty. |
| `team_unavailable` (`503`) | Project state could not be saved. |

### `dismiss_team_notice`

`POST /team/notices/dismiss` saves a project dismissal. Send `notice`
with `single_agent_family`. A successful request returns `204`.

### `report_progress`

`POST /team/progress` or MCP tool `report_progress`, callable by registered
project agents (`guide`, `skeptic`, `builder`, `test_writer`, `test_repair`,
and `legacy_cleanup`). **Input:** `stage` (`discovering`, `designing`,
`reviewing`, `building`, `testing`, `verifying`, or `fixing`), `headline`
(1–120 non-blank characters), optional `change_id`, optional `next_step`
(1–120 non-blank characters), and optional `steps` (up to eight ordered items,
each with `title`, `status` of `pending`, `in_progress`, or `done`, and
optional `detail`). **Output:** `TeamRoleProgress` with the server-recorded
`updated_at` timestamp.

Highbay derives the calling role and Chorus handle from authentication,
validates or derives `change_id` from the caller's work, and saves the last
accepted report for this registration. A later report replaces it. If the
write fails, callers receive a server error and can retry. The previous
report remains available. A report from an Architect session that another
session replaced is refused; see [`attach_guide`](#attach_guide).

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | The supplied `change_id` does not match a saved Change Card or brief owned by this caller. |
| `unprocessable` (`422`) | The supplied `change_id` is not part of this worker's active build. |
| `team_unavailable` (`503`) | The project team is not configured to accept agent progress updates. |
| `architect_replaced` (`409`) | Highbay could not match the connection to the role's current reporting program. Any previous report remains available. If the refusal says the managed program ID was missing, the project owner updates the agent's [Highbay setup](#hbay-setup--global) and reconnects the client. |

### `ask_person`

`POST /team/questions` or MCP tool `ask_person`, callable by registered
project agents (`guide`, `skeptic`, `builder`, `test_writer`, `test_repair`,
and `legacy_cleanup`). **Input:** `question` (1–300 non-blank characters:
only the decision itself, with no background before it), `context`
(0–3,698 characters: background in Markdown, posted before the question in
Project channel and never shown in **Needs you**; empty when there is
none), and optional `subject`. The Architect (`guide`) must supply `subject`: the
`change_id` the question is about, or the project. Every other role must
omit `subject`; Highbay derives it from the caller's assignment — the open
build's change for Builder and Tester, the oldest owed review's change for
the Skeptic, and the project when no change is open. **Output:** the saved
`question_id`, the recorded `subject`, the Project channel post saved with
the question (`message`: `TeamMessageRef`), and `answers`: every answer to
this agent's earlier questions that no earlier result delivered, each with
`question_id`, `question`, `answer`, and `answered_at`.

Highbay posts the question to Project channel as a service message whose
author is the asking role — the channel shows that role as the post's
author and the body is the context (when any) and then the question —
without mentioning the asking agent. **Needs you** shows only the
`question`. It then saves the question record with that post's identity. If the
post fails, nothing is saved.
The person can answer in Respond or reply directly to the
post in Project channel. Both use the exact saved post. When Chorus confirms
the reply through Highbay, Highbay saves the answer for the asker. A reply
posted outside Highbay, such as from the Chorus dashboard, remains a channel
message. Highbay removes a saved answer when it commits delivery in a work read (`get_builder_assignment`,
`get_test_writer_assignment`, `get_skeptic_assignment`, `take_design_update`),
`ask_person`, or [`withdraw_question`](#withdraw_question) result. If the
caller cancels before delivery commits, the next live read can deliver the
answer. An already-posted question is still saved if its `ask_person`
caller cancels. If the caller loses the result after delivery commits,
Highbay has already removed the answer from the queue. A waiting work read
returns when a saved answer arrives, with the answer in `answers` and its
work outcome unchanged.

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | The Architect named a `change_id` that is not a saved Change Card or brief this caller owns. |
| `unprocessable` (`422`) | The Architect omitted `subject`, another role supplied one, or the caller is not a registered project agent under the role it claims. |
| `team_unavailable` (`503`) | Project channel could not be reached or project state could not be saved; no question is saved. |

### `withdraw_question`

`POST /team/questions/{question_id}/withdraw` or MCP tool
`withdraw_question`, callable by the same registered project agents as
[`ask_person`](#ask_person). **Input:** `question_id` and `reason`
(1–3,500 non-blank characters). **Output:** the withdrawn `question_id`
and `answers`, the caller's undelivered answers in the same shape as
`ask_person`.

Withdrawing deletes the saved question, whether it is still open or was
dismissed from **Needs you**. An answered question cannot be withdrawn;
its answer is delivered in an `ask_person` or `withdraw_question` result
instead.

| Refusal | When |
| --- | --- |
| `not_found` (`404`) | No saved question has this `question_id` for this agent (unknown, another agent's, or already delivered or withdrawn). |
| `conflict` (`409`) | The person already answered this question. |
| `team_unavailable` (`503`) | Project state could not be saved. |

### `ensure_team` (management)

`POST /project/team` returns existing `team`, `roles`, and `step` to the
server's management client. The call only reads project team metadata.

### `attach_guide`

`POST /project/attach-guide` registers an existing coding session as the
Architect. Send its `client`, `hc_terminal_id`, and `ancestor_pids` when the
client provides them from a direct Herdr Core session. Every call also sends
`program_id`, 32 lowercase hexadecimal characters that `highbay stdio`
chooses once per process. A session attaches once and keeps the Architect's
last report: after the project server restarts, `highbay stdio` reconnects it
under the same `program_id` without attaching. It sends `attach_guide` again
only after the server refused it: a refusal attached nothing, so once the
step its error names is repaired, the session's next call attaches. When the
answer is lost after the request
was sent, the server may have saved the attach, so `highbay stdio` connects
the session as the project's Architect under its `program_id` without
attaching; its reports count only if that attach was saved and no session
attached since. Another value is a new program: the last report then stops
describing current work. `highbay stdio` also sends its `program_id`
with every call it relays, so the session the new program replaced, even one
still connected or with a call in flight, can no longer report as the
Architect ([`report_progress`](#report_progress) refuses it with
`architect_replaced`), and Activity shows none of its work as the
Architect's. When Highbay starts the Architect itself, an attached session is
replaced the same way. Highbay also gives each managed launch its own program
ID, so a previous managed session can no longer report for the role. A call
to `attach_guide` without `program_id` is refused as
invalid; it comes from a connection that began before an update (see
[`highbay update`](#highbay-update)). Highbay matches a
live local terminal to the project and registers `has_terminal: true`
when it can label that terminal. A terminal on a machine added with
`hc machine add` never matches. Earlier Highbay versions could save one when
its process ID matched one of the session's processes. Highbay now treats
that saved terminal as no terminal, and records no end for it, because it
cannot tell whether that process ended. Activity shows the session's new
reports as not current until the session attaches again. To attach it
again, restart that coding session in the project folder: its new
`highbay stdio` process sends a new `program_id`. The result also includes `team` and the
Architect's `handle`. A coding session registered without a matching terminal
uses its original client for terminal input.

The role credential is in `agents/<handle>` in the private project state
folder. `highbay stdio` binds the session with that bearer credential.
The Architect uses the returned Chorus identity to communicate with the
project's team.

---

## Live target prompt contract

A live target exposes its prompt registry through the operations in
[`design/targetprompt`](../design/targetprompt/design.go). The evaluator
discovers registered prompts after the target is ready. Highbay uses the
registry to route `draft_override` to the service that owns the prompt.

- `GET /prompts` with header `X-Live-Target-Key: <key>` answers `200` with
  `{"prompt_ids": ["triage.system"]}`. Return `{"prompt_ids": []}` if the
  service has no registered prompts. Services without agents can omit the
  prompt endpoint. The generated evaluator requires discovery to succeed for
  each agent service. The same prompt ID can occur in more than one service.
- `PUT /prompts/{prompt_id}` with body `{"template": "<Go text/template>"}`
  and header `X-Live-Target-Key: <key>` answers `200` with
  `{"prompt_id": "...", "version": "..."}`. The version is an opaque,
  non-blank identifier of at most 256 characters, such as
  `sha256:<64 hex digits>`; any other answer is an update Highbay cannot
  confirm.
- `401` (`unauthorized`) for a missing or wrong key, `404` (`unknown_prompt`)
  for an unregistered prompt, and `422` (`invalid_prompt`) for a template
  that does not render. The target renders before it saves, so a refused
  template leaves the text in use unchanged.
- The server mints the key for each start. It reaches the program in
  `HIGHBAY_LIVE_TARGET_KEY`, and the program's live entry point passes it to the
  application through `candidate.Spec.Env`.
- The Tester's accepted test program receives only `PATH`, `TMPDIR`,
  `HIGHBAY_LIVE_TARGET_KEY`, `HIGHBAY_LIVE_MODEL_GATEWAY` and
  `HIGHBAY_BUILD_TOOLS_DIR`. It receives no
  provider setting or `HIGHBAY_LIVE_MODEL_PROVIDER`/`HIGHBAY_LIVE_MODEL_NAME`.
  For a direct provider, the executor receives that provider's held settings
  over standard input, applies them after preparation, constructs the
  provider and serves an executor-owned model gateway on `127.0.0.1:<port>`.
  This gateway has no authentication: any local process, including one run by
  another user, can use it while the target runs without receiving the provider
  key. For a chosen
  gateway, its address passes through unchanged. The program uses
  `LiveThroughGateway` in either case.
- An evaluator named in stored verification settings keeps its existing
  environment: the server's environment, without inherited `ANTHROPIC_` or
  `OPENAI_` variables, plus the chosen provider's held settings and
  `HIGHBAY_LIVE_MODEL_PROVIDER`/`HIGHBAY_LIVE_MODEL_NAME`, or
  `HIGHBAY_LIVE_MODEL_GATEWAY`. No model variable is set when no model is
  chosen; the evaluator in the stored verification settings may supply its own model. This profile opens
  no executor-owned gateway. Both profiles build and prepare without any
  provider setting.
- The target's `executor.log`, in its folder under `<cards>/live/`, is the
  program's own output: whatever it prints, a setting included, stays there
  until the folder is removed. Stopping the target removes the folder once its
  processes are gone; a folder left after a failed stop or a server crash is
  named at the next start and kept until you remove it. When a start fails,
  the server exports a protected excerpt only to its diagnostics span, bounded
  to 8 KiB **after** protection. It starts with the last 8 KiB of the raw log
  and reads up to 16 KiB before that excerpt as well. It finds every exact
  occurrence of a held API key, Anthropic auth token, custom-headers or base
  URL value the target was given, including overlapping ones, ones the
  excerpt's start cuts, and the end of the log when it stops partway through
  such a value. It exports each
  run of those bytes that reaches the excerpt once, as `[redacted]`, or, when
  the run is exactly one occurrence of the base URL, as the URL's scheme and
  host (`[redacted]` when none can be read), and every other byte as printed,
  apart from what keeps the excerpt valid UTF-8, as the span exporter
  requires: a character the excerpt's start cuts, or one left unfinished at
  the end of the log, is left out, and any other invalid UTF-8 is exported as
  U+FFFD. If replacement expands the excerpt beyond 8 KiB, it keeps only the
  tail of the protected text, beginning at a UTF-8 character boundary. This
  final bound applies to protected text, not the unprotected raw excerpt.
  So, apart from a base URL's scheme and host, no byte of an exact
  occurrence of those protected values, or of one whose writing stopped at
  the end of the log, is exported. Organization and project identifiers stay
  visible. The same protected value printed in another form, such as quoted,
  escaped, or rewritten by a URL parser or an
  SDK, is not recognized and is exported as printed; a custom-headers value
  is recognized only as a whole, not header by header.
In the Incidents example, the `commander` service implements it for its
agent's system prompt, `commander.incident-commander.system`.

Changing this contract breaks every target that implements it.

---

## MCP resources

- **`highbay://golden-path`** (`text/markdown` through MCP `resources/read`;
  a JSON string from `GET /golden-path`). The
  [Golden Path playbook](../internal/goldenpath/GOLDEN_PATH.md) for Goa and
  Goa-AI platforms.
- **`highbay://model-diagram-writing`** (`text/markdown` through MCP
  `resources/read`, a JSON string from `GET /model-diagram-writing`).
  The project owner, Architect, and Skeptic read the C4 writing guide bundled
  with the Model version that evaluates their project. The Golden Path defines
  Highbay's required views and design checks.

---

## Views page

`GET /views` serves the project workspace at the server's loopback address.
`highbay` opens a one-use sign-in link in the fragment of that address.
The browser removes the fragment before exchanging it and retains the
credential in storage scoped to the project's origin. Reloading a page
uses that session while it remains valid. A separate stop and start requires
opening a fresh link.

The project page shows saved briefs and proposals under **Requests and designs** on its
**Work** tab, and adds a **Current design** tab once `has_current_design` is
`true`. Open a change at `/views?change=<change_id>` to read its original brief
and observed status. **Validate** organizes verification results into
**Overview**, **Try it live**, and **Evidence & runs**, and approving a merge
returns to **Work** with a merge confirmation banner linking to the merged
design doc. **Start designing** uses [`submit_brief`](#submit_brief) in a new or
established project and [`start_repository_brief`](#start_repository_brief)
with `progress: "start"` in an existing Go or Goa repository. When a check is
stopped, waiting for cleanup or confirmation, blocked behind an earlier check,
or failing with **Review migration first**, **Save request** sends
`start_repository_brief` with `progress: "save"`. **Plan change** sends
`progress: "plan"` via `start_repository_brief` (new request) or
[`start_saved_repository_brief`](#start_saved_repository_brief) (saved
request, where its `actions.plan` is true) to notify the Architect for
planning only—without authorizing baseline tests or Highbay's separate design
evaluation. It appears beside **Start designing** before design starts, alone
while the checked-out commit's baseline tests fail, and below the service
boundary review, where it sends no `strategy` or `import_check_op_id`; it is
not offered with **Review migration first**. When the request form offers two
choices, Command+Enter (Ctrl+Enter) sends nothing and names them. Saved
requests needing a service scope, a different commit, or design authorization
after saving or planning use `start_saved_repository_brief` with
`progress: "start"` (**Start designing** or **Start migration**), which authorizes Highbay to resolve that commit's Goa
dependencies, run or join its baseline tests, evaluate its design separately,
and start design work. When a saved request with earlier recorded outcomes starts
design on a new commit, **Work** and the request page show **Recheck plan**
(`state: "recheck"`).
**Check service boundaries** and **Retry boundary check** use
[`start_saved_repository_brief`](#start_saved_repository_brief) with
`progress: "start"` and the tested commit. **Test this commit** / **Check
commit** uses [`run_baseline_check`](#run_baseline_check) and **Rerun tests**
uses [`rerun_baseline_check`](#rerun_baseline_check) (the baseline `go test`
check only, without authorizing the dependency check, separate design
evaluation, or design work).
On a failed baseline with named failures, the failure notice displays the first
failing test inline (opening its log and checked source directly), and **View
test results** (or **View starting test results** in a repair) uses
[`get_baseline_test_failures`](#get_baseline_test_failures) to list reported
tests by package. Selecting a test opens the log at its saved
position and uses [`get_baseline_test_source`](#get_baseline_test_source) to show
the reported line or test declaration in the checked commit when identifiable.
**Full check log** reads all retained output via [`read_check_output`](#read_check_output),
including when the completed check reports no named tests.
For an incomplete baseline, Work shows a known cause or the first line of the
diagnostic. **View check details** shows the failures Go reported before the
check ended and can open the original diagnostic. **View saved log** appears
when Highbay has readable output. This partial evidence leaves the check incomplete,
so retry the check for a verdict before starting a repair or using that baseline
for new work.
**Prepare a fix** starts an isolated repair via [`start_test_repair`](#start_test_repair).
**Review files** opens the saved paths for the checked commit. Selecting a path
calls [`get_test_repair_file`](#get_test_repair_file) for its comparison.
**Open complete file** reads its committed source via
[`get_test_repair_file_source`](#get_test_repair_file_source).
**View full diff** reads commit-bound diff pages via
[`get_test_repair_diff`](#get_test_repair_diff). **Approve and merge fix** /
**Discard repair** use [`approve_test_repair`](#approve_test_repair) and
[`discard_test_repair`](#discard_test_repair). When `adoption.next_action` is
`review_service_imports`, **Service boundary exceptions** opens the recorded
list and logs with **View check output** via
[`read_check_output`](#read_check_output) and submits the owner's explicit
choice with **Fix imports first** (`strategy: "migrate_first"`) or
**Keep and start design** (`strategy: "leave_as_is"`) via
[`start_repository_brief`](#start_repository_brief) or
[`start_saved_repository_brief`](#start_saved_repository_brief). Before any
request exists, Discover's **Fix imports first** only opens a preview:
**Start planning boundary fixes** calls
[`start_repository_migration`](#start_repository_migration) with the reviewed
`import_check_op_id`, and the form that **Request a change** opens submits
**Keep exceptions and start design** as `strategy: "leave_as_is"` with that
`import_check_op_id` via `start_repository_brief`. For a request
already delivered on that commit, **Keep existing exceptions** confirms the
passing check through `start_saved_repository_brief`. When adopting
an off-path Go module with **Plan a separate migration first**, **Start migration** saves the
request with `strategy: "migrate_first"`, **Clean up legacy code** / **Keep
legacy code**
call [`start_legacy_cleanup`](#start_legacy_cleanup) /
[`skip_legacy_cleanup`](#skip_legacy_cleanup). **Review files** opens the checked
list of retired paths. Selecting one reads its source at the migration commit
via [`get_legacy_cleanup_file_source`](#get_legacy_cleanup_file_source).
**View full diff** reads [`get_legacy_cleanup_diff`](#get_legacy_cleanup_diff).
**View Story verification
report** reads [`get_verification`](#get_verification), and **Approve and apply
cleanup** / **Discard cleanup** call
[`approve_legacy_cleanup`](#approve_legacy_cleanup) and
[`discard_legacy_cleanup`](#discard_legacy_cleanup).
When a settled repair or cleanup review loses its saved diff, **Restore diff**
uses [`recover_repository_diff`](#recover_repository_diff) for the review's
exact commit and check, then opens the first page of the restored patch.
The workspace keeps the submission key with the draft until it knows the
brief was saved. After a lost reply it can recover the brief with
[`recover_brief_submission`](#recover_brief_submission).

When the connection goes away, the workspace keeps the visible draft and
reads fresh project state before enabling writes. Open a fresh sign-in link
in a new tab in the same browser to reconnect the original tab with its
unsent text and selected files. Opening a link for another project in the
original workspace offers **Open in new tab** or **Stay on this page**.
Neither choice sends your drafts. Document edits awaiting a save stay
paused until you edit again or choose **Save edits**. The page asks the
browser to confirm leaving while unsent work remains.

The bottom bar and Team both use the workspace's `waiting` list. It includes
proposals, questions, agent requests, working-copy reviews, service startup
actions, and passing verifications awaiting review. A service startup request
opens **Verify** on Build. Pausing the build removes a startup retry from
`waiting` and keeps its failure visible in Verify. A proposal blocked on work the team owes
stays off this list. Its unanswered questions still appear here.
**Project options** opens Activity and the separate Project channel.
**Project channel** shows the conversation
and lets you open a managed terminal by selecting its agent. The page uses one
[`wait_for_changes`](#wait_for_changes) request while visible, then rereads
the [workspace overview](#get_workspace) and open change when the version changes.

## Operation diagnostics

The server records safe summaries of the operations callers make, with no
collector to set up. Open **Support info** from Reference or the project
menu for the server version and recent operations. Agents can read details
such as caller roles and failure summaries with [`list_traces`](#list_traces).

**What is saved.** Every call by an agent (the Architect, the Skeptic, a Builder or the Tester),
every operation that changes something, and the user's reads sent with `POST`
(`preview_architecture`, `diff`, `read_check_output`). The user's `GET` reads,
which the page repeats, are saved only when they fail with an error status or
a panic; refused reads, such as `forbidden` or `not_found`, are expected
answers and are not saved. `wait_for_changes` and `get_test_writer_assignment`
are never saved. Each HTTP or
MCP call has a `highbay.request.<operation>` span; a refusal is recorded
without error status, and an unexpected fault records an error. Calls refused
before authentication or decoding, verification processes, the check helper
and outside services are absent. An `unset` status does not prove success.

**Where it is kept.** The history is `traces.jsonl` in the state folder's
`cards/` folder, created when the first span finishes, append-only, readable
only by your account (`0600`), and read again after a restart. Each record is
at most 64 KiB, with names, summaries and values shortened when needed. The
file holds a SHA-256 hash of each caller for read isolation; neither the
caller nor the hash appears in results or exported spans. The hash is not
anonymization: keep the file private. To discard the history, stop Highbay,
then remove the file.

**The server's terminal.** When a `propose_change` or `revise_change` span
ends with an error status, such as a storage fault, the server's Herdr
terminal prints one line with its summary and error messages. That line can
hold private evidence. An analysis refused as `unprocessable` prints nothing.

**Exporting.** Set `OTEL_EXPORTER_OTLP_ENDPOINT` (the collector's base URL) or
`OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` (the full trace URL, which wins) in the
server's environment to send full spans to an OpenTelemetry collector over
OTLP/HTTP. Exported spans keep their original fields and status and carry no
caller identity; restrict access to the collector. The check helper exports
its own spans the same way, as children of the call's span. With neither
variable set, Highbay sends nothing.

---

## Reference platform, repository checks and layout

<a id="reference-platform-examplesorders-and-examplesorders-eval"></a>

### Reference system

[`examples/incidents`](../examples/incidents/README.md) is a complete
three-service system built in the Studio layout:

| Service | What it shows |
| --- | --- |
| `intake` | An HTTP/SSE edge and MCP server; `read_error_spans` returns `BoundedResult` pages. |
| `correlator` | A gRPC service that consumes the `incident_events` stream and runs jobs on the `diagnostic_jobs` worker pool. |
| `commander` | A Goa-AI agent whose rollback tool takes `responder_id` by `Inject` and waits at `Confirmation`, calling an external Deploy Controller with an idempotency key. |

Its design, C4 model and design doc are in `design/`, `diagram/` and
`docs/design/`, and its test module in `examples/incidents/eval` runs the
Story's flow, four contract and recovery scenarios and one hidden scenario
against all
three services.

### Repository checks

The [CI workflow](../.github/workflows/ci.yml) runs the Linux checks on every
pull request. It executes complete ordinary tests, without `-short`, plus
product linking, every added build profile and generated-contract checks.
[Integration](../.github/workflows/integration.yml) adds macOS process and
filesystem checks to pull requests. Pushes to `main` run those native checks
and the native verifier alongside the Linux checks, tagged journeys, real
browser and Herdr suites, native Go checks, and declared dependency services. Nightly runs at 07:17 UTC add the
complete macOS ordinary suite and run the portable tagged suites on macOS too.
Linux checks and their compiler archive producer use the Ubuntu 24.04 runner
image so that package installation and compiler artifacts share the same
operating system version.

| Linux PR owner | Work |
| --- | --- |
| Root test groups | Control-plane page, lifecycle, build and review groups, compiler and generated service tests, the full CLI test package, and the complementary package groups. For each package split across groups, one runner checks Go's test list to ensure every test, example and fuzz target has exactly one owner. The plain root group also checks formatting and structural ownership. |
| Story and Incidents | Separate steps run all ordinary tests in `story`, `examples/incidents/eval` and `examples/incidents` with each module's own Go toolchain. |
| Build profiles | Ordinary product linking, then build and full vet for `e2e`, `scaffold`, `herdr`, `browser` and `e2e,docker`. The combined profile vets tests that require both tags. The same runner uses the compiled Highbay packages to regenerate both Incidents modules and check for differences. |
| Generated contracts | Regenerates the root and target-prompt Goa contracts and rejects changed or untracked files. |
| Generated page and npm launcher | Checks TypeScript and page freshness, tests the page against the committed API, and exercises the npm launcher. This job runs independently of Go setup and compiler archives. |

[The root selector](../.github/scripts/test-root.sh) owns the complete Linux
partitions and the full macOS nightly and manual native partitions. New roots,
examples and fuzz targets land in the complementary groups. [The native
selector](../.github/scripts/test-native.sh) runs three groups on pull requests,
pushes to `main` and manual runs of all suites. One macOS runner checks resource
packages and the CLI in separate steps. A second checks the project server in
parallel. The tests cover process groups, signals, executable and descriptor
identity, physical paths, permissions, atomic rename, locks, staging, and project
server start and stop. Run the selector without an argument to execute all
three groups locally.
Pushes and manual runs of all suites also verify the pinned macOS protobuf
tools by downloading them, generating mixed HTTP and gRPC code, and compiling
the result. When a native boundary gains or renames a test, update its selector
in the same change.
New packages retain an owner in the complete suites, including packages
without tests. Project page tests stay with the project package. Control-plane
page tests belong to the page group. Packages recorded as concurrency owners
keep race instrumentation in their own group.
Every ordinary test run uses `-count=1` and full vet. No job reruns the
same ordinary roots under an added tag.

Selected test runs must emit at least one named Go test, example or fuzz-seed
event. The [output guard](../.github/scripts/testcheck/main.go) preserves the original JSON stream and fails
when a stale selector runs nothing or when `go test` emits a test, package, or
build failure event; packages without tests may still share a run with tested
packages. Explicit Bash pipeline failure handling (`shell: bash`) preserves the
test command's own exit status alongside the guard. Compiler-input preparation
intentionally compiles with no test execution and does not use this guard.

Integration reuses the Linux workflow on pushes, nightly runs and manual CI runs.
The selected macOS checks and the tagged suites start independently of cache
publication. On nightly and manual native runs, the complete macOS ordinary
jobs keep their own scope, including the Story and Incidents modules, generated
checks and browser-profile vet. Parent and reused-workflow concurrency groups
are distinct. A manual run of one suite can finish alongside a separate suite.

One [compiler-input job](../.github/workflows/compiler-inputs.yml) per operating
system prepares and publishes module and compiler archives. A push that changes
the inputs starts a separate cache preparation run. Nightly checks and the
`cache` selector can also prepare archives. A warm manual native run prepares
the macOS archive for its ordinary jobs. A cold run gives its test jobs empty
module and compiler caches.

The producer checks for both exact archive keys before restoring either archive.
If both lookups find an exact match, the producer skips both downloads. A miss,
partial match, or failed lookup triggers the normal restore steps. If either
restore misses its exact key, the producer prepares the full set of compiler
inputs and attempts to save the archive for each miss.
Preparation covers the committed and synthetic test-module closures (including
`sum.golang.org` verification tiles via `go mod tidy` without an initial `go.sum`)
for the ordinary partitions (`internal/testmodule` callers in `internal/testwriter`,
`cmd/highbay`, `internal/designeval`, `internal/diff`, and `internal/controlplane`;
real networked starter-template initialization in `highbay init` stays owned by
**Full / starter** and **Full / generation**),
the declared race/plain compilation,
CGO-free product dependencies and pinned Goa generator. The producer also
compiles Story, Incidents and the Incidents test module with their own
dependency versions and plain/race selections, including the tagged acceptance
tests. Only trusted non-pull-request runs publish missing archives.
Preparation and tests each have their own job budget. Later test failures
leave published archives available. The archive version changes with the
declared inputs. An exact hit reuses the immutable archive as saved.
No arbitrary first-finishing shard can save an incomplete common
closure. Archive keys include the exact Go toolchain, operating system,
architecture, committed module files and fixture versions. Compiler keys also
include the hosted OS image family and the list of race-instrumented packages.
Module archives remain separate from compiled-package archives. Both producers
restore module archives by exact key. When the exact compiled-package archive
is missing, Linux compiles the current package set from an empty build cache
before publishing the new archive. macOS can start from the newest archive for
the same archive version, Go toolchain, operating system, architecture and
image family. Go reuses entries whose inputs match. The Linux producer checks
its separate browser archive on `main` even when both Go archives have exact
matches. Pull request, push and scheduled checks keep their own restore
policies, including compatible fallbacks where configured. Private project
state and credentials are never cached.

The producer's macOS and Linux dependency lists contain only standard-library
native inputs: `net`, `os/user`, `runtime/cgo` and the race runtime. The
Incidents modules add no other native input. Go's own action keys include the
Go toolchain, compiler options and C compiler identity. The archive uses the
OS image family (`ImageOS`), allowing concurrently served weekly image builds
with the same system ABI to share it. Go does not detect arbitrary external
C-library changes; adding such a dependency requires reviewing its native
profile and archive key before sharing compiled inputs across image builds.

Jobs using the Go archives report module and build archive hits separately in
their summaries. A producer that skips both downloads reports both exact
lookups there. A producer that restores archives reports the restore results.
Cache key changes, expiry or eviction can cause a cold or partial restore.
Job timings report those durations separately.
Every scheduled check runs even when an archive restores successfully. Both
pull-request Linux checks and full suites use `-count=1` and keep a local Go
compiler cache for the job. During warm runs, the Linux Goa contract checks
and Pulse Redis checks restore the module archive when available and compile
their Go packages on the runner.

Race instrumentation follows
[the production concurrency owners](../.github/race-packages.txt).
The wrapper uses Go's active `TestGoFiles` and `XTestGoFiles` metadata to
instrument listed packages with tests. A listed package without tests still
builds and vets in the plain group; adding its first test automatically
selects race instrumentation. The producer uses the same selection.
[The syntax check](../.github/scripts/racecheck/main.go) rejects handwritten
production goroutines, synchronization imports or channel operations outside
that list, and rejects listed owners that no longer contain them. It checks
platform-specific files too, excluding generated code, test programs and
fixtures. Other packages run without instrumentation. Generation, starter,
journey and approved dependency-service e2e jobs retain `-race` until
comparable warm measurements justify a change. The supervisor, candidate and
suite packages own verification concurrency and retain race coverage.

The five-minute warm target starts when GitHub creates the workflow run. It
includes runner allocation, setup, archive restores and tests. The full-root 20-minute package alarms and
30-minute job bounds remain cold/hang backstops; generated checks retain their
five-minute bound and profile compilation its ten-minute bound. These are
execution limits, not measured completion times. Cold measurements and warm
runs must be reported separately; a restored archive never substitutes for a
check or proves five-minute feedback.

To run one full-root group locally:

```sh
CI=true bash .github/scripts/test-root.sh cli </dev/null
```

The [native check suite](../.github/workflows/integration.yml) runs dependency
repair through one project server, verifies a local Go module proxy, and runs
the three-service Studio journey.
It runs on Linux after merges and on Linux and macOS each night. To run only
these checks against a branch, choose `native-checks` for Linux or
`native-checks-macos` for macOS in the workflow's manual dispatch. To run the
dependency repair check locally:

```sh
go test -race -count=1 -timeout 40m -tags=e2e -run '^TestCheckProjectRepairsDependenciesOnOneServer$' ./cmd/highbay </dev/null
```

The same workflow runs the approved dependency services suite with
`-tags=e2e,docker`. It verifies that scenarios receive their own image-backed
services and release them after execution.

### Committed test module profiles

The root `go.test.modules` lists the fixture modules Highbay prepares before
an offline baseline run. When a test adds a package to a separate module,
refresh that fixture's `go.mod` and `go.sum` from the packages the test builds
or runs and add its directory to the declaration if needed. For example,
the C4 client fixture declares Redis because the test compiles a mock using
`redis.Options`. To check the fixture, prepare the declared modules in an
empty module cache, then run the test with `GOPROXY=off`.

CI reads the same declaration when it builds a module archive. Root test
groups that use declared fixtures and the protobuf integration suite also
read it when the exact archive is unavailable. Go uses private manifest
copies during downloads, so preparation leaves the checkout clean.

After changing a root dependency, run the fixture version check to identify
the affected manifests.

```sh
go test -run '^TestCommittedFixtureVersions$' ./.github/scripts/modprime </dev/null
```

For each reported fixture, stage its test sources with the fixture's initial
requirements in a disposable module. Apply the root versions reported by the
check, keep the historical versions listed in the test, and run
`GOWORK=off go mod tidy` there. Commit the resulting `go.mod` and `go.sum`,
then run the version check and the affected offline tests.

CI downloads the root module requirements and these committed profiles before
running their respective full-suite partitions:

- `internal/project/testdata/story-fixture` pins the Story and Goa target graph
  that control-plane tests copy into a Story project, such as the Story refresh
  and build start tests.
- `internal/project/testdata/story-evaluator` pins the evaluator graph for that
  Story target, with a relative replacement pointing to the target profile.
  The Story target does not require Goa-AI, so the evaluator builds it with the
  oldest Goa-AI release Highbay supports, and this profile requires that
  release.
- `internal/testmodule/testdata/goa-goaai-dsl` pins the target graph for a
  design importing the Goa and Goa-AI DSLs, used by the architecture preview
  test.
- `internal/testmodule/testdata/goa-goaai-evaluator` pins the evaluator graph
  for that target and replaces it with the adjacent target profile.
- `internal/testmodule/testdata/legacy-model-plugin` exercises Model bindings
  with Highbay's current Goa, Goa-AI, and Model requirements. Update those
  three requirements and refresh the fixture's checksums when the root versions
  change. Keep `goa.design/plugins/v3` at `v3.36.0` for the legacy plugin case.

Each test copies its target into a private workspace, checks the design and
module list with fetching disabled, and runs the real evaluator. Missing inputs
fail with a fixture-input diagnostic. These profiles describe the fixed graphs
rather than copying unrelated root requirements.

After changing the root Story, Goa, Goa-AI, or Model requirements, update the
matching versions in the profiles and refresh their checksums. The one
exception is the Story evaluator profile's Goa-AI requirement. It follows
Highbay's minimum Goa-AI release (`v0.91.0`, `minimumGoaAIVersion` in
`internal/designeval/module_compat.go`), not the root requirement, and changes
only when that minimum does. For example, with the root requirements currently
in this repository, run:

```sh
GOWORK=off go -C internal/project/testdata/story-fixture mod edit -require=github.com/goadesign/highbay/story@v0.0.0-20270101175728-39c2827c8a22 -require=goa.design/goa/v3@v3.39.0 </dev/null
GOWORK=off go -C internal/project/testdata/story-evaluator mod edit -require=github.com/goadesign/highbay/story@v0.0.0-20270101175728-39c2827c8a22 -require=goa.design/goa/v3@v3.39.0 -require=goa.design/goa-ai@v0.91.0 </dev/null
GOWORK=off go -C internal/testmodule/testdata/goa-goaai-dsl mod edit -require=goa.design/goa/v3@v3.39.0 -require=goa.design/goa-ai@v0.92.10 </dev/null
GOWORK=off go -C internal/project/testdata/story-fixture mod download all </dev/null
GOWORK=off go -C internal/project/testdata/story-evaluator mod download all </dev/null
GOWORK=off go -C internal/testmodule/testdata/goa-goaai-evaluator mod edit -require=goa.design/goa/v3@v3.39.0 -require=goa.design/goa-ai@v0.92.10 </dev/null
GOWORK=off go -C internal/testmodule/testdata/goa-goaai-dsl mod download all </dev/null
GOWORK=off go -C internal/testmodule/testdata/goa-goaai-evaluator mod download all </dev/null
```

Replace the versions above with the new root requirements, except the Story
evaluator profile's Goa-AI requirement, and commit the updated module files and
checksums. Run both tests with fetching disabled to check the actual evaluators
against the updated inputs.

The [Integration workflow](../.github/workflows/integration.yml) runs the
push checks when you choose **Run workflow** with the default `all` suite.
Choose a named suite to rerun its jobs. The `native` suite runs the complete
macOS checks. Choose `cache` to prepare compiler archives. Add `cold=true`
to a test run to start with empty Go caches:

```sh
gh workflow run integration.yml --ref <branch> -f suite=protobuf -f cold=true </dev/null
```

Manual dispatch requires `integration.yml` on the repository's default
branch. The scheduled run checks that branch's latest commit. On a failure,
it opens or updates the **Nightly Integration failure** issue with the failed
jobs and the run link. A passing nightly closes the issue.

Tagged jobs select named tests. Ordinary CLI, verifier and scaffold tests
belong to the root partitions, and ordinary acceptance tests belong to the
Incidents evaluator group. Separate Ubuntu jobs run the whole-project journey
and the stored-evaluator Studio journey with Temporal. The approved dependency
services job uses Docker to start declared services from approved images. The
verifier runs on macOS and Linux. The package alarm starts when Go launches the
tests. The job limit also covers setup, archive downloads and compilation.
Passing ordinary checks or compiling tagged files does not prove the tagged
paths that build and execute candidate code. Changes to candidate execution
or starter generation need the applicable full suite. On macOS, all four
need the Temporal CLI (`temporal`) on `PATH`, and the first three also need
`redis-server` or `valkey-server` 7 or later:

```bash
(cd examples/incidents/eval && go test -race -count=1 -tags e2e ./acceptance) </dev/null
go test -count=1 -tags e2e ./internal/verify </dev/null
go test -race -count=1 -tags e2e ./cmd/highbay </dev/null
go test -race -count=1 -timeout 60m -tags scaffold ./internal/scaffold </dev/null
```

The **Full / opt-in (Linux)** job runs the isolated Herdr server lifecycle on
pushes to `main`, nightly runs, and manual `opt-in` or `all` runs. It installs
digest-checked Herdr Core and Chorus and requires a Redis executable. `TestHCWake`
starts Redis on a private socket and requires both addressed messages to wake
the managed Architect through Chorus. The test stops its own services.
Developers can opt in with the `herdr` build tag. With `hc`, `chorus`, and
`redis-server` installed, the tagged test starts its own Redis process.

The separate **Full / browser (Linux)** job runs native browser tests for
sessions, phone layout, build and test review, keyboard access, browser
cleanup, stopping and restarting a first-use check, and confirming that a
lost check's commands ended. The page-policy journey checks browser session
recovery, vertical Story journeys, and layouts down to 375 pixels.
End the name of a top-level test in `internal/project` or
`internal/controlplane` with `InARealBrowser` to include it in this job.
The job also runs `TestRealBrowserEndsWithItsTest` in `internal/testbrowser`.
It launches a child test process to check that Chrome quits when the process
is interrupted or times out. The UX scenario jobs run `TestUXScenariosInBrowser`. See
[the integration workflow](../.github/workflows/integration.yml).
The architecture check (`.github/scripts/archcheck`) enforces this naming. It
refuses any other top-level test in a file that builds only with the `browser`
tag, except that child helper, because no job would run it.

The browser and UX scenario jobs restore the browser archive the Linux
producer prepares on `main`. Go downloads and compiles any package the
archive lacks. A cold run skips that restore, so these jobs start with empty
Go module and build caches.

Local native checks need Chrome or Chromium and Node 22 or later. Set
`HIGHBAY_TEST_BROWSER` when the browser is not installed in a standard place.
To check that the proposal shows service locations and fits at phone widths, run:

```bash
go test -race -count=1 -timeout 5m -tags browser \
  -run '^TestViewsPageShowsServicePlacementInARealBrowser$' ./internal/controlplane </dev/null
```

### Project layout

```text
.
├── .github/workflows/ci.yml     # Complete Linux PR checks, reused by integration
├── .github/workflows/integration.yml # Native PR coverage and full push/nightly/manual journeys
├── cmd/highbay/                   # The highbay command: project start and stop, setup, update, settings, init, preview, diff, gen, verify, approve
├── design/                      # Goa design of the server's contract
│   ├── design.go                # Change Cards, checks, live target, verification, approval
│   ├── studio.go                # Studio snapshot, Decision answers, Skeptic reviews, diagram layouts
│   ├── changes.go               # The change list and the workspace's waiting read
│   ├── builds.go                # Builds, slices and the Builders' and Tester's assignments
│   ├── build_target_add.go, build_target_carry.go # Agreement admission and build target preparation
│   ├── team.go                  # The user's team read and actions
│   ├── project.go               # Management: identity, team, stop, browser link, browser session, self-update
│   ├── story_refresh.go, traces.go, cp1_analysis.go, test_coverage.go, verification_review.go
│   ├── agent_choices.go, agent_workflow.go, model_settings.go
│   └── targetprompt/            # The live target prompt contract
├── docs/                        # How it works, reference, architecture playbook, product direction, Story test design
├── examples/incidents/          # The Incidents example system and its eval/ test module
├── gen/                         # Generated HTTP, JSON-RPC and MCP code (never edited by hand)
├── internal/
│   ├── controlplane/            # Change Cards, the Studio, builds and slices, judging reports, checks, live target, verification, approval, operation policy, views page
│   ├── project/                 # Project state, credentials, browser sessions, the team and its supervision
│   ├── testwriter/              # Working copies and build branches, the Tester's check of its tests, and their commit
│   ├── verify/                  # Verification runs, the builder view of reports, and approval checks
│   ├── verifyrun/               # Supervised verification and live-target processes and run directories
│   ├── designeval/              # Design evaluation, C4 client and command generation, test module generation
│   ├── designversion/           # Reading the Architect's draft and its design files
│   ├── importguard/             # The import check and the import inventory
│   ├── diff/                    # Structural design and dependency diff
│   ├── goldenpath/              # The Golden Path playbook
│   ├── scaffold/                # The highbay init starter and its templates
│   ├── depinstall/              # Companion and pinned build tool installation, and Redis/Valkey lookup
│   ├── pulsedev/                # The local Redis used by Pulse scenarios
│   ├── hc/                      # Herdr Core terminals
│   ├── selfupdate/              # Release checks and self-update
│   ├── selfexe/                 # The build a project server and its helpers run, kept while an install replaces it
│   ├── traceview/               # The saved operation diagnostics
│   ├── genpublish/              # Atomic replacement of generated folders
│   ├── targetprompt/            # Generated client of the live target prompt contract
│   ├── procgroup/               # Process groups for the commands Highbay starts
│   ├── abspath/, renameat/, shquote/, gitenv/, modelsettings/ # Paths, atomic renames, shell quoting, Git and model provider environment
│   └── testmodule/              # Go module fixtures for tests
├── story/                       # The Story language (dsl/, expr/) and Pulse (pulse/), a separate Go module
├── ui/               # Views page source; build.mjs writes views.html, its types and its script digest
└── verify/
    ├── candidate/               # Builds and runs agent-written code: pinning, environment, process groups
    ├── service/                 # Listener contract between generated service commands and verification
    ├── suite/                   # The evaluator suite command contract (suite.Main) and its run infrastructure
    └── targetprompt/            # Prompt endpoints a live target mounts
```
